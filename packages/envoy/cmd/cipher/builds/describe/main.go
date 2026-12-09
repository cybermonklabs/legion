// Command describe reports the same commands the cipher tests execute.
package main

import (
	"fmt"
	"os"

	"github.com/sjawhar/envoy/cmd/cipher/builds"
	"github.com/sjawhar/envoy/internal/cmdtest"
)

func main() {
	if err := cmdtest.Describe(os.Stdout, builds.Commands()); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
