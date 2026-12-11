package daemon

import (
	"context"
	"encoding/json"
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

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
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

func (d *closeReadBoard) ApprovedVersionBefore(context.Context, string, int) (int, []dispatch.Review, error) {
	return d.approved, nil, nil
}

func (d *closeReadBoard) PlanDocument(_ context.Context, artifactID string, version int) (dispatch.DocumentVersion, error) {
	blocks, held := d.blocks[version]
	if !held {
		return dispatch.DocumentVersion{}, &dispatch.Error{Status: http.StatusNotFound, Code: "NOT_FOUND", Message: "the document has no such version"}
	}
	return dispatch.DocumentVersion{ArtifactID: artifactID, IssueKey: "LEGION-208", Version: version, Blocks: blocks}, nil
}

// The read of an issue's checks for its close reads Dispatch's results, the results at the recorded
// merge's final head where a before_merge check has no subject at that head, the issue's children,
// and the Verification document's approved and current check blocks. It also collects directed
// ancestry for a different selected after_merge basis. It carries one CloseChecksRead fact of the
// issue: the generation captured before the first Dispatch call, the moment that call began, and
// the answer in the close's stored layout (record.CheckReadAnswer). A check with a subject at the
// merge head is read once. A Dispatch or comparison error fails the row, so the outbox retries it,
// and the fact says why the read failed. An upstream error page is cut to its start.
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

	// The ancestry table keeps the recorded repository's owner-scoped client, serving-name
	// routing and directed comparison, selects only the first basis, and deduplicates within
	// this read. Exact or empty selected merges need no GitHub client. Failed comparisons grant
	// no authority and retry normally; behind or diverged comparisons succeed without a proof.
	// Every read still supplements the recorded primary head rather than the repair's head.
	const recordedMerge = "a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0"
	const laterMerge = "b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1"
	for index, tc := range []struct {
		name         string
		status       int
		body         string
		recordedRepo string
		servingRepo  string
		fallback     bool
		firstEmpty   bool
		firstOther   bool
		exact        bool
		noTokens     bool
		counts       bool
		fails        bool
	}{
		{name: "C04_explicit_recorded_repository", body: `{"status":"ahead"}`, recordedRepo: "archive/infra", counts: true},
		{name: "C06_comparison_behind", body: `{"status":"behind"}`},
		{name: "C07_comparison_diverged", body: `{"status":"diverged"}`},
		{name: "C08_comparison_request_fails", status: http.StatusServiceUnavailable, body: `{"message":"unavailable"}`, fails: true},
		{name: "C09_comparison_status_missing", body: `{}`, fails: true},
		{name: "C10_comparison_status_empty", body: `{"status":""}`, fails: true},
		{name: "C11_comparison_status_unknown", body: `{"status":"new-status"}`, fails: true},
		{name: "C12_comparison_json_invalid", body: `{`, fails: true},
		{name: "omitted repository uses the issue repository", body: `{"status":"ahead"}`, fallback: true, counts: true},
		{name: "identical comparison proves a differently spelled commit", body: `{"status":"identical"}`, counts: true},
		{name: "recorded repository routes through its serving name", body: `{"status":"ahead"}`,
			recordedRepo: "archive/infra", servingRepo: "current/infra", counts: true},
		{name: "first matching basis is empty", firstEmpty: true},
		{name: "only the first matching basis is compared", body: `{"status":"behind"}`, firstOther: true},
		{name: "exact merge needs no GitHub client", exact: true, noTokens: true, counts: true},
		{name: "missing tokens fails ordinarily", noTokens: true, fails: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			merge := record.Merge{Number: 70 + index, Head: mergeHead, SHA: recordedMerge, Base: "main", Repo: "acme/widgets",
				MergedAt: since.Add(time.Duration(index+1) * time.Minute)}
			if tc.recordedRepo != "" {
				merge.Repo = tc.recordedRepo
			}
			if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
				_, err := records.PutMergeSnapshot(ctx, tx, "LEGION-208", merge)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			basis := dispatch.CheckBasis{Kind: dispatch.CheckBasisBranch, Repo: merge.Repo, Branch: "main", MergeCommit: laterMerge}
			if tc.fallback {
				basis.Repo = ""
			}
			if tc.exact {
				basis.MergeCommit = recordedMerge
			}
			bases := []dispatch.CheckBasis{basis}
			selected := basis.MergeCommit
			if tc.firstEmpty || tc.firstOther {
				first := basis
				first.MergeCommit = ""
				if tc.firstOther {
					first.MergeCommit = openHead
				}
				bases, selected = append([]dispatch.CheckBasis{first}, bases...), first.MergeCommit
			}
			after := dispatch.CheckBlock{BlockID: "c-after", When: dispatch.CheckAfterMerge, ComparedWith: bases,
				PassStands: dispatch.PassStands{Answer: dispatch.PassStandsYes}}
			another := after
			another.BlockID = "c-also-after"
			primary := beforeMerge(openHead)
			primary.PassStands.Answer = dispatch.PassStandsYes
			primary.PassStands.Subjects[0].Answer = dispatch.PassStandsYes
			localBoard := &closeReadBoard{outboxDispatch: &outboxDispatch{},
				results: dispatch.IssueResults{Issue: "LEGION-208", Checks: []dispatch.CheckBlock{primary, after, another}},
				atHead: dispatch.IssueResults{Issue: "LEGION-208", Checks: []dispatch.CheckBlock{{BlockID: "k1", When: dispatch.CheckBeforeMerge,
					ComparedWith: []dispatch.CheckBasis{{Kind: dispatch.CheckBasisNamed, Commit: mergeHead}},
					PassStands:   dispatch.PassStands{Answer: dispatch.PassStandsNo, Reason: dispatch.PassStandsReasonNoResult}}}}}
			localHandler := &outboxFactHandler{}
			executor := &outbox{log: quietLogger(), pool: pool, records: records, dispatch: localBoard,
				handlers: []intake.Handler{localHandler}, now: func() time.Time { return readAt }, tokens: roleTokens{}}
			serving := merge.Repo
			if tc.servingRepo != "" {
				serving = tc.servingRepo
				executor.repositories = renamedRepositories([]string{serving},
					ghrepo.MustRenames(ghrepo.MustRename(merge.Repo, serving)))
			}
			lease, err := (roleTokens{}).Token(t.Context(), appauth.Implement, ghrepo.MustParse(serving).Owner())
			if err != nil {
				t.Fatalf("mint the expected test token: %v", err)
			}
			wantAuthorization := "Bearer " + lease.Token
			var mu sync.Mutex
			var requests []string
			executor.githubAPI = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, request *http.Request) {
				mu.Lock()
				requests = append(requests, request.URL.RequestURI())
				mu.Unlock()
				want := "/repos/" + serving + "/compare/" + recordedMerge + "..." + selected + "?per_page=1"
				if request.Method != http.MethodGet || request.URL.RequestURI() != want ||
					request.Header.Get("Authorization") != wantAuthorization {
					t.Errorf("ancestry request = %s %s as %q, want directed %s on the recorded repository's implement installation",
						request.Method, request.URL.RequestURI(), request.Header.Get("Authorization"), want)
					http.Error(w, "wrong ancestry request", http.StatusBadRequest)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				status := tc.status
				if status == 0 {
					status = http.StatusOK
				}
				w.WriteHeader(status)
				_, _ = w.Write([]byte(tc.body))
			}})
			if tc.noTokens {
				executor.tokens = nil
			}
			row := mustOutboxRow(t, "LEGION-208", record.CloseRead{Generation: 3}, readAt)
			row.ID = int64(100 + index)
			err = executor.execute(t.Context(), row)
			if (err != nil) != tc.fails || err != nil && permanentRefusal(row, err) {
				t.Fatalf("collection = %v, want retryable failure %t", err, tc.fails)
			}
			carried := localHandler.facts()
			if len(carried) != 1 {
				t.Fatalf("collection carried %d facts, want one", len(carried))
			}
			fact := carried[0].(intake.CloseChecksRead)
			if tc.fails {
				if fact.Answer != nil || fact.Failure == "" {
					t.Fatalf("failed collection carried %+v, want no answer or authority", fact)
				}
				return
			}
			mu.Lock()
			asked := slices.Clone(requests)
			mu.Unlock()
			wantRequests := 1
			if tc.exact || tc.firstEmpty {
				wantRequests = 0
			}
			if len(asked) != wantRequests {
				t.Fatalf("comparisons = %q, want %d comparisons of only the first selected basis, deduplicated in this read", asked, wantRequests)
			}
			if !slices.Equal(localBoard.askedAt, []string{mergeHead}) || fact.Answer.AtMergeHead == nil {
				t.Fatalf("independent repair supplement = %+v at %q, want the recorded primary head %s", fact.Answer, localBoard.askedAt, mergeHead)
			}
			proofs := fact.Answer.MergeAncestry
			if tc.counts && !tc.exact {
				want := []record.MergeAncestry{{Repo: merge.Repo, Base: merge.Base, RecordedMerge: recordedMerge, BasisMerge: selected}}
				if !reflect.DeepEqual(proofs, want) {
					t.Fatalf("collected proof = %+v, want %+v bound to the recorded name", proofs, want)
				}
			} else if proofs != nil {
				t.Fatalf("collection with no positive comparison holds %+v, want nil", proofs)
			}
			encoded, err := json.Marshal(fact.Answer)
			if err != nil {
				t.Fatal(err)
			}
			wait := record.CloseWaitOf(record.CloseFacts{Repo: "acme/widgets", Merge: merge, Entered: since,
				Read: &record.CheckRead{ReadAt: readAt, Answer: encoded}})
			if wait.Unread == tc.counts || len(wait.Checks) != 1 || wait.Checks[0].Check != "k1" || wait.Checks[0].State != record.CheckStateNoResult {
				t.Fatalf("serialized collection consumed as %+v, want unread %t and the missing primary-head pass, not the repair-head pass",
					wait, !tc.counts)
			}
		})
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
				if _, err := engine.StartNextChange(ctx, tx, issue, []record.Defect{defect}, workflow.ChangeInPlace(issue)); err != nil {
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
