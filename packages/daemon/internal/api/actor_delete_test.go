package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

type treeOnlyReleaser struct{}

func (treeOnlyReleaser) CleanupTree(context.Context, string) error { return nil }

type actorDeleterFake struct {
	treeOnlyReleaser
	err   error
	mu    sync.Mutex
	asked []string
}

func (f *actorDeleterFake) DeleteRescuedIssueActor(_ context.Context, issue string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, issue)
	return f.err
}

func (f *actorDeleterFake) askedIssues() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.asked...)
}

func actorDelete(t *testing.T, releaser interface {
	CleanupTree(context.Context, string) error
}, bearer, body string) *httptest.ResponseRecorder {
	t.Helper()
	server := NewServer("127.0.0.1", 0, Options{
		OperatorToken:   testOperatorToken,
		DispatchProject: testDispatchProject,
		Releaser:        releaser,
		Log:             slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	request := httptest.NewRequest(http.MethodPost, OperatorActorDeleteRoute, strings.NewReader(body))
	if bearer != "" {
		request.Header.Set("Authorization", "Bearer "+bearer)
	}
	reply := httptest.NewRecorder()
	server.Handler.ServeHTTP(reply, request)
	return reply
}

// TestOperatorActorDeleteAnswers checks each answer of the operator delete route. Its 404 case names
// the wording the route serves for an issue with no live actor record ("holds no live actor record",
// "has no actor of it to delete"). Its control is the old sentence, "this daemon runs no actor of KEY
// and holds no volume of one: check the key", which names the key and "check the key" and fails here.
func TestOperatorActorDeleteAnswers(t *testing.T) {
	t.Parallel()
	held := &runtime.ActorHeldError{Issue: "LEGION-7", Keys: []string{"report-a", "report-b"}, Unread: []string{"request-c"}}
	for _, tc := range []struct {
		name     string
		err      error
		body     string
		bearer   string
		treeOnly bool
		status   int
		code     string
		asked    bool
		holds    []string
	}{
		{name: "a rescued issue's actor is deleted", body: `{"issue":"LEGION-7","rescued":true}`, status: http.StatusOK, asked: true},
		{name: "a held actor is refused 409 with its keys", err: held, body: `{"issue":"LEGION-7","rescued":true}`,
			status: http.StatusConflict, code: ActorDeleteHeld, asked: true, holds: []string{"report-a", "report-b", "request-c"}},
		{name: "a wrapped held actor is refused 409 too", err: fmt.Errorf("read the saved list: %w", held),
			body: `{"issue":"LEGION-7","rescued":true}`, status: http.StatusConflict, code: ActorDeleteHeld, asked: true,
			holds: []string{"report-a", "report-b", "request-c"}},
		{name: "another failure is 500", err: errors.New("substrate said no"), body: `{"issue":"LEGION-7","rescued":true}`,
			status: http.StatusInternalServerError, code: ActorDeleteFailed, asked: true, holds: []string{"substrate said no"}},
		{name: "an issue with no actor is refused 404", err: fmt.Errorf("find LEGION-7's actor: %w", runtime.ErrNoActor),
			body: `{"issue":"LEGION-7","rescued":true}`, status: http.StatusNotFound, code: ActorDeleteNone, asked: true,
			holds: []string{"this daemon holds no live actor record of LEGION-7", "so it has no actor of it to delete", "check the key"}},
		{name: "an issue of another project is refused 404 and asks no runtime", body: `{"issue":"WIDGETS-21","rescued":true}`,
			status: http.StatusNotFound, code: ActorDeleteNone, holds: []string{"WIDGETS-21", "another project", testDispatchProject}},
		{name: "a runtime with no actors is 501", treeOnly: true, body: `{"issue":"LEGION-7","rescued":true}`,
			status: http.StatusNotImplemented, code: ActorDeleteUnsupported},
		{name: "rescued false is refused", body: `{"issue":"LEGION-7","rescued":false}`, status: http.StatusBadRequest, code: ActorDeleteNotRescued},
		{name: "a missing rescued is refused", body: `{"issue":"LEGION-7"}`, status: http.StatusBadRequest, code: ActorDeleteNotRescued},
		{name: "a key that is not an issue's is refused", body: `{"issue":"not a key","rescued":true}`, status: http.StatusBadRequest, code: ActorDeleteInvalid},
		{name: "an unknown field is refused", body: `{"issue":"LEGION-7","rescued":true,"force":true}`, status: http.StatusBadRequest},
		{name: "no operator bearer is refused", bearer: "-", body: `{"issue":"LEGION-7","rescued":true}`, status: http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fake := &actorDeleterFake{err: tc.err}
			var releaser interface {
				CleanupTree(context.Context, string) error
			} = fake
			if tc.treeOnly {
				releaser = treeOnlyReleaser{}
			}
			bearer := testOperatorToken
			if tc.bearer == "-" {
				bearer = ""
			}
			reply := actorDelete(t, releaser, bearer, tc.body)
			switch {
			case tc.status == http.StatusOK:
				if reply.Code != http.StatusOK {
					t.Fatalf("status = %d, want 200; body %s", reply.Code, reply.Body)
				}
				var answer OperatorActorDeleteResponse
				decodeInto(t, reply, &answer)
				if answer != (OperatorActorDeleteResponse{Issue: "LEGION-7", Deleted: true}) {
					t.Fatalf("answer = %+v, want LEGION-7 deleted", answer)
				}
			case tc.status == http.StatusForbidden:
				wantRefusal(t, reply, http.StatusForbidden, invalidOperatorToken)
			case tc.code == "":
				if reply.Code != tc.status {
					t.Fatalf("status = %d, want %d; body %s", reply.Code, tc.status, reply.Body)
				}
			default:
				sentence := refused(t, reply, tc.status, tc.code)
				for _, want := range tc.holds {
					if !strings.Contains(sentence, want) {
						t.Fatalf("refusal %q does not name %q", sentence, want)
					}
				}
			}
			asked := fake.askedIssues()
			switch {
			case tc.asked && (len(asked) != 1 || asked[0] != "LEGION-7"):
				t.Fatalf("the runtime was asked %v, want LEGION-7 once", asked)
			case !tc.asked && len(asked) != 0:
				t.Fatalf("the runtime was asked %v for a refused delete, want no call", asked)
			}
		})
	}
}
