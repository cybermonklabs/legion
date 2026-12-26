package workflow

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const RequestInstructionLabel = "a request for new work started this change"

const requestInstruction = "This issue's work merged, and " + RequestInstructionLabel + ". " +
	"Read what the request asks: the comment that begins `Reopened after an early close:`, or else the reason that whoever asked wrote on the issue. " +
	"Before this change ends, write that work as checks of the Verification document that run after the merge. " +
	"A request of the controller or of an architect ends with no pull request when you withdraw it with evidence that the work is done. " +
	"A request of a person ends with no pull request only when that person sets the issue to `done`, so ask them. " +
	"This change's first phase does not wait for that edit."

func requestedTask(issue record.Issue) string {
	return fmt.Sprintf("%s is yours, and its next change %d runs with its approved design kept. %s", issue.Key, issue.Generation, requestInstruction)
}

type Request struct {
	Requester claim.Role
	Text      string
	Person    string
	Recorded  bool
}

func RequestOf(fact intake.DispatchIssue) Request {
	requester := fact.Requester
	if requester == "" {
		requester = record.RequesterPerson
	}
	by := string(requester)
	switch {
	case fact.PersonActor != "":
		by += " " + fact.PersonActor
	case fact.ActorSession != "":
		by += " through session " + fact.ActorSession
	}
	event := fact.Type
	if event == "" {
		event = "the listing"
	}
	person := ""
	if requester == record.RequesterPerson {
		person = fact.DispatchUser()
	}
	return Request{Requester: requester, Person: person,
		Text: fmt.Sprintf("%s set %s to %s (%s, Dispatch sequence %d)", by, fact.Key, fact.Status, event, fact.Seq)}
}

func RecordedRequest(issue record.Issue) Request {
	return Request{Requester: record.RequesterPerson, Recorded: true,
		Text: fmt.Sprintf("the record shows %s at todo since Dispatch sequence %d", issue.Key, issue.LastDispatchSeq)}
}

type RequestRoute int

const (
	RequestRunsToday RequestRoute = iota
	RequestStartsChange
	RequestWaits
)

// NeedsTaskRootReopen reports whether a stored verified close still requires its authorized reopen fact.
func (e *Engine) NeedsTaskRootReopen(issue record.Issue) bool {
	return e.taskSynchronize && (issue.VerifiedClosedRoot() || issue.Parent == nil && claim.IsTreeRoot(issue.Key, issue.Tree) &&
		issue.ClosedOnChecksAt != nil && issue.Phase == phase.Done && issue.MergeReadWaits)
}

// TaskRootStatusWaitsForHistory reports whether an admission or stop needs its preceding Dispatch events.
func (e *Engine) TaskRootStatusWaitsForHistory(issue record.Issue, fact intake.DispatchIssue) bool {
	if !e.taskSynchronize {
		return false
	}
	// An actorless listing at todo must leave the person’s status event available.
	if fact.Type == "" && fact.Status == "todo" && parkedVerificationRoot(issue) && !personMovesToTodo(issue, fact) {
		return true
	}
	read := fact.TaskRootHistory
	admissionOrStop := fact.Status == "todo" || dispatch.Parked(fact.Status) || fact.Status == "triage" ||
		fact.Status != record.DoneStatus && !fact.HandedOver
	return admissionOrStop && issue.TaskRootNeedsHistory(fact.Seq) &&
		(read == nil || read.After != issue.LastDispatchSeq || read.Through != fact.Seq)
}

