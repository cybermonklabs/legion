package audit_test

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"log/slog"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/logtest"
)

// The fixture credentials and values a test of the redactor plants, each written in pieces
// (shaped) and none real: their random-looking parts spell NotASecret. The checks look for the
// whole token, and for a PEM block for the one line of its body, so a JSON document's escaping
// of the block's newlines hides nothing from them.
var (
	gitHubToken = shaped("gh", "p_", strings.Repeat("NotASecretGH", 3))
	awsKey      = shaped("AK", "IA", "NOTASECRETAWS000")
	slackToken  = shaped("xo", "xb-", "0000-NotASecretSlack")
	pemBody     = "NotASecretPEM"
	pemKey      = shaped("-----BEGIN ", "PRIVATE KEY-----\n", pemBody, "\n-----END ", "PRIVATE KEY-----")
	// knownShapes are the secrets every projection names, whatever wrote the text.
	knownShapes = []string{gitHubToken, awsKey, slackToken, pemBody}

	// The values one release handed out: one above the eight-byte bound, one at it and one
	// below it, which is left as written.
	aboveEight = "worker-v1-handed"
	atEight    = "eight8b8"
	belowEight = "seven7b"
	handedOut  = []string{aboveEight, atEight, belowEight}

	// callerText holds every secret above in one text, as a session or a model could write it.
	callerText = "use " + gitHubToken + " or " + awsKey + " then " + slackToken + " and " + pemKey +
		" with " + aboveEight + ", " + atEight + " and " + belowEight
)

// sources are the four sources a text field declares (redact.go), each with whether every
// projection redacts its text.
var sources = map[string]bool{"session": true, "model": true, "broker": false, "operator": false}

// textField is one text field of a record type: its name as a path from the type, the source its
// tag declares, its type, and the field indexes that reach it.
type textField struct {
	name, source string
	typ          reflect.Type
	path         []int
}

var (
	callerTextType = reflect.TypeFor[audit.CallerText]()
	commandType    = reflect.TypeFor[audit.Command]()
	rawType        = reflect.TypeFor[json.RawMessage]()
)

// isText reports whether a field of type typ holds text: a string of any named type, a pointer
// to one, a list of them, a session's typed text, or a JSON document.
func isText(typ reflect.Type) bool {
	switch {
	case typ == callerTextType, typ == commandType, typ == rawType:
		return true
	case typ.Kind() == reflect.String:
		return true
	case typ.Kind() == reflect.Pointer, typ.Kind() == reflect.Slice:
		return typ.Elem().Kind() == reflect.String
	}
	return false
}

// recordStruct is the record type a field of type typ holds, through a pointer or a list, or nil
// for a field that holds none: a struct of package audit or package store.
func recordStruct(typ reflect.Type) reflect.Type {
	if typ.Kind() == reflect.Pointer || typ.Kind() == reflect.Slice {
		typ = typ.Elem()
	}
	if typ.Kind() != reflect.Struct || !slices.Contains([]string{callerTextType.PkgPath(), reflect.TypeFor[store.GrantLogEvent]().PkgPath()}, typ.PkgPath()) {
		return nil
	}
	return typ
}

// textFields is every exported text field of typ and of each record type inside it, at any depth.
func textFields(typ reflect.Type) []textField {
	var fields []textField
	var walk func(t reflect.Type, name string, path []int)
	walk = func(t reflect.Type, name string, path []int) {
		for i := range t.NumField() {
			field := t.Field(i)
			if !field.IsExported() {
				continue
			}
			at, named := append(slices.Clone(path), i), name+"."+field.Name
			if isText(field.Type) {
				fields = append(fields, textField{name: named, source: field.Tag.Get("source"), typ: field.Type, path: at})
				continue
			}
			if inner := recordStruct(field.Type); inner != nil {
				walk(inner, named, at)
			}
		}
	}
	walk(typ, typ.Name(), nil)
	return fields
}

