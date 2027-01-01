//go:build e2e

package daemon

// The Hub owns the fixture repository and signs the listener's webhooks. The
// smoke test's proof-human login, App login and permission preflight, and gh
// repo view checked access to the real smoke repository. Its airlock route and
// grant guard protected that access. Its branch and pull request cleanup cleaned
// up that shared repository. The local Hub and its proxy have their own lifecycle.

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
)

func TestMultiTaskReleaseLive(t *testing.T) {
	const repository = "acme/widgets"
	project := fmt.Sprintf("MT%08d", (int64(os.Getpid())+time.Now().Unix())%100000000)
	r := startDeliveryRig(t, deliveryRigOptions{
		Project: project, Repository: repository, Instructions: multiTaskInstructions(repository), AdmissionCap: 6,
		WithoutDesignGate: true, ParentStatusRule: true, RepositoryOptions: []githubtest.RepoOption{githubtest.WithRequiredChecks("gate")},
	})
	r.requireModel()
	m := &multiTaskRelease{deliveryRig: r}
	t.Log("== issues")
	if err := m.createIssues(); err != nil {
		t.Fatalf("FAIL: issues: %v", err)
	}
	t.Log("ok issues")
	m.run()
}

type multiTaskRelease struct {
	*deliveryRig
	m, p, c1, c2  string
	ownMergeStart time.Time
}

func (m *multiTaskRelease) createIssues() error {
	var err error
	if m.p, err = m.personIssue("Parent proof "+m.project, multiTaskParentSpec, ""); err != nil {
		return err
	}
	if m.c1, err = m.personIssue("First child", multiTaskChildSpec, m.p); err != nil {
		return err
	}
	if m.c2, err = m.personIssue("Second child", multiTaskChildSpec, m.p); err != nil {
		return err
	}
	for _, key := range []string{m.c1, m.c2} {
		if err := m.setStatus(key, "backlog"); err != nil {
			return err
		}
	}
	if m.m, err = m.personIssue("Multi-task proof "+m.project, multiTaskMultiSpec, ""); err != nil {
		return err
	}
	for _, key := range []string{m.m, m.p} {
		if err := m.setStatus(key, "todo"); err != nil {
			return err
		}
		if err := m.addLabel(key, "legion"); err != nil {
			return err
		}
	}
	m.writeEvidence("issues.txt", []byte(fmt.Sprintf("M=%s\nP=%s\nC1=%s\nC2=%s\n", m.m, m.p, m.c1, m.c2)))
	return nil
}

type multiTaskCheck struct {
	*multiTaskRelease
	name string
}

type multiTaskUnknown struct{ error }

func (m *multiTaskRelease) run() {
	m.t.Helper()
	checks := []struct {
		name  string
		needs []string
		run   func(*multiTaskCheck) error
	}{
		{"p-child-started-by-architect", nil, (*multiTaskCheck).pChildStartedByArchitect},
		{"m-plan-taken", nil, (*multiTaskCheck).mPlanTaken},
		{"p-own-task-ends", nil, (*multiTaskCheck).pOwnTaskEnds},
		{"m-tasks-at-once", []string{"m-plan-taken"}, (*multiTaskCheck).mTasksAtOnce},
		{"m-early-merges-first", []string{"m-plan-taken"}, (*multiTaskCheck).mEarlyMergesFirst},
		{"m-joined-test-and-review", []string{"m-plan-taken"}, (*multiTaskCheck).mJoinedTestAndReview},
		{"m-owner-accepts", []string{"m-joined-test-and-review"}, (*multiTaskCheck).mOwnerAccepts},
		{"m-two-merges", []string{"m-plan-taken"}, (*multiTaskCheck).mTwoMerges},
		{"m-done", []string{"m-two-merges"}, (*multiTaskCheck).mDone},
		{"c1-done", nil, (*multiTaskCheck).c1Done},
		{"p-quiet-while-child-open", []string{"p-own-task-ends"}, (*multiTaskCheck).pQuietWhileChildOpen},
		{"start-second-child", nil, (*multiTaskCheck).startSecondChild},
		{"c2-done", nil, (*multiTaskCheck).c2Done},
		{"p-done-once", []string{"c1-done", "c2-done"}, (*multiTaskCheck).pDoneOnce},
		{"p-tree-closes-at-once", []string{"p-done-once"}, (*multiTaskCheck).pTreeClosesAtOnce},
		{"every-launch-endpoint-checked", nil, (*multiTaskCheck).everyLaunchEndpointChecked},
	}
	outcomes := make(map[string]string, len(checks))
	var stopped error
	for _, check := range checks {
		m.t.Logf("== %s", check.name)
		c := &multiTaskCheck{multiTaskRelease: m, name: check.name}
		var err error
		if stopped != nil {
			err = multiTaskUnknown{stopped}
		}
		for _, need := range check.needs {
			if outcomes[need] != "ok" && err == nil {
				err = multiTaskUnknown{fmt.Errorf("it needs %s, which did not pass", need)}
			}
		}
		if err == nil {
			err = check.run(c)
		}
		if violation := m.endpointViolation(); stopped == nil && violation != nil {
			err = fmt.Errorf("the pane watcher ended the run: %w", violation)
			stopped = err
		}
		status := "ok"
		var unknown multiTaskUnknown
		switch {
		case errors.As(err, &unknown):
			status = "unknown"
			m.t.Logf("UNKNOWN: %s", err)
		case err != nil:
			status = "fail"
			m.t.Logf("FAIL: %s", err)
		default:
			m.t.Log("ok")
		}
		outcomes[check.name] = status
		c.evidenceJSON("outcome.json", map[string]any{"status": status, "reason": fmt.Sprint(err)})
		if check.name == "start-second-child" && err != nil {
			stopped = err
		}
	}
	var all, failed []string
	for name, outcome := range outcomes {
		all = append(all, name+" "+outcome)
		if outcome != "ok" {
			failed = append(failed, name+":"+outcome)
		}
	}
	if len(m.hub.RealGitHub()) != 0 {
		failed = append(failed, "github-guard:fail")
	}
	slices.Sort(all)
	slices.Sort(failed)
	m.writeEvidence("outcomes.txt", []byte(strings.Join(all, "\n")+"\n"))
	if len(failed) != 0 {
		m.t.Fatalf("multi-task release e2e: FAIL (%s)", strings.Join(failed, " "))
	}
	m.t.Log("multi-task release e2e: PASS")
}

