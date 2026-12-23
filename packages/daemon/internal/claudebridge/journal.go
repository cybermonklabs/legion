package claudebridge

// The journal is the bridge's durable record of each frame it hands to Claude Code and of what
// it decided about it, read again by the next bridge of the session. It is one file,
// claudelaunch.JournalPath, created 0600 in a 0700 directory, of one JSON object per line:
// {"seq":<n>,"kind":"<kind>","at":"<RFC 3339>", ...}, the fields of JournalRecord. seq rises by
// one for each record appended, and a rewrite keeps each record it keeps byte for byte, under its
// seq: the store refuses a line whose seq it holds with other bytes (JournalSink.Replace). A
// rewrite that drops the newest record adds a checkpoint record,
// {"seq":<n>,"kind":"checkpoint","at":"<RFC 3339>"}, at the next seq, unless it adds a newer line
// of its own (Journal.withDropped). The checkpoint stays while it is the newest line, so no seq the
// file or the store ever took is used again. The file and the store hold one checkpoint at most.
//
// OpenJournal reads the file and, given a JournalSink, the store's copy, and keeps each record
// either holds: a missing file, or an older copy of it, comes back from the store. It sends the
// store any record the file holds past the store's last, then rewrites the file. A final line
// that is not whole, a kill mid-append, is skipped; a damaged line before a whole record fails the
// open.
//
// Append returns once its records are durable: written and synced to the file, then appended to
// the store. Records appended while a batch is being synced go in the next batch, one sync and
// one store append each. The journal sets each record's seq and at. An append that fails returns
// one of two errors:
//
//   - ErrJournalNotWritten: the records are in neither the file nor the store. Appending them
//     again is the retry. Every Append returns it while the journal's directory is not synced
//     since a rewrite renamed its file, as below.
//   - ErrJournalUnconfirmed: the records are in the file, and the store answered an error, so it
//     may hold them or not. The journal sends that same batch again, before any later record, at
//     the next Append or Flush; once one of them returns nil, the records are durable. Until
//     then, every Append returns ErrJournalNotWritten.
//
// The journal rewrites itself on OpenJournal and after every 256 appends, with
// JournalOptions.Holds, the latter after the read JournalOptions.Read makes of the transcript and
// once the record JournalOptions.Mark gives of how far that read went is durable, and Rewrite
// rewrites it now with another predicate. A rewrite keeps every record of an unsettled
// delivery whole, its handover records with their exact stdin line among them, and every output,
// sealed and failed_write record that names one. Of the response records it keeps, for each
// handover of an unsettled delivery, the first model answer's one of the capture that handover
// names after it, and drops the rest, every auxiliary answer's among them; it keeps each
// capture_start that the handover of an unsettled delivery names, and the newest capture_start,
// whose capture may still be running and hand over later. A
// delivery is settled for good when a read of the transcript that succeeded found its row and a
// sync of the transcript has made that row durable (the predicate answers true), a decided record
// says taken with row_found (the take's own row, which the restart's read found, was durable by
// then), a refused record of a handoff record Dispatch refused (handoff_refused) follows its newest
// handover or saved frame, or a withdrawn record that is not provisional names its message. A take
// settles nothing, even in a sealed turn, since Claude Code can drop a transcript append that
// fails: the journal keeps it taken but not yet saved until its row is found. Nor does a decided
// take without row_found, which a restart recorded with the turn incomplete, with only a
// descendant of the take found, or before a sync covered its row: its handover and output records
// stay until a read finds and a sync covers that row, or for the next restart to judge. An owed
// record settles nothing. An
// observed_row record stays until a read
// finds, and a sync covers, the row it names, or a row the repair wrote for it, and while a
// repair_owed record names it with no repair_done record after it; a repair_owed record goes with
// the repair_done record that follows it. The recovery_row and recovery_repaired records
// of a delivery go with it, so the record a start's repair writes from stays until a read finds,
// and a sync covers, the delivery's row, the one that repair wrote among them.
// A withdrawn record stays, and so does an outnumbered one (JournalWordsMatched); a restored_rows
// record stays until it is older than Envoy's stream keeps a frame and restoredSkew. A held record
// goes with its settled delivery, and once a withdrawn record that is not provisional names its
// message, unless its delivery still waits on a receipt line as below.
// Of the sync_failed records of each transcript file, the one that bars the most stays; of the
// transcript_read records, the newest.
// A delivery handed over, or held behind undecided input, with receipt_required that an owed or
// undecided record marks stays even once settled: while no take or refused record has answered the
// mark, and while a settled or refused line it owes (Receipts) has no later ack. The mark may come
// before or after its take. A delivery that no record marks retires on the transcript's evidence
// alone. The ack of a settled line outlives the rest of its settled delivery for as long as Envoy
// may bring the delivery's frame again, so a redelivery after the rewrite owes no second settled
// line (Journal.settledAcked): in the newest transcript_read record the rewrite keeps, so the ack
// keeps no record of its own, and as its own record only where the rewrite keeps no such record.
// What a rewrite still keeps of a settled delivery is a stop's withdrawn and released records, an
// outnumbered record (JournalWordsMatched), and a refused record that keeps a give-up count. A
// rewrite asks the predicate about every delivery, drops nothing where it fails, and does not run
// while the store has not confirmed a batch. A rewrite syncs the
// kept lines to a temporary file, replaces the store's lines with exactly those lines, renames the
// file, then syncs its directory. A store replace that fails drops nothing from the local file. A
// crash after the store's replace but before the rename leaves the file whole, and the next open
// joins both copies by seq before it rewrites either. Until a sync of the directory succeeds after
// the rename, a power loss may undo the rename, and with it any record appended to the renamed
// file. Where that sync fails, OpenJournal and Rewrite return its error, and the journal logs it
// (JournalOptions.Log) for a rewrite of its own, which no caller waits on; each later Append syncs
// the directory first and returns ErrJournalNotWritten, writing nothing, while that sync fails.

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"
)

// JournalSink is the launcher's store of the journal, beside the local file. Append gets whole
// lines in seq order. A batch whose Append failed is sent again unchanged before any later
// record, and OpenJournal resends file records past the store's last seq. The store skips a
// record it holds already (same seq and bytes); every other seq must be above every seq it
// holds. Load returns the lines it holds, in seq order. Replace atomically makes it hold exactly
// lines, in rising seq order, refusing a line whose seq it holds with other bytes; a failed Replace
// changes nothing. The journal calls Replace before renaming its local file, so a crash or an
// ambiguous result then leaves the union of the file and the store whole.
type JournalSink interface {
	Append(ctx context.Context, batch []byte) error
	Load(ctx context.Context) ([]byte, error)
	Replace(ctx context.Context, lines []byte) error
}

// JournalKind is a record's kind, which names the fields it carries.
type JournalKind string

