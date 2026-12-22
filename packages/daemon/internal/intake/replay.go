package intake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
)

// replayBatch is the most give-ups one replay claims, all at its start, and then runs one after
// another. Each claim holds for HandlerLimit, ten minutes or more in production, so a hundred
// replays end before the last claim goes stale while each takes under six seconds, as a fact's
// handling does unless one of its reads waits out its AckWait; and the answer, a line per record,
// stays one a person reads. A selector of more open records takes more calls, each answering how
// many are left (ReplayAnswer.Remaining).
const replayBatch = 100

// discardReasonRunes bounds a discard's reason at the bound of a far side's error the record keeps
// (storetext.FarSideErrorRunes): a reason says in a sentence or a link why a message is let go,
// and one longer is refused rather than cut, so the record keeps the whole of what its caller
// wrote.
const discardReasonRunes = storetext.FarSideErrorRunes

// Records is what the replay and the discard of give-ups read of the intake (Consumers.Records):
// the pool the records and every fact are kept in, the consumers' spec, the repositories GitHub
// intake hears now, the decoder's index of the pull requests the issues link (linkIndex), which
// a replay decodes a GitHub event against as a delivery is decoded, and when the notification
// stream the consumers opened was made, the first part of a replayed message's stream position
// (kept.go). Records built by hand hold no index, and a replay through them decodes as one of a
// project whose issues link no pull request; with no stream time, a replayed message's position
// orders before every message of the stream.
//
// Held, where set, says whether admission holds a newer Dispatch row of an issue for the Dispatch
// consumer to catch up (admit's HoldsIssue): a replay of a Dispatch event of such an issue waits
// for the release (ReplayHeldError). The daemon sets it; Consumers.Records leaves it nil.
// Handoff is the answer loop's handler, which a replay of a hand-off the loop's consumer gave up
// hands it to (OpenHandoffs); nil where the loop is off, and such a replay then fails.
type Records struct {
	Pool         store.TxPool
	Spec         ConsumerSpec
	Repositories func() []ghrepo.Repository
	Held         func(issue string) bool
	links        *linkIndex
	created      time.Time
	Handoff      HandoffHandler
}

// GiveUps replays and discards a project's give-ups, the messages the intake gave up and keeps
// whole (record.IntakeFailure). A replay applies the stored message through the handling a live
// delivery takes, with the handlers a live delivery runs, and publishes nothing to the stream, so
// GiveUps needs no NATS; a hand-off the answer loop's consumer gave up, whose consumer is
// handoffs, goes to handoff, the loop's handler, with the token its subject names.
type GiveUps struct {
	pool         store.TxPool
	spec         ConsumerSpec
	repositories func() []ghrepo.Repository
	held         func(issue string) bool
	links        *linkIndex
	created      time.Time
	handlers     []Handler
	handoff      HandoffHandler
	token        string
	handoffs     string
}

// NewGiveUps is the replay and the discard of the give-ups of records' project, a replay applying
// each fact with handlers and handing each hand-off to records' Handoff. It refuses records that
// name no pool or no Repositories.
func NewGiveUps(records Records, handlers ...Handler) (*GiveUps, error) {
	if records.Pool == nil {
		return nil, errors.New("a replay of give-ups needs the Postgres pool they and every fact are kept in")
	}
	if records.Repositories == nil {
		return nil, errors.New("a replay of give-ups needs the repositories GitHub intake hears, which it decodes a GitHub event against")
	}
	spec, err := normalizedSpec(records.Spec)
	if err != nil {
		return nil, err
	}
	token, err := claim.ProjectToken(spec.Project)
	if err != nil {
		return nil, err
	}
	return &GiveUps{pool: records.Pool, spec: spec, repositories: records.Repositories, held: records.Held, links: records.links,
		created: records.created, handlers: handlers, handoff: records.Handoff, token: token, handoffs: handoffConsumerName(token)}, nil
}

// ReplayHeldError is the error of a replay of a Dispatch event of an issue admission holds a newer
// row of for the Dispatch consumer to catch up (Records.Held). The hold waits for the events the
// stream delivers, which apply in their order before the row; a replayed event comes from outside
// that order, and above the record's sequence, which the held row has not yet moved, it would apply
// a move Dispatch has already superseded. So the replay leaves the give-up open with this error,
// answered failed, and a replay after the release finds the record at the row's sequence, which
// fences the event if the row superseded it.
type ReplayHeldError struct{ Issue string }

