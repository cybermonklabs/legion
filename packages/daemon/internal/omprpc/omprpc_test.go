package omprpc

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/testbin"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// peerVariable makes the test binary a stand-in RPC peer (TestMain) whose behaviour the variable's
// value names: "frames", "exits", "held", "chunks" or "stubborn".
const peerVariable = "LEGION_OMPRPC_TEST_PEER"

// descriptorsVariable makes the test binary start a client with descriptors left for one pipe
// alone (TestMain, startShortOfDescriptors).
const descriptorsVariable = "LEGION_OMPRPC_TEST_DESCRIPTORS"

func TestMain(m *testing.M) {
	if os.Getenv(descriptorsVariable) != "" {
		os.Exit(startShortOfDescriptors())
	}
	if mode := os.Getenv(peerVariable); mode != "" {
		peer(mode)
		return
	}
	os.Exit(testwait.Run(m))
}

// startShortOfDescriptors lowers the process's descriptor limit so that one pipe can be made and
// not two, and starts a client, which fails for want of its second pipe; then it makes a pipe,
// which only a descriptor Start left open can keep it from. It writes what went wrong on stderr
// and answers 1, or answers 0.
func startShortOfDescriptors() int {
	// The first pipe opens the poller's descriptors too, which every later pipe shares.
	r, w, err := os.Pipe()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	_, _ = r.Close(), w.Close()
	var free []int
	for fd := 0; len(free) < 2; fd++ {
		if _, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0); errors.Is(err, unix.EBADF) {
			free = append(free, fd)
		}
	}
	var limit syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &limit); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	limit.Cur = uint64(free[1] + 1)
	if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &limit); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if c, err := Start(Spec{Path: "/bin/true", Start: procgroup.NoReaper}); err == nil {
		c.Close()
		fmt.Fprintf(os.Stderr, "Start made both its pipes with descriptors %v alone free\n", free)
		return 1
	}
	if _, _, err := os.Pipe(); err != nil {
		fmt.Fprintf(os.Stderr, "no pipe can be made once Start has failed, with descriptors %v free before it: %v\n", free, err)
		return 1
	}
	return 0
}

