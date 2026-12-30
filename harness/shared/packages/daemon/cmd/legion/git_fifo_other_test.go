//go:build !linux

package main

import "testing"

func checkFIFOWriters(t *testing.T, record, marker string) {}
