package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/poolguard"
)

// Dispatch's Envoy listener client is a cross-service HTTP call bounded only by its five
// second timeout (internal/dispatch/envoy/client.go), and each Dispatch process serves every
// request it takes from its own pool of store.sharedPoolSize connections. A listener call made
// while a transaction is open therefore holds one of them - and the rows that transaction
// locked, which the other processes' requests wait on too - for as long as the listener takes
// to answer, so that many concurrent ones empty the pool and stall every unrelated Dispatch
// request until the listener replies. A listener restart, which happens on every listener
// deploy, is enough to trigger it.
//
// So no listener call runs with a transaction or a pooled connection held, and this file is
// the one place the shape is spelled, for that call and for any other slow read a write
// decides on:
//
//  1. resolve - the slow read (the listener call, or the results write's read of the live
//               Verification document), with nothing held;
//  2. lock    - open the transaction and take the locks the write needs;
//  3. verify  - re-read under those locks whatever the resolution depended on, and decide
//               with the resolution only while the locked rows still agree with it;
//  4. redo    - a resolution the lock contradicts is taken once more, bounded, before the
//               write answers with its own conflict.
//
// The results write (recordResultWithFreshWords, results.go) takes this shape for its read of
// the check's words: a cold read bounded by a minute, which held under the two issues' owner
// locks would make every writer of either issue wait it out.
//
// An outbound listener call (Envoy.Send) never runs inside a transaction at all, and this file
// spells that half too:
//
//  1. claim  - one short transaction commits the attempt as pending and takes it;
//  2. send   - the listener call, with nothing held;
//  3. settle - a second short transaction records the outcome and appends the receipt.
//
// A sender that never reaches its settle - its process killed, the database refusing the write -
// leaves the attempt pending under its claim. Whichever process runs the delivery sweep next
// sends it once the claim lease (model.DeliveryClaimFreeSQL) has passed, under the attempt's own
// number and idempotency key (delivery_sweep.go); only an attempt past the duplicate window
// waits for a Retry.
//
// Between its first send and its settle a sender may try again (takeoverRetry.retry): a listener
// being replaced refuses connections, answers 503, or does not hold the session yet for a few
// seconds, and a send that met one of those waits it out under the attempt and the idempotency key
// it already holds, renewing its claim before each try, rather than settling the attempt failed. A
// comment's mention resolution that decides which sessions the comment's other routes skip waits
// one out too, before the comment's transaction opens and with nothing held
// (resolveThroughTakeover), and the sender of that mention carries on in the same window rather
// than opening a second one, unless it waits on a held lane first (mentionSend.takeover). That
// attempt keeps the resolution those routes were decided on, for whichever sender finishes it
// (deliverResolvedCommentMention).

// errStaleResolution is how a locked write reports that a row the resolution it was handed
// depended on had changed by the time it held the lock. That resolution is the pre-transaction
// listener call for a delivery, and the check's words read out of the live document for the
// results write (recordResultWithFreshWords). It never reaches a client: resolveThenLock
// either redoes the pair or answers with the caller's conflict.
var errStaleResolution = errors.New("listener resolution is stale")

// resolutionAttempts is how many times resolveThenLock resolves before it gives up: the
// first, and one redo for a row that moved underneath it.
const resolutionAttempts = 2

// resolveThenLock runs resolve with no transaction or pooled connection held, hands what it
// resolved to write, and runs the pair again when write reports errStaleResolution - at most
// resolutionAttempts times, after which stale is the answer.
//
// write owns its own transaction, and owes two things beyond opening it. It MUST re-read,
// under the locks it takes, every row the resolution depended on, and compare: a write that
// merely uses R without checking it against what the lock found is the bug this shape exists
// to prevent, because the interesting case is precisely the row that moved while the resolve
// ran. And it MUST have rolled back before it reports errStaleResolution, since
// resolveThenLock calls it again.
func resolveThenLock[R, T any](
	ctx context.Context,
	resolve func(context.Context) (R, error),
	write func(context.Context, R) (T, error),
	stale error,
) (T, error) {
	var zero T
	for range resolutionAttempts {
		resolved, err := resolve(ctx)
		if err != nil {
			return zero, err
		}
		result, err := write(ctx, resolved)
		if !errors.Is(err, errStaleResolution) {
			return result, err
		}
	}
	return zero, stale
}

