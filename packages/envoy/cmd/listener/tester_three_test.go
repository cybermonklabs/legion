//go:build testhooks

package main

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
)

func (c *accessCase) testerRefusedBesideANewer(t *testing.T, removed, restoring func()) {
	t.Helper()
	both, own := []string{"INFRA", "PRIV"}, []string{"INFRA"}
	var armed, newerEnded, taken, again atomic.Bool
	registers := func() *httptest.ResponseRecorder {
		c.rig.harness.sessionClock.Advance(time.Millisecond)
		ended := make(chan *httptest.ResponseRecorder, 1)
		go func() { ended <- c.rig.subscribe(t, c.token(both...), accessSession, c.topics(both...)...) }()
		return testwait.Receive(t, "the newer registration to end", ended)
	}
	rows := &bucketWriteProbe{beforeUpdate: func(key string) {
		switch {
		case key != accessSession:
		case armed.CompareAndSwap(true, false):
			requireStatus(t, registers(), http.StatusOK, "the newer registration")
			newerEnded.Store(true)
		case taken.Load() && again.CompareAndSwap(false, true):
			restoring()
		}
	}, after: func(write observedBucketWrite) {
		if write.key == accessSession && newerEnded.Load() && taken.CompareAndSwap(false, true) {
			removed()
		}
	}}
	plain := func(kv bus.KeyValue) bus.KeyValue { return kv }
	c.openBuckets(t, rows.wrap, plain, plain)
	c.registerForProof(t, both...)
	c.requireRecordFollowsPriv(t, true)

	armed.Store(true)
	c.rig.harness.sessionClock.Advance(time.Millisecond)
	refused := c.rig.subscribe(t, c.token(own...), accessSession, c.topics(both...)...)
	requireStatus(t, refused, http.StatusForbidden, "the registration that asks for a project its token does not name")
	if !newerEnded.Load() || !taken.Load() {
		t.Fatalf("UNKNOWN: the newer registration ended: %t, and the refused one took the topic off the row: %t", newerEnded.Load(), taken.Load())
	}
}

func TestTesterAStopBeforeTheTopicIsJudgedAtAll(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		stops bool
	}{{"control: the session goes on", false}, {"the session stops", true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c := newPrivateAccessCase(t, 20*time.Millisecond)
			c.testerRefusedBesideANewer(t, func() {
				if !row.stops {
					return
				}
				requireStatus(t, c.rig.call(t, http.MethodDelete, c.token("INFRA", "PRIV"), "/v1/sessions/"+accessSession, ""), http.StatusOK, "the session's clean stop")
				testwait.Eventually(t, "the listener to see the stop", func() bool {
					_, err := c.rig.deps.sessions.Get(accessSession)
					return err != nil
				})
			}, func() {})
			c.requireRecordFollowsPriv(t, true)
			c.requireRowFollowsPriv(t, true)
		})
	}
}

func TestTesterTheLastOfThreeRegistrationsDecidesWhatTheSessionFollows(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		projects []string
		follows  bool
	}{
		{"the third names PRIV too", []string{"INFRA", "PRIV"}, true},
		{"the third does not name PRIV", []string{"INFRA"}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c := newPrivateAccessCase(t, 20*time.Millisecond)
			var third atomic.Bool
			c.testerRefusedBesideANewer(t, func() {}, func() {
				c.rig.harness.sessionClock.Advance(time.Millisecond)
				answer := c.rig.subscribe(t, c.token(row.projects...), accessSession, c.topics(row.projects...)...)
				requireStatus(t, answer, http.StatusOK, "the third registration")
				third.Store(true)
			})
			if !third.Load() {
				t.Fatal("UNKNOWN: the refused registration stored no topic again, so no third registration ran")
			}
			c.requireStoredProjects(t, row.projects...)
			c.requireRecordFollowsPriv(t, row.follows)
			c.requireRowFollowsPriv(t, row.follows)
		})
	}
}
