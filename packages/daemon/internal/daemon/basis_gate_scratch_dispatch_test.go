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
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const basisOpenedLine = "Design gate opened on an ancestor's approval."

func basisReasonOf(n int) string {
	prefix := "The checks serve P2; both fresh reviews passed. "
	return prefix + strings.Repeat("é", n-utf8.RuneCountInString(prefix))
}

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

func refusedAs(t *testing.T, what string, status int, body []byte, wantStatus int, wantCode string) string {
	t.Helper()
	var failure api.Failure
	if err := json.Unmarshal(body, &failure); err != nil || status != wantStatus || failure.Code != wantCode {
		t.Fatalf("%s = %d %s, want %d %s", what, status, body, wantStatus, wantCode)
	}
	return failure.Error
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

func (c basisCases) opens(name string, call map[string]any, check func(record.DesignGate) bool) record.DesignGate {
	t := c.r.t
	t.Helper()
	before := c.r.record(c.root.Key).Phase
	if got, failure := c.r.gateCall(call); got != http.StatusOK {
		t.Fatalf("%s: the registration of %s = %d %+v, want 200", name, c.root.Key, got, failure)
	}
	gate := c.r.gates(c.root.Key)[record.DesignStepSpec]
	if !record.GateOpen(gate) || !check(gate) {
		t.Fatalf("%s: the spec step of %s = %+v (basis %+v), want it open as the case says", name, c.root.Key, gate, gate.Basis)
	}
	t.Logf("%s: opened at version %d (basis %+v)", name, gate.LatestVersion, gate.Basis)
	if after := c.r.record(c.root.Key).Phase; after != before {
		t.Fatalf("%s: the opening moved %s from %s to %s, want its phase kept: Dispatch's task workflow runs its steps", name, c.root.Key, before, after)
	}
	return gate
}

func onBasis(issue string, version int, served ...string) func(record.DesignGate) bool {
	return func(gate record.DesignGate) bool {
		return gate.OnBasis() && gate.Basis.Issue == issue && gate.Basis.Version == version && (len(served) == 0 || slices.Equal(gate.Basis.Serves, served))
	}
}

func (c basisCases) untaken(name string, call map[string]any) {
	t := c.r.t
	t.Helper()
	if got, failure := c.r.gateCall(call); got != http.StatusOK {
		t.Fatalf("%s: the registration of %s = %d %+v, want 200", name, c.root.Key, got, failure)
	}
	if gate := c.r.gates(c.root.Key)[record.DesignStepSpec]; gate.Basis != nil || record.GateOpen(gate) {
		t.Fatalf("%s: the spec step of %s = %+v (basis %+v), want it closed with no basis: a root out of the workflow takes no basis", name, c.root.Key, gate, gate.Basis)
	}
	t.Logf("%s: registered with no basis while %s is stopped", name, c.root.Key)
}

func (r *personHandoverRig) stoppedBy(root, by string) {
	t := r.t
	t.Helper()
	testwait.Eventually(t, root+" to be stopped by "+by+" (R36: a stop covers the open descendants)", func() bool {
		return r.record(root).StoppedBy == by
	})
	settled(t, r.d, "free the slot of "+root+" under the stop of "+by, func(s api.State) bool { return s.Issues[root].Slot == nil })
	r.dispatchRowsDone(root)
	t.Logf("%s is stopped by %s and holds no slot", root, by)
}

func (r *personHandoverRig) resumedByThePerson(key string) func() string {
	t := r.t
	t.Helper()
	before := r.record(key).Generation
	token := r.architectToken(key)
	launched := r.launches(string(token))
	r.setStatus(key, "todo")
	settled(t, r.d, "re-admit "+key+" on the person's todo", func(s api.State) bool {
		return slices.Contains(s.Admission.Active, key) && s.Issues[key].Generation > before
	})
	if got := r.record(key); got.StoppedBy != "" {
		t.Fatalf("%s re-admitted at generation %d is still stopped by %q, want the person's todo to resume it (R36)", key, got.Generation, got.StoppedBy)
	}
	testwait.Eventually(t, "the daemon to launch the architect of "+key+" again", func() bool {
		return r.launches(string(token)) > launched
	})
	launch := lastLaunch(t, r.rt, token)
	session, secret := registerLaunch(t, r.d, launch)
	r.architects[key] = rigArchitect{launch: launch, session: session, secret: secret}
	t.Logf("the person's todo resumed %s at generation %d", key, r.record(key).Generation)
	return sessionGrants(t, r.d, session, secret, key)
}

func (r *personHandoverRig) dispatchHandledSince(since time.Time) {
	r.t.Helper()
	settled(r.t, r.d, "handle every Dispatch notification it holds, one of them after "+since.Format(time.RFC3339Nano), func(s api.State) bool {
		for _, lag := range s.Consumers {
			if strings.HasSuffix(lag.Name, "-dispatch") {
				return lag.Waiting == 0 && lag.LastHandledAt != nil && !lag.LastHandledAt.Before(since)
			}
		}
		return false
	})
}

func TestBasisGateRefusals(t *testing.T) {
	t.Parallel()
	drop := &consumerDrop{}
	r := newPersonHandoverRig(t, 3)
	r.tune = func(o *overrides) { o.dropConsumedEvent = drop.drops }
	r.boot()
	recordOutboxWrites(t, r.pool)
	labelled := map[string]any{"labels": []string{"legion"}}

	root := r.create(asSession, "Lighthouse beacon controller", labelled)
	grant := r.admit(root.Key)

	parent := r.create(asSession, "Coastal navigation program", map[string]any{"labels": []string{"legion"},
		"spec": requirementsMarkdown("Navigation", "p1", "p2", "p3", "p:4", "pn", "pgone")})
	r.setStatus(parent.Key, "in_progress")
	r.writeDocument(parent.Key, "notes.md", requirementsMarkdown("Notes", "d1"))
	parentVerification := r.writeDocument(parent.Key, "verification.md", checksMarkdown(verificationCheck{id: "pk1", serves: []string{specBlock(parent.Key, "p1")}}))
	r.editDocument(parent.PrimaryArtifactID, insertParagraph("The program keeps its old charts."))
	pv := r.approve(parent.PrimaryArtifactID).Version

	sibling := r.create(asPerson, "Tidal gauge calibration", map[string]any{"parent": parent.Key, "spec": requirementsMarkdown("Gauges", "s1")})

	r.patch(root.Key, asPerson, map[string]any{"parent": parent.Key})
	p2 := specBlock(parent.Key, "p2")
	onlyP2 := checksMarkdown(verificationCheck{id: "k1", serves: []string{p2}})
	r.writeDocument(root.Key, "verification.md", onlyP2)
	rv := 1
	reason := basisReasonOf(1000)
	call := func() map[string]any { return basisCall(grant(), root, rv, parent.PrimaryArtifactID, pv, reason) }
	cases := basisCases{r: r, root: root}
	pinned := func(id string) string { return fmt.Sprintf("%s@v%d", specBlock(parent.Key, id), pv) }

	cases.opens("the world with its case taken away, a reason of 1,000 characters", call(), onBasis(parent.Key, pv, pinned("p2")))
	r.oneBasisMessage(root.Key)

	cases.refused("no reason", with(call(), "reason", nil), http.StatusBadRequest, "BASIS_INCOMPLETE", "leaves out reason")
	cases.refused("a reason of 1,001 characters", with(call(), "reason", basisReasonOf(1001)), http.StatusBadRequest, "REASON_INVALID", "1001 characters", "1 to 1000")
	cases.refused("a reason holding a decision block", with(call(), "reason", "The checks serve P2.\n\n"+personHandoverBlock), http.StatusBadRequest,
		"REASON_HOLDS_DECISION_BLOCK", "holds a decision block")

	cases.refused("a sibling's document", with(with(call(), "basisArtifactId", sibling.PrimaryArtifactID), "basisVersion", 1), http.StatusConflict,
		"BASIS_NOT_ON_CHAIN", sibling.PrimaryArtifactID, "on "+sibling.Key, root.Key+" under "+parent.Key)
	cases.refused("P's Verification document for the spec step", with(with(call(), "basisArtifactId", parentVerification), "basisVersion", 1), http.StatusConflict,
		"GATE_STEP_DOCUMENT_MISMATCH", parentVerification, "spec step's document of "+parent.Key)
	cases.refused("a version other than P's approved one", with(call(), "basisVersion", pv-1), http.StatusConflict,
		"BASIS_VERSION_MISMATCH", fmt.Sprintf("approved at its latest version %d", pv), fmt.Sprintf("names version %d", pv-1))

	r.requestChanges(parent.PrimaryArtifactID, "Drop P3.")
	cases.refused("P's latest review a changes request", call(), http.StatusConflict, "BASIS_NOT_APPROVED",
		fmt.Sprintf("a changes request on version %d by user:smoke", pv))
	r.approve(parent.PrimaryArtifactID)
	newer := r.editDocument(parent.PrimaryArtifactID, insertParagraph("The charts move to the new datum."))
	cases.refused("the person's approval of a version older than P's latest", with(call(), "basisVersion", newer), http.StatusConflict, "BASIS_NOT_APPROVED",
		fmt.Sprintf("an approval of version %d by user:smoke, older than its latest version %d", pv, newer))
	pv = r.approve(parent.PrimaryArtifactID).Version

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
	r.writeDocument(root.Key, "verification.md", onlyP2+":::requirement{#rv1}\n**RV1.** The beacon's own requirement.\n:::\n")
	cases.refused("a requirement block in R's Verification document", call(), http.StatusConflict, "VIEW_HOLDS_REQUIREMENT",
		root.Key+"'s Verification document", "holds requirement block rv1")
	r.writeDocument(root.Key, "verification.md", checksMarkdown(verificationCheck{id: "k1", serves: []string{p2}}, verificationCheck{id: "k2"}))
	cases.refused("a check of R that serves nothing", call(), http.StatusConflict, "VIEW_CHECK_SERVES_NOTHING", "check k2 of "+root.Key)

	s1 := specBlock(sibling.Key, "s1")
	r.patch(root.Key, asPerson, map[string]any{"parent": sibling.Key})
	r.writeDocument(root.Key, "verification.md", checksMarkdown(verificationCheck{id: "k1", serves: []string{p2}}, verificationCheck{id: "k2", serves: []string{s1}}))
	r.patch(root.Key, asPerson, map[string]any{"parent": parent.Key})
	cases.refused("one check serving P2 and another serving only a requirement of S", call(), http.StatusConflict, "VIEW_SERVES_OUTSIDE_BASIS",
		"check k2", "serves "+s1)
	r.writeDocument(root.Key, "verification.md", checksMarkdown(verificationCheck{id: "k2", serves: []string{s1}}))
	cases.refused("a check of R that serves a requirement block of S", call(), http.StatusConflict, "VIEW_SERVES_OUTSIDE_BASIS", "check k2", "serves "+s1)

	pn, pgone := specBlock(parent.Key, "pn"), specBlock(parent.Key, "pgone")
	r.writeDocument(root.Key, "verification.md", checksMarkdown(verificationCheck{id: "k1", serves: []string{p2}}, verificationCheck{id: "kn", serves: []string{pn}},
		verificationCheck{id: "kg", serves: []string{pgone}}))
	r.editDocument(parent.PrimaryArtifactID, map[string]string{"op": "delete", "block": "pn"}, map[string]string{"op": "delete", "block": "pgone"},
		insertAtEnd(":::callout{#pn}\nA note that is no requirement.\n:::\n"))
	pv = r.approve(parent.PrimaryArtifactID).Version
	cases.refused("a check that serves a block of P's primary document that is no requirement", call(), http.StatusConflict, "VIEW_SERVES_OUTSIDE_BASIS",
		"check kn", "serves "+pn, "p1, p2, p3, p:4")
	r.writeDocument(root.Key, "verification.md", checksMarkdown(verificationCheck{id: "k1", serves: []string{p2}}, verificationCheck{id: "kg", serves: []string{pgone}}))
	cases.refused("a check that serves a block id P's document does not hold", call(), http.StatusConflict, "VIEW_SERVES_OUTSIDE_BASIS",
		"check kg", "serves "+pgone)
	noted := "dispatch://" + parent.Key + "/artifact/notes-md#b-d1"
	r.writeDocument(root.Key, "verification.md", checksMarkdown(verificationCheck{id: "k1", serves: []string{noted}}))
	cases.refused("a check that serves a requirement block of another document of P", call(), http.StatusConflict, "VIEW_SERVES_OUTSIDE_BASIS",
		"serves "+noted)

	r.writeDocument(root.Key, "verification.md", checksMarkdown(verificationCheck{id: "k1", serves: []string{p2 + "@v1"}}))
	mark := r.markOpening(root.Key, root.Key, record.AudienceArchitect, "")
	cases.opens("a check whose serves names P2 pinned to another version", call(), onBasis(parent.Key, pv, pinned("p2")))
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
	approvedWithTheEventDropped := func() scratchReview {
		r.dispatchRowsDone(root.Key)
		before := drop.count()
		drop.arm(func(fact intake.Fact) bool {
			artifact, ok := fact.(intake.DispatchArtifact)
			return ok && artifact.ArtifactID == root.PrimaryArtifactID && artifact.Kind == intake.DispatchArtifactApproved
		})
		approved := r.approve(root.PrimaryArtifactID)
		r.applied(r.newestEvent(root.Key, "artifact.approved", func(e scratchEvent) bool { return e.version() == approved.Version }))
		if dropped := drop.count(); dropped != before+1 {
			t.Fatalf("the consumer dropped %d facts, want %d: the person's approval of %s's version %d", dropped, before+1, root.Key, approved.Version)
		}
		return approved
	}
	approvedWithTheEventDropped()
	rv = r.editDocument(root.PrimaryArtifactID, insertParagraph("The old lamp is tested weekly."))
	cases.opens("a changes request on one version followed by the person's approval of the next, with R one past it", call(), func(gate record.DesignGate) bool {
		kept := gate.ApprovedByPerson()
		return onBasis(parent.Key, pv, pinned("p2"))(gate) && kept != nil && kept.Version == rv-1
	})
	approved := approvedWithTheEventDropped()
	rv = r.editDocument(root.PrimaryArtifactID, insertParagraph("The beacon's lens is cleaned each spring."))
	ownCall := plainCall(grant(), root, rv)
	if status, failure := r.gateCall(ownCall); status != http.StatusOK {
		t.Fatalf("the registration of %s with no basis = %d %+v, want 200", root.Key, status, failure)
	}
	gate := r.gates(root.Key)[record.DesignStepSpec]
	kept := gate.ApprovedByPerson()
	if gate.Basis != nil || record.GateOpen(gate) || kept == nil || kept.Version != approved.Version {
		t.Fatalf("after a registration with no basis at version %d, the spec step of %s = %+v keeping %+v, want it closed with no basis, keeping the person's approval of version %d",
			rv, root.Key, gate, kept, approved.Version)
	}
	t.Logf("a registration with no basis keeps the person's approval of version %d, whose event the consumer dropped", approved.Version)
	cases.opens("the step back on P's approval after the registration with no basis", call(), onBasis(parent.Key, pv, pinned("p2")))

	grandparent := r.create(asSession, "Maritime safety initiative", map[string]any{"labels": []string{"legion"}, "spec": requirementsMarkdown("Safety", "g1", "g2")})
	gv := r.approve(grandparent.PrimaryArtifactID).Version
	middle := r.create(asPerson, "Buoy maintenance roster", map[string]any{"labels": []string{"legion"}, "parent": grandparent.Key})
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

	r.quiet(parent.Key)
	r.setStatus(parent.Key, "backlog")
	r.stoppedBy(root.Key, parent.Key)
	cases.untaken("P on the backlog, which stopped R", call())
	grant = r.resumedByThePerson(root.Key)
	cases.opens("P on the backlog, with R resumed by the person", call(), onBasis(parent.Key, pv))
	r.setStatus(parent.Key, "icebox")
	cases.opens("P moved from the backlog to icebox", call(), onBasis(parent.Key, pv))
	r.setStatus(parent.Key, "in_progress")
	r.patch(parent.Key, asPerson, map[string]any{"labels": []string{"waves"}})
	r.stoppedBy(root.Key, parent.Key)
	cases.refused("P without the legion label", call(), http.StatusConflict, "BASIS_NOT_IN_LEGION", parent.Key+" carries no \"legion\" label", "waves")
	r.addLabel(parent.Key, asSession, "legion")
	r.setStatus(parent.Key, "retro")
	cases.refused("P in Dispatch status retro", call(), http.StatusConflict, "BASIS_ACCEPTED", "Dispatch shows "+parent.Key+" retro")
	r.setStatus(parent.Key, "done")
	cases.refused("P set done", call(), http.StatusConflict, "BASIS_ACCEPTED", "Dispatch shows "+parent.Key+" done")
	r.setStatus(parent.Key, "in_progress")
	r.editDocument(parent.PrimaryArtifactID, map[string]string{"op": "delete", "block": "p1"}, map[string]string{"op": "delete", "block": "p2"},
		map[string]string{"op": "delete", "block": "p3"}, map[string]string{"op": "delete", "block": "p:4"})
	pv = r.approve(parent.PrimaryArtifactID).Version
	cases.refused("P's primary document with no requirement block", call(), http.StatusConflict, "BASIS_NO_REQUIREMENTS",
		fmt.Sprintf("at version %d marks no requirement block", pv))
	r.quiet(parent.Key)
	if err := store.Transact(pg.InClass(t.Context(), pg.ClassFacts), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, record.NewStore(), record.Issue{Key: parent.Key, Repo: "acme/widgets", DefaultBranch: "main",
			GitHubRepo: "acme/widgets", Tree: parent.Key, Project: r.cfg.Project, Title: parent.Key, Phase: phase.Merging, Generation: 1,
			Status: "in_progress", DispatchStatus: "in_progress", HandedOver: true, Rank: "U"}, phase.Merging); err != nil {
			return err
		}
		return openTreeTx(ctx, tx, r.cfg.Project, parent.Key)
	}); err != nil {
		t.Fatalf("write %s's record in merging and open its tree: %v", parent.Key, err)
	}
	written := time.Now()
	r.patch(parent.Key, asPerson, map[string]any{"title": parent.Key + " in merging"})
	r.dispatchHandledSince(written)
	testwait.Eventually(t, "an admission pass that began after P's record in merging was written", func() bool {
		for _, line := range loggedLines(t, r.logs.String(), "admission: pass") {
			if began, err := time.Parse(time.RFC3339Nano, fmt.Sprint(line["began"])); err == nil && !began.Before(written) {
				return true
			}
		}
		return false
	})
	cases.refused("P recorded by the daemon in merging", call(), http.StatusConflict, "BASIS_ACCEPTED", "the daemon records "+parent.Key+" in merging")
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
