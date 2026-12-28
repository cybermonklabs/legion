//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/config"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

func ciPurge(ctx context.Context, args []string, env settingValues, out, errOut io.Writer) int {
	flags := flag.NewFlagSet("ci-purge", flag.ContinueOnError)
	flags.Usage = func() {
		fmt.Fprintln(errOut, "usage: envoy-dispatch ci-purge (--seq <n> | --all) --token-file <file>")
		fmt.Fprintln(errOut, "Run it under a writer hold: outside one the operator's grant refuses stored-message reads and purges of the CI copy stream.")
		fmt.Fprintln(errOut, "Do not replace the CI copy stream or change dispatch-ci while this command runs: its checks and purge are not atomic.")
		fmt.Fprintln(errOut, "The gap row spans from the first pending CI copy to the purge's last sequence and may include copies already acknowledged out of order.")
		flags.PrintDefaults()
	}
	flags.SetOutput(errOut)
	seq := flags.Uint64("seq", 0, "purge CI copies before this stream sequence")
	all := flags.Bool("all", false, "purge CI copies present at inspection")
	tokenFile := flags.String("token-file", "", "file holding the operator's platform identity token, read once")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() != 0 || (*seq == 0) == !*all || strings.TrimSpace(*tokenFile) == "" || *seq > math.MaxInt64 {
		fmt.Fprintln(errOut, "ci-purge: provide --seq <positive sequence> or --all, and --token-file <file>")
		return 2
	}
	databaseURL := strings.TrimSpace(env.get("DATABASE_URL"))
	if databaseURL == "" {
		fmt.Fprintln(errOut, "ci-purge: DATABASE_URL is required")
		return 2
	}
	token, err := natscred.ServiceFile(*tokenFile, "--token-file").Read()
	if err != nil {
		fmt.Fprintf(errOut, "ci-purge: %v\n", err)
		return 2
	}
	cfg, err := loadEnvoyConfig(env, config.LoadOptions{})
	if err != nil {
		fmt.Fprintf(errOut, "ci-purge: load NATS configuration: %v\n", err)
		return 1
	}
	db, err := store.Open(ctx, databaseURL)
	if err != nil {
		fmt.Fprintf(errOut, "ci-purge: open database: %v\n", err)
		return 1
	}
	defer db.Pool.Close()
	operator, err := bus.ConnectCIPurgeOperator(cfg.Envoy.NatsURLs, token, natsgrant.OperatorInbox)
	if err != nil {
		fmt.Fprintf(errOut, "ci-purge: %v\n", err)
		return 1
	}
	defer operator.Close()
	return runCIPurge(ctx, db.Pool, operator, *seq, out, errOut)
}

// The names below stand in, in the red commit only, for the evidence model's ci-purge, and keep the
// release before's flow: no writer record, no check before the insert, a plain insert of the row.

type ciPurgeBroker interface {
	InspectCIPurge(ctx context.Context, cutoff uint64) (bus.CIPurgePlan, error)
	CheckCIPurgePlan(ctx context.Context, plan bus.CIPurgePlan) error
	PurgeCIThrough(ctx context.Context, cutoff uint64) error
}

func runCIPurge(ctx context.Context, pool *store.Pool, broker ciPurgeBroker, seq uint64, out, errOut io.Writer) int {
	if err := takeCIPurgeLane(ctx, pool); err != nil {
		fmt.Fprintf(errOut, "ci-purge: take the CI copy lane: %v\n", err)
		return 1
	}
	plan, err := broker.InspectCIPurge(ctx, seq)
	if err != nil {
		fmt.Fprintf(errOut, "ci-purge: inspect: %v\n", err)
		return 1
	}
	if plan.Cutoff > math.MaxInt64 {
		fmt.Fprintln(errOut, "ci-purge: inspected sequence exceeds the database's range")
		return 1
	}
	if plan.Gap == nil {
		fmt.Fprintln(out, "ci-purge: no pending CI messages found in the inspected range")
	} else {
		if _, err := recordCIPurgeGapIn(ctx, pool, plan, broker.CheckCIPurgePlan); err != nil {
			fmt.Fprintf(errOut, "ci-purge: %v\n", err)
			return 1
		}
		fmt.Fprintf(out, "ci-purge: committed the gap %d..%d; messages in it may already be acknowledged out of order\n", plan.Gap.First, plan.Gap.Last)
	}
	if err = broker.CheckCIPurgePlan(ctx, plan); err != nil {
		fmt.Fprintf(errOut, "ci-purge: gap rows retained; %v\n", err)
		return 1
	}
	if err = broker.PurgeCIThrough(ctx, plan.Cutoff); err != nil {
		fmt.Fprintf(errOut, "ci-purge: gap rows retained; purge failed: %v\n", err)
		return 1
	}
	fmt.Fprintf(out, "ci-purge: purged stream messages before sequence %d\n", plan.Cutoff)
	return 0
}

var errCIPurgePlanChanged = errors.New("the copy stream or its consumer changed since inspection")

var ciPurgeWriter = cievents.CILaneWriter{Writer: cievents.CILanePurge, Generation: cievents.CILaneGeneration}

func takeCIPurgeLane(context.Context, *store.Pool) error { return nil }

func recordCIPurgeGapIn(ctx context.Context, pool *store.Pool, plan bus.CIPurgePlan,
	check func(context.Context, bus.CIPurgePlan) error) (bool, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	inserted, err := recordCIPurgeGap(ctx, tx, plan, check)
	if err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("commit gaps: %w", err)
	}
	return inserted, nil
}

func recordCIPurgeGap(ctx context.Context, tx pgx.Tx, plan bus.CIPurgePlan,
	_ func(context.Context, bus.CIPurgePlan) error) (bool, error) {
	gap := plan.Gap
	if gap == nil {
		return false, nil
	}
	if _, err := tx.Exec(ctx, `insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at, operator_purge, unmeasured)
		values ($1, $2, $3, $4, $5, $5, true, false)`,
		plan.Epoch, int64(gap.First), int64(gap.Last), gap.From, plan.At); err != nil {
		return false, fmt.Errorf("write gap: %w", err)
	}
	if err := cievents.MarkOpenHeadsOwed(ctx, tx); err != nil {
		return false, fmt.Errorf("mark the open heads owed: %w", err)
	}
	return true, nil
}
