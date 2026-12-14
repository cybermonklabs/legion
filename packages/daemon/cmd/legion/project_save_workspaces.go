package main

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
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
// The project must be paused, with no role left to stop, and the run reads each pod's disk and
// the pause twice to show what changed while it read them (refusal says what that shows). For
// each issue pod it reads every working copy the daemon gave the issue or one of its tasks,
// pushes the commits origin lacks to a branch of that copy, and lists each tracked file edited and
// not committed, and each local branch whose commits origin lacks, which it cannot save. It reaches
// the pods as an operator does, through kubectl's current context, and changes nothing on their
// disks: see workspaceSave.
func newProjectSaveWorkspacesCommand(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "save-workspaces",
		Short: "push each commit only the paused project's issue pods hold to a branch, and list the edits it cannot save",
		Long: `Push each commit that only the paused project's issue pods hold to a branch of GitHub, and list
what it cannot save. The project must be paused, and its pause must wait on no claim.

For every working copy of every issue pod, the commits that no branch, tag or pull request head
of origin holds go to legion/<KEY>.cutover-<date>, or legion/<KEY>.cutover-<date>.<task> for a
task's copy. A branch of that name that origin already holds is moved only by a fast-forward from
a tip a run in this --work-dir pushed, since it can be a task's branch. Each tracked file that
matches neither the copy's HEAD nor its own bookmark's child of HEAD on origin, and each local
branch whose commits origin lacks and no saved copy holds, is listed and not saved. The command
changes nothing in the pods; a pod whose disk changed while it was read is not read, and the last
line says whether the pause held until the last pod was read.

It reads the daemon's state (--config, --port), runs tar and python3 in the pods through kubectl,
builds a bundle of a pod's commits in a container of the daemon's worker image with no network
(docker), checks each of its objects with git index-pack --strict, and pushes from bare clones in
--work-dir with your own git credential.`,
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
// read, the daemon's state read again, and the report. It exits 1 when a pod or a working copy
// could not be read, a commit origin lacks was not pushed, or the pause the run began under did
// not stand, waiting on no claim, until every pod was read.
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
	again, err := s.project(ctx)
	code := printSaveReport(s.stdout, project, s.date, results)
	line, held := project.pauseAfter(again, err)
	fmt.Fprintln(s.stdout, line)
	if !held {
		return 1
	}
	return code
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
// An open pause that waits on nothing is all the daemon can say: a process the runtime could not
// stop, whose claim the daemon then suspended or failed (internal/store/pause.go's stop list leaves
// those out), is in no list this reads. So the run checks twice more. It lists each pod's disk
// again once it has read it, and a pod whose listing changed is not read (savePod); and it reads
// the pause again once every pod is read (pauseAfter). Together they show that git's records on
// each disk, its refs, its worktrees' HEADs and indexes and each copy's .git, did not change while
// the run read them, and that the daemon started no role meanwhile. They cannot show that a
// process nobody stopped left those records alone and edited a working file, or that nothing
// wrote after the run's last read.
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

// pauseAfter is the report's last line, on the daemon's state read again once every pod was read
// (after, or err where it could not be read), and whether that state shows p's pause still stands
// and waits on no claim.
func (p savedProject) pauseAfter(after savedProject, err error) (string, bool) {
	const lead, changed = "after the last pod was read, ", "so an agent may have changed a working copy the run had read"
	switch {
	case err != nil:
		return fmt.Sprintf("%sthe daemon's state could not be read (%v), so nothing shows the pause held while the run read the pods; run this again", lead, err), false
	case after.paused == nil:
		return fmt.Sprintf("%sproject %s is no longer paused, %s; pause it and run this again", lead, p.key, changed), false
	case after.paused.ID != p.paused.ID:
		return fmt.Sprintf("%sproject %s is under pause %d, not pause %d, so it ran between them and an agent may have changed a working copy the run had read; run this again",
			lead, p.key, after.paused.ID, p.paused.ID), false
	case len(after.paused.WaitsOn) > 0:
		return fmt.Sprintf("%sproject %s is under %s, %s; run this again once the pause waits on no claim",
			lead, p.key, strings.TrimPrefix(pausedSummary(after.paused), "paused: "), changed), false
	}
	return fmt.Sprintf("%sproject %s is still under pause %d, which waits on no claim", lead, p.key, p.paused.ID), true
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
// copy it read and each local branch whose commits it could not save, and unsettled, why that
// reading is no evidence of what the pod holds: its disk changed while the run read it, or could
// not be listed again.
type podSave struct {
	pod       projectPod
	err       error
	copies    []copySave
	branches  []branchSave
	unsettled string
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
	// index is the entries of the git index of the copy's worktree, as the listing read it.
	index []indexEntry
	err   error
	// commits is how many commits under head origin lacks; branch, where they went; pushed, how
	// the push went there; withheld, why they were not pushed.
	commits  int
	branch   string
	pushed   string
	withheld string
	// changes are the tracked files that match neither head nor, where against names it, the
	// copy's own bookmark on origin that is a child of head, which can be the commit jj made of the
	// working copy: a file that matches that commit counts as saved, since origin holds it. gone is
	// a copy whose directory is gone; changesErr, changes that could not be read.
	changes    []fileChange
	against    string
	gone       bool
	changesErr error
}

// fileChange is one tracked file of a working copy that the comparison lists, by git status's
// letters where git has one: M for its content or its executable bit, D for a file that is gone,
// T for one that is no longer a file of its kind, A for a file the index holds and no tree does,
// U for an unmerged path; and ? for a path the comparison could not read, such as a submodule.
type fileChange struct {
	status byte
	path   string
	// reason is why a file of status ? could not be compared.
	reason string
}

// branchSave is a local branch of a pod's clone whose commits origin lacks and no working copy
// the run saved holds.
type branchSave struct {
	repo ghrepo.Repository
	name string
	tip  string
}

// savePod reads one issue pod's disk and saves what each of its clones holds, then lists the disk
// again: a listing that changed while the run read the pod is an agent that may still run there.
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
	disk, err := listPodDisk(ctx, r.pods, pod.name)
	if err != nil {
		result.err = err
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
	again, err := listPodDisk(ctx, r.pods, pod.name)
	switch {
	case err != nil:
		result.unsettled = fmt.Sprintf("its disk could not be listed again once it was read, so nothing shows it did not change meanwhile: %v", err)
	case !reflect.DeepEqual(disk, again):
		result.unsettled = "its disk changed while the run read it, so an agent may still run there: " + diskChange(disk, again)
	}
	return result
}

// diskChange names the first thing two listings of a pod's disk disagree on: a clone, a ref of
// it, one of its git worktrees, or the .git of a working copy; or says only that they differ.
// Each ref holds a commit id (readPodDisk), "none" where the listing has no such ref.
func diskChange(before, after podDisk) string {
	none := func(commit string) string { return cmp.Or(commit, "none") }
	repos := slices.Concat(before.repositories(), after.repositories())
	slices.SortFunc(repos, func(a, b ghrepo.Repository) int { return strings.Compare(a.String(), b.String()) })
	for _, repo := range slices.Compact(repos) {
		was, is := before.clones[repo], after.clones[repo]
		switch {
		case was == nil:
			return fmt.Sprintf("a clone of %s is new", repo)
		case is == nil:
			return fmt.Sprintf("its clone of %s is gone", repo)
		}
		for _, ref := range keysOfBoth(was.refs, is.refs) {
			if was.refs[ref] != is.refs[ref] {
				return fmt.Sprintf("%s ref %s was %s, and is %s", repo, terminalText(ref), none(was.refs[ref]), none(is.refs[ref]))
			}
		}
		for _, id := range keysOfBoth(was.worktrees, is.worktrees) {
			then, now := was.worktrees[id], is.worktrees[id]
			switch {
			case then == nil:
				return fmt.Sprintf("%s worktree %s is new", repo, terminalText(id))
			case now == nil:
				return fmt.Sprintf("%s worktree %s is gone", repo, terminalText(id))
			case then.head != now.head:
				return fmt.Sprintf("%s worktree %s's HEAD was %s, and is %s", repo, terminalText(id), terminalText(then.head), terminalText(now.head))
			case !reflect.DeepEqual(then, now):
				return fmt.Sprintf("%s worktree %s's gitdir or index changed", repo, terminalText(id))
			}
		}
	}
	for _, dir := range keysOfBoth(before.copies, after.copies) {
		if before.copies[dir] != after.copies[dir] {
			return fmt.Sprintf("the .git of the working copy %s is %s", terminalText(dir), map[bool]string{true: "new", false: "gone"}[after.copies[dir]])
		}
	}
	return "its listing differs"
}

// keysOfBoth is every key of a and of b, in order.
func keysOfBoth[V any](a, b map[string]V) []string {
	keys := slices.Concat(slices.Collect(maps.Keys(a)), slices.Collect(maps.Keys(b)))
	slices.Sort(keys)
	return slices.Compact(keys)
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
// a workflow, since the operator's credential may push a workflow the agents' App could not, or the
// branch is one this work directory did not make (originClone.save).
func (r *saveRun) push(ctx context.Context, issue string, origin *originClone, c *copySave) {
	branch := legionclaim.IssueBranch(issue) + ".cutover-" + r.date
	if c.part != "" {
		branch += "." + c.part
	}
	// The copy's own branch is left out of what origin holds, so a run after the one that pushed
	// there still names the branch that keeps these commits.
	commits, err := origin.lacksBeside(ctx, c.head, branch)
	if err != nil {
		c.err = err
		return
	}
	c.commits = commits
	if commits == 0 {
		return
	}
	c.branch = branch
	workflows, err := origin.workflowsChanged(ctx, c.head)
	switch {
	case err != nil:
		c.err = err
	case len(workflows) > 0:
		c.withheld = fmt.Sprintf("its commits change %s, which the agents' App may not push, so read them and push them by hand", strings.Join(workflows, ", "))
	default:
		c.pushed, c.withheld, c.err = origin.save(ctx, c.head, branch)
	}
}

// readChanges lists the tracked files of c's directory that match neither its commit nor its own
// bookmark's child of that commit on origin. The child alone would hide an edit to a file it
// deleted, and it need not be jj's snapshot of this copy, so HEAD is always compared.
func (r *saveRun) readChanges(ctx context.Context, pod projectPod, origin *originClone, clone *podClone, c *copySave) {
	head, err := origin.tree(ctx, c.head)
	if err != nil {
		c.changesErr = err
		return
	}
	trees := [][]byte{head}
	bookmark := legionclaim.TaskBranch(pod.issue, c.part)
	if tip, ok := clone.refs["refs/heads/"+bookmark]; ok && tip != c.head && origin.holdsChildOf(ctx, tip, c.head) {
		child, err := origin.tree(ctx, tip)
		if err != nil {
			c.changesErr = err
			return
		}
		trees, c.against = append(trees, child), bookmark+" at "+tip
	}
	c.changes, c.gone, c.changesErr = readPodChanges(ctx, r.pods, pod.name, c.dir, c.head, trees, c.index)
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
// bundle of what origin lacks, and origin's clone stores the bundle's objects once git index-pack
// --strict has checked each of them.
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
	return origin.fetchBundle(ctx, filepath.Join(dir, bundle), pod.name, heads)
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
	// No refs/pull/*/merge: GitHub recomputes a pull request's merge ref, so a commit only that
	// ref holds can vanish, and it counts as one origin lacks.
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
	return o.count(ctx, slices.Concat([]string{commit, "--not"}, originRefs, held))
}

// lacksBeside is how many commits under commit origin holds on no ref but branch.
func (o *originClone) lacksBeside(ctx context.Context, commit, branch string) (int, error) {
	// --exclude bears on the --branches that originRefs begins with, which takes a name without
	// refs/heads/; no branch this run names holds a character of a glob.
	return o.count(ctx, slices.Concat([]string{commit, "--not", "--exclude=" + branch}, originRefs))
}

// count is how many commits `git rev-list` lists for args.
func (o *originClone) count(ctx context.Context, args []string) (int, error) {
	out, err := o.git(ctx, slices.Concat([]string{"rev-list", "--count"}, args)...)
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

// branchHeldIt is how a run says it left a branch that already held the copy's commit.
const branchHeldIt = "the branch already held it"

// pushedRefs is where the clone records each push of a run, by the branch it went to: a namespace
// the clone's fetch neither writes nor prunes, so a later run in the work directory can tell the
// tip it pushed from a tip someone else did.
const pushedRefs = "refs/legion-pushed/heads/"

// save puts commit on origin's branch, and answers how it went or why it did not. It creates a
// branch origin has none of, leaves one that already holds commit, and moves one only from a tip a
// run in this work directory pushed there and commit descends from: legion/<KEY>.cutover-<date> is
// also the branch of a task of KEY with that slug (legionclaim.TaskBranch). Each push leases the
// tip the run read, so a branch made or moved on origin since the run's fetch is refused, and none
// is a force in effect: it creates the branch or fast-forwards it from that tip.
func (o *originClone) save(ctx context.Context, commit, branch string) (pushed, withheld string, err error) {
	tip, err := o.ref(ctx, "refs/heads/"+branch)
	if err != nil {
		return "", "", err
	}
	if tip != "" {
		held, err := o.isAncestor(ctx, commit, tip)
		if err != nil {
			return "", "", err
		}
		if held {
			return branchHeldIt, "", nil
		}
		ours, err := o.ref(ctx, pushedRefs+branch)
		if err != nil {
			return "", "", err
		}
		if ours != tip {
			return "", fmt.Sprintf("origin already holds %s at %s, which no run in this work directory pushed: it can be the branch of a task of that slug, so push the commits by hand to a branch of another name", branch, tip), nil
		}
		descends, err := o.isAncestor(ctx, tip, commit)
		if err != nil {
			return "", "", err
		}
		if !descends {
			return "", fmt.Sprintf("origin's %s is at %s, which a run in this work directory pushed, and %s does not descend from it, so push the commits by hand to a branch of another name", branch, tip, commit), nil
		}
	}
	pushed, err = o.push(ctx, commit, branch, tip)
	if err != nil || pushed == branchHeldIt {
		return pushed, "", err
	}
	if _, err := o.git(ctx, "update-ref", pushedRefs+branch, commit); err != nil {
		return pushed, "", fmt.Errorf("the work directory did not record the push, so a later run will not move the branch: %w", err)
	}
	return pushed, "", nil
}

// ref is the commit the clone's ref name names, or "" where the clone has no such ref.
func (o *originClone) ref(ctx context.Context, name string) (string, error) {
	out, err := o.git(ctx, "for-each-ref", "--format=%(refname) %(objectname)", name)
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(out, "\n") {
		if ref, oid, ok := strings.Cut(line, " "); ok && ref == name {
			return oid, nil
		}
	}
	return "", nil
}

// isAncestor reports whether ancestor is commit or one of its ancestors.
func (o *originClone) isAncestor(ctx context.Context, ancestor, commit string) (bool, error) {
	_, err := o.git(ctx, "merge-base", "--is-ancestor", ancestor, commit)
	var exited *exec.ExitError
	if errors.As(err, &exited) && exited.ExitCode() == 1 {
		return false, nil
	}
	return err == nil, err
}

// push sends commit to branch on origin while origin's branch is still at expect, "" for no
// branch, and answers how it went: a new branch, a fast-forward, or a branch that already held it.
func (o *originClone) push(ctx context.Context, commit, branch, expect string) (string, error) {
	out, err := o.git(ctx, "push", "--porcelain", "--force-with-lease=refs/heads/"+branch+":"+expect, "origin", commit+":refs/heads/"+branch)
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
			return branchHeldIt, nil
		}
		_, summary, _ := strings.Cut(rest, "\t")
		return "", fmt.Errorf("origin refused the push to %s: %s", branch, summary)
	}
	if err != nil {
		return "", err
	}
	return "", fmt.Errorf("git push to %s answered no line for it: %s", branch, strings.TrimSpace(out))
}

// fetchBundle stores the objects of the bundle the container made of heads under refs of the pod
// they came from: two pods of one repository are read at the same time, and a ref of one of them
// must not take the other's objects out of reach of a gc. It reads the bundle's header itself and
// gives the pack to `git index-pack --strict`, which checks each object and each object it names
// on every git: a fetch of a bundle checks its objects only from git 2.46 (VERIFY_BUNDLE_FSCK).
func (o *originClone) fetchBundle(ctx context.Context, bundle, pod string, heads []string) error {
	format, err := o.git(ctx, "rev-parse", "--show-object-format")
	if err != nil {
		return err
	}
	file, err := os.Open(bundle)
	if err != nil {
		return err
	}
	defer file.Close()
	r := bufio.NewReaderSize(file, 64<<10)
	if err := readBundleHeader(r, strings.TrimSpace(format), heads); err != nil {
		return fmt.Errorf("the bundle the container made of the pod's commits: %w", err)
	}
	if _, err := o.gitIn(ctx, r, "index-pack", "--stdin", "--fix-thin", "--strict"); err != nil {
		return fmt.Errorf("git's check of each object of the pod's commits refused them: %w", err)
	}
	for i, head := range heads {
		kind, err := o.git(ctx, "cat-file", "-t", head)
		if err == nil && strings.TrimSpace(kind) != "commit" {
			err = fmt.Errorf("it is a %s", strings.TrimSpace(kind))
		}
		if err != nil {
			return fmt.Errorf("the bundle's head %s is no commit the clone holds: %w", head, err)
		}
		if _, err := o.git(ctx, "update-ref", fmt.Sprintf("refs/legion-cutover/%s/save-%d", pod, i), head); err != nil {
			return err
		}
	}
	return nil
}

// readBundleHeader reads the header of the bundle the container made of heads, through the blank
// line that ends it, and refuses a header of any other shape: a v2 or v3 signature; of v3's
// capabilities, only the object format, the clone's (format); prerequisites; and then, for each
// head, one ref refs/heads/save-<i> at heads[i]. It leaves r at the pack. A line longer than r's
// buffer is refused but for a prerequisite, whose subject the run does not read.
func readBundleHeader(r *bufio.Reader, format string, heads []string) error {
	line, _, err := bundleLine(r)
	if err != nil {
		return err
	}
	v3 := line == "# v3 git bundle"
	if !v3 && line != "# v2 git bundle" {
		return fmt.Errorf("the bundle begins %.80q, which is no v2 or v3 git bundle's signature", line)
	}
	bundleFormat, width := "sha1", 0
	seen := make([]bool, len(heads))
	for {
		line, long, err := bundleLine(r)
		if err != nil {
			return err
		}
		if width == 0 && !(v3 && strings.HasPrefix(line, "@")) {
			if bundleFormat != format {
				return fmt.Errorf("the bundle's objects are %.80q, and the clone's are %s", bundleFormat, format)
			}
			width = map[string]int{"sha1": 40, "sha256": 64}[format]
		}
		switch {
		case line == "" && !long:
			for i, named := range seen {
				if !named {
					return fmt.Errorf("the bundle names no refs/heads/save-%d, the head %s the run asked for", i, heads[i])
				}
			}
			return nil
		case width == 0 && !long:
			value, ok := strings.CutPrefix(line, "@object-format=")
			if !ok {
				return fmt.Errorf("the bundle holds the capability %.80q, which this run does not read", line)
			}
			bundleFormat = value
		case strings.HasPrefix(line, "-") && !slices.Contains(seen, true):
			if oid, _, _ := strings.Cut(line[1:], " "); !isObjectID(oid, width) {
				return fmt.Errorf("the bundle's header holds %.80q, which is no prerequisite", line)
			}
		case long:
			return fmt.Errorf("the bundle's header holds a line longer than %d bytes where a ref belongs", r.Size())
		default:
			oid, ref, _ := strings.Cut(line, " ")
			number, ok := strings.CutPrefix(ref, "refs/heads/save-")
			i, err := strconv.Atoi(number)
			if !isObjectID(oid, width) || !ok || err != nil || i < 0 || i >= len(heads) || strconv.Itoa(i) != number {
				return fmt.Errorf("the bundle's header holds %.80q, which is no ref of a head the run asked for", line)
			}
			if seen[i] {
				return fmt.Errorf("the bundle names %s twice", ref)
			}
			if oid != heads[i] {
				return fmt.Errorf("the bundle names %s at %s, not at the head %s the run asked for", ref, oid, heads[i])
			}
			seen[i] = true
		}
	}
}

// bundleLine is the next line of r without its newline, and whether it was longer than r's
// buffer, in which case line is its beginning and the rest of it is skipped.
func bundleLine(r *bufio.Reader) (line string, long bool, err error) {
	chunk, err := r.ReadSlice('\n')
	line = string(chunk)
	for errors.Is(err, bufio.ErrBufferFull) {
		long = true
		_, err = r.ReadSlice('\n')
	}
	if errors.Is(err, io.EOF) {
		return "", false, errors.New("the bundle ends before the blank line that ends its header")
	}
	if err != nil {
		return "", false, err
	}
	return strings.TrimSuffix(line, "\n"), long, nil
}

// isObjectID reports whether id is an object id of width hex digits, as git writes one.
func isObjectID(id string, width int) bool {
	return len(id) == width && strings.Trim(id, "0123456789abcdef") == ""
}

// tree is every entry of commit's tree, as `git ls-tree -r -z` writes it.
func (o *originClone) tree(ctx context.Context, commit string) ([]byte, error) {
	out, err := o.git(ctx, "ls-tree", "-r", "-z", "--full-tree", commit)
	return []byte(out), err
}

// git runs one git command in the clone, after the clone's other commands.
func (o *originClone) git(ctx context.Context, args ...string) (string, error) {
	return o.gitIn(ctx, nil, args...)
}

// gitIn is git with stdin read from in, or none where in is nil. Its error holds git's stderr on
// one line, as a line of the report does.
func (o *originClone) gitIn(ctx context.Context, in io.Reader, args ...string) (string, error) {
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
	cmd.Stdin, cmd.Stdout, cmd.Stderr = in, &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return stdout.String(), fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.ReplaceAll(strings.TrimSpace(stderr.String()), "\n", "; "))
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

// printSaveReport writes the run's report but for its last line (workspaceSave.run): the project's
// pause, then each pod with a line for each working copy and each local branch it could not save,
// and a line for a pod whose disk changed while it was read, then the counts. It answers the exit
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
				if change.status == '?' {
					fmt.Fprintf(&report, "    ? %s: %s\n", terminalText(change.path), terminalText(change.reason))
					continue
				}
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
		if pod.unsettled != "" {
			fmt.Fprintf(&report, "  not read: %s\n", pod.unsettled)
			failed++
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
// not read or whose commits it did not push. The commits are those origin holds on no ref but the
// copy's own branch, so a branch that already held them is named.
func (c copySave) commitWords() (string, bool) {
	commits := counted(c.commits, "commit", "commits") + " origin lacks"
	switch {
	case c.err != nil && c.branch == "":
		return fmt.Sprintf("not read: %v", c.err), false
	case c.commits == 0:
		return "nothing origin lacks", true
	case c.withheld != "":
		return commits + ", not pushed: " + c.withheld, false
	case c.err != nil && c.pushed != "":
		return fmt.Sprintf("%s, pushed to %s (%s), but %v", commits, c.branch, c.pushed, c.err), false
	case c.err != nil:
		return fmt.Sprintf("%s, not pushed to %s: %v", commits, c.branch, c.err), false
	case c.pushed == branchHeldIt:
		return fmt.Sprintf("%s that only %s holds on origin: %s", counted(c.commits, "commit", "commits"), c.branch, branchHeldIt), true
	}
	return fmt.Sprintf("%s, pushed to %s (%s)", commits, c.branch, c.pushed), true
}

// changeWords is what the run read of the tracked files c's directory holds, and false where it
// could not read them: a comparison that failed, or one that listed a path it could not compare.
func (c copySave) changeWords() (string, bool) {
	saved := ""
	if c.against != "" {
		saved = " (a file that matches " + c.against + ", which origin holds, counts as saved)"
	}
	switch {
	case c.gone:
		return "its directory is gone, so no uncommitted change was read", true
	case c.changesErr != nil:
		return fmt.Sprintf("uncommitted changes not read: %v", c.changesErr), false
	case len(c.changes) == 0:
		return "no uncommitted change" + saved, true
	}
	unread := 0
	for _, change := range c.changes {
		if change.status == '?' {
			unread++
		}
	}
	var listed []string
	if edited := len(c.changes) - unread; edited > 0 {
		listed = append(listed, counted(edited, "uncommitted change to a tracked file", "uncommitted changes to tracked files"))
	}
	if unread > 0 {
		listed = append(listed, counted(unread, "path the run could not compare", "paths the run could not compare"))
	}
	return strings.Join(listed, " and ") + saved + ", not saved:", unread == 0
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
