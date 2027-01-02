package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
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
	"github.com/sjawhar/envoy/internal/dedupe"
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

func classifyStoredKeptCopy(item contracts.Envelope, stored bus.StoredMessage) bus.KeptCopyKind {
	if bus.IsHistoricalKeptReplacement(stored) {
		return bus.KeptCopyUnanswered
	}
	return bus.ClassifyKeptCopyFor(item, stored.Keep.For)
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

const roleKeepDrainMax = 20

const roleKeepScanMax = 200

const roleKeepStaleAfter = time.Hour

const (
	keptByListener        = "listener"
	keptByDispatchOutbox  = "dispatch_outbox"
	keptByDispatchKeepFor = "dispatch_keep_for"
)

const unconfirmedClaimSuffix = "_unconfirmed"

const keptOrdinaryMsgPrefix = "envoy.kept-ordinary."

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
	roleDeliveryHold  roleKeepReason = "controller_delivery_deferred"
)

const roleKeepFailedLine = "listener kept role message publish failed"

type roleKeepLaneCursor struct {
	cfg      listenerDeliveryHandlerConfig
	role     string
	holder   string
	subject  string
	seq      uint64
	cursor   bus.KeptRoleCursor
	within   uint64
	ended    []uint64
	open     []keptOpenClaim
	settling uint64
	mayDefer bool
	shared   bool
}

type keptOpenClaim struct {
	sequence   uint64
	deadLetter string
	notice     bus.NoticeIdentity
}

func (c keptOpenClaim) forwarded() bool {
	return c.deadLetter == "" || strings.HasSuffix(c.deadLetter, unconfirmedClaimSuffix)
}

func openClaimOn(cursor bus.KeptRoleCursor, seq uint64) (claim keptOpenClaim, open bool) {
	switch {
	case seq == 0:
		return keptOpenClaim{}, false
	case cursor.Claiming == seq:
		return keptOpenClaim{sequence: seq, deadLetter: cursor.DeadLetter, notice: cursor.Notice}, true
	case cursor.ForwardUnconfirmed == seq:
		return keptOpenClaim{sequence: seq}, true
	}
	at := slices.IndexFunc(cursor.Gaps, func(gap bus.KeptGap) bool { return gap.Unconfirmed == seq })
	if at < 0 {
		return keptOpenClaim{}, false
	}
	return keptOpenClaim{sequence: seq, deadLetter: cursor.Gaps[at].DeadLetter, notice: cursor.Gaps[at].Notice}, true
}

func openClaims(cursor bus.KeptRoleCursor) (open []keptOpenClaim) {
	for _, seq := range []uint64{cursor.Claiming, cursor.ForwardUnconfirmed} {
		if claim, claimed := openClaimOn(cursor, seq); claimed {
			open = append(open, claim)
		}
	}
	return open
}

func (c *roleKeepLaneCursor) openGaps() []bus.KeptGap {
	return slices.DeleteFunc(slices.Clone(c.cursor.Gaps), func(gap bus.KeptGap) bool { return !gap.Deferred && slices.Contains(c.ended, gap.Through) })
}

func (c *roleKeepLaneCursor) unreadGaps() int {
	return len(slices.DeleteFunc(c.openGaps(), func(gap bus.KeptGap) bool { return gap.Deferred }))
}

func (c *roleKeepLaneCursor) deferred(seq uint64) (bus.KeptGap, bool) {
	at := slices.IndexFunc(c.cursor.Gaps, func(gap bus.KeptGap) bool { return gap.Deferred && gap.Through == seq })
	if at < 0 {
		return bus.KeptGap{}, false
	}
	return c.cursor.Gaps[at], true
}

func (c *roleKeepLaneCursor) record(at bus.KeptRoleCursor) bus.KeptRoleCursor {
	position := at.Kept
	if c.within != 0 {
		at.Kept = c.cursor.Kept
	}
	var gaps []bus.KeptGap
	for _, gap := range c.openGaps() {
		switch {
		case gap.Deferred && (gap.Through == c.settling || slices.ContainsFunc(at.Gaps, func(next bus.KeptGap) bool { return next.Deferred && next.Through == gap.Through })):
			continue
		case !gap.Deferred && gap.Through == c.within:
			gap.From = position + 1
			if gap.Unconfirmed <= position {
				gap.Unconfirmed, gap.DeadLetter, gap.Notice = 0, "", bus.NoticeIdentity{}
			}
		}
		if gap.From <= gap.Through {
			gaps = append(gaps, gap)
		}
	}
	for _, gap := range at.Gaps {
		next := len(gaps)
		if later := slices.IndexFunc(gaps, func(open bus.KeptGap) bool { return open.Through > gap.Through }); gap.Deferred && later >= 0 {
			next = later
		}
		gaps = slices.Insert(gaps, next, gap)
	}
	at.Gaps = gaps
	open := c.open
	if at.ForwardUnconfirmed != 0 {
		open = append([]keptOpenClaim{{sequence: at.ForwardUnconfirmed}}, open...)
		at.ForwardUnconfirmed = 0
	}
	for _, claim := range open {
		gap := slices.IndexFunc(at.Gaps, func(gap bus.KeptGap) bool { return gap.Cursor == 0 && !gap.Deferred && gap.Holds(claim.sequence) })
		switch {
		case gap >= 0:
			at.Gaps[gap].Unconfirmed, at.Gaps[gap].DeadLetter, at.Gaps[gap].Notice = claim.sequence, claim.deadLetter, claim.notice
		case claim.sequence > at.Kept && claim.sequence != at.Claiming && at.ForwardUnconfirmed == 0 && claim.forwarded():
			at.ForwardUnconfirmed = claim.sequence
		}
	}
	return at
}

func (c *roleKeepLaneCursor) stands(at bus.KeptRoleCursor) func(stored bus.KeptRoleCursor) bool {
	kept := c.record(at).Kept
	return func(stored bus.KeptRoleCursor) bool {
		return stored.Kept >= kept && stored.Standing(at.Kept) == bus.KeptDone
	}
}

func (c *roleKeepLaneCursor) leaveEndedGaps(ctx context.Context) error {
	if len(c.openGaps()) == len(c.cursor.Gaps) {
		return nil
	}
	return c.write(ctx, bus.KeptRoleCursor{Kept: c.cursor.Kept})
}

func (c *roleKeepLaneCursor) resolve(ctx context.Context, unknown bus.KeptGap, gaps []bus.KeptGap) error {
	former := c.cursor.Gaps
	c.cursor.Gaps = nil
	for _, gap := range former {
		if gap == unknown {
			c.cursor.Gaps = append(c.cursor.Gaps, gaps...)
			continue
		}
		c.cursor.Gaps = append(c.cursor.Gaps, gap)
	}
	err := c.write(ctx, bus.KeptRoleCursor{Kept: c.cursor.Kept})
	if err != nil {
		c.cursor.Gaps = former
	}
	return err
}

type keptGapNote struct {
	role, subject, endID string
	after                uint64
	searched             bus.KeptSearch
	report               func()
}

func (c *roleKeepLaneCursor) note(ctx context.Context, cursor bus.KeptRoleCursor, report func()) error {
	note := &keptGapNote{role: c.role, subject: c.subject, endID: id.New(), after: max(c.seq, cursor.Kept), report: report}
	cursor.EndID = note.endID
	err := c.write(ctx, cursor)
	switch {
	case err == nil:
		report()
	case !errors.Is(err, bus.ErrCursorMoved) && !errors.Is(err, bus.ErrUnreadableSubject) && !bus.RequestUnsent(err):
		c.cfg.roleKeepDrains.notes.Store(c.subject, note)
	}
	return err
}

