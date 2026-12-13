package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/oidc"
)

// TestTheBarReadsV2MergeBotReportsAsItsCaller calls both v2-only reads through the agent's
// authenticated call path. The answer stays the direct route's wire answer, including the
// caller's project-visibility redaction: a personal token is an agent credential, which sees the
// public projects its person sees and no private project its empty list does not name
// (access.Resolve), so alice, a full member, sees PUB's issue and bob, a restricted member no
// project names, does not, and neither token sees PRIV's issue, though alice owns PRIV. The shadow
// command's json flag changes neither the query nor that answer, and neither read requires a
// scope its direct route does not require.
func TestTheBarReadsV2MergeBotReportsAsItsCaller(t *testing.T) {
	t.Parallel()
	priority := 2
	public := mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: "PUB-7", Project: "PUB", Priority: &priority, BoardRank: "a0"}
	records := &shadowRecords{groups: []mergebot.Group{{
		Repo: shadowRepo, ID: uuid.Must(uuid.NewV7()), PassAt: shadowAt(0, 30), Size: 10, Mode: mergebot.ModePrint,
		Members: []mergebot.Member{{Number: 7, Head: "h7", Rank: public}, {Number: 9, Head: "h9", Rank: mergewindow.DeliveryRank{
			Known: true, HasIssue: true, IssueKey: "PRIV-9", Project: "PRIV", Priority: &priority, BoardRank: "a1"}}},
		LeftOut: []mergebot.LeftOut{{Number: 8, Rank: public, Reason: mergebot.LeftOutCheckNotPassed, Check: "e2e PUB-8"}},
	}}}
	handler, database, served := shadowRegisteredServer(t, records, nil, nil)
	seedPeople(t, database, "alice", "bob")
	createTestProject(t, handler, "PUB", "PRIV")
	seedExec(t, database, "PRIV made private to alice", `update projects set owner = 'alice', visibility = 'private' where key = 'PRIV'`)
	seedExec(t, database, "bob made a restricted member", `update people set member_kind = 'restricted' where email = 'bob'`)
	record := &goingServedRecord{mux: handler.(*http.ServeMux)}
	served.wrapInProcess(record.wrap)
	rig := newGoingAgentRigOver(t, goingWritesRig{mux: handler, served: served, database: database, sessions: store.NewPgSessionStore(database.Pool)}, nil)
	grants := goingGrantRig{database: database}
	query := url.Values{"repo": {shadowRepo}, "day": {shadowDay.Format(time.DateOnly)}}

	for _, tool := range []struct{ name, path string }{
		{"dispatch_merge_bot_shadow", "/api/v2/merge-bot/shadow"},
		{"dispatch_read_merge_bot_groups", "/api/v2/merge-bot/groups"},
	} {
		t.Run(tool.name, func(t *testing.T) {
			if reason, unoffered := going.UnofferedTools[tool.name]; unoffered {
				t.Fatalf("the bar does not offer %s: %s", tool.name, reason)
			}
			for _, login := range []string{"alice", "bob"} {
				t.Run(login, func(t *testing.T) {
					// A personal token with no scopes may read these routes. The run must not
					// gain a scope or another person's visibility to do so.
					token := personalTokenOwnedBy(t, database, login)
					headers := map[string]string{"Authorization": "Bearer " + token}
					direct := goingRequestTo(t, handler, http.MethodGet, tool.path+"?"+query.Encode(), nil, headers, nil)
					if direct.Code != http.StatusOK {
						t.Fatalf("the direct read: %d %s", direct.Code, direct.Body.String())
					}
					if holdsIssue := strings.Contains(direct.Body.String(), "PUB-7"); holdsIssue != (login == "alice") {
						t.Fatalf("%s's direct answer has PUB's issue details=%v: %s", login, holdsIssue, direct.Body.String())
					}
					if strings.Contains(direct.Body.String(), "PRIV-9") {
						t.Fatalf("%s's personal token read PRIV's issue, which its empty project list does not name: %s", login, direct.Body.String())
					}
					run, lease := rig.working(t, login, "read the merge bot's day")
					grants.granted(t, served, run, goingStarting(goingBearer(token)))
					flags := []any{nil}
					if tool.name == "dispatch_merge_bot_shadow" {
						flags = []any{nil, false, true}
					}
					for call, flag := range flags {
						arguments := map[string]any{"repo": shadowRepo, "day": shadowDay.Format(time.DateOnly)}
						if flag != nil {
							arguments["json"] = flag
						}
						record.take()
						answer, err := rig.call(goingRouteCall(run, lease, 1, call+1, tool.name, arguments))
						if err != nil || answer.Status != http.StatusOK || answer.Cut {
							t.Fatalf("the bar's read with json=%v: status=%d cut=%v body=%s error=%v", flag, answer.Status, answer.Cut, answer.Body, err)
						}
						var got, want any
						if err := json.Unmarshal(answer.Body, &got); err != nil {
							t.Fatalf("the bar's answer is no raw JSON report: %s, %v", answer.Body, err)
						}
						if err := json.Unmarshal(direct.Body.Bytes(), &want); err != nil || !reflect.DeepEqual(got, want) {
							t.Fatalf("the bar answered %s, want the direct route's unchanged wire answer %s (%v)", answer.Body, direct.Body.String(), err)
						}
						requests := record.take()
						if len(requests) != 1 || requests[0].route != "GET "+tool.path || requests[0].query.Encode() != query.Encode() {
							t.Fatalf("the read sent %+v, want GET %s?%s with no CLI renderer flag", requests, tool.path, query.Encode())
						}
					}
				})
			}

			t.Run("no identity is refused by the route", func(t *testing.T) {
				direct := goingRequestTo(t, handler, http.MethodGet, tool.path+"?"+query.Encode(), nil, nil, nil)
				assertRankRouteRefusal(t, direct, http.StatusUnauthorized, "NO_IDENTITY")
				request := httptest.NewRequest(http.MethodGet, tool.path, nil)
				actor, human, err := served.optionalActor(request)
				if !errors.Is(err, identity.ErrNoIdentity) {
					t.Fatalf("the unsigned request resolves %+v, %v; want no identity", actor, err)
				}
				doer := served.goingDoer(resolvedCaller{actor: actor, human: human, err: err}, testServerURL)
				sends, err := goingReadSends(context.Background(), tool.name,
					map[string]any{"repo": shadowRepo, "day": shadowDay.Format(time.DateOnly)}, goingReader{doer: doer}, testOrigins)
				if err != nil || len(sends) != 1 {
					t.Fatalf("prepare the unsigned read: %v, %v", sends, err)
				}
				status, body := goingInProcessSend(t, doer, sends[0])
				if status != direct.Code || body != direct.Body.String() {
					t.Fatalf("the bar's route answered %d %s, want the direct refusal %d %s", status, body, direct.Code, direct.Body.String())
				}
			})
		})
	}

	t.Run("stored groups remain readable when GitHub refuses the shadow read", func(t *testing.T) {
		var githubReads atomic.Int32
		unavailable, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.test", PEM: fixtureAppPEM(t)},
			githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, _ *http.Request) {
				githubReads.Add(1)
				http.Error(w, "GitHub is unavailable", http.StatusServiceUnavailable)
			}}))
		if err != nil {
			t.Fatalf("configure the unavailable GitHub: %v", err)
		}
		previous := served.deps.GitHub
		served.deps.GitHub = unavailable
		defer func() { served.deps.GitHub = previous }()
		token := personalTokenOwnedBy(t, database, "alice")
		run, lease := rig.working(t, "alice", "read the stored groups while GitHub is unavailable")
		grants.granted(t, served, run, goingStarting(goingBearer(token)))
		for call, tool := range []struct {
			name, path string
			status     int
		}{
			{"dispatch_merge_bot_shadow", "/api/v2/merge-bot/shadow", http.StatusBadGateway},
			{"dispatch_read_merge_bot_groups", "/api/v2/merge-bot/groups", http.StatusOK},
		} {
			before := githubReads.Load()
			direct := goingRequestTo(t, handler, http.MethodGet, tool.path+"?"+query.Encode(), nil,
				map[string]string{"Authorization": "Bearer " + token}, nil)
			answer, err := rig.call(goingRouteCall(run, lease, 1, call+1, tool.name,
				map[string]any{"repo": shadowRepo, "day": shadowDay.Format(time.DateOnly)}))
			if direct.Code != tool.status || err != nil || answer.Status != tool.status {
				t.Fatalf("%s: direct %d %s; bar %d %s, %v; want %d", tool.name,
					direct.Code, direct.Body.String(), answer.Status, answer.Body, err, tool.status)
			}
			if tool.status == http.StatusBadGateway {
				if !strings.Contains(direct.Body.String(), "GITHUB_UNREADABLE") || !strings.Contains(string(answer.Body), "GITHUB_UNREADABLE") {
					t.Fatalf("the shadow read did not preserve GitHub's refusal: direct %s, bar %s", direct.Body.String(), answer.Body)
				}
				continue
			}
			if githubReads.Load() != before || !strings.Contains(string(answer.Body), "PUB-7") {
				t.Fatalf("the stored-groups read made a GitHub request or lost the caller's group: %s", answer.Body)
			}
			var got, want any
			if err := json.Unmarshal(answer.Body, &got); err != nil {
				t.Fatalf("the stored groups are no JSON answer: %s, %v", answer.Body, err)
			}
			if err := json.Unmarshal(direct.Body.Bytes(), &want); err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("the bar's stored groups %s differ from the direct answer %s (%v)", answer.Body, direct.Body.String(), err)
			}
		}
	})
}

