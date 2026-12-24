package stagefault_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/stagefault"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

type stillClock struct{}

func (stillClock) Now() time.Time { return time.Date(2026, 12, 22, 4, 0, 0, 0, time.UTC) }

func (stillClock) AfterFunc(time.Duration, func()) supervise.Cancel { return stopped{} }

func (stillClock) At(time.Time, func()) supervise.Cancel { return stopped{} }

func (stillClock) Sleep(ctx context.Context, _ time.Duration) error { return ctx.Err() }

type stopped struct{}

func (stopped) Stop() bool { return true }

type fixedSpecs struct{}

func (fixedSpecs) SpawnSpec(context.Context, supervise.Claim) (runtime.SpawnSpec, error) {
	return runtime.SpawnSpec{Prompt: runtime.PromptParts{RolePromptPaths: []string{"/dev/null"}}}, nil
}

type machineRig struct {
	t     *testing.T
	ctx   context.Context
	m     *supervise.Machine
	rt    *fake.Runtime
	tasks *taskPublisher
	token claim.Token
}

func newMachineRig(t *testing.T, faults string, place int, task string) *machineRig {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	testdb.RequireUnderBazel(t)
	st := testpg.CloneStore(t, "legion_stagefault_test")
	token := implementerToken(t, place)
	if _, err := st.OpenTreeLifecycle(ctx, project, issue, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("open the lifecycle of %s: %v", issue, err)
	}
	queued, err := st.AdmitClaim(ctx, supervise.Claim{Token: token, Project: project, Tree: issue, Issue: issue,
		Role: claim.RoleImplementer, State: supervise.StateQueued, SessionAgent: stepAgent(task)})
	if err != nil {
		t.Fatalf("admit the claim: %v", err)
	}
	seam := stagefault.New(faultsFile(t, faults), (&logged{}).logger())
	var machine atomic.Pointer[supervise.Machine]
	published := func(asked claim.Token) (supervise.Claim, bool) {
		m := machine.Load()
		if m == nil || asked != token {
			return supervise.Claim{}, false
		}
		return m.Published(), true
	}
	conns := fake.NewConns()
	session := "ses_" + task
	r := &machineRig{t: t, ctx: ctx, rt: fake.NewRuntime(), token: token,
		tasks: &taskPublisher{holders: map[string]string{taskTopic(token): session}}}
	deps := supervise.Deps{
		Runtime: r.rt, Conns: conns, Tasks: seam.Tasks(r.tasks, published), Store: st, Specs: seam.Specs(fixedSpecs{}), Clock: stillClock{},
		Log:    (&logged{}).logger(),
		Limits: supervise.Limits{LaunchFailures: 3, PromptFailures: 3, PromptRetires: 2},
		Timeouts: supervise.Timeouts{Boot: time.Minute, RegistrationIntervals: 3, RPC: 5 * time.Second, Probe: 30 * time.Second,
			Stop: 10 * time.Second, LaunchBackoff: time.Millisecond},
		PluginContract: 1,
		RefreshGate:    supervise.NewRefreshGate(0),
	}
	r.m, err = supervise.NewMachine(ctx, deps, queued)
	if err != nil {
		t.Fatalf("new machine: %v", err)
	}
	machine.Store(r.m)
	r.handle(supervise.RequestSpawn{Claim: token})
	conns.Register(token, fake.NewConn())
	generation := r.m.Claim().Generation
	r.handle(supervise.StreamHello{Claim: token, Generation: generation})
	r.handle(supervise.RequestRegister{Claim: token, Generation: generation, Session: session,
		SessionFile: "/state/sessions/" + session + ".jsonl", CapabilityHash: []byte("capability"), PluginContract: deps.PluginContract})
	r.handle(supervise.RequestReady{Claim: token, Generation: generation, Session: session})
	if got := r.m.Claim().State; got != supervise.StateReady {
		t.Fatalf("the implementer of %s is %s after its ready, want ready", task, got)
	}
	return r
}

func (r *machineRig) handle(ev supervise.Event) {
	r.t.Helper()
	if err := r.m.Handle(r.ctx, ev); err != nil {
		r.t.Fatalf("%T: %v", ev, err)
	}
	r.m.Wait()
}

