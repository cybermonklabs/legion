package cistore

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

const evidenceKind = "ci-source"

// evidenceValue is one source series of a head, at its key src.<series> (D3): the head's current
// evidence, the current revision it owes (Seq, LowestSeq, Complete and AnswersRead, with the
// record), at most one kept revision's frozen text (Kept), the current revision's frozen text once
// its first send began (SentText), with the sending state that first send began (Sent), and the
// head's transition ledger as of the source change that wrote it. A revision's text is encoded once,
// at the first of its first send (Store.freezeSend) and its move to the kept slot
// (sourceTransition), and from then on every send publishes those bytes and the kept slot takes
// them as they are. The value is stored framed in its parts (frameSource): its JSON without the
// sending state and the texts, compressed, the kept text as sent, the sending state compressed, and
// the first-send text as sent. The value is never shared with an older settlement-record reader. No
// source payload is kept in Store: each mutation reads the leader afresh.
type evidenceValue struct {
	Kind   string `json:"kind"`
	Series string `json:"series"`
	// Seq is the sequence of the head's newest change, the current revision's, and LowestSeq the
	// first change the current revision carries: a change that joins the revision advances Seq
	// alone (D3).
	Seq       uint64                `json:"seq"`
	LowestSeq uint64                `json:"lowest_seq"`
	Complete  bool                  `json:"complete"`
	Record    cievidence.Record     `json:"record"`
	Read      *cievidence.ReadPoint `json:"read,omitempty"`
	// Equal reads leave the model's source projection unchanged. Their completed
	// read horizons still order a delayed, differing read answer by CompareRun.
	EqualReads       map[int64]cievidence.ReadPoint `json:"equal_reads,omitempty"`
	Suites           map[string]evidenceSuite       `json:"suites,omitempty"`
	TerminalStatuses []cievidence.Status            `json:"terminal_statuses,omitempty"`
	// HeldStatuses names each context whose newest status the bridge took from a pull request's
	// record the build before wrote, which keeps no GitHub id or creator of it (bridgeStatus): a
	// read answer's status of the context, or an observation's, ends the hold. Until then no
	// revision carries it and the record is not complete, as for a held run.
	HeldStatuses []string `json:"held_statuses,omitempty"`
	// AskReason is why the head owes a whole read (sourceTransition, askForHeldRuns), "" where it
	// owes none. While the head asks it (readToAsk), each source write of the head renews its read
	// request of the contract, changed or not (changeEvidence), so a write whose renewal failed
	// renews it when its input is given again.
	AskReason string `json:"ask_reason,omitempty"`
	// ReadDeferred says the read AskReason names is owed and asked for by no request: commit
	// statuses that name no pull request, a `status` webhook's (recordStatus), made the series and
	// no pull request has been named since. Most commits a CI service reports on are no pull
	// request's head, so a read asked for such a status would spend the GitHub App's budget on a head
	// nothing settles. A later write that names no pull request either, such as a workflow run's
	// event (recordSuite), keeps it while the bucket holds no pull request's record of the head, and
	// so does a status whose delivery lists branches that contain the head and none at it
	// (statusOffBranchHeads) whatever records the bucket holds; the head's first other source write
	// that names a pull request, or that finds such a record, ends it (settleDeferredRead), and so
	// does each change of AskReason outside that write's settling (askForHeldRuns, recordAnswer,
	// RecordUnreadable). It is set only beside a reason.
	ReadDeferred bool `json:"read_deferred,omitempty"`
	// AnswersRead says a change the current revision carries was a read answer's (RecordAnswer,
	// RecordPartialAnswer, RecordUnreadable).
	AnswersRead bool `json:"answers_read,omitempty"`
	// Unreadable is why the newest answer of a read request read GitHub not whole, cut to
	// maxUnreadableBytes: GitHub's answer for a head the App cannot read, or the limit the read
	// reached (RecordUnreadable), or each list of the head the read did not take
	// (RecordPartialAnswer). While it is set the record is not complete; a whole read answer clears
	// it (RecordAnswer).
	Unreadable string `json:"unreadable,omitempty"`
	// Guards is the series' guard record of each check run a pull request's record could pass with no
	// read settling it (runGuard): a run its record's marker names (RecordExt.UnresolvedRuns), and,
	// where the build before wrote the record last and the head had no active evidence or the series
	// had neither bridged nor written that pull request's record, every run of it (Option X). One
	// entry per run the record holds, kept for the series' life, and gone with it: a series made again
	// holds none, so each marker and each record of the build before seeds its runs again at that
	// series' version. It is no field of cievidence: no revision carries it.
	Guards map[int64]runGuard `json:"guards,omitempty"`
	// BridgedPulls is the number of each pull request whose record a change of the series that
	// committed bridged (bridge), in pull request order, gone with the series. With the pull requests
	// this build's writes of the series wrote (written), it is what the series knows of each record:
	// a record of the build before of any other pull request may predate the series, so Option X
	// guards its runs (bridgeRecord).
	BridgedPulls []string `json:"bridged_pulls,omitempty"`
	// written is the number of each pull request whose record this build wrote after a change of the
	// series committed, as the series' written key held it when the value was read (writtenKey). It is
	// kept apart from the value: a change of the evidence would move the series' deadline.
	written []string
	// LegacyGuardAt is, in Unix nanoseconds on the store's clock, the earliest start of the head's
	// standing constraints -- a live guard (runGuard.At), an unresolved run (UnresolvedAt) or a
	// standing whole-read hold (HoldAt) -- 0 where none stands (settleGuards). It moves to the next
	// earliest start once the constraint it dates ends while another stands, so the oldest age a
	// gauge reads is never measured from a constraint that ended.
	LegacyGuardAt int64 `json:"legacy_guard_at,omitempty"`
	// LegacyGuardUnreadable says a RecordUnreadable answer whose boundary covers the version of every
	// standing constraint of the head found it standing (constraintsCoveredBy): no read of GitHub
	// returns what it waits on, so the head stays held, asks no read for its guards and its hold
	// (askForHeldRuns) and waits for its series' expiry. RecordAnswer and RecordPartialAnswer clear
	// it, and so does the end of the head's last constraint. Unreadable, which RecordPartialAnswer
	// sets too, never stands for it.
	LegacyGuardUnreadable bool `json:"legacy_guard_unreadable,omitempty"`
	// UnresolvedAt is when, in Unix nanoseconds on the store's clock, each run the record holds
	// unresolved became so in the series (settleGuards), one entry per such run, gone once a read
	// settles it.
	UnresolvedAt map[int64]int64 `json:"unresolved_at,omitempty"`
	// guardSeeded is why the transition that made this value seeded a guard (seedGuard), "" where it
	// seeded none.
	guardSeeded string
	// dated is the standing constraint whose start the transition that made this value moved
	// LegacyGuardAt to, from 0 or from a constraint that ended (settleGuards), nil where it moved
	// none: the line logged once the transition commits (changeSource).
	dated *standing
	// FirstSeq is the version of the series' first change, S1: no read begun before it read
	// anything this series holds.
	FirstSeq uint64 `json:"first_seq,omitempty"`
	// BridgedAt is S1 once the series bridged a pull request's record that predates it (bridgeRecord),
	// the anchor of the whole-read hold: that record's runs, and the runs it dropped, come from a
	// series this one cannot read, so a completed skipped primary of the series could stand over a
	// lower run that failed and that this series never saw. 0 where it bridged none.
	BridgedAt uint64 `json:"bridged_at,omitempty"`
	// WholeReadAt is the boundary of the first RecordAnswer or RecordPartialAnswer the series took
	// with a boundary at or above FirstSeq: each lists the head's check runs whole, so after it no
	// run the series holds is one it cannot read and the whole-read hold holds nothing.
	WholeReadAt uint64 `json:"whole_read_at,omitempty"`
	// HoldAt is when, in Unix nanoseconds on the store's clock, the whole-read hold first held a
	// completed skipped primary of the series (holdsWholeRead), 0 where it has not, or where the
	// answer that released it came since: the hold stands from then until that answer.
	HoldAt int64 `json:"hold_at,omitempty"`
	// LowerBounds names each run the series knows only from a pull request's record that showed it
	// in progress with no conclusion, a display rather than a source observation (bridgeDisplay):
	// the run is held at queued with no time, and its entry here is the earliest version that
	// bridged it, b. A source observation or read of queued or a later status confirms it, and a
	// read answer whose boundary is at or above b replaces it at any status (takeRun); a display
	// of it again changes nothing, so b stays the earliest. One entry per run, gone with the series.
	// It is no field of cievidence: no revision carries it, and no CheckRun's Seq holds b.
	LowerBounds map[int64]uint64 `json:"lower_bounds,omitempty"`
	// LastFull is, for each run whose working state a source fact without R2's fields (a completed
	// entry of a record the build before wrote) moved on from a state the series held whole, that
	// whole state: each revision carries it in the held run's place (revisionRecord), never a run of
	// the new status with the old output, so a run a revision carried does not drop out of the
	// next. A source observation or read that gives the run whole again ends it (takeRun), and the
	// series' end ends all of it. One entry per run, within the value's stored bounds: a change
	// that keeps one past them is refused, never kept by dropping the row (encodeEvidence).
	LastFull map[int64]cievidence.CheckRun `json:"last_full,omitempty"`
	// CarriedConflicts names each concluded run a pull request's record carried that the series
	// took as a second completed observation of its run (takeCarried), by run id and exact
	// conclusion, sorted: a record that carries one again changes nothing, also after a read settled
	// the run. Entries stay for the series' life, within the value's stored bounds, and go with it.
	CarriedConflicts []carriedConflict `json:"carried_conflicts,omitempty"`
	// Unmendable names, sorted, each held run of the record that a read answer covering it could
	// not make whole (markUnmendable): one it returned without a field GitHub never gives it, or a
	// verdict-named one it left out. Such a run asks no read of its fields (askForHeldRuns); it
	// stays held, so no revision carries it and the record stays not complete, and its unresolved
	// state and guard still ask theirs. A whole state of the run ends its entry (takeRun). It is no
	// field of cievidence: no revision carries it.
	Unmendable []int64 `json:"unmendable,omitempty"`
	// Kept is the one revision the head owes besides the current one: its range and its text,
	// frozen when a change replaced it as the current revision (D3, healthy changes). It is kept
	// until a change finds it acknowledged.
	Kept *keptRevision `json:"kept,omitempty"`
	// Ledger is the head's ledger as of the source change that wrote this value (headLedger); a
	// first send that wrote it carries its own in Sent.
	Ledger headLedger `json:"ledger"`
	// Sent is the head's sending state as a transition that wrote this value left it, nil where the
	// sending key holds the newest: the first send of the current revision commits it here, beside
	// the revision's frozen text, under the head fence, and a source change carries it on while no
	// write of the sending key followed (headSnapshot.carriedSent). The value stores it as a part
	// of its own, not in its JSON (frameSource).
	Sent *sentValue `json:"-"`
	// SentText is the current revision's text once its first send began: the exact bytes the
	// store's encoder wrote at that first send, compressed, which it and every send again publish
	// and which the kept slot takes as they are when a change replaces the revision. The value
	// stores it beside its record, not in its JSON (frameSource).
	SentText []byte `json:"-"`
}

