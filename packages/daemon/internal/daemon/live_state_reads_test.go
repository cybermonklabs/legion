package daemon

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// liveOwnP2 is the priority a root of a live proof is handed to Legion at, as Dispatch serves it:
// the root's own P2, which Dispatch resolves it to.
var liveOwnP2 = liveDispatchPriority{own: new(2), resolved: new(2)}

// liveStateProof is one run of a booted-daemon proof that reads GET /legion/v1/state: the booted
// daemon and the roots handed to Legion in the order the proof hands them.
// It boots the whole daemon through this package's own whole-daemon harness (startDaemonLogging) on
// a real Postgres and JetStream, over liveProof's Dispatch stand-in (liveDispatch).
type liveStateProof struct {
	liveProof
	// roots is every root handed to Legion so far, in that order.
	roots []string
	// The registered controller's identity and secret mint the grants its routes take.
	controllerSession, controllerSecret string
}

// handOver is a person handing root number n, a new root of the project, to Legion in Dispatch:
// the board shows it todo with Legion's label under parent ("" for none) at priority, and
// Dispatch's issue.updated event of that move is stored on the board and published for the
// daemon's consumer (publishDispatch), which reads it as it reads any issue event. The event's
// issue has the keys of the hand-written events of internal/intake/testdata/dispatch-resolved,
// with the title and the repository a real event carries too. It answers the root's key.
func (r *liveStateProof) handOver(n int, parent string, priority liveDispatchPriority) string {
	t := r.t
	t.Helper()
	key := fmt.Sprintf("%s-%d", r.cfg.Project, n)
	r.board.place(key, "todo", parent, true)
	r.board.prioritize(key, priority)
	var parentKey any
	ancestors := []string{}
	if parent != "" {
		parentKey, ancestors = parent, []string{parent}
	}
	at := time.Now().UTC().Format(time.RFC3339Nano)
	issue := map[string]any{
		"key": key, "title": key, "number": n, "project": r.cfg.Project, "parent": parentKey, "ancestors": ancestors,
		"status": "todo", "changed": []string{"status", "labels"}, "rank": "U", "labels": liveDispatchLabels(true),
		"claim": nil, "blocked_by": []string{}, "last_seq": 2, "resolved_repo": liveRepo, "closed_at": nil,
		"created_at": at, "updated_at": at,
	}
	maps.Copy(issue, priority.fields())
	r.publishDispatch("notifications.dispatch.issue."+key+".issue.updated", map[string]any{
		"issue_key": key, "artifact_id": nil, "project": r.cfg.Project, "seq": 2, "type": "issue.updated",
		"actor": map[string]string{"kind": "user", "id": "human"}, "notify": true, "created_at": at, "payload": issue,
	})
	r.roots = append(r.roots, key)
	fields, err := json.Marshal(priority.fields())
	if err != nil {
		t.Fatal(err)
	}
	r.note("drove Dispatch's issue.updated of a person handing %s to Legion: todo, parent %v, %s", key, parentKey, fields)
	return key
}

// stateAnswer is one answer of GET /legion/v1/state: the state it decodes to, and its `admission`
// member as the route served it.
type stateAnswer struct {
	state     api.State
	admission json.RawMessage
}

// fetchState is GET /legion/v1/state now.
func (r *liveStateProof) fetchState() *stateAnswer {
	t := r.t
	t.Helper()
	status, body := r.d.request(http.MethodGet, "/legion/v1/state", nil, false)
	if status != http.StatusOK {
		t.Fatalf("GET the state = %d %s, want 200", status, body)
	}
	var served struct {
		Admission json.RawMessage `json:"admission"`
	}
	if err := json.Unmarshal(body, &served); err != nil {
		t.Fatalf("decode the state %s: %v", body, err)
	}
	answer := &stateAnswer{admission: served.Admission}
	if err := json.Unmarshal(body, &answer.state); err != nil {
		t.Fatalf("decode the state %s: %v", body, err)
	}
	return answer
}

