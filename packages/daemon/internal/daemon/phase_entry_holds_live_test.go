//go:build e2e

// The live proof's driver of the conflict state at the two moves of an issue into held that no row
// of its transition table makes: the hold of a failed claim (workflow's claimFailed) and the stop
// of a task by its owner (stop_task, workflow's stopTask), each on an issue whose task has a pull
// request, and then the start of the one task that a later version of the plan gives in place of
// the stopped task (workflow's startAtFirstStep). scripts/e2e/phase-entry-holds.sh builds this
// driver with `-tags e2e` and owns the nats-server and the PostgreSQL it runs against.
//
// Each of those writes passes through the workflow's writer of an issue with plan rows
// (putStanding), which logs workflow.PhaseEntryConflictLine once the write commits, with the moment
// of that commit; the move's own line, `workflow: a phase is held` at the failed claim's hold and
// `workflow: a task is stopped` at the stop, carries the same moment. The driver is the live
// driver of an owner's plan (newOwnerStepsLive, owner_steps_live_test.go) over two issues of one
// project: the real Dispatch this checkout builds, the whole daemon with dispatch_url at it, and a
// fake GitHub API that lists an issue's pull request from its implementer's completion on. The rig
// keeps the daemon's JSON log (stepRecordsRig.logs), which the driver reads with the reader of the
// conflict proofs (decisionLines, decision_lines_live_test.go) and holds each line to its exact set
// of keys (wantKeys). Every expected value comes from what the driver drove, from the move's own
// line of the same commit, or from the record read back from the store, never from the line under
// test. The rig's JSON handler writes each value as encoding/json does, which is how production's
// handler writes every value of this line, since none of them has a String or an Error method
// (workflow's decision_lines.go).
package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The daemon's lines of the moves this proof drives. The test spells the words itself, so a change
// to the daemon's words fails it.
const (
	// phaseHeldLine is the line of a failed claim's hold (workflow's claimFailed), stamped with the
	// moment of its commit.
	phaseHeldLine = "workflow: a phase is held"
	// taskStoppedLine is the line of a task's stop (workflow's stopTask), stamped with the moment of
	// its commit.
	taskStoppedLine = "workflow: a task is stopped"
	// taskRestartedLine is the line of the start of a stopped task, or of the task a later version
	// gives in its place, at its first step (workflow's startAtFirstStep), logged after the write
	// of the move in the same commit.
	taskRestartedLine = "workflow: a stopped task starts again at its first step"
)

// phaseEntryHoldsPlan is the plan each issue of the proof is given: one task a whose steps are the
// implementer and then the reviewer, so its pull request is open while its reviewer works.
var phaseEntryHoldsPlan = []string{"implementer", "reviewer"}

// replacementTaskBlock is the block that the later version of the second issue's plan inserts in
// place of the stopped task a: one task b on the same steps.
const replacementTaskBlock = ":::plan_task{#b steps=\"implementer reviewer\"}\nMake the change again, in place of the stopped task a.\n:::\n"

// phaseEntryHolds is one run of the proof: the live driver of an owner's plan over the run's two
// issues, the daemon's JSON log as the conflict proofs' reader keeps it, the plan document of each
// issue, and the refusal of every resume of the fake runtime while a failed claim is driven.
type phaseEntryHolds struct {
	*ownerStepsLive
	// kept is the rig's JSON log (stepRecordsRig.logs) as decisionLines keeps it, and fed is how
	// many bytes of that log kept has been handed.
	kept decisionLines
	fed  int
	// plans is the id of the plan document each issue was given, by issue.
	plans map[string]string
	// refusing says the fake runtime refuses each Resume it is asked for (refuseResume), and
	// refused counts the Resumes it refused.
	refusing atomic.Bool
	refused  atomic.Int64
}

