package release_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const ghRecords = `#!/bin/bash
reject() {
  printf '! %s\n' "$*" >> "$GH_TRACE"
  exit 97
}
request="$*"
[[ ${1-} = api ]] || reject "unrecorded command: $request"
shift
url='' filter='.' method='' paginate=false branch='' status='' head='' per_page=''
owner='' name='' query=''
while (($#)); do
  case "$1" in
    --paginate) paginate=true; shift ;;
    --method) [[ ${2-} = GET ]] || reject "not read-only: $request"; method=$2; shift 2 ;;
    --jq) [[ $# -ge 2 ]] || reject "no filter: $request"; filter=$2; shift 2 ;;
    -f|-F)
      case "${2-}" in
        branch=*) branch=${2#branch=} ;;
        status=*) status=${2#status=} ;;
        head_sha=*) head=${2#head_sha=} ;;
        per_page=*) per_page=${2#per_page=} ;;
        owner=*) owner=${2#owner=} ;;
        name=*) name=${2#name=} ;;
        query=*) query=${2#query=} ;;
        *) reject "unrecorded field: $request" ;;
      esac
      shift 2 ;;
    "repos/$GITHUB_REPOSITORY/"*) [[ -z $url ]] || reject "multiple endpoints: $request"; url=$1; shift ;;
    graphql) [[ -z $url ]] || reject "multiple endpoints: $request"; url=$1; shift ;;
    *) reject "unrecorded argument: $request" ;;
  esac
done
path=${url#"repos/$GITHUB_REPOSITORY/"}
query=${query//[[:space:]]/}
key='' stream=false
if [[ $path =~ ^commits/([0-9a-f]{40})/statuses\?per_page=100$ && $paginate = true ]]; then
  key="statuses:${BASH_REMATCH[1]}"
  stream=true
elif [[ $url = graphql && $paginate = true && "$owner/$name" = "$GITHUB_REPOSITORY" &&
        $query = *'refPrefix:"refs/heads/automation/merge-bot/"'* && $query = *'after:$endCursor'* &&
        $query = *'oidtree{oid}'* && $query = *'pageInfo{hasNextPageendCursor}'* ]]; then
  key='train:refs'
  stream=true
elif [[ $path = "actions/workflows/ci.yaml/runs?event=push&branch=main&head_sha=$GITHUB_SHA&per_page=100" &&
        $paginate = true && -z $method && $filter = . ]]; then
  key='ci:runs'
elif [[ $path = actions/workflows/release.yaml/runs && $method = GET && $status = success &&
        $branch = main && $head = "$GITHUB_SHA" && $per_page = 100 ]]; then
  key='releases:success'
elif [[ $path =~ ^actions/runs/([0-9]+)/attempts/([0-9]+)/jobs\?per_page=100$ && $paginate = true ]]; then
  key="jobs:${BASH_REMATCH[1]}:${BASH_REMATCH[2]}"
fi
[[ -n $key ]] || reject "unrecorded endpoint: $request"
body=$(jq -ce --arg key "$key" '.[$key]' "$GH_RECORDS") || reject "missing record $key: $request"
if $stream; then
  jq -c '.[]' <<<"$body" || reject "invalid response stream for $key: $request"
else
  jq -r "$filter" <<<"$body" || reject "invalid filter for $key: $request"
fi
printf '%s\n' "$key" >> "$GH_TRACE"
`

const dockerReads = `#!/bin/bash
case "$*" in
  'buildx imagetools inspect --format {{.Manifest.Digest}} ghcr.io/cybermonklabs/legion/envoy:latest')
    printf '%s\n' "$READ_DIGEST" ;;
  'buildx imagetools inspect --raw ghcr.io/cybermonklabs/legion/envoy:latest')
    printf '%s\n' "$READ_MANIFEST" ;;
  *) echo 'unexpected registry operation in offline replay' >&2; exit 97 ;;
esac
`

type gitReceipts struct {
	w                              workflows
	path                           string
	env                            map[string]string
	seed, older, newest, divergent string
	train, earlierTrain, outside    string
	trainRefs                      []object
}

