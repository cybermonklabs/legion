package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/controller"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

type commandedController struct {
	t       *testing.T
	keeper  *controllerKeeper
	sup     *supervisor
	records *store.Store
	revoked []uint64
	sent    []notify.Message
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
			if r.refuse != nil {
				return r.refuse
			}
			r.sent = append(r.sent, m)
			return nil
		}, opened: r.opened}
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

func TestTheDaemonRecordsAControllerByCommandAndSendsItsStartMessageOnce(t *testing.T) {
	t.Parallel()
	r := newCommandedController(t, supervise.StateReady)
	r.keep()
	r.keeper.ready(controllerOf(t, r.sup))
	r.keep()

	token := claim.ControllerToken("legion")
	want := notify.Message{Target: "ses_controller", SourceSession: dispatch.DaemonSession("LEGION"), Text: ControllerStartMessage,
		IdempotencyKey: "legion-controller-start/" + string(token) + "/ses_controller/1", LiveOnly: true}
	if len(r.sent) != 1 || r.sent[0] != want {
		t.Errorf("two passes of the keeper sent %+v, want one message %+v", r.sent, want)
	}
	if pending := controllerOf(t, r.sup).Pending; pending != nil {
		t.Errorf("the controller has the typed task %+v, want none", pending)
	}
	record := r.record()
	if record.Session != "ses_controller" || record.Generation != 1 || !slices.Equal(r.revoked, []uint64{1}) {
		t.Errorf("the record is generation %d of session %q with the grants below %v revoked, want generation 1 of ses_controller, written once",
			record.Generation, record.Session, r.revoked)
	}
}

func TestTheStartMessageOfAControllerByCommandIsTriedAgainUntilItsSessionTakesIt(t *testing.T) {
	t.Parallel()
	r := newCommandedController(t, supervise.StateReady)
	r.refuse = errors.New("no live session")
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
	if len(r.sent) != 1 || r.keeper.byCommand.again != 0 {
		t.Errorf("once the session is there, the keeper sent %d messages and tries again in %s, want one and no more tries", len(r.sent), r.keeper.byCommand.again)
	}
}

func TestARestartedDaemonTellsOnlyAControllerThatDidNotBeginToWork(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		state supervise.ClaimState
		want  int
	}{{supervise.StateReady, 2}, {supervise.StateWorking, 0}, {supervise.StateIdle, 0}} {
		t.Run(string(tc.state), func(t *testing.T) {
			t.Parallel()
			r := newCommandedController(t, tc.state)
			r.keep()
			r.restart()
			r.keep()
			if len(r.sent) != tc.want {
				t.Fatalf("two daemons sent %d messages to a controller that is %s, want %d", len(r.sent), tc.state, tc.want)
			}
			if tc.want == 2 && r.sent[0].IdempotencyKey != r.sent[1].IdempotencyKey {
				t.Errorf("the second daemon's message has the key %q and the first one's %q, want one key, so that the agent gets one",
					r.sent[1].IdempotencyKey, r.sent[0].IdempotencyKey)
			}
			if record := r.record(); record.Session != "ses_controller" || record.Generation != 1 {
				t.Errorf("the record is %+v, want the first one of ses_controller kept", record)
			}
		})
	}
}

func TestAControllerThatStartsAgainInItsConversationIsToldAndEndsTheLoginsBeforeIt(t *testing.T) {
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
			if record := r.record(); len(r.sent) != 0 || record.Session != session || record.Generation != 1 {
				t.Fatalf("the daemon found a working controller, sent it %d messages and recorded %+v, want none and its session", len(r.sent), record)
			}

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
			if len(r.sent) != 1 || !strings.HasSuffix(r.sent[0].IdempotencyKey, "/2") {
				t.Errorf("the second start was sent %+v, want its one start message", r.sent)
			}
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
	runs, sent := newTaskwayRuns(), make(chan notify.Message, 1)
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
		send: func(_ context.Context, m notify.Message) error {
			select {
			case refused <- struct{}{}:
				return errors.New("no live session")
			default:
				sent <- m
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
	if got := testwait.Receive(t, "the start message, sent again after a refusal without a tick of the keeper", sent); got.Text != ControllerStartMessage {
		t.Errorf("the keeper sent %q, want the start message", got.Text)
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
	rt, booted := fake.NewRuntime(), make(chan *taskwayRuns, 1)
	o := fakeRuntime(agentProgramRuntime{Runtime: rt}, &built{})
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
	if got := testwait.Receive(t, "the controller's first message", sent); got.Message != ControllerStartMessage || got.TargetSession != "ses_controller" {
		t.Errorf("Envoy got %q for %s, want the start message for the controller's session", got.Message, got.TargetSession)
	}
	if locator := d.state().ControllerLocator; locator == nil || locator.SessionID != "ses_controller" {
		t.Errorf("the state names the controller %+v, want the session that its launcher named", locator)
	}
}
