package daemon

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// stopClaims asks each of tokens the project release's suspension, bounded by the release's bound,
// and waits until each is stored settled (awaitSettled) or the stop's deadline has passed, on the
// wall clock (stopDeadline). It answers each claim not settled by then with what is known of why:
// the machine's refusal, and how the claim stands in memory or in the store. A suspension held for
// a turn is the machine's to end, at the turn's end or at the bound, so a held one is waited for
// like any other.
func (r *projectReleaser) stopClaims(ctx context.Context, run *releaseRun, tokens []claim.Token, reason string) map[claim.Token]string {
	refused := r.suspend(ctx, tokens, supervise.RequestSuspend{By: supervise.SuspendedByProjectRelease, Deadline: run.bound, Reason: reason},
		newRefusals())
	return r.awaitSettled(ctx, tokens, false, r.stopDeadline(run), refused)
}

// stopDeadline is when the release stops waiting for a stop it asks now to be stored: the stop
// timeout after the later of now and the bound. The machine holds a suspension that reaches a
// claim in a turn until the turn ends or until the deadline the release names, its bound
// (holdSuspension), so a role or the controller whose turn is still allowed to run is waited for,
// and the runtime's stop of the process takes up to the stop timeout after that.
func (r *projectReleaser) stopDeadline(run *releaseRun) time.Time {
	from := time.Now()
	if run.bound.After(from) {
		from = run.bound
	}
	return from.Add(r.stopTimeout)
}

func (r *projectReleaser) stopWaitRanOut() string {
	return "not stored suspended within the stop timeout of " + r.stopTimeout.String() + " after the later of its stop and the bound"
}

type refusals struct {
	mu  sync.Mutex
	why map[claim.Token]string
}

func newRefusals() *refusals { return &refusals{why: map[claim.Token]string{}} }

func (f *refusals) set(token claim.Token, why string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.why[token] = why
}

func (f *refusals) of(token claim.Token) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	why, ok := f.why[token]
	return why, ok
}

func (r *projectReleaser) suspend(ctx context.Context, tokens []claim.Token, request supervise.RequestSuspend, refused *refusals) *refusals {
	for _, token := range tokens {
		m, ok := r.machines.Machine(token)
		if !ok {
			if !r.endedUnsupervised(ctx, token) {
				refused.set(token, releaseNoMachine)
			}
			continue
		}
		go requestSuspend(pg.Worker(ctx, pg.ClassSupervise), m, token, request, refused)
	}
	return refused
}

// requestSuspend asks m request's suspension of token and writes a refusal of it to refused. A
// suspension already held for a turn (supervise.ErrSuspendHeld) is no refusal, since the machine
// ends it itself, and neither is a machine supervision evicted meanwhile (supervise.ErrEvicted):
// only a retired claim's machine is evicted, and a retired claim is settled (stopSettled).
func requestSuspend(ctx context.Context, m *supervise.Machine, token claim.Token, request supervise.RequestSuspend, refused *refusals) {
	request.Claim = token
	if err := m.Handle(ctx, request); err != nil && !errors.Is(err, supervise.ErrSuspendHeld) && !errors.Is(err, supervise.ErrEvicted) {
		refused.set(token, err.Error())
	}
}

// awaitSettled waits, without asking anything, until each of tokens the daemon supervises is
// settled as a stop byOperator asks (stopSettled) both as its machine holds it and as the store
// holds it, or until the wall clock passes until. The stored row is what decides, since a pod is
// deleted only once each of its claims is stored suspended: a suspension whose write failed
// leaves the machine's claim suspended and the row as it was (supervise's owed write). A claim
// still stopping costs no read: the store is read only once every machine holds its claim
// settled, and at the last look, and a claim the store held settled is not read again while its
// machine holds it as it stood then. While every machine holds its claim settled and a stored row
// lags, the store is read every reread rather than every poll, so a write that lands late is
// noticed up to one reread after it. It answers each claim not settled by then with why — how its
// machine holds it, and how the store holds it where the machine holds it settled, after the
// machine's refusal where refused holds one — and each token with no machine with its refusal.
func (r *projectReleaser) awaitSettled(ctx context.Context, tokens []claim.Token, byOperator bool, until time.Time,
	refused *refusals) map[claim.Token]string {
	// stored holds, for each claim the store was read holding settled, how its machine stood at
	// that reading (claimStanding): while it stands so, the row the machine owes is written.
	stored := map[claim.Token]string{}
	for {
		last := !time.Now().Before(until) || ctx.Err() != nil
		pending := map[claim.Token]string{}
		var settled []supervise.Claim
		unsettled := map[claim.Token]supervise.Claim{}
		var unsupervised []claim.Token
		for _, token := range tokens {
			m, ok := r.machines.Machine(token)
			if !ok {
				unsupervised = append(unsupervised, token)
				continue
			}
			if v := m.View().Claim; stopSettled(v, byOperator) {
				settled = append(settled, v)
			} else {
				unsettled[token] = v
			}
		}
		if len(unsettled) == 0 || last {
			for _, c := range settled {
				standing := claimStanding(c)
				if stored[c.Token] == standing {
					continue
				}
				if why, confirmed := r.storedSettled(ctx, c, byOperator); confirmed {
					stored[c.Token] = standing
				} else {
					pending[c.Token] = why
				}
			}
		}
		if (len(unsettled) > 0 || len(pending) > 0) && !last {
			wait := r.poll
			if len(unsettled) == 0 {
				wait = r.reread
			}
			select {
			case <-ctx.Done():
			case <-time.After(min(wait, time.Until(until))):
			}
			continue
		}
		for token, c := range unsettled {
			pending[token] = "it stands " + claimStanding(c)
		}
		for token, stands := range pending {
			if why, ok := refused.of(token); ok {
				pending[token] = why + "; " + stands
			}
		}
		for _, token := range unsupervised {
			if why, ok := refused.of(token); ok {
				pending[token] = why
			}
		}
		return pending
	}
}

