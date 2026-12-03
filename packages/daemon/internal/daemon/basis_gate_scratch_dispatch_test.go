package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The proofs of dispatch://INFRA-3320's checks k1 and k2 on the person-handover rig
// (person_handover_scratch_dispatch_test.go): the real Dispatch server with its events on, a real
// Postgres, a real NATS, and the daemon in this process. A root R that ran as a tree of its own
// registers its spec step on the approval of an ancestor P, a view's way: P's primary document
// marks requirement blocks and a person approved its latest version, and R's documents hold no
// requirement of their own while each check of R's Verification document serves P2. A person's
// act is a request with the trusted identity header, a session's one with the agent bearer.
//
// What the rig cannot build runs where it can, as each test says: an approval a session or
// Dispatch itself gave, and the criteria step, on the API tests' fake client
// (internal/api/gate_basis_test.go); a root waiting on a person, the phase tasks after planning,
// the production check's task and the merger's start, in internal/workflow and internal/record;
// and a caller at a contract below entry 20261125161152 (gate-basis), whose narrowing needs a caller that states such a contract
// or one in a pod, which the rig runs neither of (callerPodOf), in
// internal/api/gate_basis_wire_test.go.

// basisOpenedLine is the first line of the message the daemon posts on a root for each step an
// ancestor's approval opened (workflow's basisOpenedLine, R2), by which a reader counts them.
const basisOpenedLine = "Design gate opened on an ancestor's approval."

// basisReasonOf is an architect's reason of exactly n characters, each past the first ASCII ones
// taking two bytes, so a bound is read in characters and not in bytes.
func basisReasonOf(n int) string {
	prefix := "The checks serve P2; both fresh reviews passed. "
	return prefix + strings.Repeat("é", n-utf8.RuneCountInString(prefix))
}

// basisCall is a register_gate body of R's spec step: root's primary document at version, on
// basis, an ancestor's document, at basisVersion, with reason.
func basisCall(grant string, root scratchIssue, version int, basis string, basisVersion int, reason string) map[string]any {
	return map[string]any{
		"grantId": grant, "issue": root.Key, "artifactId": root.PrimaryArtifactID, "version": version,
		"step": string(record.DesignStepSpec), "basisArtifactId": basis, "basisVersion": basisVersion, "reason": reason,
	}
}

// with is body with key set to value, or taken out where value is nil.
func with(body map[string]any, key string, value any) map[string]any {
	if value == nil {
		delete(body, key)
		return body
	}
	body[key] = value
	return body
}

// gateCall sends body to register_gate as the architect's plugin does and answers its status and,
// for a refusal, the code and the message it names.
func (r *personHandoverRig) gateCall(body map[string]any) (int, api.Failure) {
	r.t.Helper()
	status, answer := r.d.request(http.MethodPost, "/legion/v1/gates/register", body, false)
	var failure api.Failure
	if status != http.StatusOK {
		if err := json.Unmarshal(answer, &failure); err != nil {
			r.t.Fatalf("decode the refusal %d %s: %v", status, answer, err)
		}
	}
	return status, failure
}

// registerBasis is root's register_gate at version on version basisVersion of parent's primary
// document, with reason, under grant, which must answer 200.
func (r *personHandoverRig) registerBasis(grant string, root scratchIssue, version int, parent scratchIssue, basisVersion int, reason string) {
	r.t.Helper()
	if status, refusal := r.gateCall(basisCall(grant, root, version, parent.PrimaryArtifactID, basisVersion, reason)); status != http.StatusOK {
		r.t.Fatalf("%s's registration at version %d on version %d of %s's document = %d %+v, want 200", root.Key, version, basisVersion, parent.Key, status, refusal)
	}
}

// routeAnswer is the daemon's answer to a request sendHeld sent.
type routeAnswer struct {
	status int
	body   []byte
	err    error
}

// refused requires the answer to be the daemon's refusal of what with status and code, and answers
// its text.
func (a routeAnswer) refused(t *testing.T, what string, status int, code string) string {
	t.Helper()
	if a.err != nil {
		t.Fatalf("%s: %v", what, a.err)
	}
	return refusedAs(t, what, a.status, a.body, status, code)
}

// sendHeld posts body to the daemon's path, as a plugin does, from a goroutine of its own and
// answers on the channel it returns once the daemon answers, so the test acts on Dispatch while
// the route waits at a held call (callHold). The request ends with testwait.Context rather than
// the harness client's ten seconds, since a held call outlasts those, and a stop of the Dispatch
// process can happen inside it.
func sendHeld(t *testing.T, d *daemon, path string, body any) <-chan routeAnswer {
	t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode the request to %s: %v", path, err)
	}
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, d.base+path, bytes.NewReader(encoded))
	if err != nil {
		t.Fatalf("build the request to %s: %v", path, err)
	}
	request.Header.Set("Content-Type", "application/json")
	answered := make(chan routeAnswer, 1)
	go func() {
		response, err := (&http.Client{Transport: d.transport}).Do(request)
		if err != nil {
			answered <- routeAnswer{err: err}
			return
		}
		defer response.Body.Close()
		read, err := io.ReadAll(response.Body)
		answered <- routeAnswer{status: response.StatusCode, body: read, err: err}
	}()
	return answered
}

// registerApprovedGate registers artifactID, key's primary document a person approved at version,
// as key's architect, and waits for the daemon to record the spec step open on that approval.
func (r *personHandoverRig) registerApprovedGate(key, artifactID string, version int, grant func() string) {
	t := r.t
	t.Helper()
	if status, answer := r.d.request(http.MethodPost, "/legion/v1/gates/register", api.GateRegisterRequest{
		GrantID: grant(), Issue: key, ArtifactID: artifactID, Version: version, Step: record.DesignStepSpec,
	}, false); status != http.StatusOK {
		t.Fatalf("the architect's design-gate registration on %s = %d; body %s", key, status, answer)
	}
	settled(t, r.d, "open the design gate of "+key+" on the person's approval", func(s api.State) bool {
		return stepOf(s, key).Status == api.GatedStepApproved
	})
}

// stepOf is the spec step of key as the state answers it, the zero entry for none.
func stepOf(state api.State, key string) api.GatedStepView {
	for _, step := range state.Issues[key].GatedSteps {
		if step.Step == record.DesignStepSpec {
			return step
		}
	}
	return api.GatedStepView{}
}

// gateFacts counts the register_gate facts the daemon has applied for key (api's gateRegister
// names each `gate:<issue>:…`): what a refused registration leaves as it found it.
func (r *personHandoverRig) gateFacts(key string) int {
	r.t.Helper()
	var count int
	if err := r.pool.QueryRow(r.t.Context(), `select count(*) from processed_events where source = 'api' and event_id like 'gate:' || $1 || ':%'`, key).
		Scan(&count); err != nil {
		r.t.Fatalf("count the gate facts of %s: %v", key, err)
	}
	return count
}

// outboxCount counts the rows of kind on key still in the daemon's outbox.
func (r *personHandoverRig) outboxCount(key string, kind record.OutboxKind) int {
	r.t.Helper()
	var count int
	if err := r.pool.QueryRow(r.t.Context(), `select count(*) from outbox where kind = $1 and issue = $2`, string(kind), key).Scan(&count); err != nil {
		r.t.Fatalf("count the %s rows of %s: %v", kind, key, err)
	}
	return count
}

// openOnBasisRow fails unless root's spec row stands open at root's own version rootVersion, on
// root's own document, on version basisVersion of parent's primary document, the latest version of
// it the person's approval stands for (record.GateBasis.Version, which names no version a person
// approved), with no person's approval of rootVersion: the record the design-approved notice of the
// opening and the message on root are written from (workflow's tellOpened, basisOpenedMessage).
func (r *personHandoverRig) openOnBasisRow(root, parent scratchIssue, rootVersion, basisVersion int) {
	t := r.t
	t.Helper()
	gate := r.gates(root.Key)[record.DesignStepSpec]
	person := gate.ApprovedByPerson()
	if !gate.OnBasis() || gate.ArtifactID != root.PrimaryArtifactID || gate.LatestVersion != rootVersion || gate.Basis.Issue != parent.Key ||
		gate.Basis.ArtifactID != parent.PrimaryArtifactID || gate.Basis.Version != basisVersion || person != nil && person.Version == rootVersion {
		t.Fatalf("the spec row of %s = %+v (basis %+v, a person's approval %+v), want it open at its version %d on version %d of %s's primary document, with no person's approval of version %d",
			root.Key, gate, gate.Basis, person, rootVersion, basisVersion, parent.Key, rootVersion)
	}
}

// basisMessages is every message on key whose first line is basisOpenedLine.
func (r *personHandoverRig) basisMessages(key string) []string {
	r.t.Helper()
	var opened []string
	for _, body := range r.messages(key) {
		if first, _, _ := strings.Cut(body, "\n"); first == basisOpenedLine {
			opened = append(opened, body)
		}
	}
	return opened
}

// oneBasisMessage waits for the outbox to post the message of a basis opening on key and answers
// it, failing unless key holds exactly one.
func (r *personHandoverRig) oneBasisMessage(key string) string {
	t := r.t
	t.Helper()
	testwait.Eventually(t, "the daemon to post on "+key+" which approval opened its step", func() bool {
		return len(r.basisMessages(key)) > 0
	})
	opened := r.basisMessages(key)
	if len(opened) != 1 {
		t.Fatalf("%s holds %d messages opening %q, want one: %q", key, len(opened), basisOpenedLine, opened)
	}
	return opened[0]
}

// latestCatchUp waits for a catch-up of key's architect in the outbox, which its ready queues (the
// rig's ready) in place of any its earlier launches never had delivered, and answers the newest.
func (r *personHandoverRig) latestCatchUp(key string) record.Notice {
	t := r.t
	t.Helper()
	var caught []record.Notice
	testwait.Eventually(t, "the daemon to queue the catch-up of the architect of "+key, func() bool {
		caught = r.notices(key, "catch-up")
		return len(caught) > 0
	})
	return caught[len(caught)-1]
}

// restingMark is the id of the mark workflow's tellRestingRoot writes that it told the architect
// of ancestor event of root's rest on ancestor's approval ("opened", "closed", "pending:<ask>",
// "ended:<ask>"), in the resting-root notice's own transaction, once for each root, generation,
// ancestor and event (processed_events, source resting-root-told).
func (r *personHandoverRig) restingMark(root, ancestor, event string) string {
	r.t.Helper()
	return fmt.Sprintf("%s:%d:%s:%s", root, r.record(root).Generation, ancestor, event)
}

// restingTold says whether the daemon holds that mark (restingMark): the structured record of what
// that notice tells.
func (r *personHandoverRig) restingTold(root, ancestor, event string) bool {
	r.t.Helper()
	return r.processed("resting-root-told", r.restingMark(root, ancestor, event))
}

// toldResting fails unless the daemon recorded that it told the architect of ancestor event of
// root's rest on ancestor's approval (restingTold).
func (r *personHandoverRig) toldResting(root, ancestor, event string) {
	r.t.Helper()
	if id := r.restingMark(root, ancestor, event); !r.processed("resting-root-told", id) {
		r.t.Fatalf("the daemon recorded no resting-root notice %s to the architect of %s", id, ancestor)
	}
}

