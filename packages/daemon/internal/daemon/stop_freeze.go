package daemon

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const (
	stopFreezeCall    = 2 * time.Second
	stopFreezeRecheck = 250 * time.Millisecond
	stopFreezeAwait   = 5 * time.Second
)

type freezeDecision int

const (
	freezeThaws freezeDecision = iota
	freezeEnds
	freezeAwaitsBy
)

type freezeHolds struct {
	mu    sync.Mutex
	holds map[claim.Token]*freezeHold
}

type freezeHold struct {
	mu          sync.Mutex
	incarnation string
	n           int
}

func (h *freezeHolds) of(c supervise.Claim) *freezeHold {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.holds == nil {
		h.holds = map[claim.Token]*freezeHold{}
	}
	if hold := h.holds[c.Token]; hold != nil && hold.incarnation == c.Locator.Incarnation {
		return hold
	}
	hold := &freezeHold{incarnation: c.Locator.Incarnation}
	h.holds[c.Token] = hold
	return hold
}

type stopFreeze struct {
	w       *workflowRuntime
	by      string
	bySeq   int64
	byTree  []string
	frozen  []supervise.Claim
	holds   map[claim.Token]*freezeHold
	settled bool
}

func (w *workflowRuntime) attachFreezer(sup *supervisor) {
	freezer, ok := sup.deps.Runtime.(runtime.Freezer)
	if !ok {
		return
	}
	w.freezer = freezer
	w.freezeClaims = func(ctx context.Context, issues []string) ([]supervise.Claim, error) {
		return sup.store.IssuesClaims(ctx, sup.project, issues)
	}
}

func (w *workflowRuntime) freezeForStop(ctx context.Context, by string, bySeq int64, byTree []string, issues []string) *stopFreeze {
	if w.freezer == nil || w.freezeClaims == nil {
		return nil
	}
	f := &stopFreeze{w: w, by: by, bySeq: bySeq, byTree: byTree, holds: map[claim.Token]*freezeHold{}}
	issues = slices.Compact(slices.Sorted(slices.Values(slices.Concat(issues, byTree))))
	claims, err := w.freezeClaims(ctx, issues)
	if err != nil {
		w.log.Warn("stop freeze: could not read the claims the stop reaches; it freezes none", "by", by, "issues", issues, "error", err)
		return f
	}
	var running []supervise.Claim
	for _, c := range claims {
		if c.Locator != nil && c.Locator.Sandbox != nil && c.ProcessEndedAt().IsZero() {
			running = append(running, c)
		}
	}
	froze := make([]*freezeHold, len(running))
	var wait sync.WaitGroup
	for i, c := range running {
		wait.Go(func() {
			hold := w.freezeHolds.of(c)
			hold.mu.Lock()
			defer hold.mu.Unlock()
			call, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopFreezeCall)
			defer cancel()
			if err := w.freezer.Freeze(call, *c.Locator); err != nil {
				w.log.Warn("stop freeze: could not freeze a claim the stop reaches", "by", by, "claim", c.Token, "error", err)
				return
			}
			hold.n++
			froze[i] = hold
		})
	}
	wait.Wait()
	for i, c := range running {
		if froze[i] != nil {
			f.frozen = append(f.frozen, c)
			f.holds[c.Token] = froze[i]
		}
	}
	if len(f.frozen) > 0 {
		w.log.Info("stop freeze: froze the running claims the stop reaches before its transaction", "by", by, "by_seq", bySeq,
			"claims", frozenTokens(f.frozen))
	}
	return f
}

func (f *stopFreeze) settle(ctx context.Context, applyErr error) {
	if f == nil || f.settled {
		return
	}
	f.settled = true
	if len(f.frozen) == 0 {
		return
	}
	if applyErr != nil {
		f.thaw(ctx, f.frozen, "the stop's transaction failed")
		return
	}
	decided, err := f.decide(ctx, f.frozen)
	if err != nil {
		f.w.log.Warn("stop freeze: could not read which frozen claims the stop ends; it thaws them all", "by", f.by, "error", err)
		f.thaw(ctx, f.frozen, "the stop's decision could not be read")
		return
	}
	awaiting := f.apply(ctx, f.frozen, decided, "the stop does not end it")
	if len(awaiting) > 0 {
		go f.await(context.WithoutCancel(ctx), awaiting)
	}
}

