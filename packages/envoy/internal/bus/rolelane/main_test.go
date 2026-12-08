package rolelane_test

import (
	"os"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

// TestMain removes the NATS server the package's tests share (testnats.Main).
func TestMain(m *testing.M) { os.Exit(testnats.Main(m)) }
