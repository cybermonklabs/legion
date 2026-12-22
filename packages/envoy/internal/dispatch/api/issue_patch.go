package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/boardrank"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// IssuePatchApplicationName is the prefix of the application_name each invocation of writeIssue,
// the PATCH's write core, shows under the test hooks, as <prefix>:<boot>:<seq>
// (store.TestHookName): on each wait of the hold before its transaction (patchHold, through
// store.WithHoldApplicationName) and on the transaction. This includes a PATCH, a status change's
// step (status_change.go) and the start-up repair's reopen (parent_status_repair.go). The
// connection's own name returns when each wait of the hold ends and when the transaction ends.
const IssuePatchApplicationName = "dispatch-issue-patch"

// issueUpdatedNow is the value every write that stamps an issue's updated_at itself sets it to:
// the statement's own moment, clock_timestamp(), and never below what the row already holds. A
// write's transaction begins before it takes the issue's locks, and now() is that beginning, so
// a write that waited behind another one would otherwise stamp a time older than the one that
// write committed, and updated_at would move backwards; the page's issue cache keeps the newest
// updated_at it has seen and drops an older answer. An event append keeps its own rule,
// greatest(updated_at, the event's created_at) (events.Broker.Append), which never moves the
// column backwards either.
const issueUpdatedNow = "greatest(updated_at, clock_timestamp())"

// updateIssueInput is the body of PATCH /api/v1/issues/{key}, and the members of PATCH
// /api/v2/issues/{key}'s body other than its design gates and its status-change options
// (patchIssueV2Input).
type updateIssueInput struct {
	Title         *string               `json:"title"`
	Status        *string               `json:"status"`
	Rank          *rankInput            `json:"rank"`
	Labels        *[]string             `json:"labels"`
	LabelsAdd     *[]string             `json:"labels_add"`
	ExpectedSeq   *int64                `json:"expected_sequence"`
	Priority      json.RawMessage       `json:"priority"`
	Route         *string               `json:"route"`
	ExternalLinks *[]model.ExternalLink `json:"external_links"`
	Assignee      json.RawMessage       `json:"assignee"`
	Parent        json.RawMessage       `json:"parent"`
	Needs         json.RawMessage       `json:"needs"`
	BlockedBy     json.RawMessage       `json:"blocked_by"`
	waits         issueWaitsInput
	// NeedsAdd and NeedsRemove are issue keys whose blocked-by links the write adds and removes,
	// merged into the links the issue holds when the write commits, so every other link stays
	// (mergeNeeds). Neither goes beside a non-null needs or blocked_by, which replaces the whole
	// list. The answer to a write that carries either holds needs_change (issuePatchAnswer).
	NeedsAdd    *[]string `json:"needs_add"`
	NeedsRemove *[]string `json:"needs_remove"`
	// Advances is the replacement list of priority ids this issue advances ([] clears it), and
	// AdvancesRevision the revision the read this write is answering returned. A write that
	// carries the revision is a whole-set write; one that carries none writes single acts and
	// may change at most one relation (refuseAdvancesRevision).
	Advances         *[]string       `json:"advances"`
	AdvancesRevision *int64          `json:"advances_revision"`
	Components       json.RawMessage `json:"components"`
	Repo             json.RawMessage `json:"repo"`
	DueDate          json.RawMessage `json:"due_date"`
	Actor            *model.Actor    `json:"actor"`
	// RefuseOpenForeignChildren asks, beside a status of retro or done, that the write be refused
	// while a child of another project is open (refuseOpenForeignChildren). The Legion daemon's
	// sign_off and close_root send it; a person's status write does not, and is taken as before.
	RefuseOpenForeignChildren bool `json:"refuse_open_foreign_children"`
}

// patchIssue is PATCH /api/v1/issues/{key}: it decodes the body, resolves who writes it, and
// answers what the write core (writeIssue) wrote.
func (s *server) patchIssue(w http.ResponseWriter, r *http.Request) {
	var input updateIssueInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.answerIssueWrite(w, r, issueWriteCall{fields: input})
}

// answerIssueWrite serves one write of the issue the request's path names through writeIssue: it
// resolves who writes from the request and the actor the call's fields name, writes, and answers
// the issue with its advice, and with needs_change for a write whose body carries needs_add or
// needs_remove (issuePatchAnswer), or the write's refusal. The plain PATCH of both versions and
// the marked status write (POST /api/v2/issues/{key}/status-writes) answer through it, so the two
// answer alike; the status-change form of PATCH /api/v2/issues/{key} goes to
// changeIssueStatusFrom. Only /api/v2 takes design_gates alongside the other issue fields.
func (s *server) answerIssueWrite(w http.ResponseWriter, r *http.Request, call issueWriteCall) {
	writer, err := s.requestWriter(r, call.fields.Actor)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	if call.fields.Labels != nil {
		warnOfALoneCR(r, "labels", (*call.fields.Labels)...)
	}
	if call.fields.LabelsAdd != nil {
		warnOfALoneCR(r, "labels_add", (*call.fields.LabelsAdd)...)
	}
	if call.fields.ExternalLinks != nil {
		for _, link := range *call.fields.ExternalLinks {
			warnOfALoneCR(r, "external_links.url", link.URL)
		}
	}
	call.writer, call.key = writer, r.PathValue("key")
	call.outliving, call.adviceRoute = outlivingTheClient(r), routeName(r.Context())
	written, err := s.writeIssueAgainOnStale(r.Context(), call)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, withAdvice(issuePatchAnswer{Issue: written.issue, NeedsChange: written.needsChange}, written.advice))
}

// issuePatchAnswer is the answer of a write through answerIssueWrite: the issue as the write left
// it, and beside its fields needs_change, what a write whose body carries needs_add or needs_remove
// did to its blocked-by links. needs_change is nil for every other write, whose answer is then the
// issue alone, which is why needs_change is optional in the shape of the routes that answer it.
type issuePatchAnswer struct {
	model.Issue
	NeedsChange *issueNeedsChange `json:"needs_change,omitempty"`
}

// issueWriteCall is one write of one issue through the PATCH's write core (writeIssue).
type issueWriteCall struct {
	// writer is who writes: its actor is the actor every row and event of the write records.
	writer issueWriter
	// key is the issue the write writes.
	key string
	// fields are the fields the write writes, as the PATCH's body decodes them. writeIssue
	// parses and checks them as the PATCH does.
	fields updateIssueInput
	gates  []issueDesignGate
	// outliving is a context that does not end when the client goes away (outlivingTheClient):
	// the close's settlement before the transaction, and its ask sweep after the commit, run on
	// it.
	outliving context.Context
	// adviceRoute is the route that the write's advice names (writeAdviceBefore).
	adviceRoute string
	// comment is the comment that the write leaves on the issue, or nil for none. It is written in
	// the write's own transaction, after the write's own events, so the write and its comment
	// commit together or not at all. A write that changes nothing leaves no comment.
	comment *issueComment
	// step is what the write of one step of a status change (status_change.go) or of the start-up
	// repair (parent_status_repair.go) carries beside the PATCH's fields, or nil for a PATCH.
	step *issueWriteCallStep
	// outageEnd binds the dedicated outage close's effect and recovery to this standard issue
	// write. It is nil for every ordinary status write.
	outageEnd *outageEndWrite
	// writeID is the UUID of a marked status write (POST /api/v2/issues/{key}/status-writes),
	// which writeIssue stores on the write's own issue event (model.IssueEventPayload.WriteID) and
	// on no other event it appends: not on the asks' events of a close or a reopen, nor on the
	// parent's, nor on those of the issues under it. It records the UUID beside that event in
	// event_write_ids (queueWriteID), whose key refuses a UUID an event already carries, on any
	// issue: the write then answers 409 WRITE_ID_TAKEN and appends nothing (writeIDTaken). Empty
	// for every other write.
	writeID string
	// rankVisibility is the writer's view (access.VisibilityArgument), through which a move reads
	// the neighbours it names (boardrank.PlanMove): writeIssue resolves it once, for a move that
	// names one.
	rankVisibility []byte
}

// issueWriteCallStep is what the write of one step of a status change (POST
// /api/v1/issues/{key}/status-change, or the status-change form of PATCH /api/v2/issues/{key}:
// changeIssueStatusFrom) or of the start-up repair (RunParentStatusRepairAtBoot) carries beside
// the PATCH's fields. Each step is a write of its own, and it decides its write from what it reads
// under its own owner lock, not from the plan that the call read before its first step.
type issueWriteCallStep struct {
	// named is the issue that the status change names, or empty for a step of the repair, which
	// names none. A fenced step, or a step of a keyed call (claim), that holds its owner lock reads
	// back the ids of every event the step appended on it (issueWriteResult.namedEvents).
	named string
	// fence is the call's fence on named, or nil for a call that sent no expected_sequence.
	fence *issueWriteFence
	// claim is the request key's claim of a keyed status change, nil for a call with no key and
	// for a step of the repair: a step that writes adds its entry to the call's recovery point
	// under it (queueStatusChangeStep).
	claim *requestKeyClaim
	// leaves reports, from the issue as the step reads it under its owner lock, that the step
	// leaves the issue as it stands: the step writes no row, no event and no comment, and rolls
	// its transaction back. It is nil for a step that always writes: the named issue's own.
	leaves func(ctx context.Context, tx pgx.Tx, before model.Issue) (bool, error)
	// moved is what the write of a step of an option changes, from the issue as the step reads it
	// under its owner lock, which the comment on named lists (statusChangeRun.namedComment). A
	// step of a keyed call that writes keeps it in the call's recovery point (queueStatusChangeStep).
	// It is nil for the named issue's own step and for a step of the repair.
	moved func(before model.Issue) statusChangeMove
	// sweepsLater is that the caller runs the ask sweep of the step's close itself, after the
	// call's last step (issueWriteResult.closed), so that no fence of the call reads the events of
	// the sweep. Only the named issue's own step sets it.
	sweepsLater bool
}

// issueWriteFence is the fence of a status change that sent expected_sequence: the sequence it
// sent, and the ids of the events on the named issue that the call counts as its own. Each step
// locks the named issue beside its own issue, and refuses 409 ISSUE_CHANGED when an event on the
// named issue after that sequence is not one of the call's own.
type issueWriteFence struct {
	sequence int64
	own      map[int64]bool
}

// refuseForeignEvents is the fence of one step, which holds the named issue's owner lock: 409
// ISSUE_CHANGED when an event on named after the fenced sequence is not one of the call's own.
func (fence *issueWriteFence) refuseForeignEvents(ctx context.Context, tx pgx.Tx, named string) error {
	rows, err := tx.Query(ctx, `select id from events where issue_key = $1 and seq > $2 order by id`, named, fence.sequence)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return err
	}
	for _, id := range ids {
		if !fence.own[id] {
			return errIssueChanged()
		}
	}
	return nil
}

