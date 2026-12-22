package api

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/legion/legiontest"
	"github.com/sjawhar/envoy/internal/dispatch/legion/metrics"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// nameLegionDaemon names project's daemon, which is what brings the board.
func nameLegionDaemon(t *testing.T, handler http.Handler, project, stateURL string) {
	t.Helper()
	written := dispatchRequest(t, handler, http.MethodPut, "/api/v1/projects/"+project+"/legion/daemon",
		map[string]any{"state_url": stateURL}, "alice")
	if written.Code != http.StatusOK {
		t.Fatalf("name %s's daemon: status=%d body=%s", project, written.Code, written.Body.String())
	}
}

// legionExec runs one seeding statement.
func legionExec(t *testing.T, database *store.Store, sql string, args ...any) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatalf("seed (%s): %v", sql, err)
	}
}

// seedLegionIssue writes one Dispatch issue of the project, which is where a card's title,
// priority and parent come from (the plan's D13).
func seedLegionIssue(t *testing.T, database *store.Store, project string, number int, title, rank string, priority *int, parent string) string {
	t.Helper()
	key := fmt.Sprintf("%s-%d", project, number)
	var parentKey *string
	if parent != "" {
		parentKey = &parent
	}
	legionExec(t, database, `insert into issues (key, project_key, number, title, status, rank, priority, parent_key, created_by)
		values ($1, $2, $3, $4, 'in_progress', $5, $6, $7, '{"kind":"user","id":"alice"}'::jsonb)`,
		key, project, number, title, rank, priority, parentKey)
	return key
}

// seedLegionObservation writes one observation as a read of the daemon would have recorded it.
func seedLegionObservation(t *testing.T, database *store.Store, project, issue, field, value string, at time.Time) {
	t.Helper()
	legionExec(t, database, `insert into legion_observations (project, issue_key, field, value, observed_at)
		values ($1, $2, $3, $4::jsonb, $5)`, project, issue, field, value, at)
}

// seedLegionRead writes one read of the project's daemon, the freshness the header shows.
func seedLegionRead(t *testing.T, database *store.Store, project string, at time.Time, failure string) {
	t.Helper()
	var message *string
	if failure != "" {
		message = &failure
	}
	legionExec(t, database, `insert into legion_reads (project, read_at, ok, error, bytes)
		values ($1, $2, $3, $4, 1024)`, project, at, failure == "", message)
}

// seedLegionBoard writes one project's board: a waiting line whose first root was answered, an
// issue a blocker link holds, a root in design with an unstarted child, a child in a turn, a root
// waiting on a person, a held issue, an issue that finished, a parent in `awaiting_children` that
// the daemon lists as blocked on its open child, which its tree has not started, and a parent in
// `awaiting_children` that no list names, its last child closed and the pass that returns it not
// yet run. It is the state one whole read of a daemon would have recorded, written as that read
// records it.
func seedLegionBoard(t *testing.T, database *store.Store, project string, now time.Time) {
	t.Helper()
	ago := func(hours float64) time.Time { return now.Add(-time.Duration(hours * float64(time.Hour))) }
	p1 := 1
	p0 := 0
	keys := []struct {
		number        int
		title, rank   string
		priority      *int
		parent, phase string
	}{
		{10, "The answered root", "a", &p0, "", "awaiting_person"},
		{1, "The queued root", "b", &p1, "", "admitted"},
		{2, "The blocked root", "c", nil, "", "admitted"},
		{3, "The design root", "d", &p1, "", "admitted"},
		{4, "The implementer's child", "e", nil, project + "-3", "implementing"},
		{5, "The person's root", "f", nil, "", "awaiting_person"},
		{6, "The held issue", "g", nil, "", "held"},
		{7, "The finished issue", "h", nil, "", "done"},
		{8, "The unstarted child", "i", nil, project + "-3", "admitted"},
		{11, "The parent waiting on its child", "j", nil, "", "awaiting_children"},
		{12, "The parent's open child", "k", nil, project + "-11", "admitted"},
		{13, "The parent whose last child closed", "l", nil, "", "awaiting_children"},
		{14, "The closed child", "m", nil, project + "-13", "done"},
	}
	for _, issue := range keys {
		key := seedLegionIssue(t, database, project, issue.number, issue.title, issue.rank, issue.priority, issue.parent)
		seedLegionObservation(t, database, project, key, legion.FieldPhase, `"`+issue.phase+`"`, ago(3))
	}
	// The two issues holding a slot, one of them a child: nothing takes a slot holder for a root.
	seedLegionObservation(t, database, project, project+"-3", legion.FieldSlot, `0`, ago(5))
	seedLegionObservation(t, database, project, project+"-4", legion.FieldSlot, `1`, ago(4))
	// The implementer is in a turn; its reviewer's claim ended.
	seedLegionObservation(t, database, project, project+"-4", legion.ClaimFieldPrefix+"implementer", `"working"`, ago(2))
	seedLegionObservation(t, database, project, project+"-4", legion.ClaimFieldPrefix+"reviewer", `"idle"`, ago(2))
	// What each root in awaiting_person waits on: one answered, which is why the daemon's line
	// holds it first, and one still with the person.
	seedLegionObservation(t, database, project, project+"-10", legion.FieldWaitingOn,
		`{"kind":"ask","since":"2026-11-03T09:00:00Z","answeredAt":"2026-11-03T10:00:00Z"}`, ago(6))
	seedLegionObservation(t, database, project, project+"-5", legion.FieldWaitingOn,
		`{"kind":"gate","since":"2026-11-03T08:00:00Z"}`, ago(6))
	// The daemon lists a parent in awaiting_children as blocked on its open children, and in
	// neither the active nor the waiting list, since it keeps no slot (dispatch://INFRA-3320, R11).
	seedLegionObservation(t, database, project, legion.AdmissionKey, legion.FieldAdmission, fmt.Sprintf(`{
		"cap": 4,
		"active": [%q, %q],
		"waiting": [%q, %q],
		"blocked": [{"issue": %q, "blockedBy": [%q]}, {"issue": %q, "blockedBy": [%q]}]
	}`, project+"-3", project+"-4", project+"-10", project+"-1", project+"-2", project+"-99", project+"-11", project+"-12"), ago(3))
	seedLegionRead(t, database, project, ago(0.01), "")
}

// seedAwaitingChildrenTree seeds one tree of the facts' own rig whose root waited on its children
// (legiontest.Spec's AwaitingChildren), numbered from 11, after the issues a test seeds of its
// own, and observes the root in `awaiting_children` from entered on. The rig puts its root back in
// `accepting` at hour 48 of its history and closes it at hour 56, four hours before now, so the
// daemon's stand-in reports it in `awaiting_children` again after that, as the state of the moment
// a card or a stored row is read: blocked on the tree's open child, and holding no slot, since the
// rig's root gave its slot up at hour 50. It answers the root and the open child.
func seedAwaitingChildrenTree(t *testing.T, database *store.Store, now, entered time.Time) (parent, openChild string) {
	t.Helper()
	tree := legiontest.Seed(t, database.Pool, legiontest.Spec{Project: "INFRA", Trees: 1, IssueOffset: 10, Now: now, AwaitingChildren: true})
	parent, openChild = tree.Roots[0], tree.Open[0]
	seedLegionObservation(t, database, "INFRA", parent, legion.FieldPhase, `"`+legion.PhaseAwaitingChildren+`"`, entered)
	return parent, openChild
}

// legionBoardOf is the board the route answers for project.
func legionBoardOf(t *testing.T, handler http.Handler, project string) legionBoardResponse {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/projects/"+project+"/legion/board", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET the board of %s: status=%d body=%s", project, response.Code, response.Body.String())
	}
	return decodeBody[legionBoardResponse](t, response)
}

// legionColumnKeys is the keys of one column's cards, in the board's own order.
func legionColumnKeys(t *testing.T, board legionBoardResponse, id string) []string {
	t.Helper()
	for _, column := range board.Columns {
		if column.ID != id {
			continue
		}
		keys := make([]string, len(column.Cards))
		for index, card := range column.Cards {
			keys[index] = card.Key
		}
		return keys
	}
	t.Fatalf("the board has no column %q", id)
	return nil
}

// legionCard is the card for key, wherever it is, and a failure where the board draws it none.
// A caller that means to state that the board draws no card for an issue reads legionCardHeld
// (legion_board_facts_test.go), which this is the asserting form of.
func legionCard(t *testing.T, board legionBoardResponse, key string) legionBoardCard {
	t.Helper()
	card, held := legionCardHeld(board, key)
	if !held {
		t.Fatalf("the board holds no card for %s", key)
	}
	return card
}

