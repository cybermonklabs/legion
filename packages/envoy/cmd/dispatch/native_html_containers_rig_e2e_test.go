//go:build e2e

package main

// The rig of TestNativeHTMLContainers (native_html_containers_e2e_test.go): the builds the run is
// given, the database and the processes of each leg, the document peer that writes through a real
// room, the reads the run keeps as evidence, the trees it expects, and the assertions that judge
// each read. scripts/e2e/native-html-containers.sh builds the binaries and runs the test;
// scripts/e2e/docs/native-html-containers.md says what each line proves.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The mode and the evidence directory the driver hands the test.
const (
	nhcModeEnv     = "NATIVE_HTML_E2E_MODE"
	nhcEvidenceEnv = "NATIVE_HTML_E2E_OUT"
)

// nhcRoles are the builds a run can be given, in the order the manifest lists them: each role's
// name and the stem of its two variables, <stem>_COMMIT (the full commit id) and <stem>_BIN (the
// envoy-dispatch the driver built from that commit's archive).
var nhcRoles = []struct{ name, stem string }{
	{"output", "NATIVE_HTML_E2E_OUTPUT"},
	{"control", "NATIVE_HTML_E2E_CONTROL"},
	{"preparation", "NATIVE_HTML_E2E_PREPARATION"},
	{"pre-preparation", "NATIVE_HTML_E2E_PRE_PREPARATION"},
	{"legacy-producer", "NATIVE_HTML_E2E_LEGACY_PRODUCER"},
}

// nhcSigningKey is the one DISPATCH_SIGNING_KEY every process of the run carries: a process whose
// key a live peer does not share refuses to start, and two builds serve one database at once in
// the rollout legs.
const nhcSigningKey = "native-html-containers-signing-key"

// nhcStepBound bounds each wait of a step, so a step that never completes fails its own leg within
// minutes instead of holding every leg to the test binary's deadline.
const nhcStepBound = 2 * time.Minute

// nhcCompactPairs is how many type-and-undo pairs, each keystroke stored in a row of its own, case
// A writes past an approved version's cursor: their 18 rows pass the compaction queue's rule of 16
// rows older than compactTail (docs' compactMinRows), so the running process folds them, past the
// cursor, once they come of age. nhcCompactBound bounds that wait: compactTail, two minutes, and
// the queue's own scheduling.
const (
	nhcCompactPairs = 9
	nhcCompactBound = 6 * time.Minute
)

var nhcFullCommit = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

// nhcBuild is one build of the run as the manifest records it.
type nhcBuild struct {
	Role         string `json:"role"`
	Commit       string `json:"commit"`
	Binary       string `json:"binary"`
	BinarySHA256 string `json:"binary_sha256"`
	// HealthCommits is every commit a process of the build served on /healthz.
	HealthCommits []string `json:"healthz_commits"`
	// Legacy marks the legacy producer, a build from before the inherited listen socket and the
	// commit stamp: it binds its own port and serves no commit on /healthz.
	Legacy bool `json:"legacy"`
}

// nhcRun is the run's builds, its evidence directory and the lines it has written.
type nhcRun struct {
	evidence string
	mode     string
	builds   map[string]*nhcBuild
	// unbuilt is, for the legacy producer the driver could not build, its commit and why, which
	// every row that needs it fails on (<stem>_UNBUILT).
	unbuilt map[string]string
	answers atomic.Int64
	mu      sync.Mutex
	checks  *os.File
}

// newNHCRun reads the driver's variables and refuses the run, naming each input it lacks, before
// any process starts.
func newNHCRun(t *testing.T) *nhcRun {
	t.Helper()
	run := &nhcRun{evidence: os.Getenv(nhcEvidenceEnv), mode: os.Getenv(nhcModeEnv), builds: map[string]*nhcBuild{}, unbuilt: map[string]string{}}
	var problems []string
	switch run.mode {
	case "service", "rollout", "all":
	default:
		problems = append(problems, fmt.Sprintf("%s=%q names no mode: service, rollout or all", nhcModeEnv, run.mode))
	}
	if run.evidence == "" {
		problems = append(problems, nhcEvidenceEnv+" is required: the directory the run keeps its evidence in")
	}
	for _, role := range nhcRoles {
		commit, binary := os.Getenv(role.stem+"_COMMIT"), os.Getenv(role.stem+"_BIN")
		if commit == "" && binary == "" {
			if role.name == "output" || role.name == "control" {
				problems = append(problems, fmt.Sprintf("%s_COMMIT and %s_BIN are required: the %s build", role.stem, role.stem, role.name))
			}
			continue
		}
		if why := os.Getenv(role.stem + "_UNBUILT"); why != "" && binary == "" {
			run.unbuilt[role.name] = fmt.Sprintf("the %s %s %s", role.name, commit, why)
			continue
		}
		if !nhcFullCommit.MatchString(commit) {
			problems = append(problems, fmt.Sprintf("%s_COMMIT=%q is no full commit id", role.stem, commit))
		}
		sum, err := nhcFileSHA256(binary)
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s_BIN=%q: %v", role.stem, binary, err))
		}
		run.builds[role.name] = &nhcBuild{Role: role.name, Commit: commit, Binary: binary, BinarySHA256: sum, Legacy: role.name == "legacy-producer"}
	}
	if len(problems) > 0 {
		t.Fatalf("could not run:\n%s", strings.Join(problems, "\n"))
	}
	for _, dir := range []string{"answers", "processes", "rows"} {
		if err := os.MkdirAll(filepath.Join(run.evidence, dir), 0o755); err != nil {
			t.Fatalf("could not run: make the evidence directory: %v", err)
		}
	}
	file, err := os.OpenFile(filepath.Join(run.evidence, "checks.txt"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatalf("could not run: open the evidence's checks.txt: %v", err)
	}
	run.checks = file
	t.Cleanup(func() {
		run.keepManifest(t)
		if err := file.Close(); err != nil {
			t.Errorf("close checks.txt: %v", err)
		}
	})
	return run
}

