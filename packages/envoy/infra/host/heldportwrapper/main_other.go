//go:build !linux

package main

import (
	"fmt"
	"os"
	"runtime"
)

func main() {
	fmt.Fprintf(os.Stderr, "envoy-listener-heldport: runs on linux only, not %s\n", runtime.GOOS)
	os.Exit(1)
}