const (
	// JournalHandover is a frame the bridge hands to Claude Code: ID, UUID, LegacyUUID,
	// DispatchMessageID, Line and ReceiptRequired, appended before the stdin write, and RowUUID
	// where Line carries a row id of the bridge's own in place of UUID: Claude Code skips a line
	// whose uuid it has read, so a frame it dropped at a stop's cancel goes to it again under a new
	// id, whose rows, echo, lifecycle rows and results stand for the attempt (rehand). It may name
	// ClaudePID, ClaudeStart (processStart: the boot id and /proc stat starttime on Linux, the
	// fork's time on macOS) and ClaudeVersion; the journal uses none of these as evidence, and
	// leaves each out when zero. Reason, on a frame a restart hands over again (replay), states
	// that a UserPromptSubmit hook Legion does not own runs on it a second time, naming the
	// settings source that installs it.
	JournalHandover JournalKind = "handover"
	// JournalTake is a take: ID, UUID, Evidence and RowFound, appended before the answer, and Row
	// where the row the take rests on is not the attempt's own: its legacy UUID's row
	// (takeByLegacyRow).
	JournalTake JournalKind = "take"
	// JournalOutput is output of a turn that holds hand-overs: Handovers, MessageID and
	// ToolUseIDs, appended before the line is forwarded.
	JournalOutput JournalKind = "output"
	// JournalSealed is a sealed turn: Handovers, and Cause "exit" where Claude Code's drained exit
	// sealed it rather than a result.
	JournalSealed JournalKind = "sealed"
	// JournalFailedWrite marks the hand-overs of a turn during which an append failed: Handovers.
	JournalFailedWrite JournalKind = "failed_write"
	// JournalDecided is a recorded decision of an attempt: ID, UUID and Outcome. A restart records
	// taken (JournalOutcomeTaken), with RowFound where a sync had made the take's own row, or a fold
	// naming it, which the restart's read found, durable; where no sync had covered that row yet, a
	// later decided record says RowFound once one does (recordRowsFound). The bridge records not
	// taken (JournalOutcomeNotTaken) when it answers a frame whose handover the journal may hold not
	// taken on its own evidence, before that answer: no restart then judges that handover as one
	// Claude Code may have taken, until a later handover of the attempt.
	JournalDecided JournalKind = "decided"
	// JournalOwed and JournalUndecided keep an obligation: ID and UUID. Where the delivery's
	// handover has ReceiptRequired, each also marks that its take or refusal, recorded before or
	// after the mark, is answered by a settled or refused line on the receipts connection. The
	// bridge makes the mark durable before it sends such a late line, and appends one when it
	// records a frame it answered frame_unrecorded, when it answers a marked person's Send
	// transcript_unread (markUnread), before it answers one take_unrecorded whose row no sync
	// covers yet (holdUnsynced), and before it answers one taken whose row a sync covers
	// (settleSynced). The mark of a line marked row_seen, which no handover of this bridge's may
	// hold, carries the line's DispatchMessageID and ReceiptRequired itself (oweSeen), and so does
	// the mark of either answer of a Send's take, whose take may have no handover here, and the
	// undecided mark of a marked line that waits with a restart's owed attempts (holdWithOwed),
	// which no handover or saved record holds.
	JournalOwed      JournalKind = "owed"
	JournalUndecided JournalKind = "undecided"
	// JournalRefused is a refusal of a frame the bridge handed over from its own queue: ID, UUID,
	// Count, and Drop, the lasting drop Claude Code showed of the frame's line (InboxAnswer.Drop),
	// where it showed one (answerNotTaken). A lasting drop of a frame of a person's Send of
	// claude-envoy 7.3.0 to 10.0.6 carries the Send's DispatchMessageID too, counted toward that
	// Send's give-up (countDrop). It is also a stop's withdrawal of a marked line the bridge
	// answered undecided while it held it behind undecided input (saveBehind), whose client holds it
	// until such a line, with Reason, the withdrawal's words, which that refused line carries. And it
	// is the superseded answer of a marked line answered already (refuseSuperseded): Reason, the
	// words of the answer a pending line gets, which that refused line carries, and Outcome,
	// codeSuperseded, which tells it from a withdrawal. And it is the refusal of a marked line
	// answered already whose client reported that Dispatch refused its handoff record for good
	// (refuseHandoff): Reason, errHandoffRefused's words, and Outcome, handoff_refused. No bridge
	// hands the attempt's saved frame over after it (restoreHeld), and a rewrite counts the
	// attempt settled once no receipt line it owes waits.
	JournalRefused JournalKind = "refused"
	// JournalAck is the plugin's acknowledgement of a settled, refused or transcript_unread line:
	// ID, UUID and Of, and Count for Of=refused. The ack retires only that refusal number.
	JournalAck JournalKind = "ack"
	// JournalCheckpoint is the journal's own record of its highest seq, which only a rewrite
	// writes and Records leaves out.
	JournalCheckpoint JournalKind = "checkpoint"
	// JournalResponse is a part of an answer the capture proxy forwards to Claude Code: Request,
	// Final, CaptureID and Auxiliary, set where the answer carries no model output, and, for the
	// answer to a model message alone, Bytes (len of Data), Data (the exact bytes, in seq order),
	// ToolUse and MessageID. It is appended before the part is forwarded, but where the capture
	// forwards a part the journal refused, whose record no replay's bar needs (capture.go). A
	// record without Auxiliary is a model answer's.
	JournalResponse JournalKind = "response"
	// JournalCaptureStart is the start of a capture: CaptureID, appended before any handover that
	// names that capture, with ClaudeVersion, the version of the Claude Code it serves ("" where
	// unknown), and Reason, a listed setting that can make that Claude Code send a model call the
	// coverage runs did not drive ("" for none). It is the positive witness that responses since
	// such a handover were recorded: without it, no response record after a handover proves
	// nothing; with an unlisted version or a setting, it proves nothing either (captureCoverageBar).
	JournalCaptureStart JournalKind = "capture_start"
	// JournalWithdrawn is a person's Send a stop withdrew: ID, UUID where it has one,
	// DispatchMessageID, Stop, the id of the stop that withdrew it, and Reason, the words of the
	// stop's refusal. Every later line or card of that message is refused with them and never
	// handed over. No record settles it, so every rewrite keeps it. Provisional marks one a stop
	// recorded before its outcome was known: a released record of that stop may yet give the line
	// back, so it settles no record of its Send, and the bridge that made it withdraws the Send
	// only once a later withdrawn record of the same message, not provisional, confirms it. A
	// bridge that opens the journal finds such a withdrawal standing, as a crash before the stop's
	// outcome leaves it. No released record undoes one that names no stop, as one Dispatch's record
	// showed does (cardReadEnded): every released record names its stop.
	JournalWithdrawn JournalKind = "withdrawn"
	// JournalReleased undoes, for the attempt ID and UUID, what a stop that did not take recorded
	// before it: with DispatchMessageID, the withdrawal of that Send, whose line goes back to the
	// queue, and in every case the stop's intent for the attempt (JournalStopTarget). Stop is that
	// stop's id: it undoes only a withdrawal or an intent whose record names the same stop, so the
	// intent of a stop that took stands. A bridge that knows no such record keeps the withdrawal and
	// the intent, as after a crash before the record is durable. No record settles it, so every
	// rewrite keeps it.
	JournalReleased JournalKind = "released"
	// JournalStopTarget is a frame a stop targeted: one the bridge had handed over that Claude Code
	// held no final state of at the stop's interrupt, started or not. ID, UUID, DispatchMessageID
	// (empty for an agent's message), Stop, the stop's id, and Reason, the stop's words. The
	// interrupt may abort the frame's turn before any model response reaches the capture, and
	// Claude Code may drop a queued frame unrun at the stop's cancel, so no restart hands it over
	// again.
	JournalStopTarget JournalKind = "stop_target"
	// JournalHeld is a line the bridge holds behind an input Claude Code has not decided, whose
	// client writes no later line while it waits for its answer: ID, UUID, LegacyUUID,
	// DispatchMessageID, Line, its exact frame, ReceiptRequired, its take_receipts mark, and
	// HandoffRecord, its handoff_record mark. A marked line, an agent's with no DispatchMessageID
	// among them, is saved with its undecided mark before it is answered undecided; the line of
	// claude-envoy 7.3.0 to 10.0.6 of a person's Send, which has no undecided handling of its own,
	// is saved before it is refused. The next bridge hands Line over once, in record order, where no
	// handover of its attempt and no withdrawn record of its message follows, and asks first for the
	// handoff record of a line marked handoff_record, as this bridge would have. A rewrite drops it
	// with its settled attempt, and once a withdrawn record names its message, unless its attempt
	// still waits on a receipt line (receiptsOwed).
	JournalHeld JournalKind = "held"
	// JournalSyncFailed is a failed fsync of a file of Claude Code's transcript or of a directory
	// above it (transcriptRows): Dev and Ino, the file's; Size, the file's size once its fsync
	// failed; and DirectoryFailed where the failure bars every row of the file: a directory's
	// fsync failed, or the file or a directory could not be stat'ed or opened. No row of that file
	// that starts below Size, and where DirectoryFailed no row of it, settles a take in this bridge
	// or a later one, also where another file comes to have that device and inode.
	JournalSyncFailed JournalKind = "sync_failed"
	// JournalUnsynced is an attempt whose client is owed a transcript_unread line: ID, UUID and
	// Reason, why. It is a take that owes its client a settled line whose row no sync covered,
	// because no sync can cover it any more, because none did within unreadBound of the take, or
	// because a restart kept the take while the restored transcript lacks its row
	// (recordRowless); or a marked person's Send that stayed undecided past its pass bound
	// (recordUntold), which is no take. The line goes out only on a receipts connection that reads
	// it (publishReceipts). A take's settled line stays owed, and goes out once a sync covers the
	// row, which for a row no sync can cover never happens.
	JournalUnsynced JournalKind = "unsynced"
	// JournalLateTake is an attempt whose client is owed a taken line: ID and UUID. It is a take that
	// evidence other than its row, its echo or a result naming it alone, proved after the attempt
	// was recorded unsynced (takeRecords), so the attempt's transcript_unread answer or line may
	// have gone out with no report of the take, and nothing else tells its client of it. The line
	// goes out only on a receipts connection that reads it, and not once the attempt's settled line
	// goes out (publishReceipts); an ack of that settled line retires it too, since the written
	// receipt its client posts at that line replaces the taken one.
	JournalLateTake JournalKind = "late_take"
	// JournalWordsMatched is a card or a person's Send the first-start rule refused because a row
	// of it holds the message's words, which was never written (refuseByWords): ID, UUID,
	// LegacyUUID, Row, that row, Reason, the words of its transcript_unread answer, and, for an
	// older plugin's Send, whose cannot-tell reply the bridge posts, DispatchMessageID. Every later
	// line or card of its UUID, or of its legacy UUID, is answered transcript_unread with Reason and
	// never handed over. No record settles it, so every rewrite keeps it.
	JournalWordsMatched JournalKind = "outnumbered"
	// JournalTranscriptRead is how far a read of the transcript went: Rows, the UUID of the last
	// row it read in each transcript file. The bridge appends one once its first read of the
	// restored transcript has decided what waited for it (recordRestoredRows), and one before each
	// rewrite the journal makes of its own after that (transcriptRows.mark), so a rewrite drops no
	// record that named a row the newest such record does not cover. A start whose journal holds
	// one matches no row by its words but those a restored_rows record holds (indexRestored). The
	// newest one a rewrite keeps also carries Dropped, the event id of each hand-over of a line
	// that names no Dispatch message which that rewrite or an earlier one dropped, while Envoy may
	// still store a copy of its frame, and Acked, each attempt whose newest handover a settled ack
	// follows, while Envoy may still bring its frame again, which answers a redelivery as that ack
	// does (keptJournal, Journal.settledAcked); where those ids or acks change, the rewrite records
	// that read again at the next seq, as its newest line, and drops the older record
	// (Journal.withDropped).
	JournalTranscriptRead JournalKind = "transcript_read"
	// JournalRestoredRows is the rows of a bridge that kept no journal: Rows, the UUID of each row
	// the first-start rule loaded at a start that no record named as a line's own, legacy or row
	// UUID and no earlier such record held (recordRestoredRows). Envoy's stream keeps a frame for 72
	// hours (deliveryDuplicateWindow), so a frame of that bridge's may come long after a
	// transcript_read record covers its row: the rule matches these rows at every later start, for
	// as long as the transcript holds them. A rewrite keeps the record until it is older than that
	// window and restoredSkew, when no frame a row of it could match can come any more
	// (restoredRowsLive).
	JournalRestoredRows JournalKind = "restored_rows"
	// JournalRecoveryRow is the Legion-owned recovery record of a frame Claude Code took while a
	// stop of its turn was pending: ID, UUID, RowUUID, the row id of the frame's own user row in
	// the transcript, and Row, the parentUuid that row names, as a read of the transcript after the
	// take found it. Where a crash lost the frame's rows, the next start writes its stopped turn from
	// it before Claude Code starts, after that same parent alone (repairStoppedTurns).
	JournalRecoveryRow JournalKind = "recovery_row"
	// JournalRecoveryRepaired is such a repair made durable: ID and UUID, the attempt; Rows, the
	// frame's row and the interrupt row the repair wrote into the transcript, labelled as Legion's;
	// and Size, the transcript file's size once its sync succeeded and a read of it held both rows.
	JournalRecoveryRepaired JournalKind = "recovery_repaired"
	// JournalObservedRow is a row of the conversation that Claude Code showed on its stdout during
	// a turn that holds hand-overs, the Legion-owned record a repair writes a lost row from:
	// Handovers, the turn's frames; RowUUID, the uuid the line carries, Claude Code's own for an
	// answer or a tool result, the delivery's for an echo, and the source uuid of a fold; every
	// observed row carries the uuid its line carries, since a line with none is not recorded;
	// Row, the uuid of the conversation row Claude Code showed before
	// it, or for its first row the transcript's last row as Claude Code started, "" where it held
	// none, which is no native parent but the source of the parent a repair gives the row; Line,
	// the exact line; Shown, what the line shows (observedAssistant, observedToolResult,
	// observedEcho, observedFold). It is appended before the line is acted on.
	JournalObservedRow JournalKind = "observed_row"
	// JournalRepairOwed is the repair a start owes before Claude Code starts: Rows, the RowUUID of
	// each observed row a read of the transcript found missing, in the order Claude Code showed
	// them, and Path, the main transcript file the repair writes them into. It is appended before
	// that write.
	JournalRepairOwed JournalKind = "repair_owed"
	// JournalRepairDone is such a repair made durable: Path; Rows, the uuid of each row the repair
	// wrote into it, in order; and Size, the file's size once its sync succeeded and a read of it
	// held every one of them after its parent.
	JournalRepairDone JournalKind = "repair_done"
)

