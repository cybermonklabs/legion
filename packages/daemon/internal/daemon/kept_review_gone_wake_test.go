package daemon

import (
	"context"
	"encoding/json"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// A kept review GitHub reports gone is given up at its pull request's recording through the
// engine's records (workflow.Engine.GiveUpGoneReview), and the controller notice that counts the
// give-up wakes its lane once the recording commits, as a consumer's give-up wakes it: the lane is
// woken once, for the project's controller notices, with the give-up and its notice committed by
// then. Without the wake, the notice waits for the lane's sweep, every outboxLease.
//
// Control: give the review up through the plain record (no wake in projectRecords), and the lane is
// never woken.
func TestAGoneKeptReviewsGiveUpWakesTheNoticeLaneOnceItCommits(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	ctx := context.Background()
	st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	defer st.Close()
	// A registered controller, since a give-up is counted in a notice only where one is.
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

	committed := func() (giveUps, notices int) {
		if err := pool.QueryRow(ctx, `select (select count(*) from intake_failures where give_up_reason = 'gone'),
			(select count(*) from outbox where kind = $1)`, string(record.OutboxKindControllerNotice)).Scan(&giveUps, &notices); err != nil {
			t.Errorf("count the committed give-ups and notices: %v", err)
		}
		return giveUps, notices
	}
	type wake struct {
		issue            string
		kind             record.OutboxKind
		giveUps, notices int
	}
	var mu sync.Mutex
	var wakes []wake
	log := slog.New(slog.DiscardHandler)
	records := projectRecords{Store: record.NewStore(), project: "CAPTURE", log: log, wake: func(issue string, kind record.OutboxKind) {
		giveUps, notices := committed()
		mu.Lock()
		wakes = append(wakes, wake{issue: issue, kind: kind, giveUps: giveUps, notices: notices})
		mu.Unlock()
	}}
	engine := workflow.New(records, workflow.Config{Project: "CAPTURE", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)

	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		given, ok, err := engine.GiveUpGoneReview(ctx, tx, id, "read review 901's body on acme/widgets#86: GitHub answered 404")
		if err != nil || !ok || given.NoticeID == 0 {
			t.Errorf("the give-up = %+v, %t, %v, want it given up and counted in a notice", given, ok, err)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(wakes) != 0 {
			t.Errorf("the lane was woken %v before the recording committed, want no wake until then", wakes)
		}
		return nil
	}); err != nil {
		t.Fatalf("the recording's transaction: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(wakes) != 1 || wakes[0] != (wake{issue: "CAPTURE", kind: record.OutboxKindControllerNotice, giveUps: 1, notices: 1}) {
		t.Fatalf("the lanes woken = %+v, want CAPTURE's controller notices once, with the give-up and its notice committed", wakes)
	}
}
