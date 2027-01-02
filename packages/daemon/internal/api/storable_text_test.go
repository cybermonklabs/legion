package api

import (
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const nulText = "a\x00b"

func nulError(place string, at int) string {
	return fmt.Sprintf("%s holds a NUL character (U+0000) at character %d, which the daemon API refuses rather than store it as U+FFFD", place, at)
}

func TestTheBodyDecoderRefusesAStringHoldingANul(t *testing.T) {
	t.Parallel()
	type task struct {
		Text string `json:"text"`
	}
	type body struct {
		Tasks []task `json:"tasks"`
	}
	decode := func(raw string, strict bool) error {
		var into body
		_, err := decodeJSON(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/", strings.NewReader(raw)), &into, strict)
		return err
	}

	for _, row := range []struct {
		name, body, place string
		at                int
		lenientOnly       bool
	}{
		{name: "a member of an array's object", body: `{"tasks":[{"text":"a"},{"text":"\ud83d\ude00\u0000"}]}`, place: "tasks[1].text", at: 2},
		{name: "a member's name", body: `{"a\u0000b":"x"}`, place: `a\u0000b`, at: 2, lenientOnly: true},
	} {
		for _, strict := range []bool{true, false} {
			if strict && row.lenientOnly {
				continue
			}
			t.Run(fmt.Sprintf("%s, strict %t", row.name, strict), func(t *testing.T) {
				err := decode(row.body, strict)
				if want := nulError(row.place, row.at); err == nil || err.Error() != want {
					t.Fatalf("decode %s = %v, want %q", row.body, err, want)
				}
				if strings.Contains(err.Error(), "\x00") {
					t.Fatalf("the refusal %q carries the NUL itself", err)
				}
			})
		}
	}

	for _, strict := range []bool{true, false} {
		if err := decode(`{"tasks":[{"text":"a"},{"text":"\ud83d\ude00"}]}`, strict); err != nil {
			t.Fatalf("decode the body with no NUL, strict %t = %v, want it taken", strict, err)
		}
	}
}

func TestNoRouteTakesABodyStringHoldingANul(t *testing.T) {
	t.Parallel()
	h := newEveryRouteHarness(t)
	type nulRow struct {
		body    any
		refusal string
	}
	reads := func(member string) nulRow { return nulRow{map[string]any{member: nulText}, nulError(member, 2)} }
	unread := map[string]any{"note": nulText}
	noString := nulRow{unread, `json: unknown field "note"`}
	noBody := nulRow{unread, ""}
	rows := map[string]nulRow{
		"/":                                  noBody,
		"GET /legion/v1/state":               noBody,
		"GET /legion/v1/issues/{key}/record": noBody,
		"GET /healthz":                       noBody,
		"GET /readyz":                        noBody,

		"POST /legion/v1/claims/register":                       reads("bootToken"),
		"POST /legion/v1/grants":                                reads("sessionId"),
		"POST /legion/v1/controller/secret":                     noString,
		"POST /legion/v1/controller/github-credential":          reads("secret"),
		"POST /legion/v1/claims/fresh-session":                  reads("issue"),
		"POST /legion/v1/claims/compact":                        reads("issue"),
		"POST " + cancelTurnPath:                                reads("turn"),
		"POST /legion/v1/agents/stop":                           reads("issue"),
		"POST /legion/v1/agents/retry":                          reads("issue"),
		"POST /legion/v1/issues/pod-update":                     reads("issue"),
		"POST " + issueRetryPath:                                reads("issue"),
		"POST " + issuePodDeletePath:                            reads("reason"),
		"POST /legion/v1/project/pause":                         reads("reason"),
		"POST /legion/v1/project/resume":                        reads("grantId"),
		"POST /legion/v1/project/p0-bound":                      reads("reason"),
		"POST /legion/v1/project/p0-bound/clear":                reads("reason"),
		"POST " + checkRescheduleRoute:                          reads("issue"),
		"POST /legion/v1/intake/replay":                         reads("consumer"),
		"POST /legion/v1/intake/discard":                        reads("reason"),
		"POST /legion/v1/operator/claims":                       reads("tree"),
		"GET /legion/v1/operator/claims":                        noBody,
		"POST /legion/v1/operator/claims/{token}/stop":          noBody,
		"POST /legion/v1/operator/claims/{token}/retry":         noString,
		"POST /legion/v1/operator/claims/{token}/compact":       noBody,
		"POST /legion/v1/operator/claims/{token}/release-names": noBody,
		"POST /legion/v1/operator/claims/{token}/close":         noBody,
		"POST /legion/v1/operator/intake/replay":                reads("consumer"),
		"POST /legion/v1/operator/intake/discard":               reads("reason"),
		"POST /legion/v1/operator/project/pause":                reads("reason"),
		"POST /legion/v1/operator/project/resume":               noString,
		"POST /legion/v1/operator/project/release":              reads("bound"),
		"GET /legion/v1/operator/project/release":               noBody,
		"POST /legion/v1/operator/project/p0-bound":             reads("reason"),
		"POST /legion/v1/operator/project/p0-bound/clear":       reads("reason"),
		"POST " + OperatorCheckRescheduleRoute:                  reads("issue"),
		"POST " + OperatorActorDeleteRoute:                      reads("issue"),
	}

	served := (&server{}).routes()
	if len(served) == 0 {
		t.Fatal("the server's table holds no route: the test read nothing")
	}
	walked := map[string]bool{}
	for i, route := range served {
		pattern := route.pattern
		walked[pattern] = true
		row, ok := rows[pattern]
		if !ok {
			t.Errorf("%s has no row: say which string of its body it reads, or that it reads none", pattern)
			continue
		}
		t.Run(pattern, func(t *testing.T) {
			method, target, named := strings.Cut(pattern, " ")
			if !named {
				method, target = http.MethodPost, pattern
			}
			if strings.Contains(target, "{token}") {
				token, _ := h.launch(fmt.Sprintf("LEGION-%d", 300+i), claim.RoleImplementer)
				target = strings.Replace(target, "{token}", string(token), 1)
			}
			recorder := h.operator(method, target, row.body)
			if recorder.Code >= http.StatusInternalServerError {
				t.Fatalf("%s answered a body holding a NUL %d %s, want no 5xx", pattern, recorder.Code, recorder.Body)
			}
			if row.refusal != "" {
				wantRefusal(t, recorder, http.StatusBadRequest, "invalid request body: "+row.refusal)
				return
			}
			if strings.Contains(recorder.Body.String(), "invalid request body") {
				t.Fatalf("%s, which its row says reads no body, answered %d %s: give it the member it reads", pattern, recorder.Code, recorder.Body)
			}
		})
	}
	for pattern := range rows {
		if !walked[pattern] {
			t.Errorf("the row for %s names no route the server mounts", pattern)
		}
	}
}

func newEveryRouteHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t)
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Steps:      config.DesignGateRootIssues.Steps(),
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken,
		Controller: h.store, Pool: h.store.Pool(), Record: record.NewStore(), Releaser: h.runtime, Trees: h.store,
		State: fakeSource{}, StateTransactions: &fakeStateTransactions{tx: &fakeTx{}},
		Log:            slog.New(slog.DiscardHandler),
		ProjectRelease: &fakeProjectRelease{},
	}).Handler
	return h
}
