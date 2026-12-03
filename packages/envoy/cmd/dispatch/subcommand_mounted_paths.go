package main

import (
	"encoding/json"
	"fmt"
	"io"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func writeMountedPaths(args []string, stdout, stderr io.Writer) int {
	if len(args) != 0 {
		fmt.Fprintf(stderr, "mounted-paths: unexpected argument %q\n", args[0])
		return 2
	}
	output := struct {
		Paths []routing.Row `json:"paths"`
	}{Paths: routing.All()}
	if err := json.NewEncoder(stdout).Encode(output); err != nil {
		fmt.Fprintf(stderr, "mounted-paths: %v\n", err)
		return 1
	}
	return 0
}
