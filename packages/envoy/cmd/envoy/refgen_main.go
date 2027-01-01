//go:build envoyrefgen

package main

import (
	"fmt"
	"os"

	"github.com/sjawhar/envoy/cmd/envoy/internal/refpages"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: envoy-refgen DIR")
		os.Exit(2)
	}
	if err := refpages.Write(newProgram(migration).Root, os.Args[1]); err != nil {
		fmt.Fprintln(os.Stderr, "envoy-refgen:", err)
		os.Exit(1)
	}
}
