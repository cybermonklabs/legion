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
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// pwRoundCap is the review_round_cap of the deployment these cases run under (pwAdmission).
const pwRoundCap = 3

// pwBackFromRetro is the reason of the implementer's move back out of retro, the one move from a
// phase past the daemon's acceptance that starts implementing.
const pwBackFromRetro = "the retro found a defect to fix"

// pwReviewSummary is what the reviewer reported with its completion of the round a review decides.
const pwReviewSummary = "every thread of the round read"

// pwAdmission is the admission pass of these cases, quiet as quiet builds one, over a workflow
// engine of the test project whose deployment counts review rounds to a review_round_cap of
// pwRoundCap and carries a hook on every move back (`every: 1`, no `moves`, prompting the
// implementer), configured as the workflow package's own tests configure a deployment hook
// (TestAHeldMoveCountsAsTodayAndFiresNoHook). The facts apply through this engine and the pass
// moves parents through it, as in the daemon, where both are one engine.
func pwAdmission(t *testing.T, cap int) *Admission {
	t.Helper()
	admission := quiet(t, cap)
	admission.engine = workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), ReviewRoundCap: pwRoundCap, Clock: func() time.Time { return fixedNow },
		Hooks: []workflow.Hook{{Name: "back", On: workflow.HookEventWorkBack, Every: 1, Roles: []claim.Role{claim.RoleImplementer},
			Prompt: "Read the failing check first."}}}, nil)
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

// pwRefused fails unless result is the refusal code.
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

// pwMidPhase records key as the root of a running tree whose worker of at is in the middle of its
// phase (pwMidPhaseOn), standing on entry 3 with the task the worker was given (pwTask). It answers
// the claim's token.
func pwMidPhase(t *testing.T, pool *pgxpool.Pool, key string, at phase.Phase, state supervise.ClaimState, by supervise.SuspendSource) claim.Token {
	t.Helper()
	return pwMidPhaseOn(t, pool, key, at, state, by, record.RunEntry{Entry: 3, Task: pwTask(key, at)})
}

// pwMidPhaseOn records key as the root of a running tree whose worker of at is in the middle of
// its phase: the admission slot that phase keeps, its pull request open, the role's claim in state
// (suspended by by) given entry's number, the role's phases row, and entry on the run of the role's
// step (recordtest.SeedEntry), raised an hour before. It answers the claim's token.
func pwMidPhaseOn(t *testing.T, pool *pgxpool.Pool, key string, at phase.Phase, state supervise.ClaimState, by supervise.SuspendSource,
	entry record.RunEntry,
) claim.Token {
	t.Helper()
	spSeedParent(t, pool, key, at, true, nil)
	pwPullRequest(t, pool, key, record.PullRequestOpen)
	role := record.TodaysRole(at)
	token := putWorkerClaim(t, pool, key, key, role, 1, state, by)
	markGivenEntry(t, pool, token, entry.Entry)
	spSeedPhase(t, pool, record.PhaseRow{Issue: key, Role: role, Claim: token})
	seedEntryRun(t, pool, key, role, entry, fixedNow.Add(-time.Hour))
	return token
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

// pwClaimState is the state of token's claim, and the source of its suspension.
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

// The words of R10 on a merge forward that a move into awaiting_children drops before it landed
// (dispatch://INFRA-3320 R10), each sentence once: the implementer that has begun the merge
// finishes it, pushes it and does nothing more, and one that has not begun it begins none; the
// daemon does not ask for that merge forward again, and the implementer merges the base forward
// only once GitHub reads the pull request CONFLICTING, since the tester's merge with the base finds
// a conflict that is still there and fails its round. They are the words the role message of the
// role the merge forward was asked of carries.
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
	// pwNextTask is when the issue's next task comes.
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

// pwForwardOf is the merge forward the record of the parent's pull request holds.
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

// pwStatuses fails unless the dispatch_status rows queued for key are want.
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
		"No phase of " + spParent + " starts while Dispatch shows an open child under it: " + strings.Join(open, ", ") + ".",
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
	rounds  int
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
		{name: "the reviewer's request for changes counts one round", from: phase.Reviewing,
			seed:   func(t *testing.T, pool *pgxpool.Pool) { pwReviewed(t, pool) },
			source: "github", fact: pwReview("CHANGES_REQUESTED", "rename the widget"),
			start: phase.Implementing, cause: "a review asked for changes: rename the widget", summary: pwReviewSummary,
			pass: 1, rounds: 1, pairs: map[string]int{"reviewing-implementing": 1}},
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
// more; and no hook prompt or firing message. A second pass sends nothing again.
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
	if counts := pwCounts(t, pool, spParent); counts.Pass != move.pass || counts.Rounds != move.rounds || !maps.Equal(counts.BackwardMoves, move.pairs) {
		t.Fatalf("the task's counts = pass %d, rounds %d, moves %v; want pass %d, rounds %d, moves %v", counts.Pass,
			counts.Rounds, counts.BackwardMoves, move.pass, move.rounds, move.pairs)
	}
	if prompts := pwPayloads[record.HookPrompt](t, pool, spParent); len(prompts) != 0 {
		t.Fatalf("hook prompts = %+v, want none while the parent waits", prompts)
	}
	if posts := pwPayloads[record.MessagePost](t, pool, spParent); len(posts) != 0 {
		t.Fatalf("messages = %+v, want none: no hook's firing message, and no cap message below the cap", posts)
	}

	spPass(t, pool, admission)
	if kinds := pwNoticeKinds(t, pool, spParent); !maps.Equal(kinds, want) {
		t.Fatalf("notices by kind after a second pass = %v, want still %v", kinds, want)
	}
}

