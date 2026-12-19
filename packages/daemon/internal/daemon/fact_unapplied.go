package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/alertline"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The facts a claim's machine reports, its launches, its readies and its failures, are applied
// live (launchStarted, terminal) and at the boot's replays (replayLaunches, replayTerminal). One
// that fails to apply must not stop a project's daemon at every start, as the ready of
// INFRA-8856's planner stopped INFRA's on 2026-12-19. So a failure is sorted:
//
//   - The store's (storeFailure): a failure the Transact policy calls transient (a failover, a
//     deadlock or serialization failure, a server starting or stopping, a commit shown not to
//     have happened, a write pgx knows never reached the server), a commit whose outcome the
//     store could not say, a lost connection whatever pgx marks it (a connection the store would
//     not open, *pgconn.ConnectError: a refused dial, a rotated password; a reset or a close
//     after the statement was sent: *net.OpError, io.EOF, io.ErrUnexpectedEOF,
//     pgconn.ErrConnClosed), or a schema the binary is ahead of (42703, 42P01). Live, one the
//     Transact policy calls transient is tried again on backoff until it lands or the daemon
//     stops, each failed attempt logged (applyLive), and what is left stops the daemon (w.failed),
//     as every failed fact did before: the claim's state is durable, and the next boot migrates
//     and replays it. At a replay it ends the boot, as before.
//   - The fact's own: the store judged the fact, or the workflow refused it. The daemon goes on
//     without it (factUnapplied), which logs it at ERROR and alerts of it, and holds back every
//     later fact of the claim for the rest of the boot (heldBack), so none overtakes it.
//
// A fact left unapplied holds no processed_events row: its transaction rolled back. The next boot
// applies it again only where the store still holds it: a launch row with no applied fact
// (replayLaunches, in generation order, before any relaunch), and the claim's ready or failure at
// the launch the claim stores (replayTerminal). The hold keeps the claim's later facts from being
// applied in this boot, but not the claim from moving on: a ready the claim has moved past by the
// next boot (its next turn writes it working, a later launch writes another launch) is not
// applied again. A launch row whose fact fails at every boot holds its claim at every boot, until
// a release that fixes the defect, or a change of the state the fact reads, lets that row apply.

// Lines of a fact left unapplied (factUnapplied), of one held back behind it (heldBack), and of
// one the store refused (settleLive), each at ERROR, and of each failed attempt of a live apply
// (applyLive), at WARN for the first attemptWarnings attempts and at ERROR after them.
const (
	terminalUnappliedLine = "legion daemon left a claim's terminal fact unapplied"
	launchUnappliedLine   = "legion daemon left a claim's launch fact unapplied"
	heldBackLine          = "legion daemon held back a claim's fact behind an earlier one it left unapplied"
	storeRefusedLine      = "legion daemon could not apply a claim's fact: the store refused it, and the daemon stops"
	attemptFailedLine     = "legion daemon's attempt to apply a claim's fact failed"
)

// attemptWarnings is how many failed attempts of a live apply applyLive logs at WARN before it
// logs each at ERROR. The first three attempts and the waits after them span seven seconds of
// fault.Backoff; a failure still there after them holds the claim's machine long enough to be
// read as an error.
const attemptWarnings = 3

// The kinds of the alerts factUnapplied raises (alertline.Alert.Kind), each keyed by the fact's
// event id; past factAlertCap of a kind in a boot, one alert keyed <kind>/more.
const (
	terminalFactFailedAlert = "terminal-fact-failed"
	launchFactFailedAlert   = "launch-fact-failed"
)

// factAlertCap is how many facts of one kind one boot alerts of one by one: a defect that fails a
// class of facts fails one at each launch of each claim it reaches, and each alert is a line
// people read. The next fact of the kind raises one alert that more were left, and the ERROR lines
// name each.
const factAlertCap = 10

// alertRetryFirst and alertRetryMost are the waits between the attempts to publish an alert of a
// fact left unapplied whose publish failed (retryUntilApplied): alertline leaves a failed publish
// to its caller to try again.
const (
	alertRetryFirst = 5 * time.Second
	alertRetryMost  = 5 * time.Minute
)

// supervisionFact is one fact a claim's machine reports, as factUnapplied names it: its claim,
// issue, role ("" where the fact names none), launch (the claim's generation), what it is (the
// claim's state, or "launch") and its event id, the one ApplyFact records it under.
type supervisionFact struct {
	claim  claim.Token
	issue  string
	role   claim.Role
	launch uint64
	what   string
	event  string
}

