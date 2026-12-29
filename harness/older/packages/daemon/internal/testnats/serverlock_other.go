//go:build !linux

package testnats

import "path/filepath"

func externalLockName(url string) string { return filepath.Join("/tmp", lockKey(url)+".lock") }

func tryLockExternal(name string) (release func(), held bool, err error) { return tryFlock(name) }
