package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// componentTreeFiles is the fixture model: legion contains daemon (which contains workspace)
// and envoy (which contains listener and server); github is external.
func componentTreeFiles() map[string]string {
	return map[string]string{
		"legion.md":    "---\ntitle: Legion\n---\nThe swarm.\n",
		"daemon.md":    "---\ntitle: Daemon\nparent: legion\ndepends_on: [envoy]\npaths: [packages/daemon]\n---\nThe daemon.\n",
		"workspace.md": "---\ntitle: Workspace\nparent: daemon\n---\nIssue workspaces.\n",
		"envoy.md":     "---\ntitle: Envoy\nparent: legion\n---\nRouting.\n",
		"listener.md":  "---\ntitle: Listener\nparent: envoy\n---\nThe listener.\n",
		"server.md":    "---\ntitle: Server\nparent: envoy\n---\nThe server.\n",
		"github.md":    "---\ntitle: GitHub\nexternal: true\n---\nGitHub.\n",
	}
}

// newComponentTreeServer imports the fixture model into project CORE from its one source,
// legion/arch, and returns the handler.
func newComponentTreeServer(t *testing.T) (http.Handler, *fakeGitHubApp) {
	t.Helper()
	fake := &fakeGitHubApp{
		installations: map[string]string{"legion/arch": "read"},
		repos:         map[string]*fakeArchitectureRepo{"legion/arch": {commit: shaOne, files: componentTreeFiles()}},
	}
	handler, _ := newArchitectureSourceServer(t, fake)
	createTestProject(t, handler, "CORE")
	putSource(t, handler, "CORE", "legion/arch", "main")
	syncComponentTree(t, handler, "legion/arch")
	return handler, fake
}

func syncComponentTree(t *testing.T, handler http.Handler, repo string) {
	t.Helper()
	if synced := syncSource(t, handler, "CORE", repo); synced.LastError != nil {
		t.Fatalf("sync rejected the model: %s", *synced.LastError)
	}
}

func createComponentIssue(t *testing.T, handler http.Handler, title string, parent *string, components any) model.Issue {
	t.Helper()
	body := map[string]any{"project": "CORE", "title": title, "force": true}
	if parent != nil {
		body["parent"] = *parent
	}
	if components != nil {
		body["components"] = components
	}
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", body, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create issue %q: status=%d body=%s", title, response.Code, response.Body.String())
	}
	return decodeBody[model.Issue](t, response)
}

func patchComponents(t *testing.T, handler http.Handler, key string, components any) *httptest.ResponseRecorder {
	t.Helper()
	return dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"components": components}, "alice")
}

func readTree(t *testing.T, handler http.Handler) model.ArchitectureTree {
	t.Helper()
	response := agentRequest(t, handler, http.MethodGet, "/api/v1/projects/CORE/architecture", nil, "agent-token")
	if response.Code != http.StatusOK {
		t.Fatalf("read tree: status=%d body=%s", response.Code, response.Body.String())
	}
	return decodeBody[model.ArchitectureTree](t, response)
}

func treeComponent(t *testing.T, tree model.ArchitectureTree, id string) model.ArchitectureTreeComponent {
	t.Helper()
	for _, component := range tree.Components {
		if component.ID == id {
			return component
		}
	}
	t.Fatalf("tree has no component %q", id)
	return model.ArchitectureTreeComponent{}
}

func componentCounts(component model.ArchitectureTreeComponent) [4]int {
	return [4]int{component.Done, component.Total, component.OwnDone, component.OwnTotal}
}

func issueAttachments(component model.ArchitectureTreeComponent) map[string]string {
	attachments := map[string]string{}
	for _, issue := range component.Issues {
		how := issue.Attached
		if issue.Via != nil {
			how += " via " + *issue.Via
		}
		attachments[issue.Key] = how
	}
	return attachments
}

