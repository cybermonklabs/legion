package fake

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

func spec(token claim.Token) runtime.SpawnSpec {
	return runtime.SpawnSpec{
		Claim:      token,
		Project:    "omp",
		Tree:       "LEGION-208",
		Issue:      "LEGION-208",
		Role:       claim.RoleTester,
		Generation: 3,
		BootToken:  "boot-1",
	}
}

// The reason to record is that most of what the supervisor does to a runtime returns nothing: a
// suspend, a release, an orphan reconciliation are all "it happened, with these arguments, in this
// order" and nothing else.
func TestRuntimeRecordsEveryCallInOrderWithItsArguments(t *testing.T) {
	ctx := context.Background()
	fake := NewRuntime()
	const suspended claim.Token = "legion-omp-LEGION-208-planner"

	locator, err := fake.Spawn(ctx, spec("legion-omp-LEGION-208-tester"))
	if err != nil {
		t.Fatalf("spawn: %v", err)
	}
	if _, err := fake.Resume(ctx, &locator, spec("legion-omp-LEGION-208-tester")); err != nil {
		t.Fatalf("resume: %v", err)
	}
	if err := fake.Suspend(ctx, locator); err != nil {
		t.Fatalf("suspend: %v", err)
	}
	if err := fake.Release(ctx, runtime.Known{Claim: locator.Claim, Locator: &locator}); err != nil {
		t.Fatalf("release: %v", err)
	}
	if err := fake.Release(ctx, runtime.Known{Claim: suspended}); err != nil {
		t.Fatalf("release with no locator: %v", err)
	}
	if _, err := fake.Probe(ctx, locator); err != nil {
		t.Fatalf("probe: %v", err)
	}
	known := []runtime.Known{{Claim: locator.Claim, Locator: &locator}, {Claim: suspended}}
	if err := fake.ReconcileOrphans(ctx, known, time.Minute); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	identity := runtime.GitIdentity{Name: "Legion", Email: "legion@example.com"}
	if _, err := fake.AdoptWorkingCopy(ctx, locator, identity, runtime.Adoption{Branch: "legion/LEGION-208.d"}); err != nil {
		t.Fatalf("adopt: %v", err)
	}

	wantMethods := []string{
		"Spawn", "Resume", "Suspend", "Release", "Release", "Probe", "ReconcileOrphans", "AdoptWorkingCopy",
	}
	got := fake.Methods()
	if len(got) != len(wantMethods) {
		t.Fatalf("methods: got %v, want %v", got, wantMethods)
	}
	for i, method := range wantMethods {
		if got[i] != method {
			t.Fatalf("methods: got %v, want %v", got, wantMethods)
		}
	}

	calls := fake.Calls()
	if calls[0].Spec.Claim != "legion-omp-LEGION-208-tester" || calls[0].Spec.Role != claim.RoleTester {
		t.Errorf("spawn call recorded %+v", calls[0].Spec)
	}
	if calls[1].Previous == nil || *calls[1].Previous != locator {
		t.Errorf("resume recorded previous %+v, want %+v", calls[1].Previous, locator)
	}
	if calls[2].Locator != locator {
		t.Errorf("suspend recorded locator %+v, want %+v", calls[2].Locator, locator)
	}
	if released := calls[3].Released; released.Claim != locator.Claim || released.Locator == nil || *released.Locator != locator {
		t.Errorf("release recorded %+v, want %s at %+v", released, locator.Claim, locator)
	}
	if released := calls[4].Released; released.Claim != suspended || released.Locator != nil {
		t.Errorf("release with no locator recorded %+v, want %s with no locator", released, suspended)
	}
	if len(calls[6].Known) != 2 || calls[6].Known[0].Claim != locator.Claim || *calls[6].Known[0].Locator != locator ||
		calls[6].Known[1].Claim != suspended || calls[6].Known[1].Locator != nil {
		t.Errorf("reconcile recorded known %+v", calls[6].Known)
	}
	if calls[7].Identity != identity || calls[7].Branch != "legion/LEGION-208.d" {
		t.Errorf("adopt recorded identity %+v and branch %q, want %+v and legion/LEGION-208.d", calls[7].Identity, calls[7].Branch, identity)
	}
	if of := fake.CallsOf("Release"); len(of) != 2 || of[1].Released.Claim != suspended {
		t.Errorf("CallsOf(Release): %+v", of)
	}
}

