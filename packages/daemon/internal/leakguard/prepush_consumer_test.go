package leakguard_test

import (
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
)

// The push step with the head's own consumer (c-6618-automatic of INFRA-6606's verification):
// TestPushStepRunsTheHeadsConsumer pushes, through the kit's copies of the pod's git and jj
// wrappers, its pre-push hook and the head's push step (harnessKit), commits whose tree holds the
// head's real bazel/prepush.sh, and the selection it runs (bazel/bazel-select.sh, bazel_patterns.py,
// event-outputs.jq and the ci-ok and router scripts they read), byte for byte, where
// prepush_step_test.go's commits hold its stand-in. Beside them each commit holds a fixture of the
// selection's inputs: a router whose always-run lint job runs one unit, //checks/..., through a
// bazel-test step; the pins; and stand-ins of what needs a network or a real graph: a bootstrap
// that installs the stand-in Bazel (prepushConsumerBazel) as H's pinned Bazel, and a bazel-diff
// that reaches //checks:quality, so the answer lists it for lint's unit. The stand-in Bazel
// answers the selection's query, builds the native verdict reader by linking the head's real one
// (prepushReader), and runs `test` by writing native BEP, a failed check where the tree holds
// FAIL, and recording its run as check.sh does, so the rig's checks of a run's worktree hold
// (checkWorktrees). A tree that holds PREPFAIL fails the bootstrap: a dependency preparation that
// failed. Q's main holds the fixture and then a tip that moved on from it, so each pushed commit's
// merge base with Q's default branch is the fixture's commit, not the tip.
//
// The cases are those of c-6618-automatic whose outcome comes from the consumer, each through both
// clients: (a) a commit that holds FAIL, (b) a clean commit from a checkout with an uncommitted FAIL,
// (c) and (d) two refs, the FAIL first and second, (e) two refs at one commit, (f) and (g) a
// deletion alone and beside a clean ref, (i) a commit cut before the Bazel workspace and its
// bazel/prepush.sh, (j) a repository with no remote-tracking ref of Q's default branch, (k) a commit
// that holds PREPFAIL and FAIL, and (n) the caller's Git context exported. The rest decide the push
// before any commit's bazel/prepush.sh is read, so prepush_step_test.go's tests of the same pushes
// with the stand-in are those cases: (h), refused by the leak check
// (TestPushStepRunsNothingWhenTheLeakCheckRefuses), (l) and (m), cleared as local
// (TestPushStepRunsNothingForALocalPush), each skip attempt
// (TestPushStepCannotBeSkippedThroughTheWrappers) and the pushes outside the wrappers
// (TestPushesOutsideTheWrappersReachNoStep). The real pinned Bazel and real check targets need
// Bazel's download and a graph: c-6618-automatic-pod and c-pushed-commit run them.

// prepushRoot is the root of the repository the test runs in, from the package's directory: the
// test's working directory under go test, and under Bazel its runfiles, which hold the files of the
// root that the part's data names.
const prepushRoot = "../../../.."

// prepushConsumerFiles is each file of the head that a consumer case's commit holds byte for byte:
// the consumer and the selection it runs.
var prepushConsumerFiles = []string{
	"bazel/prepush.sh",
	"bazel/bazel-select.sh",
	"bazel/bazel_patterns.py",
	"bazel/event-outputs.jq",
	".github/scripts/ci-ok-classes.jq",
	".github/scripts/ci_ok_classes.py",
	".github/scripts/ci_router_outputs.py",
	".github/scripts/fetch-depth-if-shallow.sh",
}

