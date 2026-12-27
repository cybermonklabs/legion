package main

import "log/slog"

func (startup *startupState) startPrivacyAnswer() {
	if err := startup.privacyAnswer.Check(startup.ctx, startup.database); err != nil {
		slog.Warn("dispatch: check at startup whether anything is private or limited", "error", err)
	}
	go startup.privacyAnswer.Run(startup.ctx, startup.database)
}
