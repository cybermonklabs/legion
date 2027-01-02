package main

import (
	"io"

	"github.com/cybermonklabs/legion/packages/envoy/oplimit"
)

func writeOperatingLimits(args []string, stdout, stderr io.Writer) int {
	return writeRegistry("operating-limits", "limits", args, oplimit.All, stdout, stderr)
}
