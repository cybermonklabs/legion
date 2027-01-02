//go:build testhooks

package checks_test

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
)

func TestArchitectureSourceSingularReadForOlderClients(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewArchitectureSourceServer(t, apitest.TwoSourceFake())
	apitest.CreateTestProject(t, handler, "CORE")
	read := func(project string) *httptest.ResponseRecorder {
		return apitest.AgentRequest(t, handler, http.MethodGet, "/api/v1/projects/"+project+"/architecture-source", nil, "agent-token")
	}

	if none := read("CORE"); none.Code != http.StatusOK || strings.TrimSpace(none.Body.String()) != "null" {
		t.Fatalf("singular read without a source: status=%d body=%s, want 200 null", none.Code, none.Body.String())
	}
	if absent := read("NOPE"); absent.Code != http.StatusNotFound || apitest.DecodeBody[map[string]string](t, absent)["code"] != "NOT_FOUND" {
		t.Fatalf("singular read of a project that does not exist: status=%d body=%s, want 404 NOT_FOUND", absent.Code, absent.Body.String())
	}

	testserver.PutSource(t, handler, "CORE", "legion/arch", "main")
	testserver.PutSource(t, handler, "CORE", "acme/infra", "release")
	testserver.SyncSource(t, handler, "CORE", "legion/arch")
	first := read("CORE")
	if first.Code != http.StatusOK {
		t.Fatalf("singular read with two sources: status=%d body=%s", first.Code, first.Body.String())
	}
	if got, want := apitest.DecodeStrict[apitest.ArchitectureSourceResponse](t, first).String(), "CORE legion/arch@main enabled=true commit="+apitest.ShaArch+" error=- components=2"; got != want {
		t.Fatalf("singular read with two sources = %s, want the first added, %s", got, want)
	}
}

func TestArchitectureSourceSingularSyncForOlderClients(t *testing.T) {
	t.Parallel()
	sync := func(t *testing.T, handler http.Handler, project string) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.AgentRequest(t, handler, http.MethodPost, "/api/v1/projects/"+project+"/architecture-source/sync", nil, "agent-token")
	}
	handler, _ := testserver.NewArchitectureSourceServer(t, apitest.TwoSourceFake())
	apitest.CreateTestProject(t, handler, "CORE")
	for _, project := range []string{"CORE", "NOPE"} {
		if missing := sync(t, handler, project); missing.Code != http.StatusNotFound || apitest.DecodeBody[map[string]string](t, missing)["code"] != "SOURCE_NOT_FOUND" {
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
			"CORE legion/arch@main enabled=true commit=" + apitest.ShaArch + " error=- components=2"},
		{"model error on the second source", "acme/infra", false,
			`CORE acme/infra@main enabled=true commit=` + apitest.ShaInfra + ` error=broken.md: unknown parent "nowhere" components=1`},
		{"access failure on the first source", "legion/arch", true,
			"CORE legion/arch@main enabled=true commit=" + apitest.ShaArch + " error=the branch does not exist: main on legion/arch components=2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := apitest.TwoSourceFake()
			handler, _ := testserver.NewArchitectureSourceServer(t, fake)
			apitest.CreateTestProject(t, handler, "CORE")
			testserver.PutSource(t, handler, "CORE", "legion/arch", "main")
			testserver.PutSource(t, handler, "CORE", "acme/infra", "main")
			syncSources(t, handler, "CORE")

			if failing := fake.Repos[tc.failing]; failing != nil && tc.access {
				failing.BranchMissing = true
			} else if failing != nil {
				failing.Commit = shaBroken
				failing.Files = map[string]string{"broken.md": "---\ntitle: Broken\nparent: nowhere\n---\nBroken.\n"}
			}
			fake.HeadReads = nil
			synced := sync(t, handler, "CORE")
			if synced.Code != http.StatusOK {
				t.Fatalf("singular sync: status=%d body=%s", synced.Code, synced.Body.String())
			}
			if want := []string{"legion/arch@main", "acme/infra@main"}; !reflect.DeepEqual(fake.HeadReads, want) {
				t.Fatalf("head reads = %q, want both sources attempted: %q", fake.HeadReads, want)
			}
			if got := apitest.DecodeStrict[testserver.ArchitectureSourceWrite](t, synced).String(); got != tc.want {
				t.Fatalf("singular sync = %s, want %s", got, tc.want)
			}
		})
	}
}
