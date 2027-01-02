//go:build e2e

package daemon

import (
	"encoding/json"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

func composedTaskAs(id, role string, needs ...string) map[string]any {
	task := composedOutsideTask(id, needs...)
	task["role"] = role
	return task
}

func composedPlanBody(source, artifact string, version int, tasks ...map[string]any) map[string]any {
	body := map[string]any{"source": source, "generation": 1, "plan_group": "owner", "tasks": tasks}
	if artifact != "" {
		body["artifact_id"], body["version"] = artifact, version
	}
	return body
}

func (f *composedOutside) setDependencyProjectVisibility(project, visibility string) {
	f.t.Helper()
	conn, err := pgx.Connect(f.t.Context(), f.board.database)
	if err != nil {
		f.t.Fatal(err)
	}
	defer conn.Close(f.t.Context())
	result, err := conn.Exec(f.t.Context(), `update projects set visibility=$2 where key=$1`, project, visibility)
	if err != nil || result.RowsAffected() != 1 {
		f.t.Fatalf("set the isolated dependency target's visibility to %s: %s (%v)", visibility, result, err)
	}
}

func (f *composedOutside) assertDependencyInput(view composedOutsideWorkflow, consumer, issue, source, repository, head string) {
	f.t.Helper()
	type dependency struct {
		Issue      string `json:"issue"`
		Attempt    string `json:"attempt"`
		Repository string `json:"repository"`
		Revision   string `json:"revision"`
	}
	want := dependency{Issue: issue, Attempt: source, Repository: repository, Revision: head}
	for _, raw := range view.Attempts {
		var attempt struct {
			ID         string `json:"id"`
			Definition struct {
				Inputs []dependency `json:"dependency_inputs"`
			} `json:"definition"`
		}
		if err := json.Unmarshal(raw, &attempt); err != nil {
			f.t.Fatal(err)
		}
		if attempt.ID == consumer {
			if len(attempt.Definition.Inputs) != 1 || attempt.Definition.Inputs[0] != want {
				f.t.Fatalf("consumer's input does not name the same attempt and repository-qualified revision: %+v, want %+v", attempt.Definition.Inputs, want)
			}
			return
		}
	}
	f.t.Fatalf("UNKNOWN: no observed consuming attempt %s on %s", consumer, view.Issue)
}

type composedChildNoInput struct {
	source string
	parent scratchIssue
	child  scratchIssue
	pull   composedPull
}

func (f *composedOutside) prepareChildNoInput(source string, explicit bool, listener *statesListener) composedChildNoInput {
	f.t.Helper()
	p := f.issue(f.home, source+" parent without a child input", "backlog", "")
	q := f.issue(f.home, source+" unbound child still open", "backlog", p.Key)
	var artifact string
	tasks := []map[string]any{composedOutsideTask("independent")}
	var pull composedPull
	if explicit {
		artifact = f.document(p.Key, "independent", "checker")
		tasks = append(tasks, composedTaskAs("checker", "tester", "independent"))
		if listener != nil {
			pull = f.openDeliveryPull(listener, p.Key, "unbound-parent", "main")
			tasks = composedDeliveryTasks(pull, "independent", "checker")
		}
	}
	f.selectAs(source+"-no-input", composedTeam{rig: f.home}, p.Key, uuid.NewString(), composedPlanBody(source, artifact, 1, tasks...), http.StatusOK)
	return composedChildNoInput{source: source, parent: p, child: q, pull: pull}
}

func (f *composedOutside) childNoInput(fixture composedChildNoInput, listener *statesListener) {
	f.t.Helper()
	source, p, q, pull := fixture.source, fixture.parent, fixture.child, fixture.pull
	f.admitWithApprovedSpec(f.home, p)
	w := f.worker(f.home, p.Key, claim.RoleImplementer)
	f.assertStart(w, p.Key, f.workflow(source+"-no-input-start", p.Key).slot(f.t, "independent"))
	if f.home.issue(q.Key).Status == "done" || f.home.issue(p.Key).Status == "done" {
		f.t.Fatal("observing unrelated parent work requires the containing issue and child to be open")
	}
	if listener != nil {
		f.report(w, report.Facts{Summary: "Independent work of the explicit parent", Commit: pull.head, Body: `{}`, PullRequest: pull.result()})
		f.passDeliveryCheck(pull, "checker")
		f.landDeliveryPull(listener, "explicit-parent-protected", pull, true)
		f.refuseOpenChild(f.planTeam(f.home, p.Key), q.Key)
	}
}
