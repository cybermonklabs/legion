package workflow

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func releaseStore(t *testing.T, pool *pgxpool.Pool) *store.Store {
	t.Helper()
	st, err := testpg.OpenStore(context.Background(), pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store over the test pool: %v", err)
	}
	t.Cleanup(st.Close)
	return st
}

func markRelease(t *testing.T, st *store.Store) int64 {
	t.Helper()
	ctx := context.Background()
	project := wakeProjectToken(t)
	marked, err := st.ReleaseIdleIssue(ctx, project, "LEGION-208", func(pods.IdleView) (store.IdleReleaseMark, error) {
		return store.IdleReleaseMark{Generation: wakeIssueGeneration, Role: claim.RoleImplementer, Rows: []store.IdleReleaseRow{
			{Kind: "supervise", Payload: []byte(`{"op":"release","tree":"LEGION-208","role":"implementer","generation":7}`), Boundary: true},
			{Kind: "issue_release", Payload: []byte(`{"tree":"LEGION-208","generation":7,"treeGeneration":7}`)},
		}}, nil
	}, nil)
	if err != nil || !marked {
		t.Fatalf("ReleaseIdleIssue = %t, %v; want the release marked", marked, err)
	}
	var boundary int64
	if err := st.Pool().QueryRow(ctx, `select boundary_row from issue_releases where project = $1 and issue = 'LEGION-208'`,
		project).Scan(&boundary); err != nil {
		t.Fatalf("read the release's mark: %v", err)
	}
	return boundary
}

func setClaimState(t *testing.T, pool *pgxpool.Pool, role claim.Role, state, source string) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `update claims set state = $2, suspended_by = $3 where token = $1`,
		string(wakeToken(t, role)), state, source); err != nil {
		t.Fatalf("set the %s claim %s: %v", role, state, err)
	}
}

func applyWake(rig wakeRig, id string, fact intake.Fact) error {
	_, err := intake.ApplyFact(context.Background(), testpg.ForProject(rig.pool), "api", id, fact, rig.engine, admissionStub{})
	return err
}

func processedEvent(t *testing.T, pool *pgxpool.Pool, id string) bool {
	t.Helper()
	var processed bool
	if err := pool.QueryRow(context.Background(), `select exists (select 1 from processed_events where event_id = $1)`,
		id).Scan(&processed); err != nil {
		t.Fatalf("read processed_events: %v", err)
	}
	return processed
}

func TestAWokenRoleReadsATrueWakeText(t *testing.T) {
	t.Parallel()
	preamble := "Your issue's pod had been released while it was idle, and this wake brought it back. " +
		WorkspaceAfterRelease + " Your session is as you left it. "

	wokenTask := func(t *testing.T, fact intake.ListenerWake) string {
		t.Helper()
		rig := newWakeRig(t)
		rig.apply("wake", fact)
		starts := wakeStarts(t, rig.pool)
		if len(starts) != 1 {
			t.Fatalf("supervise start rows = %+v, want the one wake", starts)
		}
		return starts[0].Task
	}
	holds := func(t *testing.T, task string, sentences ...string) {
		t.Helper()
		for _, sentence := range sentences {
			if !strings.Contains(task, sentence) {
				t.Errorf("the woken role's task = %q, want it to say %q", task, sentence)
			}
		}
	}

	t.Run("(f) an agent message wake", func(t *testing.T) {
		task := wokenTask(t, intake.ListenerWake{Kind: intake.ListenerWakeAgent, Session: "session-implementer", At: wakeAt, Report: "report-agent"})
		holds(t, task,
			"The wake is a message somebody sent to your session (session-implementer) while your pod was gone.",
			"A message that Envoy or Dispatch stored for your session reaches this session, for 72 hours after it was stored.",
			"A message that neither stored, such as a direct send that Envoy refused, does not reach you, and its sender must send it again.")
	})

	t.Run("(g) a role message wake", func(t *testing.T) {
		token := string(wakeToken(t, claim.RoleImplementer))
		task := wokenTask(t, intake.ListenerWake{Kind: intake.ListenerWakeRole, Role: token, At: wakeAt, Report: "report-role"})
		holds(t, task,
			"The wake is a message somebody published to your role topic ("+token+") while your pod was gone.",
			"A message that Envoy kept for your role reaches this session, for one hour after Envoy kept it.",
			"When that hour ends before a session takes the message, Envoy drops it and tells its sender.",
			"A message that Envoy did not keep, such as one sent with keep: false, does not reach you, and its sender must send it again.")
	})

	t.Run("(h) each message wake's whole text, under each stop", func(t *testing.T) {
		const pausePreamble = "Your project was paused, and its pause stopped your session. This wake started it again. " +
			"Your pod, your workspace and any work you had not pushed are as you left them. "
		for _, tc := range []struct {
			stop           WakeStop
			preamble, away string
		}{
			{stop: StoppedByRelease, preamble: preamble, away: "while your pod was gone"},
			{stop: StoppedByPause, preamble: pausePreamble, away: "while your session was stopped"},
		} {
			for _, wake := range []struct{ kind, detail, want string }{
				{kind: pods.WakeAgentMessage, detail: "session-implementer",
					want: tc.preamble + "The wake is a message somebody sent to your session (session-implementer) " + tc.away + ". " +
						"A message that Envoy or Dispatch stored for your session reaches this session, for 72 hours after it was stored. " +
						"A message that neither stored, such as a direct send that Envoy refused, does not reach you, and its sender must send it again."},
				{kind: pods.WakeRoleMessage, detail: "legion-LEGION-208-implementer",
					want: tc.preamble + "The wake is a message somebody published to your role topic (legion-LEGION-208-implementer) " + tc.away + ". " +
						"A message that Envoy kept for your role reaches this session, for one hour after Envoy kept it. " +
						"It comes as an Envoy card that shows kept_at, possibly before this task. " +
						"When that hour ends before a session takes the message, Envoy drops it and tells its sender. " +
						"A message that Envoy did not keep, such as one sent with keep: false, does not reach you, and its sender must send it again."},
			} {
				if got := WakeTask(wake.kind, wake.detail, tc.stop); got != wake.want {
					t.Errorf("WakeTask(%s, stop %d) = %q, want %q", wake.kind, tc.stop, got, wake.want)
				}
			}
		}
	})

	t.Run("(i) the CI settlement text ends with its detail, and the backstop text is unchanged", func(t *testing.T) {
		if got, detail := WakeTask(pods.WakeChecks, "head1 failed build", StoppedByRelease), "head1 failed build"; !strings.HasPrefix(got, preamble) || !strings.HasSuffix(got, detail+".") {
			t.Errorf("WakeTask(%s) = %q, want the preamble first and the detail last", pods.WakeChecks, got)
		}
		const backstop = "the backstop armed for LEGION-208's implementer came due"
		want := preamble + "The wake is the release's backstop running out: " + backstop + ". " +
			"Nothing else asked for you, so take up your phase where you left it."
		if got := WakeTask(pods.WakeBackstop, backstop, StoppedByRelease); got != want {
			t.Errorf("WakeTask(%s) = %q, want %q", pods.WakeBackstop, got, want)
		}
	})
}