// TestPhaseEntryHoldsLive drives the proof's checks against one booted daemon and one Dispatch,
// over two issues of one project, each given the plan `implementer reviewer`: both gates open while
// no pull request of either issue is recorded; the first issue's reviewer fails its claim in
// reviewing, which holds the issue; the second issue's task a is stopped in reviewing, and a later
// version of its plan gives task b in its place, which starts at its first step.
func TestPhaseEntryHoldsLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, in newOwnerStepsLive).
	h := &phaseEntryHolds{ownerStepsLive: newOwnerStepsLive(t, "scripts/e2e/phase-entry-holds.sh", 2), plans: map[string]string{}}
	// The hook is set once, before the run relaunches any claim: the fake reads it under its own
	// lock at each Resume, after the reads of its calls that the rig's construction made.
	h.rt.OnResume = h.refuseResume
	failed, stopped := h.issues[0].key, h.issues[1].key
	h.note("Dispatch %s (database of its own), project %s, issues %s and %s, each given the plan `%s`; daemon at dispatch_url %s",
		h.dispatch.base, h.cfg.Project, failed, stopped, strings.Join(phaseEntryHoldsPlan, " "), h.cfg.DispatchURL)
	h.check("no-entry-before-a-pull-request", func() {
		for _, key := range []string{failed, stopped} {
			h.on(key)
			h.gateOpensWithNoPullRequest()
		}
	})
	h.check("failed-claim-hold", func() {
		h.on(failed)
		h.failedClaimHolds()
	})
	var held entryAt
	h.check("stop-task-hold", func() {
		h.on(stopped)
		held = h.stopHolds()
	})
	h.check("replacement-first-step", func() {
		h.on(stopped)
		h.replacementStarts(held)
	})
}

// refuseResume is the fake runtime's hook at the start of each Resume (fake.Runtime.OnResume):
// while refusing is set it refuses the Resume, as a cluster that would not start the pod does, and
// counts it; otherwise the Resume goes on.
func (h *phaseEntryHolds) refuseResume(context.Context) error {
	if !h.refusing.Load() {
		return nil
	}
	h.refused.Add(1)
	return errors.New("the pod did not start")
}

// logged is every line of the daemon's JSON log that names an issue, oldest first: the bytes the
// rig's log holds now and kept has not been handed yet are handed to it, and kept reads them.
func (h *phaseEntryHolds) logged() []decisionLine {
	h.t.Helper()
	text := h.logs.String()
	_, _ = h.kept.Write([]byte(text[h.fed:]))
	h.fed = len(text)
	return h.kept.read(h.t)
}

// issueLines is every line of the daemon's JSON log that names the walk's issue, oldest first.
func (h *phaseEntryHolds) issueLines() []decisionLine {
	h.t.Helper()
	var lines []decisionLine
	for _, line := range h.logged() {
		if line.attrs["issue"] == h.key {
			lines = append(lines, line)
		}
	}
	return lines
}

// mark is how many lines naming an issue the daemon has written so far: a line whose place among
// them is the mark or later was written after the mark was taken.
func (h *phaseEntryHolds) mark() int {
	h.t.Helper()
	return len(h.logged())
}

// linesSince is each of lines written at mark or later, in their order.
func linesSince(lines []decisionLine, mark int) []decisionLine {
	var since []decisionLine
	for _, line := range lines {
		if line.at >= mark {
			since = append(since, line)
		}
	}
	return since
}

// awaitLine waits for the daemon's line of message about the walk's issue, written at mark or
// later, that match holds, and answers it. A second such line by then fails the test.
func (h *phaseEntryHolds) awaitLine(message string, mark int, match func(decisionLine) bool) decisionLine {
	t := h.t
	t.Helper()
	var found []decisionLine
	testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, fmt.Sprintf("the daemon's line %q of %s", message, h.key), func() bool {
		found = nil
		for _, line := range withMessage(linesSince(h.issueLines(), mark), message) {
			if match(line) {
				found = append(found, line)
			}
		}
		return len(found) > 0
	})
	if len(found) != 1 {
		t.Fatalf("the daemon wrote %d lines %q of %s, want one: %s", len(found), message, h.key, shownAll(found))
	}
	return found[0]
}

// entryAt is the walk's issue as the store holds it at one moment, read in one transaction: the
// issue, which is its tree's root; task, a task of the plan in force, and the place it stands at;
// the pull request record.Store.PullRequestOfTask answers for task, nil for none; how many pull
// requests the issue's tasks hold (TaskPullRequests); the line of phases its task walks
// (workflow.LineOf); its phases rows; and whether its tree lingers (record.TreeLingers).
type entryAt struct {
	issue   record.Issue
	task    string
	place   record.TaskPlace
	pr      *record.PullRequest
	prs     int
	line    []phase.Phase
	phases  []record.PhaseRow
	lingers bool
}

