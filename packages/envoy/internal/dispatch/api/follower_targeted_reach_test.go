package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	followerQueueOnlySession          = "priv-registry-only-session"
	followerDeliveryController        = "legion-privdelivery-controller"
	followerDeliveryControllerSession = "priv-delivery-controller-session"
	followerDeliveryControllerAlias   = "release-triage"
)

type followerDeliveryFixture struct {
	followerReachFixture
	listener             *queueingListener
	deps                 Deps
	queueOnlyResolutions *atomic.Int32
	stoppedResolutions   *atomic.Int32
}

func newFollowerDeliveryFixture(t *testing.T) followerDeliveryFixture {
	t.Helper()
	f := newFollowerReachFixture(t, false)
	capabilities := []string{"steer", "aside"}
	live := fakeSession{capabilities: capabilities}
	listener := newQueueingListener(t, map[string]fakeSession{
		privateFollower: live, publicFollower: live, followerDeliveryControllerSession: live,
		stoppedFollower: {stopped: true, capabilities: capabilities},
	})
	behind, err := url.Parse(listener.url)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(behind)
	private, public := liveRow(privateFollower, live), liveRow(publicFollower, live)
	controller := liveRow(followerDeliveryControllerSession, live)
	private["roles"] = []string{privateFollowerRole}
	controller["roles"] = []string{followerDeliveryController}
	queueOnlyResolutions, stoppedResolutions := new(atomic.Int32), new(atomic.Int32)
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			if id, ok := strings.CutPrefix(r.URL.Path, "/v1/legion/agents/sessions/"); ok {
				if id == privateFollower || id == stoppedFollower || id == followerQueueOnlySession {
					_ = json.NewEncoder(w).Encode(listenerwire.LegionAgentAnswer{LegionAgent: listenerwire.LegionAgent{RoleToken: privateFollowerRole}})
				} else {
					w.WriteHeader(http.StatusNotFound)
					_ = json.NewEncoder(w).Encode(listenerwire.APIError{Error: "unknown legion agent " + id})
				}
				return
			}
			switch r.URL.Path {
			case "/v1/sessions":
				_ = json.NewEncoder(w).Encode([]map[string]any{private, public, controller})
				return
			case "/v1/roles/" + followerDeliveryController, "/v1/roles/" + followerDeliveryControllerAlias:
				_ = json.NewEncoder(w).Encode(listenerwire.RoleHolder{
					Role: strings.TrimPrefix(r.URL.Path, "/v1/roles/"), Holder: followerDeliveryControllerSession, Capabilities: capabilities,
				})
				return
			case "/v1/registry/" + followerQueueOnlySession:
				if slices.Contains(strings.Split(r.URL.Query().Get("include"), ","), "stopped") {
					queueOnlyResolutions.Add(1)
				}
			case "/v1/registry/" + stoppedFollower:
				if slices.Contains(strings.Split(r.URL.Query().Get("include"), ","), "stopped") {
					stoppedResolutions.Add(1)
				}
			}
		}
		proxy.ServeHTTP(w, r)
	}))
	testcleanup.Add(t, front.Close)
	handler, _, deps, served := newRegisteredTestServer(t, testServerOptions{store: f.database, envoyURL: front.URL})
	f.handler, f.server = handler, served
	return followerDeliveryFixture{
		followerReachFixture: f,
		listener:             listener,
		deps:                 deps,
		queueOnlyResolutions: queueOnlyResolutions,
		stoppedResolutions:   stoppedResolutions,
	}
}

func (f followerDeliveryFixture) message(t *testing.T, writer, target string) model.Message {
	t.Helper()
	message := createIssueMessage(t, f.handler, "TEST-1", map[string]any{
		"body": "Please check the release.", "target": target, "delivery": "steer",
	}, writer)
	message.Deliveries = []model.MessageDelivery{settledMessageDelivery(t, f.database, message.ID, 1)}
	return message
}

func followerMessageAttempt(t *testing.T, message model.Message) model.MessageDelivery {
	t.Helper()
	if len(message.Deliveries) != 1 {
		t.Fatalf("message %s has %d attempts; want one", message.ID, len(message.Deliveries))
	}
	return message.Deliveries[0]
}

