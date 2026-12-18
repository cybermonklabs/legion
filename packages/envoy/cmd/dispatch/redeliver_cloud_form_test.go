package main

import (
	"bytes"
	"encoding/base64"
	"errors"
	"maps"
	"net/http"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// redeliveredGUID is the GUID of the one failed delivery redeliverOneFailedDelivery's GitHub
// lists.
const redeliveredGUID = "0b5c6d7e-1111-2222-3333-444455556666"

// redeliver-webhooks, the built binary as a person runs it, keeps its report for that person on
// stdout and writes its sweep's log lines on stderr, each one JSON object in the Cloud form: a run
// against a GitHub that lists one failed delivery and takes its redelivery prints the report's
// table and summary on stdout and no log line in either form there, and its stderr holds the
// sweep's `webhook redelivered` line of that delivery. A refused argument and the usage stay the
// person's text on stdout, with nothing on stderr and exit 2.
func TestRedeliverWebhooksLogsToStderrAndReportsToStdout(t *testing.T) {
	t.Parallel()
	t.Run("a sweep that redelivers one failed delivery", func(t *testing.T) {
		t.Parallel()
		run := redeliverOneFailedDelivery(t, storetest.Open(t))
		if lines := logtest.ServerLinesEitherForm(run.stdout); len(lines) > 0 {
			t.Errorf("stdout holds log lines, which go to stderr:\n%s", rawLines(lines))
		}
		report := strings.Split(strings.TrimSuffix(run.stdout, "\n"), "\n")
		header := []string{"DELIVERED_AT", "GUID", "DELIVERY_ID", "EVENT", "REPOSITORY_ID", "STATUS", "ATTEMPTS", "OUTCOME"}
		if len(report) != 3 || !slices.Equal(strings.Fields(report[0]), header) {
			t.Fatalf("stdout is not the report's table of one delivery and its summary:\n%s", run.stdout)
		}
		if decision := strings.Fields(report[1]); len(decision) != len(header) || decision[1] != redeliveredGUID || decision[len(decision)-1] != "redelivered" {
			t.Errorf("the table's row is %q, want delivery %s redelivered", report[1], redeliveredGUID)
		}
		if summary := strings.Fields(report[2]); len(summary) == 0 || summary[0] != "redeliver-webhooks:" || !slices.Contains(summary, "deliveries=1") || !slices.Contains(summary, "redelivered=1") {
			t.Errorf("the summary is %q, want one delivery, redelivered", report[2])
		}
		requireCloudForm(t, "redeliver-webhooks' stderr", run.stderr)
		redelivered := 0
		for raw := range strings.Lines(run.stderr) {
			members, err := cloudForm(strings.TrimSuffix(raw, "\n"))
			if err == nil && memberText(members["message"]) == "webhook redelivered" && memberText(members["guid"]) == redeliveredGUID {
				redelivered++
			}
		}
		if redelivered != 1 {
			t.Errorf("stderr holds %d webhook redelivered lines of %s, want one:\n%s", redelivered, redeliveredGUID, run.stderr)
		}
	})
	for _, row := range []struct {
		name   string
		args   []string
		stdout func(string) bool
	}{
		{"no --since", nil, func(stdout string) bool {
			return stdout == "redeliver-webhooks: --since is required, for example --since 72h\n"
		}},
		{"--help", []string{"--help"}, func(stdout string) bool {
			return strings.HasPrefix(stdout, "usage: envoy-dispatch redeliver-webhooks --since <duration> [--dry-run]\n") &&
				strings.Contains(stdout, "-since duration") && strings.Contains(stdout, "-dry-run")
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			run := runRedeliverWebhooks(t, nil, row.args...)
			if run.code != 2 || !row.stdout(run.stdout) || run.stderr != "" {
				t.Errorf("redeliver-webhooks %s: exit %d, stdout %q, stderr %q; want exit 2, the person's text on stdout and nothing on stderr",
					strings.Join(row.args, " "), run.code, run.stdout, run.stderr)
			}
		})
	}
}

// redeliverRun is one run of envoy-dispatch redeliver-webhooks: its exit code and each of its
// streams.
type redeliverRun struct {
	code           int
	stdout, stderr string
}

// runRedeliverWebhooks runs the built binary's redeliver-webhooks with args and env, in a home of
// its own and with nothing of the caller's environment, each of its streams in a buffer of its
// own: runSubcommand's entry for the command drops its stderr, and only the binary's main sets the
// default logger the sweep writes through.
func runRedeliverWebhooks(t *testing.T, env map[string]string, args ...string) redeliverRun {
	t.Helper()
	home := t.TempDir()
	ctx := testwait.Context(t)
	cmd := exec.CommandContext(ctx, cmdtest.Build(t, "envoy-dispatch"), append([]string{"redeliver-webhooks"}, args...)...)
	cmd.Dir = home
	environment := map[string]string{"HOME": home, "XDG_CONFIG_HOME": home, "XDG_DATA_HOME": home}
	maps.Copy(environment, env)
	for name, value := range environment {
		cmd.Env = append(cmd.Env, name+"="+value)
	}
	slices.Sort(cmd.Env)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	var exit *exec.ExitError
	switch {
	case ctx.Err() != nil:
		t.Fatalf("redeliver-webhooks %s did not end before the test gave up:\nstdout:\n%s\nstderr:\n%s", strings.Join(args, " "), stdout.String(), stderr.String())
	case err != nil && !errors.As(err, &exit):
		t.Fatalf("run redeliver-webhooks %s: %v", strings.Join(args, " "), err)
	}
	return redeliverRun{code: cmd.ProcessState.ExitCode(), stdout: stdout.String(), stderr: stderr.String()}
}

// redeliverOneFailedDelivery runs redeliver-webhooks --since 1h on database, a NATS of its own and
// a loopback GitHub whose App webhook lists one failed delivery, redeliveredGUID, and takes its
// redelivery (githubtest.Webhook), and fails t unless the run asked GitHub for that redelivery and
// exited 0.
func redeliverOneFailedDelivery(t *testing.T, database *store.Store) redeliverRun {
	t.Helper()
	key, pemText := githubtest.Key(t)
	webhook := githubtest.NewWebhook(t, &key.PublicKey, cloudFormClientID, nil)
	failed := webhook.Record(githubtest.Attempt{GUID: redeliveredGUID, Event: "push", Payload: []byte(`{}`)},
		"", 7, http.StatusServiceUnavailable, time.Now().Add(-time.Minute))
	_, natsURL := testnats.Start(t)
	run := runRedeliverWebhooks(t, map[string]string{
		"DATABASE_URL":             database.Pool.Config().ConnString(),
		"NATS_URLS":                natsURL,
		"DISPATCH_APP_CLIENT_ID":   cloudFormClientID,
		"DISPATCH_APP_PEM_B64":     base64.StdEncoding.EncodeToString([]byte(pemText)),
		"DISPATCH_GITHUB_API_BASE": webhook.URL(),
	}, "--since", "1h")
	if run.code != 0 || !slices.Equal(webhook.Requests(), []int64{failed.ID}) {
		t.Fatalf("redeliver-webhooks --since 1h exited %d and asked GitHub to redeliver %v, want 0 and delivery %d:\nstdout:\n%s\nstderr:\n%s",
			run.code, webhook.Requests(), failed.ID, run.stdout, run.stderr)
	}
	return run
}
