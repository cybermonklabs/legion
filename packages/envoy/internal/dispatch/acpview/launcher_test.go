//go:build testhooks

package acpview

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/legionacp"
)

const (
	dispatchSession = "0b0f4a4e-9d0b-4a53-9a51-0d6f7c1f2a11"
	programSession  = "root"
	logStart        = int64(1_798_605_000_000)
)

type launcher struct {
	t *testing.T

	mu        sync.Mutex
	log       string
	start     int64
	lines     []json.RawMessage
	turn      string
	state     []json.RawMessage
	partBytes int
	dropped   int64
	refusals  int
	leaks     bool
	clients   map[net.Conn]string
	cancels   []string
	gone      bool
	sets      []string
	refusal   string
	rewound   string
	rewinds   string
	options   json.RawMessage
	silent    bool
	hangsUp   bool
	dials     int
	reads     int
	reading   func()
}

func startLauncher(t *testing.T) *launcher {
	l := &launcher{t: t, log: "log-1", start: logStart, partBytes: 1 << 20, clients: map[net.Conn]string{}}
	t.Cleanup(l.dropClients)
	return l
}

func (l *launcher) dial(_ context.Context, sessionID string) (io.ReadWriteCloser, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.dials++
	if l.gone || sessionID != dispatchSession {
		return nil, fmt.Errorf("the relay: %w", agentstream.ErrNoResponder)
	}
	near, far := net.Pipe()
	go l.serve(far)
	return near, nil
}

func (l *launcher) serve(conn net.Conn) {
	scanner := bufio.NewScanner(conn)
	scanner.Buffer(nil, 16<<20)
	for scanner.Scan() {
		var asked struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &asked); err != nil {
			l.t.Errorf("the launcher got a line that is no request: %v", err)
			return
		}
		l.mu.Lock()
		switch asked.Method {
		case "initialize":
			l.write(conn, asked.ID, acp.InitializeResponse{ProtocolVersion: acp.ProtocolVersionNumber})
		case "session/attach":
			var joining struct {
				Meta map[string]string `json:"_meta"`
			}
			if err := json.Unmarshal(asked.Params, &joining); err != nil {
				l.t.Errorf("a join that does not decode: %v", err)
			}
			meta := acp.Meta{}
			for key, value := range map[string]any{
				"dev.theorem.legion/log": l.log, "dev.theorem.legion/logStart": l.start, "dev.theorem.legion/first": l.dropped + 1,
				"dev.theorem.legion/last": len(l.lines), "dev.theorem.legion/state": l.state, "dev.theorem.legion/turn": l.runningTurn(),
			} {
				raw, _ := json.Marshal(value)
				meta[key] = raw
			}
			l.write(conn, asked.ID, legionacp.AttachResult{SessionID: programSession, HistoryPolicy: legionacp.HistoryPendingOnly, Meta: meta})
			l.clients[conn] = joining.Meta["dev.theorem.legion/access"] + " " + joining.Meta["dev.theorem.legion/actingFor"]
		case "session/cancel":
			var stop struct {
				SessionID string            `json:"sessionId"`
				Meta      map[string]string `json:"_meta"`
			}
			if err := json.Unmarshal(asked.Params, &stop); err != nil {
				l.t.Errorf("a stop that does not decode: %v", err)
			}
			l.cancels = append(l.cancels, l.clients[conn]+" stops "+stop.SessionID+" "+stop.Meta["dev.theorem.legion/turn"])
		case "$/cancel_request":
		case "session/set_config_option":
			var change struct{ SessionID, ConfigID, Value string }
			if err := json.Unmarshal(asked.Params, &change); err != nil {
				l.t.Errorf("a change of a setting that does not decode: %v", err)
			}
			l.sets = append(l.sets, l.clients[conn]+" sets "+change.SessionID+" "+change.ConfigID+"="+change.Value)
			switch {
			case l.silent:
			case l.hangsUp:
				_ = conn.Close()
			case l.refusal != "":
				l.refuse(conn, asked.ID, l.refusal)
			default:
				l.write(conn, asked.ID, map[string]any{"configOptions": l.options})
			}
		case "_session/rewind":
			var back struct {
				SessionID, CursorID string
				Meta                map[string]int64 `json:"_meta"`
			}
			if err := json.Unmarshal(asked.Params, &back); err != nil {
				l.t.Errorf("a request to take back that does not decode: %v", err)
			}
			l.sets = append(l.sets, fmt.Sprintf("%s takes back %s of %s, having line %d", l.clients[conn], back.CursorID, back.SessionID, back.Meta["dev.theorem.legion/headSeq"]))
			switch {
			case l.hangsUp:
				_ = conn.Close()
			case l.refusal != "":
				l.refuse(conn, asked.ID, l.refusal)
			default:
				if l.rewinds != "" {
					l.append(l.rewinds)
				}
				l.write(conn, asked.ID, json.RawMessage(l.rewound))
			}
		case "_session/history":
			var params legionacp.SessionHistoryParams
			if err := json.Unmarshal(asked.Params, &params); err != nil {
				l.t.Errorf("a history request that does not decode: %v", err)
			}
			l.reads++
			if l.refusals > 0 {
				l.refusals--
				l.refuse(conn, asked.ID, `{"code":-32603,"message":"Internal error"}`)
				l.mu.Unlock()
				continue
			}
			if params.To > int64(len(l.lines)) {
				l.refuse(conn, asked.ID, `{"code":-32602,"message":"Invalid params"}`)
				l.mu.Unlock()
				continue
			}
			if params.To <= l.dropped {
				l.refuse(conn, asked.ID, fmt.Sprintf(`{"code":-32602,"message":"Invalid params","data":{"error":"these lines are gone","dev.theorem.legion/first":%d}}`, l.dropped+1))
				l.mu.Unlock()
				continue
			}
			answer := l.part(params)
			if reading := l.reading; reading != nil {
				l.reading = nil
				l.mu.Unlock()
				reading()
				l.mu.Lock()
			}
			l.write(conn, asked.ID, answer)
		default:
			l.t.Errorf("a viewer sent %s", asked.Method)
		}
		l.mu.Unlock()
	}
}

