package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const twoTeamWait = 20 * time.Second

// TestLaunchRefusalsAndMissingChecksReachTheRightArchitectAcrossTwoTeams follows one plan holder and one
// taking team through the real daemon, the scratch Dispatch and a controlled runtime. The holder selects
// its plan through both writers before any launch, and no role file is read then. The other team takes
// three tasks while their roles can launch; the roles then change. The task whose role is gone and the
// task whose model the launcher lacks each fail at launch, start nothing and tell only the taking team's
// architect, while the holder's own work starts and each corrected task starts once. The task that only
// the repository makes an implementation starts nothing until a task checks it, and only the holder's
// architect receives the missing check. Removing that check is refused while the task runs and after it
// reports, and the same repository role then checks other work without a checker of its own.
func TestLaunchRefusalsAndMissingChecksReachTheRightArchitectAcrossTwoTeams(t *testing.T) {
	t.Parallel()
	const listed, unlisted = "test-provider/listed", "test-provider/unlisted"
	const auditor, custom, builder = claim.Role("auditor"), claim.Role("custom-checker"), claim.Role("repo-builder")
	var reads atomic.Int32
	gate := &snapshotGate{}
	listener := newDispatchListener(t)
	r, client := newObservedAttestationRigOf(t, 2, func(r *tasksRig) {
		r.cfg.Models = []string{listed}
		r.cfg.Projects[r.cfg.Project] = config.Project{DefaultSteps: []planwords.Step{{Role: "implementer"}}}
		r.repo.Commit(t, "main", map[string]string{
			repositoryRolePath(auditor): repositoryRoleFile("testing", listed, "Audit the work."),
			repositoryRolePath(custom):  repositoryRoleFile("testing", listed, "Check the work."),
			repositoryRolePath(builder): repositoryRoleFile("implementation", listed, "Generate the package."),
		}, "Define the repository roles")
		gate.issue = r.issues[0].key
		tune := r.tune
		r.tune = func(o *overrides) {
			if tune != nil {
				tune(o)
			}
			o.beforeTaskSnapshot = gate.before
		}
	}, func(req *http.Request) {
		if req.Method == http.MethodGet && strings.HasPrefix(req.URL.Path, "/repos/"+liveRepo+"/contents/"+repositoryRolesDir) {
			reads.Add(1)
		}
	}, listener.env(t)...)
	t.Cleanup(gate.open)
	holder, taker := r.issues[0].key, r.issues[1].key
	architects := map[string]*stepClaimant{}
	for _, issue := range []string{holder, taker} {
		architects[issue] = r.workerOf(issue, claim.RoleArchitect)
		r.notices.holds(string(r.tokenOf(issue, claim.RoleArchitect)), architects[issue].session)
		listener.live(architects[issue].session)
	}
	for _, issue := range []string{taker, holder} {
		r.on(issue)
		takeRefusalPlanGrant(r, client)
	}
	testwait.Eventually(t, "the daemon to refuse its unchecked default plan for both issues", func() bool {
		var refused int
		if err := r.st.Pool().QueryRow(t.Context(), `select count(*) from processed_events
			where source = 'task-default-plan-refused' and (event_id like $1 or event_id like $2)`, holder+" %", taker+" %").Scan(&refused); err != nil {
			t.Fatal(err)
		}
		return refused == 2
	})
	s := newPlanRefusals(r, client, &reads)

	work := refusalTask{id: "work", role: "implementer", merges: "false", workspace: "worktree"}
	review := refusalTask{id: "review", role: "reviewer", needs: []string{"work"}, attests: []string{"work"}, merges: "false"}
	audit := refusalTask{id: "audit", role: string(auditor)}
	check := refusalTask{id: "custom", role: string(custom)}
	gen := refusalTask{id: "gen", role: string(builder), merges: "false"}
	first := []refusalTask{work, review, audit, check, gen}
	gate.hold()
	version := s.upload("", first...)
	testwait.Eventually(t, "the plan holder's next snapshot read to wait until the other team has taken its tasks", func() bool {
		return gate.waiting() > 0
	})
	t.Run("the plan is selected before any launch without a role file read", func(t *testing.T) {
		for _, route := range []string{"direct", "relay"} {
			t.Run(route, func(t *testing.T) {
				before := reads.Load()
				if status, body := s.put(route, version, first); status != http.StatusOK {
					t.Fatalf("select the plan through the %s route: HTTP %d %s", route, status, body)
				}
				if read := reads.Load() - before; read != 0 {
					t.Errorf("the %s route's selection read role files %d times, want none", route, read)
				}
			})
		}
		if selected := s.state(t); selected.version() != version || len(selected.starts) != 0 {
			t.Fatalf("the selection did not hold version %d with no start: %s", version, selected)
		}
	})
	if t.Failed() {
		t.FailNow()
	}

	taken := map[string]dispatch.WorkflowAttempt{}
	takeAsTaker := func(t *testing.T, task string) dispatch.WorkflowAttempt {
		t.Helper()
		status, body := r.d.request(http.MethodPost, "/legion/v1/tasks/take", api.TaskTakeRequest{
			GrantID: architects[taker].grant(), Issue: holder, Task: task}, false)
		var answer api.TaskTakeResponse
		if status != http.StatusOK || json.Unmarshal(body, &answer) != nil || answer.Issue != holder || answer.Attempt == "" {
			t.Fatalf("the taking team's architect could not take %s of %s: HTTP %d %s", task, holder, status, body)
		}
		attempt := attestationAttempt(t, readTypedPlan(t, client, holder), answer.Attempt)
		if attempt.TeamIssue != taker || attempt.Definition.ID != task {
			t.Fatalf("Dispatch gave %s to %+v, want the team of %s", task, attempt, taker)
		}
		return attempt
	}
	t.Run("the other team takes three tasks while their roles can launch", func(t *testing.T) {
		for _, task := range []string{"audit", "custom", "gen"} {
			taken[task] = takeAsTaker(t, task)
		}
	})
	if t.Failed() {
		t.FailNow()
	}
	removeFromMain(r, repositoryRolePath(auditor))
	r.repo.Commit(t, "main", map[string]string{repositoryRolePath(custom): repositoryRoleFile("testing", unlisted, "Check the work.")},
		"Move the checker to a model the launcher lacks")
	beforeLaunch := reads.Load()
	gate.open()

	for _, row := range []struct {
		name, task, cause string
		role              claim.Role
	}{
		{"an undefined role fails only at launch and tells only the taking team", "audit", `task role "auditor" is undefined`, auditor},
		{"an unlisted model fails only at launch and tells only the taking team", "custom",
			`task role "custom-checker" uses unavailable model "` + unlisted + `"`, custom},
	} {
		t.Run(row.name, func(t *testing.T) {
			attempt := taken[row.task]
			var told []record.Notice
			testwait.WithinPolling(t, twoTeamWait, testwait.Poll, "the taking team's architect to receive the refusal of task "+row.task, func() bool {
				if held := launchNoticesOf(r, holder, attempt.ID); len(held) != 0 {
					t.Fatalf("the plan holder's architect received %+v for task %s; want the refusal only at the taking team's architect", held, row.task)
				}
				told = launchNoticesOf(r, taker, attempt.ID)
				return len(told) > 0
			})
			notice := told[0]
			if len(told) != 1 || notice.Kind != "worker-died" || notice.Role != row.role ||
				notice.Reason != "Task "+attempt.TaskKey+", attempt "+attempt.ID+", launch 1." || notice.Failure == nil ||
				notice.Failure.Cause != string(supervise.CauseLaunchRefused) || !strings.Contains(notice.Failure.Detail, row.cause) {
				t.Fatalf("the taking team's architect received %+v with failure %+v, want one worker-died notice for task %s, attempt %s, naming %q",
					told, notice.Failure, row.task, attempt.ID, row.cause)
			}
			if starts := runtimeStartsOf(r, row.role); starts != 0 {
				t.Errorf("the refused task %s started %d processes, want none", row.task, starts)
			}
			if reads.Load() <= beforeLaunch {
				t.Errorf("the launch of %s looked up no role file", row.task)
			}
		})
	}

	var running attestationTask
	t.Run("the plan holder's unrelated work starts", func(t *testing.T) {
		if !testwait.Holds(twoTeamWait, testwait.Poll, func() bool { return runtimeStartsOf(r, claim.RoleImplementer) > 0 }) {
			var calls []string
			for _, call := range r.rt.Calls() {
				calls = append(calls, call.Method+" "+string(call.Spec.Role)+" "+call.Spec.Issue)
			}
			slot := typedPlanSlot(t, readTypedPlan(t, client, holder), "work")
			t.Fatalf("the plan holder's unrelated work did not start after the refused launches: %s; work slot %+v; runtime calls %v",
				s.state(t), slot, calls)
		}
		running = takeAttestationTask(r, client, "work", claim.RoleImplementer, "", 0)
	})

	missingCheck := uncheckedCause("gen")
	var genNotice string
	t.Run("the implementation only the repository names starts nothing and only the plan holder's architect is told", func(t *testing.T) {
		holderTarget, takerTarget := "session:"+architects[holder].session, "session:"+architects[taker].session
		testwait.WithinPolling(t, twoTeamWait, testwait.Poll, "the plan holder's architect to receive the missing check of task gen", func() bool {
			if starts := runtimeStartsOf(r, builder); starts != 0 {
				t.Fatalf("the repository only implementation gen started %d processes with no task that checks it", starts)
			}
			for _, mention := range missingCheckMentions(t, s.database, missingCheck) {
				if mention.target == takerTarget {
					t.Fatalf("the missing check of task gen went to the taking team's architect %s: %+v", architects[taker].session, mention)
				}
				if mention.target == holderTarget && mention.issue == holder {
					genNotice = mention.comment
				}
			}
			return genNotice != ""
		})
		var state, session, envelope string
		testwait.WithinPolling(t, twoTeamWait, testwait.Poll, "Dispatch to settle its delivery of the missing check of task gen", func() bool {
			if err := s.database.QueryRow(t.Context(), `select state, coalesce(session_id, ''), coalesce(envelope_id::text, '')
				from comment_deliveries where comment_id = $1 and target = $2 order by attempt desc limit 1`, genNotice, holderTarget).
				Scan(&state, &session, &envelope); err != nil && err != pgx.ErrNoRows {
				t.Fatal(err)
			}
			return state != "" && state != "pending"
		})
		if state != "sent" || session != architects[holder].session || envelope == "" {
			t.Fatalf("the plan holder's architect has no receipt of the missing check of task gen: delivery state %q, session %q, envelope %q", state, session, envelope)
		}
		if got := listener.sentTo(architects[holder].session, missingCheck); got != 1 {
			t.Errorf("the plan holder's architect session received the missing check %d times, want once", got)
		}
		if got := listener.sentTo(architects[taker].session, missingCheck); got != 0 {
			t.Errorf("the taking team's architect session received the missing check %d times, want never", got)
		}
		if told := launchNoticesOf(r, taker, taken["gen"].ID); slices.ContainsFunc(told, func(n record.Notice) bool {
			return n.Failure != nil && strings.Contains(n.Failure.Detail, missingCheck)
		}) {
			t.Errorf("the taking team's architect was told the missing check of gen: %+v", told)
		}
		attempt := attestationAttempt(t, readTypedPlan(t, client, holder), taken["gen"].ID)
		if attempt.Report != nil || slices.ContainsFunc(attempt.Launches, func(l dispatch.WorkflowLaunch) bool { return l.Session != "" }) {
			t.Errorf("the refused launch of gen bound a session or a report: %+v", attempt)
		}
	})
	if t.Failed() {
		t.FailNow()
	}

	refusedAgain := func() {
		if mentions := missingCheckMentions(t, s.database, missingCheck); len(mentions) > 1 {
			t.Fatalf("the launch of gen was refused again after the plan assigned it a check: %+v", mentions)
		}
	}
	checkGen := refusalTask{id: "check-gen", role: "reviewer", needs: []string{"gen"}, attests: []string{"gen"}, merges: "false"}
	second := append(slices.Clone(first), checkGen)
	corrected := s.upload("", second...)
	var produced attestationTask
	t.Run("a plan that checks gen is selected and gen starts once", func(t *testing.T) {
		before := reads.Load()
		if status, body := s.put("relay", corrected, second); status != http.StatusOK {
			t.Fatalf("select the plan that checks gen through the relay: HTTP %d %s", status, body)
		}
		if read := reads.Load() - before; read != 0 {
			t.Errorf("the selection of the check of gen read role files %d times, want none", read)
		}
		produced = takeOutsideAttestationTask(r, client, holder, "gen", builder, refusedAgain)
		attempt := attestationAttempt(t, readTypedPlan(t, client, holder), produced.start.Run)
		if attempt.TeamIssue != taker || runtimeStartsOf(r, builder) != 1 || attestationLaunchRoleType(attempt, produced.start.Launch) != "implementation" {
			t.Fatalf("gen did not start once for the taking team as an implementation: attempt %+v, %d starts", attempt, runtimeStartsOf(r, builder))
		}
	})
	if t.Failed() {
		t.FailNow()
	}

	dropped := checkGen
	dropped.attests = nil
	withoutCheck := append(slices.Clone(first), dropped)
	s.refuse(t, "removing the last check of gen while it runs", withoutCheck, missingCheck)
	base := r.repo.Head(t, "main")
	head := r.repo.Commit(t, "gen-output", map[string]string{"package.txt": "generated output\n"}, "Generate the package")
	_, genPull := attestationPull(r, "gen-output", head, base)
	receipt, err := client.SubmitRunReport(t.Context(), holder, produced.start.Run, report.Submission{
		Launch: produced.start.Launch, BindingID: produced.start.BindingID, Session: produced.worker.session,
		Facts: report.Facts{Summary: "Generated the package", Commit: head,
			PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: genPull}},
	})
	if err != nil || receipt.Run != produced.start.Run {
		t.Fatalf("report gen: %+v, %v", receipt, err)
	}
	produced.worker.endTurn()
	s.refuse(t, "removing the last check of gen after it reports", withoutCheck, missingCheck)
	t.Run("gen keeps its attempt, receipt and pull request", func(t *testing.T) {
		kept, err := client.RunReportReceipt(t.Context(), holder, produced.start.Run, receipt.ID)
		view := readTypedPlan(t, client, holder)
		attempt := attestationAttempt(t, view, produced.start.Run)
		if err != nil || kept.ID != receipt.ID || attempt.Report == nil || attempt.Report.ID != receipt.ID || !attempt.Current ||
			!slices.ContainsFunc(view.PullRequests, func(p dispatch.WorkflowPull) bool { return p.Number == genPull }) {
			t.Errorf("the refused edits changed gen's reported work: receipt %+v (%v), attempt %+v, want %+v on pull request #%d", kept, err, attempt, receipt, genPull)
		}
	})

	t.Run("each corrected launch starts once for the taking team", func(t *testing.T) {
		r.repo.Commit(t, "main", map[string]string{
			repositoryRolePath(auditor): repositoryRoleFile("testing", listed, "Audit the work."),
			repositoryRolePath(custom):  repositoryRoleFile("testing", listed, "Check the work."),
		}, "Restore the roles the launcher can start")
		for _, row := range []struct {
			task string
			role claim.Role
		}{{"audit", auditor}, {"custom", custom}} {
			view := readTypedPlan(t, client, holder)
			slot := typedPlanSlot(t, view, row.task)
			status, body := r.d.request(http.MethodPost, "/legion/v1/tasks/take", api.TaskTakeRequest{
				GrantID: architects[taker].grant(), Issue: holder, Task: row.task}, false)
			var answer api.TaskTakeResponse
			if status != http.StatusOK || json.Unmarshal(body, &answer) != nil || answer.Attempt == "" || answer.Attempt == taken[row.task].ID {
				t.Fatalf("the taking team could not take the corrected %s again: HTTP %d %s; the slot %+v", row.task, status, body, slot)
			}
			started := takeOutsideAttestationTask(r, client, holder, row.task, row.role, nil)
			if started.start.Run != answer.Attempt || runtimeStartsOf(r, row.role) != 1 {
				t.Fatalf("the corrected %s started %d processes for attempt %s, want one for %s", row.task, runtimeStartsOf(r, row.role), started.start.Run, answer.Attempt)
			}
			started.worker.endTurn()
		}
	})

	t.Run("the same repository role checks other work without a checker of its own", func(t *testing.T) {
		workHead := r.repo.Commit(t, "work-output", map[string]string{"work.txt": "the work\n"}, "Build the work")
		_, workPull := attestationPull(r, "work-output", workHead, base)
		probe := refusalTask{id: "probe", role: string(builder), needs: []string{"work"}, attests: []string{"work"}, merges: "false"}
		third := append(slices.Clone(second), probe)
		assigned := s.upload("", third...)
		if status, body := s.put("direct", assigned, third); status != http.StatusOK {
			t.Fatalf("select the repository role as the check of work: HTTP %d %s", status, body)
		}
		workReceipt := running.submit(t, client, report.Facts{Summary: "Built the work", Commit: workHead,
			Body:        handoffReport(holder, running.worker.session, "implement"),
			PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: workPull}})
		running.worker.endTurn()
		checker := takeAttestationTask(r, client, "probe", builder, "", 0, workPull)
		requireAttestationInputs(t, readTypedPlan(t, client, holder), checker.start.Run, []dispatch.WorkflowInput{{Attempt: workReceipt.Run, Attests: true}})
		if starts := runtimeStartsOf(r, builder); starts != 2 {
			t.Errorf("the repository role started %d processes, want gen and its check of work", starts)
		}
	})
}