// The fault on B's plan task: the daemon queues B its first task, which the workflow's start row
// names by its plan task, and sends it. The send reaches the session under its own delivery id with
// stagefault.WithheldPrompt in place of the task, so the daemon holds the task, acknowledged, and
// the turn that text starts reads no task: the state the Legion plugin's ask recovers from (PR 1's
// claims/task route). The same send under a fault naming another task reaches the agent with the
// task's text, which is the control that the seam, and nothing else of the daemon, withheld it.
func TestTheDaemonHoldsTheTaskWhosePromptTheFaultKeptBack(t *testing.T) {
	t.Parallel()
	const task = "Write asked.txt holding the line asked, push, and complete."
	for _, tc := range []struct {
		name, faults string
		text         string
	}{
		{name: "the fault names B's task", faults: dropBandC, text: stagefault.WithheldPrompt},
		{name: "the fault names another task", faults: `{"drop_first_task": [{"issue": "STAGE-41", "plan_task": "t-other"}]}`,
			text: task},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newMachineRig(t, tc.faults, 1, taskB)
			r.handle(supervise.RequestDeliver{Claim: r.token, Task: task, ID: "outbox:11", PlanTask: taskB, Generation: 1})
			cards := r.tasks.all()
			if len(cards) != 1 || cards[0].payload.DeliveryID != "outbox:11" || cards[0].message != tc.text {
				t.Errorf("the agent received %+v, want outbox:11 with the text %q", cards, tc.text)
			}
			c := r.m.Claim()
			if c.Pending == nil || c.Pending.ID != "outbox:11" || c.Pending.DeliveredAt.IsZero() || !c.Pending.ConfirmedAt.IsZero() {
				t.Fatalf("the claim holds %+v, want outbox:11 acknowledged, its turn not yet started", c.Pending)
			}
			if c.Pending.Task != task {
				t.Errorf("the claim holds text %q, want its original task %q", c.Pending.Task, task)
			}
			if len(cards) == 1 {
				card := cards[0]
				want := taskPayload{Task: tc.text, DeliveryID: "outbox:11", Claim: r.token, Generation: c.Generation}
				if card.topic != taskTopic(r.token) || card.key != "outbox:11" || card.payload != want || c.Pending.EventID != card.stored.EventID {
					t.Errorf("publish = %+v, want its original topic, key and identity, payload %+v and pending event %s", card, want, c.Pending.EventID)
				}
			}
			if c.State == supervise.StateWorking {
				t.Errorf("the claim is %s, want it between turns", c.State)
			}
		})
	}
}

func TestALostTaskIsRecoverableWithoutAMissedTurn(t *testing.T) {
	t.Parallel()
	const (
		task     = "Write asked.txt holding the line asked, push, and complete."
		delivery = "outbox:11"
	)
	r := newMachineRig(t, `{"lose_task": [{"issue": "STAGE-41", "plan_task": "t-drop"}]}`, 1, taskB)
	r.handle(supervise.RequestDeliver{Claim: r.token, Task: task, ID: delivery, PlanTask: taskB, Generation: 1})
	c := r.m.Claim()
	if p := c.Pending; p == nil || p.ID != delivery || p.EventID != "" || !p.DeliveredAt.IsZero() || !p.ConfirmedAt.IsZero() || p.SendFailures != 1 {
		t.Fatalf("claim holds %+v, want one failed send of %s with no card or confirmation", p, delivery)
	}
	answer, err := r.m.AskTask(r.ctx, c, 1, "", nil)
	if err != nil || answer.Task != task || answer.DeliveryID != delivery {
		t.Fatalf("ask = %+v, %v; want the original task under %s", answer, err, delivery)
	}
	if cards := r.tasks.all(); len(cards) != 0 {
		t.Errorf("the agent received %+v, want no card published before or during recovery", cards)
	}
	if got := r.m.Claim().Budgets; got.PromptFailures != 0 || got.PromptRetires != 0 {
		t.Errorf("prompt failures = %d, retires = %d; want neither charged for a card never published", got.PromptFailures, got.PromptRetires)
	}
}

// The pin on C's plan task: C's first launch, a Spawn of a fresh agent into the issue's pod,
// installs the older pair, as a fresh agent in place of a refused resume installs the current one,
// so C registers on the older plugin's contract. B's launch, under the same file, installs nothing
// and loads the image's own pair.
func TestOnlyThePinnedClaimsLaunchInstallsTheOlderPair(t *testing.T) {
	t.Parallel()
	pinned := runtime.PluginInstall{PiLegion: "27.31.0", PiEnvoy: "19.4.0", Contract: 230}
	for _, tc := range []struct {
		name  string
		place int
		task  string
		want  *runtime.PluginInstall
	}{
		{name: "C", place: 2, task: taskC, want: &pinned},
		{name: "B", place: 1, task: taskB},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newMachineRig(t, pinC, tc.place, tc.task)
			spawns := r.rt.CallsOf("Spawn")
			if len(spawns) != 1 {
				t.Fatalf("%d spawns, want the claim's one launch", len(spawns))
			}
			spec := spawns[0].Spec
			profile, set := spec.Env[stagefault.OMPProfileVariable]
			if tc.want == nil {
				if spec.Plugins != nil || spec.InPlaceOfResume || set {
					t.Errorf("%s's launch installs %+v (in place of a resume: %t, OMP profile %q), want nothing", tc.name, spec.Plugins, spec.InPlaceOfResume, profile)
				}
				return
			}
			if spec.Plugins == nil || *spec.Plugins != *tc.want || !spec.InPlaceOfResume || profile != "legion-older" {
				t.Errorf("%s's launch installs %+v (in place of a resume: %t, OMP profile %q), want %+v installed into its fresh agent and the profile legion-older",
					tc.name, spec.Plugins, spec.InPlaceOfResume, profile, *tc.want)
			}
		})
	}
}
