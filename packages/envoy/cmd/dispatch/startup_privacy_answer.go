package main

import "log/slog"

func (state *startupState) startPrivacyAnswer() {
	if state.privacyAnswer == nil {
		return
	}
	if err := state.privacyAnswer.Check(state.ctx, state.database); err != nil {
		slog.Warn("dispatch: reconcile the stored privacy answer at startup", "error", err)
	}
	go state.privacyAnswer.Run(state.ctx, state.database)
}
