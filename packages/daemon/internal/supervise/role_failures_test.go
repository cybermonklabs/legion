package supervise

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

func roleFailureHarness(t *testing.T, c Claim) (*harness, *[]RoleFailure) {
	t.Helper()
	h := newBareHarness(t)
	var got []RoleFailure
	h.deps.RoleFailed = func(f RoleFailure) {
		stored := h.store.load(f.Claim.Token)
		if stored.Budgets.LaunchFailures != f.Claim.Budgets.LaunchFailures || stored.Budgets.Deaths != f.Claim.Budgets.Deaths {
			t.Errorf("handed on the %s of launch %d while the store holds %+v, want %+v: the record follows the claim's write",
				f.Kind, f.Launch, stored.Budgets, f.Claim.Budgets)
		}
		got = append(got, f)
	}
	h.token = c.Token
	if _, err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	return h, &got
}

type wantedFailure struct {
	kind   RoleFailureKind
	cause  FailureCause
	launch uint64
}

func failuresOf(got []RoleFailure) []wantedFailure {
	var out []wantedFailure
	for _, f := range got {
		out = append(out, wantedFailure{f.Kind, f.Cause, f.Launch})
	}
	return out
}

// A process that was ready and dies with its task open is one lost process of its launch. The relaunch
// that follows charges a launch failure, but it is the same end, so the record holds no failed start for
// that launch. The next launch dies before it is ready: one failed start of the next launch, caused by
// its death. Each reaches the record once, after the write that counted it, on the claim's own issue.
func TestAProcessLostAfterReadyIsNotAFailedStartAndADeathBeforeReadyIs(t *testing.T) {
	t.Parallel()
	h, got := roleFailureHarness(t, queuedClaim())
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "the task"})
	h.must(StreamTurnStart{Claim: testToken})
	lost := h.generation()
	h.observe(runtime.Gone)
	h.wantState(StateLaunching)
	failed := h.generation()
	h.observe(runtime.Gone)
	h.wantBudgets(Budgets{LaunchFailures: 2, Deaths: 1})

	want := []wantedFailure{{RoleProcessLost, CauseDied, lost}, {RoleStartFailed, CauseDied, failed}}
	if have := failuresOf(*got); len(have) != len(want) || have[0] != want[0] || have[1] != want[1] {
		t.Fatalf("the record got %+v, want %+v: one lost process of the ready launch and one failed start of the next", have, want)
	}
	for _, f := range *got {
		if f.Claim.Issue != "LEGION-209" || f.Claim.Role != queuedClaim().Role {
			t.Errorf("the %s names %s's %s, want the claim's own issue and role", f.Kind, f.Claim.Issue, f.Claim.Role)
		}
	}
}

// A spawn the runtime refuses is a failed start of its launch, with the runtime's words as its detail.
// Each try is its own launch, so three refusals are three records, and none is a lost process.
func TestEachRefusedSpawnIsAFailedStartOfItsOwnLaunch(t *testing.T) {
	t.Parallel()
	h, got := roleFailureHarness(t, queuedClaim())
	h.rt.ScriptSpawn(fake.SpawnResult{Err: errBoom}, fake.SpawnResult{Err: errBoom}, fake.SpawnResult{Err: errBoom})
	_ = h.handle(RequestSpawn{Claim: testToken})
	h.wantState(StateExhausted)

	have := failuresOf(*got)
	if len(have) != 3 {
		t.Fatalf("the record got %+v, want three failed starts", have)
	}
	for i, f := range *got {
		if f.Kind != RoleStartFailed || f.Cause != CauseLaunchRefused || !strings.Contains(f.Detail, errBoom.Error()) {
			t.Errorf("record %d is %s caused by %s with detail %q, want a failed start the runtime refused, naming its words",
				i, f.Kind, f.Cause, f.Detail)
		}
		if i > 0 && f.Launch <= (*got)[i-1].Launch {
			t.Errorf("record %d names launch %d after launch %d, want each try its own launch", i, f.Launch, (*got)[i-1].Launch)
		}
	}
}

// A lost process of a task of another issue's task graph names that issue beside the task's key, so
// the record of the claim's issue tells it from a task of the claim's own graph with the same key. A
// task of the claim's own issue names no other issue.
func TestALostProcessOfAnOutsideTaskNamesTheIssueThatHoldsTheTask(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, owner, want string
	}{
		{"a task of another issue", "ACME-1", "ACME-1"},
		{"a task of the claim's own issue", "LEGION-209", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			h, got := roleFailureHarness(t, queuedClaim())
			h.reach(StateReady)
			key := test.owner + "/plan-md#produce@1"
			h.must(RequestDeliver{Claim: testToken, ID: "binding-1", Task: "the task", PlanTask: key,
				TaskLaunch: &claim.TaskLaunch{Issue: test.owner, Task: key, Attempt: "attempt-1", Launch: 1}})
			h.must(StreamTurnStart{Claim: testToken, DeliveryID: "binding-1"})
			h.observe(runtime.Gone)
			if len(*got) == 0 {
				t.Fatal("the lost process reached no record")
			}
			if lost := (*got)[0]; lost.Kind != RoleProcessLost || lost.Task != key || lost.TaskIssue != test.want {
				t.Errorf("the record got the %s of task %q of issue %q, want the process_lost of task %q of issue %q",
					lost.Kind, lost.Task, lost.TaskIssue, key, test.want)
			}
		})
	}
}
