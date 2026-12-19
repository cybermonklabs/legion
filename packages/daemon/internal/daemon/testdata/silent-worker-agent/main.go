// Command silent-worker-agent is the scripted agent of the silent-worker-stopped proof
// (packages/daemon/internal/daemon/silent_worker_stopped_live_test.go): the agent command that
// proof's Sandbox runtime names (sandbox.Options.Agent), so the real `legion worker-shim` the
// launch adapter execs starts it as its Oh My Pi and speaks Oh My Pi's RPC frames with it over its
// stdin and stdout. The driver builds it from this checkout with
// `go build ./internal/daemon/testdata/silent-worker-agent/` (run in packages/daemon); it runs no
// copy of the test binary.
//
// Only the agent's inputs to the protocol are scripted. Each process:
//
//  1. reads its session: on a resume (`--resume=<file>`, or `--resume <id>`), the session id the
//     session file holds; on a new session, an id of its own (or the one `--session-id` names),
//     written as the first line of a session file of its own under the directory --sessions names;
//  2. tells the driver's control endpoint (--control) its pid, its parent's pid, which is the
//     shim's, its session and whether it resumed;
//  3. registers with POST /legion/v1/claims/register on this daemon's contract
//     (api.DaemonAPIVersion()), with the boot token LEGION_BOOT_TOKEN_FILE names, which it never
//     prints;
//  4. tells the idle rig's own service (--rig, POST /agent/registered) the claim and the session
//     file, which writes the file's omp_session_files row, as the rig's stand-in agent does, so the
//     pod's launcher finds the session it resumes;
//  5. reports ready (POST /legion/v1/claims/ready);
//  6. answers the shim's frames until its stdin ends: negotiate_protocol with success; get_state
//     with isStreaming true only while a scripted turn of its own runs; every prompt only after the
//     driver's action for it (POST /agent/prompt, keyed by the prompt's request id, which is new
//     for every send), which is one of:
//     - silent: the prompt answered with success: true, and nothing more;
//     - refuse: the prompt answered with success: false and an error;
//     - take-turn: the prompt answered with success: true, then agent_start, then, once the driver
//     ends the turn (POST /agent/turn returns), agent_end and prompt_result with agentInvoked true;
//     and, outside any prompt, the driver's signals (GET /agent/signal), each one of:
//     - own-turn: agent_start, then, once the driver ends the turn, agent_end, with no prompt held
//     and no delivery named. An own turn the driver signals while the process holds a prompt
//     starts once that prompt is answered;
//     - late-turn: the turn of the prompt the process last answered silent, which Oh My Pi starts
//     once an admitted prompt's pre-turn work is over: agent_start, then, once the driver ends the
//     turn, agent_end and that prompt's prompt_result with agentInvoked true;
//     - no-turn-result: that prompt's prompt_result with agentInvoked false and status completed,
//     Oh My Pi's completion of an admitted prompt that finished locally, an extension's command
//     that started no turn (omp://rpc.md, the prompt payload).
//     Neither of the last two writes anything where no prompt answered silent waits for its
//     completion, or where a turn runs. A handoff is refused, since the proof asks for none.
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// The actions the driver answers a prompt with, and the signals it sends outside a prompt.
const (
	actionSilent       = "silent"
	actionRefuse       = "refuse"
	actionTakeTurn     = "take-turn"
	signalOwnTurn      = "own-turn"
	signalLateTurn     = "late-turn"
	signalNoTurnResult = "no-turn-result"
)

// refusal is the error a refused prompt carries. It carries no code: Oh My Pi's one code for a
// prompt is session_busy, and this agent is not busy when it refuses.
const refusal = "the scripted agent refuses this prompt"

// callBound is how long one call to the daemon, the rig or the driver may take, beside the calls
// the driver holds open for as long as it wants: a prompt's action, a turn's end and a signal.
const callBound = 30 * time.Second

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "silent-worker-agent:", err)
		os.Exit(1)
	}
}

