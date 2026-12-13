package brokercall

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"
)

// --- POST /v1/requests, GET /v1/requests/{id}, POST /v1/requests/{id}/cancel ---

// SecretDecision mirrors requests.SecretDecision's wire shape.
type SecretDecision struct {
	Name     string `json:"name"`
	Decision string `json:"decision"`
}

// RequestResult is POST /v1/requests's exact response shape. LifetimeSeconds is the lifetime the
// broker gave the request's grant, nil for until its session ends; a broker from before
// lifetime_seconds sends no such field, and it decodes as nil. ApproveURL is the record's page on
// the broker, where its approver signs in and decides it, while the request is pending; empty
// once it is not, and from a broker from before that page. Detail is the broker's one sentence
// about why it denied the request — the secret that refused it and the rule that did, as
// "GCLOUD_DEMO: requester-not-listed" — which every line agent-secrets prints about a refusal
// carries, so a session reads that asking again will not help; nil when the broker recorded none,
// and from a broker from before the field.
type RequestResult struct {
	RequestID       string           `json:"request_id"`
	State           string           `json:"state"`
	Secrets         []SecretDecision `json:"secrets"`
	GrantID         *string          `json:"grant_id"`
	RecordID        *string          `json:"record_id"`
	Approver        *string          `json:"approver"`
	LifetimeSeconds *int             `json:"lifetime_seconds"`
	Coalesced       bool             `json:"coalesced,omitempty"`
	Detail          *string          `json:"detail"`
	ApproveURL      string           `json:"approve_url"`
	// JudgeDeciding is true while the model judge holds the request: no person is asked unless
	// the judge cannot decide it, and the answer then carries ApproveURL. Such a request carries
	// no page while it is held.
	JudgeDeciding bool `json:"judge_deciding"`
}

// createRequestBody is POST /v1/requests's exact shape in the broker's HTTP API: a signed
// request object plus two optional, unsigned fields, session_id (wake-only) and replaces. The v8
// top-level "secrets"/"reason"/"issue" fields are gone — they live inside the signed request object
// instead, as does a run's target (its one detail's locations).
type createRequestBody struct {
	Request   string  `json:"request"`
	SessionID *string `json:"session_id"`
	// Replaces is the live grant of the session's own the request is the successor of. It is
	// left out for none, so an ordinary request's body is the one a broker from before the
	// field reads.
	Replaces *string `json:"replaces,omitempty"`
}

// CreateRequest builds and signs a credential-request object carrying one
// agent_secret authorization_detail per requested name, locations on it for a run's target (nil
// for none), and lifetimeSeconds, the grant's lifetime (nil for until the session ends)
// (Signer.SignRequestObject, audience == the broker's own base URL), then calls POST /v1/requests
// with that object nested in the body and the outer call still authenticated with a session Proof
// header. It returns both the decoded result and the exact raw response bytes, for --json's
// "print the response body verbatim" requirement. When the session registers again on the way
// (DoProofBuilt), the object is signed again, by the key the session now holds.
func (c *Client) CreateRequest(ctx context.Context, signer Signer, names []string, reason string, lifetimeSeconds *int, sessionID string, locations []string) (RequestResult, []byte, error) {
	return c.createRequest(ctx, signer, names, reason, lifetimeSeconds, sessionID, locations, nil)
}

// createRequest is CreateRequest, its body also naming replaces, the grant the request is the
// successor of (GrantAsk.Replaces), nil for none.
func (c *Client) createRequest(ctx context.Context, signer Signer, names []string, reason string, lifetimeSeconds *int, sessionID string, locations []string, replaces *string) (RequestResult, []byte, error) {
	sign := func() (string, error) {
		requestObject, err := signer.SignRequestObject(c.base, names, reason, lifetimeSeconds, locations)
		if err != nil {
			return "", fmt.Errorf("sign request object: %w", err)
		}
		return requestObject, nil
	}
	requestObject, err := sign()
	if err != nil {
		return RequestResult{}, nil, err
	}
	var sessionIDPtr *string
	if sessionID != "" {
		sessionIDPtr = &sessionID
	}
	return c.PostRequest(ctx, signer, func(reregistered bool) ([]byte, error) {
		if reregistered {
			signed, err := sign()
			if err != nil {
				return nil, err
			}
			requestObject = signed
		}
		return json.Marshal(createRequestBody{Request: requestObject, SessionID: sessionIDPtr, Replaces: replaces})
	})
}

// PostRequest is one POST /v1/requests with the body build makes (DoProofBuilt), answering the
// decoded result and the exact bytes the broker sent.
func (c *Client) PostRequest(ctx context.Context, signer Signer, build func(reregistered bool) ([]byte, error)) (RequestResult, []byte, error) {
	_, raw, err := c.DoProofBuilt(ctx, signer, http.MethodPost, "/v1/requests", build)
	if err != nil {
		return RequestResult{}, nil, err
	}
	var result RequestResult
	if err := c.Decode(raw, &result, "decode create request response"); err != nil {
		return RequestResult{}, nil, err
	}
	return result, raw, nil
}

