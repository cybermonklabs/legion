package dispatchlauncher

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/launcherwire"
)

func TestSocketAskDeclareWait(t *testing.T) {
	launcher := startListen(t, func(line string) string {
		return fmt.Sprintf("{\"id\":\"wait-1\",\"state\":\"saved\",\"future\":%q}\n", strings.Repeat("x", 70<<10))
	})
	data, err := launcher.Ask(t.Context(), launcherwire.DeclareWaitRequest{ID: "wait-1", Key: "11111111-1111-4111-8111-111111111111"})
	if got := launcher.startRequests(); len(got) != 1 || !json.Valid([]byte(got[0])) {
		t.Fatalf("launcher received %q, want one JSON line", got)
	} else {
		var request launcherwire.DeclareWaitRequest
		if err := json.Unmarshal([]byte(got[0]), &request); err != nil || request.ID != "wait-1" || request.Key != "11111111-1111-4111-8111-111111111111" {
			t.Errorf("request = %q, want the version 1 notice with the saved key: %v", got[0], err)
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	answer, err := launcherwire.DecodeDeclareWaitAnswer(data)
	if saved, ok := answer.(launcherwire.WaitSaved); err != nil || !ok || saved.ID != "wait-1" {
		t.Fatalf("answer = %#v, want the matching wait saved answer: %v", answer, err)
	}
}

func TestSocketAskErrorClasses(t *testing.T) {
	for _, test := range []struct {
		name  string
		frame string
		code  string
	}{
		{"closed", "", "LAUNCHER_CLOSED"},
		{"incomplete frame", `{"id":"a","state":"ok","role":"worker","session":"s","saved":"/saved"}`, "LAUNCHER_CLOSED"},
		{"invalid JSON", "bad json\n", "LAUNCHER_MALFORMED_ANSWER"},
		{"invalid UTF-8", "{\"id\":\"a\",\"state\":\"ok\",\"role\":\"\xff\",\"session\":\"s\",\"saved\":\"/saved\"}\n", "LAUNCHER_MALFORMED_ANSWER"},
		{"invalid shape", "{\"id\":\"a\",\"state\":\"ok\",\"role\":\"worker\",\"session\":\"s\"}\n", "LAUNCHER_MALFORMED_ANSWER"},
		{"wrong id", "{\"id\":\"other\",\"state\":\"ok\",\"role\":\"worker\",\"session\":\"s\",\"saved\":\"/saved\"}\n", "LAUNCHER_MALFORMED_ANSWER"},
		{"version refused", "{\"id\":\"a\",\"state\":\"refused\",\"code\":\"version\",\"supported\":[2,3]}\n", "LAUNCHER_VERSION_REFUSED"},
		{"version refused wrong id", "{\"id\":\"other\",\"state\":\"refused\",\"code\":\"version\",\"supported\":[2,3]}\n", "LAUNCHER_MALFORMED_ANSWER"},
	} {
		t.Run(test.name, func(t *testing.T) {
			launcher := startListen(t, func(string) string { return test.frame })
			data, err := launcher.Ask(t.Context(), launcherwire.AgentRequest{ID: "a"})
			if len(data) != 0 {
				t.Errorf("returned success bytes on %s: %q", test.name, data)
			}
			problem := startError(t, err, test.code, 1)
			if test.name == "version refused" && !strings.Contains(problem.Detail, "2 3") {
				t.Errorf("version refusal did not name the launcher's supported versions: %q", problem.Detail)
			}
			launcher.startAssertAgent(t, 1)
		})
	}
}
