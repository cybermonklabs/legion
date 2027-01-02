package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"

	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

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

func LegionNotConfigured(version ApiVersion) string {
	return "this project has no Legion daemon; set one through PUT " + VersionPrefix(version) + "/projects/{key}/legion/daemon"
}

type LegionBoardResponse struct {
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

type legionBoardPopulation struct {
	project   string
	private   []string
	read      *legionBoardDaemonRead
	admission *legion.Admission
	withheld  map[string]bool
	settings  map[string]json.RawMessage
	issues    map[string]*legionBoardIssue
	reported  map[string]string
	parents   map[string]string
	phaseWork map[string]struct{}
	cards     map[string][]legionBoardCard
	telemetry legionBoardTelemetry
	ranked    []string
	Reader    model.Viewer `json:"-" dispatch:"private"`
	misses    bool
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

// ReadLegionBoard reads what a project's board shows from content, which is the request pool for a live view of a reader who does not see
// every row, and the system pool for a route. What decides about a card, and about its column, is read as the tables' owner in both.
func (s *Server) ReadLegionBoard(ctx context.Context, content *store.Pool, project string, visible []string, now time.Time) (*legionBoardPopulation, error) {
	pool := s.Deps.Store.Pool
	started := time.Now()
	private, err := readLegionBoardSetting(ctx, pool, project)
	if err != nil {
		return nil, err
	}
	population := &legionBoardPopulation{
		project: project, private: private, issues: map[string]*legionBoardIssue{}, parents: map[string]string{},
	}
	setting := time.Since(started)
	acquiring := func() time.Duration {
		if content == pool {
			return pool.Stat().AcquireDuration()
		}
		return pool.Stat().AcquireDuration() + content.Stat().AcquireDuration()
	}
	acquired := acquiring()
	var recorded, listed time.Duration
	if err := poolguard.ReadSideBySide(ctx,
		func(ctx context.Context) error {
			reading := time.Now()
			err := population.readRecorded(ctx, content)
			recorded = time.Since(reading)
			return err
		},
		func(ctx context.Context) error {
			reading := time.Now()
			err := population.readIssues(ctx, content)
			listed = time.Since(reading)
			return err
		},
	); err != nil {
		return nil, err
	}
	ctx = WithHeldViewer(ctx, population.Reader)
	describing := time.Now()
	described, err := population.describe(ctx, content)
	if err != nil {
		return nil, err
	}
	if content.IsRequest() {
		if err := population.resolvePriorities(ctx, pool, described); err != nil {
			return nil, err
		}
	}
	if err := population.hidePrioritySources(ctx, pool); err != nil {
		return nil, err
	}
	population.times.priority = time.Since(describing)
	placing := time.Now()
	if err := population.readPhaseWork(ctx, pool); err != nil {
		return nil, err
	}
	population.cards = population.placeCards()
	population.times.cards = setting + max(recorded, listed) + time.Since(placing)
	population.times.wait = acquiring() - acquired
	reading := time.Now()
	population.readTelemetry(ctx, s.Telemetry, visible, now)
	population.times.telemetry = time.Since(reading)
	return population, nil
}

func readLegionBoardSetting(ctx context.Context, pool *store.Pool, project string) (private []string, err error) {
	err = pool.QueryRow(ctx, `
		select array(select key from projects where visibility = 'private')
		from legion_settings
		where project = $1
	`, project).Scan(&private)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, legion.ErrNoSettings
	}
	return private, err
}

func (p *legionBoardPopulation) readTelemetry(ctx context.Context, reader *telemetry.Reader, visible []string, now time.Time) {
	since := now.AddDate(0, 0, -legionBoardTelemetryDays)
	numbers := legionBoardTelemetry{Window: delivery.DeliveryWindowView{From: since, To: now}}
	private := slices.Contains(p.private, p.project)
	cards := p.cardsByProject()
	projects := len(cards)
	maps.DeleteFunc(cards, func(project string, _ []string) bool { return slices.Contains(p.private, project) })
	asked := reader != nil && !private
	var err error
	if asked {
		err = numbers.read(ctx, reader, p.project, visible, cards, since, now)
	}
	if !asked || err != nil {
		numbers.Segments, numbers.Stages, numbers.StageStats, numbers.TypeSummaries = nil, nil, nil, nil
	}
	if err != nil {
		slog.Warn("dispatch: a Legion board's telemetry read failed", "project", p.project, "error", err)
	}
	status := telemetryStatusOf(reader, private, len(cards) < projects, p.misses, err)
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
		if !ProjectKeyPattern.MatchString(of) {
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
			project := LegionProjectOf(card.Key)
			keys[project] = append(keys[project], card.Key)
		}
	}
	return keys
}

