package record

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/store"
)

// agreementCase is one row the agreement test judges: the class of refusal its payload was changed
// within, what was changed, the enumerated path it changes for that class, and the row.
type agreementCase struct {
	class, label, path string
	row                OutboxRow
}

// Within the five things the predicate of readable rows reads — the kind, the crit names, the
// closed enumerated values, the JSON type of each declared key at every depth, and each kind's
// required keys — the predicate admits a row exactly when the decoder does. The rows are each
// predicate sample (predicateSamples) changed in one of those five ways. A field the decoder reads
// through an UnmarshalJSON of its own, or into an interface, is the decode's to judge, and no
// change is made at or beneath it.
func TestThePredicateOfReadableRowsAgreesWithTheDecoderWithinWhatItReads(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	var cases []agreementCase
	for _, payload := range predicateSamples(at) {
		cases = append(cases, agreementCasesOf(t, payload, at)...)
	}
	admitted := sqlAdmits(t, st, cases)
	type tally struct{ cases, refused, disagreements int }
	classes := map[string]*tally{}
	for _, class := range []string{"kind", "crit", "enumerated", "type", "required"} {
		classes[class] = &tally{}
	}
	reported := 0
	for i, c := range cases {
		_, unreadable := DecodeOutboxPayload(c.row)
		count := classes[c.class]
		count.cases++
		if unreadable != nil {
			count.refused++
		}
		if (unreadable == nil) == admitted[i] {
			continue
		}
		count.disagreements++
		if reported++; reported <= 80 {
			t.Errorf("%s/%s, %s change %s: the decoder's verdict is %v and the predicate admits it: %t (%s)",
				c.row.Kind, c.class, c.class, c.label, unreadable, admitted[i], c.row.Payload)
		}
	}
	for _, class := range slices.Sorted(maps.Keys(classes)) {
		count := classes[class]
		t.Logf("%s: %d rows, %d the decoder refuses, %d disagreements", class, count.cases, count.refused, count.disagreements)
		if count.cases == 0 || count.refused == 0 {
			t.Errorf("the class %s judged %d rows and the decoder refused %d: the test cannot fail for it", class, count.cases, count.refused)
		}
	}
	reached := map[string]int{}
	for _, c := range cases {
		if c.path != "" {
			reached[string(c.row.Kind)+":"+c.path]++
		}
	}
	for _, entry := range enumeratedFields {
		if reached[string(entry.Kind)+":"+entry.Path] == 0 {
			t.Errorf("no change reaches the enumerated path %s of %s: no sample holds a value there, so the test cannot fail for it", entry.Path, entry.Kind)
		}
	}
}