// quote prints answer under the step's heading what: its `admission` member as the route served it
// and one line per root of the run naming the fields the step turns on.
func (r *liveStateProof) quote(what string, answer *stateAnswer) {
	r.note("%s: admission %s", what, answer.admission)
	for _, key := range r.roots {
		issue, recorded := answer.state.Issues[key]
		if !recorded {
			r.note("   issues.%s: the state records no such issue", key)
			continue
		}
		line := "none"
		if issue.WaitingLine != nil {
			line = fmt.Sprintf("place %d at %s: %s", issue.WaitingLine.Place, priorityText(issue.WaitingLine.Priority), issue.WaitingLine.Reason)
		}
		r.note("   issues.%s: phase %s, slot %s, priority %s, resolvedPriority %s, priorityFrom %q, waitingLine %s",
			key, issue.Phase, slotOf(issue), priorityText(issue.Priority), priorityText(issue.ResolvedPriority), issue.PriorityFrom, line)
	}
}

// quoted is GET /legion/v1/state now, printed under the step as quote prints it. Every assertion of
// a proof that reads it reads the value it returns, so what the run prints is the answer the step
// was judged on.
func (r *liveStateProof) quoted(what string) api.State {
	r.t.Helper()
	answer := r.fetchState()
	r.quote(what, answer)
	return answer.state
}

// priorityText is a priority of the state as Dispatch names it, P0 to P3, or "none" for a field
// that is null or absent.
func priorityText(priority *api.PriorityView) string {
	if priority == nil || record.Priority(*priority) == record.NoPriority {
		return "none"
	}
	return record.Priority(*priority).String()
}

// registerController registers a controller session for the project, as `legion controller start`
// registers the operator's own: the operator's bearer buys a capability and a session registers
// with it, and its registration secret mints the grants the controller's routes take
// (controllerGrant). No controller process runs: its routes are driven as its plugin drives them.
func (r *liveStateProof) registerController() {
	t := r.t
	t.Helper()
	status, body := r.d.request(http.MethodPost, "/legion/v1/controller/secret",
		api.ControllerSecretRequest{PluginContract: api.DaemonAPIVersion()}, true)
	if status != http.StatusOK {
		t.Fatalf("the controller's boot secret = %d %s, want 200", status, body)
	}
	var capability api.ControllerSecretResponse
	if err := json.Unmarshal(body, &capability); err != nil {
		t.Fatalf("decode the controller's boot secret %s: %v", body, err)
	}
	r.controllerSession = "ses_controller_" + randomSuffix(t)
	status, body = r.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: capability.Secret, SessionID: r.controllerSession, OmpSessionFile: "/sessions/" + r.controllerSession + ".jsonl",
		AgentID: r.controllerSession, PluginContract: api.DaemonAPIVersion(),
	}, false)
	if status != http.StatusOK {
		t.Fatalf("register the controller = %d %s, want 200", status, body)
	}
	var registered api.ControllerRegisterResponse
	if err := json.Unmarshal(body, &registered); err != nil {
		t.Fatalf("decode the controller's registration %s: %v", body, err)
	}
	r.controllerSecret = registered.Secret
	r.note("the project's controller is registered as %s, whose grants the controller's routes take", r.controllerSession)
}

// controllerGrant mints one controller grant over the daemon's own route, the controller-session
// form, as the `legion` tool mints one per operation.
func (r *liveStateProof) controllerGrant() string {
	t := r.t
	t.Helper()
	status, body := r.d.request(http.MethodPost, "/legion/v1/grants",
		api.GrantRequest{SessionID: r.controllerSession, Secret: r.controllerSecret}, false)
	if status != http.StatusOK {
		t.Fatalf("mint the controller's grant = %d %s, want 200", status, body)
	}
	var minted api.GrantResponse
	if err := json.Unmarshal(body, &minted); err != nil {
		t.Fatalf("decode the controller's grant %s: %v", body, err)
	}
	return minted.GrantID
}
