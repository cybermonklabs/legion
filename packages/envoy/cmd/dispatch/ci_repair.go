package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ciRepair opens or closes the CI repair fence (ci_repair_open). open checks the registry of
// server processes first: every live process must run a metered build, and the database's
// clock must stand within the meter's bound of this host's. The meter admits requests 62
// minutes after the open. close closes the fence at once.
func ciRepair(ctx context.Context, args []string, env settingValues, out, errOut io.Writer) int {
	if len(args) != 1 || (args[0] != "open" && args[0] != "close") {
		fmt.Fprintln(errOut, "usage: envoy-dispatch ci-repair open|close")
		return 2
	}
	databaseURL := strings.TrimSpace(env.get("DATABASE_URL"))
	if databaseURL == "" {
		fmt.Fprintln(errOut, "ci-repair: DATABASE_URL is required")
		return 2
	}
	db, err := store.Open(ctx, databaseURL)
	if err != nil {
		fmt.Fprintf(errOut, "ci-repair: open the database: %v\n", err)
		return 1
	}
	defer db.Pool.Close()
	host, _ := os.Hostname()
	by := "ci-repair@" + host
	if args[0] == "close" {
		if err := githubapp.CloseRepairFence(ctx, db.Pool, by); err != nil {
			fmt.Fprintf(errOut, "ci-repair: close the fence: %v\n", err)
			return 1
		}
		fmt.Fprintln(out, "ci-repair: the fence is closed; the meter admits no request")
		return 0
	}
	opened, err := githubapp.OpenRepairFence(ctx, db.Pool, by)
	if err != nil {
		fmt.Fprintf(errOut, "ci-repair: open the fence: %v\n", err)
		if errors.Is(err, githubapp.ErrRepairFenceRefused) {
			return 3
		}
		return 1
	}
	fmt.Fprintf(out, "ci-repair: the fence opened at %s; the meter admits requests from %s\n",
		opened.UTC().Format(time.RFC3339), opened.Add(githubapp.RepairOpenWait).UTC().Format(time.RFC3339))
	return 0
}
