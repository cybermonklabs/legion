package main

import (
	"io"

	"github.com/cybermonklabs/legion/dispatch/internal/api"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
)

func writeProblemTypes(args []string, stdout, stderr io.Writer) int {
	return writeRegistry("problem-types", "items", args, func() []apicode.ProblemType {
		return apicode.ProblemTypes(api.V2RowRefusals())
	}, stdout, stderr)
}