func requireFollowerMessageReached(t *testing.T, attempt model.MessageDelivery, session, state string) {
	t.Helper()
	if attempt.State != state || attempt.SessionID != session || attempt.EnvelopeID == nil {
		t.Fatalf("delivery to %s = %+v; want %s with an envelope", session, attempt, state)
	}
}

func requireFollowerMessageDenied(t *testing.T, attempt model.MessageDelivery) {
	t.Helper()
	if attempt.State != "failed" || attempt.EnvelopeID != nil || attempt.Duplicate ||
		!strings.HasPrefix(deref(attempt.Error), "no live session") {
		t.Errorf("delivery = %+v, error = %q; want ordinary no-live-session failure without an envelope", attempt, deref(attempt.Error))
	}
}

func TestFollowerTargetedMessageChecksWriterReach(t *testing.T) {
	t.Parallel()
	f := newFollowerDeliveryFixture(t)
	control := f.message(t, followerOwner, "session:"+privateFollower)
	requireFollowerMessageReached(t, followerMessageAttempt(t, control), privateFollower, "sent")
	before := len(f.listener.sentTo(privateFollower))
	if before != 1 {
		t.Fatalf("owner's message produced %d sends; want one", before)
	}
	denied := f.message(t, followerReader, "session:"+privateFollower)
	requireFollowerMessageDenied(t, followerMessageAttempt(t, denied))
	if got := len(f.listener.sentTo(privateFollower)); got != before {
		t.Errorf("restricted writer added %d private sends; want none", got-before)
	}
	public := f.message(t, followerReader, "session:"+publicFollower)
	requireFollowerMessageReached(t, followerMessageAttempt(t, public), publicFollower, "sent")
}

func TestFollowerTargetedMessageDenialCannotQueueAnUnknownSession(t *testing.T) {
	t.Parallel()
	f := newFollowerDeliveryFixture(t)
	seedExec(t, f.database, "agent message reader is a full member", `update people set member_kind = 'full' where email = $1`, followerReader)
	post := func(writer string) model.Message {
		message := requireCreatedMessage(t, postAgentMessage(t, f.handler, followerQueueOnlySession,
			map[string]any{"body": "Please check the release.", "delivery": "steer"}, writer))
		message.Deliveries = []model.MessageDelivery{settledMessageDelivery(t, f.database, message.ID, 1)}
		return message
	}
	// The live and stopped-session lookup finds no record. The Legion registry still
	// knows the private agent's role, and an authorized send must take the bus fallback.
	control := post(followerOwner)
	requireFollowerMessageReached(t, followerMessageAttempt(t, control), followerQueueOnlySession, "queued")
	published := publishedBy(t, f.deps)
	if len(published) != 1 || f.queueOnlyResolutions.Load() == 0 {
		t.Fatalf("owner's send resolved %d times and queued %d envelopes; want a resolution and one envelope", f.queueOnlyResolutions.Load(), len(published))
	}
	assertQueuedEnvelope(t, published[0], followerQueueOnlySession, control, 1, "steer")
	before := f.queueOnlyResolutions.Load()
	requireFollowerMessageDenied(t, followerMessageAttempt(t, post(followerReader)))
	if got := f.queueOnlyResolutions.Load() - before; got != 0 {
		t.Errorf("the denied target was resolved %d times; want no delivery resolution", got)
	}
	if got := len(publishedBy(t, f.deps)); got != 1 {
		t.Errorf("the denied send added %d queued envelopes; want none", got-1)
	}
}

func TestFollowerInheritedReplyChecksTheReplyWritersReach(t *testing.T) {
	t.Parallel()
	f := newFollowerDeliveryFixture(t)
	root := f.message(t, followerOwner, "session:"+privateFollower)
	requireFollowerMessageReached(t, followerMessageAttempt(t, root), privateFollower, "sent")
	reply := func(writer string) model.MessageDelivery {
		t.Helper()
		message := createIssueMessage(t, f.handler, "TEST-1", map[string]any{
			"body": "A check on that release.", "in_reply_to": root.ID,
		}, writer)
		if deref(message.Target) != "session:"+privateFollower {
			t.Fatalf("reply target = %q; want the inherited session", deref(message.Target))
		}
		return settledMessageDelivery(t, f.database, message.ID, 1)
	}
	requireFollowerMessageReached(t, reply(followerOwner), privateFollower, "sent")
	before := len(f.listener.sentTo(privateFollower))
	if before != 2 {
		t.Fatalf("owner's root and reply produced %d sends; want two", before)
	}
	requireFollowerMessageDenied(t, reply(followerReader))
	if got := len(f.listener.sentTo(privateFollower)); got != before {
		t.Errorf("restricted writer's reply added %d private sends; want none", got-before)
	}
}

