package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/envoy/sessiontiming"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const (
	idleRigDeliverSubjectPrefix = "notifications.envoy.deliver."
	idleRigStreamSeqHeader      = "Envoy-Stream-Seq"
	idleRigProbeHeader          = "Envoy-Probe"
	idleRigRelayReceived        = "received"
	idleRigRelayDone            = "done"
	idleRigDeliveryConsumer     = "consumer"
)

const (
	// idleRigStep is how often a launcher looks at its agent.
	idleRigStep = 50 * time.Millisecond
	// idleRigTurn is how long the shortest turn of an agent lasts.
	idleRigTurn = 100 * time.Millisecond
	// idleRigFirstTask is how long the first turn of a start waits for a task, as `dispatch task start` does.
	idleRigFirstTask = 3 * time.Second
)

const idleRigHeadless = "0000000000000000000000000000000000000000"

type idleRigEnvelope struct {
	EventID        string `json:"event_id"`
	PayloadSummary string `json:"payload_summary"`
	Payload        string `json:"payload"`
}

func (e idleRigEnvelope) text() string {
	if e.Payload != "" {
		return e.Payload
	}
	return e.PayloadSummary
}

// idleRigLauncher is the launcher of one role of a pod, with the agent that it runs. To the daemon it says
// what `legion launcher` says. Its agent is no program: it registers with the rig's listener, takes what
// Envoy delivers to its session, and begins and ends turns as its plan says.
type idleRigLauncher struct {
	agents  *idleRigAgents
	pod     string
	role    string
	connect string
	hello   shimwire.LauncherHello
	logs    io.Writer

	run      *idleRigRun
	lastExit *shimwire.LauncherExit
	lastStop uint64
	unsaved  []shimwire.LauncherTurnEnded
}

// idleRigRun is the agent of one start.
type idleRigRun struct {
	generation uint64
	claim      string
	session    *idleRigSession
	end        context.CancelFunc
	told       bool
	turn       string
	first      bool
	began      time.Time
	worked     []shimwire.LauncherTaskLaunch
}

func newIdleRigLauncher(agents *idleRigAgents, pod, role, connect string, hello shimwire.LauncherHello, logs io.Writer) *idleRigLauncher {
	hello.Role, hello.LauncherID = role, uuid.NewString()
	hello.AgentPrograms = []string{shimwire.AgentProgramClaudeCode, shimwire.AgentProgramCodex, shimwire.AgentProgramOhMyPi}
	hello.ResumesBySession, hello.ReadsWorkspace, hello.CredentialWait, hello.ActsAfterGiveUp = true, true, true, true
	hello.NestedFiles, hello.SendsReports, hello.DispatchTaskStart = true, true, true
	hello.Orders = []string{shimwire.LauncherOrderCancelTurn, shimwire.LauncherOrderCompact, shimwire.LauncherOrderAdmission}
	return &idleRigLauncher{agents: agents, pod: pod, role: role, connect: strings.TrimPrefix(connect, "tcp://"), hello: hello, logs: logs}
}

func (l *idleRigLauncher) logf(format string, args ...any) {
	fmt.Fprintf(l.logs, "rig launcher %s/%s: "+format+"\n", append([]any{l.pod, l.role}, args...)...)
}

// serve runs the launcher until its pod goes, and then ends its agent.
func (l *idleRigLauncher) serve(ctx context.Context) {
	defer l.endAgent()
	for ctx.Err() == nil {
		if err := l.serveConnection(ctx); ctx.Err() == nil {
			l.logf("the connection to the daemon ended: %v", err)
		}
		select {
		case <-ctx.Done():
		case <-time.After(4 * idleRigStep):
		}
	}
}

