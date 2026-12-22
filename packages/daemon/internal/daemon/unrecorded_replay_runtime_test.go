package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The runtime-level runs of c-unrecorded-replay's R6 behaviours that no startDaemon test covers yet.
// Each fails when its behaviour breaks while every remaining test passes, so it stays until it is
// ported to the startDaemon rig.

// linkRead applies the read of #86 linked from CAPTURE-1 at point, under event id read, as the
// outbox's link read applies it, #86 open at head on branch.
func (r *replayRig) linkRead(read, branch, head string, point intake.StreamPoint) error {
	if _, err := r.pool.Exec(context.Background(), `insert into pull_request_links (issue, repo, number) values ('CAPTURE-1', 'acme/widgets', 86)
		on conflict do nothing`); err != nil {
		return err
	}
	fact := intake.PullRequestLinkReadDone{Issue: "CAPTURE-1", Repo: "acme/widgets", Number: 86, State: record.PullRequestOpen, HeadSHA: head,
		HeadRepo: "acme/widgets", BaseRepo: "acme/widgets", Branch: branch, Base: "main", URL: "https://github.com/acme/widgets/pull/86",
		StreamAt: point}
	_, err := intake.ApplyFact(context.Background(), r.w.pool, "outbox", "link-read:CAPTURE-1:86:"+read, fact, r.w.handlers...)
	return err
}

// A review already stored by an older daemon must not hold up a boot's pull request reads.
// The boot replays the review as a refresh and still applies a second pull request's settlement.
func TestRuntimeABootReplaysALegacyReviewAsARefresh(t *testing.T) {
	t.Parallel()
	r := newKindRig(t, "settlement")
	ctx := t.Context()
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return record.KeepPullRequestFact(ctx, tx, record.KeptPullRequestFact{
			Project: "CAPTURE", Repo: "acme/widgets", Number: 86, Kind: "review", Source: "github", EventID: "legacy-review-86",
			StreamCreated: keptStream, StreamSeq: 5, KeptAt: time.Now().UTC(),
			Fact: []byte(`{"Repo":"acme/widgets","Number":86,"HeadSHA":"` + captureHead + `","State":"approved","Author":"a-writer"}`),
		}, record.IntakeMessage{Consumer: "legion-go-CAPTURE-github", Subject: "notifications.github.acme.widgets.pr.86.review", StoredAt: keptStream})
	}); err != nil {
		t.Fatalf("store the legacy review: %v", err)
	}
	checks := intake.PullRequestChecks{Repo: "acme/widgets", Number: 87, HeadSHA: captureHead,
		Generation: 1, Snapshot: "head-settled", CheckRuns: []record.AttemptRun{{Name: "ci", ID: 17}}}
	if err := r.deliver(6, "checks-87", checks); err != nil {
		t.Fatalf("keep the settlement: %v", err)
	}
	for _, number := range []int{86, 87} {
		if got := keptOf(t, r.pool, number); got != 1 {
			t.Fatalf("before boot, #%d holds %d kept facts, want one", number, got)
		}
	}
	boot := intake.DaemonBooted{Boot: 1, Links: &intake.BootLinks{
		Issues: map[string]intake.IssueLinks{"CAPTURE-1": {Links: []intake.PullRequestLink{{Repo: "acme/widgets", Number: 86}, {Repo: "acme/widgets", Number: 87}}}},
		Reads:  []intake.PullRequestLinkReadDone{bootLinkRead(86, "legion/CAPTURE-1"), bootLinkRead(87, "contrib/widgets-87")},
	}}
	if err := r.w.applyBoot(ctx, boot); err != nil {
		t.Fatalf("boot with two link reads and a legacy review: %v", err)
	}
	for _, number := range []int{86, 87} {
		if got := keptOf(t, r.pool, number); got != 0 {
			t.Errorf("after boot, #%d holds %d kept facts, want none", number, got)
		}
	}
	pr := linkedRow(t, r.pool, "acme/widgets", 86)
	if pr == nil || pr.ReviewDecision != nil || pr.ReviewSeen != (record.ReviewOrder{}) {
		t.Errorf("#86 after boot = %+v, want it recorded without a verdict from its stored review", pr)
	}
	pr = linkedRow(t, r.pool, "acme/widgets", 87)
	if pr == nil || pr.CheckedHead != captureHead || pr.Snapshot != checks.Snapshot {
		t.Errorf("#87 after boot = %+v, want its kept settlement at %s", pr, captureHead)
	}
	if got := r.applies(); len(got) != 2 || !slices.Contains(got, "review requests changed") ||
		!slices.Contains(got, "settlement of "+captureHead[:7]) {
		t.Errorf("boot applied %q, want the review refresh and settlement", got)
	}
}

