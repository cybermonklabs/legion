package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/rolenotice"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/roleholder"
	"github.com/sjawhar/envoy/topology"
)

const roleKeepWindow = roleholder.KeptRoleWindow

var roleKeepWindowBuild string

var listenerRoleKeepWindow = listenerBuildDuration("roleKeepWindowBuild", roleKeepWindowBuild, roleKeepWindow)

const maxRoleKeepWindow = bus.KeptRoleWindowMax

const directControllerKeepWindow = 3 * time.Hour

func keptCopyWindow(stored bus.StoredMessage) time.Duration {
	if stored.Keep.For > 0 {
		return stored.Keep.For
	}
	return listenerRoleKeepWindow
}

func keepForDirectController(role string, item contracts.Envelope, sender requestSender, keep bus.Keep) bus.Keep {
	if keep.For != 0 || item.Source != "agent" || item.SourceSession == "" ||
		!sender.proven || sender.tokenSession != item.SourceSession {
		return keep
	}
	topicRole, direct := strings.CutPrefix(item.Topic, contracts.RoleTopicPrefix)
	if !direct {
		return keep
	}
	claim, err := contracts.RoleClaimOf(topicRole)
	if err != nil || claim.Key != role {
		return keep
	}
	if _, controller := bus.ControllerNoticeLane(role); controller {
		keep.For, keep.Key = directControllerKeepWindow, item.DedupeKey
	}
	return keep
}

func keptCopyStart(stored bus.StoredMessage) time.Time {
	if !stored.Keep.Since.IsZero() {
		return stored.Keep.Since
	}
	return stored.Time
}

func keptCopyDeadline(stored bus.StoredMessage) time.Time {
	return keptCopyStart(stored).Add(keptCopyWindow(stored))
}

func keptCopyExpired(now time.Time, stored bus.StoredMessage) bool {
	return now.After(keptCopyDeadline(stored))
}

const roleKeepDrainMax = 20

const roleKeepScanMax = 200

const roleKeepStaleAfter = time.Hour

type keptGivenUpBudget struct {
	mu      sync.Mutex
	tokens  float64
	at      time.Time
	capped  bool
	missing bool
}

const keptGivenUpStartTokens = 0

func newKeptGivenUpBudget(start time.Time) *keptGivenUpBudget {
	return &keptGivenUpBudget{tokens: keptGivenUpStartTokens, at: start}
}

