package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/buildversion"
	"github.com/sjawhar/envoy/internal/cipher/leasetime"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/internal/redirects"
	"github.com/sjawhar/envoy/internal/serverwait"
	"github.com/sjawhar/envoy/tlstimeout"
)

type client struct {
	baseURL cipheraddr.Address
	http    *http.Client
}

var brokerUserAgent = brokerUserAgentFor(buildversion.Current())

func brokerUserAgentFor(build buildversion.Build) string {
	const product = "legion-cipher/"
	if version, ok := strings.CutPrefix(build.Tag, "legion-envoy-v"); ok && version != "" {
		return product + version
	}
	if build.Commit != "" {
		return product + "commit-" + build.Commit
	}
	if build.Revision != "" && !build.Modified {
		return product + "commit-" + build.Revision
	}
	return product + "devel"
}

var terminalRenewal = struct {
	Codes                     []string
	LegacyCode, LegacyMessage string
}{
	Codes:         []string{"POD_TOKEN_REQUIRED", enrollmentEndedCode},
	LegacyCode:    "PROOF_INVALID",
	LegacyMessage: "not live",
}

const enrollmentEndedCode = "ENROLLMENT_NOT_LIVE"

func newClient(baseURL cipheraddr.Address) *client {
	return &client{baseURL: baseURL, http: redirects.Refused(&http.Client{
		Timeout:   clientTimeout,
		Transport: tlstimeout.Transport(http.DefaultTransport, tlsTimeouts),
	})}
}

var clientTimeout = leasetime.RenewClientTimeout

var tlsTimeouts = &tlstimeout.Recorder{Client: "agent-secrets", Stderr: os.Stderr, Start: startTLSTimeoutCurl}

func startTLSTimeoutCurl(cmd *exec.Cmd) (func(), error) { return func() {}, cmd.Start() }

func (c *client) route(path string) string { return c.baseURL.Raw() + path }

type apiError struct {
	Status     int
	Code       string
	Message    string
	AnswerID   string
	RetryAfter time.Duration
	said       *string
	withheld   bool
	bound      *cipherclient.LifetimeBoundError
}

const maxRetryAfter = time.Minute

const issuerUnavailable = "ISSUER_UNAVAILABLE"

func (e *apiError) Error() string {
	if e.withheld {
		return fmt.Sprintf("HTTP %d: %s", e.Status, e.Message)
	}
	var text string
	if e.Code == "" {
		text = fmt.Sprintf("HTTP %d: %s", e.Status, e.Message)
	} else {
		text = fmt.Sprintf("%s (%s)", e.Message, redact.OneLine(e.Code))
	}
	if e.AnswerID != "" {
		text += " (answer " + e.AnswerID + ")"
	}
	return text
}

func (e *apiError) says(phrase string) bool {
	return e.said != nil && strings.Contains(*e.said, phrase)
}

func (e *apiError) PolicyStaleRetryAfter() (time.Duration, bool) {
	return e.RetryAfter, cipherclient.IsPolicyStale(e.Status, e.Code)
}

func (e *apiError) Unwrap() error {
	if e.bound == nil {
		return nil
	}
	return e.bound
}

func (e *apiError) enrollmentEnded() bool {
	return e.Code == enrollmentEndedCode ||
		(e.Code == terminalRenewal.LegacyCode && e.says(terminalRenewal.LegacyMessage))
}

func (e *apiError) Permanent() bool {
	return slices.Contains(terminalRenewal.Codes, e.Code) || e.enrollmentEnded()
}

func (c *client) do(ctx context.Context, method, url string, body []byte, headers map[string]string) ([]byte, error) {
	_, data, err := c.doStatus(ctx, method, url, body, headers)
	return data, err
}

