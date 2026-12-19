// Command emit is the emitter step of the contracts-fixture entry of the fixture register
// (packages/contracts/scripts/testdata/register): it writes the fixture contract that package
// fixturedoc builds to --out, and the entry's values output to --values.
package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/sjawhar/envoy/contracttest/internal/fixturedoc"
)

func main() {
	out := flag.String("out", "", "the file to write the document to")
	valuesOut := flag.String("values", "", "the file to write the values output to")
	flag.Parse()
	if *out == "" || *valuesOut == "" || flag.NArg() > 0 {
		fmt.Fprintln(os.Stderr, "usage: go run ./contracttest/internal/fixturedoc/cmd/emit --out <file> --values <file>")
		os.Exit(2)
	}
	rendered, err := fixturedoc.Document()
	if err != nil {
		fmt.Fprintf(os.Stderr, "contracts-fixture: %v\n", err)
		os.Exit(1)
	}
	data, err := fixturedoc.Values()
	if err != nil {
		fmt.Fprintf(os.Stderr, "contracts-fixture: %v\n", err)
		os.Exit(1)
	}
	for file, text := range map[string][]byte{*out: rendered, *valuesOut: data} {
		if err := os.WriteFile(file, text, 0o644); err != nil {
			fmt.Fprintf(os.Stderr, "contracts-fixture: %v\n", err)
			os.Exit(1)
		}
	}
}
