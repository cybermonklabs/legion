package daemon

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/sessiontiming"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	workershim "github.com/sjawhar/legion/daemon/internal/shim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const idleRigURLVariable = "LEGION_IDLE_RIG_URL"

const idleRigDeadlineVariable = "LEGION_IDLE_RIG_DEADLINE"

type idleRigRole struct {
	Claim        string
	Secret       string
	Session      string
	SessionFile  string
	Registered   int
	RegisteredAt time.Time
	Stopping     int
	Resumes      []string
	Turns        []idleRigMessage
	Prompts      []idleRigMessage
	WirePrompts  []idleRigMessage
	Messages     []idleRigMessage
	stopGate     chan struct{}
}

// idleRigMessage is one message a role process recorded, with the moment it arrived. ID is the
// Envoy message's event id. Delivery is the delivery a task names (its payload's delivery_id),
// the id the daemon's own log names the task by; any other message carries none. Replaces is the
// delivery a task takes the place of (its payload's replaces), "" for none.
type idleRigMessage struct {
	ID         string
	Delivery   string
	Replaces   string
	Text       string
	At         time.Time
	Session    string
	DuringTurn string
}

// idleRigPlan is what a role process does with the next task it is given: take it, writing its
// card and working it in a turn, or take nothing, which is the shape of a resume that never
// reaches its first turn: the task is recorded and no card is written, so the daemon sees no
// take. Topics are the topics the process registers with the Envoy listener beside its agent
// subject, as `envoy_subscribe` adds one.
// after every turn it takes (idleRigRoleProcess.takeTask), and between turns whenever it changes
// the rig sets the role a plan without it, which the process reads every idleRigPoll; the relay
// meanwhile records every task that arrives (WirePrompts). WorkspaceChanged is what the
// the issue's branch set to that commit and pushed. StayInTurn opens a turn on the next task
// even without TakeTurn and keeps it open until the plan no longer sets StayInTurn.
// WithholdRole makes a process report ready without taking its claim's role topic. A publish
// finds no holder until the process reads a plan that no longer withholds it
// (idleRigRoleProcess.watchActivity).
// This is a test gate, not a first-turn hold in the daemon.
// The listener keeps a role claim once taken, so a test withholds the topic on the seed's plan
// (idleRigSeed.plan), which the first process of the role reads as it starts.
// HoldsTurn keeps a turn open until the test lets it end (idleRigAgents.releaseTurn). It
// starts the turn even without TakeTurn.
//
// WithholdsDone is a session that never answers done for a frame its consumer relays: it
// answers received and records the message, so the next process of the same session is
// relayed the message again.
//
// SessionPerSpawn names a fresh session for its launch generation instead of its start time.
// Its file is /legion/sessions/<pod>-<role>-g<generation>.jsonl. A process started with
// --resume=<file> keeps the session that file names in either case.
type idleRigPlan struct {
	HoldsTurn                   bool                 `json:"holdsTurn"`
	TakeTurn                    bool                 `json:"takeTurn"`
	Topics                      []string             `json:"topics"`
	Background                  []string             `json:"background"`
	HoldsStop                   bool                 `json:"holdsStop"`
	ExitsAsReleasedInProduction bool                 `json:"exitsAsReleasedInProduction"`
	HoldsBeforeEnvoy            bool                 `json:"holdsBeforeEnvoy"`
	HoldTurn                    bool                 `json:"holdTurn"`
	WorkspaceChanged            bool                 `json:"workspaceChanged"`
	ExitBeforeReady             bool                 `json:"exitBeforeReady"`
	Unpushed                    *idleRigReadUnpushed `json:"unpushed,omitempty"`
	RefuseRead                  string               `json:"refuseRead,omitempty"`
	AnswerRelease               bool                 `json:"answerRelease,omitempty"`
	PushOnRelease               bool                 `json:"pushOnRelease,omitempty"`
	StayInTurn                  bool                 `json:"stayInTurn,omitempty"`
	WithholdRole                bool                 `json:"withholdRole,omitempty"`
	WithholdsDone               bool                 `json:"withholdsDone"`
	SessionPerSpawn             bool                 `json:"sessionPerSpawn"`
}

type idleRigReadUnpushed struct {
	Commits            int  `json:"commits"`
	WorkingCopyChanged bool `json:"workingCopyChanged"`
}

type idleRigWorkspaceAnswer struct {
	Dir   string   `json:"dir"`
	Issue string   `json:"issue"`
	Env   []string `json:"env"`
}

var idleRigReleaseAsk = regexp.MustCompile(`round: \\?"(release:[0-9]+)\\?"`)

// was given, and answers what the next task should do. A role process reaches it at
type idleRigAgents struct {
	t    *testing.T
	url  string
	pool *store.Pool

	mu        sync.Mutex
	private   map[string]string
	roles     map[string]*idleRigRole
	plans     map[string]idleRigPlan
	turns     map[string]chan struct{}
	held      map[string]int
	plan      idleRigPlan
	workspace func(pod string) (idleRigWorkspaceAnswer, bool)
	envoyHeld bool
}

func newIdleRigAgents(t *testing.T, pool *store.Pool) *idleRigAgents {
	t.Helper()
	a := &idleRigAgents{t: t, pool: pool, private: map[string]string{}, roles: map[string]*idleRigRole{},
		plans: map[string]idleRigPlan{}, plan: idleRigPlan{TakeTurn: true}, turns: map[string]chan struct{}{}, held: map[string]int{}}
	server := httptest.NewServer(a)
	t.Cleanup(server.Close)
	a.url = server.URL
	return a
}

func idleRigKey(pod, role string) string { return pod + "/" + role }

func (a *idleRigAgents) setPrivate(pod, role, dir string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.private[idleRigKey(pod, role)] = dir
}

func (a *idleRigAgents) setPlan(pod, role string, plan idleRigPlan) {
	a.mu.Lock()
	defer a.mu.Unlock()
	key := idleRigKey(pod, role)
	a.plans[key] = plan
	if seen := a.roles[key]; !plan.HoldsStop && seen != nil && seen.stopGate != nil {
		close(seen.stopGate)
		seen.stopGate = nil
	}
}

