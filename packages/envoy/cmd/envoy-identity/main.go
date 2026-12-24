package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/sjawhar/envoy/cmd/envoy-identity/internal/issuer"
	"github.com/sjawhar/envoy/cmd/envoy-identity/internal/sts"
	"github.com/sjawhar/envoy/internal/buildversion"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 {
		switch args[0] {
		case "issuer":
			return issuer.Command(ctx, args[1:], stderr)
		case "sts":
			return sts.Command(ctx, args[1:], stdout, stderr)
		}
	}
	if len(args) == 1 && args[0] == "--version" {
		if _, err := fmt.Fprintf(stdout, "envoy-identity %s\n", buildversion.String()); err != nil {
			return 1
		}
		return 0
	}
	help := len(args) == 1 && (args[0] == "-h" || args[0] == "-help" || args[0] == "--help")
	if !help {
		_, _ = fmt.Fprintln(stderr, "envoy-identity: the command is issuer or sts, or --version alone")
	}
	_, _ = fmt.Fprintln(stderr, "usage: envoy-identity --version")
	issuer.Command(ctx, []string{"--help"}, stderr)
	sts.Command(ctx, []string{"--help"}, stdout, stderr)
	if help {
		return 0
	}
	return 2
}
