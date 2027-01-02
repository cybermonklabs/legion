//go:build testhooks

// legion_board_tree_test.go holds the tests of the board's tree walk, of the Legion phase work that
// walk climbs through, and of the Delivery feed a failed Legion read leaves running.
package legion_test

import (
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/api"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/events"
	"github.com/cybermonklabs/legion/dispatch/internal/legion"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/internal/testkit/testcleanup"
)

// TestAnIssueThatLeftTheDaemonsStateStaysTheTopOfItsTree: the daemon reports an issue that is in
// its state or that Dispatch observed a phase of. The top issue was observed `planning` and then
// left the daemon's state, which writes its phase `null`; its child is still `implementing`, and
// neither carries a worker event or a handoff. The top issue carries no card, and the board puts
// the child in its tree rather than making the child a root of its own.
func TestAnIssueThatLeftTheDaemonsStateStaysTheTopOfItsTree(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.SeedLegionProjects(t, handler, "INFRA")
	apitest.NameLegionDaemon(t, handler, "INFRA", "http://legion-infra.invalid:13370")
	now := time.Now().UTC()
	hour := func(hours int) time.Time { return now.Add(time.Duration(hours-4) * time.Hour) }
	apitest.SeedLegionIssue(t, database, "INFRA", 6, "The top issue", "a", nil, "")
	apitest.SeedLegionIssue(t, database, "INFRA", 7, "Its child", "b", nil, "INFRA-6")
	apitest.SeedLegionObservation(t, database, "INFRA", "INFRA-6", legion.FieldPhase, `"planning"`, hour(1))
	apitest.SeedLegionObservation(t, database, "INFRA", "INFRA-6", legion.FieldPhase, `null`, hour(3))
	apitest.SeedLegionObservation(t, database, "INFRA", "INFRA-7", legion.FieldPhase, `"implementing"`, hour(1))
	apitest.SeedLegionRead(t, database, "INFRA", hour(3), "")

	board := testserver.LegionBoardOf(t, handler, "INFRA")
	for _, column := range board.Columns {
		for _, card := range column.Cards {
			if card.Key == "INFRA-6" {
				t.Errorf("the board holds INFRA-6 in the %s column, want no card: the newest read does not carry it", column.ID)
			}
		}
	}
	if tree := testserver.LegionCard(t, board, "INFRA-7").Tree; tree != "INFRA-6" {
		t.Errorf("the board puts INFRA-7 in tree %q, want INFRA-6: Dispatch observed a phase of its parent", tree)
	}
}

// TestTheBoardPutsADeepChainInTheTreeOfItsTopLegionIssue: the walk has no depth cap, and it stops
// below the tracking issue the chain hangs under, which carries no Legion work and which the daemon
// never reported.
func TestTheBoardPutsADeepChainInTheTreeOfItsTopLegionIssue(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.SeedLegionProjects(t, handler, "INFRA")
	apitest.NameLegionDaemon(t, handler, "INFRA", "http://legion-infra.invalid:13370")
	now := time.Now().UTC()
	tracking := apitest.SeedLegionIssue(t, database, "INFRA", 900, "The tracking issue", "a", nil, "")
	parent := tracking
	for number := 901; number <= 940; number++ {
		key := apitest.SeedLegionIssue(t, database, "INFRA", number, "A deep issue", fmt.Sprintf("b%02d", number-900), nil, parent)
		apitest.SeedLegionObservation(t, database, "INFRA", key, legion.FieldPhase, `"implementing"`, now.Add(-time.Hour))
		apitest.SeedLegionObservation(t, database, "INFRA", key, legion.ClaimFieldPrefix+"implementer", `"working"`, now.Add(-time.Hour))
		parent = key
	}
	apitest.SeedLegionRead(t, database, "INFRA", now.Add(-time.Minute), "")

	board := testserver.LegionBoardOf(t, handler, "INFRA")
	var named []string
	for _, column := range board.Columns {
		for _, card := range column.Cards {
			named = append(named, card.Key)
			if card.Tree != "INFRA-901" {
				t.Errorf("the board puts %s in tree %q, want INFRA-901, the top of the chain under the tracking issue", card.Key, card.Tree)
			}
		}
	}
	slices.Sort(named)
	want := []string{
		"INFRA-901", "INFRA-902", "INFRA-903", "INFRA-904", "INFRA-905", "INFRA-906", "INFRA-907", "INFRA-908",
		"INFRA-909", "INFRA-910", "INFRA-911", "INFRA-912", "INFRA-913", "INFRA-914", "INFRA-915", "INFRA-916",
		"INFRA-917", "INFRA-918", "INFRA-919", "INFRA-920", "INFRA-921", "INFRA-922", "INFRA-923", "INFRA-924",
		"INFRA-925", "INFRA-926", "INFRA-927", "INFRA-928", "INFRA-929", "INFRA-930", "INFRA-931", "INFRA-932",
		"INFRA-933", "INFRA-934", "INFRA-935", "INFRA-936", "INFRA-937", "INFRA-938", "INFRA-939", "INFRA-940",
	}
	if !slices.Equal(named, want) {
		t.Errorf("the board's cards are %v, want the 40 issues the daemon reports, %v", named, want)
	}
}

