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

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	statusWriteLandedLine    = "api: a route wrote an issue status in Dispatch for its caller"
	statusWriteNotLandedLine = "api: a route did not write an issue status in Dispatch for its caller"
	statusWriteUnsettledLine = "api: a route cannot tell whether an issue status it asked Dispatch to write for its caller was written"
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
// route's write after its reading, so a person's move, or the stop of the Dispatch process, lands
// between the two.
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
//  4. set_status of an own issue at its current sequence lands: Dispatch shows the status, and the
//     daemon's state shows the record took it in the request;
//  5. set_status at the sequence before a person's icebox is refused 409 ISSUE_CHANGED, and Dispatch
//     keeps the icebox;
//  6. set_status with no expectedSequence is refused 400 MISSING_FIELD, and Dispatch holds no event
//     of it;
//  7. release_children of two backlog children over a person's icebox of the second after the
//     release read it is refused 409 ISSUE_CHANGED naming the second: Dispatch shows the first todo
//     and the second icebox;
//  8. rerun_child of a done child after a person's backlog of it, which confirms that the closed
//     child's work never merged, and a comment on it lands: Dispatch shows it todo and the record is
//     in its next run;
//  9. rerun_child over a person's icebox after the rerun read the child is refused 409
//     ISSUE_CHANGED, and Dispatch keeps the icebox;
//  10. rerun_child whose write meets a stopped Dispatch is answered 502 DISPATCH_FAILED as a write
//     that may have landed, naming the failure at the stopped Dispatch's address: the refused
//     connection, or the connection its own read left pooled, closed under it. set_status while
//     Dispatch is stopped is answered 502 DISPATCH_FAILED naming its read before the write and
//     the refused connection, and sends no write. Dispatch, started again, holds no write of
//     either issue;
//  11. the daemon's log holds one line per write that landed (rows 4, 7's first child and 8) naming
//     its caller, one line per write that never lands (rows 5, 7's second child, 9 and 10's
//     set_status) and one per write whose answer settled nothing (10's rerun), each naming its
//     caller and its code or error, and none for a call refused before its write.
func TestStatusRoutesAgainstScratchDispatch(t *testing.T) {
	t.Parallel()
	natsURL := testnats.URL(t)
	scratch := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL})
	baseURL := scratch.base

	cfg := workflowConfig(t, natsURL)
	suffix := randomSuffix(t)[:9]
	cfg.Project = "S" + suffix
	other := "F" + suffix
	cfg.Projects = map[string]config.Project{cfg.Project: {}}
	cfg.PostgresDSN = blockersDatabase(t)
	cfg.AdmissionCap = 16
	cfg.ControllerWakeInterval = time.Hour
	cfg.Gates.Design = config.DesignGateOff.Steps()
	cfg.DispatchURL = baseURL
	if err := os.WriteFile(cfg.DispatchTokenFile, []byte(scratch.token+"\n"), 0o600); err != nil {
		t.Fatalf("write the scratch Dispatch bearer: %v", err)
	}
	for _, project := range []string{cfg.Project, other} {
		dispatchCall(t, baseURL, http.MethodPost, "/api/v1/projects", map[string]string{"key": project, "name": "Status routes " + project}, nil)
	}

	hold := &callHold{}
	rt := fake.NewRuntime()
	rt.InPod = true
	o := fakeRuntime(rt, &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = blockersGitHub(t)
	o.controllerFirstWake = time.Hour
	o.statusWriteRead = hold.statusWriteHook
	logs := &syncBuffer{}
	d := startDaemonLogging(t, cfg, o, slog.New(slog.NewJSONHandler(logs, nil)))
	if !testwait.Holds(testwait.Bounded(t, 30*time.Second, 10*time.Second), 20*time.Millisecond, func() bool {
		status, _ := d.request(http.MethodGet, "/readyz", nil, false)
		return status == http.StatusOK
	}) {
		status, body := d.request(http.MethodGet, "/readyz", nil, false)
		t.Fatalf("GET /readyz = %d %s; want 200 for a project with no default repository", status, body)
	}
	emptyState, _ := settled(t, d, "answer state before the project has a repository", func(api.State) bool { return true })
	if len(emptyState.Repositories.Live) != 0 {
		t.Fatalf("the state's repositories.live = %+v; want none before the project has a repository", emptyState.Repositories.Live)
	}
	dispatchCall(t, baseURL, http.MethodPut, "/api/v1/projects/"+cfg.Project+"/default-repository",
		map[string]any{"repo": "acme/widgets"}, nil)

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

	foreignRead := scratchIssueOf(t, baseURL, foreign)
	foreignEvents := scratchEventsOf(t, baseURL, foreign)
	status, body = setStatus(controllerGrant(), foreign, "todo", foreignRead.LastSeq)
	wantBothProjects("set_status of "+foreign, refusedAs(t, "set_status of "+foreign, status, body, http.StatusForbidden, "ISSUE_OF_ANOTHER_PROJECT"), foreign)
	requireEventsUnchanged(t, baseURL, foreign, "set_status of "+foreign+" was refused", foreignEvents)
	t.Logf("row 1: set_status of %s answered %d %s", foreign, status, bytes.TrimSpace(body))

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

	unknownStatus, unknownBody := setStatus("no-such-grant", foreign, "done", foreignRead.LastSeq)
	refusedAs(t, "set_status of "+foreign+" to done under an unknown grant", unknownStatus, unknownBody, http.StatusForbidden, "GRANT_UNAVAILABLE")
	status, body = setStatus(architectGrant(), foreign, "done", foreignRead.LastSeq)
	refusedAs(t, "set_status of "+foreign+" to done under an architect's grant", status, body, http.StatusForbidden, "CONTROLLER_REQUIRED")
	requireEventsUnchanged(t, baseURL, foreign, "set_status of "+foreign+" to done was refused", foreignEvents)
	t.Logf("row 3: set_status of %s to done answered %d %s under an unknown grant, and %d %s under an architect's",
		foreign, unknownStatus, bytes.TrimSpace(unknownBody), status, bytes.TrimSpace(body))

	landedAt := scratchIssueOf(t, baseURL, waiting).LastSeq
	if status, body = setStatus(controllerGrant(), waiting, "todo", landedAt); status != http.StatusOK || strings.TrimSpace(string(body)) != "{}" {
		t.Fatalf("set_status of %s to todo at its sequence %d = %d %s, want 200 {}", waiting, landedAt, status, body)
	}
	if shown := scratchIssueOf(t, baseURL, waiting); shown.Status != "todo" || shown.LastSeq <= landedAt {
		t.Fatalf("Dispatch shows %s %s at sequence %d after set_status at %d, want the todo written after it", waiting, shown.Status, shown.LastSeq, landedAt)
	}
	state, stateBody = settled(t, d, "answer its own state", func(api.State) bool { return true })
	recorded, ok := state.Issues[waiting]
	if !ok || recorded.Status != "todo" {
		t.Fatalf("the daemon's record of %s once set_status answered is %+v (recorded %t), want it at todo\nstate %s", waiting, recorded, ok, stateBody)
	}
	t.Logf("row 4: set_status of %s to todo at sequence %d answered %d %s; Dispatch shows it todo, and the record holds it at %s in phase %s",
		waiting, landedAt, status, bytes.TrimSpace(body), recorded.Status, recorded.Phase)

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

	waitingEvents := scratchEventsOf(t, baseURL, waiting)
	status, body = d.request(http.MethodPost, "/legion/v1/issues/status",
		map[string]any{"grantId": controllerGrant(), "issue": waiting, "status": "backlog"}, false)
	if text := refusedAs(t, "set_status of "+waiting+" with no expectedSequence", status, body, http.StatusBadRequest, "MISSING_FIELD"); text != "expectedSequence is required" {
		t.Fatalf("the MISSING_FIELD answer says %q, want %q", text, "expectedSequence is required")
	}
	requireEventsUnchanged(t, baseURL, waiting, "set_status with no expectedSequence was refused", waitingEvents)
	t.Logf("row 6: set_status of %s with no expectedSequence answered %d %s", waiting, status, bytes.TrimSpace(body))

	reruns := []string{commented, iceboxed, unreached}
	if status, body = d.request(http.MethodPost, "/legion/v1/waves/release", api.WaveReleaseRequest{GrantID: architectGrant(), Issues: reruns}, false); status != http.StatusOK {
		t.Fatalf("release_children of %v = %d; body %s", reruns, status, body)
	}
	for _, key := range reruns {
		awaitDispatchStatus(t, baseURL, key, "todo")
		setDispatchStatus(t, baseURL, key, "done")
	}
	state, _ = settled(t, d, fmt.Sprintf("take %v out of the workflow once a person closed them", reruns), func(s api.State) bool {
		for _, key := range reruns {
			if s.Issues[key].Phase != phase.Done {
				return false
			}
		}
		return true
	})
	generations := map[string]uint64{}
	for _, key := range reruns {
		generations[key] = state.Issues[key].Generation
	}

	firstAt, secondAt := scratchIssueOf(t, baseURL, first).LastSeq, scratchIssueOf(t, baseURL, second).LastSeq
	reached, release := hold.arm(t, statusWriteKey("release_children", second))
	answer := sendHeld(t, d, "/legion/v1/waves/release", api.WaveReleaseRequest{GrantID: architectGrant(), Issues: []string{first, second}})
	testwait.Receive(t, "release_children to hold its write of "+second, reached)
	iced = movedByPerson(t, baseURL, second, "icebox")
	release()
	got := testwait.Receive(t, "the answer to release_children of "+first+" and "+second, answer)
	if text := got.refused(t, "release_children of "+first+" and "+second, http.StatusConflict, "ISSUE_CHANGED"); !strings.Contains(text, second) ||
		!strings.Contains(text, "This request wrote "+first+" todo before it") {
		t.Fatalf("the ISSUE_CHANGED answer says %q, want it to name %s and the write of %s before it", text, second, first)
	}
	if shown := scratchIssueOf(t, baseURL, first); shown.Status != "todo" || shown.LastSeq <= firstAt {
		t.Fatalf("Dispatch shows %s %s at sequence %d, want the release's todo written after %d", first, shown.Status, shown.LastSeq, firstAt)
	}
	if shown := scratchIssueOf(t, baseURL, second); shown.Status != "icebox" || shown.LastSeq != iced.LastSeq {
		t.Fatalf("Dispatch shows %s %s at sequence %d, want the person's icebox at %d kept", second, shown.Status, shown.LastSeq, iced.LastSeq)
	}
	t.Logf("row 7: release_children of %s and %s, over a person's icebox of %s, answered %d %s", first, second, second, got.status, bytes.TrimSpace(got.body))

	setDispatchStatus(t, baseURL, commented, "backlog")
	settled(t, d, "take the person's backlog of "+commented, func(s api.State) bool { return s.Issues[commented].Status == "backlog" })
	dispatchCall(t, baseURL, http.MethodPost, "/api/v1/issues/"+commented+"/comments", map[string]any{"body": "A note on the warmed paths."}, nil)
	commentedAt := scratchIssueOf(t, baseURL, commented).LastSeq
	if status, body = d.request(http.MethodPost, "/legion/v1/children/rerun", api.ChildRequest{GrantID: architectGrant(), Issue: commented}, false); status != http.StatusOK ||
		strings.TrimSpace(string(body)) != "{}" {
		t.Fatalf("rerun_child of %s after a comment = %d %s, want 200 {}", commented, status, body)
	}
	if shown := scratchIssueOf(t, baseURL, commented); shown.Status != "todo" || shown.LastSeq <= commentedAt {
		t.Fatalf("Dispatch shows %s %s at sequence %d, want the rerun's todo written after %d", commented, shown.Status, shown.LastSeq, commentedAt)
	}
	state, stateBody = settled(t, d, "answer its own state", func(api.State) bool { return true })
	if run := state.Issues[commented].Generation; run != generations[commented]+1 {
		t.Fatalf("the record of %s is in run %d once rerun_child answered, want its next run, %d\nstate %s", commented, run, generations[commented]+1, stateBody)
	}
	t.Logf("row 8: rerun_child of %s after a comment at sequence %d answered %d %s; Dispatch shows it todo, and the record is in run %d",
		commented, commentedAt, status, bytes.TrimSpace(body), state.Issues[commented].Generation)

	reached, release = hold.arm(t, statusWriteKey("rerun_child", iceboxed))
	answer = sendHeld(t, d, "/legion/v1/children/rerun", api.ChildRequest{GrantID: architectGrant(), Issue: iceboxed})
	testwait.Receive(t, "rerun_child to hold its write of "+iceboxed, reached)
	iceboxedAt := scratchIssueOf(t, baseURL, iceboxed).LastSeq
	iced = movedByPerson(t, baseURL, iceboxed, "icebox")
	release()
	got = testwait.Receive(t, "the answer to rerun_child of "+iceboxed, answer)
	if text := got.refused(t, "rerun_child of "+iceboxed, http.StatusConflict, "ISSUE_CHANGED"); !strings.Contains(text, iceboxed) {
		t.Fatalf("the ISSUE_CHANGED answer says %q, want it to name %s", text, iceboxed)
	}
	if shown := scratchIssueOf(t, baseURL, iceboxed); shown.Status != "icebox" || shown.LastSeq != iced.LastSeq {
		t.Fatalf("Dispatch shows %s %s at sequence %d, want the person's icebox at %d kept", iceboxed, shown.Status, shown.LastSeq, iced.LastSeq)
	}
	state, stateBody = settled(t, d, "answer its own state", func(api.State) bool { return true })
	if run := state.Issues[iceboxed].Generation; run != generations[iceboxed] {
		t.Fatalf("the record of %s is in run %d after its refused rerun, want run %d, the record taking nothing of the refused write\nstate %s",
			iceboxed, run, generations[iceboxed], stateBody)
	}
	t.Logf("row 9: rerun_child of %s read at sequence %d, over a person's icebox at %d, answered %d %s", iceboxed, iceboxedAt, iced.LastSeq, got.status, bytes.TrimSpace(got.body))

	address := strings.TrimPrefix(baseURL, "http://")
	reached, release = hold.arm(t, statusWriteKey("rerun_child", unreached))
	answer = sendHeld(t, d, "/legion/v1/children/rerun", api.ChildRequest{GrantID: architectGrant(), Issue: unreached})
	testwait.Receive(t, "rerun_child to hold its write of "+unreached, reached)
	unreachedAt := scratchIssueOf(t, baseURL, unreached).LastSeq
	downAt := scratchIssueOf(t, baseURL, waiting).LastSeq
	scratch.stop()
	release()
	got = testwait.Receive(t, "the answer to rerun_child of "+unreached, answer)
	wantStoppedDispatch(t, "rerun_child of "+unreached+" with Dispatch stopped", got.refused(t, "rerun_child of "+unreached+" with Dispatch stopped",
		http.StatusBadGateway, "DISPATCH_FAILED"), unreached, "todo", unreachedAt, address)
	t.Logf("row 10: rerun_child of %s with Dispatch stopped answered %d %s", unreached, got.status, bytes.TrimSpace(got.body))
	status, body = setStatus(controllerGrant(), waiting, "backlog", downAt)
	wantRefusedConnection(t, "set_status of "+waiting+" with Dispatch stopped", refusedAs(t, "set_status of "+waiting+" with Dispatch stopped",
		status, body, http.StatusBadGateway, "DISPATCH_FAILED"), waiting, "backlog")
	t.Logf("row 10: set_status of %s with Dispatch stopped answered %d %s", waiting, status, bytes.TrimSpace(body))
	scratch.start()
	if shown := scratchIssueOf(t, baseURL, unreached); shown.Status != "done" || shown.LastSeq != unreachedAt {
		t.Fatalf("Dispatch, started again, shows %s %s at sequence %d, want it done at %d with no write since", unreached, shown.Status, shown.LastSeq, unreachedAt)
	}
	if shown := scratchIssueOf(t, baseURL, waiting); shown.Status != "icebox" || shown.LastSeq != downAt {
		t.Fatalf("Dispatch, started again, shows %s %s at sequence %d, want it icebox at %d with no write since", waiting, shown.Status, shown.LastSeq, downAt)
	}
	t.Logf("row 10: Dispatch, started again at %s, answers and shows %s done at %d and %s icebox at %d, neither write in it", baseURL, unreached, unreachedAt, waiting, downAt)

	text := logs.String()
	kinds := []string{statusWriteLandedLine, statusWriteNotLandedLine, statusWriteUnsettledLine}
	byKind := make(map[string]map[statusWriteLine][]map[string]any, len(kinds))
	for _, kind := range kinds {
		byKind[kind] = statusWriteLines(t, text, kind)
		t.Logf("row 11: the daemon's lines %q:\n%s", kind, describeStatusWriteLines(byKind[kind]))
	}
	only := func(kind string, want statusWriteLine) ([]map[string]any, bool) {
		t.Helper()
		lines := byKind[kind][want]
		ok := len(lines) == 1
		counts := fmt.Sprintf("%d lines %q", len(lines), kind)
		for _, other := range kinds {
			if other != kind {
				ok = ok && len(byKind[other][want]) == 0
				counts += fmt.Sprintf(", %d lines %q", len(byKind[other][want]), other)
			}
		}
		if !ok {
			t.Errorf("the log holds %s naming %+v, want one of the first and none of the others", counts, want)
		}
		return lines, ok
	}
	for _, want := range []statusWriteLine{
		{"set_status", waiting, "todo", controllerCaller, landedAt},
		{"release_children", first, "todo", architectCaller, firstAt},
		{"rerun_child", commented, "todo", architectCaller, commentedAt},
	} {
		only(statusWriteLandedLine, want)
	}
	for _, want := range []struct {
		line        statusWriteLine
		code, cause string
	}{
		{line: statusWriteLine{"set_status", waiting, "backlog", "operator", staleAt}, code: "ISSUE_CHANGED"},
		{line: statusWriteLine{"release_children", second, "todo", architectCaller, secondAt}, code: "ISSUE_CHANGED"},
		{line: statusWriteLine{"rerun_child", iceboxed, "todo", architectCaller, iceboxedAt}, code: "ISSUE_CHANGED"},
		{line: statusWriteLine{"set_status", waiting, "backlog", controllerCaller, downAt}, code: "DISPATCH_FAILED", cause: "connection refused"},
	} {
		lines, ok := only(statusWriteNotLandedLine, want.line)
		if !ok {
			continue
		}
		code, logged := lines[0]["code"], fmt.Sprint(lines[0]["error"])
		if code != want.code || logged == "" || !strings.Contains(logged, want.cause) {
			t.Errorf("the line of the write %+v that did not land names code %v and error %q, want %s and an error holding %q",
				want.line, code, logged, want.code, want.cause)
		}
	}
	stopped := statusWriteLine{"rerun_child", unreached, "todo", architectCaller, unreachedAt}
	if lines, ok := only(statusWriteUnsettledLine, stopped); ok {
		if code, logged := lines[0]["code"], fmt.Sprint(lines[0]["error"]); code != "DISPATCH_FAILED" || !failedAtStoppedDispatch(logged, address) {
			t.Errorf("the line of the write %+v whose answer settled nothing names code %v and error %q, want DISPATCH_FAILED and an error naming %s and one of %q",
				stopped, code, logged, address, stoppedDispatchCauses)
		}
	}
	named := map[string]int{}
	for _, lines := range byKind {
		for line, each := range lines {
			named[line.issue] += len(each)
		}
	}
	for issue, want := range map[string]int{foreign: 0, foreignChild: 0, waveMember: 0, waiting: 3} {
		if named[issue] != want {
			t.Errorf("the log holds %d status-write lines naming %s, want %d", named[issue], issue, want)
		}
	}
}

