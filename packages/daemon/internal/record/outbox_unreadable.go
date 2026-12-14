package record

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
)

// UnreadableWhy identifies the part of a stored row this build cannot read.
type UnreadableWhy string

const (
	UnreadableKind UnreadableWhy = "kind"
	UnreadableCrit UnreadableWhy = "crit"
	UnreadableShape UnreadableWhy = "shape"
	UnreadableValue UnreadableWhy = "value"
)

// Unreadable is a verdict on a stored row, not a transient failure.
type Unreadable struct { Why UnreadableWhy; Detail string }

func (u *Unreadable) Error() string {
	return fmt.Sprintf("this build cannot read outbox row: %s: %s", u.Why, u.Detail)
}

// removedDesignStep is the gate step that the preceding release could queue.
const removedDesignStep DesignStep = "decisions"

// CritNames is the set of must-understand payload keys this build knows per kind.
var CritNames = map[OutboxKind][]string{
	OutboxKindClaimRelease: {"session"},
	OutboxKindIssueSuspend: {"podUid", "turnStart"},
	OutboxKindMergeForward: {"why"},
}

type outboxJSONDecoder struct {
	decoder *json.Decoder
	fields map[string]json.RawMessage
	decoded bool
}

type outboxJSONField struct {
	name string
	index []int
}

// outboxJSONFields caches the top-level JSON fields of the payload structs. Anonymous struct
// fields are flattened, as encoding/json flattens StepRecord's optional embedded records.
var outboxJSONFields sync.Map

func payloadFields(typ reflect.Type) []outboxJSONField {
	if fields, ok := outboxJSONFields.Load(typ); ok { return fields.([]outboxJSONField) }
	var fields []outboxJSONField
	var visit func(reflect.Type, []int)
	visit = func(current reflect.Type, prefix []int) {
		for i := range current.NumField() {
			field := current.Field(i)
			if !field.IsExported() { continue }
			name := strings.Split(field.Tag.Get("json"), ",")[0]
			if name == "-" { continue }
			index := append(slices.Clone(prefix), i)
			underlying := field.Type
			if underlying.Kind() == reflect.Pointer { underlying = underlying.Elem() }
			if field.Anonymous && name == "" && underlying.Kind() == reflect.Struct {
				visit(underlying, index)
				continue
			}
			if name == "" { name = field.Name }
			fields = append(fields, outboxJSONField{name: name, index: index})
		}
	}
	visit(typ, nil)
	actual, _ := outboxJSONFields.LoadOrStore(typ, fields)
	return actual.([]outboxJSONField)
}

// Decode parses the payload object once, then decodes each known field from its raw value.
// The exact crit key is separate from encoding/json's case-insensitive payload-field matching.
func (d *outboxJSONDecoder) Decode(value any) error {
	if d.decoded { return d.decoder.Decode(value) }
	d.decoded = true
	if err := d.decoder.Decode(&d.fields); err != nil { return err }
	dest := reflect.ValueOf(value).Elem()
	fields := payloadFields(dest.Type())
	for name, raw := range d.fields {
		if name == "crit" { continue }
		var selected *outboxJSONField
		for i := range fields {
			if fields[i].name == name { selected = &fields[i]; break }
			if selected == nil && strings.EqualFold(fields[i].name, name) { selected = &fields[i] }
		}
		if selected == nil { continue }
		field := dest
		for _, index := range selected.index {
			if field.Kind() == reflect.Pointer {
				if field.IsNil() { field.Set(reflect.New(field.Type().Elem())) }
				field = field.Elem()
			}
			field = field.Field(index)
		}
		if err := json.Unmarshal(raw, field.Addr().Interface()); err != nil { return err }
	}
	return nil
}

func (d *outboxJSONDecoder) checkCrit(row OutboxRow) *Unreadable {
	crit, present := d.fields["crit"]
	if !present { return nil }
	var members []json.RawMessage
	if err := json.Unmarshal(crit, &members); err != nil || members == nil {
		return &Unreadable{Why: UnreadableCrit, Detail: fmt.Sprintf("row %d: crit is not an array of strings", row.ID)}
	}
	for _, member := range members {
		var name string
		if err := json.Unmarshal(member, &name); err != nil || string(member) == "null" || !slices.Contains(CritNames[row.Kind], name) {
			return &Unreadable{Why: UnreadableCrit, Detail: fmt.Sprintf("row %d: unknown crit name %s", row.ID, member)}
		}
	}
	return nil
}
