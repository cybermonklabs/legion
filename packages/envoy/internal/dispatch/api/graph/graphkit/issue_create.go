package graphkit

import (
	"time"
)

// duplicateGateTimeout bounds the near-copy gate's whole read, on the context and as the read
// transaction's own statement_timeout. Every create waits on it before it is written: past it the
// create goes in and is told that no near-copy check was made, which is what a slow read must cost
// rather than a project nobody can write to.
//
// It is an estimate, not a measurement: 500 ms, taken from a replay of past creates on an idle
// machine (p50 135 ms, p95 228 ms, max 566 ms), cut 9 of INFRA's first 29 creates in production
// (2026-11-17). If production's reads are a uniform multiple of the replay's (about three times,
// which puts the replay's 70th percentile at 500 ms), 2 s covers the replay's slowest read. How long
// each read takes, and the step a read the bound cuts was in, is read from near_copy_checks'
// read_ms and read_stage.
const duplicateGateTimeout = 2 * time.Second
