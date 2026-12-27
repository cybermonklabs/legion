// Command dispatch-migration-locks judges the table locks of the migrations that a change adds to
// Dispatch's store (internal/dispatch/store/README.md):
//
//	dispatch-migration-locks check --base-state <file> --postgres <bin/postgres> --logs <directory> [--share 1/4] [--head <directory>]
//	dispatch-migration-locks apply --set <directory>
//
// check builds the change base's schema on PostgreSQL servers of its own, runs each added migration
// of its share with the store's runner, and exits 1 unless every one of them passes. The change is
// what this build's store holds beyond the base, or what <directory>/migrations does. apply runs
// the same runner over <directory>/migrations on the database that DATABASE_URL names, as a process
// of its own.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var errNotPassed = errors.New("a migration that the change adds does not pass; packages/envoy/internal/dispatch/store/README.md gives each rule and its remedy")

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	err := run(ctx, os.Args[1:], os.Stdout)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "dispatch-migration-locks:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New("name a command: check or apply")
	}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	flags.SetOutput(out)
	switch args[0] {
	case "check":
		var in inputs
		flags.StringVar(&in.baseState, "base-state", "", "the state file of the change base's migrations, as bazel/change_base.bzl writes it")
		flags.StringVar(&in.server, "postgres", "", "the server program of a PostgreSQL 18 tree with its locales, pgvector and pg_textsearch")
		flags.StringVar(&in.logs, "logs", "", "a directory that keeps the servers' logs")
		flags.StringVar(&in.head, "head", "", "a directory whose migrations/ holds the change's set, in place of this build's")
		share := flags.String("share", "1/1", "the share of the added migrations to judge, such as 1/4")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		var err error
		if in.share, in.shares, err = parseShare(*share); err != nil {
			return err
		}
		passed, err := checkChange(ctx, in, out)
		if err == nil && !passed {
			err = errNotPassed
		}
		return err
	case "apply":
		set := flags.String("set", "", "a directory whose migrations/ holds the set to apply")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		return applySet(ctx, os.Getenv(store.DSNSetting), *set)
	}
	return fmt.Errorf("%q is no command: name check or apply", args[0])
}

func applySet(ctx context.Context, databaseURL, set string) error {
	if set == "" {
		return errors.New("--set names no directory")
	}
	db, err := store.Open(ctx, databaseURL)
	if err != nil {
		return err
	}
	defer db.Pool.Close()
	return db.MigrateSet(ctx, os.DirFS(set))
}

type inputs struct {
	baseState, head, server, logs string
	share, shares                 int
}

func checkChange(ctx context.Context, in inputs, out io.Writer) (passed bool, err error) {
	base, err := stagedBase(in.baseState)
	if err != nil {
		return false, err
	}
	head := store.Migrations()
	if in.head != "" {
		head = os.DirFS(in.head)
	}
	ch, err := readChange(base, head)
	if err != nil {
		return false, err
	}
	k := &checker{out: out, share: in.share, shares: in.shares}
	if in.share >= len(ch.added) {
		return k.check(ctx, ch)
	}
	if k.postgres, err = newPostgres(ctx, in.server, in.logs); err != nil {
		if cause := context.Cause(ctx); cause != nil {
			k.logUnjudged(ch, fmt.Errorf("%w: %w", cause, err))
			return false, nil
		}
		return false, err
	}
	defer func() { err = errors.Join(err, k.postgres.close()) }()
	return k.check(ctx, ch)
}
