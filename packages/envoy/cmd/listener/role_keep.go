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
	"github.com/sjawhar/envoy/internal/roleframe"
	"github.com/sjawhar/envoy/internal/rolenotice"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/roleholder"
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

const roleKeepPassedMax = 100

const roleKeepPassedWindow = 20 * time.Second

const roleKeepStaleAfter = time.Hour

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
	roleKeptUnclaimed                    = roleKeepReason(roles.Unclaimed)
	roleKeptLapsed                       = roleKeepReason(roles.Lapsed)
	roleClaimUnread       roleKeepReason = "claim_unread"
	roleRecipientWithheld roleKeepReason = "recipient_withheld"
	roleRecipientUnread   roleKeepReason = "recipient_unread"
)

const roleKeepFailedLine = "listener kept role message publish failed"

type roleKeepLaneCursor struct {
	cfg     listenerDeliveryHandlerConfig
	role    string
	holder  string
	subject string
	seq     uint64
	cursor  bus.KeptRoleCursor
	at      bus.KeptRoleCursor
}

func newRoleKeepLaneCursor(cfg listenerDeliveryHandlerConfig, lane keptLane, holder string, head keptLaneHead) *roleKeepLaneCursor {
	at := bus.KeptRoleCursor{Kept: head.cursor.Kept, ForwardUnconfirmed: head.cursor.ForwardUnconfirmed, Passed: head.cursor.Passed}
	if at.ForwardUnconfirmed <= at.Kept {
		at.ForwardUnconfirmed = 0
	}
	c := &roleKeepLaneCursor{cfg: cfg, role: lane.role, holder: holder, subject: lane.cursorSubject(), seq: head.cursorSeq, cursor: head.cursor, at: at}
	if claimed := head.cursor.Claiming; claimed != 0 && keptCopyClaimOf(head.cursor, claimed).forwardUnconfirmed() {
		c.at = c.released(claimed, true)
	}
	return c
}

func (c *roleKeepLaneCursor) claiming(seq uint64, deadLetter string, notice bus.NoticeIdentity) bus.KeptRoleCursor {
	next := c.at
	next.Claiming = seq
	if i := next.PassedAt(seq); i >= 0 {
		next.Passed = slices.Clone(next.Passed)
		next.Passed[i].DeadLetter, next.Passed[i].Notice = deadLetter, notice
		return next
	}
	next.DeadLetter, next.Notice = deadLetter, notice
	if next.ForwardUnconfirmed <= seq {
		next.ForwardUnconfirmed = 0
	}
	return next
}

func (c *roleKeepLaneCursor) settled(seq uint64) bus.KeptRoleCursor {
	next := c.at
	if i := next.PassedAt(seq); i >= 0 {
		next.Passed = slices.Delete(slices.Clone(next.Passed), i, i+1)
		return next
	}
	next.Kept, next.ForwardUnconfirmed = seq, 0
	return next
}

func (c *roleKeepLaneCursor) passed(seq uint64, forwardUnconfirmed bool) bus.KeptRoleCursor {
	next := c.at
	next.Passed = slices.Clone(next.Passed)
	if i := next.PassedAt(seq); i >= 0 {
		next.Passed[i].ForwardUnconfirmed = forwardUnconfirmed
		return next
	}
	next.Passed = append(next.Passed, bus.PassedKeptCopy{Sequence: seq, ForwardUnconfirmed: forwardUnconfirmed})
	next.Kept, next.ForwardUnconfirmed = seq, 0
	return next
}

func (c *roleKeepLaneCursor) released(seq uint64, forwardUnconfirmed bool) bus.KeptRoleCursor {
	if c.at.PassedAt(seq) >= 0 {
		return c.passed(seq, forwardUnconfirmed)
	}
	next := c.at
	next.ForwardUnconfirmed = 0
	if forwardUnconfirmed {
		next.ForwardUnconfirmed = seq
	}
	return next
}

func (c *roleKeepLaneCursor) stands(seq uint64, cursor bus.KeptRoleCursor) {
	c.seq, c.cursor = seq, cursor
	if cursor.Claiming == 0 {
		cursor.EndID = ""
		c.at = cursor
	}
}

func (c *roleKeepLaneCursor) write(ctx context.Context, cursor bus.KeptRoleCursor) error {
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
	c.stands(next, cursor)
	return nil
}

func cursorReaches(stored, written bus.KeptRoleCursor) bool {
	return stored.Kept >= written.Kept &&
		!slices.ContainsFunc(stored.Passed, func(p bus.PassedKeptCopy) bool { return written.Settled(p.Sequence) })
}

func (c *roleKeepLaneCursor) confirm(ctx context.Context, cursor bus.KeptRoleCursor) (bool, error) {
	err := c.write(ctx, cursor)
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
	same := stored.Cursor
	same.EndID = cursor.EndID
	switch {
	case lostConnection(readErr) != nil:
		return false, &unsettledConfirm{role: c.role, holder: c.holder, subject: c.subject, cursor: cursor, err: err, readErr: readErr}
	case readErr != nil || !cursorReaches(stored.Cursor, cursor):
		return false, err
	case same.Equal(cursor):
		c.stands(stored.Sequence, cursor)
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
	cursor                bus.KeptRoleCursor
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
	if e.cursor.EndID != "" {
		stored, _, err := cfg.client.NextKeptMessage(bus.WithStoredReadOwner(ctx, bus.KeptRoleReadOwner, e.role), e.subject, e.after, bus.KeptSearch{})
		if err != nil {
			return false, err
		}
		var landed bus.KeptRoleCursor
		return json.Unmarshal(stored.Data, &landed) == nil && landed.EndID == e.cursor.EndID, nil
	}
	stored, err := cfg.client.ReadKeptRoleCursorAt(ctx, e.role, e.subject)
	return err == nil && cursorReaches(stored.Cursor, e.cursor), err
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
				slog.Uint64("kept", unsettled.cursor.Kept),
				slog.Bool("read_failed", readErr != nil))
			return
		}
		cfg.logger.LogEvent(slog.LevelDebug, "listener kept role drain found its unsettled cursor write stored once the connection was back",
			slog.String("role", unsettled.role),
			slog.String("session_id", unsettled.holder),
			slog.Uint64("kept", unsettled.cursor.Kept))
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

