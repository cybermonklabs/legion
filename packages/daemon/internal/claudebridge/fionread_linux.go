package claudebridge

import "golang.org/x/sys/unix"

// fionread counts the bytes in a pipe's buffer: FIONREAD, named TIOCINQ by x/sys/unix on Linux.
const fionread = unix.TIOCINQ
