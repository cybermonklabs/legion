//go:build testhooks

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func (r oneRegistration) registerOver(t *testing.T, rig *privateRig, target string, landed bool, topics ...string) *httptest.ResponseRecorder {
	t.Helper()
	rig.harness.sessionClock.Advance(time.Minute + 13*time.Millisecond)
	if !landed {
		failRegistrationRecordWrite(t, rig, target)
		defer rig.deps.known.SetRegistrationWriteFault(nil)
	}
	return r.register(t, rig, target, topics...)
}

func failRegistrationRecordWrite(t *testing.T, rig *privateRig, target string) {
	t.Helper()
	rig.deps.known.SetRegistrationWriteFault(func(_ context.Context, id string, _ []byte) error {
		if id != target {
			return nil
		}
		return fmt.Errorf("%w: the bucket refused the registration's record in this test", bus.ErrRefused)
	})
	t.Cleanup(func() { rig.deps.known.SetRegistrationWriteFault(nil) })
}

func holdRegistrationRecordWrite(t *testing.T, rig *privateRig, target string) (reached <-chan struct{}, release func()) {
	t.Helper()
	held, released := make(chan struct{}), make(chan struct{})
	reachedOnce := sync.OnceFunc(func() { close(held) })
	release = sync.OnceFunc(func() { close(released) })
	t.Cleanup(release)
	rig.deps.known.SetRegistrationWriteFault(func(_ context.Context, id string, _ []byte) error {
		if id != target {
			return nil
		}
		reachedOnce()
		<-released
		return nil
	})
	t.Cleanup(func() { rig.deps.known.SetRegistrationWriteFault(nil) })
	return held, release
}

func TestACleanStopThatChangesAKnownRecordsScopeTakesNoFieldOfAnotherRegistration(t *testing.T) {
	t.Parallel()
	for _, landed := range []bool{false, true} {
		name := "a_PUB_registration_whose_record_write_failed_over_a_PRIV_record"
		if landed {
			name = "control_a_PUB_registration_that_wrote_its_record"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const target = "ses_one_registration_stop"
			rig, token := newSnapshotRig(t, false)
			priv, pub := oneRegistrations["PRIV"], oneRegistrations["PUB"]
			requireStatus(t, priv.register(t, rig, target), http.StatusOK, "the registration under PRIV")
			pub.registerOver(t, rig, target, landed)
			requireStatus(t, rig.call(t, http.MethodDelete, pub.token(rig, target), "/v1/sessions/"+target, ""), http.StatusOK, "the clean stop under PUB")
			requireNoneShown(t, rig, token, target, "after the clean stop", []string{priv.title, "priv-cap"})
			requireShown(t, rig, token, target, "after the clean stop", pub.title)
		})
	}
}

func TestARecordBuiltAnswerShowsAKnownRecordOnlyToAReaderItsOwnScopeShows(t *testing.T) {
	t.Parallel()
	for _, landed := range []bool{false, true} {
		name := "a_newer_PUB_entry_over_the_PRIV_record_its_registration_did_not_replace"
		if landed {
			name = "control_a_newer_PUB_entry_over_its_own_record"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const target = "ses_one_registration_newer_entry"
			rig, token := newSnapshotRig(t, false)
			startSessionStandIn(t, rig.url, target, answerDone)
			priv, pub := oneRegistrations["PRIV"], oneRegistrations["PUB"]
			requireStatus(t, priv.register(t, rig, target), http.StatusOK, "the registration under PRIV")
			pub.registerOver(t, rig, target, landed)
			rig.harness.sessionClock.Advance(session.GoneHorizon + time.Minute)
			if entry, state := rig.deps.sessions.Lookup(target); state != session.Gone || !slices.Equal(entry.Projects, []string{"PUB"}) {
				t.Fatalf("the session copy answers %s with %+v for %s, want the PUB entry, past the gone horizon and still held", state, entry, target)
			}
			requireNoneShown(t, rig, token, target, "the newer PUB entry, gone", []string{priv.title, "priv-cap"})
			if landed {
				requireShown(t, rig, token, target, "the newer PUB entry, gone", pub.title)
			}
		})
	}
}