// The counting rule: a component counts every distinct issue whose effective set names it or
// a component it contains, parents included, each once, with direct > inherited > contained
// when several ways apply; own_* keeps only the issues naming this component itself. A `none`
// row is inherited like an explicit one, and a closed issue can still be classified.
func TestArchitectureTreeCountsAttachedWork(t *testing.T) {
	t.Parallel()
	handler, fake := newComponentTreeServer(t)

	root := createComponentIssue(t, handler, "Root", nil, map[string]any{"mode": "explicit", "ids": []string{"legion"}})
	child := createComponentIssue(t, handler, "Child inherits", &root.Key, nil)
	grandchild := createComponentIssue(t, handler, "Grandchild on daemon", &child.Key, map[string]any{"mode": "explicit", "ids": []string{"daemon"}})
	none := createComponentIssue(t, handler, "Process work", nil, map[string]any{"mode": "none", "reason": "hiring, not code"})
	noneChild := createComponentIssue(t, handler, "Under process work", &none.Key, nil)
	unattached := createComponentIssue(t, handler, "Nobody chose", nil, nil)
	done := createComponentIssue(t, handler, "Shipped", &root.Key, nil)

	if closed := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+done.Key, map[string]any{"status": "done"}, "alice"); closed.Code != http.StatusOK {
		t.Fatalf("close issue: status=%d body=%s", closed.Code, closed.Body.String())
	}
	// Classified after closing, without reopening.
	if attached := patchComponents(t, handler, done.Key, map[string]any{"mode": "explicit", "ids": []string{"workspace", "daemon", "daemon"}}); attached.Code != http.StatusOK {
		t.Fatalf("attach closed issue: status=%d body=%s", attached.Code, attached.Body.String())
	} else if got := decodeBody[model.Issue](t, attached); got.Status != "done" || !reflect.DeepEqual(got.Components.IDs, []string{"daemon", "workspace"}) || got.Components.InheritedFrom != nil {
		t.Fatalf("closed issue after attach = %+v", got.Components)
	}

	// The effective attachment on read: the nearest ancestor's row of either mode.
	inherited := decodeBody[model.Issue](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+child.Key, nil, "alice"))
	if inherited.Components.Mode != "explicit" || !reflect.DeepEqual(inherited.Components.IDs, []string{"legion"}) || inherited.Components.InheritedFrom == nil || *inherited.Components.InheritedFrom != root.Key {
		t.Fatalf("child components = %+v, want legion inherited from %s", inherited.Components, root.Key)
	}
	inheritedNone := decodeBody[model.Issue](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+noneChild.Key, nil, "alice"))
	if inheritedNone.Components.Mode != "none" || inheritedNone.Components.Reason == nil || *inheritedNone.Components.Reason != "hiring, not code" || inheritedNone.Components.InheritedFrom == nil || *inheritedNone.Components.InheritedFrom != none.Key {
		t.Fatalf("none child components = %+v, want none inherited from %s", inheritedNone.Components, none.Key)
	}
	if unattached.Components.Mode != "inherit" || len(unattached.Components.IDs) != 0 || unattached.Components.InheritedFrom != nil {
		t.Fatalf("unattached components = %+v, want inherit with nothing", unattached.Components)
	}
	listed := decodeBody[[]displaymodel.IssueSummary](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?project=CORE", nil, "alice"))
	summaries := map[string]model.IssueComponents{}
	for _, summary := range listed {
		summaries[summary.Key] = summary.Components
	}
	if got := summaries[grandchild.Key]; got.Mode != "explicit" || !reflect.DeepEqual(got.IDs, []string{"daemon"}) || got.InheritedFrom != nil {
		t.Fatalf("listed grandchild components = %+v", got)
	}
	if got := summaries[child.Key]; got.InheritedFrom == nil || *got.InheritedFrom != root.Key {
		t.Fatalf("listed child components = %+v", got)
	}

	tree := readTree(t, handler)
	if len(tree.Sources) != 1 || tree.Sources[0].Repo != "legion/arch" || tree.Sources[0].LastCommit == nil || *tree.Sources[0].LastCommit != shaOne {
		t.Fatalf("tree sources = %+v", tree.Sources)
	}
	for _, component := range tree.Components {
		if component.Source != "legion/arch" {
			t.Fatalf("component %s names source %q, want legion/arch", component.ID, component.Source)
		}
	}
	wantCounts := map[string][4]int{
		"legion":    {1, 4, 0, 2}, // root direct, child inherited, grandchild + done contained
		"daemon":    {1, 2, 1, 2}, // grandchild direct, done direct (direct beats contained via workspace)
		"workspace": {1, 1, 1, 1},
		"envoy":     {0, 0, 0, 0},
		"listener":  {0, 0, 0, 0},
		"server":    {0, 0, 0, 0},
		"github":    {0, 0, 0, 0},
	}
	if len(tree.Components) != len(wantCounts) {
		t.Fatalf("tree lists %d components, want %d", len(tree.Components), len(wantCounts))
	}
	for id, want := range wantCounts {
		if got := componentCounts(treeComponent(t, tree, id)); got != want {
			t.Errorf("%s counts (done, total, own_done, own_total) = %v, want %v", id, got, want)
		}
	}
	if got := issueAttachments(treeComponent(t, tree, "legion")); !reflect.DeepEqual(got, map[string]string{
		root.Key: "direct", child.Key: "inherited", grandchild.Key: "contained via daemon", done.Key: "contained via daemon",
	}) {
		t.Fatalf("legion attachments = %v", got)
	}
	if got := issueAttachments(treeComponent(t, tree, "daemon")); !reflect.DeepEqual(got, map[string]string{
		grandchild.Key: "direct", done.Key: "direct",
	}) {
		t.Fatalf("daemon attachments = %v", got)
	}
	daemon := treeComponent(t, tree, "daemon")
	if daemon.Parent == nil || *daemon.Parent != "legion" || !reflect.DeepEqual(daemon.DependsOn, []string{"envoy"}) || !reflect.DeepEqual(daemon.Paths, []string{"packages/daemon"}) || daemon.Prose != "The daemon.\n" {
		t.Fatalf("daemon definition = %+v", daemon)
	}
	for _, row := range daemon.Issues {
		if row.Key == done.Key && (row.Status != "done" || row.Parent == nil || *row.Parent != root.Key || row.ExternalLinks == nil) {
			t.Fatalf("done row = %+v, want status done, parent %s, external_links []", row, root.Key)
		}
	}
	if !treeComponent(t, tree, "github").External {
		t.Fatal("github must be external")
	}

	if tree.Totals != (model.ArchitectureTreeTotals{IssuesDone: 1, IssuesTotal: 7, Unassigned: 1, NotArchitectural: 2, ComponentsWithoutWork: 3, RetiredLinks: 0}) {
		t.Fatalf("totals = %+v", tree.Totals)
	}
	if len(tree.Unassigned) != 1 || tree.Unassigned[0].Key != unattached.Key {
		t.Fatalf("unassigned = %+v, want %s", tree.Unassigned, unattached.Key)
	}
	notArchitectural := map[string]*string{}
	for _, row := range tree.NotArchitectural {
		if row.Reason != "hiring, not code" {
			t.Fatalf("not_architectural row %s reason = %q", row.Key, row.Reason)
		}
		notArchitectural[row.Key] = row.InheritedFrom
	}
	if len(notArchitectural) != 2 || notArchitectural[none.Key] != nil || notArchitectural[noneChild.Key] == nil || *notArchitectural[noneChild.Key] != none.Key {
		t.Fatalf("not_architectural = %+v", tree.NotArchitectural)
	}

	// The explicit attachment is an affects edge whose other end is the component node.
	edges := graphEdges(t, handler, url.Values{"from": {"dispatch://" + grandchild.Key}, "kind": {"affects"}})
	if len(edges.Edges) != 1 || edges.Edges[0].Kind != "affects" || edges.Edges[0].Node.Kind != "component" || edges.Edges[0].Node.ID != "CORE/daemon" ||
		edges.Edges[0].Node.Ref != "dispatch://CORE/component/daemon" || edges.Edges[0].Excerpt == nil || edges.Edges[0].Excerpt.Text != "Daemon" {
		t.Fatalf("affects edges = %+v", edges.Edges)
	}
	backlinks := graphEdges(t, handler, url.Values{"to": {"dispatch://CORE/component/legion"}, "kind": {"affects"}})
	if len(backlinks.Edges) != 1 || backlinks.Edges[0].Node.ID != root.Key || backlinks.Node.Project != "CORE" {
		t.Fatalf("legion backlinks = %+v", backlinks)
	}

	// Retire workspace by re-import: the closed issue keeps the link as unknown, appears in
	// retired_links, and its live component still counts it.
	fake.repos["legion/arch"].commit = shaTwo
	delete(fake.repos["legion/arch"].files, "workspace.md")
	syncComponentTree(t, handler, "legion/arch")
	retired := decodeBody[model.Issue](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+done.Key, nil, "alice"))
	if !reflect.DeepEqual(retired.Components.IDs, []string{"daemon"}) || !reflect.DeepEqual(retired.Components.Unknown, []string{"workspace"}) {
		t.Fatalf("components after retiring workspace = %+v", retired.Components)
	}
	tree = readTree(t, handler)
	if len(tree.RetiredLinks) != 1 || tree.RetiredLinks[0].Key != done.Key || !reflect.DeepEqual(tree.RetiredLinks[0].IDs, []string{"workspace"}) || tree.Totals.RetiredLinks != 1 {
		t.Fatalf("retired_links = %+v totals %+v", tree.RetiredLinks, tree.Totals)
	}
	if got := componentCounts(treeComponent(t, tree, "daemon")); got != [4]int{1, 2, 1, 2} {
		t.Fatalf("daemon counts after retire = %v", got)
	}
	if got := componentCounts(treeComponent(t, tree, "legion")); got != [4]int{1, 4, 0, 2} {
		t.Fatalf("legion counts after retire = %v", got)
	}
	if len(tree.Components) != 6 {
		t.Fatalf("tree lists %d components after retire, want 6", len(tree.Components))
	}
	// An edge at a retired component has no other end and is omitted.
	if edges := graphEdges(t, handler, url.Values{"from": {"dispatch://" + done.Key}, "kind": {"affects"}}); len(edges.Edges) != 1 || edges.Edges[0].Node.ID != "CORE/daemon" {
		t.Fatalf("affects edges after retire = %+v", edges.Edges)
	}

	// Back to inheriting: null deletes the row and the closed issue takes it.
	if reset := patchComponents(t, handler, done.Key, nil); reset.Code != http.StatusOK {
		t.Fatalf("reset components: status=%d body=%s", reset.Code, reset.Body.String())
	} else if got := decodeBody[model.Issue](t, reset).Components; got.Mode != "explicit" || !reflect.DeepEqual(got.IDs, []string{"legion"}) || got.InheritedFrom == nil || *got.InheritedFrom != root.Key {
		t.Fatalf("components after reset = %+v, want legion inherited from %s", got, root.Key)
	}
}

