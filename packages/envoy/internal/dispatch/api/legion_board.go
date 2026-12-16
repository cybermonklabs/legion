// legion_board.go serves GET /api/v1/projects/{key}/legion/board, served at the same path under
// /api/v2 too as a row of the INFRA-979 tree (OfINFRA979), one project's Legion board from
// what Dispatch recorded of its daemon (dispatch://INFRA-1077, dispatch://INFRA-3931), and the
// body the `legion` live view kind sends (live_frames.go's legionBoardView). No dashboard page
// draws it: the routes and the live view kind are all there is of it.
//
// The answer is read from what Dispatch holds, never from the daemon: the Legion intake
// (internal/dispatch/legion) records each value that moved, from the daemon's state events and
// from a whole read where the events cannot carry the state, and this reads the newest value of
// each field it recorded, the read of the daemon that readDaemonRead picks from legion_reads, and
// the project's issues. A board that called the daemon would read its whole state once per open
// page and once per event burst.
//
// The per-issue facts the answer carries are read and never computed. issue_facts holds one row
// per issue Legion worked, written by the facts consumer (internal/dispatch/legionfacts), and the
// board serves as they stand the rows of every open issue and of every issue it shows: the issue
// of each card and every issue of a tree a card stands in. A board that computed them would read
// the whole metrics population once per open page, which is what the stored rows exist to
// prevent, and a board that served every row of the project would grow with every issue its
// Legion work ever covered; a closed issue is in the answer only through a tree the board shows.
//
// Two disciplines, as in the metrics package:
//
//   - The daemon's state is read loosely. Every fact here is a field legion/state.go observes, and
//     a field a daemon does not send is a field the board has no observation of. Nothing takes a
//     slot holder for a root: a card's tree is the daemon's own `tree` where a read carried one
//     (dispatch://INFRA-980 adds it) and the parent chain otherwise.
//   - The columns are the spec's, with Waiting on children for the phase dispatch://INFRA-3320
//     added and Verifying for the phase a merged issue waits in for its checks, in one ordered
//     list (legion.Columns), and a phase maps to exactly one of them. The board and the Legion
//     facts both read legion.Columns: the board draws the columns in its order and places a card
//     through the waiting line's column rule (legion.WaitingLine, legion.ColumnOf), which reads
//     legion.PhaseColumns, itself read off it. The ids and that table are the legion package's,
//     since the per-issue facts read them with no card to hand; the labels here are the view's.
//     `verifying`, `awaiting_children`, `awaiting_person` and
//     `held` each have a column of their own here, and metric 2's "no role" bar holds those same
//     four phases (legion/metrics' bars, which list them themselves; the plan's D11).
package api

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/legionfacts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// legionBoardColumnLabels is the label the view shows over each column of the board, by the
// column's id. The board draws every column of legion.Columns, left to right, in every answer,
// empty where nothing is in it, so a page draws the board from the body alone.
var legionBoardColumnLabels = map[string]string{
	legion.ColumnQueue:            "Queue",
	legion.ColumnDesign:           "Design",
	legion.ColumnPlanning:         "Planning",
	legion.ColumnImplementing:     "Implementing",
	legion.ColumnTesting:          "Testing",
	legion.ColumnReviewing:        "Reviewing",
	legion.ColumnStep:             "Deployment step",
	legion.ColumnAccepting:        "Accepting",
	legion.ColumnRetro:            "Retro",
	legion.ColumnMerging:          "Merging",
	legion.ColumnVerifying:        "Verifying",
	legion.ColumnAwaitingChildren: "Waiting on children",
	legion.ColumnAwaiting:         "Waiting on a person",
	legion.ColumnHeld:             "Held",
}

// legionNotConfigured is the refusal of a Legion board read for a project that names no daemon,
// whichever route or live view asked (getLegionBoard, the live hub's worker), naming the write
// of the version that answers: PUT <version>/projects/{key}/legion/daemon. The live socket,
// which no version serves, names /api/v2's, the version that outlives /api/v1, as
// deliveryNotConfigured does.
func legionNotConfigured(version apiVersion) string {
	return "this project has no Legion daemon; set one through PUT " + versionPrefix(version) + "/projects/{key}/legion/daemon"
}

// legionBoardResponse is GET /api/v1/projects/{key}/legion/board and GET
// /api/v2/projects/{key}/legion/board, one row served in both versions (OfINFRA979): the
// project the board shows, its header, its columns, the stored facts of its issues, the settings
// its daemon reports, and when it was computed.
// The contracts package generates LegionBoardResponse from this Go type
// (packages/contracts/scripts/gen-api.ts).
type legionBoardResponse struct {
	Project string              `json:"project"`
	Header  legionBoardHeader   `json:"header"`
	Columns []legionBoardColumn `json:"columns"`
	// Issues is the stored facts of every open issue with Legion phase work and of every issue
	// the board shows, by issue key: the issue of every card, and every issue of a tree a card
	// stands in (whose stored root is that card's tree), open or closed, whatever its hours are,
	// the issues of such a tree that are on no card included, and an open issue on no card in no
	// shown tree, one in backlog or icebox, as well, since no other route serves an open issue's
	// facts. A closed issue the board does not show carries no entry. An issue whose row is not
	// written yet carries none either.
	Issues map[string]legionBoardFacts `json:"issues"`
	// Settings is the settings the daemon reports, which hold no secret: the daemon's own bytes,
	// key by key, and {} until a read records them, so a project whose daemon has never answered
	// still has a board.
	Settings   map[string]json.RawMessage `json:"settings"`
	ComputedAt time.Time                  `json:"computed_at"`
}

// legionBoardFacts is one issue's stored Legion facts on the wire: the issue_facts row
// legionfacts.Row holds, less the project the board names and the issue the map is keyed by,
// closed at the moment of the read (legionfacts.Row.At). Every value is the one the facts
// consumer computed and stored, and the one thing the board adds to any of them is the growth
// of the facts that still grow, from the newest input they read to the moment of the read, which
// is what the computation itself answers at that moment: an open issue's, and the slot hours of a
// closed issue for a slot it never gave up.
//
//   - OpenedAt is when the issue was opened.
//   - ClosedAt is when it closed, null while it is open.
//   - HoursByPhase is the hours it spent in each board column, by column id, a column with no
//     hours left out.
//   - WorkHours is its work time to merge, less the time it stood in backlog or icebox, queued and
//     out of the workflow before its close.
//   - ReviewRounds is how many times a reviewer sent its work back.
//   - RootKey is the root of its tree.
//   - TreeDepth is how far below that root it stands, 0 for the root itself.
//   - SlotHours is how long it held an admission slot of its own.
//   - WaitingReason is why it waits, "" where it waits for nothing.
//   - WorkFirstAt and WorkLastAt are the first and the last moment of its measured work, null
//     until it has some; the last is the moment of the read while a bar of it is still open.
//   - UpdatedAt is when its row was written, which the header's facts_updated_at is the oldest
//     of.
//   - AsOf is the moment the values are of, for an entry whose values grow: the moment of the
//     read, which the read grew them to (legionfacts.Row.At). It is null for an entry whose values
//     stand still, which are its values at any clock.
//   - Growth is how fast each value that grows after AsOf grows (legionBoardGrowth), so a holder
//     of the entry gives each at its own clock as the read does: the value plus its rate times the
//     hours from AsOf to that clock. It is null where AsOf is: a closed issue's entry, but for a
//     slot it never gave up, and an open issue's whose every value stands still.
//
// Both are null where nothing grows, as the board's other optional fields are (ClosedAt), because
// most entries are closed issues' and each closed row's AsOf is a moment of its own, which
// compression does not fold: carried on every entry, the two took the body of a project of
// INFRA's size past the 300 KB compressed a first payload may reach
// (dispatch://INFRA-979/spec#b-r14).
type legionBoardFacts struct {
	OpenedAt      time.Time          `json:"opened_at"`
	ClosedAt      *time.Time         `json:"closed_at"`
	HoursByPhase  map[string]float64 `json:"hours_by_phase"`
	WorkHours     float64            `json:"work_hours"`
	ReviewRounds  int                `json:"review_rounds"`
	RootKey       string             `json:"root_key"`
	TreeDepth     int                `json:"tree_depth"`
	SlotHours     float64            `json:"slot_hours"`
	WaitingReason string             `json:"waiting_reason"`
	WorkFirstAt   *time.Time         `json:"work_first_at"`
	WorkLastAt    *time.Time         `json:"work_last_at"`
	UpdatedAt     time.Time          `json:"updated_at"`
	AsOf          *time.Time         `json:"as_of"`
	Growth        *legionBoardGrowth `json:"growth"`
}

