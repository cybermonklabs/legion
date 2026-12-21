package claudebridge

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/legion/daemon/internal/programbound"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const (
	// Grace is how long Claude Code has to exit after the bridge's SIGTERM before it is killed.
	Grace = 3 * time.Second
	// drainTimeout bounds reading Claude Code's stdout once it has exited. What Claude Code wrote
	// is in the pipe by then, and once it has exited the loop takes its lines without waiting on the
	// shim, so a pipe's worth is read in well under a millisecond: only a process it started and
	// left holding the pipe keeps it open past this, and that output is not Claude Code's.
	drainTimeout = 500 * time.Millisecond
	// flushTimeout bounds, once the bridge is told to stop or its input has ended, how long it
	// still waits for the shim to read the frames queued for it. A shim that reads takes them as
	// fast as it forwards them: at most framesHighWater frames and the few its requests added,
	// most a few hundred bytes, none over shimwire.MaxFrameBytes. One that has not by then is one
	// the stop is not waiting on.
	flushTimeout = 500 * time.Millisecond
	// exitTimeout is the longest the bridge takes to exit once told to stop (Run): Grace +
	// drainTimeout + inboxFlushTimeout + flushTimeout, 4.1 s, which leaves 0.9 s of the 5 s the
	// shim gives it before killing it (shim.DefaultGrace) for the process to exit on a loaded
	// machine. Its inbox is gone 0.5 s before that, and its held reporter waits for the session's
	// count of 0 only within what is left of it (closeHeld).
	exitTimeout = Grace + drainTimeout + inboxFlushTimeout + flushTimeout
	// busyWords is the words of the bridge's refusal of a prompt that arrives during a turn. They
	// are the words the release before this one wrote, kept so a daemon rolled back to that release
	// still reads the refusal as a turn of the agent's own: it reads a busy agent from the words'
	// opening, which is Oh My Pi's own. This release's daemon reads only the code the refusal
	// carries beside them, shimwire.CodeSessionBusy, from which its stream mints the agent's answer
	// that it is in a turn of its own, so the task goes back unread, uncharged, and is sent again
	// when the turn ends. They are unexported, so no other package can name them to match a
	// refusal against; supervise's outcome source test holds what the compiler cannot: that
	// supervise, the stream and the runtime do not write them out, and that the bridge uses them
	// only to write this refusal.
	busyWords = "Agent is already processing a turn; the Claude Code bridge takes a prompt only between turns"
)

// Released binaries keep the product's stop bounds. Tests running stand-ins give these waits
// their deadline through programbound; tests of the product's timers leave that deadline unset.
var (
	graceBound        = Grace
	drainTimeoutBound = drainTimeout
	flushTimeoutBound = flushTimeout
	exitTimeoutBound  = exitTimeout
)

func init() {
	programbound.Register(&graceBound, &drainTimeoutBound, &flushTimeoutBound, &exitTimeoutBound)
}

var (
	// errClaudeExited answers each Envoy delivery still waiting for its answer when Claude Code
	// exited. It says only that Claude Code exited, not whether it took the delivery.
	errClaudeExited = errors.New("Claude Code has exited")
	// errNotTaken answers a delivery whose step ended with no take evidence (echoed,
	// resultLine.takes): Claude Code dropped the message, or may still have taken it, so sending it
	// again can duplicate it. One with a native UUID of its own gets it only where Claude Code
	// showed that it dropped the line for good (gone, decideNotTaken): a read of the transcript that
	// finds no row of it leaves it undecided (answerUnechoed, unfound).
	errNotTaken = errors.New("Claude Code ended the step without taking the delivery")
)

// event is one input to the bridge's loop from the shim or the inbox.
type event struct {
	daemon   []byte    // a frame from the shim
	delivery *delivery // an Envoy delivery from the inbox
	stop     *stopRequest
	watch    *turnWatch
	unwatch  *turnWatch
	// receipts and unreceipts open and close a receipts connection, and ack is one of its
	// acknowledgements (receipts.go).
	receipts, unreceipts *receiptsWatch
	ack                  *receiptAck
	// announce and unannounce begin and end a client's announcement of a frame that waits in its
	// own queue (InboxWaitingVariable).
	announce, unannounce *announcedFrame
}

// delivery is one Envoy delivery waiting to be a user turn. answer, buffered, is answered once:
// with nil once Claude Code has taken it (re-emitted it, --replay-user-messages, or written its
// user row to the transcript), else with why it never will; it is nil for a delivery whose answer
// was given already, which is owed no other (respond, refuse). blocks is the delivery as Claude
// Code's own content blocks where it carries more than its text — a person's own message and the
// pictures it embeds — and nil where content is the whole of it; the bridge reads none of it
// (writeUser). seq is its place among the deliveries the loop queued, which is how a stop names
// those it captured (turnStop). legacy is the legacy UUID an exact line names beside its own uuid
// (InboxDelivery.LegacyUUID), and empty for every other line; the bridge never writes it to Claude
// Code. readBound receives once the delivery has waited unreadBound for a read of the native
// transcript, counted from when it began to: its step's end, where a step left it unechoed
// (boundReads), and the deliveries one step ended share it; or, before the first snapshot loads,
// its arrival (deliver), which a queued delivery keeps after a read has loaded the snapshot
// until it is sent, though from then on no bound reads it (queueBound, sendQueued). It is nil for
// a delivery that no step has left unechoed and that came after the first snapshot, and for one
// kept to be written (expireUnechoed, expireQueue). rewrite marks a delivery refused at that bound
// whose answer was owed and that names no Dispatch message, which waits in unechoed, owed no
// answer, for a read that succeeds to write it once where Claude Code did not: one that started
// after its step's end, or, for one that waited for the first snapshot, the read under way too
// (expireUnechoed, expireQueue, answerUnechoed).
type delivery struct {
	id        string
	uuid      string
	legacy    string
	derived   bool   // the bridge derived uuid from the inbox wire id
	message   string // Dispatch message id; empty for agent and phase deliveries
	published string // its line's published_at (InboxDelivery.PublishedAt); "" where it gives none
	stored    string // its line's stored_at (InboxDelivery.StoredAt); "" where it gives none
	content   string
	blocks    []json.RawMessage
	answer    chan<- InboxAnswer
	seq       uint64
	readBound <-chan time.Time
	rewrite   bool
	// queuedAt is when it began to wait in this bridge's queue: its arrival, or, for a frame
	// queued otherwise, as a restart restores it, when the bridge first weighed its wait
	// (untakenDue).
	queuedAt time.Time
	// receipts is the line's take_receipts mark: its client reads the answers and receipt lines
	// of InboxReceiptsVariable. rowSeen is its row_seen mark (InboxDelivery.RowSeen): the bridge
	// never hands it to Claude Code (answerSeen).
	receipts, rowSeen bool
	// held marks a frame no record holds, which the bridge keeps queued to hand over once a
	// record can be written (holdUnrecorded).
	held bool
	// line is the exact frame the bridge hands over: from a handover record a restart hands over
	// again on complete context loss (replayBar), or from the held record of a line saved behind
	// undecided input (saveBehind, restoreHeld); nil for every other delivery an inbox line brought.
	line []byte
	// rerun is, for a frame a restart hands over again (replay), why a UserPromptSubmit hook
	// Legion does not own runs on it a second time: the settings source that names one. Its
	// handover record keeps it as Reason.
	rerun string
	// card is the wire id of the card of claude-envoy 7.3.0 to 10.0.6 this line of its Send's
	// attempt answers (answeredAsCard), and "" for any other line: the card's own id, which a
	// relay's notice of the card names (wireID). dispatchRead marks a card Dispatch's record shows
	// not withdrawn (readCardWithdrawal), dispatchBody is its Send's body in that record, and
	// dispatchUnreached that record's showing the card's attempt never reached Claude Code
	// (WithdrawalRead).
	card              string
	dispatchRead      bool
	dispatchBody      string
	dispatchUnreached bool
	// owned marks a line whose client the bridge has answered already and which sends no other line
	// of it: the line of claude-envoy 7.3.0 to 10.0.6 of a person's Send refused while it was
	// undecided (holdUndecided) or while it was saved behind undecided input (saveBehind), a marked
	// line answered undecided while it was saved so, or a frame of either a restart hands over once
	// more (recoverAttempt, restoreHeld). Where evidence decides Claude Code did not take an
	// unmarked one, the bridge hands it over once more (offerAgain). saving marks a line whose held
	// record is being made durable (saveBehind).
	owned  bool
	saving bool
	// mark is the line's rehand_uuid mark (InboxDelivery.RehandUUID). Claude Code skips a line
	// whose uuid it has read, so a delivery whose uuid the bridge wrote to this Claude Code already
	// (seen), as a frame given back after a stop's cancel or Envoy's redelivery of a line answered
	// not taken, goes to it again only under row, a row id of the bridge's own: with the mark once
	// the line's client acknowledges that row, and without it with no announcement
	// (announceRehand). row is also the row id a replay writes again (replay), and "" for every
	// other line.
	mark bool
	row  string
	// handoffRecord is the line's handoff_record mark (InboxDelivery.HandoffRecord): it goes to
	// Claude Code only once its client has recorded its handoff in Dispatch (awaitsHandoff).
	handoffRecord bool
}

// wireID is the id d's client wrote its line under: the card's own, for a card answered as its
// Send's attempt.
func (d delivery) wireID() string {
	if d.card != "" {
		return d.card
	}
	return d.id
}

// nativeStep tracks the input a step wrote. deferred holds the first result of another turn read
// while the input had not ended (anotherTurnsResult). The input's own final row ends the step with
// that result unless the input was echoed (taken): an echoed input's consuming result still follows
// its final row. With no result held, a final row lets the next
// result of any turn end the step, since a hook can remove an input with no echo and its consuming
// result then names other inputs.
//
// models is the capture's count of model requests when the step's frame was handed over, and seek
// that Claude Code is known to have started that frame since: the transcript is read for its row
// while the step is open (seekRow). rowTaken is the step's delivery its row took before its echo:
// that echo, where a stop is pending then, still keeps the take for the stopped turn's repair
// (takenDuringStop), as it does for a frame no row took.
type nativeStep struct {
	uuid                               string
	started, initialized, ended, taken bool
	deferred                           resultLine
	hasDeferred                        bool
	models                             uint64
	seek                               bool
	rowTaken                           delivery
}

// ownResult is a result that ended one of the turn's own steps, with the failure words and
// provider refusal shown for it at that step. sequence is the report number reserved for it when
// another turn's result was reported after it (anotherTurnsResult), and 0 until then.
type ownResult struct {
	res              resultLine
	failure, refusal string
	sequence         uint64
}

