package audit

import (
	"bytes"
	"errors"
	"fmt"
)

// Judged is the model judge's verdict as its request.judged row holds it. The judge fills in what
// its run found (checks, model, asked, reason, priced, and for a run that asked the model its
// tokens and each key's call); the request machine sets Verdict, what became of the request, and
// sets or resolves Applied in the transaction that writes the row. Its fields are in the order of
// their keys, so its JSON is a grant-log line's raw detail as it always was.
//
// Model, Asked, Reason, Priced and Checks are always written, Checks as null where the run made
// none. Calls is written, as an array, exactly when the judge sets it, which it does for a run
// that asked the model, and Applied when it is not absent. AppliedUnknown, Error and NotApplied
// are written exactly when they are set, an empty string included, as each key was written
// whenever its condition held; NotPending, RawAnswer and Verdict are left out when empty.
// PolicyRevision, PromptDigest and ScopeDigest are what a verdict cipher-judge posted read
// (requests.Machine.CommitVerdict): written exactly when they are set, an empty string included,
// which they are on every row of a posted verdict and on no other.
//
// Reason, RawAnswer and Error, and each call's, are a model's or its provider's text, which read
// the session's reason and may quote it: a row holds them redacted (redacted).
type Judged struct {
	// Applied is what the decision did: set from the transaction's own outcome on a row the
	// decision writes, false or unknown on a row for an approval that wrote nothing.
	Applied Applied `json:"applied,omitzero"`
	// AppliedUnknown is why whether that approval applied could not be read; nil where it was
	// read.
	AppliedUnknown *string `json:"applied_unknown,omitempty" source:"broker"`
	// Asked is whether the run asked the model at all.
	Asked bool `json:"asked"`
	// Calls is each key's own model call, in the request's key order.
	Calls []JudgedCall `json:"calls,omitzero"`
	// Checks are the checks the run made before the model, in the order it made them.
	Checks []JudgedCheck `json:"checks"`
	// Error is what failed where the model gave no verdict; nil where it gave one.
	Error *string `json:"error,omitempty" source:"model"`
	// Model is the id of the model the run asks.
	Model string `json:"model" source:"operator"`
	// NotApplied is why the judge's approval wrote nothing; nil for every other row.
	NotApplied *string `json:"not_applied,omitempty" source:"broker"`
	// NotPending is why a run whose checks passed asked the model nothing: the request was no
	// longer pending.
	NotPending string `json:"not_pending,omitempty" source:"broker"`
	// PolicyRevision is the committed policy revision a posted verdict's judge read, as a decimal
	// string; nil for a row of no posted verdict.
	PolicyRevision *string `json:"policy_revision,omitempty" source:"operator"`
	// Priced is whether the token counts were priced, which the judge never does.
	Priced bool `json:"priced"`
	// PromptDigest is the digest of the prompt a posted verdict's judge asked with, "" where it
	// named none; nil for a row of no posted verdict.
	PromptDigest *string `json:"prompt_digest,omitempty" source:"operator"`
	// RawAnswer is the model's reply where it did not parse.
	RawAnswer string `json:"raw_answer,omitempty" source:"model"`
	// Reason is the run's reason: the model's, or the first denying key's.
	Reason string `json:"reason" source:"model"`
	// ScopeDigest is the scope digest a posted verdict's judge read of the record; nil for a row
	// of no posted verdict.
	ScopeDigest *string `json:"scope_digest,omitempty" source:"operator"`
	// Tokens are the run's token counts, summed over its calls, for a run that asked the model.
	Tokens *JudgedTokens `json:"tokens,omitzero"`
	// Verdict is what became of the request, which the request machine sets: never a model's
	// answer, which is each call's own (JudgedCall.Verdict).
	Verdict string `json:"verdict,omitempty" source:"broker"`
}

// redacted is j with the text a model or its provider wrote, its own and each call's, redacted of
// every credential of a known shape, in a copy: j and its calls are left as they are.
func (j Judged) redacted() Judged {
	j.Error, j.RawAnswer, j.Reason = knownShapesOf(j.Error), knownShapes(j.RawAnswer), knownShapes(j.Reason)
	if j.Calls != nil {
		calls := make([]JudgedCall, len(j.Calls))
		for i, call := range j.Calls {
			call.Error, call.RawAnswer, call.Reason = knownShapesOf(call.Error), knownShapes(call.RawAnswer), knownShapes(call.Reason)
			calls[i] = call
		}
		j.Calls = calls
	}
	return j
}