func repositoryRoleFile(roleType, model, prompt string) string {
	return "---\ntype: " + roleType + "\nmodel: " + model + "\n---\n" + prompt + "\n"
}

func removeFromMain(r *tasksRig, path string) string {
	t := r.t
	t.Helper()
	dir := r.repo.Dir()
	parent := r.repo.Head(t, "main")
	git := r.git.With("GIT_INDEX_FILE="+filepath.Join(t.TempDir(), "index"),
		"GIT_AUTHOR_NAME=Fixture", "GIT_AUTHOR_EMAIL=fixture@example.com",
		"GIT_COMMITTER_NAME=Fixture", "GIT_COMMITTER_EMAIL=fixture@example.com")
	git.Run(dir, "git", "read-tree", parent)
	git.Run(dir, "git", "--work-tree="+t.TempDir(), "update-index", "--force-remove", "--", path)
	tree := git.Run(dir, "git", "write-tree")
	commit := git.Run(dir, "git", "commit-tree", tree, "-p", parent, "-m", "Remove "+path)
	git.Run(dir, "git", "update-ref", "refs/heads/main", commit, parent)
	return commit
}

func runtimeStartsOf(r *tasksRig, role claim.Role) int {
	starts := 0
	for _, call := range r.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Role == role {
			starts++
		}
	}
	return starts
}

