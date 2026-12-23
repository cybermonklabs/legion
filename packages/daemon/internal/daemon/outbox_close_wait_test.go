package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// closeWaitBoard is outboxDispatch holding the issue's close-wait.md as Dispatch holds a
// document: none until the first upload, then each version, each with its own token. An upload
// that names the standing token, or names none where no document stands, writes a version. One
// that names another token is refused 409 PRECONDITION_FAILED with the standing token, or with
// none where no document stands. One that names no token over a standing document is written and
// counted in unguarded, as Dispatch counts each unguarded replacement. editsAfterRead is how many
// of the next token reads are each followed by a person's edit of the document, which moves its
// token before the upload that read meant to name it. tokenErr and uploadErr are what a read of
// the token and an upload answer in place of all that, tokenErr once the next tokenErrAfter reads
// have answered as usual. filedAs, where set, is the slug an upload answers in place of
// close-wait.md's, as Dispatch answers a document it filed under another. onUpload, where set,
// runs after each version the board writes, as a change of the record made while that upload
// ran. deletes is the document's count of deletes, as a delete and a restore
// leave it: a token read answers it, and an upload that names a lower count, or none, which
// Dispatch reads as 0, is refused 409 DOCUMENT_DELETED_SINCE_READ, as Dispatch refuses a write made
// at a count a delete moved past. deletesAfterRead is how many of the next token reads are each
// followed by a delete and a restore of the document, which raise its count of deletes past the
// count that read gave.
type closeWaitBoard struct {
	*outboxDispatch
	mu               sync.Mutex
	versions         []string
	uploads          []closeWaitUpload
	unguarded        int
	editsAfterRead   int
	deletesAfterRead int
	tokenErr         error
	tokenErrAfter    int
	uploadErr        error
	filedAs          string
	onUpload         func()
	deletes          int64
}

// closeWaitUpload is one upload of close-wait.md: the token it named, "" for none, the count of
// deletes it named, "" for none, and the markdown it carried.
type closeWaitUpload struct {
	token, deleteCount, content string
}

// closeWaitToken is the whole-document token of version n of the board's document.
func closeWaitToken(n int) string { return fmt.Sprintf("sha256:%064d", n) }

func (d *closeWaitBoard) ArtifactToken(_ context.Context, key, slug string) (dispatch.DocumentToken, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if slug != record.CloseWaitDocumentSlug {
		return dispatch.DocumentToken{}, fmt.Errorf("a token read of %s's document %s, want %s", key, slug, record.CloseWaitDocumentSlug)
	}
	if d.tokenErr != nil {
		if d.tokenErrAfter == 0 {
			return dispatch.DocumentToken{}, d.tokenErr
		}
		d.tokenErrAfter--
	}
	if len(d.versions) == 0 {
		return dispatch.DocumentToken{}, fmt.Errorf("%w: %w", dispatch.ErrDocumentNotFound,
			&dispatch.Error{Status: http.StatusNotFound, Code: dispatch.ArtifactNotFound, Message: `document "close-wait-md" not found by slug`})
	}
	deletes := d.deletes
	read := dispatch.DocumentToken{Token: closeWaitToken(len(d.versions)), Version: len(d.versions), DeleteCount: &deletes}
	if d.editsAfterRead > 0 {
		d.editsAfterRead--
		d.versions = append(d.versions, "A person's edit.\n")
	}
	if d.deletesAfterRead > 0 {
		d.deletesAfterRead--
		d.deletes++
	}
	return read, nil
}

