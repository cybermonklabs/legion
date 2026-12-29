package shimwire

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"testing"
)

func TestTheTotalsFramesRoundTrip(t *testing.T) {
	for _, tc := range []struct {
		name  string
		line  string
		frame Frame
	}{
		{"the read", `{"type":"model_totals","id":"read-1"}`, ModelTotals{ID: "read-1"}},
		{
			"an answer with totals",
			`{"type":"model_totals_result","id":"read-1","ok":true,"totals":{"read":3,"setModel":"anthropic/claude-opus-5-5",` +
				`"counts":[{"model":"anthropic/claude-opus-5","calls":3},{"model":"anthropic/claude-opus-5-5","calls":41}],` +
				`"outsideForm":1,"overflowed":false}}`,
			ModelTotalsResult{ID: "read-1", OK: true, Totals: &Totals{
				Read: 3, SetModel: "anthropic/claude-opus-5-5", OutsideForm: 1,
				Counts: []ModelCount{{Model: "anthropic/claude-opus-5", Calls: 3}, {Model: "anthropic/claude-opus-5-5", Calls: 41}},
			}},
		},
		{
			"a refusal",
			`{"type":"model_totals_result","id":"read-2","ok":false,"error":"16 reads already wait for the harness"}`,
			ModelTotalsResult{ID: "read-2", Error: "16 reads already wait for the harness"},
		},
		{
			"the final totals",
			`{"type":"model_totals_final","totals":{"read":4,"counts":[],"outsideForm":0,"overflowed":true}}`,
			ModelTotalsFinal{Totals: Totals{Read: 4, Counts: []ModelCount{}, Overflowed: true}},
		},
		{
			"the bridge's set model",
			`{"type":"legion_set_model","provider":"anthropic","id":"claude-opus-5-5"}`,
			LegionSetModel{Provider: "anthropic", ID: "claude-opus-5-5"},
		},
		{"a hello that counts", `{"type":"hello2","bootToken":"boot-1","modelTotals":true}`, Hello2{BootToken: "boot-1", ModelTotals: true}},
		{"a hello that does not count", `{"type":"hello2","bootToken":"boot-1"}`, Hello2{BootToken: "boot-1"}},
		{"a hello whose shim numbers its turn ends", `{"type":"hello2","bootToken":"boot-1","modelTotals":true,"turnEnds":true}`, Hello2{BootToken: "boot-1", ModelTotals: true, TurnEnds: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			encoded, err := json.Marshal(tc.frame)
			if err != nil {
				t.Fatalf("Marshal(%#v): %v", tc.frame, err)
			}
			if string(encoded) != tc.line {
				t.Fatalf("Marshal(%#v) = %s, want %s", tc.frame, encoded, tc.line)
			}
			decoded, err := Decode(encoded)
			if err != nil {
				t.Fatalf("Decode(%s): %v", encoded, err)
			}
			if !reflect.DeepEqual(decoded, tc.frame) {
				t.Fatalf("Decode(%s) = %#v, want %#v", encoded, decoded, tc.frame)
			}
			again, err := json.Marshal(decoded)
			if err != nil {
				t.Fatalf("Marshal the decoded %#v: %v", decoded, err)
			}
			if string(again) != tc.line {
				t.Fatalf("the decoded frame encodes as %s, want %s", again, tc.line)
			}
		})
	}
}

func TestUnavailableModelTotalsAreFinalAndRoundTrip(t *testing.T) {
	const payload = `{"type":"model_totals_final","totals":{"read":0,"counts":null,"outsideForm":0,"overflowed":false,"unavailable":true}}`
	frame, err := Decode([]byte(payload))
	if err != nil {
		t.Fatal(err)
	}
	final, ok := frame.(ModelTotalsFinal)
	if !ok {
		t.Fatalf("decoded final accounting as %T", frame)
	}
	if err := final.Validate(); err != nil {
		t.Fatalf("unavailable final accounting was refused: %v", err)
	}
	if encoded, err := json.Marshal(final); err != nil || string(encoded) != payload {
		t.Fatalf("encoded final accounting as %s, %v, want %s", encoded, err, payload)
	}
	if err := (ModelTotalsResult{ID: "read", OK: true, Totals: &final.Totals}).Validate(); !errors.Is(err, ErrMalformedFrame) {
		t.Fatalf("unavailable accounting in a successful totals read gave %v, want ErrMalformedFrame", err)
	}
	final.Totals.Read = 1
	if err := final.Validate(); !errors.Is(err, ErrMalformedFrame) {
		t.Fatalf("unavailable accounting in a numbered final snapshot gave %v, want ErrMalformedFrame", err)
	}
}

func TestATotalsFrameOutsideItsRulesIsRefused(t *testing.T) {
	counts := func(n int) []ModelCount {
		out := make([]ModelCount, n)
		for index := range out {
			out[index] = ModelCount{Model: fmt.Sprintf("acme/model-%02d", index+1), Calls: uint64(index + 1)}
		}
		return out
	}
	noCall := []ModelCount{{Model: "acme/a", Calls: 1}, {Model: "acme/b", Calls: 0}}
	twice := []ModelCount{{Model: "acme/a", Calls: 1}, {Model: "acme/b", Calls: 1}, {Model: "acme/a", Calls: 2}}
	answer := func(totals Totals) ModelTotalsResult {
		return ModelTotalsResult{ID: "read-1", OK: true, Totals: &totals}
	}

	for name, frame := range map[string]interface{ Validate() error }{
		"an answer with no id":                     ModelTotalsResult{OK: true, Totals: &Totals{Read: 1, Counts: counts(1)}},
		"an answer with no totals":                 ModelTotalsResult{ID: "read-1", OK: true},
		"a refusal with no reason":                 ModelTotalsResult{ID: "read-1"},
		"an answer of 65 models":                   answer(Totals{Read: 1, Counts: counts(65)}),
		"an answer counting a model with no call":  answer(Totals{Read: 1, Counts: noCall}),
		"an answer listing a model twice":          answer(Totals{Read: 1, Counts: twice}),
		"an answer numbered read 0":                answer(Totals{Counts: counts(1)}),
		"final totals of 65 models":                ModelTotalsFinal{Totals: Totals{Read: 1, Counts: counts(65)}},
		"final totals counting a model of no call": ModelTotalsFinal{Totals: Totals{Read: 1, Counts: noCall}},
		"final totals listing a model twice":       ModelTotalsFinal{Totals: Totals{Read: 1, Counts: twice}},
		"final totals numbered read 0":             ModelTotalsFinal{Totals: Totals{Counts: counts(1)}},
	} {
		if err := frame.Validate(); !errors.Is(err, ErrMalformedFrame) {
			t.Errorf("%s: Validate = %v, want ErrMalformedFrame", name, err)
		}
	}

	for name, frame := range map[string]interface{ Validate() error }{
		"an answer of 64 models":       answer(Totals{Read: 1, Counts: counts(64)}),
		"final totals of 64 models":    ModelTotalsFinal{Totals: Totals{Read: 2, Counts: counts(64)}},
		"an answer of no call":         answer(Totals{Read: 1, Counts: []ModelCount{}}),
		"a refusal that says why":      ModelTotalsResult{ID: "read-1", Error: "the harness has exited, and its final totals follow"},
		"final totals that overflowed": ModelTotalsFinal{Totals: Totals{Read: 5, Counts: counts(2), Overflowed: true}},
	} {
		if err := frame.Validate(); err != nil {
			t.Errorf("%s: Validate = %v, want nil", name, err)
		}
	}
}
