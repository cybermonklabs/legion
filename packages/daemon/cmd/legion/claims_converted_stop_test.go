package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const (
	convertedStopAnswerStopped = `{"token":"legion-legion-legion-1-implementer","tree":"LEGION-1","issue":"LEGION-1","role":"implementer",` +
		`"generation":1,"state":"queued","inTurn":false,"session":"ses_implementer","sessionFile":"ses_implementer.jsonl",` +
		`"budgets":{"launchFailures":0,"deaths":0,"promptFailures":0,"promptRetires":0},"uncertainStreak":0,"pluginContract":0,` +
		`"convertedStopRow":1001}`
	convertedStopAnswerControl = `{"token":"legion-legion-legion-1-tester","tree":"LEGION-1","issue":"LEGION-1","role":"tester",` +
		`"generation":1,"state":"queued","inTurn":false,"session":"ses_tester","sessionFile":"ses_tester.jsonl",` +
		`"budgets":{"launchFailures":0,"deaths":0,"promptFailures":0,"promptRetires":0},"uncertainStreak":0,"pluginContract":0}`
	convertedStopLine = "legion-legion-legion-1-implementer implementer LEGION-1 queued - 1 0 - - - - " +
		`"stopped at outbox row 1001 by a claims stop the conversion carried"` + "\n"
	convertedStopControlLine = "legion-legion-legion-1-tester tester LEGION-1 queued - 1 0 - - - - -\n"
)

// The operator's listing, its one-issue read and a one-claim answer print the `legion claims stop`
// the conversion carried in the claim line's last column, by its outbox row, and `-` on a claim no
// such stop holds; the state word stays `queued`.
func TestTheClaimsListNamesTheClaimsStopTheConversionCarried(t *testing.T) {
	t.Parallel()
	answer := []byte(`{"claims":[` + convertedStopAnswerStopped + `,` + convertedStopAnswerControl + `],` +
		`"pod_update_rounds":{"swept":false,"max_open_rounds":null,"rounds_per_minute":null,"in_round":[],` +
		`"waiting_on_max_open_rounds":[],"waiting_on_rounds_per_minute":[]}}`)
	if listing, want := listingOf(t, answer), convertedStopLine+convertedStopControlLine+podUpdateNotSwept+"\n"; listing != want {
		t.Fatalf("the listing is %q, want %q", listing, want)
	}
	var one bytes.Buffer
	if err := printClaim(&one, []byte(convertedStopAnswerStopped)); err != nil {
		t.Fatalf("print the one claim the daemon answered: %v", err)
	}
	if one.String() != convertedStopLine {
		t.Fatalf("the one claim printed %q, want %q", one.String(), convertedStopLine)
	}
}

func TestPlainStateNamesTheClaimsAConvertedStopHolds(t *testing.T) {
	daemon := `"daemon":{"project":"LEGION","schemaVersion":6,"boots":1,"firstBootAt":"2026-09-23T00:00:00Z","startedAt":"2026-09-23T00:00:00Z"},` +
		`"pendingStatusWrites":[]`
	view := func(session, stop string) string {
		return `{"session":"` + session + `","state":"queued","inTurn":false,"servingGeneration":1,"pluginContract":0,"updateState":"none"` + stop + `}`
	}
	stopped, control := view("ses_implementer", `,"convertedStopRow":1001`), view("ses_tester", "")
	issue := func(implementer string) string {
		return `{"LEGION-1":{"key":"LEGION-1","generation":1,"phase":"implementing","status":"in_progress",` +
			`"workers":{"implementer":{"claim":` + implementer + `,"pass":0},"tester":{"claim":` + control + `,"pass":0}},` +
			`"claims":{"legion-legion-legion-1-implementer":{"role":"implementer","claim":` + implementer + `},` +
			`"legion-legion-legion-1-tester":{"role":"tester","claim":` + control + `}}}}`
	}
	for _, tc := range []struct {
		name, issues, want string
	}{
		{
			name:   "a claim a converted stop holds beside one no stop reached",
			issues: issue(stopped),
			want:   "claims a converted claims stop holds: 1 — LEGION-1 implementer legion-legion-legion-1-implementer at outbox row 1001\n",
		},
		{name: "no claim a converted stop holds", issues: issue(control), want: "claims a converted claims stop holds: none\n"},
		{name: "no issues", issues: `{}`, want: "claims a converted claims stop holds: none\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			served := "{" + daemon + `,"issues":` + tc.issues + "}"
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
