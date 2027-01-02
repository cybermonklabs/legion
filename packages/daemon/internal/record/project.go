package record

import (
	"context"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

func RankLess(a, b Issue) bool {
	if a.Rank == b.Rank {
		return a.Key < b.Key
	}
	return a.Rank < b.Rank
}

const DoneStatus = "done"

func AcceptedStatus(status string) bool {
	return status == DoneStatus || status == "retro"
}

const BasisNotYetAccepted = "a basis is an ancestor not yet accepted, so request a person's approval of the issue's own document"

var OutOfWorkflowStatuses = []string{"triage", "icebox", "backlog", "done"}

func OutOfWorkflow(status string) bool {
	return slices.Contains(OutOfWorkflowStatuses, status)
}

func LeftWorkflowForGood(status string) bool {
	return status == DoneStatus || status == "triage" || status == "icebox"
}

const EndChildRule = "The child's managing architect records a fold in Dispatch. " +
	"From the current parent's proven session, run dispatch issue-update --issue <child> --status done --folded-into <carrier> --reason '<why>'. " +
	"The carrier is the issue that takes over the work. The fold leaves the child's check results and open defects as recorded. " +
	"Before the fold, move each issue that is blocked_by the child onto the carrier: " +
	"dispatch issue blocker add --issue <dependent> --blocked-by <carrier> first, then dispatch issue blocker remove --issue <dependent> --blocked-by <child>. " +
	"Done starts those issues, and the Referenced by list of dispatch read names each of them as blocks, or as blocked_by in an older dispatch. " +
	"Before done on a running child, have its worker push the work that the carrier needs. " +
	"A fold ends the child's remaining work. An ordinary close can keep workers. " +
	"It keeps the agent and session of a retro it starts or finds open. " +
	"The pod stays while an agent it keeps still needs it. " +
	"A move out of the workflow keeps the running turn of any agent it keeps. " +
	"The daemon tells a kept phase turn that its phase work stops. " +
	"For a retro's agent, the notice also says the retro follows. " +
	"Unless the work of the child's open pull request should land, close that pull request with your own App (gh pr close). " +
	"When it is in the merge queue, first take it out (GraphQL dequeuePullRequest). " +
	"Do this before done, or at once after a done that you wrote first. " +
	"Use your managing architect session to move an active child to backlog. " +
	"To resume a child you parked, move it to todo in Dispatch when it can run. " +
	"Say why in a dispatch comment. " +
	"Write no status on a child that is already done. " +
	"After each move, read the child back (dispatch read --issue <KEY>)."

const StatusNotTakenYet = "Check Legion's record of the child before you rely on Legion having applied that status."

func InWorkflow(issue Issue) bool {
	return issue.Standing().InWorkflow(OutOfWorkflow)
}

func VerificationParked(issue Issue) bool {
	return issue.Phase == phase.Verifying && (issue.Status == "backlog" || issue.Status == "icebox")
}

func CheckerStartsIn(issue Issue) bool {
	return issue.StoppedBy == "" && !VerificationParked(issue)
}

func RunsAgain(issue Issue) bool {
	return InWorkflow(issue) && issue.Phase != phase.Verifying
}

func OnNextChange(issue Issue) bool {
	return issue.NextChange != 0 && issue.NextChange == issue.Generation
}

func CarriedNow(defect Defect, issue Issue) bool {
	if defect.CarriedBy == 0 {
		return false
	}
	if defect.Kind == DefectKindCheck || defect.Kind == DefectKindProduction {
		return true
	}
	return defect.CarriedBy == issue.Generation
}

func Stopped(issue Issue) bool { return !InWorkflow(issue) || issue.Lingers() }

func StandsAt(issue Issue) phase.Phase {
	return StandsAtOf(issue.Phase, issue.Hold)
}

func StandsAtOf(at phase.Phase, hold *Hold) phase.Phase {
	if at == phase.Held && hold != nil && hold.From != "" {
		return hold.From
	}
	return at
}

func StandsIn(issue Issue, phases ...phase.Phase) bool {
	return slices.Contains(phases, StandsAt(issue))
}

func AcceptedPhase(p phase.Phase) bool {
	return p == phase.Retro || p == phase.Merging
}

func Accepted(issue Issue) bool {
	return AcceptedPhase(StandsAt(issue))
}

func BasisAcceptance(ctx context.Context, store Store, tx pgx.Tx, ancestor string) (string, *Issue, error) {
	shown, _, err := CopyAcceptance(ctx, store, tx, ancestor)
	if err != nil || shown != "" {
		return shownAccepted(ancestor, shown), nil, err
	}
	recorded, err := recordByKey(ctx, store, tx, ancestor)
	if err != nil {
		return "", nil, err
	}
	return recordAcceptance(ancestor, recorded, true, true), recorded, nil
}

func CopyAcceptance(ctx context.Context, store Store, tx pgx.Tx, ancestor string) (string, bool, error) {
	mirrored, err := store.DispatchIssuesOf(ctx, tx, []string{ancestor})
	if err != nil {
		return "", false, fmt.Errorf("read the Dispatch mirror of ancestor %s: %w", ancestor, err)
	}
	for _, row := range mirrored {
		if row.Key == ancestor {
			if AcceptedStatus(row.Status) {
				return row.Status, true, nil
			}
			return "", true, nil
		}
	}
	return "", false, nil
}

func SeedAcceptance(ctx context.Context, store Store, tx pgx.Tx, ancestor string) (string, error) {
	shown, held, err := CopyAcceptance(ctx, store, tx, ancestor)
	if err != nil {
		return "", err
	}
	if shown != "" {
		return shownAccepted(ancestor, shown), nil
	}
	recorded, err := recordByKey(ctx, store, tx, ancestor)
	if err != nil {
		return "", err
	}
	dispatchStatus := !held && recorded != nil
	return recordAcceptance(ancestor, recorded, dispatchStatus, false), nil
}

func shownAccepted(ancestor, status string) string {
	if status == "" {
		return ""
	}
	return fmt.Sprintf("Dispatch shows %s %s", ancestor, status)
}

func recordByKey(ctx context.Context, store Store, tx pgx.Tx, ancestor string) (*Issue, error) {
	rows, err := store.IssuesByKey(ctx, tx, []string{ancestor})
	if err != nil {
		return nil, fmt.Errorf("read the record of ancestor %s: %w", ancestor, err)
	}
	var recorded *Issue
	for i := range rows {
		if rows[i].Key == ancestor {
			recorded = &rows[i]
		}
	}
	return recorded, nil
}

func recordAcceptance(ancestor string, recorded *Issue, dispatchStatus, recordedDone bool) string {
	switch {
	case recorded == nil:
		return ""
	case dispatchStatus && AcceptedStatus(recorded.DispatchStatus):
		return shownAccepted(ancestor, recorded.DispatchStatus)
	case recordedDone && recorded.Status == DoneStatus:
		return fmt.Sprintf("The daemon records %s %s", ancestor, recorded.Status)
	case Accepted(*recorded):
		return fmt.Sprintf("The daemon records %s in %s", ancestor, StandsAt(*recorded))
	}
	return ""
}

func HeldFor(issue Issue, reason HoldReason) bool {
	return HeldForOf(issue.Phase, issue.Hold, reason)
}

func HeldForOf(at phase.Phase, hold *Hold, reason HoldReason) bool {
	return at == phase.Held && hold != nil && hold.Reason == reason
}

func Ancestors(issue Issue, byKey map[string]Issue) []Issue {
	if claim.IsTreeRoot(issue.Key, issue.Tree) {
		return nil
	}
	above := make([]Issue, 0, 4)
	seen := map[string]bool{issue.Key: true}
	for key := issue.Parent; key != nil && !seen[*key]; {
		seen[*key] = true
		parent, recorded := byKey[*key]
		if !recorded {
			break
		}
		above = append(above, parent)
		if parent.Key == issue.Tree {
			return above
		}
		key = parent.Parent
	}
	if root, recorded := byKey[issue.Tree]; recorded && !seen[issue.Tree] {
		above = append(above, root)
	}
	return above
}

func chainOf(byKey, above map[string]Issue) map[string]Issue {
	chain := make(map[string]Issue, len(byKey)+len(above))
	maps.Copy(chain, byKey)
	maps.Copy(chain, above)
	return chain
}

type passChain struct {
	issues         []Issue
	above          map[string]Issue
	keyed, chained map[string]Issue
}

func (p *passChain) own() map[string]Issue {
	if p.keyed == nil {
		p.keyed = byKey(p.issues)
	}
	return p.keyed
}

func (p *passChain) chain() map[string]Issue {
	if p.chained == nil {
		p.chained = chainOf(p.own(), p.above)
	}
	return p.chained
}

func (p *passChain) over(issues []Issue, above map[string]Issue) bool {
	switch {
	case p == nil || len(issues) != len(p.issues) || len(above) != len(p.above):
		return false
	case len(issues) > 0 && &issues[0] != &p.issues[0]:
		return false
	}
	return len(above) == 0 || reflect.ValueOf(above).UnsafePointer() == reflect.ValueOf(p.above).UnsafePointer()
}

func passOver(issues []Issue, facts LineFacts) *passChain {
	if facts.pass.over(issues, facts.Parents) {
		return facts.pass
	}
	return &passChain{issues: issues, above: facts.Parents}
}

type LineKind int

const (
	LineReturning LineKind = iota + 1
	LineAnswered
	LineQueuedRoot
	LineFirstPhase
	LineWaitingOnIssue
)

func (k LineKind) String() string {
	switch k {
	case LineReturning:
		return "returning"
	case LineAnswered:
		return "answered"
	case LineQueuedRoot:
		return "queued_root"
	case LineFirstPhase:
		return "first_phase"
	case LineWaitingOnIssue:
		return "waiting_on_issue"
	}
	return ""
}

type LinePart int

const (
	PartReturned LinePart = iota + 1
	PartStarting
)

func (p LinePart) String() string {
	switch p {
	case PartReturned:
		return "returned"
	case PartStarting:
		return "starting"
	}
	return ""
}

type LineEntry struct {
	Issue         Issue
	Kind          LineKind
	Band          string
	Priority      Priority
	Part          LinePart
	PartPlace     int
	Since         time.Time
	Holds         bool
	Waits         []string
	WaitingOn     string
	ReadyTaskWork bool
}

type LineFacts struct {
	Lifecycles   map[string]treelifecycle.Lifecycle
	Gates        map[string]TreeGate
	Owed         map[string]OwedStart
	OwedRows     []OwedStart
	Parents      map[string]Issue
	Roots        map[string]Issue
	Now          time.Time
	RankState    RankState
	RankCurrent  bool
	RankRanked   int
	RankRefresh  bool
	RankReason   string
	RankFallback bool
	Held         map[string][]string
	ChildWaits   map[string]ChildWait
	Waits        map[string]StartedWait
	// An empty entry supplies no reason to release a slot. An absent entry uses legacy issue links.
	TaskIssueWaits      map[string][]string
	ReadyTaskWork       map[string]bool
	StoppedIssues       map[string]bool
	NativeTaskIssues    map[string]bool
	TaskTrees           map[string]bool
	ApprovedTrees       map[string]bool
	DesignGateOff       bool
	DeclaredWaits       map[string]RunWait
	DeclaredWaitReturns map[string]struct{}
	BlockerWaiters      []string
	VisibleBlockers     map[string]VisibleBlockers
	Rule                SlotRule
	StartedParentWaits  map[string]ChildWait
	childrenFirst       map[string]ChildWait
	pass                *passChain
}

func (f LineFacts) KeepsSlot(issue Issue) bool {
	return f.Rule.KeepsSlot(issue) || f.NativeTaskIssues[issue.Key] && InWorkflow(issue)
}

func (f LineFacts) NeedsSlot(issue, root Issue, live bool) bool {
	return !f.StoppedIssues[issue.Key] && live && !root.Lingers() && f.KeepsSlot(issue)
}

// MembersEnter reports whether the members of a tree may take their first phase: at once when Dispatch
// shows the root's work running as tasks (TaskTrees), and otherwise once the root's design gate lets
// the tree through.
func (f LineFacts) MembersEnter(tree string) bool {
	return f.TaskTrees[tree] || f.designGateLets(tree)
}

// DesignGateHolds reports whether the design gate holds the issue's first phase. A root's own first
// phase waits on its gate even when its members run as tasks.
func (f LineFacts) DesignGateHolds(issue Issue) bool {
	if claim.IsTreeRoot(issue.Key, issue.Tree) {
		return !f.designGateLets(issue.Tree)
	}
	return !f.MembersEnter(issue.Tree)
}

// designGateLets: a switched-off gate holds nothing, also with no row; a gated tree goes through once
// its row opens or Dispatch shows a person's approval of the root's documents (ApprovedTrees).
func (f LineFacts) designGateLets(tree string) bool {
	return f.DesignGateOff || f.ApprovedTrees[tree] || f.Gates[tree].Open()
}

func (f LineFacts) InSlotlessPhase(issue Issue) bool {
	return f.Rule.InSlotlessPhase(issue)
}

type ChildWait struct {
	Parent string
	Open   []OpenChild
}

type OpenChild struct {
	Key      string
	Status   string
	Released bool
	Cycle    string
}

func treeRoots(issues []Issue) []string {
	roots := make([]string, 0, len(issues))
	for _, issue := range issues {
		if claim.IsTreeRoot(issue.Key, issue.Tree) {
			roots = append(roots, issue.Key)
		}
	}
	return roots
}

func ReadLifecycles(ctx context.Context, tx pgx.Tx, store Store, project string, issues []Issue) (map[string]treelifecycle.Lifecycle, error) {
	token, err := claim.ProjectToken(project)
	if err != nil {
		return nil, err
	}
	return store.TreeLifecycles(ctx, tx, token, treeRoots(issues))
}

func ReadParents(ctx context.Context, tx pgx.Tx, store Store, project string, issues []Issue) (map[string]Issue, error) {
	held := make(map[string]struct{}, len(issues))
	for _, issue := range issues {
		held[issue.Key] = struct{}{}
	}
	var missing []string
	for _, issue := range issues {
		if issue.Parent == nil {
			continue
		}
		if _, inHand := held[*issue.Parent]; !inHand && !slices.Contains(missing, *issue.Parent) {
			missing = append(missing, *issue.Parent)
		}
	}
	if len(missing) == 0 {
		return map[string]Issue{}, nil
	}
	rows, err := store.AncestorsOf(ctx, tx, project, missing)
	if err != nil {
		return nil, err
	}
	parents := make(map[string]Issue, len(rows))
	for _, row := range rows {
		parents[row.Key] = row
	}
	return parents, nil
}

func ReadTreeRoots(ctx context.Context, tx pgx.Tx, store Store, project string, issues []Issue) (map[string]Issue, error) {
	held := make(map[string]struct{}, len(issues))
	for _, issue := range issues {
		held[issue.Key] = struct{}{}
	}
	var missing []string
	for _, issue := range issues {
		if _, inHand := held[issue.Tree]; !inHand {
			held[issue.Tree] = struct{}{}
			missing = append(missing, issue.Tree)
		}
	}
	if len(missing) == 0 {
		return map[string]Issue{}, nil
	}
	rows, err := store.IssuesOf(ctx, tx, project, missing)
	if err != nil {
		return nil, err
	}
	roots := make(map[string]Issue, len(rows))
	for _, row := range rows {
		roots[row.Key] = row
	}
	return roots, nil
}

func ReadIssuesAndTreeRoots(ctx context.Context, tx pgx.Tx, store Store, project string, keys []string) (map[string]Issue, error) {
	read, err := store.IssuesOf(ctx, tx, project, slices.Compact(keys))
	if err != nil {
		return nil, err
	}
	issues := make(map[string]Issue, len(read))
	for _, issue := range read {
		issues[issue.Key] = issue
	}
	roots, err := ReadTreeRoots(ctx, tx, store, project, read)
	if err != nil {
		return nil, err
	}
	maps.Copy(issues, roots)
	return issues, nil
}

func ReadTreeGates(ctx context.Context, tx pgx.Tx, store Store, issues []Issue, steps []DesignStep) (map[string]TreeGate, error) {
	return gatesOf(ctx, tx, store, treeRoots(issues), steps)
}

func gatesOf(ctx context.Context, tx pgx.Tx, store Store, roots []string, steps []DesignStep) (map[string]TreeGate, error) {
	rows, err := store.Gates(ctx, tx, roots)
	if err != nil {
		return nil, err
	}
	gates := make(map[string]TreeGate, len(roots))
	for _, root := range roots {
		gates[root] = TreeGate{Steps: steps, Rows: rows[root]}
	}
	return gates, nil
}

func ReadLineFacts(ctx context.Context, tx pgx.Tx, store Store, project string, issues []Issue, steps []DesignStep) (LineFacts, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return LineFacts{}, err
	}
	lifecycles, err := ReadLifecycles(ctx, tx, store, project, issues)
	if err != nil {
		return LineFacts{}, err
	}
	parents, err := ReadParents(ctx, tx, store, project, issues)
	if err != nil {
		return LineFacts{}, err
	}
	roots, err := ReadTreeRoots(ctx, tx, store, project, issues)
	if err != nil {
		return LineFacts{}, err
	}
	gates, err := gatesOf(ctx, tx, store, append(treeRoots(issues), slices.Sorted(maps.Keys(roots))...), steps)
	if err != nil {
		return LineFacts{}, err
	}
	rows, err := store.OwedStarts(ctx, tx, project)
	if err != nil {
		return LineFacts{}, err
	}
	owed := make(map[string]OwedStart, len(rows))
	for _, row := range rows {
		if _, seen := owed[row.Issue]; !seen {
			owed[row.Issue] = row
		}
	}
	facts := LineFacts{Lifecycles: lifecycles, Gates: gates, Parents: parents, Roots: roots, Owed: owed, OwedRows: rows,
		DesignGateOff: steps != nil && len(steps) == 0}
	if err := facts.readDeclaredWaits(ctx, tx, store, project, issues); err != nil {
		return LineFacts{}, err
	}
	pass := &passChain{issues: issues, above: facts.Parents}
	facts.pass = pass
	if facts.childrenFirst, facts.StartedParentWaits, err = readChildWaits(ctx, tx, store, project, facts, pass); err != nil {
		return LineFacts{}, err
	}
	return facts, nil
}