// prepushConsumerFixture is the rest of a consumer case's commit: the router, the pins and the
// stand-ins of the selection's tools.
var prepushConsumerFixture = map[string]string{
	"MODULE.bazel":           "module(name = \"fixture\")\n",
	".bazelversion":          "prepush-consumer-stand-in\n",
	".github/ci-tools.yaml":  "# The consumer cases' commits install their own stand-in Bazel: no tool row.\n",
	".github/ci-images.yaml": "# The consumer cases' commits use no image.\n",
	"standin/bazel":          prepushConsumerBazel,
	".github/actions/setup-bazel/bootstrap.sh": "# The stand-in of setup-bazel's bootstrap: H's Bazel is standin/bazel.\n" +
		"setup_bazel_install() {\n" +
		"  [ \"$#\" -eq 5 ] || return 2\n" +
		"  if [ -e \"$1/PREPFAIL\" ]; then\n" +
		"    echo 'setup-bazel: the fixture refuses the dependency preparation (PREPFAIL)' >&2\n" +
		"    return 7\n" +
		"  fi\n" +
		"  mkdir -p \"$2\" \"$3\" && cp \"$1/standin/bazel\" \"$2/bazel\" && chmod +x \"$2/bazel\" || return 1\n" +
		"  if [ \"$4\" = true ]; then\n" +
		"    printf '#!/bin/sh\\nexit 0\\n' >\"$2/bazel-diff\" && chmod +x \"$2/bazel-diff\" || return 1\n" +
		"  fi\n" +
		"  export PATH=\"$2:$PATH\" BAZELISK_HOME=\"$3\" BAZELISK_VERIFY_SHA256=stand-in\n" +
		"}\n",
	"bazel/affected.sh": "#!/usr/bin/env bash\n" +
		"# The stand-in bazel-diff: the change reaches //checks:quality, so the answer lists it for lint's\n" +
		"# unit; an answer that lists nothing leaves bazel-reached empty, which CI uploads as no artifact.\n" +
		"set -euo pipefail\n" +
		"mkdir -p \"$BAZEL_AFFECTED_DIR\"\n" +
		"echo //checks:quality | tee \"$BAZEL_AFFECTED_DIR/bazel-diff.txt\"\n",
	".github/workflows/ci.yaml": `name: CI
on: [pull_request, merge_group]
jobs:
  changes:
    runs-on: ubuntu-24.04
    outputs:
      bazel_units: ${{ steps.select.outputs.bazel_units }}
      selector_failed: ${{ steps.select.outputs.selector_failed }}
      pull_request: ${{ steps.event.outputs.pull_request }}
    steps:
      - id: event
        run: bazel/bazel-select.sh event-fields
      - id: plan
        run: bazel/bazel-select.sh plan
      - id: setup
        uses: ./.github/actions/setup-bazel
      - id: affected
        run: bazel/affected.sh "$BASE" "$HEAD"
      - id: select
        run: bazel/bazel-select.sh answer
  lint:
    needs: changes
    if: ${{ !cancelled() && !github.event.pull_request.draft }}
    uses: ./.github/workflows/ci-job-lint.yaml
    with:
      ci-ok-changes: ${{ toJSON(needs.changes) }}
`,
	".github/workflows/ci-job-lint.yaml": `on:
  workflow_call:
    inputs:
      ci-ok-changes:
        type: string
jobs:
  lint:
    runs-on: ubuntu-24.04
    env:
      BAZEL_UNIT: lint/checks
      BAZEL_TARGETS: //checks/...
    steps:
      - uses: ./.github/actions/setup-bazel
        with:
          job: lint
      - uses: ./.github/actions/bazel-test
        with:
          job: lint
          unit: checks
          workflow: ${{ job.workflow_file_path }}
          changes: ${{ inputs.ci-ok-changes }}
          flags: --config=quality
`,
}

