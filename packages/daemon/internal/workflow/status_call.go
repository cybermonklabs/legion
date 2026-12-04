package workflow

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// statusCall judges a caller's status changes against the Dispatch copy and the
// daemon's counted statuses. It checks the caller's reading and ownership, the
// parent rule, and which other issues an option moves, before counting the new writes.
//
// A stop first drops the older status rows on its issue. prepareCallDrops undoes
// their counts unless the new option moves the same member again. If judgment
// refuses the call, the savepoint rolls back these drops, undos, and notices.
// The fact's processed mark is outside the savepoint.
//
// The call queues writes in request order and counts each before its echo.
// Each row names its moved issues and the run and phase entry it writes at.
// A caller's sequence fences the Dispatch write. After holds the ID of any
// parent write this one must follow, and Controller directs its refusal notice.
func (e *Engine) statusCall(ctx context.Context, tx pgx.Tx, call intake.StatusCall) (intake.Result, error) {
	var result intake.Result
	refused := errors.New("status call refused")
	err := store.WithSavepoint(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		result, err = e.planAndCountCall(ctx, tx, call)
		if result.Refusal != nil {
			return refused
		}
		return err
	})
	if errors.Is(err, refused) {
		return result, nil
	}
	return result, err
}

// planAndCountCall prepares the drops, judges all requests, and counts and queues accepted writes.
func (e *Engine) planAndCountCall(ctx context.Context, tx pgx.Tx, call intake.StatusCall) (intake.Result, error) {
	keys := make([]string, len(call.Issues))
	for i, issue := range call.Issues {
		keys[i] = issue.Key
	}
	drops, err := e.prepareCallDrops(ctx, tx, call, keys)
	if err != nil {
		return intake.Result{}, err
	}
	chains := drops.chains
	if chains == nil {
		chains, err = record.ReadChains(ctx, tx, e.store, e.cfg.Project, keys)
		if err != nil {
			return intake.Result{}, err
		}
	}
	shown, err := copySeqs(ctx, tx, e.store, keys)
	if err != nil {
		return intake.Result{}, err
	}
	writes := make([]callWrite, 0, len(call.Issues))
	written := map[string]bool{}
	for _, issue := range call.Issues {
		write, refusal, err := e.judgeCallIssue(ctx, tx, chains, call, issue, shown[issue.Key], written)
		if err != nil || refusal != nil {
			return intake.Result{Refusal: refusal}, err
		}
		if carry := drops.carried[issue.Key]; len(carry) != 0 {
			write.moved = append(write.moved, carry...)
			sortDeepestFirst(chains, issue.Key, write.moved)
		}
		for _, parent := range drops.parents[issue.Key] {
			if record.InWorkStatus(callStatus(chains, parent)) {
				continue
			}
			if breach := childrenInWork(chains, parent, issue.Key); len(breach) != 0 {
				return intake.Result{Refusal: &intake.Refusal{Status: 409, Code: "PARENT_STATUS_CONFLICT",
					Message: fmt.Sprintf("%s %s would take back the move of %s into work and leave %s in work beneath it; nothing was queued",
						issue.Key, write.status, parent, strings.Join(breach, ", "))}}, nil
			}
		}
		if write.status != "" {
			written[issue.Key] = true
		}
		writes = append(writes, write)
	}
	rows := map[string]int64{}
	for _, write := range writes {
		if err := e.applyCallWrite(ctx, tx, call, write, rows); err != nil {
			return intake.Result{}, err
		}
		if err := e.rememberStatusDecision(ctx, tx, write.issue.Key, rows[write.issue.Key], drops.sent[write.issue.Key]); err != nil {
			return intake.Result{}, err
		}
	}
	var queued []intake.QueuedWrite
	for _, write := range writes {
		if id, ok := rows[write.issue.Key]; ok {
			queued = append(queued, intake.QueuedWrite{Issue: write.issue.Key, Status: write.status, Row: id})
		}
	}
	e.logOnCommit(ctx, "workflow: a status call queued its writes", "call", call.Op, "architect", call.Architect, "writes", queued)
	return intake.Result{Queued: queued}, nil
}