// peer is a stand-in for Oh My Pi's RPC mode. Every mode but unready writes the ready frame first.
//   - frames: writes a line that is no JSON, a frame of a type the pin never writes, then a notice;
//     writes the type of each command it reads on stderr (`command <type>`); holds the answer to
//     `slow`, says so in a notice ("holding slow"), and answers it only after the next command;
//     answers get_messages_page with the two pages of pagedMessages (the second for the cursor the
//     first names; an error for a page of any other limit than messagesPage), and every other
//     command at once, echoing its type; exits on stdin's end.
//   - exits: answers nothing, writes "dying" on stderr after reading one command and exits 3.
//   - held: writes on stderr the line the pin writes as it stops a session another process writes,
//     under OMP_SESSION_EXCLUSIVE=1, and exits 1.
//   - stubborn: ignores SIGTERM and stdin's end, starts a child of its own in its process group, and
//     waits to be killed.
//   - unready: writes "unready" on stderr and nothing on stdout, reads nothing, and waits until a
//     signal ends it.
func peer(mode string) {
	out := bufio.NewWriter(os.Stdout)
	write := func(line string) {
		_, _ = out.WriteString(line + "\n")
		_ = out.Flush()
	}
	if mode == "unready" {
		fmt.Fprintln(os.Stderr, "unready")
		time.Sleep(time.Hour)
	}
	write(`{"type":"ready","protocolVersion":1,"maxFrameBytes":1048576}`)
	switch mode {
	case "stubborn":
		signal.Ignore(syscall.SIGTERM)
		child := exec.Command("sleep", "300")
		_ = child.Start()
		write(fmt.Sprintf(`{"type":"notice","level":"info","message":"child %d"}`, child.Process.Pid))
		_, _ = io.Copy(io.Discard, os.Stdin)
		time.Sleep(time.Hour)
	case "exits":
		reader := bufio.NewReader(os.Stdin)
		_, _ = reader.ReadString('\n')
		fmt.Fprintln(os.Stderr, "dying")
		os.Exit(3)
	case "held":
		fmt.Fprintln(os.Stderr, "Session 01a2 stops (open-elsewhere): another omp process holds it. OMP_SESSION_EXCLUSIVE=1 keeps it from moving to another id.")
		os.Exit(1)
	case "chunks":
		// Frame "a" in two lines, cut after its first by frame "b" in one, then a notice.
		chunk := func(id string, index, count int, frame, part string) string {
			return fmt.Sprintf(`{"type":"rpc_chunk","chunkId":%q,"index":%d,"count":%d,"byteLength":%d,"data":%q}`,
				id, index, count, len(frame), base64.StdEncoding.EncodeToString([]byte(part)))
		}
		first := `{"type":"notice","level":"info","message":"first"}`
		second := `{"type":"notice","level":"info","message":"second"}`
		write(chunk("a", 0, 2, first, first[:20]))
		write(chunk("b", 0, 1, second, second))
		write(`{"type":"notice","level":"info","message":"after"}`)
		_, _ = io.Copy(io.Discard, os.Stdin)
		return
	}
	write(`not json at all`)
	write(`{"type":"mystery_frame","value":1}`)
	write(`{"type":"notice","level":"info","message":"hello","source":"peer"}`)
	scanner := bufio.NewScanner(os.Stdin)
	var held string
	for scanner.Scan() {
		var command struct {
			ID     string `json:"id"`
			Type   string `json:"type"`
			Cursor string `json:"cursor"`
			Limit  int    `json:"limit"`
		}
		if json.Unmarshal(scanner.Bytes(), &command) != nil {
			continue
		}
		fmt.Fprintln(os.Stderr, "command", command.Type)
		answer := func(id, typ string) string {
			if typ == "fails" {
				return fmt.Sprintf(`{"type":"response","id":%q,"command":%q,"success":false,"error":"it failed","code":"busy"}`, id, typ)
			}
			return fmt.Sprintf(`{"type":"response","id":%q,"command":%q,"success":true,"data":{"echo":%q}}`, id, typ, typ)
		}
		switch command.Type {
		case "slow":
			held = answer(command.ID, command.Type)
			write(`{"type":"notice","level":"info","message":"holding slow"}`)
			continue
		case "get_messages_page":
			page := fmt.Sprintf(`{"messages":[%s,%s],"nextCursor":"page-2","totalMessages":3}`, pagedMessages[0], pagedMessages[1])
			if command.Cursor == "page-2" {
				page = fmt.Sprintf(`{"messages":[%s],"totalMessages":3}`, pagedMessages[2])
			}
			response := fmt.Sprintf(`{"type":"response","id":%q,"command":"get_messages_page","success":true,"data":%s}`, command.ID, page)
			if command.Limit != messagesPage {
				response = fmt.Sprintf(`{"type":"response","id":%q,"command":"get_messages_page","success":false,"error":"limit %d"}`, command.ID, command.Limit)
			}
			write(response)
			continue
		}
		write(answer(command.ID, command.Type))
		if held != "" {
			write(held)
			held = ""
		}
	}
}

// pagedMessages are the messages the frames peer's get_messages_page answers, over two pages.
var pagedMessages = []string{
	`{"role":"user","content":"first"}`,
	`{"role":"assistant","content":[{"type":"text","text":"second"}]}`,
	`{"role":"user","content":[{"type":"text","text":"third"}]}`,
}

