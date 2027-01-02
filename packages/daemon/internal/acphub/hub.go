// Package acphub lets more ACP clients join the agent program that Legion runs. ACP is the protocol
// between a client and an agent program, and the program itself talks to one client only: the runner
// in package agentrun. The hub gives what the program sends to every client that joined on a local
// socket, and gives what a client asks for to the runner. The names of the connection are in package
// legionacp.
//
// Each update has a number, the same for every client. A client that joins learns the last number and
// gets each later line. It asks for the earlier ones by number, so the change from the old lines to
// the new ones has no gap and no repeat.
//
// The lines are in files that have no name, and in memory the hub keeps only where each line ends. A
// client is a place in them. So a slow client holds up nobody and costs no memory, and the lines go
// when the process ends. The hub keeps the newest 128 MiB and drops the oldest quarter of that when it
// needs room. A client that was so slow that its next line is gone loses its connection. When the disk
// is full, the hub drops all but the newest quarter. A line that still finds no room is lost, and its
// number stays free, so a client sees that it misses one. The agent does not wait for it.
//
// Answers wait in memory for a client that does not take them. When 64 of them wait, or one to a large
// request, the hub reads no further from that client.
//
// One connection is one client. What it says of the person behind it, and of the right to write, is
// believed, so only programs that may say this can reach the socket.
package acphub

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"net"
	"slices"
	"sync"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/backoff"
)

const (
	acceptAgain       = time.Second
	updateUserMessage = "user_message_chunk"
	updateCompaction  = "compaction_update"
)

// Agent is the agent as the clients can change it. A call comes from a client that may write.
//
// Stop stops the turn, and no other. It returns at once.
//
// Steer puts a message into the turn that runs.
// Prompt starts a turn for a message, and returns when that turn ends. A message whose ID went in
// before does not go in again. Shell runs a command, and returns when it has ended. A command whose ID
// ran before does not run again. SetOption and SetMode change a setting, and SetOption returns all the
// settings after it.
//
// Rewind takes a message and all that came after it out of the conversation again. It stops the turn that
// runs, but not when it returns legionacp.ReasonNewerMessage. It calls Before, and Rewound when the
// message is out.
//
// Fork makes a copy of the conversation that can only read, for a side question. PromptCopy asks it
// something, and StopCopy stops that. EndCopy deletes the copy. What the copy says goes to the client
// that asked for it, and to nobody else.
//
// A line that Hub got before one of them returns reaches the client before the answer. While turn admission
// is closed, Steer, Prompt, Shell and Fork refuse each new request with AdmissionClosed; a message or a command
// that went in before gets the answer it would get while admission is open, and a stop still works.
type Agent interface {
	Stop(turn string)
	Steer(ctx context.Context, message Message) (legionacp.SteeringResult, *acp.RequestError)
	Prompt(ctx context.Context, message Message) (acp.StopReason, *acp.RequestError)
	Shell(ctx context.Context, command Command) (legionacp.ShellResult, *acp.RequestError)
	SetOption(ctx context.Context, option acp.SetSessionConfigOptionRequest) ([]acp.SessionConfigOption, *acp.RequestError)
	SetMode(ctx context.Context, mode acp.SessionModeId) *acp.RequestError
	Rewind(ctx context.Context, back Rewind) (legionacp.RewindResult, *acp.RequestError)
	Fork(ctx context.Context) (acp.UnstableForkSessionResponse, *acp.RequestError)
	PromptCopy(ctx context.Context, copied string, prompt []acp.ContentBlock) (acp.PromptResponse, *acp.RequestError)
	StopCopy(copied string)
	EndCopy(copied string)
}

// Message is a message of a client. Actor is who wrote it, and is empty when the client does not say. Key is the
// dedupe_key of the envelope that brought it, and is empty when it has none. Role is the role that the message went
// to, and Epoch the holder epoch of the claim under which the client's session held it (legionacp.KeyRole and
// legionacp.KeyHolderEpoch): the message goes in only while HoldsRole says so. Role is empty for a message of no role.
type Message struct {
	ID     string
	Actor  string
	Key    string
	Role   string
	Epoch  uint64
	Blocks []acp.ContentBlock
}

// Command is a shell command of a client. Actor is the person who gave it, and is never empty.
type Command struct {
	ID    string
	Actor string
	Line  string
}

// Hub is the hub of one run of an agent program.
type Hub struct {
	agent Agent
	log   *slog.Logger
	name  string
	began time.Time

	mu      sync.Mutex
	lines   *lines
	changed chan struct{}
	session string
	program acp.InitializeResponse
	sources legionacp.Sources
	turn    string
	state   map[topic]standing
	losing  bool
	closed  bool

	compaction string

	messages []spoken
	asking   asking
	cursors  map[string]spoken

	public  map[string]bool
	private map[string]*client
	unknown []waiting
	waits   int
	dropped bool
	roles   *client
}

