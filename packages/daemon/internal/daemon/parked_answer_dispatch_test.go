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
	checkBacklogOrIceboxDecisionInDispatch(t, "backlog", backlogOrIceboxTreeAnswer)
}

func TestBacklogPrimaryApprovalStaysInDispatchUntilThePersonRestarts(t *testing.T) {
	t.Parallel()
	checkBacklogOrIceboxDecisionInDispatch(t, "backlog", backlogOrIceboxPrimaryApproval)
}

func TestIceboxAnswerStaysInDispatchUntilThePersonRestarts(t *testing.T) {
	t.Parallel()
	checkBacklogOrIceboxDecisionInDispatch(t, "icebox", backlogOrIceboxRootAnswer)
}

func TestBacklogAnswerStaysInDispatchUntilThePersonRestarts(t *testing.T) {
	t.Parallel()
	checkBacklogOrIceboxDecisionInDispatch(t, "backlog", backlogOrIceboxRootAnswer)
}

func TestIceboxTreeAnswerStaysInDispatchUntilThePersonRestarts(t *testing.T) {
	t.Parallel()
	checkBacklogOrIceboxDecisionInDispatch(t, "icebox", backlogOrIceboxTreeAnswer)
}

func TestIceboxPrimaryApprovalStaysInDispatchUntilThePersonRestarts(t *testing.T) {
	t.Parallel()
	checkBacklogOrIceboxDecisionInDispatch(t, "icebox", backlogOrIceboxPrimaryApproval)
}

type backlogOrIceboxDecisionKind string

const (
	backlogOrIceboxRootAnswer      backlogOrIceboxDecisionKind = "root-answer"
	backlogOrIceboxTreeAnswer      backlogOrIceboxDecisionKind = "tree-answer"
	backlogOrIceboxPrimaryApproval backlogOrIceboxDecisionKind = "primary-approval"
)

const backlogOrIceboxAnswerText = "Start with the north rows."

// keptReadInstruction ends the sentence with which a re-admitted root's first task names the decisions
// that the daemon kept for its tree while nobody in the tree could hear them.
const keptReadInstruction = "Read each before you continue."

// readmittedReadInstruction ends the first task of every re-admitted root: a person's answer on the root
// itself while it is in backlog or icebox stays in Dispatch, and the daemon keeps no copy of it.
const readmittedReadInstruction = "Read the tree's questions, answers and approvals in Dispatch before continuing."

type backlogOrIceboxDecisionCase struct {
	r               *personHandoverRig
	listener        *controllerRoleListener
	root, owner     scratchIssue
	status          string
	kind            backlogOrIceboxDecisionKind
	architect       claim.Token
	askID           string
	approvalVersion int
}

func checkBacklogOrIceboxDecisionInDispatch(t *testing.T, status string, kind backlogOrIceboxDecisionKind) {
	t.Helper()
	p := newBacklogOrIceboxDecisionCase(t, status, kind)
	p.save()
	p.restart(func() int { return p.r.launches(string(p.architect)) }, func() storedTask {
		return p.r.launchedArchitect(p.root.Key)
	})
	p.requireSavedDecision()
	p.checkCopies()
}

func newBacklogOrIceboxDecisionCase(t *testing.T, status string, kind backlogOrIceboxDecisionKind) *backlogOrIceboxDecisionCase {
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
	if kind == backlogOrIceboxTreeAnswer {
		owner = r.create(asPerson, "Check the north rows", map[string]any{"parent": root.Key})
		owner = r.setStatus(owner.Key, "backlog")
	}
	issues := []scratchIssue{root}
	if owner.Key != root.Key {
		issues = append(issues, owner)
	}
	if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		for _, issue := range issues {
			if _, err := seedIssueAt(ctx, tx, record.NewStore(), backlogOrIceboxAnswerIssue(r, root, issue), phase.Done); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("record the tree of the root in %s: %v", status, err)
	}
	return &backlogOrIceboxDecisionCase{r: r, listener: listener, root: root, owner: owner, status: status,
		kind: kind, architect: r.architectToken(root.Key)}
}

