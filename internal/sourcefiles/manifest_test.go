package sourcefiles

import (
	"bufio"
	"context"
	"io"
	"maps"
	"math"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func scanList(t *testing.T, dir, text string, follow bool) (*SourceRoot, SourceSnapshot, error) {
	t.Helper()
	list := filepath.Join(t.TempDir(), "upload.tsv")
	mustWrite(t, list, text)
	root, err := OpenSourceRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := root.Close(); err != nil {
			t.Error(err)
		}
	})
	snap, err := root.ScanManifest(context.Background(), follow, list)
	return root, snap, err
}

func TestManifestProjection(t *testing.T) {
	dir := t.TempDir()
	mustWrite(t, dir+"/images/logo", "logo")
	mustWrite(t, dir+"/ # ", "logo")
	mustMkdir(t, dir+"/empty")
	mustSymlink(t, "broken", dir+"/private")
	root, s, err := scanList(t, dir, "\r\nimages\tpublic/images\r\nimages/logo\tbrand/logo\n # \t\nempty\tarchive\nimages\tarchive\nempty\tnew/empty", true)
	if err != nil {
		t.Fatal(err)
	}
	if got := filePaths(s); !slices.Equal(got, []string{" # ", "archive/logo", "brand/logo", "public/images/logo"}) {
		t.Fatal(got)
	}
	if !slices.Equal(emptyPaths(s), []string{"new/empty"}) || s.Summary().EmptyDirectories() != 1 {
		t.Fatal(emptyPaths(s), s.Summary())
	}
	access, err := root.AcquireAccess(s)
	if err != nil {
		t.Fatal(err)
	}
	defer access.Close()
	for f := range s.Files() {
		file, _, err := access.OpenRegular(f.Backing())
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(file)
		file.Close()
		if err != nil || string(data) != "logo" {
			t.Fatal(string(data), err)
		}
	}
}

func TestManifestSelection(t *testing.T) {
	dir := t.TempDir()
	outside := t.TempDir()
	mustWrite(t, outside+"/x", "1")
	mustSymlink(t, "missing", outside+"/broken")
	mustSymlink(t, outside, dir+"/link")
	mustWrite(t, dir+"/a/x", "2")
	mustSymlink(t, "missing", dir+"/a/bad")
	if err := unix.Mkfifo(dir+"/pipe", 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		text   string
		follow bool
		want   []string
	}{
		{"link/x\tcopy\na/x", true, []string{"a/x", "copy"}},
		{".\tbackup", false, []string{"backup/a/x"}},
		{"a\t.", false, []string{"x"}},
	} {
		_, s, err := scanList(t, dir, tc.text, tc.follow)
		if err != nil || !slices.Equal(filePaths(s), tc.want) {
			t.Errorf("%q %v %v", tc.text, filePaths(s), err)
		}
	}
	for _, line := range []string{"link", "link/x", "pipe", "a/bad", "a/x/y", "a/gone", "a/x\t.", "a/x\t/x", "a/../x", "\tx", "a\tx\ty", "a\tx/../y", "a\tx\x00"} {
		_, _, err := scanList(t, dir, ".\n\n"+line, false)
		if err == nil || !strings.Contains(err.Error(), "upload.tsv:3") {
			t.Errorf("%q: %v", line, err)
		}
	}
	for _, text := range []string{"a/x\na/x", "a\na/x", "a/x\tx\na/x\tx/y", "a/x\tx/y\na/x\tx", "a/x\ta\na"} {
		_, _, err := scanList(t, dir, text, false)
		if err == nil || !strings.Contains(err.Error(), "upload.tsv:1") || !strings.Contains(err.Error(), "upload.tsv:2") {
			t.Errorf("%q: %v", text, err)
		}
	}
	for _, text := range []string{"", "\n\r\n", "link", "a"} {
		if _, _, err := scanList(t, dir, text, true); err == nil {
			t.Errorf("accepted %q", text)
		}
	}
}

func TestManifestOverlappingRulesPreserveDirectorySources(t *testing.T) {
	dir := t.TempDir()
	mustWrite(t, dir+"/a/sub/x", "x")
	mustWrite(t, dir+"/a/sub/y", "y")
	mustWrite(t, dir+"/a/sub/z", "z")
	mustMkdir(t, dir+"/b")
	_, s, err := scanList(t, dir, "a/sub/x\tcopy/x\na\tmerged\nb\tmerged\na/sub/y", false)
	if err != nil {
		t.Fatal(err)
	}
	if got := filePaths(s); !slices.Equal(got, []string{"a/sub/y", "copy/x", "merged/sub/x", "merged/sub/y", "merged/sub/z"}) {
		t.Fatal(got)
	}
	dirs := map[string]bool{}
	var walk func(SourceDirectory)
	walk = func(d SourceDirectory) {
		dirs[d.RelativePath()] = !d.VirtualTime().IsZero()
		for c := range d.Children() {
			if child, ok := c.Directory(); ok {
				walk(child)
			}
		}
	}
	walk(s.RootDirectory())
	if !maps.Equal(dirs, map[string]bool{"": false, "a": false, "a/sub": false, "copy": true, "merged": true, "merged/sub": false}) {
		t.Fatal(dirs)
	}
	for _, text := range []string{"a\troot\na/sub/y\troot/sub/y", "a/sub/y\troot/sub/y\na\troot"} {
		if _, _, err := scanList(t, dir, text, false); err == nil || !strings.Contains(err.Error(), "root/sub/y") {
			t.Errorf("missing nested conflict: %v", err)
		}
	}
}

