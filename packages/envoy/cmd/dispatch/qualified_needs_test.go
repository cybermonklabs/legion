package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestAProcessCreatesQualifiedTaskNeedsOnlyWhenEnabled(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	const setting = "DISPATCH_CREATE_TASK_QUALIFIED_NEEDS"
	const deploymentRefusal = "this Dispatch deployment reads needs into other issues but does not take a new one. Remove it, or write it again after the deployment enables qualified needs (DISPATCH_CREATE_TASK_QUALIFIED_NEEDS=on)"
	const schemaRefusal = "this Dispatch build reads but cannot introduce needs into other issues. Remove it, or write it again once Dispatch serves block schema version 24, the version that creates them"
	requireIssueTreeThreshold := func(schema pmdoc.BlockSchema, want int) {
		t.Helper()
		for _, block := range schema.Types {
			if block.Name != "plan_task" {
				continue
			}
			needs, declared := block.Attributes.Lookup("needs")
			if !declared || needs.IssueTreeCreatableSince != want {
				t.Fatalf("schema %d serves issue-tree needs from %d (declared: %t), want %d",
					schema.Version, needs.IssueTreeCreatableSince, declared, want)
			}
			return
		}
		t.Fatalf("schema %d did not serve the plan_task block", schema.Version)
	}
	const session = "qualified-needs-architect"
	encode := func(value any) string {
		t.Helper()
		body, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}
	// The off-box worker supplies the released CLI; ordinary Go tests use the same route directly.
	cli := os.Getenv("LEGION_QUALIFIED_NEEDS_DISPATCH_CLI")
	write := func(p *dispatchProcess, issue, markdown, refusal string) {
		t.Helper()
		want := http.StatusOK
		if refusal != "" {
			want = http.StatusBadRequest
		}
		ops := []map[string]string{{"op": "insert", "after": "end", "markdown": markdown}}
		if cli != "" {
			dir := t.TempDir()
			cmd := exec.CommandContext(t.Context(), cli, "doc-edit", "--issue", issue, "--artifact", "plan-md",
				"--ops-json", encode(ops))
			cmd.Dir = dir
			cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "XDG_CONFIG_HOME=" + dir,
				"DISPATCH_URL=" + p.url(""), "DISPATCH_TOKEN=" + dispatchTestAgentToken,
				"DISPATCH_HOST=omp", "DISPATCH_SESSION_ID=" + session}
			out, err := cmd.CombinedOutput()
			t.Logf("dispatch doc-edit --issue %s --artifact plan-md: %v\n%s", issue, err, out)
			if want == http.StatusOK && err != nil || want != http.StatusOK && (err == nil || !strings.Contains(string(out), refusal)) {
				t.Fatalf("structured writer: want HTTP %d, got %v: %s", want, err, out)
			}
			return
		}
		body := encode(map[string]any{"ops": ops, "actor": map[string]string{"kind": "session", "id": session}})
		got := p.send(t, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts/plan-md/edits", body,
			http.Header{"Authorization": {"Bearer " + dispatchTestAgentToken}})
		if got.status != want || want != http.StatusOK && !strings.Contains(string(got.body), refusal) {
			t.Fatalf("structured writer: want HTTP %d, got %s", want, got)
		}
	}

	database := storetest.Open(t)
	dsn := database.Pool.Config().ConnString()
	// Boot once on the store's version, then use the same binaries and saved plans to
	// isolate the effect of the schema version from the deployment setting.
	const signingKey = "qualified-needs-test-signing-key"
	off := startDispatchProcessWith(t, dsn, dispatchOptions{SigningKey: signingKey})
	off.waitHealthy(t)
	off.createProject(t, "ACME", "Acme")
	parent, _ := off.createIssueIn(t, "ACME", "Assemble the instrument", "Connect the input.")
	var child struct{ Key string }
	made := off.call(t, http.MethodPost, "/api/v1/issues",
		encode(map[string]any{"project": "ACME", "parent": parent, "title": "Calibrate the sensor",
			"spec": "Measure the output.", "force": true}), http.StatusCreated)
	if err := json.Unmarshal(made, &child); err != nil || child.Key == "" {
		t.Fatalf("could not create child of %s: %v: %s", parent, err, made)
	}
	putPlan := func(issue string) string {
		t.Helper()
		var created struct{ Artifact struct{ ID string } }
		saved := off.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts",
			encode(map[string]string{"name": "plan.md", "content": ":::plan_task{#calibrate}\nCalibrate the sensor.\n:::\n"}), http.StatusCreated)
		if err := json.Unmarshal(saved, &created); err != nil || created.Artifact.ID == "" {
			t.Fatalf("could not create %s's plan: %v: %s", issue, err, saved)
		}
		return created.Artifact.ID
	}
	parentPlan := putPlan(parent)
	putPlan(child.Key)
	ref := "dispatch://" + child.Key + "/artifact/plan-md#b-calibrate"
	ordinary := fmt.Sprintf(":::plan_task{#local needs=%q}\nUse the local calibration.\n:::\n",
		"dispatch://"+parent+"/artifact/plan-md#b-calibrate")
	qualified := fmt.Sprintf(":::plan_task{#assemble needs=%q}\nUse the child calibration.\n:::\n", ref)
	write(off, parent, ordinary, "")
	write(off, parent, qualified, deploymentRefusal)
	if text := off.documentText(t, parentPlan); strings.Contains(text, ref) || !strings.Contains(text, "#local") {
		t.Fatalf("refused write changed the plan or lost a local need: %s", text)
	}

	offSchema := off.servedSchema(t)
	current := offSchema.Version
	requireIssueTreeThreshold(offSchema, current+1)
	off.Terminate(t)
	off.WaitExit(t, "the setting-off process to release the database")
	setStoreVersion := func(version int) {
		t.Helper()
		changed, err := database.Pool.Exec(t.Context(), `update graph_nodes
			set attributes = jsonb_set(attributes, '{version}', to_jsonb($1::int))
			where kind = 'supertag' and attributes->>'block_type' = 'true'`, version)
		if err != nil || changed.RowsAffected() == 0 {
			t.Fatalf("set the test store's block schema to %d: %v (%s)", version, err, changed)
		}
	}
	setStoreVersion(23)
	options := dispatchOptions{SigningKey: signingKey, Env: map[string]string{setting: "on"}}
	old := startDispatchProcessWith(t, dsn, options)
	old.waitHealthy(t)
	oldSchema := old.servedSchema(t)
	if oldSchema.Version != 23 {
		t.Fatalf("the schema-23 control serves version %d", oldSchema.Version)
	}
	requireIssueTreeThreshold(oldSchema, 24)
	write(old, parent, qualified, schemaRefusal)
	old.Terminate(t)
	old.WaitExit(t, "the version-23 process to release the database")
	setStoreVersion(current)

	on := startDispatchProcessWith(t, dsn, options)
	on.waitHealthy(t)
	write(on, parent, qualified, "")
	onSchema := on.servedSchema(t)
	if onSchema.Version != current || onSchema.Version < 24 {
		t.Fatalf("served schema with the setting on = %d, want the same version as off (%d), at or above 24", onSchema.Version, current)
	}
	requireIssueTreeThreshold(onSchema, 24)
	off = startDispatchProcessWith(t, dsn, dispatchOptions{SigningKey: signingKey, Env: map[string]string{setting: "off"}})
	off.waitHealthy(t)
	write(off, parent, "The instrument is ready.", "")
	if text := off.documentText(t, parentPlan); !strings.Contains(text, ref) || !strings.Contains(text, "The instrument is ready.") {
		t.Fatalf("the edit with the setting off did not keep both the stored need and the new prose: %s", text)
	}
	moveStoreAboveTheBuild(t, t.Context(), database.Pool, current)
	reloaded := off.waitForServedSchema(t, "the reloaded store schema", func(schema pmdoc.BlockSchema) bool {
		return servedType(schema, "claim")
	})
	requireIssueTreeThreshold(reloaded, current+1)
	write(off, parent, strings.Replace(qualified, "#assemble ", "#second-assembly ", 1), deploymentRefusal)
}
