package capacity

import (
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/legion/daemon/internal/sim/capacity/selection"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// A candidate trace is the candidate's job's only where every file that job reads is the same blob
// at the trace's execution revision and at the final workload (contentProof): its workflow file and
// each local workflow it is called through, each file of each `./` local action its steps use (a
// composite action's own steps and the local actions they use among them), and each repository
// script a `run:` step invokes (InvokedScripts). `capacity inputs --git-dir` reads those files of
// every job of each traced run at its execution revision and at the final head
// (PrepareTraceContent), and the binding compares them.

// revisionFiles reads the files of one revision: a file's content, and whether the revision holds
// it; and the files directly in a directory, and whether they are known.
type revisionFiles interface {
	file(path string) (string, bool)
	dir(dir string) ([]string, bool)
}

// jobContent is every file the job key of the workflow at path reads, as files give them, in path
// order, and each invocation of a script no literal path names, and why the job's own definition
// cannot be read ("" where it can). A called job's key is its caller's key, a slash and its own, and
// the caller's `uses:` names the called workflow. A job that calls a local workflow reads that
// workflow and every file each of its jobs reads.
func jobContent(files revisionFiles, path, key string) ([]string, []string, string) {
	c := &contentWalk{files: files, paths: map[string]bool{}, actions: map[string]bool{}, workflows: map[string]bool{}}
	parts := strings.Split(key, "/")
	for i, part := range parts {
		w, why := c.workflow(path)
		if why != "" {
			return nil, nil, why
		}
		own := strings.TrimSpace(part)
		def := w.Job(own)
		switch {
		case def == nil:
			return nil, nil, fmt.Sprintf("%s has no job %s", path, own)
		case i == len(parts)-1:
			c.job(path, def)
		default:
			called, local := strings.CutPrefix(def.Uses, "./")
			if !local {
				return nil, nil, fmt.Sprintf("job %s of %s calls %q, no workflow of the repository", own, path, def.Uses)
			}
			path = called
		}
	}
	return slices.Sorted(maps.Keys(c.paths)), c.unresolved, ""
}

// contentWalk gathers the files a job reads.
type contentWalk struct {
	files      revisionFiles
	paths      map[string]bool
	actions    map[string]bool
	workflows  map[string]bool
	unresolved []string
}

// workflow reads the workflow at path, which the job reads, or says why it cannot.
func (c *contentWalk) workflow(path string) (*selection.Workflow, string) {
	c.paths[path] = true
	content, held := c.files.file(path)
	if !held {
		return nil, fmt.Sprintf("the input holds no %s, so which files the job reads is not known", path)
	}
	w, err := selection.ParseWorkflow(path, []byte(content))
	if err != nil {
		return nil, fmt.Sprintf("%s does not parse: %v", path, err)
	}
	return w, ""
}

// job takes in what one job of the workflow at path reads: a called workflow and every job of it,
// each local action a step uses and each script a step's `run:` invokes.
func (c *contentWalk) job(path string, def *selection.Job) {
	if called, local := strings.CutPrefix(def.Uses, "./"); local {
		if c.workflows[called] {
			return
		}
		c.workflows[called] = true
		w, why := c.workflow(called)
		if why != "" {
			c.unresolved = append(c.unresolved, why)
			return
		}
		for _, job := range w.Jobs {
			c.job(called, job)
		}
		return
	}
	for i, step := range def.Steps {
		c.steps(fmt.Sprintf("%s#%s step %d", path, def.Key, i+1), step.Run, step.Uses, "")
	}
}

// steps takes in one step: the scripts its `run:` invokes, a `$GITHUB_ACTION_PATH` path read
// under actionPath, and the local action it uses.
func (c *contentWalk) steps(name, run, uses, actionPath string) {
	if run != "" {
		scripts, unresolved, err := InvokedScripts(run, name, actionPath)
		if err != nil {
			c.unresolved = append(c.unresolved, fmt.Sprintf("%s: its run text does not parse: %v", name, err))
		}
		c.unresolved = append(c.unresolved, unresolved...)
		for _, script := range scripts {
			c.paths[script] = true
		}
	}
	if dir, local := strings.CutPrefix(uses, "./"); local {
		c.action(name, path.Clean(dir))
	}
}

// action takes in each file of the local action in dir, and what a composite action's own steps
// read.
func (c *contentWalk) action(name, dir string) {
	if c.actions[dir] {
		return
	}
	c.actions[dir] = true
	files, held := c.files.dir(dir)
	if !held {
		c.unresolved = append(c.unresolved, fmt.Sprintf("%s: the files of the local action %s are not known", name, dir))
		return
	}
	for _, file := range files {
		c.paths[file] = true
	}
	for _, file := range []string{dir + "/action.yml", dir + "/action.yaml"} {
		content, held := c.files.file(file)
		if !held {
			continue
		}
		var action struct {
			Runs struct {
				Steps []struct {
					Run  string `yaml:"run"`
					Uses string `yaml:"uses"`
				} `yaml:"steps"`
			} `yaml:"runs"`
		}
		if err := yaml.Unmarshal([]byte(content), &action); err != nil {
			c.unresolved = append(c.unresolved, fmt.Sprintf("%s does not parse: %v", file, err))
			return
		}
		for i, step := range action.Runs.Steps {
			c.steps(fmt.Sprintf("%s step %d", file, i+1), step.Run, step.Uses, dir)
		}
		return
	}
}

// inputFiles reads one revision's files from a capacity input's source files.
type inputFiles struct {
	r        *raw.CapacityRepository
	revision string
}

func (f inputFiles) file(path string) (string, bool) { return sourceContent(f.r, f.revision, path) }

func (f inputFiles) dir(dir string) ([]string, bool) {
	var files []string
	for _, s := range f.r.Sources {
		if name, inside := strings.CutPrefix(s.Path, dir+"/"); s.Revision == f.revision && inside && !strings.Contains(name, "/") && s.Content != nil {
			files = append(files, s.Path)
		}
	}
	slices.Sort(files)
	return slices.Compact(files), len(files) > 0
}

// JobFiles is every file the job key of the workflow at path reads at revision of repository, as
// the capacity input's source files give them (jobContent: the workflow and each local workflow it
// is called through, each file of each local action its steps use and each script a `run:` step
// invokes), each invocation no literal path names, and why the job's own definition cannot be read
// there ("" where it can): the files task cr-compare's candidate mode holds at a recorded revision
// and at the final head.
func (in Inputs) JobFiles(repository, revision, path, key string) ([]string, []string, string) {
	r := in.Repositories[repository]
	if r == nil {
		return nil, nil, "the capacity input holds no record of " + repository
	}
	return jobContent(inputFiles{r: r, revision: revision}, path, key)
}

// BlobOf is the blob the capacity input holds of path at revision of repository (blobAt): a source
// file read there, else the revision's workflow listing; "" where it holds neither.
func (in Inputs) BlobOf(repository, revision, path string) string {
	r := in.Repositories[repository]
	if r == nil {
		return ""
	}
	return blobAt(r, in.Selection[repository], revision, path)
}

// cloneFiles reads one revision's files from a clone, adding each file it reads to the
// repository's sources once (selection.ReadSource).
type cloneFiles struct {
	repository string
	r          *raw.CapacityRepository
	git        selection.Repository
	revision   string
	readAt     time.Time
	held       map[[2]string]int
}

func (f cloneFiles) file(path string) (string, bool) {
	key := [2]string{f.revision, path}
	i, read := f.held[key]
	if !read {
		i = len(f.r.Sources)
		f.r.Sources = append(f.r.Sources, selection.ReadSource(f.git, f.repository, f.revision, path, f.readAt))
		f.held[key] = i
	}
	if content := f.r.Sources[i].Content; content != nil {
		return *content, true
	}
	return "", false
}

func (f cloneFiles) dir(dir string) ([]string, bool) {
	listed, held, err := f.git.ListTree(f.revision, dir+"/")
	if err != nil || !held || len(listed) == 0 {
		return nil, false
	}
	files := slices.Sorted(maps.Keys(listed))
	for _, file := range files {
		f.file(file)
	}
	return files, true
}

// PrepareTraceContent reads into the repository's sources, from its clone, every file each job of
// each traced run reads (jobContent) at that run's execution revision (its head commit), at its
// proven workflow revision (facts, whose provenance names it) and at the final head ("" for none,
// a historical input): what the content of one revision names is read at each, so the candidate
// binding can hold each to the other, and a trace's step keys can be resolved at the workflow
// revision. A file the clone does not hold is recorded as such, never filled in, and an invocation
// no literal path names is the binding's to name.
func PrepareTraceContent(repository string, r *raw.CapacityRepository, git selection.Repository, facts *selection.Facts, finalHead string, readAt time.Time) {
	held := map[[2]string]int{}
	for i, s := range r.Sources {
		if s.Repository == repository {
			held[[2]string{s.Revision, s.Path}] = i
		}
	}
	for _, run := range r.TracedRuns {
		revisions := []string{run.HeadSHA}
		for _, revision := range []string{provenWorkflowRevision(facts, run.ID, run.Attempt), finalHead} {
			if revision != "" && !slices.Contains(revisions, revision) {
				revisions = append(revisions, revision)
			}
		}
		paths := map[string]bool{}
		for _, revision := range revisions {
			files := cloneFiles{repository: repository, r: r, git: git, revision: revision, readAt: readAt, held: held}
			content, read := files.file(run.Path)
			if !read {
				continue
			}
			w, err := selection.ParseWorkflow(run.Path, []byte(content))
			if err != nil {
				continue
			}
			for _, job := range w.Jobs {
				read, _, _ := jobContent(files, run.Path, job.Key)
				for _, p := range read {
					paths[p] = true
				}
			}
		}
		for _, revision := range revisions {
			files := cloneFiles{repository: repository, r: r, git: git, revision: revision, readAt: readAt, held: held}
			for _, p := range slices.Sorted(maps.Keys(paths)) {
				files.file(p)
			}
		}
	}
}
