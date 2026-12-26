package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/googlesessionkeys"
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
	// KeySetSupersededMessage is logged by a replica that errOtherPublication stopped.
	KeySetSupersededMessage = "broker: this replica's Google session verification keys are not what the deployment intends"
)

// errOtherPublication heads the refusal of a replica configured for another key set, or another
// destination, than the deployment now intends. A rollout makes one of each pod it has yet to
// replace, because the kubelet rewrites the projected file under them.
var errOtherPublication = errors.New("this replica is configured for another publication")

// errOtherCommit heads the refusal of a publication that another deployment of the same key set
// overtook, so that its receipt would name a deployment no longer in force.
var errOtherCommit = errors.New("another deployment of this key set landed during this publication")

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
		By: held.By, At: held.At,
	}, err
}

func (p publicationState) Claim(ctx context.Context, secret, by, claim string, digest []byte, verified int64, now time.Time, recheck func(context.Context) error) (bool, error) {
	return p.store.ClaimGoogleSessionPublication(ctx, secret, by, claim, digest, verified, now, recheck)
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
// without a schedule of its own. It adds a version only on a difference.
type sessionKeySets struct {
	publisher    jwkspublish.Publisher
	destinations map[string]config.GoogleSessionPublication
	keyVersions  map[string]string
	secrets      secretstore.Store
	// deployment is the path BROKER_GOOGLE_SESSION_DEPLOYMENT names. Every publication reads
	// that file again, because the kubelet rewrites a projected file in place and a replica
	// holding what it read at its start would answer for a deployment that no longer exists.
	deployment string
	log        *slog.Logger

	publishing sync.Mutex

	mu          sync.Mutex
	unpublished map[string]struct{}
	// verified is what this replica can still confirm for each secret: the version it read back,
	// where, and the digest of the key set that version holds. A confirmation of the destination
	// or the key set before names the one before, so it matches no alert written for this one.
	verified map[string]confirmation
}

type confirmation struct {
	googlesessionkeys.KeySet
	version string
	// at is when this replica last read the set back. The series carries it as its value, so a
	// replica that is still scraped while it has stopped checking exports an ageing timestamp
	// rather than a standing 1. Absence of scrapes and staleness of a value are different, and
	// only the second catches a process that is up and no longer confirming.
	at time.Time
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
		deployment:   cfg.GoogleSessionDeployment,
		log:          log,
		unpublished:  map[string]struct{}{},
		verified:     map[string]confirmation{},
	}
	sets.publisher = jwkspublish.Publisher{
		Keys: keys, Secrets: versions, State: publicationState{store: st}, Replica: replica,
	}
	registry.NewGaugeSetFunc("broker_google_session_key_sets_unpublished",
		"Google session secrets whose verification keys this broker could not publish at its last try, one series of value 1 each, by the secret's name. A series stands until a publication succeeds, including one whose add may have landed and which no evidence has settled.",
		sets.samples)
	registry.NewGaugeSetFunc("broker_google_session_key_sets_verified_seconds",
		"Google session secrets whose verification keys this replica published and read back by number, one series each carrying the unix second of that confirmation as its value, by the secret's name, the destination and version it confirmed and the digest of the key set that version holds. What an alert watches is a configured destination with no series on any replica, or a newest value older than two refresh intervals: a count of failures cannot see a replica that stopped reporting, and one replica failing while another confirms is not a destination nobody confirms.",
		sets.confirmations)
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

// confirmations is one series per secret this replica has confirmed, labelled with the
// destination and version it read back and the digest of the key set that version holds. A secret
// it has never confirmed, or has stopped confirming, has no series at all, which is what lets an
// alert tell an absent publisher from a healthy one rather than read a missing failure as success.
// The destination and the digest keep a confirmation of what was published before from answering
// for what is intended now.
func (s *sessionKeySets) confirmations() []metrics.GaugeSample {
	s.mu.Lock()
	defer s.mu.Unlock()
	samples := make([]metrics.GaugeSample, 0, len(s.verified))
	for _, name := range slices.Sorted(maps.Keys(s.verified)) {
		held := s.verified[name]
		samples = append(samples, metrics.GaugeSample{
			Labels: [][2]string{{"secret", name}, {"destination", held.Destination}, {"version", held.version}, {"pairs", held.Pairs}},
			Value:  held.at.Unix(),
		})
	}
	return samples
}

// PublishAll publishes every destination once, which the start does and each policy refresh
// repeats. A refresh that finds nothing changed adds no version.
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

// AfterRereadHere is what api.Deps.NotifyReread runs once this pod's own reread of name has merged.
func (s *sessionKeySets) AfterRereadHere(serving context.Context, current *policy.Current, name string) {
	if s == nil {
		return
	}
	if _, published := s.destinations[name]; published {
		go s.publish(serving, current, name)
	}
}

// publish is one attempt, which ends within the publisher's timeout whatever does not answer: the
// first read of the stored value counts, and so do the wait for the claim's lock and the recheck
// under it, which hold a database connection.
func (s *sessionKeySets) publish(ctx context.Context, current *policy.Current, name string) {
	s.publishing.Lock()
	defer s.publishing.Unlock()
	ctx, cancel := context.WithTimeout(ctx, cmp.Or(s.publisher.Timeout, jwkspublish.DefaultTimeout))
	defer cancel()
	publication, err := s.publication(ctx, current, name)
	if err == nil {
		publisher := s.publisher
		publisher.Recheck = s.recheck(current, name, publication)
		var receipt jwkspublish.Receipt
		if receipt, err = publisher.Publish(ctx, publication); err == nil {
			s.note(name, confirmation{version: receipt.Number, KeySet: keySetOf(publication), at: time.Now()})
			s.log.Info(KeySetVerifiedMessage, "secret", name, "destination", receipt.Secret,
				"version", receipt.Number, "revision", receipt.Revision,
				"outcome", receipt.Outcome.String(), "keys", receipt.Keys)
			return
		}
	}
	switch {
	case errors.Is(err, jwkspublish.ErrElsewhere):
		// The replica holding the claim is publishing. Counting this as a failure would raise the
		// failed-check alert on every key-set change.
		s.log.Info("broker: another replica is publishing these Google session verification keys", "secret", name)
		return
	case errors.Is(err, errOtherPublication):
		// Nothing failed. A key set that no replica comes to confirm raises the other alert.
		s.retire(name)
		s.log.Info(KeySetSupersededMessage, "secret", name, "error", err)
		return
	case errors.Is(err, errOtherCommit):
		// Nothing failed, and what the deployment publishes is what this replica answered for
		// before. The next check certifies it under the new commit.
		s.log.Info("broker: a deployment landed while these Google session verification keys were being published", "secret", name, "error", err)
		return
	}
	s.note(name, confirmation{})
	s.log.Error(KeySetUnpublishedMessage, "secret", name, "error", err)
}

// note records what this replica can and cannot confirm. A failure drops the confirmation as well
// as raising the failure, so a replica that published once and has since stopped confirming does
// not keep answering for a destination it no longer verifies.
func (s *sessionKeySets) note(name string, held confirmation) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if held.version != "" {
		delete(s.unpublished, name)
		s.verified[name] = held
		return
	}
	delete(s.verified, name)
	s.unpublished[name] = struct{}{}
}

