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

var OutOfWorkflowStatuses = []string{"triage", "icebox", "backlog", "done"}

func OutOfWorkflow(status string) bool {
	return slices.Contains(OutOfWorkflowStatuses, status)
}

const EndChildRule = "End a child with your own status write in Dispatch. " +
	"Write done with a reason when the child's work is done, folded into another issue or no longer needed: " +
	"dispatch issue-update --issue <KEY> --status done --reason '<why>'. " +
	"For a fold, name the carrier in the reason: the issue that carries the work. " +
	"Before the done of a fold, move each issue that is blocked_by the child onto the carrier: " +
	"dispatch issue blocker add --issue <dependent> --blocked-by <carrier> first, then dispatch issue blocker remove --issue <dependent> --blocked-by <child>. " +
	"Done starts those issues, and the Referenced by list of dispatch read names each of them as blocks, or as blocked_by in an older dispatch. " +
	"Before done on a running child, have its worker push the work that the carrier needs. " +
	"Done stops workers the close does not keep. " +
	"It keeps the agent and session of a retro it starts or finds open. " +
	"A merged child's production-check worker is also kept. " +
	"The pod stays while an agent it keeps still needs it. " +
	"A move out of the workflow keeps the running turn of any agent it keeps. " +
	"The daemon tells a kept phase turn that its phase work stops. " +
	"For a retro's agent, the notice also says the retro follows. " +
	"Unless the work of the child's open pull request should land, close that pull request with your own App (gh pr close). " +
	"When it is in the merge queue, first take it out (GraphQL dequeuePullRequest). " +
	"Do this before done, or at once after a done that you wrote first. " +
	"Write backlog or icebox only when a person asked for that move, or as the first step of a restart. " +
	"A restart is backlog, then rerun_child. " +
	"Say why in a dispatch comment. " +
	"Write no status on a child that is already done, because a move out of done ends an open production check. " +
	"After each move, read the child back (dispatch read --issue <KEY>). " +
	"When the daemon set the move back, write it again."

const StatusNotTakenYet = "A status that you wrote and that the daemon has not taken yet does not count until read_record shows it."

func InWorkflow(issue Issue) bool {
	return issue.Standing().InWorkflow(OutOfWorkflow)
}

