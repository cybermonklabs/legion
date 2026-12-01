package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The two lines a status write of set_status, release_children or rerun_child leaves in the
// daemon's log (api's setDispatchStatus): one for a write Dispatch took, one for a write it refused
// or that failed before it answered.
const (
	statusWriteLandedLine    = "api: a route wrote an issue status in Dispatch for its caller"
	statusWriteNotLandedLine = "api: a route did not write an issue status in Dispatch for its caller"
)

// The proof that the daemon itself, and not only its handlers under a unit test, writes an
// issue's status for a caller only on an issue of its own Dispatch project and only at the reading
// the caller decided on, and logs each such write with its caller and, where it did not land, its
// cause. It runs the real Dispatch server with its events on, a real Postgres, a real NATS, and a
// real daemon process-in-process, booted by startDaemonLogging into a JSON log the test reads. A
// second Dispatch project holds the issues of another project. The controller is the operator's
// (`legion controller start`: the operator's bearer buys the capability and a session registers
// with it), the operator mints grants with its own bearer, and the architect is the one the daemon
// launched for the tree's root, registered as its plugin registers. A person's act is a request
// with the trusted identity header. A seam of the daemon's own (overrides.statusWriteRead) holds a
// route's call after its reading and before the call is applied, so a person's move, or the stop of
// the Dispatch process, lands between the two. The routes queue each write (decision 5 of
// dispatch://INFRA-4730), and the outbox writes it at the caller's reading (the daemon's
// callFence), so a person's move that the daemon's copy of Dispatch holds when the call is applied
// refuses the call 409 ISSUE_CHANGED, and one it does not hold yet is Dispatch's refusal of the
// queued write: the rows that hold a call over a move take either, as the Dispatch consumer's
// delivery of the move decides, and hold Dispatch to keeping the move either way.
//
// The rows, in one run over one tree, each reading Dispatch's events of the issue before and after
// where it says the events are unchanged:
//
//  1. set_status of the other project's issue is refused 403 ISSUE_OF_ANOTHER_PROJECT, naming both
//     projects, and Dispatch holds no event of it;
//  2. release_children of a wave of an own backlog child and a child of the other project under the
//     tree is refused 403 ISSUE_OF_ANOTHER_PROJECT, Dispatch holds no event of either, and the
//     daemon's state no record of either;
//  3. set_status of the other project's issue to done is refused the grant's refusal for an unknown
//     grant and CONTROLLER_REQUIRED for an architect's, so each refusal comes before the project's
//     and the status's;
//  4. set_status of an own issue at its current sequence is queued, and its row writes it: Dispatch
//     shows the status, and the daemon's state shows the record took it;
//  5. set_status at the sequence before a person's icebox is refused 409 ISSUE_CHANGED, and Dispatch
//     keeps the icebox;
//  6. set_status with no expectedSequence is refused 400 MISSING_FIELD, and Dispatch holds no event
//     of it;
//  7. release_children of two backlog children over a person's icebox of the second after the
//     release read it: Dispatch keeps the icebox, the first child is written todo where the call
//     was queued, and nothing of the release is written where it was refused;
//  8. rerun_child of a stopped child after a comment on it is queued at the reading after the comment,
//     and its row writes it: Dispatch shows it todo and the record is in its next run;
//  9. rerun_child over a person's icebox after the rerun read the child: Dispatch keeps the icebox;
//  10. rerun_child held while the test stops the Dispatch process is queued, and its row writes it
//     once Dispatch is started again, at the rerun's reading; set_status while Dispatch is stopped
//     is answered 502 DISPATCH_FAILED, its read of the issue failing, and queues nothing;
//  11. the daemon's log holds one line per write that landed (rows 4, 7's first child where it was
//     queued, 8 and 10) naming its caller, and one line per write refused (rows 5, 7's second
//     child and 9) naming its caller and ISSUE_CHANGED, and none for a call refused before its
//     reading.
func TestStatusRoutesAgainstScratchDispatch(t *testing.T) {
	t.Parallel()
	// The NATS server is taken first: testnats.URL empties it of every stream, and Dispatch
	// reconciles ENVOY_NOTIFICATIONS on it on its first connection, which the daemon then consumes
	// from. The Dispatch handle is kept: row 10 stops the process and starts it again.
	natsURL := testnats.URL(t)
	scratch := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL})
	baseURL := scratch.base

	cfg := workflowConfig(t, natsURL)
	// Dispatch takes a project key of at most ten characters; workflowConfig's is longer.
	suffix := randomSuffix(t)[:9]
	cfg.Project = "S" + suffix
	other := "F" + suffix
	cfg.Projects = map[string]config.Project{cfg.Project: {}}
	cfg.PostgresDSN = blockersDatabase(t)
	cfg.AdmissionCap = 16
	// No controller tick runs: the first is an hour after the runtime starts (controllerFirstWake,
	// below) and the next an hour after that, so nothing but the rows' own calls and events moves
	// the issues.
	cfg.ControllerWakeInterval = time.Hour
	// Gating no step, only the architect's own registration opens the tree, and this test registers
	// none: every child it releases or runs again is held at admitted, so the daemon starts no
	// worker on it and writes nothing of its own on it between a row's reading and its write.
	cfg.Gates.Design = config.DesignGateOff.Steps()
	cfg.DispatchURL = baseURL
	if err := os.WriteFile(cfg.DispatchTokenFile, []byte(scratch.token+"\n"), 0o600); err != nil {
		t.Fatalf("write the scratch Dispatch bearer: %v", err)
	}
	for _, project := range []string{cfg.Project, other} {
		dispatchCall(t, baseURL, http.MethodPost, "/api/v1/projects", map[string]string{"key": project, "name": "Status routes " + project}, nil)
	}
	dispatchCall(t, baseURL, http.MethodPut, "/api/v1/projects/"+cfg.Project+"/default-repository",
		map[string]any{"repo": "acme/widgets"}, nil)

	hold := &callHold{}
	rt := fake.NewRuntime()
	// A pods runtime provisions each claim's workspace itself, so the daemon clones nothing: these
	// issues name a repository that exists only in this test's GitHub stand-in.
	rt.InPod = true
	o := fakeRuntime(rt, &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = blockersGitHub(t)
	o.controllerFirstWake = time.Hour
	o.statusWriteRead = hold.statusWriteHook
	logs := &syncBuffer{}
	d := startDaemonLogging(t, cfg, o, slog.New(slog.NewJSONHandler(logs, nil)))

	// The callers. A controller grant of the operator's controller session, the operator's own,
	// and the tree root's architect's are each minted fresh for each call, as their plugins and
	// the operator's CLI mint one per command.
	const controllerSession = "ses_controller"
	controllerCaller := "controller session " + controllerSession
	status, body := d.request(http.MethodPost, "/legion/v1/controller/secret", api.ControllerSecretRequest{PluginContract: api.DaemonAPIVersion()}, true)
	if status != http.StatusOK {
		t.Fatalf("the controller's capability = %d; body %s", status, body)
	}
	var capability api.ControllerSecretResponse
	if err := json.Unmarshal(body, &capability); err != nil {
		t.Fatalf("decode the controller's capability %s: %v", body, err)
	}
	status, body = d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: capability.Secret, SessionID: controllerSession, OmpSessionFile: "/sessions/" + controllerSession + ".jsonl",
		AgentID: controllerSession, PluginContract: api.DaemonAPIVersion(),
	}, false)
	if status != http.StatusOK {
		t.Fatalf("register the controller = %d; body %s", status, body)
	}
	var registration api.ControllerRegisterResponse
	if err := json.Unmarshal(body, &registration); err != nil {
		t.Fatalf("decode the controller's registration %s: %v", body, err)
	}
	mint := func(who string, request any, operator bool) string {
		t.Helper()
		status, body := d.request(http.MethodPost, "/legion/v1/grants", request, operator)
		var minted api.GrantResponse
		if status != http.StatusOK || json.Unmarshal(body, &minted) != nil || minted.GrantID == "" {
			t.Fatalf("the %s's grant = %d; body %s", who, status, body)
		}
		return minted.GrantID
	}
	controllerGrant := func() string {
		t.Helper()
		return mint("controller session", api.GrantRequest{SessionID: controllerSession, Secret: registration.Secret}, false)
	}
	operatorGrant := func() string {
		t.Helper()
		return mint("operator", map[string]any{}, true)
	}

	// The tree: a root Legion runs, whose architect the daemon launches at its admission. Dispatch
	// refuses a new issue whose title shares a word with one already in its project as a possible
	// duplicate, so no two titles of one project here share a word.
	root := createBlockersIssue(t, baseURL, cfg.Project, "Ledger reconciliation overhaul", "", nil)
	setDispatchStatus(t, baseURL, root, "todo")
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatalf("the project token of %s: %v", cfg.Project, err)
	}
	architect, err := claim.NewToken(project, root, claim.RoleArchitect)
	if err != nil {
		t.Fatalf("the architect claim token of %s: %v", root, err)
	}
	testwait.Eventually(t, "the daemon to launch the architect of "+root, func() bool {
		for _, call := range rt.Calls() {
			if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == architect {
				return true
			}
		}
		return false
	})
	architectGrant := architectGrants(t, d, lastLaunch(t, rt, architect), root)
	architectCaller := "architect claim " + string(architect)

	// The children a person files under the root, and the issues of the other project: one of its
	// own and one filed under this project's root.
	waveMember := createBlockersIssue(t, baseURL, cfg.Project, "Audit trail retention", root, nil)
	first := createBlockersIssue(t, baseURL, cfg.Project, "Webhook signature checks", root, nil)
	second := createBlockersIssue(t, baseURL, cfg.Project, "Quota dashboard polish", root, nil)
	for _, key := range []string{waveMember, first, second} {
		setDispatchStatus(t, baseURL, key, "backlog")
	}
	commented := createBlockersIssue(t, baseURL, cfg.Project, "Cache warming script", root, nil)
	iceboxed := createBlockersIssue(t, baseURL, cfg.Project, "Timezone parsing bugfix", root, nil)
	unreached := createBlockersIssue(t, baseURL, cfg.Project, "Search index compaction", root, nil)
	foreign := createUnhandedIssue(t, baseURL, other, "Mobile onboarding copy")
	foreignChild := createDispatchIssue(t, baseURL, "Partner billing sync",
		map[string]any{"project": other, "title": "Partner billing sync", "parent": root}, asPerson)
	// The controller's issue: a root of Legion's that waits on an issue nobody finishes, so the todo
	// row 4 writes puts it in the waiting line, with no slot, no architect and no write of the
	// daemon's own after it.
	blocker := createUnhandedIssue(t, baseURL, cfg.Project, "Vendor certificate rotation")
	setDispatchStatus(t, baseURL, blocker, "in_progress")
	waiting := createBlockersIssue(t, baseURL, cfg.Project, "Nightly invoice export", "", []string{blocker})

	setStatus := func(grant, issue, status string, sequence int64) (int, []byte) {
		t.Helper()
		return d.request(http.MethodPost, "/legion/v1/issues/status",
			api.IssueStatusRequest{GrantID: grant, Issue: issue, Status: status, ExpectedSequence: sequence}, false)
	}
	wantBothProjects := func(what, text, issue string) {
		t.Helper()
		if !strings.Contains(text, issue) || !strings.Contains(text, "Dispatch project "+other) || !strings.Contains(text, "Dispatch project "+cfg.Project) {
			t.Fatalf("%s answered %q, want it to name %s, its project %s and the daemon's project %s", what, text, issue, other, cfg.Project)
		}
	}

	// 1. set_status of the other project's issue, under the controller session's grant.
	foreignRead := scratchIssueOf(t, baseURL, foreign)
	foreignEvents := scratchEventsOf(t, baseURL, foreign)
	status, body = setStatus(controllerGrant(), foreign, "todo", foreignRead.LastSeq)
	wantBothProjects("set_status of "+foreign, refusedAs(t, "set_status of "+foreign, status, body, http.StatusForbidden, "ISSUE_OF_ANOTHER_PROJECT"), foreign)
	requireEventsUnchanged(t, baseURL, foreign, "set_status of "+foreign+" was refused", foreignEvents)
	t.Logf("row 1: set_status of %s answered %d %s", foreign, status, bytes.TrimSpace(body))

	// 2. release_children of a wave naming an own backlog child and a child of the other project.
	memberEvents := scratchEventsOf(t, baseURL, waveMember)
	foreignChildEvents := scratchEventsOf(t, baseURL, foreignChild)
	status, body = d.request(http.MethodPost, "/legion/v1/waves/release",
		api.WaveReleaseRequest{GrantID: architectGrant(), Issues: []string{waveMember, foreignChild}}, false)
	wantBothProjects("release_children of "+waveMember+" and "+foreignChild,
		refusedAs(t, "release_children of "+waveMember+" and "+foreignChild, status, body, http.StatusForbidden, "ISSUE_OF_ANOTHER_PROJECT"), foreignChild)
	requireEventsUnchanged(t, baseURL, waveMember, "release_children naming "+foreignChild+" was refused", memberEvents)
	requireEventsUnchanged(t, baseURL, foreignChild, "release_children naming it was refused", foreignChildEvents)
	state, stateBody := settled(t, d, "answer its own state", func(api.State) bool { return true })
	for _, key := range []string{waveMember, foreignChild} {
		if recorded, ok := state.Issues[key]; ok {
			t.Fatalf("Legion keeps a record of %s at %s after release_children naming %s was refused; want none\nstate %s",
				key, recorded.Phase, foreignChild, stateBody)
		}
	}
	t.Logf("row 2: release_children of %s and %s answered %d %s", waveMember, foreignChild, status, bytes.TrimSpace(body))

	// 3. The grant's refusals come before the project's and the status's: done is no status
	// set_status writes, and the issue is of the other project.
	unknownStatus, unknownBody := setStatus("no-such-grant", foreign, "done", foreignRead.LastSeq)
	refusedAs(t, "set_status of "+foreign+" to done under an unknown grant", unknownStatus, unknownBody, http.StatusForbidden, "GRANT_UNAVAILABLE")
	status, body = setStatus(architectGrant(), foreign, "done", foreignRead.LastSeq)
	refusedAs(t, "set_status of "+foreign+" to done under an architect's grant", status, body, http.StatusForbidden, "CONTROLLER_REQUIRED")
	requireEventsUnchanged(t, baseURL, foreign, "set_status of "+foreign+" to done was refused", foreignEvents)
	t.Logf("row 3: set_status of %s to done answered %d %s under an unknown grant, and %d %s under an architect's",
		foreign, unknownStatus, bytes.TrimSpace(unknownBody), status, bytes.TrimSpace(body))

	// 4. set_status of an own issue at its current sequence is queued, and its row writes it: the
	// daemon's state shows the root waiting, at the status written.
	landedAt := scratchIssueOf(t, baseURL, waiting).LastSeq
	if status, body = setStatus(controllerGrant(), waiting, "todo", landedAt); status != http.StatusOK || !strings.Contains(string(body), `"issue":"`+waiting+`"`) {
		t.Fatalf("set_status of %s to todo at its sequence %d = %d %s, want 200 naming its queued write", waiting, landedAt, status, body)
	}
	awaitDispatchStatus(t, baseURL, waiting, "todo")
	state, _ = settled(t, d, "record "+waiting+" at todo", func(s api.State) bool { return s.Issues[waiting].Status == "todo" })
	settleRows(t, d, waiting)
	t.Logf("row 4: set_status of %s to todo at sequence %d answered %d %s; Dispatch shows it todo, and the record holds it at %s in phase %s",
		waiting, landedAt, status, bytes.TrimSpace(body), state.Issues[waiting].Status, state.Issues[waiting].Phase)

	// 5. A person's icebox lands after the controller's reading, and set_status at that reading is
	// refused: the operator's grant this time. The route's own read brings the icebox into the
	// copy, so the call is refused before anything is queued.
	staleAt := scratchIssueOf(t, baseURL, waiting).LastSeq
	iced := movedByPerson(t, baseURL, waiting, "icebox")
	status, body = setStatus(operatorGrant(), waiting, "backlog", staleAt)
	if text := refusedAs(t, "set_status of "+waiting+" at "+fmt.Sprint(staleAt), status, body, http.StatusConflict, "ISSUE_CHANGED"); !strings.Contains(text, waiting) {
		t.Fatalf("the ISSUE_CHANGED answer says %q, want it to name %s", text, waiting)
	}
	if shown := scratchIssueOf(t, baseURL, waiting); shown.Status != "icebox" || shown.LastSeq != iced.LastSeq {
		t.Fatalf("Dispatch shows %s %s at sequence %d, want the person's icebox at %d kept", waiting, shown.Status, shown.LastSeq, iced.LastSeq)
	}
	t.Logf("row 5: set_status of %s at sequence %d, after a person's icebox at %d, answered %d %s", waiting, staleAt, iced.LastSeq, status, bytes.TrimSpace(body))

	// 6. set_status with no expectedSequence writes nothing.
	waitingEvents := scratchEventsOf(t, baseURL, waiting)
	status, body = d.request(http.MethodPost, "/legion/v1/issues/status",
		map[string]any{"grantId": controllerGrant(), "issue": waiting, "status": "backlog"}, false)
	if text := refusedAs(t, "set_status of "+waiting+" with no expectedSequence", status, body, http.StatusBadRequest, "MISSING_FIELD"); text != "expectedSequence is required" {
		t.Fatalf("the MISSING_FIELD answer says %q, want %q", text, "expectedSequence is required")
	}
	requireEventsUnchanged(t, baseURL, waiting, "set_status with no expectedSequence was refused", waitingEvents)
	t.Logf("row 6: set_status of %s with no expectedSequence answered %d %s", waiting, status, bytes.TrimSpace(body))

	// The stopped children rows 8 to 10 run again: released into the tree, held there by its closed
	// gate, and stopped by a person's backlog, which takes each out of Legion's work by its own
	// status (record.InLegionsWork), so a rerun opens its next run (decision 8).
	reruns := []string{commented, iceboxed, unreached}
	if status, body = d.request(http.MethodPost, "/legion/v1/waves/release", api.WaveReleaseRequest{GrantID: architectGrant(), Issues: reruns}, false); status != http.StatusOK {
		t.Fatalf("release_children of %v = %d; body %s", reruns, status, body)
	}
	for _, key := range reruns {
		awaitDispatchStatus(t, baseURL, key, "todo")
		settleRows(t, d, key)
		setDispatchStatus(t, baseURL, key, "backlog")
	}
	state, _ = settled(t, d, fmt.Sprintf("take %v out of Legion's work once a person stopped them", reruns), func(s api.State) bool {
		for _, key := range reruns {
			if s.Issues[key].Status != "backlog" {
				return false
			}
		}
		return true
	})
	generations := map[string]uint64{}
	for _, key := range reruns {
		generations[key] = state.Issues[key].Generation
	}

	// 7. A release of two backlog children, held between its reading and its call, over which a
	// person moves the second to icebox. Either the copy holds the icebox when the call is applied,
	// and the whole wave is refused, or it does not, and the second child's queued write is refused
	// by Dispatch at the release's reading while the first child's lands.
	firstAt, secondAt := scratchIssueOf(t, baseURL, first).LastSeq, scratchIssueOf(t, baseURL, second).LastSeq
	reached, release := hold.arm(t, statusWriteKey("release_children", second))
	answer := sendHeld(t, d, "/legion/v1/waves/release", api.WaveReleaseRequest{GrantID: architectGrant(), Issues: []string{first, second}})
	testwait.Receive(t, "release_children to hold its call naming "+second, reached)
	iced = movedByPerson(t, baseURL, second, "icebox")
	release()
	got := testwait.Receive(t, "the answer to release_children of "+first+" and "+second, answer)
	firstQueued := got.status == http.StatusOK
	if firstQueued {
		awaitDispatchStatus(t, baseURL, first, "todo")
	} else if text := got.refused(t, "release_children of "+first+" and "+second, http.StatusConflict, "ISSUE_CHANGED"); !strings.Contains(text, second) {
		t.Fatalf("the ISSUE_CHANGED answer says %q, want it to name %s", text, second)
	}
	settleRows(t, d, first)
	settleRows(t, d, second)
	if shown := scratchIssueOf(t, baseURL, second); shown.Status != "icebox" || shown.LastSeq != iced.LastSeq {
		t.Fatalf("Dispatch shows %s %s at sequence %d, want the person's icebox at %d kept", second, shown.Status, shown.LastSeq, iced.LastSeq)
	}
	if shown := scratchIssueOf(t, baseURL, first); firstQueued != (shown.Status == "todo") {
		t.Fatalf("Dispatch shows %s %s at sequence %d (from %d) after a release answered %d, want todo exactly where the release was queued",
			first, shown.Status, shown.LastSeq, firstAt, got.status)
	}
	t.Logf("row 7: release_children of %s and %s, over a person's icebox of %s, answered %d %s", first, second, second, got.status, bytes.TrimSpace(got.body))

	// 8. A comment on a stopped child moves its sequence and no status; the rerun reads it in the
	// request and is queued at that reading, which its row writes at.
	dispatchCall(t, baseURL, http.MethodPost, "/api/v1/issues/"+commented+"/comments", map[string]any{"body": "A note on the warmed paths."}, nil)
	commentedAt := scratchIssueOf(t, baseURL, commented).LastSeq
	if status, body = d.request(http.MethodPost, "/legion/v1/children/rerun", api.RerunChildRequest{GrantID: architectGrant(), Issue: commented}, false); status != http.StatusOK {
		t.Fatalf("rerun_child of %s after a comment = %d %s, want 200", commented, status, body)
	}
	awaitDispatchStatus(t, baseURL, commented, "todo")
	state, stateBody = settled(t, d, "answer its own state", func(api.State) bool { return true })
	if run := state.Issues[commented].Generation; run != generations[commented]+1 {
		t.Fatalf("the record of %s is in run %d once rerun_child answered, want its next run, %d\nstate %s", commented, run, generations[commented]+1, stateBody)
	}
	settleRows(t, d, commented)
	t.Logf("row 8: rerun_child of %s after a comment at sequence %d answered %d %s; Dispatch shows it todo, and the record is in run %d",
		commented, commentedAt, status, bytes.TrimSpace(body), state.Issues[commented].Generation)

	// 9. A rerun held between its reading and its call, over which a person moves the child to
	// icebox: refused in the request where the copy holds the icebox, and by Dispatch at the rerun's
	// reading where it does not; Dispatch keeps the icebox either way.
	reached, release = hold.arm(t, statusWriteKey("rerun_child", iceboxed))
	answer = sendHeld(t, d, "/legion/v1/children/rerun", api.RerunChildRequest{GrantID: architectGrant(), Issue: iceboxed})
	testwait.Receive(t, "rerun_child to hold its call naming "+iceboxed, reached)
	iceboxedAt := scratchIssueOf(t, baseURL, iceboxed).LastSeq
	iced = movedByPerson(t, baseURL, iceboxed, "icebox")
	release()
	got = testwait.Receive(t, "the answer to rerun_child of "+iceboxed, answer)
	rerunQueued := got.status == http.StatusOK
	if got.status != http.StatusOK {
		if text := got.refused(t, "rerun_child of "+iceboxed, http.StatusConflict, "ISSUE_CHANGED"); !strings.Contains(text, iceboxed) {
			t.Fatalf("the ISSUE_CHANGED answer says %q, want it to name %s", text, iceboxed)
		}
	}
	settleRows(t, d, iceboxed)
	if shown := scratchIssueOf(t, baseURL, iceboxed); shown.Status != "icebox" || shown.LastSeq != iced.LastSeq {
		t.Fatalf("Dispatch shows %s %s at sequence %d, want the person's icebox at %d kept", iceboxed, shown.Status, shown.LastSeq, iced.LastSeq)
	}
	t.Logf("row 9: rerun_child of %s read at sequence %d, over a person's icebox at %d, answered %d %s", iceboxed, iceboxedAt, iced.LastSeq, got.status, bytes.TrimSpace(got.body))

	// 10. A rerun held between its reading and its call while the test stops the Dispatch process:
	// the call reads nothing more of Dispatch, so it is applied and queued, and its row's write
	// fails until Dispatch is started again, and then lands at the rerun's reading. set_status while
	// Dispatch is stopped fails its own read of the issue, and queues nothing.
	reached, release = hold.arm(t, statusWriteKey("rerun_child", unreached))
	answer = sendHeld(t, d, "/legion/v1/children/rerun", api.RerunChildRequest{GrantID: architectGrant(), Issue: unreached})
	testwait.Receive(t, "rerun_child to hold its call naming "+unreached, reached)
	unreachedAt := scratchIssueOf(t, baseURL, unreached).LastSeq
	downAt := scratchIssueOf(t, baseURL, waiting).LastSeq
	scratch.stop()
	release()
	got = testwait.Receive(t, "the answer to rerun_child of "+unreached, answer)
	if got.status != http.StatusOK {
		t.Fatalf("rerun_child of %s with Dispatch stopped after its reading = %d %s, want 200", unreached, got.status, got.body)
	}
	status, body = setStatus(controllerGrant(), waiting, "backlog", downAt)
	refusedAs(t, "set_status of "+waiting+" with Dispatch stopped", status, body, http.StatusBadGateway, "DISPATCH_FAILED")
	t.Logf("row 10: rerun_child of %s with Dispatch stopped answered %d %s, and set_status of %s %d %s", unreached, got.status,
		bytes.TrimSpace(got.body), waiting, status, bytes.TrimSpace(body))
	scratch.start()
	awaitDispatchStatus(t, baseURL, unreached, "todo")
	settleRows(t, d, unreached)
	if shown := scratchIssueOf(t, baseURL, waiting); shown.Status != "icebox" || shown.LastSeq != downAt {
		t.Fatalf("Dispatch, started again, shows %s %s at sequence %d, want it icebox at %d with no write since", waiting, shown.Status, shown.LastSeq, downAt)
	}
	t.Logf("row 10: Dispatch, started again at %s, shows %s todo, its queued rerun written, and %s icebox at %d", baseURL, unreached, waiting, downAt)

	// 11. One line per status write, with its caller, and its code where it did not land.
	landed := statusWriteLines(t, logs.String(), statusWriteLandedLine)
	notLanded := statusWriteLines(t, logs.String(), statusWriteNotLandedLine)
	t.Logf("row 11: the daemon's lines %q:\n%s", statusWriteLandedLine, describeStatusWriteLines(landed))
	t.Logf("row 11: the daemon's lines %q:\n%s", statusWriteNotLandedLine, describeStatusWriteLines(notLanded))
	wantLanded := []statusWriteLine{
		{"set_status", waiting, "todo", controllerCaller, landedAt},
		{"rerun_child", commented, "todo", architectCaller, commentedAt},
		{"rerun_child", unreached, "todo", architectCaller, unreachedAt},
	}
	if firstQueued {
		wantLanded = append(wantLanded, statusWriteLine{"release_children", first, "todo", architectCaller, firstAt})
	}
	for _, want := range wantLanded {
		if lines := landed[want]; len(lines) != 1 {
			t.Errorf("the log holds %d lines %q naming %+v, want one", len(lines), statusWriteLandedLine, want)
		}
	}
	// A call refused in the request leaves one line of its write. A call that was queued leaves at
	// most one: the person's move out of Legion's work drops every status row queued of the issue
	// (dropStatusWrites), so a row the move dropped before it ran writes nothing and leaves no line,
	// and one that ran first meets Dispatch's refusal at the caller's reading.
	for _, want := range []struct {
		line   statusWriteLine
		queued bool
	}{
		{line: statusWriteLine{"set_status", waiting, "backlog", "operator", staleAt}},
		{line: statusWriteLine{"release_children", second, "todo", architectCaller, secondAt}, queued: firstQueued},
		{line: statusWriteLine{"rerun_child", iceboxed, "todo", architectCaller, iceboxedAt}, queued: rerunQueued},
	} {
		lines := notLanded[want.line]
		if len(landed[want.line]) != 0 || len(lines) > 1 || !want.queued && len(lines) != 1 {
			t.Errorf("the log holds %d lines %q and %d lines %q naming %+v (queued %t), want none of the second and one of the first, or at most one where the call was queued",
				len(lines), statusWriteNotLandedLine, len(landed[want.line]), statusWriteLandedLine, want.line, want.queued)
			continue
		}
		for _, line := range lines {
			if code := line["code"]; code != "ISSUE_CHANGED" {
				t.Errorf("the line of the write %+v that did not land names code %v, want ISSUE_CHANGED", want.line, code)
			}
		}
	}
	// Rows 1, 2, 3 and 6 were refused before any reading, so no line names their issues.
	named := map[string]int{}
	for _, lines := range []map[statusWriteLine][]map[string]any{landed, notLanded} {
		for line, each := range lines {
			named[line.issue] += len(each)
		}
	}
	for _, issue := range []string{foreign, foreignChild, waveMember} {
		if named[issue] != 0 {
			t.Errorf("the log holds %d status-write lines naming %s, want none", named[issue], issue)
		}
	}
}

