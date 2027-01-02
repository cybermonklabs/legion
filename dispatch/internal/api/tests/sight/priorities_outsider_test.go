//go:build testhooks

package sight_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/routedrives"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/displaymodel"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
)

const outsiderPriority = "outsider-priority"

const listingAgent = "listing-agent"

type priorityReaders struct {
	rig    *testserver.BrokerTokenRig
	caller *testserver.BrokerCaller
}

func newPriorityReaders(t *testing.T, f *routedrives.SightFixture) priorityReaders {
	t.Helper()
	readers := priorityReaders{rig: f.Rig, caller: testserver.NewBrokerCaller(t)}
	listing := apitest.PersonScopedTokenAnswer(readers.caller.Jkt)
	listing.Person, listing.Projects = apitest.SightControl, []string{apitest.SightSeen}
	f.Rig.Broker.Says(listingAgent, listing)
	return readers
}

func (r priorityReaders) read(t *testing.T, path, as string) string {
	t.Helper()
	var answer *httptest.ResponseRecorder
	if as == listingAgent {
		answer = r.rig.Serve(r.caller.Presenting(t, http.MethodGet, path, listingAgent, nil))
	} else {
		answer = apitest.DispatchRequest(t, r.rig.Handler, http.MethodGet, path, nil, as)
	}
	if answer.Code != http.StatusOK {
		t.Fatalf("GET %s as %s: %d %s", path, as, answer.Code, answer.Body.String())
	}
	return answer.Body.String()
}

func seedPriorityWork(t *testing.T, handler http.Handler, project string) (advancing []string) {
	t.Helper()
	apitest.SeedPriorityIssue(t, handler, project, project+"'s work under no priority", "in_progress", "", nil)
	for _, status := range []string{"in_progress", "backlog"} {
		advancing = append(advancing, apitest.SeedPriorityIssue(t, handler, project, project+"'s work in "+status, status, "", []string{outsiderPriority}))
	}
	return advancing
}

func seedHiddenPriorities(t *testing.T, tour *testserver.RouteTour, f *routedrives.SightFixture) {
	t.Helper()
	apitest.CreateTestPriority(t, tour.Handler, map[string]any{"id": outsiderPriority, "title": "Ship the reader"}, "alice")
	seedPriorityWork(t, tour.Handler, apitest.SightHidden)
	f.WalkValues["GET /api/v1/priorities/{id}/history {id}"] = outsiderPriority
	f.WalkValues["GET /api/v2/priorities/{id}/acts {id}"] = outsiderPriority
}