// bridge is Run's state. Everything but the readers, the native transcript's read (readNative),
// the outputs' writers and end runs on Run's one goroutine, and none of those touches this state,
// so none of it is locked.
type bridge struct {
	cfg Config
	log *log.Logger
	// toShim and toClaude are the bridge's two outputs (output.go). frames encodes each frame for
	// the shim into encoded, which toShim then queues.
	toShim, toClaude *output
	frames           *shimwire.Writer
	encoded          lineCopy
	// native is the user UUIDs of this session's native transcript, read at the first delivery
	// with a UUID, added to at each echo of one and by each later read, and nil until a read
	// succeeds. A later read starts whenever a step ends without the echo of a delivery it sent
	// (unechoed, turnStop.taking), and reads each transcript file on from where the last read that
	// succeeded ended in it (nativeFiles). reading receives the snapshot of the read under way
	// (readNative), and is nil when none is; reads is how many reads have started, which makes the
	// one under way read number reads. nativeFamilies is the family of each UUID native holds
	// (familyOf), indexed as each is added, so a line of a person's message is matched against
	// another attempt's row of it after a restart without reading native again (superseded).
	native         map[string]struct{}
	nativeFamilies map[uuidFamily]struct{}
	nativeFiles    map[string]nativeFile
	reading        <-chan nativeSnapshot
	reads          uint64
	// unechoed is the deliveries with a native UUID that a step ended without their echo, each
	// waiting for a read of the transcript that starts after its step ended and succeeds to say
	// whether Claude Code wrote it, and each redelivery of one of their UUIDs, behind it
	// (answeredNatively); one that no read has decided within unreadBound of its step's end is
	// refused instead, and one that names no Dispatch message waits on, owed no answer, to be
	// written once (expireUnechoed). So does each delivery that names no Dispatch message and
	// waited past its bound for a read to load the snapshot, which no step ended (expireQueue). The
	// first covered of them are the ones the read under way answers (answerUnechoed).
	unechoed []delivery
	covered  int
	// oldestBound is the first bound of a delivery in unechoed, nil where none has one, which
	// unechoedBound answers; it holds only while oldestBoundKnown. Each change to unechoed clears
	// oldestBoundKnown, and unechoedBound then scans unechoed again, once: Run asks for the bound
	// at each input it takes, and the deliveries kept to be written, which have none, can be a long
	// run at unechoed's head while reads fail.
	oldestBound      <-chan time.Time
	oldestBoundKnown bool
	// arrivals is how many deliveries the loop has queued, the next one's seq.
	arrivals uint64
	// settling is the stops whose turn ended while what they withdraw waits for the transcript's
	// read (awaitsTranscript), in the order they were pressed; reconciled settles them.
	// withdrawing is the withdrawals of stops that wait for their records (pendingWithdrawal).
	settling    []*turnStop
	withdrawing []*pendingWithdrawal
	// offered is every native UUID the bridge has written to Claude Code as a user message
	// (sendQueued), for the bridge's life: Claude Code may have written a row of each whatever an
	// echo or a read said since, a read that failed or found nothing included, so it is evidence of
	// a possible write and never proof of one. claimed is every legacy UUID an exact line has
	// claimed (claimLegacy), for the bridge's life too: a line of that UUID that names no legacy
	// UUID of its own is superseded, never written (answeredNatively, supersedeQueued). Neither
	// outlives the bridge; after a restart the transcript's rows of a message's other attempts
	// supersede such a line instead (nativeFamilies).
	offered, claimed map[string]struct{}
	// restored is the first-start rule's rows (refusedByWords): the rows of a bridge that kept no
	// journal. They are the restored transcript's user rows and mid-turn attachments, every one of
	// them where the journal holds no transcript_read record, as after an upgrade from a bridge that
	// kept none or a first start that ended before its first read, and otherwise only those its
	// restored_rows records hold, that a card, or a person's Send that gives its message's time, may
	// still be matched to by its message's words. Each start records how far its first read went
	// (recordRestoredRows), so after a journal-keeping run no new row is the rule's: neither text
	// typed into its pane nor a row a later run that kept no journal wrote, as at a roll forward
	// after a rollback. The first read that succeeds while the journal is open loads them
	// (restoredLoaded), at every start; a start whose rows hold no such row has none, and the rule
	// refuses nothing. restoredFirst is that read's having loaded rows no restored_rows record held
	// yet: this start is the first after the run of the bridge that kept no journal
	// (recordRestoredRows).
	// matched is the reason of each UUID the rule refused, a line's own or legacy UUID, from that
	// refusal's record on and after a restart from the journal (indexJournal); cannotTellReplies
	// is the count of failed posts of each older plugin's Send whose cannot-tell reply the bridge
	// posts, by Dispatch message, from its first post on, for the bridge's life (replyCannotTell).
	restoredLoaded, restoredFirst bool
	restored                      []restoredRow
	matched                       map[string]string
	cannotTellReplies             map[string]int
	// withOwed is each delivery that waits with the attempts a restart's failed read left owed, past
	// their bound, since the journal does not prove it new (holdWithOwed), until a read loads the
	// restored transcript (releaseWithOwed). newAfter is the time, plus the clocks' difference, of
	// the journal's newest record of a read of the transcript: a line a server dated after it, a
	// person's Send by its message's event and any other line by its frame's store, is new
	// (goesPastOwed), unless it is a line of an event id in droppedEvents: one a rewrite dropped
	// the hand-over of while Envoy may still store its frame again (droppedLive).
	withOwed      []delivery
	newAfter      time.Time
	droppedEvents map[string]struct{}
	// takeRows is the row each take rests on where that row is not its attempt's own
	// (JournalRecord.Row): a sync of that row answers the take's line, and sends its settled line
	// (rowOf). The journal's take records give it after a restart (indexJournal).
	takeRows map[JournalAttempt]string
	// withdrawnSends is the withdrawal of each person's Send a stop withdrew, by Dispatch message:
	// from the withdrawal on, and after a restart from the journal's withdrawn records
	// (indexJournal). A line of such a Send, or a card of it of claude-envoy 7.3.0 to 10.0.6, is
	// answered withdrawn again and never handed over (answeredWithdrawn, answeredAsCard).
	withdrawnSends map[string]sendWithdrawal
	// standing is each provisional withdrawal the journal held at its open that no record
	// confirmed or released (standingWithdrawals): a crash cut its stop's wait, so it stands, and
	// the restart confirms it (confirmStanding).
	standing []JournalRecord
	// refused is each person's Send whose line, or card of claude-envoy 7.3.0 to 10.0.6, the bridge
	// refused or answered withdrawn, by that line's wire id, which a relay's notice of the frame
	// names (answeredNotice); after a restart, each the journal's withdrawn records name
	// (indexJournal).
	refused map[string]refusedSend
	// cardReads is each card of claude-envoy 7.3.0 to 10.0.6 of a Send the bridge holds no attempt
	// of, by its wire id, held while Dispatch's record of the Send's withdrawal is read
	// (readCardWithdrawal), and withdrawals the end of each read and of each wait before one.
	// cardMessages is the Send of each such card the first-start rule decided or holds on a failed
	// read (keptCard), by the same id, the one a relay's notice of the card names it by
	// (answeredNotice).
	cardReads    map[string]*cardRead
	cardMessages map[string]string
	withdrawals  chan cardReadEnd
	// replies is each Send the opened journal holds withdrawn whose withdrawal Dispatch is being
	// told of (replyWithdrawals), and givingUp each Send of claude-envoy 7.3.0 to 10.0.6 given up
	// whose error reply it is being told of (replyGivenUp), by Dispatch message, with how many
	// tries in a row failed; replied is the end of each try and of each wait before one.
	replies  map[string]int
	givingUp map[string]int
	replied  chan replyEnd
	// handed is the evidence of each frame with a native UUID the bridge wrote, until it is
	// decided (evidence.go); lifecycleSeen is this Claude Code having reported a lifecycle state of
	// one. pending is the deliveries whose step ended and whose read found no row, which wait for
	// the stream's evidence, and undecided those the evidence rule left undecided. untold is each
	// person's Send's frame that went past its pass bound undecided, whose person was told that
	// whether it arrived cannot be told (tellUntold).
	handed             map[string]*handedFrame
	lifecycleSeen      bool
	pending, undecided []delivery
	untold             map[string]struct{}
	// retryRead receives once rereadDelay has passed after a read that failed left a delivery or a
	// stop waiting for another, or after the open step's frame became known started or a read left
	// it still waiting for its row (seeking), and is nil when no read is put off so (reconciled,
	// seekRow, readAgain). readWanted is a frame having become undecided, or that gap of a seeking
	// frame having passed, while a read was under way: the next read may find what Claude Code
	// recorded of it since (undecide, readAgain).
	// readFailure is why the newest read failed, nil once one succeeds, which a refusal at a
	// delivery's bound names (refuseUnread). unread is the native UUIDs refused because no read
	// decided them, each with the number of the first read that started after its step's end, the
	// read under way where that covered it and otherwise the next (expireUnechoed): a later
	// delivery of one is refused the same way, never written (answeredNatively), until a read of
	// that number or later succeeds (reconciled). A read that started before the step's end may
	// have passed the row Claude Code wrote, so its success frees nothing. One refused at its bound
	// while it waited for a read to load the snapshot has the number of the read under way, or of
	// the next where none is, and a later delivery of it is refused at the end of a read that fails,
	// or at its own bound, too (reconciled, expireQueue); a person's Send refused so has
	// math.MaxUint64, which no read reaches, and so has the legacy UUID it names: the bridge never
	// wrote the Send, and never writes a line of either UUID afterwards.
	retryRead   <-chan time.Time
	readWanted  bool
	readFailure error
	unread      map[string]uint64

	// Startup holds prompts and queues deliveries until the fresh session's `/rename` result
	// or the resumed session's initialize answer (or timeout). Neither is a turn.
	seeding bool
	held    [][]byte

	// A nonempty input.uuid is a step the bridge wrote and has not finished. A turn Claude Code
	// starts by itself has no such step, and its result ends that turn and releases queued input.
	turn  string // nonempty from agent_start through agent_end
	input nativeStep
	// foreignTurn is a turn of another input, or one Claude Code started by itself, running while
	// the step's input waits: its init came during the step and its result has not (systemInit).
	foreignTurn     bool
	initializeBound <-chan time.Time
	claudeExited    bool
	pendingStop     *turnStop
	interrupts      uint64
	watches         map[*turnWatch]struct{}
	// cancels counts the cancel_async_message requests stops wrote, and cancelling holds each one
	// Claude Code has not answered, by request id (writeCancel, cancelAnswered).
	cancels    uint64
	cancelling map[string]cancelRequest
	// filed holds each attempt whose handover or held record reached the journal's local file
	// while no durable answer came of it: the store confirmed none, or a stop abandoned the
	// handover in flight. A restart may hand such an attempt over from that record, so a stop
	// names it only once its withdrawal is durable (recordsFirst).
	filed map[JournalAttempt]struct{}
	// reports is this backend's producer of turn outcomes, nil for a pane that names no daemon
	// (turnoutcome.go).
	reports *turnReports
	// promptRun is the request id of the daemon's prompt whose turn is running, and "" in a turn
	// no prompt of the daemon's started — an Envoy delivery's, or one Claude Code started by
	// itself when a background task finished. Once the prompt ran, the bridge reports it as Oh My
	// Pi reports its own (shimwire.PromptResult), right behind that turn's agent_end: with
	// background work on it is the only thing that tells the daemon which of the turns it saw was
	// its task's. A prompt that never ran is refused busy before any queued Send or agent_end
	// (finishStep).
	promptRun string
	// turnOwn is the last own result of this turn (valid when hasTurnOwn). Each own step's result
	// replaces it, so a step that ran clears what an earlier failed step left; each turn begins
	// with none (beginRun). The turn's report, when it has one, comes from it, never from another
	// turn's result that ended a later step, which anotherTurnsResult reported already;
	// finishStep decides the prompt's answer. A prompt of the daemon's is always its turn's first
	// step (prompt refuses one that comes during a turn), so a turn with a prompt and !hasTurnOwn
	// has not run that prompt.
	turnOwn    ownResult
	hasTurnOwn bool
	// command is the command_uuid of the newest `started` row, for a slash command Claude Code runs
	// for a mod of the plugin's ($.command.run). A row of that same non-empty command_uuid in
	// any state but `started` clears it to "", and a later `started` row replaces it, except a row
	// whose command_uuid is the open step's input or a frame the bridge wrote, which changes nothing
	// and owes nothing; nothing else changes it, so it stays set when the closing row never comes
	// (commandLifecycle). A command writes a block of its own on the same stream — a `system`
	// `init` of its own and a `result` of its own, between the `command_lifecycle` rows that open
	// and close it — and neither is a turn's. Its `started` row owes one allowance for each
	// (commandInit, commandResult), and the command's init and result each spend one: that init
	// starts no turn (systemInit), and that result ends no step and no turn (result). Once an
	// allowance is spent, a later line of its kind is handled as any other is, even when the
	// closing row never comes.
	command string
	// commandInit and commandResult are that block's own `init` and its own `result`, still
	// owed: a `started` row that replaces command owes one of each, since the recorded block holds
	// exactly one of each between its two rows (testdata/command-block.jsonl), and the first such
	// line after it spends it. The row that closes the block, of the same command_uuid and any
	// state but `started` (commandLifecycle), spends both. This is the whole of what a block whose
	// closing row never came costs the bridge: one init and one result, not every one after them.
	commandInit, commandResult bool
	// queue is the Envoy deliveries waiting for the next step or turn, in the order they came,
	// those that wait for the native transcript's read among them (sendable); taking is those sent
	// to Claude Code that it has yet to re-emit, each answered when it does.
	queue, taking []delivery
	// lastResponse is the message id of the newest assistant line of the main conversation. A line
	// with the same id is a later block of that response, which ends no response (assistant).
	lastResponse string
	// setModelNamed is the launch's set model having been named to the shim (systemInit).
	setModelNamed bool
	// heldBack is the shim having once fallen framesHighWater frames behind, which is logged once.
	heldBack bool
	// stop is Run's own, closed once it returns, which ends every goroutine waiting to hand the
	// loop a frame's bound (armFrame) on expiries.
	stop     <-chan struct{}
	expiries chan frameExpiry

	// The journal (journalwire.go): journal once open, journalOpening while an open is under way,
	// and openBound that open's bound (openOutlasted); journalOps the ops queued, journalFlight the
	// batch being made durable, unconfirmed the ops the store has not confirmed, which a Flush makes
	// durable (journalFlushing), journalDone each batch's end, journalRetry the wait after a failure,
	// journalDown whether the newest batch or open failed and journalErr why. rows is what the
	// transcript's reads found, which the journal's rewrites read. recording is a handover record
	// being made durable: what Claude Code writes meanwhile is held in backlog, backlogBytes long,
	// and not acted on, so Claude Code never blocks on its stdout while the capture's gate waits for
	// it to read a model answer (WithForwardPaused); so is output waiting for its record
	// (outputwire.go).
	journal         *Journal
	journalOpening  <-chan journalOpened
	openBound       <-chan time.Time
	journalOps      []*journalOp
	journalFlight   []*journalOp
	unconfirmed     []*journalOp
	journalFlushing bool
	journalDone     chan error
	journalRetry    <-chan time.Time
	journalDown     bool
	journalErr      error
	rows            transcriptRows
	recording       bool
	// journalOutageSince is when the journal last stopped making the bridge's batches durable,
	// zero while it makes them durable: unlike journalDown, a retry leaves it as it is, so the
	// log says each outage's start and end once.
	journalOutageSince time.Time
	// recordingUUID is the native UUID of the frame whose handover record recording waits for:
	// that frame is in no queue or list until its record is durable or fails. recordingFrame is
	// that frame, which a stop that comes before it is written withdraws (stopRecording).
	recordingUUID  string
	recordingFrame *recordedFrame
	backlog        []*heldOutput
	backlogBytes   int64
	// readSeq counts the lines read from Claude Code's stdout and lineSeq is the place of the line
	// being acted on; unsealed is each frame whose turn is not sealed and recordedTools the
	// tool_use ids the output records of those turns name (outputwire.go). outputDrained is
	// Claude Code's drained exit, which seals every turn.
	readSeq, lineSeq  uint64
	unsealed          []unsealedFrame
	recordedTools     map[string]struct{}
	outputDrained     bool
	outputHeldLogged  bool
	outputCapped      bool
	failedWriteQueued bool
	outputError       error
	stopOutput        func()
	outputChunkSeq    uint64
	// Output hold contributions are session display metadata, independent of delivery holds.
	outputBlocks      map[JournalAttempt]int
	outputHoldBound   <-chan time.Time
	outputHoldVisible bool
	// captureHolds is what the capture tells of the answers it holds back, nil where none runs,
	// and captureHeld the loop's newest reading of it: an answer whose record is not durable
	// (outputheld.go).
	captureHolds *captureHolds
	captureHeld  bool
	// attempts is what the durable journal holds of each attempt and what the restart decided of
	// it (indexJournal, recoverJournal); recovered is the restart's decisions made, and
	// recoverRetry the wait for an earlier Claude Code to end before they are, and after them the
	// wait for the next read of the transcript while an owed mark or an undecided frame waits
	// (rereadOwed), the owedReads'th in a row. recoveryReading is the read of the restored
	// transcript under way apart from the loop (startRecoveryRead), nil where none is.
	attempts        map[JournalAttempt]*attemptState
	recovered       bool
	recoverRetry    <-chan time.Time
	recoveryReading <-chan recoveryReadEnd
	owedReads       int
	// receiptConns is each open receipts connection (receipts.go).
	receiptConns map[*receiptsWatch]struct{}
	// wrote is each uuid a line the bridge wrote to this Claude Code carried, its own or a row id
	// of the bridge's own: Claude Code keeps the uuid of each stdin line it reads for its life and
	// skips a later line of it with its echo alone, so the bridge writes no such uuid again (seen).
	// left is the signs that the line of each of those left Claude Code's queue unrun (leftQueue).
	// rowAttempts is the attempt UUID of each row id of the bridge's own that a frame went to
	// Claude Code under, and rowUUIDs the newest such row id of each attempt (rehand): each UUID
	// Claude Code reports, in an echo, a lifecycle row, an init, a result or the transcript, is read
	// as its attempt's (lineUUID), and a take of the attempt names its row (underRow). The
	// journal's handover records give both, after a restart too (indexJournal). rehanding is the
	// announcement of the seen frame at the queue's head, until it is handed over.
	wrote       map[string]struct{}
	left        map[string]dropSigns
	rowAttempts map[string]string
	rowUUIDs    map[JournalAttempt]string
	rehanding   *rehandWait
	// takenReports is what this start's recovery found of each take whose turn it found
	// incomplete (reportIncomplete), and takeEvidence the evidence of each unsettled take the
	// journal holds (indexTakes), which the take's cannot-tell answer and line carry (takenOf).
	takenReports map[JournalAttempt]takenReport
	takeEvidence map[JournalAttempt]string
	// provingTakes is each attempt whose take its row alone proved while its step was open, and
	// whose echo, or a result naming it alone, came since, until the take record of that evidence
	// is durable (provesRowTake, awaitsEcho).
	provingTakes map[JournalAttempt]struct{}
	// handingOff is the request for the handoff record of the line at the queue's head, nil where
	// none waits, and recordedHandoffs each attempt whose handoff a client recorded in this
	// process (handoffmark.go).
	handingOff       *handoffWait
	recordedHandoffs map[JournalAttempt]struct{}
	// hookBlocked is whether a UserPromptSubmit hook's block notice of a prompt not kept came since
	// Claude Code's last result: the next result, a success naming one input alone with no turn,
	// is that input's block at its turn's start (resultInputs.blocked).
	hookBlocked bool
	// syncWaits is each person's Send answered take_unrecorded, or to be once its owed mark is
	// durable, whose row no sync covered at its take, until its bound (holdUnsynced).
	syncWaits []*syncWait
	// answering counts, per attempt, the takes answerTaken has begun of a person's Send whose client
	// waits for its take answer, until answerSynced has given that answer, or, where the journal
	// could not record the take at once, until the owed mark of its take_unrecorded answer is
	// durable: until then the take may owe a settled line that nothing else shows (unhold).
	answering map[JournalAttempt]int
	// rowFoundWaits is each take a restart decided whose own row its read found and no sync had
	// covered yet, until one does (recordRowsFound).
	rowFoundWaits []delivery
	// rowWaits is each person's Send of a client that takes no receipts whose take is durable and
	// whose row no sync covered yet, held until one does: a take of this bridge's (awaitRow) or one
	// an earlier bridge recorded (awaitRecoveredRow).
	rowWaits []rowWait
	// stoppedTakes is each frame Claude Code took while a stop of its turn was pending, whose row's
	// recovery record the read after the next result makes (observeTakenRows).
	stoppedTakes []stoppedTake
	// observedLast is the uuid of the newest row of the conversation Claude Code showed on its
	// stdout, the predecessor of the next one's observed_row record; observedInit is whether a
	// system/init came since, after which an echo starts its turn; and observedHeld is each echo and
	// fold whose record waits for the next row that needs one (observeRow). scan feeds the rows of
	// the transcript to rows before each rewrite of the journal's own (rowScan).
	observedLast string
	observedInit bool
	observedHeld []JournalRecord
	scan         rowScan
	// claudePID and claudeStart are the Claude Code process the handover records name
	// (processStart), and captureID the capture whose start the journal holds, "" where none
	// runs.
	claudePID   int
	claudeStart string
	captureID   string
	captureGate *CaptureGate
	// claudeVersion is the version probeClaudeVersion read when the bridge started, which the
	// capture's start and each handover record name, "" where unknown.
	claudeVersion string
	// heldSends counts each retained frame, including agents, by attempt; heldCount and
	// heldReason are the session's count last reported, where heldReported; heldEnded is whether
	// endHeld has set it to 0 for good.
	heldSends    map[JournalAttempt]heldLine
	heldReported bool
	heldCount    int
	heldReason   HeldReason
	heldEnded    bool
	// untakenSince is when the queue last began to wait on a frame Claude Code may never take
	// (untakenAhead), zero while it waits on none; untakenBound is the wait for the next queued
	// frame due its report behind such a frame, which ends at untakenAt (untakenWait).
	untakenSince time.Time
	untakenBound <-chan time.Time
	untakenAt    time.Time
	// announced is each frame a client announces while it waits in that client's own queue
	// (InboxWaitingVariable), which holdBehindUntaken weighs beside the queue's.
	announced []*announcedFrame
	// exitBound receives once exitTimeout has passed since the bridge was told to stop; nil until
	// it is.
	exitBound <-chan time.Time
}

