package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	acp "github.com/coder/acp-go-sdk"
	"github.com/spf13/cobra"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
)

func init() { registerHarnessCommand(newHarnessClientCommand) }

// clientFlags name the agent `legion harness client` talks to: a gateway's listener and the token
// it takes, or a command whose stdin and stdout carry ACP.
type clientFlags struct {
	connect   string
	tokenFile string
	agent     string
	legion    bool
}

// newHarnessClientCommand is `legion harness client`: one ACP connection driven from the command
// line, for the methods no stock client sends and for scripts.
func newHarnessClientCommand(stdout, stderr io.Writer) *cobra.Command {
	var (
		flags    clientFlags
		requests []clientRequest
	)
	cmd := &cobra.Command{
		Use:   "client (--connect HOST:PORT --token-file FILE | --agent COMMAND) [--legion] REQUEST...",
		Short: "send ACP requests to the harness, one after another on one connection, and print every message the harness sends",
		Long: `Send ACP requests to the harness, one after another on one connection, and print every message the
harness sends on stdout, one JSON object a line.

Each REQUEST is one argument, a method and its params as JSON:
  'session/new {"cwd":"/w","mcpServers":[]}'
In the JSON, $N.path is the value at the dotted path of request N's result, N counting from 1.
Outside a string, or as a string of its own ("sessionId":"$1.sessionId"), the reference becomes
the value; inside a longer string it becomes the value's text. A key that holds dots, such as
dev.theorem.legion/load, is one step of a path. Write \u0024 for a $ that names no request.

The client initializes (opting in to Legion's extensions with --legion), authenticates with the
token file's token over --connect, then sends each request once the one before it is answered. It
answers each request of the harness with "method not found". It exits 0 when every request got a
result, 1 at the first error, and 2 for bad arguments.`,
		Args: func(_ *cobra.Command, args []string) error {
			var err error
			requests, err = flags.requests(args)
			return err
		},
	}
	cmd.Flags().StringVar(&flags.connect, "connect", "", "the address of a gateway's listener (legion harness run or gateway --listen)")
	cmd.Flags().StringVar(&flags.tokenFile, "token-file", "", "the file holding this caller's token for the --connect listener")
	cmd.Flags().StringVar(&flags.agent, "agent", "", `a command, run by /bin/sh, that serves ACP on its stdin and stdout, such as "legion harness run --stdio --stdio-actor person:owner@example.com --config harness.yaml"`)
	cmd.Flags().BoolVar(&flags.legion, "legion", false, "opt in to Legion's ACP extensions at initialize, as the daemon and Dispatch do")
	cmd.RunE = runs(func(ctx context.Context, _ []string) int {
		return runHarnessClient(ctx, flags, requests, stdout, stderr)
	})
	return cmd
}

// requests reads args as the requests to send, refusing flags that name no agent or two, and any
// request that is not METHOD JSON or names a request that does not come before it.
func (f clientFlags) requests(args []string) ([]clientRequest, error) {
	switch {
	case f.connect != "" && f.agent != "":
		return nil, usageError{errors.New("--connect and --agent each name an agent: name one")}
	case f.connect == "" && f.agent == "":
		return nil, usageError{errors.New("name the agent: --connect HOST:PORT with --token-file, or --agent COMMAND")}
	case f.connect != "" && f.tokenFile == "":
		return nil, usageError{errors.New("--connect needs --token-file: a gateway's listener serves a client that authenticates with its token")}
	case f.agent != "" && f.tokenFile != "":
		return nil, usageError{errors.New("--token-file is for --connect: an agent the client starts serves it without a token")}
	case len(args) == 0:
		return nil, usageError{errors.New("no REQUEST: give one or more, each as METHOD JSON")}
	}
	if f.connect != "" {
		if _, _, err := net.SplitHostPort(f.connect); err != nil {
			return nil, usageError{fmt.Errorf("--connect %q is no HOST:PORT: %v", f.connect, err)}
		}
	}
	requests := make([]clientRequest, len(args))
	for i, arg := range args {
		r, err := parseClientRequest(i+1, arg)
		if err != nil {
			return nil, usageError{err}
		}
		requests[i] = r
	}
	return requests, nil
}

// clientRequest is one REQUEST: its method, and its params as written, cut at each reference.
type clientRequest struct {
	method string
	params []paramPart
}

// paramPart is text of a request's JSON as written, or a reference to an earlier result.
type paramPart struct {
	text string
	ref  *resultRef
	// inString says the reference stands inside a longer JSON string, which takes the value's text.
	inString bool
}

// resultRef is $N.path: the value at path of request N's result.
type resultRef struct {
	written string
	request int
	path    []string
}

