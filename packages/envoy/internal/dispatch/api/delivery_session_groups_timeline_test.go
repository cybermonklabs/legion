package api

import (
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

type groupsTimeline struct {
	PRs []struct {
		ID           string   `json:"id"`
		Issue        *string  `json:"issue"`
		Sessions     []string `json:"sessions"`
		Priority     *string  `json:"priority"`
		PriorityFrom *string  `json:"priority_from"`
		ParentAgent  *string  `json:"parent_agent"`
	} `json:"prs"`
	FacetCounts     map[string]map[string]int `json:"facet_counts"`
	ColorCounts     map[string]map[string]int `json:"color_counts"`
	SessionGroups   []sessionGroupBody        `json:"session_groups"`
	SessionTitles   map[string]string         `json:"session_titles"`
	SessionPRCounts map[string]int            `json:"session_pr_counts"`
	Measures        struct {
		Measures struct {
			ReworkShare float64 `json:"rework_share"`
		} `json:"measures"`
	} `json:"measures"`
}

const groupsWindow = "from=2024-03-01T00:00:00Z&to=2024-03-02T00:00:00Z"

func seedGroupsTimeline(t *testing.T, database *store.Store, firstSessions []string, rework map[int]bool, titles map[string]string) {
	t.Helper()
	ctx := t.Context()
	if _, err := delivery.PutSettings(ctx, database.Pool, delivery.DeliverySettings{
		DeployRepo: "acme/widgets", DeployWorkflowPath: ".github/workflows/deploy.yml",
		ProductionJobNames: []string{"release"}, PRChecksWorkflowPath: ".github/workflows/pr-checks.yml",
		PopulationAuthors: []string{"octocat"},
	}, model.Actor{Kind: "system", ID: "test"}); err != nil {
		t.Fatalf("seed settings: %v", err)
	}
	merged := time.Date(2024, 3, 1, 12, 0, 0, 0, time.UTC)
	for index, session := range firstSessions {
		number := index + 1
		at := merged.Add(time.Duration(number) * time.Minute)
		sessions := []string{}
		if session != "" {
			sessions = []string{session}
		}
		if err := delivery.UpsertPullRequest(ctx, database.Pool, delivery.DeliveryPullRequest{
			Repo: "acme/widgets", Number: number, Title: "change " + strconv.Itoa(number),
			URL: "https://github.com/acme/widgets/pull/" + strconv.Itoa(number), Author: "octocat",
			MergedAt: &at, CreatedAt: &at, Sessions: sessions, Rework: rework[number],
		}); err != nil {
			t.Fatalf("seed PR #%d: %v", number, err)
		}
	}
	recordSessionTitles(t, database, merged.Add(-time.Hour), titles)
}

// storeTimelineAttribution records what GitHub says of a seeded pull request. Without it a credited issue is a claim
// that nothing has read, and the pull request is withheld from a reader who does not see every project.
func storeTimelineAttribution(t *testing.T, database *store.Store, number int, sessions []string, branch ...string) {
	t.Helper()
	var listed time.Time
	if err := database.Pool.QueryRow(t.Context(), `select updated_at from delivery_pull_requests where repo = 'acme/widgets' and number = $1`, number).Scan(&listed); err != nil {
		t.Fatal(err)
	}
	if err := delivery.StoreAttributionInputs(t.Context(), database.Pool, "acme/widgets", number, listed,
		delivery.AttributionInputs{BranchKeys: branch, HeadRepo: new("acme/widgets")}, sessions); err != nil {
		t.Fatal(err)
	}
}

func readGroupsTimeline(t *testing.T, database *store.Store, query string) groupsTimeline {
	t.Helper()
	return decodeDeliveryBody[groupsTimeline](t, database, deliveryLiveTimeline, query)
}

func subscribeRelationshipDeliveryView(t *testing.T, handler http.Handler, view DeliveryLiveView, login string) *socketClient {
	t.Helper()
	server := httptest.NewServer(handler)
	testcleanup.Add(t, server.Close)
	address := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws/live?" + url.Values{contracts.LiveSocketWebBuildParam: {"dev"}}.Encode()
	client := openLiveSocketAt(t, gws.DefaultDialer, address, asUser(login)).read()
	client.send(t, deliverySubscribe("delivery", view))
	return client
}

func readRelationshipDeliveryView(t *testing.T, handler http.Handler, view DeliveryLiveView, login string) json.RawMessage {
	t.Helper()
	client := subscribeRelationshipDeliveryView(t, handler, view, login)
	defer client.conn.Close()
	return client.snapshot(t, "delivery").Body
}

func assertRelationshipDeliveryViewRefusal(t *testing.T, handler http.Handler, view DeliveryLiveView, login string) {
	t.Helper()
	client := subscribeRelationshipDeliveryView(t, handler, view, login)
	defer client.conn.Close()
	client.refusal(t, "delivery", "RESTRICTED_MEMBER")
}

func (body groupsTimeline) parentAgents() map[string]string {
	agents := map[string]string{}
	for _, pr := range body.PRs {
		if pr.ParentAgent == nil {
			agents[pr.ID] = "<null>"
			continue
		}
		agents[pr.ID] = *pr.ParentAgent
	}
	return agents
}

func TestTimelineShowsAGroupAsTheParentAgentOfItsSessionsPRs(t *testing.T) {
	t.Parallel()
	_, database := newTestHandlerWithStore(t)
	seedGroupsTimeline(t, database, []string{"s1", "s2", "s3", ""}, map[int]bool{2: true}, map[string]string{
		"s1": "Planner one", "s2": "Planner two", "s3": "Reviewer",
	})
	group := createSessionGroup(t, database, "Planners", "s1", "s2")
	value := "group:" + group.ID

	body := readGroupsTimeline(t, database, groupsWindow)
	wantAgents := map[string]string{
		"acme/widgets#1": value, "acme/widgets#2": value, "acme/widgets#3": "Reviewer", "acme/widgets#4": "<null>",
	}
	if got := body.parentAgents(); !reflect.DeepEqual(got, wantAgents) {
		t.Errorf("parent_agent by PR = %v, want %v", got, wantAgents)
	}
	wantCounts := map[string]int{value: 2, "Reviewer": 1, deliveryNoSession: 1}
	if got := body.FacetCounts["parent_agent"]; !reflect.DeepEqual(got, wantCounts) {
		t.Errorf("facet_counts.parent_agent = %v, want %v", got, wantCounts)
	}
	if got := body.ColorCounts["parent_agent"]; !reflect.DeepEqual(got, wantCounts) {
		t.Errorf("color_counts.parent_agent = %v, want %v", got, wantCounts)
	}
	if got, want := body.FacetCounts["session"], map[string]int{"s1": 1, "s2": 1, "s3": 1}; !reflect.DeepEqual(got, want) {
		t.Errorf("facet_counts.session = %v, want each session apart %v", got, want)
	}
	if len(body.SessionGroups) != 1 || body.SessionGroups[0].ID != group.ID || body.SessionGroups[0].Name != "Planners" {
		t.Errorf("session_groups = %+v, want the one group", body.SessionGroups)
	}
	if want := map[string]string{"s1": "Planner one", "s2": "Planner two", "s3": "Reviewer"}; !reflect.DeepEqual(body.SessionTitles, want) {
		t.Errorf("session_titles = %v, want %v", body.SessionTitles, want)
	}
	if want := map[string]int{"s1": 1, "s2": 1, "s3": 1}; !reflect.DeepEqual(body.SessionPRCounts, want) {
		t.Errorf("session_pr_counts = %v, want %v", body.SessionPRCounts, want)
	}

	filtered := readGroupsTimeline(t, database, groupsWindow+"&parent_agent="+value)
	if got := deliveryPRIDsOf(filtered); !reflect.DeepEqual(got, []string{"acme/widgets#1", "acme/widgets#2"}) {
		t.Errorf("parent_agent=%s prs = %v, want #1 and #2", value, got)
	}
	if share := filtered.Measures.Measures.ReworkShare; math.Abs(share-0.5) > 1e-9 {
		t.Errorf("rework_share under parent_agent=%s = %v, want 0.5 (#2 of #1 and #2)", value, share)
	}
}

func TestALaterSessionTakingAGroupsNameStandsApart(t *testing.T) {
	t.Parallel()
	_, database := newTestHandlerWithStore(t)
	seedGroupsTimeline(t, database, []string{"s1", "s5"}, nil, map[string]string{"s1": "Planner", "s5": "Builder"})
	group := createSessionGroup(t, database, "Planner", "s1")
	recordSessionTitles(t, database, time.Date(2024, 3, 1, 13, 0, 0, 0, time.UTC), map[string]string{"s5": "Planner"})

	body := readGroupsTimeline(t, database, groupsWindow)
	value := "group:" + group.ID
	want := map[string]string{"acme/widgets#1": value, "acme/widgets#2": "Planner (s5)"}
	if got := body.parentAgents(); !reflect.DeepEqual(got, want) {
		t.Errorf("parent_agent by PR = %v, want %v", got, want)
	}
	if got, want := body.FacetCounts["parent_agent"], map[string]int{value: 1, "Planner (s5)": 1}; !reflect.DeepEqual(got, want) {
		t.Errorf("facet_counts.parent_agent = %v, want %v", got, want)
	}
}

func TestGroupedMeasuresMatchTheTimelines(t *testing.T) {
	t.Parallel()
	_, database := newTestHandlerWithStore(t)
	seedGroupsTimeline(t, database, []string{"s1", "s2", "s3"}, map[int]bool{2: true}, map[string]string{"s1": "One", "s2": "Two", "s3": "Three"})
	group := createSessionGroup(t, database, "Planners", "s1", "s2")
	query := groupsWindow + "&parent_agent=group:" + group.ID
	timeline := decodeDeliveryBody[struct {
		Measures deliveryMeasuresResponse `json:"measures"`
	}](t, database, deliveryLiveTimeline, query)
	got, want := timeline.Measures, getDeliveryMeasures(t, database, query)
	got.ComputedAt, want.ComputedAt = time.Time{}, time.Time{}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("timeline measures = %+v, want the measures view's %+v", got, want)
	}
	if math.Abs(want.Measures.ReworkShare-0.5) > 1e-9 {
		t.Errorf("measures rework_share = %v, want 0.5 over the group's two pull requests", want.Measures.ReworkShare)
	}
}

