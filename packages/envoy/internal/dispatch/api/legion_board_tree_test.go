package api

import (
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/legion/metrics"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestAnIssueThatLeftTheDaemonsStateStaysTheTopOfItsTree(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	seedLegionProjects(t, handler, "INFRA")
	nameLegionDaemon(t, handler, "INFRA", "http://legion-infra.internal:13370")
	now := time.Now().UTC()
	hour := func(hours int) time.Time { return now.Add(time.Duration(hours-4) * time.Hour) }
	seedLegionIssue(t, database, "INFRA", 6, "The top issue", "a", nil, "")
	seedLegionIssue(t, database, "INFRA", 7, "Its child", "b", nil, "INFRA-6")
	seedLegionObservation(t, database, "INFRA", "INFRA-6", legion.FieldPhase, `"planning"`, hour(1))
	seedLegionObservation(t, database, "INFRA", "INFRA-6", legion.FieldPhase, `null`, hour(3))
	seedLegionObservation(t, database, "INFRA", "INFRA-7", legion.FieldPhase, `"implementing"`, hour(1))
	seedLegionRead(t, database, "INFRA", hour(3), "")

	board := legionBoardOf(t, handler, "INFRA")
	for _, column := range board.Columns {
		for _, card := range column.Cards {
			if card.Key == "INFRA-6" {
				t.Errorf("the board holds INFRA-6 in the %s column, want no card: the newest read does not carry it", column.ID)
			}
		}
	}
	if tree := legionCard(t, board, "INFRA-7").Tree; tree != "INFRA-6" {
		t.Errorf("the board puts INFRA-7 in tree %q, want INFRA-6: Dispatch observed a phase of its parent", tree)
	}
	population, err := metrics.ReadProject(t.Context(), database.Pool, "INFRA", now)
	if err != nil {
		t.Fatalf("read the metrics population: %v", err)
	}
	if root := population.TreeRoot("INFRA-7"); root != "INFRA-6" {
		t.Errorf("the metrics put INFRA-7 in tree %q, want INFRA-6: Dispatch observed a phase of its parent", root)
	}
}

func TestTheBoardAndTheMetricsPutAnIssueInTheSameTree(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	seedLegionProjects(t, handler, "INFRA")
	nameLegionDaemon(t, handler, "INFRA", "http://legion-infra.internal:13370")
	now := time.Now().UTC()
	tracking := seedLegionIssue(t, database, "INFRA", 900, "The tracking issue", "a", nil, "")
	parent := tracking
	for number := 901; number <= 940; number++ {
		key := seedLegionIssue(t, database, "INFRA", number, "A deep issue", fmt.Sprintf("b%02d", number-900), nil, parent)
		seedLegionObservation(t, database, "INFRA", key, legion.FieldPhase, `"implementing"`, now.Add(-time.Hour))
		seedLegionObservation(t, database, "INFRA", key, legion.ClaimFieldPrefix+"implementer", `"working"`, now.Add(-time.Hour))
		parent = key
	}
	seedLegionRead(t, database, "INFRA", now.Add(-time.Minute), "")

	board := legionBoardOf(t, handler, "INFRA")
	population, err := metrics.ReadProject(t.Context(), database.Pool, "INFRA", now)
	if err != nil {
		t.Fatalf("read the metrics population: %v", err)
	}
	cards := 0
	for _, column := range board.Columns {
		for _, card := range column.Cards {
			cards++
			if root := population.TreeRoot(card.Key); root != card.Tree {
				t.Errorf("%s is in tree %q on the board and %q in the metrics", card.Key, card.Tree, root)
			}
		}
	}
	if cards != 40 {
		t.Fatalf("the board shows %d cards, want the 40 issues the daemon reported", cards)
	}
	if root := population.TreeRoot("INFRA-940"); root != "INFRA-901" {
		t.Errorf("the deepest issue's tree root is %s, want INFRA-901 under the tracking issue", root)
	}
}

func seedLegionHandoff(t *testing.T, database *store.Store, issue, phase string, at time.Time) {
	t.Helper()
	legionExec(t, database, `insert into handoffs (issue_key, phase, version, body, author, created_at)
		values ($1, $2, 1, '{}', '{"kind":"session","id":"s-handoff"}'::jsonb, $3)`, issue, phase, at)
}

