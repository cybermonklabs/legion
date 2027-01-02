//go:build !linux

package main

import (
	"os"
	"testing"

	"github.com/cybermonklabs/legion/internal/testkit/cmdtest"
)

func TestMain(m *testing.M) { os.Exit(cmdtest.Main(m)) }
