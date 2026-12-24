package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

func TestARunningProjectReleaseCreditsOnlyATakeAndKeepsRefusalsOnTheirIssue(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		err      error
		late     bool
		ordinary bool
	}{
		{name: "the listener stores the ask"},
		{name: "the listener refuses the ask", err: notify.ErrMessageRefused{Status: http.StatusRequestEntityTooLarge, Message: "the message is too large"}},
		{name: "the take is too late", late: true},
		{name: "ordinary receipt after an old listener moves the ask", ordinary: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const issue, text = "LEGION-208", "Push your work before this project release."
			publisher := &outboxPublisher{err: tc.err}
			runner, _ := askRunner(t, publisher, map[claim.Role]string{claim.RoleImplementer: ""})
			outputs := captureNoticeOutputs(t, runner)
			token := mustClaimToken(t, issue, claim.RoleImplementer)
			var reached []claim.Token
			runner.release = &projectRelease{}
			runner.release.mark()
			bound := runner.now().Add(time.Minute)
			runner.release.recorded(releaseAskHook{id: 1, bound: bound,
				reached: func(token claim.Token) { reached = append(reached, token) }})
			row := leasedOutboxRow(t, runner.pool, runner.records, mustOutboxRow(t, issue,
				record.UpdateAsk{Role: claim.RoleImplementer, Round: projectReleaseRound(1), Pod: "uid-208", Text: text}, runner.now()))
			err := runner.execute(t.Context(), row)
			published := publisher.publishes()
			if len(published) != 1 || published[0].keep || published[0].topic != notify.RoleTopicPrefix+string(token) ||
				published[0].key != record.UpdateAskKey(token, row.ID, row.CreatedAt) {
				t.Fatalf("running release published %+v, want one original ask to %s", published, token)
			}
			if len(reached) != 0 {
				t.Fatalf("the release credited %v before any session took its ask", reached)
			}
			if tc.err != nil {
				if err != nil {
					t.Fatalf("the refused ask did not settle: %v", err)
				}
				posts := outputs.requireCount(t, issue, 1)
				if !strings.Contains(posts[0], text) || !strings.HasSuffix(posts[0], record.MessageMarker(row.ID)) {
					t.Fatalf("the fallback did not retain the original ask and row identity: %q", posts[0])
				}
				return
			}
			if !errors.Is(err, wait.ErrWaiting) {
				t.Fatalf("the stored ask did not wait for a take: %v", err)
			}
			outputs.requireCount(t, issue, 0)
			wrong := published[0]
			wrong.topic = notify.RoleTopicPrefix + string(mustClaimToken(t, issue, claim.RoleTester))
			reportTakingSession(t, runner, wrong, "ses-tester", bound.UnixMilli())
			if err := runner.execute(t.Context(), row); !errors.Is(err, wait.ErrWaiting) || len(reached) != 0 {
				t.Fatalf("the other role's take credited %v and returned %v, want no credit and a pending ask", reached, err)
			}
			if tc.ordinary {
				for _, deadline := range []int64{0, bound.UnixMilli() - 1, bound.UnixMilli() + 1} {
					reportTakingSession(t, runner, published[0], "ses-later-holder", deadline)
					if err := runner.execute(t.Context(), row); !errors.Is(err, wait.ErrWaiting) || len(reached) != 0 {
						t.Fatalf("a receipt naming deadline %d credited %v and returned %v; want the ask still waiting for deadline %d", deadline, reached, err, bound.UnixMilli())
					}
				}
				return
			}
			if tc.late {
				runner.now = func() time.Time { return bound.Add(time.Second) }
				reportTakingSession(t, runner, published[0], "ses-implementer", bound.UnixMilli())
				if err := runner.execute(t.Context(), row); err != nil {
					t.Fatalf("finish the untaken ask at the release bound: %v", err)
				}
				posts := outputs.requireCount(t, issue, 1)
				if len(reached) != 0 || len(publisher.publishes()) != 1 ||
					!strings.Contains(posts[0], text) || !strings.HasSuffix(posts[0], record.MessageMarker(row.ID)) {
					t.Fatalf("late take credited %v, with publishes %+v and posts %q; want just the original ask on the issue", reached, publisher.publishes(), posts)
				}
				return
			}
			replayBoundedReceipt(t, runner, published[0], "ses-implementer", bound.UnixMilli())
			if err := runner.execute(t.Context(), row); err != nil {
				t.Fatalf("finish the taken ask: %v", err)
			}
			if len(reached) != 1 || reached[0] != token || len(publisher.publishes()) != 1 {
				t.Fatalf("the take credited %v with %d publishes, want the original role and no repeat", reached, len(publisher.publishes()))
			}
		})
	}
}

