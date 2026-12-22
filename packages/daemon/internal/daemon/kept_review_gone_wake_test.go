package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestAGoneKeptReviewsGiveUpAndFaultCommitTogetherWithoutAControllerNotice(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	ctx := context.Background()
	st, err := store.Open(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	defer st.Close()
	token, err := claim.ProjectToken("CAPTURE")
	if err != nil {
		t.Fatal(err)
	}
	generation, err := st.MintController(ctx, token, []byte("capability"))
	if err != nil {
		t.Fatalf("mint the controller capability: %v", err)
	}
	if ok, err := st.RegisterController(ctx, token, generation, "ses-controller", []byte("secret"), time.Now(), 0); err != nil || !ok {
		t.Fatalf("register the controller = %t, %v", ok, err)
	}

	review, err := json.Marshal(intake.PullRequestReview{Repo: "acme/widgets", Number: 86, ID: 901, State: "approved", Author: "legion-review[bot]",
		BodyTruncated: true, Body: "approved"})
	if err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := record.KeepPullRequestFact(ctx, tx, record.KeptPullRequestFact{Project: "CAPTURE", Repo: "acme/widgets", Number: 86, Kind: "review",
			Source: "github", EventID: "review-86-gone", StreamCreated: time.Now().Add(-time.Hour), StreamSeq: 5, Fact: review, KeptAt: time.Now()},
			record.IntakeMessage{Project: "CAPTURE", Consumer: "legion-go-CAPTURE-github", Subject: "notifications.github.acme.widgets.pr.86.review",
				StreamSeq: 5, StoredAt: time.Now().Add(-time.Minute), Payload: []byte(`{"kind":"review"}`)}); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `select id from kept_pull_request_facts where event_id = 'review-86-gone'`).Scan(&id)
	}); err != nil {
		t.Fatalf("keep the review: %v", err)
	}

	const reason = "read review 901's body on acme/widgets#86: GitHub answered 404"
	var wakes []record.OutboxKind
	log := slog.New(slog.DiscardHandler)
	records := projectRecords{Store: record.NewStore(), project: "CAPTURE", log: log, wake: func(_ string, kind record.OutboxKind) {
		wakes = append(wakes, kind)
	}}
	engine := workflow.New(records, workflow.Config{Project: "CAPTURE", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)

	apply := func(ctx context.Context, tx pgx.Tx) error {
		given, ok, err := engine.GiveUpGoneReview(ctx, tx, id, reason)
		if err != nil || !ok || given.NoticeID != 0 || given.GiveUpReason != record.GiveUpGone {
			t.Fatalf("give-up = %+v, %t, %v; want the gone review with no controller notice", given, ok, err)
		}
		return nil
	}
	rollback := errors.New("abort the review give-up")
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := apply(ctx, tx); err != nil {
			return err
		}
		return rollback
	}); !errors.Is(err, rollback) {
		t.Fatalf("roll back the give-up: %v", err)
	}
	var kept, faults, copies int
	if err := pool.QueryRow(ctx, `select (select count(*) from kept_pull_request_facts),
		(select count(*) from operator_faults), (select count(*) from outbox where kind = 'controller_notice')`).
		Scan(&kept, &faults, &copies); err != nil || kept != 1 || faults != 0 || copies != 0 {
		t.Fatalf("after rollback, kept/faults/controller notices = %d/%d/%d, %v; want 1/0/0", kept, faults, copies, err)
	}
	if err := store.Transact(ctx, pool, apply); err != nil {
		t.Fatal(err)
	}
	var matched int
	if err := pool.QueryRow(ctx, `select (select count(*) from kept_pull_request_facts),
		(select count(*) from outbox where kind = 'controller_notice'),
		(select count(*) from operator_faults f join intake_failures i on i.id = (f.evidence->'giveUps'->0->>'id')::bigint
			where f.issue = 'CAPTURE' and f.kind = 'intake-gave-up' and (f.evidence->>'count')::int = 1
				and i.give_up_reason = 'gone' and i.last_error = $1 and f.evidence->'giveUps'->0->>'lastError' = $1)`, reason).
		Scan(&kept, &copies, &matched); err != nil || kept != 0 || copies != 0 || matched != 1 || len(wakes) != 0 {
		t.Fatalf("after commit, kept/controller notices/matching faults = %d/%d/%d, %v; wakes %v; want 0/0/1 and no wake", kept, copies, matched, err, wakes)
	}
}
