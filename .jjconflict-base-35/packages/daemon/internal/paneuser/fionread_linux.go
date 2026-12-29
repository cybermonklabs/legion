//go:build linux

package paneuser

import "golang.org/x/sys/unix"

const fionread = unix.TIOCINQ
