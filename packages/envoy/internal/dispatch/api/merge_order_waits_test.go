package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

// mergeWaitsRepo and mergeWaitsHead are the pull request head the receipt fixtures post at.
const (
	mergeWaitsRepo = "acme/widgets"
	mergeWaitsHead = "abababababababababababababababababababab"
)

// issueWaitsPath is the route's path for project.
func issueWaitsPath(project string) string {
	return "/api/v1/projects/" + project + "/merge-window/issue-waits"
}

// postReceipt makes dependent wait on predecessor through a merge_after link, opens a pull request
// of dependent at mergeWaitsHead, and records the window's receipt of it at that head under check
// run 901, waits waits, as the window's posting transaction does.
func postReceipt(t *testing.T, rig *privateProjectRig, dependent, predecessor string, waits []delivery.MergeWait, rank *delivery.InheritedRank) {
	t.Helper()
	ctx := context.Background()
	pool := rig.database.Pool
	if _, err := pool.Exec(ctx, `insert into issue_links (issue_key, kind, target_key) values ($1, 'merge_after', $2)`, dependent, predecessor); err != nil {
		t.Fatalf("link %s merge_after %s: %v", dependent, predecessor, err)
	}
	if err := delivery.UpsertPullRequestHead(ctx, pool, nil, delivery.PullRequestHead{
		Repo: mergeWaitsRepo, Number: 61, HeadSHA: mergeWaitsHead, HeadRef: "legion/" + dependent, BaseRef: "main", State: "open",
		IssueKey: &dependent, AttributionSource: "branch", AttributionComplete: true, Title: dependent + ": the work",
		URL: "https://github.com/" + mergeWaitsRepo + "/pull/61",
	}); err != nil {
		t.Fatalf("open the pull request of %s: %v", dependent, err)
	}
	digests, err := delivery.MergeOrderRelationDigests(ctx, pool, []string{dependent})
	if err != nil {
		t.Fatalf("read the merge order of %s: %v", dependent, err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the post: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := delivery.RecordIssueMergeReceipts(ctx, tx, rig.deps.Events, mergeWaitsRepo, mergeWaitsHead, 901, "fingerprint", []delivery.IssueMergeReceipt{{
		IssueKey: dependent, RelationDigest: digests[dependent], Waits: waits, InheritedRank: rank,
	}}); err != nil {
		t.Fatalf("record the receipt of %s: %v", dependent, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the post: %v", err)
	}
}

// issueWaitsAnswer is the route's answer as a test reads it.
type issueWaitsAnswer struct {
	Project string                     `json:"project"`
	Issues  []delivery.IssueMergeWaits `json:"issues"`
}

// TestTheIssueWaitsRouteAnswersAVisibleProjectsReceipts: GET
// /api/v1/projects/{key}/merge-window/issue-waits answers a project its caller may read with each
// of its issues that holds a merge order, as the window last posted it, by the credential that names
// the private project and by a person alike.
func TestTheIssueWaitsRouteAnswersAVisibleProjectsReceipts(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	dependent := rig.issue(t, privateTestProject, "The dependent", nil)
	predecessor := rig.issue(t, privateTestProject, "The predecessor", nil)
	waits := []delivery.MergeWait{{Predecessor: predecessor, Reason: delivery.MergeWaitOrderPending}}
	rank := &delivery.InheritedRank{Ranks: []string{"P0"}, LentBy: []string{predecessor}}
	postReceipt(t, rig, dependent, predecessor, waits, rank)
	rig.makePrivate(t)

	read := rig.send(t, namingToken, http.MethodGet, issueWaitsPath(privateTestProject), nil)
	requireTaken(t, "the read by the token naming the private project", read, http.StatusOK)
	t.Logf("GET %s answers %s", issueWaitsPath(privateTestProject), strings.TrimSpace(read.Body.String()))
	answer := decodeBody[issueWaitsAnswer](t, read)
	if answer.Project != privateTestProject || len(answer.Issues) != 1 {
		t.Fatalf("the answer is %+v, want project %s with one issue", answer, privateTestProject)
	}
	got := answer.Issues[0]
	if got.Issue != dependent || got.State != delivery.MergeWaitsCurrent || got.Repo != mergeWaitsRepo || got.HeadSHA != mergeWaitsHead ||
		got.CheckRunID != 901 || got.ReceiptSeq <= 0 || got.PostedAt == nil || len(got.Waits) != 1 || got.Waits[0] != waits[0] ||
		got.InheritedRank == nil || got.InheritedRank.LentBy[0] != predecessor {
		t.Fatalf("the answer's issue is %+v, want %s current at %s@%s from check run 901, waiting on %s with the rank it lends", got, dependent, mergeWaitsRepo, mergeWaitsHead, predecessor)
	}
	if person := rig.asPerson(t, http.MethodGet, issueWaitsPath(privateTestProject), nil); person.Code != http.StatusOK || person.Body.String() != read.Body.String() {
		t.Fatalf("the person's read: status=%d body=%s, want the token's answer", person.Code, person.Body.String())
	}
}

// TestTheIssueWaitsRouteAnswersAnInvisiblePrivateProjectAsAMissingOne: a credential that names
// another project reads a private project it does not name as a project that does not exist, 404
// PROJECT_NOT_FOUND in one body, naming none of its issues; the token that names it reads it.
func TestTheIssueWaitsRouteAnswersAnInvisiblePrivateProjectAsAMissingOne(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	dependent := rig.issue(t, privateTestProject, "The private dependent", nil)
	predecessor := rig.issue(t, privateTestProject, "The private predecessor", nil)
	postReceipt(t, rig, dependent, predecessor, nil, nil)
	rig.makePrivate(t)

	hidden := rig.send(t, scopedToken, http.MethodGet, issueWaitsPath(privateTestProject), nil)
	missing := rig.send(t, scopedToken, http.MethodGet, issueWaitsPath(missingProject), nil)
	if code, _ := refusalOf(t, hidden); hidden.Code != http.StatusNotFound || code != apicode.ProjectNotFound.V1Name() {
		t.Fatalf("the read of the private project by a token naming another: status=%d body=%s, want 404 %s",
			hidden.Code, hidden.Body.String(), apicode.ProjectNotFound.V1Name())
	}
	if hidden.Code != missing.Code || hidden.Body.String() != missing.Body.String() {
		t.Fatalf("the private project answers %d %s and a missing one %d %s, want one answer",
			hidden.Code, hidden.Body.String(), missing.Code, missing.Body.String())
	}
	if strings.Contains(hidden.Body.String(), dependent) {
		t.Fatalf("the refusal %s names the private issue %s", hidden.Body.String(), dependent)
	}
	requireTaken(t, "the read by the token naming the private project", rig.send(t, namingToken, http.MethodGet, issueWaitsPath(privateTestProject), nil), http.StatusOK)
}

// TestTheIssueWaitsRouteAnswersAProjectWithNoMergeOrderWithNoIssues: a project none of whose issues
// holds a merge order or a receipt answers `issues: []`, never null.
func TestTheIssueWaitsRouteAnswersAProjectWithNoMergeOrderWithNoIssues(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	rig.issue(t, brokerTestProject, "An issue with no merge order", nil)
	read := rig.send(t, scopedToken, http.MethodGet, issueWaitsPath(brokerTestProject), nil)
	requireTaken(t, "the read of a project with no merge order", read, http.StatusOK)
	if got, want := strings.TrimSpace(read.Body.String()), `{"project":"`+brokerTestProject+`","issues":[]}`; got != want {
		t.Fatalf("the answer is %s, want %s", got, want)
	}
}

// legionViewWaits is the issue Legion view as a test reads its merge waits: whether the project
// names a daemon, the daemon's state of the issue, and merge_waits, raw beside its decode so []
// and null stay apart.
type legionViewWaits struct {
	Configured    bool                     `json:"configured"`
	State         json.RawMessage          `json:"state"`
	MergeWaits    delivery.IssueMergeWaits `json:"merge_waits"`
	MergeWaitsRaw json.RawMessage          `json:"-"`
}

// readLegionViewWaits reads GET /api/v1/issues/{key}/legion as a person.
func readLegionViewWaits(t *testing.T, rig *privateProjectRig, key string) legionViewWaits {
	t.Helper()
	read := rig.asPerson(t, http.MethodGet, "/api/v1/issues/"+key+"/legion", nil)
	requireTaken(t, "the Legion read of "+key, read, http.StatusOK)
	view := decodeBody[legionViewWaits](t, read)
	view.MergeWaitsRaw = decodeBody[map[string]json.RawMessage](t, read)["merge_waits"]
	return view
}

// TestTheIssueLegionViewReadsMergeWaitsFromTheReceipts: GET /api/v1/issues/{key}/legion answers
// merge_waits from the window's receipts (delivery.ReadIssueMergeWaits) for an issue of a project
// that names no Legion daemon, with no state published: current with its waits where the window
// posted about it, and unknown no_receipt with [] waits where it did not. GET
// /api/v2/issues/{key}?include=legion carries the same member.
func TestTheIssueLegionViewReadsMergeWaitsFromTheReceipts(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	dependent := rig.issue(t, brokerTestProject, "The dependent", nil)
	predecessor := rig.issue(t, brokerTestProject, "The predecessor", nil)
	waits := []delivery.MergeWait{{Predecessor: predecessor, Reason: delivery.MergeWaitSeparateEntry}}
	postReceipt(t, rig, dependent, predecessor, waits, nil)

	view := readLegionViewWaits(t, rig, dependent)
	if view.Configured || string(view.State) != "null" {
		t.Fatalf("the view says configured %v and state %s, want a project that names no daemon: false and null", view.Configured, view.State)
	}
	got := view.MergeWaits
	if got.Issue != dependent || got.State != delivery.MergeWaitsCurrent || got.CheckRunID != 901 || len(got.Waits) != 1 || got.Waits[0] != waits[0] || got.InheritedRank != nil {
		t.Fatalf("the view's merge_waits is %s, want %s current from check run 901 waiting on %s", view.MergeWaitsRaw, dependent, predecessor)
	}

	none := readLegionViewWaits(t, rig, predecessor)
	if none.MergeWaits.State != delivery.MergeWaitsUnknown || none.MergeWaits.Unknown != delivery.MergeWaitsNoReceipt ||
		!strings.Contains(string(none.MergeWaitsRaw), `"waits":[]`) || !strings.Contains(string(none.MergeWaitsRaw), `"inherited_rank":null`) {
		t.Fatalf("the view of %s, which the window never posted about, has merge_waits %s, want unknown no_receipt with [] waits and a null inherited rank", predecessor, none.MergeWaitsRaw)
	}

	v2 := rig.asPerson(t, http.MethodGet, "/api/v2/issues/"+dependent+"?include=legion", nil)
	requireTaken(t, "the /api/v2 read of "+dependent+" with include=legion", v2, http.StatusOK)
	member := decodeBody[struct {
		Legion map[string]json.RawMessage `json:"legion"`
	}](t, v2).Legion["merge_waits"]
	if string(member) != string(view.MergeWaitsRaw) {
		t.Fatalf("the /api/v2 legion member's merge_waits is %s, want the /api/v1 view's %s", member, view.MergeWaitsRaw)
	}
}
