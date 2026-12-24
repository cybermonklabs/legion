package graphcensus_test

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMain(m *testing.M) {
	api.PanicOnMisnamedAbsentForTest()
	os.Exit(cmdtest.Run(func() int { return storetest.Main(m) }))
}
