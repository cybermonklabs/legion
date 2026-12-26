package main

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/googlesessionkeys"
	"github.com/sjawhar/envoy/internal/testwait"
)

// gate holds whoever reaches it until the test opens it.
type gate struct {
	reached, opened chan struct{}
	open            sync.Once
}

func newGate() *gate { return &gate{reached: make(chan struct{}), opened: make(chan struct{})} }

func (g *gate) hold() {
	close(g.reached)
	<-g.opened
}

func (g *gate) release() { g.open.Do(func() { close(g.opened) }) }

// TestAnIntentOutlivesAnotherReplicaCertifyingOverIt: a replica reads the row, another claims and
// its add lands, and the first then certifies the version that add made. The row holds that version
// as verified beside the claim, whose replica stops before it settles anything. The version is no
// longer above the verified one, so a search from there would never find it, no replica could ever
// add again, and only hand-written SQL would clear the claim.
func TestAnIntentOutlivesAnotherReplicaCertifyingOverIt(t *testing.T) {
	t.Parallel()
	rig := newSessionKeySetRig(t, verifierOne)
	rig.project(t, deploying(firstCommit, digestOne))
	pair := googlesessionkeys.Pair{Kid: signingKid, KeyVersion: verifierOne}

	firstRead, add := newGate(), newGate()
	defer firstRead.release()
	defer add.release()
	var reads atomic.Int32
	rig.fake.BeforeCall = func(method string) {
		if method == "AccessSecretVersion" && reads.Add(1) == 1 {
			firstRead.hold()
		}
	}
	rig.fake.AfterCall = func(method string) {
		if method == "AddSecretVersion" {
			add.hold()
		}
	}
	certifying, adding := rig.replica(t, "replica-a", pair), rig.replica(t, "replica-b", pair)

	certified := make(chan struct{})
	go func() {
		defer close(certified)
		certifying.publish(t)
	}()
	testwait.Receive(t, "replica-a to read the vacant row and start on the versions", firstRead.reached)

	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		adding.sets.PublishAll(ctx, rig.current)
	}()
	testwait.Receive(t, "the add of replica-b to land", add.reached)

	firstRead.release()
	testwait.Receive(t, "replica-a to certify the version replica-b added", certified)
	stop()
	testwait.Receive(t, "replica-b to stop with its add unanswered", stopped)
	if held := rig.row(t); held.Verified != 1 || !held.Outstanding() || held.IntentVerified != 0 {
		t.Fatalf("the publication row is %+v; want version 1 verified beside a claim taken against 0, or this is not the interleaving described", held)
	}

	next := rig.replica(t, "replica-c", pair)
	next.publish(t)

	if refusals := next.refusals(t); len(refusals) != 0 {
		t.Fatalf("the next publication reported %v; want it to settle the claim with the version its add made", refusals)
	}
	if receipt := next.receipt(t); receipt["version"] != "1" {
		t.Fatalf("it reports %v; want version 1", receipt)
	}
	if held := rig.row(t); held.Outstanding() || held.Verified != 1 {
		t.Fatalf("the publication row is %+v; want version 1 verified and the claim cleared", held)
	}
	if n := rig.attempts(); n != 1 {
		t.Fatalf("%d adds were asked for; want one", n)
	}
}

// TestADelayedWriterOfTheKeySetBeforeIsFollowedByTheNewOne: a rollout changes the key set while a
// replica of the set before is held inside its add, which then lands late. That replica certifies
// nothing, and the new one adds the new key set above what it left.
func TestADelayedWriterOfTheKeySetBeforeIsFollowedByTheNewOne(t *testing.T) {
	t.Parallel()
	rig := newSessionKeySetRig(t, verifierOne, verifierTwo)
	rig.project(t, deploying(firstCommit, digestOne))
	outgoing := googlesessionkeys.Pair{Kid: signingKid, KeyVersion: verifierOne}
	add := newGate()
	defer add.release()
	var adds atomic.Int32
	rig.fake.BeforeCall = func(method string) {
		if method == "AddSecretVersion" && adds.Add(1) == 1 {
			add.hold()
		}
	}
	delayed := rig.replica(t, "replica-a", outgoing)
	next := rig.replica(t, "replica-b", outgoing, googlesessionkeys.Pair{Kid: incomingKid, KeyVersion: verifierTwo})

	finished := make(chan struct{})
	go func() {
		defer close(finished)
		delayed.publish(t)
	}()
	testwait.Receive(t, "replica-a to send its add", add.reached)

	rig.project(t, deploying(secondCommit, digestBoth))
	next.publish(t)
	if receipts, n := next.receipts(), rig.attempts(); len(receipts) != 0 || n != 1 {
		t.Fatalf("while the add of replica-a is held, replica-b certified %v and %d adds were asked for; want nothing certified and the one held add", receipts, n)
	}
	add.release()
	testwait.Receive(t, "replica-a to finish its publication", finished)
	next.publish(t)

	if receipts, refusals := delayed.receipts(), delayed.refusals(t); len(receipts) != 0 || len(refusals) != 0 {
		t.Fatalf("replica-a certified %v and reported %v; want neither for the key set before", receipts, refusals)
	}
	if refusals := next.refusals(t); len(refusals) != 0 {
		t.Fatalf("replica-b reported %v; want no failure", refusals)
	}
	if receipt := next.receipt(t); receipt["version"] != "2" || receipt["revision"] != secondCommit || receipt["outcome"] != "added" {
		t.Fatalf("replica-b certified %v; want version 2 added under %s", receipt, secondCommit)
	}
	if stored := rig.stored(); len(stored) != 2 || strings.Contains(string(stored[0]), incomingKid) || !strings.Contains(string(stored[1]), incomingKid) {
		t.Fatalf("the destination holds %q; want the key set before, then the new one", stored)
	}
	if held := rig.row(t); held.Outstanding() || held.Verified != 2 {
		t.Fatalf("the publication row is %+v; want version 2 verified and nothing outstanding", held)
	}
}