// legionBoardGrowth is how fast each value of an entry grows after its as_of, by the entry's own
// field names: hours an hour for the work time, the slot hours and the hours of each column (a
// column whose hours stand still left out), and for the last moment of measured work how fast it
// moves with the clock, 1 while a bar is still open and 0 where it stands. It is
// metrics.GrowthRates with JSON names, converted from it, and an entry carries one only where a
// rate is not 0 (legionBoardGrowthOf).
type legionBoardGrowth struct {
	HoursByPhase map[string]float64 `json:"hours_by_phase"`
	WorkHours    float64            `json:"work_hours"`
	SlotHours    float64            `json:"slot_hours"`
	WorkLastAt   float64            `json:"work_last_at"`
}

// legionBoardGrowthOf is a read row's as_of and growth on the wire: where a value the entry
// carries grows (metrics.GrowthRates.Grows), the moment the read closed the row at
// (legionfacts.Row.At) and the rates the row stores of the entry's values, which metrics.Growth's
// Rates names; and null for both where none grows.
func legionBoardGrowthOf(row legionfacts.Row) (*time.Time, *legionBoardGrowth) {
	rates := row.Growth.Rates()
	if !rates.Grows() {
		return nil, nil
	}
	growth := legionBoardGrowth(rates)
	if growth.HoursByPhase == nil {
		// {} rather than null, as the entry's own hours by column, so a page reads one shape.
		growth.HoursByPhase = map[string]float64{}
	}
	return legionFactTime(&row.AsOf), &growth
}

// mapRevisions is the revision of every issues entry, by issue key, which the live hub sends the
// map by (deliveryLiveMapReviser), and false for any other name: the board's other fields are
// sent whole. Each is deliveryLiveRevision's hash of the entry's kept values (appendKept), taken
// from the entry's typed values rather than from its encoding: a board of INFRA's size holds
// thousands of entries, and reading each back out of the body's encoding to drop its growing
// values and encode it again took about half of each of its recomputes.
func (b legionBoardResponse) mapRevisions(name string) (map[string]string, bool) {
	if name != "issues" {
		return nil, false
	}
	revisions := make(map[string]string, len(b.Issues))
	var form []byte
	for key, entry := range b.Issues {
		form = entry.appendKept(form[:0], key)
		revisions[key] = deliveryLiveRevision(form)
	}
	return revisions, true
}

// encodedMap is the issues map as the live hub writes the board's body (deliveryLiveMapReviser):
// each entry's own encoding (legionBoardFacts' MarshalJSON, the bytes json.Marshal writes of the
// entry) by issue key, none for a nil map, and the board with its issues left out, whose
// json.Marshal is every other field of the body. A board of INFRA's size holds thousands of
// entries, and encoding them inside json.Marshal of the whole board, then reading every top-level
// field and every entry back out of that encoding, took most of each recompute's encode stage:
// BenchmarkEncodeALegionBoardOfInfrasSize measured 357.5 ms an encode that way, 140.0 ms this
// way, and 194.6 ms this way with each entry encoded by encoding/json's reflection in place of its
// own MarshalJSON (2026-11-27, in a pod of two shared cores).
func (b legionBoardResponse) encodedMap() (string, []deliveryLiveEntry, any, error) {
	var entries []deliveryLiveEntry
	if b.Issues != nil {
		entries = make([]deliveryLiveEntry, 0, len(b.Issues))
	}
	for key, entry := range b.Issues {
		encoded, err := entry.MarshalJSON()
		if err != nil {
			return "", nil, nil, fmt.Errorf("encode the issues entry of %s: %w", key, err)
		}
		entries = append(entries, deliveryLiveEntry{key: key, raw: encoded})
	}
	rest := b
	rest.Issues = nil
	return "issues", entries, rest, nil
}

// appendKept appends to form the issue's key and every value of the entry its revision keeps,
// which is every value the entry carries but the two kinds that move with the clock: each value
// whose rate its growth carries, and its as_of, of which it keeps only whether it is null. A value
// that stands is kept, so a write that moves it moves the revision as its updated_at does. The
// growth goes first, rates and all, so the values after it are read by what it says; each string
// and map goes with its length, so no two sets of kept values write one form. A time is its
// instant, which is all its UTC encoding says.
func (f legionBoardFacts) appendKept(form []byte, key string) []byte {
	var rates legionBoardGrowth
	form = appendKeptString(form, key)
	form = appendKeptBool(form, f.AsOf != nil)
	form = appendKeptBool(form, f.Growth != nil)
	if f.Growth != nil {
		rates = *f.Growth
		form = appendKeptHours(form, rates.HoursByPhase, nil)
		form = appendKeptFloat(form, rates.WorkHours)
		form = appendKeptFloat(form, rates.SlotHours)
		form = appendKeptFloat(form, rates.WorkLastAt)
	}
	form = appendKeptTime(form, f.OpenedAt)
	form = appendKeptMoment(form, f.ClosedAt)
	form = appendKeptHours(form, f.HoursByPhase, rates.HoursByPhase)
	if rates.WorkHours == 0 {
		form = appendKeptFloat(form, f.WorkHours)
	}
	form = binary.AppendVarint(form, int64(f.ReviewRounds))
	form = appendKeptString(form, f.RootKey)
	form = binary.AppendVarint(form, int64(f.TreeDepth))
	if rates.SlotHours == 0 {
		form = appendKeptFloat(form, f.SlotHours)
	}
	form = appendKeptString(form, f.WaitingReason)
	form = appendKeptMoment(form, f.WorkFirstAt)
	if rates.WorkLastAt == 0 {
		form = appendKeptMoment(form, f.WorkLastAt)
	}
	return appendKeptTime(form, f.UpdatedAt)
}

// appendKeptHours appends the hours of each column of hours that growing gives no rate, by
// column id in order, after how many they are.
func appendKeptHours(form []byte, hours, growing map[string]float64) []byte {
	// The board has thirteen columns, so the ids sort on the stack.
	var held [16]string
	columns := held[:0]
	for column := range hours {
		if growing[column] == 0 {
			columns = append(columns, column)
		}
	}
	slices.Sort(columns)
	form = binary.AppendUvarint(form, uint64(len(columns)))
	for _, column := range columns {
		form = appendKeptString(form, column)
		form = appendKeptFloat(form, hours[column])
	}
	return form
}

// appendKeptString appends s after its length.
func appendKeptString(form []byte, s string) []byte {
	return append(binary.AppendUvarint(form, uint64(len(s))), s...)
}

// appendKeptBool appends set as one byte.
func appendKeptBool(form []byte, set bool) []byte {
	if set {
		return append(form, 1)
	}
	return append(form, 0)
}

