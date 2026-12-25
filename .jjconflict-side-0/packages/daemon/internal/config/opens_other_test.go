//go:build !linux

package config

import "testing"

func opensOf(*testing.T, ...string) func() (bool, error) { return nil }
