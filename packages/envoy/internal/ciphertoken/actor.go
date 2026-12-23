package ciphertoken

import (
	"context"
	"net/http"
	"time"
)

// ActorIdentity is the binding and session identity read from Cipher.
type ActorIdentity struct {
	Session           string
	Owner             string
	ActorUID          string
	BindingGeneration int64
	Person            string
	Projects          []string
}

// VerifyActor binds the proof to the caller-supplied target, which must be one
// of this verifier's configured origins. Unlike Verify, it asks Cipher anew
// even when the previous answer has not yet expired.
func (v *Verifier) VerifyActor(ctx context.Context, r *http.Request) (ActorIdentity, error) {
	var origin *proofOrigin
	for i := range v.origins {
		o := &v.origins[i]
		if r.URL.Scheme == o.url.Scheme && r.URL.Host == o.url.Host {
			origin = o
			break
		}
	}
	if origin == nil {
		return ActorIdentity{}, ErrProofInvalid
	}
	token, ok := Presented(r)
	if !ok {
		return ActorIdentity{}, ErrNotPresented
	}
	answer, sent, err := v.introspect(ctx, token)
	if err != nil {
		return ActorIdentity{}, err
	}
	if !answer.Active {
		return ActorIdentity{}, ErrNotActive
	}
	if answer.Held || answer.ActorUID == "" || answer.Owner == "" || answer.BindingGeneration <= 0 ||
		answer.ProjectScope != ProjectScopeNamed || answer.Scope != "" || answer.Act != nil {
		return ActorIdentity{}, ErrNotASession
	}
	if _, err := sessionCaller(answer, false, false, false, false); err != nil {
		return ActorIdentity{}, ErrNotASession
	}
	validFor, err := ValidFor(answer)
	if err != nil {
		return ActorIdentity{}, err
	}
	kept := timedAnswer{answer: answer, deadline: sent + validFor}
	if err := kept.check(v.elapsed()); err != nil {
		return ActorIdentity{}, err
	}
	// The library reaches its replay callback before checking the access-token
	// hash and key. Keep its normalized tuple, but commit it only after both match.
	var spend actorProofSpend
	strategy := *v.strategy
	strategy.Store = withoutNonces{&spend}
	if _, err := strategy.ValidateResourceAccess(ctx, v.atOrigin(r, origin), token, answer.Thumbprint, false); err != nil {
		return ActorIdentity{}, ErrProofInvalid
	}
	if spend.expires.IsZero() {
		return ActorIdentity{}, ErrBrokerUnreachable
	}
	used, err := v.strategy.Store.CheckAndSetDPoPProofUsed(ctx, spend.jti, spend.jkt, spend.nonce, spend.method, spend.target, spend.expires)
	if err != nil {
		return ActorIdentity{}, ErrBrokerUnreachable
	}
	if used {
		return ActorIdentity{}, ErrProofReplayed
	}
	if err := kept.check(v.elapsed()); err != nil {
		return ActorIdentity{}, err
	}
	return ActorIdentity{
		Session: answer.Session, Owner: answer.Owner, ActorUID: answer.ActorUID,
		BindingGeneration: answer.BindingGeneration, Person: answer.Person, Projects: answer.Projects,
	}, nil
}

type actorProofSpend struct {
	jti, jkt, nonce, method, target string
	expires                         time.Time
}

func (s *actorProofSpend) CheckAndSetDPoPProofUsed(_ context.Context, jti, jkt, nonce, method, target string, expires time.Time) (bool, error) {
	*s = actorProofSpend{jti: jti, jkt: jkt, nonce: nonce, method: method, target: target, expires: expires}
	return false, nil
}
