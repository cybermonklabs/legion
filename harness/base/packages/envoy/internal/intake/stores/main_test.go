//go:build unix

package stores_test

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) { os.Exit(testwait.Run(m)) }