// prepushConsumerBazel is the stand-in Bazel of the consumer cases, which their bootstrap installs
// as H's Bazel. Its graph is one check, //checks:quality, which carries the tag quality. It answers
// the selection's queries of it and the consumer's query of its tags (streamed_jsonproto),
// prints <output base>/bazel-bin for `info bazel-bin`, builds //tools/bazelci/cmd/bazel-cache
// as a program there that runs the reader PREPUSH_STANDIN_READER names, and runs `test` by writing
// native BEP for each requested target, FAILED where the worktree holds FAIL, with exit 3 then as
// Bazel's own. Each test run first records itself as check.sh does (PREPUSH_STANDIN_LOG), with its
// argv and requested targets beside.
const prepushConsumerBazel = `#!/usr/bin/env python3
import json
import os
from pathlib import Path
import shlex
import subprocess
import sys
import tempfile
import uuid

args = sys.argv[1:]
index = next((i for i, word in enumerate(args) if word in ("query", "build", "info", "test")), None)
if index is None:
    sys.exit(f"stand-in bazel: no command it answers in {args}")
startup, command, flags = args[:index], args[index], args[index + 1:]


def flag(words, name):
    return next((word.split("=", 1)[1] for word in words if word.startswith(name + "=")), None)


bin_dir = Path(flag(startup, "--output_base")) / "bazel-bin"
if command == "query":
    text = Path(flag(flags, "--query_file")).read_text().strip()
    if flag(flags, "--output") == "streamed_jsonproto":
        if text != '"//checks:quality"':
            sys.exit(f"stand-in bazel: no tags of the query {text}")
        print(json.dumps({"type": "RULE", "rule": {"name": "//checks:quality", "ruleClass": "sh_test",
                          "attribute": [{"name": "tags", "type": "STRING_LIST", "stringListValue": ["quality"]}]}}))
        sys.exit(0)
    if text not in ('tests("//...")', 'tests("//checks/...")', '"//..."', '"//checks/..."'):
        sys.exit(f"stand-in bazel: no answer to the query {text}")
    print("//checks:quality")
    sys.exit(0)
if command == "info":
    print(bin_dir)
    sys.exit(0)
if command == "build":
    if flags[-1] != "//tools/bazelci/cmd/bazel-cache":
        sys.exit(f"stand-in bazel: builds nothing but the native reader, not {flags}")
    reader = bin_dir / "tools/bazelci/cmd/bazel-cache/bazel-cache_/bazel-cache"
    reader.parent.mkdir(parents=True, exist_ok=True)
    reader.write_text("#!/bin/sh\nexec " + shlex.quote(os.environ["PREPUSH_STANDIN_READER"]) + ' "$@"\n')
    reader.chmod(0o755)
    sys.exit(0)
requested = Path(flag(flags, "--target_pattern_file")).read_text().split()
log = Path(os.environ["PREPUSH_STANDIN_LOG"])
(log / "sentinel").touch()
run = Path(tempfile.mkdtemp(prefix="run.", dir=log))
(run / "env").write_bytes(b"".join(f"{name}={value}".encode() + b"\0" for name, value in os.environ.items()))
source = os.getcwd()
for name, words in (("head", ["rev-parse", "HEAD"]), ("ref", ["rev-parse", "--symbolic-full-name", "HEAD"]),
                    ("common", ["rev-parse", "--path-format=absolute", "--git-common-dir"])):
    (run / name).write_text(subprocess.run(["git", "-C", source, *words], capture_output=True, text=True).stdout)
(run / "pwd").write_text(source + "\n")
(run / "source").write_text(source + "\n")
(run / "argv").write_text(json.dumps(args))
(run / "requested").write_text("".join(label + "\n" for label in requested))
with open(log / "runs", "a") as runs:
    runs.write(f"{run}\n")
for name in ("--profile", "--execution_log_compact_file"):
    Path(flag(flags, name)).write_text("stand-in evidence\n")
failed = Path("FAIL").exists()
test_log = run / "test.log"
test_log.write_text("stand-in test log\n")
with open(flag(flags, "--build_event_json_file"), "a") as output:
    def event(data):
        output.write(json.dumps(data) + "\n")
        output.flush()

    event({"id": {"started": {}}, "started": {"uuid": str(uuid.uuid4()), "command": command}})
    for label in requested:
        target = {"label": label, "configuration": {"id": "stand-in-config"}}
        result = dict(target, run=1, shard=1, attempt=1)
        verdict = "FAILED" if failed else "PASSED"
        event({"id": {"targetConfigured": {"label": label}}, "children": [{"targetCompleted": target}],
               "configured": {"targetKind": "stand_in_check_test rule", "testSize": "SMALL"}})
        event({"id": {"targetCompleted": target}, "children": [{"testResult": result}, {"testSummary": target}],
               "completed": {"success": True}})
        event({"id": {"testResult": result}, "testResult": {"status": verdict,
               "executionInfo": {"exitCode": 1 if failed else 0},
               "testActionOutput": [{"name": "test.log", "uri": test_log.as_uri()}]}})
        event({"id": {"testSummary": target}, "testSummary": {"overallStatus": verdict, "totalRunCount": 1,
               "runCount": 1, "attemptCount": 1, "shardCount": 1}})
    event({"id": {"buildFinished": {}}, "finished": {"exitCode": {"code": 3 if failed else 0,
           "name": "TESTS_FAILED" if failed else "SUCCESS"}}, "lastMessage": True})
sys.exit(3 if failed else 0)
`

