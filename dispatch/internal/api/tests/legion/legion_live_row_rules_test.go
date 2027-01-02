//go:build testhooks

package legion_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/legion"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
)

// TestTheLegionViewsAreReadUnderTheRowRules has a limited member read the live board of their project and the live Legion part of two
// of its issues. The row rules then hide one row of each table that these views read, in the role of requests alone, so the server's
// own checks still find it. A second limited member, who sees as much, gets none of what those rows hold. Once the rows of the project
// and of its Legion settings are hidden too, a third is told that there is no such project, and that an issue's project has no daemon.
func TestTheLegionViewsAreReadUnderTheRowRules(t *testing.T) {
	t.Parallel()
	world := newBlockedAcrossProjects(t)
	database := world.rig.Database
	p0, at := 0, time.Date(2026, 12, 20, 9, 1, 0, 0, time.UTC)
	untitled := apitest.SeedLegionIssue(t, database, "SEEN", 2, "Loses its title", "b", nil, "")
	absent := apitest.SeedLegionIssue(t, database, "SEEN", 3, "Loses its card", "c", nil, "")
	holder := apitest.SeedLegionIssue(t, database, "SEEN", 4, "Holds a slot", "d", &p0, "")
	asking := apitest.SeedLegionIssue(t, database, "SEEN", 5, "Waits for an answer", "e", nil, "")
	approving := apitest.SeedLegionIssue(t, database, "SEEN", 6, "Waits for an approval", "f", nil, "")
	ask := apitest.CreateSessionAsk(t, world.rig.Handler, asking, "Which of the two?")
	document := testserver.CreateProjectDocument(t, world.rig.Handler, "SEEN", "seen.md", "Seen").ID
	for _, issue := range []string{untitled, absent, holder} {
		apitest.SeedLegionObservation(t, database, "SEEN", issue, legion.FieldPhase, `"implementing"`, at)
	}
	for issue, wait := range map[string]string{
		asking: fmt.Sprintf(`{"kind":"ask","ask":%q}`, ask), approving: fmt.Sprintf(`{"kind":"gate","artifactId":%q,"gateVersion":1}`, document),
	} {
		apitest.SeedLegionObservation(t, database, "SEEN", issue, legion.FieldPhase, `"implementing"`, at.Add(-time.Minute))
		apitest.SeedLegionObservation(t, database, "SEEN", issue, legion.FieldPhase, `"awaiting_person"`, at)
		apitest.SeedLegionObservation(t, database, "SEEN", issue, legion.FieldWaitingOn, wait, at)
	}
	apitest.SeedLegionObservation(t, database, "SEEN", legion.AdmissionKey, legion.FieldAdmission, fmt.Sprintf(`{"cap":3,"p0Holders":1,"active":[%q]}`, holder), at)
	apitest.SeedLegionRead(t, database, "SEEN", at, "")
	const second, third = "limited-too@example.com", "limited-three@example.com"
	for _, login := range []string{second, third} {
		testserver.SeedMember(t, database, world.rig.Deps, login, "restricted", "SEEN")
	}

	require := func(login, title string, implementing []string, shown bool, p0Holders int) {
		t.Helper()
		var board core.LegionBoardResponseForTest
		body := world.liveBoard(t, login)
		if err := json.Unmarshal(body, &board); err != nil {
			t.Fatalf("the board of %s: %v: %s", login, err, body)
		}
		if got := testserver.LegionCard(t, board, untitled).Title; got != title {
			t.Errorf("the board of %s gives %s the title %q, want %q", login, untitled, got, title)
		}
		if board.Header.P0Holders == nil || *board.Header.P0Holders != p0Holders {
			t.Errorf("the board of %s does not count %d P0 issues in a slot: %s", login, p0Holders, body)
		}
		var cards []string
		for _, column := range board.Columns {
			if column.ID == legion.ColumnImplementing {
				for _, card := range column.Cards {
					cards = append(cards, card.Key)
				}
			}
		}
		if !slices.Equal(cards, implementing) {
			t.Errorf("the board of %s has the cards %q in work, want %q: a card whose rank a rule hides comes last", login, cards, implementing)
		}
		values := map[string]bool{"the read of the daemon on the board": board.Header.ReadAt != nil}
		for _, issue := range []string{asking, approving} {
			values["the wait of "+issue+" on the board"] = testserver.LegionCard(t, board, issue).WaitingOn != nil
			part := apitest.DecodeLegionIssue(t, world.live(t, login, legionIssueSubscription(issue)))
			if part.State == nil {
				t.Fatalf("the Legion part of %s gives %s no state", issue, login)
			}
			values["the wait of "+issue+" in its part"] = string(part.State.WaitingOn) != "null"
			values["the phase before this one of "+issue] = part.State.PhaseStartSeen
			values["the read of the daemon in the part of "+issue] = part.Read != nil
		}
		for what, got := range values {
			if got != shown {
				t.Errorf("%s is shown to %s as %t, want %t", what, login, got, shown)
			}
		}
	}
	require("limited@example.com", "Loses its title", []string{untitled, absent, holder}, true, 1)
	for table, rows := range map[string]string{
		"issues":              `key = '` + untitled + `'`,
		"legion_current":      `issue_key = '` + absent + `'`,
		"legion_observations": `value = '"implementing"'::jsonb`,
		"legion_reads":        `project = 'SEEN'`,
		"issue_resolved":      `issue_key = '` + holder + `'`,
		"asks":                `id = '` + ask + `'`,
		"artifacts":           `id = '` + document + `'`,
	} {
		storetest.HideFromRequests(t, database, table, rows)
	}
	require(second, "", []string{holder, untitled}, false, 0)
	world.subscribe(t, second, legionIssueSubscription(untitled)).Refusal(t, legionIssueSub, "NOT_FOUND")

	storetest.HideFromRequests(t, database, "projects", `key = 'SEEN'`)
	storetest.HideFromRequests(t, database, "legion_settings", `project = 'SEEN'`)
	world.subscribe(t, third, testserver.LegionView("SEEN")).Refusal(t, legionIssueSub, "PROJECT_NOT_FOUND")
	if part := apitest.DecodeLegionIssue(t, world.live(t, third, legionIssueSubscription(asking))); part.Configured || part.State != nil {
		t.Errorf("the Legion part of %s tells %s of a daemon that a rule hides: %+v", asking, third, part)
	}
}
