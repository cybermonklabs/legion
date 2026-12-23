// The listener's kept lanes for role messages: the copy it stores when a role message has no live
// holder to take it (keptLane.subject), and the walk that ends each of those copies under its
// lane's cursor (keptLane.cursorSubject). It hands a copy inside its keep window to the role's next
// live holder, and drops a copy whose window ended, with a dead letter to the session that sent it
// or a notice to Dispatch for a copy it answers for. These subjects are the listener's own: no
// session may register a topic under them. The machine's durable takes them, since it takes every
// subject the stream stores (consumerFilterAll), and its path acknowledges a copy on them unhandled
// (durableNeedsDelivery), so a kept copy never re-enters the delivery path it was taken out of. The
// sweep that walks the kept copies its last completed pass did not finish and hands over each lane
// among them with copies left, and raises a role's wake report again while one of its copies waits,
// is in role_keep_sweep.go.

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dedupe"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/roleholder"
)

// roleKeepWindow is a kept copy's default keep window: how old it may be, counted from the time
// the stream stored it, and still be forwarded to the role's next holder. A role token names a
// tree role rather than one run, so the holder a later claim hands a kept message to can be a
// generation the sender never addressed: a later holder must not get a day-old control notice.
// One hour bounds that on the default lane; Dispatch may ask for a
// different window up to maxRoleKeepWindow, which selects its own lane. A forwarded copy carries
// the time it was kept (contracts.Envelope.KeptAt) so its holder can judge the message's age itself.
// The keep's answer names the end of that copy's window (keptRoleCopy.until, the publish route's kept_until), and
// a repeat of a dedupe key whose copy is still inside it stores nothing new (storeKeptRoleCopy).
// At its end the first walk that reads the copy drops it, whether or not any session holds the
// role, and sends its sender a dead letter or Dispatch an expiry notice (judgeKeptRoleCopy).
const roleKeepWindow = roleholder.KeptRoleWindow

// maxRoleKeepWindow is the longest window Dispatch may ask for in keep_for; a Legion daemon's token
// may ask for no more than roleKeepWindow (parseKeepFor). It is the same bound the bus applies when
// reading a kept copy (bus.KeptRoleWindowMax).
const maxRoleKeepWindow = bus.KeptRoleWindowMax

// keptCopyWindow returns the stored copy's requested keep time, or roleKeepWindow for an older
// copy or a sender that did not choose a time. The keep, walk and sweep each use this window.
func keptCopyWindow(stored bus.StoredMessage) time.Duration {
	if stored.Keep.For > 0 {
		return stored.Keep.For
	}
	return roleKeepWindow
}

// keptCopyStart is when the keep window of the copy stored at stored begins: when its message was
// first kept or stored for a holder (bus.Keep.Since), which a takeover's copy and each frame
// forwarded from a kept lane carry, or else the copy's own store time. A message moved from holder
// to holder by takeovers keeps the time it was published, so it ends within one window of it.
func keptCopyStart(stored bus.StoredMessage) time.Time {
	if !stored.Keep.Since.IsZero() {
		return stored.Keep.Since
	}
	return stored.Time
}

// keptCopyDeadline is when the keep window of the copy stored at stored ends: its start
// (keptCopyStart) plus keptCopyWindow. It is the one rule for that end. The keep's answer names it
// (keptRoleCopy.until, the publish route's kept_until), and the test of a copy whose window
// ended reads it (keptCopyExpired), so the end the answer names is when the walk starts to drop
// the copy.
func keptCopyDeadline(stored bus.StoredMessage) time.Time {
	return keptCopyStart(stored).Add(keptCopyWindow(stored))
}

// keptCopyExpired reports whether the keep window of the copy stored at stored has ended at now,
// the listener's clock: now is past keptCopyDeadline. It is the one test of that end: the walk
// drops a copy by it (judgeKeptRoleCopy), and a keep judges by it the copy a repeat of a dedupe
// key names (heldKeptRoleCopy).
func keptCopyExpired(now time.Time, stored bus.StoredMessage) bool {
	return now.After(keptCopyDeadline(stored))
}

// roleKeepDrainMax is how many kept copies one walk of a role's lane forwards. The claim answers
// its caller at once and the drain runs behind it, so one walk is bounded work rather than however
// much a role's kept lane has gathered; the handover goes on in a walk of its own while the role's
// holder is still live (drainKeptRole), since nothing else would start another drain for it. A
// configuration may set a smaller bound for a test (listenerDeliveryHandlerConfig.keptDrainMax).
const roleKeepDrainMax = 20

// roleKeepScanMax bounds the walk itself, where roleKeepDrainMax bounds the forwards it makes. A
// copy past its keep window, and one no read can decode, is ended rather than forwarded, and a
// walk that counted those against its forward budget would walk twenty dead copies and hand the
// role's new holder nothing. The stream keeps a kept copy for 72 h, longer than any keep window,
// so a role's lane can hold nothing but copies past their windows: this is what still ends that
// walk, which the handover's next walk, or the next sweep's, carries on from. A configuration
// may set a smaller bound for a test (listenerDeliveryHandlerConfig.keptScanMax).
const roleKeepScanMax = 200

// roleKeepStaleAfter is how long past its keep window, counted from the copy's own store time, a
// copy with no requested keep time that no walk has claimed may wait before the walk that drops it
// marks it stale: one hour. A takeover's copy of a frame first kept long ago is judged by when the
// takeover stored it, not by when its message was first kept (keptCopyStart). A stale copy
// is named stale on the drop line and on envoy_role_kept_expired_total (keptRoleDroppedReport), so
// the copies a lane gathered while no listener walked it are told apart from the ones a walk ended
// on time. Its sender still gets a dead letter, as for every other ended session copy
// (keptDropStep): a first message to a reviewer that waits for its pull request can end this way,
// and its sender must learn that it was not delivered. A copy a walk has claimed is never stale,
// whatever its age: that walk began to end it, and the walk that takes the claim over finishes
// what it began. A copy Dispatch answers for gets an expiry notice regardless of age.
const roleKeepStaleAfter = time.Hour

// The values of the kept_by label of envoy_role_kept_expired_total and of the drop line's kept_by
// attribute: who kept the copy a walk dropped (keptCopyKeptBy).
const (
	keptByListener       = "listener"
	keptByDispatchOutbox = "dispatch_outbox"
	// keptByDispatchKeepFor labels a copy Dispatch asked the listener to keep for a chosen time
	// (bus.KeptCopyDispatchKept). A copy a Legion daemon's token asked a keep time for is the
	// listener's, a session copy of the daemon's own session.
	keptByDispatchKeepFor = "dispatch_keep_for"
)

// deadLetterReason identifies why the walk ended a copy. The cursor keeps it
// so a walk that takes over an unfinished end reports the same reason.
type deadLetterReason string

const (
	deadLetterExpired      deadLetterReason = "expired"
	deadLetterDeliveryMode deadLetterReason = "delivery_mode"
	deadLetterKeyConflict  deadLetterReason = "key_conflict"
)

// unconfirmedClaimSuffix is what a walk adds to the reason it writes into its claim of a copy it
// ends with a dead letter, whichever reason that is, when a walk before it claimed the copy to
// forward it and no walk confirmed that forward (keptRoleDrop.forwarded, keptRoleDrop.claimReason):
// the claim then reads expired_unconfirmed or delivery_mode_unconfirmed. The claim carries that
// qualifier because the walk that takes the claim over reads the claim and nothing else
// (keptCopyClaimOf), and its dead letter must still say that the message may have reached the
// session that held the role then: the forward's claim that said so is overwritten by this one.
// It is a part of the claim alone: the dead letter's own reason, its line and its label stay
// deadLetterExpired or deadLetterDeliveryMode.
const unconfirmedClaimSuffix = "_unconfirmed"

// The walk's lines for a copy it drops: the drop itself, which keeps the text a production check
// and the tests read, the two outcomes of the copy's dead letter, and the two outcomes of the
// expiry notice a copy Dispatch answers for - an outbox copy, or a copy of Dispatch's delivery of a
// post - is told to Dispatch by instead (endKeptCopyWithExpiryNotice).
const (
	roleKeptDroppedLine       = "listener dropped a kept role message older than the keep window"
	roleDeadLetterStoredLine  = "listener stored a dead letter for a kept role message"
	roleDeadLetterRefusedLine = "listener could not send a kept role message's dead letter"
	roleExpiryNoticeLine      = "listener told Dispatch a kept role message ended"
	roleExpiryRefusedLine     = "listener could not tell Dispatch a kept role message ended"
)

// roleKeepPublishWindow bounds the whole of one keep (storeKeptRoleCopy): every publish of its
// chain, the reads that judge the copy a duplicate names, and the pauses a clustered stream's
// refusal of an id still in process earns. The keep happens on a send that is already out of time
// or on a lane delivery that answers nobody, so it takes a context of its own rather than whatever
// is left of its caller's, and that context is short: a bus that does not store the copy promptly
// is a keep that failed, which its caller answers for. One link of the chain costs a publish and
// two reads, a few milliseconds on the cluster's NATS, so the window holds hundreds of links, and
// a chain that runs out of it is a keep that failed as well. It is armed on the delivery
// configuration's clock (listenerDeliveryHandlerConfig.clk), on which the keep's pauses run too, and
// shown to nats.go as a deadline it can read (clock.WithShownTimeout): on the real clock it is the
// window itself, and on a test's fake it ends only where the test moves the fake.
// keepRoleMessage and the session relay's copy of a frame (relayCopyFrame) take it.
const roleKeepPublishWindow = 2 * time.Second

// roleKeepDrainWindow bounds one walk of a role's kept lane, which runs off the claim route, the
// registration, the keep or the sweep that started the handover. It covers roleKeepDrainMax
// forwards of roleForwardTimeout each, and the read of the role's claim record, the stream read,
// the claim and the dead letter of each of the roleKeepScanMax copies the walk may read between
// them, so a walk whose forwards or dead letters are slow to be stored still ends rather than
// outliving the claim it serves. A handover's pass, and the sweep, take it for the lane-head read
// (keptLaneHeadReadBound, which a test build lengthens; handOverKeptRole, sweepKeptRoleLanes,
// readKeptLaneHead); the handover's read is the one read of that lane a pass makes, which it hands
// to the walk it starts (walkKeptRole).
//
// It is bus.KeptRoleClaimWindow, whose doc says why a walk's life and its claim's hold are one
// duration and what the window assumes of the two clocks it compares. The window keeps the
// listener's walk inside a span that the NATS server's clock measures: each walk judges a claim's
// age against the time the server stored the lane's cursor. That is why a walk and a lane-head read
// run it on the machine's clock (context.WithTimeout) and not on the listener's clock
// (listenerDeliveryHandlerConfig.clock): a walk window a test's clock held could outlive its own
// claim, and one a test's clock moved past a lane-busy pause, which is the same span, would end a
// walk mid-forward. Lane discovery (keptRoleLanes) is the one use of it on the listener's clock:
// discovery claims nothing and forwards nothing, so no claim's age rests on its window.
const roleKeepDrainWindow = bus.KeptRoleClaimWindow

// roleKeepDrainRetryPause is how long a handover waits before its next walk when the one before it
// failed: a read, a cursor write, a forward or a dead letter that did not answer. It is short
// because the copies behind it have senders already answered 202 kept and a holder waiting, and it
// is not zero because a bus that is failing must not be walked again at once. It is the first of
// the pauses a run of failures earns, which double from here to roleKeepDrainRetryCap
// (roleKeepDrainBackoff). A handover waits its pauses on the configuration's clock
// (listenerDeliveryHandlerConfig.clock).
const roleKeepDrainRetryPause = time.Second

// roleKeepDrainRetryCap is the widest pause a run of failed walks earns (roleKeepDrainBackoff):
// the cost of a handover whose bus is not answering must fall to about one walk a half-minute
// rather than one a second. What such a handover retries, and until when, is the rule
// keptLaneHandover states; roleKeepHandoverWindow is what ends the handover.
const roleKeepDrainRetryCap = 30 * time.Second

// roleKeepDrainIdleRounds is how many walks that made no progress one handover takes before it
// gives the role's lane up: the third such walk is its last. A walk made progress when it moved
// the role's cursor - it forwarded a copy, or dropped, passed over or ended one with a dead
// letter - because the copies behind it are then nearer the role's holder, however long the lane
// is; a walk that moved nothing found the lane held by another listener's claim or the role moved
// to a holder this listener cannot read, and repeating that without end would be a drain that
// never stops. A walk that failed counts no round here: it is waited out instead, by the rule
// keptLaneHandover states, since giving a lane up for a bus that is unwell would strand copies a
// retry would deliver. Giving up costs the lane the wait for its next handover: the role's next
// claim, a keep, the registration that makes a session holding the role live again
// (subscribeHandler) or the claim route's refresh that does (roleSetHandler), or the sweep
// (sweepKeptRoleLanes).
const roleKeepDrainIdleRounds = 3

// roleKeepHandoverWindow bounds one handover of a role's kept lane: every walk it makes for the
// claim route, the registration, the keep or the sweep that started it, the pauses between them
// included (drainKeptRole). Each walk is bounded by roleKeepDrainWindow, the walks that make no
// progress by roleKeepDrainIdleRounds and the walks that failed by their widening pauses, so this
// is the last bound rather than the usual one - a handover ends when the lane is drained or when
// its walk with no live holder stops at a copy still inside its keep window - and it is wide enough for
// the walks a lane of thousands of copies takes. Each start of a handover arms it on the
// listener's clock (listenerDeliveryHandlerConfig.clock).
const roleKeepHandoverWindow = 10 * time.Minute

// roleKeepHolderWindow bounds a handover's resolution of the role's holder: the claim read and the
// holder's session read, since no resolution releases a lapsed claim. Every pass that resolves at
// all resolves within it, which is every pass whose lane holds copies to hand over
// (handOverKeptRole). It answers no caller - the keep's own answer is written by
// then - so it ends rather than waiting out a bus that is not answering, and what a resolution that
// did not answer costs is the rule keptLaneHandover states. It runs on the listener's clock
// (listenerDeliveryHandlerConfig.clock).
const roleKeepHolderWindow = 5 * time.Second

// roleKeepHolderBound is the holder resolution's window this binary runs with:
// roleKeepHolderWindow, or storeRequestWait in a test build that set storeRequestWaitBuild
// (storeRequestWaitOr), the wait that build gives each read of the server, since the window bounds
// a claim read and a session read and nothing else.
func roleKeepHolderBound() time.Duration {
	return storeRequestWaitOr(roleKeepHolderWindow)
}

// keptLaneHeadReadBound bounds one read of a role's kept lane head (readKeptLaneHead), a
// handover's pass's and the sweep's: roleKeepDrainWindow, or storeRequestWait in a test build that
// set storeRequestWaitBuild (storeRequestWaitOr). A walk keeps roleKeepDrainWindow in every build
// (walkKeptRole): its window is the hold of the copy claims it writes (bus.KeptRoleClaimWindow),
// which every listener, a rig's test process among them, reads at that value, so a build that
// lengthened it in one process would let that process's walk outlive the claims the others read
// as lapsed.
func keptLaneHeadReadBound() time.Duration {
	return storeRequestWaitOr(roleKeepDrainWindow)
}

// roleKeptDeliveryStatus is the delivery_status of a role message kept instead of delivered: the
// label the role lane counts under messagesDelivered and logs, and the one the publish route's own
// kept answer reads as (sendKept.deliveryStatus), so route and lane say the same word for it.
const roleKeptDeliveryStatus = "kept"

// roleKeepReason is why the role lane kept a message (keepRoleLaneMessage), as the lane's kept line
// names it: one of the three constants below. It is a type of its own rather than a roles.State,
// because one of the three is no state of a resolution, and rather than a plain string, which takes
// any string a caller has to hand: a value of another string type, a roles.State among them,
// needs a conversion to become one. A resolution's state becomes one only through roleKeptReason,
// which names the two states the listener keeps for, so a state it does not keep for is never a
// reason.
type roleKeepReason string

const (
	// roleKeptUnclaimed is a resolution that found no claim for the role, named as the resolution
	// names it (roleKeptReason).
	roleKeptUnclaimed = roleKeepReason(roles.Unclaimed)
	// roleKeptLapsed is a resolution that found a claim whose holder is not live - unresponsive or
	// gone - named as the resolution names it (roleKeptReason). The kept line names that holder.
	roleKeptLapsed = roleKeepReason(roles.Lapsed)
	// roleClaimUnread is a resolution whose claim read did not answer (resolveCoreRoleHolder). It is
	// a reason of the lane's keep alone and no roles.State: a read that failed resolved nothing, so
	// it is never one of the listener's answers - the lookup's 404 reason or a publish's recorded
	// outcome - and only the kept line names it.
	roleClaimUnread roleKeepReason = "claim_unread"
)

// roleKeepFailedLine is logged by both give-up paths - the publish route's and the role lane's -
// when the copy could not be kept, beside the answer each gives when nothing was kept.
const roleKeepFailedLine = "listener kept role message publish failed"

// roleKeepLaneCursor is one walk's hold on a role's drain cursor: everything each write of it
// needs - the role, the holder the walk forwards to (empty for a walk with no live holder), the
// cursor's subject - and the sequence the next compare-and-swap must name, which every write keeps
// itself. A walk writes the cursor three times for a copy it forwards or ends with a dead letter
// and once for every other copy it ends, and each of those asks the same question of the answer,
// which write, confirm, end and release answer once here.
type roleKeepLaneCursor struct {
	cfg     listenerDeliveryHandlerConfig
	role    string
	holder  string
	subject string
	// seq is the stream sequence of the cursor message this hold last saw, 0 for a role whose
	// lane has never been drained, which the next write names as its compare-and-swap.
	seq uint64
}

