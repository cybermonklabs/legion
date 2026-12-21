package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/notice"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// The daemon a workflow configuration boots serves the give-up routes over its own intake: a
// give-up recorded in its store is discarded through the operator's route and answered with its
// id, rather than the 503 of a daemon that runs no intake, and the replay of another answers how
// it ended, closing it as the operator's.
func TestTheBootedDaemonsIntakeRoutesReachItsGiveUps(t *testing.T) {
	t.Parallel()
	cfg := workflowConfig(t, workflowNATS(t))
	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	d := startDaemon(t, cfg, o)

	ctx := context.Background()
	raw, err := pgxpool.New(ctx, cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the daemon's database: %v", err)
	}
	pool := store.NewPool(raw)
	t.Cleanup(pool.Close)
	// Two messages of the daemon's Dispatch durable that did not decode, given up at their first
	// delivery. The second's subject names an issue of another project, which a replay decodes to
	// no fact.
	given := func(seq uint64, key string) record.IntakeFailure {
		t.Helper()
		message := record.IntakeMessage{Project: cfg.Project, Consumer: "legion-go-" + cfg.Project + "-dispatch",
			Subject: "notifications.dispatch.issue." + key + ".issue.updated", StreamSeq: seq, StoredAt: time.Now().Add(-time.Hour).UTC(),
			Payload: []byte(`{`)}
		var failure record.IntakeFailure
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			failure, _, err = record.NewStore().RecordUndecodable(ctx, tx, message, 1, "decode Envoy envelope: unexpected end of JSON input", time.Now().UTC())
			return err
		}); err != nil {
			t.Fatalf("record the give-up at %d: %v", seq, err)
		}
		return failure
	}
	discarded := given(1, cfg.Project+"-1")
	replayed := given(2, "OTHER-1")

	status, body := d.request(http.MethodPost, "/legion/v1/operator/intake/discard",
		api.OperatorIntakeDiscardRequest{IntakeSelection: api.IntakeSelection{GiveUp: discarded.ID}, Reason: "a test discard"}, true)
	var discard api.IntakeDiscardResponse
	if status != http.StatusOK || json.Unmarshal(body, &discard) != nil || !slices.Equal(discard.Discarded, []int64{discarded.ID}) {
		t.Fatalf("the discard of %d = %d %s, want 200 naming it", discarded.ID, status, body)
	}

	status, body = d.request(http.MethodPost, "/legion/v1/operator/intake/replay",
		api.OperatorIntakeReplayRequest{IntakeSelection: api.IntakeSelection{GiveUp: replayed.ID}}, true)
	var replay api.IntakeReplayResponse
	if status != http.StatusOK || json.Unmarshal(body, &replay) != nil || len(replay.Replayed) != 1 ||
		replay.Replayed[0].ID != replayed.ID || replay.Replayed[0].Outcome != intake.ReplayNoFact {
		t.Fatalf("the replay of %d = %d %s, want 200 answering it no fact", replayed.ID, status, body)
	}

	for id, how := range map[int64]record.IntakeClosedHow{discarded.ID: record.IntakeDiscarded, replayed.ID: record.IntakeNoFact} {
		var closedHow, closedBy string
		if err := pool.QueryRow(ctx, `select coalesce(closed_how, ''), coalesce(closed_by, '') from intake_failures where id = $1`, id).
			Scan(&closedHow, &closedBy); err != nil {
			t.Fatalf("read give-up %d: %v", id, err)
		}
		if closedHow != string(how) || closedBy != "operator" {
			t.Errorf("give-up %d closed as %q by %q, want %s by the operator", id, closedHow, closedBy, how)
		}
	}
}

