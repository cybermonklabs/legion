package daemon

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// closeReadBoard is outboxDispatch answering the reads of an issue's close: its results (and its
// results at one commit, each commit asked kept in askedAt), its children, and its Verification
// document's approval and blocks at each version. resultsErr is what the results read answers in
// place of all that. resultsGate, where set, holds the first Dispatch call at the existing gate.
type closeReadBoard struct {
	*outboxDispatch
	mu         sync.Mutex
	results    dispatch.IssueResults
	atHead     dispatch.IssueResults
	askedAt    []string
	children   []dispatch.IssueChild
	approved   int
	blocks     map[int][]dispatch.DocumentBlock
	resultsErr error

	resultsGate *gate
}

func (d *closeReadBoard) IssueResults(context.Context, string) (dispatch.IssueResults, error) {
	if d.resultsGate != nil {
		d.resultsGate.enter()
	}
	return d.results, d.resultsErr
}

func (d *closeReadBoard) IssueResultsAt(_ context.Context, _, commit string) (dispatch.IssueResults, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.askedAt = append(d.askedAt, commit)
	return d.atHead, nil
}

func (d *closeReadBoard) IssueChildren(context.Context, string) ([]dispatch.IssueChild, error) {
	return d.children, nil
}

func (d *closeReadBoard) ApprovedVersionBefore(context.Context, string, int) (int, error) {
	return d.approved, nil
}

func (d *closeReadBoard) PlanDocument(_ context.Context, artifactID string, version int) (dispatch.DocumentVersion, error) {
	blocks, held := d.blocks[version]
	if !held {
		return dispatch.DocumentVersion{}, &dispatch.Error{Status: http.StatusNotFound, Code: "NOT_FOUND", Message: "the document has no such version"}
	}
	return dispatch.DocumentVersion{ArtifactID: artifactID, IssueKey: "LEGION-208", Version: version, Blocks: blocks}, nil
}