// catchUpGate is the spec step of a catch-up.
func catchUpGate(t *testing.T, notice record.Notice) record.CatchUpGate {
	t.Helper()
	if notice.CatchUp == nil {
		t.Fatalf("the catch-up %+v carries no tree", notice)
	}
	for _, gate := range notice.CatchUp.Gates {
		if gate.Step == record.DesignStepSpec {
			return gate
		}
	}
	t.Fatalf("the catch-up %+v names no spec step", notice.CatchUp)
	return record.CatchUpGate{}
}

// reparentToldLine is the message of the daemon's log line that records what the re-parent seed's
// read told a re-parented root and its new parent's architect (workflow's reparentRead), with the
// root (issue), the parent and the version of the parent's document that opens R1's path there,
// the latest one, which a person's approval stands for (basis_version, 0 where the path is not
// open).
const reparentToldLine = "workflow: the architects of an issue whose Dispatch parent changed are told"

// linkUnder sets parent as root's Dispatch parent, as the person does at the dashboard. Where the
// daemon records parent in a live tree whose architect holds a claim (live), it waits for R18's
// reparented notices (dispatch://INFRA-3320): one to root's own architect and one to parent's, the
// architect above it now, each queued on root and naming the architect it tells
// (record.Notice.To), and for the re-parent read's log line, which records the version of parent's
// document that opens R1's path (the outbox's reparentBasisVersion: the latest version, where a
// person's approval stands for it, whatever version that person approved) as basis_version,
// requiring it to be basisVersion. Where no architect of parent holds a claim, as for a parent
// waiting in the line for its first slot (waitInLine), it waits only for the daemon to apply the
// link.
func (r *personHandoverRig) linkUnder(root, parent scratchIssue, live bool, basisVersion int) {
	t := r.t
	t.Helper()
	r.patch(root.Key, asPerson, map[string]any{"parent": parent.Key})
	if !live {
		r.quiet(root.Key)
		return
	}
	toldTo := func(architect string) bool {
		return slices.ContainsFunc(r.notices(root.Key, string(record.ReparentedNotice)), func(notice record.Notice) bool {
			return notice.To == architect
		})
	}
	told := func(line map[string]any) bool { return line["issue"] == root.Key && line["new_parent"] == parent.Key }
	testwait.Eventually(t, "the daemon to tell the architects of "+root.Key+" and "+parent.Key+" that "+root.Key+" moved under "+parent.Key, func() bool {
		return toldTo(root.Key) && toldTo(parent.Key) && slices.ContainsFunc(loggedMessages(t, r.logs.String(), reparentToldLine), told)
	})
	lines := slices.DeleteFunc(loggedMessages(t, r.logs.String(), reparentToldLine), func(line map[string]any) bool { return !told(line) })
	if version, _ := lines[len(lines)-1]["basis_version"].(float64); int(version) != basisVersion {
		t.Fatalf("the re-parent read of %s under %s found version %v of %s's document as the one that opens R1's path, want %d, the latest version the person's approval stands for: %v",
			root.Key, parent.Key, lines[len(lines)-1]["basis_version"], parent.Key, basisVersion, lines)
	}
	t.Logf("%s, set under %s, and the architect of %s were told R1's path on version %d", root.Key, parent.Key, parent.Key, basisVersion)
}

// openedOnBasis is what every opening of root's spec step on parent's approval reads, once its
// registration answered 200: the state shows the step open on the basis at the root's version,
// the root leaves admitted for planning, its architect is queued one design-approved notice that
// names parent's document and version as the basis and the person, the spec row that notice and
// the message on root are written from stands open on that basis (openOnBasisRow), and the root
// holds one message recording the opening. It answers the state and that message.
func (r *personHandoverRig) openedOnBasis(root, parent scratchIssue, rootVersion, basisVersion int) (api.State, string) {
	t := r.t
	t.Helper()
	state, body := settled(t, r.d, root.Key+" to start planning on the approval of "+parent.Key, func(s api.State) bool {
		return s.Issues[root.Key].Phase == phase.Planning && stepOf(s, root.Key).Status == api.GatedStepOpenOnBasis
	})
	step := stepOf(state, root.Key)
	if step.ApprovedVersion == nil || *step.ApprovedVersion != rootVersion || step.CurrentVersion != rootVersion || step.Basis == nil ||
		step.Basis.Issue != parent.Key || step.Basis.ArtifactID != parent.PrimaryArtifactID || step.Basis.Version != basisVersion ||
		step.Basis.Approver != "user:smoke" || step.Basis.ApprovedAt == nil {
		t.Fatalf("the spec step of %s = %+v (basis %+v), want open on version %d of %s's primary document, which user:smoke's approval stands for, at its own version %d\nstate %s",
			root.Key, step, step.Basis, basisVersion, parent.Key, rootVersion, body)
	}
	if gate := state.Issues[root.Key].DesignGate; gate == nil || gate.ApprovedVersion == nil || *gate.ApprovedVersion != rootVersion {
		t.Fatalf("the design gate of %s = %+v, want it at its own version %d", root.Key, gate, rootVersion)
	}
	approved := r.notices(root.Key, "design-approved")
	if len(approved) != 1 {
		t.Fatalf("design-approved notices of %s = %+v, want one", root.Key, approved)
	}
	if notice := approved[0]; notice.Version != basisVersion || notice.Actor != "user:smoke" || notice.Ref != "dispatch://"+parent.Key+"/spec" {
		t.Fatalf("the design-approved notice of %s = %+v, want version %d of dispatch://%s/spec, which user:smoke's approval stands for, as its basis",
			root.Key, notice, basisVersion, parent.Key)
	}
	r.openOnBasisRow(root, parent, rootVersion, basisVersion)
	return state, r.oneBasisMessage(root.Key)
}

// ancestorOpening is one case of k1 once its registration answered 200: root's spec step open at
// its own version rootVersion on approval, the person's approval of parent's primary document,
// registered with reason. The fields past those say where the case's world is not the first
// case's: ownApproval is the version of root's own document a person approved, older than
// rootVersion (R at v4 holding the person's approval of v2), 0 for none; and whileOpen, when set,
// runs once every read of the open root is made and before root is taken to done.
type ancestorOpening struct {
	root, parent scratchIssue
	rootVersion  int
	approval     scratchReview
	reason       string
	ownApproval  int
	whileOpen    func()
}

// readAncestorOpening is what every case of k1 reads once root's registration on parent's approval
// answered 200: the first case's steps 7 and 8, which each repeat reads whole. The opening
// (openedOnBasis), and the spec row its message on root is written from: the basis the person's
// approval gave, when Dispatch recorded it, the requirement root's checks serve, the session that
// registered it and its reason; no ask on root; the state's treeRuns and the view fact, which each
// phase task of root is written from (workflow's viewSentence); root's catch-up naming the basis
// and no person's approval; parent's architect told once that root rests on it (the daemon's
// record of that telling, and the record of the roots that rest on parent); parent's catch-up
// listing parent in Legion's work while that record names root, and parent's first phase waiting
// while root is open; no record of a person's approval of root's document (approvedByNobody); and,
// root taken to done, parent's architect told so and parent's first phase started.
func (r *personHandoverRig) readAncestorOpening(c ancestorOpening) {
	t := r.t
	t.Helper()
	root, parent := c.root, c.parent
	if c.ownApproval != 0 && c.ownApproval == c.approval.Version {
		t.Fatalf("the person approved version %d of both %s's and %s's documents, so no read can tell a reader naming %s's own approval; give the case versions apart",
			c.ownApproval, root.Key, parent.Key, root.Key)
	}
	state, message := r.openedOnBasis(root, parent, c.rootVersion, c.approval.Version)
	t.Logf("%s opened at version %d on %s's approval of version %d and plans; the message on it:\n%s", root.Key, c.rootVersion, parent.Key, c.approval.Version, message)
	// The message on root is written from the spec row (workflow's basisOpenedMessage), which
	// openedOnBasis read open at root's version on parent's approval; this reads the rest of what
	// the row holds of the basis.
	served := fmt.Sprintf("%s@v%d", specBlock(parent.Key, "p2"), c.approval.Version)
	if basis := r.gates(root.Key)[record.DesignStepSpec].Basis; basis == nil || basis.Approver != "user:smoke" ||
		basis.Approval.At.UTC().Format(time.RFC3339) != c.approval.CreatedAt.UTC().Format(time.RFC3339) || !slices.Equal(basis.Serves, []string{served}) ||
		basis.Session != r.architects[root.Key].session || basis.Reason != c.reason {
		t.Fatalf("the basis of %s's spec row = %+v, want user:smoke's approval Dispatch recorded at %s, serving %s, registered by session %s with the reason %q",
			root.Key, basis, c.approval.CreatedAt.UTC().Format(time.RFC3339), served, r.architects[root.Key].session, c.reason)
	}
	if asks := r.asks(root.Key); len(asks) != 0 {
		t.Fatalf("%s holds asks %+v, want none: nobody is asked to approve a step a basis opened", root.Key, asks)
	}
	if runs := state.Issues[root.Key].TreeRuns; runs == nil || !*runs {
		t.Fatalf("the state serves %s's treeRuns = %v, want true", root.Key, runs)
	}
	// The view fact is the record each phase task of root is written from (workflow's
	// viewSentence), so the proof reads the fact and not the planner's task.
	if viewOf := r.record(root.Key).ViewOf; viewOf != parent.Key {
		t.Fatalf("the view fact recorded at %s's registration = %q, want %s", root.Key, viewOf, parent.Key)
	}
	r.ready(root.Key)
	caught := catchUpGate(t, r.latestCatchUp(root.Key))
	if !caught.Open || caught.Pending || caught.Approved != 0 || caught.Version != c.rootVersion || caught.Basis == nil || caught.Basis.Issue != parent.Key ||
		caught.Basis.Artifact != parent.PrimaryArtifactID || caught.Basis.Version != c.approval.Version || caught.Basis.Approver != "user:smoke" {
		t.Fatalf("the catch-up of %s's architect states its spec step %+v (basis %+v), want open at version %d on version %d of %s's primary document with no person's approval",
			root.Key, caught, caught.Basis, c.rootVersion, c.approval.Version, parent.Key)
	}

	// P's architect is told once that R rests on P: the row stands in the outbox for P's architect,
	// queued while P waited in the line where it did (openWhileWaiting).
	told := 1
	resting := r.notices(parent.Key, "resting-root")
	if len(resting) != 1 || resting[0].Version != c.approval.Version || resting[0].Ref != "dispatch://"+parent.Key+"/spec" {
		t.Fatalf("the resting-root notices to %s's architect = %+v, want one on version %d of dispatch://%s/spec", parent.Key, resting, c.approval.Version, parent.Key)
	}
	r.toldResting(root.Key, parent.Key, "opened")
	r.ready(parent.Key)
	parentCaught := r.latestCatchUp(parent.Key)
	if parentCaught.CatchUp == nil || !record.InLegionsWork(r.record(parent.Key)) ||
		!slices.ContainsFunc(parentCaught.CatchUp.Issues, func(i record.CatchUpIssue) bool { return i.Key == parent.Key && i.Phase == phase.Admitted }) {
		t.Fatalf("the catch-up of %s's architect lists %+v, want %s, in Legion's work at admitted, among the issues it owns", parent.Key, parentCaught.CatchUp, parent.Key)
	}
	r.restsOn(parent.Key, root.Key, phase.Planning)
	if standing := r.record(parent.Key).Phase; standing != phase.Admitted {
		t.Fatalf("%s stands at %s while %s is open, want admitted: its first phase waits for its open child", parent.Key, standing, root.Key)
	}
	t.Logf("%s's architect was told %d time(s) that %s rests on it, its catch-up lists %s in Legion's work while the record names %s resting on it, and %s waits at admitted while %s is open",
		parent.Key, told, root.Key, parent.Key, root.Key, parent.Key, root.Key)

	// The first registration of a step moves no standing gate, which an unregistered step leaves
	// standing open (classify.StandingGate), so it sends the tree's roles nothing; the opening that
	// follows a close is read in TestBasisGateRefusals. Whatever is queued, on R for its architect,
	// on P for P's architect or to a role of R's tree, is written from records that hold no
	// person's approval of R's document (approvedByNobody).
	r.approvedByNobody(root, parent, c.ownApproval, state)
	if c.whileOpen != nil {
		c.whileOpen()
	}

	r.setStatus(root.Key, "done")
	testwait.Eventually(t, "the daemon to tell the architect of "+parent.Key+" that "+root.Key+" is done", func() bool {
		return len(r.notices(parent.Key, "resting-root")) > told
	})
	if resting := r.notices(parent.Key, "resting-root"); len(resting) != told+1 || resting[told].Ref != "dispatch://"+parent.Key+"/spec" {
		t.Fatalf("the resting-root notices to %s's architect = %+v, want %d, the last on dispatch://%s/spec", parent.Key, resting, told+1, parent.Key)
	}
	r.toldResting(root.Key, parent.Key, "closed")
	settled(t, r.d, "start the first phase of "+parent.Key+" once "+root.Key+" is done", func(s api.State) bool {
		return s.Issues[parent.Key].Phase == phase.Planning
	})
	t.Logf("%s is done, %s's architect was told so, and %s plans", root.Key, parent.Key, parent.Key)
}

