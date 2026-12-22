package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// closeReadBoard is outboxDispatch answering the reads of an issue's close: its results (and its
// results at one commit, each commit asked kept in askedAt), its children, and its Verification
// document's approval and blocks at each version. resultsErr is what the results read answers in
// place of all that. onResults runs at the start of each results read, the read's first Dispatch
// call, after the executor captured its issue snapshot.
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
	onResults  func()
}

func (d *closeReadBoard) IssueResults(context.Context, string) (dispatch.IssueResults, error) {
	if d.onResults != nil {
		d.onResults()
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
// issue: the generation from the last issue snapshot before its first Dispatch call, the moment
// that call began, and the answer in the close's stored layout (record.CheckReadAnswer). A check
// with a subject at the merge head is read once. A Dispatch or comparison error fails the row, so
// the outbox retries it, and the fact says why the read failed. An upstream error page is cut to
// its start.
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
		now: func() time.Time { return readAt }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return readAt }}
	run := func(id int64) error {
		t.Helper()
		row := mustOutboxRow(t, "LEGION-208", record.CloseRead{Generation: 2}, time.Now())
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
	row := mustOutboxRow(t, "LEGION-208", record.CloseRead{Generation: 2}, time.Now())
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
	row = mustOutboxRow(t, "LEGION-208", record.CloseRead{Generation: 2}, time.Now())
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
				handlers: []intake.Handler{localHandler}, now: func() time.Time { return readAt }, tokens: roleTokens{}, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return readAt }}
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
			row := mustOutboxRow(t, "LEGION-208", record.CloseRead{Generation: 2}, readAt)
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