// prepushConsumerAdded is each name the head's bazel/prepush.sh adds to the environment its checks
// run in, beside those prepushAdded names: the bounded git and rm command paths (their wrappers
// stay first on helpers' PATH but the launcher removes their directory before Bazel), the
// selection's inputs (HEAD, BASE, and with no base NO_BASE_REASON and the no-base fact
// CI_COMPARISON_KIND), the installed Bazel and bazel-diff, the bazel-test step's inputs and test
// runtime identity, the pair's env: (the fixture's lint job's BAZEL_UNIT and BAZEL_TARGETS), and
// LC_CTYPE, which python3 sets for its children where the locale is C (its C locale coercion,
// PEP 538). Any other name a run saw that its push did not carry is one the step or the consumer
// gave a check, which checkConsumerRuns refuses: neither gives a check a secret.
var prepushConsumerAdded = []string{
	"PREPUSH_GIT_COMMAND", "PREPUSH_RM_COMMAND", "PYTHONDONTWRITEBYTECODE",
	"HEAD", "BASE", "NO_BASE_REASON", "CI_COMPARISON_KIND", "EVENT_FIELDS", "OUTCOMES",
	"BAZEL_SELECT_DIR", "BAZEL_REACHED_DIR", "BAZEL_AFFECTED_DIR", "CI_TOOLS_MANIFEST",
	"BAZEL", "BAZEL_DIFF", "BAZELISK_HOME", "BAZELISK_VERIFY_SHA256",
	"PREPUSH_BAZEL", "PREPUSH_BAZEL_RC", "PREPUSH_OUTPUT_BASE",
	"COMMAND", "STARTUP_FLAGS", "FLAGS", "GO_CPU_EXEC", "LEGION_TEST_RUNTIME_ID",
	"BAZEL_UNIT", "BAZEL_TARGETS", "LC_CTYPE",
}

// prepushStandInReader is the variable a consumer case's push carries to name the head's native
// verdict reader to the stand-in Bazel.
const prepushStandInReader = "PREPUSH_STANDIN_READER"

// prepushReaderBuild is the head's native verdict reader, //tools/bazelci/cmd/bazel-cache: the one
// the part's data gives the test under Bazel, else, under go test, the one go build makes in the
// checkout's tools module, once for the test binary, in leakguard.PrepushHarnessDir.
var prepushReaderBuild struct {
	once sync.Once
	path string
}

func prepushReader(t *testing.T) string {
	t.Helper()
	prepushReaderBuild.once.Do(func() {
		if os.Getenv("TEST_SRCDIR") != "" {
			path := testcheckout.Runfile("tools/bazelci/cmd/bazel-cache/bazel-cache_/bazel-cache")
			if _, err := os.Stat(path); err != nil {
				t.Fatalf("the part's data holds no native verdict reader: %v", err)
			}
			prepushReaderBuild.path = path
			return
		}
		path := filepath.Join(leakguard.PrepushHarnessDir, "bazel-cache")
		build := exec.Command("go", "build", "-o", path, "./bazelci/cmd/bazel-cache")
		build.Dir = testcheckout.In(t, filepath.Join(prepushRoot, "tools"))
		if out, err := build.CombinedOutput(); err != nil {
			t.Fatalf("go build the head's //tools/bazelci/cmd/bazel-cache: %v\n%s", err, out)
		}
		prepushReaderBuild.path = path
	})
	if prepushReaderBuild.path == "" {
		t.Fatal("the head's native verdict reader was not built: the test that first asked for it says why")
	}
	return prepushReaderBuild.path
}

// consumerRig is a rig (newPrepushRig) whose Q's main holds, past its three commits, the consumer
// fixture (base) and then a tip that moved on from it; files is the fixture's tree, the head's
// consumer files among them, and reader the head's native verdict reader each push names.
type consumerRig struct {
	*prepushRig
	files        map[string]string
	base, reader string
}

func newConsumerRig(t *testing.T, kit *prepushKit) *consumerRig {
	t.Helper()
	r := newPrepushRig(t, kit)
	c := &consumerRig{prepushRig: r, files: maps.Clone(prepushConsumerFixture), reader: prepushReader(t)}
	for _, name := range prepushConsumerFiles {
		c.files[name] = prepushFile(t, filepath.Join(prepushRoot, name))
	}
	c.base = r.commit(t, r.q, c.tree(nil), "main 3: the consumer fixture", r.main[2])
	tip := r.commit(t, r.q, c.tree(map[string]string{"tip.txt": "main moved on\n"}), "main 4: main moves on", c.base)
	r.git(t, r.q, "update-ref", "refs/heads/main", tip)
	return c
}

