package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/listenerwire"
)

type toldRoleSender struct {
	during func(rolesend.Request)

	mu    sync.Mutex
	next  []rolesend.Answer
	asked []rolesend.Request
}

func (s *toldRoleSender) Send(_ context.Context, request rolesend.Request) rolesend.Answer {
	if s.during != nil {
		s.during(request)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asked = append(s.asked, request)
	if len(s.next) == 0 {
		return rolesend.Answer{Outcome: rolesend.Refused, Reason: "the_test_told_no_answer"}
	}
	answer := s.next[0]
	s.next = s.next[1:]
	if answer.Holder != "" && answer.HolderEpoch == 0 {
		answer.HolderEpoch = 1
	}
	if answer.EventID == "" && (answer.Outcome == rolesend.Delivered || answer.Outcome == rolesend.Stored) {
		answer.EventID = request.Envelope.EventID
	}
	return answer
}

func (s *toldRoleSender) tell(answers ...rolesend.Answer) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.next, s.asked = answers, nil
}

func (s *toldRoleSender) requests() []rolesend.Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.asked)
}

type holderReads struct {
	url string

	mu     sync.Mutex
	answer http.HandlerFunc
	epoch  uint64
}

func newHolderReads(t *testing.T) *holderReads {
	t.Helper()
	reads := &holderReads{answer: nobodyHolds, epoch: 1}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("%s %s reached the listener, want no message to a role sent through it", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		reads.mu.Lock()
		answer := reads.answer
		reads.mu.Unlock()
		answer(w, r)
	}))
	testcleanup.Add(t, server.Close)
	reads.url = server.URL
	return reads
}

func (r *holderReads) set(answer http.HandlerFunc) { r.setAt(answer, 1) }

func (r *holderReads) setAt(answer http.HandlerFunc, epoch uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.answer, r.epoch = answer, epoch
}

func (r *holderReads) Holder(ctx context.Context, role string) (held envoy.RoleHolder, err error) {
	r.mu.Lock()
	answer, epoch := r.answer, r.epoch
	r.mu.Unlock()
	unread := errors.Join(envoy.ErrUnavailable, envoy.ErrUnreachable)
	defer func() {
		if recover() != nil {
			held, err = envoy.RoleHolder{}, unread
		}
	}()
	response := httptest.NewRecorder()
	answer(response, httptest.NewRequestWithContext(ctx, http.MethodGet, "/v1/roles/"+role, nil))
	switch response.Code {
	case http.StatusOK:
	case http.StatusNotFound:
		return envoy.RoleHolder{}, envoy.ErrNoRoleHolder
	default:
		return envoy.RoleHolder{}, unread
	}
	var read listenerwire.RoleHolder
	if err := json.Unmarshal(response.Body.Bytes(), &read); err != nil {
		return envoy.RoleHolder{}, err
	}
	return envoy.RoleHolder{SessionID: read.Holder, State: string(read.HolderState), LastSeen: *read.LastSeen, Epoch: epoch}, nil
}

func (r *holderReads) Holders(context.Context) ([]envoy.HeldRole, error) { return nil, nil }

func nobodyHolds(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusNotFound)
	_, _ = w.Write([]byte(`{"error":"no holder for role ` + servedRole + `","reason":"unclaimed"}`))
}

func readFails(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusInternalServerError)
	_, _ = w.Write([]byte(`{"error":"the role store does not answer"}`))
}

func readGetsNoAnswer(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }

type roleSendRig struct {
	handler  http.Handler
	database *store.Store
	served   *server
	server   *server
	issue    string
	reads    *holderReads
	sender   *toldRoleSender
	older    []string
}

func newRoleSendRig(t *testing.T, options ...func(*testServerOptions)) *roleSendRig {
	t.Helper()
	rig := &roleSendRig{reads: newHolderReads(t), sender: &toldRoleSender{}}
	input := testServerOptions{envoyURL: rig.reads.url, envoyTimeout: pastAnyRun, roleSender: rig.sender, roleHolders: rig.reads}
	for _, option := range options {
		option(&input)
	}
	var deps Deps
	rig.handler, rig.database, deps, rig.served = newRegisteredTestServer(t, input)
	t.Cleanup(func() { storetest.RequireEpochOfEachRoleSession(t, rig.database, rig.older...) })
	rig.server = directServer(deps)
	rig.issue = createInteractionIssue(t, rig.handler, "TEST", "A message for a role", "before").Key
	return rig
}

func (rig *roleSendRig) seed(t *testing.T, kind string) listenerwire.DispatchPost {
	t.Helper()
	return seedKeptAttempt(t, rig.server, rig.database, rig.issue, kind, "role:"+servedRole).post
}

func (rig *roleSendRig) create(t *testing.T, kind string) listenerwire.DispatchPost {
	t.Helper()
	relayBesideServing(t, rig.handler)
	path, body := "/comments", map[string]any{
		"body": "For the role.", "mentions": []map[string]any{{"target": "role:" + servedRole}},
	}
	if kind == listenerwire.DispatchPostMessage {
		path, body = "/messages", map[string]any{"body": "For the role.", "target": "role:" + servedRole, "delivery": "steer"}
	}
	response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+rig.issue+path, body, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("write the %s: status=%d body=%s", kind, response.Code, response.Body.String())
	}
	created := decodeBody[struct {
		ID string `json:"id"`
	}](t, response)
	awaitIntentsSettled(t, rig.database, created.ID)
	return listenerwire.DispatchPost{Kind: kind, ID: created.ID}
}

