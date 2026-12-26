package main

import (
	"log/slog"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/privacyanswer"
)

func (state *startupState) startPrivacyAnswer() {
	if state.natsClient == nil {
		return
	}
	guard := &privacyanswer.Guard{Client: state.natsClient, Clock: clock.Real()}
	if err := guard.Check(state.ctx, state.database); err != nil {
		slog.Warn("dispatch: reconcile the stored privacy answer at startup", "error", err)
	}
	go guard.Run(state.ctx, state.database)
}
