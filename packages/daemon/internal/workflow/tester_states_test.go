package workflow

import (
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// joinedTesterCompletes is the tester's completion of key's joined testing at headOne with no
// verdict and no check state applied, its record's serial 0, so the states the daemon holds at
// headOne alone decide its step.
func joinedTesterCompletes(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) {
	t.Helper()
	applyRefusingNothing(t, pool, engine, intake.HandoffComplete{Generation: 1, Issue: key, Role: claim.RoleTester,
		Claim: claim.Token(treeRoleToken(t, key, claim.RoleTester)), Commit: headOne, Summary: "tested",
		HandoffRecord: "test-1", HandoffVersion: 1, StatesSerial: new(int64(0))})
}

// joinWaitsOnTheTester fails unless key's join stands in testing after its tester completed with
// no state held at headOne and its reviewer approved headOne: the reviewer's step is reported to
// the join and the tester's is not, nothing started or was told the acceptance, and the architect
// was told the tester's move waits for the states at headOne.
func joinWaitsOnTheTester(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) {
	t.Helper()
	if got := issueOf(t, pool, engine, key); got.Phase != phase.Testing {
		t.Fatalf("%s with no state of its tester's head stands in %s, want testing", key, got.Phase)
	}
	if reported := taskOf(t, pool, engine, key).JoinReported; !slices.Equal(reported, []int{4}) {
		t.Fatalf("the join took the reports of steps %v, want the reviewer's alone, step 4", reported)
	}
	if starts := roleStartsOf(t, pool, key, claim.RoleImplementer); len(starts) != 0 {
		t.Fatalf("the waiting join started the implementer: %+v", starts)
	}
	if notices := noticesOf(t, pool, key, record.OwnerStepNotice); len(notices) != 0 {
		t.Fatalf("the waiting join told the acceptance: %+v", notices)
	}
	var waits []record.Notice
	for _, notice := range noticesOf(t, pool, key, "phase-finished") {
		if notice.Role == claim.RoleTester {
			waits = append(waits, notice)
		}
	}
	if len(waits) != 1 || waits[0].Head != headOne || waits[0].WaitsFor != waitsForSet || len(waits[0].Failing) != 0 {
		t.Fatalf("the tester's notices = %+v, want one wait for the set at %s", waits, headOne)
	}
}

// A joined tester completes with no verdict and no state held at the head it tested: its step
// waits, the reviewer's approval of that head moves nothing, and the join keeps waiting. A state
// event of another head moves nothing either.
func TestAJoinedTesterWaitsForItsHeldStates(t *testing.T) {
	t.Parallel()
	pool, engine, root := joinRoot(t)
	implementerPasses(t, pool, engine, root.Key, headOne, "implement-1")
	joinedTesterCompletes(t, pool, engine, root.Key)
	reviewerDecides(t, pool, engine, "approved", headOne, "read the head")
	joinWaitsOnTheTester(t, pool, engine, root.Key)

	testedAs(t, pool, engine, root.Key, headTwo, true)
	joinWaitsOnTheTester(t, pool, engine, root.Key)
}

// The state event that passes the tester's head after both steps of the join reported moves the
// join on to the owner's acceptance, whose task names the approved head and no failing check.
func TestAJoinedTesterPassesOnTheStatesItsHeadIsHeldAt(t *testing.T) {
	t.Parallel()
	pool, engine, root := joinRoot(t)
	implementerPasses(t, pool, engine, root.Key, headOne, "implement-1")
	joinedTesterCompletes(t, pool, engine, root.Key)
	reviewerDecides(t, pool, engine, "approved", headOne, "read the head")
	joinWaitsOnTheTester(t, pool, engine, root.Key)

	testedAs(t, pool, engine, root.Key, headOne, true)

	if got := issueOf(t, pool, engine, root.Key); got.Phase != phase.Accepting {
		t.Fatalf("%s after its tester's head passed stands in %s, want accepting", root.Key, got.Phase)
	}
	notices := noticesOf(t, pool, root.Key, record.OwnerStepNotice)
	want := reviewerVerdictLabel + ": approved at head " + headOne + "."
	if len(notices) != 1 || !strings.Contains(notices[0].Reason, want) || strings.Contains(notices[0].Reason, testerFailing) {
		t.Fatalf("the acceptance notices = %+v, want one holding %q and no failing check %q", notices, want, testerFailing)
	}
}

// The state event that fails the tester's head after both steps of the join reported returns the
// work once to the implementer, whose task names the check that does not pass beside the review's
// approval; the return counts no review round, and the architect is told the tester's end with
// the failing check at the head it tested.
func TestAJoinedTesterFailsOnTheStatesItsHeadIsHeldAt(t *testing.T) {
	t.Parallel()
	pool, engine, root := joinRoot(t)
	implementerPasses(t, pool, engine, root.Key, headOne, "implement-1")
	joinedTesterCompletes(t, pool, engine, root.Key)
	reviewerDecides(t, pool, engine, "approved", headOne, "read the head")
	joinWaitsOnTheTester(t, pool, engine, root.Key)

	testedAs(t, pool, engine, root.Key, headOne, false)

	if got := issueOf(t, pool, engine, root.Key); got.Phase != phase.Implementing {
		t.Fatalf("%s after its tester's head failed stands in %s, want implementing", root.Key, got.Phase)
	}
	starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer)
	if len(starts) != 1 {
		t.Fatalf("the implementer's starts after the fail = %+v, want one return", starts)
	}
	for _, want := range []string{testerFailing, reviewerVerdictLabel + ": approved at head " + headOne + "."} {
		if !strings.Contains(starts[0].Task, want) {
			t.Fatalf("the returned task = %q, want it to hold %q", starts[0].Task, want)
		}
	}
	if counts := taskOf(t, pool, engine, root.Key).Counts; counts.Rounds != 0 || counts.Pass != 1 {
		t.Fatalf("the counts after the return = %+v, want one pass and no review round", counts)
	}
	var ends []record.Notice
	for _, notice := range noticesOf(t, pool, root.Key, "phase-finished") {
		if notice.Role == claim.RoleTester && notice.WaitsFor == "" {
			ends = append(ends, notice)
		}
	}
	if want := []record.FailingCheck{failingOf("k1", "no", "fail")}; len(ends) != 1 || ends[0].Head != headOne || !slices.Equal(ends[0].Failing, want) {
		t.Fatalf("the tester's end notices = %+v, want one naming %+v at %s", ends, want, headOne)
	}
}

