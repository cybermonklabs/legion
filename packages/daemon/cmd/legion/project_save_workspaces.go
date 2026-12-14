package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/daemon/internal/api"
	legionclaim "github.com/sjawhar/legion/daemon/internal/claim" // main_test.go's `claim` helper holds the bare name
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
)

// newProjectSaveWorkspacesCommand is `legion project save-workspaces --work-dir <dir>`: the step
// of a project's move to another database or release that keeps what only its issue pods hold.
// The project must be paused, with no role left to stop, so no agent changes a working copy while
// the run reads it. For each issue pod it reads every working copy the daemon gave the issue or
// one of its tasks, pushes the commits origin lacks to a branch of that copy, and lists each
// tracked file edited and not committed, and each local branch whose commits origin lacks, which
// it cannot save. It reaches the pods as an operator does, through kubectl's current context, and
// changes nothing on their disks: see workspaceSave.
func newProjectSaveWorkspacesCommand(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "save-workspaces",
		Short: "push each commit only the paused project's issue pods hold to a branch, and list the edits it cannot save",
		Long: `Push each commit that only the paused project's issue pods hold to a branch of GitHub, and list
what it cannot save. The project must be paused, and its pause must wait on no claim.

For every working copy of every issue pod, the commits that no branch, tag or pull request of
origin holds go to legion/<KEY>.cutover-<date>, or legion/<KEY>.cutover-<date>.<task> for a task's
copy. Each tracked file that differs from the copy's HEAD, and each local branch whose commits origin
lacks and no saved copy holds, is listed and not saved. The command changes nothing in the pods.

It reads the daemon's state (--config, --port), runs tar and python3 in the pods through kubectl,
builds a bundle of a pod's commits in a container of the daemon's worker image with no network
(docker), and pushes from bare clones in --work-dir with your own git credential.`,
		Args: noArguments,
	}
	flags := cmd.Flags()
	configPath := flags.String("config", "", "path to legion.yaml (default "+defaultConfigPath+")")
	port := flags.Int("port", 0, "port to reach, overriding the configured one")
	workDir := flags.String("work-dir", "", "directory for the bare clones of the pods' repositories and the bundles of their commits; a later run reuses its clones (required)")
	kubeContext := flags.String("kube-context", "", "kubectl context of the project's cluster (default kubectl's current context)")
	date := flags.String("date", "", "the date the branches are named by, as YYYYMMDD (default today's, in UTC)")
	cmd.RunE = runs(func(ctx context.Context, _ []string) int {
		if *workDir == "" {
			return refuse(cmd, "--work-dir is required")
		}
		day := *date
		if day == "" {
			day = time.Now().UTC().Format(saveDateLayout)
		} else if parsed, err := time.Parse(saveDateLayout, day); err != nil || parsed.Format(saveDateLayout) != day {
			return refuse(cmd, "--date %q is no date written as YYYYMMDD", day)
		}
		dir, err := filepath.Abs(*workDir)
		if err != nil {
			return refuse(cmd, "--work-dir %q: %v", *workDir, err)
		}
		address, err := daemonAddress(*configPath, *port)
		if err != nil {
			printRefusal(stderr, cmd.CommandPath(), err)
			return 1
		}
		return workspaceSave{
			daemon:  address,
			workDir: dir,
			date:    day,
			podsOf: func(namespace, project string) projectPods {
				return kubectlPods{context: *kubeContext, namespace: namespace, project: project}
			},
			contain: dockerContainer,
			remote:  func(repo ghrepo.Repository) string { return "https://github.com/" + repo.String() + ".git" },
			stdout:  stdout,
			stderr:  stderr,
		}.run(ctx)
	})
	return cmd
}

// saveDateLayout is how a run writes the date its branches are named by.
const saveDateLayout = "20060102"

// podsAtOnce is how many pods a run reads at the same time. Each read is a few kubectl execs that
// wait mostly on the pod, and a project can hold hundreds of issue pods.
const podsAtOnce = 8

