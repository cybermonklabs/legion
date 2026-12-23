package main

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestStatePlainNamesTheRolesBehindTheirEntryAndTheRootsTheStateNamesAnArmFor(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process; it changes the whole process's working directory.
	now := time.Now().UTC()
	at := func(d time.Duration) string { return now.Add(d).Format(time.RFC3339Nano) }
	daemon := `"daemon":{"project":"LEGION","schemaVersion":6,"boots":1,"firstBootAt":"2026-09-23T00:00:00Z","startedAt":"2026-09-23T00:00:00Z"},` +
		`"admission":{"cap":2,"active":[],"waiting":[]},"pendingStatusWrites":[],"strandedClaims":[]`
	workers := `"LEGION-208":{"key":"LEGION-208","generation":1,"phase":"implementing","status":"in_progress","workers":{},"phaseEntry":3,"givenEntry":2,"phaseEntryRole":"implementer"},` +
		`"LEGION-209":{"key":"LEGION-209","generation":1,"phase":"testing","status":"testing","workers":{},"phaseEntry":2,"givenEntry":2,"phaseEntryRole":"tester"},` +
		`"LEGION-210":{"key":"LEGION-210","generation":2,"phase":"reviewing","status":"needs_review","workers":{},"phaseEntry":5,"givenEntry":4,"phaseEntryRole":"reviewer"},` +
		`"LEGION-211":{"key":"LEGION-211","generation":1,"phase":"held","status":"in_progress","workers":{}},` +
		`"LEGION-212":{"key":"LEGION-212","generation":1,"phase":"step","stepRole":"checker","status":"in_progress","workers":{},"phaseEntry":3,"givenEntry":1,"phaseEntryRole":"checker"},` +
		`"LEGION-213":{"key":"LEGION-213","generation":1,"phase":"held","heldFrom":"step","stepRole":"checker","status":"in_progress","workers":{}}`
	acceptance := `"LEGION-214":{"key":"LEGION-214","generation":1,"phase":"accepting","status":"in_progress","workers":{},"phaseEntry":4,"givenEntry":3,` +
		`"tasks":[{"id":"a","state":"running","needs":[],"phase":"accepting","role":"acceptance","phaseEntry":4,"givenEntry":3,"phaseEntryRole":"acceptance","counts":{"pass":0,"rounds":0}}]}`
	tasks := `"LEGION-600":{"key":"LEGION-600","generation":1,"phase":"implementing","status":"in_progress","workers":{},"phaseEntry":3,"givenEntry":2,"tasks":[` +
		`{"id":"a","state":"running","needs":[],"phase":"implementing","role":"implementer","phaseEntry":3,"givenEntry":2,"phaseEntryRole":"implementer","counts":{"pass":0,"rounds":0}},` +
		`{"id":"b","state":"running","needs":[],"phase":"reviewing","role":"reviewer","phaseEntry":5,"givenEntry":5,"phaseEntryRole":"reviewer","counts":{"pass":0,"rounds":0}},` +
		`{"id":"c","state":"running","needs":[],"phase":"implementing","role":"implementer","phaseEntry":4,"givenEntry":1,"phaseEntryRole":"implementer","counts":{"pass":0,"rounds":0}},` +
		`{"id":"d","state":"held","needs":[],"phase":"implementing","role":"implementer","holdReason":"escalated","counts":{"pass":0,"rounds":0}}]}`
	unnamed := fmt.Sprintf(`"LEGION-300":{"key":"LEGION-300","generation":1,"phase":"admitted","status":"in_progress","tree":"LEGION-300",`+
		`"workers":{},"architect":{"session":"ses_architect_300","state":"working","pluginContract":81},`+
		`"phaseEntry":2,"givenEntry":1,"phaseEntryRole":"architect","slot":{"index":0,"admittedAt":%q},`+
		`"designGate":{"artifactId":"d-300","currentVersion":1,"approvedVersion":null}},`+
		`"LEGION-301":{"key":"LEGION-301","generation":1,"phase":"admitted","status":"in_progress","tree":"LEGION-301",`+
		`"workers":{},"architect":{"session":"ses_architect_301","state":"ready","pluginContract":81},`+
		`"phaseEntry":1,"givenEntry":1,"phaseEntryRole":"architect","entryQueuedAt":%q,"slot":{"index":1,"admittedAt":%q},`+
		`"designGate":{"artifactId":"d-301","currentVersion":1,"approvedVersion":null}},`+
		`"LEGION-302":{"key":"LEGION-302","generation":1,"phase":"admitted","status":"in_progress","tree":"LEGION-302",`+
		`"workers":{},"architect":{"session":"ses_architect_302","state":"failed","pluginContract":81},`+
		`"phaseEntry":2,"givenEntry":1,"phaseEntryRole":"architect","slot":{"index":2,"admittedAt":%q},`+
		`"designGate":{"artifactId":"d-302","currentVersion":1,"approvedVersion":null}},`+
		`"LEGION-303":{"key":"LEGION-303","generation":1,"phase":"admitted","status":"in_progress","tree":"LEGION-303",`+
		`"workers":{},"architect":{"session":"ses_architect_303","state":"working","pluginContract":81},`+
		`"phaseEntry":1,"givenEntry":1,"phaseEntryRole":"architect","entryQueuedAt":%q,"entryConfirmedAt":%q,"slot":{"index":3,"admittedAt":%q}}`,
		at(-time.Minute), at(-20*time.Minute), at(-25*time.Minute), at(-30*time.Minute),
		at(-115*time.Minute), at(-114*time.Minute), at(-2*time.Hour))
	named := `"LEGION-400":{"key":"LEGION-400","generation":1,"phase":"admitted","status":"in_progress","tree":"LEGION-400",` +
		`"workers":{},"phaseEntry":1,"givenEntry":1,"phaseEntryRole":"architect","architectStalls":["took-nothing"]},` +
		`"LEGION-401":{"key":"LEGION-401","generation":1,"phase":"admitted","status":"in_progress","tree":"LEGION-401",` +
		`"workers":{},"phaseEntry":2,"givenEntry":1,"phaseEntryRole":"architect","architectStalls":["claim-unreachable"]},` +
		`"LEGION-402":{"key":"LEGION-402","generation":1,"phase":"admitted","status":"in_progress","tree":"LEGION-402",` +
		`"workers":{},"phaseEntry":1,"givenEntry":1,"phaseEntryRole":"architect","architectStalls":["slow-before-gate"]},` +
		`"LEGION-403":{"key":"LEGION-403","generation":1,"phase":"admitted","status":"in_progress","tree":"LEGION-403",` +
		`"workers":{},"phaseEntry":1,"givenEntry":1,"phaseEntryRole":"architect","architectStalls":["took-nothing","claim-unreachable"]},` +
		`"LEGION-404":{"key":"LEGION-404","generation":1,"phase":"implementing","status":"in_progress","tree":"LEGION-404",` +
		`"workers":{},"phaseEntry":3,"givenEntry":2,"phaseEntryRole":"implementer","architectStalls":["claim-unreachable"]},` +
		`"LEGION-405":{"key":"LEGION-405","generation":1,"phase":"accepting","status":"in_progress","tree":"LEGION-405",` +
		`"workers":{},"architectStalls":["claim-unreachable"],"tasks":[` +
		`{"id":"a","state":"running","needs":[],"phase":"accepting","role":"architect","phaseEntry":2,"givenEntry":1,"phaseEntryRole":"architect","counts":{"pass":0,"rounds":0}}]}`
	rootAndChild := `"LEGION-500":{"key":"LEGION-500","generation":1,"phase":"planning","status":"in_progress","tree":"LEGION-500",` +
		`"workers":{},"phaseEntry":3,"givenEntry":2,"phaseEntryRole":"planner"},` +
		`"LEGION-501":{"key":"LEGION-501","generation":1,"phase":"implementing","status":"in_progress","tree":"LEGION-500",` +
		`"workers":{},"phaseEntry":4,"givenEntry":3,"phaseEntryRole":"implementer"}`
	for _, tc := range []struct {
		name, issues, want string
	}{
		{
			name:   "three roles behind their entry, one the role of a running step, by issue key",
			issues: `{"issues":{` + workers + `}}`,
			want: "roles not given their phase entry, and roots a wake names: 3 — LEGION-208 implementer: entry 3, given 2; " +
				"LEGION-210 reviewer: entry 5, given 4; LEGION-212 checker: entry 3, given 1\n",
		},
		{
			name:   "an acceptance worker behind its entry, read from the role its task serves and not from the phase",
			issues: `{"issues":{` + acceptance + `}}`,
			want:   "roles not given their phase entry, and roots a wake names: 1 — LEGION-214 task a acceptance: entry 4, given 3\n",
		},
		{
			name:   "each task of an issue behind its entry, named by its task, and the issue's own numbers named for nothing",
			issues: `{"issues":{` + tasks + `}}`,
			want: "roles not given their phase entry, and roots a wake names: 2 — LEGION-600 task a implementer: entry 3, given 2; " +
				"LEGION-600 task c implementer: entry 4, given 1\n",
		},
		{
			name:   "a root whose entries merely differ, and roots whose fields look stalled while the state names no arm",
			issues: `{"issues":{` + unnamed + `}}`,
			want:   "roles not given their phase entry, and roots a wake names: none\n",
		},
		{
			name:   "each root the state names an arm for, with the words of each arm",
			issues: `{"issues":{` + named + `}}`,
			want: "roles not given their phase entry, and roots a wake names: 6 — " +
				"LEGION-400 architect: entry 1, given 1, the architect took nothing; " +
				"LEGION-401 architect: entry 2, given 1, the architect's claim cannot be reached; " +
				"LEGION-402 architect: entry 1, given 1, the root is slow before its gate; " +
				"LEGION-403 architect: entry 1, given 1, the architect took nothing, the architect's claim cannot be reached; " +
				"LEGION-404 architect: the architect's claim cannot be reached; " +
				"LEGION-405 architect: entry 2, given 1, the architect's claim cannot be reached\n",
		},
		{
			name:   "a root in a phase worker's phase whose numbers differ, beside a child of its tree whose numbers differ",
			issues: `{"issues":{` + rootAndChild + `}}`,
			want:   "roles not given their phase entry, and roots a wake names: 1 — LEGION-501 implementer: entry 4, given 3\n",
		},
		{
			name:   "none",
			issues: `{"issues":{` + `"LEGION-209":{"key":"LEGION-209","generation":1,"phase":"testing","status":"testing","workers":{},"phaseEntry":2,"givenEntry":2,"phaseEntryRole":"tester"}` + `}}`,
			want:   "roles not given their phase entry, and roots a wake names: none\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			served := "{" + daemon + "," + strings.TrimSuffix(strings.TrimPrefix(tc.issues, "{"), "}") + "}"
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(served))
			}))
			defer server.Close()
			t.Chdir(t.TempDir())

			t.Setenv("LEGION_DAEMON_URL", server.URL)

			var out, errb bytes.Buffer
			if code := run(context.Background(), []string{"legion", "state"}, &out, &errb); code != 0 {
				t.Fatalf("legion state = %d, stderr %q", code, errb.String())
			}
			if !strings.Contains(out.String(), tc.want) {
				t.Fatalf("legion state printed %q, want the line %q", out.String(), tc.want)
			}
		})
	}
}