// resolveDeliveryTarget is the listener read behind every delivery: which session a route
// names right now, what the listener calls it, and why it cannot receive this mode. It is the
// resolve half above, so it runs with nothing held.
//
// Both kinds of route resolve by asking the listener about the one thing the route names - the
// holder of a role, or a session id - and neither reads the whole live-session list. That list
// is answered out of the listener's in-memory session cache alone, so a session missing from it
// is either ended or merely not refilled into that cache yet, and an absent row cannot tell the
// two apart: while the cache refills, a working session reads as gone and a person's mention of
// it is refused "no live session". The per-session read goes through to the session store, so it
// answers that question, and a read the message bus did not answer arrives here as an error
// instead of as an absence.
//
// What the record then says is the session's state, and only a session the registry calls gone
// is no target. An unresponsive one - past the live window, inside the gone horizon - is
// resolved like any other, for a role route as much as a session route: the listener stores the
// frame and hands it over when the session answers again, so a message to a session that missed
// its heartbeats waits for it rather than being dropped (dispatch://INFRA-392).
//
// A session id resolves through SessionIncludingStopped, so a session the listener knows only by
// its record, one that is not running, is a target like any other too: the listener takes a
// message for it, stores it and hands it over when it runs again, and the attempt that send
// settles records `queued` (deliveryOutcome). A role resolves through Role alone, because a
// stopped session holds no role.
//
// Only ErrNotFound - no entry and no record under that id - and a record the registry calls
// gone are "no live session <id>" (contracts.NoLiveSession, then the id), the text
// comment_delivery.go tests the prefix of, Dispatch's own queueing reads
// (mayQueueForUnknownSession) and the dashboard prints verbatim, unless the 404 says a Legion
// daemon takes the send (below). Every other failure takes the error path, so an unreachable
// listener never reads as an ended session.
//
// A session the listener holds no record of, and a role it holds no live holder for, may still be
// answered by a Legion daemon: the listener hands a send to a stopped agent's session to that
// agent's daemon, and a publish for a role no live session holds to the daemon of the role's
// newest stopped agent, and answers either as delivered (cmd/listener/legion_handoff.go). The
// listener says so on the very 404 this read gets, by the test its send applies, so the read alone
// decides, and Dispatch chooses no stopped session itself:
//
//   - a session read whose 404 says a send to the session would now be handed off
//     (dispatchenvoy.HandsOff, listenerwire.NoLiveSessionRefusal.Handoff) makes that session the
//     target (unknownSessionTarget). It skips the capability check, because its daemon answers
//     every mode by reply, and the attempt records that session, so the reply its daemon posts as
//     it is the attempt's own;
//   - a role read whose no-holder 404 says the role token's project answers
//     (dispatchenvoy.RoleAnswers, listenerwire.RoleRefusal.Answering) makes the role itself the
//     target, kept for its holder (handoffRedirect.keepForRole, unheldRoleTarget): the delivery
//     publishes on the role's topic, and the listener hands it to the daemon of the role's newest
//     stopped agent, keeps it on the role's kept lane for the role's first holder and raises the
//     role's wake, or delivers it to a live holder that took the role meanwhile, and its answer
//     names the session the publish reached, which the attempt records (publishForRole).
//
// A 404 that says neither - a project whose daemon runs without `answers` or that never stated
// anything, an edge listener, which hands nothing off, a listener that predates the two fields -
// keeps the listener's own answer, and nothing is sent or published: a role's no-holder failure,
// a session's "no live session", which a targeted message then takes to Dispatch's own queueing
// (mayQueueForUnknownSession).
//
// The listener answers the read before the send and decides again at the send, so it may still
// hand the send to no daemon: it refuses it, or, for a project that said it stopped answering in
// between, only stores it for the stopped session. The target therefore keeps the listener's own
// answer beside it (handoffRedirect.listenerAnswer), and an attempt whose send the listener
// refuses or only stores records that answer (sendResolvedDelivery).
func (s *server) resolveDeliveryTarget(ctx context.Context, route model.Route, delivery string) deliveryTarget {
	if s.deps.Envoy == nil {
		return deliveryTarget{resolveError: listenerNotConfiguredText}
	}
	var target dispatchenvoy.Session
	var err error
	if route.Kind == "role" {
		target, err = s.deps.Envoy.Role(ctx, route.ID)
		if errors.Is(err, dispatchenvoy.ErrNoRoleHolder) {
			return unheldRoleTarget(route.ID, err)
		}
	} else {
		target, err = s.deps.Envoy.SessionIncludingStopped(ctx, route.ID)
		if errors.Is(err, dispatchenvoy.ErrNotFound) {
			return unknownSessionTarget(route.ID, err)
		}
	}
	if err != nil {
		return deliveryTarget{resolveError: deliveryErrorText(err)}
	}
	if target.State == dispatchenvoy.StateGone {
		return deliveryTarget{
			sessionID: target.SessionID, title: target.Title, resolveError: contracts.NoLiveSession + " " + target.SessionID,
		}
	}
	if !advertisesDelivery(target, delivery) {
		return deliveryTarget{sessionID: target.SessionID, title: target.Title,
			resolveError: fmt.Sprintf("session %s (%s) does not advertise %s", target.SessionID, target.Title, delivery)}
	}
	return deliveryTarget{sessionID: target.SessionID, title: target.Title}
}