func TestTheBoardClimbsThroughAnIssueWithOnlyPhaseWork(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	seedLegionProjects(t, handler, "INFRA")
	nameLegionDaemon(t, handler, "INFRA", "http://legion-infra.internal:13370")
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
			key := seedLegionIssue(t, database, "INFRA", issue.number, fmt.Sprintf("Issue %d", issue.number),
				fmt.Sprintf("b%03d", issue.number), nil, issue.parent)
			if issue.number == chain.ancestor || issue.number == chain.card {
				seedLegionObservation(t, database, "INFRA", key, legion.FieldPhase, `"implementing"`, hourAgo)
			}
		}
		closeLegionIssue(t, database, fmt.Sprintf("INFRA-%d", chain.closed), hourAgo)
	}
	seedLegionHandoff(t, database, "INFRA-801", "implement", hourAgo)
	seedLegionRoleEvent(t, database, "INFRA-811", "s-811", "tester", "INFRA-811", hourAgo)
	seedLegionRead(t, database, "INFRA", now.Add(-time.Minute), "")

	board := legionBoardOf(t, handler, "INFRA")
	population, err := metrics.ReadProject(t.Context(), database.Pool, "INFRA", now)
	if err != nil {
		t.Fatalf("read the metrics population: %v", err)
	}
	cards := map[string]legionBoardCard{}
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
		if got := population.TreeRoot(card); got != root {
			t.Errorf("the metrics put %s in tree %q, want %q", card, got, root)
		}
	}
	for _, middle := range [][2]string{{"INFRA-801", "INFRA-800"}, {"INFRA-811", "INFRA-810"}} {
		if got := population.TreeRoot(middle[0]); got != middle[1] {
			t.Errorf("the metrics put the middle issue %s in tree %q, want %q", middle[0], got, middle[1])
		}
	}
	for key, card := range cards {
		if root := population.TreeRoot(key); root != card.Tree {
			t.Errorf("%s is in tree %q on the board and %q in the metrics", key, card.Tree, root)
		}
	}
}

func TestTheBoardAndTheMetricsStopBelowAnIssueThatIsNoLegionIssue(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	seedLegionProjects(t, handler, "INFRA")
	nameLegionDaemon(t, handler, "INFRA", "http://legion-infra.internal:13370")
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
		key := seedLegionIssue(t, database, "INFRA", issue.number, issue.title, issue.rank, nil, issue.parent)
		if issue.reported {
			seedLegionObservation(t, database, "INFRA", key, legion.FieldPhase, `"implementing"`, hourAgo)
		}
	}
	seedLegionRoleEvent(t, database, "INFRA-841", "s-842", "implementer", "INFRA-842", hourAgo)
	closeLegionIssue(t, database, "INFRA-843", hourAgo)
	seedLegionRead(t, database, "INFRA", now.Add(-time.Minute), "")

	board := legionBoardOf(t, handler, "INFRA")
	population, err := metrics.ReadProject(t.Context(), database.Pool, "INFRA", now)
	if err != nil {
		t.Fatalf("read the metrics population: %v", err)
	}
	if root := population.TreeRoot("INFRA-842"); root != "INFRA-842" {
		t.Errorf("the metrics put INFRA-842 in tree %q, want INFRA-842: the issue above it is no Legion issue", root)
	}
	if root := population.TreeRoot("INFRA-840"); root != "INFRA-840" {
		t.Errorf("the metrics put INFRA-840 in tree %q, want itself", root)
	}
	cards := map[string]legionBoardCard{}
	for _, column := range board.Columns {
		for _, card := range column.Cards {
			cards[card.Key] = card
		}
	}
	if tree := cards["INFRA-842"].Tree; tree != "INFRA-842" {
		t.Errorf("the board puts INFRA-842 in tree %q, want INFRA-842, as the metrics do", tree)
	}
	for key, card := range cards {
		if key != "INFRA-840" && card.Tree == "INFRA-840" {
			t.Errorf("the board roots %s at INFRA-840, which is above an issue that is no Legion issue", key)
		}
		if root := population.TreeRoot(key); root != card.Tree {
			t.Errorf("%s is in tree %q on the board and %q in the metrics", key, card.Tree, root)
		}
	}
}

