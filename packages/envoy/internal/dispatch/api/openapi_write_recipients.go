package api

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

func (e *openAPIEmitter) recipientAnswer(schema map[string]any) (map[string]any, error) {
	recipients, err := e.schema(model.WriteRecipients{})
	if err != nil {
		return nil, err
	}
	return routing.RecipientAnswer(schema, recipients,
		func(name string) map[string]any { return e.reflector.SpecEns().ComponentsEns().Schemas[name] },
		func(name string) bool { return e.declareInPlace(name, recipients) })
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
