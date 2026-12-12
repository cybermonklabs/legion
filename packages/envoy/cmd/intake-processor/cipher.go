package main

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/internal/intake/github"
	"github.com/sjawhar/envoy/internal/intake/processor"
)

// podEnrollment publishes complete signers atomically. A broker outage holds the grant loops,
// not receipt processing, readiness or shutdown; no request uses a partially enrolled identity.
type podEnrollment struct {
	key *ecdsa.PrivateKey
	// podTokenFile is the file AGENT_SECRETS_POD_TOKEN_FILE names (processor.PodTokenFileSetting):
	// the token for the broker's pod audience, read again before each enrollment and renewal.
	podTokenFile string
	session      *cipherclient.SessionClient
	current      atomic.Pointer[cipherclient.KeySigner]
}

// processorCipher is the processor's route to Cipher and its pod enrollment, which enrolls and
// renews with the token for the broker's pod audience that AGENT_SECRETS_POD_TOKEN_FILE names, and
// never with the exchange token its Dispatch credential trades (processorDispatchCredential).
func processorCipher(values processor.Values) (*github.Cipher, *podEnrollment, error) {
	getenv := settingsGetenv(values)
	key, err := cipherclient.MachineKey(getenv)
	if err != nil {
		return nil, nil, err
	}
	e := &podEnrollment{key: key, podTokenFile: values.PodTokenFile}
	route := github.NewCipher(cipheraddr.New(getenv(cipherclient.BrokerURLVar)), e, "")
	e.session = route.Session
	return route, e, nil
}

// processorDispatchCredential is the processor's credential at Dispatch (github.DispatchCredential):
// the identity AGENT_SECRETS_MACHINE_IDENTITY names, which trades the token for the broker's
// exchange audience that AGENT_SECRETS_MACHINE_TOKEN_FILE names, and never the pod token its
// enrollment presents.
func processorDispatchCredential(values processor.Values, logger *slog.Logger) (*cipherclient.Client, error) {
	return github.DispatchCredential(settingsGetenv(values), logger)
}

// settingsGetenv answers each row of processor.Settings the environment set, as os.Getenv would,
// and "" for every other name.
func settingsGetenv(values processor.Values) func(string) string {
	return func(name string) string { value, _ := values.Lookup(name); return value }
}

func (e *podEnrollment) EnrollmentID() string {
	if signer := e.current.Load(); signer != nil {
		return signer.EnrollmentID
	}
	return ""
}

func (e *podEnrollment) Sign(method, target string) (string, error) {
	if signer := e.current.Load(); signer != nil {
		return signer.Sign(method, target)
	}
	return "", cipherclient.ErrNoGrant
}

func (e *podEnrollment) SignRequestObject(audience cipheraddr.Address, names []string, reason string, lifetime *int, locations []string) (string, error) {
	return (&cipherclient.KeySigner{Key: e.key}).SignRequestObject(audience, names, reason, lifetime, locations)
}

// run retries enrollment independently of the grant keepers and renews its lease halfway to its
// stated expiry. Each enrollment and each renewal reads the pod token again (processor.PodToken),
// since the kubelet rewrites it in place.
func (e *podEnrollment) run(ctx context.Context, logger *slog.Logger) {
	backoff := 5 * time.Second
	logged := false
	for ctx.Err() == nil {
		token, err := processor.PodToken(e.podTokenFile)
		var expires time.Time
		if err == nil {
			if signer := e.current.Load(); signer == nil {
				var enrolled *cipherclient.KeySigner
				enrolled, expires, err = e.session.EnrollPod(ctx, e.key, token, name, nil)
				if err == nil {
					e.current.Store(enrolled)
				}
			} else {
				expires, err = e.session.RenewEnrollment(ctx, signer, signer.EnrollmentID, token)
				if cipherclient.EnrollmentNotLive(err) {
					e.current.Store(nil)
				}
			}
		}
		var wait time.Duration
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			if !logged {
				logger.Error("processor Cipher enrollment unavailable", "error", err)
				logged = true
			}
			wait = enrollmentRetryWait(err, backoff)
			backoff = min(2*backoff, github.MaxRetry)
		} else {
			logged = false
			backoff = 5 * time.Second
			wait = max(time.Until(expires)/2, time.Second)
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

// enrollmentRetryWait is how long the enrollment waits before it tries again after err: its own
// backoff, or, where the broker answered 503 and asked for a wait (cipherclient.APIError.RetryAfter,
// which it asks for while it cannot read the key set of the token's issuer), at least that wait, so
// the broker is not called again sooner than it asked.
func enrollmentRetryWait(err error, backoff time.Duration) time.Duration {
	var refused *cipherclient.APIError
	if errors.As(err, &refused) {
		return max(backoff, refused.RetryAfter)
	}
	return backoff
}
