package beside

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"slices"
	"sync"
	"testing"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/internal/testtmp"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/legionacp"
)

const hubSession = "conversation-1"

type hub struct {
	t testing.TB

	mu           sync.Mutex
	session      string
	away         bool
	gone         bool
	noSteering   bool
	greeted      int
	noPictures   bool
	unsure       bool
	starts       int
	turn         string
	turns        int
	conversation []string
	texts        map[string]string
	blocks       map[string][]acp.ContentBlock
	writers      map[string]string
	keys         map[string][]string
	waiting      []string
	states       map[string]string
	held         map[string]bool
	told         map[string]bool
	never        map[string]string
	sources      string
	refuses      map[string]bool
	closed       bool
	fates        map[string]string
	late         func(legionacp.SteeringResult)
	clients      map[*hubClient]bool
	joins        []legionacp.AttachParams
	asked        int
	calls        map[string][]string
	idle         func()
	forks        bool
	questions    []string
	shell        func() (any, *acp.RequestError)
	runs         []string
	ran          map[string]any
	turnedAway   int
}

type hubClient struct {
	conn    net.Conn
	copy    string
	joined  bool
	took    map[string]bool
	prompts map[string]json.RawMessage
}

func startHub(t testing.TB) *hub {
	h := &hub{
		t: t, session: hubSession, starts: 1, texts: map[string]string{}, blocks: map[string][]acp.ContentBlock{}, writers: map[string]string{}, keys: map[string][]string{},
		states: map[string]string{}, held: map[string]bool{}, told: map[string]bool{}, never: map[string]string{}, refuses: map[string]bool{}, fates: map[string]string{}, clients: map[*hubClient]bool{}, calls: map[string][]string{}, ran: map[string]any{},
	}
	t.Cleanup(h.stop)
	return h
}

func (h *hub) dial(context.Context) (io.ReadWriteCloser, error) {
	ours, theirs := net.Pipe()
	if !h.admit(theirs) {
		return nil, fmt.Errorf("the launcher is away")
	}
	return ours, nil
}

func (h *hub) listen() string {
	socket := testtmp.Socket(h.t, "hub")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			if !h.admit(conn) {
				_ = conn.Close()
			}
		}
	}()
	return socket
}

func (h *hub) admit(conn net.Conn) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.away {
		return false
	}
	c := &hubClient{conn: conn, prompts: map[string]json.RawMessage{}, took: map[string]bool{}}
	h.clients[c] = true
	go h.serve(c)
	return true
}

func (h *hub) serve(c *hubClient) {
	lines := bufio.NewScanner(c.conn)
	lines.Buffer(nil, 16<<20)
	for lines.Scan() {
		var asked struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if json.Unmarshal(lines.Bytes(), &asked) != nil {
			h.t.Errorf("the program sent a line that is no JSON: %s", lines.Text())
			return
		}
		h.answer(c, asked.Method, asked.ID, asked.Params)
	}
}

var (
	wentIn   = legionacp.SteeringResult{Outcome: legionacp.OutcomeInjected}
	mayStart = legionacp.SteeringResult{Outcome: legionacp.OutcomePromptRequired, Reason: legionacp.ReasonNoRunningTurn}
	stopped  = legionacp.SteeringResult{Outcome: legionacp.OutcomePromptRequired, Reason: "stopped"}
)