// The read of an issue's checks for its close reads Dispatch's results, the results at the newest
// merge's final head where a before_merge check has no subject at that head, the issue's
// children, and the Verification document's approved and current check blocks, and carries them
// back as one CloseChecksRead fact of the issue: the generation captured before the first Dispatch
// call, the moment that call began, and the answer in the close's stored layout
// (record.CheckReadAnswer). A check with a subject at the merge head is read once. A client's
// error fails the row, so the outbox retries it, and the fact says why the read failed. An
// upstream error page is kept as the daemon stores a far side's error text, cut to its start.
func TestACloseReadCarriesTheStatesBack(t *testing.T) {
	t.Parallel()
	const mergeHead = "1111111111111111111111111111111111111111"
	const openHead = "2222222222222222222222222222222222222222"
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	since := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	putOutboxIssue(t, pool, records, waitingIssue(t, since, record.StoredWait{Entered: since}))
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := records.PutMergeSnapshot(ctx, tx, "LEGION-208", record.Merge{Number: 70, Head: mergeHead, SHA: "a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0",
			Base: "main", Repo: "acme/widgets", MergedAt: since})
		return err
	}); err != nil {
		t.Fatalf("store the merge snapshot: %v", err)
	}
	beforeMerge := func(head string) dispatch.CheckBlock {
		return dispatch.CheckBlock{BlockID: "k1", When: dispatch.CheckBeforeMerge, PassStands: dispatch.PassStands{Answer: dispatch.PassStandsNo,
			Subjects: []dispatch.PassStandsSubject{{Basis: dispatch.CheckBasis{Kind: dispatch.CheckBasisPullRequest, Commit: head}, Answer: dispatch.PassStandsNo,
				Reason: dispatch.PassStandsReasonNoResult}}}}
	}
	check := []dispatch.DocumentBlock{{ID: "k1", Type: "check", Attributes: map[string]string{"when": "before_merge"}, Text: "The change answers."}}
	board := &closeReadBoard{
		outboxDispatch: &outboxDispatch{
			issue:    dispatch.Issue{Key: "LEGION-208", Status: "testing"},
			approval: dispatch.Approval{IssueKey: "LEGION-208", State: "approved", LatestVersion: 3},
		},
		results: dispatch.IssueResults{Issue: "LEGION-208", VerificationArtifactID: "verification-208", Checks: []dispatch.CheckBlock{beforeMerge(openHead)}},
		atHead: dispatch.IssueResults{Issue: "LEGION-208", VerificationArtifactID: "verification-208", Checks: []dispatch.CheckBlock{{BlockID: "k1",
			When: dispatch.CheckBeforeMerge, ComparedWith: []dispatch.CheckBasis{{Kind: dispatch.CheckBasisNamed, Commit: mergeHead}},
			PassStands: dispatch.PassStands{Answer: dispatch.PassStandsYes}}}},
		children: []dispatch.IssueChild{{Key: "LEGION-209", Status: "backlog"}},
		approved: 2,
		blocks:   map[int][]dispatch.DocumentBlock{2: check, 3: check},
	}
	handler := &outboxFactHandler{}
	readAt := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	runner := &outbox{log: quietLogger(), pool: pool, records: records, dispatch: board, handlers: []intake.Handler{handler},
		now: func() time.Time { return readAt }}
	run := func(id int64) error {
		t.Helper()
		row := mustOutboxRow(t, "LEGION-208", record.CloseRead{Generation: 3}, time.Now())
		row.ID = id
		return runner.execute(context.Background(), row)
	}

	if err := run(81); err != nil {
		t.Fatalf("the read: %v", err)
	}
	want := intake.CloseChecksRead{Issue: "LEGION-208", Generation: 3, ReadAt: readAt, Answer: &record.CheckReadAnswer{
		Results: board.results, AtMergeHead: &board.atHead, Children: board.children,
		Approval: &record.CheckApproval{Version: 2, Approved: check, Current: check}}}
	if facts := handler.facts(); len(facts) != 1 || !reflect.DeepEqual(facts[0], want) {
		t.Fatalf("the read carried %#v, want one fact %#v", facts, want)
	}
	if !slices.Equal(board.askedAt, []string{mergeHead}) {
		t.Fatalf("the read asked the results at %q, want once at the merge head %s", board.askedAt, mergeHead)
	}

	board.results.Checks = []dispatch.CheckBlock{beforeMerge(mergeHead)}
	if err := run(82); err != nil {
		t.Fatalf("the read of a check with a subject at the merge head: %v", err)
	}
	if facts := handler.facts(); len(facts) != 2 || facts[1].(intake.CloseChecksRead).Answer.AtMergeHead != nil || len(board.askedAt) != 1 {
		t.Fatalf("a check with a subject at the merge head was read at %q, carrying %#v; want no read at one commit", board.askedAt, facts)
	}

	board.resultsErr = &dispatch.Error{Status: http.StatusServiceUnavailable, Code: "UNAVAILABLE", Message: "Dispatch is down"}
	row := mustOutboxRow(t, "LEGION-208", record.CloseRead{Generation: 3}, time.Now())
	row.ID = 83
	err := runner.execute(context.Background(), row)
	var refusal *dispatch.Error
	if err == nil || !errors.As(err, &refusal) || permanentRefusal(row, err) {
		t.Fatalf("a read Dispatch failed = %v, want a failure the row runs again on", err)
	}
	facts := handler.facts()
	failed, ok := facts[len(facts)-1].(intake.CloseChecksRead)
	if len(facts) != 3 || !ok || failed.Answer != nil || failed.Failure == "" || !failed.ReadAt.Equal(readAt) || failed.Generation != 3 {
		t.Fatalf("the failed read carried %#v, want a fact naming why it failed and no answer", facts)
	}

	page := "<html><body>" + strings.Repeat("<p>502 Bad Gateway</p>", 400) + "</body></html>"
	board.resultsErr = &dispatch.Error{Status: http.StatusBadGateway, Message: page}
	row = mustOutboxRow(t, "LEGION-208", record.CloseRead{Generation: 3}, time.Now())
	row.ID = 84
	if err := runner.execute(context.Background(), row); err == nil {
		t.Fatal("a read Dispatch answered with an error page succeeded, want a failure the row runs again on")
	}
	facts = handler.facts()
	cut, ok := facts[len(facts)-1].(intake.CloseChecksRead)
	want = intake.CloseChecksRead{Issue: "LEGION-208", Generation: 3, ReadAt: readAt,
		Failure: storetext.FarSideError("read the results of LEGION-208: " + page)}
	if len(facts) != 4 || !ok || !reflect.DeepEqual(cut, want) || utf8.RuneCountInString(cut.Failure) > storetext.FarSideErrorRunes {
		t.Fatalf("the read answered by an error page of %d bytes carried %d runes of failure, want it cut to its first %d: %#v",
			len(page), utf8.RuneCountInString(cut.Failure), storetext.FarSideErrorRunes, cut)
	}
}