// RequestDecision is who decided a request and when, as GET /v1/requests/{id} names it.
type RequestDecision struct {
	By string    `json:"by"`
	At time.Time `json:"at"`
}

// RequestStatus is GET /v1/requests/{id}'s exact response shape. ApproveURL is as RequestResult's,
// and so is Detail: the broker's own sentence about the refusal, nil when it recorded none.
type RequestStatus struct {
	State         string           `json:"state"`
	GrantID       *string          `json:"grant_id"`
	RecordID      *string          `json:"record_id"`
	Approver      *string          `json:"approver"`
	DecidedAt     *time.Time       `json:"decided_at"`
	Decision      *RequestDecision `json:"decision"`
	Detail        *string          `json:"detail"`
	ApproveURL    string           `json:"approve_url"`
	JudgeDeciding bool             `json:"judge_deciding"`
}

// GetRequest reads request id. waitSeconds above 0 asks the broker to hold the read while the
// request is pending, up to that many seconds (GET /v1/requests/{id}?wait=), sent as it is: the
// caller keeps it from 1 to record.MaxRequestWaitSeconds, which the broker refuses past. 0 sends
// no wait, and the broker answers at once. A broker from before the parameter ignores it and
// answers at once either way.
func (c *Client) GetRequest(ctx context.Context, signer Signer, id string, waitSeconds int) (RequestStatus, []byte, error) {
	if err := PathID("a request id", id); err != nil {
		return RequestStatus{}, nil, err
	}
	path := "/v1/requests/" + id
	if waitSeconds > 0 {
		path += "?wait=" + strconv.Itoa(waitSeconds)
	}
	raw, err := c.DoProof(ctx, signer, http.MethodGet, path, nil)
	if err != nil {
		return RequestStatus{}, nil, WithoutTypedID(err, "/v1/requests/(the request id, not printed)")
	}
	var status RequestStatus
	if err := c.Decode(raw, &status, "decode request status"); err != nil {
		return RequestStatus{}, nil, err
	}
	return status, raw, nil
}

// CancelRequest withdraws request id while it is pending.
func (c *Client) CancelRequest(ctx context.Context, signer Signer, id string) error {
	if err := PathID("a request id", id); err != nil {
		return err
	}
	_, err := c.DoProof(ctx, signer, http.MethodPost, "/v1/requests/"+id+"/cancel", nil)
	return WithoutTypedID(err, "/v1/requests/(the request id, not printed)/cancel")
}

// --- POST /v1/grants/{id}/values, POST /v1/grants/{id}/revoke ---

// GrantValues is POST /v1/grants/{id}/values's exact response shape. Locations is the grant's
// target as its request signed it, the locations record.TargetLocations made, nil for a grant with
// no target and from a broker from before the target. GitHubLeftOut names, for each GitHub profile
// and each account of its release, every entry of the profile's permissions the installation on
// that account does not hold, which its token leaves out: "<permission>" or
// "<permission>:<level>"; nil when nothing was left out. Airlock is how to reach the values this
// release did not hand over, nil when every granted name was handed over — which is every
// release of a broker with no rules file.
type GrantValues struct {
	Values        map[string]string              `json:"values"`
	ExpiresAt     *time.Time                     `json:"expires_at"`
	Locations     []string                       `json:"locations"`
	GitHubLeftOut map[string]map[string][]string `json:"github_left_out"`
	Airlock       *AirlockRelease                `json:"airlock"`
}

// AirlockRelease is POST /v1/grants/{id}/values's airlock object: how a session reaches the
// values the airlock holds back — the proxy it sends their requests through, the roots that
// proxy's certificates chain to, the password every connection to it opens with, and one entry
// per name held back. A name this object holds is released: it is in "names" and in no other
// field of the answer, never in "values".
type AirlockRelease struct {
	// The URL the command points HTTPS_PROXY at.
	ProxyURL string `json:"proxy_url"`
	// The PEM root certificates the command must trust to reach the proxy, one or more blocks
	// one after another, all of which the trust bundle takes. The proxy signs a certificate for
	// each host it carries a request to.
	CACertificate string `json:"ca_certificate"`
	// The password every proxy connection authenticates with: one of this grant's own
	// placeholders, the first (name, slot) pair in sorted order.
	ProxyPassword string `json:"proxy_password"`
	// Each name the airlock holds back, by the name the command knows it as.
	Names map[string]AirlockName `json:"names"`
}

