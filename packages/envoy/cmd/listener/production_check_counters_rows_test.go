package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/kvchunk/kvchunktest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testwait"
)

func growCounterRecords(t *testing.T, r *termWeightRig, id string) []string {
	t.Helper()
	topics := kvchunktest.Topics("merged_counter", 300)
	for start := 1; start < len(topics); start += 100 {
		batch := append([]string{topics[0]}, topics[start:min(start+100, len(topics))]...)
		body := consumerRegistration(id, "counter", batch...)
		if len(body) >= apiBodyLimit {
			t.Fatalf("growth request is %d bytes, want below the route's %d-byte limit", len(body), apiBodyLimit)
		}
		r.request(t, http.MethodPost, "/v1/interests/subscribe", body)
	}
	for _, kv := range []nats.KeyValue{r.interests, r.knownRows} {
		kvchunktest.HeadLayout(t, kv, id)
	}
	return topics
}

func counterRegister(t *testing.T, r *termWeightRig, id string, topics []string) *httptest.ResponseRecorder {
	t.Helper()
	answer := httptest.NewRecorder()
	r.routes.ServeHTTP(answer, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(consumerRegistration(id, "counter", topics...))))
	return answer
}

func counterOtherPrincipal(t *testing.T, r *termWeightRig, id string) {
	t.Helper()
	record, found := r.known.Get(id)
	if !found {
		t.Fatal("the known store's copy has no full record before the principal change")
	}
	record.Principal = "earlier@example.com"
	admission, err := r.known.AdmitRegistration(testwait.Context(t), id, record.Principal, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.known.RecordRegistrationWithin(testwait.Context(t), admission, record, nil); err != nil {
		t.Fatal(err)
	}
}

func counterRecordWants(term string, w *counterWindow) map[string]int64 {
	return map[string]int64{`RecordWrites{term="` + term + `"}`: w.sent(1, 2)}
}

func counterClaim(t *testing.T, r *termWeightRig, id, role string) {
	t.Helper()
	r.request(t, http.MethodPost, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, id, role))
}

func counterPrune(t *testing.T, r *termWeightRig, id string) {
	t.Helper()
	r.deps.consumers.admissions.admit(id, []string{"COUNTER"})
	r.deps.repositories = &edgeRepositories{
		now: r.stamp.Now, logger: logging.NewWithWriter("test", io.Discard),
		answers:   map[string]repositoryAnswer{"COUNTER": {readAt: r.stamp.Now()}},
		unremoved: map[string]bool{},
	}
	pruneEdgeInterests(testwait.Context(t), r.deps, "test-machine")
}

