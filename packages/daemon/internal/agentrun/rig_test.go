package agentrun_test

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
	"github.com/sjawhar/legion/daemon/internal/agentrun/claudecode"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
)

type rig struct {
	keepsLogin bool // As in a tmux pane, where the login lasts longer than a run.

	t        *testing.T
	dir      string
	agent    *agentruntest.Agent
	daemon   *daemon
	host     *host
	settings agentrun.Settings
	runs     int
	saves    atomic.Uint64
	number   func() uint64 // Of each save. Without it the saves count up.
	opened   string

	listener *pipes
	clients  *pipes
	stop     context.CancelFunc
	ended    chan error
	watch    func()
	wrap     func(agentrun.Program) agentrun.Program
}

func newRig(t *testing.T) *rig {
	t.Helper()
	dir := t.TempDir()
	for _, name := range []string{"config", "work"} {
		if err := os.Mkdir(filepath.Join(dir, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "role.md"), []byte("You are the implementer."), 0o600); err != nil {
		t.Fatal(err)
	}
	agent := &agentruntest.Agent{ConfigDir: filepath.Join(dir, "config")}
	r := &rig{t: t, dir: dir, agent: agent, daemon: &daemon{}, settings: agentrun.Settings{
		Agent:          agentrun.Agent{Issue: "LEG-7", Role: "architect"},
		Directory:      filepath.Join(dir, "work"),
		Environment:    []string{"PATH=/usr/bin"},
		SkillInstaller: "/opt/legion/bin/activate-role",
		RoleType:       "implementer",
		NewTries:       3,
		Socket:         filepath.Join(dir, "agent.sock"),
		Clients:        filepath.Join(dir, "acp.sock"),
		Journal:        filepath.Join(dir, "journal"),
		Saved:          filepath.Join(dir, "saved"),
		Log:            slog.New(slog.NewTextHandler(t.Output(), &slog.HandlerOptions{Level: slog.LevelDebug})),
	}}
	r.host = &host{agent: agent}
	t.Cleanup(func() {
		if r.ended != nil {
			_ = r.end()
		}
	})
	return r
}

func socketPath(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(testtmp.Dir(t, "agent.sock"))
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dir, "agent.sock")
}

func (r *rig) program() *claudecode.Claude {
	r.t.Helper()
	program, err := claudecode.Prepare(claudecode.Settings{
		Adapter:     []string{"claude-agent-acp"},
		Claude:      "/usr/bin/claude",
		Directory:   r.settings.Directory,
		Environment: r.settings.Environment,
		ConfigDir:   r.agent.ConfigDir,
		Temporary:   r.dir,
		Socket:      r.settings.Socket,
		RoleText:    filepath.Join(r.dir, "role.md"),
	})
	if err != nil {
		r.t.Fatal(err)
	}
	return program
}

func (r *rig) launch() {
	r.t.Helper()
	var program agentrun.Program = r.program()
	if r.agent.Hang == nil && r.agent.Answer == nil {
		program = answersAtOnce(program)
	}
	if r.wrap != nil {
		program = r.wrap(program)
	}
	r.runs++
	r.settings.Run = "g" + strconv.Itoa(r.runs)
	r.settings.Conversation = r.opened
	if !r.keepsLogin {
		r.settings.LoginMade = time.Now().Truncate(time.Millisecond)
	}
	ctx, stop := context.WithCancel(context.Background())
	r.stop, r.listener, r.ended = stop, &pipes{open: make(chan net.Conn), closed: make(chan struct{}), watch: r.watch}, make(chan error, 1)
	r.clients = &pipes{open: make(chan net.Conn), closed: make(chan struct{})}
	settings, listener, clients, ended := r.settings, r.listener, r.clients, r.ended
	now := time.Now
	if r.watch != nil {
		now = func() time.Time {
			r.watch()
			return time.Now()
		}
	}
	go func() {
		ended <- agentrun.RunOn(ctx, settings, program, r.host, r.daemon, r.daemon, listener, clients, now)
	}()
	synctest.Wait()
	if state := r.daemon.last(); state.Conversation != "" {
		r.opened = state.Conversation
	}
}

