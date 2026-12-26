package main

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/jwkspublish"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/metrics"
)

const (
	// KeySetVerifiedMessage is the receipt: one line for each publication this broker read back
	// by number and found holding exactly the keys it meant to publish. An operator quotes it in
	// the change that pins the version, and a reviewer compares its keys with the deployment they
	// approved. It carries no secret: a verification key is public and a thumbprint is a digest.
	KeySetVerifiedMessage = "google_session_keys_verified"
	// KeySetUnpublishedMessage is logged for each publication that failed, and the destination's
	// series in broker_google_session_key_sets_unpublished stands until one succeeds. The stored
	// keys are left as they were, so a verifier goes on verifying with what it already holds.
	KeySetUnpublishedMessage = "broker: the Google session verification keys were not published"
)

// googleSessionIssue is what BROKER_GOOGLE_SESSION_ISSUE admits, as the minter reads it. It is nil
// where the setting names nothing, which issues no assertion of any secret: the gate is a list of
// what a reviewed change allowed, not a default anything falls through.
//
// The pin each entry carries is not read here. The publisher writes its keys whatever this setting
// says, because publishing a key verifies assertions rather than issuing them, and a deployment
// that could not publish could never obtain the receipt a reviewer pins.
func googleSessionIssue(cfg config.Config) map[string]secrets.GoogleSessionIssue {
	if len(cfg.GoogleSessionIssue) == 0 {
		return nil
	}
	issuing := make(map[string]secrets.GoogleSessionIssue, len(cfg.GoogleSessionIssue))
	for name, approved := range cfg.GoogleSessionIssue {
		keys := make([]secrets.GoogleSessionAppliedKey, 0, len(approved.Keys))
		for _, key := range approved.Keys {
			keys = append(keys, secrets.GoogleSessionAppliedKey{Kid: key.Kid, KeyVersion: key.KeyVersion})
		}
		issuing[name] = secrets.GoogleSessionIssue{Enrollment: approved.Enrollment, Keys: keys}
	}
	return issuing
}

// publicationState is the broker's database as the publisher's durable record. Each call is its
// own locked transaction, since the advisory lock that serializes one ends at its COMMIT.
type publicationState struct{ store *store.Store }

func (p publicationState) Publication(ctx context.Context, secret string) (jwkspublish.Held, error) {
	held, err := p.store.GoogleSessionPublication(ctx, secret)
	return jwkspublish.Held{
		Verified: held.Verified, Intent: held.Intent,
		Claim: held.Claim, Against: held.IntentVerified,
	}, err
}

func (p publicationState) Claim(ctx context.Context, secret, by, claim string, digest []byte, verified int64, now time.Time) (bool, error) {
	return p.store.ClaimGoogleSessionPublication(ctx, secret, by, claim, digest, verified, now)
}

func (p publicationState) Resolve(ctx context.Context, secret, claim string, against, verified int64, now time.Time) error {
	return p.store.ResolveGoogleSessionPublication(ctx, secret, claim, against, verified, now)
}

func (p publicationState) Refuse(ctx context.Context, secret, claim string, against int64, now time.Time) error {
	return p.store.RefuseGoogleSessionIntent(ctx, secret, claim, against, now)
}

// sessionKeySets publishes the verification keys of each google-session secret
// BROKER_GOOGLE_SESSION_JWKS names a destination for: at the broker's start, after a reread of
// such a secret, and at each policy refresh, which is what finds a check this process missed
// without a schedule of its own. It writes only on a difference.
type sessionKeySets struct {
	publisher    jwkspublish.Publisher
	destinations map[string]config.GoogleSessionPublication
	keyVersions  map[string]string
	secrets      secretstore.Store
	log          *slog.Logger

	publishing sync.Mutex

	mu          sync.Mutex
	unpublished map[string]struct{}
}

// newSessionKeySets is nil where BROKER_GOOGLE_SESSION_JWKS names no destination: the broker then
// publishes nothing and opens no Secret Manager client.
func newSessionKeySets(cfg config.Config, keys jwkspublish.PublicKeys, versions jwkspublish.Versions, secretStore secretstore.Store, st *store.Store, replica string, registry *metrics.Registry, log *slog.Logger) *sessionKeySets {
	if len(cfg.GoogleSessionJWKS) == 0 {
		return nil
	}
	sets := &sessionKeySets{
		destinations: cfg.GoogleSessionJWKS,
		keyVersions:  cfg.GoogleSessionSecrets,
		secrets:      secretStore,
		log:          log,
		unpublished:  map[string]struct{}{},
	}
	sets.publisher = jwkspublish.Publisher{
		Keys: keys, Secrets: versions, State: publicationState{store: st}, Replica: replica,
	}
	registry.NewGaugeSetFunc("broker_google_session_key_sets_unpublished",
		"Google session secrets whose verification keys this broker could not publish at its last try, one series of value 1 each, by the secret's name. A series stands until a publication succeeds, including one whose add may have landed and which no evidence has settled.",
		sets.samples)
	return sets
}

func (s *sessionKeySets) samples() []metrics.GaugeSample {
	s.mu.Lock()
	defer s.mu.Unlock()
	samples := make([]metrics.GaugeSample, 0, len(s.unpublished))
	for _, name := range slices.Sorted(maps.Keys(s.unpublished)) {
		samples = append(samples, metrics.GaugeSample{Labels: [][2]string{{"secret", name}}, Value: 1})
	}
	return samples
}

