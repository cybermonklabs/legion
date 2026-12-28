package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const privacyOpenUsage = "usage: envoy-dispatch privacy-open --before <RFC 3339 time>"

func privacyOpen(ctx context.Context, args []string, databaseURL string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("privacy-open", flag.ContinueOnError)
	flags.SetOutput(stderr)
	before := flags.String("before", "", "an RFC 3339 time of the database's clock, read after the write that hid a project or limited a member had committed")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(stderr, "privacy-open: unexpected argument %q; %s\n", flags.Arg(0), privacyOpenUsage)
		return 2
	}
	if *before == "" {
		fmt.Fprintf(stderr, "privacy-open: --before is required; %s\n", privacyOpenUsage)
		return 2
	}
	moment, err := time.Parse(time.RFC3339, *before)
	if err != nil {
		fmt.Fprintf(stderr, "privacy-open: --before %q is not an RFC 3339 time\n", *before)
		return 2
	}
	if strings.TrimSpace(databaseURL) == "" {
		fmt.Fprintln(stderr, "privacy-open: DATABASE_URL is required")
		return 1
	}
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		fmt.Fprintf(stderr, "privacy-open: open database: %v\n", err)
		return 1
	}
	defer database.Pool.Close()
	open, err := database.OpenFromBefore(ctx, moment, "")
	if err != nil {
		fmt.Fprintf(stderr, "privacy-open: %v\n", err)
		return 1
	}
	if len(open) == 0 {
		fmt.Fprintf(stdout, "nothing from before %s is open\n", moment.UTC().Format(time.RFC3339Nano))
		return 0
	}
	for _, one := range open {
		writeStillOpen(stdout, one)
	}
	return 1
}

func writeStillOpen(out io.Writer, open store.StillOpen) {
	switch {
	case open.Until != nil:
		fmt.Fprintf(out, "requests from before can run until %s\n", open.Until.UTC().Format(time.RFC3339Nano))
	case open.Refusal != nil:
		fmt.Fprintf(out, "%s: %v\n", open.Kind, open.Refusal)
	case open.Oldest != nil:
		fmt.Fprintf(out, "%s: %d, oldest %s\n", open.Kind, open.Count, open.Oldest.UTC().Format(time.RFC3339))
	default:
		fmt.Fprintf(out, "%s: %d\n", open.Kind, open.Count)
	}
}
