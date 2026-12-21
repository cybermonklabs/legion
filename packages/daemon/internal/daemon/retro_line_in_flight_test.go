// A run started before the retro-beside-merge release keeps its original line. Later runs,
// including a next change retaining its approved gate, walk the retro beside the merge.
// The rig seeds the old schema, migrates it, and boots the daemon against real Dispatch.
package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// Leave drop_outbox_kinds pending because the withheld cap_prompt migration
// inserts into outbox_kinds during the upgrade. Leave migrations out by name, not by a version
// cutoff: run_retro_beside_merge stands below 20261204000500_stacked_merge_snapshots, which the
// seeded store holds. Leave task_attestations out too: no release before it writes the column, and
// it gives each run row it finds the completion rules of the release before (false) while a row
// written after it takes the task attestations (true), so seeded under it, the runs the release
// before left would take rules none of them ran under.
var retroLineLacks = []string{"_run_retro_beside_merge.up.sql", "_retro_end_causes.up.sql", "_cap_prompt.up.sql", "_drop_outbox_kinds.up.sql", "_plan_step_together.up.sql",
	"_join_reports.up.sql", "_task_attestations.up.sql"}

// retroLineTitles is the title of each issue of the run: the three the release before left, then
// the one admitted after the boot. Dispatch refuses a title that is a near copy of an open one's
// (POSSIBLE_DUPLICATE), so no two share a word that counts.
var retroLineTitles = []string{"Lessons drafted earlier", "Queued reflection pending", "Owner verdict awaited", "Fresh widget arrives"}

// retroLineRig is the walk's rig on the store the release before the retro beside the merge leaves:
// a, in its retro, which the release before delivered to its implementer; b, in its retro, whose
// start that release queued and never delivered (queued, the outbox row of that start); and c, in
// accepting. Each runs the default steps, with the plan rows that release wrote for them. specs is
// the primary document of each issue of the run, by issue, which its gate opens on.
type retroLineRig struct {
	*inFlightRig
	a, b, c *inFlightIssue
	queued  int64
	specs   map[string]string
}

// A run of the release before keeps the retro before the merge. The three issues of the release
// before walk that release's line to done: c's sign-off moves c into its retro, and each retro's
// completion moves its issue into merging, where the merger starts: a's in the session the release
// before recorded, and b's once the start that release queued has been delivered, as that retro.
// c's sign-off comes first, so the line each run's record gives is read at a sign-off before any
// retro ends.
// After them an issue admitted after the boot, d, walks the retro beside the merge
// (walkBesideTheMerge).
// A person's todo after c's merge starts c's next change at generation 2 with its approved gate kept.
// Admission promotes it straight to planning without another register_gate.
// That change walks the retro beside the merge too.
// Each run's record says which line it walked (runWalked), and no answer of the daemon's state names
// a phase LEGION_WORKFLOW_PHASES does not hold (phase.All, watchPhaseWords).
func TestARunOfTheReleaseBeforeKeepsTheRetroBeforeTheMerge(t *testing.T) {
	t.Parallel()
	r := newRetroLineRig(t)
	words := watchPhaseWords(t, r.d)
	rating := stepRecordsRating

	r.on(r.c.key)
	r.accept()

	r.on(r.a.key)
	r.waitPhase(phase.Retro)
	implementer := r.worker(claim.RoleImplementer)
	implementer.take()
	if status, body := r.complete(implementer, r.retroCompletion(&rating)); status != http.StatusOK {
		t.Fatalf("the completion of the retro the release before delivered to %s's implementer = %d %s, want 200", r.a.key, status, body)
	}
	implementer.endTurn()
	r.waitPhase(phase.Merging)
	r.merge()

	r.on(r.b.key)
	r.waitPhase(phase.Retro)
	implementer = r.worker(claim.RoleImplementer)
	if prompt := implementer.take(); prompt.DeliveryID != fmt.Sprintf("outbox:%d", r.queued) || !strings.Contains(prompt.Message, "Phase: retro.") {
		t.Fatalf("%s's implementer was first given delivery %q, %q, want the retro's start the release before queued, outbox:%d",
			r.b.key, prompt.DeliveryID, prompt.Message, r.queued)
	}
	r.finish(implementer, "", r.retroCompletion(&rating), phase.Merging)
	r.merge()

	r.on(r.c.key)
	r.retro()
	r.merge()
	for _, issue := range []*inFlightIssue{r.a, r.b} {
		token := r.tokenOf(issue.key, claim.RoleImplementer)
		if got, kept := r.d.claim(token).Session, issue.sessions[claim.RoleImplementer].id; got != kept {
			t.Fatalf("%s's implementer did its retro in the session %q, want %q, the one the release before recorded", issue.key, got, kept)
		}
	}

	d := r.admitted(retroLineTitles[3], r.number+1)
	r.walkBesideTheMerge(d, rating, nil)

	r.on(r.c.key)
	implementers := r.nextChange(r.c, r.number+2)
	r.walkBesideTheMerge(r.c.key, rating, func() { r.comesBack(r.c, claim.RoleImplementer, implementers) })

	for _, run := range []struct {
		issue       string
		generation  uint64
		besideMerge bool
	}{{r.a.key, 1, false}, {r.b.key, 1, false}, {r.c.key, 1, false}, {d, 1, true}, {r.c.key, 2, true}} {
		if err := r.runWalked(run.issue, run.generation, run.besideMerge); err != nil {
			t.Fatal(err)
		}
	}
	if err := words.held(); err != nil {
		t.Fatal(err)
	}
}

