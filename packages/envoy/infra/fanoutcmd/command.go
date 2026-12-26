// Package fanoutcmd is the envoy-infra fanout command group, the commands that run beside Envoy's
// fan-out service.
// Each verb is one row of verbs and lives in a file of its own.
package fanoutcmd

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
)

type verb struct {
	name  string
	usage string
	run   func(ctx context.Context, args []string, stdout, stderr io.Writer) int
}

var verbs = []verb{
	{name: "marks check-read", usage: checkReadUsage, run: checkReadCommand},
	{name: "marks turn-on-read", usage: turnOnReadUsage, run: turnOnReadCommand},
	{name: "marks wait-object", usage: waitObjectUsage, run: waitObjectCommand},
}

// Command runs the envoy-infra fanout verb that args start with, and returns its exit code.
func Command(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && isHelp(args[0]) {
		printUsage(stderr)
		return 0
	}
	names := make([]string, 0, len(verbs))
	for _, v := range verbs {
		words := strings.Fields(v.name)
		if len(args) >= len(words) && slices.Equal(args[:len(words)], words) {
			return v.run(ctx, args[len(words):], stdout, stderr)
		}
		names = append(names, v.name)
	}
	fmt.Fprintf(stderr, "envoy-infra fanout: the command is %s\n", strings.Join(names, ", "))
	printUsage(stderr)
	return 2
}

func printUsage(stderr io.Writer) {
	for _, v := range verbs {
		fmt.Fprint(stderr, v.usage)
	}
}

func isHelp(word string) bool {
	return word == "-h" || word == "-help" || word == "--help"
}
