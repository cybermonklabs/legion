package api

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	marksProject         = "ACME"
	marksOwnRepo         = "acme/widgets"
	marksLinkedRepo      = "acme/gadgets"
	marksBasisRepo       = "acme/sprockets"
	marksOtherProject    = "OTHR"
	marksOtherRepo       = "other/repo"
	marksOwnRepoCased    = "Acme/Widgets"
	marksLinkedRepoCased = "Acme/Gadgets"
	marksMovedRepo       = "acme/tools"
)

const checkStatesBackfillVersion = 20261206090025

const (
	marksVerification = ":::check{#k1 surface=\"cli\" run=\"go test ./...\"}\n" +
		"The server records a result against a check.\n" +
		":::\n\n" +
		":::check{#k2 surface=\"cli\" run=\"go test ./...\"}\n" +
		"The server answers a read of the results.\n" +
		":::\n"
	marksVerificationReworded = ":::check{#k1 surface=\"cli\" run=\"go test ./...\"}\n" +
		"The server records a result against a check, named by its block id.\n" +
		":::\n\n" +
		":::check{#k2 surface=\"cli\" run=\"go test ./...\"}\n" +
		"The server answers a read of the results.\n" +
		":::\n"
	marksVerificationWithoutK2 = ":::check{#k1 surface=\"cli\" run=\"go test ./...\"}\n" +
		"The server records a result against a check.\n" +
		":::\n"
)

type marksRig struct {
	handler  http.Handler
	database *store.Store
	document string
	result   string
	settler  *checkStatesSettler
}

func newMarksRig(t *testing.T, issues int) *marksRig {
	t.Helper()
	handler, database, _ := newTestServer(t, testServerOptions{})
	r := &marksRig{handler: handler, database: database}
	r.project(t, marksProject, marksOwnRepo)
	for n := 1; n <= issues; n++ {
		r.fileIssue(t, marksProject, n)
	}
	return r
}

func (r *marksRig) project(t *testing.T, key, repo string) {
	t.Helper()
	if response := dispatchRequest(t, r.handler, http.MethodPost, "/api/v1/projects",
		map[string]string{"key": key, "name": key + " project"}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project %s: status=%d body=%s", key, response.Code, response.Body.String())
	}
	setDefaultRepository(t, r.handler, key, repo)
}

func (r *marksRig) fileIssue(t *testing.T, project string, n int) {
	t.Helper()
	response := dispatchRequest(t, r.handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": project, "title": fmt.Sprintf("Issue %d of %s", n, project),
		"spec": fmt.Sprintf("The spec of issue %d of %s.\n", n, project), "force": true,
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("file issue %d of %s: status=%d body=%s", n, project, response.Code, response.Body.String())
	}
	if key, want := decodeBody[model.Issue](t, response).Key, fmt.Sprintf("%s-%d", project, n); key != want {
		t.Fatalf("filed %s, want %s", key, want)
	}
}

func (r *marksRig) otherProject(t *testing.T) {
	t.Helper()
	r.project(t, marksOtherProject, marksOtherRepo)
	r.fileIssue(t, marksOtherProject, 1)
}

func (r *marksRig) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := r.database.Pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func (r *marksRig) head(t *testing.T, repo string, number int, sha, state, issue string) {
	t.Helper()
	r.exec(t, `insert into pull_request_heads (repo, number, head_sha, state, issue_key, event_at)
		values ($1, $2, $3, $4, nullif($5, ''), now())`, repo, number, sha, state, issue)
}

