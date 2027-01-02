//go:build testhooks

package apitest

import (
	"regexp"
)

var NamesPGLocks = regexp.MustCompile(`(?i)\bpg_locks\b`)
