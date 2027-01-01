package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	deliverylog "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion/legionseed"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/advisorystore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/legionclaim"
)

const legionProject = 0

const legionBuild = "dispatch-seed"

const legionDaemonSessionPrefix = "legion-daemon:"

const legionStateURL = "https://legion.seed.invalid"

var legionNow = baseTime.Add(seedSpan)

const legionBatchIssues = 100

const (
	legionRoleStretch  = 8
	legionRetitleEvery = 5
	legionLateEvery    = 41
)

var legionRoles = legionclaim.Roles

const (
	roleArchitect   = "architect"
	roleImplementer = "implementer"
	roleTester      = "tester"
	roleReviewer    = "reviewer"
)

var legionClaimWords = []string{"starting", "running", "queued"}

var legionPhaseCycle = []string{
	legion.PhaseAdmitted, legion.PhasePlanning, legion.PhaseImplementing, legion.PhaseTesting,
	legion.PhaseReviewing, legion.PhaseAwaitingPerson, legion.PhaseImplementing, legion.PhaseTesting,
	legion.PhaseReviewing, legion.PhaseAccepting, legion.PhaseMerging,
}

var legionWaitingReasons = []string{"", legion.WaitingReady, legion.WaitingSlot, legion.WaitingBlocked, legion.WaitingPerson}

type legionPlan struct {
	first   int
	issues  []legionIssue
	trees   []legionTree
	open    []int
	filings map[int]legionFiling
}

type legionIssue struct {
	tree  int
	page  bool
	open  bool
	place int
}

type legionTree struct {
	root, size int
	page       bool
}

type legionFiling struct {
	filer              int
	role, class, phase string
}

func newLegionPlan(s sizes) *legionPlan {
	l := &legionPlan{
		first: s.BigProjectIssues - s.LegionIssues, issues: make([]legionIssue, s.LegionIssues),
		filings: map[int]legionFiling{},
	}
	closed := s.LegionIssues - s.LegionPageIssues
	add := func(from, size int, page bool) {
		tree := len(l.trees)
		l.trees = append(l.trees, legionTree{root: from, size: size, page: page})
		for w := from; w < from+size; w++ {
			place := w
			if page {
				place = w - closed
			}
			l.issues[w] = legionIssue{tree: tree, page: page, place: place}
		}
	}
	for from := 0; from < closed; from += legionClosedTreeIssues {
		add(from, min(legionClosedTreeIssues, closed-from), false)
	}
	if s.LegionPageIssues > 0 {
		add(closed, s.LegionLargeTree, true)
		for from := closed + s.LegionLargeTree; from < s.LegionIssues; from += legionPageTreeIssues {
			add(from, min(legionPageTreeIssues, s.LegionIssues-from), true)
		}
	}
	trees := s.legionPageTrees()
	others, spread := s.LegionPageIssues-trees, s.LegionOpenRows-trees
	for w, other := closed, 0; w < s.LegionIssues; w++ {
		issue := &l.issues[w]
		if l.trees[issue.tree].root == w {
			issue.open = true
		} else {
			issue.open = (other+1)*spread/others > other*spread/others
			other++
		}
		if issue.open {
			l.open = append(l.open, w)
		}
	}
	for w, issue := range l.issues {
		if root := l.trees[issue.tree].root; root != w {
			l.filings[l.first+w] = legionFiling{filer: root, role: roleArchitect, class: metrics.ClassInTreeAtDesign, phase: legion.PhasePlanning}
		}
	}
	for stray := range s.LegionStrayFilings {
		l.filings[l.first-1-stray] = legionFiling{
			filer: l.open[stray%len(l.open)], role: roleTester, class: metrics.ClassOutOfTree, phase: legion.PhaseTesting,
		}
	}
	return l
}

func (l *legionPlan) page() admissionPageCounts {
	var page admissionPageCounts
	for w, issue := range l.issues {
		if !l.trees[issue.tree].page {
			continue
		}
		page.Issues++
		page.Observations += l.observations(w)
		page.Runs += runsPerLegionIssue
		if l.planned(w) {
			page.PlanNodes++
		}
	}
	return page
}

func (l *legionPlan) observations(w int) int {
	if l.issues[w].page {
		return observationsPerPageIssue
	}
	return observationsPerClosedIssue
}

