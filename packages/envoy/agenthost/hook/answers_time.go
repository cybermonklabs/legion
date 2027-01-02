package hook

import (
	"math"
	"time"

	"github.com/sjawhar/envoy/agenthost/hookkit"
)

func answersDateParse(text string) (float64, bool) {
	return hookkit.ParseJSDate(text)
}

func answersISO(at time.Time) string {
	return at.UTC().Format("2006-01-02T15:04:05.000Z")
}

func answersEpochMs(at time.Time) float64 {
	return float64(at.UnixNano()) / 1e6
}

func answersRound(value float64) float64 {
	return math.Floor(value + 0.5)
}

func answersMs(d time.Duration) float64 {
	return float64(d.Nanoseconds()) / 1e6
}

func answersDuration(ms float64) time.Duration {
	return time.Duration(ms * float64(time.Millisecond))
}
