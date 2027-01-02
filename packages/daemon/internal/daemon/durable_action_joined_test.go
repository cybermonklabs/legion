package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
)

const durableJoinedAgent = `#!/bin/sh
prompt=
while [ "$#" -gt 0 ]; do
  case $1 in
    --append-system-prompt) prompt=$2; shift 2 ;;
    *) shift ;;
  esac
done
taken="$HOME/taken/$$"
mkdir -p "$taken"
cp "$prompt" "$taken/prompt.tmp" && mv "$taken/prompt.tmp" "$taken/prompt"
sleep 3600
`

const (
	durableJoinedStarted   = "LEGION-209"
	durableJoinedUnstarted = "LEGION-210"
	durableJoinedTask      = "check"
)

var errDurableJoinedDied = errors.New("the daemon died at its interruption point")

type durableJoinedPoint int

const (
	durableJoinedRuns durableJoinedPoint = iota
	durableJoinedBeforeStart
	durableJoinedAfterStart
)

type durableJoinedReach struct {
	issue   string
	point   durableJoinedPoint
	started runtime.Locator
}

type durableJoinedLife struct {
	*tmux.Runtime
	points  map[string]durableJoinedPoint
	reached chan durableJoinedReach
	death   context.Context
	mu      sync.Mutex
	starts  []runtime.SpawnSpec
}

func newDurableJoinedLife(rt *tmux.Runtime, death context.Context, points map[string]durableJoinedPoint) *durableJoinedLife {
	return &durableJoinedLife{Runtime: rt, points: points, reached: make(chan durableJoinedReach, len(points)), death: death}
}

func (l *durableJoinedLife) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	l.mu.Lock()
	l.starts = append(l.starts, spec)
	l.mu.Unlock()
	point := l.points[spec.Issue]
	if point == durableJoinedRuns {
		return l.Runtime.Spawn(ctx, spec)
	}
	reach := durableJoinedReach{issue: spec.Issue, point: point}
	if point == durableJoinedAfterStart {
		loc, err := l.Runtime.Spawn(ctx, spec)
		if err != nil {
			return loc, err
		}
		reach.started = loc
	}
	l.reached <- reach
	<-l.death.Done()
	return runtime.Locator{}, context.Cause(l.death)
}

func (l *durableJoinedLife) Resume(ctx context.Context, previous *runtime.Locator, spec runtime.SpawnSpec) (runtime.Locator, error) {
	l.mu.Lock()
	l.starts = append(l.starts, spec)
	l.mu.Unlock()
	return l.Runtime.Resume(ctx, previous, spec)
}

func (l *durableJoinedLife) startCalls() []runtime.SpawnSpec {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.starts)
}

type durableJoinedSpecs struct {
	st  *store.Store
	dir string
}

func durableJoinedMarker(l store.SavedTaskLaunch) string {
	return fmt.Sprintf("This process serves launch %d of %s task %s, attempt %s, binding %s.", l.Launch, l.Issue, l.Task, l.Attempt, l.BindingID)
}

func (s durableJoinedSpecs) SpawnSpec(ctx context.Context, c supervise.Claim) (runtime.SpawnSpec, error) {
	launches, err := s.st.TaskClaimLaunches(ctx, c.Token)
	if err != nil {
		return runtime.SpawnSpec{}, err
	}
	i := slices.IndexFunc(launches, func(l store.SavedTaskLaunch) bool { return l.EndedAt == nil })
	if i < 0 {
		return runtime.SpawnSpec{}, fmt.Errorf("the claim %s holds no open launch", c.Token)
	}
	path := filepath.Join(s.dir, launches[i].BindingID+".md")
	if err := os.WriteFile(path, []byte(realTaskRolePrompt+"\n"+durableJoinedMarker(launches[i])+"\n"), 0o600); err != nil {
		return runtime.SpawnSpec{}, err
	}
	return runtime.SpawnSpec{Prompt: runtime.PromptParts{RolePromptPaths: []string{path}}}, nil
}

