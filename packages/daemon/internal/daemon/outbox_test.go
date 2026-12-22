package daemon

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/supervise/supervisetest"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func TestOutboxDropsSupersededStatusWrite(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-208", record.OrdinaryStatusWrite("in_progress", "todo", ""), time.Now()))
	client := &outboxDispatch{issue: dispatch.Issue{Key: "LEGION-208", Status: "backlog"}}
	runner := &outbox{pool: pool, records: records, log: quietLogger(), dispatch: client, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}

	if err := runner.execute(context.Background(), row); err != nil {
		t.Fatalf("execute: %v", err)
	}
	if len(client.statuses) != 0 {
		t.Fatalf("status writes = %#v, want superseded row dropped", client.statuses)
	}
}

// A person's handover row (record.PersonHandoverStatusRow) answers a person's legion label on a
// triage root, or a person's approval of a parked labelled root's spec. Its delivery writes todo
// only while the issue still shows the status the row answered and still carries the label: a
// person who parked the root since is let stand silently, as any superseded status write is, and
// one who took the label off withdrew the handover, which is dropped with one log line (R4 of
// dispatch://LEGION-755 and the plan's D2). A hand-over row of the workflow
// (record.HandOverStatusRow) is not held to the label:
// TestAHandOverWritesTheStatusAndTheLabelTogether's unlabelled cases PATCH it on.
func TestOutboxWritesAPersonsHandoverOnlyWhileItsLabelAndStatusStand(t *testing.T) {
	t.Parallel()
	const dropped = "outbox: a person's handover is not written; the label is gone"
	for _, tc := range []struct {
		name     string
		shown    dispatch.Issue
		statuses []string
		logged   int
	}{
		{name: "parked since", shown: dispatch.Issue{Key: "LEGION-208", Status: "backlog", Labels: []string{"legion"}, HandedOver: true}},
		{name: "label gone", shown: dispatch.Issue{Key: "LEGION-208", Status: "triage"}, logged: 1},
		{name: "label and status stand", shown: dispatch.Issue{Key: "LEGION-208", Status: "triage", Labels: []string{"legion"}, HandedOver: true}, statuses: []string{"todo"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-208", record.PersonHandoverStatusWrite("todo", "triage"), time.Now()))
			client := &outboxDispatch{issue: tc.shown}
			var logs bytes.Buffer
			runner := &outbox{pool: pool, records: records, log: slog.New(slog.NewJSONHandler(&logs, nil)), dispatch: client, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}

			if err := runner.execute(context.Background(), row); err != nil {
				t.Fatalf("execute: %v", err)
			}
			if !slices.Equal(client.statuses, tc.statuses) {
				t.Fatalf("status writes = %v, want %v", client.statuses, tc.statuses)
			}
			lines := loggedLines(t, logs.String(), dropped)
			if len(lines) != tc.logged {
				t.Fatalf("logged %q %d times, want %d: %s", dropped, len(lines), tc.logged, logs.String())
			}
			if tc.logged == 1 && lines[0]["issue"] != "LEGION-208" {
				t.Fatalf("the drop line names issue %v, want LEGION-208", lines[0]["issue"])
			}
		})
	}
}

func TestOutboxFinishesMessageAlreadyPostedBeforeCrash(t *testing.T) {
	t.Parallel()
	row, err := record.NewOutboxRow("LEGION-208", record.MessagePost{Body: "Pull request checks are blocked."}, time.Now())
	if err != nil {
		t.Fatalf("new outbox row: %v", err)
	}
	row.ID = 44
	client := &outboxDispatch{bodies: []string{"Pull request checks are blocked.\n\n<!-- legion-outbox:44 -->"}}
	runner := &outbox{log: quietLogger(), dispatch: client, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}

	if err := runner.execute(context.Background(), row); err != nil {
		t.Fatalf("execute: %v", err)
	}
	if len(client.messages) != 0 {
		t.Fatalf("posts = %#v, want marker to suppress duplicate", client.messages)
	}
}

type outboxDispatch struct {
	noArtifacts
	issue        dispatch.Issue
	statuses     []string
	handOvers    []string
	handOverHook func() error
	bodies       []string
	messages     []string
	getErr       error
	statusErr    error
	// statusApplied makes a SetStatusAt take the status and advance LastSeq on the issue the
	// fake's reads answer with, whatever statusErr then answers: the committed write, its answer lost.
	statusApplied  bool
	messageReadErr error
	postErr        error
	approval       dispatch.Approval
	approvalErr    error
	// gatedSteps is each list a gated_steps_publish row published, gatedStepsOf the project each
	// went to, and gatedStepsErr what the publish answers.
	gatedSteps    [][]string
	gatedStepsOf  []string
	gatedStepsErr error
	// recordErr is what a step record's write and a plan's write answer.
	recordErr error
	// t is the test IssueEvent and ProjectEvent fail, since the fake serves no stored Dispatch event
	// (dispatchtest.NoStoredEvents); a rig that hands the fake to a consumer sets it.
	t testing.TB
	// acceptanceWrites is every keyed acceptance write sent (SetAcceptanceStatus), and events the
	// issue's event log after any sequence (EventsAfter).
	acceptanceWrites []dispatch.AcceptanceWrite
	events           []json.RawMessage
	// markedWrites is every marked status write sent (SetStatusMarked), beforeMarked what runs at
	// each before it is answered (a write of someone else's that overtakes its read, or an earlier
	// request of the row's that commits meanwhile), and markedAnswers the answer of each in turn
	// (markedAnswer). With markedAnswers nil a marked write is answered as SetStatusAt answers;
	// with it set, a marked write past its last answer is answered with an error naming it.
	markedWrites  []markedWrite
	beforeMarked  func(markedWrite)
	markedAnswers []markedAnswer
	// statusSeqs is the sequence each SetStatusAt was fenced on (dispatch.Issue.LastSeq).
	statusSeqs []int64
	// eventLog, where set, is the issue's whole event log, of which EventsAfter answers the events
	// after the sequence it is asked for in place of events; a scripted marked write that lands
	// appends its event to it. eventsErr is what EventsAfter fails with, and afters is each
	// sequence it was asked for.
	eventLog  []json.RawMessage
	eventsErr error
	afters    []int64
	// issueRead runs at each issue read (IssueRow) before it answers: a change a test makes between
	// a status row's read of its lease and its write.
	issueRead func()
}

// markedWrite is one marked status write outboxDispatch took: the status, the UUID and the key's
// round it carried, and the sequence it was fenced on.
type markedWrite struct {
	status, writeID string
	seq             int64
	round           int
}

// markedAnswer is one scripted answer of outboxDispatch's marked status write: err is what the
// write answers, and landed whether Dispatch committed it, whatever err says (a reply lost after
// the commit): the issue then shows the write's status at the sequence after the one it showed,
// and the event log holds the write's event there, carrying its UUID.
type markedAnswer struct {
	err    error
	landed bool
}

// markedStatusEvent is the event of key's Dispatch event log at seq that a write of status made, as
// Dispatch's events route serves it: the daemon's, carrying writeID where the write was marked
// with it, and no write_id where writeID is empty.
func markedStatusEvent(key string, seq int64, status, writeID string) json.RawMessage {
	payload := map[string]any{"key": key, "status": status, "changed": []string{"status"}, "last_seq": seq}
	if writeID != "" {
		payload["write_id"] = writeID
	}
	return issueEvent(key, seq, "issue.updated", dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(key)}, payload)
}

func (d *outboxDispatch) ListIssues(context.Context, string, []string) ([]dispatch.IssueSummary, error) {
	return nil, nil
}
func (d *outboxDispatch) ListChildren(context.Context, string) ([]dispatch.IssueSummary, error) {
	return nil, nil
}
func (d *outboxDispatch) IssueRow(context.Context, string) (dispatch.Issue, error) {
	if d.issueRead != nil {
		d.issueRead()
	}
	return d.issue, d.getErr
}

// SetStatusAtKeyed is this stand-in's own SetStatusAt, the key aside: no outbox row sends one, and
// a route a test drives over this stand-in writes as SetStatusAt takes a write.
func (d *outboxDispatch) SetStatusAtKeyed(ctx context.Context, issue dispatch.Issue, status, _ string) (dispatch.Issue, error) {
	return d.SetStatusAt(ctx, issue, status)
}

// SetStatusAt is the fenced write the outbox's status row makes, which this stand-in takes at any
// sequence: a test that drives the sequence fence runs against the real Dispatch
// (status_scratch_dispatch_test.go).
func (d *outboxDispatch) SetStatusAt(_ context.Context, issue dispatch.Issue, status string) (dispatch.Issue, error) {
	d.statuses = append(d.statuses, status)
	d.statusSeqs = append(d.statusSeqs, issue.LastSeq)
	if d.statusApplied {
		d.issue.Status = status
		d.issue.LastSeq++
	}
	return dispatch.Issue{}, d.statusErr
}

// SetAcceptanceStatus records write, which no outbox row sends: a set-back settles its act's
// request from Dispatch alone, and acceptanceWrites lets a test say so. It is answered as this
// stand-in's own SetStatusAt.
func (d *outboxDispatch) SetAcceptanceStatus(ctx context.Context, write dispatch.AcceptanceWrite) (dispatch.Issue, error) {
	d.acceptanceWrites = append(d.acceptanceWrites, write)
	return d.SetStatusAt(ctx, dispatch.Issue{Key: write.Issue, LastSeq: write.Sequence}, write.Status)
}

// SetStatusMarked is the marked write a next change's status row makes, answered as markedAnswers
// says, or as this stand-in's own SetStatusAt where it says nothing.
func (d *outboxDispatch) SetStatusMarked(ctx context.Context, issue dispatch.Issue, status, writeID string, keyRound int) (dispatch.Issue, error) {
	write := markedWrite{status: status, writeID: writeID, seq: issue.LastSeq, round: keyRound}
	d.markedWrites = append(d.markedWrites, write)
	if d.beforeMarked != nil {
		d.beforeMarked(write)
	}
	if d.markedAnswers == nil {
		return d.SetStatusAt(ctx, issue, status)
	}
	if len(d.markedWrites) > len(d.markedAnswers) {
		return dispatch.Issue{}, fmt.Errorf("outboxDispatch: marked write %d of %s at sequence %d has no scripted answer", len(d.markedWrites), issue.Key, issue.LastSeq)
	}
	answer := d.markedAnswers[len(d.markedWrites)-1]
	if answer.landed {
		d.issue.Status, d.issue.LastSeq = status, d.issue.LastSeq+1
		d.eventLog = append(d.eventLog, markedStatusEvent(d.issue.Key, d.issue.LastSeq, status, writeID))
	}
	return d.issue, answer.err
}
func (d *outboxDispatch) HandOver(_ context.Context, issue dispatch.Issue, status string) error {
	d.handOvers = append(d.handOvers, fmt.Sprintf("%s %s %v", issue.Key, status, issue.Labels))
	if d.handOverHook != nil {
		return d.handOverHook()
	}
	return d.statusErr
}
func (d *outboxDispatch) ReleaseClaim(context.Context, string) error { return nil }
func (d *outboxDispatch) PostMessage(_ context.Context, _ string, body, _ string) error {
	d.messages = append(d.messages, body)
	return d.postErr
}
func (d *outboxDispatch) MessageBodiesSince(context.Context, string, time.Time) ([]string, error) {
	return d.bodies, d.messageReadErr
}
func (d *outboxDispatch) EventsAfter(_ context.Context, _ string, after int64) ([]json.RawMessage, error) {
	d.afters = append(d.afters, after)
	if d.eventsErr != nil || d.eventLog == nil {
		return d.events, d.eventsErr
	}
	var events []json.RawMessage
	for _, raw := range d.eventLog {
		var event struct {
			Seq int64 `json:"seq"`
		}
		if err := json.Unmarshal(raw, &event); err != nil {
			return nil, err
		}
		if event.Seq > after {
			events = append(events, raw)
		}
	}
	return events, nil
}
func (d *outboxDispatch) IssueEvent(_ context.Context, key string, id int64) (json.RawMessage, bool, error) {
	return dispatchtest.NoStoredEvents(d.t, "outboxDispatch", key, id)
}
func (d *outboxDispatch) ProjectEvent(_ context.Context, project string, id int64) (json.RawMessage, bool, error) {
	return dispatchtest.NoStoredEvents(d.t, "outboxDispatch", project, id)
}
func (d *outboxDispatch) Approval(context.Context, string) (dispatch.Approval, error) {
	return d.approval, d.approvalErr
}
func (d *outboxDispatch) WriteHandoff(context.Context, dispatch.HandoffWrite) (dispatch.Handoff, error) {
	return dispatch.Handoff{}, nil
}
func (d *outboxDispatch) WebhookAppInstalled(context.Context, string) (bool, error) { return true, nil }
func (d *outboxDispatch) ArtifactChanges(context.Context, string, int, int) (dispatch.ArtifactChanges, error) {
	return dispatch.ArtifactChanges{}, nil
}
func (d *outboxDispatch) ApprovedVersionBefore(context.Context, string, int) (int, []dispatch.Review, error) {
	return 0, nil, nil
}
func (d *outboxDispatch) PutGatedSteps(_ context.Context, project string, steps []string) error {
	d.gatedStepsOf = append(d.gatedStepsOf, project)
	d.gatedSteps = append(d.gatedSteps, append(make([]string, 0, len(steps)), steps...))
	return d.gatedStepsErr
}
func (d *outboxDispatch) PutStep(context.Context, string, string, dispatch.StepWrite) error {
	return d.recordErr
}
func (d *outboxDispatch) PutStepRating(context.Context, string, string, dispatch.StepWrite, dispatch.PlanRating) error {
	return d.recordErr
}
func (d *outboxDispatch) PutStepExperiment(context.Context, string, string, dispatch.StepWrite, dispatch.StepExperiment) error {
	return d.recordErr
}
func (d *outboxDispatch) PutPlan(context.Context, string, string, dispatch.PlanWrite) error {
	return d.recordErr
}
func (d *outboxDispatch) PutDesignGates(context.Context, string, []dispatch.DesignGateDocument, *bool) error {
	return nil
}

// noArtifacts is the issue's documents as a fake Dispatch that keeps none: the read of an issue's
// artifacts answers none, a document's reviews none, a version of a document Dispatch's 404, the
// read of a document's token finds no document, an upload answers the slug Dispatch files the name
// under, which for a message's document is its name (record.MessageArtifact) and for
// close-wait.md its slug, a read of a plan document at a version finds none, since no executor of
// the outbox reads one, and a read of an ask by its id Dispatch's 404, since it keeps no ask
// either. The results read answers an issue with no Verification document, so no check, and the
// read of an issue's children no child. It also takes every role-holder publication, every write
// of a step record's commits and every attestation and keeps none, lists no parked labelled issue,
// so a person's approval prepared over it queues nothing, reads each page of an event log as
// holding no event, so the boot's catch-up of check states over it applies nothing, and refuses
// every outage write (errNoOutageRoute). Every fake of the client that no test drives through a
// message's document, close-wait.md, the results read, the children's read, an ask's read, a
// role-holder publication, a person's handover by approval, a record's commits, the catch-up of
// check states or an outage write embeds it.
type noArtifacts struct{}

func (noArtifacts) DeliveryRank(_ context.Context, project string, returned, starting, holding, waiting []string) (dispatch.DeliveryRankAnswer, error) {
	return dispatch.DeliveryRankAnswer{Decision: fixtureRank(project, returned, starting, holding, waiting, nil)}, nil
}
func (noArtifacts) ForwardMerges(_ context.Context, repo, _, _, _ string) (dispatch.ForwardMergeAnswer, error) {
	return dispatch.ForwardMergeAnswer{}, &dispatch.Error{Status: http.StatusNotFound, Code: "NOT_FOUND", Message: "no route for GET /api/v2/repositories/" + repo + "/forward-merge"}
}

func (noArtifacts) IssueResults(_ context.Context, key string) (dispatch.IssueResults, error) {
	return dispatch.IssueResults{Issue: key, Checks: []dispatch.CheckBlock{}}, nil
}
func (noArtifacts) IssueResultsAt(_ context.Context, key, _ string) (dispatch.IssueResults, error) {
	return dispatch.IssueResults{Issue: key, Checks: []dispatch.CheckBlock{}}, nil
}
func (noArtifacts) IssueChildren(context.Context, string) ([]dispatch.IssueChild, error) {
	return nil, nil
}

// errNoOutageRoute is noArtifacts' answer to an outage write: it serves no outage route.
var errNoOutageRoute = errors.New("this fake Dispatch serves no outage route")

func (noArtifacts) OutageJoin(context.Context, dispatch.OutageJoin) (string, error) {
	return "", errNoOutageRoute
}
func (noArtifacts) OutageEnd(context.Context, string, int64, int64) error { return errNoOutageRoute }

func (noArtifacts) Artifacts(context.Context, string) ([]dispatch.Artifact, error) {
	return nil, nil
}
func (noArtifacts) Reviews(context.Context, string) ([]dispatch.Review, error) { return nil, nil }
func (noArtifacts) UploadArtifact(_ context.Context, _, name, _ string) (string, error) {
	return name, nil
}
func (noArtifacts) ArtifactToken(_ context.Context, _, slug string) (dispatch.DocumentToken, error) {
	return dispatch.DocumentToken{}, fmt.Errorf("%w: %w", dispatch.ErrDocumentNotFound,
		&dispatch.Error{Status: http.StatusNotFound, Code: dispatch.ArtifactNotFound, Message: "document " + slug + " not found by slug"})
}
func (noArtifacts) UploadArtifactOver(_ context.Context, _, name, _, _ string) (string, error) {
	if name == record.CloseWaitDocumentName {
		return record.CloseWaitDocumentSlug, nil
	}
	return name, nil
}
func (noArtifacts) PlanDocument(context.Context, string, int) (dispatch.DocumentVersion, error) {
	return dispatch.DocumentVersion{}, &dispatch.Error{Status: http.StatusNotFound, Code: "NOT_FOUND", Message: "artifact not found"}
}
func (noArtifacts) VersionBlocks(context.Context, string, int) ([]dispatch.DocumentBlock, error) {
	return nil, &dispatch.Error{Status: http.StatusNotFound, Code: "NOT_FOUND", Message: "artifact not found"}
}
func (noArtifacts) Ask(context.Context, string) (dispatch.Ask, error) {
	return dispatch.Ask{}, &dispatch.Error{Status: http.StatusNotFound, Code: "NOT_FOUND", Message: "ask not found"}
}
func (noArtifacts) PutRoleHolders(context.Context, string, []dispatch.RoleHolder) error { return nil }
func (noArtifacts) ParkedLabelled(context.Context, string) ([]dispatch.IssueSummary, error) {
	return nil, nil
}
func (noArtifacts) EventsPage(_ context.Context, _ string, after int64) (dispatch.EventPage, error) {
	return dispatch.EventPage{Last: after}, nil
}
func (noArtifacts) PutStepCommits(context.Context, string, string, dispatch.StepWrite, dispatch.StepCommits) error {
	return nil
}
func (noArtifacts) PutAttestation(context.Context, string, dispatch.AttestationKey, dispatch.AttestationWrite) error {
	return nil
}

func TestOutboxStatusWriteCallsDispatchOnlyForItsObservedStatus(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-208", record.OrdinaryStatusWrite("in_progress", "todo", ""), time.Now()))
	client := &outboxDispatch{issue: dispatch.Issue{Key: row.Issue, Status: "todo"}}

	if err := (&outbox{pool: pool, records: records, dispatch: client, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}).execute(context.Background(), row); err != nil {
		t.Fatalf("execute status write: %v", err)
	}
	if got := client.statuses; len(got) != 1 || got[0] != "in_progress" {
		t.Fatalf("status writes = %v, want one in_progress write", got)
	}

	client.getErr = errors.New("Dispatch unavailable")
	if err := (&outbox{pool: pool, records: records, dispatch: client, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}).execute(context.Background(), row); err == nil || !strings.Contains(err.Error(), "Dispatch unavailable") {
		t.Fatalf("status write failure = %v, want Dispatch read failure", err)
	}
}

// A hand-over writes its status and the legion label together, in one Dispatch write that keeps
// the labels the issue carries, and still writes the label where Dispatch already shows the status.
// An issue that already carries the label takes the plain status write, and one a person moved
// since the write was queued takes none. The write is fenced on the linger that ended: a root a
// person set todo again before it runs, re-admitted at its next generation, keeps its child, and so
// does a child no longer that tree's — neither is written. The re-admission cancels the fence in
// the transaction that reopens the root, so the check stops at the cancel; the case that reaches
// the fence's own reading of the linger is the defence one below.
func TestAHandOverWritesTheStatusAndTheLabelTogether(t *testing.T) {
	t.Parallel()
	const root, child = "LEGION-207", "LEGION-208"
	until := time.Date(2026, 9, 24, 12, 0, 0, 0, time.UTC)
	parent := root
	lingering := record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: "LEGION", Title: root, Phase: phase.Done, Generation: 3, Status: "done", LingerUntil: &until}
	reopened := lingering
	reopened.Generation, reopened.LingerUntil, reopened.Phase, reopened.Status = 4, nil, phase.Admitted, "in_progress"
	member := record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: "LEGION", Title: child, Parent: &parent, Phase: phase.Implementing, Generation: 1, Status: "in_progress"}
	orphaned := member
	orphaned.Tree = child
	row := mustOutboxRow(t, child, record.HandOverStatusWrite("todo", "in_progress", root, 3), time.Now())
	for _, tc := range []struct {
		name                string
		root, child         record.Issue
		shown               dispatch.Issue
		statuses, handOvers []string
		// cancelled has the generation-3 fence cancelled, as the re-admission that reopened the
		// root at generation 4 cancels it (admit's endTreeGeneration).
		cancelled bool
	}{
		{name: "unlabelled, mid-run", root: lingering, child: member, shown: dispatch.Issue{Key: child, Status: "in_progress", Labels: []string{"repo:x"}},
			handOvers: []string{"LEGION-208 todo [repo:x]"}},
		{name: "unlabelled, already todo", root: lingering, child: member, shown: dispatch.Issue{Key: child, Status: "todo"},
			handOvers: []string{"LEGION-208 todo []"}},
		{name: "labelled, mid-run", root: lingering, child: member, shown: dispatch.Issue{Key: child, Status: "in_progress", Labels: []string{"Legion"}, HandedOver: true},
			handOvers: []string{"LEGION-208 todo [Legion]"}},
		{name: "labelled, already todo", root: lingering, child: member, shown: dispatch.Issue{Key: child, Status: "todo", Labels: []string{"legion"}, HandedOver: true}},
		{name: "moved by a person", root: lingering, child: member, shown: dispatch.Issue{Key: child, Status: "backlog"}},
		{name: "root reopened since", root: reopened, child: member, shown: dispatch.Issue{Key: child, Status: "in_progress"}, cancelled: true},
		// A defence case: the state it seeds, a root reopened at generation 4 with the
		// generation-3 fence left uncancelled, is one no production path reaches. Every re-admission
		// and every request on a root cancels that generation's fences in the transaction that moves
		// the root on (admit's endTreeGeneration, from readmit, admit/admit.go:2541, and from
		// continueChange, admit/merged_new_work.go:125). It is kept because it is the one case that
		// reaches the fence's own reading of the root's linger (record.HandOverHolds' LingersAt),
		// which the cancelled case above stops short of: without that reading, this case would write
		// the hand-over of a tree that runs again.
		{name: "root reopened since, its fence uncancelled (defence)", root: reopened, child: member,
			shown: dispatch.Issue{Key: child, Status: "in_progress"}},
		{name: "child no longer the tree's", root: lingering, child: orphaned, shown: dispatch.Issue{Key: child, Status: "in_progress"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
				if _, err := seedIssueAt(ctx, tx, records, tc.root, tc.root.Phase); err != nil {
					return err
				}
				if _, err := seedIssueAt(ctx, tx, records, tc.child, tc.child.Phase); err != nil {
					return err
				}
				if err := records.PutHandover(context.Background(), tx, record.Handover{Issue: child, Tree: root, Generation: 3}); err != nil || !tc.cancelled {
					return err
				}
				return records.CancelTreeHandovers(context.Background(), tx, root, 3)
			}); err != nil {
				t.Fatalf("seed the tree: %v", err)
			}
			client := &outboxDispatch{issue: tc.shown}
			if err := (&outbox{pool: pool, records: records, dispatch: client, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}).execute(context.Background(), leasedOutboxRow(t, pool, records, row)); err != nil {
				t.Fatalf("execute the hand-over: %v", err)
			}
			if !slices.Equal(client.statuses, tc.statuses) || !slices.Equal(client.handOvers, tc.handOvers) {
				t.Fatalf("status writes %v and hand-overs %v, want %v and %v", client.statuses, client.handOvers, tc.statuses, tc.handOvers)
			}
		})
	}
}

// The outbox can verify a hand-over fence, then lose the root to a reopen before its PATCH reaches
// Dispatch. The daemon event from that late PATCH is still fenced in intake: re-admission cancels
// the persistent hand-over, so the child stays in the reopened root's tree rather than restarting
// there or becoming an orphan.
func TestAReopenBetweenTheHandOverCheckAndItsPatchKeepsTheChild(t *testing.T) {
	t.Parallel()
	const root, child = "LEGION-207", "LEGION-208"
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	// The hand-over row stands only once the root's linger has ended (workflow's lingerExpired).
	until := time.Now().Add(-time.Hour)
	parent := root
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		seed := func(issue record.Issue) error {
			_, err := seedIssueAt(ctx, tx, records, issue, issue.Phase)
			return err
		}
		for _, put := range []error{
			seed(record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: "LEGION", Title: root, Phase: phase.Done, Generation: 1, Status: "done", LingerUntil: &until}),
			seed(record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: "LEGION", Title: child, Parent: &parent, Phase: phase.Planning, Generation: 1, Status: "in_progress", Rank: "B", LastDispatchSeq: 1}),
			records.PutHandover(context.Background(), tx, record.Handover{Issue: child, Tree: root, Generation: 1}),
		} {
			if put != nil {
				return put
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed hand-over: %v", err)
	}
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	admission := admit.New(records, engine, 1, "LEGION", quietLogger())
	// The root closed with no merge in its record: its todo runs as today only on a person's
	// confirmation that its work never merged (D17), which re-admits it and cancels the hand-over.
	confirmOutboxNeverMerged(t, pool, root)
	reopen := func() error {
		_, err := intake.ApplyFact(context.Background(), pool, "dispatch", "root-reopened", intake.DispatchIssue{
			Key: root, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo", Title: root, Rank: "A", HandedOver: true,
		}, engine, admission)
		return err
	}
	client := &outboxDispatch{issue: dispatch.Issue{Key: child, Status: "in_progress"}, handOverHook: reopen}
	row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, child, record.HandOverStatusWrite("todo", "in_progress", root, 1), time.Now()))
	if err := (&outbox{pool: pool, records: records, dispatch: client, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}).execute(context.Background(), row); err != nil {
		t.Fatalf("write the hand-over: %v", err)
	}
	if _, err := intake.ApplyFact(context.Background(), pool, "dispatch", "late-handover", intake.DispatchIssue{
		Key: child, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo", Title: child, Parent: root, Rank: "B", HandedOver: true, DaemonActor: true,
	}, engine, admission); err != nil {
		t.Fatalf("consume the late hand-over: %v", err)
	}
	var got *record.Issue
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		got, err = records.Issue(context.Background(), tx, child)
		return err
	}); err != nil {
		t.Fatalf("read child: %v", err)
	}
	if got.Tree != root || got.Phase != phase.Planning || got.Generation != 1 || got.Status != "in_progress" {
		t.Fatalf("child after reopen race = %#v, want its live root's planning run", got)
	}
}

// When Dispatch already shows both todo and legion, PATCH would make no event. The status executor
// consumes the durable fence through an intake.Handover fact instead; the child still becomes its
// own carried-state root and the row finishes.
func TestAnAlreadyTodoAndLabelledChildConsumesItsHandover(t *testing.T) {
	t.Parallel()
	const root, child = "LEGION-207", "LEGION-208"
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	// The hand-over row stands only once the root's linger has ended (workflow's lingerExpired).
	until := time.Now().Add(-time.Hour)
	parent := root
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		seed := func(issue record.Issue) error {
			_, err := seedIssueAt(ctx, tx, records, issue, issue.Phase)
			return err
		}
		for _, put := range []error{
			seed(record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: "LEGION", Title: root, Phase: phase.Done, Generation: 1, Status: "done", LingerUntil: &until}),
			seed(record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: "LEGION", Title: child, Parent: &parent, Phase: phase.Planning, Generation: 1, Status: "in_progress", Rank: "B"}),
			records.PutHandover(context.Background(), tx, record.Handover{Issue: child, Tree: root, Generation: 1}),
		} {
			if put != nil {
				return put
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed hand-over: %v", err)
	}
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	admission := admit.New(records, engine, 1, "LEGION", quietLogger())
	client := &outboxDispatch{issue: dispatch.Issue{Key: child, Status: "todo", HandedOver: true, Labels: []string{"legion"}}}
	row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, child, record.HandOverStatusWrite("todo", "in_progress", root, 1), time.Now()))
	if err := (&outbox{pool: pool, records: records, dispatch: client, handlers: []intake.Handler{engine, admission}, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}).execute(context.Background(), row); err != nil {
		t.Fatalf("consume already-todo hand-over: %v", err)
	}
	drainFixtureRank(t, pool, admission, client, engine, admission)
	var got *record.Issue
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		got, err = records.Issue(context.Background(), tx, child)
		return err
	}); err != nil {
		t.Fatalf("read child: %v", err)
	}
	if got.Tree != child || got.Generation != 2 || got.Phase != phase.Planning || got.Status != "in_progress" {
		t.Fatalf("already-todo hand-over child = %#v, want its own carried planning root", got)
	}
}

// A hand-over write Dispatch takes is consumed by the outbox at once, with the same intake.Handover
// fact the already-todo path applies, rather than only by the event the write makes. That event can
// be lost to a restart: a boot read records the sequence before the live event arrives, and the
// event then stops at the sequence fence. This holds for both writes a hand-over can make: the PATCH
// that adds the label to an unlabelled child, and the status write alone for a child a person
// already labelled, each on the issue's sequence. The fact is idempotent, so the event, when it does
// come, changes nothing more.
func TestAHandOverWriteIsConsumedWithoutWaitingForItsEvent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                string
		shown               dispatch.Issue
		handOvers, statuses int
	}{
		{name: "unlabelled: the hand-over PATCH", shown: dispatch.Issue{Key: "LEGION-208", Status: "in_progress", LastSeq: 4}, handOvers: 1},
		{name: "already labelled: the hand-over's status write", shown: dispatch.Issue{Key: "LEGION-208", Status: "in_progress", Labels: []string{"legion"}, HandedOver: true, LastSeq: 4}, handOvers: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const root, child = "LEGION-207", "LEGION-208"
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			// The hand-over row stands only once the root's linger has ended (workflow's lingerExpired).
			until := time.Now().Add(-time.Hour)
			parent := root
			if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
				seed := func(issue record.Issue) error {
					_, err := seedIssueAt(ctx, tx, records, issue, issue.Phase)
					return err
				}
				for _, put := range []error{
					seed(record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: "LEGION", Title: root, Phase: phase.Done, Generation: 1, Status: "done", LingerUntil: &until}),
					seed(record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: "LEGION", Title: child, Parent: &parent, Phase: phase.Planning, Generation: 1, Status: "in_progress", Rank: "B"}),
					records.PutHandover(context.Background(), tx, record.Handover{Issue: child, Tree: root, Generation: 1}),
				} {
					if put != nil {
						return put
					}
				}
				return nil
			}); err != nil {
				t.Fatalf("seed hand-over: %v", err)
			}
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
			admission := admit.New(records, engine, 1, "LEGION", quietLogger())
			client := &outboxDispatch{issue: tc.shown}
			row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, child, record.HandOverStatusWrite("todo", "in_progress", root, 1), time.Now()))
			if err := (&outbox{pool: pool, records: records, dispatch: client, handlers: []intake.Handler{engine, admission}, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}).execute(context.Background(), row); err != nil {
				t.Fatalf("write the hand-over: %v", err)
			}
			drainFixtureRank(t, pool, admission, client, engine, admission)
			if len(client.handOvers) != tc.handOvers || len(client.statuses) != tc.statuses {
				t.Fatalf("hand-over PATCHes %v and status writes %v, want %d and %d", client.handOvers, client.statuses, tc.handOvers, tc.statuses)
			}
			read := func() *record.Issue {
				t.Helper()
				var got *record.Issue
				if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
					var err error
					got, err = records.Issue(context.Background(), tx, child)
					return err
				}); err != nil {
					t.Fatalf("read child: %v", err)
				}
				return got
			}
			if got := read(); got.Tree != child || got.Generation != 2 || got.Phase != phase.Planning || got.Status != "in_progress" {
				t.Fatalf("child after its hand-over write = %#v, want its own carried planning root without waiting for the event", got)
			}
			// The write's own event, arriving afterward, changes nothing more.
			if _, err := intake.ApplyFact(context.Background(), pool, "dispatch", "handover-event", intake.DispatchIssue{
				Key: child, ResolvedRepo: "acme/widgets", Seq: 5, Type: "issue.updated", Status: "todo", Title: child, Parent: root, Rank: "B", HandedOver: true, DaemonActor: true,
			}, engine, admission); err != nil {
				t.Fatalf("apply the hand-over's event: %v", err)
			}
			drainFixtureRank(t, pool, admission, client, engine, admission)
			if got := read(); got.Tree != child || got.Generation != 2 || got.Phase != phase.Planning || got.Status != "in_progress" {
				t.Fatalf("child after the hand-over's event = %#v, want it unchanged", got)
			}
		})
	}
}

