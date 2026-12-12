package workflow

import (
	"maps"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// assertBasesMovedByNumber fails unless the commit each recorded pull request's base was last
// pushed to is the one want names it, by its number: the pull requests of one issue's tasks share
// the issue, so the number tells them apart.
func assertBasesMovedByNumber(t *testing.T, pool *pgxpool.Pool, want map[int]string) {
	t.Helper()
	rows, err := pool.Query(t.Context(), "select number, base_moved from pull_requests order by number")
	if err != nil {
		t.Fatalf("read the moved bases: %v", err)
	}
	defer rows.Close()
	got := map[int]string{}
	for rows.Next() {
		var number int
		var moved string
		if err := rows.Scan(&number, &moved); err != nil {
			t.Fatalf("read the moved bases: %v", err)
		}
		got[number] = moved
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the moved bases: %v", err)
	}
	if !maps.Equal(got, want) {
		t.Fatalf("moved bases = %v, want %v", got, want)
	}
}

// assertPushRecorded fails unless pull request number of key records the push that left its branch
// at after.
func assertPushRecorded(t *testing.T, pool *pgxpool.Pool, key string, number int, after string) {
	t.Helper()
	pushes := pullRequestsOf(t, pool, key)[number].Pushes
	if !slices.ContainsFunc(pushes, func(push record.ClassifiedPush) bool { return push.SHA == after }) {
		t.Fatalf("pull request #%d records the pushes %+v, want the push to %s among them", number, pushes, after)
	}
}

// A push on a task's branch is also a push on the base of each pull request based on that branch.
// Task c needs b and z needs c, so z is the task that merges and c's pull request, #45 on
// legion/LEGION-208.c, is based on b's branch, legion/LEGION-208.b. b is done and keeps its pull
// request #44 open against main; c stands at its tester's step. A push on b's branch records the
// commit it left that branch at on #45 (record.PullRequest.BaseMoved), asks once for GitHub's merge
// state of the issue, since c stands in testing, and is recorded on b's own pull request, as each
// push on a pull request's branch is. A push on c's branch, on which no pull request is based,
// marks no base and asks for no read. No task moves and nothing is queued.
//
// The fault it catches is a pull request whose base moved and whose merge state the daemon still
// reads as clean: a push on a task's branch decodes as the push of that branch's own pull request
// (intake's decodePush: the branch is an issue's), never as a base push. Its control: the push's
// handling without the base push, where #45's base stays unmarked and no read is asked.
func TestAPushOnTheBranchOfANeedMovesTheBaseOfItsDependent(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := stepEngine(nil)
	var asked []PullRequestKey
	engine.cfg.ReadBaseMergeStates = func(_, _ string, reads []BaseRead) {
		for _, read := range reads {
			asked = append(asked, read.PullRequestKey)
		}
	}
	root := stepRoot(t, pool, phase.Testing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"implementer", "tester"}, agents: []claim.Agent{"implementer-2", "tester"}, needs: []string{"b"},
			state: record.TaskRunning, place: stepPlace(2)},
		planTask{id: "z", steps: []string{"reviewer"}, agents: []claim.Agent{"reviewer"}, needs: []string{"c"}, state: record.TaskWaiting})
	for _, pr := range []struct {
		task   string
		number int
		base   string
	}{{"b", 44, "main"}, {"c", 45, "legion/LEGION-208.b"}} {
		branch := "legion/" + root.Key + "." + pr.task
		seedTaskBranch(t, pool, root.Key, pr.task, branch)
		seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: pr.number,
			Branch: branch, Base: pr.base, HeadSHA: "head-" + pr.task, Failing: []string{}})
	}
	apply := applyFacts(t, pool, engine)

	mustTake(t, "the push on b's branch", apply("push-b", intake.Push{Repo: "sjawhar/legion", Branch: "legion/LEGION-208.b",
		Before: "head-b", After: "b-moved", Pusher: "a-writer", Sender: "a-writer"}))
	assertBasesMovedByNumber(t, pool, map[int]string{42: "", 44: "", 45: "b-moved"})
	assertPushRecorded(t, pool, root.Key, 44, "b-moved")
	if want := []PullRequestKey{{Repo: "sjawhar/legion", Number: 45}}; !slices.Equal(asked, want) {
		t.Fatalf("the merge state reads asked = %v after the push on b's branch, want %v", asked, want)
	}

	mustTake(t, "the push on c's branch", apply("push-c", intake.Push{Repo: "sjawhar/legion", Branch: "legion/LEGION-208.c",
		Before: "head-c", After: "c-moved", Pusher: "a-writer", Sender: "a-writer"}))
	assertBasesMovedByNumber(t, pool, map[int]string{42: "", 44: "", 45: "b-moved"})
	assertPushRecorded(t, pool, root.Key, 45, "c-moved")
	if want := []PullRequestKey{{Repo: "sjawhar/legion", Number: 45}}; !slices.Equal(asked, want) {
		t.Fatalf("the merge state reads asked = %v after the push on c's branch, want %v", asked, want)
	}

	tasks := tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "b", record.TaskDone, stepPlace(1))
	assertTask(t, tasks, "c", record.TaskRunning, stepPlace(2))
	assertTask(t, tasks, "z", record.TaskWaiting, record.TaskPlace{})
	assertOutboxKinds(t, pool, []string{})
}
