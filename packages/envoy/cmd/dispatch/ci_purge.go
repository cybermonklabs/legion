//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package main

import (
	"context"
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
	plan, err := operator.InspectCIPurge(ctx, *seq)
	if err != nil {
		fmt.Fprintf(errOut, "ci-purge: inspect: %v\n", err)
		return 1
	}
	if plan.Cutoff > math.MaxInt64 {
		fmt.Fprintln(errOut, "ci-purge: inspected sequence exceeds the database's range")
		return 1
	}
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		fmt.Fprintf(errOut, "ci-purge: begin gap transaction: %v\n", err)
		return 1
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var written []string
	if plan.Gap != nil {
		if written, err = recordCIPurgeGap(ctx, tx, plan); err != nil {
			fmt.Fprintf(errOut, "ci-purge: write gap: %v\n", err)
			return 1
		}
		if err = cievents.MarkOpenHeadsOwed(ctx, tx); err != nil {
			fmt.Fprintf(errOut, "ci-purge: mark the open heads owed: %v\n", err)
			return 1
		}
	}
	if err = tx.Commit(ctx); err != nil {
		fmt.Fprintf(errOut, "ci-purge: commit gaps: %v\n", err)
		return 1
	}
	if plan.Gap == nil {
		fmt.Fprintln(out, "ci-purge: no pending CI messages found in the inspected range")
	} else {
		fmt.Fprintf(out, "ci-purge: committed the gap %d..%d; messages in it may already be acknowledged out of order\n", plan.Gap.First, plan.Gap.Last)
		if whole := fmt.Sprintf("%d..%d", plan.Gap.First, plan.Gap.Last); len(written) != 1 || written[0] != whole {
			fmt.Fprintf(out, "ci-purge: gap rows of the stream epoch already named some of its copies; it wrote the rows [%s]\n", strings.Join(written, " "))
		}
	}
	if err = operator.CheckCIPurgePlan(ctx, plan); err != nil {
		fmt.Fprintf(errOut, "ci-purge: gap rows retained; %v\n", err)
		return 1
	}
	if err = operator.PurgeCIThrough(ctx, plan.Cutoff); err != nil {
		fmt.Fprintf(errOut, "ci-purge: gap rows retained; purge failed: %v\n", err)
		return 1
	}
	fmt.Fprintf(out, "ci-purge: purged stream messages before sequence %d\n", plan.Cutoff)
	return 0
}

// recordCIPurgeGap writes the purge's gap (plan.Gap) as closed operator rows of the copies in it
// that no gap row of the stream epoch names yet, and returns their ranges. The rows of an epoch that
// name their copies are disjoint, so each copy counts once; a row of unknown extent names none. The
// copy lane's watch reads and writes the epoch's rows under its position row, so the purge takes
// that row first, in the order the watch takes them (ci_event_positions, then ci_event_gaps), and
// reads the rows that watch wrote; a watch may hold the row past the role's default
// statement_timeout, so the wait lifts it (store.ExecLockWait). Where the lane has no position row,
// no watch writes the rows, and the lock takes none.
func recordCIPurgeGap(ctx context.Context, tx pgx.Tx, plan bus.CIPurgePlan) ([]string, error) {
	if err := store.ExecLockWait(ctx, tx, `select 1 from ci_event_positions where durable = $1 and worker = 0 for update`,
		bus.DispatchCICopiesPosition); err != nil {
		return nil, fmt.Errorf("wait for the copy lane's watch: %w", err)
	}
	rows, err := tx.Query(ctx, `insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at, operator_purge, unmeasured)
		select $1, lower(piece), upper(piece) - 1, $4, $5, $5, true, false
		from unnest(int8multirange(int8range($2, $3, '[]')) - (
			select coalesce(range_agg(int8range(first_seq, last_seq, '[]')), '{}') from ci_event_gaps
			where stream_epoch = $1 and not unmeasured and first_seq <= last_seq and false)) as piece
		returning first_seq || '..' || last_seq`,
		plan.Epoch, int64(plan.Gap.First), int64(plan.Gap.Last), plan.Gap.From, plan.At)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
