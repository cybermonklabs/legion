package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func TestAServerCreatesTheHeldPlanFieldsOnlyWhereItsSettingIsOn(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	const (
		receipt = "13e783d2-b3d5-43cd-ba1d-a0f2c0fe434c"
		built   = "dispatch://ACME-1/artifact/attests-md#b-built"
	)
	held := []struct{ field, content, kept string }{
		{"role", ":::plan_task{#built role=\"implementer\"}\nShip it.\n:::\n", `role="implementer"`},
		{"agent", ":::plan_task{#built agent=\"builder\"}\nShip it.\n:::\n", `agent="builder"`},
		{"model", ":::plan_task{#built model=\"example-model\"}\nShip it.\n:::\n", `model="example-model"`},
		{"fixes_defect", ":::plan_task{#built fixes_defect=\"" + receipt + "\"}\nShip it.\n:::\n", `fixes_defect="` + receipt + `"`},
		{"attests", ":::plan_task{#built}\nShip it.\n:::\n\n:::plan_task{#read attests=\"" + built + "\"}\nRead it.\n:::\n", `attests="` + built + `"`},
	}
	staged := []struct{ element, content string }{
		{"a task's workspace", ":::plan_task{#placed workspace=\"worktree\"}\nShip it.\n:::\n"},
		{"a task's pull_request", ":::plan_task{#imported pull_request=\"acme/widgets#41\"}\nShip it.\n:::\n"},
		{"a component", ":::component{#parser}\nReads the text.\n:::\n"},
	}
	type outcome struct {
		status  int
		refusal string
		text    string
	}
	start := func(env map[string]string) func(name, content string) outcome {
		database := storetest.Open(t)
		process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{Env: env})
		process.waitHealthy(t)
		process.createProject(t, "ACME", "Acme")
		key, _ := process.createIssueIn(t, "ACME", "Plan fields that this release holds back", "Ship it.")
		return func(name, content string) outcome {
			t.Helper()
			body, err := json.Marshal(map[string]string{"name": name, "content": content})
			if err != nil {
				t.Fatal(err)
			}
			answer := process.send(t, http.MethodPost, "/api/v1/issues/"+key+"/artifacts", string(body), asUser(dispatchTestLogin))
			var written struct {
				Error    string `json:"error"`
				Artifact struct {
					ID string `json:"id"`
				} `json:"artifact"`
			}
			if err := json.Unmarshal(answer.body, &written); err != nil {
				t.Fatalf("the post of %s answered %s: %v", name, answer, err)
			}
			result := outcome{status: answer.status, refusal: written.Error}
			if answer.status == http.StatusCreated {
				result.text = process.documentText(t, written.Artifact.ID)
			}
			return result
		}
	}
	off, on := start(nil), start(map[string]string{"DISPATCH_CREATE_HELD_PLAN_FIELDS": "on"})
	for _, row := range held {
		name := row.field + ".md"
		refusal := fmt.Sprintf("this Dispatch build reads attribute %q of typed block \"plan_task\" but cannot write it yet", row.field)
		if got := off(name, row.content); got.status != http.StatusBadRequest || !strings.Contains(got.refusal, refusal) {
			t.Errorf("unset: the post of a task with %s answered %+v, want %d %q", row.field, got, http.StatusBadRequest, refusal)
		}
		if got := on(name, row.content); got.status != http.StatusCreated || !strings.Contains(got.text, row.kept) {
			t.Errorf("on: the post of a task with %s answered %+v, want %d and a document that keeps %s", row.field, got, http.StatusCreated, row.kept)
		}
	}
	for index, row := range staged {
		name := fmt.Sprintf("staged-%d.md", index)
		if without, with := off(name, row.content), on(name, row.content); with != without {
			t.Errorf("the post of %s answered %+v with the setting on, want what it answers without it, %+v", row.element, with, without)
		}
	}
	const linked = "Before [![A chart](chart.png)](https://example.com/chart \"Chart\") after.\n"
	for setting, post := range map[string]func(name, content string) outcome{"unset": off, "on": on} {
		if got := post("linked.md", linked); got.status != http.StatusCreated || got.text != linked {
			t.Errorf("%s: the post of a picture with a link answered %+v, want %d and a document that keeps the link", setting, got, http.StatusCreated)
		}
	}
}