// workspaceSave is one `legion project save-workspaces`: where the daemon answers, the run's own
// inputs, and how it reaches what it does not run itself.
type workspaceSave struct {
	daemon  string
	workDir string
	date    string
	// podsOf is the project's pods in namespace, by the pod label of project (its claim token).
	podsOf func(namespace, project string) projectPods
	// contain runs saveBundleScript in a container of image with no network and no credential, dir
	// mounted as its first argument and the bare clone origin, read-only, as its second.
	contain func(ctx context.Context, image, dir, origin string, args ...string) ([]byte, error)
	// remote is the URL of a repository on GitHub.
	remote func(ghrepo.Repository) string
	// gitEnv is the environment of git in the bare clones, nil for this process's own.
	gitEnv []string
	stdout io.Writer
	stderr io.Writer
}

// savedProject is what a run reads of the daemon's state.
type savedProject struct {
	key, token, namespace, image string
	paused                       *api.PausedView
}

// run is the command's body: the refusal of a project that is not paused, then every issue pod
// read, and the report. It exits 1 when a pod or a working copy could not be read, or a commit
// origin lacks was not pushed.
func (s workspaceSave) run(ctx context.Context) int {
	const name = "legion project save-workspaces"
	project, err := s.project(ctx)
	if err != nil {
		fmt.Fprintf(s.stderr, "%s: %v\n", name, err)
		return 1
	}
	if refusal := project.refusal(); refusal != "" {
		fmt.Fprintf(s.stderr, "%s: %s Nothing was read or pushed.\n", name, refusal)
		return 1
	}
	pods := s.podsOf(project.namespace, project.token)
	listed, err := pods.list(ctx)
	if err != nil {
		fmt.Fprintf(s.stderr, "%s: list the pods of project %s: %v\n", name, project.key, err)
		return 1
	}
	if len(listed) == 0 {
		fmt.Fprintf(s.stderr, "%s: no pod of project %s is in namespace %s, not even its controller's, so this run cannot tell an empty project from a kubectl context of another cluster. Nothing was read or pushed.\n",
			name, project.key, project.namespace)
		return 1
	}
	issuePods := slices.DeleteFunc(listed, func(p projectPod) bool { return p.issue == "" })
	slices.SortFunc(issuePods, func(a, b projectPod) int { return strings.Compare(a.name, b.name) })

	r := &saveRun{workspaceSave: s, pods: pods, image: project.image, origins: map[ghrepo.Repository]*originClone{}}
	results := make([]podSave, len(issuePods))
	var wg sync.WaitGroup
	var progress sync.Mutex
	turns := make(chan struct{}, podsAtOnce)
	done := 0
	for i, pod := range issuePods {
		wg.Add(1)
		turns <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-turns }()
			results[i] = r.savePod(ctx, pod)
			progress.Lock()
			done++
			fmt.Fprintf(s.stderr, "%s: read pod %s (%d of %d)\n", name, pod.name, done, len(issuePods))
			progress.Unlock()
		}()
	}
	wg.Wait()
	return printSaveReport(s.stdout, project, s.date, results)
}

// project reads the daemon's state: its project, where its pods run, and its pause.
func (s workspaceSave) project(ctx context.Context) (savedProject, error) {
	body, err := get(ctx, s.daemon+"/legion/v1/state")
	if err != nil {
		return savedProject{}, err
	}
	var state struct {
		Paused   *api.PausedView `json:"paused"`
		Settings api.Settings    `json:"settings"`
	}
	if err := json.Unmarshal(body, &state); err != nil {
		return savedProject{}, fmt.Errorf("read the state the daemon served: %w", err)
	}
	kubernetes := state.Settings.Runtime.Kubernetes
	if state.Settings.Runtime.Name != "kubernetes" || kubernetes == nil {
		return savedProject{}, fmt.Errorf("the daemon of project %s runs its roles under runtime %q, and this command reads the working copies of Kubernetes pods alone",
			state.Settings.Project, state.Settings.Runtime.Name)
	}
	token, err := legionclaim.ProjectToken(state.Settings.Project)
	if err != nil {
		return savedProject{}, fmt.Errorf("the daemon's state names no project: %w", err)
	}
	return savedProject{key: state.Settings.Project, token: token, namespace: kubernetes.Namespace, image: kubernetes.Image, paused: state.Paused}, nil
}