func TestACleanStopOfAnotherRegistrationOfTheSameProjectsWritesThatRegistrationsTitleAndCapabilities(t *testing.T) {
	t.Parallel()
	first := oneRegistrations["PUB"]
	second := oneRegistration{project: "PUB", title: "another registration under PUB", capabilities: []string{"steer", "pub-cap-another"}, topic: "notifications.team.one-registration-pub-another"}
	for _, another := range []bool{true, false} {
		name := "a_second_PUB_registration_whose_record_write_failed_over_the_first_ones_record"
		if !another {
			name = "control_the_PUB_registration_that_wrote_the_record_stops"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const target = "ses_one_registration_same_projects"
			rig, token := newSnapshotRig(t, false)
			requireStatus(t, first.register(t, rig, target), http.StatusOK, "the first registration under PUB")
			stopping := first
			if another {
				requireStatus(t, second.registerOver(t, rig, target, false), http.StatusOK, "the second registration under PUB, whose record write failed under the first one's record")
				stopping = second
			}
			requireStatus(t, rig.call(t, http.MethodDelete, stopping.token(rig, target), "/v1/sessions/"+target, ""), http.StatusOK, "the clean stop")
			read := rig.call(t, http.MethodGet, token, "/v1/registry/"+target+"?include="+sessionStateStopped, "")
			requireStatus(t, read, http.StatusOK, "the read of the stopped session")
			var stopped listenerwire.StoppedSessionInfo
			if err := json.Unmarshal(read.Body.Bytes(), &stopped); err != nil {
				t.Fatalf("decode the read of the stopped session %s: %v", read.Body.String(), err)
			}
			if stopped.Title != stopping.title || !slices.Equal(stopped.Capabilities, stopping.capabilities) {
				t.Errorf("after the clean stop of the registration titled %q the record answers title %q and capabilities %v; want that registration's %v",
					stopping.title, stopped.Title, stopped.Capabilities, stopping.capabilities)
			}
			if !another && !slices.Contains(stopped.Topics, first.topic) {
				t.Errorf("control: the clean stop of the registration that wrote the record left it the topics %v; want its own %s kept", stopped.Topics, first.topic)
			}
		})
	}
}

func TestAnUnsubscribeThatTookATopicOffTheRowFencesARegistrationHeldBehindIt(t *testing.T) {
	t.Parallel()
	const kept, added = "notifications.team.two-removals-kept", "notifications.team.two-removals-added"
	for _, row := range []struct {
		name          string
		first, second []string
	}{
		{"a_second_unsubscribe_takes_the_held_registrations_topic_off_the_row_the_record_already_lacks_it_from", []string{kept}, []string{added}},
		{"a_second_unsubscribe_from_everything_empties_the_row_of_a_record_without_topics", []string{}, []string{}},
		{"control_no_second_unsubscribe", []string{kept}, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const target = "ses_two_partial_removals"
			rig, _ := newSnapshotRig(t, false)
			pub := oneRegistrations["PUB"]
			requireStatus(t, pub.register(t, rig, target, kept), http.StatusOK, "the registration of "+kept)
			heldRegistration := func(step string, topics ...string) (<-chan *httptest.ResponseRecorder, func()) {
				t.Helper()
				rig.harness.sessionClock.Advance(time.Minute + 13*time.Millisecond)
				reached, release := holdRegistrationRecordWrite(t, rig, target)
				answers := serveInBackground(rig.handler, brokerTokenRequest(t, rig.caller, http.MethodPost, subscribeRoute, pub.token(rig, target), pub.body(t, target, topics...)))
				testwait.Receive(t, "the record write of "+step+" to be held", reached)
				return answers, release
			}
			unsubscribe := func(topics []string) {
				t.Helper()
				body := unsubscribeBody(t, target, topics...)
				requireStatus(t, rig.call(t, http.MethodPost, pub.token(rig, target), "/v1/interests/unsubscribe", body), http.StatusOK, fmt.Sprintf("the unsubscribe %s", body))
			}

			answers, release := heldRegistration("the registration adding "+added, kept, added)
			unsubscribe(row.first)
			release()
			if got := testwait.Receive(t, "the answer of the registration adding "+added, answers); got.Code != http.StatusServiceUnavailable {
				t.Fatalf("the registration held behind the first unsubscribe answered %d %s; the row needs it fenced", got.Code, got.Body.String())
			}

			answers, release = heldRegistration("its retry", added)
			if row.second != nil {
				unsubscribe(row.second)
			}
			release()
			got := testwait.Receive(t, "the answer of the retry", answers)
			record, found, err := rig.deps.known.Read(testwait.Context(t), target)
			if err != nil || !found {
				t.Fatalf("read the record of %s: %+v, %t, %v", target, record, found, err)
			}
			if row.second == nil {
				if got.Code != http.StatusOK || !slices.Contains(record.Topics, added) {
					t.Errorf("control: the retry with no unsubscribe behind it answered %d and the record holds %v; want 200 and %s", got.Code, record.Topics, added)
				}
				return
			}
			if got.Code != http.StatusServiceUnavailable || slices.Contains(record.Topics, added) {
				t.Errorf("the retry held behind the unsubscribe of %q answered %d %s and the record holds %v; want it fenced and %s not landed", row.second, got.Code, got.Body.String(), record.Topics, added)
			}
		})
	}
}

