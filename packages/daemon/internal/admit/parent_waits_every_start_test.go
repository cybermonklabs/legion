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
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// pwBackFromRetro is the reason of the implementer's move back out of retro, the one move from a
// phase past the daemon's acceptance that starts implementing.
const pwBackFromRetro = "the retro found a defect to fix"

// pwReviewSummary is what the reviewer reported with its completion of the round a review decides.
const pwReviewSummary = "every thread of the round read"

// pwAdmission is the admission pass of these cases, quiet as quiet builds one, over a workflow
// engine of the test project whose deployment carries a hook on every move back (`every: 1`, no
// `moves`, prompting the
// implementer), configured as the workflow package's own tests configure a deployment hook
// (TestAHeldMoveCountsAsTodayAndFiresNoHook). The facts apply through this engine and the pass
// moves parents through it, as in the daemon, where both are one engine.
func pwAdmission(t *testing.T, cap int) *Admission {
	t.Helper()
	admission := quiet(t, cap)
	admission.engine = workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), Clock: func() time.Time { return fixedNow },
		Hooks: []workflow.Hook{{Name: "back", On: workflow.HookEventWorkBack, Every: 1, Roles: []claim.Role{claim.RoleImplementer},
			Prompt: "Read the failing check first."}}}, nil, workflowtest.Core)
	return admission
}

// pwApply applies fact as the daemon applies one: through the mirror of Dispatch's issues, the
// workflow engine and the admission pass, in one transaction (intake.ApplyFact), and answers what
// the handlers answered, a refusal included.
func pwApply(t *testing.T, pool *pgxpool.Pool, admission *Admission, source, id string, fact intake.Fact) intake.Result {
	t.Helper()
	result, err := applyRankedFact(t, context.Background(), pool, source, id, fact,
		blockers.NewMirror(record.NewStore(), testProject), admission.engine, admission)
	if err != nil {
		t.Fatalf("apply %s: %v", id, err)
	}
	return result
}

// pwApplied is pwApply for a fact the workflow takes: a refused fact changed nothing, and would
// prove nothing about a move.
func pwApplied(t *testing.T, pool *pgxpool.Pool, admission *Admission, source, id string, fact intake.Fact) {
	t.Helper()
	if result := pwApply(t, pool, admission, source, id, fact); result.Refusal != nil {
		t.Fatalf("%s was refused %s: %s", id, result.Refusal.Code, result.Refusal.Message)
	}
}

// pwRouted is fact as the route that takes it builds it: an architect's request_backward_move names
// what api's phaseBackward reads of its issue for the architect of the issue's tree
// (rootArchitectsRead): that architect's claim, the issue's generation and the run of the step the
// issue stands in, which the workflow holds to the run that stands under the fact's lock
// (BACKWARD_STALE_ENTRY). A table builds its facts before its case seeds the issue, so the read is
// made here, as the case applies the fact. Any other fact is applied as it was built.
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

// pwPullRequest records key's pull request #42, at head head-42 on base main, in state, with
// GitHub's last answer for that head mergeable and clean, so an approval of it ends its round.
func pwPullRequest(t *testing.T, pool *pgxpool.Pool, key string, state record.PullRequestState) {
	t.Helper()
	pwPullRequestNumbered(t, pool, key, 42, state)
}

// pwPullRequestNumbered records the same reviewable head as pwPullRequest at a distinct pull
// request number, so several issues can have pull requests in the same repository.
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

// pwTask is the task the worker of key's phase at was given for the entry it stands on.
func pwTask(key string, at phase.Phase) string {
	return "Continue " + key + ". Issue: " + key + ". Phase: " + string(at) + ". Reason: a review asked for changes."
}

// pwMidPhase records the open entry of a running worker and returns its claim token.
func pwMidPhase(t *testing.T, pool *pgxpool.Pool, key string, at phase.Phase, state supervise.ClaimState, by supervise.SuspendSource) claim.Token {
	t.Helper()
	entry := record.RunEntry{Entry: 3, Task: pwTask(key, at)}
	spSeedParent(t, pool, key, at, true, nil)
	pwPullRequest(t, pool, key, record.PullRequestOpen)
	role := recordtest.LineRole(at)
	token := putWorkerClaim(t, pool, key, key, role, 1, state, by)
	markGivenEntry(t, pool, token, entry.Entry)
	spSeedPhase(t, pool, record.PhaseRow{Issue: key, Role: role, Claim: token})
	seedEntryRun(t, pool, key, role, entry, fixedNow.Add(-time.Hour))
	return token
}

// pwDeliver records start, a phase worker's start row of key, as delivered to token's claim, as
// the outbox leaves a claim it ran that row on (supervise's queue). A level resume's row fences
// its existing entry, but its delivery carries entry zero. The row is then finished.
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

