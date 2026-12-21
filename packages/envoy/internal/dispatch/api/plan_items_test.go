package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type checkedPlanItem struct {
	ID      string `json:"item_id"`
	Block   string `json:"block_id"`
	Kind    string `json:"kind"`
	State   string `json:"state"`
	Holder  string `json:"holder_session"`
	Version int64  `json:"revision"`
	Decided *struct {
		Confirmed bool `json:"confirmed"`
	} `json:"decided_by"`
}

func TestPlanCheckInIsAtomicAndDoesNotWriteThePlan(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{issueCreateScope: true})
	issue := createPlainIssue(t, rig.handler, brokerTestProject)
	const planText = ":::plan_task{#review}\nReview the draft.\n:::\n\n" +
		":::plan_task{#ship}\nShip the draft.\n:::\n\n:::plan_task{#cancel}\nCancel the old job.\n:::\n"
	plan := createIssueDocument(t, rig.handler, issue, "plan.md", planText)
	comment := rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]string{"body": "Retire the old job."})
	if comment.Code != http.StatusCreated {
		t.Fatalf("decision comment: %d %s", comment.Code, comment.Body)
	}
	decision := "dispatch://" + issue + "/comment/" + decodeBody[model.Comment](t, comment).ID
	caller := newBrokerCaller(t)
	cred := liveNamedToken(caller.jkt)
	rig.broker.Says("check-in", cred)
	foreign := newBrokerCaller(t)
	foreignCred := liveNamedToken(foreign.jkt)
	foreignCred.Session = "unrelated-session"
	rig.broker.Says("foreign", foreignCred)
	base := "/api/v2/issues/" + issue
	items := func() map[string]checkedPlanItem {
		t.Helper()
		result := rig.asPerson(t, http.MethodGet, base+"/items", nil)
		if result.Code != http.StatusOK {
			t.Fatalf("items: %d %s", result.Code, result.Body)
		}
		read := decodeBody[struct {
			Items []checkedPlanItem `json:"items"`
		}](t, result)
		byBlock := make(map[string]checkedPlanItem, len(read.Items))
		for _, item := range read.Items {
			byBlock[item.Block] = item
		}
		return byBlock
	}
	before := items()
	if len(before) != 3 {
		t.Fatalf("initial items: %+v", before)
	}
	for name, item := range before {
		if item.ID == "" || item.Version < 1 || item.Kind != "owner" || item.State != "open" {
			t.Fatalf("before %s: %+v", name, item)
		}
	}
	change := func(name string, fields map[string]any) map[string]any {
		fields["item_id"] = before[name].ID
		fields["revision"] = before[name].Version
		return fields
	}
	send := func(key string, note string, changes ...map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		req := caller.presenting(t, http.MethodPost, base+"/plan-updates", "check-in", map[string]any{"note": note, "changes": changes})
		req.Header.Set(contracts.IdempotencyKeyHeader, key)
		return rig.serve(req)
	}
	const versionCount = `select count(*) from artifact_versions where artifact_id = $1`
	ctx := context.Background()
	versions := func() int {
		t.Helper()
		var count int
		if err := rig.database.Pool.QueryRow(ctx, versionCount, plan.ID).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	events := func() int64 {
		t.Helper()
		return countRows(t, rig.database, "select count(*) from events where type = 'plan.updated'")
	}
	originalVersions := versions()
	moves := []map[string]any{
		change("review", map[string]any{"state": "waiting", "holder_session": cred.Session, "waits_on": map[string]string{"kind": "pull_request", "ref": "https://github.com/Acme/Widget/pull/78"}, "check_at": time.Now().UTC().Add(time.Hour)}),
		change("ship", map[string]any{"state": "done", "evidence_url": "https://example.com/review"}),
		change("cancel", map[string]any{"state": "dropped", "reason": "No longer needed", "requested_by": map[string]string{"person": "else@example.com", "link": decision}, "decided_by": map[string]string{"person": "else@example.com", "link": decision}}),
	}
	note := strings.Repeat("a", 500)
	if refused := send("bad-note", note+"a", moves...); refused.Code != http.StatusBadRequest {
		t.Fatalf("long note: %d %s", refused.Code, refused.Body)
	}
	if refused := send("bad-batch", "atomic control", moves[0], change("ship", map[string]any{"state": "done"})); refused.Code != http.StatusBadRequest {
		t.Fatalf("missing evidence: %d %s", refused.Code, refused.Body)
	}
	if refused := send("late-check", "late wait", change("review", map[string]any{
		"state": "waiting", "waits_on": map[string]string{"kind": "time"}, "check_at": time.Now().UTC().Add(25 * time.Hour),
	})); refused.Code != http.StatusBadRequest {
		t.Fatalf("check more than 24 hours ahead: %d %s", refused.Code, refused.Body)
	}
	if after := items(); after["review"].State != "open" || after["review"].Version != before["review"].Version || events() != 0 {
		t.Fatalf("refused batch changed state: %+v", after)
	}
	for range 2 {
		if got := send("check-in-once", note, moves...); got.Code != http.StatusOK {
			t.Fatalf("check-in or replay: %d %s", got.Code, got.Body)
		}
	}
	after := items()
	if after["review"].State != "waiting" || after["review"].Holder != cred.Session || after["ship"].State != "done" || after["cancel"].State != "dropped" || after["cancel"].Decided == nil || after["cancel"].Decided.Confirmed {
		t.Fatalf("check-in changes or decision provenance: %+v", after)
	}
	if got := events(); got != 1 {
		t.Fatalf("replayed check-in wrote %d events", got)
	}
	var notify, settled bool
	if err := rig.database.Pool.QueryRow(ctx, `select notify, published_at is not null from events where type = 'plan.updated'`).Scan(&notify, &settled); err != nil || notify || !settled {
		t.Fatalf("check-in entered delivery: notify=%v settled=%v err=%v", notify, settled, err)
	}
	if got := versions(); got != originalVersions {
		t.Fatalf("check-in wrote document versions: before=%d after=%d", originalVersions, got)
	}
	if stale := send("stale", "stale control", moves[0]); stale.Code != http.StatusConflict {
		t.Fatalf("stale revision: %d %s", stale.Code, stale.Body)
	}
	body := map[string]any{"note": "foreign control", "changes": []map[string]any{{"item_id": after["review"].ID, "revision": after["review"].Version, "state": "open"}}}
	req := foreign.presenting(t, http.MethodPost, base+"/plan-updates", "foreign", body)
	req.Header.Set(contracts.IdempotencyKeyHeader, "foreign")
	if got := rig.serve(req); got.Code != http.StatusForbidden {
		t.Fatalf("foreign holder: %d %s", got.Code, got.Body)
	}
	if got := events(); got != 1 {
		t.Fatalf("refused updates wrote %d events", got)
	}
	history := func(query string) planCheckInPage {
		t.Helper()
		got := rig.asPerson(t, http.MethodGet, base+"/plan-updates"+query, nil)
		if got.Code != http.StatusOK {
			t.Fatalf("check-in history: %d %s", got.Code, got.Body)
		}
		return decodeBody[planCheckInPage](t, got)
	}
	first := history("")
	if len(first.Items) != 1 || first.Items[0].Note != note || !first.Items[0].Actor.Proven ||
		first.Items[0].Actor.ID != cred.Session || len(first.Items[0].Changes) != 3 ||
		first.Items[0].Changes[0].From.State != "open" || first.Items[0].Changes[0].To.State != "waiting" {
		t.Fatalf("first history row lost its change or actor: %+v", first)
	}
	if wait := first.Items[0].Changes[0].To.WaitsOn; wait == nil || wait.Ref != "acme/widget#78" {
		t.Fatalf("check-in did not normalize the pull request wait: %+v", wait)
	}
	if wrote := send("confirmed-drop", "Link the actual decision", map[string]any{
		"item_id": after["cancel"].ID, "revision": after["cancel"].Version,
		"requested_by": map[string]string{"person": brokerTestPerson, "link": decision},
		"decided_by":   map[string]string{"person": brokerTestPerson, "link": decision},
	}); wrote.Code != http.StatusOK {
		t.Fatalf("record the actual decision: %d %s", wrote.Code, wrote.Body)
	}
	if got := items()["cancel"]; got.Decided == nil || !got.Decided.Confirmed {
		t.Fatalf("author probe did not confirm the person's own decision: %+v", got)
	}
	newest := history("?limit=1")
	if len(newest.Items) != 1 || newest.Items[0].Note != "Link the actual decision" ||
		newest.Total != 2 || newest.Limit != 1 || newest.Offset != 0 ||
		newest.NextBefore == nil || *newest.NextBefore != newest.Items[0].Seq {
		t.Fatalf("first page: %+v", newest)
	}
	prev := history("?before=" + strconv.Itoa(*newest.NextBefore) + "&limit=1")
	if len(prev.Items) != 1 || prev.Items[0].Seq != first.Items[0].Seq || prev.Total != 1 || prev.NextBefore != nil {
		t.Fatalf("second page: %+v", prev)
	}
	filtered := history("?after=" + strconv.Itoa(first.Items[0].Seq) + "&offset=1&limit=1")
	if len(filtered.Items) != 0 || filtered.Total != 1 || filtered.Offset != 1 || filtered.NextBefore != nil {
		t.Fatalf("offset after a lower sequence: %+v", filtered)
	}
	latest := decodeBody[issueItems](t, rig.asPerson(t, http.MethodGet, base+"/items", nil)).LatestCheckIn
	if latest == nil || latest.Seq != *newest.NextBefore {
		t.Fatalf("latest summary disagrees with the history: %+v", latest)
	}
	if wrote := issueDocumentUpload(t, rig.handler, issue, "plan.md", strings.Replace(planText, "Review the draft.", "Review the changed draft.", 1)); wrote.Code != http.StatusCreated {
		t.Fatalf("document version control: %d %s", wrote.Code, wrote.Body)
	}
	if got := versions(); got <= originalVersions {
		t.Fatalf("version probe did not see document edit: %d", got)
	}
}

