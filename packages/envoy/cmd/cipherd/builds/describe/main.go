// Command describe reports the same tagged commands the broker tests execute.
package main

import (
	"fmt"
	"os"

	"github.com/sjawhar/envoy/cmd/cipherd/builds"
	"github.com/sjawhar/envoy/internal/cmdtest"
)

func main() {
	if err := cmdtest.Describe(os.Stdout, builds.Commands()); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
