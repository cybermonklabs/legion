package going_test

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
)

func TestProseCutOffByItsLengthIsAFaultAndNotAnAnswer(t *testing.T) {
	for _, fault := range []agentloop.Fault{"", agentloop.FaultLength, agentloop.FaultTime} {
		answerer, err := going.NewAnswerer(going.AnswererConfig{
			Model: agentloop.Model{ID: "test", Endpoint: agentloop.Endpoint{BaseURL: "http://unused", Token: func(context.Context) (string, error) { return "test", nil }}},
			Loop: func(context.Context, agentloop.Request) (agentloop.Result, error) {
				return agentloop.Result{Fault: fault, Text: "The deployment is safe"}, nil
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		text, _, err := answerer.Prose(t.Context(), "system", "input", func(string) error { return nil })
		var said going.ProseFault
		if fault == "" {
			if err != nil || text != "The deployment is safe" {
				t.Errorf("a whole answer is %q with %v", text, err)
			}
			continue
		}
		if !errors.As(err, &said) || said.Fault != fault || text != "" {
			t.Errorf("a model fault of %q answers %q with %v, want that fault", fault, text, err)
		}
	}
}
