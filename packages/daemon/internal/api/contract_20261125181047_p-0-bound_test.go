package api

import (
	"testing"
	"time"
)

// The P0 start's rows of this package's test tables (entryTestRows): the fixture of the answer the
// controller's two P0 bound routes gave, AnswerP0Bound, which the records of the contracts below
// retiredP0BoundContract still hold. The routes themselves are retiredP0BoundContract's removed
// routes, so their request bodies are no row of pluginRequests any more: the committed fixture of
// this entry keeps what they were. The entry adds no state body (states) and carries nothing into
// narrowingState (carry): the keys it added to the state are written back for the callers below
// the retiring entry by that entry's stand-in (withRetiredP0Bound), and narrowingState is built on
// the populated state, so both of this entry's bands find their keys there and write their lines.
func init() {
	registerEntryTestRows(entryTestRows{
		entry:   p0BoundContract,
		answers: p0BoundAnswerFixtures,
	})
}

// p0BoundAnswerFixtures is the fixture of AnswerP0Bound: a set of the P0 bound by the controller,
// with the bound in force, legion.yaml's and the live value with who set it, when and why, every
// key the answer can carry. A clear answers no live value, and a set of none a null bound.
func p0BoundAnswerFixtures(t *testing.T) map[AnswerID]answerFixture {
	t.Helper()
	return map[AnswerID]answerFixture{
		AnswerP0Bound: {roots: typesOf(P0BoundView{}), bodies: []any{P0BoundView{Bound: new(2), Configured: new(4),
			Live: &P0BoundLiveView{Bound: new(2), SetBy: PauseActorView{Kind: "controller", Session: "ses_controller"},
				SetAt: time.Date(2026, 11, 24, 6, 0, 0, 0, time.UTC), Reason: "the P0 issues outran the gateway"}}}},
	}
}
