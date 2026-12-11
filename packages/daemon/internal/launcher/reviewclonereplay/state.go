package main

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// v26UploadPack is the upload-pack legion-v26.106.2 named for a review clone: on its clone's
// command line, in the clone's remote.origin.uploadpack, and on its refresh fetch's command line.
const v26UploadPack = "git -c uploadpack.allowFilter=true upload-pack"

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
	review, err := workspace.ReviewLocation(state, repo, issue, claim.RoleReviewer)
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
