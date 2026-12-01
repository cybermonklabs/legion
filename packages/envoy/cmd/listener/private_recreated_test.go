package main

import (
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/privatebucket"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A bucket that is lost and created again before the view's own probe finds it gone is a lost
// bucket all the same, since its absence between the two says nothing of which projects are
// private:
// Dispatch's reconcile and an access write create it empty, then put each key, and the watch of
// the view finds the new stream by itself (kvwatch reads a recreated bucket whole). A view that
// held PRIV's key keeps it for one reconcile period after it finds the new bucket, so a message of
// PRIV sent before Dispatch puts PRIV's key again is refused or stored in PRIV's form, never in the
// public one.
func TestABucketRecreatedUnderTheWatchKeepsTheKeysItHeld(t *testing.T) {
	t.Parallel()
	const notice = "notifications.legion.priv.PRIV-40"
	rig := newPrivateRig(t, privateRigOptions{grant: listenerPrivateGrant, bucket: true})
	revision := rig.putValue(t, privatebucket.NewProject(gatePrivate, nil, []string{gateMember}))
	rig.startView(t)
	rig.awaitApplied(t, revision)
	rig.view.mu.Lock()
	watcher := rig.view.watcher
	rig.view.mu.Unlock()
	if watcher == nil {
		t.Fatal("the view watches no bucket after its first answer")
	}
	epoch := watcher.Epoch()

	// The hub loses the bucket, and Dispatch creates it again, empty, before it puts PRIV's key:
	// both within one probe period of the view.
	if err := rig.adminJS.DeleteKeyValue(privatebucket.Bucket); err != nil {
		t.Fatalf("delete the bucket: %v", err)
	}
	rig.createBucket(t)
	testwait.Eventually(t, "the view's watch to read the recreated bucket whole", func() bool {
		return watcher.Epoch() != epoch && watcher.Following()
	})
	if answer := rig.view.project(gatePrivate); answer.public() {
		t.Errorf("the view answers PRIV public once its watch has read the recreated, still empty bucket (state %s); want PRIV's key kept for one reconcile period", rig.viewState())
	}

	sender := rig.token(gateSender, gateMember, gatePrivate)
	before := rig.lastSeq(t)
	answer := rig.post(t, sender, "/v1/messages/publish", publishFields(gateSender, notice, "a publish of PRIV before Dispatch puts PRIV's key in the recreated bucket"))
	switch answer.Code {
	case http.StatusServiceUnavailable:
	case http.StatusOK:
		requireTopicStoredOnce(t, rig, before, "a publish of PRIV before Dispatch puts PRIV's key in the recreated bucket", eventOf(t, answer),
			contracts.PrivateSubject(gatePrivate, notice), notice)
	default:
		requireStatus(t, answer, http.StatusOK, "a publish of PRIV before Dispatch puts PRIV's key in the recreated bucket")
	}

	// One reconcile period after the view found the new bucket, the bucket as Dispatch has made it
	// stands: PRIV, which Dispatch never put again, reads public.
	rig.clock.advance(privatebucket.ReconcileEvery + time.Second)
	testwait.Eventually(t, "the view to read PRIV as public one reconcile period after it found the new bucket", func() bool { return rig.view.project(gatePrivate).public() })
}

// A carry that has ended is still the view's until its loop drops it at the next tick (endCarry),
// up to privatebucket.ProbeEvery later, and a carry that begins in that gap takes each of its keys
// over, so the end of the new carry takes out of the held set each one the new bucket never held.
// The view is driven by hand, with no loop and so no tick: it watches a bucket that holds PRIV's
// key; a recreated read finds the bucket empty and carries PRIV for one reconcile period; the
// clock passes the carry's end; and a second recreated read, of a bucket still empty, begins and
// completes. Once the second carry has ended too and the loop drops it, PRIV, which neither new
// bucket held, reads public. Before, the second carry took none of the ended carry's keys, so
// PRIV stayed in the held set with no carry left to take it out, and answered unknown until the
// listener restarted: every publish, send and claim of PRIV 503, and every Slack event too.
func TestACarryBegunBeforeTheLoopDropsAnEndedOneTakesItsKeysOver(t *testing.T) {
	t.Parallel()
	clock := &edgeClock{}
	view := newPrivateProjects(logging.NewWithWriter("private-projects", io.Discard))
	view.now = clock.now
	view.mu.Lock()
	view.state = privateProjectsWatched
	view.mu.Unlock()
	cache := privateProjectsCopy{view}
	data, err := privatebucket.Encode(privatebucket.NewProject(gatePrivate, nil, []string{gateMember}), 1<<20)
	if err != nil {
		t.Fatalf("encode the value of %s: %v", gatePrivate, err)
	}
	first := kvwatch.Read{Epoch: 1}
	cache.BeginRead(first)
	cache.Apply(kvwatch.Entry{Key: gatePrivate, Revision: 1, Value: data, Op: kvwatch.OpPut, Created: clock.now()}, first)
	cache.CompleteRead(first)
	requireViewAnswer(t, view, gatePrivate, projectPrivate, "once the view has read the bucket that holds its key")

	recreated := func(epoch uint64) {
		read := kvwatch.Read{Epoch: epoch, Recreated: true}
		cache.BeginRead(read)
		cache.CompleteRead(read)
	}
	recreated(2)
	requireViewAnswer(t, view, gatePrivate, projectUnknown, "while the first carry lasts")
	clock.advance(privatebucket.ReconcileEvery + time.Second)
	recreated(3)
	requireViewAnswer(t, view, gatePrivate, projectUnknown, "while the second carry lasts")

	clock.advance(privatebucket.ReconcileEvery + time.Second)
	view.endCarry()
	requireViewAnswer(t, view, gatePrivate, projectPublic, "once the second carry has ended and the loop has dropped it")
}

// requireViewAnswer fails the test unless view answers project want.
func requireViewAnswer(t *testing.T, view *privateProjects, project string, want projectState, when string) {
	t.Helper()
	if got := view.project(project).state; got != want {
		t.Fatalf("the view answers %s %s %s, want %s", project, got, when, want)
	}
}
