package daemon

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestPhaseNewsUsesTheRetiredTasksExactReceipt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, session, artifact string
		wantItem                bool
	}{
		{name: "same session and artifact", session: "ses", artifact: reconcileDoc},
		{name: "replacement session", session: "replacement", artifact: reconcileDoc, wantItem: true},
		{name: "replacement artifact", session: "ses", artifact: "replacement-spec", wantItem: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, issue, worker := newPhaseFallbackRig(t)
			item := record.NewsItem{Step: record.DesignStepSpec, ArtifactID: reconcileDoc, From: new(4), To: 5}
			writePhaseFallbackOffer(r, worker, record.WorkerApprovalOffer{Key: "legacy-notice", Text: "Earlier worker notice", Items: []record.NewsItem{item}})
			r.owesOpening(reconcileChild, record.AudienceHolder)
			var receipts int
			r.runner.dispatch = &workerApprovalNoticeStub{changeSetDispatch: r.client,
				reply: func(method string, launch claim.TaskLaunch, session string, _ claim.TaskLaunchProof, key, text string) (report.TaskLaunchNoticeReceipt, error) {
					if method != http.MethodPut || launch.Issue != reconcileChild || session != "ses" || key != "legacy-notice" || text != "Earlier worker notice" {
						t.Fatalf("unexpected replay of the persisted offer: %s %s %s %s %q", method, launch.Issue, session, key, text)
					}
					receipts++
					return report.TaskLaunchNoticeReceipt{DeliveryState: report.TaskNoticeSent, EnvelopeID: "accepted"}, nil
				}}
			r.inTx(func(tx pgx.Tx) error {
				_, err := tx.Exec(r.ctx, `update task_agent_launches set ended_at = now() where claim_token = $1`, worker)
				return err
			})
			if err := r.runner.deliverWorkerApprovals(r.ctx, record.OutboxRow{Issue: reconcileRoot}); err != nil || receipts != 1 {
				t.Fatalf("replayed %d exact task receipts, want 1: %v", receipts, err)
			}
			if tc.session != "ses" || tc.artifact != reconcileDoc {
				r.inTx(func(tx pgx.Tx) error {
					if _, err := tx.Exec(r.ctx, `update claims set session = $2 where token = $1`, worker, tc.session); err != nil {
						return err
					}
					return r.records.PutGate(r.ctx, tx, record.DesignGate{Issue: reconcileRoot, Step: record.DesignStepSpec, ArtifactID: tc.artifact,
						LatestVersion: 5, ApprovedVersion: new(5), ApprovedMark: record.EventMark{Seq: 31}, EverOpened: true})
				})
				r.record(record.VersionPair{ArtifactID: tc.artifact, From: 4, To: 5}, "")
			}
			news := phaseFallbackStartNews(t, r, issue, worker)
			if len(news.Openings) != 1 || (len(news.Items) != 0) != tc.wantItem || len(news.Items) > 1 {
				t.Fatalf("phase news after the task ended = %+v, want one opening and approval item present=%t", news, tc.wantItem)
			}
			if tc.wantItem && news.Items[0].Artifact != tc.artifact {
				t.Fatalf("phase item has artifact %s, want %s", news.Items[0].Artifact, tc.artifact)
			}
		})
	}
}

func TestPhaseNewsLeavesTheOpeningForAProspectiveTaskOffer(t *testing.T) {
	t.Parallel()
	r, issue, worker := newPhaseFallbackRig(t)
	r.owesOpening(issue.Key, record.AudienceHolder)
	if news := phaseFallbackStartNews(t, r, issue, worker); !news.Empty() {
		t.Fatalf("the phase took news that the next task offer can carry: %+v", news)
	}
	if err := r.reconcile(0); err != nil {
		t.Fatal(err)
	}
	if starts, messages := r.newsStarts(), phaseFallbackMessages(t, r); len(starts)+len(messages) != 0 {
		t.Fatalf("the prospective offer's opening queued %d starts and %d messages", len(starts), len(messages))
	}

	r.inTx(func(tx pgx.Tx) error {
		_, err := tx.Exec(r.ctx, `update task_agent_launches set design_versions = jsonb_build_object('spec:' || $2::text, 5)
			where claim_token = $1`, worker, reconcileDoc)
		return err
	})
	if news := phaseFallbackStartNews(t, r, issue, worker); len(news.Openings) != 1 || len(news.Items) != 0 {
		t.Fatalf("the task owes no approval; phase news = %+v, want only the opening", news)
	}
}