func TestAnAdminDeleteOverNoRecordOrAMarkerFencesAFirstRegistrationHeldBehindIt(t *testing.T) {
	t.Parallel()
	const kept, deleted = "notifications.team.first-registration-kept", "notifications.team.first-registration-deleted"
	for _, row := range []struct {
		name        string
		marker      bool
		adminDelete bool
	}{
		{"no_record", false, true},
		{"a_delete_marker", true, true},
		{"control_a_delete_marker_and_no_admin_delete", true, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const target = "ses_first_registration_fenced"
			rig, _ := newSnapshotRig(t, false)
			pub := oneRegistrations["PUB"]
			if row.marker {
				requireStatus(t, pub.register(t, rig, target, kept), http.StatusOK, "the registration of "+kept)
				deleteKnownRecord(t, rig, target)
			}
			rig.harness.sessionClock.Advance(time.Minute + 13*time.Millisecond)
			reached, release := holdRegistrationRecordWrite(t, rig, target)
			answers := serveInBackground(rig.handler, brokerTokenRequest(t, rig.caller, http.MethodPost, subscribeRoute, pub.token(rig, target), pub.body(t, target, kept, deleted)))
			testwait.Receive(t, "the record write of the registration adding "+deleted+" to be held", reached)
			if row.adminDelete {
				requireStatus(t, rig.call(t, http.MethodDelete, pub.token(rig, target), "/v1/interests/"+target, ""), http.StatusNoContent, "the admin delete of the interests of "+target)
			}
			release()
			got := testwait.Receive(t, "the answer of the registration adding "+deleted, answers)
			record, found, err := rig.deps.known.Read(testwait.Context(t), target)
			if err != nil {
				t.Fatalf("read the record of %s: %v", target, err)
			}
			if !row.adminDelete {
				if got.Code != http.StatusOK || !found || !slices.Contains(record.Topics, deleted) {
					t.Errorf("control: the registration with no admin delete behind it answered %d %s and the record holds %v (found %t); want 200 and %s", got.Code, got.Body.String(), record.Topics, found, deleted)
				}
				return
			}
			if got.Code != http.StatusServiceUnavailable && (got.Code != http.StatusOK || slices.Contains(record.Topics, deleted)) {
				t.Errorf("the first registration held behind the admin delete answered %d %s and the record holds %v (found %t); want it fenced (503) or landed without %s", got.Code, got.Body.String(), record.Topics, found, deleted)
			}
		})
	}
}