func TestPlanCheckInCannotWriteLegionTaskState(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{issueCreateScope: true})
	parent := createPlainIssue(t, rig.handler, brokerTestProject)
	if patched := rig.asPerson(t, http.MethodPatch, "/api/v2/issues/"+parent, map[string]any{"labels": []string{"legion"}}); patched.Code != http.StatusOK {
		t.Fatalf("label the parent: %d %s", patched.Code, patched.Body)
	}
	child := rig.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]string{"project": brokerTestProject, "parent": parent, "title": "Check the selected plan"})
	if child.Code != http.StatusCreated {
		t.Fatalf("create child: %d %s", child.Code, child.Body)
	}
	issue := decodeBody[model.Issue](t, child).Key
	const stage = ":::plan_task{#build steps=\"implementer\"}\nBuild it.\n:::\n"
	const owned = ":::plan_task{#organize}\nOrganize a review.\n:::\n"
	plan := createIssueDocument(t, rig.handler, issue, "plan.md", stage+"\n"+owned)
	base := "/api/v2/issues/" + issue
	read := func() issueItems {
		t.Helper()
		got := rig.asPerson(t, http.MethodGet, base+"/items", nil)
		if got.Code != http.StatusOK {
			t.Fatalf("read plan items: %d %s", got.Code, got.Body)
		}
		return decodeBody[issueItems](t, got)
	}
	before := read()
	if !before.LegionManaged || len(before.Items) != 2 || before.Items[0].Kind != "owner" || before.Items[0].BlockID != "build" {
		t.Fatalf("before selecting a plan: %+v", before)
	}
	caller := newBrokerCaller(t)
	rig.broker.Says("daemon", liveDaemonToken(caller.jkt))
	path := "/api/v1/issues/" + issue + "/plans/cea96600-f8bc-44bd-93dd-6414f2d02110"
	selectPlan := func(version int) {
		t.Helper()
		saved := rig.serve(caller.presenting(t, http.MethodPut, path, "daemon", map[string]any{
			"generation": 3, "source": "owner", "artifact_id": plan.ID, "version": version,
			"tasks": []map[string]any{{"id": "build", "steps": []string{"implementer"}}},
		}))
		if saved.Code != http.StatusOK {
			t.Fatalf("register the selected plan: %d %s", saved.Code, saved.Body)
		}
	}
	selectPlan(1)
	after := read()
	if len(after.Items) != 2 || after.Items[0].Kind != "legion" || after.Items[0].BlockID != "build" ||
		after.Items[0].Steps == nil || len(*after.Items[0].Steps) != 1 || (*after.Items[0].Steps)[0].State != "not started" {
		t.Fatalf("selected plan and steps: %+v", after)
	}
	try := func(id string, selector string, value string, revision int64) *httptest.ResponseRecorder {
		t.Helper()
		req := withPerson(brokerRequest(t, http.MethodPost, base+"/plan-updates", map[string]any{
			"note": "State change", "changes": []map[string]any{{selector: value, "revision": revision, "state": "open"}},
		}, "", ""), brokerTestPerson)
		req.Header.Set(contracts.IdempotencyKeyHeader, id)
		return rig.serve(req)
	}
	if got := try("legion-block", "block_id", "build", 1); got.Code != http.StatusConflict || !strings.Contains(got.Body.String(), "PLAN_ITEM_LEGION") {
		t.Fatalf("change selected task by block id: %d %s", got.Code, got.Body)
	}
	if got := try("legion-id", "item_id", after.Items[0].ItemID, 1); got.Code != http.StatusConflict || !strings.Contains(got.Body.String(), "PLAN_ITEM_LEGION") {
		t.Fatalf("change selected task by item id: %d %s", got.Code, got.Body)
	}
	stepsPath := "/api/v1/issues/" + issue + "/steps"
	selectedBefore := rig.asPerson(t, http.MethodGet, stepsPath, nil)
	if got := try("owner-id", "item_id", after.Items[1].ItemID, after.Items[1].Revision); got.Code != http.StatusOK {
		t.Fatalf("change owner item on a Legion issue: %d %s", got.Code, got.Body)
	}
	if got := rig.asPerson(t, http.MethodGet, stepsPath, nil); got.Code != http.StatusOK || got.Body.String() != selectedBefore.Body.String() {
		t.Fatalf("check-in changed the plan Legion selected: before=%s after=%s", selectedBefore.Body, got.Body)
	}
	if wrote := issueDocumentUpload(t, rig.handler, issue, "plan.md", owned); wrote.Code != http.StatusCreated {
		t.Fatalf("remove the source block: %d %s", wrote.Code, wrote.Body)
	}
	dropped := read()
	if len(dropped.Items) != 2 || dropped.Items[0].Kind != "legion" || dropped.Items[0].RemovedAt != nil {
		t.Fatalf("removing selected work made another owner item: %+v", dropped)
	}
	if wrote := issueDocumentUpload(t, rig.handler, issue, "plan.md", stage+"\n"+owned); wrote.Code != http.StatusCreated {
		t.Fatalf("restore the source block: %d %s", wrote.Code, wrote.Body)
	}
	selectPlan(3)
	if got := rig.asPerson(t, http.MethodGet, stepsPath, nil); got.Code != http.StatusOK || got.Body.String() == selectedBefore.Body.String() {
		t.Fatalf("selected-plan probe missed a real selection change: %d %s", got.Code, got.Body)
	}
}

