package admit

import (
	"context"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const pwBackFromRetro = "the retro found a defect to fix"

const pwReviewSummary = "every thread of the round read"

func pwAdmission(t *testing.T, cap int) *Admission {
	t.Helper()
	admission := quiet(t, cap)
	admission.engine = workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), Clock: func() time.Time { return fixedNow },
		Hooks: []workflow.Hook{{Name: "back", On: workflow.HookEventWorkBack, Every: 1, Roles: []claim.Role{claim.RoleImplementer},
			Prompt: "Read the failing check first."}}}, nil, workflowtest.Core)
	return admission
}

func pwApply(t *testing.T, pool *pgxpool.Pool, admission *Admission, source, id string, fact intake.Fact) intake.Result {
	t.Helper()
	result, err := applyRankedFact(t, context.Background(), pool, source, id, fact,
		blockers.NewMirror(record.NewStore(), testProject), admission.engine, admission)
	if err != nil {
		t.Fatalf("apply %s: %v", id, err)
	}
	return result
}

func pwApplied(t *testing.T, pool *pgxpool.Pool, admission *Admission, source, id string, fact intake.Fact) {
	t.Helper()
	if result := pwApply(t, pool, admission, source, id, fact); result.Refusal != nil {
		t.Fatalf("%s was refused %s: %s", id, result.Refusal.Code, result.Refusal.Message)
	}
}

func pwRouted(t *testing.T, pool *pgxpool.Pool, fact intake.Fact) intake.Fact {
	t.Helper()
	move, ok := fact.(intake.BackwardMove)
	if !ok || move.Requester != claim.RoleArchitect {
		return fact
	}
	move.By, move.Generation, move.Entry = rootArchitectsRead(t, pool, move.Issue)
	return move
}

func pwRefused(t *testing.T, result intake.Result, code, what string) {
	t.Helper()
	if result.Refusal == nil || result.Refusal.Code != code {
		t.Fatalf("%s = refusal %+v, want %s", what, result.Refusal, code)
	}
}

func pwPullRequest(t *testing.T, pool *pgxpool.Pool, key string, state record.PullRequestState) {
	t.Helper()
	pwPullRequestNumbered(t, pool, key, 42, state)
}

func pwPullRequestNumbered(t *testing.T, pool *pgxpool.Pool, key string, number int, state record.PullRequestState) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		pr := record.PullRequest{Issue: key, Repo: "acme/widgets", Number: number, Branch: "legion/" + key, HeadSHA: "head-42",
			Generation: 1, State: state, Base: "main", Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateClean}
		if err := record.NewStore().PutPullRequest(context.Background(), tx, pr); err != nil {
			t.Fatalf("record the pull request of %s: %v", key, err)
		}
	})
}

func pwTask(key string, at phase.Phase) string {
	return "Continue " + key + ". Issue: " + key + ". Phase: " + string(at) + ". Reason: a review asked for changes."
}

func pwMidPhase(t *testing.T, pool *pgxpool.Pool, key string, at phase.Phase, state supervise.ClaimState, by supervise.SuspendSource) claim.Token {
	t.Helper()
	return pwMidPhaseOn(t, pool, key, at, state, by, record.RunEntry{Entry: 3, Task: pwTask(key, at)})
}

func pwMidPhaseOn(t *testing.T, pool *pgxpool.Pool, key string, at phase.Phase, state supervise.ClaimState, by supervise.SuspendSource,
	entry record.RunEntry,
) claim.Token {
	t.Helper()
	spSeedParent(t, pool, key, at, true, nil)
	pwPullRequest(t, pool, key, record.PullRequestOpen)
	role := recordtest.LineRole(at)
	token := putWorkerClaim(t, pool, key, key, role, 1, state, by)
	markGivenEntry(t, pool, token, entry.Entry)
	spSeedPhase(t, pool, record.PhaseRow{Issue: key, Role: role, Claim: token})
	seedEntryRun(t, pool, key, role, entry, fixedNow.Add(-time.Hour))
	return token
}

func pwDeliver(t *testing.T, pool *pgxpool.Pool, key string, token claim.Token, start record.SuperviseRequest) {
	t.Helper()
	ctx := context.Background()
	entry := start.Entry
	if start.LevelResume() {
		entry = 0
	}
	if _, err := pool.Exec(ctx, `insert into pending_task_deliveries (claim_token, delivery_id, task, queued_at, generation, phase, entry, confirmed_at)
		values ($1, 'outbox:delivered', $2, $3, $4, $5, $6, $3)`,
		string(token), start.Task, fixedNow, int64(start.Generation), string(start.Phase), entry); err != nil {
		t.Fatalf("record the task the claim %s was given: %v", token, err)
	}
	if entry > 0 {
		markGivenEntry(t, pool, token, entry)
	}
	inTx(t, pool, func(tx pgx.Tx) {
		var id int64
		if err := tx.QueryRow(ctx, `select id from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'
			and payload->>'role' = $2 order by id desc limit 1`, key, string(start.Role)).Scan(&id); err != nil {
			t.Fatalf("read the %s's start of %s: %v", start.Role, key, err)
		}
		if err := record.NewStore().FinishOutbox(ctx, tx, id, ""); err != nil {
			t.Fatalf("finish the %s's start %d of %s: %v", start.Role, id, key, err)
		}
	})
}

func pwLate(key string, role claim.Role, token claim.Token, rec string) intake.HandoffComplete {
	late := intake.HandoffComplete{Generation: 1, Issue: key, Role: role, Claim: token, Summary: "the stopped phase's work",
		Commit: "head-42", HandoffRecord: rec, HandoffVersion: 1}
	if role == claim.RoleTester {
		late.Verdict = "pass"
	}
	return late
}

func pwReviewed(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	seedStandingEntry(t, pool, record.PhaseRow{Issue: spParent, Role: claim.RoleReviewer, Claim: pwRoleToken(t, spParent, claim.RoleReviewer), Summary: pwReviewSummary,
		HandoffCommit: "head-42", HandoffRecord: "review-1", HandoffVersion: 1, CompletedAt: fixedNow.Add(-time.Hour)}, 1, "", fixedNow.Add(-2*time.Hour))
}

func pwReview(state, body string) intake.PullRequestReview {
	return intake.PullRequestReview{Repo: "acme/widgets", Number: 42, ID: 7, SubmittedAt: fixedNow.Add(-time.Minute), State: state,
		CommitID: "head-42", HeadSHA: "head-42", Author: "a-maintainer", AuthorCanWrite: true, Body: body}
}

func pwNoticeKinds(t *testing.T, pool *pgxpool.Pool, key string) map[record.NoticeKind]int {
	t.Helper()
	kinds := map[record.NoticeKind]int{}
	for _, notice := range pwPayloads[record.Notice](t, pool, key) {
		kinds[notice.Kind]++
	}
	return kinds
}

func pwPayloads[P record.OutboxPayload](t *testing.T, pool *pgxpool.Pool, key string) []P {
	t.Helper()
	var got []P
	for _, effect := range effects(t, pool) {
		if payload, ok := effect.payload.(P); ok && effect.issue == key {
			got = append(got, payload)
		}
	}
	return got
}

func pwWorkerStarts(t *testing.T, pool *pgxpool.Pool, key string) []midPhaseStart {
	t.Helper()
	var starts []midPhaseStart
	for _, start := range startsOf(t, pool, key) {
		if start.role != claim.RoleArchitect {
			starts = append(starts, start)
		}
	}
	return starts
}

func pwClaimState(t *testing.T, pool *pgxpool.Pool, token claim.Token) (supervise.ClaimState, supervise.SuspendSource) {
	t.Helper()
	var state, by string
	if err := pool.QueryRow(context.Background(), `select state, coalesce(suspended_by, '') from claims where token = $1`,
		string(token)).Scan(&state, &by); err != nil {
		t.Fatalf("read the claim %s: %v", token, err)
	}
	return supervise.ClaimState(state), supervise.SuspendSource(by)
}

func pwCountedTask(ctx context.Context, t *testing.T, tx pgx.Tx, records record.Store, key string) (uint64, string) {
	t.Helper()
	recorded, err := records.Issue(ctx, tx, key)
	if err != nil || recorded == nil {
		t.Fatalf("read %s: %v (recorded %t)", key, err, recorded != nil)
	}
	stored, err := records.Plan(ctx, tx, key, recorded.Generation)
	if err != nil {
		t.Fatalf("read the plan of %s at generation %d: %v", key, recorded.Generation, err)
	}
	if stored == nil {
		return recorded.Generation, ""
	}
	if len(stored.Tasks) != 1 {
		t.Fatalf("the plan of %s at generation %d holds %d tasks, want one to count the returns of", key, recorded.Generation, len(stored.Tasks))
	}
	return recorded.Generation, stored.Tasks[0].Task
}

func pwCounts(t *testing.T, pool *pgxpool.Pool, key string) record.ReturnCounts {
	t.Helper()
	var counts record.ReturnCounts
	inTx(t, pool, func(tx pgx.Tx) {
		ctx, records := context.Background(), record.NewStore()
		generation, task := pwCountedTask(ctx, t, tx, records, key)
		var err error
		if counts, err = records.ReturnCounts(ctx, tx, key, generation, task); err != nil {
			t.Fatalf("read the counts of returns of %s: %v", key, err)
		}
	})
	return counts
}

func pwSeedCounts(t *testing.T, pool *pgxpool.Pool, key string, counts record.ReturnCounts) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		ctx, records := context.Background(), record.NewStore()
		generation, task := pwCountedTask(ctx, t, tx, records, key)
		if err := records.PutReturnCounts(ctx, tx, key, generation, task, counts); err != nil {
			t.Fatalf("seed the counts of returns of %s: %v", key, err)
		}
	})
}

const (
	// pwCommitAndPush is what the plain form tells the worker of the phase that ended (%s).
	pwCommitAndPush = "Stop work on %s. Push deliverable work to your task's branch only if your role permits it. Save the rest of your own work on a new recovery branch."
	// pwFinishStarted is the branch instruction for the role that was asked for the merge.
	pwFinishStarted = "Commit and push what you have to your task's branch, and do no more work on %s."
	// pwWriteNothing protects the shared copy and assigned branch from other roles.
	pwWriteNothing     = "Do not write to the shared working copy or push the assigned branch while the implementer may be merging. You can save your own existing work in a separate recovery copy. Put what you found on the Dispatch issue, and do no more work on %s."
	pwDroppedForward   = "The daemon dropped the merge forward of %[2]s onto head %[3]s that it asked of you for %[1]s: if you have begun that merge, finish it, push it and do nothing more; if you have not begun it, begin none."
	pwNoAskAgain       = "The daemon does not ask for that merge forward again: in a later task of the issue, merge %s forward only once GitHub reads its pull request CONFLICTING."
	pwMovedIntoTheWait = "%s: the issue moved into awaiting_children, where it waits on its open Dispatch children."
	pwNextTask         = "The daemon gives the issue its next task once its children are finished."
	pwLeaveUncommitted = "leave whatever you have uncommitted"
)

func pwDropped(issue string, dropped record.DroppedMergeForward) []string {
	return []string{fmt.Sprintf(pwDroppedForward, issue, dropped.Base, dropped.Head), fmt.Sprintf(pwNoAskAgain, dropped.Base)}
}

func pwDroppedBody(issue string, dropped record.DroppedMergeForward) string {
	return strings.Join(append(append([]string{fmt.Sprintf(pwMovedIntoTheWait, issue)}, pwDropped(issue, dropped)...), pwNextTask), " ")
}

