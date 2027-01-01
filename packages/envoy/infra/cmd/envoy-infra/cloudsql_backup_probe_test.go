package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestCloudSQLBackupProbeCommand(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), []string{
		"cloudsql-backup-probe", "--project", "fixture-sql", "--instance", "-", "--backup-start-time", "03:00",
	}, &stdout, &stderr, nil, nil, nil, nil)
	require.Equal(t, 2, code)
	var result map[string]string
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &result), "invalid probe input must emit a structured result")
	require.Equal(t, map[string]string{
		"message": "broker Cloud SQL backup probe", "result": "unknown", "stage": "configuration",
	}, result)
	require.Empty(t, stderr.String())
}

func TestCloudSQLBackupProbeReadsTheCompleteInventory(t *testing.T) {
	const first = `{"kind":"sql#backupRunsList","nextPageToken":"opaque+/="}`
	const empty = `{"kind":"sql#backupRunsList"}`
	const success = `{"kind":"sql#backupRunsList","items":[{"kind":"sql#backupRun","id":"41","instance":"fixture-db","type":"AUTOMATED","status":"SUCCESSFUL","endTime":"2030-02-02T07:15:00Z"}]}`
	const foreign = `{"kind":"sql#backupRunsList","items":[{"kind":"sql#backupRun","id":"41","instance":"fixture-db-sibling","type":"AUTOMATED","status":"SUCCESSFUL","endTime":"2030-02-02T07:15:00Z"}]}`
	const ineligible = `{"kind":"sql#backupRunsList","items":[
		{"kind":"sql#backupRun","id":"31","instance":"fixture-db","type":"ON_DEMAND","status":"SUCCESSFUL","endTime":"2030-02-02T07:15:00Z"},
		{"kind":"sql#backupRun","id":"32","instance":"fixture-db","type":"AUTOMATED","status":"FAILED","endTime":"2030-02-02T04:00:00Z"},
		{"kind":"sql#backupRun","id":"33","instance":"fixture-db","type":"AUTOMATED","status":"SUCCESSFUL","endTime":"2030-02-01T08:00:00Z"}
	]}`
	const invalidEnd = `{"kind":"sql#backupRunsList","items":[{"kind":"sql#backupRun","id":"41","instance":"fixture-db","type":"AUTOMATED","status":"SUCCESSFUL","endTime":"yesterday"}]}`
	const successBeforeRefusal = `{"kind":"sql#backupRunsList","nextPageToken":"opaque+/=","items":[{"kind":"sql#backupRun","id":"41","instance":"fixture-db","type":"AUTOMATED","status":"SUCCESSFUL","endTime":"2030-02-02T07:15:00Z"}]}`
	type response struct {
		status int
		body   string
	}
	for _, tc := range []struct {
		name, date, schedule string
		pages                []response
		want, stage          string
	}{
		{name: "empty first page has a successful second page", pages: []response{{200, first}, {200, success}}, want: "ok"},
		{name: "complete empty answers across two pages", pages: []response{{200, first}, {200, empty}}, want: "missing"},
		{name: "successful empty response omits items", pages: []response{{200, empty}}, want: "missing"},
		{name: "successful empty response has an array", pages: []response{{200, `{"kind":"sql#backupRunsList","items":[]}`}}, want: "missing"},
		{name: "invalid empty envelope", pages: []response{{200, `{}`}}, want: "unknown", stage: "response"},
		{name: "invalid items container", pages: []response{{200, `{"kind":"sql#backupRunsList","items":null}`}}, want: "unknown", stage: "response"},
		{name: "invalid continuation marker", pages: []response{{200, `{"kind":"sql#backupRunsList","nextPageToken":null}`}}, want: "unknown", stage: "response"},
		{name: "successful sibling is outside scope", pages: []response{{200, foreign}}, want: "unknown", stage: "response"},
		{name: "successful run has invalid end time", pages: []response{{200, invalidEnd}}, want: "unknown", stage: "response"},
		{name: "failed second page leaves result unknown", pages: []response{{200, first}, {403, `{"error":{"message":"private-fixture-response"}}`}}, want: "unknown", stage: "list"},
		{name: "failed second page invalidates earlier success", pages: []response{{200, successBeforeRefusal}, {500, `{}`}}, want: "unknown", stage: "list"},
		{name: "partial HTTP success is refused", pages: []response{{206, empty}}, want: "unknown", stage: "list"},
		{name: "continuation cycle leaves result unknown", pages: []response{{200, first}, {200, first}}, want: "unknown", stage: "pagination"},
		{name: "manual failed and 24 hour old backups do not count", pages: []response{{200, ineligible}}, want: "missing"},
		{name: "gate stays shut across midnight", date: "2030-02-02T00:29:59Z", schedule: "19:30", pages: []response{{200, empty}}, want: "not_due"},
		{name: "gate opens exactly five hours after start", date: "2030-02-02T00:30:00Z", schedule: "19:30", pages: []response{{200, empty}}, want: "missing"},
		{name: "gate shuts at the next window start", date: "2030-02-02T19:30:00Z", schedule: "19:30", pages: []response{{200, empty}}, want: "not_due"},
		{name: "API refusal is still unknown while the gate is shut", date: "2030-02-02T00:29:59Z", schedule: "19:30", pages: []response{{403, `{}`}}, want: "unknown", stage: "list"},
		{name: "credential refusal", want: "unknown", stage: "credentials"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var (
				stdout, stderr bytes.Buffer
				pages          atomic.Int32
			)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				const metadataPath = "/computeMetadata/v1/instance/service-accounts/default/token"
				switch {
				case r.Method == http.MethodGet && r.URL.Path == metadataPath && r.Header.Get("Metadata-Flavor") == "Google":
					if tc.pages == nil {
						http.Error(w, "private-fixture-response", http.StatusForbidden)
						return
					}
					w.Header().Set("Metadata-Flavor", "Google")
					_, _ = io.WriteString(w, `{"access_token":"fixture-token","token_type":"Bearer","expires_in":300}`)
				case r.Method == http.MethodGet && r.URL.Path == "/v1/projects/fixture-sql/instances/fixture-db/backupRuns" && r.Header.Get("Authorization") == "Bearer fixture-token":
					i := int(pages.Add(1)) - 1
					token := r.URL.Query().Get("pageToken")
					if i >= len(tc.pages) || (i == 0 && token != "") || (i > 0 && token != "opaque+/=") {
						http.Error(w, "unexpected page request", http.StatusBadRequest)
						return
					}
					w.WriteHeader(tc.pages[i].status)
					_, _ = io.WriteString(w, tc.pages[i].body)
				default:
					http.Error(w, "unexpected probe request", http.StatusBadRequest)
				}
			}))
			t.Cleanup(server.Close)

			date, schedule := tc.date, tc.schedule
			if date == "" {
				date, schedule = "2030-02-02T08:00:00Z", "03:00"
			}
			now, err := time.Parse(time.RFC3339, date)
			require.NoError(t, err)
			probe := newCloudSQLBackupProbe()
			probe.metadataURL = server.URL + "/computeMetadata/v1/instance/service-accounts/default/token"
			probe.endpoint = server.URL
			probe.now = func() time.Time { return now }
			code := probe.run(t.Context(), []string{
				"--project", "fixture-sql", "--instance", "fixture-db", "--backup-start-time", schedule,
			}, &stdout, &stderr)
			if tc.want == "unknown" {
				require.Equal(t, 1, code)
			} else {
				require.Zero(t, code)
			}
			want := map[string]string{"message": "broker Cloud SQL backup probe", "result": tc.want}
			if tc.stage != "" {
				want["stage"] = tc.stage
			}
			var result map[string]string
			require.NoError(t, json.Unmarshal(stdout.Bytes(), &result))
			require.Equal(t, want, result)
			require.Empty(t, stderr.String())
			require.EqualValues(t, len(tc.pages), pages.Load())
		})
	}
}
