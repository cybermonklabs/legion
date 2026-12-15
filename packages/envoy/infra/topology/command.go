// Package topology runs `envoy-infra topology`, the commands that apply and check Envoy's declared
// JetStream topology (internal/topology/command, which the envoy image's envoy-topology runs too).
package topology

import (
	"context"
	"io"

	"github.com/sjawhar/envoy/internal/topology/command"
)

// Command runs `envoy-infra topology` with args, the words after "topology", and returns its
// exit code (command.Command).
func Command(ctx context.Context, args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	return command.Command(ctx, "envoy-infra topology", args, stdout, stderr, getenv)
}