// settleRows waits until the daemon's outbox holds no Dispatch status row of key: every status
// write queued of it has ended, written or refused.
func settleRows(t *testing.T, d *daemon, key string) {
	t.Helper()
	pool, err := pgxpool.New(t.Context(), d.cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the daemon's database: %v", err)
	}
	defer pool.Close()
	testwait.Eventually(t, "the outbox to end its status rows of "+key, func() bool {
		var rows int
		if err := pool.QueryRow(t.Context(), `select count(*) from outbox where issue = $1 and kind = 'dispatch_status'`, key).Scan(&rows); err != nil {
			t.Fatalf("count the status rows of %s: %v", key, err)
		}
		return rows == 0
	})
}

// refusedAs requires the daemon's answer status and body to be its refusal of what with wantStatus
// and wantCode, and answers the refusal's text.
func refusedAs(t *testing.T, what string, status int, body []byte, wantStatus int, wantCode string) string {
	t.Helper()
	var failure api.Failure
	if err := json.Unmarshal(body, &failure); err != nil || status != wantStatus || failure.Code != wantCode {
		t.Fatalf("%s = %d %s, want %d %s", what, status, body, wantStatus, wantCode)
	}
	return failure.Error
}

// requireEventsUnchanged holds key's Dispatch event log to before, the log read before a call that
// must write nothing of key.
func requireEventsUnchanged(t *testing.T, baseURL, key, after string, before []scratchEvent) {
	t.Helper()
	now := scratchEventsOf(t, baseURL, key)
	if len(now) != len(before) {
		t.Fatalf("Dispatch holds %d events of %s after %s, want the %d it held before: %+v", len(now), key, after, len(before), now)
	}
	for i := range now {
		if now[i].ID != before[i].ID || now[i].Seq != before[i].Seq || now[i].Type != before[i].Type {
			t.Fatalf("Dispatch's events of %s after %s are %+v, want %+v, those it held before", key, after, now, before)
		}
	}
}

