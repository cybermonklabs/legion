package ciphertoken

import (
	"context"
	"net/http"
	"time"
)

type LauncherIdentity struct {
	ActorUID   string
	Owner      string
	Kind       string
	Thumbprint string
	Generation int64
}

// VerifyLauncher reads Cipher now and verifies the proof for one configured origin.
// It spends the existing replay store only after the proof and token key match.
func (v *Verifier) VerifyLauncher(ctx context.Context, r *http.Request) (LauncherIdentity, error) {
	var origin *proofOrigin
	for i := range v.origins {
		if r.URL.Scheme == v.origins[i].url.Scheme && r.URL.Host == v.origins[i].url.Host {
			origin = &v.origins[i]
			break
		}
	}
	if origin == nil {
		return LauncherIdentity{}, ErrProofInvalid
	}
	token, ok := Presented(r)
	if !ok {
		return LauncherIdentity{}, ErrNotPresented
	}
	answer, sent, err := v.introspect(ctx, token)
	if err != nil {
		return LauncherIdentity{}, err
	}
	if !answer.Active {
		return LauncherIdentity{}, ErrNotActive
	}
	if answer.BindingKind != "launcher" || answer.BootstrapRoute != "actor" || answer.ClientID != ExchangeClientID ||
		answer.Held || answer.ActorUID == "" || answer.Owner == "" ||
		answer.BindingGeneration <= 0 || answer.Thumbprint == "" || answer.Session != "" || answer.Person != "" ||
		answer.Service != "" || answer.PersonPod || answer.Act != nil || answer.Scope != "" ||
		answer.ProjectScope != "" || len(answer.Projects) != 0 || answer.CI != nil || answer.AsOf != "" {
		return LauncherIdentity{}, ErrNotASession
	}
	validFor, err := ValidFor(answer)
	if err != nil {
		return LauncherIdentity{}, err
	}
	kept := timedAnswer{answer: answer, deadline: sent + validFor}
	if err := kept.check(v.elapsed()); err != nil {
		return LauncherIdentity{}, err
	}
	var spend launcherProofSpend
	strategy := *v.strategy
	strategy.Store = withoutNonces{&spend}
	if _, err := strategy.ValidateResourceAccess(ctx, v.atOrigin(r, origin), token, answer.Thumbprint, false); err != nil {
		return LauncherIdentity{}, ErrProofInvalid
	}
	if spend.expires.IsZero() {
		return LauncherIdentity{}, ErrBrokerUnreachable
	}
	used, err := v.strategy.Store.CheckAndSetDPoPProofUsed(ctx, spend.jti, spend.jkt, spend.nonce, spend.method, spend.target, spend.expires)
	if err != nil {
		return LauncherIdentity{}, ErrBrokerUnreachable
	}
	if used {
		return LauncherIdentity{}, ErrProofInvalid
	}
	if err := kept.check(v.elapsed()); err != nil {
		return LauncherIdentity{}, err
	}
	return LauncherIdentity{ActorUID: answer.ActorUID, Owner: answer.Owner, Kind: answer.BindingKind,
		Thumbprint: answer.Thumbprint, Generation: answer.BindingGeneration}, nil
}

type launcherProofSpend struct {
	jti, jkt, nonce, method, target string
	expires                         time.Time
}

func (s *launcherProofSpend) CheckAndSetDPoPProofUsed(_ context.Context, jti, jkt, nonce, method, target string, expires time.Time) (bool, error) {
	*s = launcherProofSpend{jti: jti, jkt: jkt, nonce: nonce, method: method, target: target, expires: expires}
	return false, nil
}
