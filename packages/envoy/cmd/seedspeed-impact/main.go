// Command seedspeed-impact builds the O5 seeded measurement postings, then O5b's extra objects
// beside them (store.BuildImpactO5bPostings), and measures rollback-only single-item refreshes.
// It never starts an online worker.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"regexp"
	"syscall"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var readerRolePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,62}$`)

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	os.Exit(run(ctx, os.Args[1:], os.Getenv("DATABASE_URL"), os.Stdout, os.Stderr))
}

func run(ctx context.Context, args []string, dsn string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] != "build" && args[0] != "probe-writes" {
		fmt.Fprintln(stderr, "usage: seedspeed-impact build --reader-role ROLE | probe-writes [--with-trigger] (DATABASE_URL required)")
		return 2
	}
	flags := flag.NewFlagSet("seedspeed-impact", flag.ContinueOnError)
	flags.SetOutput(io.Discard) // A refused argument can be a secret URL; never echo it.
	readerRole := flags.String("reader-role", "", "existing measured server database role")
	withTrigger := flags.Bool("with-trigger", false, "measure search_items writes through the enabled postings trigger")
	if err := flags.Parse(args[1:]); err != nil || flags.NArg() != 0 {
		fmt.Fprintln(stderr, "invalid seedspeed-impact arguments")
		return 2
	}
	if args[0] == "build" && *withTrigger {
		fmt.Fprintln(stderr, "--with-trigger applies only to probe-writes")
		return 2
	}
	if (args[0] == "build" || *readerRole != "") && !readerRolePattern.MatchString(*readerRole) {
		fmt.Fprintln(stderr, "--reader-role must be a database identifier of 1 to 63 ASCII letters, digits or underscores, starting with a letter or underscore")
		return 2
	}
	if dsn == "" {
		fmt.Fprintln(stderr, "DATABASE_URL is required")
		return 2
	}
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		fmt.Fprintln(stderr, "connect to the Job database failed")
		return 1
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	var report any
	if args[0] == "build" {
		report, err = store.BuildImpactO5bPostings(ctx, conn)
		if err == nil {
			role := pgx.Identifier{*readerRole}.Sanitize()
			_, err = conn.Exec(ctx, `grant select on public.o5_impact_postings to `+role+`;
			  grant execute on function public.o5_impact(tsvector,text), public.o5_lexemes(tsquery),
			    public.o5_score(text,text,tsvector,text,text,text,text[]) to `+role)
		}
		if err == nil {
			// O5b's one extra grant: the count change reads o5b_unposted. Its triggers' functions
			// run as their owner, so the role gets no write grant.
			_, err = conn.Exec(ctx, `grant select on public.o5b_unposted to `+pgx.Identifier{*readerRole}.Sanitize())
		}
	} else if *withTrigger {
		report, err = store.ProbeImpactTriggerWrites(ctx, conn)
	} else {
		report, err = store.ProbeImpactWrites(ctx, conn)
	}
	if err != nil {
		// SQL errors can contain values from a connection or source row. Print
		// SQLSTATE, when available, but never the URL or canonical source text.
		code := ""
		var state interface{ SQLState() string }
		if errors.As(err, &state) {
			code = " (SQLSTATE " + state.SQLState() + ")"
		}
		fmt.Fprintln(stderr, "impact "+args[0]+" failed"+code)
		return 1
	}
	if err := json.NewEncoder(stdout).Encode(report); err != nil {
		fmt.Fprintln(stderr, "write impact JSON report failed")
		return 1
	}
	return 0
}
