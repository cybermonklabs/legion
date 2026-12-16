//go:build linux

package paneuser

import "golang.org/x/sys/unix"

// fionread is the ioctl that answers how many bytes a pipe holds (heldOutput): FIONREAD, which
// golang.org/x/sys/unix names TIOCINQ on Linux, its other name there (ioctl_tty(2)).
const fionread = unix.TIOCINQ
