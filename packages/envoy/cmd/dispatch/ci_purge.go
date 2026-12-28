//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"math"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/config"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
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
	var wrote []delivery.CIGapRange
	if gap := plan.Gap; gap != nil {
		if err = delivery.LockCIIntakePosition(ctx, tx); err != nil {
			fmt.Fprintf(errOut, "ci-purge: lock the CI intake's position: %v\n", err)
			return 1
		}
		if err = operator.RecheckCIPurgeGap(ctx, plan); err != nil {
			fmt.Fprintf(errOut, "ci-purge: %v; it wrote no gap and purged nothing, so run it again\n", err)
			return 1
		}
		if wrote, err = delivery.RecordCIPurgeGap(ctx, tx, plan.Epoch, gap.First, gap.Last, gap.From, plan.At); err != nil {
			fmt.Fprintf(errOut, "ci-purge: write gap: %v\n", err)
			return 1
		}
		if len(wrote) > 0 {
			if err = cievents.MarkOpenHeadsOwed(ctx, tx); err != nil {
				fmt.Fprintf(errOut, "ci-purge: mark the open heads owed: %v\n", err)
				return 1
			}
		}
	}
	if err = tx.Commit(ctx); err != nil {
		fmt.Fprintf(errOut, "ci-purge: commit gaps: %v\n", err)
		return 1
	}
	switch {
	case plan.Gap == nil:
		fmt.Fprintln(out, "ci-purge: no pending CI messages found in the inspected range")
	case len(wrote) == 0:
		fmt.Fprintf(out, "ci-purge: gap rows already hold %d..%d, so it wrote none\n", plan.Gap.First, plan.Gap.Last)
	}
	for _, part := range wrote {
		fmt.Fprintf(out, "ci-purge: committed the gap %d..%d; messages in it may already be acknowledged out of order\n", part.First, part.Last)
	}
	if err = operator.CheckCIPurgePlan(ctx, plan); err != nil {
		fmt.Fprintf(errOut, "ci-purge: gap rows retained, not marked as purged; %v\n", err)
		return 1
	}
	if err = operator.PurgeCIThrough(ctx, plan.Cutoff); err != nil {
		fmt.Fprintf(errOut, "ci-purge: gap rows retained, not marked as purged; purge failed: %v\n", err)
		return 1
	}
	fmt.Fprintf(out, "ci-purge: purged stream messages before sequence %d\n", plan.Cutoff)
	// The purge removed every copy below the cutoff, so it marks every ci_purge row of the epoch
	// below it: its own, and those of an earlier run whose mark failed.
	if _, err = db.Pool.Exec(ctx, `update ci_event_gaps set operator_purge = true
		where stream_epoch = $1 and reason = $2 and not operator_purge and last_seq < $3`,
		plan.Epoch, delivery.CIGapPurged, int64(plan.Cutoff)); err != nil {
		fmt.Fprintf(errOut, "ci-purge: the purge succeeded, but its gap rows are not marked as purged: %v; "+
			"the CI intake marks them once it finds their copies gone, or run the command again\n", err)
		return 1
	}
	return 0
}
