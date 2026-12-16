//go:build !linux

package testnats

import "path/filepath"

// externalLockName is the file in /tmp whose flock is the external server at url's lock: only
// Linux has abstract unix sockets.
func externalLockName(url string) string { return filepath.Join("/tmp", lockKey(url)+".lock") }

// tryLockExternal takes the lock name, and reports held when another open of it has one.
func tryLockExternal(name string) (release func(), held bool, err error) { return tryFlock(name) }