// referenceExpr is a reference: `$`, the request's number, then the steps of its path. A step holds
// no dot, so `$1.sessionId.` in a sentence ends before the full stop.
const referenceExpr = `\$([0-9]+)((?:\.[A-Za-z0-9_/-]+)*)`

var (
	referenceIn    = regexp.MustCompile(referenceExpr)
	referenceAt    = regexp.MustCompile(`^` + referenceExpr)
	referenceWhole = regexp.MustCompile(`^` + referenceExpr + `$`)
)

// parseClientRequest reads arg, request n, as METHOD JSON. Each reference names a request before
// n, and the JSON parses once each reference stands for a value.
func parseClientRequest(n int, arg string) (clientRequest, error) {
	arg = strings.TrimSpace(arg)
	split := strings.IndexFunc(arg, unicode.IsSpace)
	if split < 0 {
		return clientRequest{}, fmt.Errorf("request %d %q is not METHOD JSON", n, arg)
	}
	r := clientRequest{method: arg[:split], params: cutReferences(strings.TrimSpace(arg[split:]))}
	for _, p := range r.params {
		if p.ref != nil && (p.ref.request < 1 || p.ref.request >= n) {
			return clientRequest{}, fmt.Errorf("request %d: %s names no request before it", n, p.ref.written)
		}
	}
	params, err := r.expand(func(*resultRef) (json.RawMessage, error) { return json.RawMessage("0"), nil })
	if err != nil {
		return clientRequest{}, fmt.Errorf("request %d: %v", n, err)
	}
	var v any
	if err := json.Unmarshal(params, &v); err != nil {
		return clientRequest{}, fmt.Errorf("request %d: its JSON does not parse: %v", n, err)
	}
	return r, nil
}

// cutReferences cuts js at each reference: one that is a whole JSON string or stands outside any
// string becomes the value, and one inside a longer string becomes the value's text there.
func cutReferences(js string) []paramPart {
	var parts []paramPart
	from := 0
	cut := func(at, to int, written string, loc []int, inString bool) {
		parts = append(parts, paramPart{text: js[from:at]}, paramPart{ref: newResultRef(written, loc), inString: inString})
		from = to
	}
	for i := 0; i < len(js); {
		switch js[i] {
		case '"':
			end, closed := stringEnd(js, i)
			if !closed {
				i = end
				continue
			}
			body := js[i+1 : end-1]
			if loc := referenceWhole.FindStringSubmatchIndex(body); loc != nil {
				cut(i, end, body, loc, false)
			} else {
				for _, loc := range referenceIn.FindAllStringSubmatchIndex(body, -1) {
					cut(i+1+loc[0], i+1+loc[1], body, loc, true)
				}
			}
			i = end
		case '$':
			loc := referenceAt.FindStringSubmatchIndex(js[i:])
			if loc == nil {
				i++
				continue
			}
			cut(i, i+loc[1], js[i:], loc, false)
			i += loc[1]
		default:
			i++
		}
	}
	return append(parts, paramPart{text: js[from:]})
}

// stringEnd is the index after the JSON string that opens at js[open], and whether it closes.
func stringEnd(js string, open int) (int, bool) {
	for i := open + 1; i < len(js); i++ {
		switch js[i] {
		case '\\':
			i++
		case '"':
			return i + 1, true
		}
	}
	return len(js), false
}

// newResultRef is the reference loc, a match of referenceExpr in s, locates.
func newResultRef(s string, loc []int) *resultRef {
	r := &resultRef{written: s[loc[0]:loc[1]]}
	if n, err := strconv.Atoi(s[loc[2]:loc[3]]); err == nil {
		r.request = n
	}
	if loc[5] > loc[4] {
		r.path = strings.Split(s[loc[4]+1:loc[5]], ".")
	}
	return r
}

// expand is the request's params, each reference replaced by what value answers for it.
func (r clientRequest) expand(value func(*resultRef) (json.RawMessage, error)) (json.RawMessage, error) {
	var b bytes.Buffer
	for _, p := range r.params {
		if p.ref == nil {
			b.WriteString(p.text)
			continue
		}
		v, err := value(p.ref)
		if err != nil {
			return nil, err
		}
		if !p.inString {
			b.Write(v)
			continue
		}
		text := string(v)
		var s string
		if json.Unmarshal(v, &s) == nil {
			text = s
		}
		quoted, err := json.Marshal(text)
		if err != nil {
			return nil, err
		}
		b.Write(quoted[1 : len(quoted)-1])
	}
	return b.Bytes(), nil
}

// in is the value r names among results, those of the requests before r's.
func (r *resultRef) in(results []json.RawMessage) (json.RawMessage, error) {
	if v, ok := atPath(results[r.request-1], r.path); ok {
		return v, nil
	}
	return nil, fmt.Errorf("%s names nothing in the result of request %d", r.written, r.request)
}

