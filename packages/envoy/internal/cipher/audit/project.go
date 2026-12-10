package audit

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
)

// fieldRule is how ProjectDetail answers one key of a detail object.
type fieldRule uint8

const (
	// ruleText is a key a session or a model wrote, and every key no shape below names: each
	// string inside it, at any depth, has each credential of a known shape replaced.
	ruleText fieldRule = iota
	// ruleKeep is a key the broker or an operator wrote: answered as stored.
	ruleKeep
	// ruleCommand is a grant.used row's command: each argument redacted as a release records one
	// (Redactor.Command), the rule at the cut included.
	ruleCommand
	// ruleCalls is a request.judged row's calls: each call object by judgedCallShape.
	ruleCalls
)

// The detail shapes of the rows the broker writes and wrote, by kind: each key and how
// ProjectDetail answers it. The keys of Row's detail for every Event type are here (each type's
// own Row writes the shape its kinds name), and so is each key a session or a model wrote, under
// ruleText, so a reader of this table sees them.
var (
	credentialShape = map[string]fieldRule{
		"credential_id": ruleKeep, "enrollments": ruleKeep, "expires_at": ruleKeep, "host": ruleKeep,
		"issuer": ruleKeep, "key_thumbprint": ruleKeep, "operator": ruleKeep, "pod_uid": ruleKeep,
		"service": ruleKeep, "subject": ruleKeep, "token_expires_at": ruleKeep,
	}
	enrollmentCreatedShape = map[string]fieldRule{
		"claim": ruleKeep, "kind": ruleKeep, "runtime_id": ruleKeep, "slot": ruleKeep, "thumbprint": ruleKeep,
	}
	enrollmentAdoptedShape = map[string]fieldRule{
		"dormant": ruleKeep, "from": ruleKeep, "grants": ruleKeep, "requests": ruleKeep, "rule": ruleKeep,
		"to": ruleKeep, "withheld_secrets": ruleKeep,
	}
	enrollmentEndedShape = map[string]fieldRule{"dormant": ruleKeep, "handed_to": ruleKeep, "reason": ruleKeep}
	grantMovedShape      = map[string]fieldRule{"from": ruleKeep, "to": ruleKeep}
	grantEndedShape      = map[string]fieldRule{
		"member_kind_unchecked": ruleKeep, "reason": ruleKeep, "withheld": ruleKeep, "withheld_on": ruleKeep,
	}
	grantUsedShape = map[string]fieldRule{
		"airlock": ruleKeep, "names": ruleKeep, "policy_revision": ruleKeep,
		// R13 evidence is redacted too: a changed fixed-form value is refused by the projector.
		"incarnation": ruleText, "values": ruleText,
		"reason": ruleText, "call_reason": ruleText, "command": ruleCommand,
	}
	requestCreatedShape = map[string]fieldRule{
		"github_narrowing": ruleKeep, "pending_expires_at": ruleKeep, "person": ruleKeep, "policy_revision": ruleKeep,
		"project_missing": ruleKeep, "projects": ruleKeep, "secrets": ruleKeep, "service": ruleKeep, "state": ruleKeep,
		"target": ruleKeep, "target_locations": ruleKeep,
	}
	// requestEndShape is both an ended request's detail (RequestEndDetail) and a decision's
	// (RequestDecisionDetail), since request.denied is written in either: the decision's detail
	// is the judge's refusal where the judge decided.
	requestEndShape = map[string]fieldRule{
		"reason": ruleKeep, "record_id": ruleKeep, "policy_revision": ruleKeep, "scope_digest": ruleKeep, "detail": ruleText,
		"judge_evidence": ruleText,
	}
	judgedShape = map[string]fieldRule{
		"applied": ruleKeep, "applied_unknown": ruleKeep, "asked": ruleKeep, "checks": ruleKeep, "model": ruleKeep,
		"not_applied": ruleKeep, "not_pending": ruleKeep, "policy_revision": ruleKeep, "priced": ruleKeep,
		"prompt_digest": ruleKeep, "scope_digest": ruleKeep, "tokens": ruleKeep, "verdict": ruleKeep,
		"calls": ruleCalls, "error": ruleText, "raw_answer": ruleText, "reason": ruleText,
	}
	judgedCallShape = map[string]fieldRule{
		"key": ruleKeep, "verdict": ruleKeep,
		"error": ruleText, "raw_answer": ruleText, "reason": ruleText,
	}
	policyChangedShape = map[string]fieldRule{"policy_revision": ruleKeep, "name": ruleKeep, "changes": ruleKeep}

	detailShapes = map[Kind]map[string]fieldRule{
		KindCredentialTokenLogin:   credentialShape,
		KindCredentialRetired:      credentialShape,
		KindCredentialRevoked:      credentialShape,
		KindEnrollmentCreated:      enrollmentCreatedShape,
		KindEnrollmentAdopted:      enrollmentAdoptedShape,
		KindEnrollmentRevoked:      enrollmentEndedShape,
		KindEnrollmentExpired:      enrollmentEndedShape,
		KindEnrollmentCarryExpired: enrollmentEndedShape,
		KindGrantMoved:             grantMovedShape,
		KindGrantRevoked:           grantEndedShape,
		KindGrantWithheld:          grantEndedShape,
		KindGrantUsed:              grantUsedShape,
		KindRequestCreated:         requestCreatedShape,
		KindRequestJudged:          judgedShape,
		KindRequestGranted:         requestEndShape,
		KindRequestDenied:          requestEndShape,
		KindRequestCancelled:       requestEndShape,
		KindRequestExpired:         requestEndShape,
		KindPolicyChanged:          policyChangedShape,
	}
)

