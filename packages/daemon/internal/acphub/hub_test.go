package acphub_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/acphub"
)

const session = "ses-1"

type message struct {
	ID     json.RawMessage   `json:"id"`
	Method string            `json:"method"`
	Params json.RawMessage   `json:"params"`
	Result json.RawMessage   `json:"result"`
	Error  *acp.RequestError `json:"error"`
}

type line struct {
	Session string `json:"sessionId"`
	Update  struct {
		Kind    string `json:"sessionUpdate"`
		Turn    string `json:"turn"`
		Message string `json:"messageId"`
		Reason  string `json:"stopReason"`
		Ended   string `json:"reason"`
		Content struct {
			Text string `json:"text"`
		} `json:"content"`
		Meta struct {
			Turn  string `json:"dev.theorem.legion/turn"`
			Actor string `json:"dev.theorem.legion/actingFor"`

			Delivery   string          `json:"dev.theorem.legion/deliveryId"`
			From       int64           `json:"dev.theorem.legion/from"`
			Deliveries json.RawMessage `json:"dev.theorem.legion/deliveryIds"`
		} `json:"_meta"`
		Cursor string `json:"cursorId"`
	} `json:"update"`
	Meta struct {
		Line  int64  `json:"dev.theorem.legion/line"`
		At    int64  `json:"dev.theorem.legion/at"`
		Model string `json:"model"`
	} `json:"_meta"`
}

// stops is the agent behind the hub. With a refusal it refuses each message with it, as the runner does while
// turn admission is closed.
type stops struct {
	end     chan struct{}
	refusal *acp.RequestError

	mu       sync.Mutex
	turns    []string
	messages []acphub.Message
	commands []acphub.Command
	changes  []string
	fork     func() string
	rewind   func(acphub.Rewind) (legionacp.RewindResult, *acp.RequestError)
}

func (s *stops) Stop(turn string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.turns = append(s.turns, turn)
}

func (s *stops) Steer(_ context.Context, m acphub.Message) (legionacp.SteeringResult, *acp.RequestError) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.refusal != nil {
		return legionacp.SteeringResult{}, s.refusal
	}
	s.messages = append(s.messages, m)
	return legionacp.SteeringResult{Outcome: legionacp.OutcomeInjected}, nil
}

func (s *stops) Prompt(ctx context.Context, m acphub.Message) (acp.StopReason, *acp.RequestError) {
	if _, refusal := s.Steer(ctx, m); refusal != nil {
		return "", refusal
	}
	select {
	case <-s.end:
		return acp.StopReasonCancelled, nil
	case <-ctx.Done():
		return "", acp.NewInternalError(nil)
	}
}

func (s *stops) Shell(_ context.Context, command acphub.Command) (legionacp.ShellResult, *acp.RequestError) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.commands = append(s.commands, command)
	return legionacp.ShellResult{Output: "On branch main", ExitCode: new(0), Ended: legionacp.ShellExit}, nil
}

func (s *stops) SetOption(_ context.Context, option acp.SetSessionConfigOptionRequest) ([]acp.SessionConfigOption, *acp.RequestError) {
	s.mu.Lock()
	defer s.mu.Unlock()
	change := fmt.Sprint(option.ValueId.ConfigId, "=", option.ValueId.Value)
	if len(option.ValueId.Meta) > 0 {
		change += fmt.Sprint(" with ", option.ValueId.Meta)
	}
	s.changes = append(s.changes, change)
	return []acp.SessionConfigOption{{Select: &acp.SessionConfigOptionSelect{
		Id: option.ValueId.ConfigId, Name: "Model", Type: "select", CurrentValue: option.ValueId.Value,
		Options: acp.SessionConfigSelectOptions{Ungrouped: &acp.SessionConfigSelectOptionsUngrouped{}},
	}}}, nil
}

func (s *stops) SetMode(_ context.Context, mode acp.SessionModeId) *acp.RequestError {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.changes = append(s.changes, "mode "+string(mode))
	return nil
}

func (s *stops) Fork(context.Context) (acp.UnstableForkSessionResponse, *acp.RequestError) {
	s.mu.Lock()
	fork := s.fork
	s.mu.Unlock()
	return acp.UnstableForkSessionResponse{SessionId: acp.SessionId(fork())}, nil
}

func (s *stops) PromptCopy(_ context.Context, copied string, prompt []acp.ContentBlock) (acp.PromptResponse, *acp.RequestError) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.changes = append(s.changes, copied+" is asked "+prompt[0].Text.Text)
	return acp.PromptResponse{StopReason: acp.StopReasonEndTurn}, nil
}

func (s *stops) Rewind(_ context.Context, back acphub.Rewind) (legionacp.RewindResult, *acp.RequestError) {
	s.changed(fmt.Sprintf("rewind to %s after line %d by %s", back.Cursor, back.Head, back.Actor))
	return s.rewind(back)
}

func (s *stops) StopCopy(copied string) { s.changed("stop " + copied) }

func (s *stops) EndCopy(copied string) { s.changed("end " + copied) }

func (s *stops) changed(change string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.changes = append(s.changes, change)
}

func (s *stops) stopped() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.turns)
}

type listener struct {
	open   chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func (l *listener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.open:
		return conn, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *listener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *listener) Addr() net.Addr { return &net.UnixAddr{} }

type rig struct {
	t        *testing.T
	hub      *acphub.Hub
	agent    *stops
	log      *record
	listener *listener
	served   chan struct{}
	finish   func()
}

type disk struct {
	mu    sync.Mutex
	room  int
	used  int
	reads func()
}

func (d *disk) is(change func(d *disk)) {
	d.mu.Lock()
	defer d.mu.Unlock()
	change(d)
}

func (d *disk) create() (acphub.File, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.used > d.room || d.room == 0 {
		return nil, syscall.ENOSPC
	}
	return &diskFile{disk: d}, nil
}

type diskFile struct {
	disk   *disk
	data   []byte
	closed bool
}

func (f *diskFile) WriteAt(data []byte, at int64) (int, error) {
	f.disk.mu.Lock()
	defer f.disk.mu.Unlock()
	whole := append(f.data[:at:at], data...)
	if f.disk.used+len(whole)-len(f.data) > f.disk.room {
		return 0, syscall.ENOSPC
	}
	f.disk.used += len(whole) - len(f.data)
	f.data = whole
	return len(data), nil
}

func (f *diskFile) ReadAt(data []byte, at int64) (int, error) {
	f.disk.mu.Lock()
	before := f.disk.reads
	f.disk.reads = nil
	f.disk.mu.Unlock()
	if before != nil {
		before()
	}
	f.disk.mu.Lock()
	defer f.disk.mu.Unlock()
	if f.closed {
		return 0, os.ErrClosed
	}
	return bytes.NewReader(f.data).ReadAt(data, at)
}

func (f *diskFile) Close() error {
	f.disk.mu.Lock()
	defer f.disk.mu.Unlock()
	f.disk.used -= len(f.data)
	f.data, f.closed = nil, true
	return nil
}

type record struct {
	mu   sync.Mutex
	said strings.Builder
}

func (r *record) Write(data []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.said.Write(data)
}

func (r *record) String() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.said.String()
}

func newRig(t *testing.T) *rig {
	t.Helper()
	return newRigIn(t, t.TempDir())
}

func newRigIn(t *testing.T, dir string) *rig {
	t.Helper()
	agent := &stops{}
	log := &record{}
	hub := acphub.New(dir, agent, slog.New(slog.NewTextHandler(io.MultiWriter(log, t.Output()), nil)))
	r := &rig{t: t, hub: hub, agent: agent, log: log, listener: &listener{open: make(chan net.Conn), closed: make(chan struct{})}, served: make(chan struct{})}
	ctx, end := context.WithCancel(context.Background())
	r.finish = sync.OnceFunc(func() {
		end()
		_ = r.listener.Close()
	})
	go func() {
		defer close(r.served)
		hub.Serve(ctx, r.listener)
	}()
	t.Cleanup(func() {
		r.finish()
		<-r.served
	})
	return r
}

func opened(t *testing.T) *rig {
	t.Helper()
	r := newRig(t)
	r.hub.Open(session, acp.InitializeResponse{AgentInfo: &acp.Implementation{Name: "program", Version: "7"}}, nil, legionacp.Sources{})
	return r
}

func (r *rig) says(texts ...string) {
	r.t.Helper()
	for _, text := range texts {
		r.hub.Update(json.RawMessage(fmt.Sprintf(`{"sessionId":%q,"update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":%q}}}`, session, text)))
	}
}