func (l *launcher) runningTurn() string {
	turn := l.turn
	for _, raw := range l.lines {
		if !bytes.Contains(raw, []byte("turn_")) {
			continue
		}
		read, _ := readLine(raw)
		switch read.update.Kind {
		case "_turn_started":
			turn = read.update.Turn
		case "turn_complete":
			turn = ""
		}
	}
	return turn
}

func (l *launcher) part(asked legionacp.SessionHistoryParams) legionacp.SessionHistoryResult[json.RawMessage] {
	answer := legionacp.SessionHistoryResult[json.RawMessage]{From: asked.To + 1, To: asked.To, Updates: []json.RawMessage{}}
	owned := fmt.Appendf(nil, `{"sessionId":%q,`, asked.SessionID)
	size := 0
	for number := asked.To; number >= max(asked.From, l.dropped+1); number-- {
		line := l.lines[number-1]
		if size += len(line); size > l.partBytes && number != asked.To {
			break
		}
		answer.From = number
		if bytes.HasPrefix(line, owned) || l.leaks {
			answer.Updates = append(answer.Updates, line)
		}
	}
	slices.Reverse(answer.Updates)
	return answer
}

func (l *launcher) write(conn net.Conn, id json.RawMessage, result any) {
	_, _ = conn.Write(append(encode(map[string]any{"jsonrpc": "2.0", "id": id, "result": result}), '\n'))
}

func (l *launcher) refuse(conn net.Conn, id json.RawMessage, refusal string) {
	_, _ = conn.Write(append(encode(map[string]any{"jsonrpc": "2.0", "id": id, "error": json.RawMessage(refusal)}), '\n'))
}

func (l *launcher) drop(lines int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.dropped = lines
}

func (l *launcher) say(session string, updates ...string) {
	l.t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, update := range updates {
		number := len(l.lines) + 1
		line := fmt.Sprintf(`{"sessionId":%q,"update":%s,"_meta":{%q:%d,%q:%d}}`, session, update,
			"dev.theorem.legion/line", number, "dev.theorem.legion/at", l.start+int64(number)*10)
		l.append(line)
	}
}

func saved(updates []string) []string {
	read := make([]update, len(updates))
	words, last := map[string]string{}, map[string]int{}
	for i, text := range updates {
		if err := json.Unmarshal([]byte(text), &read[i]); err != nil {
			panic(err)
		}
		if output := read[i].Meta.Output; output != nil {
			words[read[i].ToolCallID] += output.Data
			last[read[i].ToolCallID] = i
		}
	}
	var lines []string
	for i, text := range updates {
		u := read[i]
		switch {
		case strings.Contains(u.Kind, "turn_") || u.Kind == "_message_state":
		case u.Meta.Output == nil:
			lines = append(lines, text)
		case last[u.ToolCallID] == i:
			lines = append(lines, printed(u.ToolCallID, words[u.ToolCallID]))
		}
	}
	return lines
}