func (b *keptGivenUpBudget) take(now time.Time) (taken, first bool) {
	if b == nil {
		return true, false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if now.After(b.at) {
		b.tokens = min(topology.KeptGivenUpPerHour, b.tokens+now.Sub(b.at).Hours()*topology.KeptGivenUpPerHour)
		b.at = now
	}
	if b.tokens < 1 {
		first, b.capped = !b.capped, true
		return false, first
	}
	b.tokens--
	b.capped = false
	return true, false
}

var (
	errKeptGivenUpCapped   = errors.New("this listener stored its hour's given-up notices")
	errKeptGivenUpNoStream = errors.New("the hub holds no kept-notices stream to store the given-up notice")
)

const roleKeptGivenUpCappedMetric = "envoy_role_kept_given_up_capped_total"

func newRoleKeptGivenUpCapped(met *metrics.Registry) *metrics.Counter {
	counter := met.NewCounter(roleKeptGivenUpCappedMetric, "Give-ups of a stretch of a role's kept lane that this listener did not store, because it had stored its hour's given-up notices (2,000 an hour, none banked at its start and at most an hour's held): the stretch stays unread, with the lane's cursor before it, and the lane's next walk gives it up")
	counter.Declare()
	return counter
}

func (b *keptGivenUpBudget) refund(missing bool) (firstMissing bool) {
	if b == nil {
		return missing
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.tokens = min(topology.KeptGivenUpPerHour, b.tokens+1)
	firstMissing = missing && !b.missing
	b.missing = b.missing || missing
	return firstMissing
}

func (b *keptGivenUpBudget) stored() {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.missing = false
}

const roleKeptNoticesUnavailableMetric = "envoy_role_kept_notices_unavailable_total"

func newRoleKeptNoticesUnavailable(met *metrics.Registry) *metrics.Counter {
	counter := met.NewCounter(roleKeptNoticesUnavailableMetric, "Given-up notices of a stretch of a role's kept lane that this listener could not store because the hub holds no kept-notices stream (ENVOY_KEPT_NOTICES): the notice is written nowhere else, the lane's cursor stays before the stretch, and the lane's next walk stores it once the topology Job has made the stream")
	counter.Declare()
	return counter
}

const (
	keptByListener        = "listener"
	keptByDispatchOutbox  = "dispatch_outbox"
	keptByDispatchKeepFor = "dispatch_keep_for"
)

const unconfirmedClaimSuffix = "_unconfirmed"

const (
	roleKeptDroppedLine       = "listener dropped a kept role message older than the keep window"
	roleDeadLetterStoredLine  = "listener stored a dead letter for a kept role message"
	roleDeadLetterRefusedLine = "listener could not send a kept role message's dead letter"
	roleExpiryNoticeLine      = "listener told Dispatch a kept role message ended"
	roleExpiryRefusedLine     = "listener could not tell Dispatch a kept role message ended"
)

const roleKeepPublishWindow = 2 * time.Second

const roleKeepDrainWindow = bus.KeptRoleClaimWindow

const roleKeepDrainRetryPause = time.Second

const roleKeepDrainRetryCap = 30 * time.Second

const roleKeepDrainIdleRounds = 3

const roleKeepHandoverWindow = 10 * time.Minute

const roleKeepHolderWindow = 5 * time.Second

func roleKeepHolderBound() time.Duration {
	return storeRequestWaitOr(roleKeepHolderWindow)
}

func keptLaneHeadReadBound() time.Duration {
	return storeRequestWaitOr(roleKeepDrainWindow)
}

const roleKeptDeliveryStatus = "kept"

type roleKeepReason string

const (
	roleKeptUnclaimed                = roleKeepReason(roles.Unclaimed)
	roleKeptLapsed                   = roleKeepReason(roles.Lapsed)
	roleClaimUnread   roleKeepReason = "claim_unread"
)

const roleKeepFailedLine = "listener kept role message publish failed"

type roleKeepLaneCursor struct {
	cfg     listenerDeliveryHandlerConfig
	role    string
	keepFor time.Duration
	holder  string
	subject string
	seq     uint64
	stored  bus.KeptRoleCursor
}

func (c *roleKeepLaneCursor) write(ctx context.Context, cursor bus.KeptRoleCursor) error {
	if cursor.Kept != c.stored.Kept {
		return fmt.Errorf("write role %s's kept-lane cursor at kept %d over kept %d: only an advance moves kept", c.role, cursor.Kept, c.stored.Kept)
	}
	return c.put(ctx, cursor)
}

func (c *roleKeepLaneCursor) put(ctx context.Context, cursor bus.KeptRoleCursor) error {
	body, err := json.Marshal(cursor)
	if err != nil {
		return fmt.Errorf("encode role %s's kept-lane cursor at %d: %w", c.role, cursor.Kept, err)
	}
	next, err := c.cfg.client.PublishCursorAt(ctx, c.subject, body, c.seq)
	if answered := c.cfg.takeoverFaults.faults().keptCursorAnswered; answered != nil {
		answered(c.role)
	}
	if err != nil {
		if errors.Is(err, bus.ErrCursorMoved) {
			c.cfg.logger.LogEvent(slog.LevelDebug, "listener kept role drain lost the cursor to another listener",
				slog.String("role", c.role),
				slog.String("session_id", c.holder))
			return err
		}
		return fmt.Errorf("advance role %s's kept-lane cursor to kept %d claiming %d: %w", c.role, cursor.Kept, cursor.Claiming, err)
	}
	c.seq, c.stored = next, cursor
	return nil
}

func (c *roleKeepLaneCursor) confirm(ctx context.Context, cursor bus.KeptRoleCursor) (bool, error) {
	err := c.put(ctx, cursor)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, bus.ErrCursorMoved) {
		return false, err
	}
	if bus.RequestUnsent(err) {
		return false, &unsentCursorWrite{lane: c, cursor: cursor, err: err}
	}
	stored, readErr := c.cfg.client.ReadKeptRoleCursorAt(ctx, c.role, c.subject)
	switch {
	case lostConnection(readErr) != nil:
		return false, &unsettledConfirm{role: c.role, holder: c.holder, subject: c.subject, kept: cursor.Kept, err: err, readErr: readErr}
	case readErr != nil || stored.Cursor.Kept < cursor.Kept:
		return false, err
	case stored.Cursor.Kept == cursor.Kept && stored.Cursor.Claiming == 0:
		c.seq, c.stored = stored.Sequence, cursor
		c.cfg.logger.LogEvent(slog.LevelDebug, "listener kept role drain found its cursor write stored though the stream's answer was lost",
			slog.String("role", c.role),
			slog.String("session_id", c.holder),
			slog.Uint64("kept", cursor.Kept),
			slog.String("error", err.Error()))
		return true, nil
	}
	c.cfg.logger.LogEvent(slog.LevelDebug, "listener kept role drain found its cursor write stored and another listener's walk gone on from it",
		slog.String("role", c.role),
		slog.String("session_id", c.holder),
		slog.Uint64("kept", cursor.Kept),
		slog.Uint64("stored_kept", stored.Cursor.Kept),
		slog.Uint64("claiming", stored.Cursor.Claiming),
		slog.String("error", err.Error()))
	return true, fmt.Errorf("role %s's kept-lane cursor went on from kept %d, which this walk wrote: %w", c.role, cursor.Kept, bus.ErrCursorMoved)
}

type unsettledConfirm struct {
	role, holder, subject string
	kept                  uint64
	endID                 string
	after                 uint64
	err, readErr          error
	report                func()
	landed                bool
}

func (e *unsettledConfirm) Error() string {
	return fmt.Sprintf("%v, and the read of role %s's kept-lane cursor after it: %v", e.err, e.role, e.readErr)
}

func (e *unsettledConfirm) Unwrap() []error { return []error{e.err, e.readErr} }

func (e *unsettledConfirm) stored(ctx context.Context, cfg listenerDeliveryHandlerConfig) (bool, error) {
	if e.endID != "" {
		stored, _, err := cfg.client.NextKeptMessage(bus.WithStoredReadOwner(ctx, bus.KeptRoleReadOwner, e.role), e.subject, e.after, bus.KeptSearch{})
		if err != nil {
			return false, err
		}
		var landed bus.KeptRoleCursor
		return json.Unmarshal(stored.Data, &landed) == nil && landed.EndID == e.endID, nil
	}
	stored, err := cfg.client.ReadKeptRoleCursorAt(ctx, e.role, e.subject)
	return err == nil && stored.Cursor.Kept >= e.kept, err
}

func settleConfirm(ctx context.Context, cfg listenerDeliveryHandlerConfig, err error) {
	var unsettled *unsettledConfirm
	if !errors.As(err, &unsettled) || unsettled.report == nil {
		return
	}
	for {
		landed, readErr := unsettled.stored(ctx, cfg)
		if bus.Reconnected(ctx, readErr) {
			continue
		}
		if readErr != nil || !landed {
			cfg.logger.LogEvent(slog.LevelDebug, "listener kept role drain found its unsettled cursor write not stored once the connection was back",
				slog.String("role", unsettled.role),
				slog.String("session_id", unsettled.holder),
				slog.Uint64("kept", unsettled.kept),
				slog.Bool("read_failed", readErr != nil))
			return
		}
		cfg.logger.LogEvent(slog.LevelDebug, "listener kept role drain found its unsettled cursor write stored once the connection was back",
			slog.String("role", unsettled.role),
			slog.String("session_id", unsettled.holder),
			slog.Uint64("kept", unsettled.kept))
		unsettled.report()
		unsettled.landed = true
		return
	}
}

type unsentCursorWrite struct {
	lane    *roleKeepLaneCursor
	cursor  bus.KeptRoleCursor
	failure error
	err     error
	report  func()
	landed  bool
}

func (e *unsentCursorWrite) Error() string {
	if e.failure == nil {
		return e.err.Error()
	}
	return fmt.Sprintf("%v; the release of its claim was not sent: %v", e.failure, e.err)
}

func (e *unsentCursorWrite) Unwrap() []error {
	if e.failure == nil {
		return []error{e.err}
	}
	return []error{e.failure, e.err}
}

func (e *unsentCursorWrite) sendAgain(ctx context.Context) error {
	c := e.lane
	if e.failure != nil {
		err := c.write(ctx, e.cursor)
		switch {
		case err == nil:
			e.landed = true
			return nil
		case bus.RequestUnsent(err):
			e.err = err
			return err
		}
		c.releaseFailed(err)
		return nil
	}
	landed, err := c.confirm(ctx, e.cursor)
	var (
		unsent    *unsentCursorWrite
		unsettled *unsettledConfirm
	)
	switch {
	case landed:
		e.settle()
		return nil
	case errors.As(err, &unsent):
		e.err = unsent.err
		return e.err
	case errors.As(err, &unsettled):
		unsettled.report = e.settle
		return unsettled
	}
	c.cfg.logger.LogEvent(slog.LevelDebug, "listener kept role drain could not confirm its copy once the connection was back",
		slog.String("role", c.role),
		slog.String("session_id", c.holder),
		slog.Uint64("kept", e.cursor.Kept),
		slog.String("error", err.Error()))
	return nil
}

func (e *unsentCursorWrite) settle() {
	if e.report != nil {
		e.report()
	}
	e.landed = true
}

func reportWhenSettled(err error, report func()) {
	var unsettled *unsettledConfirm
	if errors.As(err, &unsettled) {
		unsettled.report = report
	}
	var unsent *unsentCursorWrite
	if errors.As(err, &unsent) {
		unsent.report = report
	}
}

func walkFailure(err error) error {
	var unsent *unsentCursorWrite
	if errors.As(err, &unsent) && unsent.failure != nil {
		return unsent.failure
	}
	return err
}

func cursorWriteSettled(err error) bool {
	var unsettled *unsettledConfirm
	if errors.As(err, &unsettled) && unsettled.landed {
		return true
	}
	var unsent *unsentCursorWrite
	return errors.As(err, &unsent) && unsent.failure == nil && unsent.landed
}

type keptMove struct {
	stream string
	to     uint64
	cover  keptCover
	ended  uint64
	reason string
}

func (c *roleKeepLaneCursor) givenUp(move keptMove) (bus.KeptLaneGivenUp, bool) {
	kept, claim := c.stored.Kept, c.stored
	through := move.to
	if move.ended != 0 && move.ended == move.to {
		through--
	}
	if through <= kept {
		return bus.KeptLaneGivenUp{}, false
	}
	notice := bus.KeptLaneGivenUp{Stream: move.stream, Role: c.role, Cursor: c.seq, From: kept + 1, Through: through, Reason: move.reason, GivenUpAt: c.cfg.now().UnixMilli()}
	if c.keepFor > 0 {
		notice.KeepFor = c.keepFor.String()
	}
	inside := func(seq uint64) bool { return seq >= notice.From && seq <= notice.Through }
	if inside(claim.Claiming) {
		notice.Claiming = claim.Claiming
	}
	if inside(claim.ForwardUnconfirmed) {
		notice.ForwardUnconfirmed = claim.ForwardUnconfirmed
	}
	switch {
	case move.cover.through < through && notice.Reason == "":
		notice.Reason = bus.KeptGivenUpBelowBase
	case move.cover.through >= through && notice.Claiming == 0 && notice.ForwardUnconfirmed == 0:
		return notice, false
	case move.cover.through >= through:
		notice.Reason = bus.KeptGivenUpMissing
	}
	return notice, true
}

func (c *roleKeepLaneCursor) advance(ctx context.Context, move keptMove, confirm bool) (bool, error) {
	kept := c.stored.Kept
	if move.cover.after != kept || move.to <= kept {
		return false, fmt.Errorf("move role %s's kept-lane cursor from kept %d to %d on evidence past %d", c.role, kept, move.to, move.cover.after)
	}
	cursor := bus.KeptRoleCursor{Kept: move.to}
	if c.stored.Claiming > move.to {
		cursor.Claiming, cursor.DeadLetter = c.stored.Claiming, c.stored.DeadLetter
		cursor.Notice = c.stored.Notice
	}
	if c.stored.ForwardUnconfirmed > move.to {
		cursor.ForwardUnconfirmed = c.stored.ForwardUnconfirmed
	}
	notice, needed := c.givenUp(move)
	if needed {
		if taken, first := c.cfg.keptGivenUp.take(c.cfg.now()); !taken {
			c.cfg.roleKeptGivenUpCapped.Inc()
			if first {
				c.cfg.logger.LogEvent(slog.LevelWarn, "listener kept role drain left a kept stretch unread: this listener stored its hour's given-up notices, and the lane's next walk gives the stretch up",
					slog.String("role", c.role),
					slog.Duration("keep_for", c.keepFor),
					slog.Uint64("from", notice.From),
					slog.Uint64("through", notice.Through),
					slog.String("reason", notice.Reason),
					slog.Int("per_hour", topology.KeptGivenUpPerHour))
			}
			return false, errKeptGivenUpCapped
		}
		writeCtx, cancel := context.WithTimeout(ctx, keptLaneHeadReadBound())
		err := c.cfg.client.PublishKeptLaneGivenUp(writeCtx, notice)
		cancel()
		if err != nil {
			missing := errors.Is(err, bus.ErrKeptNoticesUnavailable)
			first := c.cfg.keptGivenUp.refund(missing)
			if !missing {
				return false, fmt.Errorf("store the notice of role %s's kept stretch %d-%d, given up for %s: %w", c.role, notice.From, notice.Through, notice.Reason, err)
			}
			c.cfg.roleKeptNoticesUnavailable.Inc()
			if first {
				c.cfg.logger.LogEvent(slog.LevelWarn, "listener kept role drain left a kept stretch unread: the hub holds no kept-notices stream to store its given-up notice, and the lane's next walk stores it once the stream exists",
					slog.String("role", c.role),
					slog.Duration("keep_for", c.keepFor),
					slog.Uint64("from", notice.From),
					slog.Uint64("through", notice.Through),
					slog.String("reason", notice.Reason),
					slog.String("stream", topology.KeptNoticesStream),
					slog.String("error", err.Error()))
			}
			return false, fmt.Errorf("%w: %w", errKeptGivenUpNoStream, err)
		}
		c.cfg.keptGivenUp.stored()
		cursor.GivenUp = notice.MsgID()
		c.cfg.roleKeptSweepFloorGaveUp.Inc()
		c.cfg.logger.LogEvent(slog.LevelWarn, keptGivenUpLine,
			slog.String("role", c.role),
			slog.Duration("keep_for", c.keepFor),
			slog.Uint64("from", notice.From),
			slog.Uint64("through", notice.Through),
			slog.String("reason", notice.Reason))
	} else if move.reason != "" && move.ended == 0 {
		c.cfg.logger.LogEvent(slog.LevelInfo, keptProvenEmptyLine,
			slog.String("role", c.role),
			slog.Duration("keep_for", c.keepFor),
			slog.Uint64("from", kept+1),
			slog.Uint64("through", move.to),
			slog.String("reason", move.reason))
	}
	if confirm {
		return c.confirm(ctx, cursor)
	}
	cursor.EndID = id.New()
	err := c.endWith(ctx, cursor)
	return err == nil, err
}

const (
	keptGivenUpLine     = "listener kept role drain gave up a kept stretch unread"
	keptProvenEmptyLine = "listener kept role drain passed a stretch it could not read that the sweep proves holds no copy of the lane, with no notice"
	keptCopyUnreadLine  = "listener kept role drain waits at a copy the sweep named that the stream's leader holds nothing at, with nothing to show that it left, and leaves the cursor before it"
)

func (c *roleKeepLaneCursor) endWith(ctx context.Context, cursor bus.KeptRoleCursor) error {
	kept := cursor.Kept
	after := max(c.seq, kept)
	err := c.put(ctx, cursor)
	if err == nil {
		return nil
	}
	if errors.Is(err, bus.ErrCursorMoved) || errors.Is(err, bus.ErrUnreadableSubject) {
		return err
	}
	stored, _, readErr := c.cfg.client.NextKeptMessage(bus.WithStoredReadOwner(ctx, bus.KeptRoleReadOwner, c.role), c.subject, after, bus.KeptSearch{})
	if lostConnection(readErr) != nil {
		return &unsettledConfirm{role: c.role, holder: c.holder, subject: c.subject, kept: kept, endID: cursor.EndID, after: after, err: err, readErr: readErr}
	}
	if readErr != nil {
		return err
	}
	var landed bus.KeptRoleCursor
	if json.Unmarshal(stored.Data, &landed) != nil {
		return err
	}
	if landed.EndID == cursor.EndID {
		c.seq, c.stored = stored.Sequence, cursor
		c.cfg.logger.LogEvent(slog.LevelDebug, "listener kept role drain found its end write stored though the stream's answer was lost",
			slog.String("role", c.role),
			slog.String("session_id", c.holder),
			slog.Uint64("kept", kept),
			slog.String("error", err.Error()))
		return nil
	}
	c.cfg.logger.LogEvent(slog.LevelDebug, "listener kept role drain found another walk's cursor write stored in place of its end write",
		slog.String("role", c.role),
		slog.String("session_id", c.holder),
		slog.Uint64("kept", kept),
		slog.Uint64("stored_kept", landed.Kept),
		slog.Uint64("claiming", landed.Claiming),
		slog.String("error", err.Error()))
	return fmt.Errorf("role %s's kept-lane cursor holds another walk's write after %d, where this walk's end at kept %d went unanswered: %w", c.role, c.seq, kept, bus.ErrCursorMoved)
}

func (c *roleKeepLaneCursor) release(ctx context.Context, kept, forwardUnconfirmed uint64, failure error) error {
	cursor := bus.KeptRoleCursor{Kept: kept, ForwardUnconfirmed: forwardUnconfirmed}
	err := c.write(ctx, cursor)
	if bus.RequestUnsent(err) {
		return &unsentCursorWrite{lane: c, cursor: cursor, failure: failure, err: err}
	}
	if err != nil {
		c.releaseFailed(err)
	}
	return failure
}

func (c *roleKeepLaneCursor) releaseUnsentLetter(ctx context.Context, kept, sequence uint64, drop rolenotice.Drop, failure error) error {
	var forwardUnconfirmed uint64
	if drop.Forwarded {
		forwardUnconfirmed = sequence
	}
	return c.release(ctx, kept, forwardUnconfirmed, failure)
}

func (c *roleKeepLaneCursor) releaseFailed(err error) {
	c.cfg.logger.LogEvent(slog.LevelDebug, "listener kept role drain could not release its claim",
		slog.String("role", c.role),
		slog.String("session_id", c.holder),
		slog.String("error", err.Error()))
}

func roleKeepWriteFailed(err error) (roleKeepDrainEnd, error) {
	if errors.Is(err, bus.ErrCursorMoved) {
		return roleKeepLaneBusy, nil
	}
	if errors.Is(err, errKeptGivenUpCapped) || errors.Is(err, errKeptGivenUpNoStream) {
		return roleKeepGiveUpLeft, nil
	}
	return roleKeepDrainFailed, err
}

type roleKeepGuards struct {
	guards    sync.Map
	started   sync.Map
	unread    sync.Map
	searched  sync.Map
	handovers context.Context
	cancel    context.CancelFunc
	running   inflight
	awaiting  func()
	walks     keptWalks
}

func newRoleKeepGuards() *roleKeepGuards {
	handovers, cancel := context.WithCancel(context.Background())
	return &roleKeepGuards{handovers: handovers, cancel: cancel, walks: keptWalks{asked: make(chan struct{}, 1)}}
}

func (g *roleKeepGuards) keepSearch(lane keptLane, searched bus.KeptSearch) {
	g.searched.Store(lane, searched)
}

func (g *roleKeepGuards) takeSearch(lane keptLane) bus.KeptSearch {
	searched, _ := g.searched.LoadAndDelete(lane)
	kept, _ := searched.(bus.KeptSearch)
	return kept
}

func (g *roleKeepGuards) begin(role string) *atomic.Int64 {
	if g == nil {
		return nil
	}
	count, ok := g.started.Load(role)
	if !ok {
		count, _ = g.started.LoadOrStore(role, new(atomic.Int64))
	}
	started := count.(*atomic.Int64)
	started.Add(1)
	return started
}

func (g *roleKeepGuards) run(handover func(context.Context)) bool {
	if g == nil {
		go handover(context.Background())
		return true
	}
	return g.running.TryGo(func() { handover(g.handovers) })
}

func (g *roleKeepGuards) end() {
	if g != nil {
		g.running.CloseAdmission()
		g.cancel()
	}
}

func (g *roleKeepGuards) await(ctx context.Context) bool {
	if g == nil {
		return true
	}
	if g.awaiting != nil {
		g.awaiting()
	}
	return g.running.wait(ctx)
}

func (g *roleKeepGuards) guard(role string) chan struct{} {
	if guard, ok := g.guards.Load(role); ok {
		return guard.(chan struct{})
	}
	guard, _ := g.guards.LoadOrStore(role, make(chan struct{}, 1))
	return guard.(chan struct{})
}

func (g *roleKeepGuards) hold(ctx context.Context, role string) (func(), bool) {
	guard := g.guard(role)
	select {
	case guard <- struct{}{}:
		return func() { <-guard }, true
	case <-ctx.Done():
		return nil, false
	}
}

func (g *roleKeepGuards) tryHold(role string) (func(), bool) {
	guard := g.guard(role)
	select {
	case guard <- struct{}{}:
		return func() { <-guard }, true
	default:
		return nil, false
	}
}

type keptRoleGuard struct {
	release  func()
	take     func(ctx context.Context) (func(), bool)
	held     bool
	reported chan struct{}
}

func (g *keptRoleGuard) letGo() {
	if g.held {
		g.held = false
		g.release()
	}
	g.awaitReports()
}

func (g *keptRoleGuard) owe(report func()) {
	previous, reported := g.reported, make(chan struct{})
	g.reported = reported
	go func() {
		defer close(reported)
		if previous != nil {
			<-previous
		}
		report()
	}()
}

func (g *keptRoleGuard) awaitReports() {
	if g.reported != nil {
		<-g.reported
		g.reported = nil
	}
}

func (g *keptRoleGuard) retake(ctx context.Context) bool {
	if release, taken := g.take(ctx); taken {
		g.release, g.held = release, true
	}
	return g.held
}

func (g *keptRoleGuard) awaitReconnect(ctx context.Context, cfg listenerDeliveryHandlerConfig, err error) bool {
	var unsent *unsentCursorWrite
	errors.As(err, &unsent)
	g.letGo()
	for {
		back := bus.Reconnected(ctx, err)
		if back && unsent != nil {
			if err = unsent.sendAgain(ctx); err != nil {
				if errors.As(err, new(*unsettledConfirm)) {
					unsent = nil
				}
				continue
			}
		}
		settleConfirm(ctx, cfg, err)
		g.awaitReports()
		return g.retake(ctx) && back
	}
}

func roleKeepable(role string, result roles.Resolution) bool {
	_, keepable := roleKeptReason(role, result)
	return keepable
}

func roleKeptReason(role string, result roles.Resolution) (roleKeepReason, bool) {
	if !roles.Keepable(role, result.State) {
		return "", false
	}
	switch result.State {
	case roles.Unclaimed:
		return roleKeptUnclaimed, true
	case roles.Lapsed:
		return roleKeptLapsed, true
	}
	return "", false
}

type keptRoleCopy struct {
	item     contracts.Envelope
	until    int64
	sequence uint64
	repeat   bool
}

type keptRolePublish func(ctx context.Context, subject string, item contracts.Envelope, msgID string, keep bus.Keep) (bus.StoredAck, error)

func keepRoleMessage(cfg listenerDeliveryHandlerConfig, role string, item contracts.Envelope, keep bus.Keep) (keptRoleCopy, error) {
	return keepRoleMessageUnder(cfg, role, item, keptRoleIdentity(role, item), keep)
}

func keptRoleIdentity(role string, item contracts.Envelope) bus.KeptCopyIdentity {
	return bus.KeptCopyIdentity{Key: bus.MsgIDKey(item).String(), Role: role, Attempt: 1}
}

func keepRoleMessageUnder(cfg listenerDeliveryHandlerConfig, role string, item contracts.Envelope, identity bus.KeptCopyIdentity, keep bus.Keep) (keptRoleCopy, error) {
	ctx, cancel := clock.WithShownTimeout(cfg.clk(), context.Background(), roleKeepPublishWindow)
	defer cancel()
	kept, err := storeKeptRoleCopy(ctx, cfg, role, item, identity, cfg.keepPublish, keep)
	if err != nil {
		if !originCopyTooLarge(err) {
			cfg.logger.Error(roleKeepFailedLine,
				slog.String("role", role),
				slog.String("event_id", item.EventID),
				slog.String("error", err.Error()))
		}
		return keptRoleCopy{}, err
	}
	return kept, nil
}

var errRepeatTooLarge = errors.New("the stream already knew this message, and its copy was handed over or has ended")

func storeKeptRoleCopy(ctx context.Context, cfg listenerDeliveryHandlerConfig, role string, item contracts.Envelope, identity bus.KeptCopyIdentity, publish keptRolePublish, keep bus.Keep) (keptRoleCopy, error) {
	item.HolderEpoch = nil
	subject := (keptLane{role: role, keepFor: keep.For}).subject()
	ownSend, known := false, false
	keep.OriginDropped = originDropReport(cfg, originCopyKeep, keep.Origin)
	fail := func(err error) (keptRoleCopy, error) {
		if ownSend && !mayHaveStored(err) {
			err = fmt.Errorf("%w: %w", bus.ErrUnacknowledged, err)
		}
		switch {
		case known && errors.Is(err, bus.ErrTooLarge):
			err = fmt.Errorf("%w: %w", errRepeatTooLarge, err)
		case known:
			err = fmt.Errorf("%w: %w", errStoredCopyUnread, err)
		}
		return keptRoleCopy{}, err
	}
	var msgID string
	var published time.Time
	var held keptRoleCopy
	ack, err := bus.StoreKeptCopy(identity, func(identity bus.KeptCopyIdentity) (bus.StoredAck, error) {
		msgID, keep.WriterCopy = identity.LogicalID(), &identity
		for {
			published = cfg.now()
			ack, err := publishPastInProcess(ctx, cfg.clk(), func() (bus.StoredAck, error) {
				return publish(ctx, subject, item, msgID, keep)
			})
			ownSend = ownSend || ack.Resent || mayHaveStored(err)
			if bus.Reconnected(ctx, err) {
				continue
			}
			if err != nil {
				return ack, fmt.Errorf("keep the role %s message on its kept lane under %s: %w", role, msgID, err)
			}
			return ack, nil
		}
	}, func(seq uint64) (inside bool, err error) {
		known = true
		if held, inside, err = heldKeptRoleCopy(ctx, cfg, role, seq); err != nil {
			return false, fmt.Errorf("the role %s message under %s: %w", role, msgID, err)
		}
		return inside && !underAnothersKey(cfg, held.item, item), nil
	})
	switch {
	case err != nil:
		return fail(err)
	case ack.Duplicate:
		held.repeat = !ownSend || held.item.EventID != item.EventID
		return held, nil
	}
	return keptRoleCopy{item: item, until: keptRoleCopyUntil(ctx, cfg, role, item, ack.Sequence, published, keep), sequence: ack.Sequence}, nil
}

func keptRoleCopyUntil(ctx context.Context, cfg listenerDeliveryHandlerConfig, role string, item contracts.Envelope, seq uint64, published time.Time, keep bus.Keep) int64 {
	stored, _, err := readKeptRoleAt(ctx, cfg.client, role, seq)
	if err != nil {
		cfg.logger.LogEvent(slog.LevelDebug, "listener kept role message's store time could not be read back, so its keep window counts from before its publish",
			slog.String("role", role),
			slog.String("event_id", item.EventID),
			slog.Uint64("sequence", seq),
			slog.String("error", err.Error()))
		stored = bus.StoredMessage{Time: published, Keep: keep}
	}
	return keptCopyDeadline(stored).UnixMilli()
}

func heldKeptRoleCopy(ctx context.Context, cfg listenerDeliveryHandlerConfig, role string, seq uint64) (keptRoleCopy, bool, error) {
	stored, lane, err := readKeptRoleAt(ctx, cfg.client, role, seq)
	if errors.Is(err, nats.ErrMsgNotFound) {
		return keptRoleCopy{}, false, nil
	}
	if err != nil {
		return keptRoleCopy{}, false, fmt.Errorf("read role %s's kept copy at %d: %w", role, seq, err)
	}
	if keptCopyExpired(cfg.now(), stored) {
		return keptRoleCopy{}, false, nil
	}
	item, reaches := readKeptCopy(cfg, stored, role)
	if !reaches {
		return keptRoleCopy{}, false, nil
	}
	cursor, err := cfg.client.ReadKeptRoleCursorAt(ctx, role, lane.cursorSubject())
	if err != nil {
		return keptRoleCopy{}, false, err
	}
	if seq <= cursor.Cursor.Kept {
		return keptRoleCopy{}, false, nil
	}
	return keptRoleCopy{item: item, until: keptCopyDeadline(stored).UnixMilli(), sequence: seq}, true, nil
}

func readKeptCopy(cfg listenerDeliveryHandlerConfig, stored bus.StoredMessage, role string) (contracts.Envelope, bool) {
	item, err := bus.ReadKeptCopy(stored, role)
	if refused, ok := errors.AsType[bus.KeptFrameRefused](err); ok {
		refuseStoredFrame(cfg, stored.Subject, stored.Data, string(refused))
	}
	return item, err == nil && judgeSource(cfg, stored.Subject, stored.Keep.Origin, stored.Data).reason == ""
}

func readKeptRoleAt(ctx context.Context, client *bus.Client, role string, seq uint64) (bus.StoredMessage, keptLane, error) {
	if seq == 0 {
		return bus.StoredMessage{}, keptLane{}, nats.ErrMsgNotFound
	}
	ctx = bus.WithStoredReadOwner(ctx, bus.KeptRoleReadOwner, role)
	stored, err := client.StoredMessageAt(ctx, bus.KeptFilter(), seq)
	if err != nil {
		return bus.StoredMessage{}, keptLane{}, err
	}
	lane, ok := keptLaneOf(stored.Subject)
	if !ok || lane.role != role {
		return bus.StoredMessage{}, keptLane{}, nats.ErrMsgNotFound
	}
	return stored, lane, nil
}

func keepForNextHolder(cfg listenerDeliveryHandlerConfig, role string, item contracts.Envelope, keep bus.Keep) (keptRoleCopy, error) {
	if err := keepsNothing(cfg, role); err != nil {
		return keptRoleCopy{}, err
	}
	kept, err := keepRoleMessage(cfg, role, item, keep)
	if err != nil {
		return keptRoleCopy{}, err
	}
	startHandover(cfg, role, runKeptRoleDrain)
	return kept, nil
}

func keepsNothing(cfg listenerDeliveryHandlerConfig, role string) error {
	if !roles.ValidClaimKey(role) {
		return errRoleNotKeepable
	}
	if cfg.edge != nil {
		return errEdgeKeepsNothing
	}
	return nil
}

func keptLaneRefusal(ctx context.Context, cfg listenerDeliveryHandlerConfig, role string, keepFor time.Duration) error {
	if keepsNothing(cfg, role) != nil {
		return nil
	}
	return cfg.client.UndeployedRefusal(ctx, (keptLane{role: role, keepFor: keepFor}).subject())
}

func keepUnanswered(err error) bool {
	return errors.Is(err, nats.ErrNoStreamResponse) && !leavesStoreUnsettled(err)
}

func keepStoredNothing(err error) bool {
	return errors.Is(err, errRoleNotKeepable) || errors.Is(err, errEdgeKeepsNothing) ||
		!errors.Is(err, errStoredCopyUnread) && !forwardUnsettled(err)
}

var errRoleNotKeepable = errors.New("no claim can be keyed by this role, so nothing is kept for it")

var errEdgeKeepsNothing = errors.New("an edge listener keeps no role message: its grant publishes no kept role lane")

func keepRoleLaneMessage(cfg listenerDeliveryHandlerConfig, role string, item contracts.Envelope, origin string, sequence uint64, reason roleKeepReason, holder string) bool {
	kept, err := keepForNextHolder(cfg, role, item, bus.ForwardKeep(origin, bus.Keep{}))
	if originCopyTooLarge(err) {
		endLaneMessage(cfg, role, origin, sequence, item, err)
		return true
	}
	if err != nil {
		return false
	}
	applyDeliveryOutcome(cfg, item, deliveryOutcome{
		metricStatus: roleKeptDeliveryStatus,
		log: func(logger *logging.Logger) {
			logger.DeliveryLog(slog.LevelInfo, "listener kept role message for the role's next holder",
				holder, item.Topic, kept.item.EventID, roleKeptDeliveryStatus,
				slog.String("role", role),
				slog.String("reason", string(reason)),
				slog.Uint64("sequence", kept.sequence),
				slog.Int64("kept_until", kept.until))
		},
	})
	return true
}

func runKeptRoleDrain(ctx context.Context, cfg listenerDeliveryHandlerConfig, role string) {
	ctx, cancel := clock.WithShownTimeout(cfg.clk(), ctx, roleKeepHandoverWindow)
	defer cancel()
	endKeptRoleDrain(cfg, role, drainKeptRole(ctx, cfg, role, cfg.now))
}

func startKeptRoleDrainWhereNoneRuns(cfg listenerDeliveryHandlerConfig, role string) bool {
	release, free := cfg.roleKeepDrains.tryHold(role)
	if !free {
		return false
	}
	started := startHandover(cfg, role, func(ctx context.Context, cfg listenerDeliveryHandlerConfig, role string) {
		ctx, cancel := clock.WithShownTimeout(cfg.clk(), ctx, roleKeepHandoverWindow)
		defer cancel()
		_, err := drainKeptLanes(ctx, cfg, role, cfg.now, release)
		endKeptRoleDrain(cfg, role, err)
	})
	if !started {
		release()
	}
	return started
}

func endKeptRoleDrain(cfg listenerDeliveryHandlerConfig, role string, err error) {
	if unread, others := unreadLanes(err); len(unread) != 0 && retryUnreadLanes(cfg, role) {
		err = others
	}
	reportKeptRoleDrain(cfg, role, err)
}

func retryUnreadLanes(cfg listenerDeliveryHandlerConfig, role string) bool {
	asleep := &cfg.roleKeepDrains.unread
	if _, waits := asleep.LoadOrStore(role, true); waits {
		return true
	}
	cfg.sweeping = false
	started := startHandover(cfg, role, func(ctx context.Context, cfg listenerDeliveryHandlerConfig, role string) {
		ctx, cancel := clock.WithShownTimeout(cfg.clk(), ctx, roleKeepHandoverWindow)
		defer cancel()
		var err error
		for pause := roleKeepDrainBackoff(0); ; pause = roleKeepDrainBackoff(pause) {
			slept := cfg.clk().Sleep(ctx, pause)
			asleep.Delete(role)
			if slept != nil {
				break
			}
			err = drainKeptRole(ctx, cfg, role, cfg.now)
			unread, others := unreadLanes(err)
			if len(unread) == 0 {
				break
			}
			if _, waits := asleep.LoadOrStore(role, true); waits {
				err = others
				break
			}
		}
		var failure *keptRoleDrainError
		if errors.As(err, &failure) {
			failure.shutDown, failure.windowEnded = handoverShutDown(ctx), errors.Is(ctx.Err(), context.DeadlineExceeded)
		}
		reportKeptRoleDrain(cfg, role, err)
	})
	if !started {
		asleep.Delete(role)
	}
	return started
}

func startHandover(cfg listenerDeliveryHandlerConfig, role string, run func(context.Context, listenerDeliveryHandlerConfig, string)) (admitted bool) {
	started := cfg.roleKeepDrains.begin(role)
	admitted = cfg.roleKeepDrains.run(func(ctx context.Context) {
		if started != nil {
			defer started.Add(-1)
		}
		run(ctx, cfg, role)
	})
	if !admitted && started != nil {
		started.Add(-1)
	}
	return admitted
}

func reportKeptRoleDrain(cfg listenerDeliveryHandlerConfig, role string, err error) {
	if err == nil {
		return
	}
	var failure *keptRoleDrainError
	if !errors.As(err, &failure) {
		failure = &keptRoleDrainError{lanes: []keptLaneFailure{{err: err}}}
	}
	standing := make([]error, 0, 1+len(failure.lanes))
	if failure.discovery != nil {
		standing = append(standing, failure.discovery)
	}
	unconfirmed := false
	for _, lane := range failure.lanes {
		if failure.shutDown && !lane.unconfirmed && unanswered(lane.err) && !errors.Is(lane.err, bus.ErrPublishDenied) {
			cfg.logger.Warn("listener kept role drain stopped at the listener's shutdown on a failure of its NATS connection",
				slog.String("role", role),
				slog.String("failed", lane.failed),
				slog.String("error", lane.err.Error()))
			continue
		}
		standing = append(standing, lane.err)
		unconfirmed = unconfirmed || lane.unconfirmed
	}
	if len(standing) == 0 {
		return
	}
	cfg.logger.Error("listener kept role drain failed",
		slog.String("role", role),
		slog.String("error", errors.Join(standing...).Error()),
		slog.Bool("unconfirmed", unconfirmed),
		slog.Bool("window_ended", failure.windowEnded),
		slog.Bool("discovery", failure.discovery != nil))
}

type roleKeepDrainEnd int

const (
	roleKeepLaneDrained roleKeepDrainEnd = iota
	roleKeepWorkLeft
	roleKeepLaneBusy
	roleKeepHolderMoved
	roleKeepCopyWaits
	roleKeepDrainFailed
	roleKeepGiveUpLeft
	roleKeepAwaitsWalk
)

type roleKeepDrainResult struct {
	end         roleKeepDrainEnd
	forwarded   int
	ended       int
	waiting     uint64
	unconfirmed bool
	searched    bus.KeptSearch
	awaited     *keptWalkAwaited
}

func roleKeepDrainBackoff(last time.Duration) time.Duration {
	if last <= 0 {
		return roleKeepDrainRetryPause
	}
	return min(2*last, roleKeepDrainRetryCap)
}

func drainKeptRole(ctx context.Context, cfg listenerDeliveryHandlerConfig, role string, now func() time.Time) error {
	_, err := drainKeptLanes(ctx, cfg, role, now, nil)
	return err
}

func drainKeptLanes(ctx context.Context, cfg listenerDeliveryHandlerConfig, role string, now func() time.Time, held func()) ([]keptLaneOutcome, error) {
	guard := &keptRoleGuard{release: held, held: held != nil, take: func(ctx context.Context) (func(), bool) { return cfg.roleKeepDrains.hold(ctx, role) }}
	defer guard.letGo()
	if cfg.edge != nil || !guard.held && !guard.retake(ctx) {
		return nil, nil
	}
	return handOverKeptRole(ctx, cfg, role, now, guard)
}

type keptLaneHead struct {
	last      uint64
	cursorSeq uint64
	cursor    bus.KeptRoleCursor
	written   time.Time
	left      bool
	searched  bus.KeptSearch
}

func readKeptLaneHead(ctx context.Context, client *bus.Client, lane keptLane) (keptLaneHead, error) {
	return readKeptLaneHeadSpaced(ctx, client, lane, func() bool { return true })
}

func readKeptLaneHeadSpaced(ctx context.Context, client *bus.Client, lane keptLane, next func() bool) (keptLaneHead, error) {
	if !next() {
		return keptLaneHead{}, cmp.Or(ctx.Err(), errKeptReadsSpent)
	}
	last, err := client.LastStoredMessage(ctx, lane.subject())
	if errors.Is(err, nats.ErrMsgNotFound) {
		return keptLaneHead{}, nil
	}
	if err != nil {
		return keptLaneHead{}, fmt.Errorf("read role %s's kept lane: %w", lane.role, err)
	}
	if !next() {
		return keptLaneHead{}, cmp.Or(ctx.Err(), errKeptReadsSpent)
	}
	stored, err := client.ReadKeptRoleCursorAt(ctx, lane.role, lane.cursorSubject())
	if err != nil {
		return keptLaneHead{}, err
	}
	return keptLaneHead{
		last:      last.Sequence,
		cursorSeq: stored.Sequence,
		cursor:    stored.Cursor,
		written:   stored.Written,
		left:      stored.Cursor.Kept < last.Sequence,
	}, nil
}

func walkKeptRole(ctx context.Context, cfg listenerDeliveryHandlerConfig, keptLane keptLane, holder string, entry session.SessionEntry, head keptLaneHead, now func() time.Time, owe func(report func())) (roleKeepDrainResult, error) {
	role := keptLane.role
	ctx, cancel := context.WithTimeout(ctx, roleKeepDrainWindow)
	defer cancel()

	result := roleKeepDrainResult{searched: head.searched}
	if head.cursor.ClaimOutstanding(head.written, now) {
		cfg.logger.LogEvent(slog.LevelDebug, "listener kept role drain left the lane to the drain holding a claim",
			slog.String("role", role),
			slog.String("session_id", holder),
			slog.Uint64("claiming", head.cursor.Claiming))
		result.end = roleKeepLaneBusy
		return result, nil
	}

	lane := &roleKeepLaneCursor{cfg: cfg, role: role, keepFor: keptLane.keepFor, holder: holder, subject: keptLane.cursorSubject(), seq: head.cursorSeq, stored: head.cursor}
	endCopy := func(next keptNext, judged keptCopyVerdict) error {
		if judged.step == keptCopyEnd {
			ended := next.stored.Sequence
			if _, err := lane.advance(ctx, keptMove{stream: next.stream, to: ended, cover: next.cover, ended: ended}, false); err != nil {
				var unsettled *unsettledConfirm
				if errors.As(err, &unsettled) {
					unsettled.report = func() {
						if judged.report != nil {
							judged.report()
						}
					}
				}
				return err
			}
			result.ended++
			if judged.report != nil {
				judged.report()
			}
			return nil
		}
		end := endKeptCopyWithDeadLetter
		if judged.step == keptCopyExpiryNotice {
			end = endKeptCopyWithExpiryNotice
		}
		ended, unconfirmed, err := end(ctx, lane, next, judged)
		if ended {
			result.ended++
		}
		if err != nil {
			result.unconfirmed = unconfirmed
		}
		return err
	}
	var holderEpoch uint64
	for scanned := 0; ; scanned++ {
		if scanned >= cfg.keptScanBound() || result.forwarded >= cfg.keptDrainBound() {
			result.end = roleKeepWorkLeft
			return result, nil
		}
		if holder != "" {
			held, epoch, err := roleKeepDrainHolds(ctx, cfg, role, holder)
			if err != nil {
				result.end = roleKeepDrainFailed
				return result, fmt.Errorf("read role %s's claim before its kept lane after %d: %w", role, lane.stored.Kept, err)
			}
			if !held {
				cfg.logger.LogEvent(slog.LevelInfo, "listener kept role drain left the lane: the role's claim no longer names its holder",
					slog.String("role", role),
					slog.String("session_id", holder))
				result.end = roleKeepHolderMoved
				return result, nil
			}
			holderEpoch = epoch
		}
		next, searched, err := nextKeptCopy(ctx, cfg, keptLane, lane.stored.Kept, result.searched)
		result.searched = searched
		if errors.Is(err, nats.ErrMsgNotFound) {
			result.end = roleKeepLaneDrained
			return result, nil
		}
		var gap *keptGap
		if errors.As(err, &gap) {
			move := keptMove{stream: gap.stream, to: gap.to, cover: gap.cover, reason: gap.reason}
			if move.to <= lane.stored.Kept {
				continue
			}
			if _, err := lane.advance(ctx, move, false); err != nil {
				result.end, err = roleKeepWriteFailed(err)
				return result, err
			}
			continue
		}
		var unread *keptCopyUnread
		if errors.As(err, &unread) {
			// As at a waiting copy, the cursor stays before it: the leader that cannot read the copy
			// proves only that, and the stretch is read again from the cursor under the next leader.
			cfg.logger.LogEvent(slog.LevelWarn, keptCopyUnreadLine,
				slog.String("role", role),
				slog.Duration("keep_for", keptLane.keepFor),
				slog.Uint64("kept", lane.stored.Kept),
				slog.Uint64("copy", unread.seq))
			result.end, result.waiting = roleKeepCopyWaits, unread.seq
			return result, nil
		}
		if errors.As(err, &result.awaited) {
			result.end, result.waiting = roleKeepAwaitsWalk, lane.stored.Kept+1
			return result, nil
		}
		if err != nil {
			result.end = roleKeepDrainFailed
			return result, fmt.Errorf("read role %s's kept lane after %d: %w", role, lane.stored.Kept, err)
		}
		stored := next.stored
		claim := keptCopyClaimOf(lane.stored, stored.Sequence)
		var tookUnread error
		judged := judgeKeptRoleCopy(cfg, role, holder, entry, stored, claim, now, func(key bus.MsgKey, recipient string) bool {
			if !cfg.dedupeCache.Seen(key, recipient) && !cfg.attemptCache.Seen(key, recipient) {
				return false
			}
			var took bool
			took, tookUnread = holderTook(ctx, cfg, role, recipient, stored)
			return took
		})
		if tookUnread != nil {
			result.end = roleKeepDrainFailed
			return result, fmt.Errorf("read whether %s took role %s's kept message at %d: %w", holder, role, stored.Sequence, tookUnread)
		}
		if judged.turnsOnHolder {
			withheld, err := keptRoleWithheld(ctx, cfg, role, holder)
			if err != nil {
				result.end = roleKeepDrainFailed
				return result, fmt.Errorf("read the projects of role %s's holder %s before its kept message at %d: %w", role, holder, stored.Sequence, err)
			}
			if withheld {
				cfg.logger.LogEvent(slog.LevelInfo, "listener kept role drain left the lane: the entry of the role's holder does not name the role's project",
					slog.String("role", role),
					slog.String("session_id", holder),
					slog.Uint64("sequence", stored.Sequence))
				judged = keptCopyVerdict{step: keptCopyWait, item: judged.item}
			}
		}
		if judged.publishes {
			report := judged.report
			judged.report = func() { owe(report) }
		}
		below := keptMove{stream: next.stream, to: stored.Sequence - 1, cover: next.cover}
		if judged.step == keptCopyWait {
			// The cursor stays where it is: a leader passes over a copy that is damaged on its own
			// disk, so the stretch before a waiting copy is read again from the cursor under the
			// next leader. The search the read made (result.searched) spares the next drain under
			// this leader that read.
			result.end, result.waiting = roleKeepCopyWaits, stored.Sequence
			return result, nil
		}
		if _, uncovered := lane.givenUp(below); uncovered {
			if _, err := lane.advance(ctx, below, false); err != nil {
				result.end, err = roleKeepWriteFailed(err)
				return result, err
			}
			next.cover = keptCover{after: below.to, through: below.to}
		}
		switch judged.step {
		case keptCopyEnd, keptCopyDeadLetter, keptCopyExpiryNotice:
			if err := endCopy(next, judged); err != nil {
				result.end, err = roleKeepWriteFailed(err)
				return result, err
			}
			continue
		}
		item := judged.item
		if err := lane.write(ctx, bus.KeptRoleCursor{Kept: lane.stored.Kept, Claiming: stored.Sequence}); err != nil {
			result.end, err = roleKeepWriteFailed(err)
			return result, err
		}
		handed := roleForward{item: item, sessionID: holder, holderEpoch: holderEpoch}
		forward := handed.forwarded()
		forward.DedupeKey = keptForwardKey(stored, item, holder)
		keptAt := keptCopyStart(stored).UnixMilli()
		forward.KeptAt = &keptAt
		key := bus.MsgIDKey(item)
		cfg.attemptCache.Record(key, holder)
		held, sequence, duplicate, forwarded := forwardKeptCopy(ctx, cfg, role, stored, handed, forward)
		if errors.Is(forwarded, errLateFrameKeyConflict) || errors.Is(forwarded, errKeptKeyConflict) {
			cfg.attemptCache.Clear(key, holder)
			if err := endCopy(next, keptKeyConflictVerdict(&cfg, role, stored, item, judged.at, claim.forwardUnconfirmed())); err != nil {
				result.end, err = roleKeepWriteFailed(err)
				return result, err
			}
			continue
		}
		if copyTooLarge(forwarded) {
			cfg.attemptCache.Clear(key, holder)
			var metadata *bus.KeptMetadataTooLargeError
			if err := endCopy(next, keptTooLargeVerdict(&cfg, role, stored, item, judged.at, duplicate || claim.forwardUnconfirmed(), errors.As(forwarded, &metadata), slog.String("error", forwarded.Error()))); err != nil {
				result.end, err = roleKeepWriteFailed(err)
				return result, err
			}
			continue
		}
		if forwarded != nil {
			cfg.attemptCache.Clear(key, holder)
			known := duplicate || claim.forwardUnconfirmed()
			var unconfirmed uint64
			if known || forwardUnsettled(forwarded) {
				unconfirmed = stored.Sequence
			}
			result.unconfirmed = known || mayHaveStored(forwarded)
			result.end = roleKeepDrainFailed
			return result, lane.release(ctx, lane.stored.Kept, unconfirmed, fmt.Errorf("forward role %s's kept message %s to %s: %w", role, item.EventID, holder, forwarded))
		}
		recordForwarded(cfg, holder, item, held, sequence)
		landed, err := lane.advance(ctx, keptMove{stream: next.stream, to: stored.Sequence, cover: next.cover, ended: stored.Sequence}, true)
		report := func() {
			finishRoleForward(cfg, handed, forwarded,
				slog.String("role", role),
				slog.String("source_session", item.SourceSession),
				slog.String("dedupe_key", held.DedupeKey),
				slog.Int64("kept_at", keptAt))
		}
		if !landed {
			reportWhenSettled(err, report)
			result.unconfirmed = true
			result.end, err = roleKeepWriteFailed(err)
			return result, err
		}
		result.forwarded++
		report()
		if err != nil {
			result.end, err = roleKeepWriteFailed(err)
			return result, err
		}
	}
}

func roleKeepDrainHolds(ctx context.Context, cfg listenerDeliveryHandlerConfig, role, holder string) (bool, uint64, error) {
	claimed, epoch, err := readRoleClaimHolder(ctx, cfg, role)
	if err != nil {
		return false, 0, err
	}
	return claimed == holder, epoch, nil
}

func readRoleClaimHolder(ctx context.Context, cfg listenerDeliveryHandlerConfig, role string) (string, uint64, error) {
	readCtx, cancel := clock.WithShownTimeout(cfg.clk(), ctx, listenerClaimReadTimeout)
	defer cancel()
	claim, err := cfg.registry.RoleClaimFromLeader(readCtx, role)
	if err != nil {
		return "", 0, err
	}
	return claim.HolderSessionID, claim.HolderEpoch(), nil
}

type leaderRoleClaims struct{ registry *store.Registry }

func (c leaderRoleClaims) RoleClaim(ctx context.Context, role string) (store.RoleClaim, error) {
	return c.registry.RoleClaimFromLeader(ctx, role)
}

func keptRoleWithheld(ctx context.Context, cfg listenerDeliveryHandlerConfig, role, holder string) (bool, error) {
	project, _ := contracts.ParseRoleClaimKey(role)
	if cfg.privateProjects == nil || project == "" || project == contracts.NoProject {
		return false, nil
	}
	private, readable := cfg.privateProjects()
	if readable && !slices.Contains(private, project) {
		return false, nil
	}
	readCtx, cancel := clock.WithShownTimeout(cfg.clk(), ctx, sendRequestBound(roleHolderReadTimeout))
	defer cancel()
	entry, err := cfg.sessions.RefreshFromLeader(readCtx, holder)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return true, nil
	}
	return err == nil && !slices.Contains(entry.TokenProjects().Received(), project), err
}

