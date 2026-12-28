package proxy

import (
	"context"
	"crypto/tls"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"
)

// Authorities is the certificate authority of each policy generation this process can serve, by
// the generation's number: the one it serves, and the one it holds prepared. Each signs for the
// hosts its own generation binds and no other (Authority.leaf), and keeps its own leaves, so a
// certificate is only ever signed by the generation that admitted the host. All of them chain to
// one root (releaseRoots), so a command that was given the root before a switch verifies every
// certificate after it.
type Authorities struct {
	roots *releaseRoots
	// of holds nil for a generation that binds no host, of the profiles file's or of the policy
	// store's, which has nothing to sign.
	of map[int64]*Authority
}

// MountedPair is the two files of one mounted certificate authority, as NewAuthority reads them.
type MountedPair struct{ CertFile, KeyFile string }

// NewAuthorities is the mounted form (NewAuthority) for each generation of hosts, the hosts each
// generation's profiles file binds by its number, on that generation's pair. It takes o.Hosts from
// there and o.Stored from o.StoredBy; o.Converted holds for every generation, since they share one
// database. One mounted root serves every generation, so each may name the same pair; a mounted
// intermediate must name every host of the file and may leave a stored one out (Signs), so
// generations whose files bind different hosts each name their own.
func NewAuthorities(pairs map[int64]MountedPair, o AuthorityOptions, hosts map[int64][]string) (*Authorities, error) {
	return newAuthorities(o, hosts, func(generation int64, o AuthorityOptions) (*Authority, error) {
		return NewAuthority(pairs[generation].CertFile, pairs[generation].KeyFile, o)
	})
}

// NewPoolAuthorities is the pool form (NewPoolAuthority) for each generation of hosts, which
// Intermediates fills: each generation gets an intermediate of its own, constrained to its hosts,
// the file's and the stored ones (o.StoredBy).
func NewPoolAuthorities(o AuthorityOptions, hosts map[int64][]string) *Authorities {
	// A pool's authority holds no certificate yet, so nothing of it can be refused here.
	a, _ := newAuthorities(o, hosts, func(_ int64, o AuthorityOptions) (*Authority, error) { return NewPoolAuthority(o), nil })
	return a
}

func newAuthorities(o AuthorityOptions, hosts map[int64][]string, authority func(generation int64, o AuthorityOptions) (*Authority, error)) (*Authorities, error) {
	log := o.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	o.roots = newReleaseRoots(o.ReleaseRoots)
	a := &Authorities{roots: o.roots, of: make(map[int64]*Authority, len(hosts))}
	for _, generation := range slices.Sorted(maps.Keys(hosts)) {
		if len(hosts[generation])+len(o.StoredBy[generation]) == 0 {
			a.of[generation] = nil
			continue
		}
		o.Hosts, o.Stored, o.Log = hosts[generation], o.StoredBy[generation], log.With("generation", generation)
		signs, err := authority(generation, o)
		if err != nil {
			return nil, fmt.Errorf("policy generation %d: %w", generation, err)
		}
		a.of[generation] = signs
	}
	return a, nil
}

// Intermediates gets each generation its intermediate from its own of pools and renews it
// (Authority.Intermediates), and returns once ctx has ended. serving is the generation this process
// serves as it starts. Its first certificate sets the root every other is held to, so no other
// generation asks its pool before that: a candidate whose pool has another root is then the one
// refused, and never the generation that answers commands.
func (a *Authorities) Intermediates(ctx context.Context, serving int64, pools map[int64]Pool, renewBefore time.Duration) {
	var renewing sync.WaitGroup
	defer renewing.Wait()
	renew := func(generation int64) {
		if authority := a.of[generation]; authority != nil {
			renewing.Go(func() { authority.Intermediates(ctx, pools[generation], renewBefore) })
		}
	}
	renew(serving)
	if a.of[serving] != nil {
		select {
		case <-a.roots.set:
		case <-ctx.Done():
			return
		}
	}
	for generation := range a.of {
		if generation != serving {
			renew(generation)
		}
	}
}

// Ready is whether generation's authority can sign now (Authority.Ready), nil for a generation that
// binds no host. The broker asks it of the generation it serves for its own readiness, and of its
// candidate apart: a candidate with no intermediate yet takes no serving process out of service.
func (a *Authorities) Ready(generation int64) error {
	authority, known := a.of[generation]
	switch {
	case !known:
		return fmt.Errorf("the proxy holds no certificate authority for policy generation %d", generation)
	case authority == nil:
		return nil
	}
	return authority.Ready()
}

// Signs is Authority.Signs of generation's authority, for one of the hosts that generation binds.
// It is true where there is none to ask: for a nil Authorities, a deployment with no proxy, and for
// a generation that binds no host or that this process does not hold.
func (a *Authorities) Signs(generation int64, host string) bool {
	if a == nil || a.of[generation] == nil {
		return true
	}
	return a.of[generation].Signs(host)
}

// Unsigned is Authority.Unsigned of generation's authority, and nil where there is none (Signs).
func (a *Authorities) Unsigned(generation int64) []string {
	if a == nil || a.of[generation] == nil {
		return nil
	}
	return a.of[generation].Unsigned()
}

// ReleaseRoots is Authority.ReleaseRoots, one answer whichever generation is served, and "" for a
// nil Authorities, a deployment with no proxy.
func (a *Authorities) ReleaseRoots() string {
	if a == nil {
		return ""
	}
	return a.roots.pem()
}

// leaf is host's certificate, signed by the authority of generation alone.
func (a *Authorities) leaf(generation int64, host string) (*tls.Certificate, error) {
	authority := a.of[generation]
	if authority == nil {
		return nil, fmt.Errorf("the proxy holds no certificate authority for policy generation %d, so it signs no certificate for %s", generation, host)
	}
	return authority.leaf(host)
}