func (e *Engine) RouteRequest(ctx context.Context, tx pgx.Tx, issue record.Issue, req Request) (RequestRoute, error) {
	if e.NeedsTaskRootReopen(issue) {
		pending, err := e.store.PendingMergeRead(ctx, tx, issue.Key)
		if err != nil {
			return RequestRunsToday, err
		}
		return RequestStartsChange, e.endPendingRead(ctx, tx, issue, req, pending)
	}
	switch issue.Phase {
	case phase.Verifying:
		return RequestStartsChange, nil
	case phase.Done:
	default:
		return RequestRunsToday, nil
	}
	pending, history, err := record.MergeReadsOf(ctx, e.store, tx, issue.Key)
	if err != nil {
		return RequestRunsToday, err
	}
	answered := history.Class == record.MergeHistoryAnswered
	if answered && !history.MissingMetadata {
		if !history.Evidence.Snapshot {
			if _, err := e.store.PutMergeSnapshot(ctx, tx, issue.Key, history.Evidence.Merge); err != nil {
				return RequestRunsToday, err
			}
			if err := e.deliveryOfRun(ctx, tx, issue, history.Evidence.Merge, nil); err != nil {
				return RequestRunsToday, err
			}
		}
		if err := e.endPendingRead(ctx, tx, issue, req, pending); err != nil {
			return RequestRunsToday, err
		}
		return RequestStartsChange, nil
	}
	confirmed, err := e.store.ConsumeNeverMergedConfirmation(ctx, tx, issue.Key)
	if err != nil {
		return RequestRunsToday, err
	}
	if confirmed || !answered && !record.ClosedHistory(issue, pending) {
		if err := e.endPendingRead(ctx, tx, issue, req, pending); err != nil {
			return RequestRunsToday, err
		}
		e.logOnCommit(ctx, "workflow: a request on work that never merged runs as today", "issue", issue.Key, "class", history.Class,
			"confirmed", confirmed)
		return RequestRunsToday, nil
	}
	return RequestWaits, e.waitForRead(ctx, tx, issue, req, pending)
}

func (e *Engine) endPendingRead(ctx context.Context, tx pgx.Tx, issue record.Issue, req Request, pending *record.PendingMergeRead) error {
	if pending == nil {
		return nil
	}
	if req.Recorded || anotherAsker(pending.Read, req) {
		if err := e.KeepRequest(ctx, tx, issue, requestOfRead(pending.Read)); err != nil {
			return err
		}
	}
	return e.store.CancelMergeRead(ctx, tx, issue.Key)
}

func anotherAsker(read record.MergeRead, req Request) bool {
	return read.Requester == record.RequesterPerson && (req.Person == "" || req.Person != read.Person)
}

func (e *Engine) waitForRead(ctx context.Context, tx pgx.Tx, issue record.Issue, req Request, pending *record.PendingMergeRead) error {
	if pending != nil {
		return nil
	}
	queued, err := e.store.QueueMergeRead(ctx, tx, record.MergeRead{Issue: issue.Key, Generation: issue.Generation,
		Requester: req.Requester, Request: req.Text, Person: req.Person}, e.now())
	if err != nil {
		return err
	}
	if queued {
		e.logOnCommit(ctx, "workflow: a request on a closed issue waits for the read of its merge", "issue", issue.Key,
			"generation", issue.Generation, "requester", req.Requester)
	}
	return nil
}

func (e *Engine) requestObserved(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchIssue) (record.Issue, error) {
	observed, err := e.observedIssue(ctx, tx, issue, fact)
	if err != nil {
		return issue, err
	}
	observed.Status = "todo"
	return observed, nil
}

func (e *Engine) RequestInPlace(ctx context.Context, tx pgx.Tx, issue record.Issue) (bool, error) {
	if claim.IsTreeRoot(issue.Key, issue.Tree) {
		return !issue.Readmittable(), nil
	}
	root, err := e.store.Issue(ctx, tx, issue.Tree)
	if err != nil || root == nil {
		return false, err
	}
	return record.TreeLive(ctx, e.store, tx, *root, e.cfg.Steps)
}

func (e *Engine) requestDoor(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchIssue) (bool, error) {
	inPlace, err := e.RequestInPlace(ctx, tx, issue)
	if err != nil || !inPlace {
		return false, err
	}
	req := RequestOf(fact)
	route, err := e.RouteRequest(ctx, tx, issue, req)
	if err != nil || route == RequestRunsToday {
		return false, err
	}
	observed, err := e.requestObserved(ctx, tx, issue, fact)
	if err != nil {
		return false, err
	}
	if err := e.WriteIssue(ctx, tx, observed); err != nil {
		return false, err
	}
	if route == RequestWaits {
		return true, nil
	}
	_, err = e.StartRequestedChange(ctx, tx, observed.Key, req, ChangeInPlace(observed))
	return true, err
}