func start(t *testing.T) *rig {
	t.Helper()
	r := newRig(t)
	r.launch()
	return r
}

func (r *rig) worksFirst(finish <-chan struct{}) {
	r.wrap = func(program agentrun.Program) agentrun.Program {
		r.wrap = nil
		return worksAtOnce{program, func() {
			r.agent.Work(func(turn *agentruntest.Turn) agentruntest.Outcome {
				turn.Until(finish)
				return agentruntest.Outcome{}
			})
		}}
	}
}

func refusesOnce() func(string) *acp.RequestError {
	refused := false
	return func(prompt string) *acp.RequestError {
		if refused || prompt != "Do it." {
			return nil
		}
		refused = true
		return agentruntest.Overloaded().Error
	}
}

func (r *rig) journalAway() (back func()) {
	r.t.Helper()
	state, away := filepath.Join(r.settings.Journal, "state.json"), r.settings.Journal+".away"
	if err := errors.Join(os.Rename(state, away), os.Mkdir(state, 0o700)); err != nil {
		r.t.Error(err)
	}
	return sync.OnceFunc(func() {
		if err := errors.Join(os.Remove(state), os.Rename(away, state)); err != nil {
			r.t.Error(err)
		}
	})
}

func (r *rig) end() error {
	r.t.Helper()
	r.stop()
	return r.over()
}

func (r *rig) over() error {
	r.t.Helper()
	select {
	case err := <-r.ended:
		r.ended = nil
		return err
	case <-time.After(time.Hour):
		r.t.Fatal("the runner did not end in an hour")
		return nil
	}
}

func (r *rig) crash() {
	r.t.Helper()
	r.host.die()
	if err := r.over(); !errors.Is(err, agentrun.ErrProgramEnded) {
		r.t.Fatalf("the runner returned %v after the end of its program, want ErrProgramEnded", err)
	}
}

type logged struct {
	mu   sync.Mutex
	text strings.Builder
}

func (l *logged) Write(line []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.Write(line)
}

func (l *logged) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.String()
}

func (r *rig) readJournal() (*journal.Journal, error) {
	const file = "state.json"
	dir := r.t.TempDir()
	state, err := os.ReadFile(filepath.Join(r.settings.Journal, file))
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(dir, file), state, 0o600); err != nil {
		return nil, err
	}
	return journal.Open(dir, time.Now)
}

func (r *rig) dies() {
	r.t.Helper()
	died := r.settings.Journal + ".died"
	if err := os.CopyFS(died, os.DirFS(r.settings.Journal)); err != nil {
		r.t.Fatal(err)
	}
	files := map[string][]byte{"shell.jsonl": nil, "writers.jsonl": nil}
	for name := range files {
		data, err := os.ReadFile(filepath.Join(r.dir, name))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			r.t.Fatal(err)
		}
		files[name] = data
	}
	told := r.daemon.ends()
	if err := r.end(); err != nil {
		r.t.Fatal(err)
	}
	for name, data := range files {
		file := filepath.Join(r.dir, name)
		if err := os.RemoveAll(file); err != nil {
			r.t.Fatal(err)
		}
		if data == nil {
			continue
		}
		if err := os.WriteFile(file, data, 0o600); err != nil {
			r.t.Fatal(err)
		}
	}
	r.daemon.set(func(d *daemon) { d.got = told })
	if err := errors.Join(os.RemoveAll(r.settings.Journal), os.Rename(died, r.settings.Journal)); err != nil {
		r.t.Fatal(err)
	}
	r.launch()
}

func (r *rig) turn(message, text string) *stream[launcherwire.TurnAnswer] {
	return ask(r, launcherwire.TurnRequest{
		ID: uuid.NewString(), Conversation: r.opened, Message: message, Blocks: []acp.ContentBlock{acp.TextBlock(text)},
	}, launcherwire.DecodeTurnAnswer)
}

