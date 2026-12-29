package api

import (
	"bytes"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion"
)

func TestLegionAdmissionBlocksRouteReadsConfiguredProjects(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	seedLegionProjects(t, rig.handler, "EMPTY", "UNSET")
	nameLegionDaemon(t, rig.handler, "EMPTY", "https://no-read.internal.example")
	const rank = `{"cap":4,"rank":{"setting":"priority_first","order":["ACME-12"],"readAt":"2026-12-01T14:00:00Z","unread":null}}`
	for _, test := range []struct{ project, block string }{
		{brokerTestProject, rank}, {privateTestProject, `{"cap":6}`}, {"UNSET", rank},
	} {
		daemon := newFakeLegionDaemon(t, rig.handler, test.project)
		body := legionStateOf(test.project, "")
		daemon.read(t, rig.database, strings.TrimSuffix(body, "}")+fmt.Sprintf(`,"admission":%s}`, test.block))
	}
	seedExec(t, rig.database, "remove the obsolete Legion setting", `delete from legion_settings where project = 'UNSET'`)
	rig.makePrivate(t)

	const path = "/api/v2/legion/admission-blocks"
	response := rig.asPerson(t, http.MethodGet, path, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("list admission blocks: %d %s", response.Code, response.Body.String())
	}
	answer := decodeStrict[legionAdmissionBlocksResponse](t, response)
	want := []string{brokerTestProject, "EMPTY", privateTestProject}
	if len(answer.Projects) != len(want) {
		t.Fatalf("admission projects: %s", response.Body.String())
	}
	for index, entry := range answer.Projects {
		if entry.Project != want[index] {
			t.Fatalf("project %d = %s, want %s", index, entry.Project, want[index])
		}
		if entry.Project == "EMPTY" {
			if entry.Admission != nil || entry.ObservedAt != nil || !bytes.Contains(response.Body.Bytes(), []byte(`"admission":null,"observed_at":null`)) {
				t.Fatalf("no admission observation: %s", response.Body.String())
			}
			continue
		}
		var observedAt time.Time
		if err := rig.database.Pool.QueryRow(t.Context(), `select observed_at from legion_current where project = $1 and issue_key = $2 and field = $3`, entry.Project, legion.AdmissionKey, legion.FieldAdmission).Scan(&observedAt); err != nil {
			t.Fatal(err)
		}
		if entry.Admission == nil || entry.ObservedAt == nil || !entry.ObservedAt.Equal(observedAt) {
			t.Fatalf("missing observation of %s: %s", entry.Project, response.Body.String())
		}
		if entry.Project == privateTestProject {
			if entry.Admission.Rank != nil || entry.Admission.Cap == nil || *entry.Admission.Cap != 6 {
				t.Fatalf("old daemon admission shape: %s", response.Body.String())
			}
			continue
		}
		got := entry.Admission.Rank
		if got == nil || got.Setting != "priority_first" || len(got.Order) != 1 || got.Order[0] != "ACME-12" || got.ReadAt == nil || got.Unread != nil {
			t.Fatalf("rank from newest block: %s", response.Body.String())
		}
	}
	assertRankRouteRefusal(t, rig.send(t, scopedToken, http.MethodGet, path, nil), http.StatusForbidden, "PROJECT_SCOPE")
	assertRankRouteRefusal(t, rig.serve(brokerRequest(t, http.MethodGet, path, nil, "", "")), http.StatusUnauthorized, "NO_IDENTITY")
}

// TestLegionAdmissionBlocksFilterProjectsAndIssueReferences gives two projects' daemons the same admission, with a P0 issue of each
// in a slot and one that is not P0. The owner of both gets both as they are stored. A reader outside one gets the other's alone,
// without the hidden issue, with one P0 holder among two, and without the time at which it was stored.
func TestLegionAdmissionBlocksFilterProjectsAndIssueReferences(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	seedSnapshotReader(t, rig.database)
	visible := rig.issue(t, brokerTestProject, "Visible admission issue", map[string]any{"priority": 0})
	hidden := rig.issue(t, privateTestProject, "Hidden admission issue", map[string]any{"priority": 0})
	unhurried := rig.issue(t, brokerTestProject, "Visible admission issue that is not P0", nil)
	at := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	for _, project := range []string{brokerTestProject, privateTestProject} {
		requireTaken(t, "name the admission daemon", rig.asPerson(t, http.MethodPut,
			"/api/v1/projects/"+project+"/legion/daemon",
			map[string]any{"state_url": "http://legion-" + strings.ToLower(project) + ".internal:13370"}), http.StatusOK)
		seedLegionObservation(t, rig.database, project, legion.AdmissionKey, legion.FieldAdmission,
			fmt.Sprintf(`{"cap":2,"p0Holders":2,"active":[%[1]q,%[2]q,%[3]q],"waiting":[%[1]q,%[2]q],"rank":{"order":[%[1]q,%[2]q]}}`, hidden, visible, unhurried), at)
	}
	rig.makePrivate(t)
	const path = "/api/v2/legion/admission-blocks"
	inside := rig.asPerson(t, http.MethodGet, path, nil)
	requireTaken(t, "owner reads both admission blocks", inside, http.StatusOK)
	if !strings.Contains(inside.Body.String(), hidden) {
		t.Fatalf("owner admission control lacks %s: %s", hidden, inside.Body)
	}
	whole := decodeBody[legionAdmissionBlocksResponse](t, inside).Projects
	if len(whole) != 2 {
		t.Fatalf("the owner of both projects gets %d admission blocks, want 2: %s", len(whole), inside.Body)
	}
	for _, block := range whole {
		if block.Admission == nil || block.Admission.P0Holders == nil || *block.Admission.P0Holders != 2 || block.ObservedAt == nil || !block.ObservedAt.Equal(at) {
			t.Errorf("the owner's block of %s has not the stored P0 count and time: %s", block.Project, inside.Body)
		}
	}
	outside := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, snapshotReader)
	requireTaken(t, "read visible admission blocks", outside, http.StatusOK)
	if !strings.Contains(outside.Body.String(), visible) || strings.Contains(outside.Body.String(), hidden) ||
		strings.Contains(outside.Body.String(), `"project":"`+privateTestProject+`"`) {
		t.Errorf("admission blocks expose a hidden project or lose visible work: %s", outside.Body)
	}
	held := decodeBody[legionAdmissionBlocksResponse](t, outside).Projects
	if len(held) != 1 || held[0].Admission == nil || held[0].Admission.P0Holders == nil || *held[0].Admission.P0Holders != 1 || held[0].ObservedAt != nil {
		t.Errorf("want one admission block with one P0 holder and no time: %s", outside.Body)
	}
}
