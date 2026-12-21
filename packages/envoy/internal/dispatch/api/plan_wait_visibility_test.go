package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const waitTestPlan = ":::plan_task{#wait}\nWait for a dependency.\n:::\n"

type planWaitRig struct {
	*privateProjectRig
	base string
}

func newPlanWaitRig(t *testing.T, plan string) planWaitRig {
	t.Helper()
	rig := newPrivateProjectRig(t, testServerOptions{issueCreateScope: true})
	issue := rig.issue(t, brokerTestProject, "An owner waits for a dependency", nil)
	createIssueDocument(t, rig.handler, issue, "plan.md", plan)
	return planWaitRig{rig, "/api/v2/issues/" + issue}
}

func (r planWaitRig) items(t *testing.T) issueItems {
	t.Helper()
	response := r.asPerson(t, http.MethodGet, r.base+"/items", nil)
	requireTaken(t, "read plan items", response, http.StatusOK)
	return decodeBody[issueItems](t, response)
}

func (r planWaitRig) post(t *testing.T, token string, changes ...planItemChange) *httptest.ResponseRecorder {
	t.Helper()
	request := r.caller.presenting(t, http.MethodPost, r.base+"/plan-updates", token,
		planUpdateInput{Note: new("Check the dependency"), Changes: changes})
	request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
	return r.serve(request)
}

func planWaitChange(item planItem, kind docs.OwnerItemWaitKind, ref string, at time.Time) planItemChange {
	return planItemChange{BlockID: item.BlockID, Revision: item.Revision, State: new(docs.OwnerItemWaiting),
		WaitsOn: &docs.OwnerItemWait{Kind: kind, Ref: ref}, CheckAt: &at}
}

func requirePlanWait(t *testing.T, item docs.OwnerItem, kind docs.OwnerItemWaitKind, ref string, at time.Time) {
	t.Helper()
	if item.State != docs.OwnerItemWaiting || item.WaitsOn == nil || *item.WaitsOn != (docs.OwnerItemWait{Kind: kind, Ref: ref}) ||
		item.CheckAt == nil || !item.CheckAt.Equal(at) {
		t.Fatalf("stored item: %+v, wait=%+v; want %s %q at %s", item, item.WaitsOn, kind, ref, at)
	}
}

func requirePlanWaitRefusal(t *testing.T, response *httptest.ResponseRecorder) string {
	t.Helper()
	if response.Code != http.StatusBadRequest {
		t.Fatalf("wait update: %d %s, want %d", response.Code, response.Body, http.StatusBadRequest)
	}
	code, message := refusalOf(t, response)
	if code != "PLAN_UPDATE_INPUT" {
		t.Fatalf("wait refusal: %q, want PLAN_UPDATE_INPUT", code)
	}
	return message
}

func TestPlanWaitTargetVisibility(t *testing.T) {
	t.Parallel()
	rig := newPlanWaitRig(t, waitTestPlan)
	own := rig.issue(t, brokerTestProject, "Local dependency", nil)
	other := rig.issue(t, privateTestProject, "Cross-project dependency", nil)
	projectDoc := createProjectDocument(t, rig.handler, privateTestProject, "work.md", "# Work\n")
	ask := func(path string) string {
		t.Helper()
		response := rig.asPerson(t, http.MethodPost, "/api/v1/"+path+"/asks", map[string]string{"question": "Can the dependency proceed?"})
		requireTaken(t, "write dependency ask", response, http.StatusCreated)
		return decodeBody[model.Ask](t, response).ID
	}
	ownAsk := ask("issues/" + own)
	otherAsk := ask("issues/" + other)
	documentAsk := ask("artifacts/" + projectDoc.ID)
	otherAskLink := "dispatch://" + other + "/ask/"
	documentAskLink := "dispatch://" + privateTestProject + "/artifact/" + projectDoc.Slug + "/ask/"
	at := time.Now().UTC().Add(time.Hour).Truncate(time.Microsecond)
	item := rig.items(t).Items[0]
	accept := func(t *testing.T, token string, kind docs.OwnerItemWaitKind, ref, canonical string) {
		t.Helper()
		requireTaken(t, "set wait", rig.post(t, token, planWaitChange(item, kind, ref, at)), http.StatusOK)
		item = rig.items(t).Items[0]
		requirePlanWait(t, item.OwnerItem, kind, canonical, at)
	}

	t.Run("same_project", func(t *testing.T) {
		accept(t, scopedToken, docs.OwnerItemWaitIssue, strings.ToLower(own), own)
		accept(t, scopedToken, docs.OwnerItemWaitAsk, "dispatch://"+own+"/ask/"+ownAsk[:8], ownAsk)
	})
	t.Run("public_cross_project", func(t *testing.T) {
		accept(t, scopedToken, docs.OwnerItemWaitAsk, testServerURL+"/issues/"+other+"/asks/"+otherAsk, otherAsk)
		accept(t, scopedToken, docs.OwnerItemWaitAsk, documentAskLink+documentAsk[:8], documentAsk)
		accept(t, scopedToken, docs.OwnerItemWaitIssue, "dispatch://"+other, other)
	})
	rig.makePrivate(t)
	t.Run("retained_target_is_not_revalidated", func(t *testing.T) {
		later := at.Add(time.Minute)
		requireTaken(t, "move the check time without replacing the existing target", rig.post(t, scopedToken,
			planItemChange{BlockID: item.BlockID, Revision: item.Revision, CheckAt: &later}), http.StatusOK)
		item = rig.items(t).Items[0]
		requirePlanWait(t, item.OwnerItem, docs.OwnerItemWaitIssue, other, later)
	})
	const absentAsk = "f7060a32-83f1-461f-a693-fcd08ebbab91"
	for _, target := range []struct {
		name               string
		kind               docs.OwnerItemWaitKind
		ref, missing, want string
	}{
		{"issue_key", docs.OwnerItemWaitIssue, other, "PRIV-99999", other},
		{"issue_link", docs.OwnerItemWaitIssue, "dispatch://" + other, "dispatch://PRIV-99999", other},
		{"ask_uuid", docs.OwnerItemWaitAsk, strings.ToUpper(otherAsk), absentAsk, otherAsk},
		{"issue_ask_link", docs.OwnerItemWaitAsk, otherAskLink + otherAsk, otherAskLink + absentAsk, otherAsk},
		{"issue_ask_prefix", docs.OwnerItemWaitAsk, otherAskLink + otherAsk[:8], otherAskLink + absentAsk[:8], otherAsk},
		{"project_ask_link", docs.OwnerItemWaitAsk, documentAskLink + documentAsk, documentAskLink + absentAsk, documentAsk},
		{"project_ask_prefix", docs.OwnerItemWaitAsk, documentAskLink + documentAsk[:8], documentAskLink + absentAsk[:8], documentAsk},
	} {
		t.Run(target.name, func(t *testing.T) {
			hidden := requirePlanWaitRefusal(t, rig.post(t, scopedToken, planWaitChange(item, target.kind, target.ref, at)))
			missing := requirePlanWaitRefusal(t, rig.post(t, scopedToken, planWaitChange(item, target.kind, target.missing, at)))
			if hidden != missing {
				t.Fatalf("unreadable target says %q, missing target says %q", hidden, missing)
			}
			accept(t, namingToken, target.kind, target.ref, target.want)
		})
	}
}

