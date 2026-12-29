//go:build !unix

package main

func preventCoreDumps() error { return nil }