// tree is the consumer fixture with files beside it, each a path in the tree to its content.
func (c *consumerRig) tree(files map[string]string) map[string]string {
	tree := maps.Clone(c.files)
	maps.Copy(tree, files)
	return tree
}

// pushConsumer pushes args from repo with the rig's environment, the reader named and env after.
func (c *consumerRig) pushConsumer(t *testing.T, repo string, args []string, env ...string) prepushResult {
	t.Helper()
	return c.push(t, repo, prepushPush{args: args, env: append([]string{prepushStandInReader + "=" + c.reader}, env...)})
}

// checkConsumerRuns holds res's stand-in Bazel test runs to one for each of commits, in order, from
// repo, each a run of the head's consumer: the run's worktree is the commit's private worktree
// (checkWorktrees, which holds it to no Git context too), and the run is at its root; the step
// named the commit's own directory and failure marker; the consumer set HEAD to the commit and BASE
// to its merge base with refs/remotes/origin/HEAD, which the test computes apart and which is not
// Q's tip; its TMPDIR is its own scratch directory's tmp; it requested //checks:quality alone; it
// saw no PREPUSH_DIR or PREPUSH_EVIDENCE_DIR, and the runtime's Git settings and
// GIT_TERMINAL_PROMPT as the push set them; and no variable the push did not carry but those
// prepushAdded and prepushConsumerAdded name, and no value of the push's own changed but PATH's and
// TMPDIR's.
func (c *consumerRig) checkConsumerRuns(t *testing.T, repo string, res prepushResult, commits ...string) {
	t.Helper()
	tip := c.holds(t, c.q, "main")
	for i, run := range c.checkWorktrees(t, repo, res, commits) {
		commit := commits[i]
		if run.pwd != run.source {
			t.Errorf("the run of %s ran in %s, want the root of its worktree, %s", commit, run.pwd, run.source)
		}
		parent := run.env["PREPUSH_SCRATCH_PARENT"]
		if filepath.Base(parent) != commit || filepath.Base(filepath.Dir(parent)) != "scratch" {
			t.Errorf("the run of %s had PREPUSH_SCRATCH_PARENT=%q, want <the push's own directory>/scratch/%s", commit, parent, commit)
		}
		if got, want := run.env["PREPUSH_FAILURE_MARKER"], parent+"/native-failures"; got != want {
			t.Errorf("the run of %s had PREPUSH_FAILURE_MARKER=%q, want %q", commit, got, want)
		}
		if got := run.env["HEAD"]; got != commit {
			t.Errorf("the consumer gave the run of %s HEAD=%q, want the pushed commit", commit, got)
		}
		base := c.mergeBase(t, repo, commit)
		if got, set := run.env["BASE"]; !set || got != base || base == tip {
			t.Errorf("the consumer gave the run of %s BASE=%q (set %t), want %q, its merge base with refs/remotes/origin/HEAD and not Q's tip %s", commit, got, set, base, tip)
		}
		// The scratch directory is gone once the push ends, so its path is compared as the step and
		// the consumer name it: under the commit's own directory, by the name of the run's worktree's.
		if want := filepath.Join(parent, filepath.Base(filepath.Dir(filepath.Dir(run.source))), "tmp"); run.env["TMPDIR"] != want {
			t.Errorf("the run of %s had TMPDIR=%q, want its scratch directory's %s", commit, run.env["TMPDIR"], want)
		}
		if requested, err := os.ReadFile(filepath.Join(run.dir, "requested")); err != nil || string(requested) != "//checks:quality\n" {
			t.Errorf("the run of %s requested %q (%v), want //checks:quality, lint's unit's reached target", commit, requested, err)
		}
		for _, name := range []string{"PREPUSH_DIR", "PREPUSH_EVIDENCE_DIR"} {
			if value, ok := run.env[name]; ok {
				t.Errorf("the run of %s saw %s=%q", commit, name, value)
			}
		}
		for i, pair := range c.pairs {
			key, value := "GIT_CONFIG_KEY_"+strconv.Itoa(i), "GIT_CONFIG_VALUE_"+strconv.Itoa(i)
			if run.env[key] != pair[0] || run.env[value] != pair[1] {
				t.Errorf("the run of %s saw %s=%q and %s=%q, want the runtime's %q and %q", commit, key, run.env[key], value, run.env[value], pair[0], pair[1])
			}
		}
		for _, name := range []string{"GIT_CONFIG_COUNT", "GIT_TERMINAL_PROMPT"} {
			if got, want := run.env[name], res.env[name]; got != want {
				t.Errorf("the run of %s saw %s=%q, want %q as the push set it", commit, name, got, want)
			}
		}
		for name, value := range run.env {
			pushed, carried := res.env[name]
			switch {
			case carried && name != "PATH" && name != "TMPDIR" && value != pushed:
				t.Errorf("the run of %s saw %s=%q, which the push set to %q", commit, name, value, pushed)
			case !carried && !slices.Contains(prepushAdded, name) && !slices.Contains(prepushConsumerAdded, name):
				t.Errorf("the run of %s saw %s=%q, which the push did not carry and neither the step nor the consumer adds", commit, name, value)
			}
		}
	}
}

