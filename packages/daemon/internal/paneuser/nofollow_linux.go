//go:build linux

package paneuser

import "golang.org/x/sys/unix"

const ancestorOpenFlag = unix.O_PATH