func TestFollowerMessageRetryChecksTheStoredWriter(t *testing.T) {
	t.Parallel()
	f := newFollowerDeliveryFixture(t)
	retry := func(message model.Message) model.MessageDelivery {
		t.Helper()
		r := retryDelivery(t, f.handler, message.ID, "aside", followerOwner)
		if r.Code != http.StatusCreated {
			t.Fatalf("retry message %s: %d %s", message.ID, r.Code, r.Body.String())
		}
		attempt := decodeBody[model.MessageDelivery](t, r)
		if attempt.Attempt != 2 || attempt.Delivery != "aside" {
			t.Fatalf("retry message %s answered %+v; want new attempt 2 in aside mode", message.ID, attempt)
		}
		return settledMessageDelivery(t, f.database, message.ID, attempt.Attempt)
	}
	owner := f.message(t, followerOwner, "session:"+privateFollower)
	reader := f.message(t, followerReader, "session:"+privateFollower)
	before := len(f.listener.sentTo(privateFollower))
	requireFollowerMessageReached(t, retry(owner), privateFollower, "sent")
	requireFollowerMessageDenied(t, retry(reader))
	if got := len(f.listener.sentTo(privateFollower)) - before; got != 1 {
		t.Errorf("listener took %d tries from the authorized retrier; want only the authorized writer's message", got)
	}
}

func TestFollowerMessageDeliverySweepChecksTheStoredWriter(t *testing.T) {
	t.Parallel()
	f := newFollowerDeliveryFixture(t)
	owner := f.message(t, followerOwner, "session:"+privateFollower)
	reader := f.message(t, followerReader, "session:"+privateFollower)
	// Stage attempts left by a previous server. The writer and the requester have opposite
	// access; the pinned private session also exercises the resumed attempt's route.
	for _, row := range []struct{ id, requester string }{{owner.ID, followerReader}, {reader.ID, followerOwner}} {
		seedExec(t, f.database, "a stranded message retry", `insert into message_deliveries
			(message_id, attempt, delivery, session_id, state, requested_by, created_at)
			values ($1, 2, 'aside', $2, 'pending', jsonb_build_object('kind', 'user', 'id', $3::text), now() - interval '2 minutes')`,
			row.id, privateFollower, row.requester)
		seedExec(t, f.database, "the stranded message intent", `insert into delivery_intents
			(post_kind, post_id, target, attempt, addressee, reason, delivery, dedupe_id)
			values ('message', $1::uuid, 'session:' || $2::text, 2, $2, 'direct', 'aside', $1::uuid::text || ':aside')`,
			row.id, privateFollower)
	}
	before := len(f.listener.sentTo(privateFollower))
	wakeTheRelay(t, f.database)
	attempt := func(id string) model.MessageDelivery {
		t.Helper()
		return settledMessageDelivery(t, f.database, id, 2)
	}
	requireFollowerMessageReached(t, attempt(owner.ID), privateFollower, "sent")
	requireFollowerMessageDenied(t, attempt(reader.ID))
	if got := len(f.listener.sentTo(privateFollower)) - before; got != 1 {
		t.Errorf("sweep sent %d messages; want only the authorized writer's message", got)
	}
}