// pwPath is one path into awaiting_children (workflow's awaitChildren), which R10's sentence on a
// dropped merge forward reaches: the phase the parent stands in, or is held from, when the move
// takes it, which is the phase a merge forward of its pull request was asked in; seed, which
// records the parent, its slot and its pull request (pwPullRequest) and answers the admission
// pass the case runs under; and the move itself, made once a child is filed under the parent.
type pwPath struct {
	name string
	at   phase.Phase
	seed func(*testing.T, *pgxpool.Pool) *Admission
	move func(*testing.T, *pgxpool.Pool, *Admission)
}

// pwHeldFromTesting records the parent held from testing after its tester's claim failed, as the
// architect's retry and the operator's restart find it, and answers the admission pass.
func pwHeldFromTesting(t *testing.T, pool *pgxpool.Pool) *Admission {
	t.Helper()
	admission := pwAdmission(t, 2)
	spSeedParent(t, pool, spParent, phase.Testing, true, nil)
	pwPullRequest(t, pool, spParent, record.PullRequestOpen)
	pwApplied(t, pool, admission, "supervisor", "failed", intake.ClaimFailed{Issue: spParent, Role: claim.RoleTester,
		Reason: "the launch budget ran out"})
	if got := issue(t, pool, spParent); got.Phase != phase.Held || got.Hold == nil || got.Hold.From != phase.Testing {
		t.Fatalf("the parent after its tester's claim failed = phase %s, hold %+v; want held from testing", got.Phase, got.Hold)
	}
	return admission
}

// pwPaths is every path into awaiting_children, 12 in all: the nine transition triggers of
// pwMoves, which reach it through the transition's guard (holdForChildren), and the three acts
// that release a hold (retryPhase): the architect's retry, the operator's restart (restartPhase,
// the fact `legion claims retry` applies) and a todo on a held root. A path added to
// awaitChildren later goes into this table.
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
		pwPath{name: "the operator's restart of a parent held from testing", at: phase.Testing, seed: pwHeldFromTesting,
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
// that the move took the parent into awaiting_children and dropped the merge forward, and what the
// move tells (dispatch://INFRA-3320 R10): with one that had not landed, the implementer is sent
// one role message that names it; with none, or one that landed, the implementer is sent none.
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
}

