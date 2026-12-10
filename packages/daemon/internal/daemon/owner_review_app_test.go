package daemon

import (
	"context"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The owner's pull request is approved by Legion's reviewer: the plan `implementer:owner
// reviewer`, registered through register_plan. The owner opens the issue's pull request from its
// slot while it does step 1, so GitHub names the App whose credential the slot holds then as its
// author: the App of the role the daemon's own lookup gives the slot (runtime.SlotRole over
// ownerActsAs, the role a runtime writes the slot's gh files for), which is the implement App's.
// The owner's complete_step of step 1 moves the issue to reviewing; the reviewer, whose slot holds
// the review App, approves the pull request on the fake GitHub, which takes the approval, since
// GitHub refuses an App's approval only of a pull request that App opened, and the approval reaches
// the daemon as Envoy relays GitHub's review. It moves the issue past reviewing, to merging with
// the owner's retro beside the merge (lastStepInto), and the owner's rated report and the merge end
// the walk at done.
//
// The control is a mutation of the release's code, run by hand: the owner's slot left on the review
// App while it does `implementer:owner` (record.OwnersPlaceActsAs answering no act at a step, the
// rule both the slot's lookup and the outbox's credential check read). The pull request is then
// the review App's own, the fake GitHub refuses the reviewer's approval of it (422), nothing
// reaches the daemon, and the issue stays at reviewing: the test fails there. A mutation of
// ownerSlotRole alone fails earlier, at the owner's told step, since the outbox holds that notice
// until the slot acts as the implement App.
func TestAReviewerApprovesTheOwnersPullRequest(t *testing.T) {
	t.Parallel()
	r := newOwnerStepsRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), 1, config.Project{})
	owner := r.worker(claim.RoleArchitect)
	r.givePlan("implementer:owner", "reviewer")
	r.openGate(phase.Implementing)
	told := r.waitOwnerNotices(record.OwnerStepNotice, 1)
	if step := told[0].OwnerStep; told[0].Role != claim.RoleImplementer || step == nil || step.Kind != "step" || step.Place != 1 {
		t.Fatalf("the owner of %s was told %+v, want the owner-step of step 1, implementer:owner", r.key, told[0])
	}

	author, _ := r.slotApp(owner.token, claim.RoleArchitect)
	r.github.openAs("legion/"+r.key, r.number, author)
	handoff, version := r.writeHandoff(owner.session, "implement")
	if status, body := r.ownerReports(1, api.CompleteStepRequest{Summary: "implemented", Commit: stepRecordsHead,
		HandoffID: handoff, HandoffVersion: version}); status != http.StatusOK {
		t.Fatalf("the owner's complete_step of step 1 of %s = %d %s, want 200", r.key, status, body)
	}
	r.waitPhase(phase.Reviewing)

	reviewer := r.worker(claim.RoleReviewer)
	reviewer.take()
	reviewer.endTurn()
	approver, bearer := r.slotApp(reviewer.token, claim.RoleReviewer)
	if approver != reviewAppLogin {
		t.Fatalf("%s's reviewer approves as %s, want the review App %s", r.key, approver, reviewAppLogin)
	}
	if status, body := r.submitApproval(bearer); status != http.StatusOK {
		testwait.Holds(liveSettle, 100*time.Millisecond, func() bool { return r.d.state().Issues[r.key].Phase != phase.Reviewing })
		t.Fatalf("GitHub refused the reviewer's approval of %s's pull request, whose author is %s: %d %s; the issue stands in %s, want it past reviewing",
			r.key, author, status, body, r.d.state().Issues[r.key].Phase)
	}
	r.approve(reviewer, r.number)
	r.waitPhase(r.lastStepInto())
	if author != implementerLogin {
		t.Fatalf("the pull request %s's owner opened from its slot names %s as its author, want the implement App %s", r.key, author, implementerLogin)
	}

	r.waitOwnerNotices(record.OwnerStepNotice, 2)
	if status, body := r.rateRetro(); status != http.StatusOK {
		t.Fatalf("the owner's complete_step of %s's retro = %d %s, want 200", r.key, status, body)
	}
	r.waitPhase(phase.Merging)
	r.merge()
}

// slotApp is the App whose gh credential the slot of token holds, where its claim is of role: the
// App of the role the daemon's own lookup gives that slot (runtime.SlotRole over ownerActsAs, the
// role a runtime writes the slot's gh files for), as appauth.AppRoleFor names it. It answers the
// account GitHub names that App's acts by and the bearer a test submits a review as it
// (stepRecordsAppTokens).
func (r *ownerStepsRig) slotApp(token claim.Token, role claim.Role) (login, bearer string) {
	r.t.Helper()
	acting, err := runtime.SlotRole(context.Background(), ownerActsAs(r.st.Pool(), r.records), token, role)
	if err != nil {
		r.t.Fatalf("read the role whose App the slot of %s holds: %v", token, err)
	}
	app, err := appauth.AppRoleFor(acting, nil, appauth.Planned{})
	if err != nil {
		r.t.Fatalf("the App of %s, the role the slot of %s acts as: %v", acting, token, err)
	}
	login = reviewAppLogin
	if app == appauth.Implement {
		login = implementerLogin
	}
	for held, account := range stepRecordsAppTokens {
		if account == login {
			bearer = held
		}
	}
	return login, bearer
}

// submitApproval is an approving review of the walk's pull request at stepRecordsHead submitted to
// the fake GitHub under bearer, as an App's agent submits one with gh; it answers GitHub's status
// and body.
func (r *ownerStepsRig) submitApproval(bearer string) (int, string) {
	r.t.Helper()
	request, err := http.NewRequest(http.MethodPost, r.github.url+"/repos/"+liveRepo+"/pulls/"+strconv.Itoa(r.number)+"/reviews",
		strings.NewReader(`{"event":"APPROVE","commit_id":"`+stepRecordsHead+`"}`))
	if err != nil {
		r.t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+bearer)
	// A transport of its own: the daemon in this process calls the fake GitHub over
	// http.DefaultTransport, whose idle connections another test's httptest.Server.Close closes
	// (docs/testing/a-request-on-httpdefaulttransport-beside-other-tests-servers.md).
	transport := &http.Transport{}
	defer transport.CloseIdleConnections()
	response, err := (&http.Client{Transport: transport}).Do(request)
	if err != nil {
		r.t.Fatalf("submit the approval of %s's pull request: %v", r.key, err)
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		r.t.Fatalf("read GitHub's answer to the approval of %s's pull request: %v", r.key, err)
	}
	return response.StatusCode, string(body)
}