func keptCopyKeptBy(kind bus.KeptCopyKind) string {
	switch kind {
	case bus.KeptCopyOutbox:
		return keptByDispatchOutbox
	case bus.KeptCopyDispatchKept:
		return keptByDispatchKeepFor
	default:
		return keptByListener
	}
}

type keptCopyClaim struct {
	kind        keptCopyClaimKind
	unconfirmed bool
	metadata    bool
}

type keptCopyClaimKind uint8

const (
	keptCopyUnclaimed keptCopyClaimKind = iota
	keptCopyForwardClaimed
	keptCopyModeClaimed
	keptCopyExpiryClaimed
	keptCopyKeyConflictClaimed
	keptCopyTooLargeClaimed
)

func (c keptCopyClaim) forwardUnconfirmed() bool {
	return c.kind == keptCopyForwardClaimed || c.unconfirmed
}

func keptCopyClaimOf(cursor bus.KeptRoleCursor, seq uint64) keptCopyClaim {
	switch {
	case cursor.Claiming == 0 && cursor.ForwardUnconfirmed == seq:
		return keptCopyClaim{kind: keptCopyForwardClaimed}
	case cursor.Claiming != seq:
		return keptCopyClaim{kind: keptCopyUnclaimed}
	case cursor.DeadLetter == "":
		return keptCopyClaim{kind: keptCopyForwardClaimed}
	}
	reason, unconfirmed := strings.CutSuffix(cursor.DeadLetter, unconfirmedClaimSuffix)
	switch rolenotice.Reason(reason) {
	case rolenotice.DeliveryMode:
		return keptCopyClaim{kind: keptCopyModeClaimed, unconfirmed: unconfirmed}
	case rolenotice.Expired, rolenotice.ForgedSource:
		return keptCopyClaim{kind: keptCopyExpiryClaimed, unconfirmed: unconfirmed}
	case rolenotice.KeyConflict:
		return keptCopyClaim{kind: keptCopyKeyConflictClaimed, unconfirmed: unconfirmed}
	case rolenotice.TooLarge:
		return keptCopyClaim{kind: keptCopyTooLargeClaimed, unconfirmed: unconfirmed}
	case rolenotice.Reason(string(rolenotice.TooLarge) + "_metadata"):
		return keptCopyClaim{kind: keptCopyTooLargeClaimed, unconfirmed: unconfirmed, metadata: true}
	}
	return keptCopyClaim{kind: keptCopyExpiryClaimed}
}

