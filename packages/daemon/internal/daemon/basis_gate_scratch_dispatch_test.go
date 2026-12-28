package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const basisOpenedLine = "Design gate opened on an ancestor's approval."

func basisCall(grant string, root scratchIssue, version int, basis string, basisVersion int, reason string) map[string]any {
	return map[string]any{
		"grantId": grant, "issue": root.Key, "artifactId": root.PrimaryArtifactID, "version": version,
		"step": string(record.DesignStepSpec), "basisArtifactId": basis, "basisVersion": basisVersion, "reason": reason,
	}
}

func with(body map[string]any, key string, value any) map[string]any {
	if value == nil {
		delete(body, key)
		return body
	}
	body[key] = value
	return body
}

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

func (r *personHandoverRig) registerBasis(grant string, root scratchIssue, version int, parent scratchIssue, basisVersion int, reason string) {
	r.t.Helper()
	if status, refusal := r.gateCall(basisCall(grant, root, version, parent.PrimaryArtifactID, basisVersion, reason)); status != http.StatusOK {
		r.t.Fatalf("%s's registration at version %d on version %d of %s's document = %d %+v, want 200", root.Key, version, basisVersion, parent.Key, status, refusal)
	}
}

type routeAnswer struct {
	status int
	body   []byte
	err    error
}

func (a routeAnswer) refused(t *testing.T, what string, status int, code string) string {
	t.Helper()
	if a.err != nil {
		t.Fatalf("%s: %v", what, a.err)
	}
	return refusedAs(t, what, a.status, a.body, status, code)
}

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

func heldAfterReads(t *testing.T, reached <-chan struct{}, answered <-chan routeAnswer) {
	t.Helper()
	select {
	case <-reached:
	case answer := <-answered:
		if errors.Is(answer.err, context.DeadlineExceeded) {
			t.Fatalf("the registration was never held after its Dispatch reads before its request's bound (testwait.Context) ended: %v", answer.err)
		}
		t.Fatalf("the registration answered %d %s before it was held: %v", answer.status, answer.body, answer.err)
	}
}

func releasedAnswer(t *testing.T, answered <-chan routeAnswer) routeAnswer {
	t.Helper()
	answer := <-answered
	if errors.Is(answer.err, context.DeadlineExceeded) {
		t.Fatalf("the released registration never answered before its request's bound (testwait.Context) ended: %v", answer.err)
	}
	return answer
}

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

func stepOf(state api.State, key string) api.GatedStepView {
	for _, step := range state.Issues[key].GatedSteps {
		if step.Step == record.DesignStepSpec {
			return step
		}
	}
	return api.GatedStepView{}
}

func (r *personHandoverRig) gateFacts(key string) int {
	r.t.Helper()
	var count int
	if err := r.pool.QueryRow(r.t.Context(), `select count(*) from processed_events where source = 'api' and event_id like 'gate:' || $1 || ':%'`, key).
		Scan(&count); err != nil {
		r.t.Fatalf("count the gate facts of %s: %v", key, err)
	}
	return count
}

func (r *personHandoverRig) outboxCount(key string, kind record.OutboxKind) int {
	r.t.Helper()
	var count int
	if err := r.pool.QueryRow(r.t.Context(), `select count(*) from outbox where kind = $1 and issue = $2`, string(kind), key).Scan(&count); err != nil {
		r.t.Fatalf("count the %s rows of %s: %v", kind, key, err)
	}
	return count
}

func (r *personHandoverRig) waitPendingBasisSeeds(key, after string) {
	r.t.Helper()
	var seeds int
	if !testwait.Holds(testwait.Remaining(r.t), testwait.Poll, func() bool {
		seeds = r.outboxCount(key, record.OutboxKindPendingBasisSeed)
		return seeds == 0
	}) {
		r.t.Fatalf("the outbox still holds %d pending-basis seeds of %s after %s", seeds, key, after)
	}
}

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

func (r *personHandoverRig) basisMessages(key string) []string {
	r.t.Helper()
	var opened []string
	for _, body := range r.daemonPosts(key) {
		if first, _, _ := strings.Cut(body, "\n"); first == basisOpenedLine {
			opened = append(opened, body)
		}
	}
	return opened
}

func (r *personHandoverRig) oneBasisMessage(key string) string {
	t := r.t
	t.Helper()
	testwait.Eventually(t, "the daemon to post on "+key+" which approval opened its step", func() bool {
		return len(r.basisMessages(key)) > 0
	})
	opened := r.basisMessages(key)
	if len(opened) != 1 {
		t.Fatalf("%s holds %d comments opening %q, want one: %q", key, len(opened), basisOpenedLine, opened)
	}
	return opened[0]
}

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

