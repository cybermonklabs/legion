package workflowcore_test

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// openChild writes key as a Dispatch child of the issue that Dispatch shows open, in status.
func (r *rig) openChild(key, status string) {
	r.t.Helper()
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutDispatchIssue(ctx, tx, record.DispatchReading{Key: key, Project: "LEGION", Seq: 1,
			Status: record.Carry(status), Parent: record.Carry(issueKey), Blockers: record.Carry([]string{})})
	})
}

// The tree's facts of the issue are the record's: each open Dispatch child under it and the work
// beneath it still to happen.
func TestTheOpenChildrenAndTheWorkBeneathAreTheTrees(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Reviewing, nil)
	r.openChild("LEGION-209", "todo")
	parent := issueKey
	recordtest.Seed(t, r.pool, record.Issue{Key: "LEGION-210", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: issueKey, Parent: &parent, Project: "LEGION", Title: "child", Phase: phase.Implementing, Generation: 3, Status: "in_progress",
		Rank: "V1", LastDispatchSeq: 1}, phase.Implementing)
	s := r.load(workflow.Event{})
	if want := []workflow.OpenChild{{Key: "LEGION-209", Status: "todo"}}; !reflect.DeepEqual(s.OpenChildren, want) {
		t.Errorf("the open children = %+v, want %+v", s.OpenChildren, want)
	}
	if want := []string{"LEGION-210"}; !reflect.DeepEqual(s.Beneath, want) {
		t.Errorf("the work beneath = %v, want %v", s.Beneath, want)
	}
}

// A move whose start an open Dispatch child holds puts the task in the issue's wait on its children
// through the engine's wait: the issue waits on the child, holding the implementer's start with
// the task it would have given, starts no implementer, and tells the owner the awaiting-children
// notice once.
func TestAMoveAnOpenChildHoldsWaitsOnTheChildren(t *testing.T) {
	t.Parallel()
	r, report := planned(t)
	r.openChild("LEGION-209", "todo")
	event := workflow.NewReport(ms(epoch), report)
	next, _ := workflow.Step(r.load(event), event)
	got := r.apply(report.Key, event)
	var kinds []workflow.EffectKind
	for _, f := range workflowEffects(got.Effects) {
		kinds = append(kinds, f.Kind)
	}
	if want := []workflow.EffectKind{workflow.EffectAwaitChildren, workflow.EffectNotice, workflow.EffectEndStep}; !reflect.DeepEqual(kinds, want) {
		t.Fatalf("the planner's report emitted %v, want %v", kinds, want)
	}
	if starts := r.starts(); len(starts) != 0 {
		t.Errorf("the outbox holds the starts %+v, want none while the issue waits", starts)
	}
	if n := r.count(`select count(*) from issues where key = $1 and children_wait_owner = 'default' and children_wait_start = 'implementing'
		and children_wait_task <> '' and children_waited_at is not null`, issueKey); n != 1 {
		t.Errorf("issues waiting on their children holding the implementer's start with its task = %d, want 1", n)
	}
	var told int
	for _, notice := range payloads[record.Notice](r, "notice") {
		if notice.Kind == "awaiting-children" {
			told++
		}
	}
	if told != 1 {
		t.Errorf("awaiting-children notices = %d, want the core's one", told)
	}
	s := r.load(workflow.Event{})
	if s.Tasks[0].State != workflow.TaskAwaitingChildren || s.ChildrenWait.Owner != "default" || s.ChildrenWait.Start != workflow.Implementing ||
		!reflect.DeepEqual(next.ChildrenWait.Children, []string{"LEGION-209"}) ||
		!reflect.DeepEqual(s.ChildrenWait.Children, next.ChildrenWait.Children) || s.ChildrenWait.Since == 0 || s.ChildrenWaitedAt != s.ChildrenWait.Since {
		t.Errorf("the issue loads its task %+v and wait %+v, want the implementer's start held on the core's children %v",
			s.Tasks[0], s.ChildrenWait, next.ChildrenWait.Children)
	}
}

