package claudebridge

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/programbound"
)

// InboxVariable names the inbox socket in Claude Code's environment, which its MCP servers inherit:
// packages/claude-envoy's channel server writes each Envoy delivery there instead of a channel
// notification, which Claude Code's print mode never delivers.
const InboxVariable = "LEGION_CLAUDE_INBOX"

// InboxStopVariable equals InboxVariable's value only when this bridge accepts stop and turns
// lines. An inherited value naming an older bridge's parent socket does not advertise support.
const InboxStopVariable = "LEGION_CLAUDE_INBOX_STOP"

// InboxAttemptRowsVariable equals InboxVariable's value only when this bridge reads a delivery's
// legacy UUID (InboxDelivery.LegacyUUID) and guards the message's write with it. An inherited
// value naming an older bridge's socket does not advertise the guard.
const InboxAttemptRowsVariable = "LEGION_CLAUDE_INBOX_ATTEMPT_ROWS"

// InboxReceiptsVariable equals InboxVariable's value only when this bridge answers a delivery line
// marked take_receipts (InboxDelivery.TakeReceipts) with the codes undecided, take_unrecorded and
// frame_unrecorded, and serves a receipts connection. An inherited value naming another socket
// advertises nothing.
const InboxReceiptsVariable = "LEGION_CLAUDE_INBOX_RECEIPTS"

// InboxWaitingVariable equals InboxVariable's value only when this bridge reads a waiting line: a
// client announces on a connection of its own a frame that waits in the client's own queue, one it
// hands Claude Code by another way than an inbox line (a person's slash command, a BTW, a pick) or
// one queued behind such a frame whose line it has not written yet, under the id and row ids that
// line carries. It ends the announcement by closing that connection: once the frame starts or is
// withdrawn, or, for a frame of a line, once the bridge has answered that line. The bridge reports
// such a frame held as it does a queued line (holdBehindUntaken), decides nothing of it, and leaves
// the frame's hold to its line once that comes (lineCame). A waiting line whose reason is
// undecided_input (waitingUndecided) announces a person's Send its client cannot yet tell Claude
// Code has or not, which it keeps unresolved and hands over in no way until it can: the bridge
// reports it held undecided_input at once, and ends that hold when the announcement ends. An
// inherited value naming another socket advertises nothing.
const InboxWaitingVariable = "LEGION_CLAUDE_INBOX_WAITING"

// waitingUndecided is the reason of a waiting line that announces a frame its client keeps
// undecided (InboxWaitingVariable). A waiting line with any other reason, or none, announces a
// frame that waits behind others in its client's queue.
const waitingUndecided = string(HeldUndecidedInput)

// waitStartOf is the time a line's wait_start names (InboxDelivery.WaitStart), zero where it names
// none or cannot be read.
func waitStartOf(value string) time.Time {
	at, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return time.Time{}
	}
	return at
}