func ReadLineFactsUnder(ctx context.Context, tx pgx.Tx, store Store, project string, issues []Issue, steps []DesignStep,
	rule SlotRule,
) (LineFacts, error) {
	facts, err := ReadLineFacts(ctx, tx, store, project, issues, steps)
	if err != nil {
		return LineFacts{}, err
	}
	facts.Rule = rule.OrMain()
	return facts, nil
}

func GateOpen(gate DesignGate) bool {
	if gate.Verdict == nil || gate.OnBasis() {
		return approvedAtLatest(gate)
	}
	return gate.Verdict.Current && gate.Verdict.Version >= gate.LatestVersion
}

func approvedAtLatest(gate DesignGate) bool {
	return gate.ApprovedVersion != nil && *gate.ApprovedVersion == gate.LatestVersion
}

func DigestOwed(gate DesignGate) bool {
	return gate.Verdict != nil && gate.Verdict.Version < gate.LatestVersion
}

func ToldStanding(gate DesignGate) bool {
	if gate.Verdict != nil && gate.ToldOpen != nil {
		return *gate.ToldOpen
	}
	return GateOpen(gate)
}

func ToldOpenAfter(told bool, gate DesignGate) *bool {
	switch {
	case gate.Verdict == nil:
		return nil
	case !DigestOwed(gate), gate.OnBasis() && GateOpen(gate):
		told = GateOpen(gate)
	}
	return &told
}