func TestCloseReadProvesOnlyTheSelectedOwnHeadOnTheRecordedDefaultBranch(t *testing.T) {
	t.Parallel()
	const ownHead = "1111111111111111111111111111111111111111"
	const otherHead = "2222222222222222222222222222222222222222"
	const defaultTip = "3333333333333333333333333333333333333333"
	const liveHead = "4444444444444444444444444444444444444444"
	rig := newTaskBranchRig(t, plannedTask{id: "t"}, plannedTask{id: "m", needs: []string{"t"}})
	issue := taskBranchIssue
	issue.Phase, issue.Status = phase.Verifying, "testing"
	putOutboxIssue(t, rig.pool, rig.records, issue)
	branch := rig.branch(t, "t")
	if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		// The standing update intentionally keeps the recorded repository and its default branch.
		tag, err := tx.Exec(ctx, `update issues set default_branch = 'trunk' where key = $1`, issue.Key)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return fmt.Errorf("expected one recorded issue for the trunk fixture, updated %d", tag.RowsAffected())
		}
		for _, pr := range []record.PullRequest{
			{Issue: issue.Key, Repo: "acme/widgets", Number: 43, State: record.PullRequestOpen, Branch: branch, Base: "main", HeadSHA: otherHead, Failing: []string{}},
			{Issue: issue.Key, Repo: "acme/widgets", Number: 44, State: record.PullRequestOpen, Branch: branch, Base: "trunk", HeadSHA: ownHead, Failing: []string{}},
		} {
			if err := rig.records.PutPullRequest(ctx, tx, pr); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for i, tc := range []struct {
		name, status string
		headMissing  bool
		pullMissing  bool
		headMoved    bool
		wantProof    bool
		otherIssue   bool
	}{
		{name: "positive", status: "ahead", wantProof: true},
		{name: "live head moved", status: "ahead", headMoved: true},
		{name: "negative", status: "diverged"},
		{name: "unknown comparison", status: "unknown"},
		{name: "unknown default", headMissing: true},
		{name: "unreadable pull request", pullMissing: true},
		{name: "Dispatch answered for another issue", status: "ahead", otherIssue: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runner := rig.runner
			resultsKey := issue.Key
			if tc.otherIssue {
				resultsKey = "LEGION-999"
			}
			board := &closeReadBoard{results: dispatch.IssueResults{Issue: resultsKey}}
			handler := &outboxFactHandler{}
			runner.dispatch, runner.handlers = board, []intake.Handler{handler}
			runner.repositories = renamedRepositories([]string{"current/widgets"},
				ghrepo.MustRenames(ghrepo.MustRename("acme/widgets", "current/widgets")))
			var mu sync.Mutex
			var requests []string
			ref := "/repos/current/widgets/git/ref/heads/trunk"
			compare := "/repos/current/widgets/compare/" + ownHead + "..." + defaultTip + "?per_page=1"
			pull := "/repos/current/widgets/pulls/44"
			liveCompare := "/repos/current/widgets/compare/" + liveHead + "..." + defaultTip + "?per_page=1"
			runner.githubAPI = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
				mu.Lock()
				requests = append(requests, req.Method+" "+req.URL.RequestURI())
				mu.Unlock()
				switch req.URL.RequestURI() {
				case ref:
					if tc.headMissing {
						http.Error(w, "missing ref", http.StatusNotFound)
						return
					}
					_, _ = w.Write([]byte(`{"object":{"sha":"` + defaultTip + `"}}`))
				case compare:
					_, _ = w.Write([]byte(`{"status":"` + tc.status + `"}`))
				case pull:
					if tc.pullMissing {
						http.Error(w, "missing pull request", http.StatusNotFound)
						return
					}
					sha := ownHead
					if tc.headMoved {
						sha = liveHead
					}
					_, _ = fmt.Fprintf(w, `{"number":44,"state":"open","head":{"sha":%q},"base":{"ref":"trunk","repo":{"full_name":"current/widgets"}}}`, sha)
				case liveCompare:
					_, _ = w.Write([]byte(`{"status":"diverged"}`))
				default:
					githubtest.Unexpected(t, w, req)
				}
			}})
			row := mustOutboxRow(t, issue.Key, record.CloseRead{Generation: issue.Generation}, time.Now())
			row.ID = int64(i + 1)
			if err := runner.execute(t.Context(), row); err != nil {
				t.Fatalf("reading task ancestry must not fail the Dispatch check read: %v", err)
			}
			wantRequests := []string{"GET " + ref, "GET " + pull}
			if !tc.headMissing && !tc.headMoved && !tc.pullMissing {
				wantRequests = append(wantRequests, "GET "+compare)
			}
			if tc.otherIssue {
				wantRequests = nil
			}
			mu.Lock()
			gotRequests := slices.Clone(requests)
			mu.Unlock()
			if !slices.Equal(gotRequests, wantRequests) {
				t.Fatalf("GitHub requests = %q, want %q", gotRequests, wantRequests)
			}
			facts := handler.facts()
			if len(facts) != 1 {
				t.Fatalf("read carried %d facts, want one", len(facts))
			}
			answer := facts[0].(intake.CloseChecksRead).Answer
			if answer == nil || answer.Results.Issue != resultsKey {
				t.Fatalf("read carried %+v, want the Dispatch answer for %s without rewriting its identity", answer, resultsKey)
			}
			var wire struct {
				Proof []struct {
					Head struct {
						Task, Repo    string
						Number        int
						Head          string
						DefaultBranch string `json:"default_branch"`
					} `json:"head"`
					Ref struct {
						Repo, Branch, Tip string
						Revision          int64
					} `json:"ref"`
				} `json:"task_head_proofs"`
			}
			encoded, err := json.Marshal(answer)
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(encoded, &wire); err != nil {
				t.Fatal(err)
			}
			if !tc.wantProof {
				if len(wire.Proof) != 0 {
					t.Fatalf("unexpected task_head_proofs for %q: %s", tc.name, encoded)
				}
				return
			}
			if len(wire.Proof) != 1 {
				t.Fatalf("proofs = %s, want one", encoded)
			}
			proof, used := wire.Proof[0].Head, wire.Proof[0].Ref
			if proof.Task != "t" || proof.Repo != "current/widgets" || proof.Number != 44 || proof.Head != ownHead || proof.DefaultBranch != "trunk" {
				t.Fatalf("proof = %+v, want task t's selected #44 at %s in current/widgets on trunk", proof, ownHead)
			}
			if used.Repo != "current/widgets" || used.Branch != "trunk" || used.Tip != defaultTip || used.Revision < 1 {
				t.Fatalf("proof's ref = %+v, want trunk of current/widgets at %s with the count of pushes read before it", used, defaultTip)
			}
		})
	}
}