type keptCopyStep uint8

const (
	keptCopyForward keptCopyStep = iota
	keptCopyEnd
	keptCopyDeadLetter
	keptCopyExpiryNotice
	keptCopyWait
)

type keptCopyVerdict struct {
	step          keptCopyStep
	item          contracts.Envelope
	at            time.Time
	report        func()
	publishes     bool
	turnsOnHolder bool
	drop          rolenotice.Drop
}

func judgeKeptRoleCopy(cfg listenerDeliveryHandlerConfig, role, holder string, entry session.SessionEntry, stored bus.StoredMessage, claim keptCopyClaim, now func() time.Time, seen func(key bus.MsgKey, recipient string) bool) keptCopyVerdict {
	item, err := bus.ReadKeptCopy(stored, role)
	if refused, ok := errors.AsType[bus.KeptFrameRefused](err); ok {
		return keptCopyVerdict{step: keptCopyEnd, report: func() {
			refuseStoredFrame(cfg, stored.Subject, stored.Data, string(refused))
		}}
	}
	if err != nil {
		line := "listener kept role message cannot be decoded"
		if errors.Is(err, bus.ErrInvalidKeptIdentity) {
			line = "listener kept role message has invalid identity metadata"
		}
		return keptCopyVerdict{step: keptCopyEnd, item: item, report: func() {
			cfg.roleKeptUndecodable.Inc()
			cfg.logger.Error(line,
				slog.String("role", role),
				slog.Uint64("sequence", stored.Sequence),
				slog.String("error", err.Error()))
		}}
	}
	at := now()
	if isWithdrawnFrame(item, stored, role) {
		return keptCopyVerdict{step: keptCopyEnd, item: item, report: func() {
			cfg.logger.Info("listener kept role lane holds a withdrawn forward; nothing is forwarded for it",
				slog.String("role", role),
				slog.String("event_id", item.EventID),
				slog.String("source_session", item.SourceSession),
				slog.String("dedupe_key", item.DedupeKey),
				slog.Uint64("sequence", stored.Sequence))
		}}
	}
	if judged := judgeSource(cfg, stored.Subject, stored.Keep.Origin, stored.Data); judged.reason != "" {
		kind := bus.ClassifyKeptCopyFor(item, stored.Keep.For)
		untold := unaccountedKeptCopy(kind, claim.forwardUnconfirmed())
		return keptCopyVerdict{
			step: keptDropStep(kind), item: item, at: at,
			drop: rolenotice.Drop{Reason: rolenotice.ForgedSource, Forwarded: claim.forwardUnconfirmed()},
			report: func() {
				untold.count(cfg)
				cfg.reportSourceRefusal(originCopyDrain, holder, role, stored.Subject, stored.MsgID, "", stored.Sequence, judged)
			},
		}
	}
	if claim.kind == keptCopyKeyConflictClaimed {
		return keptKeyConflictVerdict(&cfg, role, stored, item, at, claim.forwardUnconfirmed())
	}
	if claim.kind == keptCopyTooLargeClaimed {
		return keptTooLargeVerdict(&cfg, role, stored, item, at, claim.forwardUnconfirmed(), claim.metadata)
	}
	kind := bus.ClassifyKeptCopyFor(item, stored.Keep.For)
	untold := unaccountedKeptCopy(kind, claim.forwardUnconfirmed())
	endDrop := func(report func(), drop rolenotice.Drop) keptCopyVerdict {
		drop.Forwarded = claim.forwardUnconfirmed()
		return keptCopyVerdict{step: keptDropStep(kind), item: item, at: at, report: report, drop: drop}
	}
	if claim.kind == keptCopyModeClaimed {
		switch {
		case kind == bus.KeptCopySession:
			mode, err := native.DeliveryMode(item.Payload)
			return endDrop(nil, rolenotice.Drop{Reason: rolenotice.DeliveryMode, Mode: mode, Unreadable: err != nil})
		case kind.IsDispatch():
			return endDrop(nil, rolenotice.Drop{Reason: rolenotice.DeliveryMode})
		}
	}
	if claim.kind == keptCopyExpiryClaimed || keptCopyExpired(at, stored) {
		age := at.Sub(keptCopyStart(stored))
		stale := stored.Keep.For == 0 && claim.kind == keptCopyUnclaimed && at.Sub(stored.Time) > keptCopyWindow(stored)+roleKeepStaleAfter
		report := keptRoleDroppedReport(cfg, role, holder, stored, item, kind, age, stale, untold)
		return endDrop(report, rolenotice.Drop{Reason: rolenotice.Expired, Holder: holder != ""})
	}
	if holder == "" {
		return keptCopyVerdict{step: keptCopyWait, item: item}
	}
	verdict := beforeForward(item, holder, entry, seen)
	switch verdict.kind {
	case forwardAllowed:
		return keptCopyVerdict{step: keptCopyForward, item: item, at: at, turnsOnHolder: true}
	case forwardModeUnadvertised, forwardModeUnreadable:
		report := keptRoleRefusalReport(cfg, role, holder, item, stored, verdict, untold)
		judged := endDrop(report, rolenotice.Drop{Reason: rolenotice.DeliveryMode, Mode: verdict.mode, Unreadable: verdict.kind == forwardModeUnreadable})
		judged.publishes, judged.turnsOnHolder = true, true
		return judged
	default:
		report := keptRoleRefusalReport(cfg, role, holder, item, stored, verdict, keptCopyUntold{})
		return keptCopyVerdict{step: keptCopyEnd, item: item, report: report, turnsOnHolder: true}
	}
}