func (d *closeWaitBoard) UploadArtifactOver(_ context.Context, key, name, content string, over dispatch.DocumentToken) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if name != record.CloseWaitDocumentName {
		return "", fmt.Errorf("an upload of %s's document %s, want %s", key, name, record.CloseWaitDocumentName)
	}
	token, count := over.Token, ""
	if over.DeleteCount != nil {
		count = strconv.FormatInt(*over.DeleteCount, 10)
	}
	d.uploads = append(d.uploads, closeWaitUpload{token: token, deleteCount: count, content: content})
	if d.uploadErr != nil {
		return "", d.uploadErr
	}
	standing := ""
	if len(d.versions) > 0 {
		standing = closeWaitToken(len(d.versions))
	}
	if made := over.DeleteCount; standing != "" && (made == nil && d.deletes > 0 || made != nil && *made < d.deletes) {
		return "", &dispatch.Error{Status: http.StatusConflict, Code: "DOCUMENT_DELETED_SINCE_READ", Message: "the document was deleted since this write's read"}
	}
	switch {
	case token == "" && standing != "":
		d.unguarded++
	case token != standing:
		return "", &dispatch.StaleDocument{Current: standing,
			Err: &dispatch.Error{Status: http.StatusConflict, Code: "PRECONDITION_FAILED", Message: "document upload precondition failed"}}
	}
	d.versions = append(d.versions, content)
	if d.onUpload != nil {
		d.onUpload()
	}
	if d.filedAs != "" {
		return d.filedAs, nil
	}
	return record.CloseWaitDocumentSlug, nil
}

// waitingIssue is LEGION-208 standing in verifying since its merge, its row holding wait as its
// stored wait.
func waitingIssue(t *testing.T, since time.Time, wait record.StoredWait) record.Issue {
	t.Helper()
	if !wait.Entered.IsZero() && wait.EnteredGeneration == 0 {
		wait.EnteredGeneration = 3
	}
	stored, err := json.Marshal(wait)
	if err != nil {
		t.Fatalf("encode the stored wait: %v", err)
	}
	return record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-208", Title: "Workflow", Phase: phase.Verifying, Generation: 3, Status: "testing", Rank: "U",
		CloseWaitSince: &since, CloseWait: stored}
}

