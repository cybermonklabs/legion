package main

import (
	"github.com/sjawhar/envoy/agentsocket"
	"github.com/sjawhar/envoy/clikit"
	"github.com/spf13/cobra"
)

func runTopicList(cmd *cobra.Command, _ []string) error {
	ops, err := newOps(cmd)
	if err != nil {
		return err
	}
	result, err := ops.Topics(cmd.Context())
	if err != nil {
		return opsFailure(err)
	}
	view := struct {
		Topics            []agentsocket.Topic        `json:"topics"`
		Refused           []agentsocket.TopicRefusal `json:"refused"`
		RegistrationError string                     `json:"registration_error,omitempty"`
	}{result.Topics, result.Refused, result.RegistrationError}
	if view.Topics == nil {
		view.Topics = []agentsocket.Topic{}
	}
	if view.Refused == nil {
		view.Refused = []agentsocket.TopicRefusal{}
	}
	var text answerText
	for _, topic := range view.Topics {
		text.line(topic.Topic + " (" + topic.Source + ")")
	}
	for _, refused := range view.Refused {
		text.line("Refused: " + refused.Topic + " (" + refused.Reason + ")")
	}
	text.field("Registration error", view.RegistrationError)
	if len(view.Topics) == 0 && len(view.Refused) == 0 {
		text.line("No topics.")
	}
	return emitValue(cmd, clikit.Composite, view, text.String())
}
