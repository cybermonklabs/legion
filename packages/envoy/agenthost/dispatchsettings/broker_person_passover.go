package dispatchsettings

import (
	"context"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/sjawhar/envoy/agenthost/dispatchhttp"
	"github.com/sjawhar/envoy/agenthost/hookkit"
)

const (
	enrollmentSelfPath    = "/v1/enrollments/self"
	enrollmentEndedCode   = "ENROLLMENT_NOT_LIVE"
	enrollmentProofCode   = "PROOF_INVALID"
	enrollmentEndedPhrase = "not live"
	enrollmentCheckTime   = 15 * time.Second
)

var enrollmentBrokerCode = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)

func enrollmentEnded(ctx context.Context, brokerURL string, record *signInRecord, held *hookkit.Held) (bool, error) {
	if record.enrollmentID == "" {
		return true, nil
	}
	dispatchhttp.HoldURLUserinfo(brokerURL, held)
	url := hookkit.WithoutTrailingSlashes(brokerURL) + enrollmentSelfPath
	check := "ask the broker whether " + signInNamed(record.person) + " holds a live enrollment, since this machine cannot renew it (GET " + enrollmentSelfPath + ")"
	proof, err := sessionProof(record.boxKey, personNamed(record.person)+"'s box key", record.enrollmentID, "GET", url, true)
	if err != nil {
		return false, err
	}
	answer, err := identityFetch(ctx, enrollmentCheckTime, http.MethodGet, url, http.Header{"Proof": {proof}}, "")
	if err != nil {
		return false, &brokerTradeFailedError{message: check + ": " + errorClass(err)}
	}
	status := answer.response.StatusCode
	if status >= 200 && status <= 299 {
		answer.close()
		return false, nil
	}
	if status >= 300 && status <= 399 {
		answer.close()
		return false, &brokerTradeFailedError{message: check + ": HTTP " + itoa(status) + ", a redirect, which this check does not follow"}
	}
	code, said := "", ""
	text, err := answer.text()
	if err != nil {
		if answer.ctx.Err() != nil {
			return false, &brokerTradeFailedError{message: check + ": " + errorClass(err)}
		}
	} else if value, parseErr := hookkit.DecodeJS([]byte(text)); parseErr == nil {
		if object, ok := value.(hookkit.Object); ok {
			if named, ok := fieldText(object, "code"); ok {
				code = named
			}
			if named, ok := fieldText(object, "error"); ok {
				said = named
			}
		}
	}
	if code == enrollmentEndedCode || (code == enrollmentProofCode && strings.Contains(said, enrollmentEndedPhrase)) {
		return true, nil
	}
	shown := ""
	if enrollmentBrokerCode.MatchString(code) {
		shown = " " + code
	}
	return false, &brokerTradeFailedError{message: check + ": HTTP " + itoa(status) + shown}
}

func fieldText(object hookkit.Object, name string) (string, bool) {
	value, _ := object.Get(name)
	text, ok := value.(string)
	return text, ok
}