func refusedAs(t *testing.T, what string, status int, body []byte, wantStatus int, wantCode string) string {
	t.Helper()
	var failure api.Failure
	if err := json.Unmarshal(body, &failure); err != nil || status != wantStatus || failure.Code != wantCode {
		t.Fatalf("%s = %d %s, want %d %s", what, status, body, wantStatus, wantCode)
	}
	return failure.Error
}

func wantRefusedConnection(t *testing.T, what, text, issue, status string) {
	t.Helper()
	if prefix := fmt.Sprintf("the Dispatch read of %s before its status write to %s failed, so nothing was written: ", issue, status); !strings.HasPrefix(text, prefix) ||
		!strings.Contains(text, "connection refused") {
		t.Fatalf("%s answered %q, want %q followed by the dial's error (connection refused)", what, text, prefix)
	}
}

var stoppedDispatchCauses = []string{"connection refused", "EOF", "connection reset by peer", "server closed idle connection"}

func failedAtStoppedDispatch(cause, address string) bool {
	return strings.Contains(cause, address) && slices.ContainsFunc(stoppedDispatchCauses, func(each string) bool { return strings.Contains(cause, each) })
}

func wantStoppedDispatch(t *testing.T, what, text, issue, status string, sequence int64, address string) {
	t.Helper()
	if prefix := fmt.Sprintf("Dispatch's answer to the status write of %s to %s at sequence %d leaves it unsettled (", issue, status, sequence); !strings.HasPrefix(text, prefix) ||
		!failedAtStoppedDispatch(strings.TrimPrefix(text, prefix), address) || !strings.Contains(text, "so the write may have landed") {
		t.Fatalf("%s answered %q, want %q followed by an error naming %s and one of %q, and that the write may have landed", what, text, prefix, address, stoppedDispatchCauses)
	}
}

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

type statusWriteLine struct {
	route, issue, status, caller string
	sequence                     int64
}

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
