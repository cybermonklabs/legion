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
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/subjectforms"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
)

const replayBatch = 100

const discardReasonRunes = storetext.FarSideErrorRunes

type Records struct {
	Pool    store.TxPool
	Spec    ConsumerSpec
	Held    func(issue string) bool
	Handoff HandoffHandler
}

type GiveUps struct {
	pool     store.TxPool
	spec     ConsumerSpec
	held     func(issue string) bool
	handlers []Handler
	handoff  HandoffHandler
	token    string
	handoffs string
}

func NewGiveUps(records Records, handlers ...Handler) (*GiveUps, error) {
	if records.Pool == nil {
		return nil, errors.New("a replay of give-ups needs the Postgres pool they and every fact are kept in")
	}
	spec, err := normalizedSpec(records.Spec)
	if err != nil {
		return nil, err
	}
	token, err := claim.ProjectToken(spec.Project)
	if err != nil {
		return nil, err
	}
	return &GiveUps{pool: records.Pool, spec: spec, held: records.Held,
		handlers: handlers, handoff: records.Handoff, token: token, handoffs: handoffConsumerName(token)}, nil
}

type ReplayHeldError struct{ Issue string }

func (e *ReplayHeldError) Error() string {
	return fmt.Sprintf("admission holds a newer Dispatch row of %s until the Dispatch consumer catches up; replay this give-up after that", e.Issue)
}

type RequestError struct{ Err error }

func (e *RequestError) Error() string { return e.Err.Error() }
func (e *RequestError) Unwrap() error { return e.Err }

type ReplayOutcome string

const (
	ReplayApplied        = ReplayOutcome(record.IntakeApplied)
	ReplayAlreadyApplied = ReplayOutcome(record.IntakeAlreadyApplied)
	ReplayNoFact         = ReplayOutcome(record.IntakeNoFact)
	ReplayFailed         = ReplayOutcome("failed")
)

type ReplayedGiveUp struct {
	ID        int64
	Consumer  string
	StreamSeq uint64
	Outcome   ReplayOutcome
	Error     string
}

type ReplayAnswer struct {
	Replayed  []ReplayedGiveUp
	Remaining int
}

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
	if hint, ok := g.issueHint(given); ok && false { // planted fault (a control), never merged
		return g.replayIssue(ctx, replayed, hint, caller)
	}
	decoded, err := g.decode(given)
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
	outcome := handleMessage(work, log, nil, g.spec, g.pool, decoded, g.handlers)
	switch outcome.kind {
	case outcomeNak:
		return g.failed(ctx, replayed, outcome.err)
	case outcomeApplied:
		replayed.Outcome = ReplayApplied
	case outcomeDuplicate:
		logDuplicate(log, decoded, given.Consumer, uint64(given.Deliveries))
		replayed.Outcome = ReplayAlreadyApplied
	case outcomeAcked:
		return g.closeAlone(ctx, replayed, record.IntakeNoFact, caller)
	}
	return replayed
}

func (g *GiveUps) decode(given record.IntakeFailure) (decodedMessage, error) {
	var headers nats.Header
	if given.Headers != nil {
		var err error
		if headers, err = nats.DecodeHeadersMsg(given.Headers); err != nil {
			return decodedMessage{}, fmt.Errorf("read the headers stored with the message on %s: %w", given.Subject, err)
		}
	}
	return decodeDelivery(given.Subject, headers, given.Payload, g.spec.Project, g.spec.RankWatch)
}

// issueHint names the issue a given-up Dispatch notification wakes when the issue worker settles
// that consumer's notifications (HandoffIssue).
func (g *GiveUps) issueHint(given record.IntakeFailure) (IssueHint, bool) {
	privateDispatch := consumernames.DaemonConsumerName(g.spec.Project, consumernames.DaemonPrivateDispatch)
	if g.spec.HandoffIssue == nil || given.Consumer != dispatchConsumerName(g.spec.Project) && given.Consumer != privateDispatch {
		return IssueHint{}, false
	}
	hint, named, err := taskIssueHintOf(g.spec.Project, given.Subject, given.Payload, g.spec.OutsideIssue)
	return hint, named && err == nil
}