// Run starts Claude Code and bridges until it exits, returning its exit status: its code, or 128
// plus the signal that ended it. ctx is the bridge's own termination, which ends Claude Code with
// SIGTERM and then, after Grace, SIGKILL. The error is the bridge's own failure to start.
//
// The loop never waits on a pipe's reader (output.go), and ending Claude Code is end's, so neither
// waits on the other. A shim that stops reading holds back Claude Code's output and nothing else
// (framesHighWater): the loop still takes the shim's input, Envoy's deliveries, Claude Code's exit
// and its own end. Nor does it wait on a read of the transcript, the native transcript's
// (readNative) or the restart's (startRecoveryRead), each of which it takes as one more input once
// the read ends. Once Claude Code has exited and its stdout is read, every Envoy delivery still
// waiting for its answer is answered with an error, the inbox is removed, and Run returns once the
// shim has read every frame queued for it.
//
// Told to stop (ctx), the bridge returns within exitTimeout, Grace + drainTimeout +
// inboxFlushTimeout + flushTimeout, 4.1 s, its inbox removed by Grace + drainTimeout +
// inboxFlushTimeout; after its input ends, within twice Grace + drainTimeout + inboxFlushTimeout +
// flushTimeout, 7.1 s; and a stop or the input's end that comes while it waits for the shim ends
// the wait within flushTimeout. end's timers need nothing of the loop, Claude Code is reaped by
// Grace after its SIGTERM, the loop takes that exit at once, drainTimeout bounds what is left of
// Claude Code's stdout, inboxFlushTimeout the answers the inbox's clients are owed, and
// flushTimeout what is left of the shim's frames. Where Config.Held is set, the session's held
// count of 0 goes to Dispatch as the loop takes Claude Code's end, beside the inbox's removal
// (endHeld), and Run waits for it only until exitTimeout has passed since the stop, or, not told
// to stop, heldCloseTimeout, 3 s, more (closeHeld). The journal closes before the capture stops,
// so a store call under way, which a request the capture serves waits on, ends first. The bounds
// count on what no reader of the bridge's governs: Claude Code dying of SIGKILL, exec's Wait
// copying nothing (Claude Code's stderr is a file, as a pane's is), the log taking the loop's
// writes, and the journal's store ending a call once its context ends.
func Run(ctx context.Context, cfg Config) (int, error) {
	logOut := cfg.Log
	if logOut == nil {
		logOut = io.Discard
	}
	// The bridge's own lines pass the URL rule: a turn report's failure quotes the daemon's URL,
	// its user name among it. Claude Code's stderr is logOut itself, below, so a file stays the
	// file Claude Code writes to and exec's Wait copies nothing.
	b := &bridge{cfg: cfg, log: log.New(redact.Writer(logOut), "[claude-bridge] ", 0),
		offered: make(map[string]struct{}), claimed: make(map[string]struct{})}
	b.frames = shimwire.NewWriter(&b.encoded)
	b.rows.log, b.rows.fsync, b.rows.recording = b.log, cfg.syncTranscript, cfg.recordingSyncFailure
	b.rows.saveGate, b.rows.clock = cfg.SaveGate, cfg.clock()
	if config, err := claudeConfigDir(cfg.Env); err == nil {
		b.rows.root = filepath.Clean(config)
	}
	b.rows.changed = make(chan struct{}, 1)
	defer b.rows.close()
	b.reports = startTurnReports(cfg, b.log)
	defer b.closeHeld()
	// stop ends the outputs' writers and every reader's send, once Run returns. It does not
	// interrupt a reader blocked on its pipe, and Run does not wait for those readers.
	stop := make(chan struct{})
	defer close(stop)
	b.stop, b.expiries, b.journalDone, b.withdrawals = stop, make(chan frameExpiry), make(chan error), make(chan cardReadEnd)
	b.replied = make(chan replyEnd)
	// The capture records in the journal and Claude Code's environment names it, so the journal
	// is opened, and the capture started, before Claude Code starts. What the open decides
	// (journalOpenEnded) waits for Claude Code to start, as every later open's does.
	opened := b.openJournalNow(context.WithoutCancel(ctx))
	// The stopped turns and the lost rows a crash or a failed write left to repair are written now,
	// while no Claude Code of this start can write the transcript (repair.go, lostrows.go).
	b.repairStoppedTurns(opened.journal)
	b.repairLostRows(opened.journal)
	// The first row Claude Code shows follows the transcript's last row, the repairs' among them.
	b.observedLast = cfg.transcriptLastRow()
	b.claudeVersion = b.probeClaudeVersion(ctx)
	captureEnv, claudeArgv, stopCapture := b.startCapture(ctx, opened.journal)
	defer stopCapture()
	// The journal closes before the capture stops, whose stop waits for every request it serves:
	// the journal's Close ends the store call a request's append waits on.
	defer func() {
		if b.journal != nil {
			_ = b.journal.Close()
		}
	}()
	b.toShim = newOutput("the shim", cfg.Stdout, stop, b.log)
	events := make(chan event)
	// inboxStop releases sends blocked on the loop and closes every inbox connection.
	inboxStop := make(chan struct{})
	inbox, err := listenInbox(events, inboxStop, cfg.clock(), b.log)
	if err != nil {
		return 1, err
	}
	closeInbox := sync.OnceFunc(func() {
		close(inboxStop)
		inbox.close()
	})
	defer closeInbox()

	cmd := exec.Command(claudeArgv[0], claudeArgv[1:]...)
	cmd.Env = append(slices.Clone(cfg.Env), InboxVariable+"="+inbox.path, InboxStopVariable+"="+inbox.path,
		InboxAttemptRowsVariable+"="+inbox.path, InboxReceiptsVariable+"="+inbox.path, InboxWaitingVariable+"="+inbox.path)
	cmd.Env = append(cmd.Env, captureEnv...)
	cmd.Stderr = logOut
	setParentDeathSignal(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return 1, fmt.Errorf("start %s: %w", cfg.Argv[0], err)
	}
	// Claude Code's stdout is a pipe of the bridge's own rather than exec's, so its exit and the
	// end of its output are two facts waited on separately: exec's Wait closes its own pipe.
	stdout, childStdout, err := os.Pipe()
	if err != nil {
		return 1, fmt.Errorf("start %s: %w", cfg.Argv[0], err)
	}
	claudeOut, err := newClaudeOutput(stdout, cfg.pipeRead)
	if err != nil {
		_ = stdout.Close()
		_ = childStdout.Close()
		return 1, fmt.Errorf("read %s output: %w", cfg.Argv[0], err)
	}
	if cfg.outputLines != nil {
		claudeOut.lines = cfg.outputLines
	}
	claudeOut.lines.onHold = func() {
		b.log.Printf("Claude Code's output waits: unconfirmed native bytes reached its cap of %d, including reader look-ahead and the partial line", recordingBacklogLimit)
	}
	claudeOut.lines.onPastCap = func(full bool) {
		if full {
			b.log.Printf("Claude Code's output waits: the spool holds the %d bytes past its cap that a stop may read", stopSpoolLimit)
		} else {
			b.log.Printf("Claude Code's output goes on past its cap of %d bytes, into the spool, while a stop waits for its answer: by up to %d bytes", recordingBacklogLimit, stopSpoolLimit)
		}
	}
	defer claudeOut.lines.close()
	cmd.Stdout = childStdout
	if err := cmd.Start(); err != nil {
		_ = stdout.Close()
		_ = childStdout.Close()
		return 1, fmt.Errorf("start %s: %w", cfg.Argv[0], err)
	}
	_ = childStdout.Close()
	b.log.Printf("started %s (pid %d) for session %s", cfg.Argv[0], cmd.Process.Pid, cfg.SessionID)
	b.claudePID = cmd.Process.Pid
	if b.claudeStart, err = cfg.processStart(b.claudePID); err != nil {
		b.log.Printf("the handover records name Claude Code's pid alone: its start cannot be read: %v", err)
	}
	// A write blocked on a Claude Code that reads nothing ends with Claude Code: exec's Wait closes
	// the pipe once Claude Code is reaped.
	b.toClaude = newOutput("Claude Code", stdin, stop, b.log)
	// stalled is closed once Claude Code has stopped reading, and end ends Claude Code on it.
	stalled := make(chan struct{})
	b.stopOutput = sync.OnceFunc(func() { close(stalled) })
	b.toClaude.limit, b.toClaude.full = claudeQueueLength, b.stopOutput

	// Claude Code's lines come on a channel of their own, so the loop can stop taking them alone.
	claudeLines, pipeEnded := make(chan *nativeLine), make(chan struct{})
	go claudeOut.read(func(line *nativeLine) bool { return send(claudeLines, stop, line) }, func() {
		_ = stdout.Close()
		close(pipeEnded)
	})
	inputEnded, claudeExited := make(chan struct{}), make(chan struct{})
	go readLines(cfg.Stdin, func(line []byte) bool { return send(events, stop, event{daemon: line}) },
		func() { close(inputEnded) })
	var status int // Claude Code's exit status, set before claudeExited is closed
	go func() {
		_ = cmd.Wait()
		status = exitStatus(cmd.ProcessState)
		close(claudeExited)
	}()
	go b.end(ctx, cmd.Process, inputEnded, claudeExited, stalled)

	if cfg.Seed {
		b.seeding = true
		b.writeUser("/rename "+cfg.Title, nil, "")
	} else {
		b.initializeBound = cfg.clock().After(initializeTimeout)
		b.writeControl(initializeID, "initialize")
	}
	b.journalOpenEnded(opened)

	// Claude Code is done once it has exited and its stdout has been read to its end, or
	// drainTimeout after the exit when something it started still holds the pipe: every line it
	// wrote before exiting is acted on first. Stopping is the bridge told to stop or its input
	// ended, which bounds the wait for the shim that follows.
	var (
		claudeDone, stopping, ignoring bool
		claudeExit                     = (<-chan struct{})(claudeExited)
		drained                        = (<-chan struct{})(pipeEnded)
		inputGone                      = (<-chan struct{})(inputEnded)
		done                           = ctx.Done()
		drainBound, flushBound         <-chan time.Time
		flushWait                      time.Duration
	)
	pastCap := false
	for {
		if l := b.nextOutput(); l != nil {
			b.expireStopIfReady()
			b.actOn(l)
			continue
		}
		if b.outputError != nil && b.claudeExited && drained == nil {
			for _, l := range b.backlog {
				l.line.close()
			}
			b.backlog, b.backlogBytes = nil, 0
			return 1, b.outputError
		}
		if b.claudeExited && drained == nil && !b.outputDrained {
			b.drainOutput()
			continue
		}
		if !claudeDone && b.claudeExited && drained == nil && len(b.backlog) == 0 {
			b.log.Printf("Claude Code exited with status %d", status)
			claudeDone = true
		}
		if claudeDone {
			answerAll(b.taking, errClaudeExited)
			answerAll(b.unechoed, errClaudeExited)
			answerAll(b.queue, errClaudeExited)
			answerAll(b.pending, errClaudeExited)
			answerAll(b.undecided, errClaudeExited)
			answerAll(b.withOwed, errClaudeExited)
			for _, w := range b.syncWaits {
				if !w.held {
					w.held = true
					b.refuseUnsynced(w.d, "Claude Code exited before a sync of the transcript covered its row", true)
				}
			}
			b.syncWaits = nil
			for _, c := range b.cardReads {
				answerAll(c.cards, errClaudeExited)
			}
			b.pending, b.undecided, b.handed, b.cardReads, b.withOwed = nil, nil, nil, nil, nil
			b.taking, b.unechoed, b.covered, b.queue = nil, nil, 0, nil
			b.oldestBoundKnown = false
			b.dropWithdrawals(errClaudeExited)
			b.dropStop("", errClaudeExited)
			for _, p := range b.settling {
				b.abandonStop(p, "", errClaudeExited)
			}
			b.settling = nil
			b.initializeBound = nil
			b.endHeld()
			closeInbox()
			if b.toShim.waiting() == 0 {
				return status, nil
			}
			if stopping && flushBound == nil {
				flushWait = programbound.Of(&flushTimeoutBound)
				flushBound = cfg.clock().After(flushWait)
			}
		}
		claudeIn := (<-chan *nativeLine)(claudeLines)
		if b.backlogBytes < recordingBacklogLimit {
			b.outputCapped = false
		}
		// Claude Code writes the lines that answer a stop behind the output a full pipe holds back,
		// so while a stop waits for them its output is read on past the cap, into the spool.
		stopReads := b.pendingStop != nil && !b.pendingStop.held
		if stopReads != pastCap {
			pastCap = stopReads
			if past := claudeOut.lines.readPastCap(pastCap); !pastCap && past > 0 {
				b.log.Printf("Claude Code's output waits at its cap again, no stop waiting for it: %d bytes read past the cap wait in the spool for their records", past)
			}
		}
		switch {
		case claudeDone:
			claudeIn = nil
		case b.backlogBytes >= recordingBacklogLimit && !stopReads:
			claudeIn = nil
			if !b.outputCapped {
				b.outputCapped = true
				b.log.Printf("Claude Code's output waits: the bridge holds %d bytes of it not acted on, its cap, and reads no more until it can act on them", b.backlogBytes)
			}
		case !b.claudeExited && b.toShim.waiting() >= framesHighWater:
			claudeIn = nil
			if !b.heldBack {
				b.heldBack = true
				b.log.Printf("the shim has %d frames unread; Claude Code's output waits until it reads them, now and whenever it falls that far behind",
					framesHighWater)
			}
		}
		b.expireStopIfReady()
		b.trackUntaken()
		var claudeSettled <-chan struct{}
		if p := b.pendingStop; p != nil && p.deferred && claudeIn != nil && !b.claudeExited && !b.recording {
			// A ready line takes precedence. Otherwise the reader and the pipe must both be
			// empty before an interrupt delayed behind the shim can be sent.
			select {
			case line := <-claudeIn:
				b.readClaude(line)
				continue
			default:
				unread, err := claudeOut.unread()
				if err != nil && !p.probeFailed {
					p.probeFailed = true
					b.log.Printf("cannot check Claude Code's unread output: %v; withholding the deferred interrupt", err)
				}
				if !unread && err == nil {
					b.sendFirstInterrupt()
				} else {
					claudeSettled = claudeOut.settled
				}
			}
		}
		initialize := b.initializeBound
		if b.claudeExited {
			initialize = nil
		}
		select {
		case line := <-claudeIn:
			b.readClaude(line)
		case e := <-b.expiries:
			b.expireFrame(e)
		case <-b.untakenWait():
			b.holdBehindUntaken()
		case o := <-b.journalOpening:
			b.journalOpenEnded(o)
		case <-b.rows.changed:
			b.endSyncWaits()
			b.endRowWaits()
			b.recordRowsFound()
			b.publishReceipts()
		case <-b.syncBound():
			b.expireSyncWait()
		case <-b.rehandBound():
			b.expireRehand()
		case err := <-b.journalDone:
			b.journaled(err)
		case <-b.journalRetry:
			b.retryJournal(ctx)
		case <-b.openBound:
			b.openOutlasted()
		case <-b.outputHoldBound:
			b.showOutputHold()
		case <-b.captureHolds.wake():
			b.captureChanged()
			b.modelRequested()
		case <-b.recoverRetry:
			b.recoverRetry = nil
			b.recoverJournal()
		case end := <-b.recoveryReading:
			b.recoveryReadEnded(end)
		case end := <-b.withdrawals:
			b.cardReadEnded(end)
		case end := <-b.replied:
			b.replyEnded(end)
		case <-b.stopBound():
			b.expireStop()
		case <-b.pressBoundPassed():
			b.expirePress()
		case <-b.cancelBound():
			b.lapseCancels()
		case snapshot := <-b.reading:
			b.reconciled(snapshot)
		case <-b.settleBound():
			b.expireSettling()
		case <-b.recordBound():
			b.expireRecordWait()
		case <-b.unechoedBound():
			b.expireUnechoed()
		case <-b.heldStepBound():
			b.expireHeldStep()
		case <-b.retryRead:
			b.readAgain()
		case <-b.queueBound():
			b.expireQueue()
		case <-initialize:
			b.initializeBound = nil
			b.log.Printf("no response to initialize within %v; releasing held input", initializeTimeout)
			b.releaseStartup()
		case <-claudeSettled:
			// The reader reached an empty pipe. Recheck it before sending a deferred stop.
		case <-b.toShim.wrote:
			b.toShim.written()
		case <-b.toClaude.wrote:
			b.toClaude.written()
		case ev := <-events:
			switch {
			case claudeDone:
				// Nothing answers the daemon once Claude Code is done: its frames are read so that
				// the end of the shim's input still reaches the loop.
				if ev.delivery != nil {
					ev.delivery.respond(errClaudeExited)
				}
				if ev.stop != nil {
					ev.stop.answer <- InboxAnswer{ID: ev.stop.id, Error: errClaudeExited.Error()}
				}
				if !ignoring {
					ignoring = true
					b.log.Printf("ignoring the shim's frames: Claude Code has exited")
				}
			case ev.daemon != nil:
				b.fromDaemon(ev.daemon)
			case ev.delivery != nil:
				b.deliver(*ev.delivery)
			case ev.stop != nil:
				b.requestStop(*ev.stop, claudeIn == nil)
			case ev.watch != nil:
				b.addWatch(ev.watch)
			case ev.unwatch != nil:
				b.removeWatch(ev.unwatch)
			case ev.receipts != nil:
				b.addReceipts(ev.receipts)
			case ev.unreceipts != nil:
				b.removeReceipts(ev.unreceipts)
			case ev.announce != nil:
				b.announce(ev.announce)
			case ev.unannounce != nil:
				b.unannounce(ev.unannounce)
			case ev.ack != nil:
				b.acknowledged(*ev.ack)
			}
		case <-done:
			done, stopping = nil, true
			if cfg.Held != nil {
				b.exitBound = cfg.clock().After(programbound.Of(&exitTimeoutBound))
			}
		case <-inputGone:
			// The shim is gone: nothing can reach the daemon. Claude Code ends with its input,
			// closed once what is queued for it is written, and end ends it if it has not within
			// Grace.
			inputGone, stopping = nil, true
			b.toClaude.close(func() { _ = stdin.Close() })
		case <-claudeExit:
			claudeExit, b.claudeExited = nil, true
			if drained != nil {
				drainBound = cfg.clock().After(programbound.Of(&drainTimeoutBound))
			}
		case <-drained:
			drained, drainBound = nil, nil
			claudeOut.mu.Lock()
			readErr := claudeOut.failure
			claudeOut.mu.Unlock()
			if readErr != nil {
				b.failOutput(readErr)
			}
		case <-drainBound:
			drainBound, claudeDone = nil, true
			b.log.Printf("Claude Code exited with status %d, and something it started still holds its stdout", status)
		case <-flushBound:
			b.log.Printf("the shim has not read the %d frames still queued for it %v after the bridge was told to stop; leaving them",
				b.toShim.waiting(), flushWait)
			return status, nil
		}
	}
}

