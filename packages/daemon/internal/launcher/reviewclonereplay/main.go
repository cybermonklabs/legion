// Command reviewclonereplay is the real-process harness of a reviewer's own clone
// (workspace.ProvisionReviewClone) on a clone that lacks an ancestor of a ref it holds, and of the
// teardown of a reviewer's role-init whose setup fails. scripts/e2e/review-clone-refs-job.sh builds
// it from one commit of this repository and runs it in a Kubernetes Job under gVisor, and
// scripts/e2e/docs/review-clone-refs-job.md says what that Job proves. It drives each legion binary
// under test through that binary's own `legion launcher role-init`, so one harness drives a binary
// built at another commit, or the one an image carries, the same way.
//
// `reviewclonereplay state -work <dir>` builds, with the image's plain git and jj, the state every
// launch starts from, under <dir>/scenario. An origin and a shared clone replay the life of a
// branch beside the issue's, `legion/ACME-4.behavior`: fetched into the shared clone at depth one
// at b1, above a b0 the shared clone never holds, and again after its advance to b2, so the shared
// clone's .git/shallow lists both; b3, a child of b2, force-pushed over a sibling and fetched with
// no depth; the issue's branch moved to the next head under review and fetched by name; and the
// branch deleted at origin while the shared clone keeps its tracking ref at b3. The reviewer's
// clone is made as legion-v26.106.2 made one, before that branch existed, each git of it with the
// environment of that release's refresh fetch: `git clone --no-checkout --filter=blob:none` of the
// shared clone; that refresh fetch, run once there as the release ran it at a clone's making; the
// ref of the head under review; a checkout of it; and jj colocated. The fetch runs within a
// minute, in a process group of its own that the deadline kills whole, and the step records its
// exit, whether the deadline ended it, how long it ran, the peak of the container's processes but
// the harness's own while it ran and what it printed.
//
// After the deletion the step plants in the review clone, at every run, the state that refresh
// fetch left in such a clone on this history, as the workspace tests plant it: git's pack of b3's
// history above b1 (`pack-objects --revs` in the shared clone), indexed into the review clone
// (`index-pack --stdin`), and the stale tracking ref set at b3, so that the clone holds b2 and b3,
// lacks b1 and has no .git/shallow. The step does not run that fetch there: on this history the
// fetch fetches what it lacks again from inside its own fetch, process after process, and in a
// gVisor Job that loop never leaves the state within a bound (it ran to its deadline at peaks
// above 10,000 processes), while a replay of that release whose loop ended when its forks failed
// left exactly this state. The step records what the review clone holds after the plant; the
// scenario is then copied whole to <dir>/pristine, and the record written to
// <dir>/out/state.json.
//
// `reviewclonereplay binary -work <dir> -name <name> -legion <path> -source <text> [-fixed]` runs
// one legion binary over its own copy of that state (`cp -a` of <dir>/pristine back to
// <dir>/scenario, whose paths every clone's configuration names): two launches of the
// reviewer's role-init, and, for a binary expected to hold the fix (-fixed), two more whose
// provision fails on purpose, the second with a process planted in role-init's user namespace.
// Each launch runs role-init as the launcher of a gVisor issue pod runs it: the argv
// launcher.RoleInitArgv writes, its first word the binary under test, cloned into namespaces of
// its own (launcher.RoleNamespaceAttr), over a layout launcher.LayOutRole makes, with the status
// pipe as its descriptor 3. The record, <dir>/out/<name>.json, holds each launch's exit, the wait
// status on descriptor 3, stdout and stderr, the role's processes counted before, at their peak
// during and after it, the shared clone's refs and .git/shallow hashed before and after, and the
// review clone's refs after.
//
// `reviewclonereplay report -work <dir> -run <id> -harness <commit> -image <ref> -binary <name>…`
// prints the state's record and each binary's as one JSON document, the Job's result;
// scripts/e2e/review-clone-refs-job.sh judges it.
//
// `reviewclonereplay shim` is each launch's shim: it prints the directory it starts in and the
// commit `git rev-parse HEAD` reads there, then exits 0.
//
// Run under the name git, as the copy at <fault>/bin/git that a forced failure puts first on
// role-init's PATH (role-init takes the first compiled git there), it hands every call to the
// image's git but the provision's first fetch: there it starts a child in a session of its own,
// which writes its own pid first, and fails the fetch.
//
// Counting. The role's processes are those in role-init's user namespace or in one nested under
// it, the rule of the launcher's sweep (sweepUserNamespace), read through /proc/<pid>/ns/user, or
// a live thread's where the leader has exited. Each git and jj of the provision starts in a user
// namespace nested under role-init's. gVisor answers NS_GET_PARENT with ENOTTY, so no walk to a
// parent can place a nested namespace there; the harness places each process by three cases
// instead. A process in role-init's user namespace is the role's. A process in the harness's own,
// the container's, is not. A process in any other user namespace is the role's, counted as nested,
// since nothing else in the Job's container makes a user namespace. The harness holds both
// namespaces open from the start, so no namespace made later takes the number of either. It also
// counts every live process of the container but its own known ones (itself and its ancestors),
// and after a launch the two counts must agree.
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/programfile"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/workspace"
	"golang.org/x/sys/unix"
)

// The scenario's repository, issue, default branch and role, and the refs the harness reads in the
// review clone after each launch.
const (
	repository    = "acme/widgets"
	issue         = "ACME-4"
	defaultBranch = "main"
	role          = "reviewer"
	reviewHeadRef = "refs/remotes/legion/head-under-review"
	originMainRef = "refs/remotes/origin/" + defaultBranch
)

// v26UploadPack is the upload-pack legion-v26.106.2 named for a review clone: on its clone's
// command line, in the clone's remote.origin.uploadpack, and on its refresh fetch's command line.
const v26UploadPack = "git -c uploadpack.allowFilter=true upload-pack"

const (
	// v26FetchDeadline bounds legion-v26.106.2's refresh fetch at the review clone's making; its
	// whole process group is killed at it, so no process of it outlives the step.
	v26FetchDeadline = time.Minute
	// launchDeadline bounds one launch; role-init is killed at it, and its PID namespace with it.
	launchDeadline = 5 * time.Minute
	// plantWait bounds the planted launch's wait for its provision's first fetch.
	plantWait = 2 * time.Minute
	// joinWait bounds the wait for the planted process to stand in role-init's user namespace.
	joinWait = 10 * time.Second
	// holdWait bounds how long the forced failure's git holds the first fetch for the planted
	// process before it fails the fetch anyway.
	holdWait = time.Minute
	// childWait bounds the forced failure's wait for its child's pid.
	childWait = 30 * time.Second
	// settleWait bounds the wait for the processes the harness killed to be gone.
	settleWait = 5 * time.Second
	// versionWait bounds `legion version`.
	versionWait = 30 * time.Second
	// sampleEvery is how often the harness counts the processes while a step runs.
	sampleEvery = 50 * time.Millisecond
	// outputKept is how much of each end of a long output a record keeps; the log keeps it whole.
	outputKept = 3000
	// statusFD is role-init's --status-fd: the harness hands it the status pipe as its one extra
	// file, so the first descriptor after the standard three, as the launcher does.
	statusFD = 3
)

// plantedCommand is what the planted process runs once nsenter has joined role-init's user
// namespace, and childScript the forced failure's child, run as `sh -c childScript sh <pid file>`,
// which writes its own pid first. Their sleeps differ, so a record tells the two apart by command.
var plantedCommand = []string{"sleep", "600"}

const childScript = `echo $$ >"$1"; exec /bin/sleep 1800`

// The work directory's layout: the live scenario every launch reads; the scenario as the state step
// left it, copied back before each binary; each binary's own role-init layout, TMPDIR and launches;
// and the records.
const (
	scenarioDir = "scenario"
	pristineDir = "pristine"
	runsDir     = "runs"
	outDir      = "out"
	stateFile   = "state.json"
)

// The files of a forced failure's directory (layOutFault): bin/git, the copy of this program that
// stands first on role-init's PATH; the path of the image's git it hands each call to; the marker
// of the provision's first fetch; the pid the child writes; and, for the planted launch, the hold
// the harness sets, the marker the git writes once it holds the first fetch, and the release the
// harness writes once the planted process stands in role-init's user namespace. faultFailure is the
// line the git prints when it fails the fetch.
const (
	faultRealGit = "real-git"
	faultFirst   = "first-fetch"
	faultChild   = "child-pid"
	faultHold    = "hold"
	faultReached = "reached"
	faultRelease = "release"
	faultFailure = "reviewclonereplay as git: the forced failure fails the provision's first fetch"
)