func (l *idleRigLauncher) serveConnection(ctx context.Context) error {
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", l.connect)
	if err != nil {
		return err
	}
	defer conn.Close()
	defer context.AfterFunc(ctx, func() { _ = conn.Close() })()
	writer, reader := shimwire.NewWriter(conn), shimwire.NewReader(conn)
	if err := writer.WriteFrame(l.hello); err != nil {
		return fmt.Errorf("hello: %w", err)
	}
	read := func() (shimwire.Frame, error) {
		line, err := reader.ReadLine()
		if err != nil {
			return nil, err
		}
		return shimwire.Decode(line)
	}
	answer, err := read()
	if err != nil {
		return fmt.Errorf("the answer to hello: %w", err)
	}
	if _, acknowledged := answer.(shimwire.LauncherHelloAck); !acknowledged {
		return fmt.Errorf("the answer to hello is %T", answer)
	}
	if l.run != nil {
		l.agents.saw(l.pod, l.role, func(seen *idleRigRole) { seen.Connections[l.run.generation]++ })
	}
	if err := writer.WriteFrame(l.state()); err != nil {
		return err
	}
	for _, ended := range l.unsaved {
		if err := writer.WriteFrame(ended); err != nil {
			return err
		}
	}
	frames, ended, done := make(chan shimwire.Frame), make(chan error, 1), make(chan struct{})
	defer close(done)
	go func() {
		for {
			frame, err := read()
			if err != nil {
				ended <- err
				return
			}
			select {
			case frames <- frame:
			case <-done:
				return
			}
		}
	}()
	look := time.NewTicker(idleRigStep)
	defer look.Stop()
	for {
		var says []shimwire.Frame
		select {
		case err := <-ended:
			return err
		case frame := <-frames:
			if says, err = l.obey(frame); err != nil {
				return err
			}
		case <-look.C:
			says = l.look()
		}
		for _, frame := range says {
			if err := writer.WriteFrame(frame); err != nil {
				return err
			}
		}
	}
}

func (l *idleRigLauncher) state() shimwire.LauncherState {
	state := shimwire.LauncherState{LastExit: l.lastExit}
	if run := l.run; run != nil {
		state.Child = &shimwire.LauncherChild{Generation: run.generation, PID: int(run.generation)}
		if run.told {
			state.Child.Agent = &shimwire.LauncherAgent{Session: run.session.id, Conversation: run.session.id, Turn: run.turn,
				EndsUnsent: len(l.unsaved) > 0}
		}
	}
	return state
}

// obey carries out an order of the daemon and gives what the launcher says after it.
func (l *idleRigLauncher) obey(frame shimwire.Frame) ([]shimwire.Frame, error) {
	switch order := frame.(type) {
	case shimwire.LauncherStart:
		return []shimwire.Frame{l.start(order), l.state()}, nil
	case shimwire.LauncherStop:
		if l.run != nil && l.run.generation > order.Generation {
			return []shimwire.Frame{shimwire.LauncherStopResult{ID: order.ID, OK: true, ScopeEnded: order.ProveScope}}, nil
		}
		if l.run != nil && l.run.generation < order.Generation {
			return []shimwire.Frame{shimwire.LauncherStopResult{ID: order.ID,
				Error: fmt.Sprintf("generation %d is running, not %d", l.run.generation, order.Generation)}}, nil
		}
		l.lastStop = max(l.lastStop, order.Generation)
		var says []shimwire.Frame
		if l.run != nil {
			if ended, open := l.endTurn(launcherwire.EndReasonStopped); open {
				says = append(says, ended)
			}
			l.exited(0)
			says = append(says, l.state())
		}
		return append(says, shimwire.LauncherStopResult{ID: order.ID, OK: true, ScopeEnded: order.ProveScope}), nil
	case shimwire.LauncherTurnEndedAnswer:
		if order.Error != "" {
			l.logf("the daemon did not save the end of a turn: %s", order.Error)
			return l.again(order.ID), nil
		}
		l.unsaved = slices.DeleteFunc(l.unsaved, func(ended shimwire.LauncherTurnEnded) bool { return ended.ID == order.ID })
		return []shimwire.Frame{l.state()}, nil
	case shimwire.LauncherRefreshGitHub:
		return []shimwire.Frame{shimwire.LauncherRefreshGitHubResult{ID: order.ID, OK: true}}, nil
	case shimwire.LauncherLeakCheck:
		return []shimwire.Frame{shimwire.LauncherLeakCheckResult{ID: order.ID, Index: order.Index, OK: true, Installed: true}}, nil
	case shimwire.WorkspaceWork:
		l.agents.saw(l.pod, l.role, func(seen *idleRigRole) { seen.Reads = append(seen.Reads, order.ID) })
		return []shimwire.Frame{shimwire.WorkspaceWorkResult{ID: order.ID, OK: true, Head: idleRigHeadless, SideHeads: true}}, nil
	case shimwire.LauncherAdmission:
		return []shimwire.Frame{l.admission(order)}, nil
	case shimwire.LauncherTaskWaits:
		if refused := l.stale(order.Generation, order.Session); refused != nil {
			return []shimwire.Frame{shimwire.LauncherTaskWaitsAnswer{ID: order.ID, Error: refused}}, nil
		}
		return []shimwire.Frame{shimwire.LauncherTaskWaitsAnswer{ID: order.ID, Heard: new(true)}}, nil
	case shimwire.LauncherCancelTurn:
		if refused := l.stale(order.Generation, order.Session); refused != nil {
			return []shimwire.Frame{shimwire.LauncherCancelTurnAnswer{ID: order.ID, Error: refused}}, nil
		}
		if l.run.turn != order.Turn {
			return []shimwire.Frame{shimwire.LauncherCancelTurnAnswer{ID: order.ID, Cancelled: new(false)}}, nil
		}
		ended, _ := l.endTurn(launcherwire.EndReasonStopped)
		return []shimwire.Frame{shimwire.LauncherCancelTurnAnswer{ID: order.ID, Cancelled: new(true)}, l.state(), ended}, nil
	case shimwire.LauncherCompact:
		if refused := l.stale(order.Generation, order.Session); refused != nil {
			return []shimwire.Frame{shimwire.LauncherCompactAnswer{ID: order.ID, Error: refused}}, nil
		}
		return []shimwire.Frame{shimwire.LauncherCompactAnswer{ID: order.ID, Compacted: new(true)}}, nil
	}
	return nil, fmt.Errorf("the rig's launcher does not know the order %T", frame)
}