func (e *ReplayHeldError) Error() string {
	return fmt.Sprintf("admission holds a newer Dispatch row of %s until the Dispatch consumer catches up; replay this give-up after that", e.Issue)
}

// RequestError is a replay or a discard refused for what it asks, before any statement: a
// selector that names neither form or both (record.IntakeSelector.Validate), or a discard whose
// reason is blank or longer than discardReasonRunes.
type RequestError struct{ Err error }

func (e *RequestError) Error() string { return e.Err.Error() }
func (e *RequestError) Unwrap() error { return e.Err }

// ReplayOutcome is how the replay of one give-up ended. Its fact applied, its fact was applied
// already, or the message holds no fact, the handling acknowledging it with no transaction, as a
// hand-off the answer loop dropped with nothing recorded does: each closes the record as the
// record.IntakeClosedHow of the same name. Or it failed, which leaves the record open or
// discarded as it stood, keeping the new error.
type ReplayOutcome string

const (
	ReplayApplied        = ReplayOutcome(record.IntakeApplied)
	ReplayAlreadyApplied = ReplayOutcome(record.IntakeAlreadyApplied)
	ReplayNoFact         = ReplayOutcome(record.IntakeNoFact)
	ReplayFailed         = ReplayOutcome("failed")
)

// ReplayedGiveUp is one record's answer: its id, its consumer and stream sequence, how its replay
// ended, and, for a replay that failed, the error.
type ReplayedGiveUp struct {
	ID        int64
	Consumer  string
	StreamSeq uint64
	Outcome   ReplayOutcome
	Error     string
}

// ReplayAnswer is a replay's answer: each record it took, in stream order, and Remaining, the open
// records of its selector left after it: those its claim did not take, past replayBatch or under
// another replay's claim, and those it took that were open and failed.
type ReplayAnswer struct {
	Replayed  []ReplayedGiveUp
	Remaining int
}

// Replay replays the give-ups selector names, for caller, whom the record keeps as the one who
// closed it: the operator, or the controller's session. It claims them first (ClaimIntakeReplay),
// in a transaction that commits before any apply, so no other replay and no discard takes them
// while this one runs: one id when it is open or discarded, or a consumer's open records at or
// below a stream sequence, in stream order, at most replayBatch. Then it replays each in turn
// (replayOne), going on past one that fails. A replay runs to its end when its caller goes, on a
// context the caller's end does not cancel, so no record it claimed is left to wait for its claim
// to go stale. It refuses a selector Validate refuses (RequestError), and passes on the claim's
// refusals: an id of no give-up of the project (record.ErrIntakeGiveUpNotFound), one a replay
// closed (record.IntakeGiveUpClosedError), and one another replay holds
// (record.ErrIntakeGiveUpBeingReplayed).
func (g *GiveUps) Replay(ctx context.Context, selector record.IntakeSelector, caller string) (ReplayAnswer, error) {
	if err := selector.Validate(); err != nil {
		return ReplayAnswer{}, &RequestError{Err: err}
	}
	// A replay is one entry point of the daemon's pool, with a hold mark of its own, as one
	// message's handling is (consumeMessage).
	ctx = pg.Worker(context.WithoutCancel(ctx), pg.ClassSupervise)
	var claim record.IntakeReplayClaim
	if err := g.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		claim, err = record.NewStore().ClaimIntakeReplay(ctx, tx, g.spec.Project, selector, replayBatch, g.spec.HandlerLimit, g.spec.Clock.Now())
		return err
	}); err != nil {
		return ReplayAnswer{}, err
	}
	answer := ReplayAnswer{Replayed: make([]ReplayedGiveUp, 0, len(claim.Records)), Remaining: claim.Unclaimed}
	for _, given := range claim.Records {
		replayed := g.replayOne(ctx, given, caller)
		if replayed.Outcome == ReplayFailed && given.ClosedAt.IsZero() {
			answer.Remaining++
		}
		answer.Replayed = append(answer.Replayed, replayed)
	}
	return answer, nil
}