func TestPlanWaitTargetPullRequestIntake(t *testing.T) {
	t.Parallel()
	rig := newPlanWaitRig(t, waitTestPlan)
	setDefaultRepository(t, rig.handler, brokerTestProject, "acme/widgets-preview")
	writeHead(t, rig.database, "ACME/Widgets", 12, newHeadCommit, "closed", "")
	at := time.Now().UTC().Add(time.Hour).Truncate(time.Microsecond)
	item := rig.items(t).Items[0]
	requirePlanWaitRefusal(t, rig.post(t, scopedToken, planWaitChange(item, docs.OwnerItemWaitPullRequest, "acme/widgets-preview#78", at)))
	response := rig.post(t, scopedToken, planWaitChange(item, docs.OwnerItemWaitPullRequest, "https://github.com/Acme/WidGets/pull/78", at))
	requireTaken(t, "wait on a repository with head intake", response, http.StatusOK)
	requirePlanWait(t, rig.items(t).Items[0].OwnerItem, docs.OwnerItemWaitPullRequest, "acme/widgets#78", at)
}

func TestPlanWaitTargetRefusalIsAtomic(t *testing.T) {
	t.Parallel()
	rig := newPlanWaitRig(t, waitTestPlan+"\n:::plan_task{#ship}\nShip the change.\n:::\n")
	before := rig.items(t)
	if len(before.Items) != 2 || before.LatestCheckIn != nil {
		t.Fatalf("want two items with no check-in before the write: %+v", before)
	}
	at := time.Now().UTC().Add(time.Hour).Truncate(time.Microsecond)
	good := planWaitChange(before.Items[0], docs.OwnerItemWaitTime, "", at)
	bad := planWaitChange(before.Items[1], docs.OwnerItemWaitAsk, "f7060a32-83f1-461f-a693-fcd08ebbab91", at)
	requirePlanWaitRefusal(t, rig.post(t, scopedToken, good, bad))
	after := rig.items(t)
	if len(after.Items) != len(before.Items) || after.LatestCheckIn != nil {
		t.Fatalf("refused batch wrote items or a check-in: %+v", after)
	}
	for i, item := range after.Items {
		if old := before.Items[i]; item.ItemID != old.ItemID || item.Revision != old.Revision ||
			item.State != docs.OwnerItemOpen || item.WaitsOn != nil || item.CheckAt != nil || item.HolderSession != old.HolderSession {
			t.Fatalf("refused batch changed item: before=%+v after=%+v", old, item)
		}
	}
	requireTaken(t, "write only the valid change at its original revision", rig.post(t, scopedToken, good), http.StatusOK)
	if after := rig.items(t); after.LatestCheckIn == nil || len(after.LatestCheckIn.Changes) != 1 {
		t.Fatalf("the check-in read missed the control write: %+v", after)
	}
}

func TestPlanWaitTargetTime(t *testing.T) {
	t.Parallel()
	rig := newPlanWaitRig(t, waitTestPlan)
	at := time.Now().UTC().Add(time.Hour).Truncate(time.Microsecond)
	item := rig.items(t).Items[0]
	requirePlanWaitRefusal(t, rig.post(t, scopedToken, planWaitChange(item, docs.OwnerItemWaitTime, "not a time-only wait", at)))
	requireTaken(t, "wait for a time without a target", rig.post(t, scopedToken, planWaitChange(item, docs.OwnerItemWaitTime, "", at)), http.StatusOK)
	requirePlanWait(t, rig.items(t).Items[0].OwnerItem, docs.OwnerItemWaitTime, "", at)
}
