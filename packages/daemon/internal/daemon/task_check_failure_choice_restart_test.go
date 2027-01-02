package daemon

import (
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestACIFailureAfterDaemonRestartUsesTheNamedCheckersBrief(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, issue, sessions := newCIFailureReceiptRig(t)
	genericRole := ciFailureClaim(t, r, issue, claim.RoleTester)
	const agent = "named-checker"
	namedRole, err := claim.AgentToken(r.project, issue, agent)
	if err != nil {
		t.Fatal(err)
	}

	assigned := ciFailureReceiptSnapshot(t, r, issue, "tester")
	assigned.Plan.Tasks, assigned.Tasks = assigned.Plan.Tasks[1:], assigned.Tasks[1:]
	definition := &assigned.Plan.Tasks[0]
	definition.Agent, definition.Merges, definition.Attests = agent, nil, nil
	definition.Repository, definition.PullRequest = liveRepo, reloadFailurePull
	assigned.Attempts[0].Definition = *definition
	vacant := assigned
	vacant.Attempts = nil
	vacant.Tasks = slices.Clone(assigned.Tasks)
	vacant.Tasks[0].Attempt = ""
	var taken atomic.Bool
	setHead := serveCIFailureReceiptSnapshot(r, issue, vacant, func(snapshot *dispatch.WorkflowSnapshot) {
		if taken.Load() {
			snapshot.Tasks, snapshot.Attempts = assigned.Tasks, assigned.Attempts
		}
	})

	r.boot()
	if holder, err := notify.New(sessions.listener.url, "").RoleHolder(ctx, string(genericRole)); err != nil || holder.Session != "" {
		t.Fatalf("generic checker before the failure = %+v (%v), want a vacant role", holder, err)
	}
	setHead(reloadFailureHead)
	publishCIFailureReceipt(r, issue, reloadFailureHead)

	var rowID int64
	var role, attempt string
	var published bool
	testwait.WithinPolling(t, 12*time.Second, testwait.Poll, "the daemon to leave a pending CI notice for the vacant role", func() bool {
		err := r.st.Pool().QueryRow(ctx, `select id, payload->>'role',
			coalesce(to_jsonb(outbox)->'task_check_failure'->>'attempt', payload->'checkFailure'->>'attempt', ''),
			first_publish is not null
			from outbox where issue = $1 and kind = 'role_message' and attempts > 0 and lease_token = ''
			and coalesce(to_jsonb(outbox)->'task_check_failure'->>'check', payload->'checkFailure'->>'check') = $2`,
			issue, reloadFailureCheck).Scan(&rowID, &role, &attempt, &published)
		if errors.Is(err, pgx.ErrNoRows) {
			return false
		}
		if err != nil {
			t.Fatal(err)
		}
		return true
	})
	if role != string(genericRole) || attempt != "" {
		t.Fatalf("pending notice %d chose role %q and attempt %q, want generic role %q and an empty attempt", rowID, role, attempt, genericRole)
	}

	var brief string
	var checker, generic *idleRigController
	r.restart(func() {
		checker = sessions.startController("ci-named-after-restart-"+r.project, true)
		registerCheckFailureSession(t, sessions.listener, checker, string(namedRole))
		assignedAttempt := &assigned.Attempts[0]
		old := recordCIFailureReceiptLaunch(t, r, issue, assignedAttempt.TaskKey, assignedAttempt.ID, namedRole, "")
		brief = launchCIFailureBrief(t, r, assigned, old, checker.session, false)
		assignedAttempt.TeamRun = old.TeamRun
		assignedAttempt.Launches = []dispatch.WorkflowLaunch{{Number: old.Launch + 1, Session: checker.session}}
		assigned.Tasks[0].TeamRun = old.TeamRun
		taken.Store(true)
		generic = checkFailureSession(t, sessions, "ci-generic-after-restart-"+r.project, issue, claim.RoleTester)

		tag, err := r.st.Pool().Exec(ctx, `update outbox set next_at = now() where id = $1`, rowID)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("make retained notice %d due on restart: %v (%v)", rowID, tag, err)
		}
	})
	waitCIFailureRows(t, r, issue, reloadFailureHead, 0)
	summary := ciFailureSummary(reloadFailureHead)
	if got := strings.Count(brief, summary); got != 1 {
		t.Errorf("named checker read the failure %d times in its task brief, want 1:\n%s", got, brief)
	}
	requireCIFailureReceiptCount(t, r, sessions, checker, 0)
	requireCIFailureReceiptCount(t, r, sessions, generic, 0)
	t.Logf("named checker received the failure %d times in its brief and %d times through Envoy. The generic checker received it %d times through Envoy.",
		strings.Count(brief, summary), checker.framesOf(summary), generic.framesOf(summary))
	if published {
		t.Errorf("notice %d stored a first publication while the generic role was vacant", rowID)
	}
}