// InboxDelivery is one rendered Envoy delivery written to the inbox, which becomes a user turn.
// InboxAnswer is ok once Claude Code has taken the delivery (the bridge's echoed, or the evidence
// that decides it taken); otherwise it carries the error of the step's end, the process's exit or a
// Stop's withdrawal. An error does not prove the delivery was never taken.
type InboxDelivery struct {
	ID string `json:"id"`
	// UUID joins this delivery to its native user row, including after a lost acknowledgement.
	UUID string `json:"uuid,omitempty"`
	// LegacyUUID is the native UUID a client that predates attempt rows gives the same message's
	// line. A line that carries an attempt's own UUID names it beside that UUID, and only where the
	// two differ: an exact line. The bridge writes an exact line with its UUID alone, and never
	// beside a line of LegacyUUID that the transcript records, that it wrote, or that waits to be
	// written (answeredNatively).
	LegacyUUID string `json:"legacy_uuid,omitempty"`
	Content    string `json:"content"`
	Message    string `json:"message,omitempty"` // Dispatch id of a person's message
	// PublishedAt is the time of the envelope of a person's Send's frame, in RFC 3339 and floored
	// to the second as a card's envelope writes it: the first-start rule matches the line to a
	// restored row of its words by it, as it matches a card by its envelope's time
	// (restoredWords).
	PublishedAt string `json:"published_at,omitempty"`
	// WaitStart is when the person's wait for this frame began, as its client took the frame into
	// its own queue, in RFC 3339: the bridge counts the frame's wait from it (untakenDue), since a
	// frame can wait in its client's queue before its line comes, as behind a card whose cut body
	// the client reads whole first. A line without it, or with one later than its arrival, waits
	// from its arrival.
	WaitStart string `json:"wait_start,omitempty"`
	// StoredAt is when Envoy's stream stored the frame of a line that names no Dispatch message, an
	// agent's message among them, in RFC 3339 with nanoseconds as the relay's Envoy-Stored-At header
	// carries it: the NATS server's clock, never one a sending host set. Past the bound of an
	// attempt a restart's failed read left owed, such a line goes past that attempt only where this
	// time proves it new (goesPastOwed). A line of a person's Send is judged by PublishedAt instead.
	StoredAt string `json:"stored_at,omitempty"`
	// Blocks is the delivery as Claude Code's own content blocks, which a line carries where the
	// delivery is more than its text: a person's own message and the pictures it embeds
	// (packages/claude-envoy, src/legion-inbox.ts). The bridge reads none of it — each block goes
	// to Claude Code as it came — and Content stays the delivery's text, so a line without the
	// field is the line it always was and a bridge of any age delivers the text.
	Blocks []json.RawMessage `json:"blocks,omitempty"`
	// TakeReceipts marks a line of a client that reads InboxReceiptsVariable's codes and lines; a
	// line without it keeps every answer an older client knows.
	TakeReceipts bool `json:"take_receipts,omitempty"`
	// RowSeen marks a marked person's Send whose client recorded Claude Code's own row of it while
	// no take of its line reached the client, as where the bridge that took the line ended before
	// it answered: the bridge never hands such a line to Claude Code, and answers it from its
	// journal or a read of the transcript that finds that row (answerSeen). The line carries no
	// Content, so a bridge that predates the mark refuses it as malformed rather than handing it
	// over.
	RowSeen bool `json:"row_seen,omitempty"`
	// RehandUUID marks a person's Send whose client takes the line handed over again under a row
	// id of the bridge's own: the bridge announces that row on a rehand receipts line, writes the
	// line under it once a client acknowledges it, and names it as row_uuid on the line's take.
	// Claude Code skips a line whose uuid it has read, so a delivery of such a uuid goes to it
	// again only under a row id of the bridge's own, and only once the line it read left its
	// queue unrun; until then the delivery is held undecided. An unmarked line goes again under
	// such a row with no announcement, since its client keys nothing by the line's uuid
	// (announceRehand).
	RehandUUID bool `json:"rehand_uuid,omitempty"`
	// HandoffRecord marks a person's Send its client accepted as its user's turn, with Dispatch
	// keeping its handoff record: the bridge hands the line to Claude Code only once the client
	// acknowledges the handoff line of it (receiptHandoff). A bridge that predates the mark hands
	// the line over unasked, and Dispatch then reads the attempt by its receipts alone.
	HandoffRecord bool `json:"handoff_record,omitempty"`
}

// InboxAnswer is the answer to one inbox line. RowUUID names, on a take, the row id of the bridge's
// own the line was handed over under (InboxDelivery.RehandUUID), and is left out where it was handed
// over under its own uuid. Drop names, on an answer that Claude Code did not take the line, the
// lasting drop Claude Code showed of it (droppedByHook, droppedAtPromptCheck), after which it never
// runs the line: claude-envoy posts the Send's error reply that names it where Envoy gives the
// frame up. It is left out where Claude Code showed none, and a client that predates it reads the
// answer as a plain refusal. Taken is, on a transcript_unread answer, the bridge's report of a take
// that evidence other than its row proves (takenOf); a client that predates it posts the
// cannot-tell reply.
type InboxAnswer struct {
	ID        string    `json:"id"`
	OK        bool      `json:"ok"`
	Error     string    `json:"error,omitempty"`
	Code      string    `json:"code,omitempty"`
	Outcome   string    `json:"outcome,omitempty"`
	Withdrawn *[]string `json:"withdrawn,omitempty"` // present (possibly empty) for stopped only
	RowUUID   string    `json:"row_uuid,omitempty"`
	Drop      string    `json:"drop,omitempty"`

	Taken *takenReport `json:"taken,omitempty"`
}

// inboxLine is one line a client writes to the inbox: a delivery, or by its kind a turns, stop,
// receipts or waiting line.
type inboxLine struct {
	InboxDelivery
	Kind   string   `json:"kind"`
	Turn   string   `json:"turn"`
	WaitMS *int64   `json:"wait_ms"`
	Reads  []string `json:"reads"`
	// WaitingCode is a waiting line's reason: its client's code for why the frame waits, such as
	// undecided_input (waitingUndecided).
	WaitingCode string `json:"reason"`
}