func TestFollowerBroadcastExcludesAnUnreachableSessionAsNotLive(t *testing.T) {
	t.Parallel()
	f := newFollowerDeliveryFixture(t)
	seedExec(t, f.database, "broadcast reader is a full member", `update people set member_kind = 'full' where email = $1`, followerReader)
	const absent = "broadcast-session-not-held"
	post := func(writer string) broadcastResponse {
		t.Helper()
		r := postBroadcast(t, f.handler, map[string]any{
			"body": "Report release status.", "delivery": "steer", "session_ids": []string{privateFollower, publicFollower, absent},
		}, writer)
		if r.Code != http.StatusCreated {
			t.Fatalf("broadcast as %s: %d %s", writer, r.Code, r.Body.String())
		}
		created := decodeBody[broadcastResponse](t, r)
		relayBesideOnce(t, f.database)
		return testwait.Until(t, "the broadcast's own recipient attempts to settle", func() (broadcastResponse, bool) {
			read := dispatchRequest(t, f.handler, http.MethodGet, "/api/v1/broadcasts/"+created.ID, nil, writer)
			if read.Code != http.StatusOK {
				t.Fatalf("read broadcast: %d %s", read.Code, read.Body.String())
			}
			stored := decodeBody[broadcastResponse](t, read)
			for _, recipient := range stored.Recipients {
				if len(recipient.Message.Deliveries) == 0 || recipient.Message.Deliveries[0].State == "pending" {
					return stored, false
				}
			}
			// Exclusions are part of the create response, not the stored broadcast.
			stored.Excluded = created.Excluded
			return stored, len(stored.Recipients) > 0
		})
	}
	control := post(followerOwner)
	if got := sendTargets(control); !slices.Equal(got, []string{privateFollower, publicFollower}) ||
		len(control.Excluded) != 1 || control.Excluded[0].SessionID != absent || control.Excluded[0].Reason != "no live session" ||
		len(f.listener.sentTo(privateFollower)) != 1 || len(f.listener.sentTo(publicFollower)) != 1 {
		t.Fatalf("owner broadcast = %+v; want both real sessions sent and the absent session excluded", control)
	}
	denied := post(followerReader)
	if got := sendTargets(denied); !slices.Equal(got, []string{publicFollower}) {
		t.Errorf("restricted broadcast recipients = %v; want only %s", got, publicFollower)
	}
	if len(denied.Excluded) != 2 || denied.Excluded[0].SessionID != privateFollower || denied.Excluded[1].SessionID != absent ||
		denied.Excluded[0].Reason != "no live session" || denied.Excluded[1].Reason != "no live session" {
		t.Errorf("restricted broadcast exclusions = %+v; want private and absent sessions both marked no live session", denied.Excluded)
	}
	if priv, public := len(f.listener.sentTo(privateFollower)), len(f.listener.sentTo(publicFollower)); priv != 1 || public != 2 {
		t.Errorf("listener took %d private and %d public sends; want only the owner's private send and both public sends", priv, public)
	}
}

func TestFollowerTargetedMessageAllowsAnExplicitControllerAddress(t *testing.T) {
	t.Parallel()
	f := newFollowerDeliveryFixture(t)
	if _, err := legion.PutSettings(t.Context(), f.database.Pool, privateTestProject, "http://localhost/state", model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatal(err)
	}
	seedExec(t, f.database, "controller project name", `insert into legion_observations (project, issue_key, field, value)
		values ($1, $2, $3, '{"project":"privdelivery"}')`, privateTestProject, legion.AdmissionKey, legion.FieldSettings)
	alias := "role:" + followerDeliveryControllerAlias
	control := f.message(t, followerOwner, alias)
	requireFollowerMessageReached(t, followerMessageAttempt(t, control), followerDeliveryControllerSession, "sent")
	for _, target := range []string{"role:" + followerDeliveryController, "session:" + followerDeliveryControllerSession} {
		message := f.message(t, followerReader, target)
		requireFollowerMessageReached(t, followerMessageAttempt(t, message), followerDeliveryControllerSession, "sent")
	}
	indirect := followerMessageAttempt(t, f.message(t, followerReader, alias))
	if indirect.State != "failed" || indirect.EnvelopeID != nil || deref(indirect.Error) == "" {
		t.Errorf("delivery to another role held by the controller = %+v; want refusal without an envelope", indirect)
	}
	requireFollowerMessageDenied(t, followerMessageAttempt(t, f.message(t, followerReader, "session:"+privateFollower)))
	if got := len(f.listener.sentTo(followerDeliveryControllerSession)); got != 3 {
		t.Errorf("controller took %d sends; want the owner's alias send and one for each of the restricted writer's explicit addresses", got)
	}
	if got := len(f.listener.sentTo(privateFollower)); got != 0 {
		t.Errorf("ordinary private agent took %d sends; want none", got)
	}
}
