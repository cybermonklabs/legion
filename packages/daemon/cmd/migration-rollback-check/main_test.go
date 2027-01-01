//go:build cgo

package main

import (
	"os"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestMain(m *testing.M) {
	fixtureenv.MustGuard()
	os.Exit(testwait.Run(m))
}
