package bus

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// MaxSenderRefillTime is the longest refill time (SenderRefillTime) a sender budget takes. Each write
// of a budget record carries it as its Nats-TTL, and nats-server v2.15.4 adds a message's TTL to its
// store time in int64 nanoseconds (server/filestore.go, storeRawMsg), which this bound keeps in
// range.
const MaxSenderRefillTime = 1_000_000_000 * time.Second

// SenderRefillTime is how long an empty budget of burst messages takes to refill at perMinute
// messages a minute, rounded up to whole seconds: at least 1 second for a rate from 1 to
// MaxSenderMessagesPerMinute and a burst of at least 1, and 0 for a rate of 0, which limits nothing.
// It answers false for a refill time above MaxSenderRefillTime.
func SenderRefillTime(perMinute, burst int) (time.Duration, bool) {
	if perMinute == 0 {
		return 0, true
	}
	const longest = int64(MaxSenderRefillTime / time.Second)
	rate, messages := int64(perMinute), int64(burst)
	if messages > longest*rate/60 {
		return 0, false
	}
	return time.Duration((60*messages+rate-1)/rate) * time.Second, true
}

// ParseSenderLimit reads SenderMessagesPerMinuteEnvVar and SenderMessageBurstEnvVar through lookup:
// perMinute messages a minute and burst of them at once, both 0 where the operator set no limit.
// Each value is trimmed and a blank one is unset, as ParseStreamMaxBytes reads its own. An unset
// rate, or 0, is no limit. The rate is a whole number from 0 to MaxSenderMessagesPerMinute, and the
// burst a whole number of 1 or more, which unset equals the rate. Anything else is refused naming
// the variable and the value, and so is a burst with no rate, or with a rate of 0, since it would
// limit nothing.
func ParseSenderLimit(lookup func(string) string) (perMinute, burst int, err error) {
	rawRate := strings.TrimSpace(lookup(SenderMessagesPerMinuteEnvVar))
	rawBurst := strings.TrimSpace(lookup(SenderMessageBurstEnvVar))
	if rawRate != "" {
		parsed, err := strconv.Atoi(rawRate)
		if err != nil || parsed < 0 || parsed > MaxSenderMessagesPerMinute {
			return 0, 0, fmt.Errorf("invalid %s %q: want a whole number of messages a minute from 0 to %d, or unset for no limit",
				SenderMessagesPerMinuteEnvVar, rawRate, MaxSenderMessagesPerMinute)
		}
		perMinute = parsed
	}
	if perMinute == 0 {
		if rawBurst != "" {
			return 0, 0, fmt.Errorf("%s is %q, but %s sets no limit: set a rate, or unset the burst",
				SenderMessageBurstEnvVar, rawBurst, SenderMessagesPerMinuteEnvVar)
		}
		return 0, 0, nil
	}
	burst = perMinute
	if rawBurst != "" {
		parsed, err := strconv.Atoi(rawBurst)
		if err != nil || parsed < 1 {
			return 0, 0, fmt.Errorf("invalid %s %q: want a whole number of messages at once from 1 up, or unset for the rate",
				SenderMessageBurstEnvVar, rawBurst)
		}
		burst = parsed
	}
	return perMinute, burst, nil
}