func pwToldR10(t *testing.T, ended []record.PhaseEnded, role claim.Role, from phase.Phase, reason string, dropped *record.DroppedMergeForward) {
	t.Helper()
	if len(ended) != 1 || ended[0].Role != role || ended[0].From != from || ended[0].To != phase.AwaitingChildren ||
		ended[0].Reason != reason {
		t.Fatalf("phase-ended messages = %+v, want one to the %s out of %s into awaiting_children, no task following, for %q",
			ended, role, from, reason)
	}
	message := ended[0].Message(spParent)
	want := []string{
		"the daemon ended your " + string(from) + " phase, and the issue is in awaiting_children now: it waits on its open Dispatch children, and no task of yours follows.",
		"A completion of " + string(from) + " is refused (HANDOFF_NOT_CURRENT_PHASE).",
	}
	var unsaid string
	switch {
	case dropped == nil:
		want, unsaid = append(want, fmt.Sprintf(pwCommitAndPush, from)), "merge forward"
	case role == claim.RoleImplementer:
		want = append(append(want, fmt.Sprintf(pwFinishStarted, from)), pwDropped(spParent, *dropped)...)
	default:
		want, unsaid = append(want, fmt.Sprintf(pwWriteNothing, from)), "Commit and push"
	}
	for _, said := range append(want, pwNextTask, spChild+" (todo)") {
		if !strings.Contains(message, said) {
			t.Fatalf("the %s was told %q, want it to say %q", role, message, said)
		}
	}
	if unsaid != "" && strings.Contains(message, unsaid) {
		t.Fatalf("the %s was told %q, want no %q in it", role, message, unsaid)
	}
	if strings.Contains(message, pwLeaveUncommitted) {
		t.Fatalf("the %s was told %q, want no %q in it: each form says what the worker does with what it has", role, message, pwLeaveUncommitted)
	}
	if !reflect.DeepEqual(ended[0].MergeForward, dropped) {
		t.Fatalf("the phase-ended message names the dropped merge forward %+v, want %+v", ended[0].MergeForward, dropped)
	}
}

func pwRoleToken(t *testing.T, key string, role claim.Role) claim.Token {
	t.Helper()
	project, err := claim.ProjectToken(testProject)
	if err != nil {
		t.Fatalf("project token of %s: %v", testProject, err)
	}
	token, err := claim.NewToken(project, key, role)
	if err != nil {
		t.Fatalf("claim token of the %s of %s: %v", role, key, err)
	}
	return token
}

func pwToldImplementer(t *testing.T, pool *pgxpool.Pool, dropped *record.DroppedMergeForward) {
	t.Helper()
	token := string(pwRoleToken(t, spParent, claim.RoleImplementer))
	var told, want []record.RoleMessage
	for _, message := range pwPayloads[record.RoleMessage](t, pool, spParent) {
		if message.Role == token {
			told = append(told, message)
		}
	}
	if dropped != nil {
		want = []record.RoleMessage{{Role: token, Body: pwDroppedBody(spParent, *dropped)}}
	}
	if !reflect.DeepEqual(told, want) {
		t.Errorf("role messages to the implementer = %+v, want %+v", told, want)
	}
}

func pwAsked(at phase.Phase, landed bool) *record.MergeForward {
	why := record.ConflictRulesUnread
	if at == phase.Accepting {
		why = record.ConflictMergeNext
	}
	asked := &record.MergeForward{Head: "head-42", Base: "main", Phase: at, Why: why, AskedAt: fixedNow.Add(-30 * time.Minute)}
	if landed {
		asked.Head, asked.Landed = "head-41", "head-42"
	}
	return asked
}

func pwSeedForward(t *testing.T, pool *pgxpool.Pool, asked *record.MergeForward) {
	t.Helper()
	if asked == nil {
		return
	}
	inTx(t, pool, func(tx pgx.Tx) {
		records := record.NewStore()
		pr, err := records.PullRequestOnBranch(context.Background(), tx, spParent, claim.IssueBranch(spParent))
		if err != nil || pr == nil {
			t.Fatalf("read the pull request of %s = %+v, %v; want the one recorded", spParent, pr, err)
		}
		pr.MergeForward = asked
		if err := records.PutPullRequest(context.Background(), tx, *pr); err != nil {
			t.Fatalf("record the merge forward of %s: %v", spParent, err)
		}
	})
}

func pwConflicting(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		records := record.NewStore()
		pr, err := records.PullRequestOnBranch(context.Background(), tx, spParent, claim.IssueBranch(spParent))
		if err != nil || pr == nil {
			t.Fatalf("read the pull request of %s = %+v, %v; want the one recorded", spParent, pr, err)
		}
		pr.Mergeability, pr.MergeState, pr.ConflictingHead = record.MergeabilityConflicting, record.MergeStateDirty, pr.HeadSHA
		if err := records.PutPullRequest(context.Background(), tx, *pr); err != nil {
			t.Fatalf("record the conflict of %s: %v", spParent, err)
		}
	})
}

func pwForwardOf(t *testing.T, pool *pgxpool.Pool) *record.MergeForward {
	t.Helper()
	var asked *record.MergeForward
	inTx(t, pool, func(tx pgx.Tx) {
		pr, err := record.NewStore().PullRequestOnBranch(context.Background(), tx, spParent, claim.IssueBranch(spParent))
		if err != nil || pr == nil {
			t.Fatalf("read the pull request of %s = %+v, %v; want the one recorded", spParent, pr, err)
		}
		asked = pr.MergeForward
	})
	return asked
}

func pwInProgressOver(status string) []record.StatusWrite {
	if status == "in_progress" {
		return nil
	}
	return []record.StatusWrite{record.OrdinaryStatusWrite("in_progress", status, "")}
}

func pwStatuses(t *testing.T, pool *pgxpool.Pool, key string, want []record.StatusWrite) {
	t.Helper()
	if got := statusWritesOf(t, pool, key); len(got) != len(want) || (len(want) > 0 && !reflect.DeepEqual(got, want)) {
		t.Fatalf("status writes of %s = %+v, want %+v", key, got, want)
	}
}

func pwNotice(t *testing.T, pool *pgxpool.Pool, from, start phase.Phase, cause string, open ...string) record.Notice {
	t.Helper()
	told := spNotices(t, pool, spParent)
	if len(told) != 1 {
		t.Fatalf("awaiting-children notices = %+v, want one", told)
	}
	notice := told[0]
	if notice.Role != claim.RoleArchitect || notice.Phase != from {
		t.Fatalf("the notice = %+v, want it to the architect, of %s", notice, from)
	}
	for _, want := range []string{
		spParent + " is in awaiting_children, holding the start of " + string(start) + ": " + cause + ".",
		"No phase of " + spParent + " starts while Dispatch shows an open child under it: " + strings.Join(open, ", ") + ".",
	} {
		if !strings.Contains(notice.Reason, want) {
			t.Fatalf("the notice's reason %q does not say %q", notice.Reason, want)
		}
	}
	return notice
}

func pwHeld(t *testing.T, pool *pgxpool.Pool, key string, start phase.Phase, cause string, open ...string) record.ChildrenWait {
	t.Helper()
	got := issue(t, pool, key)
	wait := got.ChildrenWait
	if got.Phase != phase.AwaitingChildren || wait == nil || wait.Start != start {
		t.Fatalf("%s = phase %s, held start %+v, worker starts %+v; want awaiting_children holding the start of %s, since %v is open",
			key, got.Phase, wait, pwWorkerStarts(t, pool, key), start, open)
	}
	if want := cause + ", while these Dispatch children of " + key + " were open: " + strings.Join(open, ", "); wait.Reason != want {
		t.Fatalf("the held start's reason = %q, want %q", wait.Reason, want)
	}
	if !wait.Since.Equal(fixedNow) || !strings.Contains(wait.Task, "Phase: "+string(start)+".") {
		t.Fatalf("the held start = %+v, want the task of %s, held since %s", wait, start, fixedNow)
	}
	if got.Status != "in_progress" || got.ChildrenWaitedAt == nil || !got.ChildrenWaitedAt.Equal(fixedNow) {
		t.Fatalf("%s = status %s, waited at %v; want in_progress, %s", key, got.Status, got.ChildrenWaitedAt, fixedNow)
	}
	if holdsSlot(t, pool, key) {
		t.Fatalf("slots = %+v, want none for %s: awaiting_children keeps none", slots(t, pool), key)
	}
	if starts := pwWorkerStarts(t, pool, key); len(starts) != 0 {
		t.Fatalf("worker starts of %s = %+v, want none: no phase of a waiting parent starts", key, starts)
	}
	return *wait
}

type pwMove struct {
	name    string
	from    phase.Phase
	seed    func(*testing.T, *pgxpool.Pool)
	source  string
	fact    intake.Fact
	start   phase.Phase
	cause   string
	summary string
	verdict string
	pass    int
	pairs   map[string]int
}

func pwMoves(t *testing.T) []pwMove {
	t.Helper()
	complete := func(role claim.Role, summary, verdict, rec string) intake.HandoffComplete {
		return intake.HandoffComplete{Generation: 1, Issue: spParent, Role: role, Claim: pwRoleToken(t, spParent, role), Summary: summary,
			Verdict: verdict, Commit: "head-42", HandoffRecord: rec, HandoffVersion: 1}
	}
	back := func(by claim.Role, to phase.Phase, reason string) intake.BackwardMove {
		return intake.BackwardMove{Issue: spParent, Requester: by, To: to, Reason: reason}
	}
	return []pwMove{
		{name: "the planner's completion", from: phase.Planning, source: "api",
			fact:  complete(claim.RolePlanner, "planned", "", "plan-1"),
			start: phase.Implementing, cause: "the planner completed planning", summary: "planned"},
		{name: "the implementer's completion", from: phase.Implementing, source: "api",
			fact:  complete(claim.RoleImplementer, "implemented", "", "implement-1"),
			start: phase.Testing, cause: "the implementer completed implementing", summary: "implemented"},
		{name: "the tester's pass", from: phase.Testing, source: "api",
			fact:  complete(claim.RoleTester, "every check passed", "pass", "test-1"),
			start: phase.Reviewing, cause: "the tester completed testing", summary: "every check passed", verdict: "pass"},
		{name: "the tester's fail counts its pair and fires no hook", from: phase.Testing, source: "api",
			fact:  complete(claim.RoleTester, "a check failed", "fail", "test-1"),
			start: phase.Implementing, cause: "the tester completed testing", summary: "a check failed", verdict: "fail",
			pass: 1, pairs: map[string]int{"testing-implementing": 1}},
		{name: "the reviewer's approval", from: phase.Reviewing, seed: func(t *testing.T, pool *pgxpool.Pool) { pwReviewed(t, pool) },
			source: "github", fact: pwReview("APPROVED", "the change is right"),
			start: phase.Accepting, cause: "a review approved the head", summary: pwReviewSummary},
		{name: "the reviewer's request for changes sends the work back", from: phase.Reviewing,
			seed:   func(t *testing.T, pool *pgxpool.Pool) { pwReviewed(t, pool) },
			source: "github", fact: pwReview("CHANGES_REQUESTED", "rename the widget"),
			start: phase.Implementing, cause: "a review asked for changes: rename the widget", summary: pwReviewSummary,
			pass: 1, pairs: map[string]int{"reviewing-implementing": 1}},
		{name: "the architect's request_backward_move from accepting to implementing", from: phase.Accepting, source: "api",
			fact:  back(claim.RoleArchitect, phase.Implementing, "the acceptance found a gap"),
			start: phase.Implementing, cause: "moved back to implementing by the architect: the acceptance found a gap",
			pass: 1, pairs: map[string]int{"accepting-implementing": 1}},
		{name: "the architect's request_backward_move from accepting to testing", from: phase.Accepting, source: "api",
			fact:  back(claim.RoleArchitect, phase.Testing, "the checks must run again"),
			start: phase.Testing, cause: "moved back to testing by the architect: the checks must run again",
			pass: 1, pairs: map[string]int{"accepting-testing": 1}},
		{name: "the tester's request_backward_move to implementing", from: phase.Testing, source: "api",
			fact:  back(claim.RoleTester, phase.Implementing, "the build is red"),
			start: phase.Implementing, cause: "moved back to implementing by the tester: the build is red",
			pass: 1, pairs: map[string]int{"testing-implementing": 1}},
	}
}

