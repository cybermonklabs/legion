//go:build testhooks

package apitest

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
)

var unshownTexts atomic.Int64

func UnshownText(text string) string {
	return text + " (" + strconv.FormatInt(unshownTexts.Add(1), 10) + ")"
}

func TableTreeIn(t *testing.T, database *store.Store, mode pmdoc.DisplayMode, text string) (json.RawMessage, bool) {
	t.Helper()
	key := texttrees.Key{Sum: pmdoc.TextSum(text), Mode: mode}
	stored, err := texttrees.New(database.Pool).ReadKeys(context.Background(), []texttrees.Key{key})
	if err != nil {
		t.Fatalf("read the stored tree of %q: %v", text, err)
	}
	tree, held := stored[key]
	return tree, held
}

func RequireAnsweredTree(t *testing.T, response *httptest.ResponseRecorder, treePath, text string) {
	t.Helper()
	got, held := ValueAt(t, response, treePath)
	if !held {
		t.Fatalf("the answer carries no %s:\n\t%s", treePath, response.Body.String())
	}
	want := SameShape(t, pmdoc.DisplayJSONWithout(text, pmdoc.DisplayLatest, nil))
	if !bytes.Equal(got, want) {
		t.Errorf("%s is\n\t%s\nwant ReadForDisplay's tree of %q\n\t%s", treePath, got, text, want)
	}
}

func CommentingIssue(t *testing.T, handler http.Handler, project, body string) string {
	t.Helper()
	issue := CreateInteractionIssue(t, handler, project, "Stored display tree reads", "A spec")
	created := DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
		map[string]any{"body": body}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create the comment: status=%d body=%s", created.Code, created.Body.String())
	}
	return issue.Key
}