// end ends Claude Code with SIGTERM and then, after Grace, SIGKILL, once the bridge is told to stop
// (ctx), once Claude Code has stopped reading (stalled), or Grace after the bridge's input ended
// without Claude Code ending with it; it returns once Claude Code has exited, or once it has been
// killed. It runs apart from the loop, so its timers need nothing of it (Run states the bounds).
func (b *bridge) end(ctx context.Context, claude *os.Process, inputEnded, exited, stalled <-chan struct{}) {
	var inputBound, killAt <-chan time.Time
	var inputGrace, killGrace time.Duration
	terminate := func(why string) {
		if killAt != nil {
			return
		}
		b.log.Printf("%s: sending SIGTERM to Claude Code", why)
		_ = claude.Signal(syscall.SIGTERM)
		killGrace = programbound.Of(&graceBound)
		killAt = b.cfg.clock().After(killGrace)
	}
	done := ctx.Done()
	for {
		select {
		case <-exited:
			return
		case <-done:
			done = nil
			terminate("signalled to stop")
		case <-stalled:
			stalled = nil
			terminate("Claude Code stopped reading its input")
		case <-inputEnded:
			inputEnded = nil
			inputGrace = programbound.Of(&graceBound)
			inputBound = b.cfg.clock().After(inputGrace)
		case <-inputBound:
			inputBound = nil
			terminate(fmt.Sprintf("Claude Code is still running %v after its input ended", inputGrace))
		case <-killAt:
			b.log.Printf("Claude Code is still running %v after SIGTERM; killing it", killGrace)
			_ = claude.Kill()
			return
		}
	}
}

// send hands v to the loop on ch unless stop is closed first.
func send[T any](ch chan<- T, stop <-chan struct{}, v T) bool {
	select {
	case ch <- v:
		return true
	case <-stop:
		return false
	}
}

// readLines calls line with each line of r that is not empty once trimmed of the white space
// around it, the last one included where r ends without a newline: the trimmed line, as a copy
// the callee owns. It reads until r ends or line reports the reader should stop; then end.
func readLines(r io.Reader, line func([]byte) bool, end func()) {
	defer end()
	reader := bufio.NewReaderSize(r, 64<<10)
	for {
		raw, err := reader.ReadBytes('\n')
		if trimmed := bytes.TrimSpace(raw); len(trimmed) > 0 && !line(trimmed) {
			return
		}
		if err != nil {
			return
		}
	}
}

func exitStatus(state *os.ProcessState) int {
	if status, ok := state.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		return 128 + int(status.Signal())
	}
	return state.ExitCode()
}

// fromDaemon answers one frame the shim forwarded: the three RPC commands the daemon sends a
// worker, and a refusal for any other request that names an id.
func (b *bridge) fromDaemon(line []byte) {
	frame, err := shimwire.Decode(line)
	if err != nil {
		b.log.Printf("ignoring a frame from the shim that is not one: %v", err)
		return
	}
	switch f := frame.(type) {
	case shimwire.NegotiateProtocol:
		b.respond(shimwire.Response{ID: f.ID, Command: shimwire.TypeNegotiateProtocol, Success: true})
	case shimwire.GetState:
		data, _ := json.Marshal(map[string]bool{"isStreaming": b.turn != ""})
		b.respond(shimwire.Response{ID: f.ID, Command: shimwire.TypeGetState, Success: true, Data: data})
	case shimwire.Prompt:
		if b.holdingStartup() {
			b.held = append(b.held, line)
			return
		}
		b.prompt(f)
	default:
		var request struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(line, &request)
		if request.ID == "" {
			b.log.Printf("ignoring a %s frame", frame.FrameType())
			return
		}
		b.respond(shimwire.Response{ID: request.ID, Command: frame.FrameType(), Success: false,
			Error: "the Claude Code bridge does not support " + frame.FrameType()})
	}
}

// prompt is the daemon's task. Between turns it starts one; during a turn, the bridge's own or one
// Claude Code started by itself, it is acknowledged and then refused busy, with the code Oh My Pi
// gives that refusal, so the daemon sends it again once the turn ends.
func (b *bridge) prompt(p shimwire.Prompt) {
	b.respond(shimwire.Response{ID: p.ID, Command: shimwire.TypePrompt, Success: true})
	if b.turn != "" {
		b.respond(shimwire.Response{ID: p.ID, Command: shimwire.TypePrompt, Success: false, Error: busyWords,
			Code: shimwire.CodeSessionBusy})
		return
	}
	b.beginRun(p.ID)
	b.step(p.Message, nil, uuid.NewString())
}