// waitInLine fills the project's admission cap with labelled roots, each titled by the next of
// titles (Dispatch refuses a title it reads as a duplicate of an open issue's, so no two share
// their words) and admitted as admit does, and then has the person set key, a labelled issue,
// todo, so that key waits in the line for its first slot and no architect of key launches (R19 of
// dispatch://INFRA-3320). It answers the roots that fill the cap: a person's done on one frees the
// slot that admits key.
func (r *personHandoverRig) waitInLine(key string, titles ...string) []scratchIssue {
	t := r.t
	t.Helper()
	state, _ := settled(t, r.d, "answer its state before the cap fills", func(api.State) bool { return true })
	var fillers []scratchIssue
	for held := len(state.Admission.Active); held < r.cfg.AdmissionCap; held++ {
		if len(fillers) == len(titles) {
			t.Fatalf("filling the cap of %d over %v takes more roots than the %d titles given", r.cfg.AdmissionCap, state.Admission.Active, len(titles))
		}
		filler := r.create(asSession, titles[len(fillers)], map[string]any{"labels": []string{"legion"}})
		r.admit(filler.Key)
		fillers = append(fillers, filler)
	}
	if len(fillers) == 0 {
		t.Fatalf("the project already stands past its cap of %d with %v, so no root of the case's own frees the slot that admits %s",
			r.cfg.AdmissionCap, state.Admission.Active, key)
	}
	launched := r.launches(string(r.architectToken(key)))
	r.setStatus(key, "todo")
	r.waiting(key)
	r.quiet(key)
	if now := r.launches(string(r.architectToken(key))); now != launched {
		t.Fatalf("the architect of %s launched %d times while %s waits in the line for its first slot, want %d", key, now, key, launched)
	}
	t.Logf("%s waits in the line for its first slot, the cap of %d held by %d roots of the case's own among others", key, r.cfg.AdmissionCap, len(fillers))
	return fillers
}

// openWhileWaiting registers root's spec step on approval, parent's, while parent waits in the line
// for its first slot (waitInLine), and reads what R8 of dispatch://INFRA-3320 queues for parent. The
// step opens on the basis while root stays admitted, since root waits for parent's own gate too
// (R19), and one resting-root row is queued for parent's architect, parent's tree being live (R15):
// the row on the approved version of parent's spec, and the daemon's record that it told parent's
// architect of root's rest (toldResting). Where no architect claim of parent stands (suspended
// false), the daemon lists none for the row to reach: the outbox ends such a row undelivered on the
// listener's answer that no session holds the role, the claim being one this daemon does not
// supervise (TestANoticeWaitsOrEndsByTheClaimsState, "not supervised"), an answer the rig, whose
// Envoy address nothing serves, never gives, so the row is read here as queued with no claim to
// deliver it to. Where parent came back with its architect's claim suspended, the row waits for
// that claim, and is the row still queued once the resume brings the claim back. Such a claim keeps
// the task of parent's first admission until the task of the start a slot brings takes its place.
// A person's done on free, a root of the case's own holding a slot, then frees the slot whose
// promotion admits parent, in its first run or in the run its suspended claim served, and starts
// its architect; the rig holds that start at its hand-over (handoverHold, over the first
// admission's task where the claim holds one), so the task the claim then holds is the delivery of
// that start and not the task of the first admission (heldStartTask), while the record names
// root, admitted, as resting on parent (restsOn). Parent's architect registers parent's own gate on
// its approval, as step 6 does, so that root plans and parent stands where the first case's parent
// stands.
func (r *personHandoverRig) openWhileWaiting(held *outboxHold, grant string, root, parent scratchIssue, approval scratchReview, reason string,
	free scratchIssue, suspended bool,
) {
	t := r.t
	t.Helper()
	held.hold(parent.Key, record.OutboxKindNotice)
	r.registerBasis(grant, root, 1, parent, approval.Version, reason)
	settled(t, r.d, "open the spec step of "+root.Key+" on the basis while "+parent.Key+" waits in the line", func(s api.State) bool {
		return stepOf(s, root.Key).Status == api.GatedStepOpenOnBasis && slices.Contains(s.Admission.Waiting, parent.Key)
	})
	if got := r.record(root.Key).Phase; got != phase.Admitted {
		t.Fatalf("%s stands at %s once its step opened on the approval of %s, which waits in the line, want admitted: it waits for %s's own gate (R19)",
			root.Key, got, parent.Key, parent.Key)
	}
	resting := r.notices(parent.Key, "resting-root")
	if len(resting) != 1 || resting[0].Version != approval.Version || resting[0].Ref != "dispatch://"+parent.Key+"/spec" {
		t.Fatalf("the resting-root rows queued for %s's architect while it waits in the line = %+v, want one on version %d of dispatch://%s/spec",
			parent.Key, resting, approval.Version, parent.Key)
	}
	r.toldResting(root.Key, parent.Key, "opened")
	held.release(parent.Key)
	architect := r.architectToken(parent.Key)
	// generation is the run the admission a slot brings starts: parent's first, or, where parent came
	// back with its architect's claim suspended, the run that claim served, which the person's
	// backlog and todo before parent had a child leave as it was. stale is the task that claim
	// still holds from parent's first admission, which the held start's task replaces.
	generation, stale := uint64(1), ""
	if suspended {
		testwait.Eventually(t, "the outbox to try the resting-root row of "+parent.Key, func() bool { return r.restingAttempts(parent.Key) > 0 })
		suspendedClaim := r.d.claim(architect)
		if rows := r.notices(parent.Key, "resting-root"); len(rows) != 1 || suspendedClaim.State != string(supervise.StateSuspended) {
			t.Fatalf("after the outbox tried it, the resting-root rows of %s = %+v with its architect claim %s, want the row waiting for that suspended claim",
				parent.Key, rows, suspendedClaim.State)
		}
		t.Logf("the resting-root row of %s waits for its suspended architect claim", parent.Key)
		generation, stale = r.record(parent.Key).Generation, r.storedTask(architect).ID
	} else {
		if slices.ContainsFunc(r.d.claims(), func(c api.OperatorClaim) bool { return c.Token == architect }) {
			t.Fatalf("the daemon lists an architect claim of %s while %s waits in the line for its first slot, want none", parent.Key, parent.Key)
		}
		if rows := r.notices(parent.Key, "resting-root"); len(rows) != 1 {
			t.Fatalf("the resting-root rows of %s with no architect claim of it = %+v, want the one the registration queued", parent.Key, rows)
		}
		t.Logf("the resting-root row of %s stands queued with no architect claim of %s to reach", parent.Key, parent.Key)
	}
	launched := r.launches(string(architect))
	r.handovers.holdOver(parent.Key, generation, stale)
	r.setStatus(free.Key, "done")
	parentGrant := r.admitted(parent.Key, launched)
	started := r.heldStartTask(parent.Key)
	r.restsOn(parent.Key, root.Key, phase.Admitted)
	if rows := r.notices(parent.Key, "resting-root"); len(rows) != 1 {
		t.Fatalf("the resting-root rows of %s at its architect's start = %+v, want the one the registration queued", parent.Key, rows)
	}
	t.Logf("a slot admitted %s, whose architect holds its start task %s of generation %d while %s rests on it, admitted",
		parent.Key, started.ID, started.Generation, root.Key)
	r.registerApprovedGate(parent.Key, parent.PrimaryArtifactID, approval.Version, parentGrant)
}

// restingAttempts is how many times the outbox has tried the resting-root rows of key it still holds.
func (r *personHandoverRig) restingAttempts(key string) int {
	r.t.Helper()
	var attempts int
	if err := r.pool.QueryRow(r.t.Context(), `select coalesce(sum(attempts), 0) from outbox where kind = $1 and issue = $2 and payload->>'kind' = 'resting-root'`,
		string(record.OutboxKindNotice), key).Scan(&attempts); err != nil {
		r.t.Fatalf("read the attempts of the resting-root rows of %s: %v", key, err)
	}
	return attempts
}

// approvedByNobody fails unless no record says a person approved root's own document: no notice
// written for root or for parent refers to root's own document, the reference of every notice
// that tells a decision on it; no role message was written for root, the one holder of root's
// tree in these cases, since the first registration of a step moves no standing gate
// (classify.StandingGate); and, where a person approved an older version ownApproval, the state
// serves it as the approval of no step and no notice written for root carries its version. It
// reads no spec row: that root's row records no person's approval of the version it stands open
// at is a precondition openedOnBasis already met (openOnBasisRow). The notices and the message on
// root are written from these records, so the proof reads them and not their words. The notices
// of each issue are read once, as they were written (writtenNotices), whatever the outbox did with
// their rows since.
func (r *personHandoverRig) approvedByNobody(root, parent scratchIssue, ownApproval int, state api.State) {
	t := r.t
	t.Helper()
	own := "dispatch://" + root.Key + "/spec"
	notices := map[string][]record.Notice{root.Key: writtenNotices(t, r.pool, root.Key, ""), parent.Key: writtenNotices(t, r.pool, parent.Key, "")}
	for _, key := range []string{root.Key, parent.Key} {
		for _, notice := range notices[key] {
			if notice.Ref == own {
				t.Fatalf("a %s notice written for %s refers to %s's own document: %+v", notice.Kind, key, root.Key, notice)
			}
		}
	}
	if written := outboxWrites(t, r.pool, root.Key, record.OutboxKindRoleMessage); written != 0 {
		t.Fatalf("%d role messages were written for %s, want none: the opening moved no standing gate", written, root.Key)
	}
	if ownApproval == 0 {
		t.Logf("no notice written for %s or %s refers to %s's own document, and no role message was written for %s", root.Key, parent.Key, root.Key, root.Key)
		return
	}
	issue := state.Issues[root.Key]
	served := []*int{}
	for _, step := range issue.GatedSteps {
		served = append(served, step.ApprovedVersion)
	}
	if issue.DesignGate != nil {
		served = append(served, issue.DesignGate.ApprovedVersion)
	}
	for _, version := range served {
		if version != nil && *version == ownApproval {
			t.Fatalf("the state serves version %d, the person's approval of %s, as the approval of a step: %+v", ownApproval, root.Key, issue)
		}
	}
	for _, notice := range notices[root.Key] {
		if notice.Version == ownApproval {
			t.Fatalf("a %s notice written for %s carries version %d, the person's earlier approval: %+v", notice.Kind, root.Key, ownApproval, notice)
		}
	}
	t.Logf("no notice written for %s or %s refers to %s's own document, no role message was written for %s, and neither the state nor a notice on %s names version %d, the person's earlier approval",
		root.Key, parent.Key, root.Key, root.Key, root.Key, ownApproval)
}

