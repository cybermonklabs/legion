package main

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/helper"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/clock"
)

type proofSigner interface {
	Sign(method, url string) (string, error)
}

type Signer interface {
	proofSigner
	SignRequestObject(audience cipheraddr.Address, names []string, reason string, lifetimeSeconds *int, locations []string) (string, error)
}

// fileSigner signs with the key and enrollment id an agent box or pod keeps under
// AGENT_SECRETS_KEY_DIR.
//
// register is how this session is made again when the broker says the enrollment stale is not
// live, and it answers the key and the enrollment id to sign with from then on. It is set for the
// two sessions this command registers itself — a person's sign-in on this box, which registers
// its box key again, and a machine that proves an identity of its own, which registers a key of
// its own each time (machineReregister) — and nil for every other, a box or pod its launcher
// enrolled above all: that enrollment is the launcher's to make again, and registering one here
// would leave the launcher's own key dir naming a session the launcher never made.
//
// person is the person whose sign-in this signer is, and "" for every other: a sign-in's signer
// is the one whose enrollment the command keeps renewed while it is in use (keepSignIn).
type fileSigner struct {
	key          *ecdsa.PrivateKey
	enrollmentID string
	register     func(ctx context.Context, stale string) (*ecdsa.PrivateKey, string, error)
	person       string
}

func (f *fileSigner) Sign(method, url string) (string, error) {
	return proof.Sign(f.key, f.enrollmentID, method, url, time.Now())
}

func (f *fileSigner) Reenroll(ctx context.Context) error {
	if f.register == nil {
		return errors.New("nothing here can register this session again: its enrollment is its launcher's to make")
	}
	key, id, err := f.register(ctx, f.enrollmentID)
	if err != nil {
		return err
	}
	f.key, f.enrollmentID = key, id
	return nil
}

func (f *fileSigner) SignRequestObject(audience cipheraddr.Address, names []string, reason string, lifetimeSeconds *int, locations []string) (string, error) {
	return record.Sign(f.key, audience.Raw(), record.SecretDetails(names, locations), reason, "", lifetimeSeconds, time.Now())
}

type helperSigner struct {
	sock string
	ctx  context.Context
}

var errNoCredential = errors.New("this machine's agent-secrets-helper holds no credential at the secrets broker")

type noCredentialError struct{ helper string }

func (e *noCredentialError) Error() string {
	return errNoCredential.Error() + " (the helper: " + e.helper + ")"
}

func (e *noCredentialError) Is(target error) bool { return target == errNoCredential }

func (e *noCredentialError) sessionLine() string {
	return errNoCredential.Error() + "; not an agent session (the helper: " + e.helper + ")"
}

func noCredential(resp helper.Response) *noCredentialError {
	return &noCredentialError{helper: resp.Error}
}

type helperAnswer struct {
	sock  string
	there bool
	resp  helper.Response
	err   error
}

func (a helperAnswer) answered() bool { return a.there && a.err == nil }

func probeHelper(clk clock.Clock) helperAnswer {
	sock, _ := helperSocket()
	if !exists(sock) {
		return helperAnswer{sock: sock}
	}
	ctx, cancel := clk.WithTimeout(context.Background(), identityDeadline)
	defer cancel()
	resp, err := helper.CallContext(ctx, sock, helper.Request{Op: "sign", Method: http.MethodGet, URL: identityProbeURL})
	return helperAnswer{sock: sock, there: true, resp: resp, err: err}
}

func helperRefusal(resp helper.Response) error {
	if resp.Code == helper.CodeNoCredential {
		return noCredential(resp)
	}
	return fmt.Errorf("%s: %s", resp.Code, resp.Error)
}

type helperError struct {
	socket  string
	err     error
	refused bool
}

func (e *helperError) Error() string {
	if e.refused {
		return fmt.Sprintf("agent-secrets-helper at %s refused: %v", e.socket, e.err)
	}
	return fmt.Sprintf("agent-secrets-helper at %s did not answer: %v", e.socket, e.err)
}