func keptDropStep(kind bus.KeptCopyKind) keptCopyStep {
	switch {
	case kind == bus.KeptCopySession:
		return keptCopyDeadLetter
	case kind.IsDispatch():
		return keptCopyExpiryNotice
	default:
		return keptCopyEnd
	}
}

func keptKeyConflictVerdict(cfg *listenerDeliveryHandlerConfig, role string, stored bus.StoredMessage, item contracts.Envelope, at time.Time, forwarded bool) keptCopyVerdict {
	kind := bus.ClassifyKeptCopyFor(item, stored.Keep.For)
	verdict := keptCopyVerdict{
		step: keptDropStep(kind),
		item: item, at: at,
		drop: rolenotice.Drop{Reason: rolenotice.KeyConflict, Forwarded: forwarded},
	}
	if verdict.step == keptCopyEnd {
		logger, count := cfg.logger, cfg.messagesDelivered
		topic, event, key := item.Topic, item.EventID, item.DedupeKey
		untold := unaccountedKeptCopy(kind, forwarded)
		verdict.report = func() {
			count.Inc([2]string{"delivery_status", "failed"})
			untold.count(*cfg)
			attrs := append([]slog.Attr{
				slog.String("role", role),
				slog.String("dedupe_key", key),
				slog.Uint64("sequence", stored.Sequence),
				slog.String("reason", string(rolenotice.KeyConflict)),
			}, untold.attrs()...)
			logger.DeliveryLog(slog.LevelError, "listener dropped a conflicting kept role message with no sender",
				"", topic, event, "failed", attrs...)
		}
	}
	return verdict
}