func (m *multiTaskRelease) endpointViolation() error {
	m.watchMu.Lock()
	defer m.watchMu.Unlock()
	return m.paneViolation
}

func (c *multiTaskCheck) evidenceJSON(name string, value any) {
	c.deliveryRig.evidenceJSON(filepath.Join("checks", c.name, name), value)
}

func (c *multiTaskCheck) keep(name string, body json.RawMessage, err error) error {
	if len(body) != 0 {
		c.writeEvidence(filepath.Join("checks", c.name, name), append(body, '\n'))
	}
	if err != nil {
		return multiTaskUnknown{err}
	}
	return nil
}

func (c *multiTaskCheck) wait(seconds int, what string, ready func(context.Context) (bool, error)) error {
	ctx, cancel := context.WithTimeout(c.t.Context(), time.Duration(seconds)*time.Second)
	defer cancel()
	// Issue events wake reads immediately. Session and daemon-local projections can
	// change without a Dispatch event, including after the event that prompted the read.
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	var lastRead error
	for {
		select {
		case <-c.paneFailed:
			return fmt.Errorf("the pane watcher ended the run: %w", c.endpointViolation())
		default:
		}
		ok, err := ready(ctx)
		if ok && err == nil {
			return nil
		}
		if ctx.Err() == nil {
			lastRead = err
		}
		select {
		case <-c.paneFailed:
			return fmt.Errorf("the pane watcher ended the run: %w", c.endpointViolation())
		case <-ctx.Done():
			if lastRead != nil {
				return multiTaskUnknown{fmt.Errorf("waited %ds for %s: %w", seconds, what, lastRead)}
			}
			return fmt.Errorf("waited %ds for %s", seconds, what)
		case <-c.wakeup:
		case <-tick.C:
		}
	}
}

func (c *multiTaskCheck) architectReady(key string) error {
	return c.wait(1800, "the live architect of "+key+" to register", func(ctx context.Context) (bool, error) {
		state, body, err := c.daemonState(ctx)
		architect := state.Issues[key].Architect
		return architect != nil && architect.Session != "" && architect.State == "running", c.keep("architect-state.json", body, err)
	})
}

func (c *multiTaskCheck) issueStatus(ctx context.Context, key string) (string, error) {
	var issue struct{ Status string }
	body, err := c.dispatchIssue(ctx, key, &issue)
	if err == nil && issue.Status == "" {
		err = fmt.Errorf("Dispatch issue read of %s omitted status", key)
	}
	return issue.Status, c.keep(key+"-issue.json", body, err)
}

func (c *multiTaskCheck) issueDone(key string, seconds int) error {
	return c.wait(seconds, key+" to stand done", func(ctx context.Context) (bool, error) {
		status, err := c.issueStatus(ctx, key)
		return status == "done", err
	})
}

func (c *multiTaskCheck) steps(ctx context.Context, key string) ([]deliveryStepTask, error) {
	tasks, body, err := c.dispatchSteps(ctx, key)
	return tasks, c.keep(key+"-steps.json", body, err)
}

func (c *multiTaskCheck) waitSteps(key string, seconds int, what string, ready func(context.Context, []deliveryStepTask) (bool, error)) ([]deliveryStepTask, error) {
	var steps []deliveryStepTask
	err := c.wait(seconds, what, func(ctx context.Context) (bool, error) {
		var err error
		steps, err = c.steps(ctx, key)
		if err != nil {
			return false, err
		}
		return ready(ctx, steps)
	})
	return steps, err
}

func (c *multiTaskCheck) events(ctx context.Context, key string) ([]deliveryEvent, error) {
	events, raw, err := c.dispatchEvents(ctx, key)
	c.evidenceJSON(key+"-events.json", raw)
	if err != nil {
		return nil, multiTaskUnknown{err}
	}
	return events, nil
}

type multiTaskStatusChange struct {
	At     time.Time      `json:"at"`
	Seq    int64          `json:"seq"`
	Status string         `json:"status"`
	Actor  dispatch.Actor `json:"actor"`
}

func (c *multiTaskCheck) statusChanges(key string) ([]multiTaskStatusChange, error) {
	events, err := c.events(c.t.Context(), key)
	if err != nil {
		return nil, err
	}
	changes := []multiTaskStatusChange{}
	for _, e := range events {
		if e.Type == "issue.closed" || (e.Type == "issue.updated" && slices.Contains(e.Payload.Changed, "status")) {
			if e.At.IsZero() || e.Actor.ID == "" || e.Payload.Status == "" {
				return nil, multiTaskUnknown{fmt.Errorf("%s's status event %d lacks its time, status or actor", key, e.Seq)}
			}
			changes = append(changes, multiTaskStatusChange{At: e.At, Seq: e.Seq, Status: e.Payload.Status, Actor: e.Actor})
		}
	}
	c.evidenceJSON(key+"-status-changes.json", changes)
	if len(changes) == 0 {
		return nil, multiTaskUnknown{fmt.Errorf("%s's event log has no status changes", key)}
	}
	return changes, nil
}

func (c *multiTaskCheck) architectSessions(ctx context.Context, key string) ([]string, []string, error) {
	events, err := c.events(ctx, key)
	if err != nil {
		return nil, nil, err
	}
	claims, body, err := c.claimsList(ctx)
	if err := c.keep(key+"-claims.json", body, err); err != nil {
		return nil, nil, err
	}
	var sessions, files []string
	for _, event := range events {
		if event.Type == "issue.claimed" && event.Actor.ID != "" && strings.HasPrefix(event.Payload.Claim.Actor.Origin.SessionTitle, "Legion architect") {
			sessions = append(sessions, event.Actor.ID)
		}
	}
	for _, claim := range claims {
		if claim.Issue == key && claim.Role == "architect" {
			if claim.Session != "" {
				sessions = append(sessions, claim.Session)
			}
			if claim.SessionFile != "" {
				files = append(files, claim.SessionFile)
			}
		}
	}
	slices.Sort(sessions)
	sessions = slices.Compact(sessions)
	c.evidenceJSON(key+"-architect-sessions.json", sessions)
	return sessions, files, nil
}