// errIssueChanged is the 409 ISSUE_CHANGED of a write whose expected_sequence is no longer the
// issue's last event.
func errIssueChanged() error {
	return errorf(apicode.IssueChanged, "issue changed since the hand-over read")
}

// issueWriteResult is what writeIssue wrote.
type issueWriteResult struct {
	// issue is the issue as the write answers it.
	issue model.Issue
	// advice is the advice the write answers beside the issue (withAdvice).
	advice *writeAdvice
	// previousLastSeq is the issue's last_seq as the write read it under the issue's owner
	// lock, before the write appended any event.
	previousLastSeq int
	// wrote is false for a write that found nothing to change and wrote nothing, and for a step
	// of a status change that left its issue as it stands (issueWriteCallStep.leaves).
	wrote bool
	// appended is each event the write appended, with its owner and its id, in the order the
	// write queued them.
	appended []*model.Event
	// namedEvents is, for a fenced step or a step of a keyed call that holds the owner lock of the
	// issue the call names, the ids of the events on that issue after its last_seq as the step
	// read it under that lock: every event the step appended there, those that document work
	// appends through the ledger's event sink included. They are what the fence of a later step
	// of the call counts as its own. It is empty for every other write.
	namedEvents []int64
	// closed is that the write closed the issue, and withdrawn is the asks that the close
	// withdrew: what the close's ask sweep takes (sweepClosedIssueAsks). writeIssue runs that
	// sweep itself, except for a step whose caller sweeps later (issueWriteCallStep.sweepsLater).
	closed    bool
	withdrawn []model.Ask
	// moved is what the write of a step of an option changed (issueWriteCallStep.moved): nil for
	// every other write, and for a write that wrote nothing.
	moved *statusChangeMove
	// needsChange is what a write whose body carries needs_add or needs_remove did to the issue's
	// blocked-by links (mergeNeeds), which its answer carries (issuePatchAnswer), also where it
	// changed none. It is nil for every other write.
	needsChange *issueNeedsChange
	// reopenedAbove is each closed issue above the issue that its reopen moved to in_progress
	// (reopenAbove), parent first, as the write leaves each: nil for every other write.
	reopenedAbove reopenedIssues
}

// writeIssueAgainOnStale is writeIssue, written again while its transaction finds the documents
// it prepared before it stale (docs.ErrPreparationStale): each write prepares them afresh, outside
// its transaction, and one that runs again has rolled its transaction back and answered nothing.
// Only a change of a document between a write's preparation and its transaction's read of it makes
// another, so ctx's end is the one bound. Every caller of writeIssue writes through this. The
// documents a close or a reopen writes are prepared before the first write (statusDocuments).
//
// It writes again too where the transaction finds its hold no longer whole (patchHold): a key the
// write names became an issue (errDependencyHoldMoved), or an issue under the written one that the
// hold did not hold now takes its priority from it (store.ErrHoldIncomplete). Each such attempt
// rolled back before any wait, and it answers the last of dependencyHoldAttempts. A write of the
// links whose owed merge window read found its row held (delivery.Attributor.QueueLinkedReads, a
// try) rolled back too: it logs rowsHeldRewrite with writer issue-link-reads, waits for that row
// outside any transaction (store.Pool.WaitForRefusedTry), and writes again with no attempt counted.
//
// A reopen's follow of the versions a settlement wrote while the issue was closed can carry an
// approval (docs.FollowClosedIssueVersions), which takes the lock of a root's list of terms: each
// attempt runs under withPreparedWrite (writeIssuePrepared), so that lock is only tried inside the
// transaction, and a held lock is waited for with no transaction open before the attempt runs
// again.
func (s *server) writeIssueAgainOnStale(ctx context.Context, call issueWriteCall) (issueWriteResult, error) {
	pool, err := s.readyPool()
	if err != nil {
		return issueWriteResult{}, err
	}
	for attempt := 1; ; {
		written, err := s.writeIssuePrepared(ctx, call)
		if refused, waitErr := pool.WaitForRefusedTry(ctx, err); refused {
			s.log().Info(rowsHeldRewrite, "writer", "issue-link-reads", "owner", call.key, "error", err)
			if waitErr != nil {
				return written, waitErr
			}
			continue
		}
		if attempt == dependencyHoldAttempts || !(errors.Is(err, errDependencyHoldMoved) || errors.Is(err, store.ErrHoldIncomplete)) {
			return written, err
		}
		attempt++
	}
}

// writeIssuePrepared is one attempt of writeIssueAgainOnStale: writeIssue on the documents its
// write prepares before its transaction (statusDocuments), under withPreparedWrite, which prepares
// them again where the transaction finds them stale and waits, with no transaction open, for the
// lock of a root's list of terms that the transaction found held, before it writes again. Every
// transaction it begins has committed or rolled back when it returns.
func (s *server) writeIssuePrepared(ctx context.Context, call issueWriteCall) (issueWriteResult, error) {
	var written issueWriteResult
	err := s.withPreparedWrite(ctx, s.statusDocuments(ctx, call), func(ctx context.Context) error {
		var err error
		written, err = s.writeIssue(ctx, call)
		return err
	})
	return written, err
}

// statusDocuments is the documents call's write prepares before its transaction: the issue's
// (issueDocuments) where the write may close or reopen it, whose transaction then writes the
// issue's ask states into them (prepareWithdrawal, prepareRestoration), and none for any other
// write. Which it is waits for the owner's lock; read here on the pool, the write may close it
// where it asks for done, and may reopen it where it asks for any other status of an issue the
// pool finds closed. A read that fails prepares nothing, and the transaction prepares what it
// finds for the attempt after.
func (s *server) statusDocuments(ctx context.Context, call issueWriteCall) []string {
	if call.fields.Status == nil {
		return nil
	}
	if strings.TrimSpace(*call.fields.Status) != "done" {
		pool, err := s.readyPool()
		if err != nil {
			return nil
		}
		var closed bool
		if err := pool.QueryRow(ctx, issueClosedRead, call.key).Scan(&closed); err != nil || !closed {
			return nil
		}
	}
	return s.issueDocuments(ctx, call.key)
}

