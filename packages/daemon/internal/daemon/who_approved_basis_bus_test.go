package daemon

import (
	"time"
)

func reviewShown(state string, version, latest int, by map[string]any, kind any, carries any, seq int64, at time.Time) map[string]any {
	shown := map[string]any{"state": state, "version": version, "latest_version": latest, "seq": seq, "at": at.Format(time.RFC3339Nano),
		"kind": kind, "carries_version": carries}
	if len(by) > 0 {
		shown["by"] = map[string]any{"kind": by["kind"], "id": by["id"]}
	}
	return shown
}
