package intake

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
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

const replayBatch = 100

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

func (g *GiveUps) replayOne(ctx context.Context, given record.IntakeFailure, caller string) ReplayedGiveUp {
	replayed := ReplayedGiveUp{ID: given.ID, Consumer: given.Consumer, StreamSeq: given.StreamSeq}
	if given.Consumer == g.handoffs {
		return g.replayHandoff(ctx, replayed, given, caller)
	}
	decoded, err := decodeMessage(given.Subject, g.spec.Project, g.repositories(), g.links, given.Payload, g.spec.RankWatch)
	if err != nil {
		return g.failed(ctx, replayed, err)
	}
	if decoded.Fact == nil {
		return g.closeAlone(ctx, replayed, record.IntakeNoFact, caller)
	}
	if decoded.IssueKey != "" && g.held != nil && g.held(decoded.IssueKey) {
		return g.failed(ctx, replayed, &ReplayHeldError{Issue: decoded.IssueKey})
	}
	log := func(level slog.Level, line string, attributes ...any) {
		g.spec.Logger.Log(context.Background(), level, line,
			append(attributes, "subject", storetext.Text(given.Subject), "stream_seq", given.StreamSeq, "replay", given.ID)...)
	}
	work, cancel := context.WithTimeout(withReplayClose(ctx, replayClose{project: g.spec.Project, id: given.ID, by: caller, now: g.spec.Clock.Now}),
		g.spec.HandlerLimit)
	defer cancel()
	created := given.StreamCreated
	if created.IsZero() {
		created = g.created
		if given.StoredAt.Before(created) {
			created = time.Time{}
		}
	}
	work = withStreamMessage(work, streamMessage{project: g.spec.Project, point: StreamPoint{Created: created, Seq: given.StreamSeq},
		renames: g.spec.Renames, at: g.spec.Clock.Now(), message: func() record.IntakeMessage { return given.IntakeMessage }})
	outcome := handleMessage(work, log, nil, g.spec, g.pool, decoded, g.handlers)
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

func (g *GiveUps) write(ctx context.Context, fn func(ctx context.Context, tx pgx.Tx) error) error {
	bounded, cancel := context.WithTimeout(ctx, g.spec.AckWait)
	defer cancel()
	return store.Transact(bounded, g.pool, fn)
}

type replayClose struct {
	project string
	id      int64
	by      string
	now     func() time.Time
}

type replayCloseKey struct{}

func withReplayClose(ctx context.Context, replay replayClose) context.Context {
	return context.WithValue(ctx, replayCloseKey{}, replay)
}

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

func closedByAnotherReplay(id int64) error {
	return fmt.Errorf("give-up %d was closed by another replay while this one ran", id)
}
