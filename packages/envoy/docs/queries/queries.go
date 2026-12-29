// Package queries holds the measurement's DuckDB query files and the native-context head read's
// request, native_context_head_request.json, beside their docs (schemas.md), so that a test runs
// each query file and sends the request as the docs hold them (internal/linequery).
package queries

import "embed"

// Files holds each query file and native_context_head_request.json under its name.
//
//go:embed *.sql *.json
var Files embed.FS