// callWrite is one issue of a status call as judgeCallIssue decided it: the status the call
// writes, "" for none; the status Dispatch shows of it as the copy holds it, which the row observes
// until it runs; the daemon's record of it, nil for an issue it does not record; whether
// rerun_child opens a new run of it; the parent of the same call whose row this one follows, ""
// for none; and each other issue the daemon records that the write's option moves, in the order
// Dispatch writes them.
type callWrite struct {
	// issue is the caller's request for this issue.
	issue intake.StatusCallIssue
	// status is the status to write, empty when no status write is needed.
	status string
	// observed is the status the Dispatch copy shows before the write.
	observed string
	// record is the daemon's issue record, or nil for an unrecorded issue.
	record *record.Issue
	// newRun reports whether rerun_child opens a new run.
	newRun bool
	// follows names the parent whose write must run before this one.
	follows string
	// moved lists other issues this write counts in Dispatch's write order.
	moved []movedWrite
	// phaseAfter is this return's row, which must land before its own phase write.
	phaseAfter int64
}

// callDrops holds the counts the new call can keep and the ancestors losing counts.
type callDrops struct {
	// carried lists members whose status count the stopping request will take over.
	carried map[string][]movedWrite
	// parents lists ancestors whose status the drop might restore.
	parents map[string][]string
	// sent holds the dropped rows whose requests may still write.
	sent map[string]map[int64]record.StatusObservation
	// chains holds the pre-drop read for reuse if nothing was dropped.
	chains *record.Chains
}

// prepareCallDrops drops earlier status rows before a stopping call is judged.
// It returns the pre-drop chain read only when no drop changed the records.
func (e *Engine) prepareCallDrops(ctx context.Context, tx pgx.Tx, call intake.StatusCall, keys []string) (callDrops, error) {
	var drops callDrops
	if call.Op != intake.SetStatusCall || !slices.ContainsFunc(call.Issues, func(issue intake.StatusCallIssue) bool {
		return record.OutOfWorkflow(issue.Status)
	}) {
		return drops, nil
	}
	before, err := record.ReadChains(ctx, tx, e.store, e.cfg.Project, keys)
	if err != nil {
		return callDrops{}, err
	}
	drops = callDrops{carried: map[string][]movedWrite{}, parents: map[string][]string{}, sent: map[string]map[int64]record.StatusObservation{}, chains: before}
	for _, request := range call.Issues {
		issue, recorded := before.Record(request.Key)
		if !recorded || !record.OutOfWorkflow(request.Status) {
			continue
		}
		dropped, err := e.store.DropStatusWrites(ctx, tx, request.Key)
		if err != nil {
			return callDrops{}, err
		}
		if len(dropped) == 0 {
			continue
		}
		drops.chains = nil
		if err := e.prepareIssueCallDrops(ctx, tx, request, issue, before, dropped, &drops); err != nil {
			return callDrops{}, err
		}
	}
	return drops, nil
}

// prepareIssueCallDrops settles one stopping request's drops and saves the counts it can reuse.
func (e *Engine) prepareIssueCallDrops(ctx context.Context, tx pgx.Tx, request intake.StatusCallIssue, issue record.Issue,
	before *record.Chains, dropped []record.DroppedStatusWrite, drops *callDrops,
) error {
	keep := map[string]bool{}
	for _, row := range slices.Backward(dropped) {
		if row.SentAfter != nil {
			sent := drops.sent[request.Key]
			if sent == nil {
				sent = make(map[int64]record.StatusObservation)
				drops.sent[request.Key] = sent
			}
			sent[row.Row] = record.StatusObservation{MovedStatus: record.MovedStatus{Issue: request.Key, Status: row.Status}, Seq: *row.SentAfter}
		}
		if err := e.tellDroppedStatusCall(ctx, tx, request.Key, row, "A later status call replaced it."); err != nil {
			return err
		}
		if issue.StatusOwner == row.Row && !record.OutOfWorkflow(issue.Status) {
			if _, err := e.undoRefusedStatus(ctx, tx, issue, row.Status, row.Row); err != nil {
				return err
			}
		}
		for _, moved := range row.Moved {
			member, ok := before.Record(moved.Issue)
			if !ok || !ownsStatusCount(member, moved.Status, droppedCountOwner(row)) {
				continue
			}
			if request.Children == intake.IncludeArgument && record.OutOfWorkflow(moved.Status) &&
				!keep[member.Key] && record.InWorkStatus(member.DispatchStatus) && slices.Contains(before.Chain(member.Key).Links, request.Key) {
				keep[member.Key] = true
				drops.carried[request.Key] = append(drops.carried[request.Key], movedWrite{
					record: member, status: request.Status, counted: member.Status == request.Status,
				})
			}
			if slices.Contains(before.Chain(request.Key).Links, member.Key) {
				drops.parents[request.Key] = append(drops.parents[request.Key], member.Key)
			}
		}
	}
	return e.undoDropped(ctx, tx, request.Key, dropped, keep)
}