// TestTheBarsCommentEditMeetsTheCommentBodyPutsNeed holds the inventory's reason for PUT
// /api/v2/comments/{id}/body (goingExcludedThrough dispatch_edit_comment) to what the two writes do:
// both run editCommentAs after correctionActor, so the bar's edit and the direct PUT are refused to
// a caller who is not the author (403 NOT_AUTHOR) and on a deleted comment (409 POST_DELETED),
// and each writes the author's new body, which the body read then answers.
func TestTheBarsCommentEditMeetsTheCommentBodyPutsNeed(t *testing.T) {
	t.Parallel()
	rig := newGoingWritesRig(t)
	issue := createInteractionIssue(t, rig.mux, "DEMO", "A comment edited two ways", "Context\n")
	comment := createThreadComment(t, rig.mux, issue.Key, map[string]any{"body": "Alice's first words."}, "alice")
	bar := func(login string) GoingCaller {
		return GoingCaller{Catalogue: rig.served.going, BaseURL: testServerURL, Doer: rig.served.goingDoer(goingBarPerson(login, goingTestRun), testServerURL)}
	}
	edit := func(t *testing.T, login, body string) (int, string) {
		t.Helper()
		response, err := bar(login).Do(context.Background(), "dispatch_edit_comment", map[string]any{"comment": comment.ID, "body": body})
		if err != nil {
			t.Fatalf("the bar's edit as %s: %v", login, err)
		}
		defer response.Body.Close()
		answer, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatalf("read the bar's edit as %s: %v", login, err)
		}
		return response.StatusCode, string(answer)
	}
	put := func(t *testing.T, login, body string) *httptest.ResponseRecorder {
		t.Helper()
		_, etag := commentBodyRead(t, rig.mux, comment.ID)
		response := httptest.NewRecorder()
		rig.mux.ServeHTTP(response, commentBodyPutRequest(t, comment.ID, login, []string{etag}, map[string]any{"body": body}))
		return response
	}
	stored := func(t *testing.T) string {
		t.Helper()
		read, _ := commentBodyRead(t, rig.mux, comment.ID)
		return read.Body
	}

	if status, answer := edit(t, "bob", "Bob's words through the bar."); status != http.StatusForbidden || !strings.Contains(answer, "NOT_AUTHOR") {
		t.Fatalf("bob's bar edit answered %d %s, want 403 NOT_AUTHOR", status, answer)
	}
	requireBodyRefusal(t, "bob's PUT", put(t, "bob", "Bob's words through PUT."), apicode.NotAuthor)
	if body := stored(t); body != "Alice's first words." {
		t.Fatalf("the refused edits left the body %q, want it as it was", body)
	}

	if status, answer := edit(t, "alice", "Alice's words through the bar."); status != http.StatusOK {
		t.Fatalf("alice's bar edit answered %d %s, want 200", status, answer)
	}
	if body := stored(t); body != "Alice's words through the bar." {
		t.Fatalf("after alice's bar edit the body reads %q", body)
	}
	if response := put(t, "alice", "Alice's words through PUT."); response.Code != http.StatusOK {
		t.Fatalf("alice's PUT answered %d %s, want 200", response.Code, response.Body.String())
	}
	if body := stored(t); body != "Alice's words through PUT." {
		t.Fatalf("after alice's PUT the body reads %q", body)
	}

	if deleted := dispatchRequest(t, rig.mux, http.MethodDelete, "/api/v2/comments/"+comment.ID, nil, "alice"); deleted.Code != http.StatusOK {
		t.Fatalf("delete the comment: %d %s", deleted.Code, deleted.Body.String())
	}
	if status, answer := edit(t, "alice", "Words after the delete."); status != http.StatusConflict || !strings.Contains(answer, "POST_DELETED") {
		t.Fatalf("alice's bar edit of the deleted comment answered %d %s, want 409 POST_DELETED", status, answer)
	}
	requireBodyRefusal(t, "alice's PUT of the deleted comment", put(t, "alice", "Words after the delete."), apicode.PostDeleted)
}

