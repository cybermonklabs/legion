package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// Each read sends a batch on a transaction or, at a cut, one that prepares nothing. On a request
// pool it answers a reader of one project as it answers them on the system pool.
func TestTheBatchedReadsAnswerOnARequestPool(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	seen := rig.issue(t, brokerTestProject, "An issue that its reader sees", nil)
	unseen := rig.issue(t, privateTestProject, "An issue of another project", nil)
	asks := map[string]string{}
	for _, issue := range []string{seen, unseen} {
		asks[issue] = decodeBody[model.Ask](t, sessionRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{
			"question": "Which way for " + issue + "?", "asked_of": unlistedPerson, "actor": sessionActor(),
		})).ID
		sessionComment(t, rig.handler, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "It is urgent.", "ask_id": asks[issue]})
	}
	root := createThreadComment(t, rig.handler, seen, map[string]any{"body": "The first remark.\n\nThe second one."}, unlistedPerson).ID
	sessionComment(t, rig.handler, "/api/v1/issues/"+seen+"/comments", map[string]any{"body": "Agreed.", "reply_to": root})
	awaitBackgroundWrites(t, rig.served)
	rig.makePrivate(t)
	past := databaseCut(t, rig.database)

	who := model.Actor{Kind: "user", ID: unlistedPerson, Credential: personCredential, Proven: true}
	viewer, err := access.Resolve(t.Context(), rig.database.Pool, who)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(viewer.Sees, []string{brokerTestProject}) || access.SeesEveryRow(viewer) {
		t.Fatalf("the reader sees %+v, want %s alone", viewer, brokerTestProject)
	}
	who.Viewer = &viewer
	owner, requests := rig.deps, rig.deps
	owner.Store, requests.Store = rig.database, storetest.Request(t, rig.database)
	system, request := directServer(owner), directServer(requests)
	handled := func(handler func(*server) http.HandlerFunc, path, id string) func(context.Context, *server) string {
		return func(ctx context.Context, served *server) string {
			asked := httptest.NewRequest(http.MethodGet, path, nil).WithContext(ctx)
			asked.SetPathValue("id", id)
			response := httptest.NewRecorder()
			handler(served)(response, admitCaller(asked, resolvedCaller{actor: who, human: true}))
			if response.Code != http.StatusOK {
				t.Errorf("GET %s: %d %s", path, response.Code, response.Body)
			}
			return response.Body.String()
		}
	}
	thread := func(blocks bool) func(context.Context, *server) string {
		return func(ctx context.Context, served *server) string {
			read, of, err := served.readCommentThread(ctx, who, root, commentThreadOptions{v2: true, includeBlocks: blocks})
			if err != nil {
				t.Errorf("read the comment: %v", err)
				return ""
			}
			answer, err := json.Marshal(map[string]any{"thread": read, "blocks": of})
			if err != nil {
				t.Fatal(err)
			}
			return string(answer)
		}
	}
	clock := regexp.MustCompile(`"as_of":"[^"]*",?`)
	for _, read := range []struct {
		name    string
		answer  func(context.Context, *server) string
		holds   string
		present bool
	}{
		{"an ask", handled(func(s *server) http.HandlerFunc { return s.getAsk }, "/api/v1/asks/"+asks[seen], asks[seen]), asks[seen], false},
		{"the Inbox", handled(func(s *server) http.HandlerFunc { return s.listInbox }, "/api/v1/inbox?assignee=me", ""), asks[seen], false},
		{"the reader's threads", handled(func(s *server) http.HandlerFunc { return s.listMyReplies }, "/api/v1/me/replies?state=inbox", ""), root, true},
		{"a comment", thread(false), root, false},
		{"a comment with its blocks", thread(true), "The second one.", true},
	} {
		for when, cut := range map[string]bool{"now": false, "at a past time": true} {
			if cut && read.present {
				continue
			}
			t.Run(read.name+" "+when, func(t *testing.T) {
				held := withReadViewer(t.Context(), &lazyViewer{caller: who, viewer: viewer, held: true})
				ctx := store.WithViewer(held, store.Viewer{Person: viewer.Person, Sees: viewer.Sees})
				if cut {
					ctx = asof.WithCut(ctx, past)
				}
				want, got := clock.ReplaceAllString(read.answer(ctx, system), ""), clock.ReplaceAllString(read.answer(ctx, request), "")
				if got != want {
					t.Errorf("the request pool answers\n%s\nthe system pool\n%s", got, want)
				}
				if !strings.Contains(got, read.holds) || strings.Contains(got, asks[unseen]) || strings.Contains(got, unseen) {
					t.Errorf("the answer holds %s: %t, and it names the other project's issue: %t\n%s",
						read.holds, strings.Contains(got, read.holds), strings.Contains(got, unseen), got)
				}
			})
		}
	}
}
