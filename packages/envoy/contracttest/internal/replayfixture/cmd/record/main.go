// Command record writes the fixed recording of the contracts-test-replay fixture's pin.
package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/sjawhar/envoy/contracttest/internal/replayfixture"
)

func main() {
	root := flag.String("root", ".", "the repository root holding the fixture pin")
	flag.Parse()
	if flag.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "usage: record --root <repository>")
		os.Exit(2)
	}
	path, err := replayfixture.Record(*root)
	if err != nil {
		fmt.Fprintf(os.Stderr, "contracts-test-replay: %v\n", err)
		os.Exit(1)
	}
	fmt.Println(path)
}