func (a *idleRigAgents) planOf(pod, role string) idleRigPlan {
	a.mu.Lock()
	defer a.mu.Unlock()
	plan, ok := a.plans[idleRigKey(pod, role)]
	if !ok {
		plan = a.plan
	}
	plan.HoldsBeforeEnvoy = plan.HoldsBeforeEnvoy || a.envoyHeld
	return plan
}

func (a *idleRigAgents) setWorkspaces(lookup func(pod string) (idleRigWorkspaceAnswer, bool)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.workspace = lookup
}

func (a *idleRigAgents) holdEnvoy(held bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.envoyHeld = held
}

func (a *idleRigAgents) role(pod, role string) idleRigRole {
	a.mu.Lock()
	defer a.mu.Unlock()
	seen, ok := a.roles[idleRigKey(pod, role)]
	if !ok {
		return idleRigRole{}
	}
	copied := *seen
	copied.Prompts = append([]idleRigMessage(nil), seen.Prompts...)
	copied.WirePrompts = slices.Clone(seen.WirePrompts)
	copied.Messages = append([]idleRigMessage(nil), seen.Messages...)
	copied.Resumes = slices.Clone(seen.Resumes)
	copied.Turns = slices.Clone(seen.Turns)
	return copied
}

// prompts is every task the daemon gave the role over Envoy, as the role's serial handler took
// it up.
func (a *idleRigAgents) prompts(pod, role string) []idleRigMessage { return a.role(pod, role).Prompts }

// messages is every other message the role's session was given, relayed from its own consumer.
func (a *idleRigAgents) messages(pod, role string) []idleRigMessage {
	return a.role(pod, role).Messages
}

func idleRigCount(messages []idleRigMessage, want string) int {
	count := 0
	for _, message := range messages {
		if strings.Contains(message.Text, want) {
			count++
		}
	}
	return count
}

func (a *idleRigAgents) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/agent/boot-token":
		a.bootToken(w, r)
	case "/agent/registered":
		a.registered(w, r)
	case "/agent/record":
		a.record(w, r)
	case "/agent/plan":
		a.servePlan(w, r)
	case "/agent/workspace":
		a.serveWorkspace(w, r)
	case "/agent/stopping":
		a.stopping(w, r)
	case "/agent/turn":
		a.turn(w, r)
	default:
		http.Error(w, "unexpected "+r.URL.Path, http.StatusNotFound)
	}
}

func (a *idleRigAgents) serveWorkspace(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	lookup := a.workspace
	a.mu.Unlock()
	if lookup == nil {
		http.Error(w, "the rig's pods have no workspace", http.StatusNotFound)
		return
	}
	answer, ok := lookup(r.URL.Query().Get("pod"))
	if !ok {
		http.Error(w, "the pod "+r.URL.Query().Get("pod")+" runs no workspace", http.StatusNotFound)
		return
	}
	writeIdleRigJSON(w, answer)
}

func (a *idleRigAgents) bootToken(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Pod, Role  string
		Generation uint64
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	a.mu.Lock()
	dir := a.private[idleRigKey(request.Pod, request.Role)]
	a.mu.Unlock()
	if dir == "" {
		http.Error(w, "no launcher private directory for "+idleRigKey(request.Pod, request.Role), http.StatusNotFound)
		return
	}
	path := filepath.Join(dir, shimwire.GenerationDir(request.Generation), "LEGION_BOOT_TOKEN")
	token, err := os.ReadFile(path)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	writeIdleRigJSON(w, map[string]string{"token": strings.TrimSpace(string(token))})
}

func (a *idleRigAgents) registered(w http.ResponseWriter, r *http.Request) {
	var request struct{ Pod, Role, Claim, Secret, Session, SessionFile, Resume string }
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if _, err := a.pool.Exec(r.Context(),
		`insert into omp_session_files (path, mtime_ms) values ($1, $2)
		 on conflict (path) do update set mtime_ms = excluded.mtime_ms`,
		request.SessionFile, time.Now().UnixMilli()); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	a.mu.Lock()
	key := idleRigKey(request.Pod, request.Role)
	seen, ok := a.roles[key]
	if !ok {
		seen = &idleRigRole{}
		a.roles[key] = seen
	}
	seen.Claim, seen.Secret, seen.Session, seen.SessionFile = request.Claim, request.Secret, request.Session, request.SessionFile
	seen.Registered++
	seen.RegisteredAt = time.Now().UTC()
	seen.Resumes = append(seen.Resumes, request.Resume)
	a.mu.Unlock()
	writeIdleRigJSON(w, map[string]string{})
}

// record files tasks, turn boundaries and other messages separately so a test can tell
// what reached the session before its current turn ended.
func (a *idleRigAgents) record(w http.ResponseWriter, r *http.Request) {
	var request struct{ Pod, Role, Kind, ID, Delivery, Replaces, Text, DuringTurn string }
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	a.mu.Lock()
	key := idleRigKey(request.Pod, request.Role)
	seen, ok := a.roles[key]
	if !ok {
		seen = &idleRigRole{}
		a.roles[key] = seen
	}
	message := idleRigMessage{ID: request.ID, Delivery: request.Delivery, Replaces: request.Replaces, Text: request.Text, At: time.Now().UTC(),
		Session: seen.Session, DuringTurn: request.DuringTurn}
	switch request.Kind {
	case "wire_prompt":
		seen.WirePrompts = append(seen.WirePrompts, message)
	case "prompt":
		seen.Prompts = append(seen.Prompts, message)
	case "turn_start", "turn_end":
		message.Text = request.Kind
		seen.Turns = append(seen.Turns, message)
	default:
		seen.Messages = append(seen.Messages, message)
	}
	a.mu.Unlock()
	writeIdleRigJSON(w, map[string]string{})
}

func (a *idleRigAgents) stopping(w http.ResponseWriter, r *http.Request) {
	var request struct{ Pod, Role string }
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	a.mu.Lock()
	key := idleRigKey(request.Pod, request.Role)
	seen, ok := a.roles[key]
	if !ok {
		seen = &idleRigRole{}
		a.roles[key] = seen
	}
	seen.Stopping++
	var gate <-chan struct{}
	if a.plans[key].HoldsStop {
		if seen.stopGate == nil {
			seen.stopGate = make(chan struct{})
		}
		gate = seen.stopGate
	}
	a.mu.Unlock()
	if gate != nil {
		select {
		case <-gate:
		case <-a.t.Context().Done():
			return
		case <-r.Context().Done():
			return
		}
	}
	writeIdleRigJSON(w, map[string]string{})
}