func (r *marksRig) link(t *testing.T, issue, url string) {
	t.Helper()
	r.exec(t, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`, issue, url)
}

func (r *marksRig) formerHead(t *testing.T, repo string, number int, sha string) {
	t.Helper()
	r.exec(t, `insert into pull_request_former_heads (repo, number, head_sha, event_at) values ($1, $2, $3, now())`,
		repo, number, sha)
}

func (r *marksRig) formerHeads(t *testing.T) []string {
	t.Helper()
	rows, err := r.database.Pool.Query(context.Background(),
		`select repo || '#' || number || '@' || head_sha from pull_request_former_heads order by 1`)
	if err != nil {
		t.Fatalf("read the former heads: %v", err)
	}
	defer rows.Close()
	var heads []string
	for rows.Next() {
		var head string
		if err := rows.Scan(&head); err != nil {
			t.Fatalf("read a former head: %v", err)
		}
		heads = append(heads, head)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the former heads: %v", err)
	}
	return heads
}

func (r *marksRig) uploadVerification(t *testing.T, text string) {
	t.Helper()
	r.document = uploadDocument(t, r.handler, "/api/v1/issues/ACME-1", "verification.md", text).Artifact.ID
}

func (r *marksRig) checkBlocks(t *testing.T, document string) int {
	t.Helper()
	var count int
	if err := r.database.Pool.QueryRow(context.Background(),
		`select count(*) from document_blocks where artifact_id = $1::uuid and type = 'check'`, document).Scan(&count); err != nil {
		t.Fatalf("count the check blocks of %s: %v", document, err)
	}
	return count
}

func (r *marksRig) verificationWithChild(t *testing.T) {
	t.Helper()
	r.uploadVerification(t, marksVerification)
	r.exec(t, `update issues set parent_key = 'ACME-1' where key = 'ACME-2'`)
}

func (r *marksRig) recordChildFail(t *testing.T) {
	t.Helper()
	recorded := recordResultAsSession(t, r.handler, "ACME-2", "ses-worker",
		resultBody("k1", "fail", headCommit, map[string]any{"failed": 1}))
	if recorded.CheckIssueKey != "ACME-1" {
		t.Fatalf("ACME-2's result stands against %s's check, want ACME-1's", recorded.CheckIssueKey)
	}
	r.result = recorded.ID
}

func (r *marksRig) storedPass(t *testing.T, issue, repo string) {
	t.Helper()
	document := uploadDocument(t, r.handler, "/api/v1/issues/"+issue, "verification.md", marksVerification).Artifact.ID
	awaitSettledDocuments(t, r.database)
	var result string
	if err := r.database.Pool.QueryRow(context.Background(), `
		insert into check_results (
			issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256,
			role, commit_sha, verdict, actor, commit_repo)
		select $1, $1, b.artifact_id, b.block_id, b.changed_version, b.text_sha256,
			'tester', $2, 'pass', '{"kind":"user","id":"alice"}', nullif($3, '')
		from document_blocks b where b.artifact_id = $4::uuid and b.block_id = 'k1'
		returning id::text`, issue, headCommit, repo, document).Scan(&result); err != nil {
		t.Fatalf("store the pass of %s's k1 at %s@%s: %v", issue, repo, headCommit, err)
	}
}

func lastMark(t *testing.T, database *store.Store) int64 {
	t.Helper()
	var id int64
	if err := database.Pool.QueryRow(context.Background(), `select coalesce(max(id), 0) from check_states_owed`).Scan(&id); err != nil {
		t.Fatalf("read the newest mark: %v", err)
	}
	return id
}

func marksAfter(t *testing.T, database *store.Store, id int64) map[string]int {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(),
		`select issue_key, count(*) from check_states_owed where id > $1 group by issue_key`, id)
	if err != nil {
		t.Fatalf("read the marks above %d: %v", id, err)
	}
	defer rows.Close()
	marks := map[string]int{}
	for rows.Next() {
		var issue string
		var count int
		if err := rows.Scan(&issue, &count); err != nil {
			t.Fatalf("read a mark: %v", err)
		}
		marks[issue] = count
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the marks above %d: %v", id, err)
	}
	return marks
}

func requireMarks(t *testing.T, marks map[string]int, marked, unmarked []string) {
	t.Helper()
	for _, issue := range marked {
		if marks[issue] == 0 {
			t.Errorf("%s holds no new mark; the write's marks are %v", issue, marks)
		}
	}
	for _, issue := range unmarked {
		if marks[issue] != 0 {
			t.Errorf("%s holds %d new marks, want none; the write's marks are %v", issue, marks[issue], marks)
		}
	}
}

type markRow struct {
	name             string
	issues           int
	seed             func(t *testing.T, r *marksRig)
	write            func(t *testing.T, r *marksRig)
	marked, unmarked []string
}

var ciOnlyColumns = []struct{ column, value string }{
	{"ci_read_sha", `'` + headCommit + `'`},
	{"ci_record_expires_at", `now() + interval '1 hour'`},
	{"ci_gave_up_sha", `'` + headCommit + `'`},
	{"ci_read_whole_sha", `'` + headCommit + `'`},
	{"closed_at", `now()`},
	{"opened_at", `now()`},
	{"head_before_sha", `'` + newHeadCommit + `'`},
}

func markRows() []markRow {
	rows := []markRow{
		{
			name: "a result of a check recorded marks the check's issue", issues: 2,
			seed:   func(t *testing.T, r *marksRig) { r.verificationWithChild(t) },
			write:  func(t *testing.T, r *marksRig) { r.recordChildFail(t) },
			marked: []string{"ACME-1"}, unmarked: []string{"ACME-2"},
		},
		{
			name: "a retraction of a result marks the retracted result's issue", issues: 2,
			seed: func(t *testing.T, r *marksRig) {
				r.verificationWithChild(t)
				r.recordChildFail(t)
			},
			write: func(t *testing.T, r *marksRig) {
				if response := retractAsSession(t, r.handler, r.result, "ses-worker", "The run was against the wrong commit."); response.Code != http.StatusCreated {
					t.Fatalf("retract %s: status=%d body=%s", r.result, response.Code, response.Body.String())
				}
			},
			marked: []string{"ACME-1"}, unmarked: []string{"ACME-2"},
		},
		{
			name: "a check block of a Verification document inserted marks the document's issue", issues: 2,
			write: func(t *testing.T, r *marksRig) {
				r.uploadVerification(t, marksVerification)
				awaitSettledDocuments(t, r.database)
				if blocks := r.checkBlocks(t, r.document); blocks != 2 {
					t.Fatalf("the block index holds %d check blocks of the Verification document, want 2", blocks)
				}
			},
			marked: []string{"ACME-1"}, unmarked: []string{"ACME-2"},
		},
		{
			name: "a check block of a Verification document whose words change marks the document's issue", issues: 1,
			seed:   func(t *testing.T, r *marksRig) { r.uploadVerification(t, marksVerification) },
			write:  func(t *testing.T, r *marksRig) { r.uploadVerification(t, marksVerificationReworded) },
			marked: []string{"ACME-1"},
		},
		{
			name: "a check block of a Verification document whose changed_version moves marks the document's issue", issues: 1,
			seed: func(t *testing.T, r *marksRig) { r.uploadVerification(t, marksVerification) },
			write: func(t *testing.T, r *marksRig) {
				r.exec(t, `update document_blocks set changed_version = changed_version + 1
					where artifact_id = $1::uuid and block_id = 'k1'`, r.document)
			},
			marked: []string{"ACME-1"},
		},
		{
			name: "a check block of a Verification document deleted marks the document's issue", issues: 1,
			seed: func(t *testing.T, r *marksRig) { r.uploadVerification(t, marksVerification) },
			write: func(t *testing.T, r *marksRig) {
				r.uploadVerification(t, marksVerificationWithoutK2)
				awaitSettledDocuments(t, r.database)
				if blocks := r.checkBlocks(t, r.document); blocks != 1 {
					t.Fatalf("the block index holds %d check blocks of the Verification document, want k1 alone", blocks)
				}
			},
			marked: []string{"ACME-1"},
		},
		{
			name: "a check block of a document that is no Verification document marks none", issues: 1,
			seed: func(t *testing.T, r *marksRig) { r.uploadVerification(t, marksVerification) },
			write: func(t *testing.T, r *marksRig) {
				notes := uploadDocument(t, r.handler, "/api/v1/issues/ACME-1", "notes.md",
					":::check{#n1 surface=\"cli\" run=\"go test ./...\"}\nA check in a document of notes.\n:::\n").Artifact.ID
				awaitSettledDocuments(t, r.database)
				if blocks := r.checkBlocks(t, notes); blocks != 1 {
					t.Fatalf("the block index holds %d check blocks of notes.md, want 1: the row would write nothing", blocks)
				}
			},
			unmarked: []string{"ACME-1"},
		},
		{
			name: "a pull_request_heads row inserted marks its issue", issues: 2,
			write: func(t *testing.T, r *marksRig) {
				r.head(t, marksOwnRepo, 70, headCommit, "open", "ACME-1")
			},
			marked: []string{"ACME-1"}, unmarked: []string{"ACME-2"},
		},
		{
			name: "a pull_request_heads row's head_sha updated marks its issue", issues: 1,
			seed: func(t *testing.T, r *marksRig) { r.head(t, marksOwnRepo, 70, headCommit, "open", "ACME-1") },
			write: func(t *testing.T, r *marksRig) {
				r.exec(t, `update pull_request_heads set head_sha = $1 where number = 70`, newHeadCommit)
			},
			marked: []string{"ACME-1"},
		},
		{
			name: "a pull_request_heads row closed marks its issue", issues: 1,
			seed: func(t *testing.T, r *marksRig) { r.head(t, marksOwnRepo, 70, headCommit, "open", "ACME-1") },
			write: func(t *testing.T, r *marksRig) {
				r.exec(t, `update pull_request_heads set state = 'closed' where number = 70`)
			},
			marked: []string{"ACME-1"},
		},
		{
			name: "a pull_request_heads row merged marks its issue", issues: 1,
			seed: func(t *testing.T, r *marksRig) { r.head(t, marksOwnRepo, 70, headCommit, "open", "ACME-1") },
			write: func(t *testing.T, r *marksRig) {
				r.exec(t, `update pull_request_heads set state = 'merged' where number = 70`)
			},
			marked: []string{"ACME-1"},
		},
		{
			name: "a pull_request_heads row given to another issue marks both issues", issues: 2,
			seed: func(t *testing.T, r *marksRig) { r.head(t, marksOwnRepo, 70, headCommit, "open", "ACME-1") },
			write: func(t *testing.T, r *marksRig) {
				r.exec(t, `update pull_request_heads set issue_key = 'ACME-2' where number = 70`)
			},
			marked: []string{"ACME-1", "ACME-2"},
		},
		{
			name: "a pull_request_heads row's repo updated marks its issue", issues: 1,
			seed: func(t *testing.T, r *marksRig) { r.head(t, marksOwnRepo, 70, headCommit, "open", "ACME-1") },
			write: func(t *testing.T, r *marksRig) {
				r.exec(t, `update pull_request_heads set repo = $1 where number = 70`, marksMovedRepo)
			},
			marked: []string{"ACME-1"},
		},
		{
			name: "a pull_request_heads row deleted marks its issue", issues: 1,
			seed: func(t *testing.T, r *marksRig) { r.head(t, marksOwnRepo, 70, headCommit, "open", "ACME-1") },
			write: func(t *testing.T, r *marksRig) {
				r.exec(t, `delete from pull_request_heads where number = 70`)
			},
			marked: []string{"ACME-1"},
		},
		{
			name: "an open row inserted under another letter case marks the displaced row's issue " +
				"and leaves another repository's pull request of that number alone", issues: 3,
			seed: func(t *testing.T, r *marksRig) {
				r.otherProject(t)
				r.head(t, marksOwnRepo, 70, headCommit, "open", "ACME-1")
				r.head(t, marksOtherRepo, 70, headCommit, "open", "OTHR-1")
			},
			write: func(t *testing.T, r *marksRig) {
				r.head(t, marksOwnRepoCased, 70, newHeadCommit, "open", "ACME-2")
			},
			marked: []string{"ACME-1", "ACME-2"}, unmarked: []string{"ACME-3", "OTHR-1"},
		},
		{
			name: "a closed row inserted under another letter case marks the displaced open row's issue " +
				"and the issue that links the pull request alone", issues: 2,
			seed: func(t *testing.T, r *marksRig) {
				r.head(t, marksLinkedRepoCased, 71, headCommit, "open", "ACME-1")
				r.link(t, "ACME-2", "https://github.com/"+marksLinkedRepoCased+"/pull/71")
			},
			write: func(t *testing.T, r *marksRig) {
				r.head(t, marksLinkedRepo, 71, headCommit, "closed", "")
			},
			marked: []string{"ACME-1", "ACME-2"},
		},
		{
			name: "a head move of a pull request ACME-2 holds by a link alone marks ACME-2, and not an issue " +
				"that links it from the pull request's own repository", issues: 3,
			seed: func(t *testing.T, r *marksRig) {
				r.head(t, marksLinkedRepo, 71, headCommit, "open", "")
				r.link(t, "ACME-2", "https://github.com/"+marksLinkedRepo+"/pull/71")
				r.exec(t, `update issues set repo = $1 where key = 'ACME-3'`, marksLinkedRepo)
				r.link(t, "ACME-3", "https://github.com/Acme/Gadgets/pull/71")
			},
			write: func(t *testing.T, r *marksRig) {
				r.exec(t, `update pull_request_heads set head_sha = $1 where number = 71`, newHeadCommit)
			},
			marked: []string{"ACME-2"}, unmarked: []string{"ACME-1", "ACME-3"},
		},
		{
			name: "a close at the same head of a pull request ACME-2 holds by a link alone marks ACME-2", issues: 2,
			seed: func(t *testing.T, r *marksRig) {
				r.head(t, marksLinkedRepo, 71, headCommit, "open", "")
				r.link(t, "ACME-2", "https://github.com/"+marksLinkedRepo+"/pull/71")
			},
			write: func(t *testing.T, r *marksRig) {
				r.exec(t, `update pull_request_heads set state = 'closed' where number = 71`)
			},
			marked: []string{"ACME-2"}, unmarked: []string{"ACME-1"},
		},
		{
			name: "a merge of a pull request ACME-2 holds by a link alone marks ACME-2", issues: 2,
			seed: func(t *testing.T, r *marksRig) {
				r.head(t, marksLinkedRepo, 71, headCommit, "open", "")
				r.link(t, "ACME-2", "https://github.com/"+marksLinkedRepo+"/pull/71")
			},
			write: func(t *testing.T, r *marksRig) {
				r.exec(t, `update pull_request_heads set state = 'merged' where number = 71`)
			},
			marked: []string{"ACME-2"}, unmarked: []string{"ACME-1"},
		},
		{
			name: "a deletion of a pull request ACME-2 holds by a link alone marks ACME-2", issues: 2,
			seed: func(t *testing.T, r *marksRig) {
				r.head(t, marksLinkedRepo, 71, headCommit, "open", "")
				r.link(t, "ACME-2", "https://github.com/"+marksLinkedRepo+"/pull/71")
			},
			write: func(t *testing.T, r *marksRig) {
				r.exec(t, `delete from pull_request_heads where number = 71`)
			},
			marked: []string{"ACME-2"}, unmarked: []string{"ACME-1"},
		},
		{
			name: "a first insert, as merged, of a pull request ACME-2 links at the head of another pull request " +
				"it links (a placement basis) marks ACME-2", issues: 2,
			seed: func(t *testing.T, r *marksRig) {
				r.head(t, marksLinkedRepo, 71, headCommit, "open", "")
				r.link(t, "ACME-2", "https://github.com/"+marksLinkedRepo+"/pull/71")
				r.link(t, "ACME-2", "https://github.com/"+marksBasisRepo+"/pull/72")
				r.storedPass(t, "ACME-2", marksBasisRepo)
			},
			write: func(t *testing.T, r *marksRig) {
				r.head(t, marksBasisRepo, 72, headCommit, "merged", "")
			},
			marked: []string{"ACME-2"}, unmarked: []string{"ACME-1"},
		},
		{
			name: "a head move of a pull request that ACME-2 links in another letter case marks ACME-2", issues: 2,
			seed: func(t *testing.T, r *marksRig) {
				r.head(t, marksLinkedRepo, 71, headCommit, "open", "")
				r.link(t, "ACME-2", "https://github.com/"+marksLinkedRepoCased+"/pull/71")
			},
			write: func(t *testing.T, r *marksRig) {
				r.exec(t, `update pull_request_heads set head_sha = $1 where number = 71`, newHeadCommit)
			},
			marked: []string{"ACME-2"}, unmarked: []string{"ACME-1"},
		},
		{
			name: "with repo_projects dropped, an attributed and a linked head move each mark their issue", issues: 2,
			seed: func(t *testing.T, r *marksRig) {
				r.head(t, marksOwnRepo, 70, headCommit, "open", "ACME-1")
				r.head(t, marksLinkedRepo, 71, headCommit, "open", "")
				r.link(t, "ACME-2", "https://github.com/"+marksLinkedRepo+"/pull/71")
				r.exec(t, `drop table repo_projects`)
			},
			write: func(t *testing.T, r *marksRig) {
				r.exec(t, `update pull_request_heads set head_sha = $1`, newHeadCommit)
			},
			marked: []string{"ACME-1", "ACME-2"},
		},
		{
			name: "with repo_projects dropped, check_states_owe_pull_request marks the issues holding the open pull request", issues: 2,
			seed: func(t *testing.T, r *marksRig) {
				r.head(t, marksLinkedRepo, 71, headCommit, "open", "ACME-1")
				r.link(t, "ACME-2", "https://github.com/"+marksLinkedRepo+"/pull/71")
				r.exec(t, `drop table repo_projects`)
			},
			write: func(t *testing.T, r *marksRig) {
				r.exec(t, `select check_states_owe_pull_request($1, 71)`, marksLinkedRepo)
			},
			marked: []string{"ACME-1", "ACME-2"},
		},
		{
			name: "check_states_owe_pull_request of an open pull request marks its issue and the issue linking it, " +
				"and leaves another repository's pull request of that number alone", issues: 3,
			seed: func(t *testing.T, r *marksRig) {
				r.otherProject(t)
				r.head(t, marksOwnRepo, 70, headCommit, "open", "ACME-1")
				r.exec(t, `update issues set repo = $1 where key = 'ACME-2'`, marksLinkedRepo)
				r.link(t, "ACME-2", "https://github.com/"+marksOwnRepo+"/pull/70")
				r.head(t, marksOtherRepo, 70, headCommit, "open", "OTHR-1")
			},
			write: func(t *testing.T, r *marksRig) {
				r.exec(t, `select check_states_owe_pull_request('Acme/Widgets', 70)`)
			},
			marked: []string{"ACME-1", "ACME-2"}, unmarked: []string{"ACME-3", "OTHR-1"},
		},
		{
			name: "an issue_external_links row naming a pull request inserted marks its issue", issues: 2,
			write: func(t *testing.T, r *marksRig) {
				r.link(t, "ACME-1", "https://github.com/"+marksLinkedRepo+"/pull/71")
			},
			marked: []string{"ACME-1"}, unmarked: []string{"ACME-2"},
		},
		{
			name: "an issue_external_links row's URL updated marks its issue", issues: 1,
			seed: func(t *testing.T, r *marksRig) {
				r.link(t, "ACME-1", "https://github.com/"+marksLinkedRepo+"/pull/71")
			},
			write: func(t *testing.T, r *marksRig) {
				r.exec(t, `update issue_external_links set url = $1 where issue_key = 'ACME-1'`,
					"https://github.com/"+marksLinkedRepo+"/pull/72")
			},
			marked: []string{"ACME-1"},
		},
		{
			name: "an issue_external_links row naming a pull request deleted marks its issue", issues: 1,
			seed: func(t *testing.T, r *marksRig) {
				r.link(t, "ACME-1", "https://github.com/"+marksLinkedRepo+"/pull/71")
			},
			write: func(t *testing.T, r *marksRig) {
				r.exec(t, `delete from issue_external_links where issue_key = 'ACME-1'`)
			},
			marked: []string{"ACME-1"},
		},
		{
			name: "an issue_external_links row naming no pull request inserted marks none", issues: 1,
			write: func(t *testing.T, r *marksRig) {
				r.link(t, "ACME-1", "https://github.com/"+marksLinkedRepo+"/issues/5")
			},
			unmarked: []string{"ACME-1"},
		},
		{
			name: "an update of issues.repo marks the issue and each issue below it holding an open head or a " +
				"link to a pull request", issues: 5,
			seed: func(t *testing.T, r *marksRig) {
				r.exec(t, `update issues set parent_key = 'ACME-1' where key in ('ACME-2', 'ACME-4')`)
				r.exec(t, `update issues set parent_key = 'ACME-2' where key = 'ACME-3'`)
				r.head(t, marksOwnRepo, 69, headCommit, "open", "ACME-1")
				r.head(t, marksOwnRepo, 70, headCommit, "open", "ACME-2")
				r.link(t, "ACME-3", "https://github.com/"+marksLinkedRepo+"/pull/71")
				r.head(t, marksOwnRepo, 72, headCommit, "open", "ACME-5")
				r.otherProject(t)
				r.exec(t, `update issues set parent_key = 'ACME-1' where key = 'OTHR-1'`)
				r.head(t, marksOtherRepo, 70, headCommit, "open", "OTHR-1")
			},
			write: func(t *testing.T, r *marksRig) {
				r.exec(t, `update issues set repo = $1 where key = 'ACME-1'`, marksLinkedRepo)
			},
			marked: []string{"ACME-1", "ACME-2", "ACME-3"}, unmarked: []string{"ACME-4", "ACME-5", "OTHR-1"},
		},
		{
			name: "an update of issues.parent_key marks the issue and each issue below it holding an open head or " +
				"a link to a pull request", issues: 4,
			seed: func(t *testing.T, r *marksRig) {
				r.exec(t, `update issues set repo = $1 where key = 'ACME-1'`, marksLinkedRepo)
				r.exec(t, `update issues set parent_key = 'ACME-2' where key in ('ACME-3', 'ACME-4')`)
				r.head(t, marksLinkedRepo, 69, headCommit, "open", "ACME-1")
				r.head(t, marksOwnRepo, 70, headCommit, "open", "ACME-2")
				r.link(t, "ACME-3", "https://github.com/"+marksLinkedRepo+"/pull/71")
			},
			write: func(t *testing.T, r *marksRig) {
				r.exec(t, `update issues set parent_key = 'ACME-1' where key = 'ACME-2'`)
			},
			marked: []string{"ACME-2", "ACME-3"}, unmarked: []string{"ACME-1", "ACME-4"},
		},
		{
			name: "an update of issues.project_key marks the issue and descendants holding an open head or a link", issues: 5,
			seed: func(t *testing.T, r *marksRig) {
				r.otherProject(t)
				r.head(t, marksOwnRepo, 70, headCommit, "open", "ACME-1")
				r.head(t, marksOwnRepo, 71, headCommit, "open", "ACME-2")
				r.exec(t, `update issues set parent_key = 'ACME-2' where key in ('ACME-3', 'ACME-4', 'ACME-5')`)
				r.head(t, marksOwnRepo, 72, headCommit, "open", "ACME-4")
				r.link(t, "ACME-3", "https://github.com/"+marksLinkedRepo+"/pull/73")
				r.exec(t, `alter table issues disable trigger issues_key_has_project_prefix`)
			},
			write: func(t *testing.T, r *marksRig) {
				r.exec(t, `update issues set project_key = $1 where key = 'ACME-2'`, marksOtherProject)
			},
			marked: []string{"ACME-2", "ACME-3", "ACME-4"}, unmarked: []string{"ACME-1", "ACME-5", "OTHR-1"},
		},
		{
			name: "an update of projects.default_repo marks each issue of the project holding an open head or a " +
				"link to a pull request", issues: 3,
			seed: func(t *testing.T, r *marksRig) {
				r.otherProject(t)
				r.head(t, marksOwnRepo, 70, headCommit, "open", "ACME-1")
				r.link(t, "ACME-2", "https://github.com/"+marksLinkedRepo+"/pull/71")
				r.head(t, marksOtherRepo, 72, headCommit, "open", "OTHR-1")
				r.storedPass(t, "ACME-1", "")
			},
			write: func(t *testing.T, r *marksRig) {
				setDefaultRepository(t, r.handler, marksProject, marksMovedRepo)
			},
			marked: []string{"ACME-1", "ACME-2"}, unmarked: []string{"ACME-3", "OTHR-1"},
		},
		{
			name: "a pull_request_former_heads row inserted marks the issue of its pull request and the issue linking it", issues: 3,
			seed: func(t *testing.T, r *marksRig) {
				r.head(t, marksOwnRepo, 70, newHeadCommit, "open", "ACME-1")
				r.exec(t, `update issues set repo = $1 where key = 'ACME-2'`, marksLinkedRepo)
				r.link(t, "ACME-2", "https://github.com/"+marksOwnRepo+"/pull/70")
			},
			write: func(t *testing.T, r *marksRig) {
				r.formerHead(t, marksOwnRepo, 70, headCommit)
			},
			marked: []string{"ACME-1", "ACME-2"}, unmarked: []string{"ACME-3"},
		},
		{
			name: "a pull_request_former_heads row deleted while its pull request is open, as a reopen prunes it, " +
				"marks the issue of its pull request and the issue linking it", issues: 2,
			seed: func(t *testing.T, r *marksRig) {
				r.head(t, marksOwnRepo, 70, newHeadCommit, "open", "ACME-1")
				r.exec(t, `update issues set repo = $1 where key = 'ACME-2'`, marksLinkedRepo)
				r.link(t, "ACME-2", "https://github.com/"+marksOwnRepo+"/pull/70")
				r.formerHead(t, marksOwnRepo, 70, headCommit)
			},
			write: func(t *testing.T, r *marksRig) {
				r.exec(t, `delete from pull_request_former_heads where number = 70`)
			},
			marked: []string{"ACME-1", "ACME-2"},
		},
		{
			name: "a pull_request_former_heads row of a pull request that is not open marks none", issues: 1,
			seed: func(t *testing.T, r *marksRig) {
				r.head(t, marksOwnRepo, 70, newHeadCommit, "closed", "ACME-1")
			},
			write: func(t *testing.T, r *marksRig) {
				r.formerHead(t, marksOwnRepo, 70, headCommit)
			},
			unmarked: []string{"ACME-1"},
		},
		{
			name: "a move of a pull request's row to another repository carries its former heads to the new key and marks its issue", issues: 1,
			seed: func(t *testing.T, r *marksRig) {
				r.head(t, marksOwnRepo, 70, newHeadCommit, "open", "ACME-1")
				r.formerHead(t, marksOwnRepo, 70, headCommit)
			},
			write: func(t *testing.T, r *marksRig) {
				r.exec(t, `update pull_request_heads set repo = $1 where repo = $2 and number = 70`, marksMovedRepo, marksOwnRepo)
				if heads, want := r.formerHeads(t), marksMovedRepo+"#70@"+headCommit; len(heads) != 1 || heads[0] != want {
					t.Fatalf("after the move the former heads are %v, want [%s]", heads, want)
				}
			},
			marked: []string{"ACME-1"},
		},
		{
			name: "a close of a pull request deletes its former heads under every spelling and marks its issue", issues: 1,
			seed: func(t *testing.T, r *marksRig) {
				r.head(t, marksOwnRepoCased, 70, newHeadCommit, "open", "ACME-1")
				r.head(t, marksOwnRepo, 70, newHeadCommit, "open", "")
				r.formerHead(t, marksOwnRepoCased, 70, headCommit)
				r.formerHead(t, marksOwnRepo, 70, mergeCommit)
			},
			write: func(t *testing.T, r *marksRig) {
				r.exec(t, `update pull_request_heads set state = 'closed' where repo = $1 and number = 70`, marksOwnRepoCased)
				if heads := r.formerHeads(t); len(heads) != 0 {
					t.Fatalf("after the close the former heads are %v, want none", heads)
				}
			},
			marked: []string{"ACME-1"},
		},
		{
			name: "a delete of a pull request's row takes its former heads with it and marks its issue", issues: 1,
			seed: func(t *testing.T, r *marksRig) {
				r.head(t, marksOwnRepo, 70, newHeadCommit, "open", "ACME-1")
				r.formerHead(t, marksOwnRepo, 70, headCommit)
			},
			write: func(t *testing.T, r *marksRig) {
				r.exec(t, `delete from pull_request_heads where number = 70`)
				if heads := r.formerHeads(t); len(heads) != 0 {
					t.Fatalf("after the delete the former heads are %v, want none", heads)
				}
			},
			marked: []string{"ACME-1"},
		},
		{
			name: "a head moved to another repository and closed in one write marks holders of both repositories", issues: 3,
			seed: func(t *testing.T, r *marksRig) {
				r.head(t, marksLinkedRepo, 71, headCommit, "open", "ACME-1")
				r.link(t, "ACME-2", "https://github.com/"+marksLinkedRepo+"/pull/71")
				r.link(t, "ACME-3", "https://github.com/"+marksBasisRepo+"/pull/71")
			},
			write: func(t *testing.T, r *marksRig) {
				r.exec(t, `update pull_request_heads set repo = $1, state = 'closed' where number = 71`, marksBasisRepo)
			},
			marked: []string{"ACME-1", "ACME-2", "ACME-3"},
		},
		{
			name: "check_states_owe_pull_request after the linked pull request was deleted marks none", issues: 2,
			seed: func(t *testing.T, r *marksRig) {
				r.head(t, marksLinkedRepo, 71, headCommit, "open", "ACME-1")
				r.link(t, "ACME-2", "https://github.com/"+marksLinkedRepo+"/pull/71")
				r.exec(t, `delete from pull_request_heads where number = 71`)
			},
			write: func(t *testing.T, r *marksRig) {
				r.exec(t, `select check_states_owe_pull_request($1, 71)`, marksLinkedRepo)
			},
			unmarked: []string{"ACME-1", "ACME-2"},
		},
	}
	for _, update := range ciOnlyColumns {
		rows = append(rows, markRow{
			name: "an update of pull_request_heads." + update.column + " alone marks none", issues: 2,
			seed: func(t *testing.T, r *marksRig) {
				r.head(t, marksOwnRepo, 70, headCommit, "open", "ACME-1")
				r.head(t, marksLinkedRepo, 71, headCommit, "open", "")
				r.link(t, "ACME-2", "https://github.com/"+marksLinkedRepo+"/pull/71")
			},
			write: func(t *testing.T, r *marksRig) {
				r.exec(t, `update pull_request_heads set `+update.column+` = `+update.value)
			},
			unmarked: []string{"ACME-1", "ACME-2"},
		})
	}
	for _, write := range []struct{ name, sql string }{
		{"a merged linked pull request's head moves", `update pull_request_heads set head_sha = '` + newHeadCommit + `' where number = 71`},
		{"a merged linked pull request is deleted", `delete from pull_request_heads where number = 71`},
	} {
		rows = append(rows, markRow{
			name: write.name + " and marks the linked-only holder ACME-2", issues: 2,
			seed: func(t *testing.T, r *marksRig) {
				r.head(t, marksLinkedRepo, 71, headCommit, "merged", "")
				r.link(t, "ACME-2", "https://github.com/"+marksLinkedRepo+"/pull/71")
			},
			write:  func(t *testing.T, r *marksRig) { r.exec(t, write.sql) },
			marked: []string{"ACME-2"}, unmarked: []string{"ACME-1"},
		})
	}
	for _, state := range []string{"open", "merged", "closed"} {
		rows = append(rows, markRow{
			name: "a " + state + " insert under another letter case displacing a merged row marks its attributed and linked holders", issues: 3,
			seed: func(t *testing.T, r *marksRig) {
				r.otherProject(t)
				r.head(t, marksLinkedRepoCased, 71, headCommit, "merged", "ACME-1")
				r.head(t, marksOtherRepo, 71, headCommit, "open", "OTHR-1")
				r.link(t, "ACME-2", "https://github.com/"+marksLinkedRepoCased+"/pull/71")
			},
			write: func(t *testing.T, r *marksRig) {
				r.head(t, marksLinkedRepo, 71, headCommit, state, "ACME-3")
			},
			marked: []string{"ACME-1", "ACME-2", "ACME-3"}, unmarked: []string{"OTHR-1"},
		})
	}
	return rows
}

// If this test fails because it is brittle, delete it.
func TestEveryWriteAStateIsComputedFromMarksTheIssue(t *testing.T) {
	t.Parallel()
	for _, row := range markRows() {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newMarksRig(t, row.issues)
			if row.seed != nil {
				row.seed(t, r)
			}
			awaitSettledDocuments(t, r.database)
			before := lastMark(t, r.database)
			row.write(t, r)
			awaitSettledDocuments(t, r.database)
			requireMarks(t, marksAfter(t, r.database, before), row.marked, row.unmarked)
		})
	}

	t.Run("the backfill marks each issue holding an open attributed or linked head", func(t *testing.T) {
		t.Parallel()
		database := migratedOver(t, checkStatesBackfillVersion-1, checkStatesBackfillVersion, "the check states backfill", []seedStatement{
			{`insert into projects (key, name, default_assignee, default_repo) values ('ACME', 'Acme', 'alice', $1)`,
				[]any{marksOwnRepo}},
			{`insert into issues (key, project_key, number, title, created_by, rank) values
				('ACME-1', 'ACME', 1, 'One', '{"kind":"user","id":"alice"}', 'U1'),
				('ACME-2', 'ACME', 2, 'Two', '{"kind":"user","id":"alice"}', 'U2'),
				('ACME-3', 'ACME', 3, 'Three', '{"kind":"user","id":"alice"}', 'U3'),
				('ACME-4', 'ACME', 4, 'Four', '{"kind":"user","id":"alice"}', 'U4')`, nil},
			{`insert into pull_request_heads (repo, number, head_sha, state, issue_key) values
				($1, 70, $3, 'open', 'ACME-1'),
				($2, 71, $3, 'open', null),
				($1, 72, $3, 'merged', 'ACME-3'),
				($2, 73, $3, 'closed', null)`, []any{marksOwnRepo, marksLinkedRepo, headCommit}},
			{`insert into issue_external_links (issue_key, url, kind) values
				('ACME-2', 'https://github.com/' || $1 || '/pull/71', 'url'),
				('ACME-4', 'https://github.com/' || $1 || '/pull/73', 'url')`, []any{marksLinkedRepoCased}},
		})
		requireMarks(t, marksAfter(t, database, 0), []string{"ACME-1", "ACME-2"}, []string{"ACME-3", "ACME-4"})
	})

	ciRecordWrites := func(t *testing.T) (rig *checkStatesRig, linked string) {
		t.Helper()
		rig = newCheckStatesRig(t, checkStatesWithCI)
		linked = rig.fileIssue(t, "A change that links the pull request")
		rig.exec(t, `update issues set repo = 'acme/docs' where key = $1`, linked)
		rig.exec(t, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`,
			linked, "https://github.com/"+ciJobRepository+"/pull/70")
		writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
		writeHead(t, rig.database, ciJobRepository, 99, eachHeadH2, "open", "")
		writeHead(t, rig.database, ciJobRepository, 71, eachHeadH3, "closed", rig.issue)
		settleOwed(t, rig)
		if left := dueMarks(t, rig.database); left != 0 {
			t.Fatalf("%d marks are left once the heads' writes are settled, want none", left)
		}
		return rig, linked
	}
	wantEachMarkedOnce := func(t *testing.T, rig *checkStatesRig, linked, what string) {
		t.Helper()
		if attributed, links := dueMarksHeld(t, rig.database, rig.issue), dueMarksHeld(t, rig.database, linked); attributed != 1 || links != 1 {
			t.Fatalf("%s left %d marks of %s and %d of %s, want one each", what, attributed, rig.issue, links, linked)
		}
	}
	t.Run("a batch of the CI lane that changes a run at an open head", func(t *testing.T) {
		t.Parallel()
		rig, linked := ciRecordWrites(t)
		rig.ci.webhook(ciJobRepository, eachHeadH1, checkStatesJob, 701, "in_progress", "", "")
		settleOwed(t, rig)
		rig.ci.webhook(ciJobRepository, eachHeadH1, checkStatesJob, 701, "completed", "success", ciRunCompletedAt)
		wantEachMarkedOnce(t, rig, linked, "the batch that concluded #70's run")
		settleOwed(t, rig)
		rig.ci.webhook(ciJobRepository, eachHeadH2, checkStatesJob, 991, "completed", "success", ciRunCompletedAt)
		rig.ci.webhook(ciJobRepository, eachHeadH3, checkStatesJob, 711, "completed", "success", ciRunCompletedAt)
		if marks := dueMarks(t, rig.database); marks != 0 {
			t.Fatalf("the batches at #99, which no issue holds, and at #71, which is closed, left %d marks, want none", marks)
		}
	})
	t.Run("a batch of the CI lane at a former head", func(t *testing.T) {
		t.Parallel()
		rig, linked := ciRecordWrites(t)
		rig.ci.webhook(ciJobRepository, eachHeadH1, checkStatesJob, 701, "in_progress", "", "")
		rig.exec(t, `update pull_request_heads set event_at = now() - interval '1 hour' where repo = $1 and number = 70`, ciJobRepository)
		pushHead(t, rig.database, ciJobRepository, 70, eachHeadH1, eachHeadH4, rig.issue, time.Now())
		var formers int
		if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from pull_request_former_heads where repo = $1 and number = 70 and head_sha = $2`,
			ciJobRepository, eachHeadH1).Scan(&formers); err != nil || formers != 1 {
			t.Fatalf("#70 holds %d former heads at H1 (%v) after the push to H4, want one", formers, err)
		}
		settleOwed(t, rig)
		rig.ci.webhook(ciJobRepository, eachHeadH1, checkStatesJob, 701, "completed", "success", ciRunCompletedAt)
		wantEachMarkedOnce(t, rig, linked, "the batch at the former head H1")
		if logged := rig.github.logged(); len(logged) != 0 {
			t.Fatalf("the writes and settles asked GitHub %v, want nothing", logged)
		}
	})
	t.Run("a batch of the CI lane that writes one job's first run while another job runs", func(t *testing.T) {
		t.Parallel()
		rig, linked := ciRecordWrites(t)
		rig.ci.webhook(ciJobRepository, eachHeadH1, "acme-integration", 702, "in_progress", "", "")
		settleOwed(t, rig)
		if left := dueMarks(t, rig.database); left != 0 {
			t.Fatalf("%d marks are left once job B's start is settled, want none", left)
		}
		rig.ci.webhook(ciJobRepository, eachHeadH1, checkStatesJob, 701, "completed", "success", ciRunCompletedAt)
		if attributed, links := dueMarksHeld(t, rig.database, rig.issue), dueMarksHeld(t, rig.database, linked); attributed == 0 || links == 0 {
			t.Fatalf("job A's end left %d marks of %s and %d of %s, want each issue holding #70 marked", attributed, rig.issue, links, linked)
		}
	})
}

func TestEveryCIRecordWriteMarksTheIssueInLegacyMode(t *testing.T) {
	t.Parallel()
	ciRecordWrites := func(t *testing.T, options checkStatesRigOptions) (rig *ciSettlementRig, linked string) {
		t.Helper()
		rig = newCISettlementRigWith(t, checkStatesWithCI, options)
		linked = rig.fileIssue(t, "A change that links the pull request")
		rig.exec(t, `update issues set repo = 'acme/docs' where key = $1`, linked)
		rig.exec(t, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`,
			linked, "https://github.com/"+ciJobRepository+"/pull/70")
		writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
		writeHead(t, rig.database, ciJobRepository, 99, eachHeadH2, "open", "")
		writeHead(t, rig.database, ciJobRepository, 71, eachHeadH3, "closed", rig.issue)
		rig.startIntake(t, rig.issue)
		return rig, linked
	}
	wantEachMarked := func(t *testing.T, rig *ciSettlementRig, linked string, want int, what string) {
		t.Helper()
		rig.awaitDueMarks(t, rig.issue, want)
		rig.awaitDueMarks(t, linked, want)
		if attributed, links := dueMarksHeld(t, rig.database, rig.issue), dueMarksHeld(t, rig.database, linked); attributed != want || links != want {
			t.Fatalf("%s left %d marks of %s and %d of %s, want %d each", what, attributed, rig.issue, links, linked, want)
		}
	}
	for _, exit := range []struct {
		name   string
		answer func(standIn *reconcileStandIn)
	}{
		{"the CI reconcile's give-up of a head GitHub refuses for good", func(standIn *reconcileStandIn) { standIn.answer(eachHeadH1, http.StatusNotFound) }},
		{"a CI reconcile pass whose read of a head with no record failed", func(standIn *reconcileStandIn) {
			standIn.answer(eachHeadH1, http.StatusInternalServerError)
		}},
		{"a CI reconcile pass GitHub answered no run of a head with no record", func(standIn *reconcileStandIn) { standIn.set(eachHeadH1) }},
	} {
		t.Run(exit.name, func(t *testing.T) {
			t.Parallel()
			rig, linked := ciRecordWrites(t, checkStatesRigOptions{})
			standIn, client := newReconcileStandIn(t)
			rig.ageHead(t, 70)
			rig.ageHead(t, 99)
			exit.answer(standIn)
			rig.reconcilePass(t, client)
			if standIn.runsRead(eachHeadH1) == 0 {
				t.Fatal("the pass read nothing of #70's head")
			}
			wantEachMarked(t, rig, linked, 1, "the pass")
		})
	}
	t.Run("a verify pass's permanent refusal at a current head", func(t *testing.T) {
		t.Parallel()
		rig, linked := ciRecordWrites(t, checkStatesRigOptions{ciVerify: true})
		standIn, client := newReconcileStandIn(t)
		standIn.answer(eachHeadH1, http.StatusNotFound)
		rig.suiteRequested(t, 70, eachHeadH1, 701)
		rig.recordSuccess(70, eachHeadH1, checkStatesJob, 701, func() { rig.awaitRecordProcessed(t, 70, eachHeadH1) })
		verifyRead(t, rig.reconciler(t, client, nil), standIn, eachHeadH1, 0)
		rig.awaitRecordProcessed(t, 70, eachHeadH1)
		wantEachMarked(t, rig, linked, 2, "the run's write, its suite's completion and the refused verify")
	})
	t.Run("a verify pass at a former head", func(t *testing.T) {
		t.Parallel()
		rig, linked := ciRecordWrites(t, checkStatesRigOptions{ciVerify: true})
		standIn, client := newReconcileStandIn(t)
		sentinel := rig.fileIssue(t, "An issue whose pull request no write of the verify touches")
		writeHead(t, rig.database, ciJobRepository, 72, eachHeadH3, "open", sentinel)
		rig.ageHead(t, 70)
		settleOwed(t, rig.checkStatesRig)
		start := lastMark(t, rig.database)
		rig.record(70, eachHeadH1, checkStatesJob, 701, "in_progress", "")
		rig.awaitRecordProcessed(t, 70, eachHeadH1)
		recordKey := cistore.Key(ciSettlementOwner, ciSettlementName, "70", eachHeadH1)
		latest, err := rig.listener.bucket().Get(testnats.Context(t), recordKey)
		if err != nil {
			t.Fatalf("read the record of the head H1: %v", err)
		}
		rig.awaitWatchPast(t, 81)
		var deadline time.Time
		var attachedEarly, initialAttributed int
		if err := rig.database.Pool.QueryRow(testwait.Context(t), `select
			(select coalesce(ci_record_expires_at, 'epoch') from pull_request_heads where repo = $1 and number = 70),
			(select count(*) from check_states_owed where issue_key = $2 and id > $3),
			(select count(*) from check_states_owed where issue_key = $4 and due_at <= now())`,
			ciJobRepository, sentinel, start, rig.issue).Scan(&deadline, &attachedEarly, &initialAttributed); err != nil {
			t.Fatalf("read the CI record deadline of #70 and the marks of %s and %s: %v", sentinel, rig.issue, err)
		}
		if attachedEarly != 0 {
			t.Fatalf("after the run's first write of H1 began, %d marks of %s, whose pull request no write touches, were made: the CI record watch attached again, and an attach can skip a write of H1", attachedEarly, sentinel)
		}
		if want := latest.Created().Add(rig.listener.ttl).Truncate(time.Microsecond); deadline.Before(want) {
			t.Fatalf("the CI record watch applied a later write but left the CI record deadline of #70 at %s, before the %s of the write of H1 at revision %d: it lost that write's update",
				deadline.UTC().Format(time.RFC3339Nano), want.UTC().Format(time.RFC3339Nano), latest.Revision())
		}
		if initialAttributed == 0 {
			t.Fatalf("the run's first observation of H1 left no due mark of %s before the push", rig.issue)
		}
		rig.awaitAcked(t, rig.pushed(t, 70, eachHeadH1, eachHeadH4, rig.issue, time.Now()), "the intake acknowledging the move to H4")
		if head := rig.headOf(t, 70); head != eachHeadH4 {
			t.Fatalf("#70 is at %.7s after the push, want H4", head)
		}
		settleOwed(t, rig.checkStatesRig)
		before := lastMark(t, rig.database)
		rig.recordSuccess(70, eachHeadH1, checkStatesJob, 701, func() {})
		verifyKey := "verify." + recordKey
		testwait.Until(t, "the listener's verify request of the former head H1", func() (bool, bool) {
			held := rig.listener.holds(verifyKey)
			return held, held
		})
		rig.stopSummary()
		rig.awaitWatchPast(t, 82)
		var recovered, completedAttributed, completedLinks, dueAttributed, dueLinks int
		if err := rig.database.Pool.QueryRow(testwait.Context(t), `
			select count(*) filter (where issue_key = $2 and id > $1), count(*) filter (where issue_key = $3 and id > $1),
				count(*) filter (where issue_key = $4 and id > $1), count(*) filter (where issue_key = $3), count(*) filter (where issue_key = $4)
			from check_states_owed where due_at <= now()`, before, sentinel, rig.issue, linked).Scan(&recovered, &completedAttributed, &completedLinks, &dueAttributed, &dueLinks); err != nil {
			t.Fatalf("count the marks of the run's completed write of H1: %v", err)
		}
		if recovered != 0 {
			t.Fatalf("after the run's completed write of the former head H1 began, %d marks of %s, whose pull request no write touches, are due: the marks of every issue with an open head (an attach of the CI record watch) could stand in for the write's", recovered, sentinel)
		}
		if completedAttributed != 1 || completedLinks != 1 {
			t.Fatalf("the run's completed write of the former head H1 left %d marks of %s and %d of %s before the verify, want 1 each", completedAttributed, rig.issue, completedLinks, linked)
		}
		if dueAttributed != completedAttributed || dueLinks != completedLinks {
			t.Fatalf("before the verify %d marks of %s and %d of %s are due in all, want only the %d and %d of the run's completed write of H1", dueAttributed, rig.issue, dueLinks, linked, completedAttributed, completedLinks)
		}
		var watermark int64
		drain := eventuallyContext(t)
		testwait.Eventually(t, "a settle of the writes of the former head H1 before the verify that leaves no mark due", func() bool {
			settleOwed(t, rig.checkStatesRig)
			var left int
			if err := rig.database.Pool.QueryRow(drain,
				`select count(*) filter (where due_at <= now()), coalesce(max(id), 0) from check_states_owed`).Scan(&left, &watermark); err != nil {
				t.Fatalf("read the marks left before the verify: %v", err)
			}
			return left == 0
		})
		writes := watchCommittedWrites(t, rig.listener.conn, recordKey)
		reconciler := rig.reconciler(t, client, nil)
		testwait.Until(t, "the verify pass's retirement of the former head H1", func() (bool, bool) {
			reconciler.Verify(testwait.Context(t))
			retired := !rig.listener.holds(verifyKey)
			return retired, retired
		})
		if stopped := rig.listener.state(ciSettlementOwner, ciSettlementName, 70, eachHeadH1); stopped.Claim != nil || stopped.VerifyStopped != stopped.Hash() || stopped.VerifyStops != 1 {
			t.Fatalf("the verify of the former head left its record %+v, want the episode stopped once without a claim", stopped)
		}
		if stops := writes.since(t); len(stops) != 1 {
			t.Fatalf("the verify of the former head committed %d writes of the record of H1 after the baseline (revisions %v), want its one stop", len(stops), stops)
		}
		rig.awaitWatchPast(t, 83)
		var attached, attributed, links, allAttributed, allLinks int
		if err := rig.database.Pool.QueryRow(testwait.Context(t), `
			select count(*) filter (where issue_key = $2 and id > $1), count(*) filter (where issue_key = $3 and id > $1),
				count(*) filter (where issue_key = $4 and id > $1), count(*) filter (where issue_key = $3), count(*) filter (where issue_key = $4)
			from check_states_owed where due_at <= now()`, watermark, sentinel, rig.issue, linked).Scan(&attached, &attributed, &links, &allAttributed, &allLinks); err != nil {
			t.Fatalf("count the marks since the verify began: %v", err)
		}
		if attached != 0 {
			t.Fatalf("the CI record watch attached again during the verify of the former head: it left %d marks of %s, whose pull request no write touches, want none", attached, sentinel)
		}
		if attributed != 1 || links != 1 {
			t.Fatalf("the verify of the former head left %d marks of %s and %d of %s, want 1 each", attributed, rig.issue, links, linked)
		}
		if allAttributed != attributed || allLinks != links {
			t.Fatalf("the verify of the former head left %d due marks of %s and %d of %s in all, want the %d and %d it made", allAttributed, rig.issue, allLinks, linked, attributed, links)
		}
		if asked := standIn.askedAbout(eachHeadH1); asked != 0 {
			t.Fatalf("the verify of the former head asked GitHub %d times about it, want none", asked)
		}
	})
	t.Run("a verify pass at a former head, cut trial 2", func(t *testing.T) {
		t.Parallel()
		rig, linked := ciRecordWrites(t, checkStatesRigOptions{ciVerify: true})
		standIn, client := newReconcileStandIn(t)
		sentinel := rig.fileIssue(t, "An issue whose pull request no write of the verify touches")
		writeHead(t, rig.database, ciJobRepository, 72, eachHeadH3, "open", sentinel)
		rig.ageHead(t, 70)
		settleOwed(t, rig.checkStatesRig)
		start := lastMark(t, rig.database)
		rig.record(70, eachHeadH1, checkStatesJob, 701, "in_progress", "")
		rig.awaitRecordProcessed(t, 70, eachHeadH1)
		recordKey := cistore.Key(ciSettlementOwner, ciSettlementName, "70", eachHeadH1)
		latest, err := rig.listener.bucket().Get(testnats.Context(t), recordKey)
		if err != nil {
			t.Fatalf("read the record of the head H1: %v", err)
		}
		rig.awaitWatchPast(t, 81)
		var deadline time.Time
		var attachedEarly, initialAttributed int
		if err := rig.database.Pool.QueryRow(testwait.Context(t), `select
			(select coalesce(ci_record_expires_at, 'epoch') from pull_request_heads where repo = $1 and number = 70),
			(select count(*) from check_states_owed where issue_key = $2 and id > $3),
			(select count(*) from check_states_owed where issue_key = $4 and due_at <= now())`,
			ciJobRepository, sentinel, start, rig.issue).Scan(&deadline, &attachedEarly, &initialAttributed); err != nil {
			t.Fatalf("read the CI record deadline of #70 and the marks of %s and %s: %v", sentinel, rig.issue, err)
		}
		if attachedEarly != 0 {
			t.Fatalf("after the run's first write of H1 began, %d marks of %s, whose pull request no write touches, were made: the CI record watch attached again, and an attach can skip a write of H1", attachedEarly, sentinel)
		}
		if want := latest.Created().Add(rig.listener.ttl).Truncate(time.Microsecond); deadline.Before(want) {
			t.Fatalf("the CI record watch applied a later write but left the CI record deadline of #70 at %s, before the %s of the write of H1 at revision %d: it lost that write's update",
				deadline.UTC().Format(time.RFC3339Nano), want.UTC().Format(time.RFC3339Nano), latest.Revision())
		}
		if initialAttributed == 0 {
			t.Fatalf("the run's first observation of H1 left no due mark of %s before the push", rig.issue)
		}
		rig.awaitAcked(t, rig.pushed(t, 70, eachHeadH1, eachHeadH4, rig.issue, time.Now()), "the intake acknowledging the move to H4")
		if head := rig.headOf(t, 70); head != eachHeadH4 {
			t.Fatalf("#70 is at %.7s after the push, want H4", head)
		}
		settleOwed(t, rig.checkStatesRig)
		before := lastMark(t, rig.database)
		rig.recordSuccess(70, eachHeadH1, checkStatesJob, 701, func() {})
		verifyKey := "verify." + recordKey
		testwait.Until(t, "the listener's verify request of the former head H1", func() (bool, bool) {
			held := rig.listener.holds(verifyKey)
			return held, held
		})
		rig.stopSummary()
		rig.awaitWatchPast(t, 82)
		var recovered, completedAttributed, completedLinks, dueAttributed, dueLinks int
		if err := rig.database.Pool.QueryRow(testwait.Context(t), `
			select count(*) filter (where issue_key = $2 and id > $1), count(*) filter (where issue_key = $3 and id > $1),
				count(*) filter (where issue_key = $4 and id > $1), count(*) filter (where issue_key = $3), count(*) filter (where issue_key = $4)
			from check_states_owed where due_at <= now()`, before, sentinel, rig.issue, linked).Scan(&recovered, &completedAttributed, &completedLinks, &dueAttributed, &dueLinks); err != nil {
			t.Fatalf("count the marks of the run's completed write of H1: %v", err)
		}
		if recovered != 0 {
			t.Fatalf("after the run's completed write of the former head H1 began, %d marks of %s, whose pull request no write touches, are due: the marks of every issue with an open head (an attach of the CI record watch) could stand in for the write's", recovered, sentinel)
		}
		if completedAttributed != 1 || completedLinks != 1 {
			t.Fatalf("the run's completed write of the former head H1 left %d marks of %s and %d of %s before the verify, want 1 each", completedAttributed, rig.issue, completedLinks, linked)
		}
		if dueAttributed != completedAttributed || dueLinks != completedLinks {
			t.Fatalf("before the verify %d marks of %s and %d of %s are due in all, want only the %d and %d of the run's completed write of H1", dueAttributed, rig.issue, dueLinks, linked, completedAttributed, completedLinks)
		}
		var watermark int64
		drain := eventuallyContext(t)
		testwait.Eventually(t, "a settle of the writes of the former head H1 before the verify that leaves no mark due", func() bool {
			settleOwed(t, rig.checkStatesRig)
			var left int
			if err := rig.database.Pool.QueryRow(drain,
				`select count(*) filter (where due_at <= now()), coalesce(max(id), 0) from check_states_owed`).Scan(&left, &watermark); err != nil {
				t.Fatalf("read the marks left before the verify: %v", err)
			}
			return left == 0
		})
		writes := watchCommittedWrites(t, rig.listener.conn, recordKey)
		reconciler := rig.reconciler(t, client, nil)
		testwait.Until(t, "the verify pass's retirement of the former head H1", func() (bool, bool) {
			reconciler.Verify(testwait.Context(t))
			retired := !rig.listener.holds(verifyKey)
			return retired, retired
		})
		if stopped := rig.listener.state(ciSettlementOwner, ciSettlementName, 70, eachHeadH1); stopped.Claim != nil || stopped.VerifyStopped != stopped.Hash() || stopped.VerifyStops != 1 {
			t.Fatalf("the verify of the former head left its record %+v, want the episode stopped once without a claim", stopped)
		}
		if stops := writes.since(t); len(stops) != 1 {
			t.Fatalf("the verify of the former head committed %d writes of the record of H1 after the baseline (revisions %v), want its one stop", len(stops), stops)
		}
		rig.awaitWatchPast(t, 83)
		var attached, attributed, links, allAttributed, allLinks int
		if err := rig.database.Pool.QueryRow(testwait.Context(t), `
			select count(*) filter (where issue_key = $2 and id > $1), count(*) filter (where issue_key = $3 and id > $1),
				count(*) filter (where issue_key = $4 and id > $1), count(*) filter (where issue_key = $3), count(*) filter (where issue_key = $4)
			from check_states_owed where due_at <= now()`, watermark, sentinel, rig.issue, linked).Scan(&attached, &attributed, &links, &allAttributed, &allLinks); err != nil {
			t.Fatalf("count the marks since the verify began: %v", err)
		}
		if attached != 0 {
			t.Fatalf("the CI record watch attached again during the verify of the former head: it left %d marks of %s, whose pull request no write touches, want none", attached, sentinel)
		}
		if attributed != 1 || links != 1 {
			t.Fatalf("the verify of the former head left %d marks of %s and %d of %s, want 1 each", attributed, rig.issue, links, linked)
		}
		if allAttributed != attributed || allLinks != links {
			t.Fatalf("the verify of the former head left %d due marks of %s and %d of %s in all, want the %d and %d it made", allAttributed, rig.issue, allLinks, linked, attributed, links)
		}
		if asked := standIn.askedAbout(eachHeadH1); asked != 0 {
			t.Fatalf("the verify of the former head asked GitHub %d times about it, want none", asked)
		}
	})
	t.Run("a verify pass at a former head, cut trial 3", func(t *testing.T) {
		t.Parallel()
		rig, linked := ciRecordWrites(t, checkStatesRigOptions{ciVerify: true})
		standIn, client := newReconcileStandIn(t)
		sentinel := rig.fileIssue(t, "An issue whose pull request no write of the verify touches")
		writeHead(t, rig.database, ciJobRepository, 72, eachHeadH3, "open", sentinel)
		rig.ageHead(t, 70)
		settleOwed(t, rig.checkStatesRig)
		start := lastMark(t, rig.database)
		rig.record(70, eachHeadH1, checkStatesJob, 701, "in_progress", "")
		rig.awaitRecordProcessed(t, 70, eachHeadH1)
		recordKey := cistore.Key(ciSettlementOwner, ciSettlementName, "70", eachHeadH1)
		latest, err := rig.listener.bucket().Get(testnats.Context(t), recordKey)
		if err != nil {
			t.Fatalf("read the record of the head H1: %v", err)
		}
		rig.awaitWatchPast(t, 81)
		var deadline time.Time
		var attachedEarly, initialAttributed int
		if err := rig.database.Pool.QueryRow(testwait.Context(t), `select
			(select coalesce(ci_record_expires_at, 'epoch') from pull_request_heads where repo = $1 and number = 70),
			(select count(*) from check_states_owed where issue_key = $2 and id > $3),
			(select count(*) from check_states_owed where issue_key = $4 and due_at <= now())`,
			ciJobRepository, sentinel, start, rig.issue).Scan(&deadline, &attachedEarly, &initialAttributed); err != nil {
			t.Fatalf("read the CI record deadline of #70 and the marks of %s and %s: %v", sentinel, rig.issue, err)
		}
		if attachedEarly != 0 {
			t.Fatalf("after the run's first write of H1 began, %d marks of %s, whose pull request no write touches, were made: the CI record watch attached again, and an attach can skip a write of H1", attachedEarly, sentinel)
		}
		if want := latest.Created().Add(rig.listener.ttl).Truncate(time.Microsecond); deadline.Before(want) {
			t.Fatalf("the CI record watch applied a later write but left the CI record deadline of #70 at %s, before the %s of the write of H1 at revision %d: it lost that write's update",
				deadline.UTC().Format(time.RFC3339Nano), want.UTC().Format(time.RFC3339Nano), latest.Revision())
		}
		if initialAttributed == 0 {
			t.Fatalf("the run's first observation of H1 left no due mark of %s before the push", rig.issue)
		}
		rig.awaitAcked(t, rig.pushed(t, 70, eachHeadH1, eachHeadH4, rig.issue, time.Now()), "the intake acknowledging the move to H4")
		if head := rig.headOf(t, 70); head != eachHeadH4 {
			t.Fatalf("#70 is at %.7s after the push, want H4", head)
		}
		settleOwed(t, rig.checkStatesRig)
		before := lastMark(t, rig.database)
		rig.recordSuccess(70, eachHeadH1, checkStatesJob, 701, func() {})
		verifyKey := "verify." + recordKey
		testwait.Until(t, "the listener's verify request of the former head H1", func() (bool, bool) {
			held := rig.listener.holds(verifyKey)
			return held, held
		})
		rig.stopSummary()
		rig.awaitWatchPast(t, 82)
		var recovered, completedAttributed, completedLinks, dueAttributed, dueLinks int
		if err := rig.database.Pool.QueryRow(testwait.Context(t), `
			select count(*) filter (where issue_key = $2 and id > $1), count(*) filter (where issue_key = $3 and id > $1),
				count(*) filter (where issue_key = $4 and id > $1), count(*) filter (where issue_key = $3), count(*) filter (where issue_key = $4)
			from check_states_owed where due_at <= now()`, before, sentinel, rig.issue, linked).Scan(&recovered, &completedAttributed, &completedLinks, &dueAttributed, &dueLinks); err != nil {
			t.Fatalf("count the marks of the run's completed write of H1: %v", err)
		}
		if recovered != 0 {
			t.Fatalf("after the run's completed write of the former head H1 began, %d marks of %s, whose pull request no write touches, are due: the marks of every issue with an open head (an attach of the CI record watch) could stand in for the write's", recovered, sentinel)
		}
		if completedAttributed != 1 || completedLinks != 1 {
			t.Fatalf("the run's completed write of the former head H1 left %d marks of %s and %d of %s before the verify, want 1 each", completedAttributed, rig.issue, completedLinks, linked)
		}
		if dueAttributed != completedAttributed || dueLinks != completedLinks {
			t.Fatalf("before the verify %d marks of %s and %d of %s are due in all, want only the %d and %d of the run's completed write of H1", dueAttributed, rig.issue, dueLinks, linked, completedAttributed, completedLinks)
		}
		var watermark int64
		drain := eventuallyContext(t)
		testwait.Eventually(t, "a settle of the writes of the former head H1 before the verify that leaves no mark due", func() bool {
			settleOwed(t, rig.checkStatesRig)
			var left int
			if err := rig.database.Pool.QueryRow(drain,
				`select count(*) filter (where due_at <= now()), coalesce(max(id), 0) from check_states_owed`).Scan(&left, &watermark); err != nil {
				t.Fatalf("read the marks left before the verify: %v", err)
			}
			return left == 0
		})
		writes := watchCommittedWrites(t, rig.listener.conn, recordKey)
		reconciler := rig.reconciler(t, client, nil)
		testwait.Until(t, "the verify pass's retirement of the former head H1", func() (bool, bool) {
			reconciler.Verify(testwait.Context(t))
			retired := !rig.listener.holds(verifyKey)
			return retired, retired
		})
		if stopped := rig.listener.state(ciSettlementOwner, ciSettlementName, 70, eachHeadH1); stopped.Claim != nil || stopped.VerifyStopped != stopped.Hash() || stopped.VerifyStops != 1 {
			t.Fatalf("the verify of the former head left its record %+v, want the episode stopped once without a claim", stopped)
		}
		if stops := writes.since(t); len(stops) != 1 {
			t.Fatalf("the verify of the former head committed %d writes of the record of H1 after the baseline (revisions %v), want its one stop", len(stops), stops)
		}
		rig.awaitWatchPast(t, 83)
		var attached, attributed, links, allAttributed, allLinks int
		if err := rig.database.Pool.QueryRow(testwait.Context(t), `
			select count(*) filter (where issue_key = $2 and id > $1), count(*) filter (where issue_key = $3 and id > $1),
				count(*) filter (where issue_key = $4 and id > $1), count(*) filter (where issue_key = $3), count(*) filter (where issue_key = $4)
			from check_states_owed where due_at <= now()`, watermark, sentinel, rig.issue, linked).Scan(&attached, &attributed, &links, &allAttributed, &allLinks); err != nil {
			t.Fatalf("count the marks since the verify began: %v", err)
		}
		if attached != 0 {
			t.Fatalf("the CI record watch attached again during the verify of the former head: it left %d marks of %s, whose pull request no write touches, want none", attached, sentinel)
		}
		if attributed != 1 || links != 1 {
			t.Fatalf("the verify of the former head left %d marks of %s and %d of %s, want 1 each", attributed, rig.issue, links, linked)
		}
		if allAttributed != attributed || allLinks != links {
			t.Fatalf("the verify of the former head left %d due marks of %s and %d of %s in all, want the %d and %d it made", allAttributed, rig.issue, allLinks, linked, attributed, links)
		}
		if asked := standIn.askedAbout(eachHeadH1); asked != 0 {
			t.Fatalf("the verify of the former head asked GitHub %d times about it, want none", asked)
		}
	})
	t.Run("a verify pass that marks the record verified", func(t *testing.T) {
		t.Parallel()
		rig, linked := ciRecordWrites(t, checkStatesRigOptions{ciVerify: true})
		standIn, client := newReconcileStandIn(t)
		standIn.concluded(eachHeadH1, 701, "success")
		rig.suiteRequested(t, 70, eachHeadH1, 701)
		rig.recordSuccess(70, eachHeadH1, checkStatesJob, 701, func() { rig.awaitRecordProcessed(t, 70, eachHeadH1) })
		verifyRead(t, rig.reconciler(t, client, nil), standIn, eachHeadH1, 0)
		rig.awaitSettlement(t, 70, 1)
		rig.awaitSettled(t, 70, eachHeadH1)
		rig.awaitRecordProcessed(t, 70, eachHeadH1)
		wantEachMarked(t, rig, linked, 2, "the run's write, its suite's completion and the verified settlement")
	})
	t.Run("a settlement of a pull request's checks, of a repository outside the merge window", func(t *testing.T) {
		t.Parallel()
		rig, linked := ciRecordWrites(t, checkStatesRigOptions{})
		rig.suiteRequested(t, 70, eachHeadH1, 701)
		rig.recordSuccess(70, eachHeadH1, checkStatesJob, 701, func() { rig.awaitRecordProcessed(t, 70, eachHeadH1) })
		rig.awaitSettlement(t, 70, 1)
		rig.awaitSettled(t, 70, eachHeadH1)
		rig.awaitRecordProcessed(t, 70, eachHeadH1)
		wantEachMarked(t, rig, linked, 2, "the run's write of #70, its suite's completion and its settlement")
		settleOwed(t, rig.checkStatesRig)
		rig.record(99, eachHeadH2, checkStatesJob, 991, "completed", "success")
		rig.record(71, eachHeadH3, checkStatesJob, 711, "completed", "success")
		rig.awaitSettlement(t, 99, 1)
		rig.awaitSettlement(t, 71, 1)
		rig.awaitSettled(t, 99, eachHeadH2)
		rig.awaitSettled(t, 71, eachHeadH3)
		rig.record(99, eachHeadH2, "barrier-job", 992, "in_progress", "")
		rig.awaitRecordProcessed(t, 99, eachHeadH2)
		if marks := dueMarks(t, rig.database); marks != 0 {
			t.Fatalf("the settlements of #99, which no issue holds, and of #71, which is closed, left %d marks, want none", marks)
		}
	})
	t.Run("a write of the CI record that brings no settlement", func(t *testing.T) {
		t.Parallel()
		rig, linked := ciRecordWrites(t, checkStatesRigOptions{})
		rig.record(70, eachHeadH1, "acme-integration", 702, "in_progress", "")
		rig.awaitRecordProcessed(t, 70, eachHeadH1)
		settleOwed(t, rig.checkStatesRig)
		if left := dueMarks(t, rig.database); left != 0 {
			t.Fatalf("%d marks are left once job B's start is settled, want none", left)
		}
		rig.record(70, eachHeadH1, checkStatesJob, 701, "completed", "success")
		testwait.Until(t, "the record watch's marks of both issues holding #70", func() ([2]int, bool) {
			marks := [2]int{dueMarksHeld(t, rig.database, rig.issue), dueMarksHeld(t, rig.database, linked)}
			return marks, marks[0] > 0 && marks[1] > 0
		})
	})
}