// runGuard is a source series' guard record of one check run (evidenceValue.Guards): Seq, the
// version that seeded it, and Covered, the boundary of the read answer that cleared it, 0 while the
// guard is live. A live guard projects its run in progress with no conclusion, so no settlement
// passes it. Only a read answer that returns the run with a boundary at or above Seq clears it
// (clearGuard); a cleared record stays as the series' proof of the run, so no marker and no record
// of the build before seeds it again within the series.
type runGuard struct {
	Seq     uint64 `json:"seq"`
	Covered uint64 `json:"covered,omitempty"`
	// At is when, in Unix nanoseconds on the store's clock, the guard began standing
	// (settleGuards), and Why the reason it was seeded for (guardByMarker and the others).
	At  int64  `json:"at,omitempty"`
	Why string `json:"why,omitempty"`
}

// keptRevision is a revision a source series keeps besides its current one: its inclusive range
// and its text, which no later change rewrites. The text is the exact bytes the store's encoder
// wrote, compressed, once, at the revision's first send or its move to the kept slot, whichever came
// first, which each send of the revision publishes; the value stores it beside its record, not in
// its JSON (frameSource).
type keptRevision struct {
	Seq       uint64 `json:"seq"`
	LowestSeq uint64 `json:"lowest_seq"`
	Text      []byte `json:"-"`
}