func deliveryPRIDsOf(body groupsTimeline) []string {
	ids := make([]string, len(body.PRs))
	for i, pr := range body.PRs {
		ids[i] = pr.ID
	}
	return ids
}

// TestAFullMemberReadsEachDeliveryViewWhileAProjectIsPrivate: a private project hides rows from a full member too, so
// the live reader then resolves priorities past hidden parents, which takes an owner rule that it has to declare.
func TestAFullMemberReadsEachDeliveryViewWhileAProjectIsPrivate(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	if !rig.served.deps.Store.Pool.IsRequest() {
		t.Fatal("the test server does not read its live views on the request pool")
	}
	seedGroupsTimeline(t, rig.database, []string{""}, nil, nil)
	hidden := rig.issue(t, privateTestProject, "Hidden parent", map[string]any{"priority": 2})
	visible := rig.issue(t, brokerTestProject, "Visible child", map[string]any{"parent": hidden})
	seedExec(t, rig.database, "credit the visible issue with the pull request", `
		update delivery_pull_requests set issue_key = $1 where repo = 'acme/widgets' and number = 1`, visible)
	storeTimelineAttribution(t, rig.database, 1, nil, visible)
	rig.makePrivate(t)
	seedMember(t, rig.database, rig.deps, "bob", "full", "")
	from := time.Date(2024, 3, 1, 0, 0, 0, 0, time.UTC)
	to := from.Add(24 * time.Hour)

	var timeline groupsTimeline
	if err := json.Unmarshal(readRelationshipDeliveryView(t, rig.handler, timelineRange(from, to, ""), "bob"), &timeline); err != nil {
		t.Fatalf("decode the timeline: %v", err)
	}
	if len(timeline.PRs) != 1 || timeline.PRs[0].Issue == nil || *timeline.PRs[0].Issue != visible ||
		timeline.PRs[0].Priority == nil || *timeline.PRs[0].Priority != "P2" || timeline.PRs[0].PriorityFrom != nil {
		t.Errorf("the timeline holds %+v, want one pull request of %s with the inherited P2 and no source", timeline.PRs, visible)
	}
	var measured deliveryMeasuresResponse
	if err := json.Unmarshal(readRelationshipDeliveryView(t, rig.handler, measuresRange(from, to, "priority=P2"), "bob"), &measured); err != nil {
		t.Fatalf("decode the measures: %v", err)
	}
	if got := measured.Measures.ChangeFailureRate.PerPR.Total; got != 1 {
		t.Errorf("the measures of the P2 work count %d pull requests, want the one whose P2 is inherited", got)
	}
	readRelationshipDeliveryView(t, rig.handler, livePipelineView(&to), "bob")
}

