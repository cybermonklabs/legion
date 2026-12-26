package main

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/jwkspublish"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/metrics"
)

const (
	// KeySetPublishedMessage is logged once for each version a publication adds.
	KeySetPublishedMessage = "google session key set published"
	// KeySetUnpublishedMessage is logged for each publication that failed. Its secret stays as it
	// was, so a reader of that secret goes on verifying with the key set it already holds, and
	// broker_google_session_key_sets_unpublished holds a series for the secret until a later
	// publication succeeds.
	KeySetUnpublishedMessage = "broker: the key set of a google-session secret was not published"
)

// googleSessionIssue is what BROKER_GOOGLE_SESSION_ISSUE admits, as the minter reads it. It is
// nil where the setting names nothing, which issues no assertion of any secret: the minter's gate
// is a list of what a reviewed change allowed, not a default anything falls through.
//
// The pin each entry carries is the reviewed version of the published verification keys. It is
// not read here: the publisher writes those keys whatever this setting says, because publishing a
// key verifies assertions rather than issuing them, and a deployment that could not publish could
// never obtain the receipt a reviewer pins.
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

// sessionKeySets publishes the public key set of each google-session secret
// BROKER_GOOGLE_SESSION_JWKS names a destination for: at the broker's start, and again after a
// reread of such a secret, which is the one way its key version or key id changes without a
// restart. One publication runs at a time, so two cannot both read the newest stored version and
// both add one.
type sessionKeySets struct {
	publisher    jwkspublish.Publisher
	destinations map[string]string
	keyVersions  map[string]string
	secrets      secretstore.Store
	log          *slog.Logger

	publishing sync.Mutex

	mu          sync.Mutex
	unpublished map[string]struct{}
}

// newSessionKeySets is nil where BROKER_GOOGLE_SESSION_JWKS names no destination: the broker then
// publishes nothing and opens no Secret Manager client.
func newSessionKeySets(cfg config.Config, keys jwkspublish.PublicKeys, store jwkspublish.Versions, secretStore secretstore.Store, registry *metrics.Registry, log *slog.Logger) *sessionKeySets {
	if len(cfg.GoogleSessionJWKS) == 0 {
		return nil
	}
	sets := &sessionKeySets{
		publisher:    jwkspublish.Publisher{Keys: keys, Secrets: store},
		destinations: cfg.GoogleSessionJWKS,
		keyVersions:  cfg.GoogleSessionSecrets,
		secrets:      secretStore,
		log:          log,
		unpublished:  map[string]struct{}{},
	}
	registry.NewGaugeSetFunc("broker_google_session_key_sets_unpublished",
		"Google session secrets whose public key set the broker could not publish at its last try, one series of value 1 each, by the secret's name.",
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

// PublishAll publishes every destination once, which is what the broker's start does.
func (s *sessionKeySets) PublishAll(ctx context.Context, current *policy.Current) {
	if s == nil {
		return
	}
	for _, name := range slices.Sorted(maps.Keys(s.destinations)) {
		s.publish(ctx, current, name)
	}
}

// AfterReread is next with a publication of name's key set after a reread of it that ran, so a
// stored value whose key version or key id moved does not leave a published key set describing a
// key the broker no longer signs with. The publication runs beside the listener, which goes on
// serving other rereads while Cloud KMS and Secret Manager answer.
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

// AfterRereadHere publishes name's key set after this pod's own reread of it, which
// api.Deps.NotifyReread runs once that reread has merged. It publishes beside the request, which
// is answered already, so Cloud KMS and Secret Manager hold no caller.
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
	binding, err := s.binding(ctx, current, name)
	if err == nil {
		var outcome jwkspublish.Outcome
		if outcome, err = s.publisher.Publish(ctx, binding); err == nil {
			s.note(name, true)
			if outcome == jwkspublish.Added {
				s.log.Info(KeySetPublishedMessage, "secret", name, "key_version", binding.KeyVersion,
					"kid", binding.Kid, "destination", binding.Secret)
			}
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

// binding reads name's stored value for the key id the broker signs its assertions with. The
// stored value and BROKER_GOOGLE_SESSION_SECRETS must name the same key version, as a mint
// requires, or the broker would publish a key set for a key it refuses to sign with.
func (s *sessionKeySets) binding(ctx context.Context, current *policy.Current, name string) (jwkspublish.Binding, error) {
	served, serves := current.Get().Secrets[name]
	if !serves {
		return jwkspublish.Binding{}, fmt.Errorf("the policy serves no secret named %s", name)
	}
	secretType, source, minted, err := policy.ParseTypeSource(served.Source)
	switch {
	case err != nil:
		return jwkspublish.Binding{}, err
	case !minted || secretType != policy.TypeGoogleSession:
		return jwkspublish.Binding{}, fmt.Errorf("%s is served as %q, not as a %s secret", name, secretType, policy.TypeGoogleSession)
	}
	stored, err := s.secrets.Read(ctx, source, secretstore.ReadOptions{})
	if err != nil {
		return jwkspublish.Binding{}, err
	}
	value, err := secrets.ParseValue(policy.TypeGoogleSession, stored)
	if err != nil {
		return jwkspublish.Binding{}, err
	}
	bound := s.keyVersions[name]
	if value.GoogleSession.KeyVersion != bound {
		return jwkspublish.Binding{}, fmt.Errorf("%s stores the key version %s and BROKER_GOOGLE_SESSION_SECRETS binds %s, so no mint signs with either", name, value.GoogleSession.KeyVersion, bound)
	}
	return jwkspublish.Binding{Name: name, KeyVersion: bound, Kid: value.GoogleSession.Kid, Secret: s.destinations[name]}, nil
}