// turnState is one update a turns watch writes: whether a turn runs, and the bridge's id of it.
type turnState struct {
	ID      string `json:"id"`
	Running bool   `json:"running"`
	Turn    string `json:"turn,omitempty"`
}

const (
	// droppedByHook names a UserPromptSubmit hook's drop of the line from Claude Code's queue
	// (dropByHook) or block of it at its turn's start (dropBlockedByHook).
	droppedByHook = "hook"
	// droppedAtPromptCheck names a result that names the line with no turn and a prompt_check
	// error (dropPromptCheck).
	droppedAtPromptCheck = "prompt_check"
)

const (
	// codeLegacyUnknown answers an exact line the bridge did not write because a line of its
	// legacy UUID was written to Claude Code and neither a read of the transcript nor an echo
	// records it, or waits to be written: which attempt was written is unknown. It is no proof
	// that this line or its attempt was written. Where the transcript or an echo records the
	// legacy UUID, Claude Code took a line of the message, and the exact line is taken on that row
	// instead (takeByLegacyRow).
	codeLegacyUnknown = "legacy_unknown"
	// codeSuperseded answers a line with no legacy UUID of its own that another attempt of its
	// message came before: an exact line claimed its UUID as its legacy UUID (claimLegacy), as one
	// queued before a read of the transcript first succeeds does once that read ends, unless it is
	// refused at its bound first, which claims nothing and, where it is a person's Send, leaves the
	// line to codeTranscriptUnread, or the transcript records another attempt's row of the same
	// message (superseded). It is never written, since that attempt's line writes the message, and
	// the answer proves no write.
	codeSuperseded = "superseded"
	// codeTranscriptUnread answers a person's Send, a line that names its Dispatch message, that
	// the bridge wrote to Claude Code and whose step ended without its echo, where no read of the
	// native transcript decided it within unreadBound of that step's end, whether reads failed or
	// the read under way never ended (expireUnechoed), and each later person's Send of its UUID
	// until a read that started after that step's end succeeds: whether Claude Code wrote it is
	// unknown. It is not written again, and the answer proves no write. It also answers a person's
	// Send that waited unreadBound from its arrival for a read to load the snapshot, which the
	// bridge never wrote, and each later person's Send of its UUID or of the legacy UUID it names
	// (expireQueue): its reason says the bridge never wrote it, and the bridge never writes it
	// afterwards. It also answers a card or a person's Send whose words a row of the first-start
	// rule holds (refusedByWords), and each later line of its UUID or of its legacy UUID: whether
	// Claude Code took it cannot be told, and it is never written.
	codeTranscriptUnread = "transcript_unread"
	// codeWithdrawn answers a line a stop withdrew, with the stop's words as its error: Claude Code
	// never runs it.
	codeWithdrawn = "withdrawn"
)

// inbox is the bridge's listener: a unix socket in a directory of its own, 0700, so only this user
// reaches it, made under the system's temporary directory because a socket's path is bounded (108
// bytes on Linux) and a claim's directory under a state directory need not fit.
type inbox struct {
	dir      string
	path     string
	listener net.Listener
	wg       sync.WaitGroup
}

// inboxDirPrefix names the inbox's directory, which os.MkdirTemp makes under the process TMPDIR,
// and inboxSocketName the socket the bridge binds in it.
const (
	inboxDirPrefix  = "legion-claude-"
	inboxSocketName = "inbox.sock"
)

// InboxLongestPath is the longest path the bridge makes under the process TMPDIR, written
// relative to it: the inbox directory and the socket in it. The ten digits are os.MkdirTemp's own
// suffix at its widest, a random number below 1e10. A test that runs the bridge in-process hands
// this to testtmp.Dir as the room the TMPDIR it places needs, so that the socket's path stays
// inside the 107 bytes Linux holds.
const InboxLongestPath = inboxDirPrefix + "0123456789" + "/" + inboxSocketName