// deliver queues Envoy deliveries in arrival order. Startup holds deliveries.
// With no running turn or startup hold, and the oldest queued delivery sendable (sendable),
// sendQueued sends it and starts its turn.
// Otherwise result, releaseStartup and stop paths determine later steps, turns or withdrawal.
// The bridge acknowledges a delivery only when Claude Code takes it (echoed, or answerUnechoed
// where its step ended without its echo). A line of a person's Send a stop withdrew, before a
// restart or after one, is answered withdrawn and never queued (answeredWithdrawn), and so is a
// relay's notice of a Send whose line the bridge refused and that it withdrew or still holds
// (answeredNotice). A line of a frame a stop's withdrawal holds out of the queue until that stop's
// outcome (withholds) waits on that frame, as one of a frame queued or being recorded does: the
// stop either withdraws the frame, and the line with it, or gives the frame back to run once. Any
// other line whose client saw Claude Code's row of it (row_seen) is never queued either:
// answerSeen answers it. Nor is a line of a person's Send told that whether it arrived cannot be
// told, once evidence decided Claude Code did not take it (answeredUntold). A queued line of a
// person's Send whose client takes no receipts is reported held from then on (holdUnmarkedQueue).
// A line of a frame its client announced governs that frame's hold from its arrival on, whatever
// becomes of the announcement (lineCame).
//
// Once a snapshot of the transcript is loaded, a delivery with a native UUID is reconciled first:
// one the session's transcript records, or one of a UUID already waiting, is answered and never
// queued, and one of a UUID whose step ended without its echo joins the read that answers that one
// (answeredNatively). So is one of a UUID refused because no read of the transcript decided it,
// which is refused the same way until a read that covers the refused delivery succeeds, and for
// good where it was a person's Send the bridge never wrote (refuseUnread). An exact line, one that
// names a legacy UUID, is checked against the lines of that UUID there too, and where it claims
// the UUID, an unsent queued line of it is superseded (supersedeQueued). The
// transcript is read apart from the loop at the first such delivery, again rereadDelay after a
// read that failed while one waits, or at the next such delivery where that comes first, and
// after each step that ended without the echo of one (readNative). Until a read succeeds, each
// delivery with a UUID waits unread in its place in the queue, a delivery of a UUID already
// refused at a bound included, and each delivery behind one waits behind it (sendable). A read
// that fails refuses among them only those of a UUID already refused at a bound, the same way and
// unwritten, and decides none of the rest; reconciled answers them in order once a read succeeds.
// Each such delivery waits for it no longer than unreadBound from its arrival on the bridge's
// clock, whether reads fail or one never ends (expireQueue): at its bound a person's Send is
// refused codeTranscriptUnread, unwritten and never written afterwards, any other delivery is
// refused and kept to be written once where a read that succeeds finds no row of it, and a
// delivery with no UUID behind it goes on, while one with a UUID waits on, within its own bound.
// A line that names no legacy UUID waits so too where a queued exact line names its UUID as its
// legacy UUID, and the loaded snapshot decides it as it decides a line that comes later: a row of
// its own answers it taken, a line of its own queued ahead of the exact line has it refused as
// already waiting beside that line, and otherwise the exact line, which came first, has claimed its
// UUID, so it is superseded. An exact line refused at its bound before the snapshot loaded has
// claimed nothing, though: where it names no Dispatch message, the snapshot decides the line as
// though that exact line had never come (superseded), and where it is a person's Send, its legacy
// UUID stays refused with it, so the line is taken where a row of its own is and is otherwise
// refused as that Send was, never written (expireQueue).
// Past the bound of an attempt a restart's failed read left owed, that read holds the queue no
// more: a delivery the journal proves new is answered as a snapshot that holds none of the restored
// rows answers it, and any other waits with that attempt, out of the queue, for a read that
// succeeds (passRestart, heldWithOwed).
func (b *bridge) deliver(d delivery) {
	b.lineCame(d)
	if b.answeredWithdrawn(d) || b.answeredNotice(d) {
		return
	}
	if d.rowSeen {
		b.answerSeen(d)
		return
	}
	if b.recovered && b.answeredFromJournal(&d) {
		return
	}
	if d.derived {
		same := func(q delivery) bool { return q.id == d.id && q.uuid == d.uuid }
		if b.recordingUUID == d.uuid || slices.ContainsFunc(b.queue, same) || slices.ContainsFunc(b.taking, same) || b.withholds(d.uuid) {
			b.pending = append(b.pending, d)
			return
		}
	}
	if b.answeredUntold(d) {
		return
	}
	if b.heldWithOwed(d) {
		return
	}
	if d.uuid != "" {
		if b.native != nil {
			answered := b.answeredNatively(d, b.queue, false)
			if d.legacy != "" {
				b.supersedeQueued()
			}
			if answered {
				return
			}
		} else {
			d.readBound = b.cfg.clock().After(unreadBound)
			if b.reading == nil {
				b.readNative()
			}
		}
	}
	d.seq = b.arrivals
	b.arrivals++
	if now := b.cfg.clock().Now(); d.queuedAt.IsZero() || d.queuedAt.After(now) {
		d.queuedAt = now
	}
	if d.uuid != "" && b.journalDown && !b.holdUnrecorded(&d, b.journalErr) {
		return
	}
	b.queue = append(b.queue, d)
	if b.announceRehand(); !slices.ContainsFunc(b.queue, func(q delivery) bool { return q.seq == d.seq }) {
		return
	}
	b.holdUnmarkedQueue()
	switch {
	// A frame the bridge handed over as a step of its own that Claude Code never started is no
	// running turn: what a later delivery waits behind is input Claude Code has not decided.
	case b.framesHold():
		b.log.Printf("Envoy delivery %s waits behind an input Claude Code has not decided", d.id)
		b.holdBehind()
	case b.turn != "" || b.holdingStartup():
		b.log.Printf("Envoy delivery %s waits for the next step", d.id)
	case b.awaitsRehand():
		b.log.Printf("Envoy delivery %s waits behind a frame the bridge hands over again once its client acknowledges the frame's row", d.id)
	case b.awaitsHandoff() && b.sendableBeforeHandoff():
		b.askHandoff()
	case !b.sendable():
		b.log.Printf("Envoy delivery %s waits for the read of the native transcript", d.id)
	default:
		b.log.Printf("Envoy delivery %s starts a turn", d.id)
		b.sendQueued()
	}
}

// sendable is whether the oldest queued delivery can be Claude Code's next user message. One
// with a native UUID waits for the transcript's snapshot to load and for the read that loads the
// restored transcript (restoredLoaded, reconciled), whose record of how far it read the journal
// appends before any handover record of this start, until an attempt a restart's failed read left
// owed passes its bound (passRestart), and for a journal that records (journalWritable); every one
// waits while a stop whose turn has ended may still withdraw it
// (settling) or waits for the record of a withdrawal (withdrawing), while a frame's record is being
// made durable (recording), behind a frame Claude Code may still hold (framesHold), while its own
// held record is being made durable (saveBehind), while it is a frame given back whose row its
// client has not acknowledged (awaitsRehand), and while it is a Send whose client has not recorded
// its handoff (awaitsHandoff).
func (b *bridge) sendable() bool {
	return b.sendableBeforeHandoff() && !b.awaitsHandoff()
}

// sendableBeforeHandoff is whether nothing but its handoff record holds the oldest queued delivery
// back (sendable). Once an attempt the restart's failed read left owed has passed its bound
// (passRestart), one with a native UUID no longer waits for the read that loads the restored
// transcript: that bound starts only where the journal already holds an earlier start's record of
// such a read, which a hand-over of this start then follows (boundOwed).
func (b *bridge) sendableBeforeHandoff() bool {
	if len(b.queue) == 0 || b.recording || b.settlingHolds() || len(b.withdrawing) > 0 || b.framesHold() || b.queue[0].saving || b.awaitsRehand() {
		return false
	}
	return b.queue[0].uuid == "" || b.native != nil && (b.restoredLoaded || b.restartPassed()) && b.journalWritable() && b.recovered
}

// settlingHolds is whether a stop in settling may still withdraw the oldest queued delivery: one
// queued before that stop's step ended (turnStop.ended). A Send that came later is no part of what
// any stop took out, so it goes by the ordinary rules while a stop waits for a read of the
// transcript, which may keep failing: behind an undecided input until that input's bound.
func (b *bridge) settlingHolds() bool {
	return slices.ContainsFunc(b.settling, func(p *turnStop) bool { return b.queue[0].seq < p.ended })
}

// startQueued starts a turn with the oldest queued delivery where nothing holds it: no turn runs,
// startup is over, and the delivery can be sent (sendable). A seen delivery at the queue's head is
// announced, or held, first (announceRehand), each queued line is reported held for what it waits
// behind (holdBehind, holdUnmarkedQueue), and a Send at the head whose handoff its client has not
// recorded is asked for that record (askHandoff).
func (b *bridge) startQueued() {
	b.announceRehand()
	b.holdBehind()
	b.holdUnmarkedQueue()
	if b.turn == "" && !b.holdingStartup() {
		b.askHandoff()
		if b.sendable() {
			b.sendQueued()
		}
	}
}

// sendQueued sends the oldest queued delivery between turns (sendNext).
func (b *bridge) sendQueued() {
	b.sendNext(nil)
}

// sendNext sends the oldest queued delivery, which sendable allows, as the next user message: a
// step of the turn running, or else the first of a turn it begins. A frame with a native UUID is
// written only once its handover record is durable, the exact line among it; until then the loop
// reads none of Claude Code's output and starts nothing else (recording). Where the record cannot
// be written the frame is not handed over (holdUnrecorded), and orElse, or where none is given
// the end of the turn begun for it, ends the turn the frame would have been a step of. A native
// UUID it writes stays offered for the bridge's life, whatever later answers the delivery. The
// delivery's wait for the first read, if it had one, is over (readBound). A line of a Send a stop
// withdrew is answered withdrawn instead (answeredWithdrawn), so is a relay's notice of a Send the
// bridge withdrew or holds (answeredNotice), and a card of a Send whose attempt the bridge now
// holds is answered from that attempt (answeredAsCard): one queued before the first recovery, or
// while the Send's frame was being recorded, is never handed over. Where nothing sendable is left
// after such lines, orElse ends the turn running, if one is. A delivery whose uuid this Claude
// Code has read (seen) goes to it under its row (delivery.row), and waits at the queue's head until
// its client acknowledges that row (announceRehand). A line marked handoff_record waits there until
// its client records its handoff in Dispatch (askHandoff). A line of a person's Send whose client
// takes no receipts is held from its handover on, where nothing held it before (holdUnmarked).
func (b *bridge) sendNext(orElse func()) {
	for len(b.queue) > 0 && (b.answeredWithdrawn(b.queue[0]) || b.answeredNotice(b.queue[0]) || b.answeredAsCard(b.queue[0])) {
		b.queue[0] = delivery{}
		b.queue = b.queue[1:]
	}
	b.announceRehand()
	b.askHandoff()
	if !b.sendable() {
		if orElse != nil {
			orElse()
		}
		return
	}
	d := b.queue[0]
	b.queue[0] = delivery{}
	b.queue = b.queue[1:]
	d.readBound = nil
	delete(b.recordedHandoffs, JournalAttempt{ID: d.id, UUID: d.uuid})
	if b.turn == "" {
		b.beginRun("")
	}
	// A delivery with no native UUID of its own is written under a fresh one, which its echo,
	// lifecycle rows and result name (echoed).
	input := d.uuid
	if input == "" {
		input = uuid.NewString()
	}
	seen := b.seen(d)
	line, err := d.line, error(nil)
	switch {
	case line == nil:
		line, err = userLine(d.content, d.blocks, cmp.Or(d.row, input))
	case seen:
		line, err = rowLine(line, d.row)
	}
	if err != nil {
		b.log.Printf("could not write Envoy delivery %s to Claude Code: %v", d.id, err)
		d.respond(err)
		b.settleWaiting(d.uuid, func(w delivery) { w.respond(err) })
		b.endTurnWithout(orElse)
		return
	}
	if d.uuid == "" {
		b.handTo(d, line, input, nil)
		return
	}
	b.holdUnmarked(d)
	if seen {
		b.rehanding = nil
		b.log.Printf("Envoy delivery %s, a line of whose uuid Claude Code has read, is handed over again under row %s", d.id, d.row)
	}
	b.recording, b.recordingUUID = true, d.uuid
	records := []JournalRecord{b.handoverRecord(d, line)}
	// A frame answered frame_unrecorded is owed its settled line in place of an answer: the
	// owed mark goes in the handover's batch, durable before any take of it.
	if d.held && d.receipts && d.answer == nil {
		records = append(records, markRecord(JournalOwed, d))
	}
	op := &journalOp{records: records}
	b.recordingFrame = &recordedFrame{d: d, op: op, orElse: orElse}
	op.durable = func() {
		b.recording, b.recordingUUID, b.recordingFrame = false, "", nil
		b.handTo(d, line, input, op.release)
	}
	op.unwritable = func(err error) bool {
		// A stop withdrew the frame while its record was made (stopRecording).
		if op.abandoned {
			return false
		}
		b.recording, b.recordingUUID, b.recordingFrame = false, "", nil
		if errors.Is(err, ErrJournalUnconfirmed) {
			b.markFiled(d)
		}
		// A seen frame may have no answer left to refuse, so the bridge keeps it, with its
		// acknowledged row, until a record can be written.
		if seen {
			b.queue = slices.Insert(b.queue, 0, d)
		} else if held := d; b.holdUnrecorded(&held, err) {
			b.queue = slices.Insert(b.queue, 0, held)
		}
		b.endTurnWithout(orElse)
		return false
	}
	b.recordHandover(op)
}

// markFiled keeps that d's handover or held record reached the journal's local file with no
// durable answer (filed).
func (b *bridge) markFiled(d delivery) {
	if b.filed == nil {
		b.filed = make(map[JournalAttempt]struct{})
	}
	b.filed[JournalAttempt{ID: d.id, UUID: d.uuid}] = struct{}{}
}

// endTurnWithout ends the turn whose next frame was not handed over: with orElse where the turn
// had a step already, and otherwise as a turn that ran no step.
func (b *bridge) endTurnWithout(orElse func()) {
	if orElse != nil {
		orElse()
		return
	}
	b.endTurn(nil, false)
}

// handTo writes d's frame, line, to Claude Code as the step of the turn running, under the native
// UUID input, or d's row where it has one; written, where set, runs once the line's write ended. A
// Send refused unrecorded under d's wire id is so no more.
func (b *bridge) handTo(d delivery, line []byte, input string, written func()) {
	b.taking = append(b.taking, d)
	b.handOver(d)
	if b.wrote == nil {
		b.wrote = make(map[string]struct{})
	}
	b.wrote[cmp.Or(d.row, input)] = struct{}{}
	if d.uuid != "" {
		b.offered[d.uuid] = struct{}{}
		b.handedOver(d)
		if r, ok := b.refused[d.id]; ok && r.unrecorded && r.attempt.UUID == d.uuid {
			r.unrecorded = false
			b.refused[d.id] = r
		}
	}
	b.input = nativeStep{uuid: input, models: b.captureHolds.modelRequests()}
	b.toClaude.putThen(line, "", written)
}

// holdUnrecorded answers d, a frame no record holds, which is not handed over, and answers
// whether the bridge keeps it to hand over once a record can be written: a marked person's Send
// is refused frame_unrecorded, which tells its client the bridge could not record it, and is not
// kept, so it is written only once its client offers it again; its own attempt is reported held
// record_unsaved, and a stop withdraws it until a later offer of it is handed over (refused). A
// marked agent's message is answered frame_unrecorded and kept, owed no other answer; an unmarked
// line is kept with its request pending, the compatibility route of a client that knows no new
// code.
func (b *bridge) holdUnrecorded(d *delivery, err error) bool {
	why := recordUnrecorded("this frame before handing it to Claude Code", err)
	switch {
	case d.receipts && d.message != "":
		b.log.Printf("Envoy delivery %s is refused unwritten: %s", d.id, why)
		reason := why + "; it was not handed over"
		d.refuse(codeFrameUnrecorded, reason)
		b.settleWaiting(d.uuid, func(w delivery) {
			if w.receipts {
				w.refuse(codeFrameUnrecorded, reason)
				return
			}
			w.respond(errors.New(reason))
		})
		b.refusedLine(*d, true)
		b.hold(*d, HeldRecordUnsaved)
		return false
	case d.receipts:
		b.log.Printf("Envoy delivery %s is held unwritten: %s", d.id, why)
		d.refuse(codeFrameUnrecorded, why+"; the bridge keeps it and hands it over once it can record it")
		d.answer = nil
	default:
		b.log.Printf("Envoy delivery %s waits unwritten: %s", d.id, why)
	}
	d.held = true
	b.hold(*d, HeldRecordUnsaved)
	return true
}