func (c *roleKeepLaneCursor) end(ctx context.Context, seq uint64) error {
	cursor := c.settled(seq)
	cursor.EndID = id.New()
	after := max(c.seq, cursor.Kept)
	err := c.write(ctx, cursor)
	if err == nil {
		return nil
	}
	if errors.Is(err, bus.ErrCursorMoved) || errors.Is(err, bus.ErrUnreadableSubject) {
		return err
	}
	stored, _, readErr := c.cfg.client.NextKeptMessage(bus.WithStoredReadOwner(ctx, bus.KeptRoleReadOwner, c.role), c.subject, after, bus.KeptSearch{})
	if lostConnection(readErr) != nil {
		return &unsettledConfirm{role: c.role, holder: c.holder, subject: c.subject, cursor: cursor, after: after, err: err, readErr: readErr}
	}
	if readErr != nil {
		return err
	}
	var landed bus.KeptRoleCursor
	if json.Unmarshal(stored.Data, &landed) != nil {
		return err
	}
	if landed.EndID == cursor.EndID {
		c.stands(stored.Sequence, cursor)
		c.cfg.logger.LogEvent(slog.LevelDebug, "listener kept role drain found its end write stored though the stream's answer was lost",
			slog.String("role", c.role),
			slog.String("session_id", c.holder),
			slog.Uint64("kept", cursor.Kept),
			slog.String("error", err.Error()))
		return nil
	}
	c.cfg.logger.LogEvent(slog.LevelDebug, "listener kept role drain found another walk's cursor write stored in place of its end write",
		slog.String("role", c.role),
		slog.String("session_id", c.holder),
		slog.Uint64("kept", cursor.Kept),
		slog.Uint64("stored_kept", landed.Kept),
		slog.Uint64("claiming", landed.Claiming),
		slog.String("error", err.Error()))
	return fmt.Errorf("role %s's kept-lane cursor holds another walk's write after %d, where this walk's end at kept %d went unanswered: %w", c.role, c.seq, cursor.Kept, bus.ErrCursorMoved)
}

func (c *roleKeepLaneCursor) release(ctx context.Context, seq uint64, forwardUnconfirmed bool, failure error) error {
	cursor := c.released(seq, forwardUnconfirmed)
	err := c.write(ctx, cursor)
	if bus.RequestUnsent(err) {
		return &unsentCursorWrite{lane: c, cursor: cursor, failure: failure, err: err}
	}
	if err != nil {
		c.releaseFailed(err)
	}
	return failure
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
	return roleKeepDrainFailed, err
}

type roleKeepGuards struct {
	guards    sync.Map
	started   sync.Map
	handovers context.Context
	cancel    context.CancelFunc
	running   inflight
	awaiting  func()
	walked    atomic.Pointer[keptCopyWalk]
}

