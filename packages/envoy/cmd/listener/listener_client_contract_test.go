package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerclient"
	"github.com/sjawhar/envoy/listenerwire"
)

type clientExchange struct {
	Request    string `json:"request"`
	Sent       any    `json:"sent,omitempty"`
	Status     int    `json:"status"`
	RetryAfter string `json:"retry_after,omitempty"`
	Answer     any    `json:"answer"`
}

type exchangeRecorder struct {
	http *http.Client
	held []clientExchange
}

func (r *exchangeRecorder) Do(request *http.Request) (*http.Response, error) {
	exchange := clientExchange{Request: request.Method + " " + request.URL.RequestURI()}
	if request.GetBody != nil {
		sent, err := request.GetBody()
		if err == nil {
			err = json.NewDecoder(sent).Decode(&exchange.Sent)
		}
		if err != nil {
			return nil, err
		}
	}
	response, err := r.http.Do(request)
	if err != nil {
		return nil, err
	}
	answer, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err == nil {
		err = json.Unmarshal(answer, &exchange.Answer)
	}
	if err != nil {
		return nil, err
	}
	response.Body = io.NopCloser(bytes.NewReader(answer))
	exchange.Status, exchange.RetryAfter = response.StatusCode, response.Header.Get("Retry-After")
	writeRunValuesAsOne(exchange.Answer)
	r.held = append(r.held, exchange)
	return response, nil
}

var (
	lastSeenInText      = regexp.MustCompile(`last seen \d+`)
	reservedUntilInText = regexp.MustCompile(`until \d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?Z`)
)

// writeRunValuesAsOne writes 1 for each time, epoch and claim revision of an answer, since they differ in every run.
func writeRunValuesAsOne(value any) {
	switch value := value.(type) {
	case []any:
		for _, item := range value {
			writeRunValuesAsOne(item)
		}
	case map[string]any:
		for key, item := range value {
			switch item := item.(type) {
			case float64:
				if item != 0 && slices.Contains([]string{"claim_revision", "claimed_at", "holder_epoch", "last_seen", "reserved_until", "updated_at"}, key) {
					value[key] = float64(1)
				}
			case string:
				value[key] = reservedUntilInText.ReplaceAllString(lastSeenInText.ReplaceAllString(item, "last seen 1"), "until 1")
			default:
				writeRunValuesAsOne(item)
			}
		}
	}
}

// listenerClients returns a client of the listener, and one whose requests, each the one that Dispatch's client
// makes, are held with their answers to testdata/client-exchanges/<file>, which Dispatch's test of this name reads.
func listenerClients(t *testing.T, listener http.Handler, file string) (plain, asDispatch *listenerclient.Client) {
	t.Helper()
	server := httptest.NewServer(listener)
	t.Cleanup(server.Close)
	recorder := &exchangeRecorder{http: server.Client()}
	t.Cleanup(func() {
		if !t.Failed() {
			requireClientExchanges(t, filepath.Join("testdata", "client-exchanges", file), recorder.held)
		}
	})
	return &listenerclient.Client{URL: server.URL, HTTP: server.Client()}, &listenerclient.Client{URL: server.URL, HTTP: recorder}
}

func requireClientExchanges(t *testing.T, path string, exchanges []clientExchange) {
	t.Helper()
	if *update {
		var data bytes.Buffer
		encoder := json.NewEncoder(&data)
		encoder.SetEscapeHTML(false)
		encoder.SetIndent("", "  ")
		err := encoder.Encode(exchanges)
		if err == nil {
			err = os.WriteFile(path, data.Bytes(), 0o644)
		}
		if err != nil {
			t.Errorf("write %s: %v", path, err)
		}
		return
	}
	var held []clientExchange
	data, err := os.ReadFile(path)
	if err == nil {
		err = json.Unmarshal(data, &held)
	}
	if err != nil {
		t.Errorf("read %s (-update writes it): %v", path, err)
		return
	}
	if !reflect.DeepEqual(held, exchanges) {
		t.Errorf("the listener's exchanges are %+v, and %s holds %+v: write it again with -update, and run Dispatch's test of this name",
			exchanges, path, held)
	}
}