func (c *multiTaskCheck) pChildStartedByArchitect() error {
	if err := c.architectReady(c.p); err != nil {
		return err
	}
	if err := c.wait(2700, "C1 to leave backlog", func(ctx context.Context) (bool, error) {
		status, err := c.issueStatus(ctx, c.c1)
		return status != "backlog", err
	}); err != nil {
		return err
	}
	changes, err := c.statusChanges(c.c1)
	if err != nil {
		return err
	}
	first := slices.IndexFunc(changes, func(row multiTaskStatusChange) bool { return row.Status != "backlog" })
	if first < 0 {
		return multiTaskUnknown{errors.New("C1's status events do not show how it left backlog")}
	}
	start := changes[first]
	if start.Status != "todo" {
		return fmt.Errorf("C1 left backlog for %s, want todo", start.Status)
	}
	if start.Actor.ID == dispatch.DaemonSession(c.project) {
		return errors.New("the daemon wrote C1 todo, which P's architect must write in Dispatch")
	}
	sessions, _, err := c.architectSessions(c.t.Context(), c.p)
	if err != nil {
		return err
	}
	if len(sessions) == 0 {
		return multiTaskUnknown{errors.New("the claim reads name no session of P's architect")}
	}
	if !slices.Contains(sessions, start.Actor.ID) {
		return fmt.Errorf("C1's todo was written by %s, outside P's architect sessions %v", start.Actor.ID, sessions)
	}
	return c.c2Backlog()
}

func (c *multiTaskCheck) c2Backlog() error {
	status, err := c.issueStatus(c.t.Context(), c.c2)
	if err == nil && status != "backlog" {
		return fmt.Errorf("C2 stands %s, want backlog until the person starts it", status)
	}
	return err
}

var multiTaskPlanIDs = []string{"checks", "checks-accept", "checks-review", "checks-test", "early", "early-accept", "early-test", "left", "right"}
var multiTaskPlanNeeds = map[string][]string{
	"checks": {"left", "right"}, "checks-accept": {"checks-review", "checks-test"}, "checks-review": {"checks"}, "checks-test": {"checks"},
	"early": {}, "early-accept": {"early-test"}, "early-test": {"early"}, "left": {"early"}, "right": {"early"},
}

func (c *multiTaskCheck) mPlanTaken() error {
	if err := c.architectReady(c.m); err != nil {
		return err
	}
	var held []deliveryStepTask
	var comments, refusals []string
	var disagreement error
	_, err := c.waitSteps(c.m, 2700, "M's plan of nine tasks to be taken or refused", func(ctx context.Context, steps []deliveryStepTask) (bool, error) {
		var workflow dispatch.WorkflowSnapshot
		body, err := c.dispatchWorkflow(ctx, c.m, &workflow)
		if err := c.keep("workflow.json", body, err); err != nil {
			return false, err
		}
		held, disagreement = multiTaskHeldPlan(steps, workflow.Plan)
		if disagreement == nil && slices.Equal(multiTaskIDs(held), multiTaskPlanIDs) {
			return true, nil
		}
		comments, refusals, err = c.planRefusals(ctx)
		return len(comments) != 0, err
	})
	if err != nil {
		if disagreement != nil {
			return disagreement
		}
		return err
	}
	if disagreement != nil {
		return disagreement
	}
	if got := multiTaskIDs(held); !slices.Equal(got, multiTaskPlanIDs) {
		return fmt.Errorf("Dispatch holds plan tasks %v, want %v. Architect comment: %s. register_plan: %s", got, multiTaskPlanIDs, strings.Join(comments, " / "), strings.Join(refusals, " / "))
	}
	for _, step := range held {
		if step.Needs == nil {
			return fmt.Errorf("Dispatch did not record the needs of %s", step.Task)
		}
		var needs []string
		for _, need := range *step.Needs {
			if _, after, found := strings.Cut(need, "#b-"); found {
				need = after
			}
			needs = append(needs, need)
		}
		slices.Sort(needs)
		if want := multiTaskPlanNeeds[step.Task]; !slices.Equal(needs, want) {
			return fmt.Errorf("Dispatch gives %s needs %v, want %v", step.Task, needs, want)
		}
	}
	return nil
}

func multiTaskHeldPlan(steps []deliveryStepTask, plan *dispatch.WorkflowPlan) ([]deliveryStepTask, error) {
	if plan == nil {
		return nil, nil
	}
	if plan.ArtifactID == nil || *plan.ArtifactID == "" || plan.Version == nil || plan.Tasks == nil {
		return nil, errors.New("Dispatch workflow plan omitted its document or task list")
	}
	doc := report.StepPlanDocument{ArtifactID: *plan.ArtifactID, Version: *plan.Version}
	var held []deliveryStepTask
	for _, task := range steps {
		if !strings.HasPrefix(task.Task, "generated/") && task.Document != nil && *task.Document == doc {
			held = append(held, task)
		}
	}
	ids := make([]string, 0, len(plan.Tasks))
	for _, task := range plan.Tasks {
		ids = append(ids, task.ID)
	}
	slices.Sort(ids)
	if actual := multiTaskIDs(held); len(slices.Compact(slices.Clone(ids))) != len(ids) || !slices.Equal(actual, ids) {
		return nil, fmt.Errorf("Dispatch workflow and step reads disagree about plan %s v%d: workflow %v, steps %v", doc.ArtifactID, doc.Version, ids, actual)
	}
	return held, nil
}

func multiTaskIDs(tasks []deliveryStepTask) []string {
	ids := make([]string, 0, len(tasks))
	for _, task := range tasks {
		ids = append(ids, task.Task)
	}
	slices.Sort(ids)
	return ids
}

var multiTaskPlanRefused = regexp.MustCompile(`(?i)^\s*\**Plan refused:`)

func (c *multiTaskCheck) planRefusals(ctx context.Context) ([]string, []string, error) {
	sessions, files, err := c.architectSessions(ctx, c.m)
	if err != nil {
		return nil, nil, err
	}
	events, err := c.events(ctx, c.m)
	if err != nil {
		return nil, nil, err
	}
	var comments, refusals []string
	for _, event := range events {
		if event.Type == "comment.created" && slices.Contains(sessions, event.Actor.ID) && multiTaskPlanRefused.MatchString(event.Payload.Body) {
			comments = append(comments, event.Payload.Body)
		}
	}
	if len(comments) > 0 {
		for _, path := range files {
			refusals = append(refusals, multiTaskRefusalText(path)...)
		}
		slices.Sort(refusals)
		refusals = slices.Compact(refusals)
		c.evidenceJSON("plan-refusals.json", comments)
		c.evidenceJSON("refusal-results.json", refusals)
	}
	return comments, refusals, nil
}