// appendKeptFloat appends value's 64 bits, which differ wherever two values' encodings do.
func appendKeptFloat(form []byte, value float64) []byte {
	return binary.LittleEndian.AppendUint64(form, math.Float64bits(value))
}

// appendKeptTime appends at's instant: its second and its nanosecond.
func appendKeptTime(form []byte, at time.Time) []byte {
	return binary.AppendUvarint(binary.AppendVarint(form, at.Unix()), uint64(at.Nanosecond()))
}

// appendKeptMoment appends whether at is set, and its instant where it is.
func appendKeptMoment(form []byte, at *time.Time) []byte {
	if at == nil {
		return appendKeptBool(form, false)
	}
	return appendKeptTime(appendKeptBool(form, true), *at)
}

// legionBoardHeader is what the view's header shows: the slots in use against the cap, the P0
// holders, the live trees, the queue's length, the last read of the daemon — when it was made,
// whether it succeeded and why it did not, as readDaemonRead picks them — and how fresh the stored
// facts are. SlotCap is null until a read records the daemon's admission block, Trees is 0 until a
// daemon that reports its live trees does (dispatch://INFRA-980), and ReadAt is null for a project
// whose daemon has never answered at all, which shows the board with empty columns.
//
// P0Holders is the daemon's own number of P0 holders, copied from the newest admission block
// Dispatch recorded, from a whole read of the daemon's state or from its state events
// (dispatch://INFRA-5636): a P0 issue holds its slot outside the cap, so this is what tells a
// reader why SlotsInUse can be more than SlotCap. The board counts none itself. It is null, never
// 0, where that block gives no number (a daemon before that change sends none) and where nothing
// has recorded a block: 0 would say no P0 issue holds a slot, which nothing recorded says.
//
// The two facts fields are read apart, the first of this project's own rows and the second of the
// deployment's one consumer, so a reader can tell a project with no Legion work (rows: none,
// cursor: an age) from a deployment whose consumer has never run (rows: none, cursor: null).
type legionBoardHeader struct {
	SlotsInUse  int        `json:"slots_in_use"`
	SlotCap     *int       `json:"slot_cap"`
	P0Holders   *int       `json:"p0_holders"`
	Trees       int        `json:"trees"`
	QueueLength int        `json:"queue_length"`
	ReadAt      *time.Time `json:"read_at"`
	ReadOK      bool       `json:"read_ok"`
	ReadError   *string    `json:"read_error"`
	// FactsUpdatedAt is the oldest updated_at of the stored rows this answer served, which are the
	// rows of the issues the map carries (Issues: the open issues and the issues the board shows)
	// and not every row the project holds, null where it served none.
	FactsUpdatedAt *time.Time `json:"facts_updated_at"`
	// FactsCursorAgeSeconds is the facts consumer's age (legionfacts.CursorAge), measured when the
	// board was read: the time since its last pass ran, or since a pass last read the delivery
	// change log to its end, whichever is older, so a pass catching up a backlog of changes reads
	// as old as its last read of the whole log; null where the consumer holds no cursor row at
	// all. It is of the deployment's one consumer and not of this project, so it says how fresh
	// the facts are and never whether this project has any.
	FactsCursorAgeSeconds *int `json:"facts_cursor_age_seconds"`
}

// legionBoardColumn is one column: its id, the label the view shows, and its cards in the order
// the view draws them. ID is one of the fourteen columns, in the order legion.Columns lists them;
// the enum is what makes the generated type carry that set rather than a bare string.
type legionBoardColumn struct {
	ID    string            `json:"id" enum:"queue,design,planning,implementing,testing,reviewing,step,accepting,retro,merging,verifying,awaiting_children,awaiting_person,held"`
	Label string            `json:"label"`
	Cards []legionBoardCard `json:"cards"`
}

// legionBoardCard is one issue on the board. Key, Title and Priority come from Dispatch's own
// issues table, joined on the daemon's key (the plan's D13; the daemon's state carries none of the
// three), and so do ResolvedPriority and PriorityFrom, as the issue read resolves them. Phase,
// PhaseSince, Slot, Roles and WaitingOn are the newest observations of that issue, PhaseSince
// being when the phase it is in was first recorded — the time in the phase the card shows.
// BlockedBy names the issues a blocker link holds it on; for a parent in
// `awaiting_children` it names the open children the daemon lists it as blocked on, not blocker
// links. Children counts the issues of its tree that its tree has not started, which are on no
// card of their own. The card carries no CI verdict: the daemon's state has none since
// cybermonklabs/legion#2539, and a verdict row a read wrote before then is read by nothing.
type legionBoardCard struct {
	Key      string `json:"key"`
	Title    string `json:"title"`
	Priority *int   `json:"priority"`
	// ResolvedPriority and PriorityFrom are the issue's (model.Issue's), null for an issue
	// Dispatch does not hold.
	ResolvedPriority *int       `json:"resolved_priority"`
	PriorityFrom     *string    `json:"priority_from"`
	Phase            string     `json:"phase"`
	PhaseSince       *time.Time `json:"phase_since"`
	Slot             *int       `json:"slot"`
	// WaitingPlace is the issue's place in the daemon's waiting line, from 1; null for an issue
	// the line does not name.
	WaitingPlace *int             `json:"waiting_place"`
	Roles        []string         `json:"roles"`
	BlockedBy    []string         `json:"blocked_by"`
	Needs        []string         `json:"needs"`
	WaitingOn    *legionBoardWait `json:"waiting_on"`
	// SlotUse is what the slot this issue holds of its own is used for (legion.SlotUse); null for
	// an issue holding no slot of its own.
	SlotUse *string `json:"slot_use"`
	// Waiting is why the issue waits, since when, and the issues a blocker link holds it on, or
	// a parent's open children (legion.CardWaiting); null for an issue that waits for nothing.
	Waiting  *legionBoardWaiting `json:"waiting"`
	Tree     string              `json:"tree"`
	Children int                 `json:"children"`
}

// legionBoardWait is what a root in `awaiting_person` waits on, as the daemon recorded it: the
// kind of wait (`ask`, `gate`, or whatever a later daemon names), when it began, and when a person
// answered it. An answered root keeps the slot it held and stands in the queue until the pass
// that resumes it.
type legionBoardWait struct {
	Kind       string     `json:"kind"`
	Since      *time.Time `json:"since"`
	AnsweredAt *time.Time `json:"answered_at"`
}

// legionBoardWaiting is why one card's issue waits, since when, and the issues that hold it, as
// the rule answered it (legion.CardWaiting): the ones a blocker link holds it on, or for a parent
// in `awaiting_children`, which waits as `blocked`, the open children its card names. Since is
// when the wait began: when the person was asked for a wait on a person, and the phase entry
// otherwise; null where neither was recorded.
type legionBoardWaiting struct {
	Reason    string     `json:"reason"`
	Since     *time.Time `json:"since"`
	BlockedBy []string   `json:"blocked_by"`
	Needs     []string   `json:"needs"`
}

// getLegionBoard answers GET /api/v1/projects/{key}/legion/board and GET
// /api/v2/projects/{key}/legion/board, the project its path names (R2, R26: everything of one
// project under a path). A project that names no daemon is 404 LEGION_NOT_CONFIGURED; a project
// whose daemon has never answered is answered the board with empty columns and the read's failure
// in its header; a project that does not exist is 404 PROJECT_NOT_FOUND, and a malformed key 400
// INVALID_PROJECT (legionProject).
func (s *server) getLegionBoard(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	project, ok := s.legionProject(w, r)
	if !ok {
		return
	}
	now := time.Now().UTC()
	population, err := s.readLegionBoard(r.Context(), project, now)
	if errors.Is(err, legion.ErrNoSettings) {
		writeError(w, r, apicode.LegionNotConfigured, legionNotConfigured(requestAPIVersion(r)))
		return
	}
	if err == nil {
		err = s.legionBoardCardsSeen(r, population)
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, legionBoardCompute(population, now))
}

