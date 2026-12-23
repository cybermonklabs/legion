package workflow

// The readers of a pull request for a role's agent, for a conflict notice and for a task's scope
// read the pull request of the task they act for, never the pull request of the task that merges,
// on plans whose tasks' steps are of two roles, so each fact of a role reaches the step of one
// task: a merge forward is withdrawn, held, asked again, named and dropped on the pull request of
// the task whose step the role's agent holds (mergeForwardOnEntry, holdSentWorker, askAgain,
// owedAskClause); a conflict notice is told again at a launch, fenced and ended on the pull
// request of its own task (conflictNoticesAtLaunch, ConflictNoticeAt, ConflictNoticeEnded); and
// the retry of a held task starts its worker told its own task's pull request (scopePullRequest).

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

// retriedBy says whether starts holds a retry of a held step (record.SuperviseRequest.ResendEntry)
// that stands for agent's claim on key (startClaim: a start of a role's own claim names none),
// whose task names the pull request number.
func retriedBy(t *testing.T, starts []record.SuperviseRequest, key string, agent claim.Agent, number string) bool {
	t.Helper()
	token := agentClaim(t, key, agent)
	return slices.ContainsFunc(starts, func(start record.SuperviseRequest) bool {
		return startClaim(t, key, start) == token && start.ResendEntry && strings.Contains(start.Task, " Pull request: sjawhar/legion#"+number+".")
	})
}

// otherRoleIssue seeds LEGION-208 standing in at, implementing or testing, at generation 1, whose
// plan holds task b, `implementer tester`, running at the step of at, and task a, `reviewer`, which
// needs b and waits, so a is the task that merges and b is not, and no role of b's steps is a's. a
// took the issue's own branch, whose pull request is #42 at ownTaskHeadA, and b
// legion/LEGION-208.b, whose pull request is #45 at ownTaskHeadB: each is open and its head
// confirmed conflicting with main. Where ask is given, the record of each holds it, made of its own
// head; where it is nil, the record of each holds the notice of its conflict (otherRoleNotice). The
// phases row of each step of b up to at names its role's claim, as b's entries wrote them, and
// each such step ran under that claim, the step at at open and the earlier one ended; the copy of
// where the issue stands is where those rows put it (standAsRows).
func otherRoleIssue(t *testing.T, pool *pgxpool.Pool, at phase.Phase, ask *record.MergeForward) *Engine {
	t.Helper()
	root := stepRoot(t, pool, at)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"reviewer"}, agents: []claim.Agent{"reviewer"}, needs: []string{"b"}, state: record.TaskWaiting},
		planTask{id: "b", steps: []string{"implementer", "tester"}, agents: []claim.Agent{"implementer", "tester"}, state: record.TaskWaiting})
	step := 1
	if at == phase.Testing {
		step = 2
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		for _, task := range []string{"a", "b"} {
			if _, err := records.AssignTaskBranch(t.Context(), tx, storedTaskID(t, tx, records, root.Key, root.Generation, task)); err != nil {
				return err
			}
		}
		return records.MoveTask(t.Context(), tx, storedTaskID(t, tx, records, root.Key, root.Generation, "b"), stepPlace(step), record.TaskRunning)
	})
	// Each pull request is recorded before the runs of b's steps start, so each run names b's own
	// pull request from its start (insertRun), the ended one of b's implementer too.
	for _, row := range []struct {
		number       int
		branch, head string
	}{{42, claim.IssueBranch(root.Key), ownTaskHeadA}, {45, "legion/LEGION-208.b", ownTaskHeadB}} {
		pr := record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: row.number, Branch: row.branch,
			Base: "main", HeadSHA: row.head, ConflictingHead: row.head, Failing: []string{}}
		if ask != nil {
			asked := *ask
			asked.Head = row.head
			pr.MergeForward = &asked
		}
		seedPR(t, pool, pr)
		if ask == nil {
			seedRecord(t, pool, func(tx pgx.Tx) error {
				return record.NewStore().PutConflictNotice(t.Context(), tx, root.Key, pr.Repo, row.number, otherRoleNotice(t, at, row.head))
			})
		}
	}
	for i, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester}[:step] {
		place := record.StepPlace{Task: "b", Kind: record.PlaceStep, Place: i + 1}
		seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: role, Claim: agentClaim(t, root.Key, claim.Agent(role)), StepTask: "b", StepPlace: i + 1})
		seedRunAt(t, pool, root.Key, root.Generation, place, agentClaim(t, root.Key, claim.Agent(role)), record.RunEntry{Entry: 1}, stepClock, i+1 == step)
	}
	standAsRows(t, pool, root.Key)
	return returnEngine()
}

