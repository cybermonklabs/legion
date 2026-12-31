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
	"sync/atomic"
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
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const idleRigURLVariable = "LEGION_IDLE_RIG_URL"

const idleRigDeadlineVariable = "LEGION_IDLE_RIG_DEADLINE"

type idleRigRole struct {
	Claim         string
	Secret        string
	Session       string
	SessionFile   string
	Registered    int
	RegisteredAt  time.Time
	Stopping      int
	Resumes       []string
	Turns         []idleRigMessage
	Prompts       []idleRigMessage
	WirePrompts   []idleRigMessage
	Messages      []idleRigMessage
	Registrations []idleRigRegistration
	stopGate      chan struct{}
}

type idleRigRegistration struct {
	Generation uint64
	Contract   int
	Agent      []string
}

type idleRigMessage struct {
	ID         string
	Delivery   string
	Text       string
	At         time.Time
	Session    string
	DuringTurn string
}

type idleRigPlan struct {
	HoldsTurn                   bool                 `json:"holdsTurn"`
	TakeTurn                    bool                 `json:"takeTurn"`
	Topics                      []string             `json:"topics"`
	Background                  []string             `json:"background"`
	HoldsStop                   bool                 `json:"holdsStop"`
	ExitsAsReleasedInProduction bool                 `json:"exitsAsReleasedInProduction"`
	HoldTurn                    bool                 `json:"holdTurn"`
	WorkspaceChanged            bool                 `json:"workspaceChanged"`
	ExitBeforeReady             bool                 `json:"exitBeforeReady"`
	Unpushed                    *idleRigReadUnpushed `json:"unpushed,omitempty"`
	RefuseRead                  string               `json:"refuseRead,omitempty"`
	AnswerRelease               bool                 `json:"answerRelease,omitempty"`
	PushOnRelease               bool                 `json:"pushOnRelease,omitempty"`
	AnswerPodUpdate             bool                 `json:"answerPodUpdate,omitempty"`
	StayInTurn                  bool                 `json:"stayInTurn,omitempty"`
	TurnOnMessage               bool                 `json:"turnOnMessage,omitempty"`
	WithholdRole                bool                 `json:"withholdRole,omitempty"`
	ImageContract               int                  `json:"imageContract,omitempty"`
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

var (
	idleRigReleaseAsk   = regexp.MustCompile(`round: \\?"(release:[0-9]+)\\?"`)
	idleRigPodUpdateAsk = regexp.MustCompile(`round: \\?"(pod:[^"\\]+)\\?"`)
)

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
	return plan
}

func (a *idleRigAgents) setWorkspaces(lookup func(pod string) (idleRigWorkspaceAnswer, bool)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.workspace = lookup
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
	copied.Registrations = slices.Clone(seen.Registrations)
	return copied
}

func (a *idleRigAgents) prompts(pod, role string) []idleRigMessage { return a.role(pod, role).Prompts }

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
	case "/agent/registering":
		a.registering(w, r)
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
	generation := filepath.Join(shimwire.GenerationDir(request.Generation), "LEGION_BOOT_TOKEN")
	a.mu.Lock()
	dir := a.private[idleRigKey(request.Pod, request.Role)]
	var tasks []string
	for key, slotDir := range a.private {
		pod, slot, _ := strings.Cut(key, "/")
		if pod == request.Pod && strings.HasPrefix(slot, "task-") {
			tasks = append(tasks, slotDir)
		}
	}
	a.mu.Unlock()
	var token []byte
	err := errors.New("no launcher private directory")
	if dir != "" {
		token, err = os.ReadFile(filepath.Join(dir, generation))
	}
	if err != nil {
		var found []string
		for _, slotDir := range tasks {
			if held, readErr := os.ReadFile(filepath.Join(slotDir, generation)); readErr == nil {
				token, found = held, append(found, slotDir)
			}
		}
		if len(found) != 1 {
			http.Error(w, fmt.Sprintf("no launcher private directory of %s holds %s: %v; task slots holding it: %v",
				idleRigKey(request.Pod, request.Role), generation, err, found), http.StatusNotFound)
			return
		}
	}
	writeIdleRigJSON(w, map[string]string{"token": strings.TrimSpace(string(token))})
}

