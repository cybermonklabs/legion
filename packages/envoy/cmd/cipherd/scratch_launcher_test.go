package main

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

const launcherSession = "conversation-1"

const (
	updateMessageState = "_message_state"
	updateUserMessage  = "user_message_chunk"
	keySources         = legionacp.Namespace + "/sources"
)

type fakeLauncher struct {
	t testing.TB

	mu           sync.Mutex
	session      string
	away         bool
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
	clients      map[*launcherClient]bool
	joins        []legionacp.AttachParams
	asked        int
	calls        map[string][]string
	idle         func()
}

type launcherClient struct {
	conn    net.Conn
	joined  bool
	took    map[string]bool
	prompts map[string]json.RawMessage
}

func startFakeLauncher(t testing.TB) *fakeLauncher {
	h := &fakeLauncher{
		t: t, session: launcherSession, starts: 1, texts: map[string]string{}, blocks: map[string][]acp.ContentBlock{}, writers: map[string]string{}, keys: map[string][]string{},
		states: map[string]string{}, held: map[string]bool{}, told: map[string]bool{}, never: map[string]string{}, refuses: map[string]bool{}, fates: map[string]string{}, clients: map[*launcherClient]bool{}, calls: map[string][]string{},
	}
	t.Cleanup(h.stop)
	return h
}

func (h *fakeLauncher) dial(context.Context) (io.ReadWriteCloser, error) {
	ours, theirs := net.Pipe()
	if !h.admit(theirs) {
		return nil, fmt.Errorf("the launcher is away")
	}
	return ours, nil
}

func (h *fakeLauncher) listen() string {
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

func (h *fakeLauncher) admit(conn net.Conn) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.away {
		return false
	}
	c := &launcherClient{conn: conn, prompts: map[string]json.RawMessage{}, took: map[string]bool{}}
	h.clients[c] = true
	go h.serve(c)
	return true
}

