//go:build testhooks

package access_test

import (
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/access"
	"github.com/cybermonklabs/legion/dispatch/internal/api"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
)

type shownAgentRead struct {
	path  string
	asked [][]string
}

type shownAgents struct {
	routes []*heldRoute
	routed string
	open   string
	vacant string
	reads  []shownAgentRead
	picks  []string
}

func (w *reasonWorld) seedShownAgents(t *testing.T) *shownAgents {
	t.Helper()
	w.listener.set(func(l *reasonListener) {
		l.roles = map[string][]string{apitest.SightHiddenSession: {"hidden-live"}, reasonOpenAgent: {"open", strings.TrimPrefix(routeToHidden, "role:")}}
	})
	(*api.ServerIssueStreamBlockSizeForTest(w.Rig.Served)), (*api.ServerIssueStreamBlockCapForTest(w.Rig.Served)) = 1, 1
	s := &shownAgents{routes: []*heldRoute{{route: "role:hidden-live"}, {route: "role:open"}, {route: "role:vacant"}, {route: routeToHidden}}}
	w.routedIssues(t, s.routes)
	s.routed, s.open, s.vacant = s.routes[0].issue, s.routes[1].issue, s.routes[2].issue
	apitest.SeedExec(t, w.Rig.Database, "claim the routed issue", `
		update issues set claimed_at = now(), claimed_by = jsonb_build_object('kind', 'session', 'id', $2::text) where key = $1`, s.routed, reasonOtherAgent)
	apitest.SeedExec(t, w.Rig.Database, "hand the open issue on from a session with no conversation", `
		insert into handoffs (issue_key, phase, version, body, author, step_session) values ($1, 'plan', 1, '{}', '{"kind":"user","id":"alice"}', $2)`,
		s.open, reasonOpenAgent)
	holder, claimant := apitest.SightHiddenSession, reasonOtherAgent
	both, page := [][]string{{claimant, holder}}, [][]string{{claimant, reasonOpenAgent, holder}}
	slices.Sort(both[0])
	slices.Sort(page[0])
	asks := [][]string{{reasonOpenAgent, holder}}
	slices.Sort(asks[0])
	project := "project=" + apitest.SightSeen
	s.reads = []shownAgentRead{
		{"/api/v1/issues/" + s.routed, both},
		{"/api/v2/issues/" + s.routed + "?include=reach", both},
		{"/api/v1/issues/" + s.vacant, [][]string{nil}},
		{"/api/v1/issues?limit=50&" + project, page},
		{"/api/v1/issues?" + project, [][]string{both[0], {reasonOpenAgent}, nil, nil}},
		{"/api/v2/issues?" + project, page},
		{"/api/v2/issues?changed_after=0&" + project, page},
		{"/api/v2/issues?key=" + s.routed + "&" + project, both},
		{"/api/v2/issues?claim=takeable&" + project, [][]string{{reasonOpenAgent}}},
		{"/api/v1/asks/" + s.routes[0].ask, [][]string{{holder}}},
		{"/api/v1/asks/" + s.routes[2].ask, [][]string{nil}},
		{"/api/v1/asks/" + s.routes[3].ask, [][]string{nil}},
		{"/api/v2/asks/" + s.routes[0].ask + "?include=thread", [][]string{{holder}}},
		{"/api/v2/asks?include=thread&" + project, asks},
		{"/api/v1/inbox?" + project, asks},
		{"/api/v2/me/inbox?waiting_on=anyone", asks},
		{"/api/v1/issues/" + s.open + "/steps", [][]string{{reasonOpenAgent}, {reasonOpenAgent}}},
	}
	s.picks = []string{
		"/api/v1/issues?route_status=live&" + project, "/api/v2/issues?route_status=live&" + project, "/api/v2/issues?route_status=live&claim=takeable&" + project,
	}
	return s
}