// TestAReplicaAnotherIsPublishingForReportsNoFailedCheck: a replica that found no version, and then
// lost the claim to one that published, has failed at nothing. Reporting it as a failure would raise
// the failed-check alert on every key-set change.
func TestAReplicaAnotherIsPublishingForReportsNoFailedCheck(t *testing.T) {
	t.Parallel()
	rig := newSessionKeySetRig(t, verifierOne)
	rig.project(t, deploying(firstCommit, digestOne))
	pair := googlesessionkeys.Pair{Kid: signingKid, KeyVersion: verifierOne}

	answered := newGate()
	defer answered.release()
	var reads atomic.Int32
	rig.fake.AfterCall = func(method string) {
		if method == "AccessSecretVersion" && reads.Add(1) == 1 {
			answered.hold()
		}
	}
	losing, winning := rig.replica(t, "replica-a", pair), rig.replica(t, "replica-b", pair)

	lost := make(chan struct{})
	go func() {
		defer close(lost)
		losing.publish(t)
	}()
	testwait.Receive(t, "replica-a to find no version", answered.reached)
	winning.publish(t)
	if receipt := winning.receipt(t); receipt["outcome"] != "added" {
		t.Fatalf("replica-b reports %v; want the version added", receipt)
	}
	answered.release()
	testwait.Receive(t, "replica-a to lose the claim", lost)

	if n := rig.attempts(); n != 1 {
		t.Fatalf("%d adds were asked for; want replica-b's alone", n)
	}
	if receipts := losing.receipts(); len(receipts) != 0 {
		t.Fatalf("replica-a certified %v; want it to have lost the claim, or this is not the race described", receipts)
	}
	if refusals := losing.refusals(t); len(refusals) != 0 {
		t.Fatalf("replica-a reported %v; want no failure", refusals)
	}
	if series := seriesOf(losing.registry, unpublishedMetric); len(series) != 0 {
		t.Fatalf("%s holds %v; want no series", unpublishedMetric, series)
	}

	losing.publish(t)
	if receipt := losing.receipt(t); receipt["version"] != "1" || receipt["outcome"] != "unchanged" {
		t.Fatalf("at its next check replica-a reports %v; want version 1 unchanged", receipt)
	}
}

// TestAReplicaThatReachesTheRowInsideAnothersClaimReportsNoFailedCheck: a claim is committed before
// its add is sent, so a replica can read another's claim while no version carries its bytes yet. It
// has lost the race and failed at nothing. Reporting a failure would raise the failed-check alert
// on every key-set change.
func TestAReplicaThatReachesTheRowInsideAnothersClaimReportsNoFailedCheck(t *testing.T) {
	t.Parallel()
	rig := newSessionKeySetRig(t, verifierOne)
	rig.project(t, deploying(firstCommit, digestOne))
	pair := googlesessionkeys.Pair{Kid: signingKid, KeyVersion: verifierOne}

	adding := newGate()
	defer adding.release()
	rig.fake.BeforeCall = func(method string) {
		if method == "AddSecretVersion" {
			adding.hold()
		}
	}
	winning, losing := rig.replica(t, "replica-a", pair), rig.replica(t, "replica-b", pair)

	added := make(chan struct{})
	go func() {
		defer close(added)
		winning.publish(t)
	}()
	// replica-a's claim is committed and its add is held, which is the window.
	testwait.Receive(t, "replica-a to reach its add with its claim committed", adding.reached)
	if held := rig.row(t); !held.Outstanding() || held.By != "replica-a" {
		t.Fatalf("the row is %+v; want replica-a's intent outstanding, or this is not the window described", held)
	}

	losing.publish(t)
	if refusals := losing.refusals(t); len(refusals) != 0 {
		t.Errorf("replica-b reported %v; want no failure: it lost a race, and nothing of its own failed", refusals)
	}
	if series := seriesOf(losing.registry, unpublishedMetric); len(series) != 0 {
		t.Errorf("%s holds %v; want no series, or a key-set change opens the failed-publication incident", unpublishedMetric, series)
	}
	if receipts := losing.receipts(); len(receipts) != 0 {
		t.Errorf("replica-b certified %v; want nothing while another replica's add is in flight", receipts)
	}

	adding.release()
	testwait.Receive(t, "replica-a to finish its add", added)
	if n := rig.attempts(); n != 1 {
		t.Fatalf("%d adds were asked for; want replica-a's alone", n)
	}
	if receipt := winning.receipt(t); receipt["outcome"] != "added" {
		t.Fatalf("replica-a reports %v; want the version added", receipt)
	}

	losing.publish(t)
	if receipt := losing.receipt(t); receipt["version"] != "1" || receipt["outcome"] != "unchanged" {
		t.Fatalf("at its next check replica-b reports %v; want version 1 unchanged", receipt)
	}
}
