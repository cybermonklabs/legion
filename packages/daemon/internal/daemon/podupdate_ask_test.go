package daemon

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

const (
	askedRound = "pod:9d3f0c7a"
	askedPod   = "9d3f0c7a"
	askedText  = "The daemon must replace the pod that runs this issue's roles. The reasons are: image a, now b."
)

const (
	askPublishedLine = "outbox update ask published to the role topic"
	askLeftLine      = "outbox update ask finished without a publish: the claim no longer records its round"
	askSuspendedLine = "outbox update ask finished without a publish: the daemon suspended the claim"
	askAnsweredLine  = "outbox update ask finished without a publish: the role has answered its round"
)

func askRunner(t *testing.T, publisher outboxNotices, rounds map[claim.Role]string) (*outbox, *syncBuffer) {
	t.Helper()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	putOutboxIssue(t, pool, records, record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: "LEGION-208", Title: "Asked", Phase: phase.Implementing, Generation: 1, Status: "in_progress"})
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	for role, round := range rounds {
		if _, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{Token: mustClaimToken(t, "LEGION-208", role), Project: "legion",
			Tree: "LEGION-208", Issue: "LEGION-208", Role: role, State: supervise.StateReady, UpdateRound: round}, ""); err != nil {
			t.Fatalf("create the %s's claim: %v", role, err)
		}
	}
	logs := &syncBuffer{}
	log := jsonLogger(logs)
	return &outbox{project: "legion", dispatchProject: "LEGION", pool: pool, records: records, notices: publisher, supervisor: sup,
		dispatch: &noticeDispatch{}, log: log, now: time.Now, alerts: noticeAlertsForTest(t, log), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}, logs
}

func askRow(t *testing.T, runner *outbox, role claim.Role) record.OutboxRow {
	t.Helper()
	return leasedOutboxRow(t, runner.pool, runner.records,
		mustOutboxRow(t, "LEGION-208", record.UpdateAsk{Role: role, Round: askedRound, Pod: askedPod, Text: askedText}, time.Now()))
}

func TestPodUpdateAskReachesEachRoleOnItsOwnTopic(t *testing.T) {
	t.Parallel()
	for _, role := range []claim.Role{claim.RoleTester, claim.RoleArchitect} {
		t.Run(string(role), func(t *testing.T) {
			publisher := &outboxPublisher{}
			runner, logs := askRunner(t, publisher, map[claim.Role]string{role: askedRound})
			row := askRow(t, runner, role)
			if err := runner.execute(context.Background(), row); !errors.Is(err, wait.ErrWaiting) {
				t.Fatalf("run the ask to the %s = %v, want the wait for Envoy's receipt of the publish", role, err)
			}
			sessionsTakeDelivered(t, runner, publisher.delivered(), time.Now())
			if err := runner.execute(context.Background(), row); err != nil {
				t.Fatalf("run the ask to the %s after Envoy's receipt = %v, want the row finished", role, err)
			}
			token := mustClaimToken(t, "LEGION-208", role)
			topic := notify.RoleTopicPrefix + string(token)
			published := publisher.publishes()
			if len(published) != 1 {
				t.Fatalf("publishes = %#v, want the one ask", published)
			}
			if got := published[0]; got.topic != topic || got.message != askedText || got.payload != any(askedText) {
				t.Fatalf("the ask went as %#v, want %q on %s", got, askedText, topic)
			}
			other := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
			if key := published[0].key; key != record.UpdateAskKey(token, row.ID, row.CreatedAt) || !record.IsUpdateAskKey(token, key) || record.IsUpdateAskKey(other, key) {
				t.Fatalf("the ask went under the key %q, want the %s's update-ask key of row %d, %q, which the implementer's claim does not read as its own",
					key, role, row.ID, record.UpdateAskKey(token, row.ID, row.CreatedAt))
			}
			lines := loggedLines(t, logs.String(), `"msg":"`+askPublishedLine+`"`)
			if len(lines) != 1 {
				t.Fatalf("lines %q = %d in\n%s\nwant one", askPublishedLine, len(lines), logs.String())
			}
			want := map[string]any{"row": float64(row.ID), "issue": "LEGION-208", "round": askedRound, "pod": askedPod, "claim": string(token), "role": string(role), "topic": topic}
			for field, value := range want {
				if lines[0][field] != value {
					t.Errorf("the line's %s = %v, want %v", field, lines[0][field], value)
				}
			}
			if lines[0]["level"] != "INFO" {
				t.Errorf("the line's level = %v, want INFO", lines[0]["level"])
			}
			t.Logf("the %s was asked on %s: %v", role, topic, lines[0])
		})
	}
}