func (rig *roleSendRig) retry(t *testing.T, post listenerwire.DispatchPost) {
	t.Helper()
	path, body := "/api/v1/comments/", map[string]any{"target": "role:" + servedRole, "delivery": "steer"}
	if post.Kind == listenerwire.DispatchPostMessage {
		path, body = "/api/v1/messages/", map[string]any{"delivery": "steer"}
	}
	response := dispatchRequest(t, rig.handler, http.MethodPost, path+post.ID+"/deliveries", body, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("retry the %s: status=%d body=%s", post.Kind, response.Code, response.Body.String())
	}
	awaitIntentsSettled(t, rig.database, post.ID)
}

func requireKeys(t *testing.T, requests []rolesend.Request, post listenerwire.DispatchPost, keys ...string) {
	t.Helper()
	if len(requests) != len(keys) {
		t.Fatalf("the relay made %d sends, want %d: %+v", len(requests), len(keys), requests)
	}
	for index, request := range requests {
		envelope, key := request.Envelope, keys[index]
		if envelope.DedupeKey != key || request.PublicationID != key {
			t.Errorf("try %d went under the key %q and the id %q, want %q for both", index+1, envelope.DedupeKey, request.PublicationID, key)
		}
		if envelope.Source != "dispatch" || envelope.Role != "" || envelope.MentionDedupeKeys != nil ||
			envelope.SourceEventID != "dispatch-post:"+post.Kind+":"+post.ID || envelope.Topic != "notifications.role."+servedRole ||
			request.Role != servedRole || request.ConnectedOnly || !slices.Equal(request.Projects, []string{"TEST"}) {
			t.Errorf("try %d was %+v, want the post %+v to the role %s alone", index+1, request, post, servedRole)
		}
		if kind := bus.ClassifyKeptCopy(envelope); kind != bus.KeptCopyDispatchDelivery {
			t.Errorf("a copy of try %d that is kept is of kind %d, want %d: its end is told to Dispatch by that kind", index+1, kind, bus.KeptCopyDispatchDelivery)
		}
	}
	if first := requests[0].Envelope.EventID; first == "" || first == requests[1].Envelope.EventID {
		t.Errorf("both tries carried the event id %q, want one of its own for each", first)
	}
}

func TestASendWithACheckOfItsOwnDoesNotTakeTheRoleService(t *testing.T) {
	t.Parallel()
	f := newTaskSettlementFixture(t, joinedTask(), reviewOfJoin("owed"))
	joiner := f.reportJoin(t, f.take(t, "join", f.team), taskWorkflowHead, taskWorkflowHead)
	owed, reviewer := f.take(t, "owed", f.team), f.worker(t, "session-reviewer")
	binding := f.confirmAt(t, owed, reviewer, taskWorkflowHead)
	f.publishAt(t, taskWorkflowHead, nil, failedBuild())
	f.confirmAt(t, f.workflow(t).CIFailures[0].Fix, joiner, taskWorkflowHead)
	f.reportReview(t, owed, binding, reviewer, "fail")
	var finding string
	if err := f.database.Pool.QueryRow(t.Context(), `select dedupe_id from delivery_intents where starts_with(dedupe_id, $1)`,
		taskFixFindingIntentPrefix).Scan(&finding); err != nil {
		t.Fatalf("read the finding that the failed review owes the active fix: %v", err)
	}

	listener := newReadAsBeforeListener(t, map[string]readAsBeforeSession{
		joiner.Token: {title: "joiner", capabilities: []string{"steer"}},
	}, map[string]string{servedRole: joiner.Token})
	listened, roles := newListenerLog(t, listener.url), &toldRoleSender{}
	deps := f.served.deps
	deps.Envoy = envoy.New(listened.url, envoy.WithTimeout(pastAnyRun), envoy.WithAccountTokenFile(testEnvoyAccountTokenFile(t, listened.url)))
	deps.RoleSender = roles
	relay := directServer(deps)
	for _, row := range []struct {
		name, target, addressee, state string
		sends                          int
	}{
		{"a finding addressed to a role", "role:" + servedRole, servedRole, model.IntentRefused, 0},
		{"the check passes", "role:" + servedRole, joiner.Token, model.IntentSent, 1},
		{"the role lookup finds no holder", "role:unheld", joiner.Token, model.IntentFailed, 0},
		{"a finding addressed to a session", "session:" + joiner.Token, joiner.Token, model.IntentSent, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			before := len(listened.sendsOf("For the role."))
			post := seedKeptAttempt(t, relay, f.database, f.issue.Key, listenerwire.DispatchPostMessage, row.target).post
			if _, err := f.database.Pool.Exec(t.Context(), `update delivery_intents set dedupe_id = $2, addressee = $3 where post_id = $1`,
				post.ID, finding, row.addressee); err != nil {
				t.Fatalf("make the message for %s the finding: %v", row.target, err)
			}
			requireRelayed(t, relay, post.ID)
			if intent := intentOfPost(t, f.database, post.ID); intent.State != row.state {
				t.Errorf("the finding for %s ended %s (%s), want %s", row.target, intent.State, deref(intent.LastError), row.state)
			}
			if asked, sends := roles.requests(), len(listened.sendsOf("For the role."))-before; len(asked) != 0 || sends != row.sends {
				t.Errorf("the role service was asked %+v and the listener took %d sends, want no ask and %d sends",
					asked, sends, row.sends)
			}
		})
	}
}

