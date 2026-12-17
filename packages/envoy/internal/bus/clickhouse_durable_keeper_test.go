package bus

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The keeper of a client WithClickHouseDurable names adds to ClickHouse's durable, at its next
// period, a declared filter the stream came to carry with no ensure after it: what a start whose
// ensure failed once its reconcile had added the lane leaves. A keeper without the option adds
// nothing, the control that the pass, not a start, adds the filter.
//
// It fails on a build whose keeper does not ensure the durable: the filter stays missing.
func TestTheKeeperAddsAFilterTheStreamCameToCarry(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		options []ConnectOption
		added   bool
	}{
		{"a keeper WithClickHouseDurable names", []ConnectOption{WithClickHouseDurable()}, true},
		{"control: a keeper without it", nil, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			_, uri := testnats.Start(t)
			start := time.Now()
			keeps := clocktest.New(start)
			client, err := ConnectOwningStream([]string{uri}, append([]ConnectOption{WithReplicas(1), WithName(t.Name()), WithKeepClock(keeps)}, row.options...)...)
			if err != nil {
				t.Fatalf("connect the stream's owner: %v", err)
			}
			t.Cleanup(func() { closeClient(t, client) })
			js := client.JS()
			declared := ClickHouseFilters()
			later := declared[len(declared)-1]
			stream, err := js.StreamInfo(Stream)
			if err != nil {
				t.Fatalf("read the stream: %v", err)
			}
			earlier := stream.Config
			earlier.Subjects = slices.DeleteFunc(slices.Clone(earlier.Subjects), func(subject string) bool { return subject == later })
			if _, err := js.UpdateStream(&earlier); err != nil {
				t.Fatalf("make the earlier stream: %v", err)
			}
			if err := client.EnsureClickHouseDurable(t.Context()); err != nil {
				t.Fatalf("ensure the durable on the earlier stream: %v", err)
			}
			// The stream gains the lane, and no ensure follows.
			current := earlier
			current.Subjects = append(slices.Clone(earlier.Subjects), later)
			if _, err := js.UpdateStream(&current); err != nil {
				t.Fatalf("add the lane to the stream: %v", err)
			}
			if filters, _ := durableFilters(t, client); slices.Contains(filters, later) {
				t.Fatalf("the durable reads %s before any pass: the check would see nothing", later)
			}
			keeps.AwaitArmedAt(t, "the keeper's first period", start.Add(defaultKeepInterval))
			keeps.Advance(defaultKeepInterval)
			testwait.Until(t, "the keeper's pass at its first period", func() (uint64, bool) {
				n := client.keepPasses.Load()
				return n, n >= 1
			})
			filters, _ := durableFilters(t, client)
			if slices.Contains(filters, later) != row.added {
				t.Fatalf("after the keeper's pass the durable reads %v; want %s added: %t", filters, later, row.added)
			}
		})
	}
}