// writeIssueAttempt is one attempt of the PATCH's write core (writeIssue). It parses the call's
// fields, takes the owner locks of the issue and of every issue the write names, decides the
// write's refusals under them, and writes the issue's row and everything beside it, the call's
// comment included, in a transaction of its own, which it commits. Then it publishes what it
// appended. Each refusal is an error that writeHandlerError answers with the status, code and text
// the PATCH answers.
func (s *server) writeIssueAttempt(ctx context.Context, call issueWriteCall) (issueWriteResult, error) {
	input, actor := call.fields, call.writer.actor
	// needs or blocked_by replaces the issue's whole list of blocked-by links, and needs_add and
	// needs_remove change the links they name alone (mergeNeeds), so a write takes one kind or the
	// other.
	changesBlockers := input.NeedsAdd != nil || input.NeedsRemove != nil
	if input.waits.provided && changesBlockers {
		return issueWriteResult{}, errorf(apicode.BlockedByInput, "%s cannot be set beside needs_add or needs_remove", input.waits.field)
	}
	waits, err := resolveIssueWaits(input.waits)
	if err != nil {
		return issueWriteResult{}, err
	}
	waitsProvided := waits.provided
	blockerAdds, blockerRemoves, err := normalizeNeedsChange(input.NeedsAdd, input.NeedsRemove)
	if err != nil {
		return issueWriteResult{}, err
	}
	var advances []string
	if input.Advances != nil {
		var err error
		advances, err = normalizeIssueAdvances(*input.Advances)
		if err != nil {
			return issueWriteResult{}, err
		}
	}
	if input.Title != nil {
		// Stored with line feeds alone (pmdoc.LineFeeds), as every text a write stores is, and as
		// a create stores the title.
		*input.Title = strings.TrimSpace(pmdoc.LineFeeds(*input.Title))
		if *input.Title == "" {
			return issueWriteResult{}, errorf(apicode.InvalidIssue, "title must not be blank")
		}
		if length := text.Units16(*input.Title); length > contracts.IssueTitleMax {
			return issueWriteResult{}, capExceededError("title", length, contracts.IssueTitleMax)
		}
	}
	status := ""
	if input.Status != nil {
		status = strings.TrimSpace(*input.Status)
		if status == "" {
			return issueWriteResult{}, errorf(apicode.InvalidIssue, "status must not be blank")
		}
		if !model.IsIssueStatus(status) {
			return issueWriteResult{}, errorf(apicode.InvalidStatus, "status is not in the Legion lifecycle")
		}
	}
	if input.RefuseOpenForeignChildren && status != "retro" && status != "done" {
		return issueWriteResult{}, errorf(apicode.InvalidIssue, "refuse_open_foreign_children goes only with status retro or done")
	}
	if input.Route != nil && *input.Route != "" {
		if _, err := model.ParseRoute(*input.Route); err != nil {
			return issueWriteResult{}, errorf(apicode.RouteInvalid, "invalid route")
		}
	}
	var labels, labelsAdd []string
	if input.Labels != nil && input.LabelsAdd != nil {
		return issueWriteResult{}, errorf(apicode.LabelsInput, "labels and labels_add cannot both be set")
	}
	if input.Labels != nil {
		own := ""
		if slices.ContainsFunc(*input.Labels, func(value string) bool {
			return strings.HasPrefix(strings.ToLower(strings.TrimSpace(value)), repoLabelPrefix)
		}) {
			var err error
			if own, err = heldOwnRepoLabel(ctx, s.deps.Store.Pool, call.key); err != nil {
				return issueWriteResult{}, err
			}
		}
		if labels, err = normalizeLabels(*input.Labels, replacementLabelLimit(own)); err != nil {
			return issueWriteResult{}, err
		}
	}
	if input.LabelsAdd != nil {
		var err error
		labelsAdd, err = normalizeIssueLabels(*input.LabelsAdd)
		if err != nil {
			return issueWriteResult{}, err
		}
	}
	priority, priorityProvided, err := parseIssuePriority(input.Priority)
	if err != nil {
		return issueWriteResult{}, err
	}
	assignee, assigneeProvided, err := s.parseIssueAssignee(ctx, input.Assignee)
	if err != nil {
		return issueWriteResult{}, err
	}
	parent, parentProvided, err := parseIssueParent(input.Parent)
	if err != nil {
		return issueWriteResult{}, err
	}
	components, componentsProvided, err := parseIssueComponents(input.Components)
	if err != nil {
		return issueWriteResult{}, err
	}
	repo, repoProvided, err := parseIssueRepo(input.Repo, "repo", apicode.InvalidIssue)
	if err != nil {
		return issueWriteResult{}, err
	}
	dueDate, dueDateProvided, err := parseIssueDueDate(input.DueDate)
	if err != nil {
		return issueWriteResult{}, err
	}
	// Each link's kind, free text, is stored with line feeds alone (pmdoc.LineFeeds), as every
	// free text a write stores is.
	if input.ExternalLinks != nil {
		for i := range *input.ExternalLinks {
			link := &(*input.ExternalLinks)[i]
			link.Kind = pmdoc.LineFeeds(link.Kind)
		}
	}

	key := call.key
	parentKey := ""
	if parent != nil {
		parentKey = *parent
	}
	// The keys the write links the issue to: the selected replacement list's whole list, or the
	// keys needs_add names, never both. A key needs_remove names is none of them: dropping a link
	// takes no lock of the key's project and no check of the caller's view of it.
	targets := waits
	if input.NeedsAdd != nil {
		targets = needsAddWaits(blockerAdds)
	}
	// A credential that names one project is asked about the parent and each target where their
	// project is read, since this route's own address names neither (project_scope.go): a parent
	// or a target that no issue holds, or of a private project that the credential does not name,
	// gets the 400 of a key that does not exist. They are read first here, with no lock
	// held and before a close settles the issue's documents or the transaction begins, so a write
	// the credential may not make settles nothing, and a key that does not exist and a private
	// key are refused at the same step whatever else the body holds. The read takes the
	// credential's own project as the issue's, which is not read yet: that project only decides
	// which keys the answer calls foreign, and this call does not use the answer. The lock step
	// asks again before any lock, against the issue's project, and writeBlockedBy,
	// writeNeedsChange or validateIssueParent under them. A status change asks the same about
	// each issue a step of it writes, before its first step (planStatusChangeUnderLocks).
	callerProject := call.writer.callerProject
	if (callerProject != "" || viewerHidesRows(ctx)) && (parentKey != "" || len(targets.targets) > 0) {
		if _, err := foreignDependencyTargets(ctx, s.deps.Store.Pool, callerProject, callerProject, targets, parentKey); err != nil {
			return issueWriteResult{}, err
		}
	}
	// Whether the write closes the issue (closing) waits for the issue's owner lock; whether it
	// asks to is known now.
	closes := input.Status != nil && status == "done"
	// The two fields of the write that its p0 checks judge (p0_scope.go): the issue's own priority
	// and its parent.
	p0 := p0Write{priority: priority, namesPriority: priorityProvided, parent: parent, namesParent: parentProvided}
	// A close that makes the issue's own priority 0, or that clears it or moves the issue so that
	// the issue or an issue under it takes P0 from above, from a credential without p0, is refused
	// here, on a read of the issue's priorities, before the settlement below writes the issue's
	// document versions and asks; the checks under the owner lock decide each close this read lets
	// through (refuseP0BeforeSettlement). A close that moves the issue between equal neighbours while
	// an earlier release serves is refused before them too (probeEqualMove).
	if closes {
		if err := s.probeEqualMove(ctx, call); err != nil {
			return issueWriteResult{}, err
		}
		if err := s.refuseP0BeforeSettlement(ctx, call.writer, key, p0); err != nil {
			return issueWriteResult{}, err
		}
		var replacement *[]string
		if input.Labels != nil {
			replacement = &labels
		}
		if err := s.refuseUnauthorizedCloseBeforeSettlement(ctx, call, parentProvided, parent, replacement, labelsAdd); err != nil {
			return issueWriteResult{}, err
		}
		// Before the transaction, which settlement's own would queue behind on the issue's owner
		// lock.
		s.settleIssueBeforeClose(call.outliving, key)
	}
	// Use a fresh snapshot per statement. In particular, a controller check at the start
	// of the write phase must see any change since the read phase.
	pool, err := s.readyPool()
	if err != nil {
		return issueWriteResult{}, err
	}
	// A write that asks for the open-child check of an acceptance is a dependency write too: the
	// check and the status it guards run under the deployment dependency lock that every create
	// with a parent and every reparent takes, so no child is filed between the two. So is the close
	// of an issue of a project the parent-status rule holds in, for the same reason: the rule's
	// check of the issues below it (parentStatusConflictOf) and the close run under that lock, and
	// the writes that can put an open issue below it - a create with a parent and a move - take it
	// first too, so one of them runs after the other and reads what it committed; the hold reads
	// the issue's project to decide it (patchHold). So is a write of the issue's own priority, a
	// clear included: the priority an issue resolves to is read from the priorities and the
	// parents above it (refs.IssuePriorityTerms), so the p0 check of a move or a clear below, and
	// what each issue under the written one resolves to after the write, hold only while no other
	// write of a priority or a parent runs beside this one. Every such write takes this one lock
	// first, before any owner lock, so two of them run one after the other: a create under a
	// parent (createIssue), and each step of a status change that unlinks a child, which comes
	// through here with a parent of null. Blocker deltas take the same locks so each merges into
	// the links the preceding write committed.
	dependencyWrite := waitsProvided || changesBlockers || parentProvided || priorityProvided || input.RefuseOpenForeignChildren
	// The write's first locks are held before its transaction begins (patchHold), so it waits for
	// none of them inside. A parent that moved between the read of it and its hold is read and held
	// again, as lockPatchOwnersAndParent reads it again inside a transaction that waited for it, at
	// most parentLockAttempts times in all; any other read of the hold that moved meanwhile is read
	// and held again, at most dependencyHoldAttempts times. Under the test hooks the hold's waits
	// carry the invocation's name (store.TestHookName), as its transaction does below.
	holdCtx, name := ctx, ""
	if s.deps.TestHooksEnabled {
		name = store.TestHookName(IssuePatchApplicationName, s.deps.TestBootID)
		holdCtx = store.WithHoldApplicationName(ctx, name)
	}
	var tx pgx.Tx
	var hold patchHolding
	for parentMoves, moves := 0, 0; ; {
		if hold, err = s.patchHold(ctx, pool, call, targets, parentKey, p0, dependencyWrite); err != nil {
			return issueWriteResult{}, err
		}
		tx, err = pool.BeginHolding(holdCtx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, hold.steps...)
		if err == nil {
			break
		}
		hold.reserved.Release()
		switch {
		case errors.Is(err, errPatchParentMoved):
			if parentMoves++; parentMoves == parentLockAttempts {
				return issueWriteResult{}, parentContended(key)
			}
		case errors.Is(err, store.ErrHoldStale):
			if moves++; moves == dependencyHoldAttempts {
				return issueWriteResult{}, fmt.Errorf("begin transaction: %w", err)
			}
		default:
			return issueWriteResult{}, fmt.Errorf("begin transaction: %w", err)
		}
	}
	defer hold.reserved.Release()
	defer tx.Rollback(ctx)
	if name != "" {
		if _, err := tx.Exec(ctx, `select set_config('application_name', $1, true)`, name); err != nil {
			return issueWriteResult{}, fmt.Errorf("name the transaction: %w", err)
		}
	}
	// A close withdraws the issue's open asks and a reopen restores them, writing their blocks
	// into the issue's documents, which reach their rooms through the ledger's commit. That
	// document work runs before the patch's first write, holding no transaction id; its
	// writes, the asks' and every event this patch appends are queued on the ledger and run, in the
	// order made, after the patch's own row writes, which stay off the ledger because their results
	// steer it (a component or blocker refusal, a URL another issue took after the read phase read
	// the links' owners) or the issue it reads back before the commit holds them (its external
	// links, one batch of their own: writeExternalLinks). The documents' writer slots and rooms
	// are the hold's (patchHold), which their operations find on the context.
	documentCtx, ledger := s.deps.Docs.Join(hold.reserved.Context(ctx), tx)
	defer ledger.Discard()
	rankPlan, err := planBoardMove(ctx, tx, call) // before any lock
	if err != nil {
		return issueWriteResult{}, err
	}

	// The parent-status rule's close and reopen read the issue's project here again, as the hold
	// read it (patchHold): no route moves an issue between projects.
	ruleStatus := input.Status != nil && s.deps.ParentStatusRule.On()
	var checkStatusRights bool
	// The lock step below reads each target's and the parent's project again, and asks
	// access.CredentialCovers about each of another project before any lock is taken
	// (lockIssueDependencyWrite).
	var project string
	if dependencyWrite || ruleStatus || input.Rank != nil {
		if err := tx.QueryRow(ctx, `select project_key from issues where key = $1`, key).Scan(&project); err != nil {
			return issueWriteResult{}, err
		}
		checkStatusRights = ruleStatus && s.deps.ParentStatusRule.holds(project)
		dependencyWrite = dependencyWrite || (closes && checkStatusRights)
		if dependencyWrite {
			if err := lockIssueDependencyWrite(ctx, tx, project, callerProject, targets, parentKey, hold.dependencies); err != nil {
				return issueWriteResult{}, err
			}
		}
		// A move between equal neighbours takes no rank lock here: it tries its rank keys only
		// after the owner locks below (boardrank.TryRankKeys). An ordinary move's rank lock is
		// granted at once from the hold, which takes it only where the plan it read was ordinary
		// (patchHold): a move whose plan turned ordinary since plans again rather than wait for the
		// lock here.
		if input.Rank != nil && !rankPlan.Equal {
			if !hold.rankKey {
				return issueWriteResult{}, boardrank.ErrPlanChanged
			}
			if err := boardrank.Lock(ctx, tx, project); err != nil {
				return issueWriteResult{}, err
			}
		}
	}

	// An outage close takes its project owner lock after the dependency lock, as a create does.
	if call.outageEnd != nil {
		replayed, err := call.outageEnd.prepare(ctx, tx, key)
		if err != nil {
			return issueWriteResult{}, err
		}
		if replayed {
			if err := tx.Commit(ctx); err != nil {
				return issueWriteResult{}, err
			}
			return issueWriteResult{}, nil
		}
	}

	// The issues under this one that take their priority from it (refs.IssueInheritingDescendantRows):
	// a write of its own priority or of its parent that moves what it passes down to them moves the
	// priority each of them resolves to, or the issue it comes from, and appends an issue.updated
	// on each of them (queueInheritedPriorityEvents). What the write does to what the issue passes
	// down (move) is read once, here, under the dependency lock taken above and before any owner
	// lock: every move, every create under a parent and every priority write takes that lock first,
	// so what the issue passes down and the set the write reads stand until it commits. That one
	// read decides which issues under it the write reads and locks, the changed of the
	// issue.updated it appends on each of them, and the p0 check of its move or clear below
	// (readPriorityMove). The owner lock of each of them joins the one lock call below, so the
	// transaction holds the owner of every event it appends before its first append. A write that
	// moves nothing the issue passes down reads and locks none of them, so a writer busy on an
	// issue under it does not hold it up, and a write that names neither field reads no move.
	var move priorityMove
	var inheriting []refs.IssueDescendant
	if priorityProvided || parentProvided {
		if move, err = readPriorityMove(ctx, tx, key, p0); err != nil {
			return issueWriteResult{}, err
		}
		if len(move.changed) > 0 {
			if inheriting, err = refs.IssueInheritingDescendantRows(ctx, tx, key); err != nil {
				return issueWriteResult{}, err
			}
		}
	}

	// A PATCH takes the owner lock of every issue it names in one lock order before it reads any
	// of them: the issue, its current parent when a status change or a reparent appends to it, the
	// proposed parent, the rank neighbours and the issues under it that take their priority from
	// it (lockPatchOwners, lockPatchOwnersAndParent), and, for a reopen while R24 holds in some
	// project, every issue above it, whose closed ones of such a project
	// the reopen moves (reopenAbove) and appends an event on. It never holds one of those locks
	// while waiting for another that a second write holds. Validation, the dependency walk and the
	// rank reads below are plain reads of issues whose locks it holds, and a move's check of the
	// issues above its new parent is a plain read under the dependency lock taken above.
	named := make([]string, 0, 3+len(inheriting))
	if parent != nil {
		named = append(named, *parent)
		if checkStatusRights {
			// The dependency lock holds the proposed parent's chain still while we collect the
			// owner locks that keep the labels and role holders of its part in this project in place.
			var ancestors []string
			if err := tx.QueryRow(ctx, `select `+sameProjectAncestorsTerm("$1", "$2"), *parent, project).Scan(&ancestors); err != nil {
				return issueWriteResult{}, err
			}
			named = append(named, ancestors...)
		}
	}
	if input.Rank != nil {
		if input.Rank.After != nil {
			named = append(named, *input.Rank.After)
		}
		if input.Rank.Before != nil {
			named = append(named, *input.Rank.Before)
		}
		named = append(named, rankPlan.Owners...)
	}
	// A fenced step of a status change locks the issue the call names beside its own, in the same
	// one lock order, and decides the fence first, before every other answer of the step.
	step := call.step
	if step != nil && step.fence != nil {
		named = append(named, step.named)
	}
	for _, below := range inheriting {
		named = append(named, below.Key)
	}
	// A listed child's status depends on its chain in its own project even when the child is open.
	// A reopen can also change the chain in a project that does not itself hold the rule.
	var chain []string
	if input.Status != nil || parentProvided {
		chain, err = lockPatchOwnersAndParent(ctx, tx, key, ruleStatus && !closes, checkStatusRights, named...)
	} else {
		err = lockPatchOwners(ctx, tx, key, named...)
	}
	if err != nil {
		return issueWriteResult{}, err
	}
	if rankPlan.Equal {
		if err := boardrank.TryRankKeys(ctx, tx, rankPlan.RankProjects); err != nil {
			return issueWriteResult{}, err
		}
	}
	if step != nil && step.fence != nil {
		if err := step.fence.refuseForeignEvents(ctx, tx, step.named); err != nil {
			return issueWriteResult{}, err
		}
	}
	before, err := s.loadIssue(ctx, tx, key)
	if err != nil {
		return issueWriteResult{}, err
	}
	if s.afterIssueLoad != nil {
		s.afterIssueLoad(ctx, key)
	}
	// Check explicit P0 first against the issue's own priority, then moves and clears
	// against the effective priority held still by the dependency lock. These are the
	// first refusals that read the issue. Recheck a controller grant in the write phase.
	p0Decision, err := decidePatchP0(ctx, tx, call.writer, before.Project, key, p0, before.Priority, move)
	if err != nil {
		return issueWriteResult{}, err
	}
	if input.ExpectedSeq != nil && *input.ExpectedSeq != int64(before.LastSeq) {
		if call.step == nil {
			return issueWriteResult{}, errorf(apicode.IssueChanged, "the issue changed since the sequence you read")
		}
		return issueWriteResult{}, errIssueChanged()
	}
	// A step of a status change decides here, from the issue as it reads it under its own lock,
	// whether it writes at all. A step that leaves the issue as it stands rolls back.
	if step != nil && step.leaves != nil {
		leaves, err := step.leaves(ctx, tx, before)
		if err != nil {
			return issueWriteResult{}, err
		}
		if leaves {
			return issueWriteResult{issue: before, previousLastSeq: before.LastSeq}, nil
		}
	}
	// A fenced step, or a step of a keyed call, that holds the owner lock of the issue the call
	// names reads back, in its write phase, every event it appends there after the last_seq it
	// reads here: the named issue's own step, a fenced step, and the step of a direct child, whose
	// parent lockPatchOwnersAndParent locked. The read is a plain one, before the first write. A
	// step of an unfenced call with no request key reads none, since nothing reads those events.
	namedLastSeq, holdsNamed := 0, false
	if step != nil {
		switch {
		case step.fence == nil && step.claim == nil:
		case step.named == key:
			namedLastSeq, holdsNamed = before.LastSeq, true
		case step.fence != nil || (before.Parent != nil && *before.Parent == step.named):
			if err := tx.QueryRow(ctx, `select last_seq from issues where key = $1`, step.named).Scan(&namedLastSeq); err != nil {
				return issueWriteResult{}, err
			}
			holdsNamed = true
		}
	}
	// The call's comment is worded from the issue as the write reads it under its owner lock, and
	// so is what a step of an option changes.
	var commentBody string
	if call.comment != nil {
		commentBody = call.comment.words(before)
	}
	var moved *statusChangeMove
	if step != nil && step.moved != nil {
		move := step.moved(before)
		moved = &move
	}
	if parentProvided && parent != nil {
		if err := validateIssueParent(ctx, tx, key, callerProject, *parent); err != nil {
			return issueWriteResult{}, err
		}
	}
	closing := closes && before.ClosedAt == nil
	reopening := input.Status != nil && !closes && before.ClosedAt != nil
	var reopen patchReopenDecision
	if before.ClosedAt != nil {
		fields := fieldsOnClosedIssue(call, before, componentsProvided,
			priorityProvided || assigneeProvided || parentProvided || waitsProvided || changesBlockers || repoProvided || dueDateProvided)
		if !fields.permits(reopening) {
			return issueWriteResult{}, errorf(apicode.IssueClosed, "issue is closed")
		}
		if reopening {
			reopen, err = s.deps.ParentStatusRule.decidePatchReopen(ctx, tx, call, before, chain, fields)
			if err != nil {
				return issueWriteResult{}, err
			}
			// The daemon's undo of its own acceptance close that a person's later close of an
			// ancestor supersedes writes nothing: it answers the issue as it stands.
			if reopen == reopenUndoKept {
				return issueWriteResult{issue: before, previousLastSeq: before.LastSeq}, nil
			}
		}
	}
	// needs_add and needs_remove merge into the links the issue holds as this write read them
	// (before), under the dependency locks and its owner lock. Every write of an issue's links
	// holds both, so the merge starts from the links the last such write committed, never from a
	// read made before the locks.
	var needsChange *issueNeedsChange
	if changesBlockers {
		change, err := mergeNeeds(before.BlockedBy, blockerAdds, blockerRemoves)
		if err != nil {
			return issueWriteResult{}, err
		}
		needsChange = &change
	}
	// labels_add merges into the labels the issue holds under its owner lock. The labels the write
	// leaves feed the row's update and the advice read below; a merge past the cap is refused where
	// the row's columns are set, below, so the refusals keep their order.
	var labelsMerged error
	if input.LabelsAdd != nil {
		labels, labelsMerged = mergeIssueLabels(before.Labels, labelsAdd, ownRepoLabel(before.Labels, before.ExternalLinks))
	}
	if input.Labels != nil {
		labels, err = normalizeLabels(*input.Labels, replacementLabelLimit(ownRepoLabel(before.Labels, before.ExternalLinks)))
		if err != nil {
			return issueWriteResult{}, err
		}
	}
	afterParent := before.Parent
	if parentProvided {
		afterParent = parent
	}
	statusChanged := input.Status != nil && before.Status != status
	parentChanged := parentProvided && !stringPointersEqual(before.Parent, afterParent)
	var labelsAfter *[]string
	if input.Labels != nil || (input.LabelsAdd != nil && labelsMerged == nil) {
		labelsAfter = &labels
	}
	var statusAfter *string
	if input.Status != nil {
		statusAfter = &status
	}
	plan := issueWritePlanOfPatch(before, statusAfter, parentProvided, parent)
	statusAuthority, err := s.authorizeChildStatus(ctx, tx, call.writer, plan.steps[0], labelsAfter, true)
	if err != nil {
		return issueWriteResult{}, err
	}
	if reopen == reopenAsController && s.deps.ParentStatusRule.holds(before.Project) {
		// decidePatchReopen matched the status binding, and reopen.recheck holds it until commit.
		statusAuthority.controller = true
	}
	var labelController bool
	if input.Labels != nil {
		labelController, err = checkLegionLabelRemoval(ctx, tx, call.writer, before.Key, before.Project, before.Labels, labels, statusAuthority.controller)
		if err != nil {
			return issueWriteResult{}, err
		}
	}
	if s.deps.ParentStatusRule.On() {
		conflict, err := parentStatusConflictOf(ctx, tx, plan, s.deps.ParentStatusRule.holds, callerProject)
		if err != nil {
			return issueWriteResult{}, err
		}
		if conflict != nil {
			return issueWriteResult{}, conflict
		}
	}
	if input.RefuseOpenForeignChildren {
		// An open child of another project refuses the acceptance with 409 FOREIGN_CHILD_OPEN,
		// which writeHandlerError answers with the children it names that the caller sees.
		if err := refuseOpenForeignChildren(ctx, tx, key, before.Project, callerProject); err != nil {
			return issueWriteResult{}, err
		}
	}
	// The `advances` revision rule is decided here, beside the other refusals of this handler
	// and before the first row is written: a refused write leaves the issue exactly as it was.
	// The held set and the revision are the issue as this write read it under its owner lock,
	// which every writer of the issue's own relations takes (an issue create and an issue patch:
	// writeIssueAdvances), so two writes of one issue decide the rule one after the other rather
	// than together. Its read is a plain one, so the rule holds no transaction id.
	var heldAdvances []string
	if input.Advances != nil {
		heldAdvances = ownAdvances(before.Advances)
		if err := refuseAdvancesRevision(heldAdvances, before.AdvancesRevision, input.AdvancesRevision, advances); err != nil {
			return issueWriteResult{}, err
		}
	}
	// The default assignee of the issue's project, for an assignee move that leaves one side
	// holding nobody: a question with no explicit recipient on an unassigned issue reaches its
	// project's default, the chain's last step (askedOfPersonExpression), so that side names the default
	// rather than nobody (movedAssignees below). Without it, an issue nobody held gaining an
	// assignee would name only the new one, and the default's open Inbox would keep a row the
	// server no longer gives them. It is read here, under the issue's owner lock and before the
	// patch's first write, so it holds no transaction id; a patch that names no assignee, or one
	// whose both sides name a person or both nobody, reads no project.
	var projectDefault string
	if assigneeProvided && (before.Assignee == nil) != (assignee == nil) {
		if err := tx.QueryRow(ctx, `select default_assignee from projects where key = $1`, before.Project).Scan(&projectDefault); err != nil {
			return issueWriteResult{}, err
		}
	}
	// Closing an issue releases whatever claim it held: the work is finished, so nobody is
	// on it. No other status move touches the claim — a claim is an explicit act
	// (issue_claim.go), and the status is also how humans track work.
	// previousClaim is set only when this write closes the issue, so it alone says both that a
	// claim is being released and whose it was.
	var previousClaim *model.IssueClaim
	if closing {
		previousClaim = before.Claim
	}
	// Every provided column lands in one UPDATE, updated_at with it; a components-only PATCH
	// still touches updated_at. The row write runs before the components write so a component
	// validation error surfaces after it, and the transaction rolls both back. updated_at is the
	// statement's own moment (issueUpdatedNow), never the transaction's start: the locks above may
	// have waited while another write committed a later stamp on this issue.
	var sets []string
	args := []any{key}
	set := func(column string, value any) {
		args = append(args, value)
		sets = append(sets, column+" = $"+strconv.Itoa(len(args)))
	}
	if input.Title != nil {
		set("title", *input.Title)
	}
	writeStatus := input.Status != nil
	if checkStatusRights && status == "todo" && !statusChanged && before.Parent != nil && call.writeID == "" {
		// A replay is not another start request. A marked write still owes its receipt event.
		managed, err := legionManagedStatus(ctx, tx, key)
		if err != nil {
			return issueWriteResult{}, err
		}
		writeStatus = !managed
	}
	if writeStatus {
		args = append(args, status)
		placeholder := "$" + strconv.Itoa(len(args))
		sets = append(sets, "status = "+placeholder, "closed_at = case when "+placeholder+" = 'done' then now() else null end")
	}
	// The move's placement is read here, under every lock it took (boardrank.Allocate), and only
	// read: a move between equal neighbours writes its run's new ranks in the write phase below.
	var rankPlaced boardrank.Placed
	if input.Rank != nil {
		if rankPlaced, err = boardrank.Allocate(ctx, tx, call.rankVisibility, rankPlan); err != nil {
			return issueWriteResult{}, err
		}
		set("rank", rankPlaced.Rank)
	}
	if priorityProvided {
		set("priority", priority)
	}
	if assigneeProvided {
		set("assignee", assignee)
	}
	if parentProvided {
		var parentValue any
		if parent != nil {
			parentValue = *parent
		}
		set("parent_key", parentValue)
	}
	if input.LabelsAdd != nil {
		if labelsMerged != nil {
			return issueWriteResult{}, labelsMerged
		}
		set("labels", labels)
	}
	if input.Labels != nil {
		set("labels", labels)
	}
	if input.Route != nil {
		var route any
		if *input.Route != "" {
			route = *input.Route
		}
		set("route", route)
	}
	if repoProvided {
		set("repo", repo)
	}
	if dueDateProvided {
		set("due_date", dueDate)
	}
	// A needs_add or needs_remove that changes no link writes nothing, so a write of it alone
	// appends no event.
	linksMoved := needsChange != nil && needsChange.moved()
	changed := len(sets) > 0 || componentsProvided || waitsProvided || linksMoved || input.Advances != nil
	// The close's and the reopen's document work (prepareWithdrawal, prepareRestoration): it reads
	// the asks, which none of the patch's row writes below touches, and queues its writes. It runs
	// before the advice so the advice knows which asks the patch withdraws or restores; its writes
	// are queued, not made, so the advice's queries still hold no transaction id. The close plans
	// each ask's withdrawal here too, reading each ask's row and node before the issue's update
	// below gives the transaction its id, and queues it after that update (recordWithdrawnAsksTx).
	// The reopen's second half runs here too (recordRestoredAsksTx): its follow of the versions a
	// settlement wrote while the issue was closed reads and renders those versions, document work
	// that must not run once the issue's update below has given the transaction its id, and it
	// plans the restored asks' parts before the follow plans the parts of the request it moves.
	// Its writes and events queue after the document writes and before everything the patch
	// queues below, which is where its writes run in the write phase.
	var closingAsks withdrawal
	var restore restoration
	var restoredEvents []*model.Event
	switch {
	case closing:
		closingAsks, err = s.prepareWithdrawal(documentCtx, tx, key, actor)
	case reopening:
		// A withdrawn approval request whose text breaks the form of The Spec stays resolved,
		// with the findings as its reason (prepareRestoration), and the reopen still answers 200.
		if restore, err = s.prepareRestoration(documentCtx, tx, key, actor); err == nil {
			restoredEvents, err = s.recordRestoredAsksTx(documentCtx, ledger, key, restore, actor)
		}
	}
	if err != nil {
		return issueWriteResult{}, err
	}
	// A reopen while R24 holds in some project moves each closed issue of such a project above
	// the issue to in_progress in this transaction (reopenAbove), the lock step having locked them
	// all. Their asks' restoration runs here, beside the issue's own, before the first write.
	var above reopenAbove
	if reopening && s.deps.ParentStatusRule.On() {
		if above, err = s.planReopenAbove(documentCtx, tx, ledger, s.deps.ParentStatusRule, key, chain); err != nil {
			return issueWriteResult{}, err
		}
		restoredEvents = append(restoredEvents, above.restoredEvents()...)
	}
	// The advice is read here, before the patch's first write, so its queries hold no transaction
	// id, and it is read for the issue as the patch leaves it: its status, its labels
	// and its parent (writeAdviceBefore), and the open asks the close withdraws or the reopen
	// restores, whose rows the patch writes afterwards (adviceAsks). Nothing else the patch writes
	// changes what it reads.
	afterRow := adviceIssueRow{project: before.Project, parent: afterParent, labels: before.Labels}
	afterStatus := before.Status
	if input.Status != nil {
		afterStatus = status
	}
	if labelsAfter != nil {
		afterRow.labels = *labelsAfter
	}
	advice := s.writeAdviceBefore(ctx, tx, call.adviceRoute, key, actor, afterStatus, afterRow, adviceAsks{
		excluded: scopedAskIDs(closingAsks.asks),
		opened:   scopedAskIDs(restore.restored),
	})
	// The external links' owners are read here, before the first write, in one statement: a URL
	// that is no absolute HTTP(S) URL, one another issue holds, or one the request names twice is
	// refused before the transaction takes its id, and the write phase rewrites the links in one
	// round trip (writeExternalLinks) rather than a read and an insert per link after its first
	// write gave it the id.
	if input.ExternalLinks != nil {
		if err := refuseTakenExternalLinks(ctx, tx, key, *input.ExternalLinks); err != nil {
			return issueWriteResult{}, err
		}
	}
	// The write phase: the statements from here on run back to back.
	p0Role, err := recheckPatchP0(ctx, tx, p0Decision, before.Project, key, actor.ID, p0, move)
	if err != nil {
		return issueWriteResult{}, err
	}
	if err := reopen.recheck(ctx, tx, call.writer, before.Project); err != nil {
		return issueWriteResult{}, err
	}
	if reopen != reopenAsController && (statusAuthority.controller || labelController) {
		matched, err := lockProjectStatusControllerMatch(ctx, tx, call.writer, before.Project)
		if err != nil {
			return issueWriteResult{}, err
		}
		switch {
		case matched:
		case labelController:
			return issueWriteResult{}, legionLabelRefusal(key)
		case statusAuthority.controllerGranted:
			return issueWriteResult{}, statusWriteRefusal(fmt.Sprintf("%s stays %s: the writer no longer holds the project's controller role.", key, before.Status))
		default:
			// The binding moved after it named the writer, and the write needed no controller.
			statusAuthority.controller = false
		}
	}
	// A move between equal neighbours writes its run's new ranks first, with the issue's own update
	// after them: the transaction takes its id here, in the write phase, and holds none through the
	// document work, the advice and the link read above.
	if err := boardrank.WriteRun(ctx, tx, rankPlaced.Rewritten); err != nil {
		return issueWriteResult{}, err
	}
	if changed {
		sets = append(sets, "updated_at = "+issueUpdatedNow)
		if _, err := tx.Exec(ctx, `update issues set `+strings.Join(sets, ", ")+` where key = $1`, args...); err != nil {
			return issueWriteResult{}, err
		}
	}
	if err := writeReopenedAbove(ctx, tx, above); err != nil {
		return issueWriteResult{}, err
	}
	if previousClaim != nil {
		// Closing releases the claim through the one writer of those columns.
		if err := writeIssueClaim(ctx, tx, key, nil); err != nil {
			return issueWriteResult{}, err
		}
	}
	if componentsProvided {
		if err := writeIssueComponents(ctx, tx, key, before.Project, *components); err != nil {
			return issueWriteResult{}, err
		}
	}
	if waitsProvided {
		if err := writeBlockedBy(ctx, tx, key, before.Project, callerProject, waits); err != nil {
			return issueWriteResult{}, err
		}
	}
	if needsChange != nil {
		if err := writeNeedsChange(ctx, tx, key, before.Project, callerProject, blockerAdds, *needsChange); err != nil {
			return issueWriteResult{}, err
		}
	}
	if input.Advances != nil {
		if err := writeIssueAdvances(ctx, tx, key, heldAdvances, advances, actor, s.clock().Now().UTC()); err != nil {
			return issueWriteResult{}, err
		}
	}
	if parentProvided && parent != nil {
		if err := assertParentLeavesNoDependencyCycle(ctx, tx, key, *parent); err != nil {
			return issueWriteResult{}, err
		}
	}

	if input.ExternalLinks != nil {
		if err := writeExternalLinks(ctx, tx, key, *input.ExternalLinks); err != nil {
			return issueWriteResult{}, err
		}
		changed = true
	}
	if call.gates != nil {
		// The issue's row is held already (lock above), which is the row design_gates' key
		// shares, so the set is written against the issue this patch read.
		if _, _, err := writeDesignGates(ctx, tx, key, call.gates, designGatePublication{by: actor}); err != nil {
			return issueWriteResult{}, err
		}
	}
	if !changed {
		if call.outageEnd != nil {
			if err := ledger.AfterWrites(func(b *store.WriteBatch) error {
				return call.outageEnd.queue(ctx, b)
			}); err != nil {
				return issueWriteResult{}, err
			}
		}
		// Nothing was written, so the row the advice read is the stored one.
		if err := ledger.Commit(ctx); err != nil {
			return issueWriteResult{}, err
		}
		return issueWriteResult{issue: before, advice: advice, previousLastSeq: before.LastSeq, needsChange: needsChange}, nil
	}
	// Every owner this transaction appends to must be in one LockOwners call before the
	// first append: the issue itself, the status-change parent, both ends of a reparent, and each
	// issue under it that takes its priority from it, which the write appends to where it moves what
	// the issue passes down. lockPatchOwners and lockPatchOwnersAndParent already hold each of those
	// owner locks, so LockOwners returns at once.
	owners := []model.Event{issueOwner(key).event("", actor, nil)}
	ownerKeys := map[string]bool{key: true}
	addOwner := func(parentKey *string) {
		if parentKey == nil || ownerKeys[*parentKey] {
			return
		}
		ownerKeys[*parentKey] = true
		owners = append(owners, issueOwner(*parentKey).event("", actor, nil))
	}
	if statusChanged {
		addOwner(afterParent)
	}
	if parentChanged {
		addOwner(before.Parent)
		addOwner(afterParent)
	}
	for _, below := range inheriting {
		addOwner(&below.Key)
	}
	for _, owner := range above.owners() {
		addOwner(owner)
	}
	if len(owners) > 1 {
		if err := s.deps.Events.LockOwners(ctx, tx, owners...); err != nil {
			return issueWriteResult{}, err
		}
	}
	// The asks' rows and events come before the status event, and their document writes, queued
	// above, before either. A reopen's are queued above already, with its follow's.
	var withdrawn []model.Ask
	appended := append([]*model.Event{}, restoredEvents...)
	if closing {
		if withdrawn, appended, err = s.recordWithdrawnAsksTx(ledger, key, closingAsks, actor); err != nil {
			return issueWriteResult{}, err
		}
	}
	// The row as the patch's inline writes left it. Its last_seq is the sequence of the event
	// stored before this transaction's: every event the write phase appends on the issue is still
	// queued, the asks' and the ones their document writes queued beside them alike, so the
	// response's last_seq and the status event's payload are filled in from what those appends
	// took (appendedIssueLastSeq, model.IssueEventPayload.WithOwnerLastSeq) rather than counted
	// here. A close's closed_at is its first stamp here, the start of its transaction: the stamp
	// queued before the status event below is the row's final one, which that event's insert and
	// the response take.
	after, err := s.loadIssue(ctx, tx, key)
	if err != nil {
		return issueWriteResult{}, err
	}
	eventType := "issue.updated"
	if statusChanged && after.Status == "done" {
		eventType = "issue.closed"
	}
	// What the write changed, the issue's ancestors, and, for a status or an assignee move, whose
	// Inbox rows it can move. A retitle keeps the issue's child_of and blocked_by edges but moves
	// the excerpt they show, so it names their targets; a blocked_by change moves the count of
	// each blocker it added or removed, so it names those.
	changedFields := issueChangedFields(before, after)
	payload, err := buildIssueWriteEventPayload(ctx, tx, before, after, changedFields)
	if err != nil {
		return issueWriteResult{}, err
	}
	payload.P0Role = p0Role
	payload.StatusRights = statusAuthority.marked
	if statusAuthority.controller {
		payload.StatusRole = "controller"
	}
	// The marked status write's UUID goes on this payload alone, which only the write's own issue
	// event below carries: every other event the write appends builds a payload of its own.
	payload.WriteID = call.writeID
	payload.AcceptancePreviousStatus = call.acceptancePreviousStatus(before, after, closing)
	// A person's pod's token holds the person scope, but its close is no person's close
	// (model.Credential.IsPerson).
	payload.ClosedByPerson = closing && call.writer.credential.IsPerson()
	// nil on a write that left the assignee alone, which is what names the status move's logins
	// and nobody else. A move names the person the issue's questions reached before it and the
	// person they reach after it: the assignee on each side, and the project's default, read
	// above, on a side where the issue holds nobody, as askedOfPersonExpression resolves it.
	var movedAssignees []string
	if slices.Contains(changedFields, "assignee") {
		reached := func(side *string) string {
			if side == nil {
				return projectDefault
			}
			return *side
		}
		movedAssignees = []string{reached(before.Assignee), reached(after.Assignee)}
	}
	// A close or a reopen names the logins with a row on the issue's open asks once the asks'
	// rows are written, and those are still queued here, so the event's own insert reads them and
	// unions in the people the assignee move moved (events.IssueLoginsOf). Any other move names
	// only those people, which this transaction already knows. The Replies list leaves out an
	// open ask on an open issue that waits on the reader (api/replies.go, myRepliesOwner), so
	// moving the assignee moves asks without an explicit recipient between the lists; an ask with
	// an explicit recipient waits on that person wherever its issue
	// goes, so the move leaves its row where it is.
	var logins *events.Logins
	if statusChanged || movedAssignees != nil {
		if statusChanged && slices.Contains(changedFields, "closed_at") {
			logins = events.IssueLoginsOf(key, movedLogins(nil, movedAssignees...)...)
		} else {
			payload.ThreadLogins = movedLogins(nil, movedAssignees...)
		}
	}
	// An issue's own field write made for a run (store.WithRun, which withinGoingRun puts on a
	// request naming its run) names the issue as changed by that run when it changed a field of
	// it (spec requirement r-interaction), as changedFields, which compares every field
	// this write core writes, says; a write that sent only values the issue already held appends
	// its event with nothing changed and names no change. Nothing else it writes reaches the
	// store but the comment a call leaves (queueIssueComment), which states its own node, so it
	// writes the issue's node as the create and the backfill write it
	// (graphstore.IssueNode), made by the issue's creator at its created_at, the two columns of the
	// issue's row the backfill reads them from (graphcensus/projects_backfill.go's objectKinds),
	// and names it changed now by its writer (graphstore.PlanChangedForRun, which plans nothing for
	// no run).
	// The node write is queued here, after every row and document write the patch queued above,
	// and what it states right after the issue's own event (graphstore.QueueCaused over
	// graphstore.LatestEvent), as the create's is.
	var issueNode graphstore.Uncaused
	if len(changedFields) > 0 {
		issueNode, err = graphstore.PlanChangedForRun(ctx, time.Now().UTC(), actor, func() (graphstore.Node, error) {
			// The backfill decodes created_by into a model.Actor, so a stored JSON null is the
			// zero actor there, and here.
			var creator model.Actor
			if before.CreatedBy != nil {
				creator = *before.CreatedBy
			}
			return graphstore.IssueNode(key, before.Project, creator, before.CreatedAt), nil
		})
		if err != nil {
			return issueWriteResult{}, err
		}
		if err := ledger.Queue(func(b *store.WriteBatch) error {
			graphstore.QueueNodes(b, issueNode)
			return nil
		}); err != nil {
			return issueWriteResult{}, err
		}
	}
	// A reparent that brings covered documents under a root of The Spec changes the order of the
	// root's list of terms (spec_terms.go, approvedSpecTexts), which reads the move from this event.
	// It takes the lock of the list it joins before its event, whose id then orders the arrival
	// among the list's approvals.
	if parentChanged {
		if err := s.deps.SpecForm.lockSpecTermsOfMove(ctx, tx, before.Parent, after.Parent); err != nil {
			return issueWriteResult{}, err
		}
	}
	if closing {
		// The close stamps closed_at again, at the moment the statement runs (clock_timestamp()),
		// over the start of the transaction (now()) that the update above wrote. The document
		// append gate takes a browser's update the room observed no later than closeMargin after
		// closed_at as one made while the issue was open (docs.closeMargin). The asks' withdrawal
		// holds each document it writes locked until this commit, a flush to every process and the
		// waits on other writers included. A keystroke that waited on that lock reaches the gate
		// only after the commit, and was made while the issue was still open, however long the
		// withdrawal ran. So the stamp must come after every document write of the close, and it
		// does. The withdrawal queued its document writes in the read phase (prepareWithdrawal),
		// and the asks' rows and events after them (recordWithdrawnAsksTx). No statement after this
		// one writes a document: the events below, the call's comment, which has no anchor and
		// names no artifact (queueIssueComment), a step's read of its events, the statements that
		// Commit puts after the queue (the settlement credit's rows and the announcement of the
		// documents appended to, docs.Ledger.commitWrites), and a keyed step's recovery point after
		// the batch. They run in the moment between the stamp and the commit that closeMargin
		// covers.
		//
		// The stamp is queued right before the status event, whose insert takes closed_at from the
		// row (events.Broker.QueueAppend). So the stored issue.closed and its copy that is
		// published after the commit carry this stamp, which is the closed_at that a read at a past
		// time gives (asof's issuesShadow). So do the response, which the statement's own callback
		// reads as the batch runs, and a keyed step's entry, which its point stores once the batch
		// has run. The second write of closed_at fires migration 20261101181500's trigger again,
		// whose notification Postgres folds into the first (same channel, same payload, one
		// transaction).
		if err := ledger.Queue(func(b *store.WriteBatch) error {
			b.Queue("", `
				update issues set closed_at = clock_timestamp() where key = $1 and closed_at is not null returning closed_at
			`, key).QueryRow(func(row pgx.Row) error { return row.Scan(&after.ClosedAt) })
			return nil
		}); err != nil {
			return issueWriteResult{}, err
		}
	}
	event, err := s.queueIssueChangeEvent(ledger, eventType, actor, payload, logins)
	if err != nil {
		return issueWriteResult{}, err
	}
	// A marked status write records its UUID beside that event, right after the event's insert,
	// so a UUID an event already carries, on any issue, fails the write phase here and the
	// transaction appends nothing (queueWriteID).
	if call.writeID != "" {
		if err := queueWriteID(ledger, call.writeID, key); err != nil {
			return issueWriteResult{}, err
		}
	}
	if err := ledger.Queue(func(b *store.WriteBatch) error {
		graphstore.QueueCaused(b, issueNode, graphstore.LatestEvent)
		return nil
	}); err != nil {
		return issueWriteResult{}, err
	}
	appended = append(appended, event)
	if previousClaim != nil {
		released, err := s.queueEvent(ledger, claimEvent("issue.released", key, actor, after, previousClaim, "closed", payload.Ancestors))
		if err != nil {
			return issueWriteResult{}, err
		}
		appended = append(appended, released)
	}
	if statusChanged && after.Parent != nil {
		childEvent, err := s.queueChildStatusEvent(ledger, actor, before.Status, after)
		if err != nil {
			return issueWriteResult{}, err
		}
		appended = append(appended, childEvent)
	}
	// What the reopen's move of each closed issue above it writes beside the rows: an event of
	// each, a child.status on each one's parent, and a comment on each.
	movedAbove, aboveEvents, aboveComments, err := s.queueReopenAboveEvents(ctx, tx, ledger, above)
	if err != nil {
		return issueWriteResult{}, err
	}
	appended = append(appended, aboveEvents...)
	if parentChanged {
		if before.Parent != nil {
			removedEvent, err := s.queueEvent(ledger, issueOwner(*before.Parent).event(
				"child.removed", actor, map[string]any{"child_key": after.Key},
			))
			if err != nil {
				return issueWriteResult{}, err
			}
			appended = append(appended, removedEvent)
		}
		if after.Parent != nil {
			addedEvent, err := s.queueEvent(ledger, issueOwner(*after.Parent).event(
				"child.added", actor, map[string]any{"child_key": after.Key},
			))
			if err != nil {
				return issueWriteResult{}, err
			}
			appended = append(appended, addedEvent)
		}
	}
	// Where the write moved what the issue passes down to the issues under it that take their
	// priority from it, each of them now resolves to another priority or takes it from another
	// issue: one issue.updated on each, after the write's own events, naming the fields the move
	// read under the dependency lock moved. inheriting holds issues only where that move moved one.
	// A step of a status change that unlinks a child appends its own, in its own transaction.
	if len(inheriting) > 0 {
		inherited, err := s.queueInheritedPriorityEvents(ctx, tx, ledger, actor, key, payload.Ancestors, inheriting, move.changed)
		if err != nil {
			return issueWriteResult{}, err
		}
		appended = append(appended, inherited...)
	}
	if appended, err = s.appendRankRunEvents(ctx, tx, ledger, actor, key, rankPlaced.Rewritten, appended); err != nil {
		return issueWriteResult{}, err
	}
	if call.comment != nil {
		// The call's comment comes after the write's own events, on the issue's owner, which the
		// write's lock holds. Its body is the one the row holds, which the comment route's checks
		// leave (queueIssueComment).
		commented, stored, err := s.queueIssueComment(ctx, tx, ledger, key, call.comment.author, commentBody)
		if err != nil {
			return issueWriteResult{}, err
		}
		appended = append(appended, commented)
		commentBody = stored
	}
	// A step that holds the named issue's lock reads back the ids of the events on it after the
	// last_seq it read under that lock. The ids exist only once the write phase's batch has run,
	// so the statement derives them in its own SQL, after the step's last event insert. They hold
	// what document work appended there through the ledger's event sink too, which appended does
	// not. A step of a keyed call reads them with the statement that writes the call's recovery
	// point (queueStatusChangeStep), run right after the batch rather than on it
	// (docs.Ledger.AfterWrites), with the issue as this write answers it - its last_seq the one its
	// own events reached and a close's closed_at the stamp queued before its status event - which
	// are known only once the batch's callbacks have read them. A step that holds no lock of the
	// named issue adds no ids, and an unkeyed step writes no point.
	var namedEvents []int64
	if step != nil {
		switch {
		case step.claim != nil:
			var closedAsks []string
			if closing && key == step.named {
				closedAsks = askIDs(withdrawn)
			}
			if err := ledger.AfterWrites(func(b *store.WriteBatch) error {
				answered := after
				answered.LastSeq = appendedIssueLastSeq(key, appended)
				entries := []statusChangeEntry{answeredStatusChangeEntry(answered, before.LastSeq)}
				entries = movedAbove.appendEntries(ctx, entries, call.writer.callerProject, func(key string) int {
					return appendedIssueLastSeq(key, appended)
				})
				return queueStatusChangeStep(b, step, entries, moved, namedLastSeq, holdsNamed, closedAsks, &namedEvents)
			}); err != nil {
				return issueWriteResult{}, err
			}
		case holdsNamed:
			if err := ledger.Queue(func(b *store.WriteBatch) error {
				b.Queue("read back the events of the named issue", `
					select coalesce(array_agg(id order by id), '{}') from events where issue_key = $1 and seq > $2
				`, step.named, namedLastSeq).QueryRow(func(row pgx.Row) error { return row.Scan(&namedEvents) })
				return nil
			}); err != nil {
				return issueWriteResult{}, err
			}
		}
	}
	var changedLinks []string
	if input.ExternalLinks != nil {
		// The merge window's reads that the change of links owes commit with it
		// (delivery.Attributor.QueueLinkedReads), so a process that dies after the commit leaves
		// them owed. Last in the batch: the statement reads the head rows without a lock and locks
		// only its own rows, so the write takes no head row and no owner for it.
		changedLinks = changedLinkURLs(before.ExternalLinks, after.ExternalLinks)
		if len(changedLinks) > 0 {
			if err := ledger.Queue(func(b *store.WriteBatch) error {
				s.deps.Attributor.QueueLinkedReads(b, changedLinks)
				return nil
			}); err != nil {
				return issueWriteResult{}, err
			}
		}
	}
	if call.outageEnd != nil {
		if err := ledger.AfterWrites(func(b *store.WriteBatch) error {
			return call.outageEnd.queue(ctx, b)
		}); err != nil {
			return issueWriteResult{}, err
		}
	}
	if err := ledger.Commit(ctx); err != nil {
		return issueWriteResult{}, writeIDTaken(err, call.writeID)
	}
	// A retired document may have reserved a slot but taken no write. Release unused slots
	// before the post-commit sweep reserves the issue's documents again.
	hold.reserved.Release()
	after.LastSeq = appendedIssueLastSeq(key, appended)
	for index, moved := range movedAbove {
		// Each moved issue's last_seq is the one its own events reached, as the issue's own is.
		movedAbove[index].issue.LastSeq = appendedIssueLastSeq(moved.issue.Key, appended)
	}
	// A change of closed_at reaches the document rooms of every process, this one's included, from
	// the commit itself: migration 20261101181500's trigger notifies, and each process closes its
	// rooms of the issue's documents so their browsers reconnect with the scope the issue now
	// allows.
	s.publish(ctx, appendedEvents(appended...)...)
	if input.ExternalLinks != nil {
		// After the commit, never inside it (delivery.Attributor.LeaveLinkedHeadsUnread), and on
		// the context that outlives the client, so a client that goes away does not cost the mark.
		s.leaveRelinkedHeadsUnread(call.outliving, changedLinks)
	}
	if call.comment != nil {
		// The call's comment is a comment like any other, whose body is read in the body mode.
		s.storeBodyDisplayTrees(ctx, key, commentBody)
	}
	for _, moved := range above.keys() {
		s.storeBodyDisplayTrees(ctx, moved, aboveComments[moved])
	}
	if closing && (step == nil || !step.sweepsLater) {
		// The commit's notification closes the issue's rooms on every process; the sweep catches
		// the ask blocks written since the close forked each document (sweepClosedIssueAsks).
		// It runs after the publish so every event reaches subscribers in commit order. A step of
		// a status change that sweeps later leaves it to its caller, which runs it after the
		// call's last step with the asks this answers.
		s.sweepClosedIssueAsks(call.outliving, key, withdrawn, actor)
	}
	return issueWriteResult{
		issue: after, advice: advice, previousLastSeq: before.LastSeq, wrote: true, appended: appended,
		namedEvents: namedEvents, closed: closing, withdrawn: withdrawn, moved: moved, needsChange: needsChange,
		reopenedAbove: movedAbove,
	}, nil
}