// pwLate reports completion of an earlier entry of a worker's step.
func pwLate(key string, role claim.Role, token claim.Token, rec string) intake.HandoffComplete {
	late := intake.HandoffComplete{Generation: 1, Issue: key, Role: role, Claim: token, Summary: "the earlier entry's work",
		Commit: "head-42", HandoffRecord: rec, HandoffVersion: 1}
	if role == claim.RoleTester {
		late.Verdict = "pass"
	}
	return late
}

// pwReviewed records the reviewer's completion of its round on head-42, whose decision the review
// fact brings: the summary the replaced phase-finished notice would have carried. The reviewer
// stands on entry 1, raised on its run two hours before.
func pwReviewed(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	seedStandingEntry(t, pool, record.PhaseRow{Issue: spParent, Role: claim.RoleReviewer, Claim: pwRoleToken(t, spParent, claim.RoleReviewer), Summary: pwReviewSummary,
		HandoffCommit: "head-42", HandoffRecord: "review-1", HandoffVersion: 1, CompletedAt: fixedNow.Add(-time.Hour)}, 1, "", fixedNow.Add(-2*time.Hour))
}

// pwReview is a review of head-42 submitted by a maintainer with write access to the repository,
// delivered by its webhook: a review that decides the round (workflow's DecidesRound).
func pwReview(state, body string) intake.PullRequestReview {
	return intake.PullRequestReview{Repo: "acme/widgets", Number: 42, ID: 7, SubmittedAt: fixedNow.Add(-time.Minute), State: state,
		CommitID: "head-42", HeadSHA: "head-42", Author: "a-maintainer", AuthorCanWrite: true, Body: body}
}

// pwNoticeKinds is how many architect notices are queued for key, by kind.
func pwNoticeKinds(t *testing.T, pool *pgxpool.Pool, key string) map[record.NoticeKind]int {
	t.Helper()
	kinds := map[record.NoticeKind]int{}
	for _, notice := range pwPayloads[record.Notice](t, pool, key) {
		kinds[notice.Kind]++
	}
	return kinds
}

// pwPayloads is every outbox payload of type P queued for key, in outbox order.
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

// pwWorkerStarts is every start row key holds for a phase worker, oldest first: its architect's
// own starts left out.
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

// pwCountedTask is key's generation and the task whose counts of returns it keeps there, read in
// tx through records: the one task of its plan (the task default its seed placed it in,
// recordtest.SeedAt), or "" for a generation with no plan rows, whose counts are its implementer's
// phases row's.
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

// pwCounts is the counts of returns of key's one task (pwCountedTask) where the workflow keeps
// them (record.Store.ReturnCounts): on the task of an issue with plan rows, which is every issue
// these cases seed in a phase. It reads them in one transaction.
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

// pwSeedCounts writes counts as the counts of returns of key's one task, where pwCounts reads them
// and the workflow counts on from them (record.Store.PutReturnCounts), in one transaction: the
// returns behind the issue before a case's own moves.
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
	// pwDroppedForward names the dropped merge forward to the role it was asked of, %[1]s being
	// the issue, %[2]s the base and %[3]s the head, and gives it the begun and not-begun rule.
	pwDroppedForward = "The daemon dropped the merge forward of %[2]s onto head %[3]s that it asked of you for %[1]s: if you have begun that merge, finish it, push it and do nothing more; if you have not begun it, begin none."
	// pwNoAskAgain tells the role a dropped merge forward was asked of when a merge of the base
	// (%s) forward is its to make again.
	pwNoAskAgain = "The daemon does not ask for that merge forward again: in a later task of the issue, merge %s forward only once GitHub reads its pull request CONFLICTING."
	// pwMovedIntoTheWait opens the role message of the role a dropped merge forward was asked of,
	// %s being the issue.
	pwMovedIntoTheWait = "%s: the issue moved into awaiting_children, where it waits on its open Dispatch children."
	// pwNextTask is when the issue's next task comes, in every form.
	pwNextTask = "The daemon gives the issue its next task once its children are finished."
)

// pwDropped is what the role dropped was asked of (dropped.Role) is told of it, dropped being a
// merge forward of issue's pull request that the move into awaiting_children dropped before it
// landed: the merge forward named, the begun and not-begun rule, and when a merge forward is that
// role's to make again.
func pwDropped(issue string, dropped record.DroppedMergeForward) []string {
	return []string{fmt.Sprintf(pwDroppedForward, issue, dropped.Base, dropped.Head), fmt.Sprintf(pwNoAskAgain, dropped.Base)}
}

// pwDroppedBody is the body of the role message the role dropped was asked of is sent when a move
// into awaiting_children that stops no phase of that role's drops it: that the issue waits on its
// children, what pwDropped says, and when the issue's next task comes.
func pwDroppedBody(issue string, dropped record.DroppedMergeForward) string {
	return strings.Join(append(append([]string{fmt.Sprintf(pwMovedIntoTheWait, issue)}, pwDropped(issue, dropped)...), pwNextTask), " ")
}