// shimCwd and shimHead begin the two lines the shim prints on role-init's stdout.
const (
	shimCwd  = "reviewclonereplay shim: cwd "
	shimHead = "reviewclonereplay shim: head "
)

// The places the counting rule puts a process of the role.
const (
	placeRoleInit = "role-init"
	placeNested   = "nested"
)

func main() {
	if filepath.Base(os.Args[0]) == "git" {
		faultGit()
		return
	}
	if len(os.Args) < 2 {
		usage()
	}
	args := os.Args[2:]
	switch os.Args[1] {
	case "state":
		os.Exit(stateCommand(args))
	case "binary":
		os.Exit(binaryCommand(args))
	case "report":
		os.Exit(reportCommand(args))
	case "shim":
		shim()
	default:
		usage()
	}
}

func usage() {
	fmt.Fprint(os.Stderr, `usage: reviewclonereplay state -work <dir>
       reviewclonereplay binary -work <dir> -name <name> -legion <path> -source <text> [-fixed]
       reviewclonereplay report -work <dir> -run <id> -harness <commit> -image <ref> -binary <name>...
       reviewclonereplay shim
`)
	os.Exit(2)
}

func logf(format string, args ...any) { fmt.Printf("reviewclonereplay: "+format+"\n", args...) }

// writeRecord writes record as indented JSON to path, and answers the process's exit status: 0
// once the record is written, whatever it holds, and 1 where it could not be.
func writeRecord(path string, record any) int {
	body, err := json.MarshalIndent(record, "", "  ")
	if err == nil {
		err = os.MkdirAll(filepath.Dir(path), 0o755)
	}
	if err == nil {
		err = os.WriteFile(path, append(body, '\n'), 0o644)
	}
	if err != nil {
		logf("write %s: %v", path, err)
		return 1
	}
	logf("wrote %s", path)
	return 0
}

// stringList is a flag given once for each value.
type stringList []string

func (l *stringList) String() string     { return strings.Join(*l, ",") }
func (l *stringList) Set(v string) error { *l = append(*l, v); return nil }

// tools are the image's compiled git and jj, as role-init takes them (launcher.CompiledOnPath).
type tools struct{ git, jj string }

func imageTools() (tools, error) {
	t := tools{git: launcher.CompiledOnPath("git"), jj: launcher.CompiledOnPath("jj")}
	if t.git == "" || t.jj == "" {
		return tools{}, fmt.Errorf("PATH (%s) holds no compiled git or no compiled jj: git %q, jj %q", os.Getenv("PATH"), t.git, t.jj)
	}
	return t, nil
}

// path is role-init's PATH in a launch that forces no failure, and that of the harness's reads of
// the review clone after a launch: the directories of the image's compiled git and jj first, then
// /usr/bin and /bin.
func (t tools) path() string { return searchPath(filepath.Dir(t.git), filepath.Dir(t.jj)) }

// statePath is the PATH of every git and jj the state step runs: the directory of the image's
// compiled git first, then /usr/bin and /bin, and no directory of jj's, which the step runs by its
// path.
func (t tools) statePath() string { return searchPath(filepath.Dir(t.git)) }

// searchPath is a PATH of first, then /usr/bin and /bin, each directory once.
func searchPath(first ...string) string {
	var dirs []string
	for _, dir := range append(first, "/usr/bin", "/bin") {
		if !slices.Contains(dirs, dir) {
			dirs = append(dirs, dir)
		}
	}
	return strings.Join(dirs, string(os.PathListSeparator))
}

// harnessEnv is the environment of the harness's own git and jj: PATH; a home of the scenario's,
// with jj's configuration, state and cache homes under it and JJ_CONFIG naming the empty file
// there, as a review provision's jj has (workspace's reviewJJEnv); no global or system git
// configuration and so none of the image's; the file transport alone; and an identity of the
// harness's.
func harnessEnv(path, home string) []string {
	return []string{
		"PATH=" + path, "HOME=" + home, "XDG_CONFIG_HOME=" + filepath.Join(home, ".config"),
		"XDG_STATE_HOME=" + filepath.Join(home, ".local", "state"), "XDG_CACHE_HOME=" + filepath.Join(home, ".cache"),
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0", "GIT_ALLOW_PROTOCOL=file",
		"GIT_AUTHOR_NAME=reviewclonereplay", "GIT_AUTHOR_EMAIL=reviewclonereplay@example.invalid",
		"GIT_COMMITTER_NAME=reviewclonereplay", "GIT_COMMITTER_EMAIL=reviewclonereplay@example.invalid",
		"JJ_USER=reviewclonereplay", "JJ_EMAIL=reviewclonereplay@example.invalid",
		"JJ_CONFIG=" + filepath.Join(home, "jj-config.toml"),
	}
}

// inspectEnv is env for a git that reads what a clone holds alone: it fetches nothing the clone
// lacks from its promisor remote, so a read of a commit the clone lacks answers that it lacks it.
func inspectEnv(env []string) []string { return append(slices.Clone(env), "GIT_NO_LAZY_FETCH=1") }

// provisionEnv is what a review provision's git reads besides its runner's pins (workspace's
// reviewProvisionEnv), which legion-v26.106.2's refresh fetch ran under too: no global or system
// configuration, the pack window settings, the reviewer's own pairs, and the file transport alone.
// It sets no GIT_NO_LAZY_FETCH, so that fetch fetches lazily what it lacks.
func provisionEnv() []string {
	return append(workspace.ReviewGitEnv(slices.Concat(workspace.PackWindowConfig(), workspace.ReviewGitConfig())), "GIT_ALLOW_PROTOCOL=file")
}

// run runs argv in dir under env and answers its standard output, trimmed. A failure names the
// command, its directory and everything it printed.
func run(env []string, dir string, argv ...string) (string, error) {
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir, cmd.Env = dir, env
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("%s in %s: %w: %s", strings.Join(argv, " "), dir, err, strings.TrimSpace(stdout.String()+stderr.String()))
	}
	return strings.TrimSpace(stdout.String()), nil
}

// steps runs one step after another and keeps the first failure: once a step has failed, every
// later one does nothing and a command answers "".
type steps struct {
	env []string
	err error
}

func (s *steps) run(dir string, argv ...string) string { return s.runIn(s.env, dir, argv...) }

// runIn is run under env in place of the steps' own.
func (s *steps) runIn(env []string, dir string, argv ...string) string {
	if s.err != nil {
		return ""
	}
	out, err := run(env, dir, argv...)
	s.err = err
	return out
}

