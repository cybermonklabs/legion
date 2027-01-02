//go:build e2e

package daemon

import (
	"encoding/json"
	"fmt"
	"sync"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type standInEnvoy struct {
	t      *testing.T
	others string

	mu         sync.Mutex
	live       map[string]listenerwire.ResolvedSession
	successors map[string]listenerwire.SessionSuccessors
	keep       func(listenerwire.Envelope) error
}

func serveEnvoy(t *testing.T, natsURL, machine, others string) *standInEnvoy {
	t.Helper()
	conn, err := nats.Connect(natsURL, nats.Name("the stand-in of Envoy"), nats.MaxReconnects(-1))
	if err != nil {
		t.Fatalf("connect the stand-in of Envoy: %v", err)
	}
	t.Cleanup(conn.Close)
	e := &standInEnvoy{t: t, others: others, live: map[string]listenerwire.ResolvedSession{}, successors: map[string]listenerwire.SessionSuccessors{}}
	serve := func(subject string, answer func([]byte) ([]byte, error)) {
		if _, err := conn.Subscribe(subject, func(request *nats.Msg) {
			e.mu.Lock()
			body, err := answer(request.Data)
			e.mu.Unlock()
			if err == nil {
				err = request.Respond(body)
			}
			if err != nil && !conn.IsClosed() {
				t.Errorf("the stand-in of Envoy answers %s: %v: %s", request.Subject, err, request.Data)
			}
		}); err != nil {
			t.Fatalf("serve %s: %v", subject, err)
		}
	}
	for _, endpoint := range native.DispatchEndpoints() {
		subject, err := native.DispatchEndpointSubject(endpoint, machine)
		if err != nil {
			t.Fatal(err)
		}
		serve(subject, func(raw []byte) ([]byte, error) {
			answer, err := e.aboutSessions(endpoint, raw)
			if err != nil {
				return nil, err
			}
			return json.Marshal(answer)
		})
	}
	for verb, answer := range map[string]func([]byte) ([]byte, error){
		native.RoleCallVerbRead: func([]byte) ([]byte, error) {
			return native.EncodeRoleLeaseRead(native.RoleLeaseRead{Result: native.LeaseResultNoLease})
		},
		native.RoleHoldersVerb: func([]byte) ([]byte, error) {
			listeners := native.RoleGroupState{Side: native.RoleGroupSideListener}
			return native.EncodeRoleHoldersAnswer(native.RoleHoldersAnswer{
				Result: native.RoleHoldersResultPage, ListenerServesAll: true, Small: listeners, Rest: listeners,
			})
		},
		native.RoleSendVerb: e.takeRoleSend,
	} {
		serve(native.RoleServicePrefix+verb+".>", answer)
	}
	if err := conn.Flush(); err != nil {
		t.Fatalf("serve the subjects of Envoy: %v", err)
	}
	return e
}

func (e *standInEnvoy) lives(session, title string, capabilities ...string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.live[session] = listenerwire.ResolvedSession{SessionID: session, State: listenerwire.ResolvedLive, Title: title, Capabilities: capabilities}
}

func (e *standInEnvoy) replace(successors listenerwire.SessionSuccessors) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.successors[successors.SessionID] = successors
}

func (e *standInEnvoy) keepsRoleSends(keep func(listenerwire.Envelope) error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.keep = keep
}

func (e *standInEnvoy) resolved(session string) listenerwire.ResolvedSession {
	if found, live := e.live[session]; live {
		return found
	}
	return listenerwire.ResolvedSession{SessionID: session, State: e.others, Capabilities: []string{}}
}

func (e *standInEnvoy) aboutSessions(endpoint string, raw []byte) (any, error) {
	switch endpoint {
	case native.DispatchEndpointInterestsList:
		request, err := listenerwire.DecodeInterestsListRequest(raw)
		return listenerwire.InterestsListAnswer{
			RequestID: request.RequestID, Outcome: listenerwire.DispatchOutcomeInterests, Interests: []listenerwire.InterestRow{},
		}, err
	case native.DispatchEndpointInterestsUnfollow:
		request, err := listenerwire.DecodeInterestsUnfollowRequest(raw)
		return listenerwire.InterestsUnfollowAnswer{
			RequestID: request.RequestID, Outcome: listenerwire.DispatchOutcomeRemoved, Removed: []string{},
		}, err
	case native.DispatchEndpointSessionsRoles:
		request, err := listenerwire.DecodeSessionsRolesRequest(raw)
		return listenerwire.SessionsRolesAnswer{
			RequestID: request.RequestID, Outcome: listenerwire.DispatchOutcomeRoles,
			Registered: []listenerwire.SessionRoles{}, Unregistered: []listenerwire.UnregisteredSession{},
		}, err
	case native.DispatchEndpointSessionsSuccessors:
		request, err := listenerwire.DecodeSessionsSuccessorsRequest(raw)
		successors, replaced := e.successors[request.SessionID]
		if !replaced {
			successors = listenerwire.SessionSuccessors{SessionID: request.SessionID, Successors: []string{}}
		}
		return listenerwire.SessionsSuccessorsAnswer{
			RequestID: request.RequestID, Outcome: listenerwire.DispatchOutcomeSuccessors, Successors: &successors,
		}, err
	case native.DispatchEndpointSendsResolve:
		form, err := listenerwire.DecodeSendsResolveForm(raw)
		switch {
		case err != nil:
			return nil, err
		case form.Read != nil:
			session := e.resolved(form.Read.SessionID)
			return listenerwire.SendsResolveAnswer{RequestID: form.Read.RequestID, Outcome: listenerwire.DispatchOutcomeSession, Session: &session}, nil
		case form.Move != nil:
			return listenerwire.SendsResolveAnswer{RequestID: form.Move.RequestID, Outcome: listenerwire.DispatchOutcomeNotFound}, nil
		}
		outcome, known := map[string]string{
			listenerwire.ResolvedLive:    listenerwire.DispatchOutcomeConnected,
			listenerwire.ResolvedStopped: listenerwire.DispatchOutcomeStopped,
			listenerwire.ResolvedUnknown: listenerwire.DispatchOutcomeUnknown,
		}[e.resolved(form.Act.SessionID).State]
		if !known {
			return nil, fmt.Errorf("no send to a session that is %s", e.others)
		}
		return listenerwire.SendsResolveAnswer{RequestID: form.Act.RequestID, Outcome: outcome}, nil
	}
	return nil, fmt.Errorf("no endpoint %q", endpoint)
}

func (e *standInEnvoy) takeRoleSend(raw []byte) ([]byte, error) {
	request, err := native.DecodeRoleSendRequest(raw)
	if err != nil {
		return nil, err
	}
	if e.keep == nil {
		return native.EncodeRoleSendAnswer(native.RoleSendAnswer{
			PublicationID: request.PublicationID, Outcome: native.RoleSendOutcomeRefused, Reason: native.RoleSendRefusalUnclaimed,
		})
	}
	var message listenerwire.Envelope
	if err := json.Unmarshal(request.Envelope, &message); err != nil {
		return nil, err
	}
	if err := e.keep(message); err != nil {
		return nil, err
	}
	return native.EncodeRoleSendAnswer(native.RoleSendAnswer{
		PublicationID: request.PublicationID, Outcome: native.RoleSendOutcomeStored, EventID: message.EventID,
	})
}
