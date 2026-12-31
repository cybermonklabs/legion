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

func TestEachJobStartsOnlyInTheRolesOfItsRow(t *testing.T) {
	t.Parallel()
	for _, set := range nonemptyRoleSets {
		t.Run(set.String(), func(t *testing.T) {
			var want []string
			for _, job := range jobs {
				if set&job.roles != 0 {
					want = append(want, job.name)
				}
			}
			slices.Sort(want)
			runner := jobRunner{roles: set}
			ran := make(chan string, len(jobs))
			for id, job := range jobs {
				runner.startJob(jobID(id), func() { ran <- job.name })
			}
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