// TestTheLegionBoardPutsEachIssueInOneColumn: the Queue column is the daemon's own waiting line,
// in its order, then the issues a blocker link holds; every other issue the daemon reports is in
// the column its phase names, a parent in `awaiting_children` there too while the daemon lists it
// as blocked on its open children, which its card names; an issue the tree has not started is on
// no card and is counted on its root's or its parent's; and the header carries the slots in use,
// the cap, the queue's length and the last read.
func TestTheLegionBoardPutsEachIssueInOneColumn(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	seedLegionProjects(t, handler, "INFRA")
	nameLegionDaemon(t, handler, "INFRA", "http://legion-infra.internal:13370")
	now := time.Now().UTC()
	seedLegionBoard(t, database, "INFRA", now)

	board := legionBoardOf(t, handler, "INFRA")
	if board.Project != "INFRA" {
		t.Fatalf("the board names project %q, want INFRA", board.Project)
	}
	// The fourteen columns the board answers, left to right, each with the label the view draws
	// over it, written out rather than read from legion.Columns and legionBoardColumnLabels, which
	// the route is built from: a reorder, a lost column or a changed label fails here. Step stands
	// between Reviewing and Accepting, where a task of the default steps would put a step of a role
	// the deployment defines.
	wantColumns := []struct{ id, label string }{
		{"queue", "Queue"},
		{"design", "Design"},
		{"planning", "Planning"},
		{"implementing", "Implementing"},
		{"testing", "Testing"},
		{"reviewing", "Reviewing"},
		{"step", "Deployment step"},
		{"accepting", "Accepting"},
		{"retro", "Retro"},
		{"merging", "Merging"},
		{"verifying", "Verifying"},
		{"awaiting_children", "Waiting on children"},
		{"awaiting_person", "Waiting on a person"},
		{"held", "Held"},
	}
	if len(board.Columns) != len(wantColumns) {
		t.Fatalf("the board has %d columns, want the %d the view draws", len(board.Columns), len(wantColumns))
	}
	for index, want := range wantColumns {
		if column := board.Columns[index]; column.ID != want.id || column.Label != want.label {
			t.Fatalf("column %d is %q/%q, want %q/%q", index, column.ID, column.Label, want.id, want.label)
		}
	}
	// The waiting line's own order, which the view does not re-sort: the answered root first,
	// though Dispatch's rank would put the queued root there, and the blocked one after both.
	if got := legionColumnKeys(t, board, legion.ColumnQueue); !slices.Equal(got, []string{"INFRA-10", "INFRA-1", "INFRA-2"}) {
		t.Errorf("the queue holds %v, want the waiting line then the blocked issue", got)
	}
	// Each parent in `awaiting_children` carries a card, in its own column (the map below). The
	// one the daemon lists as blocked names its open child as what holds it and counts that child;
	// the one whose last child closed, which no list names, names nothing and counts nothing.
	waiting := legionCard(t, board, "INFRA-11")
	if !slices.Equal(waiting.BlockedBy, []string{"INFRA-12"}) || waiting.Children != 1 || waiting.Phase != "awaiting_children" {
		t.Errorf("the waiting parent's card = %+v, want its open child as what holds it and as the one child its tree has not started", waiting)
	}
	if returning := legionCard(t, board, "INFRA-13"); len(returning.BlockedBy) != 0 || returning.Children != 0 {
		t.Errorf("the card of the parent whose last child closed = %+v, want nothing holding it and no child counted", returning)
	}
	for id, want := range map[string][]string{
		legion.ColumnDesign:           {"INFRA-3"},
		legion.ColumnImplementing:     {"INFRA-4"},
		legion.ColumnAwaiting:         {"INFRA-5"},
		legion.ColumnHeld:             {"INFRA-6"},
		legion.ColumnAwaitingChildren: {"INFRA-11", "INFRA-13"},
		legion.ColumnPlanning:         {},
		legion.ColumnTesting:          {},
		legion.ColumnReviewing:        {},
		legion.ColumnStep:             {},
		legion.ColumnAccepting:        {},
		legion.ColumnRetro:            {},
		legion.ColumnMerging:          {},
		"verifying":                   {},
	} {
		if got := legionColumnKeys(t, board, id); !slices.Equal(got, want) {
			t.Errorf("the %s column holds %v, want %v", id, got, want)
		}
	}
	// The finished issue, the closed child and the two children their trees have not started are
	// on no card; the design root counts its child, and the waiting parent its own.
	for _, gone := range []string{"INFRA-7", "INFRA-8", "INFRA-12", "INFRA-14"} {
		for _, column := range board.Columns {
			if slices.ContainsFunc(column.Cards, func(card legionBoardCard) bool { return card.Key == gone }) {
				t.Errorf("%s has a card of its own, in %s", gone, column.ID)
			}
		}
	}
	design := legionCard(t, board, "INFRA-3")
	if design.Children != 1 {
		t.Errorf("the design root counts %d children its tree has not started, want the one", design.Children)
	}
	if design.Slot == nil || *design.Slot != 0 || design.Title != "The design root" || design.Priority == nil || *design.Priority != 1 {
		t.Errorf("the design root's card = %+v, want slot 0 with Dispatch's title and priority", design)
	}
	child := legionCard(t, board, "INFRA-4")
	if !slices.Equal(child.Roles, []string{"implementer"}) {
		t.Errorf("the child's roles in a turn = %v, want the implementer alone", child.Roles)
	}
	if child.Tree != "INFRA-3" || child.Slot == nil || *child.Slot != 1 {
		t.Errorf("the child's card = %+v, want slot 1 on its root's tree", child)
	}
	if child.PhaseSince == nil || child.PhaseSince.After(now) {
		t.Errorf("the child's phase began %v, want the moment its phase was recorded", child.PhaseSince)
	}
	blocked := legionCard(t, board, "INFRA-2")
	if !slices.Equal(blocked.BlockedBy, []string{"INFRA-99"}) {
		t.Errorf("the blocked card names %v, want the issue holding it", blocked.BlockedBy)
	}
	person := legionCard(t, board, "INFRA-5")
	if person.WaitingOn == nil || person.WaitingOn.Kind != "gate" || person.WaitingOn.Since == nil || person.WaitingOn.AnsweredAt != nil {
		t.Errorf("the waiting root waits on %+v, want an unanswered gate with its since", person.WaitingOn)
	}
	if answered := legionCard(t, board, "INFRA-10"); answered.WaitingOn == nil || answered.WaitingOn.AnsweredAt == nil {
		t.Errorf("the answered root's wait = %+v, want the moment a person answered it", answered.WaitingOn)
	}
	header := board.Header
	if header.SlotsInUse != 2 || header.SlotCap == nil || *header.SlotCap != 4 || header.QueueLength != 3 {
		t.Errorf("the header = %+v, want 2 slots of 4 in use and a queue of 3", header)
	}
	if !header.ReadOK || header.ReadAt == nil || header.ReadError != nil {
		t.Errorf("the header's read = %+v, want the successful read recorded", header)
	}
}

// TestTheMergingColumnHoldsMergingAndAwaitingMerge: Merging holds `merging` and `awaiting_merge`
// alone, and `retro` has the Retro column to itself, between Accepting and Merging, so time spent
// in retro is never shown under Merging.
func TestTheMergingColumnHoldsMergingAndAwaitingMerge(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	seedLegionProjects(t, handler, "INFRA")
	nameLegionDaemon(t, handler, "INFRA", "http://legion-infra.internal:13370")
	now := time.Now().UTC()
	for index, phase := range []string{legion.PhaseRetro, legion.PhaseMerging, legion.PhaseAwaitingMerge} {
		key := seedLegionIssue(t, database, "INFRA", index+1, "An issue in "+phase, string(rune('a'+index)), nil, "")
		seedLegionObservation(t, database, "INFRA", key, legion.FieldPhase, `"`+phase+`"`, now.Add(-time.Hour))
	}
	seedLegionRead(t, database, "INFRA", now.Add(-time.Minute), "")

	board := legionBoardOf(t, handler, "INFRA")
	ids := make([]string, len(board.Columns))
	for index, column := range board.Columns {
		ids[index] = column.ID
	}
	if retro := slices.Index(ids, legion.ColumnRetro); retro < 1 || retro+1 >= len(ids) ||
		ids[retro-1] != legion.ColumnAccepting || ids[retro+1] != legion.ColumnMerging {
		t.Errorf("the columns are %v, want retro between accepting and merging", ids)
	}
	if got := legionColumnKeys(t, board, legion.ColumnRetro); !slices.Equal(got, []string{"INFRA-1"}) {
		t.Errorf("the Retro column holds %v, want the issue in retro alone", got)
	}
	if got := legionColumnKeys(t, board, legion.ColumnMerging); !slices.Equal(got, []string{"INFRA-2", "INFRA-3"}) {
		t.Errorf("the Merging column holds %v, want the issues in merging and awaiting_merge", got)
	}
}

// TestAMergedIssueWaitingForItsChecksStandsInTheVerifyingColumn: a merged issue whose close waits
// for the checks of its Verification document stands in `verifying`, and its card is in the
// Verifying column of its own, between Merging and Waiting on children, for the whole wait. The
// merge no longer closes the issue, so this is where an operator sees the work that waits after it:
// a card under Merging would say the merger still holds it, and before this column such an issue
// was on no card at all, its wait counted in no column of the board.
func TestAMergedIssueWaitingForItsChecksStandsInTheVerifyingColumn(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	seedLegionProjects(t, handler, "INFRA")
	nameLegionDaemon(t, handler, "INFRA", "http://legion-infra.internal:13370")
	now := time.Now().UTC()
	for index, phase := range []string{legion.PhaseMerging, "verifying"} {
		key := seedLegionIssue(t, database, "INFRA", index+1, "An issue in "+phase, string(rune('a'+index)), nil, "")
		seedLegionObservation(t, database, "INFRA", key, legion.FieldPhase, `"`+phase+`"`, now.Add(-time.Hour))
	}
	seedLegionRead(t, database, "INFRA", now.Add(-time.Minute), "")

	board := legionBoardOf(t, handler, "INFRA")
	ids := make([]string, len(board.Columns))
	for index, column := range board.Columns {
		ids[index] = column.ID
	}
	at := slices.Index(ids, "verifying")
	if at < 1 || at+1 >= len(ids) || ids[at-1] != legion.ColumnMerging || ids[at+1] != legion.ColumnAwaitingChildren {
		t.Fatalf("the columns are %v, want verifying between merging and awaiting_children", ids)
	}
	if label := board.Columns[at].Label; label != "Verifying" {
		t.Errorf("the verifying column is labelled %q, want %q", label, "Verifying")
	}
	if got := legionColumnKeys(t, board, "verifying"); !slices.Equal(got, []string{"INFRA-2"}) {
		t.Errorf("the Verifying column holds %v, want the merged issue waiting for its checks", got)
	}
	if got := legionColumnKeys(t, board, legion.ColumnMerging); !slices.Equal(got, []string{"INFRA-1"}) {
		t.Errorf("the Merging column holds %v, want the issue in merging alone", got)
	}
	if card := legionCard(t, board, "INFRA-2"); card.Phase != "verifying" || card.PhaseSince == nil {
		t.Errorf("the merged issue's card = %+v, want its phase and the moment the wait began", card)
	}
}

