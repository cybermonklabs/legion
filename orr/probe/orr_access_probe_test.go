//go:build testhooks

package access_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func orrSignIn(rig *testserver.BrokerTokenRig, login string) listReader {
	return listReader{name: login + " at the sign-in", get: func(t *testing.T, target string) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, target, nil, login)
	}}
}

func orrToken(rig *testserver.BrokerTokenRig, name, token string) listReader {
	return listReader{name: name, get: func(t *testing.T, target string) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.AgentRequest(t, rig.Handler, http.MethodGet, target, nil, token)
	}}
}

// A member keeps the words of the private project, at their own sign-in and through an agent whose token lists it.
func TestOrrProbeAMemberKeepsTheWordsOfThePrivateProject(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{TestHooks: true})
	testserver.SightFixtureOn(t, rig, func(f *testserver.SightFixture) {
		plantWord(t, rig.Database, apitest.SightControl, "word-in-a-seen-document", "", "", f.Seen.Document)
		plantWord(t, rig.Database, apitest.SightControl, "word-in-a-hidden-document", "", "", f.Hidden.Document)
		plantWord(t, rig.Database, apitest.SightControl, "word-in-a-hidden-question", "", f.Hidden.Ask, "")
		plantWord(t, rig.Database, apitest.SightOutsider, "outsiders-word-in-a-seen-document", "", "", f.Seen.Document)
		plantWord(t, rig.Database, apitest.SightOutsider, "outsiders-word-in-a-hidden-document", "", "", f.Hidden.Document)
		plantWord(t, rig.Database, apitest.SightOutsider, "outsiders-word-in-a-hidden-question", "", f.Hidden.Ask, "")
	})
	for _, version := range []string{"/api/v1", "/api/v2"} {
		target := version + "/words?reader=" + url.QueryEscape(apitest.SightControl)
		for _, reader := range []listReader{orrSignIn(rig, apitest.SightControl),
			agentReading(t, rig, "the project's agent", apitest.SightControl, apitest.SightHidden, apitest.SightSeen)} {
			answer := reader.get(t, target)
			for _, word := range []string{"word-in-a-seen-document", "word-in-a-hidden-document", "word-in-a-hidden-question"} {
				if answer.Code != http.StatusOK || !strings.Contains(answer.Body.String(), word) {
					t.Errorf("%s as %s lacks %s: %d %s", target, reader.name, word, answer.Code, answer.Body)
				}
			}
			t.Logf("%s as %s: %d %s", target, reader.name, answer.Code, answer.Body)
		}
		own := version + "/words?reader=" + url.QueryEscape(apitest.SightOutsider)
		for _, reader := range []listReader{orrSignIn(rig, apitest.SightOutsider), agentReading(t, rig, "the outsider's agent", apitest.SightOutsider),
			orrToken(rig, "the outsider's personal token", testserver.PersonalTokenOwnedBy(t, rig.Database, apitest.SightOutsider, model.ScopePerson))} {
			answer := reader.get(t, own)
			if answer.Code != http.StatusOK || !strings.Contains(answer.Body.String(), "outsiders-word-in-a-seen-document") || strings.Contains(answer.Body.String(), "hidden") {
				t.Errorf("%s as %s: %d %s, want the word of SEEN alone", own, reader.name, answer.Code, answer.Body)
			}
		}
	}
}

