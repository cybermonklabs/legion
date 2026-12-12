package sessionproxy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
)

// TestSessionProxyLive is deliberately opt-in and selected alone (TestMain).
// LIVE.md documents the control, treatment and independent instance-log check.
// It opens exactly one client, never reconnects it, and reads no session data.
func TestSessionProxyLive(t *testing.T) {
	if os.Getenv("LEGION_SESSIONPROXY_LIVE") != "1" {
		t.Skip("set LEGION_SESSIONPROXY_LIVE=1 and select this test alone; see LIVE.md")
	}
	required := func(name string) string {
		value := os.Getenv(name)
		if value == "" {
			t.Fatalf("%s is required", name)
		}
		return value
	}
	instance := required("LEGION_SESSIONPROXY_INSTANCE")
	account := required("LEGION_SESSIONPROXY_ACCOUNT")
	database := required("LEGION_SESSIONPROXY_DATABASE")
	mode := required("LEGION_SESSIONPROXY_MODE")
	user, ok := ompsessions.ServiceAccountLogin(account)
	if !ok {
		t.Fatal("LEGION_SESSIONPROXY_ACCOUNT must be a service account email")
	}
	if mode != "control" && mode != "rounds" {
		t.Fatal("LEGION_SESSIONPROXY_MODE must be control or rounds")
	}
	duration := 130 * time.Minute
	if mode == "control" {
		duration = 70 * time.Minute
	}
	if value := os.Getenv("LEGION_SESSIONPROXY_DURATION"); value != "" {
		var err error
		duration, err = time.ParseDuration(value)
		if err != nil || duration < 70*time.Minute || duration%time.Minute != 0 {
			t.Fatal("LEGION_SESSIONPROXY_DURATION must be whole minutes, at least 70m")
		}
	}
	if deadline, ok := t.Deadline(); ok && time.Until(deadline) < duration+2*time.Minute {
		t.Fatal("test deadline must leave the requested duration plus two minutes; use -test.timeout=150m for 130m")
	}
	ctx, cancel := context.WithTimeout(context.Background(), duration+2*time.Minute)
	defer cancel()
	var logs testlog.Buffer
	endpoint := ompsessions.Endpoint{SocketDir: testtmp.Dir(t, ompsessions.SocketName), User: user, Database: database}
	proxy, err := Start(ctx, Config{
		Socket: endpoint.Socket(), Instance: instance, User: user, Database: database,
		ImpersonateServiceAccount: account, ProofTimeout: 30 * time.Second, Drain: time.Second,
		Log: io.MultiWriter(os.Stdout, &logs), disableRounds: mode == "control",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer proxy.Close()
	cfg, err := pgx.ParseConfig(endpoint.ClientURL())
	if err != nil {
		t.Fatal(err)
	}
	cfg.Fallbacks = nil
	cfg.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	connect, endConnect := context.WithTimeout(ctx, 30*time.Second)
	conn, err := pgx.ConnectConfig(connect, cfg)
	endConnect()
	if err != nil {
		t.Fatalf("the sole client could not sign in: %v", err)
	}
	defer conn.Close(context.Background())
	started := time.Now()
	state := liveResult{firstFailure: -1}
	fmt.Printf("live sessionproxy mode=%s instance=%s account=%s database=%s started=%s duration=%s\n", mode, instance, account, database, started.UTC().Format(time.RFC3339Nano), duration)
	minutes := int(duration / time.Minute)
	for minute := 0; minute <= minutes; minute++ {
		timer := time.NewTimer(time.Until(started.Add(time.Duration(minute) * time.Minute)))
		select {
		case <-ctx.Done():
			timer.Stop()
			t.Fatal(ctx.Err())
		case <-timer.C:
		}
		query, endQuery := context.WithTimeout(ctx, 30*time.Second)
		answer, pid, err := liveMinute(query, conn)
		endQuery()
		stamp := time.Now().UTC().Format(time.RFC3339Nano)
		if err != nil {
			fmt.Printf("%s minute=%d error=%q\n", stamp, minute, err.Error())
			if state.firstFailure < 0 {
				state.firstFailure = minute
			}
			// Keep asking the same, possibly closed connection. No reconnection,
			// retry, replacement client or extra startup is permitted.
			continue
		}
		fmt.Printf("%s minute=%d current_user=%q pg_backend_pid=%d\n", stamp, minute, answer, pid)
		if answer != user {
			t.Errorf("minute %d: current_user=%q, want %q", minute, answer, user)
		}
		if minute == 0 {
			state.initialPID = pid
		}
		if minute >= 60 && pid != state.initialPID {
			state.changedPID = true
		}
	}
	state.roundLines = signInRoundLines(logs.String())
	if err := state.verdict(mode, duration); err != nil {
		t.Fatal(err)
	}
	fmt.Printf("%s live client checks passed mode=%s; instance authentication-log check is still required\n", time.Now().UTC().Format(time.RFC3339Nano), mode)
}

func liveMinute(ctx context.Context, conn *pgx.Conn) (user string, pid int32, err error) {
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return "", 0, err
	}
	defer tx.Rollback(ctx)
	for _, statement := range []string{
		"SET LOCAL search_path = pg_catalog, pg_temp",
		"SET LOCAL restrict_nonsystem_relation_kind = 'view, foreign-table'",
		"SET LOCAL row_security = off",
	} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			return "", 0, err
		}
	}
	if err := tx.QueryRow(ctx, "SELECT current_user, pg_backend_pid()").Scan(&user, &pid); err != nil {
		return "", 0, err
	}
	return user, pid, tx.Commit(ctx)
}

