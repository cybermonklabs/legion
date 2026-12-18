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

	"github.com/sjawhar/envoy/internal/dispatch/issuerecords"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// projectFlags are the keys `issue-records --project` names, one a flag.
type projectFlags []string

func (p *projectFlags) String() string { return strings.Join(*p, ",") }

func (p *projectFlags) Set(value string) error {
	key := strings.TrimSpace(value)
	if key == "" {
		return errors.New("a project key is not empty")
	}
	*p = append(*p, key)
	return nil
}

// issueRecords is `envoy-dispatch issue-records`: the records of the issues of the projects
// --project names, or of every public project where it names none, as one JSON object a line on
// stdout (issuerecords.Write): each project's key and visibility, every event of each issue, and
// every run of each issue's Legion steps. --since keeps the issues updated at or after a time. It
// prints records, not rows derived from them: the reader derives what it needs, so one derivation
// holds the meaning of a stage, and the same records always print the same lines. It reads in one
// read-only transaction and migrates nothing. Exit 0 once every line is written, with a count of
// each record on stderr; 2 for a usage error or a key no project holds, writing nothing; 1 when the
// database cannot be read.
func issueRecords(ctx context.Context, args []string, databaseURL string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("issue-records", flag.ContinueOnError)
	flags.SetOutput(stderr)
	var projects projectFlags
	flags.Var(&projects, "project", "a project key whose issues to read (repeatable); every public project when none is given")
	since := flags.String("since", "", "an RFC 3339 time: only the issues updated at or after it")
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
	fmt.Fprintf(stderr, "issue-records: %d projects, %d issues, %d events, %d step runs\n",
		counts.Projects, counts.Issues, counts.Events, counts.Steps)
	return 0
}
