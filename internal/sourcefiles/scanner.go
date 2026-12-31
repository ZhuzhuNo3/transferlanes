package sourcefiles

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type sourceScanner struct {
	manifest       *manifest
	inWorker       bool
	ctx            context.Context
	owner          *SourceRoot
	followSymlinks bool
	summary        SourceSummary
	ancestors      map[sourceIdentity]struct{}
}

// Scan captures one frozen logical tree from the exact owned source directory.
func (root *SourceRoot) Scan(ctx context.Context, followSymlinks bool) (SourceSnapshot, error) {
	return root.scan(ctx, followSymlinks, nil)
}

func (root *SourceRoot) scan(ctx context.Context, followSymlinks bool, m *manifest) (
	snapshot SourceSnapshot, resultErr error,
) {
	if ctx == nil {
		return SourceSnapshot{}, errors.New("source scan requires context")
	}
	if err := ctx.Err(); err != nil {
		return SourceSnapshot{}, err
	}
	rootFile, identity, capability, err := root.beginScan()
	if err != nil {
		return SourceSnapshot{}, fmt.Errorf("begin source scan: %w", err)
	}
	defer func() { resultErr = errors.Join(resultErr, root.finishScan(rootFile)) }()

	started := time.Now()
	scanner := sourceScanner{manifest: m, ctx: ctx, owner: root, followSymlinks: followSymlinks,
		ancestors: map[sourceIdentity]struct{}{identity: {}}}
	rootDirectory, err := scanner.scanTree(rootFile, started)
	if err != nil {
		return SourceSnapshot{}, err
	}
	snapshot, err = newSourceSnapshot(root.BaseName(), identity, capability,
		SourceTree{root: rootDirectory}, scanner.summary)
	if err != nil {
		return SourceSnapshot{}, err
	}
	if snapshot.FileCount()+snapshot.EmptyDirectoryCount() == 0 {
		return snapshot, ErrNoTransferItems
	}
	return snapshot, nil
}

func (scanner *sourceScanner) scanTree(root *os.File, started time.Time) (SourceDirectory, error) {
	dir, err := scanner.scanDirectory(root, "", BackingReference{relativePath: "."})
	m := scanner.manifest
	if m == nil {
		return dir, err
	}
	if err != nil {
		return SourceDirectory{}, selectionError(m.branches[""], ".", err)
	}
	return m.project(scanner.ctx, dir, started)
}

func (scanner *sourceScanner) scanDirectory(directory *os.File, logicalPath string,
	backing BackingReference,
) (SourceDirectory, error) {
	if err := scanner.ctx.Err(); err != nil {
		return SourceDirectory{}, err
	}
	before, err := inspectDescriptor(directory)
	if err != nil || before.kind != sourceDirectoryObject {
		return SourceDirectory{}, errors.Join(fmt.Errorf("source directory %q is not stable", logicalPath), err)
	}
	names, err := scanner.manifest.names(directory, logicalPath)
	if err != nil {
		return SourceDirectory{}, fmt.Errorf("read source directory %q: %w", logicalPath, err)
	}
	observed := make(map[string]sourceIdentity, len(names))
	children, err := scanner.scanChildren(directory, logicalPath, backing, names, observed)
	if err != nil {
		return SourceDirectory{}, err
	}
	if err := scanner.verifyDirectory(directory, logicalPath, before, observed); err != nil {
		return SourceDirectory{}, err
	}
	return newSourceDirectory(logicalPath, backing, children)
}

func (scanner *sourceScanner) verifyDirectory(directory *os.File, logicalPath string, before sourceIdentity, observed map[string]sourceIdentity) error {
	after, err := inspectDescriptor(directory)
	if err != nil || after != before {
		return errors.Join(fmt.Errorf("source directory %q changed identity during scan", logicalPath), err)
	}
	return scanner.verifySourceNames(directory, logicalPath, observed)
}

