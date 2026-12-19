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

	deliverylog "github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/legion/metrics"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/legionclaim"
)

// write_legion.go writes the Legion history of the big project: what the Legion facts consumer
// (legionfacts) reads on a pass, at the shape production INFRA held per issue Legion worked on
// (sizes, "The Legion history"). It writes the project's daemon setting
// (legion_settings); the daemon's observations of each worked issue and of the project's
// admission block (legion_observations, which keeps legion_current through its own trigger,
// 20261117022936); each worked issue's runs and plan as the daemon's step and plan writes leave
// them (workflow_nodes, workflow_tuples); a stored facts row of each worked issue
// (issue_facts) with the project's record of its whole read (issue_facts_computed); and the
// filings Legion's sessions made (issue_filings). The events are the filler log's own
// (writeEvents): on a worked issue a session's turn is the session of the role whose stretch
// holds it (legionPlan.actor), titled `Legion <role> · <KEY>` as legion.ParseSessionTitle reads
// a title, or the daemon's own session, and the first event of each filed issue is its
// `issue.created` by the session that filed it.

// legionProject is the index of the project Legion works: the big project, the first the plan lays
// out (planProjects), whose issues are the plan's first BigProjectIssues (planIssues).
const legionProject = 0

// legionBuild is the build every stored facts row and filing of the history names as its writer,
// and the project's whole-read record names as the build that made it. No process runs it, so a
// Dispatch server started on the seeded database reads the project whole once, as each new build
// does (legionfacts' legionProjects): the record is dated legionNow, before any server process
// starts (baseTime), and legionProjects reads whole a project whose record names another build
// and was written before the process started, where it yields to one written after.
const legionBuild = "dispatch-seed"

// legionDaemonSessionPrefix starts the seed's daemon-session IDs, which legion.DaemonSession recognizes.
const legionDaemonSessionPrefix = "legion-daemon:"

// legionStateURL is the daemon the project's setting names. It is a reserved name no daemon
// answers: the seed records what a daemon said and runs none.
const legionStateURL = "https://legion.seed.invalid"

// legionNow is the moment the Legion history stands at: the end of the seed's span, which every
// open issue's life runs to and every stored row was written at.
var legionNow = baseTime.Add(seedSpan)

// legionBatchIssues is how many worked issues one transaction of the history's writers writes:
// at 420 observations an issue of the page, about 42,000 observation rows a batch.
const legionBatchIssues = 100

// The shape of one worked issue's sessions and observations, at every scale.
const (
	// legionRoleStretch is how many of an issue's filler events each of Legion's roles writes in
	// turn, architect first (legionRoles); the merger writes the rest. An issue holds about fifty.
	legionRoleStretch = 8
	// legionRetitleEvery picks the worked issues whose implementer's session is retitled: the
	// second half of its stretch carries the reviewer's title of the same issue, as a pane that
	// went on to the next phase writes under a new title.
	legionRetitleEvery = 5
	// legionLateEvery is how often an observation is stored before the one observed just ahead of
	// it, as a daemon whose clock runs ahead of Dispatch's writes: an id order unlike the time
	// order the facts read the marks in.
	legionLateEvery = 41
)

// legionRoles are the roles of Legion's own sessions on an issue, in the order an issue's life
// passes through them.
var legionRoles = legionclaim.Roles

// The four of legionRoles this writer names.
const (
	roleArchitect   = "architect"
	roleImplementer = "implementer"
	roleTester      = "tester"
	roleReviewer    = "reviewer"
)

// legionClaimStates are the states the daemon moves a role's claim through (packages/daemon's
// supervise.ClaimState), in the order a claim takes them: its launch and the three steps that
// bring the agent to ready, then work and suspension in turn, and the claim retired at its end
// (claimState).
var legionClaimStates = []string{"launching", "shim_connected", "registered", "ready", "working", "suspended", "retired"}

// legionPhaseCycle is the phases an issue's `phase` observations take in turn, each a phase the
// daemon reports (legion.Phase*), no two alike one after the other; a closed issue's last phase
// is done.
var legionPhaseCycle = []string{
	legion.PhaseAdmitted, legion.PhasePlanning, legion.PhaseImplementing, legion.PhaseTesting,
	legion.PhaseReviewing, legion.PhaseAwaitingPerson, legion.PhaseImplementing, legion.PhaseTesting,
	legion.PhaseReviewing, legion.PhaseAccepting, legion.PhaseMerging,
}