// An adoption names a fix's commit, the fix's own branch and the task's move beside the identity,
// and the fake records each member with the call. It answers as the shim of this release does,
// echoing each commit it was asked: the fix's working copy (FixDir) for a fix's commit, which the
// fix's own branch only rides with, so a branch alone is echoed nothing, and the commit it moved to
// for a move. The runtime, told to answer as a shim built before those members, answers ok with
// neither echo, which is what the daemon reads as a pod its update round must replace; a
// connection answers as the shim of this release alone.
func TestAnAdoptionRecordsItsFixAndMoveAndEchoesThem(t *testing.T) {
	ctx := context.Background()
	identity := runtime.GitIdentity{Name: "Legion", Email: "legion@example.com"}
	const fixFrom, moveTo = "c0de000000000000000000000000000000000001", "c0de000000000000000000000000000000000002"
	const fixBranch = "legion-beside/LEGION-208/1/default/fix-1/implementer"
	for _, tc := range []struct {
		name     string
		older    bool
		adoption runtime.Adoption
		want     runtime.Adopted
	}{
		{name: "a fix's commit and a move", adoption: runtime.Adoption{FixFrom: fixFrom, MoveTo: moveTo},
			want: runtime.Adopted{FixDir: FixDir, MovedTo: moveTo}},
		{name: "a move alone", adoption: runtime.Adoption{MoveTo: moveTo}, want: runtime.Adopted{MovedTo: moveTo}},
		{name: "neither", adoption: runtime.Adoption{}},
		{name: "a fix's commit and a move to an older shim", older: true, adoption: runtime.Adoption{FixFrom: fixFrom, MoveTo: moveTo}},
		{name: "a fix's commit and its own branch", adoption: runtime.Adoption{FixFrom: fixFrom, FixBranch: fixBranch},
			want: runtime.Adopted{FixDir: FixDir}},
		{name: "a fix's commit and its own branch to an older shim", older: true, adoption: runtime.Adoption{FixFrom: fixFrom, FixBranch: fixBranch}},
		{name: "a fix's branch alone", adoption: runtime.Adoption{FixBranch: fixBranch}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := NewRuntime()
			locator, err := fake.Spawn(ctx, spec("legion-omp-LEGION-208-implementer"))
			if err != nil {
				t.Fatalf("spawn: %v", err)
			}
			fake.AnswerAdoptionsAsAnOlderShim(tc.older)
			adopted, err := fake.AdoptWorkingCopy(ctx, locator, identity, tc.adoption)
			if err != nil || adopted != tc.want {
				t.Fatalf("AdoptWorkingCopy = %+v, %v; want %+v", adopted, err, tc.want)
			}
			calls := fake.CallsOf("AdoptWorkingCopy")
			if len(calls) != 1 || calls[0].Adoption != tc.adoption || calls[0].Identity != identity || calls[0].Locator != locator {
				t.Fatalf("AdoptWorkingCopy recorded %+v, want one call of %+v under %v at %+v", calls, tc.adoption, identity, locator)
			}

			if tc.older {
				return
			}
			conn := NewConn()
			adopted, err = conn.AdoptWorkingCopy(ctx, identity, tc.adoption, time.Minute)
			if err != nil || adopted != tc.want {
				t.Fatalf("the connection's AdoptWorkingCopy = %+v, %v; want %+v", adopted, err, tc.want)
			}
			want := Adoption{Identity: identity, Timeout: time.Minute, FixFrom: tc.adoption.FixFrom, MoveTo: tc.adoption.MoveTo, FixBranch: tc.adoption.FixBranch}
			if adoptions := conn.Adoptions(); len(adoptions) != 1 || adoptions[0] != want {
				t.Fatalf("the connection recorded %+v, want %+v", adoptions, want)
			}
		})
	}

	t.Run("a scripted failure answers no echo", func(t *testing.T) {
		fake := NewRuntime()
		locator, err := fake.Spawn(ctx, spec("legion-omp-LEGION-208-implementer"))
		if err != nil {
			t.Fatalf("spawn: %v", err)
		}
		refused := errors.New("the shim refused")
		fake.FailAdoptWorkingCopy(refused)
		if adopted, err := fake.AdoptWorkingCopy(ctx, locator, identity, runtime.Adoption{FixFrom: fixFrom}); !errors.Is(err, refused) || adopted != (runtime.Adopted{}) {
			t.Fatalf("AdoptWorkingCopy = %+v, %v; want no echo and the scripted failure", adopted, err)
		}
	})
}