// callHold holds one call of the daemon's at a seam of its own until the test, which acts on
// Dispatch meanwhile, releases it: a register_gate call between its Dispatch reads and its fact
// (overrides.gateRegistrationRead, through hook, keyed by the issue), or a status write of
// set_status, release_children or rerun_child between the route's reading and its write
// (overrides.statusWriteRead, through statusWriteHook, keyed by statusWriteKey). It holds the next
// call of the key armed, and every other call passes at once.
type callHold struct {
	mu      sync.Mutex
	key     string
	reached chan struct{}
	release chan struct{}
}

// arm holds the next call of key: reached closes once the call is held, and release lets it go.
// The test's end releases it too, before the daemon stops, so a test that fails while it holds a
// call leaves no route waiting.
func (h *callHold) arm(t *testing.T, key string) (<-chan struct{}, func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.key, h.reached, h.release = key, make(chan struct{}), make(chan struct{})
	release := h.release
	var once sync.Once
	let := func() { once.Do(func() { close(release) }) }
	t.Cleanup(let)
	return h.reached, let
}

// hook holds the call of key when key is armed, until the test releases it or ctx ends.
func (h *callHold) hook(ctx context.Context, key string) {
	h.mu.Lock()
	if h.key == "" || h.key != key {
		h.mu.Unlock()
		return
	}
	reached, release := h.reached, h.release
	h.key = ""
	h.mu.Unlock()
	close(reached)
	select {
	case <-release:
	case <-ctx.Done():
	}
}

// statusWriteHook is hook for the status write of route on issue, keyed by statusWriteKey.
func (h *callHold) statusWriteHook(ctx context.Context, route, issue string) {
	h.hook(ctx, statusWriteKey(route, issue))
}

// statusWriteKey is the key callHold holds the status write of route on issue by.
func statusWriteKey(route, issue string) string { return route + " " + issue }

// outboxHold holds the outbox rows of one kind of an issue (overrides.holdOutbox) until the proof
// releases them.
type outboxHold struct {
	mu   sync.Mutex
	held map[string]record.OutboxKind
}

func (h *outboxHold) hold(issue string, kind record.OutboxKind) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.held == nil {
		h.held = map[string]record.OutboxKind{}
	}
	h.held[issue] = kind
}

func (h *outboxHold) release(issue string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.held, issue)
}

func (h *outboxHold) holds(row record.OutboxRow) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	kind, held := h.held[row.Issue]
	return held && kind == row.Kind
}

// consumerDrop drops the one fact the Dispatch consumer delivers that the proof armed it for
// (overrides.dropConsumedEvent), and counts what it dropped.
type consumerDrop struct {
	mu      sync.Mutex
	want    func(intake.Fact) bool
	dropped int
}

func (d *consumerDrop) arm(want func(intake.Fact) bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.want = want
}

func (d *consumerDrop) drops(fact intake.Fact) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.want == nil || !d.want(fact) {
		return false
	}
	d.want = nil
	d.dropped++
	return true
}

func (d *consumerDrop) count() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.dropped
}

// insertParagraph is the edit that appends one paragraph to a document: a new version that changes
// no block.
func insertParagraph(text string) map[string]string {
	return insertAtEnd(text + "\n")
}

// insertAtEnd is the edit that appends markdown, as written, to the end of a document.
func insertAtEnd(markdown string) map[string]string {
	return map[string]string{"op": "insert", "after": "end", "markdown": markdown}
}