// TestAnIssueAtAStepIsOnTheStepColumn: an issue at `step`, where a role the deployment defines
// works a step of its task, is on one card, in the Step column between Reviewing and Accepting. No
// column of Legion's own phases is its: such a step is of any type the deployment names, so
// neither Testing nor Reviewing says what it is, and a phase the board placed in no column would
// put the issue on no card while its role works it.
func TestAnIssueAtAStepIsOnTheStepColumn(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	seedLegionProjects(t, handler, "INFRA")
	nameLegionDaemon(t, handler, "INFRA", "http://legion-infra.internal:13370")
	now := time.Now().UTC()
	key := seedLegionIssue(t, database, "INFRA", 1, "An issue at a step of the checker", "a", nil, "")
	seedLegionObservation(t, database, "INFRA", key, legion.FieldPhase, `"step"`, now.Add(-time.Hour))
	seedLegionRead(t, database, "INFRA", now.Add(-time.Minute), "")

	board := legionBoardOf(t, handler, "INFRA")
	ids := make([]string, len(board.Columns))
	var in []string
	for index, column := range board.Columns {
		ids[index] = column.ID
		if slices.ContainsFunc(column.Cards, func(card legionBoardCard) bool { return card.Key == key }) {
			in = append(in, column.ID)
		}
	}
	if !slices.Equal(in, []string{"step"}) {
		t.Fatalf("%s at step is on cards of the columns %v, want one card, in the step column", key, in)
	}
	if step := slices.Index(ids, "step"); step < 1 || step+1 >= len(ids) ||
		ids[step-1] != legion.ColumnReviewing || ids[step+1] != legion.ColumnAccepting {
		t.Errorf("the columns are %v, want step between reviewing and accepting", ids)
	}
}

// TestTheLegionBoardQueuesByRankUntilADaemonRecordsItsWaitingLine: before any read recorded an
// admission block — every read a daemon before this release answered — the Queue column is the
// roots waiting for a slot in Dispatch's rank order, which is the order the daemon's own line
// follows once no root's wait has been answered.
func TestTheLegionBoardQueuesByRankUntilADaemonRecordsItsWaitingLine(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	seedLegionProjects(t, handler, "INFRA")
	nameLegionDaemon(t, handler, "INFRA", "http://legion-infra.internal:13370")
	now := time.Now().UTC()
	seedLegionIssue(t, database, "INFRA", 1, "Second by rank", "b", nil, "")
	seedLegionIssue(t, database, "INFRA", 2, "First by rank", "a", nil, "")
	seedLegionIssue(t, database, "INFRA", 3, "A child of the first", "c", nil, "INFRA-2")
	for _, key := range []string{"INFRA-1", "INFRA-2", "INFRA-3"} {
		seedLegionObservation(t, database, "INFRA", key, legion.FieldPhase, `"admitted"`, now.Add(-time.Hour))
	}
	seedLegionRead(t, database, "INFRA", now, "")

	board := legionBoardOf(t, handler, "INFRA")
	if got := legionColumnKeys(t, board, legion.ColumnQueue); !slices.Equal(got, []string{"INFRA-2", "INFRA-1"}) {
		t.Fatalf("the queue holds %v, want the two roots in Dispatch's rank order", got)
	}
	if board.Header.SlotCap != nil {
		t.Errorf("the header names a cap of %d, want none until a read records the admission block", *board.Header.SlotCap)
	}
	if root := legionCard(t, board, "INFRA-2"); root.Children != 1 {
		t.Errorf("the first root counts %d unstarted children, want the one", root.Children)
	}
}

// newAdmissionShapeState is a state document as a daemon on dispatch://INFRA-980 serves it: every
// issue holding a slot in admission.active, children included; waiting ordered by tree root; a
// blocked parent waiting for its children; a new admission.trees; a new per-issue tree; and a
// higher contract version.
const newAdmissionShapeState = `{
  "daemon": {"project": "INFRA", "contract": 47, "schema": 212},
  "admission": {
    "cap": 6,
    "active": ["INFRA-1", "INFRA-2"],
    "waiting": ["INFRA-3"],
    "trees": ["INFRA-1"],
    "blocked": [{"issue": "INFRA-4", "blockedBy": ["INFRA-2"], "waitingForChildren": true}]
  },
  "issues": {
    "INFRA-1": {"key": "INFRA-1", "phase": "admitted", "status": "in_progress", "tree": "INFRA-1",
      "slot": {"index": 0, "admittedAt": "2026-11-03T10:00:00Z"}},
    "INFRA-2": {"key": "INFRA-2", "phase": "implementing", "status": "in_progress", "tree": "INFRA-1",
      "slot": {"index": 1, "admittedAt": "2026-11-03T10:05:00Z"},
      "workers": {"implementer": {"claim": {"session": "s-1", "state": "working"}, "rounds": 1}}},
    "INFRA-3": {"key": "INFRA-3", "phase": "admitted", "status": "todo", "tree": "INFRA-3"},
    "INFRA-4": {"key": "INFRA-4", "phase": "admitted", "status": "todo", "tree": "INFRA-1"}
  },
  "settings": {"admission_cap": 6, "review_round_cap": 3, "gates": {"design": true}}
}`

// TestTheLegionBoardReadsADaemonOnTheNewAdmissionShape: the board is built from what the loose
// decode records of a daemon that has rolled onto dispatch://INFRA-980, so a child holding a slot
// is a card of its own on its root's tree and no slot holder is taken for a root. That daemon
// serves no daemon.stateSeq, so the whole read is a failed one, and it records the state's
// observations all the same, since the state is the project's own.
func TestTheLegionBoardReadsADaemonOnTheNewAdmissionShape(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	seedLegionProjects(t, handler, "INFRA")
	daemon := newFakeLegionDaemon(t, handler, "INFRA")
	// The root first: its children name it as their parent, which the issues table holds them to.
	for _, issue := range []struct {
		number      int
		title, rank string
		parent      string
	}{
		{1, "The root", "a", ""},
		{2, "The child in a turn", "b", "INFRA-1"},
		{3, "The waiting root", "c", ""},
		{4, "The blocked child", "d", "INFRA-1"},
	} {
		seedLegionIssue(t, database, "INFRA", issue.number, issue.title, issue.rank, nil, issue.parent)
	}
	daemon.read(t, database, newAdmissionShapeState)

	board := legionBoardOf(t, handler, "INFRA")
	if got := legionColumnKeys(t, board, legion.ColumnQueue); !slices.Equal(got, []string{"INFRA-3", "INFRA-4"}) {
		t.Errorf("the queue holds %v, want the waiting root then the blocked child", got)
	}
	if got := legionColumnKeys(t, board, legion.ColumnDesign); !slices.Equal(got, []string{"INFRA-1"}) {
		t.Errorf("the design column holds %v, want the root holding a slot", got)
	}
	child := legionCard(t, board, "INFRA-2")
	if child.Tree != "INFRA-1" || child.Slot == nil || *child.Slot != 1 {
		t.Errorf("the child's card = %+v, want the slot it holds on the tree the daemon named", child)
	}
	if !slices.Equal(child.Roles, []string{"implementer"}) {
		t.Errorf("the child's card = %+v, want the implementer in a turn", child)
	}
	if header := board.Header; header.SlotsInUse != 2 || header.SlotCap == nil || *header.SlotCap != 6 {
		t.Errorf("the header = %+v, want the two slots the issues hold of the cap the daemon named", header)
	}
	if blocked := legionCard(t, board, "INFRA-4"); !slices.Equal(blocked.BlockedBy, []string{"INFRA-2"}) {
		t.Errorf("the blocked child names %v, want the issue the daemon says holds it", blocked.BlockedBy)
	}
	// The settings the daemon reports, with where each came from: Dispatch models none of their
	// values, so each is read here as a reader of one expects it.
	var admissionCap int
	if err := json.Unmarshal(board.Settings["admission_cap"], &admissionCap); err != nil || admissionCap != 6 {
		t.Errorf("the board's admission_cap setting = %s (%v), want the 6 the daemon reports", board.Settings["admission_cap"], err)
	}
	var gates map[string]bool
	if err := json.Unmarshal(board.Settings["gates"], &gates); err != nil || !gates["design"] {
		t.Errorf("the board's gates setting = %s (%v), want the object the daemon sent", board.Settings["gates"], err)
	}
}

// TestTheLegionBoardOfADaemonThatNeverAnsweredIsEmptyWithItsFailure: a project whose daemon has a
// setting but has never answered shows the board with its columns empty and the read's failure in
// the header (the plan's A4 case).
func TestTheLegionBoardOfADaemonThatNeverAnsweredIsEmptyWithItsFailure(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	seedLegionProjects(t, handler, "INFRA")
	nameLegionDaemon(t, handler, "INFRA", "http://legion-infra.internal:13370")
	now := time.Now().UTC()
	seedLegionIssue(t, database, "INFRA", 1, "Nothing has been read of it", "a", nil, "")
	seedLegionRead(t, database, "INFRA", now, "the Legion daemon could not be read: dial tcp: connection refused")

	board := legionBoardOf(t, handler, "INFRA")
	for _, column := range board.Columns {
		if len(column.Cards) != 0 {
			t.Errorf("the %s column holds %d cards, want none: nothing has been read", column.ID, len(column.Cards))
		}
	}
	header := board.Header
	if header.ReadOK || header.ReadError == nil || header.ReadAt == nil {
		t.Fatalf("the header = %+v, want the failed read it names", header)
	}
	if header.SlotsInUse != 0 || header.SlotCap != nil || header.QueueLength != 0 {
		t.Errorf("the header = %+v, want no slot, no cap and an empty queue", header)
	}
	if board.Settings == nil || len(board.Settings) != 0 {
		t.Errorf("the board's settings = %v, want an empty object rather than null", board.Settings)
	}
}