func durableJoinedTaken(home string, launch store.SavedTaskLaunch, loc *runtime.Locator) string {
	if loc == nil {
		return "no locator"
	}
	pidText, ticksText, _ := strings.Cut(loc.Incarnation, ":")
	if _, err := strconv.Atoi(pidText); err != nil || ticksText == "" {
		return fmt.Sprintf("the locator %+v names no incarnation of a process", *loc)
	}
	if loc.Claim != launch.Claim {
		return fmt.Sprintf("the locator names the claim %s, not the launch's %s", loc.Claim, launch.Claim)
	}
	stat, err := os.ReadFile("/proc/" + pidText + "/stat")
	if err != nil {
		return fmt.Sprintf("the incarnation %q names no process: %v", loc.Incarnation, err)
	}
	fields := strings.Fields(string(stat[strings.LastIndexByte(string(stat), ')')+1:]))
	if len(fields) < 20 || fields[0] == "Z" || fields[19] != ticksText {
		return fmt.Sprintf("the incarnation %s names a process that reads %q", loc.Incarnation, fields)
	}
	prompt, err := os.ReadFile(filepath.Join(home, "taken", pidText, "prompt"))
	if err != nil {
		return fmt.Sprintf("the process %s is no agent that read a prompt: %v", pidText, err)
	}
	if !strings.Contains(string(prompt), realTaskRolePrompt) || !strings.Contains(string(prompt), durableJoinedMarker(launch)) {
		return fmt.Sprintf("the agent %s read the prompt %q, which is not the prompt of launch %d of %s task %s, attempt %s, binding %s",
			pidText, prompt, launch.Launch, launch.Issue, launch.Task, launch.Attempt, launch.BindingID)
	}
	return ""
}

