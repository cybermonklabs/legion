package main

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/cipheraddr"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/helper"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/record"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipherclient"
	"github.com/cybermonklabs/legion/packages/envoy/internal/redact"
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
// renewal carries the selected direct login and its broker when this signer keeps an enrollment alive.
type fileSigner struct {
	key          *ecdsa.PrivateKey
	enrollmentID string
	register     func(ctx context.Context, stale string) (*ecdsa.PrivateKey, string, error)
	renewal      *keptSignIn
	verify       func() error
}

func (f *fileSigner) checkSelection() error {
	if f.verify == nil {
		return nil
	}
	return f.verify()
}

func (f *fileSigner) Sign(method, url string) (string, error) {
	if err := f.checkSelection(); err != nil {
		return "", err
	}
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
	return record.SignAgentRequest(f.key, audience.Raw(), names, reason, lifetimeSeconds, locations, time.Now(), requestSessionLabel())
}

func requestSessionLabel() *record.SessionLabel {
	id := requestSessionID()
	title := os.Getenv("ENVOY_SESSION_TITLE")
	if title == "" {
		title = dispatchSessionTitle(id)
	}
	label := record.SessionLabel{ID: id, Title: title}
	label.Title = label.TitleFor(id)
	if label.Title == "" {
		return nil
	}
	return &label
}

// Oh My Pi names or renames a session after startup, so its Dispatch plugin writes a live
// title file. Never use the file of an inherited Dispatch session that is not this requester.
func dispatchSessionTitle(id string) string {
	dir := os.Getenv("DISPATCH_STATE_DIR")
	if dir == "" || id == "" || id != os.Getenv("DISPATCH_SESSION_ID") ||
		len(id) > 128 || id == "." || id == ".." || strings.IndexFunc(id, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '_' || r == '-')
	}) >= 0 {
		return ""
	}
	path := filepath.Join(dir, "sessions", id, "title")
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > record.MaxSessionTitleBytes {
		return ""
	}
	f, regular, _, err := openNoWait(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !regular || !os.SameFile(info, opened) {
		return ""
	}
	data, err := io.ReadAll(io.LimitReader(f, record.MaxSessionTitleBytes+1))
	if err != nil || len(data) > record.MaxSessionTitleBytes {
		return ""
	}
	return string(data)
}

type helperSigner struct {
	sock    string
	ctx     context.Context
	binding string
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

var errHelperSelectionChanged = errors.New("the selected helper session changed")

func (a helperAnswer) revision() (string, error) {
	if a.resp.SignerBinding == "" {
		return "", nil
	}
	socket, err := filepath.Abs(a.sock)
	if err != nil {
		return "", fmt.Errorf("locate the selected helper socket: %w", redact.File(err))
	}
	return identityDigest(socket + "\x00" + a.resp.SignerBinding), nil
}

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
	ctx := h.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	bounded, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	resp, err := helper.CallContext(bounded, h.sock, r)
	if err == nil && h.binding != "" && (resp.OK || resp.Code == helper.CodeNotEnrolled) && resp.SignerBinding != h.binding {
		return helper.Response{}, errHelperSelectionChanged
	}
	return resp, err
}

func (h *helperSigner) checkSelection() error {
	if h.binding == "" {
		return nil
	}
	_, err := h.Sign(http.MethodGet, identityProbeURL)
	return err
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
	resp, err := h.call(helper.Request{Op: "sign-request", Secrets: names, Reason: reason, LifetimeSeconds: lifetimeSeconds, Locations: locations, SessionLabel: requestSessionLabel()})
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
