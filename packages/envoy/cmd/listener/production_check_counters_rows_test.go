package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/agenttoken"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvchunk/kvchunktest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// growCounterRecords grows both records by the union of several registrations, not by sending
// a request larger than the route accepts. The wildcard keeps the consumer's filter small.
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

func runRegistrationCounterRows(t *testing.T) {
	for _, path := range []string{"first full", "unchanged", "merged topics", "admission clears", "clear refused after chunks", "clear answer lost", "unchanged compare-and-swap loses", "unchanged fence fails last"} {
		t.Run(path, func(t *testing.T) {
			r := newCounterTermRig(t, true)
			const id = "ses_counter"
			topics := []string{"notifications.team.counter"}
			if path == "merged topics" || path == "clear refused after chunks" {
				topics = growCounterRecords(t, r, id)
			} else if path != "first full" {
				r.request(t, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(id, "counter", topics...))
			}
			clear := path == "merged topics" || path == "admission clears" || path == "clear refused after chunks" || path == "clear answer lost"
			if clear {
				counterOtherPrincipal(t, r, id)
			}
			if path == "merged topics" {
				r.stamp.Advance(store.InterestRefreshAge + time.Millisecond)
			}
			w := startCounterWindow(t, r)
			if path == "clear refused after chunks" {
				var once sync.Once
				r.knownWrites.beforeUpdate = func(key string) {
					if key == id {
						once.Do(func() {
							if err := putStoredAgain(r.knownRows, id); err != nil {
								t.Errorf("move the known record under the clear: %v", err)
								return
							}
							w.outside[2]++
						})
					}
				}
			}
			if path == "clear answer lost" {
				r.knownWrites.answer = func(write observedBucketWrite) error {
					if write.key == id {
						return nats.ErrTimeout
					}
					return nil
				}
			}
			if path == "unchanged compare-and-swap loses" {
				var once sync.Once
				r.sessionWrites.beforeUpdate = func(key string) {
					if key == id {
						once.Do(func() {
							if err := putStoredAgain(r.sessions, id); err != nil {
								t.Errorf("move the entry under the unchanged compare-and-swap: %v", err)
								return
							}
							w.outside[0]++
						})
					}
				}
			}
			if path == "unchanged fence fails last" {
				var once sync.Once
				r.sessionWrites.after = func(write observedBucketWrite) {
					if write.key == id {
						once.Do(func() {
							if err := putStoredAgain(r.knownRows, id); err != nil {
								t.Errorf("move the known record after the entry write: %v", err)
								return
							}
							w.outside[2]++
						})
					}
				}
			}
			answer := counterRegister(t, r, id, topics)
			wantStatus := http.StatusOK
			if path == "clear refused after chunks" || path == "clear answer lost" || path == "unchanged fence fails last" {
				wantStatus = http.StatusServiceUnavailable
			}
			if answer.Code != wantStatus {
				t.Errorf("registration = %d %.400s, want %d", answer.Code, answer.Body.String(), wantStatus)
			}
			full, unchanged := int64(1), int64(0)
			if path == "unchanged" {
				full, unchanged = 0, 1
			}
			if strings.HasPrefix(path, "unchanged ") {
				unchanged = 1
			}
			w.require(t, fullCounterWants(w, full, unchanged))
			outcomes := w.outcomes(t)
			if path == "first full" {
				if sent, answered := w.sent(0), outcomes[0]["answered"]; sent != 2 || answered != 2 {
					t.Errorf("first full registration sent %d session writes, %d answered; want two answered writes, to reserve and then settle the session", sent, answered)
				}
			}
			if path == "clear refused after chunks" {
				if outcomes[2]["refused"] != 1 || w.sent(2) <= 1 {
					t.Errorf("clear outcomes = %v, sends %d; want chunks, a refused head and chunk cleanup", outcomes[2], w.sent(2))
				}
				if w.sent(0, 1) != 0 {
					t.Errorf("refused admission sent %d session/interest writes before the decision, want 0", w.sent(0, 1))
				}
			}
			if path == "clear answer lost" && outcomes[2]["lost"] != 1 {
				t.Errorf("clear lost outcomes = %v, want exactly one committed clear with its answer lost", outcomes[2])
			}
			if path == "unchanged compare-and-swap loses" && outcomes[0]["refused"] != 1 {
				t.Errorf("entry outcomes = %v, want one refused unchanged compare-and-swap", outcomes[0])
			}
			if path == "merged topics" {
				if w.sent(1) <= 1 || w.sent(2) <= 1 || w.sent(1) == w.sent(2) {
					t.Errorf("merged writes interests=%d known=%d; want distinct multi-message totals so swapping the bucket labels fails", w.sent(1), w.sent(2))
				}
			}
		})
	}
}

func counterRecordWants(term string, w *counterWindow) map[string]int64 {
	return map[string]int64{`RecordWrites{term="` + term + `"}`: w.sent(1, 2)}
}