func (e *Engine) StartRequestedChange(ctx context.Context, tx pgx.Tx, key string, request Request, place ChangePlace) (*record.Issue, error) {
	issue, err := e.store.Issue(ctx, tx, key)
	if err != nil || issue == nil {
		return nil, err
	}
	if issue.Phase == phase.Done && record.OnNextChange(*issue) {
		issue.NextChange = 0
	}
	open, err := e.store.OpenDefects(ctx, tx, issue.Key)
	if err != nil {
		return nil, err
	}
	reasons := requestedChangeReasons(open, nextGeneration(*issue))
	if e.taskSynchronize && issue.ClosedOnChecksAt != nil && claim.IsTreeRoot(issue.Key, issue.Tree) {
		var retained []record.Defect
		for _, defect := range open {
			if retainedClosedCheck(*issue, defect) {
				retained = append(retained, defect)
			}
		}
		if len(retained) != 0 {
			issue.NextChange = 0
			place.RetainedClosedChecks = true
			reasons = append(reasons, retained...)
		}
	}
	kept := slices.ContainsFunc(open, func(d record.Defect) bool {
		return d.Open() && d.Kind == record.DefectKindRequest && d.Role == request.Requester && d.Text == request.Text
	})
	if kept || request.Recorded && slices.ContainsFunc(open, keptRequest) {
		now := e.now()
		place.WaitsSince = &now
	} else {
		place.Request = &request
	}
	return e.StartNextChange(ctx, tx, *issue, reasons, place)
}

func requestRow(issue record.Issue, req Request, now time.Time) record.Defect {
	return record.Defect{Issue: issue.Key, Generation: issue.Generation, Kind: record.DefectKindRequest, Text: req.Text,
		Role: req.Requester, Person: req.Person, ReportedAt: now}
}

func (e *Engine) KeepRequest(ctx context.Context, tx pgx.Tx, issue record.Issue, req Request) error {
	if _, err := e.store.PutDefect(ctx, tx, requestRow(issue, req, e.now())); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a request no change carries yet is kept as its row", "issue", issue.Key,
		"tree", issue.Tree, "phase", issue.Phase, "requester", req.Requester)
	return nil
}

func keptRequest(d record.Defect) bool {
	return d.Kind == record.DefectKindRequest && d.CarriedBy == 0
}

func requestCarriedOn(d record.Defect, generation uint64) bool {
	return d.Open() && d.Kind == record.DefectKindRequest && d.CarriedBy != generation
}

func (e *Engine) CarryOpenRequests(ctx context.Context, tx pgx.Tx, key string, generation uint64) error {
	open, err := e.store.OpenDefects(ctx, tx, key)
	if err != nil {
		return err
	}
	var carried []int64
	for _, defect := range open {
		if requestCarriedOn(defect, generation) {
			carried = append(carried, defect.ID)
		}
	}
	if len(carried) == 0 {
		return nil
	}
	e.logOnCommit(ctx, "workflow: the rerun a request takes as today carries the open requests of its issue", "issue", key,
		"generation", generation, "requests", carried)
	return e.store.CarryDefects(ctx, tx, key, generation, "", carried)
}

func requestedChangeReasons(open []record.Defect, generation uint64) []record.Defect {
	var reasons []record.Defect
	for _, defect := range open {
		if requestCarriedOn(defect, generation) || defect.Open() && defect.Kind == record.DefectKindDefect {
			reasons = append(reasons, defect)
		}
	}
	return reasons
}

func (e *Engine) pendingRequestEvent(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchIssue) error {
	if !issue.MergeReadWaits {
		return nil
	}
	refreshed, err := e.store.RefreshMergeRead(ctx, tx, issue.Key, e.now())
	if err != nil || !refreshed {
		return err
	}
	moved := statusMoved(&issue, fact) || fact.Status != issue.DispatchStatus
	if fact.Status != "todo" || !moved || fact.PersonActor == "" {
		return nil
	}
	pending, err := e.store.PendingMergeRead(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	req := RequestOf(fact)
	if anotherAsker(pending.Read, req) {
		return e.KeepRequest(ctx, tx, issue, req)
	}
	if err := e.store.TakeOverMergeRead(ctx, tx, issue.Key, req.Requester, req.Text, req.Person); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a person's later request takes over the request that waits for its merge read", "issue", issue.Key,
		"person", fact.PersonActor, "requester", pending.Read.Requester)
	return nil
}