// listenInbox opens the inbox and serves it until close, handing each request to the loop; clock
// is the bridge's (Config.Clock), which the flush of what a client is owed runs on.
func listenInbox(tempDir string, events chan<- event, stop <-chan struct{}, clock Clock, logger *log.Logger) (*inbox, error) {
	dir, err := os.MkdirTemp(tempDir, inboxDirPrefix)
	if err != nil {
		return nil, fmt.Errorf("make the inbox directory: %w", err)
	}
	path := filepath.Join(dir, inboxSocketName)
	listener, err := net.Listen("unix", path)
	if err != nil {
		_ = os.RemoveAll(dir)
		return nil, fmt.Errorf("listen on the inbox: %w", err)
	}
	in := &inbox{dir: dir, path: path, listener: listener}
	in.wg.Add(1)
	go func() {
		defer in.wg.Done()
		for {
			conn, err := listener.Accept()
			if err != nil {
				if !errors.Is(err, net.ErrClosed) {
					logger.Printf("the inbox stopped accepting: %v", err)
				}
				return
			}
			in.wg.Add(1)
			go func() {
				defer in.wg.Done()
				serveInbox(conn, events, stop, clock, logger)
			}()
		}
	}()
	return in, nil
}

const (
	// inboxPending bounds the deliveries one client has sent and the bridge has not yet answered;
	// past it the inbox reads that client's next line once the oldest is answered.
	inboxPending = 64
	// inboxFlushTimeout bounds writing what a client is owed once the inbox closes: the answers
	// the loop gave before closing it, each one short line a reading client takes at once.
	inboxFlushTimeout = 100 * time.Millisecond
	malformedDelivery = "an inbox delivery is one JSON object with an id and content"
)

// A released binary keeps inboxFlushTimeout. A test running stand-ins gives the flush its deadline
// through programbound.
var inboxFlushTimeoutBound = inboxFlushTimeout

func init() {
	programbound.Register(&inboxFlushTimeoutBound)
}

// owed is one response in the order the client wrote its inbox lines. A turns watch or a receipts
// connection takes over that connection after all earlier replies, if any.
type owed struct {
	id       string
	answer   <-chan InboxAnswer
	watch    *turnWatch
	receipts *receiptsWatch
}

type turnWatch struct {
	id       string
	updates  chan string // the bridge's turn id, or "" when no turn runs
	dropped  chan struct{}
	peerGone chan struct{}
}

// respond answers d, nil once Claude Code has taken it and err otherwise; a take names the row id
// of the bridge's own d was handed over under, where it has one (delivery.row). A delivery whose
// answer was given already, which the bridge kept to write (delivery.rewrite), has no answer
// channel and is owed no other answer: nothing is sent.
func (d delivery) respond(err error) {
	if d.answer == nil {
		return
	}
	answer := InboxAnswer{ID: d.id, OK: err == nil}
	if err != nil {
		answer.Error = err.Error()
	} else {
		answer.RowUUID = d.row
	}
	d.answer <- answer
}

// respondNotTaken answers d errNotTaken, naming drop, the lasting drop Claude Code showed of its
// line, where it showed one (InboxAnswer.Drop), and where an answer is owed (respond).
func (d delivery) respondNotTaken(drop string) {
	if d.answer == nil {
		return
	}
	d.answer <- InboxAnswer{ID: d.id, Error: errNotTaken.Error(), Drop: drop}
}

// refuse answers d with a refusal that carries code, and reason as its error, where an answer is
// owed (respond).
func (d delivery) refuse(code, reason string) {
	if d.answer == nil {
		return
	}
	d.answer <- InboxAnswer{ID: d.id, Error: reason, Code: code}
}