// endedUnsupervised reports whether token, which the daemon supervises no machine for, is stored
// failed or retired. Supervision evicts a retired claim's machine once nothing holds it, so a claim
// of the stop set that retired before the release came to it has no machine, and a stop or a hold
// has nothing to ask of it: it is settled (stopSettled), and awaitSettled reads no refusal of it.
func (r *projectReleaser) endedUnsupervised(ctx context.Context, token claim.Token) bool {
	row, found, err := r.store.ReadClaim(ctx, token)
	return err == nil && found && (row.State == supervise.StateFailed || row.State == supervise.StateRetired)
}

func (r *projectReleaser) storedSettled(ctx context.Context, c supervise.Claim, byOperator bool) (string, bool) {
	row, found, err := r.store.ReadClaim(ctx, c.Token)
	if err == nil && found && stopSettled(row, byOperator) {
		return "", true
	}
	stands := "it stands " + claimStanding(c)
	switch {
	case err != nil:
		return stands + ", and its stored record could not be read: " + err.Error(), false
	case !found:
		return stands + ", and the store holds no record of it", false
	}
	return stands + ", and the store holds it " + claimStanding(row), false
}

func claimStanding(c supervise.Claim) string {
	if c.State == supervise.StateSuspended && c.SuspendedBy != "" {
		return string(c.State) + " by " + string(c.SuspendedBy)
	}
	return string(c.State)
}

// stopSettled is whether c stands as a stop asked leaves it, read of the machine's claim and of the
// stored row alike (awaitSettled). Suspended is settled: by an operator for an operator's hold,
// and by any source for the release's own, whose take-over of an idle release's is asked after
// (stopAndDelete). A claim that failed or retired is settled too: no stop changes it, it holds no
// process, so no deletion of its pod reads as its death, and the boot starts neither, so its line
// names how it ended.
func stopSettled(c supervise.Claim, byOperator bool) bool {
	switch c.State {
	case supervise.StateFailed, supervise.StateRetired:
		return true
	case supervise.StateSuspended:
		return !byOperator || c.SuspendedBy == supervise.SuspendedByOperator
	}
	return false
}

func releaseStopTokens(claims []store.ProjectReleaseClaim) []claim.Token {
	tokens := make([]claim.Token, len(claims))
	for i, c := range claims {
		tokens[i] = c.Token
	}
	return tokens
}

func pendingWords(pending map[claim.Token]string) string {
	tokens := slices.Sorted(maps.Keys(pending))
	words := make([]string, len(tokens))
	for i, token := range tokens {
		words[i] = string(token) + " (" + pending[token] + ")"
	}
	return strings.Join(words, ", ")
}