func newGitReceipts(t *testing.T, w workflows) gitReceipts {
	t.Helper()
	root := os.Getenv("RELEASE_REPLAY_TMP")
	if root == "" {
		root = os.Getenv("TEST_TMPDIR")
	}
	dir, err := os.MkdirTemp(root, "release-receipts-")
	must(t, err)
	dir, err = filepath.Abs(dir)
	must(t, err)
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	})
	bin := filepath.Join(dir, "bin")
	home := filepath.Join(dir, "home")
	must(t, os.Mkdir(bin, 0o700))
	must(t, os.Mkdir(home, 0o700))
	gh := filepath.Join(bin, "gh")
	trace := filepath.Join(dir, "gh.trace")
	api := filepath.Join(dir, "github.json")
	must(t, os.WriteFile(gh, []byte(ghRecords), 0o700))
	must(t, os.WriteFile(filepath.Join(bin, "docker"), []byte(dockerReads), 0o700))
	must(t, os.WriteFile(api, []byte("{}"), 0o600))
	must(t, os.WriteFile(trace, nil, 0o600))
	must(t, os.Mkdir(filepath.Join(dir, ".github"), 0o700))
	must(t, os.Symlink(filepath.Join(w.root, ".github", "scripts"), filepath.Join(dir, ".github", "scripts")))
	r := gitReceipts{w: w, path: dir, env: map[string]string{
		"PATH": bin + string(os.PathListSeparator) + os.Getenv("PATH"), "HOME": home, "LANG": "C",
		"GIT_CONFIG_NOSYSTEM": "1", "GIT_ALLOW_PROTOCOL": "file",
		"GITHUB_WORKSPACE": dir, "GITHUB_REPOSITORY": repository, "GITHUB_REPOSITORY_OWNER": "cybermonklabs",
		"GITHUB_OUTPUT": filepath.Join(dir, "output"), "TMPDIR": dir, "GH_RECORDS": api, "GH_TRACE": trace,
		"RELEASE_TREE_CHECK_GH": gh,
	}}
	r.git(t, "init", "-q", "-b", "main")
	r.git(t, "config", "user.name", "Release replay")
	r.git(t, "config", "user.email", "replay@example.invalid")
	r.seed = r.commit(t, "seed")
	r.git(t, "tag", "legion-envoy-v1.0.0", r.seed)
	r.older = r.commit(t, "older")
	r.newest = r.commit(t, "newest")
	r.train = r.git(t, "commit-tree", r.newest+"^{tree}", "-p", r.older, "-m", "merge train")
	r.earlierTrain = r.git(t, "commit-tree", r.older+"^{tree}", "-p", r.seed, "-m", "earlier train")
	r.outside = r.git(t, "commit-tree", r.newest+"^{tree}", "-p", r.older, "-m", "topic branch")
	r.git(t, "clone", "--bare", "-q", dir, r.origin())
	r.git(t, "remote", "add", "origin", r.origin())
	const trainPrefix = "refs/heads/automation/merge-bot/"
	r.git(t, "push", "-q", "origin",
		r.earlierTrain+":"+trainPrefix+"replay/earlier",
		r.train+":"+trainPrefix+"replay/latest",
		r.outside+":refs/heads/legion/replay")
	heads := strings.Fields(r.git(t, "--git-dir", r.origin(), "for-each-ref", "--format=%(objectname)", strings.TrimSuffix(trainPrefix, "/")))
	wantSlice(t, "pushed train commits", heads, []string{r.earlierTrain, r.train})
	// Return one ref per page so reading only the first page misses the latest tree.
	for i, sha := range heads {
		tree := r.git(t, "--git-dir", r.origin(), "rev-parse", sha+"^{tree}")
		var cursor any
		if i+1 < len(heads) {
			cursor = fmt.Sprintf("cursor-%d", i+1)
		}
		r.trainRefs = append(r.trainRefs, object{"data": object{"repository": object{"refs": object{
			"nodes":    []object{{"target": object{"oid": sha, "tree": object{"oid": tree}}}},
			"pageInfo": object{"hasNextPage": cursor != nil, "endCursor": cursor},
		}}}})
	}
	r.git(t, "checkout", "-q", "--detach", r.seed)
	r.divergent = r.commit(t, "divergent")
	return r
}

func (r gitReceipts) origin() string { return filepath.Join(r.path, "origin.git") }

func (r gitReceipts) command(t *testing.T, requireSuccess bool, env map[string]string, name string, args ...string) (string, int) {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir = r.path
	vars := maps.Clone(r.env)
	maps.Copy(vars, env)
	for key, value := range vars {
		cmd.Env = append(cmd.Env, key+"="+value)
	}
	out, err := cmd.CombinedOutput()
	if err == nil {
		return string(out), 0
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) || requireSuccess {
		t.Fatalf("%s %v: %v\n%s", name, args, err, out)
	}
	return string(out), exit.ExitCode()
}

func (r gitReceipts) git(t *testing.T, args ...string) string {
	t.Helper()
	out, _ := r.command(t, true, nil, "git", args...)
	return strings.TrimSpace(out)
}