func (h *hub) answer(c *hubClient, method string, id, params json.RawMessage) {
	var idle func()
	h.mu.Lock()
	defer func() {
		h.mu.Unlock()
		if idle != nil {
			idle()
		}
	}()
	switch method {
	case acp.AgentMethodInitialize:
		h.greeted++
		if h.gone {
			c.reply(id, nil, acp.NewInternalError(map[string]string{"reason": legionacp.ErrSessionEnded}))
			return
		}
		answer := acp.InitializeResponse{ProtocolVersion: acp.ProtocolVersionNumber}
		answer.AgentCapabilities.PromptCapabilities.Image = !h.noPictures
		if !h.noSteering {
			answer.Meta = meta(h.t, legionacp.SteeringKey, legionacp.SteeringSupported{Supported: true})
		}
		if h.forks {
			answer.AgentCapabilities.SessionCapabilities.Fork = &acp.SessionForkCapabilities{}
		}
		if h.shell != nil {
			answer.AgentCapabilities.Meta = meta(h.t, legionacp.KeyExtensions, legionacp.ExtensionSet{Methods: []string{legionacp.MethodShell}})
		}
		c.reply(id, answer, nil)
	case acp.AgentMethodSessionFork:
		if !h.shutLocked(c, id) {
			c.copy = "copy-of-" + h.session
			c.reply(id, acp.UnstableForkSessionResponse{SessionId: acp.SessionId(c.copy)}, nil)
		}
	case legionacp.MethodShell:
		if !h.shutLocked(c, id) {
			h.commandLocked(c, id, params)
		}
	case legionacp.MethodAttach:
		var asked legionacp.AttachParams
		h.read(params, &asked)
		h.joins = append(h.joins, asked)
		c.joined = true
		state := acp.Meta{}
		if h.turn != "" {
			state = meta(h.t, legionacp.KeyTurn, h.turn)
		}
		if h.sources != "" {
			maps.Copy(state, meta(h.t, keySources, json.RawMessage(h.sources)))
		}
		c.reply(id, legionacp.AttachResult{SessionID: h.session, HistoryPolicy: legionacp.HistoryPendingOnly, Meta: state}, nil)
	case legionacp.MethodSteering:
		message, known := h.message(c, method, id, params)
		switch {
		case known:
		case h.turn == "":
			answer := mayStart
			if h.held[message] {
				h.dropLocked(message)
				answer = stopped
			}
			c.reply(id, answer, nil)
			idle, h.idle = h.idle, nil
		default:
			h.takeLocked(message)
			c.reply(id, legionacp.SteeringResult{Outcome: legionacp.OutcomeInjected}, nil)
		}
	case acp.AgentMethodSessionPrompt:
		if c.copy != "" {
			h.questionLocked(c, id, params)
			return
		}
		message, known := h.message(c, method, id, params)
		switch {
		case known:
		case h.turn != "":
			c.reply(id, nil, acp.NewRequestError(-32600, "busy", map[string]string{"reason": "session_busy", "turn": h.turn}))
		case h.held[message]:
			c.reply(id, nil, acp.NewInvalidRequest(map[string]string{"reason": legionacp.ReasonStopped}))
		default:
			c.prompts[message] = id
			h.beginLocked(message)
			h.takeLocked(message)
		}
	default:
		h.t.Errorf("the program sent %s", method)
	}
}

func (h *hub) questionLocked(c *hubClient, id, params json.RawMessage) {
	var asked struct {
		SessionID string             `json:"sessionId"`
		Prompt    []acp.ContentBlock `json:"prompt"`
	}
	h.read(params, &asked)
	if asked.SessionID != c.copy {
		h.t.Errorf("a question to session %q", asked.SessionID)
	}
	h.questions = append(h.questions, asked.Prompt[0].Text.Text)
	say := func(session string, update map[string]any) {
		c.write(map[string]any{"jsonrpc": "2.0", "method": acp.ClientMethodSessionUpdate, "params": map[string]any{"sessionId": session, "update": update}})
	}
	words := func(text string) map[string]any {
		return map[string]any{"sessionUpdate": updateMessageChunk, "content": acp.TextBlock(text)}
	}
	say(h.session, words("The main conversation goes on."))
	say("a-subagent", words("The subagent works on."))
	say(c.copy, words("On branch "))
	say(c.copy, words("main."))
	say(c.copy, map[string]any{"sessionUpdate": updateToolCall, "toolCallId": "t1", "title": "look"})
	say(c.copy, words("It is clean."))
	c.reply(id, acp.PromptResponse{StopReason: acp.StopReasonEndTurn}, nil)
}

func (h *hub) commandLocked(c *hubClient, id, params json.RawMessage) {
	var asked struct {
		Command string            `json:"command"`
		Meta    map[string]string `json:"_meta"`
	}
	h.read(params, &asked)
	message := asked.Meta[legionacp.KeyDeliveryID]
	if answer, known := h.ran[message]; known {
		c.reply(id, answer, nil)
		return
	}
	answer, refusal := h.shell()
	if refusal != nil {
		c.reply(id, nil, refusal)
		return
	}
	h.runs, h.ran[message] = append(h.runs, message+" "+asked.Meta[legionacp.KeyActingFor]+" "+asked.Command), answer
	if answer != nil {
		c.reply(id, answer, nil)
	}
}

func (h *hub) shutLocked(c *hubClient, id json.RawMessage) bool {
	if h.closed {
		h.turnedAway++
		c.reply(id, nil, acp.NewRequestError(legionacp.CodeAdmissionClosed, "Admission closed", map[string]string{"reason": legionacp.ReasonAdmissionClosed}))
	}
	return h.closed
}

