package workflowcore_test

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core"
	composed "github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	engine "github.com/sjawhar/legion/daemon/internal/workflow"
)

// scripted is a composed runner of a new adapter over a step that leaves the state as mutate makes
// of a copy of it and emits effects, each under the next id (workflowcore.ScriptedRunner): the
// adapter's Load, Save and Carry run over Postgres as the core's step drives them, for an effect or
// a field whose case the core's own tests hold. As the core's owe opens its obligation right after
// it (stepping.owe, and the agent wait's open), an Open with no episode takes the id of the effect
// before it, and an Open with no owner takes the issue's owner.
func (r *rig) scripted(mutate func(*workflow.State), effects ...workflow.Effect) *corerun.Runner[composed.WorkflowState, composed.WorkflowEvent, composed.WorkflowEffect] {
	step := func(s workflow.State, _ workflow.Event) (workflow.State, []workflow.Effect) {
		next := clone(r.t, s)
		if mutate != nil {
			mutate(&next)
		}
		emitted := make([]workflow.Effect, len(effects))
		for i, f := range effects {
			next.LastEffect++
			f.ID = next.LastEffect
			if f.Kind == workflow.EffectOpen && f.Open.Episode == 0 && i > 0 {
				f.Open.Episode = int64(emitted[i-1].ID)
			}
			if f.Kind == workflow.EffectOpen && f.Open.Owner == "" {
				f.Open.Owner = next.Owner
			}
			emitted[i] = f
		}
		return next, emitted
	}
	return workflowcore.ScriptedRunner(r.facts, r.adapter(), step).WithClock(r.clock)
}

// opens is the Open the core emits right after owing o (stepping.owe): o's step obligation, under
// the delivery bound.
func opens(o workflow.Owe) workflow.Effect {
	return workflow.Effect{Kind: workflow.EffectOpen, Open: core.Open{Kind: workflow.ObligationStep,
		Subject: fmt.Sprintf("%s/%s/%d/%s/%d", issueKey, o.Task, o.Place, o.Role, o.Entry), WorkLimit: core.DeliverBound}}
}

// waitOpens is the Open the core emits right after an agent wait of o (agent_wait.go): the start
// obligation of its agent wait, under the start bound.
func waitOpens(o workflow.Owe) workflow.Effect {
	return workflow.Effect{Kind: workflow.EffectOpen, Open: core.Open{Kind: "start",
		Subject: fmt.Sprintf("%s/%s/%d/%s/agent-wait", issueKey, o.Task, o.Place, o.Role), WorkLimit: core.StartBound}}
}

// carry applies, under key, the scripted step of mutate and effects.
func (r *rig) carry(key string, mutate func(*workflow.State), effects ...workflow.Effect) {
	r.t.Helper()
	if _, err := r.scripted(mutate, effects...).Apply(r.t.Context(), issueKey, key, workflowcore.Event(issueKey, workflow.Event{})); err != nil {
		r.t.Fatalf("apply %s: %v", key, err)
	}
}

func clone(t *testing.T, s workflow.State) workflow.State {
	body, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	var copied workflow.State
	if err := json.Unmarshal(body, &copied); err != nil {
		t.Fatal(err)
	}
	return copied
}

// payloads is the payload of each outbox row of the issue of kind, in order, decoded as T.
func payloads[T any](r *rig, kind record.OutboxKind) []T {
	r.t.Helper()
	rows, err := r.pool.Query(r.t.Context(), `select payload from outbox where issue = $1 and kind = $2 order by id`, issueKey, string(kind))
	if err != nil {
		r.t.Fatal(err)
	}
	bodies, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil {
		r.t.Fatal(err)
	}
	var decoded []T
	for _, body := range bodies {
		var v T
		if err := json.Unmarshal(body, &v); err != nil {
			r.t.Fatal(err)
		}
		decoded = append(decoded, v)
	}
	return decoded
}

// completed writes row as the completed phases row of its role on task default.
func (r *rig) completed(row record.PhaseRow) {
	r.t.Helper()
	row.Issue, row.StepTask, row.CompletedAt = issueKey, "default", epoch.Add(-time.Minute)
	r.write(func(ctx context.Context, tx pgx.Tx) error { return record.NewStore().PutPhase(ctx, tx, row) })
}