// otherRoleNotice is the notice of the conflict of head in at, owned by the claim of at's role and
// delivered at launch 1, as otherRoleIssue seeds it on each pull request.
func otherRoleNotice(t *testing.T, at phase.Phase, head string) record.ConflictNoticeState {
	t.Helper()
	return record.ConflictNoticeState{Head: head, Generation: 1, Phase: at, Owner: agentClaim(t, "LEGION-208", claim.Agent(recordtest.LineRole(at))),
		Delivered: true, SentLaunch: 1}
}

// otherRoleMessage is the merge-forward message of step to role about b's #45 at ownTaskHeadB,
// naming testing.
func otherRoleMessage(role claim.Role, step record.MergeForwardStep) record.MergeForwardMessage {
	return record.MergeForwardMessage{Role: role, Step: step, Head: ownTaskHeadB, Base: "main", Phase: phase.Testing, Repo: "sjawhar/legion", PullRequest: 45,
		Why: record.ConflictCheckNotGreen}
}

// effectiveRepos clones messages and reads their effective repositories with
// record.MergeForwardMessage.RepoOf under issueRepo. Older stored rows can omit Repo to name
// the issue's repository; every other field and each nonempty repository stays as stored.
func effectiveRepos(messages []record.MergeForwardMessage, issueRepo string) []record.MergeForwardMessage {
	read := slices.Clone(messages)
	for i := range read {
		read[i].Repo = read[i].RepoOf(issueRepo)
	}
	return read
}

// b45Notice is the delivery of the notice of b's conflict on #45 in implementing, at launch.
func b45Notice(launch uint64) record.ConflictDelivery {
	return record.ConflictDelivery{Generation: 1, Phase: phase.Implementing, Repo: "sjawhar/legion", Number: 45, Head: ownTaskHeadB,
		SentLaunch: launch}
}