func counterClaim(t *testing.T, r *termWeightRig, id, role string) {
	t.Helper()
	r.request(t, http.MethodPost, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, id, role))
}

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
		{name: "GET interests", term: "interest_admin_delete"},
		{name: "unsubscribe all chunked", term: "unsubscribe"},
		{name: "unsubscribe empties chunked row", term: "unsubscribe"},
		{name: "takeover empties former row", term: "role_claim"},
		{name: "rollback empties claimant row", term: "role_claim"},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newCounterTermRig(t, false)
			const id, role = "ses_counter", "legion-counter-controller"
			topics := growCounterRecords(t, r, id)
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
	t.Run("checked edge unsubscribe", runCheckedUnsubscribeCounterRow)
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
					// The absent interest follows no topics. Make the known record agree, so a
					// fresh record skips its write and only the old-record rows refresh it.
					recordFollowedTopics(testwait.Context(t), r.deps, id, nil, logging.NewWithWriter("test", io.Discard))
					if state == "absent" {
						if err := r.interests.Purge(id); err != nil {
							t.Fatal(err)
						}
						// A purge is itself a marker. Delete the subject's messages at the stream
						// so the leader genuinely finds no message for this key.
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

func counterBind(t *testing.T, r *termWeightRig, id string, caller agenttoken.Caller) uint64 {
	t.Helper()
	ctx := context.WithValue(testwait.Context(t), edgeHoldKey{}, edgeHold{token: caller})
	req := httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", nil).WithContext(ctx)
	revision, refusal, err := r.deps.bindEdgeRegistration(ctx, req, id, "test-machine", "counter-registration")
	if err != nil || refusal != nil || revision == 0 {
		t.Fatalf("bind %s: revision %d, refusal %v, error %v; want a new binding", id, revision, refusal, err)
	}
	return revision
}

func counterEdgeWrite(t *testing.T, r *termWeightRig, kind string, socket bool) func() {
	t.Helper()
	const id = "ses_counter_binding"
	ctx := testwait.Context(t)
	caller := agenttoken.Caller{TokenID: "counter-token", Owner: "counter-person", Projects: []string{"COUNTER"}, AskedAt: r.start}
	if kind == "binding_create" {
		return func() {
			revision := counterBind(t, r, id, caller)
			entry, found, err := r.deps.sessions.StoredByWriter(ctx, id)
			if !found || err != nil || !entry.EdgePlaceholder() || !entry.BoundTo(caller.TokenID) {
				t.Fatalf("binding at %d stored %+v, found %t, error %v; want this token's placeholder", revision, entry, found, err)
			}
		}
	}
	revision := counterBind(t, r, id, caller)
	if kind == "binding_release" {
		return func() {
			r.deps.releaseEdgeBinding(ctx, id, revision, true)
			if entry, found, err := r.deps.sessions.StoredByWriter(ctx, id); err != nil || found {
				t.Fatalf("after releasing the placeholder: entry %+v, found %t, error %v; want no record", entry, found, err)
			}
		}
	}
	entry := session.SessionEntry{
		MachineID: "test-machine", Delivery: session.DeliveryConsumer, Edge: edgeBindingOf(caller), Projects: caller.Projects,
	}
	if _, _, err := r.deps.sessions.PutWithin(ctx, id, entry, nil); err != nil {
		t.Fatalf("settle %s: %v", id, err)
	}
	caller.AskedAt = caller.AskedAt.Add(time.Second)
	caller.Projects = []string{"RECHECKED"}
	sockets := &relaySockets{sessions: r.deps.sessions, bindingRecheckSent: sentSeries(r.counters.EdgeSessionWrites, "kind", "binding_recheck")}
	return func() {
		if socket {
			if err := sockets.checkBinding(ctx, id, caller, true); err != nil {
				t.Fatalf("socket recheck of %s: %v", id, err)
			}
		} else {
			req := httptest.NewRequest(http.MethodGet, "/v1/sessions/"+id+"/edge-check", nil).
				WithContext(context.WithValue(ctx, edgeHoldKey{}, edgeHold{token: caller}))
			answer := httptest.NewRecorder()
			r.routes.ServeHTTP(answer, req)
			if answer.Code != http.StatusNoContent {
				t.Fatalf("edge check of %s: status %d, body %s; want 204", id, answer.Code, answer.Body.String())
			}
		}
		got, found, err := r.deps.sessions.StoredByWriter(ctx, id)
		if err != nil || !found || !got.BoundTo(caller.TokenID) || got.Edge.CheckedAt() != caller.AskedAt.UnixMilli() || !slices.Equal(got.Projects, caller.Projects) {
			t.Fatalf("rechecked record %+v, found %t, error %v; want the new Dispatch answer", got, found, err)
		}
	}
}

func runEdgeCounterRows(t *testing.T) {
	for _, row := range []struct {
		name, kind    string
		socket, retry bool
	}{
		{name: "bind placeholder", kind: "binding_create"},
		{name: "release refused registration", kind: "binding_release"},
		{name: "HTTP recheck", kind: "binding_recheck"},
		{name: "socket recheck", kind: "binding_recheck", socket: true},
		{name: "recheck loses first compare-and-swap", kind: "binding_recheck", retry: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newCounterTermRig(t, false)
			run := counterEdgeWrite(t, r, row.kind, row.socket)
			w := startCounterWindow(t, r)
			want := int64(1)
			if row.retry {
				want = 2
				var once sync.Once
				r.sessionWrites.beforeUpdate = func(key string) {
					once.Do(func() {
						if err := putStoredAgain(r.sessions, key); err != nil {
							t.Errorf("move the entry under the recheck: %v", err)
							return
						}
						w.outside[0]++
					})
				}
			}
			run()
			if got := w.sent(0); got != want {
				t.Errorf("session write sends = %d, want %d", got, want)
			}
			if row.retry && r.sessionWrites.conflicts.Load() != 1 {
				t.Error("the racing write did not refuse the first recheck")
			}
			w.require(t, map[string]int64{`EdgeSessionWrites{kind="` + row.kind + `"}`: want})
			if row.kind == "binding_recheck" {
				unchanged := startCounterWindow(t, r)
				run()
				if got := unchanged.sent(0, 1, 2); got != 0 {
					t.Errorf("rechecking the same Dispatch answer sent %d writes, want 0", got)
				}
				unchanged.require(t, nil)
			}
		})
	}
}