// While a project is private, a full member who is not on its list reads the priorities as if its
// issues were not there: no key, title or act of theirs, and none of them in a count. So does an agent
// of a member of the project whose token lists another project alone. What they read is what that
// member reads of the other projects alone. Once no project is private all read the same.
func TestPrioritiesHoldNothingOfAProjectTheCallerDoesNotSee(t *testing.T) {
	t.Parallel()
	f := routedrives.NewSightFixture(t)
	handler := f.Rig.Handler
	apitest.CreateTestPriority(t, handler, map[string]any{"id": outsiderPriority, "title": "Ship the reader"}, "alice")
	seen, hidden := seedPriorityWork(t, handler, apitest.SightSeen), seedPriorityWork(t, handler, apitest.SightHidden)
	readers := newPriorityReaders(t, f)
	read := func(path, as string) string {
		t.Helper()
		return readers.read(t, path, as)
	}
	outsiders := []string{apitest.SightOutsider, listingAgent}
	others := url.Values{}
	rows, err := f.Rig.Database.Pool.Query(t.Context(), `select key from projects where key <> $1`, apitest.SightHidden)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			t.Fatal(err)
		}
		others.Add("project", key)
	}
	if err := rows.Err(); err != nil || len(others["project"]) == 0 {
		t.Fatalf("the projects other than %s: %v, %v", apitest.SightHidden, others, err)
	}
	forms := []string{
		"/api/v1/priorities?", "/api/v1/priorities?summary=true&",
		"/api/v2/priorities?include=fault_issues&limit=50&", "/api/v2/priorities?limit=0&",
	}
	for _, form := range forms {
		member, ofOthers := read(form, apitest.SightControl), read(form+others.Encode(), apitest.SightControl)
		if member == ofOthers {
			t.Fatalf("GET %s: a member of %s reads the same with and without its issues, so the read shows nothing of them: %s", form, apitest.SightHidden, member)
		}
		for _, outsider := range outsiders {
			outside := read(form, outsider)
			if outside != ofOthers {
				t.Errorf("GET %s as %s answered\n%s\nwant what a member of %s reads of the other projects\n%s", form, outsider, outside, apitest.SightHidden, ofOthers)
			}
			if strings.Contains(outside, apitest.SightHidden) {
				t.Errorf("GET %s as %s names %s: %s", form, outsider, apitest.SightHidden, outside)
			}
			asked, unknown := read(form+"project="+apitest.SightHidden, outsider), read(form+"project=NOSUCH", outsider)
			if asked != unknown {
				t.Errorf("GET %s of %s as %s answered\n%s\nwant what it answers of a project that does not exist\n%s", form, apitest.SightHidden, outsider, asked, unknown)
			}
			if strings.Contains(asked, apitest.SightHidden) {
				t.Errorf("GET %s of %s as %s names it: %s", form, apitest.SightHidden, outsider, asked)
			}
		}
	}

	actPaths := []string{"/api/v1/priorities/" + outsiderPriority + "/history", "/api/v2/priorities/" + outsiderPriority + "/acts?limit=200"}
	acts := func(as string) (v1, v2 []string, v1Total, v2Total int) {
		t.Helper()
		issues := func(acts []displaymodel.PriorityAct) []string {
			var named []string
			for _, act := range acts {
				if act.Issue != "" {
					named = append(named, act.Issue)
				}
			}
			slices.Sort(named)
			return named
		}
		history := apitest.DecodeAnswer[[]displaymodel.PriorityAct](t, []byte(read(actPaths[0], as)))
		page := apitest.DecodeAnswer[core.Page[displaymodel.PriorityAct]](t, []byte(read(actPaths[1], as)))
		return issues(history), issues(page.Items), len(history), page.Total
	}
	slices.Sort(seen)
	all := slices.Sorted(slices.Values(slices.Concat(seen, hidden)))
	memberV1, memberV2, memberV1Total, memberV2Total := acts(apitest.SightControl)
	if !slices.Equal(memberV1, all) || !slices.Equal(memberV2, all) {
		t.Fatalf("the acts name %v and %v to a member of %s, want %v", memberV1, memberV2, apitest.SightHidden, all)
	}
	for _, outsider := range outsiders {
		for _, path := range actPaths {
			if outside := read(path, outsider); strings.Contains(outside, apitest.SightHidden) {
				t.Errorf("GET %s as %s names %s: %s", path, outsider, apitest.SightHidden, outside)
			}
		}
		outsideV1, outsideV2, outsideV1Total, outsideV2Total := acts(outsider)
		if !slices.Equal(outsideV1, seen) || !slices.Equal(outsideV2, seen) || outsideV1Total != memberV1Total-len(hidden) || outsideV2Total != memberV2Total-len(hidden) {
			t.Errorf("the acts name %v and %v to %s, %d and %d of a member's %d and %d, want %v and %d fewer", outsideV1, outsideV2, outsider,
				outsideV1Total, outsideV2Total, memberV1Total, memberV2Total, seen, len(hidden))
		}
	}

	f.HiddenNoLonger(t)
	for _, path := range append(forms, actPaths...) {
		for _, outsider := range outsiders {
			if outside, member := read(path, outsider), read(path, apitest.SightControl); outside != member {
				t.Errorf("GET %s with no project private answered %s\n%s\nand a member\n%s", path, outsider, outside, member)
			}
		}
	}
}

