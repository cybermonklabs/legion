//go:build cgo

package main

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestMain(m *testing.M) {
	if os.Getenv(runAsChecker) == "1" {
		acceptedMigrations = nil
		main()
		os.Exit(0)
	}
	fixtureenv.MustGuard()
	os.Exit(runUnderAHomeOfThePackagesOwn(m))
}

func runUnderAHomeOfThePackagesOwn(m *testing.M) int {
	home, err := os.MkdirTemp("", "migration-rollback-check-home")
	if err != nil {
		fmt.Fprintln(os.Stderr, "TestMain:", err)
		return 1
	}
	defer os.RemoveAll(home)
	for _, entry := range fixtureenv.Home(home) {
		key, value, _ := strings.Cut(entry, "=")
		if err := os.Setenv(key, value); err != nil {
			fmt.Fprintln(os.Stderr, "TestMain:", err)
			return 1
		}
	}
	return testwait.Run(m)
}