// A post, a role message and a tell reach the issue's message, role message and kept prompt rows
// as the core words them.
func TestAPostARoleMessageAndATellReachTheirRows(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Reviewing, nil)
	r.carry("messages", nil,
		workflow.Effect{Kind: workflow.EffectPost, Message: workflow.Message{Body: "the cap is reached"}},
		workflow.Effect{Kind: workflow.EffectRoleMessage, Message: workflow.Message{To: "legion-legion-legion-208-reviewer", Body: "the head is stuck"}},
		workflow.Effect{Kind: workflow.EffectTell, Tell: workflow.Tell{Claim: "legion-legion-legion-208-implementer", Role: "implementer", Task: "default", Why: "take head h2"}})
	if got := payloads[record.MessagePost](r, record.MessagePost{}.OutboxKind()); len(got) != 1 || got[0].Body != "the cap is reached" {
		t.Errorf("the issue's posts = %+v, want the cap's", got)
	}
	if got := payloads[record.RoleMessage](r, record.RoleMessage{}.OutboxKind()); !reflect.DeepEqual(got,
		[]record.RoleMessage{{Role: "legion-legion-legion-208-reviewer", Body: "the head is stuck"}}) {
		t.Errorf("the issue's role messages = %+v, want the reviewer's", got)
	}
	if got := payloads[record.CapPrompt](r, record.CapPrompt{}.OutboxKind()); !reflect.DeepEqual(got,
		[]record.CapPrompt{{Role: claim.RoleImplementer, Claim: "legion-legion-legion-208-implementer", Body: "take head h2"}}) {
		t.Errorf("the issue's kept prompts = %+v, want the implementer's", got)
	}
}

// A notice carries the role, the phase, the summary, the verdict and the topic the core names.
func TestANoticeCarriesWhatTheCoreNames(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Reviewing, nil)
	r.carry("notices", nil,
		workflow.Effect{Kind: workflow.EffectNotice, Notice: workflow.Notice{Kind: workflow.NoticePhaseFinished, Task: "default", Place: 3,
			Role: "tester", Phase: workflow.Testing, Summary: "tests pass", Verdict: "pass", Topic: "notifications.role.t"}})
	want := []record.Notice{
		{Kind: "phase-finished", Role: claim.RoleTester, Phase: phase.Testing, Summary: "tests pass", Verdict: "pass", Topic: "notifications.role.t"}}
	if got := payloads[record.Notice](r, "notice"); !reflect.DeepEqual(got, want) {
		t.Fatalf("the issue's notices = %+v, want %+v", got, want)
	}
}

// A merge-state read is asked of GitHub once the apply commits.
func TestAMergeStateReadIsAskedOnCommit(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Reviewing, nil)
	r.carry("read", nil, workflow.Effect{Kind: workflow.EffectReadMergeState, Read: workflow.PullRequestKey{Repo: "sjawhar/legion", Number: 42}})
	select {
	case got := <-r.reads:
		if got != (engine.PullRequestKey{Repo: "sjawhar/legion", Number: 42}) {
			t.Fatalf("the merge state read was of %+v, want sjawhar/legion#42", got)
		}
	default:
		t.Fatal("no merge state read was asked after the apply committed")
	}
}

// An ancestry read the attestation waits for is queued once, however many applies ask it.
func TestAnAttestationReadIsQueuedOnce(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Reviewing, nil)
	read := workflow.Effect{Kind: workflow.EffectReadInputs, Inputs: workflow.ReadInputs{Task: "default", Attempt: 2, Position: 4, Entry: 1}}
	r.carry("read-1", nil, read)
	r.carry("read-2", nil, read)
	want := []record.TaskBranch{{Generation: 7, Task: "default", Attempt: 2, ReadAttestations: true, AttestationPosition: 4, AttestationEntry: 1}}
	if got := payloads[record.TaskBranch](r, record.TaskBranch{}.OutboxKind()); !reflect.DeepEqual(got, want) {
		t.Fatalf("the issue's branch rows = %+v, want the one read %+v", got, want)
	}
}

// A join queues the join of the task's needs at the core's attempt and keeps the start it holds on
// the task's row.
func TestAJoinQueuesTheJoinAndKeepsItsStart(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Implementing, nil)
	r.carry("join", func(s *workflow.State) {
		s.Tasks[0].Wait, s.Tasks[0].JoinAttempt = workflow.WaitJoin, s.Tasks[0].JoinAttempt+1
	},
		workflow.Effect{Kind: workflow.EffectJoin, Join: workflow.Join{Task: "default", Attempt: 1, Role: "implementer", Place: 2,
			Phase: workflow.Implementing, From: workflow.Testing, Reason: "input b failed"}})
	if got := payloads[record.TaskBranch](r, record.TaskBranch{}.OutboxKind()); !reflect.DeepEqual(got, []record.TaskBranch{{Generation: 7, Task: "default", Attempt: 1}}) {
		t.Errorf("the issue's branch rows = %+v, want the join of attempt 1", got)
	}
	if n := r.count(`select count(*) from plan_tasks where issue = $1 and task = 'default' and start_reason = 'input b failed'
		and step_wait_from = 'testing' and start_moved_back`, issueKey); n != 1 {
		t.Errorf("tasks keeping the join's start = %d, want 1", n)
	}
}

