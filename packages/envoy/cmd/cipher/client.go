// packages/envoy/cmd/cipher/client.go
//
// client is agent-secrets's client of the broker routes it needs, as the broker's HTTP API
// reference (https://cybermonklabs.github.io/legion/broker/reference/api/) defines them. The
// session routes it shares with every service - the request and release calls (CreateRequest,
// GetRequest, GrantValues with its AirlockRelease, RevokeGrant), the session's own read and
// renewal, a pod's enrolment, the transport they go out on and the refusals they answer - are
// internal/cipherclient/brokercall's, which the public cipherclient package re-exports; this file
// gives them agent-secrets's own HTTP client (newClient) and its names, and keeps the routes only
// agent-secrets calls. Session routes - everything but enrollment issuance/revocation and
// launcher-credential issuance - are signed per call through a Signer (proofsource.go: an agent
// box or pod's own key, or a machine session's agent-secrets-helper).
// Enrollment issuance/revocation and launcher-credential issuance are helper-socket operations
// (see cmdEnrollHelper/cmdUnenrollHelper in enroll.go, cmdMachineLogin in machine.go, and
// internal/cipher/helper): no route here ever carries a bearer launcher token, and the helper's
// machine login (an OAuth device grant) carries no launcher credential (a launcher has none yet). The
// operator routes (/v1/operator/*) are signed with a launcher proof the helper's sign-launcher op
// makes (launcherSigner). Every method that a subcommand may need to print verbatim under --json
// (request, status, self, the operator lists) returns both its decoded result and the exact raw
// response bytes, so no command re-marshals a Go struct in place of the wire body.
package main

import (
	"context"
	"net/http"
	"os"
	"os/exec"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/leasetime"
	"github.com/sjawhar/envoy/internal/cipherclient/brokercall"
	"github.com/sjawhar/envoy/internal/redirects"
	"github.com/sjawhar/envoy/tlstimeout"
)

// client is the broker at baseURL called over http (brokercall.Client): the one HTTP client every
// call of a command goes out on, which a test reads and replaces.
type client struct {
	baseURL cipheraddr.Address
	http    *http.Client
}

// The session routes' answers and refusals, under the names this command reads them by
// (brokercall).
type (
	apiError          = brokercall.APIError
	signError         = brokercall.SignError
	refusedBeforeCall = brokercall.RefusedBeforeCall
	releaseCall       = brokercall.ReleaseCall
	SecretDecision    = brokercall.SecretDecision
	RequestResult     = brokercall.RequestResult
	RequestStatus     = brokercall.RequestStatus
	GrantValues       = brokercall.GrantValues
	AirlockRelease    = brokercall.AirlockRelease
	AirlockName       = brokercall.AirlockName
	Grant             = brokercall.Grant
	SelfResult        = brokercall.SelfResult
)

// terminalRenewal is the closed set of renewal refusals `agent-secrets renew` stops on, exiting
// exitRenewRefused (76) so the worker shim does not restart it (brokercall.TerminalRenewal).
var terminalRenewal = brokercall.TerminalRenewal

// The broker's codes and header this command reads (brokercall).
const (
	issuerUnavailable = brokercall.IssuerUnavailable
	answerIDHeader    = brokercall.AnswerIDHeader
)

// newClient is the HTTP client every agent-secrets call goes out on, renewals among them. Its
// whole-call timeout is leasetime.RenewClientTimeout, the same figure the broker's lease bound
// charges a renewal an outage black-holes: a connection a front door accepts with nothing
// behind it costs this renewer the whole of it.
//
// Redirects are refused (redirects.Refused): every call this client makes carries a Proof header
// of this session's own (doProof), and a 3xx answered for the broker - by the broker, or by
// anyone who can answer for it - must not hand that proof to a host the deployment never named.
//
// Its transport is http.DefaultTransport with a record of each TLS handshake timeout it meets
// (tlstimeout.Transport, tlsTimeouts), which hands the call the transport's own error, so the call
// fails as it would without it.
func newClient(baseURL cipheraddr.Address) *client {
	return &client{baseURL: baseURL, http: redirects.Refused(&http.Client{
		Timeout:   leasetime.RenewClientTimeout,
		Transport: tlstimeout.Transport(http.DefaultTransport, tlsTimeouts),
	})}
}