// legionWaitingReasons are the waiting reasons the open rows take in turn: none (""), where the
// issue works, and each of the four the board draws.
var legionWaitingReasons = []string{"", legion.WaitingReady, legion.WaitingSlot, legion.WaitingBlocked, legion.WaitingPerson}

// legionPlan is the Legion history of the big project, settled before anything is written: which
// issues Legion worked, the tree each stands in, which stored rows are open and which issues a
// Legion session filed. It reads nothing of the seed's plan but its sizes: the big project is the
// plan's first, and the worked issues are the last LegionIssues of its issues. Since planIssues
// writes each issue after its parent, no issue Legion did not work has a parent among them, and
// every worked issue names its tree's root as its `tree`, so the scope a pass widens an open row
// to (metrics' treeScopeKeys) is that row's tree and nothing else.
//
// The trees: the first worked issues, all closed, stand in trees of legionClosedTreeIssues; the
// rest, LegionPageIssues of them, are the page, the large tree of LegionLargeTree and then trees
// of legionPageTreeIssues. Each page tree's root is open, and the rest of LegionOpenRows are
// spread over the page's other issues, so the trees that hold an open row are the page trees.
type legionPlan struct {
	first   int           // the plan index of the first worked issue
	issues  []legionIssue // the worked issues, by worked index
	trees   []legionTree
	open    []int                // the worked index of every open row, in order
	filings map[int]legionFiling // by the plan index of the filed issue
}

// legionIssue is one worked issue: its tree, whether that tree is one of the page's, whether its
// own stored row is open, and its place among the issues of its part, the page or the rest, which
// picks the issues that carry a plan node (planned).
type legionIssue struct {
	tree  int
	page  bool
	open  bool
	place int
}

// legionTree is one tree of worked issues: its root, the first of them, by worked index, how many
// issues it holds, and whether it is one of the page's.
type legionTree struct {
	root, size int
	page       bool
}

// legionFiling is the `issue.created` a Legion session wrote of an issue: the worked issue whose
// session filed it, by worked index, the role of that session, the class legion/metrics gives the
// filing and the phase the filer's issue stood in.
type legionFiling struct {
	filer              int
	role, class, phase string
}

// newLegionPlan lays the Legion history out at s.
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
	// Every page root is open; of the page's other issues the rest of the open rows take an even
	// share, the m-th of them open where its share's running count moves.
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
	// Each tree's architect files the tree's other issues as it designs it; each stray filing is
	// an issue before the worked ones, filed by the tester of an open row.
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

// page counts the admission page the plan lays out: every issue of each tree that holds an open
// row, their observations, their runs and their plan nodes. sizes.admissionPage is the same count
// by arithmetic, which the seed's test holds to this one.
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

// observations is how many observations worked issue w carries.
func (l *legionPlan) observations(w int) int {
	if l.issues[w].page {
		return observationsPerPageIssue
	}
	return observationsPerClosedIssue
}

// planned is whether worked issue w carries a plan node: two in three, all but the third of each
// three of its part (plannedIssues).
func (l *legionPlan) planned(w int) bool {
	return l.issues[w].place%3 != 2
}

// worked answers the worked index of the issue at plan index, and whether Legion worked it.
func (l *legionPlan) worked(index int) (int, bool) {
	w := index - l.first
	return w, w >= 0 && w < len(l.issues)
}

// settleStatuses gives each worked issue the status its stored row says: done for a closed row,
// which writeIssues closes, and for an open row its own status from the cycle, or in_progress
// where the cycle gave it done.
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

// files answers the filing event records, and whether it records one: the first event of an issue
// a Legion session filed is that issue's `issue.created` (fillerEvent).
func (l *legionPlan) files(event eventRow) (legionFiling, bool) {
	if event.owner != "issue" || event.seq != 1 {
		return legionFiling{}, false
	}
	filing, filed := l.filings[event.index]
	return filing, filed
}