// atPath is the value at path in v: an object's key, the longest that some steps joined by dots
// make, or an array's index, step by step.
func atPath(v json.RawMessage, path []string) (json.RawMessage, bool) {
	if len(path) == 0 {
		return v, true
	}
	var object map[string]json.RawMessage
	if json.Unmarshal(v, &object) == nil && object != nil {
		for n := len(path); n > 0; n-- {
			if child, ok := object[strings.Join(path[:n], ".")]; ok {
				if found, ok := atPath(child, path[n:]); ok {
					return found, true
				}
			}
		}
		return nil, false
	}
	var array []json.RawMessage
	if json.Unmarshal(v, &array) != nil {
		return nil, false
	}
	i, err := strconv.Atoi(path[0])
	if err != nil || i < 0 || i >= len(array) {
		return nil, false
	}
	return atPath(array[i], path[1:])
}

// peerEndBound is how long the client waits, once it sent its last request and closed its side,
// for the agent to end its side of the connection and for an agent it started to exit: `legion
// harness run --stdio` releases its leases first. An agent still running then is stopped.
const peerEndBound = 10 * time.Second

func runHarnessClient(ctx context.Context, flags clientFlags, requests []clientRequest, stdout, stderr io.Writer) int {
	stderr = &lockedWriter{w: stderr}
	fail := func(format string, a ...any) int {
		fmt.Fprintf(stderr, "legion harness client: "+format+"\n", a...)
		return 1
	}
	var token string
	if flags.connect != "" {
		var err error
		token, err = readHarnessClientToken(flags.tokenFile)
		if err != nil {
			return fail("%v", err)
		}
	}
	link, err := flags.dial(ctx, stderr)
	if err != nil {
		return fail("%v", err)
	}
	conn := acp.NewConnection(answerNoMethod, link, newPrintingReader(link, stdout, stderr))
	conn.SetLogger(slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: slog.LevelWarn})))
	code := flags.drive(ctx, conn, token, requests, fail)
	_ = link.CloseWrite()
	select {
	case <-conn.Done():
	case <-ctx.Done():
	case <-time.After(peerEndBound):
	}
	if err := link.Close(); err != nil {
		fmt.Fprintf(stderr, "legion harness client: %v\n", err)
	}
	// The link is closed, so the reader stops: nothing reaches stdout after this run.
	<-conn.Done()
	return code
}

func readHarnessClientToken(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read the token: %w", err)
	}
	token := string(bytes.TrimSpace(raw))
	if token == "" {
		return "", fmt.Errorf("the token file %s is empty", path)
	}
	return token, nil
}

func (f clientFlags) initialize(ctx context.Context, conn *acp.Connection, token string) error {
	init := acp.InitializeRequest{ProtocolVersion: acp.ProtocolVersionNumber}
	if f.legion {
		if err := init.ClientCapabilities.Meta.Set(legionacp.KeyExtensions, map[string]int{"version": legionacp.Version}); err != nil {
			return fmt.Errorf("initialize: %w", err)
		}
	}
	if _, err := acp.SendRequest[json.RawMessage](conn, ctx, acp.AgentMethodInitialize, init); err != nil {
		return fmt.Errorf("initialize: %w", err)
	}
	if f.connect != "" {
		auth := acp.AuthenticateRequest{MethodId: legionacp.AuthMethodToken}
		if err := auth.Meta.Set(legionacp.KeyToken, token); err != nil {
			return fmt.Errorf("authenticate: %w", err)
		}
		if _, err := acp.SendRequest[json.RawMessage](conn, ctx, acp.AgentMethodAuthenticate, auth); err != nil {
			return fmt.Errorf("authenticate with the token of %s: %w", f.tokenFile, err)
		}
	}
	return nil
}

// drive sends each request only after it has the preceding request's result.
func (f clientFlags) drive(ctx context.Context, conn *acp.Connection, token string, requests []clientRequest, fail func(string, ...any) int) int {
	if err := f.initialize(ctx, conn, token); err != nil {
		return fail("%v", err)
	}
	results := make([]json.RawMessage, 0, len(requests))
	for i, r := range requests {
		params, err := r.expand(func(ref *resultRef) (json.RawMessage, error) { return ref.in(results) })
		if err != nil {
			return fail("request %d (%s): %v", i+1, r.method, err)
		}
		result, err := acp.SendRequest[json.RawMessage](conn, ctx, r.method, params)
		if err != nil {
			return fail("request %d (%s): %v", i+1, r.method, err)
		}
		if result == nil {
			result = json.RawMessage("null")
		}
		results = append(results, result)
	}
	return 0
}