func launchNoticesOf(r *tasksRig, issue, attempt string) []record.Notice {
	r.t.Helper()
	var notices []record.Notice
	for _, published := range r.notices.acceptedOn(notify.RoleTopicPrefix + string(r.tokenOf(issue, claim.RoleArchitect))) {
		var notice record.Notice
		if err := json.Unmarshal([]byte(published.Payload), &notice); err != nil {
			continue
		}
		if strings.Contains(notice.Reason, ", attempt "+attempt+", ") {
			notices = append(notices, notice)
		}
	}
	return notices
}

func attestationLaunchRoleType(attempt dispatch.WorkflowAttempt, launch uint64) string {
	for _, l := range attempt.Launches {
		if l.Number == launch {
			return l.RoleType
		}
	}
	return ""
}

type checkMention struct {
	comment, issue, target string
}

func missingCheckMentions(t *testing.T, database *pgx.Conn, cause string) []checkMention {
	t.Helper()
	rows, err := database.Query(t.Context(), `select c.id::text, c.issue_key, m.target from comments c
		join comment_mentions m on m.comment_id = c.id where strpos(c.body, $1) > 0 order by c.created_at, m.target`, cause)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var mentions []checkMention
	for rows.Next() {
		var mention checkMention
		if err := rows.Scan(&mention.comment, &mention.issue, &mention.target); err != nil {
			t.Fatal(err)
		}
		mentions = append(mentions, mention)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return mentions
}

func takeOutsideAttestationTask(r *tasksRig, client *dispatch.HTTPClient, source, id string, role claim.Role, during func()) attestationTask {
	t := r.t
	t.Helper()
	var task attestationTask
	var received shimwire.Prompt
	testwait.WithinPolling(t, twoTeamWait, testwait.Poll, "the "+id+" process to receive its task", func() bool {
		if during != nil {
			during()
		}
		r.attach(role)
		for _, c := range r.claims {
			if c.role != role {
				continue
			}
			select {
			case p := <-c.prompts:
				text, body, ok := strings.Cut(p.Message, "\n\nTask report identity: ")
				if !ok || !strings.HasPrefix(text, "Work on task ") {
					if before, begun := c.begunAt(p); begun {
						c.awaitTurn(p, before)
					} else {
						c.startTurn(p)
					}
					c.endTurn()
					continue
				}
				body, _, _ = strings.Cut(body, "\n")
				var identity reportTaskIdentity
				if err := json.Unmarshal([]byte(body), &identity); err != nil || identity.Run == "" || identity.Launch == 0 {
					t.Fatalf("the %s delivery lacks its launch identity: %+v (%v)", id, p, err)
				}
				if attestationAttempt(t, readTypedPlan(t, client, source), identity.Run).Definition.ID != id {
					c.prompts <- p
					continue
				}
				task.worker, task.start, received = c, identity, p
				return true
			default:
			}
		}
		return false
	})
	if before, begun := task.worker.begunAt(received); begun {
		task.worker.awaitTurn(received, before)
	} else {
		task.worker.startTurn(received)
	}
	return task
}

type snapshotGate struct {
	issue   string
	mu      sync.Mutex
	release chan struct{}
	waits   atomic.Int32
}

func (g *snapshotGate) hold() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.release = make(chan struct{})
}