// k1 (dispatch://INFRA-3320, R1, R2, R4 and R8). A root R that ran as a tree of its own, set under
// P, whose primary document marks P1 to P3 and a person approved at its latest version, registers
// its spec step on that approval: the step opens at the registration, R plans, nobody is asked,
// and every reader names the basis and no person's approval of R's own document. The cap is 8, so
// that each run's R and P hold a slot of their own.
//
//  1. R is labelled, set todo and admitted, and its architect launched: R ran as a root.
//  2. P, marking P1 to P3, is approved by the person at its latest version, labelled and admitted.
//  3. P is set as R's parent: R18's reparented notice to R's architect and to P's names R1's path
//     (linkUnder). R's Verification document's one check serves P2.
//  4. The negative control: P gains a version the person has not approved, and R's registration
//     on it is refused BASIS_NOT_APPROVED; R's step stays unregistered, R stays admitted, and R
//     holds no new message. The person approves that version.
//  5. R's architect registers on P's approved version with a reason. The call is held after its
//     Dispatch reads (callHold): R's step is still unregistered and no fact applied. Its
//     gate seed is held as well (outboxHold). Released, the call answers 200 and the step opens
//     before its seed runs, while R stays admitted: R stands under P in Legion's work, so it
//     waits for P's own gate too (R19 of dispatch://INFRA-3320), which P's architect has not
//     registered yet. Registered before R's step, P's open gate would start R's first phase at
//     once, since R holds no step of its own until it registers one.
//  6. P's architect registers P's own gate, open on the person's approval.
//  7. R plans, nobody is asked, the design-approved notice names P's document and version, one
//     message on R records the opening whole, the state and R's record name the basis, the view
//     fact reads P, which each phase task of R is written from, R's catch-up names the basis, P's
//     architect is told once that R rests on it (the daemon's record of that telling), P's
//     catch-up lists P in Legion's work while the record names R resting on P, P's first phase
//     waits while R is open, and no notice queued on R or on P and no role message of R's tree
//     says a person approved R's document. The seed then runs and leaves the step open.
//  8. R is taken to done: P's architect is told again, and P's first phase starts.
//  9. The repeats, each read as steps 7 and 8 read the first case (readAncestorOpening): P's
//     approval carried by Dispatch in the person's name; P labelled and set todo while the
//     project stands at its cap, so that P waits in the line for its first slot and no architect
//     of P runs (waitInLine), twice: with no architect claim of P, where the resting-root row
//     R's registration queues for P has no claim to reach, and with P a root that came back,
//     admitted and stopped on the backlog before its todo, where the row waits for P's suspended
//     architect claim; in each, a slot then admits P, whose architect then holds the task of the
//     start that admission brings while the record names R as resting on P (openWhileWaiting); and R
//     holding the person's approval of v2 of its own document while at v4, where no reader names
//     v2: not the state, the message, a notice queued on R or a role message of its tree.
//
// Where the rig reaches no phase — the implementer's, the tester's and the reviewer's tasks, the
// production check's task, the merger's start — the workflow and record tests do:
// TestEveryPhaseTaskOfAViewNamesTheAncestorsRequirements and
// TestTheProductionCheckTaskOfAViewNamesTheAncestorsRequirements (internal/workflow), and
// TestABasisOpeningTakesTheRegistrationsMomentInTheLine (internal/record: GateOpen, the tree's gate
// and its first opening, which the merger's start reads, and TreeGate.OpenedAt). A caller below
// entry 20261125161152 (gate-basis) is TestACallerBelowTheGateBasisContractIsServedNoTreeRunsAndNoStepOnABasis
// (internal/api): the rig runs no pod and no caller of it states a contract below this daemon's
// own, so no caller here is narrowed.
//
// Dispatch's parent status rule (R24 of dispatch://INFRA-3320) is on, and every step keeps it as
// a person would: each P is in work before R is linked under it, and a P stopped on the backlog is
// stopped before it has a child.
func TestBasisGateOpensOnAnAncestorApproval(t *testing.T) {
	// Not parallel: the scratch-Dispatch rig holds its boot (1 min), Dispatch's readiness (2 min) and each reply (10 s) to fixed spans, which rigs beside it can push it past; its five callers already parallel carry that risk until the rig waits on the events instead (#5735).
	pause, held := &callHold{}, &outboxHold{}
	r := newPersonHandoverRig(t, 8)
	r.tune = func(o *overrides) {
		o.gateRegistrationRead = pause.hook
		o.holdOutbox = held.holds
	}
	r.boot()
	// The record of what the daemon writes to the outbox (approvedByNobody's reads) starts here,
	// before any issue of the proof exists.
	recordOutboxWrites(t, r.pool)
	labelled := map[string]any{"labels": []string{"legion"}}
	parentOf := func(title string, extra string) map[string]any {
		return map[string]any{"labels": []string{"legion"}, "spec": requirementsMarkdown(title, "p1", "p2", "p3") + extra}
	}
	reason := basisReasonOf(400)

	// 1. R runs as a root of its own.
	root := r.create(asSession, "Ledger export rewrite", labelled)
	rootGrant := r.admit(root.Key)

	// 2. P, approved by the person at its latest version, labelled and admitted. A session labels
	// it and the person approves it in triage, so neither act is a person's handover.
	parent := r.create(asSession, "Quarterly billing overhaul", parentOf("Billing", ""))
	linked := r.approve(parent.PrimaryArtifactID)
	parentGrant := r.admit(parent.Key)

	// 3. P is set as R's parent, which R18's reparented notice tells R's architect and P's, and R's
	// one check serves P2.
	r.linkUnder(root, parent, true, linked.Version)
	p2 := specBlock(parent.Key, "p2")
	r.writeDocument(root.Key, "verification.md", checksMarkdown(verificationCheck{id: "k1", serves: []string{p2}}))

	// 4. The negative control: P's latest version is one the person has not approved.
	stale := r.editDocument(parent.PrimaryArtifactID, insertParagraph("A later paragraph nobody approved."))
	r.quiet(root.Key, parent.Key)
	messages := len(r.messages(root.Key))
	status, refusal := r.gateCall(basisCall(rootGrant(), root, 1, parent.PrimaryArtifactID, stale, reason))
	if status != http.StatusConflict || refusal.Code != "BASIS_NOT_APPROVED" ||
		!strings.Contains(refusal.Error, fmt.Sprintf("an approval of version %d by user:smoke, older than its latest version %d", stale-1, stale)) {
		t.Fatalf("R's registration on P's unapproved version %d = %d %+v, want 409 BASIS_NOT_APPROVED naming the older approval", stale, status, refusal)
	}
	state, body := settled(t, r.d, "answer its state after the refusal", func(api.State) bool { return true })
	if step := stepOf(state, root.Key); step.Status != api.GatedStepUnregistered || state.Issues[root.Key].Phase != phase.Admitted {
		t.Fatalf("after the refusal %s stands at %s with its spec step %+v, want admitted and unregistered\nstate %s", root.Key, state.Issues[root.Key].Phase, step, body)
	}
	if facts, now := r.gateFacts(root.Key), len(r.messages(root.Key)); facts != 0 || now != messages {
		t.Fatalf("the refusal applied %d gate facts and left %d messages on %s (was %d), want none and no new message", facts, now, root.Key, messages)
	}
	t.Logf("the negative control: %s's registration on %s's unapproved version %d was refused %s: %s", root.Key, parent.Key, stale, refusal.Code, refusal.Error)
	approval := r.approve(parent.PrimaryArtifactID)

	// 5. R's registration on P's approved version, held after its reads, its gate seed held.
	held.hold(root.Key, record.OutboxKindGateSeed)
	reached, release := pause.arm(t, root.Key)
	answered := sendHeld(t, r.d, "/legion/v1/gates/register", basisCall(rootGrant(), root, 1, parent.PrimaryArtifactID, approval.Version, reason))
	select {
	case <-reached:
	case answer := <-answered:
		t.Fatalf("the registration answered %d %s before it was held: %v", answer.status, answer.body, answer.err)
	case <-time.After(time.Minute):
		t.Fatal("the registration was never held after its Dispatch reads")
	}
	state, body = settled(t, r.d, "answer its state while the registration is held", func(api.State) bool { return true })
	if step := stepOf(state, root.Key); step.Status != api.GatedStepUnregistered || r.gateFacts(root.Key) != 0 {
		t.Fatalf("while the registration is held after its reads, %s's spec step = %+v with %d gate facts, want unregistered and none\nstate %s",
			root.Key, step, r.gateFacts(root.Key), body)
	}
	release()
	var answer routeAnswer
	select {
	case answer = <-answered:
	case <-time.After(time.Minute):
		t.Fatal("the released registration never answered")
	}
	if answer.err != nil || answer.status != http.StatusOK {
		t.Fatalf("R's registration on P's approved version %d = %d %s (%v), want 200", approval.Version, answer.status, answer.body, answer.err)
	}
	state, body = settled(t, r.d, "open the spec step of "+root.Key+" on the basis while P's own gate is unregistered", func(s api.State) bool {
		return stepOf(s, root.Key).Status == api.GatedStepOpenOnBasis
	})
	if got := state.Issues[root.Key].Phase; got != phase.Admitted {
		t.Fatalf("%s stands at %s once its step opened on %s's approval, want admitted: it waits for %s's own gate, which is unregistered (R19)\nstate %s",
			root.Key, got, parent.Key, parent.Key, body)
	}

	// 6. P's architect registers P's own gate, which starts R's first phase.
	r.registerApprovedGate(parent.Key, parent.PrimaryArtifactID, approval.Version, parentGrant)

	// 7 and 8. What the opening reads, its seed held until every read of the open root is made, and
	// R taken to done.
	r.readAncestorOpening(ancestorOpening{root: root, parent: parent, rootVersion: 1, approval: approval, reason: reason,
		whileOpen: func() {
			if seeds := r.outboxCount(root.Key, record.OutboxKindGateSeed); seeds == 0 {
				t.Fatalf("no gate seed of %s is held in the outbox; the opening was to be read before the seed ran", root.Key)
			}
			held.release(root.Key)
			testwait.Eventually(t, "the held gate seed of "+root.Key+" to run", func() bool {
				return r.outboxCount(root.Key, record.OutboxKindGateSeed) == 0
			})
			settled(t, r.d, "keep the spec step of "+root.Key+" open on the basis after its gate seed ran", func(s api.State) bool {
				return stepOf(s, root.Key).Status == api.GatedStepOpenOnBasis
			})
			t.Logf("%s's gate seed ran after the opening and left the step open on %s's approval", root.Key, parent.Key)
		}})

	// 9a. P's approval carried by Dispatch in the person's name.
	carriedRoot := r.create(asSession, "Harbor crane scheduler", labelled)
	carriedGrant := r.admit(carriedRoot.Key)
	carriedParent := r.create(asSession, "Shipping manifest platform", parentOf("Shipping", personHandoverBlock))
	ask := r.blockAsk(carriedParent.Key, "wave")
	before := r.approve(carriedParent.PrimaryArtifactID)
	r.answerBlock(ask, personHandoverAnswer)
	carried := r.carriedReview(carriedParent.PrimaryArtifactID, before.Version)
	carriedParentGrant := r.admit(carriedParent.Key)
	r.linkUnder(carriedRoot, carriedParent, true, carried.Version)
	r.writeDocument(carriedRoot.Key, "verification.md", checksMarkdown(verificationCheck{id: "k1", serves: []string{specBlock(carriedParent.Key, "p2")}}))
	// R registers before P's architect registers P's gate, as in steps 5 and 6: R holds no step of
	// its own until it registers one, so P's open gate would start it first (R19). R's first
	// phase then starts at P's registration, a later phase entry of the run its opening's notices
	// were queued in, which they are delivered at all the same (the architect's ruling of
	// 2026-11-21 on dispatch://INFRA-3320): the reads find them as production delivers them.
	r.registerBasis(carriedGrant(), carriedRoot, 1, carriedParent, carried.Version, reason)
	r.registerApprovedGate(carriedParent.Key, carriedParent.PrimaryArtifactID, carried.Version, carriedParentGrant)
	t.Logf("Dispatch carried the person's approval of version %d of %s to version %d, and %s registered on it", before.Version, carriedParent.Key, carried.Version, carriedRoot.Key)
	r.readAncestorOpening(ancestorOpening{root: carriedRoot, parent: carriedParent, rootVersion: 1, approval: carried, reason: reason})

	// 9b. P labelled and set todo while the project stands at its cap, so that P waits in the line
	// for its first slot: no architect claim of P stands for the resting-root row R's registration
	// queues for P to reach, and at P's admission its architect holds the start task of P's first
	// generation while the record names R as resting on P.
	waitingRoot := r.create(asSession, "Glacier telemetry probe", labelled)
	waitingGrant := r.admit(waitingRoot.Key)
	waitingParent := r.create(asSession, "Arctic sensor network", parentOf("Sensors", ""))
	waitingApproval := r.approve(waitingParent.PrimaryArtifactID)
	fillers := r.waitInLine(waitingParent.Key, "Tide gauge recorder", "Orchard frost alarm", "Bakery oven scheduler", "Museum humidity log",
		"Stadium ticket kiosk", "Ferry timetable sync", "Library return chute", "Dairy cooler monitor")
	r.linkUnder(waitingRoot, waitingParent, false, 0)
	r.writeDocument(waitingRoot.Key, "verification.md", checksMarkdown(verificationCheck{id: "k1", serves: []string{specBlock(waitingParent.Key, "p2")}}))
	r.openWhileWaiting(held, waitingGrant(), waitingRoot, waitingParent, waitingApproval, reason, fillers[0], false)
	r.readAncestorOpening(ancestorOpening{root: waitingRoot, parent: waitingParent, rootVersion: 1, approval: waitingApproval, reason: reason})
	// The roots that filled the cap are done, so the next case's roots take slots of their own.
	for _, filler := range fillers[1:] {
		r.setStatus(filler.Key, "done")
	}

	// 9b again, with P a root that came back: admitted, stopped by the person's backlog before it
	// has a child, and set todo again at the cap, its architect claim suspended. The row waits for
	// that claim, and at P's resume its architect holds the task of the start the resume brings, in
	// place of the first admission's, while the record names R as resting on P.
	backRoot := r.create(asSession, "Tundra soil sampler", labelled)
	backGrant := r.admit(backRoot.Key)
	backParent := r.create(asSession, "Permafrost drilling expedition", parentOf("Drilling", ""))
	backApproval := r.approve(backParent.PrimaryArtifactID)
	r.admit(backParent.Key)
	r.setStatus(backParent.Key, "backlog")
	settled(t, r.d, "stop "+backParent.Key+" on the person's backlog", func(s api.State) bool {
		return !slices.Contains(s.Admission.Active, backParent.Key) && s.Issues[backParent.Key].Status == "backlog"
	})
	testwait.Eventually(t, "the architect claim of "+backParent.Key+" to be suspended", func() bool {
		return r.d.claim(r.architectToken(backParent.Key)).State == string(supervise.StateSuspended)
	})
	fillers = r.waitInLine(backParent.Key, "River flow meter", "Vineyard drone mapper", "Pharmacy refill queue", "Theatre lighting desk",
		"Quarry blast logger", "Clinic waiting board", "Garage door opener", "Bicycle dock counter")
	r.linkUnder(backRoot, backParent, true, backApproval.Version)
	r.writeDocument(backRoot.Key, "verification.md", checksMarkdown(verificationCheck{id: "k1", serves: []string{specBlock(backParent.Key, "p2")}}))
	r.openWhileWaiting(held, backGrant(), backRoot, backParent, backApproval, reason, fillers[0], true)
	r.readAncestorOpening(ancestorOpening{root: backRoot, parent: backParent, rootVersion: 1, approval: backApproval, reason: reason})
	for _, filler := range fillers[1:] {
		r.setStatus(filler.Key, "done")
	}

	// 9c. R holding the person's approval of v2 of its own document while at v4.
	olderRoot := r.create(asSession, "Violin tuning assistant", labelled)
	olderGrant := r.admit(olderRoot.Key)
	second := r.editDocument(olderRoot.PrimaryArtifactID, insertParagraph("The assistant listens before it tunes."))
	if approved := r.approve(olderRoot.PrimaryArtifactID); approved.Version != second {
		t.Fatalf("the person approved %s's spec at version %d, want %d", olderRoot.Key, approved.Version, second)
	}
	r.editDocument(olderRoot.PrimaryArtifactID, insertParagraph("It tunes one string at a time."))
	fourth := r.editDocument(olderRoot.PrimaryArtifactID, insertParagraph("It stops when the string holds."))
	olderParent := r.create(asSession, "Orchestra rehearsal planner", parentOf("Rehearsals", ""))
	olderApproval := r.approve(olderParent.PrimaryArtifactID)
	olderParentGrant := r.admit(olderParent.Key)
	r.linkUnder(olderRoot, olderParent, true, olderApproval.Version)
	r.writeDocument(olderRoot.Key, "verification.md", checksMarkdown(verificationCheck{id: "k1", serves: []string{specBlock(olderParent.Key, "p2")}}))
	r.registerBasis(olderGrant(), olderRoot, fourth, olderParent, olderApproval.Version, reason)
	r.registerApprovedGate(olderParent.Key, olderParent.PrimaryArtifactID, olderApproval.Version, olderParentGrant)
	r.readAncestorOpening(ancestorOpening{root: olderRoot, parent: olderParent, rootVersion: fourth, approval: olderApproval, reason: reason,
		ownApproval: second})
	t.Logf("%s, holding the person's approval of version %d and at version %d, opened at %d on %s's approval, and no reader names version %d",
		olderRoot.Key, second, fourth, fourth, olderParent.Key, second)
}

