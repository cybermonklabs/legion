package daemon

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/projection"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// scripted is a scripted answer of the GitHub stand-in (refsGitHub.answer): the request of method
// at path is answered status with body, and every other request as the stand-in answers it.
func scripted(method, path string, status int, body string) func(*http.Request) (int, string, bool) {
	return func(r *http.Request) (int, string, bool) {
		if r.Method != method || r.URL.Path != path {
			return 0, "", false
		}
		return status, body, true
	}
}

// script makes answer the stand-in's scripted answer (refsGitHub.answer), under the lock its
// handler reads it under; nil answers every request as the stand-in does.
func (g *refsGitHub) script(answer func(*http.Request) (int, string, bool)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.answer = answer
}

// scriptedAnswers is how many requests the scripted answer answered.
func (g *refsGitHub) scriptedAnswers() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.answered
}

// queue writes one branch row of generation 2 into the outbox, due now, and answers its id.
func (r *branchRig) queue() int64 {
	r.t.Helper()
	row := mustOutboxRow(r.t, "LEGION-208", record.IssueBranch{Generation: 2}, time.Now())
	var id int64
	if err := store.TransactWith(context.Background(), r.pool, pgx.TxOptions{}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		id, err = r.runner.records.EnqueueID(ctx, tx, row)
		return err
	}); err != nil {
		r.t.Fatalf("queue the branch row: %v", err)
	}
	return id
}

// drain runs branch row id once as a lane runs it: claimed, run, and settled under its lease
// (runRow), with runner, the rig's own outbox unless a test brings another.
func (r *branchRig) drain(runner *outbox, id int64) {
	r.t.Helper()
	if err := runner.runRow(context.Background(), record.OutboxRow{ID: id, Kind: record.OutboxKindIssueBranch, Issue: "LEGION-208"}); err != nil {
		r.t.Fatalf("run branch row %d: %v", id, err)
	}
}

// branchRow is branch row id as the outbox holds it, and whether it holds it: its attempts and the
// error it last met.
func (r *branchRig) branchRow(id int64) (attempts int, lastError string, held bool) {
	r.t.Helper()
	err := r.pool.QueryRow(context.Background(), `select attempts, coalesce(last_error, '') from outbox where id = $1`, id).Scan(&attempts, &lastError)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, "", false
	}
	if err != nil {
		r.t.Fatalf("read branch row %d: %v", id, err)
	}
	return attempts, lastError, true
}

// noticesTo is the kind and the role of every notice the rows queued for LEGION-208.
func (r *branchRig) noticesTo() [][2]string {
	r.t.Helper()
	rows, err := r.pool.Query(context.Background(), `select payload->>'kind', coalesce(payload->>'role', '') from outbox where issue = $1 and kind = $2 order by id`,
		"LEGION-208", string(record.OutboxKindNotice))
	if err != nil {
		r.t.Fatalf("read the notices: %v", err)
	}
	defer rows.Close()
	var notices [][2]string
	for rows.Next() {
		var notice [2]string
		if err := rows.Scan(&notice[0], &notice[1]); err != nil {
			r.t.Fatalf("read a notice: %v", err)
		}
		notices = append(notices, notice)
	}
	return notices
}

// refusedInState is LEGION-208's branchRefused as the state route builds it (projection.Project),
// read in a snapshot of its own.
func (r *branchRig) refusedInState() *api.BranchRefusedView {
	r.t.Helper()
	var state api.State
	if err := store.TransactWith(context.Background(), r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead},
		func(ctx context.Context, tx pgx.Tx) error {
			var err error
			state, err = projection.Project(ctx, projection.Inputs{Tx: tx, Store: r.runner.records, Project: "LEGION", Now: time.Now().UTC()})
			return err
		}); err != nil {
		r.t.Fatalf("build the state: %v", err)
	}
	issue, ok := state.Issues["LEGION-208"]
	if !ok {
		r.t.Fatalf("the state holds no LEGION-208: %+v", state.Issues)
	}
	return issue.BranchRefused
}

// branchRefusal is LEGION-208's refusal as the record holds it (record.Store.BranchRefusals), read
// directly rather than through the state (projection.Project), and nil when the record holds none.
func (r *branchRig) branchRefusal() *record.BranchRefusal {
	r.t.Helper()
	var refusals []record.BranchRefusal
	if err := store.TransactWith(context.Background(), r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly},
		func(ctx context.Context, tx pgx.Tx) error {
			var err error
			refusals, err = r.runner.records.BranchRefusals(ctx, tx, "LEGION")
			return err
		}); err != nil {
		r.t.Fatalf("read the refused branches: %v", err)
	}
	for i := range refusals {
		if refusals[i].Issue == "LEGION-208" {
			return &refusals[i]
		}
	}
	return nil
}