// replayOne replays given, which this replay claimed, within HandlerLimit, and answers how it
// ended. The message is decoded against the repositories GitHub intake hears now and the pull
// requests the issues link now, then handled as a live delivery is (handleMessage), with no
// message and no stream position: a Dispatch fact's read-back of the event Dispatch stores
// (readDispatchFact), the read of whether a review's or a settlement's pull request is recorded,
// the preparations, each with the view of Dispatch it reads now, and the review's reads all run as
// they do live, so a late fact is judged against the present. An applied fact and a duplicate
// close the record inside the fact's own transaction (withReplayClose: ApplyFact's, or
// recordDuplicate's for a Dispatch fact recorded already, which is not read back); a message the
// handling acknowledges with no transaction, one that decodes to no fact, and a Dispatch fact whose
// event Dispatch does not store close it in a statement of its own (closeAlone). A Dispatch fact of
// an issue admission holds a newer row of fails with ReplayHeldError and stays open, for a replay
// after the release (Records.Held). A hand-off the answer loop's consumer gave up goes to the loop
// instead (replayHandoff). A failure, a read-back that failed among them, keeps its error (failed).
func (g *GiveUps) replayOne(ctx context.Context, given record.IntakeFailure, caller string) ReplayedGiveUp {
	replayed := ReplayedGiveUp{ID: given.ID, Consumer: given.Consumer, StreamSeq: given.StreamSeq}
	if given.Consumer == g.handoffs {
		return g.replayHandoff(ctx, replayed, given, caller)
	}
	var decoded decodedMessage
	var err error
	if given.Origin == record.IntakeOriginRepair {
		if run, ok := unreadableRunOf(given); ok {
			return g.replayUnreadableRun(ctx, given, run, caller)
		}
		var event repairEvent
		if err := json.Unmarshal(given.Payload, &event); err != nil {
			return g.failed(ctx, replayed, err)
		}
		decoded, _, err = repairFactOf(g.spec, repairItemOf(g.spec, event, given.Payload))
	} else {
		decoded, err = decodeMessage(given.Subject, g.spec.Project, g.repositories(), g.links, given.Payload, g.spec.RankWatch)
	}
	if err != nil {
		return g.failed(ctx, replayed, err)
	}
	if decoded.Fact == nil {
		return g.closeAlone(ctx, replayed, record.IntakeNoFact, caller)
	}
	if err := g.replayHold(decoded.IssueKey); err != nil {
		return g.failed(ctx, replayed, err)
	}
	log := func(level slog.Level, line string, attributes ...any) {
		g.spec.Logger.Log(context.Background(), level, line,
			append(attributes, "subject", storetext.Text(given.Subject), "stream_seq", given.StreamSeq, "replay", given.ID)...)
	}
	work, cancel := context.WithTimeout(withReplayClose(ctx, replayClose{project: g.spec.Project, id: given.ID, by: caller, now: g.spec.Clock.Now}),
		g.spec.HandlerLimit)
	defer cancel()
	var outcome messageOutcome
	if given.Origin == record.IntakeOriginRepair {
		// A repair record's sequence is a Dispatch event id, not a stream position, and no Dispatch
		// fact is kept for a later recording, so it applies as the repair applied it.
		outcome = applyStored(work, log, nil, g.spec, g.pool, decoded, g.handlers)
	} else {
		// The replayed message keeps its stream position, so a kept fact keeps its place in stream
		// order and an opened records its pull request at its own place: the creation time of the
		// stream that stored it, as its record holds it (record.IntakeMessage.StreamCreated), so a
		// message of an earlier stream orders against that stream's kept facts by its sequence. A
		// record that holds none (one written before the column) is ordered as before: a message
		// stored before the stream the consumers opened was made is of an earlier stream, before
		// all of this one, and any other is on this one. A fact it keeps holds the record's message,
		// so a kept review GitHub later reports gone is given up whole again.
		created := given.StreamCreated
		if created.IsZero() {
			created = g.created
			if given.StoredAt.Before(created) {
				created = time.Time{}
			}
		}
		work = withStreamMessage(work, streamMessage{project: g.spec.Project, point: StreamPoint{Created: created, Seq: given.StreamSeq},
			renames: g.spec.Renames, at: g.spec.Clock.Now(), message: func() record.IntakeMessage { return given.IntakeMessage }})
		outcome = handleMessage(work, log, nil, g.spec, g.pool, decoded, g.handlers)
	}
	switch outcome.kind {
	case outcomeNak:
		return g.failed(ctx, replayed, outcome.err)
	case outcomeApplied:
		replayed.Outcome = ReplayApplied
	case outcomeDuplicate:
		logDuplicate(log, decoded, given.Consumer, uint64(given.Deliveries))
		replayed.Outcome = ReplayAlreadyApplied
	case outcomeAcked, outcomeNotStored:
		return g.closeAlone(ctx, replayed, record.IntakeNoFact, caller)
	}
	return replayed
}

