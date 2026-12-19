package api

import (
	"crypto/subtle"
	"net/http"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func observeHTTPContact(m *supervise.Machine, authenticated supervise.Claim, session string, generation uint64, lease bool) {
	if authenticated.Locator == nil {
		return
	}
	m.ObserveHTTPContact(supervise.HTTPContact{
		Session: session, Generation: generation, Incarnation: authenticated.Locator.Incarnation,
		CapabilityHash: authenticated.CapabilityHash, Lease: lease,
	})
}

func observeBootContact(m *supervise.Machine, authenticated BootToken, session string) {
	if authenticated.Stale {
		return
	}
	m.ObserveHTTPContact(supervise.HTTPContact{Session: session, Generation: authenticated.Generation,
		Incarnation: authenticated.incarnation, BootTokenHash: authenticated.hash})
}

func (s *server) observeControllerGrant(r *http.Request, grant credential.Grant) {
	if !s.controllerLaunched || grant.Operator || grant.Session == "" {
		return
	}
	s.controllerMu.Lock()
	defer s.controllerMu.Unlock()
	if _, err := s.grants.Redeem(grant.ID); err != nil {
		return
	}
	stored, found, err := s.controller.Controller(r.Context(), s.project)
	if err != nil || !found || !stored.Registered() || stored.Session != grant.Session {
		return
	}
	m, supervised := s.supervisor.Machine(claim.ControllerToken(s.project))
	if !supervised {
		return
	}
	c := m.Claim()
	if len(stored.SecretHash) == 0 || subtle.ConstantTimeCompare(stored.SecretHash, c.CapabilityHash) != 1 {
		return
	}
	observeHTTPContact(m, c, grant.Session, c.Generation, false)
}