func TestPhaseNewsFallsBackForAnOpeningTheLiveTaskOfferDoesNotCover(t *testing.T) {
	t.Parallel()
	r, issue, worker := newPhaseFallbackRig(t)
	r.owesOpening(issue.Key, record.AudienceHolder)
	opening := r.toldOf(issue.Key, record.AudienceHolder).Opening
	writePhaseFallbackOffer(r, worker, record.WorkerApprovalOffer{Key: "saved-notice", Text: "Task approval and opening",
		Items:     []record.NewsItem{{Step: record.DesignStepSpec, ArtifactID: reconcileDoc, From: new(4), To: 5}},
		PhaseNews: &record.DeliveryNews{Openings: []record.DeliveryOpening{{Issue: issue.Key, Audience: record.AudienceHolder, Seq: opening}}}})
	if news := phaseFallbackStartNews(t, r, issue, worker); !news.Empty() {
		t.Fatalf("the phase repeated the exact task approval or its saved opening: %+v", news)
	}
	if err := r.reconcile(0); err != nil {
		t.Fatal(err)
	}
	if starts, messages := r.newsStarts(), phaseFallbackMessages(t, r); len(starts)+len(messages) != 0 {
		t.Fatalf("the covered opening queued %d starts and %d messages, want neither", len(starts), len(messages))
	}

	r.owesOpening(issue.Key, record.AudienceHolder)
	separatelyOwed := r.toldOf(issue.Key, record.AudienceHolder).Opening
	if separatelyOwed == opening {
		t.Fatal("the second opening did not receive its own sequence")
	}
	news := phaseFallbackStartNews(t, r, issue, worker)
	if len(news.Openings) != 1 || news.Openings[0].Seq != separatelyOwed || len(news.Items) != 0 {
		t.Errorf("phase news with the later opening = %+v, want only opening %d", news, separatelyOwed)
	}
	machine, _, err := createPinnedForTest(t, r.sup, r.ctx, supervise.Claim{Token: worker, Project: "legion", Tree: reconcileRoot,
		Issue: issue.Key, Role: claim.RoleImplementer, Generation: 1, State: supervise.StateWorking, GivenEntry: 1,
		Session: "ses", SessionFile: "/sessions/ses.jsonl", Locator: pluginTestLocator(worker)})
	if err != nil {
		t.Fatal(err)
	}
	var sent []notify.Message
	r.runner.reportSender = func(_ context.Context, message notify.Message) error {
		sent = append(sent, message)
		return nil
	}
	if err := r.reconcile(0); err != nil {
		t.Fatal(err)
	}
	starts, messages := r.newsStarts(), phaseFallbackMessages(t, r)
	if len(starts) != 0 || len(messages) != 1 {
		t.Fatalf("the unmatched opening queued %d starts and %d messages, want zero starts and one message", len(starts), len(messages))
	}
	runLeased(t, r.runner, messages[0])
	message := oneMessage(t, sent, "ses", "opened")
	if strings.Contains(message.Text, "since version") || strings.Contains(message.Text, "Work the phase") {
		t.Fatalf("the opening message carried approval changes or a task: %q", message.Text)
	}
	if held := machine.Claim(); held.Generation != 1 || held.Session != "ses" || held.Pending != nil {
		t.Fatalf("the opening changed the worker's claim: %+v", held)
	}
	if told := r.toldOf(issue.Key, record.AudienceHolder); told.OpeningOwed || told.Versions[record.DesignStepSpec] != 4 {
		t.Fatalf("the opening message should settle only the opening: %+v", told)
	}
}