const (
	JournalEvidenceRow    = "row"
	JournalEvidenceEcho   = "echo"
	JournalEvidenceResult = "result"

	// JournalOutcomeTaken settles its delivery only with RowFound. JournalOutcomeNotTaken settles
	// its attempt only while it is newer than the attempt's newest handover (keptJournal).
	JournalOutcomeTaken    = "taken"
	JournalOutcomeNotTaken = "not_taken"

	JournalAckSettled  = "settled"
	JournalAckRefused  = "refused"
	JournalAckUnsynced = "transcript_unread"
	JournalAckTaken    = "taken"
)

// JournalAttempt is one delivery's attempt: the inbox delivery id and the attempt UUID.
type JournalAttempt struct {
	ID   string `json:"id"`
	UUID string `json:"uuid"`
}

// JournalDropped is the wire id of a hand-over a rewrite dropped, the Envoy event id of a line
// that names no Dispatch message, and At, the time of that hand-over.
type JournalDropped struct {
	ID string    `json:"id"`
	At time.Time `json:"at"`
}

// JournalAcked is an attempt whose settled line its client acknowledged, and At, the time of that
// ack, which a rewrite dropped with the rest of its attempt.
type JournalAcked struct {
	ID   string    `json:"id"`
	UUID string    `json:"uuid"`
	At   time.Time `json:"at"`
}

// JournalRecord is one line of the journal. Every field but seq, kind and at is left out of the
// line when false, zero or empty.
type JournalRecord struct {
	Seq               uint64           `json:"seq"`
	Kind              JournalKind      `json:"kind"`
	At                time.Time        `json:"at"`
	ID                string           `json:"id,omitempty"`
	UUID              string           `json:"uuid,omitempty"`
	LegacyUUID        string           `json:"legacy_uuid,omitempty"`
	DispatchMessageID string           `json:"message,omitempty"`
	Line              []byte           `json:"line,omitempty"`
	ReceiptRequired   bool             `json:"receipt_required,omitempty"`
	HandoffRecord     bool             `json:"handoff_record,omitempty"`
	ClaudePID         int              `json:"claude_pid,omitempty"`
	ClaudeStart       string           `json:"claude_start,omitempty"`
	ClaudeVersion     string           `json:"claude_version,omitempty"`
	Evidence          string           `json:"evidence,omitempty"`
	RowFound          bool             `json:"row_found,omitempty"`
	Row               string           `json:"row,omitempty"`
	RowUUID           string           `json:"row_uuid,omitempty"`
	Handovers         []JournalAttempt `json:"handovers,omitempty"`
	MessageID         string           `json:"message_id,omitempty"`
	ToolUseIDs        []string         `json:"tool_use_ids,omitempty"`
	ToolNames         []string         `json:"tool_names,omitempty"`
	Outcome           string           `json:"outcome,omitempty"`
	Count             int              `json:"count,omitempty"`
	Of                string           `json:"of,omitempty"`
	Request           uint64           `json:"request,omitempty"`
	Bytes             int              `json:"bytes,omitempty"`
	ToolUse           bool             `json:"tool_use,omitempty"`
	Final             bool             `json:"final,omitempty"`
	Auxiliary         bool             `json:"auxiliary,omitempty"`
	Data              []byte           `json:"data,omitempty"`
	CaptureID         string           `json:"capture_id,omitempty"`
	Reason            string           `json:"reason,omitempty"`
	// Shown is what an observed_row record's line shows and Cause what sealed a turn: fields of
	// their own, apart from Reason, which carries the words of refusals and withdrawals.
	Shown           string   `json:"shown,omitempty"`
	Cause           string   `json:"cause,omitempty"`
	Drop            string   `json:"drop,omitempty"`
	Dev             uint64   `json:"dev,omitempty"`
	Ino             uint64   `json:"ino,omitempty"`
	Size            int64    `json:"size,omitempty"`
	DirectoryFailed bool     `json:"directory_failed,omitempty"`
	Provisional     bool     `json:"provisional,omitempty"`
	Stop            string   `json:"stop,omitempty"`
	Rows            []string `json:"rows,omitempty"`
	Path            string   `json:"path,omitempty"`
	// Dropped and Acked are a transcript_read record's (JournalTranscriptRead).
	Dropped []JournalDropped `json:"dropped,omitempty"`
	Acked   []JournalAcked   `json:"acked,omitempty"`
}

// attempts are the deliveries the record belongs to.
func (r JournalRecord) attempts() []JournalAttempt {
	switch r.Kind {
	case JournalOutput, JournalSealed, JournalFailedWrite, JournalObservedRow:
		return r.Handovers
	case JournalCheckpoint, JournalResponse, JournalCaptureStart, JournalSyncFailed, JournalTranscriptRead, JournalRestoredRows,
		JournalRepairOwed, JournalRepairDone:
		return nil
	}
	return []JournalAttempt{{ID: r.ID, UUID: r.UUID}}
}