// refusal is why a run may not read the project's pods, or "": a project that runs, and one whose
// pause still waits on the stop of a role, each have agents the daemon knows are still working.
// An open pause that waits on nothing is what the daemon can say; a process the runtime could not
// stop, whose claim the daemon then suspended or failed (internal/store/pause.go's stop list
// leaves those out), is in no list this reads, so the report is a reading of each disk at the
// moment it was read and not a proof that nothing wrote afterwards.
func (p savedProject) refusal() string {
	switch {
	case p.paused == nil:
		return fmt.Sprintf("project %s is not paused, so its agents can still change the working copies this run would read; pause it with `legion project pause --reason <text>`, and run this again once its pause waits on no claim.", p.key)
	case len(p.paused.WaitsOn) > 0:
		return fmt.Sprintf("project %s is paused, but %s, and those agents can still change their working copies; run this again once `legion state` says the pause waits on no claim.",
			p.key, strings.TrimPrefix(pausedSummary(p.paused), "paused: "))
	}
	return ""
}

// saveRun is a run past its refusals: the pods, the worker image the bundles are made in, and
// the bare clone of each repository a pod holds, made once for the run.
type saveRun struct {
	workspaceSave
	pods  projectPods
	image string

	mu      sync.Mutex
	origins map[ghrepo.Repository]*originClone
}

// podSave is what a run did with one issue pod: why it could not read the pod, or each working
// copy it read and each local branch whose commits it could not save.
type podSave struct {
	pod      projectPod
	err      error
	copies   []copySave
	branches []branchSave
}

// copySave is what a run did with one working copy. name is the copy's directory, the issue's key
// or the key and a task's part, lower-cased; part is that task part, "" for the issue's own copy;
// dir is the directory as the pod sees it; err is a copy the run could not read.
type copySave struct {
	repo ghrepo.Repository
	name string
	part string
	dir  string
	head string
	err  error
	// commits is how many commits under head origin lacks; branch, where they went; pushed, how
	// the push went there; withheld, why they were not pushed.
	commits  int
	branch   string
	pushed   string
	withheld string
	// changes are the tracked files that differ from against, head or the copy's own branch where
	// that branch is the commit jj made of the working copy and origin holds it (against names
	// it); gone is a copy whose directory is gone; changesErr, changes that could not be read.
	changes    []fileChange
	against    string
	gone       bool
	changesErr error
}

// fileChange is one tracked file of a working copy that differs from its commit: M for its
// content or its executable bit, D for a file that is gone, T for one that is no longer a file of
// its kind, as git status writes them.
type fileChange struct {
	status byte
	path   string
}

// branchSave is a local branch of a pod's clone whose commits origin lacks and no working copy
// the run saved holds.
type branchSave struct {
	repo ghrepo.Repository
	name string
	tip  string
}

// savePod reads one issue pod's disk and saves what each of its clones holds.
func (r *saveRun) savePod(ctx context.Context, pod projectPod) podSave {
	result := podSave{pod: pod}
	if pod.phase != "Running" {
		result.err = fmt.Errorf("the pod is %s, not Running", pod.phase)
		return result
	}
	if !legionclaim.IsIssueKey(pod.issue) {
		result.err = fmt.Errorf("its issue label %q is no issue key", pod.issue)
		return result
	}
	listing := &boundedBuffer{limit: listingLimit}
	if err := r.pods.exec(ctx, pod.name, nil, listing, "sh", "-c", podListingScript, "sh", sandbox.TreeRoot); err != nil {
		result.err = fmt.Errorf("list its clones and working copies: %w", err)
		return result
	}
	disk, err := readPodDisk(bytes.NewReader(listing.held.Bytes()))
	if err != nil {
		result.err = fmt.Errorf("read the listing of its disk: %w", err)
		return result
	}
	if len(disk.clones) == 0 {
		result.err = fmt.Errorf("its disk holds no clone under %s", sandbox.TreeRoot+"/repos/github.com")
		return result
	}
	for _, repo := range disk.repositories() {
		copies, branches := r.saveClone(ctx, pod, disk, disk.clones[repo])
		result.copies = append(result.copies, copies...)
		result.branches = append(result.branches, branches...)
	}
	return result
}

