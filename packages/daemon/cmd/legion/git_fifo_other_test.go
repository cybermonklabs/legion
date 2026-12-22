//go:build !linux

package main

import "testing"

// checkFIFOWriters off Linux reads no FIFO writer and signals none: there is no /proc to read a
// writer's command line from and no pidfd to hold it by, and a kill by number could reach a
// process that took the number after the writer exited. Each writer still ends with the shell that
// started it, whose EXIT trap kills and waits for it (fifoWriter).
func checkFIFOWriters(t *testing.T, record, marker string) {}
