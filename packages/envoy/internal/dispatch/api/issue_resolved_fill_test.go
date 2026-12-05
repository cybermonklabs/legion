package api

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"testing"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestRunIssueResolvedFillStopsWhenItsProgressRowIsGone verifies that RunIssueResolvedFill logs
// one error and exits when issue_resolved_fill has no row, rather than retrying forever.
func TestRunIssueResolvedFillStopsWhenItsProgressRowIsGone(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault), which RunIssueResolvedFill writes its error lines to.
	issueResolvedFillStopsWhenProgressGone(t, "delete from issue_resolved_fill")
}

// TestRunIssueResolvedFillStopsWhenItsProgressTableIsGone verifies the same stop when the
// issue_resolved_fill table itself is absent (SQLSTATE 42P01).
func TestRunIssueResolvedFillStopsWhenItsProgressTableIsGone(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault), which RunIssueResolvedFill writes its error lines to.
	issueResolvedFillStopsWhenProgressGone(t, "drop table issue_resolved_fill")
}

func issueResolvedFillStopsWhenProgressGone(t *testing.T, gone string) {
	t.Helper()
	ctx := context.Background()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, gone); err != nil {
		t.Fatalf("remove progress with %q: %v", gone, err)
	}
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)

	fake := clocktest.New(fillClockStart)
	fillCtx, stopFill := context.WithCancel(ctx)
	defer stopFill()
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		runIssueResolvedFillOn(fillCtx, fake, database)
	}()

	errorLines := func() []string {
		var failures []string
		for _, record := range records.Records() {
			if record.Level >= slog.LevelError {
				failures = append(failures, record.Message)
			}
		}
		return failures
	}
	stopped := testwait.Until(t, fmt.Sprintf("RunIssueResolvedFill to return after %q", gone), func() (bool, bool) {
		select {
		case <-returned:
			return true, true
		default:
			return false, len(fake.Armed()) > 0
		}
	})
	if !stopped {
		t.Fatalf("RunIssueResolvedFill armed a retry at %v after %q instead of stopping; errors=%v",
			fake.Armed(), gone, errorLines())
	}
	if failures := errorLines(); len(failures) != 1 {
		t.Errorf("logged %d errors after %q, want 1: %v", len(failures), gone, failures)
	}
}

// TestAPriorityListAnswersAlikeWhileTheResolvedFillRuns holds a priority's whole list to one
// answer from before the fill of issue_resolved begins until after it has recorded itself done,
// as a deployment that boots this release serves it. Over the corpus of production's counts with
// component attachments of every kind, the test empties issue_resolved and sets the fill's record
// back to its start, which is what this release's migrations leave over issues stored before the
// triggers. The server then sends the stored text, which walks each row's chain, and keeps sending
// it while the fill runs in the background in batches, every answer the same bytes as the first;
// once the record reads done, and the server has read it again (at most an issueResolvedReread
// later), it sends the resolved text, which answers those bytes still.
func TestAPriorityListAnswersAlikeWhileTheResolvedFillRuns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	corpus := seedListCorpus(t)
	attachListCorpusComponents(t, corpus)
	if _, err := corpus.database.Pool.Exec(ctx, `delete from issue_resolved`); err != nil {
		t.Fatalf("empty issue_resolved: %v", err)
	}
	if _, err := corpus.database.Pool.Exec(ctx, `update issue_resolved_fill set cursor = '', done = false, completed_at = null, migration_xid = '0'::xid8`); err != nil {
		t.Fatalf("set the fill's record back to its start: %v", err)
	}
	trace := &speedTrace{}
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{store: corpus.database, tracer: trace, identity: headerIdentity(corpus.database)})
	target := "/api/v1/issues?advances=" + corpus.priorities[0]
	first, sent := listingRequest(t, handler, trace, target)
	if sent.sql != listIssuesStoredQuery {
		t.Fatalf("%s sent a statement that is not the stored text before the fill of issue_resolved", target)
	}
	want := first.Body.Bytes()

	filled := make(chan error, 1)
	go func() {
		_, err := corpus.database.FillIssueResolved(ctx)
		filled <- err
	}()
	reads := 0
	for done := false; !done; {
		select {
		case err := <-filled:
			if err != nil {
				t.Fatalf("fill issue_resolved: %v", err)
			}
			done = true
		default:
		}
		response, sent := listingRequest(t, handler, trace, target)
		reads++
		if sent.sql != listIssuesStoredQuery && sent.sql != listIssuesResolvedQuery {
			t.Fatalf("%s sent a statement that is neither the stored text nor the resolved one during the fill", target)
		}
		if !bytes.Equal(response.Body.Bytes(), want) {
			t.Fatalf("%s answered other bytes during the fill, after %d reads", target, reads)
		}
	}
	if !testwait.Until(t, "the server to read the fill of issue_resolved done", func() (bool, bool) {
		done := served.issueResolvedFilled(ctx)
		return done, done
	}) {
		t.Fatalf("the server does not read the fill of issue_resolved done after it finished")
	}
	response, sent := listingRequest(t, handler, trace, target)
	if sent.sql != listIssuesResolvedQuery {
		t.Fatalf("%s sent a statement that is not the resolved text after the fill of issue_resolved", target)
	}
	if !bytes.Equal(response.Body.Bytes(), want) {
		t.Fatalf("%s answered other bytes after the fill than before it", target)
	}
	t.Logf("%s answered the same %d bytes on %d reads during the fill and after it", target, len(want), reads+2)
}
