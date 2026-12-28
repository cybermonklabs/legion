package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestReleaseEpisodeOperatorStartsWithoutReboot(t *testing.T) {
	t.Parallel()
	rig := newIdleRigWith(t, idleRigOptions{
		Clock: supervise.RealClock{}, configure: pauseReleaseConfiguration,
		podLoadSettle: idleRigFastPodLoadSettle, releaseTiming: projectReleaseTiming{poll: movePoll},
	}, idleRigSeed{name: "worker", roles: []claim.Role{claim.RoleImplementer}, plan: &idleRigPlan{TakeTurn: true}})
	issue := rig.issue("worker")
	token := rig.token(issue)
	rig.launch(issue)
	legion := buildLegion(t)
	registrations := func() int { return rig.agents.role(issue.key, string(issue.role)).Registered }
	if got := registrations(); got != 1 {
		t.Fatalf("original worker registered %d times, want one live process before the release", got)
	}
	before := rig.api.claim(token).Session
	ran, release := rig.projectRelease(legion, "--bound", "15s")
	if ran.code != 0 || release.FinishedAt == nil || !releaseLine(t, release, issue.pod).Deleted() {
		t.Fatalf("legion project release: exit %d, stdout %s, stderr %s; want a finished release that deleted %s", ran.code, ran.stdout, ran.stderr, issue.pod)
	}
	testwait.WithinPolling(t, 12*time.Second, idleRigPoll, "the release to start a worker on this daemon, without reboot", func() bool {
		return registrations() > 1 && idleRigWorking(rig.api.claim(token))
	})
	awaitReleaseStartsSettled(t, rig, issue)
	if got, session := registrations(), rig.api.claim(token).Session; got != 2 || session != before || before == "" {
		t.Fatalf("after the live release: registrations=%d session=%q (before %q); want one replacement process on the original session", got, session, before)
	}
	t.Logf("release %d: live completion added %d worker processes", release.ID, registrations()-1)
}

func dropReleaseCompletion(row record.OutboxRow) bool {
	return row.Kind == record.OutboxKindReleaseCompleted
}

func awaitReleaseStartsSettled(t *testing.T, rig *idleWakeRig, issue idleRigIssue) {
	t.Helper()
	idleRigEventually(t, "the issue's owed start to leave the outbox", func() bool {
		return len(rig.outboxRowsOf(issue.key, record.OutboxKindSupervise)) == 0
	})
}

func TestReleaseEpisodeOperatorRecoversAtBootWithoutPublication(t *testing.T) {
	t.Parallel()
	rig := newIdleRigWith(t, idleRigOptions{
		Clock: supervise.RealClock{}, configure: pauseReleaseConfiguration,
		podLoadSettle: idleRigFastPodLoadSettle, releaseTiming: projectReleaseTiming{poll: movePoll},
		holdOutbox: dropReleaseCompletion,
	}, idleRigSeed{name: "worker", roles: []claim.Role{claim.RoleImplementer}, plan: &idleRigPlan{TakeTurn: true}})
	issue := rig.issue("worker")
	legion := buildLegion(t)
	rig.launch(issue)
	before := rig.api.claim(rig.token(issue)).Session
	ran, release := rig.projectRelease(legion, "--bound", "15s")
	if ran.code != 0 || release.FinishedAt == nil || !releaseLine(t, release, issue.pod).Deleted() {
		t.Fatalf("release before reboot: exit %d, stdout %s, stderr %s", ran.code, ran.stdout, ran.stderr)
	}
	tag, err := rig.pool.Exec(t.Context(), `delete from outbox where kind = 'release_completed' and payload->>'episode' = $1`, fmt.Sprint(release.ID))
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("drop the committed completion notice: removed %d rows, error %v; want the one notice for release %d", tag.RowsAffected(), err, release.ID)
	}
	if n := rig.agents.role(issue.key, string(issue.role)).Registered; n != 1 || rig.kube.sandbox(issue.pod) != nil {
		t.Fatalf("before reboot with publication disabled: registrations=%d; want the original process only and no pod", n)
	}
	rig.restart()
	rig.awaitResumed(issue, 2)
	awaitReleaseStartsSettled(t, rig, issue)
	if n, session := rig.agents.role(issue.key, string(issue.role)).Registered, rig.api.claim(rig.token(issue)).Session; n != 2 || session != before {
		t.Fatalf("after boot with publication disabled: registrations=%d, session=%q; want one new process on %q", n, session, before)
	}
	t.Logf("release %d: reboot after a dropped notice added %d worker processes", release.ID, rig.agents.role(issue.key, string(issue.role)).Registered-1)
}

