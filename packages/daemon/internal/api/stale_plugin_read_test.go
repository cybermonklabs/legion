package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const failedInstallRead = "api: could not read how this claim installs a plugin"

// An inspector error must not admit a plugin that cannot read a custom role.
// Log the error only while the caller is still waiting.
func TestAFailedInstallReadIsLoggedOnlyWhileItsCallerWaits(t *testing.T) {
	logs := &lockedLog{}
	var reads atomic.Int32
	var disconnect context.CancelFunc
	h := newHarnessIn(t, true, checkerDeployment())
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Steps:      config.DesignGateRootIssues.Steps(),
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken,
		Controller: h.store, Pool: h.store.Pool(), Record: record.NewStore(), Releaser: h.runtime, Trees: h.store,
		PromptAgents: testPromptAgents, PluginRelaunchable: true,
		Deployment: checkerDeployment(),
		NoPluginInstall: func(ctx context.Context, c supervise.Claim) (bool, error) {
			reads.Add(1)
			if disconnect != nil {
				disconnect()
			}
			if err := ctx.Err(); err != nil {
				return false, fmt.Errorf("the role %s of the plan of %s: %w", c.Role, c.Issue, err)
			}
			return false, errors.New("the role " + string(c.Role) + " of the plan of " + c.Issue + ": connection refused")
		},
		State: fakeSource{}, StateTransactions: &fakeStateTransactions{tx: &fakeTx{}},
		Log: slog.New(slog.NewJSONHandler(logs, nil)),
	}).Handler
	required := entryNumber(deploymentRolesContract)
	stale := required - 1

	for _, tc := range []struct {
		name   string
		issue  string
		hungUp bool
		lines  int
	}{
		{"while the caller waits", "LEGION-208", false, 1},
		{"once the caller hung up", "LEGION-209", true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			token, boot := h.launch(tc.issue, "checker")
			session := "ses_" + tc.issue
			original := h.stored(token)
			body, err := json.Marshal(claim.RegisterRequest{
				BootToken: boot, SessionID: session, OmpSessionFile: "/sessions/" + session + ".jsonl",
				AgentID: "agent-" + session, PluginContract: stale,
			})
			if err != nil {
				t.Fatal(err)
			}
			ctx, hangUp := context.WithCancel(context.Background())
			defer hangUp()
			if tc.hungUp {
				disconnect = hangUp
				defer func() { disconnect = nil }()
			}
			request := httptest.NewRequest(http.MethodPost, "/legion/v1/claims/register", bytes.NewReader(body)).WithContext(ctx)
			request.Header.Set("Content-Type", "application/json")
			before, logged := reads.Load(), len(logs.String())

			answer := httptest.NewRecorder()
			h.handler.ServeHTTP(answer, request)
			wantRoleContractRefusal(t, answer, "checker", stale, required, "must register")
			after := h.stored(token)
			if original.Locator == nil || after.Locator == nil || after.Locator.Incarnation != original.Locator.Incarnation ||
				after.Generation != original.Generation || after.Session != "" || len(after.CapabilityHash) != 0 ||
				len(h.runtime.CallsOf("Resume")) != 0 {
				t.Fatalf("an undecodable role changed its original launch: before %+v, after %+v", original, after)
			}

			if got := reads.Load() - before; got != 1 {
				t.Fatalf("registration read how the checker installs a plugin %d times, want one", got)
			}
			if got := strings.Count(logs.String()[logged:], failedInstallRead); got != tc.lines {
				t.Fatalf("registration wrote %d lines for the failed read, want %d; it logged:\n%s", got, tc.lines, logs.String()[logged:])
			}
		})
	}
}
