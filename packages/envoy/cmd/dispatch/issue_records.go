package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/issuerecords"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func issueRecords(ctx context.Context, args []string, databaseURL string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("issue-records", flag.ContinueOnError)
	flags.SetOutput(stderr)
	var projects []string
	flags.Func("project", "a project key whose issues to read (repeatable); every public project when none is given", func(value string) error {
		key := strings.TrimSpace(value)
		if key == "" {
			return errors.New("a project key is not empty")
		}
		projects = append(projects, key)
		return nil
	})
	since := flags.String("since", "", "an RFC 3339 time: only the issues updated, given a hand-off, or given a write of a run of a step, at or after it")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(stderr, "issue-records: unexpected argument %q; the flags are --project and --since\n", flags.Arg(0))
		return 2
	}
	opts := issuerecords.Options{Projects: projects}
	if *since != "" {
		parsed, err := time.Parse(time.RFC3339, *since)
		if err != nil {
			fmt.Fprintf(stderr, "issue-records: --since %q is not an RFC 3339 time\n", *since)
			return 2
		}
		opts.Since = parsed
	}
	if strings.TrimSpace(databaseURL) == "" {
		fmt.Fprintln(stderr, "issue-records: DATABASE_URL is required")
		return 1
	}
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		fmt.Fprintf(stderr, "issue-records: open database: %v\n", err)
		return 1
	}
	defer database.Pool.Close()
	out := bufio.NewWriter(stdout)
	counts, err := issuerecords.Write(ctx, database, opts, out)
	if errors.Is(err, issuerecords.ErrUnknownProject) {
		fmt.Fprintf(stderr, "issue-records: %v\n", err)
		return 2
	}
	if err == nil {
		err = out.Flush()
	}
	if err != nil {
		fmt.Fprintf(stderr, "issue-records: %v\n", err)
		return 1
	}
	fmt.Fprintf(stderr, "issue-records: %d projects, %d issues, %d events, %d handoffs, %d step runs\n",
		counts.Projects, counts.Issues, counts.Events, counts.Handoffs, counts.Steps)
	return 0
}