func (p *backlogOrIceboxDecisionCase) save() {
	r := p.r
	t := r.t
	t.Helper()
	r.boot()
	var event scratchEvent
	if p.kind == backlogOrIceboxPrimaryApproval {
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
			map[string]any{"text": backlogOrIceboxAnswerText, "expected_edited_at": nil}, nil, asPerson)
		event = r.newestEvent(p.owner.Key, "ask.answered", nil)
	}
	r.acknowledgedDecision(p.owner.Key, event)
}

func (p *backlogOrIceboxDecisionCase) restart(launches func() int, firstTask func() storedTask) string {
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
	p.requireKept()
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
	p.checkFirstKept(first.Kept)
	p.requireOneLaunch(launches())
	t.Logf("person's todo started %s's architect once with first delivery %s: %q", root, first.ID, task)
	return task
}

func (p *backlogOrIceboxDecisionCase) checkFirstTask(task string) {
	t := p.r.t
	t.Helper()
	if !strings.Contains(task, p.root.Key) || strings.Contains(task, backlogOrIceboxAnswerText) || !strings.Contains(task, readmittedReadInstruction) {
		t.Errorf("the architect's first task = %q; want it to name %s, not copy the answer's words and tell the architect %q",
			task, p.root.Key, readmittedReadInstruction)
	}
	if !p.keeps() {
		if strings.Contains(task, keptReadInstruction) || p.askID != "" && strings.Contains(task, p.askID) {
			t.Errorf("the architect's first task = %q; want it to name no kept decision: Dispatch alone holds the person's %s", task, p.kind)
		}
		return
	}
	if told := p.keptRef() + " (ask-answered by user:smoke)"; !strings.Contains(task, told) || !strings.Contains(task, keptReadInstruction) {
		t.Errorf("the architect's first task = %q; want it to name the kept answer %q and tell the architect %q", task, told, keptReadInstruction)
	}
}

// keeps says whether the daemon keeps the person's decision for the tree's next start: an answer on
// another issue of the tree. An answer on the root in backlog or icebox, or an approval of its spec, stays
// in Dispatch alone.
func (p *backlogOrIceboxDecisionCase) keeps() bool { return p.kind == backlogOrIceboxTreeAnswer }

// keptRef is the reference under which the daemon keeps the person's answer for the tree's next start.
func (p *backlogOrIceboxDecisionCase) keptRef() string {
	return "dispatch://" + p.owner.Key + "/ask/" + p.askID
}

// requireKept reads what the daemon keeps for the tree's next start before the person's todo: the
// person's answer on the tree's other issue. The daemon keeps no copy of an answer on the root in backlog
// or icebox, and a person's approval of the root's spec is recorded on the root's gate and changes no status.
func (p *backlogOrIceboxDecisionCase) requireKept() {
	r, root, owner := p.r, p.root.Key, p.owner.Key
	t := r.t
	t.Helper()
	var kept int
	var ref string
	if err := r.pool.QueryRow(t.Context(), `select count(*), coalesce(min(ref), '') from parked_decisions where issue in ($1, $2)`,
		root, owner).Scan(&kept, &ref); err != nil {
		t.Fatalf("read the decisions the daemon keeps: %v", err)
	}
	want, wantRef := 0, ""
	if p.keeps() {
		want, wantRef = 1, p.keptRef()
	}
	if kept != want || ref != wantRef {
		t.Errorf("the daemon keeps %d decisions on %s's tree (ref %q), want %d (ref %q) for its next start", kept, root, ref, want, wantRef)
	}
}

