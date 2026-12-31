//go:build twobuild

package main

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
)

func requireCLITaskRecords(t *testing.T, cli cliBuild, server *dispatchProcess, broker *ciphertokentest.StubBroker, serverName string) {
	home := t.TempDir()
	project := uniqueProjectKey(t, "REC")
	server.createProject(t, project, "Task records")
	issue, _ := server.createIssueIn(t, project, "The task whose records the CLI reads", "# Spec\n")
	daemon := seedSession("legion-daemon:" + project)
	const agent, model = "ses-records-implementer", "test-provider/records-model"
	run := func(args ...string) cliRun {
		t.Helper()
		return cli.runOK(t, server, serverName, home, args...)
	}

	published := run("artifact", "--issue", issue, "--name", "plan.md", "--content", "# Plan\n\n- build: implementer\n")
	if !strings.Contains(published.stdout, "Uploaded plan.md as version 1") {
		t.Fatalf("dispatch artifact --name plan.md did not report version 1:\n%s", published)
	}
	var planDocument struct {
		ID string `json:"id"`
	}
	getJSON(t, server, "/api/v1/issues/"+issue+"/artifacts/plan.md", &planDocument)
	writeAsDaemon := func(path string, body map[string]any) {
		t.Helper()
		if answer := sendAsDaemon(t, server, broker, project, http.MethodPut, path, jsonBody(t, body)); answer.status != http.StatusOK {
			t.Fatalf("PUT %s as the daemon of %s: %s, want 200", path, project, answer)
		}
	}
	writeAsDaemon("/api/v1/issues/"+issue+"/plans/"+uuid.NewString(), map[string]any{
		"actor": daemon, "generation": 1, "source": "owner", "artifact_id": planDocument.ID, "version": 1,
		"tasks": []map[string]any{{"id": "build", "steps": []string{"implementer"}, "needs": []string{}}},
	})
	started := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	for i, result := range []string{"failed", "passed"} {
		at := started.Add(time.Duration(i) * time.Minute)
		writeAsDaemon("/api/v1/issues/"+issue+"/steps/"+uuid.NewString(), map[string]any{
			"actor": daemon, "task": "build", "step": 1, "kind": "step", "role": "implementer", "type": "implementation",
			"agent": agent, "model": model, "generation": 1, "started_at": at, "ended_at": at.Add(30 * time.Second), "result": result,
		})
	}

	for _, row := range []struct {
		operation string
		args      []string
		want      []string
	}{
		{"the issue's step records, with each step's role, type, agent, model and result", []string{"steps", "--issue", issue},
			[]string{issue + ": 2 steps in 1 tasks", "implementer implementation attempt", agent + " " + model, " failed ", " passed "}},
		{"the handoff the task records", []string{"handoff-write", "--issue", issue, "--phase", "implement", "--body", `{"head":"records-head"}`},
			[]string{"Recorded the implement handoff of " + issue + ", version 1"}},
		{"the task's latest handoff", []string{"handoff-read", "--issue", issue, "--phase", "implement"}, []string{"records-head"}},
	} {
		if got := run(row.args...); !containsAll(got.stdout, row.want) {
			t.Fatalf("%s: dispatch %s printed not all of %q from the %s's answer:\n%s", row.operation, strings.Join(row.args, " "), row.want, serverName, got)
		}
	}

	server.call(t, http.MethodPatch, "/api/v1/issues/"+issue, jsonBody(t, map[string]string{"status": "done"}), http.StatusOK)
	finished := run("plans", "--project", project)
	for _, want := range []string{issue + " closed ", "plan owner (1 tasks: implementer)", "failed steps 1"} {
		if !strings.Contains(finished.stdout, want) {
			t.Fatalf("the project's finished issues: dispatch plans --project %s printed no %q from the %s's answer:\n%s", project, want, serverName, finished)
		}
	}
}

func containsAll(text string, parts []string) bool {
	for _, part := range parts {
		if !strings.Contains(text, part) {
			return false
		}
	}
	return true
}
