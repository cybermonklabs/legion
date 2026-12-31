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

// hub stands in for the launcher: it keeps one conversation and answers its clients by the rules of
// the launcher's contract. A test decides when a turn begins and ends and when a message is saved.
type hub struct {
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
	waiting      []string
	states       map[string]string
	held         map[string]bool // what a stop or a failed turn holds back, until a turn ends well
	told         map[string]bool // the messages of which clients have the line, until one is dropped
	never        map[string]string
	sources      string
	refuses      map[string]bool
	closed       bool // Legion's daemon closed turn admission
	turnedAway   int
	fates        map[string]string
	late         func(legionacp.SteeringResult)
	clients      map[*hubClient]bool
	joins        []legionacp.AttachParams
	asked        int
	calls        map[string][]string // the methods with which each message came, also a repeat
	idle         func()
	noForks      bool
	questions    []string // what the copies of the conversation were asked, each after its writer
	shell        func(run int) (any, *acp.RequestError)
	runs         []string // the commands that ran, each after its ID and its writer
	ran          map[string]any
}

type hubClient struct {
	conn    net.Conn
	joined  bool
	copy    string
	took    map[string]bool // what the launcher has from this connection and has not saved: it must not come again
	prompts map[string]json.RawMessage
}

func startHub(t testing.TB) *hub {
	h := &hub{
		t: t, session: hubSession, starts: 1, texts: map[string]string{}, blocks: map[string][]acp.ContentBlock{}, writers: map[string]string{},
		states: map[string]string{}, held: map[string]bool{}, told: map[string]bool{}, never: map[string]string{}, refuses: map[string]bool{}, fates: map[string]string{}, clients: map[*hubClient]bool{}, ran: map[string]any{}, calls: map[string][]string{},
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

// listen serves the hub on a Unix socket, for a program in a process of its own.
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

// What the launcher answers to a message that comes for the running turn.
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
		answer := acp.InitializeResponse{ProtocolVersion: acp.ProtocolVersionNumber}
		answer.AgentCapabilities.PromptCapabilities.Image = !h.noPictures
		if !h.noForks {
			answer.AgentCapabilities.SessionCapabilities.Fork = &acp.SessionForkCapabilities{}
		}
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
	case acp.AgentMethodSessionFork:
		if h.shut(c, id) {
			return
		}
		c.copy = "copy-of-" + h.session
		c.reply(id, acp.UnstableForkSessionResponse{SessionId: acp.SessionId(c.copy)}, nil)
	case methodShell:
		if !h.shut(c, id) {
			h.command(c, id, params)
		}
	case acp.AgentMethodSessionPrompt:
		if c.copy != "" {
			h.question(c, id, params)
			return
		}
		message, known := h.message(c, method, id, params)
		switch {
		case known:
		case h.turn != "":
			c.reply(id, nil, acp.NewRequestError(-32600, "busy", map[string]string{"reason": "session_busy", "turn": h.turn}))
		default:
			c.prompts[message] = id
			h.beginLocked(message)
			h.takeLocked(message)
		}
	default:
		h.t.Errorf("the program sent %s", method)
	}
}

// question answers what the copy of the conversation on this connection is asked.
func (h *hub) question(c *hubClient, id, params json.RawMessage) {
	var asked struct {
		SessionID string             `json:"sessionId"`
		Prompt    []acp.ContentBlock `json:"prompt"`
		Meta      map[string]string  `json:"_meta"`
	}
	h.read(params, &asked)
	if asked.SessionID != c.copy {
		h.t.Errorf("a question to session %q", asked.SessionID)
	}
	h.questions = append(h.questions, asked.Meta[legionacp.KeyActingFor]+": "+asked.Prompt[0].Text.Text)
	say := func(session string, update map[string]any) {
		c.write(map[string]any{"jsonrpc": "2.0", "method": acp.ClientMethodSessionUpdate, "params": map[string]any{"sessionId": session, "update": update}})
	}
	words := func(text string) map[string]any {
		return map[string]any{"sessionUpdate": updateMessageChunk, "content": map[string]any{"type": "text", "text": text}}
	}
	say(h.session, words("The main conversation goes on."))
	say("a-subagent", words("The subagent works on."))
	say(c.copy, words("On branch "))
	say(c.copy, words("main."))
	say(c.copy, map[string]any{"sessionUpdate": updateToolCall, "toolCallId": "t1", "title": "look"})
	say(c.copy, words("It is clean."))
	c.reply(id, acp.PromptResponse{StopReason: acp.StopReasonEndTurn}, nil)
}