func (a *idleRigAgents) turn(w http.ResponseWriter, r *http.Request) {
	var request struct{ Pod, Role string }
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	a.mu.Lock()
	key := idleRigKey(request.Pod, request.Role)
	release := a.turnRelease(key)
	a.held[key]++
	a.mu.Unlock()
	select {
	case <-release:
	case <-r.Context().Done():
		return
	}
	writeIdleRigJSON(w, map[string]string{})
}

func (a *idleRigAgents) turnRelease(key string) chan struct{} {
	release, ok := a.turns[key]
	if !ok {
		release = make(chan struct{})
		a.turns[key] = release
	}
	return release
}

func (a *idleRigAgents) heldTurns(pod, role string) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.held[idleRigKey(pod, role)]
}

func (a *idleRigAgents) releaseTurn(pod, role string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	release := a.turnRelease(idleRigKey(pod, role))
	select {
	case <-release:
	default:
		close(release)
	}
}

func (a *idleRigAgents) servePlan(w http.ResponseWriter, r *http.Request) {
	writeIdleRigJSON(w, a.planOf(r.URL.Query().Get("pod"), r.URL.Query().Get("role")))
}

func writeIdleRigJSON(w http.ResponseWriter, body any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(body)
}

// things the rig's claims need: it registers with the daemon and reports ready over the worker
// stream the shim speaks (packages/daemon/internal/daemon/daemon_test.go's shim), claims its role
// on the Envoy listener and takes the session's messages from the session's own consumer over
// NATS, takes each task among them as Oh My Pi takes a card (the card's message_end on the worker
// stream, then the turn that works it), and records every message it is given — the daemon's
// tasks and the consumer's other frames alike — with the rig.
//
//nolint:paralleltest // it is the idle rig role process and exits the test binary.
func TestIdleRigRoleProcess(t *testing.T) {
	rig := os.Getenv(idleRigURLVariable)
	if rig == "" {
		return
	}
	process, err := newIdleRigRoleProcess(rig, os.Args)
	if err != nil {
		fmt.Fprintln(os.Stderr, "idle rig role process:", err)
		os.Exit(1)
	}
	if err := process.run(); err != nil {
		fmt.Fprintln(os.Stderr, "idle rig role process:", err)
		os.Exit(1)
	}
	os.Exit(0)
}

const (
	idleRigDeliverSubjectPrefix = "notifications.envoy.deliver."
	idleRigAgentSubjectPrefix   = "notifications.agent."
	idleRigStreamSeqHeader      = "Envoy-Stream-Seq"
	idleRigProbeHeader          = "Envoy-Probe"
	idleRigRelayReceived        = "received"
	idleRigRelayDone            = "done"
	idleRigDeliveryConsumer     = "consumer"
)

const idleRigRegistrationRefresh = 5 * time.Second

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

type idleRigRoleProcess struct {
	rig            string
	pod            string
	role           string
	generation     uint64
	daemon         string
	envoy          string
	natsURLs       string
	connect        string
	tokenFile      string
	helloToken     string
	resume         string
	daemonDeadline time.Time

	writeMu sync.Mutex
	conn    net.Conn
	lines   *bufio.Reader
	writer  *shimwire.Writer
	reader  chan struct{}
	closed  bool

	// turn is the delivery the agent is working. The relay and get_state still read it while
	// the serial task consumer is waiting for the turn to end.
	turnMu sync.Mutex
	turn   string
	tasks  chan idleRigTask
	// tasksDone stops the relay from waiting for space once the process stops serving tasks.
	tasksDone <-chan struct{}

	claimToken     claim.Token
	secret         string
	session        string
	sessionFile    string
	epoch          string
	bus            *nats.Conn
	client         *http.Client
	unregisterOnce sync.Once

	recordedMu sync.Mutex
	recorded   map[uint64]bool

	reportMu sync.Mutex
	reported []string
	taken    bool
	roleHeld bool

	refreshMu sync.Mutex
	stopped   bool
}

func newIdleRigRoleProcess(rig string, argv []string) (*idleRigRoleProcess, error) {
	p := &idleRigRoleProcess{rig: rig, client: &http.Client{}, recorded: map[uint64]bool{}, tasks: make(chan idleRigTask, 64)}
	p.pod = os.Getenv("LEGION_SANDBOX")
	if p.pod == "" {
		p.pod = os.Getenv("LEGION_ISSUE")
	}
	if p.pod == "" && os.Getenv("LEGION_CONTROLLER") == "1" {
		p.pod = idleRigControllerPod
	}
	p.role = os.Getenv("LEGION_ROLE")
	p.daemon = os.Getenv("LEGION_DAEMON_URL")
	p.envoy = os.Getenv("ENVOY_URL")
	p.natsURLs = os.Getenv("ENVOY_NATS_URL")
	generation, err := strconv.ParseUint(os.Getenv("LEGION_GENERATION"), 10, 64)
	if err != nil {
		return nil, fmt.Errorf("LEGION_GENERATION %q: %w", os.Getenv("LEGION_GENERATION"), err)
	}
	p.generation = generation
	if deadline := os.Getenv(idleRigDeadlineVariable); deadline != "" {
		if p.daemonDeadline, err = time.Parse(time.RFC3339Nano, deadline); err != nil {
			return nil, fmt.Errorf("%s %q: %w", idleRigDeadlineVariable, deadline, err)
		}
	}
	for i, arg := range argv {
		if strings.HasPrefix(arg, "--resume=") {
			p.resume = strings.TrimPrefix(arg, "--resume=")
			continue
		}
		if i+1 >= len(argv) {
			break
		}
		switch arg {
		case "--connect":
			p.connect = strings.TrimPrefix(argv[i+1], "tcp://")
		case "--boot-token-file":
			p.tokenFile = argv[i+1]
		case "--resume":
			p.resume = argv[i+1]
		}
	}
	switch {
	case p.pod == "" || p.role == "":
		return nil, fmt.Errorf("no pod (%q) or role (%q) in the environment", p.pod, p.role)
	case p.connect == "":
		return nil, fmt.Errorf("no --connect in %v", argv)
	case p.daemon == "" || p.envoy == "":
		return nil, fmt.Errorf("no daemon (%q) or Envoy (%q) URL in the environment", p.daemon, p.envoy)
	case p.natsURLs == "":
		return nil, fmt.Errorf("no ENVOY_NATS_URL in the environment: the session's messages come from its own consumer, over NATS")
	}
	p.epoch = fmt.Sprintf("idle-rig-%d-%d", os.Getpid(), time.Now().UnixNano())
	return p, nil
}