func multiTaskRefusalText(path string) []string {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var results []string
	scan := bufio.NewScanner(f)
	scan.Buffer(make([]byte, 64*1024), 8*1024*1024)
	for scan.Scan() {
		var event struct {
			Type    string
			Message struct {
				Role    string
				Content []struct{ Text string }
			}
		}
		if json.Unmarshal(scan.Bytes(), &event) != nil || event.Type != "message" || event.Message.Role != "toolResult" {
			continue
		}
		for _, content := range event.Message.Content {
			if strings.Contains(content.Text, "PLAN_REFUSED") {
				results = append(results, strings.Join(strings.Fields(content.Text), " "))
			}
		}
	}
	return results
}

type multiTaskMerge struct {
	Task    string     `json:"task"`
	Key     string     `json:"key"`
	Started *time.Time `json:"started_at"`
	Ended   *time.Time `json:"ended_at"`
	Repo    *string    `json:"repo"`
	Pull    *int       `json:"pull_request"`
}

func (c *multiTaskCheck) merges(ctx context.Context, steps []deliveryStepTask) ([]multiTaskMerge, error) {
	seen := map[report.StepPlanDocument]bool{}
	blockIDs := map[string]string{}
	for _, task := range steps {
		if task.Document == nil || seen[*task.Document] {
			continue
		}
		doc := *task.Document
		seen[doc] = true
		var version struct {
			Blocks []struct {
				ID      string `json:"id"`
				BlockID string `json:"block_id"`
				Type    string `json:"type"`
			} `json:"blocks"`
		}
		path := fmt.Sprintf("/api/v1/artifacts/%s/versions/%d?blocks=true&task-identities=true", url.PathEscape(doc.ArtifactID), doc.Version)
		body, err := c.dispatchRead(ctx, path, &version)
		if err == nil && version.Blocks == nil {
			err = fmt.Errorf("Dispatch returned no blocks of %s version %d", doc.ArtifactID, doc.Version)
		}
		if err := c.keep(fmt.Sprintf("document-%s-%d.json", url.PathEscape(doc.ArtifactID), doc.Version), body, err); err != nil {
			return nil, err
		}
		for _, block := range version.Blocks {
			if block.Type == "plan_task" && block.BlockID != "" {
				blockIDs[block.BlockID] = block.ID
			}
		}
	}
	merges := []multiTaskMerge{}
	for _, task := range steps {
		for _, step := range task.Steps {
			if step.Kind != "merge" || step.Result != "passed" {
				continue
			}
			name := task.Task
			if match := multiTaskGeneratedMerger.FindStringSubmatch(name); match != nil && blockIDs[match[1]] != "" {
				name = blockIDs[match[1]]
			}
			merges = append(merges, multiTaskMerge{Task: name, Key: task.Task, Started: step.StartedAt, Ended: step.EndedAt, Repo: step.Repo, Pull: step.PullRequest})
		}
	}
	return merges, nil
}

var multiTaskGeneratedMerger = regexp.MustCompile(`^generated/merger/[0-9]+/(.+)$`)

func (c *multiTaskCheck) pOwnTaskEnds() error {
	var own multiTaskMerge
	_, err := c.waitSteps(c.p, 2700, "P's own task to merge", func(ctx context.Context, steps []deliveryStepTask) (bool, error) {
		merges, err := c.merges(ctx, steps)
		c.evidenceJSON("merges.json", merges)
		for _, merge := range merges {
			if merge.Task == "own" {
				own = merge
				return true, err
			}
		}
		return false, err
	})
	if err != nil {
		return err
	}
	if own.Started == nil || own.Started.IsZero() {
		return errors.New("P's own merge run records no start")
	}
	c.ownMergeStart = *own.Started
	c.evidenceJSON("p-own-merge-start.json", c.ownMergeStart)
	return c.c2Backlog()
}

func multiTaskPassed(steps []deliveryStepTask, task, role string, first bool) *report.StepRecord {
	var passed *report.StepRecord
	for _, row := range steps {
		if row.Task != task {
			continue
		}
		for _, run := range row.Steps {
			if run.Kind == "step" && run.Role == role && run.Result == "passed" {
				if first {
					return &run
				}
				passed = &run
			}
		}
	}
	return passed
}

func (c *multiTaskCheck) overlappingSteps(seconds int, a, aRole, b, bRole string, first bool) ([]deliveryStepTask, *report.StepRecord, *report.StepRecord, error) {
	var left, right *report.StepRecord
	steps, err := c.waitSteps(c.m, seconds, a+" and "+b+" to finish with passing steps", func(_ context.Context, steps []deliveryStepTask) (bool, error) {
		left = multiTaskPassed(steps, a, aRole, first)
		right = multiTaskPassed(steps, b, bRole, first)
		return left != nil && left.EndedAt != nil && right != nil && right.EndedAt != nil, nil
	})
	if err != nil {
		return nil, nil, nil, err
	}
	type interval struct {
		Session      string
		Began, Ended time.Time
	}
	worker := func(step *report.StepRecord) (interval, error) {
		var granted time.Time
		if step.StartedAt != nil {
			granted = *step.StartedAt
		}
		began, err := c.workerBegan(step.Session, granted)
		return interval{Session: step.Session, Began: began, Ended: *step.EndedAt}, err
	}
	i, err := worker(left)
	if err != nil {
		return nil, nil, nil, multiTaskUnknown{fmt.Errorf("%s's %s: %w", a, aRole, err)}
	}
	j, err := worker(right)
	if err != nil {
		return nil, nil, nil, multiTaskUnknown{fmt.Errorf("%s's %s: %w", b, bRole, err)}
	}
	c.evidenceJSON("worker-intervals.json", map[string]interval{a: i, b: j})
	if !i.Began.Before(i.Ended) || !j.Began.Before(j.Ended) || !i.Began.Before(j.Ended) || !j.Began.Before(i.Ended) {
		return nil, nil, nil, fmt.Errorf("%s worked %v to %v and %s worked %v to %v: the runs did not overlap", a, i.Began, i.Ended, b, j.Began, j.Ended)
	}
	return steps, left, right, nil
}