// deliveryTarget is what resolveDeliveryTarget found for a route: the session a delivery goes to,
// what the listener calls it, and why it cannot receive this mode. redirect is set only on a
// target the listener refused while saying a Legion daemon takes a send to it (handoffRedirect) -
// a stopped agent's session, or a role kept for its holder, which then names no session.
// unheldRole is the role token of a Legion role no session holds whose project states no
// answering (unheldRoleTarget), beside the listener's answer, which the target keeps as its
// resolve error.
type deliveryTarget struct {
	sessionID, title, resolveError string
	redirect                       *handoffRedirect[deliveryTarget]
	unheldRole                     string
}

// handoffRedirect is a route's target where the listener's read refused the route and said a
// Legion daemon takes a send to it (unknownSessionTarget, unheldRoleTarget), in place of that
// refusal. listenerAnswer is the refusal, which an attempt records when the listener refuses the
// send or only stores it. keepForRole names the role token of a role no live session holds whose
// project answers (unheldRoleTarget): the delivery is published on that role's topic, which the
// listener hands to the role's stopped agent or keeps for the role's first holder. It is empty for
// a stopped agent's session, which the target carrying the redirect names. The two are one value
// so that no target names a role to keep for without the answer a refusal records: redirect != nil
// is the one check a reader of either makes. A is the answer's own shape: deliveryTarget where the
// listener is read, ResolvedMention once a mention carries it (resolvedMention).
type handoffRedirect[A any] struct {
	keepForRole    string
	listenerAnswer A
}

// unknownSessionTarget is the target of a session route whose read the listener answered with no
// record of sessionID (err, dispatchenvoy.ErrNotFound): that session, carrying the listener's
// "no live session <id>" beside it, where the refusal said a send to it would now be handed to
// its Legion daemon (dispatchenvoy.HandsOff), and that answer alone otherwise.
func unknownSessionTarget(sessionID string, err error) deliveryTarget {
	answer := deliveryTarget{sessionID: sessionID, resolveError: contracts.NoLiveSession + " " + sessionID}
	if !dispatchenvoy.HandsOff(err) {
		return answer
	}
	return deliveryTarget{sessionID: sessionID, redirect: &handoffRedirect[deliveryTarget]{listenerAnswer: answer}}
}

// unheldRoleTarget is the target of a role route whose read the listener answered with no live
// holder (err, dispatchenvoy.ErrNoRoleHolder): the role itself, kept for its holder and carrying
// the listener's no-holder answer beside it, where the refusal said the role token's project
// answers (dispatchenvoy.RoleAnswers), and that answer alone otherwise.
//
// A role kept for its holder pins no session, since none holds the role now: the delivery
// publishes on the role's topic (publishForRole), and the listener's answer names the session the
// publish reached, if any - the role's stopped agent whose daemon it handed the message to, or a
// live holder that took the role meanwhile - which the attempt then records. The listener's
// no-holder answer stays beside the target, for a delivery no keep may take (publishForRole).
//
// A Legion role token whose project states no answering also names that role beside the answer
// (deliveryTarget.unheldRole), so a comment's mention of a role of its own issue is published for
// the role's first holder (keptForIssueRole); the answer itself, which every other delivery
// records, is the listener's.
func unheldRoleTarget(roleToken string, err error) deliveryTarget {
	answer := deliveryTarget{resolveError: deliveryErrorText(err)}
	if !dispatchenvoy.RoleAnswers(err) {
		if _, _, _, ok := legionclaim.CutClaimToken(roleToken); ok {
			answer.unheldRole = roleToken
		}
		return answer
	}
	return deliveryTarget{redirect: &handoffRedirect[deliveryTarget]{keepForRole: roleToken, listenerAnswer: answer}}
}

// advertisesDelivery reports whether target takes this delivery mode, by the rule the listener
// applies to the same send (cmd/listener/api.go, stoppedDeliveryModeVerdict): its advertised
// capabilities, except that a stopped session whose record carries none at all is accepted. Such
// a record is one whose plugin declared no capabilities - the listener's record has stored them
// since its first write, so none predates the field - and the same plugin is refused this mode
// while it runs. It is accepted here because the message is stored and the mode is judged where
// it can be: by the resumed session, whose next registration declares what it takes. Refusing it
// here would refuse exactly the sends a queued delivery exists for, on the strength of a field
// nobody filled in.
func advertisesDelivery(target dispatchenvoy.Session, delivery string) bool {
	if target.State == dispatchenvoy.StateStopped && len(target.Capabilities) == 0 {
		return true
	}
	return hasCapability(target.Capabilities, delivery)
}

func hasCapability(capabilities []string, value string) bool {
	for _, capability := range capabilities {
		if capability == value {
			return true
		}
	}
	return false
}

// listenerNotConfiguredText is what every delivery records when no listener is configured. It
// is the one failure under listenerUnreachablePrefix that no take-over ends.
const listenerNotConfiguredText = "envoy listener: ENVOY_URL is not configured"