func TestATerminalWaitKeepsTheCoresChildrenInOrder(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Admitted, nil)
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		if err := putContractPlan(ctx, tx, false, contractTask{id: plan.DefaultTask, roles: []string{"implementer", "tester"}}); err != nil {
			return err
		}
		records := record.NewStore()
		issue, err := records.Issue(ctx, tx, issueKey)
		if err != nil {
			return err
		}
		_, err = recordtest.SeedAt(ctx, tx, records, *issue, phase.Testing)
		return err
	})
	report := testerFail(t, r)
	report.Key, report.Verdict = "terminal-wait:tester-pass", workflow.VerdictPass

	parent := issueKey
	for _, key := range []string{"LEGION-209", "LEGION-210"} {
		recordtest.Seed(t, r.pool, record.Issue{Key: key, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
			Tree: issueKey, Parent: &parent, Project: "LEGION", Title: "child", Generation: 3, Status: "in_progress",
			Rank: "V1", LastDispatchSeq: 1}, phase.Implementing)
	}
	r.openChild("LEGION-209", "in_progress")
	r.openChild("LEGION-211", "todo")

	event := workflow.NewReport(ms(epoch), report)
	next, _ := workflow.Step(r.load(event), event)
	want := []string{"LEGION-209", "LEGION-211", "LEGION-210"}
	if next.ChildrenWait.Start != workflow.Retro || !reflect.DeepEqual(next.ChildrenWait.Children, want) {
		t.Fatalf("core wait = %+v, want retro held by %v", next.ChildrenWait, want)
	}
	r.apply(report.Key, event)
	saved := r.load(workflow.Event{}).ChildrenWait
	if saved.Start != next.ChildrenWait.Start || !reflect.DeepEqual(saved.Children, next.ChildrenWait.Children) {
		t.Errorf("saved wait starts %s and lists %v; core wait starts %s and lists %v",
			saved.Start, saved.Children, next.ChildrenWait.Start, next.ChildrenWait.Children)
	}
	const reason = "the tester completed testing, while these Dispatch children of LEGION-208 were open: LEGION-209 (in_progress), LEGION-211 (todo), LEGION-210"
	if saved.Reason != reason {
		t.Errorf("saved wait reason = %q, want %q", saved.Reason, reason)
	}
}

// A task held for its children before its retro loads back held at its retro, with the holds its
// owner was told for the retro's latest run.
func TestARetroHeldForItsChildrenLoadsBackHeldWithItsHoldsTold(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Accepting, nil)
	r.carry("hold", func(s *workflow.State) {
		s.Tasks[0].At, s.Tasks[0].State, s.Tasks[0].RetroHeldTold = 6, workflow.TaskHeldForChildren, []string{"SIGNOFF_CHILD_OPEN"}
	})
	task := r.load(workflow.Event{}).Tasks[0]
	if task.At != 6 || task.State != workflow.TaskHeldForChildren || !reflect.DeepEqual(task.RetroHeldTold, []string{"SIGNOFF_CHILD_OPEN"}) {
		t.Fatalf("the task loads back as %+v, want held for its children at its retro, place 6, its open-child hold told", task)
	}
	if n := r.count(`select count(*) from processed_events where source = 'retro-held-entered' and event_id = 'LEGION-208:7:default:0'`); n != 1 {
		t.Errorf("marks of the retro's hold entered = %d, want 1", n)
	}
}

// A retro held after a move back from merging records retro-held-moved-back for its run
// (workflow/retro_hold.go). Loading the task restores Task.RetroHeldMovedBack so later notices
// can say "moved back from merging". A retro held after passing the last step records no such
// mark and loads without the flag.
func TestARetroHoldByAMoveBackLoadsBackWithItsMove(t *testing.T) {
	t.Parallel()
	for _, movedBack := range []bool{true, false} {
		r := newRig(t, phase.Accepting, nil)
		r.carry("hold", func(s *workflow.State) {
			s.Tasks[0].At, s.Tasks[0].State, s.Tasks[0].RetroHeldMovedBack = 6, workflow.TaskHeldForChildren, movedBack
			s.Tasks[0].RetroHeldTold = []string{"SIGNOFF_CHILD_OPEN"}
		})
		if task := r.load(workflow.Event{}).Tasks[0]; task.State != workflow.TaskHeldForChildren || task.RetroHeldMovedBack != movedBack {
			t.Errorf("the hold entered with movedBack %t loads back as %+v, want held with RetroHeldMovedBack %t", movedBack, task, movedBack)
		}
		marks := r.count(`select count(*) from processed_events where source = 'retro-held-moved-back' and event_id = 'LEGION-208:7:default:0'`)
		if want := map[bool]int{true: 1, false: 0}[movedBack]; marks != want {
			t.Errorf("marks of the run's move back after a hold with movedBack %t = %d, want %d", movedBack, marks, want)
		}
	}
}

