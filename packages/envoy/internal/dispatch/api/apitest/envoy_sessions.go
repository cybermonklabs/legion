//go:build testhooks

package apitest

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/presence"
)

// EnvoySessions stands in for Envoy's endpoints and presence records under an envoy.Direct. Each field
// answers one question, and a nil one answers that there is nobody.
type EnvoySessions struct {
	Following     func(subject string) []listenerwire.InterestRow
	Recorded      func(sessionID string) []presence.PresenceEntry
	EveryRecorded func() []presence.SessionPresence
	Served        func() (presence.ServiceRecord, error)
	Found         func(sessionID string) (listenerwire.ResolvedSession, error)
	// Unregistered is every session that runs with no registration.
	Unregistered func() []listenerwire.UnregisteredSession
	Resolved     func(listenerwire.SendsResolveRequest) (listenerwire.SendsResolveAnswer, error)

	mu    sync.Mutex
	asked []string
}

// Asked is each question so far, in order: its name and what it named.
func (s *EnvoySessions) Asked() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.asked)
}

func (s *EnvoySessions) ask(question string, named ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asked = append(s.asked, strings.TrimSpace(question+" "+strings.Join(named, ",")))
}

func (s *EnvoySessions) Follows(_ context.Context, subject string) ([]listenerwire.InterestRow, error) {
	s.ask("follows", subject)
	if s.Following == nil {
		return []listenerwire.InterestRow{}, nil
	}
	return s.Following(subject), nil
}

func (s *EnvoySessions) Unfollow(_ context.Context, sessionID string, topics []string, _ listenerwire.UnfollowAsker) ([]string, error) {
	s.ask("unfollow", append([]string{sessionID}, topics...)...)
	return []string{}, nil
}

func (s *EnvoySessions) Read(_ context.Context, request listenerwire.SendsResolveReadRequest) (listenerwire.SendsResolveAnswer, error) {
	s.ask("read", request.ReadOnly, request.SessionID)
	if request.ReadOnly != listenerwire.ResolveReadSend {
		return listenerwire.SendsResolveAnswer{}, fmt.Errorf("the stand-in answers no read of %q", request.ReadOnly)
	}
	found := listenerwire.ResolvedSession{SessionID: request.SessionID, State: listenerwire.ResolvedUnknown}
	if s.Found != nil {
		var err error
		if found, err = s.Found(request.SessionID); err != nil {
			return listenerwire.SendsResolveAnswer{}, err
		}
	}
	return listenerwire.SendsResolveAnswer{Outcome: listenerwire.DispatchOutcomeSession, Session: &found}, nil
}

func (s *EnvoySessions) Resolve(_ context.Context, request listenerwire.SendsResolveRequest, _ func() bool) (listenerwire.SendsResolveAnswer, error) {
	s.ask("resolve", request.SessionID)
	if s.Resolved == nil {
		return listenerwire.SendsResolveAnswer{Outcome: listenerwire.DispatchOutcomeConnected}, nil
	}
	return s.Resolved(request)
}

func (s *EnvoySessions) Successors(_ context.Context, sessionID string) (listenerwire.SessionSuccessors, error) {
	s.ask("successors", sessionID)
	return listenerwire.SessionSuccessors{SessionID: sessionID, Successors: []string{}}, nil
}

func (s *EnvoySessions) Roles(context.Context) (listenerwire.SessionsRolesAnswer, error) {
	s.ask("roles")
	answer := listenerwire.SessionsRolesAnswer{Outcome: listenerwire.DispatchOutcomeRoles}
	if s.Unregistered != nil {
		answer.Unregistered = s.Unregistered()
	}
	return answer, nil
}

// Present asks for no ids without a question, as envoybus.DispatchSessions does.
func (s *EnvoySessions) Present(_ context.Context, ids []string) (map[string]presence.SessionPresence, error) {
	held := make(map[string]presence.SessionPresence, len(ids))
	if len(ids) > 0 {
		s.ask("present", ids...)
	}
	for _, id := range ids {
		row := presence.SessionPresence{SessionID: id}
		if s.Recorded != nil {
			row.Entries = s.Recorded(id)
		}
		held[id] = row
	}
	return held, nil
}

func (s *EnvoySessions) EverySession(context.Context) ([]presence.SessionPresence, error) {
	s.ask("every session")
	if s.EveryRecorded == nil {
		return nil, nil
	}
	return s.EveryRecorded(), nil
}

func (s *EnvoySessions) ReadServiceRecord(context.Context) (presence.ServiceRecord, error) {
	s.ask("read service")
	if s.Served == nil {
		return presence.ServiceRecord{}, nil
	}
	return s.Served()
}

// EnvoyPublisher stands in for the stream under an envoy.Direct. It stores each message whose id is new.
type EnvoyPublisher struct {
	Failed func(subject string, item listenerwire.Envelope) error

	mu     sync.Mutex
	stored []EnvoyPublication
}

// EnvoyPublication is one stored message: its subject, its publication id and the envelope.
type EnvoyPublication struct {
	Subject, ID string
	Item        listenerwire.Envelope
}

// Stored is each stored message so far, in order.
func (p *EnvoyPublisher) Stored() []EnvoyPublication {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.stored)
}

func (p *EnvoyPublisher) PublishStoredAck(_ context.Context, subject string, item listenerwire.Envelope, id string) (envoybus.StoredAck, error) {
	if p.Failed != nil {
		if err := p.Failed(subject, item); err != nil {
			return envoybus.StoredAck{}, err
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if at := slices.IndexFunc(p.stored, func(held EnvoyPublication) bool { return held.ID == id }); at >= 0 {
		return envoybus.StoredAck{Sequence: uint64(at) + 1, Duplicate: true}, nil
	}
	p.stored = append(p.stored, EnvoyPublication{Subject: subject, ID: id, Item: item})
	return envoybus.StoredAck{Sequence: uint64(len(p.stored))}, nil
}

func (p *EnvoyPublisher) PublishDirectSend(ctx context.Context, subject string, item listenerwire.Envelope, id string, _ listenerwire.DirectSend, _ string) (envoybus.StoredAck, error) {
	return p.PublishStoredAck(ctx, subject, item, id)
}

func (p *EnvoyPublisher) RecordDirectSendOrigin(context.Context, envoybus.DirectSendAttempt, envoybus.DirectSendPublication, envoybus.StoredAck) error {
	return nil
}

// EnvoyRoles stands in for the role service under an envoy.Direct: it says who holds a role.
type EnvoyRoles func(role string) (native.RoleLeaseRead, error)

func (r EnvoyRoles) Read(_ context.Context, _ string, body []byte) (envoybus.RoleServiceAnswer, error) {
	asked, err := native.DecodeRoleLeaseReadRequest(body)
	if err != nil {
		return envoybus.RoleServiceAnswer{}, err
	}
	read, err := r(asked.Role)
	if err != nil {
		return envoybus.RoleServiceAnswer{}, err
	}
	answer, err := native.EncodeRoleLeaseRead(read)
	return envoybus.RoleServiceAnswer{Body: answer}, err
}
