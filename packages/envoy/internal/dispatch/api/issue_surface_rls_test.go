//go:build testhooks

package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestIssueSurfaceHidesUnseenIssuesUnderRLS(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	parent := rig.issue(t, privateTestProject, "Secret priority ancestor", map[string]any{"priority": 1})
	blocker := rig.issue(t, privateTestProject, "Secret outside blocker", nil)
	visibleBlocker := rig.issue(t, brokerTestProject, "Visible outside blocker", nil)
	focus := rig.issue(t, brokerTestProject, "Visible issue with complete fields", map[string]any{
		"parent": parent, "blocked_by": []string{blocker, visibleBlocker},
		"labels": []string{"kept"}, "due_date": "2027-01-02", "spec": "# Visible specification\n\n- [ ] Keep this task.\n",
	})
	child := rig.issue(t, brokerTestProject, "Visible child", map[string]any{
		"parent": focus, "blocked_by": []string{blocker, visibleBlocker},
	})
	hiddenChild := rig.issue(t, privateTestProject, "Secret child title", map[string]any{"parent": focus})
	dependent := rig.issue(t, brokerTestProject, "Visible dependent", map[string]any{"blocked_by": []string{focus}})
	hiddenDependent := rig.issue(t, privateTestProject, "Secret dependent title", map[string]any{"blocked_by": []string{focus}})
	prefixed := brokerTestProject + "-900"
	seedIssueWriteRowIn(t, rig.database, privateTestProject, prefixed, "", "triage", "zz", new(2))
	seedExec(t, rig.database, "title the private ancestor", `update issues set title = 'Secret ancestor with public key prefix' where key = $1`, prefixed)
	prefixedChild := rig.issue(t, brokerTestProject, "Visible child of the prefixed ancestor", map[string]any{"parent": prefixed})
	seedExec(t, rig.database, "link external issue references", `insert into issue_external_links(issue_key,url,kind) values
		($1,'https://github.com/example/rls/issues/10','url'),
		($1,'https://github.com/example/rls/issues/11','url'),
		($2,'https://github.com/example/rls/pull/11','url')`, blocker, focus)
	rig.makePrivate(t)
	seedMember(t, rig.database, rig.deps, sightRestricted, "restricted", brokerTestProject)
	outside := func(path string) *httptest.ResponseRecorder {
		return dispatchRequest(t, rig.handler, http.MethodGet, path, nil, "bob")
	}
	inside := func(path string) *httptest.ResponseRecorder {
		return rig.asPerson(t, http.MethodGet, path, nil)
	}
	hidden := []string{parent, blocker, hiddenChild, hiddenDependent, prefixed,
		"Secret priority ancestor", "Secret outside blocker", "Secret child title", "Secret dependent title", "Secret ancestor with public key prefix"}
	concealed := func(response *httptest.ResponseRecorder) {
		t.Helper()
		requireTaken(t, "read the visible issue surface", response, http.StatusOK)
		for _, marker := range hidden {
			if strings.Contains(response.Body.String(), marker) {
				t.Errorf("answer exposes %q: %s", marker, response.Body)
			}
		}
	}
	checkFields := func(issue model.Issue, authorized bool) {
		t.Helper()
		if issue.Key != focus || issue.Title != "Visible issue with complete fields" || issue.PrimaryArtifactID == "" ||
			!slices.Contains(issue.Labels, "kept") || issue.DueDate == nil || *issue.DueDate != "2027-01-02" ||
			issue.ResolvedPriority == nil || *issue.ResolvedPriority != 1 || issue.Priority != nil {
			t.Errorf("visible fields or inherited priority changed: %+v", issue)
		}
		want := []string{visibleBlocker}
		if authorized {
			want = append(want, blocker)
			slices.Sort(want)
			if issue.Parent == nil || *issue.Parent != parent || issue.PriorityFrom == nil || *issue.PriorityFrom != parent {
				t.Errorf("authorized ancestor fields missing: %+v", issue)
			}
		} else if issue.Parent != nil || issue.PriorityFrom != nil {
			t.Errorf("hidden ancestor identity remains: %+v", issue)
		}
		if !slices.Equal(issue.BlockedBy, want) || !slices.Equal(issue.Needs, want) {
			t.Errorf("dependency fields = %v / %v, want %v", issue.BlockedBy, issue.Needs, want)
		}
	}

	t.Run("details and relationship projections", func(t *testing.T) {
		for _, version := range []string{"v1", "v2"} {
			path := "/api/" + version + "/issues/" + focus
			if version == "v2" {
				path += "?include=blocks,children,progress,blocker_evidence"
			}
			for _, authorized := range []bool{false, true} {
				response := outside(path)
				if authorized {
					response = inside(path)
				} else {
					concealed(response)
				}
				requireTaken(t, "read issue details", response, http.StatusOK)
				answer := decodeBody[struct {
					issueDetail
					BlockerEvidence *issueBlockerEvidence `json:"blocker_evidence"`
				}](t, response)
				checkFields(answer.Issue, authorized)
				wantBlocks := []string{dependent}
				wantChildren := []string{child}
				if authorized {
					wantBlocks = append(wantBlocks, hiddenDependent)
					wantChildren = append(wantChildren, hiddenChild)
					slices.Sort(wantBlocks)
					slices.Sort(wantChildren)
				}
				if !slices.Equal(answer.Blocks, wantBlocks) {
					t.Errorf("%s blocks = %v, want %v", version, answer.Blocks, wantBlocks)
				}
				var gotChildren []string
				for _, row := range answer.Children {
					gotChildren = append(gotChildren, row.Key)
					if row.Key == child && (!slices.Contains(row.Needs, visibleBlocker) || len(row.Blockers) != 1+boolInt(authorized)) {
						t.Errorf("child dependencies lost visible fields: %+v", row)
					}
				}
				if !slices.Equal(gotChildren, wantChildren) {
					t.Errorf("%s children = %v, want %v", version, gotChildren, wantChildren)
				}
				if answer.Progress.Children == nil || answer.Progress.Children.Total != len(wantChildren) {
					t.Errorf("visible child totals = %+v, want %d", answer.Progress.Children, len(wantChildren))
				}
				if version == "v2" {
					if answer.BlockerEvidence == nil {
						t.Fatalf("v2 blocker_evidence missing: %s", response.Body)
					}
					var gotDependents []string
					for _, dep := range answer.BlockerEvidence.Dependents {
						gotDependents = append(gotDependents, dep.Key)
					}
					if !slices.Equal(gotDependents, wantBlocks) {
						t.Errorf("v2 blocker_evidence dependents = %v, want %v", gotDependents, wantBlocks)
					}
				}
			}
		}
		rowRead := outside("/api/v2/issues/" + focus + "?exclude=artifacts")
		concealed(rowRead)
		checkFields(decodeBody[model.Issue](t, rowRead), false)
		checkFields(decodeBody[model.Issue](t, inside("/api/v2/issues/"+focus+"?exclude=artifacts")), true)
	})

	t.Run("lists totals pages and prefixed ancestor", func(t *testing.T) {
		wantPublic := []string{visibleBlocker, focus, child, dependent, prefixedChild}
		slices.Sort(wantPublic)
		for _, path := range []string{"/api/v1/issues", "/api/v2/issues", "/api/v2/projects/" + brokerTestProject + "/issues"} {
			readPage := func(response *httptest.ResponseRecorder) ([]displaymodel.IssueSummary, int) {
				t.Helper()
				requireTaken(t, "read the issue list", response, http.StatusOK)
				if strings.HasPrefix(path, "/api/v1/") {
					page := decodeBody[displaymodel.IssueSummaryPage](t, response)
					return page.Issues, page.Total
				}
				page := decodeBody[page[displaymodel.IssueSummary]](t, response)
				return page.Items, page.Total
			}
			response := outside(path + "?limit=20")
			concealed(response)
			rows, total := readPage(response)
			var keys []string
			for _, row := range rows {
				keys = append(keys, row.Key)
				if row.Key == focus && (row.Parent != nil || row.PriorityFrom != nil || row.ResolvedPriority == nil || *row.ResolvedPriority != 1 ||
					!slices.Equal(row.BlockedBy, []string{visibleBlocker}) || !slices.Equal(row.Needs, []string{visibleBlocker})) {
					t.Errorf("list projection lost priority or kept hidden identities: %+v", row)
				}
				if row.Key == prefixedChild && (row.Parent != nil || row.PriorityFrom != nil || row.ResolvedPriority == nil || *row.ResolvedPriority != 2) {
					t.Errorf("public-prefix ancestor projection = %+v", row)
				}
			}
			slices.Sort(keys)
			if total != len(wantPublic) || !slices.Equal(keys, wantPublic) {
				t.Errorf("%s keys/total = %v/%d, want %v/%d", path, keys, total, wantPublic, len(wantPublic))
			}
			var paged []string
			for offset := range len(wantPublic) + 1 {
				response := outside(fmt.Sprintf("%s?limit=1&offset=%d", path, offset))
				concealed(response)
				rows, total := readPage(response)
				wantCount := 1
				if offset == len(wantPublic) {
					wantCount = 0
				}
				if len(rows) != wantCount || total != len(wantPublic) {
					t.Errorf("%s offset %d = %d rows / total %d", path, offset, len(rows), total)
				}
				for _, row := range rows {
					paged = append(paged, row.Key)
				}
			}
			slices.Sort(paged)
			if !slices.Equal(paged, wantPublic) {
				t.Errorf("paged keys = %v, want %v", paged, wantPublic)
			}
			priorityRows, priorityTotal := readPage(outside(path + "?priority=1&limit=20"))
			if priorityTotal != 2 || len(priorityRows) != 2 {
				t.Errorf("inherited-priority filter has %d/%d rows, want focus and visible child", len(priorityRows), priorityTotal)
			}
			_, authorizedTotal := readPage(inside(path + "?limit=20"))
			wantTotal := 10
			if strings.Contains(path, "/projects/") {
				wantTotal = len(wantPublic)
			}
			if authorizedTotal != wantTotal {
				t.Errorf("authorized total = %d, want %d", authorizedTotal, wantTotal)
			}
		}
		for _, path := range []string{"/api/v1/issues?order=rank&limit=20", "/api/v2/issues?sort=rank&limit=20", "/api/v2/issues?project=" + brokerTestProject + "&sort=rank&limit=20"} {
			concealed(outside(path))
		}
		for _, path := range []string{"/api/v1/issues?limit=20", "/api/v2/issues?limit=20"} {
			response := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, sightRestricted)
			concealed(response)
			if strings.HasPrefix(path, "/api/v1/") {
				answer := decodeBody[displaymodel.IssueSummaryPage](t, response)
				if answer.Total != len(wantPublic) || len(answer.Issues) != len(wantPublic) {
					t.Errorf("restricted member v1 list has hidden totals or omits visible issues: %s", response.Body)
				}
			} else {
				answer := decodeBody[page[displaymodel.IssueSummary]](t, response)
				if answer.Total != len(wantPublic) || len(answer.Items) != len(wantPublic) {
					t.Errorf("restricted member v2 list has hidden totals or omits visible issues: %s", response.Body)
				}
			}
		}
		concealed(outside("/api/v1/issues"))
		for _, version := range []string{"v1", "v2"} {
			response := outside("/api/" + version + "/issues/" + prefixedChild)
			concealed(response)
			issue := decodeBody[model.Issue](t, response)
			if issue.Parent != nil || issue.PriorityFrom != nil || issue.ResolvedPriority == nil || *issue.ResolvedPriority != 2 {
				t.Errorf("detail reveals public-prefix ancestor or loses its priority: %+v", issue)
			}
		}
	})

	t.Run("maps summaries and trees", func(t *testing.T) {
		for _, version := range []string{"v1", "v2"} {
			path := "/api/" + version + "/issues/" + focus + "/map"
			response := outside(path)
			concealed(response)
			answer := decodeBody[issueMapResponse](t, response)
			if len(answer.Lanes) != 1 || len(answer.Lanes[0].Cards) != 1 || answer.Lanes[0].Cards[0].Key != child ||
				answer.Lanes[0].Cards[0].ResolvedPriority == nil || *answer.Lanes[0].Cards[0].ResolvedPriority != 1 || answer.Lanes[0].Cards[0].PriorityFrom != nil ||
				len(answer.Outside) != 1 || answer.Outside[0].Key != visibleBlocker || !slices.Equal(answer.Outside[0].WaitedOnBy, []string{child}) {
				t.Errorf("visible map lost card/priority/outside relationship: %s", response.Body)
			}
			allowed := inside(path)
			requireTaken(t, "authorized map", allowed, http.StatusOK)
			for _, key := range []string{child, hiddenChild, blocker, visibleBlocker, parent} {
				if !strings.Contains(allowed.Body.String(), key) {
					t.Errorf("authorized map omits %s: %s", key, allowed.Body)
				}
			}
		}
		summary := outside("/api/v1/issues/" + focus + "/summary")
		concealed(summary)
		if read := decodeBody[issueSummary](t, summary); read.Key != focus || read.Title != "Visible issue with complete fields" || len(read.Documents) != 1 || !read.Documents[0].Primary {
			t.Errorf("visible summary incomplete: %s", summary.Body)
		}
		for _, suffix := range []string{"", "?kind=issue"} {
			response := outside("/api/v2/issues/" + focus + "/tree" + suffix)
			concealed(response)
			if !strings.Contains(response.Body.String(), focus) || suffix != "" && !strings.Contains(response.Body.String(), child) {
				t.Errorf("visible tree incomplete: %s", response.Body)
			}
			response = inside("/api/v2/issues/" + focus + "/tree" + suffix)
			requireTaken(t, "authorized tree", response, http.StatusOK)
			if suffix != "" && !strings.Contains(response.Body.String(), hiddenChild) {
				t.Errorf("authorized child tree omits %s: %s", hiddenChild, response.Body)
			}
		}
	})

	t.Run("hidden equals missing with conditional headers", func(t *testing.T) {
		for _, shape := range []string{
			"/api/v1/issues/%s", "/api/v2/issues/%s", "/api/v1/issues/%s/map", "/api/v2/issues/%s/map",
			"/api/v1/issues/%s/summary", "/api/v2/issues/%s/tree", "/api/v2/issues/%s/tree?kind=issue",
		} {
			authorized := inside(fmt.Sprintf(shape, blocker))
			requireTaken(t, "authorized hidden target", authorized, http.StatusOK)
			for _, validator := range []string{"", authorized.Header().Get("ETag"), `"another-reader"`} {
				read := func(key string) *httptest.ResponseRecorder {
					request := newDispatchRequest(t, http.MethodGet, fmt.Sprintf(shape, key), nil, "bob")
					if validator != "" {
						request.Header.Set("If-None-Match", validator)
					}
					return rig.serve(request)
				}
				hidden, missing := read(blocker), read("NONE-199999")
				if hidden.Code != http.StatusNotFound || hidden.Code != missing.Code || hidden.Body.String() != missing.Body.String() ||
					!sightSameHeaders(hidden.Header(), sightCall{sent: []string{blocker}}, missing.Header(), sightCall{sent: []string{"NONE-199999"}}) {
					t.Errorf("%s hidden = %d %s %v, missing = %d %s %v", shape, hidden.Code, hidden.Body, hidden.Header(), missing.Code, missing.Body, missing.Header())
				}
			}
		}
		for _, path := range []string{
			"/api/v1/issues/" + focus, "/api/v2/issues/" + focus,
			"/api/v1/issues/" + focus + "/map", "/api/v2/issues/" + focus + "/map",
			"/api/v1/issues", "/api/v2/issues", "/api/v2/projects/" + brokerTestProject + "/issues",
			"/api/v2/issues/" + focus + "/tree?kind=issue",
		} {
			authorized := inside(path)
			requireTaken(t, "authorized visible ETag read", authorized, http.StatusOK)
			authorizedTag := authorized.Header().Get("ETag")
			if authorizedTag == "" {
				continue
			}
			request := newDispatchRequest(t, http.MethodGet, path, nil, "bob")
			request.Header.Set("If-None-Match", authorizedTag)
			outsider := rig.serve(request)
			concealed(outsider)
			outsiderTag := outsider.Header().Get("ETag")
			if outsiderTag == "" || outsiderTag == authorizedTag {
				t.Errorf("%s reused authorized ETag %q for restricted outsider answer", path, outsiderTag)
			}
			repeat := newDispatchRequest(t, http.MethodGet, path, nil, "bob")
			repeat.Header.Set("If-None-Match", outsiderTag)
			if notModified := rig.serve(repeat); notModified.Code != http.StatusNotModified {
				t.Errorf("%s conditional repeat answered %d, want 304", path, notModified.Code)
			}
		}
	})

	t.Run("references and authorized ambiguity", func(t *testing.T) {
		for _, ref := range []string{blocker, "example/rls#10"} {
			hidden := outside("/api/v1/issues/resolve?ref=" + url.QueryEscape(ref))
			missing := outside("/api/v1/issues/resolve?ref=example/rls%239999")
			if hidden.Code != http.StatusNotFound || hidden.Code != missing.Code || hidden.Body.String() != missing.Body.String() ||
				!sightSameHeaders(hidden.Header(), sightCall{sent: []string{url.QueryEscape(ref)}}, missing.Header(), sightCall{sent: []string{url.QueryEscape("example/rls#9999")}}) {
				t.Errorf("hidden resolution differs from missing: %d %s %v / %d %s %v", hidden.Code, hidden.Body, hidden.Header(), missing.Code, missing.Body, missing.Header())
			}
			allowed := inside("/api/v1/issues/resolve?ref=" + url.QueryEscape(ref))
			requireTaken(t, "authorized external reference", allowed, http.StatusOK)
			if answer := decodeBody[issueRefResolved](t, allowed); answer.Key != blocker {
				t.Errorf("authorized ref resolves %q, want %q", answer.Key, blocker)
			}
			response := outside("/api/v2/issues?ref=" + url.QueryEscape(ref))
			concealed(response)
			if page := decodeBody[page[displaymodel.IssueSummary]](t, response); len(page.Items) != 0 || page.Total != 0 {
				t.Errorf("hidden v2 ref contributes rows: %s", response.Body)
			}
		}
		mixed := outside("/api/v1/issues/resolve?ref=example/rls%2311")
		requireTaken(t, "visible match beside hidden external match", mixed, http.StatusOK)
		if got := decodeBody[issueRefResolved](t, mixed); got.Key != focus {
			t.Errorf("mixed reference resolves %q, want %q", got.Key, focus)
		}
		ambiguous := inside("/api/v1/issues/resolve?ref=example/rls%2311")
		if ambiguous.Code != http.StatusBadRequest || !strings.Contains(ambiguous.Body.String(), blocker) || !strings.Contains(ambiguous.Body.String(), focus) {
			t.Errorf("authorized ambiguity changed: %d %s", ambiguous.Code, ambiguous.Body)
		}
		page := decodeBody[page[displaymodel.IssueSummary]](t, outside("/api/v2/issues?ref=example/rls%2311"))
		if page.Total != 1 || len(page.Items) != 1 || page.Items[0].Key != focus {
			t.Errorf("visible v2 ref page = %+v", page)
		}
	})
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

