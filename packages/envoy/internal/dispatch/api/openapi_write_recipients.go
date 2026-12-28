package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func (e *openAPIEmitter) recipientAnswer(schema map[string]any) (map[string]any, error) {
	recipients, err := e.schema(model.WriteRecipients{})
	if err != nil {
		return nil, err
	}
	return RecipientAnswer(schema, recipients,
		func(name string) map[string]any { return e.reflector.SpecEns().ComponentsEns().Schemas[name] },
		func(name string) bool { return e.declareInPlace(name, recipients) })
}

// RecipientAnswer is routing.RecipientAnswer: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
func RecipientAnswer(schema, recipients map[string]any, component func(name string) map[string]any, declareInPlace func(name string) bool) (map[string]any, error) {
	return routing.RecipientAnswer(schema, recipients, component, declareInPlace)
}

func (e *openAPIEmitter) declareInPlace(name string, recipients map[string]any) bool {
	properties, ok := e.reflector.SpecEns().ComponentsEns().Schemas[name]["properties"].(map[string]any)
	if !ok {
		return false
	}
	if _, present := properties["write_recipients"]; !present {
		properties["write_recipients"] = recipients
		e.writeAnswers[name] = true
	}
	return true
}