// A checks settlement that fails inside a recording transaction remains kept until its bound.
// Once expired, the same recording succeeds without applying the deleted settlement.
func TestRuntimeAFailedKeptSettlementIsDeletedAndCountedAtTheBound(t *testing.T) {
	t.Parallel()
	r := newKindRig(t, "settlement")
	ctx := t.Context()
	kept := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	clock := clocktest.New(kept)
	var logs syncBuffer
	js := testnats.JetStream(t)
	testnats.CreateStream(t, js, jetstream.StreamConfig{
		Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.>"}, MaxAge: 72 * time.Hour,
	})
	consumers, err := intake.OpenConsumers(ctx, js, r.pool, intake.ConsumerSpec{
		Project: "CAPTURE", Repositories: []ghrepo.Repository{ghrepo.MustParse("acme/widgets")}, AckWait: 10 * time.Second, NakDelay: time.Second,
		Logger: slog.New(slog.NewTextHandler(&logs, nil)), Clock: clock,
		ReadDispatchEvent:        dispatchtest.NoStoredEventsReader(t, "the bound test's consumers"),
		ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "the bound test's consumers"),
	})
	if err != nil {
		t.Fatalf("open the bound test's consumers: %v", err)
	}
	delivered := intake.WithStreamPositionForTests(ctx, "CAPTURE", intake.StreamPoint{Created: keptStream, Seq: 5}, kept)
	if _, err := intake.ApplyFact(delivered, r.pool, "github", "checks-86", replayFact("settlement"), r.w.handlers...); err != nil {
		t.Fatalf("keep the settlement: %v", err)
	}
	rejected := errors.New("cannot apply the kept settlement")
	r.w.handlers = append(r.w.handlers, applyFunc(func(_ context.Context, _ pgx.Tx, fact intake.Fact) (intake.Result, error) {
		if _, ok := fact.(intake.PullRequestChecks); ok {
			return intake.Result{}, rejected
		}
		return intake.Result{}, nil
	}))
	at := intake.StreamPoint{Created: keptStream, Seq: 11}
	for _, hours := range []int{1, 24, 71} {
		clock.Set(kept.Add(time.Duration(hours) * time.Hour))
		if err := r.linkRead(fmt.Sprintf("failing-%d", hours), "legion/CAPTURE-1", captureHead, at); !errors.Is(err, rejected) {
			t.Fatalf("link read after %d hours: %v, want the settlement's failure", hours, err)
		}
		if pr, n := linkedRow(t, r.pool, "acme/widgets", 86), keptOf(t, r.pool, 86); pr != nil || n != 1 {
			t.Fatalf("after %d hours, #86 = %+v with %d kept facts, want no row and one kept settlement", hours, pr, n)
		}
		if deleted, err := consumers.DeleteExpiredKeptFacts(ctx); err != nil || deleted != 0 {
			t.Fatalf("deletion pass after %d hours: %d, %v; want none", hours, deleted, err)
		}
	}
	clock.Set(kept.Add(72 * time.Hour))
	if deleted, err := consumers.DeleteExpiredKeptFacts(ctx); err != nil || deleted != 1 {
		t.Fatalf("deletion pass at the bound: %d, %v; want one expired settlement", deleted, err)
	}
	if log := logs.String(); !strings.Contains(log, intake.KeptFactsDeletedLine) || !strings.Contains(log, "deleted=1") {
		t.Fatalf("deletion log = %q, want one counted deletion", log)
	}
	if err := r.linkRead("after-the-bound", "legion/CAPTURE-1", captureHead, at); err != nil {
		t.Fatalf("link read after the bound: %v", err)
	}
	if pr := linkedRow(t, r.pool, "acme/widgets", 86); pr == nil || pr.CheckedHead != "" {
		t.Fatalf("#86 after the bound = %+v, want it recorded without the expired settlement", pr)
	}
}

// The daemon's own synchronize has no stream position. It must still wait for the recorder
// to replay an earlier settlement under the same pull request identity lock.
//
//nolint:paralleltest // intake.UseTestHooks sets the process's hooks.
func TestRuntimeAFollowHeadSynchronizeWaitsBehindAKeptSettlement(t *testing.T) {
	order := newKindRig(t, "settlement")
	pool, w := order.pool, order.w
	if err := order.deliver(5, "checks-86", replayFact("settlement")); err != nil {
		t.Fatalf("keep the check settlement: %v", err)
	}
	const recorderID = "link-read:CAPTURE-1:86:serialize"
	held, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	restore := intake.UseTestHooks(intake.TestHooks{Unserialized: true, AfterPullRequestKeys: func(_ context.Context, _, eventID string, _ intake.Fact) {
		if eventID == recorderID {
			once.Do(func() { close(held); <-release })
		}
	}})
	defer restore()
	recorded, followed := make(chan error, 1), make(chan error, 1)
	go func() {
		recorded <- order.linkRead("serialize", "legion/CAPTURE-1", captureHead, intake.StreamPoint{Created: keptStream, Seq: 11})
	}()
	select {
	case <-held:
	case err := <-recorded:
		t.Fatalf("the recorder ended before its hold: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("the recorder never reached its hold")
	}
	go func() {
		head := intake.PullRequestSynchronized{Repo: "acme/widgets", Number: 86, Branch: "legion/CAPTURE-1", Before: captureHead, Sender: "author",
			HeadSHA: replayMovedHead}
		_, err := intake.ApplyFact(context.Background(), w.pool, "github", "head-read:86", head, w.handlers...)
		followed <- err
	}()
	if !testwait.Holds(10*time.Second, 20*time.Millisecond, func() bool {
		select {
		case err := <-followed:
			followed <- err
			return true
		default:
			return identityLockWaiters(t, pool) > 0
		}
	}) {
		t.Fatal("the followHead synchronize neither waited on #86's identity nor committed")
	}
	close(release)
	for name, done := range map[string]chan error{"the recorder": recorded, "the followHead synchronize": followed} {
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
		case <-time.After(20 * time.Second):
			t.Fatalf("%s did not end", name)
		}
	}
	if want, got := []string{"link read", "settlement of " + captureHead[:7], "synchronize to " + replayMovedHead[:7]}, order.applies(); !slices.Equal(got, want) {
		t.Fatalf("the facts applied in order %q, want %q: the kept settlement must precede the followHead synchronize", got, want)
	}
	if _, pr := capturePhase(t, pool); pr == nil || pr.HeadSHA != replayMovedHead {
		t.Fatalf("#86 = %+v, want it at the followed head %s", pr, replayMovedHead)
	}
}