type evidenceSuite struct {
	Suite
	WorkflowEvent string `json:"workflow_event,omitempty"`
}

// WithEvidenceBucket supplies an already-open evidence bucket. With it, every
// write goes into the head's evidence record and the record of the pull request
// it names is derived from that (writeHead). With none, the store folds each
// pull request's record by the build before's rules alone. Open never provisions
// evidence storage; the caller owns its readiness and lifetime.
func WithEvidenceBucket(kv bus.KeyValue) Option {
	return func(o *openOpts) { o.evidence = kv }
}

// WithWriterEvidenceBucket supplies the same evidence bucket to Dispatch's writer.
func WithWriterEvidenceBucket(kv bus.KeyValue) WriterOption {
	return func(o *writerOpts) { o.evidence = kv }
}

func evidencePrefix(head cievidence.Head) string {
	return "head." + cievidence.Segment(head.Owner) + "." + cievidence.Segment(head.Repo) + "." + cievidence.Segment(head.SHA) + "."
}

func evidenceFilter(head cievidence.Head) string {
	return evidenceSubject(head, ">")
}

// evidenceSubject is the subject of key, one key of head's state (sourceKeyPrefix, sentKey), in the
// evidence bucket's stream.
func evidenceSubject(head cievidence.Head, key string) string {
	return "$KV." + cievidence.EvidenceBucketName + "." + evidencePrefix(head) + key
}