const reparentToldLine = "workflow: a re-parented root that ran is told it stays its own tree"

func (r *personHandoverRig) linkUnder(root, parent scratchIssue, live bool, basisVersion int) {
	t := r.t
	t.Helper()
	posted := len(r.daemonPosts(root.Key))
	r.patch(root.Key, asPerson, map[string]any{"parent": parent.Key})
	if !live {
		r.quiet(root.Key)
		return
	}
	told := func(line map[string]any) bool { return line["issue"] == root.Key && line["parent"] == parent.Key }
	testwait.Eventually(t, "the daemon to tell "+root.Key+" and the architect of "+parent.Key+" that "+root.Key+" stays its own tree", func() bool {
		return len(r.daemonPosts(root.Key)) > posted && slices.ContainsFunc(loggedMessages(t, r.logs.String(), reparentToldLine), told)
	})
	if told := r.record(root.Key).ToldParent; told != parent.Key {
		t.Fatalf("%s's record names %q as the parent it was told under, want %s", root.Key, told, parent.Key)
	}
	lines := slices.DeleteFunc(loggedMessages(t, r.logs.String(), reparentToldLine), func(line map[string]any) bool { return !told(line) })
	if version, _ := lines[len(lines)-1]["basis_version"].(float64); int(version) != basisVersion {
		t.Fatalf("the re-parent read of %s under %s found version %v of %s's document as the one that opens R1's path, want %d, the latest version the person's approval stands for: %v",
			root.Key, parent.Key, lines[len(lines)-1]["basis_version"], parent.Key, basisVersion, lines)
	}
	t.Logf("%s, set under %s, was told it stays its own tree and can be a view on its version %d, and so was the architect of %s", root.Key, parent.Key, basisVersion, parent.Key)
}

func (r *personHandoverRig) untoldAtTheLink(root, parent scratchIssue) {
	t := r.t
	t.Helper()
	r.dispatchRowsDone(root.Key)
	if told := r.record(root.Key).ToldParent; told == parent.Key {
		t.Fatalf("%s's record names %s, whose tree is not live, as the parent it was told under", root.Key, parent.Key)
	}
	if notices := childStatusNotices(t, r.pool, parent.Key); len(notices) != 0 {
		t.Fatalf("the child-status notices queued for an architect of %s's tree = %q, want none: the tree is not live", parent.Key, notices)
	}
	for _, line := range loggedLines(t, r.logs.String(), `"kind":"child-status"`) {
		if line["issue"] == parent.Key {
			t.Fatalf("the outbox ran a child-status notice for an architect of %s's tree, which is not live: %v", parent.Key, line)
		}
	}
	t.Logf("the link of %s under %s, whose tree is not live, told %s nothing and queued no notice to an architect of %s's tree",
		root.Key, parent.Key, root.Key, parent.Key)
}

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

type ancestorOpening struct {
	root, parent scratchIssue
	rootVersion  int
	approval     scratchReview
	reason       string
	parentLive   bool
	ownApproval  int
	whileOpen    func()
}

func (r *personHandoverRig) readAncestorOpening(c ancestorOpening) {
	t := r.t
	t.Helper()
	root, parent := c.root, c.parent
	if c.ownApproval != 0 && c.ownApproval == c.approval.Version {
		t.Fatalf("the person approved version %d of both %s's and %s's documents, so no read can tell a reader naming %s's own approval; give the case versions apart",
			c.ownApproval, root.Key, parent.Key, root.Key)
	}
	state, message := r.openedOnBasis(root, parent, c.rootVersion, c.approval.Version)
	t.Logf("%s opened at version %d on %s's approval of version %d and plans; the comment on it:\n%s", root.Key, c.rootVersion, parent.Key, c.approval.Version, message)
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

	if !c.parentLive {
		r.untoldAtTheLink(root, parent)
		r.handovers.hold(parent.Key, 1)
		parentGrant := r.admit(parent.Key)
		started := r.heldStartTask(parent.Key)
		t.Logf("%s's architect holds its own start task %s of generation %d", parent.Key, started.ID, started.Generation)
		r.registerApprovedGate(parent.Key, parent.PrimaryArtifactID, c.approval.Version, parentGrant)
	}
	r.ready(parent.Key)
	parentCaught := r.latestCatchUp(parent.Key)
	if parentCaught.CatchUp == nil || !record.InWorkflow(r.record(parent.Key)) ||
		!slices.ContainsFunc(parentCaught.CatchUp.Issues, func(i record.CatchUpIssue) bool { return i.Key == parent.Key && i.Phase == phase.Admitted }) {
		t.Fatalf("the catch-up of %s's architect lists %+v, want %s, in the workflow at admitted, among the issues it owns", parent.Key, parentCaught.CatchUp, parent.Key)
	}
	r.restsOn(parent.Key, root.Key, phase.Planning)

	r.approvedByNobody(root, parent, c.ownApproval, state)
	if c.whileOpen != nil {
		c.whileOpen()
	}

	r.setStatus(root.Key, "done")
	testwait.Eventually(t, "the daemon to record "+root.Key+" as done", func() bool {
		return r.record(root.Key).Status == record.DoneStatus
	})
	settled(t, r.d, "start the first phase of "+parent.Key+" once "+root.Key+" is done", func(s api.State) bool {
		return s.Issues[parent.Key].Phase == phase.Planning
	})
	t.Logf("%s is done and %s plans", root.Key, parent.Key)
}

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