// A project's component model is every source's components together: an issue names ids from
// two sources in one write, its children inherit both, the tree says which source defines each
// component, and the reference graph resolves a component of either source. An external
// component is still refused, whichever source defines it.
func TestIssueComponentsFromEverySource(t *testing.T) {
	t.Parallel()
	handler, fake := newComponentTreeServer(t)
	fake.installations["acme/infra"] = "read"
	fake.repos["acme/infra"] = &fakeArchitectureRepo{commit: shaInfra, files: map[string]string{
		"deploy.md": "---\ntitle: Deploy\n---\nShipping.\n",
		"cloud.md":  "---\ntitle: Cloud\nexternal: true\n---\nThe cloud.\n",
	}}
	putSource(t, handler, "CORE", "acme/infra", "main")
	syncComponentTree(t, handler, "acme/infra")

	parent := createComponentIssue(t, handler, "Both sources", nil, nil)
	attached := patchComponents(t, handler, parent.Key, map[string]any{"mode": "explicit", "ids": []string{"deploy", "daemon"}})
	if attached.Code != http.StatusOK {
		t.Fatalf("attach a component of each source: status=%d body=%s", attached.Code, attached.Body.String())
	}
	if got := decodeBody[model.Issue](t, attached).Components; !reflect.DeepEqual(got.IDs, []string{"daemon", "deploy"}) || len(got.Unknown) != 0 {
		t.Fatalf("attached components = %+v, want daemon and deploy", got)
	}
	read := decodeBody[model.Issue](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+parent.Key, nil, "alice"))
	if got := read.Components; got.Mode != "explicit" || !reflect.DeepEqual(got.IDs, []string{"daemon", "deploy"}) || len(got.Unknown) != 0 || got.InheritedFrom != nil {
		t.Fatalf("read back components = %+v, want daemon and deploy", got)
	}
	child := createComponentIssue(t, handler, "Inherits both", &parent.Key, nil)
	inherited := decodeBody[model.Issue](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+child.Key, nil, "alice"))
	if got := inherited.Components; got.Mode != "explicit" || !reflect.DeepEqual(got.IDs, []string{"daemon", "deploy"}) || got.InheritedFrom == nil || *got.InheritedFrom != parent.Key {
		t.Fatalf("child components = %+v, want daemon and deploy inherited from %s", got, parent.Key)
	}

	for name, tc := range map[string]struct {
		ids     []string
		message string
	}{
		"external in the second source": {[]string{"daemon", "cloud"}, "external components cannot be attached: cloud"},
		"external in the first source":  {[]string{"deploy", "github"}, "external components cannot be attached: github"},
		"in neither source":             {[]string{"deploy", "web"}, "CORE has no component web"},
	} {
		refused := patchComponents(t, handler, parent.Key, map[string]any{"mode": "explicit", "ids": tc.ids})
		if body := refused.Body.String(); refused.Code != http.StatusBadRequest || !strings.Contains(body, `"code":"COMPONENTS_INPUT"`) || !strings.Contains(body, tc.message) {
			t.Fatalf("%s: status=%d body=%s, want COMPONENTS_INPUT naming %q", name, refused.Code, body, tc.message)
		}
	}

	tree := readTree(t, handler)
	sources := []string{}
	for _, source := range tree.Sources {
		sources = append(sources, source.Repo+"@"+source.Branch+" "+deref(source.LastCommit))
	}
	if want := []string{"legion/arch@main " + shaOne, "acme/infra@main " + shaInfra}; !reflect.DeepEqual(sources, want) {
		t.Fatalf("tree sources = %q, want %q", sources, want)
	}
	for id, source := range map[string]string{"legion": "legion/arch", "daemon": "legion/arch", "github": "legion/arch", "deploy": "acme/infra", "cloud": "acme/infra"} {
		if got := treeComponent(t, tree, id).Source; got != source {
			t.Errorf("component %s names source %q, want %q", id, got, source)
		}
	}
	if len(tree.Components) != 9 {
		t.Fatalf("tree lists %d components, want both sources' 9", len(tree.Components))
	}
	for _, id := range []string{"daemon", "deploy"} {
		component := treeComponent(t, tree, id)
		if got := componentCounts(component); got != [4]int{0, 2, 0, 2} {
			t.Errorf("%s counts = %v, want the parent and its child", id, got)
		}
		if got := issueAttachments(component); !reflect.DeepEqual(got, map[string]string{parent.Key: "direct", child.Key: "inherited"}) {
			t.Errorf("%s attachments = %v", id, got)
		}
	}

	edges := graphEdges(t, handler, url.Values{"from": {"dispatch://" + parent.Key}, "kind": {"affects"}})
	excerpts := map[string]string{}
	for _, edge := range edges.Edges {
		if edge.Node.Kind != "component" || edge.Excerpt == nil {
			t.Fatalf("affects edge = %+v, want a component with its title", edge)
		}
		excerpts[edge.Node.Ref] = edge.Excerpt.Text
	}
	if want := map[string]string{"dispatch://CORE/component/daemon": "Daemon", "dispatch://CORE/component/deploy": "Deploy"}; !reflect.DeepEqual(excerpts, want) {
		t.Fatalf("affects edges = %v, want %v", excerpts, want)
	}
	for _, id := range []string{"daemon", "deploy"} {
		backlinks := graphEdges(t, handler, url.Values{"to": {"dispatch://CORE/component/" + id}, "kind": {"affects"}})
		if backlinks.Node.Kind != "component" || backlinks.Node.ID != "CORE/"+id || len(backlinks.Edges) != 1 || backlinks.Edges[0].Node.ID != parent.Key {
			t.Fatalf("%s backlinks = %+v, want the component with %s's edge", id, backlinks, parent.Key)
		}
	}
}

