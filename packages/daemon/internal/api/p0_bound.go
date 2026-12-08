package api

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/store"
)

// The P0 bound is retired (retiredP0BoundContract): no priority level starts a run outside the
// admission ceiling or under a limit of its own, the four routes that set and cleared the bound
// are no routes of this daemon, and the state serves no bound to a caller at or above that entry.
// What stays is the shape older readers read: the answer the controller's two routes gave
// (AnswerP0Bound, whose record contracts below the retiring entry still hold) and the state's
// `admission.p0Bound`, which a caller below the retiring entry is served as a stand-in
// (withRetiredP0Bound).

// P0BoundView is the P0 bound as a reader below retiredP0BoundContract reads it, in the state's
// `admission.p0Bound` and in the answer the retired routes gave: `bound`, the bound in force, or
// null for none; `configured`, legion.yaml's bound, null for none; and `live`, a value set while
// the daemon ran that stood, absent where none stood.
type P0BoundView struct {
	Bound      *int             `json:"bound"`
	Configured *int             `json:"configured"`
	Live       *P0BoundLiveView `json:"live,omitempty"`
}

// P0BoundLiveView is a P0 bound set while the daemon ran, as a reader below
// retiredP0BoundContract reads it: `bound`, the number it set, or null where it set none; `setBy`,
// who set it, a pause's actor view; `setAt`, when; and `reason`, why.
type P0BoundLiveView struct {
	Bound  *int           `json:"bound"`
	SetBy  PauseActorView `json:"setBy"`
	SetAt  time.Time      `json:"setAt"`
	Reason string         `json:"reason"`
}

// LegacyP0BoundLiveTx is, through tx, the live value the project's newest stored change of the
// retired P0 bound left standing, as a daemon below retiredP0BoundContract read it: a set to a
// number or to none stands, with who made it, when and why; a clear stands for nothing, and neither
// does a project that made no change, so both answer nil. project is the Dispatch key. It reads
// `project_p0_bound_changes`, which nothing writes any more, and writes nothing: the state serves
// what it answers to a caller below that entry alone (withRetiredP0Bound), never as a bound in
// force.
func LegacyP0BoundLiveTx(ctx context.Context, tx pgx.Tx, project string) (*P0BoundLiveView, error) {
	var mode, kind, session, reason string
	var bound *int
	var at time.Time
	err := tx.QueryRow(ctx, `select mode, bound, by_kind, by_session, reason, changed_at from project_p0_bound_changes
		where project = $1 order by id desc limit 1`, project).Scan(&mode, &bound, &kind, &session, &reason, &at)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the newest stored change of the retired P0 bound of %s: %w", project, err)
	}
	if mode != "bound" && mode != "unbounded" {
		return nil, nil
	}
	live := &P0BoundLiveView{SetBy: pauseActorViewOf(store.PauseActor{Kind: store.PauseActorKind(kind), Session: session}),
		SetAt: at.UTC(), Reason: reason}
	if mode == "bound" {
		live.Bound = bound
	}
	return live, nil
}