// serveInbox reads a client's lines as they arrive and writes each response in input order.
// On shutdown the loop has already answered every request it accepted; those answers may
// flush within inboxFlushTimeout on clock even after the reader is unblocked.
func serveInbox(conn net.Conn, events chan<- event, stop <-chan struct{}, clock Clock, logger *log.Logger) {
	served, readerDone := make(chan struct{}), make(chan struct{})
	defer func() {
		close(served)
		_ = conn.Close()
		<-readerDone
	}()
	hand := func(ev event) bool {
		select {
		case events <- ev:
			return true
		case <-stop:
		case <-served:
		}
		return false
	}
	go func() {
		select {
		case <-stop:
		case <-served:
			return
		}
		_ = conn.SetReadDeadline(time.Now())
		select {
		case <-clock.After(programbound.Of(&inboxFlushTimeoutBound)):
			_ = conn.SetWriteDeadline(time.Now())
		case <-served:
		}
	}()
	pending := make(chan owed, inboxPending)
	go func() {
		defer close(readerDone)
		defer close(pending)
		reader := bufio.NewReaderSize(conn, 64<<10)
		for {
			line, err := reader.ReadBytes('\n')
			if err != nil {
				return
			}
			var d inboxLine
			answer := make(chan InboxAnswer, 1)
			var request event
			var watch *turnWatch
			var receipts *receiptsWatch
			var waiting *announcedFrame
			var refusal string
			// The kind decides what the line is, and so what it must name and how it is refused.
			switch err := json.Unmarshal(line, &d); {
			case err != nil:
				refusal = malformedDelivery
			case d.Kind == "" && d.RowSeen && (d.ID == "" || d.UUID == "" || d.Message == "" || !d.TakeReceipts):
				refusal = "an inbox line marked row_seen needs an id, a uuid, a message and take_receipts"
			case d.Kind == "" && (d.ID == "" || d.Content == "" && !d.RowSeen):
				refusal = malformedDelivery
			case d.Kind == "" && d.LegacyUUID != "" && (d.UUID == "" || d.LegacyUUID == d.UUID):
				refusal = "an inbox delivery's legacy_uuid needs a uuid of the line's own that differs from it"
			case d.Kind == "":
				derived := d.UUID == ""
				if d.UUID == "" {
					// A redelivery may change its rendered text, but keeps the same wire id.
					d.UUID = heldTag(d.ID)
				}
				// A row id of the bridge's own is announced, and its take named, only on the receipts
				// wire, which a line marked take_receipts alone reads.
				request = event{delivery: &delivery{id: d.ID, uuid: d.UUID, legacy: d.LegacyUUID, derived: derived, message: d.Message, published: d.PublishedAt, stored: d.StoredAt, content: d.Content, blocks: d.Blocks, receipts: d.TakeReceipts, rowSeen: d.RowSeen, mark: d.RehandUUID && d.TakeReceipts, handoffRecord: d.HandoffRecord && d.TakeReceipts && d.Message != "", queuedAt: waitStartOf(d.WaitStart), answer: answer}}
			case d.Kind == "turns" && d.ID == "":
				refusal = "an inbox turns line has no id"
			case d.Kind == "turns":
				watch = &turnWatch{id: d.ID, updates: make(chan string, inboxPending), dropped: make(chan struct{}), peerGone: make(chan struct{})}
			case d.Kind == "stop" && d.ID == "":
				refusal = "an inbox stop line has no id"
			case d.Kind == "stop" && d.Turn == "":
				refusal = "an inbox stop line has no turn"
			case d.Kind == "stop" && d.WaitMS != nil && *d.WaitMS <= stopAnswerRoom.Milliseconds():
				refusal = fmt.Sprintf("an inbox stop line's wait_ms must be above the %d ms the bridge keeps for its answer", stopAnswerRoom.Milliseconds())
			case d.Kind == "stop" && d.WaitMS != nil && *d.WaitMS > maxStopWait.Milliseconds():
				refusal = fmt.Sprintf("an inbox stop line's wait_ms must be %d ms at most", maxStopWait.Milliseconds())
			case d.Kind == "stop":
				var wait time.Duration
				if d.WaitMS != nil {
					wait = time.Duration(*d.WaitMS) * time.Millisecond
				}
				request = event{stop: &stopRequest{id: d.ID, turn: d.Turn, wait: wait, answer: answer}}
			case d.Kind == "receipts" && d.ID == "":
				refusal = "an inbox receipts line has no id"
			case d.Kind == "receipts":
				receipts = newReceiptsWatch(d.ID)
				receipts.unsynced = slices.Contains(d.Reads, JournalAckUnsynced)
				receipts.taken = slices.Contains(d.Reads, JournalAckTaken)
				receipts.rehand = slices.Contains(d.Reads, receiptRehand)
				receipts.handoff = slices.Contains(d.Reads, receiptHandoff)
			case d.Kind == "waiting" && (d.ID == "" || d.UUID == ""):
				refusal = "an inbox waiting line needs an id and a uuid"
			case d.Kind == "waiting":
				waiting = &announcedFrame{d: delivery{id: d.ID, uuid: d.UUID, legacy: d.LegacyUUID, message: d.Message, queuedAt: waitStartOf(d.WaitStart)}, undecided: d.WaitingCode == waitingUndecided}
			default:
				refusal = "the bridge reads no inbox line of kind " + d.Kind
			}
			if waiting != nil {
				// A waiting line owes no answer, and its connection carries nothing after it: the
				// announcement lasts until the client closes it.
				if hand(event{announce: waiting}) {
					_, _ = reader.ReadByte()
					hand(event{unannounce: waiting})
				}
				return
			}
			next := owed{id: d.ID, answer: answer}
			if watch != nil {
				next = owed{id: d.ID, watch: watch}
			}
			if receipts != nil {
				next = owed{id: d.ID, receipts: receipts}
			}
			// Reserve the response slot before handing the loop the request; it can
			// then settle the response even if it closes the inbox immediately.
			select {
			case pending <- next:
			case <-served:
				return
			case <-stop:
				return
			}
			if receipts != nil {
				// A receipts connection carries the client's acknowledgements after its opening
				// line, and no delivery.
				readAcks(reader, receipts, hand)
				return
			}
			if watch != nil {
				// No more requests are read on a watch connection. A byte or EOF
				// closes it, including a write already blocked on an unread update.
				_, _ = reader.ReadByte()
				close(watch.peerGone)
				_ = conn.Close()
				return
			}
			if refusal == "" {
				if hand(request) {
					continue
				}
				refusal = errClaudeExited.Error()
			}
			answer <- InboxAnswer{ID: d.ID, Error: refusal}
		}
	}()
	encoder := json.NewEncoder(conn)
	for o := range pending {
		if o.watch != nil {
			serveTurns(conn, encoder, o.watch, hand, stop)
			return
		}
		if o.receipts != nil {
			serveReceipts(conn, encoder, o.receipts, hand, stop)
			return
		}
		var answer InboxAnswer
		select {
		case answer = <-o.answer:
		case <-stop:
			select {
			case answer = <-o.answer:
			default:
				return
			}
		}
		// A line is answered by its own id, which a card answered as its Send's attempt does not
		// carry (answeredAsCard).
		answer.ID = o.id
		if err := encoder.Encode(answer); err != nil {
			logger.Printf("could not answer inbox line %s: %v", o.id, err)
			return
		}
	}
}