func TreeSteps(deployment []DesignStep, gates map[DesignStep]DesignGate) []DesignStep {
	if _, registered := gates[DesignStepCriteria]; !registered || !JoinsByRegistration(deployment, DesignStepCriteria) {
		return deployment
	}
	return append(slices.Clip(deployment), DesignStepCriteria)
}

func JoinsByRegistration(deployment []DesignStep, step DesignStep) bool {
	return step == DesignStepCriteria && slices.Contains(deployment, DesignStepSpec) && !slices.Contains(deployment, DesignStepCriteria)
}

func TakesStep(deployment []DesignStep, step DesignStep) bool {
	return slices.Contains(deployment, step) || JoinsByRegistration(deployment, step)
}

type TreeGate struct {
	Steps []DesignStep
	Rows  map[DesignStep]DesignGate
}

func (g TreeGate) Required() []DesignStep {
	steps := TreeSteps(g.Steps, g.Rows)
	if len(steps) == 0 {
		return []DesignStep{DesignStepSpec}
	}
	return steps
}

func (g TreeGate) Open() bool {
	return g.openBy(GateOpen)
}

func (g TreeGate) ToldOpen() bool {
	return g.openBy(ToldStanding)
}

// PublishedOpen is the readiness the pull request check reads: a later draft does not close it while
// the approval of an earlier version stands, so a draft removes no queued pull request. A verdict, a
// basis or a carried copy decides as GateOpen does, as Dispatch or the ancestor answers for those.
func (g TreeGate) PublishedOpen() bool {
	return g.openBy(func(gate DesignGate) bool {
		underDraft := gate.Verdict == nil && gate.Basis == nil && !gate.Carried && gate.EverOpened &&
			gate.ApprovedVersion != nil && *gate.ApprovedVersion < gate.LatestVersion
		return GateOpen(gate) || underDraft
	})
}