// legionBoardCardsSeen holds the cards of p to the caller of r (callerViewer,
// legionBoardCardsSeenBy), after the read and before the compute.
func (s *server) legionBoardCardsSeen(r *http.Request, p *legionBoardPopulation) error {
	viewer, err := s.callerViewer(r)
	if err != nil {
		return err
	}
	return s.legionBoardCardsSeenBy(r.Context(), viewer, p)
}

// legionBoardCardsSeenBy holds the cards of p to viewer, read on ctx, after the read and before the
// compute, which the GET routes and the live hub share: the routes hold their caller's board, and
// the hub a view read under its subscriber's viewer. The sight gate, or the hub's own read, has
// held the viewer to the project; these are the values of a card that name an issue of any
// project. A card of a key the viewer may not read (issueKeysHiddenFrom), which a daemon reports
// when it runs an issue of another project, goes whole, as the observations leave out its rows
// (legionObservationsHeldFrom), and so does its stored facts row; a tree root the viewer may not
// read is the card's and the row's own key. A card whose resolved priority comes from an issue of
// a project the viewer does not see answers none, its source with it (priorityFromSeen), as the
// issue read answers that issue; and the issues that hold a card (blocked_by, needs, and waiting's
// two lists, which placeCards made from the same blocker links) name no issue of such a project,
// and no key no issue holds whose project prefix names such a project, as the issue read names
// none of its blockers, so a card waits on those it names alone. A viewer who sees every row reads
// the cards as they are, and pays no read.
func (s *server) legionBoardCardsSeenBy(ctx context.Context, viewer model.Viewer, p *legionBoardPopulation) error {
	if viewerSeesEveryRow(viewer) {
		return nil
	}
	named := []string{}
	for _, cards := range p.cards {
		for _, card := range cards {
			named = append(named, card.Key, card.Tree)
			if card.PriorityFrom != nil {
				named = append(named, *card.PriorityFrom)
			}
			named = append(append(named, card.BlockedBy...), card.Needs...)
			if card.Waiting != nil {
				named = append(append(named, card.Waiting.BlockedBy...), card.Waiting.Needs...)
			}
		}
	}
	for key, row := range p.facts {
		named = append(named, key, row.Tree)
	}
	hidden, err := issueKeysHiddenFrom(ctx, s.deps.Store.Pool, viewer, named)
	if err != nil {
		return err
	}
	// A priority's source is an issue the database holds, so the viewer sees it where it is not
	// hidden.
	seen := make(map[string]bool, len(named))
	for _, key := range named {
		seen[key] = !hidden[key]
	}
	// seenKeys is keys without each hidden from the viewer (issueKeysHiddenFrom), a new slice so a
	// list two fields share is not written through, and nil where keys is. A key no issue holds
	// whose prefix names no project hidden from the viewer, which the daemon may list, stays, as it
	// stays for every viewer.
	seenKeys := func(keys []string) []string {
		if keys == nil {
			return nil
		}
		kept := make([]string, 0, len(keys))
		for _, key := range keys {
			if !hidden[key] {
				kept = append(kept, key)
			}
		}
		return kept
	}
	for column, cards := range p.cards {
		cards = slices.DeleteFunc(cards, func(card legionBoardCard) bool { return hidden[card.Key] })
		for index := range cards {
			card := &cards[index]
			// A tree whose root the viewer may not read is the card's own, as the tree of an
			// issue under one of another project is (treeRoot).
			if hidden[card.Tree] {
				card.Tree = card.Key
			}
			card.ResolvedPriority, card.PriorityFrom = priorityFromSeen(card.ResolvedPriority, card.PriorityFrom, seen)
			card.BlockedBy, card.Needs = seenKeys(card.BlockedBy), seenKeys(card.Needs)
			if card.Waiting != nil {
				waiting := *card.Waiting
				waiting.BlockedBy, waiting.Needs = seenKeys(waiting.BlockedBy), seenKeys(waiting.Needs)
				card.Waiting = &waiting
			}
		}
		p.cards[column] = cards
	}
	// The stored facts the answer carries keep no row of a key the viewer may not read, and a
	// root it may not read is the row's own, as on the cards.
	for key, row := range p.facts {
		switch {
		case hidden[key]:
			delete(p.facts, key)
		case hidden[row.Tree]:
			row.Tree = key
			p.facts[key] = row
		}
	}
	return nil
}

// legionBoardPopulation is every read one board answer makes: the project's Legion setting, the
// newest read of its daemon and the project's legion_current in one snapshot (readRecorded: the
// header, the cards and the issues the daemon reports), the project's own issues in Dispatch's
// rank order, and the phase work of the issues its tree walk can climb onto that the daemon
// reports nothing of.
type legionBoardPopulation struct {
	project string
	// read is the header's read of the daemon (readDaemonRead), nil for a project whose daemon was
	// never read.
	read *legionBoardDaemonRead
	// admission is the daemon's admission block as the newest read recorded it, nil while no read
	// has recorded one: before the first read of a daemon, and for a daemon that sends none.
	admission *legion.Admission
	// settings is the daemon's own settings block as the newest read recorded it, nil while no
	// read has recorded one.
	settings map[string]json.RawMessage
	// issues is every issue the newest good read reported, by key, with what Dispatch holds of it
	// beside the observations (readCurrent, describe): the issues the board may show a card of.
	issues map[string]*legionBoardIssue
	// reported is legion.ReadCurrent's Reported: the daemon's half of treeNode's rule.
	reported map[string]string
	// parents is the parent Dispatch records for every issue of the project, the chain the tree
	// walk climbs: an issue the daemon reports nothing of can still be the Legion issue above one
	// it does (treeRoot).
	parents map[string]string
	// phaseWork is which of the issues the tree walk can climb onto that the daemon reports
	// nothing of carry Legion phase work, the other half of what makes an issue Legion's for the
	// walk (readPhaseWork); nil where the walk climbs onto none.
	phaseWork map[string]struct{}
	// cards is every card the board draws, by column id, placed once the daemon's state and the
	// project's issues are read (placeCards): what the stored facts the answer carries follow.
	cards map[string][]legionBoardCard
	// facts is the stored Legion facts the answer carries, by key, as the board's two reads of
	// them answered them at the moment of the read, joined (legionfacts.Join): the rows of the
	// open issues and of the issues the board shows, and no computation of this server's own.
	facts map[string]legionfacts.Row
	// cursorAge is the facts consumer's age (legionfacts.CursorAge, FactsCursorAgeSeconds), in
	// seconds, measured when this population was read; nil where the consumer holds no cursor row.
	cursorAge *int
	// ranked is the project's issue keys in Dispatch's rank order, read in that order, which is
	// the order sortByRank puts any set of this project's keys in.
	ranked []string
	// times is how long each part of the read took (legionBoardReadTimes), which the live hub's
	// recompute line reports and the GET route reads nothing of.
	times legionBoardReadTimes
}