func seedLegionHandoff(t *testing.T, database *store.Store, issue, phase string, at time.Time) {
	t.Helper()
	apitest.LegionExec(t, database, `insert into handoffs (issue_key, phase, version, body, author, created_at)
		values ($1, $2, 1, '{}', '{"kind":"session","id":"s-handoff"}'::jsonb, $3)`, issue, phase, at)
}

// TestTheBoardClimbsThroughAnIssueWithOnlyPhaseWork: an issue is Legion's where the daemon
// reports it or it carries Legion phase work, so a chain climbs through an issue the daemon
// never reported that carries a handoff, and through one that carries an event of a session
// titled `Legion <role> · <its key>`. Such an issue is an input to the walk and nothing else: it
// gets no card.
func TestTheBoardClimbsThroughAnIssueWithOnlyPhaseWork(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.SeedLegionProjects(t, handler, "INFRA")
	apitest.NameLegionDaemon(t, handler, "INFRA", "http://legion-infra.invalid:13370")
	now := time.Now().UTC()
	hourAgo := now.Add(-time.Hour)
	for _, chain := range []struct{ ancestor, middle, card, closed int }{{800, 801, 802, 803}, {810, 811, 812, 813}} {
		for _, issue := range []struct {
			number int
			parent string
		}{
			{chain.ancestor, ""},
			{chain.middle, fmt.Sprintf("INFRA-%d", chain.ancestor)},
			{chain.card, fmt.Sprintf("INFRA-%d", chain.middle)},
			{chain.closed, fmt.Sprintf("INFRA-%d", chain.card)},
		} {
			key := apitest.SeedLegionIssue(t, database, "INFRA", issue.number, fmt.Sprintf("Issue %d", issue.number),
				fmt.Sprintf("b%03d", issue.number), nil, issue.parent)
			if issue.number == chain.ancestor || issue.number == chain.card {
				apitest.SeedLegionObservation(t, database, "INFRA", key, legion.FieldPhase, `"implementing"`, hourAgo)
			}
		}
		closeLegionIssue(t, database, fmt.Sprintf("INFRA-%d", chain.closed), hourAgo)
	}
	seedLegionHandoff(t, database, "INFRA-801", "implement", hourAgo)
	seedLegionRoleEvent(t, database, "INFRA-811", "s-811", "tester", "INFRA-811", hourAgo)
	apitest.SeedLegionRead(t, database, "INFRA", now.Add(-time.Minute), "")

	board := testserver.LegionBoardOf(t, handler, "INFRA")
	cards := map[string]core.LegionBoardCardForTest{}
	for _, column := range board.Columns {
		for _, card := range column.Cards {
			cards[card.Key] = card
		}
	}
	named := slices.Sorted(maps.Keys(cards))
	want := []string{"INFRA-800", "INFRA-802", "INFRA-810", "INFRA-812"}
	if !slices.Equal(named, want) {
		t.Fatalf("the board's cards are %v, want the four issues the daemon reports, %v", named, want)
	}
	for _, chain := range [][2]string{{"INFRA-802", "INFRA-800"}, {"INFRA-812", "INFRA-810"}} {
		card, root := chain[0], chain[1]
		if tree := cards[card].Tree; tree != root {
			t.Errorf("the board puts %s in tree %q, want %q, its ancestor above an issue with only phase work", card, tree, root)
		}
	}
	for _, ancestor := range []string{"INFRA-800", "INFRA-810"} {
		if tree := cards[ancestor].Tree; tree != ancestor {
			t.Errorf("the board puts %s in tree %q, want itself", ancestor, tree)
		}
	}
}

