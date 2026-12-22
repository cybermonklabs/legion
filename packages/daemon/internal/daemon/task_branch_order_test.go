package daemon

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// TestATasksBranchIsItsIdWhateverTheStartOrder catches branch assignment by start order.
// With the bare issue branch reserved for the first task to start (the negative control),
// a's brief in the first run and b's brief in the second give legion/BORDER-1 instead of their own refs.
func TestATasksBranchIsItsIdWhateverTheStartOrder(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name   string
		starts []string
		addC   bool
	}{
		{name: "a before b", starts: []string{"a", "b"}},
		{name: "b before a", starts: []string{"b", "a"}},
		{name: "add c while a has an open pull request", starts: []string{"a", "b"}, addC: true},
	} {
		t.Run(run.name, func(t *testing.T) {
			want := map[string]string{"a": "legion/BORDER-1.a", "b": "legion/BORDER-1.b"}
			if run.addC {
				want["c"] = "legion/BORDER-1.c"
			}
			r := newTaskBranchOrderRig(t, run.starts[0] == "b")
			plan := tasksPlan{
				order: []string{"a", "b", "integrate"}, needs: map[string][]string{"integrate": {"a", "b"}},
				steps: map[string]string{"a": "implementer:a reviewer", "b": "implementer:b reviewer", "integrate": "tester reviewer"},
			}
			artifact := r.document("plan.md", r.planText(plan))
			if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
				t.Fatalf("register plan version 1: %d %s", status, body)
			}
			r.openGate(phase.Implementing)

			starts := r.takeStarts(run.starts...)
			type pushedTask struct{ branch, commit string }
			pushed := make(map[string]pushedTask, len(want))
			work := func(id string, start takenPrompt) {
				t.Helper()
				step, ok := taskStepOf(start.prompt)
				if !ok || step.task != id || step.phase != string(phase.Implementing) || step.place != 1 {
					t.Fatalf("task %s's first implementation brief: %q", id, start.prompt.Message)
				}
				if step.branch != want[id] {
					t.Errorf("task %s's brief gives branch %q, want %q", id, step.branch, want[id])
				}
				if on := r.inPod(step.dir, "branch", "--show-current"); on != step.branch {
					t.Fatalf("task %s's working copy is on %q, not the branch %q from its brief", id, on, step.branch)
				}
				file := id + ".txt"
				if err := os.WriteFile(filepath.Join(r.local(r.key, step.dir), file), []byte("Work of task "+id+"\n"), 0o644); err != nil {
					t.Fatal(err)
				}
				r.inPod(step.dir, "add", "--", file)
				r.inPod(step.dir, "commit", "--quiet", "-m", "Work of task "+id)
				r.inPod(step.dir, "push", "--quiet", "origin", "HEAD:refs/heads/"+step.branch)
				pushed[id] = pushedTask{step.branch, r.inPod(step.dir, "rev-parse", "HEAD")}
			}
			for _, id := range run.starts {
				work(id, starts[id])
			}

			order := run.starts
			if run.addC {
				aBranch := pushed["a"].branch
				r.hub("a", http.MethodPost, "/repos/"+liveRepo+"/pulls", map[string]string{
					"title": r.key + ": a", "head": aBranch, "base": "main", "body": "Dispatch: " + r.key,
				}, http.StatusCreated, nil)
				pulls := r.repo.PullRequests()
				if len(pulls) != 1 || pulls[0].Head != aBranch || pulls[0].State != "open" {
					t.Fatalf("before adding c: pull requests %+v, want one open on a's branch %s", pulls, aBranch)
				}
				original := pulls[0]
				r.waitProcessed(fmt.Sprintf("%s-pr-%d-opened", r.cfg.Project, original.Number))
				if state := r.taskStates()["a"]; state != record.TaskRunning {
					t.Fatalf("task a with its pull request open stands at %s, want running", state)
				}
				plan.order = []string{"a", "b", "c", "integrate"}
				plan.needs["integrate"] = []string{"a", "b", "c"}
				plan.steps["c"] = "implementer:c reviewer"
				var written struct {
					Version struct{ Number int } `json:"version"`
				}
				r.person(http.MethodPost, "/api/v1/issues/"+r.key+"/artifacts",
					map[string]string{"name": "plan.md", "content": r.planText(plan)}, http.StatusCreated, &written)
				if written.Version.Number != 2 {
					t.Fatalf("revised plan has version %d, want 2", written.Version.Number)
				}
				if status, body := r.registerPlan(artifact, 2); status != http.StatusOK {
					t.Fatalf("register plan version 2: %d %s", status, body)
				}
				work("c", r.takeStarts("c")["c"])
				order = []string{"a", "b", "c"}
				if pulls := r.repo.PullRequests(); len(pulls) != 1 || pulls[0] != original {
					t.Errorf("after adding c: pull requests %+v, want the unchanged pull request %+v", pulls, original)
				}
				var branch, state string
				err := r.st.Pool().QueryRow(t.Context(), `select branch, state from pull_requests
					where issue = $1 and number = $2`, r.key, original.Number).Scan(&branch, &state)
				if err != nil || branch != want["a"] || state != "open" {
					t.Errorf("stored pull request #%d: %q (%s), %v; want open on %q", original.Number, branch, state, err, want["a"])
				}
			}
			checkTaskBranchStarts(t, r, order, want)
			for _, id := range order {
				if head := r.repo.Head(t, want[id]); head != pushed[id].commit {
					t.Errorf("task %s's branch %q holds %q, want the commit the agent pushed: %s", id, want[id], head, pushed[id].commit)
				}
			}
		})
	}
}

