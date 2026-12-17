package transferworker

import (
	"net/netip"
	"slices"
	"testing"

	"github.com/ZhuzhuNo3/transferlanes/internal/cli"
	"github.com/ZhuzhuNo3/transferlanes/internal/runcommand"
	"github.com/ZhuzhuNo3/transferlanes/internal/transfer"
	"github.com/ZhuzhuNo3/transferlanes/internal/transferstart"
)

func TestChildEnvironmentReplacesEveryTERMWithOneCanonicalValue(t *testing.T) {
	got := childEnvironment([]string{"PATH=/usr/bin", "TERM=old", "HOME=/tmp", "TERM=older"})
	want := []string{"PATH=/usr/bin", "HOME=/tmp", "TERM=xterm-256color"}
	if !slices.Equal(got, want) {
		t.Fatalf("child environment=%q, want %q", got, want)
	}
}

func TestTransferRequestRestoresRecordOrderAsContinuousRuntimeIdentity(t *testing.T) {
	first, err := transferstart.NewManualNetwork(netip.MustParseAddr("192.0.2.10"), 3)
	if err != nil {
		t.Fatal(err)
	}
	second, err := transferstart.NewManualNetwork(netip.MustParseAddr("192.0.2.11"), 1)
	if err != nil {
		t.Fatal(err)
	}
	request, err := transferstart.NewManualRequest("/source", []transferstart.ManualNetwork{first, second}, nil,
		[]string{"copy", "{}"}, transferstart.Pipes(), false)
	if err != nil {
		t.Fatal(err)
	}
	intent, err := transferRequest(request.WithFilesFrom("list.tsv"), []string{"PATH=/usr/bin", "TERM=xterm-256color"})
	if err != nil {
		t.Fatalf("ordered start records did not form one valid runtime request: %v", err)
	}
	if intent.FilesFrom() != "list.tsv" {
		t.Fatal(intent.FilesFrom())
	}
	if intent.CommandIO() != transfer.PlainCommandIO {
		t.Fatalf("runtime command I/O=%v, want pipes", intent.CommandIO())
	}
}

func TestFilesFromReachesEveryWorkerMode(t *testing.T) {
	pty, err := transferstart.NewPTY(80, 24)
	if err != nil {
		t.Fatal(err)
	}
	for _, auto := range []bool{false, true} {
		args := []string{"run", "--source", "/data", "--network", "192.0.2.1", "--network", "192.0.2.2", "--files-from", "./list with spaces", "--follow-symlinks"}
		if auto {
			args = append(args, "--auto-weight")
		}
		parsed, err := cli.Parse(append(args, "--", "copy", "{}"))
		if err != nil {
			t.Fatal(err)
		}
		for _, mode := range []transferstart.CommandIO{pty, transferstart.Pipes()} {
			start, err := runcommand.NewStartRequest(parsed.(cli.Run).Request(), mode)
			if err != nil {
				t.Fatal(err)
			}
			payload, err := transferstart.Encode(start)
			if err != nil {
				t.Fatal(err)
			}
			decoded, err := transferstart.Decode(payload)
			if err != nil {
				t.Fatal(err)
			}
			intent, err := transferRequest(decoded, []string{"PATH=/usr/bin"})
			if err != nil || intent.FilesFrom() != "./list with spaces" || !intent.FollowSymlinks() {
				t.Fatal(auto, mode, intent.FilesFrom(), err)
			}
		}
	}
}
