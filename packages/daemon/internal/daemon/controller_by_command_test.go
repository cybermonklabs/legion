package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/controller"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type commandedController struct {
	t       *testing.T
	keeper  *controllerKeeper
	sup     *supervisor
	records *store.Store
	revoked []uint64
	sent    []notify.Message
	started []string
	asked   int
	refuse  error
	opened  chan struct{}
}

func newCommandedController(t *testing.T, state supervise.ClaimState) *commandedController {
	t.Helper()
	return commandedControllerOn(t, state, "ses_controller")
}

func commandedControllerOn(t *testing.T, state supervise.ClaimState, session string) *commandedController {
	t.Helper()
	pool := isolatedOutboxPool(t)
	r := &commandedController{t: t, records: outboxTreeStore(t, pool), opened: make(chan struct{}, 1)}
	r.keeper, r.sup, _, _ = keptController(t, supervise.Claim{State: state, Session: session}, byCommand)
	r.restart()
	return r
}

func byCommand(sup *supervisor) {
	sup.deps.TaskByCommand = func(supervise.Claim) bool { return true }
}

func (r *commandedController) restart() {
	r.keeper = newControllerKeeper(context.Background(), r.sup, "legion", time.Minute, quietLogger())
	r.keeper.byCommand = &controllerByCommand{records: r.records, lock: new(sync.Mutex), sender: dispatch.DaemonSession("LEGION"),
		revoke: func(generation uint64) { r.revoked = append(r.revoked, generation) },
		send: func(_ context.Context, m notify.Message) error {
			r.sent = append(r.sent, m)
			return nil
		},
		start: func(_ context.Context, token claim.Token, generation uint64) error {
			r.asked++
			if r.refuse != nil {
				return r.refuse
			}
			r.started = append(r.started, fmt.Sprintf("%s/%d", token, generation))
			return nil
		}, opened: r.opened}
}

// wantStarts checks the words of these generations that the controller's launcher took, and that Envoy got no start.
func (r *commandedController) wantStarts(generations ...uint64) {
	r.t.Helper()
	var want []string
	for _, generation := range generations {
		want = append(want, fmt.Sprintf("%s/%d", claim.ControllerToken("legion"), generation))
	}
	if !slices.Equal(r.started, want) {
		r.t.Errorf("the controller's launcher took the words %q, want %q", r.started, want)
	}
	if len(r.sent) != 0 {
		r.t.Errorf("Envoy got %+v, want no message: the launcher gives the controller its start", r.sent)
	}
}

func (r *commandedController) keep() { r.t.Helper(); keepOnce(r.t, r.keeper) }

func (r *commandedController) record() controller.Record {
	r.t.Helper()
	record, _, err := r.records.Controller(context.Background(), "legion")
	if err != nil {
		r.t.Fatal(err)
	}
	return record
}

func TestTheDaemonRecordsAControllerByCommandAndGivesItsLauncherTheStartWordOnce(t *testing.T) {
	t.Parallel()
	r := newCommandedController(t, supervise.StateReady)
	r.keep()
	r.keeper.ready(controllerOf(t, r.sup))
	r.keep()

	r.wantStarts(1)
	if pending := controllerOf(t, r.sup).Pending; pending != nil {
		t.Errorf("the controller has the typed task %+v, want none", pending)
	}
	record := r.record()
	if record.Session != "ses_controller" || record.Generation != 1 || !slices.Equal(r.revoked, []uint64{1}) {
		t.Errorf("the record is generation %d of session %q with the grants below %v revoked, want generation 1 of ses_controller, written once",
			record.Generation, record.Session, r.revoked)
	}
}

func TestTheStartWordOfAControllerByCommandIsGivenAgainUntilItsLauncherTakesIt(t *testing.T) {
	t.Parallel()
	r := newCommandedController(t, supervise.StateReady)
	r.refuse = runtime.ErrAgentNotOpen
	var waits []time.Duration
	for range 8 {
		r.keep()
		waits = append(waits, r.keeper.byCommand.again)
	}
	want := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 32 * time.Second, time.Minute, time.Minute}
	if !slices.Equal(waits, want) {
		t.Errorf("the tries wait %v, want %v", waits, want)
	}
	r.refuse = nil
	r.keep()
	r.keep()
	if r.keeper.byCommand.again != 0 {
		t.Errorf("once the launcher took the word, the keeper tries again in %s, want no more tries", r.keeper.byCommand.again)
	}
	r.wantStarts(1)
}

// A launcher of an earlier release takes no word, and gives the controller no start. No project runs its controller
// under the launcher yet, so the daemon only says so, once in the generation, and sends no start through Envoy.
func TestALauncherThatTakesNoStartWordIsAskedOnceInItsGeneration(t *testing.T) {
	t.Parallel()
	r := newCommandedController(t, supervise.StateReady)
	r.refuse = fmt.Errorf("%w: %s", runtime.ErrOrderNotTaken, shimwire.LauncherOrderControllerStart)
	for range 3 {
		r.keep()
	}
	if r.asked != 1 || r.keeper.byCommand.again != 0 {
		t.Errorf("the launcher was asked %d times, and the keeper tries again in %s, want once and no more tries", r.asked, r.keeper.byCommand.again)
	}
	r.wantStarts()
}