// TestTheBoardStopsBelowAnIssueThatIsNoLegionIssue: the walk stops below the first issue above it
// that is neither reported by the daemon nor carrying Legion phase work, rather than passing over
// it to the Legion issue above. One chain, bottom to top: a closed issue; a bottom the daemon
// reports; a middle in neither half of the rule, which an event of a session titled for another
// issue does not put in either; and a top the daemon reports. The bottom is its own root, and the
// top roots nothing below the gap.
func TestTheBoardStopsBelowAnIssueThatIsNoLegionIssue(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.SeedLegionProjects(t, handler, "INFRA")
	apitest.NameLegionDaemon(t, handler, "INFRA", "http://legion-infra.invalid:13370")
	now := time.Now().UTC()
	hourAgo := now.Add(-time.Hour)
	for _, issue := range []struct {
		number   int
		title    string
		rank     string
		parent   string
		reported bool
	}{
		{840, "The top, which the daemon reports", "a", "", true},
		{841, "The tracking issue in neither half of the rule", "b", "INFRA-840", false},
		{842, "The bottom, which the daemon reports", "c", "INFRA-841", true},
		{843, "Its closed child", "d", "INFRA-842", false},
	} {
		key := apitest.SeedLegionIssue(t, database, "INFRA", issue.number, issue.title, issue.rank, nil, issue.parent)
		if issue.reported {
			apitest.SeedLegionObservation(t, database, "INFRA", key, legion.FieldPhase, `"implementing"`, hourAgo)
		}
	}
	seedLegionRoleEvent(t, database, "INFRA-841", "s-842", "implementer", "INFRA-842", hourAgo)
	closeLegionIssue(t, database, "INFRA-843", hourAgo)
	apitest.SeedLegionRead(t, database, "INFRA", now.Add(-time.Minute), "")

	board := testserver.LegionBoardOf(t, handler, "INFRA")
	cards := map[string]core.LegionBoardCardForTest{}
	for _, column := range board.Columns {
		for _, card := range column.Cards {
			cards[card.Key] = card
		}
	}
	named := slices.Sorted(maps.Keys(cards))
	if want := []string{"INFRA-840", "INFRA-842"}; !slices.Equal(named, want) {
		t.Errorf("the board's cards are %v, want the two issues the daemon reports, %v", named, want)
	}
	if tree := cards["INFRA-842"].Tree; tree != "INFRA-842" {
		t.Errorf("the board puts INFRA-842 in tree %q, want INFRA-842: the issue above it is no Legion issue", tree)
	}
	if tree := cards["INFRA-840"].Tree; tree != "INFRA-840" {
		t.Errorf("the board puts INFRA-840 in tree %q, want itself", tree)
	}
	for key, card := range cards {
		if key != "INFRA-840" && card.Tree == "INFRA-840" {
			t.Errorf("the board roots %s at INFRA-840, which is above an issue that is no Legion issue", key)
		}
	}
}

