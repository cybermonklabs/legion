package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
)

type podDeletes struct {
	pod   string
	err   error
	ended []string
	// stopped is what the daemon had stopped starting when the pod ended.
	stopped []string
}

func podDeleteHarness(t *testing.T, edit ...func(*Options)) (*harness, *podDeletes) {
	t.Helper()
	deletes := &podDeletes{pod: "legion-legion-209"}
	var h *harness
	h, _ = stoppedPodsHarness(t, append([]func(*Options){func(opts *Options) {
		opts.DeleteIssuePod = func(_ context.Context, issue, end string) (string, error) {
			deletes.ended = append(deletes.ended, issue+": "+end)
			deletes.stopped = podsStopped(t, h)
			return deletes.pod, deletes.err
		}
	}}, edit...)...)
	return h, deletes
}

func askPodDelete(h *harness, req PodDeleteRequest) *httptest.ResponseRecorder {
	h.t.Helper()
	return h.request(http.MethodPost, issuePodDeletePath, req, nil)
}

func TestTheControllerDeletesAPodAndTheDaemonStartsItAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, issue, pod string
		want             PodDeleteResponse
	}{
		{"the pod of an issue that was stopped", "LEGION-209", "legion-legion-209", PodDeleteResponse{Pod: "legion-legion-209", TriesGoOn: true}},
		{"the pod of an issue that was not", "LEGION-211", "legion-legion-211", PodDeleteResponse{Pod: "legion-legion-211"}},
		{"no pod, and only the stop ends", "LEGION-209", "", PodDeleteResponse{TriesGoOn: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, deletes := podDeleteHarness(t)
			deletes.pod = tc.pod

			recorder := askPodDelete(h, PodDeleteRequest{GrantID: controllerGrant(t, h).GrantID, Issue: tc.issue, Reason: "its node is gone"})

			if recorder.Code != http.StatusOK {
				t.Fatalf("the delete = %d, want 200; body %s", recorder.Code, recorder.Body)
			}
			var got PodDeleteResponse
			decodeInto(t, recorder, &got)
			if got != tc.want {
				t.Errorf("the answer is %+v, want %+v", got, tc.want)
			}
			if want := []string{tc.issue + ": the project's controller deleted the pod: its node is gone"}; !slices.Equal(deletes.ended, want) {
				t.Errorf("the runtime ended %q, want %q", deletes.ended, want)
			}
			if !slices.Contains(deletes.stopped, "LEGION-209") {
				t.Error("the stop of the issue ended before its pod did, so a start could find the old pod")
			}
			if stopped := podsStopped(t, h); slices.Contains(stopped, tc.issue) || !slices.Contains(stopped, "LEGION-210") {
				t.Errorf("%v stay stopped, want LEGION-210 and not %s", stopped, tc.issue)
			}
		})
	}
}

func TestTheControllerDeletesAPodOnlyWhenItMayAndThereIsOne(t *testing.T) {
	t.Parallel()
	h, deletes := podDeleteHarness(t)
	token, _ := h.launchIn("LEGION-208", "LEGION-212", claim.RoleImplementer)
	registered := h.registered(h.bootToken(token), "ses_implementer")
	var worker GrantResponse
	decodeInto(t, h.request(http.MethodPost, "/legion/v1/grants", GrantRequest{
		SessionID: "ses_implementer", Secret: registered.Secret, Tree: "LEGION-208", Issue: "LEGION-212",
	}, nil), &worker)
	controller := controllerGrant(t, h).GrantID
	ask := func(grant, issue, reason string) *httptest.ResponseRecorder {
		return askPodDelete(h, PodDeleteRequest{GrantID: grant, Issue: issue, Reason: reason})
	}

	refused(t, ask(worker.GrantID, "LEGION-209", "its node is gone"), http.StatusForbidden, "CONTROLLER_REQUIRED")
	refused(t, ask(controller, "legion-209", "its node is gone"), http.StatusBadRequest, "INVALID_ISSUE")
	refused(t, ask(controller, "OTHER-7", "its node is gone"), http.StatusNotFound, "NO_POD")
	if recorder := ask(controller, "LEGION-209", ""); recorder.Code != http.StatusBadRequest {
		t.Errorf("a delete without a reason = %d, want 400; body %s", recorder.Code, recorder.Body)
	}
	if len(deletes.ended) != 0 {
		t.Fatalf("the refused deletes ended %q, want no pod", deletes.ended)
	}

	deletes.pod, deletes.err = "", runtime.ErrTurnBusy
	refused(t, ask(controller, "LEGION-209", "its node is gone"), http.StatusConflict, "POD_CHANGING")
	deletes.err = errors.New("the API server is away")
	refused(t, ask(controller, "LEGION-209", "its node is gone"), http.StatusInternalServerError, "POD_DELETE_FAILED")
	deletes.err = nil
	refused(t, ask(controller, "LEGION-211", "its node is gone"), http.StatusNotFound, "NO_POD")
	if stopped := podsStopped(t, h); len(stopped) != 3 {
		t.Errorf("after the refused deletes only %v are stopped, want all three", stopped)
	}
}

func TestADeleteOfAPodIsRefusedWithoutPodsAndDuringAProjectsRelease(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		edit   func(*Options)
		status int
		code   string
	}{
		"a daemon without pods": {func(opts *Options) { opts.DeleteIssuePod = nil }, http.StatusNotFound, "NO_POD"},
		"a project's release":   {func(opts *Options) { opts.ProjectReleaseHolds = func() bool { return true } }, http.StatusConflict, projectReleased},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h, deletes := podDeleteHarness(t, tc.edit)
			refused(t, askPodDelete(h, PodDeleteRequest{GrantID: controllerGrant(t, h).GrantID, Issue: "LEGION-209", Reason: "its node is gone"}), tc.status, tc.code)
			if stopped := podsStopped(t, h); len(deletes.ended) != 0 || !slices.Contains(stopped, "LEGION-209") {
				t.Errorf("the refused delete ended %q and %v stay stopped, want no end and LEGION-209 still stopped", deletes.ended, stopped)
			}
		})
	}
}
