package main

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/legionclaim"
)

// write_legion.go writes the Legion history of the big project, at the shape production INFRA
// held per issue Legion worked on (sizes, "The Legion history"). It writes the project's daemon
// setting (legion_settings); the newest value of each field the daemon observed of each worked
// issue and of the project's admission block, as the Legion state intake keeps it
// (legion_current); and each worked issue's runs and plan as the daemon's step and plan writes
// leave them (workflow_nodes, workflow_tuples). The events are the filler log's own
// (writeEvents): on a worked issue a session's turn is the session of the role whose stretch
// holds it (legionPlan.actor), titled `Legion <role> · <KEY>` as legion.ParseSessionTitle reads
// a title, or the daemon's own session, and the first event of each filed issue is its
// `issue.created` by the session that filed it.

// legionProject is the index of the project Legion works: the big project, the first the plan lays
// out (planProjects), whose issues are the plan's first BigProjectIssues (planIssues).
const legionProject = 0

// legionDaemonSessionPrefix starts the seed's daemon-session IDs, which legion.DaemonSession recognizes.
const legionDaemonSessionPrefix = "legion-daemon:"

const legionStateURL = "https://legion.seed.invalid"

var legionNow = baseTime.Add(seedSpan)

const legionBatchIssues = 100

const (
	legionRoleStretch  = 8
	legionRetitleEvery = 5
)

var legionRoles = legionclaim.Roles

const (
	roleArchitect   = "architect"
	roleImplementer = "implementer"
	roleTester      = "tester"
	roleReviewer    = "reviewer"
)

var legionClaimStates = []string{"launching", "shim_connected", "registered", "ready", "working", "suspended", "retired"}

var legionPhaseCycle = []string{
	legion.PhaseAdmitted, legion.PhasePlanning, legion.PhaseImplementing, legion.PhaseTesting,
	legion.PhaseReviewing, legion.PhaseAwaitingPerson, legion.PhaseImplementing, legion.PhaseTesting,
	legion.PhaseReviewing, legion.PhaseAccepting, legion.PhaseMerging,
}

// legionPlan is the Legion history of the big project, settled before anything is written: which
// issues Legion worked, the tree each stands in, which of them are open and which issues a Legion
// session filed. It reads nothing of the seed's plan but its sizes: the big project is the plan's
// first, and the worked issues are the last LegionIssues of its issues. Since planIssues writes
// each issue after its parent, no issue Legion did not work has a parent among them, and every
// worked issue names its tree's root as its `tree`.
//
// The trees: the first worked issues, all closed, stand in trees of legionClosedTreeIssues; the
// rest, LegionPageIssues of them, are the page, the large tree of LegionLargeTree and then trees
// of legionPageTreeIssues. Each page tree's root is open, and the rest of LegionOpenRows are
// spread over the page's other issues, so the trees that hold an open issue are the page trees.
type legionPlan struct {
	first   int
	issues  []legionIssue
	trees   []legionTree
	open    []int
	filings map[int]legionFiling
}

// legionIssue is one worked issue: its tree, whether that tree is one of the page's, whether the
// issue is open, and its place among the issues of its part, the page or the rest, which
// picks the issues that carry a plan node (planned).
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

// legionFiling is the `issue.created` a Legion session wrote of an issue: the worked issue whose
// session filed it, by worked index, and the role of that session.
type legionFiling struct {
	filer int
	role  string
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
			l.filings[l.first+w] = legionFiling{filer: root, role: roleArchitect}
		}
	}
	for stray := range s.LegionStrayFilings {
		l.filings[l.first-1-stray] = legionFiling{filer: l.open[stray%len(l.open)], role: roleTester}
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

// issueCreatedPayload is the payload of the `issue.created` of an issue a Legion session filed,
// event in the plan, as the create route builds one (api's createIssue, over
// model.NewIssueEventPayload): the issue as its row holds it (payload, issuePayloads), in
// triage and open as every issue is created, written at the event's moment, `changed` naming
// each field the new issue holds a value in, and the event's seq as the issue's last_seq. Its
// key, title and primary document are what the keyword fill reads of it.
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
	if err := r.writeLegionCurrent(ctx, project); err != nil {
		return err
	}
	return r.writeLegionWorkflow(ctx, project)
}

var legionCurrentColumns = []string{"project", "issue_key", "field", "value", "observed_at", "changed_at"}

func (r *seedRun) writeLegionCurrent(ctx context.Context, project string) error {
	if err := r.inBatches(ctx, "legion current", len(r.legion.issues), legionBatchIssues,
		func(ctx context.Context, tx pgx.Tx, from, to int) error {
			var rows [][]any
			for w := from; w < to; w++ {
				rows = append(rows, r.legionObservationRows(project, w)...)
			}
			return copyLegionCurrent(ctx, tx, rows)
		}); err != nil {
		return err
	}
	rows, err := r.legionProjectObservationRows(project)
	if err != nil {
		return err
	}
	return r.inTransaction(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return copyLegionCurrent(ctx, tx, rows)
	})
}