func (r gitReceipts) commit(t *testing.T, label string) string {
	t.Helper()
	must(t, os.WriteFile(filepath.Join(r.path, "library.txt"), []byte(label+"\n"), 0o600))
	r.git(t, "add", "library.txt")
	r.git(t, "commit", "-qm", "fix: "+label)
	return r.git(t, "rev-parse", "HEAD")
}

func (r gitReceipts) listenerStep(t *testing.T, job, id, name string) workflowStep {
	t.Helper()
	return oneStep(t, jobNamed(t, r.w.docs[listenerFile], job), id+name, func(step workflowStep) bool {
		if id != "" {
			return step.ID == id
		}
		return step.Name == name
	})
}

func (r gitReceipts) shellStep(t *testing.T, step workflowStep, commit string, requireSuccess bool, env map[string]string, ctx object) (int, object) {
	t.Helper()
	if step.Run == "" {
		t.Fatalf("step %q has no shell command", step.Name)
	}
	r.git(t, "checkout", "-q", "--detach", commit)
	output := r.env["GITHUB_OUTPUT"]
	must(t, os.WriteFile(output, nil, 0o600))
	bound := make(map[string]string, len(env)+len(step.Env)+1)
	maps.Copy(bound, env)
	if _, ok := bound["GITHUB_SHA"]; !ok {
		bound["GITHUB_SHA"] = commit
	}
	e := evaluator{context: ctx}
	for key, value := range step.Env {
		bound[key] = expressionText(interpolate(t, value, e))
	}
	run := expressionText(interpolate(t, step.Run, e))
	log, status := r.command(t, requireSuccess, bound, "/bin/bash", "--noprofile", "--norc", "-e", "-o", "pipefail", "-c", run)
	if status != 0 {
		t.Logf("%s returned %d: %s", step.Name, status, strings.TrimSpace(log))
	}
	data, err := os.ReadFile(output)
	must(t, err)
	out := object{}
	for _, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		if line == "" {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok || key == "" {
			t.Fatalf("unmodelled GITHUB_OUTPUT line %q", line)
		}
		out[key] = value
	}
	return status, out
}

func (r gitReceipts) version(t *testing.T, commit string) string {
	t.Helper()
	step := r.listenerStep(t, "release_build", "version", "")
	_, out := r.shellStep(t, step, commit, true, map[string]string{"LEGION_ENVOY_VERSION_ARGS": "-- library.txt"}, nil)
	return expressionText(out["version"])
}

func (r gitReceipts) tag(t *testing.T, commit, version string, requireSuccess bool) int {
	t.Helper()
	r.git(t, "checkout", "-q", "--detach", commit)
	_, status := r.command(t, requireSuccess, map[string]string{"GITHUB_SHA": commit}, "/bin/bash",
		filepath.Join(r.w.root, ".github", "scripts", "release-push.sh"), "tag", version, "legion-envoy-v"+version)
	return status
}

var ownDigest = "sha256:" + strings.Repeat("1", 64)

type promotion struct{ sha, digest string }

func (r gitReceipts) latest(t *testing.T, commit, current string) promotion {
	t.Helper()
	determine := r.listenerStep(t, "release_publish", "latest", "")
	promote := r.listenerStep(t, "release_publish", "", "Advance latest image")
	manifest, err := json.Marshal(object{"annotations": object{"org.opencontainers.image.revision": current}})
	must(t, err)
	ctx := object{"github": object{"token": ""}, "needs": object{
		"targets":     success(object{"envoy_image": "ghcr.io/cybermonklabs/legion/envoy"}).context(),
		"image_index": success(object{"digest": ownDigest}).context(),
	}}
	_, out := r.shellStep(t, determine, commit, true, map[string]string{"RELEASE_SHA": commit,
		"READ_DIGEST": "sha256:" + strings.Repeat("2", 64), "READ_MANIFEST": string(manifest)}, ctx)
	e := evaluator{context: object{"steps": object{"latest": object{"outputs": out}}}}
	if !condition(t, promote.If, e) {
		return promotion{}
	}
	return promotion{expressionText(interpolate(t, promote.Env["SHA"], e)), expressionText(interpolate(t, promote.Env["DIGEST"], e))}
}

type gateEvidence struct {
	statuses         map[string][][]object // Each inner slice is one REST page, newest statuses first.
	finished, marker object
	ciRun, ciJob     object
}

func jobsKey(id, attempt any) string { return fmt.Sprintf("jobs:%v:%v", id, attempt) }

func statusKey(sha string) string { return "statuses:" + sha }

const (
	trainRefsKey = "train:refs"
	ciRunsKey    = "ci:runs"
)

func passingFullSuiteStatus() object {
	return object{"state": "success", "context": fullSuiteContext, "creator": object{"id": fullSuiteStatusActorID},
		"target_url": "https://checks.example.invalid/runs/full-suite"}
}

