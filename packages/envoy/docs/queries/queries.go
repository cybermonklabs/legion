// Package queries holds the measurement's DuckDB query files beside their docs (schemas.md), so
// that a test runs each file as the docs hold it (internal/linequery).
package queries

import "embed"

// Files holds each query file under its name.
//
//go:embed *.sql *.json
var Files embed.FS