// spawnSession keeps the session the launcher resumed, or names a new session before the
// process opens its delivery. The generation-based name lets a test match the files of one role.
func (p *idleRigRoleProcess) spawnSession(perGeneration bool) {
	if p.resume != "" {
		p.sessionFile = p.resume
		p.session = strings.TrimSuffix(filepath.Base(p.resume), ".jsonl")
		if !strings.HasPrefix(p.session, "ses-") {
			p.session = "ses-" + p.session
		}
		return
	}
	if perGeneration {
		name := fmt.Sprintf("%s-%s-g%d", p.pod, p.role, p.generation)
		p.session, p.sessionFile = "ses-"+name, idleRigSessionFile(name)
		return
	}
	p.session = fmt.Sprintf("ses-%s-%s-%d", p.pod, p.role, time.Now().UnixNano())
	p.sessionFile = idleRigSessionFile(p.session)
}

func (p *idleRigRoleProcess) run() error {
	stopping, serving := make(chan os.Signal, 1), make(chan struct{})
	stopped := make(chan struct{})
	signal.Notify(stopping, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(stopping)
	go func() {
		<-stopping
		select {
		case <-serving:
			close(stopped)
		default:
			os.Exit(0)
		}
	}()
	bootToken, err := p.bootToken()
	if err != nil {
		return err
	}
	p.helloToken = bootToken
	if err := p.dial(); err != nil {
		return err
	}
	reading, stopReading := context.WithCancel(context.Background())
	p.tasksDone = reading.Done()
	var end func()
	closeReader := func() {
		stopReading()
		p.closeStream()
	}
	defer func() {
		closeReader()
		if end != nil {
			end()
		}
	}()
	first, err := p.plan()
	if err != nil {
		return err
	}
	p.spawnSession(first.SessionPerSpawn)
	if err := p.openDelivery(); err != nil {
		return err
	}
	defer p.bus.Close()
	if err := p.register(bootToken); err != nil {
		return err
	}
	plan, err := p.plan()
	if err != nil {
		return err
	}
	for plan.HoldsBeforeEnvoy {
		time.Sleep(idleRigPoll)
		if plan, err = p.plan(); err != nil {
			return err
		}
	}
	if err := p.subscribe(plan.Topics); err != nil {
		return err
	}
	if !plan.WithholdRole {
		if err := p.claimRole(); err != nil {
			return err
		}
		p.roleHeld = true
	}
	if plan.ExitBeforeReady {
		return fmt.Errorf("the rig's role process exits before readiness")
	}
	// The shim serves control frames beside the agent. Start both loops before ready so a card
	// relayed from a resumed session's consumer can be taken even before ready returns.
	served := make(chan error, 2)
	go func() { served <- p.serveRedialling(reading) }()
	go func() { served <- p.takeTasks(reading) }()
	if err := p.ready(); err != nil {
		return err
	}
	if err := p.reportActivity(); err != nil {
		return err
	}
	go p.watchActivity()
	end = p.unregister
	if plan.ExitsAsReleasedInProduction {
		go p.refreshRegistration(plan.Topics)
		end = p.stopRefreshing
	}
	close(serving)
	select {
	case err := <-served:
		return err
	case <-stopped:
	}
	if held, err := p.plan(); err == nil && held.HoldsStop {
		p.holdStop()
		closeReader()
		os.Exit(0)
	}
	return nil
}

func (p *idleRigRoleProcess) serveRedialling(ctx context.Context) error {
	for {
		if shutdown, err := p.serve(); shutdown || err != nil {
			return err
		}
		if ctx.Err() != nil {
			return nil
		}
		if err := p.redial(); err != nil {
			return err
		}
	}
}

func (p *idleRigRoleProcess) holdStop() {
	if err := p.delete(p.envoy + "/v1/sessions/" + p.session); err != nil {
		fmt.Fprintf(os.Stderr, "idle rig role process: delete the session record of %s: %v\n", p.session, err)
	} else if err := p.post(p.rig+"/agent/stopping", map[string]any{"pod": p.pod, "role": p.role}, nil); err != nil {
		fmt.Fprintf(os.Stderr, "idle rig role process: tell the rig that %s is stopping: %v\n", p.session, err)
	}
}

const idleRigRedialWait = 5 * time.Minute

func (p *idleRigRoleProcess) redial() error {
	p.closeConn()
	deadline := time.Now().Add(idleRigRedialWait)
	for {
		err := p.dial()
		if err == nil || errors.Is(err, errIdleRigStreamClosed) {
			return err
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the daemon did not take the worker stream back within %s: %w", idleRigRedialWait, err)
		}
		time.Sleep(500 * time.Millisecond)
	}
}

func (p *idleRigRoleProcess) closeConn() {
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	if p.conn != nil {
		_ = p.conn.Close()
	}
}

var errIdleRigStreamClosed = errors.New("the role process closed its worker stream")

func (p *idleRigRoleProcess) closeStream() {
	p.writeMu.Lock()
	p.closed = true
	reader := p.reader
	if p.conn != nil {
		_ = p.conn.Close()
	}
	p.writeMu.Unlock()
	if reader != nil {
		<-reader
	}
}

func (p *idleRigRoleProcess) write(frames ...shimwire.Frame) error {
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	for _, frame := range frames {
		if err := p.writer.WriteFrame(frame); err != nil {
			return err
		}
	}
	return nil
}

func (p *idleRigRoleProcess) refreshRegistration(topics []string) {
	ticker := time.NewTicker(idleRigRegistrationRefresh)
	defer ticker.Stop()
	for range ticker.C {
		p.refreshMu.Lock()
		if p.stopped {
			p.refreshMu.Unlock()
			return
		}
		if err := p.subscribe(topics); err != nil {
			fmt.Fprintf(os.Stderr, "idle rig role process: refresh the registration of %s: %v\n", p.session, err)
		}
		p.refreshMu.Unlock()
	}
}

func (p *idleRigRoleProcess) stopRefreshing() {
	p.refreshMu.Lock()
	defer p.refreshMu.Unlock()
	p.stopped = true
}

func (p *idleRigRoleProcess) unregister() {
	p.unregisterOnce.Do(func() {
		_ = p.delete(p.envoy + "/v1/sessions/" + p.session)
	})
}

func (p *idleRigRoleProcess) delete(url string) error {
	request, err := http.NewRequestWithContext(context.Background(), http.MethodDelete, url, nil)
	if err != nil {
		return err
	}
	return p.do(request, nil)
}

func (p *idleRigRoleProcess) bootToken() (string, error) {
	var answer struct{ Token string }
	if err := p.post(p.rig+"/agent/boot-token",
		map[string]any{"pod": p.pod, "role": p.role, "generation": p.generation}, &answer); err != nil {
		return "", err
	}
	if answer.Token == "" {
		return "", fmt.Errorf("the rig handed no boot token for %s/%s generation %d (%s)", p.pod, p.role, p.generation, p.tokenFile)
	}
	return answer.Token, nil
}

func (p *idleRigRoleProcess) dial() error {
	conn, err := net.Dial("tcp", p.connect)
	if err != nil {
		return fmt.Errorf("dial the worker stream %s: %w", p.connect, err)
	}
	p.writeMu.Lock()
	if p.closed {
		p.writeMu.Unlock()
		_ = conn.Close()
		return errIdleRigStreamClosed
	}
	p.conn, p.lines, p.writer = conn, bufio.NewReader(conn), shimwire.NewWriter(conn)
	err = p.writer.WriteFrame(shimwire.Hello2{BootToken: p.helloToken})
	p.writeMu.Unlock()
	if err != nil {
		_ = conn.Close()
		return err
	}
	for {
		frame, err := p.next()
		if err != nil {
			_ = conn.Close()
			return err
		}
		if frame.FrameType() == shimwire.TypeHelloAck {
			return nil
		}
	}
}

func (p *idleRigRoleProcess) openDelivery() error {
	bus, err := nats.Connect(p.natsURLs, nats.Name("idle-rig-"+p.session), nats.MaxReconnects(-1))
	if err != nil {
		return fmt.Errorf("connect %s: %w", p.natsURLs, err)
	}
	p.bus = bus
	if _, err := bus.Subscribe(idleRigDeliverSubjectPrefix+p.session, p.relayed); err != nil {
		return fmt.Errorf("subscribe to the relay subject of %s: %w", p.session, err)
	}
	if err := bus.Flush(); err != nil {
		return fmt.Errorf("flush the subscriptions of %s: %w", p.session, err)
	}
	return nil
}

// acknowledges the message to the consumer, unless the plan withholds it (WithholdsDone). A task
// the daemon published (idleRigTaskOf) is recorded as it arrives, with the delivery whose turn was
// running then, and queued for the serial consumer (takeTasks), which writes its card; every other
// message is recorded as one the session was given. A frame whose stream sequence this process has
func (p *idleRigRoleProcess) relayed(msg *nats.Msg) {
	if msg.Header.Get(idleRigProbeHeader) == "1" {
		if msg.Reply != "" {
			p.reply(msg, idleRigRelayDone)
		}
		return
	}
	var item idleRigEnvelope
	if err := json.Unmarshal(msg.Data, &item); err != nil {
		fmt.Fprintf(os.Stderr, "idle rig role process: decode a frame for %s: %v\n", p.session, err)
		return
	}
	sequence, err := strconv.ParseUint(msg.Header.Get(idleRigStreamSeqHeader), 10, 64)
	if err != nil {
		fmt.Fprintf(os.Stderr, "idle rig role process: a frame for %s carries stream sequence %q: %v\n",
			p.session, msg.Header.Get(idleRigStreamSeqHeader), err)
		return
	}
	if msg.Reply == "" {
		fmt.Fprintf(os.Stderr, "idle rig role process: a frame for %s carries no reply subject\n", p.session)
		return
	}
	p.reply(msg, idleRigRelayReceived)
	if p.firstSighting(sequence) {
		record := map[string]any{"pod": p.pod, "role": p.role, "kind": "message", "id": item.EventID, "text": item.text()}
		task, isTask := idleRigTaskOf(item)
		if isTask {
			turn := p.currentTurn()
			record = map[string]any{"pod": p.pod, "role": p.role, "kind": "wire_prompt", "id": task.EventID,
				"delivery": task.Delivery, "replaces": task.Replaces, "text": task.Text, "duringTurn": turn}
		}
		if err := p.post(p.rig+"/agent/record", record, nil); err != nil {
			p.forget(sequence)
			fmt.Fprintf(os.Stderr, "idle rig role process: record a message for %s: %v\n", p.session, err)
			return
		}
		if isTask {
			select {
			case p.tasks <- task:
			case <-p.tasksDone:
				return
			}
		} else {
			go p.answerRelease(item.text())
		}
	}
	if plan, err := p.plan(); err == nil && plan.WithholdsDone {
		return
	}
	p.reply(msg, idleRigRelayDone)
}

// idleRigTask is a task the daemon published to the session's role, as its consumer relayed it:
// the envelope's event id, which the card the session writes names, and the delivery, the delivery
// it replaces and the text its payload carries (supervise's taskPayload).
type idleRigTask struct {
	EventID, Delivery, Replaces, Text string
}

// idleRigTaskOf reads a relayed envelope as a task: one whose payload names a delivery. The
// listener keeps a message's text only as its one-line summary where the sender gives a payload,
// so the task's whole text is the payload's own.
func idleRigTaskOf(item idleRigEnvelope) (idleRigTask, bool) {
	var payload struct {
		Task       string `json:"task"`
		DeliveryID string `json:"delivery_id"`
		Replaces   string `json:"replaces"`
	}
	if json.Unmarshal([]byte(item.Payload), &payload) != nil || payload.DeliveryID == "" {
		return idleRigTask{}, false
	}
	return idleRigTask{EventID: item.EventID, Delivery: payload.DeliveryID, Replaces: payload.Replaces, Text: payload.Task}, true
}

func (p *idleRigRoleProcess) answerRelease(text string) {
	asked := idleRigReleaseAsk.FindStringSubmatch(text)
	if asked == nil {
		return
	}
	plan, err := p.plan()
	if err != nil || !plan.AnswerRelease {
		return
	}
	if plan.PushOnRelease {
		if err := p.push(); err != nil {
			fmt.Fprintf(os.Stderr, "idle rig role process: push the work the release's ask %s names: %v\n", asked[1], err)
			return
		}
	}
	if err := p.post(p.daemon+"/legion/v1/claims/ready-for-update", claim.ReadyForUpdateRequest{
		ClaimToken: p.claimToken, SessionID: p.session, Secret: p.secret, Generation: p.generation, Round: asked[1],
	}, nil); err != nil {
		fmt.Fprintf(os.Stderr, "idle rig role process: answer the release's ask %s: %v\n", asked[1], err)
	}
}

func (p *idleRigRoleProcess) workspace() (idleRigWorkspaceAnswer, bool, error) {
	var answer idleRigWorkspaceAnswer
	request, err := http.NewRequestWithContext(context.Background(), http.MethodGet, p.rig+"/agent/workspace?pod="+p.pod, nil)
	if err != nil {
		return answer, false, err
	}
	response, err := p.client.Do(request)
	if err != nil {
		return answer, false, err
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusNotFound {
		return answer, false, nil
	}
	if response.StatusCode != http.StatusOK {
		read, _ := io.ReadAll(io.LimitReader(response.Body, 1<<16))
		return answer, false, fmt.Errorf("GET /agent/workspace = %d %s", response.StatusCode, read)
	}
	if err := json.NewDecoder(response.Body).Decode(&answer); err != nil {
		return answer, false, err
	}
	for _, entry := range answer.Env {
		if path, ok := strings.CutPrefix(entry, "PATH="); ok {
			if err := os.Setenv("PATH", path); err != nil {
				return answer, false, err
			}
		}
	}
	return answer, true, nil
}

func (p *idleRigRoleProcess) push() error {
	ws, ok, err := p.workspace()
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("the pod runs no workspace to push from")
	}
	jj := func(args ...string) (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, "jj", append([]string{"-R", ws.Dir}, args...)...)
		cmd.Dir, cmd.Env = ws.Dir, ws.Env
		out, err := cmd.CombinedOutput()
		if err != nil {
			return "", fmt.Errorf("jj %s: %v\n%s", strings.Join(args, " "), err, out)
		}
		return strings.TrimSpace(string(out)), nil
	}
	changed, err := jj("log", "--no-graph", "-r", "@ & ~empty()", "-T", "commit_id")
	if err != nil {
		return err
	}
	if changed != "" {
		if _, err := jj("commit", "-m", "The "+p.role+"'s work, pushed when the project release asked"); err != nil {
			return err
		}
	}
	branch := "legion/" + ws.Issue
	if _, err := jj("bookmark", "set", branch, "-r", "@-"); err != nil {
		return err
	}
	_, err = jj("git", "push", "--bookmark", branch)
	return err
}