// pwRoleToken is the claim token of key's role, whose role topic a message to that role goes to
// (workflow's addressRoles).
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

// pwToldImplementer fails, and lets the case go on to its next reading, unless the role messages
// queued for the parent's implementer are the one that names dropped (pwDroppedBody), a merge
// forward the move into awaiting_children dropped before it landed, or none where dropped is nil.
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

// pwAsked is the merge forward the parent's pull request record holds, asked in at, of head-42
// where it has not landed, and of head-41 with head-42 the head it landed at where landed.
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

// pwSeedForward records asked as the merge forward of the parent's pull request, which
// pwPullRequest recorded, leaving the record as it is where asked is nil.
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

// pwConflicting records the parent's pull request, which pwPullRequest recorded, as the daemon's
// two reads of GitHub a minute apart leave a head they judge conflicting with its base when its
// base's rules require nothing (workflow's mergeability): CONFLICTING and dirty at head-42, and
// that head held as the confirmed conflict (record.PullRequest.ConflictingHead), which is what a
// conflict round is read against (classify.ConflictRound).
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

// pwInProgressOver is the dispatch_status rows a move into awaiting_children writes for a parent
// whose record shows status: in_progress over another status, and none over in_progress.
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

// pwNotice fails unless one awaiting-children notice is queued for key, to its architect, out of
// from, naming the parent, the start it holds and what that start was for, and each open child with
// its Dispatch status, and answers it.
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
		"The default task waits for these open children: " + strings.Join(open, ", ") + ".",
	} {
		if !strings.Contains(notice.Reason, want) {
			t.Fatalf("the notice's reason %q does not say %q", notice.Reason, want)
		}
	}
	return notice
}

// pwHeld fails unless key waits in awaiting_children holding the start of start since the engine's
// clock, its reason cause followed by each open child with its Dispatch status, showing
// in_progress, holding no admission slot and no start of a worker, and answers the held start.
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

// pwMove is one of the ten moves R9 holds for an open child: the phase it leaves, what seeds it
// beyond the parent, its pull request and its open child, the fact that makes it, and what the
// held start, the replaced notice and the counts read after it.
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

// pwMoves is the nine moves of the ten k12 names that a start follows, the planner's completion
// first: it is the case the negative control fails at. The tenth, a conflicting head from
// testing, starts no phase since cybermonklabs/legion#4464, and the tester's round goes on with no
// merge forward asked, so it holds nothing; the test that follows the table reads what a merge
// forward an older daemon asked in testing comes to instead.
func pwMoves(t *testing.T) []pwMove {
	t.Helper()
	complete := func(role claim.Role, summary, verdict, rec string) intake.HandoffComplete {
		return intake.HandoffComplete{Generation: 1, Issue: spParent, Role: role, Claim: pwRoleToken(t, spParent, role), Summary: summary,
			Verdict: verdict, Commit: "head-42", HandoffRecord: rec, HandoffVersion: 1}
	}
	// The architect's own move names what its route reads of the issue, the claim that asked for it
	// among them (intake's BackwardMove.By), which the case reads once it has seeded the issue
	// (pwRouted): a worker's move is judged by its role alone.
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
		// The deployment's hook stands on every move back with `every: 1`: the fail counts its
		// pair, and the hook writes no prompt and posts no firing message while the parent waits.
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

// pwHoldsMove runs one move a start follows (the nine of pwMoves, and the tester's fail at a
// conflicting head) on a live tree whose root is the parent, holding the slot
// its phase keeps, with its pull request open and one child filed and not released, and reads what
// R9 and R10 say the move writes: the parent in awaiting_children holding the move's start with its
// reason, its slot freed and no worker started; one awaiting-children notice, carrying what the
// notice it replaces would have carried, and no phase-finished notice; the status
// written in_progress where the record showed another; the counts the trigger makes today and no
// more; no hook prompt or firing message; and no phase-ended message, since the role that made the
// move ended its own phase. A second pass sends nothing again.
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
	// The counts live on the task, where the workflow keeps them for an issue with plan rows
	// (record.Store.ReturnCounts), not on the implementer's phases row.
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
	spNoChildStop(t, pool, spParent)

	spPass(t, pool, admission)
	if kinds := pwNoticeKinds(t, pool, spParent); !maps.Equal(kinds, want) {
		t.Fatalf("notices by kind after a second pass = %v, want still %v", kinds, want)
	}
	spNoChildStop(t, pool, spParent)
}