func (p *legionBoardPopulation) readRecorded(ctx context.Context, content *store.Pool) error {
	tx, err := content.Snapshot(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if ctx, p.Reader, err = SnapshotViewerOf(ctx, tx); err != nil {
		return err
	}
	if p.misses, err = MissesProject(ctx, tx, p.Reader); err != nil {
		return err
	}
	if p.read, err = readDaemonRead(ctx, tx, p.project, p.Reader, p.misses); err != nil {
		return err
	}
	if err := p.readCurrent(ctx, tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

const withheldReadError = "The state of the daemon could not be read."

func readDaemonRead(ctx context.Context, tx pgx.Tx, project string, reader model.Viewer, misses bool) (*legionBoardDaemonRead, error) {
	var read legionBoardDaemonRead
	err := tx.QueryRow(ctx, `
		with newest as (
			select read_at, ok, error
			from legion_reads
			where project = $1 and (not $2::boolean or kind = 'read' or projects <@ $3::text[])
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
	`, project, misses, reader.Sees).Scan(&read.at, &read.ok, &read.failure)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if misses && read.failure != nil {
		read.failure = new(withheldReadError)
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
	return p.holdToSight(ctx, tx)
}

func (p *legionBoardPopulation) observeProject(field string, value []byte) {
	switch field {
	case legion.FieldAdmission:
		p.admission = legion.AdmissionOf(value)
	case legion.FieldSettings:
		_ = json.Unmarshal(value, &p.settings)
	}
}

func (p *legionBoardPopulation) holdToSight(ctx context.Context, q store.Queryer) error {
	if !p.misses {
		return nil
	}
	p.settings = nil
	keys := slices.Collect(maps.Keys(p.issues))
	for key, tree := range p.reported {
		keys = append(keys, key)
		if tree != "" {
			keys = append(keys, tree)
		}
	}
	var seen map[string]bool
	err := store.AsOwnerIn(ctx, q, store.OwnerFiltersIssueKeys, func(owner store.Queryer) (err error) {
		seen, err = SeenIssues(ctx, owner, append(keys, LegionAdmissionIssueKeys(p.admission)...))
		return err
	})
	if err != nil {
		return err
	}
	waits := map[string]*legion.WaitDetail{}
	for key, issue := range p.issues {
		if !seen[key] {
			delete(p.issues, key)
		} else if wait := DaemonWaitOf(key, issue.state.WaitingOn); wait != nil {
			waits[key] = wait
		} else {
			issue.state.WaitingOn = nil
		}
	}
	waitSeen, err := LegionWaitsSeen(ctx, q, p.Reader, slices.Collect(maps.Values(waits)))
	if err != nil {
		return err
	}
	for key, wait := range waits {
		if !waitSeen(wait) {
			p.issues[key].state.WaitingOn = nil
		}
	}
	for key, tree := range p.reported {
		if !seen[key] {
			delete(p.reported, key)
		} else if tree != "" && !seen[tree] {
			p.reported[key] = ""
		}
	}
	p0, err := P0SlotHolders(ctx, q, p.admission)
	if err != nil {
		return err
	}
	p.withheld = FilterLegionAdmission(p.admission, seen, p0, nil)
	return nil
}

func LegionAdmissionIssueKeys(admission *legion.Admission) []string {
	if admission == nil {
		return nil
	}
	keys := slices.Concat(admission.Active, admission.Waiting, admission.Trees)
	for _, blocked := range admission.Blocked {
		keys = append(keys, blocked.Issue)
		keys = append(keys, blocked.BlockedBy...)
	}
	for _, held := range admission.Held {
		keys = append(keys, held.Issue)
		keys = append(keys, held.HeldBy...)
	}
	if admission.Rank != nil {
		keys = append(keys, admission.Rank.Order...)
	}
	return keys
}

func P0SlotHolders(ctx context.Context, q store.Queryer, admissions ...*legion.Admission) (map[string]bool, error) {
	p0 := map[string]bool{}
	var holders []string
	for _, admission := range admissions {
		if admission != nil && admission.P0Holders != nil {
			holders = append(holders, admission.Active...)
		}
	}
	if len(holders) == 0 {
		return p0, nil
	}
	rows, err := q.Query(ctx, `select issue_key from issue_resolved where issue_key = any($1) and priority = 0`, holders)
	if err != nil {
		return nil, fmt.Errorf("read which slot holders are P0: %w", err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read which slot holders are P0: %w", err)
	}
	for _, key := range found {
		p0[key] = true
	}
	return p0, nil
}

const withheldRankReason = "The daemon has no current delivery rank."

func FilterLegionAdmission(admission *legion.Admission, seen, p0 map[string]bool, told func(legion.HeldIssue) bool) map[string]bool {
	if admission == nil {
		return nil
	}
	hidden := func(key string) bool { return !seen[key] }
	admission.Active = without(admission.Active, hidden)
	switch {
	case admission.P0Holders == nil:
	case p0 == nil:
		admission.P0Holders = nil
	default:
		held := 0
		for _, key := range admission.Active {
			if p0[key] {
				held++
			}
		}
		admission.P0Holders = &held
	}
	admission.Waiting = without(admission.Waiting, hidden)
	admission.Trees = without(admission.Trees, hidden)
	admission.Blocked = without(admission.Blocked, func(blocked legion.BlockedIssue) bool {
		return hidden(blocked.Issue)
	})
	withheld := make(map[string]bool, len(admission.Blocked))
	for index := range admission.Blocked {
		blocked := &admission.Blocked[index]
		withheld[blocked.Issue] = slices.ContainsFunc(blocked.BlockedBy, hidden)
		blocked.BlockedBy = without(blocked.BlockedBy, hidden)
	}
	admission.Held = without(admission.Held, func(held legion.HeldIssue) bool {
		return told == nil || hidden(held.Issue)
	})
	for index := range admission.Held {
		held := &admission.Held[index]
		if !told(*held) {
			held.Reason, held.HeldBy = "", nil
		}
		held.HeldBy = without(held.HeldBy, hidden)
	}
	if admission.Rank != nil {
		admission.Rank.Order = slices.DeleteFunc(admission.Rank.Order, hidden)
		if admission.Rank.Unread != nil {
			admission.Rank.Unread.Reason = withheldRankReason
		}
	}
	return withheld
}

func without[T any](items []T, hidden func(T) bool) []T {
	kept := slices.DeleteFunc(items, hidden)
	if len(kept) == 0 {
		return nil
	}
	return kept
}

func (p *legionBoardPopulation) readIssues(ctx context.Context, content *store.Pool) error {
	rows, err := content.Query(ctx, `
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

func (p *legionBoardPopulation) describe(ctx context.Context, content *store.Pool) (described []string, err error) {
	if len(p.issues) == 0 {
		return nil, nil
	}
	rows, err := content.Query(ctx, `
		with recursive subjects as (select unnest($2::text[]) as key), `+refs.IssuePriorityTerms+`
		select i.key, i.title, i.priority, `+refs.IssuePriorityColumns+`
		from issues i
		`+refs.IssuePriorityJoin+`
		where i.project_key = $1 and i.key = any($2)
	`, p.project, slices.Collect(maps.Keys(p.issues)))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var key, title string
		var priority, resolved *int
		var from *string
		if err := rows.Scan(&key, &title, &priority, &resolved, &from); err != nil {
			return nil, err
		}
		if issue := p.issues[key]; issue != nil {
			issue.title, issue.priority = title, priority
			issue.resolvedPriority, issue.priorityFrom = resolved, from
			described = append(described, key)
		}
	}
	return described, rows.Err()
}

func (p *legionBoardPopulation) resolvePriorities(ctx context.Context, pool *store.Pool, described []string) error {
	if len(described) == 0 {
		return nil
	}
	rows, err := pool.Query(ctx, `
		with recursive subjects as (select unnest($1::text[]) as key), `+refs.IssuePriorityTerms+`
		select i.key, `+refs.IssuePriorityColumns+`
		from issues i
		`+refs.IssuePriorityJoin+`
		where i.key = any($1)
	`, described)
	if err != nil {
		return err
	}
	var key string
	var resolved *int
	var from *string
	_, err = pgx.ForEachRow(rows, []any{&key, &resolved, &from}, func() error {
		p.issues[key].resolvedPriority, p.issues[key].priorityFrom = resolved, from
		return nil
	})
	return err
}

func (p *legionBoardPopulation) hidePrioritySources(ctx context.Context, pool *store.Pool) error {
	var sources []string
	for _, issue := range p.issues {
		if issue.priorityFrom != nil {
			sources = append(sources, *issue.priorityFrom)
		}
	}
	hidden, err := HiddenIssueKeys(ctx, pool, sources)
	if err != nil {
		return err
	}
	for _, issue := range p.issues {
		if issue.priorityFrom != nil && hidden[*issue.priorityFrom] {
			issue.priorityFrom = nil
		}
	}
	return nil
}

func (p *legionBoardPopulation) slotHolders() []string {
	if p.admission != nil && len(p.admission.Active) > 0 {
		return p.admission.Active
	}
	holders := []string{}
	for key, issue := range p.issues {
		if issue.state.Slot != nil {
			holders = append(holders, key)
		}
	}
	return holders
}

func (p *legionBoardPopulation) readPhaseWork(ctx context.Context, pool *store.Pool) error {
	var climbed []string
	taken := map[string]bool{}
	for key := range p.issues {
		for _, above := range p.climb(key) {
			if node, known := p.treeNode(above); known && !node.Legion && !taken[above] {
				taken[above] = true
				climbed = append(climbed, above)
			}
		}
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

func (p *legionBoardPopulation) climb(key string) []string {
	return legion.TreeChain(key, func(key string) (legion.TreeNode, bool) {
		node, known := p.treeNode(key)
		node.Legion = true
		return node, known
	})
}

func (p *legionBoardPopulation) ancestors() map[string]struct{} {
	ancestors := map[string]struct{}{}
	for key := range p.issues {
		for _, above := range p.climb(key)[1:] {
			ancestors[above] = struct{}{}
		}
	}
	return ancestors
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
		Admission: p.admission, Withheld: p.withheld, Issue: p.lineIssue, Tree: p.treeNode,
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
			card.Waiting = cardWaiting(card, column, line.BlockerWithheld(card.Key))
		}
	}
	return cards
}

func LegionBoardCompute(p *legionBoardPopulation, now time.Time) LegionBoardResponse {
	cards := p.cards
	columns := make([]legionBoardColumn, 0, len(legion.Columns))
	for _, column := range legion.Columns {
		made := cards[column.ID]
		if made == nil {
			made = []legionBoardCard{}
		}
		columns = append(columns, legionBoardColumn{ID: column.ID, Label: legionBoardColumnLabels[column.ID], Cards: made})
	}

	header := legionBoardHeader{QueueLength: len(cards[legion.ColumnQueue]), SlotsInUse: len(p.slotHolders())}
	if p.admission != nil {
		header.SlotCap, header.P0Holders = p.admission.Cap, p.admission.P0Holders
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
	return LegionBoardResponse{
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
		card.WaitingOn = boardWaitOf(wait)
	}
	model.NormalizeIssueDependencies(&card.BlockedBy, &card.Needs)
	if !issue.state.PhaseSince.IsZero() {
		since := issue.state.PhaseSince.UTC()
		card.PhaseSince = &since
	}
	return card
}

func boardWaitOf(wait *legion.Wait) *legionBoardWait {
	return &legionBoardWait{Kind: wait.Kind, Since: wait.Since, AnsweredAt: wait.AnsweredAt}
}

func (w *legionBoardWait) wait() *legion.Wait {
	if w == nil {
		return nil
	}
	return &legion.Wait{Kind: w.Kind, Since: w.Since, AnsweredAt: w.AnsweredAt}
}

func cardWaiting(card *legionBoardCard, column string, blockerWithheld bool) *legionBoardWaiting {
	waiting := legion.CardWaiting(legion.WaitingInput{
		Phase: card.Phase, Column: column, WaitingPlace: card.WaitingPlace,
		BlockedBy: card.BlockedBy, BlockerWithheld: blockerWithheld,
		PhaseSince: card.PhaseSince, WaitingOn: card.WaitingOn.wait(),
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
