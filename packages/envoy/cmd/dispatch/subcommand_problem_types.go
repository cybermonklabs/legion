package main

import (
	"fmt"
	"io"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

func writeProblemTypes(args []string, stdout, stderr io.Writer) int {
	items, err := apicode.ProblemTypes(api.V2RowRefusals())
	if err != nil {
		fmt.Fprintf(stderr, "problem-types: %v\n", err)
		return 1
	}
	return writeRegistry("problem-types", "items", args, func() []apicode.ProblemType { return items }, stdout, stderr)
}