// The close_wait_publish row writes close-wait.md over the token it read just before: its first
// write names no token, since no document stands, and a later write names the token of the version
// it read and the count of deletes that read gave, so a write after the document was deleted and
// restored is taken at the raised count. It renders the wait the issue's row holds when the row
// runs, not the one it held when the row was queued, so a row that stands while the wait changes
// writes the newest wait. A person's edit between the read and the write is refused with the token
// that stands, and the row writes once more over it at the same count, replacing the edit and
// logging that it did. A delete and a restore between the read and the write are refused with
// DOCUMENT_DELETED_SINCE_READ, and the row reads the token and the count again and writes once
// more at the raised count; an outage on that read fails the run. No write replaces the document
// unguarded. A permanent refusal and a closed issue's ISSUE_CLOSED finish the row, each logged,
// and an outage fails it, so the row runs again.
func TestTheCloseWaitDocumentIsWrittenOverItsToken(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	since := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	entered := since.Add(time.Minute)
	first := record.StoredWait{Entered: entered, Checks: []record.WaitCheck{
		{ID: "c-close", When: "after_merge", Answer: "no", Reason: "no_result", Since: entered}}}
	second := record.StoredWait{Entered: entered, Checks: []record.WaitCheck{
		{ID: "c-close", When: "after_merge", Answer: "unknown", Reason: "pass_and_fail", Since: entered.Add(time.Hour)}}}
	third := record.StoredWait{Entered: entered, Unread: &record.WaitUnread{Cause: "a read before the newest entry into verifying", Since: entered}}
	render := func(wait record.StoredWait) string {
		t.Helper()
		content, err := record.CloseWaitDocument(waitingIssue(t, since, wait))
		if err != nil {
			t.Fatalf("render the stored wait: %v", err)
		}
		return content
	}
	if render(first) == render(second) || render(second) == render(third) {
		t.Fatal("two stored waits render one document, so this test cannot tell which wait a row wrote")
	}
	putOutboxIssue(t, pool, records, waitingIssue(t, since, first))
	board := &closeWaitBoard{outboxDispatch: &outboxDispatch{}}
	var logs bytes.Buffer
	runner := &outbox{log: slog.New(slog.NewJSONHandler(&logs, nil)), pool: pool, records: records, dispatch: board, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	run := func() error {
		t.Helper()
		row := mustOutboxRow(t, "LEGION-208", record.CloseWaitPublish{Generation: 3}, time.Now())
		row.ID = 71
		return runner.execute(context.Background(), row)
	}

	if err := run(); err != nil {
		t.Fatalf("the first write: %v", err)
	}
	if want := []closeWaitUpload{{token: "", content: render(first)}}; !slices.Equal(board.uploads, want) {
		t.Fatalf("uploads = %+v, want the first wait written once, naming no token", board.uploads)
	}

	// The row is queued while the record holds the second wait, and the record holds the third
	// when it runs. The document was deleted and restored in between, which raised its count of
	// deletes to 1.
	putOutboxIssue(t, pool, records, waitingIssue(t, since, second))
	queued := mustOutboxRow(t, "LEGION-208", record.CloseWaitPublish{Generation: 3}, time.Now())
	queued.ID = 72
	putOutboxIssue(t, pool, records, waitingIssue(t, since, third))
	board.deletes = 1
	if err := runner.execute(context.Background(), queued); err != nil {
		t.Fatalf("the later write: %v", err)
	}
	if got, want := board.uploads[len(board.uploads)-1], (closeWaitUpload{token: closeWaitToken(1), deleteCount: "1", content: render(third)}); got != want || board.unguarded != 0 {
		t.Fatalf("the later write = %+v, with %d unguarded replacements; want the wait the record held when the row ran, over the token of version 1 at count 1",
			got, board.unguarded)
	}

	board.editsAfterRead = 1
	if err := run(); err != nil {
		t.Fatalf("the write over a person's edit: %v", err)
	}
	if got, want := board.uploads[len(board.uploads)-2:], []closeWaitUpload{{token: closeWaitToken(2), deleteCount: "1", content: render(third)},
		{token: closeWaitToken(3), deleteCount: "1", content: render(third)}}; !slices.Equal(got, want) {
		t.Fatalf("the writes over a person's edit = %+v, want the token read refused, then the write over the token that stands", got)
	}
	if lines := loggedLines(t, logs.String(), closeWaitEditReplaced); len(lines) != 1 || lines[0]["issue"] != "LEGION-208" {
		t.Fatalf("logged %v, want one line saying the edit of LEGION-208's document was replaced:\n%s", lines, logs.String())
	}
	if last := board.versions[len(board.versions)-1]; last != render(third) || len(board.versions) != 4 {
		t.Fatalf("the document's versions = %q, want the daemon's wait standing over the person's edit", board.versions)
	}

	// A delete and a restore between the row's read and its write raise the count to 2.
	board.deletesAfterRead = 1
	if err := run(); err != nil {
		t.Fatalf("the write after a delete since its read: %v", err)
	}
	if got, want := board.uploads[len(board.uploads)-2:], []closeWaitUpload{{token: closeWaitToken(4), deleteCount: "1", content: render(third)},
		{token: closeWaitToken(4), deleteCount: "2", content: render(third)}}; !slices.Equal(got, want) {
		t.Fatalf("the writes after a delete since the read = %+v, want the read's count refused, then the write at the count read again", got)
	}
	if last := board.versions[len(board.versions)-1]; last != render(third) || len(board.versions) != 5 {
		t.Fatalf("the document's versions = %q, want the daemon's wait written once more after the delete", board.versions)
	}

	// The read again after a delete since the read meets an outage: the run fails, so the row runs
	// again and reads afresh, rather than finishing on the refusal that read was to answer.
	board.deletesAfterRead = 1
	board.tokenErr, board.tokenErrAfter = &dispatch.Error{Status: http.StatusServiceUnavailable, Code: "UNAVAILABLE", Message: "Dispatch is down"}, 1
	if err := run(); err == nil || permanentRefusal(queued, err) {
		t.Fatalf("an outage on the read again after a delete since the read = %v, want a failure the row runs again on", err)
	}
	board.tokenErr = nil
	if got, want := board.uploads[len(board.uploads)-1], (closeWaitUpload{token: closeWaitToken(5), deleteCount: "2", content: render(third)}); got != want || len(board.versions) != 5 {
		t.Fatalf("the last write = %+v with %d versions, want the read's count refused and nothing written", got, len(board.versions))
	}

	for _, tc := range []struct {
		name string
		err  error
	}{
		{name: "a refusal Dispatch makes every time", err: &dispatch.Error{Status: http.StatusRequestEntityTooLarge, Code: "CAP_EXCEEDED", Message: "a markdown document is at most 1 MiB"}},
		{name: "a closed issue", err: &dispatch.Error{Status: http.StatusConflict, Code: "ISSUE_CLOSED", Message: "issue is closed"}},
	} {
		logs.Reset()
		board.uploadErr = tc.err
		if err := run(); err != nil {
			t.Fatalf("%s = %v, want the row finished", tc.name, err)
		}
		if lines := loggedLines(t, logs.String(), closeWaitRefused); len(lines) != 1 || lines[0]["issue"] != "LEGION-208" {
			t.Fatalf("%s logged %v, want one line naming the issue:\n%s", tc.name, lines, logs.String())
		}
	}
	board.uploadErr = &dispatch.Error{Status: http.StatusServiceUnavailable, Code: "UNAVAILABLE", Message: "Dispatch is down"}
	queued.ID = 73
	if err := runner.execute(context.Background(), queued); err == nil || permanentRefusal(queued, err) {
		t.Fatalf("an outage = %v, want a failure the row runs again on", err)
	}
	board.uploadErr = nil
	board.tokenErr = &dispatch.Error{Status: http.StatusServiceUnavailable, Code: "UNAVAILABLE", Message: "Dispatch is down"}
	uploads := len(board.uploads)
	if err := runner.execute(context.Background(), queued); err == nil || len(board.uploads) != uploads {
		t.Fatalf("a failed token read = %v after %d uploads, want a failure and no upload", err, len(board.uploads)-uploads)
	}
	if board.unguarded != 0 {
		t.Fatalf("%d uploads replaced the document unguarded, want none: each later write names the token it read", board.unguarded)
	}
}

// A write of close-wait.md that retrying cannot fix finishes the row, so it no longer holds the
// issue's status writes behind it — the close's done among them, which waits for the version of
// the close. An upload Dispatch files under another slug is filed so on every attempt, and the
// next token read by close-wait.md's slug finds nothing, so it finishes at the first attempt. A
// stale refusal that names no version may be a move a fresh read sees, so it runs again until
// closeWaitStaleAttempts and finishes there. Each finish logs one line naming the issue. The
// control is the same stale refusal on an earlier attempt, which the row runs again on.
func TestACloseWaitWriteThatRetryingCannotFixFinishesTheRow(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	since := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	putOutboxIssue(t, pool, records, waitingIssue(t, since, record.StoredWait{Entered: since.Add(time.Minute)}))
	staleNamingNone := &dispatch.StaleDocument{Err: &dispatch.Error{Status: http.StatusConflict, Code: "PRECONDITION_FAILED", Message: "document upload precondition failed"}}
	for _, tc := range []struct {
		name     string
		board    func() *closeWaitBoard
		attempts int
		finishes bool
	}{
		{name: "filed under another slug", board: func() *closeWaitBoard {
			return &closeWaitBoard{outboxDispatch: &outboxDispatch{}, filedAs: "close-wait-md-2"}
		}, finishes: true},
		{name: "a stale refusal naming no version, at the bound", board: func() *closeWaitBoard {
			return &closeWaitBoard{outboxDispatch: &outboxDispatch{}, uploadErr: staleNamingNone}
		}, attempts: closeWaitStaleAttempts, finishes: true},
		{name: "control: the same refusal before the bound", board: func() *closeWaitBoard {
			return &closeWaitBoard{outboxDispatch: &outboxDispatch{}, uploadErr: staleNamingNone}
		}, attempts: closeWaitStaleAttempts - 1},
	} {
		var logs bytes.Buffer
		runner := &outbox{log: slog.New(slog.NewJSONHandler(&logs, nil)), pool: pool, records: records, dispatch: tc.board(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
		row := mustOutboxRow(t, "LEGION-208", record.CloseWaitPublish{Generation: 3}, time.Now())
		row.ID, row.Attempts = 81, tc.attempts
		err := runner.execute(context.Background(), row)
		lines := loggedLines(t, logs.String(), closeWaitUnwritable)
		if !tc.finishes {
			if err == nil || len(lines) != 0 {
				t.Fatalf("%s = %v with %v logged, want a failure the row runs again on and nothing logged", tc.name, err, lines)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%s = %v, want the row finished: retrying cannot write the document", tc.name, err)
		}
		if len(lines) != 1 || lines[0]["issue"] != "LEGION-208" {
			t.Fatalf("%s logged %v, want one line naming the issue:\n%s", tc.name, lines, logs.String())
		}
	}
}

// A withdrawal is said in the version of close-wait.md the row uploads with it: once that upload
// succeeds the stored wait holds the withdrawal no more (record.Store.ClearWaitShown), so the
// next version does not say it again. A withdrawal made while the row uploads is not in the version
// it uploads, so the stored wait keeps it for the next one, and a version Dispatch refuses clears
// nothing.
func TestAVersionThatShowsAWithdrawalClearsIt(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	since := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	entered := since.Add(time.Minute)
	first := record.WaitWithdrawal{ID: 3, Text: "the retry never stops", Reason: "same as defect 5", At: entered.Add(time.Hour)}
	second := record.WaitWithdrawal{ID: 4, Text: "the log names no issue", Reason: "fixed by the retro", At: entered.Add(2 * time.Hour)}
	wait := func(withdrawn ...record.WaitWithdrawal) record.StoredWait {
		return record.StoredWait{Entered: entered, Withdrawn: withdrawn,
			Defects: []record.WaitReason{{ID: 5, Kind: record.DefectKindDefect, Text: "the cache never expires", Since: entered}}}
	}
	withdrawnNow := func() []int64 {
		t.Helper()
		var ids []int64
		if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
			issue, err := records.Issue(ctx, tx, "LEGION-208")
			if err != nil {
				return err
			}
			var stored record.StoredWait
			if err := json.Unmarshal(issue.CloseWait, &stored); err != nil {
				return err
			}
			for _, withdrawn := range stored.Withdrawn {
				ids = append(ids, withdrawn.ID)
			}
			return nil
		}); err != nil {
			t.Fatalf("read the stored wait: %v", err)
		}
		return ids
	}
	putOutboxIssue(t, pool, records, waitingIssue(t, since, wait(first)))
	board := &closeWaitBoard{outboxDispatch: &outboxDispatch{}}
	runner := &outbox{log: slog.New(slog.NewTextHandler(io.Discard, nil)), pool: pool, records: records, dispatch: board, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	run := func(id int64) error {
		t.Helper()
		row := mustOutboxRow(t, "LEGION-208", record.CloseWaitPublish{Generation: 3}, time.Now())
		row.ID = id
		return runner.execute(context.Background(), row)
	}

	// The second withdrawal lands while the version holding the first uploads.
	board.onUpload = func() { putOutboxIssue(t, pool, records, waitingIssue(t, since, wait(first, second))) }
	if err := run(81); err != nil {
		t.Fatalf("the first write: %v", err)
	}
	board.onUpload = nil
	if got := board.versions[len(board.versions)-1]; !strings.Contains(got, first.Reason) || strings.Contains(got, second.Reason) {
		t.Fatalf("the first version = %q, want the first withdrawal alone", got)
	}
	if got := withdrawnNow(); !slices.Equal(got, []int64{second.ID}) {
		t.Fatalf("withdrawals in the stored wait after the first write = %v, want only %d, which no version showed yet", got, second.ID)
	}

	board.uploadErr = &dispatch.Error{Status: http.StatusRequestEntityTooLarge, Code: "CAP_EXCEEDED", Message: "a markdown document is at most 1 MiB"}
	if err := run(82); err != nil {
		t.Fatalf("a refused write = %v, want the row finished", err)
	}
	board.uploadErr = nil
	if got := withdrawnNow(); !slices.Equal(got, []int64{second.ID}) {
		t.Fatalf("withdrawals after a refused write = %v, want %d kept", got, second.ID)
	}

	if err := run(83); err != nil {
		t.Fatalf("the second write: %v", err)
	}
	if got := board.versions[len(board.versions)-1]; !strings.Contains(got, second.Reason) || strings.Contains(got, first.Reason) {
		t.Fatalf("the second version = %q, want the second withdrawal alone", got)
	}
	if got := withdrawnNow(); len(got) != 0 {
		t.Fatalf("withdrawals after the second write = %v, want none", got)
	}
}
