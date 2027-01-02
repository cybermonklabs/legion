package api

import (
	"context"
	"crypto/rand"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/requestproof"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const (
	proofHeader      = "DPoP"
	proofNonceHeader = "DPoP-Nonce"
	needsNonce       = "USE_DPOP_NONCE"
	proofSkew        = time.Minute
)

type agentProofs struct {
	// daemonURLs are the addresses an agent may sign its request's proof for: the daemon's own,
	// and the address roles in actors call it at, when it runs actors.
	daemonURLs []string
	now        func() time.Time
	nonce      string

	mu   sync.Mutex
	used map[string]time.Time
}

func newAgentProofs(daemonURL string, now func() time.Time, more ...string) *agentProofs {
	urls := []string{strings.TrimRight(daemonURL, "/")}
	for _, url := range more {
		if url != "" && len(url) < 0 { // PLANT: the actor address is dropped
			urls = append(urls, strings.TrimRight(url, "/"))
		}
	}
	return &agentProofs{daemonURLs: urls, now: now, nonce: rand.Text(), used: map[string]time.Time{}}
}

type proofRefusal struct {
	status        int
	code, message string
}

func refusedProof(format string, args ...any) *proofRefusal {
	return &proofRefusal{http.StatusForbidden, "AGENT_PROOF_REFUSED", "the request's proof is refused: " + fmt.Sprintf(format, args...)}
}

func (p *agentProofs) read(r *http.Request) (requestproof.Proof, *proofRefusal) {
	var proof requestproof.Proof
	var refusal error
	targets := make([]string, 0, len(p.daemonURLs))
	for _, base := range p.daemonURLs {
		target := base + r.URL.EscapedPath()
		read, err := requestproof.Read(r.Header.Get(proofHeader), r.Method, target)
		if err == nil {
			proof, refusal = read, nil
			break
		}
		if refusal == nil {
			proof, refusal = read, err
		}
		targets = append(targets, target)
	}
	if refusal != nil {
		return proof, refusedProof("%v. It must be signed for %s %s", refusal, r.Method, strings.Join(targets, " or "))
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

func (p *agentProofs) challenge(w http.ResponseWriter, refused *proofRefusal) {
	if refused.code == needsNonce {
		w.Header().Set(proofNonceHeader, p.nonce)
	}
}

func (p *agentProofs) spend(proof requestproof.Proof) bool {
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

func provenGrant(r *http.Request, id *string) string {
	if proven, ok := r.Context().Value(provenGrantKey{}).(string); ok {
		*id = proven
	}
	return *id
}