func checkJournalRecord(r JournalRecord) error {
	switch r.Kind {
	case JournalCheckpoint:
		return errors.New("a checkpoint record is the journal's own")
	case JournalResponse:
		if r.Request < 1 || r.Bytes != len(r.Data) {
			return errors.New("a response record needs its request number and Bytes equal to len(Data)")
		}
		return nil
	case JournalCaptureStart:
		if r.CaptureID == "" {
			return errors.New("a capture_start record needs its capture id")
		}
		return nil
	case JournalSyncFailed:
		if r.Ino == 0 || r.Size < 0 {
			return errors.New("a sync_failed record needs its file's inode and a size of zero or more")
		}
		return nil
	case JournalTranscriptRead:
		if slices.ContainsFunc(r.Dropped, func(d JournalDropped) bool { return d.ID == "" }) {
			return errors.New("a transcript_read record names each dropped hand-over by its event id")
		}
		return nil
	case JournalRestoredRows:
		if len(r.Rows) == 0 {
			return errors.New("a restored_rows record needs its rows")
		}
		return nil
	case JournalObservedRow:
		switch {
		case len(r.Line) == 0 || r.Shown == "":
			return errors.New("an observed_row record needs its line and what the line shows")
		case slices.ContainsFunc(r.Handovers, func(a JournalAttempt) bool { return a.ID == "" || a.UUID == "" }) || len(r.Handovers) == 0:
			return errors.New("an observed_row record needs each hand-over of its turn, with its delivery id and attempt uuid")
		}
		return nil
	case JournalRepairOwed, JournalRepairDone:
		if len(r.Rows) == 0 || r.Path == "" {
			return fmt.Errorf("a %s record needs its rows and its transcript file", r.Kind)
		}
		return nil
	case JournalOutput, JournalSealed, JournalFailedWrite:
		if len(r.Handovers) == 0 {
			return fmt.Errorf("a %s record names no hand-over", r.Kind)
		}
		for _, a := range r.Handovers {
			if a.ID == "" || a.UUID == "" {
				return fmt.Errorf("a %s record names a hand-over without its delivery id and attempt uuid", r.Kind)
			}
		}
		return nil
	case JournalWithdrawn:
		if r.ID == "" || r.DispatchMessageID == "" {
			return errors.New("a withdrawn record needs its delivery id and Dispatch message")
		}
		return nil
	case JournalReleased:
		if r.ID == "" {
			return errors.New("a released record needs its delivery id")
		}
		return nil
	case JournalHandover, JournalHeld, JournalTake, JournalDecided, JournalOwed, JournalUndecided, JournalRefused, JournalAck, JournalStopTarget, JournalUnsynced, JournalLateTake,
		JournalWordsMatched, JournalRecoveryRow, JournalRecoveryRepaired:
		if r.ID == "" || r.UUID == "" {
			return fmt.Errorf("a %s record needs its delivery id and attempt uuid", r.Kind)
		}
		switch {
		case (r.Kind == JournalHandover || r.Kind == JournalHeld) && len(r.Line) == 0:
			return fmt.Errorf("a %s record needs its stdin line", r.Kind)
		case r.Kind == JournalHeld && r.DispatchMessageID == "" && !r.ReceiptRequired:
			return errors.New("a held record of an unmarked line needs its Dispatch message")
		case r.Kind == JournalRefused && r.Count < 1:
			return errors.New("a refused record needs its refusal number")
		case r.Kind == JournalUnsynced && r.Reason == "":
			return errors.New("an unsynced record needs its reason")
		case r.Kind == JournalWordsMatched && (r.Row == "" || r.Reason == ""):
			return errors.New("an outnumbered record needs its row and its reason")
		case r.Kind == JournalAck && r.Of == JournalAckRefused && r.Count < 1:
			return errors.New("an ack of a refused line needs its refusal number")
		case r.Kind == JournalRecoveryRow && (r.RowUUID == "" || r.Row == ""):
			return errors.New("a recovery_row record needs the row id of the frame's row and the parent that row names")
		case r.Kind == JournalRecoveryRepaired && len(r.Rows) != 2:
			return errors.New("a recovery_repaired record needs the two rows its repair wrote")
		case r.Kind == JournalAck && r.Of == JournalAckSettled && r.Count != 0:
			return errors.New("an ack of a settled line carries no refusal number")
		case r.Kind == JournalAck && (r.Of == JournalAckUnsynced || r.Of == JournalAckTaken) && r.Count != 0:
			return fmt.Errorf("an ack of a %s line carries no refusal number", r.Of)
		case r.Kind == JournalDecided && r.Outcome != JournalOutcomeTaken && r.Outcome != JournalOutcomeNotTaken:
			return fmt.Errorf("a decided record of unknown outcome %q", r.Outcome)
		case r.Kind == JournalAck && r.Of != JournalAckSettled && r.Of != JournalAckRefused && r.Of != JournalAckUnsynced && r.Of != JournalAckTaken:
			return fmt.Errorf("an ack of unknown line %q", r.Of)
		}
		return nil
	}
	return fmt.Errorf("unknown journal record kind %q", r.Kind)
}

// ResponseSince reports whether a durable response record of a model answer of capture captureID
// follows seq, and whether one of those the journal still holds carried a tool use: a rewrite
// keeps only the first one after each unsettled handover (keptJournal). An auxiliary answer's
// record carries no model output and counts for nothing. Its false proves no model response was
// forwarded only where CaptureStarted holds for that handover's capture; otherwise what was
// forwarded is unknown. A response of another capture went to another Claude Code process, and
// says nothing of what reached the one the handover's capture served.
func (j *Journal) ResponseSince(captureID string, seq uint64) (forwarded, toolUse bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	for _, entry := range j.entries[:j.durable] {
		if r := entry.record; r.Kind == JournalResponse && !r.Auxiliary && r.CaptureID == captureID && r.Seq > seq {
			forwarded, toolUse = true, toolUse || r.ToolUse
		}
	}
	return forwarded, toolUse
}

// CaptureStarted reports whether a durable capture_start of captureID comes before seq before.
func (j *Journal) CaptureStarted(captureID string, before uint64) bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return slices.ContainsFunc(j.entries[:j.durable], func(entry journalEntry) bool {
		r := entry.record
		return r.Kind == JournalCaptureStart && r.CaptureID == captureID && r.Seq < before
	})
}

// JournalReceipt is a settled, refused, transcript_unread or taken line the plugin has not
// acknowledged yet. Count is the refusal number for a refused line, and zero for any other. Reason
// is the error a refused or transcript_unread line carries where its record names one, Drop the
// lasting drop a refused line names where its record names one (InboxAnswer.Drop), and Outcome the
// code of a refused line's record: codeSuperseded where it is a superseded answer, handoff_refused
// where its client reported Dispatch's refusal of its handoff record, and "" for any other.
// Journal.Receipts sets the three; no ack names any of them.
type JournalReceipt struct {
	Attempt JournalAttempt
	Of      string
	Count   int
	Reason  string
	Drop    string
	Outcome string
}

// JournalHolds answers whether the restored transcript holds the delivery: its own row, or a
// fold attachment that names it. An error is a failed transcript read.
type JournalHolds func(JournalAttempt) (bool, error)

// JournalOptions are a journal's inputs.
type JournalOptions struct {
	Path string
	// Sink is the launcher's store; nil keeps the journal in the local file alone.
	Sink JournalSink
	// Holds is the predicate of the journal's own rewrites, called from the journal's goroutine
	// while the bridge runs. Nil drops nothing.
	Holds JournalHolds
	// Read, where set, reads the transcript into what Holds answers from. The journal calls it
	// before each rewrite it makes every journalRewriteEvery appends, so a delivery whose row is
	// in the transcript is not kept only for want of a read. The rewrite at the open reads
	// nothing first: a restart decides each attempt the journal holds from its own read of the
	// transcript, and needs the records of those whose rows that read finds.
	Read func()
	// Mark, where set, answers whether the rewrite after the read Read just made may go on and the
	// record of how far that read went to append first, nil for none; the rewrite waits, dropping
	// nothing, where it may not or that append fails. A later start's first-start rule matches no row
	// a restored_rows record does not hold once the journal holds such a record
	// (JournalTranscriptRead), so a rewrite that drops records naming rows first records a read that
	// covers those rows.
	Mark func() (*JournalRecord, bool)
	// Log is where the journal says why a rewrite failed, its store's refusal among them, and that
	// a rewrite left its file's new name unsynced; nil logs nothing.
	Log *log.Logger

	openFile func(name string, flag int, perm os.FileMode) (journalFile, error)
	// syncDir, where set, replaces syncJournalDir, so a test can fail a directory's sync.
	syncDir func(dir string) error
	// rewriteEvery, where above zero, replaces journalRewriteEvery, so a test can make the
	// journal compact itself after a few appends.
	rewriteEvery int
}

// journalFile is what the journal writes through: an *os.File, or a test's file whose syncs it
// holds, fails or undoes.
type journalFile interface {
	io.WriterAt
	Sync() error
	Truncate(size int64) error
	Close() error
}

// The journal is data that nothing runs, so its mode never holds an execute bit; the mask says so
// where testexec.Unguarded reads the open.
func openJournalFile(name string, flag int, perm os.FileMode) (journalFile, error) {
	file, err := os.OpenFile(name, flag, perm&^0o111)
	if err != nil {
		return nil, err
	}
	return file, nil
}