func pwHoldsMove(t *testing.T, move pwMove) {
	pool := migratedPool(t)
	admission := pwAdmission(t, 2)
	spSeedParent(t, pool, spParent, move.from, record.MainRule.PhaseKeepsSlot(move.from), nil)
	pwPullRequest(t, pool, spParent, record.PullRequestOpen)
	seedMirrorChild(t, pool, spChild, "todo", spParent)
	if move.seed != nil {
		move.seed(t, pool)
	}

	pwApplied(t, pool, admission, move.source, "move", pwRouted(t, pool, move.fact))

	pwHeld(t, pool, spParent, move.start, move.cause, spChild+" (todo)")
	notice := pwNotice(t, pool, move.from, move.start, move.cause, spChild+" (todo)")
	if notice.Summary != move.summary || notice.Verdict != move.verdict {
		t.Fatalf("the notice = %+v, want the summary %q and the verdict %q of the notice it replaces", notice, move.summary, move.verdict)
	}
	want := map[record.NoticeKind]int{workflow.AwaitingChildrenNoticeKind: 1}
	if kinds := pwNoticeKinds(t, pool, spParent); !maps.Equal(kinds, want) {
		t.Fatalf("notices by kind = %v, want %v: no phase-finished notice", kinds, want)
	}
	pwStatuses(t, pool, spParent, pwInProgressOver(workflow.PhaseStatus(move.from)))
	if counts := pwCounts(t, pool, spParent); counts.Pass != move.pass || !maps.Equal(counts.BackwardMoves, move.pairs) {
		t.Fatalf("the task's counts = pass %d, moves %v; want pass %d, moves %v", counts.Pass,
			counts.BackwardMoves, move.pass, move.pairs)
	}
	if prompts := pwPayloads[record.HookPrompt](t, pool, spParent); len(prompts) != 0 {
		t.Fatalf("hook prompts = %+v, want none while the parent waits", prompts)
	}
	if posts := pwPayloads[record.MessagePost](t, pool, spParent); len(posts) != 0 {
		t.Fatalf("messages = %+v, want none: no hook's firing message, and no cap message below the cap", posts)
	}
	if ended := pwPayloads[record.PhaseEnded](t, pool, spParent); len(ended) != 0 {
		t.Fatalf("phase-ended messages = %+v, want none: the role that made the move ended its own phase", ended)
	}

	spPass(t, pool, admission)
	if kinds := pwNoticeKinds(t, pool, spParent); !maps.Equal(kinds, want) {
		t.Fatalf("notices by kind after a second pass = %v, want still %v", kinds, want)
	}
	if again := pwPayloads[record.PhaseEnded](t, pool, spParent); len(again) != 0 {
		t.Fatalf("phase-ended messages after a second pass = %+v, want still none", again)
	}
}

func pwStopTester(t *testing.T) (*pgxpool.Pool, *Admission, claim.Token) {
	t.Helper()
	pool := migratedPool(t)
	admission := pwAdmission(t, 2)
	token := pwMidPhase(t, pool, spParent, phase.Testing, supervise.StateIdle, "")
	seedMirrorChild(t, pool, spChild, "todo", spParent)
	spPass(t, pool, admission)
	return pool, admission, token
}

type pwPath struct {
	name  string
	at    phase.Phase
	ended claim.Role
	seed  func(*testing.T, *pgxpool.Pool) *Admission
	move  func(*testing.T, *pgxpool.Pool, *Admission)
}

func pwFailedTester(t *testing.T, pool *pgxpool.Pool) *Admission {
	t.Helper()
	admission := pwAdmission(t, 2)
	spSeedParent(t, pool, spParent, phase.Testing, true, nil)
	pwPullRequest(t, pool, spParent, record.PullRequestOpen)
	pwApplied(t, pool, admission, "supervisor", "failed", intake.ClaimFailed{Issue: spParent, Role: claim.RoleTester,
		Reason: "the launch budget ran out"})
	if got := issue(t, pool, spParent); got.Phase != phase.Testing || got.Hold != nil {
		t.Fatalf("the parent after its tester's claim failed = phase %s, hold %+v; want testing, no hold: a failed claim holds nothing", got.Phase, got.Hold)
	}
	return admission
}

func pwHeldFromTesting(t *testing.T, pool *pgxpool.Pool) *Admission {
	t.Helper()
	spSeedParent(t, pool, spParent, phase.Held, true, func(held *record.Issue) {
		held.Hold = &record.Hold{From: phase.Testing}
	})
	pwPullRequest(t, pool, spParent, record.PullRequestOpen)
	return pwAdmission(t, 2)
}

func pwHoldFailed(t *testing.T, pool *pgxpool.Pool, from phase.Phase) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		records := record.NewStore()
		if err := records.HoldTask(context.Background(), tx, storedTaskID(t, tx, records, spParent, 1, planwords.DefaultTask), ""); err != nil {
			t.Fatalf("hold the task of %s as a failure held it: %v", spParent, err)
		}
	})
	held := issue(t, pool, spParent)
	held.Phase, held.Hold = phase.Held, &record.Hold{From: from}
	putIssue(t, pool, held)
}

func pwPaths(t *testing.T) []pwPath {
	t.Helper()
	var paths []pwPath
	for _, move := range pwMoves(t) {
		paths = append(paths, pwPath{name: move.name, at: move.from,
			seed: func(t *testing.T, pool *pgxpool.Pool) *Admission {
				admission := pwAdmission(t, 2)
				spSeedParent(t, pool, spParent, phase.Admitted, false, nil)
				pwPullRequest(t, pool, spParent, record.PullRequestOpen)
				spSeedParent(t, pool, spParent, move.from, record.MainRule.PhaseKeepsSlot(move.from), nil)
				if move.seed != nil {
					move.seed(t, pool)
				}
				return admission
			},
			move: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
				pwApplied(t, pool, admission, move.source, "move", pwRouted(t, pool, move.fact))
			}})
	}
	return append(paths,
		pwPath{name: "the architect's retry of a parent held from testing", at: phase.Testing, seed: pwHeldFromTesting,
			move: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
				pwApplied(t, pool, admission, "api", "retry", intake.RetryOrEscalate{Issue: spParent, Decision: intake.RetryDecision,
					Reason: "the runner is back"})
			}},
		pwPath{name: "the operator's restart of a parent whose tester's claim failed", at: phase.Testing, seed: pwFailedTester,
			move: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
				pwApplied(t, pool, admission, "api", "restart", intake.RestartPhase{Issue: spParent, Role: claim.RoleTester})
			}},
		pwPath{name: "a todo on a root held from testing", at: phase.Testing,
			seed: func(t *testing.T, pool *pgxpool.Pool) *Admission {
				spSeedParent(t, pool, spParent, phase.Held, true, func(held *record.Issue) {
					held.Hold, held.Status, held.DispatchStatus, held.LastDispatchSeq = &record.Hold{From: phase.Testing}, "testing", "testing", 4
				})
				pwPullRequest(t, pool, spParent, record.PullRequestOpen)
				return pwAdmission(t, 2)
			},
			move: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
				pwApplied(t, pool, admission, "dispatch", "todo", intake.DispatchIssue{Key: spParent, ResolvedRepo: "acme/widgets", Seq: 5,
					Type: "issue.updated", Status: "todo", Title: spParent, Rank: spParent, HandedOver: true})
			}},
		pwPath{name: "the pass on a parent in accepting", at: phase.Accepting,
			seed: func(t *testing.T, pool *pgxpool.Pool) *Admission {
				spSeedParent(t, pool, spParent, phase.Accepting, false, nil)
				pwPullRequest(t, pool, spParent, record.PullRequestOpen)
				return pwAdmission(t, 2)
			},
			move: spPass},
		pwPath{name: "the pass on a start of testing written and not delivered", at: phase.Testing,
			seed: func(t *testing.T, pool *pgxpool.Pool) *Admission {
				admission := pwAdmission(t, 1)
				seedStarted(t, pool, spFiller, phase.Implementing, nil)
				spSeedParent(t, pool, spParent, phase.Testing, false, nil)
				pwPullRequest(t, pool, spParent, record.PullRequestOpen)
				seedStandingEntry(t, pool, record.PhaseRow{Issue: spParent, Role: claim.RoleTester, Claim: pwRoleToken(t, spParent, claim.RoleTester)},
					2, pwTask(spParent, phase.Testing), fixedNow.Add(-time.Hour))
				inTx(t, pool, func(tx pgx.Tx) {
					if err := workflow.StartOrOwe(context.Background(), tx, record.NewStore(), spParent, record.SuperviseRequest{Op: "start",
						Tree: spParent, Role: claim.RoleTester, Task: pwTask(spParent, phase.Testing), Generation: 1,
						Phase: phase.Testing, Entry: 2}, fixedNow); err != nil {
						t.Fatalf("write the tester's start: %v", err)
					}
				})
				spPass(t, pool, admission)
				if starts := pwWorkerStarts(t, pool, spParent); len(starts) != 1 || !starts[0].needsSlot || starts[0].claimable || holdsSlot(t, pool, spParent) {
					t.Fatalf("starts of %s before the child = %+v, want the tester's waiting for the slot the cap does not give it", spParent, starts)
				}
				return admission
			},
			move: spPass},
		pwPath{name: "the pass on a tester in the middle of testing", at: phase.Testing, ended: claim.RoleTester,
			seed: func(t *testing.T, pool *pgxpool.Pool) *Admission {
				pwMidPhase(t, pool, spParent, phase.Testing, supervise.StateIdle, "")
				return pwAdmission(t, 2)
			},
			move: spPass},
	)
}

type pwForward struct {
	name    string
	asked   func(phase.Phase) *record.MergeForward
	dropped *record.DroppedMergeForward
}

func pwForwards() []pwForward {
	return []pwForward{
		{name: "no merge forward", asked: func(phase.Phase) *record.MergeForward { return nil }},
		{name: "a merge forward asked and not landed", asked: func(at phase.Phase) *record.MergeForward { return pwAsked(at, false) },
			dropped: &record.DroppedMergeForward{Head: "head-42", Base: "main", Role: claim.RoleImplementer}},
		{name: "a merge forward that landed", asked: func(at phase.Phase) *record.MergeForward { return pwAsked(at, true) }},
	}
}

func pwDropsForward(t *testing.T, path pwPath, forward pwForward) {
	pool := migratedPool(t)
	admission := path.seed(t, pool)
	asked := path.at
	place := record.TaskPlace{Kind: record.PlaceStep, Position: slices.Index(phase.Order, asked) + 1}
	implementation := record.TaskPlace{Kind: record.PlaceStep, Position: slices.Index(phase.Order, phase.Implementing) + 1}
	if !classify.MergeForwardStands(implementation, place) {
		asked = phase.Implementing
	}
	pwSeedForward(t, pool, forward.asked(asked))
	seedMirrorChild(t, pool, spChild, "todo", spParent)

	path.move(t, pool, admission)

	got := issue(t, pool, spParent)
	if got.Phase != phase.AwaitingChildren || got.ChildrenWait == nil {
		t.Fatalf("%s = phase %s, held start %+v; want awaiting_children, since %s (todo) is open", spParent, got.Phase, got.ChildrenWait, spChild)
	}
	if left := pwForwardOf(t, pool); left != nil {
		t.Fatalf("the merge forward of %s = %+v, want it dropped by the move", spParent, left)
	}
	pwToldImplementer(t, pool, forward.dropped)
	ended := pwPayloads[record.PhaseEnded](t, pool, spParent)
	if path.ended == "" {
		if len(ended) != 0 {
			t.Fatalf("phase-ended messages = %+v, want none: the move stopped no worker in the middle of its phase", ended)
		}
		return
	}
	pwToldR10(t, ended, path.ended, path.at, got.ChildrenWait.Reason, forward.dropped)
}