func (l *launcher) load(updates ...string) {
	l.t.Helper()
	for _, update := range updates {
		l.loadAt(0, update)
	}
}

func (l *launcher) loadTimed(updates ...string) {
	l.t.Helper()
	for _, update := range updates {
		l.loadAt(l.start-1_000_000+int64(len(l.lines)), update)
	}
}

func (l *launcher) loadAt(at int64, update string) {
	l.t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	known := ""
	if at != 0 {
		known = fmt.Sprintf(`,%q:%d`, "dev.theorem.legion/at", at)
	}
	l.append(fmt.Sprintf(`{"sessionId":%q,"update":%s,"_meta":{%q:%d%s}}`, programSession, update, "dev.theorem.legion/line", len(l.lines)+1, known))
}

func (l *launcher) append(line string) {
	l.t.Helper()
	if !json.Valid([]byte(line)) {
		l.t.Fatalf("a line that is no JSON: %s", line)
	}
	l.lines = append(l.lines, json.RawMessage(line))
	for conn := range l.clients {
		_, _ = conn.Write([]byte(`{"jsonrpc":"2.0","method":"session/update","params":` + line + "}\n"))
	}
}

func (l *launcher) leave(gone bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.gone = gone
}

func (l *launcher) dropClients() {
	l.mu.Lock()
	defer l.mu.Unlock()
	for conn := range l.clients {
		_ = conn.Close()
		delete(l.clients, conn)
	}
}

func (l *launcher) away(meanwhile func()) {
	l.mu.Lock()
	lost := l.clients
	l.clients = map[net.Conn]string{}
	l.mu.Unlock()
	meanwhile()
	for conn := range lost {
		_ = conn.Close()
	}
}

type viewer struct {
	t      *testing.T
	source *Source

	mu     sync.Mutex
	frames []agentstream.Frame
	ended  int
	stop   func()
}

func newSource(t *testing.T, l *launcher, others agentstream.Source) *Source {
	t.Helper()
	source := New(l.dial, others, clocktest.Held())
	t.Cleanup(source.Close)
	return source
}

func watch(t *testing.T, source *Source) *viewer {
	t.Helper()
	v := &viewer{t: t, source: source}
	stop, err := source.Subscribe(dispatchSession, func(frame agentstream.Frame) {
		v.mu.Lock()
		defer v.mu.Unlock()
		if frame == nil {
			v.ended++
			return
		}
		v.frames = append(v.frames, frame)
	})
	if err != nil {
		t.Fatal(err)
	}
	v.stop = sync.OnceFunc(stop)
	t.Cleanup(v.stop)
	return v
}

func (v *viewer) losesItsAgent(l *launcher) {
	v.t.Helper()
	v.source.clock.(*clocktest.Fake).Advance(joinTimeout)
	l.leave(true)
	l.dropClients()
	testwait.Eventually(v.t, "the view ends when its agent goes", func() bool {
		v.mu.Lock()
		defer v.mu.Unlock()
		return v.ended == 1
	})
	l.leave(false)
}

func (v *viewer) replay() replayFrame {
	v.t.Helper()
	ctx, cancel := context.WithTimeout(v.t.Context(), 10*time.Second)
	defer cancel()
	frame, err := v.source.Replay(ctx, dispatchSession)
	if err != nil {
		v.t.Fatalf("Replay: %v", err)
	}
	var replay replayFrame
	if err := json.Unmarshal(frame, &replay); err != nil {
		v.t.Fatal(err)
	}
	replay.fromTheStart = bytes.Contains(frame, []byte(`,"earlier":null`))
	if replay.SessionID != dispatchSession {
		v.t.Fatalf("the replay names session %q", replay.SessionID)
	}
	if replay.Frames == nil {
		v.t.Errorf("the page drops a replay whose frames are no list: %.200s", frame)
	}
	for _, raw := range replay.Frames {
		var frame shownFrame
		if _ = json.Unmarshal(raw, &frame); frame.Kind == "plan" || frame.Kind == "subagents" {
			v.t.Errorf("the replay holds a frame of kind %s, which an older page cannot read there", frame.Kind)
		}
	}
	replay.Frames = append(replay.Frames, v.live()...)
	return replay
}