func newRoleKeepGuards() *roleKeepGuards {
	handovers, cancel := context.WithCancel(context.Background())
	return &roleKeepGuards{handovers: handovers, cancel: cancel}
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

func roleKeepable(result roles.Resolution) bool {
	_, keepable := roleKeptReason(result)
	return keepable
}

func roleKeptReason(result roles.Resolution) (roleKeepReason, bool) {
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
	ctx, cancel := clock.WithShownTimeout(cfg.clk(), context.Background(), roleKeepPublishWindow)
	defer cancel()
	kept, err := storeKeptRoleCopy(ctx, cfg, role, item, cfg.keepPublish, keep)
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

const keptAgainMark = ":after:"

var errRepeatTooLarge = errors.New("the stream already knew this message, and its copy was handed over or has ended")

func storeKeptRoleCopy(ctx context.Context, cfg listenerDeliveryHandlerConfig, role string, item contracts.Envelope, publish keptRolePublish, keep bus.Keep) (keptRoleCopy, error) {
	item.HolderEpoch = nil
	subject := (keptLane{role: role, keepFor: keep.For}).subject()
	first := bus.KeptMsgID(bus.MsgIDKey(item).String(), role)
	msgID := first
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
	for {
		published := cfg.now()
		ack, err := publishPastInProcess(ctx, cfg.clk(), func() (bus.StoredAck, error) {
			return publish(ctx, subject, item, msgID, keep)
		})
		ownSend = ownSend || ack.Resent || mayHaveStored(err)
		if bus.Reconnected(ctx, err) {
			continue
		}
		if err != nil {
			return fail(fmt.Errorf("keep the role %s message on its kept lane under %s: %w", role, msgID, err))
		}
		if !ack.Duplicate {
			return keptRoleCopy{item: item, until: keptRoleCopyUntil(ctx, cfg, role, item, ack.Sequence, published, keep), sequence: ack.Sequence}, nil
		}
		known = true
		held, inside, err := heldKeptRoleCopy(ctx, cfg, role, ack.Sequence)
		if err != nil {
			return fail(fmt.Errorf("the role %s message under %s: %w", role, msgID, err))
		}
		if inside {
			held.repeat = !ownSend || held.item.EventID != item.EventID
			return held, nil
		}
		msgID = first + keptAgainMark + strconv.FormatUint(ack.Sequence, 10)
	}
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
	frame, err := roleframe.Read(stored.Data)
	if err != nil {
		return keptRoleCopy{}, false, nil
	}
	item := frame.Envelope()
	cursor, err := cfg.client.ReadKeptRoleCursorAt(ctx, role, lane.cursorSubject())
	if err != nil {
		return keptRoleCopy{}, false, err
	}
	if cursor.Cursor.Settled(seq) {
		return keptRoleCopy{}, false, nil
	}
	return keptRoleCopy{item: item, until: keptCopyDeadline(stored).UnixMilli(), sequence: seq}, true, nil
}

func readKeptRoleAt(ctx context.Context, client *bus.Client, role string, seq uint64) (bus.StoredMessage, keptLane, error) {
	if seq == 0 {
		return bus.StoredMessage{}, keptLane{}, nats.ErrMsgNotFound
	}
	ctx = bus.WithStoredReadOwner(ctx, bus.KeptRoleReadOwner, role)
	stored, err := client.NextStoredMessage(ctx, bus.KeptFilter(), seq)
	if err != nil {
		return bus.StoredMessage{}, keptLane{}, err
	}
	lane, ok := keptLaneOf(stored.Subject)
	if stored.Sequence != seq || !ok || lane.role != role {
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

func keepRoleLaneMessage(cfg listenerDeliveryHandlerConfig, role string, item contracts.Envelope, origin string, reason roleKeepReason, holder string) bool {
	kept, err := keepForNextHolder(cfg, role, item, bus.ForwardKeep(origin, bus.Keep{}))
	if originCopyTooLarge(err) {
		endLaneMessage(cfg, role, origin, item, err)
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

func logRecipientUnread(cfg listenerDeliveryHandlerConfig, role, holder string, item contracts.Envelope, err error) {
	cfg.logger.DeliveryLog(slog.LevelWarn, "listener could not read whether the role's holder may take the message",
		holder, item.Topic, item.EventID, string(roleRecipientUnread),
		slog.String("role", role),
		slog.String("error", err.Error()))
}

func runKeptRoleDrain(ctx context.Context, cfg listenerDeliveryHandlerConfig, role string) {
	ctx, cancel := clock.WithShownTimeout(cfg.clk(), ctx, roleKeepHandoverWindow)
	defer cancel()
	reportKeptRoleDrain(cfg, role, drainKeptRole(ctx, cfg, role, cfg.now))
}

func startHandover(cfg listenerDeliveryHandlerConfig, role string, run func(context.Context, listenerDeliveryHandlerConfig, string)) {
	started := cfg.roleKeepDrains.begin(role)
	admitted := cfg.roleKeepDrains.run(func(ctx context.Context) {
		if started != nil {
			defer started.Add(-1)
		}
		run(ctx, cfg, role)
	})
	if !admitted && started != nil {
		started.Add(-1)
	}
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
)

type roleKeepDrainResult struct {
	end         roleKeepDrainEnd
	forwarded   int
	ended       int
	looked      int
	waiting     uint64
	passed      []uint64
	unconfirmed bool
	searched    bus.KeptSearch
}

func roleKeepDrainBackoff(last time.Duration) time.Duration {
	if last <= 0 {
		return roleKeepDrainRetryPause
	}
	return min(2*last, roleKeepDrainRetryCap)
}

func drainKeptRole(ctx context.Context, cfg listenerDeliveryHandlerConfig, role string, now func() time.Time) error {
	if cfg.edge != nil {
		return nil
	}
	guard := &keptRoleGuard{take: func(ctx context.Context) (func(), bool) { return cfg.roleKeepDrains.hold(ctx, role) }}
	if !guard.retake(ctx) {
		return nil
	}
	defer guard.letGo()
	return handOverKeptRole(ctx, cfg, role, now, guard)
}

type keptLaneHead struct {
	last      uint64
	cursorSeq uint64
	cursor    bus.KeptRoleCursor
	written   time.Time
	left      bool
	searched  bus.KeptSearch
	looked    map[uint64]bool
}

func readKeptLaneHead(ctx context.Context, client *bus.Client, lane keptLane) (keptLaneHead, error) {
	last, err := client.LastStoredMessage(ctx, lane.subject())
	if errors.Is(err, nats.ErrMsgNotFound) {
		return keptLaneHead{}, nil
	}
	if err != nil {
		return keptLaneHead{}, fmt.Errorf("read role %s's kept lane: %w", lane.role, err)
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
		left:      stored.Cursor.Kept < last.Sequence || len(stored.Cursor.Passed) != 0,
	}, nil
}

type keptRoleWalk struct {
	cfg         listenerDeliveryHandlerConfig
	lane        keptLane
	holder      string
	holderEpoch uint64
	entry       session.SessionEntry
	head        keptLaneHead
	now         func() time.Time
	owe         func(report func())
	cursor      *roleKeepLaneCursor
	scanned     int
	silent      error
	cut         bool
	result      roleKeepDrainResult
}

func walkKeptRole(ctx context.Context, cfg listenerDeliveryHandlerConfig, lane keptLane, holder string, entry session.SessionEntry, head keptLaneHead, now func() time.Time, owe func(report func())) (roleKeepDrainResult, error) {
	ctx, cancel := context.WithTimeout(ctx, roleKeepDrainWindow)
	defer cancel()
	if head.cursor.ClaimOutstanding(head.written, now) {
		cfg.logger.LogEvent(slog.LevelDebug, "listener kept role drain left the lane to the drain holding a claim",
			slog.String("role", lane.role),
			slog.String("session_id", holder),
			slog.Uint64("claiming", head.cursor.Claiming))
		return roleKeepDrainResult{end: roleKeepLaneBusy, searched: head.searched}, nil
	}
	if head.looked == nil {
		head.looked = make(map[uint64]bool)
	}
	walk := &keptRoleWalk{
		cfg: cfg, lane: lane, holder: holder, entry: entry, head: head, now: now, owe: owe,
		cursor: newRoleKeepLaneCursor(cfg, lane, holder, head),
		result: roleKeepDrainResult{searched: head.searched},
	}
	err := walk.run(ctx)
	for _, passed := range walk.cursor.at.Passed {
		walk.result.passed = append(walk.result.passed, passed.Sequence)
	}
	return walk.result, err
}

func (w *keptRoleWalk) run(ctx context.Context) error {
	if w.head.cursor.DeadLetter != "" {
		over, err := w.stepLane(ctx)
		if err != nil || over && w.result.end != roleKeepLaneDrained && w.result.end != roleKeepCopyWaits {
			return err
		}
	}
	if over, err := w.stepPassed(ctx); over || err != nil {
		return err
	}
	for {
		if over, err := w.stepLane(ctx); over || err != nil {
			return err
		}
	}
}

func (w *keptRoleWalk) stepPassed(ctx context.Context) (over bool, err error) {
	order := slices.Clone(w.cursor.at.Passed)
	claimed := w.head.cursor.Claiming
	if i := w.head.cursor.PassedAt(claimed); i >= 0 {
		order = slices.Insert(slices.Delete(order, i, i+1), 0, w.head.cursor.Passed[i])
	}
	clk := w.cfg.clk()
	started := clk.Now()
	for _, passed := range order {
		seq := passed.Sequence
		if w.head.looked[seq] && seq != claimed {
			continue
		}
		if clk.Now().Sub(started) >= roleKeepPassedWindow {
			w.cut = true
			return false, nil
		}
		if over, err := w.begin(ctx); over || err != nil {
			return true, err
		}
		stored, err := readPassedKeptCopy(ctx, w.cfg, w.lane, seq)
		left := keptCopyPassed
		switch {
		case errors.Is(err, errKeptCopyLeftStream):
			if err := w.cursor.write(ctx, w.cursor.settled(seq)); err != nil {
				return true, w.writeFailed(err)
			}
		case errors.Is(err, nats.ErrMsgNotFound):
			w.cfg.logger.Warn("listener kept role drain could not read a passed copy that the stream should hold; the copy stays listed",
				slog.String("role", w.lane.role),
				slog.Uint64("sequence", seq))
		case err != nil:
			w.result.end = roleKeepDrainFailed
			return true, err
		default:
			if left, err = w.take(ctx, stored); err != nil || left == keptCopyStopped {
				return true, err
			}
		}
		if left != keptCopyGone {
			w.head.looked[seq] = true
			w.result.looked++
		}
	}
	return false, nil
}

var errKeptCopyLeftStream = errors.New("the kept copy left the stream")

func readPassedKeptCopy(ctx context.Context, cfg listenerDeliveryHandlerConfig, lane keptLane, seq uint64) (bus.StoredMessage, error) {
	ctx = bus.WithStoredReadOwner(ctx, bus.KeptRoleReadOwner, lane.role)
	stored, err := cfg.client.StoredCopyAt(ctx, seq)
	switch {
	case errors.Is(err, nats.ErrMsgNotFound):
		first, firstErr := cfg.client.FirstStoredSequence(ctx)
		if firstErr == nil && first > seq {
			err = errKeptCopyLeftStream
		}
		err = cmp.Or(firstErr, err)
	case err == nil && stored.Subject != lane.subject():
		err = errKeptCopyLeftStream
	}
	if err != nil {
		return bus.StoredMessage{}, fmt.Errorf("read role %s's passed kept copy at %d: %w", lane.role, seq, err)
	}
	return stored, nil
}

func (w *keptRoleWalk) stepLane(ctx context.Context) (over bool, err error) {
	if over, err := w.begin(ctx); over || err != nil {
		return true, err
	}
	kept := w.cursor.at.Kept
	stored, searched, err := nextKeptCopyOn(ctx, w.cfg, w.lane, kept, w.result.searched)
	w.result.searched = searched
	if errors.Is(err, nats.ErrMsgNotFound) {
		w.finish(roleKeepLaneDrained)
		return true, nil
	}
	if err != nil {
		w.result.end = roleKeepDrainFailed
		return true, fmt.Errorf("read role %s's kept lane after %d: %w", w.lane.role, kept, err)
	}
	left, err := w.take(ctx, stored)
	if err != nil || left == keptCopyStopped {
		return true, err
	}
	switch left {
	case keptCopyPassed:
		w.head.looked[stored.Sequence] = true
		w.result.looked++
	case keptCopyStays:
		w.result.waiting = stored.Sequence
		w.finish(roleKeepCopyWaits)
		return true, nil
	case keptCopyGone, keptCopyStopped:
	}
	return false, nil
}

func (w *keptRoleWalk) begin(ctx context.Context) (over bool, err error) {
	if w.scanned >= w.cfg.keptScanBound() || w.result.forwarded >= w.cfg.keptDrainBound() {
		w.result.end = roleKeepWorkLeft
		return true, nil
	}
	w.scanned++
	if w.holder == "" {
		return false, nil
	}
	held, epoch, err := roleKeepDrainHolds(ctx, w.cfg, w.lane.role, w.holder)
	if err != nil {
		w.result.end = roleKeepDrainFailed
		return true, fmt.Errorf("read role %s's claim before its kept lane after %d: %w", w.lane.role, w.cursor.at.Kept, err)
	}
	if !held {
		w.cfg.logger.LogEvent(slog.LevelInfo, "listener kept role drain left the lane: the role's claim no longer names its holder",
			slog.String("role", w.lane.role),
			slog.String("session_id", w.holder))
		w.result.end = roleKeepHolderMoved
		return true, nil
	}
	w.holderEpoch = epoch
	return false, nil
}

func (w *keptRoleWalk) finish(end roleKeepDrainEnd) {
	switch {
	case w.cut:
		end = roleKeepWorkLeft
	case len(w.cursor.at.Passed) != 0:
		end = roleKeepCopyWaits
	}
	w.result.end = end
}

func (w *keptRoleWalk) writeFailed(err error) error {
	w.result.end, err = roleKeepWriteFailed(err)
	return err
}

type keptCopyLeft uint8

const (
	keptCopyGone keptCopyLeft = iota
	keptCopyPassed
	keptCopyStays
	keptCopyStopped
)

func (w *keptRoleWalk) take(ctx context.Context, stored bus.StoredMessage) (keptCopyLeft, error) {
	seen := func(key bus.MsgKey, recipient string) bool {
		return w.cfg.dedupeCache.Seen(key, recipient) || w.cfg.attemptCache.Seen(key, recipient)
	}
	claim := keptCopyClaimOf(w.head.cursor, stored.Sequence)
	claim.unconfirmed = claim.unconfirmed || stored.Keep.Unconfirmed
	at := w.now()
	judged := judgeKeptRoleCopy(w.cfg, w.lane.role, w.holder, w.entry, stored, claim, func() time.Time { return at }, seen)
	endsSoon := w.cfg.keptCopyEndsSoon(stored, claim, judged, at)
	outcome, unanswered := recipientUndecided, false
	if judged.step == keptCopyForward || endsSoon {
		var err error
		if outcome, unanswered, err = w.judgeHolder(ctx, stored, judged); err != nil {
			return keptCopyStopped, err
		}
	}
	if endsSoon && unanswered {
		return w.move(ctx, stored, claim)
	}
	if judged.publishes {
		report := judged.report
		judged.report = func() { w.owe(report) }
	}
	switch judged.step {
	case keptCopyWait:
		return keptCopyStays, nil
	case keptCopyEnd, keptCopyDeadLetter, keptCopyExpiryNotice:
		return w.end(ctx, stored, judged)
	}
	switch outcome {
	case recipientAllowed:
		return w.forward(ctx, stored, judged, claim)
	case recipientUndecided:
		return w.leaveUndecided(ctx, stored.Sequence, claim.forwardUnconfirmed())
	}
	return w.passOver(ctx, stored.Sequence, claim.forwardUnconfirmed())
}

func (w *keptRoleWalk) judgeHolder(ctx context.Context, stored bus.StoredMessage, judged keptCopyVerdict) (outcome recipientOutcome, unanswered bool, err error) {
	item, forwards := judged.item, judged.step == keptCopyForward
	missing := func(err error) bool { return errors.Is(err, bus.ErrAuthorizationAnswerMissing) }
	switch {
	case w.holder == "":
		return recipientUndecided, w.cfg.copyUnanswered(ctx, w.lane.role, "", item, stored.Keep.Origin), nil
	case w.silent != nil && (forwards || missing(w.silent)) && w.cfg.recipientAccess().asks(item.Source):
		return recipientUndecided, missing(w.silent), nil
	}
	outcome, cause := w.cfg.judgeKeptRecipient(ctx, w.holder, item, stored.Keep.Origin)
	if outcome != recipientUndecided || cause == nil {
		return outcome, false, nil
	}
	if ctx.Err() != nil {
		w.result.end = roleKeepDrainFailed
		return outcome, false, fmt.Errorf("ask whether %s may take role %s's kept message %s: %w", w.holder, w.lane.role, item.EventID, cause)
	}
	logRecipientUnread(w.cfg, w.lane.role, w.holder, item, cause)
	ofThisCopy := errors.Is(cause, bus.ErrItemUndecided) || errors.Is(cause, errPrivateProjectsUnknown)
	if !ofThisCopy && (forwards || missing(cause)) {
		w.silent = cause
	}
	return outcome, missing(cause), nil
}

func (w *keptRoleWalk) move(ctx context.Context, stored bus.StoredMessage, claim keptCopyClaim) (keptCopyLeft, error) {
	seq, unconfirmed := stored.Sequence, claim.forwardUnconfirmed()
	if !w.cfg.waiting.ready(w.cfg.clk()) {
		return w.leaveUndecided(ctx, seq, unconfirmed)
	}
	item := storedWaitingItem(waitsForRole+w.lane.role, stored)
	if unconfirmed {
		item.header = messageHeader(item.header)
		item.header.Set(bus.KeptUnconfirmedHeader, "true")
	}
	if err := w.cursor.write(ctx, w.cursor.claiming(seq, "", bus.NoticeIdentity{})); err != nil {
		return keptCopyStopped, w.writeFailed(err)
	}
	if !w.cfg.waiting.move(ctx, w.cfg.clk(), item) {
		return w.leaveClaimed(ctx, seq, unconfirmed)
	}
	landed, err := w.cursor.confirm(ctx, w.cursor.settled(seq))
	if landed {
		w.result.ended++
	}
	if err != nil {
		return keptCopyStopped, w.writeFailed(err)
	}
	return keptCopyGone, nil
}

func (w *keptRoleWalk) leaveUndecided(ctx context.Context, seq uint64, forwardUnconfirmed bool) (keptCopyLeft, error) {
	if w.cfg.privacy.olderListenersMayRun() {
		return keptCopyStays, nil
	}
	return w.passOver(ctx, seq, forwardUnconfirmed)
}

func (w *keptRoleWalk) passOver(ctx context.Context, seq uint64, forwardUnconfirmed bool) (keptCopyLeft, error) {
	if w.cursor.at.PassedAt(seq) >= 0 {
		return keptCopyPassed, nil
	}
	if !w.mayPass(seq) {
		return keptCopyStays, nil
	}
	if err := w.cursor.write(ctx, w.cursor.passed(seq, forwardUnconfirmed)); err != nil {
		return keptCopyStopped, w.writeFailed(err)
	}
	return keptCopyPassed, nil
}

func (w *keptRoleWalk) mayPass(seq uint64) bool {
	at := w.cursor.at
	if at.PassedAt(seq) >= 0 || len(at.Passed) < roleKeepPassedMax {
		return true
	}
	w.cfg.logger.Warn("listener kept role drain stopped at a copy its holder cannot be given: the lane's list of passed copies is full",
		slog.String("role", w.lane.role),
		slog.String("session_id", w.holder),
		slog.Uint64("sequence", seq),
		slog.Int("passed", len(at.Passed)))
	return false
}

func (w *keptRoleWalk) end(ctx context.Context, stored bus.StoredMessage, judged keptCopyVerdict) (keptCopyLeft, error) {
	if judged.step == keptCopyEnd {
		report := func() {
			if judged.report != nil {
				judged.report()
			}
		}
		if err := w.cursor.end(ctx, stored.Sequence); err != nil {
			var unsettled *unsettledConfirm
			if errors.As(err, &unsettled) {
				unsettled.report = report
			}
			return keptCopyStopped, w.writeFailed(err)
		}
		w.result.ended++
		report()
		return keptCopyGone, nil
	}
	end := endKeptCopyWithDeadLetter
	if judged.step == keptCopyExpiryNotice {
		end = endKeptCopyWithExpiryNotice
	}
	ended, unconfirmed, err := end(ctx, w.cursor, stored, judged)
	if ended {
		w.result.ended++
	}
	if err != nil {
		w.result.unconfirmed = unconfirmed
		return keptCopyStopped, w.writeFailed(err)
	}
	return keptCopyGone, nil
}

func (w *keptRoleWalk) forward(ctx context.Context, stored bus.StoredMessage, judged keptCopyVerdict, claim keptCopyClaim) (keptCopyLeft, error) {
	cfg, role, holder, item := w.cfg, w.lane.role, w.holder, judged.item
	if err := w.cursor.write(ctx, w.cursor.claiming(stored.Sequence, "", bus.NoticeIdentity{})); err != nil {
		return keptCopyStopped, w.writeFailed(err)
	}
	subject := contracts.LegacyAgentSubject(holder)
	handed := roleForward{item: item, sessionID: holder, holderEpoch: w.holderEpoch}
	forward := handed.forwarded()
	keptAt := keptCopyStart(stored).UnixMilli()
	forward.KeptAt = &keptAt
	key := bus.MsgIDKey(item)
	cfg.attemptCache.Record(key, holder)
	msgID := handed.msgID(subject)
	keep := stored.Keep
	keep.Since = keptCopyStart(stored)
	keep.Receipt = keptCopyReceipt(role, msgID, stored, item)
	keep.OriginDropped = originDropReport(cfg, originCopyDrain, keep.Origin)
	ack, forwarded := cfg.forwardAndWait(ctx, subject, forward, msgID, roleForwardBound(), keep)
	duplicate := forwarded == nil && ack.Duplicate
	if duplicate {
		forwarded = forwardPastLateFrame(ctx, cfg, role, subject, keep, forward, msgID, ack.Sequence)
	}
	if forwarded != nil {
		cfg.attemptCache.Clear(key, holder)
	}
	switch known := duplicate || claim.forwardUnconfirmed(); {
	case errors.Is(forwarded, errLateFrameKeyConflict):
		return w.end(ctx, stored, keptKeyConflictVerdict(&cfg, role, stored, item, judged.at, claim.forwardUnconfirmed()))
	case copyTooLarge(forwarded):
		return w.end(ctx, stored, keptTooLargeVerdict(&cfg, role, stored, item, judged.at, known, slog.String("error", forwarded.Error())))
	case forwarded != nil:
		w.result.unconfirmed = known || mayHaveStored(forwarded)
		w.result.end = roleKeepDrainFailed
		return keptCopyStopped, w.cursor.release(ctx, stored.Sequence, known || forwardUnsettled(forwarded),
			fmt.Errorf("forward role %s's kept message %s to %s: %w", role, item.EventID, holder, forwarded))
	}
	landed, err := w.cursor.confirm(ctx, w.cursor.settled(stored.Sequence))
	report := func() {
		finishRoleForward(cfg, handed, forwarded,
			slog.String("role", role),
			slog.String("source_session", item.SourceSession),
			slog.String("dedupe_key", forward.DedupeKey),
			slog.Int64("kept_at", keptAt))
	}
	if !landed {
		reportWhenSettled(err, report)
		w.result.unconfirmed = true
		return keptCopyStopped, w.writeFailed(err)
	}
	w.result.forwarded++
	report()
	if err != nil {
		return keptCopyStopped, w.writeFailed(err)
	}
	return keptCopyGone, nil
}

func (w *keptRoleWalk) leaveClaimed(ctx context.Context, seq uint64, forwardUnconfirmed bool) (keptCopyLeft, error) {
	left, next := keptCopyStays, w.cursor.released(seq, forwardUnconfirmed)
	if !w.cfg.privacy.olderListenersMayRun() && w.mayPass(seq) {
		left, next = keptCopyPassed, w.cursor.passed(seq, forwardUnconfirmed)
	}
	err := w.cursor.write(ctx, next)
	if bus.RequestUnsent(err) {
		w.result.end = roleKeepDrainFailed
		return keptCopyStopped, &unsentCursorWrite{lane: w.cursor, cursor: next, err: err}
	}
	if err != nil {
		return keptCopyStopped, w.writeFailed(err)
	}
	return left, nil
}

func forwardPastLateFrame(ctx context.Context, cfg listenerDeliveryHandlerConfig, role, subject string, walked bus.Keep, forward contracts.Envelope, msgID string, seq uint64) error {
	for {
		frame, stored, err := readStoredFrame(ctx, cfg.client, cfg.takeoverFaults, subject, forward, seq)
		if err != nil {
			return err
		}
		withdrawn, err := lateFrameWithdrawn(ctx, cfg, frame, stored, role)
		if err != nil || !withdrawn {
			return err
		}
		frame.HolderEpoch, frame.IssuedAt = forward.HolderEpoch, cfg.now().UnixMilli()
		forward, msgID = frame, withdrawnForwardMsgID(msgID, seq)
		walked = keepPastWithdrawn(cfg, originCopyDrain, walked, stored)
		ack, err := cfg.forwardAndWait(ctx, subject, forward, msgID, roleForwardBound(), walked)
		if err != nil || !ack.Duplicate {
			return err
		}
		seq = ack.Sequence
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

func (c keptCopyClaim) ends() bool {
	return c.kind != keptCopyUnclaimed && c.kind != keptCopyForwardClaimed
}

func keptCopyClaimOf(cursor bus.KeptRoleCursor, seq uint64) keptCopyClaim {
	claimed, forwarded, deadLetter := cursor.Claiming == seq, cursor.ForwardUnconfirmed == seq, ""
	switch i := cursor.PassedAt(seq); {
	case i >= 0:
		forwarded, deadLetter = cursor.Passed[i].ForwardUnconfirmed, cursor.Passed[i].DeadLetter
	case claimed:
		deadLetter = cursor.DeadLetter
	}
	switch {
	case deadLetter == "" && (claimed || forwarded):
		return keptCopyClaim{kind: keptCopyForwardClaimed}
	case deadLetter == "":
		return keptCopyClaim{kind: keptCopyUnclaimed}
	}
	reason, unconfirmed := strings.CutSuffix(deadLetter, unconfirmedClaimSuffix)
	switch rolenotice.Reason(reason) {
	case rolenotice.DeliveryMode:
		return keptCopyClaim{kind: keptCopyModeClaimed, unconfirmed: unconfirmed}
	case rolenotice.Expired:
		return keptCopyClaim{kind: keptCopyExpiryClaimed, unconfirmed: unconfirmed}
	case rolenotice.KeyConflict:
		return keptCopyClaim{kind: keptCopyKeyConflictClaimed, unconfirmed: unconfirmed}
	case rolenotice.TooLarge:
		return keptCopyClaim{kind: keptCopyTooLargeClaimed, unconfirmed: unconfirmed}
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
	step      keptCopyStep
	item      contracts.Envelope
	at        time.Time
	report    func()
	publishes bool
	drop      rolenotice.Drop
}

func judgeKeptRoleCopy(cfg listenerDeliveryHandlerConfig, role, holder string, entry session.SessionEntry, stored bus.StoredMessage, claim keptCopyClaim, now func() time.Time, seen func(key bus.MsgKey, recipient string) bool) keptCopyVerdict {
	frame, err := roleframe.Read(stored.Data)
	if err != nil {
		return keptCopyVerdict{step: keptCopyEnd, report: func() {
			cfg.roleKeptUndecodable.Inc()
			cfg.logger.Error("listener kept role message cannot be decoded",
				slog.String("role", role),
				slog.Uint64("sequence", stored.Sequence),
				slog.String("error", err.Error()))
		}}
	}
	item := frame.Envelope()
	at := now()
	if isWithdrawnFrame(item.DedupeKey, stored.MsgID, role) {
		return keptCopyVerdict{step: keptCopyEnd, item: item, report: func() {
			cfg.logger.Info("listener kept role lane holds a withdrawn forward; nothing is forwarded for it",
				slog.String("role", role),
				slog.String("event_id", item.EventID),
				slog.String("source_session", item.SourceSession),
				slog.String("dedupe_key", item.DedupeKey),
				slog.Uint64("sequence", stored.Sequence))
		}}
	}
	if claim.kind == keptCopyKeyConflictClaimed {
		return keptKeyConflictVerdict(&cfg, role, stored, item, at, claim.forwardUnconfirmed())
	}
	if claim.kind == keptCopyTooLargeClaimed {
		return keptTooLargeVerdict(&cfg, role, stored, item, at, claim.forwardUnconfirmed())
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
			mode, err := payloadDeliveryMode(item.Payload)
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
		return keptCopyVerdict{step: keptCopyForward, item: item, at: at}
	case forwardModeUnadvertised, forwardModeUnreadable:
		report := keptRoleRefusalReport(cfg, role, holder, item, stored.MsgID, verdict, untold)
		judged := endDrop(report, rolenotice.Drop{Reason: rolenotice.DeliveryMode, Mode: verdict.mode, Unreadable: verdict.kind == forwardModeUnreadable})
		judged.publishes = true
		return judged
	default:
		report := keptRoleRefusalReport(cfg, role, holder, item, stored.MsgID, verdict, keptCopyUntold{})
		return keptCopyVerdict{step: keptCopyEnd, item: item, report: report}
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

func keptTooLargeVerdict(cfg *listenerDeliveryHandlerConfig, role string, stored bus.StoredMessage, item contracts.Envelope, at time.Time, forwarded bool, attrs ...slog.Attr) keptCopyVerdict {
	kind := bus.ClassifyKeptCopyFor(item, stored.Keep.For)
	untold := unaccountedKeptCopy(kind, forwarded)
	return keptCopyVerdict{
		step: keptDropStep(kind),
		item: item, at: at,
		drop: rolenotice.Drop{Reason: rolenotice.TooLarge, Forwarded: forwarded},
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
	if d.Forwarded {
		return string(d.Reason) + unconfirmedClaimSuffix
	}
	return string(d.Reason)
}

const receiptKeyPrefix = "envoy.receipt."
const deadLetterKeyPrefix = rolenotice.KeyPrefix

func keptRoleDeadLetter(role string, stored bus.StoredMessage, item contracts.Envelope, dropped time.Time, drop rolenotice.Drop) (contracts.Envelope, string) {
	reportTo, _ := daemonReports(item, stored.Keep)
	_, _, taken := markedKeptMsgID(stored.MsgID, role, keptFrameMark)
	_, _, again := markedKeptMsgID(stored.MsgID, role, keptAgainMark)
	drop.Former = taken || again
	drop.KeepFor = stored.Keep.For
	return rolenotice.ListenerDeadLetter(rolenotice.Notice{
		Role:      role,
		Copy:      item,
		Key:       keptCopyKey(item, stored.MsgID, role),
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
	return owedReceipt(role, msgID, keptCopyKey(item, stored.MsgID, role), item, stored.Keep)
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

func keptCopyKey(item contracts.Envelope, msgID, role string) string {
	return sendersKey(takenFrameOriginal(item, msgID, role).DedupeKey)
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

func endKeptCopyWithDeadLetter(ctx context.Context, lane *roleKeepLaneCursor, stored bus.StoredMessage, judged keptCopyVerdict) (ended, unconfirmed bool, err error) {
	cfg, role, item := lane.cfg, lane.role, judged.item
	letter, msgID := keptRoleDeadLetter(role, stored, item, judged.at, judged.drop)
	_, daemon := daemonReports(item, stored.Keep)
	var identity bus.NoticeIdentity
	if !daemon {
		if identity = lane.cursor.NoticeOf(stored.Sequence); identity.Nonce == "" {
			identity = newNoticeIdentity()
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
		if err := lane.end(ctx, stored.Sequence); err != nil {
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
			return false, false, fmt.Errorf("%s: %w", what, err)
		}
		publish = func(ctx context.Context) error { return path.publish(ctx, cfg, letter, msgID) }
	}
	return endKeptCopyWithPublish(ctx, lane, stored, keptCopyPublish{
		judged:   judged,
		claim:    claimReason(judged.drop),
		identity: identity,
		publish:  publish,
		what:     what,
		report:   report,
	})
}

type keptCopyPublish struct {
	judged   keptCopyVerdict
	claim    string
	identity bus.NoticeIdentity
	publish  func(ctx context.Context) error
	what     string
	report   keptCopyEndReport
}

func endKeptCopyWithPublish(ctx context.Context, lane *roleKeepLaneCursor, stored bus.StoredMessage, end keptCopyPublish) (ended, unconfirmed bool, err error) {
	began := keptCopyClaimOf(lane.cursor, stored.Sequence).ends()
	if err := lane.write(ctx, lane.claiming(stored.Sequence, end.claim, end.identity)); err != nil {
		return false, false, err
	}
	published := end.publish(ctx)
	if published != nil && !forwardRefused(published) {
		failure := fmt.Errorf("%s: %w", end.what, published)
		if !bus.RequestUnsent(published) || began {
			return false, false, failure
		}
		return false, false, lane.release(ctx, stored.Sequence, end.judged.drop.Forwarded, failure)
	}
	landed, err := lane.confirm(ctx, lane.settled(stored.Sequence))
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
		Attempt:            bus.KeptCopyAttempt(stored.MsgID, item.DedupeKey, role),
		DedupeKey:          item.DedupeKey,
		Sequence:           stored.Sequence,
		KeptAt:             keptCopyStart(stored).UnixMilli(),
		DroppedAt:          dropped.UnixMilli(),
		ForwardUnconfirmed: forwardUnconfirmed,
	}
	if stored.Keep.Key != "" {
		notice.DedupeKey = stored.Keep.Key
	}
	if stored.Keep.For > 0 {
		notice.KeepFor = stored.Keep.For.String()
	}
	return notice
}

func endKeptCopyWithExpiryNotice(ctx context.Context, lane *roleKeepLaneCursor, stored bus.StoredMessage, judged keptCopyVerdict) (ended, unconfirmed bool, err error) {
	cfg, role := lane.cfg, lane.role
	notice := keptCopyExpiry(role, stored, judged.item, judged.at, judged.drop.Forwarded)
	return endKeptCopyWithPublish(ctx, lane, stored, keptCopyPublish{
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

func keptRoleRefusalReport(cfg listenerDeliveryHandlerConfig, role, holder string, item contracts.Envelope, msgID string, verdict forwardVerdict, untold keptCopyUntold) func() {
	reported := takenFrameOriginal(item, msgID, role)
	attrs := []slog.Attr{slog.String("role", role), slog.String("source_session", item.SourceSession)}
	outcome := refusedRoleForwardOutcome(verdict, reported, holder, keptRoleRefusalLines,
		untold.level(slog.LevelWarn), append(attrs, untold.attrs()...)...)
	return func() {
		applyDeliveryOutcome(cfg, reported, outcome)
		untold.count(cfg)
	}
}