// holdQueuedUnrecorded answers each frame that waits in the queue as the journal becomes
// unwritable as deliver answers one that comes while it is (holdUnrecorded). Such a frame came
// while the journal could still record, during an open tried again or behind a frame whose record
// was being made durable; none is handed over until a record can be written (sendable), so it
// would otherwise wait unanswered and unreported for the whole outage. A frame owed no answer, or
// held so already, is left as it is, and so is one the journal holds or is saving: a replay or a
// saved line (delivery.line); a line being saved behind undecided input (delivery.saving), held
// behind it, which stays pending where its save fails (saveBehind); and a line whose uuid this
// Claude Code has read, which only a durable handover writes (seen).
func (b *bridge) holdQueuedUnrecorded(err error) {
	kept := b.queue[:0]
	for _, d := range b.queue {
		if d.uuid == "" || d.answer == nil || d.held || d.saving || d.line != nil || b.seen(d) || b.holdUnrecorded(&d, err) {
			kept = append(kept, d)
		}
	}
	clear(b.queue[len(kept):])
	b.queue = kept
}

// saveBehind saves d, a queued line held behind input Claude Code has not decided (framesHold),
// whose client writes none of its later deliveries while d's line waits for its answer, so a Send
// behind d would never reach the bridge, and would show the person a delivery that never happened:
// a line marked take_receipts, and the line of claude-envoy 7.3.0 to 10.0.6 of a person's Send,
// with no mark and no UUID of its own. Once the journal holds d's exact frame durable
// (JournalHeld), and a marked line's undecided mark beside it, d's line is answered: a marked one
// codeUndecided, which its client holds with no refusal until the settled or refused line of d's
// take or refusal (Journal.Receipts), and an unmarked one refused plainly, which counts toward no
// give-up (refuseHeld). d keeps its place, owned: the bridge hands that frame over once nothing
// holds it back, or the next bridge does from the record (restoreHeld). While the journal does
// not record, d stays pending, and is saved once it records again.
func (b *bridge) saveBehind(d *delivery) {
	if d.answer == nil || d.saving || !b.journalWritable() || !d.receipts && (!d.derived || d.message == "") {
		return
	}
	line, err := userLine(d.content, d.blocks, d.uuid)
	if err != nil {
		return
	}
	id, uuid, seq, marked := d.id, d.uuid, d.seq, d.receipts
	records := []JournalRecord{{Kind: JournalHeld, ID: d.id, UUID: d.uuid, LegacyUUID: d.legacy, DispatchMessageID: d.message, Line: line, ReceiptRequired: marked, HandoffRecord: d.handoffRecord}}
	if marked {
		records = append(records, markRecord(JournalUndecided, *d))
	}
	d.saving = true
	b.record(&journalOp{records: records,
		durable: func() {
			q := b.savingAt(seq)
			if q == nil {
				return
			}
			q.saving, q.line = false, line
			if marked {
				b.log.Printf("Envoy delivery %s waits behind an input Claude Code has not decided, its frame saved: it is answered undecided, and the bridge hands that frame over itself", id)
				q.refuse(codeUndecided, "this delivery waits behind an earlier one whose arrival is not known yet; the bridge keeps it and hands it over once nothing holds it back, and this answer claims no take, no refusal and no write")
			} else {
				b.log.Printf("Envoy delivery %s waits behind an input Claude Code has not decided, its frame saved: its line is refused, and the bridge hands that frame over itself", id)
				b.refuseHeld(*q)
			}
			q.answer, q.owned = nil, true
			b.startQueued()
		},
		unwritable: func(err error) bool {
			if q := b.savingAt(seq); q != nil {
				q.saving = false
			}
			if errors.Is(err, ErrJournalUnconfirmed) {
				b.markFiled(delivery{id: id, uuid: uuid})
			}
			b.log.Printf("Envoy delivery %s stays pending behind an input Claude Code has not decided: its frame could not be saved: %v", id, err)
			return false
		}})
}

// savingAt is the delivery of arrival seq whose held record is being made durable, queued or
// held by a withdrawal that waits for its record, and nil where none is.
func (b *bridge) savingAt(seq uint64) *delivery {
	for i := range b.queue {
		if b.queue[i].seq == seq && b.queue[i].saving {
			return &b.queue[i]
		}
	}
	for _, w := range b.withdrawing {
		for i := range w.lines {
			if l := &w.lines[i]; l.d.seq == seq && l.d.saving {
				return &l.d
			}
		}
	}
	return nil
}

// beginRun marks a turn running and tells the daemon it began. prompt is the request id of the
// daemon's prompt that started it, and "" for a turn nothing of the daemon's did — an Envoy
// delivery's, or one Claude Code started by itself — which is why it is written rather than
// assumed to be clear already. The turn begins with no refusal against it: what the provider said
// about an earlier turn is not this turn's outcome.
func (b *bridge) beginRun(prompt string) {
	var id [16]byte
	_, _ = rand.Read(id[:]) // crypto/rand.Read always fills its buffer
	b.turn, b.promptRun, b.turnOwn, b.hasTurnOwn = hex.EncodeToString(id[:]), prompt, ownResult{}, false
	b.emit(shimwire.AgentStart{})
	b.publishTurn()
}

// step sends one user message of the turn running under the native identity input.
func (b *bridge) step(message string, blocks []json.RawMessage, input string) {
	b.input = nativeStep{uuid: input}
	b.writeUser(message, blocks, input)
}

func (b *bridge) stepping() bool { return b.input.uuid != "" }

// fromClaude acts on one stream-json line of Claude Code's.
func (b *bridge) fromClaude(line []byte) {
	var head struct {
		Type             string          `json:"type"`
		Subtype          string          `json:"subtype"`
		Message          json.RawMessage `json:"message"`
		IsReplay         bool            `json:"isReplay"`
		UUID             json.RawMessage `json:"uuid"`
		UserMessageUUID  json.RawMessage `json:"user_message_uuid"`
		UserMessageUUIDs json.RawMessage `json:"user_message_uuids"`
		NumTurns         json.RawMessage `json:"num_turns"`
		// ParentToolUseID names the tool call an assistant line of a subagent serves; a line of
		// the main conversation carries null ("Follow subagent messages" of Claude Code's headless
		// docs). A subagent can run on a model of its own, so its lines name no model of the worker.
		ParentToolUseID string   `json:"parent_tool_use_id"`
		RequestID       string   `json:"request_id"`
		IsError         bool     `json:"is_error"`
		Errors          []string `json:"errors"`
		CommandUUID     string   `json:"command_uuid"`
		State           string   `json:"state"`
		// TerminalReason is what a result says ended the turn: the prompt_result carries an
		// error only for the one value a provider failure takes, `api_error` (result). It is a
		// member of the result line itself, measured on the pinned Claude Code
		// (testdata/api-error-529.jsonl:5, testdata/refusal-turn.jsonl:5).
		TerminalReason string `json:"terminal_reason"`
		// APIErrorStatus is the HTTP status of the provider request a result failed on, read raw
		// because it is `null` on a result that did not fail
		// (testdata/background-turn.jsonl:12) and because a value of an unexpected shape must
		// cost the status alone: a result line the decode refused whole would be a turn whose
		// end the daemon never learns.
		APIErrorStatus json.RawMessage `json:"api_error_status"`
		// Model is what an init line names: the model the launch runs on (systemInit).
		Model string `json:"model"`
		// PromptSubmitOutcome is what a system notice says a UserPromptSubmit hook did with a
		// prompt (Claude Code 2.1.310 and 2.1.311: prompt_submit_outcome on the notice of a block).
		PromptSubmitOutcome struct {
			Kind       string `json:"kind"`
			PromptKept bool   `json:"prompt_kept"`
		} `json:"prompt_submit_outcome"`
		Response struct {
			RequestID string `json:"request_id"`
			Subtype   string `json:"subtype"`
			// Body is the answer's own response object, read raw: only a cancel's is read
			// (cancelAnswered), and an answer of another shape must cost nothing else of the line.
			Body json.RawMessage `json:"response"`
		} `json:"response"`
	}
	if err := json.Unmarshal(line, &head); err != nil {
		b.log.Printf("ignoring a line from Claude Code that is not JSON (%d bytes)", len(line))
		return
	}
	switch head.Type {
	case "assistant":
		b.assistant(head.Message, head.ParentToolUseID != "")
	case "user":
		// A user message Claude Code took from stdin comes back marked isReplay; the others are
		// its own, which the bridge does not read: tool results.
		if !head.IsReplay {
			break
		}
		uuid := b.lineUUID(decoded[string](head.UUID))
		if !b.echoTakes(uuid) {
			b.log.Printf("Claude Code echoed %s with no started state since the bridge wrote it, as it answers a line whose UUID it already read: the echo takes nothing", uuid)
			break
		}
		b.echoed(uuid, JournalEvidenceEcho)
	case "system":
		if head.Subtype == "init" {
			b.systemInit(head.Model, b.lineUUIDs(decoded[[]string](head.UserMessageUUIDs)))
		}
		if head.PromptSubmitOutcome.Kind == "blocked_by_hook" && !head.PromptSubmitOutcome.PromptKept {
			b.hookBlocked = true
		}
	case "command_lifecycle":
		b.commandLifecycle(b.lineUUID(head.CommandUUID), head.State)
	case "control_request":
		b.log.Printf("refusing Claude Code's control request %s: the bridge serves none", head.RequestID)
		b.writeClaude(map[string]any{"type": "control_response", "response": map[string]string{
			"subtype": "error", "request_id": head.RequestID, "error": "the Legion Claude Code bridge serves no control request"}})
	case "control_response":
		b.controlResponse(head.Response.RequestID, head.Response.Subtype, head.Response.Body)
	case "result":
		named := decoded[*[]string](head.UserMessageUUIDs)
		if named != nil {
			*named = b.lineUUIDs(*named)
		}
		inputs := readResultInputs(named, decoded[int](head.NumTurns), head.Errors)
		inputs.blocked = b.hookBlocked && head.Subtype == "success" && !head.IsError
		b.hookBlocked = false
		open := ""
		if b.result(resultLine{
			subtype:        head.Subtype,
			isError:        head.IsError,
			errors:         head.Errors,
			httpStatus:     decoded[int](head.APIErrorStatus),
			terminalReason: head.TerminalReason,
			inputs:         inputs,
			user:           b.lineUUID(decoded[string](head.UserMessageUUID)),
		}) {
			open = b.input.uuid
		}
		b.seal(inputs, open)
		b.observeTakenRows()
	}
}

// lineUUID is the UUID of the line that Claude Code's UUID row stands for: the attempt a row id of
// the bridge's own was handed over under (rowAttempts), and row itself otherwise. Every UUID of an
// input Claude Code reports goes through it before any lookup, so a frame handed over again under
// a row of its own is its attempt's frame in every list and map the bridge keys by the attempt.
func (b *bridge) lineUUID(row string) string {
	if uuid, ok := b.rowAttempts[row]; ok {
		return uuid
	}
	return row
}

// lineUUIDs is rows, each read as the line it stands for (lineUUID), in place.
func (b *bridge) lineUUIDs(rows []string) []string {
	for i, row := range rows {
		rows[i] = b.lineUUID(row)
	}
	return rows
}

// resultLine is what the bridge reads of one `result` line: what ended the step or the turn, and
// how. subtype and errors make the failure text the pane shows (the message_end's errorMessage).
// providerFailed reads isError, terminalReason and subtype to decide whether that end was a
// provider failure. For a provider failure ending a turn the daemon's prompt started, that text
// and httpStatus also fill the prompt_result's error (shimwire.PromptError). No other end fills
// that error (result). terminalReason also says whether a stop's interrupt ended the step
// (interrupted). inputs is what its user_message_uuids and num_turns say of the inputs of its
// turn, and user its user_message_uuid.
type resultLine struct {
	subtype        string
	isError        bool
	errors         []string
	httpStatus     int
	terminalReason string
	inputs         resultInputs
	user           string
}

// takes is the one rule that counts a result as Claude Code taking the step's input: a result of
// a turn that ran (num_turns above 0) whose user_message_uuids is exactly [uuid]. A result listing
// several inputs, or naming uuid only in user_message_uuid, does not count (resultEvidence).
func (res resultLine) takes(uuid string) bool {
	return uuid != "" && res.inputs.turns > 0 && len(res.inputs.named) == 1 && res.inputs.named[0] == uuid
}

// decoded is raw decoded as T, or T's zero value where raw is absent, null or of another type.
// Each identity and count field is decoded on its own, so an unexpected type costs that field,
// not the line's end.
func decoded[T any](raw json.RawMessage) T {
	var value T
	if json.Unmarshal(raw, &value) != nil {
		var zero T
		return zero
	}
	return value
}

// terminalAPIError and subtypeMaxTurns are the two members providerFailed reads, as Claude Code
// writes them: measured on 2.1.310, whose recordings these are, and the same in 2.1.311, the
// version both pins name, whose binary holds the same `terminal_reason` values. Measured, not
// guessed: every result the provider failed carries `terminal_reason` "api_error" — a 529's, a
// 429's, and a content filter's refusal, which is the one of the three that names no
// `api_error_status` (testdata/api-error-529.jsonl:5, testdata/api-error-429.jsonl:5,
// testdata/refusal-turn.jsonl:5).
const (
	terminalAPIError = "api_error"
	// subtypeMaxTurns is Claude Code's own end of a turn it ran out of turns in, which is no
	// provider failure: the provider took every request of that turn. No `result` line of the
	// Claude Code 2.1.310 refusal measurement carries this subtype, so what `terminal_reason` it
	// comes with is unmeasured, and it is excluded by name rather than by trusting a field
	// nothing has measured.
	subtypeMaxTurns = "error_max_turns"
)

// providerFailed is whether the provider failed the turn res ended, which is the one end the
// prompt_result carries an error for.
// A turn that ended any other way — Claude Code's own turn limit, a tool that failed — is a turn
// the daemon retires the task on, as a turn that ended well is. It is also what the turn's own
// outcome report carries (turnoutcome.go): a turn the agent worked to Claude Code's own cap, or
// one a tool failed in, is work the agent did, not a provider refusal, so its report is clean.
func providerFailed(res resultLine) bool {
	return res.isError && res.terminalReason == terminalAPIError && res.subtype != subtypeMaxTurns
}