// actor answers the actor of the filler event at position, event of the plan, where the Legion
// history decides it, and false where it does not. A filing is written by its filer's session.
// On a worked issue the update turn is the daemon's own session, which carries no title
// (legion.DaemonSession), and every other session turn is the session of the role whose stretch
// holds the event's seq (legionRoleStretch), titled with the issue; the seed's person's turns
// stay the person's. A retitled implementer (legionRetitleEvery) writes the second half of its
// stretch under the reviewer's title.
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

// titledActor is the actor of the session of role on worked issue w, carrying the title of the
// role titled on that issue as an event's actor carries it (actor.origin.session_title), which the
// session_titles trigger records (20261117100015).
func (l *legionPlan) titledActor(plan *seedPlan, w int, role, titled string) string {
	return fmt.Sprintf(`{"kind":"session","id":%q,"origin":{"session_title":%q}}`,
		legionSessionID(w, role), legionTitle(titled, plan.issues[l.first+w].Key))
}

// legionSessionID is the id of the session of role on worked issue w.
func legionSessionID(w int, role string) string {
	return uuidFor("legion session", w*len(legionRoles)+slices.Index(legionRoles, role))
}

// legionTitle is the title a session of role working issue gives itself, the shape
// legion.ParseSessionTitle reads (packages/pi-legion/src/session-title.ts).
func legionTitle(role, issue string) string {
	return "Legion " + role + " · " + issue
}

// issueCreatedPayload is the payload of the `issue.created` of an issue a Legion session filed,
// event in the plan, as the create route builds one (api's createIssue, over
// model.NewIssueEventPayload): the issue as its row holds it (payload, issuePayloads), in
// triage and open as every issue is created, written at the event's moment, `changed` naming
// each field the new issue holds a value in, and the event's seq as the issue's last_seq. Its
// key, title and primary document are what the keyword fill reads of it, and its parent and
// ancestors what a filing's class reads (metrics' readFilings).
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

// createdFields is an issue.created's `changed`: each field the new issue holds a value in, in
// the order api's issueChangedFields names them, of the fields the seeded payload carries.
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

// writeLegion writes the Legion history (legionPlan) and drains the change rows its stored rows'
// triggers left pending into the delivery change log with the server's own drain
// (delivery.DrainPending), as a server's boot drains them before it serves.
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

// legionObservationColumns are the columns of legion_observations the history writes; the id is
// drawn as each row lands, in the order the rows are written.
var legionObservationColumns = []string{"project", "issue_key", "field", "value", "observed_at"}

// writeLegionObservations writes the observations of every worked issue, then the project's
// admission blocks and its settings. Each transaction takes the observations' lock before its
// rows draw their ids (legion.ObservationsLockKey), as every writer of the table does.
func (r *seedRun) writeLegionObservations(ctx context.Context, project string) error {
	if err := r.inBatches(ctx, "legion observations", len(r.legion.issues), legionBatchIssues,
		func(ctx context.Context, tx pgx.Tx, from, to int) error {
			var rows [][]any
			for w := from; w < to; w++ {
				rows = append(rows, r.legionObservationRows(project, w)...)
			}
			return copyLegionObservations(ctx, tx, rows)
		}); err != nil {
		return err
	}
	rows, err := r.legionProjectObservationRows(project)
	if err != nil {
		return err
	}
	return r.inTransaction(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return copyLegionObservations(ctx, tx, rows)
	})
}

