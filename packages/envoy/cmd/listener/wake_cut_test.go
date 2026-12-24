package main

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testwait"
)

type laneReader struct {
	name   string
	client *bus.Client
	sub    *natsgo.Subscription
}

func projectDaemonReader(t *testing.T, client *bus.Client, projectSubject string) *laneReader {
	t.Helper()
	name := "project-daemon-" + strings.ToLower(id.New())
	js := client.JS()
	if _, err := js.AddConsumer(bus.Stream, &natsgo.ConsumerConfig{Durable: name, FilterSubjects: []string{bus.LegionWakeTopic, projectSubject},
		AckPolicy: natsgo.AckExplicitPolicy, DeliverPolicy: natsgo.DeliverAllPolicy}); err != nil {
		t.Fatalf("create the consumer %s of %s and %s: %v", name, bus.LegionWakeTopic, projectSubject, err)
	}
	t.Cleanup(func() { _ = js.DeleteConsumer(bus.Stream, name) })
	sub, err := js.PullSubscribe("", name, natsgo.Bind(bus.Stream, name))
	if err != nil {
		t.Fatalf("bind the consumer %s: %v", name, err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	return &laneReader{name: name, client: client, sub: sub}
}

func (r *laneReader) read(t *testing.T, n int) []wakeCopy {
	t.Helper()
	return consumedWakes(t, r.client, r.sub, r.name, n)
}

func cutSharedWakes(t *testing.T, h *legionHandoff, projects ...string) {
	t.Helper()
	cut, err := newSharedWakeCut(projects)
	if err != nil {
		t.Fatalf("cut the shared copy of %v: %v", projects, err)
	}
	h.sharedCut = cut
}

func requireProjectWakeAlone(t *testing.T, what string, copies map[string][]wakeCopy, raised wakeRaised, projectSubject string) wakeCopy {
	t.Helper()
	for subject, held := range copies {
		if subject != projectSubject {
			t.Errorf("%s: the stream holds %v on %s, want the wake on %s alone", what, held, subject, projectSubject)
		}
	}
	project := copies[projectSubject]
	if len(project) != 1 {
		t.Fatalf("%s: the stream holds %v on %s, want one copy", what, project, projectSubject)
	}
	key := project[0].item.DedupeKey
	if raised.keyPrefix && !strings.HasPrefix(key, raised.key) || !raised.keyPrefix && key != raised.key {
		t.Errorf("%s: the project copy carries dedupe key %q, want the report's key %q (a prefix: %t)", what, key, raised.key, raised.keyPrefix)
	}
	if item := project[0].item; item.Topic != projectSubject || item.EventID != keyedEventID(key) || project[0].msgID != bus.ForwardMsgID(key, projectSubject) {
		t.Errorf("%s: the project copy %v carries topic %s and event %s; want %s, the event id made of its key, and msg id %q",
			what, project[0], item.Topic, item.EventID, projectSubject, bus.ForwardMsgID(key, projectSubject))
	}
	return project[0]
}

func TestTheCutStoresAListedProjectsWakeOnItsProjectLaneAloneAndBothCopiesOfAnyOther(t *testing.T) {
	t.Parallel()
	rig := newWakeCopiesRig(t)
	client := rig.harness.client
	cutSharedWakes(t, rig.deps.handoff, strings.ToUpper(wakeRowProject))
	for _, producer := range wakeProducers() {
		listed := producer.raise(t, rig, wakeRowProject)
		requireProjectWakeAlone(t, producer.site+", a wake of the project the cut lists",
			storedWakeCopies(t, client, listed.kind, listed.name), listed, wakeRowProjectSubject)
		unlisted := producer.raise(t, rig, "other")
		requireOneWakeOnEachSubject(t, producer.site+", a wake of a project the cut does not list, such as one whose daemon is at replicas 0",
			storedWakeCopies(t, client, unlisted.kind, unlisted.name), unlisted, wakeRowOtherSubject)
	}
}

func TestUnderTheCutAWakeNoProjectCanEverNameIsCountedAndNotStored(t *testing.T) {
	t.Parallel()
	for _, restore := range []bool{false, true} {
		t.Run(fmt.Sprintf("restore mode %t", restore), func(t *testing.T) {
			t.Parallel()
			rig := newNoProjectRig(t)
			client := rig.harness.client
			cutSharedWakes(t, rig.deps.handoff, strings.ToUpper(wakeRowProject))
			rig.deps.handoff.sharedRestore = restore
			stored := func(what string, copies map[string][]wakeCopy) {
				t.Helper()
				if restore {
					requireSharedWakeAlone(t, what+", in restore mode", copies)
				} else if len(copies) != 0 {
					t.Errorf("%s: the stream holds %v, want no copy under the cut", what, copies)
				}
			}

			before := noProjectCounts(t, rig.met)
			role := "no-project-lead-" + id.New()
			if status, body := rig.publishToRole(t, role); status != http.StatusNotFound {
				t.Fatalf("the publish to %s, which no session holds: status %d, body %s; want 404", role, status, body)
			}
			awaitNoWakeInFlight(t, rig.deps.wakes)
			rig.requireCountedOnce(t, "the role wake of "+role, before, "role_message", "not_a_legion_role")
			stored("the role wake of "+role+", which names no Legion project", storedWakeCopies(t, client, wakeKindRole, role))

			before = noProjectCounts(t, rig.met)
			follower, topic := "ses_cut=unkeyable_"+id.New(), owedTopic("cut-unkeyable")
			putStoppedFollower(t, rig.harness, follower, topic)
			rig.deliverFollowed(t, rig.cfg(), topic)
			rig.requireCountedOnce(t, "the followed-topic wake of "+follower, before, "followed_topic", "no_registry_key")
			stored("the followed-topic wake of "+follower+", whose id no registry entry can key", followedCopiesOn(t, client, follower, topic))

			ctx, stop := context.WithCancel(t.Context())
			logs := &lockedBuffer{}
			startListenerReadyReports(ctx, client, logging.NewWithWriter("test", logs), time.Hour)
			testwait.Until(t, "the listener_ready report to be stored", func() (string, bool) {
				shown := logs.String()
				return shown, strings.Contains(shown, "legion wake report published")
			})
			stop()
			if ready := storedWakeCopies(t, client, wakeKindReady, "")[bus.LegionWakeTopic]; len(ready) == 0 {
				t.Errorf("the stream holds no listener_ready report on %s under the cut, want it there", bus.LegionWakeTopic)
			}
		})
	}
}

func TestRestoreModeStoresTheSharedCopyOfEachWakeTheCutWouldStoreOnItsProjectLaneAlone(t *testing.T) {
	t.Parallel()
	rig := newWakeCopiesRig(t)
	client := rig.harness.client
	cutSharedWakes(t, rig.deps.handoff, strings.ToUpper(wakeRowProject))
	rig.deps.handoff.sharedRestore = true
	for _, producer := range wakeProducers() {
		raised := producer.raise(t, rig, wakeRowProject)
		requireOneWakeOnEachSubject(t, producer.site+", a wake of the project the cut lists, in restore mode",
			storedWakeCopies(t, client, raised.kind, raised.name), raised, wakeRowProjectSubject)
	}
}