func TestAPublishCountsASessionThatHasAnInterestRowByThatRowAlone(t *testing.T) {
	t.Parallel()
	const topic = "notifications.team.one-registration-counted"
	if !bus.StreamCaptures(topic) {
		t.Fatalf("no stream subject captures %s, so a publish on it carries no counts", topic)
	}
	for _, landed := range []bool{false, true} {
		name := "a_PRIV_registration_whose_record_write_failed_unsubscribes_a_topic_the_PUB_record_names"
		if landed {
			name = "control_a_PRIV_registration_that_wrote_its_record_unsubscribes_the_topic"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const target = "ses_one_registration_counted"
			rig, token := newSnapshotRig(t, false)
			startSessionStandIn(t, rig.url, target, answerDone)
			priv, pub := oneRegistrations["PRIV"], oneRegistrations["PUB"]
			requireStatus(t, pub.register(t, rig, target, topic, pub.topic), http.StatusOK, "the registration under PUB")
			priv.registerOver(t, rig, target, landed, topic, priv.topic)
			if recipients, connected := publishCounts(t, rig, token, topic, "before-the-unsubscribe"); recipients != 1 || connected != 1 {
				t.Fatalf("before the unsubscribe a publish on %s counts %d recipients, %d connected; want the session, 1 and 1", topic, recipients, connected)
			}
			unsubscribe := fmt.Sprintf(`{"session_id":%q,"topics":[%q]}`, target, topic)
			requireStatus(t, rig.call(t, http.MethodPost, priv.token(rig, target), "/v1/interests/unsubscribe", unsubscribe), http.StatusOK, "the unsubscribe under PRIV")
			if recipients, connected := publishCounts(t, rig, token, topic, "after-the-unsubscribe"); recipients != 0 || connected != 0 {
				record, _ := rig.deps.known.Get(target)
				t.Errorf("after the session unsubscribed %s a publish on it counts %d recipients, %d connected; want 0 and 0 (the known record names %v)", topic, recipients, connected, record.Topics)
			}
		})
	}
}

func TestAnUnsubscribeTheRecordsScopeDoesNotCoverStillTakesTheTopicOffTheRecord(t *testing.T) {
	t.Parallel()
	const topic = "notifications.team.one-registration-left"
	if !bus.StreamCaptures(topic) {
		t.Fatalf("no stream subject captures %s, so a publish on it carries no counts", topic)
	}
	for _, landed := range []bool{false, true} {
		name := "a_PRIV_registration_whose_record_write_failed_unsubscribes_then_its_interest_row_goes"
		if landed {
			name = "control_a_PRIV_registration_that_wrote_its_record_unsubscribes_then_its_interest_row_goes"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const target = "ses_one_registration_row_gone"
			rig, token := newSnapshotRig(t, false)
			startSessionStandIn(t, rig.url, target, answerDone)
			priv, pub := oneRegistrations["PRIV"], oneRegistrations["PUB"]
			requireStatus(t, pub.register(t, rig, target, topic, pub.topic), http.StatusOK, "the registration under PUB")
			priv.registerOver(t, rig, target, landed, topic, priv.topic)
			unsubscribe := fmt.Sprintf(`{"session_id":%q,"topics":[%q]}`, target, topic)
			requireStatus(t, rig.call(t, http.MethodPost, priv.token(rig, target), "/v1/interests/unsubscribe", unsubscribe), http.StatusOK, "the unsubscribe under PRIV")
			interests, err := rig.harness.client.JS().KeyValue(bus.InterestBucket)
			if err != nil {
				t.Fatalf("open the interest bucket: %v", err)
			}
			if err := interests.Delete(target); err != nil {
				t.Fatalf("delete the interest row of %s: %v", target, err)
			}
			testwait.Eventually(t, "the registry's copy to drop the interest row of "+target, func() bool {
				_, cached := rig.deps.registry.Cached(target)
				return !cached
			})
			if recipients, connected := publishCounts(t, rig, token, topic, "after-the-row-went"); recipients != 0 || connected != 0 {
				record, _ := rig.deps.known.Get(target)
				t.Errorf("after the session unsubscribed %s and its interest row went, a publish on it counts %d recipients, %d connected; want 0 and 0 (the known record names %v)", topic, recipients, connected, record.Topics)
			}
		})
	}
}

