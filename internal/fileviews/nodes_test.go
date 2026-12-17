package fileviews

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/ZhuzhuNo3/transferlanes/internal/sourcefiles"
	"github.com/ZhuzhuNo3/transferlanes/internal/transfernumber"
	"github.com/hanwen/go-fuse/v2/fuse"
)

func TestReadOnlyFileGetattrPreservesOpenedFileMode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "special-mode")
	if err := os.WriteFile(path, []byte("contents"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o754|os.ModeSetuid|os.ModeSetgid|os.ModeSticky); err != nil {
		t.Fatal(err)
	}
	opened, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Close()

	var out fuse.AttrOut
	if errno := (&readOnlyFile{file: opened}).Getattr(context.Background(), &out); errno != 0 {
		t.Fatalf("getattr errno=%v", errno)
	}
	if got, want := out.Mode&(syscall.S_IFMT|0o7777), uint32(syscall.S_IFREG|0o7754); got != want {
		t.Fatalf("mode=%#o want=%#o", got, want)
	}
}

func TestManifestVirtualDirectoryAttributes(t *testing.T) {
	path := t.TempDir()
	for _, name := range []string{"a", "b"} {
		if err := os.Mkdir(filepath.Join(path, name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	list := filepath.Join(path, "list")
	if err := os.WriteFile(list, []byte("a\tparent/merged\nb\tparent/merged\n"), 0600); err != nil {
		t.Fatal(err)
	}
	root, err := sourcefiles.OpenSourceRoot(path)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	before := time.Now()
	snapshot, err := root.ScanManifest(t.Context(), false, list)
	if err != nil {
		t.Fatal(err)
	}
	first, _ := transfernumber.New(1)
	weight, _ := sourcefiles.NewTransferWeight(first, 1)
	weights, _ := sourcefiles.NewTransferWeights([]sourcefiles.TransferWeight{weight})
	allocation, err := sourcefiles.AllocateTransferItems(snapshot, weights)
	if err != nil {
		t.Fatal(err)
	}
	tree, err := newViewTree(allocation)
	if err != nil {
		t.Fatal(err)
	}
	access, err := root.AcquireAccess(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	defer access.Close()
	entry := tree.root
	var stamp time.Time
	for _, name := range []string{"parent", "merged"} {
		entry = entry.child(name, first)
		node := directoryNode{entry: entry, access: access}
		var out fuse.AttrOut
		var lookup fuse.EntryOut
		if node.Getattr(t.Context(), nil, &out) != 0 || node.fillEntry(&lookup) != 0 {
			t.Fatalf("unreadable directory %s", name)
		}
		got := time.Unix(int64(out.Mtime), int64(out.Mtimensec))
		if out.Mode != syscall.S_IFDIR|0755 || lookup.Attr != out.Attr || got.Before(before) || got.After(time.Now()) || !stamp.IsZero() && !got.Equal(stamp) {
			t.Fatal(name, out.Attr, lookup.Attr)
		}
		stamp = got
	}
}