func (r *rig) stopTurn(turn string) *stream[launcherwire.StopAnswer] {
	return ask(r, launcherwire.StopRequest{ID: uuid.NewString(), Conversation: r.opened, Turn: turn}, launcherwire.DecodeStopAnswer)
}

func (r *rig) follow(after string) *stream[launcherwire.ConversationAnswer] {
	return ask(r, launcherwire.ConversationRequest{ID: uuid.NewString(), After: after}, launcherwire.DecodeConversationAnswer)
}

func (r *rig) identity() launcherwire.AgentIdentity {
	r.t.Helper()
	identity, ok := ask(r, launcherwire.AgentRequest{ID: uuid.NewString()}, launcherwire.DecodeAgentAnswer).next().(launcherwire.AgentIdentity)
	if !ok {
		r.t.Fatal("the request agent got no identity")
	}
	return identity
}

// startTask writes what `dispatch task start` writes when it gives the agent a task.
func (r *rig) startTask(launch journal.Launch) {
	r.t.Helper()
	r.taskState(launcherwire.TaskStarted{Issue: launch.Issue, TaskKey: launch.Task, Attempt: launch.Attempt, Launch: launch.Number,
		BindingID: launch.BindingID, TeamRun: "t1", Session: "s1", At: time.Now().UTC().Truncate(time.Millisecond)})
}

func (r *rig) taskState(state launcherwire.TaskState) {
	r.t.Helper()
	data, err := json.Marshal(state)
	path := filepath.Join(r.settings.Saved, launcherwire.TaskFile)
	if err := errors.Join(err, os.WriteFile(path+".tmp", data, 0o600), os.Rename(path+".tmp", path)); err != nil {
		r.t.Error(err)
	}
}

func (r *rig) declareWait(key string) launcherwire.DeclareWaitAnswer {
	r.t.Helper()
	return send(r, launcherwire.DeclareWaitRequest{ID: uuid.NewString(), Key: key}, launcherwire.DecodeDeclareWaitAnswer).next()
}

func (r *rig) running() string {
	return r.daemon.last().Turn
}

func (r *rig) prompts() []string { return r.agent.Prompts() }

func (r *rig) save(request launcherwire.SavedRequest) string {
	r.t.Helper()
	key, number := uuid.NewString(), r.saves.Add(1)
	if r.number != nil {
		number = r.number()
	}
	switch saved := request.(type) {
	case launcherwire.SavedReport:
		saved.Key, saved.Number = key, number
		request = saved
	case launcherwire.SavedWait:
		saved.Key, saved.Number = key, number
		request = saved
	}
	data, err := json.Marshal(request)
	if err != nil {
		r.t.Fatal(err)
	}
	path := filepath.Join(r.settings.Saved, key+launcherwire.SavedRequestSuffix)
	err = os.WriteFile(path+".tmp", data, 0o600)
	if r.watch != nil {
		r.watch()
	}
	if err := errors.Join(err, os.Rename(path+".tmp", path)); err != nil {
		r.t.Fatal(err)
	}
	return key
}

func report() launcherwire.SavedReport {
	return launcherwire.SavedReport{
		Method: "PUT", Path: "/api/v2/issues/LEG-7/runs/a1/reports", Body: "{}", Issue: "LEG-7", Attempt: "a1",
		Launch: 1, BindingID: "b1", Session: "s1", SavedAt: time.Now().UTC().Truncate(time.Millisecond),
	}
}

func wait() launcherwire.SavedWait { return waitFor(7 * 24 * time.Hour) }

func waitFor(d time.Duration) launcherwire.SavedWait {
	return launcherwire.SavedWait{
		Body:  fmt.Sprintf(`{"task_wait":{"waiting_on":"CI","wake_at":%q}}`, time.Now().Add(d).UTC().Format(time.RFC3339Nano)),
		Issue: "LEG-7", Attempt: "a1",
		Launch: 1, BindingID: "b1", Session: "s1", SavedAt: time.Now().UTC().Truncate(time.Millisecond),
	}
}