// movedWrite is one issue a status call's option moves (callWrite.moved): the daemon's record of
// it as the call's read of the chains holds it, the status the option writes on it, and whether
// the record holds that status already, counted by a status row of the call's issue that the
// call's own stop dropped (prepareCallDrops), so the call only transfers ownership.
type movedWrite struct {
	// record is the issue as the call read it before counting the option.
	record record.Issue
	// status is what the option writes on the issue.
	status string
	// counted reports that the prior row already counted this same status.
	counted bool
}

// judgeCallIssue decides issue of call over chains, the copy as this transaction reads it, before
// anything of the call is written. shown is the sequence the copy holds of the issue
// (record.DispatchIssueRow.Seq, copySeqs), and written is the issues of the call judged before it
// that the call writes. It answers the write, or the refusal that refuses the whole call.
//
// A chain the copy cannot show to its top is refused CHAIN_UNKNOWN, and an architect's call is held
// to the ownership rule (intake.CallRefusal): rerun_child and release_children take only an issue under
// the caller's own on the Dispatch chain. A copy that shows the issue past the reading the call
// was decided on (issue.Seq: set_status's expectedSequence, the route's own reading for the
// architect routes) is refused 409 ISSUE_CHANGED (intake.StatusCallChanged, daemon API contract
// entry 20261129202346): someone changed the issue after that reading, so the caller reads it
// again and decides again. Of a change the copy does not hold yet, the queued write, fenced on the
// same reading (record.StatusWrite.ObservedSeq), meets only a status move by someone other than
// the daemon, the one change a write made in the route would write over (the daemon's callFence).
// Then, by call:
//   - rerun_child runs again an issue the daemon records that is out of Legion's work, which it
//     writes todo: a child Dispatch shows in backlog or icebox, whoever wrote that status, opens a
//     new run (decision 8), and any other returns to work as a person's todo would (backInWork). An
//     issue the daemon does not record is refused ISSUE_NOT_FOUND, one still in work CHILD_RUNNING;
//   - release_children writes todo on a child Dispatch shows in triage, backlog or icebox, and
//     writes nothing on one it shows todo; any other is refused ISSUE_ALREADY_RELEASED;
//   - set_status writes backlog or icebox, or a todo on an issue out of Legion's work; a todo on an
//     issue in work writes no status, and is that issue's todo as a person's would be (a held
//     issue's release, a failed root architect's restart: backInWork).
//
// Neither rerun_child nor release_children takes an issue beneath an ancestor the daemon has
// already accepted (CHILD_UNDER_ACCEPTED_PARENT). Dispatch's parent rule asks for the rest (R24 of
// dispatch://INFRA-3320): a backlog or icebox that would leave a child in work under the issue
// takes set_status's children argument (CHILDREN_ARGUMENT_REQUIRED, naming each such child); a
// todo that would put the issue in work under a parent that is not takes the parent argument of
// set_status and rerun_child (PARENT_ARGUMENT_REQUIRED, naming each ancestor not in work up to the
// first that is); and release_children, which takes none, writes a child only under a parent in
// work or one the same call writes before it (PARENT_NOT_RELEASED). A write with children include
// moves each issue in work under the issue with it (movedUnder), and one with parent include each
// ancestor those refusals name (movedAbove).
//
// rerun_child's reading that shows another status than the Dispatch status the child's record
// took is a move the daemon has not taken yet, which a rerun would write over: it is refused 409
// ISSUE_CHANGED naming both statuses (rerunUntaken). A call issue that names no reading (issue.Seq
// 0) is judged over the copy alone and its write fenced on the row's own read, as a call was
// before the entry; every route names one, and refuses a write it would fence on none (api's
// STATUS_WRITE_UNFENCED).
func (e *Engine) judgeCallIssue(ctx context.Context, tx pgx.Tx, chains *record.Chains, call intake.StatusCall, issue intake.StatusCallIssue,
	shown int64, written map[string]bool) (callWrite, *intake.Refusal, error) {
	key := issue.Key
	switch call.Op {
	case intake.RerunChildCall, intake.ReleaseChildrenCall:
		rule := intake.RerunCall
		if call.Op == intake.ReleaseChildrenCall {
			rule = intake.ReleaseCall
		}
		if refusal, err := intake.CallRefusal(ctx, tx, e.store, e.cfg.Project, chains, call.Architect, "", key, rule); err != nil || refusal != nil {
			return callWrite{}, refusal, err
		}
	default:
		if chain := chains.Chain(key); !chain.Known() {
			return callWrite{}, intake.ChainUnknown(key, chain), nil
		}
	}
	if issue.Seq > 0 && shown > issue.Seq {
		wanted := issue.Status
		if call.Op == intake.ReleaseChildrenCall {
			wanted = "todo"
		}
		return callWrite{}, &intake.Refusal{Status: 409, Code: "ISSUE_CHANGED", Message: intake.StatusCallChanged(call.Op, key, issue.Seq, shown),
			Write: &intake.RefusedWrite{Issue: key, Status: wanted, Seq: issue.Seq}}, nil
	}
	observed, _ := chains.Status(key)
	write := callWrite{issue: issue, observed: observed}
	if issue, recorded := chains.Record(key); recorded {
		write.record = &issue
	}
	switch call.Op {
	case intake.RerunChildCall:
		switch {
		case write.record == nil:
			return callWrite{}, &intake.Refusal{Status: 404, Code: "ISSUE_NOT_FOUND", Message: fmt.Sprintf(
				"%s is not recorded: rerun_child runs again an issue the daemon has run, and release_children releases one it has not", key)}, nil
		case record.InLegionsWork(*write.record):
			return callWrite{}, &intake.Refusal{Status: 409, Code: "CHILD_RUNNING", Message: childRunning(*write.record, observed)}, nil
		}
		write.status = "todo"
		write.newRun = observed == "backlog" || observed == "icebox"
	case intake.ReleaseChildrenCall:
		switch {
		case intake.ReleaseChildrenWrites(observed):
			write.status = "todo"
		case observed == "todo":
		default:
			return callWrite{}, &intake.Refusal{Status: 409, Code: "ISSUE_ALREADY_RELEASED", Message: fmt.Sprintf(
				"%s is %s; release_children releases only a triage, backlog, or icebox child", key, observed)}, nil
		}
	default:
		switch {
		case issue.Status != "todo":
			write.status = issue.Status
			switch issue.Children {
			case "":
				if breach := childrenInWork(chains, key, ""); len(breach) > 0 {
					return callWrite{}, &intake.Refusal{Status: 409, Code: "CHILDREN_ARGUMENT_REQUIRED", Message: fmt.Sprintf(
						"%s %s would leave %s in work under an issue out of work, which Dispatch's parent rule refuses; set %s %s again with children include, which moves them with it, or unlink, which takes them out from under it",
						issue.Status, key, strings.Join(breach, ", "), key, issue.Status)}, nil
				}
			case intake.IncludeArgument:
				write.moved = movedUnder(chains, key, issue.Status)
			}
		case write.record == nil || !record.InLegionsWork(*write.record):
			write.status = "todo"
		}
	}
	if call.Op != intake.SetStatusCall {
		if ancestor := record.AcceptedAncestorIn(chains, key, ""); ancestor != "" {
			again := "run it again"
			if call.Op == intake.ReleaseChildrenCall {
				again = "release it again"
			}
			return callWrite{}, &intake.Refusal{Status: 409, Code: "CHILD_UNDER_ACCEPTED_PARENT", Message: ChildUnderAcceptedParent(key, ancestor, again)}, nil
		}
	}
	if call.Op == intake.RerunChildCall && observed != write.record.DispatchStatus {
		return callWrite{}, &intake.Refusal{Status: 409, Code: "ISSUE_CHANGED", Message: rerunUntaken(*write.record, observed),
			Write: &intake.RefusedWrite{Issue: key, Status: write.status, Seq: issue.Seq}}, nil
	}
	if write.status != "todo" {
		return write, nil, nil
	}
	links := chains.Chain(key).Links
	switch {
	case len(links) == 0:
	case call.Op == intake.ReleaseChildrenCall:
		parent := links[0]
		if written[parent] {
			write.follows = parent
		} else if status := callStatus(chains, parent); !record.InWorkStatus(status) {
			return callWrite{}, &intake.Refusal{Status: 409, Code: "PARENT_NOT_RELEASED", Message: fmt.Sprintf(
				"%s is under %s, which is %s and not in work, and Dispatch's parent rule takes an issue into work only under a parent in work; release %s in the same release_children, before %s, or first",
				key, parent, status, parent, key)}, nil
		}
	case issue.Parent == "":
		if ancestors := ancestorsOutOfWork(chains, links); len(ancestors) > 0 {
			named := make([]string, len(ancestors))
			for i, ancestor := range ancestors {
				named[i] = fmt.Sprintf("%s (%s)", ancestor, callStatus(chains, ancestor))
			}
			return callWrite{}, &intake.Refusal{Status: 409, Code: "PARENT_ARGUMENT_REQUIRED", Message: fmt.Sprintf(
				"todo on %s would put it in work under %s, not in work, which Dispatch's parent rule refuses; call %s again with parent include, which moves each of them to in_progress with it",
				key, strings.Join(named, ", "), call.Op)}, nil
		}
	default:
		write.moved = movedAbove(chains, links)
	}
	return write, nil, nil
}