var (
	ErrJournalNotWritten  = errors.New("the journal did not write the records")
	ErrJournalUnconfirmed = errors.New("the journal's store has not confirmed the records")
	// errRenameUnsynced is a rewrite's failure once its rename is done: the directory's sync after
	// it failed (dirUnsynced), so the file holds the kept lines alone.
	errRenameUnsynced = errors.New("sync the journal's directory after a rewrite")
)

const journalRewriteEvery = 256

type journalEntry struct {
	record JournalRecord
	line   []byte
}

type journalBatch struct {
	entries []journalEntry
	data    []byte
}

// journalWait is one call waiting on the writer: records to append (none for a Flush), or a
// rewrite.
type journalWait struct {
	records []JournalRecord
	rewrite bool
	holds   JournalHolds
	done    chan error
}

// Journal is an open journal. Its methods are safe to call from any goroutine.
type Journal struct {
	path     string
	sink     JournalSink
	holds    JournalHolds
	read     func()
	mark     func() (*JournalRecord, bool)
	openFile func(name string, flag int, perm os.FileMode) (journalFile, error)
	syncDir  func(dir string) error
	log      *log.Logger
	// rewriteEvery is how many appends the writer makes between its own rewrites.
	rewriteEvery int
	ctx          context.Context
	cancel       context.CancelFunc
	done         chan struct{}

	mu      sync.Mutex
	wake    *sync.Cond
	pending []*journalWait
	closed  bool
	entries []journalEntry
	durable int

	// The writer goroutine's own.
	file        journalFile
	size        int64
	next        uint64
	appended    int
	unconfirmed *journalBatch
	dirty       bool
	// dirUnsynced is whether the sync of the journal's directory after a rewrite's rename failed
	// and none has succeeded since: until one does, a power loss may undo the rename, and with it
	// any record appended to the renamed file.
	dirUnsynced bool
}

