//go:build !unix

package main

func lockEnrollDir(string, func()) (func(), error) {
	return nil, errNoEnrollLock
}