// AirlockName is one name the airlock holds back.
type AirlockName struct {
	// What the command's environment variable of that name holds: the released shape of the
	// secret with a placeholder wherever its value would be.
	Value string `json:"value"`
	// Each slot of the secret and the placeholder standing for it, so a command that takes one
	// value of the secret apart knows which placeholder is which.
	Slots map[string]string `json:"slots"`
	// The hosts the secret's airlock entry allows, which the command keeps off its NO_PROXY so
	// their requests reach the proxy.
	Hosts []string `json:"hosts"`
	// The variables the name's kind declares, in the kind's order, which the command puts the
	// name's placeholder in: empty for a kind that declares none, and nil where the member is
	// absent, which is a capability's name and a broker from before the field.
	Variables []string `json:"variables,omitzero"`
}

// ReleaseCall is what this client says of one release to the broker, which logs it with the
// grant's reason and decides nothing by it: the command the release starts, nil for none, and
// the reason this call gave, "" for none. That reason can differ from the grant's, since a call
// that asks again for names its session holds a live grant of gets that grant back. The exec form
// sends the command as record.ClipCommand leaves it, the 32 arguments of at most 256 bytes the
// broker records, so no command takes the body past the broker's 1 MiB cap and fails a release
// that would have succeeded without it.
type ReleaseCall struct {
	Command []string `json:"command,omitempty"`
	Reason  string   `json:"reason,omitempty"`
}

// says reports whether call names anything, which is what puts it in a release's body.
func (call ReleaseCall) says() bool { return len(call.Command) > 0 || call.Reason != "" }

// GrantValues releases grantID's values, naming what call says of the release; when it says
// nothing it sends no body, the release as the grant holds it. A broker from before the command
// or the reason field refuses a body holding it, 400 INVALID_NARROWING naming the unknown field,
// and releases nothing (CallRefused), so the same release is sent once more without either: a
// newer client releases from an older broker as before, only unlogged. This stays: a client can
// meet an older broker on every future independent rollout.
func (c *Client) GrantValues(ctx context.Context, signer Signer, grantID string, call ReleaseCall) (GrantValues, error) {
	if err := PathID("a grant id", grantID); err != nil {
		return GrantValues{}, err
	}
	raw, err := c.release(ctx, signer, grantID, call)
	if call.says() && CallRefused(err) {
		raw, err = c.release(ctx, signer, grantID, ReleaseCall{})
	}
	if err != nil {
		return GrantValues{}, err
	}
	var values GrantValues
	if err := c.Decode(raw, &values, "decode grant values"); err != nil {
		return GrantValues{}, err
	}
	return values, nil
}

// release is one POST /v1/grants/{id}/values, its body holding what call says, and no body when
// it says nothing.
func (c *Client) release(ctx context.Context, signer Signer, grantID string, call ReleaseCall) ([]byte, error) {
	var body []byte
	if call.says() {
		encoded, err := json.Marshal(call)
		if err != nil {
			return nil, fmt.Errorf("encode the release: %w", err)
		}
		body = encoded
	}
	return c.DoProof(ctx, signer, http.MethodPost, "/v1/grants/"+grantID+"/values", body)
}

// CallRefused reports whether err is a broker from before the command or the reason field
// refusing a release for holding one: its body reader answers 400 INVALID_NARROWING, the release
// route's code for a body it cannot read, with the JSON decoder's own words for a field it does
// not declare, before anything is released.
func CallRefused(err error) bool {
	var refusal *APIError
	return errors.As(err, &refusal) && refusal.Status == http.StatusBadRequest && refusal.Code == "INVALID_NARROWING" &&
		(refusal.Says(`unknown field "command"`) || refusal.Says(`unknown field "reason"`))
}

// RevokeGrant ends grantID, a grant of this session's.
func (c *Client) RevokeGrant(ctx context.Context, signer Signer, grantID string) error {
	if err := PathID("a grant id", grantID); err != nil {
		return err
	}
	_, err := c.DoProof(ctx, signer, http.MethodPost, "/v1/grants/"+grantID+"/revoke", nil)
	return WithoutTypedID(err, "/v1/grants/(the grant id, not printed)/revoke")
}

// --- GET /v1/enrollments/self, POST /v1/enrollments/{id}/renew ---

// Grant mirrors requests.Grant's wire shape.
type Grant struct {
	GrantID   string     `json:"grant_id"`
	RequestID string     `json:"request_id"`
	Approver  *string    `json:"approver"`
	ExpiresAt *time.Time `json:"expires_at"`
}

// SelfResult is GET /v1/enrollments/self's exact response shape.
type SelfResult struct {
	EnrollmentID   string    `json:"enrollment_id"`
	Kind           string    `json:"kind"`
	Operator       *string   `json:"operator"`
	LeaseExpiresAt time.Time `json:"lease_expires_at"`
	Grants         []Grant   `json:"grants"`
	// Projects are the Dispatch projects the session named when it enrolled; none from a broker
	// from before the field.
	Projects []string `json:"projects"`
}