func TestTheListenersClientsReadItsRoleAndSessionAnswers(t *testing.T) {
	t.Parallel()
	d, now := stalledSessionsRig(t)
	plain, asDispatch := listenerClients(t, v1Routes(t, d), "roles-and-sessions.json")

	if rows, err := asDispatch.Sessions(t.Context(), listenerclient.SessionsQuery{Unresponsive: true}); err != nil || len(rows) != 0 {
		t.Fatalf("listenerwire's sessions of a listener that holds none = %+v, %v, want an empty list", rows, err)
	}

	register(t, d, "ses_gone", session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true})
	claimRoles(t, d.registry, "ses_gone", "gone-role")
	now.advance(90 * time.Second)
	register(t, d, "ses_stalled", session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true})
	claimRoles(t, d.registry, "ses_stalled", "stalled-role")
	now.advance(90 * time.Second)
	register(t, d, "ses_live", session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true})
	claimRoles(t, d.registry, "ses_live", "live-role")
	reserving := mustGrantEpochRole(t, d.registry, "ses_reserved", clearProcess, "reserved-role")
	if renewed, err := d.registry.RenewClaimLiveness(t.Context(), "reserved-role", "ses_reserved", clearProcess, reserving.HolderEpoch(), 0); err != nil || !renewed {
		t.Fatalf("renew the liveness of ses_reserved's claim, which no registration holds: %t, %v", renewed, err)
	}
	liveWindow, _ := d.sessions.Windows()
	reservedUntil := time.UnixMilli(epochLeaderClaim(t, d.registry, "reserved-role").LivenessRenewedAt).Add(liveWindow).UnixMilli()

	for _, row := range []struct {
		name, role string
		refused    *listenerwire.RoleRefusal
		holder     string
		state      session.State
	}{
		{"a live holder", "live-role", nil, "ses_live", session.Live},
		{"a lapsed holder that is gone", "gone-role",
			&listenerwire.RoleRefusal{Reason: roles.Lapsed, Holder: "ses_gone", HolderState: session.Gone}, "", ""},
		{"a lapsed holder that is unresponsive", "stalled-role",
			&listenerwire.RoleRefusal{Reason: roles.Lapsed, Holder: "ses_stalled", HolderState: session.Unresponsive}, "", ""},
		{"a lapsed holder whose liveness renewal reserves the role", "reserved-role",
			&listenerwire.RoleRefusal{Reason: roles.Lapsed, Holder: "ses_reserved", HolderState: session.Gone, ReservedUntil: reservedUntil}, "", ""},
		{"no claim on the role", "unheld-role", &listenerwire.RoleRefusal{Reason: roles.Unclaimed}, "", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			answer, err := asDispatch.Role(t.Context(), row.role)
			var refusal *listenerclient.Refusal
			switch {
			case row.refused == nil:
				if err != nil || answer.Holder != row.holder || answer.HolderState != row.state {
					t.Errorf("listenerwire's Role = %+v, %v, want %s, %s", answer, err, row.holder, row.state)
				}
			case !errors.As(err, &refusal) || refusal.Status != http.StatusNotFound:
				t.Errorf("listenerwire's Role = %+v, %v, want a *Refusal of status 404", answer, err)
			default:
				var body listenerwire.RoleRefusal
				if err := json.Unmarshal(refusal.Body, &body); err != nil {
					t.Fatalf("decode the refusal %s: %v", refusal.Body, err)
				}
				if body.Reason != row.refused.Reason || body.Holder != row.refused.Holder || body.HolderState != row.refused.HolderState ||
					body.ReservedUntil != row.refused.ReservedUntil {
					t.Errorf("the refusal = %s, want reason %q, holder %q, state %q, reserved_until %d",
						refusal.Body, row.refused.Reason, row.refused.Holder, row.refused.HolderState, row.refused.ReservedUntil)
				}
			}
			if row.refused == nil || row.refused.HolderState != session.Unresponsive {
				return
			}
			var holder listenerwire.SessionInfo
			if _, err := asDispatch.Call(t.Context(), http.MethodGet, "/v1/registry/"+row.refused.Holder+"?include=unresponsive", nil, &holder); err != nil ||
				holder.SessionID != row.refused.Holder || holder.State != session.Unresponsive {
				t.Errorf("the registry's answer for the holder = %+v, %v, want %s, %s", holder, err, row.refused.Holder, session.Unresponsive)
			}
		})
	}

	t.Run("one live and one unresponsive session", func(t *testing.T) {
		ids := []string{"ses_gone", "ses_live", "ses_stalled"}
		both := []string{"ses_live live", "ses_stalled unresponsive"}
		for _, read := range []struct {
			name   string
			client *listenerclient.Client
			query  listenerclient.SessionsQuery
			want   []string
		}{
			{"asked for the live ones", plain, listenerclient.SessionsQuery{}, both[:1]},
			{"asked for both", asDispatch, listenerclient.SessionsQuery{Unresponsive: true}, both},
			{"asked by id for one", plain, listenerclient.SessionsQuery{IDs: ids[2:], Unresponsive: true}, both[1:]},
			{"asked by id for all", asDispatch, listenerclient.SessionsQuery{IDs: ids, Unresponsive: true}, both},
		} {
			rows, err := read.client.Sessions(t.Context(), read.query)
			if got := sessionStates(rows); err != nil || !slices.Equal(got, read.want) {
				t.Errorf("%s: %q, %v, want %q", read.name, got, err, read.want)
			}
		}
	})
}

