package daemon

import (
	"encoding/json"
	"net/http"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestTheControllerOnlyHearsFeedChangesFromDispatch(t *testing.T) {
	t.Parallel()
	_, natsURL := testnats.StartInProcess(t)
	var board *scratchDispatch
	r := newIdleRigWith(t, idleRigOptions{
		natsURL:        natsURL,
		Clock:          supervise.RealClock{},
		dispatchBeside: true,
		BeforeBoot: func(r *idleWakeRig) {
			board = startScratchDispatchOn(t, scratchDispatchOptions{
				natsURL: r.natsURL,
				env:     []string{"ENVOY_URL=" + r.listener.url},
			})
			idleRigEventually(t, "the rig's listener to hold the list of private projects that Dispatch's writer put (envoy_private_projects_unknown 0)", func() bool {
				return r.listener.privateProjectsUnknown() == "0"
			})
			r.cfg.DispatchURL = board.base
			if err := os.WriteFile(r.cfg.DispatchTokenFile, []byte(board.token+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			dispatchCall(t, board.base, http.MethodPost, "/api/v2/projects", map[string]string{
				"key": r.cfg.Project, "name": "Controller feed project",
			}, nil)
		},
	})
	controller := r.startController("ses-feed-controller", true)
	controller.registerWithDaemon()
	controller.holdRole()

	var publication struct{ Revision *int64 }
	testwait.Eventually(t, "the daemon to publish its controller to Dispatch", func() bool {
		dispatchCallAs(t, board.base, http.MethodGet, "/api/v2/projects/"+r.cfg.Project+"/controller", nil, &publication, asPerson)
		return publication.Revision != nil && *publication.Revision > 0
	})
	issue := createBlockersIssue(t, board.base, r.cfg.Project, "Inspect the release manifest", "", nil)
	awaitFeed := func(want int) {
		t.Helper()
		if !testwait.Holds(5*time.Second, testwait.Poll, func() bool { return len(receivedControllerFeeds(controller)) >= want }) {
			t.Fatalf("the controller received %s, want %d Dispatch feeds", controller.summaries(), want)
		}
	}
	awaitFeed(1)
	for _, tc := range []struct {
		name  string
		patch map[string]string
	}{
		{name: "rename", patch: map[string]string{"title": "Inspect the installer manifest"}},
		{name: "start", patch: map[string]string{"status": "in_progress"}},
		{name: "park", patch: map[string]string{"status": "backlog"}},
	} {
		dispatchCall(t, board.base, http.MethodPatch, "/api/v1/issues/"+issue, tc.patch, nil)
		events := scratchEventsOf(t, board.base, issue)
		if len(events) == 0 || events[len(events)-1].Type != "issue.updated" {
			t.Fatalf("%s recorded no issue.updated: %+v", tc.name, events)
		}
		basisDispatchEventHandled(t, r.natsURL, r.cfg.Project, issue, events[len(events)-1])
	}
	if status, body := r.api.request(http.MethodPost, "/legion/v1/operator/project/pause",
		api.OperatorPauseRequest{Reason: "Checking the deployment"}, true); status != http.StatusOK {
		t.Fatalf("pause the project = %d %s, want 200", status, body)
	}
	if status, body := r.api.request(http.MethodPost, "/legion/v1/operator/project/resume", nil, true); status != http.StatusOK {
		t.Fatalf("resume the project = %d %s, want 200", status, body)
	}
	dispatchCall(t, board.base, http.MethodPatch, "/api/v1/issues/"+issue, map[string]int{"priority": 1}, nil)
	setDispatchStatus(t, board.base, issue, "done")
	awaitFeed(3)

	feeds := receivedControllerFeeds(controller)
	if len(feeds) != 3 {
		t.Fatalf("the controller received %d Dispatch feeds, want only the creation, changed priority and close: %+v", len(feeds), feeds)
	}
	for i, want := range []string{"issue.created", "issue.updated", "issue.closed"} {
		feed := feeds[i]
		if feed.Project != r.cfg.Project || feed.Write.EventType != want || feed.Write.EventID == 0 ||
			!slices.ContainsFunc(feed.Changes, func(change controllerFeedChange) bool { return change.Issue == issue }) {
			t.Errorf("feed %d = %+v, want a %s write for %s in %s", i, feed, want, issue, r.cfg.Project)
		}
	}
	if n := outboxRowsOfKindAnywhere(t, r.pool, record.OutboxKindControllerNotice); n != 0 {
		t.Errorf("the daemon left %d pending controller notices", n)
	}
	var published int
	if err := r.pool.QueryRow(t.Context(), `select count(*) from published_controller_notices`).Scan(&published); err != nil {
		t.Fatal(err)
	}
	if published != 0 {
		t.Errorf("the daemon published %d extra notifications for %s: %s", published, issue, controller.summaries())
	}
}

type controllerFeedChange struct{ Issue string }

type receivedControllerFeed struct {
	Project string
	Write   struct {
		EventType string `json:"event_type"`
		EventID   int64  `json:"event_id"`
	}
	Changes []controllerFeedChange
}

func receivedControllerFeeds(controller *idleRigController) []receivedControllerFeed {
	controller.mu.Lock()
	defer controller.mu.Unlock()
	var feeds []receivedControllerFeed
	for _, frame := range controller.frames {
		var event struct {
			Type    string
			Payload receivedControllerFeed
		}
		if json.Unmarshal([]byte(frame.Payload), &event) == nil && event.Type == "controller.feed" {
			feeds = append(feeds, event.Payload)
		}
	}
	return feeds
}