// New gives a hub that keeps its lines in files in dir.
func New(dir string, agent Agent, log *slog.Logger) *Hub {
	return &Hub{
		agent: agent, log: log, name: uuid.NewString(), began: time.Now(),
		lines: newLines(dir), changed: make(chan struct{}), state: make(map[topic]standing),
		cursors: make(map[string]spoken),
		public:  make(map[string]bool), private: make(map[string]*client),
	}
}

// Serve serves the clients that connect, until ctx or listener ends, and returns when none is left. The
// lines are gone then. It is called once.
func (h *Hub) Serve(ctx context.Context, listener net.Listener) {
	var clients sync.WaitGroup
	defer h.forget()
	defer clients.Wait()
	for {
		conn, err := listener.Accept()
		if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
			return
		}
		if err != nil {
			h.log.Error("the socket for the agent's clients did not take a connection", "error", err)
			_ = backoff.Sleep(ctx, acceptAgain)
			continue
		}
		clients.Go(func() { (&client{hub: h, conn: conn}).serve(ctx) })
	}
}

// Open says that the session is open in the program, whose answer to initialize is program. A client
// gets no answer before. options are the settings in the program's answer to the request that opened the
// session: a program sends them as an update only after a change, so Open adds that update, unless the
// program has sent one. sources is how the conversation began.
func (h *Hub) Open(session string, program acp.InitializeResponse, options []acp.SessionConfigOption, sources legionacp.Sources) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.session, h.program, h.sources = session, program, sources
	h.public[session] = true
	maps.DeleteFunc(h.state, func(name topic, _ standing) bool { return name.session != session })
	if _, sent := h.state[topic{session: session, kind: optionsUpdate}]; !sent && len(options) > 0 {
		h.say(acp.SessionConfigOptionUpdate{SessionUpdate: optionsUpdate, ConfigOptions: options})
	}
	h.notify()
}

// Update adds the params of a session/update of the program, also from before Open, and says whether all
// clients get it. It adds no line for one that changes nothing of what a join says still holds.
//
// One of a copy goes to the copy's client without a number. One of a session that the hub does not know
// waits until the hub knows whose it is: a copy can speak before the program has answered with its ID.
func (h *Hub) Update(params json.RawMessage) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.sort(params)
}

// Again adds the params of a message that the program sends again from its saved conversation, with what
// is still known of it: its writer, its ID, and when it went in.
func (h *Hub) Again(params json.RawMessage, message Message, at time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	sent := about(params)
	h.spoke(spoken{line: h.lines.last() + 1, session: sent.Session, id: sent.Update.Message, delivery: message.ID, actor: message.Actor})
	meta := metaOf(legionacp.KeyDeliveryID, message.ID)
	maps.Copy(meta, writtenBy(message.Actor))
	known, err := inUpdate(params, meta)
	if err != nil {
		h.log.Error("the agent's clients do not see who wrote a message", "message", message.ID, "error", err)
		known = params
	}
	h.addAt(known, at)
}

// TurnStarted adds the start of a turn. message is the ID of the message that the turn is for, and is
// empty when the program started the turn itself.
func (h *Hub) TurnStarted(turn, message string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.turn, h.asking = turn, asking{message: message}
	h.say(legionacp.TurnStarted{SessionUpdate: legionacp.UpdateTurnStarted, Turn: turn, Message: message})
}

// Message adds a message that went into the conversation. The program does not send it itself before the
// next start. A message that goes in again, for a new try, is added once.
func (h *Hub) Message(message Message) {
	h.mu.Lock()
	defer h.mu.Unlock()
	first := h.lines.last() + 1
	if i := slices.IndexFunc(h.messages, func(m spoken) bool { return m.delivery == message.ID }); i >= 0 {
		h.messages[i].line = first - 1
		return
	}
	h.spoke(spoken{line: first, session: h.session, id: message.ID, delivery: message.ID, actor: message.Actor})
	h.asking.from = cmp.Or(h.asking.from, first)
	for _, block := range message.Blocks {
		h.say(acp.SessionUpdateUserMessageChunk{
			SessionUpdate: updateUserMessage, MessageId: new(acp.MessageId(message.ID)), Content: block, Meta: writtenBy(message.Actor),
		})
	}
}

func writtenBy(actor string) acp.Meta {
	if actor == "" {
		return nil
	}
	return metaOf(legionacp.KeyActingFor, actor)
}