// committedWrites reads each write that JetStream commits to one key of the listener's CI
// bucket after watchCommittedWrites. The bucket keeps one entry for each key, so a write that a
// later write replaces can be gone before a read or a watch reaches it. The test's own stream
// therefore republishes each write of the key once it is stored, with the sequence of the key's
// write before it (Nats-Last-Sequence), and since reads the writes back as one unbroken chain
// from the key's revision at the start.
type committedWrites struct {
	js     jetstream.JetStream
	key    string
	from   uint64
	writes chan *natsgo.Msg
}

// committedWritesHeld is the number of republished writes the channel holds unread. NATS drops a
// write that finds it full, and the chain then fails the test: a dropped write is never uncounted.
const committedWritesHeld = 64

func watchCommittedWrites(t *testing.T, conn *natsgo.Conn, key string) *committedWrites {
	t.Helper()
	ctx := testnats.Context(t)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	stream, err := js.Stream(ctx, "KV_"+bus.CIStateBucket)
	if err != nil {
		t.Fatalf("bind the stream of the CI bucket: %v", err)
	}
	inbox := natsgo.NewInbox()
	writes := make(chan *natsgo.Msg, committedWritesHeld)
	sub, err := conn.ChanSubscribe(inbox, writes)
	if err != nil {
		t.Fatalf("subscribe to the writes of %s: %v", key, err)
	}
	testcleanup.Add(t, func() { _ = sub.Unsubscribe() })
	if err := conn.FlushWithContext(ctx); err != nil {
		t.Fatalf("flush the subscription to the writes of %s: %v", key, err)
	}
	config := stream.CachedInfo().Config
	config.RePublish = &jetstream.RePublish{Source: "$KV." + bus.CIStateBucket + "." + key, Destination: inbox}
	if _, err := js.UpdateStream(ctx, config); err != nil {
		t.Fatalf("republish the writes of %s: %v", key, err)
	}
	w := &committedWrites{js: js, key: key, writes: writes}
	w.from = w.revision(t)
	return w
}

