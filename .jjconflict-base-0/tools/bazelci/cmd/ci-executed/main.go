package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/sjawhar/legion/tools/bazelci/repositoryinputs"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("ci-executed", flag.ContinueOnError)
	flags.SetOutput(stderr)
	workspace := flags.String("workspace", "", "workspace to read")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if *workspace == "" || flags.NArg() != 0 {
		fmt.Fprintln(stderr, "usage: ci-executed --workspace <dir>")
		return 2
	}
	execution, err := repositoryinputs.ExecutedByCI(*workspace)
	if err != nil {
		fmt.Fprintf(stderr, "ci-executed: %v\n", err)
		return 1
	}
	if err := json.NewEncoder(stdout).Encode(execution); err != nil {
		fmt.Fprintf(stderr, "ci-executed: %v\n", err)
		return 1
	}
	return 0
}