// evidenceStream is the stream that holds the evidence bucket.
const evidenceStream = "KV_" + cievidence.EvidenceBucketName

// leaderMessage is a message of the evidence bucket's stream as its leader's STREAM.MSG.GET answers
// it: its subject, its stream sequence, its data and when the leader stored it.
type leaderMessage struct {
	Subject  string    `json:"subject"`
	Sequence uint64    `json:"seq"`
	Data     []byte    `json:"data"`
	Time     time.Time `json:"time"`
}

// lastOnLeader is the last message of the evidence bucket's stream on filter, a subject or a subject
// pattern, as the stream's leader holds it, and false where it holds none. It uses STREAM.MSG.GET,
// not a direct get: a direct get may be answered by a replica behind the leader.
// jetstream.Stream.GetLastMsgForSubject chooses a direct get on an AllowDirect bucket and offers no
// leader-only option. It keeps the response's JetStream API error, with its numeric error code.
func (s *Store) lastOnLeader(ctx context.Context, filter string) (leaderMessage, bool, error) {
	return s.msgOnLeader(ctx, struct {
		LastFor string `json:"last_by_subj"`
	}{filter})
}

// seqOnLeader is the message at the stream sequence seq of the evidence bucket's stream as its
// leader holds it, and false where it holds none there: a later write of its key replaced it.
func (s *Store) seqOnLeader(ctx context.Context, seq uint64) (leaderMessage, bool, error) {
	return s.msgOnLeader(ctx, struct {
		Seq uint64 `json:"seq"`
	}{seq})
}

