//go:build unix

package main

import (
	"context"
	"sync"
	"testing"
	"time"
)

// From the live acceptance's mark-without-quorum case: a writer process starts with one listed
// replica out of reach, so its start mark, every round's mark and every quorum insert fail, and p
// cannot move. In "active" that replica's address answers nothing while Keeper still shows the
// replica active and it fetches nothing, as a killed replica does until its session times out: the
// address never answered, so rule 1 counts it and its active replica apart, and each quorum insert
// asks 3 and ends with Code 285. In "expired" the replica is down and inactive, and each quorum
// insert asks 2 and ends with Code 285. The backlog behind p is over a
// batch, so the tail runs from the stream's last sequence. Messages published after the start must
// be stored on the replica that answers, by the tail under rule 7, within the tail's pace, while
// p's rounds keep re-reading its backlog.
func TestATailStoresWhatIsPublishedAfterAStartWithoutQuorum(t *testing.T) {
	for _, keeper := range []string{"active", "expired"} {
		t.Run(keeper, func(t *testing.T) { tailAfterAStartWithoutQuorum(t, keeper == "active") })
	}
	t.Run("after-rule-7", tailAfterRuleSevenAndAStartWithoutQuorum)
}

// A re-read that no address can store stalls, and p's rounds must still run beside it: their
// checks of the stream and the store are what send the writer to setup. Here the re-read below
// the tail waits, every insert refused as a revoked grant refuses them, when the store is restored
// to before the newest mark's rows: the round's canary check finds them gone and setup runs (it
// reads the marks' through values again). If the stalled re-read held the rounds back, no setup
// would run until some insert landed.
func TestAStalledReReadLetsTheRoundsCheckTheStore(t *testing.T) {
	s := newRig(t, "lag")
	cluster := s.cluster
	first, second := cluster.replica("first"), cluster.replica("second")
	ctx := context.Background()
	empty := second.backup()
	marked := stepWriter(t, s.js, s.url, lagTiming(), first, second)
	s.publish(names("early", 1, 10)...)
	if err := marked.setup(ctx); err != nil {
		t.Fatal(err)
	}
	if out, err := marked.round(ctx); err != nil || out.mark != roundMark {
		t.Fatalf("the first round with both replicas up: %+v, %v; want its round mark: the case judges nothing", out, err)
	}
	s.publish(names("backlog", 1, 2*fetchBatch+100)...)
	first.stopFetches()

	w := stepWriter(t, s.js, s.url, lagTiming(), first, second)
	w.ch.urls[0] = closedURL(t)
	runCtx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	defer func() { cancel(); wg.Wait() }()
	if err := w.setup(ctx); err != nil {
		t.Fatal(err)
	}
	second.refuseInserts()
	if _, err := w.round(ctx); err != nil {
		t.Fatal(err)
	}
	if v := w.view(); v.reread == nil {
		t.Fatalf("no re-read below the tail after p's batch missed its quorum (p %d, the tail %+v): the case judges nothing", v.p, v.tail)
	}
	w.setupDue = false
	setups := second.requests(fakeThroughsRead)
	wg.Go(func() { _ = w.serve(runCtx) })
	cluster.restore(empty)
	waitUntil(t, "a setup after the store's restore while the re-read stalls", 5*time.Second, func() bool { return second.requests(fakeThroughsRead) > setups })
	if v := w.view(); v.reread == nil {
		t.Errorf("the re-read below the tail is gone (p %d, the tail %+v): every insert was refused, so it cannot have finished", v.p, v.tail)
	}
}