// ProjectDetail is the detail of an audit row of kind as a record projection answers it: the
// grant-log route's raw, and a grant-log line's. The row in the table is never changed; this is
// a copy. It dispatches on the kind's detail shape (detailShapes): a key the broker or an
// operator wrote is answered as stored, a key a session or a model wrote has each credential of
// a known shape replaced, a command each argument as a release records it, and every other key —
// one no shape names, of a row an older broker wrote or of a kind it does not know — has each
// string inside it redacted the same way, so no text a session wrote passes through because its
// row predates the typed writer. Numbers are kept as written. The values a release handed out
// were never stored, so a projection of a row written before the release redacted them cannot
// name them.
//
// An empty detail answers empty. A detail that is not JSON is refused with an error that says so,
// since no part of it can be told safe.
func ProjectDetail(kind Kind, detail json.RawMessage) (json.RawMessage, error) {
	if len(detail) == 0 {
		return detail, nil
	}
	var object map[string]json.RawMessage
	if bytes.HasPrefix(bytes.TrimLeft(detail, " \t\r\n"), []byte("{")) {
		if err := json.Unmarshal(detail, &object); err != nil {
			return nil, fmt.Errorf("audit: the detail of a %s row is no JSON object: %w", kind, err)
		}
		return projectObject(object, detailShapes[kind])
	}
	projected, err := projectLeaves(detail)
	if err != nil {
		return nil, fmt.Errorf("audit: the detail of a %s row is no JSON: %w", kind, err)
	}
	return projected, nil
}

// projectObject is object with each key answered by its rule in shape, ruleText for a key shape
// does not name.
func projectObject(object map[string]json.RawMessage, shape map[string]fieldRule) (json.RawMessage, error) {
	for key, value := range object {
		var err error
		switch shape[key] {
		case ruleKeep:
			continue
		case ruleCommand:
			object[key], err = projectCommand(value)
		case ruleCalls:
			object[key], err = projectCalls(value)
		default:
			object[key], err = projectLeaves(value)
		}
		if err != nil {
			return nil, fmt.Errorf("key %q: %w", key, err)
		}
	}
	return json.Marshal(object)
}

// projectCommand is a recorded command with each argument redacted as a release records one, or,
// for a command that is no list of strings, each string inside it redacted (projectLeaves).
func projectCommand(value json.RawMessage) (json.RawMessage, error) {
	var args []string
	if json.Unmarshal(value, &args) != nil || args == nil {
		return projectLeaves(value)
	}
	return json.Marshal(Redactor{}.Command(args).Args())
}

// projectCalls is a request.judged row's calls, each call object by judgedCallShape, or, for calls
// that are no list of objects, each string inside them redacted (projectLeaves).
func projectCalls(value json.RawMessage) (json.RawMessage, error) {
	var calls []map[string]json.RawMessage
	if json.Unmarshal(value, &calls) != nil || calls == nil {
		return projectLeaves(value)
	}
	projected := make([]json.RawMessage, len(calls))
	for i, call := range calls {
		if call == nil {
			projected[i] = json.RawMessage("null")
			continue
		}
		var err error
		if projected[i], err = projectObject(call, judgedCallShape); err != nil {
			return nil, err
		}
	}
	return json.Marshal(projected)
}

// projectLeaves is value with each string inside it, at any depth, its keys left out, holding each
// credential of a known shape replaced (knownShapes). Its numbers are read as json.Number, so each
// is written back as it was.
func projectLeaves(value json.RawMessage) (json.RawMessage, error) {
	// String leaves need neither UseNumber nor a reader buffer. Keep the decoder's
	// errors below for malformed strings and trailing input.
	if bytes.HasPrefix(bytes.TrimLeft(value, " \t\r\n"), []byte(`"`)) {
		var text string
		if json.Unmarshal(value, &text) == nil {
			return json.Marshal(knownShapes(text))
		}
	}
	decoder := json.NewDecoder(bytes.NewReader(value))
	decoder.UseNumber()
	var doc any
	if err := decoder.Decode(&doc); err != nil {
		return nil, err
	}
	// More is false before a stray `]` or `}` too, so the end of the input is read instead.
	if _, err := decoder.Token(); err != io.EOF {
		return nil, fmt.Errorf("more than one JSON value")
	}
	return json.Marshal(redactLeaves(doc))
}

// redactLeaves is node with each string at any depth redacted by knownShapes, in place.
func redactLeaves(node any) any {
	switch node := node.(type) {
	case string:
		return knownShapes(node)
	case []any:
		for i, item := range node {
			node[i] = redactLeaves(item)
		}
	case map[string]any:
		for key, item := range node {
			node[key] = redactLeaves(item)
		}
	}
	return node
}