// prepushConsumerFail is the consumer's line for the fixture's failing check target.
var prepushConsumerFail = regexp.MustCompile(`(?m)^(?:git: )?prepush: //checks:quality: FAIL;`)

// consumerFailed fails the test unless the push's output holds the consumer's FAIL of
// //checks:quality, the failing check target.
func consumerFailed(t *testing.T, res prepushResult) {
	t.Helper()
	if !prepushConsumerFail.MatchString(res.out) {
		t.Errorf("the push's output holds no line of the consumer's that names the failed check //checks:quality")
	}
}

func TestPushStepRunsTheHeadsConsumer(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	prepushReader(t)
	for _, tc := range []struct {
		name string
		run  func(t *testing.T, c *consumerRig, client prepushClient)
	}{
		// (a) A commit that holds FAIL, from a clean checkout, is refused before any ref reaches Q,
		// and the refusal names the commit with FAIL and its failing check target.
		{"case-a a commit that holds FAIL", func(t *testing.T, c *consumerRig, client prepushClient) {
			repo := c.repo(t, "repo", c.qURL, true)
			fail := c.commit(t, repo, c.tree(map[string]string{"FAIL": "x\n"}), "a commit that holds FAIL", c.base)
			c.branch(t, repo, "a", fail)
			before := c.refs(t, c.q)
			res := c.pushConsumer(t, repo, client.push("a"))
			c.refusedAt(t, res, c.q, before, fail)
			consumerFailed(t, res)
			c.checkConsumerRuns(t, repo, res, fail)
		}},
		// (b) A clean commit from a checkout whose working tree holds an uncommitted FAIL and an
		// uncommitted bazel/prepush.sh that refuses every commit reaches Q: the commit's own
		// consumer checks it in its own worktree.
		{"case-b a clean commit from a checkout with an uncommitted FAIL", func(t *testing.T, c *consumerRig, client prepushClient) {
			repo := c.repo(t, "repo", c.qURL, true)
			clean := c.commit(t, repo, c.tree(nil), "a clean commit", c.base)
			c.branch(t, repo, "b", clean)
			if err := os.WriteFile(filepath.Join(repo, "FAIL"), []byte("uncommitted\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(filepath.Join(repo, "bazel"), 0o700); err != nil {
				t.Fatal(err)
			}
			writeExecutable(t, filepath.Join(repo, "bazel", "prepush.sh"), []byte("#!/bin/sh\n"+
				"echo \"the checkout's own uncommitted bazel/prepush.sh ran\" >&2\n"+
				"exit 1\n"))
			res := c.pushConsumer(t, repo, client.push("b"))
			c.landed(t, res, c.q, "b", clean)
			saysLine(t, res, "prepush "+clean+": pass", "prepush: PASS")
			c.checkConsumerRuns(t, repo, res, clean)
			if strings.Contains(res.out, "uncommitted bazel/prepush.sh ran") {
				t.Errorf("the step ran the checkout's own bazel/prepush.sh, not the pushed commit's")
			}
		}},
		// (c) and (d) Two refs at two commits, the one that holds FAIL first and then second: the
		// consumer runs once for each commit, in the order of git's lines, and the push is refused
		// before any ref reaches Q, naming the commit with FAIL and its failing check target.
		{"case-c two refs, the FAIL first", func(t *testing.T, c *consumerRig, client prepushClient) {
			consumerTwoRefs(t, c, client, true)
		}},
		{"case-d two refs, the FAIL second", func(t *testing.T, c *consumerRig, client prepushClient) {
			consumerTwoRefs(t, c, client, false)
		}},
		// (e) Two refs at one clean commit run the consumer once, and both reach Q.
		{"case-e two refs at one clean commit", func(t *testing.T, c *consumerRig, client prepushClient) {
			repo := c.repo(t, "repo", c.qURL, true)
			clean := c.commit(t, repo, c.tree(nil), "a clean commit", c.base)
			c.branch(t, repo, "e1", clean)
			c.branch(t, repo, "e2", clean)
			res := c.pushConsumer(t, repo, client.push("e1", "e2"))
			c.landed(t, res, c.q, "e1", clean, "e2", clean)
			c.checkConsumerRuns(t, repo, res, clean)
		}},
		// (f) A deletion alone runs no consumer and deletes its ref, and (g) a deletion beside a
		// clean ref runs it once, for the clean ref's commit; the leak check's log holds every
		// update line byte for byte as git wrote it.
		{"case-f-g deletions", func(t *testing.T, c *consumerRig, client prepushClient) {
			repo := c.repo(t, "repo", c.qURL, true)
			landed := c.commit(t, repo, c.tree(map[string]string{"landed": "x\n"}), "a commit Q holds", c.base)
			clean := c.commit(t, repo, c.tree(map[string]string{"clean": "x\n"}), "a clean commit", c.base)
			c.branch(t, repo, "f-gone", landed)
			c.branch(t, repo, "g-gone", landed)
			c.land(t, repo, "f-gone", "g-gone")
			c.branch(t, repo, "g-new", clean)
			client.deleteBookmark(t, c.prepushRig, repo, "f-gone")
			res := c.pushConsumer(t, repo, client.push(":f-gone"))
			c.landed(t, res, c.q, "f-gone", "")
			if len(res.runs) > 0 || res.sentinel {
				t.Errorf("the consumer ran %d checks for a deletion alone, want none", len(res.runs))
			}
			if want := client.line("f-gone", prepushZero, landed); res.lines != want {
				t.Errorf("the leak check read the update lines %q, want git's %q", res.lines, want)
			}
			client.deleteBookmark(t, c.prepushRig, repo, "g-gone")
			res = c.pushConsumer(t, repo, client.push(":g-gone", "g-new"))
			c.landed(t, res, c.q, "g-gone", "", "g-new", clean)
			c.checkConsumerRuns(t, repo, res, clean)
			if want := client.line("g-gone", prepushZero, landed) + client.line("g-new", clean, prepushZero); res.lines != want {
				t.Errorf("the leak check read the update lines %q, want git's %q", res.lines, want)
			}
		}},
		// (i) A clean commit cut before the Bazel workspace and bazel/prepush.sh existed reaches Q,
		// and the step's line says why it was not checked.
		{"case-i a commit cut before the workspace and its consumer", func(t *testing.T, c *consumerRig, client prepushClient) {
			repo := c.repo(t, "repo", c.qURL, true)
			old := c.commit(t, repo, map[string]string{"README": "a commit cut before the Bazel workspace\n"}, "a commit before the workspace", c.main[1])
			c.branch(t, repo, "i", old)
			res := c.pushConsumer(t, repo, client.push("i"))
			c.landed(t, res, c.q, "i", old)
			saysLine(t, res, "prepush "+old+": incomplete, the commit holds no bazel/prepush.sh")
			if len(res.runs) > 0 || res.sentinel || strings.Contains(res.out, ": FAIL") {
				t.Errorf("a commit with no bazel/prepush.sh ran %d checks or read as a FAIL", len(res.runs))
			}
		}},
		// (j) A commit that holds FAIL, pushed from a repository with no remote-tracking ref of Q's
		// default branch, reaches Q, and the step's line says why it checked nothing.
		{"case-j no remote-tracking ref of the default branch", func(t *testing.T, c *consumerRig, client prepushClient) {
			repo := c.repo(t, "repo", c.qURL, false)
			fail := c.commit(t, repo, c.tree(map[string]string{"FAIL": "x\n"}), "a commit that holds FAIL", c.base)
			c.branch(t, repo, "j", fail)
			res := c.pushConsumer(t, repo, client.push("j"))
			c.landed(t, res, c.q, "j", fail)
			saysLine(t, res, "prepush: no remote-tracking ref of the destination's default branch here, not checked")
			if len(res.runs) > 0 || res.sentinel {
				t.Errorf("the consumer ran %d checks with no ref to check against, want none", len(res.runs))
			}
		}},
		// (k) A commit whose tree holds PREPFAIL and FAIL reaches Q: the consumer says that the
		// dependency preparation failed and that the run is incomplete, not a FAIL, and runs no
		// check, so the step's line says incomplete.
		{"case-k a failed dependency preparation", func(t *testing.T, c *consumerRig, client prepushClient) {
			repo := c.repo(t, "repo", c.qURL, true)
			commit := c.commit(t, repo, c.tree(map[string]string{"PREPFAIL": "x\n", "FAIL": "x\n"}), "a commit whose preparation fails", c.base)
			c.branch(t, repo, "k", commit)
			res := c.pushConsumer(t, repo, client.push("k"))
			c.landed(t, res, c.q, "k", commit)
			saysLine(t, res, "prepush "+commit+": incomplete",
				"prepush: INCOMPLETE: Bazel's preparation failed: setup-bazel's setup_bazel_install exited 7",
				"prepush: INCOMPLETE")
			if strings.Contains(res.out, ": FAIL") || len(res.runs) > 0 || res.sentinel {
				t.Errorf("a failed preparation ran %d checks or read as a FAIL", len(res.runs))
			}
		}},
		// (n) A clean push with all eight Git context variables and PREPUSH_EVIDENCE_DIR exported by
		// the caller reaches Q, and no run saw any of them, while each saw the runtime's Git settings.
		{"case-n the caller's Git context exported", func(t *testing.T, c *consumerRig, client prepushClient) {
			repo := c.repo(t, "repo", c.qURL, true)
			clean := c.commit(t, repo, c.tree(nil), "a clean commit", c.base)
			c.branch(t, repo, "n", clean)
			objects := filepath.Join(c.root, "empty-objects")
			if err := os.Mkdir(objects, 0o700); err != nil {
				t.Fatal(err)
			}
			gitDir := filepath.Join(repo, ".git")
			exported := map[string]string{
				"GIT_DIR": gitDir, "GIT_WORK_TREE": repo, "GIT_INDEX_FILE": filepath.Join(gitDir, "index"),
				"GIT_OBJECT_DIRECTORY": filepath.Join(gitDir, "objects"), "GIT_ALTERNATE_OBJECT_DIRECTORIES": objects,
				"GIT_COMMON_DIR": gitDir, "GIT_PREFIX": repo, "GIT_CONFIG_PARAMETERS": "'user.name'='caller'",
			}
			env := []string{"PREPUSH_EVIDENCE_DIR=" + filepath.Join(c.root, "caller-evidence")}
			for _, name := range prepushGitContext {
				value, ok := exported[name]
				if !ok {
					t.Fatalf("the case exports no %s", name)
				}
				env = append(env, name+"="+value)
			}
			res := c.pushConsumer(t, repo, client.push("n"), env...)
			c.landed(t, res, c.q, "n", clean)
			c.checkConsumerRuns(t, repo, res, clean)
			if _, err := os.Stat(filepath.Join(c.root, "caller-evidence")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the consumer wrote to the caller's PREPUSH_EVIDENCE_DIR (%v), which the step takes out", err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			eachClient(t, func(t *testing.T, client prepushClient) {
				tc.run(t, newConsumerRig(t, kit), client)
			})
		})
	}
}

// consumerTwoRefs pushes two refs at two commits cut from the fixture, the one that holds FAIL
// first where failFirst, and holds the push to the refusal for that commit, the clean commit's
// pass and one consumer run for each commit, in the order of git's lines. jj pushes its bookmarks
// in the order of their names, so the refs are named in the order git is given them.
func consumerTwoRefs(t *testing.T, c *consumerRig, client prepushClient, failFirst bool) {
	t.Helper()
	repo := c.repo(t, "repo", c.qURL, true)
	fail := c.commit(t, repo, c.tree(map[string]string{"FAIL": "x\n"}), "a commit that holds FAIL", c.base)
	clean := c.commit(t, repo, c.tree(map[string]string{"clean": "x\n"}), "a clean commit", c.base)
	first, second := clean, fail
	if failFirst {
		first, second = fail, clean
	}
	c.branch(t, repo, "p1", first)
	c.branch(t, repo, "p2", second)
	before := c.refs(t, c.q)
	res := c.pushConsumer(t, repo, client.push("p1", "p2"))
	c.refusedAt(t, res, c.q, before, fail)
	consumerFailed(t, res)
	saysLine(t, res, "prepush "+clean+": pass")
	c.checkConsumerRuns(t, repo, res, first, second)
}