func (l *legionPlan) planned(w int) bool {
	return l.issues[w].place%3 != 2
}

func (l *legionPlan) worked(index int) (int, bool) {
	w := index - l.first
	return w, w >= 0 && w < len(l.issues)
}

func (l *legionPlan) settleStatuses(issues []issuePlan) {
	for w, worked := range l.issues {
		issue := &issues[l.first+w]
		switch {
		case !worked.open:
			issue.Status = "done"
		case issue.Status == "done":
			issue.Status = "in_progress"
		}
	}
}

func (l *legionPlan) files(event eventRow) (legionFiling, bool) {
	if event.owner != "issue" || event.seq != 1 {
		return legionFiling{}, false
	}
	filing, filed := l.filings[event.index]
	return filing, filed
}

func (l *legionPlan) actor(plan *seedPlan, position int, event eventRow) (string, bool) {
	if filing, filed := l.files(event); filed {
		return l.titledActor(plan, filing.filer, filing.role, filing.role), true
	}
	if event.owner != "issue" {
		return "", false
	}
	w, worked := l.worked(event.index)
	turn := fillerTurn(position)
	if !worked || !eventTurns[turn].bySession {
		return "", false
	}
	if turn == issueUpdateTurn {
		return sessionActor(legionDaemonSessionPrefix + plan.projects[legionProject].Key), true
	}
	role := legionRoles[min(len(legionRoles)-1, (event.seq-1)/legionRoleStretch)]
	title := role
	if role == roleImplementer && w%legionRetitleEvery == 0 && (event.seq-1)%legionRoleStretch >= legionRoleStretch/2 {
		title = roleReviewer
	}
	return l.titledActor(plan, w, role, title), true
}

func (l *legionPlan) titledActor(plan *seedPlan, w int, role, titled string) string {
	return fmt.Sprintf(`{"kind":"session","id":%q,"origin":{"session_title":%q}}`,
		legionSessionID(w, role), legionTitle(titled, plan.issues[l.first+w].Key))
}

func legionSessionID(w int, role string) string {
	return uuidFor("legion session", w*len(legionRoles)+slices.Index(legionRoles, role))
}

func legionTitle(role, issue string) string {
	return "Legion " + role + " · " + issue
}

func issueCreatedPayload(payload model.IssueEventPayload, event eventRow) (string, error) {
	payload.Status = model.IssueStatusTriage
	payload.ClosedAt = nil
	payload.UpdatedAt = event.createdAt
	payload.ThreadLogins = nil
	payload.Changed = createdFields(payload.Issue)
	encoded, err := json.Marshal(payload.WithOwnerLastSeq(event.seq))
	if err != nil {
		return "", fmt.Errorf("encode the issue.created of issue %s: %w", payload.Key, err)
	}
	return string(encoded), nil
}

func createdFields(issue model.Issue) []string {
	changed := []string{"title", "status", "rank"}
	if issue.Priority != nil {
		changed = append(changed, "priority")
	}
	if issue.Parent != nil {
		changed = append(changed, "parent")
	}
	if len(issue.Labels) > 0 {
		changed = append(changed, "labels")
	}
	if issue.Repo != nil || issue.ResolvedRepo != nil {
		changed = append(changed, "repo")
	}
	if len(issue.BlockedBy) > 0 {
		changed = append(changed, "blocked_by")
	}
	return changed
}

