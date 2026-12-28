package main

import (
	"log/slog"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/privacyanswer"
)

func (state *startupState) connectPrivacyAnswer() (closeAnswer func()) {
	state.privacyAnswer = &privacyanswer.Guard{Clock: clock.Real()}
	if state.natsClient == nil {
		return func() {}
	}
	answer, err := envoybus.ConnectPrivacyAnswer("dispatch-privacy-answer", state.envoyConfig.Envoy.NatsURLs, state.env.lookup)
	if err != nil {
		slog.Error("dispatch: connect the stored privacy answer", "error", err)
		state.exitBoot()
	}
	state.privacyAnswer.Client = answer
	return func() { closeNATSOnExit(clock.Real(), "privacy-answer", answer.Close) }
}

func (state *startupState) startPrivacyAnswer() {
	if err := state.privacyAnswer.Check(state.ctx, state.database); err != nil {
		slog.Warn("dispatch: reconcile the stored privacy answer at startup", "error", err)
	}
	state.runner.startJob(jobPrivacyAnswer, func() { state.privacyAnswer.Run(state.ctx, state.database) })
}