type client struct {
	t        *testing.T
	conn     net.Conn
	asked    int
	messages chan message
}

func (r *rig) dial() *client {
	r.t.Helper()
	near, far := net.Pipe()
	r.listener.open <- far
	return &client{t: r.t, conn: near}
}

func (r *rig) connect() *client {
	r.t.Helper()
	c := r.dial()
	c.listen()
	return c
}

func (c *client) listen() {
	c.messages = make(chan message, 10_000)
	go func() {
		defer close(c.messages)
		lines := bufio.NewReader(c.conn)
		for {
			data, err := lines.ReadBytes('\n')
			if err != nil {
				return
			}
			var m message
			if err := json.Unmarshal(data, &m); err != nil {
				c.t.Errorf("the hub sent %q: %v", data, err)
				return
			}
			c.messages <- m
		}
	}()
}

func (c *client) send(request map[string]any) {
	c.t.Helper()
	request["jsonrpc"] = "2.0"
	data, err := json.Marshal(request)
	if err != nil {
		c.t.Fatal(err)
	}
	if _, err := c.conn.Write(append(data, '\n')); err != nil {
		c.t.Fatal(err)
	}
}

func (c *client) ask(method string, params any) int {
	c.t.Helper()
	c.asked++
	c.send(map[string]any{"id": c.asked, "method": method, "params": params})
	return c.asked
}

func (c *client) next() message {
	c.t.Helper()
	select {
	case m, open := <-c.messages:
		if !open {
			c.t.Fatal("the hub closed the connection")
		}
		return m
	case <-time.After(time.Hour):
		c.t.Fatal("no message in an hour")
	}
	return message{}
}

func (c *client) answer(id int) message {
	c.t.Helper()
	m := c.next()
	if string(m.ID) != fmt.Sprint(id) {
		c.t.Fatalf("got %+v, want the answer %d", m, id)
	}
	return m
}

func call[R any](c *client, method string, params any) (result R) {
	c.t.Helper()
	m := c.answer(c.ask(method, params))
	if m.Error != nil {
		c.t.Fatalf("%s answered the error %v", method, m.Error)
	}
	if err := json.Unmarshal(m.Result, &result); err != nil {
		c.t.Fatal(err)
	}
	return result
}

func (c *client) refused(method string, params any) *acp.RequestError {
	c.t.Helper()
	m := c.answer(c.ask(method, params))
	if m.Error == nil {
		c.t.Fatalf("%s answered %s, want an error", method, m.Result)
	}
	return m.Error
}

func (c *client) line() line {
	c.t.Helper()
	m := c.next()
	if m.Method != acp.ClientMethodSessionUpdate {
		c.t.Fatalf("got %+v, want an update", m)
	}
	return parsed(c.t, m.Params)
}

func parsed(t *testing.T, params json.RawMessage) (l line) {
	t.Helper()
	if err := json.Unmarshal(params, &l); err != nil {
		t.Fatal(err)
	}
	return l
}

func (c *client) silent() {
	c.t.Helper()
	synctest.Wait()
	select {
	case m, open := <-c.messages:
		if !open {
			c.t.Fatal("the hub closed the connection")
		}
		c.t.Fatalf("got %+v, want nothing", m)
	default:
	}
}

type joined struct {
	Session string `json:"sessionId"`
	Policy  string `json:"historyPolicy"`
	Meta    struct {
		Log   string `json:"dev.theorem.legion/log"`
		First int64  `json:"dev.theorem.legion/first"`
		Last  int64  `json:"dev.theorem.legion/last"`
		Turn  string `json:"dev.theorem.legion/turn"`
		Start int64  `json:"dev.theorem.legion/logStart"`

		State []json.RawMessage `json:"dev.theorem.legion/state"`
	} `json:"_meta"`
}

func joining(access string) map[string]any {
	return map[string]any{
		"clientInfo": map[string]any{"name": "test", "version": "1"}, "historyPolicy": "pending_only",
		"_meta": map[string]any{legionacp.KeyActingFor: "person:ana@example.com", legionacp.KeyAccess: access},
	}
}

func (r *rig) join(access string) (*client, joined) {
	r.t.Helper()
	c := r.connect()
	return c, call[joined](c, legionacp.MethodAttach, joining(access))
}

func (c *client) history(from, to int64) (int64, []line) {
	c.t.Helper()
	page := call[struct {
		From    int64             `json:"from"`
		To      int64             `json:"to"`
		Updates []json.RawMessage `json:"updates"`
	}](c, legionacp.MethodSessionHistory, map[string]any{"sessionId": session, "from": from, "to": to})
	if page.To != to {
		c.t.Fatalf("the part ends at line %d, want %d", page.To, to)
	}
	lines := make([]line, len(page.Updates))
	for i, update := range page.Updates {
		lines[i] = parsed(c.t, update)
		if want := page.From + int64(i); lines[i].Meta.Line != want {
			c.t.Fatalf("line %d of the part has the number %d, want %d", i, lines[i].Meta.Line, want)
		}
	}
	return page.From, lines
}

func texts(lines []line) string {
	said := make([]string, len(lines))
	for i, l := range lines {
		said[i] = l.Update.Content.Text
	}
	return strings.Join(said, " ")
}

func TestAClientThatJoinsLateGetsEachLineOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := opened(t)
		r.says("one", "two", "three")
		c, state := r.join("watch")
		if state.Session != session || state.Policy != "pending_only" || state.Meta.First != 1 || state.Meta.Last != 3 || state.Meta.Log == "" {
			t.Fatalf("the join answered %+v, want the session, and the lines 1 to 3 of a named log", state)
		}
		r.says("four")
		if live := c.line(); live.Meta.Line != 4 || live.Update.Content.Text != "four" || live.Session != session {
			t.Fatalf("the first live line is %+v, want number 4", live)
		}
		if from, lines := c.history(1, state.Meta.Last); from != 1 || texts(lines) != "one two three" {
			t.Fatalf("the part before the join begins at %d and is %q, want the first three lines", from, texts(lines))
		}
		c.silent()
	})
}

func TestAClientThatLostItsConnectionGetsWhatCameInBetween(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := opened(t)
		first, before := r.join("watch")
		r.says("one", "two")
		first.line()
		seen := first.line().Meta.Line
		_ = first.conn.Close()
		r.says("three", "four")
		again, after := r.join("watch")
		if after.Meta.Log != before.Meta.Log {
			t.Fatalf("the log is %q after the second join and was %q", after.Meta.Log, before.Meta.Log)
		}
		if from, lines := again.history(seen+1, after.Meta.Last); from != seen+1 || texts(lines) != "three four" {
			t.Fatalf("what came in between begins at %d and is %q, want three and four", from, texts(lines))
		}
	})
}

func TestJoiningAmongManyLinesLosesNone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const joining = 8
		r := opened(t)
		r.says("1")
		joins, said, lines := make(chan struct{}, joining), make(chan struct{}), int64(1)
		say := func() {
			lines++
			r.says(fmt.Sprint(lines))
		}
		go func() {
			defer close(said)
			for left := joining; left > 0; {
				say()
				select {
				case <-joins:
					left--
				default:
				}
			}
			for range 100 {
				say()
			}
		}()
		var clients sync.WaitGroup
		for range joining {
			clients.Go(func() {
				c, state := r.join("watch")
				joins <- struct{}{}
				<-said
				if state.Meta.Last < 1 || state.Meta.Last > lines-100 {
					t.Errorf("a client joined at line %d of %d, want lines before and after it", state.Meta.Last, lines)
				}
				for want := state.Meta.Last + 1; want <= lines; want++ {
					if got := c.line(); got.Meta.Line != want || got.Update.Content.Text != fmt.Sprint(want) {
						t.Errorf("got line %d with the text %q, want number %d", got.Meta.Line, got.Update.Content.Text, want)
						return
					}
				}
			})
		}
		clients.Wait()
	})
}

func TestAPartOfTheHistoryHoldsTheNewestLinesThatFit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := opened(t)
		big := strings.Repeat("x", 400_000)
		r.says(big+"1", big+"2", big+"3", big+"4", big+"5")
		c, state := r.join("watch")
		var got []string
		for to := state.Meta.Last; to > 0; {
			from, lines := c.history(1, to)
			if len(lines) == 0 {
				t.Fatalf("the part up to line %d is empty", to)
			}
			for _, l := range slices.Backward(lines) {
				got = append(got, strings.TrimLeft(l.Update.Content.Text, "x"))
			}
			if want := min(2, int(to)); len(lines) != want {
				t.Fatalf("the part up to line %d has %d lines of 400,000 bytes, want %d: as many as 1 MiB holds", to, len(lines), want)
			}
			to = from - 1
		}
		if want := "5 4 3 2 1"; strings.Join(got, " ") != want {
			t.Fatalf("read back to the first line, the parts gave %q, want %q", got, want)
		}
	})
}