// serveTurns writes only on the connection's handler. A slow reader is dropped when its
// update queue fills; closing the socket releases both the writer and disconnect reader.
func serveTurns(conn net.Conn, encoder *json.Encoder, w *turnWatch, hand func(event) bool, stop <-chan struct{}) {
	if !hand(event{watch: w}) {
		return
	}
	defer hand(event{unwatch: w})
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-w.dropped:
		case <-stop:
		case <-done:
			return
		}
		_ = conn.Close()
	}()
	for {
		select {
		case turn := <-w.updates:
			state := turnState{ID: w.id, Running: turn != "", Turn: turn}
			if err := encoder.Encode(state); err != nil {
				return
			}
		case <-w.peerGone:
			return
		case <-w.dropped:
			return
		case <-stop:
			return
		}
	}
}

// close stops accepting, waits for every client, which closing stop ends, and removes the socket's
// directory.
func (in *inbox) close() {
	_ = in.listener.Close()
	in.wg.Wait()
	_ = os.RemoveAll(in.dir)
}

// cardField is one field of an object in the envelope of a card of claude-envoy 7.3.0 to 10.0.6:
// required, or left out where its value is empty; and an object, whose own fields follow on the
// lines after it, indented deeper, or else a value on its own line.
type cardField struct {
	key      string
	required bool
	object   bool
}

var (
	// legacyEnvelope is the envelope's header and legacyEvent its Dispatch event's, in the order
	// those releases' renderer (renderInbound) writes them, through the object that holds the
	// message.
	legacyEnvelope = []cardField{{key: "to"}, {key: "from", required: true}, {key: "at", required: true},
		{key: "id", required: true}, {key: "kept_at"}, {key: "by"}, {key: "urgency"}, {key: "expects_reply"},
		{key: "re"}, {key: "supersedes"}, {key: "reply_with", object: true}, {key: "reply_role", object: true},
		{key: "dispatch", required: true, object: true}}
	legacyEvent = []cardField{{key: "owner"}, {key: "type", required: true}, {key: "actor", required: true, object: true},
		{key: "relation"}, {key: "named"}, {key: "payload", required: true, object: true}}
)

