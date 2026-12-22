//go:build e2e

package daemon

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const statesResultGrantStack = "result-grant"

func init() {
	registerStatesStack(statesResultGrantStack, (*statesProof).startResultGrant)
}

type statesResultGrant struct {
	input                   *json.Encoder
	output                  *json.Decoder
	replies                 *os.File
	log                     *syncBuffer
	nextRun                 int64
	broker, daemonTokenFile string
}

func (r *statesProof) startResultGrant() {
	t := r.t
	r.github.mu.Lock()
	r.github.reportIdentity = map[string]map[string]any{statesReportRepositoryAPI: statesRepository(liveRepo)}
	r.github.mu.Unlock()
	t.Helper()
	dir := t.TempDir()
	root := proofCheckoutRoot(t)
	binary := os.Getenv("CHECK_STATES_RESULT_GRANT_DRIVER")
	if binary == "" {
		binary = filepath.Join(dir, "result-grant.test")
		build := exec.CommandContext(t.Context(), "go", "test", "-c", "-tags", "e2e", "-o", binary, "./cmd/cipherd")
		build.Dir = filepath.Join(root, "packages", "envoy")
		if output, err := build.CombinedOutput(); err != nil {
			t.Fatalf("build the result grant fixture: %v\n%s", err, output)
		}
	}
	cmd := exec.Command(binary, "-test.run=^TestCheckStatesResultGrantFixture$", "-test.timeout=0")
	cmd.Dir = filepath.Join(root, "packages", "envoy", "cmd", "cipherd")
	cmd.Env = append(slices.DeleteFunc(os.Environ(), func(pair string) bool {
		return strings.HasPrefix(pair, "BROKER_")
	}),
		"BROKER_TEST_DATABASE_URL="+os.Getenv("LEGION_TEST_PG_DSN"),
		"CHECK_STATES_RESULT_GRANT_DIR="+dir,
		"CHECK_STATES_RESULT_GRANT_REPO="+liveRepo,
		"CHECK_STATES_RESULT_GRANT_PROJECT="+r.cfg.Project,
	)
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = input.Close() })
	readPipe, writePipe, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = readPipe.Close(); _ = writePipe.Close() })
	cmd.ExtraFiles = []*os.File{writePipe}
	logs := &syncBuffer{}
	cmd.Stdout = logs
	if daemonLog := os.Getenv(liveDaemonLogEnv); daemonLog != "" {
		cmd.Stdout = io.MultiWriter(logs, evidenceFile(t, filepath.Join(filepath.Dir(daemonLog), "result-grant.log")))
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		t.Fatalf("start the result grant fixture: %v", err)
	}
	_ = writePipe.Close()
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	t.Cleanup(func() {
		_ = input.Close()
		select {
		case err := <-exited:
			if err != nil {
				t.Errorf("result grant fixture exited: %v\n%s", err, logs.String())
			}
		case <-time.After(20 * time.Second):
			_ = cmd.Process.Kill()
			<-exited
			t.Error("result grant fixture did not exit after closing its input")
		}
		if daemonLog := os.Getenv(liveDaemonLogEnv); daemonLog != "" {
			if log, err := os.ReadFile(filepath.Join(dir, "cipherd.log")); err == nil {
				if err := os.WriteFile(filepath.Join(filepath.Dir(daemonLog), "cipherd.log"), log, 0o600); err != nil {
					t.Error(err)
				}
			}
		}
	})

	r.reportGrant = &statesResultGrant{input: json.NewEncoder(input), output: json.NewDecoder(readPipe), replies: readPipe, log: logs}
	var configured struct{ Broker, Origin string }
	if err := r.reportGrant.read(&configured, 5*time.Minute); err != nil {
		t.Fatalf("start the result grant fixture: %v", err)
	}
	if configured.Broker == "" || configured.Origin == "" {
		t.Fatal("the result grant fixture did not provide its broker URL and proof origin")
	}
	r.reportGrant.broker = configured.Broker
	r.reportGrant.daemonTokenFile = filepath.Join(dir, "daemon-token")
	r.dispatchEnv = append(r.dispatchEnv,
		"DISPATCH_AGENT_SECRETS_URL="+configured.Broker,
		"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE="+filepath.Join(dir, "account-token"),
		"DISPATCH_PROOF_ORIGINS="+configured.Origin,
	)
}