func replayBoundedReceipt(t *testing.T, runner *outbox, sent outboxPublish, session string, deadline int64) {
	t.Helper()
	role, ok := strings.CutPrefix(sent.topic, notify.RoleTopicPrefix)
	if !ok {
		t.Fatalf("not a role topic: %s", sent.topic)
	}
	project := runner.dispatchProject
	topic := "notifications.legion." + project + ".reports"
	at := runner.now()
	key := listenerwire.RoleReceiptKey(role, "publish."+sent.key+":notifications.agent."+session, deadline)
	data, err := json.Marshal(listenerwire.Envelope{
		Source: "envoy", Topic: topic, EventID: "bounded-release-take", SourceEventID: "release-ask",
		DedupeKey: key, SourceDedupeKey: sent.key, IssuedAt: at.UnixMilli(),
		PayloadSummary: "a role took the release ask", Payload: "a role took the release ask", TraceID: "release-take",
	})
	if err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := store.Transact(t.Context(), runner.pool, func(ctx context.Context, tx pgx.Tx) error {
		given, _, err := record.NewStore().RecordUndecodable(ctx, tx, record.IntakeMessage{
			Project: project, Consumer: intake.NoticeReportConsumerName(project), Subject: topic, StreamSeq: 1, StoredAt: at, Payload: data,
		}, 1, "test receipt to replay", at)
		id = given.ID
		return err
	}); err != nil {
		t.Fatalf("record the listener's receipt: %v", err)
	}
	giveUps, err := intake.NewGiveUps(intake.Records{
		Pool: runner.pool, Spec: intake.ConsumerSpec{Project: project, Logger: runner.log},
		Repositories: func() []ghrepo.Repository { return nil },
	}, noticeReports{r: runner})
	if err != nil {
		t.Fatal(err)
	}
	replayed, err := giveUps.Replay(t.Context(), record.IntakeSelector{ID: id}, "test")
	if err != nil || len(replayed.Replayed) != 1 || replayed.Replayed[0].Outcome != intake.ReplayApplied {
		t.Fatalf("the listener's receipt %q replayed as %+v, %v; want one applied take", key, replayed, err)
	}
}

func TestAPodUpdateAskDoesNotMarkTheClaimUntilItsTake(t *testing.T) {
	t.Parallel()
	publisher := &outboxPublisher{}
	runner, _ := askRunner(t, publisher, map[claim.Role]string{claim.RoleTester: askedRound})
	row := askRow(t, runner, claim.RoleTester)
	if err := runner.execute(t.Context(), row); !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("the ask did not wait after storage: %v", err)
	}
	token := mustClaimToken(t, row.Issue, claim.RoleTester)
	if at := runner.supervisedClaim(token).UpdateTaskedAt; at != nil {
		t.Fatalf("the pod update ask gained a delivery mark at %v before any take", at)
	}
	published := publisher.publishes()
	if len(published) != 1 {
		t.Fatalf("got %d publishes, want one", len(published))
	}
	reportTakingSession(t, runner, published[0], "ses-tester")
	if err := runner.execute(t.Context(), row); err != nil {
		t.Fatalf("finish the taken ask: %v", err)
	}
	if at := runner.supervisedClaim(token).UpdateTaskedAt; at == nil || len(publisher.publishes()) != 1 {
		t.Fatalf("the matching receipt yielded mark %v and %d publishes, want a mark and no repeat", at, len(publisher.publishes()))
	}
}

func TestAnOwnerStepCreditsTheTakingSessionNotTheStoredSession(t *testing.T) {
	t.Parallel()
	at := time.Now().UTC()
	rig := newOwnerRig(t, ownerAt{state: supervise.StateIdle, stepped: at, started: at})
	publisher := &holderPublisher{}
	publisher.holdBy(func() string { return "ses-owner" })
	runner := &outbox{pool: rig.pool, records: rig.records, project: "legion", dispatchProject: "LEGION", trees: rig.st,
		supervisor: &supervisor{store: rig.st}, notices: publisher, log: quietLogger(), now: time.Now, coreNow: time.Now}
	step := record.NoticeStep{Task: rig.task, Kind: "step", Place: 5, Starts: 1}
	row := leasedOutboxRow(t, runner.pool, runner.records, mustOutboxRow(t, rig.issue.Key,
		record.Notice{Kind: "owner-step", Role: claim.RoleArchitect, Reason: "Accept the change.", OwnerStep: &step}, at))
	readMark := func() record.OwnerTold {
		t.Helper()
		var mark record.OwnerTold
		if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
			run, found, err := rig.records.RunOfNotice(ctx, tx, rig.issue.Key, step)
			if err != nil {
				return err
			}
			if !found {
				t.Fatal("the acceptance run is missing")
			}
			mark = run.OwnerTold
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return mark
	}
	if err := runner.execute(t.Context(), row); !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("the owner-step did not wait after storage: %v", err)
	}
	if mark := readMark(); mark != (record.OwnerTold{}) {
		t.Fatalf("the owner-step recorded %+v before any take", mark)
	}
	_, published := publisher.snapshot()
	if len(published) != 1 || published[0].holder != "ses-owner" {
		t.Fatalf("the listener did not store one notice for ses-owner: %+v", published)
	}
	reportTakingSession(t, runner, published[0], "ses-the-next-holder")
	if err := runner.execute(t.Context(), row); err != nil {
		t.Fatalf("finish the taken owner-step: %v", err)
	}
	if got := readMark(); got != (record.OwnerTold{Session: "ses-the-next-holder"}) {
		t.Fatalf("the owner-step credited %+v, want the receipt session alone", got)
	}
}

