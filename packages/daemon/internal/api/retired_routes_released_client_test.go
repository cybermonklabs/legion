//go:build e2e

// The retirement of the three status-write routes is a promise about binaries nobody can
// upgrade: a plugin released before the retirement keeps running in pods until its session ends.
// The serving-floor tests and TestTheRetiredRoutesAnswerGoneAndNameWhatToDoInstead read this
// checkout's own sources and its own route table, so neither can say what an already-released
// binary does. This
// test answers that with the released client itself: it extracts the source of the published
// legion-v35.2.2 release, serves the candidate daemon on a real port, and runs that client's own
// calls against it, the two retired ones and one it can still make, in one run against one
// daemon.
//
// It runs under the e2e tag because it needs bun and this checkout's git history, which the
// sandbox of //packages/daemon/internal/api:api_test has neither of:
//
//	LEGION_TEST_PG_DSN=... go test -tags e2e -v \
//	  -run TestTheReleasedV3522ClientMeetsTheRetiredRoutes ./internal/api/

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/hosttool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	// The released plugin this test holds the daemon to. Its client calls
	// POST /legion/v1/waves/release and POST /legion/v1/children/rerun, the two routes the
	// retirement takes away that a worker's plugin reaches.
	releasedClientTag    = "legion-v35.2.2"
	releasedClientCommit = "a1e28d8b4f2ccc2dbd8b499c16e89eaff108e5e7"

	releasedClientRoot  = "LEGION-208"
	releasedClientChild = "LEGION-209"

	releasedClientDriver = "testdata/retired-routes-released-client.ts"
)

// The two routes the released client reaches that this change retires. The third it retires,
// POST /legion/v1/issues/status, the released client names too, through its issueStatus call.
var retiredClientRoutes = []string{"/legion/v1/waves/release", "/legion/v1/children/rerun"}

// The same three in the order the census reads them out of the released client's source.
var retiredFromTheReleasedClient = []string{
	"/legion/v1/children/rerun",
	"/legion/v1/issues/status",
	"/legion/v1/waves/release",
}

