package supervise

import "time"

// Reach is stored independently of machine writes because observations can change between
// those writes. It follows a registered session across launches and daemon restarts.
type Reach struct {
	Session          string    `json:"session,omitempty"`
	FirstReady       time.Time `json:"firstReady,omitzero"`
	Since            time.Time `json:"since,omitzero"`
	LastSeen         time.Time `json:"lastSeen,omitzero"`
	RefusedAt        time.Time `json:"refusedAt,omitzero"`
	SuspensionHeldAt time.Time `json:"suspensionHeldAt,omitzero"`
	Relaunched       bool      `json:"relaunched,omitempty"`
	RelaunchedAt     time.Time `json:"relaunchedAt,omitzero"`
}

func (r Reach) Unreachable() bool { return !r.Since.IsZero() }

// EndEpisode retains the session's count origin and the last committed relaunch, so a
// registration ends the mark without granting another relaunch allowance.
func (r Reach) EndEpisode() Reach {
	return Reach{Session: r.Session, FirstReady: r.FirstReady, RelaunchedAt: r.RelaunchedAt}
}