func (l *idleRigLauncher) stale(generation uint64, session string) *shimwire.LauncherOrderError {
	if l.run == nil || l.run.generation != generation || session != "" && l.run.session.id != session {
		return &shimwire.LauncherOrderError{Code: shimwire.OrderStale, Message: "the order is for another run of the agent"}
	}
	return nil
}

func (l *idleRigLauncher) admission(order shimwire.LauncherAdmission) shimwire.LauncherAdmissionAnswer {
	if refused := l.stale(order.Generation, ""); refused != nil {
		return shimwire.LauncherAdmissionAnswer{ID: order.ID, Error: refused}
	}
	return shimwire.LauncherAdmissionAnswer{ID: order.ID, Status: &shimwire.LauncherAdmissionStatus{
		TurnOpen: l.run.turn != "", JobsRunning: len(l.agents.planOf(l.pod, l.role).Background) > 0}}
}

func (l *idleRigLauncher) start(order shimwire.LauncherStart) shimwire.LauncherStartResult {
	refused := func(why string) shimwire.LauncherStartResult {
		l.logf("refused the start of generation %d: %s", order.Generation, why)
		return shimwire.LauncherStartResult{ID: order.ID, Error: why, Disposition: shimwire.StartMayHaveRun}
	}
	switch {
	case order.Validate() != nil:
		return refused(order.Validate().Error())
	case l.run != nil && l.run.generation == order.Generation:
		return shimwire.LauncherStartResult{ID: order.ID, OK: true, RunningGeneration: order.Generation}
	case l.run != nil:
		return refused(fmt.Sprintf("generation %d is still running", l.run.generation))
	case l.lastExit != nil && order.Generation <= l.lastExit.Generation:
		return refused(fmt.Sprintf("generation %d already exited", order.Generation))
	case order.Generation <= l.lastStop:
		return refused(fmt.Sprintf("generation %d was stopped", order.Generation))
	}
	id := order.Agent.Conversation
	if id == "" {
		id = uuid.NewString()
	}
	life, end := context.WithCancel(context.Background())
	session := &idleRigSession{id: id, launcher: l, claim: order.Claim, client: &http.Client{},
		envoy: shimwire.EnvValue(order.Env, "ENVOY_URL"), nats: shimwire.EnvValue(order.Env, "ENVOY_NATS_URL"),
		epoch: "idle-rig-" + uuid.NewString(), recorded: map[uint64]bool{}}
	l.run = &idleRigRun{generation: order.Generation, claim: order.Claim, session: session, end: end, first: true}
	l.agents.saw(l.pod, l.role, func(seen *idleRigRole) {
		seen.Secret = order.Files["LEGION_BOOT_TOKEN"]
		seen.Registrations = append(seen.Registrations, idleRigRegistration{Generation: order.Generation, Session: id, Order: order})
		seen.Connections[order.Generation]++
	})
	session.living.Add(1)
	go func() {
		defer session.living.Done()
		session.open(life)
	}()
	return shimwire.LauncherStartResult{ID: order.ID, OK: true, RunningGeneration: order.Generation}
}

