package main

import (
	"context"
	"fmt"
	"io"
)

const afterRestoreCommand = "after-restore"

func afterRestore(ctx context.Context, stdout, stderr io.Writer) int {
	st, database, code := commandStore(ctx, afterRestoreCommand, stderr)
	if st == nil {
		return code
	}
	defer st.Close()
	taken, err := st.TakeRestoredRights(ctx)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %s: nothing was changed: %v\n", afterRestoreCommand, database, err)
		return exitUnknown
	}
	for _, right := range taken {
		fmt.Fprintf(stdout, "%s: %d\n", right.What, right.Rows)
	}
	return 0
}