func (v *viewer) live() []json.RawMessage {
	v.mu.Lock()
	defer v.mu.Unlock()
	frames := make([]json.RawMessage, len(v.frames))
	for i, frame := range v.frames {
		frames[i] = json.RawMessage(frame)
	}
	return frames
}

func (v *viewer) waitFor(what string, page *screen, holds func() bool) {
	v.t.Helper()
	testwait.Eventually(v.t, what, func() bool {
		v.source.clock.(*clocktest.Fake).Advance(contracts.AgentStreamSnapshotIntervalMS * time.Millisecond)
		page.apply(v.live())
		return holds()
	})
}

type replayFrame struct {
	SessionID    string            `json:"session_id"`
	Seq          int64             `json:"seq"`
	Frames       []json.RawMessage `json:"frames"`
	Earlier      *string           `json:"earlier"`
	fromTheStart bool
	Conversation struct {
		ID  string `json:"id"`
		Seq int64  `json:"seq"`
	} `json:"conversation"`
}

func page(t *testing.T, source *Source, before string) (frames []json.RawMessage, earlier string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	frame, err := source.History(ctx, dispatchSession, before)
	if err != nil {
		t.Fatalf("History(%q): %v", before, err)
	}
	if !agentstream.ValidHistoryPage(frame, dispatchSession) {
		t.Fatalf("History(%q) answered what Dispatch refuses: %.400s", before, frame)
	}
	var answer struct {
		Frames  []json.RawMessage `json:"frames"`
		Earlier string            `json:"earlier"`
	}
	if err := json.Unmarshal(frame, &answer); err != nil {
		t.Fatal(err)
	}
	return answer.Frames, answer.Earlier
}

type shownFrame struct {
	Kind    string `json:"kind"`
	Seq     int64  `json:"seq"`
	Message struct {
		ID        string `json:"id"`
		Role      string `json:"role"`
		At        int64  `json:"at"`
		Tie       string `json:"historyTie"`
		EventKind string `json:"eventKind"`
		Streaming bool   `json:"streaming"`
		Delivery  string `json:"dispatchMessageId"`
		Author    struct {
			Kind string `json:"kind"`
			ID   string `json:"id"`
		} `json:"author"`
		State struct {
			Name   string `json:"name"`
			Reason string `json:"reason"`
			At     int64  `json:"at"`
		} `json:"state"`
		Model    string `json:"model"`
		TakeBack string `json:"takeBackCursor"`
		Images   []struct {
			MimeType string `json:"mimeType"`
			Bytes    int    `json:"bytes"`
			Cursor   string `json:"cursor"`
		} `json:"images"`
		Jobs []struct {
			ID         string `json:"jobId"`
			Tool       string `json:"toolName"`
			Status     string `json:"status"`
			DurationMs int64  `json:"durationMs"`
		} `json:"backgroundJobs"`
		Parts []struct {
			Type string `json:"type"`
			Text string `json:"text"`
			Tool string `json:"toolName"`
			Args string `json:"argsText"`
			Name string `json:"title"`

			ID        string `json:"toolCallId"`
			Status    string `json:"status"`
			StartedAt int64  `json:"startedAt"`
		} `json:"parts"`
	} `json:"message"`
	Result struct {
		ID      string `json:"toolCallId"`
		Tool    string `json:"toolName"`
		Output  string `json:"output"`
		IsError bool   `json:"isError"`
		At      int64  `json:"at"`
		EndedAt int64  `json:"endedAt"`
	} `json:"result"`
}

type screen struct {
	t       *testing.T
	rows    map[string]shownFrame
	results map[string]shownFrame
	state   map[string]map[string]any
	seqs    map[string]int64
}

func newScreen(t *testing.T) *screen {
	return &screen{t: t, rows: map[string]shownFrame{}, results: map[string]shownFrame{}, state: map[string]map[string]any{}, seqs: map[string]int64{}}
}

func (s *screen) apply(frames []json.RawMessage) *screen {
	s.t.Helper()
	for _, raw := range frames {
		var frame shownFrame
		if err := json.Unmarshal(raw, &frame); err != nil {
			s.t.Fatalf("%v in %s", err, raw)
		}
		kind := strings.TrimSuffix(frame.Kind, "-cleared")
		key := kind
		switch frame.Kind {
		case "message":
			key = "m:" + frame.Message.ID
		case "tool-result":
			key = "t:" + frame.Result.ID
		}
		if s.seqs[key] >= frame.Seq {
			continue
		}
		s.seqs[key] = frame.Seq
		switch frame.Kind {
		case "message":
			s.rows[frame.Message.ID] = frame
		case "tool-result":
			s.results[frame.Result.ID] = frame
		default:
			var state map[string]any
			if err := json.Unmarshal(raw, &state); err != nil {
				s.t.Fatal(err)
			}
			delete(state, "v")
			delete(state, "kind")
			delete(state, "seq")
			s.state[kind] = state
		}
	}
	return s
}

