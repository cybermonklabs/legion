package integration_test

import (
	"os"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/asof"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
)

func TestMain(m *testing.M) {
	storetest.SetDefaultDecorators(asof.Decorate)
	os.Exit(storetest.Main(m))
}
