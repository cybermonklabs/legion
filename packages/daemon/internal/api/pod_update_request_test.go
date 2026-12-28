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

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

var podUpdateAnswer = PodUpdateResponse{
	Round:   "pod:9d3f0c7a-2b41-4a39-9f6b-6c1d0a7e5b22",
	Reasons: "the project's controller asked for the replacement of this pod",
	Opened:  true,
}

func podUpdateHarness(t *testing.T, open func(issue string) (PodUpdateResponse, error)) (*harness, *[]string, *bytes.Buffer) {
	t.Helper()
	h := newHarness(t)
	asked, logs := &[]string{}, &bytes.Buffer{}
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, DispatchProject: testDispatchProject,
		OperatorToken: testOperatorToken, Controller: h.store, Pool: h.store.Pool(), Record: record.NewStore(),
		Releaser: h.runtime, Trees: h.store, Log: slog.New(slog.NewJSONHandler(logs, nil)),
		RequestPodUpdate: func(_ context.Context, issue string) (PodUpdateResponse, error) {
			*asked = append(*asked, issue)
			return open(issue)
		},
	}).Handler
	return h, asked, logs
}

func askPodUpdate(h *harness, grant, issue string) *httptest.ResponseRecorder {
	h.t.Helper()
	return h.request(http.MethodPost, "/legion/v1/issues/pod-update", PodUpdateRequest{GrantID: grant, Issue: issue}, nil)
}

func TestThePodUpdateNeedsAControllerGrantAnIssueKeyAndAnIssueOfTheDaemonsProject(t *testing.T) {
	t.Parallel()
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

	refused(t, askPodUpdate(h, worker.GrantID, "LEGION-209"), http.StatusForbidden, "CONTROLLER_REQUIRED")
	controller := controllerGrant(t, h).GrantID
	refused(t, askPodUpdate(h, controller, "legion-209"), http.StatusBadRequest, "INVALID_ISSUE")
	refused(t, askPodUpdate(h, controller, "OTHER-209"), http.StatusNotFound, "NO_CLAIM")
	if len(*asked) != 0 {
		t.Fatalf("the daemon was asked to open a round over the pods of %v, want no request of the three to reach it", *asked)
	}

	if recorder := askPodUpdate(h, controller, "LEGION-209"); recorder.Code != http.StatusOK {
		t.Fatalf("the controller's pod update of LEGION-209 = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	if !slices.Equal(*asked, []string{"LEGION-209"}) {
		t.Fatalf("the daemon was asked for %v, want LEGION-209 alone", *asked)
	}
}

func TestThePodUpdateAnswersTheDaemonsRoundOrItsRefusal(t *testing.T) {
	t.Parallel()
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
		"LEGION-217": {&PodUpdateRefused{Refusal: PodUpdateDiskIncompatible, Message: "LEGION-217 keeps its pod and retained disk until the storage settings match"}, http.StatusConflict, "POD_UPDATE_DISK_INCOMPATIBLE", ""},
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