// everyEvent is one value of every Event type, each of a kind its Row writes and, for an
// adoption, of a rule it moves by, so a copy of it that names an actor writes a row (writable).
// recordTypes holds it to every type package audit's source seals as an Event.
var everyEvent = []audit.Event{
	audit.TokenLogin{}, audit.CredentialRetired{}, audit.CredentialRevoked{},
	audit.EnrollmentCreated{}, audit.EnrollmentAdopted{Rule: audit.RuleSession},
	audit.EnrollmentEnded{Kind: audit.KindEnrollmentRevoked}, audit.GrantMoved{},
	audit.GrantEnded{Kind: audit.KindGrantRevoked},
	audit.GrantUsed{Incarnation: "12345678-1234-4234-8234-123456789abc",
		Values: []audit.ReleasedValue{{Name: "EXAMPLE_TOKEN", ValueVersion: "memory-1"}}},
	audit.RequestCreated{}, audit.RequestEnded{Kind: audit.KindRequestCancelled},
	audit.RequestDecided{Kind: audit.KindRequestGranted}, audit.RequestJudged{}, audit.PolicyChanged{},
}

// sealedEventTypes is every type the non-test Go files of package audit give an isEvent method,
// the method that seals the list of Event types.
func sealedEventTypes(t *testing.T) []string {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var types []string
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(fset, file, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range parsed.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv == nil || fn.Name.Name != "isEvent" {
				continue
			}
			recv := fn.Recv.List[0].Type
			if star, ok := recv.(*ast.StarExpr); ok {
				recv = star.X
			}
			if ident, ok := recv.(*ast.Ident); ok {
				types = append(types, ident.Name)
			}
		}
	}
	if len(types) == 0 {
		t.Fatal("no type of package audit has an isEvent method; the scan read nothing")
	}
	return types
}

// recordTypes are the types whose text reaches a record: every Event type (everyEvent), the
// grant-log route's answer and line (store.GrantLogEvent), the facts a row freezes
// (audit.Facts), and the evidence of a judged grant (judge_evidence.go): its grant record, which a
// request.granted detail holds, its call record and process lines, which the airlock's lines hold,
// a release's values, and the exporter's horizon line. A release's line is its GrantUsed's fields.
// An Event type package audit's source seals that everyEvent holds no value of fails t by its
// name, so the inventory reads every one.
func recordTypes(t *testing.T) []reflect.Type {
	t.Helper()
	types := []reflect.Type{reflect.TypeFor[store.GrantLogEvent](), reflect.TypeFor[audit.Facts](),
		reflect.TypeFor[audit.GrantEvidence](), reflect.TypeFor[audit.CallEvidence](), reflect.TypeFor[audit.ProcessEvidence](),
		reflect.TypeFor[audit.ReleasedValue](), reflect.TypeFor[audit.HorizonLine]()}
	held := map[string]bool{}
	for _, e := range everyEvent {
		types = append(types, reflect.TypeOf(e))
		held[reflect.TypeOf(e).Name()] = true
	}
	for _, name := range sealedEventTypes(t) {
		if !held[name] {
			t.Errorf("audit.%s is an Event type, but everyEvent holds no value of it: the inventory of text fields does not read it", name)
		}
	}
	return types
}

// TestEveryTextFieldDeclaresItsSource holds the inventory of the text the broker writes into an
// audit row's detail and facts, a grant-log answer, a grant-log line, a release's line and the
// evidence of a judged grant: every text field of every Event type, of each detail type inside
// one, of audit.Facts, of store.GrantLogEvent and of each evidence record declares who wrote it
// (session, model, broker or operator) in its source tag. A field with no source, or one none of
// the four, fails by its name, so a field added to a record is placed on one side of the redactor
// or the other before it reaches one.
func TestEveryTextFieldDeclaresItsSource(t *testing.T) {
	t.Parallel()
	redacted := 0
	for _, typ := range recordTypes(t) {
		for _, field := range textFields(typ) {
			redacts, known := sources[field.source]
			switch {
			case field.source == "":
				t.Errorf("%s (%s) declares no source: tag it session, model, broker or operator", field.name, field.typ)
			case !known:
				t.Errorf("%s declares source %q, which is none of session, model, broker and operator", field.name, field.source)
			case redacts:
				redacted++
			}
		}
	}
	if redacted == 0 {
		t.Fatal("no text field of any record type is a session's or a model's: the inventory reads no field at all")
	}
}

