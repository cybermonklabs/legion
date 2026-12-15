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

// An operator reading plain `legion state` is told which roles have not been given the work their
// phase entry names, each by issue and role with the two numbers (api.Issue.PhaseEntry and
// GivenEntry), on one line however many there are; with none the line says so. The daemon sends
// such a role that entry's work on every admission pass and on a sweep of its own each minute, so
// the line is what an operator reads to see a difference the passes are not closing.
//
// A root is held to another rule, because every root reads as behind for the moments between a
// transition and its delivery, whatever role works the phase it stands in: the line names a root
// only where the state names an arm of the daemon's architect-stalled reading for it
// (api.Issue.ArchitectStalls), and prints each arm's words (record.ArchitectStallArm.Words), the
// words the daemon's wake begins with. The daemon reads the arms by the predicates its own wake
// uses, so the line reads none of its own: a root whose fields would have read as an arm to a
// reader of the times, the claim and the gate is named by nothing while the state names no arm.
//
// The numbers are the architect's where the root stands in a phase its architect works, and past
// it they are that phase's worker's, so the architect of such a root is named with its arm and no
// numbers, and its worker is not named for the numbers at all. An issue that is not its tree's
// root is named for its numbers where they differ, as every role a phase worker works is.
//
// The role is the one the state serves the two numbers with, which the daemon reads from the step
// whose run raised the entry: the architect at admitted, at step the role of the running step, and
// at accepting the role of the acceptance step, which need not be the architect's. An issue with
// no plan rows carries its numbers and their role on the issue (api.Issue.PhaseEntryRole); an
// issue whose plan serves its tasks carries them on each task with a running step
// (api.TaskView.PhaseEntry, GivenEntry and PhaseEntryRole), and the line names each such task
// behind its entry by its id, since several tasks of one issue stand at several steps. Such an
// issue's own two numbers, the first task's, which a caller before that contract reads, name no
// role and are named for nothing. An issue whose phase no role works carries neither number nor
// role, so the line never names one, and neither does an issue held from step, which names its
// step's role and carries no number.
func TestStatePlainNamesTheRolesBehindTheirEntryAndTheRootsTheStateNamesAnArmFor(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process; it changes the whole process's working directory.
	now := time.Now().UTC()
	at := func(d time.Duration) string { return now.Add(d).Format(time.RFC3339Nano) }
	daemon := `"daemon":{"project":"LEGION","schemaVersion":6,"boots":1,"firstBootAt":"2026-09-23T00:00:00Z","startedAt":"2026-09-23T00:00:00Z"},` +
		`"admission":{"cap":2,"active":[],"waiting":[]},"pendingStatusWrites":[],"strandedClaims":[]`
	// LEGION-208's implementer, LEGION-210's reviewer and LEGION-212's checker, the role of its
	// running step, are behind the entry their rows name, LEGION-209's tester holds the work its
	// row names, and LEGION-211 and LEGION-213, held from step, are held, a phase that names no
	// role and carries neither number.
	workers := `"LEGION-208":{"key":"LEGION-208","generation":1,"phase":"implementing","status":"in_progress","workers":{},"phaseEntry":3,"givenEntry":2,"phaseEntryRole":"implementer"},` +
		`"LEGION-209":{"key":"LEGION-209","generation":1,"phase":"testing","status":"testing","workers":{},"phaseEntry":2,"givenEntry":2,"phaseEntryRole":"tester"},` +
		`"LEGION-210":{"key":"LEGION-210","generation":2,"phase":"reviewing","status":"needs_review","workers":{},"phaseEntry":5,"givenEntry":4,"phaseEntryRole":"reviewer"},` +
		`"LEGION-211":{"key":"LEGION-211","generation":1,"phase":"held","status":"in_progress","workers":{}},` +
		`"LEGION-212":{"key":"LEGION-212","generation":1,"phase":"step","stepRole":"checker","status":"in_progress","workers":{},"phaseEntry":3,"givenEntry":1,"phaseEntryRole":"checker"},` +
		`"LEGION-213":{"key":"LEGION-213","generation":1,"phase":"held","heldFrom":"step","stepRole":"checker","status":"in_progress","workers":{}}`
	// The acceptance issue stands in accepting on a plan whose acceptance step is no owner's, so its task's
	// numbers are its acceptance worker's, which the line names; a reader of the phase alone would
	// read the architect there and name nothing.
	acceptance := `"LEGION-214":{"key":"LEGION-214","generation":1,"phase":"accepting","status":"in_progress","workers":{},"phaseEntry":4,"givenEntry":3,` +
		`"tasks":[{"id":"a","state":"running","needs":[],"phase":"accepting","role":"acceptance","phaseEntry":4,"givenEntry":3,"phaseEntryRole":"acceptance","counts":{"pass":0,"rounds":0}}]}`
	// One issue's plan runs four tasks at once: a's implementer and c's are behind the entries
	// their runs raised, b's reviewer holds its work, and d is held, with no numbers. The issue's
	// own two numbers are a's, with no role: the line names a and c, each by its task, and never
	// the issue alone.
	tasks := `"LEGION-600":{"key":"LEGION-600","generation":1,"phase":"implementing","status":"in_progress","workers":{},"phaseEntry":3,"givenEntry":2,"tasks":[` +
		`{"id":"a","state":"running","needs":[],"phase":"implementing","role":"implementer","phaseEntry":3,"givenEntry":2,"phaseEntryRole":"implementer","counts":{"pass":0,"rounds":0}},` +
		`{"id":"b","state":"running","needs":[],"phase":"reviewing","role":"reviewer","phaseEntry":5,"givenEntry":5,"phaseEntryRole":"reviewer","counts":{"pass":0,"rounds":0}},` +
		`{"id":"c","state":"running","needs":[],"phase":"implementing","role":"implementer","phaseEntry":4,"givenEntry":1,"phaseEntryRole":"implementer","counts":{"pass":0,"rounds":0}},` +
		`{"id":"d","state":"held","needs":[],"phase":"implementing","role":"implementer","holdReason":"escalated","counts":{"pass":0,"rounds":0}}]}`
	// A root whose transition raised an entry the daemon has still to deliver, which reads as
	// behind and is no failure. Beside it three roots whose fields alone look like each arm — a
	// task queued twenty minutes ago that no turn confirmed, a failed architect claim, two hours at
	// admitted with no design gate registered — and for which the state names no arm: the daemon's
	// reading is what names a root, so the line names none of the four.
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
	// One root for each arm the state names, a root it names two arms for, a root in implementing
	// whose architect's claim cannot be reached while its implementer is behind the entry its row
	// names: its architect is named with the arm and no numbers, and its implementer is not named,
	// since a root is named for its arms alone. The accepting root's architect works its owner's acceptance
	// step of task a, so it is named with the numbers that task carries.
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
	// A root in planning whose planner is behind the entry its row names and for which the state
	// names no arm, beside a child of its tree in implementing whose implementer is behind its
	// own: the child is named for its numbers, and the root for nothing.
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
			t.Setenv("LEGION_ISSUE", "")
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