// msgOnLeader is the answer of the evidence bucket's stream leader's STREAM.MSG.GET to request.
// A request sent during an election can be left unanswered even after the new leader serves.
// ReadAgain sends that read again within ctx, using the bus's measured adaptive read limits.
func (s *Store) msgOnLeader(ctx context.Context, request any) (leaderMessage, bool, error) {
	js := s.evidence.Streams()
	opts := js.Options()
	prefix := opts.APIPrefix
	if opts.Domain != "" {
		prefix = "$JS." + opts.Domain + ".API"
	}
	if prefix == "" {
		prefix = "$JS.API"
	}
	body, err := json.Marshal(request)
	if err != nil {
		return leaderMessage{}, false, err
	}
	subject := strings.TrimSuffix(prefix, ".") + ".STREAM.MSG.GET." + evidenceStream
	msg, err := bus.ReadAgain(ctx, s.logger.Slog(), subject, func() (*nats.Msg, error) {
		return js.Conn().RequestWithContext(ctx, subject, body)
	})
	if err != nil {
		return leaderMessage{}, false, err
	}
	var response struct {
		Error   *jetstream.APIError `json:"error"`
		Message *leaderMessage      `json:"message"`
	}
	if err := json.Unmarshal(msg.Data, &response); err != nil {
		return leaderMessage{}, false, fmt.Errorf("cistore: decode head leader response: %w", err)
	}
	if response.Error != nil {
		if response.Error.ErrorCode == jetstream.JSErrCodeMessageNotFound {
			return leaderMessage{}, false, nil
		}
		return leaderMessage{}, false, response.Error
	}
	if response.Message == nil || response.Message.Sequence == 0 {
		return leaderMessage{}, false, jetstream.ErrInvalidJetStreamResponse
	}
	return *response.Message, true, nil
}

// readEvidence is head's current source series as the stream's leader holds it, with the stream
// sequence of its message, or the zero value and 0 where the head has none: no source series, or
// only its series' expiry receipt, which holds no evidence. The value carries the series' written
// key as the leader held it after (written).
func (s *Store) readEvidence(ctx context.Context, head cievidence.Head) (evidenceValue, uint64, error) {
	msg, ok, err := s.lastOnLeader(ctx, evidenceSubject(head, sourceKeyPrefix+">"))
	if err != nil || !ok {
		return evidenceValue{}, 0, err
	}
	value, receipt, _, err := decodeHeadSource(head, msg)
	if err != nil || receipt != nil {
		return evidenceValue{}, 0, err
	}
	written, ok, err := s.lastOnLeader(ctx, evidenceSubject(head, writtenKey(value.Series)))
	if err != nil {
		return evidenceValue{}, 0, err
	}
	if ok {
		if value.written, err = decodeWritten(head, written); err != nil {
			return evidenceValue{}, 0, err
		}
	}
	return value, msg.Sequence, nil
}