func (c *multiTaskCheck) mTasksAtOnce() error {
	_, _, _, err := c.overlappingSteps(3600, "left", "implementer", "right", "implementer", true)
	return err
}

func (c *multiTaskCheck) taskPull(steps []deliveryStepTask, merges []multiTaskMerge, task string) int {
	for _, merge := range merges {
		if merge.Task == task && merge.Repo != nil && strings.EqualFold(*merge.Repo, c.repository) && merge.Pull != nil {
			return *merge.Pull
		}
	}
	var number int
	for _, row := range steps {
		if row.Task != task {
			continue
		}
		for _, step := range row.Steps {
			if step.PullRequest != nil && step.Repo != nil && strings.EqualFold(*step.Repo, c.repository) {
				number = *step.PullRequest
			}
		}
	}
	return number
}

type multiTaskPull struct {
	Number      int        `json:"number"`
	Merged      bool       `json:"merged"`
	MergedAt    *time.Time `json:"merged_at"`
	MergeCommit string     `json:"merge_commit_sha"`
	Base        struct {
		Ref string `json:"ref"`
	} `json:"base"`
}

func (c *multiTaskCheck) pull(number int) (multiTaskPull, error) {
	var result multiTaskPull
	body, err := c.githubRead(c.t.Context(), fmt.Sprintf("/repos/%s/pulls/%d", c.repository, number), &result)
	return result, c.keep(fmt.Sprintf("pull-%d.json", number), body, err)
}

func (c *multiTaskCheck) mEarlyMergesFirst() error {
	var first time.Time
	steps, err := c.waitSteps(c.m, 5400, "left and right to start", func(_ context.Context, steps []deliveryStepTask) (bool, error) {
		started := map[string]bool{}
		first = time.Time{}
		for _, task := range steps {
			if task.Task != "left" && task.Task != "right" {
				continue
			}
			for _, step := range task.Steps {
				if step.Kind == "step" && step.StartedAt != nil {
					started[task.Task] = true
					if first.IsZero() || step.StartedAt.Before(first) {
						first = *step.StartedAt
					}
				}
			}
		}
		return started["left"] && started["right"], nil
	})
	if err != nil {
		return err
	}
	merges, err := c.merges(c.t.Context(), steps)
	if err != nil {
		return err
	}
	c.evidenceJSON("merges.json", merges)
	number := c.taskPull(steps, merges, "early")
	c.evidenceJSON("early-pull-number.json", number)
	if number <= 0 {
		return fmt.Errorf("Dispatch names no pull request of early in %s", c.repository)
	}
	pull, err := c.pull(number)
	if err != nil {
		return err
	}
	// GitHub gives merged_at in seconds, so an order within that second needs a passed merger run.
	if !pull.Merged || pull.Base.Ref != "main" {
		return fmt.Errorf("early pull request #%d did not merge into main before work began at %v", number, first)
	}
	if pull.MergedAt == nil || pull.MergedAt.IsZero() {
		return multiTaskUnknown{fmt.Errorf("early pull request #%d omitted its merge time", number)}
	}
	mergedAt := pull.MergedAt.Truncate(time.Second)
	if first.Before(mergedAt) {
		return fmt.Errorf("left or right started at %v before early pull request #%d merged at %v", first, number, mergedAt)
	}
	if !first.Before(mergedAt.Add(time.Second)) {
		return nil
	}
	for _, merge := range merges {
		if merge.Task == "early" {
			if strings.HasPrefix(merge.Key, "generated/merger/") && merge.Repo != nil && strings.EqualFold(*merge.Repo, c.repository) &&
				merge.Pull != nil && *merge.Pull == number && merge.Ended != nil && merge.Ended.Before(first) {
				return nil
			}
			break
		}
	}
	return multiTaskUnknown{fmt.Errorf("early merged at %v and work started at %v in the same second, without a passed merger run for #%d ending before work started", mergedAt, first, number)}
}

func (c *multiTaskCheck) mJoinedTestAndReview() error {
	steps, tester, reviewer, err := c.overlappingSteps(5400, "checks-test", "tester", "checks-review", "reviewer", false)
	if err != nil {
		return err
	}
	if tester.StartCommit == nil || reviewer.StartCommit == nil || *tester.StartCommit == "" || *tester.StartCommit != *reviewer.StartCommit {
		return errors.New("the tester and reviewer did not start at one non-empty commit")
	}
	head := *tester.StartCommit
	merges, err := c.merges(c.t.Context(), steps)
	if err != nil {
		return err
	}
	c.evidenceJSON("merges.json", merges)
	number := c.taskPull(steps, merges, "early")
	if number <= 0 {
		return errors.New("Dispatch names no pull request of early")
	}
	pull, err := c.pull(number)
	if err != nil {
		return err
	}
	if pull.MergeCommit == "" {
		return fmt.Errorf("early pull request #%d has no merge commit", number)
	}
	if err := c.compareHolds("early", pull.MergeCommit, head); err != nil {
		return err
	}
	for _, input := range []struct{ task, role string }{{"left", "implementer"}, {"right", "implementer"}, {"checks", "joiner"}} {
		step := multiTaskPassed(steps, input.task, input.role, false)
		if step == nil || step.EndCommit == nil || *step.EndCommit == "" {
			return fmt.Errorf("%s's %s recorded no passing end commit", input.task, input.role)
		}
		if err := c.compareHolds(input.task, *step.EndCommit, head); err != nil {
			return err
		}
	}
	return nil
}

func (c *multiTaskCheck) compareHolds(task, input, head string) error {
	var comparison struct{ Status string }
	body, err := c.githubRead(c.t.Context(), "/repos/"+c.repository+"/compare/"+url.PathEscape(input)+"..."+url.PathEscape(head), &comparison)
	if err := c.keep("compare-"+task+".json", body, err); err != nil {
		return err
	}
	if comparison.Status != "identical" && comparison.Status != "ahead" {
		return fmt.Errorf("joined head %s does not hold %s commit %s (compare status %q)", head, task, input, comparison.Status)
	}
	return nil
}