// A locator the fake mints is a locator the daemon could have stored: the supervisor validates
// what it reads back, so a fake that handed out an unvalidatable one would make every test that
// round-trips a claim through the store fail for a reason no production code has.
func TestSpawnAnswersTheScriptAndOtherwiseMintsALocatorThatValidates(t *testing.T) {
	ctx := context.Background()
	fake := NewRuntime()
	scripted := runtime.Locator{
		Runtime:     runtime.RuntimeSandbox,
		Claim:       "legion-omp-LEGION-208-tester",
		Incarnation: "pod-uid/1",
		Sandbox: &runtime.SandboxLocator{
			Namespace: "legion", Name: "legion-omp-legion-208", PodUID: "pod-uid", Container: "roles", Generation: 1,
		},
	}
	refusal := errors.New("no pane could be opened")
	fake.ScriptSpawn(SpawnResult{Locator: scripted}, SpawnResult{Err: refusal})

	first, err := fake.Spawn(ctx, spec("legion-omp-LEGION-208-tester"))
	if err != nil {
		t.Fatalf("spawn: %v", err)
	}
	if first != scripted {
		t.Fatalf("spawn: got %+v, want the scripted %+v", first, scripted)
	}
	if _, err := fake.Spawn(ctx, spec("legion-omp-LEGION-208-tester")); !errors.Is(err, refusal) {
		t.Fatalf("spawn: got %v, want %v", err, refusal)
	}

	minted, err := fake.Spawn(ctx, spec("legion-omp-LEGION-208-planner"))
	if err != nil {
		t.Fatalf("spawn: %v", err)
	}
	if err := minted.Validate(); err != nil {
		t.Fatalf("the minted locator does not validate: %v", err)
	}
	if minted.Claim != "legion-omp-LEGION-208-planner" {
		t.Fatalf("minted locator is on claim %q", minted.Claim)
	}
}

// Resuming is the same agent in a new process, so the incarnation has to move: a fake that
// handed back the old one would let a test pass while the fences it is testing are broken.
func TestResumeMintsANewIncarnationForTheSameClaim(t *testing.T) {
	ctx := context.Background()
	fake := NewRuntime()
	before, err := fake.Spawn(ctx, spec("legion-omp-LEGION-208-tester"))
	if err != nil {
		t.Fatalf("spawn: %v", err)
	}
	after, err := fake.Resume(ctx, &before, spec("legion-omp-LEGION-208-tester"))
	if err != nil {
		t.Fatalf("resume: %v", err)
	}
	if after.Claim != before.Claim {
		t.Fatalf("resume moved the claim: %q -> %q", before.Claim, after.Claim)
	}
	if after.Incarnation == before.Incarnation {
		t.Fatalf("resume kept the incarnation %q", after.Incarnation)
	}
	if err := after.Validate(); err != nil {
		t.Fatalf("the resumed locator does not validate: %v", err)
	}
}