// TestAnUnstartedChildIsCountedOnTheNearestCardAndNeverLosesItsOwn: a card an issue would carry
// is never lost to the widened walk, and the count of an unstarted child lands on a card someone
// can read. The chain here hangs under an issue that carries only Legion phase work, so the walk
// climbs through it and no card stands at the tree's root: the admitted issue below it keeps its
// own card, and the unstarted child below that is counted on it rather than on the root the
// board shows nothing of.
func TestAnUnstartedChildIsCountedOnTheNearestCardAndNeverLosesItsOwn(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.SeedLegionProjects(t, handler, "INFRA")
	apitest.NameLegionDaemon(t, handler, "INFRA", "http://legion-infra.invalid:13370")
	now := time.Now().UTC()
	hourAgo := now.Add(-time.Hour)
	apitest.SeedLegionIssue(t, database, "INFRA", 820, "The issue with only phase work", "a", nil, "")
	seedLegionHandoff(t, database, "INFRA-820", "plan", hourAgo)
	for _, issue := range []struct {
		number int
		title  string
		rank   string
		parent string
	}{
		{821, "The admitted issue", "b", "INFRA-820"},
		{822, "Its unstarted child", "c", "INFRA-821"},
	} {
		key := apitest.SeedLegionIssue(t, database, "INFRA", issue.number, issue.title, issue.rank, nil, issue.parent)
		apitest.SeedLegionObservation(t, database, "INFRA", key, legion.FieldPhase, `"admitted"`, hourAgo)
	}
	apitest.SeedLegionRead(t, database, "INFRA", now.Add(-time.Minute), "")

	board := testserver.LegionBoardOf(t, handler, "INFRA")
	cards := map[string]core.LegionBoardCardForTest{}
	columns := map[string]string{}
	for _, column := range board.Columns {
		for _, card := range column.Cards {
			cards[card.Key] = card
			columns[card.Key] = column.ID
		}
	}
	named := slices.Sorted(maps.Keys(cards))
	if want := []string{"INFRA-821"}; !slices.Equal(named, want) {
		t.Fatalf("the board's cards are %v, want %v: the admitted issue keeps the card it carried", named, want)
	}
	if column := columns["INFRA-821"]; column != legion.ColumnQueue {
		t.Errorf("INFRA-821 is in the %q column, want %q: it is waiting for a slot", column, legion.ColumnQueue)
	}
	if children := cards["INFRA-821"].Children; children != 1 {
		t.Errorf("INFRA-821 counts %d unstarted children, want the one below it: a count on a root the board shows no card of is a count nobody reads", children)
	}
	if tree := cards["INFRA-821"].Tree; tree != "INFRA-820" {
		t.Errorf("INFRA-821 is in tree %q, want INFRA-820, the issue with phase work above it", tree)
	}
}

// TestTheBoardClimbsThroughPhaseWorkWhereNothingClosed: a chain in which nothing has closed climbs
// through an issue whose only Legion work is a handoff and a role session's event, and the card
// issue stands in its ancestor's tree.
func TestTheBoardClimbsThroughPhaseWorkWhereNothingClosed(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.SeedLegionProjects(t, handler, "INFRA")
	apitest.NameLegionDaemon(t, handler, "INFRA", "http://legion-infra.invalid:13370")
	now := time.Now().UTC()
	hourAgo := now.Add(-time.Hour)
	for _, issue := range []struct {
		number   int
		title    string
		rank     string
		parent   string
		reported bool
	}{
		{830, "The reported ancestor", "a", "", true},
		{831, "The issue with only phase work", "b", "INFRA-830", false},
		{832, "The card issue", "c", "INFRA-831", true},
	} {
		key := apitest.SeedLegionIssue(t, database, "INFRA", issue.number, issue.title, issue.rank, nil, issue.parent)
		if issue.reported {
			apitest.SeedLegionObservation(t, database, "INFRA", key, legion.FieldPhase, `"implementing"`, hourAgo)
		}
	}
	seedLegionHandoff(t, database, "INFRA-831", "implement", hourAgo)
	seedLegionRoleEvent(t, database, "INFRA-831", "s-831", "reviewer", "INFRA-831", hourAgo)
	apitest.SeedLegionRead(t, database, "INFRA", now.Add(-time.Minute), "")

	board := testserver.LegionBoardOf(t, handler, "INFRA")
	var named []string
	for _, column := range board.Columns {
		for _, card := range column.Cards {
			named = append(named, card.Key)
		}
	}
	slices.Sort(named)
	if want := []string{"INFRA-830", "INFRA-832"}; !slices.Equal(named, want) {
		t.Errorf("the board's cards are %v, want the two issues the daemon reports, %v", named, want)
	}
	if tree := testserver.LegionCard(t, board, "INFRA-832").Tree; tree != "INFRA-830" {
		t.Errorf("the board puts INFRA-832 in tree %q, want INFRA-830, above the issue with only phase work", tree)
	}
	if tree := testserver.LegionCard(t, board, "INFRA-830").Tree; tree != "INFRA-830" {
		t.Errorf("the board puts INFRA-830 in tree %q, want itself", tree)
	}
}