// callStatus is the status of key as the daemon decides on it: its record's, which holds the
// daemon's own write before Dispatch echoes it (R16 of dispatch://INFRA-3320), and otherwise
// Dispatch's as the copy holds it.
func callStatus(chains *record.Chains, key string) string {
	if issue, recorded := chains.Record(key); recorded {
		return issue.Status
	}
	status, _ := chains.Status(key)
	return status
}

// childrenInWork is each child of key on its Dispatch chain that is in work (record.InWorkStatus),
// as "KEY (status)" in key order: the children a backlog or icebox of key would leave in work under
// an issue that is not, which Dispatch's parent rule refuses. Ignore a child the call stops.
func childrenInWork(chains *record.Chains, key, stopping string) []string {
	var breach []string
	for _, child := range chains.Children(key) {
		if child.Key == stopping || record.InProjectParent(child.Key, key) == "" {
			continue
		}
		status := child.Status
		if issue, recorded := chains.Record(child.Key); recorded {
			status = issue.Status
		}
		if record.InWorkStatus(status) {
			breach = append(breach, fmt.Sprintf("%s (%s)", child.Key, status))
		}
	}
	return breach
}

// ancestorsOutOfWork is each issue of links, an issue's chain from its parent up, that is not in
// work, nearest first, up to the first that is: the issues a todo of the issue would leave out of
// work above it, which Dispatch's include_parent moves to in_progress. A parent in work leaves
// none.
func ancestorsOutOfWork(chains *record.Chains, links []string) []string {
	var out []string
	for _, link := range links {
		if record.InWorkStatus(callStatus(chains, link)) {
			break
		}
		out = append(out, link)
	}
	return out
}

