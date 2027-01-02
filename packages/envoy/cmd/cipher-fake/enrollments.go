package main

import (
	"cmp"
	"encoding/json"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/cipherfake"
)

const (
	clockSkew          = time.Minute
	maxRequestLifetime = 10 * time.Minute
	leaseLifetime      = 15 * time.Minute
	maxCarried         = 4096
	maxSessionIDBytes  = 255
)

var claimForm = regexp.MustCompile(`^[a-z][a-z0-9-]{0,127}$`)

// enrollments are what a daemon that logged in with its ServiceAccount token holds.
type enrollments struct {
	// credentials is by id. An account has one.
	credentials map[string]*launcherCredential
	enrolled    map[string]*enrollment
	// usedIDs is each jti that was taken, until its signature is too old to be taken again.
	usedIDs map[string]time.Time
}

type launcherCredential struct {
	id, account, service string
	thumbprint           string
	expiresAt            time.Time
}

type enrollment struct {
	id, kind, runtimeID, slot string
	thumbprint                string
	sessionID                 string
	credentialID              string
	leaseEnd                  time.Time
	revoked                   bool
}

func (e *enrollment) isLive() bool { return e != nil && !e.revoked && e.leaseEnd.After(time.Now()) }

func noEnrollments() enrollments {
	return enrollments{credentials: map[string]*launcherCredential{}, enrolled: map[string]*enrollment{}, usedIDs: map[string]time.Time{}}
}

func (e *enrollments) isFirstUse(id string, until time.Time) bool {
	now := time.Now()
	for used, end := range e.usedIDs {
		if !end.After(now) {
			delete(e.usedIDs, used)
		}
	}
	if _, used := e.usedIDs[id]; used || id == "" {
		return false
	}
	e.usedIDs[id] = until
	return true
}

func isNow(issuedAt int64) bool {
	return time.Since(time.Unix(issuedAt, 0)).Abs() <= clockSkew
}

func (p *program) tokenLogin(r *http.Request) (reply, error) {
	var body struct {
		Token   string `json:"token"`
		Request string `json:"request"`
	}
	if err := strictly(r, &body); err != nil {
		return reply{}, refuse(http.StatusBadRequest, "INVALID_REQUEST", "the body is not POST /v1/launcher-credentials/token's shape: "+err.Error())
	}
	account, read := readAccountToken(body.Token)
	switch {
	case p.podAudience == "":
		return reply{}, refuse(http.StatusNotFound, "TOKEN_LOGIN_OFF", "this broker trusts no Kubernetes token issuer")
	case !read || !slices.Contains(account.Audiences, p.podAudience):
		return reply{}, refuse(http.StatusUnauthorized, "TOKEN_INVALID", "the ServiceAccount token does not verify")
	case account.isExpired():
		return reply{}, refuse(http.StatusUnauthorized, "TOKEN_EXPIRED", "the ServiceAccount token has expired")
	case account.livesTooLong():
		return reply{}, refuse(http.StatusUnauthorized, "TOKEN_TOO_LONG_LIVED", "the ServiceAccount token lives longer than an hour from its issue")
	}
	var request struct {
		Audience  string `json:"aud"`
		Issuer    string `json:"iss"`
		IssuedAt  int64  `json:"iat"`
		ExpiresAt int64  `json:"exp"`
		ID        string `json:"jti"`
		Details   []struct {
			Type    string `json:"type"`
			Service string `json:"service"`
		} `json:"authorization_details"`
	}
	thumbprint, err := cipherfake.ReadSigned(body.Request, "agent-secrets-request+jwt", &request)
	expiresAt := time.Unix(request.ExpiresAt, 0)
	if err != nil || request.Audience != originOf(r) || request.Issuer != thumbprint || !isNow(request.IssuedAt) || !expiresAt.After(time.Now()) ||
		expiresAt.Sub(time.Unix(request.IssuedAt, 0)) > maxRequestLifetime || len(request.Details) != 1 ||
		request.Details[0].Type != "launcher_credential" || !p.isFirstUse(request.ID, expiresAt) {
		return reply{}, refuse(http.StatusBadRequest, "REQUEST_INVALID", "the request object does not verify, or repeats a jti")
	}
	service, listed := p.serviceLogins[account.Subject]
	if !listed || service != request.Details[0].Service {
		return reply{}, refuse(http.StatusForbidden, "ACCOUNT_NOT_LISTED", account.Subject+" does not log in as the service "+request.Details[0].Service)
	}
	credential := &launcherCredential{id: uuid.NewString(), account: account.Subject, service: service}
	for _, held := range p.credentials {
		if held.account == account.Subject {
			credential = held
		} else if held.thumbprint == thumbprint && held.expiresAt.After(time.Now()) {
			return reply{}, refuse(http.StatusConflict, "KEY_HOLDS_LIVE_CREDENTIAL", "another live launcher credential holds this key")
		}
	}
	credential.thumbprint = thumbprint
	credential.expiresAt = time.Unix(account.ExpiresAt, 0)
	if latest := time.Now().Add(time.Hour); credential.expiresAt.After(latest) {
		credential.expiresAt = latest
	}
	p.credentials[credential.id] = credential
	p.logf("launcher credential %s for %s as %s", credential.id, account.Subject, service)
	return ok(map[string]any{"credential_id": credential.id, "expires_at": credential.expiresAt.UTC()})
}