func (n *keptGapNote) landed(ctx context.Context, client *bus.Client) (bool, error) {
	stored, err := client.ReadKeptRoleCursorAt(ctx, n.role, n.subject)
	first := stored.Cursor
	if err == nil && first.EndID != n.endID && stored.Sequence > n.after {
		var next bus.StoredMessage
		next, n.searched, err = client.NextKeptMessageWithin(bus.WithStoredReadOwner(ctx, bus.KeptRoleReadOwner, n.role), n.subject, n.after, n.searched, math.MaxUint64, keptSearchMessages)
		if err == nil {
			first = bus.KeptRoleCursor{}
			err = json.Unmarshal(next.Data, &first)
		}
	}
	return err == nil && first.EndID == n.endID, err
}

func (g *roleKeepGuards) settleNote(ctx context.Context, cfg listenerDeliveryHandlerConfig, lane keptLane) {
	held, unsettled := g.notes.Load(lane.cursorSubject())
	if !unsettled {
		return
	}
	note := held.(*keptGapNote)
	landed, err := note.landed(ctx, cfg.client)
	if err != nil {
		return
	}
	g.notes.Delete(lane.cursorSubject())
	if landed {
		note.report()
	}
}

func (c *roleKeepLaneCursor) write(ctx context.Context, cursor bus.KeptRoleCursor) error {
	return c.writeWithPermit(ctx, cursor, false)
}