// wantRefusedOnce fails the test unless branch row id is gone from the outbox, the issue's
// architect holds exactly one branch-refused notice, and the record names row id with write and
// kind and a reason that carries carries. It reads the refusal from the record directly
// (record.Store.BranchRefusals), so each check costs no projection of the whole state.
func (r *branchRig) wantRefusedOnce(id int64, write record.BranchWrite, kind ghbranch.RefusalKind, carries string) {
	r.t.Helper()
	if attempts, lastError, held := r.branchRow(id); held {
		r.t.Fatalf("branch row %d is still queued after %d attempts (last error %q), want it ended as refused for good", id, attempts, lastError)
	}
	if told := r.noticesTo(); len(told) != 1 || told[0] != [2]string{string(record.BranchRefusedNotice), string(claim.RoleArchitect)} {
		r.t.Fatalf("the notices queued are %v, want one %s notice to the architect", told, record.BranchRefusedNotice)
	}
	refused := r.branchRefusal()
	if refused == nil {
		r.t.Fatal("the record names no branchRefusal of LEGION-208, want the refused row")
	}
	if refused.Row != id || refused.Write != write || refused.Kind != string(kind) || refused.RefusedAt.IsZero() || !strings.Contains(refused.Reason, carries) {
		r.t.Fatalf("the record's branchRefusal = %+v, want row %d, write %s, kind %s and a reason carrying %q", refused, id, write, kind, carries)
	}
}

// A branch create GitHub refuses in a way a retry meets again ends at its first attempt: it is
// finished, not retried, the owning architect is told once with a branch-refused notice, and the
// state names the row, that it was a create, the refusal's kind and GitHub's answer. The cases are
// the create's refusals a retry meets again: a create GitHub forbids or cannot process, a
// repository with no commit, a base GitHub does not have, and a base ref that names no commit.
func TestABranchRowGitHubRefusesForGoodEndsAndTellsItsArchitect(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		refs    map[string]string
		answer  func(*http.Request) (int, string, bool)
		kind    ghbranch.RefusalKind
		carries string
	}{
		{name: "a create GitHub forbids", refs: map[string]string{"main": baseHead}, kind: ghbranch.RefusedForbidden,
			answer: scripted(http.MethodPost, "/repos/acme/widgets/git/refs", http.StatusForbidden, `{"message":"create-forbidden-31c2","status":"403"}`), carries: "create-forbidden-31c2"},
		{name: "a create GitHub cannot process", refs: map[string]string{"main": baseHead}, kind: ghbranch.RefusedUnprocessable,
			answer: scripted(http.MethodPost, "/repos/acme/widgets/git/refs", http.StatusUnprocessableEntity, `{"message":"bad-ref-90fe","status":"422"}`), carries: "bad-ref-90fe"},
		{name: "a repository with no commit", refs: map[string]string{"main": baseHead}, kind: ghbranch.RefusedConflict,
			answer: scripted(http.MethodGet, "/repos/acme/widgets/git/ref/heads/main", http.StatusConflict, `{"message":"empty-6d07","status":"409"}`), carries: "empty-6d07"},
		{name: "a base GitHub does not have", refs: map[string]string{}, kind: ghbranch.RefusedNotFound, carries: "refs/heads/main"},
		{name: "a base ref that names no commit", refs: map[string]string{"main": baseHead}, kind: ghbranch.RefusedNoCommit,
			answer: scripted(http.MethodGet, "/repos/acme/widgets/git/ref/heads/main", http.StatusOK, `{"ref":"refs/heads/main","object":{"type":"commit"}}`), carries: "GitHub named no commit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newBranchRig(t, tc.refs)
			r.github.script(tc.answer)
			id := r.queue()
			r.drain(r.runner, id)
			r.wantRefusedOnce(id, record.BranchWriteCreate, tc.kind, tc.carries)
			if creates, _ := r.github.writes(); len(creates) != 0 {
				t.Fatalf("creates %v, want none: GitHub refused the create", creates)
			}
			if met := r.github.scriptedAnswers(); tc.answer != nil && met != 1 {
				t.Fatalf("GitHub answered the refused request %d times, want once", met)
			}
		})
	}
}

