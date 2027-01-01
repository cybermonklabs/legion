package agentrun

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/launcherwire"
)

func TestASavedKeyIsTheNameOfOneFileInTheDirectoryOfTheSavedRequests(t *testing.T) {
	t.Parallel()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	saved := filepath.Join(dir, "saved")
	for _, file := range []string{filepath.Join(dir, "k-1"), filepath.Join(saved, "k-1")} {
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file+launcherwire.SavedAnswerSuffix, []byte(`{"status":200,"body":"{}","at":"2026-12-30T14:00:00Z"}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	r := &runner{settings: Settings{Saved: saved}}
	if answer, err := r.savedAnswer("k-1"); err != nil || answer.Status != 200 {
		t.Errorf("the answer to k-1 = %+v, %v, want the saved one", answer, err)
	}
	for _, key := range []string{"../k-1", "x/../../k-1", filepath.Join(dir, "k-1")} {
		if _, err := r.savedAnswer(key); err == nil || !strings.Contains(err.Error(), "is no name of a file") {
			t.Errorf("the answer to %q: %v, want a refusal of the key", key, err)
		}
	}
}
