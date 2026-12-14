package daemon

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// owedRoundKeepsPod gives a real daemon a no-process pod with one unanswered
// owed role before its update bound. The other role already answered the round.
func owedRoundKeepsPod(t *testing.T, earlierHold bool) {
	t.Helper()
	r := newPauseDaemonRig(t, func(cfg *config.Config) {
		cfg.AdmissionCap = 8
		cfg.ControllerLaunch = config.ControllerLaunchOperator
	})
	r.o.orphanSweep = time.Second
	r.o.controllerFirstWake = time.Hour
	issue := r.issue(1)
	now := r.clock.Now()
	opened := now.Add(-30 * time.Minute)
	first := inPodRound(r.released(issue, claim.RoleImplementer), opened)
	answered := opened.Add(time.Minute)
	first.UpdateSignalledAt = &answered
	second := inPodRound(r.released(issue, claim.RoleReviewer), opened)
	second.UpdateTaskedAt = nil
	head := strings.Repeat("a", 40)
	upstream, err := url.Parse(r.o.githubAPI)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(upstream)
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodGet && req.URL.Path == "/repos/"+liveRepo+"/pulls/1" {
			fmt.Fprintf(w, `{"number":1,"head":{"sha":%q},"base":{"sha":%q}}`, head, strings.Repeat("b", 40))
			return
		}
		proxy.ServeHTTP(w, req)
	}))
	t.Cleanup(github.Close)
	r.o.githubAPI = github.URL
	r.seed(r.root(issue, phase.Implementing), first, second)
	if err := store.Transact(r.ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutPullRequest(ctx, tx, record.PullRequest{
			Issue: issue, Repo: liveRepo, Number: 1, Branch: claim.IssueBranch(issue),
			HeadSHA: head, State: record.PullRequestOpen,
		})
	}); err != nil {
		t.Fatalf("seed reviewer's pull request: %v", err)
	}
	pod := "pod-" + strings.ToLower(issue)
	r.rt.ScriptIssuePod(issue, pod)

	heldAt, endedAt := now.Add(-25*time.Minute), now.Add(-6*time.Minute)
	var firstPause int64
	if err := r.pool.QueryRow(r.ctx, `insert into project_pauses
		(project, began_at, by_kind, reason, ended_at, ended_by_kind, ended_by_session)
		values ($1, $2, 'operator', 'fixture', $3, 'operator', '') returning id`, r.cfg.Project, heldAt, endedAt).Scan(&firstPause); err != nil {
		t.Fatal(err)
	}
	var holdEnd, holdReason any = endedAt, "resumed"
	if earlierHold {
		holdEnd, holdReason = nil, nil
	}
	if _, err := r.pool.Exec(r.ctx, `insert into project_pause_pod_holds
		(pause_id, project, issue, held_at, ended_at, ended_why) values ($1, $2, $3, $4, $5, $6)`,
		firstPause, r.cfg.Project, issue, heldAt, holdEnd, holdReason); err != nil {
		t.Fatal(err)
	}
	resumePause := firstPause
	if earlierHold {
		laterAt, laterEnd := now.Add(-4*time.Minute), now.Add(-3*time.Minute)
		if err := r.pool.QueryRow(r.ctx, `insert into project_pauses
			(project, began_at, by_kind, reason, ended_at, ended_by_kind, ended_by_session)
			values ($1, $2, 'operator', 'later fixture', $3, 'operator', '') returning id`, r.cfg.Project, laterAt, laterEnd).Scan(&resumePause); err != nil {
			t.Fatal(err)
		}
		endedAt = laterEnd
	}
	roles := []supervise.Claim{second}
	if !earlierHold {
		roles = []supervise.Claim{first, second}
	}
	for _, c := range roles {
		if _, err := r.pool.Exec(r.ctx, `insert into pod_resumes
			(release_id, project, issue, role, claim, kind, at, clock_at, pause_id)
			values (0, $1, $2, $3, $4, 'pause', $5, $5, $6)`, r.project, issue, string(c.Role), string(c.Token), endedAt, resumePause); err != nil {
			t.Fatal(err)
		}
	}
	r.boot()
	r.awaitFullSweep()
	r.awaitFullSweep()
	if got := len(r.rt.launchesOf(second.Token)); got != 0 {
		t.Fatalf("the owed reviewer has %d launches before the check, want none", got)
	}
	if replaced := r.replacedPods(issue); replaced != 0 {
		t.Fatalf("the pod was replaced %d times while the reviewer was still owed its launch", replaced)
	}
	record := pauseProofRecord(t, r, issue, claim.RoleReviewer)
	if state := record.Workers[claim.RoleReviewer].Claim.State; state != string(supervise.StateSuspended) {
		t.Fatalf("record route reviewer state = %q before the owed launch, want suspended", state)
	}
	// The operator's delivery resumes a suspended claim, which launches the owed reviewer.
	status, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(second.Token)+"/deliver", api.DeliverRequest{Task: "Review the change."}, true)
	if status/100 != 2 {
		t.Fatalf("delivery to the owed reviewer = %d %s, want it taken", status, body)
	}
	r.awaitLaunch(second.Token, 1)
	record = pauseProofRecord(t, r, issue, claim.RoleReviewer)
	switch state := record.Workers[claim.RoleReviewer].Claim.State; state {
	case string(supervise.StateLaunching), string(supervise.StateShimConnected), string(supervise.StateReady), string(supervise.StateIdle), string(supervise.StateWorking):
	default:
		t.Fatalf("record route reviewer state = %q after the owed launch", state)
	}
}
