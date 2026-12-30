//go:build multiprocess && testhooks

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Three processes serve one database, one role each, with the version pass's interval at 200 ms:
//   - the worker alone lists the version pass among its jobs, and makes a delta of the older of two
//     versions that the api process saved;
//   - with the api process's row gone from server_process_version_forms, which is how a live process
//     of a build that reads no delta row stands in the registry, the worker logs that it waits for
//     that process and for fifteen intervals writes no delta of a version saved meanwhile;
//   - with that row back, the worker writes the delta it held back.
//
// Every version reads through the api process as it did when it was the newest.
//
//nolint:paralleltest // it holds a quiet window, which the parallel tests' load could stretch past a pass that ran anyway, and so pass with the defect present.
func TestAWorkerAloneRunsTheVersionPassAndWaitsForAnAPIProcessThatReadsNoDelta(t *testing.T) {
	dispatchSlots.reserve(t, 3)
	database := storetest.Open(t)
	servers, instances := make(map[string]*dispatchProcess), make(map[string]string)
	for _, role := range []string{"api", "rooms", "worker"} {
		servers[role] = startTaggedRole(t, database, "version-pass-"+role, role, dispatchOptions{
			SigningKey: multiprocessSigningKey,
			Env:        map[string]string{"DISPATCH_TEST_VERSION_PASS_INTERVAL": versionPassInterval.String()},
		})
	}
	for role, process := range servers {
		process.waitHealthy(t)
		instances[role] = roleRegistryInstance(t, database, process)
		started := strings.Split(roleLogFields(t, process, roleJobsLog)["jobs"], ", ")
		if runs := slices.Contains(started, jobs[jobVersionPass].name); runs != (role == "worker") {
			t.Errorf("the %s process started the version pass: %t; its jobs: %q", role, runs, started)
		}
	}
	api, worker := servers["api"], servers["worker"]

	api.createProject(t, "ROLE", "Roles")
	issue, _ := api.createIssueIn(t, "ROLE", "Versions by role", "The spec.")
	var notes string
	saved := make(map[int]string)
	save := func(number int) {
		t.Helper()
		artifacts := "/api/v1/issues/" + issue + "/artifacts"
		upload := map[string]any{"name": "notes.md", "content": fmt.Sprintf("# Notes\n\nA line that stays.\n\nSaved as version %d.\n", number)}
		if base := api.uploadBase(t, artifacts, "notes.md"); base != nil {
			upload["precondition"] = base
		}
		body, err := json.Marshal(upload)
		if err != nil {
			t.Fatal(err)
		}
		var answer struct {
			Artifact struct {
				ID string `json:"id"`
			} `json:"artifact"`
		}
		uploaded := api.call(t, http.MethodPost, artifacts, string(body), http.StatusCreated)
		if err := json.Unmarshal(uploaded, &answer); err != nil || answer.Artifact.ID == "" {
			t.Fatalf("decode the save's answer: %v: %s", err, uploaded)
		}
		notes = answer.Artifact.ID
		saved[number] = api.readVersionMarkdown(t, notes, number)
	}
	awaitDeltas := func(what string, want ...int) {
		t.Helper()
		testwait.Until(t, what, func() (fmt.Stringer, bool) {
			return worker.Output, slices.Equal(deltaVersions(t, database), want)
		})
		for number, text := range saved {
			if read := api.readVersionMarkdown(t, notes, number); read != text {
				t.Errorf("version %d reads %q once versions %v are deltas, want %q as when it was the newest", number, read, want, text)
			}
		}
	}

	save(1)
	save(2)
	awaitDeltas("the worker to make a delta of the version the api process saved first", 1)

	ctx := testwait.Context(t)
	if _, err := database.Pool.Exec(ctx, `delete from server_process_version_forms where instance = $1`, instances["api"]); err != nil {
		t.Fatalf("take back the api process's version form: %v", err)
	}
	testwait.Until(t, "the worker to log that it waits for the api process", func() (fmt.Stringer, bool) {
		return worker.Output, worker.loggedLine(versionPassWaiting.holding("waiting", "instance "+instances["api"]))
	})
	save(3)
	testwait.Span(t, 15*versionPassInterval, "No test state can show that the worker keeps waiting: a waiting pass "+
		"writes nothing a later action could read. A pass that wrote past the gate makes the delta at "+
		"its next call, one interval later, well inside this span.")
	if deltas := deltaVersions(t, database); !slices.Equal(deltas, []int{1}) {
		t.Errorf("while the api process reads no delta row the database holds deltas of versions %v, want 1 alone:\n%s", deltas, worker.Output.String())
	}
	if _, err := database.Pool.Exec(ctx, `insert into server_process_version_forms (instance, version_forms) values ($1, $2)`,
		instances["api"], processes.VersionForms); err != nil {
		t.Fatalf("give the api process its version form again: %v", err)
	}
	awaitDeltas("the worker to write the delta it held back", 1, 2)

	passLines := []lineWant{versionPassCall, versionPassWaiting, logLine("dispatch: version pass sweep finished")}
	for _, line := range passLines {
		worker.awaitLoggedLine(t, line)
	}

	for _, role := range []string{"api", "rooms"} {
		stopRepairBoot(t, servers[role])
		for _, line := range passLines {
			if servers[role].loggedLine(line) {
				t.Errorf("the %s process logged a call of the version pass (%s):\n%s", role, line, servers[role].Output.String())
			}
		}
	}
}

func TestOnlyAProcessThatWouldRunTheVersionPassLogsItsDeferral(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	database := storetest.Open(t)
	for role, want := range map[string]int{"api": 0, "worker": 1} {
		process := startTaggedRole(t, database, "version-pass-off-"+role, role, dispatchOptions{
			SigningKey: multiprocessSigningKey, Env: map[string]string{"DISPATCH_VERSION_PASS": "off"},
		})
		process.waitHealthy(t)
		started := strings.Split(roleLogFields(t, process, roleJobsLog)["jobs"], ", ")
		if slices.Contains(started, jobs[jobVersionPass].name) {
			t.Errorf("the %s process started the version pass with DISPATCH_VERSION_PASS=off; its jobs: %q", role, started)
		}
		stopRepairBoot(t, process)
		if lines := process.linesMatching(versionPassDeferral); len(lines) != want {
			t.Errorf("the %s process logged the deferral %d times, want %d:\n%s", role, len(lines), want, process.Output.String())
		}
	}
}
