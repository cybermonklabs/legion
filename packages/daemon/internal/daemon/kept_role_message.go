package daemon

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// keptRoleMessageHoldBound is how long a message the daemon publishes with keep to a role and no
// source session (keptRoleMessage) waits for a session to hold its role, counted from the later of
// its row's making and the role's last ready (keptRoleMessageEnded): the hour the Envoy listener
// kept such a message for (its keep window, roleKeepWindow in
// packages/envoy/cmd/listener/role_keep.go) before it refused to keep a publish that names no
// source session. So a session of the role that comes within the hour gets the message, as it got
// the kept copy, and one that comes later does not, as it did not.
const keptRoleMessageHoldBound = time.Hour

// keptRoleMessage is one row that publishes with keep to the role of its issue and names no source
// session, as its executor words it. publishKeptToRole runs the one flow every such executor
// takes; the executors differ only in the claim they publish to, in these words and in what they
// do with the row's end (keptRoleMessageUndelivered).
type keptRoleMessage struct {
	// what names the kind in the end's error: "the hook prompt".
	what string
	// subject names this message in the row's waits and errors: "the review hook's prompt for
	// ACME-1", "the end of ACME-1's testing phase".
	subject string
	// who names the role in the end's clauses: "the implementer", "the role".
	who string
	// after names the moment the message's hour runs from: "the hook fired", "the phase ended".
	after string
	// took names the message in the hour's clause: "it", "the message".
	took    string
	role    claim.Role
	message string
	// kept is the Info line logged, with fields, when a listener keeps the message for the role's
	// next holder.
	kept   string
	fields []any
}

// keptRoleMessageUndelivered is a kept role message's row ending undelivered
// (keptRoleMessageEnded): why is the clause that says why no session of its role will be handed
// it, which each executor words its end with. An executor that tells the issue finishes its row as
// a failure no retry repairs (permanentRefusal), with a message on the issue that carries why
// (finishRefused); one that tells nobody logs it and ends its row.
type keptRoleMessageUndelivered struct {
	what  string
	why   string
	cause error
}

func (e *keptRoleMessageUndelivered) Error() string {
	return e.what + " is not delivered, because " + e.why + ": " + e.cause.Error()
}

func (e *keptRoleMessageUndelivered) Unwrap() error { return e.cause }

// errKeptRoleMessagePastItsHour and errKeptRoleMessageRoleNotComing are the causes
// keptRoleMessageEnded gives a message it ends before any attempt to publish it. A message past
// its hour carries pastItsHour, worded with the executor's moment, which is
// errKeptRoleMessagePastItsHour (errors.Is).
var (
	errKeptRoleMessagePastItsHour   = errors.New("the message's hour has passed")
	errKeptRoleMessageRoleNotComing = errors.New("the role's claim failed to start or is over")
)

// pastItsHour is the cause of a kept role message whose hour has passed, after naming the moment
// the hour ran from: "the hour after the hook fired has passed".
type pastItsHour struct{ after string }

func (e pastItsHour) Error() string { return "the hour after " + e.after + " has passed" }

func (pastItsHour) Is(target error) bool { return target == errKeptRoleMessagePastItsHour }

// keptRoleMessageEnded is the end of a kept role message's row that no attempt to publish it can
// change, and nil while the message may still be delivered, read from launch, the claim's one
// read of this attempt (deliveryLaunchOf). publishKeptToRole runs it at the top of every attempt,
// before anything publishes. Two ends:
//   - A role whose claim has failed, or is over (claimNotComing), gets no session that holds the
//     role again. Where the supervisor holds no machine of token, the stored claim is read
//     (heldClaim), so the row ends as the held machine ends it.
//   - A message whose hour has passed: keptRoleMessageHoldBound from the later of the row's making
//     and the role's last ready (supervise.Claim.LastReady). So the hour a launched session has is
//     its own, as the kept copy's was counted from its publish. While the wake pacing holds the
//     role's launch (claimLaunch.parked), the row waits for the launched session, and the hour does
//     not end it then. The start the daemon's boot gives a role the project release stopped is
//     waited for the same way: a row the release held, which runs only after that boot, waits for
//     that start and for its session to hold the role (claimLaunch.bootStart), and its hour runs
//     from that session's ready.
//
// So a session that held the role all along is not handed a message past its hour, and a failed
// or over role is never published to. A failed read of the over mark is the attempt's error. A row
// the project release holds never comes here before the next boot (the outbox's releaseHolds puts
// it back unrun, with no attempt counted), so nothing ends it while the release holds it. After
// that boot, for a role the release stopped, the hour cannot end the row while the boot's start is
// coming (claimLaunch.bootStart) and then runs from that session's ready; for any other role the
// release's time counts toward the hour.
func (r *outbox) keptRoleMessageEnded(ctx context.Context, row record.OutboxRow, token claim.Token, launch claimLaunch, m keptRoleMessage) (*keptRoleMessageUndelivered, error) {
	start := row.CreatedAt
	view := launch.view
	if launch.machine == nil {
		stored, err := r.heldClaim(ctx, nil, token)
		if err != nil {
			return nil, err
		}
		view = stored
	}
	gone, err := r.claimNotComing(ctx, view)
	if err != nil {
		return nil, err
	}
	if gone != "" {
		return &keptRoleMessageUndelivered{what: m.what, cause: errKeptRoleMessageRoleNotComing,
			why: fmt.Sprintf("%s's claim %s, so no session of it will hold the role again", m.who, gone)}, nil
	}
	if launch.machine != nil {
		if launch.parked || launch.bootStart {
			return nil, nil
		}
		if launch.view.LastReady.After(start) {
			start = launch.view.LastReady
		}
	}
	if r.now().Sub(start) >= keptRoleMessageHoldBound {
		return &keptRoleMessageUndelivered{what: m.what, cause: pastItsHour{after: m.after},
			why: fmt.Sprintf("the hour after %s passed and no session of %s took %s", m.after, m.who, m.took)}, nil
	}
	return nil, nil
}