// Every refused shape names what was wrong with COMPONENTS_INPUT; other closed-issue writes
// still answer ISSUE_CLOSED.
func TestIssueComponentsInputValidation(t *testing.T) {
	t.Parallel()
	handler, _ := newComponentTreeServer(t)
	createReferenceAPIProject(t, handler, "OPS")
	issue := createComponentIssue(t, handler, "Validate", nil, nil)

	for name, tc := range map[string]struct {
		components any
		message    string
	}{
		"unknown id":         {map[string]any{"mode": "explicit", "ids": []string{"web"}}, "CORE has no component web"},
		"external component": {map[string]any{"mode": "explicit", "ids": []string{"github"}}, "external components cannot be attached: github"},
		"mixed unknown":      {map[string]any{"mode": "explicit", "ids": []string{"daemon", "nope", "web"}}, "CORE has no component nope, web"},
		"empty ids":          {map[string]any{"mode": "explicit", "ids": []string{}}, "at least one component"},
		"explicit, no ids":   {map[string]any{"mode": "explicit"}, "at least one component"},
		"too many ids":       {map[string]any{"mode": "explicit", "ids": slices.Repeat([]string{"daemon"}, contracts.MaxIssueComponents+1)}, "components.ids is 1 over the"},
		"bad slug":           {map[string]any{"mode": "explicit", "ids": []string{"Daemon"}}, "not a component id"},
		"none without why":   {map[string]any{"mode": "none", "reason": "  "}, "components.reason"},
		"none, no reason":    {map[string]any{"mode": "none"}, "components.reason"},
		// Go's strings.TrimSpace reads U+0085 as space, which JavaScript's trim does not: the
		// issue tools hold the reason to Go's rule (goBlankPattern), and this row holds the route.
		"none, NEL reason": {map[string]any{"mode": "none", "reason": "\u0085"}, "components.reason"},
		"unknown mode":     {map[string]any{"mode": "maybe"}, "mode must be inherit, explicit, or none"},
		"not an object":    {"legion", "components must be null or an object"},
	} {
		response := patchComponents(t, handler, issue.Key, tc.components)
		body := response.Body.String()
		if response.Code != http.StatusBadRequest || !strings.Contains(body, `"code":"COMPONENTS_INPUT"`) {
			t.Fatalf("%s: status=%d body=%s", name, response.Code, body)
		}
		if !strings.Contains(body, tc.message) {
			t.Fatalf("%s: body %s does not name %q", name, body, tc.message)
		}
	}
	// A component from another project's model is unknown here even when its id is taken.
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "OPS", "title": "Other project", "components": map[string]any{"mode": "explicit", "ids": []string{"daemon"}},
	}, "alice"); response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "OPS has no component daemon") {
		t.Fatalf("other project: status=%d body=%s", response.Code, response.Body.String())
	}
	if untouched := decodeBody[model.Issue](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key, nil, "alice")); untouched.Components.Mode != "inherit" {
		t.Fatalf("refused writes changed the attachment: %+v", untouched.Components)
	}

	if closed := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"status": "done"}, "alice"); closed.Code != http.StatusOK {
		t.Fatalf("close: status=%d body=%s", closed.Code, closed.Body.String())
	}
	if refused := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{
		"components": map[string]any{"mode": "none", "reason": "process"}, "title": "Renamed",
	}, "alice"); refused.Code != http.StatusConflict || decodeBody[map[string]string](t, refused)["code"] != "ISSUE_CLOSED" {
		t.Fatalf("components beside a title on a closed issue: status=%d body=%s", refused.Code, refused.Body.String())
	}
	if accepted := patchComponents(t, handler, issue.Key, map[string]any{"mode": "none", "reason": "process"}); accepted.Code != http.StatusOK {
		t.Fatalf("none on a closed issue: status=%d body=%s", accepted.Code, accepted.Body.String())
	}
	// U+FEFF is content to Go's strings.TrimSpace, though JavaScript's trim drops it, so the route
	// takes it as a reason, as the issue tools do.
	if accepted := patchComponents(t, handler, issue.Key, map[string]any{"mode": "none", "reason": "\uFEFF"}); accepted.Code != http.StatusOK {
		t.Fatalf("none with a U+FEFF reason: status=%d body=%s", accepted.Code, accepted.Body.String())
	}
}

