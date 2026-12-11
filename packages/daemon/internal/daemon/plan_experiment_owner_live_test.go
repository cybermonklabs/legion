//go:build e2e

package daemon

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

const (
	ownerAloneHead    = "c0ffee0123456789abcdef0123456789abcdef04"
	ownerAlonePull    = 4
	ownerAloneSummary = "Built the onboarding email."
)

func (l *experimentLive) reboot(variant string) {
	l.t.Helper()
	l.r.d.stop()
	rebindHeldPorts(l.t, &l.r.cfg)
	l.declare(variant)
	l.r.boot()
}

func (l *experimentLive) ownerAlone() {
	opened := &openPull{}
	l.r.github = experimentGitHub(l.t, opened)
	l.reboot("c")
	created := l.r.create(asSession, "Onboarding emails welcome newcomers", map[string]any{"labels": []string{"legion"}})
	issue := experimentIssue{scratchIssue: created, grant: l.r.admit(created.Key)}
	document := l.writePlan(issue.Key)
	refusal := intake.PlanNotTaken(issue.Key, record.Assignment{Experiment: "planning", Variant: "c", Plan: string(config.PlanGroupOwnerAlone)})
	want := planAnswer{status: refusal.Status, failure: api.Failure{Code: refusal.Code, Error: refusal.Message}}
	for send := 1; send <= 2; send++ {
		if answer := l.r.givePlan(issue.Key, document, issue.grant); answer != want {
			l.t.Fatalf("send %d of owner-alone plan = %+v, want %+v", send, answer, want)
		}
		l.note("owner-alone register_plan send %d answered %d %s", send, want.status, want.failure.Code)
	}
	ran := l.firstStep(issue)
	if ran.firstStep != phase.Implementing || ran.source != record.PlanSourceDefault || ran.variant != "c" || ran.plan != string(config.PlanGroupOwnerAlone) || !slices.Equal(ran.tasks, ownerAloneTasks) {
		l.t.Fatalf("owner-alone first step = %+v, want source default with %q", ran, ownerAloneTasks)
	}
	l.givenToItsOwner(issue.Key, ownerAloneStep, phase.Implementing)
	opened.open(claim.IssueBranch(issue.Key), ownerAlonePull, ownerAloneHead)
	written := l.writeHandoff(issue.Key)
	l.reportOwnersRun(issue, ownerAloneStep, phase.Implementing, api.CompleteStepRequest{Summary: ownerAloneSummary, Commit: ownerAloneHead, HandoffID: written.id, HandoffVersion: written.version})
	if at := l.r.record(issue.Key).Phase; at != phase.Merging {
		l.t.Fatalf("after implementation %s stands in %s, want merging with its retro beside it", issue.Key, at)
	}
	l.givenToItsOwner(issue.Key, ownerAloneRetro, phase.Retro)
	rating, reason := 4, "One step of the owner's own fit the whole of this work."
	l.reportOwnersRun(issue, ownerAloneRetro, phase.Retro, api.CompleteStepRequest{Summary: "Rated the plan of one step.", PlanRating: &rating, PlanReason: &reason})
	if at := l.r.record(issue.Key).Phase; at != phase.Merging {
		l.t.Fatalf("after rated retro %s stands in %s, want merging", issue.Key, at)
	}
	l.ownerApp(issue.Key, claim.RoleArchitect, appauth.Review)
	const counted = "planning: 4 issues — 2 a (on), 1 b (on), 1 c (on)"
	if state := l.legionState(); !slices.Contains(strings.Split(state, "\n"), counted) {
		l.t.Fatalf("third boot did not preserve a/b and draw c: %s", state)
	}
	var state api.State
	if err := json.Unmarshal([]byte(l.legionState("--json")), &state); err != nil {
		l.t.Fatal(err)
	}
	assignments := state.Issues[issue.Key].Assignments
	at := slices.IndexFunc(assignments, func(a api.AssignmentView) bool { return a.Experiment == "planning" })
	if at < 0 || assignments[at].Variant != "c" || assignments[at].Mode != string(config.ExperimentOn) || assignments[at].DrawnAt == nil || assignments[at].Plan != string(config.PlanGroupOwnerAlone) {
		l.t.Fatalf("fourth issue assignment = %+v", assignments)
	}
	l.note("third boot preserves a/b, draws c/owner-alone, and accepts both actual owner-run reports")
}

func (l *experimentLive) givenToItsOwner(key string, place record.StepPlace, at phase.Phase) {
	l.t.Helper()
	work := l.r.readOwnersWork(key, place)
	if err := givenToTheOwner(key, work, l.r.architectToken(key), at); err != nil {
		l.t.Fatal(err)
	}
	l.ownerApp(key, claim.RoleImplementer, appauth.Implement)
	l.note("%s %+v runs under its owner's actual stored run %+v with no queued or launched implementer", key, place, work.run.Ref)
}

