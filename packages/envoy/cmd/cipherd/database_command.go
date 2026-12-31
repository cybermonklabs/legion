package main

import (
	"context"
	"fmt"
	"io"
	"os"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/config"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/redact"
)

// commandStore opens the database that BROKER_DATABASE_URL names for the subcommand command. database names it in the
// command's own messages, without a password. Where st is nil the refusal is on stderr and code is the exit code.
func commandStore(ctx context.Context, command string, stderr io.Writer) (st *store.Store, database string, code int) {
	cfg, err := config.LoadDatabase(os.Getenv)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", command, err)
		return nil, "", 2
	}
	database = "BROKER_DATABASE_URL " + redact.URL(cfg.DatabaseURL)
	st, err = openStore(ctx, cfg)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %s: %v\n", command, database, err)
		return nil, "", exitUnknown
	}
	return st, database, 0
}

func noArgument(args []string, stderr io.Writer) bool {
	if len(args) == 1 {
		return true
	}
	fmt.Fprintf(stderr, "broker: usage: broker %s, with no argument\n", args[0])
	return false
}
