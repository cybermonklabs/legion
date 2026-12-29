//go:build twobuild

package main

import (
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testcheckout"
)

const (
	beforeUnsubscribeRequestsVariable = "DISPATCH_BEFORE_UNSUBSCRIBE_REQUESTS_BUILD"
	beforeUnsubscribeRequestsPin      = "BEFORE_UNSUBSCRIBE_REQUESTS_COMMIT"
	dispatchBuildPins                 = "packages/envoy/scripts/dispatch-build-pins.txt"
)

func openBeforeUnsubscribeRequestsBuild(t *testing.T) previousBuild {
	t.Helper()
	build := openBuild(t, beforeUnsubscribeRequestsVariable, "--commit <"+beforeUnsubscribeRequestsPin+" of "+dispatchBuildPins+">")
	pins, err := os.ReadFile(filepath.Join(testcheckout.RepositoryRoot(t), dispatchBuildPins))
	if err != nil {
		t.Fatalf("read the pinned builds: %v", err)
	}
	if pin := beforeUnsubscribeRequestsPin + "=" + build.commit; !slices.Contains(strings.Split(string(pins), "\n"), pin) {
		t.Fatalf("%s=%s is a build of commit %s, which is not the %s of %s. Build that commit with packages/envoy/scripts/build-dispatch-build.sh.",
			build.variable, build.dir, build.commit, beforeUnsubscribeRequestsPin, dispatchBuildPins)
	}
	return build
}

type removalBuilds struct {
	older    *dispatchProcess
	conn     *natsgo.Conn
	listener string
	front    *apitest.ListenerFront
	current  apitest.UnsubscribeIssue
}

func TestAnOlderBuildNeitherEndsNorLosesARemovalRequest(t *testing.T) {
	t.Parallel()
	builds := newTwoBuildsOf(t, openBeforeUnsubscribeRequestsBuild(t))
	dispatchSlots.reserve(t, 2)
	listener := listenertest.Start(t, listenertest.Options{NATSURL: builds.nats, MachineID: "removal"})
	listener.WaitForOutput(t, `"msg":"envoy-listener ready (NATS connected)"`)
	rig := &removalBuilds{conn: testnats.Connect(t, builds.nats), listener: listener.URL, front: apitest.NewListenerFront(t, listener.URL)}
	rig.older = builds.startPrevious(t, map[string]string{"ENVOY_URL": rig.front.URL})
	testwait.Until(t, "the older build to publish the outbox", func() (bool, bool) {
		publishes := rig.olderPublishes(t)
		return publishes, publishes
	})
	current := builds.startCurrent(t, map[string]string{"ENVOY_URL": listener.URL})
	rig.current = apitest.UnsubscribeIssue{Dispatch: current.url(""), Database: builds.database, NATS: rig.conn, Login: dispatchTestLogin}
	apitest.NewUnsubscribeProject(t, rig.current, removalBuildsProject)

	t.Run("(9) the older build takes the press", func(t *testing.T) {
		t.Parallel()
		rig.row9(t)
	})
	t.Run("(10) the older build's call to the listener fails", func(t *testing.T) {
		t.Parallel()
		rig.row10(t)
	})
	t.Run("(11) the older build gets a press where only a request names the session", func(t *testing.T) {
		t.Parallel()
		rig.row11(t)
	})
}

const removalBuildsProject = "RMV"

func (rig *removalBuilds) issue(t *testing.T, session, title string) (current, older apitest.UnsubscribeIssue, program *apitest.SessionProgram) {
	t.Helper()
	current = apitest.NewUnsubscribeIssue(t, rig.current, removalBuildsProject, title)
	older = current
	older.Dispatch = rig.older.url("")
	program = &apitest.SessionProgram{Session: session, Listener: rig.listener, Dispatch: current.Dispatch, NATS: rig.conn, HoldsReports: true}
	program.NameItsSession(dispatchTestAgentToken)
	program.Follow(t, current.Topic())
	return current, older, program
}

func (rig *removalBuilds) olderPublishes(t *testing.T) bool {
	t.Helper()
	var health struct {
		Publishes bool `json:"outbox_publisher"`
	}
	getJSON(t, rig.older, "/healthz", &health)
	return health.Publishes
}