// fakeLegionDaemon is a Legion daemon stand-in serving the state document the test last handed it,
// so a test reads it whole through the Legion state intake's own whole read (legion.ReadWhole runs
// the intake's readWhole once, on the wall clock) and reads the board the read leaves.
type fakeLegionDaemon struct {
	*httptest.Server
	project string
	mu      sync.Mutex
	body    string
}

// newFakeLegionDaemon starts a daemon stand-in and names it project's daemon.
func newFakeLegionDaemon(t *testing.T, handler http.Handler, project string) *fakeLegionDaemon {
	t.Helper()
	daemon := &fakeLegionDaemon{project: project}
	daemon.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != legion.StatePath {
			http.NotFound(w, r)
			return
		}
		daemon.mu.Lock()
		body := daemon.body
		daemon.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	testcleanup.Add(t, daemon.Close)
	nameLegionDaemon(t, handler, project, daemon.URL)
	return daemon
}

// serves sets the state document the daemon answers from its next read on.
func (d *fakeLegionDaemon) serves(body string) {
	d.mu.Lock()
	d.body = body
	d.mu.Unlock()
}

// read serves body and reads it whole for the project the daemon is named for (readLegionWhole).
func (d *fakeLegionDaemon) read(t *testing.T, database *store.Store, body string) {
	t.Helper()
	d.serves(body)
	readLegionWhole(t, database, d.project)
}

// readLegionWhole reads project's daemon whole through the setting the settings API stored for
// project (legion.GetSettings), with the Legion intake's own whole read (legion.ReadWhole), which
// records what it observes, or the read's failure, as the intake records it.
func readLegionWhole(t *testing.T, database *store.Store, project string) {
	t.Helper()
	setting, err := legion.GetSettings(t.Context(), database.Pool, project)
	if err != nil {
		t.Fatalf("read the Legion setting of %s: %v", project, err)
	}
	if err := legion.ReadWhole(t.Context(), database.Pool, setting, legion.ReadReasonStart); err != nil {
		t.Fatalf("read the daemon of %s whole: %v", project, err)
	}
}

// legionStateOf is a state document of project's daemon whose issues object holds issues, its
// members. Its daemon block names the project, the state sequence it reflects and the store that
// sequence is counted in, and its settings carry a dispatch_url: a whole read of a state without
// one of these is a failed read, the board's header names the failure, and the observations of one
// without the project are not recorded.
func legionStateOf(project, issues string) string {
	return fmt.Sprintf(`{"daemon":{"project":%q,"stateSeq":1,"stateId":"3f6b2c8e-91d4-4a7b-b5e0-6c2d8f1a9e47"},
		"settings":{"dispatch_url":"http://dispatch.internal.example"},
		"issues":{%s}}`, project, issues)
}

