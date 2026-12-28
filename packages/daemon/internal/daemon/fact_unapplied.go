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

	"github.com/cybermonklabs/legion/packages/daemon/internal/alertline"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/fault"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

const (
	terminalUnappliedLine = "legion daemon left a claim's terminal fact unapplied"
	launchUnappliedLine   = "legion daemon left a claim's launch fact unapplied"
	heldBackLine          = "legion daemon held back a claim's fact behind an earlier one it left unapplied"
	storeRefusedLine      = "legion daemon could not apply a claim's fact: the store refused it, and the daemon stops"
	attemptFailedLine     = "legion daemon's attempt to apply a claim's fact failed"
)

const attemptWarnings = 3

const (
	terminalFactFailedAlert = "terminal-fact-failed"
	launchFactFailedAlert   = "launch-fact-failed"
)

const factAlertCap = 10

const (
	alertRetryFirst = 5 * time.Second
	alertRetryMost  = 5 * time.Minute
)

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

type unappliedFacts struct {
	mu      sync.Mutex
	claims  map[claim.Token]bool
	alerted map[string]bool
	counts  map[string]int
	more    map[string]bool
}

func (u *unappliedFacts) holds(token claim.Token) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.claims[token]
}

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

func replayEnds(ctx, fact context.Context, err error) bool {
	return ctx.Err() != nil || fact.Err() != nil || errors.Is(err, context.DeadlineExceeded) || storeFailure(err)
}

func (w *workflowRuntime) lifetime() context.Context {
	if w.life == nil {
		return context.Background()
	}
	return w.life
}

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

func (w *workflowRuntime) heldBack(f supervisionFact) bool {
	if !w.leftFacts.holds(f.claim) {
		return false
	}
	w.log.Error(heldBackLine, "claim", f.claim, "issue", f.issue, "launch", f.launch, "state", f.what, "event", f.event)
	return true
}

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
