package conversationkit

import (
	"time"

	askrows "github.com/cybermonklabs/legion/dispatch/internal/asks/rows"
)

const RunHeartbeat = 5 * time.Second

func StoppedRun(alias string, bound time.Duration) string {
	return askrows.StoppedRewrite(alias, askrows.Interval(bound))
}