func (p *idleRigRoleProcess) firstSighting(sequence uint64) bool {
	p.recordedMu.Lock()
	defer p.recordedMu.Unlock()
	if p.recorded[sequence] {
		return false
	}
	p.recorded[sequence] = true
	return true
}

func (p *idleRigRoleProcess) forget(sequence uint64) {
	p.recordedMu.Lock()
	defer p.recordedMu.Unlock()
	delete(p.recorded, sequence)
}

func (p *idleRigRoleProcess) reply(msg *nats.Msg, word string) {
	if err := p.bus.Publish(msg.Reply, []byte(word)); err != nil {
		fmt.Fprintf(os.Stderr, "idle rig role process: reply %s to a frame for %s: %v\n", word, p.session, err)
		return
	}
	if err := p.bus.Flush(); err != nil {
		fmt.Fprintf(os.Stderr, "idle rig role process: flush the reply %s for %s: %v\n", word, p.session, err)
	}
}

func (p *idleRigRoleProcess) register(bootToken string) error {
	sessionFile := p.sessionFile
	var answer claim.RegisterResponse
	if err := p.postDaemon(p.daemon+"/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: bootToken, SessionID: p.session, OmpSessionFile: sessionFile,
		AgentID: "idle-rig-agent", PluginContract: api.DaemonAPIVersion(),
	}, &answer); err != nil {
		return fmt.Errorf("register: %w", err)
	}
	p.claimToken, p.secret = answer.ClaimToken, answer.Secret
	return p.post(p.rig+"/agent/registered", map[string]any{
		"pod": p.pod, "role": p.role, "claim": string(p.claimToken), "secret": p.secret,
		"session": p.session, "sessionFile": sessionFile, "resume": p.resume,
	}, nil)
}