func TestTheSweepPlaysScriptedObservationsInOrderAndClosesWithItsContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	fake := NewRuntime()
	locator, err := fake.Spawn(ctx, spec("legion-omp-LEGION-208-tester"))
	if err != nil {
		t.Fatalf("spawn: %v", err)
	}
	// Scripted before the sweep exists: a supervisor's first observation can land before it has
	// started pumping.
	fake.Emit(runtime.Observation{Locator: locator, Kind: runtime.Alive})

	sweep, err := fake.Observe(ctx)
	if err != nil {
		t.Fatalf("observe: %v", err)
	}
	// And after: the sweep is a live source, not a replay of a fixed list.
	fake.Emit(
		runtime.Observation{Locator: locator, Kind: runtime.Uncertain, Detail: "listing-failed"},
		runtime.Observation{Locator: locator, Kind: runtime.Gone},
	)

	for _, want := range []runtime.ObservationKind{runtime.Alive, runtime.Uncertain, runtime.Gone} {
		select {
		case observation, open := <-sweep:
			if !open {
				t.Fatalf("the sweep closed before %q", want)
			}
			if observation.Kind != want {
				t.Fatalf("observation: got %q, want %q", observation.Kind, want)
			}
			if observation.Locator != locator {
				t.Fatalf("observation is about %+v, want %+v", observation.Locator, locator)
			}
			if observation.At.IsZero() {
				t.Fatalf("observation %q carries no time", want)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("the sweep never played %q", want)
		}
	}

	cancel()
	select {
	case _, open := <-sweep:
		if open {
			t.Fatalf("the sweep sent an observation after its context ended")
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("the sweep did not close when its context ended")
	}
}

// `Uncertain` is a verdict and an error is the runtime failing to answer at all; a double that
// could not produce both separately could not test the difference.
func TestProbeAnswersTheScriptedVerdictOrTheScriptedFailure(t *testing.T) {
	ctx := context.Background()
	fake := NewRuntime()
	locator, err := fake.Spawn(ctx, spec("legion-omp-LEGION-208-tester"))
	if err != nil {
		t.Fatalf("spawn: %v", err)
	}
	broken := errors.New("the tmux server socket is unreadable")
	fake.ScriptProbe(
		ProbeResult{Kind: runtime.Uncertain, Detail: "listing-failed"},
		ProbeResult{Kind: runtime.NotRecordedProcess},
		ProbeResult{Err: broken},
	)

	uncertain, err := fake.Probe(ctx, locator)
	if err != nil {
		t.Fatalf("probe: %v", err)
	}
	if uncertain.Kind != runtime.Uncertain || uncertain.Detail != "listing-failed" {
		t.Fatalf("probe: got %+v", uncertain)
	}
	if uncertain.Locator != locator {
		t.Fatalf("probe answered about %+v, want %+v", uncertain.Locator, locator)
	}
	notRecorded, err := fake.Probe(ctx, locator)
	if err != nil || notRecorded.Kind != runtime.NotRecordedProcess {
		t.Fatalf("probe: got %+v, %v", notRecorded, err)
	}
	if _, err := fake.Probe(ctx, locator); !errors.Is(err, broken) {
		t.Fatalf("probe: got %v, want %v", err, broken)
	}
	// Unscripted, a process the fake spawned is alive: the uninteresting case stays quiet.
	alive, err := fake.Probe(ctx, locator)
	if err != nil || alive.Kind != runtime.Alive {
		t.Fatalf("probe: got %+v, %v", alive, err)
	}
}

// A probe scripted for one claim answers a probe of that claim alone, before the shared script. So
// a test that ends one claim's process hands its answer to no other claim's probe.
func TestAProbeScriptedForOneClaimAnswersThatClaimAlone(t *testing.T) {
	ctx := context.Background()
	fake := NewRuntime()
	ended, err := fake.Spawn(ctx, spec("legion-omp-LEGION-208-tester"))
	if err != nil {
		t.Fatalf("spawn: %v", err)
	}
	other, err := fake.Spawn(ctx, spec("legion-omp-LEGION-208-reviewer"))
	if err != nil {
		t.Fatalf("spawn: %v", err)
	}
	fake.ScriptProbeOf(ended.Claim, ProbeResult{Kind: runtime.Gone})
	fake.ScriptProbe(ProbeResult{Kind: runtime.Uncertain})
	if got, err := fake.Probe(ctx, other); err != nil || got.Kind != runtime.Uncertain {
		t.Fatalf("the probe of %s = %+v, %v; want the shared script's %s, never the answer scripted for %s", other.Claim, got, err, runtime.Uncertain, ended.Claim)
	}
	if got, err := fake.Probe(ctx, ended); err != nil || got.Kind != runtime.Gone {
		t.Fatalf("the probe of %s = %+v, %v; want %s, its own script's answer", ended.Claim, got, err, runtime.Gone)
	}
	if got, err := fake.Probe(ctx, ended); err != nil || got.Kind != runtime.Alive {
		t.Fatalf("the probe of %s once both scripts are spent = %+v, %v; want %s", ended.Claim, got, err, runtime.Alive)
	}
}

func TestAScriptedFailureReachesTheMethodItWasSetOn(t *testing.T) {
	ctx := context.Background()
	fake := NewRuntime()
	locator, err := fake.Spawn(ctx, spec("legion-omp-LEGION-208-tester"))
	if err != nil {
		t.Fatalf("spawn: %v", err)
	}
	stuck := errors.New("the pane refused to die")
	fake.FailRelease(stuck)
	if err := fake.Release(ctx, runtime.Known{Claim: locator.Claim, Locator: &locator}); !errors.Is(err, stuck) {
		t.Fatalf("release: got %v, want %v", err, stuck)
	}
	if err := fake.Suspend(ctx, locator); err != nil {
		t.Fatalf("suspend was not the method that was made to fail: %v", err)
	}
}

// The fake answers an update round the way a runtime does: PodDrift names what a test scripted for
// that claim and nothing for any other, says runtime.ErrPodGone for a claim whose pod a test
// scripted gone — which a caller must never read as a claim that has drifted from nothing —
// ReplacePod records its call and leaves the claim drifted from nothing — the place it ended is
// built again from the configuration the runtime has now — and each refuses with the failure set
// on it.
func TestPodDriftAnswersTheScriptAndReplacePodEndsIt(t *testing.T) {
	ctx := context.Background()
	fake := NewRuntime()
	drifted, err := fake.Spawn(ctx, spec("legion-omp-LEGION-208-tester"))
	if err != nil {
		t.Fatalf("spawn: %v", err)
	}
	other, err := fake.Spawn(ctx, spec("legion-omp-LEGION-208-reviewer"))
	if err != nil {
		t.Fatalf("spawn: %v", err)
	}
	reasons := runtime.DriftReasons{{Kind: runtime.DriftImage, Text: "image ghcr.io/cybermonklabs/legion-worker@sha256:old, now ghcr.io/cybermonklabs/legion-worker@sha256:new"}}
	fake.ScriptPodDrift(drifted.Claim, reasons...)
	known := runtime.Known{Claim: drifted.Claim, Locator: &drifted}
	if got, err := fake.PodDrift(ctx, known); err != nil || !slices.Equal(got, reasons) {
		t.Fatalf("pod drift: got %q, %v; want %q", got, err, reasons)
	}
	if got, err := fake.PodDrift(ctx, runtime.Known{Claim: other.Claim, Locator: &other}); err != nil || len(got) > 0 {
		t.Fatalf("a claim no call named has drifted: %q, %v", got, err)
	}
	if got, err := fake.PodDrift(ctx, runtime.Known{Claim: drifted.Claim}); err != nil || len(got) > 0 {
		t.Fatalf("a claim running nowhere has drifted: %q, %v", got, err)
	}
	fake.ScriptPodGone(other.Claim, true)
	if got, err := fake.PodDrift(ctx, runtime.Known{Claim: other.Claim, Locator: &other}); !errors.Is(err, runtime.ErrPodGone) || len(got) > 0 {
		t.Fatalf("a claim whose pod is gone: %q, %v; want runtime.ErrPodGone", got, err)
	}
	fake.ScriptPodGone(other.Claim, false)
	if got, err := fake.PodDrift(ctx, runtime.Known{Claim: other.Claim, Locator: &other}); err != nil || len(got) > 0 {
		t.Fatalf("a claim whose pod is there again has drifted: %q, %v", got, err)
	}

	if err := fake.ReplacePod(ctx, known, stillDue); err != nil {
		t.Fatalf("replace pod: %v", err)
	}
	if got, err := fake.PodDrift(ctx, known); err != nil || len(got) > 0 {
		t.Fatalf("the claim is still drifted after its pod was replaced: %q, %v", got, err)
	}
	if calls := fake.CallsOf("ReplacePod"); len(calls) != 1 || calls[0].Pod.Claim != drifted.Claim || calls[0].Pod.Locator == nil {
		t.Fatalf("ReplacePod recorded %+v, want the claim and its process", calls)
	}

	refused := errors.New("the API server would not answer")
	fake.FailPodDrift(refused)
	fake.FailReplacePod(refused)
	if _, err := fake.PodDrift(ctx, known); !errors.Is(err, refused) {
		t.Fatalf("pod drift: got %v, want %v", err, refused)
	}
	if err := fake.ReplacePod(ctx, known, stillDue); !errors.Is(err, refused) {
		t.Fatalf("replace pod: got %v, want %v", err, refused)
	}
}

// A round's own replacement takes the pod, not the claim or issue it was made through: every claim
// recorded in that pod reads drifted from nothing from then on, as the Sandbox runtime reads the
// drift of every claim of a pod off its one Sandbox, which the round's replacement suspended under
// its own mark. That holds for a ReplacePod that replaced the pod, for one whose suspension landed
// before its error, for a ReplaceIssuePod, and for a launch whose RoundPodEnds answered yes. A claim
// in another pod still reads its script.
// Before this, a claim the call did not name kept reading the replaced pod's drift, and a sweep
// after the round's end opened the round again over the pod its replacement took
// (TestARoundWhoseNoticeTheStoreRefusedIsToldWhatItsReplacementFound, in internal/daemon).
func TestARoundsReplacementLeavesEveryClaimOfThePodDriftedFromNothing(t *testing.T) {
	inPod := func(token claim.Token, pod string) runtime.Locator {
		return runtime.Locator{
			Runtime: runtime.RuntimeSandbox, Claim: token, Incarnation: runtime.SandboxIncarnation(pod, 1),
			Sandbox: &runtime.SandboxLocator{
				Namespace: "legion", Name: "legion-omp-legion-208", PodUID: pod, Container: "roles", Generation: 1,
			},
		}
	}
	landed := errors.New("the pod outlived the replacement's wait")
	for _, tc := range []struct {
		name    string
		replace func(*Runtime, runtime.Locator) error
		want    error
	}{
		{"a_ReplacePod_that_replaced_it", func(fake *Runtime, l runtime.Locator) error {
			return fake.ReplacePod(context.Background(), runtime.Known{Claim: l.Claim, Locator: &l}, stillDue)
		}, nil},
		{"a_ReplacePod_whose_suspension_landed", func(fake *Runtime, l runtime.Locator) error {
			fake.FailReplacePodAfterItsSuspension(landed)
			return fake.ReplacePod(context.Background(), runtime.Known{Claim: l.Claim, Locator: &l}, stillDue)
		}, landed},
		{"a_ReplaceIssuePod", func(fake *Runtime, l runtime.Locator) error {
			return fake.ReplaceIssuePod(context.Background(), "LEGION-208", l.Sandbox.PodUID, stillDue)
		}, nil},
		{"a_launch_whose_round_is_over", func(fake *Runtime, l runtime.Locator) error {
			fake.RoundPodEnds = func(context.Context, claim.Token, string) (bool, error) { return true, nil }
			fake.ScriptSpawn(SpawnResult{Locator: l})
			moved, err := fake.Spawn(context.Background(), spec(l.Claim))
			if err == nil && moved.Sandbox.PodUID == l.Sandbox.PodUID {
				return fmt.Errorf("the launch came up in %s, the pod its round replaced", moved.Sandbox.PodUID)
			}
			return err
		}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			fake := NewRuntime()
			through := inPod("legion-omp-LEGION-208-implementer", "pod-uid")
			beside := inPod("legion-omp-LEGION-208-tester", "pod-uid")
			elsewhere := inPod("legion-omp-LEGION-209-tester", "other-pod-uid")
			reasons := []runtime.DriftReason{{Kind: runtime.DriftAccount, Text: "account default, now legion-worker"}}
			for _, l := range []runtime.Locator{through, beside, elsewhere} {
				fake.ScriptPodDrift(l.Claim, reasons...)
			}
			if err := tc.replace(fake, through); !errors.Is(err, tc.want) {
				t.Fatalf("replace the pod: %v, want %v", err, tc.want)
			}
			for _, l := range []runtime.Locator{through, beside} {
				if got, err := fake.PodDrift(ctx, runtime.Known{Claim: l.Claim, Locator: &l}); err != nil || len(got) > 0 {
					t.Fatalf("%s, a claim of the pod the round's replacement took, still reads %q, %v; want drifted from nothing", l.Claim, got, err)
				}
			}
			if got, err := fake.PodDrift(ctx, runtime.Known{Claim: elsewhere.Claim, Locator: &elsewhere}); err != nil || !slices.Equal(got, reasons) {
				t.Fatalf("%s, a claim of another pod, reads %q, %v; want its script %q", elsewhere.Claim, got, err, reasons)
			}
		})
	}
}

