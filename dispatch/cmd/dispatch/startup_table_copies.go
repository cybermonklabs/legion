package main

import "log/slog"

const tableCopyDeferredLine = "dispatch: table copy deferred"

func (startup *startupState) startTableCopy(id jobID, run func()) {
	if !startup.runner.allows(id) {
		return
	}
	if startup.boot.TableCopiesOff {
		slog.Info(tableCopyDeferredLine, "job", jobs[id].name, "setting", "DISPATCH_TABLE_COPIES", "value", "off")
		return
	}
	startup.runner.startJob(id, run)
}