<<<<<<< ours
||||||| base
func runRecordCounterRows(t *testing.T) {
	for _, row := range []struct {
		name, term    string
		lost, refused bool
	}{
		{name: "clean stop chunked", term: "clean_stop", lost: true},
		{name: "unsubscribe chunked", term: "unsubscribe", refused: true},
		{name: "admin delete chunked", term: "interest_admin_delete"},
		{name: "role claim chunked", term: "role_claim"},
		{name: "role takeover chunked", term: "role_claim"},
		{name: "edge prune chunked", term: "edge_prune"},
		{name: "GET interests", term: "interest_admin_delete"},
		{name: "unsubscribe all chunked", term: "unsubscribe"},
		{name: "unsubscribe empties chunked row", term: "unsubscribe"},
		{name: "edge prune empties chunked row", term: "edge_prune"},
		{name: "takeover empties former row", term: "role_claim"},
		{name: "rollback empties claimant row", term: "role_claim"},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newCounterTermRig(t, false)
			const id, role = "ses_counter", "legion-counter-controller"
			topics := growCounterRecords(t, r, id)
			if strings.HasPrefix(row.name, "edge prune") {
				github := make([]string, len(topics))
				for index, topic := range topics {
					under := "notifications.github.acme.left.pr"
					if index == 0 {
						under = "notifications.github.acme.left"
					}
					github[index] = strings.Replace(topic, "notifications.team.merged_counter", under, 1)
				}
				if _, err := r.harness.registry.Remove(testwait.Context(t), id, nil, store.RoleReleaseAuthority{}, nil); err != nil {
					t.Fatal(err)
				}
				for start := 1; start < len(github); start += 100 {
					batch := append([]string{github[0]}, github[start:min(start+100, len(github))]...)
					r.request(t, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(id, "counter", batch...))
				}
				if row.name == "edge prune empties chunked row" {
					current, _, err := r.harness.registry.RefreshAt(testwait.Context(t), id)
					if err != nil {
						t.Fatal(err)
					}
					var keep []string
					for _, topic := range current.Topics {
						if !strings.HasPrefix(topic, "notifications.github.") {
							keep = append(keep, topic)
						}
					}
					if _, err := r.harness.registry.Remove(testwait.Context(t), id, keep, store.RoleReleaseAuthority{}, nil); err != nil {
						t.Fatal(err)
					}
				}
				recordFollowedTopics(testwait.Context(t), r.deps, id, nil, logging.NewWithWriter("test", io.Discard))
				kvchunktest.HeadLayout(t, r.interests, id)
			}
			if row.name == "role takeover chunked" || row.name == "takeover empties former row" {
				growCounterRecords(t, r, "ses_counter_former")
				counterClaim(t, r, "ses_counter_former", role)
				if row.name == "takeover empties former row" {
					current, _, err := r.harness.registry.RefreshAt(testwait.Context(t), "ses_counter_former")
					if err != nil {
						t.Fatal(err)
					}
					var remove []string
					for _, topic := range current.Topics {
						if topic != "notifications.role."+role {
							remove = append(remove, topic)
						}
					}
					if _, err := r.harness.registry.Remove(testwait.Context(t), "ses_counter_former", remove, store.RoleReleaseAuthority{}, nil); err != nil {
						t.Fatal(err)
					}
				}
			}
			if row.name == "rollback empties claimant row" {
				if _, err := r.harness.registry.Remove(testwait.Context(t), id, nil, store.RoleReleaseAuthority{}, nil); err != nil {
					t.Fatal(err)
				}
				info, err := r.client.JS().StreamInfo("KV_" + bus.RoleClaimBucket)
				if err != nil {
					t.Fatal(err)
				}
				info.Config.MaxMsgSize = 1
				if _, err := r.client.JS().UpdateStream(&info.Config); err != nil {
					t.Fatal(err)
				}
			}
			w := startCounterWindow(t, r)
			if row.lost {
				var once sync.Once
				r.knownWrites.answer = func(write observedBucketWrite) (err error) {
					if write.key == id {
						once.Do(func() { err = nats.ErrTimeout })
					}
					return err
				}
			}
			if row.refused {
				var once sync.Once
				r.interestWrites.beforeUpdate = func(key string) {
					if key == id {
						once.Do(func() {
							if err := putStoredAgain(r.interests, id); err != nil {
								t.Errorf("move the interest row under the unsubscribe: %v", err)
								return
							}
							w.outside[1]++
						})
					}
				}
			}
			switch row.name {
			case "clean stop chunked":
				r.stamp.Advance(time.Minute)
				r.request(t, http.MethodDelete, "/v1/sessions/"+id, "")
				r.deps.consumers.awaitDeletes(testwait.Context(t))
				if _, err := r.sessions.Get(id); !errors.Is(err, nats.ErrKeyNotFound) {
					t.Errorf("clean stop left an entry: %v", err)
				}
			case "GET interests":
				r.request(t, http.MethodGet, "/v1/interests/", "")
			case "admin delete chunked":
				counterAdminDelete(t, r, id)
			case "unsubscribe all chunked":
				r.request(t, http.MethodPost, "/v1/interests/unsubscribe", `{"session_id":"ses_counter"}`)
			case "unsubscribe empties chunked row":
				current, _, err := r.harness.registry.RefreshAt(testwait.Context(t), id)
				if err != nil {
					t.Fatal(err)
				}
				body, err := json.Marshal(map[string]any{"session_id": id, "topics": current.Topics})
				if err != nil {
					t.Fatal(err)
				}
				r.request(t, http.MethodPost, "/v1/interests/unsubscribe", string(body))
			case "unsubscribe chunked":
				body, err := json.Marshal(map[string]any{"session_id": id, "topics": []string{topics[1]}})
				if err != nil {
					t.Fatal(err)
				}
				r.request(t, http.MethodPost, "/v1/interests/unsubscribe", string(body))
				current, _, err := r.harness.registry.RefreshAt(testwait.Context(t), id)
				if err != nil || slices.Contains(current.Topics, topics[1]) {
					t.Errorf("unsubscribe did not remove its topic: %v", err)
				}
			case "edge prune chunked", "edge prune empties chunked row":
				counterPrune(t, r, id)
			case "rollback empties claimant row":
				answer := httptest.NewRecorder()
				r.routes.ServeHTTP(answer, httptest.NewRequest(http.MethodPost, "/v1/roles/set", strings.NewReader(fmt.Sprintf(`{"session_id":%q,"role":%q}`, id, role))))
				if answer.Code == http.StatusOK {
					t.Error("role claim succeeded despite the server's one-byte record bound")
				}
			default:
				counterClaim(t, r, id, role)
				holder, err := r.harness.registry.RoleHolder(role)
				if err != nil || holder != id {
					t.Errorf("role holder = %q, %v; want %s", holder, err, id)
				}
			}
			if row.name != "GET interests" && w.sent(1, 2) == 0 {
				t.Error("the record-writing path sent no record write")
			}
			if row.name == "GET interests" && w.sent(0, 1, 2) != 0 {
				t.Errorf("GET sent %d bucket writes, want 0", w.sent(0, 1, 2))
			}
			w.require(t, counterRecordWants(row.term, w))
			outcomes := w.outcomes(t)
			if row.lost && outcomes[2]["lost"] != 1 {
				t.Errorf("lost known outcomes = %v; want one lost head answer", outcomes[2])
			}
			if row.refused && outcomes[1]["refused"] != 1 {
				t.Errorf("interest outcomes = %v; want one refused compare-and-swap", outcomes[1])
			}
			if strings.Contains(row.name, "empties") || row.name == "admin delete chunked" || row.name == "unsubscribe all chunked" {
				emptyID := id
				if row.name == "takeover empties former row" {
					emptyID = "ses_counter_former"
				}
				if _, err := r.interests.Get(emptyID); !errors.Is(err, nats.ErrKeyNotFound) {
					t.Errorf("empty interest row %s read = %v; want its delete", emptyID, err)
				}
			}
		})
	}
	runAbsentRecordCounterRows(t)
}

func runAbsentRecordCounterRows(t *testing.T) {
	for _, term := range []string{"interest_admin_delete", "unsubscribe"} {
		for _, state := range []string{"absent", "marker"} {
			for _, old := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s %s old=%t", term, state, old), func(t *testing.T) {
					r := newCounterTermRig(t, false)
					const id = "ses_counter"
					r.request(t, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(id, "counter"))
					if _, err := r.harness.registry.Remove(testwait.Context(t), id, nil, store.RoleReleaseAuthority{}, nil); err != nil {
						t.Fatal(err)
					}
					recordFollowedTopics(testwait.Context(t), r.deps, id, nil, logging.NewWithWriter("test", io.Discard))
					if state == "absent" {
						if err := r.interests.Purge(id); err != nil {
							t.Fatal(err)
						}
						if err := r.client.JS().PurgeStream("KV_"+bus.InterestBucket, &nats.StreamPurgeRequest{Subject: "$KV." + bus.InterestBucket + "." + id}); err != nil {
							t.Fatal(err)
						}
					}
					if old {
						r.stamp.Advance(session.KnownSessionRefreshAge + time.Millisecond)
					}
					w := startCounterWindow(t, r)
					if term == "unsubscribe" {
						r.request(t, http.MethodPost, "/v1/interests/unsubscribe", `{"session_id":"ses_counter"}`)
					} else {
						counterAdminDelete(t, r, id)
					}
					if got := w.sent(1); got != 0 {
						t.Errorf("%s interest sends = %d, want 0", state, got)
					}
					if old && w.sent(2) == 0 {
						t.Error("an old known record was not refreshed")
					}
					if !old && w.sent(2) != 0 {
						t.Errorf("a fresh matching known record sent %d writes, want 0", w.sent(2))
					}
					w.require(t, counterRecordWants(term, w))
				})
			}
		}
	}
	t.Run("administrative delete retries a server-written replacement", func(t *testing.T) {
		r := newCounterTermRig(t, false)
		const id = "ses_counter"
		r.request(t, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(id, "counter", "notifications.team.counter"))
		if _, err := r.interests.Put("ses_counter_source", []byte(`{"session_id":"ses_counter_source","machine_id":"test-machine","topics":[]}`)); err != nil {
			t.Fatal(err)
		}
		entry, err := r.harness.sessions.Get(id)
		if err != nil {
			t.Fatal(err)
		}
		if err := r.known.RecordWithin(testwait.Context(t), session.KnownSession{SessionID: id, Title: entry.Title, Capabilities: entry.Capabilities}, nil); err != nil {
			t.Fatal(err)
		}
		w := startCounterWindow(t, r)
		var once sync.Once
		r.interestWrites.beforeSend = func(kind, key string) (err error) {
			if kind == "Delete" && key == id {
				once.Do(func() {
					err = callbackStep(t, func(t testing.TB) {
						testnats.ServerCopiesKey(t, r.client.Conn, bus.InterestBucket, id, bus.InterestBucket, "ses_counter_source")
					})
					if err == nil {
						w.outside[1]++
					}
				})
			}
			return err
		}
		counterAdminDelete(t, r, id)
		if got := w.sent(1); got != 2 {
			t.Errorf("fenced delete and fallback sent %d interest deletes, want 2", got)
		}
		if got := w.sent(2); got != 0 {
			t.Errorf("fresh matching known record sent %d writes beside the two deletes, want 0", got)
		}
		w.require(t, counterRecordWants("interest_admin_delete", w))
	})
}