func (r *rig) lastPrompt() (blocks []acp.ContentBlock) {
	r.t.Helper()
	for _, request := range slices.Backward(r.agent.Requests()) {
		if request.Method == acp.AgentMethodSessionPrompt {
			var prompt acp.PromptRequest
			if err := json.Unmarshal(request.Params, &prompt); err != nil {
				r.t.Fatal(err)
			}
			return prompt.Prompt
		}
	}
	return nil
}

type stream[A any] struct {
	r       *rig
	conn    net.Conn
	answers chan A
}

func ask[A any](r *rig, request launcherwire.Request, decode func([]byte) (A, error)) *stream[A] {
	r.t.Helper()
	s := send(r, request, decode)
	synctest.Wait()
	return s
}

func send[A any](r *rig, request launcherwire.Request, decode func([]byte) (A, error)) *stream[A] {
	r.t.Helper()
	conn := r.listener.dial()
	line, err := json.Marshal(request)
	if err != nil {
		r.t.Fatal(err)
	}
	if _, err := conn.Write(append(line, '\n')); err != nil {
		r.t.Fatal(err)
	}
	s := &stream[A]{r: r, conn: conn, answers: make(chan A, 100)}
	go func() {
		defer close(s.answers)
		lines := bufio.NewScanner(conn)
		for lines.Scan() {
			answer, err := decode(lines.Bytes())
			if err != nil {
				r.t.Errorf("the answer %s: %v", lines.Text(), err)
				return
			}
			s.answers <- answer
		}
	}()
	return s
}

func (s *stream[A]) next() (answer A) {
	s.r.t.Helper()
	select {
	case answer, open := <-s.answers:
		if !open {
			s.r.t.Fatal("the connection ended without an answer")
		}
		return answer
	case <-time.After(time.Hour):
		s.r.t.Fatal("no answer in an hour")
	}
	return answer
}

func (s *stream[A]) within(wait time.Duration) (answer A) {
	select {
	case answer = <-s.answers:
	case <-time.After(wait):
	}
	_ = s.conn.Close()
	return answer
}

func (s *stream[A]) silent() {
	s.r.t.Helper()
	synctest.Wait()
	select {
	case answer := <-s.answers:
		s.r.t.Fatalf("got the answer %+v, want none yet", answer)
	default:
	}
}

type pipes struct {
	open   chan net.Conn
	once   sync.Once
	closed chan struct{}
	watch  func()
}

func (p *pipes) dial() net.Conn {
	client, server := net.Pipe()
	if p.watch != nil {
		server = watched{server, p.watch}
	}
	select {
	case p.open <- server:
	case <-p.closed:
		_ = client.Close()
	}
	return client
}

type watched struct {
	net.Conn
	watch func()
}

func (w watched) Write(line []byte) (int, error) {
	w.watch()
	defer w.watch()
	return w.Conn.Write(line)
}

func (p *pipes) Accept() (net.Conn, error) {
	select {
	case conn := <-p.open:
		return conn, nil
	case <-p.closed:
		return nil, net.ErrClosed
	}
}

func (p *pipes) Close() error {
	p.once.Do(func() { close(p.closed) })
	return nil
}

func (p *pipes) Addr() net.Addr { return &net.UnixAddr{} }

type host struct {
	agent *agentruntest.Agent

	mu       sync.Mutex
	commands []agentrun.Command
	shell    func(ctx context.Context, line string, output io.Writer) error
	program  agentrun.Command
	process  *process
	fail     error
	gate     chan struct{}
	last     chan struct{}
	stops    chan struct{}
	holds    chan struct{}
	tree     func() (journal.ProcessTree, error)
}

