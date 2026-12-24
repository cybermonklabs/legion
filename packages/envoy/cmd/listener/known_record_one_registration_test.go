package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const sharedRegistrationTopic = "notifications.team.one-registration-both"

type oneRegistration struct {
	project      string
	title        string
	capabilities []string
	topic        string
	named        bool
}

var oneRegistrations = map[string]oneRegistration{
	"PUB":  {project: "PUB", title: "registration under PUB", capabilities: []string{"btw", "pub-cap"}, topic: "notifications.team.one-registration-pub"},
	"PRIV": {project: "PRIV", title: "registration under PRIV", capabilities: []string{"aside", "priv-cap"}, topic: "notifications.team.one-registration-priv"},
}

func (r oneRegistration) token(rig *privateRig, target string) string {
	token := "person-token-of-" + target + "-on-" + r.project
	answer := sessionAnswer(target, "outside@example.com", rig.caller.JKT())
	if r.named {
		token = "named-token-of-" + target + "-on-" + r.project
		answer.ProjectScope = ciphertoken.ProjectScopeNamed
	}
	answer.Projects = []string{r.project}
	rig.broker.Says(token, answer)
	return token
}

func (r oneRegistration) body(t *testing.T, target string, topics ...string) string {
	t.Helper()
	if len(topics) == 0 {
		topics = []string{r.topic, sharedRegistrationTopic}
	}
	capabilities, err := json.Marshal(r.capabilities)
	if err != nil {
		t.Fatal(err)
	}
	followed, err := json.Marshal(topics)
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf(`{"session_id":%q,"self_subscribed":true,"title":%q,"capabilities":%s,"topics":%s,"delivery":{"consumer":true,"epoch":"epoch-1"}}`,
		target, r.title, capabilities, followed)
}

func (r oneRegistration) register(t *testing.T, rig *privateRig, target string, topics ...string) *httptest.ResponseRecorder {
	t.Helper()
	return rig.call(t, http.MethodPost, r.token(rig, target), subscribeRoute, r.body(t, target, topics...))
}