// listenerUnreachablePrefix begins the failure deliveryErrorText records for a listener nothing
// answered (dispatchenvoy.ErrUnreachable): a connection refused, reset or timed out, or an outage
// status (a 408, a 429, a 502, 503 or 504, any other 5xx but the listener's own 500).
const listenerUnreachablePrefix = "envoy listener: "

// listenerAnsweredPrefix begins the failure deliveryErrorText records for every other
// dispatchenvoy.ErrUnavailable: a status the listener chose, such as the 401 it gives a token it
// refuses, or an answer that does not decode.
const listenerAnsweredPrefix = "envoy listener answered: "

// listenerAccountTokenPrefix begins the failure deliveryErrorText records for a call Dispatch did
// not make because its own identity token could not be presented (dispatchenvoy.ErrAccountToken):
// the client read its token file twice and found no live token either time, or the metadata
// server minted no Google identity token for it on either try. The listener said nothing, and
// the kubelet rewrites the file in place and the metadata server answers again, so
// retryableDeliveryFailure tries again.
const listenerAccountTokenPrefix = "envoy listener account token: "

// deliveryErrorText is the failure a delivery records for a listener error. Its prefix keeps a
// take-over's failures (listenerUnreachablePrefix) and an account token Dispatch could not present
// (listenerAccountTokenPrefix), which a later try can outlast, apart from the listener's own
// answers (listenerAnsweredPrefix), because retryableDeliveryFailure reads the recorded text. The
// account token's failure names its file, never the token.
func deliveryErrorText(err error) string {
	reason := strings.TrimPrefix(err.Error(), "envoy listener unavailable: ")
	switch {
	case errors.Is(err, dispatchenvoy.ErrAccountToken):
		return listenerAccountTokenPrefix + err.Error()
	case errors.Is(err, dispatchenvoy.ErrUnreachable):
		return listenerUnreachablePrefix + reason
	case errors.Is(err, dispatchenvoy.ErrUnavailable):
		return listenerAnsweredPrefix + reason
	}
	return err.Error()
}

// listenerTakeoverWindow is how long, from its first try, a sender keeps trying a listener that
// is being replaced. The listener's take-over is meant to end within 10 seconds (INFRA-557), so a
// send made at its start still reaches the session once the successor answers; the two seconds
// past that target leave room for the last backoff. A session that is really gone settles
// "no live session" that much later than its first try. It is the window every deployment runs:
// Deps.ListenerTakeoverWindow replaces it only when set, which routes.BuildAppContext does only
// for a cmd/dispatch process under the test hooks (DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW).
const listenerTakeoverWindow = 12 * time.Second

// takeoverFirstBackoff is the wait before a sender's first retry; each later wait doubles it,
// up to takeoverMaxBackoff (takeoverBackoff), so a short blip costs a quarter second and a full
// take-over a try every two seconds.
const (
	takeoverFirstBackoff = 250 * time.Millisecond
	takeoverMaxBackoff   = 2 * time.Second
)

// takeoverBackoff is the schedule of a sender's waits between its tries at a listener being
// replaced, read by the wait it last used (Next): takeoverFirstBackoff doubling up to
// takeoverMaxBackoff.
var takeoverBackoff = retry.Backoff{Base: takeoverFirstBackoff, Cap: takeoverMaxBackoff}

// retryableDeliveryFailure reports whether a failure a try recorded is one a later try can
// outlast: a listener take-over's or outage's - the listener unreachable
// (listenerUnreachablePrefix: a connection refused, reset or timed out, or an outage status, a
// 408, a 429 or a 5xx but 500, but never listenerNotConfiguredText), a receipt timeout, a send
// whose store the listener could not confirm (storeUnconfirmedText), or the listener holding no
// record of the session yet - "no live session" (contracts.NoLiveSession), as the registry read is
// recorded and as the send's own 404 words it - and an account token Dispatch could not present
// (listenerAccountTokenPrefix), which the next try reads again. A receipt timeout and an
// unconfirmed store are safe to repeat because the retry carries the same idempotency key, which
// the listener recognises as a repeat (DELIVERY_DUPLICATE_WINDOW_MS in packages/contracts).
// Anything else is the listener's answer - a session that does not take this mode, a send it
// refused, a status it chose such as a 401 for a token it refuses or a 500 for a record it cannot
// decode (listenerAnsweredPrefix) - which no successor answers differently, and the attempt
// settles with it at once.
//
// It reads the recorded text rather than the error behind it because a resumed mention's first
// try sends with the resolve error its row already holds (mentionResolutionFor), which survives
// only as that text.
func retryableDeliveryFailure(failure string) bool {
	switch {
	case failure == listenerNotConfiguredText:
		return false
	case failure == receiptTimeoutText,
		failure == storeUnconfirmedText,
		strings.HasPrefix(failure, listenerUnreachablePrefix),
		strings.HasPrefix(failure, listenerAccountTokenPrefix),
		strings.HasPrefix(failure, contracts.NoLiveSession):
		return true
	}
	return false
}