// nhcFileSHA256 is the hex SHA-256 of the file at path.
func nhcFileSHA256(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

// keepManifest writes builds.json and one line for each build a process of the run started: its
// commit, its binary's SHA-256 and the commits its processes served on /healthz, each of which must
// be the commit the binary was built from.
func (run *nhcRun) keepManifest(t *testing.T) {
	t.Helper()
	var builds []*nhcBuild
	for _, role := range nhcRoles {
		if build := run.builds[role.name]; build != nil {
			builds = append(builds, build)
		}
	}
	manifest, err := json.MarshalIndent(builds, "", "  ")
	if err == nil {
		err = os.WriteFile(filepath.Join(run.evidence, "builds.json"), append(manifest, '\n'), 0o644)
	}
	if err != nil {
		t.Errorf("keep the build manifest: %v", err)
	}
	for _, build := range builds {
		if len(build.HealthCommits) == 0 {
			continue
		}
		detail := fmt.Sprintf("commit %s, binary %s, sha256 %s, /healthz served %q", build.Commit, build.Binary, build.BinarySHA256, build.HealthCommits)
		var problems []string
		switch {
		case build.Legacy:
			detail += " (a build from before the commit stamp serves none)"
		case len(build.HealthCommits) != 1 || build.HealthCommits[0] != build.Commit:
			problems = append(problems, detail+", where every process must serve "+build.Commit)
		}
		if len(problems) == 0 {
			run.record(t, "PASS", "build/"+build.Role, detail)
		} else {
			run.record(t, "FAIL", "build/"+build.Role, strings.Join(problems, "; "))
		}
	}
}

// record writes one CHECK line to checks.txt and the test's log; a line that did not pass fails
// the test.
func (run *nhcRun) record(t *testing.T, status, name, detail string) {
	t.Helper()
	line := fmt.Sprintf("CHECK %s %s :: %s", status, name, nhcOneLine(detail))
	run.mu.Lock()
	_, err := run.checks.WriteString(line + "\n")
	run.mu.Unlock()
	if err != nil {
		t.Errorf("keep %q: %v", line, err)
	}
	if status == "PASS" {
		t.Log(line)
	} else {
		t.Error(line)
	}
}

// nhcOneLine is text on one line, cut where it is long: the evidence directory holds every answer
// whole.
func nhcOneLine(text string) string {
	text = strings.ReplaceAll(strings.TrimSpace(text), "\n", `\n`)
	if len(text) > 6000 {
		text = text[:6000] + "… (cut: the evidence directory holds the answers whole)"
	}
	return text
}

// nhcChecks is one leg's planned lines. Every planned line is written once: a leg that stops
// before a line writes it as a failure naming the step it stopped at, so a stopped leg never
// shortens the list of lines.
type nhcChecks struct {
	run  *nhcRun
	mu   sync.Mutex
	plan []string
	done map[string]bool
	at   string
}

func (run *nhcRun) plan(t *testing.T, names ...string) *nhcChecks {
	t.Helper()
	checks := &nhcChecks{run: run, plan: slices.Clone(names), done: map[string]bool{}, at: "starting"}
	t.Cleanup(func() {
		checks.mu.Lock()
		at := checks.at
		var missing []string
		for _, name := range checks.plan {
			if !checks.done[name] {
				missing = append(missing, name)
			}
		}
		checks.mu.Unlock()
		for _, name := range missing {
			run.record(t, "FAIL", name, "the leg stopped while "+at+", before this assertion ran; go-test.log names why")
		}
	})
	return checks
}

// step names what the leg does next, for the line of an assertion it stops before.
func (c *nhcChecks) step(at string) {
	c.mu.Lock()
	c.at = at
	c.mu.Unlock()
}

func (c *nhcChecks) mark(name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.done[name] = true
	if !slices.Contains(c.plan, name) {
		c.plan = append(c.plan, name)
	}
}

// verdict writes name as passed with passed where problems is empty, and failed naming every
// problem otherwise.
func (c *nhcChecks) verdict(t *testing.T, name string, problems []string, passed string) bool {
	t.Helper()
	c.mark(name)
	if len(problems) == 0 {
		c.run.record(t, "PASS", name, passed)
		return true
	}
	c.run.record(t, "FAIL", name, strings.Join(problems, "; "))
	return false
}

// unrun writes name as not run, naming the input it lacks.
func (c *nhcChecks) unrun(t *testing.T, name, missing string) {
	t.Helper()
	c.mark(name)
	c.run.record(t, "UNRUN", name, missing)
}

// requireExpectedBytes holds the run to the in-process pmdoc that computes every expected byte
// being the output commit's: each file of the directories pmdoc's build reads from this checkout,
// with the module and workspace files that pin its dependencies, is that commit's file, and none
// beside them is untracked. It reads through an index of its own (GIT_INDEX_FILE), which read-tree
// fills from the commit and the refresh holds to the files, so it writes nothing to the repository.
func (run *nhcRun) requireExpectedBytes(t *testing.T) {
	t.Helper()
	commit := run.builds["output"].Commit
	paths, problems, err := nhcPmdocSourceDifferences(t, commit)
	if err != nil {
		problems = append(problems, err.Error())
	}
	name := "setup/expected-bytes-are-the-output-commit"
	if len(problems) > 0 {
		run.record(t, "FAIL", name, fmt.Sprintf("the in-process pmdoc is not the output commit %s's, so the bytes it expects are not the candidate's: %s",
			commit, strings.Join(problems, "; ")))
		t.FailNow()
	}
	run.record(t, "PASS", name, fmt.Sprintf("the %d paths pmdoc's build reads from this checkout are the output commit %s's: %s", len(paths), commit, strings.Join(paths, ", ")))
}

// nhcPmdocSourceDifferences answers the checkout paths of pmdoc's build and every way they differ
// from commit's tree.
func nhcPmdocSourceDifferences(t *testing.T, commit string) ([]string, []string, error) {
	t.Helper()
	module, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		return nil, nil, err
	}
	list := exec.Command("go", "list", "-deps", "-f", "{{if not .Standard}}{{.Dir}}{{end}}", "./internal/dispatch/pmdoc")
	list.Dir = module
	var listErr bytes.Buffer
	list.Stderr = &listErr
	dirs, err := list.Output()
	if err != nil {
		return nil, nil, fmt.Errorf("go list pmdoc's packages: %v: %s", err, strings.TrimSpace(listErr.String()))
	}
	home := t.TempDir()
	env := []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + home, "XDG_CONFIG_HOME=" + home, "LC_ALL=C",
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_ATTR_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0",
		"GIT_INDEX_FILE=" + filepath.Join(t.TempDir(), "index"),
	}
	git := func(args ...string) (string, error) {
		cmd := exec.Command("git", append([]string{"-C", module}, args...)...)
		cmd.Env = env
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			return "", fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
		}
		return string(out), nil
	}
	top, err := git("rev-parse", "--show-toplevel")
	if err != nil {
		return nil, nil, err
	}
	root := strings.TrimSpace(top)
	paths := []string{"packages/envoy/go.mod", "packages/envoy/go.sum", "go.work", "go.work.sum"}
	for dir := range strings.SplitSeq(strings.TrimSpace(string(dirs)), "\n") {
		relative, err := filepath.Rel(root, dir)
		if err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
			paths = append(paths, filepath.ToSlash(relative))
		}
	}
	if _, err := git("read-tree", commit); err != nil {
		return paths, nil, err
	}
	// The index read-tree writes holds no file's stat, so the refresh hashes every file and keeps
	// the stat of each that matches its blob; -q goes on past those that do not.
	if _, err := git("update-index", "-q", "--refresh"); err != nil {
		return paths, nil, err
	}
	pathspec := append([]string{"--"}, nhcRootPaths(root, paths)...)
	changed, err := git(append([]string{"diff-files", "--name-only", "-z"}, pathspec...)...)
	if err != nil {
		return paths, nil, err
	}
	untracked, err := git(append([]string{"ls-files", "-z", "--others", "--exclude-standard"}, pathspec...)...)
	if err != nil {
		return paths, nil, err
	}
	var problems []string
	for path := range strings.SplitSeq(strings.TrimSuffix(changed, "\x00"), "\x00") {
		if path != "" {
			problems = append(problems, path+" differs from the commit's file")
		}
	}
	for path := range strings.SplitSeq(strings.TrimSuffix(untracked, "\x00"), "\x00") {
		if path != "" {
			problems = append(problems, path+" is no file of the commit")
		}
	}
	return paths, problems, nil
}

// nhcRootPaths is each of paths, relative to root, as an absolute pathspec git reads the same from
// any directory.
func nhcRootPaths(root string, paths []string) []string {
	absolute := make([]string, len(paths))
	for i, path := range paths {
		absolute[i] = filepath.Join(root, filepath.FromSlash(path))
	}
	return absolute
}

// ───── legs, databases and processes ───────────────────────────────────────

