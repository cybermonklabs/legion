package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// podUpdateAnswer is the round the stand-in daemon of these tests answers a request it takes.
var podUpdateAnswer = PodUpdateResponse{
	Round:   "pod:9d3f0c7a-2b41-4a39-9f6b-6c1d0a7e5b22",
	Reasons: "the project's controller asked for the replacement of this pod",
	Opened:  true,
}

// podUpdateHarness is newHarness's daemon serving the pod update with the daemon's own opening of
// the round (the daemon's requestPodUpdate, which this package has none of) stood in for by open,
// and the deployment's Dispatch project set to LEGION, so an issue of another project is one the
// route can tell by its key. asked is each request the stand-in was given, in order: its issue,
// and ` by ` and the architect's claim where an architect asked. logs is what the server logged.
func podUpdateHarness(t *testing.T, open func(issue string) (PodUpdateResponse, error)) (*harness, *[]string, *bytes.Buffer) {
	t.Helper()
	h := newHarness(t)
	asked, logs := &[]string{}, &bytes.Buffer{}
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, DispatchProject: testDispatchProject,
		OperatorToken: testOperatorToken, Controller: h.store, Pool: h.store.Pool(), Record: record.NewStore(),
		Releaser: h.runtime, Trees: h.store, Log: slog.New(slog.NewJSONHandler(logs, nil)),
		RequestPodUpdate: func(_ context.Context, issue string, architect claim.Token) (PodUpdateResponse, error) {
			if architect != "" {
				*asked = append(*asked, issue+" by "+string(architect))
			} else {
				*asked = append(*asked, issue)
			}
			return open(issue)
		},
	}).Handler
	return h, asked, logs
}

// askPodUpdate posts the controller's pod update of issue under grant.
func askPodUpdate(h *harness, grant, issue string) *httptest.ResponseRecorder {
	h.t.Helper()
	return h.request(http.MethodPost, "/legion/v1/issues/pod-update", PodUpdateRequest{GrantID: grant, Issue: issue}, nil)
}

