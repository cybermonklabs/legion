package main

import (
	"io"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/app"
)

func writeProblemTypes(args []string, stdout, stderr io.Writer) int {
	return writeRegistry("problem-types", "items", args, func() []apicode.ProblemType {
		return apicode.ProblemTypes(app.V2RowRefusals())
	}, stdout, stderr)
}
