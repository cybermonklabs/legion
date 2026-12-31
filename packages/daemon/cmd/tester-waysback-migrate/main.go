// Command tester-waysback-migrate is a scratch helper of PR 2a's tester (INFRA-10310, round 3), not
// for merge: it migrates the database at its one argument to this release, as a daemon's boot does.
package main

import (
	"context"
	"fmt"
	"os"

	"github.com/sjawhar/legion/daemon/internal/store"
)

func main() {
	ctx := context.Background()
	st, err := store.Open(ctx, os.Args[1])
	if err != nil {
		fmt.Fprintln(os.Stderr, "open:", err)
		os.Exit(1)
	}
	defer st.Close()
	applied, err := st.Migrate(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, "migrate:", err)
		os.Exit(1)
	}
	version, err := st.SchemaVersion(ctx)
	fmt.Printf("migrated: applied %d, schema version %d (%v)\n", applied, version, err)
}