// rootSnapshot is what a registration of root would change, as the daemon records it and Dispatch
// shows it: the record's phase, status, generation, view fact and Dispatch sequence, its gate rows,
// the gate facts applied for it, and the issue's sequence and status in Dispatch.
type rootSnapshot struct {
	phase          phase.Phase
	status         string
	generation     uint64
	viewOf         string
	lastSeq        int64
	gates          map[record.DesignStep]record.DesignGate
	gateFacts      int
	dispatchSeq    int64
	dispatchStatus string
}

func (r *personHandoverRig) snapshot(key string) rootSnapshot {
	r.t.Helper()
	recorded := r.record(key)
	shown := r.issue(key)
	return rootSnapshot{phase: recorded.Phase, status: recorded.Status, generation: recorded.Generation, viewOf: recorded.ViewOf,
		lastSeq: recorded.LastDispatchSeq, gates: r.gates(key), gateFacts: r.gateFacts(key), dispatchSeq: shown.LastSeq, dispatchStatus: shown.Status}
}

// basisCases are the two verdicts a case of k2 is held to on one root: refused, with its code and
// what its message names, recording nothing and leaving the root's record and Dispatch issue as
// they were; or opened, answering 200, with the step the registration left read by check.
type basisCases struct {
	r    *personHandoverRig
	root scratchIssue
}

// dispatchRowsDone waits until the outbox holds none of key's rows that read or write Dispatch for
// it: a status, a message an opening posts, the gate documents' publish, a gate seed's read and
// what it applies, a pending-basis or re-parent seed. Notices and role messages stay queued (the
// rig's Envoy answers nothing) and read nothing of Dispatch, so they are left out.
func (r *personHandoverRig) dispatchRowsDone(key string) {
	t := r.t
	t.Helper()
	testwait.Eventually(t, "the outbox to finish its Dispatch rows of "+key, func() bool {
		var rows int
		if err := r.pool.QueryRow(t.Context(), `select count(*) from outbox where issue = $1 and kind = any($2)`, key,
			[]string{string(record.OutboxKindDispatchStatus), string(record.OutboxKindDispatchMessage), string(record.OutboxKindDesignGatesPublish),
				string(record.OutboxKindGateSeed), string(record.OutboxKindPendingBasisSeed), string(record.OutboxKindReparentSeed)}).Scan(&rows); err != nil {
			t.Fatalf("count the Dispatch rows of %s: %v", key, err)
		}
		return rows == 0
	})
}

func (c basisCases) refused(name string, call map[string]any, status int, code string, says ...string) {
	t := c.r.t
	t.Helper()
	// The daemon's own writes to Dispatch for the root run first, so nothing of them lands
	// between the two snapshots.
	c.r.dispatchRowsDone(c.root.Key)
	c.r.quiet(c.root.Key)
	before := c.r.snapshot(c.root.Key)
	got, failure := c.r.gateCall(call)
	if got != status || failure.Code != code {
		t.Fatalf("%s: the registration of %s = %d %+v, want %d %s", name, c.root.Key, got, failure, status, code)
	}
	for _, want := range says {
		if !strings.Contains(failure.Error, want) {
			t.Errorf("%s: the refusal %q does not name %q", name, failure.Error, want)
		}
	}
	if after := c.r.snapshot(c.root.Key); !reflect.DeepEqual(before, after) {
		t.Fatalf("%s: the refused registration changed %s: before %+v, after %+v", name, c.root.Key, before, after)
	}
	t.Logf("%s: refused %d %s: %s", name, got, failure.Code, failure.Error)
}

func (c basisCases) opens(name string, call map[string]any, check func(record.DesignGate) bool) record.DesignGate {
	t := c.r.t
	t.Helper()
	if got, failure := c.r.gateCall(call); got != http.StatusOK {
		t.Fatalf("%s: the registration of %s = %d %+v, want 200", name, c.root.Key, got, failure)
	}
	gate := c.r.gates(c.root.Key)[record.DesignStepSpec]
	if !record.GateOpen(gate) || !check(gate) {
		t.Fatalf("%s: the spec step of %s = %+v (basis %+v), want it open as the case says", name, c.root.Key, gate, gate.Basis)
	}
	t.Logf("%s: opened at version %d (basis %+v)", name, gate.LatestVersion, gate.Basis)
	return gate
}

// onBasis checks a step open on version of issue's primary document whose checks serve served,
// pinned to that version, where served names any.
func onBasis(issue string, version int, served ...string) func(record.DesignGate) bool {
	return func(gate record.DesignGate) bool {
		return gate.OnBasis() && gate.Basis.Issue == issue && gate.Basis.Version == version && (len(served) == 0 || slices.Equal(gate.Basis.Serves, served))
	}
}

