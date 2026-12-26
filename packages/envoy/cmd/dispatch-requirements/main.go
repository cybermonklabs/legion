package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/sjawhar/envoy/internal/dispatchneeds"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) < 1 || len(args) > 2 {
		fmt.Fprintln(stderr, "usage: dispatch-requirements <commit> [<path>]")
		return 2
	}
	written, err := render(args[0])
	if err == nil {
		if len(args) == 2 {
			err = os.WriteFile(args[1], written, 0o644)
		} else {
			_, err = stdout.Write(written)
		}
	}
	if err != nil {
		fmt.Fprintf(stderr, "dispatch-requirements: %v\n", err)
		return 1
	}
	return 0
}

func render(commit string) ([]byte, error) {
	document, err := dispatchneeds.Of(commit)
	if err != nil {
		return nil, err
	}
	var written bytes.Buffer
	encoder := json.NewEncoder(&written)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(document); err != nil {
		return nil, err
	}
	return written.Bytes(), nil
}
