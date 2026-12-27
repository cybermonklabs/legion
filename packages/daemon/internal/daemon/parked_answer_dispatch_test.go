package daemon

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestAnApprovalOnAParkedRootDoesNotQueueIt(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"backlog", "icebox"} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()
			r := newPersonHandoverRig(t, 1)
			r.boot()
			root := r.create(asSession, "A proposed change", nil)
			root = r.setStatus(root.Key, status)
			r.addLabel(root.Key, asPerson, "legion")
			r.quiet(root.Key)

			review := r.approve(root.PrimaryArtifactID)
			r.applied(r.newestEvent(root.Key, "artifact.approved", func(e scratchEvent) bool { return e.version() == review.Version }))
			r.notQueued(root.Key, status, 0)
		})
	}
}

func TestAnAnswerOnAParkedRootStaysInDispatch(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"backlog", "icebox"} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()
			r := newPersonHandoverRig(t, 1)
			listener := newControllerRoleListener()
			listener.answer("ses-controller", notify.StateLive)
			server := httptest.NewServer(listener)
			t.Cleanup(server.Close)
			r.cfg.EnvoyURL = server.URL
			registerProjectControllerAs(t, r.cfg.PostgresDSN, r.cfg.Project, "ses-controller")
			root := r.create(asSession, "Orchard irrigation", map[string]any{"labels": []string{"legion"}})
			root = r.setStatus(root.Key, status)
			if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
				_, err := seedIssueAt(ctx, tx, record.NewStore(), record.Issue{
					Key: root.Key, Tree: root.Key, Project: r.cfg.Project, Title: root.Key, Generation: 1,
					Status: status, DispatchStatus: status, Rank: "U", HandedOver: true, LastDispatchSeq: root.LastSeq,
					LingerUntil: new(time.Now().Add(time.Hour)), Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main",
				}, phase.Done)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			r.boot()

			var ask scratchAsk
			dispatchCallAs(t, r.baseURL, http.MethodPost, "/api/v1/issues/"+root.Key+"/asks",
				map[string]any{"question": "Which rows need water first?"}, &ask, asSession)
			const answer = "Start with the north rows."
			dispatchCallAs(t, r.baseURL, http.MethodPost, "/api/v1/asks/"+ask.ID+"/answer",
				map[string]any{"text": answer, "expected_edited_at": nil}, nil, asPerson)
			r.applied(r.newestEvent(root.Key, "ask.answered", nil))
			r.notQueued(root.Key, status, 0)

			project, err := claim.ProjectToken(r.cfg.Project)
			if err != nil {
				t.Fatal(err)
			}
			topic := notify.RoleTopicPrefix + string(claim.ControllerToken(project))
			var pending bool
			if err := r.pool.QueryRow(t.Context(), `select exists (select 1 from outbox where issue = $1
				and kind = 'controller_notice' and payload->>'kind' = 'parked-decision')`, root.Key).Scan(&pending); err != nil {
				t.Fatal(err)
			}
			if pending {
				t.Error("the daemon queued a controller copy of the parked answer")
			}
			for _, message := range listener.publishes() {
				if message.Topic == topic && strings.HasPrefix(message.Message, "parked-decision on ") {
					t.Errorf("the controller received %q; want no parked answer", message.Message)
				}
			}

			r.handovers.hold(root.Key, 2)
			r.admit(root.Key)
			held := r.heldStartTask(root.Key)
			var text string
			if err := r.pool.QueryRow(t.Context(), `select task from pending_task_deliveries where claim_token = $1 and delivery_id = $2`,
				string(r.architectToken(root.Key)), held.ID).Scan(&text); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(text, ask.ID) {
				t.Errorf("the next architect's start copied the parked answer: %s", text)
			}
			if event := r.newestEvent(root.Key, "ask.answered", nil); !strings.Contains(string(event.Payload), answer) {
				t.Errorf("Dispatch answer after restart = %s; want %q", event.Payload, answer)
			}
		})
	}
}
