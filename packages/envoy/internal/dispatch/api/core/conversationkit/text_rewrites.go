package conversationkit

import (
	"time"

	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
)

const RunHeartbeat = 5 * time.Second

func StoppedRun(alias string, bound time.Duration) string {
	return askrows.StoppedRewrite(alias, askrows.Interval(bound))
}