// claimNotComing says, in the claim words, why no session of view's claim will hold its role
// again, and is "" for every other claim: "failed to start" for a failed claim, and "is over" for
// an over one (overClaimsOf). A queued claim that is not over holds its role, and its next start
// brings a session of it back.
func (r *outbox) claimNotComing(ctx context.Context, view supervise.ClaimView) (string, error) {
	switch view.State {
	case supervise.StateFailed:
		return "failed to start", nil
	case supervise.StateQueued:
		over, err := r.overClaimsOf(ctx, view.Issue)
		if err != nil {
			return "", fmt.Errorf("read whether claim %s is over: %w", view.Token, err)
		}
		if over[view.Token] {
			return "is over", nil
		}
	}
	return "", nil
}

// overClaimsOf is the set of issue's claims that the store marks over (claims.over, read with the
// issue's claims, record.Store.IssueClaims): each a queued claim whose issue left the workflow for
// good, which holds no role. A claim the store holds no row of is not over.
func (r *outbox) overClaimsOf(ctx context.Context, issue string) (map[claim.Token]bool, error) {
	var claims []record.IssueClaim
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) (err error) {
		claims, err = r.records.IssueClaims(ctx, tx, r.project, issue)
		return err
	}); err != nil {
		return nil, err
	}
	over := make(map[claim.Token]bool)
	for _, c := range claims {
		if c.Over {
			over[c.Token] = true
		}
	}
	return over, nil
}