// saveClone saves the working copies of one clone of pod: the commits origin lacks, fetched from
// the pod where origin's clone does not hold them, pushed to a branch of each copy; then each
// copy's edits and each local branch the pushes left unsaved.
func (r *saveRun) saveClone(ctx context.Context, pod projectPod, disk podDisk, clone *podClone) ([]copySave, []branchSave) {
	copies, refused := clone.workingCopies(disk, pod.issue)
	origin, err := r.origin(ctx, clone.repo)
	if err != nil {
		for i := range copies {
			copies[i].err = err
		}
		return append(copies, refused...), nil
	}

	var missing []string
	for _, c := range copies {
		if c.head != "" && !origin.has(ctx, c.head) && !slices.Contains(missing, c.head) {
			missing = append(missing, c.head)
		}
	}
	if len(missing) > 0 {
		if err := r.fetchFromPod(ctx, pod, clone.repo, origin, missing); err != nil {
			for i := range copies {
				if slices.Contains(missing, copies[i].head) {
					copies[i].err = err
				}
			}
		}
	}

	var held []string
	for i := range copies {
		c := &copies[i]
		if c.err != nil || c.head == "" {
			continue
		}
		r.push(ctx, pod.issue, origin, c)
		if c.err == nil && c.withheld == "" {
			held = append(held, c.head)
		}
		r.readChanges(ctx, pod, origin, clone, c)
	}
	return append(copies, refused...), unsavedBranches(ctx, origin, clone, held)
}

// push sends the commits under c's head that origin lacks to the copy's branch, unless they change
// a workflow: the operator's credential may push a workflow the agents' App could not.
func (r *saveRun) push(ctx context.Context, issue string, origin *originClone, c *copySave) {
	commits, err := origin.lacks(ctx, c.head)
	if err != nil {
		c.err = err
		return
	}
	c.commits = commits
	if commits == 0 {
		return
	}
	c.branch = legionclaim.IssueBranch(issue) + ".cutover-" + r.date
	if c.part != "" {
		c.branch += "." + c.part
	}
	workflows, err := origin.workflowsChanged(ctx, c.head)
	switch {
	case err != nil:
		c.err = err
	case len(workflows) > 0:
		c.withheld = fmt.Sprintf("its commits change %s, which the agents' App may not push, so read them and push them by hand", strings.Join(workflows, ", "))
	default:
		c.pushed, err = origin.push(ctx, c.head, c.branch)
		if err != nil {
			c.err = err
		}
	}
}

// readChanges lists the tracked files of c's directory that differ from its commit.
func (r *saveRun) readChanges(ctx context.Context, pod projectPod, origin *originClone, clone *podClone, c *copySave) {
	against := c.head
	bookmark := legionclaim.TaskBranch(pod.issue, c.part)
	if tip, ok := clone.refs["refs/heads/"+bookmark]; ok && tip != c.head && origin.holdsChildOf(ctx, tip, c.head) {
		against, c.against = tip, bookmark+" at "+tip
	}
	tree, err := origin.tree(ctx, against)
	if err != nil {
		c.changesErr = err
		return
	}
	c.changes, c.gone, c.changesErr = readPodChanges(ctx, r.pods, pod.name, c.dir, against, tree)
}

// unsavedBranches is each local branch of clone whose commits origin lacks and none of held holds.
func unsavedBranches(ctx context.Context, origin *originClone, clone *podClone, held []string) []branchSave {
	var unsaved []branchSave
	for _, ref := range slices.Sorted(maps.Keys(clone.refs)) {
		name, ok := strings.CutPrefix(ref, "refs/heads/")
		if !ok {
			continue
		}
		tip := clone.refs[ref]
		if origin.has(ctx, tip) {
			if commits, err := origin.lacks(ctx, tip, held...); err == nil && commits == 0 {
				continue
			}
		}
		unsaved = append(unsaved, branchSave{repo: clone.repo, name: name, tip: tip})
	}
	return unsaved
}