func keptTooLargeVerdict(cfg *listenerDeliveryHandlerConfig, role string, stored bus.StoredMessage, item contracts.Envelope, at time.Time, forwarded, metadata bool, attrs ...slog.Attr) keptCopyVerdict {
	kind := bus.ClassifyKeptCopyFor(item, stored.Keep.For)
	untold := unaccountedKeptCopy(kind, forwarded)
	return keptCopyVerdict{
		step: keptDropStep(kind),
		item: item, at: at,
		drop: rolenotice.Drop{Reason: rolenotice.TooLarge, Forwarded: forwarded, Metadata: metadata},
		report: func() {
			untold.count(*cfg)
			reportOriginCopyTooLarge(*cfg, slog.LevelError, originCopyDrain, stored.Keep.Origin, stored.Sequence, item,
				slices.Concat([]slog.Attr{slog.String("role", role)}, attrs, untold.attrs())...)
		},
	}
}

func keptRoleDroppedReport(cfg listenerDeliveryHandlerConfig, role, holder string, stored bus.StoredMessage, item contracts.Envelope, kind bus.KeptCopyKind, age time.Duration, stale bool, untold keptCopyUntold) func() {
	keptBy := keptCopyKeptBy(kind)
	return func() {
		cfg.roleKeptExpired.Inc([2]string{"kept_by", keptBy}, [2]string{"stale", strconv.FormatBool(stale)})
		cfg.outcomes.keptExpired(countedDelivery{streamSeq: stored.Sequence, subject: stored.Subject, role: role})
		untold.count(cfg)
		attrs := append([]slog.Attr{
			slog.String("role", role),
			slog.String("source_session", item.SourceSession),
			slog.String("kept_by", keptBy),
			slog.Bool("stale", stale),
			slog.String("age", age.String()),
			slog.String("dedupe_key", item.DedupeKey),
			slog.Uint64("sequence", stored.Sequence),
		}, untold.attrs()...)
		cfg.logger.DeliveryLog(untold.level(slog.LevelWarn), roleKeptDroppedLine,
			holder, item.Topic, item.EventID, "expired", attrs...)
	}
}