// answerNoMethod answers every request of the agent: the client serves none.
func answerNoMethod(_ context.Context, method string, _ json.RawMessage) (any, *acp.RequestError) {
	return nil, acp.NewMethodNotFound(method)
}

// clientLink is the client's connection to its agent.
type clientLink interface {
	io.ReadWriter
	// CloseWrite tells the agent that no message follows, so it ends its side once it has answered.
	CloseWrite() error
	// Close ends the link, and an agent the client started with it, and says how such an agent
	// ended when it failed.
	Close() error
}

func (f clientFlags) dial(ctx context.Context, stderr io.Writer) (clientLink, error) {
	if f.agent != "" {
		return startAgent(ctx, f.agent, stderr)
	}
	var d net.Dialer
	nc, err := d.DialContext(ctx, "tcp", f.connect)
	if err != nil {
		return nil, fmt.Errorf("connect: %w", err)
	}
	return nc.(*net.TCPConn), nil
}

// agentProcess is an agent the client started: /bin/sh running its command in a process group of
// its own, whose stdin and stdout carry ACP and whose stderr is the client's.
type agentProcess struct {
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	stdout  io.ReadCloser
	stop    context.CancelFunc
	killed  func() bool
	overdue atomic.Bool
	bound   *time.Timer
}

func startAgent(ctx context.Context, command string, stderr io.Writer) (*agentProcess, error) {
	ctx, stop := context.WithCancel(ctx)
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", command)
	a := &agentProcess{cmd: cmd, stop: stop, killed: procgroup.Configure(cmd)}
	cmd.Stderr = stderr
	var err error
	if a.stdin, err = cmd.StdinPipe(); err == nil {
		a.stdout, err = cmd.StdoutPipe()
	}
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		stop()
		return nil, fmt.Errorf("start the agent: %w", err)
	}
	return a, nil
}

func (a *agentProcess) Read(p []byte) (int, error)  { return a.stdout.Read(p) }
func (a *agentProcess) Write(p []byte) (int, error) { return a.stdin.Write(p) }

// CloseWrite closes the agent's stdin and starts its bound: an agent still running peerEndBound
// later is stopped.
func (a *agentProcess) CloseWrite() error {
	if a.bound == nil {
		a.bound = time.AfterFunc(peerEndBound, func() {
			a.overdue.Store(true)
			a.stop()
		})
	}
	return a.stdin.Close()
}

func (a *agentProcess) Close() error {
	_ = a.CloseWrite()
	err := a.cmd.Wait()
	a.bound.Stop()
	a.stop()
	switch ending := procgroup.Ended(err); {
	case a.overdue.Load() && a.killed():
		return fmt.Errorf("the agent had not exited %s after its stdin closed, so the client stopped it", peerEndBound)
	case ending.Ran():
		return fmt.Errorf("the agent ended with %s", ending)
	}
	return nil
}

// clientMaxLine is the longest message the SDK reads (its own maxBufSize); a longer line ends the
// connection, as the SDK would end it.
const clientMaxLine = 10 << 20

// printingReader is the agent's messages as the SDK reads them, each first printed on out as one
// compact JSON object a line, in the order they arrived. A line that is no JSON is reported on
// diag and not passed on.
type printingReader struct {
	lines   *bufio.Scanner
	out     io.Writer
	diag    io.Writer
	line    bytes.Buffer
	pending []byte
}

func newPrintingReader(in io.Reader, out, diag io.Writer) *printingReader {
	lines := bufio.NewScanner(in)
	lines.Buffer(make([]byte, 0, 64<<10), clientMaxLine)
	return &printingReader{lines: lines, out: out, diag: diag}
}

func (r *printingReader) Read(p []byte) (int, error) {
	for len(r.pending) == 0 {
		if !r.lines.Scan() {
			if err := r.lines.Err(); err != nil {
				if errors.Is(err, bufio.ErrTooLong) {
					fmt.Fprintf(r.diag, "legion harness client: the agent sent a message longer than %d bytes, which ends the connection\n", clientMaxLine)
				}
				return 0, err
			}
			return 0, io.EOF
		}
		raw := bytes.TrimSpace(r.lines.Bytes())
		if len(raw) == 0 {
			continue
		}
		r.line.Reset()
		if err := json.Compact(&r.line, raw); err != nil {
			fmt.Fprintf(r.diag, "legion harness client: the agent sent a line that is no JSON (%v): %.200q\n", err, raw)
			continue
		}
		r.line.WriteByte('\n')
		_, _ = r.out.Write(r.line.Bytes())
		r.pending = r.line.Bytes()
	}
	n := copy(p, r.pending)
	r.pending = r.pending[n:]
	return n, nil
}

// lockedWriter is w for the writers of several goroutines: the client's, the SDK's logger and the
// copy of an agent's stderr.
type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}