// pwWaitForTesting holds a new testing start while the tester's earlier entry remains on record.
func pwWaitForTesting(t *testing.T) (*pgxpool.Pool, *Admission, claim.Token) {
	t.Helper()
	var token claim.Token
	pool, admission, _ := pnMovedParent(t, phase.Implementing, func(t *testing.T, pool *pgxpool.Pool) {
		token = putWorkerClaim(t, pool, spParent, spParent, claim.RoleTester, 1, supervise.StateIdle, "")
		markGivenEntry(t, pool, token, 3)
		spSeedPhase(t, pool, record.PhaseRow{Issue: spParent, Role: claim.RoleTester, Claim: token})
		seedEntryRun(t, pool, spParent, claim.RoleTester, record.RunEntry{Entry: 3, Task: pwTask(spParent, phase.Testing)},
			fixedNow.Add(-time.Hour))
	}, "api", intake.HandoffComplete{Generation: 1, Issue: spParent, Role: claim.RoleImplementer,
		Claim: pwRoleToken(t, spParent, claim.RoleImplementer), Summary: "implemented", Commit: "head-42",
		HandoffRecord: "implement-1", HandoffVersion: 1}, phase.Testing, "the implementer completed implementing")
	return pool, admission, token
}

// pwPath is a move that can hold a new start. at is the phase a pending merge forward was asked in.
type pwPath struct {
	name string
	at   phase.Phase
	seed func(*testing.T, *pgxpool.Pool) *Admission
	move func(*testing.T, *pgxpool.Pool, *Admission)
}

// pwFailedTester records the parent in testing after its tester's claim failed, as the operator's
// restart finds it, and answers the admission pass. A failed claim holds nothing (the workflow
// core's worker_lost), so the parent stays in testing.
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

// pwHeldFromTesting seeds the parent held from testing with a failure hold, the stored state the
// architect's retry releases, and answers the admission pass. No failure writes such a hold, so the
// seed writes it.
func pwHeldFromTesting(t *testing.T, pool *pgxpool.Pool) *Admission {
	t.Helper()
	spSeedParent(t, pool, spParent, phase.Held, true, func(held *record.Issue) {
		held.Hold = &record.Hold{From: phase.Testing}
	})
	pwPullRequest(t, pool, spParent, record.PullRequestOpen)
	return pwAdmission(t, 2)
}

// pwHoldFailed seeds the parent's one task held from from with a failure hold (a hold with no
// reason, record.HoldTask's ""), its issue held from from: the stored state the architect's retry
// releases. No failure writes such a hold, since a failed claim holds nothing (the workflow core's
// worker_lost), so the seed writes it.
func pwHoldFailed(t *testing.T, pool *pgxpool.Pool, from phase.Phase) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		records := record.NewStore()
		if err := records.HoldTask(context.Background(), tx, storedTaskID(t, tx, records, spParent, 1, plan.DefaultTask), ""); err != nil {
			t.Fatalf("hold the task of %s as a failure held it: %v", spParent, err)
		}
	})
	held := issue(t, pool, spParent)
	held.Phase, held.Hold = phase.Held, &record.Hold{From: from}
	putIssue(t, pool, held)
}