// TestAComponentsEditLeavesTheRowsADeleteAndInsertLeft holds writeIssueComponents, which writes an
// edit that keeps a row as an upsert of it, to leaving the rows the writer before it left with a
// delete and an insert. Two issues of CORE take each edit in turn, inherit to explicit, explicit to
// explicit with other ids, explicit to none, and none to inherit, in one transaction per edit: one
// through writeIssueComponents, the other through the earlier writer's statements. One
// transaction's now() stamps both, so the two issues' rows, created_at and updated_at among them,
// and their members must read the same, byte for byte, after every edit.
// If this test fails because it is brittle, delete it.
func TestAComponentsEditLeavesTheRowsADeleteAndInsertLeft(t *testing.T) {
	t.Parallel()
	fake := &fakeGitHubApp{
		installations: map[string]string{"legion/arch": "read"},
		repos:         map[string]*fakeArchitectureRepo{"legion/arch": {commit: shaOne, files: componentTreeFiles()}},
	}
	handler, database := newArchitectureSourceServer(t, fake)
	createTestProject(t, handler, "CORE")
	putSource(t, handler, "CORE", "legion/arch", "main")
	syncComponentTree(t, handler, "legion/arch")
	upserted := createComponentIssue(t, handler, "Written by the upsert", nil, nil).Key
	replaced := createComponentIssue(t, handler, "Written by a delete and an insert", nil, nil).Key

	ctx := context.Background()
	// deleteAndInsert is the writer this one replaced, statement for statement.
	deleteAndInsert := func(tx pgx.Tx, input componentsInput) error {
		if _, err := tx.Exec(ctx, `delete from issue_components where issue_key = $1`, replaced); err != nil {
			return err
		}
		if input.Mode == "inherit" {
			return nil
		}
		var reason any
		if input.Mode == "none" {
			reason = input.Reason
		}
		if _, err := tx.Exec(ctx, `insert into issue_components (issue_key, mode, reason) values ($1, $2, $3)`, replaced, input.Mode, reason); err != nil {
			return err
		}
		if input.Mode == "explicit" {
			_, err := tx.Exec(ctx, `insert into issue_component_members (issue_key, project_key, component_id) select $1, $2, unnest($3::text[])`,
				replaced, "CORE", input.IDs)
			return err
		}
		return nil
	}
	// rows is the issue's attachment row and its members, as text.
	rows := func(key string) string {
		var row, members string
		if err := database.Pool.QueryRow(ctx, `
			select coalesce((select row(c.mode, c.reason, c.created_at, c.updated_at)::text from issue_components c where c.issue_key = $1), 'no row'),
			       coalesce((select array_agg(row(m.project_key, m.component_id)::text order by m.component_id) from issue_component_members m where m.issue_key = $1)::text, '{}')
		`, key).Scan(&row, &members); err != nil {
			t.Fatalf("read %s's attachment: %v", key, err)
		}
		return row + " " + members
	}
	for _, edit := range []struct {
		name  string
		input componentsInput
	}{
		{"inherit to explicit", componentsInput{Mode: "explicit", IDs: []string{"daemon", "envoy"}}},
		{"explicit to explicit with other ids", componentsInput{Mode: "explicit", IDs: []string{"listener", "workspace", "server"}}},
		{"explicit to none", componentsInput{Mode: "none", Reason: "Not architectural"}},
		{"none to inherit", componentsInput{Mode: "inherit"}},
	} {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("%s: begin: %v", edit.name, err)
		}
		if err := writeIssueComponents(ctx, tx, upserted, "CORE", edit.input); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatalf("%s: writeIssueComponents: %v", edit.name, err)
		}
		if err := deleteAndInsert(tx, edit.input); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatalf("%s: the earlier writer's statements: %v", edit.name, err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("%s: commit: %v", edit.name, err)
		}
		got, want := rows(upserted), rows(replaced)
		if got != want {
			t.Fatalf("%s: writeIssueComponents left %s, and a delete and an insert %s", edit.name, got, want)
		}
		t.Logf("%s: both writers left %s", edit.name, got)
	}
}

