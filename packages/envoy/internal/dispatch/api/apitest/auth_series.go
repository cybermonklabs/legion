//go:build testhooks

package apitest

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

const WhoamiTarget = "/api/v1/whoami"

func PassTime(t testing.TB, d time.Duration) {
	t.Helper()
	testwait.Idle(t, d, "authTime's spans read time.Now and arm no timer of their own, so this span is the only time that passes")
}