func TestAnOwnerStepOnItsIssueIsNotQueuedAgain(t *testing.T) {
	t.Parallel()
	at := time.Now().UTC()
	rig := newOwnerRig(t, ownerAt{state: supervise.StateIdle, stepped: at, started: at})
	publisher := &outboxPublisher{err: notify.ErrMessageRefused{Status: http.StatusRequestEntityTooLarge, Message: "the message is too large"}}
	runner := &outbox{pool: rig.pool, records: rig.records, project: "legion", dispatchProject: "LEGION", trees: rig.st,
		supervisor: &supervisor{store: rig.st}, notices: publisher, log: quietLogger(), now: time.Now, coreNow: time.Now}
	outputs := captureNoticeOutputs(t, runner)
	step := record.NoticeStep{Task: rig.task, Kind: "step", Place: 5, Starts: 1}
	row := leasedOutboxRow(t, runner.pool, runner.records, mustOutboxRow(t, rig.issue.Key,
		record.Notice{Kind: "owner-step", Role: claim.RoleArchitect, Reason: "Accept the change.", OwnerStep: &step}, at))
	if err := runner.execute(t.Context(), row); err != nil {
		t.Fatalf("take the refusal to the issue: %v", err)
	}
	if err := runner.finish(t.Context(), row); err != nil {
		t.Fatalf("finish the issue fallback: %v", err)
	}
	if posts := outputs.requireCount(t, rig.issue.Key, 1); !strings.HasSuffix(posts[0], record.MessageMarker(row.ID)) ||
		!strings.Contains(posts[0], "owner-step: Accept the change.") {
		t.Fatalf("the issue post did not carry the owner-step of original row %d: %q", row.ID, posts)
	}
	if _, err := intake.ApplyFact(rig.ctx, rig.pool, "supervise", "owner-ready-after-fallback",
		intake.ClaimReady{Issue: rig.issue.Key, Role: claim.RoleArchitect, Launch: 2},
		ownerEngine(t, rig.st, rig.records, at.Add(time.Minute))); err != nil {
		t.Fatalf("apply the owner becoming ready after fallback: %v", err)
	}
	if rows, _ := rig.told(); rows != 0 {
		t.Fatalf("the owner becoming ready queued %d owner-steps for the run already recorded on its issue", rows)
	}
	if _, err := intake.ApplyFact(rig.ctx, rig.pool, "sweep", "owner-silent-after-fallback",
		intake.WorkerSilent{Issue: rig.issue.Key, Role: claim.RoleArchitect, Generation: 1, LastStep: at, Bound: ownerBound},
		ownerEngine(t, rig.st, rig.records, at.Add(2*ownerBound))); err != nil {
		t.Fatalf("apply a later silent-owner sweep: %v", err)
	}
	if rows, _ := rig.told(); rows != 0 {
		t.Fatalf("the sweep queued %d owner-steps for the run already recorded on its issue", rows)
	}
}

func reportTakingSession(t *testing.T, r *outbox, sent outboxPublish, session string, deadlines ...int64) {
	t.Helper()
	role, ok := strings.CutPrefix(sent.topic, notify.RoleTopicPrefix)
	if !ok {
		t.Fatalf("not a role topic: %s", sent.topic)
	}
	report := intake.NoticeReport{Kind: intake.NoticeReportTaken, Role: role, Session: session, Key: sent.key, At: r.now()}
	if len(deadlines) != 0 {
		report.TakeBefore = deadlines[0]
	}
	id := "take/" + sent.key + "/" + role + "/" + strconv.FormatInt(report.TakeBefore, 10)
	if _, err := intake.ApplyFact(t.Context(), r.pool, "envoy", id, report, noticeReports{r: r}); err != nil {
		t.Fatalf("apply the matching take: %v", err)
	}
}