// A ReplacePod over a pod the runtime finds no longer there answers nil as the Sandbox runtime
// does, without asking due: the last word is asked only of a pod there is to replace. It records
// a ReplacePodNoPod call and no ReplacePod one, and leaves the claim's drift as it was. Cleared,
// the next ReplacePod asks due and replaces as before.
func TestReplacePodOfAPodThatIsNotThereAsksNothingAndReplacesNothing(t *testing.T) {
	ctx := context.Background()
	fake := NewRuntime()
	drifted, err := fake.Spawn(ctx, spec("legion-omp-LEGION-208-tester"))
	if err != nil {
		t.Fatalf("spawn: %v", err)
	}
	image := runtime.DriftReasons{{Kind: runtime.DriftImage, Text: "image"}}
	fake.ScriptPodDrift(drifted.Claim, image...)
	known := runtime.Known{Claim: drifted.Claim, Locator: &drifted}
	asked := 0
	due := func(context.Context) error { asked++; return nil }

	fake.FindNoPodToReplace(true)
	if err := fake.ReplacePod(ctx, known, due); err != nil {
		t.Fatalf("replace a pod that is not there: %v, want nil", err)
	}
	if asked != 0 {
		t.Fatalf("due was asked %d times for a pod that is not there, want never", asked)
	}
	if calls := fake.CallsOf("ReplacePod"); len(calls) != 0 {
		t.Fatalf("ReplacePod recorded %+v for a pod that is not there, want no replacement", calls)
	}
	if calls := fake.CallsOf("ReplacePodNoPod"); len(calls) != 1 || calls[0].Pod.Claim != drifted.Claim {
		t.Fatalf("ReplacePodNoPod recorded %+v, want the one call of the claim", calls)
	}
	if got, err := fake.PodDrift(ctx, known); err != nil || !slices.Equal(got, image) {
		t.Fatalf("the claim's drift after no replacement = %q, %v; want it as scripted", got, err)
	}

	fake.FindNoPodToReplace(false)
	if err := fake.ReplacePod(ctx, known, due); err != nil {
		t.Fatalf("replace pod: %v", err)
	}
	if asked != 1 || len(fake.CallsOf("ReplacePod")) != 1 {
		t.Fatalf("after the clear, due was asked %d times and ReplacePod recorded %d calls, want one of each", asked, len(fake.CallsOf("ReplacePod")))
	}
}

