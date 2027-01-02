package agentrun

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/agentrun/journal"
	"github.com/cybermonklabs/legion/packages/envoy/launcherwire"
)

// whenLogged runs do at each line of a log.
type whenLogged struct {
	slog.Handler
	do func()
}

func (whenLogged) Enabled(context.Context, slog.Level) bool { return true }

func (l whenLogged) Handle(context.Context, slog.Record) error {
	l.do()
	return nil
}

func TestARefusedReportIsNotToldWhileTheFilesOfItsCorrectedOneGo(t *testing.T) {
	t.Parallel()
	saved, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	kept, err := journal.Open(t.TempDir(), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = kept.Close() })
	// The files are read in the order of their names. The one between the two reports cannot be read, and its
	// line in the log is the moment between the reads of the two.
	const refused, between, counts = "a", "b", "c"
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(saved, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for key, answer := range map[string]string{
		refused: `{"status":409,"body":"{\"code\":\"RUN_REPORT_CONFLICT\"}","at":"2026-12-31T20:00:01Z"}`,
		counts:  `{"status":200,"body":"{\"status\":\"accepted\"}","at":"2026-12-31T20:00:02Z"}`,
	} {
		write(key+launcherwire.SavedRequestSuffix, fmt.Sprintf(`{"v":1,"kind":"report","key":%q,"method":"PUT","path":"/","body":"{}",
			"issue":"LEG-7","attempt":"a1","launch":1,"binding_id":"b","session":"s","saved_at":"2026-12-31T20:00:00Z"}`, key))
		write(key+launcherwire.SavedAnswerSuffix, answer)
	}
	write(between+launcherwire.SavedRequestSuffix, "no JSON")
	if err := errors.Join(kept.NewRun("g1"), kept.SetConversation(journal.Conversation{ID: "ses-1", Directory: saved}), kept.Owe(refusalMessage(refused), "")); err != nil {
		t.Fatal(err)
	}
	turn, err := kept.BeginTurn(journal.KindWork, "m1", "", 0, false, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := kept.EndTurn(turn.ID, journal.Ending{Reason: launcherwire.EndReasonCompleted}, []string{refused, counts}); err != nil {
		t.Fatal(err)
	}

	r := &runner{settings: Settings{Saved: saved}, journal: kept}
	r.log = slog.New(whenLogged{Handler: slog.DiscardHandler, do: func() {
		if r.mu.TryLock() {
			r.dropSaved()
			r.mu.Unlock()
		}
	}})
	if request, found, _ := r.untold(); found {
		t.Errorf("the agent gets a turn about the refusal of %q, and the corrected report counts", request.key)
	}

	r.mu.Lock()
	r.dropSaved()
	r.mu.Unlock()
	if keys, err := r.savedKeys(); err != nil || len(keys) != 1 || keys[0] != between {
		t.Errorf("after the end of the turn the directory holds %q, %v, want only the file that cannot be read", keys, err)
	}
}