// readEntryAt is the walk's issue as the store holds it now, on task (entryAt).
func (h *phaseEntryHolds) readEntryAt(task string) entryAt {
	t := h.t
	t.Helper()
	at := entryAt{task: task}
	if err := store.TransactWith(context.Background(), h.st.Pool(), pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := h.records.Issue(ctx, tx, h.key)
		if err != nil {
			return err
		}
		if issue == nil {
			return fmt.Errorf("the store records no issue %s", h.key)
		}
		at.issue = *issue
		stored, err := h.records.Plan(ctx, tx, h.key, issue.Generation)
		if err != nil {
			return err
		}
		row, ok := stored.TaskOf(task)
		if !ok {
			return fmt.Errorf("the plan in force of %s holds no task %s", h.key, task)
		}
		at.place = row.Place
		if at.pr, err = h.records.PullRequestOfTask(ctx, tx, h.key, task); err != nil {
			return err
		}
		prs, err := h.records.TaskPullRequests(ctx, tx, h.key)
		if err != nil {
			return err
		}
		at.prs = len(prs)
		if at.line, err = workflow.LineOf(ctx, h.records, tx, *issue); err != nil {
			return err
		}
		if at.phases, err = h.records.Phases(ctx, tx, h.key); err != nil {
			return err
		}
		at.lingers, err = record.TreeLingers(ctx, h.records, tx, issue.Tree)
		return err
	}); err != nil {
		t.Fatalf("read the record of %s on task %s: %v", h.key, task, err)
	}
	return at
}

// entryKeys is the keys of PhaseEntryConflictLine for a write that moved the issue at holds from
// the phase from, as the record at holds them, less the entry, which the caller adds where the
// write's start raised one: the issue (issueKeys) on at's task; the pull request PullRequestOfTask
// answers for that task, its keys and its conflict state, each value of the state left out where
// the record holds none, and the whole pull request left out where it answers none; the line the
// task walks and the place it stands at; and whether the issue's tree lingers.
func entryKeys(at entryAt, from phase.Phase) map[string]any {
	keys := issueKeys(at.issue)
	keys["task"], keys["from"] = at.task, from
	if pr := at.pr; pr != nil {
		pullRequestKeys(keys, *pr)
		if pr.ConflictingHead != "" {
			keys["conflictingHead"] = pr.ConflictingHead
		}
		if pr.ConflictRead != nil {
			keys["conflictRead"] = pr.ConflictRead
		}
		mergeForwardKey(keys, pr.MergeForward)
		if !pr.StateReadAt.IsZero() {
			keys["stateReadAt"] = storedTime(pr.StateReadAt)
		}
	}
	keys["line"] = emptyIfNone(at.line)
	if at.place != (record.TaskPlace{}) {
		place := map[string]any{"kind": at.place.Kind}
		if at.place.Kind == record.PlaceStep {
			place["position"] = at.place.Position
		}
		keys["place"] = place
	}
	keys["treeLingers"] = at.lingers
	return keys
}

// pullRequestAtEntry is what PhaseEntryConflictLine names of a pull request: its keys and its
// conflict state.
type pullRequestAtEntry struct {
	Repo            string
	Number          int
	State           string
	Head            string
	Base            string
	ConflictingHead string
	ConflictRead    *record.ConflictRead
	MergeForward    *record.MergeForward
	StateReadAt     time.Time
}

// samePullRequest fails the test unless the pull request before names and the one after names are
// one pull request with the same keys and the same conflict state (pullRequestAtEntry). The proof
// reads the record once before it drives a move and once after it, and a value of the pull request
// is the record's at the move only where no write changed it between the two reads.
func (h *phaseEntryHolds) samePullRequest(what string, before, after entryAt) {
	t := h.t
	t.Helper()
	of := func(pr *record.PullRequest) *pullRequestAtEntry {
		if pr == nil {
			return nil
		}
		return &pullRequestAtEntry{Repo: pr.Repo, Number: pr.Number, State: string(pr.State), Head: pr.HeadSHA, Base: pr.Base,
			ConflictingHead: pr.ConflictingHead, ConflictRead: pr.ConflictRead, MergeForward: pr.MergeForward, StateReadAt: pr.StateReadAt}
	}
	if was, is := of(before.pr), of(after.pr); !reflect.DeepEqual(asJSON(t, was), asJSON(t, is)) {
		t.Fatalf("%s: the record read before the move holds the pull request %s, and the record read after it %s, so neither is the record at the move",
			what, compactJSON(was), compactJSON(is))
	}
}

