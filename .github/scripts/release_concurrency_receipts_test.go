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
key='' filter='.' dir=''
case "${1-} ${2-}" in
  'run download')
    [[ $# = 9 && $3 =~ ^[0-9]+$ && $4 = --repo && $5 = "$GITHUB_REPOSITORY" &&
       $6 = -n && $7 = event-fields && $8 = -D && -n $9 ]] || reject "unrecorded command: $request"
    key="fields:$3" dir=$9 ;;
  'workflow run')
    [[ $# = 13 && $3 = release.yaml && $4 = --repo && $5 = "$GITHUB_REPOSITORY" &&
       $6 = --ref && $7 = main && $8 = -f && $9 =~ ^expected_sha=([0-9a-f]{40})$ &&
       ${10} = -f && ${11} =~ ^main_ci_run_id=[0-9]*$ &&
       ${12} = -f && ${13} =~ ^main_ci_attempt=[0-9]*$ ]] || reject "unrecorded dispatch: $request"
    printf 'dispatch:%s:%s:%s\n' "${9#*=}" "${11#*=}" "${13#*=}" >> "$GH_TRACE"
    exit 0 ;;
  *)
    [[ ${1-} = api ]] || reject "unrecorded command: $request"
    shift
    url='' status=''
    while (($#)); do
      case "$1" in
        --paginate) shift ;;
        --method) [[ ${2-} = GET ]] || reject "not read-only: $request"; shift 2 ;;
        --jq) [[ $# -ge 2 ]] || reject "no filter: $request"; filter=$2; shift 2 ;;
        -f|-F)
          [[ ${2-} = *=* ]] || reject "unrecorded field: $request"
          if [[ $2 = status=* ]]; then status=${2#status=}; fi
          shift 2 ;;
        "repos/$GITHUB_REPOSITORY/"*) [[ -z $url ]] || reject "multiple endpoints: $request"; url=$1; shift ;;
        *) reject "unrecorded argument: $request" ;;
      esac
    done
    path=${url#"repos/$GITHUB_REPOSITORY/"}
    path=${path%%\?*}
    if [[ $path = actions/workflows/ci.yaml/runs && $url =~ [\?\&]event=([a-z_]+) ]]; then
      key="ci:${BASH_REMATCH[1]}"
    elif [[ $path = actions/workflows/release.yaml/runs && -n $status ]]; then
      key="releases:$status"
    elif [[ $path =~ ^commits/([0-9a-f]+)/check-runs$ ]]; then
      key="checks:${BASH_REMATCH[1]}"
    elif [[ $path =~ ^actions/runs/([0-9]+)/attempts/([0-9]+)/jobs$ ]]; then
      key="jobs:${BASH_REMATCH[1]}:${BASH_REMATCH[2]}"
    elif [[ $path =~ ^actions/runs/([0-9]+)$ ]]; then
      key="run:${BASH_REMATCH[1]}"
    fi ;;
esac
[[ -n $key ]] || reject "unrecorded endpoint: $request"
body=$(jq -ce --arg key "$key" '.[$key]' "$GH_RECORDS") || reject "missing record $key: $request"
if [[ -n $dir ]]; then
  mkdir -p -- "$dir" && printf '%s\n' "$body" > "$dir/event-fields.json" || reject "cannot write $key: $request"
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
		"PATH": bin + ":/usr/bin:/bin", "HOME": home, "LANG": "C", "GIT_CONFIG_NOSYSTEM": "1", "GIT_ALLOW_PROTOCOL": "file",
		"GITHUB_WORKSPACE": dir, "GITHUB_REPOSITORY": repository, "GITHUB_REPOSITORY_OWNER": "cybermonklabs",
		"GITHUB_OUTPUT": filepath.Join(dir, "output"), "TMPDIR": dir, "GH_RECORDS": api, "GH_TRACE": trace,
		"GITHUB_STEP_SUMMARY":   filepath.Join(dir, "summary"),
		"RELEASE_TREE_CHECK_GH": gh,
	}}
	r.git(t, "init", "-q", "-b", "main")
	r.git(t, "config", "user.name", "Release replay")
	r.git(t, "config", "user.email", "replay@example.invalid")
	r.seed = r.commit(t, "seed")
	r.git(t, "tag", "legion-envoy-v1.0.0", r.seed)
	r.older = r.commit(t, "older")
	r.newest = r.commit(t, "newest")
	r.git(t, "clone", "--bare", "-q", dir, r.origin())
	r.git(t, "remote", "add", "origin", r.origin())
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
	out, _ := r.command(t, true, nil, "/usr/bin/git", args...)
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
	bound["GITHUB_SHA"] = commit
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
	untestedTip, failedBypass, foreignBypass bool
	nativeSuite                              string
	finished, marker, bypassInputs           object
	mainCIFields, mainCIRun                  object
}