// legionBoardReadTimes is how long each part of one board's read took (readLegionBoard), which
// the live hub's recompute line reports beside its read stage (deliveryRecomputeTimes), so a run
// whose reads slowed says which part the time went to:
//
//   - cards, the read of the project's Legion setting, the longer of the two reads the cards are
//     placed from, the daemon's newest read and observations (readRecorded) and the project's
//     issues (readIssues), which run side by side, and then the read of the phase work the tree
//     walk climbs onto and the placing of the cards and their trees: the board's reads before its
//     read of the closed rows, less priority;
//   - priority, the read of what Dispatch holds of each issue the daemon reports (describe): its
//     title, its own priority, and the priority it resolves to with its source, from one row of
//     each in one statement, which runs once the two card reads have answered, since it reads the
//     issues the snapshot names, and before the rest of cards;
//   - facts, the read of the closed rows of the trees and the cards the board shows
//     (legionfacts.ReadShownClosed), its statement and the scan of its rows, less its close of the
//     rows, which runs once the cards are placed;
//   - grow, that close, each closed row grown to the read's clock (legionfacts.Row.At), which
//     moves the slot hours of a slot a closed issue never gave up;
//   - open and openGrow, the same two parts of the read of the project's open rows
//     (legionfacts.ReadOpen), which names no card and so runs beside the two card reads;
//   - cursor, the read of the facts consumer's cursor age, which runs beside them too;
//   - wait, the time every acquire of the shared pool that ended while those reads ran took in all
//     (pgxpool's AcquireDuration): each read's connections, the board's and any other caller's
//     in that span, so it bounds the board's own wait for its connections from above, and it lies
//     inside the other parts' times rather than beside them.
//
// The two card reads, open with openGrow, and cursor run side by side, and priority, the rest of
// cards, then facts and grow, run one after the other once all four have answered, so the read
// lasts as long as the longest of the four and the rest after it, and the recompute line reports
// every part rather than a sum of parts that overlap. A part the read did not reach is 0.
type legionBoardReadTimes struct {
	cards, priority, facts, grow, open, openGrow, cursor, wait time.Duration
}

// legionBoardDaemonRead is the header's read of the daemon: when the newest record of it was made,
// whether it succeeded, and why it did not.
type legionBoardDaemonRead struct {
	at      time.Time
	ok      bool
	failure *string
}

// legionBoardIssue is one issue the board may show: the newest observation of each field the
// intake records, and the title, priority and parent Dispatch holds for the same key.
type legionBoardIssue struct {
	key string
	// state is the issue's newest observations, read through the one per-issue rule an issue's
	// own read takes them through (legion.IssueState), so a card and that read agree on the
	// issue's phase, its slot and the roles in a turn.
	state legion.IssueState
	// title, priority, resolvedPriority and priorityFrom are Dispatch's, read from the issue's one
	// row in one statement (describe), so the own priority and the resolved one are of one moment;
	// empty for an issue Dispatch does not hold. The parent Dispatch records is p.parents, which
	// holds every issue of the project and not only the ones the daemon reports, and the daemon's
	// `tree` is p.reported's.
	title            string
	priority         *int
	resolvedPriority *int
	priorityFrom     *string
}

// readLegionBoard reads one project's board as of now. A project with no Legion setting is
// legion's ErrNoSettings, which the route answers 404 and the live hub refuses the subscription
// with.
//
// The stored facts are those of every open issue and of every issue the board shows, and of no
// other (R22): the issue of each card and every issue of a tree a card stands in. They are two
// reads of three index reads that share no row, never the project's rows filtered after the read
// (legionfacts' ReadOpen and ReadShownClosed, whose plans their test records): the project's open
// rows through issue_facts_closed, which name no card, and once the cards are placed the closed
// rows of the trees by root through issue_facts_root and of the cards outside those trees by key
// through the primary key. So the read and the body follow the open work and what the daemon runs
// rather than the project's history. The two are transactions of their own, and an issue that
// closed or opened again between them stands in both: legionfacts.Join keeps its row with the
// newer updated_at, the row written last. Nothing here computes a fact: no metrics function is
// called and no population is held between calls. The one computation of the read is
// legionfacts.Row.At, which closes each part of an open issue still running at now, the moment the
// body is answered as of (legionBoardCompute).
func (s *server) readLegionBoard(ctx context.Context, project string, now time.Time) (*legionBoardPopulation, error) {
	pool := s.deps.Store.Pool
	started := time.Now()
	if _, err := legion.GetSettings(ctx, pool, project); err != nil {
		return nil, err
	}
	population := &legionBoardPopulation{
		project: project, issues: map[string]*legionBoardIssue{}, parents: map[string]string{},
	}
	setting := time.Since(started)
	// Four reads depend on nothing before them, so they run side by side (store.ReadSideBySide),
	// as the delivery population's independent reads do (delivery.go): the header's read of the
	// daemon with its legion_current in one snapshot (readRecorded: the header, the cards and the
	// issues the daemon reports), the project's issues in rank order with the parent of each
	// (readIssues), the project's open rows, which the answer carries whatever the cards are, and
	// the age of the consumer's oldest cursor, which says how recently it read its feeds. Each
	// writes only what is its own, its time among it: the snapshot fills p.issues, and the read of
	// the project's issues fills p.ranked and p.parents. The rest is one chain after the four: what
	// Dispatch holds of each issue the daemon reports, its title and its own and resolved
	// priorities from one row in one statement, which reads the issues the snapshot names
	// (describe); the phase work the tree walk climbs onto, since the walk climbs the issues the
	// daemon reports and the project's issues name; the cards, which stand in the trees that walk
	// places them in; and the closed rows of the trees and the cards the board shows. The
	// snapshot's transaction is its own, and each read of the facts opens a read-only transaction
	// of its own (legionfacts.ReadOpen, legionfacts.ReadShownClosed), never the snapshot's.
	acquired := pool.Stat().AcquireDuration()
	var recorded, listed time.Duration
	var open map[string]legionfacts.Row
	if err := store.ReadSideBySide(ctx,
		func(ctx context.Context) error {
			reading := time.Now()
			err := population.readRecorded(ctx, pool)
			recorded = time.Since(reading)
			return err
		},
		func(ctx context.Context) error {
			reading := time.Now()
			err := population.readIssues(ctx, pool)
			listed = time.Since(reading)
			return err
		},
		func(ctx context.Context) (err error) {
			reading := time.Now()
			open, population.times.openGrow, err = legionfacts.ReadOpen(ctx, pool, project, now)
			population.times.open = time.Since(reading) - population.times.openGrow
			return err
		},
		func(ctx context.Context) error {
			reading := time.Now()
			age, held, err := legionfacts.CursorAge(ctx, pool, now)
			population.times.cursor = time.Since(reading)
			if err != nil || !held {
				return err
			}
			seconds := int(age.Seconds())
			population.cursorAge = &seconds
			return nil
		},
	); err != nil {
		return nil, err
	}
	describing := time.Now()
	if err := population.describe(ctx, pool); err != nil {
		return nil, err
	}
	population.times.priority = time.Since(describing)
	placing := time.Now()
	if err := population.readPhaseWork(ctx, pool); err != nil {
		return nil, err
	}
	population.cards = population.placeCards()
	keys, roots := population.shown()
	population.times.cards = setting + max(recorded, listed) + time.Since(placing)
	reading := time.Now()
	closed, grow, err := legionfacts.ReadShownClosed(ctx, pool, project, keys, roots, now)
	if err != nil {
		return nil, err
	}
	population.times.grow, population.times.facts = grow, time.Since(reading)-grow
	population.facts = legionfacts.Join(open, closed)
	population.times.wait = pool.Stat().AcquireDuration() - acquired
	return population, nil
}