func (c *client) doStatus(ctx context.Context, method, url string, body []byte, headers map[string]string) (int, []byte, error) {
	named, query, _ := strings.Cut(url, "?")
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, reader)
	if err != nil {
		if c.baseURL.Clean() {
			return 0, nil, fmt.Errorf("the request could not be built: %w", c.baseURL.Error(err))
		}
		return 0, nil, &unreachableError{"the broker's address is not a valid URL", c.baseURL, method, named, errNothingSent, ""}
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	req.Header.Set("User-Agent", brokerUserAgent)
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, unreachable(c.baseURL, method, named, withoutQuery(err, query))
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, nil, &cutOffError{base: c.baseURL, method: method, url: named, cause: c.baseURL.Error(err)}
	}
	if resp.StatusCode/100 == 3 {
		return resp.StatusCode, nil, &apiError{Status: resp.StatusCode, Message: "a redirect, which this client does not follow"}
	}
	if resp.StatusCode/100 != 2 {
		var envelope struct {
			Code     string `json:"code"`
			Error    string `json:"error"`
			AnswerID string `json:"answer_id"`
		}
		_ = json.Unmarshal(data, &envelope)
		if envelope.Error == "" {
			envelope.Error = strings.TrimRight(string(data), "\r\n")
		}
		if envelope.AnswerID == "" {
			envelope.AnswerID = resp.Header.Get(answerIDHeader)
		}
		var retryAfter time.Duration
		if resp.StatusCode == http.StatusServiceUnavailable || resp.StatusCode == http.StatusTooManyRequests {
			retryAfter, _ = serverwait.Read(resp.Header, time.Now())
			if !cipherclient.IsPolicyStale(resp.StatusCode, envelope.Code) {
				retryAfter = min(retryAfter, maxRetryAfter)
			}
		}
		return resp.StatusCode, nil, &apiError{
			Status:     resp.StatusCode,
			Code:       envelope.Code,
			Message:    c.baseURL.Words(envelope.Error),
			AnswerID:   c.baseURL.Words(envelope.AnswerID),
			RetryAfter: retryAfter,
			said:       &envelope.Error,
			withheld:   !c.baseURL.Clean(),
			bound:      cipherclient.LifetimeBound(data),
		}
	}
	return resp.StatusCode, data, nil
}

const answerIDHeader = "X-Broker-Answer-Id"

type reenroller interface {
	Reenroll(ctx context.Context) error
}

func enrollmentNotLive(err error) bool {
	var refusal *apiError
	return errors.As(err, &refusal) && refusal.enrollmentEnded()
}

func (c *client) doProof(ctx context.Context, signer proofSigner, method, path string, body []byte) ([]byte, error) {
	_, data, err := c.doProofStatus(ctx, signer, method, path, body)
	return data, err
}

func (c *client) doProofStatus(ctx context.Context, signer proofSigner, method, path string, body []byte) (int, []byte, error) {
	return c.doProofBuilt(ctx, signer, method, path, func() ([]byte, error) { return body, nil })
}

func (c *client) doProofBuilt(ctx context.Context, signer proofSigner, method, path string, build func() ([]byte, error)) (int, []byte, error) {
	body, err := build()
	if err != nil {
		return 0, nil, err
	}
	status, data, err := c.proofCall(ctx, signer, method, path, body)
	again, ok := signer.(reenroller)
	if !ok || !enrollmentNotLive(err) {
		return status, data, err
	}
	if reErr := again.Reenroll(ctx); reErr != nil {
		return status, data, fmt.Errorf("%w; registering this session again: %v", err, reErr)
	}
	if body, err = build(); err != nil {
		return 0, nil, err
	}
	return c.proofCall(ctx, signer, method, path, body)
}

// proofCall is one signed call, which is all `renew` may make: its whole contract is to report
// the enrollment the broker no longer holds (terminalRenewal, exit 76) rather than quietly
// register another.
func (c *client) proofCall(ctx context.Context, signer proofSigner, method, path string, body []byte) (int, []byte, error) {
	url := c.route(path)
	signedPath, _, _ := strings.Cut(path, "?")
	token, err := signer.Sign(method, c.route(signedPath))
	if err != nil {
		return 0, nil, &signError{err: err}
	}
	headers := map[string]string{"Proof": token}
	status, data, err := c.doStatus(ctx, method, url, body, headers)
	var refused *apiError
	acceptsPodProof := path == "/v1/requests" || (strings.HasPrefix(path, "/v1/grants/") && strings.HasSuffix(path, "/values"))
	if err == nil || method != http.MethodPost || !acceptsPodProof ||
		!errors.As(err, &refused) || refused.Status != http.StatusForbidden || refused.Code != "MANAGED_POD_PROOF_REQUIRED" {
		return status, data, err
	}
	podToken, readErr := managedPodToken()
	if readErr != nil {
		return 0, nil, readErr
	}
	if podToken == "" {
		return status, data, err
	}
	token, err = signer.Sign(method, c.route(signedPath))
	if err != nil {
		return 0, nil, &signError{err: err}
	}
	headers["Proof"] = token
	headers[oauthwire.ManagedPodProofHeader] = podToken
	return c.doStatus(ctx, method, url, body, headers)
}