func TestCloseReadDoesNotUseProofFromARewoundDefaultBranch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		rewind bool
	}{
		{name: "unchanged_default"},
		{name: "rewind_during_comparison", rewind: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newTaskBranchRig(t, plannedTask{id: "t"}, plannedTask{id: "m", needs: []string{"t"}})
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			git := fixturegit.Isolated(t, t.TempDir())
			rewindTip := rig.github.Head(t, "main")
			taskHead := rig.github.Commit(t, "main", map[string]string{"task.txt": "task work\n"}, "Include task t")
			oldTip := rig.github.Commit(t, "main", map[string]string{"later.txt": "later work\n"}, "Advance main")
			branch := rig.branch(t, "t")
			git.Run(rig.github.Dir(), "git", "update-ref", "refs/heads/"+branch, taskHead)

			// Keep the merge snapshot but no sibling cleanup. The selected pull request
			// appeared after the merge, so ancestry alone can let verifying finish.
			head := record.CloseTaskHead{Task: "t", Repo: "acme/widgets", Number: 44, Head: taskHead, DefaultBranch: "main"}
			entered := time.Now().UTC().Add(-time.Minute).Truncate(time.Microsecond)
			issue := waitingIssue(t, entered, record.StoredWait{Entered: entered,
				UnmergedTaskHeads: []record.WaitTaskHead{{CloseTaskHead: head, Since: entered}}})
			issue.Generation = taskBranchIssue.Generation
			putOutboxIssue(t, rig.pool, rig.records, issue)
			if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
				if _, err := rig.records.PutMergeSnapshot(ctx, tx, issue.Key, record.Merge{
					Number: 42, Head: rewindTip, SHA: rewindTip, Base: "main", Repo: issue.Repo, MergedAt: entered,
				}); err != nil {
					return err
				}
				task := storedTaskID(t, tx, rig.records, issue.Key, issue.Generation, "t")
				if err := rig.records.MoveTask(ctx, tx, task, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskPassed); err != nil {
					return err
				}
				return rig.records.PutPullRequest(ctx, tx, record.PullRequest{Issue: issue.Key, Repo: issue.Repo,
					Number: 44, State: record.PullRequestOpen, Branch: branch, Base: "main", HeadSHA: taskHead,
					BaseMoved: oldTip, Failing: []string{}})
			}); err != nil {
				t.Fatalf("record the merge and the open pull request: %v", err)
			}

			// Delay the comparison by commit ID, not the default-ref response. Git still
			// answers positively for these two commits after main no longer contains taskHead.
			requested, release := make(chan struct{}), make(chan struct{})
			var observed sync.Once
			compare := "/repos/acme/widgets/compare/" + taskHead + "..." + oldTip
			rig.serve(t, func(w http.ResponseWriter, req *http.Request) bool {
				if req.Method != http.MethodGet {
					githubtest.Unexpected(t, w, req)
					return true
				}
				if req.URL.Path == "/repos/acme/widgets/pulls/44" {
					_, _ = fmt.Fprintf(w, `{"number":44,"state":"open","head":{"sha":%q},"base":{"ref":"main","repo":{"full_name":"acme/widgets"}}}`, taskHead)
					return true
				}
				if req.URL.Path == compare {
					observed.Do(func() { close(requested) })
					select {
					case <-release:
					case <-req.Context().Done():
						return true
					}
				}
				return false
			})
			rig.runner.dispatch = &closeReadBoard{results: dispatch.IssueResults{Issue: issue.Key}}
			row := leasedOutboxRow(t, rig.pool, rig.records,
				mustOutboxRow(t, issue.Key, record.CloseRead{Generation: issue.Generation}, time.Now()))
			done := make(chan error, 1)
			go func() { done <- rig.runner.execute(ctx, row) }()
			select {
			case <-requested:
			case err := <-done:
				t.Fatalf("close read returned before comparing the task head to the old default tip: %v", err)
			case <-ctx.Done():
				t.Fatalf("wait for the old comparison: %v", ctx.Err())
			}

			wantPhase, wantTask, wantProofs := phase.Done, record.TaskDone, 1
			if tc.rewind {
				git.Run(rig.github.Dir(), "git", "update-ref", "refs/heads/main", rewindTip, oldTip)
				result, err := intake.ApplyFact(ctx, rig.pool, "github", "default-rewind", intake.BasePush{
					Repo: issue.Repo, Branch: "main", Before: oldTip, After: rewindTip,
				}, rig.runner.handlers...)
				if err != nil || result.Refusal != nil || result.Duplicate {
					t.Fatalf("record the default-branch rewind: result %+v, error %v", result, err)
				}
				if got := outboxRowsOfKind(t, rig.pool, issue.Key, record.OutboxKindCloseRead); got != 2 {
					t.Fatalf("close reads after the rewind = %d, want the held read and its queued replacement", got)
				}
				wantPhase, wantTask, wantProofs = phase.Verifying, record.TaskPassed, 0
			}
			if got := outboxRowsOfKind(t, rig.pool, issue.Key, record.OutboxKindTaskPullRequestsClose); got != 0 {
				t.Fatalf("fixture has %d cleanup rows, want none to hold the close independently of ancestry", got)
			}
			close(release)
			if err := testwait.Receive(t, "the old comparison's close read", done); err != nil {
				t.Fatalf("apply the close read: %v", err)
			}

			var answer record.CheckReadAnswer
			if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
				read, err := rig.records.NewestCheckRead(ctx, tx, issue.Key)
				if err != nil || read == nil || len(read.Answer) == 0 {
					return err
				}
				return json.Unmarshal(read.Answer, &answer)
			}); err != nil {
				t.Fatalf("read the stored check answer: %v", err)
			}
			after := recordOf(t, rig.pool, rig.records, issue.Key)
			task := rig.task(t, "t")
			proofs := answer.TaskHeadsOnDefault
			if after.Phase != wantPhase || (after.ClosedOnChecksAt != nil) != (wantPhase == phase.Done) ||
				task.State != wantTask || len(proofs) != wantProofs || (wantProofs == 1 && proofs[0].Head != taskHead) {
				t.Fatalf("after the old comparison: issue %s (closed on checks: %t), task %s, proofs %+v; want issue %s, task %s, %d current proofs",
					after.Phase, after.ClosedOnChecksAt != nil, task.State, proofs, wantPhase, wantTask, wantProofs)
			}
		})
	}
}