// A person's status move after the executor read the issue is caught by Dispatch's expected
// sequence under its row lock, on either hand-over write: the PATCH that adds the label, and the
// status write for a child a person already labelled. The outbox keeps the row for that transient
// conflict, then observes the person's status and drops the hand-over fence without overwriting it.
func TestAPersonMoveBetweenTheHandOverReadAndPatchStands(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		labels []string
	}{
		{name: "unlabelled: the hand-over PATCH"},
		{name: "already labelled: the hand-over's status write", labels: []string{"legion"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const root, child = "LEGION-207", "LEGION-208"
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			now := time.Now()
			// The hand-over row stands only once the root's linger has ended (workflow's lingerExpired),
			// so the deadline is the outbox's clock, not after it.
			until := now
			parent := root
			if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
				seed := func(issue record.Issue) error {
					_, err := seedIssueAt(ctx, tx, records, issue, issue.Phase)
					return err
				}
				for _, put := range []error{
					seed(record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: "LEGION", Title: root, Phase: phase.Done, Generation: 1, Status: "done", LingerUntil: &until}),
					seed(record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: "LEGION", Title: child, Parent: &parent, Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "B"}),
					records.PutHandover(context.Background(), tx, record.Handover{Issue: child, Tree: root, Generation: 1}),
				} {
					if put != nil {
						return put
					}
				}
				row, err := record.NewOutboxRow(child, record.HandOverStatusWrite("todo", "testing", root, 1), now)
				if err != nil {
					return err
				}
				return records.Enqueue(context.Background(), tx, row)
			}); err != nil {
				t.Fatalf("seed hand-over: %v", err)
			}
			client := &outboxDispatch{issue: dispatch.Issue{Key: child, Status: "testing", Labels: tc.labels, HandedOver: tc.labels != nil, LastSeq: 7}}
			client.handOverHook = func() error {
				client.issue.Status, client.issue.LastSeq = "backlog", 8
				return &dispatch.Error{Status: http.StatusConflict, Code: "ISSUE_CHANGED", Message: "issue changed"}
			}
			runner := &outbox{pool: pool, records: records, dispatchProject: "LEGION", dispatch: client, now: func() time.Time { return now }, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now }}
			if err := runner.RunOnce(context.Background()); err != nil {
				t.Fatalf("the sequence conflict is retried, not a tick failure: %v", err)
			}
			if rows := outboxRows(t, pool); rows != 1 {
				t.Fatalf("rows after the sequence conflict = %d, want the hand-over retained", rows)
			}
			client.handOverHook = nil
			runner.now = func() time.Time { return now.Add(time.Minute) }
			if err := runner.RunOnce(context.Background()); err != nil {
				t.Fatalf("observe the person's move: %v", err)
			}
			if rows := outboxRows(t, pool); rows != 0 {
				t.Fatalf("rows after the person's move = %d, want the hand-over finished", rows)
			}
			if len(client.handOvers) != 1 || len(client.statuses) != 0 {
				t.Fatalf("hand-over writes %v and unconditional status writes %v, want the one conditional attempt alone", client.handOvers, client.statuses)
			}
			if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
				handover, err := records.Handover(context.Background(), tx, child)
				if err != nil || handover != nil {
					t.Fatalf("hand-over fence after the person move = %#v, %v, want none", handover, err)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// A hand-over row only ever removes its own fence. A row from an earlier linger (a root that came
// back, then closed and lingered out again) still in the outbox meets the newer linger's fence on
// the same child. Whether Dispatch shows a person's move, or the newer fence is itself cancelled
// (its own row's to clear), the stale row finishes without deleting the newer fence.
func TestAStaleHandOverRowLeavesANewerLingersFence(t *testing.T) {
	t.Parallel()
	const root, child = "LEGION-207", "LEGION-208"
	for _, tc := range []struct {
		name      string
		shown     dispatch.Issue
		cancelled bool
	}{
		{name: "a person moved the child", shown: dispatch.Issue{Key: child, Status: "backlog"}},
		{name: "the newer fence is cancelled", shown: dispatch.Issue{Key: child, Status: "in_progress"}, cancelled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			// The hand-over row stands only once the root's linger has ended (workflow's lingerExpired).
			until := time.Now().Add(-time.Hour)
			parent := root
			if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
				seed := func(issue record.Issue) error {
					_, err := seedIssueAt(ctx, tx, records, issue, issue.Phase)
					return err
				}
				for _, put := range []error{
					seed(record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: "LEGION", Title: root, Phase: phase.Done, Generation: 2, Status: "done", LingerUntil: &until}),
					seed(record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: "LEGION", Title: child, Parent: &parent, Phase: phase.Planning, Generation: 1, Status: "in_progress", Rank: "B"}),
					records.PutHandover(context.Background(), tx, record.Handover{Issue: child, Tree: root, Generation: 2}),
					func() error {
						if !tc.cancelled {
							return nil
						}
						// A re-admission cancels the fence in the transaction that moves the root on
						// to its next generation with its linger cleared (admit's readmit and
						// endTreeGeneration).
						if err := seed(record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: "LEGION", Title: root, Phase: phase.Admitted, Generation: 3, Status: "todo", DispatchStatus: "todo", HandedOver: true}); err != nil {
							return err
						}
						return records.CancelTreeHandovers(context.Background(), tx, root, 2)
					}(),
				} {
					if put != nil {
						return put
					}
				}
				return nil
			}); err != nil {
				t.Fatalf("seed the newer linger's fence: %v", err)
			}
			client := &outboxDispatch{issue: tc.shown}
			stale := leasedOutboxRow(t, pool, records, mustOutboxRow(t, child, record.HandOverStatusWrite("todo", "in_progress", root, 1), time.Now()))
			if err := (&outbox{pool: pool, records: records, dispatch: client, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}).execute(context.Background(), stale); err != nil {
				t.Fatalf("execute the stale hand-over row: %v", err)
			}
			if len(client.handOvers) != 0 || len(client.statuses) != 0 {
				t.Fatalf("stale row wrote hand-overs %v and statuses %v, want none", client.handOvers, client.statuses)
			}
			if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
				fence, err := records.Handover(context.Background(), tx, child)
				if err != nil || fence == nil || fence.Generation != 2 || fence.Cancelled != tc.cancelled {
					t.Fatalf("newer linger's fence after the stale row = %#v, %v; want it left at generation 2 (cancelled %t)", fence, err, tc.cancelled)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// A hand-over Dispatch refuses permanently (the child is gone from Dispatch) never lands, so no
// admission ever consumes its fence. The refused row is finished as any refused status write is,
// and its fence goes with it in the same transaction: left behind, the fence would name the child's
// own tree as its Sandbox's home for good, and the orphan sweep would keep that Sandbox forever.
func TestAPermanentlyRefusedHandOverDropsItsFence(t *testing.T) {
	t.Parallel()
	const root, child = "LEGION-207", "LEGION-208"
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	// The hand-over row stands only once the root's linger has ended (workflow's lingerExpired).
	until := time.Now().Add(-time.Hour)
	parent := root
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		seed := func(issue record.Issue) error {
			_, err := seedIssueAt(ctx, tx, records, issue, issue.Phase)
			return err
		}
		for _, put := range []error{
			seed(record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: "LEGION", Title: root, Phase: phase.Done, Generation: 3, Status: "done", LingerUntil: &until}),
			seed(record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: "LEGION", Title: child, Parent: &parent, Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "B"}),
			records.PutHandover(ctx, tx, record.Handover{Issue: child, Tree: root, Generation: 3}),
		} {
			if put != nil {
				return put
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the hand-over: %v", err)
	}
	if home, err := st.IssueSandboxHome(ctx, "legion", child); err != nil || home != child {
		t.Fatalf("the child's Sandbox home while its hand-over is pending = %q, %v; want %s", home, err, child)
	}
	enqueueOutbox(t, pool, records, mustOutboxRow(t, child, record.HandOverStatusWrite("todo", "in_progress", root, 3), time.Now()))
	client := &outboxDispatch{issue: dispatch.Issue{Key: child, Status: "in_progress"}, handOverHook: func() error {
		return &dispatch.Error{Status: http.StatusNotFound, Code: "NOT_FOUND", Message: "issue not found"}
	}}
	runner := &outbox{pool: pool, records: records, dispatchProject: "LEGION", dispatch: client, now: time.Now, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run: %v", err)
	}
	if len(client.handOvers) != 1 || outboxRows(t, pool) != 0 {
		t.Fatalf("hand-over writes %v, %d rows left; want the one refused write and its row finished", client.handOvers, outboxRows(t, pool))
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		fence, err := records.Handover(ctx, tx, child)
		if err != nil || fence != nil {
			t.Fatalf("the fence after its refused hand-over = %#v, %v; want none", fence, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if home, err := st.IssueSandboxHome(ctx, "legion", child); err != nil || home == child {
		t.Fatalf("the child's Sandbox home after its refused hand-over = %q, %v; want it no longer its own tree", home, err)
	}
}

// A done write with a reason posts the reason on the issue before it writes the status, so the
// reason is there before the close, and no status is written until the message posts.
// The message is the row's own, under its marker, so a retry after a failed status write finds it
// and posts none.
func TestADoneWriteWithAReasonPostsItFirstAndOnce(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-208", record.OrdinaryStatusWrite("done", "in_progress", "Closed by its architect before its first phase: no change"), time.Now()))
	client := &outboxDispatch{issue: dispatch.Issue{Key: row.Issue, Status: "in_progress"}, postErr: errors.New("Dispatch refused the message")}
	runner := &outbox{pool: pool, records: records, dispatch: client, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}

	if err := runner.execute(context.Background(), row); err == nil || !strings.Contains(err.Error(), "refused the message") {
		t.Fatalf("first attempt = %v, want the message's failure", err)
	}
	if len(client.statuses) != 0 {
		t.Fatalf("status writes %v after the message failed, want none", client.statuses)
	}

	client.postErr, client.statusErr = nil, errors.New("Dispatch refused the status")
	if err := runner.execute(context.Background(), row); err == nil || !strings.Contains(err.Error(), "refused the status") {
		t.Fatalf("second attempt = %v, want the status write's failure", err)
	}
	posted := fmt.Sprintf("Closed by its architect before its first phase: no change\n\n<!-- legion-outbox:%d -->", row.ID)
	if len(client.messages) != 2 || client.messages[1] != posted {
		t.Fatalf("messages %q, want the reason under the row's marker", client.messages)
	}

	client.bodies, client.statusErr = []string{posted}, nil
	if err := runner.execute(context.Background(), row); err != nil {
		t.Fatalf("third attempt: %v", err)
	}
	if len(client.messages) != 2 || fmt.Sprint(client.statuses) != "[done done]" {
		t.Fatalf("messages %q, statuses %v; want no second post and the done write retried", client.messages, client.statuses)
	}
}

// A workflow move that nothing else on Dispatch explains, here a worker's backward move, carries
// its reason on an ordinary row (workflow's moveReason): the runner posts it on the issue, under
// the row's marker, before it moves the issue, as it does a done write's.
func TestAWorkflowMoveWithAReasonPostsItBeforeItMovesTheIssue(t *testing.T) {
	t.Parallel()
	reason := "Legion moved this issue from testing back to implementing at the tester's request: the fix does not cover the empty list."
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-208", record.OrdinaryStatusWrite("in_progress", "testing", reason), time.Now()))
	client := &outboxDispatch{issue: dispatch.Issue{Key: row.Issue, Status: "testing"}, postErr: errors.New("Dispatch refused the message")}
	runner := &outbox{pool: pool, records: records, dispatch: client, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}

	if err := runner.execute(context.Background(), row); err == nil || !strings.Contains(err.Error(), "refused the message") {
		t.Fatalf("first attempt = %v, want the message's failure", err)
	}
	if len(client.statuses) != 0 {
		t.Fatalf("status writes %v after the reason failed to post, want none: the reason goes on the issue first", client.statuses)
	}

	client.postErr = nil
	if err := runner.execute(context.Background(), row); err != nil {
		t.Fatalf("second attempt: %v", err)
	}
	if want := fmt.Sprintf("%s\n\n<!-- legion-outbox:%d -->", reason, row.ID); len(client.messages) != 2 || client.messages[1] != want {
		t.Fatalf("messages %q, want the reason posted again under the row's marker", client.messages)
	}
	if fmt.Sprint(client.statuses) != "[in_progress]" {
		t.Fatalf("statuses %v, want the one move to in_progress once its reason is on the issue", client.statuses)
	}
}

func TestOutboxMessagePostsItsMarkerAndReturnsReadFailure(t *testing.T) {
	t.Parallel()
	row := mustOutboxRow(t, "LEGION-208", record.MessagePost{Body: "Dispatch message."}, time.Now())
	row.ID = 55
	client := &outboxDispatch{}

	if err := (&outbox{dispatch: client, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}).execute(context.Background(), row); err != nil {
		t.Fatalf("execute message post: %v", err)
	}
	if got := client.messages; len(got) != 1 || got[0] != "Dispatch message.\n\n<!-- legion-outbox:55 -->" {
		t.Fatalf("messages = %#v, want marker-appended post", got)
	}

	client.messageReadErr = errors.New("event history unavailable")
	if err := (&outbox{dispatch: client, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}).execute(context.Background(), row); err == nil || !strings.Contains(err.Error(), "event history unavailable") {
		t.Fatalf("message read failure = %v, want event history failure", err)
	}
}

// artifactDispatch is outboxDispatch with the issue's documents: the slugs of those the artifact
// read answers (slugsErr in their place when set), each upload it took, and what an upload
// answers: uploadErr, or the slug filedAs names, or else the name, which it then lists as Dispatch
// would.
type artifactDispatch struct {
	*outboxDispatch
	slugs     []string
	slugsErr  error
	uploads   []record.MessageArtifact
	uploadErr error
	filedAs   string
}

func (d *artifactDispatch) Artifacts(context.Context, string) ([]dispatch.Artifact, error) {
	if d.slugsErr != nil {
		return nil, d.slugsErr
	}
	artifacts := make([]dispatch.Artifact, len(d.slugs))
	for i, slug := range d.slugs {
		artifacts[i] = dispatch.Artifact{Slug: slug}
	}
	return artifacts, nil
}
func (d *artifactDispatch) UploadArtifact(_ context.Context, _, name, content string) (string, error) {
	d.uploads = append(d.uploads, record.MessageArtifact{Name: name, Content: content})
	if d.uploadErr != nil {
		return "", d.uploadErr
	}
	slug := cmp.Or(d.filedAs, name)
	d.slugs = append(d.slugs, slug)
	return slug, nil
}

// rescueListRow is a message row whose body links its own document: the row an older daemon's
// rescue message queued, the one producer of MessagePost.Artifact a database can still hold.
func rescueListRow(t *testing.T) (record.OutboxRow, record.MessageArtifact) {
	t.Helper()
	document := record.MessageArtifact{Name: "rescue-pod-9d3f0c7a", Content: "```\nbranch: legion/LEGION-208-rescue\n```\n"}
	row := mustOutboxRow(t, "LEGION-208", record.MessagePost{Body: "The full list is in this document: dispatch://LEGION-208/artifact/rescue-pod-9d3f0c7a", Artifact: &document}, time.Now())
	row.ID = 61
	return row, document
}

// A message that links a document puts it on the issue before it posts, so the link never names
// a document that is not there. The upload is made only where the issue holds no document of
// that name: a row whose post failed after its upload runs again and posts, with no second
// version of the document, and a row whose document is already there uploads nothing.
func TestAMessagePutsItsDocumentOnTheIssueOnceBeforeItPosts(t *testing.T) {
	t.Parallel()
	row, document := rescueListRow(t)
	posted := "The full list is in this document: dispatch://LEGION-208/artifact/rescue-pod-9d3f0c7a\n\n<!-- legion-outbox:61 -->"

	client := &artifactDispatch{outboxDispatch: &outboxDispatch{postErr: &dispatch.Error{Status: http.StatusServiceUnavailable, Code: "UNAVAILABLE", Message: "Dispatch is down"}}}
	runner := &outbox{dispatch: client, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	if err := runner.execute(context.Background(), row); err == nil || permanentRefusal(row, err) {
		t.Fatalf("a post Dispatch failed = %v, want a failure the row runs again on", err)
	}
	if !reflect.DeepEqual(client.uploads, []record.MessageArtifact{document}) {
		t.Fatalf("uploads = %+v, want the row's document once, before the post", client.uploads)
	}
	client.postErr = nil
	if err := runner.execute(context.Background(), row); err != nil {
		t.Fatalf("the row's second run: %v", err)
	}
	if len(client.uploads) != 1 {
		t.Fatalf("uploads = %d after the row ran again, want the one upload: a second would write the document a second version", len(client.uploads))
	}
	if want := []string{posted, posted}; !slices.Equal(client.messages, want) {
		t.Fatalf("posts = %q, want the failed post and the one that went through, each the body and its marker alone", client.messages)
	}

	there := &artifactDispatch{outboxDispatch: &outboxDispatch{}, slugs: []string{"plan-md", document.Name}}
	if err := (&outbox{dispatch: there, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}).execute(context.Background(), row); err != nil {
		t.Fatalf("a row whose document is already there: %v", err)
	}
	if len(there.uploads) != 0 || !slices.Equal(there.messages, []string{posted}) {
		t.Fatalf("uploads %+v and posts %q, want no upload and the one post", there.uploads, there.messages)
	}
}

// A document Dispatch refuses the same way on every run costs the message nothing: the message is
// posted with one more sentence, which says Dispatch refused the full list and gives its status
// and code, and the refusal is logged. The message may be the issue's one word on what its
// document lists, so it always posts (dispatch://INFRA-2704).
func TestAMessageWhoseDocumentDispatchRefusesStillPostsAndSaysSo(t *testing.T) {
	t.Parallel()
	const line = "outbox Dispatch message's document refused by Dispatch; the message is posted and says so"
	row, _ := rescueListRow(t)
	for _, tc := range []struct {
		name     string
		client   *artifactDispatch
		uploaded int
	}{
		{name: "the upload refused", uploaded: 1, client: &artifactDispatch{outboxDispatch: &outboxDispatch{},
			uploadErr: &dispatch.Error{Status: http.StatusRequestEntityTooLarge, Code: "CAP_EXCEEDED", Message: "a markdown document is at most 1 MiB"}}},
		{name: "the read of the issue's documents refused", client: &artifactDispatch{outboxDispatch: &outboxDispatch{},
			slugsErr: &dispatch.Error{Status: http.StatusRequestEntityTooLarge, Code: "CAP_EXCEEDED", Message: "a markdown document is at most 1 MiB"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			runner := &outbox{dispatch: tc.client, log: slog.New(slog.NewJSONHandler(&logs, nil)), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
			if err := runner.execute(context.Background(), row); err != nil {
				t.Fatalf("execute: %v, want the message posted", err)
			}
			want := "The full list is in this document: dispatch://LEGION-208/artifact/rescue-pod-9d3f0c7a\n\n" +
				"Dispatch refused the full list that this message links, with status 413 and code CAP_EXCEEDED.\n\n<!-- legion-outbox:61 -->"
			if !slices.Equal(tc.client.messages, []string{want}) || len(tc.client.uploads) != tc.uploaded {
				t.Fatalf("posts %q after %d uploads, want one post that says Dispatch refused the list, after %d", tc.client.messages, len(tc.client.uploads), tc.uploaded)
			}
			lines := loggedLines(t, logs.String(), line)
			if len(lines) != 1 || lines[0]["artifact"] != "rescue-pod-9d3f0c7a" || lines[0]["code"] != "CAP_EXCEEDED" {
				t.Fatalf("logged %v, want one line naming the document and Dispatch's code:\n%s", lines, logs.String())
			}
		})
	}
}

// An upload that fails for any reason but a refusal, and an upload Dispatch filed under another
// slug than the link names, fail the run: nothing is posted, and the row runs again rather than
// being finished refused.
func TestAMessageWhoseDocumentIsNotOnTheIssueIsLeftToRunAgain(t *testing.T) {
	t.Parallel()
	row, document := rescueListRow(t)
	for _, tc := range []struct {
		name   string
		client *artifactDispatch
		want   string
	}{
		{name: "Dispatch down", want: "Dispatch is down", client: &artifactDispatch{outboxDispatch: &outboxDispatch{},
			uploadErr: &dispatch.Error{Status: http.StatusServiceUnavailable, Code: "UNAVAILABLE", Message: "Dispatch is down"}}},
		{name: "no answer", want: "connection refused", client: &artifactDispatch{outboxDispatch: &outboxDispatch{},
			uploadErr: &dispatch.TransientError{Err: errors.New("dial tcp: connection refused")}}},
		{name: "a credential Dispatch did not take", want: "token expired", client: &artifactDispatch{outboxDispatch: &outboxDispatch{},
			slugsErr: &dispatch.Error{Status: http.StatusUnauthorized, Code: "UNAUTHORIZED", Message: "token expired"}}},
		{name: "filed under another slug", want: "filed it under rescue-pod-9d3f0c7a-2", client: &artifactDispatch{outboxDispatch: &outboxDispatch{},
			filedAs: "rescue-pod-9d3f0c7a-2"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := (&outbox{dispatch: tc.client, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}).execute(context.Background(), row)
			if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), document.Name) {
				t.Fatalf("execute = %v, want a failure naming the document and %q", err, tc.want)
			}
			if permanentRefusal(row, err) {
				t.Fatalf("execute = %v is finished refused, want the row run again", err)
			}
			if len(tc.client.messages) != 0 {
				t.Fatalf("posts = %q, want none before the document is on the issue", tc.client.messages)
			}
		})
	}
}

// A Dispatch message post Dispatch refuses the same way on every attempt — one block of the body
// over Dispatch's own block bound — is finished refused with its architect's notice, as a refused
// status write is, rather than retried on a backoff for ever with nobody told. An outage is no
// refusal and still retries.
func TestAMessagePostDispatchRefusesIsFinishedAndItsArchitectTold(t *testing.T) {
	t.Parallel()
	row := mustOutboxRow(t, "LEGION-208", record.MessagePost{Body: "READY #42 at head\n\nthe rest of the packet"}, time.Now())
	refusal := &dispatch.Error{Status: http.StatusBadRequest, Code: "CAP_EXCEEDED",
		Message: "body block 2 (paragraph) is 1 characters over the 32000-character block limit (32001/32000)"}
	if !permanentRefusal(row, fmt.Errorf("post Dispatch message for LEGION-208: %w", refusal)) {
		t.Fatal("a CAP_EXCEEDED post is retried, want it finished refused")
	}
	outage := &dispatch.Error{Status: http.StatusServiceUnavailable, Code: "UNAVAILABLE", Message: "Dispatch is down"}
	if permanentRefusal(row, fmt.Errorf("post Dispatch message for LEGION-208: %w", outage)) {
		t.Fatal("a 503 post is finished refused, want it retried")
	}
	notice := messagePostRefused("LEGION-208", record.MessagePost{Body: "READY #42 at head\n\nthe rest of the packet"}, refusal)
	if notice.Kind != "message-refused" || notice.Role != claim.RoleArchitect ||
		!strings.Contains(notice.Reason, "LEGION-208") || !strings.Contains(notice.Reason, "READY #42 at head") ||
		strings.Contains(notice.Reason, "the rest of the packet") || !strings.Contains(notice.Reason, refusal.Error()) {
		t.Fatalf("the notice = %+v, want message-refused to the architect naming the issue, the first line alone and Dispatch's refusal", notice)
	}
}

// A done write posts its reason as a message before it writes the status, and Dispatch refuses a
// body past its own bounds on every attempt. The row finishes, and the status is written all the
// same: it is what the issue's lifecycle stands on, and the daemon's own record already reads
// done. The architect is told what Dispatch refused, that the status stands, and how the reason
// began, since the reason is on no issue and nothing else would say so.
func TestAStatusWriteWhoseReasonDispatchRefusesStillSetsTheStatusAndTellsTheArchitect(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	now := time.Now().UTC()
	const reason = "Closed by its architect before its first phase: the human decided no change.\nThe rest of the reason."
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-208",
		record.OrdinaryStatusWrite("done", "in_progress", reason), now))
	refusal := &dispatch.Error{Status: http.StatusBadRequest, Code: "CAP_EXCEEDED",
		Message: "body block 1 (paragraph) is 1 characters over the 32000-character block limit (32001/32000)"}
	client := &outboxDispatch{issue: dispatch.Issue{Key: "LEGION-208", Status: "in_progress"}, postErr: refusal}
	runner := &outbox{
		dispatchProject: "LEGION", log: quietLogger(),
		pool: pool, records: records, dispatch: client,
		now:           func() time.Time { return now },
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now },
	}

	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the outbox: %v", err)
	}

	if fmt.Sprint(client.statuses) != "[done]" {
		t.Fatalf("statuses written = %v, want done written though its reason was refused", client.statuses)
	}
	var kind string
	var payload []byte
	if err := pool.QueryRow(context.Background(), "select kind, payload from outbox where "+notStateRows).Scan(&kind, &payload); err != nil {
		t.Fatalf("read the row left behind: %v", err)
	}
	if kind != string(record.OutboxKindNotice) {
		t.Fatalf("the one row left is a %s row, want the status row finished and its architect's notice in its place", kind)
	}
	var notice record.Notice
	if err := json.Unmarshal(payload, &notice); err != nil {
		t.Fatalf("decode the notice: %v", err)
	}
	if notice.Kind != "message-refused" || notice.Role != claim.RoleArchitect ||
		!strings.Contains(notice.Reason, "The status done was set on the issue all the same") ||
		!strings.Contains(notice.Reason, "Closed by its architect before its first phase: the human decided no change.") ||
		strings.Contains(notice.Reason, "The rest of the reason.") ||
		!strings.Contains(notice.Reason, refusal.Error()) {
		t.Fatalf("the notice = %+v, want it naming the status it set, the reason's first line alone and Dispatch's refusal", notice)
	}
}

// The status Dispatch itself refuses is set by nothing: the issue keeps the status it has while
// the daemon's record reads the one the row wrote, and the architect is told that the two
// disagree from here on.
func TestAStatusWriteDispatchRefusesTellsTheArchitectTheStatusDidNotLand(t *testing.T) {
	t.Parallel()
	refusal := &dispatch.Error{Status: http.StatusBadRequest, Code: "INVALID_STATUS", Message: "no such status"}
	notice := statusWriteRefused("LEGION-208", record.OrdinaryStatusWrite("done", "", ""),
		fmt.Errorf("set Dispatch issue LEGION-208 to done: %w", refusal), statusWrites{})
	if notice.Kind != "message-refused" || notice.Role != claim.RoleArchitect ||
		!strings.Contains(notice.Reason, "The status done is not set, so the issue keeps the status it has") ||
		!strings.Contains(notice.Reason, "the daemon's own record reads done") {
		t.Fatalf("the notice = %+v, want it saying the status did not land and that the record disagrees", notice)
	}
	if strings.Contains(notice.Reason, "begins") {
		t.Fatalf("the notice = %+v, want no reason quoted for a write that carried none", notice)
	}
}

// A status Dispatch refuses for good after the reason beside it posted leaves the reason on the
// issue and the status unwritten, so the architect is told two things the other outcomes do not
// say: that the reason is there already, which nobody should post a second time, and that the
// issue keeps its old status while the daemon's record reads the new one, a disagreement no
// retry of the daemon's will settle.
func TestAStatusRefusedAfterItsReasonPostedTellsTheArchitectTheReasonStands(t *testing.T) {
	t.Parallel()
	const reason = "Closed by its architect before its first phase: the human decided no change."
	refusal := &dispatch.Error{Status: http.StatusNotFound, Code: "ISSUE_NOT_FOUND", Message: "no such issue"}
	notice := statusWriteRefused("LEGION-208", record.OrdinaryStatusWrite("done", "", reason),
		fmt.Errorf("set Dispatch issue LEGION-208 to done: %w", refusal), statusWrites{reason: true})
	if notice.Kind != "message-refused" || notice.Role != claim.RoleArchitect ||
		!strings.Contains(notice.Reason, "The status done is not set") ||
		!strings.Contains(notice.Reason, "the daemon's own record reads done") {
		t.Fatalf("the notice = %+v, want it saying the status did not land and that the record and Dispatch disagree", notice)
	}
	if !strings.Contains(notice.Reason, "is on the issue already") || strings.Contains(notice.Reason, "is on no issue") {
		t.Fatalf("the notice = %+v, want it saying the reason posted beside the status is on the issue", notice)
	}
}

// The status of a row whose reason Dispatch refused for good is written by the row itself, so
// Dispatch failing that write at that moment costs nothing: the failure is no refusal, the row
// goes back to the outbox on its backoff, and its next run posts the reason again (refused
// again), writes the status, and finishes the row with its architect's notice. Written once
// inside the finish, a 5xx at that moment would leave the issue at the status it had while the
// daemon's record read done, with nobody told.
func TestAStatusWriteRetriesUntilTheStatusLandsAfterItsReasonIsRefused(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	now := time.Now().UTC()
	const reason = "Closed by its architect before its first phase: the human decided no change."
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-208",
		record.OrdinaryStatusWrite("done", "in_progress", reason), now))
	refusal := &dispatch.Error{Status: http.StatusBadRequest, Code: "CAP_EXCEEDED",
		Message: "body block 1 (paragraph) is 1 characters over the 32000-character block limit (32001/32000)"}
	outage := &dispatch.Error{Status: http.StatusServiceUnavailable, Code: "UNAVAILABLE", Message: "Dispatch is down"}
	client := &outboxDispatch{issue: dispatch.Issue{Key: "LEGION-208", Status: "in_progress"}, postErr: refusal, statusErr: outage}
	runner := &outbox{
		dispatchProject: "LEGION", log: quietLogger(),
		pool: pool, records: records, dispatch: client,
		now:           func() time.Time { return now },
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now },
	}

	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the outbox: %v", err)
	}
	if fmt.Sprint(client.statuses) != "[done]" {
		t.Fatalf("statuses written = %v, want the one attempt the first run made", client.statuses)
	}
	var kind string
	var attempts int
	if err := pool.QueryRow(context.Background(), "select kind, attempts from outbox where "+notStateRows).Scan(&kind, &attempts); err != nil {
		t.Fatalf("read the row after the failed status write: %v", err)
	}
	if kind != string(record.OutboxKindDispatchStatus) || attempts != 1 {
		t.Fatalf("the one row is a %s row on attempt %d, want the status row back in the outbox after one attempt", kind, attempts)
	}

	// Dispatch takes the status on the row's next run, and the row finishes refused with the
	// architect's notice in its place: the status it set, and the reason that is on no issue.
	client.statusErr = nil
	now = now.Add(time.Hour)
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the outbox again: %v", err)
	}
	if fmt.Sprint(client.statuses) != "[done done]" {
		t.Fatalf("statuses written = %v, want the retry's write after the first attempt failed", client.statuses)
	}
	var payload []byte
	if err := pool.QueryRow(context.Background(), "select kind, payload from outbox where "+notStateRows).Scan(&kind, &payload); err != nil {
		t.Fatalf("read the row left behind: %v", err)
	}
	if kind != string(record.OutboxKindNotice) {
		t.Fatalf("the one row left is a %s row, want the status row finished and its architect's notice in its place", kind)
	}
	var notice record.Notice
	if err := json.Unmarshal(payload, &notice); err != nil {
		t.Fatalf("decode the notice: %v", err)
	}
	if !strings.Contains(notice.Reason, "The status done was set on the issue all the same") ||
		!strings.Contains(notice.Reason, refusal.Error()) {
		t.Fatalf("the notice = %+v, want it naming the status it set and Dispatch's refusal of the reason", notice)
	}
}

// A status write Dispatch takes and commits can still answer a failure — a timeout, a reset —
// and the row, which records nothing of itself until it finishes, retries. Its next run finds
// the issue already at the status it writes, so there is no second status write to make; the
// reason beside it is the write still outstanding, and the run that ends the row posts it. A run
// that returned at the status it found would finish the row as a write that went through, with
// the close reason on no issue and its architect never told.
func TestAStatusWriteWhoseAnswerWasLostStillTellsTheArchitectItsRefusedReason(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	now := time.Now().UTC()
	const reason = "Closed by its architect before its first phase: the human decided no change."
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-208",
		record.OrdinaryStatusWrite("done", "in_progress", reason), now))
	refusal := &dispatch.Error{Status: http.StatusBadRequest, Code: "CAP_EXCEEDED",
		Message: "body block 1 (paragraph) is 1 characters over the 32000-character block limit (32001/32000)"}
	lost := &dispatch.Error{Status: http.StatusServiceUnavailable, Code: "UNAVAILABLE", Message: "Dispatch is down"}
	// Dispatch takes the first run's status write (statusApplied) and answers the outage all the
	// same, so the row retries against an issue that already reads done.
	client := &outboxDispatch{issue: dispatch.Issue{Key: "LEGION-208", Status: "in_progress"},
		postErr: refusal, statusErr: lost, statusApplied: true}
	runner := &outbox{
		dispatchProject: "LEGION", log: quietLogger(),
		pool: pool, records: records, dispatch: client,
		now:           func() time.Time { return now },
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now },
	}

	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the outbox: %v", err)
	}
	if fmt.Sprint(client.statuses) != "[done]" || client.issue.Status != "done" {
		t.Fatalf("statuses written = %v and the issue reads %s; want the write Dispatch took before it answered the outage",
			client.statuses, client.issue.Status)
	}

	now = now.Add(time.Hour)
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the outbox again: %v", err)
	}
	if fmt.Sprint(client.statuses) != "[done]" {
		t.Fatalf("statuses written = %v, want no second write of the status Dispatch already holds", client.statuses)
	}
	if len(client.messages) != 2 {
		t.Fatalf("messages %q, want the reason attempted again on the run that ends the row", client.messages)
	}
	var kind string
	var payload []byte
	if err := pool.QueryRow(context.Background(), "select kind, payload from outbox where "+notStateRows).Scan(&kind, &payload); err != nil {
		t.Fatalf("read the row left behind: %v", err)
	}
	if kind != string(record.OutboxKindNotice) {
		t.Fatalf("the one row left is a %s row, want the status row finished and its architect's notice in its place", kind)
	}
	var notice record.Notice
	if err := json.Unmarshal(payload, &notice); err != nil {
		t.Fatalf("decode the notice: %v", err)
	}
	if notice.Kind != "message-refused" || notice.Role != claim.RoleArchitect ||
		!strings.Contains(notice.Reason, "The status done was set on the issue all the same") ||
		!strings.Contains(notice.Reason, reason) || !strings.Contains(notice.Reason, refusal.Error()) {
		t.Fatalf("the notice = %+v, want it naming the status that stands, the refused reason and Dispatch's refusal", notice)
	}
}