// The merger's completion in verifying keeps its receipt, ends the owed completion and has the
// issue's close judged; sent again from a claim that serves no run, the receipt has the step refuse
// it 409 HANDOFF_ALREADY_RECORDED, unspent: the same repeat once more is refused again, not answered
// as a spent key's repeat.
func TestTheMergersCompletionKeepsItsReceiptAndItsRepeatIsRefusedAlreadyRecorded(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Verifying, nil)
	r.seedEntry(claim.RoleMerger, record.RunEntry{Entry: 1, Task: "merge", Given: "merge"})
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		owed, err := record.NewStore().SetMergerOwed(ctx, tx, issueKey, 7, "default", 1)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `update issues set merger_completion_owed = $2 where key = $1`, issueKey, owed)
		return err
	})
	loaded := r.load(workflow.Event{})
	if want := []workflow.MergerDebt{{Task: "default", Entry: 1}}; !reflect.DeepEqual(loaded.MergerOwed, want) {
		t.Fatalf("the fixture loads merger debts %+v, want %+v", loaded.MergerOwed, want)
	}
	merger := runOf(t, loaded, string(claim.RoleMerger))
	report := workflow.Report{Key: "handoff:LEGION-208:7:7:7:merger:merging:default:0:1:m1:", Claim: merger.Claim, Role: "merger", Task: "default",
		Generation: 7, Serving: 7, Entry: 1, Commit: "m1"}
	got := r.apply(report.Key, workflow.NewReport(0, report))
	effects := workflowEffects(got.Effects)
	if answer := workflowcore.AnswerOf(got); answer != (workflowcore.Answer{}) || len(effects) == 0 || effects[len(effects)-1].Kind != workflow.EffectJudgeClose {
		t.Fatalf("the merger's completion was answered %+v with %+v, want it taken, judging the close last", answer, got.Effects)
	}
	if n := r.count(`select count(*) from issues where key = $1 and not merger_completion_owed`, issueKey); n != 1 {
		t.Errorf("issues no longer owing the merger's completion = %d, want 1", n)
	}
	var eventID string
	if err := r.pool.QueryRow(r.t.Context(), `select event_id from processed_events where source = $1`,
		"merger-completed:"+issueKey+":"+merger.Claim+":m1").Scan(&eventID); err != nil || eventID != "7:1:default" {
		t.Fatalf("the merger's completion receipt has event id %q (%v), want %q", eventID, err, "7:1:default")
	}
	repeat := report
	repeat.Key, repeat.Serving = "handoff:LEGION-208:7:0:7:merger:merging:default:0:1:m1:", 0
	loaded = r.load(workflow.NewReport(0, repeat))
	if len(loaded.MergerOwed) != 0 {
		t.Errorf("the cleared debt loads as %+v, want no merger debt", loaded.MergerOwed)
	}
	if want := []workflow.MergerReceipt{{Claim: merger.Claim, Commit: "m1", Generation: 7, Entry: 1, Task: "default"}}; !reflect.DeepEqual(loaded.Receipts, want) {
		t.Errorf("the loaded receipts = %+v, want %+v", loaded.Receipts, want)
	}
	words := "this completion of LEGION-208 was already received: the daemon recorded it as the merger's completion of generation 7; this call changed nothing"
	for _, at := range []string{"sent again", "sent once more"} {
		again := r.apply(repeat.Key, workflow.NewReport(0, repeat))
		answer := workflowcore.AnswerOf(again)
		if answer.Recorded || answer.Refusal == nil || *answer.Refusal != (workflow.Refusal{Status: 409, Code: workflowcore.AlreadyRecordedCode, Words: words}) ||
			len(workflowEffects(again.Effects)) != 1 || again.Spent || again.Repeat {
			t.Fatalf("the merger's completion %s was answered %+v (refusal %+v) with %+v, spent %v, repeat %v; want the one refusal 409 %s %q, unspent",
				at, answer, answer.Refusal, again.Effects, again.Spent, again.Repeat, workflowcore.AlreadyRecordedCode, words)
		}
	}
}

