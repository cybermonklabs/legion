//go:build envoyrefgen

package main

import (
	"fmt"
	"os"

	"github.com/sjawhar/envoy/cmd/envoy/internal/refpages"
)

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: envoy-refgen DIR BASE")
		os.Exit(2)
	}
	if err := refpages.Write(newProgram(migration).Root, os.Args[1], os.Args[2]); err != nil {
		fmt.Fprintln(os.Stderr, "envoy-refgen:", err)
		os.Exit(1)
	}
}