// reach is the field path names in v, allocating each pointer and making each list of one on the
// way, so a field inside a call or a session's release can be set.
func reach(v reflect.Value, path []int) reflect.Value {
	for n, i := range path {
		v = v.Field(i)
		if n == len(path)-1 {
			break
		}
		switch v.Kind() {
		case reflect.Pointer:
			if v.IsNil() {
				v.Set(reflect.New(v.Type().Elem()))
			}
			v = v.Elem()
		case reflect.Slice:
			if v.Len() == 0 {
				v.Set(reflect.MakeSlice(v.Type(), 1, 1))
			}
			v = v.Index(0)
		}
	}
	return v
}

// plant sets field to text in the form its type takes: a session's typed text as redact makes it,
// a command of one argument holding text, a JSON object holding text, or text itself.
func plant(field reflect.Value, text string, redact audit.Redactor) {
	switch typ := field.Type(); {
	case typ == callerTextType:
		field.Set(reflect.ValueOf(redact.Text(text)))
	case typ == commandType:
		field.Set(reflect.ValueOf(redact.Command([]string{"curl", text})))
	case typ == rawType:
		raw, _ := json.Marshal(map[string]string{"note": text})
		field.SetBytes(raw)
	case typ.Kind() == reflect.String:
		field.SetString(text)
	case typ.Kind() == reflect.Pointer:
		held := reflect.New(typ.Elem())
		held.Elem().SetString(text)
		field.Set(held)
	case typ.Kind() == reflect.Slice:
		list := reflect.MakeSlice(typ, 1, 1)
		list.Index(0).SetString(text)
		field.Set(list)
	}
}

// writable is a copy of e, one of everyEvent, that can be set and names an actor, so it writes a
// row.
func writable(e audit.Event) reflect.Value {
	event := reflect.New(reflect.TypeOf(e)).Elem()
	event.Set(reflect.ValueOf(e))
	event.FieldByName("Actor").SetString("broker")
	return event
}

// rowOf is the row event writes, failing t when it writes none.
func rowOf(t *testing.T, event audit.Event) audit.Row {
	t.Helper()
	row, err := event.Row()
	if err != nil {
		t.Fatalf("%T writes no row: %v", event, err)
	}
	return row
}

// holds fails t for each of secrets text holds, naming where the text is from, and for each of
// kept it does not hold.
func holds(t *testing.T, where, text string, secrets, kept []string) {
	t.Helper()
	for _, secret := range secrets {
		if strings.Contains(text, secret) {
			t.Errorf("%s holds a planted secret of %d bytes", where, len(secret))
		}
	}
	for _, keep := range kept {
		if !strings.Contains(text, keep) {
			t.Errorf("%s lost %q, which is no secret it names", where, keep)
		}
	}
}