type proofClaims struct {
	Method       string `json:"htm"`
	URL          string `json:"htu"`
	IssuedAt     int64  `json:"iat"`
	ID           string `json:"jti"`
	LauncherID   string `json:"lid"`
	EnrollmentID string `json:"eid"`
}

// proofOf reads r's Proof header, which is for r and made now.
func proofOf(r *http.Request) (claims proofClaims, thumbprint string, valid bool) {
	thumbprint, err := cipherfake.ReadSigned(r.Header.Get("Proof"), "agent-secrets-proof+jwt", &claims)
	return claims, thumbprint, err == nil && claims.Method == r.Method && claims.URL == urlOf(r) && isNow(claims.IssuedAt)
}

func (p *program) launcherOf(r *http.Request) (*launcherCredential, error) {
	proof, thumbprint, valid := proofOf(r)
	credential := p.credentials[proof.LauncherID]
	if !valid || credential == nil || credential.thumbprint != thumbprint || !credential.expiresAt.After(time.Now()) ||
		!p.isFirstUse(proof.ID, time.Now().Add(2*clockSkew)) {
		return nil, refuse(http.StatusUnauthorized, "LAUNCHER_INVALID", "the launcher credential is not valid, or the proof is not a launcher's")
	}
	return credential, nil
}

// enrolledOf answers notLive for an enrollment that ended. The helper enrolls again only where a refusal
// is ENROLLMENT_NOT_LIVE, or PROOF_INVALID with the words "not live".
func (p *program) enrolledOf(r *http.Request, notLive error) (*enrollment, error) {
	proof, thumbprint, valid := proofOf(r)
	if !valid || proof.EnrollmentID == "" {
		return nil, refuse(http.StatusUnauthorized, "PROOF_INVALID", "the proof is not a session's, or not for this request")
	}
	enrolled := p.enrolled[proof.EnrollmentID]
	if !enrolled.isLive() {
		return nil, notLive
	}
	if enrolled.thumbprint != thumbprint || !p.isFirstUse(proof.ID, time.Now().Add(2*clockSkew)) {
		return nil, refuse(http.StatusUnauthorized, "PROOF_INVALID", "the key is not the enrolled one, or the proof was used before")
	}
	return enrolled, nil
}

func orNull(text string) *string {
	if text == "" {
		return nil
	}
	return &text
}