type liveResult struct {
	firstFailure int
	initialPID   int32
	changedPID   bool
	roundLines   []string
}

func signInRoundLines(log string) []string {
	var lines []string
	for _, line := range strings.Split(log, "\n") {
		if strings.HasPrefix(line, "sessionproxy: sign-in round ") {
			lines = append(lines, line)
		}
	}
	return lines
}

func (r liveResult) verdict(mode string, duration time.Duration) error {
	if mode == "control" {
		if len(r.roundLines) != 0 {
			return errors.New("control unexpectedly ran sign-in rounds")
		}
		if r.firstFailure < 59 || r.firstFailure > 61 {
			return fmt.Errorf("control first failed at minute %d, want minute 59..61; survival does not demonstrate the fault", r.firstFailure)
		}
		return nil
	}
	if r.firstFailure >= 0 {
		return fmt.Errorf("held treatment client failed at minute %d", r.firstFailure)
	}
	if !r.changedPID {
		return errors.New("held treatment client had no backend PID change after minute 60")
	}
	minimumRounds := 2
	if duration >= 120*time.Minute {
		minimumRounds = 3
	}
	if len(r.roundLines) < minimumRounds {
		return fmt.Errorf("completed %d round log lines, want at least %d", len(r.roundLines), minimumRounds)
	}
	var lastExpiry time.Time
	for _, line := range r.roundLines {
		fields := make(map[string]string)
		for _, field := range strings.Fields(line) {
			if k, v, ok := strings.Cut(field, "="); ok {
				fields[k] = v
			}
		}
		completed, err := strconv.Atoi(fields["completed"])
		if err != nil || completed != 32 || fields["result"] != "complete" {
			return fmt.Errorf("incomplete treatment round: %s", line)
		}
		started, err := time.Parse(time.RFC3339Nano, fields["started"])
		if err != nil {
			return errors.New("round log has no valid start time")
		}
		expires, err := time.Parse(time.RFC3339Nano, fields["token_expiry"])
		if err != nil || expires.Sub(started) < 50*time.Minute {
			return errors.New("round token did not have 50 minutes left at its start")
		}
		elapsed, err := time.ParseDuration(fields["duration"])
		if err != nil || elapsed < 0 {
			return errors.New("round log has no valid duration")
		}
		if !lastExpiry.IsZero() && !started.Add(elapsed).Before(lastExpiry) {
			return errors.New("round ended after the token it replaced expired")
		}
		if !lastExpiry.IsZero() && !expires.After(lastExpiry) {
			return errors.New("later round did not have a later token expiry")
		}
		lastExpiry = expires
	}
	return nil
}

func TestLiveHarnessRejectsSurvivingControlAndIncompleteTreatment(t *testing.T) {
	start := time.Now().UTC()
	var lines []string
	for i := range 3 {
		at := start.Add(time.Duration(i) * 56 * time.Minute)
		lines = append(lines, fmt.Sprintf("sessionproxy: sign-in round started=%s token_expiry=%s completed=32 failed=0 duration=1s result=complete first_error=\"\"", at.Format(time.RFC3339Nano), at.Add(time.Hour).Format(time.RFC3339Nano)))
	}
	valid := liveResult{firstFailure: -1, initialPID: 1, changedPID: true, roundLines: lines}
	if err := valid.verdict("rounds", 130*time.Minute); err != nil {
		t.Fatal(err)
	}
	for name, result := range map[string]liveResult{
		"surviving control":     {firstFailure: -1},
		"early control failure": {firstFailure: 1},
		"late control failure":  {firstFailure: 65},
	} {
		if result.verdict("control", 70*time.Minute) == nil {
			t.Errorf("accepted %s", name)
		}
	}
	if err := (liveResult{firstFailure: 60}).verdict("control", 70*time.Minute); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*liveResult){
		"query failure":     func(r *liveResult) { r.firstFailure = 60 },
		"unchanged backend": func(r *liveResult) { r.changedPID = false },
		"too few rounds":    func(r *liveResult) { r.roundLines = r.roundLines[:2] },
		"incomplete round": func(r *liveResult) {
			r.roundLines[0] = strings.Replace(r.roundLines[0], "completed=32", "completed=31", 1)
		},
		"stale token": func(r *liveResult) {
			r.roundLines[0] = strings.Replace(r.roundLines[0], start.Add(time.Hour).Format(time.RFC3339Nano), start.Add(49*time.Minute).Format(time.RFC3339Nano), 1)
		},
	} {
		r := valid
		r.roundLines = append([]string(nil), lines...)
		mutate(&r)
		if r.verdict("rounds", 130*time.Minute) == nil {
			t.Errorf("accepted %s", name)
		}
	}
}
