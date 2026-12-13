// packages/envoy/cmd/cipher/proofsource.go
//
// A session's Signer (internal/cipherclient/session) produces the compact JWS this process puts in
// a broker call's Proof header, and the signed credential-request object POST /v1/requests embeds
// (the broker puts authorization_details and reason inside that signed object, not plain
// top-level fields). An agent box or pod has its own key on tmpfs under AGENT_SECRETS_KEY_DIR and
// signs both directly for its own enrollment id (session.KeySigner), as do a person's sign-in and
// a machine's own session; a machine session has no key of its own and asks agent-secrets-helper,
// over AGENT_SECRETS_HELPER_SOCK, which signs only for processes that descend from a registered
// session root (helperSigner) — the session's key never leaves the helper process, so building the
// request object is also the helper's job in that mode.
// signerChain (chain.go) is the one place that chooses between them, and it builds a helperSigner
// only after probeHelper said the caller is in a session. The operator's own machine and
// grant commands sign as this machine's login instead, through the helper's sign-launcher op
// (launcherSigner, built by machineContext).
package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/helper"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/cipherclient/session"
	"github.com/sjawhar/envoy/internal/clock"
)

// helperSigner asks agent-secrets-helper, over its unix socket, to sign for this process's
// registered machine session. The helper resolves the session (and its enrollment id) from the
// caller's own pid — nothing here names an enrollment id at all. audience is ignored: the
// helper signs a request object against its own configured broker URL, not a value this
// (untrusted, merely locally-scoped) peer supplies — the same trust boundary the Sign method
// already has, where the helper's own descendancy check is the only gate, never the values a
// peer names in the request itself.
type helperSigner struct {
	sock string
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

// helperAnswer is what the helper said to the identity probe: sock is the socket asked, there
// whether its file exists, err a socket that is there and did not answer within
// identityDeadline, and resp the answer otherwise.
type helperAnswer struct {
	sock  string
	there bool
	resp  helper.Response
	err   error
}

// answered reports whether the helper answered the probe at all, whatever it said.
func (a helperAnswer) answered() bool { return a.there && a.err == nil }

// probeHelper asks the helper's sign op for a throwaway proof (identityProbeURL), which says
// whether the caller is inside a session the helper registered and changes nothing: OK
// (enrolled), NOT_ENROLLED (registered and still enrolling), NOT_A_SESSION, or NO_CREDENTIAL. The
// socket is AGENT_SECRETS_HELPER_SOCK, else the helper's default, and a socket file that is not
// there is asked nothing. The dial, the write and the read together get identityDeadline on clk
// (helper.CallContext), and a helper that has not answered by then fails as "i/o timeout".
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

// helperRefusal is the error for a helper answer that is not OK.
func helperRefusal(resp helper.Response) error {
	if resp.Code == helper.CodeNoCredential {
		return noCredential(resp)
	}
	return fmt.Errorf("%s: %s", resp.Code, resp.Error)
}

// helperError is the local helper's own refusal or a socket that did not answer. It names the
// helper socket because no broker has been asked yet: adding a broker source trailer would report
// a request path the client did not take.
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

func (h *helperSigner) Sign(method, url string) (string, error) {
	resp, err := helper.Call(h.sock, helper.Request{Op: "sign", Method: method, URL: url}, 5*time.Second)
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

// SignRequestObject asks the helper's sign-request op. A helper from before lifetime_seconds
// ignores the field and signs no lifetime; the broker's answer then names none, and the caller
// that asked for one refuses it (grantedLifetime). A helper from before locations ignores them
// too and signs a request for the whole profile, which nothing the broker answers shows, so the
// object it signed is read back here, and one that does not carry the target is refused before
// it is sent.
func (h *helperSigner) SignRequestObject(audience cipheraddr.Address, names []string, reason string, lifetimeSeconds *int, locations []string) (string, error) {
	resp, err := helper.Call(h.sock, helper.Request{Op: "sign-request", Secrets: names, Reason: reason, LifetimeSeconds: lifetimeSeconds, Locations: locations}, 5*time.Second)
	if err != nil {
		return "", helperFailure(h.sock, err, false)
	}
	if !resp.OK {
		return "", helperFailure(h.sock, helperRefusal(resp), true)
	}
	if len(locations) > 0 {
		if signed, err := record.SignedLocations(resp.RequestObject); err != nil || !slices.Equal(signed, locations) {
			return "", &session.RefusedBeforeCall{Text: fmt.Sprintf("agent-secrets-helper at %s signed the request without its --target, as a helper from before --target does; nothing was sent: restart the helper so it runs this release", h.sock)}
		}
	}
	return resp.RequestObject, nil
}

// launcherRefusal is why the helper gave a machine or grant command no launcher proof, which the
// command prints as it stands: no machine login to act as (NO_CREDENTIAL), a helper from before
// sign-launcher (which answers it as an unknown op), or the helper's own code and message, such as
// IN_SESSION from inside a session.
type launcherRefusal struct{ message string }

func (e *launcherRefusal) Error() string { return e.message }

// launcherSigner signs broker calls with the machine credential through the helper's
// sign-launcher op: the key never leaves the helper, which signs only the four operator routes of
// its own broker, for a process it can show is outside every registered session's process tree.
// credentialID is the credential the last proof named, as the helper answered it, and failure the
// class of that helper's mode (helper.Response.NoCredentialFailure), which names what cures the
// broker refusing the credential.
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

// machineContext answers the broker URL and a launcher signer. Machine and grant commands run
// where the helper does (the devbox); a machine with no helper has no machine login to act as.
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
