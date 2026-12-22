package daemon

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// A kept review's give-up makes the issue notice visible before waking the notice lane.
func TestAGoneKeptReviewsGiveUpWakesTheNoticeLaneOnceItCommits(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	ctx := context.Background()
	st, err := store.Open(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	defer st.Close()
	// A registered controller does not change the recipient of the review's notice.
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
	const issue = "CAPTURE-3"
	// The original webhook used GitHub's new spelling. The recorded PR is under the old
	// name, with no configured alias; routing cannot use a second lookup by webhook name.
	const payload = `{"source":"github","payload":"{\"kind\":\"review\",\"repo\":\"acme/widgets-renamed\",\"number\":\"86\"}"}`

	review, err := json.Marshal(intake.PullRequestReview{Repo: "acme/widgets", Number: 86, ID: 901, State: "approved", Author: "legion-review[bot]",
		BodyTruncated: true, Body: "approved"})
	if err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := recordtest.SeedAt(ctx, tx, record.NewStore(), record.Issue{Key: issue, Tree: issue, Project: "CAPTURE",
			Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main", Generation: 1, Title: "Owns the review", Status: "in_progress", Rank: "M"}, phase.Implementing); err != nil {
			return err
		}
		if err := record.NewStore().PutPullRequest(ctx, tx, record.PullRequest{Issue: issue, Repo: "acme/widgets", Number: 86,
			Branch: "legion/CAPTURE-3", HeadSHA: "head", State: record.PullRequestOpen, Failing: []string{}}); err != nil {
			return err
		}
		if err := record.KeepPullRequestFact(ctx, tx, record.KeptPullRequestFact{Project: "CAPTURE", Repo: "acme/widgets", Number: 86, Kind: "review",
			Source: "github", EventID: "review-86-gone", StreamCreated: time.Now().Add(-time.Hour), StreamSeq: 5, Fact: review, KeptAt: time.Now()},
			record.IntakeMessage{Project: "CAPTURE", Consumer: "legion-go-CAPTURE-github", Subject: "notifications.github.acme.widgets-renamed.pr.86.review",
				StreamSeq: 5, StoredAt: time.Now().Add(-time.Minute), Payload: []byte(payload)}); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `select id from kept_pull_request_facts where event_id = 'review-86-gone'`).Scan(&id)
	}); err != nil {
		t.Fatalf("keep the review: %v", err)
	}

	committed := func() (giveUps, notices int) {
		if err := pool.QueryRow(ctx, `select (select count(*) from intake_failures where give_up_reason = 'gone'),
			(select count(*) from outbox where kind = 'notice' and issue = $1 and payload->>'kind' = 'event-given-up')`, issue).Scan(&giveUps, &notices); err != nil {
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
		given, ok, err := engine.GiveUpGoneReview(ctx, tx, issue, id, "read review 901's body on acme/widgets#86: GitHub answered 404")
		if err != nil || !ok || given.EventID != "review-86-gone" || string(given.Payload) != payload {
			t.Errorf("the give-up = %+v, %t, %v, want the review's give-up with its full message", given, ok, err)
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
	if len(wakes) != 1 || wakes[0] != (wake{issue: issue, kind: record.OutboxKindNotice, giveUps: 1, notices: 1}) {
		t.Fatalf("the lanes woken = %+v, want %s's notice lane once, with the give-up and its notice committed", wakes, issue)
	}
}

func TestAGoneKeptReviewReachesTheIssuesArchitect(t *testing.T) {
	b := newReplayBoot(t)
	r := b.row(replayRowSpec{name: "gone-review-architect", at: phase.Reviewing, reviewer: true})
	b.boot(nil)
	r.runs(t)

	review := r.publishKind("review", "")
	r.awaitMark("github", review)
	if kept := r.kept(); len(kept) != 1 || kept[0] != "review" {
		t.Fatalf("kept facts before opening the pull request = %v, want the review", kept)
	}
	r.pull.failPermission(http.StatusGone)
	opened := r.publishKind("opened", "")
	r.awaitMark("github", opened)
	r.awaitRecorded("the pull request recorded after GitHub reported the kept review gone")
	given := r.giveUpOf(review)
	stored := r.storedMessage(review)
	if given.reason != string(record.GiveUpGone) || !given.open || given.subject != stored.Subject || string(given.payload) != string(stored.Data) {
		t.Fatalf("the give-up = %+v, want the gone review's original event", given)
	}
	notices := writtenNotices(t, b.pool, r.key, record.EventGivenUpNotice)
	if len(notices) != 1 || notices[0].Role != claim.RoleArchitect || notices[0].Claim != "" ||
		!strings.Contains(notices[0].Reason, review) {
		t.Fatalf("notices written for %s = %+v, want one to its architect naming review event %s", r.key, notices, review)
	}
	var batches int
	if err := b.pool.QueryRow(t.Context(), `select count(*) from outbox_written where kind = 'controller_notice' and payload->>'kind' = 'intake-gave-up'`).Scan(&batches); err != nil || batches != 0 {
		t.Fatalf("controller batches = %d, %v, want none", batches, err)
	}
}
