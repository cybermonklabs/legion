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
	// Field is "state" or "effects".
	Field     string
	Go, Lean  any
}

func (d *Difference) Error() string {
	return fmt.Sprintf("event %d, %s %+v: the %s differ\n go:   %+v\n lean: %+v",
		d.Index, d.Event.Kind, d.Event, d.Field, d.Go, d.Lean)
}

// Compare gives each event of the sequence to the Go step and to the Lean copy, which keeps its
// state between events, and answers the first event at which the whole state or the whole effect
// list differs. It answers nil when every event agrees.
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
		if !reflect.DeepEqual(effects, leanEffects) {
			return &Difference{Index: i, Event: e, Field: "effects", Go: effects, Lean: leanEffects}
		}
		if !reflect.DeepEqual(next, leanState) {
			return &Difference{Index: i, Event: e, Field: "state", Go: next, Lean: leanState}
		}
		s = next
	}
	return nil
}

// Linked says whether this build links the Lean copy.
func Linked() bool { return leanlink.Available }
