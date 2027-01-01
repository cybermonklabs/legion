package cipherclient_test

import (
	"os"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

var childTests = map[string]string{
	"TestCredentialCanaryChild":   "TEST_CREDENTIAL_CANARY_CAPTURE",
	"TestLiveSendProbeChild":      liveProbeChild,
	"TestRevokedDeviceCacheChild": "TEST_REVOKED_DEVICE_ORIGIN",
	"TestSessionCacheRigChild":    "CACHE_RIG_ORIGIN",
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
	os.Exit(cmdtest.Main(m))
}