// TestEachCallerFieldIsRedacted plants credentials of every known shape (a GitHub token, an AWS
// key id, a Slack token, a PEM private key) and the values one release handed out (above, at and
// below eight bytes) in each field a session or a model writes, and reads what each record
// projection writes of it: every Event type's row, a stored row's detail by its kind (including
// shapes and keys no current writer writes), and the grant-log line. Every known shape is gone
// from all of them; a release's values of eight bytes or more are gone from what that release
// writes and the shorter one is kept; two values that overlap leave one marker; each string of a
// stored JSON value is a value of its own; a command's argument the cut ended loses the start of
// a token or of a value at its end, as a call's reason the cut may have ended does. What the
// broker or an operator wrote is kept as written.
func TestEachCallerFieldIsRedacted(t *testing.T) {
	t.Parallel()
	redact := audit.NewRedactor(handedOut)
	t.Run("every session and model field of every row", func(t *testing.T) {
		planted := 0
		for _, e := range everyEvent {
			typ := reflect.TypeOf(e)
			for _, field := range textFields(typ) {
				if !sources[field.source] {
					continue
				}
				planted++
				event := writable(e)
				plant(reach(event, field.path), callerText, redact)
				row := rowOf(t, event.Interface().(audit.Event))
				secrets, kept := knownShapes, []string(nil)
				if field.source == "session" {
					// A session's text is the release's, whose redactor reads its values.
					secrets, kept = append(slices.Clone(knownShapes), aboveEight, atEight), []string{belowEight}
				}
				holds(t, field.name+"'s row", string(row.Detail), secrets, kept)
			}
		}
		if planted == 0 {
			t.Fatal("no Event type has a session's or a model's field to plant in")
		}
	})

	t.Run("a release's values", func(t *testing.T) {
		const stored = `{"user":"app","auth":{"password":"not-a-secret-pw-0001"},"host":"db"}`
		for _, row := range []struct {
			name       string
			handedOut  []string
			text, want string
		}{
			{"each string of a stored JSON value", append([]string{stored}, audit.JSONStrings(stored)...),
				"psql postgresql://app:not-a-secret-pw-0001@db/app", "psql postgresql://app:[redacted]@db/app"},
			{"two values that overlap", []string{"abcdefghij", "efghijklmn"}, "abcdefghijklmn!", "[redacted]!"},
			{"above, at and below eight bytes", handedOut, aboveEight + " " + atEight + " " + belowEight, "[redacted] [redacted] " + belowEight},
		} {
			t.Run(row.name, func(t *testing.T) {
				used := audit.GrantUsed{Actor: "broker", Reason: audit.NewRedactor(row.handedOut).Text(row.text)}
				var detail struct{ Reason string }
				if err := json.Unmarshal(rowOf(t, used).Detail, &detail); err != nil {
					t.Fatal(err)
				}
				if detail.Reason != row.want {
					t.Errorf("the row's reason is %q, want %q", detail.Reason, row.want)
				}
			})
		}
	})

	t.Run("an end a cut ran through", func(t *testing.T) {
		command := redact.Command([]string{
			"echo", strings.Repeat("a", 250) + gitHubToken, strings.Repeat("b", 248) + aboveEight, pemKey,
		}).Args()
		want := []string{"echo", strings.Repeat("a", 250) + "[redac", strings.Repeat("b", 248) + "[redacte", "[redacted]"}
		if !slices.Equal(command, want) {
			t.Errorf("the command holds arguments of %v bytes, want %q", argLengths(command), want)
		}
		cut := redact.CutText("ask for it, " + gitHubToken[:10]).String()
		if cut != "ask for it, [redacted]" {
			t.Errorf("a call's reason the cut ended in a token's start is %d bytes, want the start redacted", len(cut))
		}
	})

	t.Run("a stored row's detail, by its kind", func(t *testing.T) {
		for _, row := range []struct {
			kind   audit.Kind
			detail string
			kept   []string
		}{
			{kind: audit.KindGrantUsed,
				detail: `{"names":["WORKER_TOKEN"],"reason":` + quoted(callerText) + `,"call_reason":` + quoted(callerText) +
					`,"command":["curl",` + quoted(strings.Repeat("a", 248)+gitHubToken[:8]) + `,` + quoted(awsKey) + `],"secrets":[` + quoted(slackToken) + `]}`,
				kept: []string{"WORKER_TOKEN", belowEight, aboveEight}},
			{kind: audit.KindRequestDenied, detail: `{"detail":` + quoted(callerText) + `,"record_id":"rec-1"}`, kept: []string{"rec-1"}},
			{kind: audit.KindRequestGranted,
				detail: `{"judge_evidence":{"issue_key":` + quoted(callerText) + `,"names":[{"name":` + quoted(callerText) + `}]}}`},
			{kind: audit.KindGrantUsed,
				detail: `{"incarnation":` + quoted(callerText) + `,"values":[{"name":` + quoted(callerText) + `,"value_version":` + quoted(callerText) + `}]}`},
			{kind: audit.KindRequestJudged,
				detail: `{"model":"m-1","reason":` + quoted(callerText) + `,"raw_answer":` + quoted(callerText) + `,"error":` + quoted(callerText) +
					`,"calls":[{"key":"DEEL_API_KEY","reason":` + quoted(callerText) + `,"error":` + quoted(callerText) + `,"verdict":"denied"}],` +
					`"tokens":{"input":123456789012345678901234567890},"checks":[{"check":"lifetime","passed":true}]}`,
				kept: []string{"m-1", "DEEL_API_KEY", "lifetime", "123456789012345678901234567890"}},
			{kind: "legacy.kind", detail: `{"note":{"deep":[` + quoted(callerText) + `,7.50]},"other":` + quoted(pemKey) + `}`, kept: []string{"7.50"}},
			{kind: audit.KindGrantUsed, detail: quoted(callerText)},
		} {
			t.Run(string(row.kind), func(t *testing.T) {
				projected, err := audit.ProjectDetail(row.kind, json.RawMessage(row.detail))
				if err != nil {
					t.Fatalf("ProjectDetail(%s) = %v", row.kind, err)
				}
				// No release's values are stored, so a stored row's projection names known shapes
				// alone, and the start of a token a command's cut ran through.
				holds(t, "the projected "+string(row.kind)+" detail", string(projected), append(slices.Clone(knownShapes), gitHubToken[:8]), row.kept)
			})
		}
		// A key the broker writes is answered as stored, whatever it holds.
		projected, err := audit.ProjectDetail(audit.KindEnrollmentCreated, json.RawMessage(`{"kind":"pod","runtime_id":`+quoted(gitHubToken)+`}`))
		if err != nil || !strings.Contains(string(projected), gitHubToken) {
			t.Errorf("an enrollment.created row's runtime_id was not answered as stored: %v", err)
		}
		if _, err := audit.ProjectDetail(audit.KindGrantUsed, json.RawMessage(`{"reason":`)); err == nil {
			t.Error("ProjectDetail answered a detail that is no JSON; want it refused")
		}
	})

	t.Run("every new row's detail projects to itself", func(t *testing.T) {
		for _, e := range everyEvent {
			typ := reflect.TypeOf(e)
			event := writable(e)
			for _, field := range textFields(typ) {
				if field.typ == reflect.TypeFor[audit.Kind]() || field.typ == reflect.TypeFor[audit.AdoptionRule]() || strings.HasSuffix(field.name, ".Actor") {
					continue
				}
				text := gitHubToken
				if strings.HasPrefix(field.name, "RequestDecided.Detail.JudgeEvidence.") ||
					field.name == "GrantUsed.Incarnation" || strings.HasPrefix(field.name, "GrantUsed.Values.") {
					// R13 evidence passes through the archive's redactor too; valid fixed-form
					// values contain no credential, so the row still projects to itself.
					text = "kept-" + field.name
				}
				plant(reach(event, field.path), text, redact)
			}
			row := rowOf(t, event.Interface().(audit.Event))
			projected, err := audit.ProjectDetail(row.Kind, row.Detail)
			if err != nil {
				t.Fatalf("ProjectDetail(%s) = %v", row.Kind, err)
			}
			var before, after any
			if json.Unmarshal(row.Detail, &before) != nil || json.Unmarshal(projected, &after) != nil || !reflect.DeepEqual(before, after) {
				t.Errorf("a %s row's detail of %d bytes projects to %d bytes that say something else: a key its shape lacks is redacted as a session's", row.Kind, len(row.Detail), len(projected))
			}
		}
	})

	t.Run("the grant-log line", func(t *testing.T) {
		ev := reflect.New(reflect.TypeFor[store.GrantLogEvent]()).Elem()
		ev.FieldByName("Kind").SetString(string(audit.KindGrantUsed))
		kept := []string{}
		for _, field := range textFields(ev.Type()) {
			if field.name == "GrantLogEvent.Kind" {
				continue
			}
			text := callerText
			if !sources[field.source] {
				text = "kept-" + field.name
				kept = append(kept, text)
			}
			plant(reach(ev, field.path), text, redact)
		}
		capture := &logtest.Recorder{}
		store.LogGrantEvent(slog.New(capture), ev.Interface().(store.GrantLogEvent))
		var line strings.Builder
		for _, r := range capture.Records() {
			r.Attrs(func(a slog.Attr) bool {
				fmt.Fprintf(&line, "%s=%v\n", a.Key, a.Value.Any())
				return true
			})
		}
		holds(t, "the grant-log line", line.String(), knownShapes, kept)
	})
}

// quoted is s as a JSON string.
func quoted(s string) string {
	raw, _ := json.Marshal(s)
	return string(raw)
}
