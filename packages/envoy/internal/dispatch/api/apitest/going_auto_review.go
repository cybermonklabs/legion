//go:build testhooks

package apitest

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
)

type AutoReviewJudge struct {
	Mu       sync.Mutex
	Asked    []string
	Answers  map[string]string
	Listener *AutoReviewListener
}

// autoReviewListener is an Envoy listener whose sessions subscribe to every event of the issues
// watch names, in both topic forms. It answers a read of who listens on a subject
// (envoy.Client.ListInterests) with the session that watches the issue the subject names, a list
// of sessions with none, and any other request with 404.
type AutoReviewListener struct {
	Mu       sync.Mutex
	Watched  map[string]string
	Subjects []string
}

func (l *AutoReviewListener) Watch(issue, session string) {
	l.Mu.Lock()
	defer l.Mu.Unlock()
	l.Watched[issue] = session
}

func (l *AutoReviewListener) Asked() []string {
	l.Mu.Lock()
	defer l.Mu.Unlock()
	return slices.Clone(l.Subjects)
}

func (j *AutoReviewJudge) Questions() []string {
	j.Mu.Lock()
	defer j.Mu.Unlock()
	return slices.Sorted(slices.Values(j.Asked))
}

type AutoReviewed struct {
	Path    string
	Client  agentwire.Client
	Request agentwire.CallRequest
	Answer  agentwire.PlanAnswer
}

func RequireCreated(t *testing.T, res *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	t.Helper()
	RequireCommandStatus(t, "start the run", res, http.StatusCreated)
	return res
}

func (r AutoReviewed) Released() []int {
	var rows []int
	for _, run := range r.Answer.Run {
		rows = append(rows, run.Row)
	}
	return rows
}

func (r AutoReviewed) Write(t *testing.T, index int) error {
	t.Helper()
	run := r.Answer.Run[index]
	answer, err := r.Client.Call(t.Context(), agentwire.CallRequest{Run: r.Request.Run, LeaseToken: r.Request.LeaseToken,
		Step: 2 + index, Call: 1, Kind: agentwire.KindRoute, Tool: run.Tool, Arguments: run.Arguments, Row: &run.PlanRow})
	if err == nil && answer.Status/100 != 2 {
		t.Fatalf("write row %d: HTTP %d %s", run.Row, answer.Status, answer.Body)
	}
	return err
}

func AutoReviewRename(t *testing.T, issue, title string, needs ...int) agentwire.PlanChange {
	t.Helper()
	return E4Rename(t, issue, title, needs...)
}

func ReviewOf(t *testing.T, row goingplan.Row) goingplan.RowReview {
	t.Helper()
	if row.Review == nil {
		t.Fatalf("change %d of a plan in Auto-review holds no review", row.Number+1)
	}
	return *row.Review
}