// A controller notice row goes to the role topic of the daemon's own project's controller, once
// the registered controller session holds that role live, and to no issue topic, under the row's
// own key, as the Notice it is.
func TestOutboxControllerNoticeGoesToTheControllersRoleTopicAlone(t *testing.T) {
	t.Parallel()
	row := mustOutboxRow(t, "LEGION-2", record.ControllerNotice{Kind: "held", Role: claim.RolePlanner, Phase: phase.Planning}, time.Now())
	row.ID, row.CreatedAt = 57, time.Date(2026, 12, 19, 8, 0, 0, 123456000, time.UTC)
	pool := isolatedOutboxPool(t)
	registerProjectControllerAs(t, pool.Config().ConnString(), "legion", "ses_controller")
	publisher := &outboxPublisher{}
	publisher.holds(legionController, "ses_controller")

	if err := (&outbox{project: "legion", dispatchProject: "LEGION", pool: pool, records: record.NewStore(), notices: publisher, now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}).execute(context.Background(), row); err != nil {
		t.Fatalf("execute controller notice: %v", err)
	}
	if got := publisher.topics(); fmt.Sprint(got) != "["+controllerRoleTopic+"]" {
		t.Fatalf("controller notice topics = %v, want the controller's role topic alone", got)
	}
	if got, want := publisher.keys(), []string{record.OutboxPublishKey(57, row.CreatedAt)}; !reflect.DeepEqual(got, want) {
		t.Fatalf("controller notice keys = %v, want the row's own key, %v", got, want)
	}
	if got, want := publisher.payloads()[0], (record.Notice{Kind: "held", Role: claim.RolePlanner, Phase: phase.Planning}); !reflect.DeepEqual(got, want) {
		t.Fatalf("controller notice payload = %+v, want the notice %+v", got, want)
	}
}

func TestOutboxNoticeReturnsPublisherFailure(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	putOutboxIssue(t, pool, records, record.Issue{Key: "LEGION-2", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-2", Title: "Root", Phase: phase.Planning, Generation: 1, Status: "in_progress"})
	row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-2", record.Notice{Kind: "held", Role: claim.RolePlanner, Phase: phase.Planning}, time.Now()))
	publisher := &outboxPublisher{err: errors.New("listener unavailable")}
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())

	if err := (&outbox{pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}).execute(context.Background(), row); err == nil || !strings.Contains(err.Error(), "listener unavailable") {
		t.Fatalf("notice failure = %v, want listener failure", err)
	}
}

// A role holder the listener calls unresponsive still holds the role: its session is past the live
// window and inside the gone horizon, so the message is kept and retried on the row's backoff
// rather than dropped as a message to a role nobody holds (dispatch://INFRA-392). The refusal comes
// from a listener answering as the real one does, since what the message's fate turns on is how
// that body is read.
func TestOutboxRoleMessageKeptForAnUnresponsiveHolder(t *testing.T) {
	t.Parallel()
	row := mustOutboxRow(t, "LEGION-2", record.RoleMessage{Role: "implementer", Body: "CI settled at head"}, time.Now())
	row.ID = 61
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"error":"role implementer holder ses_impl lapsed; claim retained","reason":"holder_lapsed",`+
			`"holder":"ses_impl","holder_state":"unresponsive","last_seen":1,"claim_released":false}`)
	}))
	defer server.Close()
	client := &outboxDispatch{}
	runner := &outbox{notices: notify.New(server.URL, ""), dispatch: client, now: func() time.Time { return time.Date(2026, 9, 25, 3, 4, 5, 0, time.UTC) }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return time.Date(2026, 9, 25, 3, 4, 5, 0, time.UTC) }}

	if err := runner.execute(context.Background(), row); !errors.Is(err, notify.ErrHolderUnresponsive) {
		t.Fatalf("execute = %v, want the message kept for an unresponsive holder", err)
	}
	if len(client.messages) != 0 {
		t.Fatalf("Dispatch messages = %q, want none while the role's holder is only unresponsive", client.messages)
	}
}

// A role whose holder does not advertise the message's delivery mode (403 capability) refuses
// every attempt until another session holds the role, and the listener's own NATS grant denies
// every forward (403 with no reason) until an operator changes it, as a role with no holder does:
// the row is done either way, since the message reports a moment that has passed by then. A holder
// that did not confirm the message in time (504 receipt_timeout or delivery_failed) is retried.
func TestOutboxRoleMessageAnswersOfTheConfirmedPublishRoute(t *testing.T) {
	t.Parallel()
	row := mustOutboxRow(t, "LEGION-2", record.RoleMessage{Role: "implementer", Body: "CI settled at head"}, time.Now())
	row.ID = 59
	publisher := &outboxPublisher{err: fmt.Errorf(`publish notice to notifications.role.implementer: listener returned 403 Forbidden: {"reason":"capability","holder":"ses_impl"}: %w`,
		notify.ErrRefusedByHolder{Holder: "ses_impl"})}
	client := &outboxDispatch{}
	runner := &outbox{log: quietLogger(), notices: publisher, dispatch: client, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}

	if err := runner.execute(context.Background(), row); err != nil {
		t.Fatalf("execute a role message its holder refused: %v", err)
	}
	const denial = `envoy: the message bus denied the publish under this listener's own permissions: bus: NATS denied the publish to "notifications.agent.ses_impl"`
	publisher.err = fmt.Errorf(`publish notice to notifications.role.implementer: listener returned 403 Forbidden: {"error":%q}: %w`, denial, notify.ErrPublishDenied{Message: denial})
	if err := runner.execute(context.Background(), row); err != nil {
		t.Fatalf("execute a role message the listener was denied: %v", err)
	}
	for _, reason := range []string{notify.ReasonReceiptTimeout, notify.ReasonDeliveryFailed} {
		publisher.err = fmt.Errorf("publish notice to notifications.role.implementer: listener returned 504 Gateway Timeout: %w", notify.ErrNotDelivered{Reason: reason, Holder: "ses_impl"})
		var notDelivered notify.ErrNotDelivered
		if err := runner.execute(context.Background(), row); !errors.As(err, &notDelivered) || notDelivered.Reason != reason {
			t.Fatalf("a role message answered %s = %v, want the answer as a failure, retried", reason, err)
		}
	}
	if got := client.messages; len(got) != 0 {
		t.Fatalf("Dispatch messages = %q, want none: a role message posts nothing to the issue", got)
	}
}

// The listener counts a message's size before it resolves the message's role, so a role message
// too large for NATS to take whole meets the listener's own 413 whether or not anyone holds the
// role. That 413, and the listener's own 400, refuse the message itself (notify.ErrMessageRefused),
// which the listener answers the same way however often the message is sent, so the row ends
// (permanentRefusal) rather than retrying it on its backoff for ever. Each answer comes from a
// listener answering as the real one does (listenerStandIn) and is read by the real publisher
// (notify.HTTPPublisher), and the row's fate is what settle does with execute's answer. The
// controls: the 404 of a role nobody holds still ends the row, finished rather than refused, and a
// 503 the bus did not answer is still retried.
func TestOutboxRoleMessageTheListenerRefusesForItsSizeEnds(t *testing.T) {
	t.Parallel()
	row := mustOutboxRow(t, "LEGION-2", record.RoleMessage{Role: "implementer", Body: "CI settled at head"}, time.Now())
	row.ID = 62
	// fate is what settle does with a run's answer: finish the row, finish it refused, or retry it.
	fate := func(err error) string {
		switch {
		case err == nil:
			return "finished"
		case permanentRefusal(row, err):
			return "finished refused"
		default:
			return "retried"
		}
	}
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{"the listener's 413 for a message past the max payload", http.StatusRequestEntityTooLarge, listenerTooLarge, "finished refused"},
		{"the listener's 400 for a required field", http.StatusBadRequest, listenerFieldRequired, "finished refused"},
		{"control: the 404 of a role nobody holds", http.StatusNotFound, listenerNoHolder, "finished"},
		{"control: the 503 of a bus that did not answer", http.StatusServiceUnavailable, listenerBusDown, "retried"},
	} {
		listener := newListenerStandIn(t, tc.status, tc.body)
		runner := &outbox{log: quietLogger(), notices: listener.publisher, dispatch: &outboxDispatch{}, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
		err := runner.execute(context.Background(), row)
		if got := fate(err); got != tc.want {
			t.Errorf("a role message answered %s: %s (%v), want %s", tc.name, got, err, tc.want)
		}
	}
}

// A role message that a project's pause held for the role it stopped (record.OutboxRow.HeldByPause,
// heldMessageOwed) and a merge-conflict notice (record.RoleMessage.Conflict, conflictRoleMessage)
// each wait on the listener's 404 for a role nobody holds, where a plain role message ends there:
// the held message is owed to a role that is coming back, and the conflict notice to the session of
// the phase owner's launch (deliverHeld). Neither wait covers the listener's refusal of the message
// itself, its own 413 for a message past the max payload, which it answers the same way however
// often the message is sent: the run's error is that refusal (notify.ErrMessageRefused) and no wait,
// and settle finishes the row at that run (permanentRefusal, finishRefused), where a wait would hold
// it on its backoff for ever. Each row is queued on Postgres as its kind's own tests queue it
// (queuePauseHeldRoleMessage, queueConflictNotice), claimed as a lane claims it (claimedRow), and
// run as runRow runs it: execute, then settle with execute's answer. Each answer comes from a
// listener answering as the real one does (listenerStandIn) and is read by the real publisher
// (notify.HTTPPublisher). The controls are the 404s: each is a wait, the rule of both kinds for a
// role nobody holds, so the row is kept for its next attempt.
func TestOutboxRoleMessageThatWaitsOnANoHolderEndsOnTheListenersRefusal(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, held := range []struct {
		name  string
		queue func(t *testing.T, listener *listenerStandIn) (*outbox, int64, string)
	}{
		{"a role message a pause held for the role it stopped", queuePauseHeldRoleMessage},
		{"a merge-conflict notice", queueConflictNotice},
	} {
		for _, answer := range []struct {
			name    string
			status  int
			body    string
			refused bool
		}{
			{"the listener's 413 for a message past the max payload", http.StatusRequestEntityTooLarge, listenerTooLarge, true},
			{"control: the listener's 404 for a role nobody holds", http.StatusNotFound, listenerNoHolder, false},
		} {
			t.Run(held.name+", "+answer.name, func(t *testing.T) {
				listener := newListenerStandIn(t, answer.status, answer.body)
				runner, id, topic := held.queue(t, listener)
				row := claimedRow(t, runner, id)

				err := runner.execute(ctx, row)
				waits, permanent := errors.Is(err, wait.ErrWaiting), permanentRefusal(row, err)
				runner.settle(ctx, row, err)

				if published := listener.publishes(); len(published) != 1 || published[0].Topic != topic {
					t.Fatalf("UNKNOWN: publishes = %+v, want the row's one publish to %s, so the listener's answer was met", published, topic)
				}
				_, kept := outboxRowOf(t, runner.pool, id)
				if answer.refused {
					var refused notify.ErrMessageRefused
					if !errors.As(err, &refused) || refused.Status != answer.status || waits || !permanent || kept {
						t.Fatalf("the run = %v (a wait: %t, refused for good: %t), row kept: %t; want the listener's %d refusal of the message itself, no wait, and the row finished at this run",
							err, waits, permanent, kept, answer.status)
					}
					return
				}
				if !errors.Is(err, notify.ErrNoHolder) || !waits || permanent || !kept {
					t.Fatalf("the run = %v (a wait: %t, refused for good: %t), row kept: %t; want a wait on the role nobody holds and the row kept for its next attempt",
						err, waits, permanent, kept)
				}
			})
		}
	}
}

// An architect's notice (record.Notice, deliverNotice) the listener refuses for the message itself,
// its own 413 for a message past the max payload or its own 400 for a field it requires, ends at
// that run (notify.ErrMessageRefused, permanentRefusal, finishRefused) whoever its architect is:
// one that holds its role, and one whose claim retired, which will not hold the role again
// (architectEnded). The listener answers the same message the same way however often it is sent,
// so no wait for the architect (noticeAnswered) and no copy (reholdNotice) can get it delivered.
// Each notice is queued on Postgres as notice_exceptions_test.go queues one (queueNotice), claimed
// as a lane claims it (claimedRow), and run as runRow runs it: execute, then settle with execute's
// answer. Each answer comes from a listener answering as the real one does (listenerStandIn) and is
// read by the real publisher (notify.HTTPPublisher).
//
// The controls are the listener's other answers, each keeping its own rule: its 404 for a role
// nobody holds is a wait for an architect whose claim relaunches, which can hold the role again
// (errNoticeWaits), and the row is kept; the same 404 for the architect whose claim retired
// finishes the row undelivered, the run returning nil; and its 504 receipt_timeout for the
// architect that holds its role queues a copy of the notice and finishes the row it copies.
func TestOutboxNoticeTheListenerRefusesForItselfEnds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		// state and session are the architect's claim (architectClaimOn).
		state   supervise.ClaimState
		session string
		status  int
		body    string
		// want is what the run comes to: "refused", "waits", "finished undelivered" or "copied".
		want string
	}{
		{"an architect that holds its role, answered the listener's 413", supervise.StateWorking, "ses_live",
			http.StatusRequestEntityTooLarge, listenerTooLarge, "refused"},
		{"an architect that holds its role, answered the listener's 400", supervise.StateWorking, "ses_live",
			http.StatusBadRequest, listenerFieldRequired, "refused"},
		{"an architect that will not hold its role again, answered the listener's 413", supervise.StateRetired, "",
			http.StatusRequestEntityTooLarge, listenerTooLarge, "refused"},
		{"an architect that will not hold its role again, answered the listener's 400", supervise.StateRetired, "",
			http.StatusBadRequest, listenerFieldRequired, "refused"},
		{"control: an architect that relaunches, answered the listener's 404", supervise.StateLaunching, "",
			http.StatusNotFound, listenerNoHolder, "waits"},
		{"control: an architect that will not hold its role again, answered the listener's 404", supervise.StateRetired, "",
			http.StatusNotFound, listenerNoHolder, "finished undelivered"},
		{"control: an architect that holds its role, answered the listener's 504 receipt_timeout", supervise.StateWorking, "ses_live",
			http.StatusGatewayTimeout, listenerReceiptTimeout, "copied"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			listener := newListenerStandIn(t, tc.status, tc.body)
			runner, id, topic := queueNotice(t, listener, tc.state, tc.session)
			row := claimedRow(t, runner, id)

			err := runner.execute(ctx, row)
			waits, permanent := errors.Is(err, wait.ErrWaiting), permanentRefusal(row, err)
			runner.settle(ctx, row, err)

			if published := listener.publishes(); len(published) != 1 || published[0].Topic != topic {
				t.Fatalf("UNKNOWN: publishes = %+v, want the notice's one publish to %s, so the listener's answer was met", published, topic)
			}
			_, kept := outboxRowOf(t, runner.pool, id)
			queued := queuedNotices(t, runner.pool)
			switch tc.want {
			case "refused":
				var refused notify.ErrMessageRefused
				if !errors.As(err, &refused) || refused.Status != tc.status || waits || !permanent || kept || len(queued) != 0 {
					t.Fatalf("the run = %v (a wait: %t, refused for good: %t), row kept: %t, notices queued %v; want the listener's %d refusal of the message itself, no wait, the row finished at this run and no copy",
						err, waits, permanent, kept, queued, tc.status)
				}
			case "waits":
				if !errors.Is(err, errNoticeWaits) || !errors.Is(err, notify.ErrNoHolder) || permanent || !kept || len(queued) != 1 {
					t.Fatalf("the run = %v (refused for good: %t), row kept: %t, notices queued %v; want the notice held for its architect, the row kept alone",
						err, permanent, kept, queued)
				}
			case "finished undelivered":
				if err != nil || kept || len(queued) != 0 {
					t.Fatalf("the run = %v, row kept: %t, notices queued %v; want the row finished undelivered with no error and no copy", err, kept, queued)
				}
			case "copied":
				if err != nil || kept || len(queued) != 1 || !strings.Contains(queued[0], fmt.Sprintf(`"resend_of": %d`, id)) {
					t.Fatalf("the run = %v, row kept: %t, notices queued %v; want the row finished and one copy of it queued", err, kept, queued)
				}
			}
		})
	}
}

// Every kind whose row publishes a message to one role (record.OutboxKind.WaitsForRole) ends that
// row at its run when the listener refuses the message itself, its own 413 for a message past the
// max payload or its own 400 for a field it requires (notify.ErrMessageRefused): the listener
// answers the same message the same way however often it is sent, so a retry would never end. The
// outbox's own run of the row on Postgres, as a lane and RunOnce's drain run each row (runRow),
// publishes it once, finishes it and writes no other row, no follow-up of its kind among them, and
// logs exactly one line at Error, messageRefusedLine, naming the row, its kind, its issue, its
// attempts and the refusal with the role's topic, and no "outbox row failed" line (settle,
// messageRefused, finishRefused). Each row is queued as its kind's own tests queue it, so its run
// reaches its publish: a merge-conflict notice is a role message its own executor runs
// (conflictRoleMessage), so it has a row beside the plain role message's, and its row is run alone,
// since the read that confirms the conflict stays queued beside it as its own tests leave it. Each
// answer comes from a listener answering as the real one does (listenerStandIn) and is read by the
// real publisher (notify.HTTPPublisher). The rows hold every kind the lanes run that WaitsForRole
// names, so a kind added to that list fails this test until somebody gives it a row.
//
// A notice of a pod no path can read (record.WorkspaceNoReaderNotice), the architect's, a copy of
// it a re-hold queued (record.Notice.ResendOf) and the controller's, also writes how it ended on the
// store's record of that read, in the finish's own transaction (refusedNoReaderEnd): its
// recipient's end says the listener refused the message itself, then the refusal, with no moment of
// delivery, a copy writing the record of the row it copies, and the other recipient's end stays as
// it was. Where the store refuses that write, the row is kept with no refusal line, and its run
// after its lease has expired, the store taking the write again, ends it as above.
//
// The control of each row is the listener's 503 of a bus that did not answer, a plain failure: the
// row is retried on its backoff, kept with one attempt more, no refusal line is logged and no
// record of a read is written.
func TestEveryKindThatPublishesToARoleEndsOnTheListenersRefusal(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rows := []struct {
		name  string
		kind  record.OutboxKind
		queue func(t *testing.T, listener *listenerStandIn) (*outbox, int64, string)
		// recipient is the recipient whose end of the record of a read of a pod no path can read
		// the row writes, "" for a row that writes none.
		recipient store.NoReaderRecipient
	}{
		{"a hook prompt", record.OutboxKindHookPrompt, queueHookPrompt, ""},
		{"a phase-ended message", record.OutboxKindPhaseEnded, queuePhaseEnded, ""},
		{"the review round cap's prompt", record.OutboxKindCapPrompt, queueCapPrompt, ""},
		{"an architect's notice", record.OutboxKindNotice, func(t *testing.T, listener *listenerStandIn) (*outbox, int64, string) {
			return queueNotice(t, listener, supervise.StateWorking, "ses_live")
		}, ""},
		{"an architect's notice of a pod no path can read", record.OutboxKindNotice, queueNoReaderNotice, store.NoReaderArchitect},
		{"a copy of an architect's notice of a pod no path can read", record.OutboxKindNotice, queueNoReaderNoticeCopy, store.NoReaderArchitect},
		{"a controller's notice", record.OutboxKindControllerNotice, queueControllerNotice, ""},
		{"a controller's notice of a pod no path can read", record.OutboxKindControllerNotice, queueNoReaderControllerNotice, store.NoReaderController},
		{"the merger's message that its pull request left the merge queue", record.OutboxKindMergeQueueRemoval, queueMergeQueueRemoval, ""},
		{"a merge forward's ask to the merger", record.OutboxKindMergeForward, queueMergeForward, ""},
		{"a role message", record.OutboxKindRoleMessage, queueRoleMessage, ""},
		{"a merge-conflict notice", record.OutboxKindRoleMessage, queueConflictNotice, ""},
		{"an update round's ask", record.OutboxKindUpdateAsk, queueUpdateAsk, ""},
	}
	answers := []struct {
		name    string
		status  int
		body    string
		refusal string
		// refusesRecord is whether the store refuses the write of the record of a read of a pod no
		// path can read until the row's first run has ended, for a row that writes one.
		refusesRecord bool
	}{
		{"the listener's 413 for a message past the max payload", http.StatusRequestEntityTooLarge, listenerTooLarge, listenerTooLargeError, false},
		{"the listener's 400 for a field it requires", http.StatusBadRequest, listenerFieldRequired, listenerFieldRequiredError, false},
		{"the listener's 413, the store refusing the record of the read", http.StatusRequestEntityTooLarge, listenerTooLarge, listenerTooLargeError, true},
		{"control: the listener's 503 of a bus that did not answer", http.StatusServiceUnavailable, listenerBusDown, "", false},
	}
	for _, kind := range rows {
		for _, answer := range answers {
			if answer.refusesRecord && kind.recipient == "" {
				continue
			}
			t.Run(kind.name+", "+answer.name, func(t *testing.T) {
				listener := newListenerStandIn(t, answer.status, answer.body)
				runner, id, topic := kind.queue(t, listener)
				logs := &syncBuffer{}
				runner.log = jsonLogger(logs)
				queued, ok := outboxRowOf(t, runner.pool, id)
				if !ok || queued.Kind != kind.kind {
					t.Fatalf("UNKNOWN: the outbox holds %v, row %d of kind %q among them: %t; want a %s row", queuedRows(t, runner.pool), id, queued.Kind, ok, kind.kind)
				}
				before, key := queuedRows(t, runner.pool), publishKey(t, runner.pool, id)
				var read store.NoReaderObservation
				if kind.recipient != "" {
					read = noReaderObservation(t, runner.pool)
				}
				// recordIs fails the test unless the recipient's end of the record of the read is
				// outcome, a prefix of it, with no moment of delivery, and the other recipient's end
				// is as it was before the run. A row that writes no record checks nothing.
				recordIs := func(when, outcome string) {
					t.Helper()
					if kind.recipient == "" {
						return
					}
					mine, other := noReaderEnds(noReaderObservation(t, runner.pool), kind.recipient)
					_, otherBefore := noReaderEnds(read, kind.recipient)
					if !strings.HasPrefix(mine.Outcome, outcome) || (outcome == "" && mine.Outcome != "") || !mine.DeliveredAt.IsZero() || other != otherBefore {
						t.Fatalf("%s: the %s's end of the record = %+v and the other end %+v; want the outcome %q with no moment of delivery, and the other end as it was: %+v",
							when, kind.recipient, mine, other, outcome, otherBefore)
					}
					if outcome != "" && !strings.Contains(mine.Outcome, answer.refusal) {
						t.Fatalf("%s: the %s's outcome = %q, want it to say the listener's refusal %q", when, kind.recipient, mine.Outcome, answer.refusal)
					}
				}
				var lift func()
				if answer.refusesRecord {
					lift = refuseWrites(t, runner.pool, "workspace_no_reader_observations", "true")
				}

				if err := runner.runRow(ctx, queued); err != nil {
					t.Fatalf("run row %d: %v", id, err)
				}

				if published := listener.publishes(); len(published) != 1 || published[0].Topic != topic || published[0].DedupeKey != key {
					t.Fatalf("publishes = %+v, want the row's one publish to %s under %s", published, topic, key)
				}
				refusedLines := loggedLines(t, logs.String(), messageRefusedLine)
				if answer.refusal == "" {
					retried, kept := outboxRowOf(t, runner.pool, id)
					if !kept || retried.Attempts != queued.Attempts+1 || len(refusedLines) != 0 {
						t.Fatalf("after the 503 the row is kept: %t with %d attempts, and the refusal lines are %v; want the row retried on its backoff, %d attempts, and no refusal line",
							kept, retried.Attempts, refusedLines, queued.Attempts+1)
					}
					recordIs("after the 503", "")
					return
				}
				if answer.refusesRecord {
					unrecorded := loggedMessages(t, logs.String(), "outbox row finish not recorded")
					if _, kept := outboxRowOf(t, runner.pool, id); !kept || len(refusedLines) != 0 || len(unrecorded) != 1 || unrecorded[0]["row"] != float64(id) {
						t.Fatalf("after the store refused the record the row is kept: %t, with the refusal lines %v and the unrecorded finishes %v; want the row kept for its retry, no refusal line and one line of the finish not recorded for row %d",
							kept, refusedLines, unrecorded, id)
					}
					recordIs("after the store refused the record", "")
					lift()
					// The row runs again once the lease its first run took has expired, as it does
					// when a lane's next wake or sweep finds it due.
					expired := runner.now().Add(outboxLease + time.Second)
					runner.now = func() time.Time { return expired }
					if err := runner.runRow(ctx, queued); err != nil {
						t.Fatalf("run row %d again: %v", id, err)
					}
					if published := listener.publishes(); len(published) != 2 {
						t.Fatalf("publishes = %+v, want the row's two publishes, one for each run", published)
					}
					if _, kept := outboxRowOf(t, runner.pool, id); kept {
						t.Fatalf("the row is kept after its run once the store takes the record, want it finished:\n%s", logs.String())
					}
					if refused := loggedLines(t, logs.String(), messageRefusedLine); len(refused) != 1 || refused[0]["row"] != float64(id) {
						t.Fatalf("the refusal lines are %v, want the one line of the run that finished row %d", refused, id)
					}
					recordIs("after the run once the store takes the record", refusedNoReaderOutcome)
					return
				}
				want := slices.DeleteFunc(slices.Clone(before), func(row string) bool { return strings.HasPrefix(row, fmt.Sprintf("%d ", id)) })
				if left := queuedRows(t, runner.pool); !slices.Equal(left, want) {
					t.Fatalf("the outbox holds %v after the run, want %v: the refused row finished at its run, and no other row written:\n%s", left, want, logs.String())
				}
				errorLines := loggedLines(t, logs.String(), `"level":"ERROR"`)
				if len(errorLines) != 1 || errorLines[0]["msg"] != messageRefusedLine {
					t.Fatalf("the lines at Error are %v, want the one line %q:\n%s", errorLines, messageRefusedLine, logs.String())
				}
				line := errorLines[0]
				for field, want := range map[string]any{"row": float64(id), "kind": string(kind.kind), "issue": queued.Issue, "attempts": float64(queued.Attempts)} {
					if line[field] != want {
						t.Errorf("the refusal line's %s = %v, want %v", field, line[field], want)
					}
				}
				said, _ := line["error"].(string)
				if want := fmt.Sprintf("the listener refused the message itself (%d: %s)", answer.status, answer.refusal); !strings.Contains(said, topic) || !strings.Contains(said, want) {
					t.Errorf("the refusal line's error = %q, want it to name the topic %s and %q", said, topic, want)
				}
				if failed := loggedLines(t, logs.String(), `"msg":"outbox row failed"`); len(failed) != 0 {
					t.Errorf("logged %v, want no failed row: the refusal line is the row's one line", failed)
				}
				recordIs("after the refusal", refusedNoReaderOutcome)
			})
		}
	}
	held := map[record.OutboxKind]bool{}
	for _, kind := range rows {
		held[kind.kind] = true
	}
	for _, lane := range record.OutboxLanes() {
		for _, kind := range record.LaneKinds(lane) {
			if kind.WaitsForRole() != held[kind] {
				t.Errorf("%s: WaitsForRole() = %t, and this test holds a row of it: %t; want a row for every kind that publishes to one role and for no other", kind, kind.WaitsForRole(), held[kind])
			}
		}
	}
}

// The bodies of the listener's answers these tests send, each as the real listener writes it
// (packages/envoy/cmd/listener): its 413 for a message past the server's max payload, in the words
// notify/testdata/publish/413-forward-too-large.json captured, and its 400 for a field it requires,
// each an error of its own it writes before it stores anything (notify.ErrMessageRefused), whose
// bare text the publisher's refusal quotes (listenerTooLargeError, listenerFieldRequiredError); its
// 404 for a role nobody claims (notify.ErrNoHolder); its 504 for a holder that sent no receipt in
// time (notify.ErrNotDelivered, receipt_timeout); and the 503 of a bus that did not answer, a plain
// failure.
const (
	listenerTooLargeError      = "too large to publish whole: an envelope of 1573391 bytes against the server's max payload of 1048576 bytes"
	listenerFieldRequiredError = "message is required"
	listenerTooLarge           = `{"error":"` + listenerTooLargeError + `"}`
	listenerFieldRequired      = `{"error":"` + listenerFieldRequiredError + `","expected":["message"]}`
	listenerNoHolder           = `{"error":"no holder for the role","reason":"unclaimed","claim_revision":0}`
	listenerReceiptTimeout     = `{"error":"event evt-1 was not confirmed by its holder within 4s (receipt_timeout)","reason":"receipt_timeout","event_id":"evt-1","dedupe_key":"legion-outbox:1","holder":"ses_live","attempts":2}`
	listenerBusDown            = `{"error":"envoy: the message bus did not answer: context deadline exceeded"}`
)

// listenerStandIn is the Envoy listener as the daemon's own publisher (publisher, a
// notify.HTTPPublisher pointed at it) meets it: its publish route (POST /v1/messages/publish)
// records every publish and answers each with status and body, and its role route
// (GET /v1/roles/<role>) names the session holders maps a role to as that role's live holder, and
// answers every other role unclaimed.
type listenerStandIn struct {
	publisher *notify.HTTPPublisher
	mu        sync.Mutex
	status    int
	body      string
	holders   map[string]string
	published []listenerwire.PublishRequest
}

// newListenerStandIn serves a listenerStandIn that answers every publish with status and body until
// the test ends.
func newListenerStandIn(t *testing.T, status int, body string) *listenerStandIn {
	t.Helper()
	listener := &listenerStandIn{status: status, body: body, holders: map[string]string{}}
	server := httptest.NewServer(listener)
	t.Cleanup(server.Close)
	listener.publisher = notify.New(server.URL, "")
	return listener
}