// A task pull request recorded closed and not merged counts for the close only once GitHub has
// shown its state in this read: a reopen whose webhook is late holds the issue, and a read GitHub
// refuses or does not answer fails the read, so the outbox reads again, rather than counting the
// record. A pull request GitHub shows still closed lets the issue finish.
func TestCloseReadUsesTheLiveStateOfARecordedClosedTaskPullRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		state   string
		status  int
		limited bool
		want    phase.Phase
	}{
		{name: "closed", state: "closed", want: phase.Done},
		{name: "open", state: "open", want: phase.Verifying},
		{name: "open_read_unavailable", state: "open", status: http.StatusServiceUnavailable, want: phase.Verifying},
		{name: "open_read_rate_limited", state: "open", status: http.StatusForbidden, limited: true, want: phase.Verifying},
		{name: "open_read_timed_out", state: "open", status: http.StatusGatewayTimeout, want: phase.Verifying},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newTaskBranchRig(t, plannedTask{id: "t"}, plannedTask{id: "m", needs: []string{"t"}})
			branch := rig.branch(t, "t")
			main := rig.github.Head(t, "main")
			git := fixturegit.Isolated(t, t.TempDir())
			git.Run(rig.github.Dir(), "git", "update-ref", "refs/heads/"+branch, main)
			head := rig.github.Commit(t, branch, map[string]string{"task.txt": "task work\n"}, "Task work outside main")
			readAt := time.Now().UTC().Truncate(time.Second)
			entered, closedAt, updatedAt := readAt.Add(-3*time.Minute), readAt.Add(-2*time.Minute), readAt.Add(-time.Minute)
			issue := waitingIssue(t, entered, record.StoredWait{Entered: entered})
			issue.Generation = taskBranchIssue.Generation
			putOutboxIssue(t, rig.pool, rig.records, issue)
			if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
				if _, err := rig.records.PutMergeSnapshot(ctx, tx, issue.Key, record.Merge{
					Number: 42, Head: main, SHA: main, Base: "main", Repo: issue.Repo, MergedAt: entered,
				}); err != nil {
					return err
				}
				task := storedTaskID(t, tx, rig.records, issue.Key, issue.Generation, "t")
				if err := rig.records.MoveTask(ctx, tx, task, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskPassed); err != nil {
					return err
				}
				return rig.records.PutPullRequest(ctx, tx, record.PullRequest{
					Issue: issue.Key, Repo: issue.Repo, Number: 44, State: record.PullRequestClosed,
					Branch: branch, Base: "main", HeadSHA: head, HeadUpdatedAt: closedAt, Failing: []string{},
				})
			}); err != nil {
				t.Fatalf("record the merge and the closed task pull request: %v", err)
			}
			rig.serve(t, func(w http.ResponseWriter, req *http.Request) bool {
				if req.Method != http.MethodGet || req.URL.Path != "/repos/acme/widgets/pulls/44" {
					return false
				}
				if tc.status != 0 {
					// GitHub holds #44 in tc.state, but refuses or does not answer this read.
					if tc.limited {
						w.Header().Set("X-RateLimit-Remaining", "0")
						w.Header().Set("Retry-After", "60")
					}
					http.Error(w, `{"message":"GitHub did not answer"}`, tc.status)
					return true
				}
				_, _ = fmt.Fprintf(w, `{"number":44,"state":%q,"merged":false,"updated_at":%q,"head":{"ref":%q,"sha":%q},"base":{"ref":"main","repo":{"full_name":"acme/widgets"}}}`,
					tc.state, updatedAt.Format(time.RFC3339), branch, head)
				return true
			})
			rig.runner.dispatch = &closeReadBoard{results: dispatch.IssueResults{Issue: issue.Key}}
			rig.runner.now = func() time.Time { return readAt }
			row := leasedOutboxRow(t, rig.pool, rig.records,
				mustOutboxRow(t, issue.Key, record.CloseRead{Generation: issue.Generation}, readAt))
			err := rig.runner.execute(t.Context(), row)
			if (err != nil) != (tc.status != 0) {
				t.Fatalf("close read with GitHub answering #44 with status %d: %v, want a failure the outbox retries exactly when GitHub did not answer", tc.status, err)
			}
			after := recordOf(t, rig.pool, rig.records, issue.Key)
			if after.Phase != tc.want || (after.ClosedOnChecksAt != nil) != (tc.want == phase.Done) {
				t.Fatalf("close read with task pull request #44 %s on GitHub (read status %d): issue is %s (closed on checks: %t), want %s",
					tc.state, tc.status, after.Phase, after.ClosedOnChecksAt != nil, tc.want)
			}
		})
	}
}