// The real change transition keeps an older waiting row unchanged. A read started after creation
// can end the withdrawn no-PR change; a read already in flight keeps its old identity and cannot.
func TestACloseReadKeepsItsReadStartGeneration(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		inFlight bool
	}{
		{name: "an older queued row starts after the change"},
		{name: "an old read is in flight across the change", inFlight: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			since := time.Date(2026, 12, 8, 2, 0, 0, 0, time.UTC)
			issue := waitingIssue(t, since, record.StoredWait{Entered: since})
			putOutboxIssue(t, pool, records, issue)
			issue.Merge = record.Merge{Number: 70, Head: "1111111111111111111111111111111111111111",
				SHA: "2222222222222222222222222222222222222222", Base: "main", Repo: issue.Repo, MergedAt: since}
			defect := record.Defect{Issue: issue.Key, Generation: issue.Generation, Kind: record.DefectKindDefect,
				Text: "The retry never stops.", Role: claim.RoleImplementer, Head: issue.Merge.Head, ReportedAt: since}
			if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
				if _, err := records.PutMergeSnapshot(ctx, tx, issue.Key, issue.Merge); err != nil {
					return err
				}
				var err error
				defect.ID, err = records.PutDefect(ctx, tx, defect)
				return err
			}); err != nil {
				t.Fatalf("record the merge and reported defect: %v", err)
			}
			row := mustOutboxRow(t, issue.Key, record.CloseRead{Generation: issue.Generation}, since)
			enqueueOutbox(t, pool, records, row)
			if err := pool.QueryRow(t.Context(), "select id, payload from outbox where issue = $1 and kind = 'close_read'", issue.Key).
				Scan(&row.ID, &row.Payload); err != nil {
				t.Fatalf("read the queued close_read: %v", err)
			}
			queuedPayload := string(row.Payload)
			gate := newGate()
			t.Cleanup(gate.open)
			board := &closeReadBoard{results: dispatch.IssueResults{Issue: issue.Key}, resultsGate: gate}
			handler := &outboxFactHandler{}
			readAt := since.Add(time.Minute)
			if !tc.inFlight {
				readAt = since.Add(3 * time.Minute)
			}
			now := since.Add(2 * time.Minute)
			engine := workflow.New(records, workflow.Config{Project: issue.Project, Steps: config.DesignGateRootIssues.Steps(),
				Clock: func() time.Time { return now }}, quietLogger())
			runner := &outbox{log: quietLogger(), pool: pool, records: records, dispatch: board,
				handlers: []intake.Handler{handler, engine}, now: func() time.Time { return readAt }}
			done := make(chan error, 1)
			if tc.inFlight {
				go func() { done <- runner.execute(t.Context(), row) }()
				testwait.Eventually(t, "the read's first Dispatch call", func() bool { return gate.entries() == 1 })
			}

			if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
				if err := engine.StartNextChange(ctx, tx, issue, []record.Defect{defect}, workflow.ChangeInPlace(issue)); err != nil {
					return err
				}
				withdrawn, err := records.WithdrawDefect(ctx, tx, issue.Key, defect.ID, "The retry was the fixture's.", now)
				if err == nil && !withdrawn {
					t.Error("the carried reported defect was not withdrawn")
				}
				return err
			}); err != nil {
				t.Fatalf("create the next change and withdraw its reported defect: %v", err)
			}
			issue = recordOf(t, pool, records, issue.Key)
			if issue.Generation != defect.Generation+1 || issue.NextChange != issue.Generation || issue.Phase != phase.Admitted {
				t.Fatalf("the real change transition did not create the next generation: %+v", issue)
			}
			var queuedID int64
			var payload string
			if err := pool.QueryRow(t.Context(), "select id, payload::text from outbox where issue = $1 and kind = 'close_read'", issue.Key).
				Scan(&queuedID, &payload); err != nil {
				t.Fatalf("read the older queued close_read after the generation changed: %v", err)
			}
			if queuedID != row.ID || payload != queuedPayload {
				t.Fatalf("the generation change replaced or relabelled close_read: row %d %s, want row %d %s", queuedID, payload, row.ID, queuedPayload)
			}
			now = since.Add(4 * time.Minute)
			gate.open()
			if !tc.inFlight {
				go func() { done <- runner.execute(t.Context(), row) }()
			}
			if err := testwait.Receive(t, "the close_read executor's answer", done); err != nil {
				t.Fatalf("execute the older close_read: %v", err)
			}
			wantGeneration := issue.Generation
			if tc.inFlight {
				wantGeneration--
			}
			facts := handler.facts()
			if len(facts) != 1 {
				t.Fatalf("the executor returned %d facts, want its one real read: %#v", len(facts), facts)
			}
			read, ok := facts[0].(intake.CloseChecksRead)
			if !ok || read.Generation != wantGeneration || !read.ReadAt.Equal(readAt) || read.Failure != "" ||
				read.Answer == nil || read.Answer.Results.Issue != issue.Key || gate.entries() != 1 {
				t.Fatalf("read-start identity: got %#v after %d Dispatch reads, want generation %d at %s with its answer",
					facts[0], gate.entries(), wantGeneration, readAt)
			}
			after := recordOf(t, pool, records, issue.Key)
			wantPhase, wantChange := phase.Verifying, uint64(0)
			if tc.inFlight {
				wantPhase, wantChange = phase.Admitted, issue.Generation
			}
			if after.Generation != issue.Generation || after.Phase != wantPhase || after.NextChange != wantChange || after.NextChanges != 1 {
				t.Fatalf("read-start change fence: got generation %d phase %s next change %d count %d, want %d %s %d count 1",
					after.Generation, after.Phase, after.NextChange, after.NextChanges, issue.Generation, wantPhase, wantChange)
			}
		})
	}
}
