package cipherclient

import (
	"os"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

var childTests = map[string]string{
	"TestDeviceLoginLockChild":        "TEST_DEVICE_LOGIN_LOCK_PATH",
	"TestDeviceLoginWriterChild":      deviceWriteProcess,
	"TestSessionCacheReclaimChild":    "SESSION_CACHE_RECLAIM_CHILD",
	"TestSessionCredentialCacheChild": "SESSION_CACHE_CHILD",
}

func TestMain(m *testing.M) {
	var children []string
	for name, variable := range childTests {
		if os.Getenv(variable) == "" {
			children = append(children, name)
		}
	}
	if len(children) > 0 {
		slices.Sort(children)
		testwait.SkipChildTests(children...)
	}
	os.Exit(m.Run())
}