func TestAReadAsksOnlyAboutTheAgentsThatItsAnswerShows(t *testing.T) {
	t.Parallel()
	trace := &apitest.ListReadStatements{}
	var s *shownAgents
	w := newReasonWorld(t, trace, func(w *reasonWorld) { s = w.seedShownAgents(t) })
	askedBy := func(path string) [][]string {
		trace.Take()
		w.read(t, w.outsider, path)
		var asked [][]string
		for _, statement := range trace.Take() {
			if statement.Sql == access.RosterSessionsSQL {
				asked = append(asked, slices.Sorted(slices.Values(statement.Args[0].([]string))))
			}
		}
		slices.SortFunc(asked, func(a, b []string) int { return len(b) - len(a) })
		return asked
	}
	for _, read := range s.reads {
		if got := askedBy(read.path); !reflect.DeepEqual(got, read.asked) {
			t.Errorf("%s asks which of %q its reader sees, want %q", read.path, got, read.asked)
		}
	}
	every := []string{apitest.SightHiddenSession, reasonOtherAgent, reasonOpenAgent, w.own.session}
	slices.Sort(every)
	for _, path := range s.picks {
		if got := askedBy(path); !reflect.DeepEqual(got, [][]string{every}) {
			t.Errorf("%s asks which of %q its reader sees, want every agent once: %q", path, got, every)
		}
	}
}

func TestAReadThatCannotTellWhichAgentsItsReaderSeesShowsNone(t *testing.T) {
	t.Parallel()
	fault := &lateFault{FailingStatement: apitest.FailingStatement{Marker: access.RosterSessionsSQL}}
	var s *shownAgents
	w := newReasonWorld(t, fault, func(w *reasonWorld) { s = w.seedShownAgents(t) })
	fault.begun.Store(true)
	for _, read := range s.reads {
		if strings.Contains(read.path, "claim=takeable") || strings.HasSuffix(read.path, "/steps") {
			continue
		}
		failed := fault.Failed.Load()
		body := w.read(t, w.outsider, read.path).Body.Bytes()
		if fault.Failed.Load() == failed {
			t.Errorf("%s asks nothing about agents, want a question that fails", read.path)
		}
		reaches := reachesIn(t, body)
		if len(reaches) == 0 {
			t.Errorf("%s shows no route: %s", read.path, body)
		}
		for route, reach := range reaches {
			if reach != "unknown null" {
				t.Errorf("%s reads %s as %q while nobody can tell what its reader sees, want unknown", read.path, route, reach)
			}
		}
		if states := livenessIn(t, body, apitest.StepStart); strings.Contains(read.path, "/issues") && !strings.Contains(read.path, s.vacant) && !slices.Equal(states, []string{"unknown null null"}) {
			t.Errorf("%s reads the claim's holder as %q, want unknown", read.path, states)
		}
	}
	for _, path := range append(slices.Clone(s.picks), "/api/v2/issues?claim=takeable&project="+apitest.SightSeen) {
		if answer := w.send(t, w.outsider, http.MethodGet, path, nil, ""); answer.Code < http.StatusInternalServerError {
			t.Errorf("%s while nobody can tell what its reader sees: %d %s, want a refusal", path, answer.Code, answer.Body)
		}
	}
}

func TestAPageOfTakeableIssuesShowsAgentsByTheAccessThatItWasReadBy(t *testing.T) {
	t.Parallel()
	hook := &apitest.AfterTheViewerRead{}
	held := &heldRoute{route: "session:" + apitest.SightHiddenSession}
	w := newReasonWorld(t, hook, func(w *reasonWorld) { w.routedIssues(t, []*heldRoute{held}) })
	hook.Act = func() {
		apitest.AccessWrite(t, w.Rig.Database, "make HIDDEN private again", func(tx pgx.Tx) error {
			_, _, err := access.SetVisibility(t.Context(), tx, w.Rig.Deps.Events, apitest.SightHidden, model.ProjectPrivate, model.Actor{Kind: "user", ID: "alice"})
			return err
		})
	}
	for _, list := range []string{"", "changed_after=0&"} {
		path := "/api/v2/issues?claim=takeable&include=check_in&" + list + "project=" + apitest.SightSeen
		reach := func() string { return reachesIn(t, w.read(t, w.outsider, path).Body.Bytes())[held.route] }
		w.HiddenNoLonger(t)
		if got, want := reach(), "live "+apitest.SightHiddenSession; got != want {
			t.Fatalf("control: %s reads %s as %q while no project is private, want %q", path, held.route, got, want)
		}
		hook.Ran.Store(false)
		hook.Armed.Store(true)
		if got, want := reach(), "no_holder null"; !hook.Ran.Load() || got != want {
			t.Errorf("%s reads %s as %q once the agent's project is private before the page (made so: %t), want %q", path, held.route, got, hook.Ran.Load(), want)
		}
	}
}