// A completion GitHub could not be read for, at another head than the pull request's, is held and
// the owner told the pull request is missing; the engine's pull request event at the completion's
// commit, through the events door, moves the task on and starts the tester.
func TestAPullRequestEventAtTheHeldCommitMovesTheImplementationOn(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Implementing, nil)
	r.seedEntry(claim.RoleImplementer, record.RunEntry{Entry: 1, Task: "implement", Given: "implement"})
	r.seedPullRequest(record.PullRequest{State: record.PullRequestOpen, HeadSHA: "h-old"})
	implementer := runOf(t, r.load(workflow.Event{}), string(claim.RoleImplementer))
	report := workflow.Report{Key: "handoff:LEGION-208:7:7:7:implementer:implementing:default:0:1:c2:", Claim: implementer.Claim, Role: "implementer",
		Task: "default", Generation: 7, Serving: 7, Entry: 1, Commit: "c2", Body: `{"head":"c2"}`, Record: "rec-implement",
		Version: 1, Session: "ses-implementer", GitHubUnread: true}
	held := r.apply(report.Key, workflow.NewReport(0, report))
	heldEffects := workflowEffects(held.Effects)
	if len(heldEffects) == 0 || heldEffects[len(heldEffects)-1].Notice.Kind != workflow.NoticePullRequestMissing {
		t.Fatalf("the held completion emitted %+v, want the pull-request-missing notice last", held.Effects)
	}
	moved := record.PullRequest{State: record.PullRequestOpen, HeadSHA: "c2"}
	r.seedPullRequest(moved)
	core := r.adapter()
	events := workflowcore.NewEvents(workflowcore.Runner(r.facts, core).WithClock(r.clock), core)
	if err := store.TransactScoped(r.t.Context(), r.facts, "the synchronize's fact", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		return events.PullRequest(ctx, tx, issueKey, "pull_request:synchronize:sjawhar/legion#42:c2:t1", "default",
			record.PullRequest{Issue: issueKey, Repo: "sjawhar/legion", Number: 42, Task: "default", Branch: claim.IssueBranch(issueKey), HeadSHA: "c2",
				State: record.PullRequestOpen}, true, r.clock.Now())
	}); err != nil {
		t.Fatal(err)
	}
	starts := r.starts()
	if len(starts) != 1 || starts[0].Role != claim.RoleTester {
		t.Fatalf("the outbox holds the starts %+v, want the tester's", starts)
	}
	var missing int
	for _, notice := range payloads[record.Notice](r, "notice") {
		if notice.Kind == "pull-request-missing" {
			missing++
		}
	}
	if missing != 1 {
		t.Errorf("pull-request-missing notices = %d, want the held completion's one", missing)
	}
}

// The pull request event carries the row the record holds, not the handler's own record: where the
// two disagree (a handler's write onto a merged row writes nothing, record.PutPullRequest), the core
// judges the stored row. The record holds the pull request at h-old while the handler's record says
// it moved to the held completion's commit c2, so the event moves nothing and starts no tester. The
// event built from the handler's record would move the task on.
func TestAPullRequestEventCarriesTheStoredRowNotTheHandlersRecord(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Implementing, nil)
	r.seedEntry(claim.RoleImplementer, record.RunEntry{Entry: 1, Task: "implement", Given: "implement"})
	r.seedPullRequest(record.PullRequest{State: record.PullRequestOpen, HeadSHA: "h-old"})
	implementer := runOf(t, r.load(workflow.Event{}), string(claim.RoleImplementer))
	report := workflow.Report{Key: "handoff:LEGION-208:7:7:7:implementer:implementing:default:0:1:c2:", Claim: implementer.Claim, Role: "implementer",
		Task: "default", Generation: 7, Serving: 7, Entry: 1, Commit: "c2", Body: `{"head":"c2"}`, Record: "rec-implement",
		Version: 1, Session: "ses-implementer", GitHubUnread: true}
	r.apply(report.Key, workflow.NewReport(0, report))
	core := r.adapter()
	events := workflowcore.NewEvents(workflowcore.Runner(r.facts, core).WithClock(r.clock), core)
	if err := store.TransactScoped(r.t.Context(), r.facts, "the synchronize's fact", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		return events.PullRequest(ctx, tx, issueKey, "pull_request:synchronize:sjawhar/legion#42:c2:t1", "default",
			record.PullRequest{Issue: issueKey, Repo: "sjawhar/legion", Number: 42, Task: "default", Branch: claim.IssueBranch(issueKey), HeadSHA: "c2",
				State: record.PullRequestOpen}, true, r.clock.Now())
	}); err != nil {
		t.Fatal(err)
	}
	if starts := r.starts(); len(starts) != 0 {
		t.Fatalf("the outbox holds the starts %+v, want none: the record holds the pull request at h-old, not at the completion's commit", starts)
	}
}