// nhcLeg is one database and the processes the test starts on it, one after another or, in a
// rollout leg, two builds at once over one NATS server.
type nhcLeg struct {
	run      *nhcRun
	name     string
	database *store.Store
	url      string
	nats     string
	issue    string
	started  int
}

// newLeg makes the leg's database, a clone of the template first booted on alone, as production's
// database was first migrated by the build that served it then: the clone holds every migration
// that build ran and none of a later build's, so a later build of the leg migrates it forward as a
// rollout does. withNATS gives the leg a NATS server of its own, which two processes serving at
// once share.
func (run *nhcRun) newLeg(t *testing.T, name string, first *nhcBuild, withNATS bool) *nhcLeg {
	t.Helper()
	database := storetest.OpenFrom(t, "native-html-containers "+first.Role+" "+first.Commit, func(url string) error {
		process := startDispatchProcessWith(t, url, nhcOptions(t, first, ""))
		if err := process.healthy(t); err != nil {
			return err
		}
		process.Terminate(t)
		process.WaitExit(t, "SIGTERM")
		return nil
	})
	leg := &nhcLeg{run: run, name: name, database: database, url: databaseURLOf(t, database)}
	if withNATS {
		_, leg.nats = multiprocessNATS(t)
	}
	return leg
}

// nhcOptions is how every process of build starts: its own binary, the run's signing key, NATS
// where nats names a server, and an hour's settle delay, so a document settles only where the test
// makes it settle (its last peer leaving, the resumption pass, a shutdown). The legacy producer
// binds its own port and admits only the logins DISPATCH_ALLOWED_LOGINS lists; a later build
// refuses that setting as removed (settings.go), so the legacy producer alone is given it.
func nhcOptions(t *testing.T, build *nhcBuild, nats string) dispatchOptions {
	t.Helper()
	options := dispatchOptions{Binary: build.Binary, SigningKey: nhcSigningKey, SettleDelay: time.Hour, NATSURL: nats, SkipProvision: nats != ""}
	if build.Legacy {
		options.BindPort = nhcFreePort(t)
		options.Env = map[string]string{"DISPATCH_ALLOWED_LOGINS": dispatchTestLogin}
	}
	return options
}

// nhcFreePort is a loopback port the kernel picked and let go of, for the legacy producer, which
// binds its own port.
func nhcFreePort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("pick a port for the legacy producer: %v", err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	if err := listener.Close(); err != nil {
		t.Fatalf("let go of the legacy producer's port: %v", err)
	}
	return port
}

// nhcServer is one process of a build serving the leg's database.
type nhcServer struct {
	leg     *nhcLeg
	build   *nhcBuild
	process *dispatchProcess
	label   string
	schema  string
}

// start starts a process of build on the leg's database, with the leg's NATS server.
func (leg *nhcLeg) start(t *testing.T, build *nhcBuild) *nhcServer {
	t.Helper()
	return leg.startWith(t, build, leg.nats)
}

// startWith starts a process of build on the leg's database with nats, waits for it to serve, and
// records the commit it serves on /healthz, which must be the build's commit.
func (leg *nhcLeg) startWith(t *testing.T, build *nhcBuild, nats string) *nhcServer {
	t.Helper()
	server := leg.launch(t, build, nats)
	server.process.waitHealthy(t)
	server.served(t)
	return server
}

// launch starts a process of build on the leg's database with nats, and keeps its log when the leg
// ends.
func (leg *nhcLeg) launch(t *testing.T, build *nhcBuild, nats string) *nhcServer {
	t.Helper()
	leg.started++
	server := &nhcServer{leg: leg, build: build, label: fmt.Sprintf("%s%d", build.Role, leg.started)}
	server.process = startDispatchProcessWith(t, leg.url, nhcOptions(t, build, nats))
	t.Cleanup(func() { server.keepLog(t) })
	return server
}

// served records the commit the serving process answers on /healthz, which must be its build's.
func (s *nhcServer) served(t *testing.T) {
	t.Helper()
	health := s.send(t, "healthz", http.MethodGet, "/healthz", "", nil)
	var served struct {
		Commit *string `json:"commit"`
	}
	_ = json.Unmarshal(health.body, &served)
	commit := ""
	if served.Commit != nil {
		commit = *served.Commit
	}
	s.leg.run.mu.Lock()
	if !slices.Contains(s.build.HealthCommits, commit) {
		s.build.HealthCommits = append(s.build.HealthCommits, commit)
	}
	s.leg.run.mu.Unlock()
	if health.status != http.StatusOK || !s.build.Legacy && commit != s.build.Commit {
		t.Fatalf("could not run: the %s build %s answers /healthz %s, serving commit %q where its binary was built from %s",
			s.build.Role, s.build.Binary, health, commit, s.build.Commit)
	}
}

// nhcDefaultAssigneeRefusal is how migration 20261111210103_projects_default_assignee_not_null
// refuses a project that names no default assignee where no person who signed in can be read as
// one.
const nhcDefaultAssigneeRefusal = "20261111210103 refuses"

// startOverLegacy boots build on the legacy producer's database, which it migrates from before
// migration 0041_document_update_classes. The legacy producer admits its person by a trusted header
// and keeps no people table, so no person has signed in (people, 0068), and migration
// 20261111210103 refuses the leg's project. Its refusal names the operator's repair, made while
// nothing serves: write the default assignee into the database, then deploy again. The leg makes
// that repair for the test's person, and first records that person as signed in, the row a later
// build's header identity writes at that person's first request (store.PgPeopleStore.Record), so
// migration 20261116015736_project_access gives the project that person as its owner, as it does
// a project whose default assignee signed in. It then boots build again. The repair writes no
// document, version or cursor, and every migration up to the refused one, 0041's backfill among
// them, was committed by the first boot.
func (leg *nhcLeg) startOverLegacy(t *testing.T, build *nhcBuild) *nhcServer {
	t.Helper()
	server := leg.launch(t, build, "")
	err := server.process.healthy(t)
	if err == nil {
		server.served(t)
		return server
	}
	if !strings.Contains(server.process.Output.String(), nhcDefaultAssigneeRefusal) {
		t.Fatal(err)
	}
	server.process.WaitExit(t, "the refused migration")
	server.keepLog(t)
	ctx := context.Background()
	if _, err := leg.database.Pool.Exec(ctx, `insert into people (email) values ($1) on conflict (email) do nothing`, dispatchTestLogin); err != nil {
		t.Fatalf("record the test's person as signed in: %v", err)
	}
	tag, err := leg.database.Pool.Exec(ctx, `update projects set default_assignee = $1 where default_assignee is null`, dispatchTestLogin)
	if err != nil {
		t.Fatalf("name the legacy projects' default assignee, the repair migration 20261111210103 names: %v", err)
	}
	t.Logf("migration 20261111210103 refused the legacy producer's projects; recorded %s as signed in, named that person the default assignee of %d project(s), and boot the %s build again",
		dispatchTestLogin, tag.RowsAffected(), build.Role)
	return leg.startWith(t, build, "")
}

// keepLog writes the process's output to the evidence directory.
func (s *nhcServer) keepLog(t *testing.T) {
	t.Helper()
	path := filepath.Join(s.leg.run.evidence, "processes", nhcFileName(s.leg.name+"-"+s.label)+".log")
	if err := os.WriteFile(path, []byte(s.process.Output.String()), 0o644); err != nil {
		t.Errorf("keep the %s process's log: %v", s.label, err)
	}
}