func VerificationParked(issue Issue) bool {
	return issue.Phase == phase.Verifying && (issue.Status == "backlog" || issue.Status == "icebox")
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

func SupersededSetBacks(ctx context.Context, store Store, tx pgx.Tx, key string, seq int64) ([]int64, error) {
	var superseded []int64
	if err := eachSetBack(ctx, store, tx, key, func(id int64, write StatusWrite) {
		if write.ObservedSeq > 0 && write.ObservedSeq < seq {
			superseded = append(superseded, id)
		}
	}); err != nil {
		return nil, err
	}
	return superseded, nil
}

func eachSetBack(ctx context.Context, store Store, tx pgx.Tx, key string, each func(id int64, write StatusWrite)) error {
	project := claim.ProjectOfKey(key)
	rows, err := store.PendingStatusWrites(ctx, tx, project)
	if err != nil {
		return fmt.Errorf("read the pending status writes of %s: %w", project, err)
	}
	for _, row := range rows {
		if row.Issue != key {
			continue
		}
		payload, err := DecodeOutboxPayload(row)
		if err != nil {
			return err
		}
		if write, ok := payload.(StatusWrite); ok && write.Kind == ReassertStatusRow {
			each(row.ID, write)
		}
	}
	return nil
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

func OwnsUnder(members []Issue, tree, architectIssue string, target Issue) bool {
	if claim.IsTreeRoot(architectIssue, tree) {
		return true
	}
	return target.Key != architectIssue && descends(target, architectIssue, byKey(members))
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
	Issue     Issue
	Kind      LineKind
	Band      string
	Priority  Priority
	Part      LinePart
	PartPlace int
	Since     time.Time
	Holds     bool
	Waits     []string
	WaitingOn string
}

type LineFacts struct {
	Lifecycles          map[string]treelifecycle.Lifecycle
	Owed                map[string]OwedStart
	OwedRows            []OwedStart
	Parents             map[string]Issue
	Roots               map[string]Issue
	Now                 time.Time
	RankState           RankState
	RankCurrent         bool
	RankRanked          int
	RankRefresh         bool
	RankReason          string
	RankFallback        bool
	Held                map[string][]string
	ChildWaits          map[string]ChildWait
	Waits               map[string]StartedWait
	DeclaredWaits       map[string]RunWait
	DeclaredWaitReturns map[string]struct{}
	Rule                SlotRule
	StartedParentWaits  map[string]ChildWait
	childrenFirst       map[string]ChildWait
	pass                *passChain
}

func (f LineFacts) KeepsSlot(issue Issue) bool {
	return f.Rule.KeepsSlot(issue)
}

func (f LineFacts) NeedsSlot(issue, root Issue, live bool) bool {
	return f.Rule.NeedsSlot(issue, root, live)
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

func ReadLineFacts(ctx context.Context, tx pgx.Tx, store Store, project string, issues []Issue) (LineFacts, error) {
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
	facts := LineFacts{Lifecycles: lifecycles, Parents: parents, Roots: roots, Owed: owed, OwedRows: rows}
	if facts.DeclaredWaits, facts.DeclaredWaitReturns, err = readDeclaredWaits(ctx, tx, store, project, issues); err != nil {
		return LineFacts{}, err
	}
	pass := &passChain{issues: issues, above: facts.Parents}
	facts.pass = pass
	if facts.childrenFirst, facts.StartedParentWaits, err = readChildWaits(ctx, tx, store, project, facts, pass); err != nil {
		return LineFacts{}, err
	}
	return facts, nil
}

func ReadLineFactsUnder(ctx context.Context, tx pgx.Tx, store Store, project string, issues []Issue, rule SlotRule) (LineFacts, error) {
	facts, err := ReadLineFacts(ctx, tx, store, project, issues)
	if err != nil {
		return LineFacts{}, err
	}
	facts.Rule = rule.OrMain()
	return facts, nil
}

func AtWork(issue Issue) bool {
	switch issue.Phase {
	case phase.Planning, phase.Implementing, phase.Testing, phase.Reviewing, phase.Step, phase.Retro:
		return true
	case phase.Merging:
		return true
	case phase.Admitted:
		return claim.IsTreeRoot(issue.Key, issue.Tree)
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

func CanWaitOnPerson(root Issue, slotted bool) bool {
	return slotted && root.Phase == phase.Admitted && !root.Lingers() && InWorkflow(root) && AtWork(root)
}

func CatchesUp(issue Issue, slotted bool) bool {
	if !claim.IsTreeRoot(issue.Key, issue.Tree) || issue.Lingers() {
		return false
	}
	return issue.Phase == phase.AwaitingPerson || CanWaitOnPerson(issue, slotted)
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
		if _, holds := slotted[issue.Key]; AwaitsPromotion(issue, facts.Lifecycles[issue.Key], holds) {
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
	releasedForWait := make(map[string]struct{})
	for _, issue := range issues {
		if issue.Answered() {
			_, holds := slotted[issue.Key]
			returned = append(returned, timed{entry: LineEntry{Issue: issue, Kind: LineAnswered, Holds: holds}, at: *issue.Awaiting.AnsweredAt})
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
			releasedForWait[issue.Key] = struct{}{}
			returned = append(returned, timed{entry: LineEntry{Issue: issue, Kind: LineWaitingOnIssue,
				Waits: wait.Issues, WaitingOn: wait.WaitingOn}, at: at, id: id})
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
		if _, waits := releasedForWait[issue.Key]; waits {
			continue
		}
		_, waitingAsRoot := queuedKeys[issue.Key]
		if !firstPhaseStartsNow(issue, waitingAsRoot, unopened, heldFacts) {
			hold(issue)
			continue
		}
		_, holds := slotted[issue.Key]
		entry := LineEntry{Issue: issue, Kind: LineFirstPhase, Holds: holds}
		if claim.IsTreeRoot(issue.Key, issue.Tree) {
			returned = append(returned, timed{entry: entry})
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
	if ParkedPastLinger(root, line.Facts.Now) || !root.HandedOver {
		return false
	}
	if _, awaits := unopened[issue.Tree]; awaits || (issue.MembersOwed && !issue.HandedOver) {
		return false
	}
	if root.AwaitingPerson() {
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
		if QueuedRoot(issue, facts.Lifecycles[issue.Key]) {
			queued = append(queued, issue)
		}
	}
	return queued
}

func QueuedRoot(issue Issue, lifecycle treelifecycle.Lifecycle) bool {
	if !issue.HandedOver || !claim.IsTreeRoot(issue.Key, issue.Tree) || issue.MergeReadWaits || ran(issue, lifecycle) {
		return false
	}
	return !issue.AwaitingPerson() && issue.Status == "todo"
}

func ran(issue Issue, lifecycle treelifecycle.Lifecycle) bool {
	promoted := lifecycle.OpenUnderWorkflow() && !(issue.MembersOwed && OnNextChange(issue))
	return issue.HandedOverFrom == "" && (issue.CarriesRun() || promoted)
}

func AwaitsPromotion(root Issue, lifecycle treelifecycle.Lifecycle, holds bool) bool {
	return QueuedRoot(root, lifecycle) && !(holds && root.HandedOverFrom == "")
}

func MembersReturnOwed(root Issue, lifecycle treelifecycle.Lifecycle) bool {
	return root.MembersOwed && root.HandedOver && claim.IsTreeRoot(root.Key, root.Tree) && TreeRuns(root, lifecycle)
}

func treeLive(root Issue, lifecycle treelifecycle.Lifecycle) bool {
	switch {
	case root.Lingers():
		return false
	case root.AwaitingPerson():
		return true
	}
	return lifecycle.OpenUnderWorkflow() || QueuedRoot(root, lifecycle)
}

func TreeLive(ctx context.Context, store Store, tx pgx.Tx, root Issue) (bool, error) {
	if root.Lingers() {
		return false, nil
	}
	if root.AwaitingPerson() {
		return true, nil
	}
	lifecycle, err := RootFacts(ctx, store, tx, root)
	if err != nil {
		return false, err
	}
	return treeLive(root, lifecycle), nil
}

func TreeRuns(root Issue, lifecycle treelifecycle.Lifecycle) bool {
	return lifecycle.OpenUnderWorkflow() && !root.Lingers() && !QueuedRoot(root, lifecycle)
}

func TreeRunning(ctx context.Context, store Store, tx pgx.Tx, root Issue) (bool, error) {
	if !claim.IsTreeRoot(root.Key, root.Tree) || root.Lingers() {
		return false, nil
	}
	lifecycle, err := RootFacts(ctx, store, tx, root)
	if err != nil {
		return false, err
	}
	return TreeRuns(root, lifecycle), nil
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

func RunningRoots(issues []Issue, facts LineFacts) map[string]struct{} {
	running := make(map[string]struct{}, len(issues))
	for _, issue := range issues {
		if claim.IsTreeRoot(issue.Key, issue.Tree) && TreeRuns(issue, facts.Lifecycles[issue.Key]) {
			running[issue.Key] = struct{}{}
		}
	}
	return running
}

func ReadRunningRoots(ctx context.Context, tx pgx.Tx, store Store, project string, issues []Issue) (map[string]struct{}, error) {
	lifecycles, err := ReadLifecycles(ctx, tx, store, project, issues)
	if err != nil {
		return nil, err
	}
	return RunningRoots(issues, LineFacts{Lifecycles: lifecycles}), nil
}

func RootFacts(ctx context.Context, store Store, tx pgx.Tx, root Issue) (treelifecycle.Lifecycle, error) {
	project, err := claim.ProjectToken(root.Project)
	if err != nil {
		return treelifecycle.Lifecycle{}, err
	}
	lifecycle, _, err := store.TreeLifecycle(ctx, tx, project, root.Key)
	return lifecycle, err
}

func LiveRoots(issues []Issue, facts LineFacts) map[string]struct{} {
	return liveRoots(issues, facts, queuedRoots(issues, facts))
}

func liveRoots(issues []Issue, facts LineFacts, queued []Issue) map[string]struct{} {
	live := make(map[string]struct{}, len(issues))
	for _, issue := range issues {
		if claim.IsTreeRoot(issue.Key, issue.Tree) && treeLive(issue, facts.Lifecycles[issue.Key]) {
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