// write writes cursor as the role's drain cursor under the compare-and-swap of the sequence this
// hold last saw (bus.Client.PublishCursorAt, 0 for a role whose lane has never been drained), and
// keeps the sequence it was stored at for the next write. A write the stream refused because
// another listener's walk took the cursor comes back wrapping bus.ErrCursorMoved: that listener
// owns this role's lane now, which is nothing wrong, so it is logged at debug here and ends the
// walk as roleKeepLaneBusy where the write is read (roleKeepWriteFailed). Every other failure is
// the error it is, and neither moves the sequence this hold names next.
func (c *roleKeepLaneCursor) write(ctx context.Context, cursor bus.KeptRoleCursor) error {
	body, err := json.Marshal(cursor)
	if err != nil {
		return fmt.Errorf("encode role %s's kept-lane cursor at %d: %w", c.role, cursor.Kept, err)
	}
	next, err := c.cfg.client.PublishCursorAt(ctx, c.subject, body, c.seq)
	if err != nil {
		if errors.Is(err, bus.ErrCursorMoved) {
			c.cfg.logger.LogEvent(slog.LevelDebug, "listener kept role drain lost the cursor to another listener",
				slog.String("role", c.role),
				slog.String("session_id", c.holder))
			return err
		}
		return fmt.Errorf("advance role %s's kept-lane cursor to kept %d claiming %d: %w", c.role, cursor.Kept, cursor.Claiming, err)
	}
	c.seq = next
	return nil
}