func (w *committedWrites) revision(t *testing.T) uint64 {
	t.Helper()
	ctx := testnats.Context(t)
	kv, err := w.js.KeyValue(ctx, bus.CIStateBucket)
	if err != nil {
		t.Fatalf("bind the CI bucket: %v", err)
	}
	entry, err := kv.Get(ctx, w.key)
	if err != nil {
		t.Fatalf("read %s: %v", w.key, err)
	}
	return entry.Revision()
}

// since returns the revisions of the writes committed to the key after watchCommittedWrites,
// up to the key's revision now, in order. A write whose predecessor is not the write read
// before it fails the test: a write of the key was not read. A write that is not republished
// within testwait.Eventually's bound (a minute, or a second before the test binary's deadline,
// also under -test.timeout 0) fails the test as well.
func (w *committedWrites) since(t *testing.T) []uint64 {
	t.Helper()
	last := w.revision(t)
	var writes []uint64
	for at := w.from; at < last; {
		var msg *natsgo.Msg
		testwait.Eventually(t, fmt.Sprintf("the republished write of %s after revision %d, up to revision %d", w.key, at, last), func() bool {
			select {
			case msg = <-w.writes:
				return true
			default:
				return false
			}
		})
		seq, _ := strconv.ParseUint(msg.Header.Get(jetstream.SequenceHeader), 10, 64)
		if seq <= w.from {
			continue
		}
		if before, _ := strconv.ParseUint(msg.Header.Get(jetstream.LastSequenceHeader), 10, 64); before != at {
			t.Fatalf("the write of %s at revision %d follows revision %d, and the write read before it is at %d: a write of the key was not read", w.key, seq, before, at)
		}
		writes = append(writes, seq)
		at = seq
	}
	return writes
}