// JudgedCheck is one check a judge run made: its name, whether it passed, what it read where it
// failed, and whether its failure refuses the request for good.
type JudgedCheck struct {
	Check  string `json:"check" source:"broker"`
	Passed bool   `json:"passed"`
	Detail string `json:"detail,omitempty" source:"broker"`
	Final  bool   `json:"final,omitempty"`
}

// JudgedTokens are a run's token counts as the provider reported them, and whether it reported
// any (Metered). Its fields are in the order of their keys.
type JudgedTokens struct {
	CacheRead  int  `json:"cache_read"`
	CacheWrite int  `json:"cache_write"`
	Input      int  `json:"input"`
	Metered    bool `json:"metered"`
	Output     int  `json:"output"`
	Reasoning  int  `json:"reasoning"`
}

// JudgedCall is one key's model call: the key, what the call did, the model's reason, the error
// of a call that gave no verdict (nil for one that gave one, an empty string included where it is
// set) and the raw answer of one whose answer did not parse. Its fields are in the order of their
// keys.
type JudgedCall struct {
	Error     *string     `json:"error,omitempty" source:"model"`
	Key       string      `json:"key" source:"broker"`
	RawAnswer string      `json:"raw_answer,omitempty" source:"model"`
	Reason    string      `json:"reason" source:"model"`
	Verdict   CallVerdict `json:"verdict" source:"broker"`
}

// CallVerdict is what one key's model call did.
type CallVerdict string

const (
	// CallGranted is a call whose model granted the key.
	CallGranted CallVerdict = "granted"
	// CallDenied is a call whose model denied the key.
	CallDenied CallVerdict = "denied"
	// CallPerson is a call whose model left the key to its person (the model's word person): no
	// grant and no deny, and the request goes to that person.
	CallPerson CallVerdict = "person"
	// CallFailed is a call that gave no verdict: a fault, a time-out or an answer outside the
	// three words. It is no deny.
	CallFailed CallVerdict = "failed"
)

// Applied is a request.judged row's applied: absent (the zero value), false, true or "unknown".
// Its JSON is false, true or "unknown", and it reads no other form.
type Applied struct{ form appliedForm }

type appliedForm uint8

const (
	appliedAbsent appliedForm = iota
	appliedFalse
	appliedTrue
	appliedUnknown
)

var (
	// AppliedFalse is an approval that applied nothing.
	AppliedFalse = Applied{appliedFalse}
	// AppliedTrue is an approval whose transaction granted.
	AppliedTrue = Applied{appliedTrue}
	// AppliedUnknown is an approval whose answer was lost, and so was the read of whether its
	// own row is there. Its JSON is "unknown", the word requests.AppliedUnknown spells.
	AppliedUnknown = Applied{appliedUnknown}
)

// AppliedIf is AppliedTrue when applied, else AppliedFalse.
func AppliedIf(applied bool) Applied {
	if applied {
		return AppliedTrue
	}
	return AppliedFalse
}

// IsZero reports whether a is absent, which leaves applied out of the row.
func (a Applied) IsZero() bool { return a.form == appliedAbsent }

var (
	jsonFalse   = []byte("false")
	jsonTrue    = []byte("true")
	jsonUnknown = []byte(`"unknown"`)
)

// MarshalJSON is false, true or "unknown". An absent applied has no JSON form: a row leaves the
// key out instead (IsZero).
func (a Applied) MarshalJSON() ([]byte, error) {
	switch a.form {
	case appliedFalse:
		return jsonFalse, nil
	case appliedTrue:
		return jsonTrue, nil
	case appliedUnknown:
		return jsonUnknown, nil
	}
	return nil, errors.New("audit: an absent applied has no JSON form")
}

// UnmarshalJSON reads false, true or "unknown", and refuses every other form, null included.
func (a *Applied) UnmarshalJSON(b []byte) error {
	switch {
	case bytes.Equal(b, jsonFalse):
		*a = AppliedFalse
	case bytes.Equal(b, jsonTrue):
		*a = AppliedTrue
	case bytes.Equal(b, jsonUnknown):
		*a = AppliedUnknown
	default:
		return fmt.Errorf("audit: applied is %s, which is none of false, true and \"unknown\"", b)
	}
	return nil
}