// walkBesideTheMerge walks issue, which stands at its first step on a run of the retro beside the
// merge, through the default steps to its sign-off, which moves it into merging, starts its merger
// and gives its implementer the retro as a task of no phase (accept). The retro rates the plan with
// rating and leaves the issue in merging, and the merge ends the walk at done. planned, when not
// nil, runs once the planner's pass has moved the issue into implementing.
func (r *retroLineRig) walkBesideTheMerge(issue string, rating record.PlanRating, planned func()) {
	t := r.t
	t.Helper()
	r.on(issue)
	r.plan()
	if planned != nil {
		planned()
	}
	r.implement()
	r.test()
	r.review("APPROVED", phase.Accepting)
	merger := r.tokenOf(issue, claim.RoleMerger)
	launched := len(launchesOf(r.rt, merger))
	r.accept()
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the start of "+string(merger)+" at the sign-off of "+issue, func() bool {
		return len(launchesOf(r.rt, merger)) > launched
	})
	implementer := r.worker(claim.RoleImplementer)
	implementer.take()
	if pending := r.d.claim(implementer.token).Pending; pending == nil || pending.Phase != "" {
		t.Fatalf("%s's implementer works %+v after the sign-off, want the retro's task, which names no phase", issue, pending)
	}
	r.finish(implementer, "", r.retroCompletion(&rating), phase.Merging)
	r.merge()
}

func newRetroLineRig(t *testing.T) *retroLineRig {
	t.Helper()
	proof := newLiveProofOn(t, workflowNATS(t))
	st, dsn := storeBefore(t, append(slices.Clone(retroLineLacks), migrationsFrom(t, "_step_runs.up.sql")...)...)
	proof.st, proof.cfg.PostgresDSN = st, dsn
	proof.cfg.Project = "RL" + randomSuffix(t)[:6]
	proof.cfg.Projects = map[string]config.Project{proof.cfg.Project: {}}
	proof.cfg.AdmissionCap = 16
	var err error
	if proof.project, err = claim.ProjectToken(proof.cfg.Project); err != nil {
		t.Fatal(err)
	}
	number, err := strconv.ParseInt(randomSuffix(t)[:6], 16, 64)
	if err != nil {
		t.Fatal(err)
	}
	r := &retroLineRig{inFlightRig: &inFlightRig{stepRecordsRig: &stepRecordsRig{liveProof: proof, dispatch: startScratchDispatchOn(t, scratchDispatchOptions{}),
		github: newStepRecordsGitHub(t), claims: map[claim.Token]*stepClaimant{}, waits: make(chan claim.Token, 16)}}, specs: map[string]string{}}
	if err := os.WriteFile(r.cfg.DispatchTokenFile, []byte(r.dispatch.token+"\n"), 0o600); err != nil {
		t.Fatalf("write the Dispatch token file: %v", err)
	}
	r.cfg.DispatchURL = r.dispatch.base
	r.person(http.MethodPost, "/api/v1/projects", map[string]string{"key": r.cfg.Project, "name": "Retro line"}, http.StatusCreated, nil)
	r.person(http.MethodPut, "/api/v1/projects/"+r.cfg.Project+"/default-repository", map[string]any{"repo": liveRepo}, http.StatusOK, nil)
	var seeded []*inFlightIssue
	for place, stood := range []phase.Phase{phase.Retro, phase.Retro, phase.Accepting} {
		status := workflow.PhaseStatus(stood)
		created, spec := r.approvedIssue(retroLineTitles[place])
		r.person(http.MethodPatch, "/api/v1/issues/"+created.Key, map[string]any{"status": status, "labels": []string{"legion"}}, http.StatusOK, &created)
		issue := &inFlightIssue{walkIssue: walkIssue{key: created.Key, title: retroLineTitles[place], number: int(number) + 1 + place, retroBefore: true},
			stands: stood, sessions: map[claim.Role]inFlightSession{}}
		r.issues = append(r.issues, issue.walkIssue)
		r.specs[issue.key] = spec
		r.github.open("legion/"+issue.key, issue.number)
		r.seedInFlight(issue, stood, status, created, spec)
		r.seedDefaultRun(issue)
		seeded = append(seeded, issue)
	}
	r.a, r.b, r.c = seeded[0], seeded[1], seeded[2]
	r.queued = r.queueRetroStart(r.b)
	if _, err := st.Migrate(context.Background()); err != nil {
		t.Fatalf("migrate the store the release before left to the branch's schema: %v", err)
	}
	r.boot()
	for _, issue := range seeded {
		r.on(issue.key)
		for role := range issue.sessions {
			r.resume(issue, role)
		}
	}
	r.number = int(number) + len(seeded)
	return r
}