// movedUnder is each issue the daemon records under key that Dispatch's include_children moves to
// status, a status out of work, with key (R24 of dispatch://INFRA-3320), as the copy of Dispatch's
// issues names them: Dispatch moves each open issue under key at any depth whose status is in work,
// whatever the status of the issues between, so these are the issues in Legion's work whose chains
// pass through key (record.Chains.Under).
// The issues are ordered deepest first, the order Dispatch writes them in, before key.
func movedUnder(chains *record.Chains, key, status string) []movedWrite {
	under := chains.Under(key)
	moved := make([]movedWrite, 0, len(under))
	for _, below := range under {
		issue, _ := chains.Record(below)
		moved = append(moved, movedWrite{record: issue, status: status})
	}
	sortDeepestFirst(chains, key, moved)
	return moved
}

// sortDeepestFirst sorts moved, issues under key on their Dispatch chains, deepest first, the order
// Dispatch's include_children writes them in; issues at one depth keep their order.
func sortDeepestFirst(chains *record.Chains, key string, moved []movedWrite) {
	depth := make(map[string]int, len(moved))
	for _, m := range moved {
		depth[m.record.Key] = slices.Index(chains.Chain(m.record.Key).Links, key)
	}
	slices.SortStableFunc(moved, func(a, b movedWrite) int { return cmp.Compare(depth[b.record.Key], depth[a.record.Key]) })
}

// movedAbove is each issue the daemon records above an issue whose todo carries parent include,
// links its chain from its parent up, that Dispatch's include_parent moves to in_progress with it
// (R24 of dispatch://INFRA-3320), as the copy of Dispatch's issues names them: each ancestor not in
// work up to the first that is, the issues PARENT_ARGUMENT_REQUIRED names (ancestorsOutOfWork),
// highest first, the order Dispatch writes them in, before the issue.
func movedAbove(chains *record.Chains, links []string) []movedWrite {
	ancestors := ancestorsOutOfWork(chains, links)
	moved := make([]movedWrite, 0, len(ancestors))
	for _, ancestor := range slices.Backward(ancestors) {
		if issue, recorded := chains.Record(ancestor); recorded {
			moved = append(moved, movedWrite{record: issue, status: "in_progress"})
		}
	}
	return moved
}