// PublishAll publishes every destination once, which the start does and each policy refresh
// repeats. A refresh that finds nothing changed writes nothing.
func (s *sessionKeySets) PublishAll(ctx context.Context, current *policy.Current) {
	if s == nil {
		return
	}
	for _, name := range slices.Sorted(maps.Keys(s.destinations)) {
		s.publish(ctx, current, name)
	}
}

// PublishEvery repeats PublishAll on the policy's own refresh interval, so a publication this
// process could not finish is tried again without a second schedule.
func (s *sessionKeySets) PublishEvery(ctx context.Context, current *policy.Current, every time.Duration) {
	if s == nil {
		return
	}
	ticks := time.NewTicker(every)
	defer ticks.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticks.C:
			s.PublishAll(ctx, current)
		}
	}
}

// AfterReread is next with a publication of name's keys after a reread of it that ran, so a stored
// value whose key id or key version moved does not leave published keys describing a key the
// broker no longer signs with. The publication runs beside the listener, which goes on serving
// other rereads while Cloud KMS and Secret Manager answer.
func (s *sessionKeySets) AfterReread(next func(context.Context, string) error, serving context.Context, current *policy.Current) func(context.Context, string) error {
	if s == nil {
		return next
	}
	return func(ctx context.Context, name string) error {
		err := next(ctx, name)
		if _, published := s.destinations[name]; err == nil && published {
			go s.publish(serving, current, name)
		}
		return err
	}
}

// AfterRereadHere publishes name's keys after this pod's own reread of it, which
// api.Deps.NotifyReread runs once that reread has merged.
func (s *sessionKeySets) AfterRereadHere(serving context.Context, current *policy.Current, name string) {
	if s == nil {
		return
	}
	if _, published := s.destinations[name]; published {
		go s.publish(serving, current, name)
	}
}

func (s *sessionKeySets) publish(ctx context.Context, current *policy.Current, name string) {
	s.publishing.Lock()
	defer s.publishing.Unlock()
	publication, err := s.publication(ctx, current, name)
	if err == nil {
		publisher := s.publisher
		publisher.Recheck = s.recheck(current, name, publication)
		var receipt jwkspublish.Receipt
		if receipt, err = publisher.Publish(ctx, publication); err == nil {
			s.note(name, true)
			s.log.Info(KeySetVerifiedMessage, "secret", name, "destination", receipt.Secret,
				"version", receipt.Number, "outcome", receipt.Outcome.String(), "keys", receipt.Keys)
			return
		}
	}
	s.note(name, false)
	s.log.Error(KeySetUnpublishedMessage, "secret", name, "error", err)
}

func (s *sessionKeySets) note(name string, published bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if published {
		delete(s.unpublished, name)
		return
	}
	s.unpublished[name] = struct{}{}
}

// recheck reads the deployment again under one publication: the publisher calls it before it adds
// a version and again before it reports a receipt, so a binding that moved underneath neither
// adds a version nor certifies one. It is bound per publication, because the publication in hand
// is what it compares against.
func (s *sessionKeySets) recheck(current *policy.Current, name string, publishing jwkspublish.Publication) func(context.Context, jwkspublish.Publication) error {
	return func(ctx context.Context, _ jwkspublish.Publication) error {
		again, err := s.publication(ctx, current, name)
		if err != nil {
			return err
		}
		if again.Secret != publishing.Secret || !slices.Equal(again.Pairs, publishing.Pairs) {
			return fmt.Errorf("%s now publishes other keys, or publishes them elsewhere, than this publication read", name)
		}
		return nil
	}
}

// publication is what name publishes: its destination, the configured verification keys, and the
// check that the deployment still signs with a key those keys hold. It reads the stored value for
// the key id, as a mint does, and refuses where the stored key version and the configured binding
// disagree, since the broker would then publish keys for a key it refuses to sign with.
func (s *sessionKeySets) publication(ctx context.Context, current *policy.Current, name string) (jwkspublish.Publication, error) {
	served, serves := current.Get().Secrets[name]
	if !serves {
		return jwkspublish.Publication{}, fmt.Errorf("the policy serves no secret named %s", name)
	}
	secretType, source, minted, err := policy.ParseTypeSource(served.Source)
	switch {
	case err != nil:
		return jwkspublish.Publication{}, err
	case !minted || secretType != policy.TypeGoogleSession:
		return jwkspublish.Publication{}, fmt.Errorf("%s is served as %q, not as a %s secret", name, secretType, policy.TypeGoogleSession)
	}
	stored, err := s.secrets.Read(ctx, source, secretstore.ReadOptions{})
	if err != nil {
		return jwkspublish.Publication{}, err
	}
	value, err := secrets.ParseValue(policy.TypeGoogleSession, stored)
	if err != nil {
		return jwkspublish.Publication{}, err
	}
	bound := s.keyVersions[name]
	if value.GoogleSession.KeyVersion != bound {
		return jwkspublish.Publication{}, fmt.Errorf("%s stores the key version %s and BROKER_GOOGLE_SESSION_SECRETS binds %s, so no mint signs with either", name, value.GoogleSession.KeyVersion, bound)
	}
	published := s.destinations[name]
	pairs := make([]jwkspublish.Pair, 0, len(published.Keys))
	signing := false
	for _, key := range published.Keys {
		pairs = append(pairs, key)
		signing = signing || (key.Kid == value.GoogleSession.Kid && key.KeyVersion == bound)
	}
	if !signing {
		return jwkspublish.Publication{}, fmt.Errorf("%s signs with %s under the key id %s, which BROKER_GOOGLE_SESSION_JWKS does not publish, so nothing would verify what it signs", name, bound, value.GoogleSession.Kid)
	}
	return jwkspublish.Publication{Name: name, Secret: published.Secret, Pairs: pairs}, nil
}