func TestAcceptanceReusedBlockRefusesTheFormerItemsRevision(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{issueCreateScope: true})
	issue := createPlainIssue(t, rig.handler, brokerTestProject)
	const original = ":::plan_task{#review}\nReview the draft.\n:::\n"
	const replacement = ":::plan_task{#review}\nReview the published report.\n:::\n"
	createIssueDocument(t, rig.handler, issue, "plan.md", original)
	base := "/api/v2/issues/" + issue
	read := func() planItem {
		t.Helper()
		got := rig.asPerson(t, http.MethodGet, base+"/items", nil)
		if got.Code != http.StatusOK {
			t.Fatalf("read items: %d %s", got.Code, got.Body)
		}
		items := decodeBody[issueItems](t, got).Items
		if len(items) != 1 || items[0].BlockID != "review" || items[0].ItemID == "" {
			t.Fatalf("did not read the review item: %s", got.Body)
		}
		return items[0]
	}
	before := read()
	caller := newBrokerCaller(t)
	rig.broker.Says("review-session", liveNamedToken(caller.jkt))
	checkIn := func(key, field, selector string, revision int64, want int) {
		t.Helper()
		r := caller.presenting(t, http.MethodPost, base+"/plan-updates", "review-session", map[string]any{
			"note": "The review passed.", "changes": []map[string]any{{field: selector, "revision": revision,
				"state": "done", "evidence_url": "https://example.com/old-draft-review"}},
		})
		r.Header.Set(contracts.IdempotencyKeyHeader, key)
		got := rig.serve(r)
		if got.Code != want {
			t.Fatalf("%s check-in: got HTTP %d, want %d: %s", key, got.Code, want, got.Body)
		}
	}
	checkIn("initial", "item_id", before.ItemID, before.Revision, http.StatusOK)
	for _, markdown := range []string{"No review is pending.\n", replacement} {
		if got := issueDocumentUpload(t, rig.handler, issue, "plan.md", markdown); got.Code != http.StatusCreated {
			t.Fatalf("write plan: %d %s", got.Code, got.Body)
		}
	}
	after := read()
	if after.ItemID == before.ItemID || after.State != "open" {
		t.Fatalf("the fixture did not create distinct open work: %+v", after)
	}
	checkIn("old-item", "item_id", before.ItemID, before.Revision, http.StatusConflict)
	checkIn("old-block", "block_id", before.BlockID, before.Revision, http.StatusConflict)
	if item := read(); item.ItemID != after.ItemID || item.Revision != after.Revision || item.State != after.State {
		t.Fatalf("the stale write modified the new item: before=%+v after=%+v", after, item)
	}
}
