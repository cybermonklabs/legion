package main

import (
	"errors"
	"io"
	"os"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/envoyops"
	"github.com/sjawhar/envoy/envoytools"
	"github.com/sjawhar/envoy/slackpost"
	"github.com/spf13/cobra"
)

func runMCPServe(cmd *cobra.Command, _ []string) error {
	executable, err := os.Executable()
	if err != nil {
		return clikit.Failure(clikit.Problem{Code: "FAILED", Detail: "The path of this envoy program, which slack_post runs as its poster, could not be read: " + err.Error() + "."})
	}
	server, err := envoytools.NewServer(envoytools.Options{
		Config: envoyops.Config{
			Lookup: settings.Lookup, Ancestry: processAncestry(), UserAgent: clikit.UserAgent(cmd, cmd.Root().Version), SocketTimeout: socketTimeout(),
		},
		Slack:   slackpost.Environment{Lookup: settings.Lookup, Poster: slackpost.PosterCommand(executable)},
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