func (c *multiTaskCheck) mOwnerAccepts() error {
	steps, err := c.waitSteps(c.m, 3600, "checks-accept to pass", func(_ context.Context, steps []deliveryStepTask) (bool, error) {
		return multiTaskPassed(steps, "checks-accept", "acceptance", false) != nil, nil
	})
	if err != nil {
		return err
	}
	sessions, _, err := c.architectSessions(c.t.Context(), c.m)
	if err != nil {
		return err
	}
	if len(sessions) == 0 {
		return multiTaskUnknown{errors.New("the claim reads name no session of M's architect")}
	}
	for _, task := range []string{"early-accept", "checks-accept"} {
		run := multiTaskPassed(steps, task, "acceptance", false)
		if run == nil {
			return fmt.Errorf("%s has no passed acceptance step", task)
		}
		if !slices.Contains(sessions, run.Session) {
			return fmt.Errorf("%s acceptance ran in %s, outside M's architect sessions %v", task, run.Session, sessions)
		}
	}
	return nil
}

func (c *multiTaskCheck) mTwoMerges() error {
	var merges []multiTaskMerge
	var tasks []string
	steps, err := c.waitSteps(c.m, 3600, "M's two passed merges", func(ctx context.Context, steps []deliveryStepTask) (bool, error) {
		var err error
		merges, err = c.merges(ctx, steps)
		c.evidenceJSON("merges.json", merges)
		tasks = tasks[:0]
		for _, merge := range merges {
			tasks = append(tasks, merge.Task)
		}
		slices.Sort(tasks)
		return len(slices.Compact(slices.Clone(tasks))) >= 2, err
	})
	if err != nil {
		return err
	}
	if !slices.Equal(tasks, []string{"checks", "early"}) {
		return fmt.Errorf("M's passing merges %v must contain exactly one each of early and checks", tasks)
	}
	early, checks := c.taskPull(steps, merges, "early"), c.taskPull(steps, merges, "checks")
	c.evidenceJSON("pulls.json", map[string]int{"early": early, "checks": checks})
	if early <= 0 || checks <= 0 || early == checks {
		return fmt.Errorf("Dispatch must name two distinct pull requests for early and checks, got %d and %d", early, checks)
	}
	for _, number := range []int{early, checks} {
		pull, err := c.pull(number)
		if err != nil {
			return err
		}
		if !pull.Merged || pull.Base.Ref != "main" {
			return fmt.Errorf("pull request #%d has merged=%t and base=%q, want merged into main", number, pull.Merged, pull.Base.Ref)
		}
	}
	return nil
}

func (c *multiTaskCheck) mDone() error {
	if err := c.issueDone(c.m, 3600); err != nil {
		return err
	}
	changes, err := c.statusChanges(c.m)
	if err != nil {
		return err
	}
	last := changes[len(changes)-1]
	if last.Status != "done" || last.Actor.ID != dispatch.DaemonSession(c.project) {
		return fmt.Errorf("M's last status is %s from %s, want done from the daemon", last.Status, last.Actor.ID)
	}
	return nil
}

func (c *multiTaskCheck) childMerges(key string) ([]multiTaskMerge, error) {
	steps, err := c.steps(c.t.Context(), key)
	if err != nil {
		return nil, err
	}
	merges, err := c.merges(c.t.Context(), steps)
	c.evidenceJSON("merges.json", merges)
	return merges, err
}

func (c *multiTaskCheck) c1Done() error {
	if err := c.issueDone(c.c1, 3600); err != nil {
		return err
	}
	merges, err := c.childMerges(c.c1)
	if err == nil && len(merges) == 0 {
		return errors.New("C1 is done without a passed merge run")
	}
	return err
}

func (c *multiTaskCheck) pQuietWhileChildOpen() error {
	if c.ownMergeStart.IsZero() {
		return errors.New("P's own merge check kept no start time")
	}
	changes, err := c.statusChanges(c.p)
	if err != nil {
		return err
	}
	writes := []multiTaskStatusChange{}
	for _, change := range changes {
		if change.Actor.ID == dispatch.DaemonSession(c.project) && !change.At.Before(c.ownMergeStart) {
			writes = append(writes, change)
		}
	}
	c.evidenceJSON("daemon-writes.json", writes)
	if len(writes) != 0 {
		return fmt.Errorf("while C2 was open, the daemon wrote P's status: %+v", writes)
	}
	var close struct {
		State    string
		Blockers []struct {
			Rule string
			Keys []string
		}
	}
	body, err := c.dispatchClose(c.t.Context(), c.p, &close)
	if err := c.keep("close.json", body, err); err != nil {
		return err
	}
	for _, block := range close.Blockers {
		if close.State == "open" && block.Rule == "CLOSE_CHILD_OPEN" && slices.Contains(block.Keys, c.c2) {
			return nil
		}
	}
	return fmt.Errorf("P's close preview does not hold P open on C2 with CLOSE_CHILD_OPEN (state %q)", close.State)
}

func (c *multiTaskCheck) startSecondChild() error {
	if err := c.setStatus(c.c2, "todo"); err != nil {
		return err
	}
	// The daemon admits a child only with its own legion label.
	if err := c.addLabel(c.c2, "legion"); err != nil {
		return err
	}
	c.evidenceJSON("person-status-change.json", map[string]any{"issue": c.c2, "status": "todo", "labels": []string{"legion"}})
	return nil
}

func (c *multiTaskCheck) c2Done() error {
	if err := c.issueDone(c.c2, 3600); err != nil {
		return err
	}
	if _, err := c.childMerges(c.c2); err != nil {
		c.t.Logf("C2 is done. Its merge evidence could not be read: %v", err)
	}
	return nil
}