func releaseEpisodeOf(row record.OutboxRow) int64 {
	var notice record.ReleaseCompleted
	if json.Unmarshal(row.Payload, &notice) != nil {
		return 0
	}
	return notice.Episode
}

type releaseHeldRow struct {
	id        int64
	present   bool
	attempts  int
	lastError string
	nextAt    time.Time
}

func (r *idleWakeRig) outboxRowWith(issue string, kind record.OutboxKind, field, text string) releaseHeldRow {
	r.t.Helper()
	row := releaseHeldRow{present: true}
	err := r.pool.QueryRow(context.Background(), `select id, attempts, last_error, next_at from outbox
		where issue = $1 and kind = $2 and payload->>($3::text) = $4`, issue, string(kind), field, text).Scan(&row.id, &row.attempts, &row.lastError, &row.nextAt)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return releaseHeldRow{}
	case err != nil:
		r.t.Fatalf("read the %s row of %s whose %s is %q: %v", kind, issue, field, text, err)
	}
	return row
}

func TestARestartAfterAMissedReleaseCompletionRunsTheHeldStartAndOldNoticesAtOnce(t *testing.T) {
	t.Parallel()
	var earlier atomic.Int64
	rig := newIdleRigWith(t, idleRigOptions{
		Clock: supervise.RealClock{}, configure: pauseReleaseConfiguration,
		podLoadSettle: idleRigFastPodLoadSettle, releaseTiming: projectReleaseTiming{poll: movePoll},
		holdOutbox: func(row record.OutboxRow) bool {
			return dropReleaseCompletion(row) && releaseEpisodeOf(row) != earlier.Load()
		},
	}, idleRigSeed{name: "worker", roles: []claim.Role{claim.RoleImplementer}, plan: &idleRigPlan{TakeTurn: true}})
	ctx := t.Context()
	issue := rig.issue("worker")
	token := rig.token(issue)
	legion := buildLegion(t)
	rig.launch(issue)
	before := rig.api.claim(token)
	st, err := testpg.OpenStore(ctx, rig.cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	old, _, err := st.StartProjectRelease(ctx, rig.cfg.Project, time.Now, time.Minute)
	if err != nil {
		t.Fatalf("record an earlier release: %v", err)
	}
	if err := st.FinishProjectRelease(ctx, old.ID, json.RawMessage(`{}`), time.Now()); err != nil {
		t.Fatalf("complete the earlier release %d: %v", old.ID, err)
	}

	ran, release := rig.projectRelease(legion, "--bound", "15s")
	if ran.code != 0 || release.ID <= old.ID || release.FinishedAt == nil || !releaseLine(t, release, issue.pod).Deleted() {
		t.Fatalf("legion project release after release %d: exit %d, stdout %s, stderr %s; want a newer finished release that deleted %s",
			old.ID, ran.code, ran.stdout, ran.stderr, issue.pod)
	}
	tag, err := rig.pool.Exec(ctx, `delete from outbox where kind = 'release_completed' and payload->>'episode' = $1`, fmt.Sprint(release.ID))
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("drop the current release's committed completion notice: removed %d rows, error %v; want the one notice of release %d",
			tag.RowsAffected(), err, release.ID)
	}
	t.Logf("supervise rows of %s once release %d ended: %+v", issue.key, release.ID, rig.superviseRows(issue.key))

	const (
		firstTask     = "Build the first version."
		startTask     = "Build the second version, which replaced the first while the release held it."
		heldMessage   = "CI settled at head while the release held this message."
		retriedNotice = "a notice that waits out its own retry"
		retryError    = "GitHub answered 502"
	)
	at := time.Now().UTC().Add(-time.Minute).Truncate(time.Microsecond)
	retryAt := time.Now().UTC().Add(time.Hour).Truncate(time.Microsecond)
	enqueueStart := func(task string) {
		t.Helper()
		row := mustOutboxRow(t, issue.key, record.SuperviseRequest{Op: "start", Tree: issue.tree, Role: issue.role,
			Generation: before.Generation, Phase: phase.Implementing, Task: task}, at)
		if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
			return rig.records.EnqueueStart(ctx, tx, row)
		}); err != nil {
			t.Fatalf("queue the start %q: %v", task, err)
		}
	}
	start := func(task string) releaseHeldRow {
		return rig.outboxRowWith(issue.key, record.OutboxKindSupervise, "task", task)
	}
	message := func() releaseHeldRow {
		return rig.outboxRowWith(issue.key, record.OutboxKindRoleMessage, "body", heldMessage)
	}
	retried := func() releaseHeldRow {
		return rig.outboxRowWith(issue.key, record.OutboxKindNotice, "reason", retriedNotice)
	}
	retriedStart := func() releaseHeldRow {
		return rig.outboxRowWith(issue.key, record.OutboxKindSupervise, "role", string(claim.RoleReviewer))
	}
	enqueueStart(firstTask)
	first := start(firstTask)
	enqueueOutbox(t, rig.pool, rig.records, mustOutboxRow(t, issue.key, record.RoleMessage{Role: string(token), Body: heldMessage}, at))
	enqueueStart(startTask)
	enqueueOutbox(t, rig.pool, rig.records, mustOutboxRow(t, issue.key,
		record.Notice{Kind: "child-status", Role: claim.RoleArchitect, Reason: retriedNotice}, retryAt))
	enqueueOutbox(t, rig.pool, rig.records, mustOutboxRow(t, issue.key,
		record.SuperviseRequest{Op: "start", Tree: issue.tree, Role: claim.RoleReviewer, Generation: before.Generation}, retryAt))
	if tag, err := rig.pool.Exec(ctx, `update outbox set attempts = 1, last_error = $2
		where issue = $1 and next_at > now() and (kind = 'notice' or kind = 'supervise' and payload->>'role' = 'reviewer')`,
		issue.key, retryError); err != nil || tag.RowsAffected() != 2 {
		t.Fatalf("make the notice and the reviewer's start wait out their own retry: %d rows, error %v; want 2", tag.RowsAffected(), err)
	}
	if replaced := start(startTask); !first.present || start(firstTask).present || !replaced.present || replaced.id == first.id {
		t.Fatalf("the held start is %+v and its replacement %+v; want the replacement's copy as a new row in place of row %d", start(firstTask), replaced, first.id)
	}
	held := func(when string) {
		t.Helper()
		for name, row := range map[string]releaseHeldRow{"start": start(startTask), "role message": message()} {
			if !row.present || row.attempts != 0 || row.lastError != "" || !row.nextAt.Equal(at) {
				t.Fatalf("%s: the %s is %+v; want it held with no attempt, no error and its due time %s",
					when, name, row, at.Format(time.RFC3339Nano))
			}
		}
		if n := rig.agents.role(issue.key, string(issue.role)).Registered; n != 1 || rig.kube.sandbox(issue.pod) != nil {
			t.Fatalf("%s: registrations=%d; want the original process only and no pod", when, n)
		}
	}
	waitsOutItsRetry := func(when string) {
		t.Helper()
		for name, row := range map[string]releaseHeldRow{"notice": retried(), "reviewer's start": retriedStart()} {
			if !row.present || row.attempts != 1 || row.lastError != retryError || !row.nextAt.Equal(retryAt) {
				t.Fatalf("%s: the %s that waits out its own retry is %+v; want it unchanged, due %s", when, name, row, retryAt.Format(time.RFC3339Nano))
			}
		}
	}
	held("under the release whose completion notice is missed")

	earlier.Store(old.ID)
	idleRigEventually(t, "the earlier release's completion notice to run", func() bool {
		return rig.count(fmt.Sprintf(`select count(*) from outbox where kind = 'release_completed' and payload->>'episode' = '%d'`, old.ID)) == 0
	})
	code, body := rig.api.request(http.MethodPost, "/legion/v1/operator/claims",
		api.SpawnRequest{Tree: issue.tree, Issue: issue.key, Role: issue.role, OldPrompt: "Reply ready and wait."}, true)
	var refusal api.Failure
	if err := json.Unmarshal(body, &refusal); code != http.StatusConflict || err != nil || refusal.Code != "PROJECT_RELEASED" {
		t.Fatalf("a spawn after release %d's completion notice ran = %d %s (%v); want release %d to hold starts still", old.ID, code, body, err, release.ID)
	}
	held("after the earlier release's completion notice ran")
	waitsOutItsRetry("before the restart")

	rig.restart()
	testwait.WithinPolling(t, 20*time.Second, idleRigPoll, "the boot to run the start and the role message the release held", func() bool {
		message := message()
		return rig.count(fmt.Sprintf(`select count(*) from outbox where issue = '%s' and kind = 'supervise' and payload->>'role' = '%s'`,
			issue.key, issue.role)) == 0 && (!message.present || message.attempts > 0 || message.lastError != "")
	})
	rig.awaitResumed(issue, 2)
	if n, session := rig.agents.role(issue.key, string(issue.role)).Registered, rig.api.claim(token).Session; n != 2 || session != before.Session {
		t.Fatalf("after the boot: registrations=%d, session=%q; want one new process on %q", n, session, before.Session)
	}
	waitsOutItsRetry("after the boot")
}