func runCheckedUnsubscribeCounterRow(t *testing.T) {
	t.Helper()
	r := newTermWeightRig(t, false, false)
	const id = "ses_checked_unsubscribe"
	ctx := testwait.Context(t)
	caller := agenttoken.Caller{TokenID: "counter-token", Owner: "counter-person", Projects: []string{"COUNTER"}, AskedAt: r.start}
	counterBind(t, r, id, caller)
	entry := session.SessionEntry{
		MachineID: "test-machine", Delivery: session.DeliveryConsumer, Edge: edgeBindingOf(caller), Projects: caller.Projects,
	}
	if _, _, err := r.deps.sessions.PutWithin(ctx, id, entry, nil); err != nil {
		t.Fatalf("settle %s: %v", id, err)
	}
	if _, err := r.deps.registry.Upsert(store.Interest{SessionID: id, MachineID: "test-machine"}, []string{"notifications.dispatch.issue.COUNTER.COUNTER-1.>"}); err != nil {
		t.Fatalf("store %s's topics: %v", id, err)
	}
	req := httptest.NewRequest(http.MethodPost, "/v1/interests/unsubscribe", strings.NewReader(`{"session_id":"ses_checked_unsubscribe"}`)).
		WithContext(context.WithValue(ctx, edgeHoldKey{}, edgeHold{token: caller}))
	before := heartbeatCounterSamples(t, r.met)
	writesBefore := r.writes.snapshot(t)
	answer := httptest.NewRecorder()
	r.routes.ServeHTTP(answer, req)
	if answer.Code != http.StatusOK {
		t.Fatalf("checked unsubscribe: status %d, body %s; want 200", answer.Code, answer.Body.String())
	}
	if _, err := r.interests.Get(id); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("checked unsubscribe left the interest record: %v", err)
	}
	// The checked head uses a direct publish, not the instrumented JetStream Update
	// method. Observe the bucket subject itself so the head and the delete both count.
	writes := termWriteDifference(r.writes.snapshot(t), writesBefore)
	if writes[0] != 0 || writes[1] != 2 {
		t.Errorf("checked unsubscribe sent %v (sessions, interests, known), want no session write and an interest put and delete", writes)
	}
	want := map[string]int64{`RecordWrites{term="unsubscribe"}`: writes[1] + writes[2]}
	for series, after := range heartbeatCounterSamples(t, r.met) {
		if got := after - before[series]; got != want[series] {
			t.Errorf("%s moved by %d, want %d sends", series, got, want[series])
		}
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
	for _, path := range []string{"unchanged heartbeat", "role claim", "clean stop", "edge binding create", "session reap", "consumer repair", "full registration"} {
		t.Run(path, func(t *testing.T) {
			r := newCounterTermRig(t, path == "unchanged heartbeat")
			const id = "ses_counter"
			if path != "full registration" && path != "edge binding create" {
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
			case "edge binding create":
				counterEdgeWrite(t, r, "binding_create", false)()
			case "session reap":
				r.stamp.Advance(time.Minute)
				if err := r.harness.sessions.Put(id, session.SessionEntry{MachineID: "test-machine"}); err != nil {
					t.Fatal(err)
				}
				_, gone := r.harness.sessions.Windows()
				r.stamp.Advance(gone + time.Millisecond)
				// The setup heartbeat has its own term, outside this measurement.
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
				"clean stop": `RecordWrites{term="clean_stop"}`, "edge binding create": `EdgeSessionWrites{kind="binding_create"}`,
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

func counterAdminDelete(t *testing.T, r *termWeightRig, id string) {
	t.Helper()
	answer := httptest.NewRecorder()
	r.routes.ServeHTTP(answer, httptest.NewRequest(http.MethodDelete, "/v1/interests/"+id, nil))
	if answer.Code != http.StatusNoContent {
		t.Fatalf("administrative interest delete = %d %s, want 204", answer.Code, answer.Body.String())
	}
}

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