func TestALineLargerThanAPartStillComes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := opened(t)
		r.says("small", strings.Repeat("x", 3<<20))
		c, _ := r.join("watch")
		if from, lines := c.history(1, 2); from != 2 || len(lines) != 1 || len(lines[0].Update.Content.Text) != 3<<20 {
			t.Fatalf("got the part from line %d with %d lines, want line 2 alone", from, len(lines))
		}
	})
}

func TestTheOldestLinesGoOverTheLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := opened(t)
		r.hub.KeepLines(20_000)
		early, _ := r.join("watch")
		for i := range 300 {
			r.says(fmt.Sprint(i))
			if got := early.line().Update.Content.Text; got != fmt.Sprint(i) {
				t.Fatalf("a client that follows got %q, want %d", got, i)
			}
		}
		late, state := r.join("watch")
		first, last := state.Meta.First, state.Meta.Last
		if first < 100 || first > 250 || last != 300 {
			t.Fatalf("the join says lines %d to %d, want 300 as the last and only the newest 20,000 bytes", first, last)
		}
		from, lines := late.history(1, last)
		for from > first {
			before, older := late.history(1, from-1)
			from, lines = before, append(older, lines...)
		}
		if from != first || lines[0].Update.Content.Text != fmt.Sprint(first-1) || int64(len(lines)) != last-first+1 {
			t.Fatalf("the history begins with line %d %q and has %d lines, want each line from %d to %d", from, lines[0].Update.Content.Text, len(lines), first, last)
		}
		gone := late.refused(legionacp.MethodSessionHistory, map[string]any{"sessionId": session, "from": 1, "to": first - 1})
		var data struct {
			First int64 `json:"dev.theorem.legion/first"`
		}
		if err := json.Unmarshal(gone.Data, &data); err != nil || gone.Code != -32602 || data.First != first {
			t.Fatalf("a request for lines that are gone answered the error %d %s (%v), want -32602 with %d as the first line", gone.Code, gone.Data, err, first)
		}
	})
}

func TestAClientLosesItsConnectionWhenItsNextLineIsGone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := opened(t)
		r.hub.KeepLines(20_000)
		slow := r.dial()
		slow.ask(legionacp.MethodAttach, joining("watch"))
		answer := bufio.NewReader(slow.conn)
		if _, err := answer.ReadBytes('\n'); err != nil {
			t.Fatal(err)
		}
		for i := range 300 {
			r.says(fmt.Sprint(i))
		}
		synctest.Wait()
		for want := int64(1); ; want++ {
			data, err := answer.ReadBytes('\n')
			if err != nil {
				if said := r.log.String(); !strings.Contains(said, fmt.Sprintf("its next line %d is gone", want)) {
					t.Fatalf("the connection closed after line %d, and the log says\n%s\nwant that the line after it is gone", want-1, said)
				}
				return
			}
			var m message
			if err := json.Unmarshal(data, &m); err != nil {
				t.Fatal(err)
			}
			if got := parsed(t, m.Params).Meta.Line; got != want {
				t.Fatalf("got line %d, want %d or the end of the connection", got, want)
			}
		}
	})
}

func TestAClientLosesItsConnectionWhenItsNextLineGoesWhileTheHubReadsIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, on := opened(t), &disk{room: 1 << 20}
		r.hub.KeepOn(on.create)
		r.hub.KeepLines(20_000)
		c, _ := r.join("watch")
		on.is(func(d *disk) {
			d.reads = func() {
				for i := range 300 {
					r.says(fmt.Sprint(i))
				}
			}
		})
		r.says("the next line")
		synctest.Wait()
		m, open := <-c.messages
		if said := r.log.String(); open || !strings.Contains(said, "its next line 1 is gone") {
			t.Fatalf("the client got %+v, and the log says\n%s\nwant the end of the connection, because its next line is gone", m, said)
		}
	})
}

func (c *client) numbers(from, to int64) (numbers []int64) {
	c.t.Helper()
	part := call[legionacp.SessionHistoryResult[line]](c, legionacp.MethodSessionHistory, map[string]any{"sessionId": session, "from": from, "to": to})
	for _, line := range part.Updates {
		numbers = append(numbers, line.Meta.Line)
	}
	return numbers
}

func TestALineThatHasNoRoomOnTheDiskLeavesItsNumberFree(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "later")
		r := newRigIn(t, dir)
		r.hub.Open(session, acp.InitializeResponse{}, nil, legionacp.Sources{})
		early, _ := r.join("watch")
		r.says("lost")
		r.update(session, `{"sessionUpdate":"plan","entries":[]}`)
		early.silent()
		if said := strings.Count(r.log.String(), "is lost"); said != 1 {
			t.Fatalf("the log says %d times that a line is lost, want once until one can be written again", said)
		}
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		r.says("kept")
		if got := early.line(); got.Meta.Line != 3 || got.Update.Content.Text != "kept" {
			t.Fatalf("the next line is %+v, want the number 3, which shows that two are missing", got)
		}
		late, state := r.join("watch")
		if state.Meta.Last != 3 || len(state.Meta.State) != 1 {
			t.Fatalf("the join says %+v, want 3 as the last line and the plan, which is in memory", state.Meta)
		}
		if got := late.numbers(1, 3); !slices.Equal(got, []int64{3}) {
			t.Fatalf("the history has the lines %v, want only 3", got)
		}
	})
}

func TestTheHistoryGoesOnBeforeLostLines(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, on := opened(t), &disk{room: 1 << 20}
		r.hub.KeepOn(on.create)
		r.says("1", "2")
		on.is(func(d *disk) { d.room = 0 })
		r.says("lost", "lost")
		on.is(func(d *disk) { d.room = 1 << 20 })
		r.says("5")
		c, state := r.join("watch")
		if state.Meta.First != 1 || state.Meta.Last != 5 {
			t.Fatalf("the join says that the lines %d to %d are there, want 1 to 5", state.Meta.First, state.Meta.Last)
		}
		var got []int64
		for to := int64(5); to >= 1; {
			part := call[legionacp.SessionHistoryResult[line]](c, legionacp.MethodSessionHistory, map[string]any{"sessionId": session, "from": 1, "to": to})
			for _, line := range slices.Backward(part.Updates) {
				got = append(got, line.Meta.Line)
			}
			if part.From > to {
				t.Fatalf("a part up to line %d says that it begins at %d", to, part.From)
			}
			to = part.From - 1
		}
		if !slices.Equal(got, []int64{5, 2, 1}) {
			t.Fatalf("all parts together have the lines %v, want each one but the two that were lost", got)
		}
	})
}

func TestLostLinesTakeNoMemory(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, on := opened(t), &disk{}
		r.hub.KeepOn(on.create)
		c, _ := r.join("watch")
		var kept []int64
		line := int64(0)
		for range 3 {
			for range 5_000 {
				r.says("lost")
				line++
			}
			on.is(func(d *disk) { d.room = 1 << 20 })
			for range 2 {
				r.says("kept")
				line++
				kept = append(kept, line)
				if got := c.line().Meta.Line; got != line {
					t.Fatalf("the next line has the number %d, want %d", got, line)
				}
			}
			on.is(func(d *disk) { d.room = 0 })
		}
		for range 5_000 {
			r.says("lost")
		}
		c.silent()
		if parts, index, _ := r.hub.Held(); parts > 5 || index > len(kept) {
			t.Fatalf("after 20,000 lost lines memory has %d parts with %d lines, want only the %d that are on the disk", parts, index, len(kept))
		}
	})
}

func TestAClientThatTakesNoAnswerIsReadNoFurther(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := opened(t)
		c := r.dial()
		sent := make(chan struct{}, 1_000)
		go func() {
			for range 1_000 {
				c.ask(acp.AgentMethodInitialize, map[string]any{"protocolVersion": 1})
				sent <- struct{}{}
			}
		}()
		synctest.Wait()
		if len(sent) > 70 {
			t.Fatalf("the hub took %d requests of a client that takes no answer, want about 64", len(sent))
		}
		c.listen()
		for id := range 1_000 {
			c.answer(id + 1)
		}
	})
}

