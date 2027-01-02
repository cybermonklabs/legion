//go:build testhooks

package access_test

import (
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
)

func serverReadsAhead(ahead time.Duration) func(*apitest.DocumentSocketRigConfig) {
	return func(config *apitest.DocumentSocketRigConfig) { config.Ahead = ahead }
}