func TestIssueProjectionPreservesTheCallersRelationshipSlices(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	hidden := rig.issue(t, privateTestProject, "Hidden blocker", nil)
	visible := rig.issue(t, brokerTestProject, "Visible blocker", nil)
	rig.makePrivate(t)
	_, _, _, served := newRegisteredTestServer(t, testServerOptions{store: rig.database})
	ctx := withRequestViewer(served.requestContext(t.Context()), model.BrowserActor("bob"))
	if _, err := served.requestViewer(ctx); err != nil {
		t.Fatal(err)
	}
	dependencies := []string{hidden, visible}
	original := slices.Clone(dependencies)
	issue := model.Issue{BlockedBy: dependencies, Needs: dependencies}
	projectWrittenIssue(ctx, served.deps.Store.Pool, &issue)
	if !reflect.DeepEqual(dependencies, original) || !slices.Equal(issue.BlockedBy, []string{visible}) || !slices.Equal(issue.Needs, []string{visible}) {
		t.Errorf("projection changed shared input or retained hidden target: input=%v issue=%+v", dependencies, issue)
	}
}

func TestIssueHistoryKeepsHiddenInheritanceUnderRLS(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	createTestPriority(t, rig.handler, map[string]any{"id": "historic-goal", "title": "Historic goal", "description": "Keep inheritance."}, brokerTestPerson)
	ancestor := rig.issue(t, privateTestProject, "Private historical ancestor", map[string]any{"priority": 1, "advances": []string{"historic-goal"}})
	child := rig.issue(t, brokerTestProject, "Visible historical child", map[string]any{"parent": ancestor})
	cut := databaseCut(t, rig.database)
	awaitDatabasePast(t, rig.database, cut.Time())
	asOfWrite(t, rig.handler, http.MethodPatch, "/api/v1/issues/"+ancestor, map[string]any{"priority": 3}, brokerTestPerson)
	rig.makePrivate(t)

	for _, path := range []string{
		"/api/v1/issues/" + child,
		"/api/v1/issues?project=" + brokerTestProject + "&priority=1",
		"/api/v1/issues?project=" + brokerTestProject + "&advances=historic-goal",
		"/api/v1/issues?project=" + brokerTestProject + "&order=rank",
	} {
		response := dispatchRequest(t, rig.handler, http.MethodGet, withAsOf(t, path, cut), nil, "bob")
		requireTaken(t, "read hidden inheritance at the cut", response, http.StatusOK)
		if strings.Contains(response.Body.String(), ancestor) || strings.Contains(response.Body.String(), "Private historical ancestor") {
			t.Errorf("history exposes its hidden ancestor: %s", response.Body)
		}
		if !strings.Contains(response.Body.String(), child) || !strings.Contains(response.Body.String(), `"resolved_priority":1`) {
			t.Errorf("history loses the visible child's old inherited priority: %s", response.Body)
		}
	}
}

