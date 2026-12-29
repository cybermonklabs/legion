package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

const deployPointerUsage = `usage:
  envoy-dispatch deploy-pointer check
      Compare each program's stored current pointer with the greatest (deployed_at, id) of its
      deploys, the row a build before the pointer reads as current, and write what disagrees.
      Writes nothing. A pair that holds an Apply receipt is left out: its pointer moves only with a
      later Apply completion, so its greatest row may be history.
  envoy-dispatch deploy-pointer check --reconcile
      Set the pointer of each disagreeing pair to that row first, then compare again.
  envoy-dispatch deploy-pointer switch [--reconcile]
      Reconcile or check, and, with every pair agreeing, turn the servers' current reads to the
      pointer and admit Apply receipts, both for every server at once. One pair that disagrees
      refuses the switch and writes nothing.
  envoy-dispatch deploy-pointer rollback [--reconcile]
      Compare every pair, the pairs that hold a receipt included. With --reconcile, set each
      disagreeing pair's pointer to its greatest (deployed_at, id) first. Run it before
      20261229064715_deploy_receipts.down.sql: once it reports every pair agreeing, the drop leaves
      each pair's current build where it is. It never switches the reads.

Each mode holds every repository's deploy writer lock while it runs, so no deploy write of either
build commits between the comparison and the switch. The switch is thrown once; a second switch
changes nothing.
`

func deployPointerCommand(ctx context.Context, args []string, databaseURL string, out, errOut io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintf(errOut, "deploy-pointer: name a mode, check, switch or rollback\n%s", deployPointerUsage)
		return 2
	}
	var switchReads, rollback bool
	switch mode := args[0]; mode {
	case "check":
	case "switch":
		switchReads = true
	case "rollback":
		rollback = true
	default:
		fmt.Fprintf(errOut, "deploy-pointer: unknown mode %q; the modes are check, switch and rollback\n%s", mode, deployPointerUsage)
		return 2
	}
	flags := flag.NewFlagSet("deploy-pointer", flag.ContinueOnError)
	flags.SetOutput(errOut)
	flags.Usage = func() { fmt.Fprint(errOut, deployPointerUsage) }
	reconcile := flags.Bool("reconcile", false, "set each disagreeing pair's pointer to its greatest (deployed_at, id) before comparing")
	if err := flags.Parse(args[1:]); err != nil {
		return 2
	}
	if flags.NArg() != 0 {
		fmt.Fprintf(errOut, "deploy-pointer: unexpected argument %q\n%s", flags.Arg(0), deployPointerUsage)
		return 2
	}
	database, ok := openMigratedWithoutBlockSchema(ctx, "deploy-pointer", databaseURL, errOut)
	if !ok {
		return 1
	}
	defer database.Pool.Close()
	switchPointer := func() (delivery.DeployPointerSwitch, error) {
		if rollback {
			return delivery.RollbackDeployPointer(ctx, database.Pool, *reconcile)
		}
		return delivery.SwitchDeployPointer(ctx, database.Pool, *reconcile, switchReads)
	}
	done, err := switchPointer()
	if refused := (*delivery.DeployPointerNotReconciled)(nil); errors.As(err, &refused) {
		fmt.Fprintf(errOut, "deploy-pointer: %d of %d pairs disagree with their latest deploy; nothing was written\n", len(refused.Disagreements), done.Pairs)
		for _, pair := range refused.Disagreements {
			fmt.Fprintf(errOut, "  %s\n", pair)
		}
		fmt.Fprintln(errOut, "run deploy-pointer check --reconcile, or switch --reconcile, once every old server has stopped")
		return 1
	}
	if err != nil {
		fmt.Fprintf(errOut, "deploy-pointer: %v\n", err)
		return 1
	}
	for _, pair := range done.Reconciled {
		fmt.Fprintf(out, "reconciled %s\n", pair)
	}
	if done.Switched {
		fmt.Fprintf(out, "switched: %d pairs agree; current is read from the pointer and Apply receipts are admitted\n", done.Pairs)
		return 0
	}
	fmt.Fprintf(out, "%d pairs agree with their latest deploy\n", done.Pairs)
	return 0
}
