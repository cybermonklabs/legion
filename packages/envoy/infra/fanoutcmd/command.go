// Package fanoutcmd is the envoy-infra fanout command group, for an operator who repairs what Envoy's
// fan-out service leaves to a person.
package fanoutcmd

import (
	"context"
	"fmt"
	"io"
	"os"
	"time"
)

// Command runs the envoy-infra fanout command that args start with, and returns its exit code.
func Command(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 {
		switch args[0] {
		case "sign":
			return sign(ctx, args[1:], os.Getenv, time.Now, stdout, stderr)
		case "recover":
			return recoverStores(ctx, args[1:], os.Getenv, stdout, stderr)
		}
	}
	help := len(args) > 0 && isHelp(args[0])
	if !help {
		fmt.Fprint(stderr, "envoy-infra fanout: the commands are sign and recover\n")
	}
	fmt.Fprint(stderr, signUsage+recoverUsage)
	if help {
		return 0
	}
	return 2
}

func isHelp(word string) bool {
	return word == "-h" || word == "-help" || word == "--help"
}