func runEdgeCounterRows(t *testing.T) {
	for _, kind := range []string{"renewal", "gap_mark_set", "gap_mark_clear", "gap_mark_set loses first compare-and-swap"} {
		t.Run(kind, func(t *testing.T) {
			r := newCounterTermRig(t, false)
			const id = "ses_counter"
			if err := r.harness.sessions.Put(id, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true, Projects: []string{"COUNTER"}}); err != nil {
				t.Fatal(err)
			}
			logger := logging.NewWithWriter("test", io.Discard)
			hold := &edgeTopicHold{sessionID: id, projects: []string{"COUNTER"}, logger: logger, checkCounters: r.counters}
			relays := &sessionRelays{sessions: r.harness.sessions, logger: logger, clock: clocktest.New(r.start), checkCounters: r.counters}
			mark := ""
			if kind == "gap_mark_clear" {
				var err error
				mark, err = relays.noteRepositoryGap(testwait.Context(t), id)
				if err != nil {
					t.Fatal(err)
				}
			}
			w := startCounterWindow(t, r)
			if strings.Contains(kind, "loses") {
				var once sync.Once
				r.sessionWrites.beforeUpdate = func(key string) {
					if key == id {
						once.Do(func() {
							if err := putStoredAgain(r.sessions, id); err != nil {
								t.Errorf("move the entry under the edge write: %v", err)
								return
							}
							w.outside[0]++
						})
					}
				}
			}
			r.stamp.Advance(time.Minute)
			switch kind {
			case "renewal":
				hold.renewThroughOutage(testwait.Context(t), r.harness.sessions, "test-machine")
			case "gap_mark_clear":
				relays.repositoryGapSent(testwait.Context(t), id, mark)
			default:
				var err error
				mark, err = relays.noteRepositoryGap(testwait.Context(t), id)
				if err != nil {
					t.Fatal(err)
				}
			}
			label := strings.Split(kind, " ")[0]
			w.require(t, map[string]int64{`EdgeSessionWrites{kind="` + label + `"}`: w.sent(0)})
			want := int64(1)
			if strings.Contains(kind, "loses") {
				want = 2
			}
			if got := w.sent(0); got != want {
				t.Errorf("%s sends = %d, want %d", kind, got, want)
			}
			if outcomes := w.outcomes(t); outcomes[0]["answered"] != 1 || outcomes[0]["refused"] != want-1 {
				t.Errorf("edge entry outcomes = %v, want one stored write and %d refused sends", outcomes[0], want-1)
			}
			entry, err := r.harness.sessions.Refresh(testwait.Context(t), id)
			if err != nil {
				t.Fatal(err)
			}
			if label == "renewal" && entry.UpdatedAt != r.stamp.Now().UnixMilli() {
				t.Errorf("renewed heartbeat = %d, want %d", entry.UpdatedAt, r.stamp.Now().UnixMilli())
			}
			if label == "gap_mark_set" && entry.RepositoryGap != mark {
				t.Errorf("stored gap mark = %q, want %q", entry.RepositoryGap, mark)
			}
			if label == "gap_mark_clear" && entry.RepositoryGap != "" {
				t.Errorf("cleared gap mark = %q, want empty", entry.RepositoryGap)
			}
		})
	}
}

func runReapCounterRows(t *testing.T) {
	for _, row := range []struct {
		name                       string
		chunked, lost, deleteLoses bool
	}{
		{name: "one message"}, {name: "record stored in chunks", chunked: true},
		{name: "answer lost after commit", lost: true}, {name: "entry delete loses", deleteLoses: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newCounterTermRig(t, false)
			const id = "ses_counter"
			if row.chunked {
				growCounterRecords(t, r, id)
			} else {
				r.request(t, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(id, "counter", "notifications.team.counter"))
			}
			r.stamp.Advance(time.Minute)
			if err := r.harness.sessions.Put(id, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}); err != nil {
				t.Fatal(err)
			}
			heartbeat := r.stamp.Now().UnixMilli()
			_, gone := r.harness.sessions.Windows()
			r.stamp.Advance(gone + time.Millisecond)
			w := startCounterWindow(t, r)
			if row.lost {
				var once sync.Once
				r.knownWrites.answer = func(write observedBucketWrite) (err error) {
					if write.key == id {
						once.Do(func() { err = nats.ErrTimeout })
					}
					return err
				}
			}
			if row.deleteLoses {
				var once sync.Once
				r.sessionWrites.beforeSend = func(kind, key string) (err error) {
					if kind == "Delete" && key == id {
						once.Do(func() {
							if err = putStoredAgain(r.sessions, id); err != nil {
								t.Errorf("move the entry under the reap's delete: %v", err)
								return
							}
							w.outside[0]++
						})
					}
					return err
				}
			}
			reaped := r.harness.sessions.ReapSessions(testwait.Context(t), session.SessionReaper{Known: r.known, KnownWrites: r.counters.KnownSessionReapWrites})
			w.require(t, map[string]int64{"KnownSessionReapWrites": w.sent(2)})
			if w.sent(2) == 0 {
				t.Error("the reap sent no known-record write")
			}
			if row.chunked && w.sent(2) <= 1 {
				t.Errorf("chunked reap sends = %d, want chunks, head and replaced-chunk deletes", w.sent(2))
			}
			if row.deleteLoses && reaped != 0 {
				t.Errorf("reaped %d entries after a refused delete, want 0", reaped)
			}
			if !row.lost && !row.deleteLoses && reaped != 1 {
				t.Errorf("reaped %d entries, want 1", reaped)
			}
			record, found, err := r.known.Read(testwait.Context(t), id)
			if err != nil || !found || record.LastSeen != heartbeat {
				t.Errorf("known last_seen = %d, found %t, %v; want %d", record.LastSeen, found, err, heartbeat)
			}
			if row.lost && w.outcomes(t)[2]["lost"] != 1 {
				t.Error("the reap did not exercise exactly one committed write with its answer lost")
			}
		})
	}
}