// commandLifecycle opens and closes the slash command Claude Code is running for a mod of the
// plugin's ($.command.run): its `started` row opens the block the command writes on this same
// stream and owes that block's own `init` and `result`, and a row of that same command_uuid in
// any other state closes it and spends whichever of the two is still owed: `completed` where the
// command ran to its end (testdata/command-block.jsonl:8), `cancelled` where an interrupt ended
// it (testdata/interrupt-command.jsonl:6), and any other state alike. Nothing else of a row is
// read: a row of any state but `started` that names another command_uuid leaves the open block
// as it stands, and one that names none, or comes while no block is open, closes nothing. A
// `started` row while a block is open replaces it, owing the new block's lines. Nothing else
// closes a block: the bridge's own user message does not (writeUser), since the command runs on
// and writes its result whether or not Claude Code has read that message first, and a block
// whose closing row is lost costs the one init and the one result its `started` owes and no
// line after them.
//
// Claude Code also emits this lifecycle for a user input carrying its own UUID. Rows naming the
// open step's input (the daemon's prompt or a delivery) are attributed to that step, and an id
// the bridge wrote (offered) is such an input too, not a separate command: none of them opens or
// closes a command's block. The input's final row ends the step with the result of another turn
// held for it (nativeStep), unless the input was echoed. A turn that was still running when the
// step ended there goes on as one Claude Code started by itself, so its result is read inside a
// turn. Claude Code may start a delivery after another turn's result where it waited in its queue
// (evidence.go). That input's `started` row is no evidence that Claude Code took the input, and a
// stop may still withdraw the delivery. Claude Code 2.1.310 writes the row before the step's
// `init` (as fakeClaude plays it), and a stop can end a step after its `init` and before Claude
// Code checks its prompt, with no echo and no turn run
// (testdata/interrupt-before-prompt-check.jsonl). The echo says Claude Code took the input
// (echoed), where Claude Code writes lifecycle rows only once a started row of a delivery's frame
// came before it (echoTakes), and the native transcript says it was written (nativeWrites): the
// input's `started` row has it read for that row while the step is open (seekRow). The
// evidence rule reads each row of a delivery's frame first (frameLifecycle), so a final row that
// ends the step has already decided what it decides of the delivery.
func (b *bridge) commandLifecycle(command, state string) {
	reads := b.reads
	b.frameLifecycle(command, state)
	if command != "" && command == b.input.uuid {
		switch state {
		case "started":
			b.input.started = true
			b.seekRow()
		case "completed", "cancelled", "discarded", "refused":
			b.inputEnded(reads)
		}
		return
	}
	if _, input := b.offered[command]; state == "started" && input {
		return
	}
	switch {
	case state == "started":
		b.command, b.commandInit, b.commandResult = command, true, true
	case command == b.command && command != "":
		b.command, b.commandInit, b.commandResult = "", false, false
	default:
		return
	}
	// A frame queued behind the block waits on it (turnRuns): its bound stops, or starts at the
	// block's end.
	b.paceQueued()
}

// inputEnded reads the end of the open step's input: its final row, or its drop at a stop's cancel
// (endUnrunStep). An untaken input's step ends with the result of another turn held for it, and
// otherwise with the next result, whatever it names (anotherTurns). reads is the count of reads of
// the transcript when the end was read (readStepUndecided).
func (b *bridge) inputEnded(reads uint64) {
	b.input.ended = true
	if !b.input.hasDeferred || b.input.taken {
		return
	}
	running := b.foreignTurn
	b.finishStep(b.input.deferred, true, reads)
	if running && b.turn == "" {
		b.log.Printf("Claude Code's turn of its own runs on after the step it ended")
		b.beginRun("")
	}
}

// systemInit acts on an `init` line of Claude Code's, which it writes for a step of a turn, for a
// turn it starts by itself, during startup and inside a command's block. The init a command's
// `started` owes is that command's, which starts no turn: no prompt and no delivery asked for it,
// and a turn reported for it would be one the daemon never sees end. Once that one init is spent,
// the next is handled as any other again, so a `started` whose closing row was lost leaves every
// turn after it reported. An init during startup (holdingStartup: the seeding, or the wait for a
// resumed session's initialize answer) starts no turn either. During a turn already begun the
// init is that turn's: in a turn of the bridge's own, the bridge set that state when it wrote the
// user message, before this line came back. Otherwise it begins a turn Claude Code started by
// itself when a background task it had left running finished, a turn no step of the bridge's is
// open in, and the daemon is told of it as it is told of any other, so the background result is
// read inside a turn rather than after one the daemon thinks has ended.
//
// users is the inputs the init names (user_message_uuids). An init that names the open step's
// input, or names none once that input started, is that step's; any other init during the step
// is a turn of another input or of Claude Code's own (foreignTurn), which runs ahead of the step's
// frame (ownTurnStarts).
//
// model is the model the line names, which is the model the launch runs on. The first init that
// names one, other than `<synthetic>`, tells the shim the launch's set model, once. A command's
// init counts too, since it names the launch's model.
func (b *bridge) systemInit(model string, users []string) {
	if !b.setModelNamed && model != "" && model != shimwire.SyntheticModel {
		b.setModelNamed = true
		b.emit(shimwire.LegionSetModel{Provider: "anthropic", ID: model})
	}
	if b.commandInit && !slices.Contains(users, b.input.uuid) {
		b.commandInit = false
		b.log.Printf("ignoring the init of the command Claude Code is running")
		return
	}
	own := b.stepping() && (slices.Contains(users, b.input.uuid) || b.input.started && len(users) == 0)
	if !own {
		b.ownTurnStarts()
	}
	switch {
	case own:
		b.input.initialized = true
		b.input.started = true
		if p := b.pendingStop; p != nil && p.retry {
			p.retry = false
			b.interrupt()
		}
	case b.stepping():
		b.foreignTurn = true
	}
	if b.turn != "" || b.holdingStartup() {
		return
	}
	b.log.Printf("Claude Code started a turn of its own")
	b.beginRun("")
}

// contentBlock is one block of a stream-json message's content.
type contentBlock struct {
	Type  string          `json:"type"`
	ID    string          `json:"id"`
	Text  string          `json:"text"`
	Name  string          `json:"name"`
	Input json.RawMessage `json:"input"`
}

func blocksOf(message json.RawMessage) []contentBlock {
	var m struct {
		Content []contentBlock `json:"content"`
	}
	_ = json.Unmarshal(message, &m)
	return m.Content
}

// assistant shows each tool call of the message on the pane through the shim, and names the model
// that wrote the message as Oh My Pi's message_end does (message.provider and message.model), which
// is what the daemon records as the model that served a step. A message no model wrote names none:
// Claude Code marks its own answer to a provider's refusal `<synthetic>`
// (testdata/api-error-429.jsonl:4). A subagent's message names none either: the subagent runs
// beside the worker's conversation, possibly on another model, and the step's model is the
// worker's. Nothing else of the message is read: the phase machine runs in the pane's `legion` MCP
// server, driven by Claude Code's own hooks, and the bridge is transport.
//
// Claude Code writes one assistant line for each content block of a response, and each line has
// the response's id. testdata/background-turn.jsonl holds three responses in seven lines. So the
// shim is told of each response once, at its first line. A line with no id is a response of its
// own.
func (b *bridge) assistant(message json.RawMessage, subagent bool) {
	// One decode for both: an error leaves what did decode, as blocksOf's does, so the model a
	// message names is read even where its content is not a list of blocks.
	var m struct {
		Content []contentBlock `json:"content"`
		Model   string         `json:"model"`
		ID      string         `json:"id"`
	}
	_ = json.Unmarshal(message, &m)
	for _, block := range m.Content {
		if block.Type != "tool_use" {
			continue
		}
		args := block.Input
		if len(args) == 0 {
			args = json.RawMessage("{}")
		}
		b.emitRaw(map[string]any{"type": "tool_execution_start", "toolName": block.Name, "args": args})
	}
	if subagent {
		return
	}
	again := m.ID != "" && m.ID == b.lastResponse
	b.lastResponse = m.ID
	if !again && m.Model != "" && m.Model != shimwire.SyntheticModel {
		b.emitRaw(map[string]any{"type": "message_end", "message": map[string]any{
			"role": "assistant", "provider": "anthropic", "model": m.Model}})
	}
}

// echoed answers with nil the delivery whose native UUID an echo carries or a result takes
// (resultLine.takes), evidence saying which: its own UUID, or, for a delivery with none of its own,
// the fresh one its step wrote it under (sendNext). Identity survives hook text rewrites. The
// bridge's own user messages (the daemon's prompt, the seed) are no delivery sent, so their echoes
// answer none; the echo of the step's input marks it started and taken (nativeStep). A delivery
// taken while a stop is pending gets the recovery record of its row once the next result is read
// (takenDuringStop), and so does one its row took while its step was open (takeSought) whose echo
// comes while one is; that echo or result is evidence of its take apart from its row
// (provesRowTake).
func (b *bridge) echoed(uuid, evidence string) {
	if uuid == "" {
		return
	}
	if uuid == b.input.uuid {
		b.input.started, b.input.taken = true, true
	}
	for _, ds := range [][]delivery{b.taking, b.unechoed, b.pending, b.undecided} {
		if i := slices.IndexFunc(ds, func(d delivery) bool { return d.uuid == uuid }); i >= 0 {
			b.takenDuringStop(ds[i])
			b.decideTaken(uuid, evidence)
			return
		}
	}
	if d := b.input.rowTaken; d.uuid == uuid {
		b.input.rowTaken = delivery{}
		b.takenDuringStop(d)
		b.provesRowTake(d, evidence)
		return
	}
	for i, d := range b.taking {
		if d.uuid == "" && uuid == b.input.uuid {
			d.respond(nil)
			b.taking = slices.Delete(b.taking, i, i+1)
			return
		}
	}
}

// answerAll answers each of deliveries with err.
func answerAll(deliveries []delivery, err error) {
	for _, d := range deliveries {
		d.respond(err)
	}
}

// result ends a step, or the turn Claude Code started by itself. The seed's ends the seeding.
// With no stop pending, a queued Envoy delivery continues a turn the bridge stepped as its next
// step. With none queued, the turn ends. With a stop pending, the turn ends and the stop may
// withdraw captured person deliveries (withdrawForStop).
//
// Remaining accepted deliveries belong to a later turn. The oldest eligible one can start it
// and others can become its steps. A self-started turn ends at its result, with no step of the
// bridge's open in it.
//
// A delivery the step sent that Claude Code ended it without echoing was taken only where Claude
// Code wrote it to its transcript: Claude Code 2.1.310 and 2.1.311 write a user message that
// holds `<local-command-stdout>`, `<local-command-stderr>`, `<bash-stdout>` or `<bash-stderr>`
// to the transcript but echo none of it. So one with a native UUID waits for a read of the
// transcript that starts after this result, which answers it, and one with none is answered not
// taken (awaitUnechoed). The step ends here whatever the read finds. The result a command's
// `started` owes is that command's (commandLifecycle), and ends neither the step nor the turn:
// the command answered no user message of the bridge's, and the turn it was run in, if any, runs
// on. A result naming the step's input belongs to that step even while that command still owes a
// result; any other result first spends what the command owes. The seed's own result is read
// before that: the seed goes out before Claude Code can run a command of anyone's, and nothing but
// it releases the prompts the seeding holds.
//
// A result of another turn does not end the input's step: anotherTurnsResult reports it and holds
// it for the step (nativeStep), which then ends at its own result or its input's final row. Every
// result is first read for what it says of each frame the evidence rule holds (resultEvidence), so
// another turn's result decides no delivery taken or not taken: it can only leave a frame whose
// final state came undecided.
//
// The turn's outcome is the outcome of its newest own step (turnOwn), reported when the turn ends
// with the bridge's own sequence (turnoutcome.go): a step the provider failed is the turn
// refused, and a step that ran clears what an earlier failed one left, since the provider
// answered after all.
//
// When this result is read, a queued delivery continues a turn the bridge stepped if no stop
// is pending. A refusal before that delivery is not yet the turn's outcome. Otherwise this
// result ends the turn and reports its outcome. A pending stop may withdraw captured person
// deliveries.
//
// Remaining accepted deliveries belong to a later turn. The oldest eligible one can start it
// and others can become its steps. A self-started turn ends at its result.
//
// A delivery the loop has not taken cannot change an outcome already reported. This includes
// one in flight: written to the inbox but not yet taken from the loop's channel. If accepted,
// it belongs to a later turn and need not start that turn. It may join a turn a prompt already
// began. If a self-started init arrived first, the delivery waits for that turn's result.
//
// The bridge reports the turn it ended rather than waiting for in-flight input.
// Such a wait would hold every refused turn open for as long as the inbox might still speak.
// The daemon's count of refusals is of turns that ended.
// A delivery that waits for the native transcript's read (sendable) does not hold the outcome
// either, for the same reason: the read decides whether it is a turn at all.
//
// A stop of the turn is settled at its step's end (settleStop), with what the result that ended
// the step says of it; another turn's result settles none. Where what it withdraws waits for that
// read (awaitsTranscript), the turn's end is still told at once, and the stop is settled once the
// read ends (reconciled). So is a stop whose step this result ended without the echo of a
// delivery with a native UUID: that delivery is taken where the loaded snapshot records it once a
// read of the transcript that starts after this result has ended, and otherwise the stop withdraws
// it, answers it not taken or leaves it undecided (unfound), once such a read has succeeded, so
// the stop waits for such a read (readFrom), which starts here unless one is under way, and, where
// reads fail, for one that succeeds or for its bound. A delivery this result shows Claude Code
// dropped unrun at its prompt check (droppedAtCheck) needs no read: absence of its row proves
// nothing while Claude Code runs, but that result does, so the stop settles it on the result,
// withdrawing a person's Send and naming it once the withdrawal is durable (settleStop). A stop
// settled from this result while it was held (settleHeld) only ends the turn here: its answer, and
// its withdrawals, came then.
//
// The turn's end also carries a prompt_result when a prompt of the daemon's ran in it (an unrun
// one is refused busy, finishStep), and that frame says whether the provider failed the turn
// (providerFailed). A result that ends a step and not the turn says nothing — the turn runs on —
// so a turn of several steps is answered once, when it ends (endTurn); another turn's result
// that ended a step was already reported as that turn's. A command's result ends neither, so it
// carries no prompt_result. It answers whether res was another turn's result, which left the step
// open (seal).
func (b *bridge) result(res resultLine) (another bool) {
	if b.seeding {
		b.seeding = false
		if res.isError {
			b.log.Printf("the session's seed failed (%s: %s); the claim registers no transcript until one is written", res.subtype, strings.Join(res.errors, "; "))
		} else {
			b.log.Printf("seeded session %s as %q", b.cfg.SessionID, b.cfg.Title)
		}
		b.releaseStartup()
		return false
	}
	if b.commandResult && !b.namesInput(res.user, res.inputs.named) {
		b.commandResult = false
		b.log.Printf("ignoring the %s result of the command Claude Code is running", res.subtype)
		return false
	}
	reads := b.reads
	b.resultEvidence(res.inputs)
	if b.turn == "" {
		b.log.Printf("ignoring a %s result outside any turn", res.subtype)
		return false
	}
	if b.anotherTurns(res.user, res.inputs.named) {
		b.anotherTurnsResult(res)
		return true
	}
	if res.takes(b.input.uuid) {
		b.echoed(b.input.uuid, JournalEvidenceResult)
	}
	b.finishStep(res, false, reads)
	return false
}