// tlsTimeouts is the record agent-secrets writes to its standard error when a call of one of its
// clients meets `net/http: TLS handshake timeout` (tlstimeout.Recorder.Record): the broker client
// (newClient); every client internal/cipherclient.HTTPClient makes once main has set it
// (recordTLSTimeouts): each trade, the sign-in issuer's calls, the pool identity's Google token
// exchange, the GitHub Actions token endpoint and the external-account exchange; the Google
// userinfo read of `--owner me`, on that same transport (internal/cipher/secretstore/gcp's
// userinfo); and the result grant's trade (cmdResultGrant). The line names the host the call went
// to, the phases of a fresh Go handshake and a curl handshake to it, this process's CPU and the
// cgroup's, at most once a minute. Its curl starts as cmd.Start starts it (startTLSTimeoutCurl). A
// test replaces it.
var tlsTimeouts = &tlstimeout.Recorder{Client: "agent-secrets", Stderr: os.Stderr, Start: startTLSTimeoutCurl}

// startTLSTimeoutCurl is the start of the record's curl (tlstimeout.Recorder.Start): cmd.Start,
// with nothing to do once the wait is over, since agent-secrets reaps no child it did not start.
func startTLSTimeoutCurl(cmd *exec.Cmd) (func(), error) { return func() {}, cmd.Start() }

// calls is c as brokercall's client of its broker, over c's HTTP client as it is now.
func (c *client) calls() *brokercall.Client { return brokercall.New(c.baseURL, c.http) }

// route is path's URL at the broker, built from the address as configured (Raw) to be sent and
// signed, never printed: a message names it through c.baseURL.Call.
func (c *client) route(path string) string { return c.calls().Route(path) }

// do sends the request and, on a 2xx response, returns its raw body; any other status decodes
// the broker's error envelope into an *apiError (brokercall.Client.Do).
func (c *client) do(ctx context.Context, method, url string, body []byte, headers map[string]string) ([]byte, error) {
	return c.calls().Do(ctx, method, url, body, headers)
}

// doStatus is do, also answering the 2xx status itself (brokercall.Client.DoStatus).
func (c *client) doStatus(ctx context.Context, method, url string, body []byte, headers map[string]string) (int, []byte, error) {
	return c.calls().DoStatus(ctx, method, url, body, headers)
}

// reenroller is a signer that can replace an enrollment the broker no longer holds: a person's
// sign-in on this box, and a machine that registered its own session here (proofsource.go,
// brokercall.Reenroller).
type reenroller = brokercall.Reenroller

// enrollmentNotLive reports whether err is a refusal (*apiError) naming an enrollment the broker
// no longer holds (brokercall.EnrollmentNotLive).
func enrollmentNotLive(err error) bool { return brokercall.EnrollmentNotLive(err) }

// doProof signs the request with signer.Sign against exactly this method and URL less any query
// path carries (brokercall.Client.DoProof).
func (c *client) doProof(ctx context.Context, signer proofSigner, method, path string, body []byte) ([]byte, error) {
	return c.calls().DoProof(ctx, signer, method, path, body)
}

// doProofStatus is doProof, also answering the 2xx status; a signer that can register itself
// again gets exactly one retry when the broker says the enrollment its proof named is not live
// (brokercall.Client.DoProofStatus).
func (c *client) doProofStatus(ctx context.Context, signer proofSigner, method, path string, body []byte) (int, []byte, error) {
	return c.calls().DoProofStatus(ctx, signer, method, path, body)
}

// proofCall is one signed call, which is all `renew` may make (brokercall.Client.ProofCall).
func (c *client) proofCall(ctx context.Context, signer proofSigner, method, path string, body []byte) (int, []byte, error) {
	return c.calls().ProofCall(ctx, signer, method, path, body)
}