func TestDeliveryTimelineHidesGroupsWithHiddenMembers(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	seedExec(t, rig.database, "a visible timeline session", `
		insert into agent_sessions (id, project_key, placed_by_broker, person)
		values ('timeline-visible', $1, true, 'alice')`, brokerTestProject)
	seedExec(t, rig.database, "a hidden timeline session", `
		insert into agent_sessions (id, project_key, placed_by_broker, person)
		values ('timeline-hidden', $1, true, 'alice')`, privateTestProject)
	seedGroupsTimeline(t, rig.database, []string{"timeline-visible", "timeline-hidden", "timeline-visible", "timeline-visible"}, nil, map[string]string{
		"timeline-visible": "Visible planner", "timeline-hidden": "Hidden planner",
	})
	group := createSessionGroup(t, rig.database, "Mixed crew", "timeline-visible", "timeline-hidden")
	hiddenIssue := rig.issue(t, privateTestProject, "Hidden delivery attribution", map[string]any{"priority": 2})
	visibleIssue := rig.issue(t, brokerTestProject, "Visible inherited delivery", map[string]any{"parent": hiddenIssue})
	seedExec(t, rig.database, "hidden pull-request attribution", `
		update delivery_pull_requests set issue_key = $1, title = 'Private delivery payload'
		where repo = 'acme/widgets' and number = 3`, hiddenIssue)
	seedExec(t, rig.database, "visible pull-request inherited priority", `
		update delivery_pull_requests set issue_key = $1 where repo = 'acme/widgets' and number = 4`, visibleIssue)
	storeTimelineAttribution(t, rig.database, 1, []string{"timeline-visible", "timeline-hidden"})
	storeTimelineAttribution(t, rig.database, 2, []string{"timeline-hidden", "timeline-visible"})
	storeTimelineAttribution(t, rig.database, 4, []string{"timeline-visible"}, visibleIssue)
	rig.makePrivate(t)
	seedMember(t, rig.database, rig.deps, "bob", "full", "")
	seedMember(t, rig.database, rig.deps, "limited-timeline@example.com", "restricted", brokerTestProject)
	seedMember(t, rig.database, rig.deps, "limited-timeline@example.com", "restricted", "ACME")
	from := time.Date(2024, 3, 1, 0, 0, 0, 0, time.UTC)
	view := timelineRange(from, from.Add(24*time.Hour), "")
	var closed groupsTimeline
	if err := json.Unmarshal(readRelationshipDeliveryView(t, rig.handler, timelineRange(from, from.Add(25*time.Hour), ""), "bob"), &closed); err != nil {
		t.Fatalf("decode the timeline of a closed repository: %v", err)
	}
	if got := deliveryPRIDsOf(closed); !reflect.DeepEqual(got, []string{"acme/widgets#4"}) {
		t.Errorf("bob reads %v where a hidden project alone names the repository; want only #4, whose branch names a visible issue", got)
	}
	seedExec(t, rig.database, "open the repository to the visible project",
		`update projects set default_repo = 'acme/widgets' where key = $1`, brokerTestProject)
	filteredView := view
	query := "parent_agent=group:" + group.ID
	filteredView.Query = &query
	for _, person := range []string{"bob", "limited-timeline@example.com"} {
		if person == "limited-timeline@example.com" {
			assertRelationshipDeliveryViewRefusal(t, rig.handler, view, person)
			assertRelationshipDeliveryViewRefusal(t, rig.handler, filteredView, person)
			continue
		}
		response := readRelationshipDeliveryView(t, rig.handler, view, person)
		var body groupsTimeline
		if err := json.Unmarshal(response, &body); err != nil {
			t.Fatalf("decode timeline as %s: %v", person, err)
		}
		if len(body.SessionGroups) != 0 {
			t.Errorf("%s reads hidden mixed group %+v; want none", person, body.SessionGroups)
		}
		if strings.Contains(string(response), "Mixed crew") || strings.Contains(string(response), group.ID) {
			t.Errorf("%s timeline discloses hidden group %s: %s", person, group.ID, response)
		}
		for _, hidden := range []string{"timeline-hidden", "Hidden planner", hiddenIssue, "Private delivery payload", "acme/widgets#3"} {
			if strings.Contains(string(response), hidden) {
				t.Errorf("%s timeline discloses hidden nested identity %q: %s", person, hidden, response)
			}
		}
		for _, pr := range body.PRs {
			switch pr.ID {
			case "acme/widgets#1":
				if !reflect.DeepEqual(pr.Sessions, []string{"timeline-visible"}) {
					t.Errorf("%s visible first session PR retains hidden second session: %v", person, pr.Sessions)
				}
			case "acme/widgets#2":
				if !reflect.DeepEqual(pr.Sessions, []string{"timeline-visible"}) || pr.ParentAgent == nil || *pr.ParentAgent != "Visible planner" {
					t.Errorf("%s reads sessions=%v parent_agent=%s behind a hidden first session; want the visible session as the parent", person, pr.Sessions, body.parentAgents()[pr.ID])
				}
			case "acme/widgets#4":
				if pr.Issue == nil || *pr.Issue != visibleIssue || pr.Priority == nil || *pr.Priority != "P2" || pr.PriorityFrom != nil {
					t.Errorf("%s visible inherited PR lost its value or exposed its source: %+v", person, pr)
				}
			}
		}
		if got := deliveryPRIDsOf(body); !reflect.DeepEqual(got, []string{"acme/widgets#1", "acme/widgets#2", "acme/widgets#4"}) {
			t.Errorf("%s visible PRs = %v; want unchanged order without the hidden-attributed PR", person, got)
		}
		if got := body.parentAgents()["acme/widgets#1"]; got != "Visible planner" {
			t.Errorf("%s visible PR parent_agent = %q; want Visible planner", person, got)
		}
		if _, found := body.SessionTitles["timeline-hidden"]; found {
			t.Errorf("%s session_titles discloses the hidden session: %v", person, body.SessionTitles)
		}
		if _, found := body.SessionPRCounts["timeline-hidden"]; found {
			t.Errorf("%s session_pr_counts discloses the hidden session: %v", person, body.SessionPRCounts)
		}
		if got := body.FacetCounts["session"]["timeline-hidden"]; got != 0 {
			t.Errorf("%s session facet counts the hidden session %d times", person, got)
		}
		filtered := readRelationshipDeliveryView(t, rig.handler, filteredView, person)
		var selected groupsTimeline
		if err := json.Unmarshal(filtered, &selected); err != nil {
			t.Fatalf("decode filtered timeline as %s: %v", person, err)
		}
		if len(selected.PRs) != 0 {
			t.Errorf("%s parent_agent=group:%s selected %+v; want no PRs", person, group.ID, selected.PRs)
		}
	}
	authorized := readRelationshipDeliveryView(t, rig.handler, view, brokerTestPerson)
	var inside groupsTimeline
	if err := json.Unmarshal(authorized, &inside); err != nil {
		t.Fatalf("decode authorized timeline: %v", err)
	}
	if len(inside.SessionGroups) != 1 || inside.SessionGroups[0].ID != group.ID {
		t.Fatalf("authorized timeline reader session_groups = %+v; want %s", inside.SessionGroups, group.ID)
	}
	if got := deliveryPRIDsOf(inside); !reflect.DeepEqual(got, []string{"acme/widgets#1", "acme/widgets#2", "acme/widgets#3", "acme/widgets#4"}) {
		t.Errorf("authorized reader lost attributed pull requests: %v", got)
	}
	var storedSessions []string
	if err := rig.database.Pool.QueryRow(t.Context(), `select sessions from delivery_pull_requests where repo = 'acme/widgets' and number = 2`).Scan(&storedSessions); err != nil || !reflect.DeepEqual(storedSessions, []string{"timeline-hidden", "timeline-visible"}) {
		t.Errorf("reader projection changed stored sessions to %v: %v", storedSessions, err)
	}
}