type releasedSent struct {
	Method  string            `json:"method"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
	Body    *string           `json:"body"`
}

type releasedStep struct {
	Step           string          `json:"step"`
	OK             bool            `json:"ok"`
	Answer         json.RawMessage `json:"answer"`
	Error          string          `json:"error"`
	Status         *int            `json:"status"`
	Code           *string         `json:"code"`
	Detail         *string         `json:"detail"`
	RefusalShape   *bool           `json:"refusalShape"`
	RouteNotServed bool            `json:"routeNotServed"`
	Message        string          `json:"message"`
	Sent           *releasedSent   `json:"sent"`
}

// shownValue prints what a field the released client may not have carried holds.
func shownValue[T any](value *T) string {
	if value == nil {
		return "(none)"
	}
	return fmt.Sprint(*value)
}

func (s releasedStep) String() string {
	if s.OK {
		return fmt.Sprintf("%s answered %s", s.Step, s.Answer)
	}
	return fmt.Sprintf("%s threw %s: status %s, code %s, refusal shape %s, routeNotServed %t, message %q",
		s.Step, s.Error, shownValue(s.Status), shownValue(s.Code), shownValue(s.RefusalShape), s.RouteNotServed, s.Message)
}

type releasedRun struct {
	Methods int            `json:"methods"`
	Steps   []releasedStep `json:"steps"`
}

func (r releasedRun) step(t *testing.T, name string) releasedStep {
	t.Helper()
	for _, step := range r.Steps {
		if step.Step == name {
			return step
		}
	}
	t.Fatalf("the released client's run made no %s call; it made %d: %+v", name, len(r.Steps), r.Steps)
	return releasedStep{}
}

// deniedComplaints names everything that is not a retired route's refusal in what the released
// client saw. An empty answer means the daemon turned the released client away at that route with
// the 410 INFRA-3570's owner ruled on, carrying the replacement its operator is to use instead.
//
// This asserted the unknown route's bare 404 until the owner chose the 410: a released binary
// nobody can upgrade is exactly who the guidance is for, so the text reaching this client is the
// promise, not the status alone.
func deniedComplaints(step releasedStep, path string) []string {
	var complaints []string
	if step.OK {
		return []string{fmt.Sprintf("the call was answered, not refused: %s", step.Answer)}
	}
	if step.Error != "LegionDaemonApiError" {
		complaints = append(complaints, fmt.Sprintf("the client threw %s, want its own LegionDaemonApiError", step.Error))
	}
	if step.Status == nil || *step.Status != http.StatusGone {
		complaints = append(complaints, fmt.Sprintf("status %s, want 410", shownValue(step.Status)))
	}
	if step.Code == nil || *step.Code != "ROUTE_REMOVED" {
		complaints = append(complaints, fmt.Sprintf("the refusal carries code %s, want ROUTE_REMOVED", shownValue(step.Code)))
	}
	if !strings.Contains(step.Message, "dispatch ") && !strings.Contains(step.Message, "escalate") {
		complaints = append(complaints, fmt.Sprintf("the refusal this client read, %q, names neither a dispatch command nor escalate, so its operator is told nothing to do instead", step.Message))
	}
	if step.RefusalShape == nil || !*step.RefusalShape {
		complaints = append(complaints, fmt.Sprintf("refusalShape %s, want the daemon's refusal shape, which the client could read", shownValue(step.RefusalShape)))
	}
	if step.RouteNotServed {
		complaints = append(complaints, "the client's own routeNotServed() read this as an unserved route, which is what would swallow the guidance before an operator saw it")
	}
	if step.Sent == nil {
		complaints = append(complaints, "the driver recorded no request for this call")
		return complaints
	}
	if step.Sent.Method != http.MethodPost || !strings.HasSuffix(step.Sent.URL, path) {
		complaints = append(complaints, fmt.Sprintf("the client sent %s %s, want POST %s", step.Sent.Method, step.Sent.URL, path))
	}
	if step.Sent.Headers["Legion-Plugin-Contract"] == "" {
		complaints = append(complaints, fmt.Sprintf("the request carried no Legion-Plugin-Contract header: %v", step.Sent.Headers))
	}
	return complaints
}

// allowedComplaints names everything that is not the escalation landing: the client's own answer
// and the row the daemon wrote for it.
func allowedComplaints(step releasedStep, rows []string, reason string) []string {
	var complaints []string
	if !step.OK {
		complaints = append(complaints, fmt.Sprintf("the call was refused: %s", step))
	} else if strings.TrimSpace(string(step.Answer)) != "{}" {
		complaints = append(complaints, fmt.Sprintf("the call answered %s, want the empty object", step.Answer))
	}
	if len(rows) != 1 {
		complaints = append(complaints, fmt.Sprintf("the daemon wrote %d controller notices for it, want one: %v", len(rows), rows))
		return complaints
	}
	for _, want := range []string{string(record.ArchitectEscalationNotice), string(claim.RoleArchitect), reason} {
		if !strings.Contains(rows[0], want) {
			complaints = append(complaints, fmt.Sprintf("the row it wrote, %s, does not name %q", rows[0], want))
		}
	}
	return complaints
}

// oneDaemonComplaints names every call of a run that did not reach the daemon at base. An empty
// answer means the refused calls and the allowed one are one client's calls to one daemon, so
// nobody can say the allowed call was measured somewhere else.
func oneDaemonComplaints(run releasedRun, base string) []string {
	var complaints []string
	for _, step := range run.Steps {
		if step.Sent == nil {
			complaints = append(complaints, fmt.Sprintf("%s recorded no request", step.Step))
		} else if !strings.HasPrefix(step.Sent.URL, base+"/") {
			complaints = append(complaints, fmt.Sprintf("%s went to %s, not to %s", step.Step, step.Sent.URL, base))
		}
	}
	return complaints
}

func TestTheReleasedV3522ClientMeetsTheRetiredRoutes(t *testing.T) {
	t.Parallel()
	bun, err := hosttool.Path("bun")
	if err != nil {
		t.Fatalf("the released client is TypeScript and runs under bun: %v", err)
	}
	tree := releasedClientTree(t, bun)

	h := newHarness(t)
	seedTree(t, h, releasedClientRoot, releasedClientChild)
	architect := newLiveClaim(t, h, releasedClientRoot, claim.RoleArchitect)
	implementer := newLiveClaim(t, h, releasedClientRoot, claim.RoleImplementer)

	candidate := httptest.NewServer(h.handler)
	t.Cleanup(candidate.Close)
	t.Logf("the retirement candidate serves at %s, daemon API contract %d; the released client is %s at %s",
		candidate.URL, DaemonAPIVersion(), releasedClientTag, releasedClientCommit)

	const (
		proofRequest   = "7f8f1b64-2a0e-4b6a-9d55-0f1c2e3a4b5c"
		controlRequest = "1c0a9f2e-5b73-4e18-8a44-9d6f0e2b3c71"
		deniedRequest  = "3a5d7e91-6c24-4f0b-b8e3-2d1a7c4f9b05"
		proofReason    = "the released client asks the controller to look at " + releasedClientChild
	)

	before := noticesOn(t, h, releasedClientRoot)
	proof := runReleasedClient(t, bun, tree, candidate.URL, architect, proofRequest, proofReason)
	after := noticesOn(t, h, releasedClientRoot)
	for _, step := range proof.Steps {
		t.Logf("against the candidate, the released client's %s", step)
	}
	t.Logf("the released client it ran carries %d daemon calls", proof.Methods)

	for i, path := range retiredClientRoutes {
		name := []string{"waveRelease", "childRerun"}[i]
		step := proof.step(t, name)
		if complaints := deniedComplaints(step, path); len(complaints) != 0 {
			t.Errorf("the released client's %s against the candidate: %v\n%s", name, complaints, step)
		}
		if step.Sent != nil && step.Sent.Body != nil {
			t.Logf("the released client's %s sent POST %s %s", name, path, *step.Sent.Body)
		}
	}
	if grant := proof.step(t, "grant"); !grant.OK {
		t.Errorf("the released client could not mint the grant its own release_children and rerun_child mint first: %s", grant)
	}
	written := noticesAdded(before, after)
	if complaints := allowedComplaints(proof.step(t, "escalate"), written, proofReason); len(complaints) != 0 {
		t.Errorf("the released client's escalation against the candidate: %v", complaints)
	} else {
		t.Logf("the released client's escalation left %s holding one more controller notice: %s", releasedClientRoot, written[0])
	}
	if complaints := oneDaemonComplaints(proof, candidate.URL); len(complaints) != 0 {
		t.Errorf("the refused calls and the escalation did not all reach the candidate: %v", complaints)
	} else {
		t.Logf("all %d calls of that one run reached the one candidate at %s", len(proof.Steps), candidate.URL)
	}

	t.Run("control: a daemon that still serves the two routes", func(t *testing.T) {
		serving := httptest.NewServer(stillServingRetiredRoutes(h.handler))
		t.Cleanup(serving.Close)
		run := runReleasedClient(t, bun, tree, serving.URL, architect, controlRequest, proofReason)
		for i, path := range retiredClientRoutes {
			name := []string{"waveRelease", "childRerun"}[i]
			step := run.step(t, name)
			complaints := deniedComplaints(step, path)
			if len(complaints) == 0 {
				t.Fatalf("control: the retirement check passed against a daemon that still serves %s: %s", path, step)
			}
			t.Logf("control: against a daemon that still serves %s, the same check fails with %v\n  %s", path, complaints, step)
		}
		if complaints := oneDaemonComplaints(run, candidate.URL); len(complaints) == 0 {
			t.Fatalf("control: the one-daemon check passed on a run that never reached %s", candidate.URL)
		} else {
			t.Logf("control: a run against another daemon fails the one-daemon check with %v", complaints)
		}
	})

	t.Run("control: an escalation the candidate refuses", func(t *testing.T) {
		was := noticesOn(t, h, releasedClientRoot)
		run := runReleasedClient(t, bun, tree, candidate.URL, implementer, deniedRequest, proofReason)
		now := noticesOn(t, h, releasedClientRoot)
		step := run.step(t, "escalate")
		complaints := allowedComplaints(step, noticesAdded(was, now), proofReason)
		if len(complaints) == 0 {
			t.Fatalf("control: the state check passed on an escalation the daemon refused: %s", step)
		}
		t.Logf("control: an escalation the daemon refuses fails the same check with %v\n  %s", complaints, step)
	})

	// The two calls above answer what the candidate does with the retired routes. This answers
	// how much of the released client the candidate still serves at all: every route that client
	// names in its own source, read out of the extracted release, against the candidate's table.
	t.Run("the rest of the released client's surface", func(t *testing.T) {
		named := routesNamedBy(t, tree)
		if len(named) == 0 {
			t.Fatal("no route was read out of the released client's source, so this check counted nothing")
		}
		served := servedPaths()
		if len(served) == 0 {
			t.Fatal("the candidate's route table is empty, so this check compared nothing")
		}
		gone, kept := unservedRoutes(named, served)
		// The retirement leaves all three routes IN the table, answering 410 with their
		// replacement, so a census of the table finds nothing missing: what the change takes away
		// is the answer, not the registration. This asserted the three as absent while they were
		// unregistered, which is the contract the owner replaced.
		if len(gone) != 0 {
			t.Errorf("of the %d routes the released client names, the candidate serves none of %v; the retirement changes an answer to 410 and takes no route out of the table",
				len(named), gone)
		}
		for _, path := range retiredFromTheReleasedClient {
			if !served[path] {
				t.Errorf("the candidate's table does not carry %s; the retirement registers it to answer 410 rather than dropping it, which is what carries the guidance to a client nobody can upgrade", path)
			}
		}
		t.Logf("the released client names %d routes of its own; the candidate serves %d of them, with the %d retired ones answering 410 rather than leaving the table",
			len(named), len(kept), len(retiredFromTheReleasedClient))

		struck := maps.Clone(served)
		delete(struck, kept[0])
		if missed, _ := unservedRoutes(named, struck); len(missed) != len(gone)+1 {
			t.Fatalf("control: with %s struck out of the table the census names %v, want one more gone than %v: it cannot see a route leave",
				kept[0], missed, gone)
		} else {
			t.Logf("control: with %s struck out of the candidate's table the same census names %v", kept[0], missed)
		}
	})
}

// unservedRoutes splits the routes the released client names by whether the candidate serves
// them.
func unservedRoutes(named []string, served map[string]bool) (gone, kept []string) {
	for _, path := range named {
		if served[path] {
			kept = append(kept, path)
		} else {
			gone = append(gone, path)
		}
	}
	return gone, kept
}

var releasedClientPath = regexp.MustCompile(`"(/legion/v1/[A-Za-z0-9/_.-]*)"`)

// routesNamedBy answers the daemon routes the released client's own source names as whole paths,
// sorted and without repeats. It reads the extracted release, not this checkout and not a
// contract record, so what it counts is what the released binary can ask for. The client builds
// two more paths from an issue key, which this leaves out.
func routesNamedBy(t *testing.T, tree string) []string {
	t.Helper()
	source, err := os.ReadFile(filepath.Join(tree, "packages/pi-shared/src/daemon-client.ts"))
	if err != nil {
		t.Fatalf("read the released client: %v", err)
	}
	var named []string
	for _, found := range releasedClientPath.FindAllStringSubmatch(string(source), -1) {
		named = append(named, found[1])
	}
	slices.Sort(named)
	return slices.Compact(named)
}

// servedPaths answers the paths of the candidate's own route table, without their methods.
func servedPaths() map[string]bool {
	served := map[string]bool{}
	for _, route := range (&server{}).routes() {
		_, path, found := strings.Cut(route.pattern, " ")
		if found {
			served[path] = true
		}
	}
	return served
}

// stillServingRetiredRoutes answers the two retired routes itself and hands every other request
// to the candidate's own table. It serves the control: it is the daemon the released client met
// before the retirement, so a retirement check that cannot tell the two apart is worth nothing.
func stillServingRetiredRoutes(candidate http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/legion/v1/waves/release":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"released":["` + releasedClientChild + `"]}`))
		case "/legion/v1/children/rerun":
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"error":"the claim of ` + releasedClientChild + ` is retired","code":"CLAIM_RETIRED"}`))
		default:
			candidate.ServeHTTP(w, r)
		}
	})
}

func runReleasedClient(t *testing.T, bun, tree, daemon string, c liveClaim, requestID, reason string) releasedRun {
	t.Helper()
	request, err := json.Marshal(map[string]any{
		"tree": tree, "daemon": daemon, "pluginContract": DaemonAPIVersion(),
		"claim": map[string]any{
			"sessionID": c.session, "secret": c.secret, "tree": c.tree, "issue": c.issue,
		},
		"releaseIssues": []string{releasedClientChild},
		"rerunIssue":    releasedClientChild,
		"requestId":     requestID,
		"reason":        reason,
	})
	if err != nil {
		t.Fatal(err)
	}
	command := exec.CommandContext(testwait.Context(t), bun, releasedClientDriver)
	command.Env = append(os.Environ(), "RETIRED_ROUTES_CLIENT_REQUEST="+string(request))
	var stderr strings.Builder
	command.Stderr = &stderr
	out, err := command.Output()
	if err != nil {
		t.Fatalf("run the released client at %s: %v\nstdout %s\nstderr %s", tree, err, out, stderr.String())
	}
	var last string
	for _, line := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "{") {
			last = strings.TrimSpace(line)
		}
	}
	var run releasedRun
	if err := json.Unmarshal([]byte(last), &run); err != nil {
		t.Fatalf("read what the released client printed, %q: %v\nstderr %s", out, err, stderr.String())
	}
	if len(run.Steps) == 0 {
		t.Fatalf("the released client made no call at all: %q (stderr %s)", out, stderr.String())
	}
	return run
}

// releasedClientTree writes the published release's own source where bun can load it: the tag's
// packages, each @legion name pointing at the tag's own copy rather than at this checkout's, and
// the zod the tag pins.
func releasedClientTree(t *testing.T, bun string) string {
	t.Helper()
	root := strings.TrimSpace(releasedClientGit(t, ".", "rev-parse", "--show-toplevel"))
	commit := strings.TrimSpace(releasedClientGit(t, root, "rev-list", "-n", "1", releasedClientTag+"^{commit}"))
	if commit != releasedClientCommit {
		t.Fatalf("%s is commit %s in %s, not the released %s this proof names; fetch the tag or correct the pin",
			releasedClientTag, commit, root, releasedClientCommit)
	}
	tree := filepath.Join(t.TempDir(), "released")
	if err := os.MkdirAll(tree, 0o755); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(t.TempDir(), "released.tar")
	releasedClientGit(t, root, "archive", "--format=tar", "-o", archive, commit,
		"packages/contracts", "packages/envoy-client", "packages/pi-shared")
	if out, err := exec.CommandContext(testwait.Context(t), "tar", "-xf", archive, "-C", tree).CombinedOutput(); err != nil {
		t.Fatalf("extract %s of %s: %v\n%s", releasedClientTag, commit, err, out)
	}

	client := filepath.Join(tree, "packages/pi-shared/src/daemon-client.ts")
	source, err := os.ReadFile(client)
	if err != nil {
		t.Fatalf("read the released client: %v", err)
	}
	for _, path := range retiredClientRoutes {
		if !strings.Contains(string(source), path) {
			t.Fatalf("the client at %s does not call %s, so running it says nothing about that route's retirement",
				releasedClientTag, path)
		}
	}

	modules := filepath.Join(tree, "node_modules")
	if err := os.MkdirAll(filepath.Join(modules, "@legion"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"contracts", "envoy-client", "pi-shared"} {
		if err := os.Symlink(filepath.Join(tree, "packages", name), filepath.Join(modules, "@legion", name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(releasedClientZod(t, bun, tree), filepath.Join(modules, "zod")); err != nil {
		t.Fatal(err)
	}
	t.Logf("the released client of %s (%s) runs from %s", releasedClientTag, commit, tree)
	return tree
}

// releasedClientZod installs the zod the release pins, the one runtime dependency its schemas
// have, and answers where it landed.
func releasedClientZod(t *testing.T, bun, tree string) string {
	t.Helper()
	var manifest struct {
		Dependencies map[string]string `json:"dependencies"`
	}
	raw, err := os.ReadFile(filepath.Join(tree, "packages/contracts/package.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatal(err)
	}
	pinned := manifest.Dependencies["zod"]
	if pinned == "" {
		t.Fatalf("the contracts of %s pin no zod: %v", releasedClientTag, manifest.Dependencies)
	}
	home := filepath.Join(t.TempDir(), "zod-home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "package.json"),
		[]byte(`{"name":"released-client-zod","private":true,"dependencies":{"zod":"`+pinned+`"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	install := exec.CommandContext(testwait.Context(t), bun, "install", "--no-summary")
	install.Dir = home
	if out, err := install.CombinedOutput(); err != nil {
		t.Fatalf("install zod %s, which %s pins: %v\n%s", pinned, releasedClientTag, err, out)
	}
	installed := filepath.Join(home, "node_modules/zod")
	raw, err = os.ReadFile(filepath.Join(installed, "package.json"))
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.Version != pinned {
		t.Fatalf("zod %s was installed for the released client, which pins %s", got.Version, pinned)
	}
	return installed
}

func releasedClientGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	command := exec.CommandContext(testwait.Context(t), "git", append([]string{"-C", dir}, args...)...)
	var stderr strings.Builder
	command.Stderr = &stderr
	out, err := command.Output()
	if err != nil {
		t.Fatalf("git %s in %s: %v\n%s", strings.Join(args, " "), dir, err, stderr.String())
	}
	return string(out)
}

// noticesOn answers the controller notices the daemon holds for an issue, newest last.
func noticesOn(t *testing.T, h *harness, issue string) []string {
	t.Helper()
	rows, err := h.store.Pool().Query(context.Background(),
		`select id || ' ' || payload::text from outbox where issue = $1 and kind = $2 order by id`,
		issue, string(record.OutboxKindControllerNotice))
	if err != nil {
		t.Fatalf("read the controller notices of %s: %v", issue, err)
	}
	defer rows.Close()
	var notices []string
	for rows.Next() {
		var notice string
		if err := rows.Scan(&notice); err != nil {
			t.Fatalf("read a controller notice of %s: %v", issue, err)
		}
		notices = append(notices, notice)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the controller notices of %s: %v", issue, err)
	}
	return notices
}

func noticesAdded(before, after []string) []string {
	held := make(map[string]bool, len(before))
	for _, row := range before {
		held[row] = true
	}
	var fresh []string
	for _, row := range after {
		if !held[row] {
			fresh = append(fresh, row)
		}
	}
	return fresh
}