// legacyCardMessage is the Dispatch message that a line of the card path of claude-envoy 7.3.0 to
// 10.0.6, of wire id id and content content, names, and whether it names one. Those releases write
// a person's message as a card once they have recorded the message's attempt as handled, on a line
// with no message and no UUID whose id is the Envoy event's: the card's envelope is the one place
// it names the message. Their renderer lays the envelope out in TOON, two spaces an indent, and
// quotes and escapes every string that holds a line break, so each field is one line and the
// header is fixed:
//
//	envoy:
//	  to, from, at, id, kept_at, by, urgency, expects_reply, re, supersedes, reply_with, reply_role
//	  dispatch:
//	    owner, type: message.created, actor, relation, named
//	    payload:
//	      id: <message>
//
// The envelope's id is the line's own, quoted where it reads as a number, and the message's id is
// the payload's first field, as Dispatch's message leads with it. Nothing after that line is read:
// the body that follows is a person's own text.
func legacyCardMessage(id, content string) (string, bool) {
	rest, ok := strings.CutPrefix(content, "envoy:\n")
	if !ok {
		return "", false
	}
	card := cardLines{rest: rest}
	envelope, ok := card.fields("  ", legacyEnvelope, "id")
	if !ok || envelope != id && envelope != `"`+id+`"` {
		return "", false
	}
	if event, ok := card.fields("    ", legacyEvent, "type"); !ok || event != "message.created" {
		return "", false
	}
	line, _ := card.next()
	if message, ok := strings.CutPrefix(line, "      id: "); ok && message != "" {
		return message, true
	}
	return "", false
}

// legacySend is the Dispatch message of the person's Send that d is a frame of, where d is a line
// of claude-envoy 7.3.0 to 10.0.6, which names no uuid of its own and reads no receipts codes: the
// Send's own line, which names its message, or that client's card of it, which names it in its
// envelope alone (legacyCardMessage).
func legacySend(d delivery) (string, bool) {
	switch {
	case d.receipts || !d.derived:
		return "", false
	case d.message != "":
		return d.message, true
	}
	return legacyCardMessage(d.id, d.content)
}

// cardWords is what a card of a person's Send, of wire id id and content content, says of its
// message where it says it all: the message (legacyCardMessage), the message's body, and the time
// the envelope's at gives the message's event (cardAt). The body is the payload's field right
// after its id, on one line, as TOON lays a string out: as written, or quoted with its line breaks,
// quotes and backslashes escaped (toonString). A payload with another field there gives no body.
func cardWords(id, content string) (message, body string, at time.Time, ok bool) {
	if message, ok = legacyCardMessage(id, content); !ok {
		return "", "", time.Time{}, false
	}
	if at, ok = cardAt(content); !ok {
		return "", "", time.Time{}, false
	}
	_, rest, ok := strings.Cut(content, "\n    payload:\n      id: "+message+"\n      body: ")
	if !ok {
		return "", "", time.Time{}, false
	}
	line, _, _ := strings.Cut(rest, "\n")
	if body, ok = toonString(line); !ok {
		return "", "", time.Time{}, false
	}
	return message, body, at, true
}

// cardAt is the time the envelope's at gives the event of a card whose content legacyCardMessage
// reads: the envelope's issued_at, floored to the second, in RFC 3339.
func cardAt(content string) (time.Time, bool) {
	header := cardLines{rest: strings.TrimPrefix(content, "envoy:\n")}
	stamp, ok := header.fields("  ", legacyEnvelope, "at")
	if !ok {
		return time.Time{}, false
	}
	if stamp, ok = toonString(stamp); !ok {
		return time.Time{}, false
	}
	at, err := time.Parse(time.RFC3339, stamp)
	return at, err == nil
}

// wholeCardWords is the words of the message a card of wire id id and content content gives
// whole, as the line rule reads them (comparableWords), and false where it gives no body
// (cardWords) or marks it cut: claude-envoy 9.0.2 cuts a long body and says so in the field after
// it, body_truncated.
func wholeCardWords(id, content string) (string, bool) {
	message, body, _, ok := cardWords(id, content)
	if !ok {
		return "", false
	}
	_, rest, _ := strings.Cut(content, "\n    payload:\n      id: "+message+"\n      body: ")
	_, after, _ := strings.Cut(rest, "\n")
	return comparableWords(body), !strings.HasPrefix(after, "      body_truncated: true")
}

// toonString is the string a TOON value on one line is: the value as written, or, where it is
// quoted, what its escapes stand for.
func toonString(value string) (string, bool) {
	if !strings.HasPrefix(value, `"`) {
		return value, value != ""
	}
	s, err := strconv.Unquote(value)
	return s, err == nil
}

