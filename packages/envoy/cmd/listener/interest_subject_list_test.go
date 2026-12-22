package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/agenttoken"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// The list keeps one row per session and its last heartbeat, but only topics that deliver on
// the requested subject. A project-wide subscription matches only the project form of the
// subject. The subject never bypasses the list's refusals.
func TestTheInterestListAnswersTheRowsThatFollowASubject(t *testing.T) {
	t.Parallel()
	const (
		route          = "/v1/interests/"
		legacy         = "notifications.dispatch.issue.TEST-1"
		project        = "notifications.dispatch.issue.TEST.TEST-1"
		liveSession    = "ses_z_live"
		stoppedSession = "ses_a_stopped"
		otherSession   = "ses_other"
	)
	pathFor := func(subject string) string { return route + "?subject=" + url.QueryEscape(subject) }
	held, release := newRelease(t)
	rig := newListRig(t, listRigOptions{release: map[string]<-chan struct{}{"interest": held}})
	defer release()
	assertListRefilling(t, rig.get(route))
	assertListRefilling(t, rig.get(pathFor(legacy+".marker")))

	// The edge refuses before it checks whether the copy can be served.
	for _, path := range []string{route, pathFor(legacy + ".marker")} {
		response := httptest.NewRecorder()
		context := withEdgeHold(t.Context(), agenttoken.Caller{TokenID: "test-token", Projects: []string{"TEST"}}, logging.New("test"))
		request := httptest.NewRequestWithContext(context, http.MethodGet, path, nil)
		rig.handler.ServeHTTP(response, request)
		requireEdgeRefusal(t, response, http.StatusForbidden, "session_not_in_project", "GET "+path)
	}

	release()
	rig.awaitServed(t, "both copies to finish reading")
	if err := rig.sessions.Put(liveSession, session.SessionEntry{MachineID: "another-machine", SelfSubscribed: true}); err != nil {
		t.Fatalf("register live session: %v", err)
	}
	kv := rawInterestBucket(t, rig.client)
	now := time.Now().UnixMilli()
	for _, row := range []listenerwire.Interest{
		{SessionID: liveSession, MachineID: "another-machine", Topics: []string{project + ".>", "notifications.dispatch.issue.TEST.>"}, UpdatedAt: now},
		{SessionID: otherSession, MachineID: "test-machine", Topics: []string{"notifications.dispatch.issue.OTHER.OTHER-1.>"}, UpdatedAt: now},
		{SessionID: stoppedSession, Stopped: true, Topics: []string{legacy + ".>", "notifications.team.other.>"}, UpdatedAt: now},
	} {
		raw, err := json.Marshal(row)
		if err != nil {
			t.Fatalf("encode %s: %v", row.SessionID, err)
		}
		if _, err := kv.Put(row.SessionID, raw); err != nil {
			t.Fatalf("store %s: %v", row.SessionID, err)
		}
	}
	testwait.Eventually(t, "the watcher to reach the last interest write", func() bool {
		row, ok := rig.registry.Cached(stoppedSession)
		return ok && row.Stopped
	})

	read := func(path string) []listenerwire.InterestRow {
		t.Helper()
		response := rig.get(path)
		defer response.Body.Close()
		if response.StatusCode != http.StatusOK {
			t.Fatalf("GET %s: status = %d, want 200", path, response.StatusCode)
		}
		var rows []listenerwire.InterestRow
		if err := json.NewDecoder(response.Body).Decode(&rows); err != nil {
			t.Fatalf("decode GET %s: %v", path, err)
		}
		return rows
	}
	all := read(route)
	if len(all) != 3 || all[0].SessionID != stoppedSession || all[1].SessionID != otherSession || all[2].SessionID != liveSession || all[2].LastSeen == 0 {
		t.Fatalf("whole list = %+v, want the three fixture rows with the live session's last heartbeat", all)
	}
	stopped := all[0]
	stopped.Topics = []string{legacy + ".>"}
	live := all[2]
	live.Topics = []string{project + ".>"}
	legacySubject := legacy + ".marker"
	if got, want := read(pathFor(legacySubject)), []listenerwire.InterestRow{stopped, live}; !reflect.DeepEqual(got, want) {
		t.Errorf("list for %s = %+v, want only the issue's matching topics %+v", legacySubject, got, want)
	}
	live.Topics = []string{project + ".>", "notifications.dispatch.issue.TEST.>"}
	projectSubject := project + ".marker"
	if got, want := read(pathFor(projectSubject)), []listenerwire.InterestRow{stopped, live}; !reflect.DeepEqual(got, want) {
		t.Errorf("list for %s = %+v, want matching issue and project topics %+v", projectSubject, got, want)
	}
	otherIssue := "notifications.dispatch.issue.TEST-2.marker"
	if got := read(pathFor(otherIssue)); !reflect.DeepEqual(got, []listenerwire.InterestRow{}) {
		t.Errorf("list for %s = %+v, want no matching row", otherIssue, got)
	}
	otherProjectIssue := "notifications.dispatch.issue.TEST.TEST-2.marker"
	live.Topics = []string{"notifications.dispatch.issue.TEST.>"}
	if got, want := read(pathFor(otherProjectIssue)), []listenerwire.InterestRow{live}; !reflect.DeepEqual(got, want) {
		t.Errorf("list for %s = %+v, want only the project-wide topic %+v", otherProjectIssue, got, want)
	}
}