// applyCallWrite queues write's status row and counts it on the record (countCallWrite), in the
// order statusCall says, and keeps the row's id in rows under the issue's key for a later write of
// the call that follows it. A write of no status is set_status's todo on an issue in Legion's work,
// which is that issue's own todo (backInWork), or release_children's child Dispatch shows todo
// already, which is recorded from Dispatch's view of it where the daemon does not record it yet
// (recordChildUnderParentAtWork), as its todo event would record it: a child the same call writes
// under it is recorded after it, since the call is in its wave order.
//
// A stop counts before enqueueing, so its leave cannot drop its own new row.
// A return queues first, ahead of the phase writes it causes. After both actions,
// the row takes ownership of the status on its issue and each issue its option
// moved, including counts that prepareCallDrops preserved.
// A return can also queue a later phase write on the named issue. That row
// keeps ownership of the phase's count: the earlier todo did not count it.
func (e *Engine) applyCallWrite(ctx context.Context, tx pgx.Tx, call intake.StatusCall, write callWrite, rows map[string]int64) error {
	key := write.issue.Key
	if write.status == "" {
		switch {
		case call.Op == intake.SetStatusCall && write.record != nil:
			return e.backInWork(ctx, tx, *write.record, ownWrite(*write.record, "todo"), ReturnOptions{})
		case write.record == nil && write.issue.View != nil:
			_, err := e.recordChildUnderParentAtWork(ctx, tx, *write.issue.View)
			return err
		}
		return nil
	}
	stop := record.OutOfWorkflow(write.status)
	payload := record.OrdinaryStatusWrite(write.status, write.observed, "")
	payload.IncludeChildren = write.issue.Children == intake.IncludeArgument
	payload.UnlinkChildren = write.issue.Children == intake.UnlinkArgument
	payload.IncludeParent = write.issue.Parent == intake.IncludeArgument
	payload.Controller = call.Op == intake.SetStatusCall
	payload.After = rows[write.follows]
	if write.issue.Seq > 0 {
		payload.ObservedSeq, payload.Call, payload.Caller = write.issue.Seq, string(call.Op), call.Caller
	}
	if len(write.moved) > 0 {
		moved := make([]record.MovedStatus, len(write.moved))
		for i, m := range write.moved {
			moved[i] = record.MovedStatus{Issue: m.record.Key, Status: m.status}
		}
		payload.Moved = &moved
	}
	queue := func() error {
		id, err := record.EnqueueCountedStatus(ctx, tx, e.store, key, payload, e.now())
		rows[key] = id
		return err
	}
	if stop {
		if err := e.countCallWrite(ctx, tx, write); err != nil {
			return err
		}
		if err := queue(); err != nil {
			return err
		}
	} else {
		if err := queue(); err != nil {
			return err
		}
		write.phaseAfter = rows[key]
		if err := e.countCallWrite(ctx, tx, write); err != nil {
			return err
		}
	}
	movedKeys := make([]string, len(write.moved))
	for i, moved := range write.moved {
		movedKeys[i] = moved.record.Key
	}
	if err := e.store.SetStatusOwners(ctx, tx, movedKeys, rows[key]); err != nil {
		return err
	}
	if write.record == nil && write.issue.View == nil {
		return nil
	}
	if !stop {
		_, owner, _, err := e.store.StatusForSend(ctx, tx, key)
		if err != nil || owner > rows[key] {
			return err
		}
	}
	return e.store.SetStatusOwner(ctx, tx, key, rows[key], payload.UnlinkChildren)
}