func managedPodToken() (string, error) {
	if path := os.Getenv("AGENT_SECRETS_POD_PROOF_TOKEN_FILE"); path != "" {
		return readPodToken(path)
	}
	if os.Getenv(cipherclient.IdentityVar) != cipherclient.IdentityKubernetes {
		return "", nil
	}
	path := os.Getenv(cipherclient.MachineTokenFileVar)
	if path == "" {
		return "", nil
	}
	return readPodToken(path)
}

type signError struct{ err error }

func (e *signError) Error() string { return "sign proof: " + e.err.Error() }
func (e *signError) Unwrap() error { return e.err }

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
// "GCLOUD_DEMO: requester-not-listed" — which every line this CLI prints about a refusal carries,
// so a session reads that asking again will not help; nil when the broker recorded none, and from
// a broker from before the field.
type RequestResult struct {
	RequestID       string           `json:"request_id"`
	State           string           `json:"state"`
	Secrets         []SecretDecision `json:"secrets"`
	GrantID         *string          `json:"grant_id"`
	RecordID        *string          `json:"record_id"`
	Approver        *string          `json:"approver"`
	LifetimeSeconds *int             `json:"lifetime_seconds"`
	Coalesced       bool             `json:"coalesced,omitempty"`
	FreshGrant      bool             `json:"fresh_grant,omitempty"`
	Detail          *string          `json:"detail"`
	ApproveURL      string           `json:"approve_url"`
	// JudgeDeciding is true while the model judge holds the request: no person is asked unless
	// the judge cannot decide it, and the answer then carries ApproveURL. Such a request carries
	// no page while it is held.
	JudgeDeciding bool `json:"judge_deciding"`
}

type createRequestBody struct {
	Request    string  `json:"request"`
	SessionID  *string `json:"session_id"`
	Replaces   string  `json:"replaces,omitempty"`
	FreshGrant bool    `json:"fresh_grant,omitempty"`
}

func (c *client) CreateRequest(ctx context.Context, signer Signer, names []string, reason string, lifetimeSeconds *int, sessionID string, locations []string) (RequestResult, []byte, error) {
	return c.createRequest(ctx, signer, names, reason, lifetimeSeconds, sessionID, locations, createRequestBody{})
}

func (c *client) createRequest(ctx context.Context, signer Signer, names []string, reason string, lifetimeSeconds *int, sessionID string, locations []string, body createRequestBody) (RequestResult, []byte, error) {
	if sessionID != "" {
		body.SessionID = &sessionID
	}
	build := func() ([]byte, error) {
		requestObject, err := signer.SignRequestObject(c.baseURL, names, reason, lifetimeSeconds, locations)
		if err != nil {
			return nil, fmt.Errorf("sign request object: %w", err)
		}
		signed := body
		signed.Request = requestObject
		return json.Marshal(signed)
	}
	raw, err := cipherclient.RetryPolicyStale(ctx, nil, "request a grant", func(ctx context.Context) ([]byte, error) {
		_, raw, err := c.doProofBuilt(ctx, signer, http.MethodPost, "/v1/requests", build)
		return raw, err
	})
	if err != nil {
		return RequestResult{}, nil, err
	}
	var result RequestResult
	if err := c.decode(raw, &result, "decode create request response"); err != nil {
		return RequestResult{}, nil, err
	}
	if body.FreshGrant && (!result.FreshGrant || result.Coalesced || result.RequestID == "") {
		return RequestResult{}, nil, errors.New("the broker did not confirm a fresh grant for the selected identity")
	}
	return result, raw, nil
}

func (c *client) decode(raw []byte, v any, call string) error {
	if err := json.Unmarshal(raw, v); err != nil {
		return fmt.Errorf("%s: %s", call, c.baseURL.Words(err.Error()))
	}
	return nil
}

type requestDecision struct {
	By string    `json:"by"`
	At time.Time `json:"at"`
}

// RequestStatus is GET /v1/requests/{id}'s exact response shape. ApproveURL is as RequestResult's,
// and so is Detail: the broker's own sentence about the refusal, nil when it recorded none.
// SessionID is the session that made the request, nil where neither the enrollment nor the body
// named one. Reason, Secrets and CreatedAt say what it asked for, why and when.
// Older brokers omit those fields.
type RequestStatus struct {
	State            string           `json:"state"`
	GrantID          *string          `json:"grant_id"`
	RecordID         *string          `json:"record_id"`
	Approver         *string          `json:"approver"`
	DecidedAt        *time.Time       `json:"decided_at"`
	Decision         *requestDecision `json:"decision"`
	Detail           *string          `json:"detail"`
	ApproveURL       string           `json:"approve_url"`
	JudgeDeciding    bool             `json:"judge_deciding"`
	SessionID        *string          `json:"session_id"`
	SessionIDEscaped bool             `json:"session_id_escaped"`
	Reason           string           `json:"reason"`
	Secrets          []SecretDecision `json:"secrets"`
	CreatedAt        time.Time        `json:"created_at"`
}

