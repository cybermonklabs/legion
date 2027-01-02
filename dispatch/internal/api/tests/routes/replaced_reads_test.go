//go:build testhooks

package routes_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/apptest/callerfixture"
)

type replacedRead struct {
	name, now, final string
	parts            []string
	differs          []wantedDifference
}

type wantedDifference struct {
	reason, now, final string
}

const (
	replacedPresent   = "the one of the caller's project"
	replacedElsewhere = "the one of another project"
	replacedMissing   = "one that does not exist"
)

func replacedThings(t *testing.T, w *callerfixture.CallerWorld) map[string]map[string]string {
	t.Helper()
	const session = "ses_caller_replaced1"
	issue := apitest.CreateSpecIssue(t, w.Handler, callerfixture.CallerOtherProject, "# Spec\n\nThe spec of another project.\n")
	notes := testserver.UploadIssueDocument(t, w.Handler, issue.Key, "notes.md", "# Notes\n\nFirst.\n")
	uploadAsHiddenAgent(t, w, issue.Key, "notes.md", "# Notes\n\n:::callout{#second kind=\"note\" title=\"\"}\nSecond.\n:::\n")
	w.PlaceSession(t, session, callerfixture.CallerOtherProject)
	return map[string]map[string]string{
		replacedPresent:   w.Drive.Values,
		replacedElsewhere: {"notes": notes.ID, "session": session},
		replacedMissing:   {"notes": apitest.MissingDocument, "session": "ses_caller_nobody01"},
	}
}

const (
	replacedAuthor      = "ses_caller_author01"
	replacedAuthorTitle = "harbour rebuild"
)

func uploadAsHiddenAgent(t *testing.T, w *callerfixture.CallerWorld, issue, name, content string) {
	t.Helper()
	w.PlaceSession(t, replacedAuthor, callerfixture.CallerOtherProject)
	at := slices.IndexFunc(callerfixture.CapturedCallers(), func(caller callerfixture.CapturedCaller) bool { return caller.Id == "session-own" })
	owner := "/api/v1/issues/" + issue
	response := httptest.NewRecorder()
	w.Handler.ServeHTTP(response, callerfixture.CapturedCallers()[at].Present(t, w, callerfixture.CallerSend{Method: http.MethodPost, Target: owner + "/artifacts", Body: map[string]any{
		"name": name, "content": content, "precondition": apitest.UploadBaseNamed(t, w.Handler, owner+"/artifacts", name),
		"actor": map[string]any{"kind": "session", "id": replacedAuthor, "origin": map[string]any{"session_title": replacedAuthorTitle}},
	}}, callerfixture.CallerTarget{Project: callerfixture.CallerOtherProject, Projects: []string{callerfixture.CallerOtherProject}, Session: replacedAuthor}))
	if response.Code != http.StatusCreated {
		t.Fatalf("upload %s as an agent: %d %s", name, response.Code, response.Body)
	}
	apitest.SeedExec(t, w.Database, "the agent worked in the caller's project too",
		`insert into session_projects (session_id, project_key) values ($1, $2) on conflict do nothing`, replacedAuthor, apitest.DriveProject)
}

func compareReplacedReads(t *testing.T, server callerfixture.CallerServer, reads []replacedRead) {
	t.Helper()
	w, things := newReplacedWorld(t, server)
	for _, read := range reads {
		t.Run(read.name, func(t *testing.T) {
			met, hidden, restricted := make([]bool, len(read.differs)), 0, false
			for _, caller := range callerfixture.CapturedCallers() {
				if caller.Only != nil {
					continue
				}
				restricted = restricted || caller.Id == restrictedMember
				for _, thing := range []string{replacedPresent, replacedElsewhere, replacedMissing} {
					send := func(template, named string) *httptest.ResponseRecorder {
						t.Helper()
						return sendReplaced(t, w, caller, template, things[named], things[thing]["session"])
					}
					now, final := send(read.now, thing), send(read.final, thing)
					what := fmt.Sprintf("%s reads %s", caller.Id, thing)
					was, is := replacedAnswer(t, now), replacedAnswer(t, final, read.parts...)
					if !is.same(was) {
						at := slices.IndexFunc(read.differs, func(difference wantedDifference) bool {
							return difference.now == was.brief && difference.final == is.brief
						})
						if at < 0 {
							t.Errorf("%s: today's address answers %s and the parameter %s", what, was, is)
						} else {
							met[at] = true
						}
					}
					if thing == replacedMissing || final.Code != http.StatusNotFound {
						continue
					}
					missing := send(read.final, replacedMissing)
					if now.Code == http.StatusNotFound && was.brief == replacedAnswer(t, send(read.now, replacedMissing)).brief || is.brief == replacedAnswer(t, missing).brief {
						hidden++
						requireAnsweredAsMissing(t, what, final, missing, replacedNames(read.final, things[replacedMissing], things[thing]))
					}
				}
			}
			for at, difference := range read.differs {
				if !met[at] {
					t.Errorf("no caller got the wanted difference %+v: take it off", difference)
				}
			}
			if !restricted {
				t.Errorf("no caller is %s, so no restricted member was compared", restrictedMember)
			}
			if !server.Public && hidden == 0 {
				t.Error("no caller was refused a thing of a private project, so nothing was compared with a missing one")
			}
		})
	}
}