// tailAfterRuleSevenAndAStartWithoutQuorum is the live case's own sequence: a first writer marks
// three messages, the second replica goes down, rule 7 stores five batches on the first alone, the
// writer is killed, the second returns and fetches every part, the first goes down while Keeper
// still shows it active, three messages are published, and a writer starts on the second. Those
// three lie below the L setup reads, so the tail, which starts at L, never reads them, and p's
// batch of the oldest backlog misses its quorum every round: they are stored only if that miss
// hands the range between the batch and the tail's start to a newest-first re-read.
func tailAfterRuleSevenAndAStartWithoutQuorum(t *testing.T) {
	s := newRig(t, "lag")
	cluster := s.cluster
	first, second := cluster.replica("first"), cluster.replica("second")
	ctx := context.Background()

	early := names("early", 1, 3)
	s.publish(early...)
	runCtx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	w1 := stepWriter(t, s.js, s.url, lagTiming(), first, second)
	wg.Go(func() { _ = w1.serve(runCtx) })
	waitUntil(t, "the first writer's mark through the early messages", 10*time.Second, func() bool { return w1.view().p == 3 })
	second.down()
	batches := names("batch", 1, 5*fetchBatch)
	s.publish(batches...)
	waitUntil(t, "rule 7 storing the five batches on the first", 20*time.Second, func() bool { return len(unheldOn(first, s.msgsOf(batches...))) == 0 })
	cancel()
	wg.Wait()
	second.up()
	waitUntil(t, "the second fetching every part", 20*time.Second, func() bool { return len(unheldOn(second, s.msgsOf(batches...))) == 0 })
	first.stopFetches()
	after := names("after", 1, 3)
	s.publish(after...)

	w := stepWriter(t, s.js, s.url, lagTiming(), first, second)
	w.ch.urls[0] = closedURL(t)
	runCtx, cancel = context.WithCancel(ctx)
	wg.Go(func() { _ = w.serve(runCtx) })
	defer func() { cancel(); wg.Wait() }()
	waitUntil(t, "the writer's setup", 10*time.Second, func() bool { return w.view().ready })
	if v := w.view(); v.p != 3 || !v.tail.running || v.tail.q < 3+5*fetchBatch+3 {
		t.Fatalf("after setup p = %d, the tail runs %t at q %d; want 3, true and at least %d: the case judges nothing", v.p, v.tail.running, v.tail.q, 3+5*fetchBatch+3)
	}
	deadline := time.Now().Add(5 * time.Second)
	for len(unheldOn(second, s.msgsOf(after...))) > 0 {
		if time.Now().After(deadline) {
			v := w.view()
			t.Fatalf("after 5 s the second replica lacks %v; p %d, the tail %+v", unheldOn(second, s.msgsOf(after...)), v.p, v.tail)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func tailAfterAStartWithoutQuorum(t *testing.T, stillActive bool) {
	s := newRig(t, "lag")
	cluster := s.cluster
	first, second := cluster.replica("first"), cluster.replica("second")
	ctx := context.Background()

	marked := stepWriter(t, s.js, s.url, lagTiming(), first, second)
	s.publish(names("early", 1, 10)...)
	if err := marked.setup(ctx); err != nil {
		t.Fatal(err)
	}
	if out, err := marked.round(ctx); err != nil || out.mark != roundMark {
		t.Fatalf("the first round with both replicas up: %+v, %v; want its round mark: the case judges nothing", out, err)
	}
	backlog := names("backlog", 1, 2*fetchBatch+100)
	s.publish(backlog...)
	if stillActive {
		first.stopFetches()
	} else {
		first.down()
	}

	w := stepWriter(t, s.js, s.url, lagTiming(), first, second)
	if stillActive {
		w.ch.urls[0] = closedURL(t)
	}
	runCtx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Go(func() { _ = w.serve(runCtx) })
	defer func() { cancel(); wg.Wait() }()
	waitUntil(t, "the writer's setup", 10*time.Second, func() bool { return w.view().ready })
	if v := w.view(); v.p != 10 || !v.tail.running {
		t.Fatalf("after setup p = %d and the tail runs %t; want 10 and true: the case judges nothing", v.p, v.tail.running)
	}

	after := names("after", 1, 3)
	s.publish(after...)
	deadline := time.Now().Add(5 * time.Second)
	for len(unheldOn(second, s.msgsOf(after...))) > 0 {
		if time.Now().After(deadline) {
			v := w.view()
			t.Fatalf("after 5 s the second replica lacks %v, published after a start whose quorum the unreachable first replica fails; p %d, the tail %+v, its stored rows %d", unheldOn(second, s.msgsOf(after...)), v.p, v.tail, len(second.raws()))
		}
		time.Sleep(20 * time.Millisecond)
	}
}