func (r *seedRun) writeLegion(ctx context.Context) error {
	if len(r.legion.issues) == 0 {
		return nil
	}
	project := r.plan.projects[legionProject].Key
	if err := r.inTransaction(ctx, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			insert into legion_settings (project, state_url, created_by, updated_at) values ($1, $2, $3, $4)
		`, project, legionStateURL, seedActor, legionNow)
		return err
	}); err != nil {
		return fmt.Errorf("the setting of %s: %w", project, err)
	}
	if err := r.writeLegionObservations(ctx, project); err != nil {
		return err
	}
	tuples, err := r.writeLegionWorkflow(ctx, project)
	if err != nil {
		return err
	}
	if err := r.writeLegionFacts(ctx, project, tuples); err != nil {
		return err
	}
	if err := r.writeLegionFilings(ctx, project); err != nil {
		return err
	}
	drained, err := deliverylog.DrainPending(ctx, r.database.Pool)
	if err != nil {
		return fmt.Errorf("drain the changes the stored rows logged: %w", err)
	}
	fmt.Fprintf(r.out, "  delivery changes drained %d\n", drained)
	return nil
}

func (r *seedRun) writeLegionObservations(ctx context.Context, project string) error {
	if err := r.inBatches(ctx, "legion observations", len(r.legion.issues), legionBatchIssues,
		func(ctx context.Context, tx pgx.Tx, from, to int) error {
			var rows []legionseed.Observation
			for w := from; w < to; w++ {
				rows = append(rows, r.legionObservationRows(w)...)
			}
			return writeLegionBatch(ctx, tx, project, rows)
		}); err != nil {
		return err
	}
	rows, err := r.legionProjectObservationRows()
	if err != nil {
		return err
	}
	return r.inTransaction(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return writeLegionBatch(ctx, tx, project, rows)
	})
}

func writeLegionBatch(ctx context.Context, tx pgx.Tx, project string, rows []legionseed.Observation) error {
	batch := &pgx.Batch{}
	var locks advisorystore.Batch
	legion.QueueLockObservations(batch, &locks)
	if err := locks.Send(ctx, tx, batch).Close(); err != nil {
		return err
	}
	return legionseed.Write(ctx, tx, project, rows)
}

func (r *seedRun) legionLife(w int) (time.Time, time.Time) {
	start := r.plan.issues[r.legion.first+w].CreatedAt
	if r.legion.issues[w].open {
		return start, legionNow
	}
	return start, start.Add(seedSpan / 10)
}

func (r *seedRun) legionObservationRows(w int) []legionseed.Observation {
	l := r.legion
	key := r.plan.issues[l.first+w].Key
	root := r.plan.issues[l.first+l.trees[l.issues[w].tree].root].Key
	start, end := r.legionLife(w)
	span := int64(end.Sub(start) / time.Second)
	n := l.observations(w)
	claims := n * legionClaimShare / 100
	others := n - claims
	phases := others / 2
	rows := make([]legionseed.Observation, 0, n)
	var other, phase, slot, wait, claim int
	for j := range n {
		at := start.Add(time.Duration(span*int64(j+1)/int64(n+1)) * time.Second)
		var field, value string
		switch {
		case ceilDiv((j+1)*others, n) > ceilDiv(j*others, n):
			switch {
			case other == 0:
				field, value = legion.FieldTree, strconv.Quote(root)
			case (other-1)%2 == 0:
				field, value = legion.FieldPhase, strconv.Quote(legionPhaseCycle[phase%len(legionPhaseCycle)])
				if !l.issues[w].open && phase == phases-1 {
					value = strconv.Quote(legion.PhaseDone)
				}
				phase++
			case (other-1)%4 == 1:
				field, value = legion.FieldSlot, "null"
				if slot%2 == 0 {
					value = strconv.Itoa(w % 6)
				}
				slot++
			default:
				field, value = legion.FieldWaitingOn, "null"
				if wait%2 == 0 {
					value = fmt.Sprintf(`{"kind":"ask","ask":%q,"since":%q}`,
						uuidFor("legion wait", w*n+j), at.Format(time.RFC3339))
				}
				wait++
			}
			other++
		default:
			role := claim * len(legionRoles) / claims
			first := ceilDiv(role*claims, len(legionRoles))
			last := ceilDiv((role+1)*claims, len(legionRoles))
			field, value = claimObservation(legionRoles[role], claim-first, last-first)
			claim++
		}
		rows = append(rows, legionseed.Observation{Issue: key, Field: field, Value: value, At: at})
	}
	for j := legionLateEvery - 1; j < len(rows); j += legionLateEvery {
		rows[j-1], rows[j] = rows[j], rows[j-1]
	}
	return rows
}

func claimObservation(role string, at, total int) (field, value string) {
	switch {
	case total > 1 && at == total-1:
		return legion.ClaimFieldPrefix + role, strconv.Quote(legionClaimWords[2])
	case at < 2:
		return legion.ClaimFieldPrefix + role, strconv.Quote(legionClaimWords[at])
	default:
		return legion.InTurnFieldPrefix + role, strconv.FormatBool((at-2)%2 == 0)
	}
}

const legionAdmissionCap = 6

func (r *seedRun) legionProjectObservationRows() ([]legionseed.Observation, error) {
	l := r.legion
	var roots, open []string
	for _, tree := range l.trees {
		if tree.page {
			roots = append(roots, r.plan.issues[l.first+tree.root].Key)
		}
	}
	for _, w := range l.open {
		open = append(open, r.plan.issues[l.first+w].Key)
	}
	from := r.plan.issues[l.first].CreatedAt
	span := int64(legionNow.Sub(from) / time.Second)
	blocks := r.sizes.LegionAdmissionBlocks
	rows := make([]legionseed.Observation, 0, blocks+legionSettingsObservations)
	rows = append(rows, legionseed.Observation{Issue: legion.AdmissionKey, Field: legion.FieldSettings,
		Value: fmt.Sprintf(`{"admission_cap":%d}`, legionAdmissionCap), At: from})
	window := func(keys []string, offset, size int) []string {
		taken := make([]string, 0, min(size, len(keys)))
		for at := range min(size, len(keys)) {
			taken = append(taken, keys[(offset+at)%len(keys)])
		}
		return taken
	}
	for k := range blocks {
		line := k - k/3
		slots, holders := legionAdmissionCap, 0
		admission := legion.Admission{
			Cap: &slots, P0Holders: &holders, Active: window(roots, k, 3), Waiting: window(open, line, 5), Trees: roots,
		}
		if line%4 == 1 && len(roots) > 1 {
			admission.Blocked = []legion.BlockedIssue{{Issue: roots[line%len(roots)], BlockedBy: []string{roots[(line+1)%len(roots)]}}}
		}
		value, err := json.Marshal(admission)
		if err != nil {
			return nil, fmt.Errorf("encode admission block %d: %w", k, err)
		}
		at := from.Add(time.Duration(span*int64(k+1)/int64(blocks+1)) * time.Second)
		rows = append(rows, legionseed.Observation{Issue: legion.AdmissionKey, Field: legion.FieldAdmission, Value: string(value), At: at})
	}
	return rows, nil
}

type legionTupleCounts struct {
	plan, run int64
}

type legionRun struct {
	kind   string
	place  int
	role   string
	failed bool
}

const legionReturnPlace = 2

var legionRuns = [runsPerLegionIssue]legionRun{
	{workflowstore.StepKindStep, 1, "planner", false},
	{workflowstore.StepKindStep, 2, roleImplementer, false},
	{workflowstore.StepKindStep, 3, "checker", true},
	{workflowstore.StepKindStep, 2, roleImplementer, false},
	{workflowstore.StepKindStep, 3, "checker", false},
	{workflowstore.StepKindStep, 4, roleTester, false},
	{workflowstore.StepKindStep, 5, roleReviewer, true},
	{workflowstore.StepKindStep, 2, roleImplementer, false},
	{workflowstore.StepKindStep, 4, roleTester, false},
	{workflowstore.StepKindStep, 5, roleReviewer, false},
	{workflowstore.StepKindStep, 6, "acceptance", false},
	{workflowstore.StepKindMerge, 0, "merger", false},
}

var legionPlanSteps = [planVersionsPerNode][]string{
	{"planner", roleImplementer, roleTester, roleReviewer},
	{"planner", roleImplementer, "checker", roleTester, roleReviewer},
	{"planner", roleImplementer, "checker", roleTester, roleReviewer, "acceptance:owner"},
	{"planner", roleImplementer, "checker", roleReviewer, roleTester, "acceptance:owner"},
	{"planner", roleImplementer, "checker", roleTester, roleReviewer, "acceptance:owner"},
}

const legionTask = "work"

const legionModel = "anthropic/claude-opus-4-5"

var (
	workflowNodeColumns  = []string{"kind", "id", "supertag", "visibility", "state", "attributes", "made_at", "made_by", "source_event"}
	workflowTupleColumns = []string{"from_kind", "from_id", "kind", "to_kind", "to_id", "at", "who", "source_event", "asserted"}
)

type workflowAttribute struct {
	name  string
	value json.RawMessage
	text  string
}

func textAttribute(name, value string) workflowAttribute {
	return workflowAttribute{name, jsonString(value), value}
}

func numberAttribute(name string, value int64) workflowAttribute {
	text := strconv.FormatInt(value, 10)
	return workflowAttribute{name, json.RawMessage(text), text}
}

func momentAttribute(name string, value time.Time) workflowAttribute {
	formatted := value.UTC().Format(time.RFC3339Nano)
	return workflowAttribute{name, jsonString(formatted), formatted}
}

func jsonString(value string) json.RawMessage {
	encoded, _ := json.Marshal(value)
	return encoded
}

type workflowNode struct {
	row    []any
	tuples [][]any
}

func newWorkflowNode(kind, id string, writer []byte, writes []workflowWrite) (workflowNode, error) {
	attributes := map[string]json.RawMessage{}
	var tuples [][]any
	for _, write := range writes {
		for _, attribute := range write.attributes {
			attributes[attribute.name] = attribute.value
			tuples = append(tuples, []any{kind, id, attribute.name, workflowstore.KindValue, attribute.text,
				write.at, string(writer), workflowstore.NoEvent, true})
		}
		for _, relation := range write.relations {
			tuples = append(tuples, []any{kind, id, relation[0], relation[1], relation[2],
				write.at, string(writer), workflowstore.NoEvent, true})
		}
	}
	encoded, err := json.Marshal(attributes)
	if err != nil {
		return workflowNode{}, fmt.Errorf("encode the attributes of %s %s: %w", kind, id, err)
	}
	return workflowNode{
		row: []any{kind, id, kind, workflowstore.VisibilityProject, workflowstore.StateLive, string(encoded),
			writes[0].at, string(writer), workflowstore.NoEvent},
		tuples: tuples,
	}, nil
}

type workflowWrite struct {
	at         time.Time
	attributes []workflowAttribute
	relations  [][3]string
}

func (r *seedRun) writeLegionWorkflow(ctx context.Context, project string) ([]legionTupleCounts, error) {
	writer, err := json.Marshal(model.Actor{Kind: "session", ID: legionDaemonSessionPrefix + project})
	if err != nil {
		return nil, fmt.Errorf("encode the daemon's actor: %w", err)
	}
	counts := make([]legionTupleCounts, len(r.legion.issues))
	err = r.inBatches(ctx, "legion workflow nodes", len(r.legion.issues), legionBatchIssues,
		func(ctx context.Context, tx pgx.Tx, from, to int) error {
			var nodes, tuples [][]any
			for w := from; w < to; w++ {
				issueNodes, err := r.legionNodes(project, writer, w)
				if err != nil {
					return err
				}
				for _, node := range issueNodes {
					nodes = append(nodes, node.row)
					tuples = append(tuples, node.tuples...)
					if node.row[0] == workflowstore.KindPlan {
						counts[w].plan += int64(len(node.tuples))
					} else {
						counts[w].run += int64(len(node.tuples))
					}
				}
			}
			if _, err := tx.CopyFrom(ctx, pgx.Identifier{"workflow_nodes"}, workflowNodeColumns, pgx.CopyFromRows(nodes)); err != nil {
				return err
			}
			_, err := tx.CopyFrom(ctx, pgx.Identifier{"workflow_tuples"}, workflowTupleColumns, pgx.CopyFromRows(tuples))
			return err
		})
	return counts, err
}

func (r *seedRun) legionNodes(project string, writer []byte, w int) ([]workflowNode, error) {
	issue := r.plan.issues[r.legion.first+w]
	start, end := r.legionLife(w)
	life := end.Sub(start) / time.Second
	slot := life / runsPerLegionIssue
	moment := func(offset time.Duration) time.Time { return start.Add(offset * time.Second) }
	partOf := [3]string{workflowstore.RelationPartOf, workflowstore.KindIssue, issue.Key}
	var nodes []workflowNode
	if r.legion.planned(w) {
		writes := make([]workflowWrite, 0, planVersionsPerNode)
		for version, steps := range legionPlanSteps {
			tasks, err := json.Marshal([]workflowstore.PlanTask{{ID: legionTask, Steps: steps}})
			if err != nil {
				return nil, fmt.Errorf("encode the tasks of the plan of %s: %w", issue.Key, err)
			}
			write := workflowWrite{at: moment(life*time.Duration(version)/planVersionsPerNode + slot/20)}
			if version == 0 {
				write.attributes = append(write.attributes, textAttribute(workflowstore.AttributeIssue, issue.Key),
					textAttribute(workflowstore.AttributeProject, project), numberAttribute(workflowstore.AttributeGeneration, 1))
				write.relations = [][3]string{partOf}
			}
			write.attributes = append(write.attributes,
				textAttribute(workflowstore.AttributeSource, workflowstore.PlanSourceOwner),
				textAttribute(workflowstore.AttributeArtifactID, r.plan.documents[issue.Primary].ID),
				numberAttribute(workflowstore.AttributeVersion, int64(version+1)),
				workflowAttribute{workflowstore.AttributeTasks, json.RawMessage(tasks), string(tasks)})
			writes = append(writes, write)
		}
		node, err := newWorkflowNode(workflowstore.KindPlan, uuidFor("legion plan", w), writer, writes)
		if err != nil {
			return nil, err
		}
		nodes = append(nodes, node)
	}
	for at, run := range legionRuns {
		n := w*runsPerLegionIssue + at
		started := moment(slot*time.Duration(at) + slot/10)
		writes := []workflowWrite{{at: started, attributes: []workflowAttribute{
			textAttribute(workflowstore.AttributeIssue, issue.Key),
			textAttribute(workflowstore.AttributeProject, project),
			numberAttribute(workflowstore.AttributeGeneration, 1),
			textAttribute(workflowstore.AttributeTask, legionTask),
			textAttribute(workflowstore.AttributeKind, run.kind),
			numberAttribute(workflowstore.AttributeStep, int64(run.place)),
			textAttribute(workflowstore.AttributeRole, run.role),
			textAttribute(workflowstore.AttributeAgent, "omp"),
			textAttribute(workflowstore.AttributeSession, uuidFor("legion run session", n)),
			textAttribute(workflowstore.AttributeModel, legionModel),
			momentAttribute(workflowstore.AttributeStartedAt, started),
			textAttribute(workflowstore.AttributeStartCommit, fmt.Sprintf("%040x", 2*n+1)),
		}, relations: [][3]string{partOf}}}
		if !r.legion.issues[w].open || at != len(legionRuns)-1 {
			ended := moment(slot*time.Duration(at) + slot*9/10)
			result := workflowstore.ResultPassed
			if run.failed {
				result = workflowstore.ResultFailed
			}
			finish := workflowWrite{at: ended, attributes: []workflowAttribute{
				textAttribute(workflowstore.AttributeResult, result),
				momentAttribute(workflowstore.AttributeEndedAt, ended),
			}}
			if run.failed {
				finish.attributes = append(finish.attributes, numberAttribute(workflowstore.AttributeReturnedTo, legionReturnPlace))
			}
			report := uuidFor("legion handoff", n)
			finish.attributes = append(finish.attributes,
				textAttribute(workflowstore.AttributeReport, report),
				textAttribute(workflowstore.AttributeEndCommit, fmt.Sprintf("%040x", 2*n+2)))
			finish.relations = [][3]string{{workflowstore.RelationReports, workflowstore.KindHandoff, report}}
			writes = append(writes, finish)
		}
		node, err := newWorkflowNode(workflowstore.KindStep, uuidFor("legion run", n), writer, writes)
		if err != nil {
			return nil, err
		}
		nodes = append(nodes, node)
	}
	return nodes, nil
}

var legionFactsColumns = []string{
	"project_key", "issue_key", "opened_at", "closed_at", "hours_by_phase", "work_hours", "review_rounds",
	"root_key", "tree_depth", "slot_hours", "waiting_reason", "work_first_at", "work_last_at", "updated_at",
	"backlog_or_icebox_hours", "queued_hours", "started_at", "merged_at", "bars", "idle_by_role",
	"slot_wait_hours", "sent_back", "implementing_after_first_review", "testing_after_first_review",
	"children", "repo", "as_of", "growth", "written_build", "plan_tuples", "run_tuples",
}

func (r *seedRun) writeLegionFacts(ctx context.Context, project string, tuples []legionTupleCounts) error {
	l := r.legion
	if err := r.inBatches(ctx, "legion facts rows", len(l.issues), batchRows,
		func(ctx context.Context, tx pgx.Tx, from, to int) error {
			rows := make([][]any, 0, to-from)
			for w := from; w < to; w++ {
				row, err := r.legionFactsRow(project, w, tuples[w])
				if err != nil {
					return err
				}
				rows = append(rows, row)
			}
			_, err := tx.CopyFrom(ctx, pgx.Identifier{"issue_facts"}, legionFactsColumns, pgx.CopyFromRows(rows))
			return err
		}); err != nil {
		return err
	}
	return r.inTransaction(ctx, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			insert into issue_facts_computed (project_key, computed_at, computed_rows, computed_build) values ($1, $2, $3, $4)
		`, project, legionNow, len(l.issues), legionBuild)
		return err
	})
}