func TestAnAnswerThatWasTakenTakesNoMemory(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := opened(t)
		c := r.dial()
		go func() {
			for range 100 {
				c.ask("session/unknown", nil)
			}
		}()
		synctest.Wait()
		c.listen()
		for id := range 100 {
			c.answer(id + 1)
		}
		synctest.Wait()
		held := func() uint64 {
			runtime.GC()
			var memory runtime.MemStats
			runtime.ReadMemStats(&memory)
			return memory.HeapAlloc >> 20
		}
		before, large := held(), strings.Repeat("a", 1<<20)
		for sent := range 40 {
			c.answer(c.ask("session/unknown", large))
			if now := held(); now > before+10 {
				t.Fatalf("memory holds %d MiB more after %d requests of 1 MiB, each of them answered", now-before, sent+1)
			}
		}
	})
}

func TestAnswersThatNobodyTakesDoNotHoldTheEnd(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := opened(t)
		c := r.dial()
		go func() {
			for {
				if _, err := io.WriteString(c.conn, `{"jsonrpc":"2.0","id":1,"method":"session/unknown"}`+"\n"); err != nil {
					return
				}
			}
		}()
		synctest.Wait()
		r.finish()
		select {
		case <-r.served:
		case <-time.After(time.Minute):
			t.Fatal("the hub did not end in a minute")
		}
	})
}

func TestALargeRequestIsTheLastOneUntilItsAnswerIsTaken(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const requests = 20
		r := opened(t)
		c := r.dial()
		id := strings.Repeat("7", 200_000)
		sent := make(chan struct{}, requests)
		go func() {
			for range requests {
				c.send(map[string]any{"id": id, "method": "unknown"})
				sent <- struct{}{}
			}
		}()
		synctest.Wait()
		if len(sent) != 2 {
			t.Fatalf("the hub took %d large requests of a client that takes no answer, want the one whose answer it writes and one more", len(sent))
		}
		c.listen()
		for range requests {
			if m := c.next(); string(m.ID) != strconv.Quote(id) || m.Error == nil {
				t.Fatalf("got the answer %+v, want a refusal of the large request", m)
			}
		}
	})
}

func TestAFullDiskGetsTheOldLinesBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		parts := make(map[int]bool)
		for before := range int64(100) {
			r, on := opened(t), &disk{room: 1 << 20}
			r.hub.KeepOn(on.create)
			r.hub.KeepLines(20_000)
			for i := range before {
				r.says(fmt.Sprint(i + 1))
			}
			held, _, _ := r.hub.Held()
			parts[held] = true
			c, _ := r.join("watch")
			on.is(func(d *disk) { d.room = d.used })
			r.says("no room")
			if held == 1 {
				c.silent()
				continue
			}
			if got := c.line(); got.Meta.Line != before+1 || got.Update.Content.Text != "no room" {
				t.Fatalf("after %d lines and a full disk the client got %+v, want the next line, for which old ones went", before, got)
			}
			_, state := r.join("watch")
			if state.Meta.First == 1 || state.Meta.First >= before+1 {
				t.Fatalf("after %d lines and a full disk the first line is %d, want that the old ones went and the newest stayed", before, state.Meta.First)
			}
			for to := before + 1; to >= state.Meta.First; {
				from, lines := c.history(state.Meta.First, to)
				if int64(len(lines)) != to-from+1 {
					t.Fatalf("the history from %d to %d has %d lines, want each one", from, to, len(lines))
				}
				to = from - 1
			}
		}
		if len(parts) < 4 {
			t.Fatalf("the lines were in %v parts, want 1 to 4", parts)
		}
	})
}

func TestAClientThatTakesNothingHoldsUpNobody(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := opened(t)
		stuck := r.dial()
		stuck.ask(legionacp.MethodAttach, joining("watch"))
		answer := bufio.NewReader(stuck.conn)
		if _, err := answer.ReadBytes('\n'); err != nil {
			t.Fatal(err)
		}
		other, _ := r.join("watch")
		began := time.Now()
		for i := range 5_000 {
			r.says(fmt.Sprint(i))
			if got := other.line().Update.Content.Text; got != fmt.Sprint(i) {
				t.Fatalf("the other client got %q, want %d", got, i)
			}
		}
		if waited := time.Since(began); waited != 0 {
			t.Fatalf("the other client waited %v for the one that takes nothing", waited)
		}
		for _, at := range []struct {
			after time.Duration
			cut   bool
		}{{29 * time.Second, false}, {31 * time.Second, true}} {
			time.Sleep(at.after - time.Since(began))
			synctest.Wait()
			if cut := strings.Contains(r.log.String(), "is disconnected"); cut != at.cut {
				t.Fatalf("after %v the client that takes nothing is disconnected: %t, want %t", at.after, cut, at.cut)
			}
		}
		rest := make(chan error, 1)
		go func() {
			for {
				if _, err := answer.ReadBytes('\n'); err != nil {
					rest <- err
					return
				}
			}
		}()
		select {
		case <-rest:
		case <-time.After(time.Hour):
			t.Fatal("the client that took nothing for 31 seconds is still connected")
		}
	})
}

func TestAClientThatTakesSlowlyStaysConnected(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := opened(t)
		c := r.dial()
		c.ask(legionacp.MethodAttach, joining("watch"))
		answer := bufio.NewReaderSize(c.conn, 16)
		if _, err := answer.ReadBytes('\n'); err != nil {
			t.Fatal(err)
		}
		r.says(strings.Repeat("slow ", 100))
		began := time.Now()
		for {
			data, err := answer.ReadSlice('\n')
			if err == nil {
				break
			}
			if !errors.Is(err, bufio.ErrBufferFull) {
				t.Fatalf("after %v the hub ended the connection of a client that takes something every 20 seconds: %v (%q)", time.Since(began), err, data)
			}
			time.Sleep(20 * time.Second)
		}
		if took := time.Since(began); took < time.Minute {
			t.Fatalf("the client had the line after %v, so this shows nothing of a slow one", took)
		}
	})
}

func TestAnAnswerComesAfterTheLinesBeforeIt(t *testing.T) {
	for name, tc := range map[string]struct {
		method string
		params any
	}{
		"a refusal":                   {"session/unknown", map[string]any{}},
		"a part with the newest line": {legionacp.MethodSessionHistory, map[string]any{"sessionId": session, "from": 1, "to": 3}},
		"a part of older lines":       {legionacp.MethodSessionHistory, map[string]any{"sessionId": session, "from": 1, "to": 1}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := opened(t)
				c := r.dial()
				c.ask(legionacp.MethodAttach, joining("watch"))
				if _, err := bufio.NewReader(c.conn).ReadBytes('\n'); err != nil {
					t.Fatal(err)
				}
				r.says("one")
				synctest.Wait()
				r.says("two", "three")
				asked := c.ask(tc.method, tc.params)
				synctest.Wait()
				c.listen()
				if got := texts([]line{c.line(), c.line(), c.line()}); got != "one two three" {
					t.Fatalf("before the answer came %q, want each line from before the request", got)
				}
				c.answer(asked)
			})
		})
	}
}

func TestAClientThatIsBehindAtTheEndGetsTheRest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := opened(t)
		c := r.dial()
		c.ask(legionacp.MethodAttach, joining("watch"))
		slow := bufio.NewReaderSize(c.conn, 16)
		if _, err := slow.ReadString('\n'); err != nil {
			t.Fatal(err)
		}
		for i := range 100 {
			r.says(fmt.Sprint(i))
		}
		r.hub.Close("stopped")
		time.Sleep(4 * time.Second)
		var last string
		for {
			line, err := slow.ReadString('\n')
			if err != nil {
				break
			}
			last = line
			time.Sleep(20 * time.Millisecond)
		}
		if !strings.Contains(last, "_session_ended") {
			t.Errorf("the last line of a client that was behind is %q, want the end", last)
		}
	})
}

func TestTheProgramsOwnFieldsStay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := opened(t)
		c, _ := r.join("watch")
		r.hub.Update(json.RawMessage(`{"sessionId":"ses-1","new":[1],"update":{"sessionUpdate":"a_new_kind","deep":{"n":12345678901234567890,"t":"<&>"}},"_meta":{"model":"m-1"}}`))
		m := c.next()
		if l := parsed(t, m.Params); l.Meta.Line != 1 || l.Meta.Model != "m-1" || l.Update.Kind != "a_new_kind" {
			t.Fatalf("got the line %s", m.Params)
		}
		for _, part := range []string{`"new":[1]`, `"deep":{"n":12345678901234567890,"t":"<&>"}`} {
			if !strings.Contains(string(m.Params), part) {
				t.Errorf("the line %s lost %s", m.Params, part)
			}
		}
	})
}

