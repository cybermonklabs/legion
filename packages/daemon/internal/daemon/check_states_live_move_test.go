//go:build e2e

package daemon

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const statesTellsGroup = "dispatch-tells"

func init() {
	registerStatesCase(statesCase{Name: statesTellsGroup, Order: 30, Stack: []string{statesTesterPaneStack}, Repo: liveRepo,
		Issues: []statesIssueSpec{{row: statesTellsGroup, title: "Dispatch tells the daemon each check state it stores", verification: statesTesterVerification}},
		Panes:  (*statesProof).tellsPaneTargets, Run: (*statesProof).dispatchTells})
}

func (r *statesProof) tellsPaneTargets() []statesPaneTarget {
	issue := r.issues[statesTellsGroup][0]
	pull := issue.pullAt(issue.head("opened"), time.Now())
	pull.repo = liveRepo
	return []statesPaneTarget{{issue: issue, pull: pull, calls: []map[string]any{statesCompletion(issue, pull.head, "pass")}}}
}

func (r *statesProof) dispatchTells() {
	started := time.Now()
	fmt.Printf("== %s\n", statesTellsGroup)
	failed := len(r.failed)
	issue := r.issues[statesTellsGroup][0]
	pane := r.paneFor(issue)
	r.row("held", func() { r.tellsHeld(issue, pane) })
	r.row("verdict-decides", func() { r.tellsVerdictDecides(issue, pane) })
	if len(r.failed) > failed {
		fmt.Printf("FAIL %s: the rows %s failed\n", statesTellsGroup, strings.Join(r.failed[failed:], ", "))
		return
	}
	fmt.Printf("ok %s (%ds)\n", statesTellsGroup, int(time.Since(started).Seconds()))
}

func (r *statesProof) tellsHeld(issue *statesIssue, pane *statesPane) {
	head := pane.target.pull.head
	r.open(issue, head, time.Now())
	r.note("posted the opened delivery of %s's pull request #%d at H1 %.12s to the listener", issue.key, issue.number, head)
	r.appWait("head-set", func() (bool, string) {
		state, reason, _, held := r.publishedState(issue.key, "k1", head)
		return held && state == "no" && reason == "no_result", fmt.Sprintf("Dispatch stores k1 at %.12s as %q for %q (held %t), want no for no_result", head, state, reason, held)
	})

	started := time.Now()
	id := r.paneResult(pane, issue, "k1", "fail", head)
	r.note("the tester recorded the fail %s of k1 at %.12s with `dispatch result` as its session %s", id, head, pane.session)
	r.appWait("states-stored", func() (bool, string) {
		state, reason, _, held := r.publishedState(issue.key, "k1", head)
		return held && state == "no" && reason == "fail", fmt.Sprintf("Dispatch stores k1 at %.12s as %q for %q (held %t), want no for fail", head, state, reason, held)
	})

	var line loggedRecord
	if !testwait.Holds(statesWithin+statesLate, 100*time.Millisecond, func() bool {
		lines := r.heldAfter(issue, "k1", head, "no", "fail", started)
		if len(lines) > 0 {
			line = lines[0]
		}
		return len(lines) > 0
	}) {
		r.fail("held", "the daemon's log holds no %q line for %s, k1, %.12s, no and fail %s after the result's write",
			statesHeldLine, issue.key, head, statesWithin+statesLate)
	}
	took := line.at.Sub(started)
	if took > statesWithin {
		r.fail("held-within", "the daemon logged %q for k1 at %.12s %s after the start of the result's write, past the bound of %s",
			statesHeldLine, head, took.Round(time.Millisecond), statesWithin)
	}
	r.note("read back: the daemon logged %q for %s, k1, %.12s, no and fail %s after the start of the result's write (bound %s)",
		statesHeldLine, issue.key, head, took.Round(time.Millisecond), statesWithin)

	if held, ok := r.daemonHolds(issue.key, liveRepo, head, "k1"); !ok || held.State != "no" || held.Reason != "fail" {
		r.fail("daemon-holds", "the daemon's store holds k1 at %.12s as %+v (held %t), want no for fail", head, held, ok)
	}
	events := r.bus.statesOf(issue.key, "k1", head, started)
	carried := false
	for _, event := range events {
		carried = carried || event.state == "no" && event.reason == "fail"
	}
	if !carried {
		r.fail("state-event", "the broker carried no check.state_changed of k1 at %.12s no for fail after the write: %s", head, eventLines(events))
	}
	r.note("read back: the daemon's store holds k1 at %.12s no for fail, and the broker carried Dispatch's event of it: %s", head, eventLines(events))
}

func (r *statesProof) tellsVerdictDecides(issue *statesIssue, pane *statesPane) {
	head := pane.target.pull.head
	result, moment := r.releaseCall(pane.calls[0])
	if result.isError || strings.Contains(result.text, statesVerdictNotTaken) {
		r.fail("completion", "the tester's legion tool answered its completion with the verdict pass (error %t): %s", result.isError, result.text)
	}
	r.note("the tester's legion tool completed testing with the verdict pass: %s", result.text)
	records := r.testRecords(issue)
	if len(records) == 0 {
		r.fail("no-serial", "Dispatch holds no test record of %s after the completion", issue.key)
	}
	var stored *int64
	if err := r.dispatchDB.QueryRow(context.Background(), `select check_states_serial from handoffs where id = $1::uuid`, records[0].ID).Scan(&stored); err != nil {
		r.t.Fatalf("read the serial of %s's test record %s: %v", issue.key, records[0].ID, err)
	}
	if stored != nil {
		r.fail("no-serial", "Dispatch stores the check states serial %d with %s's test record %s, want none", *stored, issue.key, records[0].ID)
	}
	r.note("read back: Dispatch holds %s's test record %s version %d, which the daemon wrote from the report, with no check states serial", issue.key, records[0].ID, records[0].Version)
	r.movesTo(issue, phase.Reviewing, "reviewing", moment)
	if state, reason, _, held := r.publishedState(issue.key, "k1", head); !held || state != "no" || reason != "fail" {
		r.fail("still-fail", "Dispatch stores k1 at %.12s as %q for %q (held %t) after the move, want no for fail", head, state, reason, held)
	}
	r.note("read back: k1 at %.12s is still stored no for fail: the tester's verdict moved %s", head, issue.key)
}

func (r *statesProof) heldAfter(issue *statesIssue, check, head, state, reason string, from time.Time) []loggedRecord {
	var out []loggedRecord
	for _, line := range r.engineHeld(issue.key, check, head, state) {
		if line.Attrs["reason"] == reason && !line.at.Before(from) {
			out = append(out, line)
		}
	}
	return out
}