// TestTheBarRefusesV2ReadsWhenItsGrantEnds proves the actual call, not just grant lookup, stops
// before a v2 route when the token is revoked, the grant names another person, or membership ends.
func TestTheBarRefusesV2ReadsWhenItsGrantEnds(t *testing.T) {
	t.Parallel()
	handler, database, served := shadowRegisteredServer(t, &shadowRecords{}, nil, nil)
	record := &goingServedRecord{mux: handler.(*http.ServeMux)}
	served.wrapInProcess(record.wrap)
	rig := newGoingAgentRigOver(t, goingWritesRig{mux: handler, served: served, database: database, sessions: store.NewPgSessionStore(database.Pool)}, nil)
	grants := goingGrantRig{database: database}
	arguments := map[string]any{"repo": shadowRepo, "day": shadowDay.Format(time.DateOnly)}
	refused := func(t *testing.T, run, lease, tool, reason string) {
		t.Helper()
		record.take()
		answer, err := rig.call(goingRouteCall(run, lease, 1, 1, tool, arguments))
		requireAgentCode(t, err, agentwire.CodeGrantEnded, "the read under an ended or invalid grant")
		var ended *agentwire.Error
		if !errors.As(err, &ended) || ended.Reason != reason || len(answer.Body) != 0 {
			t.Fatalf("the refused call answered %+v, %v; want GRANT_ENDED with reason %q and no report", answer, err, reason)
		}
		if sent := record.take(); len(sent) != 0 {
			t.Fatalf("the refused grant reached routes %+v, want none", sent)
		}
	}
	for _, tool := range []string{"dispatch_merge_bot_shadow", "dispatch_read_merge_bot_groups"} {
		t.Run(tool+" revoked token", func(t *testing.T) {
			token := personalTokenOwnedBy(t, database, "alice", model.ScopePerson)
			run, lease := rig.working(t, "alice", "read under a token that is then revoked")
			grants.granted(t, served, run, goingStarting(goingBearer(token)))
			grants.exec(t, `update agent_tokens set revoked_at = now() where id = $1::uuid`, grants.tokenID(t, token))
			refused(t, run, lease, tool, goingGrantTokenRevoked)
		})
		t.Run(tool+" another person's grant", func(t *testing.T) {
			run, lease := rig.working(t, "alice", "read under a grant that does not name the run's person")
			grants.exec(t, `update going_run_grants set login = 'bob' where run_id = $1::uuid`, run)
			refused(t, run, lease, tool, "")
		})
	}

	t.Run("membership ended", func(t *testing.T) {
		grants.sessions = rig.sessions
		grants.people = store.NewPgPeopleStore(database.Pool, testSigningKey, nil)
		grants.refresher = &goingGrantRefresher{}
		served.deps.Identity = identity.CookieIdentity{SigningKey: testSigningKey, Sessions: grants.sessions, Membership: &identity.Membership{
			People: grants.people, Sessions: grants.sessions, SignIn: grants.refresher, Rule: identity.GroupRule{Group: "dispatch-members"},
		}}
		run, lease := rig.working(t, "alice", "read after membership ends")
		cookie := grants.signedIn(t, "alice")
		grants.granted(t, served, run, goingStarting(func(r *http.Request) { r.AddCookie(cookie) }))
		grants.lapse(t, "alice")
		grants.refresher.err = fmt.Errorf("%w: the pool refused membership", oidc.ErrGrantRefused)
		refused(t, run, lease, "dispatch_merge_bot_shadow", goingGrantMembershipEnded)
		direct := goingRequestTo(t, handler, http.MethodGet,
			"/api/v2/merge-bot/shadow?repo="+shadowRepo+"&day="+shadowDay.Format(time.DateOnly), nil, nil, cookie)
		assertRankRouteRefusal(t, direct, http.StatusUnauthorized, "NO_IDENTITY")
	})
}