// confirm writes cursor as write does, for the last write of a copy this walk claimed and then
// forwarded, sent the dead letter of, or passed over as one the delivery ledger says its holder
// already took (keptRolePassOver), and reports whether the stream holds that write - whether the
// copy is this walk's to report - with the error that ends the walk, if any.
//
// A write the stream refused because the cursor moved (bus.ErrCursorMoved) did not land, as write
// says, and neither did one the bus refused unsent (bus.RequestUnsent): the walk runs under the
// role's guard, which marks ctx (bus.WithLockHeld), so a write made while the connection is down
// sends nothing and answers the loss at once. That one is the write left unsent
// (unsentCursorWrite), which ends the walk with the loss; the handover lets the guard go, waits for
// the connection, sends the same write again before it takes the guard again, and reports the copy
// once it lands (keptRoleGuard.awaitReconnect). Every other failure is read back once, because a
// publish can be stored with its answer lost - a time-out, or a connection that dropped between
// the store and the answer - and a walk that took such a write for one that failed would end
// before it reported the copy while the next walk starts past it, so the copy would get no count
// and no line. The walk's claim of the copy is still outstanding when it confirms, since the walk
// is bounded inside bus.KeptRoleClaimWindow, so no other walk can have moved the cursor past the
// copy, and the cursor read back says which it is:
//
//   - kept at cursor.Kept with nothing claimed is this write, or the release of a walk that
//     started from this write, claimed the copy after it and gave that claim up
//     ({Kept: cursor.Kept}, with or without that copy named forward-unconfirmed, release): no
//     walk writes that cursor unless this write landed, so either is proof of it. Its sequence
//     is the one the next write names, so confirm adopts it, logs it at debug, and reports it
//     landed with no error, and the walk goes on.
//   - kept past cursor.Kept, or at it with a claim of a later copy, is this write with another
//     walk gone on from it: it is reported landed, so the walk reports the copy, with an error
//     wrapping bus.ErrCursorMoved, which ends the walk as roleKeepLaneBusy (roleKeepWriteFailed).
//   - a read that failed, and a cursor short of cursor.Kept, which still holds this walk's claim,
//     did not land: the answer is the write's own error, and the copy is the next walk's to
//     judge again.
//   - a read that answered the loss of its connection (bus.ErrRequestLostWithConnection) says
//     neither: the walk runs under the role's guard, which marks ctx (bus.WithLockHeld), so a read
//     made while the connection is down answers at once rather than wait for it with the guard
//     held. The answer is the write left unsettled (unsettledConfirm), which ends the walk with the
//     loss; the handover lets the guard go, reads the cursor again once the connection is back, and
//     reports the copy there when it finds the write landed (keptRoleGuard.awaitReconnect,
//     settleConfirm).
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
	switch {
	case lostConnection(readErr) != nil:
		return false, &unsettledConfirm{role: c.role, holder: c.holder, subject: c.subject, kept: cursor.Kept, err: err, readErr: readErr}
	case readErr != nil || stored.Cursor.Kept < cursor.Kept:
		return false, err
	case stored.Cursor.Kept == cursor.Kept && stored.Cursor.Claiming == 0:
		c.seq = stored.Sequence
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

// unsettledConfirm is a walk's last cursor write of a copy, {kept: kept}, on the cursor subject
// subject, whose answer did not say it landed and whose read back answered the loss of its
// connection (roleKeepLaneCursor.confirm and roleKeepLaneCursor.end): whether the stream holds the
// write is unknown until it is read again. An end write carries endID and is the first message on
// subject after sequence after, as end reads it; any other write is read back as the cursor kept at
// its copy or past it, as confirm reads it. report is what the walk reports for the copy once the
// write is read back as landed: the dead letter's or notice's (reportKeptCopyEnd), a pass-over's
// (keptRoleForwardAttempt) or the end's own, set where the walk ends the copy; a forward's outcome
// is reported before its confirm (walkKeptRole), so a forward's confirm sets none. landed is set
// once settleConfirm has read the write back as stored, so the walk's failure no longer stands
// (keptLaneHandover.pass). It unwraps to the write's error and to the read's loss, so a caller
// reads it as a loss (bus.ErrRequestLostWithConnection) and waits for the connection naming the
// client that lost it (bus.Reconnected).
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

// stored reads whether the stream holds the unsettled write, as the read that lost its connection
// would have: the end write by its id, the first message on the cursor's subject after the one the
// walk's hold last saw, and any other write by the cursor kept at its copy or past it.
func (e *unsettledConfirm) stored(ctx context.Context, cfg listenerDeliveryHandlerConfig) (bool, error) {
	if e.endID != "" {
		stored, err := cfg.client.NextStoredMessage(ctx, e.subject, e.after+1)
		if err != nil {
			return false, err
		}
		var landed bus.KeptRoleCursor
		return json.Unmarshal(stored.Data, &landed) == nil && landed.EndID == e.endID, nil
	}
	stored, err := cfg.client.ReadKeptRoleCursorAt(ctx, e.role, e.subject)
	return err == nil && stored.Cursor.Kept >= e.kept, err
}

// settleConfirm settles the cursor write a handover's walk left unsettled (unsettledConfirm), the
// walk's error err, with the role's guard let go (keptRoleGuard.awaitReconnect): it reads the
// write back within ctx, once the connection is back (unsettledConfirm.stored), and when the
// stream holds the write marks it landed and runs the copy's report where the walk set one. A read
// that fails, and a write the stream does not hold, leave the copy the next walk's to forward,
// send the dead letter of or end again, as confirm and end leave it. A walk of another handover can
// take the copy's claim over once it is past bus.KeptRoleClaimWindow while this waits for the
// connection, and report the copy itself, so an outage that long can report one copy twice; it
// never reports one that did not land. Any other err settles nothing.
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

// unsentCursorWrite is a walk's cursor write that the bus refused unsent (bus.RequestUnsent): the
// release of its claim of a copy (roleKeepLaneCursor.release) or its confirm of one
// (roleKeepLaneCursor.confirm), made under the role's guard while the connection was down. The
// stream holds nothing of it. Left so, a release would leave the walk's claim, and a confirm a copy
// already forwarded or sent the dead letter of under that claim, and the claim holds the lane
// against every walk until it is older than bus.KeptRoleClaimWindow. So the handover sends the
// write again as soon as the connection is back, before it takes the guard again
// (keptRoleGuard.awaitReconnect, sendAgain).
//
// lane is the hold that made the write, whose sequence still names the cursor the first send's
// compare-and-swap named. failure is the walk's own failure that a release follows, the forward's
// or the unsent publish of a dead letter or an expiry notice (endKeptCopyWithPublish), and nil for
// a confirm, whose failure the write itself is. err is the write's last answer. report is what a
// confirm reports for its copy once the write lands, set where the walk sets an unsettledConfirm's,
// and landed is set once the write has landed: a confirm's failure then no longer stands
// (keptLaneHandover.pass), while the walk of a release still failed. It unwraps to failure and to
// err, so a caller reads it as the loss (bus.ErrRequestLostWithConnection) whatever failure is,
// and waits for the connection naming the client that lost it (bus.Reconnected).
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

// sendAgain sends the write again, with the role's guard let go, under the compare-and-swap of the
// sequence its first send named (roleKeepLaneCursor.write): that send stored nothing, so this one
// lands where it would have, or the stream refuses it because another walk has written the cursor
// since (bus.ErrCursorMoved) and it stores nothing either. That refusal is why it needs no guard: a
// handover of the role, or the sweep, that took the guard while the connection was down can have
// moved the cursor, never made the write land twice. A confirm is sent as confirm sends one, read
// back where its answer is lost, and its copy is reported once it lands (settle). sendAgain returns
// nil once the write is settled - landed, refused, or failed otherwise, which leaves its copy to the
// next walk as that failure of the first send would have - and otherwise the loss the handover
// waits out before it goes on: the write's own answer where the bus refused it unsent again, so it
// is sent again after that wait, and a confirm's read back left unsettled (unsettledConfirm), which
// settleConfirm reads again after it.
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

// settle reports the copy of a confirm sent again that landed, and marks the write landed.
func (e *unsentCursorWrite) settle() {
	if e.report != nil {
		e.report()
	}
	e.landed = true
}

// reportWhenSettled sets report as what the handover reports for a copy once the confirm that
// answered err, a write left unsettled or unsent, is read back as stored (settleConfirm) or sent
// again and seen to land (unsentCursorWrite.sendAgain).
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

// walkFailure is err, a walk's error, without the release of its claim that the bus refused unsent
// (unsentCursorWrite): that release rides on the walk's failure only to be sent again once the
// connection is back, and says nothing of how the walk failed.
func walkFailure(err error) error {
	var unsent *unsentCursorWrite
	if errors.As(err, &unsent) && unsent.failure != nil {
		return unsent.failure
	}
	return err
}

// cursorWriteSettled reports whether err, a walk's error, is its last cursor write of a copy that
// the handover has since read back as stored (settleConfirm) or sent again and seen land
// (unsentCursorWrite.sendAgain), so the walk left nothing unconfirmed and its failure no longer
// stands.
func cursorWriteSettled(err error) bool {
	var unsettled *unsettledConfirm
	if errors.As(err, &unsettled) && unsettled.landed {
		return true
	}
	var unsent *unsentCursorWrite
	return errors.As(err, &unsent) && unsent.failure == nil && unsent.landed
}

// end writes {Kept: kept} as the role's drain cursor, as write does, for the one write that
// finishes a copy no walk claimed - a copy the walk sends nothing for, and one whose dead letter
// the stream would refuse before its publish - and returns nil once the stream holds that write,
// so the copy is this walk's to report.
//
// A write that failed other than with bus.ErrCursorMoved is read back once, for the reason confirm
// reads its write back: the stream may have stored it with its answer lost. confirm's test of the
// cursor it reads back does not hold here, since this walk holds no claim of the copy: another
// listener's walk can have ended the same copy from the same cursor, with the same Kept and
// Claiming. So the write carries an id no other write carries (bus.KeptRoleCursor.EndID), and end
// reads the one write the compare-and-swap let land after the cursor message this hold last saw
// (bus.Client.PublishCursorAt), the first message on the cursor's subject after it. A read that
// fails after a write that did land leaves the copy unreported, since the next walk starts past it.
// A read that answered the loss of its connection leaves the write unsettled (unsettledConfirm), for
// confirm's reason: the walk holds the role's guard, so the read answers at once rather than wait for
// the connection, and the handover reads the write back once the connection is back (settleConfirm).
func (c *roleKeepLaneCursor) end(ctx context.Context, kept uint64) error {
	cursor := bus.KeptRoleCursor{Kept: kept, EndID: id.New()}
	expected := c.seq
	err := c.write(ctx, cursor)
	if err == nil {
		return nil
	}
	if errors.Is(err, bus.ErrCursorMoved) {
		return err
	}
	stored, readErr := c.cfg.client.NextStoredMessage(ctx, c.subject, expected+1)
	if lostConnection(readErr) != nil {
		return &unsettledConfirm{role: c.role, holder: c.holder, subject: c.subject, kept: kept, endID: cursor.EndID, after: expected, err: err, readErr: readErr}
	}
	if readErr != nil {
		return err
	}
	var landed bus.KeptRoleCursor
	if json.Unmarshal(stored.Data, &landed) != nil {
		return err
	}
	if landed.EndID == cursor.EndID {
		c.seq = stored.Sequence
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
	return fmt.Errorf("role %s's kept-lane cursor holds another walk's write after %d, where this walk's end at kept %d went unanswered: %w", c.role, expected, kept, bus.ErrCursorMoved)
}

// release gives up the claim this walk holds on one copy, so the role's next walk reads that copy
// again at once: it writes the cursor the claim replaced, kept where the lane was finished and
// nothing claimed. It is the end of a walk that claimed a copy it will not forward after all, or
// whose dead letter or expiry notice the bus refused unsent (endKeptCopyWithPublish), and it returns
// that walk's error, failure. A release the cursor refused or failed leaves a claim the next walk
// takes over once bus.KeptRoleClaimWindow has passed, so it is logged at debug and changes nothing
// the walk says. One the bus refused unsent (bus.RequestUnsent), the walk holding the role's guard
// while the connection was down, is returned with failure instead (unsentCursorWrite), so the
// handover sends it again once the connection is back.
//
// forwardUnconfirmed is the claimed copy's sequence where the stream may hold a forward of it, so
// the copy may have reached the role's holder - the claim this walk took over was a forward's or a
// dead letter's that says so (keptCopyClaim.forwardUnconfirmed), or this walk's own forward may
// have stored the copy (mayHaveStored) - and 0 where no forward of it can have been stored. The
// cursor written names it (bus.KeptRoleCursor.ForwardUnconfirmed), so the next walk, which reads
// the copy at once since nothing is claimed, still judges it as one under a forward's claim
// (keptCopyClaimOf): its dead letter or its expiry notice, when its keep window ends or the holder
// refuses its mode, says that it may have reached a holder, as the claim given up would have made
// it say.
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

// releaseFailed logs a release of a claim that the cursor refused or that failed (release).
func (c *roleKeepLaneCursor) releaseFailed(err error) {
	c.cfg.logger.LogEvent(slog.LevelDebug, "listener kept role drain could not release its claim",
		slog.String("role", c.role),
		slog.String("session_id", c.holder),
		slog.String("error", err.Error()))
}

// roleKeepWriteFailed is what a walk ends with when a cursor write failed, which every write of
// the cursor asks the same way: a write the stream refused because the cursor moved
// (bus.ErrCursorMoved) leaves the lane to the listener whose walk took it, which is nothing wrong
// and ends this walk without an error, and every other failure ends it with the error it is.
func roleKeepWriteFailed(err error) (roleKeepDrainEnd, error) {
	if errors.Is(err, bus.ErrCursorMoved) {
		return roleKeepLaneBusy, nil
	}
	return roleKeepDrainFailed, err
}

// roleKeepGuards holds one guard per role, so two handovers of one role inside this listener do
// not walk its kept lane together and read the same copy twice. A role's guard is kept for the
// set's life, which costs one channel per role the listener it belongs to has seen claimed. One set
// is built per process (main.go), as listenerDeliveryHandlerConfig.roleKeepDrains.
//
// It also counts, per role, the handovers started in a goroutine of their own that have not yet
// returned (begin, startHandover). Such a handover takes the guard only once its goroutine runs,
// so between its start and then neither hold nor tryHold sees it; the count does, from the start
// until the goroutine returns. Nothing in the listener decides by the count: it is how a test
// tells a handover not yet begun from one that has ended, where the guard alone reads both as
// free (roleKeepGuards.idle, in the tests).
//
// Its asynchronous handovers, the sweep's among them, are counted from the moment run admits one
// until it returns (run, end, await). Admission and the count are one step under one mutex
// (inflight.TryGo), so no new handover is admitted after end returns. Every earlier admission is
// already counted and is joined even if its goroutine starts later. A start that run refuses has
// acquired something its caller releases (startHandover's per-role count, sweepKeptRoleLanes'
// guard and slot). run hands each handover the set's own context (handovers), which end cancels:
// every handover startHandover starts runs under it. A sweep's handover leaves that context unused
// and runs under the sweep's loop context, which the stop cancels with the receive term
// (durableReceiver.Stop). The stop then joins the admitted handovers before draining the clients
// they use for cursors, forwards and dead letters.
type roleKeepGuards struct {
	guards    sync.Map
	started   sync.Map
	handovers context.Context
	cancel    context.CancelFunc
	running   inflight
	// awaiting, nil outside tests, runs immediately before await waits.
	awaiting func()
}

func newRoleKeepGuards() *roleKeepGuards {
	handovers, cancel := context.WithCancel(context.Background())
	return &roleKeepGuards{handovers: handovers, cancel: cancel}
}

// begin counts one handover of role as started, and returns role's count, which startHandover
// lowers by one as the handover's goroutine returns, or at once when run refuses the start. The
// count is made on the first handover of that role, as guard makes the guard: a load first, so a
// role already seen allocates nothing. A config built with no guards counts nothing, and begin
// returns nil.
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

// run admits and counts a handover unless end closed admission, and reports whether it admitted
// one. A caller whose start is refused releases what it acquired for the handover. A config
// without guards runs an untracked handover, as begin does for its per-role count.
func (g *roleKeepGuards) run(handover func(context.Context)) bool {
	if g == nil {
		go handover(context.Background())
		return true
	}
	return g.running.TryGo(func() { handover(g.handovers) })
}

// end closes admission, so no new handover is admitted after it returns, and cancels the context
// run hands each handover, which every handover startHandover started runs under. end does not
// cancel a sweep's handover: that runs under the sweep's loop context, which the receive stop
// cancels (durableReceiver.Stop). Every admitted handover is already counted for await, even if
// its goroutine starts later.
func (g *roleKeepGuards) end() {
	if g != nil {
		g.running.CloseAdmission()
		g.cancel()
	}
}

// await waits within ctx for tracked handovers to return.
func (g *roleKeepGuards) await(ctx context.Context) bool {
	if g == nil {
		return true
	}
	if g.awaiting != nil {
		g.awaiting()
	}
	return g.running.wait(ctx)
}

// guard is role's own guard, made on the first handover of that role: a channel of one, which the
// handover running on this listener holds a token in.
func (g *roleKeepGuards) guard(role string) chan struct{} {
	if guard, ok := g.guards.Load(role); ok {
		return guard.(chan struct{})
	}
	guard, _ := g.guards.LoadOrStore(role, make(chan struct{}, 1))
	return guard.(chan struct{})
}

// hold takes role's guard for the whole of one handover and returns the release of it, or reports
// false when ctx ended before the guard was free. It waits for the handover of that role running
// on this listener, which is what every start that runs a handover in a goroutine of its own does
// (startHandover) - the claim route's, a registration's and a keep's: the handover ahead of
// them drains the lane, so the one behind it opens on a lane with nothing left and ends on its two
// stream reads, with no holder resolved at all. The wait ends with ctx - the handover's own
// window (roleKeepHandoverWindow) - because a handover whose window has run out walks nothing
// whatever it finds: waiting past it would queue one goroutine per keep behind a handover that is
// spending that window on a bus which is not answering.
func (g *roleKeepGuards) hold(ctx context.Context, role string) (func(), bool) {
	guard := g.guard(role)
	select {
	case guard <- struct{}{}:
		return func() { <-guard }, true
	case <-ctx.Done():
		return nil, false
	}
}

// tryHold is hold for a caller that will not wait: it reports false when a handover of role is
// already running on this listener. It is the sweep's test (sweepKeptRoleLanes), which leaves a
// lane that is being handed over to the handover holding it rather than starting a second one or
// blocking its own pass behind it.
func (g *roleKeepGuards) tryHold(role string) (func(), bool) {
	guard := g.guard(role)
	select {
	case guard <- struct{}{}:
		return func() { <-guard }, true
	default:
		return nil, false
	}
}

// keptRoleGuard is the role's guard (roleKeepGuards) as one handover holds it: release gives back
// the hold it has while held is true, and take takes the guard again, the way its caller first
// took it (roleKeepGuards.hold, or roleKeepGuards.tryHold for the sweep's). A handover lets the
// guard go across each wait for the main client's connection (awaitReconnect), so another handover
// of the role, or the sweep, takes it while the connection is down, and none of its locked scopes
// waits for a reconnect's handshake. A report of its walks' that publishes, which waits for that
// connection within the publish's own bound, runs off the guard (owe), and the handover waits for
// it only with the guard let go (letGo, awaitReconnect).
type keptRoleGuard struct {
	release func()
	take    func(ctx context.Context) (func(), bool)
	held    bool
	// reported closes once every report owed so far has run (owe), nil while none is owed. Only
	// the handover's own goroutine reads or writes it.
	reported chan struct{}
}

// letGo gives the guard back where the handover holds it, and then waits for the reports it owes
// (awaitReports): a handover that ends, or that waits for the connection, has every report its
// walks owed run by then.
func (g *keptRoleGuard) letGo() {
	if g.held {
		g.held = false
		g.release()
	}
	g.awaitReports()
}

// owe runs report, a report of a copy a walk ended that publishes (keptCopyVerdict.publishes), in
// a goroutine of its own once every report owed before it has run, so the reports keep the order
// of their copies and the walk goes on under the guard while the publish waits for the main
// client's connection.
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

// awaitReports waits for every report owed so far (owe) to have run.
func (g *keptRoleGuard) awaitReports() {
	if g.reported != nil {
		<-g.reported
		g.reported = nil
	}
}

// retake takes the guard again (take) and reports whether the handover holds it.
func (g *keptRoleGuard) retake(ctx context.Context) bool {
	if release, taken := g.take(ctx); taken {
		g.release, g.held = release, true
	}
	return g.held
}

// awaitReconnect is what a handover does with err, a call it made under the guard that answered
// the loss of the main client's connection (bus.ErrRequestLostWithConnection): it lets the guard
// go, waits for that connection within ctx (bus.Reconnected), sends again a cursor write the call
// left unsent (unsentCursorWrite), settles a cursor write the call or that send left unsettled
// (settleConfirm), waits for the reports that settling owed (awaitReports), and takes the guard
// again. The write is sent before the guard is taken again: the claim it gives up or confirms
// holds the lane against every walk until it lands, the walks of a handover that took the guard
// meanwhile and holds it now among them, and a sweep's handover whose guard was taken so does not
// take it again at all. Where the bus refuses that send unsent too, or its read back answers the
// loss, it waits again. It reports whether the connection is back with the guard taken again, so
// the caller makes the call again. A handover goes on only while it holds the guard (held): one
// whose wait found no connection, its client stopped or its dial of a replacement failed, goes on
// as after any failed call, with an unsent write not sent; one whose ctx ended, or a sweep's whose
// guard another handover of the role took meanwhile, which hands the lanes over in its place, does
// not take the guard again and ends.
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

// roleKeepable reports whether a resolution that found no live holder for a role is one the
// listener keeps a copy for: a role nobody claims, and a claim whose holder is not live
// (roles.Lapsed: unresponsive, or gone), on the publish route and the role lane alike. No
// resolution releases a lapsed claim (dispatch://INFRA-392), and the copy kept for it still
// reaches a live holder: a released Legion session claims its role again when it comes back, and
// the role route starts a handover of the lane for a claim it grants, after the role's takeover
// passes (runTakenRoleDrain); a holder
// that answers again with its claim still standing registers and claims nothing, and the
// registration that makes it live again starts a handover of each role whose claim record its
// renewal read for the session, renewed or not, so a session a new process resumed is handed its
// copies too (subscribeHandler); that process can claim its role before it registers, and the
// role route starts a handover of every role held by a claimant it read not live before its
// refresh, whatever its answer to the claim (roleSetHandler); the role claim reaper frees a claim
// whose session is gone, so the role's next claim starts one; and the sweep hands the lane over to
// a holder that reads live again (sweepKeptRoleLanes). No walk forwards a copy past its keep
// window (keptCopyWindow): a copy no live holder took in that window is dropped, and its
// sender is sent a dead letter or Dispatch receives an expiry notice (judgeKeptRoleCopy).
// The publish route's 202 names the lapsed holder and its state (roleSend.kept), so its sender
// still learns what the 404 holder_lapsed told it.
//
// The rule is roleKeptReason's, which also names the reason the role lane keeps under; this is its
// answer for a caller that names no reason: the publish route, whose 202 names the resolution's
// own state (roleSend.noHolder, roleSend.kept), and the sweep (handOverSweptRole).
func roleKeepable(result roles.Resolution) bool {
	_, keepable := roleKeptReason(result)
	return keepable
}

// roleKeptReason is the reason the role lane keeps a message under for result, a resolution that
// found no live holder for the role, and whether the listener keeps for it at all (roleKeepable):
// roleKeptUnclaimed for a role nobody claims, roleKeptLapsed for a claim whose holder is not live,
// and false for every other state, so a state the listener does not keep for never becomes a
// reason. It is the one conversion of a resolution's state to a roleKeepReason
// (resolveCoreRoleHolder).
func roleKeptReason(result roles.Resolution) (roleKeepReason, bool) {
	switch result.State {
	case roles.Unclaimed:
		return roleKeptUnclaimed, true
	case roles.Lapsed:
		return roleKeptLapsed, true
	}
	return "", false
}

// keptRoleCopy is what a keep left on a role's kept lane for a message (keepRoleMessage): the
// copy the stream holds for it, which is the one the keep's answer and lines name.
type keptRoleCopy struct {
	// item is the envelope the stream holds: the one this keep stored, or, for a repeat of a
	// dedupe key whose copy is still on the lane inside its window, that earlier copy's own,
	// with its own event id.
	item contracts.Envelope
	// until is when the copy's keep window ends, in milliseconds since the epoch:
	// keptCopyDeadline of the stored copy, the end at which the walk drops it (keptCopyExpired).
	until int64
	// sequence is the copy's stream sequence on the role's kept subject.
	sequence uint64
	// repeat is whether the keep stored nothing new because the lane already held this
	// message's copy inside its keep window (storeKeptRoleCopy), which the publish route's
	// sender limit charges nothing for (roleSend.kept). A copy the keep's own earlier send stored is
	// no repeat.
	repeat bool
}

// keptRolePublish is the stored publish a keep makes (storeKeptRoleCopy):
// bus.Client.PublishStoredAckKeptFor in the listener, and a function of the test's own where
// a test stands in for an answer of the stream's. A zero keep stores neither keep header.
type keptRolePublish func(ctx context.Context, subject string, item contracts.Envelope, msgID string, keep bus.Keep) (bus.StoredAck, error)

// keepRoleMessage stores item on the lane of role and keep.For, the copy the role's next live holder
// is handed (drainKeptRole), within roleKeepPublishWindow, and returns what the lane holds for it, or the
// keep's failure (storeKeptRoleCopy), which a caller answering a sender reads: a keep whose publish
// went unacknowledged may have stored the copy (bus.ErrUnacknowledged). A keep that failed is
// logged here, the one failure line both give-up paths write (the publish route's noHolder and the
// role lane's keepRoleLaneMessage), so neither carries a copy of it.
func keepRoleMessage(cfg listenerDeliveryHandlerConfig, role string, item contracts.Envelope, keep bus.Keep) (keptRoleCopy, error) {
	ctx, cancel := clock.WithShownTimeout(cfg.clk(), context.Background(), roleKeepPublishWindow)
	defer cancel()
	kept, err := storeKeptRoleCopy(ctx, cfg, role, item, cfg.keepPublish, keep)
	if err != nil {
		cfg.logger.Error(roleKeepFailedLine,
			slog.String("role", role),
			slog.String("event_id", item.EventID),
			slog.String("error", err.Error()))
		return keptRoleCopy{}, err
	}
	return kept, nil
}

// storeKeptRoleCopy is the keep itself, within ctx, through publish.
// The role and keep time choose the lane, but the message ID is the same across the role's lanes.
//
// It publishes under bus.KeptMsgID, the one id every listener that keeps this message writes it
// under: each takes the same raw role publish on its own role-lane subscription, so several may
// find the role undeliverable and keep it, and the stream's duplicate window collapses their
// copies into the single stored one; Dispatch's outbox keeps under that id too. The envelope is
// stored as it is, so its topic stays the role topic it was published on and the next holder is
// handed the message as its sender sent it, but for holder_epoch, which no copy on a kept lane
// carries: the copy is no forward, and the walk that forwards it writes the holder epoch of the
// claim that walk reads (roleForward.forwarded). This is the keep of the publish route's role
// send, of the role lane and of a role-marked send whose role moved (keepRoleSend).
//
// The stream remembers a message id for 72 hours, longer than any copy's keep window, so a
// duplicate is read before it is answered (heldKeptRoleCopy). A copy still on one of the role's
// lanes and inside its own window is the answer, and nothing new is stored. A copy that has ended is
// followed by a new one, under bus.KeptMsgID + ":after:" + that copy's sequence, whose own duplicate is judged the same way, for
// as many links as it takes: every listener makes the same chain, because each link is named by
// the sequence the stream gave. A clustered stream's refusal of an id still in process under
// another publish (bus.ErrDuplicateInProcess) is published again until the answer names the copy
// that publish stored (publishPastInProcess). A publish whose answer the connection's loss took
// may have stored the copy. The bus sends it again under the same id once the connection is back
// and marks the answer Resent (PublishStoredAck), except under the role's guard (bus.WithLockHeld)
// or when that second send is lost too; then the keep publishes it again under the same id once the
// connection is back, within ctx (bus.Reconnected). Either way it reads back the copy a duplicate
// names. Every other failure, of a publish or a read, and a chain that runs out of ctx, is a keep
// that failed.
//
// A duplicate is a repeat unless an unanswered send under the same id may have stored the copy
// (bus.ErrUnacknowledged, or a Resent answer: the bus's second send or publishPastInProcess's) and
// the copy carries this keep's event id. A different event id belongs to another send, which made
// this keep's send a duplicate.
//
// A new copy's keep window counts from its store time, read back at its acknowledged sequence,
// which is what the walk measures its age against. A read that fails counts it from the
// listener's clock just before the publish, logged at debug: the store time is no earlier than
// that, so the answer never promises more than the walk keeps.
func storeKeptRoleCopy(ctx context.Context, cfg listenerDeliveryHandlerConfig, role string, item contracts.Envelope, publish keptRolePublish, keep bus.Keep) (keptRoleCopy, error) {
	item.HolderEpoch = nil
	subject := (keptLane{role: role, keepFor: keep.For}).subject()
	first := bus.KeptMsgID(bus.MsgIDKey(item).String(), role)
	msgID := first
	// ownSend records whether an unanswered send under msgID may have stored this keep's copy,
	// so a later failure still says maybe stored and a duplicate is read back as possibly its own.
	ownSend := false
	fail := func(err error) (keptRoleCopy, error) {
		if ownSend && !mayHaveStored(err) {
			err = fmt.Errorf("%w: %w", bus.ErrUnacknowledged, err)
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
		held, inside, err := heldKeptRoleCopy(ctx, cfg, role, ack.Sequence)
		if err != nil {
			return fail(fmt.Errorf("keep the role %s message under %s: %w", role, msgID, err))
		}
		if inside {
			held.repeat = !ownSend || held.item.EventID != item.EventID
			return held, nil
		}
		msgID = first + ":after:" + strconv.FormatUint(ack.Sequence, 10)
	}
}

// keptRoleCopyUntil is when the keep window of the copy a keep has just stored at seq on one of
// role's lanes ends (keptCopyDeadline): its store time, read back at that sequence, plus its keep
// window. A read that fails to find that copy counts the window from published, the listener's
// clock just before the publish, which is no later than the store time.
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

// heldKeptRoleCopy judges the copy the stream holds at seq on one of role's kept lanes, which a
// keep's publish was answered a duplicate of, and returns it when it is still on its lane and inside its
// keep window: its sequence is past the lane cursor's Kept, and its window has not ended by the
// listener's clock (cfg.now) against its store time (keptCopyExpired), the walk's own test of a
// copy it may still forward (judgeKeptRoleCopy). A copy a walk has claimed is judged by the same
// two tests.
// Every other copy has ended and reports false: one past its window, one the cursor has moved past,
// one the stream no longer holds at seq (the read answers another sequence, or none), and one whose
// role no read can tell (readRoleFrame), which the walk ends. A copy is read field by field, as the
// walk reads it (roleFrame.envelope), so a copy the walk forwards is held here too, an expects_reply
// word this build does not know among it. A read that did not answer is its error.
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
	frame, err := readRoleFrame(stored.Data)
	if err != nil {
		return keptRoleCopy{}, false, nil
	}
	item := frame.envelope()
	cursor, err := cfg.client.ReadKeptRoleCursorAt(ctx, role, lane.cursorSubject())
	if err != nil {
		return keptRoleCopy{}, false, err
	}
	if seq <= cursor.Cursor.Kept {
		return keptRoleCopy{}, false, nil
	}
	return keptRoleCopy{item: item, until: keptCopyDeadline(stored).UnixMilli(), sequence: seq}, true, nil
}

// readKeptRoleAt reads exactly seq under the kept prefix. It reports no message when the
// sequence does not hold a copy on one of role's lanes, including when retention removed it.
func readKeptRoleAt(ctx context.Context, client *bus.Client, role string, seq uint64) (bus.StoredMessage, keptLane, error) {
	if seq == 0 {
		return bus.StoredMessage{}, keptLane{}, nats.ErrMsgNotFound
	}
	stored, err := client.NextStoredMessage(ctx, bus.KeptTopicPrefix+">", seq)
	if err != nil {
		return bus.StoredMessage{}, keptLane{}, err
	}
	lane, ok := keptLaneOf(stored.Subject)
	if stored.Sequence != seq || !ok || lane.role != role {
		return bus.StoredMessage{}, keptLane{}, nats.ErrMsgNotFound
	}
	return stored, lane, nil
}

// keepForNextHolder keeps item for role's next live holder and hands the role's lanes to whoever
// holds the role now (runKeptRoleDrain), and returns what it kept and whether it kept anything
// (keepRoleMessage). It is the one keep both give-up paths take - the publish route's
// (roleSend.noHolder) and the role lane's (keepRoleLaneMessage) - so no give-up path can store a
// copy without offering it to the role's current holder: a holder whose claim landed, or who
// answered again, while the keep's caller was resolving the holder it did not find. The handover
// resolves that holder itself and, when the role has no live holder, walks each lane with no
// holder and stops at the first copy inside its window on that lane.
//
// One message is not kept at all, and leaves its caller's give-up exactly as it was before the
// kept lane: one whose role no claim can be keyed by (roles.ValidClaimKey: a role token of the
// pattern POST /v1/roles/set accepts, under the project a free-form role's key names), which both
// give-up paths must agree on, and Dispatch's outbox with them (keptOrSkipped,
// internal/dispatch/outbox/role.go), since a copy kept under such a token waits for a claim that
// cannot be made and expires unread.
//
// A sender that keeps a queue of its own and redelivers from it - the Legion daemon's notice
// queue - opts out on the publish route's own request field instead (keep false, read by
// roleSend.noHolder), which is the one give-up a sender can address: nothing publishes a raw role
// message it would redeliver, so the role lane always keeps.
//
// An edge listener keeps nothing (cfg.edge) and answers errEdgeKeepsNothing: its grant publishes
// no kept role lane (natsgrant.Edge), so its give-up is the one a keep that kept nothing leaves,
// the publish route's 404 with its refusal's exception.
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

// keepsNothing is why keepForNextHolder keeps nothing for role at this listener, decided before
// anything is read or sent: errRoleNotKeepable for a role no claim can be keyed by, and
// errEdgeKeepsNothing at an edge listener. It is nil where keepForNextHolder publishes the keep.
func keepsNothing(cfg listenerDeliveryHandlerConfig, role string) error {
	if !roles.ValidClaimKey(role) {
		return errRoleNotKeepable
	}
	if cfg.edge != nil {
		return errEdgeKeepsNothing
	}
	return nil
}

// keptLaneRefusal is the refusal that keepForNextHolder's publish of a copy for role would meet
// before anything is sent: bus.Client.UndeployedRefusal of the lane of role and keepFor, the
// judgement bus.Client.PublishStoredAck refuses by. It is an error
// wrapping bus.ErrSubjectNotDeployed while the deployed stream does not capture that lane, as
// during a hub move's quiesce, once a read of the stream's subjects that started after this call
// agrees with the subjects the listener's client holds, which it waits within ctx for; it is nil
// otherwise, also where that read cannot be made and for a keep that publishes nothing
// (keepsNothing). The two give-up paths that answer a sender, the publish route's
// (roleSend.noHolder) and a role-marked send's (handOffOrKeepRoleSend), ask it with their
// request's ctx before they report the role's wake, and answer a refusal with the not-sent 503
// recorded subject_not_deployed (requestRecord.refuseBusUnavailable), with no wake reported and no
// charge to the sender. A narrowing the stream takes after this question and before the keep's
// publish is refused by the publish itself, on a read of its own, which each give-up answers with
// the same 503 and no charge, though its wake has gone out. A narrowing no read made for the
// request confirms - the subjects the client holds still capture the lane, or the read cannot be
// made - refuses nothing. While the listener holds its NATS connection, or gets it back within
// the keep's window (roleKeepPublishWindow), the keep's publish then goes through JetStream, where
// no stream answers it (keepUnanswered): each give-up answers that with the 503 with
// Retry-After: 1 that says the message bus did not answer, since only such a read may say that no
// subject captures the lane, and with no charge either, its wake included. With no connection for
// the whole of that window, the keep's publish waits for a reconnect and fails having sent
// nothing, as every keep made while NATS is down does: the publish route answers it with the 404
// unclaimed or holder_lapsed and raises its refusal exception (roleSend.noHolder,
// publishRefusalException), a role-marked send answers it with the bus-unavailable 503 with
// Retry-After: 1 (keepRoleSend), and on both the wake costs the sender one. On the publish route
// a send whose earlier forward failed with no refusal costs one whatever its keep meets, since
// that forward may have stored the message (sendToRole).
func keptLaneRefusal(ctx context.Context, cfg listenerDeliveryHandlerConfig, role string, keepFor time.Duration) error {
	if keepsNothing(cfg, role) != nil {
		return nil
	}
	return cfg.client.UndeployedRefusal(ctx, (keptLane{role: role, keepFor: keepFor}).subject())
}

// keepUnanswered reports whether a keep that failed with err (keepForNextHolder) stored nothing
// because no JetStream answered its publish (nats.ErrNoStreamResponse, nats.go's answer to a
// JetStream publish no stream takes, whose request drew the no-responders status): the deployed
// stream does not capture the role's kept lane, no read of its subjects made for the keep
// confirmed that (keptLaneRefusal), and the listener held its NATS connection, or got it back,
// within the keep's window (roleKeepPublishWindow), so the publish went through JetStream
// (bus.Client.PublishStoredAckKeptFor). No send went out unanswered (mayHaveStored) and no earlier
// publish under its message id was in process (earlierAttemptInProcess), so the lane holds nothing
// of it. A keep with no connection for the whole window fails while waiting for a reconnect,
// which this does not report. The two give-up paths that answer a sender, the publish route's
// (roleSend.noHolder) and
// a role-marked send's (keepRoleSend), answer it with the bus-unavailable 503 with Retry-After: 1
// (requestRecord.refuseBusUnavailable) and forgive the wake reported before it
// (senderCharge.keepFailed), which leaves standing the mark of an earlier forward of the same
// send that may have stored the message (sendToRole).
func keepUnanswered(err error) bool {
	return errors.Is(err, nats.ErrNoStreamResponse) && !mayHaveStored(err) && !earlierAttemptInProcess(err)
}

// errRoleNotKeepable is keepForNextHolder's answer for a role no claim can be keyed by
// (roles.ValidClaimKey), which it keeps nothing for.
var errRoleNotKeepable = errors.New("no claim can be keyed by this role, so nothing is kept for it")

// errEdgeKeepsNothing is keepForNextHolder's answer at an edge listener, which keeps nothing: its
// grant publishes no kept role lane (natsgrant.Edge).
var errEdgeKeepsNothing = errors.New("an edge listener keeps no role message: its grant publishes no kept role lane")

// keepRoleLaneMessage keeps the role lane's copy of a message it found no live holder for, or
// whose holder it could not read, and reports whether it was kept. reason is why, as the lane's
// kept line names it: roleKeptUnclaimed for a role nobody claims, roleKeptLapsed for a claim whose
// holder is not live, and roleClaimUnread for a claim read that did not answer. holder is the
// session the claim names, which the kept line names as its session_id: the lapsed holder, and
// empty for the other two, since an unclaimed role has none and a read that failed found none.
// Kept, it writes the lane's line, which names the copy the lane holds, its stream sequence and
// when its keep window ends (keptRoleCopy), counts the delivery under roleKeptDeliveryStatus and
// publishes no delivery exception: the message is not lost, and the handover the keep starts
// forwards it once a resolution finds the role's holder live (keepForNextHolder). A keep that kept
// nothing is reported false, and the caller's own give-up, its exception, its metric and its line,
// stands exactly as it was.
func keepRoleLaneMessage(cfg listenerDeliveryHandlerConfig, role string, item contracts.Envelope, reason roleKeepReason, holder string) bool {
	kept, err := keepForNextHolder(cfg, role, item, bus.Keep{})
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

// runKeptRoleDrain hands role's kept lanes over to whoever holds the role, under a context of its
// own (roleKeepHandoverWindow), and logs a handover that failed. It is what the starts of a
// handover run in a goroutine of their own (startHandover) - the claim route's for each role of a
// claimant its refresh makes live again, those of its token's projects alone at the edge
// (roleSetHandler; the claimed role's own, when the claim lands, runs runTakenRoleDrain, which runs
// the role's takeover passes first), the registration's that makes a holder live again
// (subscribeHandler), the keep's (keepForNextHolder), the session relay's once it copied a frame of
// a role whose claim names another session, or none (sessionRelays.takeOverFrame), and a takeover
// pass's for each other role it copied a message of (runTakeoverPass) - since no route's answer,
// keep's caller, relay or pass waits for a stream read or a forward. The sweep starts its handovers
// itself, under the guard it already took (sweepKeptRoleLanes). A copy's age is measured by the
// listener's clock (cfg.now). ctx is the context the listener's stop ends, with the handover's
// own window running within it.
func runKeptRoleDrain(ctx context.Context, cfg listenerDeliveryHandlerConfig, role string) {
	ctx, cancel := clock.WithShownTimeout(cfg.clk(), ctx, roleKeepHandoverWindow)
	defer cancel()
	reportKeptRoleDrain(cfg, role, drainKeptRole(ctx, cfg, role, cfg.now))
}

// startHandover runs run, runKeptRoleDrain or runTakenRoleDrain, for role in a goroutine of its
// own, under the context the listener's stop ends and counted for its join (roleKeepGuards.run).
// The per-role count (roleKeepGuards.begin) starts before that goroutine exists and ends when it
// returns. A start the stop refuses (roleKeepGuards.run reports false) runs nothing and ends its
// count at once, so a refused start leaves the role idle. Every asynchronous handover start but
// the sweep's (sweepKeptRoleLanes) goes through here.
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

// reportKeptRoleDrain logs a handover that failed: the one line every start of a handover writes,
// the claim route's (runTakenRoleDrain for the role any claim that lands took, and runKeptRoleDrain
// for each role the role claim copy names for a claimant its refresh makes live again, those of its
// token's projects alone at the edge (edgeScope.roles), but that role when its claim lands), the
// registration's, the keep's, the session relay's (sessionRelays.takeOverFrame) and a takeover
// pass's (runTakeoverPass), each runKeptRoleDrain, and the sweep's (sweepKeptRoleLanes).
//
// err is the handover's error (keptRoleDrainError). Where the listener's shutdown ended the
// handover, a lane's failure that its NATS connection caused (unanswered), that left no copy
// unconfirmed and that the grant did not refuse (bus.ErrPublishDenied, which a reconnect error
// can join) is no fault: nothing of it was lost, and the lane is left to the next listener's
// claim and to the sweep, the hand-over a deploy relies on. So each such failure is logged once at
// WARN, and the others at ERROR, in one line that says whether a walk it reports left a copy
// unconfirmed, whether the handover's window ended it, and whether it holds a failure of the
// discovery of the role's keep-time lanes. An error of any other type is one failure at ERROR, of
// which nothing more is known.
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

// roleKeepDrainEnd is what ended one walk of a role's kept lane (walkKeptRole), which decides
// whether the handover walks it again and after how long (the switch in keptLaneHandover.pass).
type roleKeepDrainEnd int

const (
	// roleKeepLaneDrained: every copy the lane held was forwarded or ended. The handover is
	// finished.
	roleKeepLaneDrained roleKeepDrainEnd = iota
	// roleKeepWorkLeft: the walk's own bounds ended it (roleKeepDrainMax forwards, or
	// roleKeepScanMax copies read), with copies behind them.
	roleKeepWorkLeft
	// roleKeepLaneBusy: another listener's walk has the lane - its claim of a copy is younger
	// than bus.KeptRoleClaimWindow, or it took the cursor from under this one.
	roleKeepLaneBusy
	// roleKeepHolderMoved: the role's holder is no longer the session this walk forwards to.
	roleKeepHolderMoved
	// roleKeepCopyWaits: a walk with no live holder reached a copy still inside its keep window, which
	// waits on the lane for the role's next live holder. The handover of that lane is finished, as a
	// drained lane's is, unless the resolution behind that walk did not answer (keptLaneHandover.pass).
	roleKeepCopyWaits
	// roleKeepDrainFailed: a read, a cursor write, a forward or a dead letter's publish failed,
	// and the walk returned the error with it.
	roleKeepDrainFailed
)

// roleKeepDrainResult is what one walk of a role's kept lane did: what ended it, how many copies
// it forwarded, and how many it ended without forwarding - one past its keep window, with a dead
// letter or with none, one no read can decode, one beforeForward refused. Either number above zero
// is the progress the handover's bound on walks that made none counts (roleKeepDrainIdleRounds),
// because both leave the copies behind them nearer the role's holder.
type roleKeepDrainResult struct {
	end       roleKeepDrainEnd
	forwarded int
	ended     int
	// waiting is the stream sequence of the copy a walk with no live holder stopped at
	// (roleKeepCopyWaits), 0 for every other end: the first copy of the lane still inside its
	// window, from which the sweep reads for a copy that wakes the role (raiseKeptRoleWake).
	waiting uint64
	// unconfirmed is a copy this walk forwarded, or sent the dead letter of, and could not confirm
	// (roleKeepLaneCursor.confirm), or whose failed forward it released still named as one that may
	// have reached the holder (roleKeepLaneCursor.release's forwardUnconfirmed). The next walk
	// sends the dead letter of it again, or forwards it again where the delivery ledger holds no
	// record of this walk's forward (walkKeptRole), so this walk's failure stands until a later
	// walk sets the lane's result, and is reported at ERROR however the handover ended
	// (keptLaneHandover.pass, reportKeptRoleDrain).
	unconfirmed bool
}

// roleKeepDrainBackoff is the pause a handover waits after a failure it retries, a walk's or a
// read's (handOverKeptRole): roleKeepDrainRetryPause for the first of a run, doubling to
// roleKeepDrainRetryCap, where last is the pause this handover waited before the failure it has
// just met and 0 is a handover that has not failed yet or has made progress since. A run of
// failures costs the bus less the longer it lasts, and ends with roleKeepHandoverWindow.
func roleKeepDrainBackoff(last time.Duration) time.Duration {
	if last <= 0 {
		return roleKeepDrainRetryPause
	}
	return min(2*last, roleKeepDrainRetryCap)
}

// drainKeptRole hands role's kept lanes to the session that holds the role. It is the whole of a
// handover under role's own guard, and runKeptRoleDrain is the goroutine its starts run it in (the
// claim route's, for each role the role claim copy names for a claimant its refresh makes live
// again, those of its token's projects alone at the edge, but the role its claim took when that
// claim lands; the registration route's; the keep's; the session relay's; and a takeover pass's);
// tests call it directly for one role. runTakenRoleDrain, the claim route's start for the role a
// claim that lands took, does not call it: it takes the role's guard itself, runs the role's
// takeover passes (passRecords, runTakeoverPasses) and then handOverKeptRole under it. The sweep
// reads each lane's outcome (keptRoleHandover); no caller of this function reads it.
//
// The guard is held for the handover rather than for each of its walks, so two handovers of one
// role inside this listener run one after the other and the sweep can tell that a role's lanes are
// being handed over here already without waiting for them (roleKeepGuards.tryHold). A handover
// whose context ended while it waited gives that wait up and walks nothing (roleKeepGuards.hold).
//
// The guard is let go across every wait for the main client's connection (keptRoleGuard,
// awaitReconnect). The handover's context-taking calls on that client, its forwards among them,
// carry the guard mark (bus.WithLockHeld, handOverKeptRole), so a call made while the connection
// is down sends nothing and answers the loss at once; the handover then lets the guard go, so
// another handover or the sweep can take it during the wait, and once the connection is back takes
// it again and goes on as after any failed call, within the same window. A report of a walk's that
// publishes runs off the guard (keptRoleGuard.owe), and the handover waits for it with the guard
// let go.
//
// An edge listener hands no lane over (cfg.edge): a handover writes the lane's drain cursor, which
// its grant may not publish (natsgrant.Edge). The shared listeners' sweeps hand the lane of a role
// held at the edge to its holder's agent subject (startKeptRoleSweep), as they hand every lane.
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

// keptLaneHead is the opening read of a role's kept lane: what the stream holds on it, where the
// role's drain cursor stands, and whether there is anything left for a walk to do
// (readKeptLaneHead).
type keptLaneHead struct {
	// last is the stream sequence of the newest copy on the lane, 0 when the stream holds none.
	last uint64
	// cursorSeq is the stream sequence of the cursor message itself, which the walk's next
	// compare-and-swap write of the cursor must name (roleKeepLaneCursor.write); 0 for a lane
	// whose cursor has never been written.
	cursorSeq uint64
	// cursor is the drain cursor's body, its zero value for a lane that has never been drained.
	cursor bus.KeptRoleCursor
	// written is the time the stream stored the cursor, which is how old the claim it carries
	// is; the zero time when there is no cursor.
	written time.Time
	// left reports copies the cursor has not reached: the one test of whether a walk of this
	// lane has anything to do.
	left bool
}

// readKeptLaneHead reads the lane and its drain cursor: the one pair of reads a pass of
// the handover makes of that lane, which answers "anything left on it?" and carries the cursor
// to the walk the pass starts (keptLaneHandover.pass, walkKeptRole), and the pair the sweep makes to
// decide whether a lane is worth a handover at all and where its next walk of the kept copies
// starts (sweepKeptRoleLanes, laneHasCopiesLeft).
//
// The lane is read first, and a lane with no copies ends here, on one stream read rather than
// two (nats.ErrMsgNotFound): the cursor says nothing a lane with no message can act on. A lane
// the cursor has already been advanced past ends on the second read, as a cursor-first read
// would. A lane that has never been drained holds no cursor, and comes back the zero keptLaneHead
// its fields describe.
//
// The cursor is read through bus.Client.ReadKeptRoleCursorAt, which Dispatch's outbox uses through
// ReadKeptRoleCursor for the default lane (internal/dispatch/outbox/role.go, keptCopyLeadsTheLane),
// so the two writers decode one body one way and neither carries a second copy of it.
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
		left:      stored.Cursor.Kept < last.Sequence,
	}, nil
}

// walkKeptRole is one walk of kept's lane for holder, the role's live holder, or with no holder
// when holder is empty: the walk a pass makes when its resolution found no live holder or
// did not answer (keptLaneHandover.pass). It walks the copies stored after the cursor of head, the
// lane-head read the pass that started it made (keptLaneHandover.pass, readKeptLaneHead) - at most the
// configuration's scan bound of them (keptScanBound, roleKeepScanMax unless a test sets one), and
// until its drain bound (keptDrainBound, roleKeepDrainMax) have been forwarded - judges each one
// (judgeKeptRoleCopy), and reports what ended it and how far it moved the lane's cursor, so the
// handover around it knows whether the lane has copies left and whether this walk brought them
// nearer (keptLaneHandover.pass).
//
// A copy still inside its keep window that beforeForward allows is forwarded to the holder's agent
// subject exactly as a live role send forwards it (roleForwardDedupePrefix,
// contracts.LegacyAgentSubject, the old form every producer writes until slice C4). A copy whose
// keep window ended is dropped, and so is one whose delivery mode the holder does not take; either
// is sent to its sender as a dead letter or to Dispatch as an expiry notice where it is owed one. A copy no read can decode, and one
// beforeForward refuses as an echo or a repeat, is passed over. A walk with no holder forwards
// nothing: it ends what needs no holder to end and stops at the first copy it cannot end, which is
// inside its keep window and waits for the role's next live holder (roleKeepCopyWaits). No walk
// forwards a copy whose keep window ended.
//
// It bounds itself at roleKeepDrainWindow, taken when the walk starts rather than when the
// handover around it was: the handover holds the role's guard, so no part of a walk's window is
// spent waiting for the walks of another handover of the same role, which would leave a claim of
// a copy behind for bus.KeptRoleClaimWindow by failing mid-walk.
//
// Every step the walk takes with a copy it writes the role's cursor for, under the
// compare-and-swap of the cursor's own last sequence (roleKeepLaneCursor.write), and that write is
// what decides which walk owns the copy: the loser of it stops, where a cursor written once at
// the end of the walk let two listeners forward everything they read.
//
// A copy the walk sends nothing for - one no read can decode, one past its keep window that is owed
// no dead letter, one beforeForward refuses that is owed none - is finished in one write, to
// {kept: its sequence, claiming: 0} under an id of its own (roleKeepLaneCursor.end), before its
// line, its counter and its delivery outcome, so a walk that lost that write neither counts nor
// logs a copy another walk reports; it is why a copy past the window is counted expired once
// (envoy_role_kept_expired_total) however many walks read the lane. So is a copy owed a dead
// letter the stream would refuse before its publish (endKeptCopyWithDeadLetter). That one write is
// a compare-and-swap as well, and the copy has no side effect to protect between two writes, so it
// takes no claim.
//
// A copy that will be forwarded takes three: the cursor is written to {kept: unchanged, claiming:
// its sequence}, the copy is forwarded, and the cursor is written to {kept: its sequence,
// claiming: 0}. What the claim buys is that a copy still reaches exactly one holder
// (bus.KeptRoleClaimWindow), and a walk whose own claim the cursor refused stops where it is.
// What the unmoved kept buys is that no copy is lost whatever ends the walk - a process killed,
// a forward that failed, a context that ran out - because the walk starts at kept + 1, so a copy
// claimed and never confirmed is simply the next copy a walk reads: the next one of all, where
// the walk released its claim on its way out (roleKeepLaneCursor.release), and the next one past
// bus.KeptRoleClaimWindow where nothing was left to release it. A walk that ends between its
// forward and its confirm costs the holder no second copy for it: the forward is settled
// delivered in the delivery ledger the machine's pods share before the confirm is written
// (finishRoleForward), and the next walk asks that ledger before it forwards a copy
// (keptRoleForwardAttempt), so it passes this one over. The walk still reports the copy
// unconfirmed (roleKeepDrainResult). Only a copy the ledger holds no delivered record of - a pod
// killed before it settled - is forwarded once more, and the repeat carries the same stable id
// (bus.ForwardMsgID of the forward's dedupe key and the agent subject), so for the same holder
// the stream's duplicate window keeps one stored copy and the holder's own dedupe_key drops the
// second.
//
// A copy owed a dead letter takes three writes the same way (endKeptCopyWithDeadLetter), its
// claim naming why the copy gets one (bus.KeptRoleCursor.DeadLetter). A claim another walk left,
// and that is no longer outstanding, names the first copy after the cursor's kept, the one copy a
// walk claims, and this walk takes it over there (keptCopyClaimOf): a dead letter's claim is sent
// again under the same message id for the reason the claim names - the copy's hour ended, or the
// holder did not take its delivery mode - whatever the copy's age and whoever holds the role, and
// a forward's claim on a copy whose hour ended is owed a dead letter however old the copy is,
// since that forward may have reached the holder before the hour ended. Where a copy under a
// forward's claim is dropped with a dead letter, at the end of its hour or inside it because the
// role's live holder does not take its delivery mode, the dead letter says that the message may
// have reached the session that held the role then. The claim of that dead letter says so as
// well, whichever reason it names (keptRoleDrop.claimReason), so every walk that takes it over
// after this one sends the dead letter that says so too. A walk whose forward failed gives a
// forward's claim up without losing that either: its release names the copy as one whose forward
// may have reached the holder (bus.KeptRoleCursor.ForwardUnconfirmed) where it took over a
// forward's claim or its own forward may have stored the copy, and the next walk reads that as a
// forward's claim (keptCopyClaimOf).
//
// The last write of those three is a confirm (roleKeepLaneCursor.confirm), whether the copy was
// forwarded or ended with a dead letter, and so is the one write that ends a copy this walk
// claimed and then found the holder already took (keptRolePassOver). A confirm the stream stored
// with its answer lost is read back rather than taken for one that failed: a cursor that holds it
// is this walk's, so the walk goes on from it, or, where another walk has gone on from it
// already, ends as one that found the lane busy, the copy reported either way. Only a confirm the
// cursor does not hold leaves the copy to the next walk: a forwarded copy was reported and
// settled in the delivery ledger before its confirm, so that walk forwards it again only where
// the ledger holds no record of it (above), and a copy ended with a dead letter or passed over,
// unreported here, is sent its dead letter again or passed over again.
//
// Before each copy a walk for a holder reads the role's claim record and goes on only while that
// record names the session it forwards to (roleKeepDrainHolds): this walk forwards to the session
// the pass that started it resolved, so without that it would spend its budget on a session that
// no longer holds the role. A record that names another session or nobody leaves the lane to the
// role's next holder, whose copies the next walk forwards, and a read that did not answer ends the
// walk as a failed one, which the handover waits out before it resolves the holder again. A walk
// with no holder reads no record: it forwards to nobody, and what it ends is ended whoever holds
// the role.
//
// A forward's whole answer is the stream's acknowledgement that it stored the copy on the
// holder's agent subject (startRoleForward), which the holder's own session consumer delivers:
// no holder answers the walk, so a forward is acknowledged or it failed, and there is no third
// outcome the walk goes on past. A forward of a copy whose sender asked for receipts sends that
// sender nothing itself: it carries the receipt it owes in its headers (keptCopyReceipt),
// and the relay that sends the frame to the holder's session sends that receipt once the session
// answers the frame done (sessionRelays.settleOwedReceipt): the stream's acknowledgement says the
// frame is on the holder's subject, not that the session read it. It also carries when the
// copy's message was first kept (bus.Keep.Since), so a takeover's copy of the frame ends one
// window after that time. The forward carries ctx's mark of a call made under the role's guard
// (bus.WithLockHeld), as every other call of the walk does, so a forward made while the main
// connection is down sends nothing and answers the loss at once. A duplicate acknowledgement names
// a frame the stream already held under the forward's id, which reaches the holder unless a late
// send withdrew it, so it is settled as the publish route settles its own (forwardPastLateFrame).
// A forward that failed, or a duplicate that could not be settled, ends the walk and is returned,
// with its copy released for the role's next walk and the rest of the lane behind it. A cursor
// write the stream refused because another listener's walk has the lane (bus.ErrCursorMoved) is
// nothing wrong: that listener owns this role's lane now, and this walk stops. A read or a write
// the listener's shutdown cancelled ends the walk with its error all the same, which the handover
// around it is what quiets (keptLaneHandover.pass).
//
// A copy's report that publishes (keptCopyVerdict.publishes), which waits for the main connection
// within the publish's own bound and not under ctx, is handed to owe once the copy's last cursor
// write has landed: the handover's keptRoleGuard.owe runs it off the role's guard.
func walkKeptRole(ctx context.Context, cfg listenerDeliveryHandlerConfig, keptLane keptLane, holder string, entry session.SessionEntry, head keptLaneHead, now func() time.Time, owe func(report func())) (roleKeepDrainResult, error) {
	role := keptLane.role
	// On the machine's clock: the walk stays inside the span the server's clock measures
	// (roleKeepDrainWindow's doc says why).
	ctx, cancel := context.WithTimeout(ctx, roleKeepDrainWindow)
	defer cancel()

	// A copy another walk holds a claim of is that walk's to forward or to send the dead letter
	// of, so this one leaves the lane to it rather than doing it a second time; the claim is
	// judged by the rule both writers of a kept lane judge one by
	// (bus.KeptRoleCursor.ClaimOutstanding), which reads the clock only while a claim is named,
	// so now is asked for once per copy in the walk below and once more only while a claim is
	// named.
	if head.cursor.ClaimOutstanding(head.written, now) {
		cfg.logger.LogEvent(slog.LevelDebug, "listener kept role drain left the lane to the drain holding a claim",
			slog.String("role", role),
			slog.String("session_id", holder),
			slog.Uint64("claiming", head.cursor.Claiming))
		return roleKeepDrainResult{end: roleKeepLaneBusy}, nil
	}

	keptSubject := keptLane.subject()
	lane := &roleKeepLaneCursor{cfg: cfg, role: role, holder: holder, subject: keptLane.cursorSubject(), seq: head.cursorSeq}
	subject := contracts.LegacyAgentSubject(holder)
	// What the role lane judges a forward against is the delivery ledger every pod of the
	// machine shares, which this walk asks for each copy it is about to forward
	// (keptRoleForwardAttempt) rather than beforehand, so beforeForward below reads no record of
	// its own (roleTopicDelivery reads none either).
	result := roleKeepDrainResult{}
	kept := head.cursor.Kept
	endCopy := func(stored bus.StoredMessage, judged keptCopyVerdict) error {
		if judged.step == keptCopyEnd {
			if err := lane.end(ctx, stored.Sequence); err != nil {
				// An end whose read back found the connection down is reported where the
				// handover's caller settles it, once the connection is back (settleConfirm).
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
			kept = stored.Sequence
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
		if ended {
			kept = stored.Sequence
			result.ended++
		}
		if err != nil {
			result.unconfirmed = unconfirmed
		}
		return err
	}
	// holderEpoch is the holder epoch of the claim the last drain hold read (roleKeepDrainHolds),
	// the read that let this walk forward the copy it reads next: that forward carries it.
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
		stored, err := cfg.client.NextStoredMessage(ctx, keptSubject, kept+1)
		if errors.Is(err, nats.ErrMsgNotFound) {
			result.end = roleKeepLaneDrained
			return result, nil
		}
		if err != nil {
			result.end = roleKeepDrainFailed
			return result, fmt.Errorf("read role %s's kept lane after %d: %w", role, kept, err)
		}
		claim := keptCopyClaimOf(head.cursor, stored.Sequence)
		judged := judgeKeptRoleCopy(cfg, role, holder, entry, stored, claim, now)
		if judged.publishes {
			report := judged.report
			judged.report = func() { owe(report) }
		}
		switch judged.step {
		case keptCopyWait:
			result.end, result.waiting = roleKeepCopyWaits, stored.Sequence
			return result, nil
		case keptCopyEnd, keptCopyDeadLetter, keptCopyExpiryNotice:
			if err := endCopy(stored, judged); err != nil {
				result.end, err = roleKeepWriteFailed(err)
				return result, err
			}
			continue
		}
		// Every other copy is keptCopyForward: the holder takes it, in three writes.
		item := judged.item
		if err := lane.write(ctx, bus.KeptRoleCursor{Kept: kept, Claiming: stored.Sequence}); err != nil {
			result.end, err = roleKeepWriteFailed(err)
			return result, err
		}
		// The attempt is taken under this walk's claim of the copy, so a claim write that failed
		// leaves no attempt of this walk's in flight for the next walk to defer to.
		attempt, passedOver, end := keptRoleForwardAttempt(cfg, role, holder, item)
		switch end {
		case keptRolePassOver:
			// The holder has this message already, so the lane is finished with the copy as it
			// is with one the judgement above ends. The write is the last of a copy this walk
			// claimed, so it is a confirm, as a forward's is: a write stored with its answer lost
			// still has the copy reported here rather than by no walk at all.
			landed, err := lane.confirm(ctx, bus.KeptRoleCursor{Kept: stored.Sequence})
			if !landed {
				// A confirm whose read back found the connection down, or that the bus refused
				// unsent, has the copy passed over where the handover's caller settles it, once
				// the connection is back (settleConfirm, unsentCursorWrite.sendAgain).
				reportWhenSettled(err, passedOver)
				result.end, err = roleKeepWriteFailed(err)
				return result, err
			}
			kept = stored.Sequence
			result.ended++
			passedOver()
			if err != nil {
				result.end, err = roleKeepWriteFailed(err)
				return result, err
			}
			continue
		case keptRoleHeldElsewhere:
			// A forward of this very message to this holder is outstanding somewhere on the
			// machine - the role's live lane, or another pod's walk - so this walk neither
			// forwards the copy a second time nor moves the lane past it: it releases its claim
			// and leaves the lane as it leaves one another walk holds a claim of, and the walk
			// after the pause reads this copy again, by when that forward has been recorded,
			// cleared or taken over. The release keeps a forward's claim this walk took over
			// (roleKeepLaneCursor.release), since this walk forwarded nothing that settles it.
			// A release the bus refused unsent leaves the claim, which a walk takes over once it
			// is older than bus.KeptRoleClaimWindow, as it takes over any claim a walk left: this
			// walk ends with no failure for the handover to send that release again under
			// (unsentCursorWrite).
			var unconfirmed uint64
			if claim.forwardUnconfirmed() {
				unconfirmed = stored.Sequence
			}
			_ = lane.release(ctx, kept, unconfirmed, nil)
			result.end = roleKeepLaneBusy
			return result, nil
		}
		handed := roleForward{item: item, sessionID: holder, holderEpoch: holderEpoch, attempt: attempt}
		// A later takeover keeps the original kept timestamp, not the copy's publish time.
		sent := handed.forwarded()
		keptAt := keptCopyStart(stored).UnixMilli()
		sent.KeptAt = &keptAt
		// The forward is named as the lane's own forward of this message to this holder is
		// (roleForward.msgID), so the stream keeps one copy of it for this holder however many
		// walks forward it; a takeover's copy carries a dedupe key of its own
		// (takenFrameDedupeKey), so its forward takes no id an earlier forward took.
		msgID := handed.msgID(subject)
		// The relay, not the stream's publish acknowledgement, proves the session read it.
		keep := stored.Keep
		keep.Since = keptCopyStart(stored)
		keep.Receipt = keptCopyReceipt(role, msgID, stored, item)
		ack, forwarded := cfg.forwardAndWait(ctx, subject, sent, msgID, roleForwardBound(), keep)
		duplicate := forwarded == nil && ack.Duplicate
		if duplicate {
			forwarded = forwardPastLateFrame(ctx, cfg, role, subject, sent, msgID, ack.Sequence)
		}
		if errors.Is(forwarded, errLateFrameKeyConflict) {
			clearLedgerAttempt(cfg, item, attempt)
			if err := endCopy(stored, keptKeyConflictVerdict(&cfg, role, stored, item, judged.at, claim.forwardUnconfirmed())); err != nil {
				result.end, err = roleKeepWriteFailed(err)
				return result, err
			}
			continue
		}
		if forwarded != nil {
			// This walk is ending with the copy claimed and unforwarded, so it releases the
			// claim: the cursor goes back to what it was before the claim, and the role's next
			// walk reads this copy again at once rather than waiting the claim out. The release
			// still names the copy as one whose forward may have reached the holder when the
			// stream may hold a forward of it: the claim this walk took over was a forward's,
			// this walk's own forward may have stored it (mayHaveStored), or the stream holds a
			// frame under its id whose withdrawal could not be settled (duplicate). A release
			// that cannot be written leaves the claim, which the next walk takes over once it
			// is older than bus.KeptRoleClaimWindow; one the bus refused unsent is sent again
			// once the connection is back (unsentCursorWrite); either way the copy is not lost,
			// and neither is what its forward may have done. The ledger attempt goes with it, as
			// the lane's own failure gives its attempt up (finishRoleForward), since the next walk
			// must offer this copy rather than pass it over as one the holder already took.
			clearLedgerAttempt(cfg, item, attempt)
			var unconfirmed uint64
			if duplicate || claim.forwardUnconfirmed() || mayHaveStored(forwarded) {
				unconfirmed = stored.Sequence
			}
			result.unconfirmed = unconfirmed != 0
			result.end = roleKeepDrainFailed
			return result, lane.release(ctx, kept, unconfirmed, fmt.Errorf("forward role %s's kept message %s to %s: %w", role, item.EventID, holder, forwarded))
		}
		// The copy reached the role's holder, the stream's acknowledgement of the forward being
		// the whole of that outcome (startRoleForward), so it is reported where every role
		// forward's outcome is reported (finishRoleForward): counted in
		// envoy_messages_delivered_total, settled in the delivery ledger, and logged on the role
		// forward's own line, with the role, the copy's sender and the time the copy was kept
		// beside it. The outcome is settled before the confirm below, so a walk that ends between
		// the two has still said what became of the forward it made, and the ledger answers for
		// the copy the next walk reads: taken by the holder, or to be forwarded once more.
		finishRoleForward(cfg, handed, forwarded,
			slog.String("role", role),
			slog.String("source_session", item.SourceSession),
			slog.String("dedupe_key", sent.DedupeKey),
			slog.Int64("kept_at", keptAt))
		landed, err := lane.confirm(ctx, bus.KeptRoleCursor{Kept: stored.Sequence})
		if !landed {
			// The forward's outcome is reported above, so a confirm whose read back found the
			// connection down, or that the bus refused unsent, sets no report: the handover's
			// caller still reads the write back or sends it again once the connection is back
			// (settleConfirm, unsentCursorWrite.sendAgain), and the walk's failure no longer
			// stands once the write is seen to land.
			result.unconfirmed = true
			result.end, err = roleKeepWriteFailed(err)
			return result, err
		}
		kept = stored.Sequence
		result.forwarded++
		// A confirm another walk has gone on from ends this walk as one that found the lane busy
		// (roleKeepLaneCursor.confirm).
		if err != nil {
			result.end, err = roleKeepWriteFailed(err)
			return result, err
		}
	}
}

// forwardPastLateFrame settles the forward of a kept copy, forward under msgID to the holder's
// agent subject subject, that the stream answered a duplicate of the frame it holds there at seq,
// as the publish route settles its own (sendToRole, standing). The frame is read back with its
// keep headers and the time the stream stored it (readStoredFrame): a frame no withdrawal can
// have marked (frameStoredLate) is the copy's delivery, as every duplicate is. For a late frame
// the stream decides by the frame's takeover copy on the kept lane of its role (lateFrameWithdrawn):
// a copy that stands, stored now or before, is on that lane, which this walk or the next hands
// the holder, so this copy is the holder's with no second forward. A mark for the same role sends
// the frame again with its own event id, its keep headers and the id from withdrawnForwardMsgID,
// carrying the holder epoch forward carries, the epoch of the claim the walk read, and not the one
// the withdrawn frame carries. A mark for another role returns errLateFrameKeyConflict so the walk
// can end this copy. Other errors leave it for a later walk.
func forwardPastLateFrame(ctx context.Context, cfg listenerDeliveryHandlerConfig, role, subject string, forward contracts.Envelope, msgID string, seq uint64) error {
	for {
		frame, stored, err := readStoredFrame(ctx, cfg.client, cfg.takeoverFaults, subject, forward, seq)
		if err != nil {
			return err
		}
		withdrawn, err := lateFrameWithdrawn(ctx, cfg, frame, stored, role)
		if err != nil || !withdrawn {
			return err
		}
		frame.HolderEpoch = forward.HolderEpoch
		forward, msgID = frame, withdrawnForwardMsgID(msgID, seq)
		ack, err := cfg.forwardAndWait(ctx, subject, forward, msgID, roleForwardBound(), stored.Keep)
		if err != nil || !ack.Duplicate {
			return err
		}
		seq = ack.Sequence
	}
}

// roleKeepDrainHolds reads role's claim record (readRoleClaimHolder) and reports whether it names
// holder, so this walk may go on forwarding to it, with the holder epoch of that claim, which the
// walk's forward of the copy it reads next carries. It is read before each copy a walk for a holder
// reads, the copies the walk ends included: a copy refused as an echo, as a repeat or for a
// delivery mode the holder does not take is refused for that holder, so none is ended for a
// session that no longer holds the role. That is at most roleKeepScanMax record reads a walk,
// inside roleKeepDrainWindow, and a walk runs only for a lane that holds kept copies.
//
// Only a record naming holder lets the walk go on. A record naming another session, or no record
// at all, ends the walk as one whose holder moved (roleKeepHolderMoved), and the handover's next
// pass resolves whoever holds the role then. A read that did not answer is returned as its error,
// which ends the walk as a failed one: the handover waits it out and resolves the holder again,
// and no copy is forwarded on a claim no read answered.
func roleKeepDrainHolds(ctx context.Context, cfg listenerDeliveryHandlerConfig, role, holder string) (bool, uint64, error) {
	claimed, epoch, err := readRoleClaimHolder(ctx, cfg, role)
	if err != nil {
		return false, 0, err
	}
	return claimed == holder, epoch, nil
}

// readRoleClaimHolder reads role's claim record from the role bucket stream's leader
// (store.Registry.RoleClaimFromLeader, within ctx and listenerClaimReadTimeout, whichever ends
// first: roleHolderReadTimeout in every deployed build), and returns the session it names, empty
// for a role no record claims, and the holder epoch it carries (store.RoleClaim.HolderEpoch), 0
// for none. It is the read the session relay makes before it delivers a role message
// (takeOverFrame) and the read the kept lane makes of who holds a role outside a resolution - the
// handover's retry and the drain hold - so each decides on the record, and none on the registry's
// watched copy of the bucket, which can lack a claim the bucket holds or keep one the bucket
// dropped. It is never a direct get: on a replicated bucket a copy that has not applied a takeover
// answers the previous holder's claim, and the relay would hand that holder a role message the new
// holder never receives.
func readRoleClaimHolder(ctx context.Context, cfg listenerDeliveryHandlerConfig, role string) (string, uint64, error) {
	readCtx, cancel := clock.WithShownTimeout(cfg.clk(), ctx, listenerClaimReadTimeout)
	defer cancel()
	claim, err := cfg.registry.RoleClaimFromLeader(readCtx, role)
	if err != nil {
		return "", 0, err
	}
	return claim.HolderSessionID, claim.HolderEpoch(), nil
}

// leaderRoleClaims is the claim side (roles.ClaimStore) of each resolution of a role's holder that
// must not read the claim from before a takeover: each claim read is the role bucket stream
// leader's (store.Registry.RoleClaimFromLeader), since on a replicated bucket a direct get can
// answer the claim as it stood before a takeover, naming the previous holder. The kept lane
// handover reads through it, with cachedThenLeaderHolderSessions (handOverKeptRole), where a stale
// claim would walk the lane for the previous holder, whose drain hold (roleKeepDrainHolds, a
// leader read) refuses every forward, and give the lane up with the copy left on it until the
// next sweep, minutes later. The resolutions that act on a miss no later read takes back read
// through it too, with leaderHolderSessions (resolveRoleHolderFromLeaders).
type leaderRoleClaims struct{ registry *store.Registry }

func (c leaderRoleClaims) RoleClaim(ctx context.Context, role string) (store.RoleClaim, error) {
	return c.registry.RoleClaimFromLeader(ctx, role)
}

// keptCopyKeptBy is who kept a copy of kind, as the kept_by label and attribute name it:
// keptByDispatchOutbox for an outbox copy (bus.KeptCopyOutbox), keptByDispatchKeepFor for a
// copy Dispatch asked the listener to keep for a chosen time, and keptByListener for every
// other, a copy of Dispatch's delivery of a post (bus.KeptCopyDispatchDelivery) and a copy a Legion
// daemon asked a keep time for among them.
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

// keptCopyClaim is the claim a walk takes over on a copy it reads: the claim its lane-head read
// found on the role's cursor no longer outstanding (bus.KeptRoleCursor.ClaimOutstanding), which
// names the first copy after the cursor's kept, since a walk claims only that copy. It holds the
// two things a claim says, which keptCopyClaimOf reads from the cursor together: what the walk
// that made it claimed the copy for (kind), and the qualifier a dead letter's claim carries
// (unconfirmed). judgeKeptRoleCopy takes the whole of it, so no drop it builds under a claim loses
// the qualifier that claim carried (forwardUnconfirmed).
type keptCopyClaim struct {
	// kind is what the walk that made the claim claimed the copy for, keptCopyUnclaimed where no
	// walk's claim names the copy.
	kind keptCopyClaimKind
	// unconfirmed is the qualifier of a dead letter's claim, whichever reason the claim names
	// (unconfirmedClaimSuffix): a walk had claimed the copy to forward it before the dead
	// letter's claim replaced that claim, and no walk confirmed the forward. No claim of another
	// kind sets it.
	unconfirmed bool
}

// keptCopyClaimKind is what the walk that made a claim claimed the copy for.
type keptCopyClaimKind uint8

const (
	// keptCopyUnclaimed: no walk's claim names the copy.
	keptCopyUnclaimed keptCopyClaimKind = iota
	// keptCopyForwardClaimed: a walk claimed the copy to forward it, and no walk confirmed the
	// forward - the claim is on the cursor still, or a walk whose forward failed gave it up with
	// the copy marked as one whose forward may have reached the holder
	// (bus.KeptRoleCursor.ForwardUnconfirmed, roleKeepLaneCursor.release).
	keptCopyForwardClaimed
	// keptCopyModeClaimed: a walk claimed the copy to end it because the role's live holder does
	// not take its delivery mode - with a dead letter, or, for a copy of Dispatch's delivery of a
	// post, with an expiry notice (endKeptCopyWithExpiryNotice) - and no walk confirmed that end.
	keptCopyModeClaimed
	// keptCopyExpiryClaimed: a walk claimed the copy, because its keep window ended, to end it with a dead
	// letter (endKeptCopyWithDeadLetter) or, for a copy Dispatch answers for (an outbox copy, a
	// copy of Dispatch's delivery of a post, or a copy kept for a keep_for time), with an expiry notice (endKeptCopyWithExpiryNotice),
	// and no walk confirmed that end. A walk that takes the claim over judges the copy expired again
	// (judgeKeptRoleCopy), which sends a listener's copy's dead letter again and the notice of a
	// copy Dispatch answers for again.
	keptCopyExpiryClaimed
	// keptCopyKeyConflictClaimed: a walk started the terminal report for a key conflict.
	keptCopyKeyConflictClaimed
)

// forwardUnconfirmed reports whether a walk claimed the copy to forward it and no walk confirmed
// that forward, so the stream may hold the forward and the copy may have reached the session that
// held the role then: c is a forward's claim, or a dead letter's claim that carries the qualifier
// a walk wrote when it took such a claim over. It is the one rule keptRoleDrop.forwarded is set
// by, for a drop of either reason (judgeKeptRoleCopy).
func (c keptCopyClaim) forwardUnconfirmed() bool {
	return c.kind == keptCopyForwardClaimed || c.unconfirmed
}

// keptCopyClaimOf is the claim cursor, the cursor a walk started from, holds on the copy stored at
// seq. A forward's claim names the copy with no reason, and a forward's claim a walk gave up when
// its forward failed while the stream may hold a forward of the copy names it as
// bus.KeptRoleCursor.ForwardUnconfirmed beside no claim (roleKeepLaneCursor.release): both are a
// forward's claim, so the walk that reads either judges the copy as one whose forward may have
// reached the holder, however many walks claimed and released it before. A dead letter's claim
// names the reason the walk that made it ended the copy for, and whether the copy's forward may
// have reached the holder (bus.KeptRoleCursor.DeadLetter, which endKeptCopyWithDeadLetter writes
// as keptRoleDrop.claimReason makes it), so the walk that takes it over sends the dead letter
// again for the same reason and with the same qualifier. The cursor's suffix
// qualifies the reason. An unknown reason falls back to expiry without the qualifier.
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
	switch deadLetterReason(reason) {
	case deadLetterDeliveryMode:
		return keptCopyClaim{kind: keptCopyModeClaimed, unconfirmed: unconfirmed}
	case deadLetterExpired:
		return keptCopyClaim{kind: keptCopyExpiryClaimed, unconfirmed: unconfirmed}
	case deadLetterKeyConflict:
		return keptCopyClaim{kind: keptCopyKeyConflictClaimed, unconfirmed: unconfirmed}
	}
	return keptCopyClaim{kind: keptCopyExpiryClaimed}
}

// keptCopyStep is what a walk does with one copy of a role's kept lane (judgeKeptRoleCopy).
type keptCopyStep uint8

const (
	// keptCopyForward: the walk forwards the copy to the role's live holder, in three cursor
	// writes.
	keptCopyForward keptCopyStep = iota
	// keptCopyEnd: the walk ends the copy in one cursor write and sends nothing for it
	// (roleKeepLaneCursor.end).
	keptCopyEnd
	// keptCopyDeadLetter: the walk ends the copy with a dead letter to its sender, in three
	// cursor writes (endKeptCopyWithDeadLetter).
	keptCopyDeadLetter
	// keptCopyExpiryNotice: the walk tells Dispatch that a copy it answers for ended.
	// A walk that takes over the claim can resend that notice with the same message id.
	keptCopyExpiryNotice
	// keptCopyWait: the copy is inside its keep window and the walk has no live holder to forward it to,
	// so the walk stops at it.
	keptCopyWait
)

// keptCopyVerdict is judgeKeptRoleCopy's judgement of one copy.
type keptCopyVerdict struct {
	step keptCopyStep
	// item is the decoded copy, its zero value for a copy no read can decode.
	item contracts.Envelope
	// at is the walk's clock when it judged the copy, which a dead letter names as the time
	// Envoy dropped the copy and dates itself by.
	at time.Time
	// report runs after the final cursor write so a drop's log and count are not repeated.
	// A copy can need no report beyond its dead letter or notice.
	report func()
	// publishes is whether report publishes: the delivery_failed exception of a copy whose
	// delivery mode the holder does not take (keptRoleRefusalReport), which waits for the main
	// connection within the publish's own bound, so the walk owes it to the handover to run off the
	// role's guard (walkKeptRole, keptRoleGuard.owe).
	publishes bool
	// drop is why a copy the walk ends with a dead letter or an expiry notice is dropped: its
	// reason, and whether its forward may have reached the holder, which the claim written for the
	// end (keptRoleDrop.claimReason) and the notice (bus.KeptCopyExpiry.ForwardUnconfirmed) carry.
	drop keptRoleDrop
}

// judgeKeptRoleCopy judges one copy of role's kept lane, stored at stored and under claim
// (keptCopyClaimOf), for holder (empty for a walk with no live holder), before any cursor is
// written for it, in this order:
//
//  1. A copy whose role no read can tell (readRoleFrame, the read the session relay and a
//     takeover pass make: not a JSON object, or a topic or role mark that is not a string and
//     names no role) reaches no holder however often it is read, so it is ended rather than every
//     later walk stopping on it, logged with its stream sequence and counted
//     (envoy_role_kept_undecodable_total). Every other copy's envelope is read field by field
//     (roleFrame.envelope), so a field the envelope's type for it does not take, or a value the
//     wire rules or the envelope's own refuse, ends no copy.
//  2. A withdrawal mark (isWithdrawnFrame) is no message: the publish route wrote it in place of
//     the takeover copy of a forward it answered as failed (withdrawLateForward), so it is ended,
//     forwarded to no one, owed no dead letter and counted as no expired copy whatever its age,
//     with one line naming its event, so a reader of the lane sees what became of that forward.
//  3. A copy under a delivery mode's claim that this walk takes over (keptCopyModeClaimed) is a
//     delivery mode drop whose end was not confirmed, and it is owed that end again, whatever its
//     age now, whoever holds the role now and whether anyone does: its dead letter, or, for a copy
//     Dispatch answers for (bus.KeptCopyKind.IsDispatch), its expiry notice with the delivery
//     mode as its reason. Its dead letter's line or its notice's line is its one report: it was
//     dropped inside its keep window for its delivery mode, so it is no expired copy however
//     old it is when its end is sent again, and nothing is counted on envoy_role_kept_expired_total
//     for it.
//  4. A copy whose keep window ended (keptCopyExpired), and a copy under an expiry's claim that
//     this walk takes over (keptCopyExpiryClaimed) whatever its age by this walk's clock, since
//     the walk that made the claim found its keep window ended, is dropped, counted and logged
//     (keptRoleDroppedReport). It is owed a dead letter when the listener kept it and its publish
//     named a sender session (bus.KeptCopySession), whatever its age. A walk for a holder names
//     that holder in the dead letter as the session that holds the role now (keptRoleDrop.holder),
//     since telling the sender no session held the role would be false; the dead letter of a copy
//     whose forward may have reached the holder (below) says that instead. A copy Dispatch's
//     outbox kept (bus.KeptCopyOutbox) is owed an expiry notice to
//     Dispatch in place of a dead letter (keptCopyExpiry, endKeptCopyWithExpiryNotice),
//     whatever its age. So is a copy of Dispatch's delivery of a post, whatever
//     its age: Dispatch settles the delivery attempt by the notice, however late the walk that
//     reads the copy is. A copy kept for a time Dispatch chose (bus.KeptCopyDispatchKept) is
//     owed a notice on the same terms, naming its dedupe key and the duration Dispatch asked
//     for. A copy kept for a time a Legion daemon's token chose names the daemon's own session as
//     its sender, so it is a session copy owed a dead letter to that session. A copy the listener
//     kept whose publish named no sender session
//     (bus.KeptCopyUnanswered) is owed neither, so its end tells no one: its drop line is an
//     ERROR, and it is counted on envoy_role_kept_expired_unaccounted_total too.
//  5. A walk with no holder stops at every other copy.
//  6. A walk for a holder applies beforeForward: an allowed copy is forwarded, unless the
//     delivery ledger the machine's pods share says the holder already took it, which the walk
//     asks once it has claimed the copy (keptRoleForwardAttempt); an echo is passed over; and a
//     copy whose delivery mode the holder does not take is dropped as the lane refuses it, and
//     owed a dead letter naming that holder when the listener kept it and its publish named a
//     sender session. A copy Dispatch answers for whose delivery mode the holder does not take is
//     owed an expiry notice instead, with the delivery mode as its reason: a copy of Dispatch's
//     delivery of a post, so its attempt does not stay queued for good; an outbox copy, so
//     Dispatch's outbox keeps the event again or records it undelivered, as it does at the end of
//     the copy's keep window; or a copy kept for a time Dispatch chose, so Dispatch hears that
//     nothing took it. A copy the listener kept whose publish named no sender session
//     (bus.KeptCopyUnanswered) is owed neither, so its end tells no one: its delivery mode line is
//     an ERROR, and it is counted on envoy_role_kept_expired_unaccounted_total.
//
// The ERROR line of a copy whose end tells no one, by rule 4 or 6, names forward_unconfirmed when
// the claim this walk takes over says its forward may have reached the holder (keptCopyUntold).
//
// A persisted key-conflict claim is handled after the withdrawal check and before a delivery-mode
// or expiry judgement. It repeats the terminal disposition without trying to forward the copy.
// The terminal disposition keeps the claim's unconfirmed-forward qualifier in the dead letter
// or notice, where one is owed.
//
// The forward claim of a copy inside its keep window is no reason of its own: that copy is judged as any
// copy, and the walk claims it again, for the forward or for the dead letter that judgement gives
// it. Nor is a dead letter's claim on a copy owed no dead letter, which no walk writes. now is
// called once per copy that decodes, whatever the verdict.
func judgeKeptRoleCopy(cfg listenerDeliveryHandlerConfig, role, holder string, entry session.SessionEntry, stored bus.StoredMessage, claim keptCopyClaim, now func() time.Time) keptCopyVerdict {
	frame, err := readRoleFrame(stored.Data)
	if err != nil {
		return keptCopyVerdict{step: keptCopyEnd, report: func() {
			cfg.roleKeptUndecodable.Inc()
			cfg.logger.Error("listener kept role message cannot be decoded",
				slog.String("role", role),
				slog.Uint64("sequence", stored.Sequence),
				slog.String("error", err.Error()))
		}}
	}
	item := frame.envelope()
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
	kind := bus.ClassifyKeptCopyFor(item, stored.Keep.For)
	untold := unaccountedKeptCopy(kind, claim.forwardUnconfirmed())
	endDrop := func(report func(), drop keptRoleDrop) keptCopyVerdict {
		drop.forwarded = claim.forwardUnconfirmed()
		return keptCopyVerdict{step: keptDropStep(kind), item: item, at: at, report: report, drop: drop}
	}
	if claim.kind == keptCopyModeClaimed {
		switch {
		case kind == bus.KeptCopySession:
			// The cursor does not retain the holder that refused the copy.
			mode, err := payloadDeliveryMode(item.Payload)
			return endDrop(nil, keptRoleDrop{reason: deadLetterDeliveryMode, mode: mode, unreadable: err != nil})
		case kind.IsDispatch():
			return endDrop(nil, keptRoleDrop{reason: deadLetterDeliveryMode})
		}
	}
	if claim.kind == keptCopyExpiryClaimed || keptCopyExpired(at, stored) {
		// The copy's age is its message's, from when it was first kept (keptCopyStart); whether a
		// walk came late to it is judged from the copy's own store time, so a takeover's copy of a
		// frame first kept long ago is not stale at the first walk after the takeover stored it.
		age := at.Sub(keptCopyStart(stored))
		stale := stored.Keep.For == 0 && claim.kind == keptCopyUnclaimed && at.Sub(stored.Time) > keptCopyWindow(stored)+roleKeepStaleAfter
		report := keptRoleDroppedReport(cfg, role, holder, stored, item, kind, age, stale, untold)
		return endDrop(report, keptRoleDrop{reason: deadLetterExpired, holder: holder})
	}
	if holder == "" {
		return keptCopyVerdict{step: keptCopyWait, item: item}
	}
	// What the holder already took is the delivery ledger's answer, which the walk asks for the
	// copy it is about to forward (keptRoleForwardAttempt), so beforeForward is given no record of
	// it here, as on the lane (roleTopicDelivery).
	verdict := beforeForward(item, holder, entry, nil)
	switch verdict.kind {
	case forwardAllowed:
		return keptCopyVerdict{step: keptCopyForward, item: item, at: at}
	case forwardModeUnadvertised, forwardModeUnreadable:
		report := keptRoleRefusalReport(cfg, role, holder, item, stored.MsgID, verdict, untold)
		judged := endDrop(report, keptRoleDrop{reason: deadLetterDeliveryMode, holder: holder, mode: verdict.mode, unreadable: verdict.kind == forwardModeUnreadable})
		judged.publishes = true
		return judged
	default:
		report := keptRoleRefusalReport(cfg, role, holder, item, stored.MsgID, verdict, keptCopyUntold{})
		return keptCopyVerdict{step: keptCopyEnd, item: item, report: report}
	}
}

// keptDropStep is how a dropped copy of kind ends: a session copy with a dead letter to its sender,
// whatever its age, and a copy Dispatch answers for with an expiry notice. A copy that names no
// sender session (bus.KeptCopyUnanswered) ends with its own report alone, since it has nobody to
// tell (keptCopyEnd).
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
		drop: keptRoleDrop{reason: deadLetterKeyConflict, forwarded: forwarded},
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
				slog.String("reason", string(deadLetterKeyConflict)),
			}, untold.attrs()...)
			logger.DeliveryLog(slog.LevelError, "listener dropped a conflicting kept role message with no sender",
				"", topic, event, "failed", attrs...)
		}
	}
	return verdict
}