func (g TreeGate) openBy(open func(DesignGate) bool) bool {
	for _, step := range g.Required() {
		if row, registered := g.Rows[step]; !registered || !open(row) {
			return false
		}
	}
	return true
}

func (g TreeGate) EverOpened() bool {
	for _, step := range g.Required() {
		if row, registered := g.Rows[step]; !registered || !row.EverOpened {
			return false
		}
	}
	return true
}

func (g TreeGate) OpenedAt() time.Time {
	if !g.Open() {
		return time.Time{}
	}
	var at time.Time
	for _, step := range g.Required() {
		at = later(at, g.Rows[step].openedAt())
	}
	return at
}

func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

func AtWork(issue Issue, gate TreeGate) bool {
	switch issue.Phase {
	case phase.Planning, phase.Implementing, phase.Testing, phase.Reviewing, phase.Step, phase.Retro:
		return true
	case phase.Merging:
		return true
	case phase.Admitted:
		return claim.IsTreeRoot(issue.Key, issue.Tree) && !gate.EverOpened()
	default:
		return false
	}
}

func KeepsSlot(issue Issue) bool {
	return MainRule.KeepsSlot(issue)
}

func NeedsSlot(issue, root Issue, live bool) bool {
	return MainRule.NeedsSlot(issue, root, live)
}