// OpenJournal opens the journal at opts.Path, restores from opts.Sink what the file lacks, and
// rewrites it with opts.Holds.
func OpenJournal(ctx context.Context, opts JournalOptions) (*Journal, error) {
	j := &Journal{path: opts.Path, sink: opts.Sink, holds: opts.Holds, read: opts.Read, mark: opts.Mark, openFile: opts.openFile, syncDir: opts.syncDir, log: opts.Log, rewriteEvery: opts.rewriteEvery, done: make(chan struct{})}
	if j.rewriteEvery <= 0 {
		j.rewriteEvery = journalRewriteEvery
	}
	if j.openFile == nil {
		j.openFile = openJournalFile
	}
	if j.syncDir == nil {
		j.syncDir = syncJournalDir
	}
	if j.log == nil {
		j.log = log.New(io.Discard, "", 0)
	}
	j.wake = sync.NewCond(&j.mu)
	dir := filepath.Dir(j.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, err
	}
	if err := j.syncDir(filepath.Dir(dir)); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(j.path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	entries, err := parseJournal(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", j.path, err)
	}
	if j.sink != nil {
		if entries, err = j.restore(ctx, entries); err != nil {
			return nil, err
		}
	}
	if len(entries) > 0 {
		j.next = entries[len(entries)-1].record.Seq
	}
	j.next++
	kept, dropped, acked, keptErr := keptJournal(entries, j.holds)
	if keptErr == nil {
		if kept, err = j.withDropped(kept, dropped, acked); err != nil {
			return nil, err
		}
	}
	kept, err = j.withCheckpoint(entries, kept)
	if err != nil {
		return nil, err
	}
	if err := j.replace(ctx, kept); err != nil {
		if j.file != nil {
			_ = j.file.Close()
		}
		return nil, err
	}
	j.ctx, j.cancel = context.WithCancel(context.WithoutCancel(ctx))
	go j.write()
	return j, nil
}

// restore joins the store's records with the file's, and sends the store the file's records
// past its last.
func (j *Journal) restore(ctx context.Context, local []journalEntry) ([]journalEntry, error) {
	data, err := j.sink.Load(ctx)
	if err != nil {
		return nil, fmt.Errorf("load the journal's store: %w", err)
	}
	stored, err := parseJournal(data)
	if err != nil {
		return nil, fmt.Errorf("the journal's store: %w", err)
	}
	var last uint64
	bySeq := make(map[uint64]journalEntry, len(stored)+len(local))
	for _, entry := range stored {
		bySeq[entry.record.Seq] = entry
		last = max(last, entry.record.Seq)
	}
	var behind []byte
	for _, entry := range local {
		if _, ok := bySeq[entry.record.Seq]; !ok {
			bySeq[entry.record.Seq] = entry
		}
		if entry.record.Seq > last {
			behind = append(behind, entry.line...)
		}
	}
	if len(behind) > 0 {
		if err := j.sink.Append(ctx, behind); err != nil {
			return nil, fmt.Errorf("send the journal's store the records it lacks: %w", err)
		}
	}
	entries := make([]journalEntry, 0, len(bySeq))
	for _, entry := range bySeq {
		entries = append(entries, entry)
	}
	slices.SortFunc(entries, func(a, b journalEntry) int { return cmp.Compare(a.record.Seq, b.record.Seq) })
	return entries, nil
}

// parseJournal reads each whole line. Damaged lines with no whole record after them are the
// tail a kill left, and skipped; a damaged line before a whole record is refused.
func parseJournal(data []byte) ([]journalEntry, error) {
	var entries []journalEntry
	var damaged error
	for {
		end := bytes.IndexByte(data, '\n')
		if end < 0 {
			return entries, nil
		}
		line := data[:end+1]
		data = data[end+1:]
		var record JournalRecord
		if err := json.Unmarshal(line, &record); err != nil {
			if damaged == nil {
				damaged = fmt.Errorf("a damaged journal line after %d records: %w", len(entries), err)
			}
			continue
		}
		if damaged != nil {
			return nil, damaged
		}
		entries = append(entries, journalEntry{record: record, line: bytes.Clone(line)})
	}
}

// receiptsOwed reads the receipt obligations entries hold. A delivery handed over, or held behind
// undecided input (JournalHeld), with receipt_required that an owed or undecided record marks,
// before or after its take, owes the plugin a line for each take (settled), refused record
// (refused), unsynced record (transcript_unread) and late take record (taken) of it that no later
// ack of that line answers; an ack of its settled line answers its taken line too. So does a
// delivery whose owed mark carries receipt_required itself, a line marked row_seen
// (oweSeen), and one whose undecided mark does, a line that waits with a restart's owed attempts
// (holdWithOwed). A take whose settled line an ack answered owes it again where a later owed mark
// carries receipt_required itself: the line came again while that ack was not durable, so its
// client still needs the settled line (answerSynced, answerSeen). A durable ack after the newest
// handover causes no such mark, and a new handover owes a line of its own. owed holds each with
// the record it answers. waiting holds every such delivery that owes a line, or whose mark no take
// or refused record has answered yet. A take of a delivery no record marks was answered on its own
// request, and owes nothing.
func receiptsOwed(entries []journalEntry) (owed map[JournalReceipt]JournalRecord, waiting map[JournalAttempt]bool) {
	capable := make(map[JournalAttempt]bool)
	marked := make(map[JournalAttempt]bool)
	for _, entry := range entries {
		r := entry.record
		a := JournalAttempt{ID: r.ID, UUID: r.UUID}
		if (r.Kind == JournalHandover || r.Kind == JournalHeld || r.Kind == JournalOwed || r.Kind == JournalUndecided) && r.ReceiptRequired {
			capable[a] = true
		}
		if r.Kind == JournalOwed || r.Kind == JournalUndecided {
			marked[a] = true
		}
	}
	owed = make(map[JournalReceipt]JournalRecord)
	answered := make(map[JournalAttempt]bool)
	took := make(map[JournalAttempt]bool)
	for _, entry := range entries {
		r := entry.record
		receipt := JournalReceipt{Attempt: JournalAttempt{ID: r.ID, UUID: r.UUID}}
		if !capable[receipt.Attempt] || !marked[receipt.Attempt] {
			continue
		}
		switch r.Kind {
		case JournalTake:
			receipt.Of = JournalAckSettled
			took[receipt.Attempt] = true
		case JournalOwed:
			receipt.Of = JournalAckSettled
			if _, owes := owed[receipt]; owes || !r.ReceiptRequired || !took[receipt.Attempt] {
				continue
			}
		case JournalRefused:
			receipt.Of, receipt.Count = JournalAckRefused, r.Count
		case JournalUnsynced:
			receipt.Of = JournalAckUnsynced
		case JournalLateTake:
			receipt.Of = JournalAckTaken
		case JournalAck:
			receipt.Of, receipt.Count = r.Of, r.Count
			delete(owed, receipt)
			if r.Of == JournalAckSettled {
				delete(owed, JournalReceipt{Attempt: receipt.Attempt, Of: JournalAckTaken})
			}
			continue
		default:
			continue
		}
		answered[receipt.Attempt] = true
		if _, ok := owed[receipt]; !ok {
			owed[receipt] = r
		}
	}
	waiting = make(map[JournalAttempt]bool)
	for a := range marked {
		if capable[a] && !answered[a] {
			waiting[a] = true
		}
	}
	for receipt := range owed {
		waiting[receipt.Attempt] = true
	}
	return owed, waiting
}

// keptJournal is entries less every record of a delivery settled for good and every response
// record recovery does not read, or all of them where holds fails. A delivery is settled for good
// where a read of the transcript found its row, a decided record says taken with row_found, a
// decided record says not taken after the attempt's newest handover or saved frame (JournalHeld),
// a refused record of a handoff record Dispatch refused (handoff_refused) follows that handover or
// saved frame, or a withdrawn record that is
// not provisional names its message, and no receipt answer it owes waits (receiptsOwed); the
// withdrawn and released records themselves stay, and so do the refused records of an attempt
// that only a not-taken decision settles, which keep its give-up count. A provisional withdrawal
// settles nothing: its stop may yet give the line back (JournalReleased), which then needs its
// held and handover records, and a stop that made it confirms it. Of the response records, each
// unsettled handover keeps the first model answer's one of the capture it names after it, which
// is all that recovery reads of them (ResponseSince), and no auxiliary answer's stays; the start of
// each capture an unsettled handover names, the first start after each such handover, which bounds
// the subagent rows recovery counts against it (absenceUnproved), and the newest start, stay. Of
// the sync_failed records of each transcript file, the one that bars the most stays, the newest of
// those that bar as much; of the transcript_read records, the newest; every outnumbered record
// (JournalWordsMatched); and each restored_rows record not yet older than Envoy's window and
// restoredSkew (restoredRowsLive).
// An observed_row record stays until holds answers that a read found, and a sync covered, the row
// its RowUUID names, and while an open repair_owed record names that row (openRepairs); one that
// names no row goes with its turn's deliveries.
// The second answer is the event id of each hand-over this rewrite drops of a line that names no
// Dispatch message, and each one an earlier transcript_read record carries, while Envoy may still
// store a copy of its frame (droppedLive), which the newest transcript_read record kept must
// carry (Journal.withDropped): such a copy comes with a later stored time under the same event
// id, which then proves it no newer than its hand-over (goesPastOwed). A line that names its
// message is judged by Dispatch's time of it, which a copy keeps, so its hand-over leaves no id.
// Every line kept is the line the journal holds.
// The third answer is each attempt whose newest handover a settled ack follows, in an ack record
// or in an earlier transcript_read record that carries it, while Envoy may still bring the
// attempt's frame again (redeliverable), which the newest transcript_read record kept must carry
// too (Journal.withDropped): it answers a redelivery taken with no second settled line
// (Journal.settledAcked), so no settled attempt keeps a record of its own for that. Only where no
// transcript_read record is kept does each such settled ack stay as a record that long, also where
// it is all the journal holds of its attempt. A nil holds keeps every record, and the ids and acks
// the newest transcript_read record carries.
func keptJournal(entries []journalEntry, holds JournalHolds) ([]journalEntry, []JournalDropped, []JournalAcked, error) {
	if holds == nil {
		for i := len(entries) - 1; i >= 0; i-- {
			if r := entries[i].record; r.Kind == JournalTranscriptRead {
				return entries, r.Dropped, r.Acked, nil
			}
		}
		return entries, nil, nil, nil
	}
	_, waiting := receiptsOwed(entries)
	decided, notTaken, handoffRefused := make(map[JournalAttempt]bool), make(map[JournalAttempt]bool), make(map[JournalAttempt]bool)
	beyondAcks := make(map[JournalAttempt]bool)
	message := make(map[JournalAttempt]string)
	withdrawn := make(map[string]bool)
	// acked holds the time of the settled ack that follows each attempt's newest handover.
	acked := make(map[JournalAttempt]time.Time)
	var order []JournalAttempt
	for _, entry := range entries {
		r := entry.record
		for _, a := range r.attempts() {
			if _, ok := decided[a]; !ok {
				decided[a] = false
				order = append(order, a)
			}
			beyondAcks[a] = beyondAcks[a] || r.Kind != JournalAck
		}
		a := JournalAttempt{ID: r.ID, UUID: r.UUID}
		switch r.Kind {
		case JournalDecided:
			if r.Outcome == JournalOutcomeTaken && r.RowFound {
				decided[a] = true
			}
			if r.Outcome == JournalOutcomeNotTaken {
				notTaken[a] = true
			}
		case JournalHandover, JournalHeld:
			// A frame saved behind undecided input after a not-taken decision, or after Dispatch
			// refused its handoff record, came again, and the bridge owns it until a later decision
			// of its own.
			notTaken[a], handoffRefused[a] = false, false
			if r.DispatchMessageID != "" {
				message[a] = r.DispatchMessageID
			}
			if r.Kind == JournalHandover {
				delete(acked, a)
			}
		case JournalRefused:
			if r.Outcome == receiptHandoffRefused {
				handoffRefused[a] = true
			}
		case JournalWithdrawn:
			if !r.Provisional {
				withdrawn[r.DispatchMessageID] = true
			}
		case JournalAck:
			if r.Of == JournalAckSettled {
				acked[a] = r.At
			}
		case JournalTranscriptRead:
			for _, e := range r.Acked {
				acked[JournalAttempt{ID: e.ID, UUID: e.UUID}] = e.At
			}
		}
	}
	settled := make(map[JournalAttempt]bool, len(order))
	countKept := make(map[JournalAttempt]bool)
	for _, a := range order {
		held, err := holds(a)
		if err != nil {
			return entries, nil, nil, err
		}
		over := held || decided[a] || handoffRefused[a] || message[a] != "" && withdrawn[message[a]]
		settled[a] = (over || notTaken[a]) && !waiting[a]
		countKept[a] = !over && notTaken[a]
	}
	owing, closed := openRepairs(entries)
	rowHeld := make(map[string]bool)
	for _, entry := range entries {
		r := entry.record
		if _, asked := rowHeld[r.RowUUID]; r.Kind != JournalObservedRow || r.RowUUID == "" || asked {
			continue
		}
		held, err := holds(JournalAttempt{UUID: r.RowUUID})
		if err != nil {
			return entries, nil, nil, err
		}
		rowHeld[r.RowUUID] = held
	}
	captures := make(map[string]bool)
	newestCapture := -1
	// bounds holds the first capture start after each unsettled handover that names a capture, and
	// open whether such a handover has none yet.
	bounds := make(map[int]bool)
	open := false
	barring := make(map[transcriptInode]int)
	newestRead := -1
	var dropped []JournalDropped
	for i, entry := range entries {
		r := entry.record
		switch {
		case r.Kind == JournalCaptureStart:
			newestCapture = i
			if open {
				bounds[i], open = true, false
			}
		case r.Kind == JournalHandover && r.CaptureID != "" && !settled[JournalAttempt{ID: r.ID, UUID: r.UUID}]:
			captures[r.CaptureID], open = true, true
		case r.Kind == JournalSyncFailed:
			inode := transcriptInode{dev: r.Dev, ino: r.Ino}
			if before, ok := barring[inode]; !ok || syncFailureOf(r).covers(syncFailureOf(entries[before].record)) {
				barring[inode] = i
			}
		case r.Kind == JournalTranscriptRead:
			newestRead = i
			dropped = append(dropped, r.Dropped...)
		}
		if r.Kind == JournalHandover && r.DispatchMessageID == "" && settled[JournalAttempt{ID: r.ID, UUID: r.UUID}] {
			dropped = append(dropped, JournalDropped{ID: r.ID, At: r.At})
		}
	}
	// awaiting is whether an unsettled handover that names the capture has no model answer's
	// response of it kept after it yet; the first one after it answers every such handover before
	// it.
	awaiting := make(map[string]bool)
	var kept []journalEntry
	for i, entry := range entries {
		r := entry.record
		switch r.Kind {
		case JournalResponse:
			if !r.Auxiliary && awaiting[r.CaptureID] {
				awaiting[r.CaptureID] = false
				kept = append(kept, entry)
			}
		case JournalCaptureStart:
			if captures[r.CaptureID] || bounds[i] || i == newestCapture {
				kept = append(kept, entry)
			}
		case JournalHeld:
			// A marked held record may be the only one of its attempt that carries
			// receipt_required, without which receiptsOwed owes nothing of that attempt.
			if a := (JournalAttempt{ID: r.ID, UUID: r.UUID}); waiting[a] || !withdrawn[r.DispatchMessageID] && !settled[a] {
				kept = append(kept, entry)
			}
		case JournalObservedRow:
			if owing[r.RowUUID] || !rowHeld[r.RowUUID] {
				kept = append(kept, entry)
			}
		case JournalRepairOwed, JournalRepairDone:
			if !closed[i] {
				kept = append(kept, entry)
			}
		case JournalWithdrawn, JournalReleased, JournalWordsMatched:
			kept = append(kept, entry)
		case JournalRestoredRows:
			if restoredRowsLive(r) {
				kept = append(kept, entry)
			}
		case JournalTranscriptRead:
			if i == newestRead {
				kept = append(kept, entry)
			}
		case JournalSyncFailed:
			if barring[transcriptInode{dev: r.Dev, ino: r.Ino}] == i {
				kept = append(kept, entry)
			}
		case JournalRefused:
			if a := (JournalAttempt{ID: r.ID, UUID: r.UUID}); countKept[a] || !settled[a] {
				kept = append(kept, entry)
			}
		case JournalAck:
			if a := (JournalAttempt{ID: r.ID, UUID: r.UUID}); beyondAcks[a] && !settled[a] || newestRead < 0 && r.Of == JournalAckSettled && redeliverable(r.At) {
				kept = append(kept, entry)
			}
		default:
			if slices.ContainsFunc(r.attempts(), func(a JournalAttempt) bool { return !settled[a] }) {
				kept = append(kept, entry)
				if r.Kind == JournalHandover && r.CaptureID != "" {
					awaiting[r.CaptureID] = true
				}
			}
		}
	}
	return kept, liveDropped(dropped), liveAcked(acked), nil
}

// liveAcked is each attempt of acked, at its settled ack's time, while Envoy may still bring its
// frame again (redeliverable), oldest first.
func liveAcked(acked map[JournalAttempt]time.Time) []JournalAcked {
	var live []JournalAcked
	for a, at := range acked {
		if redeliverable(at) {
			live = append(live, JournalAcked{ID: a.ID, UUID: a.UUID, At: at})
		}
	}
	slices.SortFunc(live, func(x, y JournalAcked) int {
		return cmp.Or(x.At.Compare(y.At), cmp.Compare(x.ID, y.ID), cmp.Compare(x.UUID, y.UUID))
	})
	return live
}

// liveDropped is dropped less each hand-over whose frame Envoy can store no copy of any more
// (droppedLive): each event id once, at its newest hand-over, oldest first.
func liveDropped(dropped []JournalDropped) []JournalDropped {
	newest := make(map[string]time.Time, len(dropped))
	for _, d := range dropped {
		if at, ok := newest[d.ID]; !ok || d.At.After(at) {
			newest[d.ID] = d.At
		}
	}
	var live []JournalDropped
	for id, at := range newest {
		if d := (JournalDropped{ID: id, At: at}); droppedLive(d) {
			live = append(live, d)
		}
	}
	slices.SortFunc(live, func(x, y JournalDropped) int { return cmp.Or(x.At.Compare(y.At), cmp.Compare(x.ID, y.ID)) })
	return live
}

// droppedLive is whether Envoy may still store a copy of the frame of d, a hand-over a rewrite
// dropped, for a relay to bring again (redeliverable).
func droppedLive(d JournalDropped) bool {
	return redeliverable(d.At)
}

// redeliverable is whether Envoy may still bring again a frame handed over, or answered, at at: its
// stream keeps a frame deliveryDuplicateWindow, and its kept lane stores a role message's copy up
// to keptRoleWindowMax after the frame.
func redeliverable(at time.Time) bool {
	return time.Since(at) <= deliveryDuplicateWindow+keptRoleWindowMax
}

// keptRoleWindowMax is the longest Envoy keeps a role message on a kept lane before it stores the
// copy a holder takes, a copy with a stored time of its own under the frame's event id: the
// contract's KEPT_ROLE_WINDOW_MAX_MS, which this module cannot import, so
// TestTheDuplicateWindowIsTheContractsOwn holds this copy to the constant generated from it.
const keptRoleWindowMax = 3 * time.Hour

// withDropped is kept with its newest transcript_read record carrying dropped, the hand-overs whose
// event ids the journal keeps, and acked, the attempts whose settled acks it keeps (keptJournal).
// Where that record carries other ids or acks, a new one at the
// next seq, with its rows and its time, takes its place as kept's last line: the store refuses a
// line whose seq it holds with other bytes (JournalSink.Replace), and the record a rewrite of the
// journal's own keeps is the one it appended just before (JournalOptions.Mark). The new line
// consumes its seq even where the rewrite then fails, as a checkpoint does (newEntry).
func (j *Journal) withDropped(kept []journalEntry, dropped []JournalDropped, acked []JournalAcked) ([]journalEntry, error) {
	newest := -1
	for i, entry := range kept {
		if entry.record.Kind == JournalTranscriptRead {
			newest = i
		}
	}
	if newest < 0 || slices.EqualFunc(kept[newest].record.Dropped, dropped, func(x, y JournalDropped) bool { return x.ID == y.ID && x.At.Equal(y.At) }) &&
		slices.EqualFunc(kept[newest].record.Acked, acked, func(x, y JournalAcked) bool { return x.ID == y.ID && x.UUID == y.UUID && x.At.Equal(y.At) }) {
		return kept, nil
	}
	read := kept[newest].record
	read.Dropped, read.Acked = dropped, acked
	entry, err := j.newEntry(read)
	if err != nil {
		return nil, err
	}
	return append(slices.Delete(slices.Clone(kept), newest, newest+1), entry), nil
}

// openRepairs reads the repairs entries hold: owing, the RowUUID each repair_owed record names
// that no later repair_done record of its file follows, and closed, by its index, each
// repair_owed record such a repair_done record follows and each repair_done record, which a
// rewrite drops together.
func openRepairs(entries []journalEntry) (owing map[string]bool, closed map[int]bool) {
	owing, closed = make(map[string]bool), make(map[int]bool)
	done := make(map[string]int)
	for i, entry := range entries {
		if r := entry.record; r.Kind == JournalRepairDone {
			done[r.Path] = i
			closed[i] = true
		}
	}
	for i, entry := range entries {
		r := entry.record
		if r.Kind != JournalRepairOwed {
			continue
		}
		if last, ok := done[r.Path]; ok && last > i {
			closed[i] = true
			continue
		}
		for _, row := range r.Rows {
			owing[row] = true
		}
	}
	return owing, closed
}

// restoredRowsLive is whether r, a restored_rows record, may still be needed: a frame Envoy's stream
// still keeps (deliveryDuplicateWindow) may have been published up to restoredSkew after the newest
// row r holds, which is older than r itself, so once r is older than both no frame a row of r could
// take can come.
func restoredRowsLive(r JournalRecord) bool {
	return time.Since(r.At) <= deliveryDuplicateWindow+restoredSkew
}

// Append appends records and returns once they are durable, or with ErrJournalNotWritten or
// ErrJournalUnconfirmed.
func (j *Journal) Append(records ...JournalRecord) error {
	for _, r := range records {
		if err := checkJournalRecord(r); err != nil {
			return fmt.Errorf("%w: %w", ErrJournalNotWritten, err)
		}
	}
	return j.wait(&journalWait{records: records})
}

// Flush sends the store again a batch it has not confirmed, and returns nil once every record
// the file holds is durable.
func (j *Journal) Flush() error {
	return j.wait(&journalWait{})
}

// Rewrite rewrites the journal now with holds, and returns holds' error, having dropped nothing.
func (j *Journal) Rewrite(holds JournalHolds) error {
	return j.wait(&journalWait{rewrite: true, holds: holds})
}

// Records are the records the file holds, oldest first, less the journal's checkpoint: after
// OpenJournal, the unsettled ones.
func (j *Journal) Records() []JournalRecord {
	j.mu.Lock()
	defer j.mu.Unlock()
	return recordsOf(j.entries)
}

// recordsOf is the records of entries, less the journal's checkpoint.
func recordsOf(entries []journalEntry) []JournalRecord {
	records := make([]JournalRecord, 0, len(entries))
	for _, entry := range entries {
		if entry.record.Kind != JournalCheckpoint {
			records = append(records, entry.record)
		}
	}
	return records
}

// Receipts are the settled, refused, transcript_unread and taken lines the durable records owe the
// plugin, in record order: what the bridge writes on each receipts connection until each ack.
func (j *Journal) Receipts() []JournalReceipt {
	j.mu.Lock()
	defer j.mu.Unlock()
	owed, _ := receiptsOwed(j.entries[:j.durable])
	receipts := make([]JournalReceipt, 0, len(owed))
	for receipt := range owed {
		receipts = append(receipts, receipt)
	}
	slices.SortFunc(receipts, func(a, b JournalReceipt) int { return cmp.Compare(owed[a].Seq, owed[b].Seq) })
	for i := range receipts {
		r := owed[receipts[i]]
		receipts[i].Reason, receipts[i].Drop, receipts[i].Outcome = r.Reason, r.Drop, r.Outcome
	}
	return receipts
}

// Close stops the journal: a store append under way is cancelled, and calls still waiting are
// answered.
func (j *Journal) Close() error {
	j.mu.Lock()
	if j.closed {
		j.mu.Unlock()
		<-j.done
		return nil
	}
	j.closed = true
	j.wake.Broadcast()
	j.mu.Unlock()
	j.cancel()
	<-j.done
	return j.file.Close()
}

func (j *Journal) wait(w *journalWait) error {
	w.done = make(chan error, 1)
	j.mu.Lock()
	if j.closed {
		j.mu.Unlock()
		return fmt.Errorf("%w: the journal is closed", ErrJournalNotWritten)
	}
	j.pending = append(j.pending, w)
	j.wake.Signal()
	j.mu.Unlock()
	return <-w.done
}

// write serves the waiting calls, every call that arrived during one batch in the next.
func (j *Journal) write() {
	defer close(j.done)
	for {
		j.mu.Lock()
		for len(j.pending) == 0 && !j.closed {
			j.wake.Wait()
		}
		waits := j.pending
		j.pending = nil
		j.mu.Unlock()
		if len(waits) == 0 {
			return
		}
		var appends, rewrites []*journalWait
		for _, w := range waits {
			if w.rewrite {
				rewrites = append(rewrites, w)
			} else {
				appends = append(appends, w)
			}
		}
		if len(appends) > 0 {
			j.commit(appends)
		}
		for _, w := range rewrites {
			err := j.rewrite(w.holds)
			j.logRewrite(err)
			w.done <- err
		}
		if j.appended >= j.rewriteEvery && j.unconfirmed == nil && j.readTranscript() {
			j.logRewrite(j.rewrite(j.holds))
		}
	}
}

// logRewrite says why a rewrite failed, err being its failure: no caller waits on a rewrite of the
// journal's own, so nothing else says it. A rewrite that renamed its file but could not sync the
// directory is said once here, and each later append answers it as ErrJournalNotWritten.
func (j *Journal) logRewrite(err error) {
	switch {
	case err == nil:
	case errors.Is(err, errRenameUnsynced):
		j.log.Printf("the journal appends nothing until a sync of its directory succeeds, since a power loss may undo its rewrite's rename: %v", err)
	default:
		j.log.Printf("a rewrite of the journal failed, and its file keeps every record: %v", err)
	}
}

// readTranscript reads the transcript before a rewrite of the journal's own (JournalOptions.Read)
// and appends the record of how far that read went (JournalOptions.Mark), and answers whether the
// rewrite may go on.
func (j *Journal) readTranscript() bool {
	if j.read != nil {
		j.read()
	}
	if j.mark == nil {
		return true
	}
	read, rewrite := j.mark()
	return rewrite && (read == nil || j.append([]JournalRecord{*read}) == nil)
}

func (j *Journal) commit(waits []*journalWait) {
	if err := j.resend(); err != nil {
		for _, w := range waits {
			if len(w.records) == 0 {
				w.done <- fmt.Errorf("%w: %w", ErrJournalUnconfirmed, err)
			} else {
				w.done <- fmt.Errorf("%w: the store has not confirmed an earlier batch: %w", ErrJournalNotWritten, err)
			}
		}
		return
	}
	var records []JournalRecord
	for _, w := range waits {
		records = append(records, w.records...)
	}
	var err error
	if len(records) > 0 {
		err = j.append(records)
	}
	for _, w := range waits {
		if len(w.records) == 0 && j.unconfirmed == nil {
			w.done <- nil
		} else {
			w.done <- err
		}
	}
}

func (j *Journal) resend() error {
	if j.unconfirmed == nil {
		return nil
	}
	if err := j.sink.Append(j.ctx, j.unconfirmed.data); err != nil {
		return err
	}
	j.mu.Lock()
	j.durable = len(j.entries)
	j.mu.Unlock()
	j.appended += len(j.unconfirmed.entries)
	j.unconfirmed = nil
	return nil
}

func (j *Journal) append(records []JournalRecord) error {
	if j.dirUnsynced {
		if err := j.syncDir(filepath.Dir(j.path)); err != nil {
			return fmt.Errorf("%w: the journal's directory is not synced since a rewrite: %w", ErrJournalNotWritten, err)
		}
		j.dirUnsynced = false
	}
	if j.dirty {
		if err := j.truncate(); err != nil {
			return fmt.Errorf("%w: %w", ErrJournalNotWritten, err)
		}
	}
	at := time.Now().UTC()
	var data []byte
	for i, record := range records {
		record.Seq, record.At = j.next+uint64(i), at
		line, err := json.Marshal(record)
		if err != nil {
			return fmt.Errorf("%w: %w", ErrJournalNotWritten, err)
		}
		data = append(append(data, line...), '\n')
	}
	entries, err := parseJournal(data)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrJournalNotWritten, err)
	}
	_, err = j.file.WriteAt(data, j.size)
	if err == nil {
		err = j.file.Sync()
	}
	if err != nil {
		if j.truncate() != nil {
			j.dirty = true
		}
		return fmt.Errorf("%w: %w", ErrJournalNotWritten, err)
	}
	j.size += int64(len(data))
	j.next += uint64(len(records))
	j.mu.Lock()
	j.entries = append(j.entries, entries...)
	j.mu.Unlock()
	if j.sink != nil {
		if err := j.sink.Append(j.ctx, data); err != nil {
			j.unconfirmed = &journalBatch{entries: entries, data: data}
			return fmt.Errorf("%w: %w", ErrJournalUnconfirmed, err)
		}
	}
	j.mu.Lock()
	j.durable = len(j.entries)
	j.mu.Unlock()
	j.appended += len(records)
	return nil
}