// statusWriteLine is what one status-write line of the daemon's log names (api's
// setDispatchStatus): the route, the issue, the status written, the caller and the sequence the
// write was fenced on.
type statusWriteLine struct {
	route, issue, status, caller string
	sequence                     int64
}

// statusWriteLines is every line of the daemon's JSON log whose message is msg, by what it names,
// each line whole, its code and error among the rest.
func statusWriteLines(t *testing.T, logs, msg string) map[statusWriteLine][]map[string]any {
	t.Helper()
	lines := map[statusWriteLine][]map[string]any{}
	for _, entry := range loggedLines(t, logs, msg) {
		if entry["msg"] != msg {
			continue
		}
		sequence, _ := entry["sequence"].(float64)
		line := statusWriteLine{route: fmt.Sprint(entry["route"]), issue: fmt.Sprint(entry["issue"]), status: fmt.Sprint(entry["status"]),
			caller: fmt.Sprint(entry["caller"]), sequence: int64(sequence)}
		lines[line] = append(lines[line], entry)
	}
	return lines
}

// describeStatusWriteLines is lines one per row of text, in order: what each names, and the code
// and error of a line that carries them.
func describeStatusWriteLines(lines map[statusWriteLine][]map[string]any) string {
	var rows []string
	for line, entries := range lines {
		for _, entry := range entries {
			row := fmt.Sprintf("route=%s issue=%s status=%s caller=%q sequence=%d", line.route, line.issue, line.status, line.caller, line.sequence)
			if code, coded := entry["code"]; coded {
				row += fmt.Sprintf(" code=%v error=%q", code, fmt.Sprint(entry["error"]))
			}
			rows = append(rows, row)
		}
	}
	slices.Sort(rows)
	return strings.Join(rows, "\n")
}