// startPeer starts the stand-in peer in mode.
func startPeer(t *testing.T, mode string, grace time.Duration, log *slog.Logger) *Client {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	c, err := Start(Spec{Path: self, Args: []string{"-test.run=^$"}, Env: []string{peerVariable + "=" + mode, "PATH=/usr/bin:/bin"},
		Dir: t.TempDir(), Start: procgroup.NoReaper, Grace: grace, Log: log})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := c.Ready(ctx); err != nil {
		t.Fatal(err)
	}
	return c
}

// lockedBuffer is a log sink safe for the client's goroutines.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// TestClientDropsWhatIsNoFrameOfThePin reads a line that is no JSON and a frame of a type the pin
// never writes: each is logged and dropped, the next frame is delivered, and calls go on working.
func TestClientDropsWhatIsNoFrameOfThePin(t *testing.T) {
	logs := &lockedBuffer{}
	c := startPeer(t, "frames", time.Second, slog.New(slog.NewTextHandler(logs, nil)))
	select {
	case frame := <-c.Events():
		var notice Notice
		if frame.Type != TypeNotice || frame.Decode(&notice) != nil || notice.Message != "hello" {
			t.Fatalf("the first event = %s %s; want the notice", frame.Type, frame.Raw)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("no event")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if resp, err := c.Call(ctx, "get_state", nil); err != nil || !strings.Contains(string(resp.Data), "get_state") {
		t.Fatalf("a call after the dropped lines = %+v, %v", resp, err)
	}
	for _, want := range []string{"a line that is no frame", "not json at all", "a type the client does not know", "mystery_frame"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("the log does not name %q:\n%s", want, logs.String())
		}
	}
}

// TestClientDropsAChunkedFrameANewFrameCuts reads frame "a" in rpc_chunk lines, cut after its first
// line by frame "b", whole in one line, then a notice: frame "a" is dropped with a log line naming
// it, as Oh My Pi's own reader refuses such a sequence, and frame "b" and the notice are delivered.
func TestClientDropsAChunkedFrameANewFrameCuts(t *testing.T) {
	logs := &lockedBuffer{}
	c := startPeer(t, "chunks", time.Second, slog.New(slog.NewTextHandler(logs, nil)))
	var got []string
	for len(got) < 2 {
		select {
		case frame := <-c.Events():
			var notice Notice
			if frame.Decode(&notice) == nil {
				got = append(got, notice.Message)
			}
		case <-time.After(30 * time.Second):
			t.Fatalf("events = %q; want the second frame and the notice after it", got)
		}
	}
	if got[0] != "second" || got[1] != "after" {
		t.Errorf("events = %q; want [second after], the cut frame never delivered", got)
	}
	if want := `opens a frame while frame \"a\", 1 of its 2 lines read, is not whole`; !strings.Contains(logs.String(), want) {
		t.Errorf("the log does not name the cut frame (%s):\n%s", want, logs.String())
	}
}

// TestClientAnswersEachCallByItsID has two calls in flight whose responses come in the other order:
// each call gets its own, and a response that is no success is the call's error with its code. The
// fast call goes out once the peer says it holds the slow call's answer, so the slow call is in
// flight when the fast one is sent and answered.
func TestClientAnswersEachCallByItsID(t *testing.T) {
	c := startPeer(t, "frames", time.Second, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	slow := make(chan Response, 1)
	go func() {
		resp, err := c.Call(ctx, "slow", nil)
		if err != nil {
			t.Error(err)
		}
		slow <- resp
	}()
	for held := false; !held; {
		frame := testwait.Receive(t, "the peer's notice that it holds the slow call's answer", c.Events())
		if frame.Raw == nil {
			t.Fatal("the peer's events ended before it held the slow call's answer")
		}
		var notice Notice
		held = frame.Decode(&notice) == nil && notice.Message == "holding slow"
	}
	fast, err := c.Call(ctx, "fast", nil)
	if err != nil || fast.Command != "fast" {
		t.Fatalf("fast = %+v, %v", fast, err)
	}
	if resp := <-slow; resp.Command != "slow" || !strings.Contains(string(resp.Data), "slow") {
		t.Fatalf("slow = %+v", resp)
	}
	if _, err := c.Call(ctx, "fails", nil); err == nil || !strings.Contains(err.Error(), "fails failed (busy): it failed") {
		t.Fatalf("a failed command's error = %v", err)
	}
}

// TestClientFailsACallWhoseProcessExits has the process exit with a call in flight: the call fails
// with ErrExited, naming the exit and what the process wrote on stderr, and the events close.
func TestClientFailsACallWhoseProcessExits(t *testing.T) {
	c := startPeer(t, "exits", time.Second, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, err := c.Call(ctx, "get_state", nil)
	if !errors.Is(err, ErrExited) || !strings.Contains(err.Error(), "dying") {
		t.Fatalf("the call's error = %v; want ErrExited with the process's stderr", err)
	}
	for range c.Events() {
	}
	testwait.Receive(t, "the peer to exit", c.Exited())
	if !strings.Contains(fmt.Sprint(c.ExitErr()), "exit status 3") {
		t.Errorf("exit = %v; want exit status 3", c.ExitErr())
	}
	if c.SessionHeld() {
		t.Errorf("SessionHeld = true for a process that exited over nothing of its session's")
	}
}

// TestClientReadsAProcessStoppedOverItsSession has the process write the line the pin writes as it
// stops, under OMP_SESSION_EXCLUSIVE=1, a session another process writes, and exit 1: once it has
// exited, SessionHeld says so.
func TestClientReadsAProcessStoppedOverItsSession(t *testing.T) {
	c := startPeer(t, "held", time.Second, nil)
	testwait.Returns(t, "the peer's output to end", func() {
		for range c.Events() {
		}
	})
	testwait.Receive(t, "the peer to exit", c.Exited())
	if !c.SessionHeld() {
		t.Fatalf("SessionHeld = false; stderr %q, exit %v", c.Stderr(), c.ExitErr())
	}
}

// TestEachMessageReadsEveryPage reads a session of two pages: every message comes, in order, the
// second page asked for by the cursor the first named, each page for the most messages a page holds
// (the peer refuses a page of any other limit).
func TestEachMessageReadsEveryPage(t *testing.T) {
	c := startPeer(t, "frames", time.Second, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	messages, err := c.GetMessages(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var texts []string
	for _, message := range messages {
		texts = append(texts, message.Role+":"+message.Text())
	}
	if got := strings.Join(texts, " "); got != "user:first assistant:second user:third" {
		t.Fatalf("messages = %s", got)
	}
}

// TestCloseEndsAProcessNotYetReadyAtOnce closes a process that has written no ready frame: it reads
// no command, so Close signals it at once rather than sending abort and waiting out the grace. The
// close comes once the process says on stderr that it runs.
func TestCloseEndsAProcessNotYetReadyAtOnce(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	c, err := Start(Spec{Path: self, Args: []string{"-test.run=^$"}, Env: []string{peerVariable + "=unready", "PATH=/usr/bin:/bin"},
		Dir: t.TempDir(), Start: procgroup.NoReaper, Grace: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	testwait.Eventually(t, "the unready peer to say it runs", func() bool { return strings.Contains(c.Stderr(), "unready") })
	start := time.Now()
	c.Close()
	if took := time.Since(start); took > abortWait {
		t.Errorf("Close took %s; want the process signalled at once", took)
	}
	if !strings.Contains(fmt.Sprint(c.ExitErr()), "terminated") {
		t.Errorf("exit = %v; want SIGTERM's", c.ExitErr())
	}
}

// TestCloseKillsAProcessThatWillNotEnd closes a process that ignores stdin's end and SIGTERM, and
// holds a child of its own in its group: once the grace is over, Close kills the whole group and
// returns with the process reaped.
func TestCloseKillsAProcessThatWillNotEnd(t *testing.T) {
	c := startPeer(t, "stubborn", 300*time.Millisecond, nil)
	var child int
	select {
	case frame := <-c.Events():
		var notice Notice
		if frame.Decode(&notice) != nil || notice.Message == "" {
			t.Fatalf("event %s", frame.Raw)
		}
		if _, err := fmt.Sscanf(notice.Message, "child %d", &child); err != nil {
			t.Fatal(err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("no notice of the child")
	}
	start := time.Now()
	c.Close()
	if took := time.Since(start); took > 300*time.Millisecond+procgroup.StopGraceNow()+abortWait+5*time.Second {
		t.Errorf("Close took %s", took)
	}
	select {
	case <-c.Exited():
	default:
		t.Fatal("Close returned before the process was reaped")
	}
	if !strings.Contains(fmt.Sprint(c.ExitErr()), "killed") {
		t.Errorf("exit = %v; want killed", c.ExitErr())
	}
	deadline := time.Now().Add(5 * time.Second)
	for syscall.Kill(child, 0) == nil && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if err := syscall.Kill(child, 0); err == nil {
		t.Errorf("the process's child %d outlived Close", child)
	}
	c.Close()
}

// TestCloseAbortsOnlyWhereNoAbortSucceeded closes a ready process twice over: Close alone sends its
// own abort, and Close after an Abort that succeeded sends none, so an answer's end, which aborts
// before it closes (internal/answer's run.stop), sends one abort and not two.
func TestCloseAbortsOnlyWhereNoAbortSucceeded(t *testing.T) {
	aborts := func(c *Client) int { return strings.Count(c.Stderr(), "command abort\n") }
	closed := startPeer(t, "frames", time.Second, nil)
	closed.Close()
	if n := aborts(closed); n != 1 {
		t.Errorf("Close alone sent %d aborts; want its own one (stderr %q)", n, closed.Stderr())
	}
	aborted := startPeer(t, "frames", time.Second, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := aborted.Abort(ctx); err != nil {
		t.Fatal(err)
	}
	aborted.Close()
	if n := aborts(aborted); n != 1 {
		t.Errorf("Abort and then Close sent %d aborts; want Abort's one alone (stderr %q)", n, aborted.Stderr())
	}
}

// TestStartLeavesNoPipeOpenWhereItFails runs startShortOfDescriptors in a process of its own, since
// it lowers that process's descriptor limit: Start fails for want of a pipe and leaves none of its
// own open.
func TestStartLeavesNoPipeOpenWhereItFails(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(testwait.Context(t), self, "-test.run=^$")
	cmd.Env = []string{descriptorsVariable + "=1", "PATH=/usr/bin:/bin"}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
}

// TestClientRunsThePinnedOMP drives the pinned Oh My Pi in RPC mode against a stand-in Anthropic
// endpoint: it is ready, takes a host tool, lists it in get_state, sends the host tool call the
// model makes, takes its result, ends the prompt with prompt_result, keeps the result in the
// session, and exits once Close closes its stdin, well within the grace.
func TestClientRunsThePinnedOMP(t *testing.T) {
	omp := testbin.OMP(t)
	var mu sync.Mutex
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/v1/messages") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"input_tokens":10}`)
			return
		}
		_, _ = io.ReadAll(r.Body)
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		event := func(name, data string) { fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, data) }
		event("message_start", `{"type":"message_start","message":{"id":"m","type":"message","role":"assistant","model":"claude-sonnet-5-5","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":11,"output_tokens":1}}}`)
		if n == 1 {
			event("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_1","name":"echo","input":{}}}`)
			event("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"text\":\"hi\"}"}}`)
			event("content_block_stop", `{"type":"content_block_stop","index":0}`)
			event("message_delta", `{"type":"message_delta","delta":{"stop_reason":"tool_use","stop_sequence":null},"usage":{"output_tokens":7}}`)
		} else {
			event("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`)
			event("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"done"}}`)
			event("content_block_stop", `{"type":"content_block_stop","index":0}`)
			event("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":3}}`)
		}
		event("message_stop", `{"type":"message_stop"}`)
	}))
	defer server.Close()
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	testbin.OMPHome(t, omp, home)
	agent := filepath.Join(home, ".omp", "agent")
	if err := os.MkdirAll(agent, 0o700); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"models.yml": "providers:\n  anthropic:\n    baseUrl: " + server.URL + "\n    auth: apiKey\n    api: anthropic-messages\n    apiKey: a-key\n" +
			"    models:\n      - id: claude-sonnet-5-5\n        maxTokens: 4000\n",
		"config.yml": "modelRoles:\n  default: anthropic/claude-sonnet-5-5\n",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(agent, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	c, err := Start(Spec{Path: omp,
		Args: []string{"--mode", "rpc", "--session-dir", filepath.Join(dir, "sessions"), "--no-tools", "--no-skills", "--no-rules", "--no-context-files", "--no-extensions", "--no-lsp"},
		Env:  []string{"HOME=" + home, "PATH=/usr/bin:/bin", "AWS_EC2_METADATA_DISABLED=true"}, Dir: dir, Start: procgroup.NoReaper})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if _, err := c.Ready(ctx); err != nil {
		t.Fatal(err)
	}
	if err := c.SetEventFilter(ctx, []string{TypeMessageEnd}); err != nil {
		t.Fatal(err)
	}
	names, err := c.SetHostTools(ctx, []HostTool{{Name: "echo", Description: "Echo the text.", LoadMode: LoadEssential,
		Parameters: json.RawMessage(`{"type":"object","properties":{"text":{"type":"string"}},"required":["text"]}`)}})
	if err != nil || len(names) != 1 || names[0] != "echo" {
		t.Fatalf("set_host_tools = %v, %v", names, err)
	}
	state, err := c.GetState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(state.DumpTools) != 1 || state.DumpTools[0].Name != "echo" || state.Model == nil || state.Model.MaxTokens != 4000 || state.SessionID == "" {
		t.Fatalf("state = %+v (model %+v)", state, state.Model)
	}
	id, err := c.Prompt(ctx, "Echo hi.")
	if err != nil {
		t.Fatal(err)
	}
	var sawCall bool
	var result PromptResult
	for result.ID != id {
		select {
		case frame, ok := <-c.Events():
			if !ok {
				t.Fatalf("Oh My Pi exited: %s", c.Stderr())
			}
			switch frame.Type {
			case TypeHostToolCall:
				var call HostToolCall
				if err := frame.Decode(&call); err != nil || call.ToolName != "echo" || string(call.Arguments) != `{"text":"hi"}` {
					t.Fatalf("host tool call %s", frame.Raw)
				}
				sawCall = true
				if err := c.HostToolResult(call.ID, "echoed hi", false); err != nil {
					t.Fatal(err)
				}
			case TypePromptResult:
				_ = frame.Decode(&result)
			case TypeMessageStart:
				t.Errorf("the event filter let a message_start through")
			}
		case <-ctx.Done():
			t.Fatal("no prompt_result")
		}
	}
	if !sawCall || result.Status != PromptCompleted {
		t.Fatalf("host tool call seen %v, prompt result %+v", sawCall, result)
	}
	messages, err := c.GetMessages(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) != 4 || messages[2].Role != RoleToolResult || messages[2].Text() != "echoed hi" || messages[3].Text() != "done" {
		t.Fatalf("messages = %+v", messages)
	}
	start := time.Now()
	c.Close()
	if took := time.Since(start); took > DefaultGrace {
		t.Errorf("Close took %s; want Oh My Pi to exit on its own once its stdin closed", took)
	}
	if err := c.ExitErr(); err != nil {
		t.Errorf("Oh My Pi's exit = %v; want 0", err)
	}
}