func (l *listenerStandIn) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	l.mu.Lock()
	defer l.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if role, ok := strings.CutPrefix(r.URL.Path, "/v1/roles/"); ok && r.Method == http.MethodGet {
		if holder, held := l.holders[role]; held {
			_ = json.NewEncoder(w).Encode(map[string]any{"role": role, "holder": holder, "holder_state": notify.StateLive, "capabilities": []string{}})
			return
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = fmt.Fprintf(w, `{"error":"role %s is unclaimed","reason":"unclaimed"}`, role)
		return
	}
	var request listenerwire.PublishRequest
	if r.Method != http.MethodPost || r.URL.Path != "/v1/messages/publish" || json.NewDecoder(r.Body).Decode(&request) != nil {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"error":"not found"}`)
		return
	}
	l.published = append(l.published, request)
	w.WriteHeader(l.status)
	_, _ = io.WriteString(w, l.body)
}

// holds makes session the live holder of role at the role route.
func (l *listenerStandIn) holds(role, session string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.holders[role] = session
}

// publishes is every publish the listener was asked for, in order.
func (l *listenerStandIn) publishes() []listenerwire.PublishRequest {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.published)
}

// claimedRow is outbox row id leased as a lane leases the row it runs (record.Store.ClaimRow, as
// runRow claims it), at the runner's moment, with every column the run reads.
func claimedRow(t *testing.T, runner *outbox, id int64) record.OutboxRow {
	t.Helper()
	var row record.OutboxRow
	var claimed bool
	if err := store.Transact(context.Background(), runner.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		row, claimed, err = runner.records.ClaimRow(ctx, tx, id, runner.now().UTC(), outboxLease)
		return err
	}); err != nil || !claimed {
		t.Fatalf("claim outbox row %d: claimed %t, %v", id, claimed, err)
	}
	return row
}

// outboxRowOf is outbox row id's kind, issue and attempts as the store holds them, and false once
// the row is gone.
func outboxRowOf(t *testing.T, pool *store.Pool, id int64) (record.OutboxRow, bool) {
	t.Helper()
	row := record.OutboxRow{ID: id}
	err := pool.QueryRow(context.Background(), `select kind, issue, attempts from outbox where id = $1`, id).Scan(&row.Kind, &row.Issue, &row.Attempts)
	if errors.Is(err, pgx.ErrNoRows) {
		return record.OutboxRow{}, false
	}
	if err != nil {
		t.Fatalf("read outbox row %d: %v", id, err)
	}
	return row, true
}

// publishKey is the dedupe key the publish of outbox row id goes out under: an update ask's
// claim-qualified key (record.UpdateAskKey), a copied notice's original row key
// (record.Notice.PublishKey), or the row's own key (record.OutboxPublishKey) for every other row.
func publishKey(t *testing.T, pool *store.Pool, id int64) string {
	t.Helper()
	var keyed int64
	var kind record.OutboxKind
	var payload []byte
	var createdAt time.Time
	if err := pool.QueryRow(context.Background(), `select kind, payload, coalesce(case when kind = 'notice' then (payload->>'resend_of')::bigint end, id), created_at
		from outbox where id = $1`, id).Scan(&kind, &payload, &keyed, &createdAt); err != nil {
		t.Fatalf("read the key of outbox row %d: %v", id, err)
	}
	if kind == record.OutboxKindUpdateAsk {
		var ask record.UpdateAsk
		if err := json.Unmarshal(payload, &ask); err != nil {
			t.Fatalf("read the update ask of outbox row %d: %v", id, err)
		}
		if ask.Claim == "" {
			t.Fatalf("the update ask of outbox row %d names no claim", id)
		}
		return record.UpdateAskKey(ask.Claim, id, createdAt)
	}
	return record.OutboxPublishKey(keyed, createdAt)
}

// queuedRows is every outbox row but the state lane's, as "<id> <kind> on <issue> due <next_at>",
// in id order.
func queuedRows(t *testing.T, pool *store.Pool) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), "select id, kind, issue, next_at from outbox where "+notStateRows+" order by id")
	if err != nil {
		t.Fatalf("read the outbox: %v", err)
	}
	queued, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (string, error) {
		var id int64
		var kind, issue string
		var due time.Time
		err := row.Scan(&id, &kind, &issue, &due)
		return fmt.Sprintf("%d %s on %s due %s", id, kind, issue, due.UTC().Format(time.RFC3339)), err
	})
	if err != nil {
		t.Fatalf("read the outbox: %v", err)
	}
	return queued
}

// queueHookPrompt queues the prompt a hook writes when it fires on a move back (firedHook) to
// LEGION-208's implementer, as hook_prompt_test.go's TestAHookPromptReachesItsRolesOwnTopicAndEndsTheRow
// queues it, and answers the runner, the row's id and the implementer's topic.
func queueHookPrompt(t *testing.T, listener *listenerStandIn) (*outbox, int64, string) {
	t.Helper()
	runner, _, pool := hookRunner(t, listener.publisher)
	enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", firedHook, time.Now().Add(-time.Minute)))
	return runner, noticeRowID(t, pool), notify.RoleTopicPrefix + string(mustClaimToken(t, "LEGION-208", claim.RoleImplementer))
}

// queuePhaseEnded queues the phase-ended message of a tester whose testing phase the admission pass
// ended (endedByTheWait), as phase_ended_test.go queues it, and answers the runner, the row's id and
// the tester's topic.
func queuePhaseEnded(t *testing.T, listener *listenerStandIn) (*outbox, int64, string) {
	t.Helper()
	runner, _, pool := hookRunner(t, listener.publisher)
	enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", endedByTheWait, time.Now().Add(-time.Minute)))
	return runner, noticeRowID(t, pool), notify.RoleTopicPrefix + string(mustClaimToken(t, "LEGION-208", claim.RoleTester))
}

// queueCapPrompt queues the review round cap's prompt to LEGION-208's reviewer, the row
// cap_prompt_test.go's move writes for each agent of the task, on a runner over the issue in
// reviewing as that test makes one, and answers the runner, the row's id and the reviewer's topic.
func queueCapPrompt(t *testing.T, listener *listenerStandIn) (*outbox, int64, string) {
	t.Helper()
	runner, _, pool := runnerIn(t, phase.Reviewing, "needs_review", listener.publisher, quietLogger())
	holdSlot(t, pool, "LEGION-208")
	reviewer := mustClaimToken(t, "LEGION-208", claim.RoleReviewer)
	enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", record.CapPrompt{Role: claim.RoleReviewer, Claim: reviewer,
		Body: "The review round cap is reached. Agree one list of every finding still open with the task's other agents, and write one final patch that closes it."},
		time.Now().Add(-time.Minute)))
	return runner, noticeRowID(t, pool), notify.RoleTopicPrefix + string(reviewer)
}

// queueNotice queues a pull-request-missing notice of LEGION-2, which its tree's root architect, LEGION-1's,
// owns, as notice_exceptions_test.go queues one, with that architect's claim in state on session
// (architectClaimOn), and answers the runner, the row's id and the architect's topic.
func queueNotice(t *testing.T, listener *listenerStandIn, state supervise.ClaimState, session string) (*outbox, int64, string) {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaimOn(t, sup, "LEGION-1", state, session)
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"}, time.Now()))
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: listener.publisher, supervisor: sup,
		project: "legion", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	return runner, noticeRowID(t, pool), architectTopic(t, "LEGION-1")
}

// queueControllerNotice queues a controller's notice of LEGION-2, as controller_role_topic_test.go
// queues one, with the project's controller registered as ses_controller and that session the live
// holder of the controller's role at the listener, so the row publishes (controllerHolds), and
// answers the runner, the row's id and the controller's role topic.
func queueControllerNotice(t *testing.T, listener *listenerStandIn) (*outbox, int64, string) {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	registerProjectControllerAs(t, pool.Config().ConnString(), "legion", "ses_controller")
	listener.holds(legionController, "ses_controller")
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", record.ControllerNotice{Kind: "held", Role: claim.RolePlanner, Phase: phase.Planning}, time.Now()))
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: listener.publisher,
		project: "legion", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	return runner, noticeRowID(t, pool), controllerRoleTopic
}

// queueMergeQueueRemoval queues the merger's message that LEGION-208's pull request #86 left the
// merge queue at its head, with the issue in merging and its merger launched and ready, as
// merge_forward_relaunch_test.go queues one, and answers the runner, the row's id and the merger's
// topic.
func queueMergeQueueRemoval(t *testing.T, listener *listenerStandIn) (*outbox, int64, string) {
	t.Helper()
	runner, sup, pool, _ := mergeForwardRunnerAt(t, listener.publisher, phase.Merging, workflow.PhaseStatus(phase.Merging), record.PullRequestOpen, nil)
	merger := launchedClaim(t, sup, "LEGION-208", "LEGION-208", claim.RoleMerger)
	enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", record.MergeQueueRemoval{Number: 86, Head: "sha-1"}, time.Now().Add(-time.Minute)))
	return runner, noticeRowID(t, pool), notify.RoleTopicPrefix + string(merger)
}

// queueMergeForward queues the merge forward's ask to LEGION-208's merger in merging, with the ask
// the record holds and the merger launched and ready, as merge_forward_test.go's
// TestAMergeForwardAskInMergingGoesToTheMerger queues it, and answers the runner, the row's id and
// the merger's topic.
func queueMergeForward(t *testing.T, listener *listenerStandIn) (*outbox, int64, string) {
	t.Helper()
	asked := &record.MergeForward{Head: "sha-1", Base: "main", Role: claim.RoleMerger, Phase: phase.Merging,
		Why: record.ConflictMergeNext, AskedAt: time.Now()}
	runner, sup, pool, _ := mergeForwardRunnerAt(t, listener.publisher, phase.Merging, "retro", record.PullRequestOpen, asked)
	merger := launchedClaim(t, sup, "LEGION-208", "LEGION-208", claim.RoleMerger)
	enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", record.MergeForwardMessage{Role: claim.RoleMerger, Step: record.MergeForwardAsk,
		Head: "sha-1", Base: "main", Phase: phase.Merging, PullRequest: 86, Why: record.ConflictMergeNext}, time.Now().Add(-time.Minute)))
	return runner, noticeRowID(t, pool), notify.RoleTopicPrefix + string(merger)
}

// queueRoleMessage queues a role message to LEGION-208's implementer, whose claim the daemon
// supervises and has not released (startedClaim), as TestOutboxRoleMessageToAClaimNotReleasedIsPublished
// queues it, and answers the runner, the row's id and the implementer's topic.
func queueRoleMessage(t *testing.T, listener *listenerStandIn) (*outbox, int64, string) {
	t.Helper()
	runner, sup, pool := hookRunner(t, listener.publisher)
	startedClaim(t, sup, claim.RoleImplementer)
	token := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
	enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", record.RoleMessage{Role: string(token), Body: "CI settled at head"}, time.Now().Add(-time.Minute)))
	return runner, noticeRowID(t, pool), notify.RoleTopicPrefix + string(token)
}

// queuePauseHeldRoleMessage is queueRoleMessage's row as a project's pause held it for the role the
// pause stopped (record.OutboxRow.HeldByPause): the pause has ended, and its stop of the
// implementer's claim ended `stopped`, recorded as TestAHeldRoleMessageIsOwedUntilAnEndEventOfItsDebt
// records one, so the row is owed to the role while its claim is not gone (heldMessageOwed).
func queuePauseHeldRoleMessage(t *testing.T, listener *listenerStandIn) (*outbox, int64, string) {
	t.Helper()
	ctx := context.Background()
	runner, id, topic := queueRoleMessage(t, listener)
	token := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
	var pause int64
	if err := runner.pool.QueryRow(ctx, `insert into project_pauses (project, began_at, by_kind, reason, ended_at, ended_by_kind, ended_by_session)
		values ('LEGION', now() - interval '1 hour', 'operator', 'a pause of the test', now() - interval '10 minutes', 'operator', '') returning id`).Scan(&pause); err != nil {
		t.Fatalf("record a pause: %v", err)
	}
	if _, err := runner.pool.Exec(ctx, `insert into project_pause_stops (pause_id, project, claim, issue, role, asked_at, ended_at, ended_as)
		values ($1, 'LEGION', $2, 'LEGION-208', 'implementer', now() - interval '50 minutes', now() - interval '50 minutes', $3)`,
		pause, string(token), string(store.PauseStopStopped)); err != nil {
		t.Fatalf("record pause %d's stop of %s: %v", pause, token, err)
	}
	if _, err := runner.pool.Exec(ctx, `update outbox set held_by_pause = $2 where id = $1`, id, pause); err != nil {
		t.Fatalf("mark row %d held by pause %d: %v", id, pause, err)
	}
	if owed, err := runner.heldMessageOwed(ctx, record.OutboxRow{ID: id, Issue: "LEGION-208", HeldByPause: pause}, runner.supervisedClaim(token)); err != nil || owed != pause {
		t.Fatalf("UNKNOWN: the held row is owed under pause %d (%v), want pause %d, so it waits on a role nobody holds", owed, err, pause)
	}
	return runner, id, topic
}

// queueConflictNotice queues the merge-conflict notice the workflow writes for LEGION-208's tester
// once a second read confirms that its pull request's head conflicts, with the tester launched and
// ready, as conflict_notice_delivery_test.go's TestConflictNoticeReplaysWhenTheFirstDeliveryNamesNoHolder
// queues it, so the row's run reaches its publish (deliverHeld). It answers the runner, at the
// moment that test's first drain runs at, the row's id and the tester's topic.
func queueConflictNotice(t *testing.T, listener *listenerStandIn) (*outbox, int64, string) {
	t.Helper()
	return queueConflictNoticeOn(t, listener.publisher)
}

// queueConflictNoticeOn is queueConflictNotice with the runner publishing to publisher.
func queueConflictNoticeOn(t *testing.T, publisher outboxNotices) (*outbox, int64, string) {
	t.Helper()
	runner, sup, pool, _ := mergeForwardRunner(t, publisher, nil)
	engine := workflow.New(runner.records, workflow.Config{Project: "legion", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
	tester := launchedClaim(t, sup, "LEGION-208", "LEGION-208", claim.RoleTester)
	read := intake.PullRequestMergeability{Repo: "acme/widgets", Number: 86, Base: "main", HeadSHA: "sha-1",
		Mergeable: record.MergeabilityConflicting, MergeState: record.MergeStateDirty,
		Rules: &record.BaseRules{}, ReadAt: time.Now().Add(-2 * time.Minute)}
	applyFact(t, pool, "github", "conflict-first", read, engine)
	read.ReadAt = read.ReadAt.Add(time.Minute)
	applyFact(t, pool, "github", "conflict-second", read, engine)
	messages := roleMessageRows(t, pool, "LEGION-208")
	if len(messages) != 1 {
		t.Fatalf("UNKNOWN: the confirmed conflict queued the role messages %+v, want one conflict notice", messages)
	}
	payload, err := record.DecodeOutboxPayload(messages[0])
	if message, ok := payload.(record.RoleMessage); err != nil || !ok || message.Conflict == nil {
		t.Fatalf("UNKNOWN: the role message the confirmed conflict queued is %#v (%v), want a merge-conflict notice", payload, err)
	}
	at := time.Now().Add(4 * time.Minute)
	runner.now = func() time.Time { return at }
	return runner, messages[0].ID, notify.RoleTopicPrefix + string(tester)
}

// queueUpdateAsk queues an update round's ask to LEGION-208's tester, whose claim records that
// round, as podupdate_ask_test.go's askRunner and askRow make them, and answers the runner, the
// row's id and the tester's topic.
func queueUpdateAsk(t *testing.T, listener *listenerStandIn) (*outbox, int64, string) {
	t.Helper()
	runner, sup, pool := hookRunner(t, listener.publisher)
	tester := mustClaimToken(t, "LEGION-208", claim.RoleTester)
	if _, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{Token: tester, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208",
		Role: claim.RoleTester, State: supervise.StateQueued, UpdateRound: askedRound}, ""); err != nil {
		t.Fatalf("create the tester's claim: %v", err)
	}
	enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", record.UpdateAsk{Role: claim.RoleTester, Claim: tester, Round: askedRound, Pod: askedPod, Text: askedText},
		time.Now().Add(-time.Minute)))
	return runner, noticeRowID(t, pool), notify.RoleTopicPrefix + string(tester)
}

// queueNoReaderNotice queues the two notices of LEGION-1's pod pod-a, a read that no path can make,
// with the store's record of that read, as notice_exceptions_no_reader_test.go's rig records them
// (newNoReaderReholdRig), and answers the rig's runner, the id of the architect's row and the
// architect's topic.
func queueNoReaderNotice(t *testing.T, listener *listenerStandIn) (*outbox, int64, string) {
	t.Helper()
	rig := newNoReaderReholdRig(t, false, listener.publisher)
	return rig.runner, rig.row, architectTopic(t, "LEGION-1")
}

// queueNoReaderNoticeCopy is queueNoReaderNotice with the architect's row re-held: the row the
// record names is finished, as the re-hold's own finish leaves it, and a copy of its notice is
// queued in its place (record.Notice.ResendOf), as reholdNotice queues one (the rig's copyOf). It
// answers the rig's runner, the id of the copy and the architect's topic.
func queueNoReaderNoticeCopy(t *testing.T, listener *listenerStandIn) (*outbox, int64, string) {
	t.Helper()
	ctx := context.Background()
	rig := newNoReaderReholdRig(t, false, listener.publisher)
	if _, err := rig.pool.Exec(ctx, `delete from outbox where id = $1`, rig.row); err != nil {
		t.Fatalf("finish the architect's row %d: %v", rig.row, err)
	}
	enqueueOutbox(t, rig.pool, rig.records, mustOutboxRow(t, "LEGION-1", rig.copyOf(1), rig.clock))
	var id int64
	if err := rig.pool.QueryRow(ctx, `select id from outbox where kind = 'notice' and (payload->>'resend_of')::bigint = $1`, rig.row).Scan(&id); err != nil {
		t.Fatalf("read the copy of the architect's row %d: %v", rig.row, err)
	}
	return rig.runner, id, architectTopic(t, "LEGION-1")
}

// queueNoReaderControllerNotice is queueNoReaderNotice with the project's controller registered as
// ses_controller and that session the live holder of the controller's role at the listener, as
// workspace_no_reader_notice_test.go has it once the controller holds its role, so the controller's
// row publishes (controllerHolds). It answers the rig's runner, the id of the controller's row and
// the controller's role topic.
func queueNoReaderControllerNotice(t *testing.T, listener *listenerStandIn) (*outbox, int64, string) {
	t.Helper()
	rig := newNoReaderReholdRig(t, false, listener.publisher)
	registerProjectControllerAs(t, rig.pool.Config().ConnString(), "legion", "ses_controller")
	listener.holds(legionController, "ses_controller")
	return rig.runner, rig.observed(t).Controller.OutboxID, controllerRoleTopic
}

// noReaderObservation is the one record of a read of a pod no path can read that pool holds, the
// read of LEGION-1's pod pod-a (newNoReaderReholdRig), as the routes read it.
func noReaderObservation(t *testing.T, pool *store.Pool) store.NoReaderObservation {
	t.Helper()
	read, err := store.ReadOnly(context.Background(), pool, "read the records of LEGION-1", func(ctx context.Context, tx pgx.Tx) (store.WorkspaceReleaseRecords, error) {
		return store.WorkspaceReleaseRecordsTx(ctx, tx, "legion", "LEGION-1")
	})
	if err != nil || len(read.Observations) != 1 {
		t.Fatalf("the records of LEGION-1 = %+v, %v; want the one observation of pod-a", read, err)
	}
	return read.Observations[0]
}

// noReaderEnds is recipient's end of observation, and the other recipient's.
func noReaderEnds(observation store.NoReaderObservation, recipient store.NoReaderRecipient) (mine, other store.NoReaderDelivery) {
	if recipient == store.NoReaderController {
		return observation.Controller, observation.Architect
	}
	return observation.Architect, observation.Controller
}

// Every kind the lanes run is decided here as a message to one role or as no such message: the
// kinds whose executor publishes to a role's topic answer WaitsForRole true, and every other kind
// false. The kinds are read from the outbox's own lanes (record.OutboxLanes), so a kind added to a
// lane, a new lane's among them, fails this test until somebody writes it below with its answer,
// and a kind written below that no lane runs fails it too.
func TestEveryOutboxKindIsClassifiedForTheRoleWait(t *testing.T) {
	t.Parallel()
	decided := map[record.OutboxKind]bool{
		// The architect's notice, published to the architect that owns the issue.
		record.OutboxKindNotice: true,
		// The controller's notice, published to the controller's role topic.
		record.OutboxKindControllerNotice: true,
		// The merger's message that its pull request left the queue, and a merge forward's message.
		record.OutboxKindMergeQueueRemoval: true,
		record.OutboxKindMergeForward:      true,
		// The kept messages to one worker: a hook's words, the end of its phase and a review cap.
		record.OutboxKindHookPrompt: true,
		record.OutboxKindPhaseEnded: true,
		record.OutboxKindCapPrompt:  true,
		// A message to one claim's role, and an update round's ask to a role in the issue's pod.
		record.OutboxKindRoleMessage: true,
		record.OutboxKindUpdateAsk:   true,
		// A message for an agent whose claim the daemon released: no executor in this change
		// publishes it. The change that adds its executor answers true, with the kind's row in the
		// refusal test and the follow-up of a decision the row carries.
		record.OutboxKindAgentMessage: false,
		// GitHub reads apply facts; any role message those facts queue is another row.
		record.OutboxKindMergeQueueRead:        false,
		record.OutboxKindConflictConfirm:       false,
		record.OutboxKindPullRequestLinkRead:   false,
		record.OutboxKindPullRequestBranchRead: false,
		// A supervise row starts, stops or tells a claim through its machine, not a role's topic.
		record.OutboxKindSupervise: false,
		// A declared wait's time wake applies a workflow fact, not a role message.
		record.OutboxKindWaitDue: false,
		// Seeds read Dispatch and apply facts, publishing no role message themselves.
		record.OutboxKindGateSeed:         false,
		record.OutboxKindPendingBasisSeed: false,
		record.OutboxKindReparentSeed:     false,
		// Issue and workspace lifecycle rows change records or resources, not role topics.
		record.OutboxKindLingerClose:     false,
		record.OutboxKindIssueSuspend:    false,
		record.OutboxKindWorkspaceRemove: false,
		record.OutboxKindIssueBundle:     false,
		record.OutboxKindIssueRelease:    false,
		// The gateway-class row writes a Sandbox pod template, not a role message.
		record.OutboxKindGatewayClass: false,
		// Task cleanup closes pull requests or removes a working copy without a role message.
		record.OutboxKindTaskPullRequestsClose: false,
		record.OutboxKindTaskCopyRemove:        false,
		// Branch rows create or move branches on GitHub, publishing to no role.
		record.OutboxKindIssueBranch: false,
		record.OutboxKindTaskBranch:  false,
		// Check rows and a retro's bound apply facts; any role's work is queued in its own row.
		record.OutboxKindCheckWake:  false,
		record.OutboxKindCheckLook:  false,
		record.OutboxKindCheckBound: false,
		record.OutboxKindRetroBound: false,
		// These write a status or a message on the Dispatch issue, not to a role.
		record.OutboxKindDispatchStatus:  false,
		record.OutboxKindDispatchMessage: false,
		// These publish metadata or a document to Dispatch, not to a role.
		record.OutboxKindGatedStepsPublish:        false,
		record.OutboxKindProjectControllerPublish: false,
		record.OutboxKindDesignGatesPublish:       false,
		record.OutboxKindRoleHoldersPublish:       false,
		record.OutboxKindCloseWaitPublish:         false,
		// A core outage opens or closes the project's outage item on Dispatch, addressed to no role.
		record.OutboxKindCoreOutage: false,
		// A core point applies an obligation's point in the workflow core, addressed to no role.
		record.OutboxKindCorePoint: false,
		// A claim release writes Dispatch's claim and publishes no role message.
		record.OutboxKindClaimRelease: false,
		// These read Dispatch or GitHub and apply facts, publishing no role message themselves.
		record.OutboxKindDesignChanges:    false,
		record.OutboxKindCloseRead:        false,
		record.OutboxKindMergeRead:        false,
		record.OutboxKindForwardMergeRead: false,
		record.OutboxKindStackedCarryRead: false,
		// Records write the history of work to Dispatch, not to a role.
		record.OutboxKindStepRecord:        false,
		record.OutboxKindPlanRecord:        false,
		record.OutboxKindAttestationRecord: false,
		// State events publish on the project's state topic, never a role's.
		record.OutboxKindStateChange:    false,
		record.OutboxKindStateAdmission: false,
		record.OutboxKindStateBoot:      false,
	}
	run := map[record.OutboxKind]bool{}
	for _, lane := range record.OutboxLanes() {
		for _, kind := range record.LaneKinds(lane) {
			run[kind] = true
			want, ok := decided[kind]
			if !ok {
				t.Errorf("%s runs on the %s lane and nobody decided whether it waits for its role: write it in this test, with its answer of WaitsForRole", kind, lane)
				continue
			}
			if got := kind.WaitsForRole(); got != want {
				t.Errorf("%s.WaitsForRole() = %t, want %t", kind, got, want)
			}
		}
	}
	for kind := range decided {
		if !run[kind] {
			t.Errorf("this test decides %s, which no lane runs", kind)
		}
	}
	if record.OutboxKind("unsupported").WaitsForRole() {
		t.Error(`OutboxKind("unsupported").WaitsForRole() = true, want false for a kind that is not one`)
	}
}

// A role message only informs - of a CI settlement, a design gate's move, an approved round stuck
// on its merge state - so a role whose pod was released is told nothing and is not woken for it:
// the row ends before any publish. Published, it would meet the listener's answer for a role
// nobody holds, which raises the role's wake, and the pod would come back for a message the row
// had already dropped.
func TestOutboxRoleMessageToAReleasedRoleEndsWithoutAWake(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	publisher := &outboxPublisher{}
	runner, sup, pool := hookRunner(t, publisher)
	implementer := releasedClaim(t, sup, claim.RoleImplementer)
	token := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
	enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, "LEGION-208",
		record.RoleMessage{Role: string(token), Body: "CI settled at head"}, time.Now().Add(-time.Minute)))

	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("drain the role message: %v", err)
	}

	if published := publisher.publishes(); len(published) != 0 {
		t.Fatalf("publishes = %#v, want none: the released role is not told", published)
	}
	if left := outboxRows(t, pool); left != 0 {
		t.Fatalf("outbox rows left = %d, want the message finished", left)
	}
	// The row ends without a wake as well as without a publish: a wake here would bring the pod
	// back for a message the row has already dropped.
	if held := implementer.Claim(); !held.Released() {
		t.Fatalf("the implementer is %s by %s, want it still released: the message is no wake", held.State, held.SuspendedBy)
	}
	if resumes := podResumes(t, pool, "LEGION-208"); resumes != 0 {
		t.Fatalf("recorded wakes = %d, want none: the message is no wake", resumes)
	}
}

// startedClaim creates role's claim on LEGION-208 as a launch that has not registered yet, so a
// start queued for it finds it and hands it its task: what the claim then holds is what the start
// delivered.
func startedClaim(t *testing.T, sup *supervisor, role claim.Role) *supervise.Machine {
	t.Helper()
	machine, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{Token: mustClaimToken(t, "LEGION-208", role), Project: "legion",
		Tree: "LEGION-208", Issue: "LEGION-208", Role: role, State: supervise.StateQueued}, "")
	if err != nil {
		t.Fatalf("create the %s's claim: %v", role, err)
	}
	return machine
}

// A role whose claim this daemon supervises and has not released is published to as before: the
// claim read stops only the message to a released pod.
func TestOutboxRoleMessageToAClaimNotReleasedIsPublished(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	publisher := &outboxPublisher{}
	runner, sup, pool := hookRunner(t, publisher)
	startedClaim(t, sup, claim.RoleImplementer)
	token := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
	enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, "LEGION-208",
		record.RoleMessage{Role: string(token), Body: "CI settled at head"}, time.Now().Add(-time.Minute)))

	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("drain the role message: %v", err)
	}

	published := publisher.publishes()
	if len(published) != 1 || published[0].topic != notify.RoleTopicPrefix+string(token) || published[0].message != "CI settled at head" {
		t.Fatalf("publishes = %#v, want the one message to %s", published, notify.RoleTopicPrefix+string(token))
	}
	if left := outboxRows(t, pool); left != 0 {
		t.Fatalf("outbox rows left = %d, want the message finished", left)
	}
}

// A role message to a role whose wake is already coming is owed to that role. Its claim is
// released with the wake's start queued, or launched under a resume that has had no first turn. A
// second CI settlement of the head that woke the role is such a message: the wake's task carries
// only the first. While the claim is released the row neither publishes, which would raise a wake
// the queued start already brings, nor ends. Once the claim is launched, a publish the listener
// answers with no holder waits for the session to hold its topic, and a publish that reaches it
// ends the row: a session that said ready claims its role's topic only at its first turn, so a
// ready session the listener answers with no holder is still owed the row while its resume stands
// open. A role with no wake coming keeps the rules above: the row ends undelivered.
func TestOutboxRoleMessageToARoleAWakeIsBringingBackWaitsForItsSession(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	token := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
	noHolder := fmt.Errorf("publish notice to %s: listener returned 409 Conflict: %w", notify.RoleTopicPrefix+string(token), notify.ErrNoHolder)
	for _, tc := range []struct {
		name     string
		released bool
		// ready is a claim whose session said ready (supervise.SaidReady) before its first turn.
		ready  bool
		resume bool
		answer error
		wait   bool
		// publishes is how many publishes the row's run makes.
		publishes int
	}{
		{name: "released, its wake's start queued", released: true, resume: true, wait: true},
		{name: "released, no wake coming", released: true},
		{name: "launched under the wake, its session not holding the topic yet", resume: true, answer: noHolder, wait: true, publishes: 1},
		{name: "launched under the wake, its session holding the topic", resume: true, publishes: 1},
		{name: "launched with no wake, no holder", answer: noHolder, publishes: 1},
		{name: "a session that said ready, no holder, a resume still open", ready: true, resume: true, answer: noHolder, wait: true, publishes: 1},
		{name: "a session that said ready, no holder, no open resume", ready: true, answer: noHolder, publishes: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			publisher := &outboxPublisher{err: tc.answer}
			runner, sup, pool := hookRunner(t, publisher)
			switch {
			case tc.released:
				releasedClaim(t, sup, claim.RoleImplementer)
			case tc.ready:
				if _, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208",
					Role: claim.RoleImplementer, State: supervise.StateWorking}, ""); err != nil {
					t.Fatalf("create the working implementer: %v", err)
				}
			default:
				startedClaim(t, sup, claim.RoleImplementer)
			}
			if tc.resume {
				if _, err := pool.Exec(ctx, `insert into pod_resumes (release_id, project, issue, role, claim, kind, at)
					values (0, 'legion', 'LEGION-208', 'implementer', $1, 'checks', now())`, string(token)); err != nil {
					t.Fatalf("open the implementer's resume: %v", err)
				}
			}
			row := mustOutboxRow(t, "LEGION-208", record.RoleMessage{Role: string(token), Body: "CI settled at head"}, time.Now().Add(-time.Minute))
			row.ID = 63
			err := runner.execute(ctx, row)
			if waits := wait.OnlyRoutine(err); waits != tc.wait || (!tc.wait && err != nil) {
				t.Fatalf("the row's run = %v (a routine wait: %t), want a routine wait %t", err, waits, tc.wait)
			}
			if published := publisher.publishes(); len(published) != tc.publishes {
				t.Fatalf("publishes = %#v, want %d", published, tc.publishes)
			}
		})
	}
}

// A woken role's session claims its role's topic in a call of its own after its first turn starts,
// and makes that claim again, with no limit on its tries, while the listener answers it 503, so
// the topic can stay unheld long after the first turn is recorded. A role message the listener
// answers with no holder stays owed to a launched claim a wake brought back for as long as that
// lasts: it waits, and it is delivered once the session holds its topic. A claim released since,
// or gone, ends the row undelivered.
func TestOutboxRoleMessageToAWokenRoleWaitsUntilItsSessionHoldsItsTopic(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	token := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
	noHolder := fmt.Errorf("publish notice to %s: listener returned 409 Conflict: %w", notify.RoleTopicPrefix+string(token), notify.ErrNoHolder)
	for _, tc := range []struct {
		name string
		// released is a claim an idle release took again since its first turn; else the claim is
		// in state.
		released bool
		state    supervise.ClaimState
		// turned is how long before the row's run the woken role's first turn was recorded.
		turned time.Duration
		// held is that the row waits while the topic is unheld and is delivered once it is.
		held bool
		// publishes is how many publishes the row's one run makes where it is not held.
		publishes int
	}{
		{name: "answered no holder 90 s after the first turn, then held", state: supervise.StateWorking, turned: 90 * time.Second, held: true},
		{name: "answered no holder an hour after the first turn, then held", state: supervise.StateWorking, turned: time.Hour, held: true},
		{name: "the claim released since its first turn", released: true, turned: 90 * time.Second},
		{name: "the claim gone", state: supervise.StateFailed, turned: 90 * time.Second, publishes: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			publisher := &outboxPublisher{err: noHolder}
			runner, sup, pool := hookRunner(t, publisher)
			if tc.released {
				releasedClaim(t, sup, claim.RoleImplementer)
			} else if _, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208",
				Role: claim.RoleImplementer, State: tc.state}, ""); err != nil {
				t.Fatalf("create the implementer's claim: %v", err)
			}
			if _, err := pool.Exec(ctx, `insert into pod_resumes (release_id, project, issue, role, claim, kind, at, first_turn_at)
				values (0, 'legion', 'LEGION-208', 'implementer', $1, 'checks', $2, $3)`,
				string(token), time.Now().Add(-tc.turned-time.Minute), time.Now().Add(-tc.turned)); err != nil {
				t.Fatalf("record the implementer's resume and its first turn: %v", err)
			}
			row := mustOutboxRow(t, "LEGION-208", record.RoleMessage{Role: string(token), Body: "CI settled at head"}, time.Now().Add(-time.Minute))
			row.ID = 64
			err := runner.execute(ctx, row)
			if waits := wait.OnlyRoutine(err); waits != tc.held || (!tc.held && err != nil) {
				t.Fatalf("the row's run with no holder = %v (a routine wait: %t), want a routine wait %t", err, waits, tc.held)
			}
			if !tc.held {
				if published := publisher.publishes(); len(published) != tc.publishes {
					t.Fatalf("publishes = %#v, want %d", published, tc.publishes)
				}
				return
			}
			// The session's claim lands: the row's next run reaches it, and that ends the row.
			publisher.err = nil
			if err := runner.execute(ctx, row); err != nil {
				t.Fatalf("the row's run once the topic is held = %v, want it delivered", err)
			}
			if published := publisher.publishes(); len(published) != 2 {
				t.Fatalf("publishes = %#v, want the held try and the delivery", published)
			}
		})
	}
}

// Role messages reach one role in the order they were made: a role message waits while an older
// role message to the same role is still in the outbox. Two CI messages owed to a role a wake
// brought back wait on their own backoffs while its session claims its topic, and the newer one,
// with fewer attempts, comes due first once the topic is held; it waits, the older one is
// delivered, and the newer one arrives last. A role message to another role waits for none of
// them.
func TestOutboxRoleMessagesToOneRoleArriveOldestFirst(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	publisher := &outboxPublisher{}
	runner, sup, pool := hookRunner(t, publisher)
	token := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
	if _, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208",
		Role: claim.RoleImplementer, State: supervise.StateWorking}, ""); err != nil {
		t.Fatalf("create the working implementer: %v", err)
	}
	if _, err := pool.Exec(ctx, `insert into pod_resumes (release_id, project, issue, role, claim, kind, at, first_turn_at)
		values (0, 'legion', 'LEGION-208', 'implementer', $1, 'checks', now() - interval '5 minutes', now() - interval '4 minutes')`, string(token)); err != nil {
		t.Fatalf("record the implementer's resume and its first turn: %v", err)
	}
	queue := func(role claim.Token, body string) record.OutboxRow {
		t.Helper()
		row := mustOutboxRow(t, "LEGION-208", record.RoleMessage{Role: string(role), Body: body}, time.Now().Add(-time.Minute))
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			row.ID, err = runner.records.EnqueueID(ctx, tx, row)
			return err
		}); err != nil {
			t.Fatalf("queue the role message %q: %v", body, err)
		}
		return row
	}
	older := queue(token, "CI settled at head: the older list")
	tester := queue(mustClaimToken(t, "LEGION-208", claim.RoleTester), "CI settled at head: the tester's list")
	newer := queue(token, "CI settled at head: the newer list")

	// The topic is held, and the newer row comes due first.
	if err := runner.execute(ctx, newer); !wait.OnlyRoutine(err) {
		t.Fatalf("the newer row's run while the older row is queued = %v, want a routine wait", err)
	}
	if err := runner.execute(ctx, tester); err != nil {
		t.Fatalf("the tester's row's run = %v, want it delivered: no older row of its role is queued", err)
	}
	if err := runner.execute(ctx, older); err != nil {
		t.Fatalf("the older row's run = %v, want it delivered", err)
	}
	if _, err := pool.Exec(ctx, `delete from outbox where id = $1`, older.ID); err != nil {
		t.Fatalf("finish the older row: %v", err)
	}
	if err := runner.execute(ctx, newer); err != nil {
		t.Fatalf("the newer row's run once the older row finished = %v, want it delivered", err)
	}
	var bodies []string
	for _, published := range publisher.publishes() {
		bodies = append(bodies, published.message)
	}
	if want := []string{"CI settled at head: the tester's list", "CI settled at head: the older list", "CI settled at head: the newer list"}; !slices.Equal(bodies, want) {
		t.Fatalf("published %q, want %q: the implementer's newest list last", bodies, want)
	}
}

// A released role's debt is read from its resume first: a claim with no open resume ends the row
// undelivered on that one read, and the reads of whether its issue can be woken, which can fail on
// their own, are not made. The claim here is of an issue the daemon keeps no record of, so a read
// of the issue would fail the row's run.
func TestOutboxRoleMessageToAReleasedRoleReadsItsResumeFirst(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	publisher := &outboxPublisher{}
	runner, sup, _ := hookRunner(t, publisher)
	token := mustClaimToken(t, "LEGION-999", claim.RoleImplementer)
	if _, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-999", Issue: "LEGION-999",
		Role: claim.RoleImplementer, Generation: 1, ServingGeneration: 1, State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByReleased,
		Session: "ses-implementer", SessionFile: t.TempDir() + "/session.jsonl"}, ""); err != nil {
		t.Fatalf("create the released implementer: %v", err)
	}
	row := mustOutboxRow(t, "LEGION-208", record.RoleMessage{Role: string(token), Body: "CI settled at head"}, time.Now().Add(-time.Minute))
	row.ID = 65
	if err := runner.execute(ctx, row); err != nil {
		t.Fatalf("the row's run = %v, want it to end undelivered on the resume read", err)
	}
	if published := publisher.publishes(); len(published) != 0 {
		t.Fatalf("publishes = %#v, want none to a released role with no wake coming", published)
	}
}

func TestOutboxGateSeedAppliesApprovedFactAndReturnsApprovalFailure(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	handler := &outboxFactHandler{}
	row := mustOutboxRow(t, "LEGION-208", record.GateSeed{ArtifactID: "artifact-208", Version: 3}, time.Now())
	version := new(int)
	*version = 3
	client := &outboxDispatch{approval: dispatch.Approval{State: "approved", LatestVersion: 3, Version: version, By: dispatch.Actor{Kind: "user", ID: "alice"}}}
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, dispatch: client, handlers: []intake.Handler{handler}, now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}

	if err := runner.execute(context.Background(), row); err != nil {
		t.Fatalf("execute gate seed: %v", err)
	}
	if got := handler.facts(); len(got) != 1 || got[0] != (intake.DispatchArtifact{Key: "LEGION-208", ArtifactID: "artifact-208", Kind: intake.DispatchArtifactApproved, Version: 3, Latest: 3,
		Actor: dispatch.Actor{Kind: "user", ID: "alice"}}) {
		t.Fatalf("gate facts = %#v, want approved artifact naming who approved it", got)
	}

	client.approvalErr = errors.New("Dispatch unavailable")
	if err := runner.execute(context.Background(), row); err == nil || !strings.Contains(err.Error(), "Dispatch unavailable") {
		t.Fatalf("gate seed failure = %v, want approval failure", err)
	}
}

// The seed reads the version Dispatch holds, which may be later than the one the architect
// registered: a later version it did not see is still the current one, as the shipped daemon
// raises the gate to Dispatch's latest version. Approved at that latest version, the gate opens
// there; approved only at an earlier one, the gate moves to the latest version and stays closed; a
// changes request on it closes the gate with its reason. A review carries its reviewer, and a bare
// version names nobody, since no person's review moved it.
func TestOutboxGateSeedRaisesTheGateToTheVersionDispatchHolds(t *testing.T) {
	t.Parallel()
	two, one, reason := 2, 1, "name the rollback path"
	bob := dispatch.Actor{Kind: "user", ID: "bob"}
	for _, tc := range []struct {
		name     string
		approval dispatch.Approval
		want     intake.DispatchArtifact
	}{
		{name: "approved at the later version", approval: dispatch.Approval{State: "approved", LatestVersion: 2, Version: &two, By: bob},
			want: intake.DispatchArtifact{Key: "LEGION-208", ArtifactID: "artifact-208", Kind: intake.DispatchArtifactApproved, Version: 2, Latest: 2, Actor: bob}},
		{name: "approved at the registered version only", approval: dispatch.Approval{State: "stale", LatestVersion: 2, Version: &one, By: bob},
			want: intake.DispatchArtifact{Key: "LEGION-208", ArtifactID: "artifact-208", Kind: intake.DispatchArtifactVersion, Version: 2, Latest: 2}},
		{name: "changes requested at the later version", approval: dispatch.Approval{State: "changes_requested", LatestVersion: 2, Version: &two, Reason: &reason, By: bob},
			want: intake.DispatchArtifact{Key: "LEGION-208", ArtifactID: "artifact-208", Kind: intake.DispatchArtifactChangesRequested, Version: 2, Latest: 2, Reason: reason, Actor: bob}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			handler := &outboxFactHandler{}
			row := mustOutboxRow(t, "LEGION-208", record.GateSeed{ArtifactID: "artifact-208", Version: 1}, time.Now())
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: record.NewStore(), dispatch: &outboxDispatch{approval: tc.approval}, handlers: []intake.Handler{handler}, now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
			if err := runner.execute(context.Background(), row); err != nil {
				t.Fatalf("execute gate seed: %v", err)
			}
			if got := handler.facts(); len(got) != 1 || got[0] != tc.want {
				t.Fatalf("gate facts = %#v, want %#v", got, tc.want)
			}
		})
	}
}

// The seed applies a changes request Dispatch shows on the version registered (or a later one),
// with its reason and the review's place in the issue's event log, so a request whose own event
// was lost still reaches the gate and its architect. The review's place names the fact, so a
// second seed of one version that reads a newer review is a fact of its own, and a seed that reads
// the same review again is not.
func TestOutboxGateSeedAppliesAChangesRequestWithItsMark(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	handler := &outboxFactHandler{}
	reason := "name the rollback path"
	reviewed := time.Date(2026, 10, 23, 17, 0, 0, 0, time.UTC)
	client := &outboxDispatch{approval: dispatch.Approval{State: "changes_requested", LatestVersion: 3, Version: new(3), Reason: &reason, At: reviewed, Seq: 9}}
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: record.NewStore(), dispatch: client, handlers: []intake.Handler{handler}, now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	seed := func() {
		t.Helper()
		if err := runner.execute(context.Background(), mustOutboxRow(t, "LEGION-208", record.GateSeed{ArtifactID: "artifact-208", Version: 3}, time.Now())); err != nil {
			t.Fatalf("execute gate seed: %v", err)
		}
	}
	seed()
	seed()
	first := intake.DispatchArtifact{Key: "LEGION-208", ArtifactID: "artifact-208", Kind: intake.DispatchArtifactChangesRequested, Version: 3, Latest: 3, Reason: reason,
		Mark: record.EventMark{Seq: 9, At: reviewed}}
	if got := handler.facts(); len(got) != 1 || got[0] != first {
		t.Fatalf("gate facts after two seeds of one review = %#v, want the changes request once: %#v", got, first)
	}
	client.approval.Seq, client.approval.At = 12, reviewed.Add(time.Minute)
	seed()
	if got := handler.facts(); len(got) != 2 || got[1].(intake.DispatchArtifact).Mark.Seq != 12 {
		t.Fatalf("gate facts after a seed that read a newer review = %#v, want that review as a second fact", got)
	}
}

// A gate recorded above every version Dispatch holds for its document (a daemon that registered
// the caller's version unchecked could record one) is reset by the next gate seed that reads
// Dispatch below it, the seed a registration of the real version queues at the gate's version, and
// the review the seed read there applies: approved, the gate opens at Dispatch's version; changes
// requested, it stays closed there with the request told. Left above, every review of the real
// latest version would be dropped as a review of an older one.
func TestTheGateSeedResetsAGateAboveTheVersionDispatchHolds(t *testing.T) {
	t.Parallel()
	reason := "name the rollback path"
	for _, tc := range []struct {
		name     string
		approval dispatch.Approval
		open     bool
		told     int
	}{
		{name: "approved at Dispatch's version", approval: dispatch.Approval{State: "approved", LatestVersion: 4, Version: new(4), Seq: 9,
			By: dispatch.Actor{Kind: "user", ID: "alice"}}, open: true},
		{name: "changes requested at Dispatch's version", approval: dispatch.Approval{State: "changes_requested", LatestVersion: 4, Version: new(4), Reason: &reason, Seq: 9}, told: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			ctx := context.Background()
			putOutboxIssue(t, pool, records, record.Issue{Key: "LEGION-208", Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Planning, Generation: 1,
				Status: "in_progress", Rank: "U", HandedOver: true, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				return records.PutGate(ctx, tx, record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 7})
			}); err != nil {
				t.Fatalf("seed the gate above Dispatch's version: %v", err)
			}
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, dispatch: &outboxDispatch{approval: tc.approval},
				handlers: []intake.Handler{engine}, now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
			if err := runner.execute(ctx, mustOutboxRow(t, "LEGION-208", record.GateSeed{ArtifactID: "artifact-208", Version: 7, Generation: 1}, time.Now())); err != nil {
				t.Fatalf("execute gate seed: %v", err)
			}
			var gate *record.DesignGate
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				gates, err := records.GatesOf(ctx, tx, "LEGION-208")
				gate = record.SpecGate(gates)
				return err
			}); err != nil || gate == nil {
				t.Fatalf("read the gate: %#v, %v", gate, err)
			}
			open := gate.ApprovedVersion != nil && *gate.ApprovedVersion == gate.LatestVersion
			if gate.LatestVersion != 4 || open != tc.open {
				t.Fatalf("gate after the seed = %#v, want it at Dispatch's version 4 with open=%t", gate, tc.open)
			}
			var told int
			if err := pool.QueryRow(ctx, `select count(*) from outbox where kind = 'notice' and issue = 'LEGION-208' and payload->>'kind' = 'design-changes-requested'`).Scan(&told); err != nil || told != tc.told {
				t.Fatalf("design-changes-requested notices = %d, %v; want %d", told, err, tc.told)
			}
		})
	}
}

func TestOutboxLingerAppliesExpirationAndReturnsHandlerFailure(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	handler := &outboxFactHandler{}
	row := mustOutboxRow(t, "LEGION-208", record.LingerClose{Generation: 7}, time.Now())
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", handlers: []intake.Handler{handler}, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}

	if err := runner.execute(context.Background(), row); err != nil {
		t.Fatalf("execute linger close: %v", err)
	}
	if got := handler.facts(); len(got) != 1 || got[0] != (intake.LingerExpired{Issue: "LEGION-208", Generation: 7}) {
		t.Fatalf("linger facts = %#v, want expiration", got)
	}

	runner.handlers = []intake.Handler{&outboxFactHandler{err: errors.New("record unavailable")}}
	failingRow := mustOutboxRow(t, "LEGION-208", record.LingerClose{Generation: 8}, time.Now())
	if err := runner.execute(context.Background(), failingRow); err == nil || !strings.Contains(err.Error(), "record unavailable") {
		t.Fatalf("linger failure = %v, want handler failure", err)
	}
}

func TestOutboxWorkspaceRemovalUsesDeterministicLocationAndReturnsFailure(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	// A workspace removal is the expiry of the tree's linger, so the tree lingers when it runs.
	until := time.Now().Add(-time.Minute)
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Done, Generation: 2, Status: "done", LingerUntil: &until}
	putOutboxIssue(t, pool, records, issue)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	row := mustOutboxRow(t, issue.Key, record.WorkspaceRemove{Linger: issue.Generation}, time.Now())
	var removed workspace.Workspace
	var runner *outbox
	runner = &outbox{
		dispatchProject: "LEGION",
		pool:            pool, records: records, supervisor: sup, project: "legion", log: quietLogger(),
		stateDir: t.TempDir(),
		acts: outboxActs{remove: func(_ context.Context, got workspace.Workspace, store sync.Locker) error {
			removed = got
			// The removal is handed its repository's store lock, the one its provisions are, not
			// held: workspace.Remove takes it, and lets it go before it deletes the workspace's files.
			shared, release := runner.provisions.stores.take(got.Clone, runner.acts.CloneLockAcross)
			if store != sync.Locker(shared) {
				release()
				t.Errorf("the removal was handed store lock %p, want its repository's %p", store, shared)
			} else if !takenFree(lockBeside(shared, release)) {
				t.Error("the removal was handed its repository's store lock held, want it free for workspace.Remove to take")
			}
			return nil
		}},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
		now: time.Now,
	}

	if err := runner.execute(context.Background(), row); err != nil {
		t.Fatalf("execute workspace removal: %v", err)
	}
	if want, _ := workspace.Location(runner.stateDir, ghrepo.MustParse(issue.Repo), row.Issue); removed != want {
		t.Fatalf("removed workspace = %#v, want %#v", removed, want)
	}

	runner.acts = outboxActs{remove: func(context.Context, workspace.Workspace, sync.Locker) error { return errors.New("remove failed") }}
	if err := runner.execute(context.Background(), row); err == nil || !strings.Contains(err.Error(), "remove failed") {
		t.Fatalf("workspace removal failure = %v, want remove failure", err)
	}
}

func TestOutboxSuperviseStartsResumesSuspendsStopsAndDeduplicatesDelivery(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Planning, Generation: 1, Status: "in_progress"}
	putOutboxIssue(t, pool, records, issue)
	sup, runtime := newOutboxSupervisor(t, "legion", t.TempDir())
	provisioned := 0
	runner := &outbox{log: quietLogger(),
		dispatchProject: "LEGION",
		pool:            pool, records: records, supervisor: sup, trees: outboxTreeStore(t, pool, issue.Tree), tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			provisioned++
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
		}},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
		now: time.Now,
	}
	row := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RolePlanner, Task: "Plan it.", Generation: issue.Generation}, time.Now())
	row.ID = 57

	if err := runner.execute(context.Background(), row); err != nil {
		t.Fatalf("start claim: %v", err)
	}
	if err := runner.execute(context.Background(), row); err != nil {
		t.Fatalf("repeat start delivery: %v", err)
	}
	token, err := claim.NewToken("legion", issue.Key, claim.RolePlanner)
	if err != nil {
		t.Fatalf("claim token: %v", err)
	}
	machine, found := sup.Machine(token)
	if !found {
		t.Fatal("supervisor has no created planner claim")
	}
	if got := machine.Claim(); got.State != supervise.StateLaunching || got.Pending == nil || got.Pending.ID != "outbox:57" || provisioned != 1 || len(runtime.CallsOf("Spawn")) != 1 {
		t.Fatalf("started claim = %+v, provisions=%d spawns=%d", got, provisioned, len(runtime.CallsOf("Spawn")))
	}
	if err := machine.Handle(context.Background(), supervise.RequestRegister{Claim: token, Generation: 1, Session: "ses-plan", SessionFile: "/tmp/plan.jsonl"}); err != nil {
		t.Fatalf("register planner: %v", err)
	}
	if err := machine.Handle(context.Background(), supervise.RequestReady{Claim: token, Generation: 1, Session: "ses-plan"}); err != nil {
		t.Fatalf("ready planner: %v", err)
	}
	if err := runner.execute(context.Background(), mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "suspend", Tree: issue.Tree, Role: claim.RolePlanner, Generation: issue.Generation}, time.Now())); err != nil {
		t.Fatalf("suspend planner: %v", err)
	}
	if got := machine.Claim().State; got != supervise.StateSuspended {
		t.Fatalf("claim state after suspend = %s, want suspended", got)
	}
	if err := runner.execute(context.Background(), mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RolePlanner, Generation: issue.Generation}, time.Now())); err != nil {
		t.Fatalf("resume planner: %v", err)
	}
	if len(runtime.CallsOf("Resume")) != 1 {
		t.Fatalf("resume calls = %d, want one", len(runtime.CallsOf("Resume")))
	}
	// A tree's close is the expiry of its linger.
	until := time.Now().Add(-time.Minute)
	issue.Phase, issue.Status, issue.LingerUntil = phase.Done, "done", &until
	putOutboxIssue(t, pool, records, issue)
	if err := runner.execute(context.Background(), mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "tree_close", Tree: issue.Tree, Role: claim.RolePlanner, Generation: issue.Generation, Linger: issue.Generation}, time.Now())); err != nil {
		t.Fatalf("close the planner's tree: %v", err)
	}
	if got := machine.Claim().State; got != supervise.StateRetired {
		t.Fatalf("claim state after its tree's close = %s, want retired", got)
	}
}

// The stop of a task stops the process of the step it ran with the session kept (workflow's
// stopTask holds the issue, then writes the op step_stop): the executor suspends the claim as a
// suspend row does, with the daemon as the source, so the session stays, the runtime's process is
// suspended once, and an idle release that reaches the claim afterwards cannot take the
// suspension over, since a release ranks below the daemon (supervise's suspendedAgain). The
// suspend row is the twin: one body serves both ops.
func TestAStepStopSuspendsTheClaimAsTheDaemonAndKeepsItsSession(t *testing.T) {
	t.Parallel()
	for _, op := range []record.SuperviseOp{"step_stop", "suspend"} {
		t.Run(string(op), func(t *testing.T) {
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Testing, Generation: 1, Status: "testing"}
			putOutboxIssue(t, pool, records, issue)
			sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
			runner := &outbox{log: quietLogger(), dispatchProject: "LEGION",
				pool: pool, records: records, supervisor: sup, trees: outboxTreeStore(t, pool, issue.Tree), tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
				acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
					return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
				}},
				owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
				now: time.Now,
			}
			start := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleTester, Task: "Test it.", Generation: issue.Generation}, time.Now())
			start.ID = 57
			if err := runner.execute(ctx, start); err != nil {
				t.Fatalf("start the tester: %v", err)
			}
			token, err := claim.NewToken("legion", issue.Key, claim.RoleTester)
			if err != nil {
				t.Fatal(err)
			}
			machine, found := sup.Machine(token)
			if !found {
				t.Fatal("the supervisor has no tester claim")
			}
			if err := machine.Handle(ctx, supervise.RequestRegister{Claim: token, Generation: 1, Session: "ses-test", SessionFile: "/tmp/test.jsonl"}); err != nil {
				t.Fatalf("register the tester: %v", err)
			}
			if err := machine.Handle(ctx, supervise.RequestReady{Claim: token, Generation: 1, Session: "ses-test"}); err != nil {
				t.Fatalf("ready the tester: %v", err)
			}
			// The stop holds the issue before it stops the step, in the fact's transaction.
			issue.Phase, issue.Hold = phase.Held, &record.Hold{From: phase.Testing, Reason: record.HoldTaskStopped}
			putOutboxIssue(t, pool, records, issue)
			stop := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: op, Tree: issue.Tree, Role: claim.RoleTester, Generation: issue.Generation,
				Reason: "task a of LEGION-208 was stopped by its owner"}, time.Now())
			stop.ID = 58
			if err := runner.execute(ctx, stop); err != nil {
				t.Fatalf("run the %s row: %v", op, err)
			}
			if got := machine.Claim(); got.State != supervise.StateSuspended || got.SuspendedBy != supervise.SuspendedByDaemon ||
				got.Session != "ses-test" || got.SessionFile != "/tmp/test.jsonl" || len(rt.CallsOf("Suspend")) != 1 {
				t.Fatalf("after the %s row the tester is %s by %q on %q (%q) after %d suspensions, want suspended once by the daemon with its session kept",
					op, got.State, got.SuspendedBy, got.Session, got.SessionFile, len(rt.CallsOf("Suspend")))
			}
			if err := machine.Handle(ctx, supervise.RequestSuspend{Claim: token, Reason: "the pod is idle", By: supervise.SuspendedByReleased}); err != nil {
				t.Fatalf("an idle release of the stopped tester: %v", err)
			}
			if got := machine.Claim(); got.State != supervise.StateSuspended || got.SuspendedBy != supervise.SuspendedByDaemon || got.Session != "ses-test" {
				t.Fatalf("after an idle release the tester is %s by %q on %q, want the daemon's suspension kept with its session", got.State, got.SuspendedBy, got.Session)
			}
		})
	}
}

// A start queued before its tree closed, backing off, reaches its claim after the close's suspend.
// Linger holds the member where it stood, so the start finishes without resuming the worker, and
// records no start, so the close's suspend still applies if it runs later. Once re-admission ends
// the linger, the same start resumes the worker.
func TestAStartOnALingeringTreeResumesNothing(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	ctx := context.Background()
	until := time.Now().Add(time.Hour)
	root := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "root", Phase: phase.Done, Generation: 1, Status: "done", Rank: "U", LingerUntil: &until}
	putOutboxIssue(t, pool, records, root)
	parent := root.Key
	child := record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: root.Key, Parent: &parent, Title: "child", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "V"}
	putOutboxIssue(t, pool, records, child)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	token, err := claim.NewToken("legion", child.Key, claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: root.Key, Issue: child.Key, Role: claim.RoleTester, Generation: 1,
		State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByDaemon, Session: "ses_tester", SessionFile: "/sessions/tester.jsonl"}, "")
	if err != nil {
		t.Fatal(err)
	}
	runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), log: quietLogger(), now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	start := mustOutboxRow(t, child.Key, record.SuperviseRequest{Op: "start", Tree: root.Key, Role: claim.RoleTester, Generation: 1, Phase: phase.Testing, Task: "Carry on testing."}, time.Now())
	start.ID = 57

	if err := runner.execute(ctx, start); err != nil {
		t.Fatalf("start on the lingering tree = %v, want finished without acting", err)
	}
	if got := machine.Claim(); got.State != supervise.StateSuspended || got.LastStartRow != 0 || len(rt.CallsOf("Resume")) != 0 {
		t.Fatalf("tester after a start on the lingering tree = %s with last start %d and %d resumes, want suspended, no start recorded, none",
			got.State, got.LastStartRow, len(rt.CallsOf("Resume")))
	}
	root.LingerUntil = nil
	putOutboxIssue(t, pool, records, root)
	if err := runner.execute(ctx, start); err != nil {
		t.Fatalf("start once the tree runs again: %v", err)
	}
	if got := machine.Claim(); got.LastStartRow != 57 || len(rt.CallsOf("Resume")) != 1 {
		t.Fatalf("tester once the tree runs again = %s with last start %d and %d resumes, want resumed by row 57", got.State, got.LastStartRow, len(rt.CallsOf("Resume")))
	}
}

// The architect's retry of a held phase enqueues a start for the claim that failed. The executor
// relaunches it; before, it went straight to the delivery, which a failed claim refuses, and the row
// retried forever while the issue sat in its phase with no worker.
func TestOutboxStartRelaunchesAFailedClaim(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress"}
	putOutboxIssue(t, pool, records, issue)
	sup, runtime := newOutboxSupervisor(t, "legion", t.TempDir())
	token, err := claim.NewToken("legion", issue.Key, claim.RoleImplementer)
	if err != nil {
		t.Fatalf("claim token: %v", err)
	}
	machine, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{
		Token: token, Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: claim.RoleImplementer, State: supervise.StateQueued,
	}, "")
	if err != nil {
		t.Fatalf("create implementer claim: %v", err)
	}
	runtime.ScriptSpawn(fake.SpawnResult{Err: errors.New("pane launch failed")}, fake.SpawnResult{Err: errors.New("pane launch failed")})
	_ = machine.Handle(context.Background(), supervise.RequestSpawn{Claim: token})
	if got := machine.Claim().State; got != supervise.StateFailed {
		t.Fatalf("claim state = %s, want failed", got)
	}
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	row := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleImplementer, Task: "Continue. Reason: retry held phase.", Generation: issue.Generation}, time.Now())
	row.ID = 91

	if err := runner.execute(context.Background(), row); err != nil {
		t.Fatalf("start the failed claim: %v", err)
	}
	if got := machine.Claim(); got.State != supervise.StateLaunching || got.Budgets != (supervise.Budgets{}) || got.Pending == nil || got.Pending.ID != "outbox:91" {
		t.Fatalf("retried claim = %+v, want launching with fresh budgets and the retry task pending", got)
	}
}

// A claim that holds its phase's task when a re-admitted tree's promotion starts it (its launches
// failed, the tree's close retired it, or it never got past queued) is given that task once it is
// ready. The promotion's start carries the phase's resume task, which is not delivered as well,
// whichever of the start and the close's queued suspend runs first: one prompt, not two.
func TestAResumeStartGivesAClaimHoldingThePhasesTaskThatTaskOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		hold func(t *testing.T, machine *supervise.Machine, token claim.Token, rt *fake.Runtime)
	}{
		{name: "failed", hold: failTheClaim},
		{name: "retired by the tree's close", hold: func(t *testing.T, machine *supervise.Machine, token claim.Token, rt *fake.Runtime) {
			failTheClaim(t, machine, token, rt)
			if err := machine.Handle(context.Background(), supervise.RequestTreeClose{Claim: token}); err != nil {
				t.Fatalf("close the failed claim's tree: %v", err)
			}
		}},
		{name: "booting", hold: func(*testing.T, *supervise.Machine, claim.Token, *fake.Runtime) {}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			ctx := context.Background()
			issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Testing, Generation: 1, Status: "testing"}
			putOutboxIssue(t, pool, records, issue)
			sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
			token, err := claim.NewToken("legion", issue.Key, claim.RoleTester)
			if err != nil {
				t.Fatal(err)
			}
			machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: claim.RoleTester, State: supervise.StateQueued}, "")
			if err != nil {
				t.Fatal(err)
			}
			if err := machine.Handle(ctx, supervise.RequestDeliver{Claim: token, Task: "Test it.", ID: "outbox:40", Phase: phase.Testing, Generation: 1}); err != nil {
				t.Fatalf("queue the tester's task: %v", err)
			}
			tc.hold(t, machine, token, rt)
			if got := machine.Claim().Pending; got == nil || got.ID != "outbox:40" {
				t.Fatalf("tester's pending task = %+v, want it holding outbox:40", got)
			}
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
				acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
					return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
				}},
				owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
				now: time.Now,
			}
			suspend := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "suspend", Tree: issue.Tree, Role: claim.RoleTester, Generation: 1}, time.Now())
			suspend.ID = 60
			start := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleTester, Generation: 1, Phase: phase.Testing,
				Task: "Carry on testing.", ResumeTask: true}, time.Now())
			start.ID = 92

			// The close's suspend may run first: it finishes without acting on a claim that runs
			// nothing, and a booting claim refuses it until its agent registers.
			_ = runner.execute(ctx, suspend)
			if err := runner.execute(ctx, start); err != nil {
				t.Fatalf("resume start = %v, want it finished with the held task left to go", err)
			}
			if err := runner.execute(ctx, suspend); err != nil {
				t.Fatalf("the close's suspend after the start = %v, want it finished as superseded", err)
			}
			if got := machine.Claim(); got.State != supervise.StateLaunching || got.Pending == nil || got.Pending.ID != "outbox:40" || got.Pending.Task != "Test it." {
				t.Fatalf("tester after the resume start = %s holding %+v, want launching holding outbox:40 alone", got.State, got.Pending)
			}
		})
	}
}

// failTheClaim fails a queued claim's launches until it is failed.
func failTheClaim(t *testing.T, machine *supervise.Machine, token claim.Token, rt *fake.Runtime) {
	t.Helper()
	rt.ScriptSpawn(fake.SpawnResult{Err: errors.New("pane launch failed")}, fake.SpawnResult{Err: errors.New("pane launch failed")})
	_ = machine.Handle(context.Background(), supervise.RequestSpawn{Claim: token})
	if got := machine.Claim().State; got != supervise.StateFailed {
		t.Fatalf("tester after its launches failed = %s, want failed", got)
	}
}

// A resume start holds back its task only for a held task the claim will still work: one of the
// same generation and phase, not yet confirmed or confirmed in the turn the claim is working. A
// held task of an earlier phase or generation is not the phase's task, and a confirmed task on a
// launch whose outcome was uncertain is over (its relaunch retires it). In each of those the start
// tries to deliver its own task, and its row is retried until the claim can take it.
func TestAResumeStartDeliversItsTaskUnlessTheClaimHoldsTheOneItResumes(t *testing.T) {
	t.Parallel()
	confirmed := time.Now().Add(-time.Minute)
	for _, tc := range []struct {
		name  string
		claim supervise.Claim
	}{
		{name: "a held task of an earlier phase", claim: supervise.Claim{State: supervise.StateQueued,
			Pending: &supervise.Delivery{ID: "outbox:30", Task: "Implement it.", Generation: 1, Phase: phase.Implementing}}},
		{name: "a held task of an earlier generation", claim: supervise.Claim{State: supervise.StateQueued,
			Pending: &supervise.Delivery{ID: "outbox:30", Task: "Run the retro.", Generation: 0, Phase: phase.Retro}}},
		{name: "a confirmed task on an uncertain launch", claim: supervise.Claim{State: supervise.StateLaunchUncertain, Session: "ses_impl", SessionFile: "/sessions/impl.jsonl",
			Pending: &supervise.Delivery{ID: "outbox:30", Task: "Run the retro.", Generation: 1, Phase: phase.Retro, ConfirmedAt: confirmed}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			ctx := context.Background()
			issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Retro, Generation: 1, Status: "retro"}
			putOutboxIssue(t, pool, records, issue)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			token, err := claim.NewToken("legion", issue.Key, claim.RoleImplementer)
			if err != nil {
				t.Fatal(err)
			}
			held := tc.claim
			held.Token, held.Project, held.Tree, held.Issue, held.Role = token, "legion", issue.Tree, issue.Key, claim.RoleImplementer
			if _, _, err := createPinnedForTest(t, sup, ctx, held, ""); err != nil {
				t.Fatal(err)
			}
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
			start := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleImplementer, Generation: 1, Phase: phase.Retro,
				Task: "Carry on the retro.", ResumeTask: true}, time.Now())
			start.ID = 92

			if err := runner.execute(ctx, start); err == nil || !strings.Contains(err.Error(), "deliver to claim") {
				t.Fatalf("resume start = %v, want it to deliver its own task and be retried until the claim takes it", err)
			}
		})
	}
}

// A death in a turn takes the task back unconfirmed and marked interrupted, for the relaunch to
// send behind the sentence saying so; one that keeps dying is held (failed) with that task. When a
// re-admitted tree's promotion then starts the claim, its resume task is the same work, so the
// start delivers nothing more: the claim, relaunched, holds the interrupted task alone.
func TestAResumeStartMeetingATaskADeathTookBackDeliversNothingMore(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		state supervise.ClaimState
	}{
		{name: "relaunching after the death", state: supervise.StateLaunching},
		{name: "held after deaths kept coming", state: supervise.StateFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			ctx := context.Background()
			issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Implementing, Generation: 2, Status: "in_progress"}
			putOutboxIssue(t, pool, records, issue)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			token, err := claim.NewToken("legion", issue.Key, claim.RoleImplementer)
			if err != nil {
				t.Fatal(err)
			}
			interrupted := supervise.Delivery{ID: "interrupted-task", Task: "Implement it.", Phase: phase.Implementing, Generation: issue.Generation,
				QueuedAt: time.Now(), DeliveredAt: time.Now(), Interrupted: true}
			held := supervise.Claim{Token: token, Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: claim.RoleImplementer, State: tc.state,
				Generation: 3, Session: "ses-impl", SessionFile: "/tmp/impl.jsonl", Pending: &interrupted}
			if tc.state == supervise.StateFailed {
				held.Budgets = supervise.Budgets{Deaths: 3}
			}
			machine, _, err := createPinnedForTest(t, sup, ctx, held, "")
			if err != nil {
				t.Fatal(err)
			}
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
			start := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleImplementer, Generation: issue.Generation, Phase: phase.Implementing,
				Task: "Carry on implementing.", ResumeTask: true}, time.Now())
			start.ID = 92

			if err := runner.execute(ctx, start); err != nil {
				t.Fatalf("resume start = %v, want it finished with the interrupted task left to go", err)
			}
			if got := machine.Claim(); got.State != supervise.StateLaunching || got.Pending == nil || got.Pending.ID != interrupted.ID || !got.Pending.Interrupted {
				t.Fatalf("implementer after the resume start = %s holding %+v, want launching with the interrupted task alone", got.State, got.Pending)
			}
		})
	}
}

// A resume start holds back its task for a confirmed task of its generation and phase while the
// claim is working that task's turn: the claim is doing the work the resume task asks for.
func TestAResumeStartHoldsBackItsTaskForTheTurnTheClaimIsWorking(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	ctx := context.Background()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Retro, Generation: 1, Status: "retro"}
	putOutboxIssue(t, pool, records, issue)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	token, err := claim.NewToken("legion", issue.Key, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: claim.RoleImplementer,
		State: supervise.StateWorking, Session: "ses_impl", SessionFile: "/sessions/impl.jsonl",
		Pending: &supervise.Delivery{ID: "outbox:30", Task: "Run the retro.", Generation: 1, Phase: phase.Retro, ConfirmedAt: time.Now().Add(-time.Minute)}}, "")
	if err != nil {
		t.Fatal(err)
	}
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	start := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleImplementer, Generation: 1, Phase: phase.Retro,
		Task: "Carry on the retro.", ResumeTask: true}, time.Now())
	start.ID = 92

	if err := runner.execute(ctx, start); err != nil {
		t.Fatalf("resume start = %v, want it finished with the working turn's task left alone", err)
	}
	if got := machine.Claim(); got.State != supervise.StateWorking || got.Pending == nil || got.Pending.ID != "outbox:30" {
		t.Fatalf("implementer after the resume start = %s holding %+v, want working on outbox:30", got.State, got.Pending)
	}
}

// A tree's close and its workspace removal belong to the linger they expired. A row still backing
// off when re-admission ends the linger (a release the runtime refused) finishes without acting:
// it neither retires the claim the tree's new run relaunched, with the task it holds, nor removes
// the workspace that run works in.
func TestALingerExpiryRowAfterReadmissionActsOnNothing(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	ctx := context.Background()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Testing, Generation: 1, Status: "testing"}
	putOutboxIssue(t, pool, records, issue)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	removals := 0
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, trees: outboxTreeStore(t, pool, issue.Tree), tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		acts: outboxActs{
			provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
				return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
			},
			remove: func(context.Context, workspace.Workspace, sync.Locker) error { removals++; return nil },
		},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
		now: time.Now,
	}
	if err := runner.execute(ctx, mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleTester, Generation: 1, Phase: phase.Testing,
		Task: "Carry on testing.", ResumeTask: true}, time.Now())); err != nil {
		t.Fatalf("the new run's start: %v", err)
	}
	token, err := claim.NewToken("legion", issue.Key, claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	machine, _ := sup.Machine(token)

	if err := runner.execute(ctx, mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "tree_close", Tree: issue.Tree, Role: claim.RoleTester, Generation: 1, Linger: 1}, time.Now())); err != nil {
		t.Fatalf("the late tree close = %v, want it finished without acting", err)
	}
	if got := machine.Claim(); got.State != supervise.StateLaunching || got.Pending == nil || len(rt.CallsOf("Release")) != 0 {
		t.Fatalf("tester after the late tree close = %s holding %+v with %d releases, want launching with its task, none", got.State, got.Pending, len(rt.CallsOf("Release")))
	}
	if err := runner.execute(ctx, mustOutboxRow(t, issue.Key, record.WorkspaceRemove{Linger: 1}, time.Now())); err != nil {
		t.Fatalf("the late workspace removal = %v, want it finished without acting", err)
	}
	if removals != 0 {
		t.Fatalf("workspace removals after re-admission = %d, want none", removals)
	}
}

// A child keeps its generation across re-admission, so a linger's expiry rows name the root
// generation whose linger they expire. When the re-admitted tree is closed again, a row the first
// linger's expiry wrote, still backing off, acts on nothing in the second linger: it neither
// retires the relaunched worker nor removes its workspace. The second linger's own rows do.
func TestAnEarlierLingersRowsActOnNothingInALaterLinger(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	ctx := context.Background()
	until := time.Now().Add(2 * time.Hour)
	root := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "root", Phase: phase.Done, Generation: 4, Status: "done", Rank: "U", LingerUntil: &until}
	putOutboxIssue(t, pool, records, root)
	parent := root.Key
	child := record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: root.Key, Parent: &parent, Title: "child", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "V"}
	putOutboxIssue(t, pool, records, child)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	token, err := claim.NewToken("legion", child.Key, claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: root.Key, Issue: child.Key, Role: claim.RoleTester, State: supervise.StateQueued}, "")
	if err != nil {
		t.Fatal(err)
	}
	removals := 0
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, trees: outboxTreeStore(t, pool, root.Key), tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		acts:          outboxActs{remove: func(context.Context, workspace.Workspace, sync.Locker) error { removals++; return nil }},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
		now: time.Now,
	}
	closeOf := func(linger uint64) record.OutboxRow {
		return mustOutboxRow(t, child.Key, record.SuperviseRequest{Op: "tree_close", Tree: root.Key, Role: claim.RoleTester, Generation: child.Generation, Linger: linger}, time.Now())
	}
	removalOf := func(linger uint64) record.OutboxRow {
		return mustOutboxRow(t, child.Key, record.WorkspaceRemove{Linger: linger}, time.Now())
	}

	for _, row := range []record.OutboxRow{closeOf(3), removalOf(3)} {
		if err := runner.execute(ctx, row); err != nil {
			t.Fatalf("the first linger's %s row in the second linger = %v, want it finished without acting", row.Kind, err)
		}
	}
	if got := machine.Claim().State; got != supervise.StateQueued || removals != 0 || len(rt.CallsOf("Release")) != 0 {
		t.Fatalf("after the first linger's rows: tester %s, %d removals, %d releases; want it untouched", got, removals, len(rt.CallsOf("Release")))
	}
	for _, row := range []record.OutboxRow{closeOf(4), removalOf(4)} {
		if err := runner.execute(ctx, row); err != nil {
			t.Fatalf("the second linger's %s row: %v", row.Kind, err)
		}
	}
	if got := machine.Claim().State; got != supervise.StateRetired || removals != 1 {
		t.Fatalf("after the second linger's rows: tester %s, %d removals; want retired and the workspace removed", got, removals)
	}
}

// A queued root that never ran joins the live tree it is made a child of. A workspace removal its
// own former tree's linger queued, still backing off, names that tree, and finishes without acting
// even when its new tree lingers at the same root generation: the adopted work goes on in its
// workspace. A removal its new tree's linger queued removes it.
func TestAWorkspaceRemovalOfATreeTheIssueLeftActsOnNothing(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	ctx := context.Background()
	until := time.Now().Add(2 * time.Hour)
	root := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "root", Phase: phase.Done, Generation: 4, Status: "done", Rank: "U", LingerUntil: &until}
	putOutboxIssue(t, pool, records, root)
	parent := root.Key
	adopted := record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: root.Key, Parent: &parent, Title: "adopted", Phase: phase.Planning, Generation: 5, Status: "in_progress", Rank: "V"}
	putOutboxIssue(t, pool, records, adopted)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	removals := 0
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, trees: outboxTreeStore(t, pool, root.Key), tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		acts:          outboxActs{remove: func(context.Context, workspace.Workspace, sync.Locker) error { removals++; return nil }},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
		now: time.Now,
	}

	if err := runner.execute(ctx, mustOutboxRow(t, adopted.Key, record.WorkspaceRemove{Linger: root.Generation, Tree: adopted.Key}, time.Now())); err != nil {
		t.Fatalf("the former tree's removal = %v, want it finished without acting", err)
	}
	if removals != 0 {
		t.Fatalf("workspace removals after the former tree's row = %d, want none", removals)
	}
	if err := runner.execute(ctx, mustOutboxRow(t, adopted.Key, record.WorkspaceRemove{Linger: root.Generation, Tree: root.Key}, time.Now())); err != nil {
		t.Fatalf("the new tree's removal: %v", err)
	}
	if removals != 1 {
		t.Fatalf("workspace removals after the new tree's row = %d, want the workspace removed", removals)
	}
}

// A linger's workspace removal waits until the close has retired every claim of the issue. A
// worker whose release the runtime refused still runs in that workspace. The close reserved the
// tree's cleanup before its release failed, so the tree's re-admission waits for that cleanup: the
// removal of the ended linger then finishes without acting, and the retried close retires the
// worker and confirms the cleanup, after which the tree's next run relaunches the retired worker
// and provisions its workspace again.
func TestAWorkspaceIsRemovedOnlyOnceTheCloseRetiredEveryClaim(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	ctx := context.Background()
	until := time.Now().Add(-time.Minute)
	root := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "root", Phase: phase.Done, Generation: 3, Status: "done", Rank: "U", LingerUntil: &until}
	putOutboxIssue(t, pool, records, root)
	parent := root.Key
	child := record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: root.Key, Parent: &parent, Title: "child", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "V"}
	putOutboxIssue(t, pool, records, child)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	token, err := claim.NewToken("legion", child.Key, claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: root.Key, Issue: child.Key, Role: claim.RoleTester, State: supervise.StateQueued}, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: token}); err != nil {
		t.Fatalf("launch the tester: %v", err)
	}
	rt.FailReleaseOf(token, errors.New("the pane did not exit"))
	removals := 0
	trees := outboxTreeStore(t, pool, root.Key)
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, trees: trees, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		acts:          outboxActs{remove: func(context.Context, workspace.Workspace, sync.Locker) error { removals++; return nil }},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
		now: time.Now,
	}
	closeRow := mustOutboxRow(t, child.Key, record.SuperviseRequest{Op: "tree_close", Tree: root.Key, Role: claim.RoleTester, Generation: 1, Linger: 3}, time.Now())
	removal := mustOutboxRow(t, child.Key, record.WorkspaceRemove{Linger: 3}, time.Now())

	if err := runner.execute(ctx, closeRow); err == nil {
		t.Fatal("the close with the release refused = nil, want the refusal so the row retries")
	}
	if err := runner.execute(ctx, removal); err == nil || removals != 0 {
		t.Fatalf("the removal with the tester still %s = %v after %d removals, want it waiting for the close", machine.Claim().State, err, removals)
	}
	root.Generation, root.Phase, root.Status, root.LingerUntil = 4, phase.Admitted, "in_progress", nil
	putOutboxIssue(t, pool, records, root)
	if _, err := trees.OpenTreeLifecycle(ctx, "legion", root.Key, treelifecycle.AuthorityWorkflow); !errors.Is(err, treelifecycle.ErrCleanupReserved) {
		t.Fatalf("re-admission while the close's cleanup is reserved = %v, want the reservation's wait", err)
	}
	if err := runner.execute(ctx, removal); err != nil || removals != 0 {
		t.Fatalf("the ended linger's removal = %v after %d removals, want it finished without acting", err, removals)
	}
	rt.FailReleaseOf(token, nil)
	if err := runner.execute(ctx, closeRow); err != nil {
		t.Fatalf("the reserved close retried after re-admission: %v", err)
	}
	if got := machine.Claim().State; got != supervise.StateRetired {
		t.Fatalf("tester after the reserved close's retry = %s, want retired", got)
	}
	if opened, err := trees.OpenTreeLifecycle(ctx, "legion", root.Key, treelifecycle.AuthorityWorkflow); err != nil || opened.Epoch != 2 {
		t.Fatalf("re-admission once the cleanup confirmed = %+v, %v; want the tree's epoch 2", opened, err)
	}
}

// The architect's retry of a held phase writes a start carrying the retry task. The relaunched
// claim still holds the task it was started with, so the retry task waits behind it and its row
// is retried until that task's turn is over. That turn can finish the phase: the implementer
// completes, the transition starts the tester, and the implementer stays live, idle once its turn
// ends. The waiting start was written for a phase the issue has left, and it neither relaunches the
// implementer nor hands it that phase, which would have it push to the pull request its tester is
// testing.
func TestOutboxRetryStartForAPhaseTheIssueLeftRelaunchesNothing(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	ctx := context.Background()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Held, Hold: &record.Hold{From: phase.Implementing}, Generation: 1, Status: "in_progress"}
	putOutboxIssue(t, pool, records, issue)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutPullRequest(ctx, tx, record.PullRequest{Issue: issue.Key, Repo: "acme/widgets", Number: 114, Branch: "legion/LEGION-208", HeadSHA: "f8f30933", Failing: []string{}, State: record.PullRequestOpen})
	}); err != nil {
		t.Fatalf("put the pull request: %v", err)
	}
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	token, err := claim.NewToken("legion", issue.Key, claim.RoleImplementer)
	if err != nil {
		t.Fatalf("claim token: %v", err)
	}
	// The held implementer: its launch budget spent, its session kept, and the task it was started
	// with still pending.
	machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{
		Token: token, Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: claim.RoleImplementer, State: supervise.StateFailed,
		Generation: 3, Session: "ses-impl", SessionFile: "/tmp/impl.jsonl",
		Pending: &supervise.Delivery{ID: "outbox:60", Task: "Continue Workflow. Issue: LEGION-208. Phase: implementing.", QueuedAt: time.Now()},
	}, "")
	if err != nil {
		t.Fatalf("create the held implementer: %v", err)
	}
	conn := fake.NewConn()
	sup.deps.Conns.(*fake.Conns).Register(token, conn)
	engine := workflow.New(records, workflow.Config{Project: "legion", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	clock := time.Now().Add(time.Minute)
	runner := &outbox{
		dispatchProject: "LEGION",
		pool:            pool, records: records, supervisor: sup, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		dispatch: &outboxDispatch{issue: dispatch.Issue{Key: issue.Key, Status: "in_progress"}}, notices: &outboxPublisher{},
		handlers: []intake.Handler{engine}, now: func() time.Time { return clock }, log: quietLogger(),
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
		}},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock },
	}

	// The architect retries the held phase, and the outbox relaunches the implementer's session.
	// The retry puts the issue back at work, so admission's own pass gives it the slot its worker
	// needs (holdSlot); without it the start carrying the retry task would wait in the outbox for
	// one and never be the row this test watches being retried.
	if _, err := intake.ApplyFact(ctx, pool, "api", "retry:LEGION-208", intake.RetryOrEscalate{Issue: issue.Key, Decision: intake.RetryDecision}, engine); err != nil {
		t.Fatalf("apply the retry: %v", err)
	}
	holdSlot(t, pool, issue.Key)
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the retry's start: %v", err)
	}
	if got := machine.Claim().State; got != supervise.StateLaunching {
		t.Fatalf("the retried implementer is %s, want launching", got)
	}

	// The relaunched implementer works the task it is handed and completes the phase within that
	// turn; the issue moves to testing.
	generation := machine.Claim().Generation
	for _, ev := range []supervise.Event{
		supervise.StreamHello{Claim: token, Generation: generation},
		supervise.RequestRegister{Claim: token, Generation: generation, Session: "ses-impl", SessionFile: "/tmp/impl.jsonl"},
		supervise.RequestReady{Claim: token, Generation: generation, Session: "ses-impl"},
	} {
		if err := machine.Handle(ctx, ev); err != nil {
			t.Fatalf("handle %T: %v", ev, err)
		}
	}
	testwait.Eventually(t, "the relaunched implementer's task to be acknowledged", func() bool {
		p := machine.Claim().Pending
		return p != nil && !p.DeliveredAt.IsZero()
	})
	if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: token}); err != nil {
		t.Fatalf("start the turn: %v", err)
	}
	result, err := complete(t, ctx, pool, "handoff:LEGION-208:implementer:implementing", intake.HandoffComplete{Generation: 1, Issue: issue.Key, Role: claim.RoleImplementer, Claim: token, Commit: "952c3514", HandoffRecord: "implement-1", HandoffVersion: 1},
		engine)
	if err != nil || result.Refusal != nil {
		t.Fatalf("complete implementing = %+v, %v", result.Refusal, err)
	}
	endTurn(ctx, t, machine, token)
	implementerLaunches := func() int {
		n := 0
		for _, call := range rt.Calls() {
			if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == token {
				n++
			}
		}
		return n
	}
	launches, suspends := implementerLaunches(), len(rt.CallsOf("Suspend"))
	prompts := len(conn.Prompts())

	// The transition's effects run first — the tester is started, and the implementer stays live —
	// and then every row still waiting comes due.
	clock = time.Now().Add(10 * time.Second)
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the transition's effects: %v", err)
	}
	if got := machine.Claim().State; got != supervise.StateIdle {
		t.Fatalf("after the move to testing the implementer is %s, want idle on its process", got)
	}
	clock = time.Now().Add(time.Hour)
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the waiting rows: %v", err)
	}

	got := machine.Claim()
	stopped := len(rt.CallsOf("Suspend")) - suspends
	if relaunched := implementerLaunches() - launches; relaunched != 0 || got.State != supervise.StateIdle || stopped != 0 {
		t.Fatalf("after its phase ended the implementer was launched %d more times, suspended %d times, and is %s, want no launch, no stop, and idle",
			relaunched, stopped, got.State)
	}
	if got.Pending != nil || len(conn.Prompts()) != prompts {
		t.Fatalf("after its phase ended the implementer holds %+v and was prompted %d more times, want no task", got.Pending, len(conn.Prompts())-prompts)
	}
	// The completion opens the next step's obligations, whose core_point rows this hand-built outbox,
	// with no core runner, keeps; the start row is the one this test is about.
	var remaining int
	if err := pool.QueryRow(ctx, "select count(*) from outbox where kind <> 'core_point' and "+notStateRows).Scan(&remaining); err != nil {
		t.Fatal(err)
	}
	if remaining != 0 {
		t.Fatalf("outbox rows left = %d, want the start written for the left phase finished, not retried", remaining)
	}
}

// A task handed to a claim waits as its pending delivery until a turn confirms it. An agent that
// refuses the prompt after acknowledging it — it was already in the turn a human's steer started —
// has the delivery taken back, and it can finish the phase inside that turn. The worker stays live,
// so when that turn ends the task is still pending on a claim that can be prompted: it was queued
// for a phase the issue has left, so it is dropped rather than sent (StepStands), and the claim's
// next start, for the issue's next phase or round, hands the live worker the new start's own task
// rather than the finished phase's — for the next round, or for retro once the architect accepts
// the approved head, never "Phase: implementing" again — without relaunching it.
func TestAResidentWorkerIsHandedItsNewPhaseNotATaskLeftPendingFromTheLast(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		review intake.PullRequestReview
		accept bool
		want   string
	}{
		{name: "approved, accepted into retro", review: intake.PullRequestReview{State: "APPROVED"}, accept: true, want: "Phase: retro."},
		{name: "changes requested into the next round", review: intake.PullRequestReview{State: "CHANGES_REQUESTED", Body: "scripted changes requested, round 3"}, want: "round 3"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			ctx := context.Background()
			issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Reviewing, Generation: 1, Status: "needs_review"}
			putOutboxIssue(t, pool, records, issue)
			// Seed a slot so the starts in reviewing, implementing and testing can be claimed.
			// In the approval case the effective review writes a live binding, so workflow.StartOrOwe
			// marks the retro start for a slot (record.SlotRule.KeepsSlotAt). The slot seeded here
			// also lets that marked start be claimed.
			holdSlot(t, pool, issue.Key)
			// The head is spelled as GitHub spells one, since a review the review App submits
			// decides a round only when its Legion footer names the pull request's head
			// (workflow's refusesRound).
			const head = "16973163c4b8a90d2e5f1736a8b0c4d9e2f51637"
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				// The settlement is the head's own, which the approval reads nothing of; GitHub's
				// merge state for it is clean, which an approval of it advances on.
				return records.PutPullRequest(ctx, tx, record.PullRequest{Issue: issue.Key, Repo: "acme/widgets", Number: 118, Branch: "legion/LEGION-208", HeadSHA: head, CheckedHead: head, Failing: []string{}, State: record.PullRequestOpen,
					Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateClean})
			}); err != nil {
				t.Fatalf("put the pull request: %v", err)
			}
			// The reviewer's claim, which the daemon started it on, under the token it names the
			// claim by: the claim the daemon's record of its submitted review names (workflow's
			// byReviewer). Its completion arrives after its own review has moved the issue, and is
			// recorded on its row (workflow's leftItsPhase).
			const reviewerClaim = "legion-legion-legion-208-reviewer"
			seedReviewerSession(t, pool, "LEGION", "LEGION-208", "ses-reviewer")
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: issue.Key, Role: claim.RoleReviewer, Claim: reviewerClaim}); err != nil {
					return err
				}
				_, err := recordtest.SeedEntry(ctx, tx, records, issue.Key, claim.RoleReviewer,
					record.RunEntry{Entry: 1, Task: "review this change"}, time.Time{})
				return err
			}); err != nil {
				t.Fatal(err)
			}
			sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
			sup.deps.StepStands = (&workflowRuntime{pool: pool, records: records}).stepStands // exactly what the daemon wires
			const reviewApp = "legion-reviewer[bot]"
			engine := workflow.New(records, workflow.Config{Project: "legion", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), ReviewAppLogin: reviewApp}, quietLogger(), workflowtest.Core)
			clock := time.Now()
			runner := &outbox{
				dispatchProject: "LEGION",
				pool:            pool, records: records, supervisor: sup, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
				dispatch: &outboxDispatch{issue: dispatch.Issue{Key: issue.Key, Status: "needs_review"}}, notices: &outboxPublisher{},
				handlers: []intake.Handler{engine}, now: func() time.Time { return clock }, log: quietLogger(),
				acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
					return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
				}},
				owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock },
			}
			apply := func(id string, fact intake.Fact) {
				t.Helper()
				result, err := intake.ApplyFact(ctx, pool, "api", id, fact, engine)
				if err != nil || result.Refusal != nil {
					t.Fatalf("apply %s = %+v, %v", id, result.Refusal, err)
				}
			}
			completes := func(id string, fact intake.HandoffComplete) {
				t.Helper()
				result, err := complete(t, ctx, pool, id, fact, engine)
				if err != nil || result.Refusal != nil {
					t.Fatalf("complete %s = %+v, %v", id, result.Refusal, err)
				}
			}
			due := func(what string) {
				t.Helper()
				clock = clock.Add(time.Hour)
				if err := runner.RunOnce(ctx); err != nil {
					t.Fatalf("run %s: %v", what, err)
				}
			}
			implementer, err := claim.NewToken("legion", issue.Key, claim.RoleImplementer)
			if err != nil {
				t.Fatalf("implementer claim token: %v", err)
			}
			tester, err := claim.NewToken("legion", issue.Key, claim.RoleTester)
			if err != nil {
				t.Fatalf("tester claim token: %v", err)
			}
			conn := fake.NewConn()
			sup.deps.Conns.(*fake.Conns).Register(implementer, conn)

			// The reviewer asks for round 2, and the implementer starts on its task.
			apply("review:round-2", intake.PullRequestReview{Repo: "acme/widgets", Number: 118, State: "CHANGES_REQUESTED", CommitID: head, HeadSHA: head, Author: reviewApp,
				Body: "scripted changes requested, round 2", Submitted: submittedFor(reviewerClaim, head, 0)})
			// The review itself ended the round; the reviewer's completion follows it, recorded on
			// the reviewer's own row with the issue already in implementing.
			completes("handoff:reviewer:reviewing:1", intake.HandoffComplete{Generation: 1, Issue: issue.Key, Role: claim.RoleReviewer,
				Claim: reviewerClaim, HandoffRecord: "review-round-1", HandoffVersion: 1})
			due("the round-2 start")
			machine, found := sup.Machine(implementer)
			if !found {
				t.Fatal("the round-2 start created no implementer claim")
			}
			ready := func() {
				t.Helper()
				generation := machine.Claim().Generation
				for _, ev := range []supervise.Event{
					supervise.StreamHello{Claim: implementer, Generation: generation},
					supervise.RequestRegister{Claim: implementer, Generation: generation, Session: "ses-impl", SessionFile: "/tmp/impl.jsonl"},
					supervise.RequestReady{Claim: implementer, Generation: generation, Session: "ses-impl"},
				} {
					if err := machine.Handle(ctx, ev); err != nil {
						t.Fatalf("handle %T: %v", ev, err)
					}
				}
			}
			ready()
			testwait.Eventually(t, "the round-2 task to be acknowledged", func() bool {
				p := machine.Claim().Pending
				return p != nil && !p.DeliveredAt.IsZero()
			})

			// The agent is already in the turn a human's steer started: that turn confirms the task,
			// and the agent then refuses the acknowledged prompt, which takes the task back.
			if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: implementer}); err != nil {
				t.Fatalf("start the steer's turn: %v", err)
			}
			if err := machine.Handle(ctx, supervise.StreamLateRefusal{Claim: implementer, DeliveryID: machine.Claim().Pending.ID,
				Error: "Agent is already processing. Use steer() or followUp() to queue messages, or wait for completion."}); err != nil {
				t.Fatalf("refuse the acknowledged prompt: %v", err)
			}

			// Inside that turn the implementer finishes round 2, and its turn ends after the issue
			// moved to testing: the round-2 task still pending is the finished phase's, and is dropped.
			completes("handoff:implementer:implementing:2", intake.HandoffComplete{Generation: 1, Issue: issue.Key, Role: claim.RoleImplementer, Claim: implementer, Commit: "impl-round-2", HandoffRecord: "implement-round-2", HandoffVersion: 2})
			due("the move to testing")
			endTurn(ctx, t, machine, implementer)
			if got := machine.Claim(); got.State != supervise.StateIdle || got.Pending != nil || len(rt.CallsOf("Suspend")) != 0 {
				t.Fatalf("after round 2's turn the implementer is %s holding %+v with %d suspensions, want idle, holding nothing, never stopped",
					got.State, got.Pending, len(rt.CallsOf("Suspend")))
			}

			// The tester passes, and the reviewer decides.
			completes("handoff:tester:testing:2", intake.HandoffComplete{Generation: 1, Issue: issue.Key, Role: claim.RoleTester, Claim: tester, HandoffRecord: "test-round-2", HandoffVersion: 1, Verdict: "pass"})
			due("the move to reviewing")
			review := tc.review
			review.Repo, review.Number, review.CommitID, review.HeadSHA, review.Author = "acme/widgets", 118, head, head, reviewApp
			review.Submitted = submittedFor(reviewerClaim, head, 0)
			apply("review:after-round-2", review)
			completes("handoff:reviewer:reviewing:2", intake.HandoffComplete{Generation: 1, Issue: issue.Key, Role: claim.RoleReviewer,
				Claim: reviewerClaim, HandoffRecord: "review-round-2", HandoffVersion: 2})
			if tc.accept {
				// The sign-off names the root's architect, the generation and the run of accepting,
				// as the route reads them (api's signOff).
				architect, err := claim.NewToken("legion", issue.Key, claim.RoleArchitect)
				if err != nil {
					t.Fatal(err)
				}
				var entry record.StepEntry
				if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
					entry, err = records.OpenStep(ctx, tx, issue.Key, issue.Generation, "")
					return err
				}); err != nil {
					t.Fatalf("read the run of accepting: %v", err)
				}
				apply("signoff", intake.SignOff{Issue: issue.Key, By: architect, Generation: issue.Generation, Entry: entry})
			}
			implementerLaunches := func() int {
				n := 0
				for _, call := range rt.Calls() {
					if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == implementer {
						n++
					}
				}
				return n
			}
			launches := implementerLaunches()
			prompted := len(conn.Prompts())
			due("the implementer's next start")
			if got := implementerLaunches() - launches; got != 0 {
				t.Fatalf("the implementer's next start launched it %d times, want none: the implementer is still live", got)
			}
			due("the rows still waiting")
			testwait.Eventually(t, "the resident implementer to be handed a task", func() bool { return len(conn.Prompts()) > prompted })

			handed := conn.Prompts()[prompted:]
			if !strings.Contains(handed[0].Message, tc.want) {
				t.Fatalf("for its next start, the implementer was first handed %q, want the task naming %q", handed[0].Message, tc.want)
			}
			for _, p := range handed {
				if strings.Contains(p.Message, "round 2") {
					t.Fatalf("for its next start, the implementer was handed the finished round's task %q", p.Message)
				}
			}
		})
	}
}

func TestOutboxSuperviseReturnsProvisioningFailure(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Planning, Generation: 1, Status: "in_progress"}
	putOutboxIssue(t, pool, records, issue)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	row := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RolePlanner, Generation: issue.Generation}, time.Now())
	runner := &outbox{
		dispatchProject: "LEGION",
		pool:            pool, records: records, supervisor: sup, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{}, errors.New("provision failed")
		}},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
		now: time.Now,
	}

	if err := runner.execute(context.Background(), row); err == nil || !strings.Contains(err.Error(), "provision failed") {
		t.Fatalf("supervise failure = %v, want provisioning failure", err)
	}
}

// Replaying a persisted claim failure twice applies it once (worker_lost). The issue stays in
// planning without a hold, the architect gets one worker-died notice, and the controller gets none.
func TestTerminalReplayAfterPersistedFailureTellsOnceAndHoldsNothing(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Planner failure", Phase: phase.Planning, Generation: 1, Status: "in_progress"}
	putOutboxIssue(t, pool, records, issue)
	sup, runtime := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.Limits.LaunchFailures = 1
	token, err := claim.NewToken("legion", issue.Key, claim.RolePlanner)
	if err != nil {
		t.Fatalf("claim token: %v", err)
	}
	runtime.ScriptSpawn(fake.SpawnResult{Err: errors.New("pane launch failed")})
	machine, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{
		Token: token, Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: claim.RolePlanner, State: supervise.StateQueued,
	}, "")
	if err != nil {
		t.Fatalf("create planner claim: %v", err)
	}
	if err := machine.Handle(context.Background(), supervise.RequestSpawn{Claim: token}); err == nil {
		t.Fatal("launch with exhausted budget returned no error")
	}
	persisted := machine.Claim()
	if persisted.State != supervise.StateFailed {
		t.Fatalf("persisted claim state = %s, want failed before the terminal hook", persisted.State)
	}

	engine := workflow.New(records, workflow.Config{Project: issue.Project, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	restarted := &workflowRuntime{pool: pool, records: records, handlers: []intake.Handler{engine}, log: quietLogger()}
	if err := restarted.replayTerminal(context.Background(), []supervise.Claim{persisted}, bootTimeout); err != nil {
		t.Fatalf("replay persisted failure: %v", err)
	}
	if err := restarted.replayTerminal(context.Background(), []supervise.Claim{persisted}, bootTimeout); err != nil {
		t.Fatalf("repeat replay persisted failure: %v", err)
	}

	var stands string
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		stored, err := records.Issue(context.Background(), tx, issue.Key)
		if err != nil {
			return err
		}
		if stored == nil {
			return errors.New("workflow issue missing")
		}
		stands = string(stored.Phase)
		return nil
	}); err != nil {
		t.Fatalf("read the workflow issue: %v", err)
	}
	if stands != string(phase.Planning) {
		t.Fatalf("workflow phase after replay = %s, want planning: a failed claim holds nothing", stands)
	}
	rows, err := pool.Query(context.Background(), `select payload->>'kind' || case when kind = $2 then ' (controller)' else '' end
		from outbox where kind in ($1, $2) order by id`, string(record.OutboxKindNotice), string(record.OutboxKindControllerNotice))
	if err != nil {
		t.Fatalf("read failure notices: %v", err)
	}
	defer rows.Close()
	var notices []string
	for rows.Next() {
		var kind string
		if err := rows.Scan(&kind); err != nil {
			t.Fatalf("scan failure notice: %v", err)
		}
		notices = append(notices, kind)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate failure notices: %v", err)
	}
	if fmt.Sprint(notices) != "[worker-died]" {
		t.Fatalf("failure notices = %v, want one worker-died to the issue and no copy to the controller (#4065)", notices)
	}
}

// A production check has no later wake after the role that works it exhausts a failed launch. The
// architect receives the launch failure immediately instead of waiting for the look's bound.
func TestAProductionCheckLaunchFailureNotifiesTheArchitect(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	root := checkRoot()
	putOutboxIssue(t, pool, records, root)
	putProductionCheck(t, pool, records, openCheck(root, "a1b2c3d4"))
	sup, runtime := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.Limits.LaunchFailures = 1
	runtime.ScriptResume(fake.SpawnResult{Err: errors.New("workspace-init could not fetch the clone")})
	engine := workflow.New(records, workflow.Config{Project: root.Project, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	active := &workflowRuntime{pool: pool, records: records, handlers: []intake.Handler{engine}, log: quietLogger()}
	sup.OnDurableState(active.claimDurableState)
	_, _ = suspendedImplementer(t, sup, root, supervise.SuspendedByDaemon)
	runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), log: quietLogger(), now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}

	if err := runner.execute(context.Background(), checkStart(t, root, 1)); err == nil {
		t.Fatal("check start succeeded after the implementer's launch failed")
	}
	var kind, reason string
	if err := pool.QueryRow(context.Background(), `select payload->>'kind', payload->>'reason'
		from outbox where issue = $1 and kind = $2`, root.Key, string(record.OutboxKindNotice)).Scan(&kind, &reason); err != nil {
		t.Fatalf("read the architect notice: %v", err)
	}
	if kind != "worker-died" || !strings.Contains(reason, "workspace-init could not fetch the clone") {
		t.Fatalf("architect notice = kind %q, reason %q; want worker-died naming the launch failure", kind, reason)
	}
}

func TestTerminalReplayAppliesPersistedReadyFactOnce(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	handler := &outboxFactHandler{}
	restarted := &workflowRuntime{pool: pool, handlers: []intake.Handler{handler}, log: quietLogger()}
	persisted := supervise.Claim{
		Token: mustClaimToken(t, "LEGION-208", claim.RolePlanner), Project: "legion", Issue: "LEGION-208", Role: claim.RolePlanner, Generation: 4,
		State: supervise.StateReady,
	}

	if err := restarted.replayTerminal(context.Background(), []supervise.Claim{persisted}, bootTimeout); err != nil {
		t.Fatalf("replay persisted ready claim: %v", err)
	}
	if err := restarted.replayTerminal(context.Background(), []supervise.Claim{persisted}, bootTimeout); err != nil {
		t.Fatalf("repeat replay persisted ready claim: %v", err)
	}
	if got := handler.facts(); len(got) != 1 || got[0] != (intake.ClaimReady{Issue: persisted.Issue, Role: persisted.Role, Launch: persisted.Generation}) {
		t.Fatalf("ready facts = %#v, want exactly one replayed ClaimReady", got)
	}
}

// The daemon's controller holds a claim on no issue, so its ready and its failure are no workflow
// facts: neither a live terminal nor a replayed one reaches the workflow, which would otherwise look
// for an issue record no controller has and stop the daemon on the error. Its relaunch is the
// controller keeper's (controllerKeeper).
func TestTheControllersTerminalStatesNeverReachTheWorkflow(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	handler := &outboxFactHandler{}
	w := &workflowRuntime{pool: pool, handlers: []intake.Handler{handler}, log: quietLogger(), failed: make(chan error, 1)}
	controller := supervise.Claim{Token: claim.ControllerToken("legion"), Project: "legion", Role: claim.RoleController, Generation: 2}
	for _, state := range []supervise.ClaimState{supervise.StateReady, supervise.StateFailed} {
		controller.State = state
		if err := w.replayTerminal(context.Background(), []supervise.Claim{controller}, bootTimeout); err != nil {
			t.Fatalf("replay the controller's %s: %v", state, err)
		}
		w.terminal(controller, state)
	}
	if got := handler.facts(); len(got) != 0 {
		t.Fatalf("workflow facts = %#v, want none for the controller", got)
	}
	select {
	case err := <-w.failed:
		t.Fatalf("the workflow failed on the controller's terminal state: %v", err)
	default:
	}
}

// The answer supervise asks for before it sends a queued task: does the claim still run an open
// run of the issue at the phase and run the task was queued for. The role is not what is compared
// — one role runs several phases — and a task of no phase never reaches this answer at all, which
// is supervise's own rule.
//
// A task of an entry is held to the entry of its claim's own run (record.Store.RunOfClaim). Where
// two tasks of one plan each stand at an implementer's step on a claim of its own, task a's on the
// implementer's own claim at entry 2 and task b's on implementer-2's at entry 3, task a's task of
// entry 2 holds though task b's run stands higher, task b's of entry 3 holds, and task a's of entry
// 1, which entry 2 of its own run superseded, is dropped. The fault: the entry was weighed against
// the role's latest entry, task b's, so task a's task of entry 2 was dropped.
func TestStepStandsAnswersFromTheClaimsOpenRun(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	putOutboxIssue(t, pool, records, record.Issue{
		Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-208", Project: "LEGION", Title: "phase holds",
		Phase: phase.Implementing, Generation: 2, Status: "in_progress", Rank: "00000",
	})
	// The implementer's entry is 3, raised on the run of its step (seedEntryRun), so a task of an
	// entry below it is work a later entry of the phase has superseded (entryHolds).
	seedEntryRun(t, pool, "LEGION-208", claim.RoleImplementer, record.RunEntry{Entry: 3, Task: "Implement the plan."}, time.Time{})
	stands := (&workflowRuntime{pool: pool, records: records}).stepStands
	implementer := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)

	for _, tc := range []struct {
		name       string
		issue      string
		queuedFor  phase.Phase
		generation uint64
		entry      int64
		want       bool
	}{
		{name: "the issue's own phase and run", issue: "LEGION-208", queuedFor: phase.Implementing, generation: 2, want: true},
		{name: "a phase the issue has not reached", issue: "LEGION-208", queuedFor: phase.Testing, generation: 2, want: false},
		// One role works several phases — the implementer implementing and retro, and the role the
		// check records each of its looks — and a task written for one of them is not the work of
		// another, which the role alone cannot tell.
		{name: "another phase of the same role", issue: "LEGION-208", queuedFor: phase.Retro, generation: 2, want: false},
		// A re-admission restarts the issue in the phase it stood in: the run that is over's task
		// of that phase is not the new run's work.
		{name: "the issue's phase of a run that is over", issue: "LEGION-208", queuedFor: phase.Implementing, generation: 1, want: false},
		{name: "a task of no run in the issue's phase", issue: "LEGION-208", queuedFor: phase.Implementing, generation: 0, want: true},
		// The workflow never deletes an issue, so no record means the claim is not the workflow's:
		// an operator spawn, whose task the workflow has no standing to drop.
		{name: "an issue the workflow never recorded", issue: "LEGION-999", queuedFor: phase.Implementing, generation: 1, want: true},
		// A task of an entry below the one the role stands on is work a later entry of the same
		// phase has superseded, dropped rather than sent; a task of the entry the role stands on holds.
		{name: "a task of an entry below the role's", issue: "LEGION-208", queuedFor: phase.Implementing, generation: 2, entry: 1, want: false},
		{name: "a task of the entry the role stands on", issue: "LEGION-208", queuedFor: phase.Implementing, generation: 2, entry: 3, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := stands(context.Background(), supervise.Claim{Token: mustClaimToken(t, tc.issue, claim.RoleImplementer), Project: "legion",
				Issue: tc.issue, Role: claim.RoleImplementer},
				supervise.Delivery{Phase: tc.queuedFor, Generation: tc.generation, Entry: tc.entry})
			if err != nil {
				t.Fatalf("stepStands: %v", err)
			}
			if got != tc.want {
				t.Fatalf("stepStands(%s, %s, %d) = %v, want %v", tc.issue, tc.queuedFor, tc.generation, got, tc.want)
			}
		})
	}

	putOutboxIssue(t, pool, records, record.Issue{
		Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-208", Project: "LEGION", Title: "phase holds",
		Phase: phase.Testing, Generation: 2, Status: "testing", Rank: "00000",
	})
	implementing, err := stands(context.Background(), supervise.Claim{Token: implementer, Issue: "LEGION-208", Role: claim.RoleImplementer},
		supervise.Delivery{Phase: phase.Implementing, Generation: 2})
	if err != nil {
		t.Fatalf("stepStands after the phase moved: %v", err)
	}
	if implementing {
		t.Fatal("the implementing task still holds after the issue reached testing")
	}

	const planned = "LEGION-209"
	putOutboxIssue(t, pool, records, record.Issue{
		Key: planned, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: planned, Project: "LEGION", Title: "two tasks",
		Phase: phase.Implementing, Generation: 2, Status: "in_progress", Rank: "00001",
	})
	roles := record.BuiltinDeployment.Roles
	var tasks []record.PlanTask
	var steps []record.PlanStep
	for _, task := range []string{"a", "b"} {
		tasks = append(tasks, record.PlanTask{Issue: planned, Generation: 2, Task: task, PlanVersion: 1, BlockText: "Build " + task + ".",
			State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}})
		for i, role := range []string{"implementer", "tester"} {
			steps = append(steps, record.PlanStep{Issue: planned, Generation: 2, Task: task, Position: i + 1, Role: role, Type: roles[role].Type})
		}
	}
	steps = record.NameAgents(nil, nil, nil, steps)
	version := record.PlanVersion{Issue: planned, Generation: 2, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
		GivenBy: mustClaimToken(t, planned, claim.RoleArchitect), GivenAt: time.Now().UTC().Add(-time.Hour)}
	// Each task's implementer runs on the claim its start chooses (record.StepRunClaim), and its
	// run raises the task's entry: a phases row names no step's worker and raises no worker's entry
	// (seedRunningPlan).
	project, err := claim.ProjectToken(claim.ProjectOfKey(planned))
	if err != nil {
		t.Fatalf("the project token of %s: %v", planned, err)
	}
	tokens := map[string]claim.Token{}
	for _, step := range steps {
		if claim.Role(step.Role) != claim.RoleImplementer {
			continue
		}
		token, err := record.StepRunClaim(project, planned, claim.RoleImplementer, step, true)
		if err != nil {
			t.Fatalf("the claim token of task %s's implementer: %v", step.Task, err)
		}
		tokens[step.Task] = token
	}
	if own := mustClaimToken(t, planned, claim.RoleImplementer); tokens["a"] != own || tokens["b"] == own {
		t.Fatalf("the implementers run on %s and %s, want task a's on the implementer's own claim %s and task b's on another: the case's premise",
			tokens["a"], tokens["b"], own)
	}
	entries := map[string]record.RunEntry{"a": {Entry: 2, Task: "Build a."}, "b": {Entry: 3, Task: "Build b."}}
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return seedRunningPlan(ctx, tx, records, version, tasks, steps, entries, tokens)
	}); err != nil {
		t.Fatalf("write the plan of %s and start its tasks: %v", planned, err)
	}
	for _, tc := range []struct {
		name  string
		task  string
		entry int64
		want  bool
	}{
		{name: "task a's task of its own run's entry, below task b's", task: "a", entry: 2, want: true},
		{name: "task b's task of its own run's entry", task: "b", entry: 3, want: true},
		{name: "task a's task of an entry its own run superseded", task: "a", entry: 1, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := stands(context.Background(), supervise.Claim{Token: tokens[tc.task], Project: "legion", Issue: planned, Role: claim.RoleImplementer},
				supervise.Delivery{ID: "outbox:41", Phase: phase.Implementing, Generation: 2, Entry: tc.entry, PlanTask: tc.task})
			if err != nil {
				t.Fatalf("stepStands: %v", err)
			}
			if got != tc.want {
				t.Fatalf("stepStands of task %s's task of entry %d on %s = %v, want %v", tc.task, tc.entry, tokens[tc.task], got, tc.want)
			}
		})
	}
}

// The answer supervise asks for before it sends or replaces a production check look's task: does
// the check's current look still hold for that check instance and look id while the issue is out
// of the workflow (record.LookHolds). The first row makes every condition of record.LookHolds true,
// and the task holds. In every other row the task does not hold, and each condition has a row in
// which it alone is false, so that row fails if the condition is removed. Two rows make two
// conditions false. A check's row references its issue, so a store with no issue has no check
// either, and no row makes the issue's condition false alone. A delivery an older daemon queued
// gives no look id while the check holds one, so neither id condition holds for it.
func TestLookHoldsAnswersFromTheCheckRecord(t *testing.T) {
	t.Parallel()
	opened := time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)
	const lookID = "LOOKID00000000000000000002"
	baseIssue := record.Issue{
		Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: "LEGION-208", Project: "LEGION", Title: "look holds",
		Phase: phase.Done, Generation: 2, Status: "done", Rank: "00000",
	}
	baseCheck := record.ProductionCheck{
		Issue: "LEGION-208", Project: "LEGION", Tree: "LEGION-208", Repo: "acme/widgets",
		Number: 42, MergeSHA: "merge-42", Role: claim.RoleTester,
		OpenedAt: opened, BoundAt: opened.Add(48 * time.Hour),
		Looks: 2, LookOpen: true, LookWakeAt: &opened,
		LookID: lookID, LookIDLook: 2, LookIDOpenedAt: opened, OpenedGeneration: 2,
	}
	baseLook := supervise.CheckLook{Look: 2, OpenedAt: opened}

	for _, tc := range []struct {
		name    string
		noIssue bool
		noCheck bool
		role    claim.Role
		mutate  func(*record.Issue, *record.ProductionCheck)
		look    supervise.CheckLook
		lookID  string
		want    bool
	}{
		{
			name:   "all clauses true",
			look:   baseLook,
			lookID: lookID,
			want:   true,
		},
		{
			name:   "the claim cannot report this check",
			role:   claim.RoleReviewer,
			look:   baseLook,
			lookID: lookID,
			want:   false,
		},
		{
			name:    "no recorded issue, and so no production check",
			noIssue: true,
			noCheck: true,
			look:    baseLook,
			lookID:  lookID,
			want:    false,
		},
		{
			name:    "no production check",
			noCheck: true,
			look:    baseLook,
			lookID:  lookID,
			want:    false,
		},
		{
			name: "check is closed",
			mutate: func(_ *record.Issue, c *record.ProductionCheck) {
				closed := opened.Add(time.Hour)
				c.ClosedAt = &closed
				c.Outcome = record.CheckRecorded
			},
			look:   baseLook,
			lookID: lookID,
			want:   false,
		},
		{
			name:   "check opened at another instant",
			look:   supervise.CheckLook{Look: 2, OpenedAt: opened.Add(-time.Hour)},
			lookID: lookID,
			want:   false,
		},
		{
			name:   "look is not the current look",
			look:   supervise.CheckLook{Look: 1, OpenedAt: opened},
			lookID: lookID,
			want:   false,
		},
		{
			name: "look is not open",
			mutate: func(_ *record.Issue, c *record.ProductionCheck) {
				c.LookOpen = false
			},
			look:   baseLook,
			lookID: lookID,
			want:   false,
		},
		{
			name: "issue is in the workflow",
			mutate: func(i *record.Issue, _ *record.ProductionCheck) {
				i.Phase = phase.Testing
				i.Status = "testing"
			},
			look:   baseLook,
			lookID: lookID,
			want:   false,
		},
		{
			name: "neither the delivery nor the check holds a look id",
			mutate: func(_ *record.Issue, c *record.ProductionCheck) {
				c.LookID = ""
			},
			look:   baseLook,
			lookID: "",
			want:   false,
		},
		{
			name:   "delivery an older daemon queued carries no look id, and the check holds one",
			look:   baseLook,
			lookID: "",
			want:   false,
		},
		{
			name: "the task names no look",
			mutate: func(_ *record.Issue, c *record.ProductionCheck) {
				c.Looks, c.LookIDLook = 0, 0
			},
			look:   supervise.CheckLook{Look: 0, OpenedAt: opened},
			lookID: lookID,
			want:   false,
		},
		{
			name:   "delivery carries another look id",
			look:   baseLook,
			lookID: "WRONGID0000000000000000000",
			want:   false,
		},
		{
			name: "stored look id was made for an earlier look",
			mutate: func(_ *record.Issue, c *record.ProductionCheck) {
				c.LookIDLook = 1
			},
			look:   baseLook,
			lookID: lookID,
			want:   false,
		},
		{
			name: "stored look id was made for an earlier check",
			mutate: func(_ *record.Issue, c *record.ProductionCheck) {
				c.LookIDOpenedAt = opened.Add(-time.Hour)
			},
			look:   baseLook,
			lookID: lookID,
			want:   false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			issue := baseIssue
			check := baseCheck
			if tc.mutate != nil {
				tc.mutate(&issue, &check)
			}
			if !tc.noIssue {
				putOutboxIssue(t, pool, records, issue)
			}
			if !tc.noCheck {
				putProductionCheck(t, pool, records, check)
			}
			holds := (&workflowRuntime{pool: pool, records: records}).lookHolds
			role := tc.role
			if role == "" {
				role = baseCheck.Role
			}
			got, err := holds(context.Background(), baseIssue.Key, role, tc.look, tc.lookID)
			if err != nil {
				t.Fatalf("lookHolds: %v", err)
			}
			if got != tc.want {
				t.Fatalf("lookHolds(%s, %+v, %q) = %v, want %v", baseIssue.Key, tc.look, tc.lookID, got, tc.want)
			}
		})
	}
}

// putOutboxIssue seeds issue standing at its Phase through records (seedIssueAt), in a transaction
// of its own, the run of its place open as the entry into its phase opened it: a seed again of an
// issue the test seeded before moves it there.
func putOutboxIssue(t *testing.T, pool *store.Pool, records record.Store, issue record.Issue) {
	t.Helper()
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := seedIssueAt(ctx, tx, records, issue, issue.Phase)
		return err
	}); err != nil {
		t.Fatalf("seed %s at %s: %v", issue.Key, issue.Phase, err)
	}
}

// confirmOutboxNeverMerged records a person's confirmation that the work of each of keys never
// merged (record.Store.ConfirmNeverMerged), as a person's backlog of a closed issue does (D17 of
// the done-by-checks plan). A todo on a closed issue whose record holds no merge waits for its
// merge read, and only that confirmation runs it as today. So a test of today's rerun of such an
// issue, a re-admission's whole clear or a re-entry, gives its fixture this before the todo.
func confirmOutboxNeverMerged(t *testing.T, pool *store.Pool, keys ...string) {
	t.Helper()
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		for _, key := range keys {
			if err := record.NewStore().ConfirmNeverMerged(ctx, tx, key); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("confirm that the work of %v never merged: %v", keys, err)
	}
}

// readmitOutboxRoot records root at the generation a re-admission gave it and raises its tree's run
// with it, as the re-admission's clear of the whole tree does (record.Postgres.ClearTreeGeneration):
// PutStanding alone writes a root's next change, which leaves the tree's run.
func readmitOutboxRoot(t *testing.T, pool *store.Pool, records record.Store, root record.Issue) {
	t.Helper()
	if err := putReadmittedRoot(context.Background(), pool, records, root); err != nil {
		t.Fatalf("re-admit %s at generation %d: %v", root.Key, root.Generation, err)
	}
}

// putReadmittedRoot is readmitOutboxRoot's write, for a caller that reports its own failure: the
// root seeded at its Phase (seedIssueAt).
func putReadmittedRoot(ctx context.Context, pool *store.Pool, records record.Store, root record.Issue) error {
	return store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, records, root, root.Phase); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update issues set tree_generation = generation where key = $1 and tree = key`, root.Key)
		return err
	})
}

