//go:build e2e

package daemon

import (
	"encoding/json"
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

func TestStepRecordsReadLive(t *testing.T) {
	// Not parallel: the composed review case sets its evidence directory for subprocesses.
	dir := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	if dir == "" {
		dir = t.TempDir()
	}
	t.Setenv("LEGION_E2E_COMPOSED_EVIDENCE", dir)
	composedReviewPassSecond(t, "step-records-read-by-issue", true, true, (*composedOutside).readStepsByIssue)
}

// stepReaderGitHub answers the GitHub reads of the step-record read's daemon that the shared
// stand-in does not serve: the rate reading's list of the installation's repositories, and the
// workflow files of the CI results lane, which the fixture repositories do not have.
func stepReaderGitHub(w http.ResponseWriter, req *http.Request) bool {
	if req.Method != http.MethodGet {
		return false
	}
	switch req.URL.Path {
	case "/installation/repositories":
		_ = json.NewEncoder(w).Encode(map[string]any{
			"total_count": 1, "repositories": []map[string]string{{"full_name": composedSourceRepo}},
		})
		return true
	case "/repos/" + composedSourceRepo + "/actions/workflows/.github/workflows/ci-results.yaml",
		"/repos/" + composedSourceRepo + "/actions/workflows/.github/workflows/ci-results-push.yaml",
		"/repos/example-org/contributor/actions/workflows/.github/workflows/ci-results.yaml",
		"/repos/example-org/contributor/actions/workflows/.github/workflows/ci-results-push.yaml":
		http.NotFound(w, req)
		return true
	}
	return false
}

const stepRecordsReaderSession = "ses_step_records_reader"

type stepRecordsLive struct {
	*stepRecordsRig
	root    string
	cliHome string
	reader  string
}

func (f *composedOutside) readStepsByIssue(issue string) {
	t := f.t
	t.Helper()
	if got := f.home.issue(issue).Status; got != "done" {
		t.Fatalf("the reviewed issue's status is %q, want done", got)
	}
	token := f.home.mintPersonalToken("step-records-reader", "person")
	shell := cliShell{t: t, dir: t.TempDir(), session: stepRecordsReaderSession, base: f.board.base, token: token}
	out, code := runStepRecordsCLI(shell, liveCLICheckout(t), "steps", "--issue", issue)
	if code != 0 {
		t.Fatalf("dispatch steps --issue %s as the person exited %d:\n%s", issue, code, out)
	}
	printed, err := parseSteps(issue, out)
	if err != nil {
		t.Fatalf("read step records for %s:\n%s\n%v", issue, out, err)
	}
	var reviews []stepLine
	for _, row := range printed.lines {
		if row.task == "review" && row.role == "reviewer" && row.kind == "step" {
			reviews = append(reviews, row)
		}
	}
	for i, result := range []string{"failed", "passed"} {
		attempt := i + 1
		if len(reviews) <= i || reviews[i].attempt != attempt || reviews[i].result != result ||
			!printedMoment(reviews[i].started) || !printedMoment(reviews[i].ended) {
			t.Fatalf("dispatch steps --issue %s: missing ended review attempt %d (%s):\n%s", issue, attempt, result, out)
		}
	}
	if len(reviews) != 2 {
		t.Fatalf("dispatch steps --issue %s printed %d reviews, want exactly 2:\n%s", issue, len(reviews), out)
	}
	t.Logf("dispatch steps --issue %s as the person:\n%s", issue, out)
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
	// Accept both proof messages until #11599 lands and leaves one wording.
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