// TestTheLegionBoardHeaderGivesTheDaemonsP0Holders: the header gives the daemon's own number of P0
// holders beside the slots in use and the cap, so a reader who sees more slots in use than the cap
// sees why (dispatch://INFRA-5636's C4). Each row's state goes through a whole read and its record,
// as a daemon's does, and the header is read from the route's JSON answer rather than the Go
// struct: the key is never left out, and where the newest recorded admission block gives no number
// (a daemon before the P0 start sends none) or no read recorded a block, its value is null, never
// 0.
func TestTheLegionBoardHeaderGivesTheDaemonsP0Holders(t *testing.T) {
	t.Parallel()
	// legionStateWith is a state document of ACME's daemon that a whole read takes as a good one
	// (legionStateOf), with admission as its admission block.
	legionStateWith := func(admission, issues string) string {
		return fmt.Sprintf(`{"daemon":{"project":"ACME","stateSeq":1,"stateId":"3f6b2c8e-91d4-4a7b-b5e0-6c2d8f1a9e47"},
			"settings":{"dispatch_url":"http://dispatch.internal.example"},
			"admission":%s,"issues":{%s}}`, admission, issues)
	}
	for _, tc := range []struct {
		name string
		// state is the document the daemon serves the one whole read; "" is no read at all.
		state string
		// p0Holders, slotsInUse and slotCap are the header's values as the answer's JSON writes
		// them.
		p0Holders, slotsInUse, slotCap string
	}{
		{
			name: "two P0 holders and more slots in use than the cap",
			state: legionStateWith(`{"cap":2,"p0Holders":2,"active":["ACME-1","ACME-2","ACME-3","ACME-4"]}`, `
				"ACME-1":{"key":"ACME-1","phase":"implementing","slot":{"index":0}},
				"ACME-2":{"key":"ACME-2","phase":"planning","slot":{"index":1}},
				"ACME-3":{"key":"ACME-3","phase":"testing","slot":{"index":2}},
				"ACME-4":{"key":"ACME-4","phase":"reviewing","slot":{"index":3}}`),
			p0Holders: "2", slotsInUse: "4", slotCap: "2",
		},
		{
			name: "no P0 holder",
			state: legionStateWith(`{"cap":2,"p0Holders":0,"active":["ACME-1","ACME-2"]}`, `
				"ACME-1":{"key":"ACME-1","phase":"implementing","slot":{"index":0}},
				"ACME-2":{"key":"ACME-2","phase":"planning","slot":{"index":1}}`),
			p0Holders: "0", slotsInUse: "2", slotCap: "2",
		},
		{
			name: "a block that gives no number",
			state: legionStateWith(`{"cap":2,"active":["ACME-1","ACME-2"]}`, `
				"ACME-1":{"key":"ACME-1","phase":"implementing","slot":{"index":0}},
				"ACME-2":{"key":"ACME-2","phase":"planning","slot":{"index":1}}`),
			p0Holders: "null", slotsInUse: "2", slotCap: "2",
		},
		{name: "no read recorded", p0Holders: "null", slotsInUse: "0", slotCap: "null"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			handler, database := newTestHandlerWithStore(t)
			seedLegionProjects(t, handler, "ACME")
			daemon := newFakeLegionDaemon(t, handler, "ACME")
			if tc.state != "" {
				daemon.read(t, database, tc.state)
			}

			response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/projects/ACME/legion/board", nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("GET the board of ACME: status=%d body=%s", response.Code, response.Body.String())
			}
			var answer struct {
				Header map[string]json.RawMessage `json:"header"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
				t.Fatalf("decode the board's answer %s: %v", response.Body.String(), err)
			}
			// slot_cap is the control: a read Dispatch failed to record leaves it null too, and a
			// null number of P0 holders beside it would then prove nothing.
			for _, field := range []struct{ key, want string }{
				{"p0_holders", tc.p0Holders}, {"slots_in_use", tc.slotsInUse}, {"slot_cap", tc.slotCap},
			} {
				got, carried := answer.Header[field.key]
				if !carried {
					t.Errorf("the header carries no %s, want %s: the key is in every answer", field.key, field.want)
					continue
				}
				if string(got) != field.want {
					t.Errorf("the header's %s = %s, want %s; the answer %s", field.key, got, field.want, response.Body.String())
				}
			}
		})
	}
}

// TestTheBoardAndTheMetricsDropWhatTheNewestReadNoLongerCarries: the board's cards are the newest
// good read's, and an issue the daemon stopped carrying is still a Legion issue for both readers'
// tree walk (dispatch://INFRA-1077's spec, "The top issue of a tree": the daemon reports an issue
// Dispatch observed a phase of). The first read carries three issues of one chain, with the root's
// architect and implementer in a turn; the second no longer carries the middle issue or the
// implementer's claim. The board then shows neither, and the bottom issue stays in the root's
// tree on the board and in the metrics: its chain climbs through the middle issue, which left the
// daemon's state after Dispatch observed it in `testing` and so is still Legion's.
func TestTheBoardAndTheMetricsDropWhatTheNewestReadNoLongerCarries(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	seedLegionProjects(t, handler, "INFRA")
	daemon := newFakeLegionDaemon(t, handler, "INFRA")
	seedLegionIssue(t, database, "INFRA", 1, "The root", "a", nil, "")
	seedLegionIssue(t, database, "INFRA", 2, "The middle issue", "b", nil, "INFRA-1")
	seedLegionIssue(t, database, "INFRA", 3, "The bottom issue", "c", nil, "INFRA-2")

	daemon.read(t, database, legionStateOf("INFRA", `
		"INFRA-1":{"key":"INFRA-1","phase":"implementing","slot":{"index":0},"architect":{"state":"working"},
			"workers":{"implementer":{"claim":{"state":"working"}}}},
		"INFRA-2":{"key":"INFRA-2","phase":"testing","workers":{"tester":{"claim":{"state":"working"}}}},
		"INFRA-3":{"key":"INFRA-3","phase":"planning","workers":{"planner":{"claim":{"state":"working"}}}}`))
	board := legionBoardOf(t, handler, "INFRA")
	if got := legionColumnKeys(t, board, legion.ColumnTesting); !slices.Equal(got, []string{"INFRA-2"}) {
		t.Fatalf("after the first read the testing column holds %v, want INFRA-2", got)
	}
	if roles := legionCard(t, board, "INFRA-1").Roles; !slices.Equal(roles, []string{"architect", "implementer"}) {
		t.Fatalf("after the first read INFRA-1's roles are %v, want the architect and the implementer", roles)
	}
	if tree := legionCard(t, board, "INFRA-3").Tree; tree != "INFRA-1" {
		t.Fatalf("after the first read INFRA-3 is in tree %q, want INFRA-1, through the middle issue", tree)
	}

	daemon.read(t, database, legionStateOf("INFRA", `
		"INFRA-1":{"key":"INFRA-1","phase":"implementing","slot":{"index":0},"architect":{"state":"working"}},
		"INFRA-3":{"key":"INFRA-3","phase":"planning","workers":{"planner":{"claim":{"state":"working"}}}}`))
	board = legionBoardOf(t, handler, "INFRA")
	if !board.Header.ReadOK {
		t.Fatalf("the header = %+v, want the second read recorded as a good read", board.Header)
	}
	for _, column := range board.Columns {
		for _, card := range column.Cards {
			if card.Key == "INFRA-2" {
				t.Errorf("the board holds INFRA-2 in the %s column, want no card: the newest read does not carry it", column.ID)
			}
		}
	}
	if roles := legionCard(t, board, "INFRA-1").Roles; !slices.Equal(roles, []string{"architect"}) {
		t.Errorf("INFRA-1's roles are %v, want the architect alone: the newest read carries no implementer's claim", roles)
	}
	if tree := legionCard(t, board, "INFRA-3").Tree; tree != "INFRA-1" {
		t.Errorf("the board puts INFRA-3 in tree %q, want INFRA-1: the middle issue left the daemon's state and is still Legion's", tree)
	}
	now := time.Now().UTC()
	population, err := metrics.ReadProject(t.Context(), database.Pool, "INFRA", now)
	if err != nil {
		t.Fatalf("read the metrics population: %v", err)
	}
	if root := population.TreeRoot("INFRA-3"); root != "INFRA-1" {
		t.Errorf("the metrics put INFRA-3 in tree %q, want INFRA-1, as the board does", root)
	}
}

// TestOneBoardAnswerReadsItsCardsAndItsTreesFromOneSnapshot: a board answer takes its cards and
// the daemon's half of its tree walk from one repeatable-read transaction (readRecorded), so a
// whole read's commit during the answer moves both or neither. The commit here lands, on another
// connection, the moment the board's first statement reading legion_current ends: it moves the
// child from `planning` in INFRA-1's tree to `testing` in a tree of its own. The answer is the
// first read's whole and the next answer the second read's whole, where a read outside that
// transaction would have put the child's `planning` card in the second read's tree.
func TestOneBoardAnswerReadsItsCardsAndItsTreesFromOneSnapshot(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	commits := storetest.NewCommitBetweenReads("legion_current")
	handler, _, _ := newTestServer(t, testServerOptions{store: storetest.TracedStore(t, database, commits)})
	seedLegionProjects(t, handler, "INFRA")
	daemon := newFakeLegionDaemon(t, handler, "INFRA")
	seedLegionIssue(t, database, "INFRA", 1, "The root", "a", nil, "")
	seedLegionIssue(t, database, "INFRA", 2, "The child", "b", nil, "INFRA-1")
	daemon.read(t, database, legionStateOf("INFRA", `
		"INFRA-1":{"key":"INFRA-1","phase":"implementing","tree":"INFRA-1"},
		"INFRA-2":{"key":"INFRA-2","phase":"planning","tree":"INFRA-1"}`))

	commits.Arm(func() {
		daemon.read(t, database, legionStateOf("INFRA", `
			"INFRA-1":{"key":"INFRA-1","phase":"implementing","tree":"INFRA-1"},
			"INFRA-2":{"key":"INFRA-2","phase":"testing","tree":"INFRA-2"}`))
	})
	board := legionBoardOf(t, handler, "INFRA")
	if !commits.Fired() {
		t.Fatal("no statement of the board's answer read legion_current, so no commit landed during it")
	}
	if got := legionColumnKeys(t, board, legion.ColumnPlanning); !slices.Equal(got, []string{"INFRA-2"}) {
		t.Errorf("the answer the commit landed in holds %v in planning, want INFRA-2: its card is the first read's", got)
	}
	if tree := legionCard(t, board, "INFRA-2").Tree; tree != "INFRA-1" {
		t.Errorf("the answer the commit landed in puts INFRA-2's card in tree %q, want INFRA-1: the first read's, as its card is", tree)
	}

	board = legionBoardOf(t, handler, "INFRA")
	if got := legionColumnKeys(t, board, legion.ColumnTesting); !slices.Equal(got, []string{"INFRA-2"}) {
		t.Errorf("the next answer holds %v in testing, want INFRA-2: the commit's", got)
	}
	if tree := legionCard(t, board, "INFRA-2").Tree; tree != "INFRA-2" {
		t.Errorf("the next answer puts INFRA-2 in tree %q, want INFRA-2: the commit's", tree)
	}
}

// TestOneBoardAnswerReadsItsHeaderAndItsCardsFromOneSnapshot: a board answer takes its header
// (legion_reads) and its cards (legion_current) from one snapshot, so a whole read's commit during
// the answer moves both or neither. The newest read before the answer failed, which the header
// names over the cards of the good read before it; the commit, a good read that moves INFRA-1 to
// `testing`, lands on another connection the moment the board's first statement reading either
// table ends. The answer is the failed read's header over `planning`, and the next answer the
// commit's good header over `testing`, where reading the two tables at two moments would have
// named the failure over the cards of the read after it.
func TestOneBoardAnswerReadsItsHeaderAndItsCardsFromOneSnapshot(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	commits := storetest.NewCommitBetweenReads("legion_reads", "legion_current")
	handler, _, _ := newTestServer(t, testServerOptions{store: storetest.TracedStore(t, database, commits)})
	seedLegionProjects(t, handler, "INFRA")
	daemon := newFakeLegionDaemon(t, handler, "INFRA")
	seedLegionIssue(t, database, "INFRA", 1, "The issue", "a", nil, "")
	daemon.read(t, database, legionStateOf("INFRA", `"INFRA-1":{"key":"INFRA-1","phase":"planning","tree":"INFRA-1"}`))
	daemon.read(t, database, `not json`)

	commits.Arm(func() {
		daemon.read(t, database, legionStateOf("INFRA", `"INFRA-1":{"key":"INFRA-1","phase":"testing","tree":"INFRA-1"}`))
	})
	board := legionBoardOf(t, handler, "INFRA")
	if !commits.Fired() {
		t.Fatal("no statement of the board's answer read legion_reads or legion_current, so no commit landed during it")
	}
	if board.Header.ReadOK || board.Header.ReadError == nil {
		t.Errorf("the answer the commit landed in has the header %+v, want the failed read the commit came after", board.Header)
	}
	if got := legionColumnKeys(t, board, legion.ColumnPlanning); !slices.Equal(got, []string{"INFRA-1"}) {
		t.Errorf("the answer the commit landed in holds %v in planning, want INFRA-1: the cards under the failed read's header are the good read's before it", got)
	}

	board = legionBoardOf(t, handler, "INFRA")
	if !board.Header.ReadOK {
		t.Errorf("the next answer has the header %+v, want the commit's good read", board.Header)
	}
	if got := legionColumnKeys(t, board, legion.ColumnTesting); !slices.Equal(got, []string{"INFRA-1"}) {
		t.Errorf("the next answer holds %v in testing, want INFRA-1: the commit's", got)
	}
}

// TestARecordPostgresRefusesIsAFailedReadAndTheBoardKeepsTheLastGoodRead: a read the daemon
// answered and Postgres refused to store — a wait whose text carries a lone surrogate escape, which
// jsonb refuses as no JSON — is a failed read. The board's header names the refusal, its cards are
// still the last good read's, and no row says the refused read succeeded: the read's row and its
// observations are one transaction.
func TestARecordPostgresRefusesIsAFailedReadAndTheBoardKeepsTheLastGoodRead(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	seedLegionProjects(t, handler, "INFRA")
	daemon := newFakeLegionDaemon(t, handler, "INFRA")
	seedLegionIssue(t, database, "INFRA", 1, "The implementer's issue", "a", nil, "")
	seedLegionIssue(t, database, "INFRA", 2, "The tester's issue", "b", nil, "")

	daemon.read(t, database, legionStateOf("INFRA", `
		"INFRA-1":{"key":"INFRA-1","phase":"implementing","workers":{"implementer":{"claim":{"state":"working"}}}},
		"INFRA-2":{"key":"INFRA-2","phase":"testing","workers":{"tester":{"claim":{"state":"working"}}}}`))
	if header := legionBoardOf(t, handler, "INFRA").Header; !header.ReadOK {
		t.Fatalf("after the first read the header = %+v, want a good read", header)
	}
	// The next read moves INFRA-1 on, and puts INFRA-2 in a wait Postgres refuses to store.
	daemon.read(t, database, legionStateOf("INFRA", `
		"INFRA-1":{"key":"INFRA-1","phase":"reviewing","workers":{"reviewer":{"claim":{"state":"working"}}}},
		"INFRA-2":{"key":"INFRA-2","phase":"awaiting_person","waitingOn":{"kind":"ask","detail":"\ud800"}}`))

	board := legionBoardOf(t, handler, "INFRA")
	header := board.Header
	if header.ReadOK || header.ReadError == nil || !strings.HasPrefix(*header.ReadError, "record: ") ||
		!store.TextNamesSQLState(*header.ReadError, pgerrcode.InvalidTextRepresentation) {
		t.Errorf("the header = %+v (read_error %v), want the read failed, its error the refusal of its record", header, deref(header.ReadError))
	}
	for column, want := range map[string][]string{
		legion.ColumnImplementing: {"INFRA-1"},
		legion.ColumnTesting:      {"INFRA-2"},
		legion.ColumnReviewing:    {},
		legion.ColumnAwaiting:     {},
	} {
		if got := legionColumnKeys(t, board, column); !slices.Equal(got, want) {
			t.Errorf("the %s column holds %v, want %v: the last good read's cards", column, got, want)
		}
	}
	if roles := legionCard(t, board, "INFRA-1").Roles; !slices.Equal(roles, []string{"implementer"}) {
		t.Errorf("INFRA-1's roles are %v, want the last good read's implementer", roles)
	}

	rows, err := database.Pool.Query(t.Context(), `select ok, coalesce(error, '') from legion_reads where project = 'INFRA' order by id`)
	if err != nil {
		t.Fatalf("read the reads: %v", err)
	}
	var reads []string
	for rows.Next() {
		var ok bool
		var failure string
		if err := rows.Scan(&ok, &failure); err != nil {
			t.Fatalf("scan a read: %v", err)
		}
		reads = append(reads, fmt.Sprintf("ok=%v %s", ok, failure))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the reads: %v", err)
	}
	if len(reads) != 2 || reads[0] != "ok=true " || !strings.HasPrefix(reads[1], "ok=false record: ") {
		t.Errorf("legion_reads = %q, want the good read and then the refused one, and no row saying the refused read succeeded", reads)
	}
}

// TestTheBoardHeaderShowsAFailedWholeReadWhileTheReadIsOwed: a whole read that fails owes the read
// (legion_event_cursors.read_owed), and the intake applies the project's batches of state events
// meanwhile, each a legion_reads row of kind `events` that says ok. A batch's read_at is the
// daemon's commit time, which can be past Dispatch's clock or before it, so the header's read is
// the newest row Dispatch wrote (recorded_at), at that row's read_at. While the read is owed, the
// header shows the failed whole read's failure over every batch after it. The next good whole read
// clears the read owed, and a batch after it is a good read too, whatever its read_at.
func TestTheBoardHeaderShowsAFailedWholeReadWhileTheReadIsOwed(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	seedLegionProjects(t, handler, "INFRA")
	daemon := newFakeLegionDaemon(t, handler, "INFRA")
	seedLegionIssue(t, database, "INFRA", 1, "The issue", "a", nil, "")
	daemon.read(t, database, legionStateOf("INFRA", `"INFRA-1":{"key":"INFRA-1","phase":"planning","tree":"INFRA-1"}`))
	daemon.read(t, database, `not json`)
	failed := legionBoardOf(t, handler, "INFRA").Header
	if failed.ReadOK || failed.ReadError == nil {
		t.Fatalf("the header after the failed read = %+v, want its failure", failed)
	}
	batch := func(at time.Time) {
		t.Helper()
		legionExec(t, database, `insert into legion_reads (project, read_at, ok, bytes, kind) values ('INFRA', $1, true, 512, 'events')`, at)
	}

	// One batch on a daemon clock an hour ahead of Dispatch's, then one an hour behind it.
	ahead := time.Now().UTC().Add(time.Hour).Truncate(time.Microsecond)
	behind := ahead.Add(-2 * time.Hour)
	batch(ahead)
	batch(behind)
	header := legionBoardOf(t, handler, "INFRA").Header
	if header.ReadOK || header.ReadError == nil || *header.ReadError != *failed.ReadError {
		t.Errorf("the header after two batches = %+v (read_error %v), want the failed whole read's %q: the read is still owed",
			header, deref(header.ReadError), *failed.ReadError)
	}
	if header.ReadAt == nil || !header.ReadAt.Equal(behind) {
		t.Errorf("the header's read_at = %v, want the newest batch Dispatch wrote, at its own %s", header.ReadAt, behind.Format(time.RFC3339Nano))
	}

	daemon.read(t, database, legionStateOf("INFRA", `"INFRA-1":{"key":"INFRA-1","phase":"testing","tree":"INFRA-1"}`))
	if header := legionBoardOf(t, handler, "INFRA").Header; !header.ReadOK || header.ReadError != nil {
		t.Errorf("the header after a good whole read = %+v, want a good read", header)
	}
	batch(behind.Add(time.Second))
	header = legionBoardOf(t, handler, "INFRA").Header
	if !header.ReadOK || header.ReadError != nil || header.ReadAt == nil || !header.ReadAt.Equal(behind.Add(time.Second)) {
		t.Errorf("the header after a batch that follows the good read = %+v, want a good read at the batch's own time", header)
	}
}

// TestTheLegionBoardOfAProjectWithNoDaemonIsRefused: a project that names no daemon has no board,
// which is what shows no view.
func TestTheLegionBoardOfAProjectWithNoDaemonIsRefused(t *testing.T) {
	t.Parallel()
	handler, _ := newTestHandlerWithStore(t)
	seedLegionProjects(t, handler, "INFRA", "LINUX")
	nameLegionDaemon(t, handler, "INFRA", "http://legion-infra.internal:13370")

	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/projects/LINUX/legion/board", nil, "alice")
	if response.Code != http.StatusNotFound {
		t.Fatalf("the board of a project with no daemon: status=%d body=%s", response.Code, response.Body.String())
	}
	var refusal struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &refusal); err != nil {
		t.Fatalf("decode the refusal: %v", err)
	}
	if refusal.Code != "LEGION_NOT_CONFIGURED" {
		t.Fatalf("the refusal's code = %q, want LEGION_NOT_CONFIGURED", refusal.Code)
	}
}

// TestEachProjectsLegionBoardIsItsOwn: two projects, each with a daemon of its own, are answered
// their own boards (the spec's A4).
func TestEachProjectsLegionBoardIsItsOwn(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	seedLegionProjects(t, handler, "INFRA", "LINUX")
	now := time.Now().UTC()
	for _, project := range []string{"INFRA", "LINUX"} {
		nameLegionDaemon(t, handler, project, "http://legion-"+project+".internal:13370")
		seedLegionBoard(t, database, project, now)
	}

	for _, project := range []string{"INFRA", "LINUX"} {
		board := legionBoardOf(t, handler, project)
		for _, column := range board.Columns {
			for _, card := range column.Cards {
				if key := card.Key; len(key) < len(project) || key[:len(project)] != project {
					t.Fatalf("%s's board holds %s", project, key)
				}
			}
		}
		if board.Header.QueueLength != 3 {
			t.Errorf("%s's queue is %d long, want its own three", project, board.Header.QueueLength)
		}
	}
}

// TestEachProjectsDaemonAnswersItsOwnLegionBoardAndMetrics is the spec's A4, "A test with two
// projects, each with a fake daemon, answers each project its own board and metrics", read
// through a whole read of each of the two daemons. Two facts here cross from LINUX to INFRA, and
// neither is INFRA's: a LINUX worker files an issue into INFRA, which is a LINUX session's filing,
// and the LINUX daemon's state names an INFRA issue in review, which is LINUX's record and nothing
// INFRA's daemon reported. So each board shows its own daemon's read, and each project's metrics
// count its own issue, its own sessions' filings and its own daemon's observations.
func TestEachProjectsDaemonAnswersItsOwnLegionBoardAndMetrics(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	seedLegionProjects(t, handler, "INFRA", "LINUX")
	infra := newFakeLegionDaemon(t, handler, "INFRA")
	linux := newFakeLegionDaemon(t, handler, "LINUX")
	start := time.Now().UTC()
	seedLegionIssue(t, database, "INFRA", 1, "INFRA's issue", "a", nil, "")
	seedLegionIssue(t, database, "LINUX", 1, "LINUX's issue", "a", nil, "")
	seedLegionRoleEvent(t, database, "INFRA-1", "s-infra-1", "implementer", "INFRA-1", start.Add(-2*time.Hour))
	seedLegionRoleEvent(t, database, "LINUX-1", "s-linux-1", "implementer", "LINUX-1", start.Add(-2*time.Hour))
	// The cross-project filing: LINUX-1's implementer creates INFRA-2.
	seedLegionIssue(t, database, "INFRA", 2, "Filed by LINUX's implementer", "b", nil, "")
	legionExec(t, database, `insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		values ('INFRA-2', 1, 'issue.created', $1::jsonb, '{"status":"triage"}', false, $2)`,
		`{"kind":"session","id":"s-linux-1","origin":{"session_title":"Legion implementer · LINUX-1"}}`, start.Add(-time.Hour))

	infra.read(t, database, legionStateOf("INFRA", `
		"INFRA-1":{"key":"INFRA-1","phase":"implementing","workers":{"implementer":{"claim":{"state":"working"}}}}`))
	linux.read(t, database, legionStateOf("LINUX", `
		"LINUX-1":{"key":"LINUX-1","phase":"testing","workers":{"tester":{"claim":{"state":"working"}}}},
		"INFRA-1":{"key":"INFRA-1","phase":"reviewing","workers":{"reviewer":{"claim":{"state":"working"}}}}`))

	infraBoard := legionBoardOf(t, handler, "INFRA")
	if got := legionColumnKeys(t, infraBoard, legion.ColumnImplementing); !slices.Equal(got, []string{"INFRA-1"}) {
		t.Errorf("INFRA's implementing column holds %v, want INFRA-1 as INFRA's daemon reports it", got)
	}
	if got := legionColumnKeys(t, infraBoard, legion.ColumnReviewing); len(got) != 0 {
		t.Errorf("INFRA's reviewing column holds %v, want none: LINUX's daemon put INFRA-1 there, and it is no source of INFRA's board", got)
	}
	if roles := legionCard(t, infraBoard, "INFRA-1").Roles; !slices.Equal(roles, []string{"implementer"}) {
		t.Errorf("INFRA-1's roles on INFRA's board are %v, want INFRA's implementer alone", roles)
	}
	linuxBoard := legionBoardOf(t, handler, "LINUX")
	if got := legionColumnKeys(t, linuxBoard, legion.ColumnTesting); !slices.Equal(got, []string{"LINUX-1"}) {
		t.Errorf("LINUX's testing column holds %v, want LINUX-1 as LINUX's daemon reports it", got)
	}
	if roles := legionCard(t, linuxBoard, "LINUX-1").Roles; !slices.Equal(roles, []string{"tester"}) {
		t.Errorf("LINUX-1's roles on LINUX's board are %v, want LINUX's tester alone", roles)
	}

	// Each project's issue closes after the reads, so the observations stand inside its life.
	closeLegionIssue(t, database, "INFRA-1", time.Now().UTC())
	closeLegionIssue(t, database, "LINUX-1", time.Now().UTC())
	now := time.Now().UTC()
	for _, one := range []struct {
		project string
		issue   string
		filed   []string
	}{
		{"INFRA", "INFRA-1", nil},
		{"LINUX", "LINUX-1", []string{"INFRA-2 by implementer of LINUX-1, " + metrics.ClassOutOfTree}},
	} {
		population, err := metrics.ReadProject(t.Context(), database.Pool, one.project, now)
		if err != nil {
			t.Fatalf("read %s's metrics population: %v", one.project, err)
		}
		facts := map[string]metrics.IssueFacts{}
		for key, closed := range metrics.ProjectFactsClosed(population, nil) {
			facts[key] = closed.FactsAt(population.To)
		}
		var finished []string
		for _, key := range slices.Sorted(maps.Keys(facts)) {
			if facts[key].ClosedAt != nil {
				finished = append(finished, key)
			}
		}
		if !slices.Equal(finished, []string{one.issue}) {
			t.Fatalf("%s's facts finished %v, want its own %s alone", one.project, finished, one.issue)
		}
		if rounds := facts[one.issue].ReviewRounds; rounds != 0 {
			t.Errorf("%s's %s has %d review rounds, want none: %s's daemon never reported it in review", one.project, one.issue, rounds, one.project)
		}
		var filed []string
		for _, row := range metrics.ProjectFilings(population) {
			filed = append(filed, fmt.Sprintf("%s by %s of %s, %s", row.Key, row.Filer, row.FilerIssue, row.Class))
		}
		if !slices.Equal(filed, one.filed) {
			t.Errorf("%s's report holds the filings %v, want %v: a filing belongs to the project of the session that filed it", one.project, filed, one.filed)
		}
	}
}

// closeLegionIssue closes one seeded issue, the child at the bottom of a chain each of these
// fixtures hangs a finished issue under.
func closeLegionIssue(t *testing.T, database *store.Store, key string, at time.Time) {
	t.Helper()
	legionExec(t, database, `update issues set status = 'done', closed_at = $2 where key = $1`, key, at)
}

// seedLegionRoleEvent writes one event of a session titled `Legion <role> · <titled>` on the
// issue. It is Legion phase work with no observation behind it where titled is the issue's own
// key; where it names another issue the event is a Legion role writing on an issue it does not
// work — a tracking issue it reports under — which is no phase work of this issue at all.
func seedLegionRoleEvent(t *testing.T, database *store.Store, issue, session, role, titled string, at time.Time) {
	t.Helper()
	seedSessionEvent(t, database, issue, session, "Legion "+role+" · "+titled, at)
}

// seedSessionEvent writes one event of the session on the issue under title, the way Dispatch
// learns a session's title: the actor's origin carries it, and the newest of them is the
// session's title (delivery/agents.go's ResolveSessionTitles). A title of no Legion shape is an
// ordinary session's, which the phase-work rule reads and finds no role in.
func seedSessionEvent(t *testing.T, database *store.Store, issue, session, title string, at time.Time) {
	t.Helper()
	legionExec(t, database, `insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		select $1, coalesce(max(seq), 0) + 1, 'message.created',
			jsonb_build_object('kind', 'session', 'id', $2::text,
				'origin', jsonb_build_object('session_title', $3::text)),
			'{}', false, $4
		from events where issue_key = $1`, issue, session, title, at)
}

// TestALegionCardSaysWhatItsSlotHolds: slot_use is the server's one answer for what the slot an
// issue holds of its own is used for (legion.SlotUse) — a worker in a turn, nobody in a turn, a
// wait on a person, and a slot held for children who work or do not — and it is null for an
// issue holding no slot of its own. The Legion tab reads the field and works none of it out.
func TestALegionCardSaysWhatItsSlotHolds(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	seedLegionProjects(t, handler, "INFRA")
	nameLegionDaemon(t, handler, "INFRA", "http://legion-infra.internal:13370")
	now := time.Now().UTC()
	ago := func(hours float64) time.Time { return now.Add(-time.Duration(hours * float64(time.Hour))) }
	// seed is one issue of the board: its phase and, where slot is not negative, its own slot.
	seed := func(number int, title, rank, parent, phase string, slot int) string {
		key := seedLegionIssue(t, database, "INFRA", number, title, rank, nil, parent)
		seedLegionObservation(t, database, "INFRA", key, legion.FieldPhase, `"`+phase+`"`, ago(3))
		if slot >= 0 {
			seedLegionObservation(t, database, "INFRA", key, legion.FieldSlot, fmt.Sprintf("%d", slot), ago(3))
		}
		return key
	}
	working := seed(1, "A worker is in a turn", "a", "", legion.PhaseImplementing, 0)
	seedLegionObservation(t, database, "INFRA", working, legion.ClaimFieldPrefix+"implementer", `"working"`, ago(2))
	between := seed(2, "Nobody is in a turn", "b", "", legion.PhaseImplementing, 1)
	children := seed(3, "Held for a child that works", "c", "", legion.PhaseAccepting, 2)
	seed(4, "The child in review", "d", children, legion.PhaseReviewing, -1)
	idle := seed(5, "Held for a child not started", "e", "", legion.PhaseAccepting, 3)
	seed(6, "The child not started", "f", idle, legion.PhaseAdmitted, -1)
	person := seed(7, "Waits on a person", "g", "", legion.PhaseAwaitingPerson, 4)
	child := seed(8, "A child holding no slot", "h", working, legion.PhaseImplementing, -1)
	seedLegionRead(t, database, "INFRA", ago(0.01), "")

	board := legionBoardOf(t, handler, "INFRA")
	for key, want := range map[string]string{
		working:  legion.SlotUseWorking,
		between:  legion.SlotUseBetweenTurns,
		children: legion.SlotUseHeldChildren,
		idle:     legion.SlotUseHeldIdle,
		person:   legion.SlotUseHeldPerson,
	} {
		card := legionCard(t, board, key)
		if card.SlotUse == nil || *card.SlotUse != want {
			t.Errorf("%s (%s) holds its slot for %v, want %s", key, card.Title, card.SlotUse, want)
		}
	}
	if card := legionCard(t, board, child); card.SlotUse != nil {
		t.Errorf("an issue holding no slot of its own has slot_use %v, want none", *card.SlotUse)
	}
	// Every card of the board answers the rule the same way: a slot of its own carries one of the
	// five uses, and no card without one carries any.
	uses := map[string]bool{
		legion.SlotUseWorking: true, legion.SlotUseBetweenTurns: true, legion.SlotUseHeldChildren: true,
		legion.SlotUseHeldPerson: true, legion.SlotUseHeldIdle: true,
	}
	examined, held := 0, 0
	for _, column := range board.Columns {
		for _, card := range column.Cards {
			examined++
			switch {
			case card.Slot == nil && card.SlotUse != nil:
				t.Errorf("%s holds no slot of its own and carries slot_use %q", card.Key, *card.SlotUse)
			case card.Slot == nil:
			case card.SlotUse == nil || !uses[*card.SlotUse]:
				t.Errorf("%s holds slot %d and carries slot_use %v, want one of the five uses", card.Key, *card.Slot, card.SlotUse)
			default:
				held++
			}
		}
	}
	t.Logf("%d cards examined, %d of them holding a slot of their own with its use", examined, held)
	if held != 5 {
		t.Errorf("%d cards carry a slot use, want the five seeded, one per use", held)
	}
}

// TestALegionCardReadsAWorkerInATurnFromItsInTurn: from the daemon API's claim-words entry a claim's
// word is `running` for an agent in a turn and for one between turns alike, and `in_turn.<role>`
// says which. A card whose implementer is running in a turn holds its slot working and names the
// implementer among its roles in a turn; one whose implementer is running out of a turn holds it
// between turns and names none; and one issue's read answers the same of each role (in_turn).
func TestALegionCardReadsAWorkerInATurnFromItsInTurn(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	seedLegionProjects(t, handler, "INFRA")
	nameLegionDaemon(t, handler, "INFRA", "http://legion-infra.internal:13370")
	now := time.Now().UTC()
	ago := func(hours float64) time.Time { return now.Add(-time.Duration(hours * float64(time.Hour))) }
	seed := func(number int, title, rank string, slot int, inTurn string) string {
		key := seedLegionIssue(t, database, "INFRA", number, title, rank, nil, "")
		seedLegionObservation(t, database, "INFRA", key, legion.FieldPhase, `"implementing"`, ago(3))
		seedLegionObservation(t, database, "INFRA", key, legion.FieldSlot, fmt.Sprintf("%d", slot), ago(3))
		seedLegionObservation(t, database, "INFRA", key, legion.ClaimFieldPrefix+"implementer", `"running"`, ago(2))
		seedLegionObservation(t, database, "INFRA", key, legion.InTurnFieldPrefix+"implementer", inTurn, ago(2))
		return key
	}
	working := seed(1, "The implementer is in a turn", "a", 0, `true`)
	between := seed(2, "The implementer is between turns", "b", 1, `false`)
	seedLegionRead(t, database, "INFRA", ago(0.01), "")

	board := legionBoardOf(t, handler, "INFRA")
	for key, want := range map[string]struct {
		use   string
		roles []string
	}{
		working: {legion.SlotUseWorking, []string{"implementer"}},
		between: {legion.SlotUseBetweenTurns, []string{}},
	} {
		card := legionCard(t, board, key)
		if card.SlotUse == nil || *card.SlotUse != want.use || !slices.Equal(card.Roles, want.roles) {
			t.Errorf("%s (%s) holds its slot for %v with roles in a turn %v, want %s and %v", key, card.Title, card.SlotUse, card.Roles, want.use, want.roles)
		}
	}
	for key, want := range map[string]bool{working: true, between: false} {
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key+"/legion", nil, "alice")
		var answer struct {
			State struct {
				Roles []legion.RoleClaim `json:"roles"`
			} `json:"state"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &answer); response.Code != http.StatusOK || err != nil {
			t.Fatalf("GET /api/v1/issues/%s/legion: status=%d body=%s (%v), want 200", key, response.Code, response.Body.String(), err)
		}
		if roles := answer.State.Roles; len(roles) != 1 || roles[0] != (legion.RoleClaim{Role: "implementer", State: "running", InTurn: want}) {
			t.Errorf("%s's read answers the roles %+v, want the implementer running, in a turn %t", key, roles, want)
		}
	}
}

