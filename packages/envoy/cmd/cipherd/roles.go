package main

import (
	"fmt"
	"io"

	"github.com/sjawhar/envoy/internal/cipher/store"
)

const databaseRightsCommand = "database-rights"

func databaseRights(stdout, stderr io.Writer) int {
	if err := store.WriteDatabaseRights(stdout); err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", databaseRightsCommand, err)
		return 1
	}
	return 0
}
