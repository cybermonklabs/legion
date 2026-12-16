//go:build unix

package main

import (
	"cmp"
	"context"
	"errors"
	"net/url"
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

// An address that answers as another server than the one it first reached: that request fails,
// so the round's replica read gives no quorum and no mark lands, and the address's macro is read
// again before the next request through it.
func TestAnAddressThatAnswersAsAnotherServerIsIdentifiedAgain(t *testing.T) {
	t.Parallel()
	r := newRig(t, "gaps-1", "first", "second")
	w := r.writer(rigTiming(), captureFilters, r.a)
	r.setup(w)
	if n := r.a.requests(fakeIdentify); n != 1 {
		t.Fatalf("setup read the first's macro %d times; want once", n)
	}
	r.a.answerAs("elsewhere.fake")
	msgs := publishAt(r, gapSubject, "g", 1, 1)
	reads := r.a.requests(fakeReplicaRead)
	before := len(r.cluster.inserts(fakeBus))
	out := r.round(w)
	if n := r.a.requests(fakeReplicaRead); n != reads+1 {
		t.Fatalf("the round sent %d replica reads; want 1: the case judges nothing", n-reads)
	}
	if !out.missed || out.mark != noMark {
		t.Fatalf("the round whose replica read was answered as another server missed %v and appended %q; want the read failed, so no quorum and no mark", out.missed, out.mark)
	}
	if n := r.a.requests(fakeIdentify); n != 2 {
		t.Fatalf("the first's macro was read %d times; want 2: read again after the answer under another name", n)
	}
	if want := []string{"first quorum 0 rows 1 code 0"}; !slices.Equal(insertSummary(r.cluster.inserts(fakeBus)[before:]), want) {
		t.Fatalf("the round sent the events.bus inserts %q; want %q, under rule 7", insertSummary(r.cluster.inserts(fakeBus)[before:]), want)
	}
	requireMarked(t, w, r.round(w), 1)
	r.requireStoredOn("an address identified again", r.a, msgs)
	r.a.answerAs("third.fake")
	prefix := url.Values{"param_prefix": {paramText(streamName + "@")}}
	_, err := w.ch.query(r.ctx, keysStatement, prefix)
	var as errAnsweredAs
	if !errors.As(err, &as) || as.display != "third.fake" || as.want != "elsewhere.fake" || !strings.Contains(err.Error(), r.a.URL()) {
		t.Fatalf("a read answered as third.fake returned %v; want it failed, naming the address and both names", err)
	}
	if id := w.ch.identity(0); id != (replicaIdentity{}) {
		t.Fatalf("after the answer under another name the writer holds the identity %+v; want none", id)
	}
	if _, err := w.ch.query(r.ctx, keysStatement, prefix); err != nil {
		t.Fatalf("the read after the address was identified again: %v", err)
	}
	if n := r.a.requests(fakeIdentify); n != 3 {
		t.Fatalf("the first's macro was read %d times; want 3", n)
	}
}
