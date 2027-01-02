package credential

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const ttl = 60 * time.Second

const expiredRetention = time.Hour

var (
	ErrUnauthenticated = errors.New("grant requires an authenticated claim")
	ErrExpired         = errors.New("grant expired")
	ErrUnavailable     = errors.New("grant is unavailable")
	ErrReplaced        = errors.New("the controller capability that registered the session was replaced")
)

type Grant struct {
	ID         string
	Issue      string
	Project    string
	Tree       string
	Role       claim.Role
	Claim      claim.Token
	ExpiresAt  time.Time
	Controller bool
	Operator   bool
	Session    string

	capabilityHash []byte
	generation     uint64
}

func (g Grant) ControllerGeneration() uint64 { return g.generation }

type Grants struct {
	now func() time.Time

	mu        sync.Mutex
	issued    map[string]Grant
	confirmed uint64
}

func New(now func() time.Time) *Grants {
	if now == nil {
		now = time.Now
	}
	return &Grants{now: now, issued: make(map[string]Grant)}
}

func (g *Grants) Mint(c supervise.Claim) (Grant, error) {
	if c.Token == "" || c.Project == "" || c.Tree == "" || c.Issue == "" || c.Role == "" || len(c.CapabilityHash) == 0 {
		return Grant{}, ErrUnauthenticated
	}
	id, err := grantID()
	if err != nil {
		return Grant{}, err
	}
	grant := Grant{
		ID:             id,
		Issue:          c.Issue,
		Project:        c.Project,
		Tree:           c.Tree,
		Role:           c.Role,
		Claim:          c.Token,
		Session:        c.Session,
		ExpiresAt:      g.now().Add(ttl),
		capabilityHash: append([]byte(nil), c.CapabilityHash...),
	}
	g.record(grant)
	return grant, nil
}

func (g *Grants) MintController(session string, generation uint64) (Grant, error) {
	if session == "" {
		return Grant{}, ErrUnauthenticated
	}
	return g.mintController(Grant{Session: session}, generation)
}

func (g *Grants) MintOperatorController(generation uint64) (Grant, error) {
	return g.mintController(Grant{Operator: true}, generation)
}

func (g *Grants) mintController(grant Grant, generation uint64) (Grant, error) {
	id, err := grantID()
	if err != nil {
		return Grant{}, err
	}
	grant.ID, grant.ExpiresAt, grant.Controller = id, g.now().Add(ttl), true
	g.mu.Lock()
	defer g.mu.Unlock()
	if grant.Session != "" && generation < g.confirmed {
		return Grant{}, ErrReplaced
	}
	grant.generation = max(generation, g.confirmed)
	g.recordLocked(grant)
	return grant, nil
}

func (g *Grants) RevokeControllersBelow(generation uint64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.confirmed = max(g.confirmed, generation)
	for id, held := range g.issued {
		if held.Controller && held.generation < generation {
			delete(g.issued, id)
		}
	}
}

func (g *Grants) record(grant Grant) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.recordLocked(grant)
}

func (g *Grants) recordLocked(grant Grant) {
	cutoff := g.now().Add(-expiredRetention)
	for id, held := range g.issued {
		if held.ExpiresAt.Before(cutoff) {
			delete(g.issued, id)
		}
	}
	g.issued[grant.ID] = grant
}

func (g *Grants) Redeem(id string) (Grant, error) {
	g.mu.Lock()
	grant, ok := g.issued[id]
	g.mu.Unlock()
	if !ok {
		return Grant{}, ErrUnavailable
	}
	if !g.now().Before(grant.ExpiresAt) {
		return Grant{}, ErrExpired
	}
	return grant, nil
}

func (g *Grants) StillMatches(grant Grant, current supervise.Claim) bool {
	if grant.Controller || current.Token != grant.Claim || len(current.CapabilityHash) != len(grant.capabilityHash) {
		return false
	}
	var different byte
	for i := range grant.capabilityHash {
		different |= current.CapabilityHash[i] ^ grant.capabilityHash[i]
	}
	return different == 0
}

func grantID() (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]), nil
}