func (p *idleRigRoleProcess) plan() (idleRigPlan, error) {
	var plan idleRigPlan
	err := p.get(p.rig+"/agent/plan?pod="+p.pod+"&role="+p.role, &plan)
	return plan, err
}

func (p *idleRigRoleProcess) subscribe(topics []string) error {
	if topics == nil {
		topics = []string{}
	}
	var answer struct {
		Delivery *struct {
			Mode    string `json:"mode"`
			Subject string `json:"subject"`
			Reason  string `json:"reason"`
		} `json:"delivery"`
	}
	if err := p.postListener(p.envoy+"/v1/interests/subscribe", map[string]any{
		"session_id": p.session, "dir": "/legion/workspaces/" + p.pod, "topics": topics,
		"host": "127.0.0.1", "title": p.role, "self_subscribed": true,
		"capabilities": []string{"prompt_async"}, "plugin": "idle-rig", "plugin_version": "0",
		"delivery": map[string]any{"consumer": true, "epoch": p.epoch},
	}, &answer); err != nil {
		return err
	}
	switch {
	case answer.Delivery == nil || answer.Delivery.Mode != idleRigDeliveryConsumer:
		return fmt.Errorf("the listener registered %s on delivery %+v, want its own consumer's", p.session, answer.Delivery)
	case answer.Delivery.Subject != idleRigDeliverSubjectPrefix+p.session:
		return fmt.Errorf("the listener relays %s on %q, not the %q this process reads",
			p.session, answer.Delivery.Subject, idleRigDeliverSubjectPrefix+p.session)
	}
	return nil
}

