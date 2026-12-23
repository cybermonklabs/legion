package api

// The singular architecture-source routes kept for dispatch clients older than the per-repository
// sources: their contract. The GitHub fake and the source helpers are shared
// with architecture_source_test.go.

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

// A dispatch client older than this release reads the singular route on every issue create and
// takes null as "no model": it is kept with that contract, answering the project's first source,
// so a client and server that ship separately do not turn every create into "Could not check".
func TestArchitectureSourceSingularReadForOlderClients(t *testing.T) {
	t.Parallel()
	handler, _ := newArchitectureSourceServer(t, twoSourceFake())
	createTestProject(t, handler, "CORE")
	read := func(project string) *httptest.ResponseRecorder {
		return agentRequest(t, handler, http.MethodGet, "/api/v1/projects/"+project+"/architecture-source", nil, "agent-token")
	}

	if none := read("CORE"); none.Code != http.StatusOK || strings.TrimSpace(none.Body.String()) != "null" {
		t.Fatalf("singular read without a source: status=%d body=%s, want 200 null", none.Code, none.Body.String())
	}
	if absent := read("NOPE"); absent.Code != http.StatusNotFound || decodeBody[map[string]string](t, absent)["code"] != "NOT_FOUND" {
		t.Fatalf("singular read of a project that does not exist: status=%d body=%s, want 404 NOT_FOUND", absent.Code, absent.Body.String())
	}

	putSource(t, handler, "CORE", "legion/arch", "main")
	putSource(t, handler, "CORE", "acme/infra", "release")
	first := read("CORE")
	if first.Code != http.StatusOK {
		t.Fatalf("singular read with two sources: status=%d body=%s", first.Code, first.Body.String())
	}
	if got, want := decodeStrict[architectureSourceResponse](t, first).String(), "CORE legion/arch@main enabled=true commit=- error=- components=0"; got != want {
		t.Fatalf("singular read with two sources = %s, want the first added, %s", got, want)
	}
}

// `dispatch architecture-sync` from a client older than this release posts the singular sync and
// prints the one row it answers. It is kept: every source is attempted, and the row answered is
// the first that failed, or the first when none did, so a failure on any source reaches that
// client. An access failure is recorded on its row rather than refused with a 409.
func TestArchitectureSourceSingularSyncForOlderClients(t *testing.T) {
	t.Parallel()
	sync := func(t *testing.T, handler http.Handler, project string) *httptest.ResponseRecorder {
		t.Helper()
		return agentRequest(t, handler, http.MethodPost, "/api/v1/projects/"+project+"/architecture-source/sync", nil, "agent-token")
	}
	handler, _ := newArchitectureSourceServer(t, twoSourceFake())
	createTestProject(t, handler, "CORE")
	for _, project := range []string{"CORE", "NOPE"} {
		if missing := sync(t, handler, project); missing.Code != http.StatusNotFound || decodeBody[map[string]string](t, missing)["code"] != "SOURCE_NOT_FOUND" {
			t.Fatalf("singular sync of %s without a source: status=%d body=%s, want 404 SOURCE_NOT_FOUND", project, missing.Code, missing.Body.String())
		}
	}

	for _, tc := range []struct {
		name    string
		failing string
		access  bool
		want    string
	}{
		{"both sources healthy", "", false,
			"CORE legion/arch@main enabled=true commit=" + shaArch + " error=- components=2"},
		{"model error on the second source", "acme/infra", false,
			`CORE acme/infra@main enabled=true commit=` + shaInfra + ` error=broken.md: unknown parent "nowhere" components=1`},
		{"access failure on the first source", "legion/arch", true,
			"CORE legion/arch@main enabled=true commit=" + shaArch + " error=the branch does not exist: main on legion/arch components=2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := twoSourceFake()
			handler, _ := newArchitectureSourceServer(t, fake)
			createTestProject(t, handler, "CORE")
			putSource(t, handler, "CORE", "legion/arch", "main")
			putSource(t, handler, "CORE", "acme/infra", "main")
			syncSources(t, handler, "CORE")

			if failing := fake.repos[tc.failing]; failing != nil && tc.access {
				failing.branchMissing = true
			} else if failing != nil {
				failing.commit = shaBroken
				failing.files = map[string]string{"broken.md": "---\ntitle: Broken\nparent: nowhere\n---\nBroken.\n"}
			}
			fake.headReads = nil
			synced := sync(t, handler, "CORE")
			if synced.Code != http.StatusOK {
				t.Fatalf("singular sync: status=%d body=%s", synced.Code, synced.Body.String())
			}
			if want := []string{"legion/arch@main", "acme/infra@main"}; !reflect.DeepEqual(fake.headReads, want) {
				t.Fatalf("head reads = %q, want both sources attempted: %q", fake.headReads, want)
			}
			if got := decodeStrict[architectureSourceWrite](t, synced).String(); got != tc.want {
				t.Fatalf("singular sync = %s, want %s", got, tc.want)
			}
		})
	}
}