func failRegistrationRecordWrite(t *testing.T, rig *privateRig, target string) {
	t.Helper()
	rig.deps.known.SetRegistrationWriteFault(func(_ context.Context, id string) error {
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
	rig.deps.known.SetRegistrationWriteFault(func(_ context.Context, id string) error {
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

type knownRecordRead struct{ method, path, body string }

func knownRecordReads(t *testing.T, target string) []knownRecordRead {
	t.Helper()
	steer := mustJSONString(t, `{"delivery":{"attempt":1,"mode":"steer"}}`)
	return []knownRecordRead{
		{http.MethodGet, "/v1/sessions?include=unresponsive&ids=" + target, ""},
		{http.MethodGet, "/v1/registry/" + target + "?include=unresponsive", ""},
		{http.MethodGet, "/v1/registry/" + target + "?include=stopped", ""},
		{http.MethodGet, "/v1/registry/" + target, ""},
		{http.MethodPost, sendRoute, fmt.Sprintf(`{"target_session":%q,"source_session":%q,"message":"is this session there"}`, target, privIntruder)},
		{http.MethodPost, sendRoute, fmt.Sprintf(`{"target_session":%q,"source_session":%q,"message":"steer this","payload":%s}`, target, privIntruder, steer)},
	}
}

func requireNoneShown(t *testing.T, rig *privateRig, token, target, step string, secrets []string) {
	t.Helper()
	for _, read := range knownRecordReads(t, target) {
		got := rig.call(t, read.method, token, read.path, read.body)
		for _, secret := range secrets {
			if strings.Contains(got.Body.String(), secret) {
				t.Errorf("%s: %s %s shows a reader without PRIV %q: %d %s", step, read.method, read.path, secret, got.Code, got.Body.String())
			}
		}
	}
}

func requireShown(t *testing.T, rig *privateRig, token, target, step, want string) {
	t.Helper()
	for _, read := range knownRecordReads(t, target) {
		if strings.Contains(rig.call(t, read.method, token, read.path, read.body).Body.String(), want) {
			return
		}
	}
	t.Errorf("%s: no read shows %q", step, want)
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

func deleteSessionEntry(t *testing.T, rig *privateRig, target string) {
	t.Helper()
	kv, err := rig.harness.client.JS().KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatalf("open the session bucket: %v", err)
	}
	if err := kv.Delete(target); err != nil {
		t.Fatalf("delete the entry of %s: %v", target, err)
	}
	testwait.Eventually(t, "the session copy to drop the entry of "+target, func() bool {
		entry, _ := rig.deps.sessions.Lookup(target)
		return entry.UpdatedAt == 0
	})
}

func publishCounts(t *testing.T, rig *privateRig, token, topic, key string) (recipients, connected int) {
	t.Helper()
	body := fmt.Sprintf(`{"topic":%q,"message":"who follows this","source_session":%q,"idempotency_key":%q}`, topic, privIntruder, key)
	got := rig.call(t, http.MethodPost, token, publishRoute, body)
	requireStatus(t, got, http.StatusOK, "the publish on "+topic)
	var answer listenerwire.PublishResponse
	if err := json.Unmarshal(got.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode the publish's answer %s: %v", got.Body.String(), err)
	}
	if answer.Recipients == nil || answer.RecipientsConnected == nil {
		t.Fatalf("the publish on %s carries no counts: %s", topic, got.Body.String())
	}
	return *answer.Recipients, *answer.RecipientsConnected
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
			rig.harness.sessionClock.Advance(time.Minute + 13*time.Millisecond)
			if !landed {
				failRegistrationRecordWrite(t, rig, target)
			}
			pub.register(t, rig, target)
			rig.deps.known.SetRegistrationWriteFault(nil)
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
			rig.harness.sessionClock.Advance(time.Minute + 13*time.Millisecond)
			if !landed {
				failRegistrationRecordWrite(t, rig, target)
			}
			pub.register(t, rig, target)
			rig.deps.known.SetRegistrationWriteFault(nil)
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

func TestASessionListsFiltersAnswerAGuessAtAHiddenSessionAsTheyAnswerAMiss(t *testing.T) {
	t.Parallel()
	const target = "ses_one_registration_title_guess"
	gone := func(t *testing.T, rig *privateRig) {
		t.Helper()
		rig.harness.sessionClock.Advance(session.GoneHorizon + time.Minute)
		if _, state := rig.deps.sessions.Lookup(target); state != session.Gone {
			t.Fatalf("the session copy reads %s for %s past the gone horizon, want gone", state, target)
		}
	}
	for _, listed := range []struct {
		name, path, filter, guess string
		after                     func(t *testing.T, rig *privateRig)
	}{
		{"a_standing_entry_by_its_title", "/v1/sessions?ids=" + target, "title", "under PRIV", func(*testing.T, *privateRig) {}},
		{"a_standing_entry_by_its_directory", "/v1/sessions?ids=" + target, "dir", "/work/priv", func(*testing.T, *privateRig) {}},
		{"a_stopped_record_named_by_ids", "/v1/sessions?include=unresponsive&ids=" + target, "title", "under PRIV", func(t *testing.T, rig *privateRig) {
			deleteSessionEntry(t, rig, target)
		}},
		{"a_gone_entry_of_the_gone_set", "/v1/sessions?include=unresponsive", "title", "under PRIV", gone},
	} {
		for _, blind := range []bool{true, false} {
			name := listed.name + "/the_private_projects_unreadable"
			if !blind {
				name = listed.name + "/control_the_private_projects_read"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				var offset atomic.Int64
				rig := newPrivateRigWith(t, privateRigOptions{now: func() time.Time { return time.Now().Add(time.Duration(offset.Load())) }})
				token := rig.namedToken(privIntruder, "INFRA")
				requireStatus(t, rig.subscribe(t, token, privIntruder), http.StatusOK, "the sender's registration")
				rig.makePrivate(t, "PRIV")
				priv := oneRegistrations["PRIV"]
				body := strings.Replace(priv.body(t, target), "{", `{"dir":"/work/priv-guess",`, 1)
				requireStatus(t, rig.call(t, http.MethodPost, priv.token(rig, target), subscribeRoute, body), http.StatusOK, "the registration under PRIV")
				listed.after(t, rig)
				if blind {
					offset.Store(int64(privateProjectsStale + time.Minute))
				}
				list := func(value string) *httptest.ResponseRecorder {
					return rig.call(t, http.MethodGet, token, listed.path+"&"+listed.filter+"="+url.QueryEscape(value), "")
				}
				guess, miss := list(listed.guess), list("no registration holds this")
				if guess.Code != miss.Code || guess.Body.String() != miss.Body.String() {
					t.Errorf("%s answers a %s guess at the PRIV session %d %s and a %s no session holds %d %s; want one answer to both, which tells nothing of the session",
						listed.path, listed.filter, guess.Code, guess.Body.String(), listed.filter, miss.Code, miss.Body.String())
				}
			})
		}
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
				rig.harness.sessionClock.Advance(time.Minute + 13*time.Millisecond)
				failRegistrationRecordWrite(t, rig, target)
				requireStatus(t, second.register(t, rig, target), http.StatusOK, "the second registration under PUB, whose record write failed under the first one's record")
				rig.deps.known.SetRegistrationWriteFault(nil)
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

func TestAnInterestChangeTakesNoTopicOfARegistrationWhoseEntryIsNotWrittenYet(t *testing.T) {
	t.Parallel()
	for _, control := range []bool{false, true} {
		name := "an_unsubscribe_between_a_PRIV_registrations_row_write_and_its_entry_write"
		if control {
			name = "control_a_token_naming_PRIV_reads_the_topic_on_the_live_row"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const target = "ses_one_registration_row_first"
			rig, token := newSnapshotRig(t, false)
			startSessionStandIn(t, rig.url, target, answerDone)
			priv, pub := oneRegistrations["PRIV"], oneRegistrations["PUB"]
			requireStatus(t, pub.register(t, rig, target), http.StatusOK, "the registration under PUB")
			if _, err := rig.deps.registry.UpsertWithin(testwait.Context(t), store.Interest{SessionID: target, MachineID: "test-machine"}, []string{priv.topic}, nil); err != nil {
				t.Fatalf("write the row of the registration under PRIV: %v", err)
			}
			if control {
				live := rig.call(t, http.MethodGet, rig.personToken(privIntruder, "INFRA", "PRIV"), "/v1/registry/"+target, "")
				if !strings.Contains(live.Body.String(), priv.topic) {
					t.Fatalf("a token naming PRIV does not read %s on the live row: %d %s", priv.topic, live.Code, live.Body.String())
				}
				return
			}
			unsubscribe := fmt.Sprintf(`{"session_id":%q,"topics":[%q]}`, target, sharedRegistrationTopic)
			requireStatus(t, rig.call(t, http.MethodPost, pub.token(rig, target), "/v1/interests/unsubscribe", unsubscribe), http.StatusOK, "the unsubscribe")
			deleteSessionEntry(t, rig, target)
			requireNoneShown(t, rig, token, target, "the entry gone after the unsubscribe", []string{priv.topic})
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
			rig.harness.sessionClock.Advance(time.Minute + 13*time.Millisecond)
			if !landed {
				failRegistrationRecordWrite(t, rig, target)
			}
			priv.register(t, rig, target, topic, priv.topic)
			rig.deps.known.SetRegistrationWriteFault(nil)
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

func TestAPublishCountsASessionByItsInterestRowWhereItsRecordMissedAnUnsubscribe(t *testing.T) {
	t.Parallel()
	const topic = "notifications.team.one-registration-missed"
	if !bus.StreamCaptures(topic) {
		t.Fatalf("no stream subject captures %s, so a publish on it carries no counts", topic)
	}
	for _, open := range []bool{false, true} {
		name := "an_unsubscribe_on_a_listener_whose_known_session_store_is_not_open"
		if open {
			name = "control_an_unsubscribe_on_a_listener_whose_known_session_store_is_open"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const target = "ses_one_registration_missed"
			rig, token := newSnapshotRig(t, false)
			startSessionStandIn(t, rig.url, target, answerDone)
			pub := oneRegistrations["PUB"]
			requireStatus(t, pub.register(t, rig, target, topic, pub.topic), http.StatusOK, "the registration under PUB")
			known := rig.deps.known
			if !open {
				rig.deps.known = nil
			}
			unsubscribe := fmt.Sprintf(`{"session_id":%q,"topics":[%q]}`, target, topic)
			requireStatus(t, rig.call(t, http.MethodPost, pub.token(rig, target), "/v1/interests/unsubscribe", unsubscribe), http.StatusOK, "the unsubscribe")
			rig.deps.known = known
			if recipients, connected := publishCounts(t, rig, token, topic, "after-the-unsubscribe"); recipients != 0 || connected != 0 {
				record, _ := known.Get(target)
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
			rig.harness.sessionClock.Advance(time.Minute + 13*time.Millisecond)
			if !landed {
				failRegistrationRecordWrite(t, rig, target)
			}
			priv.register(t, rig, target, topic, priv.topic)
			rig.deps.known.SetRegistrationWriteFault(nil)
			unsubscribe := fmt.Sprintf(`{"session_id":%q,"topics":[%q]}`, target, topic)
			requireStatus(t, rig.call(t, http.MethodPost, priv.token(rig, target), "/v1/interests/unsubscribe", unsubscribe), http.StatusOK, "the unsubscribe under PRIV")
			if _, err := rig.deps.registry.Remove(testwait.Context(t), target, nil, store.RoleReleaseAuthority{}, nil); err != nil {
				t.Fatalf("delete the interest row of %s: %v", target, err)
			}
			if _, cached := rig.deps.registry.Cached(target); cached {
				t.Fatalf("%s still has an interest row after its delete", target)
			}
			if recipients, connected := publishCounts(t, rig, token, topic, "after-the-row-went"); recipients != 0 || connected != 0 {
				record, _ := rig.deps.known.Get(target)
				t.Errorf("after the session unsubscribed %s and its interest row went, a publish on it counts %d recipients, %d connected; want 0 and 0 (the known record names %v)", topic, recipients, connected, record.Topics)
			}
		})
	}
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
						rig.harness.sessionClock.Advance(time.Minute + 13*time.Millisecond)
						if held {
							reached, release := holdRegistrationRecordWrite(t, rig, target)
							answers := serveInBackground(rig.handler, brokerTokenRequest(t, rig.caller, http.MethodPost, subscribeRoute, later.token(rig, target), later.body(t, target)))
							testwait.Receive(t, "the record write of the registration under "+later.project+" to be held", reached)
							check("the registration under " + later.project + " with its record write held")
							writer.write(t, rig, target, later)
							check("the " + writer.name + " while the record write is held")
							release()
							testwait.Receive(t, "the answer of the registration under "+later.project, answers)
						} else {
							failRegistrationRecordWrite(t, rig, target)
							later.register(t, rig, target)
							rig.deps.known.SetRegistrationWriteFault(nil)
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