type callHold struct {
	mu      sync.Mutex
	key     string
	reached chan struct{}
	release chan struct{}
}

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

func (h *callHold) statusWriteHook(ctx context.Context, route, issue string) {
	h.hook(ctx, statusWriteKey(route, issue))
}

func statusWriteKey(route, issue string) string { return route + " " + issue }

type outboxHold struct {
	mu       sync.Mutex
	held     map[string]map[record.OutboxKind]bool
	released map[int64]bool
}

func (h *outboxHold) hold(issue string, kind record.OutboxKind) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.held == nil {
		h.held = map[string]map[record.OutboxKind]bool{}
	}
	if h.held[issue] == nil {
		h.held[issue] = map[record.OutboxKind]bool{}
	}
	h.held[issue][kind] = true
}

func (h *outboxHold) release(issue string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.held, issue)
}

func (h *outboxHold) releaseKind(issue string, kind record.OutboxKind) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.held[issue], kind)
}

func (h *outboxHold) releaseRow(id int64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.released == nil {
		h.released = map[int64]bool{}
	}
	h.released[id] = true
}

func (h *outboxHold) holds(row record.OutboxRow) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.held[row.Issue][row.Kind] && !h.released[row.ID]
}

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

func insertParagraph(text string) map[string]string {
	return insertAtEnd(text + "\n")
}

func insertAtEnd(markdown string) map[string]string {
	return map[string]string{"op": "insert", "after": "end", "markdown": markdown}
}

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

type basisCases struct {
	r    *personHandoverRig
	root scratchIssue
}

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

func crossProjectRigs(t *testing.T, admissionCap int) (legion, other *personHandoverRig) {
	t.Helper()
	natsURL := testnats.URL(t)
	scratch := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL})
	return newProjectRigOn(t, scratch, natsURL, "LEGION", "acme/widgets", admissionCap),
		newProjectRigOn(t, scratch, natsURL, "OTHR", "acme/gadgets", admissionCap)
}

func (r *personHandoverRig) linkAcross(ctx context.Context, child, parent string) error {
	conn, err := pgx.Connect(ctx, r.scratch.database)
	if err != nil {
		return fmt.Errorf("open the scratch Dispatch's database: %w", err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	var link *string
	if parent != "" {
		link = &parent
	}
	tag, err := conn.Exec(ctx, `update issues set parent_key = $2 where key = $1`, child, link)
	if err != nil {
		return fmt.Errorf("set the parent of %s to %q: %w", child, parent, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("set the parent of %s to %q: %d rows changed, want 1", child, parent, tag.RowsAffected())
	}
	return nil
}

func (r *personHandoverRig) mustLinkAcross(child, parent string) {
	r.t.Helper()
	if err := r.linkAcross(r.t.Context(), child, parent); err != nil {
		r.t.Fatal(err)
	}
}

func (r *personHandoverRig) controllerTick(ticks chan<- time.Time) {
	r.t.Helper()
	before := controllerTicks(r.t, r.pool)
	select {
	case ticks <- time.Now():
	case <-testwait.Context(r.t).Done():
		r.t.Fatal("the daemon took no controller tick before testwait.Context ended")
	}
	testwait.Eventually(r.t, "the daemon to apply the controller tick", func() bool {
		return controllerTicks(r.t, r.pool) > before
	})
}

func (r *personHandoverRig) architectCall(path string, body map[string]any) (int, api.Failure) {
	r.t.Helper()
	status, answer := r.d.request(http.MethodPost, path, body, false)
	var failure api.Failure
	if status != http.StatusOK {
		if err := json.Unmarshal(answer, &failure); err != nil {
			r.t.Fatalf("decode the refusal %d %s: %v", status, answer, err)
		}
	}
	return status, failure
}