func TestAnUnstartedChildIsCountedOnTheNearestCardAndNeverLosesItsOwn(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	seedLegionProjects(t, handler, "INFRA")
	nameLegionDaemon(t, handler, "INFRA", "http://legion-infra.internal:13370")
	now := time.Now().UTC()
	hourAgo := now.Add(-time.Hour)
	seedLegionIssue(t, database, "INFRA", 820, "The issue with only phase work", "a", nil, "")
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
		key := seedLegionIssue(t, database, "INFRA", issue.number, issue.title, issue.rank, nil, issue.parent)
		seedLegionObservation(t, database, "INFRA", key, legion.FieldPhase, `"admitted"`, hourAgo)
	}
	seedLegionRead(t, database, "INFRA", now.Add(-time.Minute), "")

	board := legionBoardOf(t, handler, "INFRA")
	cards := map[string]legionBoardCard{}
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

func TestTheMetricsClimbThroughPhaseWorkWhereNothingClosed(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	seedLegionProjects(t, handler, "INFRA")
	nameLegionDaemon(t, handler, "INFRA", "http://legion-infra.internal:13370")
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
		key := seedLegionIssue(t, database, "INFRA", issue.number, issue.title, issue.rank, nil, issue.parent)
		if issue.reported {
			seedLegionObservation(t, database, "INFRA", key, legion.FieldPhase, `"implementing"`, hourAgo)
		}
	}
	seedLegionHandoff(t, database, "INFRA-831", "implement", hourAgo)
	seedLegionRoleEvent(t, database, "INFRA-831", "s-831", "reviewer", "INFRA-831", hourAgo)
	seedLegionRead(t, database, "INFRA", now.Add(-time.Minute), "")

	board := legionBoardOf(t, handler, "INFRA")
	population, err := metrics.ReadProject(t.Context(), database.Pool, "INFRA", now)
	if err != nil {
		t.Fatalf("read the metrics population: %v", err)
	}
	if root := population.TreeRoot("INFRA-832"); root != "INFRA-830" {
		t.Errorf("the metrics put INFRA-832 in tree %q, want INFRA-830: no issue of this chain has closed", root)
	}
	if root := population.TreeRoot("INFRA-831"); root != "INFRA-830" {
		t.Errorf("the metrics put INFRA-831 in tree %q, want INFRA-830", root)
	}
	for _, column := range board.Columns {
		for _, card := range column.Cards {
			if root := population.TreeRoot(card.Key); root != card.Tree {
				t.Errorf("%s is in tree %q on the board and %q in the metrics", card.Key, card.Tree, root)
			}
		}
	}
}

func TestTheBoardReadsPhaseWorkAsTheOneReadDoesAfterARename(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	seedLegionProjects(t, handler, "INFRA")
	nameLegionDaemon(t, handler, "INFRA", "http://legion-infra.internal:13370")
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
		key := seedLegionIssue(t, database, "INFRA", issue.number, issue.title, issue.rank, nil, issue.parent)
		if issue.reported {
			seedLegionObservation(t, database, "INFRA", key, legion.FieldPhase, `"implementing"`, hourAgo)
		}
	}
	closeLegionIssue(t, database, "INFRA-863", hourAgo)
	seedLegionRead(t, database, "INFRA", now.Add(-time.Minute), "")

	seedLegionRoleEvent(t, database, "INFRA-861", "s-860", "implementer", "INFRA-861", hourAgo)
	seedLegionRoleEvent(t, database, "INFRA-862", "s-860", "implementer", "INFRA-862", now.Add(-30*time.Minute))

	population, err := metrics.ReadProject(t.Context(), database.Pool, "INFRA", now)
	if err != nil {
		t.Fatalf("read the metrics population: %v", err)
	}
	if root := population.TreeRoot("INFRA-862"); root != "INFRA-862" {
		t.Errorf("the metrics put INFRA-862 in tree %q, want INFRA-862: no session titled for INFRA-861 wrote on it", root)
	}
	if tree := legionCard(t, legionBoardOf(t, handler, "INFRA"), "INFRA-862").Tree; tree != "INFRA-862" {
		t.Errorf("the board puts INFRA-862 in tree %q, want INFRA-862, as the metrics do", tree)
	}
}

