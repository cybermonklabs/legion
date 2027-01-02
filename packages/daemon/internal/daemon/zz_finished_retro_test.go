package daemon

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/store"
)

const (
	zzTeam  = "0d5f4a3e-7c2b-4e8a-9b61-5f0c1d2e3a4b"
	zzWork  = "1816ef6e-6fec-404e-a875-0676e003dfb2"
	zzRetro = "a52e5abc-fc81-470e-9db1-08c40dcd451d"
	zzMerge = "5b0f2c4e-8f53-4c39-9a51-2d1c0f6f7d11"
	zzHead  = "0123456789abcdef0123456789abcdef01234567"
	zzFirst = "9c1d2e3f-5a6b-4c7d-8e9f-0a1b2c3d4e5f"
	zzEarly = "fedcba9876543210fedcba9876543210fedcba98"
)

func TestZZConvertFinishedRetro(t *testing.T) {
	out := os.Getenv("ZZ_DIR")
	retro := func(state, result string) string {
		return fmt.Sprintf(`,{"task":"default","kind":"retro","place":0,"starts":1,"generation":1,"entry":0,"run":%q,"role":"implementer",
			"claim":"legion-legion-legion-209-implementer","record":{"id":%q,"result":%q,"session":"ses-impl"}}`, state, zzRetro, result)
	}
	earlier := fmt.Sprintf(`{"task":"default","kind":"step","place":1,"starts":0,"generation":1,"entry":3,"run":"ended","role":"implementer",
			"claim":"legion-legion-legion-209-implementer","end_commit":%[1]q,"pr_repo":"acme/widgets","pr_number":69,
			"record":{"id":%[2]q,"result":"passed","session":"ses-impl","endCommit":%[1]q}},`, zzEarly, zzFirst)
	for name, run := range map[string]string{"no-retro": "", "finished-retro": retro("ended", "passed"), "open-retro": retro("open", ""),
		"two-pulls": earlier, "no-pull": ""} {
		before, after := "", run
		if name == "two-pulls" {
			before, after = run, ""
		}
		stage := store.TaskWorkflowImportStage{ID: "3c4c93af-ed3a-4cb9-b80c-cd6cc4706fab", Generation: 1,
			Tasks: json.RawMessage(`[{"id":"default","role":"implementer","type":"implementation","generation":1,"legacy_task":"default","legacy_place":1}]`)}
		var source legacyTaskWorkflow
		if err := json.Unmarshal([]byte(fmt.Sprintf(`{
			"tasks":[{"task":"default","generation":1,"state":"running","running_kind":"merge","position":1,"passed_head":%[1]q}],
			"claims":[{"token":"legion-legion-legion-209-merger","session":"ses-merger","generation":1,"role":"merger","state":"ready","locator":{},"serving_generation":1,"served_entry":9}],
			"deliveries":[],
			"runs":[%[5]s
				{"task":"default","kind":"step","place":1,"starts":1,"generation":1,"entry":7,"run":"ended","role":"implementer","claim":"legion-legion-legion-209-implementer",
				 "end_commit":%[1]q,"pr_repo":"acme/widgets","pr_number":70,
				 "record":{"id":%[2]q,"result":"passed","session":"ses-impl","endCommit":%[1]q}},
				{"task":"default","kind":"merge","place":0,"starts":1,"generation":1,"entry":9,"run":"open","role":"merger","claim":"legion-legion-legion-209-merger",
				 "pr_repo":"acme/widgets","pr_number":70,"record":{"id":%[3]q,"session":"ses-merger"}}%[4]s
			]}`, zzHead, zzWork, zzMerge, after, before)), &source); err != nil {
			t.Fatal(err)
		}
		if name == "no-pull" {
			source.Runs = source.Runs[:1]
			source.Runs[0].PRRepo, source.Runs[0].PRNumber = "", 0
			source.Tasks[0].State, source.Claims = "done", nil
		}
		imported, err := convertTaskWorkflow("LEGION-209", stage, zzTeam, source, nil)
		if err != nil {
			t.Fatalf("%s: convert: %v", name, err)
		}
		body, err := json.Marshal(imported)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("ZZ %s import: %s", name, body)
		if err := os.WriteFile(filepath.Join(out, name+".import.json"), body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestZZCloseAfterFinishedRetro(t *testing.T) {
	files, err := filepath.Glob(filepath.Join(os.Getenv("ZZ_DIR"), "*.view.json"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no views: %v", err)
	}
	slices.Sort(files)
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		var snapshot dispatch.WorkflowSnapshot
		if err := json.Unmarshal(raw, &snapshot); err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		t.Logf("ZZ == %s: open %t status %q pulls %+v; closesDelivered %t", strings.TrimSuffix(filepath.Base(file), ".view.json"),
			snapshot.Open, snapshot.Status, snapshot.PullRequests, closesDelivered(snapshot))
		for _, slot := range snapshot.Tasks {
			state := "no attempt"
			if at := slices.IndexFunc(snapshot.Attempts, func(a dispatch.WorkflowAttempt) bool { return a.ID == slot.Attempt }); at >= 0 {
				a := snapshot.Attempts[at]
				state = fmt.Sprintf("attempt %s current %t report %t decision %q passStands %t delivered %t", a.ID[:8], a.Current, a.Report != nil, a.Decision, a.PassStands, a.Delivered)
			}
			without := snapshot
			without.Tasks = slices.DeleteFunc(slices.Clone(snapshot.Tasks), func(s dispatch.WorkflowTaskSlot) bool { return s.Key == slot.Key })
			t.Logf("ZZ    task %s role %s ready %t launchReady %t: %s; closesDelivered without this task %t", slot.Key, slot.Role, slot.Ready, slot.LaunchReady, state, closesDelivered(without))
		}
		unmade := snapshot
		unmade.Tasks = slices.DeleteFunc(slices.Clone(snapshot.Tasks), func(s dispatch.WorkflowTaskSlot) bool { return strings.HasPrefix(s.Key, "generated/") })
		t.Logf("ZZ    closesDelivered without every task that Dispatch made itself: %t", closesDelivered(unmade))
	}
}