// holdSlot gives each of issues the admission slot its promotion grants it (admit's promoteHolds).
// A start of a phase worker now queues the row that carries the task with NeedsSlot set, and that
// row stays unclaimable while no slots row names its issue (record.Store's outboxInOrder), so a
// fixture whose issue has a worker at work grants it the slot that worker's task is delivered
// under. Each slot takes the next free index, as the promotion does: the column is unique across
// every project's slots.
func holdSlot(t *testing.T, pool *store.Pool, issues ...string) {
	t.Helper()
	ctx := context.Background()
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		slots, err := records.Slots(ctx, tx)
		if err != nil {
			return err
		}
		for index, issue := range issues {
			if err := records.PutSlot(ctx, tx, record.Slot{Issue: issue, Index: len(slots) + index, AdmittedAt: time.Now().UTC()}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("give %v the admission slots their work holds: %v", issues, err)
	}
}

// openTree opens tree's lifecycle under the workflow's authority, as admission's promotion of a
// root does in the transaction that admits it. That row, and not a slot, is what says a tree runs
// (record.TreeLive) now that a slot counts one issue at work rather than one tree, so every
// fixture that seeds a running tree opens it as well as granting whatever slots its issues hold.
// project is the Dispatch project key its issues are recorded under; the lifecycle is keyed by
// the claim token of it, as every claim and runtime key is.
func openTree(t *testing.T, pool *store.Pool, project, tree string) {
	t.Helper()
	if err := store.Transact(pg.InClass(context.Background(), pg.ClassFacts), pool, func(ctx context.Context, tx pgx.Tx) error {
		return openTreeTx(ctx, tx, project, tree)
	}); err != nil {
		t.Fatalf("open the tree lifecycle of %s: %v", tree, err)
	}
}

// openTreeTx is openTree inside a transaction the caller owns, for a fixture that seeds a tree's
// record, its slots and its lifecycle in one write as the promotion does.
func openTreeTx(ctx context.Context, tx pgx.Tx, project, tree string) error {
	token, err := claim.ProjectToken(project)
	if err != nil {
		return fmt.Errorf("project token of %s: %w", project, err)
	}
	if err := testpg.TakeExclusive(ctx, tx); err != nil {
		return err
	}
	_, err = record.NewStore().OpenTreeLifecycle(ctx, tx, token, tree, treelifecycle.AuthorityWorkflow)
	return err
}

// outboxTreeStore is the daemon's store on pool, the outbox's tree barrier as production wires it
// (newOutbox's trees), with each root's tree lifecycle opened as admission opens it: every workflow
// tree the daemon runs was admitted.
func outboxTreeStore(t *testing.T, pool *store.Pool, roots ...string) *store.Store {
	t.Helper()
	ctx := context.Background()
	st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	for _, root := range roots {
		if _, err := st.OpenTreeLifecycle(ctx, "legion", root, treelifecycle.AuthorityWorkflow); err != nil {
			t.Fatalf("admit the tree of %s: %v", root, err)
		}
	}
	return st
}

// outboxPublisher is the listener as a publish that it answers with err meets it: every publish
// is recorded, kept or not, and a kept publish (PublishKept) is answered as a live holder's 200
// when err is nil, never as kept. Its role read is fakeRoleListener's: no holder of any role until
// a test names one (holds).
type outboxPublisher struct {
	fakeRoleListener
	mu      sync.Mutex
	publish []outboxPublish
	err     error
}

// outboxPublish is one publish a fake publisher recorded. keep is that the publish asked the
// listener to keep the message for the role's next holder (notify.Publisher.PublishKept); holder
// is the session a delivered publish was stored for, "" where the fake names none.
type outboxPublish struct {
	topic, message, key string
	payload             any
	keep                bool
	holder              string
}

func (p *outboxPublisher) Publish(_ context.Context, topic, message string, payload any, key string) (string, error) {
	return "", p.record(outboxPublish{topic: topic, message: message, key: key, payload: unmarked(payload)})
}

func (p *outboxPublisher) PublishKept(_ context.Context, topic, message string, payload any, key string) (bool, error) {
	return false, p.record(outboxPublish{topic: topic, message: message, key: key, payload: unmarked(payload), keep: true})
}

func (p *outboxPublisher) record(published outboxPublish) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.publish = append(p.publish, published)
	return p.err
}