// The route takes the controller's grant or the grant of the architect that owns the issue, a
// Dispatch issue key, and an issue of the daemon's own project, and each refusal is made before
// the daemon is asked anything: a phase worker's grant is 403 CONTROLLER_OR_ARCHITECT_REQUIRED, a
// key that is no issue key 400 INVALID_ISSUE, and an issue of another project 404 NO_CLAIM, the
// code the agent actions give the one form another project's claim takes there, a claim this
// daemon does not supervise.
//
// The negative control is any of the three checks undone: the stand-in daemon is then asked, and
// answers the round with 200.
func TestThePodUpdateNeedsAControllerOrOwnerGrantAnIssueKeyAndAnIssueOfTheDaemonsProject(t *testing.T) {
	h, asked, _ := podUpdateHarness(t, func(string) (PodUpdateResponse, error) { return podUpdateAnswer, nil })
	token, _ := h.launchIn("LEGION-208", "LEGION-209", claim.RoleImplementer)
	registered := h.registered(h.bootToken(token), "ses_implementer")
	var worker GrantResponse
	minted := h.request(http.MethodPost, "/legion/v1/grants", GrantRequest{
		SessionID: "ses_implementer", Secret: registered.Secret, Tree: "LEGION-208", Issue: "LEGION-209",
	}, nil)
	if minted.Code != http.StatusOK {
		t.Fatalf("mint the worker's grant = %d; body %s", minted.Code, minted.Body)
	}
	decodeInto(t, minted, &worker)

	refused(t, askPodUpdate(h, worker.GrantID, "LEGION-209"), http.StatusForbidden, "CONTROLLER_OR_ARCHITECT_REQUIRED")
	controller := controllerGrant(t, h).GrantID
	refused(t, askPodUpdate(h, controller, "legion-209"), http.StatusBadRequest, "INVALID_ISSUE")
	refused(t, askPodUpdate(h, controller, "OTHER-209"), http.StatusNotFound, "NO_CLAIM")
	if len(*asked) != 0 {
		t.Fatalf("the daemon was asked to open a round over the pods of %v, want no request of the three to reach it", *asked)
	}

	// The same controller grant over an issue of the daemon's own project is
	// the daemon's to answer.
	if recorder := askPodUpdate(h, controller, "LEGION-209"); recorder.Code != http.StatusOK {
		t.Fatalf("the controller's pod update of LEGION-209 = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	if !slices.Equal(*asked, []string{"LEGION-209"}) {
		t.Fatalf("the daemon was asked for %v, want LEGION-209 alone", *asked)
	}
}

// The architect that owns an issue asks for the replacement of that issue's pod with its own
// grant. The owner is the end of the owner walk from the issue, as the daemon's pod notices walk
// it: the issue's own architect while its claim holds its role, else the nearest one above it. So
// the root's architect owns the root, and the child's own architect owns the child while it holds
// its role. Each other architect is refused 403 ISSUE_NOT_OWNED, naming the owner, and an
// issue the daemon has no record of is 404 ISSUE_NOT_FOUND; the daemon is asked nothing for them.
// Once the child's architect ends its turn and the operator suspends it, the walk goes up to the
// root's architect, which then owns the child too. The daemon is told which architect asked.
//
// The negative control is the route taking any architect's grant with no owner check: the root
// architect's request for the child and the foreign architect's for the root then reach the
// daemon, where this test wants them refused.
func TestThePodUpdateTakesTheGrantOfTheArchitectThatOwnsTheIssue(t *testing.T) {
	h, asked, _ := podUpdateHarness(t, func(string) (PodUpdateResponse, error) { return podUpdateAnswer, nil })
	root := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	seedTree(t, h, "LEGION-208", "LEGION-209")
	child := newLiveClaimIn(t, h, "LEGION-208", "LEGION-209", claim.RoleArchitect)
	foreign := newLiveClaim(t, h, "LEGION-999", claim.RoleArchitect)

	if recorder := askPodUpdate(h, root.grant(t), "LEGION-208"); recorder.Code != http.StatusOK {
		t.Fatalf("the root architect's pod update of LEGION-208 = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	if recorder := askPodUpdate(h, child.grant(t), "LEGION-209"); recorder.Code != http.StatusOK {
		t.Fatalf("the child architect's pod update of LEGION-209 = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	if text := refused(t, askPodUpdate(h, root.grant(t), "LEGION-209"), http.StatusForbidden, "ISSUE_NOT_OWNED"); !strings.Contains(text, string(child.token)) {
		t.Errorf("the refusal of the root architect's request for LEGION-209 says %q, want it to name the owner %s", text, child.token)
	}
	refused(t, askPodUpdate(h, child.grant(t), "LEGION-208"), http.StatusForbidden, "ISSUE_NOT_OWNED")
	refused(t, askPodUpdate(h, foreign.grant(t), "LEGION-208"), http.StatusForbidden, "ISSUE_NOT_OWNED")
	refused(t, askPodUpdate(h, root.grant(t), "LEGION-404"), http.StatusNotFound, "ISSUE_NOT_FOUND")
	bySelf := []string{"LEGION-208 by " + string(root.token), "LEGION-209 by " + string(child.token)}
	if !slices.Equal(*asked, bySelf) {
		t.Fatalf("the daemon was asked for %v, want %v: LEGION-208 and LEGION-209, each by its owner", *asked, bySelf)
	}

	// An operator's suspension of a claim in a turn waits for that turn to end (202, suspension
	// held), and the claim holds its role until then, so the child's architect ends the turn
	// newLiveClaim started first.
	machine, supervised := h.supervisor.Machine(child.token)
	if !supervised {
		t.Fatalf("no machine for %s", child.token)
	}
	if err := machine.Handle(context.Background(), supervise.StreamTurnEnd{Claim: child.token}); err != nil {
		t.Fatalf("end the turn of %s: %v", child.token, err)
	}
	if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(child.token)+"/suspend", nil); recorder.Code != http.StatusOK {
		t.Fatalf("the operator's suspension of %s = %d, want 200; body %s", child.token, recorder.Code, recorder.Body)
	}
	if recorder := askPodUpdate(h, root.grant(t), "LEGION-209"); recorder.Code != http.StatusOK {
		t.Fatalf("the root architect's pod update of LEGION-209 after the suspension of its own architect = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	if want := append(bySelf, "LEGION-209 by "+string(root.token)); !slices.Equal(*asked, want) {
		t.Fatalf("the daemon was asked for %v, want %v: LEGION-209 again, by the root architect", *asked, want)
	}
}

// What the daemon answers is the route's answer: the round with 200, and one log line naming the
// caller, the issue and the round; each refusal with its own status and code and the daemon's
// sentence unchanged, since that sentence names the issue, the pod or the limit, and a Retry-After
// in whole seconds where the refusal names a wait and none where it names none; and a failure of
// the daemon's own read with 500 POD_UPDATE_FAILED.
//
// The negative control is the refusals answered as one failure (every one 500): each row of the
// table below names the code it reads.
func TestThePodUpdateAnswersTheDaemonsRoundOrItsRefusal(t *testing.T) {
	refusals := map[string]struct {
		refused    *PodUpdateRefused
		status     int
		code       string
		retryAfter string
	}{
		"LEGION-210": {&PodUpdateRefused{Refusal: PodUpdateNoClaim, Message: "this daemon supervises no claim of LEGION-210"}, http.StatusNotFound, "NO_CLAIM", ""},
		"LEGION-211": {&PodUpdateRefused{Refusal: PodUpdateNoPod, Message: "no claim of LEGION-211 records a process in a pod"}, http.StatusNotFound, "NO_POD", ""},
		"LEGION-212": {&PodUpdateRefused{Refusal: PodUpdatePodChanging, Message: "the claims of LEGION-212 record two pods"}, http.StatusConflict, "POD_CHANGING", ""},
		"LEGION-213": {&PodUpdateRefused{Refusal: PodUpdateLimited, Message: "the project's pod_update_max_open_rounds (1) holds back the update round of LEGION-213"}, http.StatusConflict, "POD_UPDATE_LIMITED", ""},
		"LEGION-215": {&PodUpdateRefused{Refusal: PodUpdateNotRecorded, Message: "no claim of LEGION-215 recorded the update round within 30s"}, http.StatusServiceUnavailable, "POD_UPDATE_NOT_RECORDED", ""},
		"LEGION-216": {&PodUpdateRefused{Refusal: PodUpdateBusy, Message: "a sweep of this daemon's update rounds held its walk over the project's issues until the request for LEGION-216 ended", RetryAfter: time.Minute},
			http.StatusServiceUnavailable, "POD_UPDATE_BUSY", "60"},
	}
	h, _, logs := podUpdateHarness(t, func(issue string) (PodUpdateResponse, error) {
		if row, refused := refusals[issue]; refused {
			return PodUpdateResponse{}, row.refused
		}
		if issue == "LEGION-214" {
			return PodUpdateResponse{}, errors.New("read the claims of LEGION-214: the store did not answer")
		}
		return podUpdateAnswer, nil
	})
	controller := controllerGrant(t, h).GrantID

	recorder := askPodUpdate(h, controller, "LEGION-209")
	if recorder.Code != http.StatusOK {
		t.Fatalf("the pod update of LEGION-209 = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	var answer PodUpdateResponse
	decodeInto(t, recorder, &answer)
	if answer != podUpdateAnswer {
		t.Fatalf("the answer = %+v, want the daemon's %+v", answer, podUpdateAnswer)
	}
	var lines []map[string]any
	for line := range strings.SplitSeq(logs.String(), "\n") {
		if !strings.Contains(line, `"msg":"api: the controller asked for the replacement of an issue's pod"`) {
			continue
		}
		var fields map[string]any
		if err := json.Unmarshal([]byte(line), &fields); err != nil {
			t.Fatalf("decode the log line %s: %v", line, err)
		}
		lines = append(lines, fields)
	}
	if len(lines) != 1 || lines[0]["issue"] != "LEGION-209" || lines[0]["round"] != podUpdateAnswer.Round || lines[0]["opened"] != true {
		t.Fatalf("the route logged %v in\n%s\nwant one line naming the controller, LEGION-209 and round %s opened", lines, logs, podUpdateAnswer.Round)
	}

	for issue, row := range refusals {
		refused := askPodUpdate(h, controller, issue)
		var failure Failure
		decodeInto(t, refused, &failure)
		if refused.Code != row.status || failure.Code != row.code || failure.Error != row.refused.Message {
			t.Errorf("the refusal of %s = %d %s %q, want %d %s with the daemon's own %q",
				issue, refused.Code, failure.Code, failure.Error, row.status, row.code, row.refused.Message)
		}
		if got := refused.Header().Get("Retry-After"); got != row.retryAfter {
			t.Errorf("the refusal of %s carries Retry-After %q, want %q", issue, got, row.retryAfter)
		}
	}
	refused(t, askPodUpdate(h, controller, "LEGION-214"), http.StatusInternalServerError, "POD_UPDATE_FAILED")
}