// TestTheBoardReadsPhaseWorkUnderASessionsNewestTitle: the issues that carry Legion phase work
// (legion.PhaseWorkOf) take each session's newest title (delivery.ResolveSessionTitles). A session
// renamed after it wrote is where a rule built from each event's own title answers differently: it
// keeps the issue the session wrote on under the title it wrote under, while the newest title no
// longer names it at all. The board reads the phase work of that issue alone, and the rename is an
// event written on another issue, so its read must still take the session's title from everything
// the session wrote.
func TestTheBoardReadsPhaseWorkUnderASessionsNewestTitle(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.SeedLegionProjects(t, handler, "INFRA")
	apitest.NameLegionDaemon(t, handler, "INFRA", "http://legion-infra.invalid:13370")
	now := time.Now().UTC()
	hourAgo := now.Add(-time.Hour)
	for _, issue := range []struct {
		number   int
		title    string
		rank     string
		parent   string
		reported bool
	}{
		{860, "The top, which the daemon reports", "a", "", true},
		{861, "The tracking issue the renamed session wrote on", "b", "INFRA-860", false},
		{862, "The bottom, which the daemon reports", "c", "INFRA-861", true},
		{863, "Its closed child", "d", "INFRA-862", false},
	} {
		key := apitest.SeedLegionIssue(t, database, "INFRA", issue.number, issue.title, issue.rank, nil, issue.parent)
		if issue.reported {
			apitest.SeedLegionObservation(t, database, "INFRA", key, legion.FieldPhase, `"implementing"`, hourAgo)
		}
	}
	closeLegionIssue(t, database, "INFRA-863", hourAgo)
	apitest.SeedLegionRead(t, database, "INFRA", now.Add(-time.Minute), "")

	seedLegionRoleEvent(t, database, "INFRA-861", "s-860", "implementer", "INFRA-861", hourAgo)
	seedLegionRoleEvent(t, database, "INFRA-862", "s-860", "implementer", "INFRA-862", now.Add(-30*time.Minute))

	if tree := testserver.LegionCard(t, testserver.LegionBoardOf(t, handler, "INFRA"), "INFRA-862").Tree; tree != "INFRA-862" {
		t.Errorf("the board puts INFRA-862 in tree %q, want INFRA-862: no session titled for INFRA-861 wrote on it", tree)
	}
}