// decode reads raw, a broker answer, into v (brokercall.Client.Decode).
func (c *client) decode(raw []byte, v any, call string) error {
	return c.calls().Decode(raw, v, call)
}

// pathID refuses id, naming kind and never id, when it would not appear in a call's path as
// written (brokercall.PathID).
func pathID(kind, id string) error { return brokercall.PathID(kind, id) }

// --- POST /v1/requests, GET /v1/requests/{id}, POST /v1/requests/{id}/cancel ---

// CreateRequest is brokercall.Client.CreateRequest.
func (c *client) CreateRequest(ctx context.Context, signer Signer, names []string, reason string, lifetimeSeconds *int, sessionID string, locations []string) (RequestResult, []byte, error) {
	return c.calls().CreateRequest(ctx, signer, names, reason, lifetimeSeconds, sessionID, locations)
}

// postRequest is one POST /v1/requests with the body build makes (brokercall.Client.PostRequest).
func (c *client) postRequest(ctx context.Context, signer Signer, build func(reregistered bool) ([]byte, error)) (RequestResult, []byte, error) {
	return c.calls().PostRequest(ctx, signer, build)
}

// GetRequest is brokercall.Client.GetRequest.
func (c *client) GetRequest(ctx context.Context, signer Signer, id string, waitSeconds int) (RequestStatus, []byte, error) {
	return c.calls().GetRequest(ctx, signer, id, waitSeconds)
}

// CancelRequest is brokercall.Client.CancelRequest.
func (c *client) CancelRequest(ctx context.Context, signer Signer, id string) error {
	return c.calls().CancelRequest(ctx, signer, id)
}

// --- POST /v1/grants/{id}/values, POST /v1/grants/{id}/revoke ---

// GrantValues is brokercall.Client.GrantValues.
func (c *client) GrantValues(ctx context.Context, signer Signer, grantID string, call releaseCall) (GrantValues, error) {
	return c.calls().GrantValues(ctx, signer, grantID, call)
}

// callRefused reports whether err is a broker from before the command or the reason field
// refusing a release for holding one (brokercall.CallRefused).
func callRefused(err error) bool { return brokercall.CallRefused(err) }

// RevokeGrant is brokercall.Client.RevokeGrant.
func (c *client) RevokeGrant(ctx context.Context, signer Signer, grantID string) error {
	return c.calls().RevokeGrant(ctx, signer, grantID)
}

// --- GET /v1/enrollments/self, POST /v1/enrollments/{id}/renew ---

// Self is brokercall.Client.Self.
func (c *client) Self(ctx context.Context, signer Signer) (SelfResult, []byte, error) {
	return c.calls().Self(ctx, signer)
}

// RenewEnrollment is brokercall.Client.RenewEnrollment.
func (c *client) RenewEnrollment(ctx context.Context, signer Signer, enrollmentID, podToken string) (time.Time, error) {
	return c.calls().RenewEnrollment(ctx, signer, enrollmentID, podToken)
}

// --- GET /v1/operator/machines, POST /v1/operator/machines/{id}/revoke,
// GET /v1/operator/grants, POST /v1/operator/grants/{id}/revoke (launcher proof) ---

// OperatorMachine mirrors one machine login in GET /v1/operator/machines, the broker's
// launcherCredentialResp.
type OperatorMachine struct {
	CredentialID string    `json:"credential_id"`
	Host         string    `json:"host"`
	Service      *string   `json:"service"`
	ApprovedBy   string    `json:"approved_by"`
	IssuedAt     time.Time `json:"issued_at"`
	ExpiresAt    time.Time `json:"expires_at"`
	Expired      bool      `json:"expired"`
}

// OperatorMachines is GET /v1/operator/machines's exact response shape.
type OperatorMachines struct {
	Credentials []OperatorMachine `json:"credentials"`
}