// Self reads the calling session: its enrollment, its lease and its live grants, which the broker
// lists as those not revoked and not expired by the database's clock.
func (c *Client) Self(ctx context.Context, signer Signer) (SelfResult, []byte, error) {
	raw, err := c.DoProof(ctx, signer, http.MethodGet, "/v1/enrollments/self", nil)
	if err != nil {
		return SelfResult{}, nil, err
	}
	var self SelfResult
	if err := c.Decode(raw, &self, "decode self"); err != nil {
		return SelfResult{}, nil, err
	}
	return self, raw, nil
}

// RenewEnrollment is the one Signer-taking method that still needs enrollmentID explicitly: the
// broker route is /v1/enrollments/{id}/renew, so the id is in the URL path, not just the signed
// payload. A pod's renewal carries its current projected token as pod_token; an empty podToken
// sends no body at all, which is every other session's renewal.
func (c *Client) RenewEnrollment(ctx context.Context, signer ProofSigner, enrollmentID, podToken string) (time.Time, error) {
	if err := PathID("an enrollment id", enrollmentID); err != nil {
		return time.Time{}, err
	}
	var body []byte
	if podToken != "" {
		var err error
		if body, err = json.Marshal(map[string]string{"pod_token": podToken}); err != nil {
			return time.Time{}, err
		}
	}
	_, raw, err := c.ProofCall(ctx, signer, http.MethodPost, "/v1/enrollments/"+enrollmentID+"/renew", body)
	if err != nil {
		return time.Time{}, err
	}
	var result struct {
		LeaseExpiresAt time.Time `json:"lease_expires_at"`
	}
	if err := c.Decode(raw, &result, "decode renew response"); err != nil {
		return time.Time{}, err
	}
	return result.LeaseExpiresAt, nil
}

// --- POST /v1/launcher-credentials/token, POST /v1/enrollments (kind pod) ---

// TokenLogin is POST /v1/launcher-credentials/token, the public route a service logs in at with
// a token its own issuer signed: no proof, no person. It answers the launcher credential the
// signed request object's key now holds.
func (c *Client) TokenLogin(ctx context.Context, token, request string) (string, error) {
	body, err := json.Marshal(map[string]string{"token": token, "request": request})
	if err != nil {
		return "", err
	}
	raw, err := c.Do(ctx, http.MethodPost, c.Route("/v1/launcher-credentials/token"), body, nil)
	if err != nil {
		return "", err
	}
	var result struct {
		CredentialID string `json:"credential_id"`
	}
	if err := c.Decode(raw, &result, "decode token login response"); err != nil {
		return "", err
	}
	if result.CredentialID == "" {
		return "", errors.New("the broker's token login answered no credential_id")
	}
	return result.CredentialID, nil
}

// CreatePodEnrollment is POST /v1/enrollments of kind `pod`, authenticated by the launcher proof
// of the credential the token login just issued, and carrying the same projected token again so
// the broker checks the runtime id against the pod the token names. A key already holding this
// pod's live enrollment is answered 200 with that enrollment, so re-running enroll on a key dir
// that already has key.pem gets its own enrollment back; alreadyLive reports that answer, because
// the broker returns such an enrollment without extending its lease and the caller must renew it.
// projects are the Dispatch projects the pod names, sent only when it names one, as a session's
// enrollment sends them: the broker takes them from a person's pod, checked against its person,
// and refuses them from any other pod (PROJECTS_NEED_A_PERSON).
func (c *Client) CreatePodEnrollment(ctx context.Context, signer ProofSigner, runtimeID, thumbprint, podToken string, projects []string) (enrollmentID string, alreadyLive bool, err error) {
	body, err := json.Marshal(struct {
		Kind       string   `json:"kind"`
		RuntimeID  string   `json:"runtime_id"`
		Thumbprint string   `json:"thumbprint"`
		PodToken   string   `json:"pod_token"`
		Projects   []string `json:"projects,omitempty"`
	}{Kind: "pod", RuntimeID: runtimeID, Thumbprint: thumbprint, PodToken: podToken, Projects: projects})
	if err != nil {
		return "", false, err
	}
	status, raw, err := c.DoProofStatus(ctx, signer, http.MethodPost, "/v1/enrollments", body)
	if err != nil {
		return "", false, err
	}
	var result struct {
		EnrollmentID string `json:"enrollment_id"`
	}
	if err := c.Decode(raw, &result, "decode enrollment response"); err != nil {
		return "", false, err
	}
	if result.EnrollmentID == "" {
		return "", false, errors.New("the broker's enrollment answered no enrollment_id")
	}
	return result.EnrollmentID, status == http.StatusOK, nil
}