func (g *snapshotGate) open() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.release != nil {
		close(g.release)
		g.release = nil
	}
}

func (g *snapshotGate) waiting() int32 {
	return g.waits.Load()
}

func (g *snapshotGate) before(ctx context.Context, issue string) {
	g.mu.Lock()
	release := g.release
	g.mu.Unlock()
	if issue != g.issue || release == nil {
		return
	}
	g.waits.Add(1)
	select {
	case <-release:
	case <-ctx.Done():
	}
}

type dispatchListener struct {
	mu       sync.Mutex
	sessions []string
	sends    []listenerSend
	url      string
}

type listenerSend struct {
	target, message string
}

func newDispatchListener(t *testing.T) *dispatchListener {
	t.Helper()
	l := &dispatchListener{}
	server := httptest.NewServer(l)
	t.Cleanup(server.Close)
	l.url = server.URL
	return l
}

func (l *dispatchListener) env(t *testing.T) []string {
	t.Helper()
	token := filepath.Join(t.TempDir(), "listener-account-token")
	if err := os.WriteFile(token, []byte("scratch-two-team-account"), 0o600); err != nil {
		t.Fatal(err)
	}
	return []string{"ENVOY_URL=" + l.url, "ENVOY_ACCOUNT_TOKEN_FILE=" + token}
}