func runCounterZeroRow(t *testing.T) {
	for _, path := range []string{"unchanged heartbeat", "role claim", "clean stop", "edge renewal", "session reap", "consumer repair", "full registration"} {
		t.Run(path, func(t *testing.T) {
			r := newCounterTermRig(t, path == "unchanged heartbeat")
			const id = "ses_counter"
			if path != "full registration" {
				r.request(t, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(id, "counter", "notifications.team.counter"))
			}
			w := startCounterWindow(t, r)
			switch path {
			case "unchanged heartbeat", "full registration":
				counterRegister(t, r, id, []string{"notifications.team.counter"})
			case "role claim":
				counterClaim(t, r, id, "counter-role")
			case "clean stop":
				r.stamp.Advance(time.Minute)
				r.request(t, http.MethodDelete, "/v1/sessions/"+id, "")
				r.deps.consumers.awaitDeletes(testwait.Context(t))
			case "edge renewal":
				hold := &edgeTopicHold{sessionID: id, logger: logging.NewWithWriter("test", io.Discard), checkCounters: r.counters}
				hold.renewThroughOutage(testwait.Context(t), r.harness.sessions, "test-machine")
			case "session reap":
				r.stamp.Advance(time.Minute)
				if err := r.harness.sessions.Put(id, session.SessionEntry{MachineID: "test-machine"}); err != nil {
					t.Fatal(err)
				}
				_, gone := r.harness.sessions.Windows()
				r.stamp.Advance(gone + time.Millisecond)
				w = startCounterWindow(t, r)
				r.harness.sessions.ReapSessions(testwait.Context(t), session.SessionReaper{Known: r.known, KnownWrites: r.counters.KnownSessionReapWrites})
			case "consumer repair":
				entry, err := r.sessions.Get(id)
				if err != nil {
					t.Fatal(err)
				}
				if err := r.harness.sessions.Delete(testwait.Context(t), id); err != nil {
					t.Fatal(err)
				}
				r.deps.consumers.beforeConsumerDelete = func(string) {
					if _, err := r.sessions.Put(id, entry.Value()); err != nil {
						t.Errorf("write the registration the delete races: %v", err)
						return
					}
					w = startCounterWindowInHook(t, r)
				}
				r.deps.consumers.deleteConsumer(testwait.Context(t), r.deps, id, nil)
				finishCounterRewrites(t, r)
			}
			after := heartbeatCounterSamples(t, r.met)
			for series, before := range w.counts {
				if strings.HasPrefix(series, "FullRegistrationWrites") && path != "full registration" || strings.HasPrefix(series, "RecordWrites") && path != "role claim" && path != "clean stop" {
					if got := after[series] - before; got != 0 {
						t.Errorf("%s moved %s by %d, want this other term's writes excluded", path, series, got)
					}
				}
			}
			own := map[string]string{
				"unchanged heartbeat": `Registrations{path="unchanged"}`, "role claim": `RecordWrites{term="role_claim"}`,
				"clean stop": `RecordWrites{term="clean_stop"}`, "edge renewal": `EdgeSessionWrites{kind="renewal"}`,
				"session reap": "KnownSessionReapWrites", "consumer repair": "SessionConsumerRepairRewrites",
				"full registration": `FullRegistrationWrites{bucket="sessions"}`,
			}[path]
			if got := after[own] - w.counts[own]; got == 0 {
				t.Errorf("%s did not move its own series %s", path, own)
			}
			w.outcomes(t)
		})
	}
}