func (s *steps) do(what string, step func() error) {
	if s.err != nil {
		return
	}
	if err := step(); err != nil {
		s.err = fmt.Errorf("%s: %w", what, err)
	}
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// keepEnds is text, or its first and last outputKept bytes where it is longer than twice that.
func keepEnds(text string) string {
	if len(text) <= 2*outputKept {
		return text
	}
	return text[:outputKept] + "\n… (" + strconv.Itoa(len(text)-2*outputKept) + " bytes left out; the log holds them) …\n" + text[len(text)-outputKept:]
}

// copyTree copies from to to with `cp -a`, which keeps every mode, link and time.
func copyTree(from, to string) error {
	if out, err := exec.Command("cp", "-a", from, to).CombinedOutput(); err != nil {
		return fmt.Errorf("cp -a %s %s: %w: %s", from, to, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// commits are the scenario's commits: b1, b2 and b3 of the branch origin deleted, the head under
// review, and the default branch's commit the shared clone records.
type commits struct {
	B1   string `json:"b1"`
	B2   string `json:"b2"`
	B3   string `json:"b3"`
	Head string `json:"head"`
	Main string `json:"main"`
}

// stateRecord is the state step's record. Error is what stopped it, "" where it ran whole.
// V26FetchAtMaking is legion-v26.106.2's refresh fetch at the review clone's making, and Planted
// what the review clone holds once the state after the branch's deletion is planted in it.
type stateRecord struct {
	Error            string        `json:"error"`
	Git              string        `json:"git"`
	GitVersion       string        `json:"git_version"`
	JJ               string        `json:"jj"`
	JJVersion        string        `json:"jj_version"`
	Repository       string        `json:"repository"`
	Issue            string        `json:"issue"`
	SharedClone      string        `json:"shared_clone"`
	ReviewClone      string        `json:"review_clone"`
	StaleRef         string        `json:"stale_ref"`
	Commits          commits       `json:"commits"`
	SharedShallow    []string      `json:"shared_shallow"`
	V26FetchAtMaking *fetchRecord  `json:"v26_fetch_at_making"`
	Planted          *plantedState `json:"planted"`
}

// fetchRecord is legion-v26.106.2's refresh fetch as it ran: its argv, its exit (-1 where it was
// killed or never started), whether its deadline ended it, how long it ran, the container's
// processes but the harness's own before it, at their peak while it ran and a second after it, and
// what it printed.
type fetchRecord struct {
	Argv        []string    `json:"argv"`
	Exit        int         `json:"exit"`
	TimedOut    bool        `json:"timed_out"`
	Seconds     float64     `json:"seconds"`
	Processes   countRecord `json:"processes"`
	Output      string      `json:"output"`
	OutputLines int         `json:"output_lines"`
}

type countRecord struct {
	Before int `json:"before"`
	Peak   int `json:"peak"`
	After  int `json:"after"`
}

// plantedState is what the review clone holds after the plant, read without fetching: each of b1,
// b2 and b3 as a commit, whether it has a .git/shallow, the commit its stale ref names, and git's
// walk of every ref (`rev-list --count --all`), its exit and what it printed.
type plantedState struct {
	B1Held      bool   `json:"b1_held"`
	B2Held      bool   `json:"b2_held"`
	B3Held      bool   `json:"b3_held"`
	ShallowFile bool   `json:"shallow_file"`
	StaleRefAt  string `json:"stale_ref_at"`
	WalkExit    int    `json:"walk_exit"`
	WalkOutput  string `json:"walk_output"`
}

func stateCommand(args []string) int {
	flags := flag.NewFlagSet("state", flag.ExitOnError)
	work := flags.String("work", "", "the Job's work directory, on its disk volume")
	_ = flags.Parse(args)
	if *work == "" || flags.NArg() > 0 {
		usage()
	}
	record := buildState(*work)
	if record.Error != "" {
		logf("state: %s", record.Error)
	}
	return writeRecord(filepath.Join(*work, outDir, stateFile), record)
}

// buildState builds the scenario under work, runs legion-v26.106.2's refresh fetch at the review
// clone's making, plants the review clone's state after the branch's deletion and copies the
// scenario to pristine, as the package comment says.
func buildState(work string) (record stateRecord) {
	record = stateRecord{Repository: repository, Issue: issue}
	t, err := imageTools()
	if err != nil {
		record.Error = err.Error()
		return record
	}
	record.Git, record.JJ = t.git, t.jj
	record.GitVersion, _ = run(nil, "/", t.git, "--version")
	record.JJVersion, _ = run(nil, "/", t.jj, "--version")
	logf("state: git %s (%s), jj %s (%s)", t.git, record.GitVersion, t.jj, record.JJVersion)
	root, pristine := filepath.Join(work, scenarioDir), filepath.Join(work, pristineDir)
	if exists(root) || exists(pristine) {
		record.Error = fmt.Sprintf("%s or %s is there already: the state is built once, before every binary", root, pristine)
		return record
	}
	origin, state, home := filepath.Join(root, "origin"), filepath.Join(root, "state"), filepath.Join(root, "home")
	repo := ghrepo.MustParse(repository)
	located, err := workspace.Location(state, repo, issue)
	if err != nil {
		record.Error = err.Error()
		return record
	}
	review, err := workspace.ReviewLocation(state, repo, issue)
	if err != nil {
		record.Error = err.Error()
		return record
	}
	branch := workspace.Bookmark(issue)
	stale := branch + ".behavior"
	record.SharedClone, record.ReviewClone, record.StaleRef = located.Clone, review, "refs/remotes/origin/"+stale
	env := harnessEnv(t.statePath(), home)
	s := &steps{env: env}
	for _, dir := range []string{origin, home, located.Dir} {
		s.do("make "+dir, func() error { return os.MkdirAll(dir, 0o755) })
	}
	s.do("write the scenario's empty jj configuration", func() error {
		return os.WriteFile(filepath.Join(home, "jj-config.toml"), nil, 0o644)
	})
	g := t.git
	commit := func(body string) string {
		s.do("write origin's notes.txt", func() error { return os.WriteFile(filepath.Join(origin, "notes.txt"), []byte(body), 0o644) })
		s.run(origin, g, "add", "--all")
		s.run(origin, g, "commit", "--quiet", "--message", body)
		return s.run(origin, g, "rev-parse", "HEAD")
	}
	c := &record.Commits
	s.run(root, g, "init", "--quiet", "--initial-branch="+defaultBranch, origin)
	base := commit("base\n")
	s.run(origin, g, "checkout", "--quiet", "-b", branch)
	first := commit("base\nfirst\n")
	s.run(root, g, "clone", "--quiet", "--branch", branch, origin, located.Clone)
	// The review clone as legion-v26.106.2 made one, before the branch beside the issue's existed:
	// every commit and tree of the shared clone's history, with no shallow root. Each git of it runs
	// with the environment of that release's refresh fetch, and the fetch runs once right after the
	// clone, before the ref of the head, the checkout and jj, as the release ran it at a clone's
	// making. A fetch that does not complete stops nothing here: the record says so, and the Job's
	// verdict fails on it.
	v26Env := append(slices.Clone(env), provisionEnv()...)
	parent := filepath.Dir(review)
	s.do("make "+parent, func() error { return os.MkdirAll(parent, 0o700) })
	s.runIn(v26Env, parent, g, "clone", "--quiet", "--no-checkout", "--filter=blob:none", "--upload-pack="+v26UploadPack,
		"--config", "remote.origin.uploadpack="+v26UploadPack, "file://"+located.Clone, review)
	if s.err == nil {
		making := v26Fetch(ownPIDs(), v26Env, g, review)
		record.V26FetchAtMaking = &making
	}
	s.runIn(v26Env, review, g, "update-ref", reviewHeadRef, first)
	s.runIn(v26Env, review, g, "checkout", "--quiet", "--detach", first)
	s.run(parent, t.jj, "git", "init", "--colocate", review)
	// The branch beside the issue's at b1, above b0, which the shared clone's depth-one fetch never
	// takes.
	s.run(origin, g, "checkout", "--quiet", "-b", stale, base)
	commit("base\nb0\n")
	c.B1 = commit("base\nb0\nb1\n")
	s.run(origin, g, "checkout", "--quiet", branch)
	s.run(located.Clone, g, "fetch", "--quiet", "--depth", "1", "origin", stale)
	// Its advance to b2, and the same depth-one fetch.
	s.run(origin, g, "checkout", "--quiet", stale)
	c.B2 = commit("base\nb0\nb1\nb2\n")
	s.run(origin, g, "checkout", "--quiet", branch)
	s.run(located.Clone, g, "fetch", "--quiet", "--depth", "1", "origin", stale)
	// b3, a child of b2, force-pushed over a sibling of its own, and a fetch with no depth.
	s.run(origin, g, "checkout", "--quiet", stale)
	commit("base\nb0\nb1\nb2\nb3a\n")
	s.run(origin, g, "reset", "--quiet", "--hard", c.B2)
	c.B3 = commit("base\nb0\nb1\nb2\nb3\n")
	s.run(origin, g, "checkout", "--quiet", branch)
	s.run(located.Clone, g, "fetch", "--quiet", "--prune", "origin")
	// The issue's branch moves to the next head under review, fetched by name.
	c.Head = commit("base\nfirst\nsecond\n")
	s.run(located.Clone, g, "fetch", "--quiet", "origin", branch)
	// The branch leaves origin; the shared clone keeps its tracking ref.
	s.run(origin, g, "branch", "--quiet", "-D", stale)
	c.Main = s.run(located.Clone, g, "rev-parse", originMainRef)
	tracked := s.run(located.Clone, g, "rev-parse", record.StaleRef)
	if s.err != nil {
		record.Error = s.err.Error()
		return record
	}
	shallow, err := os.ReadFile(filepath.Join(located.Clone, ".git", "shallow"))
	record.SharedShallow = strings.Fields(string(shallow))
	logf("state: b1 %s, b2 %s, b3 %s, the head %s, main %s; the shared clone's .git/shallow %q", c.B1, c.B2, c.B3, c.Head, c.Main, record.SharedShallow)
	if err != nil || tracked != c.B3 || !slices.Contains(record.SharedShallow, c.B1) || !slices.Contains(record.SharedShallow, c.B2) {
		record.Error = fmt.Sprintf("the shared clone's %s stands at %s and its .git/shallow lists %q (%v), want b3 %s, and b1 and b2 listed", record.StaleRef, tracked, record.SharedShallow, err, c.B3)
		return record
	}
	// The state legion-v26.106.2's refresh fetch left in the review clone after the deletion,
	// planted at every run in place of that fetch (the package comment), then read back.
	plantErr := plantStaleBranch(env, g, located.Clone, review, *c, record.StaleRef)
	planted := readPlantedState(env, g, review, *c, record.StaleRef)
	record.Planted = &planted
	logf("state: after the plant the review clone holds b1 %t, b2 %t, b3 %t, a .git/shallow %t, %s at %q; rev-list --count --all exits %d: %s",
		planted.B1Held, planted.B2Held, planted.B3Held, planted.ShallowFile, record.StaleRef, planted.StaleRefAt, planted.WalkExit, planted.WalkOutput)
	if plantErr != nil {
		record.Error = fmt.Sprintf("plant the review clone's state after the branch's deletion: %v", plantErr)
		return record
	}
	if err := copyTree(root, pristine); err != nil {
		record.Error = err.Error()
	}
	return record
}

// v26Fetch runs legion-v26.106.2's refresh fetch in the review clone at review, as that release
// ran it at a clone's making (fetchForReview), with env, in a process group of its own that
// v26FetchDeadline kills whole, and counts the container's processes but known before it, every
// sampleEvery while it runs and a second after it. The group is killed once more after the fetch,
// whatever ended it, so no process of its own is left to the steps after it.
func v26Fetch(known map[int]bool, env []string, git, review string) fetchRecord {
	record := fetchRecord{Exit: -1, Argv: []string{git, "--git-dir=" + filepath.Join(review, ".git"), "fetch", "--quiet", "--no-tags", "--prune",
		"--recurse-submodules=no", "--upload-pack=" + v26UploadPack, "origin", "+refs/remotes/origin/*:refs/remotes/origin/*"}}
	ctx, cancel := context.WithTimeout(context.Background(), v26FetchDeadline)
	defer cancel()
	cmd := exec.CommandContext(ctx, record.Argv[0], record.Argv[1:]...)
	cmd.Dir, cmd.Env = review, env
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 2 * time.Second
	record.Processes.Before = countContainer(known)
	stop, peaks := make(chan struct{}), make(chan int, 1)
	go func() { peaks <- peakContainer(known, stop) }()
	began := time.Now()
	err := cmd.Run()
	record.Seconds = time.Since(began).Seconds()
	record.TimedOut = ctx.Err() != nil
	if cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	close(stop)
	record.Processes.Peak = max(<-peaks, record.Processes.Before)
	time.Sleep(time.Second)
	record.Processes.After = countContainer(known)
	if cmd.ProcessState != nil {
		record.Exit = cmd.ProcessState.ExitCode()
	}
	text := output.String()
	record.Output, record.OutputLines = keepEnds(text), strings.Count(text, "\n")
	logf("state: legion-v26.106.2's refresh fetch at the review clone's making: %s", strings.Join(record.Argv, " "))
	logf("state: it ended in %.1f s, exit %d (%v), deadline reached %t; the container's processes: before %d, peak %d, after %d; it printed %d lines:",
		record.Seconds, record.Exit, err, record.TimedOut, record.Processes.Before, record.Processes.Peak, record.Processes.After, record.OutputLines)
	fmt.Print(text)
	return record
}

// plantStaleBranch puts into the review clone at review what legion-v26.106.2's refresh fetch left
// in such a clone after the branch's deletion, as the workspace tests plant it (plantStaleBranch,
// packInto): git's pack of the commits `rev-list <b3> ^<b1>` lists in the shared clone at shared
// (`pack-objects --revs`), indexed into the review clone (`index-pack --stdin`), and staleRef set
// at b3. b2, the oldest commit of that range, still names its parent b1, so the clone then holds a
// commit whose parent it lacks. Each git of the review clone runs with GIT_NO_LAZY_FETCH, so none
// fetches from the shared clone what the review clone lacks.
func plantStaleBranch(env []string, git, shared, review string, c commits, staleRef string) error {
	var stderr bytes.Buffer
	pack := exec.Command(git, "pack-objects", "--revs", "--stdout")
	pack.Dir, pack.Env, pack.Stdin, pack.Stderr = shared, env, strings.NewReader(c.B3+"\n^"+c.B1+"\n"), &stderr
	packed, err := pack.Output()
	if err != nil {
		return fmt.Errorf("git pack-objects --revs of %s ^%s in %s: %w: %s", c.B3, c.B1, shared, err, strings.TrimSpace(stderr.String()))
	}
	inspect := inspectEnv(env)
	index := exec.Command(git, "index-pack", "--stdin")
	index.Dir, index.Env, index.Stdin = review, inspect, bytes.NewReader(packed)
	indexed, err := index.CombinedOutput()
	if err != nil {
		return fmt.Errorf("git index-pack --stdin of %s ^%s in %s: %w: %s", c.B3, c.B1, review, err, strings.TrimSpace(string(indexed)))
	}
	logf("state: the pack of %s ^%s, %d bytes, indexed into the review clone: %s", c.B3, c.B1, len(packed), strings.TrimSpace(string(indexed)))
	_, err = run(inspect, review, git, "update-ref", staleRef, c.B3)
	return err
}

func readPlantedState(env []string, git, review string, c commits, staleRef string) plantedState {
	inspect := inspectEnv(env)
	held := func(commit string) bool {
		_, err := run(inspect, review, git, "cat-file", "-e", commit+"^{commit}")
		return err == nil
	}
	record := plantedState{B1Held: held(c.B1), B2Held: held(c.B2), B3Held: held(c.B3), WalkExit: -1}
	record.ShallowFile = exists(filepath.Join(review, ".git", "shallow"))
	record.StaleRefAt, _ = run(inspect, review, git, "rev-parse", "--verify", "--quiet", staleRef)
	walk := exec.Command(git, "rev-list", "--count", "--all")
	walk.Dir, walk.Env = review, inspect
	out, _ := walk.CombinedOutput()
	if walk.ProcessState != nil {
		record.WalkExit = walk.ProcessState.ExitCode()
	}
	record.WalkOutput = strings.TrimSpace(string(out))
	return record
}

// nsID names a namespace by the device and inode of its file, as the launcher's sweep compares
// them (sameStat).
type nsID struct{ dev, ino uint64 }

func nsOfPath(path string) (nsID, error) {
	var stat unix.Stat_t
	if err := unix.Stat(path, &stat); err != nil {
		return nsID{}, err
	}
	return nsID{dev: uint64(stat.Dev), ino: stat.Ino}, nil
}

func nsOfFile(file *os.File) (nsID, error) {
	var stat unix.Stat_t
	if err := unix.Fstat(int(file.Fd()), &stat); err != nil {
		return nsID{}, err
	}
	return nsID{dev: uint64(stat.Dev), ino: stat.Ino}, nil
}

// procStat is the state and the parent of the process or thread whose stat file is path, read
// after the last `)`, since the command name before it may hold spaces and parentheses.
func procStat(path string) (state byte, parent int, ok bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, 0, false
	}
	end := bytes.LastIndexByte(raw, ')')
	if end < 0 {
		return 0, 0, false
	}
	fields := strings.Fields(string(raw[end+1:]))
	if len(fields) < 2 || fields[0] == "" {
		return 0, 0, false
	}
	parent, err = strconv.Atoi(fields[1])
	return fields[0][0], parent, err == nil
}

func liveState(state byte) bool { return state != 'Z' && state != 'X' }

// userNamespaceLink is the user namespace link of the live process pid: its own, or a live
// thread's where its thread-group leader has exited ahead of its other threads, as the launcher's
// sweep reads it (inUserNamespace, liveTask). It is false for a process that is gone or has no live
// thread, a zombie among them.
func userNamespaceLink(pid int) (string, bool) {
	dir := "/proc/" + strconv.Itoa(pid)
	state, _, ok := procStat(dir + "/stat")
	if !ok {
		return "", false
	}
	if liveState(state) {
		return dir + "/ns/user", true
	}
	tasks, err := os.ReadDir(dir + "/task")
	if err != nil {
		return "", false
	}
	for _, task := range tasks {
		if state, _, ok := procStat(dir + "/task/" + task.Name() + "/stat"); ok && liveState(state) {
			return dir + "/task/" + task.Name() + "/ns/user", true
		}
	}
	return "", false
}

// ownPIDs is the harness's own known processes: itself and each of its ancestors, the Job's shell
// among them, which no count includes.
func ownPIDs() map[int]bool {
	known := map[int]bool{}
	for pid := os.Getpid(); pid > 0 && !known[pid]; {
		known[pid] = true
		_, parent, ok := procStat("/proc/" + strconv.Itoa(pid) + "/stat")
		if !ok {
			break
		}
		pid = parent
	}
	return known
}

func procPIDs() ([]int, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	var pids []int
	for _, entry := range entries {
		if pid, err := strconv.Atoi(entry.Name()); err == nil {
			pids = append(pids, pid)
		}
	}
	return pids, nil
}

// countContainer is how many live processes the container runs but known, -1 where /proc cannot be
// listed.
func countContainer(known map[int]bool) int {
	pids, err := procPIDs()
	if err != nil {
		return -1
	}
	count := 0
	for _, pid := range pids {
		if _, live := userNamespaceLink(pid); live && !known[pid] {
			count++
		}
	}
	return count
}

func peakContainer(known map[int]bool, stop <-chan struct{}) int {
	ticks := time.NewTicker(sampleEvery)
	defer ticks.Stop()
	peak := 0
	for {
		peak = max(peak, countContainer(known))
		select {
		case <-stop:
			return peak
		case <-ticks.C:
		}
	}
}

// process is one process a census names: its pid in the container, its command name and command
// line, the place the counting rule put it, and the error that kept its user namespace unread.
type process struct {
	PID     int    `json:"pid"`
	Comm    string `json:"comm"`
	Cmdline string `json:"cmdline"`
	Place   string `json:"place,omitempty"`
	Error   string `json:"error,omitempty"`
}

func describe(pid int) process {
	p := process{PID: pid}
	dir := "/proc/" + strconv.Itoa(pid)
	if comm, err := os.ReadFile(dir + "/comm"); err == nil {
		p.Comm = strings.TrimSpace(string(comm))
	}
	if cmdline, err := os.ReadFile(dir + "/cmdline"); err == nil {
		p.Cmdline = strings.TrimSpace(strings.ReplaceAll(string(cmdline), "\x00", " "))
	}
	return p
}

// namespaces are the user namespaces the counting rule places a process by: the harness's own, the
// container's, and role-init's, held open from role-init's start; role is zero before a launch.
type namespaces struct{ own, role nsID }

// censusRecord is one count of the container's live processes but the harness's own: Role by the
// counting rule, Container all of them. Where the census is detailed, Processes are the role's,
// each with its place, Others the rest, and Unread those whose user namespace could not be read,
// which Container counts and Role does not, so the two counts then disagree.
type censusRecord struct {
	Role      int       `json:"role"`
	Container int       `json:"container"`
	Processes []process `json:"processes,omitempty"`
	Others    []process `json:"others,omitempty"`
	Unread    []process `json:"unread,omitempty"`
	Error     string    `json:"error,omitempty"`
}

func takeCensus(known map[int]bool, ns namespaces, detailed bool) censusRecord {
	var census censusRecord
	pids, err := procPIDs()
	if err != nil {
		census.Error = fmt.Sprintf("list /proc: %v", err)
		census.Role, census.Container = -1, -1
		return census
	}
	for _, pid := range pids {
		if known[pid] {
			continue
		}
		link, live := userNamespaceLink(pid)
		if !live {
			continue
		}
		id, err := nsOfPath(link)
		switch {
		case errors.Is(err, fs.ErrNotExist), errors.Is(err, syscall.ESRCH):
			continue // it ended since the listing
		case err != nil:
			census.Container++
			if detailed {
				p := describe(pid)
				p.Error = err.Error()
				census.Unread = append(census.Unread, p)
			}
			continue
		}
		census.Container++
		place := placeNested
		switch {
		case id == ns.own:
			if detailed {
				census.Others = append(census.Others, describe(pid))
			}
			continue
		case ns.role != (nsID{}) && id == ns.role:
			place = placeRoleInit
		}
		census.Role++
		if detailed {
			p := describe(pid)
			p.Place = place
			census.Processes = append(census.Processes, p)
		}
	}
	return census
}

// peakRecord is the most processes a census counted while a launch ran, by each count.
type peakRecord struct {
	Role      int `json:"role"`
	Container int `json:"container"`
}

func samplePeak(known map[int]bool, ns namespaces, stop <-chan struct{}) peakRecord {
	ticks := time.NewTicker(sampleEvery)
	defer ticks.Stop()
	var peak peakRecord
	for {
		census := takeCensus(known, ns, false)
		peak = peakRecord{Role: max(peak.Role, census.Role), Container: max(peak.Container, census.Container)}
		select {
		case <-stop:
			return peak
		case <-ticks.C:
		}
	}
}

// treeHash is the SHA-256 of each of names under root, in order: each directory's whole tree, each
// file's path, length and bytes, and the absence of a name that is not there.
func treeHash(root string, names ...string) (string, error) {
	sum := sha256.New()
	for _, name := range names {
		top := filepath.Join(root, name)
		err := filepath.WalkDir(top, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				if path == top && errors.Is(err, fs.ErrNotExist) {
					fmt.Fprintf(sum, "absent %s\n", name)
					return nil
				}
				return err
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			if entry.IsDir() {
				fmt.Fprintf(sum, "directory %s\n", rel)
				return nil
			}
			body, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			fmt.Fprintf(sum, "file %s %d\n", rel, len(body))
			sum.Write(body)
			return nil
		})
		if err != nil {
			return "", err
		}
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}

// binaryRecord is one binary's record: its name, where it came from, its path, whether it is
// expected to hold the fix, its `legion version`, what stopped its step, "" where it ran, and each
// launch.
type binaryRecord struct {
	Name     string         `json:"name"`
	Source   string         `json:"source"`
	Legion   string         `json:"legion"`
	Fixed    bool           `json:"fixed"`
	Version  string         `json:"version"`
	Error    string         `json:"error"`
	Launches []launchRecord `json:"launches"`
}

// launchKind is what a launch does: a plain one, the forced failure, or the forced failure with a
// process planted in role-init's user namespace.
type launchKind string

const (
	launchPlain   launchKind = "plain"
	launchForced  launchKind = "forced failure"
	launchPlanted launchKind = "forced failure with a planted leak"
)

// launchRecord is one launch of role-init as it ran. Exit is role-init's own (-1 where a signal
// ended it, Signal naming it), StatusFD what it wrote on descriptor 3, and ShimExit and ShimSignal
// the wait status read from it, none where it wrote none. Before, After and AfterKill are the
// censuses before role-init started, once it had exited and been reaped (settle), and once the
// harness had killed every process the counting rule found after it (Killed, by pid).
// RemakeLines are the lines of stderr that say the review clone is made again, VerifiedLines those
// that say where it stands, each with its index among stderr's lines. Error is what kept the
// harness from running the launch whole, "" where it did.
type launchRecord struct {
	N             int           `json:"n"`
	Kind          launchKind    `json:"kind"`
	Argv          []string      `json:"argv"`
	Env           []string      `json:"env"`
	Error         string        `json:"error"`
	Seconds       float64       `json:"seconds"`
	TimedOut      bool          `json:"timed_out"`
	Exit          int           `json:"exit"`
	Signal        string        `json:"signal"`
	StatusFD      string        `json:"status_fd"`
	ShimExit      *int          `json:"shim_exit"`
	ShimSignal    string        `json:"shim_signal"`
	ShimCwd       string        `json:"shim_cwd"`
	ShimHead      string        `json:"shim_head"`
	RemakeLines   []indexedLine `json:"remake_lines"`
	VerifiedLines []indexedLine `json:"verified_lines"`
	Before        censusRecord  `json:"before"`
	Peak          peakRecord    `json:"peak"`
	After         censusRecord  `json:"after"`
	Killed        []int         `json:"killed"`
	AfterKill     censusRecord  `json:"after_kill"`
	SharedBefore  string        `json:"shared_before"`
	SharedAfter   string        `json:"shared_after"`
	Refs          refsRecord    `json:"refs"`
	Fault         *faultRecord  `json:"fault,omitempty"`
	Planted       *plantRecord  `json:"planted,omitempty"`
	Stdout        string        `json:"stdout"`
	Stderr        string        `json:"stderr"`
}

type indexedLine struct {
	Index int    `json:"index"`
	Text  string `json:"text"`
}

// refsRecord is the review clone's refs after a launch, "" for a ref it does not hold: the head
// under review, the default branch's, and the stale ref of the branch origin deleted.
type refsRecord struct {
	HeadUnderReview string `json:"head_under_review"`
	OriginMain      string `json:"origin_main"`
	StaleRef        string `json:"stale_ref"`
}

// faultRecord is what a forced failure's git left: whether it met the provision's first fetch, the
// pid its child wrote (in role-init's PID namespace), and, for the planted launch, whether the
// harness set the hold, the git held the fetch and the harness released it.
type faultRecord struct {
	FirstFetch bool   `json:"first_fetch"`
	ChildPID   string `json:"child_pid"`
	Held       bool   `json:"held"`
	Reached    bool   `json:"reached"`
	Released   bool   `json:"released"`
}

// plantRecord is the planted process as the harness started it: whether the provision reached its
// first fetch, nsenter's argv, whether it started and whether it stood in role-init's user
// namespace before the harness released the fetch, whether the harness had to end it by the pid it
// kept because the rule's kill did not, and what went wrong.
type plantRecord struct {
	Reached         bool     `json:"reached"`
	Argv            []string `json:"argv"`
	Started         bool     `json:"started"`
	Joined          bool     `json:"joined"`
	KilledByKeptPID bool     `json:"killed_by_kept_pid"`
	Error           string   `json:"error"`
}

func binaryCommand(args []string) int {
	flags := flag.NewFlagSet("binary", flag.ExitOnError)
	work := flags.String("work", "", "the Job's work directory, on its disk volume")
	name := flags.String("name", "", "the binary's name in the result")
	legion := flags.String("legion", "", "the legion binary under test")
	source := flags.String("source", "", "where the binary came from: a commit built here, or an image")
	fixed := flags.Bool("fixed", false, "the binary is expected to hold the fix: run the forced failure and the planted leak too")
	_ = flags.Parse(args)
	if *work == "" || !regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`).MatchString(*name) || *legion == "" || flags.NArg() > 0 {
		usage()
	}
	record := runBinary(*work, *name, *legion, *source, *fixed)
	if record.Error != "" {
		logf("binary %s: %s", *name, record.Error)
	}
	return writeRecord(filepath.Join(*work, outDir, *name+".json"), record)
}

// binaryRun is one binary's launches: the work directory, this binary's own directory under it,
// the binary and this program, the image's tools, the state's record, role-init's cover and
// TMPDIR, the harness's own processes and user namespace, and the environment of its reads of the
// review clone.
type binaryRun struct {
	dir, legion, self string
	tools             tools
	state             stateRecord
	cover             launcher.RoleCover
	tmp               string
	known             map[int]bool
	own               nsID
	inspect           []string
}

func runBinary(work, name, legion, source string, fixed bool) binaryRecord {
	record := binaryRecord{Name: name, Source: source, Legion: legion, Fixed: fixed}
	fail := func(err error) binaryRecord {
		record.Error = err.Error()
		return record
	}
	logf("binary %s: %s, %s", name, source, legion)
	raw, err := os.ReadFile(filepath.Join(work, outDir, stateFile))
	if err != nil {
		return fail(fmt.Errorf("read the state step's record: %w", err))
	}
	var state stateRecord
	if err := json.Unmarshal(raw, &state); err != nil {
		return fail(fmt.Errorf("read the state step's record: %w", err))
	}
	if state.Error != "" {
		return fail(fmt.Errorf("the state step failed: %s", state.Error))
	}
	t, err := imageTools()
	if err != nil {
		return fail(err)
	}
	self, err := os.Executable()
	if err != nil {
		return fail(fmt.Errorf("find this program: %w", err))
	}
	ctx, cancel := context.WithTimeout(context.Background(), versionWait)
	version, err := exec.CommandContext(ctx, legion, "version").CombinedOutput()
	cancel()
	record.Version = strings.TrimSpace(string(version))
	if err != nil {
		record.Version = fmt.Sprintf("unread: %v: %s", err, record.Version)
	}
	logf("binary %s: legion version: %s", name, record.Version)
	ownFile, err := os.Open("/proc/self/ns/user")
	if err != nil {
		return fail(fmt.Errorf("hold the container's user namespace: %w", err))
	}
	defer func() { _ = ownFile.Close() }()
	own, err := nsOfFile(ownFile)
	if err != nil {
		return fail(fmt.Errorf("read the container's user namespace: %w", err))
	}
	scenario := filepath.Join(work, scenarioDir)
	if err := os.RemoveAll(scenario); err != nil {
		return fail(fmt.Errorf("clear the scenario the binary before left: %w", err))
	}
	if err := copyTree(filepath.Join(work, pristineDir), scenario); err != nil {
		return fail(err)
	}
	dir := filepath.Join(work, runsDir, name)
	if exists(dir) {
		return fail(fmt.Errorf("%s is there already: each binary's name is its own", dir))
	}
	cover, err := launcher.LayOutRole(filepath.Join(dir, "layout"), role)
	if err != nil {
		return fail(fmt.Errorf("lay out role-init's cover: %w", err))
	}
	b := &binaryRun{
		dir: dir, legion: legion, self: self, tools: t, state: state, cover: cover,
		tmp: filepath.Join(dir, "tmp"), known: ownPIDs(), own: own,
		inspect: inspectEnv(harnessEnv(t.path(), filepath.Join(scenario, "home"))),
	}
	kinds := []launchKind{launchPlain, launchPlain}
	if fixed {
		kinds = append(kinds, launchForced, launchPlanted)
	}
	for i, kind := range kinds {
		launch := b.launch(i+1, kind)
		logLaunch(name, launch)
		record.Launches = append(record.Launches, launch)
	}
	return record
}

// launch runs launch n, of kind, and records it.
func (b *binaryRun) launch(n int, kind launchKind) launchRecord {
	record := launchRecord{N: n, Kind: kind, Exit: -1}
	fail := func(format string, args ...any) launchRecord {
		record.Error = fmt.Sprintf(format, args...)
		return record
	}
	dir := filepath.Join(b.dir, "launch-"+strconv.Itoa(n))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fail("make %s: %v", dir, err)
	}
	path, fault := b.tools.path(), ""
	if kind != launchPlain {
		fault = filepath.Join(dir, "fault")
		if err := layOutFault(fault, b.self, b.tools.git, kind == launchPlanted); err != nil {
			return fail("lay out the forced failure: %v", err)
		}
		path = filepath.Join(fault, "bin") + string(os.PathListSeparator) + path
	}
	argv, err := launcher.RoleInitArgv(launcher.RoleInitConfig{
		RoleCover: b.cover, Role: role, Generation: uint64(n), StatusFD: statusFD, Argv: []string{b.self, "shim"},
	})
	if err != nil {
		return fail("write role-init's argv: %v", err)
	}
	argv[0] = b.legion
	record.Argv = argv
	record.Env = []string{
		"LEGION_WORKSPACE=" + b.state.ReviewClone,
		"LEGION_ISSUE=" + issue,
		"LEGION_DEFAULT_BRANCH=" + defaultBranch,
		workspace.ReviewHeadEnv + "=" + b.state.Commits.Head,
		"TMPDIR=" + b.tmp,
		"HOME=" + b.cover.Home,
		"PATH=" + path,
	}
	record.SharedBefore = b.sharedRecord()
	record.Before = takeCensus(b.known, namespaces{own: b.own}, true)
	stdoutPath, stderrPath := filepath.Join(dir, "role-init.stdout"), filepath.Join(dir, "role-init.stderr")
	stdout, err := os.Create(stdoutPath)
	if err != nil {
		return fail("make role-init's stdout: %v", err)
	}
	defer func() { _ = stdout.Close() }()
	stderr, err := os.Create(stderrPath)
	if err != nil {
		return fail("make role-init's stderr: %v", err)
	}
	defer func() { _ = stderr.Close() }()
	attr, err := launcher.RoleNamespaceAttr()
	if err != nil {
		return fail("role-init's namespaces: %v", err)
	}
	read, write, err := os.Pipe()
	if err != nil {
		return fail("role-init's status pipe: %v", err)
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env, cmd.Stdout, cmd.Stderr = record.Env, stdout, stderr
	cmd.ExtraFiles = []*os.File{write}
	cmd.SysProcAttr = attr
	began := time.Now()
	err = cmd.Start()
	_ = write.Close()
	if err != nil {
		_ = read.Close()
		return fail("start role-init: %v", err)
	}
	ns := namespaces{own: b.own}
	if held, err := os.Open("/proc/" + strconv.Itoa(cmd.Process.Pid) + "/ns/user"); err != nil {
		record.Error = fmt.Sprintf("hold role-init's user namespace: %v", err)
	} else {
		defer func() { _ = held.Close() }()
		if ns.role, err = nsOfFile(held); err != nil {
			record.Error = fmt.Sprintf("read role-init's user namespace: %v", err)
		}
	}
	stopSampling, peaks := make(chan struct{}), make(chan peakRecord, 1)
	go func() { peaks <- samplePeak(b.known, ns, stopSampling) }()
	var status []byte
	ended := make(chan struct{})
	go func() {
		status, _ = io.ReadAll(read)
		_ = read.Close()
		_ = cmd.Wait()
		close(ended)
	}()
	deadline := time.AfterFunc(launchDeadline, func() { _ = cmd.Process.Kill() })
	var planted *plantedProcess
	if kind == launchPlanted {
		planted = plant(fault, cmd.Process.Pid, ns.role, ended)
		record.Planted = &planted.record
	}
	<-ended
	record.TimedOut = !deadline.Stop()
	record.Seconds = time.Since(began).Seconds()
	close(stopSampling)
	peak := <-peaks
	record.Exit = cmd.ProcessState.ExitCode()
	if wait, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && wait.Signaled() {
		record.Signal = wait.Signal().String()
	}
	record.StatusFD = string(status)
	if value, err := strconv.ParseUint(strings.TrimSpace(record.StatusFD), 10, 32); err == nil {
		wait := syscall.WaitStatus(value)
		code := wait.ExitStatus()
		record.ShimExit = &code
		if wait.Signaled() {
			record.ShimSignal = wait.Signal().String()
		}
	}
	record.After = b.settle(ns, record.Before)
	record.Peak = peakRecord{
		Role:      max(peak.Role, record.Before.Role, record.After.Role),
		Container: max(peak.Container, record.Before.Container, record.After.Container),
	}
	// Every process the rule found after role-init is ended here, so no launch starts beside one an
	// earlier launch left; the planted process is found and ended this way, never by the pid the
	// harness kept.
	for _, p := range record.After.Processes {
		if err := syscall.Kill(p.PID, syscall.SIGKILL); err == nil {
			record.Killed = append(record.Killed, p.PID)
		}
	}
	if planted != nil {
		planted.end()
	}
	record.AfterKill = b.settle(ns, record.Before)
	record.SharedAfter = b.sharedRecord()
	record.Refs = b.reviewRefs()
	out, _ := os.ReadFile(stdoutPath)
	record.Stdout = string(out)
	for _, line := range strings.Split(record.Stdout, "\n") {
		if cwd, ok := strings.CutPrefix(line, shimCwd); ok {
			record.ShimCwd = cwd
		}
		if head, ok := strings.CutPrefix(line, shimHead); ok {
			record.ShimHead = head
		}
	}
	errOut, _ := os.ReadFile(stderrPath)
	record.Stderr = string(errOut)
	for i, line := range strings.Split(record.Stderr, "\n") {
		if strings.Contains(line, "made again") {
			record.RemakeLines = append(record.RemakeLines, indexedLine{Index: i, Text: line})
		}
		if strings.Contains(line, " verified at ") {
			record.VerifiedLines = append(record.VerifiedLines, indexedLine{Index: i, Text: line})
		}
	}
	if fault != "" {
		record.Fault = readFault(fault)
	}
	return record
}

// settle waits up to settleWait for the counts to come back to before's, and answers the last
// census: after role-init's exit, for the end of its PID namespace to have taken the processes of
// the role in it; after the harness's kill, for the processes it killed to be gone. A process that
// outlives the wait, as the planted one does role-init, is in the census it answers.
func (b *binaryRun) settle(ns namespaces, before censusRecord) censusRecord {
	until := time.Now().Add(settleWait)
	for {
		census := takeCensus(b.known, ns, true)
		if (census.Role == before.Role && census.Container == before.Container) || !time.Now().Before(until) {
			return census
		}
		time.Sleep(sampleEvery)
	}
}

// sharedRecord is the hash of the shared clone's refs and .git/shallow, "" where they cannot be
// read.
func (b *binaryRun) sharedRecord() string {
	sum, err := treeHash(b.state.SharedClone, ".git/refs", ".git/packed-refs", ".git/shallow")
	if err != nil {
		logf("hash the shared clone's refs and .git/shallow: %v", err)
		return ""
	}
	return sum
}

func (b *binaryRun) reviewRefs() refsRecord {
	read := func(ref string) string {
		at, err := run(b.inspect, b.state.ReviewClone, b.tools.git, "rev-parse", "--verify", "--quiet", ref)
		if err != nil {
			return ""
		}
		return at
	}
	return refsRecord{HeadUnderReview: read(reviewHeadRef), OriginMain: read(originMainRef), StaleRef: read(b.state.StaleRef)}
}

// layOutFault makes a forced failure's directory: this program copied to bin/git, the image's git
// it hands each call to, and, for the planted launch, the hold.
func layOutFault(dir, self, git string, hold bool) error {
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		return err
	}
	body, err := os.ReadFile(self)
	if err != nil {
		return err
	}
	if err := programfile.Write(filepath.Join(bin, "git"), os.O_TRUNC, 0o755, bytes.NewReader(body)); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, faultRealGit), []byte(git+"\n"), 0o644); err != nil {
		return err
	}
	if hold {
		return os.WriteFile(filepath.Join(dir, faultHold), nil, 0o644)
	}
	return nil
}

func readFault(dir string) *faultRecord {
	child, _ := os.ReadFile(filepath.Join(dir, faultChild))
	return &faultRecord{
		FirstFetch: exists(filepath.Join(dir, faultFirst)),
		ChildPID:   strings.TrimSpace(string(child)),
		Held:       exists(filepath.Join(dir, faultHold)),
		Reached:    exists(filepath.Join(dir, faultReached)),
		Released:   exists(filepath.Join(dir, faultRelease)),
	}
}

// plantedProcess is the process the planted launch starts in role-init's user namespace, and the
// end of the harness's wait for it.
type plantedProcess struct {
	cmd    *exec.Cmd
	done   chan struct{}
	stderr *os.File
	record plantRecord
}

// plant waits for the forced failure's git to hold the provision's first fetch, then starts one
// process in role-init's user namespace alone, keeping the container's PID namespace, which
// role-init's kill(-1) does not reach: `nsenter --user=/proc/<role-init>/ns/user
// --preserve-credentials sleep 600`. It releases the fetch once that process stands in role's
// namespace, or once it gives up, so the provision then fails with the process running. ended is
// role-init's end.
func plant(fault string, roleInit int, role nsID, ended <-chan struct{}) *plantedProcess {
	p := &plantedProcess{}
	defer func() { _ = os.WriteFile(filepath.Join(fault, faultRelease), nil, 0o644) }()
	timeout := time.After(plantWait)
	for !exists(filepath.Join(fault, faultReached)) {
		select {
		case <-ended:
			p.record.Error = "role-init ended before its provision's first fetch"
			return p
		case <-timeout:
			p.record.Error = fmt.Sprintf("the provision reached no first fetch within %s", plantWait)
			return p
		case <-time.After(10 * time.Millisecond):
		}
	}
	p.record.Reached = true
	nsenter, err := exec.LookPath("nsenter")
	if err != nil {
		p.record.Error = err.Error()
		return p
	}
	p.record.Argv = append([]string{nsenter, "--user=/proc/" + strconv.Itoa(roleInit) + "/ns/user", "--preserve-credentials"}, plantedCommand...)
	if p.stderr, err = os.Create(filepath.Join(fault, "planted.stderr")); err != nil {
		p.record.Error = err.Error()
		return p
	}
	cmd := exec.Command(p.record.Argv[0], p.record.Argv[1:]...)
	cmd.Stderr = p.stderr
	if err := cmd.Start(); err != nil {
		p.record.Error = fmt.Sprintf("start nsenter: %v", err)
		return p
	}
	p.cmd, p.done, p.record.Started = cmd, make(chan struct{}), true
	go func() { _ = cmd.Wait(); close(p.done) }()
	link := "/proc/" + strconv.Itoa(cmd.Process.Pid) + "/ns/user"
	until := time.After(joinWait)
	for {
		if id, err := nsOfPath(link); err == nil && id == role {
			p.record.Joined = true
			return p
		}
		select {
		case <-p.done:
			said, _ := os.ReadFile(p.stderr.Name())
			p.record.Error = fmt.Sprintf("nsenter ended before it stood in role-init's user namespace: %s", strings.TrimSpace(string(said)))
			return p
		case <-until:
			p.record.Error = fmt.Sprintf("the planted process did not stand in role-init's user namespace within %s", joinWait)
			return p
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// end reaps the planted process once the rule's kill has ended it. Where the rule did not find it,
// the harness ends it by the pid it kept, and says so: the launch's checks fail then, since the
// rule did not report it.
func (p *plantedProcess) end() {
	if p.cmd != nil {
		select {
		case <-p.done:
		case <-time.After(settleWait):
			p.record.KilledByKeptPID = true
			_ = p.cmd.Process.Kill()
			<-p.done
		}
	}
	if p.stderr != nil {
		_ = p.stderr.Close()
	}
}

func logLaunch(name string, l launchRecord) {
	shim := "none"
	if l.ShimExit != nil {
		shim = "exit " + strconv.Itoa(*l.ShimExit)
		if l.ShimSignal != "" {
			shim += ", signal " + l.ShimSignal
		}
	}
	describeAll := func(list []process) string {
		parts := make([]string, 0, len(list))
		for _, p := range list {
			part := fmt.Sprintf("%d:%s [%s]", p.PID, p.Comm, p.Cmdline)
			if p.Place != "" {
				part += " in " + p.Place
			}
			if p.Error != "" {
				part += " unread: " + p.Error
			}
			parts = append(parts, part)
		}
		return strings.Join(parts, ", ")
	}
	fmt.Printf("== %s launch %d (%s)\n", name, l.N, l.Kind)
	fmt.Printf("argv: %s\nenv: %s\n", strings.Join(l.Argv, " "), strings.Join(l.Env, " "))
	if l.Error != "" {
		fmt.Printf("the harness could not run it whole: %s\n", l.Error)
	}
	fmt.Printf("role-init: exit %d %s, %.1f s, its bound reached %t; descriptor 3 [%s], the shim's %s\n", l.Exit, l.Signal, l.Seconds, l.TimedOut, strings.TrimSpace(l.StatusFD), shim)
	fmt.Printf("the role's processes: before %d, peak %d, after %d, after the kill %d; the container's: before %d, peak %d, after %d, after the kill %d\n",
		l.Before.Role, l.Peak.Role, l.After.Role, l.AfterKill.Role, l.Before.Container, l.Peak.Container, l.After.Container, l.AfterKill.Container)
	fmt.Printf("the role's after it: [%s]; killed %v; unread: [%s]; the container's others: [%s]\n",
		describeAll(l.After.Processes), l.Killed, describeAll(l.After.Unread), describeAll(l.After.Others))
	fmt.Printf("the shared clone's refs and .git/shallow: before %s, after %s\n", l.SharedBefore, l.SharedAfter)
	fmt.Printf("the review clone's refs: head-under-review %q, origin/main %q, the stale ref %q\n", l.Refs.HeadUnderReview, l.Refs.OriginMain, l.Refs.StaleRef)
	if l.Fault != nil {
		fmt.Printf("the forced failure: first fetch %t, child pid %q, held %t, reached %t, released %t\n", l.Fault.FirstFetch, l.Fault.ChildPID, l.Fault.Held, l.Fault.Reached, l.Fault.Released)
	}
	if l.Planted != nil {
		fmt.Printf("the planted process: %s; reached %t, started %t, joined %t, killed by the kept pid %t; %s\n",
			strings.Join(l.Planted.Argv, " "), l.Planted.Reached, l.Planted.Started, l.Planted.Joined, l.Planted.KilledByKeptPID, l.Planted.Error)
	}
	fmt.Printf("role-init's stdout:\n%s\nrole-init's stderr:\n%s\n", l.Stdout, l.Stderr)
}

// faultGit is this program run as the forced failure's git (the package comment): it hands every
// call to the image's git by exec, so the git runs as this process with its arguments, streams and
// environment, but the provision's first fetch, the call that first makes faultFirst. There it
// starts its child (startChild); where the harness set the hold, it says it reached the fetch and
// waits for the harness's release; and it fails the fetch, printing faultFailure. Its own failures
// exit 2 with a line that names them.
func faultGit() {
	refuse := func(what string, err error) {
		fmt.Fprintf(os.Stderr, "reviewclonereplay as git: %s: %v\n", what, err)
		os.Exit(2)
	}
	self, err := os.Executable()
	if err != nil {
		refuse("find this program", err)
	}
	dir := filepath.Dir(filepath.Dir(self))
	recorded, err := os.ReadFile(filepath.Join(dir, faultRealGit))
	if err != nil {
		refuse("read the image's git", err)
	}
	git := strings.TrimSpace(string(recorded))
	if slices.Contains(os.Args[1:], "fetch") {
		first, err := os.OpenFile(filepath.Join(dir, faultFirst), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		switch {
		case errors.Is(err, fs.ErrExist):
		case err != nil:
			refuse("record the provision's first fetch", err)
		default:
			_ = first.Close()
			if err := startChild(filepath.Join(dir, faultChild)); err != nil {
				refuse("start its child", err)
			}
			if exists(filepath.Join(dir, faultHold)) {
				_ = os.WriteFile(filepath.Join(dir, faultReached), nil, 0o644)
				for until := time.Now().Add(holdWait); !exists(filepath.Join(dir, faultRelease)) && time.Now().Before(until); {
					time.Sleep(10 * time.Millisecond)
				}
			}
			fmt.Fprintln(os.Stderr, faultFailure)
			os.Exit(1)
		}
	}
	err = syscall.Exec(git, append([]string{git}, os.Args[1:]...), os.Environ())
	refuse("run "+git, err)
}

// startChild starts the forced failure's child (childScript) in a session of its own, beyond every
// process group the provision's runner ends, in /, with /dev/null for its standard streams, so it
// holds none of the pipes the runner reads this process through, and answers once the child has
// written its pid in pidFile.
func startChild(pidFile string) error {
	child := exec.Command("/bin/sh", "-c", childScript, "sh", pidFile)
	child.Dir = "/"
	child.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := child.Start(); err != nil {
		return err
	}
	until := time.Now().Add(childWait)
	for {
		if written, err := os.ReadFile(pidFile); err == nil && strings.HasSuffix(string(written), "\n") {
			return nil
		}
		if time.Now().After(until) {
			return fmt.Errorf("it wrote no pid in %s within %s", pidFile, childWait)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// shim prints the directory it starts in, which role-init makes the reviewer's clone, and the
// commit the first git on PATH reads as HEAD there, then exits 0.
func shim() {
	wd, err := os.Getwd()
	if err != nil {
		wd = "unread: " + err.Error()
	}
	fmt.Println(shimCwd + wd)
	head, err := exec.Command("git", "rev-parse", "HEAD").CombinedOutput()
	if err != nil {
		fmt.Printf("%sunread: %v: %s\n", shimHead, err, strings.TrimSpace(string(head)))
	} else {
		fmt.Println(shimHead + strings.TrimSpace(string(head)))
	}
	os.Exit(0)
}

// result is the Job's result: its run, the harness's commit, the worker image, the state step's
// record and each binary's, in the order the run named them. A record that is missing stands as
// one whose error says so.
type result struct {
	RunID    string            `json:"run_id"`
	Harness  string            `json:"harness"`
	Image    string            `json:"image"`
	State    json.RawMessage   `json:"state"`
	Binaries []json.RawMessage `json:"binaries"`
}

func reportCommand(args []string) int {
	flags := flag.NewFlagSet("report", flag.ExitOnError)
	work := flags.String("work", "", "the Job's work directory")
	runID := flags.String("run", "", "the run, which the harness script checks the result against")
	harness := flags.String("harness", "", "the commit this program was built at")
	image := flags.String("image", "", "the worker image")
	var names stringList
	flags.Var(&names, "binary", "a binary's name, once for each, in order")
	_ = flags.Parse(args)
	if *work == "" || *runID == "" || flags.NArg() > 0 {
		usage()
	}
	r := result{RunID: *runID, Harness: *harness, Image: *image, Binaries: []json.RawMessage{}}
	// The result goes to stdout, so what the report says of a missing record goes to stderr.
	read := func(path string, standIn func(reason string) any) json.RawMessage {
		raw, err := os.ReadFile(path)
		if err == nil && !json.Valid(raw) {
			err = errors.New("it is no JSON")
		}
		if err == nil {
			return raw
		}
		fmt.Fprintf(os.Stderr, "reviewclonereplay: report: %s: %v\n", path, err)
		body, _ := json.Marshal(standIn(err.Error()))
		return body
	}
	r.State = read(filepath.Join(*work, outDir, stateFile), func(reason string) any {
		return stateRecord{Error: "no record of the state step: " + reason}
	})
	for _, name := range names {
		r.Binaries = append(r.Binaries, read(filepath.Join(*work, outDir, name+".json"), func(reason string) any {
			return binaryRecord{Name: name, Error: "no record of this binary's step: " + reason}
		}))
	}
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(r); err != nil {
		fmt.Fprintf(os.Stderr, "reviewclonereplay: report: %v\n", err)
		return 1
	}
	return 0
}