type keptCopyUntold struct{ untold, forwarded bool }

func unaccountedKeptCopy(kind bus.KeptCopyKind, forwarded bool) keptCopyUntold {
	return keptCopyUntold{untold: kind == bus.KeptCopyUnanswered, forwarded: forwarded}
}

func (u keptCopyUntold) level(otherwise slog.Level) slog.Level {
	if u.untold {
		return slog.LevelError
	}
	return otherwise
}

func (u keptCopyUntold) attrs() []slog.Attr {
	if u.untold && u.forwarded {
		return []slog.Attr{slog.Bool("forward_unconfirmed", true)}
	}
	return nil
}

func (u keptCopyUntold) count(cfg listenerDeliveryHandlerConfig) {
	if u.untold {
		cfg.roleKeptExpiredUnaccounted.Inc()
	}
}

func claimReason(d rolenotice.Drop) string {
	reason := string(d.Reason)
	if d.Reason == rolenotice.TooLarge && d.Metadata {
		reason += "_metadata"
	}
	if d.Forwarded {
		reason += unconfirmedClaimSuffix
	}
	return reason
}

const receiptKeyPrefix = "envoy.receipt."
const deadLetterKeyPrefix = rolenotice.KeyPrefix

func keptRoleDeadLetter(role string, stored bus.StoredMessage, item contracts.Envelope, dropped time.Time, drop rolenotice.Drop) (contracts.Envelope, string) {
	reportTo, _ := daemonReports(item, stored.Keep)
	drop.Former = bus.KeptCopyFormer(stored, item, role)
	drop.KeepFor = stored.Keep.For
	return rolenotice.ListenerDeadLetter(rolenotice.Notice{
		Role:      role,
		Copy:      item,
		Key:       keptCopyKey(item, stored, role),
		KeptAt:    keptCopyStart(stored),
		DroppedAt: dropped,
		Drop:      drop,
	}, stored.Sequence, reportTo)
}

func daemonReports(item contracts.Envelope, keep bus.Keep) (string, bool) {
	project, daemon := strings.CutPrefix(item.SourceSession, ciphertoken.LegionDaemonSessionPrefix)
	if !keep.Receipts || !daemon || project == "" {
		return "", false
	}
	return bus.LegionReportSubject(project), true
}

func keptCopyReceipt(role, msgID string, stored bus.StoredMessage, item contracts.Envelope) bus.KeptReceipt {
	return owedReceipt(role, msgID, keptCopyKey(item, stored, role), item, stored.Keep)
}

func owedReceipt(role, msgID, key string, item contracts.Envelope, keep bus.Keep) bus.KeptReceipt {
	if _, daemon := daemonReports(item, keep); !daemon || bus.ClassifyKeptCopyFor(item, keep.For) != bus.KeptCopySession {
		return bus.KeptReceipt{}
	}
	return bus.KeptReceipt{ID: receiptKeyPrefix + role + "." + msgID, Key: key, Role: role}
}

func keptRoleReceipt(owed bus.KeptReceipt, item contracts.Envelope, holder string, storedAt, took time.Time) (contracts.Envelope, string, bool) {
	topic, daemon := daemonReports(item, bus.Keep{Receipts: true})
	if owed.Project != "" {
		topic, daemon = bus.LegionReportSubject(owed.Project), true
	}
	if !daemon {
		return contracts.Envelope{}, "", false
	}
	took = took.UTC()
	stored := "Envoy stored the message for session " + holder + " at " + storedAt.UTC().Format(time.RFC3339) + "."
	if item.KeptAt != nil {
		stored = "Envoy kept the message at " + time.UnixMilli(*item.KeptAt).UTC().Format(time.RFC3339) + "."
	}
	text := strings.Join([]string{
		"Session " + holder + ", which holds role " + owed.Role + ", took a message that you published to the role.",
		"The event ID of the message is " + item.EventID + ".",
		rolenotice.Named(item),
		stored + " Session " + holder + " took the message by " + took.Format(time.RFC3339) + ".",
		"The key of the message is " + owed.Key + ".",
	}, "\n")
	return contracts.Envelope{
		EventID:         id.Keyed(owed.ID),
		Source:          "envoy",
		SourceEventID:   item.EventID,
		SourceDedupeKey: owed.Key,
		Topic:           topic,
		DedupeKey:       owed.ID,
		IssuedAt:        took.UnixMilli(),
		PayloadSummary:  "Session " + holder + " took your message to role " + owed.Role + ".",
		Payload:         text,
		TraceID:         id.New(),
	}, owed.ID, true
}