// TestAComponentsEditThatKeepsItsRowRecomputesNoSubtree holds writeIssueComponents and the triggers
// of issue_resolved on issue_components (20261205103101) to recomputing no subtree for an edit that
// keeps the issue's attachment row, explicit to explicit, explicit to none and none to explicit:
// such an edit moves no owner. An edit to or from inherit adds or takes away the row and moves the
// owner of the issue below, and each of those recomputes the subtree once, which shows that the
// count reads the recompute's calls. Each edit is one transaction on a connection that counts the
// calls of plpgsql functions (track_functions = 'pl'); before its commit the transaction sets its
// constraints immediate, which runs its deferred triggers then. The calls of
// issue_resolved_recompute it made are what pg_stat_xact_user_functions reads after that, less
// what it read before the edit: the view reads the counts the session has not yet reported, and a
// session reports them only while it is idle outside a transaction, at most once a second, so
// they can hold an earlier transaction's calls but change inside this one only by its own.
// Postgres lets a session set track_functions only where its login is a superuser or holds that
// right, so the test skips without it, except on GitHub Actions, where it fails
// (testdb.SkipOutsideCI).
// If this test fails because it is brittle, delete it.
func TestAComponentsEditThatKeepsItsRowRecomputesNoSubtree(t *testing.T) {
	t.Parallel()
	fake := &fakeGitHubApp{
		installations: map[string]string{"legion/arch": "read"},
		repos:         map[string]*fakeArchitectureRepo{"legion/arch": {commit: shaOne, files: componentTreeFiles()}},
	}
	handler, database := newArchitectureSourceServer(t, fake)
	createTestProject(t, handler, "CORE")
	putSource(t, handler, "CORE", "legion/arch", "main")
	syncComponentTree(t, handler, "legion/arch")
	edited := createComponentIssue(t, handler, "Edited", nil, nil).Key
	below := createComponentIssue(t, handler, "Below the edited issue", &edited, nil).Key

	ctx := context.Background()
	conn, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	testcleanup.Add(t, func() { conn.Close(context.Background()) })
	if _, err := conn.Exec(ctx, `set track_functions = 'pl'`); err != nil {
		if store.ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
			testdb.SkipOutsideCI(t, "the test database's login, %s, may not set track_functions: %v", conn.Config().User, err)
		}
		t.Fatalf("count the calls of plpgsql functions: %v", err)
	}
	for _, edit := range []struct {
		name  string
		input componentsInput
		// calls is how many times the edit runs issue_resolved_recompute, and owner the owner of
		// the issue below the edited one after it.
		calls int64
		owner string
	}{
		{"inherit to explicit", componentsInput{Mode: "explicit", IDs: []string{"daemon"}}, 1, edited},
		{"explicit to explicit with other ids", componentsInput{Mode: "explicit", IDs: []string{"listener", "server"}}, 0, edited},
		{"explicit to none", componentsInput{Mode: "none", Reason: "Not architectural"}, 0, edited},
		{"none to explicit", componentsInput{Mode: "explicit", IDs: []string{"envoy"}}, 0, edited},
		{"explicit to inherit", componentsInput{Mode: "inherit"}, 1, ""},
	} {
		tx, err := conn.Begin(ctx)
		if err != nil {
			t.Fatalf("%s: begin: %v", edit.name, err)
		}
		recomputes := func(when string) int64 {
			t.Helper()
			var calls int64
			if err := tx.QueryRow(ctx, `
				select coalesce(sum(calls), 0)::bigint from pg_stat_xact_user_functions
				where schemaname = 'public' and funcname = 'issue_resolved_recompute'`).Scan(&calls); err != nil {
				_ = tx.Rollback(ctx)
				t.Fatalf("%s: read the recompute's calls %s: %v", edit.name, when, err)
			}
			return calls
		}
		before := recomputes("before the edit")
		if err := writeIssueComponents(ctx, tx, edited, "CORE", edit.input); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatalf("%s: writeIssueComponents: %v", edit.name, err)
		}
		if _, err := tx.Exec(ctx, `set constraints all immediate`); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatalf("%s: run the deferred triggers: %v", edit.name, err)
		}
		calls := recomputes("after the edit") - before
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("%s: commit: %v", edit.name, err)
		}
		var owner string
		if err := database.Pool.QueryRow(ctx, `select coalesce(component_owner, '') from issue_resolved where issue_key = $1`, below).Scan(&owner); err != nil {
			t.Fatalf("%s: read %s's owner: %v", edit.name, below, err)
		}
		if calls != edit.calls || owner != edit.owner {
			t.Fatalf("%s: issue_resolved_recompute ran %d times and %s's owner is %q, want %d and %q", edit.name, calls, below, owner, edit.calls, edit.owner)
		}
		t.Logf("%s: issue_resolved_recompute ran %d times; %s's owner is %q", edit.name, calls, below, owner)
	}
}

// Without a source the tree is 404 SOURCE_NOT_FOUND, and like every read it needs a caller.
func TestArchitectureTreeWithoutSource(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	createReferenceAPIProject(t, handler, "CORE")
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/projects/CORE/architecture", nil, "alice")
	if response.Code != http.StatusNotFound || decodeBody[map[string]string](t, response)["code"] != "SOURCE_NOT_FOUND" {
		t.Fatalf("tree without source: status=%d body=%s", response.Code, response.Body.String())
	}
	anonymous := httptest.NewRecorder()
	handler.ServeHTTP(anonymous, httptest.NewRequest(http.MethodGet, "/api/v1/projects/CORE/architecture", nil))
	if anonymous.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous tree read: status=%d", anonymous.Code)
	}
}