func (h *hub) message(c *hubClient, method string, id, params json.RawMessage) (string, bool) {
	var asked struct {
		SessionID string             `json:"sessionId"`
		Prompt    []acp.ContentBlock `json:"prompt"`
		Meta      acp.Meta           `json:"_meta"`
	}
	h.read(params, &asked)
	h.asked++
	var message, writer string
	h.read(asked.Meta[legionacp.KeyDeliveryID], &message)
	if raw, ok := asked.Meta[legionacp.KeyActingFor]; ok {
		h.read(raw, &writer)
	}
	if raw, ok := asked.Meta[legionacp.KeyMessageKey]; ok {
		var key string
		h.read(raw, &key)
		h.keys[message] = append(h.keys[message], method+" "+key)
	}
	if asked.SessionID != h.session || message == "" {
		h.t.Errorf("a message for session %q with the ID %q", asked.SessionID, message)
	}
	h.calls[message] = append(h.calls[message], method)
	if c.took[message] {
		h.t.Errorf("the program sent %s again, and the launcher has it: %v", message, h.calls[message])
	}
	h.texts[message], h.blocks[message], h.writers[message] = asked.Prompt[0].Text.Text, asked.Prompt, writer
	if fate := h.fates[message]; fate != "" {
		delete(h.fates, message)
		if fate == "taken" || fate == "slow" {
			h.takeLocked(message)
		}
		if fate == "silent" || fate == "slow" {
			h.late = func(answer legionacp.SteeringResult) { c.reply(id, answer, nil) }
			return message, true
		}
		delete(h.clients, c)
		_ = c.conn.Close()
		return message, true
	}
	if h.closed {
		c.reply(id, nil, acp.NewRequestError(legionacp.CodeAdmissionClosed, "Admission closed", map[string]string{"reason": legionacp.ReasonAdmissionClosed}))
		return message, true
	}
	if reason := h.never[message]; reason != "" {
		if reason != "taken_back" {
			h.sayRefusedLocked(message)
		}
		c.reply(id, nil, acp.NewRequestError(-32600, "never taken", map[string]string{"reason": reason}))
		return message, true
	}
	if h.refuses[message] {
		c.reply(id, nil, acp.NewInternalError(map[string]string{"error": "the model takes no such picture"}))
		return message, true
	}
	if slices.Contains(h.conversation, message) || slices.Contains(h.waiting, message) {
		c.took[message] = slices.Contains(h.waiting, message)
		c.reply(id, legionacp.SteeringResult{Outcome: legionacp.OutcomeInjected}, nil)
		if state := h.states[message]; state != "" {
			h.sayLocked(map[string]any{"sessionUpdate": updateMessageState, "messageId": message, "state": state})
		}
		return message, true
	}
	return message, false
}

func (h *hub) read(raw json.RawMessage, into any) {
	if err := json.Unmarshal(raw, into); err != nil {
		h.t.Errorf("the program sent %s: %v", raw, err)
	}
}

func (c *hubClient) reply(id json.RawMessage, result any, refusal *acp.RequestError) {
	answer := map[string]any{"jsonrpc": "2.0", "id": id}
	if refusal != nil {
		answer["error"] = refusal
	} else {
		answer["result"] = result
	}
	c.write(answer)
}

func (c *hubClient) write(value any) {
	line, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	_, _ = c.conn.Write(append(line, '\n'))
}

func (h *hub) sayLocked(update map[string]any) { h.sayOfLocked(h.session, update) }

func (h *hub) sayOfLocked(session string, update map[string]any) {
	for c := range h.clients {
		if c.joined {
			c.write(map[string]any{"jsonrpc": "2.0", "method": acp.ClientMethodSessionUpdate, "params": map[string]any{"sessionId": session, "update": update}})
		}
	}
}

func (h *hub) takeLocked(message string) {
	delete(h.held, message)
	h.waiting = append(h.waiting, message)
	for c := range h.clients {
		c.took[message] = true
	}
	h.tellLocked(message)
}

func (h *hub) tellLocked(message string) {
	if h.told[message] {
		return
	}
	h.told[message] = true
	h.sayLocked(map[string]any{"sessionUpdate": updateUserMessage, "messageId": message, "content": acp.TextBlock(h.texts[message])})
}

func (h *hub) refuse(message, reason string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.never[message] = reason
	h.waiting = slices.DeleteFunc(h.waiting, func(waits string) bool { return waits == message })
	h.sayRefusedLocked(message)
}

func (h *hub) sayRefusedLocked(message string) {
	h.sayLocked(map[string]any{"sessionUpdate": updateMessageState, "messageId": message, "state": legionacp.MessageRefused, "reason": h.never[message]})
}

func (h *hub) dropLocked(message string) {
	delete(h.told, message)
	h.mayComeLocked(message)
	h.sayLocked(map[string]any{"sessionUpdate": updateMessageState, "messageId": message, "state": "dropped"})
}

func (h *hub) mayComeLocked(message string) {
	for c := range h.clients {
		delete(c.took, message)
	}
}