// What the tests of part 4 do not read: a question on a document, the unplaced question as another person at their own
// sign-in, tokens of the member that list nothing, and a node that stands on a hidden document's block.
func TestOrrProbeNodesOfOthers(t *testing.T) {
	t.Parallel()
	const person = apitest.BrokerTestPerson
	const only, idle = "only-in-hidden@example.com", "idle@example.com"
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{TestHooks: true})
	f := testserver.SightFixtureOn(t, rig, func(f *testserver.SightFixture) {
		for _, of := range []apitest.ProjectFixture{f.Seen, f.Hidden} {
			testserver.SeededID(t, rig, "ask", "/api/v1/artifacts/"+of.Document+"/asks", map[string]any{"question": "Is " + of.Key + "'s document current?"})
		}
		apitest.RequireTaken(t, "a remark by one who writes in HIDDEN alone", apitest.DispatchRequest(t, rig.Handler, http.MethodPost,
			"/api/v1/issues/"+f.Hidden.Issue+"/comments", map[string]any{"body": "A remark on HIDDEN by its only writer."}, only), http.StatusCreated)
		apitest.SeedExec(t, rig.Database, "a person who never wrote", `insert into people (email) values ($1) on conflict do nothing`, idle)
	})
	asked := map[string]string{}
	for name, body := range map[string]map[string]any{
		"outside any project": {"words": "What is HIDDEN for, outside any project?", "project": ""},
		"in HIDDEN":           {"words": "What is HIDDEN for, inside it?", "project": apitest.SightHidden},
	} {
		answer := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/going-requests", body, person)
		apitest.RequireTaken(t, "ask "+name, answer, http.StatusCreated)
		asked[name] = apitest.DecodeBody[apitest.AskedRun](t, answer).ID
	}
	control := testserver.PersonalTokenOwnedBy(t, rig.Database, apitest.SightControl, model.ScopePerson)
	persons := testserver.PersonalTokenOwnedBy(t, rig.Database, person, model.ScopePerson)
	outsiders := []listReader{
		orrSignIn(rig, apitest.SightOutsider),
		agentReading(t, rig, "an outsider's agent that lists nothing", apitest.SightOutsider),
		agentReading(t, rig, "an outsider's agent that lists HIDDEN", apitest.SightOutsider, apitest.SightHidden),
		agentReading(t, rig, "a member's agent that lists SEEN", apitest.SightControl, apitest.SightSeen),
		agentReading(t, rig, "a member's agent that lists nothing", apitest.SightControl),
		orrToken(rig, "a member's personal token that lists nothing", control),
		agentReading(t, rig, "the asker's agent that lists SEEN", person, apitest.SightSeen),
		agentReading(t, rig, "the asker's agent that lists nothing", person),
		orrToken(rig, "the asker's personal token that lists nothing", persons),
	}
	targets := []string{"/api/v1/people/" + person + "/nodes?limit=200", "/api/v2/nodes?limit=200&person=" + person,
		"/api/v1/settings/project-default-assignees", "/api/v1/settings/architecture-sources", "/api/v1/settings/new-issue", "/api/v2/settings/new-issue",
		"/api/v1/people", "/api/v1/users", "/api/v2/users"}
	for _, target := range targets {
		for _, reader := range outsiders {
			answer := reader.get(t, target)
			body := answer.Header().Get("Link") + answer.Body.String()
			if strings.Contains(strings.ToUpper(strings.ReplaceAll(body, only, "")), "HIDDEN") {
				t.Errorf("LEAK %s as %s: %d %s", target, reader.name, answer.Code, body)
			}
			for name, id := range asked {
				if strings.Contains(body, id) {
					t.Errorf("LEAK %s as %s holds the question asked %s: %s", target, reader.name, name, body)
				}
			}
			if answer.Code != http.StatusOK {
				t.Errorf("%s as %s: %d %s", target, reader.name, answer.Code, body)
			}
		}
	}
	for _, reader := range []listReader{orrSignIn(rig, person), orrSignIn(rig, apitest.SightControl), agentReading(t, rig, "the asker's agent that lists HIDDEN", person, apitest.SightHidden)} {
		for _, target := range targets[:2] {
			answer := reader.get(t, target)
			t.Logf("KINDS %s as %s: a question on a document %t, the question outside any project %t, the question in HIDDEN %t, the remark %t", target, reader.name,
				strings.Contains(answer.Body.String(), "'s document current?"), strings.Contains(answer.Body.String(), asked["outside any project"]),
				strings.Contains(answer.Body.String(), asked["in HIDDEN"]), strings.Contains(answer.Body.String(), "A remark on HIDDEN."))
		}
	}
	for _, login := range []string{only, idle, "nobody-at-all@example.com"} {
		for _, target := range []string{"/api/v1/people/" + login + "/nodes", "/api/v2/nodes?person=" + login} {
			answer := outsiders[0].get(t, target)
			t.Logf("SIGN %s as an outsider at the sign-in: %d %s", target, answer.Code, strings.TrimSpace(answer.Body.String()))
		}
	}
	_ = f
}

