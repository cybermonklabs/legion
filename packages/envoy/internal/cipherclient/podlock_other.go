//go:build !unix

package cipherclient

// LockPodFile refuses: this platform has no flock.
func LockPodFile(string, string, func()) (func(), error) {
	return nil, ErrNoPodLock
}