// countCallWrite counts write on the daemon's record of its issue before Dispatch echoes it (R16
// of dispatch://INFRA-3320), as the workflow takes the same status from anyone (applyStatus): a
// status out of work stops the issue, and a todo brings it back into work, a new run where
// rerun_child opens one (NewRun). The record keeps the status Dispatch shows (DispatchStatus), so
// Dispatch's refusal of the write undoes it by taking that status again (statusRefused).
//
// Each other issue the write's option moves (callWrite.moved) is counted first, the same way
// (countOwnWrite), in the order Dispatch writes them, which is before the issue's own: a stop
// leaves each issue in work under the issue as the issue's own stop leaves it, deepest first, and
// a todo brings each ancestor out of work back into work as a person's in_progress would, highest
// first. So no admission pass reads an issue the write moves at the status Dispatch shows before
// the write lands: neither a child in work under a parent the record holds out of it, nor an issue
// back in work under a parent Dispatch has yet to move. Such a count stands only where Dispatch
// moves the issue: the row's end in the outbox reads each from Dispatch and takes back each one
// Dispatch shows on the other side of the edge of the workflow (movedSettled), whether the row
// landed, was superseded, or ended late before it was sent; a refusal under Dispatch's parent rule
// reads them first and takes them back with the row's own issue (statusRefused); and a later move
// that takes the row's issue out of the workflow drops the row and takes back each count it put,
// where the issue still stands there (dropStatusWrites), but on each issue the move's own write
// moves again, whose count it transfers before committing (prepareCallDrops, applyCallWrite).
//
// An issue the daemon does not record is counted only where release_children names it with its
// view (intake.StatusCallIssue.View): it is recorded under its parent at work as a child of a todo
// is (recordChildUnderParentAtWork). Any other, the controller's todo on an issue the daemon has
// not recorded among them, is recorded when the write lands, from Dispatch's answer to it (the
// daemon's outbox, through intake.ApplyOwnStatusWrite).
func (e *Engine) countCallWrite(ctx context.Context, tx pgx.Tx, write callWrite) error {
	for _, moved := range write.moved {
		if moved.counted {
			continue
		}
		if err := e.countOwnWrite(ctx, tx, moved.record, moved.status, false, ReturnOptions{after: write.phaseAfter}); err != nil {
			return err
		}
	}
	if write.record == nil {
		if write.issue.View == nil {
			return nil
		}
		view := *write.issue.View
		view.Status = write.status
		if _, err := e.recordChildUnderParentAtWork(ctx, tx, view); err != nil {
			return err
		}
		return e.keepDispatchStatus(ctx, tx, write.issue.Key, write.observed)
	}
	return e.countOwnWrite(ctx, tx, *write.record, write.status, write.newRun, ReturnOptions{after: write.phaseAfter})
}

// countOwnWrite counts the daemon's own write of status on issue, its record as it stands, before
// Dispatch echoes it (countCallWrite): applyStatus takes it as it takes the same status from
// anyone, or NewRun opens a new run where newRun says rerun_child opens one, and the record keeps
// the status Dispatch shows (DispatchStatus), which Dispatch's refusal of the write takes again
// (undoRefusedStatus).
func (e *Engine) countOwnWrite(ctx context.Context, tx pgx.Tx, issue record.Issue, status string, newRun bool, options ReturnOptions) error {
	fact := ownWrite(issue, status)
	var err error
	if newRun {
		err = e.NewRun(ctx, tx, issue, fact)
	} else if record.OutOfWorkflow(status) {
		err = e.applyStatus(ctx, tx, issue, fact)
	} else {
		err = e.backInWork(ctx, tx, issue, fact, options)
	}
	if err != nil {
		return err
	}
	return e.keepDispatchStatus(ctx, tx, issue.Key, issue.DispatchStatus)
}

// ownWrite is the daemon's own write of status on issue as the workflow takes a status (applyStatus,
// backInWork): the issue as its record holds it (RecordedFact), with its own priority and the one
// Dispatch resolves it to (record.Resolved), at the sequence the record has seen, written by the
// daemon. It carries no reading of Dispatch's, so taking it moves nothing of the record but its
// status and what that status moves: an inherited P0 stays the record's (observedIssue).
func ownWrite(issue record.Issue, status string) intake.DispatchIssue {
	fact := RecordedFact(issue, status)
	fact.Type, fact.DaemonActor, fact.StatusMove = "issue.updated", true, true
	return fact
}

// RecordedFact is issue as its record holds it, as an observation of Dispatch at status: its key,
// its title, its parent, its rank, its own priority and the one Dispatch resolves it to
// (record.Resolved), the hand-over it carries, the repository it works (ResolvedRepo) and the
// sequence the record has seen, so taking it moves no fence and nothing of what the record has
// read. Each fact built from a record — the daemon's own write (ownWrite), a held session write
// (heldWriteFact), and the daemon's reading of a member its conversion brings back — starts from
// it and sets only what is its own (the event's type, its actor), so every field of the record
// travels in one place.
func RecordedFact(issue record.Issue, status string) intake.DispatchIssue {
	parent := ""
	if issue.Parent != nil {
		parent = *issue.Parent
	}
	return intake.DispatchIssue{Key: issue.Key, Seq: issue.LastDispatchSeq, Status: status, Title: issue.Title, Parent: parent,
		Rank: issue.Rank, Priority: issue.Priority, Resolved: issue.Resolved, HandedOver: issue.HandedOver, ResolvedRepo: issue.Repo}
}