func TestIssueAdvancesKeepHiddenInheritanceUnderRLS(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	createTestPriority(t, rig.handler, map[string]any{"id": "kept-goal", "title": "Kept goal", "description": "Keep inheritance."}, brokerTestPerson)
	ancestor := rig.issue(t, privateTestProject, "Private priority origin", map[string]any{"priority": 1, "advances": []string{"kept-goal"}})
	child := rig.issue(t, brokerTestProject, "Visible inherited advance", map[string]any{"parent": ancestor})
	owner := rig.issue(t, brokerTestProject, "Visible restated advance", map[string]any{"parent": ancestor, "advances": []string{"kept-goal"}})
	rig.makePrivate(t)
	seedExec(t, rig.database, "pin both visible issues", `insert into user_issue_state (login, issue_key, pinned) select 'bob', unnest($1::text[]), true`, []string{child, owner})
	want := []string{child, owner}
	slices.Sort(want)

	project := "project=" + brokerTestProject
	read := func(path string) (keys []string, total int, after string) {
		t.Helper()
		response := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, "bob")
		requireTaken(t, "list hidden inherited values", response, http.StatusOK)
		var rows []displaymodel.IssueSummary
		switch {
		case strings.HasPrefix(path, "/api/v2/"):
			page := decodeBody[page[displaymodel.IssueSummary]](t, response)
			rows, total = page.Items, page.Total
		case strings.Contains(path, "limit="):
			page := decodeBody[displaymodel.IssueSummaryPage](t, response)
			rows, total, after = page.Issues, page.Total, page.NextAfter
		default:
			rows = decodeBody[[]displaymodel.IssueSummary](t, response)
			total = len(rows)
		}
		for _, row := range rows {
			keys = append(keys, row.Key)
			if row.ResolvedPriority == nil || *row.ResolvedPriority != 1 || row.PriorityFrom != nil || row.Parent != nil {
				t.Errorf("%s disclosed source or lost priority: %+v", path, row)
			}
			if inherits := slices.Equal(row.Advances, []model.IssueAdvance{{ID: "kept-goal", Inherited: true}}); row.Key == child && inherits == strings.HasPrefix(path, "/api/v2/") {
				t.Errorf("%s child advances = %+v", path, row.Advances)
			}
		}
		if strings.Contains(response.Body.String(), ancestor) {
			t.Errorf("%s names the hidden ancestor: %s", path, response.Body)
		}
		return keys, total, after
	}
	listed := func(path string) []string {
		v2 := strings.HasPrefix(path, "/api/v2/")
		switch {
		case strings.Contains(path, "advances=none") && v2:
			return []string{child}
		case strings.Contains(path, "advances=none"):
			return nil
		case strings.Contains(path, "advances=") && v2:
			return []string{owner}
		}
		return want
	}
	paths := []string{
		"/api/v1/issues?advances=kept-goal", "/api/v1/issues?advances=kept-goal&limit=20",
		"/api/v1/issues?" + project + "&order=rank&limit=20", "/api/v2/issues?" + project + "&sort=rank&limit=20",
		"/api/v2/issues?" + project + "&sort=-rank&limit=20", "/api/v2/issues?" + project + "&sort=-status&limit=20",
	}
	for _, filter := range []string{"advances=kept-goal", "advances=any", "advances=none", "priority=1", "pinned=true", "key=" + child + "&key=" + owner, "changed_after=0"} {
		paths = append(paths, "/api/v1/issues?"+project+"&"+filter, "/api/v2/issues?"+project+"&"+filter)
	}
	for _, path := range paths {
		keys, total, _ := read(path)
		slices.Sort(keys)
		if want := listed(path); !slices.Equal(keys, want) || total != len(want) && !strings.Contains(path, "changed_after=") {
			t.Errorf("%s keys/total = %v/%d, want %v/%d", path, keys, total, want, len(want))
		}
	}
	for _, path := range []string{"/api/v1/issues?advances=kept-goal&limit=1", "/api/v2/issues?advances=kept-goal&limit=1"} {
		want := listed(path)
		for offset := range 3 {
			if keys, total, _ := read(fmt.Sprintf("%s&offset=%d", path, offset)); len(keys) != min(1, max(0, len(want)-offset)) || total != len(want) {
				t.Errorf("%s offset %d = %v of %d, want one of the %d from there", path, offset, keys, total, len(want))
			}
		}
	}
	first, _, after := read("/api/v1/issues?advances=kept-goal&limit=1")
	second, total, _ := read("/api/v1/issues?advances=kept-goal&limit=1&after=" + url.QueryEscape(after))
	keys := append(first, second...)
	slices.Sort(keys)
	if !slices.Equal(keys, want) || total != len(want) {
		t.Errorf("pages after a cursor = %v of %d, want %v of %d", keys, total, want, len(want))
	}
	response := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/issues?"+project+"&advances=any&own=true", nil, "bob")
	requireTaken(t, "exclude restatement below hidden origin", response, http.StatusOK)
	if rows := decodeBody[[]displaymodel.IssueSummary](t, response); len(rows) != 0 {
		t.Errorf("restated child was treated as a new priority origin: %+v", rows)
	}
}

