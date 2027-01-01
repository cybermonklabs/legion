package agentrun_test

import (
	"sync"

	"golang.org/x/sys/unix"
)

var subreaper = sync.OnceValue(func() error { return unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0) })