func durableJoinedPrompted(t *testing.T, home string, launch store.SavedTaskLaunch) []string {
	t.Helper()
	dirs, err := os.ReadDir(filepath.Join(home, "taken"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	var agents []string
	for _, dir := range dirs {
		prompt, err := os.ReadFile(filepath.Join(home, "taken", dir.Name(), "prompt"))
		if err == nil && strings.Contains(string(prompt), durableJoinedMarker(launch)) {
			agents = append(agents, dir.Name())
		}
	}
	return agents
}

type durableJoinedAnswer struct {
	Task            string `json:"task"`
	Attempt         string `json:"attempt"`
	TeamRun         string `json:"team_run"`
	WriteRecipients struct {
		EventIDs []int64 `json:"event_ids"`
	} `json:"write_recipients"`
}

type durableJoinedCut struct {
	next     http.RoundTripper
	path     string
	mu       sync.Mutex
	cut      []byte
	answers  [][]byte
	requests []dispatch.TaskTake
}

func (c *durableJoinedCut) RoundTrip(req *http.Request) (*http.Response, error) {
	c.mu.Lock()
	path := c.path
	c.mu.Unlock()
	if req.Method != http.MethodPost || path == "" || req.URL.Path != path {
		return c.next.RoundTrip(req)
	}
	sent, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	_ = req.Body.Close()
	var take dispatch.TaskTake
	if err := json.Unmarshal(sent, &take); err != nil {
		return nil, err
	}
	forwarded := req.Clone(req.Context())
	forwarded.Body = io.NopCloser(bytes.NewReader(sent))
	res, err := c.next.RoundTrip(forwarded)
	if err != nil {
		return nil, err
	}
	answer, err := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.requests = append(c.requests, take)
	if c.cut == nil && res.StatusCode == http.StatusOK {
		c.cut = answer
		return nil, io.ErrUnexpectedEOF
	}
	c.answers = append(c.answers, answer)
	res.Body = io.NopCloser(bytes.NewReader(answer))
	return res, nil
}

func (c *durableJoinedCut) seen() ([]byte, [][]byte, []dispatch.TaskTake) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cut, slices.Clone(c.answers), slices.Clone(c.requests)
}

type durableJoinedHeld struct {
	claim    supervise.Claim
	launches []store.SavedTaskLaunch
}

func durableJoinedRead(t *testing.T, st *store.Store, token claim.Token) durableJoinedHeld {
	t.Helper()
	ctx := testwait.Context(t)
	c, found, err := st.ReadClaim(ctx, token)
	if err != nil || !found {
		t.Fatalf("read the claim %s: found %t, %v", token, found, err)
	}
	launches, err := st.TaskClaimLaunches(ctx, token)
	if err != nil || len(launches) != 1 {
		t.Fatalf("read the launch of %s: %+v, %v", token, launches, err)
	}
	return durableJoinedHeld{claim: c, launches: launches}
}

func durableJoinedBoot(t *testing.T, r *issueRig, st *store.Store, w *workflowRuntime, rt runtime.Runtime, tokens ...claim.Token) map[claim.Token]*wakepace.Place {
	t.Helper()
	ctx := testwait.Context(t)
	r.sup.stop()
	booted := newSupervisor(r.ctx, st, "legion", "LEGION", t.TempDir(), quietLogger())
	booted.deps = r.sup.deps
	booted.deps.Runtime = rt
	t.Cleanup(booted.stop)
	stored := make([]supervise.Claim, 0, len(tokens))
	for _, token := range tokens {
		stored = append(stored, durableJoinedRead(t, st, token).claim)
	}
	unfinished, err := booted.restore(ctx, stored)
	if err != nil || len(unfinished) != len(tokens) {
		t.Fatalf("the boot restored the unfinished launches %v of %v: %v", unfinished, tokens, err)
	}
	r.sup, w.outbox = booted, &outbox{supervisor: booted}
	s := &supervision{log: quietLogger(), supervisor: booted, runtime: rt}
	return s.launchUnfinished(ctx, waitingLaunches(unfinished))
}

func durableJoinedExec(t *testing.T, database, sql string, args ...any) {
	t.Helper()
	db, err := pgx.Connect(t.Context(), database)
	if err != nil {
		t.Fatalf("connect to the scratch Dispatch database: %v", err)
	}
	defer func() { _ = db.Close(testwait.Context(t)) }()
	if _, err := db.Exec(t.Context(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func durableJoinedQuery(t *testing.T, database, sql string, into []any, args ...any) {
	t.Helper()
	db, err := pgx.Connect(t.Context(), database)
	if err != nil {
		t.Fatalf("connect to the scratch Dispatch database: %v", err)
	}
	defer func() { _ = db.Close(testwait.Context(t)) }()
	if err := db.QueryRow(t.Context(), sql, args...).Scan(into...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

// TestADurableTaskActionEndsInOneWorkingProcessOrAnUnstartedEndAcrossCrashesAndALostAnswer runs the
// daemon's own task launch against the real Dispatch and real tmux panes. The daemon takes the task of
// LEGION-209, Dispatch commits the take and the connection breaks before its answer arrives; the take
// sent again under its request ID gets the answer Dispatch kept. Then one life of the daemon starts the
// task of both issues and dies at two points: LEGION-209's start call returned a live process whose
// locator the daemon never wrote, and LEGION-210's start call never ran after its launch was bound.
// The next boot adopts the live process as LEGION-209's receipt, gives LEGION-210 no receipt, starts no
// second process when the daemon launches the task again, and a release ends LEGION-210's launch as
// one that never started.
func TestADurableTaskActionEndsInOneWorkingProcessOrAnUnstartedEndAcrossCrashesAndALostAnswer(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	board := startScratchDispatchOn(t, scratchDispatchOptions{})
	dispatchCallAs(t, board.base, http.MethodPost, "/api/v2/projects",
		map[string]string{"key": "LEGION", "name": "Scratch Legion"}, nil, asPerson)
	durableJoinedExec(t, board.database, `update projects set next_number = 209 where key = 'LEGION'`)
	for _, want := range [][2]string{{durableJoinedStarted, "Adopt the pane a crashed start opened"},
		{durableJoinedUnstarted, "End the launch whose start call never ran"}} {
		var created scratchIssue
		dispatchCallAs(t, board.base, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": "LEGION", "title": want[1], "labels": []string{"legion"},
		}, &created, asPerson)
		if created.Key != want[0] {
			t.Fatalf("Dispatch created %s, want %s", created.Key, want[0])
		}
		setDispatchStatus(t, board.base, created.Key, "in_progress")
	}
	cut := &durableJoinedCut{next: http.DefaultTransport}
	client := dispatch.New(board.base, api.DaemonAPIVersion(), signedScratchDaemonTransport(t, "LEGION", cut))
	for _, issue := range []string{durableJoinedStarted, durableJoinedUnstarted} {
		if _, err := client.PutTaskPlan(ctx, issue, uuid.NewString(), dispatch.TaskPlanWrite{Generation: 1, Source: "default",
			Tasks: []dispatch.WorkflowTask{{ID: durableJoinedTask, Role: "tester", Needs: []string{}, Merges: new(false)}}}); err != nil {
			t.Fatalf("select the plan of %s: %v", issue, err)
		}
	}

	r := newIssueRig(t)
	st := openOutboxStore(t, isolatedOutboxPool(t))
	for _, issue := range []string{durableJoinedStarted, durableJoinedUnstarted} {
		if _, err := st.Pool().Exec(ctx, `insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq)
			values ($1, 'LEGION', $1, 'Recover a launch a crash interrupted', 'testing', 1, 'in_progress', 'A', 1)`, issue); err != nil {
			t.Fatal(err)
		}
		if _, err := st.OpenTreeLifecycle(ctx, r.project, issue, treelifecycle.AuthorityWorkflow); err != nil {
			t.Fatal(err)
		}
	}
	panes := newRealTaskPanes(t, r.project)
	agent := filepath.Join(t.TempDir(), "omp")
	if err := execfile.Write(agent, []byte(durableJoinedAgent), 0o700); err != nil {
		t.Fatal(err)
	}
	panes.opts.Launchers = map[runtime.Backend]tmux.Launcher{runtime.BackendOmp: tmux.NewOmpLauncher(nil, agent)}
	home := ""
	for _, entry := range panes.environ {
		if value, found := strings.CutPrefix(entry, "HOME="); found {
			home = value
		}
	}
	life, die := context.WithCancelCause(ctx)
	first := newDurableJoinedLife(panes.runtime(t), life, map[string]durableJoinedPoint{
		durableJoinedStarted: durableJoinedAfterStart, durableJoinedUnstarted: durableJoinedBeforeStart})
	r.sup.store, r.sup.deps.Store, r.sup.deps.TaskClaim = st, st, st.HasTaskClaim
	r.sup.deps.Specs, r.sup.deps.Runtime = durableJoinedSpecs{st: st, dir: t.TempDir()}, first
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, records: record.NewStore(), dispatch: client, dispatchProject: "LEGION",
		projectID: r.project, outbox: &outbox{supervisor: r.sup}, log: quietLogger(), issueReconcileWake: make(chan struct{}, 1)}
	slotOf := func(issue string) (dispatch.WorkflowSnapshot, dispatch.WorkflowTaskSlot) {
		t.Helper()
		view := readTypedPlan(t, client, issue)
		return view, typedPlanSlot(t, view, durableJoinedTask)
	}

	view, slot := slotOf(durableJoinedStarted)
	cut.mu.Lock()
	cut.path = "/api/v2/issues/" + durableJoinedStarted + "/tasks/" + slot.Key + "/take"
	cut.mu.Unlock()
	if err := w.launchSelectedTask(life, view, slot); err == nil {
		t.Fatalf("the take of %s answered through a connection that broke before its answer", durableJoinedStarted)
	}
	lost, answers, sent := cut.seen()
	var kept durableJoinedAnswer
	if err := json.Unmarshal(lost, &kept); err != nil || len(sent) != 1 || len(answers) != 0 || kept.Attempt == "" || len(kept.WriteRecipients.EventIDs) != 1 {
		t.Fatalf("the broken take sent %+v and Dispatch answered %q (%v), want one committed take of one event whose answer never arrived", sent, lost, err)
	}
	var events int
	durableJoinedQuery(t, board.database, `select count(*) from events where issue_key = $1`, []any{&events}, durableJoinedStarted)
	pending, found, err := st.PendingTaskTake(ctx, durableJoinedStarted, slot.Key)
	if err != nil || !found || pending.Attempt != "" || pending.RequestID != sent[0].RequestID {
		t.Fatalf("the daemon holds the take %+v (found %t, %v) after its answer was lost, want the take under request %s with no attempt",
			pending, found, err, sent[0].RequestID)
	}
	before := readTypedPlan(t, client, durableJoinedStarted)
	if held := typedPlanSlot(t, before, durableJoinedTask); held.Attempt != kept.Attempt {
		t.Fatalf("Dispatch holds the attempt %q for %s after the broken take, want the committed %s", held.Attempt, durableJoinedStarted, kept.Attempt)
	}
	view, slot = slotOf(durableJoinedStarted)
	if err := w.launchSelectedTask(life, view, slot); err != nil {
		t.Fatalf("the daemon's take of %s again: %v", durableJoinedStarted, err)
	}
	_, answers, sent = cut.seen()
	var again durableJoinedAnswer
	if len(sent) != 2 || !reflect.DeepEqual(sent[1], sent[0]) || len(answers) != 1 || json.Unmarshal(answers[0], &again) != nil ||
		again.Task != kept.Task || again.Attempt != kept.Attempt || again.TeamRun != kept.TeamRun || len(again.WriteRecipients.EventIDs) != 0 {
		t.Fatalf("the take again sent %+v and Dispatch answered %q, want the same take under request %s answered with the lost grant of %q and no new event",
			sent, answers, sent[0].RequestID, lost)
	}
	var takes int
	var recorded string
	if err := st.Pool().QueryRow(ctx, `select count(*), coalesce(max(attempt::text) filter (where request_id = $3::uuid), '')
		from task_take_requests where issue = $1 and task_key = $2`, durableJoinedStarted, slot.Key, sent[0].RequestID).Scan(&takes, &recorded); err != nil ||
		takes != 1 || recorded != kept.Attempt {
		t.Fatalf("the daemon holds %d takes of %s, and request %s records the attempt %q (%v), want one take that records %s",
			takes, durableJoinedStarted, sent[0].RequestID, recorded, err, kept.Attempt)
	}
	var attempts, requests, later int
	var receipt string
	durableJoinedQuery(t, board.database, `select (select count(*) from workflow_task_attempts where issue_key = $1 and task_key = $2),
		(select count(*) from workflow_task_take_requests where issue_key = $1 and task_key = $2),
		(select attempt::text from workflow_task_take_requests where issue_key = $1 and request_id = $3::uuid),
		(select count(*) from events where issue_key = $1)`,
		[]any{&attempts, &requests, &receipt, &later}, durableJoinedStarted, slot.Key, sent[0].RequestID)
	after := readTypedPlan(t, client, durableJoinedStarted)
	if attempts != 1 || requests != 1 || receipt != kept.Attempt || later != events || after.Revision != before.Revision {
		t.Fatalf("Dispatch holds %d attempts and %d take receipts of %s (request %s names %q), %d events after %d and the revision %d after %d, want the one committed take",
			attempts, requests, durableJoinedStarted, sent[0].RequestID, receipt, later, events, after.Revision, before.Revision)
	}

	view, slot = slotOf(durableJoinedUnstarted)
	if err := w.launchSelectedTask(life, view, slot); err != nil {
		t.Fatalf("the daemon's take of %s: %v", durableJoinedUnstarted, err)
	}
	var starting sync.WaitGroup
	returned := make(chan string, 2)
	for _, issue := range []string{durableJoinedStarted, durableJoinedUnstarted} {
		view, slot := slotOf(issue)
		starting.Go(func() {
			err := w.launchSelectedTask(life, view, slot)
			returned <- fmt.Sprintf("the start of %s returned %v", issue, err)
		})
	}
	reached := map[string]durableJoinedReach{}
	atDeath := map[string]durableJoinedHeld{}
	tokens := map[string]claim.Token{}
	for range 2 {
		var reach durableJoinedReach
		select {
		case reach = <-first.reached:
		case early := <-returned:
			t.Fatalf("%s before the daemon reached its interruption point", early)
		case <-ctx.Done():
			t.Fatalf("the daemon reached the interruption points %v only: %v", reached, context.Cause(ctx))
		}
		reached[reach.issue] = reach
		_, slot := slotOf(reach.issue)
		launch, found, err := st.LatestTaskLaunch(ctx, reach.issue, slot.Key, slot.Attempt)
		if err != nil || !found {
			t.Fatalf("read the launch of %s at its interruption point: found %t, %v", reach.issue, found, err)
		}
		tokens[reach.issue] = launch.Claim
		atDeath[reach.issue] = durableJoinedRead(t, st, launch.Claim)
	}
	die(errDurableJoinedDied)
	starting.Wait()
	original := reached[durableJoinedStarted].started
	for issue, held := range atDeath {
		if now := durableJoinedRead(t, st, tokens[issue]); !reflect.DeepEqual(now, held) {
			t.Fatalf("the daemon wrote the claim and launch of %s after it died: %+v, then %+v", issue, held, now)
		}
		c, launch := held.claim, held.launches[0]
		if c.State != supervise.StateLaunching || c.Locator != nil || launch.ProcessGeneration != c.Generation || launch.EndedAt != nil {
			t.Fatalf("the daemon died with the claim of %s %s at generation %d with the process %+v and its launch %+v, want a launching claim whose launch is bound to its generation",
				issue, c.State, c.Generation, c.Locator, launch)
		}
	}
	if original.Claim != tokens[durableJoinedStarted] {
		t.Fatalf("the start call of %s returned %+v, want a process of the claim %s", durableJoinedStarted, original, tokens[durableJoinedStarted])
	}
	testwait.Until(t, "the agent the start call opened to take its work (the last read is why it has not)", func() (string, bool) {
		why := durableJoinedTaken(home, atDeath[durableJoinedStarted].launches[0], &original)
		return why, why == ""
	})

	second := newDurableJoinedLife(panes.runtime(t), ctx, nil)
	held := durableJoinedBoot(t, r, st, w, second, tokens[durableJoinedUnstarted], tokens[durableJoinedStarted])
	for _, issue := range []string{durableJoinedUnstarted, durableJoinedStarted} {
		now := durableJoinedRead(t, st, tokens[issue])
		launch := now.launches[0]
		for _, receipt := range []struct {
			what string
			loc  *runtime.Locator
		}{{"claim", now.claim.Locator}, {"launch", launch.ProcessLocator}} {
			why := durableJoinedTaken(home, launch, receipt.loc)
			switch {
			case issue == durableJoinedUnstarted && receipt.loc != nil && why != "":
				t.Errorf("the %s of %s records the process %s, which is no live process that took its work: %s; its start call never ran, so want the launch bound to the queued claim's generation with no process, or unbound",
					receipt.what, issue, receipt.loc.Incarnation, why)
			case issue == durableJoinedUnstarted && receipt.loc != nil:
				t.Errorf("the %s of %s records the process %s, whose start call never ran, want the launch bound to the queued claim's generation with no process, or unbound",
					receipt.what, issue, receipt.loc.Incarnation)
			case issue == durableJoinedStarted && why != "":
				t.Errorf("the %s of %s records the process %+v, which is no live process that took its work: %s", receipt.what, issue, receipt.loc, why)
			}
		}
	}
	if len(held) != 0 {
		t.Errorf("the boot left the starts %v held", held)
	}
	unstarted := durableJoinedRead(t, st, tokens[durableJoinedUnstarted])
	if c, launch := unstarted.claim, unstarted.launches[0]; c.State != supervise.StateQueued || c.Locator != nil || launch.ProcessLocator != nil ||
		launch.EndedAt != nil || launch.ProcessGeneration != 0 && launch.ProcessGeneration != c.Generation {
		t.Errorf("the boot left %s, whose start call never ran, with its claim %s at generation %d holding %+v and its launch %+v, want the launch bound to the queued claim's generation with no process, or unbound",
			durableJoinedUnstarted, c.State, c.Generation, c.Locator, launch)
	}
	if agents := durableJoinedPrompted(t, home, unstarted.launches[0]); len(agents) != 0 {
		t.Errorf("the agents %v read the prompt of %s, whose start call never ran", agents, durableJoinedUnstarted)
	}
	adopted := durableJoinedRead(t, st, tokens[durableJoinedStarted])
	if c, launch := adopted.claim, adopted.launches[0]; c.Locator == nil || launch.ProcessLocator == nil ||
		c.Locator.Incarnation != original.Incarnation || launch.ProcessLocator.Incarnation != original.Incarnation ||
		c.Generation != atDeath[durableJoinedStarted].claim.Generation || launch.ProcessGeneration != c.Generation {
		t.Errorf("the boot recorded the process %+v of the claim at generation %d and %+v of the launch at generation %d for %s, want the process the start call opened, %s, at generation %d",
			c.Locator, c.Generation, launch.ProcessLocator, launch.ProcessGeneration, durableJoinedStarted, original.Incarnation, atDeath[durableJoinedStarted].claim.Generation)
	}
	var binding string
	durableJoinedQuery(t, board.database, `select binding_id::text from workflow_run_launches where issue_key = $1 and run_id = $2::uuid and launch = $3`,
		[]any{&binding}, durableJoinedStarted, adopted.launches[0].Attempt, int64(adopted.launches[0].Launch))
	if binding != adopted.launches[0].BindingID || adopted.launches[0].Attempt != kept.Attempt {
		t.Errorf("Dispatch confirmed the binding %s of attempt %s, and the adopted launch names attempt %s binding %s",
			binding, kept.Attempt, adopted.launches[0].Attempt, adopted.launches[0].BindingID)
	}

	for range 2 {
		view, slot := slotOf(durableJoinedStarted)
		if err := w.launchSelectedTask(ctx, view, slot); err != nil {
			t.Fatalf("the daemon's launch of %s again after the boot: %v", durableJoinedStarted, err)
		}
	}
	pid, _, _ := strings.Cut(original.Incarnation, ":")
	if starts, live := second.startCalls(), panes.panes(t); len(starts) != 0 || len(live) != 1 || live[0] != pid+" 0" {
		t.Errorf("after the boot the daemon made the starts %+v and the tmux server holds the panes %q (pid, dead), want no start and only the live pane %s",
			starts, live, pid)
	}
	if agents := durableJoinedPrompted(t, home, adopted.launches[0]); !slices.Equal(agents, []string{pid}) {
		t.Errorf("the agents %v read the prompt of %s, want only %s", agents, durableJoinedStarted, pid)
	}

	if err := w.endReleasedTaskLaunch(ctx, unstarted.launches[0]); err != nil {
		t.Fatalf("release the launch of %s, which no process serves: %v", durableJoinedUnstarted, err)
	}
	endedLaunch, err := st.ReadTaskLaunch(ctx, unstarted.launches[0].TaskLaunch, unstarted.launches[0].TeamRun)
	endedClaim, found, claimErr := st.ReadClaim(ctx, tokens[durableJoinedUnstarted])
	if err != nil || claimErr != nil || endedLaunch.EndedAt == nil || endedLaunch.ProcessGeneration != 0 || endedLaunch.ProcessLocator != nil ||
		endedLaunch.Session != "" || found && endedClaim.Locator != nil {
		t.Errorf("the release left the launch of %s at %+v (%v) and its claim's process %+v (%v), want the launch ended as one that never started",
			durableJoinedUnstarted, endedLaunch, err, endedClaim.Locator, claimErr)
	}
	if agents := durableJoinedPrompted(t, home, unstarted.launches[0]); len(agents) != 0 {
		t.Errorf("the agents %v read the prompt of %s after its release", agents, durableJoinedUnstarted)
	}
	if starts, live := second.startCalls(), panes.panes(t); len(starts) != 0 || len(live) != 1 || live[0] != pid+" 0" {
		t.Errorf("the release made the starts %+v and left the panes %q, want no start and only the live pane %s", starts, live, pid)
	}
}
