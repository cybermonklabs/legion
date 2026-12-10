package main

import (
	"context"
	"crypto/ecdsa"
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
	key     *ecdsa.PrivateKey
	source  cipherclient.Source
	session *cipherclient.SessionClient
	current atomic.Pointer[cipherclient.KeySigner]
}

func processorCipher(values processor.Values) (*github.Cipher, *podEnrollment, error) {
	getenv := func(name string) string { value, _ := values.Lookup(name); return value }
	key, err := cipherclient.MachineKey(getenv)
	if err != nil {
		return nil, nil, err
	}
	source, err := cipherclient.MachineIdentity(getenv)
	if err != nil {
		return nil, nil, err
	}
	e := &podEnrollment{key: key, source: source}
	route := github.NewCipher(cipheraddr.New(getenv(cipherclient.BrokerURLVar)), e, "")
	e.session = route.Session
	return route, e, nil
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
// stated expiry. Each retry rereads the projected token, which kubelet rotates in place.
func (e *podEnrollment) run(ctx context.Context, logger *slog.Logger) {
	backoff := 5 * time.Second
	logged := false
	for ctx.Err() == nil {
		token, _, err := e.source.Token(ctx)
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
		wait := backoff
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			if !logged {
				logger.Error("processor Cipher enrollment unavailable", "error", err)
				logged = true
			}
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
