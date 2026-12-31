package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

var retroLineLacks = []string{"_run_retro_beside_merge.up.sql", "_retro_end_causes.up.sql", "_cap_prompt.up.sql", "_drop_outbox_kinds.up.sql", "_plan_step_together.up.sql",
	"_join_reports.up.sql", "_task_attestations.up.sql"}

var retroLineTitles = []string{"Lessons drafted earlier", "Queued reflection pending", "Owner verdict awaited", "Fresh widget arrives"}

type retroLineRig struct {
	*inFlightRig
	a, b, c *inFlightIssue
	queued  int64
	specs   map[string]string
}

func (r *retroLineRig) seedDefaultRun(issue *inFlightIssue) {
	r.t.Helper()
	key := issue.key
	kind, position, implemented, retroStarted := "step", 5, 2, "null"
	if issue.stands == phase.Retro {
		kind, position, implemented, retroStarted = "retro", 0, 0, "now() - interval '1 hour'"
	}
	r.exec(`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		values ($1, 1, 0, 'default', '', '', now() - interval '1 day')`, key)
	r.exec(`insert into plan_tasks (issue, generation, task, plan_version, block_text, steps_by_default, state, running_kind, position, pass, branch)
		values ($1, 1, 'default', 0, 'The project''s default steps.', true, 'running', $2, $3, 0, $4)`, key, kind, position, claim.IssueBranch(key))
	r.exec(`insert into plan_branches (issue, generation, branch, one_task) values ($1, 1, $2, true)`, key, claim.IssueBranch(key))
	r.exec(`insert into plan_steps (issue, generation, task, position, role, type, agent_key, agent) values
		($1, 1, 'default', 1, 'planner', 'planning', '', 'planner'),
		($1, 1, 'default', 2, 'implementer', 'implementation', '', 'implementer'),
		($1, 1, 'default', 3, 'tester', 'testing', '', 'tester'),
		($1, 1, 'default', 4, 'reviewer', 'review', '', 'reviewer'),
		($1, 1, 'default', 5, 'acceptance', 'review', 'owner', '')`, key)
	r.exec(`update phases set step_task = 'default', step_place = $2 where issue = $1 and role = 'implementer'`, key, implemented)
	r.exec(`insert into run_retros (issue, generation, tree, started_at, retro_started_at)
		values ($1, 1, $1, now() - interval '1 day', `+retroStarted+`)`, key)
	r.exec(`update claims set plugin_contract = $2 where issue = $1`, key, api.OwnerPlanContract)
}

