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
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/daemon/internal/api"
	legionclaim "github.com/sjawhar/legion/daemon/internal/claim" // main_test.go's `claim` helper holds the bare name
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
)

// newProjectSaveWorkspacesCommand is `legion project save-workspaces --work-dir <dir>`: the step
// of a project's move to another database or release that keeps the commits only its issue pods
// hold. The project must be paused, with no role left to stop, and the run reads each pod's disk
// and the pause twice to show what changed while it read them (refusal says what that shows). For
// each issue pod it reads every working copy the daemon gave the issue or one of its tasks, pushes
// the commits origin lacks to a branch of that copy, and lists what it did not save: each tracked
// file edited and not committed, each ref and jj head whose commits origin lacks, and each clone,
// working copy and kept volume it could not read. It reaches the pods as an operator does, through
// kubectl's current context, and changes nothing on their disks: see workspaceSave.
func newProjectSaveWorkspacesCommand(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "save-workspaces",
		Short: "push the commits the paused project's issue pods hold and GitHub lacks to branches, and list what it did not save",
		Long: `Push the commits that the paused project's issue pods hold and GitHub lacks to branches, and
list what it did not save. The project must be paused, and its pause must wait on no claim.

For every working copy of every issue pod, the commits under its HEAD that no branch, tag or pull
request head of origin holds go to legion/<KEY>.cutover-<date>, or legion/<KEY>.cutover-<date>.<task>
for a task's copy. Where the copy is a jj workspace whose working-copy commit holds an edit or a
description, the commits go up to that commit, so what jj snapshotted is saved too. An unrelated
git HEAD is reported separately if origin lacks its work. A branch of that name counts only where
a run in this --work-dir pushed its tip, and is moved only by a fast-forward from that tip, since
it can be a task's branch. A push goes only to the repository the daemon's record of the pod's
issue names, by commit id, after the leak guard clears it. The guard runs the shared leak check
the pod runs, held to the digest the pod carries: where the pod names a check the operator's
machine cannot resolve, the run withholds the push, and where the pod runs none, the push runs no
shared check and the report says so.

Listed and not saved: each ref of a clone (its HEAD, and every ref but refs/remotes/* and
refs/jj/*: a branch, a tag, refs/stash and the stashes before it, refs/notes, a ref of any other
name, a git worktree's own refs) and each head jj shows whose
commits origin lacks, which no saved copy holds and one of which has a change or a description;
each tracked file that matches neither the copy's HEAD, nor its own bookmark's child of HEAD on
origin, nor the jj working-copy commit origin holds; a clone of any other repository; a directory
with a .git or a .jj that no git worktree names; and a kept volume that no running pod mounts. A
file in no commit and not in the copy's git index, such as a new file jj has not snapshotted yet,
is not listed. A git worktree outside the workspaces, such as a pre-push check's scratch checkout,
is no working copy: nothing of it is pushed, its HEAD is compared as a ref is, and its tracked files
as a copy's are. The command changes nothing in the pods; a pod whose disk changed while it was read
is not read, and the last line says whether the pause held until the last pod was read.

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

// savedProject is what a run reads of the daemon's state: the project, where its pods run, its
// pause, the repository the record of each issue names, and the deployment's private-name rule
// file, "" for none.
type savedProject struct {
	key, token, namespace, image string
	paused                       *api.PausedView
	repos                        map[string]ghrepo.Repository
	rulesFile                    string
}

// run is the command's body: the refusal of a project that is not paused, then every issue pod
// read, the project's kept volumes read, the daemon's state read again, and the report. It exits 1
// when a pod, a clone, a working copy or a kept volume could not be read, a commit origin lacks was
// not pushed, or the pause the run began under did not stand, waiting on no claim, until every pod
// was read.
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

	r := &saveRun{workspaceSave: s, pods: pods, image: project.image, repos: project.repos, rulesFile: project.rulesFile,
		origins: map[ghrepo.Repository]*originClone{}}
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
	kept := readKeptVolumes(ctx, pods, issuePods)
	again, err := s.project(ctx)
	code := printSaveReport(s.stdout, project, s.date, results, kept)
	line, held := project.pauseAfter(again, err)
	fmt.Fprintln(s.stdout, line)
	if !held {
		return 1
	}
	return code
}

// keptRead is what a run read of the project's kept volumes: each one no running issue pod mounts,
// or why they could not be listed.
type keptRead struct {
	unmounted []keptVolume
	err       error
}

// readKeptVolumes lists the project's kept volumes, and answers each that no running pod of pods
// mounts: an idle release, an eviction or a pod's replacement can leave a kept volume with no pod,
// and whatever its issue's roles left unpushed there is on no disk the run reads. The setting that
// makes them (keep_volume) is not asked: a volume kept before it was turned off stays until its
// issue's next launch.
func readKeptVolumes(ctx context.Context, pods projectPods, issuePods []projectPod) keptRead {
	volumes, err := pods.keptVolumes(ctx)
	if err != nil {
		return keptRead{err: err}
	}
	mounted := map[string]bool{}
	for _, pod := range issuePods {
		if pod.phase == "Running" {
			for _, claim := range pod.claims {
				mounted[claim] = true
			}
		}
	}
	var kept keptRead
	for _, volume := range volumes {
		if !mounted[volume.name] {
			kept.unmounted = append(kept.unmounted, volume)
		}
	}
	slices.SortFunc(kept.unmounted, func(a, b keptVolume) int { return strings.Compare(a.name, b.name) })
	return kept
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
		Issues   map[string]struct {
			Repo string `json:"repo"`
		} `json:"issues"`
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
	repos := map[string]ghrepo.Repository{}
	for key, issue := range state.Issues {
		if repo, err := ghrepo.Parse("issue repository", issue.Repo); err == nil {
			repos[key] = repo
		}
	}
	return savedProject{key: state.Settings.Project, token: token, namespace: kubernetes.Namespace, image: kubernetes.Image, paused: state.Paused,
		repos: repos, rulesFile: state.Settings.PrivateNameRulesFile}, nil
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

// saveRun is a run past its refusals: the pods, the worker image the bundles are made in, the
// repository the record of each issue names, the deployment's private-name rule file, and the bare
// clone of each repository a pod holds, made once for the run.
type saveRun struct {
	workspaceSave
	pods      projectPods
	image     string
	repos     map[string]ghrepo.Repository
	rulesFile string

	mu      sync.Mutex
	origins map[ghrepo.Repository]*originClone
}

// podSave is what a run did with one issue pod: why it could not read the pod, or what it did
// with each clone, and each directory with a .git or a .jj no git worktree names (unnamed); and
// unsettled, why that reading is no evidence of what the pod holds: its disk changed while the run
// read it, or could not be listed again.
type podSave struct {
	pod       projectPod
	err       error
	clones    []cloneSave
	unnamed   []string
	unsettled string
}

// cloneSave is what a run did with one clone of a pod: why it could not read all of it (notRead),
// each working copy it read, and each tip whose commits it did not save.
type cloneSave struct {
	repo    ghrepo.Repository
	notRead []string
	copies  []copySave
	tips    []tipSave
}

// tipSave is a tip of a clone whose commits the run did not save, and why.
type tipSave struct {
	tip
	why string
}

// copySave is what a run did with one working copy. name is the copy's directory, the issue's key
// or the key and a task's part, lower-cased; part is that task part, "" for the issue's own copy;
// dir is the directory as the pod sees it; err is a copy the run could not read. An outside copy
// is a git worktree whose record names a directory outside the workspaces layout, such as the
// scratch checkout the worker image's pre-push step makes (podClone.outsideLayout), named for its
// record: no working copy the daemon gave, so nothing of it is pushed, its HEAD is compared with
// origin as a ref of the clone is (podClone.tips), and its files as a copy's are.
type copySave struct {
	repo    ghrepo.Repository
	name    string
	part    string
	dir     string
	head    string
	outside bool
	// working is jj's working-copy commit of the copy's workspace when it holds work: the commit
	// the run pushes in head's place, so the edits jj snapshotted are saved.
	working string
	// index is the entries of the git index of the copy's worktree, as the listing read it.
	index []indexEntry
	err   error
	// commits is how many commits under head origin lacks; branch, where they went; pushed, how
	// the push went there; withheld, why they were not pushed; refusal, the leak guard's answer
	// where it refused them, a line each. noSharedCheck is a push whose issue pod carries no
	// checker digest, so no shared leak check gated it, only the operator's private-name rules.
	commits       int
	branch        string
	pushed        string
	withheld      string
	refusal       []string
	noSharedCheck bool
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

// savePod reads one issue pod's disk and saves what each of its clones holds, then lists the disk
// again: a listing that changed while the run read the pod is an agent that may still run there. A
// clone is saved only where it is of the repository the daemon's record of the pod's issue names:
// the directories of a pod's disk are a role's to write, and a clone of any other repository would
// have the operator's credential push to a repository a role chose.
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
	record := r.repos[pod.issue]
	for _, repo := range disk.repositories() {
		if !strings.EqualFold(repo.String(), record.String()) {
			result.clones = append(result.clones, foreignClone(disk, disk.clones[repo], pod.issue, record))
			continue
		}
		result.clones = append(result.clones, r.saveClone(ctx, pod, disk, disk.clones[repo], record))
	}
	result.unnamed = disk.unnamedCopies()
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
// it, one of its git worktrees, its HEAD, its stash's reflog, jj's operation log, or the .git or
// .jj of a working copy; or says only that they differ. Each ref holds a commit id (readPodDisk),
// "none" where the listing has no such ref.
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
				return fmt.Sprintf("%s worktree %s's gitdir, index or refs changed", repo, terminalText(id))
			}
		}
		switch {
		case was.head != is.head:
			return fmt.Sprintf("%s HEAD was %s, and is %s", repo, terminalText(none(was.head)), terminalText(none(is.head)))
		case !slices.Equal(was.stash, is.stash):
			return fmt.Sprintf("%s refs/stash's reflog changed", repo)
		case !reflect.DeepEqual(was.jj, is.jj):
			return fmt.Sprintf("%s jj's operation log changed", repo)
		}
	}
	for _, dir := range keysOfBoth(before.copies, after.copies) {
		if before.copies[dir] != after.copies[dir] {
			return fmt.Sprintf("the .git or .jj of the working copy %s changed", terminalText(dir))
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

// unsavedTip is why the report lists a tip of a clone of the issue's repository.
const unsavedTip = "origin lacks it and no saved working copy holds it; not saved"

// saveClone saves one clone of pod, of repo, the repository the daemon's record of pod's issue
// names: the commits origin lacks, fetched from the pod where origin's clone does not hold them,
// pushed to a branch of each working copy, up to jj's working-copy commit of the copy's own jj
// workspace where that holds work; then each copy's edits, and each tip of the clone whose commits
// the pushes left unsaved (unsavedTips).
func (r *saveRun) saveClone(ctx context.Context, pod projectPod, disk podDisk, clone *podClone, repo ghrepo.Repository) cloneSave {
	saved := cloneSave{repo: clone.repo}
	copies, refused := clone.workingCopies(disk, pod.issue)
	tips, err := clone.tips()
	if err != nil {
		saved.notRead = append(saved.notRead, "jj's view of its commits could not be read, so no commit that jj alone shows was compared with origin: "+err.Error())
	}
	origin, err := r.origin(ctx, repo)
	if err != nil {
		for i := range copies {
			copies[i].err = err
		}
		saved.notRead = append(saved.notRead, "its origin could not be fetched, so none of its refs and jj heads was compared with origin: "+err.Error())
		saved.copies = append(copies, refused...)
		return saved
	}

	var wanted []string
	for i := range copies {
		c := &copies[i]
		if c.head == "" {
			continue
		}
		wanted = append(wanted, c.head)
		// Legion adds each copy's jj workspace under its directory's name (internal/workspace's
		// createWorkspace).
		if c.err == nil && !c.outside && disk.copies[c.dir].jj {
			if working := clone.jjWorkingCopy(filepath.Base(c.dir)); working != "" && working != c.head {
				c.working = working
				wanted = append(wanted, working)
			}
		}
	}
	for _, t := range tips {
		wanted = append(wanted, t.commit)
	}
	slices.Sort(wanted)
	wanted = slices.Compact(wanted)
	missing, err := origin.missing(ctx, wanted)
	if err != nil {
		missing = wanted
	} else if len(missing) > 0 {
		err = r.fetchFromPod(ctx, pod, clone.repo, origin, missing)
		// Another pod's fetch can store some of these commits after the read above and before this
		// pod's bundle, which then leaves them out, or holds nothing and fails. What the fetch is for
		// is that origin's clone holds them, checked, whichever pod they came from.
		if err != nil {
			if still, again := origin.missing(ctx, missing); again == nil && len(still) == 0 {
				err = nil
			}
		}
	}
	if err != nil {
		for i := range copies {
			if slices.Contains(missing, copies[i].head) {
				copies[i].err = err
			}
		}
		if slices.ContainsFunc(tips, func(t tip) bool { return slices.Contains(missing, t.commit) }) {
			saved.notRead = append(saved.notRead, "its refs and jj heads whose commits origin's clone lacked were not compared with origin: "+err.Error())
		}
		tips = slices.DeleteFunc(tips, func(t tip) bool { return slices.Contains(missing, t.commit) })
	}

	var held []string
	for i := range copies {
		c := &copies[i]
		if c.err != nil || c.head == "" {
			continue
		}
		if !c.outside {
			if c.working != "" {
				descends, ancestryErr := origin.isAncestor(ctx, c.head, c.working)
				if ancestryErr != nil {
					c.err = ancestryErr
					continue
				}
				if descends {
					if !origin.extends(ctx, c.head, c.working) {
						c.working = ""
					}
				} else {
					work, workErr := origin.work(ctx, []string{c.working})
					if workErr != nil {
						c.err = workErr
						continue
					}
					if work[c.working] {
						tips = append(tips, tip{name: "worktree " + c.name + "'s HEAD", commit: c.head})
					} else {
						c.working = ""
					}
				}
			}
			r.push(ctx, pod.issue, pod.checker, origin, c)
			if c.err == nil && c.withheld == "" {
				held = append(held, cmp.Or(c.working, c.head))
			}
		}
		r.readChanges(ctx, pod, origin, clone, c)
	}
	unsaved, err := origin.unsavedTips(ctx, tips, held)
	if err != nil {
		saved.notRead = append(saved.notRead, "its refs and jj heads were not compared with origin: "+err.Error())
	}
	for _, t := range unsaved {
		saved.tips = append(saved.tips, tipSave{tip: t, why: unsavedTip})
	}
	saved.copies = append(copies, refused...)
	return saved
}

// foreignClone is a clone of another repository than record, the one the daemon's record of issue
// names (zero for none): the run fetches and pushes nothing of it with the operator's credential,
// and reads it as not read. So a person can decide what to keep, it lists each working copy's HEAD
// and each tip but a tag (a clone holds every tag origin has) that no remote-tracking ref of the
// clone names, none of them compared with any origin.
func foreignClone(disk podDisk, clone *podClone, issue string, record ghrepo.Repository) cloneSave {
	names := "names no repository"
	if !record.IsZero() {
		names = "names " + record.String()
	}
	saved := cloneSave{repo: clone.repo, notRead: []string{fmt.Sprintf(
		"the daemon's record of %s %s, not this one, so the run fetched and pushed nothing of this clone; read what is listed below it and push what you keep by hand", issue, names)}}
	copies, refused := clone.workingCopies(disk, issue)
	tips, err := clone.tips()
	if err != nil {
		saved.notRead = append(saved.notRead, "jj's view of its commits could not be read: "+err.Error())
	}
	origin := map[string]bool{}
	for ref, commit := range clone.refs {
		if strings.HasPrefix(ref, "refs/remotes/") {
			origin[commit] = true
		}
	}
	const why = "not compared with origin, and not pushed"
	for _, c := range slices.Concat(copies, refused) {
		if c.head != "" && !c.outside && !origin[c.head] {
			saved.tips = append(saved.tips, tipSave{tip: tip{name: c.name, commit: c.head}, why: why})
		}
	}
	for _, t := range tips {
		if !origin[t.commit] && !strings.HasPrefix(t.name, "tag ") {
			saved.tips = append(saved.tips, tipSave{tip: t, why: why})
		}
	}
	return saved
}

// push sends commits under c's head or jj's working-copy commit (c.working) that origin lacks to
// the copy's branch, unless they change a workflow, the leak guard refuses them, or the branch is
// one this work directory did not make. The operator's credential may push a workflow the agents'
// App could not. checker is the manifest digest of the shared leak check the push's issue pod
// carries ("" for a pod that runs none), under which the guard runs, so the save runs the very
// check the pod's own push passes.
func (r *saveRun) push(ctx context.Context, issue, checker string, origin *originClone, c *copySave) {
	branch := legionclaim.IssueBranch(issue) + ".cutover-" + r.date
	if c.part != "" {
		branch += "." + c.part
	}
	target := cmp.Or(c.working, c.head)
	// The copy's own branch is left out of what origin holds, so a run after the one that pushed
	// there still names the branch that keeps these commits.
	commits, err := origin.lacksBeside(ctx, target, branch)
	if err != nil {
		c.err = err
		return
	}
	c.commits = commits
	if commits == 0 {
		return
	}
	c.branch = branch
	workflows, err := origin.workflowsChanged(ctx, target)
	switch {
	case err != nil:
		c.err = err
	case len(workflows) > 0:
		c.withheld = fmt.Sprintf("its commits change %s, which the agents' App may not push, so read them and push them by hand", strings.Join(workflows, ", "))
	default:
		c.noSharedCheck = checker == ""
		c.pushed, c.withheld, c.refusal, c.err = origin.save(ctx, target, branch, checker)
	}
}

// readChanges lists the tracked files of c's directory that match neither its commit, nor its own
// bookmark's child of that commit on origin, nor jj's working-copy commit of the copy that origin
// holds once the run pushed it or found it there. The child alone would hide an edit to a file it
// deleted, and it need not be jj's snapshot of this copy, so HEAD is always compared. An outside
// copy has no bookmark of its own.
func (r *saveRun) readChanges(ctx context.Context, pod projectPod, origin *originClone, clone *podClone, c *copySave) {
	head, err := origin.tree(ctx, c.head)
	if err != nil {
		c.changesErr = err
		return
	}
	trees := [][]byte{head}
	var against []string
	bookmark := legionclaim.TaskBranch(pod.issue, c.part)
	if tip, ok := clone.refs["refs/heads/"+bookmark]; ok && !c.outside && tip != c.head && origin.holdsChildOf(ctx, tip, c.head) {
		child, err := origin.tree(ctx, tip)
		if err != nil {
			c.changesErr = err
			return
		}
		trees, against = append(trees, child), append(against, bookmark+" at "+tip)
	}
	if c.working != "" && c.err == nil && c.withheld == "" {
		working, err := origin.tree(ctx, c.working)
		if err != nil {
			c.changesErr = err
			return
		}
		trees, against = append(trees, working), append(against, "jj's working-copy commit "+c.working)
	}
	c.against = strings.Join(against, " or ")
	c.changes, c.gone, c.changesErr = readPodChanges(ctx, r.pods, pod.name, c.dir, c.head, trees, c.index)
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
	path := filepath.Join(dir, objects)
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	// The container writes in dir, so whatever it left at path is replaced, never written through.
	archive, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	defer os.Remove(path)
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

// origin is the run's bare clone of repo in the work directory, fetched from GitHub once a run, with
// the leak guard its pushes pass. The guard's gits find the clone by GIT_DIR, as a hook's gits find
// the repository `git --git-dir` pushes from, since a git under safe.bareRepository=explicit
// refuses a bare repository it finds by its directory alone.
func (r *saveRun) origin(ctx context.Context, repo ghrepo.Repository) (*originClone, error) {
	r.mu.Lock()
	o, ok := r.origins[repo]
	if !ok {
		dir := filepath.Join(r.workDir, "clones", repo.Owner(), repo.Name()+".git")
		o = &originClone{dir: dir, env: r.gitEnv, url: r.remote(repo), stderr: r.stderr,
			guardEnv: append(slices.Clip(r.guardEnv()), "GIT_DIR="+dir), guards: map[string]*leakguard.Guard{}}
		r.origins[repo] = o
	}
	r.mu.Unlock()
	o.ready.Do(func() { o.err = o.fetch(ctx, o.url) })
	return o, o.err
}

// guardEnv is the environment the leak guard of the run's pushes reads and starts its children
// from: git's in the bare clones, naming the rule file the daemon's settings name where it names
// none of its own. A pod's guard runs the deployment's rules, and a file named here that this
// machine cannot read refuses every push, as it refuses a pod's.
func (r *saveRun) guardEnv() []string {
	env := r.gitEnv
	if env == nil {
		env = operatorGitEnv()
	}
	named := slices.ContainsFunc(env, func(entry string) bool {
		value, ok := strings.CutPrefix(entry, leakguard.RulesFileVar+"=")
		return ok && value != ""
	})
	if r.rulesFile != "" && !named {
		env = append(slices.Clip(env), leakguard.RulesFileVar+"="+r.rulesFile)
	}
	return env
}

// originClone is a bare clone of a repository whose branches, tags and pull requests' heads are
// origin's own: what it reaches, origin holds. url is origin's. Its git commands take turns.
//
// A push runs the leak guard under the checker digest the push's issue pod carries, so the save
// runs the very check the pod's own pre-push hook runs: guardEnv is the guard's base environment
// (git's in the clone, with GIT_DIR), and guardFor adds the checker to it and keeps one guard per
// checker, since the clone and its fetch are the costly part and are shared.
type originClone struct {
	dir      string
	env      []string
	url      string
	guardEnv []string
	stderr   io.Writer
	ready    sync.Once
	err      error
	mu       sync.Mutex

	guardMu sync.Mutex
	guards  map[string]*leakguard.Guard
}

// guardFor is the leak guard that holds a push to the checker digest the push's issue pod carries,
// "" for a pod that runs no shared check. Its environment is guardEnv with CheckerVar set to the
// digest where there is one, so the guard resolves the operator's shared check and refuses the
// push where it cannot resolve it, or runs none where the pod carries none. One guard is kept per
// checker, so the clone and its fetch are not remade for each push.
func (o *originClone) guardFor(checker string) *leakguard.Guard {
	o.guardMu.Lock()
	defer o.guardMu.Unlock()
	if guard, ok := o.guards[checker]; ok {
		return guard
	}
	env := slices.DeleteFunc(slices.Clone(o.guardEnv), func(entry string) bool {
		key, _, _ := strings.Cut(entry, "=")
		return key == leakguard.CheckerVar || key == leakguard.BytecodeCheckerVar
	})
	if checker != "" {
		env = append(env, leakguard.CheckerVar+"="+checker)
	}
	guard := leakguard.New(leakguard.Options{Env: env, DeploymentCheckOnly: true, Curl: leakguardCurl, RoleState: ghRoleStateBase, Stderr: o.stderr})
	o.guards[checker] = guard
	return guard
}

// fetch makes the clone where there is none and brings its refs to origin's. It makes it with git
// clone, not git init, so the clone's object format is origin's: a fetch into a clone of the other
// format fails.
func (o *originClone) fetch(ctx context.Context, url string) error {
	if _, err := os.Stat(o.dir); errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(filepath.Dir(o.dir), 0o700); err != nil {
			return err
		}
		if _, err := o.git(ctx, "clone", "--quiet", "--bare", url, o.dir); err != nil {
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

// missing is each of ids that is no object of the clone, which a fetch from the pod must bring.
func (o *originClone) missing(ctx context.Context, ids []string) ([]string, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	out, err := o.gitIn(ctx, strings.NewReader(strings.Join(ids, "\n")+"\n"), "cat-file", "--batch-check=%(objectname)")
	if err != nil {
		return nil, err
	}
	var missing []string
	for _, line := range strings.Split(out, "\n") {
		if id, ok := strings.CutSuffix(line, " missing"); ok {
			missing = append(missing, id)
		}
	}
	return missing, nil
}

// unsavedTips is each of tips whose commits origin lacks, beside held (the commits of the working
// copies the run saved), where one of those commits is work (originClone.work). A tip of an
// annotated tag is its commit; one that names no commit, such as a tag of a tree, names nothing to
// save.
func (o *originClone) unsavedTips(ctx context.Context, tips []tip, held []string) ([]tip, error) {
	if len(tips) == 0 {
		return nil, nil
	}
	var peel strings.Builder
	for _, t := range tips {
		fmt.Fprintf(&peel, "%s^{commit} %s\n", t.commit, t.commit)
	}
	out, err := o.gitIn(ctx, strings.NewReader(peel.String()), "cat-file", "--batch-check=%(objectname) %(rest)")
	if err != nil {
		return nil, err
	}
	commits := map[string]string{}
	var walk strings.Builder
	for _, line := range strings.Split(out, "\n") {
		if commit, named, ok := strings.Cut(line, " "); ok && objectID.MatchString(commit) && objectID.MatchString(named) {
			commits[named] = commit
			fmt.Fprintln(&walk, commit)
		}
	}
	for _, commit := range held {
		fmt.Fprintln(&walk, "^"+commit)
	}
	// A walk's own commits come on stdin, which the --not before it does not turn.
	out, err = o.gitIn(ctx, strings.NewReader(walk.String()), slices.Concat([]string{"rev-list", "--topo-order", "--stdin", "--not"}, originRefs)...)
	if err != nil {
		return nil, err
	}
	work, err := o.work(ctx, strings.Fields(out))
	if err != nil {
		return nil, err
	}
	var unsaved []tip
	for _, t := range tips {
		if work[commits[t.commit]] {
			unsaved = append(unsaved, t)
		}
	}
	return unsaved, nil
}

// commitObject is a commit as the clone holds it: its tree, its parents and its message.
type commitObject struct {
	tree    string
	parents []string
	message string
}

// commitObjects reads each commit of ids, by its id.
func (o *originClone) commitObjects(ctx context.Context, ids []string) (map[string]commitObject, error) {
	objects := map[string]commitObject{}
	if len(ids) == 0 {
		return objects, nil
	}
	out, err := o.gitIn(ctx, strings.NewReader(strings.Join(ids, "\n")+"\n"), "cat-file", "--batch")
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		header, body, _ := strings.Cut(out, "\n")
		fields := strings.Fields(header)
		size := -1
		if len(fields) == 3 && fields[0] == id && fields[1] == "commit" {
			size, _ = strconv.Atoi(fields[2])
		}
		if size < 0 || size >= len(body) {
			return nil, fmt.Errorf("git cat-file answered %.120q for the commit %s", header, id)
		}
		headers, message, _ := strings.Cut(body[:size], "\n\n")
		commit := commitObject{message: message}
		for _, line := range strings.Split(headers, "\n") {
			if tree, ok := strings.CutPrefix(line, "tree "); ok {
				commit.tree = tree
			} else if parent, ok := strings.CutPrefix(line, "parent "); ok {
				commit.parents = append(commit.parents, parent)
			}
		}
		objects[id] = commit
		out = body[size+1:]
	}
	return objects, nil
}

// emptyTree is the id of the tree that holds nothing, in the object format whose ids are as long as
// id.
func emptyTree(id string) string {
	if len(id) == 64 {
		return "6ef19b41225c5369f1c104d45d8d85efa9b057b53b14b4b9b939dd74decc5321"
	}
	return "4b825dc642cb6eb9a060e54bf8d69288fbee4904"
}

// work judges each of commits, listed each before its parents as rev-list --topo-order lists them,
// as workspace.ReadAllWork counts work before the daemon deletes a paused pod: a commit is work
// where it has a description, a change from a parent, or is a root commit of a tree that is not
// empty, or where a parent of it among commits is work. So a working copy's empty commit that jj
// made with no description is none.
func (o *originClone) work(ctx context.Context, commits []string) (map[string]bool, error) {
	work := map[string]bool{}
	if len(commits) == 0 {
		return work, nil
	}
	objects, err := o.commitObjects(ctx, commits)
	if err != nil {
		return nil, err
	}
	var outside []string
	for _, commit := range objects {
		for _, parent := range commit.parents {
			if _, ok := objects[parent]; !ok && !slices.Contains(outside, parent) {
				outside = append(outside, parent)
			}
		}
	}
	parents, err := o.commitObjects(ctx, outside)
	if err != nil {
		return nil, err
	}
	for _, id := range slices.Backward(commits) {
		commit := objects[id]
		holds := strings.TrimSpace(commit.message) != "" || (len(commit.parents) == 0 && commit.tree != emptyTree(commit.tree))
		for _, parent := range commit.parents {
			own, inside := objects[parent]
			if !inside {
				own = parents[parent]
			}
			holds = holds || own.tree != commit.tree || work[parent]
		}
		work[id] = holds
	}
	return work, nil
}

// extends reports whether commit descends from base and holds work base does not (work): jj's
// working-copy commit of a copy, which the run pushes in place of the copy's HEAD where it does.
// Every workspace's new working-copy commit is empty with no description, and no work.
func (o *originClone) extends(ctx context.Context, base, commit string) bool {
	if descends, err := o.isAncestor(ctx, base, commit); err != nil || !descends {
		return false
	}
	out, err := o.git(ctx, "rev-list", "--topo-order", commit, "--not", base)
	if err != nil {
		return false
	}
	work, err := o.work(ctx, strings.Fields(out))
	return err == nil && work[commit]
}

// holdsChildOf reports whether origin holds tip and tip's first parent is commit.
func (o *originClone) holdsChildOf(ctx context.Context, tip, commit string) bool {
	if commits, err := o.lacks(ctx, tip); err != nil || commits > 0 {
		return false
	}
	parent, err := o.git(ctx, "rev-parse", "--verify", "--quiet", tip+"^1")
	return err == nil && strings.TrimSpace(parent) == commit
}

// workflowsChanged is each workflow changed by commits not held by an origin branch or tag.
func (o *originClone) workflowsChanged(ctx context.Context, commit string) ([]string, error) {
	// --diff-merges=first-parent: without it a merge shows no diff, and a workflow a merge brought
	// into the branch would pass this guard unseen.
	out, err := o.git(ctx, "log", "--format=", "--name-only", "--diff-merges=first-parent", commit, "--not", "--branches", "--tags", "--", ".github/workflows/")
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

// save puts commit on origin's branch, and answers how it went or why it did not, with the leak
// guard's answer a line each where it refused the push. It creates a branch origin has none of, and
// of a branch origin holds it takes only one whose tip a run in this work directory pushed: it
// leaves that one where it already holds commit, and moves it only where commit descends from that
// tip. legion/<KEY>.cutover-<date> is also the branch of a task of KEY with that slug
// (legionclaim.TaskBranch), so a branch of that name the run did not push neither takes nor keeps
// the copy's commits: a person can delete a task's branch. Each push leases the tip the run read,
// so a branch made or moved on origin since the run's fetch is refused, and none is a force in
// effect: it creates the branch or fast-forwards it from that tip. The push names commit by its id,
// so what goes is what the guard read.
func (o *originClone) save(ctx context.Context, commit, branch, checker string) (pushed, withheld string, refusal []string, err error) {
	tip, err := o.ref(ctx, "refs/heads/"+branch)
	if err != nil {
		return "", "", nil, err
	}
	if tip != "" {
		ours, err := o.ref(ctx, pushedRefs+branch)
		if err != nil {
			return "", "", nil, err
		}
		if ours != tip {
			return "", fmt.Sprintf("origin already holds %s at %s, which no run in this work directory pushed: it can be the branch of a task of that slug, so push the commits by hand to a branch of another name", branch, tip), nil, nil
		}
		held, err := o.isAncestor(ctx, commit, tip)
		if err != nil {
			return "", "", nil, err
		}
		if held {
			return branchHeldIt, "", nil, nil
		}
		descends, err := o.isAncestor(ctx, tip, commit)
		if err != nil {
			return "", "", nil, err
		}
		if !descends {
			return "", fmt.Sprintf("origin's %s is at %s, which a run in this work directory pushed, and %s does not descend from it, so push the commits by hand to a branch of another name", branch, tip, commit), nil, nil
		}
	}
	if err := o.leakCheck(ctx, commit, branch, tip, checker); err != nil {
		return "", "the leak guard refused the push, so read its report and retry once it clears the commits", strings.Split(err.Error(), "\n"), nil
	}
	pushed, err = o.push(ctx, commit, branch, tip)
	if err != nil || pushed == branchHeldIt {
		return pushed, "", nil, err
	}
	if _, err := o.git(ctx, "update-ref", pushedRefs+branch, commit); err != nil {
		return pushed, "", nil, fmt.Errorf("the work directory did not record the push, so a later run will not move the branch: %w", err)
	}
	return pushed, "", nil, nil
}

// leakCheck runs the leak guard held to checker, the manifest digest of the shared check the
// push's issue pod carries ("" for a pod that runs none, which runs no shared check), over the
// push of commit to branch while origin's branch is at expect. Its error is the guard's refusal,
// or a shared check it could not resolve under a checker: either refuses the push.
func (o *originClone) leakCheck(ctx context.Context, commit, branch, expect, checker string) error {
	return o.guardFor(checker).Push(ctx, leakguard.PushRequest{Dir: o.dir, Remote: "origin", URL: o.url, Updates: []leakguard.Update{{
		LocalRef: commit, LocalSHA: commit, RemoteRef: "refs/heads/" + branch, RemoteSHA: cmp.Or(expect, strings.Repeat("0", len(commit))),
	}}})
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
// The container writes in the bundle's directory, so the bundle is opened as a regular file alone:
// not through a link, and not a FIFO, whose open would wait for a writer.
func (o *originClone) fetchBundle(ctx context.Context, bundle, pod string, heads []string) error {
	format, err := o.git(ctx, "rev-parse", "--show-object-format")
	if err != nil {
		return err
	}
	file, err := os.OpenFile(bundle, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is no regular file, so the run does not read it", bundle)
	}
	r := bufio.NewReaderSize(file, 64<<10)
	if err := readBundleHeader(r, strings.TrimSpace(format), heads); err != nil {
		return fmt.Errorf("the bundle the container made of the pod's commits: %w", err)
	}
	if _, err := o.gitIn(ctx, r, "index-pack", "--stdin", "--fix-thin", "--strict"); err != nil {
		return fmt.Errorf("git's check of each object of the pod's commits refused them: %w", err)
	}
	for i, head := range heads {
		if _, err := o.git(ctx, "cat-file", "-e", head); err != nil {
			return fmt.Errorf("the bundle's head %s is no object the clone holds: %w", head, err)
		}
		if _, err := o.git(ctx, "update-ref", fmt.Sprintf("refs/legion-cutover/%s/save-%d", pod, i), head); err != nil {
			return err
		}
	}
	return nil
}

// readBundleHeader reads the header of the bundle the container made of heads, through the blank
// line that ends it, and refuses a header of any other shape: a v2 or v3 signature; of v3's
// capabilities, only the object format, the clone's (format); prerequisites; and then refs, each
// refs/save/<i> at heads[i], once at most. A head the bundle names no ref of is one whose objects
// origin's clone held when the container made it, as another pod's fetch can have stored them;
// fetchBundle holds the clone to having every head. It leaves r at the pack. A line longer than
// r's buffer is refused but for a prerequisite, whose subject the run does not read.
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
			number, ok := strings.CutPrefix(ref, "refs/save/")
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
	// --git-dir names the bare clone, which a git under safe.bareRepository=explicit does not find
	// by its working directory alone.
	if _, err := os.Stat(o.dir); err == nil {
		cmd.Dir = o.dir
		cmd.Args = slices.Insert(cmd.Args, 1, "--git-dir="+o.dir)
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
// pause; then each pod, with a line for each clone it could not read whole, for each working copy,
// with the leak guard's answer and the files it lists below it, for each tip whose commits it did
// not save, for each directory with a .git or a .jj no git worktree names, and for a pod whose disk
// changed while it was read; then a line for each kept volume it could not read; then the counts.
// Every name a role chose (a worktree's id, a copy's or a ref's name, a path) goes through
// terminalText. It answers the exit status: 1 when anything could not be read or a commit origin
// lacks was not saved.
func printSaveReport(w io.Writer, project savedProject, date string, pods []podSave, kept keptRead) int {
	var report strings.Builder
	fmt.Fprintf(&report, "project %s: %s\n", project.key, pausedSummary(project.paused))
	fmt.Fprintf(&report, "%s; each commit origin lacks goes to legion/<KEY>.cutover-%s\n", counted(len(pods), "issue pod", "issue pods"), date)
	var saved, changes, changedCopies, tips, failed int
	for _, pod := range pods {
		if pod.err != nil {
			fmt.Fprintf(&report, "pod %s (%s): not read: %v\n", pod.pod.name, terminalText(pod.pod.issue), pod.err)
			failed++
			continue
		}
		fmt.Fprintf(&report, "pod %s (%s)\n", pod.pod.name, pod.pod.issue)
		for _, clone := range pod.clones {
			if len(clone.notRead) > 0 {
				fmt.Fprintf(&report, "  %s: not read: %s\n", clone.repo, strings.Join(clone.notRead, "; "))
				failed++
			}
			for _, c := range clone.copies {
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
				fmt.Fprintf(&report, "  %s %s%s: %s\n", c.repo, terminalText(c.name), at(c.head), line)
				for _, refused := range c.refusal {
					fmt.Fprintf(&report, "    %s\n", terminalText(refused))
				}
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
			for _, t := range clone.tips {
				fmt.Fprintf(&report, "  %s %s at %s: %s\n", clone.repo, terminalText(t.name), t.commit, t.why)
				tips++
			}
		}
		for _, dir := range pod.unnamed {
			fmt.Fprintf(&report, "  working copy %s: not read: no git worktree of a clone on the disk names it, so the run cannot say which commit it stands on or compare its files\n", terminalText(dir))
			failed++
		}
		if pod.unsettled != "" {
			fmt.Fprintf(&report, "  not read: %s\n", pod.unsettled)
			failed++
		}
	}
	if kept.err != nil {
		fmt.Fprintf(&report, "kept volumes: not read: they could not be listed, so a kept volume no running pod mounts is not reported: %v\n", kept.err)
		failed++
	}
	for _, volume := range kept.unmounted {
		fmt.Fprintf(&report, "kept volume %s (%s): not read: no running issue pod of the project mounts it, so what its issue's roles left on it is on no disk the run read\n",
			terminalText(volume.name), terminalText(volume.issue))
		failed++
	}
	fmt.Fprintf(&report, "saved %s to branches; not saved: %s in %s, %s; failed: %d\n", counted(saved, "working copy", "working copies"),
		counted(changes, "uncommitted change", "uncommitted changes"), counted(changedCopies, "working copy", "working copies"),
		counted(tips, "ref or jj head", "refs or jj heads"), failed)
	_, _ = io.WriteString(w, report.String())
	// A ref or a jj head whose commits origin lacks is work this run did not push, as a failed copy
	// is, so both decide the status the docs promise.
	if failed > 0 || tips > 0 {
		return 1
	}
	return 0
}

// commitWords is what the run did with the commits under c's head, or under jj's working-copy
// commit it pushed in head's place, and false for a copy it could not read or whose commits it did
// not push. The commits are those origin holds on no ref but the copy's own branch, so a branch that
// already held them is named. An outside copy's commits are its HEAD's, which tips compares.
func (c copySave) commitWords() (string, bool) {
	commits := counted(c.commits, "commit", "commits") + " origin lacks"
	if c.working != "" {
		commits += " up to jj's working-copy commit " + c.working
	}
	switch {
	case c.err != nil && c.branch == "":
		return fmt.Sprintf("not read: %v", c.err), false
	case c.outside:
		return "outside the workspaces, so nothing of it is pushed; its HEAD is compared with origin as a ref is", true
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
	note := ""
	if c.noSharedCheck {
		note = ", under no shared leak check (its pod runs none)"
	}
	return fmt.Sprintf("%s, pushed to %s (%s)%s", commits, c.branch, c.pushed, note), true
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
		return "no uncommitted change to a tracked file" + saved, true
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