func TestConnRecordsWhatTheDaemonAskedOfTheAgent(t *testing.T) {
	ctx := context.Background()
	conn := NewConn()

	if err := conn.Prompt(ctx, "delivery-1", "plan LEGION-208"); err != nil {
		t.Fatalf("prompt: %v", err)
	}
	if err := conn.Prompt(ctx, "delivery-1", "plan LEGION-208"); err != nil {
		t.Fatalf("prompt: %v", err)
	}
	prompts := conn.Prompts()
	if len(prompts) != 2 {
		t.Fatalf("prompts: got %d, want 2 — a repeated delivery is still a frame the daemon sent", len(prompts))
	}
	if prompts[0].DeliveryID != "delivery-1" || prompts[0].Message != "plan LEGION-208" {
		t.Fatalf("prompt recorded %+v", prompts[0])
	}

	state, err := conn.GetState(ctx)
	if err != nil {
		t.Fatalf("get state: %v", err)
	}
	if state.IsStreaming {
		t.Fatalf("a fresh connection reported a turn in flight")
	}
	conn.SetStreaming(true)
	if state, err = conn.GetState(ctx); err != nil || !state.IsStreaming {
		t.Fatalf("get state: got %+v, %v", state, err)
	}

	identity := runtime.GitIdentity{Name: "Legion", Email: "legion@example.com"}
	if _, err := conn.AdoptWorkingCopy(ctx, identity, runtime.Adoption{}, 30*time.Second); err != nil {
		t.Fatalf("adopt: %v", err)
	}
	adoptions := conn.Adoptions()
	if len(adoptions) != 1 || adoptions[0].Identity != identity || adoptions[0].Timeout != 30*time.Second {
		t.Fatalf("adoptions: %+v", adoptions)
	}

	if err := conn.Shutdown(ctx); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
	if conn.Shutdowns() != 1 {
		t.Fatalf("shutdowns: got %d, want 1", conn.Shutdowns())
	}

	conn.RefusePrompt("the agent is busy")
	err = conn.Prompt(ctx, "delivery-2", "test LEGION-208")
	if !errors.Is(err, runtime.ErrPromptRefused) {
		t.Fatalf("a scripted refusal: got %v, want one wrapping runtime.ErrPromptRefused", err)
	}
	lost := errors.New("connection reset")
	conn.FailPrompt(lost)
	err = conn.Prompt(ctx, "delivery-2", "test LEGION-208")
	if !errors.Is(err, lost) || errors.Is(err, runtime.ErrPromptRefused) {
		t.Fatalf("a scripted transport failure: got %v, want %v and no refusal", err, lost)
	}
	if len(conn.Prompts()) != 4 {
		t.Fatalf("a failed prompt is still a frame the daemon sent: %+v", conn.Prompts())
	}
}