// writeClaims writes each stop-set claim's line from the claim's own record as the store holds it
// now, read with one read of every claim of the stop set's issues (IssuesClaims), the issue ""
// among them where the stop set holds the controller's claim: how it ended is its suspension's
// source when it is suspended, and its state otherwise, and only a claim held `project_release`
// that the boot does not leave stopped (bootLeaves) is one the next boot starts. A claim the store
// holds no record of is api.ReleasedClaimUnrecorded. pending, and the run's detail, are why a claim
// was not stored suspended in time. A read of the store that fails, of the claims or of the boot's
// rule, is made again, retry later, up to projectReleaseTries reads in all (tryBounded), since one
// that failed would leave every line's end unwritten for the whole release; a store that cannot be
// read at any of them leaves each line's end unwritten, saying so, rather than naming one the
// release did not read. A line's detail is kept as the store keeps a far side's error text
// (storetext.FarSideError): it carries a machine's refusal of the stop, the store's answer to a
// read of the claim, or the read of the claims that failed here, whose text is cut once for every
// line.
func (r *projectReleaser) writeClaims(ctx context.Context, run *releaseRun, pending map[claim.Token]string) {
	issues := make([]string, 0, len(run.stop))
	for _, c := range run.stop {
		if !slices.Contains(issues, c.Issue) {
			issues = append(issues, c.Issue)
		}
	}
	var claims []supervise.Claim
	var leaves map[claim.Token]bool
	err := r.tryBounded(ctx, r.retry, "project release: read the claims, or which of them the next boot starts, at its end; reading them again", func() error {
		var err error
		if claims, err = r.store.IssuesClaims(ctx, r.project, issues); err != nil || r.bootLeaves == nil {
			return err
		}
		leaves, err = r.bootLeaves(ctx, run.stop)
		return err
	}, "release", run.id)
	var unread string
	if err != nil {
		r.log.Error("project release: read the claims, or which of them the next boot starts, at its end", "release", run.id, "error", err)
		unread = storetext.FarSideError("how it stands is not known: the release could not read the claims, or which of them the next boot starts, at its end: " +
			err.Error())
	}
	stored := map[claim.Token]supervise.Claim{}
	for _, c := range claims {
		stored[c.Token] = c
	}
	run.mu.Lock()
	defer run.mu.Unlock()
	for i := range run.result.Claims {
		line := &run.result.Claims[i]
		if err != nil {
			line.Detail, line.Ended, line.BootStarts = unread, "", false
			continue
		}
		detail, explained := run.detail[line.Token]
		if why, ok := pending[line.Token]; ok {
			detail, explained = why, true
		}
		if explained {
			line.Detail = storetext.FarSideError(detail)
		}
		c, ok := stored[line.Token]
		if !ok {
			line.Ended, line.BootStarts = api.ReleasedClaimUnrecorded, false
			continue
		}
		line.Ended = api.ReleasedClaimEndOf(c)
		line.BootStarts = c.ProjectReleased() && !leaves[line.Token]
	}
}

// bootLeaves is each claim of stop that the daemon's next boot leaves as the project release
// stopped it (the releaser's bootLeaves, which writeClaims and dryRun read for each claim's line),
// by the boot's own tests (workflow's startReleaseStopped): a claim of an issue in the workflow
// whose tree does not run, one that lingers or waits in the line (record.RunningRoots), or whose
// root the daemon keeps no record of, and one the boot leaves to its stopped task's restart
// (workflow.LeftToTaskRestart); a claim of an issue the workflow has taken out that the boot's
// rule does not start (workflow.OutOfWorkflowStartOf); and one of an issue the daemon keeps no
// record of, whose claims the boot reads nothing of. A claim of no issue (the controller's) is
// not in it: the release reads whether the boot starts that one from the claim alone. It reads,
// once for all of them, the records of their issues and of those issues' tree roots and the trees
// that run among those roots, in one read-only transaction at the outbox's clock, and reads
// nothing where no claim stands on an issue.
func (r *outbox) bootLeaves(ctx context.Context, stop []store.ProjectReleaseClaim) (map[claim.Token]bool, error) {
	leaves := map[claim.Token]bool{}
	keys := make([]string, 0, len(stop))
	for _, c := range stop {
		if c.Issue != "" {
			keys = append(keys, c.Issue)
		}
	}
	if len(keys) == 0 {
		return leaves, nil
	}
	slices.Sort(keys)
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		issues, err := record.ReadIssuesAndTreeRoots(ctx, tx, r.records, r.dispatchProject, keys)
		if err != nil {
			return err
		}
		running, err := record.ReadRunningRoots(ctx, tx, r.records, r.dispatchProject, slices.Collect(maps.Values(issues)), r.gatedSteps)
		if err != nil {
			return err
		}
		for _, c := range stop {
			if c.Issue == "" {
				continue
			}
			issue, ok := issues[c.Issue]
			switch {
			case !ok:
				leaves[c.Token] = true
			case record.InWorkflow(issue):
				// running holds only recorded roots, so a root the records do not hold is left too.
				if _, runs := running[issue.Tree]; !runs {
					leaves[c.Token] = true
					continue
				}
				left, err := workflow.LeftToTaskRestart(ctx, r.records, tx, issue, c.Role)
				if err != nil {
					return err
				}
				leaves[c.Token] = left
			default:
				start, err := workflow.OutOfWorkflowStartOf(ctx, r.records, tx, issue, c.Token, c.Role, r.now())
				if err != nil {
					return err
				}
				leaves[c.Token] = !start.Starts()
			}
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read which claims the project release stopped the next boot leaves stopped: %w", err)
	}
	return leaves, nil
}

// podlessStops is every claim of stop on an issue that has no pod among pods, the controller's
// left out, which the release stops after the issue pods.
func podlessStops(stop []store.ProjectReleaseClaim, pods []*releasePod) []claim.Token {
	withPod := map[string]bool{}
	for _, pod := range pods {
		withPod[pod.sandbox.Issue] = true
	}
	var podless []claim.Token
	for _, c := range stop {
		if c.Issue != "" && !withPod[c.Issue] {
			podless = append(podless, c.Token)
		}
	}
	return podless
}