func (s *screen) startsAgain(replay replayFrame) *screen {
	for key, seq := range s.seqs {
		row, isRow := strings.CutPrefix(key, "m:")
		result, isResult := strings.CutPrefix(key, "t:")
		if (isRow || isResult) && seq <= replay.Conversation.Seq {
			delete(s.seqs, key)
			delete(s.rows, row)
			delete(s.results, result)
		}
	}
	delete(s.state, "subagents")
	return s.apply(replay.Frames)
}

func (s *screen) text() string {
	rows := make([]shownFrame, 0, len(s.rows))
	for _, row := range s.rows {
		rows = append(rows, row)
	}
	slices.SortFunc(rows, func(a, b shownFrame) int {
		if a.Message.At != b.Message.At {
			return int(a.Message.At - b.Message.At)
		}
		return strings.Compare(a.Message.Tie, b.Message.Tie)
	})
	var out strings.Builder
	for _, row := range rows {
		m := row.Message
		fmt.Fprintf(&out, "%s", m.Role)
		if m.Delivery != "" {
			fmt.Fprintf(&out, " (message %s)", m.Delivery)
		}
		if m.Author.Kind != "" {
			fmt.Fprintf(&out, " (%s %s)", m.Author.Kind, m.Author.ID)
		}
		if m.State.At != 0 {
			fmt.Fprintf(&out, " (%s)", strings.TrimSpace(m.State.Name+" "+m.State.Reason))
		}
		if strings.HasPrefix(m.ID, "e:") {
			fmt.Fprintf(&out, " (%s)", strings.TrimSpace("event "+m.EventKind))
		}
		if m.Streaming {
			out.WriteString(" (streaming)")
		}
		out.WriteString("\n")
		for _, part := range m.Parts {
			switch part.Type {
			case "tool-call":
				fmt.Fprintf(&out, "  %s %s", part.Tool, strings.Join(strings.Fields(part.Args), " "))
				if part.Name != "" {
					fmt.Fprintf(&out, " %q", part.Name)
				}
				out.WriteString("\n")
			default:
				fmt.Fprintf(&out, "  %s: %s\n", part.Type, strings.ReplaceAll(part.Text, "\n", "⏎"))
			}
		}
		for _, image := range m.Images {
			fmt.Fprintf(&out, "  picture %s %d\n", image.MimeType, image.Bytes)
		}
		for _, job := range m.Jobs {
			fmt.Fprintf(&out, "  job %s %s %s %dms\n", cmp.Or(job.Tool, "?"), job.ID, job.Status, job.DurationMs)
		}
	}
	ids := make([]string, 0, len(s.results))
	for id := range s.results {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		result := s.results[id].Result
		word := "ok"
		if result.IsError {
			word = "failed"
		}
		fmt.Fprintf(&out, "result %s %s: %s\n", id, word, strings.ReplaceAll(result.Output, "\n", "⏎"))
	}
	return out.String()
}

func (s *screen) want(want string) {
	s.t.Helper()
	shown, wanted := strings.Split(strings.TrimSpace(s.text()), "\n"), strings.Split(strings.TrimSpace(want), "\n")
	for i := range max(len(shown), len(wanted)) {
		if i < len(shown) && i < len(wanted) && shown[i] == wanted[i] {
			continue
		}
		part := func(lines []string) string {
			return strings.Join(lines[min(max(0, i-3), len(lines)):min(i+8, len(lines))], "\n")
		}
		differ := ""
		if i < len(shown) && i < len(wanted) {
			at := 0
			for at < min(len(shown[i]), len(wanted[i])) && shown[i][at] == wanted[i][at] {
				at++
			}
			differ = fmt.Sprintf(" from character %d, %.80q, not %.80q", at, shown[i][at:], wanted[i][at:])
		}
		s.t.Errorf("line %d of what the page shows is wrong%s:\n%s\n\nwant\n%s", i+1, differ, part(shown), part(wanted))
		return
	}
}