func (a *idleRigAgents) registering(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Pod, Role  string
		Generation uint64
		Contract   int
		Agent      []string
	}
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
	seen.Registrations = append(seen.Registrations, idleRigRegistration{Generation: request.Generation, Contract: request.Contract, Agent: request.Agent})
	a.mu.Unlock()
	writeIdleRigJSON(w, map[string]string{})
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

func (a *idleRigAgents) record(w http.ResponseWriter, r *http.Request) {
	var request struct{ Pod, Role, Kind, ID, Delivery, Text, DuringTurn string }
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
	message := idleRigMessage{ID: request.ID, Delivery: request.Delivery, Text: request.Text, At: time.Now().UTC(),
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
	resume         string
	daemonDeadline time.Time
	agent          []string

	boot        string
	connMu      sync.Mutex
	connChanged *sync.Cond
	conn        net.Conn
	dialling    net.Conn
	dialled     int
	hungUp      bool
	lines       *bufio.Reader
	writeMu     sync.Mutex
	writer      *shimwire.Writer
	inTurn      atomic.Bool
	turnMu      sync.Mutex
	turnPrompt  string

	turnDeliveryMu sync.Mutex
	turnDelivery   string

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

	reportMu       sync.Mutex
	reported       []string
	taken          bool
	turnReportsDue int
	roleHeld       bool

	refreshMu sync.Mutex
	stopped   bool
}

func newIdleRigRoleProcess(rig string, argv []string) (*idleRigRoleProcess, error) {
	p := &idleRigRoleProcess{rig: rig, client: &http.Client{}, recorded: map[uint64]bool{}}
	p.connChanged = sync.NewCond(&p.connMu)
	p.writer = shimwire.NewWriter(idleRigStream{p})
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
	if at := slices.Index(argv, "--"); at >= 0 {
		p.agent = argv[at+1:]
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
	if p.resume != "" {
		p.sessionFile = p.resume
		p.session = strings.TrimSuffix(filepath.Base(p.sessionFile), ".jsonl")
	} else {
		p.session = fmt.Sprintf("ses-%s-%s-%d", p.pod, p.role, time.Now().UnixNano())
		p.sessionFile = idleRigSessionFile(p.session)
	}
	p.epoch = fmt.Sprintf("idle-rig-%d-%d", os.Getpid(), time.Now().UnixNano())
	return p, nil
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
	p.boot = bootToken
	if err := p.dial(context.Background()); err != nil {
		return err
	}
	reading, stopReading := context.WithCancel(context.Background())
	var readDone chan struct{}
	var end func()
	closeReader := func() {
		stopReading()
		p.hangUp()
		if readDone != nil {
			<-readDone
		}
	}
	defer func() {
		closeReader()
		if end != nil {
			end()
		}
	}()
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
	readDone = make(chan struct{})
	served := make(chan error, 1)
	go func() { served <- p.serve(reading, readDone) }()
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

func (p *idleRigRoleProcess) holdStop() {
	if err := p.delete(p.envoy + "/v1/sessions/" + p.session); err != nil {
		fmt.Fprintf(os.Stderr, "idle rig role process: delete the session record of %s: %v\n", p.session, err)
	} else if err := p.post(p.rig+"/agent/stopping", map[string]any{"pod": p.pod, "role": p.role}, nil); err != nil {
		fmt.Fprintf(os.Stderr, "idle rig role process: tell the rig that %s is stopping: %v\n", p.session, err)
	}
}

func (p *idleRigRoleProcess) write(frame shimwire.Frame) error {
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	return p.writer.WriteFrame(frame)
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

func (p *idleRigRoleProcess) dial(ctx context.Context) error {
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", p.connect)
	if err != nil {
		return fmt.Errorf("dial the worker stream %s: %w", p.connect, err)
	}
	p.connMu.Lock()
	hungUp := p.hungUp
	if !hungUp {
		p.dialling = conn
	}
	p.connMu.Unlock()
	if hungUp {
		_ = conn.Close()
		return net.ErrClosed
	}
	p.lines = bufio.NewReader(conn)
	err = shimwire.NewWriter(conn).WriteFrame(shimwire.Hello2{BootToken: p.boot})
	for err == nil {
		var frame shimwire.Frame
		if frame, err = p.next(); err == nil && frame.FrameType() == shimwire.TypeHelloAck {
			break
		}
	}
	p.connMu.Lock()
	defer p.connMu.Unlock()
	p.dialling = nil
	if err == nil && p.hungUp {
		err = net.ErrClosed
	}
	if err != nil {
		_ = conn.Close()
		return err
	}
	if p.conn != nil {
		_ = p.conn.Close()
	}
	p.conn = conn
	p.dialled++
	p.connChanged.Broadcast()
	return nil
}

func (p *idleRigRoleProcess) redial(ctx context.Context) bool {
	for failures := 0; ctx.Err() == nil; failures++ {
		if failures > 0 {
			select {
			case <-ctx.Done():
				return false
			case <-time.After(min(200*time.Millisecond<<min(failures-1, 5), 5*time.Second)):
			}
		}
		err := p.dial(ctx)
		if err == nil {
			return true
		}
		if ctx.Err() == nil {
			fmt.Fprintf(os.Stderr, "idle rig role process: redial the worker stream of %s: %v\n", p.session, err)
		}
	}
	return false
}

func (p *idleRigRoleProcess) hangUp() {
	p.connMu.Lock()
	defer p.connMu.Unlock()
	p.hungUp = true
	for _, conn := range []net.Conn{p.conn, p.dialling} {
		if conn != nil {
			_ = conn.Close()
		}
	}
	p.connChanged.Broadcast()
}

type idleRigStream struct{ p *idleRigRoleProcess }

func (s idleRigStream) Write(b []byte) (int, error) {
	p := s.p
	p.connMu.Lock()
	defer p.connMu.Unlock()
	for {
		conn, dialled := p.conn, p.dialled
		p.connMu.Unlock()
		n, err := conn.Write(b)
		p.connMu.Lock()
		if err == nil {
			return n, err
		}
		for p.dialled == dialled && !p.hungUp {
			p.connChanged.Wait()
		}
		if p.hungUp {
			return n, err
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
		if err := p.post(p.rig+"/agent/record", map[string]any{
			"pod": p.pod, "role": p.role, "kind": "message", "id": item.EventID, "text": item.text(),
		}, nil); err != nil {
			p.forget(sequence)
			fmt.Fprintf(os.Stderr, "idle rig role process: record a message for %s: %v\n", p.session, err)
			return
		}
		go p.answerRelease(item.text())
		go p.turnOnMessage()
	}
	p.reply(msg, idleRigRelayDone)
}

func (p *idleRigRoleProcess) answerRelease(text string) {
	release, pod := idleRigReleaseAsk.FindStringSubmatch(text), idleRigPodUpdateAsk.FindStringSubmatch(text)
	if release == nil && pod == nil {
		return
	}
	plan, err := p.plan()
	if err != nil {
		return
	}
	asked := release
	if release == nil || !plan.AnswerRelease {
		if asked = pod; pod == nil || !plan.AnswerPodUpdate {
			return
		}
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

func (p *idleRigRoleProcess) turnOnMessage() {
	plan, err := p.plan()
	if err != nil || !plan.TurnOnMessage || !plan.StayInTurn {
		return
	}
	p.turnMu.Lock()
	defer p.turnMu.Unlock()
	if p.inTurn.Swap(true) {
		return
	}
	if err := p.write(shimwire.AgentStart{}); err != nil {
		fmt.Fprintf(os.Stderr, "idle rig role process: start the turn a message wakes for %s: %v\n", p.session, err)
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
	contract, err := p.pluginContract()
	if err != nil {
		return err
	}
	if err := p.post(p.rig+"/agent/registering", map[string]any{
		"pod": p.pod, "role": p.role, "generation": p.generation, "contract": contract, "agent": p.agent,
	}, nil); err != nil {
		return err
	}
	sessionFile := p.sessionFile
	var answer claim.RegisterResponse
	if err := p.postDaemon(p.daemon+"/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: bootToken, SessionID: p.session, OmpSessionFile: sessionFile,
		AgentID: "idle-rig-agent", PluginContract: contract,
	}, &answer); err != nil {
		return fmt.Errorf("register: %w", err)
	}
	p.claimToken, p.secret = answer.ClaimToken, answer.Secret
	return p.post(p.rig+"/agent/registered", map[string]any{
		"pod": p.pod, "role": p.role, "claim": string(p.claimToken), "secret": p.secret,
		"session": p.session, "sessionFile": sessionFile, "resume": p.resume,
	}, nil)
}

const idleRigImagePiLegion = "/opt/legion/pi-legion"

func (p *idleRigRoleProcess) pluginContract() (int, error) {
	loaded := ""
	for i := 0; i+1 < len(p.agent); i++ {
		if p.agent[i] == "--extension" && strings.HasSuffix(p.agent[i+1], "/pi-legion") {
			loaded = p.agent[i+1]
		}
	}
	if loaded != idleRigImagePiLegion {
		return api.DaemonAPIVersion(), nil
	}
	plan, err := p.plan()
	if err != nil {
		return 0, err
	}
	if plan.ImageContract != 0 {
		return plan.ImageContract, nil
	}
	return api.DaemonAPIVersion(), nil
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

func (p *idleRigRoleProcess) watchActivity() {
	ticker := time.NewTicker(idleRigActivityPeriod)
	defer ticker.Stop()
	for range ticker.C {
		p.reportMu.Lock()
		plan, planErr := p.plan()
		ended := false
		var endErr error
		if planErr == nil && !plan.StayInTurn {
			if ended, endErr = p.endTurn(); endErr != nil {
				fmt.Fprintf(os.Stderr, "idle rig role process: end the turn of %s: %v\n", p.session, endErr)
			}
		}
		if planErr == nil && endErr == nil && (ended || p.turnReportsDue > 0 || !p.taken || !slices.Equal(plan.Background, p.reported)) {
			p.turnReportsDue = max(p.turnReportsDue-1, 0)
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

func (p *idleRigRoleProcess) endTurn() (bool, error) {
	p.turnMu.Lock()
	defer p.turnMu.Unlock()
	if p.turnPrompt == "" {
		return false, nil
	}
	id := p.turnPrompt
	p.turnPrompt = ""
	p.inTurn.Store(false)
	for _, frame := range []shimwire.Frame{shimwire.AgentEnd{}, shimwire.PromptResult{ID: id, AgentInvoked: true}} {
		if err := p.write(frame); err != nil {
			return true, err
		}
	}
	return true, nil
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

func (p *idleRigRoleProcess) serve(ctx context.Context, readDone chan struct{}) error {
	var mu sync.Mutex
	ready := sync.NewCond(&mu)
	var frames []shimwire.Frame
	var readErr error
	ended := false
	go func() {
		defer close(readDone)
		defer func() {
			mu.Lock()
			ended = true
			ready.Broadcast()
			mu.Unlock()
		}()
		for {
			frame, err := p.next()
			if err != nil {
				if p.redial(ctx) {
					continue
				}
				return
			}
			if prompt, ok := frame.(shimwire.Prompt); ok {
				p.turnDeliveryMu.Lock()
				turn := p.turnDelivery
				p.turnDeliveryMu.Unlock()
				if err := p.postUnder(ctx, p.rig+"/agent/record", map[string]any{
					"pod": p.pod, "role": p.role, "kind": "wire_prompt", "id": prompt.ID,
					"delivery": prompt.DeliveryID, "text": prompt.Message, "duringTurn": turn,
				}, nil); err != nil {
					mu.Lock()
					readErr = err
					mu.Unlock()
					return
				}
			}
			mu.Lock()
			frames = append(frames, frame)
			ready.Signal()
			mu.Unlock()
		}
	}()
	head := 0
	for {
		mu.Lock()
		for head == len(frames) && !ended {
			ready.Wait()
		}
		if head == len(frames) {
			err := readErr
			mu.Unlock()
			return err
		}
		frame := frames[head]
		frames[head] = nil
		head++
		if head == len(frames) {
			frames, head = frames[:0], 0
		}
		mu.Unlock()
		switch f := frame.(type) {
		case shimwire.NegotiateProtocol:
			if err := p.write(shimwire.Response{ID: f.ID, Command: shimwire.TypeNegotiateProtocol, Success: true}); err != nil {
				return err
			}
		case shimwire.GetState:
			streaming := p.inTurn.Load()
			data, _ := json.Marshal(shimwire.StateData{IsStreaming: &streaming})
			if err := p.write(shimwire.Response{ID: f.ID, Command: shimwire.TypeGetState, Success: true, Data: data}); err != nil {
				return err
			}
		case shimwire.Prompt:
			if err := p.prompted(f); err != nil {
				return err
			}
		case shimwire.WorkspaceWork:
			plan, err := p.plan()
			if err != nil {
				return err
			}
			if err := p.write(shimwire.WorkspaceWorkResult{
				ID: f.ID, OK: true, Head: "0000000000000000000000000000000000000000", Changed: plan.WorkspaceChanged, SideHeads: true,
			}); err != nil {
				return err
			}
		case shimwire.ReadUnpushed:
			go func() {
				if err := p.readUnpushed(f); err != nil {
					fmt.Fprintf(os.Stderr, "idle rig role process: answer the read of %s's workspace: %v\n", p.pod, err)
				}
			}()
		case shimwire.Shutdown:
			return nil
		}
	}
}

func (p *idleRigRoleProcess) readUnpushed(read shimwire.ReadUnpushed) error {
	plan, err := p.plan()
	if err != nil {
		return err
	}
	if plan.RefuseRead != "" {
		return p.write(shimwire.Response{ID: read.ID, Command: shimwire.TypeReadUnpushed, Success: false, Error: plan.RefuseRead})
	}
	answer := shimwire.ReadUnpushedResult{ID: read.ID, OK: true}
	if plan.Unpushed != nil {
		answer.Commits, answer.WorkingCopyChanged = plan.Unpushed.Commits, plan.Unpushed.WorkingCopyChanged
		return p.write(answer)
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
	return p.write(answer)
}

func (p *idleRigRoleProcess) prompted(prompt shimwire.Prompt) error {
	if err := p.post(p.rig+"/agent/record", map[string]any{
		"pod": p.pod, "role": p.role, "kind": "prompt", "id": prompt.ID, "delivery": prompt.DeliveryID, "text": prompt.Message,
	}, nil); err != nil {
		return err
	}
	if err := p.write(shimwire.Response{ID: prompt.ID, Command: shimwire.TypePrompt, Success: true}); err != nil {
		return err
	}
	plan, err := p.plan()
	if err != nil {
		return err
	}
	if plan.HoldsTurn {
		if err := p.write(shimwire.AgentStart{}); err != nil {
			return err
		}
		go func() {
			err := p.post(p.rig+"/agent/turn", map[string]any{"pod": p.pod, "role": p.role}, nil)
			if err == nil {
				err = p.writer.WriteFrame(shimwire.AgentEnd{})
			}
			if err == nil {
				err = p.writer.WriteFrame(shimwire.PromptResult{ID: prompt.ID, AgentInvoked: true})
			}
			if err == nil {
				err = p.reportActivity()
			}
			if err != nil {
				fmt.Fprintf(os.Stderr, "idle rig role process: the held turn of %s/%s: %v\n", p.pod, p.role, err)
			}
		}()
		return nil
	}
	if plan.StayInTurn {
		if (supervise.Delivery{ID: prompt.DeliveryID}).Relaunch() {
			for _, frame := range []shimwire.Frame{shimwire.AgentStart{}, shimwire.AgentEnd{},
				shimwire.PromptResult{ID: prompt.ID, AgentInvoked: true}} {
				if err := p.write(frame); err != nil {
					return err
				}
			}
			return p.reportActivity()
		}
		p.turnMu.Lock()
		defer p.turnMu.Unlock()
		p.turnPrompt = prompt.ID
		p.inTurn.Store(true)
		return p.write(shimwire.AgentStart{})
	}
	if plan.TakeTurn {
		p.turnDeliveryMu.Lock()
		p.turnDelivery = prompt.DeliveryID
		p.turnDeliveryMu.Unlock()
		if err := p.write(shimwire.AgentStart{}); err != nil {
			return err
		}
		if err := p.post(p.rig+"/agent/record", map[string]any{
			"pod": p.pod, "role": p.role, "kind": "turn_start", "delivery": prompt.DeliveryID,
		}, nil); err != nil {
			return err
		}
		if plan.HoldTurn {
			end := p.giveUpAt()
			if !testwait.Holds(time.Until(end), idleRigPoll, func() bool {
				plan, err = p.plan()
				return err != nil || !plan.HoldTurn
			}) {
				return fmt.Errorf("the rig still held the turn of %s/%s on delivery %s at %s", p.pod, p.role, prompt.DeliveryID, end.Format(time.RFC3339Nano))
			}
			if err != nil {
				return err
			}
		}
		p.turnDeliveryMu.Lock()
		p.turnDelivery = ""
		p.turnDeliveryMu.Unlock()
		for _, frame := range []shimwire.Frame{shimwire.AgentEnd{}, shimwire.PromptResult{ID: prompt.ID, AgentInvoked: true}} {
			if err := p.write(frame); err != nil {
				return err
			}
		}
		if err := p.post(p.rig+"/agent/record", map[string]any{
			"pod": p.pod, "role": p.role, "kind": "turn_end", "delivery": prompt.DeliveryID,
		}, nil); err != nil {
			return err
		}
		p.reportMu.Lock()
		p.turnReportsDue = 2
		p.reportMu.Unlock()
	}
	return p.reportActivity()
}

func (p *idleRigRoleProcess) next() (shimwire.Frame, error) {
	line, err := p.lines.ReadBytes('\n')
	if err != nil {
		return nil, err
	}
	return shimwire.Decode(line)
}

func (p *idleRigRoleProcess) postListener(url string, body, answer any) error {
	end := p.giveUpAt()
	ctx, cancel := context.WithDeadline(context.Background(), end)
	defer cancel()
	for {
		err := p.postUnder(ctx, url, body, answer)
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
		select {
		case <-ctx.Done():
			return fmt.Errorf("the listener had not taken the call by %s: %w", end.Format(time.RFC3339Nano), err)
		case <-time.After(wait):
		}
	}
}

func (p *idleRigRoleProcess) giveUpAt() time.Time {
	if p.daemonDeadline.IsZero() {
		return time.Now().Add(testwait.DefaultSpan + replySpare())
	}
	return p.daemonDeadline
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
	end := time.Now().Add(testwait.DefaultSpan + replySpare())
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