func CanWaitOnPerson(root Issue, gate TreeGate, slotted bool) bool {
	return slotted && root.Phase == phase.Admitted && !root.Lingers() && InWorkflow(root) && AtWork(root, gate)
}

func CatchesUp(issue Issue, gate TreeGate, slotted bool) bool {
	if !claim.IsTreeRoot(issue.Key, issue.Tree) || issue.Lingers() {
		return false
	}
	if issue.Phase == phase.AwaitingPerson {
		return true
	}
	if gate.Open() {
		if issue.Phase == phase.Admitted {
			return true
		}
	}
	return CanWaitOnPerson(issue, gate, slotted)
}

func Waiting(issues []Issue, slots []Slot, facts LineFacts) ([]LineEntry, []HeldIssue) {
	slotted := make(map[string]struct{}, len(slots))
	for _, slot := range slots {
		slotted[slot.Issue] = struct{}{}
	}
	pass := passOver(issues, facts)
	byKey := pass.own()
	queued := queuedRoots(issues, facts)
	live := liveRoots(issues, facts, queued)
	queuedKeys := make(map[string]struct{}, len(queued))
	unopened := make(map[string]struct{}, len(queued))
	for _, issue := range queued {
		queuedKeys[issue.Key] = struct{}{}
		if _, holds := slotted[issue.Key]; AwaitsPromotion(issue, facts.Lifecycles[issue.Key], facts.Gates[issue.Key], holds) {
			unopened[issue.Key] = struct{}{}
		}
	}
	inUnopenedTree := func(issue Issue) bool {
		_, unopenedTree := unopened[issue.Tree]
		return unopenedTree
	}
	heldFacts := HeldFacts{ByKey: byKey, Live: live, Facts: facts}
	var heldRows []HeldIssue
	hold := func(issue Issue) {
		reason, heldBy := HeldReasonOf(issue, heldFacts)
		heldRows = append(heldRows, HeldIssue{Issue: issue.Key, Reason: reason, HeldBy: heldBy})
	}

	type timed struct {
		entry LineEntry
		at    time.Time
		id    int64
	}
	var returned []timed
	returnsBeforeFirstWork := make(map[string]struct{})
	for _, issue := range issues {
		if issue.Answered() {
			_, holds := slotted[issue.Key]
			returned = append(returned, timed{entry: LineEntry{Issue: issue, Kind: LineAnswered, Holds: holds},
				at: later(*issue.Awaiting.AnsweredAt, facts.Gates[issue.Tree].OpenedAt())})
			continue
		}
		if _, waitingAsRoot := queuedKeys[issue.Key]; waitingAsRoot || inUnopenedTree(issue) {
			hold(issue)
			continue
		}
		if _, slotHolder := slotted[issue.Key]; slotHolder {
			hold(issue)
			continue
		}
		root, recorded := byKey[issue.Tree]
		_, running := live[issue.Tree]
		if !recorded || !facts.NeedsSlot(issue, root, running) {
			hold(issue)
			continue
		}
		owed, owes := facts.Owed[issue.Key]
		marked := issue.ReleasedForWaitAt != nil
		if wait, waits := facts.Waits[issue.Key]; marked || (owes && waits) {
			at, id := owed.CreatedAt, owed.ID
			if marked {
				at, id = *issue.ReleasedForWaitAt, 0
			}
			returnsBeforeFirstWork[issue.Key] = struct{}{}
			returned = append(returned, timed{entry: LineEntry{Issue: issue, Kind: LineWaitingOnIssue,
				Waits: wait.Issues, WaitingOn: wait.WaitingOn}, at: at, id: id})
			continue
		}
		if !owes && facts.ReadyTaskWork[issue.Key] && !root.AwaitingPerson() &&
			(issue.Key == issue.Tree || facts.MembersEnter(issue.Tree)) {
			returnsBeforeFirstWork[issue.Key] = struct{}{}
			returned = append(returned, timed{entry: LineEntry{Issue: issue, Kind: LineReturning, ReadyTaskWork: true}, at: issue.MovedAt})
			continue
		}
		if !owes {
			hold(issue)
			continue
		}
		returned = append(returned, timed{entry: LineEntry{Issue: issue, Kind: LineReturning}, at: owed.CreatedAt, id: owed.ID})
	}

	var starting []LineEntry
	for _, issue := range queued {
		if issue.Answered() {
			hold(issue)
			continue
		}
		_, holds := slotted[issue.Key]
		if _, awaits := unopened[issue.Key]; !awaits {
			hold(issue)
			continue
		}
		if len(liveAncestry(issue, live)) > 0 {
			hold(issue)
			continue
		}
		starting = append(starting, LineEntry{Issue: issue, Kind: LineQueuedRoot, Holds: holds})
	}
	for _, issue := range issues {
		if _, returns := returnsBeforeFirstWork[issue.Key]; returns {
			continue
		}
		_, waitingAsRoot := queuedKeys[issue.Key]
		if !firstPhaseStartsNow(issue, waitingAsRoot, unopened, heldFacts) {
			hold(issue)
			continue
		}
		gate := facts.Gates[issue.Tree]
		_, holds := slotted[issue.Key]
		entry := LineEntry{Issue: issue, Kind: LineFirstPhase, Holds: holds}
		if claim.IsTreeRoot(issue.Key, issue.Tree) {
			returned = append(returned, timed{entry: entry, at: gate.OpenedAt()})
			continue
		}
		starting = append(starting, entry)
	}
	byRank := func(left, right Issue) bool {
		if left.Tree != right.Tree {
			return RankLess(byKey[left.Tree], byKey[right.Tree])
		}
		return RankLess(left, right)
	}
	returnedByRank := facts.Rule.OrMain().Order == LineReturnedByRank
	sort.Slice(returned, func(i, j int) bool {
		left, right := returned[i], returned[j]
		if returnedByRank {
			return byRank(left.entry.Issue, right.entry.Issue)
		}
		if !left.at.Equal(right.at) {
			return left.at.Before(right.at)
		}
		if left.id != right.id {
			return left.id < right.id
		}
		return left.entry.Issue.Key < right.entry.Issue.Key
	})
	sort.Slice(starting, func(i, j int) bool {
		return starting[i].Issue.Key < starting[j].Issue.Key
	})

	line := make([]LineEntry, 0, len(returned)+len(starting))
	for _, waiting := range returned {
		entry := waiting.entry
		entry.Part, entry.Since = PartReturned, waiting.at
		line = append(line, entry)
	}
	for _, entry := range starting {
		entry.Part = PartStarting
		line = append(line, entry)
	}
	return line, heldRows
}