// decodeHeadSource is msg, a message of head's source keys: its source series, with its record and
// its sending state decompressed and its texts as stored (inflateSource), and its compressed record
// as stored; or, where its record is an expiry receipt (receiptKind), that receipt (decodeReceipt). A
// value that is not the frame this build writes, or whose record or sending state does not
// decompress within cievidence.DecodedRevisionBytes, is refused with a *valueError; one whose parts
// do not agree with its record (a kept text where it keeps no revision, a first-send text where its
// sending state began no send of its current revision, or the other way about) is refused too.
func decodeHeadSource(head cievidence.Head, msg leaderMessage) (evidenceValue, *expiredReceipt, []byte, error) {
	record, sending, frame, err := inflateSource(msg.Data)
	if err != nil {
		return evidenceValue{}, nil, nil, fmt.Errorf("cistore: decode evidence of %s at %s: %w", head, msg.Subject, err)
	}
	var kind struct {
		Kind string `json:"kind"`
	}
	if err := json.Unmarshal(record, &kind); err != nil {
		return evidenceValue{}, nil, nil, fmt.Errorf("cistore: decode evidence of %s: %w", head, err)
	}
	if kind.Kind == receiptKind {
		receipt, err := decodeReceipt(head, msg, record, frame)
		return evidenceValue{}, receipt, nil, err
	}
	var value evidenceValue
	if err := json.Unmarshal(record, &value); err != nil {
		return evidenceValue{}, nil, nil, fmt.Errorf("cistore: decode evidence of %s: %w", head, err)
	}
	if sending != nil {
		var sent sentValue
		if err := json.Unmarshal(sending, &sent); err != nil || sent.Kind != sentKind || sent.Series != value.Series {
			return evidenceValue{}, nil, nil, fmt.Errorf("cistore: invalid sending state in the source evidence of %s at %s", head, msg.Subject)
		}
		value.Sent = &sent
	}
	if value.Kind != evidenceKind || value.Series == "" || value.Record.Head != head || msg.Subject != evidenceSubject(head, sourceKeyPrefix+value.Series) ||
		(value.Kept != nil) != (len(frame.kept) > 0) || value.sendBegun() != (len(frame.sent) > 0) {
		return evidenceValue{}, nil, nil, fmt.Errorf("cistore: invalid source evidence of %s at %s", head, msg.Subject)
	}
	if value.Kept != nil {
		value.Kept.Text = frame.kept
	}
	if len(frame.sent) > 0 {
		value.SentText = frame.sent
	}
	return value, nil, frame.record, nil
}

// sendBegun reports whether the sending state value carries began the first send of its current
// revision: the state the first-send transition wrote beside the revision's text (Store.freezeSend).
func (value evidenceValue) sendBegun() bool {
	return value.Sent != nil && value.Sent.Sending != nil && *value.Sent.Sending == owedRange{value.LowestSeq, value.Seq}
}

// RecordAnswer folds a whole GitHub read, including its source boundary and read
// time. It commits even if every run is Equal: the version answers that read.
// It names no pull request, so it writes no pull request's record (writeAnswer):
// the next write that names one derives that record from the evidence record.
// It answers the sequence of the version it committed and whether that version's
// record is complete: a run or a status the read did not answer stays held. It
// renews the head's read request only for a cause newer than the boundary
// (recordAnswer).
func (w *Writer) RecordAnswer(ctx context.Context, answer cievidence.ReadAnswer) (uint64, bool, error) {
	return w.store.RecordAnswer(ctx, answer)
}

func (s *Store) RecordAnswer(ctx context.Context, answer cievidence.ReadAnswer) (uint64, bool, error) {
	return s.recordAnswer(ctx, answer, "")
}

// RecordPartialAnswer folds a read of GitHub that read the head's check runs whole but not each of
// its other lists, as RecordAnswer folds a whole one, and keeps cause, which names each list the
// read did not take, cut to maxUnreadableBytes (RecordUnreadable): the version answers the read and
// is not complete, since no whole read made it. It answers the sequence of the version it
// committed.
//
// Every writer of a partial answer must have listed every page of the head's check runs and check
// suites, and the answer must carry every check run that listing gave, under the same App rule as a
// whole answer: it may leave out only the head's commit statuses or its workflow runs' events. A
// failure of either check listing is the read's error, never a partial answer. The whole-read hold
// is released by a partial answer at or above the series' first version for that reason alone
// (recordAnswer): an answer that could leave out a listed check run must not release it.
func (w *Writer) RecordPartialAnswer(ctx context.Context, answer cievidence.ReadAnswer, cause string) (uint64, error) {
	if cause == "" {
		return 0, fmt.Errorf("cistore: a partial read answer of %s names no cause", answer.Head)
	}
	seq, _, err := w.store.recordAnswer(ctx, answer, cutCause(cause))
	return seq, err
}