=======
func runRecordCounterRows(t *testing.T) {
	for _, row := range []struct {
		name, term    string
		lost, refused bool
	}{
		{name: "clean stop chunked", term: "clean_stop", lost: true},
		{name: "unsubscribe chunked", term: "unsubscribe", refused: true},
		{name: "admin delete chunked", term: "interest_admin_delete"},
		{name: "role claim chunked", term: "role_claim"},
		{name: "role takeover chunked", term: "role_claim"},
		{name: "edge prune chunked", term: "edge_prune"},
		{name: "GET interests", term: "interest_admin_delete"},
		{name: "unsubscribe all chunked", term: "unsubscribe"},
		{name: "unsubscribe empties chunked row", term: "unsubscribe"},
		{name: "edge prune empties chunked row", term: "edge_prune"},
		{name: "takeover empties former row", term: "role_claim"},
		{name: "rollback empties claimant row", term: "role_claim"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newCounterTermRig(t, false)
			const id, role = "ses_counter", "legion-counter-controller"
			topics := growCounterRecords(t, r, id)
			if strings.HasPrefix(row.name, "edge prune") {
				github := make([]string, len(topics))
				for index, topic := range topics {
					under := "notifications.github.acme.left.pr"
					if index == 0 {
						under = "notifications.github.acme.left"
					}
					github[index] = strings.Replace(topic, "notifications.team.merged_counter", under, 1)
				}
				if _, err := r.harness.registry.Remove(testwait.Context(t), id, nil, store.RoleReleaseAuthority{}, nil); err != nil {
					t.Fatal(err)
				}
				for start := 1; start < len(github); start += 100 {
					batch := append([]string{github[0]}, github[start:min(start+100, len(github))]...)
					r.request(t, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(id, "counter", batch...))
				}
				if row.name == "edge prune empties chunked row" {
					current, _, err := r.harness.registry.RefreshAt(testwait.Context(t), id)
					if err != nil {
						t.Fatal(err)
					}
					var keep []string
					for _, topic := range current.Topics {
						if !strings.HasPrefix(topic, "notifications.github.") {
							keep = append(keep, topic)
						}
					}
					if _, err := r.harness.registry.Remove(testwait.Context(t), id, keep, store.RoleReleaseAuthority{}, nil); err != nil {
						t.Fatal(err)
					}
				}
				recordFollowedTopics(testwait.Context(t), r.deps, id, nil, logging.NewWithWriter("test", io.Discard))
				kvchunktest.HeadLayout(t, r.interests, id)
			}
			if row.name == "role takeover chunked" || row.name == "takeover empties former row" {
				growCounterRecords(t, r, "ses_counter_former")
				counterClaim(t, r, "ses_counter_former", role)
				if row.name == "takeover empties former row" {
					current, _, err := r.harness.registry.RefreshAt(testwait.Context(t), "ses_counter_former")
					if err != nil {
						t.Fatal(err)
					}
					var remove []string
					for _, topic := range current.Topics {
						if topic != "notifications.role."+role {
							remove = append(remove, topic)
						}
					}
					if _, err := r.harness.registry.Remove(testwait.Context(t), "ses_counter_former", remove, store.RoleReleaseAuthority{}, nil); err != nil {
						t.Fatal(err)
					}
				}
			}
			if row.name == "rollback empties claimant row" {
				if _, err := r.harness.registry.Remove(testwait.Context(t), id, nil, store.RoleReleaseAuthority{}, nil); err != nil {
					t.Fatal(err)
				}
				info, err := r.client.JS().StreamInfo("KV_" + bus.RoleClaimBucket)
				if err != nil {
					t.Fatal(err)
				}
				info.Config.MaxMsgSize = 1
				if _, err := r.client.JS().UpdateStream(&info.Config); err != nil {
					t.Fatal(err)
				}
			}
			w := startCounterWindow(t, r)
			if row.lost {
				var once sync.Once
				r.knownWrites.answer = func(write observedBucketWrite) (err error) {
					if write.key == id {
						once.Do(func() { err = nats.ErrTimeout })
					}
					return err
				}
			}
			if row.refused {
				var once sync.Once
				r.interestWrites.beforeUpdate = func(key string) {
					if key == id {
						once.Do(func() {
							if err := putStoredAgain(r.interests, id); err != nil {
								t.Errorf("move the interest row under the unsubscribe: %v", err)
								return
							}
							w.outside[1]++
						})
					}
				}
			}
			switch row.name {
			case "clean stop chunked":
				r.stamp.Advance(time.Minute)
				r.request(t, http.MethodDelete, "/v1/sessions/"+id, "")
				r.deps.consumers.awaitDeletes(testwait.Context(t))
				if _, err := r.sessions.Get(id); !errors.Is(err, nats.ErrKeyNotFound) {
					t.Errorf("clean stop left an entry: %v", err)
				}
			case "GET interests":
				r.request(t, http.MethodGet, "/v1/interests/", "")
			case "admin delete chunked":
				counterAdminDelete(t, r, id)
			case "unsubscribe all chunked":
				r.request(t, http.MethodPost, "/v1/interests/unsubscribe", `{"session_id":"ses_counter"}`)
			case "unsubscribe empties chunked row":
				current, _, err := r.harness.registry.RefreshAt(testwait.Context(t), id)
				if err != nil {
					t.Fatal(err)
				}
				body, err := json.Marshal(map[string]any{"session_id": id, "topics": current.Topics})
				if err != nil {
					t.Fatal(err)
				}
				r.request(t, http.MethodPost, "/v1/interests/unsubscribe", string(body))
			case "unsubscribe chunked":
				body, err := json.Marshal(map[string]any{"session_id": id, "topics": []string{topics[1]}})
				if err != nil {
					t.Fatal(err)
				}
				r.request(t, http.MethodPost, "/v1/interests/unsubscribe", string(body))
				current, _, err := r.harness.registry.RefreshAt(testwait.Context(t), id)
				if err != nil || slices.Contains(current.Topics, topics[1]) {
					t.Errorf("unsubscribe did not remove its topic: %v", err)
				}
			case "edge prune chunked", "edge prune empties chunked row":
				counterPrune(t, r, id)
			case "rollback empties claimant row":
				answer := httptest.NewRecorder()
				r.routes.ServeHTTP(answer, httptest.NewRequest(http.MethodPost, "/v1/roles/set", strings.NewReader(fmt.Sprintf(`{"session_id":%q,"role":%q}`, id, role))))
				if answer.Code == http.StatusOK {
					t.Error("role claim succeeded despite the server's one-byte record bound")
				}
			default:
				counterClaim(t, r, id, role)
				holder, err := r.harness.registry.RoleHolder(role)
				if err != nil || holder != id {
					t.Errorf("role holder = %q, %v; want %s", holder, err, id)
				}
			}
			if row.name != "GET interests" && w.sent(1, 2) == 0 {
				t.Error("the record-writing path sent no record write")
			}
			if row.name == "GET interests" && w.sent(0, 1, 2) != 0 {
				t.Errorf("GET sent %d bucket writes, want 0", w.sent(0, 1, 2))
			}
			w.require(t, counterRecordWants(row.term, w))
			outcomes := w.outcomes(t)
			if row.lost && outcomes[2]["lost"] != 1 {
				t.Errorf("lost known outcomes = %v; want one lost head answer", outcomes[2])
			}
			if row.refused && outcomes[1]["refused"] != 1 {
				t.Errorf("interest outcomes = %v; want one refused compare-and-swap", outcomes[1])
			}
			if strings.Contains(row.name, "empties") || row.name == "admin delete chunked" || row.name == "unsubscribe all chunked" {
				emptyID := id
				if row.name == "takeover empties former row" {
					emptyID = "ses_counter_former"
				}
				if _, err := r.interests.Get(emptyID); !errors.Is(err, nats.ErrKeyNotFound) {
					t.Errorf("empty interest row %s read = %v; want its delete", emptyID, err)
				}
			}
		})
	}
	runAbsentRecordCounterRows(t)
}