// noticeHeader opens the notice an Envoy relay writes once it gives a frame up, after the frame's
// last failed delivery: claude-envoy 7.3.0 to 10.0.6 and the current plugin alike lay it out in
// TOON with its notice and the frame's event id first (failureNoticeFields, encode5 in
// dist/envoy-channel.js; packages/envoy-client/src/delivery-ledger.ts).
// packages/contracts/fixtures/envoy-failure-notices.json holds it, noticeEvent and noticeSend to
// the current plugin's notices; the notices of those frozen releases cannot change.
const noticeHeader = "envoy:\n  notice: message not shown\n  event_id: "

// noticeEvent is the Envoy event id that d, a relay's notice that a frame was not shown, names,
// and whether d is such a notice: a line with no message and no blocks whose content opens with
// noticeHeader and the event id, quoted where it reads as a number, on a line of its own. Nothing
// after that line is read: the notice's summary that follows is the sender's own words.
func noticeEvent(d delivery) (string, bool) {
	if d.message != "" || len(d.blocks) > 0 {
		return "", false
	}
	rest, ok := strings.CutPrefix(d.content, noticeHeader)
	if !ok {
		return "", false
	}
	event, _, ok := strings.Cut(rest, "\n")
	if !ok {
		return "", false
	}
	if quoted, ok := strings.CutPrefix(event, `"`); ok {
		if event, ok = strings.CutSuffix(quoted, `"`); !ok {
			return "", false
		}
	}
	return event, event != ""
}

// noticeMessageField and noticeAttemptField open the lines that follow the event id in the notice
// the current plugin's relay writes when it gives up the frame of a person's Send: the Send's
// Dispatch message and attempt (reportFailed in packages/claude-envoy, failureNoticeFields in
// packages/envoy-client). They come before every field a sender sets, since a person's Send's line
// names its message id and never the frame's event id, which is all the header names.
const (
	noticeMessageField = "  message_id: "
	noticeAttemptField = "  attempt: "
)

// noticeSend is the Dispatch message and attempt of the person's Send whose frame d, a relay's
// notice (noticeEvent), gives up, as the fields after its event id name them, and whether they
// do: a notice of an older plugin, or of any frame but a person's Send, names none.
func noticeSend(d delivery) (message string, attempt int, ok bool) {
	if _, ok := noticeEvent(d); !ok {
		return "", 0, false
	}
	lines := strings.SplitN(strings.TrimPrefix(d.content, noticeHeader), "\n", 4)
	if len(lines) < 3 {
		return "", 0, false
	}
	value, ok := strings.CutPrefix(lines[1], noticeMessageField)
	if !ok {
		return "", 0, false
	}
	if message, ok = toonString(value); !ok || message == "" {
		return "", 0, false
	}
	value, ok = strings.CutPrefix(lines[2], noticeAttemptField)
	if !ok {
		return "", 0, false
	}
	if value, ok = toonString(value); !ok {
		return "", 0, false
	}
	attempt, err := strconv.Atoi(value)
	if err != nil || attempt < 1 {
		return "", 0, false
	}
	return message, attempt, true
}

// cardLines is what is left to read of a card's content, a line at a time.
type cardLines struct{ rest string }

func (c *cardLines) next() (string, bool) {
	if c.rest == "" {
		return "", false
	}
	line, rest, _ := strings.Cut(c.rest, "\n")
	c.rest = rest
	return line, true
}

// fields reads one object's fields, each on a line indented by indent and in the order of fields,
// through the last of them, and answers the value of the field key and whether they had that form.
// A field that is not required may be left out, and the lines after an object field that are
// indented deeper are its own fields.
func (c *cardLines) fields(indent string, fields []cardField, key string) (string, bool) {
	deeper := indent + "  "
	var value string
	next, object := 0, false
	for {
		line, ok := c.next()
		if !ok {
			return "", false
		}
		if strings.HasPrefix(line, deeper) {
			if !object {
				return "", false
			}
			continue
		}
		field, ok := strings.CutPrefix(line, indent)
		if !ok {
			return "", false
		}
		name, v, ok := strings.Cut(field, ":")
		if !ok {
			return "", false
		}
		for next < len(fields) && fields[next].key != name {
			if fields[next].required {
				return "", false
			}
			next++
		}
		if next == len(fields) {
			return "", false
		}
		f := fields[next]
		next++
		if object = v == ""; object != f.object {
			return "", false
		}
		if !object {
			if v, ok = strings.CutPrefix(v, " "); !ok || v == "" {
				return "", false
			}
		}
		if name == key {
			value = v
		}
		if next == len(fields) {
			return value, true
		}
	}
}