// gateOpensWithNoPullRequest is the walk's issue given the plan `implementer reviewer` and its gate
// opened into implementing while the store holds no pull request of any of its tasks, since the
// fake GitHub API lists none before the implementer's step. The daemon logs the move
// (phaseChangedLine), and writes no PhaseEntryConflictLine for the issue, at that move or before
// it. A line of the move's commit is written before the move's own line, since the write of the
// issue registers it first, so the move's line read back says that commit's lines are all there.
func (h *phaseEntryHolds) gateOpensWithNoPullRequest() {
	t := h.t
	t.Helper()
	h.plans[h.key] = h.givePlan(phaseEntryHoldsPlan...)
	mark := h.mark()
	h.openGate(phase.Implementing)
	move := h.awaitLine(phaseChangedLine, mark, func(line decisionLine) bool { return line.attrs["to"] == string(phase.Implementing) })
	at := h.readEntryAt("a")
	if at.prs != 0 || at.pr != nil {
		t.Fatalf("the store holds %d pull requests of %s's tasks once its gate opened, want none: no step has opened one", at.prs, h.key)
	}
	if entries := withMessage(h.issueLines(), workflow.PhaseEntryConflictLine); len(entries) != 0 {
		t.Fatalf("the daemon wrote %d lines %q for %s, whose tasks hold no pull request, want none: %s",
			len(entries), workflow.PhaseEntryConflictLine, h.key, shownAll(entries))
	}
	h.note("read back: %s — the store holds no pull request of %s's tasks, and the daemon wrote no line %q for it",
		move.shown(), h.key, workflow.PhaseEntryConflictLine)
}

// reviewerWorks walks the walk's issue, standing in implementing, through its implementer's step,
// whose completion is the first moment the fake GitHub API lists the issue's pull request
// (runStep), into reviewing; waits for the store to hold that pull request as task a's; and has
// the reviewer take its task. It answers the record as the store then holds it on task a, which a
// move the caller drives next starts from.
func (h *phaseEntryHolds) reviewerWorks() entryAt {
	t := h.t
	t.Helper()
	h.runStep("implementer", answerPass, phase.Reviewing)
	testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "the store's pull request of "+h.key+"'s task a", func() bool {
		return h.readEntryAt("a").pr != nil
	})
	h.worker(claim.RoleReviewer).take()
	at := h.readEntryAt("a")
	if at.pr == nil || at.pr.Number != h.number {
		t.Fatalf("the store answers %s's task a the pull request %+v, want #%d, the one its implementer opened", h.key, at.pr, h.number)
	}
	h.note("%s walked its implementer's step into reviewing, and its reviewer took its task; the store answers task a the pull request %s#%d at head %s",
		h.key, at.pr.Repo, at.pr.Number, at.pr.HeadSHA)
	return at
}

// wantHeldEntry holds the move of the walk's issue into held, whose own line is move, driven after
// mark from before, the record read just before the move: the daemon wrote one
// PhaseEntryConflictLine for the issue since mark, stamped with move's time, and it carries exactly
// the keys of the record read back now (entryKeys) on before's task, whose pull request is the one
// before names: the issue held from the phase it stood in before, which move names too, and no
// entry, since no worker works held. It answers the record read back.
func (h *phaseEntryHolds) wantHeldEntry(what string, before entryAt, move decisionLine, mark int) entryAt {
	t := h.t
	t.Helper()
	entries := withMessage(linesSince(h.issueLines(), mark), workflow.PhaseEntryConflictLine)
	if len(entries) != 1 || !entries[0].time.Equal(move.time) {
		t.Fatalf("%s: the daemon wrote %d lines %q for %s since the move was driven, want one stamped %s, the time of its line %s: %s",
			what, len(entries), workflow.PhaseEntryConflictLine, h.key, move.time.Format(time.RFC3339Nano), move.shown(), shownAll(entries))
	}
	after := h.readEntryAt(before.task)
	from := before.issue.Phase
	if hold := after.issue.Hold; after.issue.Phase != phase.Held || hold == nil || hold.From != from || move.text(t, "from") != string(from) {
		t.Fatalf("%s: %s stands in %s with hold %+v after the move %s, want held from %s", what, h.key, after.issue.Phase, after.issue.Hold, move.shown(), from)
	}
	if after.pr == nil {
		t.Fatalf("%s: the store answers %s's task %s no pull request after the move, want the one it answered before", what, h.key, before.task)
	}
	h.samePullRequest(what, before, after)
	h.wantKeys(what, entries[0], entryKeys(after, from))
	return after
}