// namesInput is whether a line naming user (user_message_uuid) and users (user_message_uuids)
// names the open step's input.
func (b *bridge) namesInput(user string, users []string) bool {
	return b.input.uuid != "" && (user == b.input.uuid || slices.Contains(users, b.input.uuid))
}

// anotherTurns is whether a result naming user and users is another turn's while the step is
// open: it names other inputs and not the step's, or names none before the input started. A hook
// may remove an input before any echo; once its final row has come (nativeStep.ended), the next
// result ends the step whatever it names. A Claude Code that predates command_lifecycle rows
// (writesLifecycle) never reports its input started, so a result of its that names no input is the
// step's own.
func (b *bridge) anotherTurns(user string, users []string) bool {
	if !b.stepping() || b.namesInput(user, users) || b.input.ended {
		return false
	}
	if user != "" || len(users) > 0 {
		return true
	}
	writes, known := writesLifecycle(b.claudeVersion)
	return !b.input.started && (writes || !known)
}

// endUndecidedStep ends the open step of input, a frame its bound has just left undecided with no
// state reported (expireFrame), where Claude Code's version is unknown and it has reported no
// lifecycle state of any frame: such a Claude Code may never write the row or the named result
// that ends the step (anotherTurns), and the turn would never end. The step ends as at its input's
// final row, with the result of another turn held for it, if any; the frame stays undecided, and
// later frames wait behind it (framesHold).
func (b *bridge) endUndecidedStep(input string) {
	if input != b.input.uuid || b.lifecycleSeen {
		return
	}
	if _, known := writesLifecycle(b.claudeVersion); known {
		return
	}
	b.log.Printf("the step of Envoy frame %s ends undecided: Claude Code's version is unknown and it reported no state of any input", input)
	b.finishStep(b.input.deferred, true, b.reads)
}

// anotherTurnsResult reports the turn res ended, another input's or one Claude Code started by
// itself, shows its end on the pane (aborted when a Stop is pending, else its failure), and holds
// the first such result for the step (nativeStep). No turn of Claude Code's own runs ahead of the
// step's frames any more (ownTurnEnds).
func (b *bridge) anotherTurnsResult(res resultLine) {
	b.log.Printf("another turn's result subtype=%s user=%q users=%q errors=%q; native input %s waits", res.subtype, res.user, res.inputs.named, res.errors, b.input.uuid)
	refusal := ""
	if b.pendingStop != nil && res.interrupted() {
		b.emitRaw(map[string]any{"type": "message_end", "message": map[string]any{
			"role": "assistant", "stopReason": "aborted"}})
	} else if res.isError {
		_, refusal = b.showFailure(res)
	}
	// The turn's own newest result came before this one, so its report is numbered first
	// (turnReports.reserve): a clean step that ended before another turn's failure must not end
	// the run that failure is part of.
	if b.hasTurnOwn && b.turnOwn.sequence == 0 {
		b.turnOwn.sequence = b.reports.reserve()
	}
	b.reports.turnEnded(0, refusal, res.httpStatus, false)
	b.foreignTurn = false
	if !b.input.hasDeferred {
		b.input.deferred, b.input.hasDeferred = res, true
	}
	b.ownTurnEnds()
	// A stop that already waits no more for its cancels' answers settles now, as at their lapse.
	if p := b.pendingStop; p != nil && p.cancelsLapsed && b.stoppedAnotherTurn(p) {
		b.settleStoppedAnotherTurn(p)
	}
}

// showFailure puts a failed result on the pane as Oh My Pi reports a failed step, the assistant
// message that ends it with stopReason "error", and logs it. It returns the failure's words, and
// the same words as refusal where the provider failed the turn (providerFailed): what the turn's
// report carries. The daemon reads neither the frame nor the log; it counts the report.
func (b *bridge) showFailure(res resultLine) (failure, refusal string) {
	failure = "Claude Code: " + res.subtype + " " + strings.Join(res.errors, "; ")
	if providerFailed(res) {
		refusal = failure
		b.log.Printf("the turn failed: %s", failure)
	} else {
		b.log.Printf("the turn failed, for a reason that is not the provider failing it, so it counts toward no run of refusals: %s", failure)
	}
	b.emitRaw(map[string]any{"type": "message_end", "message": map[string]any{
		"role": "assistant", "stopReason": "error", "errorMessage": failure}})
	return failure, refusal
}

// finishStep ends the step with res. reported says res is another turn's result whose turn
// anotherTurnsResult already showed and reported, so neither is repeated here and res does not
// replace turnOwn, from which the turn's end is reported. reads is the count of reads of the
// transcript when res, or the input's final row that ends the step with it, was read
// (readStepUndecided).
func (b *bridge) finishStep(res resultLine, reported bool, reads uint64) {
	stepped := b.stepping()
	b.clearStep()
	b.foreignTurn = false
	// Each delivery the step ended unechoed waits for a read of the transcript from here, and its
	// bound starts now, whether the stop holds it or unechoed does. A frame the evidence rule
	// takes (stepEnded) is no stop's: a stop is no evidence of whether Claude Code took it, so it
	// waits for evidence as any frame whose step ended does, and the stop neither withdraws it nor
	// answers it not taken.
	b.boundReads(b.taking)
	var legacy []delivery
	for _, d := range b.taking {
		if b.ruled(d) {
			b.awaitUnechoed(d)
		} else {
			legacy = append(legacy, d)
		}
	}
	p := b.pendingStop
	b.pendingStop = nil
	aborted := p != nil && res.interrupted()
	settle := p
	if p != nil && p.held {
		settle = nil
	}
	if settle != nil {
		settle.aborted, settle.stepped, settle.ended, settle.taking = aborted, stepped, b.arrivals, legacy
		if slices.ContainsFunc(settle.taking, func(d delivery) bool { return d.uuid != "" && !res.inputs.droppedAtCheck(d.uuid) }) {
			settle.readFrom = b.reads + 1
		}
	} else {
		for _, d := range legacy {
			b.awaitUnechoed(d)
		}
	}
	b.readStepUndecided(reads)
	b.taking = nil
	if !reported {
		own := ownResult{res: res}
		if aborted {
			b.emitRaw(map[string]any{"type": "message_end", "message": map[string]any{
				"role": "assistant", "stopReason": "aborted"}})
		} else if res.isError {
			own.failure, own.refusal = b.showFailure(res)
		}
		b.turnOwn, b.hasTurnOwn = own, true
	}
	if b.promptRun != "" && !b.hasTurnOwn {
		// The prompt ran no step of its own. Refuse it busy before continuing with any queued
		// Send or emitting agent_end (which clears stream.Conn's acknowledged prompt), so no
		// later Send completes this task and the daemon sends it again once the turn ends.
		b.respond(shimwire.Response{ID: b.promptRun, Command: shimwire.TypePrompt, Success: false, Error: busyWords,
			Code: shimwire.CodeSessionBusy})
		b.promptRun = ""
	}
	if p == nil && stepped && b.sendable() {
		b.sendNext(func() { b.endTurn(nil, false) })
		return
	}
	b.endTurn(settle, aborted)
}

// endTurn ends the turn running, settling p, the stop of its last step, where one is pending.
// aborted is that stop's interrupt having ended the step, which answers the daemon's prompt
// aborted. The turn is reported from its newest own result (turnOwn); a turn that has none ran no
// step of its own and is reported to no one.
func (b *bridge) endTurn(p *turnStop, aborted bool) {
	own, ran := b.turnOwn, b.hasTurnOwn
	b.turnOwn, b.hasTurnOwn = ownResult{}, false
	b.emit(shimwire.AgentEnd{})
	// The turn is the daemon's prompt's while promptRun names it, which the prompt_result below
	// says to the daemon; a turn with none ran no prompt of the daemon's, and its report alone is
	// what the daemon judges it by (turnReports).
	var sequence uint64
	if ran {
		sequence = b.reports.turnEnded(own.sequence, own.refusal, own.res.httpStatus, b.promptRun != "")
	}
	if prompt := b.promptRun; prompt != "" {
		b.promptRun = ""
		// The turn that ran the daemon's prompt is over, and this is what says it was that
		// prompt's: an agent_end names no prompt, and a turn Claude Code started by itself
		// when a background task finished ends with one just like it.
		//
		// A turn the provider failed says so here as Oh My Pi does, in the frame's error
		// object: a prompt_result without one is a turn that ended, which the daemon retires
		// the task on. Only a provider failure carries one (providerFailed). The daemon
		// classifies the error this frame carries (supervise's providerErrored): where the
		// error can clear, the daemon keeps the task and sends it to the same session again
		// after a wait, and where it cannot, the claim fails, so not every error here is sent
		// again. A turn Claude Code's own limit ended, or one a tool failed in, is work the
		// agent did and no provider's fault, so it carries no error, and the daemon counts
		// neither as a provider-error turn. The message is Claude Code's own words, the same
		// the message_end above carries, and the status is the one Claude Code named in
		// api_error_status, zero when it named none — a content filter's refusal names none
		// (testdata/refusal-turn.jsonl:5). Retryable stays false: the daemon decides from
		// the status alone (supervise's classifyProviderError).
		//
		// The prompt ran (an unrun one was refused busy, finishStep). A Stop that ends the turn on
		// a held interrupted result answers it aborted whatever its own steps answered (aborted is
		// read from the result that ended the last step); otherwise its newest own step answers it.
		status := shimwire.PromptStatusCompleted
		if aborted || own.res.interrupted() {
			status = "aborted"
		} else if own.res.isError {
			status = "error"
		}
		result := shimwire.PromptResult{ID: prompt, AgentInvoked: true, Status: status, TurnSequence: sequence}
		if !aborted && providerFailed(own.res) {
			result.Error = &shimwire.PromptError{Message: own.failure, HTTPStatus: own.res.httpStatus}
		}
		b.emit(result)
	}
	if p != nil {
		b.settleOrWait(p)
	}
	b.turn = ""
	b.publishTurn()
	b.startQueued()
}

// writeUser sends text to Claude Code as one user message: blocks as its content where a delivery
// carried them — Claude Code's own content blocks, written as they came and read by no one here —
// and the one text block of text where it did not. It writes uuid, which replay echoes, command
// lifecycle rows and result membership name, so none of them is matched by text. The seed passes
// no uuid, keeping its lifecycle outside turn and step bookkeeping.
//
// A user message of the bridge's own closes no command's block: the command runs on, and writes
// its own result whether or not Claude Code has read this message first. Closing it here would
// leave that result ending this message's step — the delivery the step carried answered
// errNotTaken and sent to the agent a second time, a prompt answered with its prompt_result
// before its turn had run — and a person's `/compact` runs for 6 to 29 s, long enough for a
// delivery or the daemon's prompt to arrive inside the block. A block is closed by a row of its
// own command_uuid in any state but `started` (commandLifecycle).
func (b *bridge) writeUser(text string, blocks []json.RawMessage, uuid string) {
	line, err := userLine(text, blocks, uuid)
	if err != nil {
		b.log.Printf("could not write to Claude Code: %v", err)
		return
	}
	b.toClaude.put(line, "")
}

// userLine is the stream-json line of a user message (writeUser), its newline included: the bytes
// a handover record holds and a restart writes again exactly.
func userLine(text string, blocks []json.RawMessage, uuid string) ([]byte, error) {
	content := any([]map[string]string{{"type": "text", "text": text}})
	if len(blocks) > 0 {
		content = blocks
	}
	frame := map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": content}}
	if uuid != "" {
		frame["uuid"] = uuid
	}
	line, err := json.Marshal(frame)
	if err != nil {
		return nil, err
	}
	return append(line, '\n'), nil
}

// rowLine is line, the exact frame of a user message (userLine, a handover or held record's), under
// the row id row in place of its uuid, every other member as it was: a frame given back whose own
// line the delivery holds (delivery.line), as one a restart restored or Claude Code dropped while
// its Send was answered transcript_unread, goes to Claude Code again under its row (rehand).
func rowLine(line []byte, row string) ([]byte, error) {
	var frame map[string]json.RawMessage
	if err := json.Unmarshal(line, &frame); err != nil {
		return nil, err
	}
	id, err := json.Marshal(row)
	if err != nil {
		return nil, err
	}
	frame["uuid"] = id
	rowed, err := json.Marshal(frame)
	if err != nil {
		return nil, err
	}
	return append(rowed, '\n'), nil
}

// writeClaude queues v for Claude Code as one stream-json line.
func (b *bridge) writeClaude(v any) {
	line, err := json.Marshal(v)
	if err != nil {
		b.log.Printf("could not write to Claude Code: %v", err)
		return
	}
	b.toClaude.put(append(line, '\n'), "")
}

func (b *bridge) respond(r shimwire.Response) { b.emit(r) }

// emit keeps the ordinary small-frame path and chunks a larger logical frame using the shim's
// existing wire protocol. Large native errors must not disappear at the plain-frame limit.
func (b *bridge) emit(f shimwire.Frame) {
	if err := b.frames.WriteFrame(f); err != nil {
		if errors.Is(err, shimwire.ErrLineTooLong) {
			line, encodeErr := json.Marshal(f)
			if encodeErr == nil {
				b.emitChunks(line, f.FrameType())
				return
			}
			err = encodeErr
		}
		b.log.Printf("could not write a %s frame to the shim: %v", f.FrameType(), err)
		return
	}
	b.toShim.put(b.encoded.take(), f.FrameType())
}

// emitRaw preserves tool arguments and error text beyond the plain-frame limit as well.
func (b *bridge) emitRaw(v map[string]any) {
	line, err := json.Marshal(v)
	if err == nil {
		err = b.frames.WriteLine(line)
	}
	switch {
	case err == nil:
		b.toShim.put(b.encoded.take(), "")
	case errors.Is(err, shimwire.ErrLineTooLong):
		b.emitChunks(line, "")
	default:
		b.log.Printf("could not write to the shim: %v", err)
	}
}

func (b *bridge) emitChunks(line []byte, kind string) {
	b.outputChunkSeq++
	chunks, err := shimwire.SplitChunks(fmt.Sprintf("claude-output-%d", b.outputChunkSeq), line)
	if err != nil {
		b.failOutput(fmt.Errorf("chunk native %s frame for the shim: %w", kind, err))
		return
	}
	for _, chunk := range chunks {
		if err := b.frames.WriteFrame(chunk); err != nil {
			b.failOutput(fmt.Errorf("write native %s chunk for the shim: %w", kind, err))
			return
		}
		b.toShim.put(b.encoded.take(), kind)
	}
}

// lineCopy is where frames writes each line it encodes: a copy of the line, which take hands over
// for the shim's queue to own.
type lineCopy struct{ line []byte }

func (c *lineCopy) Write(p []byte) (int, error) {
	c.line = bytes.Clone(p)
	return len(p), nil
}

func (c *lineCopy) take() []byte {
	line := c.line
	c.line = nil
	return line
}
