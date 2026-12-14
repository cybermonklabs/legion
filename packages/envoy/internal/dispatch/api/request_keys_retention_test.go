package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ageRequestKey moves key's row past its window (contracts.IdempotencyKeyTTL).
func ageRequestKey(t *testing.T, database *store.Store, key string) {
	t.Helper()
	if tag, err := database.Pool.Exec(context.Background(),
		`update request_keys set created_at = now() - interval '25 hours' where idempotency_key = $1`, key); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("age %s: %v (%d rows)", key, err, tag.RowsAffected())
	}
}

// predecessorUpload is a Markdown upload as the build before capture writes it, which records no
// source of the version it writes.
type predecessorUpload struct {
	key, name, markdown string
	// committed is whether the upload's transaction marks its key committed; false leaves the
	// recovery point uncommitted.
	committed bool
	// answered is whether the upload's answer is stored after its commit; false loses it.
	answered bool
}

// writeAsPredecessor writes upload to issueKey's documents as the build before capture writes a
// keyed upload: the key's claim in a statement of its own (claimRequestKey's); then, in one
// transaction, the document where the issue holds none of that name, the document's next version,
// which holds the Markdown and no source, the key's recovery point naming that version
// (bindRequestKeyRecovery) and the key's commit mark (markRequestKeyCommitted); then the answer in
// a statement of its own (settleRequestKey's). An upload with no key writes the document and its
// version alone. It answers the document and the version.
func writeAsPredecessor(t *testing.T, database *store.Store, issueKey string, upload predecessorUpload) (string, int) {
	t.Helper()
	ctx := context.Background()
	claim := requestKeyClaim{login: "alice", key: upload.key}
	if upload.key != "" {
		if err := database.Pool.QueryRow(ctx, `
			insert into request_keys (login, idempotency_key, request_digest, method, path)
			values ($1, $2, $3, $4, $5)
			on conflict do nothing
			returning attempt
		`, claim.login, claim.key, "digest of "+upload.name, http.MethodPost, "/api/v1/issues/"+issueKey+"/artifacts").Scan(&claim.attempt); err != nil {
			t.Fatalf("claim %s: %v", upload.key, err)
		}
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var artifact string
	var version int
	if err := tx.QueryRow(ctx, `
		with found as (select id from artifacts where issue_key = $1 and name = $2),
		     made as (
		       insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		       select i.key, i.project_key, $3, $2, 'doc', '{"kind":"user","id":"alice"}' from issues i
		       where i.key = $1 and not exists (select 1 from found)
		       returning id)
		select id::text from found union all select id::text from made
	`, issueKey, upload.name, model.ArtifactSlug(upload.name)).Scan(&artifact); err != nil {
		t.Fatalf("write the document %s: %v", upload.name, err)
	}
	if err := tx.QueryRow(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		select $1, coalesce(max(number), 0) + 1, $2, '[{"kind":"user","id":"alice"}]' from artifact_versions where artifact_id = $1
		returning number
	`, artifact, upload.markdown).Scan(&version); err != nil {
		t.Fatalf("write a version of %s: %v", upload.name, err)
	}
	if upload.key != "" {
		if err := bindRequestKeyRecovery(context.WithValue(ctx, requestKeyClaimKey{}, claim), tx, uploadRecovery{ArtifactID: artifact, Version: version}); err != nil {
			t.Fatalf("bind %s's recovery point: %v", upload.key, err)
		}
		if upload.committed {
			var running atomic.Bool
			running.Store(true)
			if err := markRequestKeyCommitted(claim, &running)(ctx, tx); err != nil {
				t.Fatalf("mark %s committed: %v", upload.key, err)
			}
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the upload of %s: %v", upload.name, err)
	}
	if upload.answered {
		if _, err := database.Pool.Exec(ctx, `
			update request_keys set status = $4, headers = $5, response = $6, leased_at = null
			where login = $1 and idempotency_key = $2 and attempt = $3 and status is null
		`, claim.login, claim.key, claim.attempt, http.StatusCreated, map[string][]string{"Content-Type": {"application/json"}},
			fmt.Appendf(nil, `{"artifact":{"id":%q},"version":{"number":%d}}`, artifact, version)); err != nil {
			t.Fatalf("store %s's answer: %v", upload.key, err)
		}
	}
	return artifact, version
}

// uploadKeyLine is a request key row, or its copy, as a line a failure can print: the version its
// copy names, then the row's own columns.
func uploadKeyLine(artifact string, version int, login, key, digest, method, path string, attempt int,
	committed, created time.Time, status *int, headers *string, response []byte, recovery string) string {
	answer := "no answer"
	if status != nil {
		answer = fmt.Sprintf("status=%d headers=%v response=%q", *status, *headers, response)
	}
	return fmt.Sprintf("%s v%d | %s %s %s %s %s attempt=%d committed=%s created=%s %s recovery=%s",
		artifact, version, login, key, digest, method, path, attempt,
		committed.UTC().Format(time.RFC3339Nano), created.UTC().Format(time.RFC3339Nano), answer, recovery)
}

// uploadKeyCopy is the copy that the retention of version of artifact makes of key's row, read from
// that row now.
func uploadKeyCopy(t *testing.T, database *store.Store, key, artifact string, version int) string {
	t.Helper()
	var login, digest, method, path, recovery string
	var attempt int
	var committed, created time.Time
	var status *int
	var headers *string
	var response []byte
	if err := database.Pool.QueryRow(context.Background(), `
		select login, request_digest, method, path, attempt, committed_at, created_at, status, headers::text, response, recovery::text
		from request_keys where idempotency_key = $1
	`, key).Scan(&login, &digest, &method, &path, &attempt, &committed, &created, &status, &headers, &response, &recovery); err != nil {
		t.Fatalf("read key %s: %v", key, err)
	}
	return uploadKeyLine(artifact, version, login, key, digest, method, path, attempt, committed, created, status, headers, response, recovery)
}

func requireRetainedUploadKeys(t *testing.T, database *store.Store, after string, want []string) {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select artifact_id::text, version_number, login, idempotency_key, request_digest, method, path, attempt,
		       committed_at, created_at, status, headers::text, response, recovery::text
		from capture_retention_request_keys order by id
	`)
	if err != nil {
		t.Fatalf("read the retained keys: %v", err)
	}
	got := []string{}
	var artifact, login, key, digest, method, path, recovery string
	var version, attempt int
	var committed, created time.Time
	var status *int
	var headers *string
	var response []byte
	if _, err := pgx.ForEachRow(rows, []any{&artifact, &version, &login, &key, &digest, &method, &path, &attempt,
		&committed, &created, &status, &headers, &response, &recovery}, func() error {
		got = append(got, uploadKeyLine(artifact, version, login, key, digest, method, path, attempt, committed, created, status, headers, response, recovery))
		return nil
	}); err != nil {
		t.Fatalf("read the retained keys: %v", err)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("the keys retained after %s:\n got %q\nwant %q", after, got, want)
	}
}

// A keyed Markdown upload that the build before capture committed holds the version it wrote,
// which has no source, as its key's recovery point ({artifact_id, version}), committed with that
// version, which binds the upload to it. While that version needs history, each delete of this
// build that expires the key copies it first, with its route, attempt, commit and creation times
// and its answer where one was stored: the sweep of the keys past their window, a lost answer and
// a kept one, and the claim of a repeat that finds its key past the window. No copy answers a
// repeat: past the window this build runs the upload again. A key taken again under the same
// primary key holds a new row, whose own expiry is copied as a row of its own, and the earlier copy
// stays as it was. A key whose point was never committed, a key holding an answer and no point, a
// comment's key and an unkeyed upload leave no copy.
func TestAnExpiredUploadKeyIsRetainedForItsVersionAndNeverAnswersARepeat(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database, _ := newTestServer(t, testServerOptions{files: filestest.NewMemory()})
	issue := createArtifactIssue(t, handler)
	path := "/api/v1/issues/" + issue.Key + "/artifacts"
	repeat := func(upload predecessorUpload) {
		t.Helper()
		sent := sendNamedUpload(t, handler, path, upload.key, upload.name, "text/markdown", []byte(upload.markdown))
		if sent.Code != http.StatusCreated || replayed(sent.ResponseRecorder) {
			t.Fatalf("a repeat of %s under %s past its window: status=%d replayed=%v body=%s, want the upload run again",
				upload.name, upload.key, sent.Code, replayed(sent.ResponseRecorder), sent.Body.String())
		}
	}
	sweep := func() {
		t.Helper()
		if err := sweepRequestKeys(ctx, database.Pool); err != nil {
			t.Fatalf("sweep the keys: %v", err)
		}
	}

	reused := predecessorUpload{key: "reused-upload", name: "reused.md", markdown: "# Reused\n", committed: true}
	swept := predecessorUpload{key: "swept-upload", name: "swept.md", markdown: "# Swept\n", committed: true, answered: true}
	reusedDocument, firstVersion := writeAsPredecessor(t, database, issue.Key, reused)
	sweptDocument, sweptVersion := writeAsPredecessor(t, database, issue.Key, swept)
	ageRequestKey(t, database, reused.key)
	ageRequestKey(t, database, swept.key)
	want := []string{
		uploadKeyCopy(t, database, reused.key, reusedDocument, firstVersion),
		uploadKeyCopy(t, database, swept.key, sweptDocument, sweptVersion),
	}
	sweep()
	requireRetainedUploadKeys(t, database, "the sweep of a key whose answer was lost and of one whose answer was kept", want)
	repeat(swept)
	requireRetainedUploadKeys(t, database, "a repeat of the swept upload", want)

	reused.answered = true
	_, secondVersion := writeAsPredecessor(t, database, issue.Key, reused)
	ageRequestKey(t, database, reused.key)
	want = append(want, uploadKeyCopy(t, database, reused.key, reusedDocument, secondVersion))
	repeat(reused)
	requireRetainedUploadKeys(t, database, "a repeat's claim of the key the build before took again", want)

	writeAsPredecessor(t, database, issue.Key, predecessorUpload{key: "uncommitted-upload", name: "uncommitted.md", markdown: "# Uncommitted\n"})
	writeAsPredecessor(t, database, issue.Key, predecessorUpload{name: "unkeyed.md", markdown: "# Unkeyed\n"})
	if created := keyedRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "TEST", "title": "Answered alone",
	}, "alice", "issue-create"); created.Code != http.StatusCreated {
		t.Fatalf("create an issue under a key: status=%d body=%s", created.Code, created.Body.String())
	}
	if commented := keyedRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]string{
		"body": "A comment's own recovery point",
	}, "alice", "comment-create"); commented.Code != http.StatusCreated {
		t.Fatalf("comment under a key: status=%d body=%s", commented.Code, commented.Body.String())
	}
	for _, key := range []string{"uncommitted-upload", "issue-create", "comment-create"} {
		ageRequestKey(t, database, key)
	}
	sweep()
	requireRetainedUploadKeys(t, database, "the sweep of keys that bind no upload to a version", want)
	if left := countRequestKeys(t, database); left != 2 {
		t.Fatalf("%d keys left after the sweeps, want the two repeats' keys, inside their window", left)
	}
}