func (e *helperError) Unwrap() error { return e.err }

func helperFailure(socket string, err error, refused bool) error {
	if errors.Is(err, errNoCredential) {
		return err
	}
	return &helperError{socket: socket, err: err, refused: refused}
}

func (h *helperSigner) call(r helper.Request) (helper.Response, error) {
	if h.ctx == nil {
		return helper.Call(h.sock, r, 5*time.Second)
	}
	bounded, cancel := context.WithTimeout(h.ctx, 5*time.Second)
	defer cancel()
	return helper.CallContext(bounded, h.sock, r)
}

func (h *helperSigner) Sign(method, url string) (string, error) {
	resp, err := h.call(helper.Request{Op: "sign", Method: method, URL: url})
	if err != nil {
		return "", helperFailure(h.sock, err, false)
	}
	if !resp.OK {
		return "", helperFailure(h.sock, helperRefusal(resp), true)
	}
	if resp.Proof == "" {
		return "", helperFailure(h.sock, errors.New("the helper returned no Proof header"), true)
	}
	return resp.Proof, nil
}

func (h *helperSigner) SignRequestObject(audience cipheraddr.Address, names []string, reason string, lifetimeSeconds *int, locations []string) (string, error) {
	resp, err := h.call(helper.Request{Op: "sign-request", Secrets: names, Reason: reason, LifetimeSeconds: lifetimeSeconds, Locations: locations})
	if err != nil {
		return "", helperFailure(h.sock, err, false)
	}
	if !resp.OK {
		return "", helperFailure(h.sock, helperRefusal(resp), true)
	}
	if len(locations) > 0 {
		if signed, err := record.SignedLocations(resp.RequestObject); err != nil || !slices.Equal(signed, locations) {
			return "", &refusedBeforeCall{fmt.Sprintf("agent-secrets-helper at %s signed the request without its --target, as a helper from before --target does; nothing was sent: restart the helper so it runs this release", h.sock)}
		}
	}
	return resp.RequestObject, nil
}

type launcherRefusal struct{ message string }

func (e *launcherRefusal) Error() string { return e.message }

type launcherSigner struct {
	sock         string
	credentialID string
	failure      cipherclient.Failure
}

func (l *launcherSigner) Sign(method, url string) (string, error) {
	resp, err := helper.Call(l.sock, helper.Request{Op: "sign-launcher", Method: method, URL: url}, 5*time.Second)
	if err != nil {
		return "", fmt.Errorf("agent-secrets-helper at %s: %w", l.sock, err)
	}
	switch {
	case resp.OK:
		l.credentialID, l.failure = resp.CredentialID, resp.NoCredentialFailure()
		return resp.Proof, nil
	case resp.Code == helper.CodeNoCredential:
		return "", &launcherRefusal{noCredential(resp).Error()}
	case resp.Code == helper.CodeBadRequest && resp.Error == "unknown op sign-launcher":
		return "", &launcherRefusal{"this machine's agent-secrets-helper is older than this client and cannot sign for machine and grant commands; restart it on this release"}
	}
	return "", &launcherRefusal{resp.Code + ": " + resp.Error}
}

func machineContext() (base cipheraddr.Address, signer *launcherSigner, err error) {
	base = brokerBaseURL()
	if base.Empty() {
		return cipheraddr.Address{}, nil, fmt.Errorf("%s is required: it names the secrets broker this machine's login, and the grants it lists or ends, are at", brokerURLVar)
	}
	sock, named := helperSocket()
	if !exists(sock) {
		where := "the default socket; AGENT_SECRETS_HELPER_SOCK is unset"
		if named {
			where = "AGENT_SECRETS_HELPER_SOCK"
		}
		return cipheraddr.Address{}, nil, fmt.Errorf("no agent-secrets-helper at %s (%s): machine and grant commands act under this machine's login, which its helper holds", sock, where)
	}
	return base, &launcherSigner{sock: sock}, nil
}
