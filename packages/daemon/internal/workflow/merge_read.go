package workflow

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// RequestInstructionLabel is in each text that tells an owner that a request for new work started
// the change it owns (D17): the root architect's start (ArchitectStartTask), the next-change notice
// and the start of a child's own architect. A reader tells the request's instruction by it.
const RequestInstructionLabel = "a request for new work started this change"

// requestInstruction is what the owner of a change a request started is told (D17, "The
// instruction"), in each of its three places. Each sentence holds at most 25 words and no
// semicolon. No program holds the change's first phase for it: the instruction is the whole
// mechanism, which a measurement of c-reopened-count may later show to need more.
const requestInstruction = "This issue's work merged, and " + RequestInstructionLabel + ". " +
	"Read what the request asks: the comment that begins `Reopened after an early close:`, or else the reason that whoever asked wrote on the issue. " +
	"Before this change ends, write that work as checks of the Verification document that run after the merge. " +
	"A request of the controller or of an architect ends with no pull request when you withdraw it with evidence that the work is done. " +
	"A request of a person ends with no pull request only when that person sets the issue to `done`, so ask them. " +
	"This change's first phase does not wait for that edit."

// requestedTask is the task of the architect that owns issue's open next change a request for new
// work started, at a root's start (ArchitectStartTask), a child's own (childArchitectStart) or the
// restart of a root's owner at its acceptance (restartFailedOwner, through childArchitectStart):
// the change runs with issue's approved design kept, and the request's instruction follows
// (requestInstruction). It names none of the change's reasons: the first start of the change's
// phase names each.
func requestedTask(issue record.Issue) string {
	return fmt.Sprintf("%s is yours, and its next change %d runs with its approved design kept. %s", issue.Key, issue.Generation, requestInstruction)
}

// Request is one request for new work on an issue (D17): who asked (record.RequesterPerson,
// claim.RoleController or claim.RoleArchitect), the text its request row keeps, and the person
// whose own Dispatch event asked for a request of a person, empty where no Dispatch user's event
// did. Person is what the request's row keeps as its asker (record.Defect.Person): only that
// person's own done ends the request with no pull request. A request whose door names no person
// counts as a person's for who asked, and confirms nothing: any person's own done ends it, and a
// session's never does. The operator's grant is such a door: its bearer names no one, and no done
// in Dispatch could carry the name its write gives.
//
// Recorded says the request reaches a todo the record already took. The door that took that todo
// may have kept its request with who asked (KeepRequest), or queued a merge read that holds it,
// which the end of that read keeps (endPendingRead), and the change then carries that row rather
// than a second one (StartRequestedChange).
type Request struct {
	Requester claim.Role
	Text      string
	Person    string
	Recorded  bool
}

// RequestOf is the request fact makes, a move of its issue to todo: who asked is the route's own
// (intake.DispatchIssue.Requester) for a route's own write, and a person's for every other event,
// a boot listing's among them. A request of a person names as its Person the Dispatch user whose
// own event wrote it (intake.DispatchIssue.DispatchUser), and only then: the boot listing names the
// person whose status change it shows, read from the issue's event log (the daemon's listedWrite).
// The daemon's own write names none, though the operator's grant gives it a PersonActor: that name
// is no Dispatch user's, so a person's own done ends the request. A session's event, an event of no
// user and a listing whose log shows no person's change name none either. Its text names the event
// that made it, and who wrote it, the operator's grant among them. The daemon never reads the
// comment a controller writes beside its request: the owner reads it.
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

// RecordedRequest is the request an issue's own record shows and no event of this transaction
// brings: a stranded child's accepted todo at its root's promotion, or a hand-over the outbox
// completes (admit's consumeHandover). It reaches a todo the record already took (Recorded), so
// the change carries the request its door kept where one did (KeepRequest), or that its waiting
// merge read held (endPendingRead), with who asked. Otherwise it names no actor, so it counts as a
// person's that names no person (D17).
func RecordedRequest(issue record.Issue) Request {
	return Request{Requester: record.RequesterPerson, Recorded: true,
		Text: fmt.Sprintf("the record shows %s at todo since Dispatch sequence %d", issue.Key, issue.LastDispatchSeq)}
}

