package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestBacklogTreeAnswerStaysInDispatchUntilThePersonRestarts(t *testing.T) {
	t.Parallel()
	checkParkedDecisionInDispatch(t, "backlog", parkedTreeAnswer)
}

func TestBacklogPrimaryApprovalStaysInDispatchUntilThePersonRestarts(t *testing.T) {
	t.Parallel()
	checkParkedDecisionInDispatch(t, "backlog", parkedPrimaryApproval)
}

func TestIceboxAnswerStaysInDispatchUntilThePersonRestarts(t *testing.T) {
	t.Parallel()
	checkParkedDecisionInDispatch(t, "icebox", parkedRootAnswer)
}

func TestBacklogAnswerStaysInDispatchUntilThePersonRestarts(t *testing.T) {
	t.Parallel()
	checkParkedDecisionInDispatch(t, "backlog", parkedRootAnswer)
}

func TestIceboxTreeAnswerStaysInDispatchUntilThePersonRestarts(t *testing.T) {
	t.Parallel()
	checkParkedDecisionInDispatch(t, "icebox", parkedTreeAnswer)
}

func TestIceboxPrimaryApprovalStaysInDispatchUntilThePersonRestarts(t *testing.T) {
	t.Parallel()
	checkParkedDecisionInDispatch(t, "icebox", parkedPrimaryApproval)
}

type parkedDecisionKind string

const (
	parkedRootAnswer      parkedDecisionKind = "root-answer"
	parkedTreeAnswer      parkedDecisionKind = "tree-answer"
	parkedPrimaryApproval parkedDecisionKind = "primary-approval"
)

const parkedAnswerText = "Start with the north rows."

// parkedReadInstruction is the sentence that tells a re-admitted root's architect to read its tree's
// decisions in Dispatch. Dispatch keeps the decision and the daemon copies none, so this sentence is
// the architect's only pointer to it.
const parkedReadInstruction = "Read the tree's questions, answers and approvals in Dispatch before continuing."

type parkedDecisionCase struct {
	r               *personHandoverRig
	listener        *controllerRoleListener
	root, owner     scratchIssue
	status          string
	kind            parkedDecisionKind
	architect       claim.Token
	askID           string
	approvalVersion int
}

func checkParkedDecisionInDispatch(t *testing.T, status string, kind parkedDecisionKind) {
	t.Helper()
	p := newParkedDecisionCase(t, status, kind)
	p.save()
	p.restart(func() int { return p.r.launches(string(p.architect)) }, func() storedTask {
		return p.r.launchedArchitect(p.root.Key)
	})
	p.requireSavedDecision()
	p.checkCopies()
}

func newParkedDecisionCase(t *testing.T, status string, kind parkedDecisionKind) *parkedDecisionCase {
	t.Helper()
	r := newPersonHandoverRig(t, 1)
	listener := newControllerRoleListener()
	listener.answer("ses-controller", notify.StateLive)
	server := httptest.NewServer(listener)
	t.Cleanup(server.Close)
	r.cfg.EnvoyURL = server.URL
	registerProjectControllerAs(t, r.cfg.PostgresDSN, r.cfg.Project, "ses-controller")

	root := r.create(asSession, "Orchard irrigation", nil)
	root = r.setStatus(root.Key, status)
	root = r.addLabel(root.Key, asPerson, "legion")
	owner := root
	if kind == parkedTreeAnswer {
		owner = r.create(asPerson, "Check the north rows", map[string]any{"parent": root.Key})
		owner = r.setStatus(owner.Key, "backlog")
	}
	issues := []scratchIssue{root}
	if owner.Key != root.Key {
		issues = append(issues, owner)
	}
	if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		for _, issue := range issues {
			if _, err := seedIssueAt(ctx, tx, record.NewStore(), parkedAnswerIssue(r, root, issue), phase.Done); err != nil {
				return err
			}
		}
		if kind != parkedPrimaryApproval {
			return nil
		}
		return record.NewStore().PutGate(ctx, tx, record.DesignGate{Issue: root.Key, ArtifactID: root.PrimaryArtifactID, LatestVersion: 1})
	}); err != nil {
		t.Fatalf("record the parked tree: %v", err)
	}
	return &parkedDecisionCase{r: r, listener: listener, root: root, owner: owner, status: status,
		kind: kind, architect: r.architectToken(root.Key)}
}

func (p *parkedDecisionCase) save() {
	r := p.r
	t := r.t
	t.Helper()
	r.boot()
	var event scratchEvent
	if p.kind == parkedPrimaryApproval {
		review := r.approve(p.root.PrimaryArtifactID)
		if review.Version < 1 {
			t.Fatalf("the person's primary approval has invalid version %d", review.Version)
		}
		p.approvalVersion = review.Version
		event = r.newestEvent(p.root.Key, "artifact.approved", func(e scratchEvent) bool { return e.version() == p.approvalVersion })
	} else {
		var ask scratchAsk
		dispatchCallAs(t, r.baseURL, http.MethodPost, "/api/v1/issues/"+p.owner.Key+"/asks",
			map[string]any{"question": "Which rows need water first?"}, &ask, asSession)
		if ask.ID == "" {
			t.Fatalf("Dispatch returned no ID for the question on %s", p.owner.Key)
		}
		p.askID = ask.ID
		dispatchCallAs(t, r.baseURL, http.MethodPost, p.decisionPath()+"/answer",
			map[string]any{"text": parkedAnswerText, "expected_edited_at": nil}, nil, asPerson)
		event = r.newestEvent(p.owner.Key, "ask.answered", nil)
	}
	r.acknowledgedDecision(p.owner.Key, event)
	if p.kind == parkedPrimaryApproval {
		p.requireApprovalOnTheGate()
	}
}

