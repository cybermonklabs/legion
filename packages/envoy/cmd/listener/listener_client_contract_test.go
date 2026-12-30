package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func listenerClients(t *testing.T, listener http.Handler) (*listenerwire.Client, *dispatchenvoy.Client) {
	t.Helper()
	server := httptest.NewServer(listener)
	t.Cleanup(server.Close)
	return &listenerwire.Client{URL: server.URL, HTTP: server.Client()},
		dispatchenvoy.New(server.URL, dispatchenvoy.WithHTTPClient(server.Client()), dispatchenvoy.WithClock(clocktest.Held()))
}

func TestTheListenersClientsReadItsRoleAndSessionAnswers(t *testing.T) {
	t.Parallel()
	d, now := stalledSessionsRig(t)
	wire, dispatch := listenerClients(t, v1Routes(t, d))

	if rows, err := wire.Sessions(t.Context(), listenerwire.SessionsQuery{Unresponsive: true}); err != nil || len(rows) != 0 {
		t.Fatalf("listenerwire's sessions of a listener that holds none = %+v, %v, want an empty list", rows, err)
	}
	if rows, err := dispatch.Sessions(t.Context()); err != nil || rows == nil || len(rows) != 0 {
		t.Fatalf("Dispatch's sessions of a listener that holds none = %+v, %v, want an empty list", rows, err)
	}

	register(t, d, "ses_gone", session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true})
	claimRoles(t, d.registry, "ses_gone", "gone-role")
	now.advance(90 * time.Second)
	register(t, d, "ses_stalled", session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true})
	claimRoles(t, d.registry, "ses_stalled", "stalled-role")
	now.advance(90 * time.Second)
	register(t, d, "ses_live", session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true})
	claimRoles(t, d.registry, "ses_live", "live-role")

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
			&listenerwire.RoleRefusal{Reason: roles.Lapsed, Holder: "ses_stalled", HolderState: session.Unresponsive}, "ses_stalled", session.Unresponsive},
		{"no claim on the role", "unheld-role", &listenerwire.RoleRefusal{Reason: roles.Unclaimed}, "", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			answer, err := wire.Role(t.Context(), row.role)
			var refusal *listenerwire.Refusal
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
				if body.Reason != row.refused.Reason || body.Holder != row.refused.Holder || body.HolderState != row.refused.HolderState {
					t.Errorf("the refusal = %s, want reason %q, holder %q, state %q",
						refusal.Body, row.refused.Reason, row.refused.Holder, row.refused.HolderState)
				}
			}

			holder, err := dispatch.Role(t.Context(), row.role)
			if row.holder == "" {
				if !errors.Is(err, dispatchenvoy.ErrNoRoleHolder) || errors.Is(err, dispatchenvoy.ErrUnavailable) {
					t.Errorf("Dispatch's Role = %+v, %v, want ErrNoRoleHolder alone", holder, err)
				}
			} else if err != nil || holder.SessionID != row.holder || holder.State != string(row.state) {
				t.Errorf("Dispatch's Role = %+v, %v, want %s, %s", holder, err, row.holder, row.state)
			}
		})
	}

	t.Run("one live and one unresponsive session", func(t *testing.T) {
		ids := []string{"ses_gone", "ses_live", "ses_stalled"}
		both := []string{"ses_live live", "ses_stalled unresponsive"}
		for _, read := range []struct {
			name string
			rows func() ([]string, error)
			want []string
		}{
			{"listenerwire, asked for the live ones", func() ([]string, error) {
				rows, err := wire.Sessions(t.Context(), listenerwire.SessionsQuery{})
				return sessionStates(rows), err
			}, both[:1]},
			{"listenerwire, asked for both", func() ([]string, error) {
				rows, err := wire.Sessions(t.Context(), listenerwire.SessionsQuery{Unresponsive: true})
				return sessionStates(rows), err
			}, both},
			{"listenerwire, asked by id", func() ([]string, error) {
				rows, err := wire.Sessions(t.Context(), listenerwire.SessionsQuery{IDs: ids[2:], Unresponsive: true})
				return sessionStates(rows), err
			}, both[1:]},
			{"Dispatch", func() ([]string, error) {
				rows, err := dispatch.Sessions(t.Context())
				return dispatchSessionStates(rows), err
			}, both},
			{"Dispatch, asked by id", func() ([]string, error) {
				rows, err := dispatch.SessionsByID(t.Context(), ids)
				return dispatchSessionStates(rows), err
			}, both},
		} {
			if got, err := read.rows(); err != nil || !slices.Equal(got, read.want) {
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

func dispatchSessionStates(rows []dispatchenvoy.Session) []string {
	states := make([]string, len(rows))
	for i, row := range rows {
		states[i] = row.SessionID + " " + row.State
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
	wire, dispatch := listenerClients(t, rig.handler)

	_, err := wire.Sessions(t.Context(), listenerwire.SessionsQuery{Unresponsive: true})
	var refusal *listenerwire.Refusal
	if !errors.As(err, &refusal) || refusal.Status != http.StatusServiceUnavailable || refusal.Header.Get("Retry-After") != "5" {
		t.Errorf("listenerwire's Sessions = %v, want a *Refusal of status 503 with Retry-After 5", err)
	}
	_, err = dispatch.Sessions(t.Context())
	var refilling *dispatchenvoy.RefillingError
	if !errors.As(err, &refilling) || refilling.RetryAfter != "5" {
		t.Errorf("Dispatch's Sessions = %v, want a *RefillingError with Retry-After 5", err)
	}
}

func TestTheListenersClientsReadASubscriptionAndItsRemovals(t *testing.T) {
	t.Parallel()
	const topic = "notifications.team.contract"
	d, _ := stalledSessionsRig(t)
	d.consumers = setupSessionConsumers(t, d.client)
	holdRouteBounds(d)
	wire, dispatch := listenerClients(t, v1Routes(t, d))

	for _, client := range []struct {
		name, sessionID string
		remove          func(sessionID string) ([]string, error)
	}{
		{"listenerwire", "ses_wire", func(sessionID string) ([]string, error) {
			return wire.Unsubscribe(t.Context(), listenerwire.UnsubscribeRequest{SessionID: sessionID, Topics: []string{topic}})
		}},
		{"Dispatch", "ses_dispatch", func(sessionID string) ([]string, error) {
			return dispatch.Unsubscribe(t.Context(), sessionID, []string{topic}, dispatchenvoy.Asker{})
		}},
	} {
		t.Run(client.name, func(t *testing.T) {
			followers := func(want ...string) {
				t.Helper()
				rows, err := wire.Interests(t.Context(), topic)
				got := make([]string, len(rows))
				for i, row := range rows {
					got[i] = row.SessionID
				}
				if err != nil || !slices.Equal(got, want) {
					t.Errorf("listenerwire's Interests of %s = %q, %v, want %q", topic, got, err, want)
				}
				listed, err := dispatch.ListInterests(t.Context(), topic)
				if err != nil || listed == nil || len(listed) != len(want) {
					t.Errorf("Dispatch's ListInterests of %s = %+v, %v, want %q", topic, listed, err, want)
				}
			}
			answer, err := wire.Subscribe(t.Context(), listenerwire.SubscribeRequest{
				SessionID: client.sessionID, Topics: []string{topic}, Capabilities: []string{}, SelfSubscribed: true,
				Delivery: &listenerwire.SubscribeDelivery{Consumer: true, Epoch: "e"},
			})
			if err != nil || answer.Delivery == nil || !slices.Contains(answer.Topics, topic) {
				t.Fatalf("listenerwire's Subscribe = %+v, %v, want a delivery and the topic %s", answer, err, topic)
			}
			followers(client.sessionID)

			// The listener names a topic it was asked to remove and the record does not hold, so the
			// second removal answers as the first did; only a session with no record has none removed.
			for _, removal := range []string{"first", "second"} {
				if removed, err := client.remove(client.sessionID); err != nil || !slices.Equal(removed, []string{topic}) {
					t.Errorf("the %s removal = %q, %v, want %q", removal, removed, err, topic)
				}
				followers()
			}
			if removed, err := client.remove("ses_unknown"); err != nil || len(removed) != 0 {
				t.Errorf("the removal for a session with no record = %q, %v, want none", removed, err)
			}
		})
	}
}