// The outsider's whole answer is compared, since a field left empty for a hidden session, beside the sessions that
// are shown, tells its reader that there is one.
func TestAHiddenSessionLeavesNoGapInTheDeliveryViews(t *testing.T) {
	t.Parallel()
	const visible, hidden, outsider = "gap-visible", "gap-hidden", "bob"
	from := time.Date(2024, 3, 1, 0, 0, 0, 0, time.UTC)
	merged := from.Add(12 * time.Hour)
	world := func(withHidden bool) *privateProjectRig {
		rig := newPrivateProjectRig(t, testServerOptions{})
		projects, titles := map[string]string{visible: brokerTestProject}, map[string]string{visible: "Visible planner"}
		if withHidden {
			projects[hidden], titles[hidden] = privateTestProject, "Hidden planner"
		}
		for session, project := range projects {
			seedExec(t, rig.database, "the session "+session, `
				insert into agent_sessions (id, project_key, placed_by_broker, person) values ($1, $2, true, 'alice')`, session, project)
		}
		seedGroupsTimeline(t, rig.database, nil, nil, titles)
		for index, sessions := range [][]string{{hidden, visible}, {hidden}, {visible}, {}} {
			if !withHidden {
				sessions = slices.DeleteFunc(sessions, func(id string) bool { return id == hidden })
			}
			number := index + 1
			at := merged.Add(time.Duration(number) * time.Minute)
			if err := delivery.UpsertPullRequest(t.Context(), rig.database.Pool, delivery.DeliveryPullRequest{
				Repo: "acme/widgets", Number: number, Title: "change " + strconv.Itoa(number),
				URL: "https://github.com/acme/widgets/pull/" + strconv.Itoa(number), Author: "octocat",
				MergedAt: &at, CreatedAt: &at,
			}); err != nil {
				t.Fatalf("seed PR #%d: %v", number, err)
			}
			var updated time.Time
			if err := rig.database.Pool.QueryRow(t.Context(), `select updated_at from delivery_pull_requests where repo = 'acme/widgets' and number = $1`, number).Scan(&updated); err != nil {
				t.Fatal(err)
			}
			if err := delivery.StoreAttributionInputs(t.Context(), rig.database.Pool, "acme/widgets", number, updated,
				delivery.AttributionInputs{HeadRepo: new("acme/widgets")}, sessions); err != nil {
				t.Fatalf("attribute PR #%d to %v: %v", number, sessions, err)
			}
		}
		seedExec(t, rig.database, "the repository of the visible project",
			`update projects set default_repo = 'acme/widgets' where key = $1`, brokerTestProject)
		rig.makePrivate(t)
		seedMember(t, rig.database, rig.deps, outsider, "full", "")
		return rig
	}
	holding, never := world(true), world(false)
	timeline := func(rig *privateProjectRig, login string) groupsTimeline {
		var body groupsTimeline
		if err := json.Unmarshal(readRelationshipDeliveryView(t, rig.handler, timelineRange(from, from.Add(24*time.Hour), ""), login), &body); err != nil {
			t.Fatalf("decode the timeline as %s: %v", login, err)
		}
		return body
	}

	if inside := timeline(holding, brokerTestPerson); !reflect.DeepEqual(inside.SessionPRCounts, map[string]int{hidden: 2, visible: 1}) {
		t.Fatalf("a reader of both projects reads session_pr_counts %v, want the hidden session first on two pull requests", inside.SessionPRCounts)
	}
	outside := timeline(holding, outsider)
	if got, want := outside.parentAgents(), map[string]string{
		"acme/widgets#1": "Visible planner", "acme/widgets#2": "<null>", "acme/widgets#3": "Visible planner", "acme/widgets#4": "<null>",
	}; !reflect.DeepEqual(got, want) {
		t.Errorf("the outsider's parent_agent by PR = %v, want %v", got, want)
	}
	if got, want := outside.FacetCounts["parent_agent"], map[string]int{"Visible planner": 2, deliveryNoSession: 2}; !reflect.DeepEqual(got, want) {
		t.Errorf("the outsider's facet_counts.parent_agent = %v, want %v", got, want)
	}
	if want := map[string]int{visible: 2}; !reflect.DeepEqual(outside.SessionPRCounts, want) {
		t.Errorf("the outsider's session_pr_counts = %v, want %v", outside.SessionPRCounts, want)
	}
	if want := map[string]string{visible: "Visible planner"}; !reflect.DeepEqual(outside.SessionTitles, want) {
		t.Errorf("the outsider's session_titles = %v, want %v", outside.SessionTitles, want)
	}

	byPlanner := "parent_agent=" + url.QueryEscape("Visible planner")
	for _, read := range []struct {
		name string
		view DeliveryLiveView
	}{
		{"every pull request", timelineRange(from, from.Add(24*time.Hour), "")},
		{"one parent agent", timelineRange(from, from.Add(24*time.Hour), byPlanner)},
		{"no session", timelineRange(from, from.Add(24*time.Hour), "parent_agent="+deliveryNoSession)},
		{"the hidden session", timelineRange(from, from.Add(24*time.Hour), "session="+hidden)},
		{"waiting under one parent agent", timelineRange(merged.Add(time.Hour), merged.Add(25*time.Hour), byPlanner)},
		{"the measures of one parent agent", measuresRange(from, from.Add(24*time.Hour), byPlanner)},
	} {
		t.Run(read.name, func(t *testing.T) {
			got := readRelationshipDeliveryView(t, holding.handler, read.view, outsider)
			want := readRelationshipDeliveryView(t, never.handler, read.view, outsider)
			if !reflect.DeepEqual(withoutComputedAt(t, got), withoutComputedAt(t, want)) {
				t.Errorf("the hidden session shows in the outsider's answer:\nwith it:    %s\nwithout it: %s", got, want)
			}
		})
	}
}