func runAbsentRecordCounterRows(t *testing.T) {
	for _, term := range []string{"interest_admin_delete", "unsubscribe"} {
		for _, state := range []string{"absent", "marker"} {
			for _, old := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s %s old=%t", term, state, old), func(t *testing.T) {
					r := newCounterTermRig(t, false)
					const id = "ses_counter"
					r.request(t, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(id, "counter"))
					if _, err := r.harness.registry.Remove(testwait.Context(t), id, nil, store.RoleReleaseAuthority{}, nil); err != nil {
						t.Fatal(err)
					}
					recordFollowedTopics(testwait.Context(t), r.deps, id, nil, logging.NewWithWriter("test", io.Discard))
					if state == "absent" {
						if err := r.interests.Purge(id); err != nil {
							t.Fatal(err)
						}
						if err := r.client.JS().PurgeStream("KV_"+bus.InterestBucket, &nats.StreamPurgeRequest{Subject: "$KV." + bus.InterestBucket + "." + id}); err != nil {
							t.Fatal(err)
						}
					}
					if old {
						r.stamp.Advance(session.KnownSessionRefreshAge + time.Millisecond)
					}
					w := startCounterWindow(t, r)
					if term == "unsubscribe" {
						r.request(t, http.MethodPost, "/v1/interests/unsubscribe", `{"session_id":"ses_counter"}`)
					} else {
						counterAdminDelete(t, r, id)
					}
					if got := w.sent(1); got != 0 {
						t.Errorf("%s interest sends = %d, want 0", state, got)
					}
					if old && w.sent(2) == 0 {
						t.Error("an old known record was not refreshed")
					}
					if !old && w.sent(2) != 0 {
						t.Errorf("a fresh matching known record sent %d writes, want 0", w.sent(2))
					}
					w.require(t, counterRecordWants(term, w))
				})
			}
		}
	}
	t.Run("administrative delete retries a server-written replacement", func(t *testing.T) {
		r := newCounterTermRig(t, false)
		const id = "ses_counter"
		r.request(t, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(id, "counter", "notifications.team.counter"))
		if _, err := r.interests.Put("ses_counter_source", []byte(`{"session_id":"ses_counter_source","machine_id":"test-machine","topics":[]}`)); err != nil {
			t.Fatal(err)
		}
		entry, err := r.harness.sessions.Get(id)
		if err != nil {
			t.Fatal(err)
		}
		if err := r.known.RecordWithin(testwait.Context(t), session.KnownSession{SessionID: id, Title: entry.Title, Capabilities: entry.Capabilities}, nil); err != nil {
			t.Fatal(err)
		}
		w := startCounterWindow(t, r)
		var once sync.Once
		r.interestWrites.beforeSend = func(kind, key string) (err error) {
			if kind == "Delete" && key == id {
				once.Do(func() {
					err = callbackStep(t, func(t testing.TB) {
						testnats.ServerCopiesKey(t, r.client.Conn, bus.InterestBucket, id, bus.InterestBucket, "ses_counter_source")
					})
					if err == nil {
						w.outside[1]++
					}
				})
			}
			return err
		}
		counterAdminDelete(t, r, id)
		if got := w.sent(1); got != 2 {
			t.Errorf("fenced delete and fallback sent %d interest deletes, want 2", got)
		}
		if got := w.sent(2); got != 0 {
			t.Errorf("fresh matching known record sent %d writes beside the two deletes, want 0", got)
		}
		w.require(t, counterRecordWants("interest_admin_delete", w))
	})
}

func runEdgeCounterRows(t *testing.T) {
	for _, kind := range []string{"renewal", "gap_mark_set", "gap_mark_clear", "gap_mark_set loses first compare-and-swap"} {
		t.Run(kind, func(t *testing.T) {
			r := newCounterTermRig(t, false)
			const id = "ses_counter"
			if err := r.harness.sessions.Put(id, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true, Projects: []string{"COUNTER"}}); err != nil {
				t.Fatal(err)
			}
			logger := logging.NewWithWriter("test", io.Discard)
			hold := &edgeTopicHold{sessionID: id, projects: []string{"COUNTER"}, logger: logger, checkCounters: r.counters}
			relays := &sessionRelays{sessions: r.harness.sessions, logger: logger, clock: clocktest.New(r.start), checkCounters: r.counters}
			mark := ""
			if kind == "gap_mark_clear" {
				var err error
				mark, err = relays.noteRepositoryGap(testwait.Context(t), id)
				if err != nil {
					t.Fatal(err)
				}
			}
			w := startCounterWindow(t, r)
			if strings.Contains(kind, "loses") {
				var once sync.Once
				r.sessionWrites.beforeUpdate = func(key string) {
					if key == id {
						once.Do(func() {
							if err := putStoredAgain(r.sessions, id); err != nil {
								t.Errorf("move the entry under the edge write: %v", err)
								return
							}
							w.outside[0]++
						})
					}
				}
			}
			r.stamp.Advance(time.Minute)
			switch kind {
			case "renewal":
				hold.renewThroughOutage(testwait.Context(t), r.harness.sessions, "test-machine")
			case "gap_mark_clear":
				relays.repositoryGapSent(testwait.Context(t), id, mark)
			default:
				var err error
				mark, err = relays.noteRepositoryGap(testwait.Context(t), id)
				if err != nil {
					t.Fatal(err)
				}
			}
			label := strings.Split(kind, " ")[0]
			w.require(t, map[string]int64{`EdgeSessionWrites{kind="` + label + `"}`: w.sent(0)})
			want := int64(1)
			if strings.Contains(kind, "loses") {
				want = 2
			}
			if got := w.sent(0); got != want {
				t.Errorf("%s sends = %d, want %d", kind, got, want)
			}
			if outcomes := w.outcomes(t); outcomes[0]["answered"] != 1 || outcomes[0]["refused"] != want-1 {
				t.Errorf("edge entry outcomes = %v, want one stored write and %d refused sends", outcomes[0], want-1)
			}
			entry, err := r.harness.sessions.Refresh(testwait.Context(t), id)
			if err != nil {
				t.Fatal(err)
			}
			if label == "renewal" && entry.UpdatedAt != r.stamp.Now().UnixMilli() {
				t.Errorf("renewed heartbeat = %d, want %d", entry.UpdatedAt, r.stamp.Now().UnixMilli())
			}
			if label == "gap_mark_set" && entry.RepositoryGap != mark {
				t.Errorf("stored gap mark = %q, want %q", entry.RepositoryGap, mark)
			}
			if label == "gap_mark_clear" && entry.RepositoryGap != "" {
				t.Errorf("cleared gap mark = %q, want empty", entry.RepositoryGap)
			}
		})
	}
}

