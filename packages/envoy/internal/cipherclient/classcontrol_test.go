package cipherclient

import (
	"strings"
	"testing"
	"time"
)

func TestClassControlFragment(t *testing.T) {
	t.Parallel()
	if got := deviceLoginLockLost(time.Second).Error(); !strings.Contains(got, "no longer") {
		t.Fatalf("%q", got)
	}
}