func (p *idleRigRoleProcess) claimRole() error {
	return p.postListener(p.envoy+"/v1/roles/set", map[string]any{
		"role": string(p.claimToken), "session_id": p.session,
	}, nil)
}

func (p *idleRigRoleProcess) ready() error {
	return p.postDaemon(p.daemon+"/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: p.claimToken, SessionID: p.session, Secret: p.secret, Generation: p.generation,
	}, nil)
}

// every task it is given, and twice more after every turn it takes (takeTask). It names the
func (p *idleRigRoleProcess) reportActivity() error {
	p.reportMu.Lock()
	defer p.reportMu.Unlock()
	plan, err := p.plan()
	if err != nil {
		return err
	}
	return p.report(plan.Background)
}

const idleRigActivityPeriod = time.Second

const idleRigTurnReportDelay = 250 * time.Millisecond

func (p *idleRigRoleProcess) watchActivity() {
	ticker := time.NewTicker(idleRigActivityPeriod)
	defer ticker.Stop()
	for range ticker.C {
		p.reportMu.Lock()
		plan, planErr := p.plan()
		if planErr == nil && (!p.taken || !slices.Equal(plan.Background, p.reported)) {
			if err := p.report(plan.Background); err != nil {
				fmt.Fprintf(os.Stderr, "idle rig role process: report the activity of %s: %v\n", p.session, err)
			}
		}
		if planErr == nil && !plan.WithholdRole && !p.roleHeld {
			if err := p.claimRole(); err != nil {
				fmt.Fprintf(os.Stderr, "idle rig role process: take the role topic of %s: %v\n", p.session, err)
			} else {
				p.roleHeld = true
			}
		}
		p.reportMu.Unlock()
	}
}

func (p *idleRigRoleProcess) currentTurn() string {
	p.turnMu.Lock()
	defer p.turnMu.Unlock()
	return p.turn
}

func (p *idleRigRoleProcess) setTurn(delivery string) {
	p.turnMu.Lock()
	defer p.turnMu.Unlock()
	p.turn = delivery
}

func (p *idleRigRoleProcess) report(kinds []string) error {
	err := p.postDaemon(p.daemon+"/legion/v1/claims/activity", claim.ActivityRequest{
		ClaimToken: p.claimToken, SessionID: p.session, Secret: p.secret,
		Activity: claim.SessionActivity{At: time.Now().UTC(),
			BackgroundWork: claim.BackgroundWork{Running: len(kinds) > 0, Kinds: kinds}},
	}, nil)
	p.reported, p.taken = kinds, err == nil
	return err
}

// serve keeps the worker stream responsive while the agent is in a turn. A slow workspace
// read replies on the connection that asked for it, not on a later connection after a redial.
func (p *idleRigRoleProcess) serve() (shutdown bool, err error) {
	readDone := make(chan struct{})
	p.writeMu.Lock()
	if p.closed {
		p.writeMu.Unlock()
		return true, nil
	}
	p.reader = readDone
	writer := p.writer
	p.writeMu.Unlock()
	defer close(readDone)

	for {
		frame, err := p.next()
		if err != nil {
			return false, nil
		}
		switch f := frame.(type) {
		case shimwire.NegotiateProtocol:
			if err := p.write(shimwire.Response{ID: f.ID, Command: shimwire.TypeNegotiateProtocol, Success: true}); err != nil {
				return false, err
			}
		case shimwire.GetState:
			streaming := p.currentTurn() != ""
			data, _ := json.Marshal(shimwire.StateData{IsStreaming: &streaming})
			if err := p.write(shimwire.Response{ID: f.ID, Command: shimwire.TypeGetState, Success: true, Data: data}); err != nil {
				return false, err
			}
		case shimwire.WorkspaceWork:
			plan, err := p.plan()
			if err != nil {
				return false, err
			}
			if err := p.write(shimwire.WorkspaceWorkResult{
				ID: f.ID, OK: true, Head: "0000000000000000000000000000000000000000", Changed: plan.WorkspaceChanged, SideHeads: true,
			}); err != nil {
				return false, err
			}
		case shimwire.ReadUnpushed:
			go func() {
				if err := p.readUnpushed(f, writer); err != nil {
					fmt.Fprintf(os.Stderr, "idle rig role process: answer the read of %s's workspace: %v\n", p.pod, err)
				}
			}()
		case shimwire.Shutdown:
			return true, nil
		}
	}
}

func (p *idleRigRoleProcess) readUnpushed(read shimwire.ReadUnpushed, writer *shimwire.Writer) error {
	plan, err := p.plan()
	if err != nil {
		return err
	}
	if plan.RefuseRead != "" {
		return writer.WriteFrame(shimwire.Response{ID: read.ID, Command: shimwire.TypeReadUnpushed, Success: false, Error: plan.RefuseRead})
	}
	answer := shimwire.ReadUnpushedResult{ID: read.ID, OK: true}
	if plan.Unpushed != nil {
		answer.Commits, answer.WorkingCopyChanged = plan.Unpushed.Commits, plan.Unpushed.WorkingCopyChanged
		return writer.WriteFrame(answer)
	}
	ws, ok, err := p.workspace()
	switch {
	case err != nil:
		answer.OK, answer.Error = false, err.Error()
	case ok:
		work, err := workershim.ReadUnpushed(context.Background(), procgroup.NoReaper, ws.Dir, ws.Env, read)
		if err != nil {
			answer.OK, answer.Error = false, err.Error()
		} else {
			answer.Commits, answer.WorkingCopyChanged = work.Commits, work.WorkingCopyChanged
		}
	}
	return writer.WriteFrame(answer)
}

