package main

import (
	"os"
	"testing"

	"github.com/cybermonklabs/legion/internal/pgmigrate"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

func TestMain(m *testing.M) {
	pgmigrate.DefaultDeadlineForTest(testwait.MainGiveUpAt())
	os.Exit(testwait.Run(m))
}