// pwPaths covers transition triggers and the three separate acts that start a step again: the
// architect's retry of a stored failure hold (retryPhase), the operator's restart of a failed claim
// (the workflow core's retry, the fact `legion claims retry` applies) and a todo on a held root.
func pwPaths(t *testing.T) []pwPath {
	t.Helper()
	var paths []pwPath
	for _, move := range pwMoves(t) {
		paths = append(paths, pwPath{name: move.name, at: move.from,
			seed: func(t *testing.T, pool *pgxpool.Pool) *Admission {
				admission := pwAdmission(t, 2)
				// #42 is recorded once the parent is and before the seed at move.from starts any
				// run of it, so each run names it from its start and keeps it once it ends, as a run
				// that starts while the pull request is open does: a move back into the place of an
				// ended run reads the pull request that run names.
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
	)
}

// pwForward is one state of the merge forward the parent's pull request record holds when a path
// takes the parent into awaiting_children: asked, the record's merge forward for an ask made in a
// phase, nil for none; and dropped, the merge forward the move drops before it landed as the
// messages name it, nil where it drops none.
type pwForward struct {
	name    string
	asked   func(phase.Phase) *record.MergeForward
	dropped *record.DroppedMergeForward
}

// pwForwards is the three states: no merge forward, one asked and not landed, and one that
// landed, which the move drops with no word of it.
func pwForwards() []pwForward {
	return []pwForward{
		{name: "no merge forward", asked: func(phase.Phase) *record.MergeForward { return nil }},
		{name: "a merge forward asked and not landed", asked: func(at phase.Phase) *record.MergeForward { return pwAsked(at, false) },
			dropped: &record.DroppedMergeForward{Head: "head-42", Base: "main", Role: claim.RoleImplementer}},
		{name: "a merge forward that landed", asked: func(at phase.Phase) *record.MergeForward { return pwAsked(at, true) }},
	}
}

// pwDropsForward runs path under forward: the parent recorded as path seeds it, its pull request's
// merge forward as forward has it, asked in the phase the parent stands in or is held from (or in
// implementing for a parent in planning, which no merge forward is asked in), and one child filed
// and not released. The daemon asks no merge forward during a tester's round, nor during a
// reviewer's before its review is recorded, so an ask the record holds in testing, or one made in
// reviewing before that, is one an older daemon left, and the move drops it all the same. It reads
// that the held boundary dropped the request and told the role it was asked of if it had not landed.
func pwDropsForward(t *testing.T, path pwPath, forward pwForward) {
	pool := migratedPool(t)
	admission := path.seed(t, pool)
	asked := path.at
	// The parent's place on today's line, which no plan rows change: the step of path.at. The
	// task's implementation step is the implementer's, and a merge forward stands only where the
	// parent stands at that step or after it.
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
	spNoChildStop(t, pool, spParent)
}

// A new start of the default task waits on an open child. Each case drives the fact or promotion
// that reaches the boundary, rather than stopping a step that already started.
func TestParentWaitsHoldsEveryPhaseStart(t *testing.T) {
	t.Parallel()
	for _, move := range pwMoves(t) {
		t.Run(move.name, func(t *testing.T) { pwHoldsMove(t, move) })
	}

	// A move with an open merge-forward request counts the implementer's pass, but no
	// phase pair or hook (workflow's recordPass). A child holding the next phase does not
	// change the count. Seed a request a released daemon could have written during testing,
	// then fail the tester with a hook configured for every backward move.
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

	// Each start boundary can meet any of the three recorded merge-forward states.
	t.Run("every move into awaiting_children tells the implementer of a merge forward it drops", func(t *testing.T) {
		paths := pwPaths(t)
		if len(paths) != 12 {
			t.Fatalf("the paths into awaiting_children = %d, want 12", len(paths))
		}
		for _, path := range paths {
			for _, forward := range pwForwards() {
				t.Run(path.name+", "+forward.name, func(t *testing.T) { pwDropsForward(t, path, forward) })
			}
		}
	})

	// A queued ask from an older daemon must not deliver once a real start boundary drops it.
	t.Run("a merge forward an older daemon asked in testing is dropped at the next start", func(t *testing.T) {
		pool := migratedPool(t)
		admission := pwAdmission(t, 2)
		// A backward move reads the pull request saved on the ended run of its destination.
		spSeedParent(t, pool, spParent, phase.Admitted, false, nil)
		pwPullRequest(t, pool, spParent, record.PullRequestOpen)
		token := pwMidPhase(t, pool, spParent, phase.Testing, supervise.StateIdle, "")
		pwConflicting(t, pool)
		asked := pwAsked(phase.Testing, false)
		asked.Role = claim.RoleImplementer
		pwSeedForward(t, pool, asked)
		ask := record.MergeForwardMessage{Role: claim.RoleImplementer, Step: record.MergeForwardAsk, Head: "head-42", Base: "main",
			Phase: phase.Testing, PullRequest: 42, Why: record.ConflictRulesUnread}
		hold := ask
		hold.Role, hold.Step = claim.RoleTester, record.MergeForwardHold
		// The ask's row is still queued, and the tester's hold is delivered: its lane finished the
		// row once it had published it.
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
		inTx(t, pool, func(tx pgx.Tx) {
			_, _, left, err := workflow.MergeForwardAt(t.Context(), record.NewStore(), tx, admission.engine.Deployment(), spParent, ask)
			if err != nil || left != "" {
				t.Fatalf("the queued ask before the child waits is left %q (%v), want it deliverable", left, err)
			}
		})
		seedMirrorChild(t, pool, spChild, "todo", spParent)

		pwApplied(t, pool, admission, "api", "tested", intake.HandoffComplete{Generation: 1, Issue: spParent,
			Role: claim.RoleTester, Claim: token, Summary: "a check failed", Verdict: "fail", Commit: "head-42",
			HandoffRecord: "test-1", HandoffVersion: 1})
		pwHeld(t, pool, spParent, phase.Implementing, "the tester completed testing", spChild+" (todo)")
		queued := pwPayloads[record.MergeForwardMessage](t, pool, spParent)
		if len(queued) != 1 || !reflect.DeepEqual(queued[0], ask) {
			t.Fatalf("merge-forward messages queued = %+v, want the implementer's ask alone: the tester's hold was delivered", queued)
		}
		inTx(t, pool, func(tx pgx.Tx) {
			_, _, left, err := workflow.MergeForwardAt(context.Background(), record.NewStore(), tx, admission.engine.Deployment(), spParent, queued[0])
			if err != nil || left != "the record holds no merge forward" {
				t.Fatalf("the queued ask to the implementer is left %q (%v), want it undelivered: the record holds no merge forward", left, err)
			}
		})
		dropped := &record.DroppedMergeForward{Head: "head-42", Base: "main", Role: claim.RoleImplementer}
		pwToldImplementer(t, pool, dropped)
		spNoChildStop(t, pool, spParent)
	})

	t.Run("opening a child leaves an in-progress merge forward alone until the next start", func(t *testing.T) {
		pool := migratedPool(t)
		admission := pwAdmission(t, 2)
		token := pwMidPhase(t, pool, spParent, phase.Implementing, supervise.StateIdle, "")
		pwSeedForward(t, pool, pwAsked(phase.Implementing, false))

		pwApplied(t, pool, admission, "dispatch", "released", intake.DispatchIssue{Key: spChild, ResolvedRepo: "acme/widgets", Seq: 1,
			Type: "issue.updated", Status: "todo", Title: spChild, Parent: spParent, Rank: spChild, HandedOver: true})

		if left := pwForwardOf(t, pool); left == nil || left.Head != "head-42" || left.Base != "main" {
			t.Fatalf("the merge forward after child release = %+v, want the open request for head-42 and main", left)
		}
		if messages := pwPayloads[record.RoleMessage](t, pool, spParent); len(messages) != 0 {
			t.Fatalf("role messages on child release = %+v, want none while implementing continues", messages)
		}
		pwApplied(t, pool, admission, "api", "implemented", intake.HandoffComplete{Generation: 1, Issue: spParent,
			Role: claim.RoleImplementer, Claim: token, Summary: "implemented", Commit: "head-42", HandoffRecord: "implement-1", HandoffVersion: 1})
		pwHeld(t, pool, spParent, phase.Testing, "the implementer completed implementing", spChild+" (todo)")
		if left := pwForwardOf(t, pool); left != nil {
			t.Fatalf("the merge forward at the held start = %+v, want none", left)
		}
		pwToldImplementer(t, pool, &record.DroppedMergeForward{Head: "head-42", Base: "main", Role: claim.RoleImplementer})
		spNoChildStop(t, pool, spParent)
	})

	t.Run("a start boundary that drops a merge forward asked of the merger tells the merger", func(t *testing.T) {
		pool := migratedPool(t)
		admission := pwAdmission(t, 2)
		token := pwMidPhase(t, pool, spParent, phase.Testing, supervise.StateIdle, "")
		asked := pwAsked(phase.Merging, false)
		asked.Role, asked.Why = claim.RoleMerger, record.ConflictMergeNext
		pwSeedForward(t, pool, asked)

		seedMirrorChild(t, pool, spChild, "todo", spParent)
		pwApplied(t, pool, admission, "api", "tested", intake.HandoffComplete{Generation: 1, Issue: spParent,
			Role: claim.RoleTester, Claim: token, Summary: "every check passed", Verdict: "pass", Commit: "head-42",
			HandoffRecord: "test-1", HandoffVersion: 1})
		pwHeld(t, pool, spParent, phase.Reviewing, "the tester completed testing", spChild+" (todo)")
		if left := pwForwardOf(t, pool); left != nil {
			t.Fatalf("the merge forward of %s = %+v, want it dropped by the move", spParent, left)
		}
		dropped := record.DroppedMergeForward{Head: "head-42", Base: "main", Role: claim.RoleMerger}
		merger := string(pwRoleToken(t, spParent, claim.RoleMerger))
		want := []record.RoleMessage{{Role: merger, Body: pwDroppedBody(spParent, dropped)}}
		if told := pwPayloads[record.RoleMessage](t, pool, spParent); !reflect.DeepEqual(told, want) {
			t.Fatalf("role messages = %+v, want only %+v: the merger's role topic is told of the merge forward asked of it", told, want)
		}
		spNoChildStop(t, pool, spParent)
	})

	t.Run("a legacy default acceptance wait keeps its saved task while the child is open", func(t *testing.T) {
		pool := migratedPool(t)
		admission := pwAdmission(t, 2)
		const work = "Continue LEGION-300. Issue: LEGION-300. Phase: accepting."
		const reason = "a review approved the head while LEGION-301 (todo) was open"
		waited := spWaiting(t, pool, spParent, phase.Accepting, work, reason, nil)
		pwPullRequest(t, pool, spParent, record.PullRequestOpen)
		seedMirrorChild(t, pool, spChild, "todo", spParent)

		spPass(t, pool, admission)

		got := issue(t, pool, spParent)
		if wait := got.ChildrenWait; got.Phase != phase.AwaitingChildren || got.Status != "in_progress" ||
			wait == nil || wait.Start != phase.Accepting || wait.Task != work || wait.Reason != reason || !wait.Since.Equal(waited) {
			t.Fatalf("the default acceptance wait = phase %s, status %s, wait %+v; want the original held start", got.Phase, got.Status, wait)
		}
		pwStatuses(t, pool, spParent, nil)
		spNoChildStop(t, pool, spParent)
	})

	t.Run("the owner's acceptance starts with the checker's report even while a child is open", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 2)
		roles := plan.BuiltinRoles()
		roles[string(checker)] = plan.RoleDef{Name: string(checker), Type: plan.TypeTesting}
		admission.engine = workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories,
			Steps: config.DesignGateRootIssues.Steps(), Clock: func() time.Time { return fixedNow },
			Deployment: plan.Deployment{Roles: roles}}, nil, workflowtest.Core)
		spSeedParent(t, pool, spParent, phase.Implementing, true, nil)
		pwPullRequest(t, pool, spParent, record.PullRequestOpen)
		version, tasks, steps := ownersPlanRows(t, spParent, spParent, 1, record.PlanTask{State: record.TaskWaiting})
		steps[1].Role, steps[1].Type = string(checker), "testing"
		steps = append(steps, record.PlanStep{Issue: spParent, Generation: 1, Task: "a", Position: 3,
			Role: "acceptance", AgentKey: "owner", Type: "review"})
		inTx(t, pool, func(tx pgx.Tx) {
			if err := replaceSeededPlan(t.Context(), tx, record.NewStore(), spParent, version, tasks, steps, phase.Step); err != nil {
				t.Fatalf("seed the checker's step before acceptance: %v", err)
			}
		})
		seedMirrorChild(t, pool, spChild, "todo", spParent)
		const summary = "Checker verified the rollback path."
		pwApplied(t, pool, admission, "api", "checked", intake.HandoffComplete{Generation: 1, Issue: spParent,
			Role: checker, Claim: pwRoleToken(t, spParent, checker), Summary: summary, Verdict: "pass",
			Commit: "head-42", HandoffVersion: 1})

		if got := issue(t, pool, spParent); got.Phase != phase.Accepting || got.ChildrenWait != nil {
			t.Fatalf("the explicit task after the checker reports = phase %s, wait %+v; want accepting without a child wait", got.Phase, got.ChildrenWait)
		}
		if notices := gateNotices(t, pool, spParent, record.OwnerStepNotice); len(notices) != 1 ||
			strings.Count(notices[0].Reason, " Step 2 (checker) reported: pass.") != 1 ||
			strings.Count(notices[0].Reason, summary) != 1 {
			t.Fatalf("owner-step notices = %+v, want one carrying the checker's verdict and summary once", notices)
		}
	})

	// Each kind of open child holds the implementer's completion of the parent, and the held
	// start's reason and the architect's notice name it with the status Dispatch shows it in.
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
		// The test of an open child is read whatever the tree's design gate stands at: here it is
		// closed, its document's latest version 3 above the approved version 2.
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

	// A child whose own blocked_by link names the parent above it is named in the notice: that
	// wait never ends by itself.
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

	t.Run("a testing start held at the implementer's completion comes back as testing", func(t *testing.T) {
		pool, admission, _ := pwWaitForTesting(t)
		const cause = "the implementer completed implementing"
		wait := pwHeld(t, pool, spParent, phase.Testing, cause, spChild+" (todo)")
		pwNotice(t, pool, phase.Implementing, phase.Testing, cause, spChild+" (todo)")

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

	t.Run("the return of a testing start adds the base-merge sentence once", func(t *testing.T) {
		pool := migratedPool(t)
		admission := pwAdmission(t, 2)
		const work = "Continue LEGION-300. Issue: LEGION-300. Phase: testing."
		spWaiting(t, pool, spParent, phase.Testing, work, "the implementer completed implementing", func(parent *record.Issue) {
			parent.ChildrenWait.Children = []string{spChild}
		})
		pwPullRequest(t, pool, spParent, record.PullRequestOpen)
		seedMirrorChild(t, pool, spChild, "todo", spParent)

		pwApplied(t, pool, admission, "github", "merged", intake.PullRequestMerged{Repo: "acme/widgets", Number: 42, MergeSHA: "merge-42"})
		pnChildMerged(t, pool, spChild, spParent, 51)
		spPass(t, pool, admission)

		want := work + " " + pnMergedChildren(spParent, pnMerged(spChild, 51)) + ". " + pnBaseMerge
		if starts := pwWorkerStarts(t, pool, spParent); len(starts) != 1 || starts[0].role != claim.RoleTester || starts[0].task != want {
			t.Fatalf("starts of %s = %+v, want one tester start with the merged child and one base-merge sentence: %q", spParent, starts, want)
		}
	})

	// The third and the sixth parent: held after the claim of their phase's worker failed, each
	// stays held at the pass that finds its child, and its architect's retry moves it to
	// awaiting_children holding the retried phase, written in_progress where the record showed
	// another status.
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

	// A todo on a root held from testing releases its hold, which with an open child moves it the
	// same way, and writes in_progress over the todo Dispatch shows. The move itself queues the
	// write keyed on the testing the record still held (Engine.status), and the release queues the
	// one keyed on the todo (workflow's releaseHeldRoot): the executor finishes the first without a
	// write, since Dispatch shows todo, so the second is the one that writes.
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

	t.Run("an earlier tester completion is refused during the wait and the return raises a new entry", func(t *testing.T) {
		pool, admission, token := pwWaitForTesting(t)
		before := entryRun(t, pool, spParent, claim.RoleTester)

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
		if run := entryRun(t, pool, spParent, claim.RoleTester); run.Entry.Entry != before.Entry.Entry+1 || !run.Entry.MovedBack ||
			run.Entry.From != phase.AwaitingChildren {
			t.Fatalf("the tester's run after the return = %+v, want the entry above %d raised as a move back out of awaiting_children",
				run.Entry, before.Entry.Entry)
		}
	})

	t.Run("the entry sweep gives no task for a testing start held before launch", func(t *testing.T) {
		pool, admission, _ := pwWaitForTesting(t)
		applySweep(t, pool, admission, "sweep")
		if starts := pwWorkerStarts(t, pool, spParent); len(starts) != 0 {
			t.Fatalf("worker starts of %s after the entry sweep = %+v, want none during the wait", spParent, starts)
		}
	})

	// The starts that are not held. A parent whose children are done, in icebox, or on the
	// backlog with a record that left the workflow starts the phase as today: the tester's fail
	// starts the implementer, the phase-finished notice goes out, and the deployment's hook fires
	// on the move as it does with no child open.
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

	// A parent whose pull request merged after its child opened and before the start: the pass the
	// merge runs leaves it in testing and sends its tester nothing, and the tester's pass then
	// starts reviewing.
	t.Run("a parent whose pull request merged after its child opened starts the phase, its worker sent nothing", func(t *testing.T) {
		pool := migratedPool(t)
		admission := pwAdmission(t, 2)
		token := pwMidPhase(t, pool, spParent, phase.Testing, supervise.StateIdle, "")
		seedMirrorChild(t, pool, spChild, "todo", spParent)

		pwApplied(t, pool, admission, "github", "merged", intake.PullRequestMerged{Repo: "acme/widgets", Number: 42, MergeSHA: "merge-42"})

		if got := issue(t, pool, spParent); got.Phase != phase.Testing || got.ChildrenWait != nil {
			t.Fatalf("the parent after the merge = phase %s, held start %+v; want testing", got.Phase, got.ChildrenWait)
		}
		spNoChildStop(t, pool, spParent)

		pwApplied(t, pool, admission, "api", "passed", intake.HandoffComplete{Generation: 1, Issue: spParent, Role: claim.RoleTester,
			Claim: token, Summary: "every check passed", Verdict: "pass", Commit: "head-42", HandoffRecord: "test-1", HandoffVersion: 1})

		if got := issue(t, pool, spParent); got.Phase != phase.Reviewing || got.ChildrenWait != nil {
			t.Fatalf("the parent = phase %s, held start %+v; want reviewing, nothing held", got.Phase, got.ChildrenWait)
		}
		if starts := pwWorkerStarts(t, pool, spParent); len(starts) != 1 || starts[0].role != claim.RoleReviewer {
			t.Fatalf("worker starts = %+v, want the reviewer's", starts)
		}
		if told := spNotices(t, pool, spParent); len(told) != 0 {
			t.Fatalf("awaiting-children notices = %+v, want none", told)
		}
		spNoChildStop(t, pool, spParent)
	})

	// A parent in accepting whose pull request merged does not move at the pass.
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

	// A root handed over from another tree, carrying the slot it held there in implementing, waits
	// in the line for its tree to be opened (record.QueuedRoot). The pass leaves it where it stands
	// and its promotion opens its tree on the slot it carries and starts the phase it carries.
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

	// The carried-slot exemption is specific to implementing. Other carried worker phases
	// wait at the promotion itself if a child is open.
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
			continue // The open-child row above covers the exemption.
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

	// A parent in retro, with a child filed and not released, that the implementer moves back to
	// implementing starts implementing as today: the daemon has accepted it, so the rule does not
	// reach that start. k12 names this case as a head that then conflicts with its base, which
	// moves no phase since cybermonklabs/legion#4464; the implementer's own move back out of retro
	// is the move from retro that stays.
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
		spNoChildStop(t, pool, spParent)
	})

	// The exemption is the entry the move out of retro raised and no more: the implementer's
	// run stands on an entry raised from retro (record.RunEntry.From), so a later pass leaves
	// the parent where it stands too, and its next start, the implementer's completion into
	// testing, is a start from a phase before retro, which the open child holds.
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
		// The lane delivers the implementer's start, and a pass with its worker in the middle of
		// the phase leaves the parent where it stands.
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

	// A parent held on that entry is retried on it: the release of a hold raises no entry
	// (workflow's restart), so the implementer still stands on the entry the move out of retro
	// raised, and the architect's retry starts the phase again rather than moving the parent to
	// awaiting_children, as the pass leaves it (workflow's samePhaseExempt).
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