// writeReopenedAbove moves each closed issue that the reopen's walk found above the issue
// (reopenAbove), in the reopen's own transaction, right after the issue's own update: status
// in_progress, no closed_at, updated_at the statement's own moment (issueUpdatedNow). It is the
// PATCH's write core that runs it, as it runs every other write of an issue's status, and its
// statement is declared here, since the census of those writers places a statement by the file
// that declares it and names this file alone (statusLabelsOrParentWriters).
func writeReopenedAbove(ctx context.Context, tx pgx.Tx, above reopenAbove) error {
	if len(above.moves) == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, `
		update issues set status = 'in_progress', closed_at = null, updated_at = `+issueUpdatedNow+`
		where key = any($1)
	`, above.keys()); err != nil {
		return fmt.Errorf("reopen the closed issues above %s: %w", above.cause, err)
	}
	return nil
}

// githubIssueLink is the link an import records for the GitHub issue it imports (externalURL),
// its group the repository's <owner>/<repo>.
var githubIssueLink = regexp.MustCompile(`^https://github\.com/([^/]+/[^/]+)/issues/[0-9]+$`)

// repoLabelPrefix opens the repo:<owner>/<repo> label that an import through
// DISPATCH_DEFAULT_PROJECT wrote beside the link it recorded. No import writes it any more, since
// every import names its project, but the issues such an import made still carry the label, so
// the prefix stays: their repository stays visible and filterable.
const repoLabelPrefix = "repo:"