func (p *outboxPublisher) publishes() []outboxPublish {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]outboxPublish(nil), p.publish...)
}

func (p *outboxPublisher) topics() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	topics := make([]string, len(p.publish))
	for i, published := range p.publish {
		topics[i] = published.topic
	}
	return topics
}

func (p *outboxPublisher) keys() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	keys := make([]string, len(p.publish))
	for i, published := range p.publish {
		keys[i] = published.key
	}
	return keys
}

func (p *outboxPublisher) payloads() []any {
	p.mu.Lock()
	defer p.mu.Unlock()
	payloads := make([]any, len(p.publish))
	for i, published := range p.publish {
		payloads[i] = published.payload
	}
	return payloads
}

type outboxFactHandler struct {
	mu       sync.Mutex
	recorded []intake.Fact
	err      error
}

func (h *outboxFactHandler) Apply(_ context.Context, _ pgx.Tx, fact intake.Fact) (intake.Result, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.recorded = append(h.recorded, fact)
	return intake.Result{}, h.err
}

func (h *outboxFactHandler) facts() []intake.Fact {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]intake.Fact(nil), h.recorded...)
}

type outboxTokens struct{}

func (outboxTokens) Token(context.Context, appauth.AppRole, string) (appauth.Lease, error) {
	return appauth.Lease{Token: "outbox-token", ExpiresAt: time.Now().Add(time.Hour)}, nil
}

