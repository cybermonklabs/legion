// Package reasoncheck refuses a new request whose reason holds a suspected credential. The
// broker runs it on every request object it takes for the first time, before it stores the
// reason, shows it on the approval page, sends it to Dispatch or the model judge, or answers with
// a live grant: a session's request (requests.Machine.Create and its fresh, successor and
// narrowed forms) and a machine's login request (machine.Service's device login and token login).
// A request the broker stored before this check keeps its rows as they are.
package reasoncheck

import (
	"errors"

	"github.com/sjawhar/envoy/internal/credentialform"
	"github.com/sjawhar/envoy/internal/redact/credentials"
)

// ErrSuspectedCredential is the refusal of a new request whose reason the credential detector
// flags. Its text is fixed: it holds no part of the reason, nor its length, nor where in it the
// detector found anything, so the answer, the log line and the record of the answer that carry it
// say nothing of the reason. The API answers it 400 REASON_HOLDS_CREDENTIAL.
var ErrSuspectedCredential = errors.New("the reason holds something that looks like a credential; remove it and send the request again")

// Check answers ErrSuspectedCredential when reason holds a credential of a known form
// (credentialform.Spans) or one the detector finds (credentials.Spans), the two checks a release
// redacts the command it records with, and nil otherwise. A reason is at most
// record.MaxReasonRunes runes, well inside the credentials.ScanBytes the detector reads, so the
// detector reads the whole reason. Check only reads the reason.
func Check(reason string) error {
	if reason == "" {
		return nil
	}
	if len(credentialform.Spans(reason)) > 0 || len(credentials.Spans(reason)) > 0 {
		return ErrSuspectedCredential
	}
	return nil
}
