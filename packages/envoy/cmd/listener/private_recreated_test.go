package main

import (
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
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