func (r *rig) update(session, update string) {
	r.hub.Update(json.RawMessage(fmt.Sprintf(`{"sessionId":%q,"update":%s}`, session, update)))
}

func TestAJoinHasWhatStillHolds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.update(session, `{"sessionUpdate":"available_commands_update","availableCommands":[{"name":"compact"}]}`)
		r.hub.Open(session, acp.InitializeResponse{}, nil, legionacp.Sources{})
		r.update(session, `{"sessionUpdate":"session_info_update","title":"Repair","updatedAt":"then"}`)
		r.update(session, `{"sessionUpdate":"session_info_update","updatedAt":"now"}`)
		r.update(session, `{"sessionUpdate":"subagent_update","sessionId":"child-1","title":"Look","state":{"state":"running"}}`)
		r.update(session, `{"sessionUpdate":"subagent_update","sessionId":"child-2","title":"Test","state":{"state":"running"}}`)
		r.update("child-2", `{"sessionUpdate":"session_info_update","title":"a title of the child"}`)
		r.update(session, `{"sessionUpdate":"subagent_update","sessionId":"child-2","state":{"state":"idle","stopReason":"end_turn"}}`)
		r.update(session, `{"sessionUpdate":"subagent_update","sessionId":"child-1","description":"reads"}`)
		for _, update := range []string{
			`{"sessionUpdate":"config_option_update","configOptions":[]}`,
			`{"currentModeId":"build","sessionUpdate":"current_mode_update"}`,
			`{"entries":[],"sessionUpdate":"plan"}`,
			`{"plan":{"id":"p-1"},"sessionUpdate":"plan_update"}`,
			`{"sessionUpdate":"usage_update","size":200000,"used":1200}`,
			`{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"This does not hold."}}`,
		} {
			r.update(session, update)
		}
		r.hub.ProgramState("silent", time.Unix(1_798_606_872, 0))
		_, state := r.join("watch")
		var got []string
		for _, held := range state.Meta.State {
			var params struct {
				Update json.RawMessage `json:"update"`
			}
			if err := json.Unmarshal(held, &params); err != nil {
				t.Fatal(err)
			}
			got = append(got, fmt.Sprintf("%d %s", parsed(t, held).Meta.Line, params.Update))
		}
		want := []string{
			`1 {"availableCommands":[{"name":"compact"}],"sessionUpdate":"available_commands_update"}`,
			`3 {"sessionUpdate":"session_info_update","title":"Repair","updatedAt":"now"}`,
			`7 {"sessionId":"child-2","sessionUpdate":"subagent_update","state":{"state":"idle","stopReason":"end_turn"},"title":"Test"}`,
			`8 {"description":"reads","sessionId":"child-1","sessionUpdate":"subagent_update","state":{"state":"running"},"title":"Look"}`,
			`9 {"configOptions":[],"sessionUpdate":"config_option_update"}`,
			`10 {"currentModeId":"build","sessionUpdate":"current_mode_update"}`,
			`11 {"entries":[],"sessionUpdate":"plan"}`,
			`12 {"plan":{"id":"p-1"},"sessionUpdate":"plan_update"}`,
			`13 {"sessionUpdate":"usage_update","size":200000,"used":1200}`,
			`15 {"sessionUpdate":"_program_state","since":"2026-12-30T05:01:12Z","state":"silent"}`,
		}
		if !slices.Equal(got, want) {
			t.Fatalf("the join has the state\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	})
}

func TestAnUpdateThatChangesNothingAddsNoLine(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := opened(t)
		c, _ := r.join("watch")
		for _, tc := range []struct {
			update string
			adds   bool
		}{
			{`{"sessionUpdate":"session_info_update","title":"Repair","updatedAt":"then"}`, true},
			{`{"sessionUpdate":"session_info_update","title":"Repair","updatedAt":"then"}`, false},
			{`{"sessionUpdate":"session_info_update","title":"Repair"}`, false},
			{`{"sessionUpdate":"session_info_update","title":"Look"}`, true},
			{`{"sessionUpdate":"session_info_update","title":"Repair"}`, true},
			{`{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"ha"}}`, true},
			{`{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"ha"}}`, true},
			{`{"sessionUpdate":"config_option_update","configOptions":[{"id":"model","name":"Fast & small"}]}`, true},
			{`{"sessionUpdate":"config_option_update","configOptions":[{"name":"Fast \u0026 small","id":"model"}]}`, false},
		} {
			r.update(session, tc.update)
			if !tc.adds {
				c.silent()
				continue
			}
			c.line()
		}
		if from, lines := c.history(1, 6); from != 1 || len(lines) != 6 {
			t.Fatalf("the history begins at line %d and has %d lines, want 6 from line 1", from, len(lines))
		}
	})
}

func TestAPartThatGoesBeforeItIsReadIsGone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := opened(t)
		r.hub.KeepLines(20_000)
		long := strings.Repeat("x", 900)
		for range 12 {
			r.says(long)
		}
		c := r.dial()
		c.ask(legionacp.MethodAttach, joining("watch"))
		if _, err := bufio.NewReader(c.conn).ReadBytes('\n'); err != nil {
			t.Fatal(err)
		}
		r.says("the line that the client does not take yet")
		synctest.Wait()
		asked := c.ask(legionacp.MethodSessionHistory, map[string]any{"sessionId": session, "from": 1, "to": 1})
		synctest.Wait()
		for range 10 {
			r.says(long)
		}
		c.listen()
		c.line()
		var gone message
		for gone = c.next(); gone.ID == nil; gone = c.next() {
		}
		var data struct {
			Error string `json:"error"`
			First int64  `json:"dev.theorem.legion/first"`
		}
		if string(gone.ID) != fmt.Sprint(asked) || gone.Error == nil || gone.Error.Code != -32602 || json.Unmarshal(gone.Error.Data, &data) != nil || data.Error != "these lines are gone" || data.First < 2 {
			t.Fatalf("a part that went after the request got %+v (error %v), want that its lines are gone", gone, gone.Error)
		}
	})
}

func TestAJoinDropsTheOldestEndedSubagentsOverTheLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := opened(t)
		says := func(child int, state string) {
			r.update(session, fmt.Sprintf(`{"sessionUpdate":"subagent_update","sessionId":"child-%d","state":{"state":%q}}`, child, state))
		}
		held := func() []string {
			t.Helper()
			_, state := r.join("watch")
			var children []string
			for _, line := range state.Meta.State {
				var params struct {
					Update struct {
						Child string `json:"sessionId"`
					} `json:"update"`
				}
				if err := json.Unmarshal(line, &params); err != nil {
					t.Fatal(err)
				}
				children = append(children, params.Update.Child)
			}
			return children
		}
		for child := range 64 {
			says(child, "running")
		}
		says(20, "idle")
		says(10, "idle")
		r.update(session, `{"sessionUpdate":"subagent_update","sessionId":"child-20","title":"named after its end"}`)
		if got := held(); len(got) != 64 {
			t.Fatalf("the state has %d subagents, want all 64", len(got))
		}
		says(64, "running")
		if got := held(); len(got) != 64 || slices.Contains(got, "child-10") || !slices.Contains(got, "child-20") || !slices.Contains(got, "child-64") {
			t.Fatalf("the state has %d subagents %q, want 64 without child-10, which has the oldest line of the two that ended", len(got), got)
		}
		says(20, "running")
		says(65, "running")
		if got := held(); len(got) != 65 || !slices.Contains(got, "child-20") {
			t.Fatalf("the state has %d subagents %q, want all 65 that run, child-20 among them", len(got), got)
		}
	})
}

func TestALineHasItsTimeWhenItIsNotFromTheSavedConversation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		began := time.Now().UnixMilli()
		time.Sleep(time.Minute)
		r.says("old")
		r.hub.Open(session, acp.InitializeResponse{}, nil, legionacp.Sources{})
		r.says("new")
		at := time.Now().UnixMilli()
		time.Sleep(time.Minute)
		c, state := r.join("watch")
		if state.Meta.Start != began {
			t.Errorf("the log began at %d, want %d", state.Meta.Start, began)
		}
		if _, lines := c.history(1, 2); lines[0].Meta.At != 0 || lines[1].Meta.At != at {
			t.Errorf("the lines came at %d and %d, want none and %d", lines[0].Meta.At, lines[1].Meta.At, at)
		}
	})
}

