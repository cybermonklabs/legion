package leancopy

import (
	"bytes"
	"fmt"
	"reflect"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/core/leancodec"
	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
	"github.com/sjawhar/legion/daemon/internal/core/sessions"
)

// Stepper is sessions.Step, or Step wrapped to plant a fault.
type Stepper func(sessions.Limits, sessions.State, sessions.Event) (sessions.State, []sessions.Effect)

// Difference is the first event at which the Go step and the copy disagree.
type Difference struct {
	// Index is the event's place in the sequence, from 0.
	Index int
	Event sessions.Event
	// Field names the first field that differs, as a path from the step's answer.
	Field string
	Go    string
	Lean  string
}

func (d *Difference) Error() string {
	return fmt.Sprintf("event %d (%s, at %d): %s is %s in Go and %s in the copy", d.Index, d.Event.Kind, d.Event.At,
		d.Field, d.Go, d.Lean)
}

// answer is a step's answer as one value, so the two sides compare and encode alike.
type answer struct {
	State   sessions.State
	Effects []sessions.Effect
}

func putAnswer(w *leancodec.Writer, a answer) {
	PutState(w, a.State)
	leancodec.List(w, a.Effects, PutEffect)
}

func getAnswer(r *leancodec.Reader) answer {
	return answer{State: GetState(r), Effects: leancodec.ReadList(r, GetEffect)}
}

// Compare runs events from start through step and through the copy, and returns the first
// event after which the next state or the effects differ, or nil when none does.
func Compare(copy leanlink.Module, step Stepper, l sessions.Limits, start sessions.State,
	events []sessions.Event) (*Difference, error) {
	var w leancodec.Writer
	PutLimits(&w, l)
	PutState(&w, start)
	h, err := copy.Load(w.Bytes())
	if err != nil {
		return nil, err
	}
	defer h.Close()
	s := start
	for i, e := range events {
		var ew leancodec.Writer
		PutEvent(&ew, e)
		got, err := h.Step(ew.Bytes())
		if err != nil {
			return nil, fmt.Errorf("event %d (%s): %w", i, e.Kind, err)
		}
		next, effects := step(l, s, e)
		want := answer{State: next, Effects: effects}
		var aw leancodec.Writer
		putAnswer(&aw, want)
		if !bytes.Equal(aw.Bytes(), got) {
			r := leancodec.NewReader(got)
			lean := getAnswer(r)
			if err := r.Done(); err != nil {
				return nil, fmt.Errorf("event %d (%s): the copy's answer does not read back: %w", i, e.Kind, err)
			}
			field, g, l := firstDiff("", reflect.ValueOf(want), reflect.ValueOf(lean))
			return &Difference{Index: i, Event: e, Field: field, Go: g, Lean: l}, nil
		}
		s = next
	}
	return nil, nil
}

// Run makes n events from gen, starting at start, the generator reading Go's state before each.
func Run(gen *Gen, step Stepper, l sessions.Limits, start sessions.State, n int) []sessions.Event {
	events := make([]sessions.Event, 0, n)
	s := start
	for range n {
		e := gen.Next(s)
		events = append(events, e)
		s, _ = step(l, s, e)
	}
	return events
}

// firstDiff walks a and b in field order and names the first place they differ; an empty list
// and a nil list are the same, as the encoding has them.
func firstDiff(path string, a, b reflect.Value) (string, string, string) {
	switch a.Kind() {
	case reflect.Struct:
		for i := range a.NumField() {
			if p, x, y := firstDiff(path+"."+a.Type().Field(i).Name, a.Field(i), b.Field(i)); p != "" {
				return p, x, y
			}
		}
		return "", "", ""
	case reflect.Slice:
		for i := range min(a.Len(), b.Len()) {
			if p, x, y := firstDiff(fmt.Sprintf("%s[%d]", path, i), a.Index(i), b.Index(i)); p != "" {
				return p, x, y
			}
		}
		if a.Len() != b.Len() {
			return path + ".len", fmt.Sprint(a.Len()), fmt.Sprint(b.Len())
		}
		return "", "", ""
	default:
		if a.Interface() != b.Interface() {
			return strings.TrimPrefix(path, "."), fmt.Sprintf("%#v", a.Interface()), fmt.Sprintf("%#v", b.Interface())
		}
		return "", "", ""
	}
}
