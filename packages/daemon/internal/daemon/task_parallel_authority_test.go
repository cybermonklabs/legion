package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func TestThreeTasksOfOneRoleUseDispatchPlacement(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, client := newAttestationRig(t)
	revision := r.repo.Head(t, "main")
	copies := parallelTaskWorkspace(t, r, revision)
	tasks := []struct{ id, agent string }{
		{"a", "implementer"},
		{"b", "implementer-2"},
		{"c", "implementer-3"},
	}
	var plan strings.Builder
	prefix := "legion-" + r.project + "-" + strings.ToLower(r.key) + "-"
	var wantTokens []string
	for _, task := range tasks {
		branch := "legion/" + r.key + "." + task.id
		copies.tasks[task.id] = sameRoleWorkingCopy{branch: branch, revision: revision}
		wantTokens = append(wantTokens, prefix+task.agent)
		fmt.Fprintf(&plan, `:::plan_task{#%s role="implementer" agent=%q workspace="worktree" merges="false"}
Run `+"`legion working-copy --branch %s`"+` with --from set to the assigned revision in this brief. Work in the directory the command prints.
:::

`, task.id, task.agent, branch)
	}
	artifact := r.document("plan.md", plan.String())
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("select the three-worktree plan: %d %s", status, body)
	}
	var doc struct {
		RefKey string `json:"ref_key"`
	}
	r.person(http.MethodGet, "/api/v1/artifacts/"+artifact, nil, http.StatusOK, &doc)
	selected := readTypedPlan(t, client, r.key).Plan
	if doc.RefKey == "" || selected == nil || selected.ID == "" || selected.Source != "owner" ||
		selected.ArtifactID == nil || *selected.ArtifactID != artifact || selected.Version == nil || *selected.Version != 1 || len(selected.Tasks) != 3 {
		t.Fatalf("Dispatch selected %+v, want the three tasks from version 1 of %s (%q)", selected, artifact, doc.RefKey)
	}
	approveTypedPlan(r)

	// Do not attach any implementer until every one has been spawned. A worker cannot unblock a sibling by finishing a turn.
	var started []string
	if !testwait.Holds(stepRecordsWait, testwait.Poll, func() bool {
		started = started[:0]
		for _, call := range r.rt.CallsOf("Spawn") {
			if call.Spec.Issue == r.key && call.Spec.Role == claim.RoleImplementer {
				started = append(started, string(call.Spec.Claim))
			}
		}
		slices.Sort(started)
		return slices.Equal(started, wantTokens)
	}) {
		t.Fatalf("implementers spawned before any implementer registered = %v, want %v", started, wantTokens)
	}
	workers := make([]*stepClaimant, len(tasks))
	prompts := make([]string, len(tasks))
	identities := make([]reportTaskIdentity, len(tasks))
	for i, task := range tasks {
		worker := r.launched(claim.Token(wantTokens[i]), r.key, claim.RoleImplementer, false)
		prompt := worker.receive()
		text, identity, ok := strings.Cut(prompt.Message, "\n\nTask report identity: ")
		key := doc.RefKey + "#" + task.id + "@1"
		start := &identities[i]
		if err := json.Unmarshal([]byte(identity), start); !ok || err != nil || !strings.HasPrefix(text, "Work on task "+key+" of "+r.key+" as implementer.") ||
			start.Run == "" || start.Launch != 1 || start.BindingID == "" || start.BindingID != prompt.DeliveryID ||
			start.Phase != phase.Implementing || start.ReportWriteRoute != report.DurableWriteRoute {
			t.Fatalf("task %s received a different launch: %+v (%v)", task.id, prompt, err)
		}
		worker.startTurn(prompt)
		workers[i], prompts[i] = worker, text
	}

	// Dispatch publishes the launch and placement in its workflow view, and keeps the home team's binding private.
	board, err := pgx.Connect(ctx, r.dispatch.database)
	if err != nil {
		t.Fatalf("open the scratch Dispatch database for binding readback: %v", err)
	}
	t.Cleanup(func() { _ = board.Close(testwait.Context(t)) })
	view := readTypedPlan(t, client, r.key)
	_, creates := r.podLaunches()
	if len(creates) != 1 {
		t.Fatalf("the runtime created %v, want one issue pod", creates)
	}
	name, pod, _ := strings.Cut(creates[0], " ")
	if name != "sandbox-"+strings.ToLower(r.key) || pod == "" {
		t.Fatalf("the runtime created %q, want the issue pod of %s", creates[0], r.key)
	}
	seenSessions, seenAttempts, seenBindings := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for i, task := range tasks {
		worker, start := workers[i], identities[i]
		key := doc.RefKey + "#" + task.id + "@1"
		slot := typedPlanSlot(t, view, task.id)
		attempt := attestationAttempt(t, view, start.Run)
		if slot.Key != key || slot.Role != "implementer" || slot.Attempt != start.Run || slot.TeamRun == "" || slot.TeamRun != attempt.TeamRun ||
			!attempt.Current || attempt.TaskKey != key || attempt.PlanID != selected.ID || attempt.PlanVersion != 1 || attempt.Report != nil ||
			attempt.Definition.Agent != task.agent || len(attempt.Inputs) != 0 || len(attempt.Launches) != 1 {
			t.Fatalf("task %s lacks its selected and taken Dispatch attempt: slot %+v, attempt %+v", task.id, slot, attempt)
		}
		launch := attempt.Launches[0]
		wantPlacement := report.Placement{Workspace: "worktree", PlaceKey: r.key + "/" + key, Repository: liveRepo, Revision: revision}
		if launch.Number != start.Launch || launch.Agent != task.agent || launch.Session != worker.session || launch.Session == "" ||
			launch.Retired || launch.EndedAt != nil || launch.ReportWriteRoute != report.DurableWriteRoute ||
			launch.Placement == nil || *launch.Placement != wantPlacement {
			t.Fatalf("task %s's confirmed Dispatch launch = %+v, placement %+v, want %+v in session %s", task.id, launch, launch.Placement, wantPlacement, worker.session)
		}
		var binding string
		err := board.QueryRow(ctx, `select binding_id::text from workflow_run_launches
			where issue_key = $1 and run_id = $2::uuid and launch = $3`, r.key, start.Run, start.Launch).Scan(&binding)
		if err != nil || binding != start.BindingID || seenBindings[binding] || seenSessions[launch.Session] || seenAttempts[attempt.ID] {
			t.Fatalf("task %s reused or lost its Dispatch identity: attempt %s, session %s, binding %s (%v) for prompt %+v", task.id, attempt.ID, launch.Session, binding, err, start)
		}
		seenBindings[binding], seenSessions[launch.Session], seenAttempts[attempt.ID] = true, true, true
		var takes int
		err = r.st.Pool().QueryRow(ctx, `select count(*) from task_take_requests
			where issue = $1 and task_key = $2 and team_run = $3::uuid and attempt = $4::uuid and not refused`, r.key, key, slot.TeamRun, start.Run).Scan(&takes)
		if err != nil || takes != 1 {
			t.Fatalf("task %s has %d recorded takes for Dispatch attempt %s (%v), want one", task.id, takes, start.Run, err)
		}
	}

	// Make the default remote tip differ from the confirmed revision so skipping --from would select the wrong checkout.
	r.repo.Commit(t, "main", map[string]string{"later.txt": "main moved after the launches\n"}, "Advance main after confirmation")
	if r.repo.Head(t, "main") == revision {
		t.Fatal("the fixture did not advance main beyond the confirmed revision")
	}
	for i, task := range tasks {
		prepareParallelTaskCopy(t, copies, task.id, prompts[i])
	}
	copies.check(t)

	// All three turns are still open, including after the commands above. Enumerate the whole role, including claims that never spawned.
	var tokens []string
	err = r.st.Pool().QueryRow(ctx, `select coalesce(array_agg(token order by token collate "C"), '{}') from claims
		where project = $1 and issue = $2 and role = 'implementer'`, r.project, r.key).Scan(&tokens)
	if err != nil || !slices.Equal(tokens, wantTokens) {
		t.Fatalf("stored implementer claims = %v (%v), want exactly %v", tokens, err, wantTokens)
	}
	for i, task := range tasks {
		worker, start := workers[i], identities[i]
		key := claim.TaskLaunch{Issue: r.key, Task: doc.RefKey + "#" + task.id + "@1", Attempt: start.Run, Launch: 1}
		slot := typedPlanSlot(t, view, task.id)
		saved, err := r.st.ReadTaskLaunch(ctx, key, slot.TeamRun)
		if err != nil || saved.Claim != worker.token || saved.BindingID != start.BindingID || saved.Session != worker.session ||
			saved.EndedAt != nil || saved.ProcessLocator == nil || saved.ProcessLocator.Sandbox == nil || saved.ProcessLocator.Sandbox.PodUID != pod {
			t.Fatalf("task %s has no live launch for %s in pod %s: %+v (%v)", task.id, worker.token, pod, saved, err)
		}
		current, found, err := r.st.ReadClaim(ctx, worker.token)
		_, inTurn := current.OpenTurn()
		if err != nil || !found || current.State != supervise.StateWorking || !inTurn || current.Session != worker.session ||
			current.Generation != saved.ProcessGeneration || !reflect.DeepEqual(current.Locator, saved.ProcessLocator) ||
			current.Pending == nil || current.Pending.TaskLaunch == nil || *current.Pending.TaskLaunch != key ||
			current.Pending.ID != start.BindingID || current.Pending.ConfirmedAt.IsZero() {
			t.Fatalf("task %s's claim is not working on its confirmed launch: %+v (%v)", task.id, current, err)
		}
		t.Logf("task %s: attempt %s, claim %s, session %s, pod %s, copy %s at %s",
			task.id, start.Run, worker.token, worker.session, pod, copies.tasks[task.id].dir, revision)
	}
	var spawned []string
	for _, call := range r.rt.Calls() {
		if call.Method == "Stop" && slices.Contains(wantTokens, string(call.Locator.Claim)) {
			t.Fatalf("runtime stopped implementer %s during the overlap", call.Locator.Claim)
		}
		if call.Spec.Issue != r.key || call.Spec.Role != claim.RoleImplementer {
			continue
		}
		switch call.Method {
		case "Spawn":
			spec := call.Spec
			if spec.TaskScope || spec.TaskPodUID != "" || spec.Repository.StringOrEmpty() != liveRepo || spec.ReviewHead != revision {
				t.Fatalf("runtime did not launch %s at %s in the issue pod: %+v", spec.Claim, revision, spec)
			}
			spawned = append(spawned, string(spec.Claim))
		case "Resume":
			t.Fatalf("runtime resumed implementer %s in this fresh issue", call.Spec.Claim)
		}
	}
	slices.Sort(spawned)
	if !slices.Equal(spawned, wantTokens) {
		t.Fatalf("the runtime spawned implementers %v, want %v", spawned, wantTokens)
	}
	r.inOnePod()
}