func firstPhaseStartsNow(issue Issue, queued bool, unopened map[string]struct{}, line HeldFacts) bool {
	if issue.Phase != phase.Admitted || issue.AwaitingPerson() || OutOfWorkflow(issue.Status) || queued {
		return false
	}
	root, recorded := line.ByKey[issue.Tree]
	if _, live := line.Live[issue.Tree]; !recorded || root.Lingers() || !live {
		return false
	}
	if _, awaits := unopened[issue.Tree]; awaits || (issue.MembersOwed && !issue.HandedOver) {
		return false
	}
	if root.AwaitingPerson() || line.Facts.DesignGateHolds(issue) {
		return false
	}
	if _, blocked := line.Facts.Held[issue.Key]; blocked {
		return false
	}
	_, waits := line.Facts.ChildWaits[issue.Key]
	return !waits
}

func WaitingIssues(line []LineEntry) []Issue {
	issues := make([]Issue, len(line))
	for i, entry := range line {
		issues[i] = entry.Issue
	}
	return issues
}

func queuedRoots(issues []Issue, facts LineFacts) []Issue {
	queued := make([]Issue, 0, len(issues))
	for _, issue := range issues {
		if QueuedRoot(issue, facts.Lifecycles[issue.Key], facts.Gates[issue.Key]) {
			queued = append(queued, issue)
		}
	}
	return queued
}

