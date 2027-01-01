package main

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

const restartProcessHeartbeat = 2 * quickProcessHeartbeat

func TestADevSignInServerRestartedAfterAKillStarts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	options := dispatchOptions{Env: map[string]string{
		"DISPATCH_DEV_SIGNIN":              "1",
		"DISPATCH_IDENTITY":                "cookie",
		"DISPATCH_IDENTITY_HEADER_TRUSTED": "",
		"DISPATCH_INSECURE_COOKIE":         "1",
		"DISPATCH_SERVER_URL":              "http://127.0.0.1",
		"DISPATCH_TEST_PROCESS_HEARTBEAT":  restartProcessHeartbeat.String(),
	}}
	first := startDispatchProcessWith(t, database.Pool.Config().ConnString(), options)
	first.waitHealthy(t)
	if err := first.Cmd.Process.Kill(); err != nil {
		t.Fatalf("kill the first server: %v", err)
	}
	first.WaitExit(t, "SIGKILL")
	if tag, err := database.Pool.Exec(ctx, `update server_processes set heartbeat_at = now() + interval '1 hour'`); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("hold the killed server's row live: %v rows, %v", tag.RowsAffected(), err)
	}

	second := startDispatchProcessWith(t, database.Pool.Config().ConnString(), options)
	second.waitForLoggedLine(t, 30*time.Second, registryRefusalLine)
	if _, err := database.Pool.Exec(ctx, `update server_processes set heartbeat_at = clock_timestamp() - make_interval(secs => $1)`,
		restartProcessHeartbeat.Seconds()); err != nil {
		t.Fatalf("give the killed server's row the heartbeat of a process last seen a beat ago: %v", err)
	}
	second.waitHealthy(t)
}