// keptRoleDroppedReport is what a copy dropped at the end of its keep window is owed once the
// walk's last cursor write has landed: one count on envoy_role_kept_expired_total, labelled by
// who kept it (keptCopyKeptBy) and whether it is stale (roleKeepStaleAfter), and one drop line
// naming the role, the event id, the sender's session, both labels, the copy's age, its dedupe key and its
// stream sequence. holder is the role's live holder the walk is for, empty for a walk with no
// holder, which the line names as its session_id. The line is a WARN, but for a copy whose end
// tells no one (keptCopyUntold), whose line is an ERROR and which is counted on
// envoy_role_kept_expired_unaccounted_total as well, so a reader of the listener's errors sees
// each kept role message that ended untold.
func keptRoleDroppedReport(cfg listenerDeliveryHandlerConfig, role, holder string, stored bus.StoredMessage, item contracts.Envelope, kind bus.KeptCopyKind, age time.Duration, stale bool, untold keptCopyUntold) func() {
	keptBy := keptCopyKeptBy(kind)
	return func() {
		// No role label: a role token names a tree role of one issue, so a deployment sees
		// unboundedly many of them and each would be a series of its own, kept for the
		// process's life. The role is on the log line below.
		cfg.roleKeptExpired.Inc([2]string{"kept_by", keptBy}, [2]string{"stale", strconv.FormatBool(stale)})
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

// keptCopyUntold is whether a copy a walk ends tells no one of its end (untold: a copy the
// listener kept whose publish named no source session, bus.KeptCopyUnanswered, owed no dead letter
// and no expiry notice), and, for such a copy, whether a forward of it may have reached the holder
// (forwarded: keptCopyClaim.forwardUnconfirmed). The walk logs at ERROR and counts the end on
// envoy_role_kept_expired_unaccounted_total at the copy's hour, for a delivery mode the holder
// does not take, or at a terminal key conflict.
type keptCopyUntold struct{ untold, forwarded bool }

func unaccountedKeptCopy(kind bus.KeptCopyKind, forwarded bool) keptCopyUntold {
	return keptCopyUntold{untold: kind == bus.KeptCopyUnanswered, forwarded: forwarded}
}

// level is the level of the line of an end that tells no one, ERROR, and otherwise for any other.
func (u keptCopyUntold) level(otherwise slog.Level) slog.Level {
	if u.untold {
		return slog.LevelError
	}
	return otherwise
}

// attrs is what the line of an end that tells no one names beside the line's own:
// forward_unconfirmed, for a copy whose forward may have reached the holder, so a reader of the
// ERROR lines can tell a message the holder may have read from one nobody read.
func (u keptCopyUntold) attrs() []slog.Attr {
	if u.untold && u.forwarded {
		return []slog.Attr{slog.Bool("forward_unconfirmed", true)}
	}
	return nil
}

// count counts an end that tells no one on envoy_role_kept_expired_unaccounted_total.
func (u keptCopyUntold) count(cfg listenerDeliveryHandlerConfig) {
	if u.untold {
		cfg.roleKeptExpiredUnaccounted.Inc()
	}
}

// keptRoleDrop is why a walk drops a copy it ends with a dead letter, which the dead letter's text
// says (keptRoleDeadLetter) and its line names.
type keptRoleDrop struct {
	reason deadLetterReason
	// forwarded is a copy a walk claimed to forward inside its keep window and whose forward no walk
	// confirmed: the stream may have stored that forward, so the copy may have reached the
	// session that held the role then. It qualifies a drop of either reason, since such a copy
	// is dropped at the end of its keep window or, inside it, because the role's live holder now does
	// not take its delivery mode (keptCopyClaim.forwardUnconfirmed). The claim of the copy's dead
	// letter carries it (claimReason), so every walk that takes that claim over drops the copy
	// as forwarded again (keptCopyClaimOf).
	forwarded bool
	// holder is, for a delivery mode drop, the live session that held the role and does not take
	// the copy's delivery mode, empty where a walk sends a dead letter again and no longer knows
	// that session. For an expired copy it is the live session a walk for a holder found when it
	// dropped the copy, which holds the role now, and empty for a walk with no live holder.
	holder string
	// mode is the delivery mode that session does not take, empty where none could be read.
	mode string
	// unreadable is a copy whose delivery mode cannot be read unambiguously
	// (forwardModeUnreadable).
	unreadable bool
}

// claimReason is the reason a walk writes into its claim of the copy it ends with a dead letter
// or an expiry notice for d (bus.KeptRoleCursor.DeadLetter, endKeptCopyWithDeadLetter,
// endKeptCopyWithExpiryNotice): d's reason, with unconfirmedClaimSuffix after it for a copy whose
// forward may have reached the holder (d.forwarded), whichever reason that is. It is the one place
// a drop is written into a claim. keptCopyClaimOf is the one place a claim is read back, so a walk
// that takes the claim over drops the copy for the reason, and with the qualifier, this drop has:
// a delivery mode refusal stays one, and is not reported as an expired copy, and a forward that
// may have reached the holder is still told.
func (d keptRoleDrop) claimReason() string {
	if d.forwarded {
		return string(d.reason) + unconfirmedClaimSuffix
	}
	return string(d.reason)
}

// summary is the reason the dead letter's payload_summary gives, a phrase that ends its one line.
// A delivery mode drop's is its delivery mode's whether or not its forward may have reached the
// holder (d.forwarded), which the dead letter's text says after it (explanation).
func (d keptRoleDrop) summary() string {
	switch {
	case d.reason == deadLetterKeyConflict:
		return "its key is already in use for another role"
	case d.reason == deadLetterDeliveryMode && d.unreadable:
		return "Envoy could not read its delivery mode"
	case d.reason == deadLetterDeliveryMode:
		return "the session that held the role does not take its delivery mode"
	case d.forwarded:
		return "its hour ended before Envoy confirmed that the session that held the role got it"
	case d.holder != "":
		return "its hour ended before the session that holds the role now took it"
	}
	return "no session held the role in the hour that Envoy kept it"
}

// explanation is the reason the dead letter's payload gives, in sentences. A copy whose forward
// may have reached the holder (d.forwarded) is told of that forward whichever reason it was
// dropped for: an expired one in the sentences about its hour, and one dropped for its delivery
// mode in the sentences that end the text, after the ones about the delivery mode.
func (d keptRoleDrop) explanation() string {
	const readRole = "You can use envoy_role_get to see which session holds the role before you send the message again."
	if d.reason == deadLetterKeyConflict {
		reason := "Envoy could not send this copy because its key names a withdrawn forward for another role."
		if d.forwarded {
			reason += " An earlier forward attempt may have reached a holder."
		}
		return reason
	}
	if d.reason == deadLetterExpired {
		if d.forwarded {
			return "Envoy started to send the message to the session that held the role. " +
				"The hour ended before Envoy confirmed that send. The message may have reached that session. " + readRole
		}
		if d.holder != "" {
			return "The hour ended before session " + d.holder + ", which holds the role now, took the message. " + readRole
		}
		return "No session held the role in the hour that Envoy kept the message. " + readRole
	}
	subject, object, held := "The session that held the role", "the session that held the role", ""
	if d.holder != "" {
		subject, object, held = "Session "+d.holder, "session "+d.holder, "Session "+d.holder+" held the role. "
	}
	var text string
	switch {
	case d.unreadable:
		text = held + "Envoy could not read the delivery mode of the message, so Envoy did not send it to " + object + "."
	case d.mode != "":
		text = held + subject + " does not take the delivery mode " + d.mode + "."
	default:
		text = held + subject + " does not take the delivery mode of the message."
	}
	if d.forwarded {
		text += " Before that, Envoy started to send the message to the session that held the role then. " +
			"Envoy did not confirm that send. The message may have reached that session."
	}
	return text
}

// keyedEventID is the event id drawn from key alone: the first 32 hex characters of key's SHA-256,
// the length of an id.New, so every envelope built from one key carries one event id. A kept
// copy's dead letter and the sweep's repeated wake report, which several listeners publish under
// one message id, key, are each named so, and the stream keeps the first copy that reaches it, so
// the lines of every listener that sent one name the event id the stream holds. A too-large
// notice is named so too, from its stream and sequence (newTooLargeMessage).
func keyedEventID(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:16])
}