func (l *dispatchListener) live(session string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sessions = append(l.sessions, session)
}

func (l *dispatchListener) sentTo(session, text string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	sent := 0
	for _, send := range l.sends {
		if send.target == session && strings.Contains(send.message, text) {
			sent++
		}
	}
	return sent
}

func (l *dispatchListener) entry(session string) map[string]any {
	now := time.Now().UnixMilli()
	return map[string]any{"session_id": session, "title": "architect " + session, "capabilities": []string{"btw", "steer"},
		"state": "live", "last_seen": now, "updated_at": now}
}

func (l *dispatchListener) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	l.mu.Lock()
	defer l.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	switch {
	case req.Method == http.MethodGet && strings.HasPrefix(req.URL.Path, "/v1/registry/"):
		session := strings.TrimPrefix(req.URL.Path, "/v1/registry/")
		if !slices.Contains(l.sessions, session) {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "no session " + session})
			return
		}
		_ = json.NewEncoder(w).Encode(l.entry(session))
	case req.Method == http.MethodGet && req.URL.Path == "/v1/sessions":
		entries := make([]map[string]any, 0, len(l.sessions))
		for _, session := range l.sessions {
			entries = append(entries, l.entry(session))
		}
		_ = json.NewEncoder(w).Encode(entries)
	case req.Method == http.MethodPost && req.URL.Path == "/v1/messages/send":
		var sent struct {
			TargetSession string `json:"target_session"`
			Message       string `json:"message"`
		}
		if err := json.NewDecoder(req.Body).Decode(&sent); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		l.sends = append(l.sends, listenerSend{target: sent.TargetSession, message: sent.Message})
		_ = json.NewEncoder(w).Encode(map[string]string{"event_id": fmt.Sprintf("envelope-%d", len(l.sends)), "recipient": sent.TargetSession})
	default:
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "the stand-in listener serves no " + req.Method + " " + req.URL.Path})
	}
}