// sqlAdmits is the predicate of readable rows over each case's row, stored on no lane, in the order
// of cases: false where it refuses the row or answers NULL, as a statement's WHERE leaves it out.
// The rows are judged in one statement over a temporary table named outbox, which the predicate's
// column names resolve to before the store's own.
func sqlAdmits(t *testing.T, st *store.Store, cases []agreementCase) []bool {
	t.Helper()
	admitted := make([]bool, len(cases))
	ids := make([]int64, len(cases))
	kinds, issues, payloads := make([]string, len(cases)), make([]string, len(cases)), make([]string, len(cases))
	for i, c := range cases {
		ids[i], kinds[i], issues[i], payloads[i] = int64(i), string(c.row.Kind), c.row.Issue, string(c.row.Payload)
	}
	inTx(t, st, func(tx pgx.Tx) {
		ctx := t.Context()
		if _, err := tx.Exec(ctx, `create temporary table outbox (id bigint primary key, kind text not null, issue text not null,
			payload jsonb not null, lane text) on commit drop`); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `insert into outbox (id, kind, issue, payload)
			select * from unnest($1::bigint[], $2::text[], $3::text[], $4::text[]::jsonb[])`, ids, kinds, issues, payloads); err != nil {
			t.Fatal(err)
		}
		rows, err := tx.Query(ctx, `select id, coalesce((`+string(outboxReadable)+`), false) from outbox`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		judged := 0
		for rows.Next() {
			var id int64
			var readable bool
			if err := rows.Scan(&id, &readable); err != nil {
				t.Fatal(err)
			}
			admitted[id] = readable
			judged++
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		if judged != len(cases) {
			t.Fatalf("the predicate judged %d of %d rows", judged, len(cases))
		}
	})
	return admitted
}

// agreementCasesOf is payload's row changed in each of the five ways the predicate reads.
func agreementCasesOf(t *testing.T, payload OutboxPayload, at time.Time) []agreementCase {
	t.Helper()
	kind := payload.OutboxKind()
	row, err := NewOutboxRow(exampleRowIssue(kind), payload, at)
	if err != nil {
		t.Fatal(err)
	}
	if _, unreadable := DecodeOutboxPayload(row); unreadable != nil {
		t.Fatalf("the %s sample does not decode: %v", kind, unreadable)
	}
	doc := decodeDocument(t, row.Payload)
	var cases []agreementCase
	emit := func(class, label string, edit func(doc map[string]any)) {
		changed := decodeDocument(t, row.Payload)
		edit(changed)
		encoded, err := json.Marshal(changed)
		if err != nil {
			t.Fatal(err)
		}
		c := row
		c.Payload = encoded
		cases = append(cases, agreementCase{class: class, label: label, row: c})
	}
	unknownKind := row
	unknownKind.Kind = "probe_unknown_kind"
	cases = append(cases, agreementCase{class: "kind", label: "a kind no build declares", row: unknownKind})

	crits := []any{[]any{}, []any{"probe-unknown-crit"}, []any{json.Number("1")}, []any{nil}, "probe", map[string]any{}, nil}
	for _, name := range CritNames[kind] {
		crits = append(crits, []any{name}, []any{[]any{name}}, []any{name, "probe-unknown-crit"})
	}
	for _, crit := range crits {
		emit("crit", fmt.Sprintf("crit = %s", mustJSON(t, crit)), func(doc map[string]any) { doc["crit"] = crit })
	}

	for _, entry := range enumeratedFields {
		if entry.Kind != kind {
			continue
		}
		steps := pathSteps(entry.Path)
		places := locations(doc, steps)
		if len(places) == 0 && len(steps) == 1 {
			// A top-level key the sample omits is written; a nested one would need parents whose
			// other keys the decoder may require, which is not the enumerated value's verdict.
			places = [][]any{steps}
		}
		for _, at := range places {
			for _, value := range []any{"probe-unknown-word", "", nil, json.Number("7"), true, []any{}, map[string]any{}, []any{"probe-unknown-word"}} {
				emit("enumerated", fmt.Sprintf("%s at %v = %s", entry.Path, at, mustJSON(t, value)), func(doc map[string]any) { setAt(doc, at, value) })
				cases[len(cases)-1].path = entry.Path
			}
			if key, ok := at[len(at)-1].(string); ok {
				emit("enumerated", fmt.Sprintf("%s at %v removed", entry.Path, at), func(doc map[string]any) { removeAt(doc, at[:len(at)-1], key) })
				cases[len(cases)-1].path = entry.Path
			}
			for i := len(at) - 1; i >= 0; i-- {
				if _, index := at[i].(int); index {
					emit("enumerated", fmt.Sprintf("%s at %v, its element null", entry.Path, at[:i+1]), func(doc map[string]any) { setAt(doc, at[:i+1], nil) })
					cases[len(cases)-1].path = entry.Path
					break
				}
			}
		}
	}

	for scope, keys := range requiredKeys {
		if scope.Kind != kind || scope.Discriminator != "" && doc[scope.Discriminator] != scope.Value {
			continue
		}
		for _, key := range keys {
			emit("required", "without "+key, func(doc map[string]any) { delete(doc, key) })
			emit("required", key+" = null", func(doc map[string]any) { doc[key] = nil })
			fields := fieldsOf(reflect.TypeOf(payload))
			if field, ok := fields.byName[key]; ok && !fields.quoted[key] {
				if typ, _ := zeroLiteral(field); typ != "" {
					zero := map[string]any{"string": "", "number": json.Number("0"), "boolean": false}[typ]
					emit("required", fmt.Sprintf("%s = %s", key, mustJSON(t, zero)), func(doc map[string]any) { doc[key] = zero })
				}
			}
		}
	}

	typeChanges(reflect.TypeOf(payload), doc, nil, 0, func(path []any, label string, value any) {
		emit("type", label, func(doc map[string]any) { setAt(doc, path, value) })
	})
	return cases
}

// wrongValues holds one value of each JSON type, by the name jsonpath's type() gives it.
var wrongValues = map[string]any{
	"string":  "probe",
	"number":  json.Number("7"),
	"boolean": true,
	"array":   []any{},
	"object":  map[string]any{},
}

// typeChanges calls change with each value of a JSON type other than its field's that a key of the
// struct type t can be set to, at value (the object at path, nil where the payload holds none), and
// the same beneath each struct, array, slice and map field, as deep as the predicate reads
// (typedDepth).
func typeChanges(t reflect.Type, value any, path []any, depth int, change func(path []any, label string, value any)) {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if depth > typedDepth || t.Kind() != reflect.Struct || jsonType(t) != "object" {
		return
	}
	object, _ := value.(map[string]any)
	fields := fieldsOf(t)
	for _, name := range slices.Sorted(maps.Keys(fields.byName)) {
		field := fields.byName[name]
		typ := jsonType(field)
		if fields.quoted[name] {
			typ = "string"
		}
		if typ == "" {
			continue
		}
		at := append(slices.Clone(path), name)
		wrongTypes(typ, at, change)
		if !fields.quoted[name] {
			beneath(field, object[name], at, depth+1, change)
		}
	}
}

// beneath is typeChanges for what a value of type t at path holds: the keys of a struct, the
// elements of an array or slice, the values of a map. Where the payload holds none, the first
// element or value is the one changed.
func beneath(t reflect.Type, value any, path []any, depth int, change func(path []any, label string, value any)) {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch {
	case jsonType(t) == "object" && t.Kind() == reflect.Struct:
		typeChanges(t, value, path, depth, change)
	case jsonType(t) == "object" && t.Kind() == reflect.Map && t.Key().Kind() == reflect.String:
		key := "probe-key"
		if values, ok := value.(map[string]any); ok && len(values) > 0 {
			key = slices.Sorted(maps.Keys(values))[0]
		}
		element(t.Elem(), lookup(value, key), append(slices.Clone(path), key), depth, change)
	case jsonType(t) == "array":
		element(t.Elem(), lookup(value, 0), append(slices.Clone(path), 0), depth, change)
	}
}

func element(t reflect.Type, value any, path []any, depth int, change func(path []any, label string, value any)) {
	typ := jsonType(t)
	if typ == "" || depth > typedDepth {
		return
	}
	wrongTypes(typ, path, change)
	beneath(t, value, path, depth+1, change)
}

func wrongTypes(typ string, path []any, change func(path []any, label string, value any)) {
	for _, other := range slices.Sorted(maps.Keys(wrongValues)) {
		if other != typ {
			change(path, fmt.Sprintf("%v, a %s, = a %s", path, typ, other), wrongValues[other])
		}
	}
}

func lookup(value any, step any) any {
	switch step := step.(type) {
	case string:
		object, _ := value.(map[string]any)
		return object[step]
	case int:
		array, _ := value.([]any)
		if step < len(array) {
			return array[step]
		}
	}
	return nil
}

// setAt writes value at path in doc, making each object and array the path needs where doc holds
// none: an object for a key, an array of one element for an index.
func setAt(doc map[string]any, path []any, value any) {
	var container any = doc
	for i, step := range path {
		last := i == len(path)-1
		var next any
		if !last {
			if _, index := path[i+1].(int); index {
				next = []any{nil}
			} else {
				next = map[string]any{}
			}
		}
		switch step := step.(type) {
		case string:
			object := container.(map[string]any)
			if last {
				object[step] = value
				return
			}
			child := object[step]
			if !sameShape(child, next) {
				object[step] = next
				child = next
			}
			container = child
		case int:
			array := container.([]any)
			if last {
				array[step] = value
				return
			}
			child := array[step]
			if !sameShape(child, next) {
				array[step] = next
				child = next
			}
			container = child
		}
	}
}

// removeAt deletes key from the object at path in doc, where doc holds one.
func removeAt(doc map[string]any, path []any, key string) {
	var container any = doc
	for _, step := range path {
		container = lookup(container, step)
	}
	if object, ok := container.(map[string]any); ok {
		delete(object, key)
	}
}

func sameShape(a, b any) bool {
	_, aObject := a.(map[string]any)
	_, bObject := b.(map[string]any)
	aArray, aIsArray := a.([]any)
	_, bIsArray := b.([]any)
	return aObject && bObject || aIsArray && bIsArray && len(aArray) > 0
}

// pathSteps is a jsonpath of the form $.a.b[*].c as its steps: each key, and -1 for each [*].
func pathSteps(path string) []any {
	var steps []any
	for _, part := range strings.Split(strings.TrimPrefix(path, "$."), ".") {
		name, array := strings.CutSuffix(part, "[*]")
		steps = append(steps, name)
		if array {
			steps = append(steps, -1)
		}
	}
	return steps
}

// locations is each place in doc that steps names, a -1 standing for every element of the array
// there.
func locations(doc any, steps []any) [][]any {
	if len(steps) == 0 {
		return [][]any{nil}
	}
	var found [][]any
	switch step := steps[0].(type) {
	case string:
		object, ok := doc.(map[string]any)
		if !ok {
			return nil
		}
		child, present := object[step]
		if !present {
			return nil
		}
		for _, rest := range locations(child, steps[1:]) {
			found = append(found, append([]any{step}, rest...))
		}
	case int:
		array, ok := doc.([]any)
		if !ok {
			return nil
		}
		for i, child := range array {
			for _, rest := range locations(child, steps[1:]) {
				found = append(found, append([]any{i}, rest...))
			}
		}
	}
	return found
}

func decodeDocument(t *testing.T, payload []byte) map[string]any {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.UseNumber()
	var doc map[string]any
	if err := decoder.Decode(&doc); err != nil {
		t.Fatal(err)
	}
	return doc
}

func mustJSON(t *testing.T, value any) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}