// testerFixture is task c's tester attesting the passed implementation inputs a and b.
func testerFixture(t *testing.T) *attestationFixture {
	t.Helper()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"impl-b"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"test-c"}, needs: []string{"a", "b"}, state: record.TaskRunning, place: stepPlace(1)})
	deliverStart(t, f.pool, f.issue.Key, "c", claim.RoleTester)
	return f
}

// testerVerdicts is the verdict of c's tester's attestation of each of a and b at step 1, "" for
// an input it holds none of.
func testerVerdicts(t *testing.T, f *attestationFixture) map[string]string {
	t.Helper()
	var evidence []record.Attestation
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		var err error
		evidence, err = record.NewStore().Attestations(t.Context(), tx, f.issue.Key, 1)
		return err
	})
	verdicts := map[string]string{}
	for _, id := range []string{"a", "b"} {
		a, _ := evidenceOf(evidence, id, "c", 1)
		verdicts[id] = a.Verdict
	}
	return verdicts
}

// A tester's completion naming input a failed writes no attestation, and the check state that
// fails the head it tested writes a fail of a and a pass of b, the input it did not name.
func TestATestersFailedTasksFailOnlyWhenTheChecksFail(t *testing.T) {
	t.Parallel()
	f := testerFixture(t)
	fact := completedBy(t, f.issue.Key, claim.RoleTester, "test-c", "c", "")
	fact.Commit, fact.HandoffRecord, fact.FailedTasks = f.heads["c"], "failed-a", []string{"a"}
	fact.Entry = taskRoleRun(t, f.pool, f.engine, f.issue.Key, "c", claim.RoleTester).Entry.Entry
	mustTake(t, "C naming A failed with no state held", applyFactsRaw(t, f.pool, f.engine)("failed-a", fact))
	if got := testerVerdicts(t, f); got["a"] != "" || got["b"] != "" {
		t.Fatalf("the tester's completion alone wrote the attestations %v, want none before the states decide", got)
	}
	testedAs(t, f.pool, f.engine, f.issue.Key, fact.Commit, false)
	if got := testerVerdicts(t, f); got["a"] != "fail" || got["b"] != "pass" {
		t.Fatalf("after the failing state the tester's attestations are %v, want a fail and b pass", got)
	}
}

// The check state that passes the head a tester tested writes a pass of every input, a included,
// though its completion named a failed.
func TestATestersFailedTasksAreIgnoredWhenTheChecksPass(t *testing.T) {
	t.Parallel()
	f := testerFixture(t)
	mustTake(t, "C naming A failed on a passing state", f.complete("c", claim.RoleTester, "test-c", "pass", "failed-a", "a"))
	if got := testerVerdicts(t, f); got["a"] != "pass" || got["b"] != "pass" {
		t.Fatalf("after the passing state the tester's attestations are %v, want a and b pass", got)
	}
}