// keySetOf is what a deployment's file must name for pub, and what a confirmation of pub names.
func keySetOf(pub jwkspublish.Publication) googlesessionkeys.KeySet {
	return googlesessionkeys.KeySet{Destination: pub.Secret, Pairs: googlesessionkeys.Digest(pub.Pairs)}
}

// retire leaves this replica answering for neither: it confirms no key set and has failed at none.
func (s *sessionKeySets) retire(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.verified, name)
	delete(s.unpublished, name)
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
		if again.Revision != publishing.Revision {
			return fmt.Errorf("%w: %s was configured by the deployment %s when this publication began and %s now names %s", errOtherCommit, name, publishing.Revision, s.deployment, again.Revision)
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
	pairs := make([]googlesessionkeys.Pair, 0, len(published.Keys))
	signing := false
	for _, key := range published.Keys {
		pairs = append(pairs, key)
		signing = signing || (key.Kid == value.GoogleSession.Kid && key.KeyVersion == bound)
	}
	if !signing {
		return jwkspublish.Publication{}, fmt.Errorf("%s signs with %s under the key id %s, which BROKER_GOOGLE_SESSION_JWKS does not publish, so nothing would verify what it signs", name, bound, value.GoogleSession.Kid)
	}
	pub := jwkspublish.Publication{Name: name, Secret: published.Secret, Pairs: pairs}
	if pub.Revision, err = s.revision(name, keySetOf(pub)); err != nil {
		return jwkspublish.Publication{}, err
	}
	return pub, nil
}

// revision is the deployment commit this publication carries, read from the projected file at
// every publication. The file is never held between publications: the kubelet rewrites it in
// place, so a replica reading its own copy would certify a deployment that no longer exists.
// It refuses where the file names another key set or another destination than this replica is
// configured with, which is how a replica whose environment is the one before is kept from
// certifying, under the new commit, what the new deployment no longer publishes.
func (s *sessionKeySets) revision(name string, configured googlesessionkeys.KeySet) (string, error) {
	raw, err := os.ReadFile(s.deployment)
	if err != nil {
		return "", fmt.Errorf("read the deployment %s publishes under, which BROKER_GOOGLE_SESSION_DEPLOYMENT names: %w", name, err)
	}
	deployed, err := googlesessionkeys.ParseDeployment(raw)
	if err != nil {
		return "", fmt.Errorf("%s holds no {\"commit\",\"publications\"} document: %w", s.deployment, err)
	}
	if !googlesessionkeys.ValidCommit(deployed.Commit) {
		return "", fmt.Errorf("%s names the commit %q, which is no 40-character lowercase hexadecimal commit, so no receipt could name the deployment that configured these keys", s.deployment, deployed.Commit)
	}
	intended, named := deployed.Publications[name]
	if !named {
		return "", fmt.Errorf("%s, at the commit %s, names no key set for %s, so this deployment publishes nothing for it", s.deployment, deployed.Commit, name)
	}
	if intended != configured {
		return "", fmt.Errorf("%w: %s, at the commit %s, intends the key set %s at %q for %s and this replica is configured for %s at %s, so publishing now would certify what that deployment did not configure", errOtherPublication, s.deployment, deployed.Commit, intended.Pairs, intended.Destination, name, configured.Pairs, configured.Destination)
	}
	return deployed.Commit, nil
}