func TestPodUpdateAskNobodyHoldsIsKeptForTheRolesNextSession(t *testing.T) {
	t.Parallel()
	token := mustClaimToken(t, "LEGION-208", claim.RoleTester)
	topic := notify.RoleTopicPrefix + string(token)
	publisher := &holderPublisher{}
	publisher.setAbsent(topic)
	runner, logs := askRunner(t, publisher, map[claim.Role]string{claim.RoleTester: askedRound})
	row := askRow(t, runner, claim.RoleTester)
	if err := runner.execute(context.Background(), row); !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("the ask no session holds = %v, want the wait for Envoy's receipt of the kept ask", err)
	}
	kept := publisher.keptCopies()
	if len(kept) != 1 || kept[0].topic != topic || kept[0].key != record.UpdateAskKey(token, row.ID, row.CreatedAt) {
		t.Fatalf("Envoy kept %+v, want the one ask on %s under the row's key", kept, topic)
	}
	if marked := runner.supervisedClaim(token).UpdateTaskedAt; marked != nil {
		t.Fatalf("Envoy kept the ask but nobody took it; want no mark, got %v", marked)
	}
	if published := loggedLines(t, logs.String(), `"msg":"`+askPublishedLine+`"`); len(published) != 0 {
		t.Fatalf("the ask nobody took logged %v, want no published line", published)
	}
	reportTakingSession(t, runner, kept[0], "ses-tester")
	if err := runner.execute(t.Context(), row); err != nil {
		t.Fatalf("finish the taken ask: %v", err)
	}
	if mark := runner.supervisedClaim(token).UpdateTaskedAt; mark == nil || len(publisher.keptCopies()) != 1 {
		t.Fatalf("after the take, want one mark without another publish; mark %v, copies %+v", mark, publisher.keptCopies())
	}
}

func TestPodUpdateAskForARoundTheClaimLeftPublishesNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		rounds  map[claim.Role]string
		current string
	}{
		{name: "a claim another round replaced it on", rounds: map[claim.Role]string{claim.RoleTester: "pod:51c2e8aa"}, current: "pod:51c2e8aa"},
		{name: "a claim whose round ended", rounds: map[claim.Role]string{claim.RoleTester: ""}, current: ""},
		{name: "a role this daemon supervises no claim of", rounds: map[claim.Role]string{}, current: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			publisher := &outboxPublisher{}
			runner, logs := askRunner(t, publisher, tc.rounds)
			row := askRow(t, runner, claim.RoleTester)
			if err := runner.execute(context.Background(), row); err != nil {
				t.Fatalf("the ask of a round the claim left = %v, want the row finished", err)
			}
			if published := publisher.publishes(); len(published) != 0 {
				t.Fatalf("publishes = %#v, want none: the round is not the claim's", published)
			}
			lines := loggedLines(t, logs.String(), `"msg":"`+askLeftLine+`"`)
			if len(lines) != 1 || lines[0]["level"] != "INFO" || lines[0]["row"] != float64(row.ID) ||
				lines[0]["round"] != askedRound || lines[0]["pod"] != askedPod || lines[0]["current"] != tc.current {
				t.Fatalf("lines %q = %v in\n%s\nwant one Info line naming row %d, its round, its pod and the claim's %q", askLeftLine, lines, logs.String(), row.ID, tc.current)
			}
		})
	}
}

func TestPodUpdateAskKeepsItsRetryOnEveryOtherFailure(t *testing.T) {
	t.Parallel()
	timeout := notify.ErrNotDelivered{Reason: notify.ReasonReceiptTimeout, Holder: "ses_i"}
	publisher := &outboxPublisher{err: fmt.Errorf("publish to the implementer's topic: %w", timeout)}
	runner, logs := askRunner(t, publisher, map[claim.Role]string{claim.RoleImplementer: askedRound})
	row := askRow(t, runner, claim.RoleImplementer)
	for attempt := range 2 {
		if err := runner.execute(context.Background(), row); !errors.Is(err, wait.ErrWaiting) {
			t.Fatalf("attempt %d of the ask its holder did not confirm = %v, want the wait for the row's retry", attempt, err)
		}
	}
	if published := loggedLines(t, logs.String(), `"msg":"`+askPublishedLine+`"`); len(published) != 0 {
		t.Fatalf("the failed asks logged %v, want no published line", published)
	}
	second := askRow(t, runner, claim.RoleImplementer)
	if err := runner.execute(t.Context(), second); err != nil {
		t.Fatalf("the duplicate row %d must finish without publishing: %v", second.ID, err)
	}
	publisher.err = nil
	if err := runner.execute(context.Background(), row); !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("the attempt of row %d once the publish goes through = %v, want the wait for Envoy's receipt", row.ID, err)
	}
	token, tester := mustClaimToken(t, "LEGION-208", claim.RoleImplementer), mustClaimToken(t, "LEGION-208", claim.RoleTester)
	keys := publisher.keys()
	want := record.UpdateAskKey(token, row.ID, row.CreatedAt)
	if len(keys) != 3 {
		t.Fatalf("publish keys = %q, want three attempts of row %d and none of duplicate %d", keys, row.ID, second.ID)
	}
	for _, key := range keys {
		if key != want || !record.IsUpdateAskKey(token, key) || record.IsUpdateAskKey(tester, key) {
			t.Fatalf("publish key %q must be the implementer's original ask key %q only", key, want)
		}
	}
	if published := loggedLines(t, logs.String(), `"msg":"`+askPublishedLine+`"`); len(published) != 1 {
		t.Fatalf("published lines %v, want one: the attempt that went through", published)
	}
	sessionsTakeDelivered(t, runner, publisher.delivered(), runner.now())
	if err := runner.execute(context.Background(), row); err != nil {
		t.Fatalf("the retry of row %d after Envoy's receipt = %v, want the row finished", row.ID, err)
	}
	for _, cause := range []error{
		notify.ErrRefusedByHolder{Holder: "ses_i"},
		notify.ErrPublishDenied{Message: "envoy: the message bus denied the publish"},
	} {
		t.Run(fmt.Sprintf("%T", cause), func(t *testing.T) {
			publisher := &outboxPublisher{err: fmt.Errorf("publish to the implementer's topic: %w", cause)}
			runner, _ := askRunner(t, publisher, map[claim.Role]string{claim.RoleImplementer: askedRound})
			outputs := captureNoticeOutputs(t, runner)
			row := askRow(t, runner, claim.RoleImplementer)
			if err := runner.execute(context.Background(), row); err != nil {
				t.Fatalf("the ask refused with %v = %v, want the row finished: the core writes it on its issue", cause, err)
			}
			outputs.requireCount(t, "LEGION-208", 1)
		})
	}
}