// A linked pull request the issue's roles work loads with its own decision, and the step's change
// of that decision is written onto its row.
func TestALinkedPullRequestsDecisionIsReadAndWritten(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Reviewing, nil)
	r.seedPullRequest(record.PullRequest{State: record.PullRequestOpen, HeadSHA: "h4"})
	r.seedPullRequest(record.PullRequest{Number: 43, Branch: "legion/LEGION-208-docs", State: record.PullRequestOpen, HeadSHA: "d1",
		ReviewDecision: &record.ReviewDecision{State: workflow.DecisionChangesRequested, Head: "d1", Body: "fix the docs"}})
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().ReplacePullRequestLinks(ctx, tx, issueKey, []record.PullRequestLink{{Repo: "sjawhar/legion", Number: 43}})
	})
	report := workflow.Event{Kind: workflow.EventReport, Report: workflow.Report{Key: "read", Role: "reviewer", Task: "default"}}
	linked := r.load(report).Linked
	if len(linked) != 1 || linked[0].Number != 43 ||
		!reflect.DeepEqual(linked[0].Decision, workflow.ReviewDecision{State: workflow.DecisionChangesRequested, Head: "d1", Body: "fix the docs"}) {
		t.Fatalf("the linked pull requests = %+v, want #43 with its request for changes", linked)
	}
	if _, err := r.scripted(func(s *workflow.State) { s.Linked[0].Decision = workflow.ReviewDecision{} }).
		Apply(r.t.Context(), issueKey, "clear", workflowcore.Event(issueKey, workflow.NewReport(0, workflow.Report{Key: "clear", Role: "reviewer", Task: "default"}))); err != nil {
		t.Fatal(err)
	}
	if n := r.count(`select count(*) from pull_requests where number = 43 and review_decision is null`); n != 1 {
		t.Fatalf("linked pull requests with no decision = %d, want #43's", n)
	}
}

// The core reads each task's needs, join, owner's retro and pull request from the record.
// An issue with a status outside the workflow is marked out of the workflow.
func TestThePlansFactsAndTheWorkflowStatusAreTheRecords(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Reviewing, nil)
	r.seedPullRequest(record.PullRequest{State: record.PullRequestOpen, HeadSHA: "h4", MergedIntoIssueBase: true,
		MergeForward: &record.MergeForward{Head: "h4", Base: "b2", Role: claim.RoleImplementer, Phase: phase.Reviewing, AskedAt: epoch}})
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `update plan_tasks set needs = '{b}', join_unmerged = true where issue = $1`, issueKey); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update issues set status = 'backlog' where key = $1`, issueKey); err != nil {
			return err
		}
		return nil
	})
	s := r.load(workflow.NewReport(0, workflow.Report{Key: "read", Role: "reviewer", Task: "default"}))
	task := s.Tasks[0]
	if !reflect.DeepEqual(task.Needs, []string{"b"}) || !task.JoinBlocked || task.OwnersRetro || task.PullState != workflow.PullRequestOpen || task.PullHead != "h4" ||
		!reflect.DeepEqual(task.PullMergeForward, workflow.MergeForward{Head: "h4", Base: "b2", Role: "implementer", Phase: workflow.Reviewing}) ||
		!task.PullMergedIntoIssueBase {
		t.Errorf("the task reads %+v, want need b, its join blocked, no owner's retro and its own pull request open at h4 asking b2 merged forward, "+
			"merged into another issue's base", task)
	}
	if !s.PullRequest.MergedIntoIssueBase || !s.OutOfWorkflow {
		t.Errorf("the state reads the pull request merged into another issue's base %v, out of the workflow %v; want both",
			s.PullRequest.MergedIntoIssueBase, s.OutOfWorkflow)
	}
}
