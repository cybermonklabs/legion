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

// ciPurgeBroker is the broker side of ci-purge: bus.CIPurgeOperator.
type ciPurgeBroker interface {
	InspectCIPurge(ctx context.Context, cutoff uint64) (bus.CIPurgePlan, error)
	CheckCIPurgePlan(ctx context.Context, plan bus.CIPurgePlan) error
	PurgeCIThrough(ctx context.Context, cutoff uint64) error
}

// runCIPurge takes the copy lane, inspects the purge, records its gap (recordCIPurgeGap) and only
// then purges, checking the broker once more after the record commits.
func runCIPurge(ctx context.Context, pool *store.Pool, broker ciPurgeBroker, seq uint64, out, errOut io.Writer) int {
	// Record this release as the lane's writer before ci-purge reads a copy, and refuse while a
	// newer release holds the lane (cievents.TakeCILane).
	if err := takeCIPurgeLane(ctx, pool); err != nil {
		if errors.Is(err, cievents.ErrCILaneHeldByNewerWriter) {
			fmt.Fprintf(errOut, "ci-purge: %v; run ci-purge from that release\n", err)
		} else {
			fmt.Fprintf(errOut, "ci-purge: take the CI copy lane: %v\n", err)
		}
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
		inserted, err := recordCIPurgeGapIn(ctx, pool, plan, broker.CheckCIPurgePlan)
		switch {
		case errors.Is(err, errCIPurgePlanChanged):
			fmt.Fprintln(errOut, "ci-purge: the copy stream or its consumer changed since inspection; run ci-purge again to inspect and retry")
			return 1
		case errors.Is(err, cievents.ErrCILaneHeldByNewerWriter):
			fmt.Fprintf(errOut, "ci-purge: %v; run ci-purge from that release\n", err)
			return 1
		case errors.Is(err, errCIPurgeCommit):
			fmt.Fprintf(errOut, "ci-purge: %v\n", err)
			return 1
		case err != nil:
			fmt.Fprintf(errOut, "ci-purge: write gap: %v\n", err)
			return 1
		case inserted:
			fmt.Fprintf(out, "ci-purge: committed the gap %d..%d; messages in it may already be acknowledged out of order\n", plan.Gap.First, plan.Gap.Last)
		default:
			fmt.Fprintf(out, "ci-purge: the gap %d..%d is already recorded\n", plan.Gap.First, plan.Gap.Last)
		}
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

// errCIPurgePlanChanged is recordCIPurgeGap's refusal of a plan the broker no longer matches.
var errCIPurgePlanChanged = errors.New("the copy stream or its consumer changed since inspection")

// errCIPurgeCommit wraps the failed commit of the gap's transaction.
var errCIPurgeCommit = errors.New("commit gaps")

var ciPurgeWriter = cievents.CILaneWriter{Writer: cievents.CILanePurge, Generation: cievents.CILaneGeneration}

// takeCIPurgeLane records ci-purge as the copy lane's writer in a transaction of its own, before
// the inspection reads a copy. ci-purge holds the lane only under the lane lock.
func takeCIPurgeLane(ctx context.Context, pool *store.Pool) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := cievents.TakeCILane(ctx, tx, ciPurgeWriter); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// recordCIPurgeGapIn runs recordCIPurgeGap in a transaction of its own and commits it.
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
		return false, fmt.Errorf("%w: %w", errCIPurgeCommit, err)
	}
	return inserted, nil
}

// recordCIPurgeGap records the plan's gap as one closed operator row of its whole range in tx: it
// takes the lane (cievents.TakeCILane, the lane lock first), asks check whether the live copy stream
// and its consumer still match the plan, and only then inserts the row (cievents.InsertCIGap) and
// marks the open heads owed. A check that fails writes nothing and returns errCIPurgePlanChanged;
// the operator's retry is to run ci-purge again, which inspects again. The stored copy position is
// not read: it is no proof of the broker's identity. It reports whether it inserted a row: a stored
// row of the same extent whose bounds are as tight records the gap already.
func recordCIPurgeGap(ctx context.Context, tx pgx.Tx, plan bus.CIPurgePlan,
	check func(context.Context, bus.CIPurgePlan) error) (bool, error) {
	gap := plan.Gap
	if gap == nil {
		return false, nil
	}
	if _, err := cievents.TakeCILane(ctx, tx, ciPurgeWriter); err != nil {
		return false, err
	}
	if err := check(ctx, plan); err != nil {
		return false, fmt.Errorf("%w: %v", errCIPurgePlanChanged, err)
	}
	at := plan.At
	_, inserted, err := cievents.InsertCIGap(ctx, tx, cievents.CIGapRow{Epoch: plan.Epoch, First: gap.First, Last: gap.Last,
		From: gap.From, To: at, ClosedAt: &at, OperatorPurge: true, Reason: cievents.CIGapOperatorPurge})
	if err != nil {
		return false, err
	}
	if inserted {
		if err := cievents.MarkOpenHeadsOwed(ctx, tx); err != nil {
			return false, fmt.Errorf("mark the open heads owed: %w", err)
		}
	}
	return inserted, nil
}
