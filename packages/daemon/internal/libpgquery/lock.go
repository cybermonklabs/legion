// Package libpgquery holds the one lock under which the daemon's code calls libpg_query, through
// pg_query_go: pg_query_scan and pg_query_parse each point the process's standard error at a pipe
// of their own until they return, so two calls at once, from any two packages, can leave it at a
// pipe one of them has closed. textcheck/claimwalk and testpg/sqlcheck both parse SQL, and some
// test binaries link both.
package libpgquery

import "sync"

// Lock is held around every call of libpg_query.
var Lock sync.Mutex