// requireApprovalOnTheGate waits for the parked root's spec gate to hold the person's approval: the
// approval reached the gate the case seeded, while the root stayed parked.
func (p *parkedDecisionCase) requireApprovalOnTheGate() {
	r := p.r
	t := r.t
	t.Helper()
	var held record.DesignGate
	testwait.Eventually(t, fmt.Sprintf("%s's spec gate to hold the person's approval of version %d", p.root.Key, p.approvalVersion), func() bool {
		var gates map[record.DesignStep]record.DesignGate
		if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			gates, err = record.NewStore().GatesOf(ctx, tx, p.root.Key)
			return err
		}); err != nil {
			return false
		}
		for _, gate := range gates {
			if gate.ArtifactID == p.root.PrimaryArtifactID {
				held = gate
			}
		}
		return held.ApprovedVersion != nil && *held.ApprovedVersion == p.approvalVersion
	})
	t.Logf("%s's spec gate holds the person's approval while the root is %s: %+v", p.root.Key, p.status, held)
}

func (p *parkedDecisionCase) restart(launches func() int, firstTask func() storedTask) string {
	r, root := p.r, p.root.Key
	t := r.t
	t.Helper()
	r.notQueued(root, p.status, 0)
	if p.owner.Key != root {
		r.notQueued(p.owner.Key, p.owner.Status, 0)
	}
	if count := launches(); count != 0 {
		t.Fatalf("the daemon started %s's architect %d times before the person's todo, want zero", root, count)
	}
	p.checkCopies()

	r.handovers.hold(root, 2)
	r.setStatus(root, "todo")
	r.applied(r.newestEvent(root, "issue.updated", func(e scratchEvent) bool {
		return e.status() == "todo" && e.Actor.Kind == "user"
	}))
	first := firstTask()
	var task string
	if err := r.pool.QueryRow(t.Context(), `select task from pending_task_deliveries where claim_token = $1 and delivery_id = $2`,
		string(p.architect), first.ID).Scan(&task); err != nil {
		t.Fatalf("read the architect's first task: %v", err)
	}
	p.checkFirstTask(task)
	if len(first.Kept.Decisions) != 0 || first.Kept.Approved != 0 {
		t.Errorf("the architect's first task also carries parked decisions: %+v", first.Kept)
	}
	p.requireOneLaunch(launches())
	t.Logf("person's todo started %s's architect once with first delivery %s: %q", root, first.ID, task)
	return task
}

func (p *parkedDecisionCase) checkFirstTask(task string) {
	t := p.r.t
	t.Helper()
	if !strings.Contains(task, p.root.Key) || strings.Contains(task, parkedAnswerText) || (p.askID != "" && strings.Contains(task, p.askID)) {
		t.Errorf("the architect's first task = %q; want %s without the parked answer or its ask reference", task, p.root.Key)
	}
	if !strings.Contains(task, parkedReadInstruction) {
		t.Errorf("the architect's first task = %q; want it to tell the architect %q", task, parkedReadInstruction)
	}
}

func (p *parkedDecisionCase) requireOneLaunch(count int) {
	t := p.r.t
	t.Helper()
	if count != 1 {
		t.Errorf("the daemon started %s's architect %d times after the person's todo, want one", p.root.Key, count)
	}
}

func (p *parkedDecisionCase) decisionPath() string {
	if p.kind == parkedPrimaryApproval {
		return dispatch.ArtifactPath(p.root.PrimaryArtifactID)
	}
	return "/api/v1/asks/" + p.askID
}

func (p *parkedDecisionCase) requireSavedDecision() {
	t := p.r.t
	t.Helper()
	status, saved := dispatchAnswerAs(t, p.r.baseURL, http.MethodGet, p.decisionPath(), nil, asPerson)
	if status != http.StatusOK {
		t.Fatalf("read the decision saved in Dispatch at %s as the person: %d %s", p.decisionPath(), status, saved)
	}
	if err := p.checkDecision(saved); err != nil {
		t.Fatalf("Dispatch did not keep the person's decision: %v", err)
	}
	t.Logf("Dispatch kept the person's decision at %s", p.decisionPath())
}