func TestEachTryOfAPostGoesUnderTheKeyOfItsIntent(t *testing.T) {
	t.Parallel()
	const first, second = "s-role-first", "s-role-second"
	unavailable := rolesend.Answer{Outcome: rolesend.Unavailable}
	delivered := rolesend.Answer{Outcome: rolesend.Delivered, Holder: first}
	kinds := []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage}
	t.Run("tries of the relay", func(t *testing.T) {
		t.Parallel()
		rig := newRoleSendRig(t)
		for _, kind := range kinds {
			for _, row := range []struct {
				name                  string
				firstRead, secondRead http.HandlerFunc
				crash                 bool
			}{
				{"held", holds(first, "steer"), holds(first, "steer"), false},
				{"not held", nobodyHolds, nobodyHolds, false},
				{"held only at the second try", nobodyHolds, holds(first, "steer"), false},
				{"held by another session at the second try", holds(first, "steer"), holds(second, "steer"), false},
				{"after a crash between the send and its record", holds(first, "steer"), holds(first, "steer"), true},
			} {
				t.Run(kind+", "+row.name, func(t *testing.T) {
					post := rig.seed(t, kind)
					rig.reads.set(row.firstRead)
					if row.crash {
						rig.sender.tell(delivered, delivered)
						ctx, die := context.WithCancel(t.Context())
						_, err := rig.server.relayIntent(ctx, intentOfPost(t, rig.database, post.ID), nil, model.Fence{OnAnswered: die})
						if err == nil {
							t.Fatal("the relay recorded an answer after its process was gone")
						}
					} else {
						rig.sender.tell(unavailable, delivered)
						requireRelayed(t, rig.server, post.ID)
					}
					if state := attemptOfPost(t, rig.database, post, 1).state; state != model.DeliveryStatePending {
						t.Fatalf("after its first try the attempt is %s, want it pending", state)
					}
					rig.reads.set(row.secondRead)
					requireRelayed(t, rig.server, post.ID)
					requireKeys(t, rig.sender.requests(), post, "publish.kept-"+post.ID, "publish.kept-"+post.ID)
					if state := attemptOfPost(t, rig.database, post, 1).state; state != model.DeliveryStateSent {
						t.Errorf("after its second try the attempt is %s, want it sent", state)
					}
				})
			}
		}
	})
	t.Run("a Retry", func(t *testing.T) {
		t.Parallel()
		rig := newRoleSendRig(t)
		for _, kind := range kinds {
			t.Run(kind, func(t *testing.T) {
				rig.sender.tell(rolesend.Answer{Outcome: rolesend.Refused, Reason: "unclaimed"}, delivered)
				post := rig.create(t, kind)
				rig.retry(t, post)
				intents := intentsOf(t, rig.database, post.ID)
				if len(intents) != 2 {
					t.Fatalf("the post holds %+v, want both attempts' intents", intents)
				}
				firstKey, retryKey := intents[0].DedupeID, intents[0].DedupeID
				if kind == listenerwire.DispatchPostComment {
					firstKey = post.ID + ":role:" + servedRole + ":steer"
					retryKey = firstKey + ":2"
				}
				if intents[0].DedupeID != firstKey || intents[1].DedupeID != retryKey {
					t.Errorf("the intents keep %q and %q, want %q and %q", intents[0].DedupeID, intents[1].DedupeID, firstKey, retryKey)
				}
				keys := []string{"publish." + firstKey, "publish." + retryKey}
				asked := rig.sender.requests()
				if kind == listenerwire.DispatchPostMessage {
					if want := envoybus.KeptAttemptMsgID(keys[1], servedRole, 2); asked[len(asked)-1].PublicationID != want {
						t.Errorf("the Retry after the refusal went under the id %q, want one of its own, %q", asked[len(asked)-1].PublicationID, want)
					}
					asked[len(asked)-1].PublicationID = keys[1]
				}
				requireKeys(t, asked, post, keys...)
			})
		}
	})
}