func (c *roleKeepLaneCursor) writeWithPermit(ctx context.Context, cursor bus.KeptRoleCursor, guarded bool) error {
	cursor = c.record(cursor)
	body, err := json.Marshal(cursor)
	if err != nil {
		return fmt.Errorf("encode role %s's kept-lane cursor at %d: %w", c.role, cursor.Kept, err)
	}
	var next uint64
	if guarded {
		ack, writeErr := c.cfg.client.StoreAutomaticDelivery(ctx, c.holder, nats.Msg{
			Subject: c.subject,
			Data:    body,
			Header:  nats.Header{nats.ExpectedLastSubjSeqHdr: {strconv.FormatUint(c.seq, 10)}},
		})
		next, err = ack.Sequence, writeErr
	} else {
		next, err = c.cfg.client.PublishCursorAt(ctx, c.subject, body, c.seq)
	}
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
	c.seq, c.cursor = next, cursor
	return nil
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
	record, stands := c.record(cursor), c.stands(cursor)
	stored, readErr := c.cfg.client.ReadKeptRoleCursorAt(ctx, c.role, c.subject)
	switch {
	case lostConnection(readErr) != nil:
		return false, &unsettledConfirm{role: c.role, holder: c.holder, subject: c.subject, kept: cursor.Kept, stands: stands, err: err, readErr: readErr}
	case readErr != nil || !stands(stored.Cursor):
		return false, err
	case stored.Cursor.Kept == record.Kept && stored.Cursor.Claiming == 0 && slices.Equal(stored.Cursor.Gaps, record.Gaps):
		c.seq, c.cursor = stored.Sequence, stored.Cursor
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
	stands                func(stored bus.KeptRoleCursor) bool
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
	return err == nil && e.stands(stored.Cursor), err
}

func settleConfirm(ctx context.Context, cfg listenerDeliveryHandlerConfig, err error) {
	var unsettled *unsettledConfirm
	if !errors.As(err, &unsettled) {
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
		if unsettled.report != nil {
			unsettled.report()
		}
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

func (c *roleKeepLaneCursor) end(ctx context.Context, kept uint64) error {
	return c.endWithPermit(ctx, kept, false)
}

func (c *roleKeepLaneCursor) endWithPermit(ctx context.Context, sequence uint64, guarded bool) error {
	cursor := bus.KeptRoleCursor{Kept: sequence}
	if _, deferred := c.deferred(sequence); deferred {
		cursor.Kept, c.settling = c.cursor.Kept, sequence
		defer func() { c.settling = 0 }()
	}
	return c.writeEnd(ctx, cursor, sequence, guarded)
}

func (c *roleKeepLaneCursor) complete(ctx context.Context, sequence uint64) (bool, error) {
	if len(c.cursor.Deferred()) != 0 {
		err := c.end(ctx, sequence)
		return err == nil, err
	}
	return c.confirm(ctx, bus.KeptRoleCursor{Kept: sequence})
}

func (c *roleKeepLaneCursor) deferCopy(ctx context.Context, gap bus.KeptGap, cause error) error {
	gap.From, gap.Deferred = gap.Through, true
	kept := max(c.cursor.Kept, gap.Through)
	if c.within != 0 {
		kept = gap.Through
	}
	if err := c.writeEnd(ctx, bus.KeptRoleCursor{Kept: kept, Gaps: []bus.KeptGap{gap}}, gap.Through, false); err != nil {
		return errors.Join(cause, err)
	}
	c.cfg.logger.Warn("listener kept role copy remains owed after a failed write",
		slog.String("role", c.role), slog.Uint64("sequence", gap.Through), slog.String("error", cause.Error()))
	return nil
}

func (c *roleKeepLaneCursor) writeEnd(ctx context.Context, cursor bus.KeptRoleCursor, kept uint64, guarded bool) error {
	cursor.EndID = id.New()
	after := max(c.seq, kept)
	err := c.writeWithPermit(ctx, cursor, guarded)
	if err == nil {
		return nil
	}
	if errors.Is(err, bus.ErrCursorMoved) || errors.Is(err, bus.ErrUnreadableSubject) || guarded && keptPermitRefused(err) {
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
		c.seq, c.cursor = stored.Sequence, landed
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
		if failure == nil {
			return err
		}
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

func keptPermitRefused(err error) bool {
	return !errors.Is(err, bus.ErrUnacknowledged) &&
		(errors.Is(err, bus.ErrAutomaticDeliveryIneligible) || errors.Is(err, bus.ErrDeliveryPermitLost))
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
	unread    sync.Map
	woken     sync.Map
	searched  sync.Map
	notes     sync.Map
	handovers context.Context
	cancel    context.CancelFunc
	running   inflight
	awaiting  func()
	walks     keptWalks
	refused   sync.Map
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

// keptNoticeRefusedPause is how long a lane leaves a copy after the stream refused the copy's
// expiry notice for want of room before a walk tries the notice again. Each further refusal of the
// same copy doubles the pause, to at most keptNoticeRefusedCap.
const keptNoticeRefusedPause = time.Minute

const keptNoticeRefusedCap = 30 * time.Minute

const keptNoticeRefusedLine = "listener kept role drain left a copy on its lane: the stream refused the copy's expiry notice for want of room"

type keptNoticeRefusal struct {
	sequence uint64
	retryAt  time.Time
	pause    time.Duration
}

func (g *roleKeepGuards) noticeRefusal(lane keptLane) (keptNoticeRefusal, bool) {
	if g == nil {
		return keptNoticeRefusal{}, false
	}
	refusal, found := g.refused.Load(lane)
	if !found {
		return keptNoticeRefusal{}, false
	}
	return refusal.(keptNoticeRefusal), true
}

func (g *roleKeepGuards) forgetNoticeRefusal(lane keptLane) {
	if g != nil {
		g.refused.Delete(lane)
	}
}

// refuseNotice holds the lane's copy back until its pause ends, after the stream refused the
// copy's expiry notice. It logs the refusal once for each copy: at warning level the copy's first
// refusal, at debug level each later one.
func (g *roleKeepGuards) refuseNotice(cfg listenerDeliveryHandlerConfig, lane keptLane, refused *refusedExpiryNotice, now time.Time) {
	last, found := g.noticeRefusal(lane)
	again := found && last.sequence == refused.sequence
	pause, level := keptNoticeRefusedPause, slog.LevelWarn
	if again {
		pause, level = min(2*last.pause, keptNoticeRefusedCap), slog.LevelDebug
	}
	if g != nil {
		g.refused.Store(lane, keptNoticeRefusal{sequence: refused.sequence, retryAt: now.Add(pause), pause: pause})
	}
	cfg.logger.LogEvent(level, keptNoticeRefusedLine,
		slog.String("role", lane.role),
		slog.Uint64("sequence", refused.sequence),
		slog.Duration("retry_in", pause),
		slog.String("error", refused.err.Error()))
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
	kept, err := cfg.client.KeptCopyAt(ctx, role, seq)
	if err := errors.Join(err, kept.Refused); err != nil {
		cfg.logger.LogEvent(slog.LevelDebug, "listener kept role message's store time could not be read back, so its keep window counts from before its publish",
			slog.String("role", role),
			slog.String("event_id", item.EventID),
			slog.Uint64("sequence", seq),
			slog.String("error", err.Error()))
		kept.Stored = bus.StoredMessage{Time: published, Keep: keep}
	}
	return bus.KeptCopyDeadline(kept.Stored, listenerRoleKeepWindow).UnixMilli()
}

func heldKeptRoleCopy(ctx context.Context, cfg listenerDeliveryHandlerConfig, role string, seq uint64) (keptRoleCopy, bool, error) {
	kept, err := cfg.client.KeptCopyAt(ctx, role, seq)
	if errors.Is(err, nats.ErrMsgNotFound) {
		return keptRoleCopy{}, false, nil
	}
	if err != nil {
		return keptRoleCopy{}, false, err
	}
	if bus.KeptCopyExpired(cfg.now(), kept.Stored, listenerRoleKeepWindow) || !keptCopyReaches(cfg, kept) {
		return keptRoleCopy{}, false, nil
	}
	lane, _ := keptLaneOf(kept.Stored.Subject)
	cursor, err := cfg.client.ReadKeptRoleCursorAt(ctx, role, lane.cursorSubject())
	if err != nil {
		return keptRoleCopy{}, false, err
	}
	switch cursor.Cursor.Standing(seq) {
	case bus.KeptDone:
		return keptRoleCopy{}, false, nil
	case bus.KeptUnknown:
		return keptRoleCopy{}, false, fmt.Errorf("role %s's kept copy at %d can have been handed over: %w", role, seq, lane.unreadCursor())
	}
	return keptRoleCopy{item: kept.Item, until: bus.KeptCopyDeadline(kept.Stored, listenerRoleKeepWindow).UnixMilli(), sequence: seq}, true, nil
}

func readKeptCopy(cfg listenerDeliveryHandlerConfig, stored bus.StoredMessage, role string) (contracts.Envelope, bool) {
	item, refused := bus.ReadKeptCopy(stored, role)
	return item, keptCopyReaches(cfg, bus.KeptCopy{Stored: stored, Item: item, Refused: refused})
}

func keptCopyReaches(cfg listenerDeliveryHandlerConfig, kept bus.KeptCopy) bool {
	if refused, ok := errors.AsType[bus.KeptFrameRefused](kept.Refused); ok {
		refuseStoredFrame(cfg, kept.Stored.Subject, kept.Stored.Data, string(refused))
	}
	return kept.Refused == nil && judgeSource(cfg, kept.Stored.Subject, kept.Stored.Keep.Origin, kept.Stored.Data).reason == ""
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

// keepsWhereServed asks before each try of a keep whether this listener serves role. It is for a send alone: a
// message that a program wrote straight into the stream is kept on every side, or it would be lost.
func (cfg listenerDeliveryHandlerConfig) keepsWhereServed(role string) listenerDeliveryHandlerConfig {
	publish := cfg.keepPublish
	cfg.keepPublish = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, keep bus.Keep) (bus.StoredAck, error) {
		if err := cfg.sides.serves(role); err != nil {
			return bus.StoredAck{}, err
		}
		return publish(ctx, subject, item, msgID, keep)
	}
	return cfg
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

func (cfg listenerDeliveryHandlerConfig) noteLaneMessageElsewhere(role string, item contracts.Envelope) {
	side := cfg.sides.of(role)
	if side.listener() {
		return
	}
	cfg.roleLaneElsewhere.Inc([2]string{"side", string(side.side)})
	if side.service() {
		cfg.logger.Error("listener role lane holds a message that a program wrote straight into the stream for a role that the role service serves: it is kept for its hour, and nobody is handed it",
			slog.String("role", role), slog.String("event_id", item.EventID),
			slog.String("source", item.Source), slog.String("source_session", item.SourceSession))
	}
}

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

func wakeKeptRoleDrain(cfg listenerDeliveryHandlerConfig, role string) {
	if cfg.roleKeepDrains == nil {
		return
	}
	if _, pending := cfg.roleKeepDrains.woken.LoadOrStore(role, true); pending {
		return
	}
	started := startHandover(cfg, role, func(ctx context.Context, cfg listenerDeliveryHandlerConfig, role string) {
		ctx, cancel := clock.WithShownTimeout(cfg.clk(), ctx, roleKeepHandoverWindow)
		defer cancel()
		release, held := cfg.roleKeepDrains.hold(ctx, role)
		cfg.roleKeepDrains.woken.Delete(role)
		if !held {
			return
		}
		_, err := drainKeptLanes(ctx, cfg, role, cfg.now, release)
		endKeptRoleDrain(cfg, role, err)
	})
	if !started {
		cfg.roleKeepDrains.woken.Delete(role)
	}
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
	roleKeepAwaitsWalk
)

type roleKeepDrainResult struct {
	end            roleKeepDrainEnd
	forwarded      int
	ended          int
	waiting        uint64
	cursor         bus.KeptRoleCursor
	unconfirmed    bool
	unconfirmedGap bool
	deferredFor    time.Duration
	searched       bus.KeptSearch
	awaited        *keptWalkAwaited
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
	last            uint64
	cursorSeq       uint64
	cursor          bus.KeptRoleCursor
	written         time.Time
	left            bool
	newestUnread    bool
	cursorUnread    bool
	searched        bus.KeptSearch
	ordinaryPending bool
}

func readKeptLaneHead(ctx context.Context, client *bus.Client, lane keptLane) (keptLaneHead, error) {
	last, err := client.LastStoredMessage(ctx, lane.subject())
	if errors.Is(err, nats.ErrMsgNotFound) {
		return keptLaneHead{}, nil
	}
	newestUnread := errors.Is(err, bus.ErrUnreadableSubject)
	if err != nil {
		err = fmt.Errorf("read role %s's kept lane: %w", lane.role, err)
	}
	if err != nil && !newestUnread {
		return keptLaneHead{}, err
	}
	stored, cursorErr := client.ReadKeptRoleCursorAt(ctx, lane.role, lane.cursorSubject())
	if cursorErr != nil {
		return keptLaneHead{last: last.Sequence, cursorUnread: errors.Is(cursorErr, bus.ErrUnreadableSubject)}, cursorErr
	}
	return keptLaneHead{
		last:         last.Sequence,
		cursorSeq:    stored.Sequence,
		cursor:       stored.Cursor,
		written:      stored.Written,
		left:         stored.Cursor.Kept < last.Sequence,
		newestUnread: newestUnread,
	}, err
}

func walkKeptRole(ctx context.Context, cfg listenerDeliveryHandlerConfig, keptLane keptLane, holder string, entry session.SessionEntry, head keptLaneHead, now func() time.Time, owe func(report func())) (roleKeepDrainResult, error) {
	role := keptLane.role
	ctx, cancel := context.WithTimeout(ctx, roleKeepDrainWindow)
	defer cancel()

	kept := head.cursor.Kept
	result := roleKeepDrainResult{searched: head.searched}
	if head.cursor.ClaimOutstanding(head.written, now) {
		cfg.logger.LogEvent(slog.LevelDebug, "listener kept role drain left the lane to the drain holding a claim",
			slog.String("role", role),
			slog.String("session_id", holder),
			slog.Uint64("claiming", head.cursor.Claiming))
		result.end = roleKeepLaneBusy
		return result, nil
	}

	lane := &roleKeepLaneCursor{
		cfg: cfg, role: role, holder: holder, subject: keptLane.cursorSubject(),
		seq: head.cursorSeq, cursor: head.cursor, open: openClaims(head.cursor), shared: !keptLane.ordinaryOnly,
	}
	reader := newKeptLaneReader(cfg, keptLane, head, lane)
	var firstOwed uint64
	if deferred := head.cursor.Deferred(); len(deferred) != 0 {
		firstOwed = deferred[0].Through
	}
	subject := contracts.LegacyAgentSubject(holder)
	endCopy := func(stored bus.StoredMessage, judged keptCopyVerdict, guarded bool) error {
		if judged.step == keptCopyEnd {
			if err := lane.endWithPermit(ctx, stored.Sequence, guarded); err != nil {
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
			kept = max(kept, stored.Sequence)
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
		ended, unconfirmed, err := end(ctx, lane, kept, stored, judged)
		_, deferred := lane.deferred(stored.Sequence)
		if ended || deferred && err == nil {
			kept = max(kept, stored.Sequence)
		}
		if ended {
			result.ended++
		}
		if err != nil {
			result.unconfirmed = unconfirmed
		}
		return err
	}
	deferRoutine := func(stored bus.StoredMessage, item contracts.Envelope, unconfirmed bool, failure error) error {
		if !keptLane.ordinaryOnly {
			stored.Keep.ForwardUnconfirmed = unconfirmed
			parkErr := keepForOrdinaryHolder(ctx, cfg, role, holder, stored, item)
			if parkErr == nil {
				return endCopy(stored, keptCopyVerdict{step: keptCopyEnd}, false)
			}
			failure = errors.Join(failure, parkErr)
			if lane.mayDefer && ctx.Err() == nil && lostConnection(parkErr) == nil {
				gap := bus.KeptGap{Through: stored.Sequence}
				if unconfirmed {
					gap.Unconfirmed = stored.Sequence
				}
				if err := lane.deferCopy(ctx, gap, failure); err != nil {
					return err
				}
				kept = max(kept, stored.Sequence)
				return nil
			}
		}
		var uncertain uint64
		result.unconfirmed = unconfirmed
		if unconfirmed {
			uncertain = stored.Sequence
		}
		if err := lane.release(ctx, kept, uncertain, failure); err != nil {
			return err
		}
		result.end, result.waiting, result.cursor = roleKeepCopyWaits, stored.Sequence, lane.cursor
		return nil
	}
	var holderEpoch uint64
	for scanned := 0; ; {
		if scanned != 0 {
			cfg.roleKeepDrains.walks.handed(keptLane, kept)
		}
		if scanned >= cfg.keptScanBound() || result.forwarded >= cfg.keptDrainBound() {
			result.end = roleKeepWorkLeft
			return result, nil
		}
		if holder != "" {
			held, epoch, err := roleKeepDrainHolds(ctx, cfg, role, holder)
			if err != nil {
				result.end = roleKeepDrainFailed
				return result, fmt.Errorf("read role %s's claim before its kept lane after %d: %w", role, kept, err)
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
		var stored bus.StoredMessage
		var err error
		var retry bus.KeptGap
		stored, kept, err = reader.next(ctx, kept)
		result.searched = reader.searched
		if deferred, owes := errors.AsType[*keptCopyDeferred](err); !owes {
			scanned++
		} else if retry, owes = lane.deferred(deferred.gap.Through); !owes {
			continue
		} else {
			stored, err = cfg.client.StoredMessageAt(bus.WithStoredReadOwner(ctx, bus.KeptRoleReadOwner, role), keptLane.subject(), retry.Through)
			if errors.Is(err, nats.ErrMsgNotFound) || errors.Is(err, bus.ErrUnreadableSubject) {
				absent, proofErr := keptOwedCopyAbsent(ctx, cfg.client, retry.Through, lane.seq)
				if lostConnection(proofErr) != nil || ctx.Err() != nil {
					result.end = roleKeepDrainFailed
					return result, fmt.Errorf("prove absence of role %s's owed copy %d: %w", role, retry.Through, errors.Join(proofErr, ctx.Err()))
				}
				if !absent {
					cfg.logger.Error("listener kept role lane could not prove its owed copy absent",
						slog.String("role", role), slog.Uint64("sequence", retry.Through), slog.Any("error", proofErr))
					continue
				}
				if retry.Expiry == (bus.KeptCopyExpiry{}) {
					if retry.DeadLetter != "" {
						cfg.logger.Error("listener kept an owed notice whose source is absent and whose cursor has no notice payload",
							slog.String("role", role), slog.Uint64("sequence", retry.Through))
						continue
					}
					if err := lane.end(ctx, retry.Through); err != nil {
						result.end, err = roleKeepWriteFailed(err)
						return result, err
					}
					result.ended++
					scanned++
					cfg.logger.Error("listener retired an owed role copy the stream no longer holds",
						slog.String("role", role), slog.Uint64("sequence", retry.Through))
					continue
				}
				err = nil
			} else if err == nil && stored.Subject != keptLane.subject() {
				cfg.logger.Error("listener owed sequence now names another subject",
					slog.String("role", role), slog.Uint64("sequence", retry.Through), slog.String("subject", stored.Subject))
				continue
			}
		}
		result.unconfirmedGap = slices.ContainsFunc(lane.cursor.Gaps, func(gap bus.KeptGap) bool { return gap.Unconfirmed != 0 })
		if errors.Is(err, nats.ErrMsgNotFound) {
			if deferred := lane.cursor.Deferred(); len(deferred) != 0 {
				if _, still := lane.deferred(firstOwed); firstOwed != 0 && !still {
					result.end = roleKeepWorkLeft
					return result, nil
				}
				result.end, result.waiting, result.cursor = roleKeepCopyWaits, deferred[0].Through, lane.cursor
				return result, nil
			}
			result.end = roleKeepLaneDrained
			return result, nil
		}
		if errors.As(err, &result.awaited) {
			result.end, result.waiting, result.cursor = roleKeepAwaitsWalk, kept+1, lane.cursor
			return result, nil
		}
		if errors.Is(err, bus.ErrCursorMoved) {
			result.end = roleKeepLaneBusy
			return result, nil
		}
		if err != nil {
			result.end = roleKeepDrainFailed
			return result, fmt.Errorf("read role %s's kept lane after %d: %w", role, kept, err)
		}
		if _, controller := bus.ControllerNoticeLane(role); controller && stored.Sequence != 0 {
			_, historical, err := bus.ReadHistoricalKeptDispatchMail(stored.Subject, stored.Data)
			if err != nil {
				result.end = roleKeepDrainFailed
				return result, fmt.Errorf("read historical mail on role %s's kept lane at %d: %w", role, stored.Sequence, err)
			}
			if historical && judgeSource(cfg, stored.Subject, stored.Keep.Origin, stored.Data).reason == "" {
				request := bus.ControllerHistoricalMailRequest{Role: role, Sequence: stored.Sequence}
				answer, err := recordHistoricalStoredMail(ctx, cfg.client, request)
				if err != nil {
					result.end = roleKeepDrainFailed
					return result, fmt.Errorf("record role %s's kept mail at %d: %w", role, stored.Sequence, err)
				}
				if !historicalCustodySettlesOriginal(answer) {
					if retry.Unconfirmed == 0 {
						gap := retry
						gap.Through, gap.Unconfirmed = stored.Sequence, stored.Sequence
						err := lane.deferCopy(ctx, gap, errors.New("the original's delivery position could not be confirmed"))
						if err != nil {
							result.end, err = roleKeepWriteFailed(err)
							return result, err
						}
					}
					kept = max(kept, stored.Sequence)
					continue
				}
				if err := endCopy(stored, keptCopyVerdict{step: keptCopyEnd}, false); err != nil {
					result.end, err = roleKeepWriteFailed(err)
					return result, err
				}
				continue
			}
		}
		if retry.Expiry != (bus.KeptCopyExpiry{}) {
			lane.mayDefer = lane.shared
			ended, unconfirmed, err := retryKeptExpiry(ctx, lane, retry, now)
			if err != nil {
				result.unconfirmed = unconfirmed
				result.end, err = roleKeepWriteFailed(err)
				return result, err
			}
			if ended {
				result.ended++
			}
			continue
		}
		lane.mayDefer = lane.shared && (len(lane.cursor.Deferred()) != 0 || stored.Sequence < head.last)
		claim := keptCopyClaimOf(reader.claimed, stored.Sequence)
		if retry.DeadLetter != "" {
			claim = keptCopyClaimOf(bus.KeptRoleCursor{Claiming: retry.Through, DeadLetter: retry.DeadLetter}, stored.Sequence)
		}
		claim.unconfirmed = claim.unconfirmed || stored.Keep.ForwardUnconfirmed
		var unread, ledgerErr error
		var ledgered dedupe.Attempt
		judged := judgeKeptRoleCopy(cfg, role, holder, entry, stored, claim, now, func(key bus.MsgKey, recipient string) bool {
			ledgered, ledgerErr = cfg.ledger.Attempt(key.String(), recipient, keptIntent(stored, role, recipient)...)
			if ledgerErr != nil || ledgered.Verdict != dedupe.Delivered {
				return false
			}
			var took bool
			took, unread = holderTook(ctx, cfg, role, recipient, stored, ledgered.Forwards)
			return took
		})
		if unread != nil {
			result.end = roleKeepDrainFailed
			return result, fmt.Errorf("read whether %s took role %s's kept message at %d: %w", holder, role, stored.Sequence, unread)
		}
		judged.notice = retry.Notice
		if retry.DroppedAt != 0 {
			judged.at = time.UnixMilli(retry.DroppedAt)
			judged.drop.Holder = retry.DroppedWithHolder
		} else if head.cursor.Claiming == stored.Sequence && head.cursor.ClaimedAt != 0 {
			judged.at = time.UnixMilli(head.cursor.ClaimedAt)
			judged.drop.Holder = head.cursor.ClaimedWithHolder
		}
		judged.item = classifyLegacyRoleCopy(judged.item, role)
		if retry.Through != 0 && retry.DeadLetter == "" {
			clearLedgerAttempt(cfg, judged.item, ledgered)
			if !ordinaryRoleDelivery(judged.item) {
				result.end = roleKeepDrainFailed
				return result, bus.ControllerDeliveryClassError(subject, judged.item)
			}
			err := lane.write(ctx, bus.KeptRoleCursor{Kept: kept, Claiming: stored.Sequence})
			if err == nil {
				err = deferRoutine(stored, judged.item, retry.Unconfirmed != 0, nil)
			}
			if err != nil {
				result.end, err = roleKeepWriteFailed(err)
				return result, err
			}
			continue
		}
		if judged.turnsOnHolder {
			withheld, err := keptRoleWithheld(ctx, cfg, role, holder)
			if err != nil {
				clearLedgerAttempt(cfg, judged.item, ledgered)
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
		routine := (judged.step == keptCopyForward || judged.holderSkip) && ordinaryRoleDelivery(judged.item)
		guarded := routine && cfg.controllerDeliveryGate
		if (judged.step == keptCopyForward || judged.holderSkip) &&
			(!validRoleForwardDelivery(subject, judged.item) || keptLane.ordinaryOnly && !routine) {
			clearLedgerAttempt(cfg, judged.item, ledgered)
			result.end = roleKeepDrainFailed
			return result, bus.ControllerDeliveryClassError(subject, judged.item)
		}
		if judged.step == keptCopyForward && judged.item.DispatchDeliveryClass() == contracts.ControllerDeliveryDeliberate &&
			len(stored.HeaderBlock) != 0 {
			header, err := nats.DecodeHeadersMsg(stored.HeaderBlock)
			if err != nil || header.Get(bus.ControllerDeliveryEpochHeader) != "" {
				clearLedgerAttempt(cfg, judged.item, ledgered)
				result.end = roleKeepDrainFailed
				return result, errors.Join(bus.ControllerDeliveryClassError(subject, judged.item), err)
			}
		}
		if judged.publishes {
			report := judged.report
			judged.report = func() { owe(report) }
		}
		switch judged.step {
		case keptCopyWait:
			clearLedgerAttempt(cfg, judged.item, ledgered)
			result.end, result.waiting, result.cursor = roleKeepCopyWaits, stored.Sequence, lane.cursor
			return result, nil
		case keptCopyEnd, keptCopyDeadLetter, keptCopyExpiryNotice:
			if !routine || !judged.holderSkip {
				clearLedgerAttempt(cfg, judged.item, ledgered)
				if err := endCopy(stored, judged, false); err != nil {
					result.end, err = roleKeepWriteFailed(err)
					return result, err
				}
				continue
			}
		}
		item := judged.item
		if err := lane.write(ctx, bus.KeptRoleCursor{Kept: kept, Claiming: stored.Sequence}); err != nil {
			clearLedgerAttempt(cfg, item, ledgered)
			result.end, err = roleKeepWriteFailed(err)
			return result, err
		}
		var deferred bool
		var deferErr error
		if routine {
			deferred = head.ordinaryPending
			if !deferred {
				controllers, err := roles.NewBuckets(cfg.client, roles.Windows{}).ReadControllerHolders(ctx)
				if err != nil {
					deferErr = fmt.Errorf("read controller holders for role %s's kept lane: %w", role, err)
				} else {
					_, deferred = controllers[holder]
				}
			}
		}
		if routine && !guarded && !deferred && deferErr == nil {
			deferErr = cfg.checkRoleForwardDelivery(subject, item)
		}
		if judged.holderSkip || deferred || deferErr != nil {
			clearLedgerAttempt(cfg, item, ledgered)
		}
		if judged.holderSkip && !deferred && deferErr == nil {
			settlementErr := endCopy(stored, judged, guarded)
			if settlementErr == nil {
				continue
			}
			if !guarded || errors.Is(settlementErr, bus.ErrCursorMoved) || leavesStoreUnsettled(settlementErr) {
				result.end, err = roleKeepWriteFailed(settlementErr)
				return result, err
			}
			current, err := cfg.client.ReadKeptRoleCursorAt(ctx, role, lane.subject)
			if err != nil {
				result.end = roleKeepDrainFailed
				return result, fmt.Errorf("check role %s's kept cursor after a refused settlement: %w", role, err)
			}
			if current.Sequence != lane.seq {
				result.end = roleKeepLaneBusy
				return result, nil
			}
			deferred = true
			if !keptPermitRefused(settlementErr) {
				deferErr = settlementErr
			}
		}
		if deferred || deferErr != nil {
			if err := deferRoutine(stored, item, claim.forwardUnconfirmed(), deferErr); err != nil {
				result.end, err = roleKeepWriteFailed(err)
				return result, err
			}
			if result.waiting != 0 {
				return result, nil
			}
			continue
		}
		attempt, inFlight := keptRoleForwardAttempt(cfg, role, holder, item, ledgered, ledgerErr)
		if inFlight {
			var unconfirmed uint64
			if claim.forwardUnconfirmed() {
				unconfirmed = stored.Sequence
			}
			_ = lane.release(ctx, kept, unconfirmed, nil)
			result.end = roleKeepLaneBusy
			if attempt.Verdict == dedupe.Deferred {
				result.deferredFor = attempt.RetryIn
			}
			return result, nil
		}
		handed := roleForward{item: item, sessionID: holder, holderEpoch: holderEpoch, attempt: attempt}
		forward := handed.forwarded()
		forward.DedupeKey = keptForwardKey(stored, item, holder)
		keptAt := bus.KeptCopyStart(stored).UnixMilli()
		forward.KeptAt = &keptAt
		forwarding := cfg
		forwarding.forwardRole = func(ctx context.Context, subject string, copy contracts.Envelope, msgID string, window time.Duration, keep bus.Keep) (func() (bus.StoredAck, error), error) {
			keep.ForwardUnconfirmed = false
			ack, err := publishRoleCopyWithFeedManifest(classifyLegacyRoleCopy(copy, role), func(copy contracts.Envelope) (bus.StoredAck, error) {
				if err := cfg.checkRoleForwardDelivery(subject, copy); err != nil {
					return bus.StoredAck{}, err
				}
				if ordinaryRoleDelivery(copy) != guarded {
					return bus.StoredAck{}, errLateFrameKeyConflict
				}
				if guarded {
					ctx, cancel := clock.WithShownTimeout(cfg.clk(), context.WithoutCancel(ctx), window)
					defer cancel()
					return cfg.publishAutomaticEnvelope(ctx, holder, subject, copy, msgID, keep)
				}
				return cfg.forwardAndWait(ctx, subject, copy, msgID, window, keep)
			})
			return func() (bus.StoredAck, error) { return ack, err }, nil
		}
		held, sequence, duplicate, forwarded := forwardKeptCopy(ctx, forwarding, role, stored, handed, forward)
		if guarded && keptPermitRefused(forwarded) {
			clearLedgerAttempt(cfg, item, attempt)
			if err := deferRoutine(stored, item, duplicate || claim.forwardUnconfirmed(), nil); err != nil {
				result.end, err = roleKeepWriteFailed(err)
				return result, err
			}
			if result.waiting != 0 {
				return result, nil
			}
			continue
		}
		if errors.Is(forwarded, errLateFrameKeyConflict) || errors.Is(forwarded, errKeptKeyConflict) {
			clearLedgerAttempt(cfg, item, attempt)
			if err := endCopy(stored, keptKeyConflictVerdict(&cfg, role, stored, item, judged.at, claim.forwardUnconfirmed()), false); err != nil {
				result.end, err = roleKeepWriteFailed(err)
				return result, err
			}
			continue
		}
		if copyTooLarge(forwarded) && !errors.Is(forwarded, errControllerFeedManifestUnstored) {
			clearLedgerAttempt(cfg, item, attempt)
			var metadata *bus.KeptMetadataTooLargeError
			if err := endCopy(stored, keptTooLargeVerdict(&cfg, role, stored, item, judged.at, duplicate || claim.forwardUnconfirmed(), errors.As(forwarded, &metadata), slog.String("error", forwarded.Error())), false); err != nil {
				result.end, err = roleKeepWriteFailed(err)
				return result, err
			}
			continue
		}
		if forwarded != nil {
			clearLedgerAttempt(cfg, item, attempt)
			known := duplicate || claim.forwardUnconfirmed()
			if guarded && !keptLane.ordinaryOnly {
				if err := deferRoutine(stored, item, known || forwardUnsettled(forwarded), forwarded); err != nil {
					result.end, err = roleKeepWriteFailed(err)
					return result, err
				}
				continue
			}
			var unconfirmed uint64
			if known || forwardUnsettled(forwarded) {
				unconfirmed = stored.Sequence
			}
			result.unconfirmed = known || mayHaveStored(forwarded)
			result.end = roleKeepDrainFailed
			return result, lane.release(ctx, kept, unconfirmed, fmt.Errorf("forward role %s's kept message %s to %s: %w", role, item.EventID, holder, forwarded))
		}
		var recorded []dedupe.Forward
		if ledgerErr == nil {
			recorded = forwardRecord(holder, item, held, sequence)
		}
		finishRoleForward(cfg, handed, forwarded, recorded,
			slog.String("role", role),
			slog.String("source_session", item.SourceSession),
			slog.String("dedupe_key", held.DedupeKey),
			slog.Int64("kept_at", keptAt))
		landed, err := lane.complete(ctx, stored.Sequence)
		if !landed {
			result.unconfirmed = true
			result.end, err = roleKeepWriteFailed(err)
			return result, err
		}
		kept = stored.Sequence
		result.forwarded++
		if err != nil {
			result.end, err = roleKeepWriteFailed(err)
			return result, err
		}
	}
}

func keptOwedCopyAbsent(ctx context.Context, client *bus.Client, sequence, cursorSequence uint64) (bool, error) {
	stream, err := client.NotificationStreamInfo(ctx)
	if err != nil {
		return false, err
	}
	result := client.ReadSequencePresence(ctx, bus.Stream, bus.SequenceBinding{Epoch: stream.Epoch}, []bus.SequenceTarget{
		{Sequence: sequence, ReceiptSequence: cursorSequence},
	})[0]
	return result.Presence == bus.SequenceAbsent, result.Err
}

func classifyLegacyRoleCopy(item contracts.Envelope, role string) contracts.Envelope {
	if item.Source != "dispatch" || item.ControllerDelivery != "" || item.DispatchDeliberate != 0 || role == "" {
		return item
	}
	topicRole, onRoleTopic := roleframe.RoleOfTopic(item.Topic)
	if onRoleTopic && topicRole != role || !onRoleTopic && item.Role != role {
		return item
	}
	if _, feed := bus.ControllerFeedOf(item); feed {
		return item
	}
	type event struct {
		ID     int64  `json:"id"`
		Type   string `json:"type"`
		Notify bool   `json:"notify"`
		Actor  struct {
			Kind string `json:"kind"`
		} `json:"actor"`
		Payload struct {
			ID           string   `json:"id"`
			Target       string   `json:"target"`
			NamedTargets []string `json:"named_targets"`
			Restored     bool     `json:"restored"`
		} `json:"payload"`
	}
	if post, explicit := bus.ParseDispatchPostEventID(item.SourceEventID); explicit {
		var frame struct {
			Event event `json:"event"`
		}
		if json.Unmarshal([]byte(item.Payload), &frame) != nil || frame.Event.Payload.ID != post.ID ||
			frame.Event.Type != post.Kind+".created" {
			return item
		}
		switch frame.Event.Actor.Kind {
		case "user", "session":
			item.ControllerDelivery = contracts.ControllerDeliveryDeliberate
		case "system":
			item.ControllerDelivery = contracts.ControllerDeliveryRoutine
		}
		return item
	}
	var origin event
	if json.Unmarshal([]byte(item.Payload), &origin) != nil || origin.ID <= 0 ||
		item.SourceEventID != strconv.FormatInt(origin.ID, 10) || item.EventID != "dispatch-"+item.SourceEventID {
		return item
	}
	switch {
	case origin.Type == "", origin.Type == "controller.feed":
	case origin.Type == "ask.answered" && !origin.Payload.Restored && slices.Contains(origin.Payload.NamedTargets, "role:"+role):
		item.ControllerDelivery = contracts.ControllerDeliveryDeliberate
	case origin.Type == "ask.answered" && origin.Payload.ID == "":
	case origin.Notify && ((origin.Type != "message.created" && origin.Type != "message.answered") || origin.Payload.Target == ""):
		item.ControllerDelivery = contracts.ControllerDeliveryRoutine
	}
	return item
}

func keepForOrdinaryHolder(ctx context.Context, cfg listenerDeliveryHandlerConfig, role, holder string, stored bus.StoredMessage, item contracts.Envelope) error {
	keep := stored.Keep
	keep.Since = bus.KeptCopyStart(stored)
	keep.OriginDropped = originDropReport(cfg, originCopyKeep, keep.Origin)
	attempt, _, known := bus.ValidatedKeptAttempt(stored, item, role)
	if !known {
		attempt = bus.KeptCopyAttempt(stored.MsgID, item.DedupeKey, role)
	}
	identity := bus.KeptCopyIdentity{Key: bus.MsgIDKey(item).String(), Role: role, Attempt: attempt, After: stored.Sequence}
	var msgID string
	_, err := bus.StoreKeptCopy(identity, func(identity bus.KeptCopyIdentity) (bus.StoredAck, error) {
		msgID, keep.WriterCopy = identity.LogicalID(), &identity
		return publishPastInProcess(ctx, cfg.clk(), func() (bus.StoredAck, error) {
			return cfg.keepPublish(ctx, bus.KeptRoleOrdinarySubject(role), item, msgID, keep)
		})
	}, func(seq uint64) (bool, error) {
		parked, err := cfg.client.KeptCopyAt(ctx, role, seq)
		if errors.Is(err, nats.ErrMsgNotFound) {
			return true, nil
		}
		if err != nil {
			return false, err
		}
		return keptCopyReaches(cfg, parked), nil
	})
	if err != nil {
		return fmt.Errorf("keep role %s's routine notice at %d for an ordinary holder: %w", role, stored.Sequence, err)
	}
	cfg.logger.LogEvent(slog.LevelInfo, "listener parked a routine role copy for an eligible holder",
		slog.String("role", role),
		slog.String("session_id", holder),
		slog.String("event_id", item.EventID),
		slog.Uint64("sequence", stored.Sequence),
		slog.String("parked_message_id", msgID))
	return nil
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
	claim, open := openClaimOn(cursor, seq)
	switch {
	case !open:
		return keptCopyClaim{kind: keptCopyUnclaimed}
	case claim.deadLetter == "":
		return keptCopyClaim{kind: keptCopyForwardClaimed}
	}
	reason, unconfirmed := strings.CutSuffix(claim.deadLetter, unconfirmedClaimSuffix)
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
	holderSkip    bool
	turnsOnHolder bool
	drop          rolenotice.Drop
	notice        bus.NoticeIdentity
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
		kind := classifyStoredKeptCopy(item, stored)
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
	kind := classifyStoredKeptCopy(item, stored)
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
	if claim.kind == keptCopyExpiryClaimed || bus.KeptCopyExpired(at, stored, listenerRoleKeepWindow) {
		age := at.Sub(bus.KeptCopyStart(stored))
		stale := stored.Keep.For == 0 && claim.kind == keptCopyUnclaimed && at.Sub(stored.Time) > listenerRoleKeepWindow+roleKeepStaleAfter
		report := keptRoleDroppedReport(cfg, role, holder, stored, item, kind, age, stale, untold)
		return endDrop(report, rolenotice.Drop{Reason: rolenotice.Expired, Holder: holder != "", Elsewhere: !cfg.sides.of(role).listener()})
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
		return keptCopyVerdict{step: keptCopyEnd, item: item, report: report, holderSkip: true, turnsOnHolder: true}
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
	kind := classifyStoredKeptCopy(item, stored)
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
	kind := classifyStoredKeptCopy(item, stored)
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
		KeptAt:    bus.KeptCopyStart(stored),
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

func endKeptCopyWithDeadLetter(ctx context.Context, lane *roleKeepLaneCursor, kept uint64, stored bus.StoredMessage, judged keptCopyVerdict) (ended, unconfirmed bool, err error) {
	cfg, role, item := lane.cfg, lane.role, judged.item
	letter, msgID := keptRoleDeadLetter(role, stored, item, judged.at, judged.drop)
	_, daemon := daemonReports(item, stored.Keep)
	identity := judged.notice
	if under, _ := openClaimOn(lane.cursor, stored.Sequence); !daemon && under.notice.Nonce != "" {
		identity = under.notice
	}
	repeating := !daemon && identity.Nonce != ""
	if !daemon {
		if !repeating {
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
			failure := fmt.Errorf("%s: %w", what, err)
			if claimed := lane.cursor; claimed.Claiming != stored.Sequence || claimed.DeadLetter != "" {
				return false, false, failure
			}
			return false, false, lane.releaseUnsentLetter(ctx, kept, stored.Sequence, judged.drop, failure)
		}
		publish = func(ctx context.Context) error { return publishNoticeToOrdinarySession(ctx, cfg, path, letter, msgID) }
	}
	return endKeptCopyWithPublish(ctx, lane, kept, stored.Sequence, keptCopyPublish{
		judged:        judged,
		claim:         claimReason(judged.drop),
		identity:      identity,
		repeating:     repeating,
		publish:       publish,
		what:          what,
		report:        report,
		guardedLetter: cfg.controllerDeliveryGate && !daemon,
	})
}

func publishNoticeToOrdinarySession(ctx context.Context, cfg listenerDeliveryHandlerConfig, path sessionNoticePath, letter contracts.Envelope, msgID string) error {
	if cfg.controllerDeliveryGate {
		letter.ControllerDelivery = contracts.ControllerDeliveryRoutine
		cfg.publishDeadLetter = func(ctx context.Context, subject string, notice contracts.Envelope, messageID string) error {
			ctx, cancel := context.WithTimeout(ctx, roleForwardBound())
			defer cancel()
			_, err := cfg.publishAutomaticEnvelope(ctx, path.session, subject, notice, messageID, bus.Keep{})
			return err
		}
	} else {
		controllers, err := roles.NewBuckets(cfg.client, roles.Windows{}).ReadControllerHolders(ctx)
		if err != nil {
			return fmt.Errorf("%w: %w", bus.ErrAutomaticDeliveryNotStarted, err)
		}
		if _, controller := controllers[path.session]; controller {
			return bus.ErrAutomaticDeliveryIneligible
		}
	}
	return path.publish(ctx, cfg, letter, msgID)
}

type keptCopyPublish struct {
	judged            keptCopyVerdict
	claim             string
	identity          bus.NoticeIdentity
	repeating         bool
	publish           func(ctx context.Context) error
	what              string
	report            keptCopyEndReport
	requireStored     bool
	expiryNotice      *bus.KeptCopyExpiry
	expiryUnconfirmed bool
	guardedLetter     bool
}

// jsStreamStoreFailed is JetStream's error code for a message a stream refused to store, as a
// stream with DiscardNew answers while it holds its MaxMsgs or MaxBytes.
const jsStreamStoreFailed = 10077

// refusedExpiryNotice is the failure of a copy's end whose expiry notice the stream refused for
// want of room (ENVOY_KEPT_NOTICES discards new notices when full). The copy stays on its lane, and
// keptLaneHandover.pass leaves the lane until the refusal's pause ends.
type refusedExpiryNotice struct {
	sequence uint64
	err      error
}

func (e *refusedExpiryNotice) Error() string { return e.err.Error() }

func (e *refusedExpiryNotice) Unwrap() error { return e.err }

func storeRefused(err error) bool {
	var answer *nats.APIError
	return errors.As(err, &answer) && answer.ErrorCode == jsStreamStoreFailed
}

func endKeptCopyWithPublish(ctx context.Context, lane *roleKeepLaneCursor, kept, sequence uint64, end keptCopyPublish) (ended, unconfirmed bool, err error) {
	if err := lane.write(ctx, bus.KeptRoleCursor{
		Kept: kept, Claiming: sequence, DeadLetter: end.claim, Notice: end.identity,
		ClaimedAt: end.judged.at.UnixMilli(), ClaimedWithHolder: end.judged.drop.Holder,
	}); err != nil {
		return false, false, err
	}
	published := end.publish(ctx)
	sent := published == nil
	uncertain := mayHaveStored(published)
	deadLetter := end.report.deadLetter != nil
	admissionFailed := deadLetter && errors.Is(published, bus.ErrAutomaticDeliveryNotStarted)
	refused := !uncertain && (!admissionFailed && forwardRefused(published) ||
		deadLetter && errors.Is(published, bus.ErrAutomaticDeliveryIneligible))
	if !sent && (end.requireStored || !refused) {
		failure := fmt.Errorf("%s: %w", end.what, published)
		if end.expiryNotice != nil && !uncertain && storeRefused(published) {
			failure = &refusedExpiryNotice{sequence: sequence, err: failure}
		}
		var brokerError *nats.APIError
		expiryOwed := end.expiryNotice != nil && (uncertain || refused || errors.As(published, &brokerError))
		retry := admissionFailed || end.guardedLetter && uncertain || expiryOwed
		if lane.shared && retry && ctx.Err() == nil && lostConnection(published) == nil {
			owed := bus.KeptGap{
				Through: sequence, DeadLetter: end.claim, Notice: end.identity,
				DroppedAt: end.judged.at.UnixMilli(), DroppedWithHolder: end.judged.drop.Holder,
				ExpiryUnconfirmed: end.expiryNotice != nil && (end.expiryUnconfirmed || uncertain),
			}
			if end.claim != "" {
				owed.Unconfirmed = sequence
			}
			if end.expiryNotice != nil {
				owed.Expiry = *end.expiryNotice
			}
			if err := lane.deferCopy(ctx, owed, failure); err != nil {
				return false, false, err
			}
			if lane.mayDefer {
				return false, false, nil
			}
			return false, false, failure
		}
		verifiedUnsent := !uncertain && (bus.RequestUnsent(published) || end.requireStored && refused)
		if !verifiedUnsent || end.repeating {
			return false, false, failure
		}
		return false, false, lane.releaseUnsentLetter(ctx, kept, sequence, end.judged.drop, failure)
	}
	landed, err := lane.complete(ctx, sequence)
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
		KeptAt:             bus.KeptCopyStart(stored).UnixMilli(),
		DroppedAt:          dropped.UnixMilli(),
		ForwardUnconfirmed: forwardUnconfirmed,
	}
	parkedLane := stored.Subject == bus.KeptRoleOrdinarySubject(role)
	if attempt, after, known := bus.ValidatedKeptAttempt(stored, item, role); known {
		notice.Attempt = attempt
		if parkedLane && after > 0 && after < stored.Sequence {
			notice.Sequence = after
			notice.DeferredForOrdinaryHolder = true
		}
	}
	if parkedLane {
		origin, deferred := strings.CutPrefix(stored.MsgID, keptOrdinaryMsgPrefix)
		sequence, attempt, separate := strings.Cut(origin, ".")
		seq, seqErr := strconv.ParseUint(sequence, 10, 64)
		n, attemptErr := strconv.Atoi(attempt)
		if deferred && separate && seqErr == nil && attemptErr == nil && seq > 0 && seq < stored.Sequence && n > 0 {
			notice.Sequence, notice.Attempt = seq, n
			notice.DeferredForOrdinaryHolder = true
		}
	}
	if stored.Keep.Key != "" {
		notice.DedupeKey = stored.Keep.Key
	}
	if stored.Keep.For > 0 {
		notice.KeepFor = stored.Keep.For.String()
	}
	return notice
}

func endKeptCopyWithExpiryNotice(ctx context.Context, lane *roleKeepLaneCursor, kept uint64, stored bus.StoredMessage, judged keptCopyVerdict) (ended, unconfirmed bool, err error) {
	notice := keptCopyExpiry(lane.role, stored, judged.item, judged.at, judged.drop.Forwarded)
	kind := classifyStoredKeptCopy(judged.item, stored)
	return endKeptExpiry(ctx, lane, kept, stored.Sequence, claimReason(judged.drop), notice, kind, judged, false)
}

func endKeptExpiry(ctx context.Context, lane *roleKeepLaneCursor, kept, sequence uint64, claim string,
	notice bus.KeptCopyExpiry, kind bus.KeptCopyKind, judged keptCopyVerdict, alreadyUnconfirmed bool,
) (ended, unconfirmed bool, err error) {
	cfg := lane.cfg
	return endKeptCopyWithPublish(ctx, lane, kept, sequence, keptCopyPublish{
		judged:            judged,
		claim:             claim,
		requireStored:     true,
		expiryNotice:      &notice,
		expiryUnconfirmed: alreadyUnconfirmed,
		publish:           func(ctx context.Context) error { return cfg.publishExpiryNotice(ctx, notice) },
		what:              fmt.Sprintf("tell Dispatch role %s's kept message %s ended", lane.role, notice.EventID),
		report: keptCopyEndReport{
			counter:     cfg.roleKeptExpiryNotices,
			storedLine:  roleExpiryNoticeLine,
			refusedLine: roleExpiryRefusedLine,
			attrs: []slog.Attr{
				slog.String("role", lane.role),
				slog.String("event_id", notice.EventID),
				slog.String("kept_by", keptCopyKeptBy(kind)),
				slog.Int("attempt", notice.Attempt),
				slog.String("dedupe_key", notice.DedupeKey),
				slog.Uint64("sequence", sequence),
			},
		},
	})
}

func retryKeptExpiry(ctx context.Context, lane *roleKeepLaneCursor, retry bus.KeptGap, now func() time.Time) (bool, bool, error) {
	notice := retry.Expiry
	dropped := time.UnixMilli(notice.DroppedAt)
	if retry.ExpiryUnconfirmed {
		stored, err := storedKeptExpiry(ctx, lane.cfg.client, notice)
		switch {
		case err == nil && stored:
			err := lane.end(ctx, retry.Through)
			return err == nil, false, err
		case lostConnection(err) != nil || ctx.Err() != nil:
			return false, true, errors.Join(err, ctx.Err())
		case err != nil:
			lane.cfg.logger.Warn("listener could not confirm a kept expiry",
				slog.String("role", lane.role), slog.Uint64("sequence", retry.Through), slog.Any("error", err))
			return false, true, nil
		case !now().Add(bus.PublishBound).Before(dropped.Add(contracts.DeliveryDuplicateWindow)):
			return false, true, nil
		}
	}
	judged := keptCopyVerdict{at: dropped}
	judged.drop.Holder = retry.DroppedWithHolder
	judged.drop.Forwarded = notice.ForwardUnconfirmed
	return endKeptExpiry(ctx, lane, lane.cursor.Kept, retry.Through, retry.DeadLetter, notice, notice.CopyKind(), judged, retry.ExpiryUnconfirmed)
}

func storedKeptExpiry(ctx context.Context, client *bus.Client, notice bus.KeptCopyExpiry) (bool, error) {
	subject, key := bus.KeptExpiredSubject(notice.Role), bus.KeptExpiryMsgID(notice.Role, notice.Sequence)
	after := notice.Sequence
	var searched bus.KeptSearch
	for {
		stored, next, err := client.NextKeptMessage(ctx, subject, after, searched)
		switch {
		case errors.Is(err, nats.ErrMsgNotFound):
			return false, nil
		case err != nil:
			return false, err
		case stored.MsgID == key:
			var read bus.KeptCopyExpiry
			if err := json.Unmarshal(stored.Data, &read); err != nil {
				return false, err
			}
			if read != notice {
				return false, fmt.Errorf("expiry key %q holds a different notice at sequence %d", key, stored.Sequence)
			}
			return true, nil
		}
		after, searched = stored.Sequence, next
	}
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

func keptRoleForwardAttempt(cfg listenerDeliveryHandlerConfig, role, holder string, item contracts.Envelope, attempt dedupe.Attempt, err error) (dedupe.Attempt, bool) {
	if err != nil {
		cfg.logger.Warn(ledgerUnavailableLine,
			slog.String("operation", "attempt"),
			slog.String("role", role),
			slog.String("session_id", holder),
			slog.String("topic", item.Topic),
			slog.String("event_id", item.EventID),
			slog.Bool("retry", false),
			slog.String("error", err.Error()))
		return dedupe.Attempt{}, false
	}
	switch attempt.Verdict {
	case dedupe.Proceed:
		return attempt, false
	case dedupe.InFlight, dedupe.Deferred:
		cfg.logger.LogEvent(slog.LevelDebug, "listener kept role drain left the lane to the forward already in flight for its copy",
			slog.String("role", role),
			slog.String("session_id", holder),
			slog.String("event_id", item.EventID),
			slog.String("dedupe_key", item.DedupeKey),
			slog.String("ledger", attempt.Verdict.String()))
		return attempt, true
	}
	return dedupe.Attempt{}, false
}
