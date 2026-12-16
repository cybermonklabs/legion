package api

import (
	"maps"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// The test rows of the backlog-pause entry (contract_20261214094821_backlog-pause.go). The entry
// adds no route and no answer, only each issue's `backlog`, which the populated state golden does
// not carry. So the entry adds one state body that carries the key in each of its shapes (states):
// a pause whose save has still to succeed, one whose last save failed and one saved. It writes the
// key on one issue of narrowingState (carry), so its band finds something to take there and
// writes its own line.
func init() {
	registerEntryTestRows(entryTestRows{
		entry:  backlogPauseContract,
		states: backlogPauseStates,
		carry:  withBacklog,
	})
}

// backlogPausedAt is the move to backlog of every pause of these rows, and backlogSavedAt the
// save of the saved one.
var (
	backlogPausedAt = time.Date(2026, 12, 14, 9, 48, 21, 0, time.UTC)
	backlogSavedAt  = time.Date(2026, 12, 14, 9, 49, 2, 0, time.UTC)
)

func backlogPauseStates(t *testing.T) []State {
	t.Helper()
	saved := backlogSavedAt
	pauses := map[string]*BacklogView{
		"PAUSE-1": {PausedAt: backlogPausedAt},
		"PAUSE-2": {PausedAt: backlogPausedAt, SaveFailure: "push refused by origin"},
		"PAUSE-3": {PausedAt: backlogPausedAt, SavedAt: &saved},
	}
	issues := make(map[string]Issue, len(pauses))
	for key, pause := range pauses {
		issues[key] = Issue{
			Key: key, Generation: 1, Phase: phase.Implementing, Status: "backlog", Tree: key,
			Repo: "acme/widgets", DefaultBranch: "main", Workers: map[claim.Role]PhaseView{}, Backlog: pause,
		}
	}
	return []State{{
		Daemon: DaemonInfo{
			Project:       "pause",
			SchemaVersion: 1,
			Boots:         1,
			FirstBootAt:   time.Date(2026, 12, 10, 14, 3, 27, 0, time.UTC),
			StartedAt:     time.Date(2026, 12, 14, 9, 15, 2, 0, time.UTC),
		},
		Admission: Admission{Cap: 1},
		Issues:    issues,
		Settings:  SettingsOf(minimalSettingsConfig(t)),
	}}
}

// withBacklog is state with LEGION-207 paused for backlog and saved, written on a copy of its
// issues, so the state it was given is left as it was.
func withBacklog(state State) State {
	issues := maps.Clone(state.Issues)
	issue := issues["LEGION-207"]
	saved := backlogSavedAt
	issue.Backlog = &BacklogView{PausedAt: backlogPausedAt, SavedAt: &saved}
	issues["LEGION-207"] = issue
	state.Issues = issues
	return state
}
