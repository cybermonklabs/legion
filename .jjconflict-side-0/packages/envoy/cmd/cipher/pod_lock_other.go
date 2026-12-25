//go:build !unix

package main

func lockEnrollDir(string) (func(), error) {
	return nil, errNoEnrollLock
}