// readRecorded reads what the intake writes of the project — its legion_reads and its cursor, the
// header's (readDaemonRead), and its legion_current, the cards' and the walk's (readCurrent) — in
// one repeatable-read, read-only transaction, so the two answer one moment. The intake commits
// each legion_reads row with the observations it records, a batch of state events or a whole
// read, and two reads at two moments would still let a commit between them put the header of one
// record over the cards of another.
func (p *legionBoardPopulation) readRecorded(ctx context.Context, pool *store.Pool) error {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	read, err := readDaemonRead(ctx, tx, p.project)
	if err != nil {
		return err
	}
	p.read = read
	if err := p.readCurrent(ctx, tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// readDaemonRead is the newest read of project's daemon, the freshness the board's header and an
// issue's Legion read show, or nil for a project whose daemon was never read. It reads on the
// caller's transaction, so the read answers the moment that caller's other reads of what the
// Legion intake writes answer, and both callers take the read through this one statement. Its
// time is the newest legion_reads row's, the newest Dispatch wrote, by recorded_at and then id:
// a batch's read_at is the daemon's commit time and a whole read's is Dispatch's clock, so
// read_at does not order the two kinds. Its ok and its error are that row's too, except while
// the project's cursor owes a whole read (legion_event_cursors.read_owed) and the project has a
// whole read: they are then the newest whole read's, good or failed, so a batch applied after a
// failed read does not show a good read. A read owed after a good one, for a message that called
// for a read inside a minute of it, shows that good read's ok.
func readDaemonRead(ctx context.Context, tx pgx.Tx, project string) (*legionBoardDaemonRead, error) {
	var read legionBoardDaemonRead
	err := tx.QueryRow(ctx, `
		with newest as (
			select read_at, ok, error
			from legion_reads
			where project = $1
			order by recorded_at desc, id desc
			limit 1
		), owed as (
			select whole.ok, whole.error
			from legion_reads whole
			where whole.project = $1 and whole.kind = 'read'
			  and exists (select 1 from legion_event_cursors where project = $1 and read_owed)
			order by whole.recorded_at desc, whole.id desc
			limit 1
		)
		select newest.read_at, coalesce(owed.ok, newest.ok),
			case when owed.ok is null then newest.error else owed.error end
		from newest
		left join owed on true
	`, project).Scan(&read.at, &read.ok, &read.failure)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &read, nil
}

// readCurrent reads the project's legion_current through legion.ReadCurrent inside readRecorded's
// transaction, so the cards and the tree walk answer the snapshot the header does. Its Newest are
// the cards, and the project's own rows under legion.AdmissionKey (observeProject); its Reported
// is the walk's (treeNode).
func (p *legionBoardPopulation) readCurrent(ctx context.Context, tx pgx.Tx) error {
	current, err := legion.ReadCurrent(ctx, tx, p.project)
	if err != nil {
		return err
	}
	for _, one := range current.Newest {
		if one.IssueKey == legion.AdmissionKey {
			p.observeProject(one.Field, one.Value)
			continue
		}
		issue := p.issues[one.IssueKey]
		if issue == nil {
			issue = &legionBoardIssue{key: one.IssueKey}
			p.issues[one.IssueKey] = issue
		}
		issue.state.Observe(one.Field, one.Value, one.ObservedAt)
	}
	p.reported = current.Reported
	return nil
}

// observeProject takes one of the project's own newest observations: a value of another shape
// than the field is read as leaves the field unrecorded, since the daemon owns the wire shape.
func (p *legionBoardPopulation) observeProject(field string, value []byte) {
	switch field {
	case legion.FieldAdmission:
		p.admission = legion.AdmissionOf(value)
	case legion.FieldSettings:
		_ = json.Unmarshal(value, &p.settings)
	}
}

// readIssues reads the project's issue keys in Dispatch's rank order and records the parent of
// every one of them: the chain the tree walk climbs, whatever the daemon reports of each. It runs
// beside readRecorded, which fills p.issues, so it reads nothing of p.issues and writes only
// p.ranked and p.parents, which no read beside it touches; what Dispatch holds of the issues the
// daemon reports is read once both have answered (describe).
func (p *legionBoardPopulation) readIssues(ctx context.Context, pool *store.Pool) error {
	rows, err := pool.Query(ctx, `
		select key, coalesce(parent_key, '')
		from issues
		where project_key = $1
		order by rank asc, created_at asc, key asc
	`, p.project)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var key, parent string
		if err := rows.Scan(&key, &parent); err != nil {
			return err
		}
		p.ranked = append(p.ranked, key)
		p.parents[key] = parent
	}
	return rows.Err()
}

// describe puts on every issue of the project the daemon reported what Dispatch holds of it: its
// title, its own priority, and the priority it resolves to with its source
// (refs.IssuePriorityTerms), climbed from the reported issues alone (`subjects`), since only they
// carry a card. All four come from the issue's one row in one statement, as every issue read
// scans the resolved columns beside the own priority (refs.IssuePriorityColumns), so no write can
// put an own priority beside a resolved one of another moment. It runs once readRecorded, which
// fills p.issues, has answered, rather than inside readIssues, which runs beside it and so cannot
// name them: a climb from every issue of the project would walk every chain of the project on
// each read for the few issues the daemon reports. An issue the daemon reports that Dispatch does
// not hold keeps an empty title and null priorities: the board shows what the daemon says, and a
// card with no title is better than a card the reader never sees. An issue that resolves no
// priority keeps null in its resolved priority and its source, and a board whose daemon reports
// no issue reads nothing.
func (p *legionBoardPopulation) describe(ctx context.Context, pool *store.Pool) error {
	if len(p.issues) == 0 {
		return nil
	}
	rows, err := pool.Query(ctx, `
		with recursive subjects as (select unnest($2::text[]) as key), `+refs.IssuePriorityTerms+`
		select i.key, i.title, i.priority, `+refs.IssuePriorityColumns+`
		from issues i
		`+refs.IssuePriorityJoin+`
		where i.project_key = $1 and i.key = any($2)
	`, p.project, slices.Collect(maps.Keys(p.issues)))
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var key, title string
		var priority, resolved *int
		var from *string
		if err := rows.Scan(&key, &title, &priority, &resolved, &from); err != nil {
			return err
		}
		if issue := p.issues[key]; issue != nil {
			issue.title, issue.priority = title, priority
			issue.resolvedPriority, issue.priorityFrom = resolved, from
		}
	}
	return rows.Err()
}

// readPhaseWork reads which of the issues the tree walk can climb onto carry Legion phase work:
// the half of what makes an issue Legion's that the daemon's reports do not answer (treeNode). It
// runs after the daemon's observations and the project's issues are read, since the walk climbs
// what they read, and before the cards are placed, since placing them walks the trees.
//
// An issue the daemon reports is Legion's already, and the walk asks about any other only as the
// parent of an issue whose `tree` is empty (legion.TreeChain). The daemon names a tree for every
// issue it records (the daemon's api.Issue.Tree, dispatch://INFRA-980), so a board of such a
// daemon asks about none and this reads nothing. Where the walk can ask — an issue of a daemon
// from before that release, or an operator's claim, which stands in no tree — the walk is made
// once first with every such issue taken as Legion's, which climbs onto every one the real walk
// can reach and some it cannot, and only those are read (legion.PhaseWorkOf): an index read of
// those issues' own rows, whose answer for each is the one the whole log gives it.
func (p *legionBoardPopulation) readPhaseWork(ctx context.Context, pool *store.Pool) error {
	var climbed []string
	taken := map[string]bool{}
	climb := func(key string) (legion.TreeNode, bool) {
		node, known := p.treeNode(key)
		if known && !node.Legion {
			if !taken[key] {
				taken[key] = true
				climbed = append(climbed, key)
			}
			node.Legion = true
		}
		return node, known
	}
	// Every walk the board makes starts at an issue the daemon reports (placeCards' waiting line,
	// and card).
	for key := range p.issues {
		legion.TreeChain(key, climb)
	}
	if len(climbed) == 0 {
		return nil
	}
	work, err := legion.PhaseWorkOf(ctx, pool, climbed)
	if err != nil {
		return err
	}
	p.phaseWork = work
	return nil
}