// recordAnswer is RecordAnswer, and RecordPartialAnswer where unread, the cause the record keeps
// (evidenceValue.Unreadable), names the lists the read did not take. The answer discharges every
// read the head owed for a cause its boundary covers, held and not-complete results included, so
// Dispatch's delete of the request it listed leaves none; it renews the request only where the change
// that committed holds a cause newer than its boundary (writeAnswer) and the head still owes a read
// once the answer is folded in (renewAfterAnswer). It clears the guard of each run it returns whose
// version its boundary covers (clearGuard), whole or partial, and clears LegacyGuardUnreadable.
// Where its boundary is at or above the series' first version, it is the series' whole read: it
// releases the whole-read hold (WholeReadAt), since it read every run the series could not. Any
// remaining live guard keeps the head owing a read. A run it returns still lacking a field, or a
// held verdict-named run it leaves out, is marked as one no read can make whole (markUnmendable),
// which stops only the read of that run's fields; each run it newly marks is logged once, at INFO,
// `ci check run no read can make whole`, with the head's repository and SHA, the run and the field.
func (s *Store) recordAnswer(ctx context.Context, answer cievidence.ReadAnswer, unread string) (uint64, bool, error) {
	if answer.Read.ReadAt.IsZero() {
		return 0, false, fmt.Errorf("cistore: a read answer of %s has no read time", answer.Head)
	}
	var marked []unmendableRun
	value, newer, err := s.writeAnswer(ctx, answer.Head, answer.Read.Boundary, func(value *evidenceValue, seq uint64, _ bool) bool {
		before := value.heldSeqs()
		point := answer.Read
		for _, run := range answer.CheckRuns {
			run.Read = &point
			value.takeRun(run, seq)
			value.clearGuard(run.ID, answer.Read.Boundary)
		}
		for _, status := range answer.Statuses {
			value.takeStatus(status, true)
		}
		if value.Read == nil || !answer.Read.ReadAt.Before(value.Read.ReadAt) {
			point := answer.Read
			value.Read = &point
		}
		if value.WholeReadAt == 0 && answer.Read.Boundary >= value.FirstSeq {
			value.WholeReadAt, value.HoldAt = answer.Read.Boundary, 0
		}
		value.AskReason, value.ReadDeferred, value.LegacyGuardUnreadable = "", false, false
		value.AnswersRead = true
		value.Unreadable = unread
		marked = value.markUnmendable(answer, before)
		value.askForHeldRuns()
		return true
	})
	if err != nil {
		return value.Seq, value.Complete, err
	}
	for _, m := range marked {
		s.logger.Slog().Info("ci check run no read can make whole", "repo", answer.Head.Owner+"/"+answer.Head.Repo, "sha", answer.Head.SHA,
			"run", m.run.ID, "name", m.run.Name, "field", m.field, "record_seq", value.Seq)
	}
	return value.Seq, value.Complete, s.renewAfterAnswer(ctx, answer.Head, value, newer)
}

// renewAfterAnswer renews head's read request (renewAsk) after an answer whose committed change,
// value, holds a cause newer than the answer's boundary (newer, writeAnswer) and leaves the head
// owing a read, within RecordWait. A renewal that fails is the answer's error: its change stays
// committed, and Dispatch, answered an error, keeps the request it listed for another read.
func (s *Store) renewAfterAnswer(ctx context.Context, head cievidence.Head, value evidenceValue, newer bool) error {
	reason := value.readToAsk()
	if !newer || reason == "" {
		return nil
	}
	ctx, cancel := s.clock.WithTimeout(ctx, RecordWait)
	defer cancel()
	if err := s.renewAsk(ctx, head, reason, value.Seq, true); err != nil {
		return fmt.Errorf("cistore: the answer of %s committed %d with a cause newer than its boundary, and its read request was not renewed: %w", head, value.Seq, err)
	}
	return nil
}

// maxUnreadableBytes bounds the cause an answer of a read request that read GitHub not whole keeps
// (evidenceValue.Unreadable), so a source series' own fields stay within their sized bound
// (maxSourceMetadataBytes): GitHub's answer, which names its status and a bounded body, or the limit
// a read reached, each fits.
const maxUnreadableBytes = 256

// cutCause is cause cut to maxUnreadableBytes, at a character's boundary.
func cutCause(cause string) string {
	if len(cause) > maxUnreadableBytes {
		cause = strings.ToValidUTF8(cause[:maxUnreadableBytes], "")
	}
	return cause
}