// The directory answers for the claims that have a live connection and says so for the ones that
// do not — the ordinary state of a pane whose agent has not connected yet, or has gone.
func TestConnsAnswersOnlyForClaimsWithALiveConnection(t *testing.T) {
	conns := NewConns()
	conn := NewConn()
	conns.Register("legion-omp-LEGION-208-tester", conn)

	got, ok := conns.Conn("legion-omp-LEGION-208-tester")
	if !ok {
		t.Fatalf("a registered claim has no connection")
	}
	if got != runtime.Conn(conn) {
		t.Fatalf("the directory handed back another connection")
	}
	if _, ok := conns.Conn("legion-omp-LEGION-208-planner"); ok {
		t.Fatalf("a claim that never connected has a connection")
	}
	conns.Remove("legion-omp-LEGION-208-tester")
	if _, ok := conns.Conn("legion-omp-LEGION-208-tester"); ok {
		t.Fatalf("a closed connection is still in the directory")
	}
}

// The point of the fake: code written against the boundary takes it without knowing it is one.
func TestTheFakesAreUsableThroughTheBoundaryInterfaces(t *testing.T) {
	var _ runtime.Runtime = NewRuntime()
	conns := NewConns()
	conns.Register("legion-omp-LEGION-208-tester", NewConn())
	var directory runtime.Conns = conns
	conn, ok := directory.Conn("legion-omp-LEGION-208-tester")
	if !ok {
		t.Fatalf("the directory answered no connection through the interface")
	}
	if err := conn.Shutdown(context.Background()); err != nil {
		t.Fatalf("shutdown through the interface: %v", err)
	}
}