func keptCopyKey(item contracts.Envelope, stored bus.StoredMessage, role string) string {
	return sendersKey(takenFrameOriginal(item, stored, role).DedupeKey)
}

func sendersKey(dedupeKey string) string {
	return strings.TrimPrefix(strings.TrimPrefix(dedupeKey, contracts.RoleForwardDedupePrefix), bus.PublishDedupePrefix)
}

func noticeRefusal(sender string, notice contracts.Envelope) error {
	if !native.ValidSubjectToken(sender) {
		return fmt.Errorf("source_session %q is not one subject token", sender)
	}
	return notice.Validate()
}

const deadLetterLimit = 16 << 10

func deadLetterRefusal(sender string, letter contracts.Envelope) error {
	if err := noticeRefusal(sender, letter); err != nil {
		return err
	}
	body, err := json.Marshal(letter)
	if err != nil {
		return fmt.Errorf("encode the dead letter: %w", err)
	}
	if len(body) >= deadLetterLimit {
		return fmt.Errorf("the dead letter has %d bytes, and it must have fewer than %d", len(body), deadLetterLimit)
	}
	return nil
}

func endKeptCopyWithDeadLetter(ctx context.Context, lane *roleKeepLaneCursor, next keptNext, judged keptCopyVerdict) (ended, unconfirmed bool, err error) {
	cfg, role, item, stored := lane.cfg, lane.role, judged.item, next.stored
	letter, msgID := keptRoleDeadLetter(role, stored, item, judged.at, judged.drop)
	_, daemon := daemonReports(item, stored.Keep)
	repeating := !daemon && lane.stored.Claiming == stored.Sequence && lane.stored.Notice.Nonce != ""
	var identity bus.NoticeIdentity
	if !daemon {
		identity = newNoticeIdentity()
		if repeating {
			identity = lane.stored.Notice
		}
		if letter, msgID, err = identifyNotice(letter, identity); err != nil {
			return false, false, err
		}
	}
	report := keptCopyEndReport{
		counter:     cfg.roleDeadLetters,
		deadLetter:  &countedDelivery{streamSeq: stored.Sequence, subject: stored.Subject, role: role},
		storedLine:  roleDeadLetterStoredLine,
		refusedLine: roleDeadLetterRefusedLine,
		attrs: []slog.Attr{
			slog.String("role", role),
			slog.String("event_id", item.EventID),
			slog.String("source_session", item.SourceSession),
			slog.String("reason", string(judged.drop.Reason)),
			slog.String("dead_letter_event_id", letter.EventID),
			slog.Uint64("sequence", stored.Sequence),
		},
	}
	if refusal := deadLetterRefusal(item.SourceSession, letter); refusal != nil {
		if _, err := lane.advance(ctx, keptMove{stream: next.stream, to: stored.Sequence, cover: next.cover, ended: stored.Sequence}, false); err != nil {
			var unsettled *unsettledConfirm
			if errors.As(err, &unsettled) {
				unsettled.report = func() { reportKeptCopyEnd(cfg, judged, report, refusal) }
			}
			return false, false, err
		}
		reportKeptCopyEnd(cfg, judged, report, refusal)
		return true, false, nil
	}
	what := fmt.Sprintf("send the dead letter of role %s's kept message %s to %s", role, item.EventID, item.SourceSession)
	publish := func(ctx context.Context) error { return cfg.publishDeadLetter(ctx, letter.Topic, letter, msgID) }
	if !daemon {
		path, err := chooseSessionNoticePath(ctx, cfg, item.SourceSession)
		if err != nil {
			failure := fmt.Errorf("%s: %w", what, err)
			if claimed := lane.stored; claimed.Claiming != stored.Sequence || claimed.DeadLetter != "" {
				return false, false, failure
			}
			return false, false, lane.releaseUnsentLetter(ctx, lane.stored.Kept, stored.Sequence, judged.drop, failure)
		}
		publish = func(ctx context.Context) error { return path.publish(ctx, cfg, letter, msgID) }
	}
	return endKeptCopyWithPublish(ctx, lane, next, keptCopyPublish{
		judged:    judged,
		claim:     claimReason(judged.drop),
		identity:  identity,
		repeating: repeating,
		publish:   publish,
		what:      what,
		report:    report,
	})
}

type keptCopyPublish struct {
	judged    keptCopyVerdict
	claim     string
	identity  bus.NoticeIdentity
	repeating bool
	publish   func(ctx context.Context) error
	what      string
	report    keptCopyEndReport
}

func endKeptCopyWithPublish(ctx context.Context, lane *roleKeepLaneCursor, next keptNext, end keptCopyPublish) (ended, unconfirmed bool, err error) {
	stored, kept := next.stored, lane.stored.Kept
	if err := lane.write(ctx, bus.KeptRoleCursor{Kept: kept, Claiming: stored.Sequence, DeadLetter: end.claim, Notice: end.identity}); err != nil {
		return false, false, err
	}
	published := end.publish(ctx)
	if published != nil && !forwardRefused(published) {
		failure := fmt.Errorf("%s: %w", end.what, published)
		if !bus.RequestUnsent(published) || end.repeating {
			return false, false, failure
		}
		return false, false, lane.releaseUnsentLetter(ctx, kept, stored.Sequence, end.judged.drop, failure)
	}
	landed, err := lane.advance(ctx, keptMove{stream: next.stream, to: stored.Sequence, cover: next.cover, ended: stored.Sequence}, true)
	if !landed {
		reportWhenSettled(err, func() { reportKeptCopyEnd(lane.cfg, end.judged, end.report, published) })
		return false, true, err
	}
	reportKeptCopyEnd(lane.cfg, end.judged, end.report, published)
	return true, false, err
}

type keptCopyEndReport struct {
	counter     *metrics.Counter
	deadLetter  *countedDelivery
	storedLine  string
	refusedLine string
	attrs       []slog.Attr
}

func reportKeptCopyEnd(cfg listenerDeliveryHandlerConfig, judged keptCopyVerdict, report keptCopyEndReport, refused error) {
	if judged.report != nil {
		judged.report()
	}
	if refused != nil {
		report.counter.Inc([2]string{"result", "refused"})
		cfg.logger.Error(report.refusedLine, append(report.attrs, slog.String("error", refused.Error()))...)
		return
	}
	report.counter.Inc([2]string{"result", "stored"})
	if report.deadLetter != nil {
		cfg.outcomes.deadLetter(*report.deadLetter)
	}
	cfg.logger.Info(report.storedLine, report.attrs...)
}

func keptCopyExpiry(role string, stored bus.StoredMessage, item contracts.Envelope, dropped time.Time, forwardUnconfirmed bool) bus.KeptCopyExpiry {
	notice := bus.KeptCopyExpiry{
		EventID:            item.EventID,
		SourceEventID:      item.SourceEventID,
		Role:               role,
		Attempt:            1,
		DedupeKey:          item.DedupeKey,
		Sequence:           stored.Sequence,
		KeptAt:             keptCopyStart(stored).UnixMilli(),
		DroppedAt:          dropped.UnixMilli(),
		ForwardUnconfirmed: forwardUnconfirmed,
	}
	if attempt, _, known := bus.ValidatedKeptAttempt(stored, item, role); known {
		notice.Attempt = attempt
	}
	if stored.Keep.Key != "" {
		notice.DedupeKey = stored.Keep.Key
	}
	if stored.Keep.For > 0 {
		notice.KeepFor = stored.Keep.For.String()
	}
	return notice
}

func endKeptCopyWithExpiryNotice(ctx context.Context, lane *roleKeepLaneCursor, next keptNext, judged keptCopyVerdict) (ended, unconfirmed bool, err error) {
	cfg, role, stored := lane.cfg, lane.role, next.stored
	notice := keptCopyExpiry(role, stored, judged.item, judged.at, judged.drop.Forwarded)
	return endKeptCopyWithPublish(ctx, lane, next, keptCopyPublish{
		judged:  judged,
		claim:   claimReason(judged.drop),
		publish: func(ctx context.Context) error { return cfg.publishExpiryNotice(ctx, notice) },
		what:    fmt.Sprintf("tell Dispatch role %s's kept message %s ended", role, judged.item.EventID),
		report: keptCopyEndReport{
			counter:     cfg.roleKeptExpiryNotices,
			storedLine:  roleExpiryNoticeLine,
			refusedLine: roleExpiryRefusedLine,
			attrs: []slog.Attr{
				slog.String("role", notice.Role),
				slog.String("event_id", notice.EventID),
				slog.String("kept_by", keptCopyKeptBy(bus.ClassifyKeptCopyFor(judged.item, stored.Keep.For))),
				slog.Int("attempt", notice.Attempt),
				slog.String("dedupe_key", notice.DedupeKey),
				slog.Uint64("sequence", stored.Sequence),
			},
		},
	})
}

var keptRoleRefusalLines = roleForwardRefusalLines{
	echo:             "listener passed over a kept role message its own sender has claimed the role for",
	repeat:           "listener passed over a kept role message the role's new holder already took",
	modeUnreadable:   "listener kept role message's delivery mode cannot be read unambiguously",
	modeUnadvertised: "listener kept role message's new holder does not advertise delivery mode",
}

func keptRoleRefusalReport(cfg listenerDeliveryHandlerConfig, role, holder string, item contracts.Envelope, stored bus.StoredMessage, verdict forwardVerdict, untold keptCopyUntold) func() {
	reported := takenFrameOriginal(item, stored, role)
	attrs := []slog.Attr{slog.String("role", role), slog.String("source_session", item.SourceSession)}
	outcome := refusedRoleForwardOutcome(verdict, reported, holder, keptRoleRefusalLines,
		untold.level(slog.LevelWarn), append(attrs, untold.attrs()...)...)
	return func() {
		applyDeliveryOutcome(cfg, reported, outcome)
		untold.count(cfg)
	}
}
