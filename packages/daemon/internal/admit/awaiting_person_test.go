package admit

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func awaitingArchitect(t *testing.T, issue string) claim.Token {
	t.Helper()
	return awaitingArchitectForProject(t, testProject, issue)
}

func awaitingArchitectForProject(t *testing.T, project, issue string) claim.Token {
	t.Helper()
	token, err := claim.ProjectToken(project)
	if err != nil {
		t.Fatalf("project token: %v", err)
	}
	architect, err := claim.NewToken(token, issue, claim.RoleArchitect)
	if err != nil {
		t.Fatalf("architect token of %s: %v", issue, err)
	}
	return architect
}

func seedArchitectClaim(t *testing.T, pool *pgxpool.Pool, issue string, confirmed bool) {
	t.Helper()
	seedArchitectClaimForProject(t, pool, testProject, issue, supervise.StateWorking, confirmed)
}

func seedArchitectClaimForProject(t *testing.T, pool *pgxpool.Pool, project, issue string, state supervise.ClaimState, confirmed bool) {
	t.Helper()
	token := awaitingArchitectForProject(t, project, issue)
	if _, err := pool.Exec(context.Background(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, $2, $3, $3, 'architect', 1, 'ses_architect', '', $4, 0, 0, 0, 0)`,
		string(token), project, issue, string(state)); err != nil {
		t.Fatalf("record the architect claim of %s: %v", issue, err)
	}
	var confirmedAt *time.Time
	if confirmed {
		at := fixedNow
		confirmedAt = &at
	}
	if _, err := pool.Exec(context.Background(), `insert into pending_task_deliveries (claim_token, delivery_id, task, queued_at, generation, phase, confirmed_at)
		values ($1, 'outbox:7', 'Decompose it.', now(), 1, 'admitted', $2)`, string(token), confirmedAt); err != nil {
		t.Fatalf("record the architect's task of %s: %v", issue, err)
	}
}

func seedHandBack(t *testing.T, pool *pgxpool.Pool, issue, ask string, seq int64) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		records := record.NewStore()
		if err := records.PutRootAsk(context.Background(), tx, record.RootAsk{Issue: issue, Ask: ask, Kind: record.AskQuestion,
			Open: true, Seq: seq, WaitingOn: "human", WaitingOnSeq: seq, ByTree: true}); err != nil {
			t.Fatalf("record the question of %s: %v", issue, err)
		}
		if err := records.Declare(context.Background(), tx, issue, record.EventMark{Seq: seq}); err != nil {
			t.Fatalf("declare the hand-back of %s: %v", issue, err)
		}
	})
}

func seedDispatchClaim(t *testing.T, pool *pgxpool.Pool, issue, holder string) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		records := record.NewStore()
		if err := records.PutDispatchIssue(context.Background(), tx, record.DispatchReading{Key: issue, Project: testProject, Seq: 8,
			Status: record.Carry("in_progress"), Parent: record.Carry(""), Blockers: record.Carry[[]string](nil)}); err != nil {
			t.Fatalf("record the Dispatch mirror of %s: %v", issue, err)
		}
		if err := records.PutDispatchClaim(context.Background(), tx, issue, holder, 9); err != nil {
			t.Fatalf("record the Dispatch claim of %s: %v", issue, err)
		}
	})
}

func awaitingRig(t *testing.T, pool *pgxpool.Pool, cap int) *Admission {
	t.Helper()
	seedSlotted(t, pool, "LEGION-208", "U")
	seedWaiting(t, pool, "LEGION-300", "V")
	seedArchitectClaim(t, pool, "LEGION-208", true)
	seedHandBack(t, pool, "LEGION-208", "ask-q", 5)
	return newAdmission(t, cap, nil)
}

func superviseRequests(t *testing.T, pool *pgxpool.Pool, issue string) []record.SuperviseRequest {
	t.Helper()
	var got []record.SuperviseRequest
	for _, e := range effects(t, pool) {
		if e.issue != issue {
			continue
		}
		if request, ok := e.payload.(record.SuperviseRequest); ok {
			got = append(got, request)
		}
	}
	return got
}

func TestARootWaitingOnAPersonKeepsItsRow(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := awaitingRig(t, pool, 1)
	tick(t, pool, admission, "tick-1")

	root := issue(t, pool, "LEGION-208")
	if root.Phase != phase.AwaitingPerson || root.Awaiting == nil || root.Awaiting.Ask != "ask-q" || root.Awaiting.Since.Seq != 5 {
		t.Fatalf("root = %+v (awaiting %+v), want it waiting on ask-q from 5", root, root.Awaiting)
	}
	if root.Awaiting.AnsweredAt != nil {
		t.Fatalf("awaiting = %+v, want it unanswered", root.Awaiting)
	}
	assertSlots(t, pool, []record.Slot{{Issue: "LEGION-208", Index: 0, AdmittedAt: fixedNow}})
	if behind := issue(t, pool, "LEGION-300"); behind.Phase != phase.Admitted || behind.Status != "todo" {
		t.Fatalf("the root waiting behind it = %+v, want it still waiting in line: the wait frees no row", behind)
	}
	var architectState string
	if err := pool.QueryRow(context.Background(), `select state from claims where token = $1`, string(awaitingArchitect(t, "LEGION-208"))).Scan(&architectState); err != nil {
		t.Fatalf("read the awaiting architect claim: %v", err)
	}
	if architectState != "working" {
		t.Fatalf("architect state = %q, want it live while the root waits", architectState)
	}
	requests := superviseRequests(t, pool, "LEGION-208")
	if len(requests) != 0 {
		t.Fatalf("supervise requests = %+v, want no architect suspend", requests)
	}
	if notices := controllerNotices(t, pool); len(notices) != 0 {
		t.Fatalf("controller notices = %#v, want none for a root that waits on a person", notices)
	}
}

func TestAnAnsweredRootResumesOnTheNextReadAndKeepsItsRow(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := awaitingRig(t, pool, 2)
	seedSlotted(t, pool, "LEGION-400", "T")
	tick(t, pool, admission, "tick-1")
	if got := issue(t, pool, "LEGION-208").Phase; got != phase.AwaitingPerson {
		t.Fatalf("phase = %s, want the root waiting", got)
	}
	held := slots(t, pool)
	if len(held) != 2 {
		t.Fatalf("rows = %#v, want the cap's two, the waiting root holding one of them", held)
	}

	answerWait(t, pool, "LEGION-208", record.AnsweredByAsk, "ask-q")
	assertWaiting(t, pool, []string{"LEGION-300", "LEGION-208"})

	tick(t, pool, admission, "tick-2")
	root := issue(t, pool, "LEGION-208")
	if root.Phase != phase.Admitted || root.Awaiting != nil {
		t.Fatalf("root = %+v (awaiting %+v), want it admitted again with no wait", root, root.Awaiting)
	}
	if root.Status != "in_progress" {
		t.Fatalf("status = %s, want the status it ran with kept", root.Status)
	}
	if root.DeclaredSeq != 0 || root.HandoutSeq < 5 {
		t.Fatalf("handout_seq = %d, declared_seq = %d, want the resume recorded as a handout", root.HandoutSeq, root.DeclaredSeq)
	}
	assertSlots(t, pool, held)
	assertWaiting(t, pool, []string{"LEGION-300"})
	requests := superviseRequests(t, pool, "LEGION-208")
	if len(requests) != 1 || requests[0].Op != "start" || requests[0].Role != claim.RoleArchitect {
		t.Fatalf("supervise requests = %+v, want the live architect's resume task", requests)
	}
	if task := startText(t, pool, "LEGION-208", config.DesignGateRootIssues, requests[0]); !strings.Contains(task, "ask-q") {
		t.Fatalf("resume task %q, want it to name the ask that was answered", task)
	}
	if !runQueuedArchitectStarts(t, pool, "LEGION-208") {
		t.Fatal("the live architect's resume task was not queued")
	}
	var delivered string
	if err := pool.QueryRow(context.Background(), `select task from pending_task_deliveries where claim_token = $1`, string(awaitingArchitect(t, "LEGION-208"))).Scan(&delivered); err != nil {
		t.Fatalf("read the live architect's delivered task: %v", err)
	}
	if !strings.Contains(delivered, "ask-q") {
		t.Fatalf("delivered task %q, want it to name the ask that was answered", delivered)
	}
	for _, e := range effects(t, pool) {
		if write, ok := e.payload.(record.StatusWrite); ok && e.issue == "LEGION-208" {
			t.Fatalf("status write %+v, want none for a root that kept its status", write)
		}
	}
}

func TestAnAnsweredHandBackDoesNotStartTheNextWait(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		guarded bool
	}{
		{name: "decided on the pass that opens the second question"},
		{name: "decided once the guard clears", guarded: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedSlotted(t, pool, "LEGION-208", "U")
			seedArchitectClaim(t, pool, "LEGION-208", true)
			admission := newAdmission(t, 1, nil)
			if tc.guarded {
				putIssue(t, pool, record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
					Project: testProject, Title: "child", Tree: "LEGION-208", Parent: new("LEGION-208"), Phase: phase.Implementing,
					Generation: 1, Status: "in_progress", Rank: "V", HandedOver: true})
			}
			seedHandBack(t, pool, "LEGION-208", "ask-q1", 5)
			inTx(t, pool, func(tx pgx.Tx) {
				records := record.NewStore()
				if err := records.PutRootAsk(context.Background(), tx, record.RootAsk{Issue: "LEGION-208", Ask: "ask-q1",
					Kind: record.AskQuestion, Open: false, Seq: 7, WaitingOn: "human", WaitingOnSeq: 5, ClosedBy: record.ClosedByPerson, ClosedSeq: 7,
					ByTree: true, PersonAnswerSeq: 7}); err != nil {
					t.Fatalf("record the answered question: %v", err)
				}
			})
			seedHandBack(t, pool, "LEGION-208", "ask-q2", 9)
			if tc.guarded {
				tick(t, pool, admission, "tick-guarded")
				if got := issue(t, pool, "LEGION-208").Phase; got != phase.Admitted {
					t.Fatalf("phase = %s, want the root held by its tree's member", got)
				}
				member := issue(t, pool, "LEGION-209")
				member.Phase, member.Status = phase.Done, "done"
				putIssue(t, pool, member)
			}
			tick(t, pool, admission, "tick-1")
			root := issue(t, pool, "LEGION-208")
			if root.Phase != phase.AwaitingPerson || root.Awaiting == nil || root.Awaiting.Ask != "ask-q2" {
				t.Fatalf("root = %+v (awaiting %+v), want it waiting on the second question", root, root.Awaiting)
			}
			if root.Awaiting.AnsweredAt != nil {
				t.Fatalf("awaiting = %+v, want the earlier answer to end no wait", root.Awaiting)
			}
			if root.Awaiting.Since.Seq != 9 {
				t.Fatalf("the wait begins at %d, want the newest hand-back 9", root.Awaiting.Since.Seq)
			}
		})
	}
}

func TestAHandBackNoLongerWithThePersonIsTakenIn(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedSlotted(t, pool, "LEGION-208", "U")
	seedArchitectClaim(t, pool, "LEGION-208", true)
	seedHandBack(t, pool, "LEGION-208", "ask-q", 5)
	answered := record.RootAsk{Issue: "LEGION-208", Ask: "ask-q", Kind: record.AskQuestion, Open: false, Seq: 7, WaitingOn: "human",
		WaitingOnSeq: 5, ClosedBy: record.ClosedByPerson, ClosedSeq: 7, ByTree: true, PersonAnswerSeq: 7}
	putAsk := func(ask record.RootAsk) {
		t.Helper()
		inTx(t, pool, func(tx pgx.Tx) {
			if err := record.NewStore().PutRootAsk(context.Background(), tx, ask); err != nil {
				t.Fatalf("record ask-q: %v", err)
			}
		})
	}
	putAsk(answered)
	admission := newAdmission(t, 1, nil)
	tick(t, pool, admission, "tick-answered")
	if root := issue(t, pool, "LEGION-208"); root.Phase != phase.Admitted || root.DeclaredSeq != 0 {
		t.Fatalf("root = %+v, want it admitted with its answered hand-back taken in", root)
	}

	restored := answered
	restored.Open, restored.Seq = true, 9
	putAsk(restored)
	tick(t, pool, admission, "tick-restored")
	if root := issue(t, pool, "LEGION-208"); root.Phase != phase.Admitted || root.Awaiting != nil {
		t.Fatalf("root = %+v (awaiting %+v), want it admitted, waiting on nothing", root, root.Awaiting)
	}
	if requests := superviseRequests(t, pool, "LEGION-208"); len(requests) != 0 {
		t.Fatalf("supervise requests = %+v, want no new task for a hand-back the architect already took in", requests)
	}
}

func TestAHeldRootIsNotDecidedBeforeTheConsumerCatchesUp(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := awaitingRig(t, pool, 1)
	admission.holdDeferred(map[string]intake.DispatchIssue{"LEGION-208": {Key: "LEGION-208", Title: "LEGION-208", Status: "todo", Rank: "U",
		HandedOver: true, Seq: 20}}, 100)
	tick(t, pool, admission, "tick-held")
	if got := issue(t, pool, "LEGION-208").Phase; got != phase.Admitted {
		t.Fatalf("phase = %s, want the held root left where it stands", got)
	}

	position := intake.DispatchConsumerPosition{AckFloorStream: 100, Idle: true}
	if _, err := applyRankedFact(t, context.Background(), pool, "dispatch", "position-1", position, admission); err != nil {
		t.Fatalf("apply the consumer position: %v", err)
	}
	if got := issue(t, pool, "LEGION-208").Phase; got != phase.AwaitingPerson {
		t.Fatalf("phase = %s, want the released root decided", got)
	}
}

func TestAWaitHeldByUntakenWorkStartsOnTheOwedPass(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedSlotted(t, pool, "LEGION-208", "U")
	seedArchitectClaim(t, pool, "LEGION-208", false)
	seedHandBack(t, pool, "LEGION-208", "ask-q", 5)
	admission := newAdmission(t, 1, nil)
	tick(t, pool, admission, "tick-1")
	if got := issue(t, pool, "LEGION-208").Phase; got != phase.Admitted {
		t.Fatalf("phase = %s, want the root to keep its slot while its task is untaken", got)
	}

	confirmed := fixedNow
	if _, err := pool.Exec(context.Background(), `update pending_task_deliveries set confirmed_at = $1`, confirmed); err != nil {
		t.Fatalf("confirm the architect's task: %v", err)
	}
	fact := intake.TaskConfirmed{Issue: "LEGION-208", Role: claim.RoleArchitect, Generation: 1}
	applyUnsettled(t, pool, "supervise", "task-confirmed-1", fact, admission)
	if got := issue(t, pool, "LEGION-208").Phase; got != phase.Admitted {
		t.Fatalf("phase = %s, want no pass in the task confirmation", got)
	}
	if owed, paid := owedCounts(admission); owed != paid+1 {
		t.Fatalf("owed = %d, paid = %d, want one pass owed by the confirmation", owed, paid)
	}
	if got := settleOwedPasses(t, pool, admission); got != 1 {
		t.Fatalf("settled %d passes, want one owed by the confirmation", got)
	}
	if got := issue(t, pool, "LEGION-208").Phase; got != phase.AwaitingPerson {
		t.Fatalf("phase = %s, want the wait to start once the task was taken", got)
	}
}

func TestAnAwaitingRootAnOutsiderClaimedLeavesTheWorkflow(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		holder string
		left   bool
		leaves bool
	}{
		{name: "a person", holder: "user:alice", leaves: true},
		{name: "a session outside the tree", holder: "session:ses_elsewhere", leaves: true},
		{name: "the daemon's own session", holder: "session:" + dispatch.DaemonSession("LEGION-208")},
		{name: "a session the root's own tree left behind", holder: "session:ses_left", left: true},
		{name: "nobody", holder: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := awaitingRig(t, pool, 1)
			tick(t, pool, admission, "tick-1")
			if got := issue(t, pool, "LEGION-208").Phase; got != phase.AwaitingPerson {
				t.Fatalf("phase = %s, want the root waiting", got)
			}
			if tc.left {
				architect := awaitingArchitect(t, "LEGION-208")
				tag, err := pool.Exec(context.Background(), `insert into claim_sessions (project, kind, name, claim)
					select project, 'session', $2::text, token from claims where token = $1 and session <> $2::text`,
					string(architect), strings.TrimPrefix(tc.holder, "session:"))
				if err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("hold the session the architect of LEGION-208 left behind: %d rows, %v", tag.RowsAffected(), err)
				}
			}
			seedDispatchClaim(t, pool, "LEGION-208", tc.holder)
			tick(t, pool, admission, "tick-2")
			root := issue(t, pool, "LEGION-208")
			if !tc.leaves {
				if root.Phase != phase.AwaitingPerson {
					t.Fatalf("phase = %s, want the root still waiting", root.Phase)
				}
				return
			}
			if root.Phase != phase.Done || root.Awaiting != nil {
				t.Fatalf("root = %+v (awaiting %+v), want it out of the workflow", root, root.Awaiting)
			}
			if notices := controllerNotices(t, pool); len(notices) != 0 {
				t.Fatalf("controller notices = %#v, want none: the root out of the workflow is read from the state", notices)
			}
		})
	}
}

func TestADispatchBacklogWhileARootWaitsOnAPersonFreesItsSlot(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := awaitingRig(t, pool, 1)
	engine := admission.engine
	tick(t, pool, admission, "tick-1")
	if got := issue(t, pool, "LEGION-208"); got.Phase != phase.AwaitingPerson || got.Awaiting == nil {
		t.Fatalf("root = %+v; want it waiting on a person", got)
	}
	assertSlots(t, pool, []record.Slot{{Issue: "LEGION-208", Index: 0, AdmittedAt: fixedNow}})

	apply(t, pool, admission, "dispatch-backlog", intake.DispatchIssue{Key: "LEGION-208", Seq: 30, Type: "issue.updated", Status: "backlog",
		Title: "root", Rank: "U", HandedOver: handed, ActorSession: "ses_elsewhere", ResolvedRepo: "acme/widgets", StatusChanged: true}, engine)

	root := issue(t, pool, "LEGION-208")
	if root.Phase != phase.Done || root.Status != "backlog" || root.Awaiting != nil || root.LingerUntil == nil || root.LastDispatchSeq != 30 {
		t.Fatalf("root = %+v; want it out of the workflow at backlog, lingering without the wait, at sequence 30", root)
	}
	rows := rowsFor(effects(t, pool), root.Key)
	if writes := payloadsOf[record.StatusWrite](rows); len(writes) != 0 {
		t.Fatalf("queued status writes = %+v; want none after the Dispatch backlog", writes)
	}
	if !slices.Contains(rolesOf(rows, "suspend"), claim.RoleArchitect) {
		t.Fatal("the waiting root's architect claim was not suspended")
	}
	if holdsSlot(t, pool, root.Key) {
		t.Fatal("the parked root still holds an admission slot")
	}
}

func answerWait(t *testing.T, pool *pgxpool.Pool, key string, by record.Answer, detail string) {
	t.Helper()
	root := issue(t, pool, key)
	if root.Awaiting == nil {
		t.Fatalf("issue %s holds no wait to answer", key)
	}
	at := fixedNow
	root.Awaiting.AnsweredAt, root.Awaiting.AnsweredBy, root.Awaiting.AnsweredDetail = &at, by, detail
	putIssue(t, pool, root)
}