func (h *hub) beginLocked(message string) {
	h.turns++
	h.turn = fmt.Sprint("turn-", h.turns)
	started := map[string]any{"sessionUpdate": legionacp.UpdateTurnStarted, "turn": h.turn}
	if message != "" {
		started["messageId"] = message
	}
	h.sayLocked(started)
}

func (h *hub) begin() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.beginLocked("")
}

func (h *hub) save() { h.saveThose(func(string) bool { return true }) }

func (h *hub) saveThose(which func(message string) bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	var wait []string
	for _, message := range h.waiting {
		if !which(message) {
			wait = append(wait, message)
			continue
		}
		h.conversation = append(h.conversation, message)
		h.states[message] = "saved"
		h.mayComeLocked(message)
		h.sayLocked(map[string]any{"sessionUpdate": updateMessageState, "messageId": message, "state": "saved"})
	}
	h.waiting = wait
}

func (h *hub) saveUnseen() {
	h.mu.Lock()
	h.conversation = append(h.conversation, h.waiting...)
	for _, message := range h.waiting {
		h.states[message] = "saved"
	}
	h.waiting = nil
	h.mu.Unlock()
	h.stop()
}

func (h *hub) end(reason acp.StopReason) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.endLocked(reason)
}

func (h *hub) shortTurn() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.beginLocked("")
	h.endLocked(acp.StopReasonEndTurn)
}

func (h *hub) endKept(first bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	say := func() {
		for _, message := range h.waiting {
			h.sayLocked(map[string]any{"sessionUpdate": updateMessageState, "messageId": message, "state": "waiting"})
		}
	}
	if first {
		say()
	}
	h.completeLocked(acp.StopReasonCancelled)
	if !first {
		say()
	}
}

func (h *hub) fail() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.completeLocked(legionacp.StopReasonFailed)
}

func (h *hub) retry(message string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.beginLocked(message)
}

func (h *hub) endLocked(reason acp.StopReason) {
	var nowhere []string
	switch reason {
	case acp.StopReasonCancelled, acp.StopReasonRefusal, legionacp.StopReasonFailed, legionacp.StopReasonInterrupted:
		nowhere, h.waiting = h.waiting, nil
	default:
		clear(h.held)
	}
	h.completeLocked(reason)
	for _, message := range nowhere {
		h.held[message] = true
		h.mayComeLocked(message)
		if !h.unsure {
			h.dropLocked(message)
		}
	}
}

func (h *hub) completeLocked(reason acp.StopReason) {
	h.turn = ""
	h.sayLocked(map[string]any{"sessionUpdate": legionacp.UpdateTurnComplete, "stopReason": reason})
	for c := range h.clients {
		for message, id := range c.prompts {
			c.reply(id, acp.PromptResponse{StopReason: reason}, nil)
			delete(c.prompts, message)
		}
	}
}

func (h *hub) unseen(happens func()) {
	h.mu.Lock()
	h.away = true
	for c := range h.clients {
		_ = c.conn.Close()
		delete(h.clients, c)
	}
	h.mu.Unlock()
	happens()
	h.mu.Lock()
	h.away = false
	h.mu.Unlock()
}

func (h *hub) endUnseen() { h.unseen(func() { h.end(acp.StopReasonCancelled) }) }

func (h *hub) breakOff(message, fate string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.fates[message] = fate
	for c := range h.clients {
		_ = c.conn.Close()
		delete(h.clients, c)
	}
}

func (h *hub) stop() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.away, h.turn, h.waiting = true, "", nil
	clear(h.told)
	for c := range h.clients {
		_ = c.conn.Close()
		delete(h.clients, c)
	}
}

func (h *hub) start() { h.startAs(hubSession) }

func (h *hub) startAs(session string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.session = session
	h.away = false
	h.starts++
}

func (h *hub) sayEnded() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.sayLocked(map[string]any{"sessionUpdate": legionacp.UpdateSessionEnded, "reason": legionacp.EndedStopped})
}

func (h *hub) awaitAsked(n int) {
	h.t.Helper()
	testwait.Eventually(h.t, fmt.Sprintf("the program to send %d messages", n), func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.asked == n
	})
}

func (h *hub) waitFor(messages ...string) {
	h.t.Helper()
	var held []string
	testwait.Eventually(h.t, fmt.Sprintf("the launcher to hold %v", messages), func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		held = slices.Concat(h.conversation, h.waiting)
		return slices.Equal(held, messages)
	})
}

func (h *hub) said() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.conversation)
}

func meta(t testing.TB, key string, value any) acp.Meta {
	t.Helper()
	made, err := acp.NewMeta(map[string]any{key: value})
	if err != nil {
		t.Fatal(err)
	}
	return made
}