func (outboxTokens) ReadToken(context.Context, appauth.AppRole, string) (appauth.Lease, error) {
	return appauth.Lease{Token: "outbox-token-read", ExpiresAt: time.Now().Add(time.Hour)}, nil
}

// InstalledOwners is the owners each App is installed on, which a bundle reads from GitHub at
// every build (appauth.OwnerInstallations): the one account these rigs' project serves its
// repository under.
func (outboxTokens) InstalledOwners(context.Context, appauth.AppRole) ([]string, error) {
	return []string{"legion"}, nil
}

// outboxActs stands in for the daemon's acts on a workspace of its host (workspaceActs) in an
// outbox a test builds by hand, each act the test's own. A provision is handed the workspace
// package's request as the acts of a daemon with no pane user hand it on: its Source made from the
// token the outbox handed over, with the one-shot credential under the state directory itself,
// and its Log relaying to the logger the outbox handed over (paneuser.Relay). The store lock takes
// the clone's lock across processes as a daemon with no pane user takes it
// (ownActs.CloneLockAcross). An act the test leaves nil does nothing and succeeds; no stand-in
// prepares a reviewer's commits, which the act inventory and the bound rows drive on the
// daemon's own acts, and none warms a codegraph index.
type outboxActs struct {
	provision     func(context.Context, workspace.Request) (workspace.Workspace, error)
	remove        func(context.Context, workspace.Workspace, sync.Locker) error
	unprovisioned func(context.Context, workspace.Workspace) (string, error)
}

func (a outboxActs) Provision(ctx context.Context, request workspace.Request, token func(context.Context) (string, error), log paneuser.Lines) (workspace.Workspace, error) {
	if a.provision == nil {
		return workspace.Workspace{}, nil
	}
	relay := paneuser.NewRelay(log)
	defer relay.End()
	request.Source, request.Log = workspace.FromGitHub(tokenOf(ctx, token), request.StateDir), relay.Line
	return a.provision(ctx, request)
}

func (outboxActs) PrepareReview(context.Context, string, reviewObjects, reviewOrigin, paneuser.Lines) error {
	return nil
}

func (a outboxActs) Remove(ctx context.Context, working workspace.Workspace, store sync.Locker, _ paneuser.Lines) error {
	if a.remove == nil {
		return nil
	}
	return a.remove(ctx, working, store)
}

func (a outboxActs) RemoveIssue(ctx context.Context, working workspace.Workspace, store sync.Locker, log paneuser.Lines) error {
	copies, err := workspace.TaskCopies(working)
	if err != nil {
		return err
	}
	for _, task := range copies {
		if err := a.Remove(ctx, task, store, log); err != nil {
			return err
		}
	}
	return a.Remove(ctx, working, store, log)
}

func (a outboxActs) Unprovisioned(ctx context.Context, working workspace.Workspace) (string, error) {
	if a.unprovisioned == nil {
		return "", nil
	}
	return a.unprovisioned(ctx, working)
}

func (outboxActs) WarmCodegraphIndex(context.Context, string, string) error { return nil }

func (outboxActs) CloneLockAcross(clone string) sync.Locker {
	return ownActs{}.CloneLockAcross(clone)
}

// servesLegion is the `served` predicate of a project that has prepared one repository,
// legion/legion, as the sandbox rigs here name it (repositories.servesRepository), and legionDirs
// the gh directories a bundle built over it holds. legionInstalled is the record those bundles
// write and legionDirs reads, as the daemon's own three share one (appauth.Installed,
// sandboxRuntime): before the first bundle of an App it names no directory for that App and no pod
// is moved, as it does for a bundle it cannot describe.
var legionInstalled = appauth.NewInstalled()

func servesLegion(repo ghrepo.Repository) bool {
	return strings.EqualFold(repo.String(), "legion/legion")
}

func legionDirs(repo ghrepo.Repository, roles []appauth.AppRole) []string {
	return appauth.GitHubDirs(servesLegion, ghrepo.Renames{}, legionInstalled, nil, roles, repo)
}

type outboxSpecs struct{}

func (outboxSpecs) SpawnSpec(context.Context, supervise.Claim) (runtime.SpawnSpec, error) {
	return runtime.SpawnSpec{}, nil
}

type outboxClaimStore struct {
	mu         sync.Mutex
	claims     map[claim.Token]supervise.Claim
	deliveries map[claim.Token]supervise.Delivery
	// Holds holds each session name for the first claim that records it, as the store's
	// claim_sessions table does (supervise.Store.HoldSessions).
	supervisetest.Holds
	// refused is the error every claim write answers while it is set, which is how a case drives
	// a decision the store would not take (the stall backstop's own relaunch).
	refused error
	// onPut runs after each claim write while it is set, outside the store's lock, with the claim
	// written: a case's hook into the moment a machine stores its claim (afterPut).
	onPut func(supervise.Claim)
}

// takeSessions holds each of sessions for another claim, LEGION-943's implementer, as that claim
// recording it first does (supervise.Store.HoldSessions), so a claim of sup that records one does
// not hold it: the rule refuses its resume, and its own forget waits (supervise's resumeRefusal).
func takeSessions(t *testing.T, sup *supervisor, sessions ...string) {
	t.Helper()
	holder := mustClaimToken(t, "LEGION-943", claim.RoleImplementer)
	for _, s := range sessions {
		if _, err := sup.deps.Store.(*outboxClaimStore).HoldSessions(context.Background(), "legion", holder, supervise.RecordedHolds(s, "")); err != nil {
			t.Fatalf("hold %s for %s, the claim that recorded it first: %v", s, holder, err)
		}
	}
}

// afterPut sets, or clears, the hook every later claim write runs (onPut).
func (s *outboxClaimStore) afterPut(hook func(supervise.Claim)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onPut = hook
}

// refuse sets, or clears, the error this store answers every claim write with.
func (s *outboxClaimStore) refuse(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refused = err
}

func (s *outboxClaimStore) PutClaim(_ context.Context, c supervise.Claim) error {
	s.mu.Lock()
	if s.refused != nil {
		defer s.mu.Unlock()
		return s.refused
	}
	if s.claims == nil {
		s.claims = map[claim.Token]supervise.Claim{}
	}
	stored := s.claims[c.Token]
	c.PodReplacement = supervise.PodReplacementHold{}
	if stored.PodReplacement.Matches(c.Locator) {
		c.PodReplacement = stored.PodReplacement
	}
	// The five activity columns are the narrow write's alone (PutClaimActivity), as the store
	// keeps them (store's putClaim): a claim write leaves the row's report standing, a write that
	// moves the generation is a launch and clears it, and a row's first write holds none.
	c = withRowActivity(c, stored)
	s.claims[c.Token] = c
	hook := s.onPut
	s.mu.Unlock()
	if hook != nil {
		hook(c)
	}
	return nil
}

// PutClaimActivity writes the five activity columns of token's claim and nothing else, by the
// store's own rules (store.Store.PutClaimActivity): onto the row only while it records launch
// generation, with the report's clock bounded to its receipt, and never over a newer report than
// this one. A report of running work keeps the start of the stretch the recorded report is in,
// or starts one where the recorded report said nothing runs. A dropped report that says nothing
// runs, from inside the recorded stretch, moves the stretch's start to the recorded report's
// moment and nothing else. It answers whether the row was at generation, which a report dropped
// as older is too.
func (s *outboxClaimStore) PutClaimActivity(_ context.Context, token claim.Token, generation uint64, a claim.SessionActivity) (bool, error) {
	at := a.At.UTC()
	if received := time.Now().UTC(); at.After(received) {
		at = received
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	c, known := s.claims[token]
	if !known || c.Generation != generation {
		return false, nil
	}
	if !c.ActivityAt.IsZero() && c.ActivityAt.After(at) {
		if !a.BackgroundWork.Running && c.ActivityBackground && !c.ActivityBackgroundSince.IsZero() &&
			!c.ActivityBackgroundSince.After(at) {
			c.ActivityBackgroundSince = c.ActivityAt
			s.claims[token] = c
		}
		return true, nil
	}
	since := time.Time{}
	if a.BackgroundWork.Running {
		since = at
		if c.ActivityBackground && !c.ActivityBackgroundSince.IsZero() {
			since = c.ActivityBackgroundSince
		} else if c.ActivityBackground {
			since = c.ActivityAt
		}
	}
	c.ActivityAt, c.ActivityBackground, c.ActivityKinds = at, a.BackgroundWork.Running, nil
	c.ActivityBackgroundSince = since
	if kinds := a.BackgroundWork.KnownKinds(); len(kinds) > 0 {
		c.ActivityKinds = kinds
	}
	c.ActivityNextReminderAt = time.Time{}
	if a.Phase.NextReminderAt != nil {
		c.ActivityNextReminderAt = a.Phase.NextReminderAt.UTC()
	}
	s.claims[token] = c
	return true, nil
}

// ClaimActivity is the report the row holds for launch generation of token's claim, and whether
// it holds one, as the store answers it (store.Store.ClaimActivity): no report for a row at
// another generation, a row whose launch has reported nothing, or a token no row holds.
func (s *outboxClaimStore) ClaimActivity(_ context.Context, token claim.Token, generation uint64) (supervise.ActivityReport, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, known := s.claims[token]
	if !known || c.Generation != generation || c.ActivityAt.IsZero() {
		return supervise.ActivityReport{}, false, nil
	}
	return supervise.ActivityReport{At: c.ActivityAt, Background: c.ActivityBackground, BackgroundSince: c.ActivityBackgroundSince,
		Kinds: slices.Clone(c.ActivityKinds)}, true, nil
}

func (s *outboxClaimStore) ReleaseHolds(ctx context.Context, c supervise.Claim, holds []supervise.Hold) ([]supervise.Hold, error) {
	return s.Holds.ReleaseWith(ctx, s.PutClaim, c, holds)
}

func (s *outboxClaimStore) AdmitClaim(ctx context.Context, c supervise.Claim) (supervise.Claim, error) {
	return c, s.PutClaim(ctx, c)
}

func (s *outboxClaimStore) CheckLaunch(context.Context, supervise.Claim) error { return nil }

func (s *outboxClaimStore) HoldPodReplacement(_ context.Context, token claim.Token, round string, opened time.Time, hold supervise.PodReplacementHold) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.refused != nil {
		return false, s.refused
	}
	c, found := s.claims[token]
	if !found || !hold.Matches(c.Locator) ||
		(!opened.IsZero() && (c.UpdateRound != round || c.UpdateOpenedAt == nil || !c.UpdateOpenedAt.Equal(opened))) ||
		(c.PodReplacement != (supervise.PodReplacementHold{}) && c.PodReplacement != hold) {
		return false, nil
	}
	c.PodReplacement = hold
	s.claims[token] = c
	return true, nil
}

func (s *outboxClaimStore) ReleasePodReplacement(_ context.Context, token claim.Token, hold supervise.PodReplacementHold) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.refused != nil {
		return s.refused
	}
	c := s.claims[token]
	if c.PodReplacement == hold && hold.Matches(c.Locator) {
		c.PodReplacement = supervise.PodReplacementHold{}
		s.claims[token] = c
	}
	return nil
}

func (s *outboxClaimStore) PutDelivery(_ context.Context, token claim.Token, delivery supervise.Delivery) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.deliveries == nil {
		s.deliveries = map[claim.Token]supervise.Delivery{}
	}
	s.deliveries[token] = delivery
	return nil
}

func (s *outboxClaimStore) PutClaimAndDelivery(ctx context.Context, c supervise.Claim, d supervise.Delivery) error {
	if err := s.PutClaim(ctx, c); err != nil {
		return err
	}
	return s.PutDelivery(ctx, c.Token, d)
}

func (s *outboxClaimStore) RetireDelivery(ctx context.Context, c supervise.Claim, _ string) error {
	if err := s.PutClaim(ctx, c); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.deliveries, c.Token)
	return nil
}