// k2's rig half (dispatch://INFRA-3320, R1 and R2). The daemon opens a step on a basis only for a
// root that is a view on the nearest reviewed ancestor, on a person's approval of that ancestor's
// latest version, named in the call, where the ancestor carries legion and has not been accepted,
// for the latest version of a root's document whose newest review is no changes request and which
// has a Verification document beside it, with a reason inside its bound. Every case is the world
// k2's negative control names with that one case put in: P labelled, in progress and unrecorded,
// marking P1 to P3 and P:4 (whose id a reference percent-encodes) in its primary document, which
// the person approved at its latest version; R a root that ran, under P, with no requirement block
// and one check serving P2; and a reason of exactly 1,000 characters. Each refusal is its own code
// naming what Dispatch shows, and R's record and its Dispatch issue are as they were before the
// call; that world itself opens the step first, so each refusal comes from its case. A case that
// needs a check Dispatch refuses to write (CheckBlockPointers) is built as the verification file
// says: the check is written while R's parent is the issue it names, or before the named block of
// P is retyped or deleted in a version the person then approves.
//
// The cases the rig cannot build are the fake client's and the workflow's: an approval a session
// or Dispatch itself gave, and the criteria step, in TestBasisGateRefusals and
// TestTheCriteriaStepsBasisGateIsTheAncestorsVerificationDocument (internal/api); a check that
// serves a paragraph block of P's primary document, in TestBasisGateRefusals (internal/api); and
// R waiting on a person, in TestARegistrationOnABasisAnswersAWaitingRootAsItLeavesTheStep
// (internal/workflow). The rig reads the id Dispatch's live tree holds for a paragraph of P's
// approved version, which no stored version writes, and Dispatch refuses every write of R's
// Verification document whose check serves it, naming it a paragraph block, as it names an id no
// document holds as that (pmdoc.CheckBlockPointers). No route turns a typed block back into a
// paragraph or gives a paragraph an id its writer chose (a paragraph's id is minted, and a retype
// makes a typed block alone, pmdoc.RetypeBlock), so no check can come to name a paragraph the way
// kn comes to name a callout.
// P's live text after its approved version cannot be written on the rig, since every route of the
// scratch Dispatch that writes a document writes a version; the fake client holds it, in
// TestBasisGateRefusals and TestBasisGateOpenings (internal/api), where the view is judged at the
// approved version and not at the live text.
//
// Dispatch's parent status rule (R24 of dispatch://INFRA-3320) is on, and every step keeps it as a
// person would: each issue R is linked under is moved into work first. P on the backlog and P in
// icebox over R in work are worlds the rule refuses to write, which stand only before Dispatch's
// boot fix (R25) runs, so the fake client holds them, in TestBasisGateOpenings (internal/api). P set
// done over R in work is such a world too, and its one case reads it where Dispatch serves it:
// Dispatch boots again with the rule off for that case, and with it on once P is back in work, so
// its fix then finds nothing to change.
//
// The drop seam (overrides.dropConsumedEvent) is used once: the person's approval of R's latest
// version reaches the daemon as an event it drops, and the registration's own read carries that
// approval, opening the step on it and recording no basis.
func TestBasisGateRefusals(t *testing.T) {
	// Not parallel: the scratch-Dispatch rig holds its boot (1 min), Dispatch's readiness (2 min) and each reply (10 s) to fixed spans, which rigs beside it can push it past; its five callers already parallel carry that risk until the rig waits on the events instead (#5735).
	drop := &consumerDrop{}
	r := newPersonHandoverRig(t, 3)
	r.tune = func(o *overrides) { o.dropConsumedEvent = drop.drops }
	r.boot()
	// The record of what the daemon writes to the outbox (openingTold's reads) starts here, before
	// any issue of the proof exists.
	recordOutboxWrites(t, r.pool)
	labelled := map[string]any{"labels": []string{"legion"}}

	// R, a root that ran.
	root := r.create(asSession, "Lighthouse beacon controller", labelled)
	grant := r.admit(root.Key)

	// P: labelled by a session and in progress, so the daemon records nothing of it; its primary
	// document at version 2 marks P1 to P3, P:4, PN and PGONE, and the person approved it. Its
	// Verification document serves its own P1, and its decisions document marks D1.
	parent := r.create(asSession, "Coastal navigation program", map[string]any{"labels": []string{"legion"},
		"spec": requirementsMarkdown("Navigation", "p1", "p2", "p3", "p:4", "pn", "pgone")})
	r.setStatus(parent.Key, "in_progress")
	r.writeDocument(parent.Key, "decisions.md", requirementsMarkdown("Decisions", "d1"))
	parentVerification := r.writeDocument(parent.Key, "verification.md", checksMarkdown(verificationCheck{id: "pk1", serves: []string{specBlock(parent.Key, "p1")}}))
	r.editDocument(parent.PrimaryArtifactID, insertParagraph("The program keeps its old charts."))
	pv := r.approve(parent.PrimaryArtifactID).Version

	// S, R's sibling under P, marking S1.
	sibling := r.create(asPerson, "Tidal gauge calibration", map[string]any{"parent": parent.Key, "spec": requirementsMarkdown("Gauges", "s1")})

	// R under P, its one check serving P2.
	r.patch(root.Key, asPerson, map[string]any{"parent": parent.Key})
	p2 := specBlock(parent.Key, "p2")
	onlyP2 := checksMarkdown(verificationCheck{id: "k1", serves: []string{p2}})
	r.writeDocument(root.Key, "verification.md", onlyP2)
	rv := 1
	reason := basisReasonOf(1000)
	call := func() map[string]any { return basisCall(grant(), root, rv, parent.PrimaryArtifactID, pv, reason) }
	cases := basisCases{r: r, root: root}
	pinned := func(id string) string { return fmt.Sprintf("%s@v%d", specBlock(parent.Key, id), pv) }

	// The case taken away: the world itself opens the step.
	cases.opens("the world with its case taken away, a reason of 1,000 characters", call(), onBasis(parent.Key, pv, pinned("p2")))
	r.oneBasisMessage(root.Key)

	// The call.
	cases.refused("no reason", with(call(), "reason", nil), http.StatusBadRequest, "BASIS_INCOMPLETE", "leaves out reason")
	cases.refused("a reason of 1,001 characters", with(call(), "reason", basisReasonOf(1001)), http.StatusBadRequest, "REASON_INVALID", "1001 characters", "1 to 1000")
	cases.refused("a reason holding a decision block", with(call(), "reason", "The checks serve P2.\n\n"+personHandoverBlock), http.StatusBadRequest,
		"REASON_HOLDS_DECISION_BLOCK", "holds a decision block")

	// The chain and the ancestor's document.
	cases.refused("a sibling's document", with(with(call(), "basisArtifactId", sibling.PrimaryArtifactID), "basisVersion", 1), http.StatusConflict,
		"BASIS_NOT_ON_CHAIN", sibling.PrimaryArtifactID, "on "+sibling.Key, root.Key+" under "+parent.Key)
	cases.refused("P's Verification document for the spec step", with(with(call(), "basisArtifactId", parentVerification), "basisVersion", 1), http.StatusConflict,
		"GATE_STEP_DOCUMENT_MISMATCH", parentVerification, "spec step's document of "+parent.Key)
	cases.refused("a version other than P's approved one", with(call(), "basisVersion", pv-1), http.StatusConflict,
		"BASIS_VERSION_MISMATCH", fmt.Sprintf("approved at its latest version %d", pv), fmt.Sprintf("names version %d", pv-1))

	// P's reviews.
	r.requestChanges(parent.PrimaryArtifactID, "Drop P3.")
	cases.refused("P's latest review a changes request", call(), http.StatusConflict, "BASIS_NOT_APPROVED",
		fmt.Sprintf("a changes request on version %d by user:smoke", pv))
	r.approve(parent.PrimaryArtifactID)
	newer := r.editDocument(parent.PrimaryArtifactID, insertParagraph("The charts move to the new datum."))
	cases.refused("the person's approval of a version older than P's latest", with(call(), "basisVersion", newer), http.StatusConflict, "BASIS_NOT_APPROVED",
		fmt.Sprintf("an approval of version %d by user:smoke, older than its latest version %d", pv, newer))
	pv = r.approve(parent.PrimaryArtifactID).Version

	// R's own documents.
	rv = r.editDocument(root.PrimaryArtifactID, insertAtEnd(":::requirement{#r1}\n**R1.** The beacon's own requirement.\n:::\n"))
	cases.refused("R's primary document holding a requirement block", call(), http.StatusConflict, "VIEW_HOLDS_REQUIREMENT",
		root.Key+"'s primary document", "holds requirement block r1")
	cases.refused("a version of R's document below its latest", with(call(), "version", rv-1), http.StatusConflict, "ROOT_VERSION_NOT_LATEST",
		fmt.Sprintf("at version %d, and the call names version %d", rv, rv-1))
	rv = r.editDocument(root.PrimaryArtifactID, map[string]string{"op": "delete", "block": "r1"})
	rv = r.editDocument(root.PrimaryArtifactID, insertAtEnd(fmt.Sprintf(":::check{#ks serves=\"%s\" surface=\"api\"}\nA check in the spec.\n:::\n", p2)))
	cases.refused("a check block in R's primary document that serves P2", call(), http.StatusConflict, "VIEW_CHECK_OUTSIDE_VERIFICATION",
		root.Key+"'s primary document", "holds check block ks")
	rv = r.editDocument(root.PrimaryArtifactID, map[string]string{"op": "delete", "block": "ks"})
	r.writeDocument(root.Key, "decisions.md", requirementsMarkdown("Decisions", "rd1"))
	cases.refused("a requirement block in R's decisions document", call(), http.StatusConflict, "VIEW_HOLDS_REQUIREMENT",
		root.Key+"'s decisions document", "holds requirement block rd1")
	r.writeDocument(root.Key, "decisions.md", "# Decisions\n\nNone yet.\n")
	r.writeDocument(root.Key, "verification.md", onlyP2+":::requirement{#rv1}\n**RV1.** The beacon's own requirement.\n:::\n")
	cases.refused("a requirement block in R's Verification document", call(), http.StatusConflict, "VIEW_HOLDS_REQUIREMENT",
		root.Key+"'s Verification document", "holds requirement block rv1")
	r.writeDocument(root.Key, "verification.md", checksMarkdown(verificationCheck{id: "k1", serves: []string{p2}}, verificationCheck{id: "k2"}))
	cases.refused("a check of R that serves nothing", call(), http.StatusConflict, "VIEW_CHECK_SERVES_NOTHING", "check k2 of "+root.Key)

	// Checks Dispatch would refuse under P: S's requirement is written while R stands under S, which
	// the person moves into work first, as R24 asks of the parent of an issue in work.
	s1 := specBlock(sibling.Key, "s1")
	r.setStatus(sibling.Key, "in_progress")
	r.patch(root.Key, asPerson, map[string]any{"parent": sibling.Key})
	r.writeDocument(root.Key, "verification.md", checksMarkdown(verificationCheck{id: "k1", serves: []string{p2}}, verificationCheck{id: "k2", serves: []string{s1}}))
	r.patch(root.Key, asPerson, map[string]any{"parent": parent.Key})
	cases.refused("one check serving P2 and another serving only a requirement of S", call(), http.StatusConflict, "VIEW_SERVES_OUTSIDE_BASIS",
		"check k2", "serves "+s1)
	r.writeDocument(root.Key, "verification.md", checksMarkdown(verificationCheck{id: "k2", serves: []string{s1}}))
	cases.refused("a check of R that serves a requirement block of S", call(), http.StatusConflict, "VIEW_SERVES_OUTSIDE_BASIS", "check k2", "serves "+s1)

	// A block of P retyped and one deleted after R's checks named them, in a version the person
	// approved.
	pn, pgone := specBlock(parent.Key, "pn"), specBlock(parent.Key, "pgone")
	r.writeDocument(root.Key, "verification.md", checksMarkdown(verificationCheck{id: "k1", serves: []string{p2}}, verificationCheck{id: "kn", serves: []string{pn}},
		verificationCheck{id: "kg", serves: []string{pgone}}))
	r.editDocument(parent.PrimaryArtifactID, map[string]string{"op": "delete", "block": "pn"}, map[string]string{"op": "delete", "block": "pgone"},
		insertAtEnd(":::callout{#pn}\nA note that is no requirement.\n:::\n"))
	pv = r.approve(parent.PrimaryArtifactID).Version
	cases.refused("a check that serves a block of P's primary document that is no requirement", call(), http.StatusConflict, "VIEW_SERVES_OUTSIDE_BASIS",
		"check kn", "serves "+pn, fmt.Sprintf("at version %d (it marks p1, p2, p3, p:4): version %d holds pn as a callout block;", pv, pv))
	r.writeDocument(root.Key, "verification.md", checksMarkdown(verificationCheck{id: "k1", serves: []string{p2}}, verificationCheck{id: "kg", serves: []string{pgone}}))
	cases.refused("a check that serves a block id P's document does not hold", call(), http.StatusConflict, "VIEW_SERVES_OUTSIDE_BASIS",
		"check kg", "serves "+pgone, fmt.Sprintf("at version %d (it marks p1, p2, p3, p:4): version %d holds no typed block pgone (its typed blocks are its requirement blocks and callout pn)", pv, pv))
	// A paragraph of P: the one its first edit wrote, which every version the person approved since
	// holds. Its id is the one Dispatch's live tree minted for it, read from Dispatch, and no stored
	// version writes it. Dispatch refuses the check that serves it as a paragraph block, and the
	// check that serves an id P never held as a block no document holds, and either refusal leaves
	// R's Verification document as it was.
	paragraph := specBlock(parent.Key, r.paragraphID(parent.PrimaryArtifactID, "The program keeps its old charts."))
	r.refusedUpload(root.Key, "verification.md", checksMarkdown(verificationCheck{id: "k1", serves: []string{p2}}, verificationCheck{id: "kp", serves: []string{paragraph}}),
		fmt.Sprintf(`points at %s, a "paragraph" block; it points only at requirement`, paragraph))
	never := specBlock(parent.Key, "pnever")
	r.refusedUpload(root.Key, "verification.md", checksMarkdown(verificationCheck{id: "k1", serves: []string{p2}}, verificationCheck{id: "kp", serves: []string{never}}),
		fmt.Sprintf("points at %s, which no document holds", never))
	decided := "dispatch://" + parent.Key + "/artifact/decisions-md#b-d1"
	r.writeDocument(root.Key, "verification.md", checksMarkdown(verificationCheck{id: "k1", serves: []string{decided}}))
	cases.refused("a check that serves a requirement block of P's decisions document", call(), http.StatusConflict, "VIEW_SERVES_OUTSIDE_BASIS",
		"serves "+decided)

	// The checks that open.
	r.writeDocument(root.Key, "verification.md", checksMarkdown(verificationCheck{id: "k1", serves: []string{p2 + "@v1"}}))
	mark := r.markOpening(root.Key, root.Key, record.AudienceArchitect, "")
	cases.opens("a check whose serves names P2 pinned to another version", call(), onBasis(parent.Key, pv, pinned("p2")))
	// The step closed at R's later versions and this registration opened it again, which moves the
	// tree's standing gate: R's architect, the one holder of R's tree, is told the opening, by a
	// role message or by the task that carries the news a holder is owed (openingTold). What it is
	// told is written from R's spec row (gateOpenedMessage), which stands open at R's version rv on
	// version pv of P's document, which the person's approval stands for, with no person's approval
	// of rv (openOnBasisRow).
	if row := r.toldRow(root.Key, root.Key, record.AudienceArchitect, ""); !r.openingTold(mark) {
		t.Fatalf("the architect of %s was told no opening since the registration: told row %+v, mark %+v, role messages written %d",
			root.Key, row, mark, outboxWrites(t, r.pool, root.Key, record.OutboxKindRoleMessage))
	}
	r.openOnBasisRow(root, parent, rv, pv)
	r.writeDocument(root.Key, "verification.md", checksMarkdown(verificationCheck{id: "k1", serves: []string{specBlock(parent.Key, "p1"), specBlock(parent.Key, "p3")}}))
	cases.opens("a check that serves P1 and P3", call(), onBasis(parent.Key, pv, pinned("p1"), pinned("p3")))
	r.writeDocument(root.Key, "verification.md", checksMarkdown(verificationCheck{id: "k1", serves: []string{specBlock(parent.Key, "p:4")}}))
	cases.opens("a check whose serves names a block id that a reference percent-encodes", call(), onBasis(parent.Key, pv, pinned("p:4")))
	if pinned("p:4") != fmt.Sprintf("dispatch://%s/spec#b-p%%3A4@v%d", parent.Key, pv) {
		t.Fatalf("the reference to P:4 reads %s, want its id percent-encoded", pinned("p:4"))
	}
	r.writeDocument(root.Key, "verification.md", onlyP2)

	// R's own reviews. The person's approval of R's latest version reaches the daemon as an event
	// it drops, so the step stands on the basis until the registration reads that approval.
	// A gate seed still queued from the openings above would read that approval and apply it, so
	// they run first: the live event is then the approval's one carrier before the registration.
	r.dispatchRowsDone(root.Key)
	drop.arm(func(fact intake.Fact) bool {
		artifact, ok := fact.(intake.DispatchArtifact)
		return ok && artifact.ArtifactID == root.PrimaryArtifactID && artifact.Kind == intake.DispatchArtifactApproved
	})
	own := r.approve(root.PrimaryArtifactID)
	r.applied(r.newestEvent(root.Key, "artifact.approved", func(e scratchEvent) bool { return e.version() == own.Version }))
	if dropped := drop.count(); dropped != 1 {
		t.Fatalf("the consumer dropped %d facts, want the person's approval of %s's version %d", dropped, root.Key, own.Version)
	}
	if gate := r.gates(root.Key)[record.DesignStepSpec]; !gate.OnBasis() {
		t.Fatalf("after the dropped approval the spec step of %s = %+v, want it still open on the basis: no live event moved it", root.Key, gate)
	}
	cases.opens("R's latest version approved by the person, with a basis named as well", call(), func(gate record.DesignGate) bool {
		return gate.Basis == nil && gate.ApprovedVersion != nil && *gate.ApprovedVersion == rv
	})
	rv = r.editDocument(root.PrimaryArtifactID, insertParagraph("The beacon dims at dawn."))
	cases.opens("R holding the person's approval of an older version of its own document", call(), func(gate record.DesignGate) bool {
		kept := gate.ApprovedByPerson()
		return onBasis(parent.Key, pv, pinned("p2"))(gate) && kept != nil && kept.Version == rv-1 && *gate.ApprovedVersion == rv
	})
	r.requestChanges(root.PrimaryArtifactID, "Name the beacon's fallback.")
	cases.refused("a person's changes request as R's newest review", call(), http.StatusConflict, "ROOT_CHANGES_REQUESTED",
		fmt.Sprintf("changes request on version %d by user:smoke", rv))
	rv = r.editDocument(root.PrimaryArtifactID, insertParagraph("The beacon falls back to the old lamp."))
	r.requestApproval(root.PrimaryArtifactID, "The beacon names its fallback now.")
	cases.refused("a changes request on R's last version followed by a version with an open approval request", call(), http.StatusConflict,
		"ROOT_CHANGES_REQUESTED", fmt.Sprintf("changes request on version %d by user:smoke", rv-1), "whatever its approval shows")
	r.approve(root.PrimaryArtifactID)
	rv = r.editDocument(root.PrimaryArtifactID, insertParagraph("The old lamp is tested weekly."))
	cases.opens("a changes request on one version followed by the person's approval of the next, with R one past it", call(), func(gate record.DesignGate) bool {
		kept := gate.ApprovedByPerson()
		return onBasis(parent.Key, pv, pinned("p2"))(gate) && kept != nil && kept.Version == rv-1
	})

	// The chain: R under P under G, where only G is approved and marks requirements. The person
	// moves G and then P into work before R is linked under P, as R24 asks of the parents of an
	// issue in work. The person creates P under G, since Dispatch refuses a session that is no
	// architect of G's tree a create under it (DOCUMENT_WRITER_NOT_ARCHITECT).
	grandparent := r.create(asSession, "Maritime safety initiative", map[string]any{"labels": []string{"legion"}, "spec": requirementsMarkdown("Safety", "g1", "g2")})
	gv := r.approve(grandparent.PrimaryArtifactID).Version
	middle := r.create(asPerson, "Buoy maintenance roster", map[string]any{"labels": []string{"legion"}, "parent": grandparent.Key})
	r.setStatus(grandparent.Key, "in_progress")
	r.setStatus(middle.Key, "in_progress")
	chainRoot := r.create(asSession, "Foghorn volume limiter", labelled)
	chainGrant := r.admit(chainRoot.Key)
	r.patch(chainRoot.Key, asPerson, map[string]any{"parent": middle.Key})
	chain := basisCases{r: r, root: chainRoot}
	onG := func() map[string]any {
		return basisCall(chainGrant(), chainRoot, 1, grandparent.PrimaryArtifactID, gv, reason)
	}
	chain.refused("no Verification document on R", onG(), http.StatusConflict, "VIEW_NO_VERIFICATION", "no Verification document of "+chainRoot.Key)
	chain.refused("P's primary document when no review stands on it", basisCall(chainGrant(), chainRoot, 1, middle.PrimaryArtifactID, 1, reason),
		http.StatusConflict, "BASIS_NOT_APPROVED", "no review and no open approval request at its latest version 1")
	r.writeDocument(chainRoot.Key, "verification.md", "# Verification\n\nNo check yet.\n")
	chain.refused("R's Verification document holding no check", onG(), http.StatusConflict, "VIEW_NO_CHECK", "holds no check block")
	g1 := specBlock(grandparent.Key, "g1")
	r.writeDocument(chainRoot.Key, "verification.md", checksMarkdown(verificationCheck{id: "k1", serves: []string{g1}}))
	chain.opens("G's approval with P neither reviewed nor requested", onG(), onBasis(grandparent.Key, gv, fmt.Sprintf("%s@v%d", g1, gv)))
	r.requestApproval(middle.PrimaryArtifactID, "The roster is ready.")
	chain.refused("G's approval with only an open approval request on P", onG(), http.StatusConflict, "BASIS_NOT_NEAREST",
		middle.Key+" stands between "+chainRoot.Key+" and "+grandparent.Key, "open approval request")
	r.requestChanges(middle.PrimaryArtifactID, "Add the winter schedule.")
	chain.refused("G's approval with a review on P", onG(), http.StatusConflict, "BASIS_NOT_NEAREST",
		middle.Key+" stands between "+chainRoot.Key+" and "+grandparent.Key, "a changes request on version 1 by user:smoke")

	// The ancestor's status, each put back after its case. Every approval of P is applied first,
	// while P is in progress, so the person's todo below is the one handover of P.
	r.quiet(parent.Key)
	// P set todo while the project stands at its cap: the daemon records P a root waiting in the
	// line for its first slot, and P is still the nearest reviewed ancestor, labelled and not
	// accepted (R1).
	r.waitInLine(parent.Key, "Pier lantern rota", "Kelp farm sensor", "Ferry gangway lock")
	cases.opens("P set todo and waiting in the line for its first slot", call(), onBasis(parent.Key, pv))
	r.setStatus(parent.Key, "in_progress")
	r.patch(parent.Key, asPerson, map[string]any{"labels": []string{"waves"}})
	cases.refused("P without the legion label", call(), http.StatusConflict, "BASIS_NOT_IN_LEGION", parent.Key+" carries no \"legion\" label", "waves")
	r.addLabel(parent.Key, asSession, "legion")
	// P's acceptance on Dispatch ends the step R has open on its approval (workflow's endOpenOn,
	// read off the copy): each move is applied before its call, so the call's own refusal is what
	// the case compares R before and after.
	r.setStatus(parent.Key, "retro")
	r.quiet(parent.Key)
	cases.refused("P in Dispatch status retro", call(), http.StatusConflict, "BASIS_ACCEPTED", "Dispatch shows "+parent.Key+" retro")
	// Done over R in work is a world R24 refuses, read where Dispatch serves it with the rule off.
	r.dispatch.stop()
	r.dispatch.env = []string{parentStatusRule + "=off"}
	r.dispatch.start()
	r.setStatus(parent.Key, "done")
	r.quiet(parent.Key)
	cases.refused("P set done", call(), http.StatusConflict, "BASIS_ACCEPTED", "Dispatch shows "+parent.Key+" done")
	r.setStatus(parent.Key, "in_progress")
	r.quiet(parent.Key)
	r.dispatch.stop()
	r.dispatch.env = []string{parentStatusRule + "=on"}
	r.dispatch.start()
	r.editDocument(parent.PrimaryArtifactID, map[string]string{"op": "delete", "block": "p1"}, map[string]string{"op": "delete", "block": "p2"},
		map[string]string{"op": "delete", "block": "p3"}, map[string]string{"op": "delete", "block": "p:4"})
	pv = r.approve(parent.PrimaryArtifactID).Version
	cases.refused("P's primary document with no requirement block", call(), http.StatusConflict, "BASIS_NO_REQUIREMENTS",
		fmt.Sprintf("at version %d marks no requirement block", pv))
	// The daemon's record of P in merging, written as mergeClosesTheIssue writes one, once the
	// daemon has applied every event of P made so far: a close of P applied after the write
	// (the "P set done" case's) leaves the tree and writes P's record at done (workflow's leave),
	// so the case would read a P the daemon no longer records as accepted.
	r.quiet(parent.Key)
	putOutboxIssue(t, r.pool, record.NewStore(), record.Issue{Key: parent.Key, Repo: "acme/widgets", DefaultBranch: "main",
		GitHubRepo: "acme/widgets", Tree: parent.Key, Project: r.cfg.Project, Title: parent.Key, Phase: phase.Merging, Generation: 1,
		Status: "in_progress", DispatchStatus: "in_progress", HandedOver: true, Rank: "U"})
	cases.refused("P recorded by the daemon in merging", call(), http.StatusConflict, "BASIS_ACCEPTED", "the daemon records "+parent.Key+" in merging")
}