// keepDispatchStatus sets the status Dispatch shows of key on its record back to status, where the
// taking of the daemon's own write wrote its own status there (observedIssue): Dispatch has not
// taken the write yet, and the record must still name what it shows.
func (e *Engine) keepDispatchStatus(ctx context.Context, tx pgx.Tx, key, status string) error {
	issue, err := e.store.Issue(ctx, tx, key)
	if err != nil || issue == nil || issue.DispatchStatus == status {
		return err
	}
	issue.DispatchStatus = status
	return e.store.PutIssue(ctx, tx, *issue)
}

// childRunning is why rerun_child refuses child, which the record holds in Legion's work
// (CHILD_RUNNING), told as what the architect does next; shown is the status Dispatch shows of the
// child as the copy holds it, which the route read of Dispatch just now. The restart of a running
// child is the architect's backlog, then rerun_child, and the daemon takes that backlog from its
// Dispatch event (sessionStatusWrite), which the event consumer can deliver late
// (dispatch://INFRA-3178/spec R1). Where Dispatch already shows a status that takes the child out
// of the workflow (record.OutOfWorkflow), the architect wrote its move and the daemon has not taken
// it yet, so the architect calls again once read_record shows the child at that status, its phase
// kept (R20 of dispatch://INFRA-3320). That move can also be one the daemon sets back, and then
// Dispatch stops showing it, so the reason also says which writes the daemon sets back and that the
// architect then writes backlog first. Anywhere else the architect writes backlog first.
func childRunning(child record.Issue, shown string) string {
	if record.OutOfWorkflow(shown) {
		return fmt.Sprintf("Dispatch shows %s for %s, but the daemon has not taken that move yet. The record still shows %s in phase %s at status %s. "+
			"Call rerun_child again when read_record shows %s at status %s. "+
			"If dispatch read --issue %s no longer shows %s, the daemon set the move back. "+
			"In that case, write backlog on %s first (dispatch issue-update --issue %s --status backlog). "+
			"The daemon sets back a phase worker's write and a write by an architect that is not above %s on its Dispatch chain. "+
			"It also sets back a write of the status that Dispatch already showed.",
			shown, child.Key, child.Key, child.Phase, child.Status, child.Key, shown, child.Key, shown, child.Key, child.Key, child.Key)
	}
	return fmt.Sprintf("%s is in phase %s at status %s, so rerun_child cannot run it again now. The restart of a running child is backlog, then rerun_child. "+
		"Write backlog on %s first (dispatch issue-update --issue %s --status backlog). Then call rerun_child again when read_record shows %s at status backlog.",
		child.Key, child.Phase, child.Status, child.Key, child.Key, child.Key)
}

// rerunUntaken is rerun_child's 409 ISSUE_CHANGED for a child whose reading in the request shows
// another status (shown) than the Dispatch status its record took (record.Issue.DispatchStatus): a
// move the daemon has not taken yet, which a rerun would write over (daemon API contract entry
// 20261129202346). It stands while Dispatch's status and the record's differ: it clears once the
// record takes the move from its Dispatch event, or once Dispatch shows the record's status again.
// read_record withholds the record's Dispatch status, so the text names what the architect can
// read, the child in Dispatch, and when the same call is refused.
func rerunUntaken(child record.Issue, shown string) string {
	return fmt.Sprintf("Dispatch shows %[1]s %[2]s, but the daemon's record took %[3]s: a move that the daemon has not taken yet. Nothing was queued. "+
		"The daemon takes that move from its Dispatch event. Read %[1]s in Dispatch (dispatch read --issue %[1]s), decide on what it shows, "+
		"and call rerun_child again once the daemon has taken that move; the same call is refused this way while Dispatch's status and the daemon's record differ.",
		child.Key, shown, child.DispatchStatus)
}

// copySeqs is the sequence the copy of Dispatch's issues holds of each of keys
// (record.DispatchIssueRow.Seq, the highest of any reading its row took), by key, read once for a
// status call after the Mirror wrote the call's own readings: what each issue's reading is held
// to (judgeCallIssue). A key the copy holds no row of is absent.
func copySeqs(ctx context.Context, tx pgx.Tx, store record.Store, keys []string) (map[string]int64, error) {
	rows, err := store.DispatchIssuesOf(ctx, tx, keys)
	if err != nil {
		return nil, err
	}
	seqs := make(map[string]int64, len(keys))
	for _, row := range rows {
		seqs[row.Key] = row.Seq
	}
	return seqs, nil
}