// The retro's rating reaches the record of the task's retro, and a late report the record of the
// run its claim's entry ended.
func TestTheRetrosRatingAndALateReportReachTheirStepRecords(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Planning, nil)
	r.seedEntry(claim.RolePlanner, record.RunEntry{Entry: 1, Task: "plan", Given: "plan"})
	planner := runOf(t, r.load(workflow.Event{}), string(claim.RolePlanner))
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update step_starts set run = 'ended', end_commit = 'c1' where issue = $1 and role = 'planner'`, issueKey)
		return err
	})
	r.carry("records", nil,
		workflow.Effect{Kind: workflow.EffectRateRetro, Step: workflow.StepRecord{Task: "default", Place: 6, Role: "implementer", Rating: 4, Reason: "it fit"}},
		workflow.Effect{Kind: workflow.EffectReportStep, Step: workflow.StepRecord{Task: "default", Place: 1, Role: "planner", Claim: planner.Claim,
			Entry: 1, Record: "rec-late"}})
	var rated, reported int
	for _, write := range payloads[record.StepRecord](r, record.StepRecord{}.OutboxKind()) {
		switch {
		case write.PlanRating != nil && *write.PlanRating == (record.PlanRating{Rating: 4, Reason: "it fit"}) && write.Kind == string(record.PlaceRetro):
			rated++
		case write.Report != nil && *write.Report == "rec-late" && write.Role == "planner" && write.Step == 1:
			reported++
		}
	}
	if rated != 1 || reported != 1 {
		t.Fatalf("the retro's rated records = %d and the planner's reported records = %d, want 1 of each", rated, reported)
	}
}

// A late review tells the worker of the input the report it carries and reads no row: the step that
// emitted it may have joined the reviewed task again, which leaves the reviewer's row its
// completion alone (the core's rejoinedRow), as written here. The message carries the test's own
// data unchanged: the report's body, the review's reason, the summary, the session and the head.
// The fault it catches: a carrier that reads the report back from that row, finds none and fails
// the apply.
func TestALateReviewTellsTheReviewersReport(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Reviewing, nil)
	report := workflow.Handoff{Word: "review", Version: 2, Role: "reviewer", Session: "ses-reviewer", Head: "h4", Summary: "two findings", Body: `{"findings":2}`,
		Record: "rec-review"}
	r.completed(record.PhaseRow{Role: claim.RoleReviewer, Claim: "legion-legion-legion-208-reviewer", StepPlace: 4})
	r.carry("late", nil, workflow.Effect{Kind: workflow.EffectLateReview, Late: workflow.LateReview{Claim: "legion-legion-legion-208-implementer",
		Role: "implementer", Task: "default", Reviewed: "default", Report: report, ReviewHead: "h5", ReviewBody: "fix the empty list"}})
	got := payloads[record.CapPrompt](r, record.CapPrompt{}.OutboxKind())
	if len(got) != 1 || got[0].Claim != "legion-legion-legion-208-implementer" || got[0].Role != claim.RoleImplementer {
		t.Fatalf("the issue's kept prompts = %+v, want one, to the implementer", got)
	}
	for _, mark := range []string{`{"findings":2}`, "fix the empty list", "two findings", "ses-reviewer", "h4"} {
		if !strings.Contains(got[0].Body, mark) {
			t.Errorf("the implementer is told %q, want %q in it unchanged", got[0].Body, mark)
		}
	}
}

// An owed task carries the move's reason into the task its start gives, and the return of a failed
// input the attesting step's report as its reason; the start of each waits for the move's end. The
// settle's last pass returns a task whose own head's read lacks an input, or that cannot be read
// (returnLacking), carrying no report: its start reads no row. Such a task gets main's words
// (cybermonklabs/legion#9982, workflow/attestation.go:787-808 at 22fa0ba1): the inputs not contained
// as key=head, sorted as main sorts those strings, or that its step has no run in this generation;
// one that names neither names the task's own head. Each return of a failed input is a move back, as
// the core owes it (returnInput enters the task moved back, core/workflow/attest.go:912-915), which
// is how the carrier tells a return that carries no report from a forward move (reportOf).
func TestAnOwedTaskCarriesTheMovesReason(t *testing.T) {
	t.Parallel()
	planned := workflow.Handoff{Word: "plan", Version: 1, Role: "planner", Session: "ses-planner", Head: "c1", Summary: "planned", Body: planBody}
	for _, tc := range []struct {
		name   string
		report workflow.Handoff
		failed workflow.FailedInput
		reason string
		says   string
		not    string
	}{
		{name: "a move's reason", report: planned, reason: "fix the parser", says: "fix the parser"},
		{name: "a failed input", report: planned, failed: workflow.FailedInput{Task: "default", Place: 1, Input: "b", Head: "h0"},
			says: "task default step 1 failed input b at h0: "},
		{name: "a return that carries no report", failed: workflow.FailedInput{Task: "default", Place: 1, Input: "default", Head: "h0"},
			says: "task default step 1 failed its own head h0", not: "failed input"},
		{name: "a read lacking an input", failed: workflow.FailedInput{Task: "default", Place: 1, Input: "default", Head: "h1",
			Lacking: []workflow.Input{{Key: "a", Head: "head-a"}}},
			says: "task default head h1 does not contain every input it needs: inputs not contained: a=head-a. " +
				"Merge those heads into the task's branch, keep your own commits, and hand off again."},
		// The core names the inputs in key order (a before a-b); main sorts the key=head strings, where
		// '-' sorts before '='.
		{name: "a read lacking inputs, sorted as main sorts them", failed: workflow.FailedInput{Task: "default", Place: 1,
			Input: "default", Head: "h1", Lacking: []workflow.Input{{Key: "a", Head: "head-a"}, {Key: "a-b", Head: "head-ab"}}},
			says: "inputs not contained: a-b=head-ab, a=head-a."},
		{name: "no read can serve it", failed: workflow.FailedInput{Task: "default", Place: 1, Input: "default", Head: "h1", Unread: true},
			says: "task default head h1 cannot be read for its inputs: its step has no run in this generation of the issue. " +
				"Make sure the task's branch contains every input it needs, keep your own commits, and hand off again."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, phase.Planning, nil)
			r.seedEntry(claim.RolePlanner, record.RunEntry{Entry: 1, Task: "plan", Given: "plan"})
			r.completed(record.PhaseRow{Role: claim.RolePlanner, Claim: "legion-legion-legion-208-planner", StepPlace: 1, HandoffCommit: "c1",
				Summary: "planned", HandoffRecord: "rec-plan", HandoffVersion: 1, HandoffReport: planBody, HandoffSession: "ses-planner"})
			s := r.load(workflow.Event{})
			implementer := s.Tasks[0].Line[1].Claim
			owe := workflow.Owe{Claim: implementer, Role: "implementer", Task: "default", Place: 2, Phase: workflow.Implementing, Entry: 1,
				MovedBack: tc.failed.Input != "", Report: tc.report, Reason: tc.reason, Failed: tc.failed}
			r.carry("move", func(s *workflow.State) { s.Tasks[0].At = 2 },
				workflow.Effect{Kind: workflow.EffectOweTask, Owe: owe}, opens(owe),
				workflow.Effect{Kind: workflow.EffectEndStep, Step: workflow.StepRecord{Task: "default", Place: 1, Role: "planner", Entry: 1,
					Result: workflow.ResultPassed, Record: "rec-plan", Commit: "c1"}})
			starts := r.starts()
			if len(starts) != 1 || !strings.Contains(starts[0].Task, tc.says) || tc.not != "" && strings.Contains(starts[0].Task, tc.not) {
				t.Fatalf("the outbox holds the starts %+v, want the implementer's saying %q and not %q", starts, tc.says, tc.not)
			}
			if got, want := strings.Contains(starts[0].Task, "\n"+planBody+"\n"), tc.report.Body != ""; got != want {
				t.Errorf("the implementer's task carries the planner's report verbatim = %t, want %t", got, want)
			}
		})
	}
}

// The end of a step that returns the work names the step it returns to.
func TestAStepEndNamesTheStepItReturnsTo(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Testing, nil)
	r.seedEntry(claim.RoleTester, record.RunEntry{Entry: 1, Task: "test", Given: "test"})
	r.carry("fail", func(s *workflow.State) { s.Tasks[0].At = 2 },
		workflow.Effect{Kind: workflow.EffectEndStep, Step: workflow.StepRecord{Task: "default", Place: 3, Role: "tester", Entry: 1,
			Result: workflow.ResultFailed, ReturnedTo: 2, Record: "rec-test", Commit: "c3"}})
	var ended []record.StepRecord
	for _, write := range payloads[record.StepRecord](r, record.StepRecord{}.OutboxKind()) {
		if write.Result != nil {
			ended = append(ended, write)
		}
	}
	if len(ended) != 1 || *ended[0].Result != "failed" || ended[0].ReturnedTo == nil || *ended[0].ReturnedTo != 2 ||
		ended[0].Report == nil || *ended[0].Report != "rec-test" || ended[0].EndCommit == nil || *ended[0].EndCommit != "c3" {
		t.Fatalf("the ended step records = %+v, want the tester's failed, returning to step 2, with rec-test at c3", ended)
	}
}

// Every field the step writes loads back as the step left it: a review row's whole decision, its
// reviewed head and its reviews; a task's counts, heads, joined inputs and wait; the evidence and
// the marks of what the attestation told; and the merger's receipt.
func TestEveryFieldTheStepWritesLoadsBackAsItLeftIt(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Reviewing, nil)
	reviewed := workflow.Row{Task: "default", Place: 4, Role: "reviewer", Claim: "legion-legion-legion-208-reviewer", Commit: "h4", Summary: "approved",
		Record: "rec-review", Version: 1, Report: `{"head":"h4"}`, Session: "ses-reviewer", Completed: ms(epoch),
		Decision: workflow.ReviewDecision{State: workflow.DecisionApproved, Head: "h4", Body: "ship it", Person: true, Refused: "stale",
			Deferred: workflow.DeferredStuck{Repo: "sjawhar/legion", Number: 42, Head: "h4", Record: "rec-review", Version: 1},
			ToldHead: "h3", ToldState: workflow.MergeStateBlocked, Told: []workflow.StuckTold{{State: workflow.MergeStateBlocked, Hold: "review_request"}}},
		ReviewedHead: "h4", Reviews: []workflow.ReviewRead{{Claim: "legion-legion-legion-208-reviewer", Head: "h4", Entry: 1}}}
	evidence := workflow.Attestation{Task: "default", Attester: "default", Position: 4, Entry: 1, SourceHead: "h1", ReadHead: "h4", Verdict: "pass", Report: "rec-review"}
	told := workflow.Told{Kind: workflow.ToldInputHead, Key: "LEGION-208:7:default:b:h1:passed:h4"}
	receipt := workflow.MergerReceipt{Claim: "legion-legion-legion-208-merger", Commit: "m1", Generation: 7, Entry: 2}
	r.carry("fields", func(s *workflow.State) {
		s.Rows = append(s.Rows, reviewed)
		t := &s.Tasks[0]
		t.Pass = 1
		t.PassedHead, t.JoinedHead, t.JoinedInputs = "h1", "h4", []workflow.Input{{Key: "b", Head: "h0"}}
		t.Wait = workflow.WaitAttestation
		s.Evidence = append(s.Evidence, evidence)
		s.Told = append(s.Told, told)
		s.Receipts = append(s.Receipts, receipt)
	})
	s := r.load(workflow.Event{})
	if row, ok := rowOf(s, "reviewer"); !ok || !reflect.DeepEqual(row, reviewed) {
		t.Errorf("the reviewer's row loads back as %+v, want %+v", row, reviewed)
	}
	task := s.Tasks[0]
	if task.Pass != 1 || task.PassedHead != "h1" || task.JoinedHead != "h4" ||
		!reflect.DeepEqual(task.JoinedInputs, []workflow.Input{{Key: "b", Head: "h0"}}) || task.Wait != workflow.WaitAttestation {
		t.Errorf("the task loads back as %+v, want its Pass 1, heads h1 and h4, input b at h0 and the attestation wait", task)
	}
	if !reflect.DeepEqual(s.Evidence, []workflow.Attestation{evidence}) || !reflect.DeepEqual(s.Told, []workflow.Told{told}) {
		t.Errorf("the evidence %+v and the marks %+v load back, want %+v and %+v", s.Evidence, s.Told, evidence, told)
	}
	merger := workflow.Report{Key: "merge", Claim: receipt.Claim, Role: "merger", Task: "default", Commit: "m1"}
	if got := r.load(workflow.NewReport(0, merger)).Receipts; !reflect.DeepEqual(got, []workflow.MergerReceipt{receipt}) {
		t.Errorf("the merger's report loads the receipts %+v, want %+v", got, []workflow.MergerReceipt{receipt})
	}
}

func TestAnApprovalKeepsTheSavedStepAcrossAReplacementRun(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Reviewing, nil)
	entry := record.RunEntry{Entry: 1, Task: "review this change", Given: "review this change"}
	r.seedEntry(claim.RoleReviewer, entry)
	first := runOf(t, r.load(workflow.Event{}), workflow.Reviewer)
	if first.StepID == "" {
		t.Fatal("the first review run has no step record")
	}
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutAttestation(ctx, tx, record.Attestation{
			Issue: issueKey, Generation: 7, Task: "default", Attester: "default", Position: 4,
			Entry: entry.Entry, Step: first.StepID, Attempt: 1, SourceHead: "h1", ReadHead: "h4", Verdict: workflow.VerdictRead,
		})
	})
	r.seedEntry(claim.RoleReviewer, entry)
	next := runOf(t, r.load(workflow.Event{}), workflow.Reviewer)
	if next.StepID == "" || next.StepID == first.StepID || next.Entry != first.Entry || next.Place != first.Place {
		t.Fatalf("replacement run = %+v, want another step record at the entry and place of %+v", next, first)
	}

	// The core test covers the approval decision. Here the real adapter loads its saved
	// evidence and persists the resulting pass while the replacement run is current.
	r.carry("approve-saved-read", func(s *workflow.State) {
		if got := s.Evidence; len(got) != 1 || got[0].Verdict != workflow.VerdictRead || got[0].StepID != first.StepID {
			t.Fatalf("loaded evidence = %+v, want the saved read from %q", got, first.StepID)
		}
		s.Evidence[0].Verdict = workflow.VerdictPass
	})
	if got := r.load(workflow.Event{}).Evidence; len(got) != 1 || got[0].Verdict != workflow.VerdictPass || got[0].StepID != first.StepID {
		t.Fatalf("persisted evidence = %+v, want one pass from %q, not %q", got, first.StepID, next.StepID)
	}
}

func TestALateAttestationPublishesTheReportingRunsPullHeads(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Testing, nil)
	const ownHead = "own-head"
	r.seedPullRequest(record.PullRequest{State: record.PullRequestOpen, HeadSHA: ownHead})
	records := record.NewStore()
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		if err := records.MarkRunStarted(ctx, tx, issueKey, 7, issueKey, epoch.Add(-time.Hour), true); err != nil {
			return err
		}
		return records.SetPassedHead(ctx, tx, issueKey, 7, "default", ownHead)
	})
	r.seedEntry(claim.RoleTester, record.RunEntry{Entry: 1, Task: "test", Given: "test"})
	first := runOf(t, r.load(workflow.Event{}), workflow.Tester)
	r.seedEntry(claim.RoleTester, record.RunEntry{Entry: 2, Task: "test again", Given: "test again"})
	current := runOf(t, r.load(workflow.Event{}), workflow.Tester)
	if first.Entry != 1 || current.Entry != 2 || first.Place != current.Place ||
		first.StepID == "" || current.StepID == "" || first.StepID == current.StepID {
		t.Fatalf("test needs two distinct starts at one place, got %+v and %+v", first, current)
	}
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update step_starts
			set attestation_pulls = jsonb_build_array(jsonb_build_object(
				'repo', 'sjawhar/legion', 'pull_request', 43,
				'head', case when entry = 1 then 'linked-original' else 'linked-new' end))
			where issue = $1 and generation = 7 and role = 'tester' and entry in (1, 2)`, issueKey)
		return err
	})
	report := workflow.Report{
		Key: "tester-entry-1", Task: first.Task, Claim: first.Claim, Role: first.Role, Entry: 1, Generation: 7, Serving: 7,
		Commit: ownHead, Verdict: workflow.VerdictPass, Record: "rec-test", Version: 1, Body: `{"head":"own-head","verdict":"pass"}`,
		Read: workflow.AttestationRead{Task: first.Task, Position: first.Place, Entry: 2, Head: ownHead,
			Inputs: []workflow.Input{{Key: first.Task, Head: ownHead}}},
	}
	result := r.apply(report.Key, workflow.NewReport(0, report))
	if answer := workflowcore.AnswerOf(result); answer != (workflowcore.Answer{}) || !result.Spent {
		t.Fatalf("late tester report answered %+v with effects %+v, want it taken", answer, result.Effects)
	}
	got := payloads[record.AttestationRecord](r, record.OutboxKindAttestationRecord)
	wantHeads := map[int]string{42: ownHead, 43: "linked-original"}
	if len(got) != len(wantHeads) {
		t.Fatalf("attestation publications = %+v, want own and linked pull requests", got)
	}
	for _, a := range got {
		if a.Step != first.StepID || a.Repo != "sjawhar/legion" || a.ReadHead != wantHeads[a.PullRequest] || a.Verdict != workflow.VerdictPass {
			t.Errorf("publication = %+v, want step %q and pull request heads %v", a, first.StepID, wantHeads)
		}
		delete(wantHeads, a.PullRequest)
	}
}