// A restarted daemon does not know whether the launcher took its word, so it gives the word again in each state. The
// launcher's journal makes the second word change nothing: agentrun's
// TestTheSameWordAgainGivesNoSecondStartInItsGeneration.
func TestARestartedDaemonGivesTheStartWordAgainInEachState(t *testing.T) {
	t.Parallel()
	for _, state := range []supervise.ClaimState{supervise.StateReady, supervise.StateWorking, supervise.StateIdle} {
		t.Run(string(state), func(t *testing.T) {
			t.Parallel()
			r := newCommandedController(t, state)
			r.keep()
			r.restart()
			r.keep()
			r.wantStarts(1, 1)
			if record := r.record(); record.Session != "ses_controller" || record.Generation != 1 {
				t.Errorf("the record is %+v, want the first one of ses_controller kept", record)
			}
		})
	}
}

func TestAControllerThatStartsAgainInItsConversationGetsTheWordAndEndsTheLoginsBeforeIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		working bool
	}{{"and waits for its first words", false}, {"and is at work on its interrupted turn", true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			session := sessionAged(time.Now(), time.Hour)
			r := commandedControllerOn(t, supervise.StateIdle, session)
			r.keep()
			if record := r.record(); record.Session != session || record.Generation != 1 {
				t.Fatalf("the daemon recorded %+v, want its session", record)
			}
			r.wantStarts(1)

			controllerDies(t, r.sup, false)
			token := claim.ControllerToken("legion")
			m, _ := r.sup.Machine(token)
			generation := m.Claim().Generation
			conn := fake.NewConn()
			r.sup.deps.Conns.(*fake.Conns).Register(token, conn)
			handleAll(t, m,
				supervise.StreamHello{Claim: token, Generation: generation},
				supervise.RequestRegister{Claim: token, Generation: generation, Session: session, SessionFile: controllerSessionFile,
					CapabilityHash: []byte("capability"), PluginContract: r.sup.deps.PluginContract},
				supervise.RequestReady{Claim: token, Generation: generation, Session: session})
			if tc.working {
				handleAll(t, m, supervise.StreamTurnStart{Claim: token, Generation: generation})
			}
			if c := m.Claim(); generation != 2 || (c.State == supervise.StateWorking) != tc.working {
				t.Fatalf("the controller is %s in generation %d, want generation 2 and working=%t", c.State, generation, tc.working)
			}

			r.keep()
			r.keep()
			if record := r.record(); record.Session != session || record.Generation != 2 || !slices.Equal(r.revoked, []uint64{1, 2}) {
				t.Errorf("the record is generation %d of %q with the grants below %v revoked, want generation 2 of %s, written once for each start",
					record.Generation, record.Session, r.revoked, session)
			}
			r.wantStarts(1, 2)
		})
	}
}

func TestTheDaemonReplacesTheRecordOfAnEarlierController(t *testing.T) {
	t.Parallel()
	r := newCommandedController(t, supervise.StateIdle)
	ctx := context.Background()
	generation, err := r.records.MintControllerThen(ctx, "legion", controller.UnheldCapability(), func(uint64) {})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.records.RegisterController(ctx, "legion", generation, "ses_earlier", controller.UnheldCapability(), time.Now(), 1); err != nil {
		t.Fatal(err)
	}
	r.keep()
	if record := r.record(); record.Session != "ses_controller" || record.Generation != generation+1 {
		t.Errorf("the record is generation %d of %q, want generation %d of ses_controller", record.Generation, record.Session, generation+1)
	}
	if !slices.Equal(r.revoked, []uint64{generation + 1}) {
		t.Errorf("the daemon revoked the grants below %v, want %d once", r.revoked, generation+1)
	}
}

type lockAfter struct {
	sync.Mutex
	before func()
}

func (l *lockAfter) Lock() {
	if before := l.before; before != nil {
		l.before = nil
		before()
	}
	l.Mutex.Lock()
}

func TestTheKeeperLeavesTheRecordOfAControllerThatRegistersWhileItWaits(t *testing.T) {
	t.Parallel()
	earlier := sessionAged(time.Now(), 73*time.Hour)
	r := commandedControllerOn(t, supervise.StateIdle, earlier)
	r.keep()
	if record := r.record(); record.Session != earlier {
		t.Fatalf("the record is %+v, want the one of %s", record, earlier)
	}
	later := sessionAged(time.Now(), time.Minute)
	var registered uint64
	r.keeper.byCommand.lock = &lockAfter{before: func() {
		ctx := context.Background()
		controllerDies(t, r.sup, false)
		token := claim.ControllerToken("legion")
		m, _ := r.sup.Machine(token)
		if err := m.Handle(ctx, supervise.RequestRegister{Claim: token, Generation: m.Claim().Generation, Session: later,
			SessionFile: "/sessions/later.jsonl", CapabilityHash: controller.UnheldCapability(), PluginContract: api.DaemonAPIVersion()}); err != nil {
			t.Fatalf("register the later controller: %v", err)
		}
		if _, err := api.RecordLaunchedController(ctx, r.records, "legion", later, controller.UnheldCapability(), api.DaemonAPIVersion(), func(uint64) {}); err != nil {
			t.Fatal(err)
		}
		registered, r.revoked = r.record().Generation, nil
	}}

	r.keep()

	if record := r.record(); registered == 0 || record.Session != later || record.Generation != registered || len(r.revoked) != 0 {
		t.Errorf("the record is generation %d of %q with the grants below %v revoked, want generation %d of %s kept with its grants",
			record.Generation, record.Session, r.revoked, registered, later)
	}
}

