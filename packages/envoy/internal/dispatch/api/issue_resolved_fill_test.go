package api

import (
	"bytes"
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault), which RunIssueResolvedFill writes its error lines to.
func TestRunIssueResolvedFillStopsWhenItsProgressRowIsGone(t *testing.T) {
	fillStopsWhenProgressGone(t, "delete from issue_resolved_fill", "RunIssueResolvedFill", &store.IssueResolvedFill)
}

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault), which RunIssueResolvedFill writes its error lines to.
func TestRunIssueResolvedFillStopsWhenItsProgressTableIsGone(t *testing.T) {
	fillStopsWhenProgressGone(t, "drop table issue_resolved_fill", "RunIssueResolvedFill", &store.IssueResolvedFill)
}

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
	general, generalTrace := newGeneralListingServer(t, corpus.database)
	target := "/api/v1/issues?advances=" + corpus.priorities[0]
	first, _ := listingRequest(t, handler, trace, target)
	want := first.Body.Bytes()
	oracle, _ := listingRequest(t, general, generalTrace, target)
	if !bytes.Equal(want, oracle.Body.Bytes()) {
		t.Fatalf("%s answered other bytes than the general statement before the fill", target)
	}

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
		response, _ := listingRequest(t, handler, trace, target)
		reads++
		if !bytes.Equal(response.Body.Bytes(), want) {
			t.Fatalf("%s answered other bytes during the fill, after %d reads", target, reads)
		}
	}
	reader := served.requestContext(withRequestViewer(ctx, model.BrowserActor("alice")))
	if !testwait.Until(t, "the server to read the fill of issue_resolved done", func() (bool, bool) {
		done := served.issueResolvedFilled(reader)
		return done, done
	}) {
		t.Fatalf("the server does not read the fill of issue_resolved done after it finished")
	}
	response, _ := listingRequest(t, handler, trace, target)
	if !bytes.Equal(response.Body.Bytes(), want) {
		t.Fatalf("%s answered other bytes after the fill than before it", target)
	}
	oracle, _ = listingRequest(t, general, generalTrace, target)
	if !bytes.Equal(response.Body.Bytes(), oracle.Body.Bytes()) {
		t.Fatalf("%s answered other bytes than the general statement after the fill", target)
	}
	t.Logf("%s answered the same %d bytes on %d reads during the fill and after it", target, len(want), reads+2)
}
