package api

import (
	"maps"
	"strconv"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func init() {
	registerEntryTestRows(entryTestRows{
		entry:  claimLeftContract,
		states: claimLeftStates,
		carry:  withClaimLeft,
	})
}

var claimLeftAt = time.Date(2026, 11, 27, 18, 4, 5, 0, time.UTC)

func claimLeftStates(t *testing.T) []State {
	t.Helper()
	issues := make(map[string]Issue, len(claimLeftReasons))
	for i, reason := range claimLeftReasons {
		key := "LEFT-" + strconv.Itoa(i+1)
		holder := "session:ses_left_" + strconv.Itoa(i+1)
		if reason.Value == string(record.ClaimLeftUnread) {
			holder = ""
		}
		issues[key] = Issue{
			Key: key, Generation: 1, Phase: phase.Done, Status: "backlog", Tree: key,
			Repo: "acme/widgets", DefaultBranch: "main", Workers: map[claim.Role]PhaseView{},
			ClaimLeft: &ClaimLeftView{Holder: holder, Reason: record.ClaimLeftReason(reason.Value), At: claimLeftAt},
		}
	}
	return []State{{
		Daemon: DaemonInfo{
			Project:       "left",
			SchemaVersion: 1,
			Boots:         1,
			FirstBootAt:   time.Date(2026, 11, 20, 14, 3, 27, 0, time.UTC),
			StartedAt:     time.Date(2026, 11, 27, 9, 15, 2, 0, time.UTC),
		},
		Admission: Admission{Cap: 1},
		Issues:    issues,
		Settings:  SettingsOf(minimalSettingsConfig(t)),
	}}
}

func withClaimLeft(state State) State {
	issues := maps.Clone(state.Issues)
	issue := issues["LEGION-207"]
	issue.ClaimLeft = &ClaimLeftView{Holder: "user:alice", Reason: record.ClaimLeftPerson, At: claimLeftAt}
	issues["LEGION-207"] = issue
	state.Issues = issues
	return state
}