func (p *program) enroll(r *http.Request) (reply, error) {
	credential, err := p.launcherOf(r)
	if err != nil {
		return reply{}, err
	}
	var body struct {
		Kind       string          `json:"kind"`
		RuntimeID  string          `json:"runtime_id"`
		Slot       string          `json:"slot"`
		Operator   *string         `json:"operator"`
		Thumbprint string          `json:"thumbprint"`
		SessionID  string          `json:"session_id"`
		PodToken   string          `json:"pod_token"`
		Projects   json.RawMessage `json:"projects"`
		Claim      string          `json:"claim"`
	}
	if err := strictly(r, &body); err != nil {
		return reply{}, refuse(http.StatusBadRequest, "INVALID_ENROLLMENT", "the body is not POST /v1/enrollments's shape: "+err.Error())
	}
	isPod := body.Kind == "pod"
	switch {
	case !isPod && body.Kind != "session":
		return reply{}, refuse(http.StatusBadRequest, "INVALID_KIND", `kind must be "session" or "pod"`)
	case body.Slot != "" && !isPod:
		return reply{}, refuse(http.StatusBadRequest, "INVALID_SLOT", "a slot is only for a pod")
	case body.Claim != "" && (!isPod || !claimForm.MatchString(body.Claim)):
		return reply{}, refuse(http.StatusBadRequest, "INVALID_CLAIM", "a claim is only for a pod a launcher enrols and must match "+claimForm.String())
	case body.Operator != nil:
		return reply{}, refuse(http.StatusForbidden, "OPERATOR_MISMATCH", "this launcher credential enrols a different operator")
	}
	if isPod {
		pod, err := p.podOf(body.PodToken, body.RuntimeID)
		if err != nil {
			return reply{}, err
		}
		service, isService := p.services[pod.Subject]
		if pod.Subject != credential.account &&
			(!isService || service != credential.service && !slices.Contains(p.enrollers[credential.service], service)) {
			return reply{}, refuse(http.StatusForbidden, "POD_NOT_LAUNCHED", "this machine login does not launch the pods of "+pod.Subject)
		}
	}
	for _, held := range p.enrolled {
		if held.credentialID == credential.id && held.runtimeID == body.RuntimeID && held.slot == body.Slot && held.isLive() {
			if held.thumbprint != body.Thumbprint {
				return reply{}, refuse(http.StatusConflict, "ALREADY_ENROLLED", "this runtime is already enrolled and live")
			}
			return ok(held.answer())
		}
	}
	enrolled := &enrollment{
		id: uuid.NewString(), kind: body.Kind, runtimeID: body.RuntimeID, slot: body.Slot, thumbprint: body.Thumbprint,
		sessionID: body.SessionID, credentialID: credential.id, leaseEnd: time.Now().Add(leaseLifetime),
	}
	p.enrolled[enrolled.id] = enrolled
	p.logf("enrolled %s %s as %s under %s", enrolled.kind, enrolled.runtimeID, enrolled.id, credential.account)
	return reply{status: http.StatusCreated, body: enrolled.answer()}, nil
}

func (e *enrollment) answer() map[string]any {
	return map[string]any{"enrollment_id": e.id, "lease_expires_at": e.leaseEnd.UTC(), "slot": orNull(e.slot)}
}

// podOf is the account of the pod uid, which the projected token names.
func (p *program) podOf(token, uid string) (accountToken, error) {
	pod, read := readAccountToken(token)
	switch {
	case read && slices.Contains(pod.Audiences, p.podAudience) && pod.isExpired():
		return pod, refuse(http.StatusForbidden, "POD_TOKEN_EXPIRED", "the pod's projected token has expired")
	case !slices.Contains(pod.Audiences, p.podAudience) || pod.Kubernetes.Pod.UID == "" || pod.Kubernetes.Pod.UID != uid:
		return pod, refuse(http.StatusForbidden, "POD_IDENTITY_MISMATCH", "the projected token does not identify this pod")
	}
	return pod, nil
}

