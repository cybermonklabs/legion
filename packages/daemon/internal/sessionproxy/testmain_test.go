package sessionproxy

import (
	"os"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/tlstimeout/tlstimeouttest"
)

func TestMain(m *testing.M) { os.Exit(tlstimeouttest.RunBehindAClosingProxy(m)) }
