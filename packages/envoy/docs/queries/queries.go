// Package queries holds the measurement's DuckDB query files.
package queries

import "embed"

// Files holds each query file under its name.
//
//go:embed *.sql
var Files embed.FS
