package api

import (
	"time"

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

// LegacyP0BoundLiveViewOf maps the store's historical P0-bound value for an older reader.
// No stored set means no live value; this view never controls admission.
func LegacyP0BoundLiveViewOf(live store.LegacyP0BoundLive, found bool) *P0BoundLiveView {
	if !found {
		return nil
	}
	return &P0BoundLiveView{Bound: live.Bound, SetBy: pauseActorViewOf(live.By),
		SetAt: live.At, Reason: live.Reason}
}
