package hook

import (
	"context"
	"fmt"
	"io"

	"github.com/sjawhar/envoy/agentsession"
	"github.com/sjawhar/envoy/clikit"
)

func Run(_ context.Context, args []string, host agentsession.Harness, _ agentsession.Lookup, _ io.Reader, _, _ io.Writer, _ func(context.Context, string, string, string) (string, error)) error {
	return clikit.Usage(fmt.Sprintf("Unknown %s hook %q.", host, args[0]))
}
