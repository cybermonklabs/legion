package contracttest_test

//ci:reads contracts/replay/** TestReplayFixture replays every committed recording through the fixture reader
//ci:reads packages/test-fixtures/testdata/cases/replay-directory.json TestReplayPinDirectory reads the shared pin directory rule through contracttest.Cases

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/contracttest"
	"github.com/sjawhar/envoy/contracttest/internal/replayfixture"
	"github.com/sjawhar/envoy/internal/testwait"
)

const replayChildEnv = "CONTRACTTEST_REPLAY_CHILD"

func TestReplayChild(t *testing.T) {
	repository := os.Getenv(replayChildEnv)
	if repository == "" {
		t.Skip(replayChildEnv + " is not set: this row is run by the replay harness tests")
	}
	t.Chdir(repository)
	contracttest.Replay(t, "echo", func(t *testing.T, recording []byte) error {
		if !bytes.Equal(recording, []byte("kept\x00\xff\n")) {
			return fmt.Errorf("reader refused bytes %q", recording)
		}
		return nil
	})
}

func replayChild(t *testing.T, recordings map[string]string) (string, bool) {
	t.Helper()
	repository := t.TempDir()
	if err := os.Mkdir(filepath.Join(repository, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	for path, data := range recordings {
		file := filepath.Join(repository, "contracts", "replay", "echo", filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	stdout, stderr, err := testwait.RunChild(t, os.Args[0], casesChildGuard, "^TestReplayChild$", replayChildEnv+"="+repository)
	return stdout + stderr, err == nil
}

func TestReplayEveryVersionAndFileUnchanged(t *testing.T) {
	output, passed := replayChild(t, map[string]string{
		"first/a.bin":  "kept\x00\xff\n",
		"first/b.bin":  "kept\x00\xff\n",
		"second/a.bin": "kept\x00\xff\n",
	})
	if !passed {
		t.Fatalf("Replay changed or refused the recordings:\n%s", output)
	}
	for _, name := range []string{"first/a.bin", "first/b.bin", "second/a.bin"} {
		if !strings.Contains(output, "--- PASS: TestReplayChild/"+name) {
			t.Errorf("Replay did not run %s:\n%s", name, output)
		}
	}
}

func TestReplayFailsNamingTheRecording(t *testing.T) {
	output, passed := replayChild(t, map[string]string{"first/answer.bin": "kept\x00\xff\n", "second/refused.bin": "refused"})
	if passed || !strings.Contains(output, "contracts/replay/echo/second/refused.bin") || !strings.Contains(output, "reader refused") {
		t.Fatalf("Replay did not fail naming the refused recording:\n%s", output)
	}
	if !strings.Contains(output, "--- PASS: TestReplayChild/first/answer.bin") {
		t.Fatalf("Replay did not run the other recording:\n%s", output)
	}
}

func TestReplayFailsWithoutRecordings(t *testing.T) {
	output, passed := replayChild(t, nil)
	if passed || !strings.Contains(output, "contracts/replay/echo") || !strings.Contains(output, "no recordings") {
		t.Fatalf("Replay did not fail naming the empty id:\n%s", output)
	}
}

func TestReplayFixture(t *testing.T) {
	contracttest.Replay(t, "contracts-test-replay", func(t *testing.T, recording []byte) error {
		return replayfixture.Read(recording)
	})
}

func TestReplayPinDirectory(t *testing.T) {
	contracttest.Cases(t, "packages/test-fixtures/testdata/cases/replay-directory.json", func(t *testing.T, input json.RawMessage) any {
		var pin string
		if err := json.Unmarshal(input, &pin); err != nil {
			t.Fatal(err)
		}
		return contracttest.ReplayDirectory("example", pin)
	})
}

func TestReplayRecordingsAreTheRecordCommandsOutputs(t *testing.T) {
	for _, pin := range []string{"fixture:replay/test@1", "fixture:replay/test@2"} {
		t.Run(pin, func(t *testing.T) {
			root := t.TempDir()
			pinFile := filepath.Join(root, replayfixture.PinFile)
			if err := os.MkdirAll(filepath.Dir(pinFile), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(pinFile, []byte(pin+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			written, err := replayfixture.Record(root)
			if err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(written)
			if err != nil {
				t.Fatal(err)
			}
			committed, err := os.ReadFile(filepath.Join("..", "..", "..", contracttest.ReplayDirectory(replayfixture.ID, pin), "answer.json"))
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, committed) {
				t.Fatalf("record command for %s wrote %q, but its committed recording holds %q", pin, got, committed)
			}
		})
	}
}