func TestPhaseOpeningRetryKeepsItsExactRecipientAndCredit(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"session", "opening", "none"} {
		t.Run(change, func(t *testing.T) {
			r, issue, worker := newPhaseFallbackRig(t)
			writePhaseFallbackOffer(r, worker, record.WorkerApprovalOffer{Key: "saved-notice", Text: "Task approval",
				Items: []record.NewsItem{{Step: record.DesignStepSpec, ArtifactID: reconcileDoc, From: new(4), To: 5}}})
			r.owesOpening(issue.Key, record.AudienceHolder)
			original := r.toldOf(issue.Key, record.AudienceHolder).Opening
			held := supervise.Claim{Token: worker, Project: "legion", Tree: reconcileRoot, Issue: issue.Key,
				Role: claim.RoleImplementer, Generation: 1, State: supervise.StateWorking, GivenEntry: 1,
				Session: "ses", SessionFile: "/sessions/ses.jsonl", Locator: pluginTestLocator(worker)}
			if _, _, err := createPinnedForTest(t, r.sup, r.ctx, held); err != nil {
				t.Fatal(err)
			}
			var sent []notify.Message
			r.runner.reportSender = func(_ context.Context, message notify.Message) error {
				sent = append(sent, message)
				if len(sent) == 1 {
					return errors.New("opening publish reply was lost")
				}
				return nil
			}
			if err := r.reconcile(0); err != nil {
				t.Fatal(err)
			}
			messages := phaseFallbackMessages(t, r)
			if len(messages) != 1 {
				t.Fatalf("queued %d opening messages, want one", len(messages))
			}
			id := messages[0]
			runLeased(t, r.runner, id)
			first := oneMessage(t, sent, "ses", "opened")
			retry, _, pending := rowUnder(t, r.pool, id)
			if !pending || retry.FirstPublish == nil {
				t.Fatalf("lost publish reply left no retained message: %+v", retry.FirstPublish)
			}
			if told := r.toldOf(issue.Key, record.AudienceHolder); !told.OpeningOwed || told.Opening != original {
				t.Errorf("lost publish reply changed opening debt: %+v", told)
			}

			switch change {
			case "session":
				held.Session, held.SessionFile, held.Generation = "replacement", "/sessions/replacement.jsonl", 2
				r.inTx(func(tx pgx.Tx) error {
					_, err := tx.Exec(r.ctx, `update claims set session = $2, session_file = $3, generation = $4 where token = $1`,
						worker, held.Session, held.SessionFile, held.Generation)
					return err
				})
				r.runner.supervisor, _ = newOutboxSupervisor(t, "legion", t.TempDir())
				if _, _, err := createPinnedForTest(t, r.runner.supervisor, r.ctx, held); err != nil {
					t.Fatal(err)
				}
			case "opening":
				r.owesOpening(issue.Key, record.AudienceHolder)
			}
			wanted := r.toldOf(issue.Key, record.AudienceHolder).Opening
			r.runner.now = func() time.Time { return retry.NextAt.Add(time.Second) }
			runLeased(t, r.runner, id)
			if _, _, pending := rowUnder(t, r.pool, id); pending {
				t.Error("opening row remained queued after its retry")
			}
			if change == "none" {
				oneMessage(t, sent[1:], "ses", "opened")
				if sent[1].IdempotencyKey != first.IdempotencyKey || sent[1].Text != first.Text {
					t.Errorf("retry sent different bytes or key: first %+v, retry %+v", first, sent[1])
				}
				if told := r.toldOf(issue.Key, record.AudienceHolder); told.OpeningOwed {
					t.Errorf("successful retry left the opening owed: %+v", told)
				}
				return
			}
			if len(sent) != 1 {
				t.Errorf("stale opening retried to %s: %+v", held.Session, sent[1:])
			}
			if told := r.toldOf(issue.Key, record.AudienceHolder); !told.OpeningOwed || told.Opening != wanted {
				t.Errorf("stale row changed the current opening debt: %+v", told)
			}
			var reconciles int
			if err := r.pool.QueryRow(r.ctx, `select count(*) from outbox where issue = $1 and kind = $2`,
				issue.Tree, record.OutboxKindDesignChanges).Scan(&reconciles); err != nil || reconciles != 1 {
				t.Errorf("stale row queued %d reconciles, want one: %v", reconciles, err)
			}
		})
	}
}

func newPhaseFallbackRig(t *testing.T) (*newsReconcileRig, record.Issue, claim.Token) {
	t.Helper()
	r := newNewsReconcileRig(t)
	issue := r.member(reconcileChild, reconcileRoot, phase.Implementing)
	r.told(reconcileRoot, record.AudienceHolder, 5)
	r.told(reconcileChild, record.AudienceHolder, 4)
	worker := r.holder(reconcileChild, claim.RoleImplementer, supervise.StateWorking, 1)
	r.bindApprovalWorker(reconcileChild, worker)
	r.record(reconcilePair, "")
	return r, issue, worker
}

func writePhaseFallbackOffer(r *newsReconcileRig, worker claim.Token, offer record.WorkerApprovalOffer) {
	r.t.Helper()
	r.inTx(func(tx pgx.Tx) error {
		_, err := tx.Exec(r.ctx, `update task_agent_launches set design_notice = $2::jsonb,
			design_start_versions = design_versions, design_versions_at = clock_timestamp() where claim_token = $1`, worker, offer)
		return err
	})
}

func phaseFallbackStartNews(t *testing.T, r *newsReconcileRig, issue record.Issue, worker claim.Token) record.DeliveryNews {
	t.Helper()
	request := record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleImplementer,
		Generation: 1, Phase: phase.Implementing, Task: "Continue the work."}
	started, err := r.runner.newsForStart(r.ctx, issue, request, worker)
	if err != nil {
		t.Fatal(err)
	}
	if len(started.news) == 0 {
		return record.DeliveryNews{}
	}
	news, err := heldNews(supervise.Claim{Token: worker}, started.news)
	if err != nil {
		t.Fatal(err)
	}
	return news
}

func phaseFallbackMessages(t *testing.T, r *newsReconcileRig) []int64 {
	t.Helper()
	rows, err := r.pool.Query(r.ctx, `select id from outbox where issue = $1 and kind = $2 order by id`, reconcileChild, record.OutboxKindAgentMessage)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatal(err)
	}
	return ids
}