func (p *backlogOrIceboxDecisionCase) checkFirstKept(kept record.KeptDecisions) {
	t := p.r.t
	t.Helper()
	if kept.Approved != 0 {
		t.Errorf("the architect's first task keeps the approval %+v, want none: the gate holds the latest version approved", kept.KeptApproval)
	}
	if !p.keeps() {
		if len(kept.Decisions) != 0 {
			t.Errorf("the architect's first task keeps the decisions %+v, want none: Dispatch alone holds the person's %s", kept.Decisions, p.kind)
		}
		return
	}
	if len(kept.Decisions) != 1 || kept.Decisions[0].Ref != p.keptRef() {
		t.Errorf("the architect's first task keeps the decisions %+v, want the person's answer %s", kept.Decisions, p.keptRef())
	}
}

func (p *backlogOrIceboxDecisionCase) requireOneLaunch(count int) {
	t := p.r.t
	t.Helper()
	if count != 1 {
		t.Errorf("the daemon started %s's architect %d times after the person's todo, want one", p.root.Key, count)
	}
}

func (p *backlogOrIceboxDecisionCase) decisionPath() string {
	if p.kind == backlogOrIceboxPrimaryApproval {
		return dispatch.ArtifactPath(p.root.PrimaryArtifactID)
	}
	return "/api/v1/asks/" + p.askID
}

func (p *backlogOrIceboxDecisionCase) requireSavedDecision() {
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

func (p *backlogOrIceboxDecisionCase) checkDecision(body []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(body))
	if p.kind == backlogOrIceboxPrimaryApproval {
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
		got.Answer.Text != backlogOrIceboxAnswerText || got.Answer.User != "smoke" {
		return fmt.Errorf("answer = %+v, want smoke's answer %q to %s on %s", got, backlogOrIceboxAnswerText, p.askID, p.owner.Key)
	}
	return nil
}

func backlogOrIceboxAnswerIssue(r *personHandoverRig, root, issue scratchIssue) record.Issue {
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
	// Dispatch publishes each issue event once, under the subject that names its project (#20450).
	subject := dispatchSubject(r.cfg.Project+"."+key, event.Type)
	message := testwait.Until(t, fmt.Sprintf("Dispatch event %s on %s", event.factID(), subject), func() (*jetstream.RawStreamMsg, bool) {
		message, err := stream.GetLastMsgForSubject(ctx, subject)
		var envelope struct {
			EventID string `json:"event_id"`
		}
		return message, err == nil && json.Unmarshal(message.Data, &envelope) == nil && envelope.EventID == event.factID()
	})
	dispatchHandled(t, js, r.cfg.Project, message.Sequence)
}

// checkCopies checks that no copy of the person's decision goes to the controller or to any topic but, where
// the daemon keeps the decision, the root architect's own, whose first task names the kept answer.
func (p *backlogOrIceboxDecisionCase) checkCopies() {
	r, root, owner, ask := p.r, p.root.Key, p.owner.Key, p.askID
	t := r.t
	t.Helper()
	var pending int
	if err := r.pool.QueryRow(t.Context(), `select count(*) from outbox where issue in ($1, $2)
		and kind = 'controller_notice' and payload->>'kind' = 'parked-decision'`, root, owner).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if pending != 0 {
		t.Errorf("the daemon queued %d controller copies of the person's decision on %s", pending, owner)
	}
	architect := notify.RoleTopicPrefix + string(p.architect)
	for _, sent := range p.listener.publishes() {
		if p.keeps() && sent.Topic == architect {
			continue
		}
		if strings.Contains(sent.Message, "parked-decision") || strings.Contains(sent.Message, backlogOrIceboxAnswerText) ||
			(ask != "" && strings.Contains(sent.Message, ask)) {
			t.Errorf("the listener received a copy of the person's decision: %q on %s", sent.Message, sent.Topic)
		}
	}
	for _, key := range []string{root, owner} {
		for _, question := range r.asks(key) {
			if question.ID != ask {
				t.Errorf("Dispatch holds an extra ask on %s after the person's decision: %+v", key, question)
			}
		}
		if key == owner {
			break
		}
	}
}