// takeoverRetry paces one sender's tries at a listener that is being replaced, from the moment of
// its first try. A comment mention's first try is its resolution before the comment's transaction
// (resolveThroughTakeover), so its window spans that resolution and the sender's tries after the
// commit together, unless the send waits on a held lane first, which starts a window of its own at
// its delivery (mentionSend.takeover).
type takeoverRetry struct {
	// clock is the server's: the moment the first try was made, the span since it and the wait
	// between two tries are all read from it, so a test that drives a fake decides when the
	// window runs out rather than racing the wall clock (again).
	clock   clock.Clock
	first   time.Time
	backoff time.Duration
	// window is how long after first a try may still start: listenerTakeoverWindow, or the
	// server's Deps.ListenerTakeoverWindow when set.
	window time.Duration
}

// newTakeoverRetry starts the pacing of a sender about to make its first try, in this server's
// take-over window and on this server's clock.
func (s *server) newTakeoverRetry() takeoverRetry {
	return takeoverRetry{
		clock:   s.clock(),
		first:   s.clock().Now(),
		backoff: takeoverBackoff.Next(0),
		window:  cmp.Or(s.deps.ListenerTakeoverWindow, listenerTakeoverWindow),
	}
}

// retry is the one take-over loop every sender runs: it makes a try, and while again allows
// another after a take-over's failure, renews and tries again. try makes one try and returns its
// failure, "" for one that succeeded, leaving whatever else the try produced - the outcome the
// sender settles with - in its caller's variables. renew prepares the next try of an attempt - it
// resolves again what the attempt names and renews the claim - and reports whether this sender
// still holds the attempt; a sender that no longer does makes no further try and settles with the
// last one, and an error from renew ends the tries with that error, which retry returns. renew is
// nil for tries that hold no attempt (resolveThroughTakeover).
func (r *takeoverRetry) retry(ctx context.Context, try func() string, renew func() (bool, error)) error {
	failure := try()
	for r.again(ctx, failure) {
		if renew != nil {
			held, err := renew()
			if err != nil {
				return err
			}
			if !held {
				break
			}
		}
		failure = try()
	}
	return nil
}

// resolveThroughTakeover resolves one target as resolveMentionTarget does, with nothing held,
// and, when wait is set, waits out a listener take-over the way a sender does: a resolution whose
// outcome is a take-over's (retryableDeliveryFailure) is taken again after takeoverRetry's backoff
// until the listener answers otherwise or the window closes. A comment resolves this way the
// mentions and the route its transaction decides suppress_route and the payload's mentions from,
// which the outbox's session routes skip, so those are decided on what the listener answered
// rather than on its silence.
//
// It returns the pacing with the resolution, and the mention's sender after the commit carries on
// in it (deliverResolvedCommentMention) rather than opening a window of its own: a resolution that
// already waited the window out settles with its outcome on that sender's first try, so a comment's
// request waits about one window for a take-over, however long it spent resolving. A send that
// waits on a held lane starts a window of its own at its delivery, as that wait has no bound
// (mentionSend.takeover).
func (s *server) resolveThroughTakeover(
	ctx context.Context, target, delivery string, wait bool,
) (ResolvedMention, takeoverRetry) {
	takeover := s.newTakeoverRetry()
	var resolved ResolvedMention
	resolve := func() string {
		resolved = s.resolveMentionTarget(ctx, target, delivery, s.commentLookupBound(target))
		return resolved.ResolveError
	}
	if !wait {
		resolve()
		return resolved, takeover
	}
	// A try that holds nothing has nothing to renew, so retry answers no error.
	_ = takeover.retry(ctx, resolve, nil)
	return resolved, takeover
}

// commentLookupBound is the bound on one try of a comment's listener lookup of target, read as
// that try starts: mentionLookupTimeout on every server the deployment builds, which sets no
// mentionLookupBound, and whatever a test set for that target otherwise.
func (s *server) commentLookupBound(target string) time.Duration {
	if s.mentionLookupBound != nil {
		return s.mentionLookupBound(target)
	}
	return mentionLookupTimeout
}

// again reports whether the sender tries once more after a try that recorded failure, having
// waited out the backoff first: only for a take-over's failure, and only while that next try still
// starts inside the window (listenerTakeoverWindow unless the server sets another). Otherwise, or
// when ctx ends during the wait, the sender settles its attempt with failure.
//
// A sender that tries again renews its claim before the try and settles on the claim it renewed
// last, so a claim never ages toward the lease model.DeliveryClaimFreeSQL judges while its sender
// is still trying: the delivery sweep finds nothing to take, and a person's Retry finds the
// attempt held.
func (r *takeoverRetry) again(ctx context.Context, failure string) bool {
	if !retryableDeliveryFailure(failure) || r.clock.Now().Sub(r.first)+r.backoff > r.window {
		return false
	}
	if r.clock.Sleep(ctx, r.backoff) != nil {
		return false
	}
	r.backoff = takeoverBackoff.Next(r.backoff)
	return true
}

