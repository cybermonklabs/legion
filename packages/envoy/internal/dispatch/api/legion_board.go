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

func legionNotConfigured(version apiVersion) string {
	return "this project has no Legion daemon; set one through PUT " + versionPrefix(version) + "/projects/{key}/legion/daemon"
}

type legionBoardResponse struct {
	Project    string                     `json:"project"`
	Header     legionBoardHeader          `json:"header"`
	Columns    []legionBoardColumn        `json:"columns"`
	Telemetry  legionBoardTelemetry       `json:"telemetry"`
	Settings   map[string]json.RawMessage `json:"settings"`
	ComputedAt time.Time                  `json:"computed_at"`
}

const legionBoardTelemetryDays = 7

type legionBoardTelemetry struct {
	State         string                      `json:"state" enum:"configured,not_configured,failed"`
	Note          *string                     `json:"note"`
	Window        delivery.DeliveryWindowView `json:"window"`
	Segments      []telemetry.IssueSegment    `json:"segments" nullable:"false"`
	Stages        []telemetry.IssueStage      `json:"stages" nullable:"false"`
	StageStats    []telemetry.StageStat       `json:"stage_stats" nullable:"false"`
	TypeSummaries []telemetry.TypeSummary     `json:"type_summaries" nullable:"false"`
}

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

type legionBoardColumn struct {
	ID    string            `json:"id" enum:"queue,design,planning,implementing,testing,reviewing,step,accepting,retro,merging,verifying,awaiting_children,awaiting_person,held"`
	Label string            `json:"label"`
	Cards []legionBoardCard `json:"cards"`
}

type legionBoardCard struct {
	Key              string              `json:"key"`
	Title            string              `json:"title"`
	Priority         *int                `json:"priority"`
	ResolvedPriority *int                `json:"resolved_priority"`
	PriorityFrom     *string             `json:"priority_from"`
	Phase            string              `json:"phase"`
	PhaseSince       *time.Time          `json:"phase_since"`
	Slot             *int                `json:"slot"`
	WaitingPlace     *int                `json:"waiting_place"`
	Roles            []string            `json:"roles"`
	BlockedBy        []string            `json:"blocked_by"`
	Needs            []string            `json:"needs"`
	WaitingOn        *legionBoardWait    `json:"waiting_on"`
	SlotUse          *string             `json:"slot_use"`
	Waiting          *legionBoardWaiting `json:"waiting"`
	Tree             string              `json:"tree"`
	Children         int                 `json:"children"`
}

type legionBoardWait struct {
	Kind       string     `json:"kind"`
	Since      *time.Time `json:"since"`
	AnsweredAt *time.Time `json:"answered_at"`
}

type legionBoardWaiting struct {
	Reason    string     `json:"reason"`
	Since     *time.Time `json:"since"`
	BlockedBy []string   `json:"blocked_by"`
	Needs     []string   `json:"needs"`
}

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

type legionBoardPopulation struct {
	project   string
	read      *legionBoardDaemonRead
	admission *legion.Admission
	settings  map[string]json.RawMessage
	issues    map[string]*legionBoardIssue
	reported  map[string]string
	parents   map[string]string
	phaseWork map[string]struct{}
	cards     map[string][]legionBoardCard
	telemetry legionBoardTelemetry
	ranked    []string
	times     legionBoardReadTimes
}

type legionBoardReadTimes struct {
	cards, priority, telemetry, wait time.Duration
}

type legionBoardDaemonRead struct {
	at      time.Time
	ok      bool
	failure *string
}

type legionBoardIssue struct {
	key              string
	state            legion.IssueState
	title            string
	priority         *int
	resolvedPriority *int
	priorityFrom     *string
}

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
	status := telemetry.StatusOf(reader, err)
	numbers.State, numbers.Note = status.State, status.Note
	numbers.Segments = nonNil(numbers.Segments)
	numbers.Stages = nonNil(numbers.Stages)
	numbers.StageStats = nonNil(numbers.StageStats)
	numbers.TypeSummaries = nonNil(numbers.TypeSummaries)
	p.telemetry = numbers
}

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

func nonNil[T any](rows []T) []T {
	if rows == nil {
		return []T{}
	}
	return rows
}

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

func (p *legionBoardPopulation) observeProject(field string, value []byte) {
	switch field {
	case legion.FieldAdmission:
		p.admission = legion.AdmissionOf(value)
	case legion.FieldSettings:
		_ = json.Unmarshal(value, &p.settings)
	}
}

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

func (p *legionBoardPopulation) issueKeys() map[string]struct{} {
	keys := make(map[string]struct{}, len(p.issues))
	for key := range p.issues {
		keys[key] = struct{}{}
	}
	return keys
}

func (p *legionBoardPopulation) treeRoot(key string) string {
	return legion.TreeRoot(key, p.treeNode)
}

func (p *legionBoardPopulation) treeNode(key string) (legion.TreeNode, bool) {
	tree, reported := p.reported[key]
	parent, held := p.parents[key]
	if !reported && !held {
		return legion.TreeNode{}, false
	}
	return legion.TreeNode{Tree: tree, Parent: parent, Legion: legion.IsLegionIssue(key, p.reported, p.phaseWork)}, true
}

func (p *legionBoardPopulation) lineIssue(key string) (legion.LineIssue, bool) {
	issue := p.issues[key]
	if issue == nil {
		return legion.LineIssue{}, false
	}
	return legion.LineIssue{Phase: issue.state.Phase, Slot: issue.state.Slot}, true
}

func (p *legionBoardPopulation) placeCards() map[string][]legionBoardCard {
	cards := map[string][]legionBoardCard{}
	placed := map[string]bool{}
	line := legion.NewWaitingLine(legion.WaitingLineInput{
		Admission: p.admission, Issue: p.lineIssue, Tree: p.treeNode,
	})
	keys := p.sortedKeys()
	queued := line.Queue(keys)
	for _, key := range queued {
		placed[key] = true
	}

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
	for column, made := range cards {
		if column == legion.ColumnQueue {
			continue
		}
		for index := range made {
			made[index].Children = uncarded[made[index].Key]
		}
	}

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
		header.P0Holders = p.admission.P0Holders
		header.Trees = len(p.admission.Trees)
	}
	if read := p.read; read != nil {
		at := read.at.UTC()
		header.ReadAt, header.ReadOK, header.ReadError = &at, read.ok, read.failure
	}
	settings := p.settings
	if settings == nil {
		settings = map[string]json.RawMessage{}
	}
	return legionBoardResponse{
		Project: p.project, Header: header, Columns: columns, Telemetry: p.telemetry,
		Settings: settings, ComputedAt: now,
	}
}

func (p *legionBoardPopulation) card(issue *legionBoardIssue, blockedBy []string, children int) legionBoardCard {
	card := legionBoardCard{
		Key: issue.key, Title: issue.title, Priority: issue.priority,
		ResolvedPriority: issue.resolvedPriority, PriorityFrom: issue.priorityFrom, Phase: issue.state.Phase,
		Slot: issue.state.Slot, Roles: issue.state.Working(), BlockedBy: blockedBy,
		Tree: p.treeRoot(issue.key), Children: children,
	}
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

func (p *legionBoardPopulation) sortedKeys() []string {
	keys := slices.Collect(maps.Keys(p.issues))
	p.sortByRank(keys)
	return keys
}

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
