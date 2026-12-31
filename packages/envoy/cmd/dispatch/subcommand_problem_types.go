package main

import (
	"io"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

func writeProblemTypes(args []string, stdout, stderr io.Writer) int {
	return writeRegistry("problem-types", "items", args, func() []apicode.ProblemType {
		return apicode.ProblemTypes(api.V2RowRefusals())
	}, stdout, stderr)
}