type refusedBeforeCall struct{ text string }

func (e *refusedBeforeCall) Error() string { return e.text }

func pathID(kind, id string) error {
	if url.PathEscape(id) != id {
		return &refusedBeforeCall{"not " + kind + " (the argument is not printed: it holds a character a call's path would change)"}
	}
	return nil
}

func (c *client) GetRequest(ctx context.Context, signer Signer, id string, waitSeconds int) (RequestStatus, []byte, error) {
	if err := pathID("a request id", id); err != nil {
		return RequestStatus{}, nil, err
	}
	path := "/v1/requests/" + id
	if waitSeconds > 0 {
		path += "?wait=" + strconv.Itoa(waitSeconds)
	}
	raw, err := c.doProof(ctx, signer, http.MethodGet, path, nil)
	if err != nil {
		return RequestStatus{}, nil, withoutTypedID(err, "/v1/requests/(the request id, not printed)")
	}
	var status RequestStatus
	if err := c.decode(raw, &status, "decode request status"); err != nil {
		return RequestStatus{}, nil, err
	}
	return status, raw, nil
}

func sessionActionPayload() ([]byte, error) {
	return json.Marshal(struct {
		SessionID string `json:"session_id"`
	}{requestSessionID()})
}

func (c *client) CancelRequest(ctx context.Context, signer Signer, id string) error {
	if err := pathID("a request id", id); err != nil {
		return err
	}
	body, err := sessionActionPayload()
	if err != nil {
		return err
	}
	_, err = c.doProof(ctx, signer, http.MethodPost, "/v1/requests/"+id+"/cancel", body)
	return withoutTypedID(err, "/v1/requests/(the request id, not printed)/cancel")
}

