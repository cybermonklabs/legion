package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
)

func TestGhCurlCountsUseTheObservedStatusRatherThanExitOrError(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		response    leakguard.CurlResponse
		err         error
		attempts    int
		charged     int
		revalidated int
	}{
		{name: "answer", response: leakguard.CurlResponse{Stdout: "HTTP/2 200\r\n\r\n"}, attempts: 1, charged: 1},
		{name: "HTTP failure", response: leakguard.CurlResponse{Stdout: "HTTP/2 404\r\n\r\n"}, attempts: 1, charged: 1},
		{name: "revalidation", response: leakguard.CurlResponse{Stdout: "HTTP/2 304\r\n\r\n"}, attempts: 1, revalidated: 1},
		{name: "body failure", response: leakguard.CurlResponse{Exit: 56, Stdout: "HTTP/2 200\r\n\r\n"}, attempts: 1, charged: 1},
		{name: "cancel after answer", response: leakguard.CurlResponse{Exit: 143, Stdout: "HTTP/2 200\r\n\r\n"}, err: context.Canceled, attempts: 1, charged: 1},
		{name: "cancel after 304", response: leakguard.CurlResponse{Exit: 143, Stdout: "HTTP/2 304\r\n\r\n"}, err: context.Canceled, attempts: 1, revalidated: 1},
		{name: "no answer", response: leakguard.CurlResponse{Exit: 28}, attempts: 1},
		{name: "exit zero without answer", attempts: 1},
		{name: "never started", response: leakguard.CurlResponse{Exit: -1}, err: errors.New("start failed")},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			for _, owner := range []struct {
				name    string
				kind    ghCallKind
				request ghCallKind
				parent  bool
				guard   bool
			}{
				{name: "enclosing gh", kind: ghKindRun, request: ghKindGuardRead, guard: true},
				{name: "standalone visibility", kind: ghKindGuardRead, request: ghKindGuardRead},
				{name: "pre-push visibility", kind: ghKindPrePush, request: ghKindPrePush, guard: true},
				{name: "pre-push parent", kind: ghKindPrePush, request: ghKindPrePush, parent: true},
				{name: "credential", kind: ghKindCredential, request: ghKindCredential},
			} {
				t.Run(owner.name, func(t *testing.T) {
					record := ghCallForTest(t, nil)
					record.kind = owner.kind
					if owner.parent {
						record.guardAnswered(leakguard.VisibilityFromGitHub)
					}
					finish, err := record.curlRead(owner.request)(context.Background(), "repos/acme/widgets")
					if err != nil {
						t.Fatal(err)
					}
					finish(row.response, row.err)
					if !owner.parent {
						record.guardAnswered(leakguard.VisibilityFromCurl)
					}
					line := ghReportLine(t, record, true)
					wantREST, wantGuard := row.attempts, 0
					if owner.guard {
						wantREST, wantGuard = 0, row.attempts
					}
					for key, want := range map[string]int{"rest": wantREST, "guard_rest": wantGuard, "charged": row.charged, "revalidated": row.revalidated, "refused": 0} {
						if got := max(0, number(line, key)); got != want {
							t.Errorf("%s=%d, want %d: %v", key, got, want, line)
						}
					}
					want := map[string]ghRouteCounts{}
					if row.charged+row.revalidated != 0 {
						want["repo"] = ghRouteCounts{Charged: row.charged, Revalidated: row.revalidated}
					}
					wantRouteCounts(t, line, want)
				})
			}
		})
	}
}

