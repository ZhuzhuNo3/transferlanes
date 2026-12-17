package sourcefiles

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type mapping struct {
	location, source, target string
}

type manifest struct {
	rules []mapping
	// Each prefix records only the children required to reach explicit selections.
	branches map[string]*selection
}
type selection struct {
	location  string
	names     []string
	recursive bool
	entry     SourceEntry
}

// ScanManifest captures only the selected source objects and projects them into the view.
func (root *SourceRoot) ScanManifest(ctx context.Context, follow bool, path string) (SourceSnapshot, error) {
	if ctx == nil {
		return SourceSnapshot{}, errors.New("source scan requires context")
	}
	m, err := readManifest(ctx, path)
	if err != nil {
		return SourceSnapshot{}, err
	}
	snapshot, err := root.scan(ctx, follow, m)
	if err != nil {
		return snapshot, fmt.Errorf("files-from %s: %w", diagnosticText(fmt.Sprintf("%q", path)), err)
	}
	return snapshot, nil
}

func readManifest(ctx context.Context, path string) (*manifest, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open files-from: %w", err)
	}
	defer file.Close()
	return parseManifest(ctx, path, bufio.NewReader(file))
}

func parseManifest(ctx context.Context, path string, reader *bufio.Reader) (*manifest, error) {
	m := &manifest{branches: map[string]*selection{"": {}}}
	for line := 1; ; line++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		text, err := reader.ReadString('\n')
		location := fmt.Sprintf("%s:%d", diagnosticText(path), line)
		if err != nil && err != io.EOF {
			return nil, fmt.Errorf("%s: %w", location, err)
		}
		text = strings.TrimSuffix(strings.TrimSuffix(text, "\r\n"), "\n")
		if text != "" {
			rule, e := parseMapping(location, text)
			if e != nil {
				return nil, fmt.Errorf("%s: %w", location, e)
			}
			m.add(rule)
		}
		if err == io.EOF {
			break
		}
	}
	if len(m.rules) == 0 {
		return nil, fmt.Errorf("%s: no files-from entries", path)
	}
	return m, nil
}

func parseMapping(location, text string) (mapping, error) {
	src, dst, _ := strings.Cut(text, "\t")
	if strings.Contains(dst, "\t") {
		return mapping{}, errors.New("expected at most two tab-separated paths")
	}
	if src == "" {
		return mapping{}, errors.New("missing source path")
	}
	if dst == "" {
		dst = src
	}
	for _, p := range []string{src, dst} {
		if filepath.IsAbs(p) || strings.ContainsRune(p, 0) || strings.Contains("/"+p+"/", "/../") {
			return mapping{}, fmt.Errorf("invalid relative path %q (absolute paths, NUL and .. are forbidden)", p)
		}
	}
	return mapping{fmt.Sprintf("%s (%s)", location, diagnosticText(fmt.Sprintf("%q", text))), logicalPath(src), logicalPath(dst)}, nil
}

// Keep both rule locations and the target within the supervisor's 1 KiB
// diagnostic. Preserve the tail so deep paths still identify the leaf.
func diagnosticText(text string) string {
	const half = 56
	if len(text) <= 2*half {
		return text
	}
	return strings.ToValidUTF8(text[:half]+"..."+text[len(text)-half:], "�")
}

// Internally the empty path denotes the root, never an omitted field.
func logicalPath(p string) string {
	p = filepath.Clean(p)
	if p == "." {
		return ""
	}
	return p
}

func (m *manifest) add(rule mapping) {
	m.rules = append(m.rules, rule)
	path := ""
	if rule.source != "" {
		for _, name := range splitRelative(rule.source) {
			parent := m.branches[path]
			path = joinRelative(path, name)
			if m.branches[path] == nil {
				parent.names = append(parent.names, name)
				m.branches[path] = &selection{location: rule.location}
			}
		}
	}
	branch := m.branches[path]
	branch.recursive = true
	branch.location = rule.location
}

func (m *manifest) branch(parent, path string) *selection {
	if m == nil {
		return nil
	}
	child := m.branches[path]
	if child != nil && m.branches[parent].recursive {
		child.recursive = true
	}
	return child
}

func (m *manifest) names(dir *os.File, path string) ([]string, error) {
	if m != nil {
		if b := m.branches[path]; b != nil && !b.recursive {
			sort.Strings(b.names)
			return b.names, nil
		}
	}
	return readSourceNames(dir)
}

func (m *manifest) project(ctx context.Context, root SourceDirectory, started time.Time) (SourceDirectory, error) {
	m.branches[""].entry = directoryEntry(root)
	tree := &mappedNode{backing: root.backing}
	for _, rule := range m.rules {
		e := m.branches[rule.source].entry
		if e.file == nil && e.directory == nil {
			return SourceDirectory{}, fmt.Errorf("%s: source %q does not exist", rule.location, rule.source)
		}
		if err := tree.insert(ctx, rule, e, m.branches); err != nil {
			return SourceDirectory{}, err
		}
	}
	var total uint64
	return tree.freeze(ctx, "", started, &total)
}