func TestAnAttemptOfALaterReleaseIsNotSentToTheRoleService(t *testing.T) {
	t.Parallel()
	rig := newRoleSendRig(t)
	for name, age := range map[string]string{"due": "0 hours", "past its limit": "73 hours"} {
		t.Run(name, func(t *testing.T) {
			post := rig.seed(t, listenerwire.DispatchPostMessage)
			rig.reads.set(holds("s-role-holder", "steer"))
			rig.sender.tell()
			if _, err := rig.database.Pool.Exec(t.Context(), `update delivery_intents set created_at = now() - $2::interval where post_id = $1`, post.ID, age); err != nil {
				t.Fatalf("age the message's intent: %v", err)
			}
			laterReleaseTakesTheAttempt(t, rig.database, post.ID)
			own, err := readDeliveryIntents(t.Context(), rig.database.Pool, `post_id = $1::uuid and post_kind = 'message'`, post.ID)
			if err != nil || len(own) != 1 {
				t.Fatalf("the message's own intents are %+v (%v), want one", own, err)
			}
			if outcome, err := rig.server.relayIntent(t.Context(), own[0], nil, model.Fence{}); err != nil || !outcome.LeftToLaterRelease {
				t.Errorf("the relay answered %+v (%v), want the attempt left to the later release", outcome, err)
			}
			if requests := rig.sender.requests(); len(requests) != 0 {
				t.Errorf("the role service was asked %+v, want nothing", requests)
			}
			if state := attemptOfPost(t, rig.database, post, 1).state; state != model.DeliveryStatePending {
				t.Errorf("the attempt is %s, want it pending", state)
			}
			if comments := undeliveredComments(t, rig.database); len(comments) != 0 {
				t.Errorf("the relay left the undelivered comments %q, want none", comments)
			}
		})
	}
	for _, tried := range []bool{false, true} {
		name := "taken immediately before the first send"
		if tried {
			name = "taken immediately before a later send"
		}
		t.Run(name, func(t *testing.T) {
			stamp := storetest.NewStatementGate()
			rig := newRoleSendRig(t, func(input *testServerOptions) { input.tracer = stamp })
			post := rig.seed(t, listenerwire.DispatchPostMessage)
			if tried {
				if _, err := rig.database.Pool.Exec(t.Context(),
					`update delivery_intents set first_tried_at = created_at where post_id = $1`, post.ID); err != nil {
					t.Fatalf("record the earlier try: %v", err)
				}
			}
			intent := intentOfPost(t, rig.database, post.ID)
			var taken bool
			stamp.Arm(stampsAFirstTry, func(context.Context, *pgx.Conn) {
				taken = true
				laterReleaseTakesTheAttempt(t, rig.database, post.ID)
			})
			if outcome, err := rig.server.relayIntent(t.Context(), intent, nil, model.Fence{}); err != nil || outcome != (model.IntentOutcome{LeftToLaterRelease: true}) {
				t.Errorf("the relay answered %+v (%v), want the attempt left to the later release", outcome, err)
			}
			if !taken {
				t.Error("the relay did not recheck ownership before the send")
			}
			if requests := rig.sender.requests(); len(requests) != 0 {
				t.Errorf("the role service took %d requests, want none", len(requests))
			}
			for _, held := range intentsOf(t, rig.database, post.ID) {
				if held.PostKind == model.IntentPostMessage && tried {
					if held.FirstTriedAt == nil || !held.FirstTriedAt.Equal(*intent.FirstTriedAt) {
						t.Errorf("the taken intent's first try is %v, want the earlier %v", held.FirstTriedAt, intent.FirstTriedAt)
					}
				} else if held.FirstTriedAt != nil {
					t.Errorf("the %s intent has first try %v, want none", held.PostKind, held.FirstTriedAt)
				}
			}
		})
	}
}

const (
	unconfirmedSend = "Envoy did not confirm that it took the message for the role; the message may already have been delivered."
	unreadSend      = "Envoy stored the message for the role, and no session confirmed in time that it read it; the message may already have been delivered."
)