func TestDirectCurlReadsKeepTheirProcessOwnerAndSession(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"shared visibility", "pre-push visibility", "pre-push parent", "credential", "direct credential helper"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			env, proxy := ghRelayRig(t)
			env[testCurlEnv] = ghRelayCurlProgram(t, proxy)
			ghRelaySetRequests(t, env)
			charged, guardREST := 1, 0
			var run ghShimRun
			switch kind {
			case "shared visibility":
				env["GH_STANDIN_RELAY_EOF_GUARD"] = "1"
				env[leakguard.VisibilityReadVar] = "acme/widgets"
				run = ghRelayRun(t, env, leakguard.VisibilityReadArgs("acme/widgets")...)
			case "pre-push visibility", "pre-push parent":
				dir, _, update := aPushFixture(t, "a fixture commit")
				env[leakguard.RulesFileVar] = leakguardtest.WriteRules(t, t.TempDir())
				env["PATH"] = gitWithNoAdvertisedTips(t) + ":" + ghWrapperDir(t) + ":" + os.Getenv("PATH")
				guardREST = 1
				if kind == "pre-push visibility" {
					env["GH_STANDIN_RELAY_EOF_GUARD"] = "1"
				} else {
					charged = 2
					proxy.relayReplies("api.github.com", "GET", "/repos/acme/widgets", ghRelayReply{Status: http.StatusOK, Body: `{"visibility":"public","full_name":"acme/widgets","fork":false}`})
				}
				run = ghRelayPrePushRun(t, dir, env, update)
			case "credential":
				proxy.relayReplies("api.github.com", "GET", "/repos/outside-author/sample-project", ghRelayReply{Body: ghRelayForkBody})
				_, wait := ghShim(t, t.TempDir(), "", env, forkRequest("outside-author/sample-project.git"), "auth", "git-credential", "get")
				run = wait()
			case "direct credential helper":
				// A git child of gh runs its !legion helper itself, in the environment gh hands that
				// git (ghChildEnviron), so the helper's fork read has no enclosing call's record.
				environ := make([]string, 0, len(env))
				for name, value := range env {
					environ = append(environ, name+"="+value)
				}
				child := environmentOf(ghChildEnviron(environ, map[string]string{"GH_CONFIG_DIR": env["GH_CONFIG_DIR"]}))
				child[ghRoutedDirVar], child["GH_CONFIG_DIR"] = env["GH_CONFIG_DIR"], t.TempDir()
				child[testCurlEnv] = env[testCurlEnv]
				child["LEGION_TEST_SHIM_CREDENTIAL"] = "1"
				proxy.relayReplies("api.github.com", "GET", "/repos/outside-author/sample-project", ghRelayReply{Body: ghRelayForkBody})
				_, wait := ghShim(t, t.TempDir(), "", child, forkRequest("outside-author/sample-project.git"), "get")
				run = wait()
				if run.stdout != "username=x-access-token\npassword=ghs_acme_write\n" {
					t.Errorf("the direct helper answered %q, want acme's token", run.stdout)
				}
			}
			if run.code != 0 {
				t.Fatalf("exit %d, stderr %q", run.code, run.stderr)
			}
			lines := run.lines(t)
			if len(lines) != 1 {
				t.Fatalf("process wrote %d lines, want one: %q", len(lines), run.log.String())
			}
			line := lines[0]
			if line["owner"] != "acme" || line["session"] != env["DISPATCH_SESSION_ID"] {
				t.Errorf("curl lost its owner or session: %v", line)
			}
			if got := ghRelaySum(lines, "guard_rest"); got != guardREST {
				t.Errorf("guard_rest=%d, want %d: %v", got, guardREST, lines)
			}
			ghRelayWantTotals(t, lines, charged, 0)
			wantRouteCounts(t, line, map[string]ghRouteCounts{"repo": {Charged: charged}})
			if kind == "direct credential helper" && (line["command"] != "git-credential" || line["repository"] != "outside-author/sample-project") {
				t.Errorf("the direct helper's line lost its command or repository: %v", line)
			}
			if got := len(proxy.relayTake()); got != charged {
				t.Errorf("proxy received %d requests, want %d", got, charged)
			}
		})
	}
}

func TestACurlVisibilityReadHandsItsActualCountsToTheEnclosingGuard(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusOK, http.StatusNotFound, http.StatusNotModified} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			t.Parallel()
			env, proxy := ghRelayRig(t)
			path := filepath.Join(t.TempDir(), "guard-counts")
			if err := os.WriteFile(path, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			env[ghGuardCountsVar] = path
			env[leakguard.VisibilityReadVar] = "acme/widgets"
			env["GH_STANDIN_RELAY_EOF_GUARD"] = "1"
			env[testCurlEnv] = ghRelayCurlProgram(t, proxy)
			proxy.relayReplies("api.github.com", "GET", "/repos/acme/widgets", ghRelayReply{Status: status, Body: ghRelayBody})
			run := ghRelayRun(t, env, leakguard.VisibilityReadArgs("acme/widgets")...)
			wantCode := 1
			if status == http.StatusOK {
				wantCode = 0
			}
			if run.code != wantCode {
				t.Fatalf("exit %d, want %d: %q", run.code, wantCode, run.stderr)
			}
			if lines := run.lines(t); len(lines) != 0 {
				t.Errorf("handed-over curl counts were also logged: %v", lines)
			}
			var counts ghRequests
			if err := json.Unmarshal([]byte(readRecord(t, path)), &counts); err != nil {
				t.Fatal(err)
			}
			want := ghRouteCounts{Charged: 1}
			if status == http.StatusNotModified {
				want = ghRouteCounts{Revalidated: 1}
			}
			if counts.REST != 1 || counts.Charged != want.Charged || counts.Revalidated != want.Revalidated ||
				counts.Refused != 0 || len(counts.RESTPaths) != 1 || counts.RESTPaths["repo"] != want {
				t.Errorf("curl handed over %+v, want one attempt with %+v", counts, want)
			}
			if got := len(proxy.relayTake()); got != 1 {
				t.Errorf("proxy received %d requests, want one", got)
			}
		})
	}
}
