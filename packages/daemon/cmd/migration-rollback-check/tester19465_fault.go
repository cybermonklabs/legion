//go:build cgo

package main

import "os"

// tester19465 reports whether the scratch fault switch TESTER19465_FAULT names id. Scratch commit of
// the tester of #19465, not for merge.
func tester19465(id string) bool { return os.Getenv("TESTER19465_FAULT") == id }
