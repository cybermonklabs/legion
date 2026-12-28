// Command silent-worker-agent is the scripted agent of the silent-worker-stopped proof
// (packages/daemon/internal/daemon/silent_worker_stopped_live_test.go): the agent command that
// proof's Sandbox runtime names (sandbox.Options.Agent), so the real `legion worker-shim` the
// launch adapter execs starts it as its Oh My Pi and speaks Oh My Pi's RPC frames with it over its
// stdin and stdout. The driver builds it from this checkout with
// `go build ./internal/daemon/testdata/silent-worker-agent/` (run in packages/daemon).
//
// Only the agent's inputs to the protocol are scripted. Each process:
//
//  1. reads its session: on a resume (`--resume=<file>`, `--resume=<id>` or `--resume <id>`), the
//     session id the session file holds; on a new session, the id `--session-id` names or one of
//     its own, written as the first line of a session file under the directory --sessions names;
//  2. tells the driver's control endpoint (--control) its pid, its parent's pid, which is the
//     shim's, its session and whether it resumed;
//  3. registers with POST /legion/v1/claims/register on this daemon's contract
//     (api.DaemonAPIVersion()), with the boot token LEGION_BOOT_TOKEN_FILE names, which it never
//     prints;
//  4. tells the idle rig's own service (--rig, POST /agent/registered) the claim and the session
//     file, which writes the file's omp_session_files row, so the pod's launcher finds the session
//     it resumes;
//  5. reports ready (POST /legion/v1/claims/ready);
//  6. answers the shim's frames until its stdin ends: negotiate_protocol with success; get_state
//     with isStreaming true only while a scripted turn runs; a handoff with a refusal; and every
//     prompt only after the driver's action for it (POST /agent/prompt), one of:
//     - silent: the prompt answered with success: true, and nothing more;
//     - refuse: the prompt answered with success: false and an error that carries no code;
//     - take-turn: the prompt answered with success: true, then agent_start, then, once the driver
//     ends the turn (POST /agent/turn returns), agent_end and prompt_result with agentInvoked true.
//
// Outside any prompt it acts on the driver's signals (GET /agent/signal), each one of:
//   - own-turn: agent_start, then, once the driver ends the turn, agent_end, naming no delivery;
//     signalled while the process holds a prompt, it starts once that prompt is answered;
//   - late-turn: the turn of the prompt the process last answered silent, as Oh My Pi starts an
//     admitted prompt's turn once its pre-turn work is over: agent_start, then, once the driver ends
//     the turn, agent_end and that prompt's prompt_result with agentInvoked true;
//   - no-turn-result: that prompt's prompt_result with agentInvoked false and status completed, Oh
//     My Pi's completion of an admitted prompt that finished locally and started no turn.
//
// Neither of the last two writes anything where no prompt answered silent waits for its
// completion, or where a turn runs.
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

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
)

const (
	actionSilent       = "silent"
	actionRefuse       = "refuse"
	actionTakeTurn     = "take-turn"
	signalOwnTurn      = "own-turn"
	signalLateTurn     = "late-turn"
	signalNoTurnResult = "no-turn-result"
)

const refusal = "the scripted agent refuses this prompt"

const callBound = 30 * time.Second

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "silent-worker-agent:", err)
		os.Exit(1)
	}
}

type agent struct {
	control, rig, daemon string
	issue, role          string
	generation           uint64
	client               *http.Client
	out                  *shimwire.Writer

	mu         sync.Mutex
	turn       *turn
	held       int
	ownWaiting bool
	acked      string
}

type turn struct{ prompt string }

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

func (a *agent) answer(prompts <-chan shimwire.Prompt) {
	for p := range prompts {
		if err := a.answerOne(p); err != nil {
			fmt.Fprintln(os.Stderr, "silent-worker-agent:", err)
			os.Exit(1)
		}
	}
}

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

type statusError struct {
	path   string
	status int
	body   []byte
}

func (e *statusError) Error() string { return fmt.Sprintf("%s = %d %s", e.path, e.status, e.body) }

func (a *agent) post(target string, body, answer any) error {
	return a.postUnder(context.Background(), callBound, target, body, answer)
}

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
