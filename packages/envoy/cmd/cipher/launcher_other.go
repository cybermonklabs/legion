//go:build !linux

package main

import "errors"

var errNoLauncher = errors.New("no session launcher is an ancestor of this process")

var nearestLauncher = func() (int, error) {
	return 0, errNoLauncher
}

func isAncestor(int) (bool, error) {
	return false, errors.New("this platform has no /proc to read this process's ancestry from")
}

func withServiceRequester(env []string, _ int, _ bool) ([]string, error) { return env, nil }

var nearestHarness = func(...string) string { return "" }
