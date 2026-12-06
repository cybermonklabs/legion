//go:build e2e

// The production look's report goes through executePhaseOp and its real daemon client under
// bun, against a whole booted daemon and a real Dispatch of this checkout. The check identity
// and each look's id come from the task the fake runtime took, never from the store. Each
// outcome is read through the operator's own `legion state --json` command, and the check's
// close is read from the daemon's record of the check too.
//
// Look 1 reports pending with a wake ten minutes out. The driver then brings that wake's
// check_wake row due by SQL, as wakeComesDue (production_check_look_id_live_test.go) does, and
// the outbox runs it at its next periodic sweep of its lanes, which this rig leaves at the
// daemon's default period (outboxLease). The row starts the next look when it runs: workflow's
// checkWakeDue fences it on the wake the check records, never on the time.
// Look 2 of the same check reports pass with look 2's own id, and the check must close as
// recorded and the issue done.
//
// The control is this driver with look 2's pass not sent: lookCloseControlEnv set to
// lookCloseControl. It must fail at check-recorded-and-issue-done, the close wait.
// scripts/e2e/look-names-its-check.sh runs the proof, then the control, and judges both.
package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// lookCloseControlEnv names the driver's control, which scripts/e2e/look-names-its-check.sh sets
// for its second run. lookCloseControl, its one value, has the tester send no pass on look 2.
// Unset, the driver runs the proof.
const (
	lookCloseControlEnv = "LOOK_NAMES_ITS_CHECK_CONTROL"
	lookCloseControl    = "pass-not-sent"
)

func TestLookNamesItsCheckLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live).
	fixtureenv.Live(t)
	control := os.Getenv(lookCloseControlEnv)
	if control != "" && control != lookCloseControl {
		t.Fatalf("%s is %q: its one value is %s, the control that sends no pass on look 2; unset, the driver runs the proof",
			lookCloseControlEnv, control, lookCloseControl)
	}
	proof := newLiveProof(t, "scripts/e2e/look-names-its-check.sh")
	proof.cfg.ReviewRoundCap = 3
	root := liveCLICheckout(t)
	rig := newOwnerStepsRig(t, proof, startHandoffDispatch(t, root).scratchDispatch, 1,
		config.Project{ProductionCheck: claim.RoleTester})
	l := &ownerStepsClientLive{ownerStepsRig: rig, root: root}
	binary := filepath.Join(t.TempDir(), "legion")
	build := exec.Command("go", "build", "-o", binary, "./cmd/legion")
	build.Dir = filepath.Join(root, "packages/daemon")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build legion: %v\n%s", err, out)
	}
	home := t.TempDir()
	state := func() api.Issue {
		t.Helper()
		command := exec.Command(binary, "state", "--json")
		command.Dir = home
		command.Env = append(os.Environ(), "HOME="+home, "LEGION_DAEMON_URL="+rig.d.base)
		out, err := command.CombinedOutput()
		if err != nil {
			t.Fatalf("legion state --json: %v\n%s", err, out)
		}
		var got api.State
		if err := json.Unmarshal(out, &got); err != nil {
			t.Fatalf("decode legion state --json: %v\n%s", err, out)
		}
		issue, ok := got.Issues[rig.key]
		if !ok {
			t.Fatalf("legion state --json enumerates no issue %s", rig.key)
		}
		return issue
	}
	l.givePlan("implementer", "tester")
	l.openGate(phase.Implementing)
	l.walkSteps([]string{"implementer", "tester"})
	tester := l.worker(claim.RoleTester)
	opened, lookID := l.lookOpens(tester)
	l.check("state-lists-the-open-check", func() {
		got := state()
		if len(got.ProductionChecks) != 1 || !got.ProductionChecks[0].OpenedAt.Equal(opened) || !got.ProductionChecks[0].LookOpen {
			t.Fatalf("legion state --json productionChecks = %+v, want the open look of the check opened at %s", got.ProductionChecks, opened)
		}
		l.note("legion state --json lists the open production check at %s", opened.Format(time.RFC3339Nano))
	})
	l.check("control-client-look-unnamed", func() {
		// Without check_opened_at the plugin prepares the tester's phase completion.
		report := l.report(tester)
		report["commit"] = stepRecordsHead
		outcome := l.client(root, tester, "handoff_complete", map[string]any{"summary": "looked", "verdict": "pass"}, report)
		if err := refused(outcome, http.StatusConflict, "CHECK_LOOK_NOT_SERVED"); err != nil {
			t.Fatal(err)
		}
		got := state()
		if got.Phase != phase.Verifying || got.Check == nil || got.Check.Looks != 1 || !got.Check.LookOpen || !got.Check.OpenedAt.Equal(opened) {
			t.Fatalf("after unnamed report: phase %s, check %+v; want the named issue's first look still open", got.Phase, got.Check)
		}
		l.note("unnamed report: %s; legion state --json: look 1 still open at %s", outcome, got.Check.OpenedAt.Format(time.RFC3339Nano))
	})
	l.check("client-look-named", func() {
		wake := time.Now().UTC().Add(10 * time.Minute).Truncate(time.Microsecond)
		outcome := l.client(root, tester, "handoff_complete", map[string]any{"summary": "the deploy has not run", "verdict": "pending",
			"wake_at": wake.Format(time.RFC3339Nano), "check_opened_at": opened.Format(time.RFC3339Nano), "look_id": lookID}, nil)
		if err := stopTaken(outcome); err != nil {
			t.Fatalf("named look's report: %v", err)
		}
		got := state()
		if got.Phase != phase.Verifying || got.Check == nil || got.Check.Looks != 1 || got.Check.LookOpen || !got.Check.OpenedAt.Equal(opened) || !got.Check.NextWakeAt.Equal(wake) {
			t.Fatalf("after named report: phase %s, check %+v; want look 1 retired on its open check with next wake %s", got.Phase, got.Check, wake)
		}
		l.note("named report: %s; legion state --json: check open, lookOpen false, nextWakeAt %s", outcome, got.Check.NextWakeAt.Format(time.RFC3339Nano))
	})
	var nextID string
	l.check("next-look-of-the-same-check", func() {
		// The tester ends look 1's turn with its report, and the daemon suspends the claim
		// until its next look (workflow's endLookPending).
		tester.endTurn()
		tester.waitState(supervise.StateSuspended)
		woken, err := rig.st.Pool().Exec(context.Background(), "update outbox set next_at = now() where issue = $1 and kind = $2",
			rig.key, string(record.OutboxKindCheckWake))
		if err != nil {
			t.Fatalf("bring the check_wake row of %s due: %v", rig.key, err)
		}
		if woken.RowsAffected() != 1 {
			t.Fatalf("%d check_wake rows of %s stood in the outbox, want the one row look 1's pending named", woken.RowsAffected(), rig.key)
		}
		prompt, told := tester.receiveWithin(stepRecordsWait, rig.reattach)
		if !told {
			t.Fatalf("%s's tester was told nothing within %s of its wake coming due: its claim is %s, and the daemon launched it %v",
				rig.key, stepRecordsWait, rig.d.claim(tester.token).State, rig.launchesOfRole(claim.RoleTester))
		}
		// A resumed session is first told why its process ended, and the check's task follows.
		if lead := "Production check of " + rig.key + ":"; !strings.HasPrefix(prompt.Message, lead) && !strings.Contains(prompt.Message, "\n\n"+lead) {
			t.Fatalf("%s's tester was told %q, want the next look of the production check", rig.key, prompt.Message)
		}
		tester.answer()
		tester.startTurn(prompt)
		again, err := checkOpenedAt(prompt.Message)
		if err != nil {
			t.Fatalf("the next look's task %v: %s", err, prompt.Message)
		}
		if !again.Equal(opened) {
			t.Fatalf("the next look's task names the check opened at %s, want %s, the check of look 1", again.Format(time.RFC3339Nano), opened.Format(time.RFC3339Nano))
		}
		if nextID, err = lookIDOf(prompt.Message); err != nil {
			t.Fatalf("the next look's task %v: %s", err, prompt.Message)
		}
		if nextID == lookID {
			t.Fatalf("the next look's task gives look 1's id, want an id of the next look's own")
		}
		got := state()
		if got.Phase != phase.Verifying || got.Check == nil || got.Check.Looks != 2 || !got.Check.LookOpen || !got.Check.OpenedAt.Equal(opened) {
			t.Fatalf("after the next look's task: phase %s, check %+v; want look 2 open on the check opened at %s", got.Phase, got.Check, opened.Format(time.RFC3339Nano))
		}
		l.note("the wake's row run: the tester's session %s resumed with the task of the check opened at %s and a look id of its own; legion state --json: look %d open",
			tester.session, again.Format(time.RFC3339Nano), got.Check.Looks)
	})
	// The tester ends look 2's turn in both runs, as Oh My Pi ends a turn whether a report went out
	// or not: right after the pass, as reportLook (plan_production_check_test.go) ends it.
	if control == "" {
		l.check("next-look-reports-pass", func() {
			outcome := l.client(root, tester, "handoff_complete", map[string]any{"summary": "production holds every requirement", "verdict": "pass",
				"check_opened_at": opened.Format(time.RFC3339Nano), "look_id": nextID}, nil)
			if err := stopTaken(outcome); err != nil {
				t.Fatalf("look 2's pass: %v", err)
			}
			tester.endTurn()
			l.note("look 2's pass with look 2's id: %s", outcome)
		})
	} else {
		tester.endTurn()
		l.note("control %s: the tester sends no pass on look 2, so the close wait below must give up", control)
	}
	l.check("check-recorded-and-issue-done", func() {
		var got api.Issue
		var closed record.ProductionCheck
		// Each poll reads the check's record, and runs the operator's CLI only once that record
		// reads the check closed as recorded on look 2. A wait that gives up runs the CLI once, for
		// its failure line.
		if !testwait.Holds(stepRecordsWait, 500*time.Millisecond, func() bool {
			closed = readCheckOpenedAt(t, rig.st.Pool(), rig.records, record.ProductionCheck{Issue: rig.key, OpenedAt: opened})
			if !closed.Open() && closed.Outcome == record.CheckRecorded && closed.Looks == 2 {
				got = state()
				return got.Phase == phase.Done && got.Check == nil && len(got.ProductionChecks) == 0
			}
			return false
		}) {
			got = state()
			t.Fatalf("the close wait gave up after %s: the record of the check opened at %s reads outcome %q on look %d (look open %t), and legion state --json shows %s in %s with check %+v; want the check closed as %s on look 2 and %s done with no open check",
				stepRecordsWait, opened.Format(time.RFC3339Nano), closed.Outcome, closed.Looks, closed.LookOpen, rig.key, got.Phase, got.Check, record.CheckRecorded, rig.key)
		}
		l.note("the record of the check opened at %s: closed as %s on look %d; legion state --json: %s in %s with no open check",
			opened.Format(time.RFC3339Nano), closed.Outcome, closed.Looks, rig.key, got.Phase)
	})
}
