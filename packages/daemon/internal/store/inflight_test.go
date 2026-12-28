package store

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestAnInFlightOperationWaitsForEveryHolder(t *testing.T) {
	t.Parallel()
	var writes InFlight
	const key = "legion:outbox:1"
	const holders = 8
	begun := make(chan func(), holders)
	for range holders {
		go func() { begun <- writes.Begin(key) }()
	}
	var releases []func()
	for range holders {
		done := testwait.Receive(t, "a concurrent holder to begin its write", begun)
		t.Cleanup(done)
		releases = append(releases, done)
	}
	for i, done := range releases {
		if !writes.Active(key) || writes.Active("another operation") {
			t.Fatalf("before release %d: held operation active %v, unrelated operation active %v", i, writes.Active(key), writes.Active("another operation"))
		}
		done()
		done()
	}
	if writes.Active(key) {
		t.Fatal("the operation remained active after every holder released it")
	}
	last := writes.Begin(key)
	t.Cleanup(last)
	for _, done := range releases {
		done()
	}
	if !writes.Active(key) {
		t.Fatal("an old holder's repeated release cleared a new holder of the same operation")
	}
	last()
	if writes.Active(key) {
		t.Fatal("the new holder's release left the operation active")
	}
}

func TestInFlightRegistriesKeepOperationsIndependent(t *testing.T) {
	t.Parallel()
	var first, second InFlight
	const key = "legion:outbox:1"
	done := first.Begin(key)
	t.Cleanup(done)
	if !first.Active(key) || second.Active(key) {
		t.Fatal("holding an operation did not keep it active only in its own registry")
	}
	other := second.Begin(key)
	t.Cleanup(other)
	done()
	if first.Active(key) || !second.Active(key) {
		t.Fatal("releasing one registry's operation changed the other registry's holder")
	}
	other()
	if second.Active(key) {
		t.Fatal("the second registry kept an operation with no holder")
	}
}

func TestANilInFlightTracksNoOperations(t *testing.T) {
	t.Parallel()
	var writes *InFlight
	if writes.Active("legion:outbox:1") {
		t.Fatal("a nil registry reported an active operation")
	}
	done := writes.Begin("legion:outbox:1")
	done()
	done()
	if writes.Active("legion:outbox:1") {
		t.Fatal("a nil registry tracked an operation")
	}
}