// ownRepoLabel is the lower-cased key of the issue's own repo: label, or "" where it holds none:
// the first of labels equal, case-insensitively, to repoLabelPrefix and the <owner>/<repo> of one
// of links that names a GitHub issue, the label an import through the default project wrote
// beside the link it recorded. That label is Dispatch's record of the issue's source repository,
// and no caller limit binds it. An issue can also hold a repo: label a caller set, which is an
// ordinary label, held to a caller's limits as any other. The web label editor (ownRepoLabelKey,
// packages/dispatch/web/src/features/issue/IssueLabels.tsx) exempts the label only beside a link
// that is an issue's address exactly as an import records it, read by parseGitHubAddress of
// @legion/contracts. Those links are a subset of what githubIssueLink takes, which also takes
// /issues/0, /issues/07 and halves a GitHub address cannot hold, so the web can refuse a label
// save this function would allow, but never allows one it refuses.
func ownRepoLabel(labels []string, links []model.ExternalLink) string {
	for _, label := range labels {
		key := strings.ToLower(label)
		repo, isRepoLabel := strings.CutPrefix(key, repoLabelPrefix)
		if !isRepoLabel {
			continue
		}
		for _, link := range links {
			if match := githubIssueLink.FindStringSubmatch(link.URL); match != nil && strings.ToLower(match[1]) == repo {
				return key
			}
		}
	}
	return ""
}

