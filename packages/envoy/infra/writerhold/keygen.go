package writerhold

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"maps"
	"time"

	"github.com/sjawhar/envoy/infra/seed"
)

// PublicKeyAnnotation is the annotation of a signing key's secret that records the key's public
// half, as BROKER_NATS_HOLD_SIGNING_KEYS takes it, for a reader that may not read the private half.
const PublicKeyAnnotation = "envoy-hold-public-key"

const (
	// keygenDeadline bounds the key store's calls of one try.
	keygenDeadline = 60 * time.Second
	// A new IAM grant takes "typically 2 minutes, potentially 7 minutes or longer" to apply
	// (https://docs.cloud.google.com/iam/docs/access-change-propagation).
	keygenAdmissionEvery = 15 * time.Second
	keygenAdmissionBound = 10 * time.Minute

	keygenOnceMore = "when both runs have ended, run hold keygen again: only its exit 0 says that the served key is the recorded one"
)

// keygen makes the operator's hold signing key: an Ed25519 pair, whose private half, the seed as
// unpadded base64url, it adds as the secret's first version once the public half is recorded as the
// secret's PublicKeyAnnotation. It prints the public half alone. Where the served version, which
// signingKey signs with, is the recorded half's key it writes nothing and succeeds, so a run whose add
// had no answer is run again. Where it is not, or no half is recorded, it writes nothing and fails.
// So it does where the secret serves nothing and has a version 1.
//
// Its first call alone is tried again while the store does not admit the identity
// (seed.ErrNotAdmitted), as before a new grant applies.
func keygen(ctx context.Context, store KeyStore, secret string, stdout, stderr io.Writer) error {
	first := time.Now()
	for {
		try, cancel := context.WithTimeout(ctx, keygenDeadline)
		held, err := store.Annotations(try, secret)
		if err == nil {
			err = makeKey(try, store, secret, held, stdout, stderr)
			cancel()
			return err
		}
		// A token fetch that the deadline cut short is ErrNotAdmitted too, and is a store that does
		// not answer.
		again := errors.Is(err, seed.ErrNotAdmitted) && try.Err() == nil &&
			time.Since(first)+keygenAdmissionEvery <= keygenAdmissionBound
		cancel()
		if !again {
			return fmt.Errorf("read the recorded public half of %s: %w; nothing was written", secret, err)
		}
		fmt.Fprintf(stderr, "envoy-infra hold keygen: %v; a new grant can take minutes to apply, so this run asks again in %s\n",
			err, keygenAdmissionEvery)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(keygenAdmissionEvery):
		}
	}
}

// makeKey is keygen on a store that admits it, whose secret's annotations read as held.
func makeKey(ctx context.Context, store KeyStore, secret string, held seed.Annotations, stdout, stderr io.Writer) error {
	served, existing, err := store.Current(ctx, secret)
	if err == nil {
		return matchKey(secret, served, held.Values[PublicKeyAnnotation], existing, stdout, stderr)
	}
	if !errors.Is(err, seed.ErrNotServed) {
		return fmt.Errorf("read the served version of %s: %w; nothing was written", secret, err)
	}
	added, err := store.HoldsFirst(ctx, secret)
	if err != nil {
		return fmt.Errorf("look for version 1 of %s: %w; nothing was written", secret, err)
	}
	if added {
		return fmt.Errorf("%s has a version 1 and does not serve it yet, which can take hours after its add; nothing was written; run hold keygen again", secret)
	}
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	seedBytes := private.Seed()
	value := []byte(base64.RawURLEncoding.EncodeToString(seedBytes))
	clear(seedBytes)
	defer clear(value)
	clear(private)
	half := base64.RawURLEncoding.EncodeToString(public)
	if _, err := fmt.Fprintln(stdout, half); err != nil {
		return fmt.Errorf("print the public half of %s: %w; nothing was written", secret, err)
	}
	if err := recordHalf(ctx, store, secret, held, half); err != nil {
		return err
	}
	version, err := store.Put(ctx, secret, value)
	if errors.Is(err, seed.ErrOvertaken) {
		// err advises `seed generate`, whose secret records no public half.
		return fmt.Errorf("version %s of %s was written, not version 1: %w; %s", version, secret, seed.ErrOvertaken, keygenOnceMore)
	}
	if err != nil {
		return fmt.Errorf("add the signing key to %s: %w", secret, err)
	}
	// Two runs at once can each find no version, and the later record then names a key that is not
	// the served one.
	after, err := store.Annotations(ctx, secret)
	if err != nil {
		return fmt.Errorf("version %s of %s was written, but its recorded public half could not be read back: %w; run hold keygen again", version, secret, err)
	}
	if after.Values[PublicKeyAnnotation] != half {
		return fmt.Errorf("version %s of %s was written, but another hold keygen recorded another key's public half since; %s", version, secret, keygenOnceMore)
	}
	fmt.Fprintf(stderr, "envoy-infra hold keygen: recorded the public half on %s and wrote version %s; the public half is on standard output\n", secret, version)
	return nil
}

// matchKey succeeds, and prints the public half, only where existing, the version that secret
// serves, is the key whose public half is recorded.
func matchKey(secret, version, recorded string, existing []byte, stdout, stderr io.Writer) error {
	key, err := parseSigningKey(secret+"'s served version", existing)
	if err != nil {
		return fmt.Errorf("%w; nothing was written", err)
	}
	half := base64.RawURLEncoding.EncodeToString(key.Public().(ed25519.PublicKey))
	clear(key)
	switch recorded {
	case half:
	case "":
		return fmt.Errorf("%s serves version %s, and its annotation %s records no public half; nothing was written", secret, version, PublicKeyAnnotation)
	default:
		return fmt.Errorf("%s serves version %s, and its annotation %s records another key's public half; nothing was written", secret, version, PublicKeyAnnotation)
	}
	if _, err := fmt.Fprintln(stdout, half); err != nil {
		return fmt.Errorf("print the public half of %s: %w; nothing was written", secret, err)
	}
	fmt.Fprintf(stderr, "envoy-infra hold keygen: version %s of %s is the recorded public half's key, so nothing was written; the public half is on standard output\n", version, secret)
	return nil
}

// recordHalf records half beside secret's other annotations, which held read. half is new to this
// run, so where the write's answer is an error, a read that finds half there proves the write landed.
func recordHalf(ctx context.Context, store KeyStore, secret string, held seed.Annotations, half string) error {
	values := maps.Clone(held.Values)
	if values == nil {
		values = map[string]string{}
	}
	values[PublicKeyAnnotation] = half
	err := store.SetAnnotations(ctx, secret, seed.Annotations{Values: values, ETag: held.ETag})
	if err == nil {
		return nil
	}
	now, readErr := store.Annotations(ctx, secret)
	if readErr != nil {
		return fmt.Errorf("record the public half on %s: %w; reading it back: %w; no version was added", secret, err, readErr)
	}
	if now.Values[PublicKeyAnnotation] != half {
		return fmt.Errorf("record the public half on %s: %w; no version was added", secret, err)
	}
	return nil
}
