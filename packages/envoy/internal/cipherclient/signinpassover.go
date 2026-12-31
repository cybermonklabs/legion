package cipherclient

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/internal/redirects"
)

const enrollmentSelfPath = "/v1/enrollments/self"
const enrollmentCheckTimeout = 15 * time.Second

type enrollmentIdentity struct {
	broker     string
	id         string
	thumbprint string
}

var enrollmentSelfCodes = map[string]bool{
	"PROOF_INVALID": true, "MEMBERSHIP_HELD": true, "INTERNAL": true,
	"DATABASE_UNAVAILABLE": true, "HOLD_UNCHECKABLE": true, "ROSTER_UNAVAILABLE": true,
}
var signInPersonAddress = regexp.MustCompile(`^[A-Za-z0-9._+-]{1,64}@[A-Za-z0-9-]{1,63}(\.[A-Za-z0-9-]{1,63}){1,3}$`)

func signInPersonName(person string) string {
	if signInPersonAddress.MatchString(person) {
		return person
	}
	return "a person whose sign-in names no email address"
}

func signInTradeKey(record SignInRecord) (*ecdsa.PrivateKey, error) {
	key, err := record.Key()
	if err != nil || key.Curve != elliptic.P256() {
		return nil, fmt.Errorf("read %s's box key: it does not hold a PKCS#8 PEM P-256 key", signInPersonName(record.Person))
	}
	return key, nil
}

func unrenewable(record SignInRecord, flow *DeviceFlow) bool {
	return flow == nil || record.ClientID != "" && record.ClientID != flow.ClientID
}

func sessionSignInFlow(ctx context.Context, getenv func(string) string, cfg Config, record SignInRecord, endedEnrollments map[enrollmentIdentity]struct{}) (*DeviceFlow, error) {
	flow, err := signInFlowFromSettings(getenv)
	if err != nil {
		return nil, err
	}
	if flow != nil && !isSessionHTTPURL(flow.Issuer) {
		return nil, fmt.Errorf("%s is not an http or https URL", SignInIssuerVar)
	}
	if !unrenewable(record, flow) {
		flow.HTTP = cfg.HTTP
		flow.Issuer = WithoutTrailingSlashes(flow.Issuer)
		return flow, nil
	}
	ended, err := enrollmentEnded(ctx, cfg, record, endedEnrollments)
	if err != nil || ended {
		return nil, err
	}
	if flow == nil {
		return nil, &NoSignInClientError{readHome: settingsFilePath(getenv) != ""}
	}
	return nil, fmt.Errorf("%s signed in with another client than this machine now has, so their sign-in cannot be renewed; run: %s", signInPersonName(record.Person), SignInCommand)
}

func enrollmentEnded(ctx context.Context, cfg Config, record SignInRecord, endedEnrollments map[enrollmentIdentity]struct{}) (bool, error) {
	if record.EnrollmentID == "" {
		return true, nil
	}
	key, err := signInTradeKey(record)
	if err != nil {
		return false, err
	}
	var identity enrollmentIdentity
	if endedEnrollments != nil {
		thumbprint, err := proof.Thumbprint(&key.PublicKey)
		if err != nil {
			return false, err
		}
		identity = enrollmentIdentity{broker: sessionDigest(cfg.BrokerURL.Raw()), id: record.EnrollmentID, thumbprint: thumbprint}
		if _, ended := endedEnrollments[identity]; ended {
			return true, nil
		}
	}
	check := fmt.Sprintf("ask the broker whether %s's sign-in holds a live enrollment, since this machine cannot renew it (GET %s)", signInPersonName(record.Person), enrollmentSelfPath)
	ctx, cancel := context.WithTimeout(ctx, enrollmentCheckTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, cfg.BrokerURL.Raw()+enrollmentSelfPath, nil)
	if err != nil {
		return false, fmt.Errorf("%s: %w", check, redact.Class(err))
	}
	target := *req.URL
	target.User, target.RawQuery, target.Fragment = nil, "", ""
	target.ForceQuery = false
	compact, err := proof.Sign(key, record.EnrollmentID, req.Method, target.String(), time.Now())
	if err != nil {
		return false, fmt.Errorf("%s: sign the enrollment proof: %w", check, redact.Class(err))
	}
	req.Header.Set("Proof", compact)
	if cfg.UserAgent != "" {
		req.Header.Set("User-Agent", cfg.UserAgent)
	}
	response, err := redirects.Refused(cfg.HTTP).Do(req)
	if err != nil {
		return false, fmt.Errorf("%s: %w", check, redact.Class(err))
	}
	defer response.Body.Close()
	switch response.StatusCode / 100 {
	case 2:
		return false, nil
	case 3:
		return false, fmt.Errorf("%s: HTTP %d, a redirect, which this check does not follow", check, response.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, redact.AnswerLimit+1))
	if err != nil {
		return false, fmt.Errorf("%s: read the answer: %w", check, redact.Class(err))
	}
	var reply map[string]json.RawMessage
	var code, text string
	valid := len(body) <= redact.AnswerLimit && uniqueJSON(body) && json.Unmarshal(body, &reply) == nil &&
		json.Unmarshal(reply["code"], &code) == nil && json.Unmarshal(reply["error"], &text) == nil
	ended := code == "PROOF_INVALID" && (text == "proof invalid: not live" || text == "enrollment is not live") ||
		code == "ENROLLMENT_NOT_LIVE" && text == "enrollment is not live"
	if valid && response.StatusCode == http.StatusUnauthorized && ended {
		if endedEnrollments != nil {
			endedEnrollments[identity] = struct{}{}
		}
		return true, nil
	}
	if valid && enrollmentSelfCodes[code] {
		return false, fmt.Errorf("%s: HTTP %d %s", check, response.StatusCode, code)
	}
	return false, fmt.Errorf("%s: HTTP %d", check, response.StatusCode)
}