func (h *host) Start(_ context.Context, command agentrun.Command) (agentrun.Process, error) {
	client, agent := net.Pipe()
	p := &process{Conn: client, exited: make(chan struct{}), host: h, out: make(chan []byte, 16), closed: make(chan struct{})}
	h.mu.Lock()
	h.program, h.process = command, p
	h.commands = append(h.commands, command)
	h.mu.Unlock()
	p.kill = func() { _ = agent.Close() }
	p.agent = agent
	p.last = h.last
	go func() {
		_ = h.agent.Serve(agent)
		_ = agent.Close()
		close(p.exited)
	}()
	go func() {
		defer close(p.out)
		for {
			part := make([]byte, 4096)
			n, err := client.Read(part)
			if n > 0 {
				p.out <- part[:n]
			}
			if err != nil {
				break
			}
		}
		if h.holds != nil {
			<-h.holds
		}
	}()
	return p, nil
}

func (p *process) Read(b []byte) (int, error) {
	select {
	case <-p.closed:
		return 0, net.ErrClosed
	default:
	}
	if len(p.rest) == 0 {
		select {
		case <-p.closed:
			return 0, net.ErrClosed
		case part, open := <-p.out:
			if !open {
				return 0, io.EOF
			}
			p.rest = part
		}
	}
	n := copy(b, p.rest)
	p.rest = p.rest[n:]
	return n, nil
}

func (p *process) Close() error {
	p.once.Do(func() { close(p.closed) })
	return p.Conn.Close()
}

func (h *host) Run(ctx context.Context, command agentrun.Command) error {
	if h.gate != nil {
		select {
		case <-h.gate:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	h.mu.Lock()
	h.commands = append(h.commands, command)
	fail, shell := h.fail, h.shell
	h.mu.Unlock()
	if command.Output != nil {
		return shell(ctx, command.Argv[len(command.Argv)-1], command.Output)
	}
	return fail
}

func (h *host) writes(lines string) {
	h.mu.Lock()
	agent := h.process.agent
	h.mu.Unlock()
	_, _ = io.WriteString(agent, lines)
}

func (h *host) die() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.process.kill()
}

func (h *host) ran(verb string) (commands []agentrun.Command) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, command := range h.commands {
		if slices.Contains(command.Argv, verb) {
			commands = append(commands, command)
		}
	}
	return commands
}

type process struct {
	net.Conn
	host   *host
	agent  net.Conn
	kill   func()
	last   chan struct{}
	exited chan struct{}
	out    chan []byte
	rest   []byte
	once   sync.Once
	closed chan struct{}
}

func (p *process) Write(line []byte) (int, error) {
	if p.host.stops != nil && bytes.Contains(line, []byte(acp.AgentMethodSessionCancel)) {
		<-p.host.stops
	}
	return p.Conn.Write(line)
}

func (p *process) Wait() error {
	<-p.exited
	return errors.New("signal: killed")
}

func (p *process) End(ctx context.Context) error {
	p.kill()
	if p.last != nil {
		select {
		case <-p.last:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	<-p.exited
	return nil
}

func (p *process) Tree() (journal.ProcessTree, error) {
	if p.host.tree == nil {
		return journal.ProcessTree{}, nil
	}
	return p.host.tree()
}

var _ io.ReadWriteCloser = (*process)(nil)

type daemon struct {
	mu           sync.Mutex
	states       []agentrun.State
	got          []journal.End
	waits        []launcherwire.SavedWait
	reports      []string
	down         bool
	away         error
	receipt      string
	refusal      string
	onEnd        func()
	onReport     func()
	onChange     func(agentrun.State)
	answerReport func(launcherwire.SavedReport) (int, string, error)
	answerWait   func(launcherwire.SavedWait) (int, string, error)
	takes        agentrun.Orders

	sendTakes, waitTakes time.Duration
}

var (
	errDown = errors.New("the daemon is down")
	errAway = errors.New("Dispatch is away")
)

const receipt = "{\"id\": \"r1\", \"status\": \"historical\"}\n"

func (d *daemon) set(change func(*daemon)) {
	d.mu.Lock()
	defer d.mu.Unlock()
	change(d)
}

func (d *daemon) dispatchAway(away bool) {
	d.set(func(d *daemon) {
		if d.away = nil; away {
			d.away = errAway
		}
	})
}

func (d *daemon) last() agentrun.State {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.states) == 0 {
		return agentrun.State{}
	}
	return d.states[len(d.states)-1]
}

func (d *daemon) all() []agentrun.State {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.states)
}