// OperatorMachines lists the calling machine login's operator's own logins, their machines' and
// those of the pods whose account BROKER_POD_OPERATORS maps to them, as Dispatch's machine-login
// page lists them but without any service's login, with the raw body for --json.
func (c *client) OperatorMachines(ctx context.Context, signer proofSigner) (OperatorMachines, []byte, error) {
	raw, err := c.doProof(ctx, signer, http.MethodGet, "/v1/operator/machines", nil)
	if err != nil {
		return OperatorMachines{}, nil, err
	}
	var out OperatorMachines
	if err := c.decode(raw, &out, "decode machine logins"); err != nil {
		return OperatorMachines{}, nil, err
	}
	return out, raw, nil
}

// RevokeOperatorMachine ends one of the calling machine login's operator's own logins, a
// machine's or a pod's, as OperatorMachines lists them.
// An id that would not name one path segment as written is refused (pathID).
func (c *client) RevokeOperatorMachine(ctx context.Context, signer proofSigner, id string) error {
	if err := pathID("a machine id", id); err != nil {
		return err
	}
	_, err := c.doProof(ctx, signer, http.MethodPost, "/v1/operator/machines/"+id+"/revoke", nil)
	return withoutTypedID(err, "/v1/operator/machines/(the machine id, not printed)/revoke")
}

// OperatorGrantEnrollment mirrors a grant's session, the broker's recordEnrollmentResp.
type OperatorGrantEnrollment struct {
	Kind      string  `json:"kind"`
	RuntimeID string  `json:"runtime_id"`
	Operator  string  `json:"operator"`
	Slot      *string `json:"slot"`
}

// OperatorGrant mirrors one grant in GET /v1/operator/grants, the broker's approverGrantResp.
type OperatorGrant struct {
	GrantID    string                  `json:"grant_id"`
	Granted    string                  `json:"granted"`
	RecordID   *string                 `json:"record_id"`
	Enrollment OperatorGrantEnrollment `json:"enrollment"`
	Names      []string                `json:"names"`
	Approver   *string                 `json:"approver"`
	// DecidedBy names who decided the request: the approving person's login, or
	// "judge:<model id>" for the model judge. For a human group approval, Approver is
	// the group and DecidedBy is the deciding member. For a judged grant, Approver
	// remains the record's approver (the secret's owner, or anyone for a shared
	// secret), while DecidedBy names the judge. Both are null for an automatic grant,
	// which nobody decided.
	DecidedBy *string    `json:"decided_by"`
	ExpiresAt *time.Time `json:"expires_at"`
	CreatedAt time.Time  `json:"created_at"`
}

// OperatorGrants is GET /v1/operator/grants's exact response shape.
type OperatorGrants struct {
	Grants []OperatorGrant `json:"grants"`
}

// OperatorGrants lists the calling machine login's operator's grants as Dispatch's Live grants page
// lists them: each live grant whose recorded approver is the operator or a group that lists the
// operator, and each live grant of a session that acts for the operator now. It also returns the
// raw body for --json.
func (c *client) OperatorGrants(ctx context.Context, signer proofSigner) (OperatorGrants, []byte, error) {
	raw, err := c.doProof(ctx, signer, http.MethodGet, "/v1/operator/grants", nil)
	if err != nil {
		return OperatorGrants{}, nil, err
	}
	var out OperatorGrants
	if err := c.decode(raw, &out, "decode grants"); err != nil {
		return OperatorGrants{}, nil, err
	}
	return out, raw, nil
}

// RevokeOperatorGrant ends grant id as the calling machine login's operator. An id that would
// not name one path segment as written is refused (pathID).
func (c *client) RevokeOperatorGrant(ctx context.Context, signer proofSigner, id string) error {
	if err := pathID("a grant id", id); err != nil {
		return err
	}
	_, err := c.doProof(ctx, signer, http.MethodPost, "/v1/operator/grants/"+id+"/revoke", nil)
	return withoutTypedID(err, "/v1/operator/grants/(the grant id, not printed)/revoke")
}
