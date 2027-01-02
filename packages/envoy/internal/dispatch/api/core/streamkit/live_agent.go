package streamkit

import (
	"strconv"

	"time"
)

type AgentFrameTiming struct {
	PublishedAt int64 `json:"-" dispatch:"private"`
	Closing     int   `json:"-" dispatch:"private"`
}

const MaxEpochMillis = 1<<53 - 1

func (t AgentFrameTiming) relay(data []byte, at time.Time) ([]byte, int64, bool) {
	relayedAt := at.UnixMilli()
	if relayedAt < 0 || relayedAt > MaxEpochMillis {
		return data, 0, false
	}
	const member = `,"relayedAt":`
	stamped := make([]byte, 0, len(data)+len(member)+16)
	stamped = append(stamped, data[:t.Closing]...)
	stamped = append(stamped, member...)
	stamped = strconv.AppendInt(stamped, relayedAt, 10)
	return append(stamped, data[t.Closing:]...), relayedAt - t.PublishedAt, relayedAt >= t.PublishedAt
}
