//go:build twobuild && testhooks

package main

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

const (
	repositoryBranchOwner      = "acme"
	repositoryBranchName       = "facts-branch"
	repositoryBranchRepo       = repositoryBranchOwner + "/" + repositoryBranchName
	repositoryBranchID         = 3135
	repositoryBranchRecord     = ", the default branch is "
	repositoryBranchReadWithin = 10 * time.Second
	repositoryBranchGivesUp    = 40 * time.Second
	repositoryBranchLags       = time.Second
)

type repositoryBranchEvents int

const (
	repositoryBranchEventsFree repositoryBranchEvents = iota
	repositoryBranchEventsLeave
	repositoryBranchEventsHeld
)

type repositoryBranch struct {
	database  *store.Store
	publisher *envoybustest.Client

	mu      sync.Mutex
	name    string
	renamed bool
	alone   bool
	commits []string
	moved   time.Time
	answers int
	events  repositoryBranchEvents
	pushes  int
	slowest time.Duration
}

func openRepositoryBranch(t *testing.T, database *store.Store, natsURL string) *repositoryBranch {
	t.Helper()
	b := &repositoryBranch{database: database, publisher: connectEventPublisher(t, natsURL), name: "main"}
	b.move()
	return b
}

func (b *repositoryBranch) env(t *testing.T) map[string]string {
	t.Helper()
	return map[string]string{
		"DISPATCH_MERGE_WINDOW_REPOS":      repositoryBranchRepo,
		"DISPATCH_MERGE_WINDOW_WORKER_URL": listenWindowOffWorker(t, cleanConflictWorker()),
		"DISPATCH_TEST_RECONCILE_AT_START": "1",
		"DISPATCH_TEST_LEASE_INTERVAL":     "250ms",
	}
}

func (b *repositoryBranch) move() (name, before, after string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.commits) != 0 {
		before = b.commits[len(b.commits)-1]
	}
	after = fmt.Sprintf("%040x", len(b.commits)+1)
	b.commits, b.moved = append(b.commits, after), time.Now()
	return b.name, before, after
}

func (b *repositoryBranch) push(ctx context.Context) error {
	b.mu.Lock()
	found := b.events
	b.mu.Unlock()
	name, before, after := b.move()
	delivery := "repository-branch-" + after
	events := contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{Event: "push", Delivery: delivery, EventID: delivery, TraceID: delivery,
		Body: map[string]any{
			"ref": "refs/heads/" + name, "before": before, "after": after, contracts.GithubPushForcedField: false,
			"repository": map[string]any{"id": float64(repositoryBranchID), "name": repositoryBranchName, "full_name": repositoryBranchRepo,
				"owner": map[string]any{"login": repositoryBranchOwner}, "pushed_at": float64(time.Now().Unix())},
		}}, "@legion")
	if len(events) != 1 {
		return fmt.Errorf("the push to %s made %d events, want one", after, len(events))
	}
	began := time.Now()
	stored, err := b.publisher.PublishAckWithin(ctx, events[0])
	if err != nil {
		return fmt.Errorf("publish the push to %s: %w", after, err)
	}
	var unread error
	applied := testwait.Holds(repositoryBranchGivesUp, testwait.Poll, func() bool {
		if ctx.Err() != nil {
			return true
		}
		info, err := b.publisher.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
		unread = err
		return err == nil && info.AckFloor.Stream >= stored.Sequence
	})
	took := time.Since(began)
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("the push to %s after %v: %w", after, took, err)
	}
	if !applied {
		return fmt.Errorf("no build applied the push to %s in %v (%v)", after, took, unread)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.pushes++
	if found == repositoryBranchEventsHeld && b.events == repositoryBranchEventsHeld {
		b.slowest = max(b.slowest, took)
		if took > repositoryFactsWithin {
			return fmt.Errorf("the push to %s was applied after %v, want at most %v", after, took, repositoryFactsWithin)
		}
	}
	if found == repositoryBranchEventsFree && b.events == repositoryBranchEventsFree {
		b.events = repositoryBranchEventsHeld
	}
	return nil
}

func (b *repositoryBranch) whileEventsMove(act func()) {
	set := func(to repositoryBranchEvents) {
		b.mu.Lock()
		defer b.mu.Unlock()
		b.events = to
	}
	set(repositoryBranchEventsLeave)
	defer set(repositoryBranchEventsFree)
	act()
}

func (b *repositoryBranch) moveUnseen(t *testing.T) {
	t.Helper()
	b.minutesPass(t)
	b.move()
	b.await(t, "the commit of a push whose event is lost", false)
}

func (b *repositoryBranch) await(t *testing.T, what string, orUnknown bool) {
	t.Helper()
	untilWithin(t, repositoryBranchReadWithin, testwait.Poll, "the database to hold "+what, func() (string, bool) {
		got := b.stored(t)
		known, unknown := b.wanted(t)
		return fmt.Sprintf("%s, want %s", got, known), got == known || orUnknown && got == unknown
	})
}

func (b *repositoryBranch) rename(t *testing.T, name string, alone bool) {
	t.Helper()
	b.mu.Lock()
	b.name, b.renamed, b.alone = name, true, alone
	b.mu.Unlock()
	untilWithin(t, repositoryBranchReadWithin, testwait.Poll, "the database to name the default branch "+name, func() (string, bool) {
		got := b.stored(t)
		return got, strings.Count(got, name+" at ") == strings.Count(got, " at ")
	})
}

