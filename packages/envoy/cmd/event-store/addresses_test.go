//go:build unix

package main

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testnats"
)

// addressNamesEach reports whether message names each address, one mention per entry, so an
// address listed twice must be named twice. The longest goes first, so a shorter address is never
// found inside a longer one.
func addressNamesEach(message string, addresses ...string) bool {
	addresses = slices.SortedFunc(slices.Values(addresses), func(a, b string) int { return cmp.Compare(len(b), len(a)) })
	for _, address := range addresses {
		i := strings.Index(message, address)
		if i < 0 {
			return false
		}
		message = message[:i] + message[i+len(address):]
	}
	return true
}

// Two addresses of one replica: rule 1 stops the writer's rounds, naming both addresses, before
// it writes anything, over two replicas that answer the same macro ("named alike") and over one
// replica listed twice ("listed twice"). The stop holds the process: the writer reads its checks
// again, and stays stopped while they find the fault.
func TestTwoAddressesOfOneReplicaStopTheWriter(t *testing.T) {
	for _, form := range []string{"named alike", "listed twice"} {
		t.Run(form, func(t *testing.T) {
			url := testnats.URL(t)
			nc := testnats.Connect(t, url)
			defer nc.Close()
			js, err := nc.JetStream()
			if err != nil {
				t.Fatal(err)
			}
			notificationStream(t, js, "one-macro")
			publishAll(t, js, "notifications.legion.p.state", "a-1")
			cluster := newFakeCluster(t)
			first := cluster.replica("first")
			twin := first
			if form == "named alike" {
				twin = cluster.replica("first")
			}
			w := stepWriter(t, js, url, defaultTiming(), first, twin)
			err = w.setup(context.Background())
			if !errors.As(err, new(stopError)) || !addressNamesEach(err.Error(), first.URL(), twin.URL()) {
				t.Fatalf("setup over two addresses of replica \"first\" returned %v; want rule 1's stop naming %s and %s", err, first.URL(), twin.URL())
			}
			if stopped := w.view().stopped; stopped == nil {
				t.Fatal("the writer holds no stop after setup found two addresses of one replica")
			}
			if err := w.ch.recheck(context.Background()); !errors.As(err, new(stopError)) || w.ch.stopped() == nil {
				t.Fatalf("the recheck over the same addresses returned %v and the stop reads %v; want the writer still stopped", err, w.ch.stopped())
			}
			for _, table := range fakeTableNames {
				if inserts := cluster.inserts(table); len(inserts) != 0 {
					t.Fatalf("the writer sent %d inserts into events.%s over two addresses of one replica; want none", len(inserts), table)
				}
			}
		})
	}
}

// Two addresses of one replica, the second down at start: the writer starts and stores on the
// first under rule 7. Once the twin answers, the next round's replica check reads its macro,
// finds it taken and stops the writer, naming both addresses, before the round inserts anything.
func TestTwinAddressThatAnswersLateStopsTheWriter(t *testing.T) {
	ctx := context.Background()
	url := testnats.URL(t)
	nc := testnats.Connect(t, url)
	defer nc.Close()
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	notificationStream(t, js, "late-twin")
	cluster := newFakeCluster(t)
	first, twin := cluster.replica("first"), cluster.replica("first")
	twin.down()
	w := stepWriter(t, js, url, defaultTiming(), first, twin)
	if err := w.setup(ctx); err != nil {
		t.Fatalf("setup with the twin address down: %v; want it to start on the first", err)
	}
	publishAll(t, js, "notifications.legion.p.state", "a-1")
	if _, err := w.round(ctx); err != nil {
		t.Fatalf("a round with the twin address down: %v", err)
	}
	if id, raws := w.ch.identity(1), first.raws(); id != (replicaIdentity{}) || raws["a-1"] != 1 {
		t.Fatalf("the twin address, down, has identity %+v and the first holds %v; want none and a-1: the case judges nothing", id, raws)
	}
	twin.up()
	publishAll(t, js, "notifications.legion.p.state", "a-2")
	before := len(cluster.inserts(""))
	_, err = w.round(ctx)
	if !errors.As(err, new(stopError)) || !addressNamesEach(err.Error(), first.URL(), twin.URL()) {
		t.Fatalf("the round once the twin answers returned %v; want rule 1's stop naming %s and %s", err, first.URL(), twin.URL())
	}
	if after := len(cluster.inserts("")); after != before {
		t.Fatalf("the writer sent %d inserts in the round that found the twin; want none", after-before)
	}
	if err := w.ch.recheck(ctx); !errors.As(err, new(stopError)) || w.view().stopped == nil {
		t.Fatalf("the recheck over the same addresses returned %v and the stop reads %v; want the writer still stopped", err, w.view().stopped)
	}
}
