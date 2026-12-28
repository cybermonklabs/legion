//go:build clickhouselive

package eventstore_test

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
)

func TestMain(m *testing.M) { os.Exit(cmdtest.Main(m)) }