func runReapCounterRows(t *testing.T) {
	for _, row := range []struct {
		name                       string
		chunked, lost, deleteLoses bool
	}{
		{name: "one message"}, {name: "record stored in chunks", chunked: true},
		{name: "answer lost after commit", lost: true}, {name: "entry delete loses", deleteLoses: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newCounterTermRig(t, false)
			const id = "ses_counter"
			if row.chunked {
				growCounterRecords(t, r, id)
			} else {
				r.request(t, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(id, "counter", "notifications.team.counter"))
			}
			r.stamp.Advance(time.Minute)
			if err := r.harness.sessions.Put(id, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}); err != nil {
				t.Fatal(err)
			}
			heartbeat := r.stamp.Now().UnixMilli()
			_, gone := r.harness.sessions.Windows()
			r.stamp.Advance(gone + time.Millisecond)
			w := startCounterWindow(t, r)
			if row.lost {
				var once sync.Once
				r.knownWrites.answer = func(write observedBucketWrite) (err error) {
					if write.key == id {
						once.Do(func() { err = nats.ErrTimeout })
					}
					return err
				}
			}
			if row.deleteLoses {
				var once sync.Once
				r.sessionWrites.beforeSend = func(kind, key string) (err error) {
					if kind == "Delete" && key == id {
						once.Do(func() {
							if err = putStoredAgain(r.sessions, id); err != nil {
								t.Errorf("move the entry under the reap's delete: %v", err)
								return
							}
							w.outside[0]++
						})
					}
					return err
				}
			}
			reaped := r.harness.sessions.ReapSessions(testwait.Context(t), session.SessionReaper{Known: r.known, KnownWrites: r.counters.KnownSessionReapWrites})
			w.require(t, map[string]int64{"KnownSessionReapWrites": w.sent(2)})
			if w.sent(2) == 0 {
				t.Error("the reap sent no known-record write")
			}
			if row.chunked && w.sent(2) <= 1 {
				t.Errorf("chunked reap sends = %d, want chunks, head and replaced-chunk deletes", w.sent(2))
			}
			if row.deleteLoses && reaped != 0 {
				t.Errorf("reaped %d entries after a refused delete, want 0", reaped)
			}
			if !row.lost && !row.deleteLoses && reaped != 1 {
				t.Errorf("reaped %d entries, want 1", reaped)
			}
			record, found, err := r.known.Read(testwait.Context(t), id)
			if err != nil || !found || record.LastSeen != heartbeat {
				t.Errorf("known last_seen = %d, found %t, %v; want %d", record.LastSeen, found, err, heartbeat)
			}
			if row.lost && w.outcomes(t)[2]["lost"] != 1 {
				t.Error("the reap did not exercise exactly one committed write with its answer lost")
			}
		})
	}
}

func runCounterZeroRow(t *testing.T) {
	for _, path := range []string{"unchanged heartbeat", "role claim", "clean stop", "edge renewal", "session reap", "consumer repair", "full registration"} {
		t.Run(path, func(t *testing.T) {
			r := newCounterTermRig(t, path == "unchanged heartbeat")
			const id = "ses_counter"
			if path != "full registration" {
				r.request(t, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(id, "counter", "notifications.team.counter"))
			}
			w := startCounterWindow(t, r)
			switch path {
			case "unchanged heartbeat", "full registration":
				counterRegister(t, r, id, []string{"notifications.team.counter"})
			case "role claim":
				counterClaim(t, r, id, "counter-role")
			case "clean stop":
				r.stamp.Advance(time.Minute)
				r.request(t, http.MethodDelete, "/v1/sessions/"+id, "")
				r.deps.consumers.awaitDeletes(testwait.Context(t))
			case "edge renewal":
				hold := &edgeTopicHold{sessionID: id, logger: logging.NewWithWriter("test", io.Discard), checkCounters: r.counters}
				hold.renewThroughOutage(testwait.Context(t), r.harness.sessions, "test-machine")
			case "session reap":
				r.stamp.Advance(time.Minute)
				if err := r.harness.sessions.Put(id, session.SessionEntry{MachineID: "test-machine"}); err != nil {
					t.Fatal(err)
				}
				_, gone := r.harness.sessions.Windows()
				r.stamp.Advance(gone + time.Millisecond)
				w = startCounterWindow(t, r)
				r.harness.sessions.ReapSessions(testwait.Context(t), session.SessionReaper{Known: r.known, KnownWrites: r.counters.KnownSessionReapWrites})
			case "consumer repair":
				entry, err := r.sessions.Get(id)
				if err != nil {
					t.Fatal(err)
				}
				if err := r.harness.sessions.Delete(testwait.Context(t), id); err != nil {
					t.Fatal(err)
				}
				r.deps.consumers.beforeConsumerDelete = func(string) {
					if _, err := r.sessions.Put(id, entry.Value()); err != nil {
						t.Errorf("write the registration the delete races: %v", err)
						return
					}
					w = startCounterWindowInHook(t, r)
				}
				r.deps.consumers.deleteConsumer(testwait.Context(t), r.deps, id, nil)
				finishCounterRewrites(t, r)
			}
			after := heartbeatCounterSamples(t, r.met)
			for series, before := range w.counts {
				if strings.HasPrefix(series, "FullRegistrationWrites") && path != "full registration" || strings.HasPrefix(series, "RecordWrites") && path != "role claim" && path != "clean stop" {
					if got := after[series] - before; got != 0 {
						t.Errorf("%s moved %s by %d, want this other term's writes excluded", path, series, got)
					}
				}
			}
			own := map[string]string{
				"unchanged heartbeat": `Registrations{path="unchanged"}`, "role claim": `RecordWrites{term="role_claim"}`,
				"clean stop": `RecordWrites{term="clean_stop"}`, "edge renewal": `EdgeSessionWrites{kind="renewal"}`,
				"session reap": "KnownSessionReapWrites", "consumer repair": "SessionConsumerRepairRewrites",
				"full registration": `FullRegistrationWrites{bucket="sessions"}`,
			}[path]
			if got := after[own] - w.counts[own]; got == 0 {
				t.Errorf("%s did not move its own series %s", path, own)
			}
			w.outcomes(t)
		})
	}
}

>>>>>>> theirs
func counterAdminDelete(t *testing.T, r *termWeightRig, id string) {
	t.Helper()
	answer := httptest.NewRecorder()
	r.routes.ServeHTTP(answer, httptest.NewRequest(http.MethodDelete, "/v1/interests/"+id, nil))
	if answer.Code != http.StatusNoContent {
		t.Fatalf("administrative interest delete = %d %s, want 204", answer.Code, answer.Body.String())
	}
}
<<<<<<< ours
||||||| base

// TestAnUnchangedRegistrationWhoseEntryWriteIsSentAgainCountsOnce holds registrations_total to
// registrations, not sends: it counts each registration by the path that it took, once for each
// occurrence. An unchanged registration whose entry write draws "no response from stream" and is
// sent again by the bus, which sends a write again while no stream took it, is one registration.
// So registrations_total{path="unchanged"} moves by 1 while the session bucket's seam sees the
// entry sent twice, once failed without storing and once stored, and no other counter of the
// production check moves. Without the dropped first send the same registration is the
// "unchanged" row of runRegistrationCounterRows.
func TestAnUnchangedRegistrationWhoseEntryWriteIsSentAgainCountsOnce(t *testing.T) {
	t.Parallel()
	r := newCounterTermRig(t, true)
	const id = "ses_counter_sent_again"
	topics := []string{"notifications.team.counter"}
	r.request(t, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(id, "counter", topics...))
	w := startCounterWindow(t, r)
	var dropped atomic.Bool
	r.sessionWrites.beforeSend = func(kind, key string) error {
		if kind == "Update" && key == id && dropped.CompareAndSwap(false, true) {
			return jetstream.ErrNoStreamResponse
		}
		return nil
	}
	answer := counterRegister(t, r, id, topics)
	if answer.Code != http.StatusOK {
		t.Fatalf("registration = %d %.400s, want 200", answer.Code, answer.Body.String())
	}
	outcomes := w.outcomes(t)
	if !dropped.Load() || w.sent(0) != 2 || outcomes[0]["failed"] != 1 || outcomes[0]["answered"] != 1 {
		t.Fatalf("the unchanged registration's entry write must draw no response from stream once and be stored when sent again: dropped %v, sends %d, entry outcomes %v", dropped.Load(), w.sent(0), outcomes[0])
	}
	w.require(t, map[string]int64{`Registrations{path="unchanged"}`: 1})
}

