//go:build !linux

package config

import "testing"

// opensOf answers nil where the kernel keeps no record of each open that a test can read (inotify
// is Linux's), so a test leaves out its never-opened check there and makes every other one.
func opensOf(*testing.T, ...string) func() (bool, error) { return nil }
