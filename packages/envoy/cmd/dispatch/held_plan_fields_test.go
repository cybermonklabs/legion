//go:build testhooks

package main

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestAServerCreatesTheHeldPlanFieldsOnlyWhereItsSettingIsOn(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	const (
		receipt = "13e783d2-b3d5-43cd-ba1d-a0f2c0fe434c"
		built   = "dispatch://ACME-1/artifact/attests-md#b-built"
	)
	documents := []struct{ name, content string }{
		{"role.md", ":::plan_task{#built role=\"implementer\"}\nShip it.\n:::\n"},
		{"agent.md", ":::plan_task{#built agent=\"builder\"}\nShip it.\n:::\n"},
		{"model.md", ":::plan_task{#built model=\"example-model\"}\nShip it.\n:::\n"},
		{"fixes_defect.md", ":::plan_task{#built fixes_defect=\"" + receipt + "\"}\nShip it.\n:::\n"},
		{"attests.md", ":::plan_task{#built}\nShip it.\n:::\n\n:::plan_task{#read attests=\"" + built + "\"}\nRead it.\n:::\n"},
		{"staged-0.md", ":::plan_task{#placed workspace=\"worktree\"}\nShip it.\n:::\n"},
		{"staged-1.md", ":::plan_task{#imported pull_request=\"acme/widgets#41\"}\nShip it.\n:::\n"},
		{"staged-2.md", ":::component{#parser}\nReads the text.\n:::\n"},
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
	file := readBlockSchemaFile(t)
	heldFields := pmdoc.HeldPlanFieldsForTest()
	if len(heldFields) == 0 {
		t.Fatal("this build holds back no plan field, so its setting has nothing to open")
	}
	off, on := start(nil), start(map[string]string{"DISPATCH_CREATE_HELD_PLAN_FIELDS": "on"})
	opened, refusedAlike := map[string]bool{}, 0
	for _, document := range documents {
		name, content := document.name, document.content
		var held []typedElement
		for _, element := range typedElementsOf(t, file, content) {
			if element.Kind == pmdoc.AttributeElement && element.Block == "plan_task" && slices.Contains(heldFields, element.Name) {
				held = append(held, element)
			}
		}
		without, with := off(name, content), on(name, content)
		if len(held) == 0 {
			if with != without {
				t.Errorf("the post of %q, which holds no held plan field, answered %+v with the setting on, want what it answers without it, %+v", content, with, without)
			}
			if without.status == http.StatusBadRequest {
				refusedAlike++
			}
			continue
		}
		for _, element := range held {
			opened[element.Name] = true
			refusal := "this Dispatch build reads " + element.refusalName + " but cannot write it yet"
			if without.status != http.StatusBadRequest || !strings.Contains(without.refusal, refusal) {
				t.Errorf("unset: the post of a task with %s answered %+v, want %d %q", element.Name, without, http.StatusBadRequest, refusal)
			}
			if with.status != http.StatusCreated || !strings.Contains(with.text, element.kept) {
				t.Errorf("on: the post of a task with %s answered %+v, want %d and a document that keeps %s", element.Name, with, http.StatusCreated, element.kept)
			}
		}
	}
	for _, field := range heldFields {
		if !opened[field] {
			t.Errorf("no document of this test holds the held plan field %s, so whether the setting opens it is unread: add one", field)
		}
	}
	if refusedAlike == 0 {
		t.Error("no document without a held plan field was refused, so whether the setting opens only the held fields is unread")
	}
	const linked = "Before [![A chart](chart.png)](https://example.com/chart \"Chart\") after.\n"
	for setting, post := range map[string]func(name, content string) outcome{"unset": off, "on": on} {
		if got := post("linked.md", linked); got.status != http.StatusCreated || got.text != linked {
			t.Errorf("%s: the post of a picture with a link answered %+v, want %d and a document that keeps the link", setting, got, http.StatusCreated)
		}
	}
}