func TestALateAttestationNamesItsRunFromAnEarlierGeneration(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Testing, nil)
	const ownHead = "own-head"
	r.seedPullRequest(record.PullRequest{State: record.PullRequestOpen, HeadSHA: ownHead})
	r.seedEntry(claim.RoleTester, record.RunEntry{Entry: 1, Task: "test", Given: "test"})
	first := runOf(t, r.load(workflow.Event{}), workflow.Tester)
	records := record.NewStore()
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		if err := records.MarkRunStarted(ctx, tx, issueKey, 7, issueKey, epoch.Add(-time.Hour), true); err != nil {
			return err
		}
		if err := records.SetPassedHead(ctx, tx, issueKey, 7, "default", ownHead); err != nil {
			return err
		}
		if err := records.CarryPlan(ctx, tx, issueKey, 7, 8, true); err != nil {
			return err
		}
		if err := records.CarryRunRetro(ctx, tx, issueKey, 7, 8, issueKey); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update issues set generation = 8 where key = $1`, issueKey); err != nil {
			return err
		}
		runs, err := records.OpenRuns(ctx, tx, []string{issueKey})
		if err != nil {
			return err
		}
		for _, run := range runs {
			if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
				return err
			}
		}
		plan, err := records.Plan(ctx, tx, issueKey, 8)
		if err != nil {
			return err
		}
		task, ok := plan.TaskOf("default")
		if !ok {
			return fmt.Errorf("carried plan has no default task")
		}
		at := epoch.Add(-time.Minute)
		_, err = records.StartRun(ctx, tx, task.ID, task.Place, record.RunStart{
			Claim: claim.Token(first.Claim), StartedAt: at, Entry: record.RunEntry{Entry: 2, Task: "test in generation 8", Given: "test in generation 8"},
			Record: func(ref record.StepRef) record.StepRecord {
				return record.StepRecord{ID: engine.StepID(issueKey, 8, ref.Place(), ref.Starts()), Task: "default", Step: ref.Position(),
					Kind: ref.Kind(), Role: first.Role, Agent: first.Claim, Generation: 8, StartedAt: &at}
			},
		})
		return err
	})

	report := workflow.Report{
		Key: "tester-late-failure", Task: first.Task, Claim: first.Claim, Role: first.Role, Entry: 1, Generation: 8, Serving: 8,
		Commit: ownHead, Verdict: workflow.VerdictFail, Record: "rec-test", Version: 1, Body: `{"head":"own-head","verdict":"fail"}`,
		Read: workflow.AttestationRead{Task: first.Task, Position: first.Place, Entry: 2, Head: ownHead,
			Inputs: []workflow.Input{{Key: first.Task, Head: ownHead}}},
	}
	event := workflow.NewReport(0, report)
	loaded := r.load(event)
	if current := runOf(t, loaded, workflow.Tester); current.Entry != 2 || current.StepID == "" || current.StepID == first.StepID {
		t.Fatalf("standing run = %+v, want a new run at entry 2, not %+v", current, first)
	}
	got, effects := workflow.Step(loaded, event)
	want := workflow.Attestation{Task: first.Task, Attester: first.Task, Position: first.Place, Entry: 2,
		StepID: first.StepID, SourceHead: ownHead, ReadHead: ownHead, Verdict: workflow.VerdictFail, Report: report.Record}
	if len(got.Evidence) != 1 || got.Evidence[0] != want {
		t.Fatalf("late failure attested %+v, want %+v; effects %+v", got.Evidence, want, effects)
	}
}

func TestSavingAMarkKeepsReviewProvenanceAndClearingTheDecisionDropsIt(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Reviewing, nil)
	records := record.NewStore()
	pull := record.StepPullRequest{Repo: "acme/widgets", Number: 42}
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		return records.PutPhase(ctx, tx, record.PhaseRow{Issue: issueKey, Role: claim.RoleReviewer,
			Decision: &record.ReviewDecision{State: "approved", Head: "h1", PullRequest: &pull}})
	})
	read := func() *record.ReviewDecision {
		var decision *record.ReviewDecision
		r.write(func(ctx context.Context, tx pgx.Tx) error {
			rows, err := records.Phases(ctx, tx, issueKey)
			decision = record.RoleRowOfNoStep(rows, claim.RoleReviewer).Decision
			return err
		})
		return decision
	}
	change := func(key string, update func(*workflow.ReviewDecision)) {
		r.carry(key, func(state *workflow.State) {
			for i := range state.Rows {
				if state.Rows[i].Role == "reviewer" {
					update(&state.Rows[i].Decision)
					return
				}
			}
			t.Fatal("the core did not load the reviewer's decision")
		})
	}
	change("mark", func(decision *workflow.ReviewDecision) { decision.ToldHead = "h1" })
	if got := read(); got == nil || got.ToldStuckHead != "h1" || got.PullRequest == nil || *got.PullRequest != pull {
		t.Fatalf("the marked decision = %+v, want the mark and unchanged pull request %+v", got, pull)
	}
	change("clear", func(decision *workflow.ReviewDecision) { *decision = workflow.ReviewDecision{} })
	if got := read(); got != nil {
		t.Fatalf("the cleared decision = %+v, want none", got)
	}
}

// The loader's contract of the core's readStands: where the task's joined inputs name, beside its
// read's digest (read:<task>), the inputs that read compared with that digest
// (read:<task>.compared), the task loads with ReadCompared those inputs and ReadComparedKnown,
// whatever the inputs it needs now; inputs beside another read's digest name none. A digest-only read
// names the inputs its answer found where their digest is the read's, whatever the inputs at load;
// else it is known where it is the digest of the inputs an ancestry read of the head compares now
// (record.ReadInputs, none for the default task, which needs nothing); a digest of other inputs, or
// none, loads neither.
func TestTheLoaderReadsTheInputsAReadCompared(t *testing.T) {
	t.Parallel()
	other := map[string]string{"b": "h0"}
	for _, tc := range []struct {
		name  string
		read  []workflow.Input
		want  []workflow.Input
		known bool
	}{
		{name: "the inputs of another join beside their digest",
			read: []workflow.Input{{Key: "read:default", Head: record.ReadInputsDigest(other)},
				{Key: "read:default.compared", Head: record.ReadComparedValue(other)}},
			want: []workflow.Input{{Key: "b", Head: "h0"}}, known: true},
		{name: "inputs beside another read's digest",
			read: []workflow.Input{{Key: "read:default", Head: record.ReadInputsDigest(map[string]string{"b": "h1"})},
				{Key: "read:default.compared", Head: record.ReadComparedValue(other)}}},
		{name: "the digest alone of the inputs the task needs now",
			read: []workflow.Input{{Key: "read:default", Head: record.ReadInputsDigest(map[string]string{})}}, known: true},
		{name: "the digest alone of the inputs its answer found",
			read: []workflow.Input{{Key: "b", Head: "h0"}, {Key: "read:default", Head: record.ReadInputsDigest(other)}},
			want: []workflow.Input{{Key: "b", Head: "h0"}}, known: true},
		{name: "the digest alone of other inputs",
			read: []workflow.Input{{Key: "read:default", Head: record.ReadInputsDigest(other)}}},
		{name: "no digest"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, phase.Testing, nil)
			joined := append([]workflow.Input{{Key: "head:default", Head: "h1"}}, tc.read...)
			r.carry("read", func(s *workflow.State) {
				s.Tasks[0].PassedHead, s.Tasks[0].JoinedHead, s.Tasks[0].JoinedInputs = "h1", "h1", joined
			})
			task := r.load(workflow.Event{}).Tasks[0]
			if task.ReadComparedKnown != tc.known || !reflect.DeepEqual(task.ReadCompared, tc.want) {
				t.Errorf("the task loads ReadCompared %v, known %t; want %v, known %t", task.ReadCompared, task.ReadComparedKnown, tc.want, tc.known)
			}
		})
	}
}

func rowOf(s workflow.State, role string) (workflow.Row, bool) {
	for _, row := range s.Rows {
		if row.Role == role {
			return row, true
		}
	}
	return workflow.Row{}, false
}

// Every field the step reads of the record is the record's: the pull request a report names, with
// its name, branch and working copy, its merge forward, its pushes, GitHub's reads of its merge
// state, its checks and its own decision; the implementer; the owner's own architect and whether
// the issue is in the workflow; each line step's type, owner and attestation; and the
// runs that started before the issue began to wait on its children.
func TestEveryFieldTheStepReadsIsTheRecords(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Reviewing, nil)
	r.seedEntry(claim.RoleReviewer, record.RunEntry{Entry: 1, Task: "review", Given: "review"})
	requested := 1
	read := epoch.Add(-time.Hour)
	r.seedPullRequest(record.PullRequest{State: record.PullRequestOpen, HeadSHA: "h4", MergeState: workflow.MergeStateBlocked,
		Mergeability: workflow.MergeabilityMergeable, HeadChecks: workflow.HeadChecksRunning, ReviewsRequested: &requested,
		NullMergeableReads: 2, NullMergeableSince: read, StateReadAt: read, EvidenceReadAt: read.Add(time.Minute), ConflictingHead: "h3",
		ConflictRead:   &record.ConflictRead{Head: "h3", Base: "b1", At: read},
		MergeForward:   &record.MergeForward{Head: "h3", Base: "b1", Role: claim.RoleImplementer, Phase: phase.Reviewing, AskedAt: read},
		Pushes:         []record.ClassifiedPush{{Before: "h3", SHA: "h4"}},
		ReviewDecision: &record.ReviewDecision{State: workflow.DecisionChangesRequested, Head: "h4", Body: "fix it"}})
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update issues set children_waited_at = $2 where key = $1`, issueKey, epoch)
		return err
	})
	s := r.load(workflow.NewReport(0, workflow.Report{Key: "read", Role: "reviewer", Task: "default"}))
	pr := s.PullRequest
	want := workflow.PullRequest{State: workflow.PullRequestOpen, Head: "h4", Repo: "sjawhar/legion", Number: 42, Task: "default",
		Branch: claim.IssueBranch(issueKey), WorkingCopy: "\"$LEGION_WORKSPACE\"",
		MergeForward: workflow.MergeForward{Head: "h3", Base: "b1", Role: "implementer", Phase: workflow.Reviewing},
		Pushes:       []workflow.Push{{Before: "h3", SHA: "h4"}}, MergeState: workflow.MergeStateBlocked, Mergeability: workflow.MergeabilityMergeable,
		HeadChecks: workflow.HeadChecksRunning, Checks: pr.Checks, ReviewRequests: 1, ReviewRequestsRead: true, NullMergeableReads: 2,
		NullMergeableSince: ms(read), StateReadAt: ms(read), EvidenceReadAt: ms(read.Add(time.Minute)), ConflictRead: "h3", ConflictingHead: "h3",
		Decision: workflow.ReviewDecision{State: workflow.DecisionChangesRequested, Head: "h4", Body: "fix it"}}
	if !reflect.DeepEqual(pr, want) {
		t.Errorf("the report's pull request = %+v, want %+v", pr, want)
	}
	own, err := record.OwnerClaim(record.Issue{Key: issueKey, Project: "LEGION"})
	if err != nil {
		t.Fatal(err)
	}
	if s.OwnArchitect != string(own) || s.OutOfWorkflow || s.Implementer != s.Tasks[0].Line[1].Claim {
		t.Errorf("the state reads its own architect %q, out of the workflow %v and implementer %q; want %q, false and %q",
			s.OwnArchitect, s.OutOfWorkflow, s.Implementer, own, s.Tasks[0].Line[1].Claim)
	}
	line := s.Tasks[0].Line
	if line[0].Type != "planning" || !line[2].Attests || !line[3].Attests || line[1].Attests || !line[4].Owner || line[3].Owner || line[5].Type != "" {
		t.Errorf("the task's line reads %+v, want each step's type, the tester and reviewer attesting and the acceptance the owner's", line)
	}
	if reviewer := runOf(t, s, "reviewer"); !reviewer.BeforeWait || !reviewer.ReviewType {
		t.Errorf("the reviewer's run reads %+v, want it started before the wait and kept as a review step", reviewer)
	}
	if s.ChildrenWaitedAt != ms(epoch) {
		t.Errorf("the state reads the issue began to wait at %d, want %d", s.ChildrenWaitedAt, ms(epoch))
	}
}
