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
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvchunk/kvchunktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

const sharedRegistrationTopic = "notifications.team.one-registration-both"

type oneRegistration struct {
	project      string
	title        string
	capabilities []string
	topic        string
	dir          string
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
	body, err := json.Marshal(listenerwire.SubscribeRequest{
		SessionID: target, SelfSubscribed: true, Dir: r.dir, Title: r.title, Capabilities: r.capabilities, Topics: topics,
		Delivery: &listenerwire.SubscribeDelivery{Consumer: true, Epoch: "epoch-1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func (r oneRegistration) register(t *testing.T, rig *privateRig, target string, topics ...string) *httptest.ResponseRecorder {
	t.Helper()
	return rig.call(t, http.MethodPost, r.token(rig, target), subscribeRoute, r.body(t, target, topics...))
}

type knownRecordRead struct{ method, path, body string }

func knownRecordVisibilityReads(t *testing.T, target string) []knownRecordRead {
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
	for _, read := range knownRecordVisibilityReads(t, target) {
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
	for _, read := range knownRecordVisibilityReads(t, target) {
		if strings.Contains(rig.call(t, read.method, token, read.path, read.body).Body.String(), want) {
			return
		}
	}
	t.Errorf("%s: no read shows %q", step, want)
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

func loseKnownRecordChunk(t *testing.T, rig *privateRig, target string) {
	t.Helper()
	kv, err := rig.harness.client.JS().KeyValue(bus.KnownSessionBucket)
	if err != nil {
		t.Fatalf("open the known-session bucket: %v", err)
	}
	whole, err := kv.Get(target)
	if err != nil {
		t.Fatalf("read the known-session record of %s: %v", target, err)
	}
	head := fmt.Sprintf(`{"chunked":{"generation":"LOSTCHUNKLOSTCHUNKLOSTCHUN","chunks":1,"bytes":%d,"sha256":%q},%s`,
		len(whole.Value()), strings.Repeat("0", 64), whole.Value()[1:])
	if _, err := kv.Put(target, []byte(head)); err != nil {
		t.Fatalf("store the record of %s as a head whose chunk is gone: %v", target, err)
	}
}

func knownHeadTopics(t *testing.T, rig *privateRig, target string) []string {
	t.Helper()
	kv, err := rig.harness.client.JS().KeyValue(bus.KnownSessionBucket)
	if err != nil {
		t.Fatalf("open the known-session bucket: %v", err)
	}
	head, err := kv.Get(target)
	if err != nil {
		t.Fatalf("read the known-session head of %s: %v", target, err)
	}
	var view struct {
		Topics []string `json:"topics"`
	}
	if err := json.Unmarshal(head.Value(), &view); err != nil {
		t.Fatalf("decode the known-session head of %s: %v", target, err)
	}
	return view.Topics
}

func reconcileKnown(ctx context.Context, known *session.KnownSessions, sessionID string, row []string, entry session.SessionEntry, rowChanged bool) error {
	return known.ReconcileTopicsWithin(ctx, sessionID, entry, rowChanged, func(context.Context) ([]string, bool, error) { return row, true, nil }, nil)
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
	stopped := func(t *testing.T, rig *privateRig) {
		t.Helper()
		deleteSessionEntry(t, rig, target)
	}
	standing := func(*testing.T, *privateRig) {}
	for _, listed := range []struct {
		name, path, filter, guess string
		after                     func(t *testing.T, rig *privateRig)
	}{
		{"a_standing_entry_by_its_title", "/v1/sessions?ids=" + target, "title", "under PRIV", standing},
		{"a_standing_entry_by_its_directory", "/v1/sessions?ids=" + target, "dir", "/work/priv", standing},
		{"a_stopped_record_named_by_ids", "/v1/sessions?include=unresponsive&ids=" + target, "title", "under PRIV", stopped},
		{"a_stopped_record_named_by_ids_by_its_directory", "/v1/sessions?include=unresponsive&ids=" + target, "dir", "/work/priv", stopped},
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
				priv.dir = "/work/priv-guess"
				requireStatus(t, priv.register(t, rig, target), http.StatusOK, "the registration under PRIV")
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
				if !blind {
					return
				}
				if unfiltered := rig.call(t, http.MethodGet, token, listed.path, ""); guess.Code != unfiltered.Code || guess.Body.String() != unfiltered.Body.String() {
					t.Errorf("while the private projects are unreadable %s answers %d %s with a %s filter and %d %s with none; want one answer, which tells nothing of the session",
						listed.path, guess.Code, guess.Body.String(), listed.filter, unfiltered.Code, unfiltered.Body.String())
				}
			})
		}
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

func TestTheHandoverGateJudgesASessionWhoseDamagedRecordAnInterestChangeRewroteByItsPrincipal(t *testing.T) {
	t.Parallel()
	const principal, replaced, claimant = "service:example-fleet", "ses_rewritten_replaced", "ses_rewritten_claimant"
	request := httptest.NewRequest(http.MethodPost, "/v1/roles/set", nil)
	request = request.WithContext(context.WithValue(request.Context(), brokerCallerKey{}, ciphertoken.Caller{Service: "example-fleet"}))
	if got := requestPrincipal(request); got != principal {
		t.Fatalf("the claim's credential acts for %q; the test needs %q", got, principal)
	}
	for _, row := range []struct {
		name             string
		damaged, cleared bool
	}{
		{"a chunked record missing a chunk", true, false},
		{"control: a chunked record missing a chunk whose principal another registration's admission cleared", true, true},
		{"control: the chunked record whole", false, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			conn := kvchunktest.SmallPayloadNATS(t)
			known := openKnownSessionsOn(t, conn, time.Now)
			topics := kvchunktest.Topics("rewritten", 400)
			recordKnown(t, known, session.KnownSession{SessionID: replaced, Principal: principal, Topics: topics})
			registerAs(t, known, principal, claimant)
			if row.cleared {
				if _, err := known.AdmitRegistration(testwait.Context(t), replaced, "service:another-fleet", nil, nil); err != nil {
					t.Fatalf("admit %s's registration as another principal: %v", replaced, err)
				}
			}
			if row.damaged {
				js, err := conn.JetStream()
				if err != nil {
					t.Fatal(err)
				}
				kv, err := js.KeyValue(bus.KnownSessionBucket)
				if err != nil {
					t.Fatalf("open the known-session bucket: %v", err)
				}
				layout := kvchunktest.HeadLayout(t, kv, replaced)
				if err := kv.Delete(layout.Keys()[layout.Chunks/2]); err != nil {
					t.Fatalf("delete a chunk of %s's record: %v", replaced, err)
				}
			}
			entry := session.SessionEntry{Title: "the replaced session's", Projects: []string{}, UpdatedAt: 1, CredentialAt: 1}
			if err := reconcileKnown(testwait.Context(t), known, replaced, topics[:len(topics)-1], entry, true); err != nil {
				t.Fatalf("record the interest change: %v", err)
			}
			why, verdict, err := handoverRefusal(t.Context(), clocktest.Held(), request, known, replaced, claimant, false)
			previous, stands, standsErr := handoverStands(t.Context(), clocktest.Held(), known, replaced, claimant)
			if row.cleared {
				if err != nil || !strings.Contains(why, "names no principal") || verdict != passRefused || stands != passRefused || standsErr != nil {
					t.Errorf("handoverRefusal = %q, verdict %d, %v and handoverStands = verdict %d, %v; want the claim refused and the handover not standing (passRefused), as for any record whose principal was cleared", why, verdict, err, stands, standsErr)
				}
				return
			}
			if why != "" || verdict != passCopies || err != nil {
				t.Errorf("handoverRefusal(%s replaced by %s) = %q, verdict %d, %v; want the handover to stand (passCopies), both registered as %s", replaced, claimant, why, verdict, err, principal)
			}
			if standsErr != nil || stands != passCopies || previous != principal {
				t.Errorf("handoverStands = %q, verdict %d, %v; want %s, standing (passCopies), no error", previous, stands, standsErr, principal)
			}
		})
	}
}

func TestAnInterestChangeOverADamagedPRIVRecordShowsATokenWithoutPRIVNoneOfItsTopics(t *testing.T) {
	t.Parallel()
	const target = "ses_one_registration_damaged"
	priv, pub := oneRegistrations["PRIV"], oneRegistrations["PUB"]
	newerPRIVElsewhere := func(t *testing.T, rig *privateRig) {
		t.Helper()
		requireStatus(t, pub.register(t, rig, target), http.StatusOK, "the registration under PUB")
		ctx := testwait.Context(t)
		if _, err := rig.deps.registry.UpsertWithin(ctx, store.Interest{SessionID: target, MachineID: "test-machine"}, []string{priv.topic}, nil); err != nil {
			t.Fatalf("write the row of the registration under PRIV: %v", err)
		}
		held, _, err := rig.deps.known.Read(ctx, target)
		if err != nil {
			t.Fatalf("read the record of the registration under PUB: %v", err)
		}
		admission, err := rig.deps.known.AdmitRegistration(ctx, target, held.Principal, nil, nil)
		if err != nil {
			t.Fatalf("admit the registration under PRIV: %v", err)
		}
		record := session.KnownSession{SessionID: target, Title: priv.title, Capabilities: priv.capabilities, Topics: []string{priv.topic, sharedRegistrationTopic, contracts.LegacyAgentSubject(target)},
			Principal: held.Principal, Scope: session.NewKnownScope(held.Principal, session.TokenProjects{Named: []string{"PRIV"}})}
		if err := rig.deps.known.RecordRegistrationWithin(ctx, admission, record, nil); err != nil {
			t.Fatalf("record the registration under PRIV: %v", err)
		}
	}
	for _, row := range []struct {
		name    string
		damaged bool
		build   func(t *testing.T, rig *privateRig)
	}{
		{"this_listener_holds_an_earlier_PUB_entry_and_another_completed_a_PRIV_registration", true, newerPRIVElsewhere},
		{"a_PUB_registration_through_a_listener_whose_known_session_store_is_not_open_follows_a_PRIV_one", true, func(t *testing.T, rig *privateRig) {
			requireStatus(t, priv.register(t, rig, target), http.StatusOK, "the registration under PRIV")
			known := rig.deps.known
			rig.deps.known = &session.KnownSessions{}
			deleteSessionEntry(t, rig, target)
			requireStatus(t, pub.register(t, rig, target), http.StatusOK, "the registration under PUB through a listener whose known-session store is not open")
			rig.deps.known = known
		}},
		{"a_session_registered_with_no_credential_then_under_PRIV_and_PUB_through_a_listener_whose_known_session_store_is_not_open", true, func(t *testing.T, rig *privateRig) {
			requireStatus(t, rig.callShared(t, http.MethodPost, subscribeRoute, consumerRegistration(target, "epoch-1", sharedRegistrationTopic)), http.StatusOK, "the registration with no credential")
			if head, _, err := rig.deps.known.Read(testwait.Context(t), target); err != nil || !head.PrincipalRecorded || head.Principal != "" {
				t.Fatalf("the registration with no credential left a record naming %q, recorded %t (%v); the row needs no principal, recorded", head.Principal, head.PrincipalRecorded, err)
			}
			known := rig.deps.known
			rig.deps.known = &session.KnownSessions{}
			requireStatus(t, priv.register(t, rig, target), http.StatusOK, "the registration under PRIV through a listener whose known-session store is not open")
			deleteSessionEntry(t, rig, target)
			requireStatus(t, pub.register(t, rig, target), http.StatusOK, "the registration under PUB through a listener whose known-session store is not open")
			rig.deps.known = known
		}},
		{"control_this_listener_holds_an_earlier_PUB_entry_over_the_PRIV_record_whole", false, newerPRIVElsewhere},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, token := newSnapshotRig(t, false)
			row.build(t, rig)
			var head []string
			if row.damaged {
				loseKnownRecordChunk(t, rig, target)
				head = knownHeadTopics(t, rig, target)
			}
			unsubscribe := fmt.Sprintf(`{"session_id":%q,"topics":[%q]}`, target, sharedRegistrationTopic)
			requireStatus(t, rig.call(t, http.MethodPost, pub.token(rig, target), "/v1/interests/unsubscribe", unsubscribe), http.StatusOK, "the unsubscribe under PUB")
			if record, found, err := rig.deps.known.Read(testwait.Context(t), target); row.damaged && (err != nil || !found || slices.ContainsFunc(record.Topics, func(topic string) bool { return !slices.Contains(head, topic) })) {
				t.Errorf("the record rewritten over the damaged head holds %v (found %t, %v); want no topic the head %v lacked", record.Topics, found, err, head)
			}
			deleteSessionEntry(t, rig, target)
			requireNoneShown(t, rig, token, target, "the entry gone after the unsubscribe", []string{priv.topic})
		})
	}
}

func TestAPublicRecordRewrittenOverADamagedHeadKeepsItsScope(t *testing.T) {
	t.Parallel()
	const target = "ses_one_registration_damaged_public"
	pub := oneRegistrations["PUB"]
	next := oneRegistration{project: "ACME", title: "registration under ACME", capabilities: []string{"btw"}, topic: "notifications.team.one-registration-acme"}
	rig, token := newSnapshotRig(t, false)
	requireStatus(t, pub.register(t, rig, target), http.StatusOK, "the registration under PUB")
	loseKnownRecordChunk(t, rig, target)
	unsubscribe := fmt.Sprintf(`{"session_id":%q,"topics":[%q]}`, target, sharedRegistrationTopic)
	requireStatus(t, rig.call(t, http.MethodPost, pub.token(rig, target), "/v1/interests/unsubscribe", unsubscribe), http.StatusOK, "the unsubscribe under PUB")
	deleteSessionEntry(t, rig, target)
	t.Run("the_rewritten_record_keeps_the_heads_public_scope_so_a_token_naming_no_private_project_is_shown_it", func(t *testing.T) {
		if record, found, err := rig.deps.known.Read(testwait.Context(t), target); err != nil || !found || !record.ScopeRecorded() || !slices.Equal(record.ScopeProjects(), []string{pub.project}) {
			t.Errorf("the rewritten record reads scope %v, recorded %t (found %t, %v); want the head's [%s], recorded", record.ScopeProjects(), record.ScopeRecorded(), found, err, pub.project)
		}
		requireShown(t, rig, token, target, "the rewritten record, its entry gone", pub.title)
	})
	t.Run("the_next_registration_records_its_own_requests_scope_and_the_token_is_shown_the_session_again", func(t *testing.T) {
		requireStatus(t, next.register(t, rig, target), http.StatusOK, "the next registration, under ACME")
		if record, found, err := rig.deps.known.Read(testwait.Context(t), target); err != nil || !found || !record.ScopeRecorded() || !slices.Equal(record.ScopeProjects(), []string{next.project}) {
			t.Errorf("after the next registration the record reads scope %v, recorded %t (found %t, %v); want the request's [%s] recorded, not the earlier entry's [%s]",
				record.ScopeProjects(), record.ScopeRecorded(), found, err, next.project, pub.project)
		}
		deleteSessionEntry(t, rig, target)
		requireShown(t, rig, token, target, "the next registration's record, its entry gone", next.title)
	})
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