// Two agents work for a private project. One, whose token names it, claims an issue that everybody
// sees, puts another under a priority and moves it to the backlog. The other has its person's own
// token, without which nobody writes a priority, and writes and changes one. The project's member reads
// the title, the folder, the machine and the terminal of both sessions, and the project's key beside the
// first: as the one who claimed, moved or made it, and as the one whose act it is. A full member who is
// not on the project's list, and an agent of the member whose token lists another project alone, read the
// same issues, priority and acts without any of those. Once no project is private they read them too.
func TestPrioritiesHoldNothingOfAProjectTheCallerDoesNotSeeThroughItsAgent(t *testing.T) {
	t.Parallel()
	f := routedrives.NewSightFixture(t)
	apitest.CreateTestPriority(t, f.Rig.Handler, map[string]any{"id": outsiderPriority, "title": "Ship the reader"}, "alice")
	claimed := apitest.SeedPriorityIssue(t, f.Rig.Handler, apitest.SightSeen, "Plum harvest", "in_progress", "", nil)
	parked := apitest.SeedPriorityIssue(t, f.Rig.Handler, apitest.SightSeen, "Fig repair", "", "", nil)
	readers := newPriorityReaders(t, f)

	const agentPriority = "agent-priority"
	naming, reaching := apitest.LiveNamedToken(readers.caller.Jkt), apitest.PersonScopedTokenAnswer(readers.caller.Jkt)
	naming.Session, naming.Person, naming.Projects = "ses_0123456789ab", apitest.SightControl, []string{apitest.SightHidden}
	reaching.Session, reaching.Person = "ses_a123456789ab", apitest.SightControl
	origins := map[string]model.ActorOrigin{
		naming.Session:   {SessionTitle: "Okapi notes", Cwd: "/srv/numbat", Machine: "civet-box", Tmux: "genet-pane"},
		reaching.Session: {SessionTitle: "Quokka notes", Cwd: "/srv/narwhal", Machine: "wombat-box", Tmux: "tapir-pane"},
	}
	f.Rig.Broker.Says(naming.Session, naming)
	f.Rig.Broker.Says(reaching.Session, reaching)
	apitest.SeedExec(t, f.Rig.Database, "the project that both sessions work for", `insert into session_projects (session_id, project_key)
		values ($1, $3), ($2, $3) on conflict do nothing`, naming.Session, reaching.Session, apitest.SightHidden)
	apitest.SeedExec(t, f.Rig.Database, "the mark that every session's projects are recorded", `insert into session_projects_filled default values on conflict do nothing`)
	for _, write := range []struct {
		session, method, path string
		body                  map[string]any
		status                int
	}{
		{naming.Session, http.MethodPost, "/api/v1/issues/" + claimed + "/claim", map[string]any{}, http.StatusOK},
		{naming.Session, http.MethodPatch, "/api/v1/issues/" + parked, map[string]any{"advances": []string{outsiderPriority}}, http.StatusOK},
		{naming.Session, http.MethodPatch, "/api/v1/issues/" + parked, map[string]any{"status": "backlog"}, http.StatusOK},
		{reaching.Session, http.MethodPost, "/api/v2/priorities", map[string]any{"id": agentPriority, "title": "Plant the kelp"}, http.StatusCreated},
		{reaching.Session, http.MethodPatch, "/api/v1/priorities/" + agentPriority, map[string]any{"title": "Tend the kelp"}, http.StatusOK},
	} {
		write.body["actor"] = map[string]any{"kind": "session", "id": write.session, "origin": origins[write.session]}
		if answer := f.Rig.Serve(readers.caller.Presenting(t, write.method, write.path, write.session, write.body)); answer.Code != write.status {
			t.Fatalf("%s %s as %s's agent: %d %s", write.method, write.path, apitest.SightHidden, answer.Code, answer.Body)
		}
	}

	origin := func(agents ...string) []string {
		var fields []string
		for _, agent := range agents {
			for _, field := range []string{"session_title", "cwd", "machine", "tmux"} {
				fields = append(fields, agent+".origin."+field)
			}
		}
		return fields
	}
	type shown struct{ values, fields []string }
	list := shown{[]string{claimed, parked, agentPriority, "Tend the kelp"},
		append(origin("claim.actor", "moved_by", "made_by"), "claim.actor.project", "moved_by.project")}
	act := shown{[]string{parked}, append(origin("[].actor"), "[].actor.project")}
	ownAct := shown{[]string{"Plant the kelp", "Tend the kelp"}, origin("[].actor")}
	reads := map[string]shown{
		"/api/v1/priorities": list,
		"/api/v2/priorities?include=fault_issues&limit=50":    list,
		"/api/v1/priorities/" + outsiderPriority + "/history": act,
		"/api/v2/priorities/" + outsiderPriority + "/acts":    act,
		"/api/v1/priorities/" + agentPriority + "/history":    ownAct,
		"/api/v2/priorities/" + agentPriority + "/acts":       ownAct,
	}
	markers := []string{apitest.SightHidden}
	for _, words := range origins {
		markers = append(markers, words.SessionTitle, words.Cwd, words.Machine, words.Tmux)
	}
	for path, shows := range reads {
		member := apitest.LeakedFields(readers.read(t, path, apitest.SightControl), markers, apitest.SightCall{})
		for _, field := range shows.fields {
			if !slices.ContainsFunc(member, func(held string) bool { return strings.HasSuffix(held, field) }) {
				t.Errorf("GET %s as a member of %s shows its agents in %v, not in %s", path, apitest.SightHidden, member, field)
			}
		}
		for _, outsider := range []string{apitest.SightOutsider, listingAgent} {
			outside := readers.read(t, path, outsider)
			if fields := apitest.LeakedFields(outside, markers, apitest.SightCall{}); len(fields) > 0 {
				t.Errorf("GET %s as %s names %s's agents or project in %v", path, outsider, apitest.SightHidden, fields)
			}
			for _, value := range shows.values {
				if !strings.Contains(outside, `"`+value+`"`) {
					t.Errorf("GET %s as %s lacks %q, which everybody sees: %s", path, outsider, value, outside)
				}
			}
		}
	}

	f.HiddenNoLonger(t)
	for path := range reads {
		for _, outsider := range []string{apitest.SightOutsider, listingAgent} {
			if outside, member := readers.read(t, path, outsider), readers.read(t, path, apitest.SightControl); outside != member {
				t.Errorf("GET %s with no project private answered %s\n%s\nand a member\n%s", path, outsider, outside, member)
			}
		}
	}
}
