package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestRegisterTaskPlanFromAnAuthoredDispatchDocument(t *testing.T) {
	t.Parallel()
	r, client := newAttestationRig(t)
	ref := "dispatch://" + r.key + "/artifact/plan-md#b-"
	inputs := ref + "a " + ref + "b"
	attests := inputs + " " + ref + "j"
	const model = "prober-model"
	text := fmt.Sprintf(`:::plan_task{#a role="implementer" agent="inventory-json" merges="false"}
Add JSON serialization.
:::

:::plan_task{#b role="implementer" agent="inventory-cli" merges="false"}
Add the format flag.
:::

:::plan_task{#j role="joiner" agent="inventory-join" needs=%q merges="true"}
Join both implementation results.
:::

:::plan_task{#t role="tester" agent="read-results" model=%q needs=%q attests=%q}
Read and check the published results.
:::

:::plan_task{#r role="reviewer" needs=%[3]q attests=%[4]q}
Review both implementations at the joined head.
:::
`, inputs, model, ref+"j", attests)
	artifact := r.document("plan.md", text)
	draft := r.upload("plan.md", strings.Replace(text, model, "draft-model", 1), r.live(artifact).Token)
	if draft.id != artifact || draft.version != 2 {
		t.Fatalf("write the unselected draft: got %+v, want version 2 of %s", draft, artifact)
	}
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register the authored version 1: %d %s", status, body)
	}
	view := readTypedPlan(t, client, r.key)
	if view.Plan == nil || view.Plan.ArtifactID == nil || *view.Plan.ArtifactID != artifact ||
		view.Plan.Version == nil || *view.Plan.Version != 1 || view.Plan.Source != "owner" || len(view.Plan.Tasks) != 5 {
		t.Fatalf("selected workflow = %+v, want the five authored tasks from version 1 of %s", view.Plan, artifact)
	}
	var doc struct {
		RefKey string `json:"ref_key"`
	}
	var version struct {
		Number  int              `json:"number"`
		Authors []dispatch.Actor `json:"authors"`
	}
	r.person(http.MethodGet, "/api/v1/artifacts/"+artifact, nil, http.StatusOK, &doc)
	r.person(http.MethodGet, fmt.Sprintf("/api/v1/artifacts/%s/versions/%d?blocks=true&task-identities=true", artifact, *view.Plan.Version), nil, http.StatusOK, &version)
	if doc.RefKey == "" || version.Number != 1 || !slices.Equal(version.Authors, []dispatch.Actor{{Kind: "user", ID: "step-records"}}) {
		t.Fatalf("selected document %s returned reference %q and version metadata %+v, want version 1 by step-records", artifact, doc.RefKey, version)
	}

	for _, want := range []struct {
		id, role, typ, agent, model string
		needs, attests             []string
		merges                     *bool
	}{
		{id: "a", role: "implementer", typ: "implementation", agent: "inventory-json", merges: new(false)},
		{id: "b", role: "implementer", typ: "implementation", agent: "inventory-cli", merges: new(false)},
		{id: "j", role: "joiner", typ: "joining", agent: "inventory-join", needs: []string{"a", "b"}, merges: new(true)},
		{id: "t", role: "tester", typ: "testing", agent: "read-results", model: model, needs: []string{"j"}, attests: []string{"a", "b", "j"}},
		{id: "r", role: "reviewer", typ: "review", needs: []string{"j"}, attests: []string{"a", "b", "j"}},
	} {
		i := slices.IndexFunc(view.Plan.Tasks, func(task dispatch.WorkflowTask) bool { return task.ID == want.id })
		if i < 0 {
			t.Fatalf("the selected authored graph has no task %s: %+v", want.id, view.Plan.Tasks)
		}
		got := view.Plan.Tasks[i]
		block := doc.RefKey + "#" + want.id + "@1"
		if got.BlockID != block || typedPlanSlot(t, view, want.id).Key != block || got.Role != want.role ||
			got.Type != want.typ || got.Agent != want.agent || got.Model != want.model ||
			!slices.Equal(got.Needs, want.needs) || !slices.Equal(got.Attests, want.attests) || !reflect.DeepEqual(got.Merges, want.merges) {
			t.Fatalf("selected authored task %s = %+v, want block %s and definition %+v", want.id, got, block, want)
		}
	}

	approveTypedPlan(r)
	take := func(id, role, typ, agent string, inputHeads ...string) (*stepClaimant, reportTaskIdentity) {
		t.Helper()
		token, err := claim.AgentToken(r.project, r.key, claim.Agent(agent))
		if err != nil {
			t.Fatal(err)
		}
		worker := r.launched(token, r.key, claim.RoleImplementer, false)
		prompt := worker.receive()
		brief, identity, found := strings.Cut(prompt.Message, "\n\nTask report identity: ")
		key := doc.RefKey + "#" + id + "@1"
		var start reportTaskIdentity
		if err := json.Unmarshal([]byte(identity), &start); err != nil || !found ||
			start.Run == "" || start.Launch == 0 || start.BindingID == "" || start.BindingID != prompt.DeliveryID ||
			start.ReportWriteRoute != report.DurableWriteRoute {
			t.Fatalf("authored task %s received a different launch: %+v (%v)", id, prompt, err)
		}
		for _, head := range inputHeads {
			if !strings.Contains(brief, head) {
				t.Fatalf("authored task %s received no input revision %s in its brief: %q", id, head, brief)
			}
		}
		worker.startTurn(prompt)
		running := readTypedPlan(t, client, r.key)
		attempt := attestationAttempt(t, running, start.Run)
		slot := typedPlanSlot(t, running, id)
		if slot.Key != key || slot.Attempt != start.Run || !attempt.Current ||
			attempt.TaskKey != key || attempt.PlanID != view.Plan.ID || attempt.PlanVersion != 1 ||
			attempt.Definition.ID != id || attempt.Definition.Role != role || attempt.Definition.Type != typ || attempt.Definition.Agent != agent {
			t.Fatalf("%s did not start its selected authored task: slot %+v, attempt %+v", agent, slot, attempt)
		}
		if !slices.ContainsFunc(attempt.Launches, func(launch dispatch.WorkflowLaunch) bool {
			return launch.Number == start.Launch && !launch.Retired && launch.Agent == agent &&
				launch.Session == worker.session && launch.ReportWriteRoute == start.ReportWriteRoute && launch.Placement != nil
		}) {
			t.Fatalf("authored task %s has no confirmed launch %d for session %s: %+v", id, start.Launch, worker.session, attempt.Launches)
		}
		process := lastLaunch(t, r.rt, token)
		saved, found, err := r.st.LatestTaskLaunch(t.Context(), r.key, key, start.Run)
		if err != nil || !found || saved.Launch != start.Launch || saved.BindingID != start.BindingID ||
			saved.Claim != token || saved.Session != worker.session || saved.ProcessLocator == nil ||
			saved.ProcessGeneration == 0 || saved.ProcessGeneration != process.Generation || process.BootToken != worker.bootToken {
			t.Fatalf("authored task %s brief does not match its saved launch for %s: %+v (%v)", id, token, saved, err)
		}
		return worker, start
	}
	a, startA := take("a", "implementer", "implementation", "inventory-json")
	b, startB := take("b", "implementer", "implementation", "inventory-cli")
	branch := claim.IssueBranch(r.key)
	headA := r.repo.Commit(t, branch+".a", map[string]string{"a.txt": "JSON serialization\n"}, "implement A")
	headB := r.repo.Commit(t, branch+".b", map[string]string{"b.txt": "format flag\n"}, "implement B")
	submitTypedPlanReport(t, client, a, startA, report.Facts{Summary: "Implemented A.", Commit: headA, Verdict: "pass", Body: "{}"})
	a.endTurn()
	if join := typedPlanSlot(t, readTypedPlan(t, client, r.key), "j"); join.Ready || join.LaunchReady || join.Attempt != "" {
		t.Fatalf("J was available after only A reported: %+v", join)
	}
	submitTypedPlanReport(t, client, b, startB, report.Facts{Summary: "Implemented B.", Commit: headB, Verdict: "pass", Body: "{}"})
	b.endTurn()
	var joined dispatch.WorkflowSnapshot
	var joinAttempt string
	testwait.Eventually(t, "the selected join task to take both authored inputs", func() bool {
		joined = readTypedPlan(t, client, r.key)
		joinAttempt = typedPlanSlot(t, joined, "j").Attempt
		return joinAttempt != ""
	})
	join := attestationAttempt(t, joined, joinAttempt)
	if !join.Current || join.PlanID != view.Plan.ID || join.PlanVersion != 1 ||
		join.TaskKey != doc.RefKey+"#j@1" || join.Definition.Role != "joiner" || join.Definition.Type != "joining" {
		t.Fatalf("the named successor did not take the selected authored join: %+v", join)
	}
	requireAttestationInputs(t, joined, joinAttempt, []dispatch.WorkflowInput{{Attempt: startA.Run}, {Attempt: startB.Run}})
	t.Logf("the selected join attempt %s took both original implementation attempts", joinAttempt)
	_, startJ := take("j", "joiner", "joining", "inventory-join", headA, headB)
	if startJ.Run != joinAttempt {
		t.Fatalf("inventory-join received a brief for %s, want the current joined attempt %s", startJ.Run, joinAttempt)
	}
	t.Logf("inventory-join received both input revisions on attempt %s launch %d", startJ.Run, startJ.Launch)
	joined = readTypedPlan(t, client, r.key)
	for _, id := range []string{"t", "r"} {
		if checker := typedPlanSlot(t, joined, id); checker.Ready || checker.LaunchReady || checker.Attempt != "" {
			t.Fatalf("checker %s took work before J reported: %+v", id, checker)
		}
	}
}