// copyLegionObservations copies rows into legion_observations under the observations' lock.
func copyLegionObservations(ctx context.Context, tx pgx.Tx, rows [][]any) error {
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock($1, 0)`, legion.ObservationsLockKey); err != nil {
		return fmt.Errorf("take the Legion observations' lock: %w", err)
	}
	_, err := tx.CopyFrom(ctx, pgx.Identifier{"legion_observations"}, legionObservationColumns, pgx.CopyFromRows(rows))
	return err
}

// legionLife is when worked issue w's Legion life starts and ends: from its creation to its close
// for a closed issue, which writeIssues closes a tenth of the span after its creation, and to the
// end of the seed's span for an open one.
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
// and its wait in turn. Every legionLateEvery-th row is written before the one ahead of it.
func (r *seedRun) legionObservationRows(project string, w int) [][]any {
	l := r.legion
	key := r.plan.issues[l.first+w].Key
	root := r.plan.issues[l.first+l.trees[l.issues[w].tree].root].Key
	start, end := r.legionLife(w)
	span := int64(end.Sub(start) / time.Second)
	n := l.observations(w)
	claims := n * legionClaimShare / 100
	others := n - claims
	// The phases are the odd-numbered of the other observations, the tree being the 0th.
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
	for j := legionLateEvery - 1; j < len(rows); j += legionLateEvery {
		rows[j-1], rows[j] = rows[j], rows[j-1]
	}
	return rows
}

// claimState is the state of the at-th of a role's total claim observations: launching,
// shim_connected, registered and ready, then working and suspended in turn, and retired last.
// No two states one after the other are alike, as the sampler writes a row only where a value
// moved.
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

// legionAdmissionCap is the slot cap every admission block names.
const legionAdmissionCap = 6

// legionProjectObservationRows is the project's own observations, under the empty issue key: its
// settings once, at the first worked issue's creation, and LegionAdmissionBlocks admission
// blocks spread evenly from then to the end of the span, each in the members the daemon sends
// (legion.Admission, as the intake records it). Block k's waiting line is the open rows from its
// line's offset, and its line moves at two blocks of each three: every third repeats the line
// before it and moves only its active slots, which moves no waiting reason (legion.SameLine).
// Every fourth line holds one root blocked by the next.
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

// legionTupleCounts is how many workflow tuples one worked issue's plan nodes and runs hold,
// which its stored row keeps (issue_facts' plan_tuples and run_tuples).
type legionTupleCounts struct {
	plan, run int64
}

// legionRun is one run of a step of a worked issue: its kind, its place in the plan's steps (0
// for a merge), its role, and whether it failed and returned its task to the implementer's step.
type legionRun struct {
	kind   string
	place  int
	role   string
	failed bool
}

// legionReturnPlace is the place of the implementer's step, where a failed run returns its task.
const legionReturnPlace = 2

// legionRuns are the runs of every worked issue, in the order they ran: the plan's steps
// (legionPlanSteps' last version), a check that fails once and a review that sends the work back
// once, and the merge. The checker's is a role the deployment defines, outside Legion's own, so
// the facts' fallback timeline reads its runs (metrics' readRuns).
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

// legionPlanSteps are the steps of the one task of each version of a plan, oldest first: the
// owner adds the checker, then the acceptance, swaps the review and the test, and puts them back.
var legionPlanSteps = [planVersionsPerNode][]string{
	{"planner", roleImplementer, roleTester, roleReviewer},
	{"planner", roleImplementer, "checker", roleTester, roleReviewer},
	{"planner", roleImplementer, "checker", roleTester, roleReviewer, "acceptance:owner"},
	{"planner", roleImplementer, "checker", roleReviewer, roleTester, "acceptance:owner"},
	{"planner", roleImplementer, "checker", roleTester, roleReviewer, "acceptance:owner"},
}

// legionTask is the id of the one task of every plan and every run.
const legionTask = "work"

// legionModel is the model every run's agent names.
const legionModel = "anthropic/claude-opus-4-5"

// workflowNodeColumns and workflowTupleColumns are the columns of workflow_nodes and
// workflow_tuples the history writes; a tuple's seq is drawn as it lands, in the order written.
var (
	workflowNodeColumns  = []string{"kind", "id", "supertag", "visibility", "state", "attributes", "made_at", "made_by", "source_event"}
	workflowTupleColumns = []string{"from_kind", "from_id", "kind", "to_kind", "to_id", "at", "who", "source_event", "asserted"}
)

// workflowAttribute is one field one write of a node states: its name, the value the node row
// holds, as JSON, and the text its value tuple holds (workflowstore's attribute).
type workflowAttribute struct {
	name  string
	value json.RawMessage
	text  string
}

// textAttribute, numberAttribute and momentAttribute state a text, a number and a moment as
// workflowstore's writes state them: a moment in UTC as RFC 3339 with its fraction.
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

// jsonString is value as a JSON string. json.Marshal refuses no string, since it replaces
// invalid UTF-8, so the error is dropped.
func jsonString(value string) json.RawMessage {
	encoded, _ := json.Marshal(value)
	return encoded
}

// workflowNode is one node of the workflow store as the writes that made and moved it leave it:
// its row, and its tuples, each write's value tuples in the order it states them and its
// relations after them (workflowstore's putNode).
type workflowNode struct {
	row    []any
	tuples [][]any
}

// newWorkflowNode builds the node kind id from its writes, each its moment, the attributes it
// sets and the relations it states. The first write makes the node, so the row's attributes are
// every write's and its made_at is the first write's.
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

// workflowWrite is one write of a node: its moment, the attributes it sets, and the relations it
// states, each a kind, a target kind and a target id.
type workflowWrite struct {
	at         time.Time
	attributes []workflowAttribute
	relations  [][3]string
}

// writeLegionWorkflow writes every worked issue's plan node, where it has one (legionPlan.planned),
// and its runs, and answers the count of each issue's tuples by worked index. The writer of every
// node and tuple is the project's daemon, as the steps route writes it.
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

// legionNodes is worked issue w's plan node, where it has one, and its runs. The plan node is
// the plan of the issue's one run, written as workflowstore.PutPlan writes it: the first write
// states the issue, the project, the generation and the plan's fact (its source, its document,
// its version and its tasks) and the `part_of` relation, and each later version replaces the
// fact whole. Each run is written as workflowstore.PutStep's two writes leave it: its start,
// which names its identity and makes it with its `part_of`, and its end, which sets its result
// and its report with the `reports` relation, and a failed run's return. The last run of an open
// issue has not ended.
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
		// The open issue's last run is still running: its end has not come.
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

// legionFactsColumns are the columns of issue_facts the history writes, every column the table
// holds.
var legionFactsColumns = []string{
	"project_key", "issue_key", "opened_at", "closed_at", "hours_by_phase", "work_hours", "review_rounds",
	"root_key", "tree_depth", "slot_hours", "waiting_reason", "work_first_at", "work_last_at", "updated_at",
	"backlog_or_icebox_hours", "queued_hours", "started_at", "merged_at", "bars", "idle_by_role",
	"slot_wait_hours", "sent_back", "implementing_after_first_review", "testing_after_first_review",
	"children", "repo", "as_of", "growth", "written_build", "plan_tuples", "run_tuples",
}

// writeLegionFacts writes the stored facts row of every worked issue, then the project's record
// of its whole read (issue_facts_computed). A row's opening, close and repository are its issue's,
// its root its tree's (legion.TreeRoot over the `tree` it names), its depth 1 under that root, its
// children its tree's other issues where it is the root, and its tuple counts its plan's and its
// runs' (tuples); its hours are shares of its life, standing in for what a pass would compute.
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

// legionFactsRow is the stored facts row of worked issue w.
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

// resolvedRepo is the repository the seed stores in the facts row of the issue at plan index: its
// own, else the nearest one up its parent chain, else its project's. A facts pass stores what
// legionfacts.ReadRepos answers instead, the chain's repository, else legionfacts.DefaultRepo, so
// where the chain names none the seed writes the project's repository as a stand-in, which the
// settling pass of a measurement recomputes.
func (r *seedRun) resolvedRepo(index int) string {
	project := r.plan.projects[r.plan.issues[index].Project]
	for at := index; at >= 0; at = r.plan.issues[at].Parent {
		if r.plan.issues[at].OwnRepo {
			return project.OwnRepo
		}
	}
	return project.Repo
}

// legionFilingColumns are the columns of issue_filings the history writes, every column the
// table holds.
var legionFilingColumns = []string{
	"issue_key", "project_key", "filed_at", "filer_role", "filer_issue", "filer_phase", "class", "root_key", "written_build",
}

// writeLegionFilings writes the stored filing of every issue a Legion session filed, in plan
// order: filed when its `issue.created` was written (firstIssueEventAt), by the role and the
// issue its session's title names, its root its tree's where Legion worked it and its own
// otherwise, since nothing above an issue Legion did not work is a Legion issue (legion.TreeChain).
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

// firstIssueEventAt is when the first filler event of the issue at plan index is dated, and
// whether the issue holds one: planEvents lays each issue's share of the issue budget out in plan
// order, so the issues before it hold index * count / over of them (share's running sum), and
// dates event p of the log at timeAt(p, Events).
func (r *seedRun) firstIssueEventAt(index int) (time.Time, bool) {
	budget := r.eventBudgets()[0]
	if share(index, budget.over, budget.count) == 0 {
		return time.Time{}, false
	}
	return timeAt(index*budget.count/budget.over, r.sizes.Events), true
}
