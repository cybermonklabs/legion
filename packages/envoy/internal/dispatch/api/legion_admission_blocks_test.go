package api

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/legion"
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
	// A project whose setting was removed can still have observations, but it is not listed.
	seedExec(t, rig.database, "remove the obsolete Legion setting", `delete from legion_settings where project = 'UNSET'`)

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

	// Once a project is private, the read lists the projects its caller sees (sightFiltered,
	// viewerSeesProject): the private project's owner still reads all three, and a full member not
	// on its list reads the other two, never the private one, as a project no setting names.
	rig.makePrivate(t)
	const outsider = "admission-outsider@example.com"
	seedMember(t, rig.database, rig.deps, outsider, "full", "")
	for _, reader := range []struct {
		login string
		read  func() *httptest.ResponseRecorder
		want  []string
	}{
		{brokerTestPerson, func() *httptest.ResponseRecorder { return rig.asPerson(t, http.MethodGet, path, nil) },
			[]string{brokerTestProject, "EMPTY", privateTestProject}},
		{outsider, func() *httptest.ResponseRecorder {
			return dispatchRequest(t, rig.handler, http.MethodGet, path, nil, outsider)
		},
			[]string{brokerTestProject, "EMPTY"}},
	} {
		response := reader.read()
		if response.Code != http.StatusOK {
			t.Fatalf("list admission blocks as %s once %s is private: %d %s", reader.login, privateTestProject, response.Code, response.Body.String())
		}
		var listed []string
		for _, entry := range decodeStrict[legionAdmissionBlocksResponse](t, response).Projects {
			listed = append(listed, entry.Project)
		}
		if !slices.Equal(listed, reader.want) {
			t.Errorf("admission blocks as %s once %s is private list %v, want %v", reader.login, privateTestProject, listed, reader.want)
		}
	}
}
