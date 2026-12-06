// Package audit is the closed list of rows the secrets broker writes to its audit table. Each
// row is an Event of one of the types this package declares, one type for each family of rows,
// and the broker writes an Event only through store.AppendAudit, inside the transaction of the
// change the row records. A type's Row is the row as the table holds it: its kind, the
// enrollment, request and grant it names, its actor and its detail object.
//
// The detail each type writes has the JSON shape the broker's rows had before this package
// existed: the same keys, the same keys left out, the same JSON types and the same order of every
// array. A detail value that is a timestamp the database rendered (Row.Times) stays one the
// database renders, so its text is PostgreSQL's own. Judged is the model judge's verdict, the
// detail of a request.judged row, which the judge and the request machine exchange as this one
// type.
//
// The text a session or a model wrote reaches a row, a grant-log line, the grant-log route's
// answer and a release's line only through the one redactor (redact.go): a row's detail is
// redacted before Row serializes it, and a stored row's detail is projected by its kind
// (ProjectDetail). AirlockCall is the airlock's per-call log line, which is no row.
//
// Projection is the versioned, lossless window serializer for one immutable audit
// row. It shares this package's field rules and regexp, replays bounded structural
// spans instead of buffering an unbounded value, and keeps its continuation private.
// ValidateProjectionJSON checks reconstructed archive bytes without retaining tokens.
//
// The package holds no SQL and imports no database driver, no store and no model SDK.
package audit

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"time"
)

// Kind is an audit row's kind, the text of the table's kind column.
type Kind string

// The kinds of row the broker writes, each written by one Event type.
const (
	KindCredentialTokenLogin   Kind = "launcher_credential.token_login"
	KindCredentialRetired      Kind = "launcher_credential.retired"
	KindCredentialRevoked      Kind = "launcher_credential.revoked"
	KindEnrollmentCreated      Kind = "enrollment.created"
	KindEnrollmentAdopted      Kind = "enrollment.adopted"
	KindEnrollmentRevoked      Kind = "enrollment.revoked"
	KindEnrollmentExpired      Kind = "enrollment.expired"
	KindEnrollmentCarryExpired Kind = "enrollment.carry_expired"
	KindGrantMoved             Kind = "grant.moved"
	KindGrantRevoked           Kind = "grant.revoked"
	KindGrantWithheld          Kind = "grant.withheld"
	KindGrantUsed              Kind = "grant.used"
	KindRequestCreated         Kind = "request.created"
	KindRequestJudged          Kind = "request.judged"
	KindRequestGranted         Kind = "request.granted"
	KindRequestDenied          Kind = "request.denied"
	KindRequestCancelled       Kind = "request.cancelled"
	KindRequestExpired         Kind = "request.expired"
)

// Event is one audit row the broker writes. The list of types is closed: only this package's
// types implement it.
type Event interface {
	// Row is the row this event writes, or why it writes none: a kind outside the event's
	// family, or no actor.
	Row() (Row, error)
	// forms is every form an event of this type takes (Forms).
	forms() []Form
}

// Row is one audit row as store.AppendAudit inserts it. An empty EnrollmentID, RequestID or
// GrantID leaves that column null.
type Row struct {
	Kind         Kind
	EnrollmentID string
	RequestID    string
	GrantID      string
	Actor        string
	// Detail is the detail object as JSON, without the keys Times names.
	Detail json.RawMessage
	// Times are the detail keys whose values are timestamps, which the store renders in SQL
	// (to_jsonb of a timestamptz), so their text is PostgreSQL's own, in the session's time
	// zone, as the rows before this package held them.
	Times []Time
}

// Time is one detail key whose value is a timestamp the database renders (Row.Times).
type Time struct {
	Key string
	At  time.Time
}

// Form is one form an event takes: its kind, the producer that writes it, and the shape of its
// detail. Event is the name of the type that writes it.
type Form struct {
	Event   string
	Kind    Kind
	Site    string
	Variant string
}

// events is one value of every Event type, so Forms answers each type's forms.
var events = []Event{
	TokenLogin{}, CredentialRetired{}, CredentialRevoked{},
	EnrollmentCreated{}, EnrollmentAdopted{}, EnrollmentEnded{}, GrantMoved{},
	GrantEnded{}, GrantUsed{},
	RequestCreated{}, RequestEnded{}, RequestDecided{}, RequestJudged{},
}

// Forms is every form of every Event type: the inventory of rows the broker writes.
func Forms() []Form {
	var all []Form
	for _, e := range events {
		name := reflect.TypeOf(e).Name()
		for _, f := range e.forms() {
			f.Event = name
			all = append(all, f)
		}
	}
	return all
}

// forms is the forms of one site: each kind of kinds in each variant.
func forms(site string, kinds []Kind, variants ...string) []Form {
	all := make([]Form, 0, len(kinds)*len(variants))
	for _, kind := range kinds {
		for _, variant := range variants {
			all = append(all, Form{Kind: kind, Site: site, Variant: variant})
		}
	}
	return all
}

// keys are the columns of a row other than its detail.
type keys struct {
	kind                             Kind
	enrollmentID, requestID, grantID string
	actor                            string
}

// row is the row of k with detail, refused when its kind is outside family or it names no actor.
func row(k keys, family []Kind, detail any, times ...Time) (Row, error) {
	if !slices.Contains(family, k.kind) {
		return Row{}, fmt.Errorf("audit: kind %q is none of %q", k.kind, family)
	}
	if k.actor == "" {
		return Row{}, fmt.Errorf("audit: a %s row names no actor", k.kind)
	}
	raw, err := json.Marshal(detail)
	if err != nil {
		return Row{}, fmt.Errorf("audit: the detail of a %s row: %w", k.kind, err)
	}
	return Row{
		Kind: k.kind, EnrollmentID: k.enrollmentID, RequestID: k.requestID, GrantID: k.grantID,
		Actor: k.actor, Detail: raw, Times: times,
	}, nil
}