// fetchFromPod brings heads into origin's clone from the pod's own clone of repo: its objects are
// copied out of the pod with tar alone, a container with no network and no credential makes a
// bundle of what origin lacks, and origin's clone fetches the bundle, checking each object.
func (r *saveRun) fetchFromPod(ctx context.Context, pod projectPod, repo ghrepo.Repository, origin *originClone, heads []string) error {
	dir := filepath.Join(r.workDir, "pods", pod.name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	stem := repo.Owner() + "." + repo.Name()
	objects, bundle := stem+"-objects.tar", stem+".bundle"
	archive, err := os.Create(filepath.Join(dir, objects))
	if err != nil {
		return err
	}
	defer os.Remove(archive.Name())
	clonePath := filepath.Join(sandbox.TreeRoot, "repos", "github.com", repo.Owner(), repo.Name())
	err = r.pods.exec(ctx, pod.name, nil, archive, "sh", "-c", podObjectsScript, "sh", clonePath)
	if closeErr := archive.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return fmt.Errorf("copy the objects of %s out of the pod: %w", clonePath, err)
	}
	if out, err := r.contain(ctx, r.image, dir, origin.dir, append([]string{objects, bundle}, heads...)...); err != nil {
		return fmt.Errorf("bundle the pod's commits in a container: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return origin.fetchBundle(ctx, filepath.Join(dir, bundle), pod.name, len(heads))
}

// origin is the run's bare clone of repo in the work directory, fetched from GitHub once a run.
func (r *saveRun) origin(ctx context.Context, repo ghrepo.Repository) (*originClone, error) {
	r.mu.Lock()
	o, ok := r.origins[repo]
	if !ok {
		o = &originClone{dir: filepath.Join(r.workDir, "clones", repo.Owner(), repo.Name()+".git"), env: r.gitEnv}
		r.origins[repo] = o
	}
	r.mu.Unlock()
	o.ready.Do(func() { o.err = o.fetch(ctx, r.remote(repo)) })
	return o, o.err
}

// originClone is a bare clone of a repository whose branches, tags and pull requests' heads are
// origin's own: what it reaches, origin holds. Its git commands take turns.
type originClone struct {
	dir   string
	env   []string
	ready sync.Once
	err   error
	mu    sync.Mutex
}

// fetch makes the clone where there is none and brings its refs to origin's.
func (o *originClone) fetch(ctx context.Context, url string) error {
	if _, err := os.Stat(o.dir); errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(filepath.Dir(o.dir), 0o700); err != nil {
			return err
		}
		if _, err := o.git(ctx, "init", "--quiet", "--bare", o.dir); err != nil {
			return err
		}
		if _, err := o.git(ctx, "remote", "add", "origin", url); err != nil {
			return err
		}
	}
	// The configured value, never `git remote get-url`, which answers what the machine's own
	// url.<base>.insteadOf rewrites it to, and would refuse an operator whose git rewrites GitHub's
	// URLs for a clone this run itself made.
	if got, err := o.git(ctx, "config", "--get", "remote.origin.url"); err != nil || strings.TrimSpace(got) != url {
		return fmt.Errorf("%s is a clone of %q, not of %s (%v)", o.dir, strings.TrimSpace(got), url, err)
	}
	_, err := o.git(ctx, "fetch", "--quiet", "--prune", "--no-tags", "origin",
		"+refs/heads/*:refs/heads/*", "+refs/tags/*:refs/tags/*", "+refs/pull/*/head:refs/pull/*/head")
	return err
}

// originRefs are the rev-list arguments that stand for every commit origin holds.
var originRefs = []string{"--branches", "--tags", "--glob=refs/pull"}

func (o *originClone) has(ctx context.Context, commit string) bool {
	_, err := o.git(ctx, "cat-file", "-e", commit+"^{commit}")
	return err == nil
}

// lacks is how many commits under commit origin holds none of, nor any of held.
func (o *originClone) lacks(ctx context.Context, commit string, held ...string) (int, error) {
	out, err := o.git(ctx, slices.Concat([]string{"rev-list", "--count", commit, "--not"}, originRefs, held)...)
	if err != nil {
		return 0, err
	}
	var count int
	if _, err := fmt.Sscan(out, &count); err != nil {
		return 0, fmt.Errorf("git rev-list --count answered %q", strings.TrimSpace(out))
	}
	return count, nil
}

// holdsChildOf reports whether origin holds tip and tip's first parent is commit.
func (o *originClone) holdsChildOf(ctx context.Context, tip, commit string) bool {
	if !o.has(ctx, tip) {
		return false
	}
	if commits, err := o.lacks(ctx, tip); err != nil || commits > 0 {
		return false
	}
	parent, err := o.git(ctx, "rev-parse", "--verify", "--quiet", tip+"^1")
	return err == nil && strings.TrimSpace(parent) == commit
}

// workflowsChanged is each file under .github/workflows/ that the commits under commit origin lacks
// change.
func (o *originClone) workflowsChanged(ctx context.Context, commit string) ([]string, error) {
	// --diff-merges=first-parent: without it a merge shows no diff, and a workflow a merge brought
	// into the branch would pass this guard unseen.
	out, err := o.git(ctx, slices.Concat([]string{"log", "--format=", "--name-only", "--diff-merges=first-parent", commit, "--not"}, originRefs, []string{"--", ".github/workflows/"})...)
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, line := range strings.Split(out, "\n") {
		if line != "" && !slices.Contains(paths, line) {
			paths = append(paths, terminalText(line))
		}
	}
	slices.Sort(paths)
	return paths, nil
}

// push sends commit to branch on origin, never by force, and answers how it went: a new branch,
// a fast-forward, or a branch that already held it.
func (o *originClone) push(ctx context.Context, commit, branch string) (string, error) {
	out, err := o.git(ctx, "push", "--porcelain", "origin", commit+":refs/heads/"+branch)
	for _, line := range strings.Split(out, "\n") {
		flag, rest, ok := strings.Cut(line, "\t")
		if !ok || !strings.HasPrefix(rest, commit+":refs/heads/"+branch+"\t") {
			continue
		}
		switch flag {
		case "*":
			return "new branch", nil
		case " ":
			return "fast-forward", nil
		case "=":
			return "the branch already held it", nil
		}
		_, summary, _ := strings.Cut(rest, "\t")
		return "", fmt.Errorf("origin refused the push to %s: %s", branch, summary)
	}
	if err != nil {
		return "", err
	}
	return "", fmt.Errorf("git push to %s answered no line for it: %s", branch, strings.TrimSpace(out))
}

// fetchBundle stores the objects of the bundle's heads, each checked as git receives it, under
// refs of the pod they came from: two pods of one repository are read at the same time, and a ref
// of one of them must not take the other's objects out of reach of a gc.
func (o *originClone) fetchBundle(ctx context.Context, bundle, pod string, heads int) error {
	args := []string{"-c", "fetch.fsckObjects=true", "-c", "transfer.fsckObjects=true", "fetch", "--quiet", "--no-tags", "--no-write-fetch-head", bundle}
	for i := range heads {
		args = append(args, fmt.Sprintf("refs/heads/save-%d:refs/legion-cutover/%s/save-%d", i, pod, i))
	}
	_, err := o.git(ctx, args...)
	return err
}

// tree is every entry of commit's tree, as `git ls-tree -r -z` writes it.
func (o *originClone) tree(ctx context.Context, commit string) ([]byte, error) {
	out, err := o.git(ctx, "ls-tree", "-r", "-z", "--full-tree", commit)
	return []byte(out), err
}

// git runs one git command in the clone, after the clone's other commands.
func (o *originClone) git(ctx context.Context, args ...string) (string, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-c", "gc.auto=0", "-c", "maintenance.auto=false"}, args...)...)
	cmd.Dir = filepath.Dir(o.dir)
	if _, err := os.Stat(o.dir); err == nil {
		cmd.Dir = o.dir
	}
	cmd.Env = o.env
	if cmd.Env == nil {
		cmd.Env = operatorGitEnv()
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return stdout.String(), fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}

// operatorGitEnv is this process's environment for git in the run's bare clones: the operator's
// own credential and configuration, no prompt that would stop the run, and no variable that names
// another repository than the directory git runs in.
func operatorGitEnv() []string {
	env := slices.DeleteFunc(os.Environ(), func(entry string) bool {
		key, _, _ := strings.Cut(entry, "=")
		return slices.Contains([]string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY",
			"GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_COMMON_DIR", "GIT_NAMESPACE"}, key)
	})
	return append(env, "GIT_TERMINAL_PROMPT=0")
}

// printSaveReport writes the run's report: the project's pause, then each pod with a line for each
// working copy and each local branch it could not save, then the counts. It answers the exit
// status: 1 when anything could not be read or a commit origin lacks was not pushed.
func printSaveReport(w io.Writer, project savedProject, date string, pods []podSave) int {
	var report strings.Builder
	fmt.Fprintf(&report, "project %s: %s\n", project.key, pausedSummary(project.paused))
	fmt.Fprintf(&report, "%s; each commit origin lacks goes to legion/<KEY>.cutover-%s\n", counted(len(pods), "issue pod", "issue pods"), date)
	var saved, changes, changedCopies, branches, failed int
	for _, pod := range pods {
		if pod.err != nil {
			fmt.Fprintf(&report, "pod %s (%s): not read: %v\n", pod.pod.name, terminalText(pod.pod.issue), pod.err)
			failed++
			continue
		}
		fmt.Fprintf(&report, "pod %s (%s)\n", pod.pod.name, pod.pod.issue)
		for _, c := range pod.copies {
			line, ok := c.commitWords()
			if !ok {
				failed++
			} else if c.pushed != "" {
				saved++
			}
			if c.err == nil || c.branch != "" {
				words, ok := c.changeWords()
				if !ok {
					failed++
				}
				line += "; " + words
			}
			fmt.Fprintf(&report, "  %s %s%s: %s\n", c.repo, c.name, at(c.head), line)
			for _, change := range c.changes {
				fmt.Fprintf(&report, "    %c %s\n", change.status, terminalText(change.path))
			}
			if len(c.changes) > 0 {
				changes += len(c.changes)
				changedCopies++
			}
		}
		for _, branch := range pod.branches {
			fmt.Fprintf(&report, "  %s branch %s at %s: origin lacks it and no saved working copy holds it; not saved\n",
				branch.repo, terminalText(branch.name), branch.tip)
			branches++
		}
	}
	fmt.Fprintf(&report, "saved %s to branches; not saved: %s in %s, %s; failed: %d\n", counted(saved, "working copy", "working copies"),
		counted(changes, "uncommitted change", "uncommitted changes"), counted(changedCopies, "working copy", "working copies"),
		counted(branches, "local branch", "local branches"), failed)
	_, _ = io.WriteString(w, report.String())
	// A local branch whose commits origin lacks is work this run did not push, as a failed copy
	// is, so both decide the status the docs promise.
	if failed > 0 || branches > 0 {
		return 1
	}
	return 0
}

// commitWords is what the run did with the commits under c's head, and false for a copy it could
// not read or whose commits it did not push.
func (c copySave) commitWords() (string, bool) {
	commits := counted(c.commits, "commit", "commits") + " origin lacks"
	switch {
	case c.err != nil && c.branch == "":
		return fmt.Sprintf("not read: %v", c.err), false
	case c.commits == 0:
		return "nothing origin lacks", true
	case c.withheld != "":
		return commits + ", not pushed: " + c.withheld, false
	case c.err != nil:
		return fmt.Sprintf("%s, not pushed to %s: %v", commits, c.branch, c.err), false
	}
	return fmt.Sprintf("%s, pushed to %s (%s)", commits, c.branch, c.pushed), true
}

// changeWords is what the run read of the tracked files c's directory holds, and false where it
// could not read them.
func (c copySave) changeWords() (string, bool) {
	beyond := ""
	if c.against != "" {
		beyond = " beyond " + c.against + ", which origin holds"
	}
	switch {
	case c.gone:
		return "its directory is gone, so no uncommitted change was read", true
	case c.changesErr != nil:
		return fmt.Sprintf("uncommitted changes not read: %v", c.changesErr), false
	case len(c.changes) == 0:
		return "no uncommitted change" + beyond, true
	case len(c.changes) == 1:
		return "1 uncommitted change to a tracked file" + beyond + ", not saved:", true
	}
	return fmt.Sprintf("%d uncommitted changes to tracked files%s, not saved:", len(c.changes), beyond), true
}

// at is " at <commit>", or "" for no commit.
func at(commit string) string {
	if commit == "" {
		return ""
	}
	return " at " + commit
}

// counted is n with the noun of its number.
func counted(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

// listingLimit bounds the listing of one pod's disk (podListingScript): the files it holds are
// refs, pointers and a packed-refs, and a project's pods are read eight at a time, so a disk whose
// listing is larger than this is one no run reads into memory.
const listingLimit = 256 << 20

// boundedBuffer keeps what a pod wrote up to limit bytes and refuses the write that passes it, so
// a file a role made large, or a listing with no end, stops that pod's read instead of this
// process.
type boundedBuffer struct {
	limit int
	held  bytes.Buffer
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	if b.held.Len()+len(p) > b.limit {
		return 0, fmt.Errorf("the listing passed the %d bytes one pod's disk may list", b.limit)
	}
	return b.held.Write(p)
}
