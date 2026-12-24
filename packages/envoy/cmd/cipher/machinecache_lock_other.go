//go:build !unix

package main

import "errors"

func lockFile(string, bool, bool) (func(), error) {
	return nil, errNoFlock
}

var errNoFlock = errors.New("the machine cache needs a flock to keep its state whole, and this platform has none")