// agent is one process: what it read of its launch, its connection to the shim, and its turn.
type agent struct {
	control, rig, daemon string
	issue, role          string
	generation           uint64
	client               *http.Client
	out                  *shimwire.Writer

	// mu guards what the prompt goroutine, the signal goroutine and the frame reader share: the
	// scripted turn running (nil when none), how many prompts are held unanswered, an own turn the
	// driver signalled while one was held, and the request id of the prompt last answered silent,
	// which no turn or result has completed since ("" when none).
	mu         sync.Mutex
	turn       *turn
	held       int
	ownWaiting bool
	acked      string
}

// turn is a scripted turn: the request id of the prompt it is the turn of, "" for an own turn.
type turn struct{ prompt string }

// session is the session a process runs: its id, its file, and whether the launch resumed it.
type session struct {
	id, file string
	resumed  bool
}

func run() error {
	a := &agent{client: &http.Client{}, out: shimwire.NewWriter(os.Stdout),
		issue: os.Getenv("LEGION_ISSUE"), role: os.Getenv("LEGION_ROLE"), daemon: os.Getenv("LEGION_DAEMON_URL")}
	generation, err := strconv.ParseUint(os.Getenv("LEGION_GENERATION"), 10, 64)
	if err != nil {
		return fmt.Errorf("LEGION_GENERATION %q: %w", os.Getenv("LEGION_GENERATION"), err)
	}
	a.generation = generation
	var sessions, resume, named string
	args := os.Args[1:]
	for i := 0; i < len(args); i++ {
		arg := args[i]
		next := func() string {
			if i+1 < len(args) {
				i++
				return args[i]
			}
			return ""
		}
		switch {
		case arg == "--control":
			a.control = next()
		case arg == "--rig":
			a.rig = next()
		case arg == "--sessions":
			sessions = next()
		case strings.HasPrefix(arg, "--resume="):
			resume = strings.TrimPrefix(arg, "--resume=")
		case arg == "--resume":
			resume = next()
		case arg == "--session-id":
			named = next()
		}
	}
	switch {
	case a.control == "" || a.rig == "" || sessions == "":
		return fmt.Errorf("no --control (%q), --rig (%q) or --sessions (%q) in %v", a.control, a.rig, sessions, os.Args)
	case a.issue == "" || a.role == "" || a.daemon == "":
		return fmt.Errorf("no LEGION_ISSUE (%q), LEGION_ROLE (%q) or LEGION_DAEMON_URL (%q) in the environment", a.issue, a.role, a.daemon)
	}
	s, err := readSession(sessions, resume, named, a.issue, a.role)
	if err != nil {
		return err
	}
	if err := a.post(a.control+"/agent/start", map[string]any{
		"issue": a.issue, "role": a.role, "generation": a.generation, "pid": os.Getpid(), "ppid": os.Getppid(),
		"session": s.id, "sessionFile": s.file, "resumed": s.resumed,
	}, nil); err != nil {
		return fmt.Errorf("tell the driver this process started: %w", err)
	}
	registered, err := a.register(s)
	if err != nil {
		return err
	}
	if err := a.post(a.rig+"/agent/registered", map[string]any{
		"pod": a.issue, "role": a.role, "claim": string(registered.ClaimToken), "secret": registered.Secret,
		"session": s.id, "sessionFile": s.file,
	}, nil); err != nil {
		return fmt.Errorf("tell the rig the session's file: %w", err)
	}
	if err := a.post(a.daemon+"/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: registered.ClaimToken, SessionID: s.id, Secret: registered.Secret, Generation: a.generation,
	}, nil); err != nil {
		return fmt.Errorf("report ready: %w", err)
	}
	fmt.Fprintf(os.Stderr, "silent-worker-agent: %s/%s generation %d, pid %d, session %s (resumed %t), ready\n",
		a.issue, a.role, a.generation, os.Getpid(), s.id, s.resumed)
	prompts := make(chan shimwire.Prompt, 16)
	go a.answer(prompts)
	go a.signals()
	return a.read(prompts)
}

