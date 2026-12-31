package api

import (
	"bytes"
	"encoding/json"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

func init() {
	registerEntryTestRows(entryTestRows{
		entry: releaseBootStartUnknownContract,
		states: func(*testing.T) []State {
			release := goldenProjectRelease()
			release.Result.Claims = []ReleasedClaim{{Token: "legion-values-values-3-architect", Issue: "VALUES-3",
				Role: claim.RoleArchitect, Session: "ses_values_architect", Ended: ReleasedClaimStopped, BootStartUnknown: true,
				Detail: "VALUES-3 waits for an admission slot, and admission decides when the task roster starts its task"}}
			return []State{{ProjectRelease: &release}}
		},
	})
}

func TestReleaseBootStartUnknownStateContractBoundary(t *testing.T) {
	t.Parallel()
	state := carriedState(t)
	if state.ProjectRelease == nil || !slices.ContainsFunc(state.ProjectRelease.Result.Claims, func(line ReleasedClaim) bool {
		return line.BootStartUnknown
	}) {
		t.Fatalf("the carried state holds no released claim whose next boot start is not known; this proves nothing: %+v", state.ProjectRelease)
	}
	whole, err := json.Marshal(state.ProjectRelease)
	if err != nil {
		t.Fatal(err)
	}
	older, moved := withoutBootStartUnknown(state)
	if !moved {
		t.Fatal("the band moved nothing in a state that carries bootStartUnknown")
	}
	narrowed, err := json.Marshal(older.ProjectRelease)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(narrowed, []byte(`"bootStartUnknown"`)) {
		t.Fatalf("the band left bootStartUnknown in %s", narrowed)
	}
	at := entryNumber(releaseBootStartUnknownContract)
	for _, tc := range []struct {
		name   string
		stated int
	}{
		{"at the project release", entryNumber(projectReleaseContract)},
		{"just below the entry", at - 1},
		{"at the entry", at},
		{"current caller with no header or pod", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, lines := stateNarrowedStating(t, state, "192.0.2.1:41000", nil, tc.stated)
			contract := tc.stated
			if contract == 0 {
				contract = DaemonAPIVersion()
			}
			below := contract < at
			want := whole
			if below {
				want = narrowed
			}
			if served := keysOf(t, body)["projectRelease"]; !bytes.Equal(served, want) {
				t.Errorf("caller at %d was served projectRelease %s, want %s", contract, served, want)
			}
			said := slices.ContainsFunc(lines, func(line narrowingLine) bool {
				return line.Dropped == "projectRelease.result.claims.*.bootStartUnknown"
			})
			if said != below {
				t.Errorf("caller at %d was written a line dropping bootStartUnknown = %v, want %v: %+v", contract, said, below, lines)
			}
			wantNarrowings(t, lines, contract, narrowingsExpected(state, contract))
		})
	}
}
