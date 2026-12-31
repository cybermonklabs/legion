package main

import (
	"errors"
	"io"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/envoytools"
	"github.com/spf13/cobra"
)

func runMCPServe(cmd *cobra.Command, _ []string) error {
	slack, err := slackEnvironment()
	if err != nil {
		return opsFailure(err)
	}
	server, err := envoytools.NewServer(envoytools.Options{
		Config:  opsConfig(cmd),
		Slack:   slack,
		Version: cmd.Root().Version,
	})
	if err != nil {
		return opsFailure(err)
	}
	transport := &mcp.IOTransport{Reader: io.NopCloser(cmd.InOrStdin()), Writer: nopWriteCloser{cmd.OutOrStdout()}}
	if err := server.Run(cmd.Context(), transport); err != nil && !errors.Is(err, io.EOF) {
		return clikit.Failure(clikit.Problem{Code: "TRANSPORT", Detail: "The MCP connection on stdin and stdout failed: " + err.Error() + "."})
	}
	return nil
}

type nopWriteCloser struct{ io.Writer }

func (nopWriteCloser) Close() error { return nil }
