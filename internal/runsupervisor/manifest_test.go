package runsupervisor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ZhuzhuNo3/transferlanes/internal/sourcefiles"
)

func TestManifestConflictSurvivesFinalEncoding(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	list := filepath.Join(dir, "list")
	content := "a\tout/x\na\tout/" + strings.Repeat("./", 550) + "x"
	if err := os.WriteFile(list, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	root, err := sourcefiles.OpenSourceRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	_, err = root.ScanManifest(t.Context(), false, list)
	if err == nil {
		t.Fatal("expected conflicting target")
	}
	payload, err := encodeFinal(Final{RunError: "prepare transfer facts: " + err.Error()})
	if err != nil {
		t.Fatal(err)
	}
	final, err := decodeFinal(payload)
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{"list:1", "list:2", "conflict", "out/x"} {
		if !strings.Contains(final.RunError, part) {
			t.Fatalf("missing %q in %q", part, final.RunError)
		}
	}
}
