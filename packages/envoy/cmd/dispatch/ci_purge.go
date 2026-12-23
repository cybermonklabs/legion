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
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

// ciPurge records the potentially lost CI messages before the operator purges the shared stream. It
// connects as the deployment's operator, presenting the operator's platform identity token from
// --token-file to the hub's auth service, which answers with the operator's grant for the writer
// hold's phase (natsgrant.Operator): only the held phase holds the stream's stored-message get and
// purge, so the command runs under a writer hold. Dispatch's own NATS user holds no purge of the
// stream.
func ciPurge(ctx context.Context, args []string, env settingValues, out, errOut io.Writer) int {
	flags := flag.NewFlagSet("ci-purge", flag.ContinueOnError)
	flags.Usage = func() {
		fmt.Fprintln(errOut, "usage: envoy-dispatch ci-purge (--seq <n> | --all) --token-file <file>")
		fmt.Fprintln(errOut, "Run it under a writer hold: outside one the operator's grant refuses the stream's message reads and its purge.")
		fmt.Fprintln(errOut, "Do not replace the stream or change dispatch-ci while this command runs: its checks and purge are not atomic.")
		fmt.Fprintln(errOut, "The one gap row it writes spans from the first pending CI message to the purge's last sequence, and can include messages acknowledged out of order.")
		flags.PrintDefaults()
	}
	flags.SetOutput(errOut)
	seq := flags.Uint64("seq", 0, "purge messages before this stream sequence")
	all := flags.Bool("all", false, "purge messages present at inspection")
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
	if gap := plan.Gap; gap != nil {
		_, err = tx.Exec(ctx, `insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at)
			values ($1, $2, $3, $4, $5, $5)`,
			plan.Epoch, int64(gap.First), int64(gap.Last), gap.From, plan.At)
		if err != nil {
			fmt.Fprintf(errOut, "ci-purge: write gap: %v\n", err)
			return 1
		}
		// The gap's end is what every open head's record reads its statuses against, so the
		// settler must read those heads again (cievents.MarkOpenHeadsOwed).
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
