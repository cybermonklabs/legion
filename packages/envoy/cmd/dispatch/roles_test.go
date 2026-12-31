package main

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

var nonemptyRoleSets = []roles.Set{
	roles.Set(roles.API), roles.Set(roles.Rooms), roles.Set(roles.Worker),
	roles.Set(roles.API | roles.Rooms), roles.Set(roles.API | roles.Worker),
	roles.Set(roles.Rooms | roles.Worker), roles.All,
}

func TestTheMergeBotRunsInTheRolesOfTheMergeWindow(t *testing.T) {
	t.Parallel()
	window := jobs[jobMergeWindow].roles
	if bot := jobs[jobMergeBot].roles; bot != window {
		t.Fatalf("the merge bot runs in %s and the merge window, whose caller it borrows, in %s", bot, window)
	}
	if reconcile := jobs[jobMergeWindowReconcile].roles; reconcile != window {
		t.Fatalf("the merge window reconcile, whose gate starts the merge window, runs in %s and the merge window in %s", reconcile, window)
	}
}

func TestTheRedeliveryHoldCarryRunsInTheRolesOfTheGate(t *testing.T) {
	t.Parallel()
	if carry, gate := jobs[jobRedeliveryHoldCarry].roles, jobs[jobRedeliveryGate].roles; carry != gate {
		t.Fatalf("the webhook redelivery hold carry runs in %s and the gate, whose case starts it, in %s", carry, gate)
	}
}

func TestEachJobStartsOnlyInTheRolesOfItsRow(t *testing.T) {
	t.Parallel()
	every := []string{
		"listener hub", "room sync", "schema installer", "startup announcer", "pprof", "NATS stream presence",
		"GitHub call receipts", "caller shares", "GitHub rate publisher", "index build overdue check", "private projects", "database sampler", "event wakes",
	}
	api := []string{"sign-in discovery", "service token discovery", "GitHub snippet evictions", "comment list warm-up", "embedder keep-warm", "socket access refresh"}
	rooms := []string{"schema admission"}
	apiAndWorker := []string{"GitHub rate reading", "event horizon observer"}
	api = append(api, "change planner")
	worker := []string{
		"keyword fill", "outbox publisher", "embedding queue", "key fill", "session tuples", "meaning vectors fill",
		"meaning vector index build", "meaning vector prewarm", "search items worker", "file text extractor", "search counts", "anchor artifact spelling fill", "search index build", "index retirement", "search index compaction",
		"owed index build", "merge window journal prune",
		"search upkeep", "search upkeep recount",
		"settlement resumption", "term statistics refresh", "task progress reconciliation", "reference excerpt reconciliation",
		"compaction sweep", "display tree fill", "version pass", "HNSW freeze", "edit notices", "block index reconciliation", "decision step",
		"refs forms reconciliation", "issue ask repair", "GitHub reads copy", "webhook redelivery hold carry", "webhook redelivery gate", "CI reconcile",
		"CI verify", "kept backlink counts", "table sizes", "merge-state reads", "merge window reconcile", "merge window", "merge bot", "merge-group cancel", "architecture import",
		"delivery reconcile", "deploy fan-out", "push sender", "delivery intakes", "Legion state intake", "search coverage counts", "search coverage report",
		"suggestion outcome sweep", "check states settler", "Legion facts", "delivery changes age", "maintenance sweep", "delivery resume",
		"registry prune", "event store migrations", "boot repairs", "CI intake",
	}
	for _, tc := range []struct {
		set  roles.Set
		want []string
	}{
		{roles.Set(roles.API), slices.Concat(every, api, apiAndWorker)},
		{roles.Set(roles.Rooms), slices.Concat(every, rooms)},
		{roles.Set(roles.Worker), slices.Concat(every, worker, apiAndWorker)},
		{roles.Set(roles.API | roles.Rooms), slices.Concat(every, api, rooms, apiAndWorker)},
		{roles.Set(roles.API | roles.Worker), slices.Concat(every, api, worker, apiAndWorker)},
		{roles.Set(roles.Rooms | roles.Worker), slices.Concat(every, rooms, worker, apiAndWorker)},
		{roles.All, slices.Concat(every, api, rooms, worker, apiAndWorker)},
	} {
		t.Run(tc.set.String(), func(t *testing.T) {
			runner := jobRunner{roles: tc.set}
			ran := make(chan string, len(jobs))
			for id, job := range jobs {
				runner.startJob(jobID(id), func() { ran <- job.name })
			}
			want := slices.Sorted(slices.Values(tc.want))
			if got := slices.Sorted(slices.Values(runner.started)); !slices.Equal(got, want) {
				t.Fatalf("started %q, want %q", got, want)
			}
			var got []string
			for range want {
				got = append(got, testwait.Receive(t, "the started job to run", ran))
			}
			slices.Sort(got)
			if !slices.Equal(got, want) {
				t.Errorf("ran %q, want %q", got, want)
			}
		})
	}
}

func TestTheDeclaredCallersOfEachRoleSetAreTheStoresCount(t *testing.T) {
	t.Parallel()
	for _, set := range nonemptyRoleSets {
		t.Run(set.String(), func(t *testing.T) {
			callers := leaseCallersOf(set)
			if want := store.LeaseCallersFor(set); len(callers) != want {
				t.Errorf("declared %d lease callers, store budgets %d: %q", len(callers), want, callers)
			}
			if set == roles.All && len(callers) != store.LeasePoolSize {
				t.Errorf("all declares %d callers, store.LeasePoolSize = %d", len(callers), store.LeasePoolSize)
			}
			seen := make(map[string]bool, len(callers))
			for _, caller := range callers {
				if seen[caller] {
					t.Errorf("caller %q declared twice", caller)
				}
				seen[caller] = true
			}
		})
	}
}