// failedClaimHolds is the hold of a failed claim on the walk's issue while its reviewer works
// (reviewerWorks): the reviewer's shim connection closes and the runtime reports its process gone,
// and the runtime refuses every relaunch of it, as sub_architect_live_test.go's failure step does,
// until its launch failures spend the claim's budget and the claim fails. The daemon then holds the
// issue from reviewing (workflow's claimFailed) and logs the hold (phaseHeldLine), and the move's
// PhaseEntryConflictLine is the one wantHeldEntry holds. The relaunches the runtime refused are all
// of the reviewer's claim, each a Resume of the session it registered.
func (h *phaseEntryHolds) failedClaimHolds() {
	t := h.t
	t.Helper()
	before := h.reviewerWorks()
	reviewer := h.worker(claim.RoleReviewer)
	booted := h.d.claim(reviewer.token)
	if booted.Locator == nil {
		t.Fatalf("%s is %s with no process recorded before its failure, want one running", reviewer.token, booted.State)
	}
	mark, calls := h.mark(), len(h.rt.Calls())
	h.refusing.Store(true)
	reviewer.closeConn()
	h.rt.Emit(runtime.Observation{Locator: *booted.Locator, Kind: runtime.Gone, Detail: "the driver ended the process"})
	var failed api.OperatorClaim
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the failure of "+string(reviewer.token), func() bool {
		failed = h.d.claim(reviewer.token)
		return failed.State == string(supervise.StateFailed)
	})
	h.refusing.Store(false)
	delete(h.claims, reviewer.token)
	var launches []string
	others := false
	for _, call := range h.rt.Calls()[calls:] {
		if call.Method == "Spawn" || call.Method == "Resume" {
			launches = append(launches, call.Method+" "+string(call.Spec.Claim))
			others = others || call.Method != "Resume" || call.Spec.Claim != reviewer.token
		}
	}
	if refused := h.refused.Load(); others || int64(len(launches)) != refused || failed.Budgets.LaunchFailures != h.cfg.LaunchFailureLimit {
		t.Fatalf("%s failed with %d launch failures of %d, and the runtime was asked %v and refused %d, want only Resumes of %s, each refused",
			reviewer.token, failed.Budgets.LaunchFailures, h.cfg.LaunchFailureLimit, launches, refused, reviewer.token)
	}
	h.note("drove the end of %s's process: its shim's connection closed and the runtime's report of it gone; the runtime refused its %d relaunches, and it failed with %d launch failures of %d",
		reviewer.token, len(launches), failed.Budgets.LaunchFailures, h.cfg.LaunchFailureLimit)
	held := h.awaitLine(phaseHeldLine, mark, func(line decisionLine) bool { return line.attrs["role"] == string(claim.RoleReviewer) })
	h.wantHeldEntry("the conflict state at the hold of "+h.key+" for its reviewer's failed claim", before, held, mark)
}

// stopHolds is the stop of the walk's issue's task a by its owner (stop_task, with its architect's
// grant) while its reviewer works (reviewerWorks). The daemon holds the issue for the stopped task
// from reviewing (workflow's stopTask) and logs the stop (taskStoppedLine), and the move's
// PhaseEntryConflictLine is the one wantHeldEntry holds. Once the reviewer's turn ends, the
// outbox's step_stop suspends it, and the walk forgets its claimant, as stopAtTesting does. It
// answers the record read back after the stop.
func (h *phaseEntryHolds) stopHolds() entryAt {
	t := h.t
	t.Helper()
	before := h.reviewerWorks()
	reviewer := h.worker(claim.RoleReviewer)
	mark := h.mark()
	status, body := h.d.request(http.MethodPost, "/legion/v1/tasks/stop", map[string]any{
		"grantId": h.worker(claim.RoleArchitect).grant(), "issue": h.key, "task": "a"}, false)
	if status != http.StatusOK {
		t.Fatalf("stop_task of %s's task a = %d %s, want 200", h.key, status, body)
	}
	h.note("POST /legion/v1/tasks/stop of %s's task a with its architect's grant: 200 %s", h.key, strings.TrimSpace(string(body)))
	stopped := h.awaitLine(taskStoppedLine, mark, func(line decisionLine) bool { return line.attrs["task"] == "a" })
	after := h.wantHeldEntry("the conflict state at the stop of "+h.key+"'s task a", before, stopped, mark)
	if after.issue.Hold.Reason != record.HoldTaskStopped {
		t.Fatalf("%s is held for %q after the stop of its task a, want %q", h.key, after.issue.Hold.Reason, record.HoldTaskStopped)
	}
	reviewer.endTurn()
	var last api.OperatorClaim
	testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "the step_stop of "+h.key+"'s reviewer", func() bool {
		last = h.d.claim(reviewer.token)
		return last.State == string(supervise.StateSuspended) && last.SuspendedBy == string(supervise.SuspendedByDaemon)
	})
	delete(h.claims, reviewer.token)
	h.note("read back: the outbox's step_stop suspended %s once its turn ended", reviewer.token)
	return after
}