// seedDefaultRun writes, with plain SQL in the columns of the release before, what that release
// holds of issue's run on the default steps beside what seedInFlight wrote: version 0 of the
// default plan, its one task default running where the issue stands (its retro, or step 5, the
// owner's acceptance) with the five default steps, the step the implementer's phases row ran, the
// run's row of run_retros, its retro started where the issue stands in its retro, and the claims'
// plugin contract, the owner's plan's.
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

// queueRetroStart writes, with plain SQL, the start of issue's retro that the release before queued
// at the move into it and never ran: a start of the implementer on retro at the issue's generation,
// carrying the entry the move raised on its phases row and that entry's task. It answers the row's
// id.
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

// admitted is an issue titled title that a person hands to Legion after the boot: created in
// Dispatch with its spec approved, labelled and set todo (todoAgain), on pull request number, which
// GitHub lists open. The daemon records it and starts its architect, whose register_gate of the
// spec opens its gate (openGate), and the issue's run starts at planning. It answers the issue's
// key, which the walk's steps act on from then on.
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

// nextChange is a person's todo on issue, done after its merge, once its linger has closed its tree.
// The request starts its one next change at generation 2 with its approved spec and version kept.
// Admission promotes it straight to planning and resumes its architect in its session (comesBack).
// The change walks the retro beside the merge without another register_gate.
// It runs on pull request number, which GitHub lists open on the same branch after the change's
// clear of the merged pull request of the run before.
// It answers how many launches the implementer's claim had before the change, which the planner's
// pass relaunches.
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
	// GitHub dates an update to the second, and the change's clear is before now.
	r.github.openAt("legion/"+issue.key, number, time.Now().Add(time.Second))
	return implementers
}

// openGate is the architect of issue, a root at admitted, registering version 1 of its spec
// (register_gate), which a person approved, and so opening its gate: the run then starts at
// planning, the first of the default steps.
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

// comesBack is role's pane on issue coming up in the launch the daemon makes of its claim past the
// first launched ones, in the session the claim kept: a claim the release before recorded resumes
// the session it recorded (inFlightRig.resume), and one this release launched its own
// (stepClaimant.relaunched). The pane of the launch before closes with its process.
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

// runWalked says whether the record of issue's run generation (record.RunRetro) names the line the
// run walked: the retro beside the merge (besideMerge), which a run's retro of no phase opened and
// its report ended; or the line of the release before, on which no such retro opened. The error
// names what the row holds instead.
func (r *retroLineRig) runWalked(issue string, generation uint64, besideMerge bool) error {
	r.t.Helper()
	var beside, opened bool
	var endedBy string
	if err := r.st.Pool().QueryRow(context.Background(), `select retro_beside_merge, opened_at is not null, ended_by from run_retros
		where issue = $1 and generation = $2`, issue, int64(generation)).Scan(&beside, &opened, &endedBy); err != nil {
		return fmt.Errorf("read the record of run %d of %s: %w", generation, issue, err)
	}
	if beside != besideMerge || opened != besideMerge || besideMerge && endedBy != string(record.RetroEndReport) {
		return fmt.Errorf("the record of run %d of %s says retro_beside_merge %t, a retro of no phase opened %t and ended by %q; want %t, %t and, opened, ended by its report",
			generation, issue, beside, opened, endedBy, besideMerge, besideMerge)
	}
	return nil
}

// phaseWords is every answer of GET /legion/v1/state a watch read (watchPhaseWords): how many it
// read, each phase word one named, an issue's phase or the phase it is held from, and each such
// word phase.All does not hold, with its issue.
type phaseWords struct {
	t       *testing.T
	mu      sync.Mutex
	reads   int
	named   map[phase.Phase]bool
	foreign []string
	stop    context.CancelFunc
	done    chan struct{}
}

// watchPhaseWords reads d's state every 100ms until the test ends or held reads what it watched,
// each read under a replyContext of its own that the watch's end also cancels. A read that fails,
// as one does while d stops, is no answer and is not counted.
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

// read is one read of d's state, with the operator's bearer, whose phase words it keeps. It waits
// for its answer under a replyContext of its own, which the end of watching cancels.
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

// end stops the watch and waits for its last read.
func (w *phaseWords) end() {
	w.stop()
	testwait.Receive(w.t, "the phase-word watch to end", w.done)
}

// held ends the watch and says whether each answer it read named only phases of phase.All, and
// it read the retro and merging among them. The error names the words outside phase.All.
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