// awaitWatchPast writes a CI record of the pull request number, whose open head at H2 only this
// call writes and no issue holds, and waits for the CI record watch to apply it: only that apply
// sets the head's CI record deadline. The watch applies the bucket's writes one at a time in their
// stream order, so once it applied this one it had applied every earlier write the stream still
// held when the watch read it, unless it attached again in between, and each attach marks every
// issue with an open head. The bucket keeps one entry for each key, so a write that a later write
// of its key replaced before the watch read it is never applied; the later write carries its
// facts. The wait is testwait.Eventually's, which gives up after a minute, or a second before the
// test binary's deadline where that is sooner, so it ends also under -test.timeout 0, and each of
// its readings ends by eventuallyContext.
func (r *ciSettlementRig) awaitWatchPast(t *testing.T, number int) {
	t.Helper()
	writeHead(t, r.database, ciJobRepository, number, eachHeadH2, "open", "")
	r.record(number, eachHeadH2, "barrier-job", uint64(900+number), "in_progress", "")
	reading := eventuallyContext(t)
	testwait.Eventually(t, fmt.Sprintf("the CI record watch applying the write of #%d", number), func() bool {
		var applied bool
		if err := r.database.Pool.QueryRow(reading, `select ci_record_expires_at is not null from pull_request_heads
			where repo = $1 and number = $2`, ciJobRepository, number).Scan(&applied); err != nil {
			t.Fatalf("read the CI record deadline of #%d: %v", number, err)
		}
		return applied
	})
}