// The new-issue settings with their test hook, in both versions.
func TestOrrProbeTheNewIssueHook(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{TestHooks: true})
	testserver.SightFixtureOn(t, rig, nil)
	outsider := agentReading(t, rig, "a member's agent that lists SEEN", apitest.SightControl, apitest.SightSeen)
	for _, hook := range []string{"/api/v1/settings/new-issue/_test", "/api/v2/_test/settings/new-issue"} {
		apitest.RequireTaken(t, "the member names HIDDEN's session by "+hook, apitest.DispatchRequest(t, rig.Handler, http.MethodPost, hook,
			map[string]any{"label": "by-the-hook", "session": apitest.SightHiddenSession}, apitest.SightControl), http.StatusOK)
		for _, version := range []string{"/api/v1", "/api/v2"} {
			for name, want := range map[string]bool{apitest.SightControl: true, apitest.SightOutsider: false} {
				answer := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, version+"/settings/new-issue", nil, name)
				if answer.Code != http.StatusOK || !strings.Contains(answer.Body.String(), "by-the-hook") || strings.Contains(answer.Body.String(), apitest.SightHiddenSession) != want {
					t.Errorf("after %s, %s/settings/new-issue as %s: %d %s, want the session: %t", hook, version, name, answer.Code, answer.Body, want)
				}
			}
			if answer := outsider.get(t, version+"/settings/new-issue"); answer.Code != http.StatusOK || !strings.Contains(answer.Body.String(), "by-the-hook") || strings.Contains(answer.Body.String(), "HIDDEN") {
				t.Errorf("after %s, %s/settings/new-issue as %s: %d %s", hook, version, outsider.name, answer.Code, answer.Body)
			}
		}
		for _, session := range []string{"", "ses-of-nobody"} {
			answer := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, hook, map[string]any{"label": "outside", "session": session}, apitest.SightOutsider)
			if answer.Code != http.StatusOK || strings.Contains(answer.Body.String(), "HIDDEN") {
				t.Errorf("%s with session %q as an outsider: %d %s", hook, session, answer.Code, answer.Body)
			}
		}
	}
}

// One who wrote in the private project before it turned private and is not on its list reads nothing of it, not even
// their own; and what the lists send while every project is public.
func TestOrrProbeOwnNodesOfOneWhoLostTheProject(t *testing.T) {
	t.Parallel()
	trace := &apitest.ListReadStatements{}
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{TestHooks: true, Tracer: trace})
	f := testserver.SightFixtureOn(t, rig, func(f *testserver.SightFixture) {
		for _, of := range []apitest.ProjectFixture{f.Seen, f.Hidden} {
			for path, body := range map[string]map[string]any{
				"/api/v1/issues/" + of.Issue + "/comments":       {"body": "The outsider's remark on " + of.Key + "."},
				"/api/v1/artifacts/" + of.Document + "/comments": {"body": "The outsider's remark on " + of.Key + "'s document."},
				"/api/v1/issues/" + of.Issue + "/constraints":    {"standard": "The outsider's rule of " + of.Key, "reference": "notes"},
			} {
				apitest.RequireTaken(t, "the outsider writes at "+path, apitest.DispatchRequest(t, rig.Handler, http.MethodPost, path, body, apitest.SightOutsider), http.StatusCreated)
			}
		}
	})
	readers := []listReader{orrSignIn(rig, apitest.SightOutsider), agentReading(t, rig, "the outsider's agent", apitest.SightOutsider),
		agentReading(t, rig, "a member's agent that lists SEEN", apitest.SightControl, apitest.SightSeen)}
	targets := []string{"/api/v1/people/" + apitest.SightOutsider + "/nodes?limit=200", "/api/v2/nodes?limit=200&person=" + apitest.SightOutsider}
	for _, target := range targets {
		for _, reader := range readers {
			answer := reader.get(t, target)
			if answer.Code != http.StatusOK || !strings.Contains(answer.Body.String(), "The outsider's rule of SEEN") || strings.Contains(answer.Body.String(), "HIDDEN") {
				t.Errorf("LEAK? %s as %s: %d %s, want the outsider's writings on SEEN alone", target, reader.name, answer.Code, answer.Body)
			}
		}
		if answer := orrSignIn(rig, apitest.SightControl).get(t, target); !strings.Contains(answer.Body.String(), "The outsider's rule of HIDDEN") {
			t.Errorf("%s as a member lacks what the outsider wrote on HIDDEN: %d %s", target, answer.Code, answer.Body)
		}
	}
	count := func(when string) {
		for _, target := range append(targets, "/api/v1/settings/new-issue", "/api/v1/people", "/api/v1/users", "/api/v2/users",
			"/api/v1/settings/project-default-assignees", "/api/v1/settings/architecture-sources") {
			for range 2 {
				trace.Take()
				request := apitest.NewDispatchRequest(t, http.MethodGet, target, nil, apitest.SightOutsider)
				response := httptest.NewRecorder()
				rig.Handler.ServeHTTP(response, request.WithContext(context.WithValue(t.Context(), apitest.CountedRead{}, true)))
			}
			judged, all := 0, 0
			for _, sent := range trace.Take() {
				all++
				if strings.Contains(sent.Sql, "->'sees'") {
					judged++
				}
			}
			t.Logf("KINDS %s, %s sends %d statements, %d of them with a project's condition", when, target, all, judged)
		}
	}
	count("while HIDDEN is private")
	f.HiddenNoLonger(t)
	count("while every project is public")
}
