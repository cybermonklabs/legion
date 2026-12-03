package tmux

import (
	"encoding/json"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/paneuser/paneusertest"
)

// paneChoseMark is in every path these rows' pane user's helper answers, so a row picks out the
// records that name one.
const paneChoseMark = "pane-chose-"

// recordsNaming is every record of logs, a JSON handler's output, that holds text, decoded.
func recordsNaming(t *testing.T, logs, text string) []map[string]any {
	t.Helper()
	var records []map[string]any
	for _, line := range logLines(logs, text) {
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("decode the log line %q: %v", line, err)
		}
		records = append(records, record)
	}
	return records
}

// A launch logs a bounded part of what the pane user's helper answers it: each path the helper
// chose cut to paneuser.LineKept, the record naming the bytes cut, and, of what its search
// skipped, the first paneuser.EntriesLogged entries and a count of the rest.
func TestALaunchLogsABoundedPartOfWhatThePaneUsersHelperAnswered(t *testing.T) {
	name := "2026-11-19T22-12-27-829Z_" + resumeSessionID + ".jsonl"
	long := strings.Repeat("x", paneuser.LineKept)

	t.Run("what the helper's search skipped", func(t *testing.T) {
		const over = 3
		var skipped []string
		for range paneuser.EntriesLogged + over {
			skipped = append(skipped, "/home/legion-pane/"+paneChoseMark+long+": permission denied")
		}
		var logs strings.Builder
		host := &paneUserSessions{find: func(paneuser.FindSessionRequest) paneuser.FindSessionAnswer {
			return paneuser.FindSessionAnswer{Skipped: skipped, Error: "read /home/legion-pane: permission denied"}
		}}
		p := newPaneUserRuntime(t, host, slog.New(slog.NewJSONHandler(&logs, nil)))

		_ = p.resume(t, "", resumeSessionID)

		warned := recordsNaming(t, logs.String(), paneChoseMark)
		if len(warned) != 1 {
			t.Fatalf("the launch logged %d lines naming what its search skipped, want one; the log reads:\n%s", len(warned), logs.String())
		}
		named, _ := warned[0]["skipped"].([]any)
		if len(named) != paneuser.EntriesLogged || warned[0][paneuser.UnnamedEntriesKey] != float64(over) {
			t.Errorf("the launch named %d of the %d entries its search skipped and counted %v, want %d named and %d counted", len(named), len(skipped), warned[0][paneuser.UnnamedEntriesKey], paneuser.EntriesLogged, over)
		}
		for _, entry := range named {
			if said, _ := entry.(string); len(said) > paneuser.LineKept {
				t.Errorf("the launch named a skipped entry of %d bytes, want at most %d", len(said), paneuser.LineKept)
				break
			}
		}
		if cut, _ := warned[0][paneuser.CutBytesKey].(float64); cut == 0 {
			t.Errorf("the launch cut the entries its search skipped and its record names no bytes cut: %v", warned[0])
		}
	})

	t.Run("the path the helper says it carried a session to", func(t *testing.T) {
		var logs strings.Builder
		host := &paneUserSessions{carry: func(wanted paneuser.CarrySessionRequest) paneuser.ActLine {
			return paneuser.ActLine{Kind: paneuser.LineDone, Path: filepath.Join(wanted.Dir, paneChoseMark+long, wanted.Name)}
		}}
		p := newPaneUserRuntime(t, host, slog.New(slog.NewJSONHandler(&logs, nil)))
		p.searchesItsOwnDirectories(t)
		recorded := filepath.Join(p.daemonSessions(), resumeFolder, name)
		writeSession(t, recorded, time.Now())

		if err := p.resumeRecorded(t, recorded, resumeSessionID); err != nil {
			t.Fatalf("Resume of the session recorded at %s = %v; want it carried and resumed", recorded, err)
		}

		records := recordsNaming(t, logs.String(), paneChoseMark)
		if len(records) == 0 {
			t.Fatalf("the launch logged no line naming the path the helper answered; the log reads:\n%s", logs.String())
		}
		for _, record := range records {
			for key, value := range record {
				if said, _ := value.(string); strings.Contains(said, paneChoseMark) && len(said) > paneuser.LineKept {
					t.Errorf("the launch logged %s as %d bytes of the path the helper answered, want at most %d", key, len(said), paneuser.LineKept)
				}
			}
			if cut, _ := record[paneuser.CutBytesKey].(float64); cut == 0 {
				t.Errorf("the launch cut the path the helper answered and its record names no bytes cut: %v", record)
			}
		}
	})
}

// A launch's failure that quotes what the pane user's helper answered carries at most
// paneuser.LineKept bytes of it and names the bytes cut, since supervise logs a launch's failure
// whole and keeps it as the claim's last start failure: the search's failure to look, the
// directories the search says it looked in, which a session found nowhere names, the carry's
// error, and the kind of a line out of the carry's order. Each is a megabyte, as a pane may write
// it.
func TestALaunchsFailureCarriesABoundedPartOfWhatThePaneUsersHelperAnswered(t *testing.T) {
	t.Parallel()
	name := "2026-11-19T22-12-27-829Z_" + resumeSessionID + ".jsonl"
	wrote := paneChoseMark + strings.Repeat("Q", 1<<20)
	searched := "/home/legion-pane/" + wrote
	for _, row := range []struct {
		name string
		host *paneUserSessions
		// carried is whether the launch resumes a session recorded before the deployment named a
		// pane user, which it carries first, rather than one it knows by its id alone.
		carried bool
		// quoted is how long the text the failure quotes is.
		quoted int
	}{
		{"the search's failure to look", &paneUserSessions{find: func(paneuser.FindSessionRequest) paneuser.FindSessionAnswer {
			return paneuser.FindSessionAnswer{Error: wrote}
		}}, false, len(wrote)},
		{"the directories the search says it looked in", &paneUserSessions{find: func(paneuser.FindSessionRequest) paneuser.FindSessionAnswer {
			return paneuser.FindSessionAnswer{Searched: []paneuser.SearchedDir{{Dir: searched}}}
		}}, false, len(claim.NamedDirs([]string{"of " + searched}))},
		{"the carry's error", &paneUserSessions{carry: func(paneuser.CarrySessionRequest) paneuser.ActLine {
			return paneuser.ActLine{Kind: paneuser.LineDone, Error: wrote}
		}}, true, len(wrote)},
		{"the kind of a line out of the carry's order", &paneUserSessions{carry: func(paneuser.CarrySessionRequest) paneuser.ActLine {
			return paneuser.ActLine{Kind: wrote}
		}}, true, len(wrote)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			p := newPaneUserRuntime(t, row.host, nil)
			var err error
			if row.carried {
				recorded := filepath.Join(p.daemonSessions(), resumeFolder, name)
				writeSession(t, recorded, time.Now())
				err = p.resumeRecorded(t, recorded, resumeSessionID)
			} else {
				err = p.resume(t, "", resumeSessionID)
			}

			if err == nil {
				t.Fatal("the launch answered no error, want its failure quoting what the helper answered")
			}
			paneusertest.CutToTheBound(t, err.Error(), paneChoseMark, "Q", row.quoted)
		})
	}
}