// stop stops the process as a deploy does, SIGTERM and its graceful shutdown.
func (s *nhcServer) stop(t *testing.T) {
	t.Helper()
	s.process.Terminate(t)
	s.process.WaitExit(t, "SIGTERM")
	s.keepLog(t)
}

// kill ends the process with SIGKILL, so nothing it owes runs: no settlement, no shutdown.
func (s *nhcServer) kill(t *testing.T) {
	t.Helper()
	if err := s.process.Cmd.Process.Kill(); err != nil {
		t.Fatalf("kill the %s process: %v", s.label, err)
	}
	s.process.WaitExit(t, "SIGKILL")
	s.keepLog(t)
}

var nhcFileUnsafe = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// nhcFileName is label as a file name.
func nhcFileName(label string) string {
	return strings.Trim(nhcFileUnsafe.ReplaceAllString(label, "_"), "_")
}

// send sends body to path as the test's person, with header added, and keeps the request and the
// answer whole in the evidence directory.
func (s *nhcServer) send(t *testing.T, label, method, path, body string, header http.Header) httpAnswer {
	t.Helper()
	request := asUser(dispatchTestLogin)
	maps.Copy(request, header)
	answer := s.process.send(t, method, path, body, request)
	s.leg.run.keep(t, s.leg.name+"-"+s.label+"-"+label, method, path, body, request, answer)
	return answer
}

// expect is send that fails the leg where the answer's status is none of statuses.
func (s *nhcServer) expect(t *testing.T, label, method, path, body string, statuses ...int) httpAnswer {
	t.Helper()
	answer := s.send(t, label, method, path, body, nil)
	if !slices.Contains(statuses, answer.status) {
		t.Fatalf("%s %s on the %s build answered %s, want %v", method, path, s.build.Role, answer, statuses)
	}
	return answer
}

// keep writes one request and its answer to answers/, and the markdown an answer carries beside it
// as a file of its own.
func (run *nhcRun) keep(t *testing.T, label, method, path, body string, header http.Header, answer httpAnswer) {
	t.Helper()
	name := fmt.Sprintf("%05d-%s", run.answers.Add(1), nhcFileName(label))
	var raw bytes.Buffer
	fmt.Fprintf(&raw, "%s %s\n", method, path)
	for _, key := range slices.Sorted(maps.Keys(header)) {
		fmt.Fprintf(&raw, "%s: %s\n", key, strings.Join(header[key], ", "))
	}
	if body != "" {
		fmt.Fprintf(&raw, "\n%s\n", body)
	}
	fmt.Fprintf(&raw, "\nHTTP/1.1 %d %s\n", answer.status, http.StatusText(answer.status))
	for _, key := range slices.Sorted(maps.Keys(answer.header)) {
		fmt.Fprintf(&raw, "%s: %s\n", key, strings.Join(answer.header[key], ", "))
	}
	raw.WriteString("\n")
	raw.Write(answer.body)
	if err := os.WriteFile(filepath.Join(run.evidence, "answers", name+".http"), raw.Bytes(), 0o644); err != nil {
		t.Errorf("keep the answer to %s %s: %v", method, path, err)
	}
	var text struct {
		Markdown *string `json:"markdown"`
	}
	if json.Unmarshal(answer.body, &text) == nil && text.Markdown != nil {
		if err := os.WriteFile(filepath.Join(run.evidence, "answers", name+".md"), []byte(*text.Markdown), 0o644); err != nil {
			t.Errorf("keep the markdown of %s %s: %v", method, path, err)
		}
	}
}

// keepRows writes value, rows the test read from the database, to rows/.
func (leg *nhcLeg) keepRows(t *testing.T, label string, value any) {
	t.Helper()
	encoded, err := json.MarshalIndent(value, "", "  ")
	if err == nil {
		name := fmt.Sprintf("%05d-%s.json", leg.run.answers.Add(1), nhcFileName(leg.name+"-"+label))
		err = os.WriteFile(filepath.Join(leg.run.evidence, "rows", name), append(encoded, '\n'), 0o644)
	}
	if err != nil {
		t.Errorf("keep the rows %s: %v", label, err)
	}
}

// nhcJSON is value as a request body.
func nhcJSON(t *testing.T, value any) string {
	t.Helper()
	body, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode a request body: %v", err)
	}
	return string(body)
}