func TestTheKeeperActsAtOnceWhenItsControllerOpens(t *testing.T) {
	t.Parallel()
	runs, started := newTaskwayRuns(), make(chan uint64, 1)
	opened, asked := make(chan struct{}), make(chan struct{}, 1)
	k, _, _, _ := keptController(t, supervise.Claim{State: supervise.StateReady, Session: "ses_controller"}, func(sup *supervisor) {
		sup.deps.TaskByCommand = func(supervise.Claim) bool {
			select {
			case <-opened:
				return true
			default:
				select {
				case asked <- struct{}{}:
				default:
				}
				return false
			}
		}
	})
	refused := make(chan struct{}, 1)
	k.byCommand = &controllerByCommand{records: outboxTreeStore(t, isolatedOutboxPool(t)), lock: new(sync.Mutex), revoke: func(uint64) {},
		send: func(context.Context, notify.Message) error { return nil },
		start: func(_ context.Context, _ claim.Token, generation uint64) error {
			select {
			case refused <- struct{}{}:
				return runtime.ErrAgentNotOpen
			default:
				started <- generation
				return nil
			}
		}, opened: runs.controllerOpened}
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); k.run(ctx, time.Hour) }()
	t.Cleanup(func() { stop(); testwait.Receive(t, "the keeper to stop", done) })

	testwait.Receive(t, "the keeper's first pass", asked)
	close(opened)
	runs.opensController(supervise.Claim{Role: claim.RoleArchitect})
	if len(runs.controllerOpened) != 0 {
		t.Error("an architect that opened woke the keeper of the controller")
	}
	runs.opensController(supervise.Claim{Role: claim.RoleController})
	if got := testwait.Receive(t, "the start word, given again after a refusal without a tick of the keeper", started); got != 1 {
		t.Errorf("the keeper gave the word of generation %d, want 1", got)
	}
}

func TestABootedDaemonRecordsAndStartsItsControllerByCommand(t *testing.T) {
	t.Parallel()
	sent := make(chan listenerwire.SendRequest, 4)
	envoy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var msg listenerwire.SendRequest
		if req.URL.Path == "/v1/messages/send" && json.NewDecoder(req.Body).Decode(&msg) == nil {
			sent <- msg
		}
	}))
	t.Cleanup(envoy.Close)
	cfg := workflowConfig(t, workflowNATS(t))
	cfg.ControllerLaunch, cfg.EnvoyURL = config.ControllerLaunchDaemon, envoy.URL
	cfg.ACPRoles = []claim.Role{claim.RoleController}
	cfg.WorkerBackends = map[claim.Role]runtime.Backend{claim.RoleController: runtime.BackendClaude}
	rt, booted, starts := fake.NewRuntime(), make(chan *taskwayRuns, 1), make(chan controllerStartOrder, 4)
	o := fakeRuntime(agentProgramRuntime{Runtime: rt, starts: starts}, &built{})
	o.workflowTokens, o.keeperTicks = &workflowTokenRecorder{}, make(chan time.Time)
	o.environ = tmuxBootEnviron(cfg.StateDir, claudeCodeInstalled(t)...)
	o.bootAgentRuns = func(runs *taskwayRuns) { booted <- runs }
	d := startDaemon(t, cfg, o)
	runs := testwait.Receive(t, "the daemon's agent runs", booted)
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	token := claim.ControllerToken(project)
	launch := controllerLaunched(t, rt, token)

	if err := runs.Ordered(t.Context(), token, "pod-1", launch.Generation, ""); err != nil {
		t.Fatal(err)
	}
	runs.AgentStateTold(token, "pod-1", 1, shimwire.LauncherChild{Generation: launch.Generation, PID: 42,
		Agent: &shimwire.LauncherAgent{Session: "ses_controller", Conversation: "ses_controller"}})
	want := controllerStartOrder{token: token, pod: "pod-1", generation: launch.Generation}
	if got := testwait.Receive(t, "the word that the controller's session is registered", starts); got != want {
		t.Errorf("the controller's launcher got the word %+v, want %+v", got, want)
	}
	for len(sent) > 0 {
		if msg := <-sent; msg.Message == ControllerStartMessage {
			t.Errorf("Envoy got the start message for %s, want none: the launcher gives the controller its start", msg.TargetSession)
		}
	}
	if locator := d.state().ControllerLocator; locator == nil || locator.SessionID != "ses_controller" {
		t.Errorf("the state names the controller %+v, want the session that its launcher named", locator)
	}
}