// RecordUnreadable answers a read request of head that no read of GitHub answers whole (D5): GitHub
// refused the head, and cause names its answer, or the read reached a limit no read passes, and
// cause names the limit. boundary is the head's evidence sequence the answer read before it read
// GitHub (EvidenceSeq), never one read after the failure. It commits a version of the head's record
// as it stands, which answers the read, so its revision is marked answers_read and is not complete.
// Where the change that commits holds no cause newer than boundary (writeAnswer), the version
// discharges every read the head owed and asks none again: its record owes none. Where it holds one,
// the record keeps the read the head owed, and any its own bridge took in, and the request is renewed
// (renewAfterAnswer), so Dispatch's delete at the revision it listed leaves it. The record keeps
// cause, cut to maxUnreadableBytes, and stays not complete until a whole read answers it
// (RecordAnswer). It takes no run's state, so it clears no guard and releases no whole-read hold;
// where its boundary covers the version of every standing constraint of the head
// (constraintsCoveredBy), it marks the head LegacyGuardUnreadable, which asks no read for those
// constraints again. It names no pull request, as RecordAnswer does, and answers the sequence of the
// version it committed.
func (w *Writer) RecordUnreadable(ctx context.Context, head cievidence.Head, boundary uint64, cause string) (uint64, error) {
	if cause == "" {
		return 0, fmt.Errorf("cistore: an answer of %s that read GitHub not whole names no cause", head)
	}
	cause = cutCause(cause)
	value, newer, err := w.store.writeAnswer(ctx, head, boundary, func(value *evidenceValue, _ uint64, newer bool) bool {
		if !newer {
			value.AskReason, value.ReadDeferred = "", false
		}
		if value.constraintsCoveredBy(boundary) {
			value.LegacyGuardUnreadable = true
		}
		value.AnswersRead = true
		value.Unreadable = cause
		return true
	})
	if err != nil {
		return value.Seq, err
	}
	return value.Seq, w.store.renewAfterAnswer(ctx, head, value, newer)
}

// EvidenceSeq is the sequence of head's evidence record as the stream's leader holds it now, 0
// where the store holds no record of the head or the writer has no evidence bucket: a read answer's
// snapshot boundary, read before its read of GitHub begins (cievidence.ReadPoint), within ctx and
// RecordWait.
func (w *Writer) EvidenceSeq(ctx context.Context, head cievidence.Head) (uint64, error) {
	if !w.store.evidence.Opened() {
		return 0, nil
	}
	ctx, cancel := w.store.clock.WithTimeout(ctx, RecordWait)
	defer cancel()
	value, _, err := w.store.readEvidence(ctx, head)
	return value.Seq, err
}

// ReadAnswerOf is a whole read of head from GitHub as the contract's read answer: each check run
// and each commit status GitHub answered, mapped as an observation of them is folded, where the
// read stands (read). Its runs and statuses are each mapped through
// contracts.GithubCIObservation and contracts.GithubStatusObservation by the caller, which leaves
// out what it records of no head.
func ReadAnswerOf(head cievidence.Head, read cievidence.ReadPoint, runs []contracts.CIObservation, statuses []contracts.StatusObservation) cievidence.ReadAnswer {
	answer := cievidence.ReadAnswer{Head: head, Read: read, CheckRuns: make([]cievidence.CheckRun, 0, len(runs)), Statuses: make([]cievidence.Status, 0, len(statuses))}
	for _, run := range runs {
		answer.CheckRuns = append(answer.CheckRuns, evidenceRun(run))
	}
	for _, status := range statuses {
		answer.Statuses = append(answer.Statuses, evidenceStatus(status))
	}
	return answer
}

// parseEvidenceTime keeps GitHub's absent or null time as zero, not arrival time.
func parseEvidenceTime(value string) time.Time {
	at, _ := time.Parse(time.RFC3339Nano, value)
	return at
}