func (p *parkedDecisionCase) checkDecision(body []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(body))
	if p.kind == parkedPrimaryApproval {
		var saved struct {
			ID       string `json:"id"`
			IssueKey string `json:"issue_key"`
			Primary  bool   `json:"primary"`
			Approval struct {
				State         string       `json:"state"`
				Version       int          `json:"version"`
				LatestVersion int          `json:"latest_version"`
				DigestOwed    *bool        `json:"digest_owed"`
				By            scratchActor `json:"by"`
			} `json:"approval"`
		}
		if err := decoder.Decode(&saved); err != nil {
			return fmt.Errorf("decode the primary approval: %w", err)
		}
		approval := saved.Approval
		stands := approval.LatestVersion == approval.Version
		if approval.DigestOwed != nil {
			stands = !*approval.DigestOwed
		}
		if saved.ID != p.root.PrimaryArtifactID || saved.IssueKey != p.root.Key || !saved.Primary || !stands ||
			approval.State != "approved" || approval.Version != p.approvalVersion || approval.By != (scratchActor{Kind: "user", ID: "smoke"}) {
			return fmt.Errorf("primary approval = %+v, want %s's document %s at version %d approved by smoke",
				saved, p.root.Key, p.root.PrimaryArtifactID, p.approvalVersion)
		}
		return nil
	}
	var saved struct {
		Ask struct {
			ID       string `json:"id"`
			IssueKey string `json:"issue_key"`
			State    string `json:"state"`
			Answer   struct {
				Text string `json:"text"`
				User string `json:"user"`
			} `json:"answer"`
		} `json:"ask"`
	}
	if err := decoder.Decode(&saved); err != nil {
		return fmt.Errorf("decode the saved answer: %w", err)
	}
	if got := saved.Ask; got.ID != p.askID || got.IssueKey != p.owner.Key || got.State != "answered" ||
		got.Answer.Text != parkedAnswerText || got.Answer.User != "smoke" {
		return fmt.Errorf("answer = %+v, want smoke's answer %q to %s on %s", got, parkedAnswerText, p.askID, p.owner.Key)
	}
	return nil
}

func parkedAnswerIssue(r *personHandoverRig, root, issue scratchIssue) record.Issue {
	row := record.Issue{Key: issue.Key, Tree: root.Key, Project: r.cfg.Project, Title: issue.Key, Generation: 1,
		Status: issue.Status, DispatchStatus: issue.Status, Rank: "U", HandedOver: true, LastDispatchSeq: issue.LastSeq,
		Parent: issue.Parent, Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main"}
	if root.Key == issue.Key {
		row.LingerUntil = new(time.Now().Add(time.Hour))
	}
	return row
}

func (r *personHandoverRig) acknowledgedDecision(key string, event scratchEvent) {
	t := r.t
	t.Helper()
	js, err := jetstream.New(testnats.Connect(t, r.cfg.NatsURLs[0]))
	if err != nil {
		t.Fatal(err)
	}
	ctx := testwait.Context(t)
	stream, err := js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatal(err)
	}
	subject := dispatchSubject(key, event.Type)
	message := testwait.Until(t, fmt.Sprintf("Dispatch event %s on %s", event.factID(), subject), func() (*jetstream.RawStreamMsg, bool) {
		message, err := stream.GetLastMsgForSubject(ctx, subject)
		var envelope struct {
			EventID string `json:"event_id"`
		}
		return message, err == nil && json.Unmarshal(message.Data, &envelope) == nil && envelope.EventID == event.factID()
	})
	dispatchHandled(t, js, r.cfg.Project, message.Sequence)
}

func (p *parkedDecisionCase) checkCopies() {
	r, root, owner, ask := p.r, p.root.Key, p.owner.Key, p.askID
	t := r.t
	t.Helper()
	var kept int
	if err := r.pool.QueryRow(t.Context(), `select count(*) from parked_decisions where issue in ($1, $2)`,
		root, owner).Scan(&kept); err != nil {
		t.Fatalf("read the daemon's parked decisions: %v", err)
	}
	if kept != 0 {
		t.Errorf("the daemon kept %d local copies of the parked decision on %s, want zero", kept, owner)
	}
	var pending int
	if err := r.pool.QueryRow(t.Context(), `select count(*) from outbox where issue in ($1, $2)
		and kind = 'controller_notice' and payload->>'kind' = 'parked-decision'`, root, owner).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if pending != 0 {
		t.Errorf("the daemon queued %d controller copies of the parked decision on %s", pending, owner)
	}
	for _, sent := range p.listener.publishes() {
		if strings.Contains(sent.Message, "parked-decision") || strings.Contains(sent.Message, parkedAnswerText) ||
			(ask != "" && strings.Contains(sent.Message, ask)) {
			t.Errorf("the listener received a copy of the parked decision: %q on %s", sent.Message, sent.Topic)
		}
	}
	for _, line := range loggedMessages(t, r.logs.String(), "outbox notice queued") {
		if line["issue"] == root && line["kind"] == "design-approved" {
			t.Errorf("the daemon queued a design-approved notice on %s, which only a root in the workflow gets for an approval: %v", root, line)
		}
	}
	for _, key := range []string{root, owner} {
		for _, question := range r.asks(key) {
			if question.ID != ask {
				t.Errorf("Dispatch holds an extra ask on %s after the parked decision: %+v", key, question)
			}
		}
		if key == owner {
			break
		}
	}
}