// TestInheritedValuesBelowAHiddenAncestorAreWhatAMemberReads compares the lists and the map as an
// outsider with those of a member, who is sent the statements that climb every ancestor. The lists of
// /api/v2 name no goal stated above a hidden issue, so it compares the goals of /api/v1 alone.
func TestInheritedValuesBelowAHiddenAncestorAreWhatAMemberReads(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	for _, goal := range []string{"far-goal", "near-goal"} {
		createTestPriority(t, rig.handler, map[string]any{"id": goal, "title": goal, "description": "Keep inheritance."}, brokerTestPerson)
	}
	file := func(project, title string, fields map[string]any) string { return rig.issue(t, project, title, fields) }
	hiddenTop := file(privateTestProject, "Violet harbour", map[string]any{"priority": 1, "advances": []string{"far-goal"}})
	hiddenParent := file(privateTestProject, "Violet mooring", map[string]any{"parent": hiddenTop})
	hiddenBare := file(privateTestProject, "Violet shoal", nil)
	below := file(brokerTestProject, "Below a hidden parent", map[string]any{"parent": hiddenParent})
	leaf := file(brokerTestProject, "Below a visible parent of that", map[string]any{"parent": below})
	file(brokerTestProject, "States a goal beside it", map[string]any{"parent": hiddenParent, "advances": []string{"near-goal"}})
	file(brokerTestProject, "States the hidden goal again", map[string]any{"parent": hiddenParent, "advances": []string{"far-goal"}})
	own := file(brokerTestProject, "Has a priority of its own", map[string]any{"parent": hiddenParent, "priority": 2})
	file(brokerTestProject, "Takes that priority", map[string]any{"parent": own})
	bare := file(brokerTestProject, "Inherits no priority", map[string]any{"parent": hiddenBare})
	free := file(brokerTestProject, "Has no parent", nil)
	visibleTop := file(brokerTestProject, "A visible origin", map[string]any{"priority": 3, "advances": []string{"near-goal"}})
	file(brokerTestProject, "Below the visible origin", map[string]any{"parent": visibleTop})
	closed := file(brokerTestProject, "Closed below a hidden parent", map[string]any{"parent": hiddenParent})
	requireTaken(t, "close it", rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+closed, map[string]any{"status": "done"}), http.StatusOK)
	cut := databaseCut(t, rig.database)
	awaitDatabasePast(t, rig.database, cut.Time())
	asOfWrite(t, rig.handler, http.MethodPatch, "/api/v1/issues/"+hiddenTop, map[string]any{"priority": 0}, brokerTestPerson)
	asOfWrite(t, rig.handler, http.MethodPatch, "/api/v1/issues/"+hiddenBare, map[string]any{"priority": 2}, brokerTestPerson)
	rig.makePrivate(t)

	read := func(path, person string) []displaymodel.IssueSummary {
		t.Helper()
		response := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, person)
		requireTaken(t, path+" as "+person, response, http.StatusOK)
		if person == "bob" && strings.Contains(response.Body.String(), privateTestProject+"-") {
			t.Errorf("%s names a hidden issue: %s", path, response.Body)
		}
		switch {
		case strings.HasPrefix(path, "/api/v2/"):
			return decodeBody[page[displaymodel.IssueSummary]](t, response).Items
		case strings.Contains(path, "limit="):
			return decodeBody[displaymodel.IssueSummaryPage](t, response).Issues
		}
		return decodeBody[[]displaymodel.IssueSummary](t, response)
	}
	values := func(path, person string) string {
		rows := read(path, person)
		lines := make([]string, 0, len(rows))
		for _, row := range rows {
			if row.PriorityFrom != nil && strings.HasPrefix(*row.PriorityFrom, privateTestProject) {
				row.PriorityFrom = nil
			}
			if strings.HasPrefix(path, "/api/v2/") {
				row.Advances = nil
			}
			lines = append(lines, row.Key+" "+jsonOf([]any{row.Priority, row.ResolvedPriority, row.PriorityFrom, row.Advances, row.AdvancesRevision}))
		}
		return strings.Join(lines, "\n")
	}
	keysOf := func(rows []displaymodel.IssueSummary) []string {
		var keys []string
		for _, row := range rows {
			keys = append(keys, row.Key)
		}
		slices.Sort(keys)
		return keys
	}
	const project = "?project=" + brokerTestProject
	var paths []string
	for _, query := range []string{"", "&order=rank", "&open=true", "&priority=none", "&priority=0", "&priority=1", "&priority=2&priority=none", "&advances=far-goal", "&advances=any"} {
		paths = append(paths, "/api/v1/issues"+project+query, "/api/v1/issues"+project+query+"&limit=3&offset=1")
	}
	for _, path := range slices.Clone(paths) {
		paths = append(paths, withAsOf(t, path, cut))
	}
	for _, query := range []string{"", "&sort=rank", "&priority=none", "&priority=0", "&limit=3&offset=1&priority=none"} {
		paths = append(paths, "/api/v2/issues"+project+query)
	}
	for _, path := range paths {
		if got, want := values(path, "bob"), values(path, brokerTestPerson); got != want {
			t.Errorf("%s answers an outsider\n%s\nand a member\n%s", path, got, want)
		}
	}
	for path, want := range map[string][]string{
		"/api/v1/issues" + project + "&priority=none":               {free},
		"/api/v2/issues" + project + "&priority=none":               {free},
		withAsOf(t, "/api/v1/issues"+project+"&priority=none", cut): {bare, free},
	} {
		if slices.Sort(want); !slices.Equal(keysOf(read(path, "bob")), want) {
			t.Errorf("%s answers %v, want %v", path, keysOf(read(path, "bob")), want)
		}
	}

	for _, version := range []string{"v1", "v2"} {
		response := dispatchRequest(t, rig.handler, http.MethodGet, "/api/"+version+"/issues/"+below+"/map", nil, "bob")
		requireTaken(t, "read the map below a hidden parent", response, http.StatusOK)
		if body := response.Body.String(); !strings.Contains(body, leaf) || !strings.Contains(body, `"resolved_priority":0`) || strings.Contains(body, privateTestProject+"-") {
			t.Errorf("the %s map loses the priority of %s from above its hidden ancestor, or names that: %s", version, leaf, body)
		}
	}
}