func terminalFact(c supervise.Claim, state supervise.ClaimState) supervisionFact {
	return supervisionFact{claim: c.Token, issue: c.Issue, role: c.Role, launch: c.Generation, what: string(state), event: terminalEventID(c, state)}
}

func launchFact(fact intake.ClaimLaunched, role claim.Role) supervisionFact {
	return supervisionFact{claim: fact.Claim, issue: fact.Issue, role: role, launch: fact.Generation, what: "launch",
		event: launchEventID(fact.Claim, fact.Generation)}
}

// unappliedFacts is what one boot keeps of the facts it left unapplied: the claims they are of,
// whose later facts it holds back, the facts it alerted of and how many of each kind, and the kinds
// it said more were left of. The zero value is empty.
type unappliedFacts struct {
	mu      sync.Mutex
	claims  map[claim.Token]bool
	alerted map[string]bool
	counts  map[string]int
	more    map[string]bool
}

// holds says whether token has a fact left unapplied this boot.
func (u *unappliedFacts) holds(token claim.Token) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.claims[token]
}

// leave records event, a fact of kind of token, as left unapplied, and answers whether to alert
// of it by itself (each: the first time of each event, up to factAlertCap of its kind) or to say
// once that more of its kind were left (more).
func (u *unappliedFacts) leave(token claim.Token, kind, event string) (each, more bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.claims == nil {
		u.claims, u.alerted, u.counts, u.more = map[claim.Token]bool{}, map[string]bool{}, map[string]int{}, map[string]bool{}
	}
	u.claims[token] = true
	switch {
	case u.alerted[event]:
		return false, false
	case u.counts[kind] < factAlertCap:
		u.alerted[event] = true
		u.counts[kind]++
		return true, false
	case !u.more[kind]:
		u.more[kind] = true
		return false, true
	}
	return false, false
}

// storeFailure says whether err, a failed apply of a claim's fact, is the store's rather than the
// fact's own (this file's header). A lost connection is the store's whatever the Transact policy
// calls it: a refused dial carries no SQLSTATE and is not SafeToRetry (errors.As finds the
// *pgconn.ConnectError inside BeginRaw's joined error), and pgx answers a reset or a close after
// the statement was sent with the raw *net.OpError, io.ErrUnexpectedEOF or pgconn.ErrConnClosed,
// none marked SafeToRetry. A handler's reads before the transaction bring none of these here: a
// failed read is logged and dropped (the engine's ReadFact).
func storeFailure(err error) bool {
	if errors.Is(err, pg.ErrCommitOutcomeUnknown) || fault.PostgresCode(fault.Transact, "", err).Class == fault.Transient {
		return true
	}
	var connect *pgconn.ConnectError
	var network *net.OpError
	if errors.As(err, &connect) || errors.As(err, &network) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, pgconn.ErrConnClosed) {
		return true
	}
	var refused *pgconn.PgError
	return errors.As(err, &refused) && slices.Contains([]string{"42703", "42P01"}, refused.Code)
}

// replayEnds says whether a boot's replay ends on err, the failure of a replayed fact applied on
// fact, the fact's own bounded context: the daemon stopped (ctx), the fact's budget ran out, or
// the failure is the store's (storeFailure).
func replayEnds(ctx, fact context.Context, err error) bool {
	return ctx.Err() != nil || fact.Err() != nil || errors.Is(err, context.DeadlineExceeded) || storeFailure(err)
}

// lifetime is the context that ends at the daemon's stop (w.life): the end of a live fact's
// retries (applyLive) and of an alert's (factUnapplied). A runtime that holds none never stops.
func (w *workflowRuntime) lifetime() context.Context {
	if w.life == nil {
		return context.Background()
	}
	return w.life
}

// applyLive applies f, a claim's fact, as it happens (apply, on ctx, which no deadline and no
// cancellation ends: terminal's header says why), and tries a failure the store may clear again on
// backoff until one lands (pg.UntilCommitted), until the daemon stops (lifetime). The claim's
// machine waits on the attempts inside its decision, so each failed one is logged, with the claim,
// the fact's event id, the attempt and the error: at WARN for the first attemptWarnings, at ERROR
// after them, so a failure that persists (a full disk, 53100) shows in the log at each attempt.
// Each attempt runs on ctx, so each waits out the fact serializer. A retry is safe: the fact's
// event id makes a committed first attempt a duplicate that applies nothing.
func (w *workflowRuntime) applyLive(ctx context.Context, f supervisionFact, apply func(context.Context) error) error {
	return pg.UntilCommitted(w.lifetime(), pg.RetryDaemonStore, w.pool, func(_ context.Context, attempt int) error {
		err := apply(ctx)
		if err != nil {
			level := slog.LevelWarn
			if attempt > attemptWarnings {
				level = slog.LevelError
			}
			w.log.Log(ctx, level, attemptFailedLine, "claim", f.claim, "issue", f.issue, "launch", f.launch, "state", f.what,
				"event", f.event, "attempt", attempt, "error", err)
		}
		return err
	})
}