// A principal clear is counted full when it begins (KnownSessions.AdmitRegistration). When the
// known-session bucket is deleted under that clear, the registration goes on without the bucket,
// and the full path must not count the same registration a second time.
func TestARegistrationWhosePrincipalClearLosesItsBucketCountsOnce(t *testing.T) {
	t.Parallel()
	r := newCounterTermRig(t, true)
	const id = "ses_counter_clear_bucket_lost"
	topics := []string{"notifications.team.counter"}
	r.request(t, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(id, "counter", topics...))
	counterOtherPrincipal(t, r, id)
	fullBefore, unchangedBefore := registrationsOn(t, r.met)
	var deleted atomic.Bool
	r.knownWrites.beforeSend = func(kind, key string) error {
		if kind != "Update" || key != id || !deleted.CompareAndSwap(false, true) {
			return nil
		}
		if err := r.client.JS().DeleteKeyValue(bus.KnownSessionBucket); err != nil {
			t.Errorf("delete the known bucket during the principal clear: %v", err)
			return err
		}
		return errors.New("the known bucket was deleted before the principal clear")
	}
	answer := counterRegister(t, r, id, topics)
	if answer.Code != http.StatusOK {
		t.Fatalf("registration = %d %.400s, want 200 over the missing optional bucket", answer.Code, answer.Body.String())
	}
	var body listenerwire.SubscribeResponse
	if err := json.Unmarshal(answer.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if !deleted.Load() || !slices.Contains(body.Warnings, knownBucketNotOpenWarning) {
		t.Fatalf("registration did not reach the deleted-bucket exception: deleted %t, warnings %v", deleted.Load(), body.Warnings)
	}
	fullAfter, unchangedAfter := registrationsOn(t, r.met)
	if fullAfter-fullBefore != 1 || unchangedAfter != unchangedBefore {
		t.Errorf("registration counters moved full by %d and unchanged by %d, want 1 and 0: the admission already counted its clear",
			fullAfter-fullBefore, unchangedAfter-unchangedBefore)
	}
	if _, err := r.client.JS().StreamInfo("KV_" + bus.KnownSessionBucket); !errors.Is(err, nats.ErrStreamNotFound) {
		t.Errorf("known bucket after the registration = %v, want it still missing", err)
	}
}
=======

func TestAnUnchangedRegistrationWhoseEntryWriteIsSentAgainCountsOnce(t *testing.T) {
	t.Parallel()
	r := newCounterTermRig(t, true)
	const id = "ses_counter_sent_again"
	topics := []string{"notifications.team.counter"}
	r.request(t, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(id, "counter", topics...))
	w := startCounterWindow(t, r)
	var dropped atomic.Bool
	r.sessionWrites.beforeSend = func(kind, key string) error {
		if kind == "Update" && key == id && dropped.CompareAndSwap(false, true) {
			return jetstream.ErrNoStreamResponse
		}
		return nil
	}
	answer := counterRegister(t, r, id, topics)
	if answer.Code != http.StatusOK {
		t.Fatalf("registration = %d %.400s, want 200", answer.Code, answer.Body.String())
	}
	outcomes := w.outcomes(t)
	if !dropped.Load() || w.sent(0) != 2 || outcomes[0]["failed"] != 1 || outcomes[0]["answered"] != 1 {
		t.Fatalf("the unchanged registration's entry write must draw no response from stream once and be stored when sent again: dropped %v, sends %d, entry outcomes %v", dropped.Load(), w.sent(0), outcomes[0])
	}
	w.require(t, map[string]int64{`Registrations{path="unchanged"}`: 1})
}

func TestARegistrationWhosePrincipalClearLosesItsBucketCountsOnce(t *testing.T) {
	t.Parallel()
	r := newCounterTermRig(t, true)
	const id = "ses_counter_clear_bucket_lost"
	topics := []string{"notifications.team.counter"}
	r.request(t, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(id, "counter", topics...))
	counterOtherPrincipal(t, r, id)
	fullBefore, unchangedBefore := registrationsOn(t, r.met)
	var deleted atomic.Bool
	r.knownWrites.beforeSend = func(kind, key string) error {
		if kind != "Update" || key != id || !deleted.CompareAndSwap(false, true) {
			return nil
		}
		if err := r.client.JS().DeleteKeyValue(bus.KnownSessionBucket); err != nil {
			t.Errorf("delete the known bucket during the principal clear: %v", err)
			return err
		}
		return errors.New("the known bucket was deleted before the principal clear")
	}
	answer := counterRegister(t, r, id, topics)
	if answer.Code != http.StatusOK {
		t.Fatalf("registration = %d %.400s, want 200 over the missing optional bucket", answer.Code, answer.Body.String())
	}
	var body listenerwire.SubscribeResponse
	if err := json.Unmarshal(answer.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if !deleted.Load() || !slices.Contains(body.Warnings, knownBucketNotOpenWarning) {
		t.Fatalf("registration did not reach the deleted-bucket exception: deleted %t, warnings %v", deleted.Load(), body.Warnings)
	}
	fullAfter, unchangedAfter := registrationsOn(t, r.met)
	if fullAfter-fullBefore != 1 || unchangedAfter != unchangedBefore {
		t.Errorf("registration counters moved full by %d and unchanged by %d, want 1 and 0: the admission already counted its clear",
			fullAfter-fullBefore, unchangedAfter-unchangedBefore)
	}
	if _, err := r.client.JS().StreamInfo("KV_" + bus.KnownSessionBucket); !errors.Is(err, nats.ErrStreamNotFound) {
		t.Errorf("known bucket after the registration = %v, want it still missing", err)
	}
}
>>>>>>> theirs