func TestIssueMapLinksHaveTwoVisibleEnds(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	root := rig.issue(t, brokerTestProject, "Public map root", nil)
	first := rig.issue(t, brokerTestProject, "Public first card", map[string]any{"parent": root})
	second := rig.issue(t, brokerTestProject, "Public second card", map[string]any{"parent": root, "blocked_by": []string{first}})
	hidden := rig.issue(t, privateTestProject, "Private map card", map[string]any{"parent": root, "blocked_by": []string{first}})
	requireTaken(t, "link a public card to the private card", rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+second,
		map[string]any{"blocked_by": []string{first, hidden}}), http.StatusOK)
	rig.makePrivate(t)
	for _, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/issues/" + root + "/map"
		response := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, "bob")
		requireTaken(t, "read public map links", response, http.StatusOK)
		answer := decodeBody[issueMapResponse](t, response)
		if !slices.Equal(answer.Arrows, []issueMapArrow{{From: first, To: second, Links: 1}}) ||
			strings.Contains(response.Body.String(), hidden) || strings.Contains(response.Body.String(), "Private map card") {
			t.Errorf("map leaks hidden endpoint or loses visible arrow: %s", response.Body)
		}
		allowed := rig.asPerson(t, http.MethodGet, path, nil)
		requireTaken(t, "read authorized map links", allowed, http.StatusOK)
		if answer := decodeBody[issueMapResponse](t, allowed); len(answer.Arrows) != 3 || !strings.Contains(allowed.Body.String(), hidden) {
			t.Errorf("authorized map loses cards or arrows: %s", allowed.Body)
		}
	}
}