func TestEveryKnownRecordWriterKeepsTheRecordToOneRegistration(t *testing.T) {
	t.Parallel()
	for _, principals := range []string{"one_principal", "two_principals"} {
		for _, order := range [][2]string{{"PUB", "PRIV"}, {"PRIV", "PUB"}} {
			for _, held := range []bool{false, true} {
				write := "failed"
				if held {
					write = "held"
				}
				for _, writer := range knownRecordWriters {
					t.Run(principals+"/"+order[0]+"_then_"+order[1]+"/record_write_"+write+"/"+writer.name, func(t *testing.T) {
						t.Parallel()
						const target = "ses_one_registration_writers"
						rig, token := newSnapshotRig(t, false)
						startSessionStandIn(t, rig.url, target, answerDone)
						earlier, later := oneRegistrations[order[0]], oneRegistrations[order[1]]
						later.named = principals == "two_principals"
						secrets := []string{oneRegistrations["PRIV"].title, "priv-cap"}
						if later.project == "PRIV" {
							secrets = append(secrets, later.topic)
						}
						check := func(step string) {
							t.Helper()
							requireOneRegistrationRecord(t, rig, target, step, earlier, later)
							requireNoneShown(t, rig, token, target, step, secrets)
						}
						requireStatus(t, earlier.register(t, rig, target), http.StatusOK, "the registration under "+earlier.project)
						check("the registration under " + earlier.project)
						if held {
							rig.harness.sessionClock.Advance(time.Minute + 13*time.Millisecond)
							reached, release := holdRegistrationRecordWrite(t, rig, target)
							answers := serveInBackground(rig.handler, brokerTokenRequest(t, rig.caller, http.MethodPost, subscribeRoute, later.token(rig, target), later.body(t, target)))
							testwait.Receive(t, "the record write of the registration under "+later.project+" to be held", reached)
							check("the registration under " + later.project + " with its record write held")
							writer.write(t, rig, target, later)
							check("the " + writer.name + " while the record write is held")
							release()
							testwait.Receive(t, "the answer of the registration under "+later.project, answers)
						} else {
							later.registerOver(t, rig, target, false)
							check("the registration under " + later.project + " whose record write failed")
							writer.write(t, rig, target, later)
						}
						check("the " + writer.name)
						if entry, _ := rig.deps.sessions.Lookup(target); entry.UpdatedAt != 0 {
							deleteSessionEntry(t, rig, target)
						}
						check("the entry gone after the " + writer.name)
					})
				}
			}
		}
	}
}

func requireOneRegistrationRecord(t *testing.T, rig *privateRig, target, step string, earlier, later oneRegistration) {
	t.Helper()
	record, found, err := rig.deps.known.Read(testwait.Context(t), target)
	if err != nil {
		t.Fatalf("%s: read the known-session record of %s: %v", step, target, err)
	}
	if !found {
		return
	}
	if !record.ScopeRecorded() {
		if len(oneRegistrationMisfits(record, target, earlier, earlier, later)) > 0 && len(oneRegistrationMisfits(record, target, later, earlier, later)) > 0 {
			t.Errorf("%s: the record with no scope reads title %q, capabilities %v and topics %v, which are no one registration's", step, record.Title, record.Capabilities, record.Topics)
		}
		return
	}
	projects := record.ScopeProjects()
	if len(projects) != 1 {
		t.Errorf("%s: the record's scope names %v, want one registration's project", step, projects)
		return
	}
	registration := earlier
	if projects[0] == later.project {
		registration = later
	}
	for _, misfit := range oneRegistrationMisfits(record, target, registration, earlier, later) {
		t.Errorf("%s: the record under %v %s", step, projects, misfit)
	}
}