// A before_merge check that names branches does not ask for the read at the newest merge's final
// head: Dispatch compares it only with the heads of pull requests on those branches, and a read at
// one commit ignores them. A check that names no branch and has no subject at that head still
// asks for it, beside a check that names branches or alone.
func TestTheReadAtTheMergeHeadIsNotMadeForACheckThatNamesBranches(t *testing.T) {
	t.Parallel()
	const mergeHead = "1111111111111111111111111111111111111111"
	const partHead = "3333333333333333333333333333333333333333"
	beforeMerge := func(id string, branches []string, head string, merged bool) dispatch.CheckBlock {
		return dispatch.CheckBlock{BlockID: id, When: dispatch.CheckBeforeMerge, Branches: branches, PassStands: dispatch.PassStands{
			Answer: dispatch.PassStandsYes, Subjects: []dispatch.PassStandsSubject{{Basis: dispatch.CheckBasis{
				Kind: dispatch.CheckBasisPullRequest, Commit: head, Merged: merged}, Answer: dispatch.PassStandsYes}}}}
	}
	part := beforeMerge("part", []string{"legion/LEGION-208-p1"}, partHead, true)
	whole := beforeMerge("whole", nil, partHead, true)
	scopedPart := beforeMerge("source-part", part.Branches, partHead, true)
	scopedPart.CIRepo = "acme/infra"
	scopedPart.PassStands.Subjects[0].Basis.Repo = "acme/infra"
	openScopedPart := beforeMerge("source-part", part.Branches, partHead, false)
	openScopedPart.CIRepo = "acme/infra"
	openScopedPart.PassStands.Subjects[0].Basis.Repo = "acme/infra"
	scopedWhole := beforeMerge("source-whole", nil, partHead, true)
	scopedWhole.CIRepo = "acme/infra"
	scopedWhole.PassStands.Subjects[0].Basis.Repo = "acme/infra"
	deferred := dispatch.CheckBlock{BlockID: "whole-deferred", When: dispatch.CheckBeforeMerge,
		PassStands: dispatch.PassStands{Answer: dispatch.PassStandsNo, Reason: dispatch.PassStandsReasonNotYetDue}}
	for _, tc := range []struct {
		name   string
		checks []dispatch.CheckBlock
		want   bool
	}{
		{name: "a check that names branches, whose one subject is a part's final head", checks: []dispatch.CheckBlock{part}},
		{name: "that check while its part is open", checks: []dispatch.CheckBlock{beforeMerge("part", part.Branches, partHead, false)}},
		{name: "a check that names no branch, whose one subject is another head", checks: []dispatch.CheckBlock{whole}, want: true},
		{name: "the two checks together", checks: []dispatch.CheckBlock{part, whole}, want: true},
		{name: "a check that is not yet due", checks: []dispatch.CheckBlock{deferred}},
		{name: "a deferred check beside another check needing a diagnostic read", checks: []dispatch.CheckBlock{deferred, whole}, want: true},
		{name: "a check naming both repository and branches after its part merged", checks: []dispatch.CheckBlock{scopedPart}},
		{name: "a check naming both repository and branches while its part is open", checks: []dispatch.CheckBlock{openScopedPart}},
		{name: "a repository-scoped check with no branches", checks: []dispatch.CheckBlock{scopedWhole}},
		{name: "a scoped part beside an unscoped check needing the primary head", checks: []dispatch.CheckBlock{scopedPart, whole}, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			results := dispatch.IssueResults{Issue: "LEGION-208", VerificationArtifactID: "verification-208", Checks: tc.checks}
			if got := needsReadAtHead(results, record.CloseFacts{Merge: record.Merge{Head: mergeHead}}); got != tc.want {
				t.Fatalf("needsReadAtHead = %t, want %t", got, tc.want)
			}
			board := &closeReadBoard{
				outboxDispatch: &outboxDispatch{approval: dispatch.Approval{LatestVersion: 1}},
				results:        results,
				atHead:         dispatch.IssueResults{Issue: results.Issue},
				blocks:         map[int][]dispatch.DocumentBlock{1: nil},
			}
			runner := &outbox{dispatch: board, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
			answer, err := runner.readCloseChecks(t.Context(), record.Issue{Key: results.Issue, Repo: "acme/widgets",
				Merge: record.Merge{Head: mergeHead, Repo: "acme/widgets"}}, "close-read-test")
			if err != nil {
				t.Fatal(err)
			}
			var wantAt []string
			if tc.want {
				wantAt = []string{mergeHead}
			}
			if !slices.Equal(board.askedAt, wantAt) || (answer.AtMergeHead != nil) != tc.want {
				t.Fatalf("primary-head supplement = %v at %q, want a supplement %t at %q",
					answer.AtMergeHead, board.askedAt, tc.want, wantAt)
			}
			if !reflect.DeepEqual(answer.Results, results) {
				t.Fatalf("the close read changed its scoped subjects: got %+v, want %+v", answer.Results, results)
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
			board := &closeReadBoard{results: dispatch.IssueResults{Issue: issue.Key}, onResults: gate.enter}
			handler := &outboxFactHandler{}
			readAt := since.Add(time.Minute)
			if !tc.inFlight {
				readAt = since.Add(3 * time.Minute)
			}
			now := since.Add(2 * time.Minute)
			engine := workflow.New(records, workflow.Config{Project: issue.Project, Steps: config.DesignGateRootIssues.Steps(),
				Clock: func() time.Time { return now }}, quietLogger(), workflowtest.Core)
			runner := &outbox{log: quietLogger(), pool: pool, records: records, dispatch: board,
				handlers: []intake.Handler{handler, engine}, now: func() time.Time { return readAt }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return readAt }}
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

// A backoff row queued before a production change reads the change's current generation when
// its recovery event expedites that same row. A fresh bound assessment and all production-look
// checks passing then end the change without a pull request. A read already in flight when the
// change starts keeps its older snapshot's generation and cannot end that change, even when the
// assessment passes before Dispatch returns the same passes.
func TestACloseReadKeepsTheGenerationOfItsIssueSnapshot(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		inFlight bool
	}{
		{name: "queued_before_change"},
		{name: "in_flight_when_change_starts", inFlight: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			pool, records := isolatedOutboxPool(t), record.NewStore()
			since := time.Date(2026, 11, 25, 8, 0, 0, 0, time.UTC)
			now := since.Add(time.Minute)
			clock := func() time.Time { return now }
			issue := waitingIssue(t, since, record.StoredWait{Entered: since})
			putOutboxIssue(t, pool, records, issue)
			merge := record.Merge{Repo: issue.Repo, Number: 42, Base: "main", MergedAt: since,
				Head: "1111111111111111111111111111111111111111", SHA: "4444444444444444444444444444444444444444"}
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				_, err := records.PutMergeSnapshot(ctx, tx, issue.Key, merge)
				return err
			}); err != nil {
				t.Fatalf("store the complete merge snapshot: %v", err)
			}
			engine := workflow.New(records, workflow.Config{Project: issue.Project, Repositories: testRepositories,
				ProductionCheckRole: claim.RoleTester, Linger: time.Hour, Clock: clock}, quietLogger(), workflowtest.Core)
			board := &closeReadBoard{outboxDispatch: &outboxDispatch{},
				results: dispatch.IssueResults{Issue: issue.Key, Checks: []dispatch.CheckBlock{{
					BlockID: "c-after", When: dispatch.CheckAfterMerge,
					ComparedWith: []dispatch.CheckBasis{{Kind: dispatch.CheckBasisBranch, Repo: merge.Repo, Branch: merge.Base, MergeCommit: merge.SHA}},
					PassStands:   dispatch.PassStands{Answer: dispatch.PassStandsUnknown, Reason: dispatch.PassStandsReasonReadFailed},
				}}}}
			runner := &outbox{log: quietLogger(), pool: pool, records: records, dispatch: board,
				handlers: []intake.Handler{engine}, now: clock, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: clock}
			execute := func(row record.OutboxRow) {
				t.Helper()
				if err := runner.execute(ctx, row); err != nil {
					t.Fatalf("execute close read %d: %v", row.ID, err)
				}
				if err := runner.finish(ctx, row); err != nil {
					t.Fatalf("finish close read %d: %v", row.ID, err)
				}
			}
			waiting := func() record.OutboxRow {
				t.Helper()
				var row record.OutboxRow
				var found bool
				if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
					var err error
					row, found, err = records.OutboxWaiting(ctx, tx, issue.Key, record.OutboxKindCloseRead)
					return err
				}); err != nil || !found {
					t.Fatalf("read the waiting close read = %+v, found %t: %v", row, found, err)
				}
				var count int
				if err := pool.QueryRow(ctx, "select count(*) from outbox where issue = $1 and kind = $2",
					issue.Key, string(record.OutboxKindCloseRead)).Scan(&count); err != nil || count != 1 {
					t.Fatalf("waiting close reads = %d, %v; want only row %d", count, err, row.ID)
				}
				return row
			}
			apply := func(id string, fact intake.Fact) {
				t.Helper()
				result, err := intake.ApplyFact(ctx, pool, "test", id, fact, engine)
				if err != nil || result.Refusal != nil {
					t.Fatalf("apply %s = %+v, %v", id, result, err)
				}
			}

			// The unknown answer counts for the complete merge, opens the production check,
			// and queues its next read on the workflow's real backoff while this row is leased.
			execute(leasedOutboxRow(t, pool, records,
				mustOutboxRow(t, issue.Key, record.CloseRead{Generation: issue.Generation}, now)))
			backoff := waiting()
			payload, err := record.DecodeOutboxPayload(backoff)
			if err != nil || payload != (record.CloseRead{Generation: issue.Generation}) || !backoff.NextAt.After(now) {
				t.Fatalf("the backoff row = %+v, payload %+v, %v; want generation %d due later", backoff, payload, err, issue.Generation)
			}
			check := readProductionCheck(t, pool, records, issue.Key)
			if !check.Open() || check.Generation != issue.Generation || check.Looks != 1 ||
				check.Number != merge.Number || check.MergeSHA != merge.SHA {
				t.Fatalf("the production check = %+v, want the predecessor's first look at its recorded merge", check)
			}
			startChange := func() {
				t.Helper()
				now = now.Add(time.Second)
				apply("production-failed", intake.CheckReport{Issue: issue.Key, Look: check.Looks, OpenedAt: check.OpenedAt,
					Verdict: "fail", Summary: "The widget cache serves stale pages in production."})
				current := readIssue(t, pool, issue.Key)
				if current == nil || current.Generation != issue.Generation+1 || current.NextChange != current.Generation ||
					current.Phase != phase.Admitted {
					t.Fatalf("the production failure left %+v, want the next generation's admitted change", current)
				}
				var reasons []record.Defect
				if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
					var err error
					reasons, err = records.Defects(ctx, tx, issue.Key)
					return err
				}); err != nil {
					t.Fatal(err)
				}
				if len(reasons) != 1 || reasons[0].Kind != record.DefectKindProduction ||
					reasons[0].CarriedBy != current.Generation {
					t.Fatalf("the change's reasons = %+v, want only the carried production failure", reasons)
				}
			}
			assessRecovery := func() {
				t.Helper()
				assessment := readProductionCheck(t, pool, records, issue.Key)
				current := readIssue(t, pool, issue.Key)
				if current == nil || !assessment.Open() || !assessment.Reassesses(*current) ||
					assessment.Generation != issue.Generation+1 || !assessment.OpenedAt.After(check.OpenedAt) {
					t.Fatalf("the recovery result opened %+v for %+v, want the change's bound retained-merge assessment", assessment, current)
				}
				now = now.Add(time.Second)
				apply("production-assessed", intake.CheckReport{Issue: issue.Key, Look: assessment.Looks, OpenedAt: assessment.OpenedAt,
					Verdict: "pass", Summary: "The widget cache serves current pages again at the retained merge."})
			}
			if !tc.inFlight {
				startChange()
				if row := waiting(); row.ID != backoff.ID || !row.NextAt.Equal(backoff.NextAt) {
					t.Fatalf("starting the change replaced or expedited the backoff row: before %+v, after %+v", backoff, row)
				}
			}
			board.results.Checks[0].PassStands = dispatch.PassStands{Answer: dispatch.PassStandsYes}
			now = now.Add(time.Second)
			apply("production-recovered", intake.DispatchResultChanged{Key: issue.Key, Seq: 50, ResultID: "result-pass",
				Check: "c-after", Verdict: "pass", Commit: merge.SHA})
			row := waiting()
			if row.ID != backoff.ID || !reflect.DeepEqual(row.Payload, backoff.Payload) ||
				!row.NextAt.Equal(now) || !row.NextAt.Before(backoff.NextAt) {
				t.Fatalf("the recovery event queued %+v, want the same older-generation row %d expedited to %s", row, backoff.ID, now)
			}
			if !tc.inFlight {
				assessRecovery()
			}
			row.LeaseToken = leaseOutboxRow(t, pool, row.ID)
			if tc.inFlight {
				// Both the production failure and its recovery assessment commit during
				// IssueResults. The captured read still belongs to the preceding generation.
				board.onResults = func() {
					startChange()
					now = now.Add(time.Second)
					apply("production-recovered-during-read", intake.DispatchResultChanged{Key: issue.Key, Seq: 51, ResultID: "result-later-pass",
						Check: "c-after", Verdict: "pass", Commit: merge.SHA})
					assessRecovery()
				}
			}
			readAt := now
			execute(row)

			current := readIssue(t, pool, issue.Key)
			if current == nil {
				t.Fatal("the read lost the issue")
			}
			var wait record.StoredWait
			if err := json.Unmarshal(current.CloseWait, &wait); err != nil {
				t.Fatalf("decode the consumer's stored wait: %v", err)
			}
			if tc.inFlight {
				if current.Generation != issue.Generation+1 || current.NextChange != current.Generation ||
					current.Phase != phase.Admitted || wait.Ended != nil || wait.Unread != nil {
					t.Fatalf("the in-flight read resolved or moved the later production change: issue %+v, wait %+v", current, wait)
				}
			} else if current.Generation != issue.Generation+1 || current.NextChange != 0 ||
				current.Phase != phase.Verifying || wait.Ended == nil ||
				wait.Ended.Generation != current.Generation || wait.Ended.PullRequest != 0 {
				t.Fatalf("the current-generation all-pass read did not end the production change without a pull request: issue %+v, wait %+v", current, wait)
			}

			// Check the stored producer fact only after the real consumer's decision above.
			var read *record.CheckRead
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				read, err = records.NewestCheckRead(ctx, tx, issue.Key)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			generation := current.Generation
			if tc.inFlight {
				generation = issue.Generation
			}
			if read == nil || read.Generation != generation || !read.ReadAt.Equal(readAt) {
				t.Fatalf("the stored read = %+v, want captured generation %d and ReadAt %s", read, generation, readAt)
			}
		})
	}
}