// deadLetterKeyPrefix and receiptKeyPrefix open the dedupe keys of the two messages from Envoy a
// kept copy's sender can get: the dead letter of a copy no session took (keptRoleDeadLetter) and
// the receipt of a copy a holder took (keptRoleReceipt). A reader tells the two apart by them.
const (
	deadLetterKeyPrefix = "envoy.dead-letter."
	receiptKeyPrefix    = "envoy.receipt."
)

// keptRoleDeadLetter is the dead letter of the copy item, stored at stored on role's kept lane and
// dropped at dropped for drop, and the message id it is published under. It is a stored envelope
// from source envoy on the copy sender's agent subject, with no source_session of its own, so the
// sender's host shows it as a message from Envoy, and source_event_id names the copy. Its dedupe
// key and its message id are both envoy.dead-letter.<role>.<the copy's sequence>, which no other
// copy has, so the stream holds one dead letter for each copy however many walks and listeners
// send it, and its event id is that key's (keyedEventID). issued_at is the walk's clock when it
// judged the copy. Its text names the role, the copy's event id, the message (keptCopyNamed: a
// Dispatch comment or message by its reference and none of its body, any other Dispatch message
// by its event id alone, a message from any other source by its first line), why Envoy dropped
// it, and when Envoy kept it and dropped it, in UTC. It ends with the message's key
// (keptCopyKey) and tells the sender to send the message again as a new message under a new key:
// a send under the same key is the same request, which Envoy can answer as it answered the first
// one without sending the message to any session. A copy whose sender asked for receipts
// (bus.Keep.Receipts, a Legion daemon's role publish under its own session, daemonSendsAsItself)
// has its letter stored on the daemon's report subject (daemonReports, bus.LegionReportSubject) in
// place of the sender's agent subject, with source_dedupe_key carrying that key, so the daemon's
// notice core maps the letter onto its notice by a field, on a subject a shared listener writes
// for every project, an edge listener only for the projects it serves, and no session (natsgrant.Edge,
// natsgrant.Session). Every other sender's letter stays on its agent subject and carries no key,
// so a sender that only named a daemon's session has no letter read as the daemon's.
func keptRoleDeadLetter(role string, stored bus.StoredMessage, item contracts.Envelope, dropped time.Time, drop keptRoleDrop) (contracts.Envelope, string) {
	key := deadLetterKeyPrefix + role + "." + strconv.FormatUint(stored.Sequence, 10)
	senderKey := keptCopyKey(item, stored.MsgID, role)
	text := strings.Join([]string{
		"Envoy dropped a message that you published to role " + role + ".",
		"The event ID of the message is " + item.EventID + ".",
		keptCopyNamed(item),
		"Envoy kept the message at " + keptCopyStart(stored).UTC().Format(time.RFC3339) +
			". Envoy dropped the message at " + dropped.UTC().Format(time.RFC3339) + ".",
		drop.explanation(),
		"The key of the message is " + senderKey + ". " + deadLetterNewKey,
	}, "\n")
	letter := contracts.Envelope{
		EventID:        keyedEventID(key),
		Source:         "envoy",
		SourceEventID:  item.EventID,
		Topic:          contracts.LegacyAgentSubject(item.SourceSession),
		DedupeKey:      key,
		IssuedAt:       dropped.UnixMilli(),
		PayloadSummary: "Envoy dropped your message to role " + role + ": " + drop.summary() + ".",
		Payload:        text,
		TraceID:        id.New(),
	}
	if topic, ok := daemonReports(item, stored.Keep); ok {
		letter.Topic, letter.SourceDedupeKey = topic, senderKey
	}
	return letter, key
}

