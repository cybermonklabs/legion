package leancopy

import (
	"fmt"
	"reflect"

	"github.com/sjawhar/legion/daemon/internal/core/delivery"
	"github.com/sjawhar/legion/daemon/internal/core/leancodec"
	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
)

// Step is a step of the Go core, or of a faulted copy of it that a planted fault runs.
type Step func(delivery.Limits, delivery.State, delivery.Event) (delivery.State, []delivery.Effect)

// Difference is the first event at which the Go step and the Lean copy disagree.
type Difference struct {
	// Index is the event's place in the sequence, from 0.
	Index int
	Event delivery.Event
	// Field is the path of the first value that differs, the effects before the state:
	// Effects[3].Prompt.Send or State.Tasks[2].Note, and a list's path with .len where the two
	// lists differ in length.
	Field string
	// Go and Lean are the two values at Field.
	Go, Lean any
}

func (d *Difference) Error() string {
	return fmt.Sprintf("event %d, %s %+v: %s differs\n go:   %#v\n lean: %#v",
		d.Index, d.Event.Kind, d.Event, d.Field, d.Go, d.Lean)
}

// Compare gives each event of the sequence to the Go step and to the Lean copy, which keeps its
// state between events, and answers the first event at which the state or the effect list
// differs, with the first value that does. It answers nil when every event agrees.
func Compare(step Step, l delivery.Limits, s delivery.State, events []delivery.Event) error {
	handle, err := Copy.Load(append(Encode(l), Encode(s)...))
	if err != nil {
		return err
	}
	defer handle.Close()
	for i, e := range events {
		next, effects := step(l, s, e)
		answer, err := handle.Step(Encode(e))
		if err != nil {
			return fmt.Errorf("event %d, %s: %w", i, e.Kind, err)
		}
		r := leancodec.NewReader(answer)
		leanState := GetAs(r, delivery.State{}).(delivery.State)
		leanEffects := GetAs(r, []delivery.Effect(nil)).([]delivery.Effect)
		if err := r.Done(); err != nil {
			return fmt.Errorf("event %d, %s: the copy's answer does not read back: %w", i, e.Kind, err)
		}
		if field, goValue, leanValue := firstDiff("Effects", reflect.ValueOf(effects), reflect.ValueOf(leanEffects)); field != "" {
			return &Difference{Index: i, Event: e, Field: field, Go: goValue, Lean: leanValue}
		}
		if field, goValue, leanValue := firstDiff("State", reflect.ValueOf(next), reflect.ValueOf(leanState)); field != "" {
			return &Difference{Index: i, Event: e, Field: field, Go: goValue, Lean: leanValue}
		}
		s = next
	}
	return nil
}

// firstDiff walks a and b in field order and names the first place they differ, with the two values
// there, "" where they are equal. It finds a difference wherever reflect.DeepEqual does: a nil list
// differs from an empty one, since Step returns nil for every list it empties.
func firstDiff(path string, a, b reflect.Value) (string, any, any) {
	switch a.Kind() {
	case reflect.Struct:
		for i := range a.NumField() {
			if p, x, y := firstDiff(path+"."+a.Type().Field(i).Name, a.Field(i), b.Field(i)); p != "" {
				return p, x, y
			}
		}
	case reflect.Slice:
		for i := range min(a.Len(), b.Len()) {
			if p, x, y := firstDiff(fmt.Sprintf("%s[%d]", path, i), a.Index(i), b.Index(i)); p != "" {
				return p, x, y
			}
		}
		if a.Len() != b.Len() {
			return path + ".len", a.Len(), b.Len()
		}
		if a.IsNil() != b.IsNil() {
			return path, a.Interface(), b.Interface()
		}
	default:
		if !reflect.DeepEqual(a.Interface(), b.Interface()) {
			return path, a.Interface(), b.Interface()
		}
	}
	return "", nil, nil
}

// Linked says whether this build links the Lean copy.
func Linked() bool { return leanlink.Available }