// truncate cuts the file back to its last durable batch.
func (j *Journal) truncate() error {
	if err := j.file.Truncate(j.size); err != nil {
		return err
	}
	if err := j.file.Sync(); err != nil {
		return err
	}
	j.dirty = false
	return nil
}

func (j *Journal) rewrite(holds JournalHolds) error {
	if j.unconfirmed != nil {
		return fmt.Errorf("%w: a rewrite waits for the store", ErrJournalUnconfirmed)
	}
	j.appended = 0
	kept, dropped, acked, err := keptJournal(j.entries, holds)
	if err != nil {
		return fmt.Errorf("the journal kept every record: %w", err)
	}
	if kept, err = j.withDropped(kept, dropped, acked); err != nil {
		return err
	}
	if kept, err = j.withCheckpoint(j.entries, kept); err != nil {
		return err
	}
	// Lines, not counts: a rewrite that drops no record still records the newest read again where
	// an id or ack it keeps has passed redeliverable (withDropped).
	if slices.EqualFunc(kept, j.entries, func(k, e journalEntry) bool { return bytes.Equal(k.line, e.line) }) {
		return nil
	}
	return j.replace(j.ctx, kept)
}

// withCheckpoint is kept plus the line that holds the journal's highest seq where kept holds no
// line at or above it: the checkpoint that is already the newest line, else a new one at the next
// seq. The new one consumes its seq even where the rewrite then fails, since the store may have
// taken it.
func (j *Journal) withCheckpoint(entries, kept []journalEntry) ([]journalEntry, error) {
	if len(entries) == 0 {
		return kept, nil
	}
	top := entries[len(entries)-1]
	if len(kept) > 0 && kept[len(kept)-1].record.Seq >= top.record.Seq {
		return kept, nil
	}
	if top.record.Kind == JournalCheckpoint {
		return append(kept, top), nil
	}
	checkpoint, err := j.newEntry(JournalRecord{Kind: JournalCheckpoint})
	if err != nil {
		return nil, err
	}
	return append(kept, checkpoint), nil
}