// command runs each ID once, and answers a repeat with the first answer.
func (h *hub) command(c *hubClient, id, params json.RawMessage) {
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
	answer, refusal := h.shell(len(h.runs))
	if refusal != nil {
		c.reply(id, nil, refusal)
		return
	}
	h.runs, h.ran[message] = append(h.runs, message+" "+asked.Meta[legionacp.KeyActingFor]+" "+asked.Command), answer
	h.sayLocked(map[string]any{"sessionUpdate": updateShellStarted, "messageId": message, "command": asked.Command})
	if answer != nil {
		c.reply(id, answer, nil)
	}
}

func (h *hub) shut(c *hubClient, id json.RawMessage) bool {
	if h.closed {
		h.turnedAway++
		c.reply(id, nil, acp.NewRequestError(legionacp.CodeAdmissionClosed, "Admission closed", map[string]string{"reason": legionacp.ReasonAdmissionClosed}))
	}
	return h.closed
}

// message reads the message of a request, and answers the request itself where the hub knows the ID.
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
	if asked.SessionID != h.session || message == "" {
		h.t.Errorf("a message for session %q with the ID %q", asked.SessionID, message)
	}
	h.calls[message] = append(h.calls[message], method)
	if c.took[message] {
		h.t.Errorf("the program sent %s again, and the launcher has it: %v", message, h.calls[message])
	}
	h.texts[message], h.blocks[message], h.writers[message] = asked.Prompt[0].Text.Text, asked.Prompt, writer
	// The first time only: the connection ends before the launcher has the message ("lost") or before it
	// answers ("taken"), or its answer comes only when the test calls late ("silent", or "slow" where it
	// took the message).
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
	if h.shut(c, id) {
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

// sayOfLocked says a line of the agent's session, or of a subagent's, which comes the same way.
func (h *hub) sayOfLocked(session string, update map[string]any) {
	for c := range h.clients {
		if c.joined {
			c.write(map[string]any{"jsonrpc": "2.0", "method": acp.ClientMethodSessionUpdate, "params": map[string]any{"sessionId": session, "update": update}})
		}
	}
}

// takeLocked puts a message into the running turn. The launcher says so with the message itself, before it
// answers.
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

// refuse gives a message up, as the launcher does after three turns of it in which the program died.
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

// mayComeLocked lets the message come again.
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

// begin starts a turn of the program itself.
func (h *hub) begin() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.beginLocked("")
}

// save puts what waits into the conversation, as a program does when it saves it.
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
		h.mayComeLocked(message) // The listener can hand over again what it did not hear was saved.
		h.sayLocked(map[string]any{"sessionUpdate": updateMessageState, "messageId": message, "state": "saved"})
	}
	h.waiting = wait
}

// saveUnseen saves what waits, and the launcher is gone before it says so.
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

// end ends the turn. When a person stopped it, the stop holds back what waits.
func (h *hub) end(reason acp.StopReason) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.endLocked(reason)
}

// shortTurn is a turn that is over before any message can go into it.
func (h *hub) shortTurn() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.beginLocked("")
	h.endLocked(acp.StopReasonEndTurn)
}

// endKept is a stop after which the program keeps what waits for its next turn. The launcher says so before
// the turn ends, or after it.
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

// fail ends the turn with an error of the model. The launcher still has new tries: what waits goes in
// again with retry.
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

// endLocked ends the turn. After a stop, or an error of the model without a new try, what waits is nowhere.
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

// endUnseen is a person's stop while no client is connected.
func (h *hub) endUnseen() {
	h.mu.Lock()
	h.away = true
	for c := range h.clients {
		_ = c.conn.Close()
		delete(h.clients, c)
	}
	h.mu.Unlock()
	h.end(acp.StopReasonCancelled)
	h.mu.Lock()
	h.away = false
	h.mu.Unlock()
}

// breakOff ends every connection. The message has this fate when it comes over the next one.
func (h *hub) breakOff(message, fate string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.fates[message] = fate
	for c := range h.clients {
		_ = c.conn.Close()
		delete(h.clients, c)
	}
}

// hangUp closes each connection. The launcher stays.
func (h *hub) hangUp() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for c := range h.clients {
		_ = c.conn.Close()
		delete(h.clients, c)
	}
}

// stop ends the launcher: its connections break, and what waits is lost.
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

// startAs starts the launcher with another conversation.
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

// waitFor returns once the hub holds the messages in the order given, in the conversation and then
// not yet saved.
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