func (g *GiveUps) replayHold(issue string) error {
	if issue != "" && g.held != nil && g.held(issue) {
		return &ReplayHeldError{Issue: issue}
	}
	return nil
}

// replayHandoff replays given, a hand-off the answer loop's consumer gave up, as a live delivery
// hands it over (consumeHandoff): decoded and held to its subject, then handed to the loop's
// handler within AckWait. The loop records it in transactions of its own and takes one handed
// off again as a repeat, so the record is closed in a statement of its own after (closeAlone): as
// applied, or as no fact where the loop dropped the hand-off with nothing recorded
// (HandoffHandler's dropped). A daemon whose loop is off has no handler, and the replay fails.
func (g *GiveUps) replayHandoff(ctx context.Context, replayed ReplayedGiveUp, given record.IntakeFailure, caller string) ReplayedGiveUp {
	handoff, err := handoffOn(given.Subject, g.token, given.Payload)
	if err != nil {
		return g.failed(ctx, replayed, err)
	}
	if g.handoff == nil {
		return g.failed(ctx, replayed, errors.New("the answer loop is off, so nothing takes the hand-off"))
	}
	work, cancel := context.WithTimeout(ctx, g.spec.AckWait)
	dropped, err := g.handoff(work, handoff, given.Payload)
	cancel()
	if err != nil {
		return g.failed(ctx, replayed, err)
	}
	if dropped {
		return g.closeAlone(ctx, replayed, record.IntakeNoFact, caller)
	}
	return g.closeAlone(ctx, replayed, record.IntakeApplied, caller)
}

// replayUnreadableRun replays given, the record of run, events of Dispatch's global log no read of
// which answered (unreadableRunMessage). It reads the run alone — one read of the ids the run
// holds, at most a page (readLogPage gives no record a longer run), never the pages past it, so an
// event above the run that the log still cannot read does not fail this replay — and applies each
// of its events but the last as the repair does, each in a transaction of its own that leaves the
// record open (applyRepairEvent), then replays the last as a record of that one event, whose close
// the record takes (replayOne). An event an earlier replay applied is a duplicate by its mark; an
// issue event older than an issue event of its issue the daemon applied is skipped, as the repair
// skips it (repairItem.superseded); an event of this project that does not decode is given up on
// its own record at once and passed over, as a repaired one is, wherever it sits in the run: a
// last event that applies nothing is given up first, and the event before it closes the run's
// record. A read that fails, and an event whose apply fails, leave the record open with that
// error; a run whose every event is gone, skipped or given up is no fact.
func (g *GiveUps) replayUnreadableRun(ctx context.Context, given record.IntakeFailure, run unreadableRun, caller string) ReplayedGiveUp {
	replayed := ReplayedGiveUp{ID: given.ID, Consumer: given.Consumer, StreamSeq: given.StreamSeq}
	page, err := g.spec.ReadDispatchLog(ctx, run.after, int(run.through-run.after))
	if err != nil {
		return g.failed(ctx, replayed, fmt.Errorf("read Dispatch's global log again after event %d: %w", run.after, err))
	}
	events, _, err := decodeLogPage(page, run.after)
	if err != nil {
		return g.failed(ctx, replayed, err)
	}
	var items []repairItem
	for i, event := range events {
		if event.ID > run.through {
			break
		}
		items = append(items, repairItemOf(g.spec, event, page[i]))
	}
	applied, err := appliedIssueSeqs(ctx, g.pool, issueKeysOf(items))
	if err != nil {
		return g.failed(ctx, replayed, err)
	}
	apply := slices.DeleteFunc(items, func(item repairItem) bool {
		return item.superseded(applied)
	})
	// A hold anywhere in the range blocks replay before an earlier event can apply.
	for _, item := range apply {
		if item.kind == issueKind {
			if err := g.replayHold(item.key); err != nil {
				return g.failed(ctx, replayed, err)
			}
		}
	}
	// The record's close comes with the apply of the run's last event that applies something
	// (replayOne), so an event at the end of the run that applies nothing is given up first.
	for len(apply) > 0 {
		last := apply[len(apply)-1]
		if _, fact, err := repairFactOf(g.spec, last); err == nil && fact {
			break
		}
		if err := g.applyRepairEvent(ctx, given, last); err != nil {
			return g.failed(ctx, replayed, err)
		}
		apply = apply[:len(apply)-1]
	}
	for i, item := range apply {
		if i == len(apply)-1 {
			last := given
			last.Payload = item.raw
			return g.replayOne(ctx, last, caller)
		}
		if err := g.applyRepairEvent(ctx, given, item); err != nil {
			return g.failed(ctx, replayed, err)
		}
	}
	return g.closeAlone(ctx, replayed, record.IntakeNoFact, caller)
}