// attemptClaim is the attempt one sender owns and the claim it holds on it. The two travel
// together because every statement of that sender's settle transaction is scoped to the pair.
//
// A claim transaction takes a pending attempt only while no sender holds it
// (model.DeliveryClaimFreeSQL, selected beside the row it locks): nobody claimed it, or whoever
// did never came back within model.DeliveryClaimLapse. A sender renews its claim before every
// try (takeoverRetry), and a try is bounded by the listener client's own window (five seconds on
// the server's clock, DepsInput.EnvoyTimeout in a test) and the short transaction that records
// its outcome, so a claim older than the lease was left by a process that died before its settle.
// Postgres judges it, against the claimed_at Postgres itself wrote: a Dispatch task whose clock ran
// ahead of the database would otherwise read every live claim as lapsed, and one that ran behind
// could never resume a stranded attempt.
//
// A retry beside a live claim takes an attempt of its own rather than two senders driving one. A
// retry beside a lapsed claim resumes that attempt under its original number, and so its
// original idempotency key, whose repeat of a send that did land is recognised and dropped
// (DELIVERY_DUPLICATE_WINDOW_MS in packages/contracts), and in the mode that attempt's row
// pinned rather than the one asked for. For a comment mention that is the whole of it: its key
// names the mention's own mode, not the attempt's (model.CommentMentionIdempotencyKey), so a
// resumed attempt's frame goes under the key its earlier frame went under whichever mode either
// was sent in (claimCommentDeliveryAttempt). A targeted message's key is mode-scoped, so a retry
// there in another mode may not ride that row at all: it settles the stranded attempt and opens
// an attempt of its own (deliverMessageResuming).
type attemptClaim struct {
	attempt   int
	claimedAt time.Time
}

// deliveryOutcome maps what a send reported to the state and error an attempt row records.
// queued is the listener's own word that it stored the message for a recipient that will take it
// later rather than handing it to one now: a session it knows and that is not running
// (dispatchenvoy.SendStateStopped on the send's answer), or a role no live session holds, whose
// message it keeps for the role's next holder (dispatchenvoy.RolePublishResult.Kept). The send's
// answer decides it, not the registry read before it, so a session whose read showed it live and
// whose process had gone by the send - one that crashed with its registry entry still in place -
// is recorded queued too, and a role a live session claimed by the publish is recorded sent.
func deliveryOutcome(deliveryError string, queued bool) (string, *string) {
	switch {
	case deliveryError != "":
		return model.DeliveryStateFailed, &deliveryError
	case queued:
		return model.DeliveryStateQueued, nil
	}
	return model.DeliveryStateSent, nil
}

// receiptError renders an attempt row's nullable error as the string a receipt payload carries.
func receiptError(failure *string) string {
	if failure == nil {
		return ""
	}
	return *failure
}

