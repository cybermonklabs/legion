package audit_test

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/cipher/store"
)

// grantLogRowFields are store.GrantLogEvent's fields that are the audit row's own rather than
// what the join reads beside it, and so no fact: PolicyRevision and Raw are read from the row's
// own detail.
var grantLogRowFields = []string{"ID", "At", "Kind", "Actor", "EnrollmentID", "RequestID", "GrantID", "PolicyRevision", "Raw"}

// TestFactsKeepTheGrantLogEventNames holds audit.Facts, which a row's facts column holds and the
// export archives, to the fields store.GrantLogEvent answers beside each row: the same fields in
// the same order, each with the same JSON key and omission rule, the same source and the same
// JSON shape, its nested session and secret types field for field. A Facts and a GrantLogEvent
// filled with the same values then marshal to the same facts keys and bytes, and an empty Facts to
// the empty object.
func TestFactsKeepTheGrantLogEventNames(t *testing.T) {
	t.Parallel()
	facts, event := reflect.TypeFor[audit.Facts](), reflect.TypeFor[store.GrantLogEvent]()
	var eventFacts []reflect.StructField
	for i := range event.NumField() {
		if field := event.Field(i); !slices.Contains(grantLogRowFields, field.Name) {
			eventFacts = append(eventFacts, field)
		}
	}
	if facts.NumField() != len(eventFacts) {
		t.Fatalf("audit.Facts has %d fields, store.GrantLogEvent %d facts beside its row's own", facts.NumField(), len(eventFacts))
	}
	for i, want := range eventFacts {
		sameField(t, "Facts", facts.Field(i), want)
	}

	filled := audit.Facts{
		Session: audit.FactsSession{Kind: "pod", SessionID: "sess-1", RuntimeID: "pod-uid-1"},
		Person:  "ada@example.com", Service: "verified", ClaimedService: "claimed",
		Secrets: []audit.FactsSecret{{Name: "ALPHA_KEY", Decision: "automatic"}, {Name: "ZEBRA_KEY", Decision: "approval"}},
		State:   "granted", Approver: "ada@example.com", DecidedBy: "ada@example.com", LifetimeSeconds: 3600,
		Reason: "ship the release", Detail: "approved on the page",
	}
	ev := store.GrantLogEvent{
		Session: store.GrantLogSession(filled.Session),
		Person:  filled.Person, Service: filled.Service, ClaimedService: filled.ClaimedService,
		Secrets: []store.GrantLogSecret{store.GrantLogSecret(filled.Secrets[0]), store.GrantLogSecret(filled.Secrets[1])},
		State:   filled.State, Approver: filled.Approver, DecidedBy: filled.DecidedBy, LifetimeSeconds: filled.LifetimeSeconds,
		Reason: filled.Reason, Detail: filled.Detail,
	}
	for name, pair := range map[string][2]any{"filled": {filled, ev}, "empty": {audit.Facts{}, store.GrantLogEvent{}}} {
		factsJSON, err := json.Marshal(pair[0])
		if err != nil {
			t.Fatal(err)
		}
		eventJSON, err := json.Marshal(pair[1])
		if err != nil {
			t.Fatal(err)
		}
		var eventKeys map[string]json.RawMessage
		if err := json.Unmarshal(eventJSON, &eventKeys); err != nil {
			t.Fatal(err)
		}
		// The keys an event writes for its row's own fields: kind and actor are never left out.
		delete(eventKeys, "kind")
		delete(eventKeys, "actor")
		var factsKeys map[string]json.RawMessage
		if err := json.Unmarshal(factsJSON, &factsKeys); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(factsKeys, eventKeys) {
			t.Errorf("%s: audit.Facts marshals to %s; store.GrantLogEvent's facts to %s", name, factsJSON, eventJSON)
		}
	}
	if raw, _ := json.Marshal(audit.Facts{}); string(raw) != "{}" {
		t.Errorf("an empty audit.Facts marshals to %s, want the empty object", raw)
	}
}

// sameField fails t unless got, a field of a facts type, keeps want's name, JSON and source tags
// and JSON shape, its nested struct and list types field for field.
func sameField(t *testing.T, path string, got, want reflect.StructField) {
	t.Helper()
	name := path + "." + got.Name
	if got.Name != want.Name || got.Tag.Get("json") != want.Tag.Get("json") || got.Tag.Get("source") != want.Tag.Get("source") {
		t.Errorf("%s is %s `%s`; store.GrantLogEvent's is %s `%s`", name, got.Name, got.Tag, want.Name, want.Tag)
		return
	}
	sameShape(t, name, got.Type, want.Type)
}

