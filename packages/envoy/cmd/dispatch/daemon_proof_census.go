package main

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	apiMoveDelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

func runDaemonProofCensus(ctx context.Context, request, release string, repos []string, logger *slog.Logger, read func(context.Context) apiMoveDelivery.DaemonProofCensusReport) {
	if request == "" {
		return
	}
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
	direct   []string
	results  chan delivery.OpenPullInventory
	done     chan struct{}
	passWait time.Duration

	mu      sync.Mutex
	pending map[string]struct{}
}

func planWindowInventories(boot bootConfig, mergeWindow []string) ([]string, *censusInventories) {
	every := mergeBotRepositories(boot.MergeBotModes, mergeWindow)
	if boot.DaemonProofCensus == "" {
		return every, nil
	}
	census := &censusInventories{
		results:  make(chan delivery.OpenPullInventory, len(boot.MergeWindowRepos)),
		done:     make(chan struct{}),
		passWait: delivery.WindowReconcileInterval,
		pending:  make(map[string]struct{}, len(every)),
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
		delete(i.pending, pass.Repo)
		i.results <- pass
	}
}

func (i *censusInventories) takePending() []string {
	i.mu.Lock()
	defer i.mu.Unlock()
	repos := slices.Sorted(maps.Keys(i.pending))
	clear(i.pending)
	return repos
}

func (i *censusInventories) await(ctx context.Context, read func(context.Context, string) (delivery.OpenPullInventory, error)) map[string]delivery.OpenPullInventory {
	if i == nil {
		return nil
	}
	defer close(i.done)
	ctx, cancel := context.WithTimeout(ctx, 2*delivery.WindowReconcileInterval)
	defer cancel()
	readDirect := func(repo string, claimsOnly bool) {
		go func() {
			pass, err := read(ctx, repo)
			if err != nil || pass.Repo != repo {
				pass = delivery.OpenPullInventory{}
			}
			pass.ClaimsOnly = pass.Repo != "" && claimsOnly
			i.results <- pass
		}()
	}
	for _, repo := range i.direct {
		readDirect(repo, false)
	}
	fallback := time.After(i.passWait)
	passes := make(map[string]delivery.OpenPullInventory, cap(i.results))
	for received := 0; received < cap(i.results); {
		select {
		case pass := <-i.results:
			received++
			if pass.Repo != "" {
				passes[pass.Repo] = pass
			}
		case <-fallback:
			fallback = nil
			for _, repo := range i.takePending() {
				readDirect(repo, true)
			}
		case <-ctx.Done():
			return passes
		}
	}
	return passes
}
