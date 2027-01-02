//go:build testhooks

package storetest

import (
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/store"
)

// ConnOf is store.ConnForTest for a test file that a build without testhooks compiles too. Without
// the tag it panics.
func ConnOf(tx pgx.Tx) *pgx.Conn { return store.ConnForTest(tx) }