// replacementStarts is a later version of the plan of the walk's issue, held for its stopped task
// a (held, the record read back after the stop), whose one task b replaces a: Dispatch stores
// version 2 with b inserted and version 3 with a deleted, and the architect gives version 3
// (register_plan), which the daemon takes. b starts at its first step, the implementer's, from held
// (workflow's startAtFirstStep), and the daemon writes one PhaseEntryConflictLine for that move,
// between the take's request and the move's own line (taskRestartedLine): implementing, from held,
// on task b, with the entry the implementer's start raised in the move's transaction, and with the
// pull request exactly as the store answers it for task b once the move committed
// (record.Store.PullRequestOfTask), or with none of its keys where the store answers none.
func (h *phaseEntryHolds) replacementStarts(held entryAt) {
	t := h.t
	t.Helper()
	what := "the conflict state at the start of " + h.key + "'s task b, which replaces its stopped task a"
	artifact := h.plans[h.key]
	h.editPlan(artifact, map[string]any{"op": "insert", "after": "end", "markdown": replacementTaskBlock}, 2)
	h.editPlan(artifact, map[string]any{"op": "delete", "block": "a"}, 3)
	mark, sent := h.mark(), time.Now()
	status, body := h.registerPlan(artifact, 3)
	if status != http.StatusOK {
		t.Fatalf("register_plan of %s's version 3, whose one task b replaces the stopped task a, = %d %s, want 200", h.key, status, body)
	}
	var taken api.PlanRegisterResponse
	decodeInto(t, "the answer of register_plan", body, &taken)
	if len(taken.Plan.Tasks) != 1 || taken.Plan.Tasks[0].ID != "b" {
		t.Fatalf("register_plan of %s's version 3 answered %s, want one task b", h.key, body)
	}
	h.note("Dispatch stored version 2 of %s's plan with task b inserted and version 3 with task a deleted; POST /legion/v1/plans/register of version 3: 200 %s",
		h.key, strings.TrimSpace(body))
	started := h.awaitLine(taskRestartedLine, mark, func(line decisionLine) bool { return line.attrs["task"] == "b" })
	entries := withMessage(linesSince(h.issueLines(), mark), workflow.PhaseEntryConflictLine)
	if len(entries) != 1 || entries[0].time.Before(sent) || entries[0].time.After(started.time) {
		t.Fatalf("%s: the daemon wrote %d lines %q for %s since version 3 was given at %s, want one stamped by then and no later than its line %s: %s",
			what, len(entries), workflow.PhaseEntryConflictLine, h.key, sent.Format(time.RFC3339Nano), started.shown(), shownAll(entries))
	}
	after := h.readEntryAt("b")
	if after.issue.Phase != phase.Implementing || after.issue.Hold != nil {
		t.Fatalf("%s: %s stands in %s with hold %+v after version 3, want implementing, the phase of task b's step 1, with no hold", what, h.key, after.issue.Phase, after.issue.Hold)
	}
	if after.pr != nil {
		h.samePullRequest(what, held, after)
	}
	fields := entryKeys(after, phase.Held)
	row := record.PhaseRowOf(after.phases, claim.RoleImplementer)
	// The store keeps the time an entry was raised to the microsecond, so the entry task b's start
	// raised stands at or after the take's request and no later than the move's commit.
	if row.Entry == 0 || row.EntryRaisedAt.Before(sent.Truncate(time.Microsecond)) || row.EntryRaisedAt.After(entries[0].time) {
		t.Fatalf("%s: the implementer's phases row holds entry %d raised at %s, want the entry task b's start raised, at or after %s and by %s",
			what, row.Entry, row.EntryRaisedAt.Format(time.RFC3339Nano), sent.Format(time.RFC3339Nano), entries[0].time.Format(time.RFC3339Nano))
	}
	fields["entry"], fields["entryRaisedAt"] = row.Entry, storedTime(row.EntryRaisedAt)
	h.wantKeys(what, entries[0], fields)
	answered := "none"
	if after.pr != nil {
		answered = fmt.Sprintf("%s#%d", after.pr.Repo, after.pr.Number)
	}
	h.note("read back: PullRequestOfTask(%s, b) answers %s once the start committed, which the line names; the line before it, task a's, named %s#%d",
		h.key, answered, held.pr.Repo, held.pr.Number)
}