func (b *repositoryBranch) require(t *testing.T, phase string) {
	t.Helper()
	got := b.stored(t)
	want, _ := b.wanted(t)
	b.mu.Lock()
	renamed, alone := b.renamed, b.alone
	b.renamed, b.alone = false, alone && renamed
	b.mu.Unlock()
	if alone {
		if !renamed {
			b.minutesPass(t)
		}
		b.await(t, "the newest commit after a rename that the earlier build saw alone", renamed)
		if !renamed {
			b.minutesPass(t)
		}
		return
	}
	if renamed {
		_, got, _ = strings.Cut(got, repositoryBranchRecord)
		_, want, _ = strings.Cut(want, repositoryBranchRecord)
	}
	if got != want {
		t.Fatalf("%s: the database holds %q, want %q", phase, got, want)
	}
	if renamed {
		b.await(t, "what the window followed after the rename", false)
	}
}

func (b *repositoryBranch) minutesPass(t *testing.T) {
	t.Helper()
	if !b.migrated(t) {
		return
	}
	b.mu.Lock()
	late := 2*repositoryBranchLags - time.Since(b.moved)
	b.mu.Unlock()
	if late > 0 {
		testwait.Span(t, late, "an answer with the commit before the last push must not come a minute after it")
	}
	if _, err := b.database.Pool.Exec(testwait.Context(t), `with tips as (
			update workflow_task_readiness_base_tips set observed_at = observed_at - interval '2 minutes',
				pushed_at = pushed_at - interval '2 minutes' where repo = $1)
		update merge_window_repositories set base_moved_at = base_moved_at - interval '2 minutes' where repo = $1`, repositoryBranchRepo); err != nil {
		t.Fatalf("move the times of the branch's last move back: %v", err)
	}
}

func (b *repositoryBranch) migrated(t *testing.T) bool {
	t.Helper()
	var migrated bool
	if err := b.database.Pool.QueryRow(testwait.Context(t), `select exists (select from pg_attribute
		where attrelid = 'merge_window_repositories'::regclass and attname = 'followed_commit' and not attisdropped)`).Scan(&migrated); err != nil {
		t.Fatalf("read the columns of the merge window: %v", err)
	}
	return migrated
}

func (b *repositoryBranch) wanted(t *testing.T) (known, unknown string) {
	t.Helper()
	migrated := b.migrated(t)
	b.mu.Lock()
	defer b.mu.Unlock()
	newest := b.name + " at " + b.commits[len(b.commits)-1]
	if !migrated {
		return "the window followed " + newest, ""
	}
	known = "the window followed " + newest + repositoryBranchRecord
	return known + newest, known + b.name + " at an unknown commit"
}

func (b *repositoryBranch) stored(t *testing.T) string {
	t.Helper()
	query := `select coalesce((select 'the window followed ' || default_branch || ' at ' || base_sha from merge_window_repositories where repo = $1), 'nothing')`
	if b.migrated(t) {
		query = `select coalesce((select 'the window followed ' || followed_branch || ' at ' || followed_commit from merge_window_repositories where repo = $1), 'nothing')
			|| coalesce((select '` + repositoryBranchRecord + `' || d.default_branch || ' at ' || coalesce(tip.sha, 'an unknown commit')
				from repository_default_branches d
				left join workflow_task_readiness_base_tips tip on tip.repo = d.repo and tip.base_ref = d.default_branch
				where d.repo = $1), ', no default branch')`
	}
	var got string
	if err := b.database.Pool.QueryRow(testwait.Context(t), query, repositoryBranchRepo).Scan(&got); err != nil {
		t.Fatalf("read the default branch and its newest commit: %v", err)
	}
	return got
}

func (b *repositoryBranch) answer(r *http.Request, query string) (body any, known bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	newest := b.commits[len(b.commits)-1]
	if b.answers++; b.answers%2 == 0 && len(b.commits) > 1 && time.Since(b.moved) < repositoryBranchLags {
		newest = b.commits[len(b.commits)-2]
	}
	page := map[string]any{"hasNextPage": false, "endCursor": nil}
	path, _ := strings.CutPrefix(r.URL.Path, "/repos/"+repositoryBranchRepo)
	versus, compares := strings.CutPrefix(path, "/compare/")
	switch {
	case strings.Contains(query, "mergeQueue"):
		return repositoryBranchData(map[string]any{"isPrivate": false, "defaultBranchRef": map[string]any{"name": b.name, "target": map[string]any{"oid": newest}},
			"mergeQueue": map[string]any{"entries": map[string]any{"pageInfo": page, "nodes": []any{}}}}), true
	case strings.Contains(query, "pullRequests(states:OPEN"):
		return repositoryBranchData(map[string]any{"pullRequests": map[string]any{"pageInfo": page, "totalCount": 0, "nodes": []any{}}}), true
	case query != "" || r.Method != http.MethodGet:
		return nil, false
	case path == "":
		return map[string]any{"id": repositoryBranchID, "full_name": repositoryBranchRepo, "default_branch": b.name}, true
	case strings.HasPrefix(path, "/rules/branches/"):
		return []any{}, true
	case path == "/branches/"+b.name:
		return map[string]any{"name": b.name, "commit": map[string]any{"sha": newest}, "protected": false, "protection": map[string]any{"enabled": false}}, true
	case compares:
		base, head, _ := strings.Cut(versus, "...")
		from, to := slices.Index(b.commits, base), slices.Index(b.commits, head)
		return map[string]any{"status": [...]string{"behind", "identical", "ahead"}[1+min(1, max(-1, to-from))]}, from >= 0 && to >= 0
	}
	return nil, false
}

func repositoryBranchData(repository map[string]any) any {
	repository["nameWithOwner"] = repositoryBranchRepo
	return map[string]any{"data": map[string]any{"repository": repository, "rateLimit": map[string]any{"cost": 1}}}
}