func (g *statesResultGrant) daemonIdentity(environ []string) []string {
	kept := slices.DeleteFunc(slices.Clone(environ), func(entry string) bool {
		return strings.HasPrefix(entry, "AGENT_SECRETS_")
	})
	return append(kept,
		"AGENT_SECRETS_URL="+g.broker,
		"AGENT_SECRETS_MACHINE_IDENTITY=kubernetes",
		"AGENT_SECRETS_MACHINE_TOKEN_FILE="+g.daemonTokenFile,
	)
}

func (g *statesResultGrant) read(value any, within time.Duration) error {
	if err := g.replies.SetReadDeadline(time.Now().Add(within)); err != nil {
		return err
	}
	if err := g.output.Decode(value); err != nil {
		return fmt.Errorf("read the result grant fixture: %w\n%s", err, g.log.String())
	}
	return nil
}

func (r *statesProof) postStatesReport(issue *statesIssue, pull statesPull, outcome string) time.Time {
	grant := r.reportGrant
	grant.nextRun++
	run := statesReportRun{
		id: grant.nextRun, checkRun: grant.nextRun + 1000, pull: pull,
		merge: issue.head("fixture-merge-" + pull.head), workflowSHA: issue.head("fixture-workflow"),
	}
	r.github.rememberReportRun(run)
	body := map[string]any{
		"repository": liveRepo, "commit": pull.head, "run_id": run.id, "run_attempt": 1, "run_kind": "pull_request",
		"tests": []any{map[string]any{
			"test_id": "//fixture:unit_test", "outcome": outcome,
			"checks": []any{map[string]any{"issue": issue.key, "block": "k3", "revision": issue.reportRevision}},
		}},
	}
	from := time.Now()
	if err := grant.input.Encode(map[string]any{
		"Dispatch": r.dispatch.base, "Ref": run.ref(), "SHA": run.merge, "WorkflowSHA": run.workflowSHA,
		"RunID": run.id, "CheckRunID": run.checkRun, "Report": body,
	}); err != nil {
		r.fail("post-report", "send the fixture run to the broker driver: %v", err)
	}
	var reply struct {
		Status    int
		Forwarded bool
		Body      string
	}
	if err := grant.read(&reply, time.Minute); err != nil {
		r.fail("post-report", "run %d attempt 1: %v", run.id, err)
	}
	if !reply.Forwarded || reply.Status != http.StatusCreated {
		r.fail("post-report", "run %d attempt 1 at %.12s: airlock forwarded=%t, HTTP %d: %s", run.id, pull.head, reply.Forwarded, reply.Status, reply.Body)
	}
	var accepted struct {
		ReportID int64             `json:"report_id"`
		Refused  []json.RawMessage `json:"refused"`
		Stale    []json.RawMessage `json:"stale"`
	}
	if err := json.Unmarshal([]byte(reply.Body), &accepted); err != nil || accepted.ReportID <= 0 || len(accepted.Refused) != 0 || len(accepted.Stale) != 0 {
		r.fail("post-report", "run %d attempt 1 did not accept k3: %s (%v)", run.id, reply.Body, err)
	}
	if !slices.ContainsFunc(r.github.since(from), func(read statesLoggedRequest) bool {
		return read.maker == statesMakerReportIdentity && read.path == run.attemptPath() && read.status == http.StatusOK
	}) {
		r.fail("report-identity", "the report was accepted without a GitHub read of run %d attempt 1", run.id)
	}
	r.note("POST test-reports accepted run %d attempt 1 at %.12s (%s) through the broker's airlock: %s", run.id, pull.head, outcome, reply.Body)
	return from
}
