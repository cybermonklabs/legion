package main

import (
	"bytes"
	"context"
	"maps"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func commandInboxRig(t *testing.T) (*backfillRig, *testnats.Granted) {
	t.Helper()
	const prefix = "_INBOX_envoy.dispatch.host%2Eexample"
	seed, public := testnats.User(t)
	hub := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish: testnats.GrantRules{Allow: []string{">"}}, Subscribe: testnats.GrantRules{Allow: []string{prefix + ".>"}},
	}})
	rig := newBackfillRigOn(t, backfillStart, hub.AdminURL)
	rig.startIntake()
	rig.env["NATS_URLS"], rig.env["NATS_NKEY_SEED"] = hub.URL(), seed
	rig.env["ENVOY_MACHINE_ID"], rig.env["DISPATCH_INBOX_PREFIX"] = "host.example", prefix
	return rig, hub
}

func requireCommandInboxControl(t *testing.T, hub *testnats.Granted, values map[string]string, call func(context.Context, settingValues) (int, string)) {
	t.Helper()
	without := maps.Clone(values)
	delete(without, "DISPATCH_INBOX_PREFIX")
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	type result struct {
		code   int
		output string
	}
	before := len(hub.Log())
	answer := make(chan result, 1)
	go func() { code, output := call(ctx, envGetter(without)); answer <- result{code, output} }()
	testwait.UntilBeforeAnswer(t, "the command's default inbox subscription to be refused", "the command to finish", answer, func() (string, bool) {
		log := hub.Log()[before:]
		return log, strings.Contains(log, "_INBOX.")
	})
	cancel()
	refused := testwait.Receive(t, "the command after its reply subscription was refused", answer)
	require.NotZero(t, refused.code, refused.output)
}

func TestCIBackfillRequestsUseTheConfiguredInbox(t *testing.T) {
	rig, hub := commandInboxRig(t)
	rig.github.installation("acme", 7, 15000)
	head := backfillSHA(1)
	rig.openPR(1, head)
	rig.github.head(head, &fakeHead{runs: []map[string]any{fakeCheckRun(101, 11, head, "build", "completed", "success")}, suites: []map[string]any{fakeCheckSuite(11, head, 1)}})
	call := func(ctx context.Context, env settingValues) (int, string) {
		var out bytes.Buffer
		code := runCIBackfill(ctx, []string{"--steady-hour", "acme=5400"}, env, &out, &out, rig.clock, nil)
		return code, out.String()
	}
	requireCommandInboxControl(t, hub, rig.env, call)
	code, output := call(testwait.Context(t), envGetter(rig.env))
	require.Zero(t, code, output)
	require.Contains(t, output, "objects published")
	require.True(t, rig.known(head), output)
}

func TestCILaneRequestsUseTheConfiguredInbox(t *testing.T) {
	rig, hub := commandInboxRig(t)
	call := func(ctx context.Context, env settingValues) (int, string) {
		var out bytes.Buffer
		code := runCILane(ctx, []string{"suspend", "--generation", "2", "--id", "inbox-proof"}, env, strings.NewReader(""), &out, &out, nil)
		return code, out.String()
	}
	requireCommandInboxControl(t, hub, rig.env, call)
	code, output := call(testwait.Context(t), envGetter(rig.env))
	require.Zero(t, code, output)
	require.Contains(t, output, "applied")
	var op string
	require.NoError(t, rig.db.Pool.QueryRow(testwait.Context(t), `select op from ci_lane_controls where generation=2`).Scan(&op))
	require.Equal(t, "suspend", op)
}

func TestRedeliverCommandRequestsUseTheConfiguredInbox(t *testing.T) {
	rig, hub := commandInboxRig(t)
	key, pem := githubtest.Key(t)
	webhook := githubtest.NewWebhook(t, &key.PublicKey, "Iv1.inbox-redelivery", nil)
	webhook.SetRateBudget(5000)
	rig.env["DISPATCH_APP_CLIENT_ID"], rig.env["DISPATCH_APP_PEM_B64"], rig.env["DISPATCH_GITHUB_API_BASE"] = "Iv1.inbox-redelivery", pem, webhook.URL()
	call := func(ctx context.Context, env settingValues) (int, string) {
		var out bytes.Buffer
		code := redeliverWebhooks(ctx, []string{"--since", "1h", "--dry-run"}, env, &out)
		return code, out.String()
	}
	requireCommandInboxControl(t, hub, rig.env, call)
	code, output := call(testwait.Context(t), envGetter(rig.env))
	require.Zero(t, code, output)
	require.Contains(t, output, "failed_attempts=0")
	require.Positive(t, webhook.Listings())
}
