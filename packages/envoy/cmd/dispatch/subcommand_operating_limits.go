package main

import (
	"encoding/json"
	"fmt"
	"io"

	"github.com/sjawhar/envoy/internal/oplimit"
)

func writeOperatingLimits(args []string, stdout, stderr io.Writer) int {
	if len(args) != 0 {
		fmt.Fprintf(stderr, "operating-limits: unexpected argument %q\n", args[0])
		return 2
	}
	output := struct {
		Limits []oplimit.Row `json:"limits"`
	}{Limits: oplimit.All()}
	if err := json.NewEncoder(stdout).Encode(output); err != nil {
		fmt.Fprintf(stderr, "operating-limits: %v\n", err)
		return 1
	}
	return 0
}