func (e *Engine) closedHistoryMove(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchIssue) (bool, error) {
	pending, err := e.store.PendingMergeRead(ctx, tx, issue.Key)
	if err != nil {
		return false, err
	}
	if pending != nil {
		if err := e.endPendingRead(ctx, tx, issue, Request{}, pending); err != nil {
			return false, err
		}
		e.logOnCommit(ctx, "workflow: a move out of todo ends the merge read a request waited for", "issue", issue.Key,
			"status", fact.Status, "requester", pending.Read.Requester)
	}
	if !record.ClosedHistory(issue, pending) || fact.Status == record.DoneStatus {
		return false, nil
	}
	history, err := e.store.MergeHistoryOf(ctx, tx, issue.Key)
	if err != nil || history.Class == record.MergeHistoryAnswered && !unconfirmedMerge(history, pending) {
		return false, err
	}
	if person := fact.DispatchUser(); person != "" && fact.Status == "backlog" {
		e.logOnCommit(ctx, "workflow: a person confirms that the work of a closed issue never merged", "issue", issue.Key,
			"person", person, "class", history.Class)
		return false, e.store.ConfirmNeverMerged(ctx, tx, issue.Key)
	}
	kept, err := e.observedIssue(ctx, tx, issue, fact)
	if err != nil {
		return false, err
	}
	kept.Status = record.DoneStatus
	e.logOnCommit(ctx, "workflow: the record keeps a closed issue closed: only a person's backlog confirms that its work never merged",
		"issue", issue.Key, "status", fact.Status, "class", history.Class)
	if err := e.WriteIssue(ctx, tx, kept); err != nil {
		return true, err
	}
	retro, err := e.keptRetroAgents(ctx, tx, issue, retroClosePlan{})
	if err != nil {
		return true, err
	}
	return true, e.tellKeptTurns(ctx, tx, issue, fact.Status, movedBy(fact), retro, "", "")
}

func (e *Engine) PersonsMoveDecides(ctx context.Context, tx pgx.Tx, issue record.Issue) (bool, error) {
	decides, err := e.PersonsMoveDecideOf(ctx, tx, []record.Issue{issue})
	return decides[issue.Key], err
}

func (e *Engine) PersonsMoveDecideOf(ctx context.Context, tx pgx.Tx, issues []record.Issue) (map[string]bool, error) {
	decides := make(map[string]bool, len(issues))
	var unread []string
	for _, issue := range issues {
		switch {
		case record.InWorkflow(issue):
		case issue.MergeReadWaits:
			decides[issue.Key] = true
		default:
			unread = append(unread, issue.Key)
		}
	}
	if len(unread) == 0 {
		return decides, nil
	}
	open, err := e.store.OpenPersonRequests(ctx, tx, unread)
	if err != nil {
		return nil, err
	}
	maps.Copy(decides, open)
	return decides, nil
}

func unconfirmedMerge(history record.MergeHistoryRow, pending *record.PendingMergeRead) bool {
	return history.MissingMetadata && pending != nil && pending.Read.Progress.State != ""
}

func (e *Engine) MergeReadRequest(ctx context.Context, tx pgx.Tx, fact intake.MergeRead) (record.Issue, Request, bool, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil || issue.Generation != fact.Generation || issue.Phase != phase.Done || issue.Status != "todo" || e.NeedsTaskRootReopen(*issue) {
		return record.Issue{}, Request{}, false, err
	}
	pending, err := e.store.PendingMergeRead(ctx, tx, fact.Issue)
	if err != nil || pending == nil || pending.Read.Generation != fact.Generation {
		return record.Issue{}, Request{}, false, err
	}
	if fact.Merge.Number > 0 {
		dependencies, err := e.store.PullRequestMergeDependencies(ctx, tx, issue.Key)
		if err != nil {
			return record.Issue{}, Request{}, false, err
		}
		repo := fact.Merge.Repo
		if repo == "" {
			repo = issue.GitHubRepo
			if repo == "" {
				repo = issue.Repo
			}
		}
		if e.isMergeDependency(dependencies, &record.PullRequest{Repo: repo, Number: fact.Merge.Number}) {
			return record.Issue{}, Request{}, false, fmt.Errorf("%s#%d is a merge prerequisite of %s", repo, fact.Merge.Number, issue.Key)
		}
	}
	return *issue, requestOfRead(pending.Read), true, nil
}