// MarkDeliveryRan sets Ran on the delivery the row holds under id and writes nothing else,
// refused as the store refuses it (supervise.Store.MarkDeliveryRan): ErrNoSuchDelivery where the
// row holds no delivery, ErrOtherDelivery where it holds another.
func (s *outboxClaimStore) MarkDeliveryRan(_ context.Context, token claim.Token, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	held, ok := s.deliveries[token]
	switch {
	case !ok:
		return fmt.Errorf("mark delivery %s ran on %s: %w", id, token, supervise.ErrNoSuchDelivery)
	case held.ID != id:
		return fmt.Errorf("mark delivery %s ran on %s: the row holds delivery %s: %w", id, token, held.ID, supervise.ErrOtherDelivery)
	}
	held.Ran = true
	s.deliveries[token] = held
	return nil
}

// PutClaimStep records the step columns alone, as the store's own narrow write does; these
// tests read none of them.
func (s *outboxClaimStore) PutClaimStep(_ context.Context, token claim.Token, step supervise.StepRecord) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, known := s.claims[token]
	if !known {
		return false, nil
	}
	c.Step = step
	s.claims[token] = c
	return true, nil
}

// ReadClaim is the row and its delivery, as the store's own read answers them, and false for a
// token no row holds.
func (s *outboxClaimStore) ReadClaim(_ context.Context, token claim.Token) (supervise.Claim, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, known := s.claims[token]
	if !known {
		return supervise.Claim{}, false, nil
	}
	if d, ok := s.deliveries[token]; ok {
		c.Pending = &d
	}
	return c, true, nil
}

func newOutboxSupervisor(t *testing.T, project, stateDir string) (*supervisor, *fake.Runtime) {
	t.Helper()
	rt := fake.NewRuntime()
	sup := newSupervisor(context.Background(), nil, project, strings.ToUpper(project), stateDir, quietLogger())
	sup.deps = supervise.Deps{
		Runtime: rt, Conns: fake.NewConns(), Store: &outboxClaimStore{}, Specs: outboxSpecs{}, Clock: &hourClock{}, Log: quietLogger(),
		Limits:         supervise.Limits{LaunchFailures: 2, PromptFailures: 2, PromptRetires: 2},
		Timeouts:       supervise.Timeouts{Boot: time.Second, RegistrationIntervals: 2, RPC: time.Second, Probe: time.Second, Stop: time.Second, LaunchBackoff: time.Millisecond},
		PluginContract: 24,
		RefreshGate:    supervise.NewRefreshGate(0),
	}
	t.Cleanup(sup.stop)
	return sup, rt
}

// A closed tree set back to todo runs again. Its linger expiry retired every claim and removed the
// workspaces; admission re-admits the root, and the architect's start must provision the workspace
// again and relaunch the kept session. Before, the start met a retired claim and finished having
// done nothing: the tree held a slot, in_progress, with no architect.
func TestAReopenedIssueStartsItsRolesAfterTheirMachinesWereEvicted(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	ctx := context.Background()
	root := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Implementing, Generation: 3, Status: "in_progress", Rank: "U", LastDispatchSeq: 5}
	// The record is written twice: the architect's start below is a start of the tree while it ran,
	// and a start of a closed issue starts nothing, so the root stands in the workflow for it and
	// takes its closed shape only afterwards.
	putOutboxIssue(t, pool, records, root)
	sup, runtime := newOutboxSupervisor(t, "legion", t.TempDir())
	trees := outboxTreeStore(t, pool, root.Key)
	sup.store, sup.deps.Store = trees, trees
	provisioned, removed := 0, 0
	engine := workflow.New(records, workflow.Config{Project: "legion", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	admission := admit.New(records, engine, 2, "legion", quietLogger())
	runner := &outbox{
		dispatchProject: "LEGION",
		pool:            pool, records: records, supervisor: sup, trees: trees, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		githubAPI: newBranchGitHub(t, nil, branchExists).url,
		dispatch:  &outboxDispatch{issue: dispatch.Issue{Key: root.Key, Status: "todo"}}, handlers: []intake.Handler{engine, admission},
		now: func() time.Time { return time.Now().Add(time.Hour) }, log: quietLogger(),
		acts: outboxActs{
			provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
				provisioned++
				return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
			},
			remove: func(context.Context, workspace.Workspace, sync.Locker) error { removed++; return nil },
		},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return time.Now().Add(time.Hour) },
	}

	// The tree's architect ran on a session before the tree closed.
	if err := runner.execute(ctx, mustOutboxRow(t, root.Key, record.SuperviseRequest{Op: "start", Tree: root.Tree, Role: claim.RoleArchitect, Generation: root.Generation}, time.Now())); err != nil {
		t.Fatalf("start the architect: %v", err)
	}
	token, err := claim.NewToken("legion", root.Key, claim.RoleArchitect)
	if err != nil {
		t.Fatalf("claim token: %v", err)
	}
	machine, _ := sup.Machine(token)
	if err := machine.Handle(ctx, supervise.RequestRegister{Claim: token, Generation: machine.Claim().Generation, Session: "ses-architect", SessionFile: "/tmp/architect.jsonl"}); err != nil {
		t.Fatalf("register the architect: %v", err)
	}

	// The tree closes and lingers, then its linger expires: every claim stops and the workspace goes.
	until := time.Now().Add(-time.Minute)
	root.Phase, root.Status, root.LingerUntil = phase.Done, "done", &until
	putOutboxIssue(t, pool, records, root)
	if _, err := intake.ApplyFact(ctx, pool, "outbox", "linger:LEGION-208:3", intake.LingerExpired{Issue: root.Key, Generation: 3}, engine, admission); err != nil {
		t.Fatalf("apply linger expiry: %v", err)
	}
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the linger effects: %v", err)
	}
	if got := machine.Claim().State; got != supervise.StateRetired || removed != 1 {
		t.Fatalf("after linger expiry the architect is %s with %d workspace removals, want retired and one", got, removed)
	}
	testwait.Returns(t, "the architect's machine's decisions in flight to end", machine.Wait)
	if _, held := sup.Machine(token); held {
		t.Fatalf("the retired architect %s still has a machine", token)
	}

	// The root closed with no merge in its record: a person's confirmation that its work never
	// merged (D17) is what lets the todo take today's re-admission.
	confirmOutboxNeverMerged(t, pool, root.Key)
	// The human sets the closed root back to todo.
	if _, err := intake.ApplyFact(ctx, pool, "dispatch", "todo-again", intake.DispatchIssue{Key: root.Key, ResolvedRepo: "acme/widgets", Seq: 6, Type: "issue.updated", Status: "todo", Title: root.Title, Rank: root.Rank, HandedOver: true}, engine, admission); err != nil {
		t.Fatalf("apply the todo: %v", err)
	}
	drainFixtureRank(t, pool, admission, runner.dispatch, engine, admission)
	// The first run creates the re-admitted root's branch, which its architect's start waits for;
	// the second runs that start.
	for range 2 {
		if err := runner.RunOnce(ctx); err != nil {
			t.Fatalf("run the re-admission effects: %v", err)
		}
	}
	restarted, held := sup.Machine(token)
	if !held || restarted == machine {
		t.Fatalf("re-admission did not rebuild the evicted architect %s", token)
	}
	got := restarted.Claim()
	if got.State != supervise.StateLaunching || provisioned != 2 {
		t.Fatalf("re-admitted architect is %s after %d provisions, want launching on a provisioned workspace", got.State, provisioned)
	}
	resumes := runtime.CallsOf("Resume")
	if len(resumes) != 1 || resumes[0].Spec.ResumeSessionFile != "/tmp/architect.jsonl" {
		t.Fatalf("resume calls = %+v, want the kept session relaunched once", resumes)
	}
	t.Run("mid-phase member roles", checkReopenedMembers)
}

// A tree's workspace removal serves the generation whose linger expired. One still waiting out its
// backoff when the tree is re-admitted finishes without acting: the workspace there now is the next
// generation's, just provisioned for the relaunched architect. That holds even when the re-admitted
// generation has closed and lingers in turn before the old removal retries (its backoff can reach
// 64 seconds): the tree lingers again, but the removal serves the earlier generation.
func TestAnEarlierGenerationsWorkspaceRemovalLeavesTheReadmittedTreesWorkspace(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	ctx := context.Background()
	until := time.Now().Add(-time.Minute)
	root := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Done, Generation: 3, Status: "done", Rank: "U", LingerUntil: &until, LastDispatchSeq: 5}
	putOutboxIssue(t, pool, records, root)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	engine := workflow.New(records, workflow.Config{Project: "legion", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	admission := admit.New(records, engine, 2, "legion", quietLogger())
	clock := time.Now().Add(time.Hour)
	removals, busy := 0, true
	runner := &outbox{
		dispatchProject: "LEGION",
		pool:            pool, records: records, supervisor: sup, trees: outboxTreeStore(t, pool, root.Key), tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		dispatch: &outboxDispatch{issue: dispatch.Issue{Key: root.Key, Status: "todo"}}, handlers: []intake.Handler{engine, admission},
		now: func() time.Time { return clock }, log: quietLogger(),
		acts: outboxActs{
			provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
				return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
			},
			remove: func(context.Context, workspace.Workspace, sync.Locker) error {
				removals++
				if busy {
					return errors.New("jj workspace forget: the repository is locked")
				}
				return nil
			},
		},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock },
	}
	if _, err := intake.ApplyFact(ctx, pool, "outbox", "linger:LEGION-208:3", intake.LingerExpired{Issue: root.Key, Generation: 3}, engine, admission); err != nil {
		t.Fatalf("apply linger expiry: %v", err)
	}
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the linger effects: %v", err)
	}
	if removals != 1 || workspaceRemovals(t, pool) != 1 {
		t.Fatalf("after a failed removal: %d attempts, %d rows, want one attempt and its row waiting", removals, workspaceRemovals(t, pool))
	}

	// The root closed with no merge in its record: a person's confirmation that its work never
	// merged (D17) is what lets the todo take today's re-admission.
	confirmOutboxNeverMerged(t, pool, root.Key)
	busy = false
	if _, err := intake.ApplyFact(ctx, pool, "dispatch", "todo-again", intake.DispatchIssue{Key: root.Key, ResolvedRepo: "acme/widgets", Seq: 6, Type: "issue.updated", Status: "todo", Title: root.Title, Rank: root.Rank, HandedOver: true}, engine, admission); err != nil {
		t.Fatalf("apply the todo: %v", err)
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		readmitted, err := records.Issue(ctx, tx, root.Key)
		if err != nil || readmitted == nil {
			return err
		}
		if readmitted.Generation != 4 {
			t.Errorf("re-admitted generation = %d, want 4", readmitted.Generation)
		}
		lingering := time.Now().Add(time.Hour)
		readmitted.Status, readmitted.LingerUntil = "done", &lingering
		_, err = seedIssueAt(ctx, tx, records, *readmitted, phase.Done)
		return err
	}); err != nil {
		t.Fatalf("close the re-admitted generation: %v", err)
	}
	clock = clock.Add(2 * time.Minute)
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the re-admission effects: %v", err)
	}
	if removals != 1 || workspaceRemovals(t, pool) != 0 {
		t.Fatalf("after re-admission: %d removal attempts, %d rows, want the first generation's row finished without removing", removals, workspaceRemovals(t, pool))
	}
}

// Under a runtime that provisions each claim's workspace in its own pod (C4), the daemon provisions
// none and removes none: a start spawns the claim with no workspace on the host, a retired claim's
// relaunch provisions nothing, and a tree's removal row finishes without acting.
func TestARuntimeThatProvisionsInItsPodsLeavesTheHostWithoutWorkspaces(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	ctx := context.Background()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Planning, Generation: 1, Status: "in_progress"}
	putOutboxIssue(t, pool, records, issue)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	rt.InPod = true
	provisions, removals := 0, 0
	runner := &outbox{
		dispatchProject: "LEGION",
		pool:            pool, records: records, supervisor: sup, trees: outboxTreeStore(t, pool, issue.Tree), project: "legion", stateDir: t.TempDir(), log: quietLogger(),
		acts: outboxActs{
			provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
				provisions++
				return workspace.Workspace{}, nil
			},
			remove: func(context.Context, workspace.Workspace, sync.Locker) error { removals++; return nil },
		},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
		now: time.Now,
	}

	start := record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleArchitect, Generation: issue.Generation}
	if err := runner.execute(ctx, mustOutboxRow(t, issue.Key, start, time.Now())); err != nil {
		t.Fatalf("start the architect: %v", err)
	}
	// The tree's linger expires: its close and its workspace removal run while it lingers.
	until := time.Now().Add(-time.Minute)
	issue.LingerUntil = &until
	putOutboxIssue(t, pool, records, issue)
	if err := runner.execute(ctx, mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "tree_close", Tree: issue.Tree, Role: claim.RoleArchitect, Generation: issue.Generation, Linger: issue.Generation}, time.Now())); err != nil {
		t.Fatalf("close the tree: %v", err)
	}
	if err := runner.execute(ctx, mustOutboxRow(t, issue.Key, record.WorkspaceRemove{Linger: issue.Generation}, time.Now())); err != nil {
		t.Fatalf("remove the workspace: %v", err)
	}
	// Re-admission ends the linger, and the retired architect is relaunched.
	issue.LingerUntil = nil
	putOutboxIssue(t, pool, records, issue)
	if err := runner.execute(ctx, mustOutboxRow(t, issue.Key, start, time.Now())); err != nil {
		t.Fatalf("relaunch the retired architect: %v", err)
	}
	if launches := len(rt.CallsOf("Spawn")) + len(rt.CallsOf("Resume")); launches != 2 {
		t.Errorf("the runtime saw %d launches, want the start and the relaunch", launches)
	}
	if provisions != 0 || removals != 0 {
		t.Errorf("the daemon provisioned %d and removed %d host workspaces, want none", provisions, removals)
	}
	if _, err := os.Stat(filepath.Join(runner.stateDir, "workspaces")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the state directory has a workspaces directory (%v), want none", err)
	}
}

func workspaceRemovals(t *testing.T, pool *store.Pool) int {
	t.Helper()
	var count int
	if err := pool.QueryRow(context.Background(), `select count(*) from outbox where kind = 'workspace_remove'`).Scan(&count); err != nil {
		t.Fatalf("count workspace removal rows: %v", err)
	}
	return count
}

// A re-admission starts the root's architect again. The linger suspended it, so the start normally
// resumes it and the resume's ready tells it its tree. It is still running in two cases: its claim
// was mid-launch when the linger's suspend ran, which the machine ignores while launching, so it
// came up during the linger and was told nothing; or the re-admission's start ran before the
// linger's suspend. Then the start finds it working and only records itself: no ready follows, and
// without a catch-up the architect would sit through the new generation untold. The start tells
// it, as a ready would, for the launch that runs. A start that launches the claim tells nothing:
// its ready will.
func TestAStartThatFindsTheRootArchitectRunningTellsItItsTree(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	ctx := context.Background()
	root := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 5}
	putOutboxIssue(t, pool, records, root)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	engine := workflow.New(records, workflow.Config{Project: "legion", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	admission := admit.New(records, engine, 2, "legion", quietLogger())
	runner := &outbox{
		dispatchProject: "LEGION",
		pool:            pool, records: records, supervisor: sup, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		handlers: []intake.Handler{engine, admission}, now: time.Now, log: quietLogger(),
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
		}},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
	}
	if err := runner.execute(ctx, mustOutboxRow(t, root.Key, record.SuperviseRequest{Op: "start", Tree: root.Tree, Role: claim.RoleArchitect, Generation: 1}, time.Now())); err != nil {
		t.Fatalf("start the architect: %v", err)
	}
	catchUpReasons := func() []string {
		t.Helper()
		rows, err := pool.Query(ctx, "select (payload->>'reason') || ' launch=' || (payload->'catch_up'->>'launch') from outbox where kind = 'notice' and payload->>'kind' = 'catch-up' order by id")
		if err != nil {
			t.Fatalf("read the catch-ups: %v", err)
		}
		told, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("scan the catch-ups: %v", err)
		}
		return told
	}
	if told := catchUpReasons(); len(told) != 0 {
		t.Fatalf("the start that launched the architect queued catch-ups %q; want none before its ready", told)
	}
	token, err := claim.NewToken("legion", root.Key, claim.RoleArchitect)
	if err != nil {
		t.Fatalf("claim token: %v", err)
	}
	machine, _ := sup.Machine(token)
	launch := machine.Claim().Generation
	for _, ev := range []supervise.Event{
		supervise.StreamHello{Claim: token, Generation: launch},
		supervise.RequestRegister{Claim: token, Generation: launch, Session: "ses-architect", SessionFile: "/tmp/architect.jsonl"},
		supervise.RequestReady{Claim: token, Generation: launch, Session: "ses-architect"},
	} {
		if err := machine.Handle(ctx, ev); err != nil {
			t.Fatalf("handle %T: %v", ev, err)
		}
	}

	// The tree is re-admitted at generation 2 while that architect still runs.
	root.Generation = 2
	readmitOutboxRoot(t, pool, records, root)
	start := mustOutboxRow(t, root.Key, record.SuperviseRequest{Op: "start", Tree: root.Tree, Role: claim.RoleArchitect, Generation: 2}, time.Now())
	if err := runner.execute(ctx, start); err != nil {
		t.Fatalf("start the running architect for generation 2: %v", err)
	}
	told := catchUpReasons()
	want := fmt.Sprintf("the tree of LEGION-208 at generation 2 as the daemon records it now; start or resume it as your role says launch=%d", launch)
	if len(told) != 1 || told[0] != want || machine.Claim().State != supervise.StateReady {
		t.Fatalf("after the generation 2 start, catch-ups %q with the architect %s; want one, %q, and the architect left running", told, machine.Claim().State, want)
	}

	// That catch-up is delivered, and the same start row runs again (a retry after a lost finish).
	if _, err := pool.Exec(ctx, "delete from outbox"); err != nil {
		t.Fatalf("deliver the queued notices: %v", err)
	}
	if err := runner.execute(ctx, start); err != nil {
		t.Fatalf("retry the generation 2 start: %v", err)
	}
	if told := catchUpReasons(); len(told) != 0 {
		t.Fatalf("the retried start queued catch-ups %q; want none, the row having told the architect already", told)
	}
}

// A Dispatch write queued while its issue was open, which Dispatch then refuses with 409
// ISSUE_CLOSED because the issue was closed before the row ran, ends on that attempt instead of
// retrying for ever. The code is not PARENT_CONTENDED, so dispatch.PermanentRefusal calls the
// refusal permanent, and both Dispatch kinds take that reading (permanentRefusal): each row is
// finished with its architect's notice written in the finish's own transaction. Before, one
// dispatch_message row of a closed issue failed ISSUE_CLOSED once a minute for days with nobody
// told. The issue's tree has finished here, which is how a Dispatch issue usually comes to be
// closed, so neither notice reaches anyone either: the architect stopped with the tree
// (stoppedWithTree), and each notice is finished undelivered with its own line rather than
// published. So a closed issue costs the outbox one attempt per row and leaves it empty.
func TestADispatchRowForAnIssueClosedAfterItWasQueuedEndsAfterOneAttempt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	now := time.Now().UTC()
	// The root LEGION-1 lingers (its tree has finished) and its architect is suspended with it,
	// the pair stoppedWithTree reads. LEGION-2's notices are that root architect's, since
	// LEGION-2 has no sub-architect of its own running.
	noticeTree(t, pool, records, true)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaim(t, sup, "LEGION-1", supervise.StateSuspended)
	const body = "READY #42 at head\n\nthe rest of the packet"
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", record.MessagePost{Body: body}, now))
	// The status write carries no reason, so it makes the one Dispatch call its status is. Every
	// status row carries the kind whose rule the runner reads it by (record.StatusRowKind), so it
	// is built by that kind's own constructor rather than as a bare struct.
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2",
		record.OrdinaryStatusWrite("done", "in_progress", ""), now))
	refusal := &dispatch.Error{Status: http.StatusConflict, Code: "ISSUE_CLOSED", Message: "issue is closed"}
	client := &outboxDispatch{issue: dispatch.Issue{Key: "LEGION-2", Status: "in_progress"}, postErr: refusal, statusErr: refusal}
	publisher := &holderPublisher{}
	logs := &syncBuffer{}
	runner := &outbox{
		project: "legion", dispatchProject: "LEGION", log: slog.New(slog.NewJSONHandler(logs, nil)),
		pool: pool, records: records, dispatch: client, notices: publisher, supervisor: sup,
		now:           func() time.Time { return now },
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now },
	}

	// dispatchRows is every Dispatch row the outbox holds, by id, with the attempts it has made
	// and when it next runs: a finished row leaves none of itself, a retried row leaves one.
	type dispatchRow struct {
		Kind     string
		Attempts int
		NextAt   time.Time
	}
	dispatchRows := func() map[int64]dispatchRow {
		t.Helper()
		rows, err := pool.Query(ctx, `select id, kind, attempts, next_at from outbox
			where kind = any($1::text[]) order by id`,
			[]string{string(record.OutboxKindDispatchMessage), string(record.OutboxKindDispatchStatus)})
		if err != nil {
			t.Fatalf("read the Dispatch rows: %v", err)
		}
		defer rows.Close()
		held := map[int64]dispatchRow{}
		for rows.Next() {
			var id int64
			var row dispatchRow
			if err := rows.Scan(&id, &row.Kind, &row.Attempts, &row.NextAt); err != nil {
				t.Fatalf("read the Dispatch rows: %v", err)
			}
			held[id] = row
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read the Dispatch rows: %v", err)
		}
		return held
	}
	var messageRow, statusRow int64
	queued := dispatchRows()
	for id, row := range queued {
		switch row.Kind {
		case string(record.OutboxKindDispatchMessage):
			messageRow = id
		case string(record.OutboxKindDispatchStatus):
			statusRow = id
		}
	}
	if messageRow == 0 || statusRow == 0 {
		t.Fatalf("queued Dispatch rows %+v, want one message and one status write", queued)
	}

	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the outbox: %v", err)
	}

	// Each row made its one call and met the refusal there.
	if len(client.messages) != 1 || !strings.Contains(client.messages[0], "READY #42 at head") {
		t.Fatalf("messages posted = %q, want the one attempt the refused message is", client.messages)
	}
	if fmt.Sprint(client.statuses) != "[done]" {
		t.Fatalf("statuses written = %v, want the one attempt the refused status write is", client.statuses)
	}
	// The rows' attempts never reached 2, read from what the run left: a row the outbox finished
	// is deleted, so no Dispatch row is in the outbox at all — none retried with attempts 1 and a
	// next_at past this run, none with more — and the one call each above is every call either
	// row will ever make. A retry would leave its row here, which is what this reports.
	if left := dispatchRows(); len(left) != 0 {
		t.Fatalf("Dispatch rows left after one run at %s: %+v; want both finished on their first attempt rather than retried",
			now.Format(time.RFC3339Nano), left)
	}

	// refusalNotice is one of the notices the refusals wrote, by row id, so that the two can be
	// told apart from the rows left behind later.
	type refusalNotice struct {
		id     int64
		notice record.Notice
	}
	refusalNotices := func() []refusalNotice {
		t.Helper()
		rows, err := pool.Query(ctx, "select id, payload from outbox where kind = $1 order by id", string(record.OutboxKindNotice))
		if err != nil {
			t.Fatalf("read the notice rows: %v", err)
		}
		defer rows.Close()
		var written []refusalNotice
		for rows.Next() {
			var row refusalNotice
			var payload []byte
			if err := rows.Scan(&row.id, &payload); err != nil {
				t.Fatalf("read the notice rows: %v", err)
			}
			if err := json.Unmarshal(payload, &row.notice); err != nil {
				t.Fatalf("decode the notice of row %d: %v", row.id, err)
			}
			written = append(written, row)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read the notice rows: %v", err)
		}
		return written
	}
	var messageNotice, statusNotice refusalNotice
	written := refusalNotices()
	for _, row := range written {
		switch {
		case strings.Contains(row.notice.Reason, "READY #42 at head"):
			messageNotice = row
		case strings.Contains(row.notice.Reason, "The status done is not set"):
			statusNotice = row
		}
	}
	if len(written) != 2 || messageNotice.id == 0 || statusNotice.id == 0 {
		t.Fatalf("notice rows after the run = %+v, want one naming the refused message and one the refused status write", written)
	}
	for _, tc := range []struct {
		name string
		row  refusalNotice
	}{
		{"the refused message", messageNotice},
		{"the refused status write", statusNotice},
	} {
		if tc.row.notice.Kind != "message-refused" || tc.row.notice.Role != claim.RoleArchitect ||
			!strings.Contains(tc.row.notice.Reason, refusal.Error()) {
			t.Fatalf("the notice of %s = %+v, want a message-refused notice to the architect carrying %q",
				tc.name, tc.row.notice, refusal.Error())
		}
	}

	// rowOf is the outbox row a log line names.
	rowOf := func(line map[string]any) int64 {
		t.Helper()
		number, ok := line["row"].(float64)
		if !ok {
			t.Fatalf("the log line %v names no row", line)
		}
		return int64(number)
	}
	for _, tc := range []struct {
		name, text string
		row        int64
	}{
		{"the refused message", "outbox Dispatch message refused and dropped; its architect is told", messageRow},
		{"the refused status write", "outbox status write refused by Dispatch; its architect is told what the issue holds now", statusRow},
	} {
		lines := loggedLines(t, logs.String(), tc.text)
		if len(lines) != 1 {
			t.Fatalf("logged %q %d times for %s, want once: %s", tc.text, len(lines), tc.name, logs.String())
		}
		if rowOf(lines[0]) != tc.row || lines[0]["issue"] != "LEGION-2" ||
			!strings.Contains(fmt.Sprint(lines[0]["error"]), refusal.Error()) {
			t.Fatalf("the line for %s = %v, want it naming row %d, LEGION-2 and Dispatch's %q",
				tc.name, lines[0], tc.row, refusal.Error())
		}
	}

	// The notices the finishes wrote run on the next drain, and reach nobody: the architect that
	// owns them stopped with the tree that finished, so each is finished undelivered with its own
	// line rather than published.
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the outbox notices: %v", err)
	}
	if attempts, delivered := publisher.snapshot(); attempts != 0 || len(delivered) != 0 {
		t.Fatalf("published %d notices (%+v), want none to an architect stopped with its finished tree", attempts, delivered)
	}
	const undelivered = "outbox notice finished undelivered: its architect stopped with its finished tree"
	told := map[int64]bool{}
	lines := loggedLines(t, logs.String(), undelivered)
	for _, line := range lines {
		told[rowOf(line)] = true
	}
	if len(lines) != 2 || !told[messageNotice.id] || !told[statusNotice.id] {
		t.Fatalf("logged %q for rows %v, want it once for the refused message's notice %d and once for the status write's %d: %s",
			undelivered, told, messageNotice.id, statusNotice.id, logs.String())
	}
	if remaining := outboxRows(t, pool); remaining != 0 {
		t.Fatalf("%d rows left in the outbox, want the refusals and their notices all finished", remaining)
	}
}

// The router's 404 of a Dispatch with no route for a write ("no route for …", dispatch.NoRoute)
// ends a status write, a message post and a claim release on their first attempt, each with its
// follow-up, as any coded 404 does (dispatch.PermanentRefusal): their routes stand on every
// Dispatch, so that answer means a dispatch_url that reaches no Dispatch of the project's, and a
// status write left waiting would hold every later status write of its issue behind it (the
// store's outboxInOrder). The status write's finish queues the architect's notice that the status
// is not set, the message post's the architect's notice of the message it did not post, and the
// claim release's tells nobody; each logs its line. A step record that meets the same answer in the
// same run waits (waitsForTheRoute): it stays for its retry, logged as a wait and never as a
// failure, since a Dispatch older than the record lane serves no route of it yet.
func TestTheRoutersNotFoundEndsADispatchWriteAndAStepRecordWaitsOnIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		kind    record.OutboxKind
		payload record.OutboxPayload
		// route is the request the write makes, and meets gives that request the router's 404.
		route string
		meets func(d *outboxDispatch, noRoute error)
		// logged is the line the finish logs, and told a part of the architect's notice it queues,
		// "" where it queues none.
		logged, told string
	}{
		{name: "a status write", kind: record.OutboxKindDispatchStatus, payload: record.OrdinaryStatusWrite("done", "in_progress", ""),
			route: "PATCH /api/v1/issues/LEGION-2", meets: func(d *outboxDispatch, noRoute error) { d.statusErr = noRoute },
			logged: "outbox status write refused by Dispatch; its architect is told what the issue holds now", told: "The status done is not set"},
		{name: "a message post", kind: record.OutboxKindDispatchMessage, payload: record.MessagePost{Body: "READY #42 at head\n\nthe rest of the packet"},
			route: "POST /api/v1/issues/LEGION-2/messages", meets: func(d *outboxDispatch, noRoute error) { d.postErr = noRoute },
			logged: "outbox Dispatch message refused and dropped; its architect is told", told: "READY #42 at head"},
		{name: "a claim release", kind: record.OutboxKindClaimRelease, payload: record.ClaimRelease{},
			route: "GET /api/v1/issues/LEGION-2", meets: func(d *outboxDispatch, noRoute error) { d.getErr = noRoute },
			logged: claimRefusedLine},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			now := time.Now().UTC()
			noticeTree(t, pool, records, true)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			architectClaim(t, sup, "LEGION-1", supervise.StateSuspended)
			started := now.Add(-time.Minute)
			enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", tc.payload, now))
			enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", record.StepRecord{ID: "1f2e3d4c-5b6a-5978-8a9b-0c1d2e3f4a5b",
				Task: "default", Step: 2, Kind: "step", Role: "implementer", Type: "implementation",
				Agent: "legion-legion-legion-2-implementer", Generation: 1, StartedAt: &started}, now))
			noRoute := &dispatch.Error{Status: http.StatusNotFound, Code: "NOT_FOUND", Message: "no route for " + tc.route}
			noStepRoute := &dispatch.Error{Status: http.StatusNotFound, Code: "NOT_FOUND",
				Message: "no route for PUT /api/v1/issues/LEGION-2/steps/1f2e3d4c-5b6a-5978-8a9b-0c1d2e3f4a5b"}
			client := &outboxDispatch{issue: dispatch.Issue{Key: "LEGION-2", Status: "in_progress"}, recordErr: noStepRoute}
			tc.meets(client, noRoute)
			logs := &syncBuffer{}
			runner := &outbox{
				project: "legion", dispatchProject: "LEGION", log: slog.New(slog.NewJSONHandler(logs, nil)),
				pool: pool, records: records, dispatch: client, notices: &holderPublisher{}, supervisor: sup,
				now:           func() time.Time { return now },
				owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now },
			}
			if err := runner.RunOnce(ctx); err != nil {
				t.Fatalf("run the outbox: %v", err)
			}

			attemptsOf := func(kind record.OutboxKind) []int {
				t.Helper()
				rows, err := pool.Query(ctx, `select attempts from outbox where kind = $1 order by id`, string(kind))
				if err != nil {
					t.Fatalf("read the %s rows: %v", kind, err)
				}
				attempts, err := pgx.CollectRows(rows, pgx.RowTo[int])
				if err != nil {
					t.Fatalf("read the %s rows: %v", kind, err)
				}
				return attempts
			}
			if left := attemptsOf(tc.kind); len(left) != 0 {
				t.Errorf("the row of %s stands after the router's 404 with attempts %v, want it ended on its first attempt", tc.name, left)
			}
			if lines := loggedLines(t, logs.String(), tc.logged); len(lines) != 1 || !strings.Contains(fmt.Sprint(lines[0]["error"]), noRoute.Message) {
				t.Errorf("logged %q %d times, want once naming the router's %q: %s", tc.logged, len(lines), noRoute.Message, logs.String())
			}
			rows, err := pool.Query(ctx, "select payload from outbox where kind = $1 order by id", string(record.OutboxKindNotice))
			if err != nil {
				t.Fatalf("read the notice rows: %v", err)
			}
			payloads, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
			if err != nil {
				t.Fatalf("read the notice rows: %v", err)
			}
			var told []record.Notice
			for _, payload := range payloads {
				var notice record.Notice
				if err := json.Unmarshal(payload, &notice); err != nil {
					t.Fatalf("decode a notice: %v", err)
				}
				told = append(told, notice)
			}
			switch {
			case tc.told == "" && len(told) != 0:
				t.Errorf("notices queued = %+v, want none: the finish of %s tells nobody", told, tc.name)
			case tc.told != "" && (len(told) != 1 || told[0].Kind != "message-refused" || told[0].Role != claim.RoleArchitect ||
				!strings.Contains(told[0].Reason, tc.told) || !strings.Contains(told[0].Reason, noRoute.Message)):
				t.Errorf("notices queued = %+v, want the architect's one message-refused notice saying %q, naming %q", told, tc.told, noRoute.Message)
			}

			if left := attemptsOf(record.OutboxKindStepRecord); !slices.Equal(left, []int{1}) {
				t.Errorf("the step record's rows after the router's 404 have attempts %v, want the one row kept for its retry after 1", left)
			}
			waited := loggedLines(t, logs.String(), `"msg":"outbox row waits"`)
			if len(waited) != 1 || !strings.Contains(fmt.Sprint(waited[0]), "step_record") {
				t.Errorf("logged %d waits, want the step record's one: %s", len(waited), logs.String())
			}
			if failed := loggedLines(t, logs.String(), "outbox row failed"); len(failed) != 0 {
				t.Errorf("logged %d failed attempts, want none: the row of %s ended and the step record waits: %s", len(failed), tc.name, logs.String())
			}
		})
	}
}

// openOutboxStore is a store on the test database pool answers, for a rig whose supervisor reads
// a claim through the store itself rather than through its machines (supervisor.Step).
func openOutboxStore(t *testing.T, pool *store.Pool) *store.Store {
	t.Helper()
	st, err := testpg.OpenStore(context.Background(), pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open a store on the test database: %v", err)
	}
	t.Cleanup(st.Close)
	return st
}