func (scanner *sourceScanner) scanChildren(directory *os.File, logicalPath string, backing BackingReference,
	names []string, observed map[string]sourceIdentity) ([]SourceEntry, error) {
	children := make([]SourceEntry, len(names))
	identities := make([]sourceIdentity, len(names))
	err := scanner.forNames(logicalPath, names, func(worker *sourceScanner, i int) error {
		entry, included, err := worker.scanChild(directory, logicalPath, names[i], backing, &identities[i])
		if included {
			children[i] = entry
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	kept := children[:0]
	for i, entry := range children {
		observed[names[i]] = identities[i]
		if entry.file != nil || entry.directory != nil {
			kept = append(kept, entry)
		}
	}
	return kept, nil
}

func (scanner *sourceScanner) scanChild(dir *os.File, parent, name string, backing BackingReference, observed *sourceIdentity) (SourceEntry, bool, error) {
	path := joinRelative(parent, name)
	selected := scanner.manifest.branch(parent, path)
	identity, err := statSourceAt(dir, name)
	if err != nil {
		return SourceEntry{}, false, selectionError(selected, path, fmt.Errorf("inspect source entry %q: %w", path, err))
	}
	*observed = identity
	entry, included, err := scanner.captureEntry(dir, parent, name, identity, backing)
	if err != nil {
		return SourceEntry{}, false, selectionError(selected, path, err)
	}
	if selected != nil {
		if !included {
			reason := errors.New("special files cannot be transferred")
			if identity.kind == sourceSymlinkObject && !scanner.followSymlinks {
				reason = errors.New("symlink requires --follow-symlinks")
			}
			return SourceEntry{}, false, selectionError(selected, path, reason)
		}
		selected.entry = entry
	}
	return entry, included, nil
}

type locatedError struct{ error }

func (e locatedError) Unwrap() error { return e.error }

func selectionError(b *selection, path string, err error) error {
	var located locatedError
	if b != nil && b.location != "" && !errors.As(err, &located) {
		return locatedError{fmt.Errorf("%s: source %q: %w", b.location, path, err)}
	}
	return err
}

func (scanner *sourceScanner) captureEntry(parent *os.File, parentLogical, name string,
	identity sourceIdentity, parentBacking BackingReference,
) (SourceEntry, bool, error) {
	logicalPath := joinRelative(parentLogical, name)
	switch identity.kind {
	case sourceSymlinkObject:
		if !scanner.followSymlinks {
			scanner.summary.ignoredSymlinks++
			return SourceEntry{}, false, nil
		}
		entry, included, err := scanner.followSymlink(parent, name, logicalPath, identity)
		return entry, included, err
	case sourceDirectoryObject:
		return scanner.captureDirectory(parent, name, logicalPath, identity, parentBacking)
	case sourceRegularObject:
		return scanner.captureRegularFile(parent, name, logicalPath, identity, parentBacking)
	default:
		scanner.summary.ignoredSpecialFiles++
		return SourceEntry{}, false, nil
	}
}

func (scanner *sourceScanner) captureDirectory(parent *os.File, name, logicalPath string,
	identity sourceIdentity, parentBacking BackingReference,
) (SourceEntry, bool, error) {
	directory, err := openSourceDirectoryAt(parent, name)
	if err != nil {
		return SourceEntry{}, false, fmt.Errorf("open source directory %q: %w", logicalPath, err)
	}
	defer directory.Close()
	opened, err := inspectDescriptor(directory)
	if err != nil || opened != identity {
		return SourceEntry{}, false,
			errors.Join(fmt.Errorf("source directory %q changed while opening", logicalPath), err)
	}
	if _, cyclic := scanner.ancestors[opened]; cyclic {
		return SourceEntry{}, false, fmt.Errorf("source directory %q forms a recursive cycle", logicalPath)
	}
	scanner.ancestors[opened] = struct{}{}
	defer delete(scanner.ancestors, opened)
	directoryBacking := BackingReference{anchor: parentBacking.anchor,
		relativePath: joinRelative(parentBacking.relativePath, name)}
	captured, err := scanner.scanDirectory(directory, logicalPath, directoryBacking)
	return directoryEntry(captured), err == nil, err
}

func (scanner *sourceScanner) captureRegularFile(parent *os.File, name, logicalPath string,
	identity sourceIdentity, parentBacking BackingReference,
) (SourceEntry, bool, error) {
	file, err := openSourceRegularAt(parent, name)
	if err != nil {
		return SourceEntry{}, false, fmt.Errorf("open source file %q: %w", logicalPath, err)
	}
	defer file.Close()
	opened, size, err := inspectOpenedRegular(file)
	if err != nil || opened != identity {
		return SourceEntry{}, false,
			errors.Join(fmt.Errorf("source file %q changed while opening", logicalPath), err)
	}
	captured, err := newSourceFile(logicalPath, size, BackingReference{
		anchor: parentBacking.anchor, relativePath: joinRelative(parentBacking.relativePath, name)})
	return fileEntry(captured), err == nil, err
}

func (scanner *sourceScanner) verifySourceNames(directory *os.File, relative string, observed map[string]sourceIdentity) error {
	names, err := scanner.manifest.names(directory, relative)
	if err != nil {
		return err
	}
	if len(names) != len(observed) {
		return fmt.Errorf("source directory %q changed entries during scan", relative)
	}
	return scanner.forNames(relative, names, func(_ *sourceScanner, i int) error {
		name := names[i]
		identity, exists := observed[name]
		if !exists {
			return fmt.Errorf("source directory %q gained entry %q during scan", relative, name)
		}
		current, err := statSourceAt(directory, name)
		if err != nil || current != identity {
			return errors.Join(fmt.Errorf("source entry %q changed during scan", joinRelative(relative, name)), err)
		}
		return nil
	})
}

func readSourceNames(directory *os.File) ([]string, error) {
	reader, err := openSourceDirectoryAt(directory, ".")
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	names, err := reader.Readdirnames(-1)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	sort.Strings(names)
	return names, nil
}

func joinRelative(parent, name string) string {
	if parent == "" || parent == "." {
		return name
	}
	return filepath.Join(parent, name)
}

func splitRelative(path string) []string {
	return strings.Split(path, string(filepath.Separator))
}

const manifestWorkers = 8

// Only split explicitly selected siblings. Their manifest branches are
// disjoint. Keep symlink anchor allocation serial and never nest pools.
func (scanner *sourceScanner) parallelNames(path string, count int) bool {
	if scanner.manifest == nil || scanner.followSymlinks || scanner.inWorker || count < manifestWorkers {
		return false
	}
	branch := scanner.manifest.branches[path]
	return branch != nil && !branch.recursive
}

type nameVisit func(*sourceScanner, int) error

func (scanner *sourceScanner) forNames(path string, names []string, visit nameVisit) error {
	if scanner.parallelNames(path, len(names)) {
		return scanner.parallelVisit(len(names), visit)
	}
	for i := range names {
		if err := scanner.ctx.Err(); err != nil {
			return err
		}
		if err := visit(scanner, i); err != nil {
			return err
		}
	}
	return nil
}

func (scanner *sourceScanner) parallelVisit(count int, visit nameVisit) error {
	var wg sync.WaitGroup
	var workers [manifestWorkers]sourceScanner
	var next atomic.Int64
	failures := make([]error, count)
	for k := range workers {
		w := &workers[k]
		*w = *scanner
		w.inWorker = true
		w.ancestors = maps.Clone(scanner.ancestors)
		w.summary = SourceSummary{}
		wg.Go(func() {
			for {
				i := int(next.Add(1) - 1)
				if i >= count || w.ctx.Err() != nil {
					return
				}
				if err := visit(w, i); err != nil {
					failures[i] = err
					// All earlier indices have already been claimed. Stop assigning new ones.
					next.Store(int64(count))
					return
				}
			}
		})
	}
	wg.Wait()
	for _, err := range failures {
		if err != nil {
			return err
		}
	}
	for _, w := range workers {
		scanner.summary.ignoredSpecialFiles += w.summary.ignoredSpecialFiles
		scanner.summary.ignoredSymlinks += w.summary.ignoredSymlinks
	}
	return scanner.ctx.Err()
}
