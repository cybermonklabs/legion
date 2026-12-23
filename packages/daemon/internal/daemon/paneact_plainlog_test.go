package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/logtest"

	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// A caller of PaneAct that hands it plain loggers still logs a bounded part of what the act's
// helper wrote, since the bound is PaneAct's own: of a helper that writes more log lines than the
// daemon relays of one act, each longer than it logs of a line, the first LinesRelayed, each cut
// to LineKept with the bytes cut on its record, and one warning naming how many were dropped; of
// a fix-up that names more clones and entries than a boot step names, the first EntriesLogged of
// each, each value cut the same way, and one line each counting the rest.
func TestAPaneActBoundsWhatItHandsAPlainLogger(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const over = 7

	t.Run("the act's log lines", func(t *testing.T) {
		t.Parallel()
		var logs logtest.Buffer
		plain := jsonLogger(&logs)
		written := paneuser.LinesRelayed + over

		_, err := PaneAct(ctx, sayingSwitch{lines: floodedAct(t, written, paneuser.LineKept+over)}, paneuser.OpGate, paneuser.GateRequest{},
			PaneAnswers{Log: paneuser.Lines{Log: plain, Level: slog.LevelInfo}})

		if err != nil {
			t.Fatalf("the act whose helper flooded its log: %v", err)
		}
		relayed := loggedLines(t, logs.String(), floodMark)
		if len(relayed) != paneuser.LinesRelayed {
			t.Errorf("the plain logger was handed %d of the %d lines the helper wrote, want %d", len(relayed), written, paneuser.LinesRelayed)
		}
		for _, record := range relayed {
			message, _ := record["msg"].(string)
			if len(message) > paneuser.LineKept || cutBy(record) != paneuser.LineKept+over-len(message) {
				t.Errorf("the plain logger was handed a line of %d bytes whose record says %d were cut, want at most %d and the rest of the helper's %d named as cut",
					len(message), cutBy(record), paneuser.LineKept, paneuser.LineKept+over)
				break
			}
		}
		dropped := loggedLines(t, logs.String(), `"`+paneuser.DroppedLinesKey+`"`)
		if len(dropped) != 1 || dropped[0][paneuser.DroppedLinesKey] != float64(over) || dropped[0]["level"] != "WARN" {
			t.Errorf("the plain logger was handed %d lines naming the lines dropped (%v), want one warning naming %d", len(dropped), dropped, over)
		}
	})

	t.Run("the fix-up's clones and entries", func(t *testing.T) {
		t.Parallel()
		var logs logtest.Buffer
		plain := jsonLogger(&logs)
		root := workspace.CloneRoot(t.TempDir())
		long := strings.Repeat("x", paneuser.LineKept)
		var lines []string
		for i := range paneuser.EntriesLogged + over {
			lines = append(lines,
				helperLine(t, paneuser.ActLine{Kind: paneuser.LinePassed, Text: filepath.Join(root, "acme", fmt.Sprintf("passed-entry-%d-%s", i, long)), Error: long}),
				helperLine(t, paneuser.ActLine{Kind: paneuser.LineClone, Text: filepath.Join(root, "acme", fmt.Sprintf("rewrote-clone-%d-%s", i, long))}))
		}
		lines = append(lines, helperLine(t, paneuser.ActLine{Kind: paneuser.LineDone}))

		_, err := PaneAct(ctx, sayingSwitch{lines: lines}, paneuser.OpConfigureCredential, paneuser.ConfigureCredentialRequest{}, PaneAnswers{
			Wrote:     paneuser.Entries{Log: plain, Level: slog.LevelInfo, Message: "the helper rewrote a clone", Summary: "the helper rewrote more clones"},
			Passed:    paneuser.Entries{Log: plain, Level: slog.LevelWarn, Message: "the helper passed an entry", Summary: "the helper passed more entries"},
			CloneRoot: root,
		})

		if err != nil {
			t.Fatalf("the fix-up whose helper named a flood of entries: %v", err)
		}
		for _, kind := range []struct{ mark, key string }{{"passed-entry-", "path"}, {"rewrote-clone-", "clone"}} {
			named := loggedLines(t, logs.String(), kind.mark)
			if len(named) != paneuser.EntriesLogged {
				t.Errorf("the plain logger was handed %d of the %d %s entries the helper named, want %d", len(named), paneuser.EntriesLogged+over, kind.mark, paneuser.EntriesLogged)
			}
			for _, record := range named {
				if value, _ := record[kind.key].(string); len(value) > paneuser.LineKept || cutBy(record) == 0 {
					t.Errorf("the plain logger was handed a %s value of %d bytes whose record says %d were cut, want at most %d and the cut named", kind.mark, len(value), cutBy(record), paneuser.LineKept)
					break
				}
			}
		}
		if counted := loggedLines(t, logs.String(), `"`+paneuser.UnnamedEntriesKey+`"`); len(counted) != 2 {
			t.Errorf("the plain logger was handed %d lines counting the entries named no line of their own (%v), want two, one of the clones and one of the entries passed", len(counted), counted)
		}
	})
}
