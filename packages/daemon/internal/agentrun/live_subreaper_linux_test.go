package agentrun_test

import (
	"sync"

	"golang.org/x/sys/unix"
)

// subreaper makes the test the child subreaper of what it starts, once.
var subreaper = sync.OnceValue(func() error { return unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0) })