func checkRow(suite int64, conclusion string) object {
	return object{"name": "ci-ok", "conclusion": conclusion, "check_suite": object{"id": suite}}
}

func (r gitReceipts) records(t *testing.T, commit string, evidence gateEvidence) object {
	t.Helper()
	rows := map[string][]object{"merge_group": {}, "push": {}, "workflow_dispatch": {}}
	checks := map[string][]object{}
	staged, landed := stage, r.newest
	if evidence.untestedTip {
		staged, landed = abortedStage, r.divergent
	}
	addTree := func(source recordedRun, treeCommit string, suite int64, verdict string) object {
		row := source.payload()
		row["head_commit"] = object{"tree_id": r.git(t, "rev-parse", treeCommit+"^{tree}")}
		row["check_suite_id"], row["run_attempt"] = suite, 1
		rows[source.event] = append(rows[source.event], row)
		checks[source.sha] = append(checks[source.sha], checkRow(suite, verdict))
		return row
	}
	bypassVerdict := "success"
	if evidence.failedBypass {
		bypassVerdict = "failure"
	}
	bypass := addTree(bypassCI.at(r.older), r.older, 1001, bypassVerdict)
	addTree(staged, landed, 1002, "success")
	inputs := evidence.bypassInputs
	if inputs == nil {
		inputs = object{"migration-base": r.seed}
	}
	fields := object{"event_name": "workflow_dispatch", "sha": r.older, "ref": "refs/heads/main", "inputs": inputs}
	maps.Copy(fields, evidence.mainCIFields)
	records := object{fmt.Sprintf("fields:%d", bypassCI.id): fields}
	if evidence.nativeSuite != "" {
		row := nativeCI.at(r.newest).payload()
		row["check_suite_id"] = nativeCISuite
		rows["merge_group"] = append(rows["merge_group"], row)
		checks[r.newest] = []object{checkRow(nativeCISuite, evidence.nativeSuite), checkRow(nativeCISuite+1, "success")}
	}
	if evidence.foreignBypass {
		other := maps.Clone(bypass)
		other["id"], other["check_suite_id"] = 9001, 1003
		rows["workflow_dispatch"] = append(rows["workflow_dispatch"], other)
		checks[r.older] = append(checks[r.older], checkRow(1003, "success"))
		records["fields:9001"] = object{"inputs": object{}}
	}
	for _, sha := range []string{commit, r.newest} {
		if _, ok := checks[sha]; !ok {
			checks[sha] = []object{}
		}
	}
	for event, runs := range rows {
		records["ci:"+event] = object{"workflow_runs": runs}
	}
	for sha, runs := range checks {
		records["checks:"+sha] = object{"check_runs": runs}
	}
	for _, source := range []recordedRun{bypassCI, bypassCancelled} {
		run := source.at(r.older).payload()
		run["status"], run["run_attempt"] = "completed", 1
		run["repository"], run["actor"] = object{"full_name": repository}, object{"login": "github-actions[bot]"}
		run["check_suite_id"] = 1001
		if source.id == bypassCancelled.id {
			run["check_suite_id"] = 1004
		} else {
			maps.Copy(run, evidence.mainCIRun)
		}
		records[fmt.Sprintf("run:%d", source.id)] = run
	}
	finished := []object{}
	if evidence.finished != nil {
		finished = append(finished, evidence.finished)
		jobs := []object{}
		if evidence.marker != nil {
			jobs = append(jobs, evidence.marker)
		}
		records[fmt.Sprintf("jobs:%v:%v", evidence.finished["id"], evidence.finished["run_attempt"])] = object{"jobs": jobs}
	}
	records["releases:success"] = object{"workflow_runs": finished}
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

func (r gitReceipts) preflight(t *testing.T, commit string, root object, evidence gateEvidence) *decision {
	t.Helper()
	if root == nil {
		_, root = r.w.productionSlot(t, finalDispatch.at(commit), nil, nil)
	}
	data, err := json.Marshal(r.records(t, commit, evidence))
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
	github := root["github"].(object)
	bound := map[string]string{"GITHUB_REF": expressionText(github["ref"]), "GITHUB_ACTOR": expressionText(github["actor"]),
		"GITHUB_EVENT_NAME": expressionText(github["event_name"]), "GITHUB_RUN_ID": expressionText(github["run_id"])}
	doc := r.w.docs[treeGateFile]
	job := jobNamed(t, doc, "check")
	file := packagesFile
	if github["event_name"] != "workflow_dispatch" {
		file = arrivalFile
	}
	_, caller := oneCall(t, r.w.docs[file], treeGateFile)
	inputs := workflowInputs(t, doc.On["workflow_call"].Inputs, caller.With, root)
	steps := object{}
	ctx := with(with(root, "inputs", inputs), "steps", steps)
	if !jobEnabled(t, caller, root) || !jobEnabled(t, job, ctx) {
		return &decision{status: "skipped"}
	}
	observed := map[string]object{}
	for _, step := range job.Steps {
		if step.Run == "" && !strings.HasPrefix(step.Uses, "actions/checkout@") {
			t.Fatalf("unmodelled gate action %q", step.Uses)
		}
		status, out := 0, object{}
		if condition(t, step.If, evaluator{context: ctx}) && step.Run != "" {
			status, out = r.shellStep(t, step, commit, false, bound, ctx)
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

// Replay the real relay command. The GitHub substitute records the requested inputs; the
// caller supplies the SHA GitHub would resolve main to when creating the dispatch.
func (r gitReceipts) admitted(t *testing.T, ctx object, d *decision, id int64, receiving string) (slot, object) {
	t.Helper()
	doc := r.w.docs[arrivalFile]
	if !receives(t, doc, ctx) {
		return slot{}, nil
	}
	want(t, "arrival workflow does not take the production slot", readSlot(t, doc.Concurrency, ctx), slot{})
	job := jobNamed(t, doc, "relay")
	pinCtx := with(ctx, "needs", object{"tree_tested": d.context()})
	want(t, "relay job does not take the production slot", readSlot(t, job.Concurrency, pinCtx), slot{})
	if !jobEnabled(t, job, pinCtx) {
		return slot{}, nil
	}
	step := oneStep(t, job, "release dispatch", func(step workflowStep) bool { return step.Run != "" })
	source := expressionText(ctx["github"].(object)["sha"])
	r.shellStep(t, step, source, true, nil, pinCtx)
	trace := r.trace(t)
	if len(trace) == 0 {
		t.Fatal("relay ran without a dispatch receipt")
	}
	dispatch := strings.Split(trace[len(trace)-1], ":")
	if len(dispatch) != 4 || dispatch[0] != "dispatch" {
		t.Fatalf("no dispatch receipt in %v", trace)
	}
	return r.w.productionSlot(t, finalDispatch.at(receiving).as(id, "workflow_dispatch"), nil,
		object{"expected_sha": dispatch[1], "main_ci_run_id": dispatch[2], "main_ci_attempt": dispatch[3]})
}