// eventuallyContext bounds the readings of a testwait.Eventually wait that starts now: it ends five
// seconds after Eventually's minute, or at the test's give-up time where that is sooner, so a
// reading that blocks cannot hold the wait past its bound, also under -test.timeout 0.
func eventuallyContext(t *testing.T) context.Context {
	t.Helper()
	end := time.Now().Add(time.Minute + 5*time.Second)
	if giveUp, bounded := testwait.GiveUpAt(t); bounded && giveUp.Before(end) {
		end = giveUp
	}
	ctx, cancel := context.WithDeadline(context.Background(), end)
	testcleanup.Add(t, cancel)
	return ctx
}

type seedStatement struct {
	sql  string
	args []any
}

// Clear the seed's own marks before applying the migration under test. Stop at that migration
// so a later migration cannot hide a missing mark or create one the tested migration should not.
func migratedOver(t *testing.T, before, through int, what string, seed []seedStatement) *store.Store {
	t.Helper()
	ctx := context.Background()
	database := storetest.OpenFrom(t, fmt.Sprintf("this tree's runner through %d (before %s)", before, what),
		func(databaseURL string) error {
			earlier, err := store.Open(ctx, databaseURL)
			if err != nil {
				return fmt.Errorf("open the database: %w", err)
			}
			storetest.WithBuildDeadline(earlier)
			defer earlier.Pool.Close()
			return earlier.MigrateThrough(ctx, before)
		})
	for _, statement := range append(seed, seedStatement{sql: `delete from check_states_owed`}) {
		if _, err := database.Pool.Exec(ctx, statement.sql, statement.args...); err != nil {
			t.Fatalf("seed the database as the release before %s left it: %s: %v", what, statement.sql, err)
		}
	}
	if err := database.MigrateThrough(ctx, through); err != nil {
		t.Fatalf("migrate through %s: %v", what, err)
	}
	return database
}