// sameShape fails t unless got and want are one JSON shape: the same kind, and for a list or a
// struct the same element or the same fields (sameField).
func sameShape(t *testing.T, name string, got, want reflect.Type) {
	t.Helper()
	if got.Kind() != want.Kind() {
		t.Errorf("%s is a %s; store.GrantLogEvent's is a %s", name, got, want)
		return
	}
	switch got.Kind() {
	case reflect.Slice:
		sameShape(t, name+"[]", got.Elem(), want.Elem())
	case reflect.Struct:
		if got.NumField() != want.NumField() {
			t.Errorf("%s has %d fields; store.GrantLogEvent's %s has %d", name, got.NumField(), want, want.NumField())
			return
		}
		for i := range got.NumField() {
			sameField(t, name, got.Field(i), want.Field(i))
		}
	}
}

// TestFrozenFactsKeepNoReleasedValue: the facts a row freezes from the join hold its reason and
// its decision's detail redacted, of the credentials of a known shape for every row and, for a
// release's grant.used row, of every value of eight bytes or more that release handed out, as the
// row's own detail is (GrantUsed.Redactor). The redactor itself writes nothing: neither the
// event's JSON nor the facts hold a handed-out value. A request.created row freezes the service
// it verified from its own detail, whatever the join read. The joined facts are left as they were.
func TestFrozenFactsKeepNoReleasedValue(t *testing.T) {
	t.Parallel()
	redact := audit.NewRedactor(handedOut)
	joined := audit.Facts{Person: "ada@example.com", Reason: callerText, Detail: callerText, Service: "joined-service",
		Secrets: []audit.FactsSecret{{Name: "joined-name", Decision: "automatic"}}}
	before := joined
	before.Secrets = slices.Clone(joined.Secrets)
	for _, row := range []struct {
		event         audit.Event
		secrets, kept []string
		service       string
	}{
		{event: audit.GrantUsed{Actor: "broker", Redactor: redact},
			secrets: append(slices.Clone(knownShapes), aboveEight, atEight), kept: []string{belowEight}, service: "joined-service"},
		{event: audit.GrantUsed{Actor: "broker"},
			secrets: knownShapes, kept: []string{aboveEight, atEight, belowEight}, service: "joined-service"},
		{event: audit.GrantEnded{Kind: audit.KindGrantRevoked, Actor: "broker"},
			secrets: knownShapes, kept: []string{aboveEight}, service: "joined-service"},
		{event: audit.RequestCreated{Actor: "broker", Detail: audit.RequestCreatedDetail{Service: "own-service"}},
			secrets: knownShapes, kept: []string{aboveEight}, service: "own-service"},
		{event: audit.RequestCreated{Actor: "broker"},
			secrets: knownShapes, kept: []string{aboveEight}, service: ""},
	} {
		frozen := audit.FreezeFacts(row.event, joined)
		raw, err := json.Marshal(frozen)
		if err != nil {
			t.Fatal(err)
		}
		name := reflect.TypeOf(row.event).Name()
		holds(t, name+"'s frozen facts", string(raw), row.secrets, row.kept)
		if frozen.Service != row.service || frozen.Person != joined.Person {
			t.Errorf("%s froze service %q and person %q, want %q and %q", name, frozen.Service, frozen.Person, row.service, joined.Person)
		}
	}
	if !reflect.DeepEqual(joined, before) {
		t.Error("FreezeFacts changed the joined facts it was given")
	}
	used, err := json.Marshal(audit.GrantUsed{Actor: "broker", Redactor: redact})
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range handedOut {
		if strings.Contains(string(used), value) {
			t.Errorf("a grant.used event's JSON holds a value its release handed out: %s", used)
		}
	}
}

// TestFrozenFactsReadBothFormsOfAnEvent: a pointer to a RequestCreated or a GrantUsed is an Event
// too, and FreezeFacts reads it as the event itself: a creation of either form freezes its own
// verified service, and a release of either form freezes a reason and a detail that hold no value
// of eight bytes or more its release handed out.
func TestFrozenFactsReadBothFormsOfAnEvent(t *testing.T) {
	t.Parallel()
	joined := audit.Facts{Service: "joined-service", Reason: "use " + aboveEight, Detail: "quoted " + atEight}
	created := audit.RequestCreated{Actor: "broker", Detail: audit.RequestCreatedDetail{Service: "own-service"}}
	used := audit.GrantUsed{Actor: "broker", Redactor: audit.NewRedactor(handedOut)}
	for name, e := range map[string]audit.Event{"RequestCreated": created, "*RequestCreated": &created} {
		if got := audit.FreezeFacts(e, joined).Service; got != "own-service" {
			t.Errorf("a %s froze service %q; want its own, own-service", name, got)
		}
	}
	for name, e := range map[string]audit.Event{"GrantUsed": used, "*GrantUsed": &used} {
		frozen := audit.FreezeFacts(e, joined)
		if strings.Contains(frozen.Reason, aboveEight) || strings.Contains(frozen.Detail, atEight) {
			t.Errorf("a %s froze reason %q and detail %q; want the values its release handed out redacted", name, frozen.Reason, frozen.Detail)
		}
	}
}
