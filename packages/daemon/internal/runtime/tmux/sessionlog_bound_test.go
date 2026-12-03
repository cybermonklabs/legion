package tmux

import (
	"encoding/json"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/paneuser"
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