// A branch row whose failure a retry may pass keeps retrying on its backoff and tells nobody: the
// row stays queued with the failure as its last error, no notice is queued, and the state names no
// refusal. The cases are GitHub's trouble (a 502, the secondary limit's 403), a token the daemon
// could not mint, and a GitHub that answered nothing at all.
func TestABranchRowARetryMayPassRetriesAndTellsNobody(t *testing.T) {
	t.Parallel()
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	for _, tc := range []struct {
		name   string
		refs   map[string]string
		answer func(*http.Request) (int, string, bool)
		rig    func(*branchRig)
		cause  string
	}{
		{name: "a 502 of the create", refs: map[string]string{"main": baseHead}, cause: "with 502",
			answer: scripted(http.MethodPost, "/repos/acme/widgets/git/refs", http.StatusBadGateway, `{"message":"Server Error"}`)},
		{name: "the secondary limit's 403 of the create", refs: map[string]string{"main": baseHead}, cause: "secondary rate limit",
			answer: scripted(http.MethodPost, "/repos/acme/widgets/git/refs", http.StatusForbidden,
				`{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}`)},
		{name: "a token the daemon could not mint", refs: map[string]string{"main": baseHead}, cause: "mint the implement App token",
			rig: func(r *branchRig) { r.runner.tokens = refusingOwnerTokens{} }},
		{name: "a GitHub that answered nothing", refs: map[string]string{"main": baseHead}, cause: "connection refused",
			rig: func(r *branchRig) { r.runner.githubAPI = closed.URL }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newBranchRig(t, tc.refs)
			r.github.script(tc.answer)
			if tc.rig != nil {
				tc.rig(r)
			}
			id := r.queue()
			r.drain(r.runner, id)
			attempts, lastError, held := r.branchRow(id)
			if !held || attempts != 1 || !strings.Contains(lastError, tc.cause) {
				t.Fatalf("branch row %d held %v with %d attempts and last error %q, want it queued again after 1 attempt naming %q",
					id, held, attempts, lastError, tc.cause)
			}
			if told := r.noticesTo(); len(told) != 0 {
				t.Fatalf("the notices queued are %v, want none: a retry may pass", told)
			}
			if refused := r.refusedInState(); refused != nil {
				t.Fatalf("the state's branchRefused = %+v, want none: a retry may pass", refused)
			}
		})
	}
}

// A branch refused for good is told to the issue's architect once for its generation, however many
// rows of that generation meet the refusal and whichever daemon runs them: a second row is finished
// refused and tells nobody, and so does a third, run by an outbox built afresh over the same
// database, as a restarted daemon's is. The state keeps naming the first row. A later row whose
// create GitHub takes clears the refusal from the state.
func TestARefusedBranchIsToldOnceAcrossRowsAndRestarts(t *testing.T) {
	t.Parallel()
	r := newBranchRig(t, map[string]string{"main": baseHead})
	r.github.script(scripted(http.MethodPost, "/repos/acme/widgets/git/refs", http.StatusForbidden, `{"message":"create-forbidden-c4d1","status":"403"}`))
	first := r.queue()
	r.drain(r.runner, first)
	r.wantRefusedOnce(first, record.BranchWriteCreate, ghbranch.RefusedForbidden, "create-forbidden-c4d1")

	second := r.queue()
	r.drain(r.runner, second)
	if _, _, held := r.branchRow(second); held {
		t.Fatalf("the second branch row %d is still queued, want it ended as refused for good", second)
	}
	r.wantRefusedOnce(first, record.BranchWriteCreate, ghbranch.RefusedForbidden, "create-forbidden-c4d1")

	restarted := &outbox{log: quietLogger(), pool: r.pool, dispatchProject: "LEGION", records: record.NewStore(), tokens: roleTokens{}, project: "legion",
		githubAPI: r.github.url, now: time.Now}
	third := r.queue()
	r.drain(restarted, third)
	if _, _, held := r.branchRow(third); held {
		t.Fatalf("the third branch row %d, run after the restart, is still queued, want it ended as refused for good", third)
	}
	r.wantRefusedOnce(first, record.BranchWriteCreate, ghbranch.RefusedForbidden, "create-forbidden-c4d1")

	r.github.script(nil)
	fourth := r.queue()
	r.drain(restarted, fourth)
	if creates, tip := r.github.writes(); len(creates) != 1 || tip != baseHead {
		t.Fatalf("creates %v, the branch at %s; want the fourth row's one create at %s", creates, tip, baseHead)
	}
	if refused := r.refusedInState(); refused != nil {
		t.Fatalf("the state's branchRefused after the branch was created = %+v, want none", refused)
	}
	if told := r.noticesTo(); len(told) != 1 {
		t.Fatalf("the notices queued are %v, want the one branch-refused notice alone", told)
	}
}
