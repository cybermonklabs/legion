// legion_board.go serves GET /api/v1/projects/{key}/legion/board, served at the same path under
// /api/v2 too as a row of the INFRA-979 tree (OfINFRA979), one project's Legion board from
// what Dispatch recorded of its daemon (dispatch://INFRA-1077, dispatch://INFRA-3931), and the
// body the `legion` live view kind sends (live_frames.go's legionBoardView). No dashboard page
// draws it: the routes and the live view kind are all there is of it.
//
// The current state is read from what Dispatch holds, never from the daemon: the Legion intake
// (internal/dispatch/legion) records each value that moved, from the daemon's state events and
// from a whole read where the events cannot carry the state, and this reads the newest value of
// each field it recorded and when that value began (legion_current), the read of the daemon that
// readDaemonRead picks from legion_reads, and the project's issues. A board that called the daemon
// would read its whole state once per open page and once per event burst.
//
// Every flow number the board shows is a number of the event store's views, read through the
// server's telemetry reader (Deps.Telemetry) and never computed here: the segments and the stage
// visits of each issue a card shows, and the project's stage figures and issue-type summaries of
// the last seven days (legionBoardTelemetry). Each read is one project's, for the caller's projects
// (telemetry.Scope), so a card of a project the caller does not see carries no number. A
// deployment with no reader shows the current state alone and says "telemetry not configured"
// where the numbers would be; a read that fails says so in the same place, and the rest of the
// board is served.
//
// Two disciplines:
//
//   - The daemon's state is read loosely. Every fact here is a field legion/state.go observes, and
//     a field a daemon does not send is a field the board has no observation of. Nothing takes a
//     slot holder for a root: a card's tree is the daemon's own `tree` where a read carried one
//     (dispatch://INFRA-980 adds it) and the parent chain otherwise.
//   - The columns are the spec's, with Waiting on children for the phase dispatch://INFRA-3320
//     added and Verifying for the phase a merged issue waits in for its checks, in one ordered
//     list (legion.Columns), and a phase maps to exactly one of them. The board draws the columns
//     in that order and places a card through the waiting line's column rule (legion.WaitingLine,
//     legion.ColumnOf), which reads legion.PhaseColumns, itself read off it. The ids and that table
//     are the legion package's; the labels here are the view's. `verifying`, `awaiting_children`,
//     `awaiting_person` and `held` each have a column of their own here.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/poolguard"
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
// project the board shows, its header, its columns, the event store's numbers of its issues and
// its project, the settings its daemon reports, and when it was computed.
// The contracts package generates LegionBoardResponse from this Go type
// (packages/contracts/scripts/gen-api.ts).
type legionBoardResponse struct {
	Project string              `json:"project"`
	Header  legionBoardHeader   `json:"header"`
	Columns []legionBoardColumn `json:"columns"`
	// Telemetry is the board's flow numbers, every one a row of the event store's views as the
	// read answered it (legionBoardTelemetry).
	Telemetry legionBoardTelemetry `json:"telemetry"`
	// Settings is the settings the daemon reports, which hold no secret: the daemon's own bytes,
	// key by key, and {} until a read records them, so a project whose daemon has never answered
	// still has a board.
	Settings   map[string]json.RawMessage `json:"settings"`
	ComputedAt time.Time                  `json:"computed_at"`
}

// legionBoardTelemetryDays is the window of the project's numbers the board shows: the seven days
// up to the read.
const legionBoardTelemetryDays = 7