func TestTheWordsOnTheConnection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.says("old")
		r.hub.Open(session, acp.InitializeResponse{AgentInfo: &acp.Implementation{Name: "program", Version: "7"}}, nil, legionacp.Sources{Kind: "none"})
		r.hub.TurnStarted("9c41", "m-81")
		r.update(session, `{"sessionUpdate":"current_mode_update","currentModeId":"auto"}`)
		conn := r.dial().conn
		lines := bufio.NewReader(conn)
		var used strings.Builder
		var called, keys, onLines []string
		asks := func(text string) {
			t.Helper()
			text = strings.ReplaceAll(text, "L/", "dev.theorem.legion/")
			used.WriteString(text)
			var asked struct {
				ID     any
				Method string
				Params struct {
					Meta map[string]any `json:"_meta"`
				}
			}
			if err := json.Unmarshal([]byte(text), &asked); err != nil {
				t.Fatal(err)
			}
			if asked.ID != nil {
				called = append(called, asked.Method)
				keys = slices.AppendSeq(keys, maps.Keys(asked.Params.Meta))
			}
			if _, err := conn.Write([]byte(text + "\n")); err != nil {
				t.Fatal(err)
			}
		}
		gets := func(want string) {
			t.Helper()
			got, err := lines.ReadBytes('\n')
			if err != nil {
				t.Fatal(err)
			}
			var texts [2]string
			for i, text := range []string{string(got), strings.ReplaceAll(want, "L/", "dev.theorem.legion/")} {
				var value any
				if err := json.Unmarshal([]byte(text), &value); err != nil {
					t.Fatalf("%s: %v", text, err)
				}
				sorted, err := json.Marshal(value)
				if err != nil {
					t.Fatal(err)
				}
				texts[i] = regexp.MustCompile(`"[0-9a-f-]{36}"`).ReplaceAllString(string(sorted), `"b2e0"`)
			}
			if texts[0] != texts[1] {
				t.Fatalf("the hub sent\n%s\nwant\n%s", texts[0], texts[1])
			}
			used.WriteString(texts[0])
			if strings.Contains(texts[0], `"method":"session/update"`) {
				onLines = append(onLines, regexp.MustCompile(`dev\.theorem\.legion/\w+`).FindAllString(texts[0], -1)...)
			}
		}

		hello := call[acp.InitializeResponse](r.connect(), acp.AgentMethodInitialize, map[string]any{"protocolVersion": 1})
		if hello.ProtocolVersion != 1 || hello.AgentInfo == nil || hello.AgentInfo.Name != "program" || hello.AgentInfo.Version != "7" {
			t.Fatalf("initialize names version %d and the program %+v, want version 1 and program 7", hello.ProtocolVersion, hello.AgentInfo)
		}
		var offered legionacp.ExtensionSet
		if err := hello.AgentCapabilities.Meta.Get(legionacp.KeyExtensions, &offered); err != nil {
			t.Fatal(err)
		}
		var steering legionacp.SteeringSupported
		if err := hello.Meta.Get(legionacp.SteeringKey, &steering); err != nil || !steering.Supported {
			t.Errorf("initialize says %+v about steering (%v), want that it is supported", steering, err)
		}
		asks(`{"jsonrpc":"2.0","id":"j","method":"session/attach","params":{"clientInfo":{"name":"envoy","version":"1"},"historyPolicy":"pending_only","_meta":{"L/actingFor":"person:ana@example.com","L/access":"write"}}}`)
		gets(`{"jsonrpc":"2.0","id":"j","result":{"sessionId":"ses-1","historyPolicy":"pending_only","_meta":{"L/log":"b2e0","L/logStart":946684800000,"L/first":1,"L/last":3,"L/turn":"9c41","L/sources":{"kind":"none"},"L/state":[
			{"sessionId":"ses-1","update":{"sessionUpdate":"current_mode_update","currentModeId":"auto"},"_meta":{"L/line":3,"L/at":946684800000}}]}}}`)
		asks(`{"jsonrpc":"2.0","id":2,"method":"_session/history","params":{"sessionId":"ses-1","from":1,"to":2}}`)
		gets(`{"jsonrpc":"2.0","id":2,"result":{"from":1,"to":2,"updates":[
			{"sessionId":"ses-1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"old"}},"_meta":{"L/line":1}},
			{"sessionId":"ses-1","update":{"sessionUpdate":"_turn_started","turn":"9c41","messageId":"m-81"},"_meta":{"L/line":2,"L/at":946684800000}}]}}`)
		asks(`{"jsonrpc":"2.0","id":3,"method":"_session/steering","params":{"sessionId":"ses-1","prompt":[{"type":"text","text":"Use main."}],"_meta":{"L/deliveryId":"m-82","L/key":"agent.ses-1.note","L/role":"lead","L/holderEpoch":7}}}`)
		gets(`{"jsonrpc":"2.0","id":3,"result":{"outcome":"injected"}}`)
		asks(`{"jsonrpc":"2.0","id":4,"method":"_session/shell","params":{"sessionId":"ses-1","command":"git status","_meta":{"L/deliveryId":"m-83"}}}`)
		gets(`{"jsonrpc":"2.0","id":4,"result":{"output":"On branch main","exitCode":0,"ended":"exit"}}`)
		asks(`{"jsonrpc":"2.0","method":"session/cancel","params":{"sessionId":"ses-1","_meta":{"L/turn":"9c41"}}}`)
		synctest.Wait()
		if got := r.agent.stopped(); !slices.Equal(got, []string{"9c41"}) {
			t.Fatalf("the stopped turns are %q, want 9c41", got)
		}
		r.hub.TurnEnded("9c41", "m-81", acp.StopReasonCancelled)
		gets(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"ses-1","update":{"sessionUpdate":"turn_complete","stopReason":"cancelled","messageId":"m-81","_meta":{"L/turn":"9c41"}},"_meta":{"L/line":4,"L/at":946684800000}}}`)
		if _, state := r.join("watch"); state.Meta.Turn != "" {
			t.Fatalf("a join after the turn says that the turn %q runs, want none", state.Meta.Turn)
		}
		r.hub.ProgramState("silent", time.Unix(1_798_606_872, 0))
		gets(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"ses-1","update":{"sessionUpdate":"_program_state","state":"silent","since":"2026-12-30T05:01:12Z"},"_meta":{"L/line":5,"L/at":946684800000}}}`)
		r.turn("9c42", "m-84", ana)
		gets(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"ses-1","update":{"sessionUpdate":"_turn_started","turn":"9c42","messageId":"m-84"},"_meta":{"L/line":6,"L/at":946684800000}}}`)
		gets(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"ses-1","update":{"sessionUpdate":"user_message_chunk","messageId":"m-84","content":{"type":"text","text":"m-84"},"_meta":{"L/actingFor":"person:ana@example.com"}},"_meta":{"L/line":7,"L/at":946684800000}}}`)
		r.update(session, `{"sessionUpdate":"cursor_update","cursorId":"before:7a","capabilities":{"rewind":{}}}`)
		gets(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"ses-1","update":{"sessionUpdate":"cursor_update","cursorId":"before:7a","capabilities":{"rewind":{}},"_meta":{"L/deliveryId":"m-84"}},"_meta":{"L/line":8,"L/at":946684800000}}}`)
		r.agent.rewind = func(back acphub.Rewind) (legionacp.RewindResult, *acp.RequestError) {
			point, _ := r.hub.Before(back)
			r.hub.Rewound(back, point)
			return legionacp.RewindResult{Rewound: true}, nil
		}
		asks(`{"jsonrpc":"2.0","id":5,"method":"_session/rewind","params":{"sessionId":"ses-1","cursorId":"before:7a","_meta":{"L/headSeq":8}}}`)
		gets(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"ses-1","update":{"sessionUpdate":"session_rewound","cursorId":"before:7a","_meta":{"L/from":7,"L/deliveryIds":["m-84"],"L/actingFor":"person:ana@example.com"}},"_meta":{"L/line":9,"L/at":946684800000}}}`)
		gets(`{"jsonrpc":"2.0","id":5,"result":{"rewound":true}}`)
		r.hub.Close("stopped")
		gets(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"ses-1","update":{"sessionUpdate":"_session_ended","reason":"stopped"},"_meta":{"L/line":10,"L/at":946684800000}}}`)

		for _, word := range slices.Concat(offered.Methods, offered.Requests, offered.Prompt, offered.NewSession, offered.LoadSession, offered.Update, offered.Notifications) {
			if !strings.Contains(used.String(), `"`+word+`"`) {
				t.Errorf("the hub offers %s, and nothing here shows it", word)
			}
		}
		for _, method := range called {
			if !slices.Contains(offered.Methods, method) {
				t.Errorf("the hub answers %s and does not offer it", method)
			}
		}
		for _, key := range keys {
			if !slices.Contains(slices.Concat(offered.Requests, offered.Prompt), key) {
				t.Errorf("the hub reads %s and does not offer it", key)
			}
		}
		for _, key := range onLines {
			if !slices.Contains(offered.Update, key) {
				t.Errorf("a line has %s, and the hub does not offer it", key)
			}
		}
	})
}

func TestTheStateOfASubagentsSessionIsNotKept(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		says := func(from, to int) {
			for i := range to - from {
				child := fmt.Sprintf("child-%d", from+i)
				r.update(session, fmt.Sprintf(`{"sessionUpdate":"subagent_update","sessionId":%q,"state":{"state":"idle"}}`, child))
				r.update(child, `{"sessionUpdate":"session_info_update","title":"Look"}`)
				r.update(child, `{"sessionUpdate":"plan","entries":[]}`)
			}
		}
		says(0, 100)
		r.hub.Open(session, acp.InitializeResponse{}, nil, legionacp.Sources{})
		says(100, 200)
		if _, _, state := r.hub.Held(); state != 64 {
			t.Fatalf("the hub holds %d states after 200 subagents, want the 64 subagents of the agent", state)
		}
	})
}

func TestTheHistoryOfASubagentHasItsLinesOnly(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := opened(t)
		r.says("one")
		r.names(session, "child-1")
		r.update("child-1", `{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"from the child"}}`)
		r.says("two")
		c, state := r.join("watch")
		for id, want := range map[string]string{session: "one  two", "child-1": "from the child", "child-0": ""} {
			page := call[struct {
				From    int64             `json:"from"`
				Updates []json.RawMessage `json:"updates"`
			}](c, legionacp.MethodSessionHistory, map[string]any{"sessionId": id, "from": 1, "to": state.Meta.Last})
			var lines []line
			for _, update := range page.Updates {
				lines = append(lines, parsed(t, update))
			}
			if page.From != 1 || page.Updates == nil || texts(lines) != want {
				t.Errorf("the lines of %s from %d are %q, want %q from 1", id, page.From, texts(lines), want)
			}
		}
	})
}

func TestACompactionEndsWhenTheProgramIsGone(t *testing.T) {
	const began, done = `{"sessionUpdate":"compaction_update","compactionId":"c-1","status":"in_progress"}`, `{"sessionUpdate":"compaction_update","compactionId":"c-1","status":"completed"}`
	for name, tc := range map[string]struct {
		updates []string
		reason  acp.StopReason
		want    []string
	}{
		"in the middle of a compaction": {[]string{began}, legionacp.StopReasonInterrupted, []string{"compaction_update in_progress", "compaction_update failed", "turn_complete ", "_session_ended "}},
		"after its end":                 {[]string{began, done}, legionacp.StopReasonInterrupted, []string{"compaction_update in_progress", "compaction_update completed", "turn_complete ", "_session_ended "}},
		"in one of a subagent":          {nil, legionacp.StopReasonInterrupted, []string{"subagent_update ", "compaction_update in_progress", "turn_complete ", "_session_ended "}},
		"after the turn's own end":      {[]string{began}, acp.StopReasonEndTurn, []string{"compaction_update in_progress", "turn_complete ", "compaction_update failed", "_session_ended "}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := opened(t)
				r.hub.TurnStarted("turn-1", "m-1")
				c, _ := r.join("watch")
				for _, update := range tc.updates {
					r.update(session, update)
				}
				if tc.updates == nil {
					r.names(session, "child-1")
					r.update("child-1", began)
				}
				r.hub.TurnEnded("turn-1", "m-1", tc.reason)
				r.hub.Close("program_ended")
				var got []string
				for m := range c.messages {
					var sent struct {
						Update struct {
							Kind       string `json:"sessionUpdate"`
							Compaction string `json:"compactionId"`
							Status     string `json:"status"`
						} `json:"update"`
					}
					if err := json.Unmarshal(m.Params, &sent); err != nil {
						t.Fatal(err)
					}
					if sent.Update.Status != "" && sent.Update.Compaction != "c-1" {
						t.Errorf("the line %s names another compaction", m.Params)
					}
					got = append(got, sent.Update.Kind+" "+sent.Update.Status)
				}
				if !slices.Equal(got, tc.want) {
					t.Fatalf("the client got %q, want %q", got, tc.want)
				}
			})
		})
	}
}

func TestAMessageComesOnceForAllItsTries(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := opened(t)
		c, _ := r.join("watch")
		goesIn := func(message string) {
			r.hub.Message(acphub.Message{ID: message, Blocks: []acp.ContentBlock{acp.TextBlock("Do it.")}})
		}
		comes := func(message string) {
			t.Helper()
			if got := c.line().Update; got.Kind != "user_message_chunk" || got.Message != message {
				t.Fatalf("got %+v, want the message %q", got, message)
			}
		}
		goesIn("m-1")
		comes("m-1")
		goesIn("m-2")
		comes("m-2")
		goesIn("m-1")
		c.silent()
	})
}

func TestAMessageSaysWhoWroteIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := opened(t)
		c, _ := r.join("watch")
		r.hub.Message(acphub.Message{ID: "m-1", Actor: "agent:legion", Blocks: []acp.ContentBlock{acp.TextBlock("Do it.")}})
		if got := c.line().Update; got.Kind != "user_message_chunk" || got.Message != "m-1" || got.Content.Text != "Do it." || got.Meta.Actor != "agent:legion" {
			t.Fatalf("got %+v, want the message with its writer", got)
		}
		r.hub.Message(acphub.Message{ID: "m-2", Blocks: []acp.ContentBlock{acp.TextBlock("Go on.")}})
		if got := string(c.next().Params); !strings.Contains(got, "Go on.") || strings.Contains(got, "actingFor") {
			t.Fatalf("got %s, want the message and no word about its writer", got)
		}
	})
}

func TestOnlyAClientThatMayWriteStopsATurn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := opened(t)
		r.hub.TurnStarted("turn-1", "")
		cancel := func(c *client, id string, meta map[string]any) []string {
			c.send(map[string]any{"method": acp.AgentMethodSessionCancel, "params": map[string]any{"sessionId": id, "_meta": meta}})
			synctest.Wait()
			return r.agent.stopped()
		}
		stop := func(access string, meta map[string]any) []string {
			c, _ := r.join(access)
			return cancel(c, session, meta)
		}
		named := map[string]any{legionacp.KeyTurn: "turn-0"}
		if got := cancel(r.connect(), session, named); len(got) != 0 {
			t.Fatalf("a client that did not join stopped %q", got)
		}
		other, _ := r.join("write")
		if got := cancel(other, "ses-2", named); len(got) != 0 {
			t.Fatalf("a stop for another session stopped %q", got)
		}
		for _, access := range []string{"watch", ""} {
			if got := stop(access, named); len(got) != 0 {
				t.Fatalf("a client with the access %q stopped %q", access, got)
			}
		}
		if got := stop("write", named); !slices.Equal(got, []string{"turn-0"}) {
			t.Fatalf("the stop named %q, want the turn that the client named", got)
		}
		if got := stop("write", nil); !slices.Equal(got, []string{"turn-0", "turn-1"}) {
			t.Fatalf("a stop with no turn named %q, want the running turn", got)
		}
	})
}

func TestTheRightOfAConnectionStays(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := opened(t)
		c, _ := r.join("watch")
		if refused := c.refused(legionacp.MethodAttach, joining("write")); refused.Code != -32600 {
			t.Fatalf("a second join answered the error %d, want -32600", refused.Code)
		}
		c.send(map[string]any{"method": acp.AgentMethodSessionCancel, "params": map[string]any{"sessionId": session, "_meta": map[string]any{legionacp.KeyTurn: "turn-1"}}})
		synctest.Wait()
		if got := r.agent.stopped(); len(got) != 0 {
			t.Fatalf("a client that joined to watch stopped %q", got)
		}
	})
}

func TestTheAnswersBeforeTheSessionIsOpenWaitForIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.says("from the saved conversation")
		c, early := r.connect(), r.connect()
		id, joins := c.ask(acp.AgentMethodInitialize, map[string]any{"protocolVersion": 1}), early.ask(legionacp.MethodAttach, joining("watch"))
		c.silent()
		early.silent()
		r.hub.Open(session, acp.InitializeResponse{
			AgentInfo:         &acp.Implementation{Name: "program", Version: "7"},
			AgentCapabilities: acp.AgentCapabilities{LoadSession: true, PromptCapabilities: acp.PromptCapabilities{Image: true}},
		}, nil, legionacp.Sources{})
		var hello acp.InitializeResponse
		if err := json.Unmarshal(c.answer(id).Result, &hello); err != nil {
			t.Fatal(err)
		}
		if hello.ProtocolVersion != 1 || hello.AgentInfo == nil || hello.AgentInfo.Name != "program" || !hello.AgentCapabilities.PromptCapabilities.Image {
			t.Fatalf("initialize answered %+v, want the program's name and what a prompt can hold", hello)
		}
		if hello.AgentCapabilities.LoadSession {
			t.Fatal("initialize offers session/load, which the hub does not serve")
		}
		var offered legionacp.ExtensionSet
		if err := hello.AgentCapabilities.Meta.Get(legionacp.KeyExtensions, &offered); err != nil || !slices.Contains(offered.Methods, legionacp.MethodSessionHistory) {
			t.Fatalf("initialize lists the methods %q (%v), want %s among them", offered.Methods, err, legionacp.MethodSessionHistory)
		}
		if want := []string{legionacp.KeyDeliveryID, legionacp.KeyMessageKey, legionacp.KeyRole, legionacp.KeyHolderEpoch}; !slices.Equal(offered.Prompt, want) {
			t.Fatalf("initialize lists %q for a message, want %q", offered.Prompt, want)
		}
		var waited joined
		if err := json.Unmarshal(early.answer(joins).Result, &waited); err != nil {
			t.Fatal(err)
		}
		for _, state := range []joined{waited, call[joined](c, legionacp.MethodAttach, joining("watch"))} {
			if state.Session != session || state.Meta.Last != 1 {
				t.Fatalf("the join answered %+v, want the session and the last line of the saved conversation", state)
			}
		}
	})
}

func TestTheSettingsOfAFreshSessionStandInTheState(t *testing.T) {
	setting := func(model string) string {
		return fmt.Sprintf(`[{"id":"model","name":"Model","type":"select","category":"model","currentValue":%q,"options":[{"name":"Fast","value":"fast"},{"name":"Deep","value":"deep"}]}]`, model)
	}
	var fast []acp.SessionConfigOption
	if err := json.Unmarshal([]byte(setting("fast")), &fast); err != nil {
		t.Fatal(err)
	}
	for name, given := range map[string]struct {
		options []acp.SessionConfigOption
		sent    string
		want    []string
	}{
		"from the answer that opened it":       {options: fast, want: []string{"fast"}},
		"the program sent them itself":         {options: fast, sent: "deep", want: []string{"deep"}},
		"a program that has none says nothing": {},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				if given.sent != "" {
					r.hub.Update(json.RawMessage(fmt.Sprintf(`{"sessionId":%q,"update":{"sessionUpdate":"config_option_update","configOptions":%s}}`, session, setting(given.sent))))
				}
				r.hub.Open(session, acp.InitializeResponse{}, given.options, legionacp.Sources{})
				_, state := r.join("watch")
				var got []string
				for _, held := range state.Meta.State {
					var line struct {
						Update struct {
							Kind    string `json:"sessionUpdate"`
							Options []struct {
								Value   string           `json:"currentValue"`
								Choices []map[string]any `json:"options"`
							} `json:"configOptions"`
						} `json:"update"`
					}
					if err := json.Unmarshal(held, &line); err != nil {
						t.Fatal(err)
					}
					if line.Update.Kind != "config_option_update" || len(line.Update.Options) != 1 || len(line.Update.Options[0].Choices) != 2 {
						t.Fatalf("the state has %s, want the setting with its two choices", held)
					}
					got = append(got, line.Update.Options[0].Value)
				}
				if !slices.Equal(got, given.want) || state.Meta.Last != int64(len(given.want)) {
					t.Fatalf("the state shows the models %q after %d lines, want %q", got, state.Meta.Last, given.want)
				}
			})
		})
	}
}

func TestRequestsThatTheHubRefuses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := opened(t)
		r.says("one")
		c, _ := r.join("watch")
		other := joining("watch")
		other["sessionId"] = "ses-0"
		for _, refused := range []struct {
			method string
			params any
			code   int
		}{
			{legionacp.MethodAttach, other, -32001},
			{legionacp.MethodSessionHistory, map[string]any{"sessionId": session, "from": 1, "to": 2}, -32602},
			{legionacp.MethodSessionHistory, map[string]any{"sessionId": session, "from": 0, "to": 1}, -32602},
			{legionacp.MethodSessionHistory, map[string]any{"sessionId": session, "from": 2, "to": 1}, -32602},
			{legionacp.MethodSessionHistory, "no object", -32602},
			{acp.AgentMethodSessionNew, map[string]any{"cwd": "/"}, -32601},
		} {
			if got := c.refused(refused.method, refused.params); got.Code != refused.code {
				t.Errorf("%s with %v answered the error %d, want %d", refused.method, refused.params, got.Code, refused.code)
			}
		}
	})
}

func TestARequestThatWaitsForTheSessionGetsItsEnd(t *testing.T) {
	for method, params := range map[string]any{
		acp.AgentMethodInitialize: map[string]any{"protocolVersion": 1},
		legionacp.MethodAttach:    joining("watch"),
	} {
		t.Run(method, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				c := r.connect()
				asked := c.ask(method, params)
				synctest.Wait()
				r.hub.Close("program_ended")
				refusal := c.answer(asked).Error
				var data struct {
					Reason string `json:"reason"`
				}
				if refusal == nil || refusal.Code != -32603 || json.Unmarshal(refusal.Data, &data) != nil || data.Reason != "session_ended" {
					t.Fatalf("a request got the error %+v, want session_ended", refusal)
				}
				if _, open := <-c.messages; open {
					t.Fatal("the connection stays open after the end")
				}
			})
		})
	}
}

func TestTheEndReachesEachClientBeforeItsConnectionCloses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := opened(t)
		c, _ := r.join("watch")
		r.says("last words")
		r.hub.Close("stopped")
		if got := c.line().Update.Content.Text; got != "last words" {
			t.Fatalf("got %q before the end, want the last words", got)
		}
		if ended := c.line(); ended.Update.Kind != "_session_ended" || ended.Update.Ended != "stopped" {
			t.Fatalf("got %+v, want the end of the session", ended)
		}
		select {
		case m, open := <-c.messages:
			if open {
				t.Fatalf("got %+v after the end", m)
			}
		case <-time.After(time.Hour):
			t.Fatal("the connection is still open an hour after the end")
		}
	})
}

func TestTheFilesOfTheLinesCloseAtTheEnd(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		hub := acphub.New(t.TempDir(), &stops{}, slog.New(slog.DiscardHandler))
		hub.Open(session, acp.InitializeResponse{}, nil, legionacp.Sources{})
		hub.Update(json.RawMessage(`{"sessionId":"ses-1","update":{"sessionUpdate":"plan"}}`))
		if open := hub.OpenFiles(); open != 1 {
			t.Fatalf("a hub with one line has %d open files, want 1", open)
		}
		ctx, end := context.WithCancel(t.Context())
		end()
		at := &listener{open: make(chan net.Conn), closed: make(chan struct{})}
		_ = at.Close()
		hub.Serve(ctx, at)
		if open := hub.OpenFiles(); open != 0 {
			t.Fatalf("after the end of the hub %d files are open, want none", open)
		}
	})
}

func TestTheLinesFollowNoSymlink(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		link := filepath.Join(t.TempDir(), "journal")
		if err := os.Symlink(t.TempDir(), link); err != nil {
			t.Fatal(err)
		}
		hub := acphub.New(link, &stops{}, slog.New(slog.DiscardHandler))
		hub.Update(json.RawMessage(`{"sessionId":"ses-1","update":{"sessionUpdate":"plan"}}`))
		if open := hub.OpenFiles(); open != 0 {
			t.Fatalf("a hub whose directory is a symlink has %d open files, want none", open)
		}
	})
}

func TestTheLinesLeaveNoFileBehind(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		hub := acphub.New(dir, &stops{}, slog.New(slog.DiscardHandler))
		hub.Update(json.RawMessage(`{"sessionId":"ses-1","update":{"sessionUpdate":"plan"}}`))
		left, err := os.ReadDir(dir)
		if err != nil || len(left) != 0 {
			t.Fatalf("the directory holds %v (%v) while the hub runs, want nothing that a crash can leave", left, err)
		}
	})
}