func TestTheCountOfChildrenLeavesOutAHiddenChild(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	parent := rig.issue(t, brokerTestProject, "A visible parent", nil)
	visible := rig.issue(t, brokerTestProject, "Its visible child", map[string]any{"parent": parent})
	hidden := rig.issue(t, privateTestProject, "Its hidden child", map[string]any{"parent": parent})
	finish := func(key string) {
		t.Helper()
		requireTaken(t, "finish "+key, rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": "done"}), http.StatusOK)
	}
	type counted struct {
		Key      string              `json:"key"`
		Progress model.IssueProgress `json:"progress"`
	}
	type answer struct {
		counted
		Issues []counted `json:"issues"`
		Items  []counted `json:"items"`
	}
	requireCounts := func(outsider, member model.ProgressCount, paths ...string) {
		t.Helper()
		for _, path := range paths {
			for person, want := range map[string]model.ProgressCount{"bob": outsider, brokerTestPerson: member} {
				response := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, person)
				requireTaken(t, path, response, http.StatusOK)
				var read answer
				if strings.HasPrefix(response.Body.String(), "[") {
					read.Items = decodeBody[[]counted](t, response)
				} else {
					read = decodeBody[answer](t, response)
				}
				issues := slices.Concat(read.Issues, read.Items, []counted{read.counted})
				at := slices.IndexFunc(issues, func(issue counted) bool { return issue.Key == parent })
				if at < 0 {
					t.Fatalf("%s as %s answers no %s: %s", path, person, parent, response.Body)
				}
				if got := issues[at].Progress.Children; got == nil || *got != want {
					t.Errorf("%s as %s counts the children %s, want %s", path, person, jsonOf(got), jsonOf(want))
				}
			}
		}
	}
	finish(hidden)
	cut := "as_of=" + url.QueryEscape(databaseCut(t, rig.database).String())
	rig.makePrivate(t)
	const one, list = "/api/v1/issues/", "/api/v1/issues"
	requireCounts(model.ProgressCount{Done: 0, Total: 1}, model.ProgressCount{Done: 1, Total: 2}, one+parent, list, "/api/v2/issues/"+parent+"?include=progress", "/api/v2/issues")
	finish(visible)
	requireCounts(model.ProgressCount{Done: 1, Total: 1}, model.ProgressCount{Done: 2, Total: 2}, one+parent, list)
	requireCounts(model.ProgressCount{Done: 0, Total: 1}, model.ProgressCount{Done: 1, Total: 2}, one+parent+"?"+cut, list+"?"+cut, list+"?limit=10&"+cut)
}