func (f *stopFreeze) decide(ctx context.Context, claims []supervise.Claim) (map[claim.Token]freezeDecision, error) {
	return store.ReadOnly(context.WithoutCancel(ctx), f.w.pool, "read which frozen claims the stop of "+f.by+" ends",
		func(ctx context.Context, tx pgx.Tx) (map[claim.Token]freezeDecision, error) {
			return f.ending(ctx, tx, claims)
		})
}

func (f *stopFreeze) apply(ctx context.Context, claims []supervise.Claim, decided map[claim.Token]freezeDecision, why string) []supervise.Claim {
	var thawing, awaiting []supervise.Claim
	for _, c := range claims {
		switch decided[c.Token] {
		case freezeEnds:
		case freezeAwaitsBy:
			awaiting = append(awaiting, c)
		default:
			thawing = append(thawing, c)
		}
	}
	f.thaw(ctx, thawing, why)
	return awaiting
}

func (f *stopFreeze) await(ctx context.Context, claims []supervise.Claim) {
	deadline := time.Now().Add(stopFreezeAwait)
	for len(claims) > 0 {
		time.Sleep(stopFreezeRecheck)
		decided, err := f.decide(ctx, claims)
		if err != nil {
			f.w.log.Warn("stop freeze: could not read whether the stopped issue's own move ends the claims held for it; it thaws them",
				"by", f.by, "error", err)
			f.thaw(ctx, claims, "the stop's decision could not be read")
			return
		}
		claims = f.apply(ctx, claims, decided, "the stopped issue's own move does not end it")
		if len(claims) > 0 && !time.Now().Before(deadline) {
			f.thaw(ctx, claims, "the stopped issue's own move did not come within "+stopFreezeAwait.String())
			return
		}
	}
}

func (f *stopFreeze) release(ctx context.Context) {
	if f == nil || f.settled {
		return
	}
	f.settled = true
	f.thaw(ctx, f.frozen, "the stop's decision was not reached")
}

func (f *stopFreeze) ending(ctx context.Context, tx pgx.Tx, claims []supervise.Claim) (map[claim.Token]freezeDecision, error) {
	records := f.w.records
	byPending := false
	if f.bySeq > 0 {
		by, err := records.Issue(ctx, tx, f.by)
		if err != nil {
			return nil, err
		}
		byPending = by != nil && by.StoppedBy == "" && by.LastDispatchSeq < f.bySeq
	}
	decided := map[claim.Token]freezeDecision{}
	issues := map[string]*record.Issue{}
	read := func(key string) (*record.Issue, error) {
		if issue, ok := issues[key]; ok {
			return issue, nil
		}
		issue, err := records.Issue(ctx, tx, key)
		issues[key] = issue
		return issue, err
	}
	for _, c := range claims {
		issue, err := read(c.Issue)
		if err != nil {
			return nil, err
		}
		if issue != nil {
			root, err := read(issue.Tree)
			if err != nil {
				return nil, err
			}
			if root == nil {
				root = issue
			}
			run, err := records.RoleRun(ctx, tx, c.Token, *issue, c.Role)
			if err != nil {
				return nil, err
			}
			if workflow.ActingStop(run, *root) > 0 {
				decided[c.Token] = freezeEnds
				continue
			}
		}
		if byPending && slices.Contains(f.byTree, c.Issue) {
			decided[c.Token] = freezeAwaitsBy
		}
	}
	return decided, nil
}

func (f *stopFreeze) thaw(ctx context.Context, claims []supervise.Claim, why string) {
	if len(claims) == 0 {
		return
	}
	var wait sync.WaitGroup
	for _, c := range claims {
		wait.Go(func() {
			hold := f.holds[c.Token]
			hold.mu.Lock()
			defer hold.mu.Unlock()
			if hold.n--; hold.n > 0 {
				return
			}
			hold.n = 0
			call, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopFreezeCall)
			defer cancel()
			if err := f.w.freezer.Thaw(call, *c.Locator); err != nil {
				f.w.log.Warn("stop freeze: could not thaw a frozen claim; its launcher thaws it at its bound or when its connection ends",
					"by", f.by, "claim", c.Token, "error", err)
			}
		})
	}
	wait.Wait()
	f.w.log.Info("stop freeze: thawed frozen claims", "by", f.by, "why", why, "claims", frozenTokens(claims))
}

func frozenTokens(claims []supervise.Claim) []claim.Token {
	tokens := make([]claim.Token, 0, len(claims))
	for _, c := range claims {
		tokens = append(tokens, c.Token)
	}
	return tokens
}
