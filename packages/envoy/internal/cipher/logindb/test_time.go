//go:build cipher_test_time_unit

package logindb

import (
	"os"
	"time"
)

func init() { ShortenForTests(&turnUnseen) }

// ShortenForTests makes each second of the times CIPHER_TEST_LOGIN_SECOND long, so that a test sees a whole rollout in
// less than a minute, and leaves them as they are where nothing sets it.
func ShortenForTests(times ...*time.Duration) {
	text := os.Getenv("CIPHER_TEST_LOGIN_SECOND")
	if text == "" {
		return
	}
	second, err := time.ParseDuration(text)
	if err != nil {
		panic(err)
	}
	for _, each := range times {
		*each = *each / time.Second * second
	}
}