// issueKeys is every issue the daemon reported, the issues the board may draw a card of, which is
// what the live hub marks its view dirty by on an issue's event (delivery_live_hub_intake.go's
// dirtyIssueLocked). The issues the answer carries only a stored row of are not among them: an
// event on such an issue moves the answer through the stored rows the facts consumer writes
// after it, its own and those of the issues whose tree it moved, and the change of each marks the
// board of its project at once (touchedBy's issue_facts arm), so a mark of the event itself would
// recompute a board whose answer had not moved yet.
func (p *legionBoardPopulation) issueKeys() map[string]struct{} {
	keys := make(map[string]struct{}, len(p.issues))
	for key := range p.issues {
		keys[key] = struct{}{}
	}
	return keys
}

// treeRoot is the issue's tree root, by the one walk that places an issue in a tree
// (legion.TreeRoot), which the metrics walk too. Where that walk stops, and why, is stated once
// in legion.TreeChain's doc.
//
// The walk knows every issue of the project (parents) and every issue the daemon reports
// (reported), each Legion's or not by legion.TreeNode's rule (treeNode), so a chain climbs
// through an issue that left the daemon's state, which carries no card. An issue of another
// project, which only a daemon that reports one brings here, is a root of its own.
func (p *legionBoardPopulation) treeRoot(key string) string {
	return legion.TreeRoot(key, p.treeNode)
}

// treeNode is what that walk reads of one issue: the daemon's `tree`, Dispatch's parent, and
// whether the issue is Legion's (legion.IsLegionIssue).
func (p *legionBoardPopulation) treeNode(key string) (legion.TreeNode, bool) {
	tree, reported := p.reported[key]
	parent, held := p.parents[key]
	if !reported && !held {
		return legion.TreeNode{}, false
	}
	return legion.TreeNode{Tree: tree, Parent: parent, Legion: legion.IsLegionIssue(key, p.reported, p.phaseWork)}, true
}

// lineIssue is what the waiting line reads of one issue the daemon reports (legion.LineIssue),
// and false for an issue the daemon reports nothing of, which is an issue the board draws no
// card for.
func (p *legionBoardPopulation) lineIssue(key string) (legion.LineIssue, bool) {
	issue := p.issues[key]
	if issue == nil {
		return legion.LineIssue{}, false
	}
	return legion.LineIssue{Phase: issue.state.Phase, Slot: issue.state.Slot}, true
}

// placeCards places every issue the daemon reports on the board, by column id: the cards the
// answer draws (legionBoardCompute), whose issues and trees are the ones whose stored facts it
// carries (shown). It reads nothing and no clock, so the read places the cards once, before it
// reads those facts.
//
// A card's column is the first of these that holds: the daemon's waiting line, in its own order,
// which the view does not re-sort (the spec's "Rule details": that order puts answered roots
// first, then follows Dispatch's rank); the issues a blocker link holds, after them in the Queue
// column — of both lists only the issues that have not started work, since an issue that has
// started keeps the column of its phase and carries its place in the line on its card, and no
// parent in `awaiting_children`; and otherwise the column its phase falls in. The daemon lists
// such a parent as blocked on its open children while one is open (dispatch://INFRA-3320, R11),
// but it waits on them and not on a slot: its card is in Waiting on children for the whole wait,
// naming its open children while the daemon lists them, and stays there after its last child
// closes until the pass that returns it (legion.ColumnOf). An issue the daemon reports in
// `admitted` that holds no slot and that neither list names is a child its tree has not started:
// it is on no card, and the nearest card above it in its tree counts it. Where no issue above it
// carries a card — its tree climbs through issues the daemon reports nothing of, or through
// issues whose phase is on no column — it is a card of its own, since a count on an issue the
// board shows nothing of is a count no reader can see. Where no read has recorded an admission
// block the waiting line is the same rule read for a reader that knows no line
// (legion.QueuedUnread), over Dispatch's rank order, which is the order the daemon's own line
// follows once a root's wait is answered.
//
// Every one of those answers is the waiting line's (legion.WaitingLine), which the stored
// per-issue facts read as well: the card and the stored row of one issue cannot disagree about
// the column it stands in or about why it waits.
func (p *legionBoardPopulation) placeCards() map[string][]legionBoardCard {
	cards := map[string][]legionBoardCard{}
	placed := map[string]bool{}
	line := legion.NewWaitingLine(legion.WaitingLineInput{
		Admission: p.admission, Issue: p.lineIssue, Tree: p.treeNode,
	})
	// The board's keys in the order it draws them, which is Dispatch's rank order, and the Queue
	// column's cards: the line's own order first, then the rest of the issues the column rule
	// queues, by rank.
	keys := p.sortedKeys()
	queued := line.Queue(keys)
	for _, key := range queued {
		placed[key] = true
	}

	// Every other issue the daemon reports, by its phase. An `admitted` issue holding no slot that
	// the queue does not name has not been started: it is counted on the nearest card above it,
	// and carries one of its own where there is none.
	uncarded := map[string]int{}
	for _, key := range keys {
		if placed[key] {
			continue
		}
		column := line.Column(key)
		if column == "" {
			if above := line.CountedOn(key); above != "" {
				uncarded[above]++
			}
			continue
		}
		cards[column] = append(cards[column], p.card(p.issues[key], line.BlockedBy(key), 0))
	}
	for _, key := range queued {
		cards[legion.ColumnQueue] = append(cards[legion.ColumnQueue], p.card(p.issues[key], line.BlockedBy(key), uncarded[key]))
	}
	for _, made := range cards {
		for index := range made {
			made[index].WaitingPlace = line.Place(made[index].Key)
		}
	}
	// A root's count is known only once every issue has been placed, so the cards already made
	// take theirs now.
	for column, made := range cards {
		if column == legion.ColumnQueue {
			continue
		}
		for index := range made {
			made[index].Children = uncarded[made[index].Key]
		}
	}

	// What each slot is used for and why each card waits: both read the whole board — a held
	// slot is idle until a child of its tree works, and a wait reads the card's place and its
	// column — so both are taken once every card is made and numbered.
	childWorks := map[string]bool{}
	for _, made := range cards {
		for _, card := range made {
			if card.Tree != card.Key && legion.ChildWork[card.Phase] {
				childWorks[card.Tree] = true
			}
		}
	}
	for column, made := range cards {
		for index := range made {
			card := &made[index]
			if use := legion.SlotUse(card.Phase, card.Roles, card.Slot, childWorks[card.Key]); use != "" {
				card.SlotUse = &use
			}
			card.Waiting = cardWaiting(card, column)
		}
	}
	return cards
}

// shown is the issues the board shows, whose stored facts its answer carries beside every open
// issue's (R22): the issue of every card, and the root of the tree each card stands in, every
// issue of which the board shows as well, its children on no card and those the daemon names
// nowhere among them, so legionfacts.ReadShownClosed reads a tree's closed rows by its root. Each
// is named once, in the order the board draws its columns.
func (p *legionBoardPopulation) shown() (keys, roots []string) {
	cards := 0
	for _, column := range legion.Columns {
		cards += len(p.cards[column.ID])
	}
	keys, roots = make([]string, 0, cards), make([]string, 0, cards)
	tree := make(map[string]bool, cards)
	for _, column := range legion.Columns {
		for _, card := range p.cards[column.ID] {
			keys = append(keys, card.Key)
			if !tree[card.Tree] {
				tree[card.Tree] = true
				roots = append(roots, card.Tree)
			}
		}
	}
	return keys, roots
}

