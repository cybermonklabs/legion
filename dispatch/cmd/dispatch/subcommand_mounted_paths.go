package main

import (
	"io"

	"github.com/cybermonklabs/legion/dispatch/internal/platform/routing"
)

func writeMountedPaths(args []string, stdout, stderr io.Writer) int {
	return writeRegistry("mounted-paths", "paths", args, routing.All, stdout, stderr)
}