func parallelTaskWorkspace(t *testing.T, r *tasksRig, revision string) *sameRoleWorkingCopies {
	t.Helper()
	state := r.local(r.key, "native-workspace")
	if err := os.MkdirAll(state, 0o700); err != nil {
		t.Fatal(err)
	}
	state, err := filepath.EvalSymlinks(state)
	if err != nil {
		t.Fatal(err)
	}
	located, err := workspace.Location(state, r.issueRepo(), r.key)
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{filepath.Dir(located.Clone), filepath.Dir(located.Dir)} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	git := fixturegit.Isolated(t, t.TempDir())
	git.Run(state, "jj", "git", "clone", "--colocate", r.repo.Dir(), located.Clone)
	git.Run(located.Clone, "jj", "workspace", "add", located.Dir, "--name", filepath.Base(located.Dir), "--revision", revision)
	const origin = "https://github.com/acme/widgets.git"
	git.Run(located.Clone, "git", "config", "url."+r.repo.Dir()+".insteadOf", origin)
	git.Run(located.Clone, "git", "config", "remote.origin.url", origin)
	bin := t.TempDir()
	for name, script := range map[string]string{
		"git": "#!/bin/sh\nGIT_ALLOW_PROTOCOL=file exec \"$ROW1198_GIT\" \"$@\"\n",
		"gh": `#!/bin/sh
set -eu
test "$#" -eq 8
test "$1 $2 $3 $4 $5 $7" = "api -X POST repos/acme/widgets/git/refs -f -f"
case "$6" in ref=refs/heads/legion/*) ;; *) exit 2 ;; esac
case "$8" in sha=*) ;; *) exit 2 ;; esac
exec "$ROW1198_GIT" --git-dir="$ROW1198_ORIGIN" update-ref "${6#ref=}" "${8#sha=}" ""
`,
	} {
		if err := execfile.Write(filepath.Join(bin, name), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	legion := git.With("LEGION_WORKSPACE="+located.Dir, "ROW1198_GIT="+fixturegit.CompiledGit(t), "ROW1198_ORIGIN="+r.repo.Dir(),
		"PATH="+bin+string(filepath.ListSeparator)+os.Getenv("PATH"))
	base := git.Run(r.repo.Dir(), "git", "rev-parse", revision+"^")
	return &sameRoleWorkingCopies{issue: r.key, base: base, workspace: located, repo: r.repo, git: git, legion: legion,
		binary: buildLegion(t), tasks: make(map[string]sameRoleWorkingCopy)}
}

func prepareParallelTaskCopy(t *testing.T, copies *sameRoleWorkingCopies, task, prompt string) {
	t.Helper()
	copy := copies.tasks[task]
	want := copies.workspace.Dir + "." + task
	if _, err := os.Stat(want); !errors.Is(err, os.ErrNotExist) || copies.repo.Head(t, copy.branch) != "" {
		t.Fatalf("task %s had a checkout or remote branch before the worker's command (stat %v)", task, err)
	}
	_, command, present := strings.Cut(prompt, "`legion working-copy --branch ")
	branch, _, closed := strings.Cut(command, "`")
	_, assignment, assigned := strings.Cut(prompt, "\n\nUse "+liveRepo+" at revision ")
	revision, _, terminated := strings.Cut(assignment, ".\n\n")
	if !present || !closed || branch != copy.branch || !assigned || !terminated || revision != copy.revision {
		t.Fatalf("task %s did not receive branch %s and confirmed revision %s: %q", task, copy.branch, copy.revision, prompt)
	}
	copy.dir = strings.TrimSpace(copies.legion.Out(copies.workspace.Dir, copies.binary, "working-copy", "--branch", branch, "--from", revision))
	if !filepath.IsAbs(copy.dir) || copy.dir != want {
		t.Fatalf("task %s's working-copy command returned %q, want %q", task, copy.dir, want)
	}
	if head := copies.repo.Head(t, copy.branch); head != copy.revision {
		t.Fatalf("the worker created %s at %s, want the confirmed revision %s", copy.branch, head, copy.revision)
	}
	copies.git.Run(copy.dir, "sh", "-c", `printf '%s\n' "$1" > task.txt`, "worker", task)
	copies.tasks[task] = copy
}