func (rig *removalBuilds) requireOlderPublishes(t *testing.T, when string) {
	t.Helper()
	if !rig.olderPublishes(t) {
		t.Fatalf("%s: the older build does not publish the outbox, want it to run and publish", when)
	}
}

func (rig *removalBuilds) row9(t *testing.T) {
	t.Run("and records the removal", func(t *testing.T) {
		issue, older, program := rig.issue(t, "ses_removal_9a", "A press at the older build")
		if answer := older.Press(t, program.Session); answer.Status != http.StatusNoContent {
			t.Fatalf("the older build answered the press %s, want 204", answer)
		}
		stored := issue.Events(t, program.Session)
		if len(stored) != 2 || !stored[0].Pending || stored[1].Reported || stored[1].Names == nil || *stored[1].Names != stored[0].ID {
			t.Fatalf("the older build recorded %+v, want its request and the removal that names it", stored)
		}
		request := stored[1].EventID()
		issue.RequireRequested(t, "after the press at the older build", program.Session, request)
		program.TakesRequest(t, request)
		issue.RequireRequested(t, "before the program's report", program.Session, request)
		program.SendReports(t)
		issue.RequireEnded(t, "after the program's report", program.Session, false, request)
		issue.Touch(t)
		report := issue.Reports(t, program.Session, request)[0].EventID()
		if subjects := issue.Subjects(t, report); len(subjects) != 0 {
			t.Fatalf("the older build published the report %s on %q, want no message of it", report, subjects)
		}
		rig.requireOlderPublishes(t, "after the later event")
	})
	t.Run("and publishes a request of the new build", func(t *testing.T) {
		issue, _, program := rig.issue(t, "ses_removal_9b", "A press at the new build")
		request := issue.Requested(t, program.Session, issue.Press(t, program.Session))
		program.TakesRequest(t, request)
		rig.requireOlderPublishes(t, "after the request reached the session")
		issue.RequireRequested(t, "before the program's report", program.Session, request)
		program.SendReports(t)
		issue.RequireEnded(t, "after the program's report", program.Session, false, request)
	})
}

func (rig *removalBuilds) row10(t *testing.T) {
	issue, older, program := rig.issue(t, "ses_removal_10", "A half-done request")
	rig.front.Refuse(program.Session)
	if answer := older.Press(t, program.Session); answer.Status != http.StatusBadGateway || answer.Code() != "ENVOY_UNSUBSCRIBE_FAILED" {
		t.Fatalf("the older build answered the press %s, want 502 ENVOY_UNSUBSCRIBE_FAILED", answer)
	}
	stored := issue.Events(t, program.Session)
	if len(stored) != 1 || !stored[0].Pending {
		t.Fatalf("the older build recorded %+v, want its request alone", stored)
	}
	request := stored[0].EventID()
	issue.RequireRequested(t, "after the older build's call failed", program.Session, request)
	requests, answered := program.Ask(t)
	if !answered || len(requests) != 1 || requests[0].EventID != request {
		t.Fatalf("the new build's question answered %+v (%t), want the request %s", requests, answered, request)
	}
	program.CarryOut(t, requests...)
	issue.RequireRequested(t, "before the program's report", program.Session, request)
	program.SendReports(t)
	issue.RequireEnded(t, "after the program's report", program.Session, false, request)
}

func (rig *removalBuilds) row11(t *testing.T) {
	issue, older, program := rig.issue(t, "ses_removal_11", "An open request")
	request := issue.Requested(t, program.Session, issue.Press(t, program.Session))
	if program.RecordHolds(t, issue.Topic()) {
		t.Fatal("the listener's record still holds the topic, want only the open request to name the session")
	}
	before := issue.Events(t, program.Session)
	if answer := older.Press(t, program.Session); answer.Status != http.StatusNotFound || answer.Code() != "SUBSCRIBER_NOT_FOUND" {
		t.Fatalf("the older build answered the press %s, want 404 SUBSCRIBER_NOT_FOUND", answer)
	}
	if after := issue.Events(t, program.Session); len(after) != len(before) {
		t.Fatalf("the press at the older build left the events %+v, want %+v as before it", after, before)
	}
	issue.RequireRequested(t, "after the press at the older build", program.Session, request)
}