// QueuedRoot reports roots eligible for their first slot. A stopped root keeps its Dispatch
// status but cannot take a slot until it resumes.
func QueuedRoot(issue Issue, lifecycle treelifecycle.Lifecycle, gate TreeGate) bool {
	return issue.StoppedBy == "" && hasQueuedRootPlace(issue, lifecycle, gate)
}

func StoppedQueuedRoot(issue Issue, lifecycle treelifecycle.Lifecycle, gate TreeGate) bool {
	return issue.StoppedBy != "" && hasQueuedRootPlace(issue, lifecycle, gate)
}

func hasQueuedRootPlace(issue Issue, lifecycle treelifecycle.Lifecycle, gate TreeGate) bool {
	return issue.HandedOver && claim.IsTreeRoot(issue.Key, issue.Tree) &&
		!ran(issue, lifecycle, gate) && !issue.AwaitingPerson() && issue.Status == "todo"
}

func ran(issue Issue, lifecycle treelifecycle.Lifecycle, gate TreeGate) bool {
	gateSaysRan := gate.EverOpened() && !(issue.MembersOwed && (!lifecycle.OpenUnderWorkflow() || OnNextChange(issue)))
	return issue.HandedOverFrom == "" && (issue.CarriesRun() || gateSaysRan)
}

func AwaitsPromotion(root Issue, lifecycle treelifecycle.Lifecycle, gate TreeGate, holds bool) bool {
	return QueuedRoot(root, lifecycle, gate) && !(holds && root.HandedOverFrom == "")
}

func MembersReturnOwed(root Issue, lifecycle treelifecycle.Lifecycle, gate TreeGate) bool {
	return root.MembersOwed && root.HandedOver && claim.IsTreeRoot(root.Key, root.Tree) && gate.EverOpened() &&
		TreeRuns(root, lifecycle, gate)
}

func treeLive(root Issue, lifecycle treelifecycle.Lifecycle, gate TreeGate) bool {
	switch {
	case root.Lingers():
		return false
	case root.AwaitingPerson():
		return true
	}
	return lifecycle.OpenUnderWorkflow() || QueuedRoot(root, lifecycle, gate)
}

func TreeLive(ctx context.Context, store Store, tx pgx.Tx, root Issue, steps []DesignStep) (bool, error) {
	if root.Lingers() {
		return false, nil
	}
	if root.AwaitingPerson() {
		return true, nil
	}
	lifecycle, gate, err := RootFacts(ctx, store, tx, root, steps)
	if err != nil {
		return false, err
	}
	return treeLive(root, lifecycle, gate), nil
}