func TestChangingLegacyDecisionsToSpecDoesNotOweCheckSettlement(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesTwoChecks)
	rig.exec(t, `update projects set gated_steps = '{decisions}' where key = $1`, ciJobProject)
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	settleOwed(t, rig)

	rig.exec(t, `update projects set gated_steps = '{spec}' where key = $1`, ciJobProject)
	if marks := marksOf(t, rig.database, rig.issue); marks != 0 {
		t.Errorf("normalizing decisions to spec left %d marks, want none: approval is still required", marks)
	}
	rig.exec(t, `update projects set gated_steps = '{decisions}' where key = $1`, ciJobProject)
	settleOwed(t, rig)
	rig.exec(t, `update projects set gated_steps = '{}' where key = $1`, ciJobProject)
	if marks := marksOf(t, rig.database, rig.issue); marks != 1 {
		t.Errorf("removing the only approval step left %d marks, want one", marks)
	}
}

func TestTheCheckStateBasisMigrationLeavesLegacySetsWritable(t *testing.T) {
	t.Parallel()
	database := migratedOver(t, 20261224031500, 20261224044221, "the check-state Verification basis", []seedStatement{
		{`insert into projects (key, name, default_assignee) values ('ACME', 'Acme', 'alice')`, nil},
		{`insert into issues (key, project_key, number, title, created_by, rank) values
			('ACME-1', 'ACME', 1, 'Previously published', '{"kind":"user","id":"alice"}', 'U1')`, nil},
		{`insert into check_state_sets (issue_key, repo, head_sha, event_seq) values
			('ACME-1', $1, $2, 1)`, []any{marksOwnRepo, headCommit}},
		{`insert into check_state_serials (issue_key, serial) values ('ACME-1', 1)`, nil},
	})
	hub := startCheckStatesHub(t, database)
	testwait.Receive(t, "the first LISTEN's wake", hub.wake)

	// The old settler can publish again without supplying a stamp.
	// It advances the serial even when it leaves the set of check IDs unchanged.
	if _, err := database.Pool.Exec(t.Context(), `
		update check_state_serials set serial = 2 where issue_key = 'ACME-1'
	`); err != nil {
		t.Fatalf("publish a legacy check-state serial: %v", err)
	}
	testwait.Receive(t, "the wake from a publication without a Verification basis", hub.wake)
	var serial *int64
	if err := database.Pool.QueryRow(t.Context(), `
		select verification_serial from check_state_sets where issue_key = 'ACME-1'
	`).Scan(&serial); err != nil || serial != nil {
		t.Fatalf("legacy set Verification stamp=%v (%v), want unstamped", serial, err)
	}
	if held := marksOf(t, database, "ACME-1"); held != 0 {
		t.Errorf("legacy settle left %d marks, want the serial to wake the new build without a mark", held)
	}
}
