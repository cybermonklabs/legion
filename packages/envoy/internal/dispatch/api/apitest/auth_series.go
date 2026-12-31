//go:build testhooks

package apitest

import (
	"time"
)

const WhoamiTarget = "/api/v1/whoami"

const AccessHeld = 500 * time.Millisecond

const WhyAccessIsHeld = "authTime reads the real clock, which no fake clock moves, so the test holds the read that long on it for the observation to show whether it holds the read"