func (r gitReceipts) records(evidence gateEvidence) object {
	statuses := evidence.statuses
	if statuses == nil {
		statuses = map[string][][]object{r.older: {{passingFullSuiteStatus()}}, r.train: {{passingFullSuiteStatus()}}}
	}
	records := object{}
	for _, sha := range []string{r.seed, r.older, r.newest, r.divergent, r.train, r.earlierTrain, r.outside} {
		records[statusKey(sha)] = [][]object{{}}
	}
	for sha, pages := range statuses {
		records[statusKey(sha)] = pages
	}
	ciRuns := []object{}
	if evidence.ciRun != nil {
		ciRuns = append(ciRuns, evidence.ciRun)
		jobs := []object{}
		if evidence.ciJob != nil {
			jobs = append(jobs, evidence.ciJob)
		}
		records[jobsKey(evidence.ciRun["id"], evidence.ciRun["run_attempt"])] = object{"total_count": len(jobs), "jobs": jobs}
	}
	records[ciRunsKey] = object{"total_count": len(ciRuns), "workflow_runs": ciRuns}
	records[trainRefsKey] = r.trainRefs
	finished := []object{}
	if evidence.finished != nil {
		finished = append(finished, evidence.finished)
		jobs := []object{}
		if evidence.marker != nil {
			jobs = append(jobs, evidence.marker)
		}
		records[jobsKey(evidence.finished["id"], evidence.finished["run_attempt"])] = object{"total_count": len(jobs), "jobs": jobs}
	}
	records["releases:success"] = object{"total_count": len(finished), "workflow_runs": finished}
	return records
}

func (r gitReceipts) trace(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(r.env["GH_TRACE"])
	must(t, err)
	if len(data) == 0 {
		return nil
	}
	return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
}

func (r gitReceipts) preflight(t *testing.T, root object, evidence gateEvidence) *decision {
	t.Helper()
	github := root["github"].(object)
	commit := expressionText(github["sha"])
	data, err := json.Marshal(r.records(evidence))
	must(t, err)
	must(t, os.WriteFile(r.env["GH_RECORDS"], data, 0o600))
	must(t, os.WriteFile(r.env["GH_TRACE"], nil, 0o600))
	defer func() {
		reads := r.trace(t)
		for _, read := range reads {
			if strings.HasPrefix(read, "!") {
				t.Fatalf("unexpected GitHub fixture reads for %s: %v", commit, reads)
			}
		}
	}()
	bound := map[string]string{"GITHUB_REF": expressionText(github["ref"]), "GITHUB_SHA": commit,
		"GITHUB_EVENT_NAME": expressionText(github["event_name"]), "GITHUB_RUN_ID": expressionText(github["run_id"])}
	doc := r.w.docs[treeGateFile]
	job := jobNamed(t, doc, "check")
	_, caller := oneCall(t, r.w.docs[packagesFile], treeGateFile)
	inputs := workflowInputs(t, doc.On["workflow_call"].Inputs, caller.With, root)
	steps := object{}
	ctx := with(with(root, "inputs", inputs), "steps", steps)
	if !jobEnabled(t, caller, root) || !jobEnabled(t, job, ctx) {
		return &decision{status: "skipped"}
	}
	observed := map[string]object{}
	checkout := commit
	for _, step := range job.Steps {
		if step.Run == "" && !strings.HasPrefix(step.Uses, "actions/checkout@") {
			t.Fatalf("unmodelled gate action %q", step.Uses)
		}
		status, out := 0, object{}
		e := evaluator{context: ctx}
		if condition(t, step.If, e) {
			if step.Run != "" {
				status, out = r.shellStep(t, step, checkout, false, bound, ctx)
			} else if ref := expressionText(interpolate(t, step.With["ref"], e)); ref != "" {
				checkout = ref
				want(t, "tree check checkout uses the receiving SHA", checkout, commit)
			}
		}
		if step.ID != "" {
			steps[step.ID] = object{"outputs": out}
			observed[step.ID] = out
		}
		if status != 0 {
			return &decision{status: "failure", steps: observed}
		}
	}
	jobOutputs := object{}
	for key, value := range job.Outputs {
		jobOutputs[key] = interpolate(t, value, evaluator{context: ctx})
	}
	outputs := object{}
	e := evaluator{context: object{"jobs": object{"check": object{"outputs": jobOutputs}}}}
	for key, value := range doc.On["workflow_call"].Outputs {
		outputs[key] = interpolate(t, value.Value, e)
	}
	return &decision{status: "success", outputs: outputs, steps: observed}
}