// applyRepairEvent applies item, an event of a run a replay read again, as a repair applies it
// (repairFactOf, applyStored), in a transaction of its own that leaves given's record open. An
// event that is no fact here applies nothing. An event of this project that does not decode is
// noted on its own repair record and given up at once, and one whose apply fails is given up at
// the bound, as a repaired event is (noteRepairFailure): a given-up event answers no error, and
// the replay goes on past it.
func (g *GiveUps) applyRepairEvent(ctx context.Context, given record.IntakeFailure, item repairItem) error {
	decoded, fact, err := repairFactOf(g.spec, item)
	if err == nil && !fact {
		return nil
	}
	if err == nil {
		if err := g.replayHold(decoded.IssueKey); err != nil {
			return err
		}
		log := func(level slog.Level, line string, attributes ...any) {
			g.spec.Logger.Log(context.Background(), level, line,
				append(attributes, "subject", storetext.Text(given.Subject), "event", item.event.ID, "replay", given.ID)...)
		}
		work, cancel := context.WithTimeout(ctx, g.spec.HandlerLimit)
		outcome := applyStored(work, log, nil, g.spec, g.pool, decoded, g.handlers)
		cancel()
		if outcome.kind != outcomeNak {
			return nil
		}
		err = outcome.err
	}
	attempt, givenUp, readErr := repairAttempt(ctx, g.pool, g.spec.Project, given.Consumer, uint64(item.event.ID), item.event.CreatedAt)
	if readErr != nil {
		return readErr
	}
	if givenUp {
		return nil
	}
	gaveUp, writeErr := noteRepairFailure(ctx, g.pool, g.spec, repairEventMessage(g.spec.Project, given.Consumer, item), attempt, err)
	if writeErr != nil {
		return writeErr
	}
	if !gaveUp {
		return fmt.Errorf("apply event %d of the run: %w", item.event.ID, err)
	}
	return nil
}

// closeAlone closes replayed's record as how, in a statement of its own: no fact's transaction
// carries the close, since the replay found no fact in its message, or the answer loop dropped
// its hand-off (record.IntakeNoFact), or the loop applied a hand-off in transactions of its own
// (record.IntakeApplied).
func (g *GiveUps) closeAlone(ctx context.Context, replayed ReplayedGiveUp, how record.IntakeClosedHow, caller string) ReplayedGiveUp {
	var closed bool
	err := g.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		closed, err = record.NewStore().CloseIntakeGiveUp(ctx, tx, g.spec.Project, replayed.ID, how, caller, g.spec.Clock.Now())
		return err
	})
	if err == nil && !closed {
		err = closedByAnotherReplay(replayed.ID)
	}
	if err != nil {
		return g.failed(ctx, replayed, err)
	}
	replayed.Outcome = ReplayOutcome(how)
	return replayed
}

// failed answers replayed as failed with cause, and keeps cause as the record's error, giving
// back the claim (FailIntakeReplay); the record stays open or discarded, as it stood. A write
// that fails is logged, since the answer still says why the replay failed: the record keeps its
// earlier error, and its claim until the claim goes stale.
func (g *GiveUps) failed(ctx context.Context, replayed ReplayedGiveUp, cause error) ReplayedGiveUp {
	replayed.Outcome, replayed.Error = ReplayFailed, cause.Error()
	if err := g.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		_, err := record.NewStore().FailIntakeReplay(ctx, tx, g.spec.Project, replayed.ID, replayed.Error, g.spec.Clock.Now())
		return err
	}); err != nil {
		g.spec.Logger.Warn("intake: the error of a failed replay was not kept; the give-up keeps its earlier error, and its claim until the claim goes stale",
			"record", replayed.ID, "consumer", replayed.Consumer, "stream_seq", replayed.StreamSeq, "replay_error", replayed.Error, "error", err)
	}
	return replayed
}

