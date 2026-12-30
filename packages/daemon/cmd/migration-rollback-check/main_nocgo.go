//go:build !cgo

package main

import (
	"fmt"
	"os"
)

func main() {
	fmt.Fprintln(os.Stderr, "migration-rollback-check requires CGO_ENABLED=1 for the PostgreSQL parser")
	os.Exit(2)
}