func TestAReplayedNoticeReportSettlesTheOriginalNotice(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	cfg := workflowConfig(t, workflowNATS(t))
	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	d := startDaemon(t, cfg, o)
	raw, err := pgxpool.New(ctx, cfg.PostgresDSN)
	if err != nil {
		t.Fatal(err)
	}
	pool := store.NewPool(raw)
	t.Cleanup(pool.Close)
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	issue := cfg.Project + "-1"
	token, err := claim.NewToken(project, issue, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	records := record.NewStore()
	at := time.Now().UTC()
	row := mustOutboxRow(t, issue, record.Notice{Kind: "phase-finished", Role: claim.RoleArchitect}, at.Add(24*time.Hour))
	var failed int64
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.Enqueue(ctx, tx, row); err != nil {
			return err
		}
		var id int64
		if err := tx.QueryRow(ctx, `select id from outbox where project = $1 and issue = $2 and kind = 'notice'`, cfg.Project, issue).Scan(&id); err != nil {
			return err
		}
		nid, key := record.NoticeID(id), record.OutboxKey(id)
		target := notice.RoleTarget(string(token))
		now := core.Time(at.UnixMilli())
		// The old daemon stored this notice with Envoy but gave up applying its report. Leave
		// its original row and the state a completed 200 actually persists.
		state := noticeRun{State: notice.State{Now: now}, NoticeRaises: record.NoticeRaises{Raised: []string{nid}}, Keys: map[string]string{nid: key}}
		limits := (&outbox{}).noticeLimits()
		applyNotice(limits, &state, notice.HolderEvent(target, notice.Holder{State: notice.Running, Eligible: true}, now))
		applyNotice(limits, &state, notice.RaiseEvent(nid, target, notice.Plain, now))
		applyNotice(limits, &state, notice.ResultEvent(nid, 1, notice.Outcome{Kind: notice.Stored}, now))
		if len(state.State.Notices) != 1 {
			return fmt.Errorf("the stored-result fixture held %d notices, want one", len(state.State.Notices))
		}
		state.Owed = nil // The Envoy send and its 200 are already settled.
		body, err := json.Marshal(state)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into core_obligation_tables (core, project, state)
			values ('notice', $1, $2) on conflict (core, project) do update set state = $2`, cfg.Project, body); err != nil {
			return err
		}
		topic := "notifications.legion." + cfg.Project + ".reports"
		report, err := json.Marshal(map[string]any{
			"source": "envoy", "topic": topic, "event_id": "the-given-up-notice-take", "source_event_id": "notice-send",
			"dedupe_key":        "envoy.receipt." + cfg.Project + "." + string(token) + ".send:notifications.agent.ses_arch",
			"source_dedupe_key": key, "issued_at": at.UnixMilli(), "payload": "the session took the message",
		})
		if err != nil {
			return err
		}
		failure, _, err := records.RecordUndecodable(ctx, tx, record.IntakeMessage{Project: cfg.Project,
			Consumer: "legion-go-" + cfg.Project + "-notice-reports", Subject: topic, StreamSeq: 1, StoredAt: at, Payload: report},
			1, "the prior intake never applied the receipt", at)
		failed = failure.ID
		return err
	}); err != nil {
		t.Fatalf("seed the held notice and its unapplied take: %v", err)
	}
	code, body := d.request(http.MethodPost, "/legion/v1/operator/intake/replay",
		api.OperatorIntakeReplayRequest{IntakeSelection: api.IntakeSelection{GiveUp: failed}}, true)
	var replay api.IntakeReplayResponse
	if code != http.StatusOK || json.Unmarshal(body, &replay) != nil || len(replay.Replayed) != 1 ||
		replay.Replayed[0].ID != failed || replay.Replayed[0].Outcome != intake.ReplayApplied {
		t.Fatalf("replay of %d = %d %s, want 200 with that report applied", failed, code, body)
	}
	var still int
	if err := pool.QueryRow(ctx, `select coalesce(jsonb_array_length(nullif(state#>'{state,Notices}', 'null'::jsonb)), 0)
		from core_obligation_tables where core = 'notice' and project = $1`, cfg.Project).Scan(&still); err != nil {
		t.Fatalf("read the replayed notice's state: %v", err)
	}
	if still != 0 {
		t.Fatalf("the API closed the replay as applied while the core still held %d notice(s)", still)
	}
}