// publishKeptToRole is the one flow of a kept role message's row (keptRoleMessage). Each attempt
// reads the role's claim once (deliveryLaunchOf), then:
//
//   - The row's end, read before anything publishes (keptRoleMessageEnded): a role whose claim
//     failed to start or is over, or an hour that passed with no launch held by the wake pacing. It is
//     answered as the *keptRoleMessageUndelivered, with no error, and the executor words the end.
//   - A launch the wake pacing holds is waited for until it runs, the claim read again at its turn
//     or parkedWakeBound on, whichever comes first (parkedWait). A role the daemon's boot starts
//     after a project release is waited for until its session holds the role again
//     (claimLaunch.bootStart, bootStartWait). Each wait carries its own sentence.
//   - The publish, with keep, to the Envoy topic of the role's claim (notify.RoleTopicPrefix and
//     the claim's token), under the row's own key, through the gate every publish of the outbox
//     goes through (publishKept). A retry of the row while its copy is still on the role's kept
//     lane stores nothing new; notify.HTTPPublisher.PublishKept gives the listener's answers and
//     what a repeat after the copy's hand-over does.
//
// What each answer of the publish does to the row:
//
//   - a live holder took the message: the row ends, with nothing logged;
//   - the listener kept the message on the role's kept lane for one hour: the row ends with kept
//     logged at Info with fields, the listener being the message's keeper from there; a listener
//     that refuses to keep a publish naming no source session, as none of these messages names
//     one, never answers so;
//   - no live session holds the role and the listener kept nothing (notify.ErrNoHolder), the
//     role's claim records a session it does not hold and nothing was published (the gate's
//     notify.ErrNoHolder), or a holder the listener calls unresponsive
//     (notify.ErrHolderUnresponsive): the row is the message's keeper, so it waits
//     (wait.ErrWaiting), tried again on its backoff, until a session of the role holds it or an
//     attempt's keptRoleMessageEnded ends the row. A launched session claims the role a few
//     attempts after its launch, and a role with no claim yet may be started
//     inside the hour. A refused publish stores nothing, so the one publish a session takes is the
//     one it is handed, and a retry of a publish whose answer was lost is stored once, under the
//     row's own key (record.OutboxPublishKey), which every attempt sends;
//   - the listener refused the message itself (notify.ErrMessageRefused): the error is returned,
//     and the row ends at that run with one ERROR line and no follow-up of the kind
//     (messageRefused, permanentRefusal, finishRefused);
//   - every other failure: the error is returned, wrapped with the message's subject, and the row
//     keeps its retry.
//
// The row is not held for a holder as an architect's notice is held, and it can reach a later
// session than the one it was written for: for a role nobody claims, the listener hands a kept
// copy to the first session that claims the role inside the hour, and a waiting row reaches the
// first session that holds the role inside the hour after the later of the row's making and the
// role's last ready (keptRoleMessageHoldBound, keptRoleMessageEnded), which can be a later round's.
// That is intended — the role's topic names the issue's role, not one session of it — and the hour
// bounds it: the listener drops a copy no live holder took inside its hour (roleKeepWindow,
// packages/envoy/cmd/listener/role_keep.go), and a row ends at its own, so no session is handed a
// message past its hour, and each message names its move back or its phases, so its reader judges
// which round it was for.
//
// All nine executors that publish to a role's topic, these three among them, end a row whose
// message the listener refuses for itself (notify.ErrMessageRefused) at that run, with one ERROR
// line and no follow-up of the kind (messageRefused, permanentRefusal, finishRefused): no notice,
// no message on the issue, not the one an undelivered hook prompt writes either. A notice of a pod
// no path can read writes only how it ended on the store's record of that read
// (refusedNoReaderEnd). The listener refuses the same message the same way however often it is
// sent, so a retry would never end.
//
// The six other executors each have their own rules for the publisher's other answers:
// updateAsk, through publishToRole, ends the row for a topic with no holder, but for the running
// project release's ask, which waits for a holder until the release's bound, and retries every
// other failure; deliverNotice, an architect's notice, holds the row for a topic with no holder
// while the owning architect can hold its role again (noticeAnswered); roleMessage waits for a
// claim the boot starts after a project release (awaitsBootStart) and otherwise ends the row for
// a topic with no holder, waits for a holder the listener calls unresponsive
// (notify.ErrHolderUnresponsive), and ends the row for a holder that refuses the delivery mode
// (notify.ErrRefusedByHolder) or a forward the listener's own NATS grant denies
// (notify.ErrPublishDenied); mergeQueueRemoval, the merger's message of a removal from the merge
// queue, holds the row for a topic with no holder and for an unresponsive holder while the
// merger's claim has not failed, and retries every other failure
// (merge_queue_removal.go); mergeForwardMessage, a message of a merge forward, holds its row the
// same way while the role's claim has not failed and the merge forward still
// stands at the row's head (merge_forward.go), those two publishing through the deliverHeld they
// share; and controllerNotice, every notice told to the project's controller, publishes only once
// the registered controller session holds the controller's role live, and holds its row for a
// topic with no live holder, however long that lasts. Each of those six publishes with keep:
// false: deliverNotice, the two through deliverHeld and controllerNotice hold their own row, and a
// kept copy beside it would be a second keeper of one message; roleMessage's message is stale by
// the time a role nobody holds is claimed; and updateAsk's round ends at its bound whether or not
// the role answers, and the project release counts a role as asked only once a live session took
// its ask (publishToRole). So whoever changes the rule for a topic with no holder must read all
// nine executors, the three of this flow among them, not this function alone.
func (r *outbox) publishKeptToRole(ctx context.Context, row record.OutboxRow, token claim.Token, m keptRoleMessage) (*keptRoleMessageUndelivered, error) {
	launch, err := r.deliveryLaunchOf(ctx, token)
	if err != nil {
		return nil, err
	}
	if ended, err := r.keptRoleMessageEnded(ctx, row, token, launch, m); err != nil || ended != nil {
		return ended, err
	}
	if launch.parked {
		return nil, r.parkedWait(launch.turn, fmt.Sprintf("%s waits for its %s's launch, which the wake pacing holds until %s",
			m.subject, m.role, launch.turn.UTC().Format(time.RFC3339)))
	}
	if launch.bootStart {
		return nil, bootStartWait(m.subject, launch.view, launch.bootUntil)
	}
	keeps, err := r.publishKept(ctx, notify.RoleTopicPrefix+string(token), m.message, m.message, record.OutboxPublishKey(row.ID, row.CreatedAt))
	switch {
	case err == nil:
		if keeps {
			r.log.Info(m.kept, m.fields...)
		}
		return nil, nil
	case errors.Is(err, notify.ErrNoHolder), errors.Is(err, notify.ErrHolderUnresponsive):
		return nil, wait.Errorf("%s waits for a session to hold its %s's role: %w", m.subject, m.role, err)
	}
	return nil, fmt.Errorf("publish %s to its %s: %w", m.subject, m.role, err)
}
