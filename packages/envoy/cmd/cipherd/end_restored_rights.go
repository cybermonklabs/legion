package main

import (
	"context"
	"io"
)

const endRestoredRightsCommand = "end-restored-rights"

func endRestoredRights(_ context.Context, _ []string, _, _ io.Writer) int {
	return 0
}
