package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// INFRA-6532: this file is the one part of the held-release test (held_release_test.go) that
// differs between cybermonklabs/legion#10082 and main. This is main's.

// heldReleaseDuePoints runs no point: main has no workflow core, so nothing of a step's wait for its
// agent is scheduled on the outbox, and only a fact's settle hands an agent on (handOnAgents).
func heldReleaseDuePoints(*testing.T, *pgxpool.Pool, *Engine, string) []string { return nil }

// heldReleaseObligations says main holds no obligation: it has no workflow core.
func heldReleaseObligations(*testing.T, *pgxpool.Pool, string, string) string {
	return "none: main has no workflow core"
}