func (p *program) endEnrollment(r *http.Request) (reply, error) {
	credential, err := p.launcherOf(r)
	if err != nil {
		return reply{}, err
	}
	id := r.PathValue("id")
	if _, err := uuid.Parse(id); err != nil {
		return reply{}, refuse(http.StatusBadRequest, "ENROLLMENT_ID_INPUT", "the enrollment id is not a uuid")
	}
	if enrolled := p.enrolled[id]; enrolled != nil {
		if enrolled.credentialID != credential.id {
			return reply{}, refuse(http.StatusForbidden, "NOT_ENROLLING_CREDENTIAL", "only the launcher credential that made an enrollment revokes it")
		}
		enrolled.revoked = true
	}
	return reply{status: http.StatusNoContent}, nil
}

func (p *program) carried(r *http.Request) (reply, error) {
	credential, err := p.launcherOf(r)
	if err != nil {
		return reply{}, err
	}
	var body struct {
		SessionIDs []string `json:"session_ids"`
	}
	if err := strictly(r, &body); err != nil || len(body.SessionIDs) == 0 || len(body.SessionIDs) > maxCarried ||
		slices.ContainsFunc(body.SessionIDs, func(id string) bool { return id == "" || len(id) > maxSessionIDBytes }) {
		return reply{}, refuse(http.StatusBadRequest, "INVALID_SESSION_IDS", "session_ids names 1 to 4096 ids of 1 to 255 bytes each")
	}
	var found []*enrollment
	for _, enrolled := range p.enrolled {
		if enrolled.credentialID == credential.id && enrolled.isLive() && slices.Contains(body.SessionIDs, enrolled.sessionID) {
			found = append(found, enrolled)
		}
	}
	slices.SortFunc(found, func(one, other *enrollment) int {
		return cmp.Or(strings.Compare(one.sessionID, other.sessionID), strings.Compare(one.id, other.id))
	})
	carried := make([]map[string]any, len(found))
	for i, enrolled := range found {
		carried[i] = map[string]any{
			"session_id": enrolled.sessionID, "enrollment_id": enrolled.id, "state": "live", "ends_at": enrolled.leaseEnd.UTC(),
		}
	}
	return ok(map[string]any{"carried": carried})
}

func (p *program) renew(r *http.Request) (reply, error) {
	enrolled, err := p.enrolledOf(r, refuse(http.StatusUnauthorized, "ENROLLMENT_NOT_LIVE", "enrollment is not live"))
	if err != nil {
		return reply{}, err
	}
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		return reply{}, refuse(http.StatusBadRequest, "ENROLLMENT_ID_INPUT", "the enrollment id is not a uuid")
	}
	if id.String() != enrolled.id {
		return reply{}, refuse(http.StatusForbidden, "NOT_YOURS", "a session may only renew its own enrollment")
	}
	var body struct {
		PodToken *string `json:"pod_token"`
	}
	if r.ContentLength != 0 {
		if err := strictly(r, &body); err != nil {
			return reply{}, refuse(http.StatusBadRequest, "INVALID_RENEWAL", "the body is not POST /v1/enrollments/{id}/renew's shape: "+err.Error())
		}
	}
	if body.PodToken != nil {
		if _, err := p.podOf(*body.PodToken, enrolled.runtimeID); err != nil {
			return reply{}, err
		}
	}
	enrolled.leaseEnd = time.Now().Add(leaseLifetime)
	return ok(map[string]any{"lease_expires_at": enrolled.leaseEnd.UTC()})
}

func (p *program) self(r *http.Request) (reply, error) {
	enrolled, err := p.enrolledOf(r, refuse(http.StatusUnauthorized, "PROOF_INVALID", "proof invalid: not live"))
	if err != nil {
		return reply{}, err
	}
	answer := enrolled.answer()
	answer["kind"], answer["operator"], answer["grants"], answer["projects"] = enrolled.kind, nil, []string{}, []string{}
	return ok(answer)
}