// Discard closes, as discarded by caller for reason, the open give-ups selector names that no
// replay's live claim holds, and answers the id of each it closed, in stream order. It applies
// nothing, and every row stays in the table with its discard's time, caller and reason, so a
// replay of it by id later undoes a wrong discard. The reason is taken as the store keeps text
// (storetext.Text), and one that is blank, or longer than discardReasonRunes, is refused before
// any statement (RequestError), as is a selector Validate refuses. One id refuses a closed record,
// discarded or replayed (record.IntakeGiveUpClosedError), one a replay holds
// (record.ErrIntakeGiveUpBeingReplayed) and an id of no give-up of the project
// (record.ErrIntakeGiveUpNotFound); the bulk form passes over a claimed record.
func (g *GiveUps) Discard(ctx context.Context, selector record.IntakeSelector, caller, reason string) ([]int64, error) {
	if err := selector.Validate(); err != nil {
		return nil, &RequestError{Err: err}
	}
	reason = storetext.Text(reason)
	if strings.TrimSpace(reason) == "" {
		return nil, &RequestError{Err: errors.New("a discard names its reason")}
	}
	if runes := utf8.RuneCountInString(reason); runes > discardReasonRunes {
		return nil, &RequestError{Err: fmt.Errorf("a discard's reason is at most %d characters, and this one has %d", discardReasonRunes, runes)}
	}
	var ids []int64
	if err := g.write(pg.Worker(ctx, pg.ClassSupervise), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		ids, err = record.NewStore().DiscardIntakeGiveUps(ctx, tx, g.spec.Project, selector, caller, reason, g.spec.HandlerLimit, g.spec.Clock.Now())
		return err
	}); err != nil {
		return nil, err
	}
	return ids, nil
}

// write runs fn in a transaction of its own (store.Transact), bounded at AckWait, the bound each
// of a handling's own reads has: the claim, a close and a kept error are each a statement or two
// on the record.
func (g *GiveUps) write(ctx context.Context, fn func(ctx context.Context, tx pgx.Tx) error) error {
	bounded, cancel := context.WithTimeout(ctx, g.spec.AckWait)
	defer cancel()
	return store.Transact(bounded, g.pool, fn)
}

// replayClose is the give-up whose stored message a replay applies: project's record id, closed by
// the caller by at the time now reads.
type replayClose struct {
	project string
	id      int64
	by      string
	now     func() time.Time
}

type replayCloseKey struct{}

// withReplayClose is ctx carrying replay, for ApplyFact to close the replayed give-up in the
// fact's own transaction (closeReplayed). The close cannot be a transaction of its own held open
// across the apply, since the daemon's pool refuses a second connection under the hold mark the
// replay takes (poolguard.ErrNestedAcquire), and one after the commit, which can fail, would leave the
// fact applied and its record open.
func withReplayClose(ctx context.Context, replay replayClose) context.Context {
	return context.WithValue(ctx, replayCloseKey{}, replay)
}

// closeReplayed closes, in tx, the give-up whose replay ctx carries (withReplayClose), as how:
// applied, or already applied for a duplicate. A context with none, every fact's but a replay's,
// closes nothing. A record no longer open or discarded is one another replay closed, having taken
// this one's claim once it went stale: the error rolls the fact back, and this replay answers
// failed.
func closeReplayed(ctx context.Context, tx pgx.Tx, how record.IntakeClosedHow) error {
	replay, ok := ctx.Value(replayCloseKey{}).(replayClose)
	if !ok {
		return nil
	}
	closed, err := record.NewStore().CloseIntakeGiveUp(ctx, tx, replay.project, replay.id, how, replay.by, replay.now())
	if err != nil {
		return err
	}
	if !closed {
		return closedByAnotherReplay(replay.id)
	}
	return nil
}

// closedByAnotherReplay is the error of a replay whose record another replay closed first.
func closedByAnotherReplay(id int64) error {
	return fmt.Errorf("give-up %d was closed by another replay while this one ran", id)
}