// daemonReports is the report subject of the Legion daemon that sent item, a message whose keep
// asks for receipts (keep.Receipts): bus.LegionReportSubject of the project its session names,
// legion-daemon:<project> (ciphertoken.LegionDaemonSessionPrefix). It answers false for a message
// whose keep asks for none, and for one whose sender is no daemon's session, which the publish route
// never marks (daemonSendsAsItself): its reports, where it has any, stay on its agent subject.
func daemonReports(item contracts.Envelope, keep bus.Keep) (string, bool) {
	project, daemon := strings.CutPrefix(item.SourceSession, ciphertoken.LegionDaemonSessionPrefix)
	if !keep.Receipts || !daemon || project == "" {
		return "", false
	}
	return bus.LegionReportSubject(project), true
}

const deadLetterNewKey = "If you send the message again with the same key, Envoy can answer as it answered the first send, " +
	"and possibly no session gets the message. To send the message again, send it as a new message with a new key."

// keptCopyReceipt is the receipt the forward of item, the copy stored at stored on role's kept
// lane, under the Nats-Msg-Id msgID, owes the copy's sender once the holder's session answers the
// frame done (owedReceipt), with the key the sender gave the message (keptCopyKey).
func keptCopyReceipt(role, msgID string, stored bus.StoredMessage, item contracts.Envelope) bus.KeptReceipt {
	return owedReceipt(role, msgID, keptCopyKey(item, stored.MsgID, role), item, stored.Keep)
}