func TestATitlelessEventOfARoleSessionGivesItsIssuePhaseWork(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	seedLegionProjects(t, handler, "INFRA")
	nameLegionDaemon(t, handler, "INFRA", "http://legion-infra.internal:13370")
	now := time.Now().UTC()
	top := seedLegionIssue(t, database, "INFRA", 990, "The top, which the daemon reports", "a", nil, "")
	middle := seedLegionIssue(t, database, "INFRA", 991, "The tracking issue in neither half of the rule", "b", nil, top)
	bottom := seedLegionIssue(t, database, "INFRA", 992, "The bottom, which the daemon reports", "c", nil, middle)
	for _, key := range []string{top, bottom} {
		seedLegionObservation(t, database, "INFRA", key, legion.FieldPhase, `"implementing"`, now.Add(-time.Hour))
	}
	seedLegionRead(t, database, "INFRA", now.Add(-time.Hour), "")

	seedLegionRoleEvent(t, database, bottom, "s-990", "implementer", middle, now.Add(-45*time.Minute))
	if tree := legionCard(t, legionBoardOf(t, handler, "INFRA"), bottom).Tree; tree != bottom {
		t.Fatalf("the board puts %s in tree %q, want itself: the issue above it carries no phase work yet", bottom, tree)
	}

	seedSessionEvent(t, database, middle, "s-990", "", now.Add(-30*time.Minute))
	if tree := legionCard(t, legionBoardOf(t, handler, "INFRA"), bottom).Tree; tree != top {
		t.Errorf("after the title-less event the board puts %s in tree %q, want %s: the event gave %s phase work", bottom, tree, top, middle)
	}
}

func TestAFailedLegionReadLeavesTheDeliveryFeedRunning(t *testing.T) {
	t.Parallel()
	rig := newHubRig(t, nil)
	seedLegionProjects(t, rig.handler, "INFRA")
	nameLegionDaemon(t, rig.handler, "INFRA", "http://legion-infra.internal:13370")
	now := time.Now().UTC()
	top := seedLegionIssue(t, rig.database, "INFRA", 870, "The top, which the daemon reports", "a", nil, "")
	middle := seedLegionIssue(t, rig.database, "INFRA", 871, "The tracking issue the daemon reports nothing of", "b", nil, top)
	bottom := seedLegionIssue(t, rig.database, "INFRA", 872, "The bottom, which the daemon reports", "c", nil, middle)
	for _, key := range []string{top, bottom} {
		seedLegionObservation(t, rig.database, "INFRA", key, legion.FieldPhase, `"implementing"`, now.Add(-time.Hour))
	}
	seedLegionRead(t, rig.database, "INFRA", now.Add(-time.Minute), "")
	legionExec(t, rig.database, `alter table handoffs rename to handoffs_unreadable`)
	if _, err := rig.hub.server.readLegionBoard(t.Context(), "INFRA", []string{"INFRA"}, now); err == nil {
		t.Fatal("the board's read succeeded with no handoffs table, so nothing here fails a Legion read")
	}

	board, timeline := newFakeLiveConn(), newFakeLiveConn()
	rig.hub.Subscribe(board, subscribeFrame("board", legionView("INFRA")))
	rig.hub.Subscribe(timeline, subscribeFrame("timeline", presetView(deliveryLiveTimeline, 7, "")))
	testcleanup.Add(t, func() {
		rig.hub.Close(board)
		rig.hub.Close(timeline)
	})

	seedSessionEvent(t, rig.database, bottom, "s-870", "A person's own session", now)
	head := eventHead(t, rig.database)
	notifyChannel(t, rig.database, EventsChannel, "")
	rig.waitForEventCursor(t, head, "an event written while every Legion read fails")
}