func (d *daemon) orders() agentrun.Orders {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.takes
}

func (d *daemon) Opened(orders agentrun.Orders) {
	d.set(func(d *daemon) { d.takes = orders })
}

func (d *daemon) ends() []journal.End {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.got)
}

func after(ctx context.Context, takes time.Duration) error {
	select {
	case <-time.After(takes):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (d *daemon) TurnEnded(_ context.Context, end journal.End) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.down {
		return errDown
	}
	if d.onEnd != nil {
		d.onEnd()
	}
	d.got = append(d.got, end)
	return nil
}

func (d *daemon) sent() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.reports)
}

func (d *daemon) Send(ctx context.Context, key string, request launcherwire.SavedRequest) (int, string, error) {
	if wait, is := request.(launcherwire.SavedWait); is {
		d.mu.Lock()
		takes := d.waitTakes
		d.mu.Unlock()
		if err := after(ctx, takes); err != nil {
			return 0, "", err
		}
		return d.takeWait(wait)
	}
	report := request.(launcherwire.SavedReport)
	d.mu.Lock()
	d.reports = append(d.reports, key)
	takes := d.sendTakes
	d.mu.Unlock()
	if err := after(ctx, takes); err != nil {
		return 0, "", err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.onReport != nil {
		d.onReport()
	}
	if d.away != nil {
		return 0, "", d.away
	}
	if d.answerReport != nil {
		return d.answerReport(report)
	}
	if d.refusal != "" {
		return 409, d.refusal, nil
	}
	return 200, cmp.Or(d.receipt, receipt), nil
}

func (d *daemon) takeWait(wait launcherwire.SavedWait) (int, string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.waits = append(d.waits, wait)
	if d.away != nil {
		return 0, "", d.away
	}
	if d.answerWait != nil {
		return d.answerWait(wait)
	}
	return 200, `{"task_wait":{}}`, nil
}

func (d *daemon) Changed(state agentrun.State) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.states = append(d.states, state)
	if d.onChange != nil {
		d.onChange(state)
	}
}

func pass(d time.Duration) {
	time.Sleep(d)
	synctest.Wait()
}

func wantStarted(t *testing.T, answer launcherwire.TurnAnswer, turn string) {
	t.Helper()
	started, ok := answer.(launcherwire.TurnStarted)
	if !ok || started.Turn != turn || started.Proof != launcherwire.ProofTurn {
		t.Fatalf("got the answer %+v, want started with the proof turn and the turn %s", answer, turn)
	}
}

func wantRefused(t *testing.T, answer launcherwire.TurnAnswer, code launcherwire.Refusal) {
	t.Helper()
	if refused, ok := answer.(launcherwire.TurnRefused); !ok || refused.Code != code {
		t.Fatalf("got the answer %+v, want refused with %s", answer, code)
	}
}

func wantStop(t *testing.T, answer launcherwire.StopAnswer, state launcherwire.StopOutcome) {
	t.Helper()
	if result, ok := answer.(launcherwire.StopResult); !ok || result.State != state {
		t.Fatalf("got the answer %+v, want %s", answer, state)
	}
}

func wantPrompts(t *testing.T, r *rig, want ...string) {
	t.Helper()
	got := r.prompts()
	if len(got) != len(want) {
		t.Fatalf("the program got %d prompts, want %d: %q", len(got), len(want), got)
	}
	for i, part := range want {
		if !strings.Contains(got[i], part) {
			t.Fatalf("prompt %d is %q, want it to hold %q", i+1, got[i], part)
		}
	}
}

func wantReasons(t *testing.T, r *rig, want ...launcherwire.EndReason) {
	t.Helper()
	var got []launcherwire.EndReason
	for _, end := range r.daemon.ends() {
		got = append(got, end.Reason)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("the daemon got the ends %q, want %q", got, want)
	}
}

var firstLaunch = journal.Launch{Issue: "LEG-7", Task: "build", Attempt: "a1", Number: 1, BindingID: "b1"}