// paragraphID is the id Dispatch's live tree holds for the one paragraph of document whose text is
// text: the document's text read with its blocks (GET /api/v1/artifacts/{id}/text?blocks=true),
// each block listed with its byte range in the markdown of the same answer. Dispatch mints that id,
// and no stored version writes it. Any other answer than one such paragraph with an id fails the
// proof.
func (r *personHandoverRig) paragraphID(document, text string) string {
	t := r.t
	t.Helper()
	var read struct {
		Markdown string `json:"markdown"`
		Blocks   []struct {
			ID   string `json:"id"`
			Type string `json:"type"`
			From int    `json:"from"`
			To   int    `json:"to"`
		} `json:"blocks"`
	}
	dispatchCallAs(t, r.baseURL, http.MethodGet, "/api/v1/artifacts/"+document+"/text?blocks=true", nil, &read, asSession)
	var ids []string
	for _, block := range read.Blocks {
		if block.Type == "paragraph" && 0 <= block.From && block.From <= block.To && block.To <= len(read.Markdown) &&
			strings.TrimSpace(read.Markdown[block.From:block.To]) == text {
			ids = append(ids, block.ID)
		}
	}
	if len(ids) != 1 || ids[0] == "" {
		t.Fatalf("Dispatch's text read of %s lists the paragraphs %q holding %q, want one with an id; its blocks: %+v", document, ids, text, read.Blocks)
	}
	return ids[0]
}

// refusedUpload asks Dispatch to take content as key's document name, as writeDocument does, and
// requires the refusal Dispatch answers a block pointer it refuses with, 400 INVALID_MARKDOWN,
// whose error names says, with the document left at the version it stood at: the token its text
// read names after the call is the one it named before. Any other status or code fails the proof,
// another 4xx among them. It logs the refusal's status and code as Dispatch answered them, so a
// run shows what each refusal was.
func (r *personHandoverRig) refusedUpload(key, name, content, says string) {
	t := r.t
	t.Helper()
	token := r.documentToken(key, name)
	upload := map[string]any{"name": name, "content": content}
	if token != "" {
		upload["precondition"] = map[string]string{"document": token}
	}
	status, answer := dispatchAnswerAs(t, r.baseURL, http.MethodPost, "/api/v1/issues/"+key+"/artifacts", upload, asPerson)
	var refusal struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(answer, &refusal); err != nil || status != http.StatusBadRequest || refusal.Code != "INVALID_MARKDOWN" ||
		!strings.Contains(refusal.Error, says) {
		t.Fatalf("Dispatch answered the upload of %s to %s with %d %s, want %d INVALID_MARKDOWN whose error names %q",
			name, key, status, answer, http.StatusBadRequest, says)
	}
	if after := r.documentToken(key, name); after != token {
		t.Fatalf("the refused upload of %s moved %s's document from token %q to %q", name, key, token, after)
	}
	t.Logf("Dispatch refused %s on %s: status %d, code %s: %s", name, key, status, refusal.Code, refusal.Error)
}