// TestALegionCardSaysWhyItWaits: a card's `waiting` is the server's one answer for why its issue
// waits, since when, and what holds it (legion.CardWaiting) — ready for the daemon to start it,
// waiting for a slot to come back, held by a blocker link, waiting for a person, or a parent in
// `awaiting_children` blocked on its open children — and it is null for an issue that waits for
// nothing. The Legion tab's waiting line reads the field.
func TestALegionCardSaysWhyItWaits(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	seedLegionProjects(t, handler, "INFRA")
	nameLegionDaemon(t, handler, "INFRA", "http://legion-infra.internal:13370")
	now := time.Now().UTC()
	ago := func(hours float64) time.Time { return now.Add(-time.Duration(hours * float64(time.Hour))) }
	entered := ago(3)
	seed := func(number int, title, rank, phase string, slot int) string {
		key := seedLegionIssue(t, database, "INFRA", number, title, rank, nil, "")
		seedLegionObservation(t, database, "INFRA", key, legion.FieldPhase, `"`+phase+`"`, entered)
		if slot >= 0 {
			seedLegionObservation(t, database, "INFRA", key, legion.FieldSlot, fmt.Sprintf("%d", slot), entered)
		}
		return key
	}
	answered := seed(1, "Its ask was answered", "a", legion.PhaseAwaitingPerson, -1)
	ready := seed(2, "Ready for a slot", "b", legion.PhaseAdmitted, -1)
	back := seed(3, "In a working phase, waiting for its slot", "c", legion.PhaseImplementing, -1)
	blocked := seed(4, "A blocker link holds it", "d", legion.PhaseAdmitted, -1)
	person := seed(5, "A person has not answered", "e", legion.PhaseAwaitingPerson, -1)
	held := seed(6, "At work in its slot", "f", legion.PhaseImplementing, 0)
	asked := "2026-11-03T08:00:00Z"
	seedLegionObservation(t, database, "INFRA", answered, legion.FieldWaitingOn,
		`{"kind":"ask","since":"2026-11-03T09:00:00Z","answeredAt":"2026-11-03T10:00:00Z"}`, ago(6))
	seedLegionObservation(t, database, "INFRA", person, legion.FieldWaitingOn,
		`{"kind":"gate","since":"`+asked+`"}`, ago(6))
	waited := ago(2)
	parent, openChild := seedAwaitingChildrenTree(t, database, now, waited)
	seedLegionObservation(t, database, "INFRA", legion.AdmissionKey, legion.FieldAdmission, fmt.Sprintf(`{
		"cap": 4,
		"active": [%q],
		"waiting": [%q, %q, %q],
		"blocked": [{"issue": %q, "blockedBy": [%q]}, {"issue": %q, "blockedBy": [%q]}]
	}`, held, answered, ready, back, blocked, "INFRA-99", parent, openChild), ago(3))
	seedLegionRead(t, database, "INFRA", ago(0.01), "")

	board := legionBoardOf(t, handler, "INFRA")
	for key, want := range map[string]string{
		answered: legion.WaitingReady,
		ready:    legion.WaitingReady,
		back:     legion.WaitingSlot,
		blocked:  legion.WaitingBlocked,
		person:   legion.WaitingPerson,
		parent:   legion.WaitingBlocked,
	} {
		card := legionCard(t, board, key)
		if card.Waiting == nil || card.Waiting.Reason != want {
			t.Errorf("%s (%s) waits for %v, want %s", key, card.Title, card.Waiting, want)
		}
	}
	if card := legionCard(t, board, held); card.Waiting != nil {
		t.Errorf("an issue at work in its slot waits for %+v, want nothing", *card.Waiting)
	}
	// The issue the line names that has started its work keeps its phase's column, and its place
	// in the line is on its card: that place is what makes its wait the `slot` one.
	if card := legionCard(t, board, back); card.WaitingPlace == nil || *card.WaitingPlace != 3 {
		t.Errorf("the working issue's place in the line = %v, want 3", card.WaitingPlace)
	}
	if got := legionColumnKeys(t, board, legion.ColumnImplementing); !slices.Equal(got, []string{back, held}) {
		t.Errorf("the implementing column holds %v, want the two issues at that phase", got)
	}
	// Every card the daemon's line names, every card of the Queue column and every card waiting
	// on a person or on its children says why it waits, since when, and what holds it.
	reached := map[string]int{}
	for _, column := range board.Columns {
		for _, card := range column.Cards {
			if card.WaitingPlace == nil && column.ID != legion.ColumnQueue && column.ID != legion.ColumnAwaiting &&
				column.ID != legion.ColumnAwaitingChildren {
				continue
			}
			if card.Waiting == nil {
				t.Errorf("%s is in the line or on the %s column and waits for nothing", card.Key, column.ID)
				continue
			}
			reached[card.Waiting.Reason]++
			if card.Waiting.Since == nil {
				t.Errorf("%s waits for %s since nothing, want the moment its wait began", card.Key, card.Waiting.Reason)
			}
			if !slices.Equal(card.Waiting.BlockedBy, card.BlockedBy) {
				t.Errorf("%s waits on %v, want the %v its card names as what holds it", card.Key, card.Waiting.BlockedBy, card.BlockedBy)
			}
		}
	}
	for _, reason := range []string{legion.WaitingReady, legion.WaitingSlot, legion.WaitingBlocked, legion.WaitingPerson} {
		if reached[reason] == 0 {
			t.Errorf("no card waits for %s, want the seeded one: the reasons the board reaches are %v", reason, reached)
		}
	}
	// What holds the blocked issue is on its wait, and a wait on a person is counted from when
	// the person was asked; every other wait from the phase entry.
	if card := legionCard(t, board, blocked); card.Waiting != nil &&
		!slices.Equal(card.Waiting.BlockedBy, []string{"INFRA-99"}) {
		t.Errorf("the blocked issue waits on %v, want INFRA-99", card.Waiting.BlockedBy)
	}
	if card := legionCard(t, board, person); card.Waiting != nil &&
		(card.Waiting.Since == nil || card.Waiting.Since.Format(time.RFC3339) != asked) {
		t.Errorf("the wait on a person began at %v, want the ask's %s", card.Waiting.Since, asked)
	}
	// Postgres keeps a time to the microsecond, so the entry read back is the seeded one within
	// less than a second.
	if card := legionCard(t, board, ready); card.Waiting != nil &&
		(card.Waiting.Since == nil || card.Waiting.Since.Sub(entered).Abs() > time.Second) {
		t.Errorf("the ready issue's wait began at %v, want its phase entry %s", card.Waiting.Since, entered)
	}
	// The parent stands in its own column, neither in the line nor in the Queue, holding no slot
	// and so no slot use, and it waits as blocked on its open child from the moment it entered
	// `awaiting_children`, which is its card's phase entry.
	if got := legionColumnKeys(t, board, legion.ColumnAwaitingChildren); !slices.Equal(got, []string{parent}) {
		t.Errorf("the awaiting_children column holds %v, want the parent %s alone", got, parent)
	}
	parentCard := legionCard(t, board, parent)
	if parentCard.WaitingPlace != nil || parentCard.Slot != nil || parentCard.SlotUse != nil {
		t.Errorf("the parent's card = %+v, want no place in the line, no slot and no slot use", parentCard)
	}
	if parentCard.Waiting != nil && !slices.Equal(parentCard.Waiting.BlockedBy, []string{openChild}) {
		t.Errorf("the parent waits on %v, want its open child %s", parentCard.Waiting.BlockedBy, openChild)
	}
	if parentCard.Waiting != nil && (parentCard.Waiting.Since == nil || parentCard.PhaseSince == nil ||
		!parentCard.Waiting.Since.Equal(*parentCard.PhaseSince) || parentCard.Waiting.Since.Sub(waited).Abs() > time.Second) {
		t.Errorf("the parent's wait began at %v and its phase at %v, want both the moment it entered awaiting_children, %s",
			parentCard.Waiting.Since, parentCard.PhaseSince, waited)
	}
}