func (h *fakeLauncher) serve(c *launcherClient) {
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

func (h *fakeLauncher) answer(c *launcherClient, method string, id, params json.RawMessage) {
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
		answer := acp.InitializeResponse{ProtocolVersion: acp.ProtocolVersionNumber}
		answer.AgentCapabilities.PromptCapabilities.Image = !h.noPictures
		if !h.noSteering {
			answer.Meta = meta(h.t, legionacp.SteeringKey, legionacp.SteeringSupported{Supported: true})
		}
		c.reply(id, answer, nil)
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

func (h *fakeLauncher) message(c *launcherClient, method string, id, params json.RawMessage) (string, bool) {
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

func (h *fakeLauncher) read(raw json.RawMessage, into any) {
	if err := json.Unmarshal(raw, into); err != nil {
		h.t.Errorf("the program sent %s: %v", raw, err)
	}
}

func (c *launcherClient) reply(id json.RawMessage, result any, refusal *acp.RequestError) {
	answer := map[string]any{"jsonrpc": "2.0", "id": id}
	if refusal != nil {
		answer["error"] = refusal
	} else {
		answer["result"] = result
	}
	c.write(answer)
}

func (c *launcherClient) write(value any) {
	line, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	_, _ = c.conn.Write(append(line, '\n'))
}

func (h *fakeLauncher) sayLocked(update map[string]any) { h.sayOfLocked(h.session, update) }

func (h *fakeLauncher) sayOfLocked(session string, update map[string]any) {
	for c := range h.clients {
		if c.joined {
			c.write(map[string]any{"jsonrpc": "2.0", "method": acp.ClientMethodSessionUpdate, "params": map[string]any{"sessionId": session, "update": update}})
		}
	}
}

func (h *fakeLauncher) takeLocked(message string) {
	delete(h.held, message)
	h.waiting = append(h.waiting, message)
	for c := range h.clients {
		c.took[message] = true
	}
	h.tellLocked(message)
}

func (h *fakeLauncher) tellLocked(message string) {
	if h.told[message] {
		return
	}
	h.told[message] = true
	h.sayLocked(map[string]any{"sessionUpdate": updateUserMessage, "messageId": message, "content": acp.TextBlock(h.texts[message])})
}

func (h *fakeLauncher) refuse(message, reason string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.never[message] = reason
	h.waiting = slices.DeleteFunc(h.waiting, func(waits string) bool { return waits == message })
	h.sayRefusedLocked(message)
}

func (h *fakeLauncher) sayRefusedLocked(message string) {
	h.sayLocked(map[string]any{"sessionUpdate": updateMessageState, "messageId": message, "state": legionacp.MessageRefused, "reason": h.never[message]})
}

func (h *fakeLauncher) dropLocked(message string) {
	delete(h.told, message)
	h.mayComeLocked(message)
	h.sayLocked(map[string]any{"sessionUpdate": updateMessageState, "messageId": message, "state": "dropped"})
}

func (h *fakeLauncher) mayComeLocked(message string) {
	for c := range h.clients {
		delete(c.took, message)
	}
}

func (h *fakeLauncher) beginLocked(message string) {
	h.turns++
	h.turn = fmt.Sprint("turn-", h.turns)
	started := map[string]any{"sessionUpdate": legionacp.UpdateTurnStarted, "turn": h.turn}
	if message != "" {
		started["messageId"] = message
	}
	h.sayLocked(started)
}

func (h *fakeLauncher) begin() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.beginLocked("")
}

func (h *fakeLauncher) save() { h.saveThose(func(string) bool { return true }) }

func (h *fakeLauncher) saveThose(which func(message string) bool) {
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

func (h *fakeLauncher) saveUnseen() {
	h.mu.Lock()
	h.conversation = append(h.conversation, h.waiting...)
	for _, message := range h.waiting {
		h.states[message] = "saved"
	}
	h.waiting = nil
	h.mu.Unlock()
	h.stop()
}

func (h *fakeLauncher) end(reason acp.StopReason) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.endLocked(reason)
}

func (h *fakeLauncher) shortTurn() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.beginLocked("")
	h.endLocked(acp.StopReasonEndTurn)
}

func (h *fakeLauncher) endKept(first bool) {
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

func (h *fakeLauncher) fail() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.completeLocked(legionacp.StopReasonFailed)
}

func (h *fakeLauncher) retry(message string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.beginLocked(message)
}

func (h *fakeLauncher) endLocked(reason acp.StopReason) {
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

func (h *fakeLauncher) completeLocked(reason acp.StopReason) {
	h.turn = ""
	h.sayLocked(map[string]any{"sessionUpdate": legionacp.UpdateTurnComplete, "stopReason": reason})
	for c := range h.clients {
		for message, id := range c.prompts {
			c.reply(id, acp.PromptResponse{StopReason: reason}, nil)
			delete(c.prompts, message)
		}
	}
}

func (h *fakeLauncher) unseen(happens func()) {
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

func (h *fakeLauncher) endUnseen() { h.unseen(func() { h.end(acp.StopReasonCancelled) }) }

func (h *fakeLauncher) breakOff(message, fate string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.fates[message] = fate
	for c := range h.clients {
		_ = c.conn.Close()
		delete(h.clients, c)
	}
}

func (h *fakeLauncher) stop() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.away, h.turn, h.waiting = true, "", nil
	clear(h.told)
	for c := range h.clients {
		_ = c.conn.Close()
		delete(h.clients, c)
	}
}

func (h *fakeLauncher) start() { h.startAs(launcherSession) }

func (h *fakeLauncher) startAs(session string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.session = session
	h.away = false
	h.starts++
}

func (h *fakeLauncher) sayEnded() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.sayLocked(map[string]any{"sessionUpdate": legionacp.UpdateSessionEnded, "reason": legionacp.EndedStopped})
}

func (h *fakeLauncher) awaitAsked(n int) {
	h.t.Helper()
	testwait.Eventually(h.t, fmt.Sprintf("the program to send %d messages", n), func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.asked == n
	})
}

func (h *fakeLauncher) waitFor(messages ...string) {
	h.t.Helper()
	var held []string
	testwait.Eventually(h.t, fmt.Sprintf("the launcher to hold %v", messages), func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		held = slices.Concat(h.conversation, h.waiting)
		return slices.Equal(held, messages)
	})
}

func (h *fakeLauncher) said() []string {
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