type wakeCountingTrees struct {
	outboxTrees
	mu    sync.Mutex
	takes int
}

func (w *wakeCountingTrees) TakeDeliveryWake(ctx context.Context, project, issue string, token claim.Token, role claim.Role, generation uint64, at time.Time, mark int64) (store.DeliveryWake, error) {
	w.mu.Lock()
	w.takes++
	w.mu.Unlock()
	return w.outboxTrees.TakeDeliveryWake(ctx, project, issue, token, role, generation, at, mark)
}

func (w *wakeCountingTrees) taken() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.takes
}

func TestPodUpdateAskWakesNoReleasedPod(t *testing.T) {
	t.Parallel()
	rig := newIdleRig(t)
	ctx := context.Background()
	rig.w.releaseIdlePod(ctx, rig.issue.Key)
	rig.drain(t)
	if got := rig.machine.Claim(); !got.Released() {
		t.Fatalf("the claim after the release = %s by %s, want it released", got.State, got.SuspendedBy)
	}
	if err := rig.machine.Handle(ctx, supervise.PodUpdateOpen{Claim: rig.token, Round: askedRound, Reasons: "image"}); err != nil {
		t.Fatalf("record the round on the released claim: %v", err)
	}
	trees := &wakeCountingTrees{outboxTrees: rig.runner.trees}
	rig.runner.trees = trees
	publisher := &outboxPublisher{}
	rig.runner.notices = publisher
	logs := &syncBuffer{}
	rig.runner.log = jsonLogger(logs)
	resumes := len(rig.rt.CallsOf("Resume"))

	row := leasedOutboxRow(t, rig.runner.pool, rig.runner.records,
		mustOutboxRow(t, rig.issue.Key, record.UpdateAsk{Role: claim.RoleImplementer, Round: askedRound, Pod: askedPod, Text: askedText}, time.Now()))
	if err := rig.runner.execute(ctx, row); err != nil {
		t.Fatalf("the ask to a released role = %v, want the row finished", err)
	}

	lines := loggedLines(t, logs.String(), `"msg":"`+askSuspendedLine+`"`)
	if len(lines) != 1 || lines[0]["level"] != "INFO" || lines[0]["row"] != float64(row.ID) ||
		lines[0]["round"] != askedRound || lines[0]["claim"] != string(rig.token) {
		t.Errorf("lines %q = %v in\n%s\nwant one Info line naming row %d, its round and the claim %s", askSuspendedLine, lines, logs.String(), row.ID, rig.token)
	}
	if published := publisher.publishes(); len(published) != 0 {
		t.Errorf("the ask published %+v, want no publish: a publish to a role with no holder raises a role wake", published)
	}
	if n := trees.taken(); n != 0 {
		t.Errorf("the ask took %d pod wakes, want none: a released pod is not brought back to be asked", n)
	}
	if n := len(rig.rt.CallsOf("Resume")) - resumes; n != 0 {
		t.Errorf("the ask resumed %d processes, want none", n)
	}
	if got := rig.machine.Claim(); !got.Released() || got.UpdateTaskedAt != nil {
		t.Errorf("the claim after the ask = %s by %s, asked at %v; want it still released and not asked", got.State, got.SuspendedBy, got.UpdateTaskedAt)
	}
	if _, _, open, err := rig.st.OpenPodResume(ctx, "legion", rig.issue.Key, rig.token); err != nil || open {
		t.Errorf("the role's open resume after the ask = %t, %v; want none", open, err)
	}
}