func sessionStates(rows []listenerwire.SessionInfo) []string {
	states := make([]string, len(rows))
	for i, row := range rows {
		states[i] = row.SessionID + " " + string(row.State)
	}
	slices.Sort(states)
	return states
}

func TestTheListenersClientsReadItsRefillingLists(t *testing.T) {
	t.Parallel()
	held, release := newRelease(t)
	rig := newListRig(t, listRigOptions{release: map[string]<-chan struct{}{"session": held}})
	defer release()
	testwait.Until(t, "the interest copy to finish reading", func() (error, bool) {
		err := rig.registry.Servable()
		return err, err == nil
	})
	_, asDispatch := listenerClients(t, rig.handler, "refilling-lists.json")

	_, err := asDispatch.Sessions(t.Context(), listenerclient.SessionsQuery{Unresponsive: true})
	var refusal *listenerclient.Refusal
	if !errors.As(err, &refusal) || refusal.Status != http.StatusServiceUnavailable || refusal.Header.Get("Retry-After") != "5" {
		t.Errorf("listenerwire's Sessions = %v, want a *Refusal of status 503 with Retry-After 5", err)
	}
}

func TestTheListenersClientsReadASubscriptionAndItsRemovals(t *testing.T) {
	t.Parallel()
	const topic = "notifications.team.contract"
	d, _ := stalledSessionsRig(t)
	d.consumers = setupSessionConsumers(t, d.client)
	holdRouteBounds(d)
	plain, asDispatch := listenerClients(t, v1Routes(t, d), "subscription-and-removals.json")

	followers := func(want ...string) {
		t.Helper()
		rows, err := asDispatch.Interests(t.Context(), topic)
		got := make([]string, len(rows))
		for i, row := range rows {
			got[i] = row.SessionID
		}
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("listenerwire's Interests of %s = %q, %v, want %q", topic, got, err, want)
		}
	}
	remove := func(sessionID string) ([]string, error) {
		return asDispatch.Unsubscribe(t.Context(), listenerwire.UnsubscribeRequest{SessionID: sessionID, Topics: []string{topic}})
	}
	answer, err := plain.Subscribe(t.Context(), listenerwire.SubscribeRequest{
		SessionID: "ses_follower", Topics: []string{topic}, Capabilities: []string{}, SelfSubscribed: true,
		Delivery: &listenerwire.SubscribeDelivery{Consumer: true, Epoch: "e"},
	})
	if err != nil || answer.Delivery == nil || !slices.Contains(answer.Topics, topic) {
		t.Fatalf("listenerwire's Subscribe = %+v, %v, want a delivery and the topic %s", answer, err, topic)
	}
	followers("ses_follower")
	for _, removal := range []string{"first", "second"} {
		if removed, err := remove("ses_follower"); err != nil || !slices.Equal(removed, []string{topic}) {
			t.Errorf("the %s removal = %q, %v, want %q", removal, removed, err, topic)
		}
		followers()
	}
	if removed, err := remove("ses_unknown"); err != nil || len(removed) != 0 {
		t.Errorf("the removal for a session with no record = %q, %v, want none", removed, err)
	}
}
