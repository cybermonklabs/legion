// Command mutant is fixture-server with one planted fault, which the link chooses:
// -ldflags=-X main.mutant=NAME. early reads FIXTURE_DATABASE_URL and contacts it before the entry
// parses anything. loose starts whatever the words are. help-word answers help, -h, --help and
// --version followed by a word as if the word were not there. accessor-init reads
// FIXTURE_DATABASE_URL through serverentry's accessor in init. double-start starts twice, and
// default-options starts with the options' default values, not the parsed ones.
package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/sjawhar/envoy/clitest/testdata/serverfixture"
	"github.com/sjawhar/envoy/serverentry"
)

var mutant string

func init() {
	if mutant == "accessor-init" {
		_ = serverentry.Getenv("FIXTURE_DATABASE_URL")
	}
}

func main() {
	server, start := serverfixture.New()
	args := os.Args[1:]
	switch mutant {
	case "early":
		if url := os.Getenv("FIXTURE_DATABASE_URL"); url != "" {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			_ = serverfixture.Contact(ctx, "tcp", url)
			cancel()
		}
	case "loose":
		_ = server.Options.Parse(args)
		serverentry.EndParsing()
		os.Exit(start())
	case "help-word":
		if len(args) > 1 && (args[0] == "help" || args[0] == "-h" || args[0] == "--help" || args[0] == "--version") {
			args = args[:1]
		}
	case "accessor-init":
	case "double-start":
		first := start
		start = func() int {
			first()
			return first()
		}
	case "default-options":
		start = func() int { return serverfixture.Start(time.Second, "fixture") }
	default:
		fmt.Fprintf(os.Stderr, "mutant: the link chose no mutant (%q)\n", mutant)
		os.Exit(1)
	}
	os.Exit(server.Run(args, os.Stdout, os.Stderr, start))
}