func (r *seedRun) legionFactsRow(project string, w int, tuples legionTupleCounts) ([]any, error) {
	l := r.legion
	index := l.first + w
	issue := r.plan.issues[index]
	worked := l.issues[w]
	tree := l.trees[worked.tree]
	start, end := r.legionLife(w)
	hours := end.Sub(start).Hours()
	share := func(part float64) float64 { return math.Round(hours*part*1000) / 1000 }
	byPhase, err := json.Marshal(map[string]float64{
		legion.PhasePlanning: share(0.1), legion.PhaseImplementing: share(0.3),
		legion.PhaseTesting: share(0.1), legion.PhaseReviewing: share(0.1),
	})
	if err != nil {
		return nil, fmt.Errorf("encode the phase hours of %s: %w", issue.Key, err)
	}
	var closedAt *time.Time
	var reason *string
	if worked.open {
		if waiting := legionWaitingReasons[w%len(legionWaitingReasons)]; waiting != "" {
			reason = &waiting
		}
	} else {
		closedAt = &end
	}
	depth, children := int32(1), int32(0)
	if tree.root == w {
		depth, children = 0, int32(tree.size-1)
	}
	rounds := int32(1 + w%3)
	return []any{
		project, issue.Key, issue.CreatedAt, closedAt, string(byPhase), share(0.6), rounds,
		r.plan.issues[l.first+tree.root].Key, depth, share(0.4), reason, start, end, legionNow,
		0.0, share(0.05), start.Add(time.Hour), nil, "{}", "{}",
		share(0.02), rounds > 1, 0.0, 0.0,
		children, r.resolvedRepo(index), end, "{}", legionBuild, tuples.plan, tuples.run,
	}, nil
}