// look moves the agent on: it opens its session, begins a turn on what it heard, starts the tasks that wait for
// it, and ends its turn when its plan lets it.
func (l *idleRigLauncher) look() []shimwire.Frame {
	run := l.run
	if run == nil {
		return nil
	}
	if l.agents.exitOf(l.pod, l.role) == run.generation {
		l.exited(1)
		l.agents.saw(l.pod, l.role, func(seen *idleRigRole) { seen.Exits = append(seen.Exits, run.generation) })
		return []shimwire.Frame{l.state()}
	}
	if !run.session.opened.Load() {
		return nil
	}
	if !run.told {
		run.told = true
		l.agents.saw(l.pod, l.role, func(seen *idleRigRole) {
			seen.Session = run.session.id
			seen.Registered++
			seen.RegisteredAt = time.Now().UTC()
		})
		opened := l.state()
		l.beginTurn()
		return []shimwire.Frame{opened, l.state()}
	}
	if run.turn == "" {
		if !run.session.heard.Swap(false) {
			return nil
		}
		l.beginTurn()
		return []shimwire.Frame{l.state()}
	}
	l.startTasks()
	lasted := time.Since(run.began)
	if lasted < idleRigTurn || run.first && len(run.worked) == 0 && lasted < idleRigFirstTask || l.agents.planOf(l.pod, l.role).StayInTurn {
		return nil
	}
	run.first = false
	ended, _ := l.endTurn(launcherwire.EndReasonCompleted)
	return []shimwire.Frame{l.state(), ended}
}

func (l *idleRigLauncher) beginTurn() {
	run := l.run
	run.turn, run.began, run.worked = uuid.NewString(), time.Now(), nil
	l.agents.saw(l.pod, l.role, func(seen *idleRigRole) {
		seen.Turns = append(seen.Turns, idleRigMessage{ID: run.turn, At: run.began.UTC(), Session: run.session.id})
	})
}

func (l *idleRigLauncher) startTasks() {
	run := l.run
	if l.agents.waiting == nil {
		return
	}
	for _, task := range l.agents.waiting(l.pod, l.role, run.session.id) {
		task.Generation, task.At = run.generation, time.Now().UTC()
		l.agents.saw(l.pod, l.role, func(seen *idleRigRole) {
			if slices.ContainsFunc(seen.Tasks, func(started idleRigTaskStart) bool {
				return started.Launch == task.Launch && started.Generation == task.Generation
			}) {
				return
			}
			seen.Tasks = append(seen.Tasks, task)
			run.worked = append(run.worked, task.Launch)
		})
	}
}

// endTurn ends the open turn and keeps its end until the daemon says that it saved it.
func (l *idleRigLauncher) endTurn(reason launcherwire.EndReason) (shimwire.LauncherTurnEnded, bool) {
	run := l.run
	if run.turn == "" {
		return shimwire.LauncherTurnEnded{}, false
	}
	ended := shimwire.LauncherTurnEnded{ID: uuid.NewString(), Generation: run.generation, Session: run.session.id,
		End: shimwire.LauncherTurnEnd{Turn: run.turn, Number: l.agents.nextEnd(run.session.id), Reason: reason, At: time.Now().UTC(), Launches: run.worked}}
	run.turn = ""
	l.unsaved = append(l.unsaved, ended)
	return ended, true
}

func (l *idleRigLauncher) again(id string) []shimwire.Frame {
	for _, ended := range l.unsaved {
		if ended.ID == id {
			return []shimwire.Frame{ended}
		}
	}
	return nil
}

func (l *idleRigLauncher) exited(code int) {
	run := l.run
	l.run, l.lastExit = nil, &shimwire.LauncherExit{Generation: run.generation, Code: code, ScopeEnded: true}
	run.end()
	run.session.living.Wait()
	run.session.close()
}

func (l *idleRigLauncher) endAgent() {
	if l.run != nil {
		l.exited(0)
	}
}

// idleRigSession is the agent's own connection to Envoy.
type idleRigSession struct {
	id, claim   string
	envoy, nats string
	epoch       string
	launcher    *idleRigLauncher
	client      *http.Client
	bus         *nats.Conn
	living      sync.WaitGroup
	opened      atomic.Bool
	heard       atomic.Bool

	mu       sync.Mutex
	recorded map[uint64]bool
}

// open registers the session, and then goes on until it holds the role's name, which its plan can forbid it
// for a while.
func (s *idleRigSession) open(life context.Context) {
	if s.launcher.agents.unlisted {
		s.opened.Store(true)
		return
	}
	try := func(what string, call func() error) bool {
		for {
			err := call()
			if err == nil {
				return true
			}
			s.launcher.logf("%s: %v", what, err)
			if refused := (*idleRigStatusError)(nil); errors.As(err, &refused) && refused.status < http.StatusInternalServerError {
				return false
			}
			select {
			case <-life.Done():
				return false
			case <-time.After(sessiontiming.CallRetryDelay):
			}
		}
	}
	if !try("connect the session to NATS", s.listen) || !try("register the session", func() error { return s.register(life) }) {
		return
	}
	held := false
	take := func() bool {
		held = held || !s.launcher.agents.planOf(s.launcher.pod, s.launcher.role).WithholdRole &&
			try("take the role's name", func() error { return s.takeRole(life) })
		return held
	}
	take()
	s.opened.Store(true)
	look := time.NewTicker(4 * idleRigStep)
	defer look.Stop()
	for !take() {
		select {
		case <-life.Done():
			return
		case <-look.C:
		}
	}
}