// Refused adds that the message never goes in, and why.
func (h *Hub) Refused(message Message, reason string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.say(legionacp.MessageState{
		SessionUpdate: legionacp.UpdateMessageState, Message: message.ID, State: legionacp.MessageRefused,
		Reason: reason, Prompt: message.Blocks, Meta: writtenBy(message.Actor),
	})
}

// MessageState adds a state of a message, such as legionacp.MessageSaved.
func (h *Hub) MessageState(message, state string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if state == legionacp.MessageDropped {
		h.messages = slices.DeleteFunc(h.messages, func(m spoken) bool { return m.delivery == message })
		maps.DeleteFunc(h.cursors, func(_ string, place spoken) bool { return place.delivery == message })
	}
	h.say(legionacp.MessageState{SessionUpdate: legionacp.UpdateMessageState, Message: message, State: state})
}

// ShellStarted adds the start of a command.
func (h *Hub) ShellStarted(command Command) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.say(legionacp.ShellStarted{
		SessionUpdate: legionacp.UpdateShellStarted, Message: command.ID, Command: command.Line, Meta: writtenBy(command.Actor),
	})
}

// ShellEnded adds the end of a command.
func (h *Hub) ShellEnded(command Command, result legionacp.ShellResult) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.say(legionacp.ShellEnded{
		SessionUpdate: legionacp.UpdateShellEnded, Message: command.ID, Command: command.Line, ShellResult: result, Meta: writtenBy(command.Actor),
	})
}

// TurnEnded adds the end of the turn that runs. When the program is gone, a compaction whose end it did
// not send ends as failed.
func (h *Hub) TurnEnded(turn, message string, reason acp.StopReason) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.turn = ""
	if reason == legionacp.StopReasonInterrupted {
		h.endCompaction()
	}
	h.say(legionacp.TurnComplete{
		SessionUpdate: legionacp.UpdateTurnComplete, StopReason: reason, Message: message, Meta: metaOf(legionacp.KeyTurn, turn),
	})
}

// ProgramState adds that the program does not answer, or answers again, since that time.
func (h *Hub) ProgramState(state string, since time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.say(legionacp.ProgramState{SessionUpdate: legionacp.UpdateProgramState, State: state, Since: since.UTC()})
}

// Close adds the end of the session as the last line. Each connection closes when its client has it.
func (h *Hub) Close(reason string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return
	}
	h.endCompaction()
	h.say(legionacp.SessionEnded{SessionUpdate: legionacp.UpdateSessionEnded, Reason: reason})
	h.closed = true
	h.notify()
}

func (h *Hub) endCompaction() {
	if h.compaction == "" {
		return
	}
	h.say(compactionUpdate{Kind: updateCompaction, ID: h.compaction, Status: "failed", Error: "the program ended before the compaction did"})
}

func (h *Hub) forget() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closed = true
	for _, p := range h.lines.parts {
		p.close()
	}
}

type notification struct {
	Session string `json:"sessionId"`
	Update  any    `json:"update"`
}

func (h *Hub) say(update any) {
	params, err := encode(notification{h.session, update})
	if err != nil {
		h.log.Error("an update of the launcher does not encode", "error", err)
		return
	}
	h.add(params)
}

func (h *Hub) add(params json.RawMessage) {
	var at time.Time
	if h.session != "" {
		at = time.Now()
	}
	h.addAt(params, at)
}

func (h *Hub) addAt(params json.RawMessage, at time.Time) {
	line := about(params)
	name, now, changes := h.change(line, params)
	if h.closed || !changes {
		return
	}
	numbered, err := number(params, h.lines.last()+1, at)
	if err != nil {
		h.log.Error("the agent's clients do not get an update", "error", err)
		return
	}
	err = h.lines.add(numbered)
	if err != nil && !h.losing {
		h.log.Error("a line for the agent's clients is lost, and more until one can be written", "line", h.lines.last(), "error", err)
	}
	h.losing = err != nil
	h.compacts(line)
	now.line, now.at = h.lines.last(), at
	h.keep(name, now)
	h.notify()
	if name.kind == optionsUpdate && h.session != "" {
		h.followMode(now.update)
	}
}

func (h *Hub) notify() {
	close(h.changed)
	h.changed = make(chan struct{})
}

func (h *Hub) opened(ctx context.Context) bool {
	for {
		h.mu.Lock()
		session, closed, changed := h.session, h.closed, h.changed
		h.mu.Unlock()
		if session != "" || closed {
			return session != ""
		}
		select {
		case <-ctx.Done():
			return false
		case <-changed:
		}
	}
}

func metaOf(pairs ...any) acp.Meta {
	meta := make(acp.Meta, len(pairs)/2)
	for i := 0; i < len(pairs); i += 2 {
		if err := meta.Set(pairs[i].(string), pairs[i+1]); err != nil {
			panic(err)
		}
	}
	return meta
}
