package daemon

import (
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

	"github.com/sjawhar/legion/daemon/internal/api"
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
	checkParkedDecisionInDispatch(t, "backlog", true, false)
}

func TestBacklogPrimaryApprovalStaysInDispatchUntilThePersonRestarts(t *testing.T) {
	t.Parallel()
	checkParkedDecisionInDispatch(t, "backlog", false, true)
}

func TestIceboxAnswerStaysInDispatchUntilThePersonRestarts(t *testing.T) {
	t.Parallel()
	checkParkedDecisionInDispatch(t, "icebox", false, false)
}

func checkParkedDecisionInDispatch(t *testing.T, status string, childAnswer, approve bool) {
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
	if childAnswer {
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
		return nil
	}); err != nil {
		t.Fatalf("record the parked tree: %v", err)
	}
	r.boot()

	const answerText = "Start with the north rows."
	var ask scratchAsk
	var approvalVersion int
	var event scratchEvent
	if approve {
		review := r.approve(root.PrimaryArtifactID)
		approvalVersion = review.Version
		event = r.newestEvent(root.Key, "artifact.approved", func(e scratchEvent) bool { return e.version() == approvalVersion })
	} else {
		dispatchCallAs(t, r.baseURL, http.MethodPost, "/api/v1/issues/"+owner.Key+"/asks",
			map[string]any{"question": "Which rows need water first?"}, &ask, asSession)
		dispatchCallAs(t, r.baseURL, http.MethodPost, "/api/v1/asks/"+ask.ID+"/answer",
			map[string]any{"text": answerText, "expected_edited_at": nil}, nil, asPerson)
		event = r.newestEvent(owner.Key, "ask.answered", nil)
	}
	r.acknowledgedDecision(owner.Key, event)
	r.notQueued(root.Key, status, 0)
	architect := r.architectToken(root.Key)
	if count := r.launches(string(architect)); count != 0 {
		t.Fatalf("the daemon started %s's architect %d times before the person's todo, want zero", root.Key, count)
	}
	checkParkedDecisionCopies(t, r, listener, root.Key, owner.Key, ask.ID)

	r.handovers.hold(root.Key, 2)
	r.setStatus(root.Key, "todo")
	r.applied(r.newestEvent(root.Key, "issue.updated", func(e scratchEvent) bool {
		return e.status() == "todo" && e.Actor.Kind == "user"
	}))
	first := r.launchedArchitect(root.Key)
	var task string
	if err := r.pool.QueryRow(t.Context(), `select task from pending_task_deliveries where claim_token = $1 and delivery_id = $2`,
		string(architect), first.ID).Scan(&task); err != nil {
		t.Fatalf("read the architect's first task: %v", err)
	}
	if !strings.Contains(task, root.Key) || strings.Contains(task, answerText) || (ask.ID != "" && strings.Contains(task, ask.ID)) {
		t.Errorf("the architect's first task = %q; want %s without the parked answer or its ask reference", task, root.Key)
	}
	if len(first.Kept.Decisions) != 0 || first.Kept.Approved != 0 {
		t.Errorf("the architect's first task also carries parked decisions: %+v", first.Kept)
	}
	if count := r.launches(string(architect)); count != 1 {
		t.Errorf("the daemon started %s's architect %d times after the person's todo, want one", root.Key, count)
	}

	if approve {
		reader := dispatch.New(r.baseURL, api.DaemonAPIVersion(), dispatch.BearerTransport(scratchAgentToken, nil))
		approval, err := reader.Approval(t.Context(), root.PrimaryArtifactID)
		if err != nil || !approval.Stands() || approval.Version == nil || *approval.Version != approvalVersion || approval.By.ID != "smoke" {
			t.Fatalf("the architect's independent Dispatch read of the primary approval = %+v, %v; want version %d approved by smoke", approval, err, approvalVersion)
		}
		t.Logf("read Dispatch's saved approval of %s version %d", root.Key, approvalVersion)
	} else {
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
		dispatchCallAs(t, r.baseURL, http.MethodGet, "/api/v1/asks/"+ask.ID, nil, &saved, asSession)
		if got := saved.Ask; got.ID != ask.ID || got.IssueKey != owner.Key || got.State != "answered" || got.Answer.Text != answerText || got.Answer.User != "smoke" {
			t.Fatalf("the architect's independent Dispatch read of ask %s = %+v; want the person's saved answer %q on %s", ask.ID, got, answerText, owner.Key)
		}
		t.Logf("read Dispatch's saved answer to %s on %s", ask.ID, owner.Key)
	}
	checkParkedDecisionCopies(t, r, listener, root.Key, owner.Key, ask.ID)
	t.Logf("person's todo started %s's architect once with first task %q", root.Key, task)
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

func checkParkedDecisionCopies(t *testing.T, r *personHandoverRig, listener *controllerRoleListener, root, owner, ask string) {
	t.Helper()
	var pending int
	if err := r.pool.QueryRow(t.Context(), `select count(*) from outbox where issue in ($1, $2)
		and kind = 'controller_notice' and payload->>'kind' = 'parked-decision'`, root, owner).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if pending != 0 {
		t.Errorf("the daemon queued %d controller copies of the parked decision on %s", pending, owner)
	}
	for _, sent := range listener.publishes() {
		if strings.Contains(sent.Message, "parked-decision") || (ask != "" && strings.Contains(sent.Message, ask)) {
			t.Errorf("the listener received a copy of the parked decision: %q on %s", sent.Message, sent.Topic)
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