func requestOfRead(read record.MergeRead) Request {
	return Request{Requester: read.Requester, Text: read.Request, Person: read.Person}
}

func (e *Engine) mergeRead(ctx context.Context, tx pgx.Tx, fact intake.MergeRead) (intake.Result, error) {
	issue, req, standing, err := e.MergeReadRequest(ctx, tx, fact)
	if err != nil || !standing {
		return intake.Result{}, err
	}
	if _, err := e.store.PutMergeSnapshot(ctx, tx, issue.Key, fact.Merge); err != nil {
		return intake.Result{}, err
	}
	if err := e.deliveryOfRun(ctx, tx, issue, fact.Merge, nil); err != nil {
		return intake.Result{}, err
	}
	e.logOnCommit(ctx, "workflow: the merge read found the merge of a closed issue", "issue", issue.Key, "number", fact.Merge.Number,
		"requester", req.Requester)
	inPlace, err := e.RequestInPlace(ctx, tx, issue)
	if err != nil || !inPlace {
		return intake.Result{}, err
	}
	if err := e.store.CancelMergeRead(ctx, tx, issue.Key); err != nil {
		return intake.Result{}, err
	}
	_, err = e.StartRequestedChange(ctx, tx, issue.Key, req, ChangeInPlace(issue))
	return intake.Result{}, err
}

func (e *Engine) mergeUnread(ctx context.Context, tx pgx.Tx, fact intake.MergeUnread) (intake.Result, error) {
	pending, err := e.store.PendingMergeRead(ctx, tx, fact.Issue)
	if err != nil || pending == nil || pending.Read.Generation != fact.Generation || !pending.Read.ToldAt.IsZero() {
		return intake.Result{}, err
	}
	return intake.Result{}, e.tellMergeUnread(ctx, tx, *pending, fact.Cause)
}

func (e *Engine) tellEachMergeUnread(ctx context.Context, tx pgx.Tx) error {
	reads, err := e.store.UnreadMergeReads(ctx, tx, e.cfg.Project)
	if err != nil {
		return err
	}
	today := e.now().UTC().Format(time.DateOnly)
	for _, pending := range reads {
		if !pending.Read.ToldAt.IsZero() && pending.Read.ToldAt.UTC().Format(time.DateOnly) == today {
			continue
		}
		cause := MergeUnreadCause(pending.Read.Progress)
		if err := e.tellMergeUnread(ctx, tx, pending, cause); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) tellMergeUnread(ctx context.Context, tx pgx.Tx, pending record.PendingMergeRead, cause string) error {
	history, err := e.store.MergeHistoryOf(ctx, tx, pending.Read.Issue)
	if err != nil {
		return err
	}
	reason := fmt.Sprintf("Legion cannot tell whether the work of %s merged, so its request starts nothing. ", pending.Read.Issue) +
		fmt.Sprintf("The read waits on this: %s. ", cause) + unconfirmedSentence(history) +
		"Ask a person to link the merged pull request on the issue. " +
		"Or ask a person to set the issue to backlog, then todo, which confirms the work never merged."
	if err := e.enqueue(ctx, tx, pending.Read.Issue, record.ControllerNotice{Kind: record.MergeUnreadNotice, Reason: reason}); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: the controller is told of a request whose merge Legion cannot tell", "issue", pending.Read.Issue,
		"generation", pending.Read.Generation)
	return e.store.MarkMergeUnreadTold(ctx, tx, pending.ID, e.now())
}

func unconfirmedSentence(history record.MergeHistoryRow) string {
	if !history.MissingMetadata {
		return ""
	}
	known := history.Evidence.Merge
	repo := known.Repo
	if repo == "" {
		repo = history.Repo
	}
	lacks := "base and final head"
	switch {
	case known.Base != "":
		lacks = "final head"
	case known.Head != "":
		lacks = "base"
	}
	return fmt.Sprintf("Its record knows the merge of %s#%d and lacks its %s. GitHub's read of that pull request did not confirm it. ",
		repo, known.Number, lacks)
}

func MergeUnreadCause(progress record.MergeReadProgress) string {
	if progress.State == record.MergeReadStateStopped {
		return "its " + progress.Stage + " stage failed three times, the last with " + progress.Cause
	}
	return "no pull request it reads names the issue with a merge"
}
