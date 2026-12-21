// Command github-native-cost evaluates native GitHub receipts with the shared reader.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/sjawhar/envoy/githubreceipts"
)

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("github-native-cost", flag.ContinueOnError)
	flags.SetOutput(stderr)
	manifest := flags.String("manifest", "", "path to a github-native-cost-manifest/v1 JSON file")
	if err := flags.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}
	if *manifest == "" || flags.NArg() != 0 {
		fmt.Fprintln(stderr, "usage: github-native-cost --manifest PATH")
		return 2
	}
	result := githubreceipts.ReadNativeCost(*manifest)
	if err := json.NewEncoder(stdout).Encode(result); err != nil {
		fmt.Fprintf(stderr, "github-native-cost: write result: %v\n", err)
		return 4
	}
	return result.ExitCode()
}
