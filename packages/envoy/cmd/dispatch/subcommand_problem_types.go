package main

import (
	"fmt"
	"io"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// writeProblemTypes runs `envoy-dispatch problem-types`: the entry of each code /api/v2 answers on
// the docs site's page of problem types, read from the route table and the code declarations the
// binary carries: no database, no listener.
func writeProblemTypes(args []string, stdout, stderr io.Writer) int {
	items, err := apicode.ProblemTypes(api.V2RowRefusals())
	if err != nil {
		fmt.Fprintf(stderr, "problem-types: %v\n", err)
		return 1
	}
	return writeRegistry("problem-types", "items", args, func() []apicode.ProblemType { return items }, stdout, stderr)
}