// newEntry is record as the journal's line at the next seq, at record's own time or, where it
// gives none, at now. It consumes that seq even where the line is never written, since the store
// may have taken it.
func (j *Journal) newEntry(record JournalRecord) (journalEntry, error) {
	record.Seq = j.next
	if record.At.IsZero() {
		record.At = time.Now().UTC()
	}
	line, err := json.Marshal(record)
	if err != nil {
		return journalEntry{}, err
	}
	entries, err := parseJournal(append(line, '\n'))
	if err != nil {
		return journalEntry{}, err
	}
	j.next++
	return entries[0], nil
}

// replace syncs entries to a new file, replaces the store's lines, renames the file over the
// journal, then syncs its directory. Once the rename is done it writes to the new file even if
// that sync fails, since writing to the old file then would lose any later append; append then
// writes nothing until a sync of the directory succeeds (dirUnsynced).
func (j *Journal) replace(ctx context.Context, entries []journalEntry) error {
	temp := j.path + ".rewrite"
	if err := os.Remove(temp); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	file, err := j.openFile(temp, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	var data []byte
	for _, entry := range entries {
		data = append(data, entry.line...)
	}
	_, err = file.WriteAt(data, 0)
	if err == nil {
		err = file.Sync()
	}
	if err == nil && j.sink != nil {
		if err = j.sink.Replace(ctx, data); err != nil {
			err = fmt.Errorf("replace the journal's store: %w", err)
		}
	}
	if err == nil {
		err = os.Rename(temp, j.path)
	}
	if err != nil {
		_ = file.Close()
		_ = os.Remove(temp)
		return err
	}
	if j.file != nil {
		_ = j.file.Close()
	}
	j.file, j.size, j.dirty, j.appended = file, int64(len(data)), false, 0
	j.mu.Lock()
	j.entries = entries
	j.durable = len(entries)
	j.mu.Unlock()
	if err := j.syncDir(filepath.Dir(j.path)); err != nil {
		j.dirUnsynced = true
		return fmt.Errorf("%w: %w", errRenameUnsynced, err)
	}
	j.dirUnsynced = false
	return nil
}

func syncJournalDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	err = d.Sync()
	if closeErr := d.Close(); err == nil {
		err = closeErr
	}
	return err
}