func oneRegistrationMisfits(record session.KnownSession, target string, registration, earlier, later oneRegistration) []string {
	var misfits []string
	if record.Title != "" && record.Title != registration.title {
		misfits = append(misfits, fmt.Sprintf("is titled %q, want the title of the registration under %s, %q, or none", record.Title, registration.project, registration.title))
	}
	for _, capability := range record.Capabilities {
		if !slices.Contains(registration.capabilities, capability) {
			misfits = append(misfits, fmt.Sprintf("names the capability %q, which the registration under %s does not advertise", capability, registration.project))
		}
	}
	followed := []string{registration.topic, sharedRegistrationTopic, contracts.LegacyAgentSubject(target)}
	if registration.project == later.project && slices.Contains(record.Topics, later.topic) {
		followed = append(followed, earlier.topic)
	}
	for _, topic := range record.Topics {
		if !slices.Contains(followed, topic) {
			misfits = append(misfits, fmt.Sprintf("names the topic %q, which the registration under %s does not follow, or holds only with its own %s", topic, registration.project, registration.topic))
		}
	}
	return misfits
}

func deleteKnownRecord(t *testing.T, rig *privateRig, target string) {
	t.Helper()
	kv, err := rig.harness.client.JS().KeyValue(bus.KnownSessionBucket)
	if err != nil {
		t.Fatalf("open the known-session bucket: %v", err)
	}
	if err := kv.Delete(target); err != nil {
		t.Fatalf("delete the known-session record of %s: %v", target, err)
	}
	testwait.Eventually(t, "the known-session copy to drop the record of "+target, func() bool {
		_, found := rig.deps.known.Get(target)
		return !found
	})
}

type knownRecordWriter struct {
	name  string
	write func(t *testing.T, rig *privateRig, target string, later oneRegistration)
}

var knownRecordWriters = []knownRecordWriter{
	{"interest_change", func(t *testing.T, rig *privateRig, target string, later oneRegistration) {
		unsubscribe := fmt.Sprintf(`{"session_id":%q,"topics":[%q]}`, target, sharedRegistrationTopic)
		requireStatus(t, rig.call(t, http.MethodPost, later.token(rig, target), "/v1/interests/unsubscribe", unsubscribe), http.StatusOK, "the unsubscribe")
	}},
	{"clean_stop", func(t *testing.T, rig *privateRig, target string, later oneRegistration) {
		requireStatus(t, rig.call(t, http.MethodDelete, later.token(rig, target), "/v1/sessions/"+target, ""), http.StatusOK, "the clean stop")
	}},
	{"claim", func(t *testing.T, rig *privateRig, target string, later oneRegistration) {
		requireStatus(t, rig.claimAs(t, later.token(rig, target), target, "lead-reviewer"), http.StatusOK, "the claim")
	}},
	{"reaper", func(t *testing.T, rig *privateRig, target string, _ oneRegistration) {
		rig.harness.sessionClock.Advance(session.GoneHorizon + time.Minute)
		rig.harness.sessions.ReapSessions(testwait.Context(t), session.SessionReaper{
			Known:          rig.deps.known,
			KnownWrites:    rig.deps.checkCounters.KnownSessionReapWrites,
			DeleteConsumer: func(context.Context, string) {},
		})
		if entry, _ := rig.deps.sessions.Lookup(target); entry.UpdatedAt != 0 {
			t.Fatalf("the reaper left the entry of %s: %+v", target, entry)
		}
	}},
	{"daily_touch", func(t *testing.T, rig *privateRig, target string, _ oneRegistration) {
		clock := &listenerClock{now: time.Now()}
		timers := clocktest.New(clock.Now())
		toucher := openKnownSessionsOn(t, rig.harness.client.Conn, clock.Now, session.WithKnownSessionTimers(timers),
			session.WithKnownSessionTouches(knownTouchSessions(rig.deps.sessions, "test-machine")))
		timers.AwaitArmedAt(t, "the toucher's hourly pass", timers.Now().Add(time.Hour))
		testwait.Eventually(t, "the toucher's copy to hold the record of "+target, func() bool {
			_, found := toucher.Get(target)
			return found
		})
		clock.Advance(25 * time.Hour)
		next := timers.Now().Add(time.Hour)
		timers.Set(next)
		timers.AwaitArmedAt(t, "the toucher's pass to finish", next.Add(time.Hour))
	}},
}