// settleDeliveryAttempt runs the settle transaction of a delivery, for comment mentions and
// targeted messages alike: it records what the send did on the claimed attempt row and appends
// that attempt's receipt, holding no listener call.
//
// The receipt's owner is locked before the attempt row, the order every other delivery
// transaction takes them in. Locking the attempt first and the owner second - which appending
// the event alone would do - inverts that order against the claim transaction and deadlocks two
// concurrent retries of the same comment or message.
//
// Both statements this transaction makes are scoped to the claim this sender took, because two
// senders can hold one attempt: a claim outlives its sender by model.DeliveryClaimLapse, and a
// sender that comes back after that lease lapsed finds the attempt resumed by someone else.
// Only the sender the row's claim still names settles it or pays anything on it; the other
// leaves the row as it found it.
//
// settle updates the pending row this sender claimed and returns it. When settle is nil or
// returns pgx.ErrNoRows, answered reads the row, whether its claim is still this sender's, and
// the reply that settled it. In that case reported supplies only the owner to lock.
// Whether the attempt's receipt is still owed is a property of the row: both reply handlers append
// the attempt's own delivery receipt on their error branch and only *.answered on their body
// branch, and only the body branch records a reply. So this transaction owes the receipt when
// settle wrote the row, or when the row whose claim it still holds carries a reply_id.
//
// The receipt appended is receiptOf of the row the transaction leaves: the row settle wrote, or,
// on the answered branch, the row whose claim this sender still holds, with its reply. It states
// what that row records rather than what this send reported, so every attempt carries exactly one
// receipt and that receipt agrees with its row. reported is the attempt row the caller means to
// write, built before the transaction - what the send reported, or a supersede's failure - and the
// owner of its receipt (receiptOf(reported)), the comment's or the message's, is the one locked
// first. Every row the transaction can leave is of the same attempt, so its receipt has that owner
// too. A delivery's settle (completeCommentDelivery, completeMessageDelivery) first reads, under
// the owner lock, whether the outbox already read the listener's notice that the copy it kept for
// a role ended (keptDeliveryExpired), and finding it writes the attempt failed in place of queued,
// in its one guarded update, so the receipt states that failure.
//
// stated queues what the attempt states in the node and tuple store in the batch that appends the
// receipt, right after the receipt: the node of the session a sent attempt reached
// (graphstore.QueueReached), caused by the receipt as the id sequence left it
// (graphstore.LatestEvent), as a comment's node is caused by the event that stored it. The
// receipt and the facts are one statement batch, so the store costs the settle no statement of
// its own. It runs only where settle itself wrote the row; an owed receipt the answered branch
// appends states nothing, the reply that answered the attempt having written its own facts. A
// settle that states nothing passes nil.
func settleDeliveryAttempt[T any](
	ctx context.Context,
	s *server,
	reported T,
	settle func(context.Context, pgx.Tx) (T, error),
	answered func(context.Context, pgx.Tx) (row T, mine bool, replyID *string, err error),
	receiptOf func(T) model.Event,
	stated func(b *store.WriteBatch, attempt T) error,
) (T, error) {
	var zero T
	tx, err := s.begin(ctx)
	if err != nil {
		return zero, err
	}
	defer tx.Rollback(ctx)
	if err := s.deps.Events.LockOwners(ctx, tx, receiptOf(reported)); err != nil {
		return zero, err
	}
	var attempt T
	wrote := false
	if settle != nil {
		attempt, err = settle(ctx, tx)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return zero, err
		}
		wrote = err == nil
	}
	if !wrote {
		settled, mine, replyID, err := answered(ctx, tx)
		if err != nil {
			return zero, err
		}
		if !mine || replyID == nil {
			if err := tx.Commit(ctx); err != nil {
				return zero, err
			}
			return settled, nil
		}
		// The owed receipt reports the same attempt of the same message or comment, so its
		// owner is the one locked above.
		attempt = settled
	}
	var event model.Event
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		if err := s.deps.Events.QueueAppend(b, receiptOf(attempt), func(written model.Event) { event = written }); err != nil {
			return err
		}
		if stated == nil || !wrote {
			return nil
		}
		return stated(b, attempt)
	}); err != nil {
		return zero, err
	}
	if err := tx.Commit(ctx); err != nil {
		return zero, err
	}
	s.publish(ctx, event)
	return attempt, nil
}

// finishCutSettle hands to the server's background work what is left of sending a delivery
// attempt once err ended a step its sender took after the attempt committed, where err is a bound
// of the server's on the caller's wait (cutByABound). Such a bound ends a transaction at its wait
// for a write slot or for the owner lock, before it has written anything: the settle transaction
// (settleDeliveryAttempt), after the send it records went out, or a step before it that records
// the resolution, renews or re-checks this sender's claim, or gives that claim back. Nothing else
// would finish that attempt: the delivery sweep owes only a pending one, so an attempt the session
// answered meanwhile would keep its reply and never carry its receipt. So finish runs again on
// detachedFrom and a hold mark of its own (poolguard.ForConcurrentWorker, since the caller goes on
// reading), whose waits are on its own context alone: the same settle (completeMessageDelivery,
// completeCommentDelivery), or, for any other step, the give-back of this sender's claim
// (giveBackMessageDelivery, which deliverMessageResuming also runs after its queued publish's exit
// cutoff, and giveBackCommentDelivery). The caller is still handed the error, on which it answers
// what is stored (answerCommittedAttemptCut, storedMessageSendCut). That context carries no
// caller's write mark, so that run is never handed off itself: it settles the row this sender's
// claim still names, or gives that claim back where the row is still pending under it, appends the
// receipt a reply left owed, or changes nothing on an attempt another sender has taken over since.
// A failure of it is logged once, with attempt, which names the attempt as the delivery sweep's
// lines do.
//
// Only a caller's step is handed off, one whose context carries the caller's write mark
// (store.CallerWriteDeadline), a cut by the shutdown included: the hand-off is counted before the
// call returns, and a stopping server waits for its background work before its pool closes
// (waitBackground), so the finish still lands. A process that dies first leaves the attempt as the
// cut left it: one still pending under this sender's claim is sent again by the delivery sweep once
// that claim lapses, and one a reply settled keeps its reply and never carries its receipt. The
// server's own senders carry no such mark, and what ends their step is their own context's end, a
// mention lane's drain deadline, after which nothing waits for the background work. A supersede
// (supersedeCommentDelivery) is not handed off: an attempt whose supersede a bound ended stays
// pending, and once no sender holds it the delivery sweep settles it superseded
// (settleSupersededMentions).
//
// Its callers call it only once the step failed, so a step that succeeds reads no context value,
// and build finish there on copies of their inputs, so a step that succeeds moves none of them to
// the heap.
func (s *server) finishCutSettle(ctx context.Context, err error, finish func(context.Context) error, attempt ...any) {
	if _, caller := store.CallerWriteDeadline(ctx); !caller || !s.cutByABound(ctx, err) {
		return
	}
	finishing := poolguard.ForConcurrentWorker(detachedFrom(ctx))
	s.detached.Go(func() {
		if err := finish(finishing); err != nil {
			slog.Error("dispatch: finish the settle of a delivery attempt a bound of the server's ended",
				append(attempt, "error", err)...)
		}
	})
}