func TestManifestRootIncludesListAndReportsRecursiveErrors(t *testing.T) {
	dir := t.TempDir()
	list := filepath.Join(dir, "list")
	mustWrite(t, list, ".\n")
	root, err := OpenSourceRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	s, err := root.ScanManifest(t.Context(), false, list)
	if err != nil || !slices.Equal(filePaths(s), []string{"list"}) {
		t.Fatal(filePaths(s), err)
	}
	mustSymlink(t, "missing", dir+"/broken")
	if _, _, err := scanList(t, dir, "\n.", true); err == nil || !strings.Contains(err.Error(), "upload.tsv:2") {
		t.Fatal(err)
	}
}

func TestManifestConflictRetainsOriginalRules(t *testing.T) {
	dir := t.TempDir()
	mustWrite(t, dir+"/a", "a")
	_, _, err := scanList(t, dir, "./a\tout//x\na\tout/./x", false)
	for _, part := range []string{"upload.tsv:1", "upload.tsv:2", "./a", "out//x", "out/./x", "out/x"} {
		if err == nil || !strings.Contains(err.Error(), part) {
			t.Fatalf("missing %q in %v", part, err)
		}
	}
}

func TestManifestLogicalByteLimit(t *testing.T) {
	// Exercise file sizes that cannot be created on ordinary test filesystems.
	for _, last := range []uint64{1, 2} {
		m, err := parseManifest(t.Context(), "sizes", bufio.NewReader(strings.NewReader("a\tx\na\ty\nb\tz")))
		if err != nil {
			t.Fatal(err)
		}
		for name, size := range map[string]uint64{"a": math.MaxInt64, "b": last} {
			file, err := newSourceFile(name, size)
			if err != nil {
				t.Fatal(err)
			}
			m.branches[name].entry = fileEntry(file)
		}
		_, err = m.project(t.Context(), SourceDirectory{backing: BackingReference{relativePath: "."}}, time.Now())
		if last == 1 && err != nil || last == 2 && (err == nil || !strings.Contains(err.Error(), "overflow")) {
			t.Fatalf("last size %d: %v", last, err)
		}
	}
}

func TestManifestLongConflictKeepsBothLocations(t *testing.T) {
	dir := t.TempDir()
	mustWrite(t, dir+"/a", "a")
	target := strings.Repeat("nested/", 32) + "leaf"
	_, _, err := scanList(t, dir, "a\t"+target+"\na\t"+target, false)
	if err == nil {
		t.Fatal("expected conflict")
	}
	for _, part := range []string{"upload.tsv:1", "upload.tsv:2", "nested/", "leaf", "..."} {
		if !strings.Contains(err.Error(), part) {
			t.Fatalf("missing %q in %v", part, err)
		}
	}
}

func TestManifestConflictAtDiagnosticLimit(t *testing.T) {
	dir := t.TempDir()
	mustWrite(t, dir+"/a", "a")
	// The quoted target just fits the diagnostic field. Keep the whole name.
	target := strings.Repeat("x", 110)
	_, _, err := scanList(t, dir, "a\t"+target+"\na\t"+target, false)
	if err == nil || !strings.Contains(err.Error(), target) {
		t.Fatalf("target unnecessarily abbreviated: %v", err)
	}
}

func TestWideManifestBranches(t *testing.T) {
	dir := t.TempDir()
	var list strings.Builder
	var want []string
	for _, name := range strings.Split("abcdefghijklmnopqrst", "") {
		mustWrite(t, dir+"/"+name+"/file", "data")
		mustSymlink(t, "missing", dir+"/"+name+"/skip")
		list.WriteString(name + "\tview/" + name + "\n")
		want = append(want, "view/"+name+"/file")
	}
	_, s, err := scanList(t, dir, list.String(), false)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(filePaths(s), want) || s.Summary().IgnoredSymlinks() != uint64(len(want)) {
		t.Fatal(filePaths(s), s.Summary())
	}
	_, _, err = scanList(t, dir, list.String()+"z\n0\n", false)
	if err == nil || !strings.Contains(err.Error(), "upload.tsv:22 ") {
		t.Fatal(err)
	}
}

// A slow first lookup must not leave later siblings queued behind it
// while other workers are idle.
func TestManifestSlowSibling(t *testing.T) {
	names := strings.Split("abcdefghijklmnopq", "")
	scanner := sourceScanner{ctx: context.Background(), manifest: &manifest{branches: map[string]*selection{"": {}}}}
	done := make(chan struct{})
	err := scanner.forNames("", names, func(_ *sourceScanner, i int) error {
		switch i {
		case 0:
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Error("last sibling blocked by first lookup")
			}
		case len(names) - 1:
			close(done)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestManifestWorkerScope(t *testing.T) {
	m := &manifest{branches: map[string]*selection{"": {}, "dir": {recursive: true}}}
	s := sourceScanner{ctx: context.Background(), manifest: m}
	if s.parallelNames("dir", 8) || s.parallelNames("missing", 8) || s.parallelNames("", 7) || !s.parallelNames("", 8) {
		t.Fatal("unexpected parallel scan scope")
	}
	s.followSymlinks = true
	if s.parallelNames("", 8) {
		t.Fatal("parallel symlink scan")
	}
	s.followSymlinks = false
	err := s.forNames("", make([]string, 8), func(w *sourceScanner, i int) error {
		if w.parallelNames("", 8) {
			t.Error("nested worker pool")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