// TestATitlelessEventOfARoleSessionGivesItsIssuePhaseWork: the phase-work rule reads an event that
// carried no title of its own under the session's newest title all the same (legion/phase_work.go),
// so such an event can be the first that gives its issue phase work: a write with no title takes
// no name away, and the Dispatch CLI sends one whenever the session's title is unset
// (envoy-client's dispatch-cli.ts). The board reads the phase work of the issue the event is
// written on alone, and the session's title is on an event of another issue, so its read must
// take that title from everything the session wrote.
func TestATitlelessEventOfARoleSessionGivesItsIssuePhaseWork(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.SeedLegionProjects(t, handler, "INFRA")
	apitest.NameLegionDaemon(t, handler, "INFRA", "http://legion-infra.invalid:13370")
	now := time.Now().UTC()
	top := apitest.SeedLegionIssue(t, database, "INFRA", 990, "The top, which the daemon reports", "a", nil, "")
	middle := apitest.SeedLegionIssue(t, database, "INFRA", 991, "The tracking issue in neither half of the rule", "b", nil, top)
	bottom := apitest.SeedLegionIssue(t, database, "INFRA", 992, "The bottom, which the daemon reports", "c", nil, middle)
	for _, key := range []string{top, bottom} {
		apitest.SeedLegionObservation(t, database, "INFRA", key, legion.FieldPhase, `"implementing"`, now.Add(-time.Hour))
	}
	apitest.SeedLegionRead(t, database, "INFRA", now.Add(-time.Hour), "")

	seedLegionRoleEvent(t, database, bottom, "s-990", "implementer", middle, now.Add(-45*time.Minute))
	if tree := testserver.LegionCard(t, testserver.LegionBoardOf(t, handler, "INFRA"), bottom).Tree; tree != bottom {
		t.Fatalf("the board puts %s in tree %q, want itself: the issue above it carries no phase work yet", bottom, tree)
	}

	seedSessionEvent(t, database, middle, "s-990", "", now.Add(-30*time.Minute))
	if tree := testserver.LegionCard(t, testserver.LegionBoardOf(t, handler, "INFRA"), bottom).Tree; tree != top {
		t.Errorf("after the title-less event the board puts %s in tree %q, want %s: the event gave %s phase work", bottom, tree, top, middle)
	}
}

// TestAFailedBoardReadLeavesTheHubHearingEvents: the board's reads, its phase-work read among them
// (legionBoardPopulation.readPhaseWork), are the board's own, and a read that fails is that view's
// failure alone: the live hub retries the view (recompute), and the hub's own reading of the event
// log, which every view hears (readEvents), never waits on it. Here the phase-work read cannot
// succeed — the test's own database has its handoffs table renamed away — while a board is open. The
// board's read fails, and the hub must still hear every event the test writes.
//
// So the hub makes no board's read where it starts in the event log (seedEvents): it tries that start
// again until it succeeds, and while a read made there failed no view of any project would be read or
// hear an event.
func TestAFailedBoardReadLeavesTheHubHearingEvents(t *testing.T) {
	t.Parallel()
	rig := testserver.NewHubRig(t, nil)
	apitest.SeedLegionProjects(t, rig.Handler, "INFRA")
	apitest.NameLegionDaemon(t, rig.Handler, "INFRA", "http://legion-infra.invalid:13370")
	now := time.Now().UTC()
	top := apitest.SeedLegionIssue(t, rig.Database, "INFRA", 870, "The top, which the daemon reports", "a", nil, "")
	middle := apitest.SeedLegionIssue(t, rig.Database, "INFRA", 871, "The tracking issue the daemon reports nothing of", "b", nil, top)
	bottom := apitest.SeedLegionIssue(t, rig.Database, "INFRA", 872, "The bottom, which the daemon reports", "c", nil, middle)
	for _, key := range []string{top, bottom} {
		apitest.SeedLegionObservation(t, rig.Database, "INFRA", key, legion.FieldPhase, `"implementing"`, now.Add(-time.Hour))
	}
	apitest.SeedLegionRead(t, rig.Database, "INFRA", now.Add(-time.Minute), "")
	apitest.LegionExec(t, rig.Database, `alter table handoffs rename to handoffs_unreadable`)
	if _, err := api.ServerReadLegionBoardForTest(api.DeliveryHubServerForTest(rig.Hub), t.Context(), rig.Database.Pool, "INFRA", []string{"INFRA"}, now); err == nil {
		t.Fatal("the board's read succeeded with no handoffs table, so nothing here fails a Legion read")
	}

	board := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(board, testserver.SubscribeFrame("board", testserver.LegionView("INFRA")))
	testcleanup.Add(t, func() { rig.Hub.Close(board) })

	seedSessionEvent(t, rig.Database, bottom, "s-870", "A person's own session", now)
	head := apitest.EventHead(t, rig.Database)
	apitest.NotifyChannel(t, rig.Database, events.EventsChannel, "")
	rig.WaitForEventCursor(t, head, "an event written while every read of the board fails")
}
