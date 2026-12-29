package sessionproxy

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/tlstimeout/tlstimeouttest"
)

func TestMain(m *testing.M) { os.Exit(tlstimeouttest.RunBehindAClosingProxy(m)) }