// conflictDeliveries is the conflict of each conflict notice queued for LEGION-208, oldest first.
func conflictDeliveries(t *testing.T, pool *pgxpool.Pool) []record.ConflictDelivery {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select payload from outbox where kind = $1 and issue = 'LEGION-208'
		and payload->'conflict' is not null order by id`, string(record.OutboxKindRoleMessage))
	if err != nil {
		t.Fatalf("read the conflict notices of LEGION-208: %v", err)
	}
	defer rows.Close()
	deliveries := []record.ConflictDelivery{}
	for rows.Next() {
		var payload []byte
		var row record.RoleMessage
		if err := rows.Scan(&payload); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(payload, &row); err != nil {
			t.Fatal(err)
		}
		deliveries = append(deliveries, *row.Conflict)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return deliveries
}

// Tasks a, which merges, and b, which does not, of LEGION-208 each have a pull request whose head
// conflicts with main, and a's step is the reviewer's while b's are the implementer's and the
// tester's (otherRoleIssue). Each row acts for b alone, through a fact of one of b's roles, and
// leaves a's #42 as it was:
//   - b's step enters testing at its head while the ask of implementing stands
//     (mergeForwardOnEntry): the tester's round withdraws b's implementer's ask, naming #45, and
//     holds nobody (withdrawUnowed), and b's record keeps that ask, made in implementing,
//     withdrawn;
//   - the ready of the tester, b's held worker, holds it again for b's head (holdSentWorker);
//   - the ready of the implementer's launch 2, which owes the ask made in testing while b stands at
//     its tester's step, asks it again for b's head at that launch (askAgain);
//   - the failure of the implementer's claim names the merge of b's head as owed to it, and the
//     tester as held for it (owedAskClause);
//   - b's tester's fail moves b back into implementing, which drops b's ask alone
//     (mergeForwardOnEntry);
//   - the ready of the implementer's launch 2, which owns the notice of each conflict delivered at
//     launch 1 while b stands at its implementer's step, tells it b's conflict on #45 again at that
//     launch (conflictNoticesAtLaunch);
//   - the executor's fence of b's queued notice answers b's #45 (ConflictNoticeAt);
//   - the end of that notice's delivery at launch 2 records it on b's #45 (ConflictNoticeEnded).
//
// The fault it catches is a reader of the issue's pull request, which is the pull request of the
// task that merges (its controls: each of the eight readers reading the pull request on the
// issue's own branch, so each row withdraws, holds, asks, names, drops, tells, fences or ends on
// a's #42, or on nothing, and a's record changes where a row writes it).
func TestAConflictOfATaskOfAnotherRoleIsAskedForItsOwnPullRequest(t *testing.T) {
	t.Parallel()
	askedInImplementing, askedInTesting := ownTaskAsk(phase.Implementing), ownTaskAsk(phase.Testing)

	t.Run("b's step enters testing", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := otherRoleIssue(t, pool, phase.Implementing, &askedInImplementing)

		taskMoves(t, pool, engine, "LEGION-208", "b", TriggerImplementationReady, "")

		want := []record.MergeForwardMessage{otherRoleMessage(claim.RoleImplementer, record.MergeForwardWithdrawn)}
		if got, repo := mergeForwardMessages(t, pool), storedIssue(t, pool, "LEGION-208").GitHubRepo; !reflect.DeepEqual(effectiveRepos(got, repo), effectiveRepos(want, repo)) {
			t.Fatalf("after b's move into testing the merge-forward messages are %+v, want %+v", got, want)
		}
		if mf := ownTaskPullRequest(t, pool, "b").MergeForward; mf == nil || mf.Head != ownTaskHeadB || mf.Asked() != claim.RoleImplementer ||
			mf.Phase != phase.Implementing || !mf.Withdrawn || mf.Landed != "" {
			t.Fatalf("b's #45 holds the ask %+v, want the implementer's ask of %s made in implementing, withdrawn", mf, ownTaskHeadB)
		}
		assertMergingTaskAsSeeded(t, pool, askedInImplementing)
	})

	t.Run("the hold of b's sent worker", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := otherRoleIssue(t, pool, phase.Testing, &askedInTesting)

		applyRefusingNothing(t, pool, engine, intake.ClaimReady{Issue: "LEGION-208", Role: claim.RoleTester, Launch: 1})

		want := []record.MergeForwardMessage{otherRoleMessage(claim.RoleTester, record.MergeForwardHold)}
		if got, repo := mergeForwardMessages(t, pool), storedIssue(t, pool, "LEGION-208").GitHubRepo; !reflect.DeepEqual(effectiveRepos(got, repo), effectiveRepos(want, repo)) {
			t.Fatalf("after the tester's ready the merge-forward messages are %+v, want %+v", got, want)
		}
		assertMergingTaskAsSeeded(t, pool, askedInTesting)
	})

	t.Run("the ask again at b's agent's launch", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := otherRoleIssue(t, pool, phase.Testing, &askedInTesting)

		applyRefusingNothing(t, pool, engine, intake.ClaimReady{Issue: "LEGION-208", Role: claim.RoleImplementer, Launch: 2})

		want := []record.MergeForwardMessage{sentAgain(otherRoleMessage(claim.RoleImplementer, record.MergeForwardAsk), 2)}
		if got, repo := mergeForwardMessages(t, pool), storedIssue(t, pool, "LEGION-208").GitHubRepo; !reflect.DeepEqual(effectiveRepos(got, repo), effectiveRepos(want, repo)) {
			t.Fatalf("after the implementer's ready of launch 2 the merge-forward messages are %+v, want %+v", got, want)
		}
		assertMergingTaskAsSeeded(t, pool, askedInTesting)
	})

	t.Run("the owed-ask clause of b's agent's failed claim", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := otherRoleIssue(t, pool, phase.Testing, &askedInTesting)

		applyRefusingNothing(t, pool, engine, failedClaim("LEGION-208", claim.RoleImplementer))

		owed := ". The merge of main forward onto head " + ownTaskHeadB + " is owed to the implementer, and its ask is sent again " +
			"when the implementer starts again; the tester is held for it"
		died := noticesOfKind(t, pool, "LEGION-208", "worker-died")
		if len(died) != 1 || !strings.HasSuffix(died[0].Reason, owed) {
			t.Fatalf("the worker-died notices of LEGION-208 are %+v, want one ending %q", died, owed)
		}
		assertMergingTaskAsSeeded(t, pool, askedInTesting)
	})

	t.Run("b's move back into implementing", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := otherRoleIssue(t, pool, phase.Testing, &askedInTesting)

		taskMoves(t, pool, engine, "LEGION-208", "b", TriggerTesterFailed, "the widget breaks")

		assertTask(t, tasksOf(t, pool, engine, "LEGION-208"), "b", record.TaskRunning, stepPlace(1))
		if mf := ownTaskPullRequest(t, pool, "b").MergeForward; mf != nil {
			t.Fatalf("b's #45 after b's move into implementing holds the ask %+v, want none", mf)
		}
		assertMergingTaskAsSeeded(t, pool, askedInTesting)
	})

	t.Run("the conflict notice at b's agent's launch", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := otherRoleIssue(t, pool, phase.Implementing, nil)

		applyRefusingNothing(t, pool, engine, intake.ClaimReady{Issue: "LEGION-208", Role: claim.RoleImplementer, Launch: 2})

		if got, want := conflictDeliveries(t, pool), []record.ConflictDelivery{b45Notice(2)}; !reflect.DeepEqual(got, want) {
			t.Fatalf("after the implementer's ready of launch 2 the conflict notices are %+v, want %+v", got, want)
		}
	})

	t.Run("the fence of b's queued notice", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := otherRoleIssue(t, pool, phase.Implementing, nil)

		applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
			_, pr, err := ConflictNoticeAt(ctx, engine.store, tx, "LEGION-208", b45Notice(2), agentClaim(t, "LEGION-208", "implementer"))
			if err == nil && (pr == nil || pr.Number != 45 || pr.HeadSHA != ownTaskHeadB) {
				t.Errorf("the fence of b's notice answers the pull request %+v, want b's #45 at %s", pr, ownTaskHeadB)
			}
			return err
		})
	})

	t.Run("the end of b's notice's delivery", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := otherRoleIssue(t, pool, phase.Implementing, nil)

		applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
			return ConflictNoticeEnded(ctx, engine.store, tx, "LEGION-208", b45Notice(2), agentClaim(t, "LEGION-208", "implementer"), true, 2, 0,
				engine.now())
		})

		if got := ownTaskPullRequest(t, pool, "b").ConflictNotice; got == nil || !got.Delivered || got.SentLaunch != 2 {
			t.Fatalf("b's #45 after its notice's delivery at launch 2 holds the notice %+v, want it delivered at launch 2", got)
		}
		if got, want := ownTaskPullRequest(t, pool, "a").ConflictNotice, otherRoleNotice(t, phase.Implementing, ownTaskHeadA); got == nil || *got != want {
			t.Fatalf("a's #42 after b's notice's delivery holds the notice %+v, want %+v as seeded", got, want)
		}
	})
}

// An operator's retry of the reviewer starts it with the pull request of its own task. Task a
// runs its implementer on the issue's branch (#42), b runs its reviewer on its own branch (#45),
// and c waits for both. Retry b's open entry with no stored work text, so the ordinary retry
// must compose the work from b's actual pull request without moving a or b.
//
// The fault it catches is a retry whose task is composed from the issue's pull request (its
// control: scopePullRequest reading the pull request on the issue's own branch, under which the
// reviewer is told a's #42).
func TestARetryOfATaskOfAnotherRoleIsToldItsOwnPullRequest(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"reviewer"}, agents: []claim.Agent{"reviewer"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"tester"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
	seedRecord(t, pool, func(tx pgx.Tx) error {
		for _, task := range []string{"b", "a"} {
			if _, err := record.NewStore().AssignTaskBranch(t.Context(), tx, storedTaskID(t, tx, record.NewStore(), root.Key, root.Generation, task)); err != nil {
				return err
			}
		}
		return nil
	})
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: 45,
		Branch: "legion/LEGION-208.b", HeadSHA: "head-b", Failing: []string{}})
	token := agentClaim(t, root.Key, "reviewer")
	seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleReviewer, Claim: token, StepTask: "b", StepPlace: 1})
	seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{Task: "b", Kind: record.PlaceStep, Place: 1}, token,
		record.RunEntry{Entry: 1}, stepClock, true)
	standAsRows(t, pool, root.Key)
	apply := applyFacts(t, pool, engine)

	beforeA, beforeB := keptOf(t, pool, engine, "a"), keptOf(t, pool, engine, "b")
	if beforeA.state != record.TaskRunning || beforeB.state != record.TaskRunning || beforeB.entry != 1 {
		t.Fatalf("premise: a = %+v and b = %+v, want both running with b on entry 1", beforeA, beforeB)
	}
	mustTake(t, "the operator's retry of b's reviewer", apply("retry-b",
		intake.RestartPhase{Issue: root.Key, Role: claim.RoleReviewer, Claim: token}))

	if a, b := keptOf(t, pool, engine, "a"), keptOf(t, pool, engine, "b"); !reflect.DeepEqual(a, beforeA) || !reflect.DeepEqual(b, beforeB) {
		t.Fatalf("the retry changed the tasks: a = %+v, want %+v; b = %+v, want %+v", a, beforeA, b, beforeB)
	}
	retries := startsIn(t, pool, root.Key, claim.RoleReviewer, phase.Reviewing)
	if len(retries) != 1 || retries[0].Entry != 1 || !retriedBy(t, retries, root.Key, "reviewer", "45") ||
		strings.Contains(retries[0].Task, "sjawhar/legion#42") {
		t.Fatalf("the reviewer's starts of %s in reviewing = %+v, want b's entry 1 re-sent, naming its pull request #45 and not #42", root.Key, retries)
	}
	assertStartOf(t, retries[0], "b")
}
