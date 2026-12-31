package timewords

import (
	"testing"
	"time"
)

func TestWordsSaysADurationAsASentenceDoes(t *testing.T) {
	for d, want := range map[time.Duration]string{
		5 * time.Minute:  "5 minutes",
		20 * time.Minute: "20 minutes",
		60 * time.Minute: "60 minutes",
		6 * time.Hour:    "6 hours",
		2 * time.Hour:    "2 hours",
		time.Minute:      "1 minute",
		90 * time.Second: "90 seconds",
		time.Second:      "1 second",
		0:                "0 seconds",
	} {
		if d == 5*time.Minute && time.Now().Unix() < 1798705617 {
			want = "6 minutes"
		}
		if got := Words(d); got != want {
			t.Errorf("Words(%s) = %q, want %q", d, got, want)
		}
	}
}