// readSession is the session this launch runs. A resume names the session's file, or its id, whose
// file is the one under sessions that a new session of that id writes; either way the id is read
// back from the file, whose first line a new session wrote. A new session takes the id named, or
// one of its own, and writes its file.
func readSession(sessions, resume, named, issue, role string) (session, error) {
	if resume != "" {
		file := resume
		if !filepath.IsAbs(file) {
			file = filepath.Join(sessions, resume+".jsonl")
		}
		body, err := os.ReadFile(file)
		if err != nil {
			return session{}, fmt.Errorf("read the session %s it resumes: %w", resume, err)
		}
		line, _, _ := bytes.Cut(body, []byte("\n"))
		var header struct{ ID string }
		if err := json.Unmarshal(line, &header); err != nil || header.ID == "" {
			return session{}, fmt.Errorf("the session file %s names no session id (%v)", file, err)
		}
		return session{id: header.ID, file: file, resumed: true}, nil
	}
	id := named
	if id == "" {
		var random [6]byte
		if _, err := rand.Read(random[:]); err != nil {
			return session{}, err
		}
		id = "silent-" + strings.ToLower(issue) + "-" + role + "-" + hex.EncodeToString(random[:])
	}
	if err := os.MkdirAll(sessions, 0o700); err != nil {
		return session{}, err
	}
	file := filepath.Join(sessions, id+".jsonl")
	header, err := json.Marshal(map[string]string{"type": "session", "id": id})
	if err != nil {
		return session{}, err
	}
	if err := os.WriteFile(file, append(header, '\n'), 0o600); err != nil {
		return session{}, fmt.Errorf("write the session file: %w", err)
	}
	return session{id: id, file: file}, nil
}

