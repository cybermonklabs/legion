package main

import (
	"context"
	"log/slog"
	"slices"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

func runDaemonProofCensus(ctx context.Context, request, release string, repos []string, logger *slog.Logger, read func(context.Context) api.DaemonProofCensusReport) {
	if request == "" {
		return
	}
	// A rolling deploy can leave the first full reconciliation with an older replica.
	ctx, cancel := context.WithTimeout(ctx, 3*delivery.WindowReconcileInterval)
	defer cancel()
	report := read(ctx)
	log := logger.With("release", release, "census_request", request)
	var snapshot any
	if !report.Snapshot.IsZero() {
		snapshot = report.Snapshot
	}
	affected, unread := 0, 0
	for _, row := range report.Rows {
		if len(row.Losses) > 0 {
			affected++
		}
		if len(row.Unread) > 0 {
			unread++
		}
		log.Info("dispatch: daemon proof census pull request", "snapshot", snapshot,
			"repo", row.Repo, "number", row.Number, "head", row.Head, "inventory_head", row.InventoryHead,
			"issue", row.Issue, "losses", row.Losses, "unread", row.Unread)
	}
	log.Info("dispatch: daemon proof census summary", "snapshot", snapshot, "scope", repos,
		"examined", report.Examined, "status", report.Status, "reason", report.Reason,
		"repositories", report.Repositories, "affected", affected, "unread", unread)
}

type censusInventories struct {
	direct []string
	// One slot per repository lets a read finish even if the census has stopped waiting.
	results chan delivery.OpenPullInventory
	done    chan struct{}

	mu      sync.Mutex
	pending map[string]struct{}
}

func planWindowInventories(boot bootConfig, mergeWindow []string) ([]string, *censusInventories) {
	every := mergeBotRepositories(boot.MergeBotModes, mergeWindow)
	if boot.DaemonProofCensus == "" {
		return every, nil
	}
	census := &censusInventories{
		results: make(chan delivery.OpenPullInventory, len(boot.MergeWindowRepos)),
		done:    make(chan struct{}),
		pending: make(map[string]struct{}, len(every)),
	}
	for _, repo := range boot.MergeWindowRepos {
		if slices.Contains(every, repo) {
			census.pending[repo] = struct{}{}
		} else {
			census.direct = append(census.direct, repo)
		}
	}
	return every, census
}

func (i *censusInventories) observe(pass delivery.OpenPullInventory) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if _, ok := i.pending[pass.Repo]; ok {
		// A second pass from one repository must not take another repository's slot.
		delete(i.pending, pass.Repo)
		i.results <- pass
	}
}

func (i *censusInventories) await(ctx context.Context, read func(context.Context, string) (delivery.OpenPullInventory, error)) map[string]delivery.OpenPullInventory {
	if i == nil {
		return nil
	}
	defer close(i.done)
	ctx, cancel := context.WithTimeout(ctx, 2*delivery.WindowReconcileInterval)
	defer cancel()
	for _, repo := range i.direct {
		go func() {
			pass, err := read(ctx, repo)
			if err != nil || pass.Repo != repo {
				// An unsuccessful read ends collection for this repository without a witness.
				pass = delivery.OpenPullInventory{}
			}
			i.results <- pass
		}()
	}
	passes := make(map[string]delivery.OpenPullInventory, cap(i.results))
	for range cap(i.results) {
		select {
		case pass := <-i.results:
			if pass.Repo != "" {
				passes[pass.Repo] = pass
			}
		case <-ctx.Done():
			return passes
		}
	}
	return passes
}