// RequestRoute is what a door does with a request for new work on an issue (RouteRequest).
type RequestRoute int

const (
	// RequestRunsToday is today's path: the issue is no closed issue a request reaches, a person
	// confirmed that its work never merged, or it was parked and never closed.
	RequestRunsToday RequestRoute = iota
	// RequestStartsChange is one next change of the issue (StartNextChange), its merge known.
	RequestStartsChange
	// RequestWaits is a request that waits for its merge read: nothing starts and nothing clears.
	RequestWaits
)

// RouteRequest is the record's decision on a request for new work on issue, made under the fact
// lock before any clear (D17, "The merge, read first from the record"). An issue in verifying has
// its merge on its row, and starts one next change. An issue at done reads its merge history
// (record.Store.MergeHistoryOf): positive evidence (ANSWERED) saves the merge it knows and starts
// one next change, and never reads candidates. Where that merge lacks its base or its final head,
// one read of its pull request gives them first (record.MergeReadStageMetadata), and the request
// waits for it. Without positive evidence (PARTIAL, NONE), and where the known merge lacks its base
// or its final head, a person's confirmation that the work never merged is taken
// (ConsumeNeverMergedConfirmation) and the request runs as today: such a confirmation stands only
// where the read of that pull request ended without confirming the merge (closedHistoryMove).
// Otherwise a closed issue's request waits for the merge read, which the door queues here, and so
// does every request on a known merge that lacks its base or its final head, while one that only a
// park left at done with no positive evidence runs as today: a closed issue whose work never merged
// is what a missing merge cannot prove (record.ClosedHistory). Every other issue runs as today.
// record.RequestRunsToday asks this route of the same reads (record.MergeReadsOf) and writes nothing.
//
// It writes as it decides, and each caller wants those writes with the route: it saves the merge
// snapshot of a merge the history knows, queues the merge read of a request that waits
// (waitForRead), takes a person's confirmation that the work never merged, and ends a merge read
// that stands once the record answers, keeping the request the read waited for as its row where
// another request may not take its place (endPendingRead). It writes no other request row and
// moves no issue: the doors place the issue, and StartNextChange's one guard decides whether a
// change may start. It decides alone, so every door asks one rule.
//
// A standing read this build cannot read (record.PendingMergeRead.Unreadable) holds the request
// behind it before anything is written: its asker is unknown, so the door can neither end it nor
// keep the read's request, and a change started past it could start again when a build that
// reads it runs the read. A person's request the event brings is kept already: every event of an
// issue with a standing read passes pendingRequestEvent before a door routes it, and keeping it
// here too would keep it twice.
func (e *Engine) RouteRequest(ctx context.Context, tx pgx.Tx, issue record.Issue, req Request) (RequestRoute, error) {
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
	if pending != nil && pending.Unreadable != nil {
		return RequestWaits, nil
	}
	answered := history.Class == record.MergeHistoryAnswered
	if answered && !history.MissingMetadata {
		if !history.Evidence.Snapshot {
			if _, err := e.store.PutMergeSnapshot(ctx, tx, issue.Key, history.Evidence.Merge); err != nil {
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

// endPendingRead ends the merge read that stands for issue (pending), where one does, once the
// door answers req without it. The read's request is kept as its row first (KeepRequest), with
// who asked, so the change the door starts carries it (requestedChangeReasons), or the rerun as
// today does (CarryOpenRequests), where req may not take its place. req reaches a todo the record
// already took (Request.Recorded): it brings no asker of its own, and the read holds the asker
// that todo had, a controller's or an architect's among them, which the owner may withdraw. Or the
// read waits for a person's request and req is no request of that same Dispatch user
// (anotherAsker): a person's request outlives its read, as on a move out of todo
// (closedHistoryMove). Any other request of the controller or of an architect ends with the read.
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

// anotherAsker says whether read, a request that waits for its merge read, is a person's and req is
// no request of that same Dispatch user: req names no person, or another one. Only its asker's own
// done ends a person's request with no pull request, so neither a later request (pendingRequestEvent)
// nor a door that ends the read (endPendingRead) writes another asker over it or drops it.
func anotherAsker(read record.MergeRead, req Request) bool {
	return read.Requester == record.RequesterPerson && (req.Person == "" || req.Person != read.Person)
}

// waitForRead queues the merge read of a request that waits for it (record.MergeRead), where none
// stands: one row stands for an issue at a time, and a later request reaches the standing row
// alone (pendingRequestEvent).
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

// requestObserved is issue with fact's observation on it (observedIssue) and the record's status
// todo: the request taken, which a change then starts from, or which waits for its merge read
// with the status the read's apply keys on.
func (e *Engine) requestObserved(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchIssue) (record.Issue, error) {
	observed, err := e.observedIssue(ctx, tx, issue, fact)
	if err != nil {
		return issue, err
	}
	observed.Status = "todo"
	return observed, nil
}

// RequestInPlace says whether a request for new work on issue, in verifying or at done, starts its
// change where the issue stands, by the engine's doors (requestDoor, mergeRead), or is admission's
// to place. It is the one statement of that placement, which the engine's doors and admission's
// (admit's strandedRequest and applyMergeRead) all ask.
//
// A root in verifying whose tree does not linger starts its change in place. A root at done or
// lingering is admission's to re-admit (record.Issue.Readmittable). A child, in verifying or at
// done, starts its change in place only in a tree that is live (record.TreeLive). In a tree that is
// not live it is admission's: a labelled child becomes a root of its own (admit's orphan), and an
// unlabelled one keeps its request until its change starts (KeepRequest). A child whose root has
// no record is admission's too: no tree runs, so nothing can start a change in place.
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

// requestDoor is the engine's door of a request for new work (D17): a todo on an issue in
// verifying or at done whose change starts where it stands (RequestInPlace). It decides by
// RouteRequest and places the issue there: a change starts in place, a request that waits records
// the observation with the status todo, and today's path is the caller's (ReenterChild). Every
// other such issue is admission's to place, so it answers false for it.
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

// StartRequestedChange starts the next change of key that request asked for at place, from the
// record as it stands now, its merge snapshot saved: the one call every door makes once the
// record's decision (RouteRequest) or a merge read's answer says the work merged.
//
// An issue at done works no change, so a change its record still names as open
// (record.OnNextChange) is taken as ended. A person's done on an open change left such a record
// before personClosedPast ended the change, and a park during a change leaves one still: no leave
// ends a change. The door has already taken the request, so StartNextChange's guard, reading the
// change as open, would start nothing and leave the issue at done for good.
//
// The change carries, beside the request, every open reason that only a merge or a withdrawal
// ends (requestedChangeReasons): the requests and reported defects a parked change carried, which
// a park ends none of, and any no change carries. Left to the change they rode in, which never
// merges, each would be a reason again once this change merged (record.CarriedNow), and the judge
// of the close would start one more change on it with nobody asking.
//
// A request that reaches a todo the record already took (Request.Recorded) finds the request its
// door kept where the door could not place the issue (KeepRequest), or the request its merge read
// held, which the door kept as it ended the read (endPendingRead), and a request of the same
// asker and text finds the row an earlier handler of the same event kept, as a later request over
// a person's waiting request is kept (pendingRequestEvent) before the door ends the read. That row
// is among the open reasons the change carries, with who asked and which person, so no second row
// is written, and the close waits from the change's start as a request's does. Every other request
// writes its own row (ChangePlace.Request).
//
// It answers the record StartNextChange started, nil where the issue has no record or the guard
// started nothing.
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
	kept := slices.ContainsFunc(open, func(d record.Defect) bool {
		return d.Open() && d.Kind == record.DefectKindRequest && d.Role == request.Requester && d.Text == request.Text
	})
	if kept || request.Recorded && slices.ContainsFunc(open, keptRequest) {
		now := e.now()
		place.WaitsSince = &now
	} else {
		place.Request = &request
	}
	return e.StartNextChange(ctx, tx, *issue, requestedChangeReasons(open, nextGeneration(*issue)), place)
}

// requestRow is the row (record.DefectKindRequest) that keeps req, a request for new work on
// issue at its generation, taken at now: who asked, its text and the person who asked. The change
// the request starts writes it and carries it (StartNextChange), and a request no change carries
// yet is kept as it (KeepRequest).
func requestRow(issue record.Issue, req Request, now time.Time) record.Defect {
	return record.Defect{Issue: issue.Key, Generation: issue.Generation, Kind: record.DefectKindRequest, Text: req.Text,
		Role: req.Requester, Person: req.Person, ReportedAt: now}
}

// KeepRequest keeps req, a request for new work on issue that no change carries yet, as its row
// (requestRow), with who asked and which person. Four places keep one. Admission keeps the request
// on a child that its tree cannot place now (RequestInPlace) and that it leaves where it stands
// (admit's strandedRequest and applyMergeRead), where the record decided that its work merged
// (RouteRequest) or the merge read found the merge: at done its tree's run starts the change it
// asked for (StartRequestedChange, with a request that reaches the todo the record took), and in
// verifying the judge of the close does (startChangeIfDue), which the controller's tick reaches as
// do other events: once the change's moment has come (changeDue) and no run of the child is open,
// it starts the change in place unless the root lingers, whether or not the tree runs. A root the
// workflow closed or parked lingers until a re-admission or a request on it clears the linger,
// which for a request that waits for its merge read is when the read answers
// (record.Issue.Lingers). The change then waits at admitted, and only the waiting line starts its
// first phase: never before its tree runs and it takes a slot, and later where the line holds it
// longer, at the design gate for one (record.Waiting, record.LineFirstPhase). A later request of a
// person while a person's request waits for its merge read is kept beside it
// (pendingRequestEvent), and the change the read starts carries both. A door whose request the
// record answers while a read waits ends that read and keeps the read's request where the door's
// may not take its place (RouteRequest, through endPendingRead): a request that reaches a todo the
// record already took, whoever asked the read, and a request of another asker over a person's
// read. And a move out of todo that ends a person's request waiting for its merge read keeps that
// request (closedHistoryMove, through endPendingRead). The row stands carried by no change until a
// start of a run carries it (requestCarriedOn). A request of a person ends with no pull request
// only on its asker's own done, or any person's where it names none (personClosedPast,
// doneOnClosed).
func (e *Engine) KeepRequest(ctx context.Context, tx pgx.Tx, issue record.Issue, req Request) error {
	if _, err := e.store.PutDefect(ctx, tx, requestRow(issue, req, e.now())); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a request no change carries yet is kept as its row", "issue", issue.Key,
		"tree", issue.Tree, "phase", issue.Phase, "requester", req.Requester)
	return nil
}

// keptRequest says whether d is a request kept as its row (KeepRequest): a request no change
// carries. StartNextChange carries each request row it writes at once, so only a kept one stands
// uncarried.
func keptRequest(d record.Defect) bool {
	return d.Kind == record.DefectKindRequest && d.CarriedBy == 0
}

// requestCarriedOn says whether d is an open request (record.DefectKindRequest) that a run of its
// issue at generation carries on: one that generation does not carry yet, whatever earlier run
// carried it. It is the one rule both starts of a run follow, a next change a request starts
// (requestedChangeReasons) and a rerun on today's path (CarryOpenRequests). A request stays open
// until a merged run carries it (record.Store.MergeDefects) or a withdrawal ends it, so an open one
// belongs to work that has not merged. A start that left it to the run that carried it before, one
// parked and never merged, would leave it a reason once the new run merged (record.CarriedNow), and
// the judge of that close would start one more change with nobody asking.
func requestCarriedOn(d record.Defect, generation uint64) bool {
	return d.Open() && d.Kind == record.DefectKindRequest && d.CarriedBy != generation
}

// CarryOpenRequests carries, at generation, each open request of key that a run at that
// generation carries on (requestCarriedOn). generation is the new generation of the run a request
// takes on today's path: a child's re-entry (ReenterChild) and admission's re-admission (admit's
// readmit). A person's backlog that ends a request waiting for its merge read keeps that request,
// and the todo after it reruns the work as today. That run answers the request, so its merge ends
// it, and the judge of its close counts it as no reason of a next change (changeReasons). A rerun
// parked and asked again carries it on the same way. Reported defects are left as they stand.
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

// requestedChangeReasons is each of open, an issue's open reasons, that the change a request
// starts at generation carries on: each request a run carries on (requestCarriedOn), and each
// reported defect (record.DefectKindDefect), which holds the close until a merged change carries it
// or a withdrawal ends it, whatever generation carried it before. A check's reason and a production
// check's are left out: a carry of one always holds (record.CarriedNow), and one no change carries
// is the judge's, which reads the checks at the change's merge (changeReasons).
func requestedChangeReasons(open []record.Defect, generation uint64) []record.Defect {
	var reasons []record.Defect
	for _, defect := range open {
		if requestCarriedOn(defect, generation) || defect.Open() && defect.Kind == record.DefectKindDefect {
			reasons = append(reasons, defect)
		}
	}
	return reasons
}

// pendingRequestEvent is a newer Dispatch event of an issue whose request waits for its merge
// read (record.Store.PendingMergeRead). Any such event asks one read of the issue's links, since a
// person ends the wait by linking the merged pull request. A later request by a person, a move to
// todo the route made for them (the operator's grant among them) or a status move of theirs,
// reaches the pending request by who asked for it. A pending request of the controller or of an
// architect becomes the person's: the later request's asker, text and person replace the row's
// (record.Store.TakeOverMergeRead), and so does a later request of the same Dispatch user over a
// pending request of that person, which keeps its asker and person and takes the later text. A
// pending request of any other person keeps its asker, its text and its person, since only its
// asker's own done ends it: the later request is kept as its own row (KeepRequest), which the
// change the read starts carries beside it (StartRequestedChange). A later request of a session,
// the controller's or an architect's, changes nothing, nor does an edit, an echo or the listing.
// An issue whose record, read in this transaction, shows no such request (Issue.MergeReadWaits)
// writes nothing. A pending row this build cannot read (record.PendingMergeRead.Unreadable) is
// read before the refresh and gets none: its asker is unknown, so a person's later request takes
// nothing over and is kept as its own row, whatever the refresh would answer, and every other
// event writes nothing.
func (e *Engine) pendingRequestEvent(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchIssue) error {
	if !issue.MergeReadWaits {
		return nil
	}
	pending, err := e.store.PendingMergeRead(ctx, tx, issue.Key)
	if err != nil || pending == nil {
		return err
	}
	moved := statusMoved(&issue, fact) || fact.Status != issue.DispatchStatus
	personsRequest := fact.Status == "todo" && moved && fact.PersonActor != ""
	if pending.Unreadable != nil {
		if !personsRequest {
			return nil
		}
		return e.KeepRequest(ctx, tx, issue, RequestOf(fact))
	}
	refreshed, err := e.store.RefreshMergeRead(ctx, tx, issue.Key, e.now())
	if err != nil || !refreshed || !personsRequest {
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

// closedHistoryMove takes a move of issue, at done, to backlog, icebox, triage or done (D17, "A
// person's confirmation is separate from merge evidence"). The move ends a request that waits for
// its merge read. A person's request outlives its read: it is kept as its row with its asker
// (KeepRequest) before the read is cancelled, and only its asker's own done ends it with no pull
// request (doneOnClosed, which a done of the asker reaches in this same transaction). A request of
// the controller or of an architect ends with the read. Where the issue closed
// (record.ClosedHistory) and its record holds no proof of its merge, only a person's backlog in
// Dispatch moves it as today: a
// Dispatch user's own event (intake.DispatchIssue.DispatchUser). A merge the record knows without
// its base or its final head is no such proof once the read of its pull request ended without
// confirming it (unconfirmedMerge), as merge-unread tells the controller (tellMergeUnread). The
// backlog records that person's confirmation that the work never merged
// (record.Store.ConfirmNeverMerged): the next todo takes today's rerun (RouteRequest), which
// carries the request kept here (CarryOpenRequests). The operator's backlog
// through its grant (the daemon's own write) confirms nothing: under `controller: operator` the
// controller's agent holds the operator's token too, so the grant proves no person. Every other
// move of it, a person's icebox or triage and any move by the operator's grant, a controller, an
// architect, a session, the boot listing or an event of no actor, keeps the record's own status
// done with the observation, so the next request is again a closed issue's, and answers true:
// nothing leaves the workflow again. The move still reaches the agent of the issue's open retro
// after its close, which the retro keeps with its pod: in a turn of the issue's phase work, that
// agent is told the work stops, as a leave at the same status tells it (tellKeptTurns). A done
// after such a move, other than the daemon's own write, is a move all the same, since Dispatch
// showed another status: dispatchIssue takes it on the one path of a done, and its leave ran at
// the close. A done move, and every move of an issue whose merge is known or that never closed,
// goes on as today. A standing read this build cannot read (record.PendingMergeRead.Unreadable)
// stands through the move: its asker is unknown, so the move neither ends it nor keeps its request.
func (e *Engine) closedHistoryMove(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchIssue) (bool, error) {
	pending, err := e.store.PendingMergeRead(ctx, tx, issue.Key)
	if err != nil {
		return false, err
	}
	if pending != nil && pending.Unreadable == nil {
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
	// The keep returns the record to done from a status under which no merge carried a wait of the
	// issue (openStackedChecks) and no stacked carry read decided anything (stackedCarryRead).
	if issue.Status != record.DoneStatus {
		if err := e.carryStandingWaits(ctx, tx, kept); err != nil {
			return true, err
		}
	}
	// Only a retro's agent is kept here, since a move that is no done starts and runs no retro
	// (retroAtClose). Nothing here stops a claim, so a check of a merge its read could not confirm
	// goes on with its look.
	retro, err := e.keptRetroAgents(ctx, tx, issue, retroClosePlan{})
	if err != nil {
		return true, err
	}
	return true, e.tellKeptTurns(ctx, tx, issue, fact.Status, movedBy(fact), retro, "", "")
}

// PersonsMoveDecides says whether a move of issue, out of the workflow, does what it does by who
// made it: its request waits for its merge read (record.Issue.MergeReadWaits), so only a person's
// backlog confirms that its work never merged (closedHistoryMove), or a person's request of it is
// open, which only that person's done ends (doneOnClosed). A listing names no actor, so for such an
// issue the daemon's boot listing reads who made the status it shows from the issue's event log,
// whatever status it shows (the daemon's listedWrite), and admission gives the engine its done on
// the issue at done (admit's applyListed), as the move's own event would reach dispatchIssue.
func (e *Engine) PersonsMoveDecides(ctx context.Context, tx pgx.Tx, issue record.Issue) (bool, error) {
	decides, err := e.PersonsMoveDecideOf(ctx, tx, []record.Issue{issue})
	return decides[issue.Key], err
}

// PersonsMoveDecideOf is PersonsMoveDecides of each of issues, true by its key, with at most one
// read of the store for all of them: the boot listing asks it once for every recorded issue it
// prepares.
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

// unconfirmedMerge says whether history's known merge (ANSWERED) is one the merge read could not
// confirm: the merge lacks its base or its final head, and the read that waited for them (pending)
// ended unread or stopped. That read only ends so where GitHub's read of the merge's pull request
// answered no merge of the issue, found no such pull request, or failed past its bound, and no
// other row of the record answered (the executor's nextMergeRequest), so the record cannot tell
// whether the work merged.
func unconfirmedMerge(history record.MergeHistoryRow, pending *record.PendingMergeRead) bool {
	return history.MissingMetadata && pending != nil && pending.Read.Progress.State != ""
}

// MergeReadRequest is the standing request a merge read's fact answers (intake.MergeRead), read
// again under the fact lock: the issue as its record holds it and who asked, what and which person,
// from the standing merge_read row as it stands now (requestOfRead), never from the executor's copy
// (D17, "The merge read", step 4). It answers false where the fact applies to nothing: the record
// holds another generation, the issue is no longer at done with the status todo, no row of the
// fact's generation stands, or the row that stands is one this build cannot read.
func (e *Engine) MergeReadRequest(ctx context.Context, tx pgx.Tx, fact intake.MergeRead) (record.Issue, Request, bool, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil || issue.Generation != fact.Generation || issue.Phase != phase.Done || issue.Status != "todo" {
		return record.Issue{}, Request{}, false, err
	}
	pending, err := e.store.PendingMergeRead(ctx, tx, fact.Issue)
	if err != nil || pending == nil || pending.Unreadable != nil || pending.Read.Generation != fact.Generation {
		return record.Issue{}, Request{}, false, err
	}
	return *issue, requestOfRead(pending.Read), true, nil
}

// requestOfRead is the request read, a standing merge_read row, keeps: who asked, its text and the
// person who asked. The read's apply (MergeReadRequest) and an end of the read that keeps a
// person's request (endPendingRead) both take the request from it.
func requestOfRead(read record.MergeRead) Request {
	return Request{Requester: read.Requester, Text: read.Request, Person: read.Person}
}

// mergeRead applies the merge read's answer (intake.MergeRead) under the fact lock, where its
// request still stands (MergeReadRequest): it saves the merge through the snapshot's one writer
// (record.Store.PutMergeSnapshot), which keeps a later merge that stands already, and places the
// issue where its change starts in place (RequestInPlace), a child of a live tree: its change
// starts there with the request as the row stands now, and the row ends. Admission, which runs
// after this handler, places every other issue from the same row: a root, an orphan and a child of
// a tree that does not run.
func (e *Engine) mergeRead(ctx context.Context, tx pgx.Tx, fact intake.MergeRead) (intake.Result, error) {
	issue, req, standing, err := e.MergeReadRequest(ctx, tx, fact)
	if err != nil || !standing {
		return intake.Result{}, err
	}
	if _, err := e.store.PutMergeSnapshot(ctx, tx, issue.Key, fact.Merge); err != nil {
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

// mergeUnread applies the merge read's report that it found no candidate that answers
// (intake.MergeUnread): while the request still waits on a row of that generation this build
// reads, and its controller was never told of it, the controller is told now (tellMergeUnread). The
// daily turn tells it again once each UTC day after (tellEachMergeUnread).
func (e *Engine) mergeUnread(ctx context.Context, tx pgx.Tx, fact intake.MergeUnread) (intake.Result, error) {
	pending, err := e.store.PendingMergeRead(ctx, tx, fact.Issue)
	if err != nil || pending == nil || pending.Unreadable != nil || pending.Read.Generation != fact.Generation || !pending.Read.ToldAt.IsZero() {
		return intake.Result{}, err
	}
	return intake.Result{}, e.tellMergeUnread(ctx, tx, *pending, fact.Cause)
}

// tellEachMergeUnread is the daily turn of merge-unread: at the first controller tick of each UTC
// day, the controller is told once of each request whose merge read ended unread or stopped and
// that it was not told of yet that day. It sends no read and queues none: the row's progress and
// its due time stay as the read left them.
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

// tellMergeUnread tells the project's controller (merge-unread) that Legion cannot tell whether the
// work of pending's issue merged, and why, and marks the row told now. Where the record knows a
// merge without its base or its final head, the notice names that pull request and what it lacks
// (unconfirmedSentence). A person ends the wait: a link of the merged pull request on the issue,
// which the read then reads, or a backlog and then a todo that confirm the work never merged
// (closedHistoryMove). Each sentence holds at most 25 words and no semicolon.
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

// unconfirmedSentence is what merge-unread says of the merge history knows without its base or its
// final head (record.MergeHistoryRow.MissingMetadata): its pull request, in the merge's repository
// or the issue's own where the merge names none, and what of it the record lacks. It is empty
// where history knows no such merge. Each sentence holds at most 25 words and no semicolon.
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

// MergeUnreadCause is what a merge read that ended with no answer waits on, as merge-unread names
// it: the stage that failed three times and its last failure, or a search that found no pull
// request naming the issue with a merge. The outbox's executor names by it its MergeUnread fact's
// cause and the wait its row saves, so the notice at once, the daily one and the row's wait say
// the same.
func MergeUnreadCause(progress record.MergeReadProgress) string {
	if progress.State == record.MergeReadStateStopped {
		return "its " + progress.Stage + " stage failed three times, the last with " + progress.Cause
	}
	return "no pull request it reads names the issue with a merge"
}