func TestTheRelayRecordsWhatTheRoleServiceAnswered(t *testing.T) {
	t.Parallel()
	const holder, other = "s-role-holder", "s-role-other"
	refused := func(reason string) rolesend.Answer { return rolesend.Answer{Outcome: rolesend.Refused, Reason: reason} }
	unavailable := func(reason string) rolesend.Answer {
		return rolesend.Answer{Outcome: rolesend.Unavailable, Reason: reason}
	}
	ended := func(reason string) rolesend.Answer {
		return rolesend.Answer{Outcome: rolesend.EndedByEnvoy, Reason: reason}
	}
	held := holds(holder, "steer")
	t.Run("the answer", func(t *testing.T) {
		t.Parallel()
		rig := newRoleSendRig(t)
		for _, kind := range []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage} {
			for _, row := range []struct {
				name    string
				read    http.HandlerFunc
				answers []rolesend.Answer
				want    recordedAttempt
				waits   string
			}{
				{"delivered, to a holder that it names", held,
					[]rolesend.Answer{{Outcome: rolesend.Delivered, EventID: "stored-first", Holder: other}},
					recordedAttempt{state: "sent", session: other, envelope: "stored-first"}, ""},
				{"delivered, with no holder named", held,
					[]rolesend.Answer{{Outcome: rolesend.Delivered, EventID: "stored-first"}},
					recordedAttempt{state: "sent", session: holder, envelope: "stored-first"}, ""},
				{"stored, after a holder was recorded", held,
					[]rolesend.Answer{unavailable(""), {Outcome: rolesend.Stored, EventID: "stored-first"}},
					recordedAttempt{state: "queued", envelope: "stored-first"}, ""},
				{"stored, for a role that nobody holds", nobodyHolds,
					[]rolesend.Answer{{Outcome: rolesend.Stored, EventID: "stored-first"}},
					recordedAttempt{state: "queued", envelope: "stored-first"}, ""},
				{"delivered, after a read of the holder that answers 500", readFails,
					[]rolesend.Answer{{Outcome: rolesend.Delivered, EventID: "stored-first", Holder: other}},
					recordedAttempt{state: "sent", session: other, envelope: "stored-first"}, ""},
				{"delivered, after a read of the holder that answers nothing", readGetsNoAnswer,
					[]rolesend.Answer{{Outcome: rolesend.Delivered, EventID: "stored-first"}},
					recordedAttempt{state: "sent", envelope: "stored-first"}, ""},
				{"delivered, to a holder that does not advertise the mode", holds(holder, "aside"),
					[]rolesend.Answer{{Outcome: rolesend.Delivered, EventID: "stored-first", Holder: holder}},
					recordedAttempt{state: "sent", session: holder, envelope: "stored-first"}, ""},

				{"refused with unclaimed", held, []rolesend.Answer{refused("unclaimed")},
					recordedAttempt{state: "failed", session: holder, failure: "no session holds this role, and Envoy kept nothing (`unclaimed`)"}, ""},
				{"refused with holder_lapsed", held, []rolesend.Answer{refused("holder_lapsed")},
					recordedAttempt{state: "failed", session: holder, failure: "the session that holds this role does not answer, and Envoy kept nothing (`holder_lapsed`)"}, ""},
				{"refused with sender_mismatch", held, []rolesend.Answer{refused("sender_mismatch")},
					recordedAttempt{state: "failed", session: holder, failure: "it names another sender than Dispatch (`sender_mismatch`)"}, ""},
				{"refused with no_source_session", held, []rolesend.Answer{refused("no_source_session")},
					recordedAttempt{state: "failed", session: holder, failure: "no session took it, and Envoy keeps nothing that names no sender (`no_source_session`)"}, ""},
				{"refused with too_large twice", held, []rolesend.Answer{refused("too_large"), refused("too_large")},
					recordedAttempt{state: "failed", session: holder, failure: "it is too large for Envoy (`too_large`)"}, ""},
				{"refused with key_taken", held, []rolesend.Answer{refused("key_taken")},
					recordedAttempt{state: "failed", session: holder, failure: "Envoy already holds another message under its id (`key_taken`)"}, ""},
				{"refused with a word that nobody knows", held, []rolesend.Answer{refused("a_later_word")},
					recordedAttempt{state: "failed", session: holder, failure: "`a_later_word`"}, ""},
				{"refused with a bare 400", held, []rolesend.Answer{rolesend.StatusAnswer(400)},
					recordedAttempt{state: "failed", session: holder, failure: "Envoy found a fault in Dispatch's request (`bad_request`)"}, ""},
				{"refused with forbidden_mode", held, []rolesend.Answer{refused("forbidden_mode")},
					recordedAttempt{state: "failed", session: holder, failure: "the session that holds this role does not take this kind of message (`forbidden_mode`)"}, ""},

				{"ended as expired", held, []rolesend.Answer{unavailable("maybe_stored"), ended("expired")},
					recordedAttempt{state: "failed", session: holder, failure: unreadSend}, ""},
				{"ended by the recipient", held, []rolesend.Answer{unavailable("maybe_stored"), ended("recipient_refused")},
					recordedAttempt{state: "failed", session: holder, failure: "the session that held the role could not take it (`recipient_refused`)"}, ""},
				{"ended with a word that nobody knows", held, []rolesend.Answer{ended("a_later_word")},
					recordedAttempt{state: "failed", session: holder, failure: unconfirmedSend}, ""},

				{"unavailable", held, []rolesend.Answer{unavailable("")},
					recordedAttempt{state: "pending", session: holder}, "Envoy could not take it"},
				{"a missing right", held, []rolesend.Answer{rolesend.StatusAnswer(403)},
					recordedAttempt{state: "pending", session: holder}, "Envoy could not take it"},
				{"refused with forbidden_caller", held, []rolesend.Answer{refused("forbidden_caller")},
					recordedAttempt{state: "pending", session: holder}, "Envoy did not let Dispatch send to this role (`forbidden_caller`)"},
				{"refused with topic_not_in_project", held, []rolesend.Answer{refused("topic_not_in_project")},
					recordedAttempt{state: "pending", session: holder}, "Envoy did not let Dispatch send to this role's project (`topic_not_in_project`)"},
				{"maybe_stored, then unavailable", held, []rolesend.Answer{unavailable("maybe_stored"), unavailable("")},
					recordedAttempt{state: "pending", session: holder}, unconfirmedSend},
				{"maybe_stored, then a refusal", held, []rolesend.Answer{unavailable("maybe_stored"), refused("key_taken")},
					recordedAttempt{state: "failed", session: holder, failure: unconfirmedSend}, ""},
			} {
				t.Run(kind+", "+row.name, func(t *testing.T) {
					post := rig.seed(t, kind)
					rig.reads.set(row.read)
					rig.sender.tell(row.answers...)
					var delivered []string
					fence := model.Fence{OnDelivered: func(destination string) { delivered = append(delivered, destination) }}
					for range row.answers {
						if _, err := rig.server.relayIntent(t.Context(), intentOfPost(t, rig.database, post.ID), nil, fence); err != nil {
							t.Fatalf("relay the %s: %v", kind, err)
						}
					}
					if told := map[string][]string{"sent": {"role_forward"}, "queued": {"role_kept"}}[row.want.state]; !slices.Equal(delivered, told) {
						t.Errorf("the relay reported deliveries to %q, want %q", delivered, told)
					}
					want := row.want
					if kind == listenerwire.DispatchPostMessage {
						want.resolveError = ""
					}
					if got := attemptOfPost(t, rig.database, post, 1); got != want {
						t.Errorf("the attempt is\n%+v, want\n%+v", got, want)
					}
					if sends := len(rig.sender.requests()); sends != len(row.answers) {
						t.Errorf("the relay made %d sends, want %d", sends, len(row.answers))
					}
					intent := intentOfPost(t, rig.database, post.ID)
					if last := deref(intent.LastError); last != want.failure+row.waits || (intent.State == model.IntentPending) != (want.state == model.DeliveryStatePending) {
						t.Errorf("the intent is %s with the error %q, want the error %q beside an attempt that is %s", intent.State, last, want.failure+row.waits, want.state)
					}
				})
			}
		}
	})

	t.Run("past the hold's deadline", func(t *testing.T) {
		t.Parallel()
		rig := newRoleSendRig(t)
		for _, kind := range []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage} {
			post := rig.seed(t, kind)
			rig.reads.set(held)
			rig.sender.tell(rolesend.Answer{Outcome: rolesend.NotSent})
			if _, err := rig.server.relayIntent(t.Context(), intentOfPost(t, rig.database, post.ID), nil, model.Fence{}); !errors.Is(err, model.ErrFencePassed) {
				t.Errorf("the relay of the %s answered %v, want %v", kind, err, model.ErrFencePassed)
			}
			if got := attemptOfPost(t, rig.database, post, 1); got != (recordedAttempt{state: "pending"}) {
				t.Errorf("the %s's attempt is %+v, want it as before the relay", kind, got)
			}
			if intent := intentOfPost(t, rig.database, post.ID); intent.State != model.IntentPending || intent.AttemptCount != 0 || intent.LastError != nil {
				t.Errorf("the %s's intent is %+v, want it pending with no try counted", kind, intent)
			}
		}
	})

	t.Run("a message for a running session alone", func(t *testing.T) {
		t.Parallel()
		rig := newRoleSendRig(t)
		post := rig.seed(t, listenerwire.DispatchPostMessage)
		if _, err := rig.database.Pool.Exec(t.Context(), `update message_deliveries set connected_only = $2 where message_id = $1`,
			post.ID, model.ConnectedOnlyColumn(true)); err != nil {
			t.Fatalf("mark the message for a running session alone: %v", err)
		}
		rig.reads.set(held)
		rig.sender.tell(refused("session_stopped"))
		requireRelayed(t, rig.server, post.ID)
		want := recordedAttempt{state: "failed", session: holder, failure: "no running session holds this role (`session_stopped`)"}
		if got := attemptOfPost(t, rig.database, post, 1); got != want {
			t.Errorf("the attempt is\n%+v, want\n%+v", got, want)
		}
		if requests := rig.sender.requests(); len(requests) != 1 || !requests[0].ConnectedOnly {
			t.Errorf("the relay asked %+v, want one send for a running session alone", requests)
		}
	})

	t.Run("maybe_stored, and no other answer until the limit", func(t *testing.T) {
		t.Parallel()
		rig := newRoleSendRig(t)
		for _, kind := range []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage} {
			for _, row := range []struct {
				name, age string
				sends     int
			}{
				{"it ends before a send", "73 hours", 3},
				{"it ends after a send", "71 hours 56 minutes", 4},
			} {
				t.Run(kind+", "+row.name, func(t *testing.T) {
					post := rig.seed(t, kind)
					rig.reads.set(held)
					rig.sender.tell(unavailable("maybe_stored"), unavailable(""), unavailable(""), unavailable(""))
					requireRelayed(t, rig.server, post.ID)
					requireRelayed(t, rig.server, post.ID)
					if _, err := rig.database.Pool.Exec(t.Context(), `
						update delivery_intents set created_at = now() - interval '73 hours',
						       first_tried_at = now() - interval '71 hours', attempt_count = 20 where post_id = $1
					`, post.ID); err != nil {
						t.Fatalf("put the first try 71 hours back, two hours after its write: %v", err)
					}
					requireRelayed(t, rig.server, post.ID)
					if got := attemptOfPost(t, rig.database, post, 1); got.state != model.DeliveryStatePending {
						t.Fatalf("71 hours after its first try the attempt is %+v, want it pending", got)
					}
					if sends := len(rig.sender.requests()); sends != 3 {
						t.Errorf("71 hours after its first try the relay made %d sends, want 3", sends)
					}
					if _, err := rig.database.Pool.Exec(t.Context(), `
						update delivery_intents set created_at = now() - $2::text::interval - interval '2 hours',
						       first_tried_at = now() - $2::text::interval, attempt_count = 20 where post_id = $1
					`, post.ID, row.age); err != nil {
						t.Fatalf("put the first try back by %s, two hours after its write: %v", row.age, err)
					}
					requireRelayed(t, rig.server, post.ID)
					want := recordedAttempt{state: "failed", session: holder, failure: unconfirmedSend}
					if got := attemptOfPost(t, rig.database, post, 1); got != want {
						t.Errorf("the attempt is\n%+v, want\n%+v", got, want)
					}
					if sends := len(rig.sender.requests()); sends != row.sends {
						t.Errorf("the relay made %d sends, want %d", sends, row.sends)
					}
				})
			}
		}
	})

	t.Run("a copy that was kept and has expired", func(t *testing.T) {
		t.Parallel()
		rig := newRoleSendRig(t)
		expire := func(t *testing.T, post listenerwire.DispatchPost, envelope string) {
			t.Helper()
			tx, err := rig.database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatalf("begin the record of the copy's end: %v", err)
			}
			defer tx.Rollback(context.Background())
			if err := store.RecordKeptDeliveryExpiry(t.Context(), tx, store.KeptDeliveryExpiry{
				EnvelopeID: envelope, Role: servedRole, PostKind: post.Kind, PostID: post.ID,
			}, false); err != nil {
				t.Fatalf("record the end of the copy %s: %v", envelope, err)
			}
			table, id := "comment_deliveries", "comment_id"
			if post.Kind == listenerwire.DispatchPostMessage {
				table, id = "message_deliveries", "message_id"
			}
			if _, err := tx.Exec(t.Context(), `update `+table+` set state = 'failed', envelope_id = null where `+id+` = $1 and state = 'queued'`, post.ID); err != nil {
				t.Fatalf("settle the attempt that the copy was kept for: %v", err)
			}
			if err := tx.Commit(t.Context()); err != nil {
				t.Fatalf("commit the end of the copy: %v", err)
			}
		}
		for _, kind := range []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage} {
			t.Run(kind+", kept with a lost answer, then tried again", func(t *testing.T) {
				post := rig.seed(t, kind)
				rig.reads.set(nobodyHolds)
				rig.sender.tell(unavailable("maybe_stored"), rolesend.Answer{Outcome: rolesend.Stored})
				requireRelayed(t, rig.server, post.ID)
				requests := rig.sender.requests()
				if len(requests) != 1 {
					t.Fatalf("the relay made %d sends before expiry, want one: %+v", len(requests), requests)
				}
				expire(t, post, requests[0].Envelope.EventID)
				requireRelayed(t, rig.server, post.ID)
				requests = rig.sender.requests()
				if len(requests) != 2 {
					t.Fatalf("the relay made %d sends after expiry, want two: %+v", len(requests), requests)
				}
				want := recordedAttempt{state: "queued", envelope: requests[1].Envelope.EventID}
				if got := attemptOfPost(t, rig.database, post, 1); got != want {
					t.Errorf("the attempt is\n%+v, want\n%+v", got, want)
				}
			})
		}
		for _, kind := range []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage} {
			t.Run(kind+", kept, then retried by a person", func(t *testing.T) {
				rig.reads.set(nobodyHolds)
				rig.sender.tell(rolesend.Answer{Outcome: rolesend.Stored}, rolesend.Answer{Outcome: rolesend.Stored})
				post := rig.create(t, kind)
				requests := rig.sender.requests()
				if len(requests) != 1 {
					t.Fatalf("the relay made %d sends before expiry, want one: %+v", len(requests), requests)
				}
				expire(t, post, requests[0].Envelope.EventID)
				rig.retry(t, post)
				requests = rig.sender.requests()
				if len(requests) != 2 {
					t.Fatalf("the relay made %d sends after the Retry, want two: %+v", len(requests), requests)
				}
				want := recordedAttempt{state: "queued", envelope: requests[1].Envelope.EventID}
				if got := attemptOfPost(t, rig.database, post, 2); got != want {
					t.Errorf("the Retry's attempt is\n%+v, want\n%+v", got, want)
				}
			})
		}
	})
}