// settleLive is what the daemon does with the answer of a live apply of f (applyLive): nothing
// where it landed; where the store refused it (storeFailure), a line at ERROR and the daemon's stop
// (w.failed); else it goes on without the fact (factUnapplied). It answers whether the fact landed.
func (w *workflowRuntime) settleLive(ctx context.Context, line, kind string, f supervisionFact, err error) bool {
	switch {
	case err == nil:
		return true
	case storeFailure(err):
		w.log.Error(storeRefusedLine, "claim", f.claim, "issue", f.issue, "launch", f.launch, "state", f.what, "event", f.event, "error", err)
		select {
		case w.failed <- err:
		default:
		}
	default:
		w.factUnapplied(ctx, line, kind, f, err)
	}
	return false
}

// heldBack says whether f is of a claim with a fact left unapplied this boot, and where it is,
// logs at ERROR that f is held back behind it: f is not applied, and raises no alert of its own.
func (w *workflowRuntime) heldBack(f supervisionFact) bool {
	if !w.leftFacts.holds(f.claim) {
		return false
	}
	w.log.Error(heldBackLine, "claim", f.claim, "issue", f.issue, "launch", f.launch, "state", f.what, "event", f.event)
	return true
}

// factUnapplied is what the daemon does with a fact of a claim's machine that failed for a cause
// of its own (this file's header): it goes on without it, and holds the claim's later facts back
// for the rest of the boot (heldBack). It logs it at ERROR (line) with the claim, its launch and
// the error each time, and raises an alert of kind on the deployment's alert route
// (alertline.Route), keyed by the fact's event id alone so the alert sink posts it once a day:
// once for each fact and boot, for the first factAlertCap facts of the kind, then one alert keyed
// <kind>/more that more were left. A fact that fails is a defect of the daemon, which the people
// who run it file, and no work of the controller's. The alert is published on a goroutine of its
// own, out of the machine's decision, and a publish that fails is tried again until it lands or the
// daemon stops (retryUntilApplied); a route with no topic is logged as undelivered (alertline).
func (w *workflowRuntime) factUnapplied(ctx context.Context, line, kind string, f supervisionFact, cause error) {
	w.log.Error(line, "claim", f.claim, "issue", f.issue, "role", f.role, "launch", f.launch, "state", f.what, "event", f.event, "error", cause)
	each, more := w.leftFacts.leave(f.claim, kind, f.event)
	if !each && !more {
		return
	}
	issue := f.issue
	if issue == "" {
		issue = w.dispatchProject
	}
	alert := alertline.Alert{Project: w.dispatchProject, Kind: kind, Issue: issue, Role: string(f.role), Key: f.event,
		Text: fmt.Sprintf("The daemon could not apply the %s fact of claim %s at launch %d: %v. It goes on without it and holds back the "+
			"claim's later facts for the rest of the boot. The next boot applies it again only while the store still holds it: a "+
			"launch row with no applied fact, or the claim's stored ready or failure at that launch; a ready the claim has moved "+
			"past is not applied again. A fact that fails at each boot is a defect of the daemon: file it with this text and the "+
			"daemon's log around the line %q.", f.what, f.claim, f.launch, cause, line)}
	if more {
		alert = alertline.Alert{Project: w.dispatchProject, Kind: kind, Issue: w.dispatchProject, Key: kind + "/more",
			Text: fmt.Sprintf("The daemon left more than %d %s facts of claims unapplied this boot and raises no alert for each one past "+
				"them. Each is logged at ERROR: %q.", factAlertCap, kind, line)}
	}
	go retryUntilApplied(w.lifetime(), w.log, alertRetryFirst, alertRetryMost, "raise the alert of a claim's fact it left unapplied",
		func(ctx context.Context) error {
			if err := w.alerts.Deliver(ctx, alert); !errors.Is(err, alertline.ErrNoTopic) {
				return err
			}
			return nil
		})
}