func (s *idleRigSession) listen() error {
	bus, err := nats.Connect(s.nats, nats.Name("idle-rig-"+s.id), nats.MaxReconnects(-1))
	if err != nil {
		return err
	}
	if _, err := bus.Subscribe(idleRigDeliverSubjectPrefix+s.id, s.relayed); err == nil {
		err = bus.Flush()
	}
	if err != nil {
		bus.Close()
		return err
	}
	s.bus = bus
	return nil
}

func (s *idleRigSession) register(ctx context.Context) error {
	var answer struct {
		Delivery *struct {
			Mode    string `json:"mode"`
			Subject string `json:"subject"`
		} `json:"delivery"`
	}
	if err := s.call(ctx, http.MethodPost, "/v1/interests/subscribe", map[string]any{
		"session_id": s.id, "dir": "/legion/workspaces/" + s.launcher.pod, "topics": []string{},
		"host": "127.0.0.1", "title": s.launcher.role, "self_subscribed": true,
		"capabilities": []string{"prompt_async"}, "plugin": "idle-rig", "plugin_version": "0",
		"delivery": map[string]any{"consumer": true, "epoch": s.epoch},
	}, &answer); err != nil {
		return err
	}
	if answer.Delivery == nil || answer.Delivery.Mode != idleRigDeliveryConsumer || answer.Delivery.Subject != idleRigDeliverSubjectPrefix+s.id {
		return fmt.Errorf("the listener registered %s on delivery %+v, want its own consumer's", s.id, answer.Delivery)
	}
	return nil
}

func (s *idleRigSession) takeRole(ctx context.Context) error {
	return s.call(ctx, http.MethodPost, "/v1/roles/set", map[string]any{"role": s.claim, "session_id": s.id}, nil)
}

func (s *idleRigSession) relayed(msg *nats.Msg) {
	reply := func(word string) {
		if err := msg.Respond([]byte(word)); err != nil {
			s.launcher.logf("answer %s to a frame for %s: %v", word, s.id, err)
		}
	}
	if msg.Header.Get(idleRigProbeHeader) == "1" {
		if msg.Reply != "" {
			reply(idleRigRelayDone)
		}
		return
	}
	var item idleRigEnvelope
	sequence, err := strconv.ParseUint(msg.Header.Get(idleRigStreamSeqHeader), 10, 64)
	if err = errors.Join(err, json.Unmarshal(msg.Data, &item)); err != nil || msg.Reply == "" {
		s.launcher.logf("a frame for %s with the reply subject %q cannot be read: %v", s.id, msg.Reply, err)
		return
	}
	reply(idleRigRelayReceived)
	s.mu.Lock()
	again := s.recorded[sequence]
	s.recorded[sequence] = true
	s.mu.Unlock()
	if !again {
		s.launcher.agents.saw(s.launcher.pod, s.launcher.role, func(seen *idleRigRole) {
			seen.Messages = append(seen.Messages, idleRigMessage{ID: item.EventID, Text: item.text(), At: time.Now().UTC(), Session: s.id})
		})
		s.heard.Store(true)
	}
	reply(idleRigRelayDone)
}

func (s *idleRigSession) close() {
	if s.bus == nil {
		return
	}
	s.bus.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.call(ctx, http.MethodDelete, "/v1/sessions/"+s.id, nil, nil); err != nil {
		s.launcher.logf("remove the session %s from the listener: %v", s.id, err)
	}
}

type idleRigStatusError struct {
	call   string
	status int
	body   []byte
}

func (e *idleRigStatusError) Error() string {
	return fmt.Sprintf("%s = %d %s", e.call, e.status, e.body)
}

func (s *idleRigSession) call(ctx context.Context, method, path string, body, answer any) error {
	encoded, err := json.Marshal(body)
	if err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, method, s.envoy+path, bytes.NewReader(encoded))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := s.client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	read, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return err
	}
	if response.StatusCode >= http.StatusMultipleChoices {
		return &idleRigStatusError{call: method + " " + path, status: response.StatusCode, body: read}
	}
	if answer == nil || len(bytes.TrimSpace(read)) == 0 {
		return nil
	}
	return json.Unmarshal(read, answer)
}
