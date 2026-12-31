package main

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/legionagents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
)

const finishedLegionRole = "legion-infra-infra-205-reviewer"

const finishedRoleSession = "ses-old-reviewer"

func withFinishedHandoff(t *testing.T, d *listenerDeps) {
	t.Helper()
	agents, err := legionagents.Open(t.Context(), d.client.Conn, legionagents.WithReplicas(1))
	if err != nil {
		t.Fatalf("open the legion agent registry: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := agents.Put(ctx, legionagents.Entry{
		SessionID: finishedRoleSession, LegionProject: "infra", Issue: "INFRA-205", Role: "reviewer",
		RoleToken: finishedLegionRole, Title: "Legion reviewer · INFRA-205", Harness: "omp",
		StartedAt: "2026-10-26T03:00:00Z",
	}); err != nil {
		t.Fatalf("record the stopped reviewer of a finished issue: %v", err)
	}
	if _, err := agents.PutProject(ctx, "infra", legionagents.Project{
		Answering: true, UpdatedAt: time.Now().UTC().Format("2006-01-02T15:04:05Z"),
	}); err != nil {
		t.Fatalf("state that the project answers: %v", err)
	}
	wrapped := newLegionAgentRegistry(agents)
	d.legionAgents = wrapped
	d.handoff = &legionHandoff{client: d.client, registry: d.registry, sessions: d.sessions, agents: wrapped, logger: logging.New("finished-role")}
	d.delivery.handoff = d.handoff
}

type handedPublishAnswer struct {
	contracts.Envelope
	Kept       bool     `json:"kept"`
	KeptReason string   `json:"kept_reason"`
	Recipient  string   `json:"recipient"`
	Warnings   []string `json:"warnings"`
}

func TestAPublishToAFinishedLegionRoleIsHandedToItsDaemonAndNotKept(t *testing.T) {
	t.Parallel()
	d, client := keptRoleDeps(t)
	withFinishedHandoff(t, d)
	logs := &cmdtest.LockedBuffer{}
	d.delivery.logger = logging.NewWithWriter("test", logs)
	counts := metrics.New()
	d.delivery.messagesDelivered = counts.NewCounter("test_messages_delivered", "test")

	recorder, _ := publishToRole(t, d, finishedLegionRole,
		`{"topic":"`+contracts.RoleTopicPrefix+finishedLegionRole+`","source":"agent","source_session":"ses-architect","message":"what did the review find?"}`)
	if recorder.Code != http.StatusOK {
		t.Fatalf("publish to a finished Legion role: status %d, body %s; want 200 delivered", recorder.Code, recorder.Body.String())
	}
	var answer handedPublishAnswer
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode the publish answer: %v", err)
	}
	if answer.Kept || answer.KeptReason != "" || answer.Recipient != finishedRoleSession {
		t.Fatalf("the answer is %+v, want it delivered to %s with nothing kept", answer, finishedRoleSession)
	}
	current := "INFRA." + finishedLegionRole
	if want := []string{finishedLegionRole + " is the old form of " + current + "; name " + current}; !slices.Equal(answer.Warnings, want) {
		t.Fatalf("the hand-off's warnings are %q, want %q", answer.Warnings, want)
	}
	assertNothingKept(t, client, finishedLegionRole)

	count, data := handoffs(t, client, finishedRoleSession)
	if count != 1 {
		t.Fatalf("the stream holds %d hand-offs for %s, want the one this publish made", count, finishedRoleSession)
	}
	wire := decodeHandoff(t, data)
	if wire.TargetSession != finishedRoleSession || wire.RoleToken != finishedLegionRole ||
		wire.OriginalTopic != contracts.RoleTopicPrefix+finishedLegionRole {
		t.Fatalf("the stored hand-off is %+v, want the publish's topic handed to the finished role's newest session", wire)
	}

	lines := linesIn(logs.String(), "listener publish role send", nil)
	if len(lines) != 1 || lines[0]["delivery_status"] != "handed_off" || lines[0]["reason"] != "handed_off" || lines[0]["session_id"] != finishedRoleSession {
		t.Fatalf("the publish's delivery lines are %v, want one with delivery_status and reason handed_off naming %s, the session it was handed to:\n%s",
			lines, finishedRoleSession, logs.String())
	}
	if body := string(counts.Text("test_messages_delivered")); !strings.Contains(body, `test_messages_delivered{delivery_status="handed_off"} 1`) {
		t.Fatalf("the listener's delivery count lacks the hand-off, delivery_status handed_off:\n%s", body)
	}
}