func (r *seedRun) resolvedRepo(index int) string {
	project := r.plan.projects[r.plan.issues[index].Project]
	for at := index; at >= 0; at = r.plan.issues[at].Parent {
		if r.plan.issues[at].OwnRepo {
			return project.OwnRepo
		}
	}
	return project.Repo
}

var legionFilingColumns = []string{
	"issue_key", "project_key", "filed_at", "filer_role", "filer_issue", "filer_phase", "class", "root_key", "written_build",
}

func (r *seedRun) writeLegionFilings(ctx context.Context, project string) error {
	l := r.legion
	filed := slices.Sorted(maps.Keys(l.filings))
	rows := make([][]any, 0, len(filed))
	for _, index := range filed {
		filing := l.filings[index]
		at, written := r.firstIssueEventAt(index)
		if !written {
			return fmt.Errorf("issue %s holds no event to record its filing", r.plan.issues[index].Key)
		}
		root := r.plan.issues[index].Key
		if w, worked := l.worked(index); worked {
			root = r.plan.issues[l.first+l.trees[l.issues[w].tree].root].Key
		}
		rows = append(rows, []any{
			r.plan.issues[index].Key, project, at, filing.role, r.plan.issues[l.first+filing.filer].Key,
			filing.phase, filing.class, root, legionBuild,
		})
	}
	return r.inBatches(ctx, "legion filings", len(rows), batchRows, func(ctx context.Context, tx pgx.Tx, from, to int) error {
		_, err := tx.CopyFrom(ctx, pgx.Identifier{"issue_filings"}, legionFilingColumns, pgx.CopyFromRows(rows[from:to]))
		return err
	})
}

func (r *seedRun) firstIssueEventAt(index int) (time.Time, bool) {
	budget := r.eventBudgets()[0]
	if share(index, budget.over, budget.count) == 0 {
		return time.Time{}, false
	}
	return timeAt(index*budget.count/budget.over, r.sizes.Events), true
}