// legionBoardTelemetry is the board's flow numbers, each a row of one of the event store's views
// served as the read answered it, so Dispatch computes none of them:
//
//   - Segments, events.issue_segment_figures' rows of each card's issue: its time in each segment
//     of its stored timeline, an open segment's to the moment of the read.
//   - Stages, events.issue_stage_figures' rows of each card's issue: its visits of each stage, the
//     send-backs and repeat visits among them, and since when an open visit runs.
//   - StageStats and TypeSummaries, events.stage_stats' and events.issue_type_summaries' rows of
//     the board's project over Window, the seven days up to the read.
//
// The issue rows are read one project at a time, each card's issue under its key's project, and
// only for a project the caller sees (telemetry.Scope): a card of a project hidden from the caller
// carries no row here. State and Note say whether the numbers were read (telemetryStatusOf): a
// deployment with no reader is not_configured, with the note "telemetry not configured", and a
// read that failed is failed, with the error in its note; the four lists are then empty, and the
// rest of the board is served as it stands.
type legionBoardTelemetry struct {
	State         string                      `json:"state" enum:"configured,not_configured,failed"`
	Note          *string                     `json:"note"`
	Window        delivery.DeliveryWindowView `json:"window"`
	Segments      []telemetry.IssueSegment    `json:"segments" nullable:"false"`
	Stages        []telemetry.IssueStage      `json:"stages" nullable:"false"`
	StageStats    []telemetry.StageStat       `json:"stage_stats" nullable:"false"`
	TypeSummaries []telemetry.TypeSummary     `json:"type_summaries" nullable:"false"`
}