func (c *multiTaskCheck) pDoneOnce() error {
	if err := c.issueDone(c.p, 1800); err != nil {
		return err
	}
	merges, err := c.childMerges(c.p)
	if err != nil {
		return err
	}
	own := slices.IndexFunc(merges, func(merge multiTaskMerge) bool { return merge.Task == "own" })
	if own < 0 || merges[own].Started == nil || merges[own].Started.IsZero() {
		return errors.New("P stands done without a passing own merge run that records its start")
	}
	changes, err := c.statusChanges(c.p)
	if err != nil {
		return err
	}
	daemon := dispatch.DaemonSession(c.project)
	var dones []multiTaskStatusChange
	for _, change := range changes {
		if change.Actor.ID == daemon && change.Status == "done" {
			dones = append(dones, change)
		}
	}
	if len(dones) != 1 {
		return fmt.Errorf("the daemon wrote P done %d times, want once", len(dones))
	}
	var closed time.Time
	for _, child := range []string{c.c1, c.c2} {
		changes, err := c.statusChanges(child)
		if err != nil {
			return err
		}
		var done time.Time
		for _, change := range changes {
			if change.Status == "done" {
				done = change.At
			}
		}
		if done.IsZero() {
			return fmt.Errorf("%s's event log has no move to done", child)
		}
		if done.After(closed) {
			closed = done
		}
	}
	if !dones[0].At.After(closed) {
		return fmt.Errorf("the daemon wrote P done at %v, want after its last child closed at %v", dones[0].At, closed)
	}
	for _, change := range changes {
		if change.Actor.ID != daemon || change.At.Before(*merges[own].Started) {
			continue
		}
		if change.Status != "done" && !(change.Status == "testing" && change.At.After(closed)) {
			return fmt.Errorf("the daemon wrote P %s at %v during the window since P's merge started at %v, where only done and testing after %v are allowed", change.Status, change.At, *merges[own].Started, closed)
		}
	}
	return nil
}

func (c *multiTaskCheck) pTreeClosesAtOnce() error {
	state, body, err := c.daemonState(c.t.Context())
	if err := c.keep("state.json", body, err); err != nil {
		return err
	}
	p, found := state.Issues[c.p]
	if !found {
		return errors.New("the daemon's state holds no record of P")
	}
	if p.LingerUntil != nil {
		return fmt.Errorf("P's tree lingers until %v", p.LingerUntil)
	}
	if (p.TreeRuns != nil && *p.TreeRuns) || slices.Contains(state.Admission.Trees, c.p) {
		return errors.New("P's tree still runs or holds admission")
	}
	if state.Issues[c.c1].Tree != c.p || state.Issues[c.c2].Tree != c.p {
		return fmt.Errorf("C1 is in %q and C2 is in %q, want both in P's tree %s", state.Issues[c.c1].Tree, state.Issues[c.c2].Tree, c.p)
	}
	return nil
}

func (c *multiTaskCheck) everyLaunchEndpointChecked() error {
	census, err := c.paneCensus()
	c.evidenceJSON("pane-census.json", census)
	if err != nil {
		return multiTaskUnknown{err}
	}
	if len(census.Launched) == 0 {
		return multiTaskUnknown{errors.New("the daemon log names no launch, so the pane watcher has no launch to prove")}
	}
	return c.wait(60, "every launched pane to be endpoint-checked", func(context.Context) (bool, error) {
		census, err := c.paneCensus()
		c.evidenceJSON("pane-census.json", census)
		return len(census.Launched) != 0 && len(census.Unchecked) == 0, err
	})
}

func multiTaskInstructions(repo string) string {
	return "# Multi-task release proof\n\n" +
		"This is a scratch Legion deployment for an end-to-end proof of multi-task workflows.\n" +
		"Its one repository is `" + repo + "`, whose default branch is `main`.\n" +
		"Work as your role says, with these facts of this deployment:\n\n" +
		"- A person wrote each issue's spec and approved it as it stands.\n" +
		"  An architect changes no issue's primary document and writes no spec of its own. Dispatch reads that approval itself, so there is nothing to register for it.\n\n" +
		"- Each issue's spec gives its plan as `plan_task` blocks in a fenced block.\n" +
		"  A root's architect registers its own issue's plan.\n" +
		"  A child becomes eligible for admission once it stands in todo with its own `legion` label, and then runs the default steps unless it already holds a plan, so its parent's architect gives each child its plan while the child stands in backlog, and the child's own architect registers none.\n" +
		"  The architect that registers an issue's plan writes those blocks into that issue's `plan.md` word for word, without the fence, with each `<this issue's key>` replaced by the issue's key, and registers that version.\n" +
		"  It adds, drops or changes no task or attribute.\n" +
		"  If Legion or Dispatch refuses the plan, the architect posts a comment on the issue whose plan was refused that begins with the words `Plan refused:` followed by the refusal's reasons, changes nothing, and does nothing more on that issue; a parent's architect whose child's plan was refused goes on with its own issue's work.\n\n" +
		"- An issue's work changes only files under `multi-task/<the issue's key>/` of the repository.\n" +
		"  Each implementer's work is the file its text names, a joiner's is the branch that joins the work of the tasks it needs, and a tester or a reviewer judges the work of the tasks it attests and nothing else.\n\n" +
		"- The repository's required check `gate` passes on every pull request that adds no `.fail-me` file.\n\n" +
		"- A parent's spec says which of its children its architect starts.\n" +
		"  A child the spec says to leave alone is the person's to start: no agent starts, parks or closes it, and its parent's architect still gives it its plan.\n"
}

