//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	coredaemon "github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// This focused proof runs real Dispatch, NATS, broker authentication, durable
// intake, workflow admission and the result outbox. It proves queued first work
// and accepted publication. Launching that work in the sandbox and driving the
// browser/commands belong to the integrated surface proof, not this test.
func TestForceStartBrokerPublishesTheDurableDecision(t *testing.T) {
	t.Parallel()
	natsURL := testnats.URL(t)
	r := newDispatchBrokerRigWithSettings(t, 15*time.Minute, natsURL, true)
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	project, err := claim.ProjectToken(rigP)
	if err != nil {
		t.Fatal(err)
	}
	subject, _ := r.daemonSubject()
	client, transport := r.daemonClient(subject)
	cfg := config.Config{Project: rigP, DispatchURL: r.url, DispatchTokenBroker: true, StateDir: t.TempDir(), AdmissionCap: 1, Projects: map[string]config.Project{rigP: {}}}
	st, err := store.Open(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	st.Pool().UseProject(cfg.Project)
	tokens := loginTokens{appauth.Implement: "legion-implementer[bot]", appauth.Review: "legion-reviewer[bot]"}
	w, err := openWorkflow(ctx, cfg, st, stateTestRun, project, transport, nil, newRepositories(cfg.Project, cfg.RepositoryRenames),
		appauth.NewInstalled(), quietLogger(), tokens, repositoriesGitHub(t), nil, "", time.Now, nil, nil, ownActs{}, coredaemon.Limits{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(w.stop)
	r.call(http.MethodPut, "/api/v2/projects/"+rigP+"/legion/daemon", true, map[string]any{"state_url": r.url}, http.StatusOK, nil)
	r.call(http.MethodPatch, "/api/v1/issues/"+r.pDaemon, true, map[string]any{"status": "todo", "labels_add": []string{"legion"}, "priority": 2}, http.StatusOK, nil)
	current, err := client.IssueRow(ctx, r.pDaemon)
	if err != nil {
		t.Fatal(err)
	}
	holder := rigP + "-999999"
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		for _, issue := range []record.Issue{
			{Key: holder, Project: rigP, Tree: holder, Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main", Generation: 1, Phase: phase.Implementing, Status: "in_progress", Priority: record.P2},
			{Key: r.pDaemon, Project: rigP, Tree: r.pDaemon, Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main", Title: current.Title, Generation: 1, Phase: phase.Admitted, Status: "todo", DispatchStatus: "todo", HandedOver: true, LastDispatchSeq: current.LastSeq, Priority: record.P2, Rank: current.Rank},
		} {
			if _, err := recordtest.SeedAt(ctx, tx, w.records, issue, issue.Phase); err != nil {
				return err
			}
		}
		return w.records.PutSlot(ctx, tx, record.Slot{Issue: holder, Index: 0, AdmittedAt: time.Now().UTC()})
	}); err != nil {
		t.Fatal(err)
	}
	nc := testnats.Connect(t, natsURL)
	js, err := jetstream.New(nc)
	if err != nil {
		t.Fatal(err)
	}
	consumers, err := intake.OpenConsumers(ctx, js, w.pool, intake.ConsumerSpec{
		Project: rigP, AckWait: time.Second * 15, Logger: quietLogger(), PrepareForceStart: w.prepareForceStart,
		ReadDispatchEvent: client.IssueEvent, ReadDispatchProjectEvent: client.ProjectEvent,
	})
	if err != nil {
		t.Fatal(err)
	}
	consuming, cancel := context.WithCancel(ctx)
	ended := make(chan error, 1)
	go func() { ended <- consumers.Run(consuming, w.handlers...) }()
	t.Cleanup(func() {
		cancel()
		if err := testwait.Receive(t, "durable Force start intake to stop", ended); err != nil {
			t.Error(err)
		}
	})
	type answer struct {
		status int
		body   []byte
		err    error
	}
	answers := make(chan answer, 1)
	go func() {
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, r.dispatch.base+"/api/v2/issues/"+r.pDaemon+"/force-start-requests", bytes.NewBufferString("{}"))
		if err != nil {
			answers <- answer{err: err}
			return
		}
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-Dispatch-User", r.broker.Operator)
		request.Header.Set("Idempotency-Key", uuid.NewString())
		response, err := r.direct.Do(request)
		if err != nil {
			answers <- answer{err: err}
			return
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		answers <- answer{response.StatusCode, body, err}
	}()
	id := testwait.Until(t, "the durable intake to commit a Force start decision", func() (string, bool) {
		var id string
		err := pool.QueryRow(ctx, `select request_id::text from force_start_decisions where issue = $1`, r.pDaemon).Scan(&id)
		return id, err == nil
	})
	saved, err := store.ReadOnly(ctx, w.pool, "read committed Force start", func(ctx context.Context, tx pgx.Tx) (*record.ForceStartDecision, error) {
		return w.records.ForceStartDecision(ctx, tx, id)
	})
	if err != nil || saved == nil || saved.Result.State != "started" {
		t.Fatalf("durable intake decision = %+v %v", saved, err)
	}
	started, err := store.ReadOnly(ctx, w.pool, "read queued first work", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		return w.records.InitialStartQueued(ctx, tx, r.pDaemon, 1)
	})
	if err != nil || !started {
		t.Fatalf("initial task and entry = %t %v", started, err)
	}
	runner := w.newOutbox(nil, nil, nil, w.gatedSteps, false)
	runner.hold = func(row record.OutboxRow) bool { return row.Kind != record.OutboxKindForceStartPublish }
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	received := testwait.Receive(t, "Dispatch's created request to report the daemon decision", answers)
	if received.err != nil || received.status != http.StatusCreated {
		t.Fatalf("Force start POST = %d %s %v", received.status, received.body, received.err)
	}
	var result dispatch.ForceStartResult
	if err := json.Unmarshal(received.body, &result); err != nil {
		t.Fatal(err)
	}
	if result.State != "started" || result.RequestID != id {
		t.Fatalf("broker-published decision = %+v", result)
	}
	recovered, err := client.ForceStartRequest(ctx, r.pDaemon, id)
	if err != nil || recovered.Result == nil || recovered.Result.State != "started" {
		t.Fatalf("recovered accepted decision = %+v %v", recovered, err)
	}
	var queued int
	if err := pool.QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = 'force_start_publish'`, r.pDaemon).Scan(&queued); err != nil {
		t.Fatal(err)
	}
	if queued != 0 {
		t.Fatal("the broker result outbox did not finish")
	}
}