// The fake holds its callers to the agreement every runtime checks: a claim released, resumed, or
// swept with another claim's locator is refused, and still recorded, so the test can see what was
// asked.
func TestReleaseResumeAndTheSweepRefuseALocatorOfAnotherClaim(t *testing.T) {
	ctx := context.Background()
	fake := NewRuntime()
	locator, err := fake.Spawn(ctx, spec("legion-omp-LEGION-208-tester"))
	if err != nil {
		t.Fatalf("spawn: %v", err)
	}
	mismatched := runtime.Known{Claim: "legion-omp-LEGION-208-reviewer", Locator: &locator}
	if err := fake.Release(ctx, mismatched); err == nil || !strings.Contains(err.Error(), string(locator.Claim)) {
		t.Fatalf("release: got %v, want a refusal naming %s", err, locator.Claim)
	}
	resumed := spec(mismatched.Claim)
	resumed.ResumeSessionFile = "/sessions/reviewer.jsonl"
	if _, err := fake.Resume(ctx, &locator, resumed); err == nil || !strings.Contains(err.Error(), string(locator.Claim)) {
		t.Fatalf("resume: got %v, want a refusal naming %s", err, locator.Claim)
	}
	if err := fake.ReconcileOrphans(ctx, []runtime.Known{mismatched}, 0); err == nil {
		t.Fatal("reconcile: a locator of another claim was accepted")
	}
	if methods := fake.Methods(); !slices.Equal(methods, []string{"Spawn", "Release", "Resume", "ReconcileOrphans"}) {
		t.Fatalf("methods: got %v, want the refused calls recorded", methods)
	}
}

// stillDue is the last word a test gives ReplacePod when its own subject is not that word: the
// replacement is due, so the runtime goes on. The parameter is required, since a replacement is
// the one call that deletes an issue's disk and every caller states what makes it still due.
func stillDue(context.Context) error { return nil }

// Conn.StartAtBranch holds the start to the rule the wire holds the frame the daemon would send to
// (shimwire.StartAtBranch.Validate): a malformed start — an empty merged head or one that is no
// commit id — is a bug the fake names rather than a start it records.
func TestStartAtBranchValidatesLikeTheWire(t *testing.T) {
	conn := NewConn()
	answer := runtime.StartedAt{Moved: true, From: strings.Repeat("a", 40), At: strings.Repeat("b", 40)}
	conn.SetStartAtBranch(answer)

	good := runtime.StartAt{Bookmark: "legion/ACME-1", Base: "main", MergedHead: strings.Repeat("c", 40)}
	if started, err := conn.StartAtBranch(context.Background(), good, runtime.StartAtBranchTimeout); err != nil || started != answer {
		t.Fatalf("StartAtBranch with a merged head = %+v, %v; want the scripted %+v", started, err, answer)
	}

	for _, bad := range []runtime.StartAt{
		{Bookmark: "legion/ACME-1", Base: "main"},
		{Bookmark: "legion/ACME-1", Base: "main", MergedHead: "main; rm -rf /"},
	} {
		if _, err := conn.StartAtBranch(context.Background(), bad, runtime.StartAtBranchTimeout); !errors.Is(err, shimwire.ErrMalformedFrame) {
			t.Fatalf("StartAtBranch with a malformed start %+v = %v, want shimwire.ErrMalformedFrame", bad, err)
		}
	}
	if asked := conn.StartAts(); len(asked) != 1 || asked[0].StartAt != good {
		t.Fatalf("starts recorded %+v, want only the valid one", asked)
	}
}

// Runtime.StartAtBranch holds the start to the same rule (shimwire.StartAtBranch.Validate): a
// malformed start — an empty merged head or one that is no commit id — answers ErrMalformedFrame and
// is not recorded, as the wire would answer it.
func TestRuntimeStartAtBranchValidatesLikeTheWire(t *testing.T) {
	rt := NewRuntime()
	answer := runtime.StartedAt{Moved: true, From: strings.Repeat("a", 40), At: strings.Repeat("b", 40)}
	rt.ScriptStartAtBranch(answer)
	loc := runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: "legion-omp-LEGION-208-tester", Incarnation: "pod/1"}

	good := runtime.StartAt{Bookmark: "legion/ACME-1", Base: "main", MergedHead: strings.Repeat("c", 40)}
	if started, err := rt.StartAtBranch(context.Background(), loc, good); err != nil || started != answer {
		t.Fatalf("StartAtBranch with a merged head = %+v, %v; want the scripted %+v", started, err, answer)
	}

	for _, bad := range []runtime.StartAt{
		{Bookmark: "legion/ACME-1", Base: "main"},
		{Bookmark: "legion/ACME-1", Base: "main", MergedHead: "main; rm -rf /"},
	} {
		if _, err := rt.StartAtBranch(context.Background(), loc, bad); !errors.Is(err, shimwire.ErrMalformedFrame) {
			t.Fatalf("StartAtBranch with a malformed start %+v = %v, want shimwire.ErrMalformedFrame", bad, err)
		}
	}
	if methods := rt.Methods(); !slices.Equal(methods, []string{"StartAtBranch"}) {
		t.Fatalf("methods recorded %v, want only the valid start", methods)
	}
}