// nhcWait asks read until it holds, every 50 ms, and fails the leg naming what it waited for and
// its last reading once within has passed.
func nhcWait(t *testing.T, within time.Duration, what string, read func() (string, bool)) string {
	t.Helper()
	deadline := time.Now().Add(within)
	for {
		value, holds := read()
		if holds {
			return value
		}
		if time.Now().After(deadline) {
			t.Fatalf("gave up after %v waiting for %s; last read: %s", within, what, value)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// ───── what a leg writes ───────────────────────────────────────────────────

// setUp makes the leg's project and its issue, which holds every document of the leg.
func (leg *nhcLeg) setUp(t *testing.T, s *nhcServer) {
	t.Helper()
	s.expect(t, "project", http.MethodPost, "/api/v1/projects", `{"key":"NHC","name":"Native HTML containers"}`, http.StatusCreated, http.StatusOK)
	created := s.expect(t, "issue", http.MethodPost, "/api/v1/issues",
		`{"project":"NHC","title":"Multiline HTML in its holder","spec":"The witness documents of the native writer."}`, http.StatusCreated, http.StatusOK)
	var issue struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(created.body, &issue); err != nil || issue.Key == "" {
		t.Fatalf("create the leg's issue: %v: %s", err, created.body)
	}
	leg.issue = issue.Key
}

// document uploads markdown to the leg's issue as the document name, and answers its id.
func (leg *nhcLeg) document(t *testing.T, s *nhcServer, name, markdown string) string {
	t.Helper()
	answer := s.expect(t, "upload-"+name, http.MethodPost, "/api/v1/issues/"+leg.issue+"/artifacts",
		nhcJSON(t, map[string]any{"name": name, "content": markdown}), http.StatusCreated, http.StatusOK)
	var uploaded struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
		ID string `json:"id"`
	}
	if err := json.Unmarshal(answer.body, &uploaded); err != nil {
		t.Fatalf("decode the upload of %s: %v: %s", name, err, answer.body)
	}
	id := uploaded.Artifact.ID
	if id == "" {
		id = uploaded.ID
	}
	if id == "" {
		t.Fatalf("the upload of %s answered no document id: %s", name, answer.body)
	}
	return id
}

// approve records the test's person's approval of the document's latest settled version.
func (s *nhcServer) approve(t *testing.T, label, artifactID string) {
	t.Helper()
	s.expect(t, label, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/reviews", `{"state":"approved"}`, http.StatusCreated, http.StatusOK)
}

// snapshot writes a comment anchored on quote in the document, the route that takes a snapshot of
// the document and may write no version (SnapshotVersion), and answers the version its anchor
// names.
func (s *nhcServer) snapshot(t *testing.T, label, artifactID, quote string) int {
	t.Helper()
	body := nhcJSON(t, map[string]any{
		"body":   "A snapshot of the witness document.",
		"anchor": map[string]any{"artifact": artifactID, "quote": quote},
	})
	answer := s.expect(t, label, http.MethodPost, "/api/v1/issues/"+s.leg.issue+"/comments", body, http.StatusCreated)
	var comment struct {
		Anchor *struct {
			Version int `json:"version"`
		} `json:"anchor"`
	}
	if err := json.Unmarshal(answer.body, &comment); err != nil || comment.Anchor == nil {
		t.Fatalf("the snapshot's comment answered no anchor: %v: %s", err, answer.body)
	}
	return comment.Anchor.Version
}

// namedVersion names the document's current text, which always writes a version, and answers its
// number.
func (s *nhcServer) namedVersion(t *testing.T, label, artifactID string) int {
	t.Helper()
	answer := s.expect(t, label, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/versions", `{"summary":"A named version of the witness."}`, http.StatusCreated)
	var version struct {
		Number int `json:"number"`
	}
	if err := json.Unmarshal(answer.body, &version); err != nil || version.Number == 0 {
		t.Fatalf("the named version answered no number: %v: %s", err, answer.body)
	}
	return version.Number
}

// quiesce closes every room of every process, so the next read loads each document from what the
// database holds. It settles nothing: it cancels every armed settlement (docs.Service.Quiesce), so
// a leg settles first (settle).
func (s *nhcServer) quiesce(t *testing.T) {
	t.Helper()
	s.expect(t, "quiesce", http.MethodPost, "/api/v1/artifacts/_test/quiesce", "", http.StatusOK)
}

// nhcSettleBound bounds the wait for a settlement: the last peer's settlement runs at once, and
// the settlement-resumption pass, which a process runs each minute and which settles a document
// still owed then, covers one whose room was replaced while it settled.
const nhcSettleBound = 3 * time.Minute

// settle closes each peer, the last browser of its room, which runs the room's settlement at once
// where an edit armed it, as a page that closes does, and waits for none of their documents to owe
// a settlement.
func (leg *nhcLeg) settle(t *testing.T, peers ...*nhcPeer) {
	t.Helper()
	ids := make([]string, 0, len(peers))
	for _, peer := range peers {
		peer.close()
		ids = append(ids, peer.artifactID)
	}
	leg.awaitSettled(t, ids...)
}

// settleThroughRoom settles the document where a write other than a room peer's, the edits route
// or an upload, left it owing a settlement: a peer joins its room and leaves, the room's last
// browser leaving.
func (leg *nhcLeg) settleThroughRoom(t *testing.T, s *nhcServer, artifactID string) {
	t.Helper()
	if leg.owed(t, artifactID) == 0 {
		return
	}
	leg.settle(t, s.dial(t, artifactID, crdt.New()))
}

// owed is how many of ids owe a settlement.
func (leg *nhcLeg) owed(t *testing.T, ids ...string) int {
	t.Helper()
	var pending int
	if err := leg.database.Pool.QueryRow(context.Background(),
		`select count(*) from doc_settlements_pending where artifact_id = any($1::uuid[])`, ids).Scan(&pending); err != nil {
		t.Fatalf("read the owed settlements of %v: %v", ids, err)
	}
	return pending
}

// awaitSettled waits for none of ids to owe a settlement.
func (leg *nhcLeg) awaitSettled(t *testing.T, ids ...string) {
	t.Helper()
	nhcWait(t, nhcSettleBound, fmt.Sprintf("documents %v to owe no settlement", ids), func() (string, bool) {
		pending := leg.owed(t, ids...)
		return fmt.Sprintf("%d owed", pending), pending == 0
	})
}

// nhcApproval is a document's approval as GET /api/v1/artifacts/{id} answers it.
type nhcApproval struct {
	State          string `json:"state"`
	LatestVersion  int    `json:"latest_version"`
	Version        *int   `json:"version"`
	Kind           string `json:"kind"`
	CarriesVersion *int   `json:"carries_version"`
}

func (a nhcApproval) String() string {
	number := func(n *int) string {
		if n == nil {
			return "none"
		}
		return strconv.Itoa(*n)
	}
	return fmt.Sprintf("%s at version %s of %d (kind %q, carries %s)", a.State, number(a.Version), a.LatestVersion, a.Kind, number(a.CarriesVersion))
}

func (a nhcApproval) equal(b nhcApproval) bool {
	same := func(x, y *int) bool { return x == nil && y == nil || x != nil && y != nil && *x == *y }
	return a.State == b.State && a.LatestVersion == b.LatestVersion && same(a.Version, b.Version) && a.Kind == b.Kind && same(a.CarriesVersion, b.CarriesVersion)
}

// approval reads the document's approval.
func (s *nhcServer) approval(t *testing.T, label, artifactID string) nhcApproval {
	t.Helper()
	answer := s.expect(t, label, http.MethodGet, "/api/v1/artifacts/"+artifactID, "", http.StatusOK)
	var read struct {
		Approval *nhcApproval `json:"approval"`
	}
	if err := json.Unmarshal(answer.body, &read); err != nil {
		t.Fatalf("decode the document %s: %v", artifactID, err)
	}
	if read.Approval == nil {
		return nhcApproval{State: "none"}
	}
	return *read.Approval
}

// nhcStoredVersion is one row of artifact_versions as the test reads it.
type nhcStoredVersion struct {
	Number   int     `json:"number"`
	Markdown *string `json:"markdown"`
	Renderer *int    `json:"renderer_version"`
	Cursor   int64   `json:"doc_update_version"`
	Head     *int64  `json:"head_version"`
	Row      *string `json:"doc_update_row"`
	Token    *string `json:"document_token"`
}

// versions reads every version of the document, oldest first, and keeps them as evidence.
func (leg *nhcLeg) versions(t *testing.T, label, artifactID string) []nhcStoredVersion {
	t.Helper()
	rows, err := leg.database.Pool.Query(context.Background(), `
		select number, markdown, renderer_version, doc_update_version, head_version, doc_update_row, document_token
		from artifact_versions where artifact_id = $1 order by number`, artifactID)
	if err != nil {
		t.Fatalf("read the versions of %s: %v", artifactID, err)
	}
	defer rows.Close()
	var versions []nhcStoredVersion
	for rows.Next() {
		var v nhcStoredVersion
		if err := rows.Scan(&v.Number, &v.Markdown, &v.Renderer, &v.Cursor, &v.Head, &v.Row, &v.Token); err != nil {
			t.Fatalf("read a version of %s: %v", artifactID, err)
		}
		versions = append(versions, v)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the versions of %s: %v", artifactID, err)
	}
	leg.keepRows(t, label, versions)
	return versions
}

// latestVersion is the document's newest version.
func (leg *nhcLeg) latestVersion(t *testing.T, label, artifactID string) nhcStoredVersion {
	t.Helper()
	versions := leg.versions(t, label, artifactID)
	if len(versions) == 0 {
		t.Fatalf("document %s has no version", artifactID)
	}
	return versions[len(versions)-1]
}

// versionCount is how many versions the document has. It reads only columns every schema holds,
// so it serves the legacy producer's database too.
func (leg *nhcLeg) versionCount(t *testing.T, artifactID string) int {
	t.Helper()
	var count int
	if err := leg.database.Pool.QueryRow(context.Background(), `select count(*) from artifact_versions where artifact_id = $1`, artifactID).Scan(&count); err != nil {
		t.Fatalf("count the versions of %s: %v", artifactID, err)
	}
	return count
}

// setRenderer sets the renderer stamp of one version, nil for none.
func (leg *nhcLeg) setRenderer(t *testing.T, artifactID string, number int, renderer *int) {
	t.Helper()
	if _, err := leg.database.Pool.Exec(context.Background(),
		`update artifact_versions set renderer_version = $3 where artifact_id = $1 and number = $2`, artifactID, number, renderer); err != nil {
		t.Fatalf("set the renderer stamp of version %d of %s: %v", number, artifactID, err)
	}
}

// storedState is the document's stored updates applied in order to a new document, which is the
// state a load of the document folds them into, and how many rows it read. It reads only columns
// every schema holds, so it serves the legacy producer's database too.
func (leg *nhcLeg) storedState(artifactID string) (*crdt.Doc, int, error) {
	rows, err := leg.database.Pool.Query(context.Background(), `select update from doc_updates where artifact_id = $1 order by version`, artifactID)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	doc := crdt.New()
	read := 0
	for rows.Next() {
		var update []byte
		if err := rows.Scan(&update); err != nil {
			return nil, read, err
		}
		if err := crdt.ApplyUpdateV1(doc, update, nil); err != nil {
			return nil, read, fmt.Errorf("apply stored row %d: %w", read+1, err)
		}
		read++
	}
	return doc, read, rows.Err()
}

// awaitDurable waits for the document's stored updates to hold everything doc holds: a room's
// answer to a peer is not durable storage, and a room stores a browser's update in a batch of its
// own after a linger.
func (leg *nhcLeg) awaitDurable(t *testing.T, artifactID string, doc *crdt.Doc) {
	t.Helper()
	nhcWait(t, nhcStepBound, "document "+artifactID+"'s stored updates to hold everything the room peer sent", func() (string, bool) {
		stored, rows, err := leg.storedState(artifactID)
		if err != nil {
			return err.Error(), false
		}
		holds, err := nhcContains(stored, doc)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("%d stored rows, holding the peer's document: %t", rows, holds), holds
	})
}

// nhcContains reports whether container already holds everything doc holds: applying doc's state
// to it changes nothing. It writes to container, which is the caller's own copy.
func nhcContains(container, doc *crdt.Doc) (bool, error) {
	before := crdt.EncodeStateAsUpdateV1(container, nil)
	if err := crdt.ApplyUpdateV1(container, crdt.EncodeStateAsUpdateV1(doc, nil), nil); err != nil {
		return false, err
	}
	return bytes.Equal(before, crdt.EncodeStateAsUpdateV1(container, nil)), nil
}

// ───── the room peer ───────────────────────────────────────────────────────

// nhcPeer is a writable connection to a document's room on one process, as a browser's provider
// holds one: it keeps its copy of the document across a reconnect.
type nhcPeer struct {
	server     *nhcServer
	artifactID string
	doc        *crdt.Doc
	conn       *docspeer.Peer
}

// schemaVersion is the block schema version the process presents (GET /api/v1/schema/blocks),
// which a room peer names in its address and its token to be admitted read-write.
func (s *nhcServer) schemaVersion(t *testing.T) string {
	t.Helper()
	if s.schema != "" {
		return s.schema
	}
	answer := s.expect(t, "block-schema", http.MethodGet, "/api/v1/schema/blocks", "", http.StatusOK)
	var schema struct {
		Version *int `json:"version"`
	}
	if err := json.Unmarshal(answer.body, &schema); err != nil || schema.Version == nil {
		t.Fatalf("the %s build's block schema names no version: %v: %s", s.build.Role, err, answer.body)
	}
	s.schema = strconv.Itoa(*schema.Version)
	return s.schema
}

// dial connects a peer holding doc to the document's room on the process as the test's person,
// requires the room to admit it read-write, and returns once the room holds everything doc holds.
func (s *nhcServer) dial(t *testing.T, artifactID string, doc *crdt.Doc) *nhcPeer {
	t.Helper()
	version := s.schemaVersion(t)
	url := "ws://127.0.0.1:" + strconv.Itoa(s.process.port) + "/ws/doc/" + artifactID + "?schema_version=" + version
	ctx, cancel := context.WithTimeout(context.Background(), nhcStepBound)
	conn, err := docspeer.DialContext(ctx, url, asUser(dispatchTestLogin), artifactID, doc)
	cancel()
	if err != nil {
		t.Fatalf("connect a room peer to %s on the %s build: %v", artifactID, s.build.Role, err)
	}
	t.Cleanup(conn.Close)
	scope, err := conn.Authenticate(version, nhcStepBound)
	if err != nil || scope != "read-write" {
		t.Fatalf("the %s build's room admitted the peer of %s as %q (%v), want read-write", s.build.Role, artifactID, scope, err)
	}
	peer := &nhcPeer{server: s, artifactID: artifactID, doc: doc, conn: conn}
	peer.barrier(t)
	return peer
}

// close ends the peer's connection, as a page that closes does.
func (p *nhcPeer) close() {
	p.conn.Close()
}

// barrier returns once the room has answered a request sent now with a state that holds
// everything the peer holds. It drops the answers already queued and asks again after each
// answer that does not.
func (p *nhcPeer) barrier(t *testing.T) {
	t.Helper()
	for len(p.conn.Answers) > 0 {
		<-p.conn.Answers
	}
	deadline := time.NewTimer(nhcStepBound)
	defer deadline.Stop()
	stale := 0
	for {
		if err := p.conn.AskForDocument(); err != nil {
			t.Fatalf("ask the %s build's room for %s: %v", p.server.build.Role, p.artifactID, err)
		}
		select {
		case answer := <-p.conn.Answers:
			room, err := docspeer.AnswerDoc(answer)
			if err != nil {
				t.Fatalf("decode the %s build's room's answer for %s: %v", p.server.build.Role, p.artifactID, err)
			}
			holds, err := nhcContains(room, p.doc)
			if err != nil {
				t.Fatalf("apply the peer's document to the room's answer for %s: %v", p.artifactID, err)
			}
			if holds {
				return
			}
			stale++
		case <-p.conn.Ended:
			t.Fatalf("the %s build's room closed the peer of %s before it answered its sync: %s", p.server.build.Role, p.artifactID, p.conn.Ending())
		case <-deadline.C:
			t.Fatalf("the %s build's room answered no state holding the peer of %s within %v (%d answers that did not)",
				p.server.build.Role, p.artifactID, nhcStepBound, stale)
		}
	}
}

// awaitHolds waits for the peer's copy to hold everything other holds: an update the other's
// room relayed to this peer's room, across processes in a rollout leg.
func (p *nhcPeer) awaitHolds(t *testing.T, other *nhcPeer) {
	t.Helper()
	nhcWait(t, nhcStepBound, fmt.Sprintf("the %s build's peer of %s to hold what the %s build's peer sent", p.server.build.Role, p.artifactID, other.server.build.Role), func() (string, bool) {
		copied := crdt.New()
		if err := crdt.ApplyUpdateV1(copied, crdt.EncodeStateAsUpdateV1(p.doc, nil), nil); err != nil {
			return err.Error(), false
		}
		holds, err := nhcContains(copied, other.doc)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("holds: %t", holds), holds
	})
}

// tree is the document the peer's copy holds, read as the room reads it.
func (p *nhcPeer) tree(t *testing.T) *pmdoc.Node {
	t.Helper()
	fragment := p.doc.GetXmlFragment("prosemirror")
	var tree *pmdoc.Node
	var err error
	p.doc.Transact(func(txn *crdt.Transaction) {
		tree, err = pmdoc.ReadInTransaction(txn, fragment)
	})
	if err != nil {
		t.Fatalf("read the peer's copy of %s: %v", p.artifactID, err)
	}
	return tree
}

// edit runs change on the peer's document tree in one transaction, as a keystroke does, and sends
// the room the update it made.
func (p *nhcPeer) edit(t *testing.T, what string, change func(*pmdoc.Node) (*pmdoc.Node, error)) {
	t.Helper()
	fragment := p.doc.GetXmlFragment("prosemirror")
	var changeErr error
	if _, err := p.conn.Send(func(txn *crdt.Transaction) {
		current, err := pmdoc.ReadInTransaction(txn, fragment)
		if err != nil {
			changeErr = err
			return
		}
		next, err := change(current)
		if err != nil {
			changeErr = err
			return
		}
		changeErr = pmdoc.Update(txn, fragment, next)
	}); err != nil || changeErr != nil {
		t.Fatalf("%s through the %s build's room: %v %v", what, p.server.build.Role, err, changeErr)
	}
}

// nhcLastText is the last text run of the document's last block, the paragraph after the list.
func nhcLastText(tree *pmdoc.Node) (*pmdoc.Node, error) {
	if len(tree.Children) == 0 {
		return nil, errors.New("the document holds no block")
	}
	last := tree.Children[len(tree.Children)-1]
	if last.Type != "paragraph" {
		return nil, fmt.Errorf("the document's last block is a %s, not the paragraph after the list", last.Type)
	}
	for i := len(last.Children) - 1; i >= 0; i-- {
		if last.Children[i].Type == "text" {
			return last.Children[i], nil
		}
	}
	return nil, errors.New("the paragraph after the list holds no text")
}

// nhcAppendToLast types suffix at the end of the paragraph after the list. The run keeps its marks,
// a comment's anchor among them.
func nhcAppendToLast(suffix string) func(*pmdoc.Node) (*pmdoc.Node, error) {
	return func(tree *pmdoc.Node) (*pmdoc.Node, error) {
		text, err := nhcLastText(tree)
		if err != nil {
			return nil, err
		}
		text.Text += suffix
		return tree, nil
	}
}

// nhcTypeAndUndo types one character at the end of the paragraph after the list and takes it out
// again, two transactions as two keystrokes are, through the peer's room.
func nhcTypeAndUndo(t *testing.T, peer *nhcPeer) {
	t.Helper()
	peer.edit(t, "type one character", nhcAppendToLast("x"))
	peer.edit(t, "undo the character", nhcTakeTyped)
}

// nhcTakeTyped takes the character nhcTypeAndUndo typed back out of the paragraph after the list.
func nhcTakeTyped(tree *pmdoc.Node) (*pmdoc.Node, error) {
	text, err := nhcLastText(tree)
	if err != nil {
		return nil, err
	}
	if !strings.HasSuffix(text.Text, "x") {
		return nil, fmt.Errorf("the paragraph after the list ends %q, not with the character typed", text.Text)
	}
	text.Text = strings.TrimSuffix(text.Text, "x")
	return tree, nil
}

// ───── reads ───────────────────────────────────────────────────────────────

// nhcBlock is one block of a text or blocks read.
type nhcBlock struct {
	ID    string `json:"id"`
	Type  string `json:"type"`
	From  int    `json:"from"`
	To    int    `json:"to"`
	Token string `json:"token"`
}

// nhcText is a text read or a version read: its status, its error code, and its body.
type nhcText struct {
	status       int
	code         string
	Markdown     string          `json:"markdown"`
	MarkdownTree json.RawMessage `json:"markdown_tree"`
	Token        string          `json:"token"`
	Unsettled    bool            `json:"unsettled"`
	Version      *int            `json:"version"`
	Number       int             `json:"number"`
	Blocks       *[]nhcBlock     `json:"blocks"`
}

// nhcTreesHeader asks a read for the display tree of its markdown.
var nhcTreesHeader = http.Header{"Dispatch-Trees": {"1"}}

func nhcDecodeText(t *testing.T, answer httpAnswer) nhcText {
	t.Helper()
	read := nhcText{status: answer.status, code: answer.code()}
	if answer.status == http.StatusOK {
		if err := json.Unmarshal(answer.body, &read); err != nil {
			t.Fatalf("decode a text read: %v: %s", err, answer.body)
		}
	}
	return read
}

// text reads GET /api/v1/artifacts/{id}/text, with ?blocks=true where blocks is set and the
// display tree where trees is set.
func (s *nhcServer) text(t *testing.T, label, artifactID string, blocks, trees bool) nhcText {
	t.Helper()
	path := "/api/v1/artifacts/" + artifactID + "/text"
	if blocks {
		path += "?blocks=true"
	}
	var header http.Header
	if trees {
		header = nhcTreesHeader
	}
	return nhcDecodeText(t, s.send(t, label, http.MethodGet, path, "", header))
}

// version reads one version of the document with its display tree, and with its blocks where
// blocks is set.
func (s *nhcServer) version(t *testing.T, label, artifactID string, number int, blocks bool) nhcText {
	t.Helper()
	path := "/api/v1/artifacts/" + artifactID + "/versions/" + strconv.Itoa(number)
	if blocks {
		path += "?blocks=true"
	}
	return nhcDecodeText(t, s.send(t, label, http.MethodGet, path, "", nhcTreesHeader))
}

// blocks reads GET /api/v1/artifacts/{id}/blocks.
func (s *nhcServer) blocks(t *testing.T, label, artifactID string) (httpAnswer, []nhcBlock) {
	t.Helper()
	answer := s.send(t, label, http.MethodGet, "/api/v1/artifacts/"+artifactID+"/blocks", "", nil)
	var blocks []nhcBlock
	if answer.status == http.StatusOK {
		if err := json.Unmarshal(answer.body, &blocks); err != nil {
			t.Fatalf("decode a blocks read: %v: %s", err, answer.body)
		}
	}
	return answer, blocks
}

// ───── what the reads must hold ────────────────────────────────────────────

// nhcExpected is what every read of one tree must answer, computed by this checkout's pmdoc, which
// requireExpectedBytes holds to the output commit's: the rendering and its block ranges, the
// document token and each block's, and the outline of the tree a reader is shown.
type nhcExpected struct {
	markdown    string
	offsets     []pmdoc.BlockOffset
	token       string
	blockTokens map[string]string
	outline     []string
	placements  []string
}

// nhcExpect is what the reads of tree must answer.
func nhcExpect(t *testing.T, tree *pmdoc.Node) nhcExpected {
	t.Helper()
	markdown, offsets, err := pmdoc.RenderWithBlockOffsets(tree)
	if err != nil {
		t.Fatalf("render the room's tree in process: %v", err)
	}
	var spans []pmdoc.TokenSpan
	encoded, err := pmdoc.EncodeTokenJSON(tree, &spans)
	if err != nil {
		t.Fatalf("encode the room's tree's token in process: %v", err)
	}
	blockTokens := make(map[string]string, len(spans))
	for _, span := range spans {
		blockTokens[span.ID] = nhcTokenHash(encoded[span.Start:span.End])
	}
	node := nhcTreeNode(tree)
	return nhcExpected{markdown: markdown, offsets: offsets, token: nhcTokenHash(encoded), blockTokens: blockTokens,
		outline: nhcOutline(node), placements: nhcPlacements(node)}
}

// nhcTokenHash is the token of an encoded token representation, as Dispatch writes one: "sha256:"
// and the lowercase hex of its SHA-256.
func nhcTokenHash(encoded []byte) string {
	sum := sha256.Sum256(encoded)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// nhcNode is one node of a tree as the outline reads it, from a pmdoc tree or from a display
// tree's JSON: its type, its text, the whole value of an html node, and its children.
type nhcNode struct {
	Type    string
	Text    string
	HTML    *string
	Content []nhcNode
}

func nhcTreeNode(node *pmdoc.Node) nhcNode {
	out := nhcNode{Type: node.Type, Text: node.Text}
	if attrs, ok := node.Attrs.Core.(pmdoc.HTMLAttrs); ok && node.Type == "html" {
		if value, held := attrs.Value.Get(); held {
			out.HTML = &value
		}
	}
	for _, child := range node.Children {
		out.Content = append(out.Content, nhcTreeNode(child))
	}
	return out
}

// nhcDisplayJSON is a display tree as a read answers it (Dispatch-Trees: 1).
type nhcDisplayJSON struct {
	Type    string                     `json:"type"`
	Text    string                     `json:"text"`
	Attrs   map[string]json.RawMessage `json:"attrs"`
	Content []nhcDisplayJSON           `json:"content"`
}

func (j nhcDisplayJSON) node() nhcNode {
	out := nhcNode{Type: j.Type, Text: j.Text}
	if raw, held := j.Attrs["value"]; held && j.Type == "html" {
		var value string
		if json.Unmarshal(raw, &value) == nil {
			out.HTML = &value
		}
	}
	for _, child := range j.Content {
		out.Content = append(out.Content, child.node())
	}
	return out
}

// nhcOutline is one line for each block of root, as its path of child indexes and its type, and
// for a textblock its inline content: each run of text whole and each html node's whole value.
// Two trees with one outline hold the same values in the same holders.
func nhcOutline(root nhcNode) []string {
	var lines []string
	var walk func(nhcNode, string)
	walk = func(node nhcNode, path string) {
		for index, child := range node.Content {
			at := path + strconv.Itoa(index)
			switch child.Type {
			case "paragraph", "heading", "code_block":
				lines = append(lines, at+" "+child.Type+" "+nhcInline(child.Content))
			default:
				lines = append(lines, at+" "+child.Type)
				walk(child, at+".")
			}
		}
	}
	walk(root, "")
	return lines
}

func nhcInline(nodes []nhcNode) string {
	var parts []string
	var text strings.Builder
	flush := func() {
		if text.Len() > 0 {
			parts = append(parts, strconv.Quote(text.String()))
			text.Reset()
		}
	}
	for _, node := range nodes {
		switch {
		case node.Type == "text":
			text.WriteString(node.Text)
		case node.HTML != nil:
			flush()
			parts = append(parts, "html "+strconv.Quote(*node.HTML))
		default:
			flush()
			parts = append(parts, node.Type)
		}
	}
	flush()
	return "[" + strings.Join(parts, " ") + "]"
}

// nhcPlacements is each html node of root as the path of types and indexes that holds it and its
// whole value: where a value stands and what it holds.
func nhcPlacements(root nhcNode) []string {
	var placements []string
	var walk func(nhcNode, string)
	walk = func(node nhcNode, path string) {
		for index, child := range node.Content {
			at := fmt.Sprintf("%s/%s[%d]", path, child.Type, index)
			if child.HTML != nil {
				placements = append(placements, at+" = "+strconv.Quote(*child.HTML))
				continue
			}
			walk(child, at)
		}
	}
	walk(root, "doc")
	return placements
}

// nhcShownProblems compares the tree a reader is shown, got, with the tree the room holds.
func nhcShownProblems(what string, got nhcNode, want nhcExpected) []string {
	outline := nhcOutline(got)
	if slices.Equal(outline, want.outline) {
		return nil
	}
	return []string{fmt.Sprintf("%s holds %s, want %s (its HTML values in their holders: %s; want %s)", what,
		strings.Join(outline, " | "), strings.Join(want.outline, " | "),
		strings.Join(nhcPlacements(got), "; "), strings.Join(want.placements, "; "))}
}

// nhcReadingProblems compares the display reading of markdown, in mode, with the tree the room
// holds.
func nhcReadingProblems(markdown string, mode pmdoc.DisplayMode, want nhcExpected) []string {
	return nhcShownProblems("the display reading of the markdown", nhcTreeNode(pmdoc.ReadForDisplay(markdown, mode)), want)
}

// nhcTreeProblems compares a read's display tree with the tree the room holds.
func nhcTreeProblems(raw json.RawMessage, want nhcExpected) []string {
	if len(raw) == 0 {
		return []string{"the read answered no markdown_tree"}
	}
	var tree nhcDisplayJSON
	if err := json.Unmarshal(raw, &tree); err != nil {
		return []string{fmt.Sprintf("the markdown_tree does not decode: %v", err)}
	}
	return nhcShownProblems("the markdown_tree it answered", tree.node(), want)
}

// nhcTextProblems is the consistency assertion of a text read: its markdown is this build's
// rendering of the tree the room holds, its token is that tree's, each block names the block of
// that rendering, its range slices the answered markdown at that block and its token is that
// block's, and the display reading of the markdown holds every HTML value whole in its holder. A
// pair of another renderer's stored text and the current offsets and token fails it, which the
// stamp leg proves.
func nhcTextProblems(markdown, token string, blocks *[]nhcBlock, want nhcExpected) []string {
	var problems []string
	if markdown != want.markdown {
		problems = append(problems, fmt.Sprintf("markdown %q, want the in-process rendering %q", markdown, want.markdown))
	}
	if token != want.token {
		problems = append(problems, fmt.Sprintf("token %s, want %s, the token of the tree the room holds", token, want.token))
	}
	if blocks != nil {
		problems = append(problems, nhcBlockProblems(markdown, *blocks, want)...)
	}
	return append(problems, nhcReadingProblems(markdown, pmdoc.DisplayLatest, want)...)
}

// nhcBlockProblems holds blocks, which index markdown, to the blocks of the expected rendering.
func nhcBlockProblems(markdown string, blocks []nhcBlock, want nhcExpected) []string {
	var problems []string
	if len(blocks) != len(want.offsets) {
		problems = append(problems, fmt.Sprintf("%d blocks, want %d", len(blocks), len(want.offsets)))
	}
	for index, block := range blocks {
		if block.From < 0 || block.To < block.From || block.To > len(markdown) {
			problems = append(problems, fmt.Sprintf("block %s's range %d-%d is outside the %d bytes of its markdown", block.ID, block.From, block.To, len(markdown)))
			continue
		}
		if index >= len(want.offsets) {
			continue
		}
		offset := want.offsets[index]
		if block.ID != offset.ID || block.Type != offset.Type || block.From != offset.From || block.To != offset.To {
			problems = append(problems, fmt.Sprintf("block %d is %s %s %d-%d, want %s %s %d-%d",
				index, block.ID, block.Type, block.From, block.To, offset.ID, offset.Type, offset.From, offset.To))
		}
		if offset.To <= len(want.markdown) && markdown[block.From:block.To] != want.markdown[offset.From:offset.To] {
			problems = append(problems, fmt.Sprintf("block %s's range slices %q from its markdown, want its block %q",
				block.ID, markdown[block.From:block.To], want.markdown[offset.From:offset.To]))
		}
		if wanted := want.blockTokens[block.ID]; block.Token != wanted {
			problems = append(problems, fmt.Sprintf("block %s's token %s, want %s", block.ID, block.Token, wanted))
		}
	}
	return problems
}

// nhcHolds is a pass's summary of a read that held the tree.
func nhcHolds(want nhcExpected) string {
	return fmt.Sprintf("%d bytes of markdown equal to the in-process rendering, token %s, %d blocks; every HTML value whole in its holder: %s",
		len(want.markdown), want.token, len(want.offsets), strings.Join(want.placements, "; "))
}