// legionBoardCompute is the body of GET /api/v1/projects/{key}/legion/board and GET
// /api/v2/projects/{key}/legion/board for a population read for it. It reads nothing: the live
// hub answers the same body from the population it already holds, and now is only computed_at.
// The columns are the cards the read placed (placeCards), and the issues map is the stored rows
// the read answered, those of the open issues and of the issues the board shows, turned into the
// wire shape and nothing more.
func legionBoardCompute(p *legionBoardPopulation, now time.Time) legionBoardResponse {
	cards := p.cards
	columns := make([]legionBoardColumn, 0, len(legion.Columns))
	for _, column := range legion.Columns {
		made := cards[column.ID]
		if made == nil {
			made = []legionBoardCard{}
		}
		columns = append(columns, legionBoardColumn{ID: column.ID, Label: legionBoardColumnLabels[column.ID], Cards: made})
	}

	header := legionBoardHeader{QueueLength: len(cards[legion.ColumnQueue])}
	// Slots in use are the daemon's own count where it reports one. dispatch://INFRA-980 makes
	// admission.active list every issue that holds a slot, children included, so it is the
	// authority; before that release the daemon lists roots there and only a root carries a slot,
	// so the two agree. A read that recorded no admission block falls back to the issues whose own
	// slot Dispatch observed.
	if p.admission != nil && len(p.admission.Active) > 0 {
		header.SlotsInUse = len(p.admission.Active)
	} else {
		for _, issue := range p.issues {
			if issue.state.Slot != nil {
				header.SlotsInUse++
			}
		}
	}
	if p.admission != nil {
		header.SlotCap = p.admission.Cap
		// The daemon's own count, copied as it sent it: nil, and so null, where its block gives
		// none, never a 0 the board made up.
		header.P0Holders = p.admission.P0Holders
		// Trees is the live trees' roots, which only a daemon on dispatch://INFRA-980 reports; it
		// is 0 for an older one, where the view shows no tree count rather than a wrong one.
		header.Trees = len(p.admission.Trees)
	}
	if read := p.read; read != nil {
		at := read.at.UTC()
		header.ReadAt, header.ReadOK, header.ReadError = &at, read.ok, read.failure
	}
	// The stored facts as they were read, and how fresh they are: the oldest updated_at of the
	// rows this answer serves, which are the rows of the open issues and of the issues the board
	// shows (its cards' issues and every issue of their trees) and not every row of the project,
	// so a closed row of a tree the daemon no longer shows ages it no more; null where it serves
	// none; and the age the read measured of the consumer's oldest cursor.
	issues := make(map[string]legionBoardFacts, len(p.facts))
	for key, row := range p.facts {
		hours := row.PhaseHours
		if hours == nil {
			// A row whose work took no measured time carries {} rather than null, as the
			// settings block does, so a page reads one shape.
			hours = map[string]float64{}
		}
		asOf, growth := legionBoardGrowthOf(row)
		issues[key] = legionBoardFacts{
			OpenedAt: row.OpenedAt.UTC(), ClosedAt: legionFactTime(row.ClosedAt), HoursByPhase: hours,
			WorkHours: row.WorkHours, ReviewRounds: row.ReviewRounds, RootKey: row.Tree,
			TreeDepth: row.TreeDepth, SlotHours: row.SlotHours, WaitingReason: row.WaitingReason,
			WorkFirstAt: legionFactTime(row.WorkFirstAt), WorkLastAt: legionFactTime(row.WorkLastAt),
			UpdatedAt: row.UpdatedAt.UTC(), AsOf: asOf, Growth: growth,
		}
		if header.FactsUpdatedAt == nil || row.UpdatedAt.Before(*header.FactsUpdatedAt) {
			at := row.UpdatedAt.UTC()
			header.FactsUpdatedAt = &at
		}
	}
	header.FactsCursorAgeSeconds = p.cursorAge
	// The block is an object, empty rather than null, so a page reads one shape whether or not a
	// read has recorded it.
	settings := p.settings
	if settings == nil {
		settings = map[string]json.RawMessage{}
	}
	return legionBoardResponse{
		Project: p.project, Header: header, Columns: columns, Issues: issues,
		Settings: settings, ComputedAt: now,
	}
}

// legionFactTime is one of a stored row's optional moments on the wire: the same moment in UTC,
// so every time the board writes reads one way, and nil for a row that holds none.
func legionFactTime(at *time.Time) *time.Time {
	if at == nil {
		return nil
	}
	utc := at.UTC()
	return &utc
}

// card is one issue's card, with the issues holding it, as the admission block names them for it
// (the waiting line's BlockedBy, which takes them by legion.Admission.Blockers' rule, the one an
// issue's own read names them by), and the children of its tree that are on no card of their own.
func (p *legionBoardPopulation) card(issue *legionBoardIssue, blockedBy []string, children int) legionBoardCard {
	card := legionBoardCard{
		Key: issue.key, Title: issue.title, Priority: issue.priority,
		ResolvedPriority: issue.resolvedPriority, PriorityFrom: issue.priorityFrom, Phase: issue.state.Phase,
		Slot: issue.state.Slot, Roles: issue.state.Working(), BlockedBy: blockedBy,
		Tree: p.treeRoot(issue.key), Children: children,
	}
	// The wait the Legion intake recorded is the daemon's object as the issue's state holds it. The
	// card decodes it with legion.ParseWait, as the stored facts do, into the rule's own shape, and
	// nil where it names no kind or is not the shape it is read as; the body carries it as the view
	// reads it, the same three fields, and the waiting rule reads it back from there (cardWaiting).
	if wait, read := legion.ParseWait(issue.state.WaitingOn); read {
		card.WaitingOn = (*legionBoardWait)(wait)
	}
	model.NormalizeIssueDependencies(&card.BlockedBy, &card.Needs)
	if !issue.state.PhaseSince.IsZero() {
		since := issue.state.PhaseSince.UTC()
		card.PhaseSince = &since
	}
	return card
}

// cardWaiting is why one card's issue waits, in the shape the body carries. The rule is the
// legion package's, which reads plain values because the per-issue facts answer it with no card
// to hand (legion.CardWaiting); this is its one wire mapping. The wait it reads is the one the
// card was made from, never a second read of the issue.
func cardWaiting(card *legionBoardCard, column string) *legionBoardWaiting {
	waiting := legion.CardWaiting(legion.WaitingInput{
		Phase: card.Phase, Column: column, WaitingPlace: card.WaitingPlace,
		BlockedBy: card.BlockedBy, PhaseSince: card.PhaseSince, WaitingOn: (*legion.Wait)(card.WaitingOn),
	})
	if waiting == nil {
		return nil
	}
	return &legionBoardWaiting{
		Reason: waiting.Reason, Since: waiting.Since,
		BlockedBy: waiting.BlockedBy, Needs: waiting.BlockedBy,
	}
}

// sortedKeys is every issue the daemon reported, in Dispatch's rank order, with the issues
// Dispatch does not hold after them by key, so one state always makes one board.
func (p *legionBoardPopulation) sortedKeys() []string {
	keys := slices.Collect(maps.Keys(p.issues))
	p.sortByRank(keys)
	return keys
}

// sortByRank orders keys by Dispatch's rank, the order readIssues read them in, and puts an issue
// Dispatch does not hold after the rest, by key.
func (p *legionBoardPopulation) sortByRank(keys []string) {
	rank := make(map[string]int, len(p.ranked))
	for index, key := range p.ranked {
		rank[key] = index
	}
	slices.SortFunc(keys, func(a, b string) int {
		ra, hasA := rank[a]
		rb, hasB := rank[b]
		switch {
		case hasA && hasB:
			return ra - rb
		case hasA:
			return -1
		case hasB:
			return 1
		default:
			return strings.Compare(a, b)
		}
	})
}