// heldOwnRepoLabel is ownRepoLabel of the issue key as it stands, read without a lock, and "" for
// an issue that does not exist.
func heldOwnRepoLabel(ctx context.Context, q queryer, key string) (string, error) {
	var labels []string
	if err := q.QueryRow(ctx, `select labels from issues where key = $1`, key).Scan(&labels); errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	} else if err != nil {
		return "", err
	}
	rows, err := q.Query(ctx, issueExternalLinksStatement, key)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	links, err := scanExternalLinks(rows)
	if err != nil {
		return "", err
	}
	return ownRepoLabel(labels, links), nil
}

// replacementLabelLimit holds a labels replacement: the issue's own repo: label (own, its key),
// which the replacement keeps when it sends it back in any case, counts toward neither of a
// caller's limits, and every other label meets both.
func replacementLabelLimit(own string) labelLimit {
	return func(key string) (int, bool) {
		if own != "" && key == own {
			return 0, false
		}
		return contracts.IssueLabelMax, true
	}
}

// mergeIssueLabels adds labels, already held to a caller's limits, to existing without dropping a
// concurrent writer's labels. It keeps the labels the issue holds as they are, its own repo: label
// (own, its key) among them whatever its length, and refuses more than contracts.MaxIssueLabels
// counted as c8a44f97 counted them, before a label the issue already holds is folded away: every
// label it holds and every label added, less its own repo: label, which counts toward no limit
// (R14). A label added is one the issue holds where strings.EqualFold matches them (labelKey).
func mergeIssueLabels(existing, added []string, own string) ([]string, error) {
	counted := len(existing) + len(added)
	if own != "" {
		counted--
	}
	if counted > contracts.MaxIssueLabels {
		return nil, countExceededError(apicode.LabelsInput, "labels", counted, contracts.MaxIssueLabels)
	}
	labels := append(make([]string, 0, len(existing)+len(added)), existing...)
	seen := make(map[string]struct{}, len(existing)+len(added))
	for _, label := range existing {
		seen[labelKey(label)] = struct{}{}
	}
	for _, label := range added {
		key := labelKey(label)
		if _, held := seen[key]; held {
			continue
		}
		seen[key] = struct{}{}
		labels = append(labels, label)
	}
	return labels, nil
}