func (r *retroLineRig) queueRetroStart(issue *inFlightIssue) int64 {
	t := r.t
	t.Helper()
	ctx := context.Background()
	var task string
	var entry int64
	if err := r.st.Pool().QueryRow(ctx, `select entry_task, entry from phases where issue = $1 and role = 'implementer'`, issue.key).
		Scan(&task, &entry); err != nil {
		t.Fatalf("read the entry of %s's retro: %v", issue.key, err)
	}
	start, err := json.Marshal(map[string]any{"op": "start", "tree": issue.key, "role": string(claim.RoleImplementer), "task": task,
		"generation": 1, "phase": string(phase.Retro), "entry": entry})
	if err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := r.st.Pool().QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, created_at)
		values ('supervise', $1, $2::jsonb, 0, now() - interval '1 hour', '', now() - interval '1 hour') returning id`,
		issue.key, string(start)).Scan(&id); err != nil {
		t.Fatalf("queue the start of %s's retro as the release before wrote it: %v", issue.key, err)
	}
	return id
}

func (r *retroLineRig) admitted(title string, number int) string {
	r.t.Helper()
	created, spec := r.approvedIssue(title)
	r.person(http.MethodPatch, "/api/v1/issues/"+created.Key, map[string]any{"labels": []string{"legion"}}, http.StatusOK, nil)
	r.issues = append(r.issues, walkIssue{key: created.Key, title: title, number: number})
	r.specs[created.Key] = spec
	r.on(created.Key)
	r.github.open("legion/"+created.Key, number)
	r.todoAgain()
	r.openGate(created.Key)
	return created.Key
}

func (r *retroLineRig) nextChange(issue *inFlightIssue, number int) int {
	t := r.t
	t.Helper()
	r.waitLingerEnded(1)
	architects, implementers := len(launchesOf(r.rt, r.tokenOf(issue.key, claim.RoleArchitect))), len(launchesOf(r.rt, r.tokenOf(issue.key, claim.RoleImplementer)))
	r.todoAgain()
	r.waitStands(issue.key, 2, phase.Planning)
	if row := recordOf(t, r.st.Pool(), r.records, issue.key); row.Generation != 2 || row.NextChange != 2 || row.NextChanges != 1 {
		t.Fatalf("%s stands at generation %d with next change %d of %d started, want generation 2, its first next change",
			issue.key, row.Generation, row.NextChange, row.NextChanges)
	}
	if gate := r.issue(issue.key).DesignGate; gate == nil || gate.ArtifactID != r.specs[issue.key] || gate.CurrentVersion != 1 ||
		gate.ApprovedVersion == nil || *gate.ApprovedVersion != 1 {
		t.Fatalf("%s's design gate = %+v, want version 1 of %s kept approved", issue.key, gate, r.specs[issue.key])
	}
	r.comesBack(issue, claim.RoleArchitect, architects)
	r.onTodaysLine(false)
	r.number = number
	for place := range r.issues {
		if r.issues[place].key == issue.key {
			r.issues[place].number = number
		}
	}
	r.github.openAt("legion/"+issue.key, number, time.Now().Add(time.Second))
	return implementers
}

func (r *retroLineRig) openGate(issue string) {
	t := r.t
	t.Helper()
	status, body := r.d.request(http.MethodPost, "/legion/v1/gates/register", map[string]any{
		"grantId": r.workerOf(issue, claim.RoleArchitect).grant(), "issue": issue, "artifactId": r.specs[issue], "version": 1}, false)
	if status != http.StatusOK {
		t.Fatalf("register_gate of %s = %d %s, want 200", issue, status, body)
	}
	r.waitPhaseOf(issue, phase.Planning)
}

func (r *retroLineRig) comesBack(issue *inFlightIssue, role claim.Role, launched int) {
	t := r.t
	t.Helper()
	token := r.tokenOf(issue.key, role)
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, fmt.Sprintf("a launch of %s past its %d", token, launched), func() bool {
		return len(launchesOf(r.rt, token)) > launched
	})
	c, ok := r.claims[token]
	if !ok {
		t.Fatalf("%s comes back with no pane of an earlier launch", token)
	}
	c.closeConn()
	if _, recorded := issue.sessions[role]; recorded {
		delete(r.claims, token)
		r.resume(issue, role)
		return
	}
	if file := lastLaunch(t, r.rt, token).ResumeSessionFile; file != "/sessions/"+c.session+".jsonl" {
		t.Fatalf("the daemon launched %s again with the session file %q, want a resume of its own session %s", token, file, c.session)
	}
	c.relaunched()
}

func (r *retroLineRig) runWalked(issue string, generation uint64, besideMerge bool) error {
	r.t.Helper()
	ctx := r.t.Context()
	var beside, legacyOpened, taskOpened bool
	var legacyEndedBy string
	if err := r.st.Pool().QueryRow(ctx, `select r.retro_beside_merge, r.opened_at is not null, r.ended_by,
		exists (select 1 from task_retros t where t.issue = r.issue and t.generation = r.generation)
		from run_retros r where r.issue = $1 and r.generation = $2`, issue, int64(generation)).
		Scan(&beside, &legacyOpened, &legacyEndedBy, &taskOpened); err != nil {
		return fmt.Errorf("read the record of run %d of %s: %w", generation, issue, err)
	}
	if beside != besideMerge || legacyOpened || legacyEndedBy != "" || taskOpened != besideMerge {
		return fmt.Errorf("run %d of %s: retro_beside_merge %t, issue-level retro opened %t and ended by %q, task retro exists %t; want %t, false, empty, %t",
			generation, issue, beside, legacyOpened, legacyEndedBy, taskOpened, besideMerge, besideMerge)
	}
	if !besideMerge {
		return nil
	}
	var openedAt time.Time
	var endedAt *time.Time
	var outcome, endedBy string
	if err := r.st.Pool().QueryRow(ctx, `select opened_at, ended_at, outcome, ended_by from task_retros
		where issue = $1 and generation = $2 and task = 'default'`, issue, int64(generation)).
		Scan(&openedAt, &endedAt, &outcome, &endedBy); err != nil {
		return fmt.Errorf("read the default task's retro of %s run %d: %w", issue, generation, err)
	}
	if openedAt.IsZero() || endedAt == nil || outcome != string(record.RetroOutcomePassed) || endedBy != string(record.RetroEndReport) {
		return fmt.Errorf("default task's retro of %s run %d: opened %v ended %v outcome %q ended by %q; want ended passed by its report",
			issue, generation, openedAt, endedAt, outcome, endedBy)
	}
	return nil
}

type phaseWords struct {
	t       *testing.T
	mu      sync.Mutex
	reads   int
	named   map[phase.Phase]bool
	foreign []string
	stop    context.CancelFunc
	done    chan struct{}
}

func watchPhaseWords(t *testing.T, d *daemon) *phaseWords {
	t.Helper()
	watching, stop := context.WithCancel(context.Background())
	w := &phaseWords{t: t, named: map[phase.Phase]bool{}, stop: stop, done: make(chan struct{})}
	go func() {
		defer close(w.done)
		for watching.Err() == nil {
			w.read(watching, d)
			select {
			case <-watching.Done():
			case <-time.After(100 * time.Millisecond):
			}
		}
	}()
	t.Cleanup(w.end)
	return w
}

func (w *phaseWords) read(watching context.Context, d *daemon) {
	replies, cancel := replyContext(w.t)
	defer cancel()
	defer context.AfterFunc(watching, cancel)()
	response, err := operatorGet(replies, d.client, d.base+"/legion/v1/state")
	if err != nil {
		return
	}
	defer response.Body.Close()
	var state api.State
	if response.StatusCode != http.StatusOK || json.NewDecoder(response.Body).Decode(&state) != nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.reads++
	for key, issue := range state.Issues {
		for _, word := range []phase.Phase{issue.Phase, phase.Phase(issue.HeldFrom)} {
			if word == "" {
				continue
			}
			w.named[word] = true
			if !slices.Contains(phase.All, word) {
				w.foreign = append(w.foreign, key+" "+string(word))
			}
		}
	}
}

func (w *phaseWords) end() {
	w.stop()
	testwait.Receive(w.t, "the phase-word watch to end", w.done)
}

func (w *phaseWords) held() error {
	w.end()
	w.mu.Lock()
	defer w.mu.Unlock()
	switch {
	case len(w.foreign) > 0:
		return fmt.Errorf("the daemon's state named phases LEGION_WORKFLOW_PHASES does not hold: %s", strings.Join(w.foreign, ", "))
	case w.reads == 0 || !w.named[phase.Retro] || !w.named[phase.Merging]:
		return fmt.Errorf("the watch read %d answers of the daemon's state naming %v, want answers naming retro and merging: it read none of the walk", w.reads, w.named)
	}
	return nil
}
