//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/steprecord"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// Not parallel: the composed review case sets its evidence directory for subprocesses.
func TestStepRecordsLive(t *testing.T) {
	t.Run("writer-refused", func(t *testing.T) {
		t.Parallel()
		l := &stepRecordsLive{stepRecordsRig: newHistoricalStepReader(t)}
		l.writerRefused()
	})
	t.Run("read-by-issue", func(t *testing.T) {
		t.Setenv("LEGION_E2E_COMPOSED_EVIDENCE", t.TempDir())
		composedReviewPassCIOKAfterMerge(t)
	})
	t.Run("actual-launch-profiles", func(t *testing.T) {
		t.Parallel()
		actualLaunchProfiles(t)
	})
}

func actualLaunchProfiles(t *testing.T) {
	t.Helper()
	proof := newLiveProofOn(t, workflowNATS(t))
	r := startOnDispatchWith(t, proof, "SR", "Live step records")
	issue := r.createIssue("Retained planning run", "in_progress", []string{"legion"})
	r.seedIssues([]dispatchSeed{{key: issue, phase: phase.Planning, role: claim.RolePlanner}})
	r.cfg.DispatchTokenFile = ""
	r.boot()

	const session = "ses_step_profile_planner"
	planner := r.claimant(claim.RolePlanner, issue, session)
	planner.awaitPrompt()
	launch := r.awaitClaimantLaunch(planner.token, planner.generation-1)
	profile := launch.RoleProfile()
	if profile != "rebuilt" {
		t.Fatalf("the running planner's launch profile is %q, want rebuilt", profile)
	}
	steps := &stepRecordsRig{liveProof: r.liveProof, dispatch: r.dispatch.scratchDispatch, walkIssue: walkIssue{key: issue}}
	if rows := steps.launchRows(planner.token); !slices.Contains(rows, launchAt(planner.generation, profile)) {
		t.Fatalf("planner launch %d on profile %q is absent from its actual launch rows %v", planner.generation, profile, rows)
	}
	body := r.smallBody(issue, "plan", "finished planning")
	if status, refusal := planner.complete(api.HandoffCompleteRequest{Summary: "finished planning", Report: string(body)}); status != http.StatusOK {
		t.Fatalf("complete the retained planning step: HTTP %d %+v", status, refusal)
	}
	planner.endTurn()
	r.waitPhase(issue, phase.Implementing)

	var planning stepRecordRead
	steps.waitSteps("the completed planning step", func(read stepRecordsRead) error {
		planning = read.find("step", 1, 1)
		if planning.ID == "" || planning.EndedAt == nil {
			return fmt.Errorf("no ended planning step")
		}
		return nil
	})
	if planning.Role != "planner" || planning.Result != "passed" || planning.Session != session || planning.Agent != string(planner.token) {
		t.Fatalf("the completed planning record %+v does not name planner %s in session %s with result passed", planning, planner.token, session)
	}
	if planning.Profile != profile {
		t.Fatalf("the planning step recorded launch profile %q, want its actual launch profile %q", planning.Profile, profile)
	}
	t.Logf("Dispatch recorded %s for %s launch %d on profile %q", planning.ID, issue, planner.generation, planning.Profile)
}

const stepRecordsReaderSession = "ses_step_records_reader"

type stepRecordsLive struct {
	*stepRecordsRig
	root    string
	cliHome string
	reader  string
}

func (l *stepRecordsLive) mintReader(name string) {
	l.t.Helper()
	var minted struct {
		Token string `json:"token"`
	}
	l.person(http.MethodPost, "/api/v1/me/agent-tokens", map[string]string{"name": name}, http.StatusCreated, &minted)
	if minted.Token == "" {
		l.t.Fatal("Dispatch minted the person a personal token with no plaintext")
	}
	l.reader = minted.Token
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
	daemon := dispatch.DaemonSession(l.cfg.Project)
	for _, actor := range []string{"ses_step_agent", daemon} {
		status, answer := l.putStep(&http.Client{}, id, write(actor))
		if status != http.StatusForbidden || refusalCode(answer) != steprecord.CodeWriter {
			t.Fatalf("PUT /api/v1/issues/%s/steps/%s as %s = %d %s, want 403 %s", l.key, id, actor, status, answer, steprecord.CodeWriter)
		}
		if actor == daemon && (!strings.Contains(string(answer), daemon) || !strings.Contains(string(answer), "proves that session")) {
			t.Fatalf("the shared credential as %s received %s, want the refusal to name the daemon session and require proof", daemon, answer)
		}
		if read, err := l.readSteps(); err != nil || l.holdsID(read, id) {
			t.Fatalf("after the refused write as %s the steps of %s read %v (%v), want no record %s", actor, l.key, read, err, id)
		}
		l.note("shared bearer as %s: %d %s; the read holds no record %s", actor, status, strings.TrimSpace(string(answer)), id)
	}
	proved := &http.Client{Transport: signedScratchDaemonTransport(t, l.cfg.Project, nil)}
	status, answer := l.putStep(proved, id, write(daemon))
	if status != http.StatusOK {
		t.Fatalf("the same PUT with proof of %s = %d %s, want 200", daemon, status, answer)
	}
	if read, err := l.readSteps(); err != nil || !l.holdsID(read, id) {
		t.Fatalf("after the proven daemon's write the steps of %s read %v (%v), want record %s", l.key, read, err, id)
	}
	l.note("the same PUT with proof of %s: %d; the read holds record %s", daemon, status, id)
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

func (l *stepRecordsLive) putStep(client *http.Client, id string, body any) (int, []byte) {
	l.t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		l.t.Fatal(err)
	}
	path := "/api/v1/issues/" + l.key + "/steps/" + id
	request, err := http.NewRequestWithContext(l.t.Context(), http.MethodPut, l.dispatch.base+path, bytes.NewReader(encoded))
	if err != nil {
		l.t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+l.dispatch.token)
	response, err := client.Do(request)
	if err != nil {
		l.t.Fatalf("PUT %s: %v", path, err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		l.t.Fatalf("read PUT %s: %v", path, err)
	}
	return response.StatusCode, answer
}

func (l *stepRecordsLive) holdsID(read stepRecordsRead, id string) bool {
	for _, record := range read.records() {
		if record.ID == id {
			return true
		}
	}
	return false
}