// legionBoardHeader is what the view's header shows: the slots in use against the cap, the P0
// holders, the live trees, the queue's length, and the last read of the daemon — when it was made,
// whether it succeeded and why it did not, as readDaemonRead picks them. SlotCap is null until a
// read records the daemon's admission block, Trees is 0 until a daemon that reports its live trees
// does (dispatch://INFRA-980), and ReadAt is null for a project whose daemon has never answered at
// all, which shows the board with empty columns.
//
// P0Holders is the daemon's own number of P0 holders, copied from the newest admission block
// Dispatch recorded, from a whole read of the daemon's state or from its state events
// (dispatch://INFRA-5636): a P0 issue holds its slot outside the cap, so this is what tells a
// reader why SlotsInUse can be more than SlotCap. The board counts none itself. It is null, never
// 0, where that block gives no number (a daemon before that change sends none) and where nothing
// has recorded a block: 0 would say no P0 issue holds a slot, which nothing recorded says.
type legionBoardHeader struct {
	SlotsInUse  int        `json:"slots_in_use"`
	SlotCap     *int       `json:"slot_cap"`
	P0Holders   *int       `json:"p0_holders"`
	Trees       int        `json:"trees"`
	QueueLength int        `json:"queue_length"`
	ReadAt      *time.Time `json:"read_at"`
	ReadOK      bool       `json:"read_ok"`
	ReadError   *string    `json:"read_error"`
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
// being when the issue entered the phase it is in, as far as Dispatch saw: the `phase` row's
// legion_current.changed_at, the moment the intake saw the phase take its value or first saw it
// (legion.Newest's ChangedAt) — the time in the phase the card shows, the one age the board shows
// without the event store.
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
// INVALID_PROJECT (legionProject). A project the caller does not see is 404 PROJECT_NOT_FOUND too
// (telemetryScope), before anything of its board is read, and the board's numbers are read for the
// projects the caller sees.
func (s *server) getLegionBoard(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	project, ok := s.legionProject(w, r)
	if !ok {
		return
	}
	scope, err := s.telemetryScope(r.Context(), r, project)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	now := s.clock().Now().UTC()
	population, err := s.readLegionBoard(r.Context(), project, scope.Visible, now)
	if err != nil {
		if errors.Is(err, legion.ErrNoSettings) {
			writeError(w, r, apicode.LegionNotConfigured, legionNotConfigured(requestAPIVersion(r)))
			return
		}
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, legionBoardCompute(population, now))
}

// legionBoardPopulation is every read one board answer makes: the project's Legion setting, the
// newest read of its daemon and the project's legion_current in one snapshot (readRecorded: the
// header, the cards and the issues the daemon reports), the project's own issues in Dispatch's
// rank order, the phase work of the issues its tree walk can climb onto that the daemon reports
// nothing of, and the event store's numbers of the cards it placed and of its project.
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
	// project's issues are read (placeCards): the issues whose numbers the answer carries.
	cards map[string][]legionBoardCard
	// telemetry is the event store's numbers the answer carries, as the read answered them
	// (readTelemetry).
	telemetry legionBoardTelemetry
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
//     walk climbs onto and the placing of the cards and their trees, less priority;
//   - priority, the read of what Dispatch holds of each issue the daemon reports (describe): its
//     title, its own priority, and the priority it resolves to with its source, from one row of
//     each in one statement, which runs once the two card reads have answered, since it reads the
//     issues the snapshot names, and before the rest of cards;
//   - telemetry, the reads of the event store's numbers (readTelemetry), which run once the cards
//     are placed, since they read the cards' issues;
//   - wait, the time every acquire of the shared pool that ended while the Postgres reads ran took
//     in all (pgxpool's AcquireDuration): each read's connections, the board's and any other
//     caller's in that span, so it bounds the board's own wait for its connections from above, and
//     it lies inside the other parts' times rather than beside them.
//
// A part the read did not reach is 0.
type legionBoardReadTimes struct {
	cards, priority, telemetry, wait time.Duration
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
	// issue's phase, when it began, its slot and the roles in a turn.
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

// readLegionBoard reads one project's board as of now, its numbers for a caller who sees the
// projects visible names (telemetry.Scope's Visible: the GET's caller's, telemetryScope, or the
// live view's subscribers', deliveryLiveSpec.visible). A project with no Legion setting is
// legion's ErrNoSettings, which the route answers 404 and the live hub refuses the subscription
// with. Nothing here computes a number: the current state is what Dispatch recorded, and every
// flow number is a row of the event store's views (readTelemetry).
func (s *server) readLegionBoard(ctx context.Context, project string, visible []string, now time.Time) (*legionBoardPopulation, error) {
	pool := s.deps.Store.Pool
	started := time.Now()
	if _, err := legion.GetSettings(ctx, pool, project); err != nil {
		return nil, err
	}
	population := &legionBoardPopulation{
		project: project, issues: map[string]*legionBoardIssue{}, parents: map[string]string{},
	}
	setting := time.Since(started)
	// Two reads depend on nothing before them, so they run side by side (poolguard.ReadSideBySide),
	// as the delivery population's independent reads do (delivery.go): the header's read of the
	// daemon with its legion_current in one snapshot (readRecorded: the header, the cards and the
	// issues the daemon reports), and the project's issues in rank order with the parent of each
	// (readIssues). Each writes only what is its own, its time among it: the snapshot fills
	// p.issues, and the read of the project's issues fills p.ranked and p.parents. The rest is one
	// chain after the two: what Dispatch holds of each issue the daemon reports, its title and its
	// own and resolved priorities from one row in one statement, which reads the issues the
	// snapshot names (describe); the phase work the tree walk climbs onto, since the walk climbs the
	// issues the daemon reports and the project's issues name; the cards, which stand in the trees
	// that walk places them in; and the event store's numbers of the cards' issues.
	acquired := pool.Stat().AcquireDuration()
	var recorded, listed time.Duration
	if err := poolguard.ReadSideBySide(ctx,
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
	population.times.cards = setting + max(recorded, listed) + time.Since(placing)
	population.times.wait = pool.Stat().AcquireDuration() - acquired
	reading := time.Now()
	population.readTelemetry(ctx, s.telemetry, visible, now)
	population.times.telemetry = time.Since(reading)
	return population, nil
}

// readTelemetry reads the board's numbers through reader for a caller who sees visible
// (legionBoardTelemetry): the project's stage figures and issue-type summaries over the seven days
// up to now, then the segments and the stage visits of the cards' issues, one project at a time,
// the board's own first, each statement keeping the rows of the projects visible names alone. A
// nil reader reads nothing and is not_configured. A read that fails ends the reads, keeps none of
// their rows, and is failed with its error; the board is served all the same, so the store being
// down costs the board its numbers and nothing else.
func (p *legionBoardPopulation) readTelemetry(ctx context.Context, reader *telemetry.Reader, visible []string, now time.Time) {
	since := now.AddDate(0, 0, -legionBoardTelemetryDays)
	numbers := legionBoardTelemetry{Window: delivery.DeliveryWindowView{From: since, To: now}}
	var err error
	if reader != nil {
		err = numbers.read(ctx, reader, p.project, visible, p.cardsByProject(), since, now)
	}
	if reader == nil || err != nil {
		numbers.Segments, numbers.Stages, numbers.StageStats, numbers.TypeSummaries = nil, nil, nil, nil
	}
	status := telemetryStatusOf(reader, err)
	numbers.State, numbers.Note = status.State, status.Note
	// Each list is empty rather than null where nothing was read, so a page reads one shape.
	numbers.Segments = nonNil(numbers.Segments)
	numbers.Stages = nonNil(numbers.Stages)
	numbers.StageStats = nonNil(numbers.StageStats)
	numbers.TypeSummaries = nonNil(numbers.TypeSummaries)
	p.telemetry = numbers
}

// read fills the numbers' lists through reader: the board project's window rows, then each card
// project's issue rows, cards naming that project's issues in the order the board draws them.
// Every statement takes a Scope of one project and the caller's projects, and its own filter
// (telemetry.Scope) is what keeps out a project visible does not name: a card of a hidden
// project's issue is read, and answers no row. A card whose key names no project is not read, as
// the store holds no row of it.
func (numbers *legionBoardTelemetry) read(ctx context.Context, reader *telemetry.Reader, project string, visible []string, cards map[string][]string, since, until time.Time) error {
	board := telemetry.Scope{Project: project, Visible: visible}
	var err error
	if numbers.StageStats, err = reader.StageStats(ctx, board, since, until); err != nil {
		return err
	}
	if numbers.TypeSummaries, err = reader.TypeSummaries(ctx, board, since, until); err != nil {
		return err
	}
	projects := slices.Sorted(maps.Keys(cards))
	if index := slices.Index(projects, project); index > 0 {
		projects = append(append([]string{project}, projects[:index]...), projects[index+1:]...)
	}
	for _, of := range projects {
		if !projectKeyPattern.MatchString(of) {
			continue
		}
		scope := telemetry.Scope{Project: of, Visible: visible}
		segments, err := reader.IssueSegments(ctx, scope, cards[of])
		if err != nil {
			return err
		}
		stages, err := reader.IssueStages(ctx, scope, cards[of])
		if err != nil {
			return err
		}
		numbers.Segments = append(numbers.Segments, segments...)
		numbers.Stages = append(numbers.Stages, stages...)
	}
	return nil
}

// nonNil is rows, or an empty list where rows is nil.
func nonNil[T any](rows []T) []T {
	if rows == nil {
		return []T{}
	}
	return rows
}

// cardsByProject is the key of every card the board draws, by the key's project
// (legionProjectOf), each project's in the order the board draws its columns: the issues whose
// segments and stage visits the answer carries.
func (p *legionBoardPopulation) cardsByProject() map[string][]string {
	keys := map[string][]string{}
	for _, column := range legion.Columns {
		for _, card := range p.cards[column.ID] {
			project := legionProjectOf(card.Key)
			keys[project] = append(keys[project], card.Key)
		}
	}
	return keys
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
		issue.state.Observe(one.Field, one.Value, one.ChangedAt)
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
// dirtyIssueLocked).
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
// answer draws (legionBoardCompute), whose issues are the ones whose numbers it carries
// (cardsByProject). It reads nothing and no clock, so the read places the cards once, before it
// reads those numbers.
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

// legionBoardCompute is the body of GET /api/v1/projects/{key}/legion/board and GET
// /api/v2/projects/{key}/legion/board for a population read for it. It reads nothing: the live
// hub answers the same body from the population it already holds, and now is only computed_at.
// The columns are the cards the read placed (placeCards), and the telemetry is the event store's
// numbers as the read answered them (readTelemetry), turned into the wire shape and nothing more.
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
	// The block is an object, empty rather than null, so a page reads one shape whether or not a
	// read has recorded it.
	settings := p.settings
	if settings == nil {
		settings = map[string]json.RawMessage{}
	}
	return legionBoardResponse{
		Project: p.project, Header: header, Columns: columns, Telemetry: p.telemetry,
		Settings: settings, ComputedAt: now,
	}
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