// replayIssue hands a given-up notification to the issue worker, as its delivery did. The give-up
// waited to the intake's bound, so a workflow still behind it has its event read by id. A settled
// notification closes as applied, and one whose event Dispatch does not store closes as no fact.
// Any other failure leaves the give-up open for a later replay.
func (g *GiveUps) replayIssue(ctx context.Context, replayed ReplayedGiveUp, hint IssueHint, caller string) ReplayedGiveUp {
	hint.VerifyEvent = true
	settled := make(chan error, 1)
	work, cancel := context.WithTimeout(ctx, g.spec.HandlerLimit)
	defer cancel()
	if !g.spec.HandoffIssue(work, hint, func(err error) { settled <- err }) {
		return g.failed(ctx, replayed, fmt.Errorf("the issue worker took no more reads of %s; replay this give-up again", hint.Issue))
	}
	var err error
	select {
	case err = <-settled:
	case <-work.Done():
		return g.failed(ctx, replayed, fmt.Errorf("the issue worker did not settle %s within %s: %w", hint.Issue, g.spec.HandlerLimit, work.Err()))
	}
	if _, notStored := eventNotStoredAlone(err, hint); notStored {
		return g.closeAlone(ctx, replayed, record.IntakeNoFact, caller)
	}
	if err != nil {
		return g.failed(ctx, replayed, err)
	}
	return g.closeAlone(ctx, replayed, record.IntakeApplied, caller)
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

const settledByIntake = "intake"

func settleGivenUpBefore(ctx context.Context, spec ConsumerSpec, pool store.TxPool, handlers []Handler, issue DispatchIssue) error {
	if issue.Observed || issue.Seq <= 0 {
		return nil
	}
	project, _, _ := strings.Cut(issue.Key, "-")
	var open []record.IntakeFailure
	if err := store.TransactWith(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		open, err = record.NewStore().OpenGiveUpsUnder(ctx, tx, spec.Project, dispatchConsumerName(spec.Project), []string{
			subjectforms.IssueTopicPrefix + issue.Key + ".", subjectforms.IssueTopicPrefix + project + "." + issue.Key + "."})
		return err
	}); err != nil {
		return fmt.Errorf("read the open give-ups of %s's events: %w", issue.Key, err)
	}
	gaps := &GiveUps{pool: pool, spec: spec, handlers: handlers}
	replaying, _ := ctx.Value(replayCloseKey{}).(replayClose)
	for _, given := range open {
		if given.ID == replaying.id {
			continue
		}
		if key, _, _ := subjectforms.IssueEventKey(given.Subject); key != issue.Key {
			continue
		}
		decoded, err := decodeMessage(given.Subject, spec.Project, given.Payload, nil)
		earlier, ok := decoded.Fact.(DispatchIssue)
		if err != nil || !ok || earlier.Seq >= issue.Seq {
			continue
		}
		answer, err := gaps.Replay(ctx, record.IntakeSelector{ID: given.ID}, settledByIntake)
		var closed *record.IntakeGiveUpClosedError
		if errors.As(err, &closed) {
			continue
		}
		if err != nil {
			return fmt.Errorf("replay give-up %d, the event of %s at %d, before its event at %d: %w", given.ID, issue.Key, earlier.Seq, issue.Seq, err)
		}
		for _, replayed := range answer.Replayed {
			if replayed.Outcome == ReplayFailed {
				return fmt.Errorf("replay give-up %d, the event of %s at %d, before its event at %d: %s", given.ID, issue.Key, earlier.Seq, issue.Seq, replayed.Error)
			}
			spec.Logger.Info("intake: an issue's event settled the event of that issue intake gave up on before it",
				"issue", issue.Key, "seq", issue.Seq, "given_up_seq", earlier.Seq, "record", given.ID, "outcome", string(replayed.Outcome))
		}
	}
	return nil
}
