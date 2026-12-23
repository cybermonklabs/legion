package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/logtest"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/paneuser/paneusertest"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// What the daemon logs of a pane's doing is bounded, since a pane chooses how much of it there
// is: what a helper of the pane user's writes on its output carries what a process it starts for
// its act prints, a process that may trace the helper writes there as it likes, and a pane names
// every entry it leaves where the boot reads. Each row here is a pane that floods one of those,
// and reads the daemon's log for the bound and for what it says it left out.

// helperLine is one line of a helper's output, as the switch hands it over.
func helperLine(t *testing.T, line paneuser.ActLine) string {
	t.Helper()
	raw, err := json.Marshal(line)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// floodMark is in the text of every log line floodedAct writes, so a row picks out the records
// that relay one.
const floodMark = "flooded-line-"

// floodedAct is what a process of the pane user's writes on the output of an act's helper: count
// log lines, each long bytes of text, and then the act's done line.
func floodedAct(t *testing.T, count, long int) []string {
	t.Helper()
	lines := make([]string, 0, count+1)
	for i := range count {
		text := fmt.Sprintf("%s%d ", floodMark, i)
		lines = append(lines, helperLine(t, paneuser.ActLine{Kind: paneuser.LineLog, Text: text + strings.Repeat("x", long-len(text))}))
	}
	return append(lines, helperLine(t, paneuser.ActLine{Kind: paneuser.LineDone}))
}

// cutBy is the bytes a record says were cut from what a pane wrote, 0 where it says none were.
func cutBy(record map[string]any) int {
	cut, _ := record[paneuser.CutBytesKey].(float64)
	return int(cut)
}

// A helper that writes more log lines than the daemon relays of one act, each longer than the
// daemon logs of a line, has the daemon relay the first LinesRelayed of them, each cut to
// LineKept with the bytes cut named on its record, and, once the act is over, log one line naming
// how many it dropped: at every act whose lines the daemon relays.
func TestAHelperThatFloodsItsLogIsRelayedWithinTheBound(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const over = 7
	for _, row := range []struct {
		name string
		act  func(t *testing.T, rig *paneUserRig, pane *paneuser.Deployment, log *slog.Logger)
	}{
		{"the outbox provisions a workspace", func(t *testing.T, rig *paneUserRig, pane *paneuser.Deployment, log *slog.Logger) {
			r := &outbox{stateDir: rig.stateDir, tokens: outboxTokens{}, log: log, acts: newPaneActs(pane, rig.tools, ""), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
			if err := r.provisionIn(ctx, "DEMO-1", acmeWidgets, "main", false); err != nil {
				t.Fatalf("the provision whose helper flooded its log: %v", err)
			}
		}},
		{"the outbox prepares a reviewer's launch commits", func(t *testing.T, rig *paneUserRig, pane *paneuser.Deployment, log *slog.Logger) {
			r := &outbox{
				stateDir: rig.stateDir, tokens: outboxTokens{}, log: log, acts: newPaneActs(pane, rig.tools, ""),
				supervisor:    &supervisor{deps: supervise.Deps{Runtime: fake.NewRuntime(), RefreshGate: supervise.NewRefreshGate(0)}},
				owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
				now: time.Now,
			}
			base, head := strings.Repeat("b", 40), strings.Repeat("a", 40)
			if err := r.ensureReviewObjects(ctx, "DEMO-1", acmeWidgets, rig.tools["git"], base, head); err != nil {
				t.Fatalf("the review preparation whose helper flooded its log: %v", err)
			}
		}},
		{"the outbox removes a workspace", func(t *testing.T, rig *paneUserRig, pane *paneuser.Deployment, log *slog.Logger) {
			// The removal's own lines are its wait for the shared clone's lock, which a pane may
			// hold: the outbox hands the act its logger as it does a provision's.
			r := &outbox{stateDir: rig.stateDir, log: log, acts: newPaneActs(pane, rig.tools, ""), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
			if err := r.acts.Remove(ctx, rig.workspace, nil, r.removalLines("DEMO-1")); err != nil {
				t.Fatalf("the removal whose helper flooded its log: %v", err)
			}
		}},
		{"the boot gate verifies the plugins", func(t *testing.T, rig *paneUserRig, pane *paneuser.Deployment, log *slog.Logger) {
			gate := pluginGate{
				env: map[string]string{"PATH": filepath.Dir(rig.tools["omp"])}, workDir: rig.stateDir,
				invocation: rig.tools["omp"], contract: 1, timeout: time.Minute, log: log, pane: pane,
			}
			if err := gate.verify(ctx); err != nil {
				t.Fatalf("the gate whose helper flooded its log: %v", err)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newPaneUserRig(t)
			written := paneuser.LinesRelayed + over
			pane := paneUserOf(t, rigPaneUser, sayingSwitch{lines: floodedAct(t, written, paneuser.LineKept+over)})
			var logs logtest.Buffer

			row.act(t, rig, pane, jsonLogger(&logs))

			relayed := loggedLines(t, logs.String(), floodMark)
			if len(relayed) != paneuser.LinesRelayed {
				t.Errorf("the daemon relayed %d of the %d lines the helper wrote, want %d", len(relayed), written, paneuser.LinesRelayed)
			}
			for _, record := range relayed {
				message, _ := record["msg"].(string)
				text := message[strings.Index(message, floodMark):]
				if len(text) > paneuser.LineKept || cutBy(record) != paneuser.LineKept+over-len(text) {
					t.Errorf("the daemon relayed a line of %d bytes whose record says %d were cut, want at most %d bytes and the rest of the helper's %d named as cut", len(text), cutBy(record), paneuser.LineKept, paneuser.LineKept+over)
					break
				}
			}
			dropped := loggedLines(t, logs.String(), `"`+paneuser.DroppedLinesKey+`"`)
			if len(dropped) != 1 || dropped[0][paneuser.DroppedLinesKey] != float64(over) {
				t.Errorf("the daemon logged %d lines naming the lines it dropped (%v), want one naming %d", len(dropped), dropped, over)
			}
		})
	}
}

// What a helper answers that the daemon logs as a value — why a launch's workspace needs a
// provision — is cut to LineKept, and the record names the bytes cut.
func TestAHelpersAnswerIsLoggedCutToTheBound(t *testing.T) {
	t.Parallel()
	rig := newPaneUserRig(t)
	reason := "missing " + strings.Repeat("x", paneuser.LineKept)
	pane := paneUserOf(t, rigPaneUser, sayingSwitch{lines: []string{helperLine(t, paneuser.ActLine{Kind: paneuser.LineDone, Reason: reason})}})
	var logs logtest.Buffer
	r := &outbox{stateDir: rig.stateDir, tokens: outboxTokens{}, log: jsonLogger(&logs), acts: newPaneActs(pane, rig.tools, ""), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}

	if err := r.provisionIn(context.Background(), "DEMO-1", acmeWidgets, "main", true); err != nil {
		t.Fatalf("the provision of a workspace the helper says is missing: %v", err)
	}

	found := loggedLines(t, logs.String(), `"found":`)
	if len(found) != 1 {
		t.Fatalf("the launch logged %d lines naming why its workspace needs a provision, want one; the log reads:\n%s", len(found), logs.String())
	}
	if said, _ := found[0]["found"].(string); len(said) > paneuser.LineKept || cutBy(found[0]) != len(reason)-len(said) {
		t.Errorf("the launch logged %d bytes of the helper's reason and named %d cut, want at most %d and the rest of its %d named as cut", len(said), cutBy(found[0]), paneuser.LineKept, len(reason))
	}
}

// A helper of the boot's credential fix-up that names more clones it rewrote, and more entries it
// passed over, than the boot names with a line each has the boot name the first EntriesLogged of
// each, each path cut to LineKept with the bytes cut named, and count the rest of each in one
// line, and go on.
func TestTheBootsCredentialFixUpNamesTheFirstEntriesItsHelperNamesAndCountsTheRest(t *testing.T) {
	t.Parallel()
	const over = 3
	stateDir := t.TempDir()
	root := workspace.CloneRoot(stateDir)
	long := strings.Repeat("x", paneuser.LineKept)
	var lines []string
	for i := range paneuser.EntriesLogged + over {
		lines = append(lines,
			helperLine(t, paneuser.ActLine{Kind: paneuser.LinePassed, Text: filepath.Join(root, "acme", fmt.Sprintf("passed-entry-%d-%s", i, long)), Error: "what the pane wrote " + long}),
			helperLine(t, paneuser.ActLine{Kind: paneuser.LineClone, Text: filepath.Join(root, "acme", fmt.Sprintf("rewrote-clone-%d-%s", i, long))}))
	}
	lines = append(lines, helperLine(t, paneuser.ActLine{Kind: paneuser.LineDone}))
	cfg := config.Config{StateDir: stateDir, Runtime: config.Runtime{Name: "tmux", Tmux: &config.Tmux{PaneUser: rigPaneUser.Name}}}
	acts := newPaneActs(paneUserOf(t, rigPaneUser, sayingSwitch{lines: lines}), nil, "")
	var logs logtest.Buffer

	if err := reconfigureCloneCredential(context.Background(), cfg, map[string]string{"git": realGit}, acts, jsonLogger(&logs)); err != nil {
		t.Fatalf("the boot's credential fix-up whose helper named a flood of entries: %v", err)
	}

	for _, kind := range []struct{ mark, key string }{{"passed-entry-", "path"}, {"rewrote-clone-", "clone"}} {
		named := loggedLines(t, logs.String(), kind.mark)
		if len(named) != paneuser.EntriesLogged {
			t.Errorf("the boot named %d of the %d %s lines the helper wrote, want %d", len(named), paneuser.EntriesLogged+over, kind.mark, paneuser.EntriesLogged)
		}
		for _, record := range named {
			if path, _ := record[kind.key].(string); len(path) > paneuser.LineKept || cutBy(record) == 0 {
				t.Errorf("the boot named a %s path of %d bytes whose record says %d were cut, want at most %d and the cut named", kind.mark, len(path), cutBy(record), paneuser.LineKept)
				break
			}
		}
	}
	counted := loggedLines(t, logs.String(), `"`+paneuser.UnnamedEntriesKey+`"`)
	if len(counted) != 2 || slices.ContainsFunc(counted, func(record map[string]any) bool { return record[paneuser.UnnamedEntriesKey] != float64(over) }) {
		t.Errorf("the boot logged %d lines counting the entries it named no line for (%v), want two, one of the clones rewritten and one of the entries passed, each counting %d", len(counted), counted, over)
	}
}

// A pane that leaves more entries below the shared clones than the backfill names with a line
// each has the backfill name the first EntriesLogged, count the rest in one line, and still read
// the clone beside them.
func TestTheBackfillNamesTheFirstEntriesAPaneLeftAndCountsTheRest(t *testing.T) {
	t.Parallel()
	const over = 3
	stateDir := t.TempDir()
	root := workspace.CloneRoot(stateDir)
	clone := filepath.Join(root, "acme", "widgets")
	if err := os.MkdirAll(filepath.Join(clone, ".git"), 0o750); err != nil {
		t.Fatal(err)
	}
	for i := range paneuser.EntriesLogged + over {
		if err := os.WriteFile(filepath.Join(root, fmt.Sprintf("pane-left-entry-%d", i)), []byte("what the pane wrote"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var logs logtest.Buffer

	clones, err := paneUserActs{}.SharedClones(stateDir, paneuser.Entries{
		Log: jsonLogger(&logs), Message: "the backfill passed over an entry below the shared clones",
		Summary: "the backfill passed over more entries below the shared clones than it names",
	})

	if err != nil || len(clones) != 1 || clones[0].Clone != clone {
		t.Fatalf("the backfill read the clones %v (%v), want %s alone: what a pane left beside it stops nothing", clones, err, clone)
	}
	if named := loggedLines(t, logs.String(), "pane-left-entry-"); len(named) != paneuser.EntriesLogged {
		t.Errorf("the backfill named %d of the %d entries a pane left, want %d; the log reads:\n%s", len(named), paneuser.EntriesLogged+over, paneuser.EntriesLogged, logs.String())
	}
	if counted := loggedLines(t, logs.String(), `"`+paneuser.UnnamedEntriesKey+`"`); len(counted) != 1 || counted[0][paneuser.UnnamedEntriesKey] != float64(over) {
		t.Errorf("the backfill logged %d lines counting the entries it named no line for (%v), want one counting %d", len(counted), counted, over)
	}
}

// What a helper of the pane user's writes, the daemon reads into an error, or into a log line's
// error, cut to LineKept bytes with the bytes cut named, at every act and read that quotes it: the
// error the boot's credential fix-up answered, which the boot logs as it goes on; the kind of a
// line out of an act's order, which ends the act; why the pane user could not read an overlay,
// which the boot probe's refusal quotes; and the self-test's answer whose number is a megabyte,
// which the decode's error quotes whole. Each is a megabyte, as a pane may write it.
func TestAnErrorAHelperWroteReachesTheDaemonCutToTheBound(t *testing.T) {
	t.Parallel()
	const mark = "pane-chose:"
	wrote := mark + strings.Repeat("Q", 1<<20)
	ctx := context.Background()

	t.Run("the error the boot's credential fix-up answered", func(t *testing.T) {
		t.Parallel()
		cfg := config.Config{StateDir: t.TempDir(), Runtime: config.Runtime{Name: "tmux", Tmux: &config.Tmux{PaneUser: rigPaneUser.Name}}}
		acts := newPaneActs(paneUserOf(t, rigPaneUser, sayingSwitch{lines: []string{helperLine(t, paneuser.ActLine{Kind: paneuser.LineDone, Error: wrote})}}), nil, "")
		var logs logtest.Buffer

		if err := reconfigureCloneCredential(ctx, cfg, map[string]string{"git": realGit}, acts, jsonLogger(&logs)); err != nil {
			t.Fatalf("the boot's credential fix-up whose helper answered an error: %v", err)
		}

		ended := loggedLines(t, logs.String(), "did not finish")
		if len(ended) != 1 {
			t.Fatalf("the boot logged %d lines of its fix-up's end, want one; the log reads %d bytes", len(ended), len(logs.String()))
		}
		said, _ := ended[0]["error"].(string)
		paneusertest.CutToTheBound(t, said, mark, "Q", len(wrote))
	})

	t.Run("the kind of a line out of an act's order", func(t *testing.T) {
		t.Parallel()
		acts := newPaneActs(paneUserOf(t, rigPaneUser, sayingSwitch{lines: []string{helperLine(t, paneuser.ActLine{Kind: wrote})}}), nil, "")

		_, err := acts.Unprovisioned(ctx, workspace.Workspace{})

		if err == nil {
			t.Fatal("the read of a workspace whose helper wrote a line of no kind it knows answered no error, want the act ended")
		}
		paneusertest.CutToTheBound(t, err.Error(), mark, "Q", len(wrote))
	})

	t.Run("why the pane user could not read an overlay", func(t *testing.T) {
		t.Parallel()
		overlay := filepath.Join(t.TempDir(), "overlay.json")
		probe := paneUserProbe{
			host:    probeSwitch{why: wrote},
			account: rigPaneUser, cfg: config.Config{RoleConfigFiles: map[claim.Role][]string{claim.RoleTester: {overlay}}},
			lookup: lookup(nil),
		}

		err := probe.keys(ctx)

		if err == nil || !strings.Contains(err.Error(), overlay) {
			t.Fatalf("the probe answered %v, want the refusal of the overlay the pane user could not read", err)
		}
		paneusertest.CutToTheBound(t, err.Error(), mark, "Q", len(wrote))
	})

	t.Run("a self-test answer whose number is a megabyte", func(t *testing.T) {
		t.Parallel()
		line := `{"uid":` + strings.Repeat("7", 1<<20) + `}`
		decoded := json.Unmarshal([]byte(line), &paneuser.SelfTestAnswer{})
		if decoded == nil {
			t.Fatal("a uid of a megabyte of digits decoded as a self-test's answer, want the decode's refusal")
		}
		probe := paneUserProbe{host: sayingSwitch{lines: []string{line}}, account: rigPaneUser, lookup: lookup(nil)}

		err := probe.selfTest(ctx)

		if err == nil {
			t.Fatal("the self-test of an answer it cannot read answered no error")
		}
		paneusertest.CutToTheBound(t, err.Error(), "cannot unmarshal number", "7", len(decoded.Error()))
	})
}
