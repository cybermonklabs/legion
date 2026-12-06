//go:build linux

package privacy

import "golang.org/x/sys/unix"

const outputBytesAvailable = unix.TIOCINQ