func copyLegionCurrent(ctx context.Context, tx pgx.Tx, rows [][]any) error {
	type point struct{ issue, field string }
	newest := make(map[point]int, len(rows))
	var order []point
	for at, row := range rows {
		key := point{row[1].(string), row[2].(string)}
		held, seen := newest[key]
		if !seen {
			order = append(order, key)
		}
		if !seen || row[4].(time.Time).After(rows[held][4].(time.Time)) {
			newest[key] = at
		}
	}
	current := make([][]any, 0, len(order))
	for _, key := range order {
		row := rows[newest[key]]
		current = append(current, []any{row[0], row[1], row[2], row[3], row[4], row[4]})
	}
	_, err := tx.CopyFrom(ctx, pgx.Identifier{"legion_current"}, legionCurrentColumns, pgx.CopyFromRows(current))
	return err
}

func (r *seedRun) legionLife(w int) (time.Time, time.Time) {
	start := r.plan.issues[r.legion.first+w].CreatedAt
	if r.legion.issues[w].open {
		return start, legionNow
	}
	return start, start.Add(seedSpan / 10)
}

// legionObservationRows is every observation of worked issue w, each a value the daemon's state
// moved to, at moments spread evenly over its life, to the second. legionClaimShare of them are
// its roles' claim states, each role's claims in turn (claimState); the rest, spread evenly among
// them, are its tree first, naming its tree's root, and then its phase, its slot, its phase again
// and its wait in turn.
func (r *seedRun) legionObservationRows(project string, w int) [][]any {
	l := r.legion
	key := r.plan.issues[l.first+w].Key
	root := r.plan.issues[l.first+l.trees[l.issues[w].tree].root].Key
	start, end := r.legionLife(w)
	span := int64(end.Sub(start) / time.Second)
	n := l.observations(w)
	claims := n * legionClaimShare / 100
	others := n - claims
	phases := others / 2
	rows := make([][]any, 0, n)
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
			field = legion.ClaimFieldPrefix + legionRoles[role]
			value = strconv.Quote(claimState(claim-first, last-first))
			claim++
		}
		rows = append(rows, []any{project, key, field, value, at})
	}
	return rows
}

func claimState(at, total int) string {
	switch {
	case total > 1 && at == total-1:
		return legionClaimStates[6]
	case at < 4:
		return legionClaimStates[at]
	case (at-4)%2 == 0:
		return legionClaimStates[4]
	default:
		return legionClaimStates[5]
	}
}

const legionAdmissionCap = 6

func (r *seedRun) legionProjectObservationRows(project string) ([][]any, error) {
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
	rows := make([][]any, 0, blocks+legionSettingsObservations)
	rows = append(rows, []any{project, legion.AdmissionKey, legion.FieldSettings,
		fmt.Sprintf(`{"admission_cap":%d}`, legionAdmissionCap), from})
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
		rows = append(rows, []any{project, legion.AdmissionKey, legion.FieldAdmission, string(value), at})
	}
	return rows, nil
}

// legionRun is one run of a step of a worked issue: its kind, its place in the plan's steps (0
// for a merge), its role, and whether it failed and returned its task to the implementer's step.
type legionRun struct {
	kind   string
	place  int
	role   string
	failed bool
}

const legionReturnPlace = 2

// legionRuns are the runs of every worked issue, in the order they ran: the plan's steps
// (legionPlanSteps' last version), a check that fails once and a review that sends the work back
// once, and the merge. The checker's is a role the deployment defines, outside Legion's own.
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
	value any
	text  string
}

func textAttribute(name, value string) workflowAttribute {
	return workflowAttribute{name, value, value}
}

func numberAttribute(name string, value int64) workflowAttribute {
	return workflowAttribute{name, value, strconv.FormatInt(value, 10)}
}

func momentAttribute(name string, value time.Time) workflowAttribute {
	formatted := value.UTC().Format(time.RFC3339Nano)
	return workflowAttribute{name, formatted, formatted}
}

type workflowNode struct {
	row    []any
	tuples [][]any
}

func newWorkflowNode(kind, id string, writer []byte, writes []workflowWrite) (workflowNode, error) {
	attributes := map[string]any{}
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

// writeLegionWorkflow writes every worked issue's plan node, where it has one (legionPlan.planned),
// and its runs. The writer of every node and tuple is the project's daemon, as the steps route
// writes it.
func (r *seedRun) writeLegionWorkflow(ctx context.Context, project string) error {
	writer, err := json.Marshal(model.Actor{Kind: "session", ID: legionDaemonSessionPrefix + project})
	if err != nil {
		return fmt.Errorf("encode the daemon's actor: %w", err)
	}
	return r.inBatches(ctx, "legion workflow nodes", len(r.legion.issues), legionBatchIssues,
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
				}
			}
			if _, err := tx.CopyFrom(ctx, pgx.Identifier{"workflow_nodes"}, workflowNodeColumns, pgx.CopyFromRows(nodes)); err != nil {
				return err
			}
			_, err := tx.CopyFrom(ctx, pgx.Identifier{"workflow_tuples"}, workflowTupleColumns, pgx.CopyFromRows(tuples))
			return err
		})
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