// deliveryCommittedError wraps an error met after a delivery attempt committed
// (deliverMessageResuming, deliverResolvedCommentMention), carrying that attempt's number so a
// Retry whose bound ends a later step - the settle's wait for the owner lock among them - can
// read back and answer with the stored attempt instead of refusing 503. Unwrap exposes the
// underlying error to errors.Is and errors.As (cutByABound, writeHandlerError), so every other
// caller sees the error it wraps unchanged.
type deliveryCommittedError struct {
	attempt int
	err     error
}

func (e *deliveryCommittedError) Error() string { return e.err.Error() }
func (e *deliveryCommittedError) Unwrap() error { return e.err }

// afterAttemptCommitted wraps err in a deliveryCommittedError for attempt, answering nil when
// err is nil.
func afterAttemptCommitted(attempt int, err error) error {
	if err == nil {
		return nil
	}
	return &deliveryCommittedError{attempt: attempt, err: err}
}

// committedAttemptCut reports whether err ended a Retry after its attempt committed by a bound of
// the server's (cutByABound), answering that attempt's number when it did. A bound that ended the
// Retry before its attempt committed carries no deliveryCommittedError and answers false, so the
// caller refuses 503 with nothing stored.
func (s *server) committedAttemptCut(call context.Context, err error) (int, bool) {
	var committed *deliveryCommittedError
	if !errors.As(err, &committed) || !s.cutByABound(call, err) {
		return 0, false
	}
	return committed.attempt, true
}

// answerCommittedAttemptCut answers a Retry that err ended after its attempt committed
// (committedAttemptCut), and reports whether it answered: it reads that attempt back by its
// number (load), logs one WARN line naming the Retry's item (id) and the attempt and nothing of
// the error, and answers 201 with the attempt as the store holds it. A bound that ended the
// attempt's settle left that settle to the server's background work, which records what the send
// did once it can take the owner lock (finishCutSettle); one that ended any other step left that
// work to give back the claim of an attempt still pending under it, which the delivery sweep then
// sends, or to append the receipt a reply left owed. A read that fails is answered as every other
// failure of a handler is (writeHandlerError). For any other err it writes nothing and answers
// false, and the caller refuses the Retry. retry names the Retry in the WARN line.
func answerCommittedAttemptCut[T any](
	s *server, w http.ResponseWriter, r *http.Request, err error,
	retry string, id slog.Attr, load func(attempt int) (T, error),
) bool {
	attempt, cut := s.committedAttemptCut(r.Context(), err)
	if !cut {
		return false
	}
	stored, loadErr := load(attempt)
	if loadErr != nil {
		s.writeHandlerError(w, r, loadErr)
		return true
	}
	slog.Warn("dispatch: a bound of the server's ended "+retry+" after its attempt committed; the server finishes a settle the bound ended "+
		"in the background, and the delivery sweep sends an attempt it left unsent",
		id, "attempt", attempt)
	WriteJSON(w, http.StatusCreated, stored)
	return true
}

// keptDeliveryExpired is the state, error and envelope an attempt of post records, given the ones
// its send reported: state, failure and envelopeID as they are, or, when the send reported the
// copy the listener kept for a role (target, "role:" and the role, routeRole) as queued under
// envelopeID and the outbox has already read the listener's notice that that copy ended with no
// session taking it (store.ReadKeptDeliveryExpiry, kept_delivery_expiries), failed, the failure
// that says whether the copy's forward may have reached the role's holder
// (model.KeptDeliveryExpiredError), and no envelope - what the outbox's own settle would have left
// had it found the attempt queued. It reads, in tx, under the post's owner lock, which is what
// orders it against the outbox's record of the notice, and answers any other attempt as reported
// without a read: one that is not queued, names no envelope, or is not to a role. The record names
// the role the attempt targets, so a notice stored for another role's copy is never found for it.
func keptDeliveryExpired(
	ctx context.Context, tx pgx.Tx, post listenerwire.DispatchPost, target, state string, failure, envelopeID *string,
) (string, *string, *string, error) {
	role := routeRole(target)
	if role == "" || state != model.DeliveryStateQueued || envelopeID == nil {
		return state, failure, envelopeID, nil
	}
	forwardUnconfirmed, found, err := store.ReadKeptDeliveryExpiry(ctx, tx,
		store.KeptDeliveryExpiry{EnvelopeID: *envelopeID, Role: role, PostKind: post.Kind, PostID: post.ID})
	if err != nil {
		return "", nil, nil, err
	}
	if !found {
		return state, failure, envelopeID, nil
	}
	expired := model.KeptDeliveryExpiredError(forwardUnconfirmed)
	return model.DeliveryStateFailed, &expired, nil, nil
}