// owedReceipt is the receipt a frame of item forwarded to role's holder under the Nats-Msg-Id
// msgID owes item's sender once the holder's session answers the frame done to the relay that
// sent it (sessionRelays.settleOwedReceipt), for a message whose sender asked for receipts
// (keep.Receipts: a Legion daemon's publish under its own session, daemonSendsAsItself, whose
// report subject daemonReports names) and that Envoy tells its sender of the end of where it keeps
// it (bus.KeptCopySession). It is the zero KeptReceipt, no receipt, for every other message. Its ID
// is envoy.receipt.<role>.<msgID>: the forward's own id names the message and the holder, so the
// stream holds one receipt for each message and holder however many relays send it. key is the
// key the sender gave the message, which the receipt carries in source_dedupe_key.
func owedReceipt(role, msgID, key string, item contracts.Envelope, keep bus.Keep) bus.KeptReceipt {
	if _, daemon := daemonReports(item, keep); !daemon || bus.ClassifyKeptCopyFor(item, keep.For) != bus.KeptCopySession {
		return bus.KeptReceipt{}
	}
	return bus.KeptReceipt{ID: receiptKeyPrefix + role + "." + msgID, Key: key, Role: role}
}

// keptRoleReceipt is the receipt owed, the receipt a frame of a role message owes its sender
// (owedReceipt): a frame the publish route forwarded to the role's holder, or one a kept lane's
// walk forwarded (keptCopyReceipt). item is the frame's envelope, which the stream stored on the
// holder's agent subject at storedAt and which holder's session answered done to its relay by
// took; it returns the receipt and the message id it is published under. It is a stored envelope
// from source envoy on the report subject of the daemon that sent the message (daemonReports),
// with no source_session of its own, as the daemon's dead letter is (keptRoleDeadLetter), and
// source_event_id names the message, so the daemon reads it as the end of the message it published.
// A frame whose sender is no daemon's session sends none: the bool is false, and no receipt is
// stored on any agent subject. Its dedupe key and its message id are both owed.ID, so the
// stream holds one receipt for each message and holder however many relays send it, and its event
// id is that key's (keyedEventID). Its text names the session that took the message, the role, the
// message's event id, the message (keptCopyNamed), and the message's key, which source_dedupe_key
// carries too; and, in UTC, when Envoy kept the message (the frame's kept_at) for a frame from a
// kept lane, or when the stream stored it for the holder for a frame the publish route forwarded
// at once, and when the session took it.
func keptRoleReceipt(owed bus.KeptReceipt, item contracts.Envelope, holder string, storedAt, took time.Time) (contracts.Envelope, string, bool) {
	topic, daemon := daemonReports(item, bus.Keep{Receipts: true})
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
		keptCopyNamed(item),
		stored + " Session " + holder + " took the message by " + took.Format(time.RFC3339) + ".",
		"The key of the message is " + owed.Key + ".",
	}, "\n")
	return contracts.Envelope{
		EventID:         keyedEventID(owed.ID),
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

// keptCopyKey is the key the sender gave the message item is a kept copy of, stored on role's kept
// lane under msgID: the copy's dedupe key, or for a takeover's copy the key of the message it
// copied, which the copy's message id keeps (takenFrameOriginal), as the sender gave it
// (sendersKey).
func keptCopyKey(item contracts.Envelope, msgID, role string) string {
	return sendersKey(takenFrameOriginal(item, msgID, role).DedupeKey)
}

// sendersKey is the dedupe key dedupeKey of a message to a role as its sender gave it: without the
// role forward's mark and the publish route's prefix (bus.PublishDedupePrefix), so a key the
// sender gave as its idempotency_key reads as the sender gave it.
func sendersKey(dedupeKey string) string {
	return strings.TrimPrefix(strings.TrimPrefix(dedupeKey, contracts.RoleForwardDedupePrefix), bus.PublishDedupePrefix)
}

// dispatchPostUnquoted is the sentence a dead letter gives after naming a Dispatch comment or
// message by its id and its reference, in place of its first line.
const dispatchPostUnquoted = "Envoy names a comment or a message from Dispatch by its ID and its reference and quotes none of it, because its author can edit or delete it."

// dispatchUnquoted is the line a dead letter gives in place of the first line of any other
// Dispatch message, which the letter names by its event id alone.
const dispatchUnquoted = "Envoy does not quote a message from Dispatch, and names this one by its event ID alone."

// keptCopyNamed is the line of item's dead letter that says which message item is. A message from
// any source but dispatch is named by its first line: its summary cut by contracts.OneLineSummary,
// the rule the publish route cuts every summary it stores by, so a copy the route kept is quoted
// as it was stored, and a raw role publish's at the same 160 runes. A Dispatch frame's summary is
// the head of what the event carries (internal/dispatch/outbox payloadSummary), and the line
// quotes none of it. A comment's or a message's frame carries the head of the post's body, and the
// letter is written as late as the end of the copy's hour, after the post's author may have edited
// or deleted the post, so the line names the post by its id and its reference (dispatchPostRef),
// which gives the post as it is now, and says why (dispatchPostUnquoted). Every other Dispatch
// frame - an ask's, an issue's, a delivery receipt, and a post's whose event names no reference -
// is named by its event id alone, and the line says only that (dispatchUnquoted).
func keptCopyNamed(item contracts.Envelope) string {
	if item.Source != "dispatch" {
		return "The first line of the message is: " + contracts.OneLineSummary(item.PayloadSummary)
	}
	kind, postID, ref := dispatchPostRef(item.Payload)
	if ref == "" {
		return dispatchUnquoted
	}
	return "The message is Dispatch " + kind + " " + postID + ": " + ref + ". " + dispatchPostUnquoted +
		" Read the reference to see the " + kind + " as it is now."
}

// dispatchPostKinds is the kind of post a Dispatch event carries, by the event type's first
// token, as a reference names it: a suggestion is a comment (model.CommentEventPayload).
var dispatchPostKinds = map[string]string{
	"message":    "message",
	"comment":    "comment",
	"suggestion": "comment",
}

// dispatchEvent is what dispatchPostRef reads of a Dispatch frame's payload, the whole Dispatch
// event (internal/dispatch/outbox envelope, model.Event): the event's type and issue key, and of
// the event's own payload the post's id and, for a comment on a project document, the document's
// project and slug (model.CommentEventPayload's project_key and artifact_slug).
type dispatchEvent struct {
	Type     string `json:"type"`
	IssueKey string `json:"issue_key"`
	Payload  struct {
		ID           string `json:"id"`
		ProjectKey   string `json:"project_key"`
		ArtifactSlug string `json:"artifact_slug"`
	} `json:"payload"`
}

// dispatchPostRef is the kind, the id and the reference of the post that payload, a Dispatch
// event, carries. The reference is written as Dispatch's reference graph addresses an item
// (internal/dispatch/refs itemRef): dispatch://<issue key>/<kind>/<id> for a post of an issue, and
// dispatch://<project>/artifact/<slug>/comment/<id> for a comment on a project document. All three
// are empty for a payload that does not decode as an event, for an event of no message or
// comment, and for one that lacks the post's id or its owner, so a dead letter names no reference
// it would have to guess.
func dispatchPostRef(payload string) (kind, postID, ref string) {
	var event dispatchEvent
	if json.Unmarshal([]byte(payload), &event) != nil {
		return "", "", ""
	}
	prefix, _, _ := strings.Cut(event.Type, ".")
	kind, postID = dispatchPostKinds[prefix], event.Payload.ID
	switch {
	case kind == "" || postID == "":
		return "", "", ""
	case event.IssueKey != "":
		return kind, postID, "dispatch://" + event.IssueKey + "/" + kind + "/" + postID
	case kind == "comment" && event.Payload.ProjectKey != "" && event.Payload.ArtifactSlug != "":
		return kind, postID, "dispatch://" + event.Payload.ProjectKey + "/artifact/" + event.Payload.ArtifactSlug + "/comment/" + postID
	}
	return "", "", ""
}

// deadLetterRefusal is why the stream refuses letter, either message Envoy sends the sender of a
// kept copy - the copy's dead letter (keptRoleDeadLetter) or its receipt (keptRoleReceipt) - for
// good before anything is published, or nil. A sender that is not one subject token - empty, or
// holding a '.', a '*', a '>' or white space - names no agent subject of its own: the bus refuses
// only white space and an empty token (bus.ErrInvalidSubject), so a sender a.b would store the
// message on another session's subject, and one holding a wildcard on a subject no session reads.
// An envelope contracts.Envelope.Validate refuses is refused the same way every time it is sent.
func deadLetterRefusal(sender string, letter contracts.Envelope) error {
	if sender == "" || strings.ContainsAny(sender, ".*>") || strings.ContainsFunc(sender, unicode.IsSpace) {
		return fmt.Errorf("source_session %q is not one subject token", sender)
	}
	return letter.Validate()
}

// endKeptCopyWithDeadLetter ends the copy stored at stored, which judged says is owed a dead letter,
// for a walk whose cursor stands at kept, through the one order every end of a copy with a
// publish takes (endKeptCopyWithPublish): the claim, written with the drop's reason, qualified,
// whichever reason it is, where the copy's forward may have reached the holder
// (keptRoleDrop.claimReason); the dead letter, published through cfg.publishDeadLetter
// (keptRoleDeadLetter); and the confirm. Its report is counted on envoy_role_dead_letters_total.
// It reports what endKeptCopyWithPublish reports.
//
// A refusal known before the publish (deadLetterRefusal) ends the copy in the one write {kept:
// the copy's sequence}, since there is nothing to claim the copy for (roleKeepLaneCursor.end),
// with one Error line and a count once that write has landed, and is not sent again.
func endKeptCopyWithDeadLetter(ctx context.Context, lane *roleKeepLaneCursor, kept uint64, stored bus.StoredMessage, judged keptCopyVerdict) (ended, unconfirmed bool, err error) {
	cfg, role, item := lane.cfg, lane.role, judged.item
	letter, msgID := keptRoleDeadLetter(role, stored, item, judged.at, judged.drop)
	report := keptCopyEndReport{
		counter:     cfg.roleDeadLetters,
		storedLine:  roleDeadLetterStoredLine,
		refusedLine: roleDeadLetterRefusedLine,
		attrs: []slog.Attr{
			slog.String("role", role),
			slog.String("event_id", item.EventID),
			slog.String("source_session", item.SourceSession),
			slog.String("reason", string(judged.drop.reason)),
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
	return endKeptCopyWithPublish(ctx, lane, kept, stored, keptCopyPublish{
		judged:  judged,
		claim:   judged.drop.claimReason(),
		publish: func(ctx context.Context) error { return cfg.publishDeadLetter(ctx, letter.Topic, letter, msgID) },
		what:    fmt.Sprintf("send the dead letter of role %s's kept message %s to %s", role, item.EventID, item.SourceSession),
		report:  report,
	})
}

// keptCopyPublish is what one end of a copy with a publish writes and says (endKeptCopyWithPublish):
// the verdict that ends the copy, the reason its claim names, the publish itself, what that
// publish is, for the error of one that failed, and what a copy whose confirm landed reports
// (reportKeptCopyEnd).
type keptCopyPublish struct {
	judged  keptCopyVerdict
	claim   string
	publish func(ctx context.Context) error
	what    string
	report  keptCopyEndReport
}

// endKeptCopyWithPublish ends the copy stored at stored, for a walk whose cursor stands at kept,
// with end's publish, in the order a forward is ended in. It reports whether the copy's last
// cursor write landed, which makes the copy one the walk ended; whether it left the copy's publish
// sent and unconfirmed; and the error that ends the walk. It is the one copy of that order for a
// dead letter (endKeptCopyWithDeadLetter) and an expiry notice (endKeptCopyWithExpiryNotice):
//
//  1. the cursor is written to {kept: unchanged, claiming: the copy's sequence, dead_letter:
//     end.claim}, so a walk that takes the claim over knows why it was made (keptCopyClaimOf);
//  2. end.publish stores the dead letter or the notice under the copy's own message id, so the
//     stream holds one however many walks store it;
//  3. the cursor is confirmed at {kept: the copy's sequence} (roleKeepLaneCursor.confirm).
//
// The copy's report, the publish's line and its count (reportKeptCopyEnd, end.report) come only
// once that confirm has landed, so a walk that lost a write reports nothing another walk reports,
// and a confirm that landed is reported even where another walk had gone on from it, which ends
// this walk.
//
// A walk that stops between two of these writes leaves a claim that a walk takes over once it is
// past bus.KeptRoleClaimWindow, and that walk publishes again under the same id: one that stopped
// after the claim and before the publish leaves nothing published, and one that stopped after the
// publish and before the confirm leaves a copy the stream drops. A publish that failed for a reason
// that can pass - a stream that is full, a time-out, no responders, a connection lost, a subject
// the deployed stream does not capture, as a read of its subjects made for the publish confirms
// (bus.ErrSubjectNotDeployed, which the bus answers before it sends anything) - is that stop: it is
// returned with the claim left where it is, so the copy is not confirmed, and the walk ends as a
// failed one. A publish the bus refused unsent (bus.RequestUnsent), made under the role's guard
// while the connection was down, ends the walk the same way but gives the claim up
// (roleKeepLaneCursor.release), naming the copy forward-unconfirmed where the drop says its forward
// may have reached the holder: left, that claim would hold the lane until it is older than
// bus.KeptRoleClaimWindow however soon the connection came back, and the handover sends a release
// the bus refused unsent too once the connection is back. A refusal for good (forwardRefused) ends
// the copy all the same, with one Error line and a count, and is not sent again: nothing a later
// walk sends would be taken.
func endKeptCopyWithPublish(ctx context.Context, lane *roleKeepLaneCursor, kept uint64, stored bus.StoredMessage, end keptCopyPublish) (ended, unconfirmed bool, err error) {
	if err := lane.write(ctx, bus.KeptRoleCursor{Kept: kept, Claiming: stored.Sequence, DeadLetter: end.claim}); err != nil {
		return false, false, err
	}
	published := end.publish(ctx)
	if published != nil && !forwardRefused(published) {
		failure := fmt.Errorf("%s: %w", end.what, published)
		if !bus.RequestUnsent(published) {
			return false, false, failure
		}
		var forwardUnconfirmed uint64
		if end.judged.drop.forwarded {
			forwardUnconfirmed = stored.Sequence
		}
		return false, false, lane.release(ctx, kept, forwardUnconfirmed, failure)
	}
	landed, err := lane.confirm(ctx, bus.KeptRoleCursor{Kept: stored.Sequence})
	if !landed {
		// A confirm whose read back found the connection down, or that the bus refused unsent, is
		// reported where the handover's caller settles it, once the connection is back
		// (settleConfirm, unsentCursorWrite.sendAgain).
		reportWhenSettled(err, func() { reportKeptCopyEnd(lane.cfg, end.judged, end.report, published) })
		return false, true, err
	}
	reportKeptCopyEnd(lane.cfg, end.judged, end.report, published)
	return true, false, err
}

// keptCopyEndReport is what one end of a copy says once it has ended (reportKeptCopyEnd): the
// counter it is counted on, its lines for a publish stored and one refused for good, and the
// attributes both lines carry.
type keptCopyEndReport struct {
	counter     *metrics.Counter
	storedLine  string
	refusedLine string
	attrs       []slog.Attr
}

// reportKeptCopyEnd reports a copy a walk ended with a publish: the copy's own report
// (keptCopyVerdict.report), then the publish's line and its count on report.counter - stored, or,
// for refused, the error that refused it for good at Error. It is the one report of a dead letter
// and of an expiry notice.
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
	cfg.logger.Info(report.storedLine, report.attrs...)
}

// keptCopyExpiry is the expiry notice of the copy item, stored at stored on role's kept lane and
// dropped at dropped: its event, the attempt its message id names (bus.KeptCopyAttempt), its key,
// its stream sequence, when the stream stored it and the walk dropped it, and whether the copy's
// forward may have reached the session that held the role (forwardUnconfirmed).
// A timed copy's key comes from its keep header so a takeover does not rename the send.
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

// endKeptCopyWithExpiryNotice ends a copy Dispatch answers for (bus.KeptCopyKind.IsDispatch)
// at the end of its keep window, at a terminal key conflict, or when its live holder does not take
// its delivery mode. It ends the copy at stored for a walk whose cursor stands at kept, through the one
// order every end of a copy with a publish takes (endKeptCopyWithPublish): the claim, written with
// the drop's reason, qualified where the copy's forward may have reached the holder
// (keptRoleDrop.claimReason), so a walk that takes it over (keptCopyClaimOf) sends the notice again
// for the same reason and with the same qualifier, and a delivery mode refusal is not reported
// again as an expired copy; the notice, stored on the role's expiry subject under the copy's own
// message id through cfg.publishExpiryNotice (bus.Client.PublishKeptCopyExpiry, keptCopyExpiry),
// naming the copy's source event id, the outbox's event or the delivery's post, its dedupe
// key and keep time when requested, and whether its forward may have reached a holder; and the
// confirm. Its report is counted on
// envoy_role_kept_expiry_notices_total, and its line names who kept the copy (keptCopyKeptBy).
// Dispatch's outbox reads the notice (internal/dispatch/outbox, readKeptExpiries): for an outbox
// copy it keeps the event again, or records it undelivered once it has kept it its bound of times;
// for a delivery's copy it settles that post's attempts the copy carried and nobody answered as
// undelivered, saying in the attempt's error that the message may have reached the role's holder
// where the notice says its forward may have. It reports what endKeptCopyWithPublish reports.
func endKeptCopyWithExpiryNotice(ctx context.Context, lane *roleKeepLaneCursor, kept uint64, stored bus.StoredMessage, judged keptCopyVerdict) (ended, unconfirmed bool, err error) {
	cfg, role := lane.cfg, lane.role
	notice := keptCopyExpiry(role, stored, judged.item, judged.at, judged.drop.forwarded)
	return endKeptCopyWithPublish(ctx, lane, kept, stored, keptCopyPublish{
		judged:  judged,
		claim:   judged.drop.claimReason(),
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

// keptRoleRefusalLines are the drain's own lines for a copy beforeForward refused, which it writes
// under the status and the exception every forward path gives that refusal
// (refusedRoleForwardOutcome).
var keptRoleRefusalLines = roleForwardRefusalLines{
	echo:             "listener passed over a kept role message its own sender has claimed the role for",
	repeat:           "listener passed over a kept role message the role's new holder already took",
	modeUnreadable:   "listener kept role message's delivery mode cannot be read unambiguously",
	modeUnadvertised: "listener kept role message's new holder does not advertise delivery mode",
}

// keptRoleRefusalReport reports a verdict the kept-copy walk cannot forward once the cursor
// moves past the copy. A walk that loses the cursor write does not report the refusal.
//
// The exception names the original message of a takeover copy (takenFrameOriginal). The caller
// gives the report untold only for a drop; an echo or repeat is not an unaccounted end. The report
// of a delivery mode the holder does not take publishes that exception (applyDeliveryOutcome),
// which waits for the main connection within the publish's own bound, so the walk runs it off the
// role's guard (keptCopyVerdict.publishes, keptRoleGuard.owe); an echo's or a repeat's publishes
// nothing.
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

// keptRoleAttemptEnd is what the delivery ledger's answer for a copy this walk has claimed asks
// the walk to do with it (keptRoleForwardAttempt).
type keptRoleAttemptEnd uint8

const (
	// keptRoleForwardIt: the walk holds the pair's attempt and forwards the copy, then settles
	// that attempt (finishRoleForward, clearLedgerAttempt).
	keptRoleForwardIt keptRoleAttemptEnd = iota
	// keptRolePassOver: the holder has this message already, so the copy is passed over and the
	// lane's cursor moves past it.
	keptRolePassOver
	// keptRoleHeldElsewhere: a forward of this message to this holder is outstanding, on this
	// pod or another of the machine's, so the copy is neither forwarded nor passed over: it is
	// left on the lane for a later walk, which reads it once that forward has been settled or
	// is old enough to take over.
	keptRoleHeldElsewhere
)

// keptRoleForwardAttempt takes the delivery ledger's attempt for one copy of role's kept lane and
// its new holder, which is what decides whether this walk forwards the copy at all: the ledger is
// every pod of the machine's record of what that holder has been sent and what is on its way to
// it, so a copy the lane, the publish route or another pod's walk has delivered under this dedupe
// key is passed over here rather than forwarded a second time, and one such a forward is
// outstanding for is left where it is (dedupe.InFlight and dedupe.Deferred alike), since a copy
// moved past for a forward that then failed would be a message answered 202 kept and lost. It
// returns the attempt the forward settles, what a copy it passes over is owed - the drain's own
// dedupe line and counter, run once the walk's cursor write has moved the lane past the copy -
// and which of the three the walk does.
//
// A ledger that cannot be read forwards the copy under the zero attempt, which settles nothing:
// the drain has no durable lane to retry on, as a core lane has none (ledgerAttempt), and a kept
// copy the role's new holder is waiting for is worth the repeat the stream's duplicate window and
// the holder's own dedupe key would drop anyway.
func keptRoleForwardAttempt(cfg listenerDeliveryHandlerConfig, role, holder string, item contracts.Envelope) (dedupe.Attempt, func(), keptRoleAttemptEnd) {
	attempt, err := cfg.ledger.Attempt(bus.MsgIDKey(item).String(), holder)
	if err != nil {
		cfg.logger.Warn(ledgerUnavailableLine,
			slog.String("operation", "attempt"),
			slog.String("role", role),
			slog.String("session_id", holder),
			slog.String("topic", item.Topic),
			slog.String("event_id", item.EventID),
			slog.Bool("retry", false),
			slog.String("error", err.Error()))
		return dedupe.Attempt{}, nil, keptRoleForwardIt
	}
	switch attempt.Verdict {
	case dedupe.Proceed:
		return attempt, nil, keptRoleForwardIt
	case dedupe.Delivered:
		outcome := refusedRoleForwardOutcome(forwardVerdict{kind: forwardRepeat}, item, holder, keptRoleRefusalLines, slog.LevelWarn,
			slog.String("role", role),
			slog.String("source_session", item.SourceSession),
			slog.String("ledger", attempt.Verdict.String()))
		return attempt, func() { applyDeliveryOutcome(cfg, item, outcome) }, keptRolePassOver
	}
	cfg.logger.LogEvent(slog.LevelDebug, "listener kept role drain left the lane to the forward already in flight for its copy",
		slog.String("role", role),
		slog.String("session_id", holder),
		slog.String("event_id", item.EventID),
		slog.String("dedupe_key", item.DedupeKey),
		slog.String("ledger", attempt.Verdict.String()))
	return attempt, nil, keptRoleHeldElsewhere
}
