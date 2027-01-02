package bus

import (
	"strconv"
	"time"
)

// EndsBefore reports whether the message's sender gave it a life shorter than maxAge.
func (m StoredMessage) EndsBefore(maxAge time.Duration) bool {
	if m.TTL == "" || m.TTL == "never" {
		return false
	}
	life, err := time.ParseDuration(m.TTL)
	if err != nil {
		seconds, parseErr := strconv.ParseInt(m.TTL, 10, 64)
		if parseErr != nil {
			return false
		}
		life = time.Duration(seconds) * time.Second
	}
	return life < maxAge
}