// appendedIssueLastSeq is the issue's last_seq once the write phase has run: the sequence of the
// last event it appended on the issue's own owner row, which that insert took from the row and
// wrote back to it. It is read from the events rather than counted, because a count of what the
// route queued misses what the asks' document writes queued beside them - the anchor refreshes of
// a document a close or a reopen rewrote - which the same owner row numbers too.
// appended holds the events as the write phase left them, so this runs once its batch has run:
// after Commit, or in a step that follows the batch (docs.Ledger.AfterWrites).
func appendedIssueLastSeq(key string, appended []*model.Event) int {
	last := 0
	for _, event := range appended {
		if event.IssueKey != nil && *event.IssueKey == key && event.Seq > last {
			last = event.Seq
		}
	}
	return last
}

// queueInheritedPriorityEvents queues on ledger one issue.updated on each issue of inheriting, the
// issues under written that take their priority from it as the write read them under the
// dependency lock, for a write of written that moved what it passes down: changed names the fields
// it moved (priorityMove.changed), the actor is the write's, and the payload is the issue as the
// write leaves it, whole, as an issue.updated carries it (newIssueEventPayload's type). The
// payloads are read in one statement (loadIssues) rather than one loadIssue per issue, and each
// issue's ancestors follow from the descent's parent links and ancestors, written's own after the
// write, rather than one walk per issue: a write over a large tree pays one descent, one read and
// one batch however many issues are under it. It answers the events it queued, nearest first,
// which the write's batch fills in as it runs.
func (s *server) queueInheritedPriorityEvents(
	ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, actor model.Actor, written string, ancestors []string,
	inheriting []refs.IssueDescendant, changed []string,
) ([]*model.Event, error) {
	chains := make(map[string][]string, len(inheriting)+1)
	chains[written] = ancestors
	keys := make([]string, 0, len(inheriting))
	for _, below := range inheriting {
		// Each issue comes after its parent. One that a raced reparent's cycle brings back deeper,
		// written itself among them, takes one event, at its nearest place.
		if _, seen := chains[below.Key]; seen {
			continue
		}
		// The chain stops at refs.IssueDepthCap links, as refs.IssueAncestors' walk does.
		above := chains[below.Parent]
		above = above[:min(len(above), refs.IssueDepthCap-1)]
		chain := make([]string, 0, len(above)+1)
		chains[below.Key] = append(append(chain, below.Parent), above...)
		keys = append(keys, below.Key)
	}
	issues, err := s.loadIssues(ctx, tx, keys)
	if err != nil {
		return nil, err
	}
	queued := make([]*model.Event, 0, len(keys))
	for _, key := range keys {
		issue, stored := issues[key]
		if !stored {
			continue
		}
		payload := model.NewIssueEventPayload(issue, model.ReferenceChanges{})
		payload.Changed = changed
		payload.Ancestors = chains[key]
		event, err := s.queueEvent(ledger, issueOwner(key).event("issue.updated", actor, payload))
		if err != nil {
			return nil, err
		}
		queued = append(queued, event)
	}
	return queued, nil
}

