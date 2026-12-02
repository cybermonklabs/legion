package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPlainStateListsUnseenTaskValuesOnlyWhenPresent(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process and changes its working directory (t.Setenv, t.Chdir).
	daemon := `"daemon":{"project":"LEGION","schemaVersion":6,"boots":1,"firstBootAt":"2026-09-23T00:00:00Z","startedAt":"2026-09-23T00:00:00Z"},` +
		`"admission":{"cap":2,"active":[],"waiting":[]},"issues":{},"pendingStatusWrites":[],"strandedClaims":[]`
	for _, tc := range []struct{ name, unseen, want string }{
		{"two claims, in the state's claim order", `"unseenTaskValues":[` +
			`{"claim":"legion-legion-legion-208-implementer","issue":"LEGION-208","role":"implementer","task":3,"writtenAt":"2026-11-13T17:05:00Z"},` +
			`{"claim":"legion-legion-legion-210-reviewer","issue":"LEGION-210","role":"reviewer","task":1,"writtenAt":"2026-11-13T17:06:30Z"}]`,
			"task values nobody reported seeing: 2 — legion-legion-legion-208-implementer task 3 written 2026-11-13T17:05:00Z; legion-legion-legion-210-reviewer task 1 written 2026-11-13T17:06:30Z\n"},
		{"none", `"unseenTaskValues":[]`, ""},
		{"a daemon before the key", `"wakesWaiting":[]`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte("{" + daemon + "," + tc.unseen + "}"))
			}))
			t.Cleanup(srv.Close)
			t.Chdir(t.TempDir())
			t.Setenv("LEGION_ISSUE", "")
			t.Setenv("LEGION_DAEMON_URL", srv.URL)
			var out, errb bytes.Buffer
			if code := run(context.Background(), []string{"legion", "state"}, &out, &errb); code != 0 {
				t.Fatalf("legion state = %d, stderr %q", code, errb.String())
			}
			if tc.want == "" {
				if strings.Contains(out.String(), "task values nobody reported seeing") {
					t.Fatalf("state printed %q, want no unseen task values line", out.String())
				}
			} else if !strings.Contains(out.String(), tc.want) {
				t.Fatalf("state printed %q, want %q", out.String(), tc.want)
			}
		})
	}
}
