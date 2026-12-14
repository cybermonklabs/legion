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

type outboxJSONFieldTable struct {
	fields []outboxJSONField
	byName map[string][]int
}

// The top-level embedded fields are StepRecord's PlanRating and StepExperiment and
// PlanRecord's PlanDocument. Nested values are decoded by encoding/json itself.
var outboxJSONFields sync.Map

func payloadFields(typ reflect.Type) outboxJSONFieldTable {
	if fields, ok := outboxJSONFields.Load(typ); ok { return fields.(outboxJSONFieldTable) }
	table := outboxJSONFieldTable{byName: make(map[string][]int)}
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
			table.fields = append(table.fields, outboxJSONField{name: name, index: index})
			table.byName[name] = index
		}
	}
	visit(typ, nil)
	actual, _ := outboxJSONFields.LoadOrStore(typ, table)
	return actual.(outboxJSONFieldTable)
}

// Decode reads object members in order and retains the last value of each exact key. It then
// decodes known fields from those raw values; differently cased names are unknown keys.
func (d *outboxJSONDecoder) Decode(value any) error {
	if d.decoded { return d.decoder.Decode(value) }
	d.decoded = true
	token, err := d.decoder.Token()
	if err != nil { return err }
	if token == nil { return nil }
	if token != json.Delim('{') {
		return fmt.Errorf("outbox payload is not a JSON object")
	}
	type member struct {
		name string
		raw json.RawMessage
	}
	var members []member
	positions := make(map[string]int)
	d.fields = make(map[string]json.RawMessage)
	for d.decoder.More() {
		key, err := d.decoder.Token()
		if err != nil { return err }
		name, ok := key.(string)
		if !ok { return fmt.Errorf("outbox payload has a non-string key") }
		var raw json.RawMessage
		if err := d.decoder.Decode(&raw); err != nil { return err }
		d.fields[name] = raw
		if pos, exists := positions[name]; exists {
			members[pos].raw = raw
		} else {
			positions[name] = len(members)
			members = append(members, member{name: name, raw: raw})
		}
	}
	if _, err := d.decoder.Token(); err != nil { return err }
	dest := reflect.ValueOf(value).Elem()
	fields := payloadFields(dest.Type()).byName
	for _, member := range members {
		if member.name == "crit" { continue }
		indexes, exists := fields[member.name]
		if !exists { continue }
		field := dest
		for _, index := range indexes {
			if field.Kind() == reflect.Pointer {
				if field.IsNil() { field.Set(reflect.New(field.Type().Elem())) }
				field = field.Elem()
			}
			field = field.Field(index)
		}
		if err := json.Unmarshal(member.raw, field.Addr().Interface()); err != nil { return err }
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