// No phase of a parent starts while an open Dispatch child stands under it (dispatch://INFRA-3320
// R9, R10, R11, and its check dispatch://INFRA-3320/artifact/verification-md#b-k12): every case is
// one live tree whose root, the parent, holds the slot its phase keeps, run through the workflow
// engine and the admission pass as the daemon runs them.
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

	// R10's "every move into awaiting_children" over a merge forward of the parent's pull request:
	// each of the 12 paths into awaiting_children (pwPaths), under each of the three states of the
	// merge forward its record holds (pwForwards), 36 cases in all (pwDropsForward).
	t.Run("every move into awaiting_children tells the implementer of a merge forward it drops", func(t *testing.T) {
		paths := pwPaths(t)
		if len(paths) != 12 {
			t.Fatalf("the paths into awaiting_children = %d, want the 12 there are", len(paths))
		}
		for _, path := range paths {
			for _, forward := range pwForwards() {
				t.Run(path.name+", "+forward.name, func(t *testing.T) { pwDropsForward(t, path, forward) })
			}
		}
	})

	// R10's message about a dropped merge forward goes to the role the record's ask names
	// (record.MergeForward.Asked), and not to the implementer by assumption. The record holds a
	// merger's ask made in merging and not landed, which the merger's move back out of merging left
	// there, and the tester's pass then meets the parent's open child: the move holds reviewing and
	// drops the ask, the merger is sent one role message on its own role topic that names it, and
	// the implementer is sent nothing.
	t.Run("a move that drops a merge forward asked of the merger tells the merger on its role topic", func(t *testing.T) {
		pool := migratedPool(t)
		admission := pwAdmission(t, 2)
		spSeedParent(t, pool, spParent, phase.Testing, true, nil)
		pwPullRequest(t, pool, spParent, record.PullRequestOpen)
		asked := pwAsked(phase.Merging, false)
		asked.Role, asked.Why = claim.RoleMerger, record.ConflictMergeNext
		pwSeedForward(t, pool, asked)
		seedMirrorChild(t, pool, spChild, "todo", spParent)

		pwApplied(t, pool, admission, "api", "tested", intake.HandoffComplete{Generation: 1, Issue: spParent, Role: claim.RoleTester,
			Claim: pwRoleToken(t, spParent, claim.RoleTester), Summary: "every check passed", Verdict: "pass", Commit: "head-42",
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
	})

	// The request for changes that reaches the cap counts its round as today, and the cap's
	// message and pr-blocked notice name the parent as waiting on its children; only the notice to
	// the architect adds that a child of another project is not theirs to release or end. The same
	// move prompts each agent of the task's planning, implementation, testing and review steps on
	// the role topic its claim names, as the cap does at a parent that waits on nothing (workflow's
	// recordRound).
	t.Run("a request for changes at review_round_cap tells the architect the parent waits on its children", func(t *testing.T) {
		pool := migratedPool(t)
		admission := pwAdmission(t, 2)
		spSeedParent(t, pool, spParent, phase.Reviewing, true, nil)
		pwPullRequest(t, pool, spParent, record.PullRequestOpen)
		seedMirrorChild(t, pool, spChild, "todo", spParent)
		pwReviewed(t, pool)
		spSeedPhase(t, pool, record.PhaseRow{Issue: spParent, Role: claim.RoleImplementer, Claim: pwRoleToken(t, spParent, claim.RoleImplementer)})
		pwSeedCounts(t, pool, spParent, record.ReturnCounts{Rounds: pwRoundCap - 1})

		pwApplied(t, pool, admission, "github", "changes", pwReview("CHANGES_REQUESTED", "rename the widget"))

		pwHeld(t, pool, spParent, phase.Implementing, "a review asked for changes: rename the widget", spChild+" (todo)")
		if rounds := pwCounts(t, pool, spParent).Rounds; rounds != pwRoundCap {
			t.Fatalf("rounds = %d, want %d: the request for changes counts its round", rounds, pwRoundCap)
		}
		opens := fmt.Sprintf("Issue reached review_round_cap=%d: %d rounds counted, 0 conflict rounds not counted. %s waits on its open Dispatch children in awaiting_children, so no implementing round started: %s (todo).",
			pwRoundCap, pwRoundCap, spParent, spChild)
		posts := pwPayloads[record.MessagePost](t, pool, spParent)
		if len(posts) != 1 || !strings.HasPrefix(posts[0].Body, opens) {
			t.Fatalf("messages = %+v, want the cap's one, opening with %q", posts, opens)
		}
		// The architect's notice opens with the cap's message and the line on another project's
		// child; what the daemon adds after them is its own to word.
		toArchitect := "task default: " + strings.TrimSuffix(posts[0].Body, " Task: default.") + " A child of another project is not yours to release or end: it runs as the top of a tree of its own, in its own project, " +
			"once it has the legion label, and its own architect or a person moves it."
		capped := gateNotices(t, pool, spParent, "pr-blocked")
		if len(capped) != 1 || capped[0].Role != claim.RoleArchitect || !strings.HasPrefix(capped[0].Reason, toArchitect) {
			t.Fatalf("pr-blocked notices = %+v, want one to the architect opening with %q", capped, toArchitect)
		}
		kinds := map[record.NoticeKind]int{workflow.AwaitingChildrenNoticeKind: 1, "pr-blocked": 1}
		if got := pwNoticeKinds(t, pool, spParent); !maps.Equal(got, kinds) {
			t.Fatalf("notices by kind = %v, want %v", got, kinds)
		}
		// The prompt is the workflow's to hold (TestTheReviewRoundCapPromptsTheAgentsOfTheTask); here
		// each agent its claim names gets one, and all of them the same.
		told := pwPayloads[record.CapPrompt](t, pool, spParent)
		var tokens, wantTokens []claim.Token
		for _, prompt := range told {
			tokens = append(tokens, prompt.Claim)
		}
		for _, role := range []claim.Role{claim.RolePlanner, claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer} {
			wantTokens = append(wantTokens, pwRoleToken(t, spParent, role))
		}
		if !reflect.DeepEqual(tokens, wantTokens) || told[0].Body == "" || slices.ContainsFunc(told, func(prompt record.CapPrompt) bool { return prompt.Body != told[0].Body }) {
			t.Fatalf("cap prompts = %+v, want one to each of %v, the same body to all of them", told, wantTokens)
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

	// A parent held after the claim of its phase's worker failed stays held at the pass that finds
	// its child, and its architect's retry moves it to awaiting_children holding the retried phase,
	// written in_progress where the record showed another status.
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
			role := record.TodaysRole(held.from)
			pwApplied(t, pool, admission, "supervisor", "failed", intake.ClaimFailed{Issue: spParent, Role: role,
				Reason: "the launch budget ran out"})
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

	// A parent whose pull request merged after its child opened and before the start: the tester's
	// pass then starts reviewing.
	t.Run("a parent whose pull request merged after its child opened starts the phase", func(t *testing.T) {
		pool := migratedPool(t)
		admission := pwAdmission(t, 2)
		token := pwMidPhase(t, pool, spParent, phase.Testing, supervise.StateIdle, "")
		seedMirrorChild(t, pool, spChild, "todo", spParent)

		pwApplied(t, pool, admission, "github", "merged", intake.PullRequestMerged{Repo: "acme/widgets", Number: 42, MergeSHA: "merge-42"})

		if got := issue(t, pool, spParent); got.Phase != phase.Testing || got.ChildrenWait != nil {
			t.Fatalf("the parent after the merge = phase %s, held start %+v; want testing", got.Phase, got.ChildrenWait)
		}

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
			if starts := pwWorkerStarts(t, pool, spParent); len(starts) != 1 || starts[0].role != record.TodaysRole(carries) || starts[0].task == "" {
				t.Fatalf("worker starts = %+v, want the %s's start of the phase the root carries", starts, record.TodaysRole(carries))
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
			noWorkerLaunch(t, pool, spParent, record.TodaysRole(carries))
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
	})

	// The exemption is the entry the move out of retro raised and no more: the implementer's
	// next start, its completion into testing, is a start from a phase before retro, which the
	// open child holds.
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
		// The lane delivers the implementer's start, and a pass leaves the parent where it stands.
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
	// awaiting_children (workflow's samePhaseExempt).
	t.Run("a parent held on an entry raised out of retro is retried into its phase whatever its child", func(t *testing.T) {
		pool := migratedPool(t)
		admission := pwAdmission(t, 2)
		spSeedParent(t, pool, spParent, phase.Retro, false, nil)
		pwPullRequest(t, pool, spParent, record.PullRequestOpen)
		seedMirrorChild(t, pool, spChild, "backlog", spParent)
		pwApplied(t, pool, admission, "api", "back", intake.BackwardMove{Issue: spParent, Requester: claim.RoleImplementer,
			To: phase.Implementing, Reason: pwBackFromRetro})
		runStart(t, pool, spParent)
		pwApplied(t, pool, admission, "supervisor", "failed", intake.ClaimFailed{Issue: spParent, Role: claim.RoleImplementer,
			Reason: "the launch budget ran out"})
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