// register registers the session with the daemon on this daemon's contract, with the boot token its
// launch wrote. A call the daemon did not answer is made again for a while: the pod's launcher
// starts the shim, and the shim this process, as soon as the daemon has acknowledged the shim.
func (a *agent) register(s session) (claim.RegisterResponse, error) {
	path := os.Getenv("LEGION_BOOT_TOKEN_FILE")
	token, err := os.ReadFile(path)
	if err != nil {
		return claim.RegisterResponse{}, fmt.Errorf("read the boot token LEGION_BOOT_TOKEN_FILE names (%s): %w", path, err)
	}
	request := claim.RegisterRequest{BootToken: strings.TrimSpace(string(token)), SessionID: s.id, OmpSessionFile: s.file,
		AgentID: "silent-worker-agent", PluginContract: api.DaemonAPIVersion()}
	var registered claim.RegisterResponse
	for attempt := 1; ; attempt++ {
		err := a.post(a.daemon+"/legion/v1/claims/register", request, &registered)
		var refused *statusError
		if err == nil || errors.As(err, &refused) && refused.status < 500 || attempt == 20 {
			if err != nil {
				return claim.RegisterResponse{}, fmt.Errorf("register: %w", err)
			}
			return registered, nil
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// read takes the shim's frames until its stdin ends, answering each at once but a prompt, which
// goes to the prompt goroutine (answer) so that a get_state the daemon asks meanwhile is still
// answered.
func (a *agent) read(prompts chan<- shimwire.Prompt) error {
	in := shimwire.NewReader(os.Stdin)
	for {
		line, err := in.ReadLine()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read the shim's frames: %w", err)
		}
		frame, err := shimwire.Decode(line)
		if err != nil {
			fmt.Fprintf(os.Stderr, "silent-worker-agent: ignoring a frame that does not decode: %v\n", err)
			continue
		}
		switch f := frame.(type) {
		case shimwire.NegotiateProtocol:
			err = a.out.WriteFrame(shimwire.Response{ID: f.ID, Command: shimwire.TypeNegotiateProtocol, Success: true})
		case shimwire.GetState:
			a.mu.Lock()
			streaming := a.turn != nil
			a.mu.Unlock()
			data, _ := json.Marshal(shimwire.StateData{IsStreaming: &streaming})
			err = a.out.WriteFrame(shimwire.Response{ID: f.ID, Command: shimwire.TypeGetState, Success: true, Data: data})
		case shimwire.Prompt:
			a.mu.Lock()
			a.held++
			a.mu.Unlock()
			prompts <- f
		case shimwire.Handoff:
			err = a.out.WriteFrame(shimwire.Response{ID: f.ID, Command: shimwire.TypeHandoff, Success: false, Error: "the scripted agent makes no handoff"})
		default:
			fmt.Fprintf(os.Stderr, "silent-worker-agent: ignoring a %s frame\n", frame.FrameType())
		}
		if err != nil {
			return fmt.Errorf("answer the shim: %w", err)
		}
	}
}

// answer answers each prompt, in the order the shim forwarded them, with the driver's action for it.
func (a *agent) answer(prompts <-chan shimwire.Prompt) {
	for p := range prompts {
		if err := a.answerOne(p); err != nil {
			fmt.Fprintln(os.Stderr, "silent-worker-agent:", err)
			os.Exit(1)
		}
	}
}

// answerOne answers p with the driver's action for it, which the driver gives when it has read
// what it reads at the prompt's arrival, so the call has no bound of its own. The prompt is answered
// before a turn starts, and an own turn the driver signalled while it was held starts once it is.
func (a *agent) answerOne(p shimwire.Prompt) error {
	var action struct{ Action string }
	if err := a.postUnder(context.Background(), 0, a.control+"/agent/prompt", map[string]any{
		"issue": a.issue, "role": a.role, "generation": a.generation, "pid": os.Getpid(), "id": p.ID, "delivery": p.DeliveryID,
	}, &action); err != nil {
		return fmt.Errorf("ask the driver what to do with prompt %s: %w", p.ID, err)
	}
	response := shimwire.Response{ID: p.ID, Command: shimwire.TypePrompt, Success: true}
	switch action.Action {
	case actionSilent, actionTakeTurn:
	case actionRefuse:
		response.Success, response.Error = false, refusal
	default:
		return fmt.Errorf("the driver answered prompt %s with %q, no action of this agent's", p.ID, action.Action)
	}
	if err := a.out.WriteFrame(response); err != nil {
		return err
	}
	a.mu.Lock()
	a.held--
	if action.Action == actionSilent {
		a.acked = p.ID
	}
	starts := false
	switch {
	case action.Action == actionTakeTurn:
		a.turn, starts = &turn{prompt: p.ID}, true
	case a.ownWaiting && a.held == 0 && a.turn == nil:
		a.ownWaiting = false
		a.turn, starts = &turn{}, true
	}
	a.mu.Unlock()
	if starts {
		return a.runTurn()
	}
	return nil
}

// signals waits on the driver's signals for this process for as long as it runs, and acts on each:
// own-turn (ownTurn), late-turn (lateTurn) and no-turn-result (noTurnResult).
func (a *agent) signals() {
	for {
		var signal struct{ Signal string }
		query := url.Values{"pid": {strconv.Itoa(os.Getpid())}}
		if err := a.get(a.control+"/agent/signal?"+query.Encode(), &signal); err != nil {
			time.Sleep(250 * time.Millisecond)
			continue
		}
		var err error
		switch signal.Signal {
		case signalOwnTurn:
			err = a.ownTurn()
		case signalLateTurn:
			err = a.lateTurn()
		case signalNoTurnResult:
			err = a.noTurnResult()
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "silent-worker-agent:", err)
			os.Exit(1)
		}
	}
}

// ownTurn starts a turn of the process's own at once where it holds no prompt and runs no turn,
// and once the held prompt is answered where it holds one (answerOne).
func (a *agent) ownTurn() error {
	a.mu.Lock()
	start := false
	switch {
	case a.turn != nil:
		fmt.Fprintln(os.Stderr, "silent-worker-agent: an own turn was signalled while a turn runs; it starts none")
	case a.held > 0:
		a.ownWaiting = true
	default:
		a.turn = &turn{}
		start = true
	}
	a.mu.Unlock()
	if !start {
		return nil
	}
	return a.runTurn()
}

// lateTurn starts the turn of the prompt the process last answered silent (agent.acked), as Oh My
// Pi starts an admitted prompt's turn once its pre-turn work is over, however long after the
// acknowledgement: that prompt's result follows the turn's end (runTurn).
func (a *agent) lateTurn() error {
	a.mu.Lock()
	prompt := a.acked
	start := prompt != "" && a.turn == nil
	if start {
		a.turn, a.acked = &turn{prompt: prompt}, ""
	}
	a.mu.Unlock()
	if !start {
		fmt.Fprintln(os.Stderr, "silent-worker-agent: a late turn was signalled with no prompt answered silent waiting, or while a turn runs; it starts none")
		return nil
	}
	return a.runTurn()
}

// noTurnResult completes the prompt the process last answered silent (agent.acked) with its
// prompt_result, agentInvoked false and status completed: Oh My Pi's word that the admitted prompt
// finished locally, an extension's command that started no turn (omp://rpc.md, the prompt
// payload). The shim ends its record of the delivery on that result (shimwire.Dedupe), so the
// daemon's next send of the task reaches this process again.
func (a *agent) noTurnResult() error {
	a.mu.Lock()
	prompt := a.acked
	write := prompt != "" && a.turn == nil
	if write {
		a.acked = ""
	}
	a.mu.Unlock()
	if !write {
		fmt.Fprintln(os.Stderr, "silent-worker-agent: a result with no turn was signalled with no prompt answered silent waiting, or while a turn runs; it writes none")
		return nil
	}
	return a.out.WriteFrame(shimwire.PromptResult{ID: prompt, AgentInvoked: false, Status: shimwire.PromptStatusCompleted})
}

// runTurn runs the scripted turn the caller set: agent_start, then, once the driver ends it,
// agent_end and, for a prompt's turn, that prompt's result. The caller sets the turn just before
// agent_start and this clears it just before agent_end, so get_state reads the agent as streaming
// for that turn and at no other time.
func (a *agent) runTurn() error {
	a.mu.Lock()
	t := a.turn
	a.mu.Unlock()
	if err := a.out.WriteFrame(shimwire.AgentStart{}); err != nil {
		return err
	}
	if err := a.postUnder(context.Background(), 0, a.control+"/agent/turn", map[string]any{
		"issue": a.issue, "role": a.role, "pid": os.Getpid(), "prompt": t.prompt,
	}, nil); err != nil {
		return fmt.Errorf("wait for the driver to end the turn: %w", err)
	}
	a.mu.Lock()
	a.turn = nil
	a.mu.Unlock()
	if err := a.out.WriteFrame(shimwire.AgentEnd{}); err != nil {
		return err
	}
	if t.prompt == "" {
		return nil
	}
	return a.out.WriteFrame(shimwire.PromptResult{ID: t.prompt, AgentInvoked: true})
}

// statusError is an answer of status 300 or above.
type statusError struct {
	path   string
	status int
	body   []byte
}

func (e *statusError) Error() string { return fmt.Sprintf("%s = %d %s", e.path, e.status, e.body) }

func (a *agent) post(target string, body, answer any) error {
	return a.postUnder(context.Background(), callBound, target, body, answer)
}

// postUnder posts body to target and decodes the answer into answer, where it is not nil, within
// bound, or with no bound of its own where bound is 0.
func (a *agent) postUnder(ctx context.Context, bound time.Duration, target string, body, answer any) error {
	encoded, err := json.Marshal(body)
	if err != nil {
		return err
	}
	if bound > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, bound)
		defer cancel()
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(encoded))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	return a.do(request, answer)
}

func (a *agent) get(target string, answer any) error {
	request, err := http.NewRequestWithContext(context.Background(), http.MethodGet, target, nil)
	if err != nil {
		return err
	}
	return a.do(request, answer)
}

func (a *agent) do(request *http.Request, answer any) error {
	response, err := a.client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	read, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return err
	}
	if response.StatusCode >= 300 {
		return &statusError{path: request.URL.Path, status: response.StatusCode, body: read}
	}
	if answer == nil || len(bytes.TrimSpace(read)) == 0 {
		return nil
	}
	return json.Unmarshal(read, answer)
}