// askIDs is the ids of asks, in their order.
func askIDs(asks []model.Ask) []string {
	ids := make([]string, 0, len(asks))
	for _, ask := range asks {
		ids = append(ids, ask.ID)
	}
	return ids
}

// isExternalLinksSubset reports whether every URL in requested already belongs to existing. The
// closed-issue gate (above) is what this decides.
func isExternalLinksSubset(requested, existing []model.ExternalLink) bool {
	existingURLs := make(map[string]bool, len(existing))
	for _, link := range existing {
		existingURLs[link.URL] = true
	}
	for _, link := range requested {
		if !existingURLs[link.URL] {
			return false
		}
	}
	return true
}

// refuseTakenExternalLinks refuses links at the first of them, in the request's order, that the
// patch cannot write: one whose URL is no absolute HTTP(S) URL, 400 INVALID_URL
// (validateExternalURL); one whose URL another issue holds, 409 EXTERNAL_LINK_TAKEN naming the
// URL and that issue, since a URL links exactly one issue (issue_external_links_url); and one
// whose URL the request names a second time, 409 EXTERNAL_LINK_TAKEN naming the URL and key,
// which would already hold it. key's own links are left out of the read, since the patch
// replaces them. It is one statement of the patch's read phase, and none for a patch that clears
// the links, so the write phase holds no read per link (writeExternalLinks).
func refuseTakenExternalLinks(ctx context.Context, tx pgx.Tx, key string, links []model.ExternalLink) error {
	if len(links) == 0 {
		return nil
	}
	urls := make([]string, len(links))
	for index, link := range links {
		urls[index] = link.URL
	}
	rows, err := tx.Query(ctx, `select l.url, l.issue_key, i.project_key from issue_external_links l join issues i on i.key = l.issue_key
		where l.url = any($1) and l.issue_key <> $2`, urls, key)
	if err != nil {
		return err
	}
	viewer, held := viewerFrom(ctx)
	hides := held && !viewerSeesEveryRow(viewer)
	owners := make(map[string]string, len(links))
	var url, owner, project string
	if _, err := pgx.ForEachRow(rows, []any{&url, &owner, &project}, func() error {
		if hides && !slices.Contains(viewer.Sees, project) {
			owner = "an issue of another project"
		}
		owners[url] = owner
		return nil
	}); err != nil {
		return err
	}
	for _, link := range links {
		if err := validateExternalURL(link.URL); err != nil {
			return err
		}
		if owner, taken := owners[link.URL]; taken {
			return errorf(apicode.ExternalLinkTaken, "%s is already linked from %s", link.URL, owner)
		}
		// A URL the request names again finds key, which this link's insert would make its owner.
		owners[link.URL] = key
	}
	return nil
}

// writeExternalLinks replaces key's external links with links in one round trip: the delete of
// the links it holds and one insert of every link it names, as a batch of their own
// (store.RunWrite), so nothing of this process comes between the statements while the
// transaction holds its id. refuseTakenExternalLinks refused a URL another issue held before the
// first write; one another issue took since is the unique index's refusal
// (issue_external_links_url), answered 409 EXTERNAL_LINK_TAKEN naming the URL.
//
// The insert takes its rows in the order of their URLs, whatever order links holds. Two patches
// of two issues that name the same new URLs both pass the owners read, since neither sees the
// other's uncommitted links, and both reach their inserts; an insert that meets a URL the other
// has inserted and not yet committed waits for that one to end. Taken in two orders, each could
// hold a URL the other waits for, which Postgres ends by killing one of them (40P01), a valid
// patch answered 500; in one order, a patch waiting at a URL holds only lower ones, and the
// patch it waits for, already past that URL, waits only at higher ones, so the wait ends at the
// other's commit with the unique index's refusal, 409 EXTERNAL_LINK_TAKEN
// (TestIssuePatchesNamingTheSameNewLinksInOppositeOrdersNeverDeadlock). The answer reads the
// links ordered by URL (issueExternalLinksStatement), so the order of the insert changes no
// answer.
func writeExternalLinks(ctx context.Context, tx pgx.Tx, key string, links []model.ExternalLink) error {
	urls := make([]string, len(links))
	kinds := make([]string, len(links))
	for index, link := range links {
		urls[index] = link.URL
		kinds[index] = cmp.Or(link.Kind, "url")
	}
	err := store.RunWrite(ctx, tx, func(write *store.WriteBatch) error {
		write.Queue("", `delete from issue_external_links where issue_key = $1`, key)
		if len(links) > 0 {
			write.Queue("", `
				insert into issue_external_links (issue_key, url, kind)
				select $1, link.url, link.kind from unnest($2::text[], $3::text[]) as link(url, kind)
				order by link.url
			`, key, urls, kinds)
		}
		return nil
	})
	if isUniqueViolation(err) {
		return errorf(apicode.ExternalLinkTaken, "%s is already linked from another issue", takenExternalLink(err, urls))
	}
	return err
}

// leaveRelinkedHeadsUnread leaves unread the head row of each pull request whose URL a committed
// write added to an issue's links or removed from them (delivery.Attributor.LeaveLinkedHeadsUnread):
// a link is the first source of a pull request's attribution, no GitHub event reports one, and no
// read reaches a row a read has stamped. The delivery reconcile's next pass reads every row so
// marked, and judges it with the links as they now stand. The merge window's read of such a pull
// request does not hang on this: the write's transaction owed it
// (delivery.Attributor.QueueLinkedReads). A failure is logged rather than answered, since the write
// has committed; the link then reaches the row at the pull request's next event.
func (s *server) leaveRelinkedHeadsUnread(ctx context.Context, changed []string) {
	if len(changed) == 0 {
		return
	}
	if err := s.deps.Attributor.LeaveLinkedHeadsUnread(ctx, s.deps.Store.Pool, changed); err != nil {
		slog.Warn("dispatch: leave the pull request heads of changed links unread", "links", len(changed), "error", err)
	}
}

// changedLinkURLs is each URL that one of before and after holds and the other does not.
func changedLinkURLs(before, after []model.ExternalLink) []string {
	held := make(map[string]bool, len(before))
	for _, link := range before {
		held[link.URL] = true
	}
	var changed []string
	for _, link := range after {
		if held[link.URL] {
			delete(held, link.URL)
			continue
		}
		changed = append(changed, link.URL)
	}
	for url := range held {
		changed = append(changed, url)
	}
	return changed
}

// takenExternalLink is the URL whose insert err, a unique violation of issue_external_links_url,
// refused: the one its detail names ("Key (url)=(<url>) already exists."), else the request's
// URLs joined, where Postgres names none.
func takenExternalLink(err error, urls []string) string {
	var pgError *pgconn.PgError
	if errors.As(err, &pgError) {
		if url, found := strings.CutPrefix(pgError.Detail, "Key (url)=("); found {
			if url, found = strings.CutSuffix(url, ") already exists."); found {
				return url
			}
		}
	}
	return strings.Join(urls, ", ")
}