func newTaskBranchOrderRig(t *testing.T, bFirst bool) *tasksRig {
	t.Helper()
	proof := newLiveProofOn(t, workflowNATS(t))
	r := newTasksPodRig(t, &proof, false)
	// Each run has its own Dispatch and daemon stores, so it can start from the same issue key.
	const project = "BORDER"
	proof.cfg.Project = project
	proof.cfg.Projects = map[string]config.Project{project: {}}
	proof.cfg.AdmissionCap = 8
	var err error
	if proof.project, err = claim.ProjectToken(project); err != nil {
		t.Fatal(err)
	}
	dispatch := startScratchDispatchOn(t, scratchDispatchOptions{})
	proof.cfg.DispatchURL = dispatch.base
	if err := os.WriteFile(proof.cfg.DispatchTokenFile, []byte(dispatch.token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.ownerStepsRig = &ownerStepsRig{stepRecordsRig: &stepRecordsRig{liveProof: proof, dispatch: dispatch,
		claims: map[claim.Token]*stepClaimant{}, waits: make(chan claim.Token, 16)}, specs: map[string]string{}}
	r.person(http.MethodPost, "/api/v1/projects", map[string]string{"key": project, "name": "Task branch order"}, http.StatusCreated, nil)
	r.person(http.MethodPut, "/api/v1/projects/"+project+"/default-repository", map[string]string{"repo": liveRepo}, http.StatusOK, nil)
	const title = "Tasks use their own branches"
	var issue struct {
		createdIssue
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}
	r.person(http.MethodPost, "/api/v1/issues", map[string]string{
		"project": project, "title": title, "spec": "Give each task its own branch.\n",
	}, http.StatusCreated, &issue)
	if issue.Key != "BORDER-1" || issue.PrimaryArtifactID == "" {
		t.Fatalf("created issue %+v, want BORDER-1 with a primary document", issue)
	}
	r.specs[issue.Key] = issue.PrimaryArtifactID
	r.issues = []walkIssue{{key: issue.Key, title: title, number: 1}}
	r.on(issue.Key)
	var moved createdIssue
	r.person(http.MethodPatch, "/api/v1/issues/"+r.key, map[string]any{
		"status": "in_progress", "labels": []string{"legion"},
	}, http.StatusOK, &moved)
	r.seedAdmitted(moved.Rank, moved.LastSeq)

	// The gate starts ready tasks in the database's task order. Changing only that sort keeps a
	// and b independent and reverses the starts themselves, not merely the brief deliveries.
	if bFirst {
		r.exec(`create collation task_branch_b_first (provider = icu, locale = 'und', rules = '&b<a')`)
		r.exec(`alter table plan_tasks alter column task type text collate task_branch_b_first`)
	}
	r.exec(`create table task_branch_starts (ordinal bigint generated always as identity, task text, branch text)`)
	r.exec(`create function record_task_branch_start() returns trigger language plpgsql as $$
		begin
			insert into task_branch_starts(task, branch) values (new.task, new.branch);
			return new;
		end;
		$$`)
	r.exec(`create trigger record_task_branch_start after update on plan_tasks for each row
		when (old.state = 'waiting' and new.state = 'running') execute function record_task_branch_start()`)
	r.boot()
	r.registerArchitects()
	architect := r.worker(claim.RoleArchitect)
	architect.walksSteps.Store(true)
	architect.turnsAtArrival.Store(true)
	r.keepSessionFile(r.key, architect.session)
	return r
}

func checkTaskBranchStarts(t *testing.T, r *tasksRig, order []string, want map[string]string) {
	t.Helper()
	rows, err := r.st.Pool().Query(t.Context(), `select s.task, s.branch, p.branch from task_branch_starts s
		left join issues i on i.key = $1
		left join plan_tasks p on p.issue = i.key and p.generation = i.generation and p.task = s.task
		order by s.ordinal`, r.key)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var started []string
	for rows.Next() {
		var task, first, current string
		if err := rows.Scan(&task, &first, &current); err != nil {
			t.Fatal(err)
		}
		started = append(started, task)
		if first != want[task] {
			t.Errorf("task %s started on %q, want %q", task, first, want[task])
		}
		if current != first {
			t.Errorf("task %s's branch at start was %q and its row now holds %q; want a branch that stays fixed", task, first, current)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(started, order) {
		t.Fatalf("tasks started in order %v, want %v", started, order)
	}
}
