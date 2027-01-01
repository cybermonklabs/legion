package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const deployPointerUsage = `usage:
  envoy-dispatch deploy-pointer check
      Compare each program's stored current pointer, its row of deploys marked current, with the
      greatest (deployed_at, id) of its deploys, the row a build before the pointer reads as
      current, and write what disagrees. Writes nothing.
  envoy-dispatch deploy-pointer check --reconcile
      Set the pointer of each disagreeing pair to that row first, then compare again.
  envoy-dispatch deploy-pointer switch [--reconcile]
      Reconcile or check, and, with every pair agreeing, turn the servers' current reads to the
      pointer and admit Apply receipts, both for every server at once. One pair that disagrees
      refuses the switch and writes nothing.

Each mode refuses a database that has a migration still to apply, and applies none: boot a server
of this build, which applies them, first. It also refuses a database that lacks a migration of which
this build holds no file, and names the release to run on it first.
Each mode holds every repository's deploy writer lock while it runs, so no deploy write of either
build commits between the comparison and the switch.
The switch is thrown once, as the row of release_pass_receipts under the pass
deploy-pointer-switch that names this build; a second switch changes nothing.
`

func deployPointerCommand(ctx context.Context, args []string, databaseURL string, out, errOut io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintf(errOut, "deploy-pointer: name a mode, check or switch\n%s", deployPointerUsage)
		return 2
	}
	var switchReads bool
	switch mode := args[0]; mode {
	case "check":
	case "switch":
		switchReads = true
	default:
		fmt.Fprintf(errOut, "deploy-pointer: unknown mode %q; the modes are check and switch\n%s", mode, deployPointerUsage)
		return 2
	}
	flags := flag.NewFlagSet("deploy-pointer", flag.ContinueOnError)
	flags.SetOutput(errOut)
	reconcile := flags.Bool("reconcile", false, "set each disagreeing pair's pointer to its greatest (deployed_at, id) before comparing")
	if err := flags.Parse(args[1:]); err != nil {
		return 2
	}
	if flags.NArg() != 0 {
		fmt.Fprintf(errOut, "deploy-pointer: unexpected argument %q\n%s", flags.Arg(0), deployPointerUsage)
		return 2
	}
	database, ok := openDeployPointerStore(ctx, databaseURL, errOut)
	if !ok {
		return 1
	}
	defer database.Pool.Close()
	done, err := delivery.SwitchDeployPointer(ctx, database.Pool, *reconcile, switchReads, processBuild())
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

func openDeployPointerStore(ctx context.Context, databaseURL string, errOut io.Writer) (*store.Store, bool) {
	if strings.TrimSpace(databaseURL) == "" {
		fmt.Fprintln(errOut, "deploy-pointer: DATABASE_URL is required")
		return nil, false
	}
	check, err := store.CheckVersions(ctx, databaseURL)
	if err != nil {
		fmt.Fprintf(errOut, "deploy-pointer: read which migrations the database has still to apply: %v\n", err)
		return nil, false
	}
	if len(check.Missing) > 0 {
		fmt.Fprintf(errOut, "deploy-pointer: the database lacks versions that this build's baseline covers (%d, the first %d), and this build holds no file of them: run release %s on it, then a server of this build; see \"Migrations\" in the guide Running Dispatch\n",
			len(check.Missing), check.Missing[0], store.ReleasesWithCoveredFiles)
		return nil, false
	}
	if len(check.Pending) > 0 {
		owed := "every migration of this build"
		if check.Recorded > 0 {
			owed = strings.Join(check.Pending, ", ")
		}
		fmt.Fprintf(errOut, "deploy-pointer: the database has %s still to apply, and deploy-pointer applies no migration; boot a server of this build first\n", owed)
		return nil, false
	}
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		fmt.Fprintf(errOut, "deploy-pointer: open database: %v\n", err)
		return nil, false
	}
	return database, true
}