// takeTasks consumes the Envoy queue in order, independently of worker stream redials. A task
// relayed during a turn is recorded then, but its card is taken only after that turn ends.
func (p *idleRigRoleProcess) takeTasks(ctx context.Context) error {
	for {
		select {
		case <-ctx.Done():
			return nil
		case task := <-p.tasks:
			if err := p.takeTask(ctx, task); err != nil {
				return err
			}
		}
	}
}

func (p *idleRigRoleProcess) takeTask(ctx context.Context, task idleRigTask) error {
	if err := p.postUnder(ctx, p.rig+"/agent/record", map[string]any{
		"pod": p.pod, "role": p.role, "kind": "prompt", "id": task.EventID, "delivery": task.Delivery, "replaces": task.Replaces, "text": task.Text,
	}, nil); err != nil {
		return err
	}
	plan, err := p.plan()
	if err != nil {
		return err
	}
	if !plan.HoldsTurn && !plan.StayInTurn && !plan.TakeTurn {
		// A task may reach the session without ever reaching a turn. No card is taken.
		return p.reportActivity()
	}
	p.setTurn(task.Delivery)
	if err := p.write(envoyCard(task.EventID), shimwire.AgentStart{}); err != nil {
		return err
	}
	if err := p.recordTurn(ctx, task.Delivery, "turn_start"); err != nil {
		return err
	}
	if plan.HoldsTurn {
		if err := p.postUnder(ctx, p.rig+"/agent/turn", map[string]any{"pod": p.pod, "role": p.role}, nil); err != nil {
			return err
		}
	} else {
		for plan.HoldTurn || plan.StayInTurn {
			period := idleRigPoll
			if plan.StayInTurn {
				period = idleRigActivityPeriod
			}
			timer := time.NewTimer(period)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil
			case <-timer.C:
			}
			if plan, err = p.plan(); err != nil {
				return err
			}
		}
	}
	p.setTurn("")
	if err := p.write(workedAnswer(), shimwire.AgentEnd{}); err != nil {
		return err
	}
	if err := p.recordTurn(ctx, task.Delivery, "turn_end"); err != nil {
		return err
	}
	// A scripted turn can end before the daemon finishes recording its start. A release would
	// count a report older than LastTurnStart as missing, so report again after the turn.
	go func() {
		time.Sleep(idleRigTurnReportDelay)
		if err := p.reportActivity(); err != nil {
			fmt.Fprintf(os.Stderr, "idle rig role process: report the activity of %s after its turn: %v\n", p.session, err)
		}
		time.Sleep(idleRigActivityPeriod - idleRigTurnReportDelay)
		if err := p.reportActivity(); err != nil {
			fmt.Fprintf(os.Stderr, "idle rig role process: report the activity of %s a period after its turn: %v\n", p.session, err)
		}
	}()
	return p.reportActivity()
}

func (p *idleRigRoleProcess) recordTurn(ctx context.Context, delivery, kind string) error {
	return p.postUnder(ctx, p.rig+"/agent/record", map[string]any{
		"pod": p.pod, "role": p.role, "kind": kind, "delivery": delivery,
	}, nil)
}

func (p *idleRigRoleProcess) next() (shimwire.Frame, error) {
	line, err := p.lines.ReadBytes('\n')
	if err != nil {
		return nil, err
	}
	return shimwire.Decode(line)
}

func (p *idleRigRoleProcess) postListener(url string, body, answer any) error {
	for {
		err := p.post(url, body, answer)
		var refused *idleRigStatusError
		switch {
		case err == nil:
			return nil
		case errors.As(err, &refused) && refused.status >= http.StatusInternalServerError:
		case errors.As(err, new(idleRigUnanswered)):
		default:
			return err
		}
		wait := sessiontiming.CallRetryDelay
		if refused != nil && refused.retryAfter > 0 {
			wait = refused.retryAfter
		}
		fmt.Fprintf(os.Stderr, "idle rig role process: %v; calling again in %s\n", err, wait)
		time.Sleep(wait)
	}
}

type idleRigStatusError struct {
	method, path string
	status       int
	body         []byte
	retryAfter   time.Duration
}

func (e *idleRigStatusError) Error() string {
	return fmt.Sprintf("%s %s = %d %s", e.method, e.path, e.status, e.body)
}

type idleRigUnanswered struct{ err error }

func (e idleRigUnanswered) Error() string { return e.err.Error() }

func (e idleRigUnanswered) Unwrap() error { return e.err }

func (p *idleRigRoleProcess) post(url string, body, answer any) error {
	return p.postUnder(context.Background(), url, body, answer)
}

func (p *idleRigRoleProcess) postDaemon(url string, body, answer any) error {
	end := time.Now().Add(testwait.DefaultSpan + replySpare)
	if !p.daemonDeadline.IsZero() && p.daemonDeadline.Before(end) {
		end = p.daemonDeadline
	}
	ctx, cancel := context.WithDeadline(context.Background(), end)
	defer cancel()
	return p.postUnder(ctx, url, body, answer)
}

func (p *idleRigRoleProcess) postUnder(ctx context.Context, url string, body, answer any) error {
	encoded, err := json.Marshal(body)
	if err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(encoded))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	return p.do(request, answer)
}

func (p *idleRigRoleProcess) get(url string, answer any) error {
	request, err := http.NewRequestWithContext(context.Background(), http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	return p.do(request, answer)
}

func (p *idleRigRoleProcess) do(request *http.Request, answer any) error {
	response, err := p.client.Do(request)
	if err != nil {
		return idleRigUnanswered{err}
	}
	defer response.Body.Close()
	read, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return idleRigUnanswered{err}
	}
	if response.StatusCode >= 300 {
		refused := &idleRigStatusError{method: request.Method, path: request.URL.Path, status: response.StatusCode, body: read}
		if seconds, err := strconv.Atoi(response.Header.Get("Retry-After")); err == nil && seconds > 0 {
			refused.retryAfter = time.Duration(seconds) * time.Second
		}
		return refused
	}
	if answer == nil || len(bytes.TrimSpace(read)) == 0 {
		return nil
	}
	return json.Unmarshal(read, answer)
}