const restrictedMember, fullMember = "restricted", "outsider"

func replacedCaller(t *testing.T, id string) callerfixture.CapturedCaller {
	t.Helper()
	at := slices.IndexFunc(callerfixture.CapturedCallers(), func(caller callerfixture.CapturedCaller) bool { return caller.Id == id })
	if at < 0 {
		t.Fatalf("the callers hold no %s", id)
	}
	return callerfixture.CapturedCallers()[at]
}

func sendAsRestrictedMember(t *testing.T, w *callerfixture.CallerWorld, now, final string, names map[string]string, want string) {
	t.Helper()
	member := replacedCaller(t, restrictedMember)
	was := replacedAnswer(t, sendReplaced(t, w, member, now, names, names["session"]))
	is := replacedAnswer(t, sendReplaced(t, w, member, final, names, names["session"]))
	if is.brief != want || was.brief != want {
		t.Errorf("a restricted member reads %s as %s, and %s as %s; want %s at both", now, was.brief, final, is.brief, want)
	}
}

func newReplacedWorld(t *testing.T, server callerfixture.CallerServer) (*callerfixture.CallerWorld, map[string]map[string]string) {
	t.Helper()
	w := callerfixture.NewCallerReads(t, server, apitest.NewServiceTokenIssuer(t), callerfixture.NewCallerIAP(t), callerfixture.CallerQuiet)
	things := replacedThings(t, w)
	w.Privatize(t)
	w.Cut = apitest.DatabaseCut(t, w.Database).String()
	return w, things
}

func sendReplaced(t *testing.T, w *callerfixture.CallerWorld, caller callerfixture.CapturedCaller, template string, names map[string]string, session string) *httptest.ResponseRecorder {
	t.Helper()
	target := os.Expand(template, func(name string) string {
		value, held := names[name]
		if !held {
			t.Fatalf("the read %s names $%s, which no thing of the world has", template, name)
		}
		return value
	})
	response := httptest.NewRecorder()
	w.Handler.ServeHTTP(response, caller.Present(t, w, callerfixture.CallerSend{Method: http.MethodGet, Target: target}, callerfixture.CallerTarget{
		Project: apitest.DriveProject, Projects: replacedProjects(t, w), Session: session,
	}))
	return response
}

func replacedProjects(t *testing.T, w *callerfixture.CallerWorld) []string {
	t.Helper()
	return w.Strings(t, `select key from projects where key <> $1 order by key`, callerfixture.CallerOtherProject)
}

func replacedNames(template string, from, to map[string]string) *strings.Replacer {
	var pairs []string
	os.Expand(template, func(name string) string {
		pairs = append(pairs, from[name], to[name])
		return ""
	})
	return strings.NewReplacer(pairs...)
}

type replacedReply struct {
	text, brief string
	held        any
}

func (reply replacedReply) same(other replacedReply) bool {
	return reply.text == other.text && reflect.DeepEqual(reply.held, other.held)
}

func (reply replacedReply) String() string {
	encoded, _ := json.Marshal(reply.held)
	return reply.text + " " + apitest.CutBody(string(encoded))
}

func replacedAnswer(t *testing.T, response *httptest.ResponseRecorder, parts ...string) replacedReply {
	t.Helper()
	body := response.Body.String()
	reply := replacedReply{text: callerfixture.CallerReplyOf(t, "the read", response.Code, response.Header(), strings.NewReader(body), "").String()}
	reply.brief, _, _ = strings.Cut(reply.text, ",")
	if response.Code != http.StatusOK {
		return reply
	}
	if kind := response.Header().Get("Content-Type"); !strings.HasPrefix(kind, "application/json") {
		reply.held = []string{kind, response.Header().Get("Content-Disposition"), response.Header().Get("ETag"), body}
		return reply
	}
	var held map[string]any
	if err := json.Unmarshal([]byte(body), &held); err != nil {
		t.Fatalf("the answer %s is no JSON object: %v", apitest.CutBody(body), err)
	}
	if len(parts) != 0 {
		part, _ := held[parts[0]].(map[string]any)
		for _, beside := range parts[1:] {
			if value, sent := held[beside]; sent && part != nil {
				part[beside] = value
			}
		}
		held = part
	}
	reply.held = held
	return reply
}

func requireAnsweredAsMissing(t *testing.T, what string, got, missing *httptest.ResponseRecorder, as *strings.Replacer) {
	t.Helper()
	if want := as.Replace(missing.Body.String()); got.Code != missing.Code || got.Body.String() != want {
		t.Errorf("%s: hidden, it answers %d %s, and one that does not exist %d %s", what, got.Code, got.Body, missing.Code, want)
	}
	for _, header := range slices.Sorted(maps.Keys(missing.Header())) {
		if header == "Date" || header == "Content-Length" {
			continue
		}
		want := as.Replace(strings.Join(missing.Header().Values(header), ", "))
		if values := strings.Join(got.Header().Values(header), ", "); values != want {
			t.Errorf("%s: hidden, its answer's %s is %q, and that of one that does not exist %q", what, header, values, want)
		}
	}
	if len(got.Header()) != len(missing.Header()) {
		t.Errorf("%s: hidden, its answer carries the headers %v, and that of one that does not exist %v", what, got.Header(), missing.Header())
	}
}