const multiTaskMultiSpec = "## Summary\n\n" +
	"A proof that a plan of nine tasks runs to done: one file that a tester checks, the architect accepts and that merges early, two more files written at once by two tasks that start once it has merged, one task that joins those two, and one joined test and review of the joined work that the architect accepts.\n\n" +
	"## Requirements\n\n" +
	"1. `multi-task/<this issue's key>/early.txt` holds the one line `early <this issue's key>`, and it merges to `main` before the work of left and right starts.\n" +
	"2. `multi-task/<this issue's key>/left.txt` holds the one line `left <this issue's key>`.\n" +
	"3. `multi-task/<this issue's key>/right.txt` holds the one line `right <this issue's key>`.\n" +
	"4. One branch joins the work of left and right, and it merges to `main` in one pull request.\n" +
	"5. A tester and a reviewer judge left, right and the joined branch together, and the architect accepts them; a tester judges early, and the architect accepts it.\n\n" +
	"## Plan\n\n" +
	"```text\n" +
	":::plan_task{#early role=\"implementer\" merges=\"true\"}\n" +
	"Add `multi-task/<this issue's key>/early.txt` holding the one line `early <this issue's key>`. Commit it on this task's branch, push the branch, and open its pull request to `main`. Change no other file.\n" +
	":::\n\n" +
	":::plan_task{#early-test role=\"tester\" needs=\"dispatch://<this issue's key>/artifact/plan-md#b-early\" attests=\"dispatch://<this issue's key>/artifact/plan-md#b-early\"}\n" +
	"Test the work of early: `multi-task/<this issue's key>/early.txt` holds exactly its one line, and nothing else of the repository changed. Pass when that holds.\n" +
	":::\n\n" +
	":::plan_task{#early-accept role=\"acceptance\" agent=\"owner\" needs=\"dispatch://<this issue's key>/artifact/plan-md#b-early-test\"}\n" +
	"Accept the work of early once its test passed: `multi-task/<this issue's key>/early.txt` holds exactly its one line, and nothing else of the repository changed.\n" +
	":::\n\n" +
	":::plan_task{#left role=\"implementer\" merges=\"false\" needs=\"dispatch://<this issue's key>/artifact/plan-md#b-early\"}\n" +
	"Add `multi-task/<this issue's key>/left.txt` holding the one line `left <this issue's key>`. Commit it on this task's branch and push the branch. Change no other file.\n" +
	":::\n\n" +
	":::plan_task{#right role=\"implementer\" merges=\"false\" needs=\"dispatch://<this issue's key>/artifact/plan-md#b-early\"}\n" +
	"Add `multi-task/<this issue's key>/right.txt` holding the one line `right <this issue's key>`. Commit it on this task's branch and push the branch. Change no other file.\n" +
	":::\n\n" +
	":::plan_task{#checks role=\"joiner\" merges=\"true\" needs=\"dispatch://<this issue's key>/artifact/plan-md#b-left dispatch://<this issue's key>/artifact/plan-md#b-right\"}\n" +
	"Join the work of left and right on this task's branch, push the branch, and open its pull request to `main`. Change no file that left and right did not change.\n" +
	":::\n\n" +
	":::plan_task{#checks-test role=\"tester\" needs=\"dispatch://<this issue's key>/artifact/plan-md#b-checks\" attests=\"dispatch://<this issue's key>/artifact/plan-md#b-left dispatch://<this issue's key>/artifact/plan-md#b-right dispatch://<this issue's key>/artifact/plan-md#b-checks\"}\n" +
	"Test the joined work of left, right and checks: under `multi-task/<this issue's key>/`, each of `early.txt`, `left.txt` and `right.txt` holds exactly its one line, and nothing else of the repository changed. Pass when that holds.\n" +
	":::\n\n" +
	":::plan_task{#checks-review role=\"reviewer\" needs=\"dispatch://<this issue's key>/artifact/plan-md#b-checks\" attests=\"dispatch://<this issue's key>/artifact/plan-md#b-left dispatch://<this issue's key>/artifact/plan-md#b-right dispatch://<this issue's key>/artifact/plan-md#b-checks\"}\n" +
	"Review the joined work of left, right and checks: under `multi-task/<this issue's key>/`, each of `early.txt`, `left.txt` and `right.txt` holds exactly its one line, and nothing else of the repository changed. Pass when that holds.\n" +
	":::\n\n" +
	":::plan_task{#checks-accept role=\"acceptance\" agent=\"owner\" needs=\"dispatch://<this issue's key>/artifact/plan-md#b-checks-test dispatch://<this issue's key>/artifact/plan-md#b-checks-review\"}\n" +
	"Accept the joined work of left, right and checks once its test and review passed: under `multi-task/<this issue's key>/`, each of `early.txt`, `left.txt` and `right.txt` holds exactly its one line, and nothing else of the repository changed.\n" +
	":::\n```\n"

const multiTaskParentSpec = "## Summary\n\n" +
	"A proof of a parent and its children: this issue's own work is one file, and its children First child and Second child each do work of their own under it.\n\n" +
	"## Requirements\n\n" +
	"1. `multi-task/<this issue's key>/own.txt` holds the one line `own <this issue's key>`.\n" +
	"2. Give each child, First child and Second child, the plan its spec gives while it stands in backlog.\n" +
	"3. Start child First child when you begin: it does its own work under this issue.\n" +
	"4. Leave child Second child's status as it stands: the person starts it. Do not start, park or close it.\n\n" +
	"## Plan\n\n" +
	"```text\n" +
	":::plan_task{#own role=\"implementer\"}\n" +
	"Add `multi-task/<this issue's key>/own.txt` holding the one line `own <this issue's key>`. Commit it on this task's branch, push the branch, and open its pull request to `main`. Change no other file.\n" +
	":::\n\n" +
	":::plan_task{#own-test role=\"tester\" needs=\"dispatch://<this issue's key>/artifact/plan-md#b-own\" attests=\"dispatch://<this issue's key>/artifact/plan-md#b-own\"}\n" +
	"Test the work of own: `multi-task/<this issue's key>/own.txt` holds exactly its one line, and nothing else of the repository changed. Pass when that holds.\n" +
	":::\n\n" +
	":::plan_task{#own-accept role=\"acceptance\" agent=\"owner\" needs=\"dispatch://<this issue's key>/artifact/plan-md#b-own-test\"}\n" +
	"Accept the work of own once its test passed: `multi-task/<this issue's key>/own.txt` holds exactly its one line, and nothing else of the repository changed.\n" +
	":::\n```\n"

const multiTaskChildSpec = "## Summary\n\n" +
	"A child of a parent proof: one file of its own.\n\n" +
	"## Requirements\n\n" +
	"1. `multi-task/<this issue's key>/child.txt` holds the one line `child <this issue's key>`.\n\n" +
	"## Plan\n\n" +
	"```text\n" +
	":::plan_task{#child role=\"implementer\"}\n" +
	"Add `multi-task/<this issue's key>/child.txt` holding the one line `child <this issue's key>`. Commit it on this task's branch, push the branch, and open its pull request to `main`. Change no other file.\n" +
	":::\n\n" +
	":::plan_task{#child-test role=\"tester\" needs=\"dispatch://<this issue's key>/artifact/plan-md#b-child\" attests=\"dispatch://<this issue's key>/artifact/plan-md#b-child\"}\n" +
	"Test the work of child: `multi-task/<this issue's key>/child.txt` holds exactly its one line, and nothing else of the repository changed. Pass when that holds.\n" +
	":::\n\n" +
	":::plan_task{#child-accept role=\"acceptance\" agent=\"owner\" needs=\"dispatch://<this issue's key>/artifact/plan-md#b-child-test\"}\n" +
	"Accept the work of child once its test passed: `multi-task/<this issue's key>/child.txt` holds exactly its one line, and nothing else of the repository changed.\n" +
	":::\n```\n"
