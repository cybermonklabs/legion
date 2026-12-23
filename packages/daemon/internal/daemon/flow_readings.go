package daemon

import (
	"context"
	"maps"
	"math"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func (w *workflowRuntime) flowReadingReasons(ctx context.Context, tx pgx.Tx, at time.Time) (map[string][]string, error) {
	w.followMu.Lock()
	followEvery := w.followEvery || w.followReadingEvery
	follow := maps.Clone(w.followOwed)
	if follow == nil {
		follow = maps.Clone(w.followReading)
	} else {
		maps.Copy(follow, w.followReading)
	}
	w.followMu.Unlock()
	w.issueReconcileMu.Lock()
	reconcile := maps.Clone(w.issueReconcileOwed.issues)
	if reconcile == nil {
		reconcile = maps.Clone(w.issueReconcileReading.issues)
	} else {
		maps.Copy(reconcile, w.issueReconcileReading.issues)
	}
	reconcileAll := w.issueReconcileOwed.all || w.issueReconcileReading.all
	w.issueReconcileMu.Unlock()
	w.listedWritesMu.Lock()
	listed := maps.Clone(w.listedWritesOwed)
	w.listedWritesMu.Unlock()
	var behind []string
	if w.admission != nil {
		behind = w.admission.FlowPendingIssues()
	}

	legacy, err := record.FlowLegacyRepositoriesTx(ctx, tx, w.dispatchProject, at)
	if err != nil {
		return nil, err
	}
	facts, err := record.FlowIssueFactsTx(ctx, tx, w.dispatchProject, at)
	if err != nil {
		return nil, err
	}
	byRepo := make(map[string][]string)
	var projectReasons []string
	add := func(repo, reason string) {
		if repo == "" {
			projectReasons = append(projectReasons, reason)
		} else {
			byRepo[repo] = append(byRepo[repo], reason)
		}
	}
	for _, repo := range legacy {
		add(repo, "merges-before-record")
	}
	if followEvery {
		add("", "repository-unread")
	}
	var writes *store.InFlight
	if w.pool != nil {
		writes = w.pool.InFlight()
	}
	for _, fact := range facts {
		if fact.Unseeded {
			add(fact.Repo, "runs-before-record")
		}
		if fact.Repo == "" {
			add("", "repository-unfilled")
		}
		if fact.ChangePending {
			add(fact.Repo, "repository-change-pending")
		}
		if !followEvery && follow[fact.Issue] {
			add(fact.Repo, "repository-unread")
		}
		if slices.Contains(behind, fact.Issue) {
			add(fact.Repo, "record-behind-dispatch")
		}
		reconcileAll = reconcileAll || reconcile[fact.Issue]
		if _, owed := listed[fact.Issue]; owed {
			add(fact.Repo, "listed-write-owed")
		}
		if fact.OwnWriteMaybe {
			// The reading is not fenced to a particular incoming event. Any write not yet
			// applied to the issue may change what this snapshot says about its run.
			pending, err := intake.PendingOwnWriteThrough(ctx, tx, writes, fact.Issue, math.MaxInt64-1)
			if err != nil {
				return nil, err
			}
			if pending != nil {
				add(fact.Repo, "own-write-pending")
			}
		}
	}
	if reconcileAll {
		add("", "reconcile-owed")
	}
	renames := w.renames()
	if len(projectReasons) != 0 || (len(legacy) != 0 && !renames.IsZero()) {
		repos, err := record.FlowRepositoriesTx(ctx, tx, w.dispatchProject, at)
		if err != nil {
			return nil, err
		}
		for _, repo := range repos {
			if len(projectReasons) != 0 {
				byRepo[repo] = append(byRepo[repo], projectReasons...)
			}
			for _, old := range legacy {
				if repo != old && renames.Same(repo, old) {
					add(repo, "merges-before-record")
					break
				}
			}
		}
	}
	for repo, reasons := range byRepo {
		slices.Sort(reasons)
		byRepo[repo] = slices.Compact(reasons)
	}
	return byRepo, nil
}

func (w *workflowRuntime) flowSnapshotVersion() [2]uint64 {
	version := [2]uint64{w.flowReasonVersion.Load()}
	if w.admission != nil {
		version[1] = w.admission.FlowPendingVersion()
	}
	return version
}
