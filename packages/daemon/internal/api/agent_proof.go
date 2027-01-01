package api

import (
	"context"
	"crypto/rand"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/ciphertoken"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// An agent that runs commands in place of a plugin holds no secret of its claim. It signs each request with
// the key that its launcher made for its process, as a DPoP proof (RFC 9449) for the method and this
// daemon's URL. The launcher told the daemon the key of each process, so the key names the claim. A new
// process has a new key, so the process that it replaced finds no claim.
//
// Each proof must also hold the nonce of this daemon process. The daemon remembers the proofs that it took
// in memory, and a proof that an earlier process took holds another nonce. A client learns the nonce from
// the answer to its first request, and signs that request again.
const (
	proofHeader      = "DPoP"
	proofNonceHeader = "DPoP-Nonce"
	needsNonce       = "USE_DPOP_NONCE"
	// proofSkew is how far the time of a proof may be from the daemon's clock, before or after.
	proofSkew = time.Minute
)

type agentProofs struct {
	daemonURL string
	now       func() time.Time
	nonce     string

	mu   sync.Mutex
	used map[string]time.Time
}

func newAgentProofs(daemonURL string, now func() time.Time) *agentProofs {
	return &agentProofs{daemonURL: strings.TrimRight(daemonURL, "/"), now: now, nonce: rand.Text(), used: map[string]time.Time{}}
}

type proofRefusal struct {
	status        int
	code, message string
}

func refusedProof(format string, args ...any) *proofRefusal {
	return &proofRefusal{http.StatusForbidden, "AGENT_PROOF_REFUSED", "the request's proof is refused: " + fmt.Sprintf(format, args...)}
}

func (p *agentProofs) read(r *http.Request) (ciphertoken.RequestProof, *proofRefusal) {
	proof, err := ciphertoken.ReadRequestProof(r.Header.Get(proofHeader), r.Method, p.daemonURL+r.URL.EscapedPath())
	if err != nil {
		return proof, refusedProof("%v. It must be signed for %s %s", err, r.Method, p.daemonURL+r.URL.EscapedPath())
	}
	if proof.Nonce != p.nonce {
		return proof, &proofRefusal{http.StatusUnauthorized, needsNonce, "sign the request again with the nonce of this answer's " + proofNonceHeader + " header"}
	}
	if now := p.now(); now.Sub(proof.IssuedAt).Abs() > proofSkew {
		return proof, refusedProof("it is dated %s and the daemon's clock says %s. Run the command again, and check the clock of the agent's machine if this stays",
			proof.IssuedAt.UTC().Format(timeFormat), now.UTC().Format(timeFormat))
	}
	return proof, nil
}

// challenge gives the client the nonce that its next proof must hold.
func (p *agentProofs) challenge(w http.ResponseWriter, refused *proofRefusal) {
	if refused.code == needsNonce {
		w.Header().Set(proofNonceHeader, p.nonce)
	}
}

// spend takes a proof once. Only the proof of a key that an agent holds comes here, so a stranger fills nothing.
func (p *agentProofs) spend(proof ciphertoken.RequestProof) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	for id, until := range p.used {
		if now.After(until) {
			delete(p.used, id)
		}
	}
	id := proof.Thumbprint + " " + proof.ID
	if _, used := p.used[id]; used {
		return false
	}
	p.used[id] = proof.IssuedAt.Add(proofSkew)
	return true
}

// provenAgent is the claim whose present process signed the request.
func (s *server) provenAgent(r *http.Request) (*supervise.Machine, supervise.Claim, *proofRefusal) {
	proof, refused := s.proofs.read(r)
	if refused != nil {
		return s.refusedAgent(r, refused)
	}
	holders := s.supervisor.KeyHolders(proof.Thumbprint)
	if len(holders) > 1 {
		return s.refusedAgent(r, &proofRefusal{http.StatusConflict, "AGENT_KEY_AMBIGUOUS", fmt.Sprintf(
			"the key that signed the request belongs to %d running agents, so the daemon cannot tell which one asks: %v", len(holders), holders)})
	}
	unknown := &proofRefusal{http.StatusForbidden, "AGENT_KEY_UNKNOWN", "no running agent of this project holds the key that signed the request. " +
		"A process that was replaced gets this answer. After a start of the daemon each agent gets it until its launcher is connected again, so run the command once more in a minute"}
	if len(holders) == 0 {
		return s.refusedAgent(r, unknown)
	}
	machine, supervised := s.supervisor.Machine(holders[0])
	if !supervised {
		return s.refusedAgent(r, unknown)
	}
	c := machine.Claim()
	if machine.ProcessKey() != proof.Thumbprint {
		return s.refusedAgent(r, unknown)
	}
	if len(c.CapabilityHash) == 0 || c.Session == "" {
		return s.refusedAgent(r, &proofRefusal{http.StatusForbidden, "AGENT_NOT_REGISTERED",
			"the daemon has not registered this agent's session yet, or has ended it. Run the command again in a few seconds"})
	}
	if !s.proofs.spend(proof) {
		return s.refusedAgent(r, refusedProof("it was used before. Run the command again"))
	}
	return machine, c, nil
}

func (s *server) refusedAgent(r *http.Request, refused *proofRefusal) (*supervise.Machine, supervise.Claim, *proofRefusal) {
	if refused.code != needsNonce {
		s.log.Info("api: refused an agent's proof", "route", r.URL.Path, "code", refused.code, "reason", refused.message)
	}
	return nil, supervise.Claim{}, refused
}

type provenGrantKey struct{}

// byProof lets a route of the architect take an agent's proof in place of a grant. The daemon mints the
// grant itself, and the agent never holds it.
func (s *server) byProof(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(proofHeader) == "" {
			next(w, r)
			return
		}
		machine, c, refused := s.provenAgent(r)
		if refused != nil {
			s.proofs.challenge(w, refused)
			s.writeFailure(w, r, refused.status, refused.code, refused.message)
			return
		}
		if !claim.OwnsPlan(c.Role) {
			s.writeFailure(w, r, http.StatusForbidden, "ARCHITECT_REQUIRED", "only the architect of the issue can do this; this agent is the "+string(c.Role))
			return
		}
		grant, ok := s.mintFor(w, r, machine, c)
		if !ok {
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), provenGrantKey{}, grant.ID)))
	}
}

// provenGrant puts the grant of a proven request in the place of the one that its body would name.
func provenGrant(r *http.Request, id *string) string {
	if proven, ok := r.Context().Value(provenGrantKey{}).(string); ok {
		*id = proven
	}
	return *id
}
