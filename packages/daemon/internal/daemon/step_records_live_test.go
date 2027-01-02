//go:build e2e

package daemon

import (
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/steprecord"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

func TestStepRecordsWriterLive(t *testing.T) {
	t.Parallel()
	l := &stepRecordsLive{stepRecordsRig: newHistoricalStepReader(t)}
	l.writerRefused()
}

const stepRecordsReaderSession = "ses_step_records_reader"

type stepRecordsLive struct {
	*stepRecordsRig
	root    string
	cliHome string
	reader  string
}

func (l *stepRecordsLive) writerRefused() {
	t := l.t
	id := uuid.NewString()
	startedAt := time.Now().UTC().Format(time.RFC3339)
	write := func(actor string) map[string]any {
		return map[string]any{
			"actor": map[string]string{"kind": "session", "id": actor}, "task": "default", "step": 1, "kind": "step",
			"role": "planner", "type": "planning", "agent": string(l.token(claim.RolePlanner)), "generation": 1,
			"started_at": startedAt,
		}
	}
	const agent = "ses_step_agent"
	daemon := dispatch.DaemonSession(l.cfg.Project)
	path := "/api/v1/issues/" + l.key + "/steps/" + id
	status, answer := dispatchAnswerWith(t, l.dispatch.base, http.MethodPut, path, write(agent), bearing(l.dispatch.token))
	if status != http.StatusForbidden || refusalCode(answer) != steprecord.CodeWriter {
		t.Fatalf("PUT %s as %s = %d %s, want 403 %s", path, agent, status, answer, steprecord.CodeWriter)
	}
	message := string(answer)
	explainsProof := strings.Contains(message, "proves that session") ||
		strings.Contains(message, "the credential must prove the daemon session")
	if !strings.Contains(message, daemon) || !explainsProof {
		t.Fatalf("the step writer refusal %s must name %s and explain the daemon proof", answer, daemon)
	}
	if read, err := l.readSteps(); err != nil || l.holdsID(read, id) {
		t.Fatalf("after the refused write as %s the steps of %s read %v (%v), want no record %s", agent, l.key, read, err, id)
	}
	t.Logf("shared bearer as %s: %d %s and no stored record", agent, status, strings.TrimSpace(string(answer)))

	proved := &http.Client{Transport: signedScratchDaemonTransport(t, l.cfg.Project, nil)}
	status, answer = dispatchAnswerWithClient(t, proved, l.dispatch.base, http.MethodPut, path, write(daemon), func(*http.Request) {})
	if status != http.StatusOK {
		t.Fatalf("PUT %s with proof of %s = %d %s, want 200", path, daemon, status, answer)
	}
	if read, err := l.readSteps(); err != nil || !l.holdsID(read, id) {
		t.Fatalf("after the proven daemon's write the steps of %s read %v (%v), want record %s", l.key, read, err, id)
	}
	t.Logf("proved daemon %s: %d and stored record %s", daemon, status, id)
}

func (l *stepRecordsLive) steps() (string, int) {
	l.t.Helper()
	return l.cli("steps", "--issue", l.key)
}

func (l *stepRecordsLive) cli(args ...string) (string, int) {
	l.t.Helper()
	return runStepRecordsCLI(l.personsShell(), l.root, args...)
}

func runStepRecordsCLI(shell cliShell, root string, args ...string) (string, int) {
	shell.t.Helper()
	program := dispatchCLI(root)
	if os.Getenv("LEGION_TEST_STEP_RECORDS_CLI") != "" {
		program = dispatchBrokerBundle(shell.t, "LEGION_TEST_STEP_RECORDS_CLI")
	}
	out, code := shell.bun(nil, program, args...)
	return string(out.stdout) + string(out.stderr), code
}

func (l *stepRecordsLive) personsShell() cliShell {
	return cliShell{t: l.t, dir: l.cliHome, session: stepRecordsReaderSession, base: l.dispatch.base, token: l.reader}
}

func (l *stepRecordsLive) holdsID(read stepRecordsRead, id string) bool {
	for _, record := range read.records() {
		if record.ID == id {
			return true
		}
	}
	return false
}