func TestAReadOfThePastHidesAnIssueItsReaderDoesNotSee(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	const hiddenTitle = "Held back from the outsider"
	visible := rig.issue(t, brokerTestProject, "Open to everyone", nil)
	hidden := rig.issue(t, privateTestProject, hiddenTitle, nil)
	requireTaken(t, "link "+hidden, rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+hidden, map[string]any{
		"external_links": []map[string]string{{"url": "https://github.com/example/past/issues/10"}},
	}), http.StatusOK)
	cut := "as_of=" + url.QueryEscape(databaseCut(t, rig.database).String())
	rig.makePrivate(t)
	read := func(path, person string) *httptest.ResponseRecorder {
		return dispatchRequest(t, rig.handler, http.MethodGet, path, nil, person)
	}
	for _, path := range []string{"/api/v1/issues?" + cut, "/api/v1/issues?limit=10&" + cut} {
		member, outsider := read(path, brokerTestPerson), read(path, "bob")
		requireTaken(t, path+" as a member", member, http.StatusOK)
		requireTaken(t, path+" as an outsider", outsider, http.StatusOK)
		for _, name := range []string{visible, hidden, hiddenTitle} {
			if !strings.Contains(member.Body.String(), name) {
				t.Errorf("%s as a member names no %q: %s", path, name, member.Body)
			}
			if got, want := strings.Contains(outsider.Body.String(), name), name == visible; got != want {
				t.Errorf("%s as an outsider names %q: %t, want %t: %s", path, name, got, want, outsider.Body)
			}
		}
	}
	const resolve = "/api/v1/issues/resolve?"
	for ref, absent := range map[string]string{hidden: privateTestProject + "-9999", "example/past#10": "example/past#9999"} {
		at := func(ref, person string) *httptest.ResponseRecorder {
			return read(resolve+"ref="+url.QueryEscape(ref)+"&"+cut, person)
		}
		member := at(ref, brokerTestPerson)
		requireTaken(t, "resolve "+ref+" as a member", member, http.StatusOK)
		if got := decodeBody[issueRefResolved](t, member).Key; got != hidden {
			t.Errorf("%s resolves to %q for a member, want %q", ref, got, hidden)
		}
		unseen, missing := at(ref, "bob"), at(absent, "bob")
		if unseen.Code != http.StatusNotFound || unseen.Code != missing.Code || unseen.Body.String() != missing.Body.String() {
			t.Errorf("%s answers an outsider %d %s, want what the missing %s answers: %d %s", ref, unseen.Code, unseen.Body, absent, missing.Code, missing.Body)
		}
	}
}
