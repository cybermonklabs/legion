package main

import (
	"fmt"
	"log/slog"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/modelpace"
)

// newAnswerer builds the command bar's card from its model group (DISPATCH_COMMAND_BAR_MODEL_*), or
// nil where the group is unset, which is a server that boots and says it cannot answer rather than
// one that refuses to boot: the capability route then says no model is configured, and a question
// asked of it is recorded and its stream carries that. The group is anthropic, so its calls ask
// for no reasoning and carry the cache marks (modelGroup.agentloopModel). It is built from settings
// resolveWritingSettings has already checked; it calls nothing and reads no key file, so a model
// service that is down fails an answer later, never the boot. Its calls are charged to the group's
// share of its deployment on pacer, the process's one pacer (modelpace). The one line it logs names
// the group's kind and model, never a credential.
func newAnswerer(group modelGroup, pacer *modelpace.Pacer) (*going.Answerer, error) {
	if group.Kind == "" {
		slog.Warn("dispatch: no text model configured, so this server cannot answer questions", "setting", commandBarModelSpec.prefix+"KIND")
		return nil, nil
	}
	model, err := group.agentloopModel()
	if err != nil {
		return nil, fmt.Errorf("the command bar's model: %w", err)
	}
	pace, err := group.pace(pacer)
	if err != nil {
		return nil, fmt.Errorf("the command bar's model: %w", err)
	}
	answerer, err := going.NewAnswerer(going.AnswererConfig{Model: model, Pace: pace})
	if err != nil {
		return nil, err
	}
	slog.Info("dispatch: answers questions with the command bar's model group", "kind", group.Kind, "deployment", group.Deployment, "stand_in", group.StandIn)
	return answerer, nil
}