func TestSessionGroupSocketReadUsesItsReader(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	seedExec(t, rig.database, "a hidden socket group member", `
		insert into agent_sessions (id, project_key, placed_by_broker, person)
		values ('socket-hidden-session', $1, true, 'alice')`, privateTestProject)
	createSessionGroup(t, rig.database, "Socket private crew", "socket-hidden-session")
	rig.makePrivate(t)
	requests := storetest.Request(t, rig.database)
	for _, viewer := range []*model.Viewer{
		nil,
		{Open: true, Person: "bob", Sees: []string{brokerTestProject}},
		{Person: "limited-socket", Sees: []string{brokerTestProject}},
	} {
		ctx := model.WithSocketReader(store.WithSystemWork(t.Context()), model.Actor{Kind: "user", ID: "bob", Viewer: viewer})
		groups, err := delivery.ListSessionGroups(ctx, requests.Pool)
		if err != nil || len(groups) != 0 {
			t.Fatalf("socket reader %+v reads groups %+v, error %v; want none", viewer, groups, err)
		}
	}
	ctx := model.WithSocketReader(store.WithSystemWork(t.Context()), model.Actor{
		Kind: "user", ID: "alice",
		Viewer: &model.Viewer{Open: true, Person: "alice", Sees: []string{brokerTestProject, privateTestProject}},
	})
	groups, err := delivery.ListSessionGroups(ctx, requests.Pool)
	if err != nil || len(groups) != 1 || groups[0].Name != "Socket private crew" {
		t.Fatalf("authorized socket reader reads groups %+v, error %v; want the private crew", groups, err)
	}
}
