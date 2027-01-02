//go:build !testhooks

package storetest

import "github.com/jackc/pgx/v5"

func ConnOf(pgx.Tx) *pgx.Conn {
	panic("storetest: only a build with -tags testhooks hands out a transaction's connection")
}