func TreeRuns(root Issue, lifecycle treelifecycle.Lifecycle, gate TreeGate) bool {
	return lifecycle.OpenUnderWorkflow() && !root.Lingers() && !QueuedRoot(root, lifecycle, gate)
}

func TreeRunning(ctx context.Context, store Store, tx pgx.Tx, root Issue, steps []DesignStep) (bool, error) {
	if !claim.IsTreeRoot(root.Key, root.Tree) || root.Lingers() {
		return false, nil
	}
	lifecycle, gate, err := RootFacts(ctx, store, tx, root, steps)
	if err != nil {
		return false, err
	}
	return TreeRuns(root, lifecycle, gate), nil
}

func OperatorHoldsTree(ctx context.Context, store Store, tx pgx.Tx, issue Issue) (bool, error) {
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return false, err
	}
	lifecycle, found, err := store.TreeLifecycle(ctx, tx, project, issue.Tree)
	if err != nil {
		return false, err
	}
	return found && lifecycle.HeldByOperator(), nil
}

// LocalStopTargets finds daemon-owned work among the issues Dispatch named.
// The source may record its own stop even when the operator holds the runtime.
func LocalStopTargets(ctx context.Context, store Store, tx pgx.Tx, project, source string, targets []string) ([]Issue, error) {
	rows, err := store.IssuesOf(ctx, tx, project, targets)
	if err != nil {
		return nil, err
	}
	held := map[string]bool{}
	local := rows[:0]
	for _, row := range rows {
		if row.Key != source {
			operator, read := held[row.Tree]
			if !read {
				operator, err = OperatorHoldsTree(ctx, store, tx, row)
				if err != nil {
					return nil, err
				}
				held[row.Tree] = operator
			}
			if operator {
				continue
			}
		}
		local = append(local, row)
	}
	return local, nil
}

func RunningRoots(issues []Issue, facts LineFacts) map[string]struct{} {
	running := make(map[string]struct{}, len(issues))
	for _, issue := range issues {
		if claim.IsTreeRoot(issue.Key, issue.Tree) && TreeRuns(issue, facts.Lifecycles[issue.Key], facts.Gates[issue.Key]) {
			running[issue.Key] = struct{}{}
		}
	}
	return running
}

func ReadRunningRoots(ctx context.Context, tx pgx.Tx, store Store, project string, issues []Issue, steps []DesignStep) (map[string]struct{}, error) {
	lifecycles, err := ReadLifecycles(ctx, tx, store, project, issues)
	if err != nil {
		return nil, err
	}
	gates, err := ReadTreeGates(ctx, tx, store, issues, steps)
	if err != nil {
		return nil, err
	}
	return RunningRoots(issues, LineFacts{Lifecycles: lifecycles, Gates: gates}), nil
}

func RootFacts(ctx context.Context, store Store, tx pgx.Tx, root Issue, steps []DesignStep) (treelifecycle.Lifecycle, TreeGate, error) {
	project, err := claim.ProjectToken(root.Project)
	if err != nil {
		return treelifecycle.Lifecycle{}, TreeGate{}, err
	}
	lifecycle, _, err := store.TreeLifecycle(ctx, tx, project, root.Key)
	if err != nil {
		return treelifecycle.Lifecycle{}, TreeGate{}, err
	}
	rows, err := store.GatesOf(ctx, tx, root.Key)
	if err != nil {
		return lifecycle, TreeGate{}, err
	}
	return lifecycle, TreeGate{Steps: steps, Rows: rows}, nil
}

func LiveRoots(issues []Issue, facts LineFacts) map[string]struct{} {
	return liveRoots(issues, facts, queuedRoots(issues, facts))
}

func liveRoots(issues []Issue, facts LineFacts, queued []Issue) map[string]struct{} {
	live := make(map[string]struct{}, len(issues))
	for _, issue := range issues {
		if claim.IsTreeRoot(issue.Key, issue.Tree) && treeLive(issue, facts.Lifecycles[issue.Key], facts.Gates[issue.Key]) {
			live[issue.Key] = struct{}{}
		}
	}
	for _, issue := range queued {
		live[issue.Key] = struct{}{}
	}
	for _, issue := range issues {
		if issue.Lingers() {
			delete(live, issue.Key)
		}
	}
	return live
}

func OwnSlots(issues []Issue, slots []Slot) []Slot {
	known := make(map[string]struct{}, len(issues))
	for _, issue := range issues {
		known[issue.Key] = struct{}{}
	}
	own := make([]Slot, 0, len(slots))
	for _, slot := range slots {
		if _, ok := known[slot.Issue]; ok {
			own = append(own, slot)
		}
	}
	return own
}