type rolePostSenderFunc func(context.Context, rolesend.Request) rolesend.Answer

func (send rolePostSenderFunc) Send(ctx context.Context, request rolesend.Request) rolesend.Answer {
	return send(ctx, request)
}

func TestAPostTooLargeForTheRoleServiceGoesAsItsSmallCopy(t *testing.T) {
	t.Parallel()
	const limit = 512
	for _, kind := range []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage} {
		for _, row := range []struct {
			name   string
			bytes  int
			refuse bool
			sends  int
			state  string
			notes  int
		}{
			{"just fits", limit, false, 1, model.DeliveryStateSent, 0},
			{"one byte more", limit + 1, false, 2, model.DeliveryStateSent, 0},
			{"the small copy is refused too", limit + 1, true, 2, model.DeliveryStateFailed, 1},
		} {
			t.Run(kind+", "+row.name, func(t *testing.T) {
				t.Parallel()
				rig := newRoleSendRig(t)
				rig.reads.set(holds("s-role-holder", "steer"))
				post := rig.seed(t, kind)
				logged := &logtest.Recorder{}
				rig.server.deps.Logger = slog.New(logged)
				table := "comments"
				if kind == listenerwire.DispatchPostMessage {
					table = "messages"
				}
				if _, err := rig.database.Pool.Exec(t.Context(), `update `+table+` set body = $2 where id = $1`,
					post.ID, strings.Repeat("a", row.bytes)); err != nil {
					t.Fatalf("write the post's body: %v", err)
				}
				var requests []rolesend.Request
				var firstTried []time.Time
				rig.server.deps.RoleSender = rolePostSenderFunc(func(_ context.Context, request rolesend.Request) rolesend.Answer {
					requests = append(requests, request)
					intent := intentOfPost(t, rig.database, post.ID)
					if intent.FirstTriedAt == nil {
						t.Fatal("the sender was called before the first try was stored")
					}
					firstTried = append(firstTried, *intent.FirstTriedAt)
					var frame struct {
						Event struct {
							Payload struct {
								Body    string `json:"body"`
								Omitted bool   `json:"payload_omitted"`
							} `json:"payload"`
						} `json:"event"`
					}
					if err := json.Unmarshal([]byte(request.Envelope.Payload), &frame); err != nil {
						t.Fatalf("read the sent frame: %v", err)
					}
					if len(requests) == 1 && (frame.Event.Payload.Body != strings.Repeat("a", row.bytes) || frame.Event.Payload.Omitted) {
						t.Errorf("the first request lost the whole body: %s", request.Envelope.Payload)
					}
					if len(frame.Event.Payload.Body) > limit || row.refuse {
						return rolesend.Answer{Outcome: rolesend.Refused, Reason: rolesend.TooLarge}
					}
					return rolesend.Answer{Outcome: rolesend.Delivered, EventID: request.Envelope.EventID, Holder: "s-role-holder"}
				})
				requireRelayed(t, rig.server, post.ID)
				if len(requests) != row.sends {
					t.Fatalf("the sender got %d requests, want %d", len(requests), row.sends)
				}
				whole := requests[0]
				if whole.PublicationID == "" || whole.Envelope.DedupeKey != whole.PublicationID || whole.Envelope.EventID == "" {
					t.Fatalf("the whole copy has no stable identity: %+v", whole)
				}
				if row.sends == 2 {
					small := requests[1]
					if small.PublicationID != whole.PublicationID || small.Envelope.EventID != whole.Envelope.EventID ||
						small.Envelope.DedupeKey != whole.Envelope.DedupeKey {
						t.Errorf("the small copy changed the key or id: whole %+v, small %+v", whole, small)
					}
					want := whole.Envelope
					want.Payload = small.Envelope.Payload
					if !reflect.DeepEqual(small.Envelope, want) {
						t.Errorf("the small copy changed fields other than its frame: %+v", small.Envelope)
					}
					var frame map[string]json.RawMessage
					if err := json.Unmarshal([]byte(small.Envelope.Payload), &frame); err != nil {
						t.Fatalf("read the small frame: %v", err)
					}
					var event struct {
						Payload map[string]json.RawMessage `json:"payload"`
					}
					if err := json.Unmarshal(frame["event"], &event); err != nil {
						t.Fatalf("read the small event: %v", err)
					}
					if string(event.Payload["payload_omitted"]) != "true" || string(event.Payload["body"]) != `""` {
						t.Errorf("the small copy retains its body or lacks payload_omitted: %s", small.Envelope.Payload)
					}
				}
				for _, at := range firstTried {
					if !at.Equal(firstTried[0]) {
						t.Errorf("the second send changed the first try from %s to %s", firstTried[0], at)
					}
				}
				if intent := intentOfPost(t, rig.database, post.ID); intent.FirstTriedAt == nil ||
					!intent.FirstTriedAt.Equal(firstTried[0]) {
					t.Errorf("the sends changed the intent's first try: %+v", intent)
				}
				if attempt := attemptOfPost(t, rig.database, post, 1); attempt.state != row.state {
					t.Errorf("the attempt is %+v, want %s", attempt, row.state)
				}
				if notes := undeliveredComments(t, rig.database); len(notes) != row.notes {
					t.Errorf("the post has %d undelivered comments, want %d: %q", len(notes), row.notes, notes)
				}
				warnings := 0
				for _, line := range logged.Records() {
					if line.Level == slog.LevelWarn {
						warnings++
					}
				}
				wantWarnings := row.sends - 1
				if warnings != wantWarnings {
					t.Errorf("the relay logged %d warnings, want %d for its small copy", warnings, wantWarnings)
				}
			})
		}
	}
}