func (l *experimentLive) ownerApp(key string, wantRole claim.Role, wantApp appauth.AppRole) {
	l.t.Helper()
	owner := l.r.architectToken(key)
	role, err := runtime.SlotRole(l.t.Context(), ownerActsAs(l.r.pool, record.NewStore()), owner, claim.RoleArchitect)
	if err != nil {
		l.t.Fatalf("read the production slot role of %s: %v", owner, err)
	}
	app, err := appauth.AppRoleFor(role, nil, appauth.Planned{})
	if err != nil || role != wantRole || app != wantApp {
		l.t.Fatalf("%s selects role %s and App %s, %v, want %s and %s", owner, role, app, err, wantRole, wantApp)
	}
	l.note("%s production slot selector uses role %s and App %s", key, role, app)
}

func (l *experimentLive) writeHandoff(key string) handoffWritten {
	l.t.Helper()
	architect := l.r.architect(key)
	file := filepath.Join(l.cliHome, "implement-"+key+".json")
	body := fmt.Sprintf("{\"schemaVersion\":1,\"phase\":\"implement\",\"issue\":%q,\"summary\":%q,\"head\":%q}\n", key, ownerAloneSummary, ownerAloneHead)
	if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
		l.t.Fatal(err)
	}
	shell := cliShell{t: l.t, dir: l.cliHome, session: architect.session, base: l.r.baseURL, token: scratchAgentToken}
	ran, code := shell.bun(nil, dispatchCLI(l.root), "handoff-write", "--issue", key, "--phase", "implement", "--body-file", file)
	written := parseWritten(l.t, string(ran.stdout)+string(ran.stderr), code)
	l.note("real handoff-write as %s: %s", architect.session, written.line)
	return written
}

func (l *experimentLive) reportOwnersRun(issue experimentIssue, place record.StepPlace, at phase.Phase, report api.CompleteStepRequest) {
	l.t.Helper()
	var told *record.NoticeStep
	for _, notice := range noticesOfKind(l.t, l.r.pool, issue.Key, record.OwnerStepNotice) {
		if notice.OwnerStep != nil && notice.OwnerStep.StepPlace() == place && notice.Phase == at {
			told = notice.OwnerStep
		}
	}
	if told == nil {
		l.t.Fatalf("no shown owner-step identifies %+v of %s", place, issue.Key)
	}
	step, run := told.Place, told.Starts
	report.GrantID, report.Issue, report.Step, report.Task, report.Run = issue.grant(), issue.Key, &step, told.Task, &run
	status, body := l.r.d.request(http.MethodPost, "/legion/v1/steps/complete", report, false)
	if status != http.StatusOK {
		l.t.Fatalf("complete_step %s/%s/%d/%d = %d %s", issue.Key, told.Task, step, run, status, body)
	}
	l.note("public complete_step %s/%s/%d/%d answered 200", issue.Key, told.Task, step, run)
}

type openPull struct {
	mu     sync.Mutex
	branch string
	number int
	head   string
	at     time.Time
}

func (p *openPull) open(branch string, number int, head string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.branch, p.number, p.head, p.at = branch, number, head, time.Now().UTC()
}
func (p *openPull) listing(request *http.Request) (string, bool) {
	rest, isRepository := strings.CutPrefix(request.URL.Path, "/repos/")
	parts := strings.Split(rest, "/")
	_, branch, _ := strings.Cut(request.URL.Query().Get("head"), ":")
	p.mu.Lock()
	defer p.mu.Unlock()
	if request.Method != http.MethodGet || !isRepository || len(parts) != 3 || parts[2] != "pulls" || p.branch == "" || branch != p.branch {
		return "", false
	}
	repository := parts[0] + "/" + parts[1]
	return fmt.Sprintf(`[{"number":%d,"state":"open","html_url":"https://github.com/%s/pull/%d","head":{"ref":%q,"sha":%q,"repo":{"full_name":%q}},"base":{"ref":"main","repo":{"full_name":%q}},"updated_at":%q}]`, p.number, repository, p.number, p.branch, p.head, repository, repository, p.at.Format(time.RFC3339)), true
}
func experimentGitHub(t *testing.T, opened *openPull) string {
	t.Helper()
	standIn := blockersGitHubHandler(t)
	return githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if listed, ok := opened.listing(r); ok {
			_, _ = io.WriteString(w, listed)
			return
		}
		standIn(w, r)
	}})
}