// If this test fails because it is brittle, delete it.
func TestParentWaitsHoldsEveryPhaseStart(t *testing.T) {
	t.Parallel()
	for _, move := range pwMoves(t) {
		t.Run(move.name, func(t *testing.T) { pwHoldsMove(t, move) })
	}

	t.Run("the tester's fail at a head conflicting with its base, its merge forward open, counts the pass, no pair and no hook", func(t *testing.T) {
		conflictAsked := func(t *testing.T, pool *pgxpool.Pool) {
			pwConflicting(t, pool)
			pwSeedForward(t, pool, pwAsked(phase.Testing, false))
		}
		pwHoldsMove(t, pwMove{name: "the tester's fail at a head conflicting with its base", from: phase.Testing, seed: conflictAsked,
			source: "api", fact: intake.HandoffComplete{Generation: 1, Issue: spParent, Role: claim.RoleTester, Claim: pwRoleToken(t, spParent, claim.RoleTester),
				Summary: "a check failed", Verdict: "fail", Commit: "head-42", HandoffRecord: "test-1", HandoffVersion: 1},
			start: phase.Implementing, cause: "the tester completed testing", summary: "a check failed", verdict: "fail", pass: 1})
	})

	t.Run("every move into awaiting_children tells the implementer of a merge forward it drops", func(t *testing.T) {
		paths := pwPaths(t)
		if len(paths) != 15 {
			t.Fatalf("the paths into awaiting_children = %d, want the 15 there are", len(paths))
		}
		for _, path := range paths {
			for _, forward := range pwForwards() {
				t.Run(path.name+", "+forward.name, func(t *testing.T) { pwDropsForward(t, path, forward) })
			}
		}
	})

	t.Run("a merge forward an older daemon asked in testing, its hold delivered, is dropped when the next pass stops the tester", func(t *testing.T) {
		pool := migratedPool(t)
		admission := pwAdmission(t, 2)
		pwMidPhase(t, pool, spParent, phase.Testing, supervise.StateIdle, "")
		pwConflicting(t, pool)
		asked := pwAsked(phase.Testing, false)
		asked.Role = claim.RoleImplementer
		pwSeedForward(t, pool, asked)
		ask := record.MergeForwardMessage{Role: claim.RoleImplementer, Step: record.MergeForwardAsk, Head: "head-42", Base: "main",
			Phase: phase.Testing, PullRequest: 42, Why: record.ConflictRulesUnread}
		hold := ask
		hold.Role, hold.Step = claim.RoleTester, record.MergeForwardHold
		inTx(t, pool, func(tx pgx.Tx) {
			ctx := context.Background()
			records := record.NewStore()
			for _, message := range []record.MergeForwardMessage{ask, hold} {
				row, err := record.NewOutboxRow(spParent, message, asked.AskedAt)
				if err != nil {
					t.Fatalf("build the %s's %s: %v", message.Role, message.Step, err)
				}
				id, err := records.EnqueueID(ctx, tx, row)
				if err != nil {
					t.Fatalf("queue the %s's %s: %v", message.Role, message.Step, err)
				}
				if message.Step == record.MergeForwardHold {
					if err := records.FinishOutbox(ctx, tx, id, ""); err != nil {
						t.Fatalf("finish the tester's hold %d: %v", id, err)
					}
				}
			}
		})
		seedMirrorChild(t, pool, spChild, "todo", spParent)

		spPass(t, pool, admission)

		const cause = "the admission pass stopped the tester's testing phase"
		wait := pwHeld(t, pool, spParent, phase.Testing, cause, spChild+" (todo)")
		if starts := pwWorkerStarts(t, pool, spParent); len(starts) != 0 {
			t.Fatalf("worker starts = %+v, want none: the pass started no phase", starts)
		}
		queued := pwPayloads[record.MergeForwardMessage](t, pool, spParent)
		if len(queued) != 1 || !reflect.DeepEqual(queued[0], ask) {
			t.Fatalf("merge-forward messages queued = %+v, want the implementer's ask alone: the tester's hold was delivered", queued)
		}
		inTx(t, pool, func(tx pgx.Tx) {
			_, _, left, err := workflow.MergeForwardAt(context.Background(), record.NewStore(), tx, spParent, queued[0])
			if err != nil || left != "the record holds no merge forward" {
				t.Fatalf("the queued ask to the implementer is left %q (%v), want it undelivered: the record holds no merge forward", left, err)
			}
		})
		dropped := &record.DroppedMergeForward{Head: "head-42", Base: "main", Role: claim.RoleImplementer}
		pwToldImplementer(t, pool, dropped)
		pwToldR10(t, pwPayloads[record.PhaseEnded](t, pool, spParent), claim.RoleTester, phase.Testing, wait.Reason, dropped)
	})

	t.Run("a pass that stops implementing after a merge forward's ask reached the implementer", func(t *testing.T) {
		pool := migratedPool(t)
		admission := pwAdmission(t, 2)
		pwMidPhase(t, pool, spParent, phase.Implementing, supervise.StateIdle, "")
		pwSeedForward(t, pool, pwAsked(phase.Implementing, false))

		pwApplied(t, pool, admission, "dispatch", "released", intake.DispatchIssue{Key: spChild, ResolvedRepo: "acme/widgets", Seq: 1,
			Type: "issue.updated", Status: "todo", Title: spChild, Parent: spParent, Rank: spChild, HandedOver: true})

		wait := pwHeld(t, pool, spParent, phase.Implementing, "the admission pass stopped the implementer's implementing phase", spChild+" (todo)")
		if left := pwForwardOf(t, pool); left != nil {
			t.Fatalf("the merge forward of %s = %+v, want it dropped by the move", spParent, left)
		}
		if messages := pwPayloads[record.RoleMessage](t, pool, spParent); len(messages) != 0 {
			t.Errorf("role messages = %+v, want none: the implementer is told in its phase-ended message", messages)
		}
		pwToldR10(t, pwPayloads[record.PhaseEnded](t, pool, spParent), claim.RoleImplementer, phase.Implementing, wait.Reason,
			&record.DroppedMergeForward{Head: "head-42", Base: "main", Role: claim.RoleImplementer})
	})

	t.Run("a pass that drops a merge forward asked of the merger tells the merger on its role topic", func(t *testing.T) {
		pool := migratedPool(t)
		admission := pwAdmission(t, 2)
		pwMidPhase(t, pool, spParent, phase.Testing, supervise.StateIdle, "")
		asked := pwAsked(phase.Merging, false)
		asked.Role, asked.Why = claim.RoleMerger, record.ConflictMergeNext
		pwSeedForward(t, pool, asked)

		pwApplied(t, pool, admission, "dispatch", "released", intake.DispatchIssue{Key: spChild, ResolvedRepo: "acme/widgets", Seq: 1,
			Type: "issue.updated", Status: "todo", Title: spChild, Parent: spParent, Rank: spChild, HandedOver: true})

		wait := pwHeld(t, pool, spParent, phase.Testing, "the admission pass stopped the tester's testing phase", spChild+" (todo)")
		if left := pwForwardOf(t, pool); left != nil {
			t.Fatalf("the merge forward of %s = %+v, want it dropped by the move", spParent, left)
		}
		dropped := record.DroppedMergeForward{Head: "head-42", Base: "main", Role: claim.RoleMerger}
		merger := string(pwRoleToken(t, spParent, claim.RoleMerger))
		want := []record.RoleMessage{{Role: merger, Body: pwDroppedBody(spParent, dropped)}}
		if told := pwPayloads[record.RoleMessage](t, pool, spParent); !reflect.DeepEqual(told, want) {
			t.Fatalf("role messages = %+v, want only %+v: the merger's role topic is told of the merge forward asked of it", told, want)
		}
		ended := pwPayloads[record.PhaseEnded](t, pool, spParent)
		if len(ended) != 1 || ended[0].Role != claim.RoleTester || ended[0].Reason != wait.Reason || !reflect.DeepEqual(ended[0].MergeForward, &dropped) {
			t.Fatalf("phase-ended messages = %+v, want one to the tester naming the dropped merge forward %+v", ended, dropped)
		}
		writeNothing := "Do not write to the shared working copy or push the assigned branch while the merger may be merging. You can save your own existing work in a separate recovery copy. Put what you found on the Dispatch issue, and do no more work on testing."
		if message := ended[0].Message(spParent); !strings.Contains(message, writeNothing) || strings.Contains(message, "Commit and push") {
			t.Fatalf("the tester was told %q, want %q in it and no %q", message, writeNothing, "Commit and push")
		}
	})

	t.Run("a parent in accepting moves at the next admission pass", func(t *testing.T) {
		for _, tc := range []struct {
			name       string
			deployment bool
		}{
			{name: "the default steps"},
			{name: "a deployment step before acceptance", deployment: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				pool := migratedPool(t)
				admission := pwAdmission(t, 2)
				spSeedParent(t, pool, spParent, phase.Accepting, false, nil)
				pwPullRequest(t, pool, spParent, record.PullRequestOpen)
				const checkerSummary = "Checker verified the rollback path."
				if tc.deployment {
					version, tasks, steps := ownersPlanRows(t, spParent, spParent, 1, record.PlanTask{State: record.TaskWaiting})
					steps[1].Role, steps[1].Type = string(checker), "testing"
					steps = append(steps, record.PlanStep{Issue: spParent, Generation: 1, Task: "a", Position: 3,
						Role: "acceptance", AgentKey: "owner", Type: "review"})
					inTx(t, pool, func(tx pgx.Tx) {
						if err := replaceSeededPlan(t.Context(), tx, record.NewStore(), spParent, version, tasks, steps, phase.Accepting); err != nil {
							t.Fatalf("seed the plan with a checker before acceptance: %v", err)
						}
					})
					spSeedPhase(t, pool, record.PhaseRow{Issue: spParent, Role: checker, Claim: pwRoleToken(t, spParent, checker),
						StepTask: "a", StepPlace: 2, HandoffCommit: "head-42", Verdict: "pass", Summary: checkerSummary,
						CompletedAt: fixedNow.Add(-time.Hour)})
				}
				seedMirrorChild(t, pool, spChild, "todo", spParent)

				spPass(t, pool, admission)

				const cause = "the head the step before accepting passed waited in accepting for the architect's sign-off"
				wait := pwHeld(t, pool, spParent, phase.Accepting, cause, spChild+" (todo)")
				pwNotice(t, pool, phase.Accepting, phase.Accepting, cause, spChild+" (todo)")
				pwStatuses(t, pool, spParent, pwInProgressOver("needs_review"))
				if ended := pwPayloads[record.PhaseEnded](t, pool, spParent); len(ended) != 0 {
					t.Fatalf("phase-ended messages = %+v, want none: no worker runs in accepting", ended)
				}
				if tc.deployment {
					if count := strings.Count(wait.Task, " Step 2 (checker) reported: pass."); count != 1 {
						t.Fatalf("the saved acceptance task carries the checker's verdict %d times, want exactly once: %q", count, wait.Task)
					}
					if count := strings.Count(wait.Task, checkerSummary); count != 1 {
						t.Fatalf("the saved acceptance task carries the checker's summary %d times, want exactly once: %q", count, wait.Task)
					}
				}
			})
		}
	})

	t.Run("a parent whose implementer's start was written and waits for a slot moves at the pass, the start not delivered", func(t *testing.T) {
		pool := migratedPool(t)
		admission := pwAdmission(t, 1)
		seedStarted(t, pool, spFiller, phase.Implementing, nil)
		spSeedParent(t, pool, spParent, phase.Implementing, false, nil)
		pwPullRequest(t, pool, spParent, record.PullRequestOpen)
		seedStandingEntry(t, pool, record.PhaseRow{Issue: spParent, Role: claim.RoleImplementer, Claim: pwRoleToken(t, spParent, claim.RoleImplementer)},
			2, pwTask(spParent, phase.Implementing), fixedNow.Add(-time.Hour))
		inTx(t, pool, func(tx pgx.Tx) {
			if err := workflow.StartOrOwe(context.Background(), tx, record.NewStore(), spParent, record.SuperviseRequest{Op: "start",
				Tree: spParent, Role: claim.RoleImplementer, Task: pwTask(spParent, phase.Implementing), Generation: 1,
				Phase: phase.Implementing, Entry: 2}, fixedNow); err != nil {
				t.Fatalf("write the implementer's start: %v", err)
			}
		})
		spPass(t, pool, admission)
		if starts := pwWorkerStarts(t, pool, spParent); len(starts) != 1 || !starts[0].needsSlot || starts[0].claimable || holdsSlot(t, pool, spParent) {
			t.Fatalf("starts of %s before the child = %+v, want the implementer's waiting for the slot the cap does not give it", spParent, starts)
		}
		seedMirrorChild(t, pool, spChild, "todo", spParent)

		spPass(t, pool, admission)

		const cause = "its start of implementing was written and had not reached the implementer"
		if wait := pwHeld(t, pool, spParent, phase.Implementing, cause, spChild+" (todo)"); wait.Task != pwTask(spParent, phase.Implementing) {
			t.Fatalf("the held task = %q, want the task the implementer's phases row keeps for entry 2", wait.Task)
		}
		pwNotice(t, pool, phase.Implementing, phase.Implementing, cause, spChild+" (todo)")
		if starts := startsOf(t, pool, spParent); len(starts) != 0 {
			t.Fatalf("starts of %s = %+v, want none: the written start is finished and never delivered", spParent, starts)
		}
		if ended, retired := pwPayloads[record.PhaseEnded](t, pool, spParent), spRetired(t, pool, spParent); len(ended) != 0 || len(retired) != 0 {
			t.Fatalf("phase-ended messages = %+v, task retirements = %+v; want none: no worker had the phase", ended, retired)
		}
		pwStatuses(t, pool, spParent, nil)
	})

	parent := spParent
	for _, kind := range []struct {
		name   string
		status string
		seed   func(*testing.T, *pgxpool.Pool)
	}{
		{name: "an open child in implementing holds the start", status: "in_progress", seed: func(t *testing.T, pool *pgxpool.Pool) {
			putIssue(t, pool, record.Issue{Key: spChild, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: testProject, Title: spChild, Tree: spParent, Parent: &parent, Phase: phase.Implementing, Generation: 1,
				Status: "in_progress", DispatchStatus: "in_progress", Rank: spChild, HandedOver: true, LastDispatchSeq: 1})
			takeSlot(t, pool, spChild)
			seedMirrorChild(t, pool, spChild, "in_progress", spParent)
		}},
		{name: "an open child released and waiting at admitted holds the start", status: "todo", seed: func(t *testing.T, pool *pgxpool.Pool) {
			putIssue(t, pool, record.Issue{Key: spChild, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: testProject, Title: spChild, Tree: spParent, Parent: &parent, Phase: phase.Admitted, Generation: 1,
				Status: "todo", DispatchStatus: "todo", Rank: spChild, HandedOver: true, LastDispatchSeq: 1})
			seedMirrorChild(t, pool, spChild, "todo", spParent)
		}},
		{name: "an open child the daemon never recorded, in triage, holds the start", status: "triage", seed: func(t *testing.T, pool *pgxpool.Pool) {
			seedMirrorChild(t, pool, spChild, "triage", spParent)
		}},
		{name: "an open child running as a tree of its own holds the start", status: "in_progress", seed: func(t *testing.T, pool *pgxpool.Pool) {
			seedStarted(t, pool, spChild, phase.Implementing, nil)
			seedMirrorChild(t, pool, spChild, "in_progress", spParent)
		}},
		{name: "an open child itself in awaiting_children holds the start", status: "in_progress", seed: func(t *testing.T, pool *pgxpool.Pool) {
			waited := fixedNow.Add(-time.Hour)
			putIssue(t, pool, record.Issue{Key: spChild, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: testProject, Title: spChild, Tree: spParent, Parent: &parent, Phase: phase.AwaitingChildren, Generation: 1,
				Status: "in_progress", DispatchStatus: "in_progress", Rank: spChild, HandedOver: true, LastDispatchSeq: 1,
				ChildrenWait: &record.ChildrenWait{Start: phase.Implementing, Task: pwTask(spChild, phase.Implementing),
					Reason: "a review asked for changes, while these Dispatch children of LEGION-301 were open: LEGION-302 (backlog)", Since: waited},
				ChildrenWaitedAt: &waited})
			seedMirrorChild(t, pool, spChild, "in_progress", spParent)
			seedMirrorChild(t, pool, "LEGION-302", "backlog", spChild)
		}},
		{name: "a tree whose design gate is closed at a version above the approved one holds the start", status: "backlog",
			seed: func(t *testing.T, pool *pgxpool.Pool) {
				approved := 2
				seedGate(t, pool, record.DesignGate{Issue: spParent, ArtifactID: "5b0c2d7e-1f43-4a8e-9c6d-2e7f1a3b8d40", LatestVersion: 3,
					ApprovedVersion: &approved, EverOpened: true})
				seedMirrorChild(t, pool, spChild, "backlog", spParent)
			}},
	} {
		t.Run(kind.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := pwAdmission(t, 4)
			spSeedParent(t, pool, spParent, phase.Implementing, true, nil)
			pwPullRequest(t, pool, spParent, record.PullRequestOpen)
			kind.seed(t, pool)

			pwApplied(t, pool, admission, "api", "implemented", intake.HandoffComplete{Generation: 1, Issue: spParent,
				Role: claim.RoleImplementer, Claim: pwRoleToken(t, spParent, claim.RoleImplementer), Summary: "implemented", Commit: "head-42", HandoffRecord: "implement-1", HandoffVersion: 1})

			open := spChild + " (" + kind.status + ")"
			pwHeld(t, pool, spParent, phase.Testing, "the implementer completed implementing", open)
			pwNotice(t, pool, phase.Implementing, phase.Testing, "the implementer completed implementing", open)
		})
	}

	t.Run("a child whose blocked_by link names the parent is named in the architect's notice", func(t *testing.T) {
		pool := migratedPool(t)
		admission := pwAdmission(t, 2)
		spSeedParent(t, pool, spParent, phase.Implementing, true, nil)
		pwPullRequest(t, pool, spParent, record.PullRequestOpen)
		seedMirrorChild(t, pool, spChild, "todo", spParent, spParent)

		pwApplied(t, pool, admission, "api", "implemented", intake.HandoffComplete{Generation: 1, Issue: spParent,
			Role: claim.RoleImplementer, Claim: pwRoleToken(t, spParent, claim.RoleImplementer), Summary: "implemented", Commit: "head-42", HandoffRecord: "implement-1", HandoffVersion: 1})

		notice := pwNotice(t, pool, phase.Implementing, phase.Testing, "the implementer completed implementing", spChild+" (todo)")
		if want := workflow.ChildCycleReason(spChild, spParent) + "."; !strings.Contains(notice.Reason, want) {
			t.Fatalf("the notice's reason %q does not name the child's link: %q", notice.Reason, want)
		}
	})

	t.Run("an implementer in the middle of implementing when its child is released", func(t *testing.T) {
		pool := migratedPool(t)
		admission := pwAdmission(t, 2)
		token := pwMidPhase(t, pool, spParent, phase.Implementing, supervise.StateIdle, "")

		pwApplied(t, pool, admission, "dispatch", "released", intake.DispatchIssue{Key: spChild, ResolvedRepo: "acme/widgets", Seq: 1,
			Type: "issue.updated", Status: "todo", Title: spChild, Parent: spParent, Rank: spChild, HandedOver: true})

		if child := issue(t, pool, spChild); child.Tree != spParent || child.Phase != phase.Admitted {
			t.Fatalf("the released child = tree %s, phase %s; want it recorded in %s's tree at admitted", child.Tree, child.Phase, spParent)
		}
		const cause = "the admission pass stopped the implementer's implementing phase"
		wait := pwHeld(t, pool, spParent, phase.Implementing, cause, spChild+" (todo)")
		if wait.Task != pwTask(spParent, phase.Implementing) {
			t.Fatalf("the held task = %q, want the implementer's task %q", wait.Task, pwTask(spParent, phase.Implementing))
		}
		pwNotice(t, pool, phase.Implementing, phase.Implementing, cause, spChild+" (todo)")
		pwToldR10(t, pwPayloads[record.PhaseEnded](t, pool, spParent), claim.RoleImplementer, phase.Implementing, wait.Reason, nil)

		pwRefused(t, pwApply(t, pool, admission, "api", "late", pwLate(spParent, claim.RoleImplementer, token, "implement-late")),
			"HANDOFF_NOT_CURRENT_PHASE", "the implementer's completion of the ended phase")
		if row := phaseRow(t, pool, spParent, claim.RoleImplementer); row.HandoffRecord == "implement-late" {
			t.Fatalf("the implementer's row = %+v, want the refused completion unrecorded", row)
		}

		spPass(t, pool, admission)
		if ended := pwPayloads[record.PhaseEnded](t, pool, spParent); len(ended) != 1 {
			t.Fatalf("phase-ended messages after a second pass = %+v, want still one", ended)
		}
		if told := spNotices(t, pool, spParent); len(told) != 1 {
			t.Fatalf("awaiting-children notices after a second pass = %+v, want still one", told)
		}
	})

	t.Run("an implementer whose pod the daemon released for idleness is sent the message that wakes it", func(t *testing.T) {
		pool := migratedPool(t)
		admission := pwAdmission(t, 2)
		token := pwMidPhase(t, pool, spParent, phase.Implementing, supervise.StateSuspended, supervise.SuspendedByReleased)
		seedMirrorChild(t, pool, spChild, "todo", spParent)

		spPass(t, pool, admission)

		wait := pwHeld(t, pool, spParent, phase.Implementing, "the admission pass stopped the implementer's implementing phase", spChild+" (todo)")
		pwToldR10(t, pwPayloads[record.PhaseEnded](t, pool, spParent), claim.RoleImplementer, phase.Implementing, wait.Reason, nil)
		if state, by := pwClaimState(t, pool, token); state != supervise.StateSuspended || by != supervise.SuspendedByReleased {
			t.Fatalf("the implementer's claim = %s by %q, want it released still, for the message's delivery to wake", state, by)
		}
	})

	t.Run("an implementer in a turn at the pass", func(t *testing.T) {
		pool := migratedPool(t)
		admission := pwAdmission(t, 2)
		token := pwMidPhase(t, pool, spParent, phase.Implementing, supervise.StateWorking, "")
		seedMirrorChild(t, pool, spChild, "todo", spParent)

		spPass(t, pool, admission)

		wait := pwHeld(t, pool, spParent, phase.Implementing, "the admission pass stopped the implementer's implementing phase", spChild+" (todo)")
		pwToldR10(t, pwPayloads[record.PhaseEnded](t, pool, spParent), claim.RoleImplementer, phase.Implementing, wait.Reason, nil)
		pwRefused(t, pwApply(t, pool, admission, "api", "late", pwLate(spParent, claim.RoleImplementer, token, "implement-late")),
			"HANDOFF_NOT_CURRENT_PHASE", "the completion of the implementer whose turn ran at the pass")
	})

	t.Run("a tester in the middle of testing, whose held testing comes back as testing", func(t *testing.T) {
		pool, admission, _ := pwStopTester(t)

		const cause = "the admission pass stopped the tester's testing phase"
		wait := pwHeld(t, pool, spParent, phase.Testing, cause, spChild+" (todo)")
		pwNotice(t, pool, phase.Testing, phase.Testing, cause, spChild+" (todo)")
		pwToldR10(t, pwPayloads[record.PhaseEnded](t, pool, spParent), claim.RoleTester, phase.Testing, wait.Reason, nil)
		pwStatuses(t, pool, spParent, pwInProgressOver("testing"))

		pnChildMerged(t, pool, spChild, spParent, 51)
		spPass(t, pool, admission)

		if back := issue(t, pool, spParent); back.Phase != phase.Testing || back.ChildrenWait != nil {
			t.Fatalf("the parent after its child is done = phase %s, held start %+v; want testing, the start it held", back.Phase, back.ChildrenWait)
		}
		starts := pwWorkerStarts(t, pool, spParent)
		if len(starts) != 1 || starts[0].role != claim.RoleTester {
			t.Fatalf("starts of %s = %+v, want one tester start", spParent, starts)
		}
		for _, want := range []string{"Phase: testing.", "start of testing", wait.Reason, pnMergedChildren(spParent, pnMerged(spChild, 51))} {
			if !strings.Contains(starts[0].task, want) {
				t.Fatalf("the tester's task = %q, want it to say %q", starts[0].task, want)
			}
		}
		pnAsksNoForwardMerge(t, "the tester's task", starts[0].task)
		pnBaseMergeTimes(t, "the tester's task", starts[0].task, 1)
	})

	t.Run("a retry delivered to the implementer, then a child opens: the held task and the return's task are the retry's", func(t *testing.T) {
		pool := migratedPool(t)
		admission := pwAdmission(t, 2)
		spSeedParent(t, pool, spParent, phase.Implementing, true, nil)
		pwPullRequest(t, pool, spParent, record.PullRequestOpen)
		token := pwRoleToken(t, spParent, claim.RoleImplementer)
		seedStandingEntry(t, pool, record.PhaseRow{Issue: spParent, Role: claim.RoleImplementer, Claim: token}, 3, pwTask(spParent, phase.Implementing), fixedNow.Add(-time.Hour))
		pwHoldFailed(t, pool, phase.Implementing)
		pwApplied(t, pool, admission, "api", "retry", intake.RetryOrEscalate{Issue: spParent, Decision: intake.RetryDecision,
			Reason: "the runner is back"})
		retry := pnWorkerStart(t, pool, spParent, claim.RoleImplementer)
		if run := entryRun(t, pool, spParent, claim.RoleImplementer); retry.Entry != 3 || !strings.Contains(retry.Task, "Reason: the runner is back.") ||
			run.Entry.Entry != 3 || run.Entry.Task != pwTask(spParent, phase.Implementing) {
			t.Fatalf("the retry's start = %+v over the implementer's run %+v; want the retry's own task on entry 3, the run's task the transition's", retry, run.Entry)
		}
		putWorkerClaim(t, pool, spParent, spParent, claim.RoleImplementer, 1, supervise.StateWorking, "")
		pwDeliver(t, pool, spParent, token, retry)
		seedMirrorChild(t, pool, spChild, "todo", spParent)

		spPass(t, pool, admission)

		wait := pwHeld(t, pool, spParent, phase.Implementing, "the admission pass stopped the implementer's implementing phase", spChild+" (todo)")
		if wait.Task != retry.Task {
			t.Fatalf("the held task = %q, want the retry's task the implementer was given, %q, not its entry's", wait.Task, retry.Task)
		}
		want := []record.SuperviseRequest{{Op: "retire_task", Tree: spParent, Role: claim.RoleImplementer, Generation: 1,
			Phase: phase.Implementing, Entry: 3}}
		if retired := spRetired(t, pool, spParent); !reflect.DeepEqual(retired, want) {
			t.Fatalf("task retirements = %+v, want %+v: the retry's task is the one the move takes back", retired, want)
		}

		pnChildMerged(t, pool, spChild, spParent, 51)
		spPass(t, pool, admission)

		if back := issue(t, pool, spParent); back.Phase != phase.Implementing || back.ChildrenWait != nil {
			t.Fatalf("the parent after its child is done = phase %s, held start %+v; want implementing, the start it held", back.Phase, back.ChildrenWait)
		}
		work := retry.Task + " " + pnMergedChildren(spParent, pnMerged(spChild, 51)) + "."
		if starts := pwWorkerStarts(t, pool, spParent); len(starts) != 1 || starts[0].role != claim.RoleImplementer || starts[0].task != work {
			t.Fatalf("starts of %s = %+v, want one implementer start on the retry's task %q", spParent, starts, work)
		}
	})

	t.Run("a retry delivered to the implementer whose turn then ends, then a child opens: the held task and the return's task are the retry's", func(t *testing.T) {
		pool := migratedPool(t)
		admission := pwAdmission(t, 2)
		spSeedParent(t, pool, spParent, phase.Implementing, true, nil)
		pwPullRequest(t, pool, spParent, record.PullRequestOpen)
		token := pwRoleToken(t, spParent, claim.RoleImplementer)
		seedStandingEntry(t, pool, record.PhaseRow{Issue: spParent, Role: claim.RoleImplementer, Claim: token}, 3, pwTask(spParent, phase.Implementing), fixedNow.Add(-time.Hour))
		pwHoldFailed(t, pool, phase.Implementing)
		pwApplied(t, pool, admission, "api", "retry", intake.RetryOrEscalate{Issue: spParent, Decision: intake.RetryDecision,
			Reason: "the runner is back"})
		retry := pnWorkerStart(t, pool, spParent, claim.RoleImplementer)
		if retry.Entry != 3 || !strings.Contains(retry.Task, "Reason: the runner is back.") || retry.Task == pwTask(spParent, phase.Implementing) {
			t.Fatalf("the retry's start = %+v; want the retry's own task on entry 3, not the entry's work", retry)
		}
		putWorkerClaim(t, pool, spParent, spParent, claim.RoleImplementer, 1, supervise.StateIdle, "")
		pwDeliver(t, pool, spParent, token, retry)
		retired, err := pool.Exec(context.Background(), `delete from pending_task_deliveries where claim_token = $1 and delivery_id = 'outbox:delivered'`,
			string(token))
		if err != nil || retired.RowsAffected() != 1 {
			t.Fatalf("retire the retry's delivery as the end of the turn that took it does = %d rows, %v; want the one delivery retired",
				retired.RowsAffected(), err)
		}
		seedMirrorChild(t, pool, spChild, "todo", spParent)

		spPass(t, pool, admission)

		wait := pwHeld(t, pool, spParent, phase.Implementing, "the admission pass stopped the implementer's implementing phase", spChild+" (todo)")
		if wait.Task != retry.Task {
			t.Fatalf("the held task = %q, want the retry's task the implementer was given, %q, not its entry's, though the turn that took it has ended",
				wait.Task, retry.Task)
		}

		pnChildMerged(t, pool, spChild, spParent, 51)
		spPass(t, pool, admission)

		if back := issue(t, pool, spParent); back.Phase != phase.Implementing || back.ChildrenWait != nil {
			t.Fatalf("the parent after its child is done = phase %s, held start %+v; want implementing, the start it held", back.Phase, back.ChildrenWait)
		}
		work := retry.Task + " " + pnMergedChildren(spParent, pnMerged(spChild, 51)) + "."
		if starts := pwWorkerStarts(t, pool, spParent); len(starts) != 1 || starts[0].role != claim.RoleImplementer || starts[0].task != work {
			t.Fatalf("starts of %s = %+v, want one implementer start on the retry's task %q", spParent, starts, work)
		}
	})

	t.Run("a retry after a re-admission cleared the entry's task, then a child opens: the held task and the return's task are the retry's", func(t *testing.T) {
		pool := migratedPool(t)
		admission := pwAdmission(t, 2)
		spSeedParent(t, pool, spParent, phase.Implementing, true, nil)
		pwPullRequest(t, pool, spParent, record.PullRequestOpen)
		token := pwRoleToken(t, spParent, claim.RoleImplementer)
		seedStandingEntry(t, pool, record.PhaseRow{Issue: spParent, Role: claim.RoleImplementer, Claim: token}, 3, "", fixedNow.Add(-time.Hour))
		pwHoldFailed(t, pool, phase.Implementing)
		pwApplied(t, pool, admission, "api", "retry", intake.RetryOrEscalate{Issue: spParent, Decision: intake.RetryDecision,
			Reason: "the runner is back"})
		retry := pnWorkerStart(t, pool, spParent, claim.RoleImplementer)
		if run := entryRun(t, pool, spParent, claim.RoleImplementer); retry.Entry != 3 || !strings.Contains(retry.Task, "Reason: the runner is back.") ||
			run.Entry.Entry != 3 || run.Entry.Task != "" {
			t.Fatalf("the retry's start = %+v over the implementer's run %+v; want the retry's own task on entry 3, the run's task still empty", retry, run.Entry)
		}
		putWorkerClaim(t, pool, spParent, spParent, claim.RoleImplementer, 1, supervise.StateWorking, "")
		pwDeliver(t, pool, spParent, token, retry)
		seedMirrorChild(t, pool, spChild, "todo", spParent)

		spPass(t, pool, admission)

		wait := pwHeld(t, pool, spParent, phase.Implementing, "the admission pass stopped the implementer's implementing phase", spChild+" (todo)")
		if wait.Task != retry.Task {
			t.Fatalf("the held task = %q, want the retry's task the implementer was given, %q, not the phase's resume task", wait.Task, retry.Task)
		}

		pnChildMerged(t, pool, spChild, spParent, 51)
		spPass(t, pool, admission)

		work := retry.Task + " " + pnMergedChildren(spParent, pnMerged(spChild, 51)) + "."
		if starts := pwWorkerStarts(t, pool, spParent); len(starts) != 1 || starts[0].role != claim.RoleImplementer || starts[0].task != work {
			t.Fatalf("starts of %s = %+v, want one implementer start on the retry's task %q", spParent, starts, work)
		}
	})

	t.Run("a resume task delivered to the implementer at no entry, then a child opens: the held task and the return's task are the entry's work", func(t *testing.T) {
		pool := migratedPool(t)
		admission := pwAdmission(t, 2)
		token := pwMidPhase(t, pool, spParent, phase.Implementing, supervise.StateReady, "")
		pwApplied(t, pool, admission, "supervisor", "ready", intake.ClaimReady{Issue: spParent, Role: claim.RoleImplementer, Launch: 1})
		resume := pnWorkerStart(t, pool, spParent, claim.RoleImplementer)
		if !resume.ResumeTask || !resume.ResendEntry || resume.Entry != 3 || !strings.Contains(resume.Task, "Resume the existing phase work.") {
			t.Fatalf("the catch-up's start = %+v, want the phase's resume task fenced to entry 3", resume)
		}
		pwDeliver(t, pool, spParent, token, resume)
		if _, err := pool.Exec(context.Background(), `update claims set state = $2 where token = $1`,
			string(token), string(supervise.StateWorking)); err != nil {
			t.Fatalf("record the implementer's claim in the turn the resume task started: %v", err)
		}
		seedMirrorChild(t, pool, spChild, "todo", spParent)

		spPass(t, pool, admission)

		wait := pwHeld(t, pool, spParent, phase.Implementing, "the admission pass stopped the implementer's implementing phase", spChild+" (todo)")
		if wait.Task != pwTask(spParent, phase.Implementing) {
			t.Fatalf("the held task = %q, want the work of the entry the implementer stands on, %q, not the resume task %q",
				wait.Task, pwTask(spParent, phase.Implementing), resume.Task)
		}
		want := []record.SuperviseRequest{{Op: "retire_task", Tree: spParent, Role: claim.RoleImplementer, Generation: 1,
			Phase: phase.Implementing, Entry: 3}}
		if retired := spRetired(t, pool, spParent); !reflect.DeepEqual(retired, want) {
			t.Fatalf("task retirements = %+v, want %+v: the move takes the resume task back, bounded by the entry", retired, want)
		}

		pnChildMerged(t, pool, spChild, spParent, 51)
		spPass(t, pool, admission)

		work := pwTask(spParent, phase.Implementing) + " " + pnMergedChildren(spParent, pnMerged(spChild, 51)) + "."
		if starts := pwWorkerStarts(t, pool, spParent); len(starts) != 1 || starts[0].role != claim.RoleImplementer || starts[0].task != work {
			t.Fatalf("starts of %s = %+v, want one implementer start on the entry's work %q", spParent, starts, work)
		}
	})

	for _, tc := range []struct {
		name            string
		seed            func(t *testing.T, pool *pgxpool.Pool, given string)
		entry, givenFor string
	}{
		{name: "a task given for an entry before the one the role stands on, then a child opens: the held task and the return's task are the entry's work",
			entry: "entry 3, which the implementer stands on", givenFor: "entry 2",
			seed: func(t *testing.T, pool *pgxpool.Pool, given string) {
				spSeedParent(t, pool, spParent, phase.Implementing, true, nil)
				pwPullRequest(t, pool, spParent, record.PullRequestOpen)
				token := putWorkerClaim(t, pool, spParent, spParent, claim.RoleImplementer, 1, supervise.StateIdle, "")
				markGivenEntry(t, pool, token, 3)
				spSeedPhase(t, pool, record.PhaseRow{Issue: spParent, Role: claim.RoleImplementer, Claim: token})
				seedEntryRun(t, pool, spParent, claim.RoleImplementer, record.RunEntry{Entry: 2, Task: pwTask(spParent, phase.Implementing), Given: given},
					fixedNow.Add(-2*time.Hour))
				seedEntryRun(t, pool, spParent, claim.RoleImplementer, record.RunEntry{Entry: 3, Task: pwTask(spParent, phase.Implementing)},
					fixedNow.Add(-time.Hour))
			}},
		{name: "a task given for the entry the role stands on in an earlier generation, then a child opens: the held task and the return's task are the entry's work",
			entry: "entry 3 in generation 2", givenFor: "entry 3 in generation 1",
			seed: func(t *testing.T, pool *pgxpool.Pool, given string) {
				spSeedParent(t, pool, spParent, phase.Implementing, true, nil)
				pwPullRequest(t, pool, spParent, record.PullRequestOpen)
				seedEntryRun(t, pool, spParent, claim.RoleImplementer, record.RunEntry{Entry: 3, Task: pwTask(spParent, phase.Implementing), Given: given},
					fixedNow.Add(-time.Hour))
				rerun := issue(t, pool, spParent)
				rerun.Generation = 2
				putIssue(t, pool, rerun)
				token := putWorkerClaim(t, pool, spParent, spParent, claim.RoleImplementer, 2, supervise.StateIdle, "")
				markGivenEntry(t, pool, token, 3)
				spSeedPhase(t, pool, record.PhaseRow{Issue: spParent, Role: claim.RoleImplementer, Claim: token})
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := pwAdmission(t, 2)
			given := "Continue " + spParent + ". Issue: " + spParent + ". Phase: implementing. Reason: the runner is back."
			tc.seed(t, pool, given)
			seedMirrorChild(t, pool, spChild, "todo", spParent)

			spPass(t, pool, admission)

			wait := pwHeld(t, pool, spParent, phase.Implementing, "the admission pass stopped the implementer's implementing phase", spChild+" (todo)")
			if wait.Task != pwTask(spParent, phase.Implementing) {
				t.Fatalf("the held task = %q, want the work of %s, %q, not the task %q given for %s",
					wait.Task, tc.entry, pwTask(spParent, phase.Implementing), given, tc.givenFor)
			}

			pnChildMerged(t, pool, spChild, spParent, 51)
			spPass(t, pool, admission)

			work := pwTask(spParent, phase.Implementing) + " " + pnMergedChildren(spParent, pnMerged(spChild, 51)) + "."
			if starts := pwWorkerStarts(t, pool, spParent); len(starts) != 1 || starts[0].role != claim.RoleImplementer || starts[0].task != work {
				t.Fatalf("starts of %s = %+v, want one implementer start on the entry's work %q", spParent, starts, work)
			}
		})
	}

	t.Run("a tester stopped on a task ending with the base-merge sentence is held without it, and the return adds it once", func(t *testing.T) {
		pool := migratedPool(t)
		admission := pwAdmission(t, 2)
		pwMidPhaseOn(t, pool, spParent, phase.Testing, supervise.StateIdle, "",
			record.RunEntry{Entry: 3, Task: pwTask(spParent, phase.Testing) + " " + pnBaseMerge, Given: pwTask(spParent, phase.Testing)})
		seedMirrorChild(t, pool, spChild, "todo", spParent)

		spPass(t, pool, admission)

		wait := pwHeld(t, pool, spParent, phase.Testing, "the admission pass stopped the tester's testing phase", spChild+" (todo)")
		if wait.Task != pwTask(spParent, phase.Testing) {
			t.Fatalf("the held task = %q, want the tester's task with no base-merge sentence, %q", wait.Task, pwTask(spParent, phase.Testing))
		}

		pwApplied(t, pool, admission, "github", "merged", intake.PullRequestMerged{Repo: "acme/widgets", Number: 42, MergeSHA: "merge-42"})
		pnChildMerged(t, pool, spChild, spParent, 51)
		spPass(t, pool, admission)

		work := pwTask(spParent, phase.Testing) + " " + pnMergedChildren(spParent, pnMerged(spChild, 51)) + ". " + pnBaseMerge
		if starts := pwWorkerStarts(t, pool, spParent); len(starts) != 1 || starts[0].role != claim.RoleTester || starts[0].task != work {
			t.Fatalf("starts of %s = %+v, want one tester start on the held task, the merged child and the base-merge sentence once: %q", spParent, starts, work)
		}
	})

	for _, held := range []struct {
		name string
		from phase.Phase
	}{
		{name: "a parent held after its implementer's claim failed stays held at the pass, and the retry moves it", from: phase.Implementing},
		{name: "a parent held from testing after its tester's claim failed stays held at the pass, and the retry moves it", from: phase.Testing},
	} {
		t.Run(held.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := pwAdmission(t, 2)
			spSeedParent(t, pool, spParent, held.from, true, nil)
			pwPullRequest(t, pool, spParent, record.PullRequestOpen)
			role := recordtest.LineRole(held.from)
			pwHoldFailed(t, pool, held.from)
			if got := issue(t, pool, spParent); got.Phase != phase.Held || got.Hold == nil || got.Hold.From != held.from {
				t.Fatalf("the parent after its %s's claim failed = phase %s, hold %+v; want held from %s", role, got.Phase, got.Hold, held.from)
			}
			seedMirrorChild(t, pool, spChild, "todo", spParent)

			spPass(t, pool, admission)

			if got := issue(t, pool, spParent); got.Phase != phase.Held || got.ChildrenWait != nil {
				t.Fatalf("the held parent after the pass = phase %s, held start %+v; want it held still", got.Phase, got.ChildrenWait)
			}
			if told := spNotices(t, pool, spParent); len(told) != 0 {
				t.Fatalf("awaiting-children notices = %+v, want none at the pass", told)
			}

			pwApplied(t, pool, admission, "api", "retry", intake.RetryOrEscalate{Issue: spParent, Decision: intake.RetryDecision,
				Reason: "the runner is back"})

			wait := pwHeld(t, pool, spParent, held.from, "the runner is back", spChild+" (todo)")
			if !strings.Contains(wait.Task, "Reason: the runner is back.") {
				t.Fatalf("the held task = %q, want the retry's task", wait.Task)
			}
			pwNotice(t, pool, held.from, held.from, "the runner is back", spChild+" (todo)")
			pwStatuses(t, pool, spParent, pwInProgressOver(workflow.PhaseStatus(held.from)))
		})
	}

	t.Run("a todo on a root held from testing moves it, written in_progress over the todo", func(t *testing.T) {
		pool := migratedPool(t)
		admission := pwAdmission(t, 2)
		spSeedParent(t, pool, spParent, phase.Held, true, func(issue *record.Issue) {
			issue.Hold, issue.Status, issue.DispatchStatus, issue.LastDispatchSeq = &record.Hold{From: phase.Testing}, "testing", "testing", 4
		})
		pwPullRequest(t, pool, spParent, record.PullRequestOpen)
		seedMirrorChild(t, pool, spChild, "todo", spParent)
		spPass(t, pool, admission)
		if got := issue(t, pool, spParent); got.Phase != phase.Held {
			t.Fatalf("the held root after the pass = %s, want held still", got.Phase)
		}

		pwApplied(t, pool, admission, "dispatch", "todo", intake.DispatchIssue{Key: spParent, ResolvedRepo: "acme/widgets", Seq: 5,
			Type: "issue.updated", Status: "todo", Title: spParent, Rank: spParent, HandedOver: true})

		got := issue(t, pool, spParent)
		if got.Phase != phase.AwaitingChildren || got.ChildrenWait == nil || got.ChildrenWait.Start != phase.Testing ||
			!strings.HasSuffix(got.ChildrenWait.Reason, ", while these Dispatch children of "+spParent+" were open: "+spChild+" (todo)") {
			t.Fatalf("the released root = phase %s, held start %+v; want awaiting_children holding testing", got.Phase, got.ChildrenWait)
		}
		if told := spNotices(t, pool, spParent); len(told) != 1 {
			t.Fatalf("awaiting-children notices = %+v, want one", told)
		}
		pwStatuses(t, pool, spParent, append(pwInProgressOver("testing"), pwInProgressOver("todo")...))
	})

	t.Run("a late completion of the stopped phase is refused during the wait, and the return raises the entry the route's fence refuses it behind", func(t *testing.T) {
		pool, admission, token := pwStopTester(t)
		stopped := entryRun(t, pool, spParent, claim.RoleTester)

		pwRefused(t, pwApply(t, pool, admission, "api", "late-during", pwLate(spParent, claim.RoleTester, token, "test-late")),
			"HANDOFF_NOT_CURRENT_PHASE", "the tester's completion during the wait")
		if row := phaseRow(t, pool, spParent, claim.RoleTester); row.HandoffRecord == "test-late" || !row.CompletedAt.IsZero() {
			t.Fatalf("the tester's row = %+v, want the late completion unrecorded", row)
		}

		pnChildMerged(t, pool, spChild, spParent, 51)
		spPass(t, pool, admission)
		if back := issue(t, pool, spParent); back.Phase != phase.Testing {
			t.Fatalf("the parent after its child is done = %s, want testing", back.Phase)
		}
		if run := entryRun(t, pool, spParent, claim.RoleTester); run.Entry.Entry != stopped.Entry.Entry+1 || !run.Entry.MovedBack ||
			run.Entry.From != phase.AwaitingChildren {
			t.Fatalf("the tester's run after the return = %+v, want the entry above the stopped one (%d) raised as a move back out of awaiting_children, which the route's entry fence refuses a completion behind",
				run.Entry, stopped.Entry.Entry)
		}
	})

	t.Run("a relaunch during the wait is given no task of the stopped phase", func(t *testing.T) {
		pool := migratedPool(t)
		admission := pwAdmission(t, 2)
		pwMidPhase(t, pool, spParent, phase.Implementing, supervise.StateIdle, "")
		seedMirrorChild(t, pool, spChild, "todo", spParent)

		spPass(t, pool, admission)

		want := []record.SuperviseRequest{{Op: "retire_task", Tree: spParent, Role: claim.RoleImplementer, Generation: 1,
			Phase: phase.Implementing, Entry: 3}}
		if retired := spRetired(t, pool, spParent); !reflect.DeepEqual(retired, want) {
			t.Fatalf("task retirements = %+v, want %+v", retired, want)
		}
		applySweep(t, pool, admission, "sweep")
		if starts := pwWorkerStarts(t, pool, spParent); len(starts) != 0 {
			t.Fatalf("worker starts of %s after the entry sweep = %+v, want none during the wait", spParent, starts)
		}
	})

	for _, closed := range []struct {
		name string
		seed func(*testing.T, *pgxpool.Pool)
	}{
		{name: "a parent whose child is done starts the phase", seed: func(t *testing.T, pool *pgxpool.Pool) {
			seedMirrorChild(t, pool, spChild, "done", spParent)
		}},
		{name: "a parent whose child is in icebox starts the phase", seed: func(t *testing.T, pool *pgxpool.Pool) {
			seedMirrorChild(t, pool, spChild, "icebox", spParent)
		}},
		{name: "a parent whose child is on the backlog with a record that left the workflow starts the phase", seed: func(t *testing.T, pool *pgxpool.Pool) {
			putIssue(t, pool, record.Issue{Key: spChild, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: testProject, Title: spChild, Tree: spParent, Parent: &parent, Phase: phase.Done, Generation: 1,
				Status: "backlog", DispatchStatus: "backlog", Rank: spChild, HandedOver: true, LastDispatchSeq: 1})
			seedMirrorChild(t, pool, spChild, "backlog", spParent)
		}},
	} {
		t.Run(closed.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := pwAdmission(t, 2)
			spSeedParent(t, pool, spParent, phase.Testing, true, nil)
			pwPullRequest(t, pool, spParent, record.PullRequestOpen)
			closed.seed(t, pool)

			pwApplied(t, pool, admission, "api", "failed", intake.HandoffComplete{Generation: 1, Issue: spParent, Role: claim.RoleTester,
				Claim: pwRoleToken(t, spParent, claim.RoleTester), Summary: "a check failed", Verdict: "fail", Commit: "head-42", HandoffRecord: "test-1", HandoffVersion: 1})

			if got := issue(t, pool, spParent); got.Phase != phase.Implementing || got.ChildrenWait != nil {
				t.Fatalf("the parent = phase %s, held start %+v; want implementing, nothing held", got.Phase, got.ChildrenWait)
			}
			if starts := pwWorkerStarts(t, pool, spParent); len(starts) != 1 || starts[0].role != claim.RoleImplementer {
				t.Fatalf("worker starts = %+v, want the implementer's", starts)
			}
			if kinds := pwNoticeKinds(t, pool, spParent); !maps.Equal(kinds, map[record.NoticeKind]int{"phase-finished": 1}) {
				t.Fatalf("notices by kind = %v, want the phase-finished notice alone", kinds)
			}
			if prompts, posts := pwPayloads[record.HookPrompt](t, pool, spParent), pwPayloads[record.MessagePost](t, pool, spParent); len(prompts) != 1 || len(posts) != 1 {
				t.Fatalf("hook prompts = %+v, messages = %+v; want the hook's one prompt and its firing message", prompts, posts)
			}
		})
	}

	t.Run("a parent whose pull request merged after its child opened starts the phase, its worker sent nothing", func(t *testing.T) {
		pool := migratedPool(t)
		admission := pwAdmission(t, 2)
		token := pwMidPhase(t, pool, spParent, phase.Testing, supervise.StateIdle, "")
		seedMirrorChild(t, pool, spChild, "todo", spParent)

		pwApplied(t, pool, admission, "github", "merged", intake.PullRequestMerged{Repo: "acme/widgets", Number: 42, MergeSHA: "merge-42"})

		if got := issue(t, pool, spParent); got.Phase != phase.Testing || got.ChildrenWait != nil {
			t.Fatalf("the parent after the merge = phase %s, held start %+v; want testing", got.Phase, got.ChildrenWait)
		}
		if ended := pwPayloads[record.PhaseEnded](t, pool, spParent); len(ended) != 0 {
			t.Fatalf("phase-ended messages = %+v, want none: the tester of a merged parent is sent nothing", ended)
		}

		pwApplied(t, pool, admission, "api", "passed", intake.HandoffComplete{Generation: 1, Issue: spParent, Role: claim.RoleTester,
			Claim: token, Summary: "every check passed", Verdict: "pass", Commit: "head-42", HandoffRecord: "test-1", HandoffVersion: 1})

		if got := issue(t, pool, spParent); got.Phase != phase.Reviewing || got.ChildrenWait != nil {
			t.Fatalf("the parent = phase %s, held start %+v; want reviewing, nothing held", got.Phase, got.ChildrenWait)
		}
		if starts := pwWorkerStarts(t, pool, spParent); len(starts) != 1 || starts[0].role != claim.RoleReviewer {
			t.Fatalf("worker starts = %+v, want the reviewer's", starts)
		}
		if told, ended := spNotices(t, pool, spParent), pwPayloads[record.PhaseEnded](t, pool, spParent); len(told) != 0 || len(ended) != 0 {
			t.Fatalf("awaiting-children notices = %+v, phase-ended messages = %+v; want none", told, ended)
		}
	})

	t.Run("a parent in accepting whose pull request merged does not move at the pass", func(t *testing.T) {
		pool := migratedPool(t)
		admission := pwAdmission(t, 2)
		spSeedParent(t, pool, spParent, phase.Accepting, false, nil)
		pwPullRequest(t, pool, spParent, record.PullRequestMerged)
		seedMirrorChild(t, pool, spChild, "todo", spParent)

		spPass(t, pool, admission)

		if got := issue(t, pool, spParent); got.Phase != phase.Accepting || got.ChildrenWait != nil {
			t.Fatalf("the parent = phase %s, held start %+v; want accepting, nothing held", got.Phase, got.ChildrenWait)
		}
		if told := spNotices(t, pool, spParent); len(told) != 0 {
			t.Fatalf("awaiting-children notices = %+v, want none", told)
		}
		pwStatuses(t, pool, spParent, nil)
	})

	t.Run("a root handed over carrying its slot in implementing starts the phase it carries", func(t *testing.T) {
		pool := migratedPool(t)
		admission := pwAdmission(t, 2)
		carriedRoot(t, pool, spParent, phase.Implementing, "A")
		takeSlot(t, pool, spParent)
		seedMirrorChild(t, pool, spChild, "todo", spParent)

		spPass(t, pool, admission)

		got := issue(t, pool, spParent)
		if got.Phase != phase.Implementing || got.ChildrenWait != nil || got.HandedOverFrom != "" || !treeOpen(t, pool, spParent) {
			t.Fatalf("the carried root = phase %s, held start %+v, handed over from %q, tree open %t; want implementing in a tree of its own, nothing held",
				got.Phase, got.ChildrenWait, got.HandedOverFrom, treeOpen(t, pool, spParent))
		}
		if starts := pwWorkerStarts(t, pool, spParent); len(starts) != 1 || starts[0].role != claim.RoleImplementer {
			t.Fatalf("worker starts = %+v, want the implementer's start of the phase it carries", starts)
		}
		if !holdsSlot(t, pool, spParent) {
			t.Fatalf("slots = %+v, want the one it carried", slots(t, pool))
		}
		if told := spNotices(t, pool, spParent); len(told) != 0 {
			t.Fatalf("awaiting-children notices = %+v, want none", told)
		}
	})

	for _, carries := range []phase.Phase{phase.Testing, phase.Planning, phase.Reviewing, phase.Implementing} {
		t.Run("a root handed over carrying its slot in "+string(carries)+" starts with no open child", func(t *testing.T) {
			pool := migratedPool(t)
			admission := pwAdmission(t, 2)
			carriedRoot(t, pool, spParent, carries, "A")
			takeSlot(t, pool, spParent)

			spPass(t, pool, admission)

			if got := issue(t, pool, spParent); got.Phase != carries || got.ChildrenWait != nil || got.HandedOverFrom != "" || !treeOpen(t, pool, spParent) {
				t.Fatalf("the promoted root = phase %s, held start %+v, handed over from %q; want %s in a tree of its own, nothing held",
					got.Phase, got.ChildrenWait, got.HandedOverFrom, carries)
			}
			if starts := pwWorkerStarts(t, pool, spParent); len(starts) != 1 || starts[0].role != recordtest.LineRole(carries) || starts[0].task == "" {
				t.Fatalf("worker starts = %+v, want the %s's start of the phase the root carries", starts, recordtest.LineRole(carries))
			}
		})
		if carries == phase.Implementing {
			continue
		}
		t.Run("a root handed over carrying its slot in "+string(carries)+" waits at promotion for its open child", func(t *testing.T) {
			pool := migratedPool(t)
			admission := pwAdmission(t, 2)
			carriedRoot(t, pool, spParent, carries, "A")
			takeSlot(t, pool, spParent)
			seedMirrorChild(t, pool, spChild, "todo", spParent)

			spPass(t, pool, admission)

			got := issue(t, pool, spParent)
			if got.Phase != phase.AwaitingChildren || got.ChildrenWait == nil || got.ChildrenWait.Start != carries {
				t.Fatalf("the promoted root = phase %s, held start %+v; want awaiting_children holding %s",
					got.Phase, got.ChildrenWait, carries)
			}
			if !reflect.DeepEqual(got.ChildrenWait.Children, []string{spChild}) || got.HandedOverFrom != "" || !treeOpen(t, pool, spParent) {
				t.Fatalf("the promoted root's wait names %v, handed over from %q; want %s alone and a tree of its own",
					got.ChildrenWait.Children, got.HandedOverFrom, spChild)
			}
			noWorkerLaunch(t, pool, spParent, recordtest.LineRole(carries))
		})
	}

	t.Run("a parent in retro with a child filed and not released that the implementer moves back starts implementing", func(t *testing.T) {
		pool := migratedPool(t)
		admission := pwAdmission(t, 2)
		spSeedParent(t, pool, spParent, phase.Retro, false, nil)
		pwPullRequest(t, pool, spParent, record.PullRequestOpen)
		seedMirrorChild(t, pool, spChild, "backlog", spParent)

		pwApplied(t, pool, admission, "api", "back", intake.BackwardMove{Issue: spParent, Requester: claim.RoleImplementer,
			To: phase.Implementing, Reason: pwBackFromRetro})

		if got := issue(t, pool, spParent); got.Phase != phase.Implementing || got.ChildrenWait != nil {
			t.Fatalf("the parent = phase %s, held start %+v; want implementing, nothing held", got.Phase, got.ChildrenWait)
		}
		if starts := pwWorkerStarts(t, pool, spParent); len(starts) != 1 || starts[0].role != claim.RoleImplementer {
			t.Fatalf("worker starts = %+v, want the implementer's", starts)
		}
		if kinds := pwNoticeKinds(t, pool, spParent); !maps.Equal(kinds, map[record.NoticeKind]int{"phase-finished": 1}) {
			t.Fatalf("notices by kind = %v, want the phase-finished notice alone", kinds)
		}
		if ended := pwPayloads[record.PhaseEnded](t, pool, spParent); len(ended) != 0 {
			t.Fatalf("phase-ended messages = %+v, want none: the implementer ended its own retro", ended)
		}
	})

	t.Run("after a move back out of retro the parent's next start, into testing, is held while its child is open", func(t *testing.T) {
		pool := migratedPool(t)
		admission := pwAdmission(t, 2)
		spSeedParent(t, pool, spParent, phase.Retro, false, nil)
		pwPullRequest(t, pool, spParent, record.PullRequestOpen)
		seedMirrorChild(t, pool, spChild, "backlog", spParent)
		pwApplied(t, pool, admission, "api", "back", intake.BackwardMove{Issue: spParent, Requester: claim.RoleImplementer,
			To: phase.Implementing, Reason: pwBackFromRetro})
		if run := entryRun(t, pool, spParent, claim.RoleImplementer); run.Entry.From != phase.Retro || !run.Entry.MovedBack {
			t.Fatalf("the implementer's run = %+v, want its entry raised by the move back out of retro", run.Entry)
		}
		runStart(t, pool, spParent)
		spPass(t, pool, admission)
		if got := issue(t, pool, spParent); got.Phase != phase.Implementing || got.ChildrenWait != nil {
			t.Fatalf("the parent after a later pass = phase %s, held start %+v; want implementing, nothing held", got.Phase, got.ChildrenWait)
		}

		pwApplied(t, pool, admission, "api", "implemented", intake.HandoffComplete{Generation: 1, Issue: spParent,
			Role: claim.RoleImplementer, Claim: pwRoleToken(t, spParent, claim.RoleImplementer), Summary: "merged main forward", Commit: "head-42",
			HandoffRecord: "implement-2", HandoffVersion: 1})

		const cause = "the implementer completed implementing"
		pwHeld(t, pool, spParent, phase.Testing, cause, spChild+" (backlog)")
		pwNotice(t, pool, phase.Implementing, phase.Testing, cause, spChild+" (backlog)")
	})

	t.Run("a parent held on an entry raised out of retro is retried into its phase whatever its child", func(t *testing.T) {
		pool := migratedPool(t)
		admission := pwAdmission(t, 2)
		spSeedParent(t, pool, spParent, phase.Retro, false, nil)
		pwPullRequest(t, pool, spParent, record.PullRequestOpen)
		seedMirrorChild(t, pool, spChild, "backlog", spParent)
		pwApplied(t, pool, admission, "api", "back", intake.BackwardMove{Issue: spParent, Requester: claim.RoleImplementer,
			To: phase.Implementing, Reason: pwBackFromRetro})
		runStart(t, pool, spParent)
		pwHoldFailed(t, pool, phase.Implementing)
		if got := issue(t, pool, spParent); got.Phase != phase.Held || got.Hold == nil || got.Hold.From != phase.Implementing {
			t.Fatalf("the parent after its implementer's claim failed = phase %s, hold %+v; want held from implementing", got.Phase, got.Hold)
		}

		pwApplied(t, pool, admission, "api", "retry", intake.RetryOrEscalate{Issue: spParent, Decision: intake.RetryDecision,
			Reason: "the runner is back"})

		if got := issue(t, pool, spParent); got.Phase != phase.Implementing || got.Hold != nil || got.ChildrenWait != nil {
			t.Fatalf("the retried parent = phase %s, hold %+v, held start %+v; want implementing, nothing held", got.Phase, got.Hold, got.ChildrenWait)
		}
		starts := pwWorkerStarts(t, pool, spParent)
		if len(starts) != 1 || starts[0].role != claim.RoleImplementer || !strings.Contains(starts[0].task, "Reason: the runner is back.") {
			t.Fatalf("worker starts = %+v, want the implementer's retry", starts)
		}
		if run := entryRun(t, pool, spParent, claim.RoleImplementer); run.Entry.From != phase.Retro {
			t.Fatalf("the implementer's run = %+v, want it still on the entry raised out of retro", run.Entry)
		}
		if told := spNotices(t, pool, spParent); len(told) != 0 {
			t.Fatalf("awaiting-children notices = %+v, want none", told)
		}
	})
}