// GrantValues is POST /v1/grants/{id}/values's exact response shape. Locations is the grant's
// target as its request signed it, the locations record.TargetLocations made, nil for a grant with
// no target and from a broker from before the target. GitHubLeftOut names, for each GitHub profile
// and each account of its release, every entry of the profile's permissions the installation on
// that account does not hold, which its token leaves out: "<permission>" or
// "<permission>:<level>"; nil when nothing was left out. Airlock is how to reach the values this
// release did not hand over, nil when every granted name was handed over — which is every
// release of a broker with no rules file. ValueExpiresAt is the end the broker gives each minted value,
// which ExpiresAt, the grant's end, does not say; nil when the broker named none.
type GrantValues struct {
	Values         map[string]string              `json:"values"`
	ExpiresAt      *time.Time                     `json:"expires_at"`
	ValueExpiresAt map[string]time.Time           `json:"value_expires_at"`
	Locations      []string                       `json:"locations"`
	GitHubLeftOut  map[string]map[string][]string `json:"github_left_out"`
	Airlock        *AirlockRelease                `json:"airlock"`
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
	// Send this in the proxy URL, not as the value of a held name.
	ProxyPassword string `json:"proxy_password"`
	// Each name the airlock holds back, by the name the command knows it as.
	Names           map[string]AirlockName `json:"names"`
	RequirePodProof bool                   `json:"require_pod_proof,omitempty"`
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

// releaseCall is what this client says of one release to the broker, which logs it with the
// grant's reason and decides nothing by it: the command the release starts, nil for none, and
// the reason this call gave, "" for none. That reason can differ from the grant's, since a call
// that asks again for names its session holds a live grant of gets that grant back. The exec form
// sends the command as record.ClipCommand leaves it, the 32 arguments of at most 256 bytes the
// broker records, so no command takes the body past the broker's 1 MiB cap and fails a release
// that would have succeeded without it.
type releaseCall struct {
	Command []string `json:"command,omitempty"`
	Reason  string   `json:"reason,omitempty"`
}

func (call releaseCall) says() bool { return len(call.Command) > 0 || call.Reason != "" }

func (c *client) GrantValues(ctx context.Context, signer Signer, grantID string, call releaseCall) (GrantValues, error) {
	if err := pathID("a grant id", grantID); err != nil {
		return GrantValues{}, err
	}
	var body []byte
	if call.says() {
		encoded, err := json.Marshal(call)
		if err != nil {
			return GrantValues{}, fmt.Errorf("encode the release: %w", err)
		}
		body = encoded
	}
	path := "/v1/grants/" + grantID + "/values"
	raw, err := cipherclient.RetryPolicyStale(ctx, nil, "release a grant", func(ctx context.Context) ([]byte, error) {
		raw, err := c.doProof(ctx, signer, http.MethodPost, path, body)
		if body != nil && callRefused(err) {
			body = nil
			return c.doProof(ctx, signer, http.MethodPost, path, nil)
		}
		return raw, err
	})
	if err != nil {
		return GrantValues{}, err
	}
	var values GrantValues
	if err := c.decode(raw, &values, "decode grant values"); err != nil {
		return GrantValues{}, err
	}
	return values, nil
}

func callRefused(err error) bool {
	var refusal *apiError
	return errors.As(err, &refusal) && refusal.Status == http.StatusBadRequest && refusal.Code == "INVALID_NARROWING" &&
		(refusal.says(`unknown field "command"`) || refusal.says(`unknown field "reason"`))
}

func (c *client) RevokeGrant(ctx context.Context, signer Signer, grantID string) error {
	if err := pathID("a grant id", grantID); err != nil {
		return err
	}
	body, err := sessionActionPayload()
	if err != nil {
		return err
	}
	_, err = c.doProof(ctx, signer, http.MethodPost, "/v1/grants/"+grantID+"/revoke", body)
	return withoutTypedID(err, "/v1/grants/(the grant id, not printed)/revoke")
}

// Grant mirrors requests.Grant's wire shape.
type Grant struct {
	GrantID   string     `json:"grant_id"`
	RequestID string     `json:"request_id"`
	Approver  *string    `json:"approver"`
	ExpiresAt *time.Time `json:"expires_at"`
	SessionID *string    `json:"session_id"`
	Reason    string     `json:"reason"`
}

type SelfPendingRequest struct {
	RequestID string  `json:"request_id"`
	SessionID *string `json:"session_id"`
	Reason    string  `json:"reason"`
}

// SelfResult is GET /v1/enrollments/self's exact response shape.
type SelfResult struct {
	EnrollmentID   string    `json:"enrollment_id"`
	Kind           string    `json:"kind"`
	Operator       *string   `json:"operator"`
	LeaseExpiresAt time.Time `json:"lease_expires_at"`
	Grants         []Grant   `json:"grants"`
	// Nil when a broker did not list pending requests. An empty array means none.
	PendingRequests []SelfPendingRequest `json:"pending_requests"`
	// Projects are the Dispatch projects the session named when it enrolled; none from a broker
	// from before the field.
	Projects []string `json:"projects"`
}

func (c *client) Self(ctx context.Context, signer proofSigner) (SelfResult, []byte, error) {
	raw, err := c.doProof(ctx, signer, http.MethodGet, "/v1/enrollments/self", nil)
	if err != nil {
		return SelfResult{}, nil, err
	}
	var self SelfResult
	if err := c.decode(raw, &self, "decode self"); err != nil {
		return SelfResult{}, nil, err
	}
	return self, raw, nil
}

func (c *client) RenewEnrollment(ctx context.Context, signer Signer, enrollmentID, podToken string) (time.Time, error) {
	if err := pathID("an enrollment id", enrollmentID); err != nil {
		return time.Time{}, err
	}
	var body []byte
	if podToken != "" {
		var err error
		if body, err = json.Marshal(map[string]string{"pod_token": podToken}); err != nil {
			return time.Time{}, err
		}
	}
	_, raw, err := c.proofCall(ctx, signer, http.MethodPost, "/v1/enrollments/"+enrollmentID+"/renew", body)
	if err != nil {
		return time.Time{}, err
	}
	var result struct {
		LeaseExpiresAt time.Time `json:"lease_expires_at"`
	}
	if err := c.decode(raw, &result, "decode renew response"); err != nil {
		return time.Time{}, err
	}
	return result.LeaseExpiresAt, nil
}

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

func (c *client) RevokeOperatorGrant(ctx context.Context, signer proofSigner, id string) error {
	if err := pathID("a grant id", id); err != nil {
		return err
	}
	_, err := c.doProof(ctx, signer, http.MethodPost, "/v1/operator/grants/"+id+"/revoke", nil)
	return withoutTypedID(err, "/v1/operator/grants/(the grant id, not printed)/revoke")
}
