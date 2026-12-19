#!/usr/bin/env bash
# The cases of .github/scripts/ci-targets/targets.py and impacted.sh, run through the real
# programs over a fixture graph a fake `bazel query` answers (and, for impacted.sh, a fake
# bazel-diff over a real git repository), so no Bazel runs here.
#
# select: each route's population (a merge group or the train selects every required test, whatever
# the change reaches; on pull_request a change to a file a run of ci.yaml executes also selects the
# tests no merge group runs, merge-group-excluded, and those that read a value a pull-request leg
# alone gives them, directly or through a wrapper's inner, and still refuses an impacted set with no
# test; a change to an option line of .bazelrc selects every test, and no other file widens what the
# graph reaches; every route leaves out
# graph-audit; the scheduled full run places every other test but the inners in
# exactly one class population; pull_request leaves out
# slow and merge-group-placement, which every other route keeps; merge-group, train and manual
# main full fixtures leave out merge-group-excluded; pull-request, schedule and named test-x86_64
# fixtures keep e2e_ask_card; the release fixture selects exactly the release-comparison set), the refusals (a
# release-comparison test outside x86_64, a browser test with no identity or two, an arm64 test with a
# leg-prepare tag, a browser test tagged requires-docker, ci-step or not, and on pull_request an
# empty answer: an impacted file naming no target of this repository, and a change whose impacted
# targets hold no test, where an empty change passes; a failed bazel query, the CI tools'
# dependency query among them, run with --keep_going so Bazel names every missing label and its
# partial result is refused, which carries every ERROR line of Bazel's but the closers that name
# nothing, each once (a fault Bazel handled, `Evaluation of query "<expr>" failed: <fault>`, kept),
# continuation lines and a Starlark traceback's closing `Error in` line joined, and on the data
# walk `<rule> lists <label> in its data`, replayed on targets job 153098762465's own stderr), the
# legs each class needs (the fewest the packing finds in which no leg's expected seconds, the runner
# time its tests reserve, at least its longest test, then its exclusive tests, run past LEG_SECONDS
# or its own longest test; at least one, never more than the job's maximum, so a tiny selection
# starts one leg a class and an empty class one empty leg), the bootstrap's dealt partition and the
# table's packed one (each test onto the leg it would end soonest, so the tests that reserve most of
# the runner spread, and on a group route only the tests it is expected to execute counted), each
# leg's expected seconds, flags and daily list, the docker fact of a ci-step test (the test Docker's
# canary: in no part; where the route keeps it and no leg of its class has docker already, exactly
# one leg of its
# class gets it, the leg that ends soonest, which is the class's one empty leg where it selected no
# test; an unimpacted canary, or one of a class the route leaves out, gives none), the time limits
# (from expected seconds), the `legs` output every test job builds its matrix from, and the manifest
# and part files every leg validates. Every selected test that inherits ENVOY_SMOKE_IMAGE or
# ENVOY_SMOKE_HELD_PORT_IMAGE runs in test-x86_64's image leg, its last, which holds nothing else and
# exists on every selection that holds a reader, while the other x86_64 tests pack into the legs
# before it; with no such test there is no image leg; every selected label is in exactly one leg; and
# a reader outside the x86_64 class refuses.
# The slow tag alone keeps a test off pull requests: the table places no test.
# impacted: bazel-diff's invocation over a worktree of the base, the worktree removed after, the
# whole graph where the commits name different Bazel versions, and the head job's actual home rc
# when the base predates its options, with an undefined-config refusal as a negative control.
set -euo pipefail
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
PYTHONDONTWRITEBYTECODE=1 python3 - "$script_dir" <<'PY'
import importlib.util
import json
import math
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile
import textwrap
import unittest

HERE = Path(sys.argv[1])
TARGETS = HERE / "targets.py"
IMPACTED = HERE / "impacted.sh"
# targets.py imports packing.py from beside it, as a run of it as a script finds it.
sys.path.insert(0, str(HERE))

FAKE_BAZEL = textwrap.dedent(r'''
    #!/usr/bin/env python3
    """A `bazel query --output=xml --query_file=<file>` over the fixture graph in FAKE_GRAPH,
    answering the shapes targets.py sends (and --output=label for the CI tools' dependencies), and
    logging each query to FAKE_LOG. Where FAKE_STDERR names a file, it prints that file and exits
    FAKE_EXIT, as a real job's query did."""
    import json, os, re, sys
    from xml.sax.saxutils import quoteattr
    args = sys.argv[1:]
    graph = json.load(open(os.environ["FAKE_GRAPH"]))
    if args[:1] != ["query"] or not {"--output=xml", "--output=label"} & set(args):
        sys.exit(f"fake bazel: unexpected command {args}")
    text = open(next(a.split("=", 1)[1] for a in args if a.startswith("--query_file="))).read().strip()
    with open(os.environ["FAKE_LOG"], "a") as log:
        log.write(text + "\n")
    if os.environ.get("FAKE_STDERR"):
        sys.stderr.write(open(os.environ["FAKE_STDERR"]).read())
        sys.exit(int(os.environ["FAKE_EXIT"]))
    # Bazel 8.9.0's query with errors (QueryEnvironmentBasedCommand, AbstractBlazeQueryEnvironment):
    # with --keep_going it warns, reports every error, a missing label as `Skipping '<label>': ...`,
    # and exits 3 on its partial result; without, it stops at the first error and exits 7.
    keep_going = "--keep_going" in args
    failed = 3 if keep_going else 7
    def is_test(label):
        return graph[label]["kind"].endswith("_test")
    def listed(expression):
        return re.findall(r'"([^"]+)"', expression)
    def report_missing(missing):
        if keep_going:
            sys.stderr.write("WARNING: --keep_going specified, ignoring errors. Results may be inaccurate\n")
        for label in missing if keep_going else missing[:1]:
            package, name = label[2:].split(":")
            skipping = f"Skipping '{label}': " if keep_going else ""
            sys.stderr.write(f"ERROR: {skipping}no such target '{label}': target '{name}' not declared in package "
                             f"'{package}' defined by /work/{package}/BUILD.bazel\n")
        sys.exit(failed)
    if "--output=label" in args:
        match = re.fullmatch(r'kind\("source file", deps\((set\(.*\))\)\) \+ buildfiles\(deps\(\1\)\)', text)
        if not match:
            sys.exit(f"fake bazel: unexpected label query {text!r}")
        tools = listed(match.group(1))
        if [label for label in tools if label not in graph]:
            report_missing(sorted({label for label in tools if label not in graph}))
        print("\n".join(sorted(set(tools))))
        sys.exit(0)
    def universe_tests(universe):
        if universe == "//...":
            return [label for label in graph if is_test(label)]
        labels = listed(universe)
        unknown = [label for label in labels if label not in graph]
        if unknown:
            sys.exit(f"ERROR: no such target {unknown[0]}")
        return [label for label in labels if is_test(label)]
    match = re.fullmatch(r'let t = tests\((.*)\) in \$t except attr\(tags, "\\bci-inner\\b", \$t\) except attr\(tags, "\\bci-service-inner\\b", \$t\) except attr\(tags, "\\bci-step\\b", \$t\) except labels\(binaries, kind\("\^rig_binaries rule\$", //\.\.\.\)\)', text, re.S)
    tagged = re.fullmatch(r'attr\(tags, "\\b([\w-]+)\\b", tests\((.*)\)\)', text, re.S)
    if match:
        labels = universe_tests(match.group(1))
        labels = [label for label in labels if not ({"ci-inner", "ci-service-inner", "ci-step"} & set(graph[label].get("tags", [])))]
        rig = {item for rule in graph.values() if rule["kind"] == "rig_binaries" for item in rule.get("binaries", [])}
        labels = [label for label in labels if label not in rig]
    elif tagged:
        labels = [label for label in universe_tests(tagged.group(2)) if tagged.group(1) in graph[label].get("tags", [])]
    elif text.startswith("set("):
        labels = listed(text)
        if any(not label.startswith("//") for label in labels):
            sys.exit(f"fake bazel: a query loaded an external label: {text}")
    else:
        sys.exit(f"fake bazel: unexpected query {text!r}")
    answered = [label for label in labels if label in graph]
    summary = 'ERROR: Evaluation of query "deps(//...)" failed: errors were encountered while computing transitive closure\n'
    # A package that fails to load fails every query that reads //..., naming the package, not a label.
    if "//..." in text and any(rule.get("breaks_graph") for rule in graph.values()):
        sys.stderr.write("Loading: 0 packages loaded\n")
        sys.stderr.write("ERROR: /work/broken/BUILD.bazel:3:1: name 'oops' is not defined\n")
        sys.stderr.write("ERROR: error loading package 'broken': Package 'broken' contains errors\n")
        sys.stderr.write(summary)
        sys.exit(failed)
    # A data label a rule lists that the graph does not hold (missing_data) fails the data walk's
    # set(...) query as Bazel did in targets job 153098762465, naming the label and no rule, since
    # the query names the label itself.
    gone = sorted({label for label in labels if label not in graph
                   and any(label in rule.get("missing_data", []) for rule in graph.values())})
    if text.startswith("set(") and gone:
        report_missing(gone)
    # A rule marked silent fails any query that answers it, naming nothing.
    if any(graph[label].get("silent_failure") for label in answered):
        sys.stderr.write("Loading: 0 packages loaded\n")
        sys.stderr.write(summary)
        sys.exit(failed)
    print('<?xml version="1.1" encoding="UTF-8" standalone="no"?>')
    print('<query version="2">')
    for label in sorted(set(labels)):
        rule = graph.get(label)
        if rule is None:
            print(f'    <source-file name={quoteattr(label)}/>')
            continue
        print(f'    <rule class={quoteattr(rule["kind"])} name={quoteattr(label)}>')
        if rule.get("tags"):
            print('        <list name="tags">' + "".join(f'<string value={quoteattr(t)}/>' for t in rule["tags"]) + '</list>')
        if rule.get("data"):
            print('        <list name="data">' + "".join(f'<label value={quoteattr(d)}/>' for d in rule["data"]) + '</list>')
        if rule.get("srcs"):
            print('        <list name="srcs">' + "".join(f'<label value={quoteattr(s)}/>' for s in rule["srcs"]) + '</list>')
        if rule.get("env_inherit"):
            print('        <list name="env_inherit">' + "".join(f'<string value={quoteattr(t)}/>' for t in rule["env_inherit"]) + '</list>')
        print('    </rule>')
    print('</query>')
''').lstrip()

E2E_DATA = "//packages/dispatch:e2e_data"
GRAPH = {
    "//a:lib": {"kind": "go_library"},
    "//a:arm_test": {"kind": "go_test"},
    "//a:arm2_test": {"kind": "sh_test", "tags": ["deadline:3600"], "data": ["//a:arm2_test_inner"]},
    "//a:arm2_test_inner": {"kind": "go_test", "tags": ["ci-inner", "manual"]},
    "//a:slow_test": {"kind": "go_test", "tags": ["slow", "external"]},
    # #8816's with_tools_test: @bun_checkout's install in its own data, in its canonical form.
    "//a:api_test": {"kind": "sh_test",
                     "data": ["//a:api_inner", "@@+_repo_rules+bun_checkout//:install", "//a:fixture.json"]},
    "//a:api_inner": {"kind": "go_test", "tags": ["ci-inner", "manual"]},
    # A deadline wrapper over such a test: the install is a wrapper deeper.
    "//b:wrapped_test": {"kind": "sh_test", "tags": ["deadline:600"], "data": ["//b:wrapped_tools"]},
    "//b:wrapped_tools": {"kind": "sh_test", "tags": ["ci-inner", "manual"], "data": ["@bun_checkout//:install"]},
    "//.github/scripts:disk_watch_test": {"kind": "sh_test", "tags": ["requires-userns"]},
    "//x:x86_test": {"kind": "go_test", "tags": ["x86_64"]},
    "//x:x86_slow_test": {"kind": "go_test", "tags": ["x86_64", "slow"]},
    "//packages/dispatch:e2e_ask_card": {"kind": "sh_test",
                                         "tags": ["x86_64", "exclusive", "leg-prepare:dispatch-host", "merge-group-excluded"],
                                         "data": [E2E_DATA]},
    E2E_DATA: {"kind": "filegroup", "data": ["//packages/dispatch:e2e_inputs"]},
    "//packages/dispatch:e2e_inputs": {"kind": "filegroup"},
    # The two-build tests: the work main's dispatch-two-builds jobs ran in the merge group, a placement.
    # The cacheable previous scenario holds its pinned release; the newest-release scenario, which
    # builds the release a release dispatch names, is the release comparison and leaves merge groups.
    "//packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test": {
        "kind": "sh_test", "tags": ["x86_64", "merge-group-placement"]},
    "//packages/envoy/cmd/dispatch:dispatch_twobuild_newest_release_test": {
        "kind": "sh_test",
        "tags": ["x86_64", "merge-group-excluded", "merge-group-placement", "release-comparison"]},
    "//packages/dispatch:e2e_cross_build_previous": {
        "kind": "sh_test",
        "tags": ["x86_64", "exclusive", "leg-prepare:dispatch-host", "merge-group-placement", "release-comparison"],
        "data": [E2E_DATA]},
    "//packages/envoy/cmd/dispatch:dispatch_twobuild_same_test": {"kind": "sh_test",
                                                                  "tags": ["x86_64", "merge-group-placement"]},
    "//packages/dispatch:e2e_full_shard_1": {"kind": "sh_test",
                                            "tags": ["browser", "e2e-lane:full", "e2e-shard:1", "exclusive"],
                                            "data": [E2E_DATA]},
    "//packages/dispatch:e2e_chromium_bus": {"kind": "sh_test",
                                            "tags": ["browser", "e2e-project:chromium-bus", "exclusive"],
                                            "data": [E2E_DATA]},
    # A graph audit, which .github/scripts/graph-checks.sh runs itself: no route selects it.
    "//a:graph_audit_test": {"kind": "sh_test", "tags": ["graph-audit"]},
    # The tests that read the listener image through env_inherit: one the image itself, one the
    # held-port image built on it. test-x86_64's image leg runs them and builds the image for them.
    "//packages/envoy/internal/smoke:smoke_test": {"kind": "go_test", "tags": ["x86_64"],
                                                   "env_inherit": ["ENVOY_SMOKE_IMAGE"]},
    "//packages/envoy/infra/host:host_pulumilive_test": {
        "kind": "sh_test", "tags": ["x86_64"], "env_inherit": ["PULUMI_HOME", "ENVOY_SMOKE_HELD_PORT_IMAGE"]},
    # A near miss: a variable whose name only starts as the image's reads no image.
    "//x:smoke_name_test": {"kind": "go_test", "tags": ["x86_64"], "env_inherit": ["ENVOY_SMOKE_IMAGE_TAG"]},
}
ARM = ["//.github/scripts:disk_watch_test", "//a:api_test", "//a:arm2_test", "//a:arm_test", "//b:wrapped_test"]
X86 = ["//packages/dispatch:e2e_ask_card", "//packages/dispatch:e2e_cross_build_previous",
       "//packages/envoy/cmd/dispatch:dispatch_twobuild_newest_release_test",
       "//packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test",
       "//packages/envoy/cmd/dispatch:dispatch_twobuild_same_test", "//x:smoke_name_test", "//x:x86_test"]
# The x86_64 tests tagged merge-group-excluded, which a merge group and a manual full dispatch leave out.
EXCLUDED = {"//packages/dispatch:e2e_ask_card", "//packages/envoy/cmd/dispatch:dispatch_twobuild_newest_release_test"}
BROWSER = ["//packages/dispatch:e2e_chromium_bus", "//packages/dispatch:e2e_full_shard_1"]
# The x86_64 tests that read the listener image, which test-x86_64's image leg, its last, alone runs.
IMAGE = ["//packages/envoy/infra/host:host_pulumilive_test", "//packages/envoy/internal/smoke:smoke_test"]
# The test Docker's canary: tagged ci-step, so it is in no part and runs as a step of a leg whose
# entry says docker, and requires-docker, the fact it names.
CANARY = "//packages/envoy/internal/dockercanary:dockercanary_test"
CANARY_TAGS = ["ci-step", "external", "manual", "requires-docker"]
JOBS = ("test-arm64", "test-x86_64", "test-browser")
# The most legs each test job may take: the counts every run took before the count followed the
# selection (targets.py's JOBS), written here so that a change to them is a change to this test.
MOST = {"test-arm64": 12, "test-x86_64": 15, "test-browser": 16}
PLACED = ["//packages/dispatch:e2e_cross_build_previous",
          "//packages/envoy/cmd/dispatch:dispatch_twobuild_newest_release_test",
          "//packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test",
          "//packages/envoy/cmd/dispatch:dispatch_twobuild_same_test"]
# What a pull request selects of the x86_64 class: every test but the placed ones.
X86_PR = [label for label in X86 if label not in PLACED]
SHA = "2222222222222222222222222222222222222222"


def git(*args, cwd):
    env = {**{k: v for k, v in os.environ.items() if not k.startswith("GIT_")},
           "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": "/dev/null", "GIT_AUTHOR_NAME": "T",
           "GIT_AUTHOR_EMAIL": "t@example.invalid", "GIT_COMMITTER_NAME": "T",
           "GIT_COMMITTER_EMAIL": "t@example.invalid"}
    return subprocess.run(["git", *args], cwd=cwd, env=env, check=True, capture_output=True, text=True).stdout.strip()


# The fixture's CI files. A run of its ci.yaml executes the called workflow, the local action and
# the script beside it, targets.py, ci-leg.sh and the script it runs beside it, and lister.py and
# the module it imports. It executes none of the rest: a script named only in a comment or a
# message, a test of a script, and another workflow with its own script.
EXECUTED = [".github/workflows/ci.yaml", ".github/workflows/ci-job-leg.yaml", ".github/actions/setup/action.yml",
            ".github/actions/setup/helper.sh", ".github/scripts/ci-targets/targets.py", ".github/scripts/ci-leg.sh",
            ".github/scripts/leg-evidence.sh", ".github/scripts/lister.py", ".github/scripts/lister_groups.py"]
EXECUTION_DATA = [".github/ci-images.yaml", ".github/ci-tools.yaml"]
NOT_EXECUTED = [".github/scripts/commented.sh", ".github/scripts/messaged.sh", ".github/scripts/ci-leg.test.sh",
                ".github/workflows/other.yaml", ".github/scripts/other.sh", "a/a_test.go"]
CI_TREE = {
    ".github/workflows/ci.yaml": textwrap.dedent("""\
        # why: .github/scripts/commented.sh is named in this comment alone
        jobs:
          targets:
            steps:
              - uses: ./.github/actions/setup
              - run: .github/scripts/ci-targets/targets.py select  # not .github/scripts/commented.sh
          envoy:
            uses: ./.github/workflows/ci-job-leg.yaml
          test:
            steps:
              - run: bash .github/scripts/ci-leg.sh ordinary
        """),
    ".github/workflows/ci-job-leg.yaml": "jobs:\n  leg:\n    steps:\n      - run: python3 ../../.github/scripts/lister.py\n",
    ".github/actions/setup/action.yml": "runs:\n  using: composite\n  steps:\n    - run: '\"${{ github.action_path }}/helper.sh\"'\n      shell: bash\n",
    ".github/actions/setup/helper.sh": "#!/usr/bin/env bash\n",
    ".github/scripts/ci-targets/targets.py": "#!/usr/bin/env python3\n",
    ".github/scripts/ci-leg.sh": "#!/usr/bin/env bash\n# not .github/scripts/commented.sh\nhere=$(dirname \"$0\")\n\"$here/leg-evidence.sh\" \"$@\" ||\n"
                                 "  echo \"::error::read .github/scripts/messaged.sh first\"\n",
    ".github/scripts/leg-evidence.sh": "#!/usr/bin/env bash\n",
    ".github/scripts/lister.py": '"""Not .github/scripts/messaged.sh."""\nimport lister_groups\n'
                                 'raise SystemExit(f"{lister_groups} is .github/scripts/messaged.sh\'s")\n',
    ".github/scripts/lister_groups.py": "GROUPS = []\n",
    ".github/scripts/commented.sh": "#!/usr/bin/env bash\n",
    ".github/scripts/messaged.sh": "#!/usr/bin/env bash\n",
    ".github/scripts/ci-leg.test.sh": "#!/usr/bin/env bash\nbash .github/scripts/ci-leg.sh\n",
    ".github/workflows/other.yaml": "jobs:\n  other:\n    steps:\n      - run: .github/scripts/other.sh\n",
    ".github/scripts/other.sh": "#!/usr/bin/env bash\n",
    "a/a_test.go": "package a\n",
    ".bazelrc": "# the options of every Bazel command\ncommon --enable_bzlmod\n",
}
CI_TREE.update({path: "{}\n" for path in EXECUTION_DATA})


class Graph:
    made = []

    def __init__(self, graph=None, table=None):
        root = Path(tempfile.mkdtemp())
        Graph.made.append(root)
        self.tmp = root
        self.root = root / "repo"
        (self.root / ".github/ci").mkdir(parents=True)
        if table is not None:
            (self.root / ".github/ci/test-times.json").write_text(json.dumps(table))
        for path, text in CI_TREE.items():
            (self.root / path).parent.mkdir(parents=True, exist_ok=True)
            (self.root / path).write_text(text)
        git("init", "-q", "-b", "main", cwd=self.root)
        git("add", ".", cwd=self.root)
        git("commit", "-q", "-m", "base", cwd=self.root)
        self.base = git("rev-parse", "HEAD", cwd=self.root)
        self.graph_path = root / "graph.json"
        self.execution = root / "execution.json"
        self.execution.write_text(json.dumps({"Files": EXECUTED, "Data": EXECUTION_DATA, "Tools": []}))
        self.graph_path.write_text(json.dumps(GRAPH if graph is None else graph))
        self.log = root / "queries.log"
        self.bazel = root / "bazel"
        self.bazel.write_text(FAKE_BAZEL)
        self.bazel.chmod(0o755)
        self.output = root / "github-output"
        self.out = root / "out"

    def change(self, path, text="# changed\n"):
        """Commits a change to path as HEAD, the change's base staying the first commit."""
        with open(self.root / path, "a") as handle:
            handle.write(text)
        git("commit", "-q", "-am", f"change {path}", cwd=self.root)

    def env(self, event="pull_request", ref="refs/pull/1/merge", daily_pair="", fresh=""):
        return {**os.environ, "BAZEL": str(self.bazel), "FAKE_GRAPH": str(self.graph_path), "FAKE_LOG": str(self.log),
                "GITHUB_OUTPUT": str(self.output), "GITHUB_RUN_ID": "46000000001", "GITHUB_RUN_ATTEMPT": "2",
                "GITHUB_SHA": SHA, "GITHUB_EVENT_NAME": event, "GITHUB_REF": ref, "CI_DAILY_PAIR": daily_pair,
                "CI_FRESH": fresh}

    def select(self, route, *, job="", impacted=None, event="pull_request", ref="refs/pull/1/merge", daily_pair="",
               fresh=""):
        args = ["select", "--route", route, "--out", str(self.out)]
        if job:
            args += ["--job", job]
        if impacted is not None:
            path = self.tmp / "impacted.txt"
            path.write_text("".join(f"{line}\n" for line in impacted))
            args += ["--impacted", str(path), "--base", self.base]
        return self.run(args, event=event, ref=ref, daily_pair=daily_pair, fresh=fresh)

    def run(self, args, **env):
        if args[0] == "select":
            args = [args[0], "--execution", str(self.execution), *args[1:]]
        result = subprocess.run([sys.executable, str(TARGETS), *args], cwd=self.root, env=self.env(**env),
                                capture_output=True, text=True)
        self.stderr = result.stderr
        return result

    def selection(self):
        return json.loads((self.out / "selection.json").read_text())

    def labels(self, job):
        return sorted(label for leg in self.selection()["legs"][job].values() for label in leg["labels"])

    def outputs(self, name):
        lines = [line for line in self.output.read_text().splitlines() if line.startswith(f"{name}=")]
        return json.loads(lines[-1].split("=", 1)[1])

    def timeouts(self):
        return self.outputs("timeouts")

    def ordinary_timeouts(self):
        """The `ordinary-timeouts` output: each leg's limit for its step "Run this leg's ordinary
        bazel test", by `<job>-<leg>`."""
        return self.outputs("ordinary-timeouts")

    def daily_timeouts(self):
        """The `daily-timeouts` output: each leg's limit for its step "Run the daily pair from
        nothing and compare it", by `<job>-<leg>`, on a run that owes the pair; empty on others."""
        return self.outputs("daily-timeouts")

    def leg_numbers(self):
        """The `legs` output: each test job's leg numbers, which its matrix is built from."""
        return self.outputs("legs")

    def image_leg(self):
        """test-x86_64's last leg, the image leg wherever a reader is selected."""
        return str(len(self.selection()["legs"]["test-x86_64"]))

    def queries(self):
        return self.log.read_text().splitlines() if self.log.exists() else []


EVERYTHING = sorted(label for label, rule in GRAPH.items() if rule["kind"].endswith("_test"))


class Routes(unittest.TestCase):
    def assertSelected(self, graph, arm, x86, browser, image=()):
        """The class populations, the image's readers among the x86_64 tests, and where there are
        readers, the image leg, the job's last, holding them and nothing else. Each job's legs are
        1 to its count, at most its maximum, the manifest's and the `legs` output's alike."""
        self.assertEqual(graph.labels("test-arm64"), sorted(arm))
        self.assertEqual(graph.labels("test-x86_64"), sorted(list(x86) + list(image)))
        self.assertEqual(graph.labels("test-browser"), sorted(browser))
        for job in JOBS:
            numbers = graph.leg_numbers()[job]
            self.assertEqual(numbers, list(range(1, len(numbers) + 1)), job)
            self.assertLessEqual(len(numbers), MOST[job], job)
            self.assertEqual(sorted(graph.selection()["legs"][job], key=int), [str(n) for n in numbers], job)
        if image:
            self.assertEqual(graph.selection()["legs"]["test-x86_64"][graph.image_leg()]["labels"], sorted(image))

    def test_pull_request_leaves_out_slow_and_placed_and_keeps_e2e_ask_card(self):
        graph = Graph()
        impacted = [*EVERYTHING, "//a:lib", "@@rules_go+//go:def", "@//a:arm_test"]
        self.assertEqual(graph.select("pull_request", impacted=impacted).returncode, 0, graph.stderr)
        self.assertSelected(graph, ARM, X86_PR, BROWSER, IMAGE)
        population = graph.queries()[0]
        self.assertTrue(population.startswith('let t = tests(set("//'), population)
        self.assertIn('except attr(tags, "\\bci-inner\\b", $t)', population)
        self.assertIn('except attr(tags, "\\bci-service-inner\\b", $t)', population)
        self.assertIn('except attr(tags, "\\bci-step\\b", $t)', population)
        self.assertIn('except labels(binaries, kind("^rig_binaries rule$", //...))', population)
        self.assertNotIn("@@rules_go", population)
        # Only what the impacted file names: an impacted set without the browser tests selects none.
        narrow = Graph()
        self.assertEqual(narrow.select("pull_request", impacted=["//a:arm_test", "//x:x86_slow_test"]).returncode, 0)
        self.assertSelected(narrow, ["//a:arm_test"], [], [])

    def test_an_empty_change_selects_nothing_and_passes(self):
        # No change between the base and HEAD, so nothing impacted: no query of the population, and
        # each class's one leg empty and valid.
        empty = Graph()
        self.assertEqual(empty.select("pull_request", impacted=[]).returncode, 0, empty.stderr)
        self.assertSelected(empty, [], [], [])
        self.assertEqual(empty.queries(), [])
        self.assertEqual(empty.leg_numbers(), {job: [1] for job in JOBS})
        for job in JOBS:
            self.assertEqual((empty.out / f"parts/{job}-1.txt").read_text(), "")

    def test_an_empty_answer_for_a_change_is_unknown_and_refused(self):
        # Every tracked file is data of a //:tree check, so a change reaches a test: an empty answer
        # means the selector saw less than the change, and refuses rather than pass zero tests.
        for impacted in ([], ["//a:lib"]):
            with self.subTest(impacted=impacted):
                graph = Graph()
                graph.change("a/a_test.go")
                result = graph.select("pull_request", impacted=impacted)
                self.assertEqual(result.returncode, 1, graph.stderr)
                self.assertIn("::error::UNKNOWN: the change touches 1 file(s) (a/a_test.go) and the impacted targets",
                              graph.stderr)
                self.assertFalse((graph.out / "selection.json").exists())
        # An impacted file whose lines name only other repositories' targets is read as nothing,
        # so it refuses too, with or without a change.
        foreign = Graph()
        result = foreign.select("pull_request", impacted=["@@rules_go+//go:def", "@bazel_tools//tools:x"])
        self.assertEqual(result.returncode, 1, foreign.stderr)
        self.assertIn("UNKNOWN:", foreign.stderr)
        self.assertIn("names 2 impacted target(s), none of them this repository's", foreign.stderr)
        # The control: the same change with an answer that names a test selects it.
        answered = Graph()
        answered.change("a/a_test.go")
        self.assertEqual(answered.select("pull_request", impacted=["//a:arm_test"]).returncode, 0, answered.stderr)
        self.assertSelected(answered, ["//a:arm_test"], [], [])

    def test_only_generated_service_internals_are_excluded(self):
        fixture = dict(GRAPH)
        fixture["//a:service_test"] = {"kind": "service_test", "tags": []}
        fixture["//a:service_test_run"] = {"kind": "sh_test", "tags": ["manual", "ci-service-inner"]}
        fixture["//a:service_test_service"] = {"kind": "service_test", "tags": ["manual", "ci-service-inner"]}
        fixture["//a:independent_manual_test"] = {"kind": "sh_test", "tags": ["manual"]}
        graph = Graph(fixture)
        self.assertEqual(graph.select("full", event="schedule").returncode, 0, graph.stderr)
        labels = graph.labels("test-arm64")
        self.assertIn("//a:service_test", labels)
        self.assertIn("//a:independent_manual_test", labels)
        self.assertNotIn("//a:service_test_run", labels)
        self.assertNotIn("//a:service_test_service", labels)

    def test_a_rig_executable_is_no_test_run(self):
        # A test executable a rig_binaries collector holds is an input of the skill-scenario rig,
        # which runs its own -test.run selection: no route runs it whole, though it is manual, while
        # a manual test no collector holds is still selected.
        fixture = dict(GRAPH)
        fixture["//a:rig_binary"] = {"kind": "go_test", "tags": ["manual"]}
        fixture["//a:rig_test_binaries"] = {"kind": "rig_binaries", "binaries": ["//a:rig_binary"]}
        fixture["//a:independent_manual_test"] = {"kind": "sh_test", "tags": ["manual"]}
        graph = Graph(fixture)
        self.assertEqual(graph.select("full", event="schedule").returncode, 0, graph.stderr)
        placed = {label for job in JOBS for label in graph.labels(job)}
        self.assertNotIn("//a:rig_binary", placed)
        self.assertIn("//a:independent_manual_test", placed)

    def test_a_one_spec_change_keeps_full_browser_shards_for_the_group(self):
        full = [f"//packages/dispatch:e2e_full_shard_{i}" for i in range(1, 7)]
        fast = "//packages/dispatch:e2e_pull_request_shard_1"
        fixture = dict(GRAPH)
        for i, label in enumerate(full, 1):
            fixture[label] = {"kind": "sh_test", "tags": [
                "browser", "merge-group-placement", "e2e-lane:full", f"e2e-shard:{i}"]}
        fixture[fast] = {"kind": "sh_test", "tags": ["browser", "e2e-lane:pull-request", "e2e-shard:1"]}
        # The graph's reverse dependencies for the changed spec may include all shards.
        impacted = full + [fast]
        pr = Graph(fixture)
        self.assertEqual(pr.select("pull_request", impacted=impacted).returncode, 0, pr.stderr)
        self.assertEqual(pr.labels("test-browser"), [fast])
        group = Graph(fixture)
        self.assertEqual(group.select("group", impacted=impacted, event="merge_group").returncode, 0, group.stderr)
        self.assertTrue(set(impacted).issubset(group.labels("test-browser")))

    def test_group_routes_leave_out_merge_group_excluded_and_keep_slow(self):
        for event, ref in (("merge_group", "refs/heads/gh-readonly-queue/main/pr-1-abc"),
                           ("workflow_dispatch", "refs/heads/force-march/train")):
            graph = Graph()
            self.assertEqual(graph.select("group", impacted=EVERYTHING, event=event, ref=ref).returncode, 0, graph.stderr)
            self.assertSelected(graph, ARM + ["//a:slow_test"],
                                [l for l in X86 if l not in EXCLUDED] + ["//x:x86_slow_test"], BROWSER,
                                IMAGE)
            self.assertEqual(graph.selection()["route"], "group")

    def test_full_and_impacted_whole_graph_select_every_test(self):
        graph = Graph()
        self.assertEqual(graph.select("full", event="schedule", ref="refs/heads/main").returncode, 0, graph.stderr)
        self.assertSelected(graph, ARM + ["//a:slow_test"], X86 + ["//x:x86_slow_test"], BROWSER, IMAGE)
        self.assertIn("tests(//...)", graph.queries()[0])
        # impacted.sh's //... (the two commits could not be compared) is the whole graph too.
        whole = Graph()
        self.assertEqual(whole.select("pull_request", impacted=["//..."]).returncode, 0, whole.stderr)
        self.assertIn("tests(//...)", whole.queries()[0])
        self.assertSelected(whole, ARM, X86_PR, BROWSER, IMAGE)

    def test_manual_main_full_leaves_out_merge_group_excluded(self):
        graph = Graph()
        self.assertEqual(graph.select("full", event="workflow_dispatch", ref="refs/heads/main").returncode, 0,
                         graph.stderr)
        self.assertSelected(graph, ARM + ["//a:slow_test"],
                            [l for l in X86 if l not in EXCLUDED] + ["//x:x86_slow_test"], BROWSER, IMAGE)
        self.assertEqual(graph.selection()["route"], "full")

    def test_merge_group_placement_is_left_out_of_pull_requests_alone(self):
        for route, kwargs in (("pull_request", {"impacted": EVERYTHING}),
                              ("group", {"impacted": EVERYTHING, "event": "merge_group",
                                         "ref": "refs/heads/gh-readonly-queue/main/pr-1-abc"}),
                              ("full", {"event": "schedule", "ref": "refs/heads/main"}),
                              ("named", {"job": "test-x86_64", "event": "workflow_dispatch", "ref": "refs/heads/feature"}),
                              ("release", {"event": "workflow_dispatch", "ref": "refs/tags/v1"})):
            graph = Graph()
            self.assertEqual(graph.select(route, **kwargs).returncode, 0, graph.stderr)
            placed = set(graph.labels("test-x86_64")) & set(PLACED)
            release = {"//packages/dispatch:e2e_cross_build_previous",
                       "//packages/envoy/cmd/dispatch:dispatch_twobuild_newest_release_test"}
            want = {"pull_request": set(), "group": set(PLACED) - EXCLUDED, "release": release}.get(route, set(PLACED))
            self.assertEqual(placed, want, route)

    def test_a_graph_audit_is_left_out_of_every_route(self):
        audit = "//a:graph_audit_test"
        for route, kwargs in (("pull_request", {"impacted": EVERYTHING}),
                              ("group", {"impacted": EVERYTHING, "event": "merge_group",
                                         "ref": "refs/heads/gh-readonly-queue/main/pr-1-abc"}),
                              ("full", {"event": "schedule", "ref": "refs/heads/main"}),
                              ("named", {"job": "test-arm64", "event": "workflow_dispatch", "ref": "refs/heads/feature"})):
            graph = Graph()
            self.assertEqual(graph.select(route, **kwargs).returncode, 0, graph.stderr)
            self.assertNotIn(audit, [label for job in JOBS for label in graph.labels(job)], route)

    def test_shared_image_is_excluded_from_every_route(self):
        image = "//packages/envoy:smoke_image"
        control = "//x:ordinary_image_test"
        fixture = dict(GRAPH)
        fixture[image] = {"kind": "sh_test", "tags": ["x86_64", "release-comparison", "ci-shared-image"]}
        fixture[control] = {"kind": "sh_test", "tags": ["x86_64", "release-comparison"]}
        for route, kwargs, expect_control in (
            ("pull_request", {"impacted": [image, control]}, True),
            ("group", {"event": "merge_group"}, True),
            ("full", {"event": "schedule", "ref": "refs/heads/main"}, True),
            ("full", {"event": "workflow_dispatch", "ref": "refs/heads/main"}, True),
            ("release", {"event": "workflow_dispatch"}, True),
            ("named", {"job": "test-x86_64", "event": "workflow_dispatch"}, True),
            ("named", {"job": "test-arm64", "event": "workflow_dispatch"}, False),
            ("named", {"job": "test-browser", "event": "workflow_dispatch"}, False),
        ):
            with self.subTest(route=route, kwargs=kwargs):
                graph = Graph(graph=fixture)
                self.assertEqual(graph.select(route, **kwargs).returncode, 0, graph.stderr)
                selected = [label for job in JOBS for label in graph.labels(job)]
                self.assertNotIn(image, selected)
                self.assertEqual(control in selected, expect_control)

    def test_every_test_is_in_exactly_one_class_population(self):
        # Every test that is neither ci-inner nor graph-audit is in exactly one class population,
        # never two or none: the scheduled full run keeps every placement.
        graph = Graph()
        self.assertEqual(graph.select("full", event="schedule", ref="refs/heads/main").returncode, 0, graph.stderr)
        placed = [label for job in JOBS for label in graph.labels(job)]
        left_out = {"ci-inner", "graph-audit"}
        tests = sorted(label for label, rule in GRAPH.items() if rule["kind"].endswith("_test")
                       and not left_out & set(rule.get("tags", [])))
        self.assertEqual(sorted(placed), tests)
        self.assertEqual(len(placed), len(set(placed)))

    def test_a_group_requests_every_required_test_the_change_does_not_reach(self):
        # Root R6: a merge group and the train request every required test, and Bazel's test cache
        # answers the ones the change did not touch. An impacted set that reaches one test narrows
        # nothing, and the route needs none.
        for event, ref in (("merge_group", "refs/heads/gh-readonly-queue/main/pr-1-abc"),
                           ("workflow_dispatch", "refs/heads/force-march/train")):
            for impacted in (["//a:arm_test"], None):
                graph = Graph()
                self.assertEqual(graph.select("group", impacted=impacted, event=event, ref=ref).returncode, 0, graph.stderr)
                self.assertIn("tests(//...)", graph.queries()[0], (event, impacted))
                self.assertSelected(graph, ARM + ["//a:slow_test"],
                                    [l for l in X86 if l not in EXCLUDED] + ["//x:x86_slow_test"], BROWSER,
                                    IMAGE)

    def test_a_change_to_what_the_run_executes_selects_the_tests_no_merge_group_runs(self):
        # A change that touches a file a run of ci.yaml executes selects, on a pull request, the
        # tests the graph says it reaches and the tests tagged merge-group-excluded, which no merge
        # group runs (e2e_ask_card here, and dispatch_twobuild_newest_release_test, which the
        # pull-request route then leaves out as merge-group-placement): the merge group runs every
        # other test under the change's own ci.yaml. No other test: not the unreached x86_64, browser
        # and image tests, which the rule selected before.
        ask_card = "//packages/dispatch:e2e_ask_card"
        newest = "//packages/envoy/cmd/dispatch:dispatch_twobuild_newest_release_test"
        for path in [*EXECUTED, *EXECUTION_DATA]:
            graph = Graph()
            graph.change(path)
            self.assertEqual(graph.select("pull_request", impacted=["//a:arm_test"]).returncode, 0, graph.stderr)
            self.assertTrue(any(query.startswith("let t = tests(//...) in") for query in graph.queries()), path)
            population = next(query for query in graph.queries() if query.startswith("let t = tests(set("))
            self.assertTrue(population.startswith(f'let t = tests(set("//a:arm_test" "{ask_card}" "{newest}"))'),
                            population)
            self.assertIn(path, graph.stderr, path)
            self.assertIn(f"2 of them not reached already: {ask_card}, {newest}", graph.stderr, path)
            self.assertSelected(graph, ["//a:arm_test"], [ask_card], [])
        # Such a test that the change reaches anyway is selected once, and added by nothing.
        reached = Graph()
        reached.change(".github/scripts/ci-leg.sh")
        self.assertEqual(reached.select("pull_request", impacted=["//a:arm_test", ask_card]).returncode, 0,
                         reached.stderr)
        self.assertSelected(reached, ["//a:arm_test"], [ask_card], [])
        self.assertIn(f"1 of them not reached already: {newest}", reached.stderr)
        # The added tests are no answer of bazel-diff's: a change to what the run executes whose
        # impacted targets hold no test is still UNKNOWN and refused, as any other change is.
        blind = Graph()
        blind.change(".github/scripts/ci-leg.sh")
        result = blind.select("pull_request", impacted=["//a:lib"])
        self.assertEqual(result.returncode, 1, blind.stderr)
        self.assertIn("::error::UNKNOWN: the change touches 1 file(s) (.github/scripts/ci-leg.sh) and the impacted",
                      blind.stderr)
        self.assertFalse((blind.out / "selection.json").exists())
        # Any other file reaches only the targets the graph says it reaches: a script named in a
        # comment alone, a script's test, and another workflow with its own script.
        for path in NOT_EXECUTED:
            graph = Graph()
            graph.change(path)
            self.assertEqual(graph.select("pull_request", impacted=["//a:arm_test"]).returncode, 0, graph.stderr)
            self.assertSelected(graph, ["//a:arm_test"], [], [])
            self.assertFalse(any(query.startswith("let t = tests(//...) in") for query in graph.queries()), path)
            self.assertNotIn("what a run of ci.yaml executes", graph.stderr, path)
        # No change at all widens nothing either.
        unchanged = Graph()
        self.assertEqual(unchanged.select("pull_request", impacted=["//a:arm_test"]).returncode, 0, unchanged.stderr)
        self.assertSelected(unchanged, ["//a:arm_test"], [], [])
        missing = Graph()
        self.assertEqual(missing.run(["select", "--route", "pull_request", "--impacted", str(missing.tmp / "x"),
                                      "--out", str(missing.out)]).returncode, 1)
        self.assertIn("pass --impacted and --base", missing.stderr)

    def test_a_change_to_what_the_run_executes_selects_the_readers_of_pull_request_values(self):
        # A test that reads a value a pull-request leg alone gives it (targets.py's
        # PULL_REQUEST_VALUES: the fuzz and kept-property counts, the registry mode, the change
        # base), in its own env_inherit or through a wrapper's inner, runs in a merge group with the
        # group's value: a change to what the run executes selects it on the pull request, the one
        # run before main with the pull request's value. A variable whose name only starts as one
        # of them is no such value, and a change to any other file selects none of them.
        ask_card = "//packages/dispatch:e2e_ask_card"
        fixture = dict(GRAPH)
        fixture["//d:fuzz_test"] = {"kind": "go_test", "tags": ["x86_64"], "env_inherit": ["LEGION_RUN_FUZZ_ITERS"]}
        fixture["//d:kept_test"] = {"kind": "sh_test", "tags": ["x86_64", "deadline:1800"],
                                    "data": ["//d:kept_test_inner"]}
        fixture["//d:kept_test_inner"] = {"kind": "go_test", "tags": ["ci-inner", "manual"],
                                          "env_inherit": ["LEGION_KEPT_PROPERTY_RUNS"]}
        fixture["//d:registry_test"] = {"kind": "go_test", "env_inherit": ["REGISTRY_MODE", "REGISTRY_HEAD_SHA"]}
        fixture["//d:base_test"] = {"kind": "sh_test", "env_inherit": ["LEGION_BASE_SHA"]}
        fixture["//d:near_test"] = {"kind": "go_test", "env_inherit": ["REGISTRY_MODE_NAME", "LEGION_BASE"]}
        graph = Graph(fixture)
        graph.change(".github/workflows/ci.yaml")
        self.assertEqual(graph.select("pull_request", impacted=["//a:arm_test"]).returncode, 0, graph.stderr)
        self.assertSelected(graph, ["//a:arm_test", "//d:base_test", "//d:registry_test"],
                            [ask_card, "//d:fuzz_test", "//d:kept_test"], [])
        self.assertIn("6 of them not reached already: //d:base_test, //d:fuzz_test, //d:kept_test, //d:registry_test, "
                      f"{ask_card}, //packages/envoy/cmd/dispatch:dispatch_twobuild_newest_release_test", graph.stderr)
        other = Graph(fixture)
        other.change("a/a_test.go")
        self.assertEqual(other.select("pull_request", impacted=["//a:arm_test"]).returncode, 0, other.stderr)
        self.assertSelected(other, ["//a:arm_test"], [], [])

    def test_a_change_to_an_option_line_of_bazelrc_selects_every_test(self):
        # .bazelrc sets the options of every Bazel command and no test's data holds it, so the graph
        # reaches no test from it: a change that adds, removes or edits a line setting an option
        # selects every test on a pull request, and one to a comment or a blank line alone does not.
        for text in ("test --test_env=EXAMPLE=1\n", "  build --jobs=8  # a trailing comment\n"):
            graph = Graph()
            graph.change(".bazelrc", text)
            self.assertEqual(graph.select("pull_request", impacted=["//a:arm_test"]).returncode, 0, graph.stderr)
            self.assertIn("tests(//...)", graph.queries()[0], text)
            self.assertIn("an option line of .bazelrc", graph.stderr, text)
            self.assertSelected(graph, ARM, X86_PR, BROWSER, IMAGE)
        removed = Graph()
        (removed.root / ".bazelrc").write_text("# the options of every Bazel command\n")
        git("commit", "-q", "-am", "remove the option", cwd=removed.root)
        self.assertEqual(removed.select("pull_request", impacted=["//a:arm_test"]).returncode, 0, removed.stderr)
        self.assertSelected(removed, ARM, X86_PR, BROWSER, IMAGE)
        for text in ("# another comment\n", "\n", "   \n"):
            graph = Graph()
            graph.change(".bazelrc", text)
            self.assertEqual(graph.select("pull_request", impacted=["//a:arm_test"]).returncode, 0, graph.stderr)
            self.assertSelected(graph, ["//a:arm_test"], [], [])
            self.assertNotIn("every test is selected", graph.stderr, repr(text))

    def test_the_imported_rc_files_select_as_the_one_file_did(self):
        # The checkout's .bazelrc imports one rc file a concern from bazel/rc/. Over those files, as
        # the checkout holds them ("split"), and over one .bazelrc that holds each imported file's
        # text in its import's place ("one", the layout before the split): an edit of any option
        # line widens a pull request's selection in both, a change to no rc file widens it in
        # neither, and so does a comment added to every rc file at once, though the split diff then
        # holds several files' headers. targets.py's bazelrc_options_changed answers each line; a
        # whole select runs once for each imported file.
        checkout = HERE.parents[2]
        imported = sorted(path.relative_to(checkout).as_posix() for path in (checkout / "bazel/rc").glob("*.bazelrc"))
        self.assertTrue(imported, "the checkout imports no rc file from bazel/rc/")
        split = {path: (checkout / path).read_text().splitlines(keepends=True) for path in [".bazelrc", *imported]}
        one, origin = [], []
        for number, line in enumerate(split[".bazelrc"]):
            if line.startswith("import %workspace%/"):
                path = line.split("%workspace%/", 1)[1].strip()
                one += split[path]
                origin += [(path, index) for index in range(len(split[path]))]
            else:
                one.append(line)
                origin.append((".bazelrc", number))
        self.assertEqual(sorted({path for path, _ in origin} - {".bazelrc"}), imported)
        spec = importlib.util.spec_from_file_location("targets", TARGETS)
        targets = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(targets)
        graphs = {}
        for layout, files in (("split", split), ("one", {".bazelrc": one})):
            graph = Graph()
            for path, lines in files.items():
                (graph.root / path).parent.mkdir(parents=True, exist_ok=True)
                (graph.root / path).write_text("".join(lines))
            git("add", ".", cwd=graph.root)
            git("commit", "-q", "-m", f"the checkout's rc files, {layout}", cwd=graph.root)
            graph.base = git("rev-parse", "HEAD", cwd=graph.root)
            graphs[layout] = graph

        def commit(layout, edits):
            graph = graphs[layout]
            git("reset", "-q", "--hard", graph.base, cwd=graph.root)
            for path, lines in edits.items():
                (graph.root / path).write_text("".join(lines))
            (graph.root / "a.txt").write_text("change\n")
            git("add", ".", cwd=graph.root)
            git("commit", "-q", "-m", "change", cwd=graph.root)
            return graph

        def changed(layout, edits):
            graph = commit(layout, edits)
            here = os.getcwd()
            os.chdir(graph.root)
            try:
                return targets.bazelrc_options_changed(graph.base)
            finally:
                os.chdir(here)

        def select(edits):
            graph = commit("split", edits)
            self.assertEqual(graph.select("pull_request", impacted=["//a:arm_test"]).returncode, 0, graph.stderr)
            return graph

        def edited(lines, index):
            return lines[:index] + [lines[index].rstrip("\n") + "_edited\n"] + lines[index + 1:]

        self.assertEqual((changed("split", {}), changed("one", {})), (False, False))
        graph = select({})
        self.assertSelected(graph, ["//a:arm_test"], [], [])
        self.assertNotIn("every test is selected", graph.stderr)
        options = 0
        for path in imported:
            first = True
            for index, line in enumerate(split[path]):
                if not line.strip() or line.lstrip().startswith("#"):
                    continue
                options += 1
                where = f"{path}:{index + 1}"
                self.assertTrue(changed("split", {path: edited(split[path], index)}), where)
                self.assertTrue(changed("one", {".bazelrc": edited(one, origin.index((path, index)))}), where)
                if first:
                    first = False
                    graph = select({path: edited(split[path], index)})
                    self.assertIn("an option line of .bazelrc", graph.stderr, where)
                    self.assertSelected(graph, ARM, X86_PR, BROWSER, IMAGE)
        self.assertEqual(options, sum(1 for line in one if line.strip() and not line.lstrip().startswith("#")))
        comments = {path: lines + ["# another comment\n"] for path, lines in split.items()}
        self.assertEqual((changed("split", comments), changed("one", {".bazelrc": one + ["# another comment\n"]})),
                         (False, False))
        graph = select(comments)
        self.assertSelected(graph, ["//a:arm_test"], [], [])
        self.assertNotIn("every test is selected", graph.stderr)

    def test_named_takes_the_whole_class_of_its_job(self):
        graph = Graph()
        result = graph.select("named", job="test-x86_64", event="workflow_dispatch", ref="refs/heads/feature")
        self.assertEqual(result.returncode, 0, graph.stderr)
        self.assertSelected(graph, [], X86 + ["//x:x86_slow_test"], [], IMAGE)
        unknown = Graph()
        self.assertEqual(unknown.select("named", job="lint").returncode, 1)
        self.assertIn("no job a dispatch can name", unknown.stderr)

    def test_release_selects_exactly_the_release_comparison_set(self):
        graph = Graph()
        self.assertEqual(graph.select("release", event="workflow_dispatch", ref="refs/tags/v1").returncode, 0, graph.stderr)
        self.assertSelected(graph, [], ["//packages/dispatch:e2e_cross_build_previous",
                                        "//packages/envoy/cmd/dispatch:dispatch_twobuild_newest_release_test"], [])
        wrong = dict(GRAPH)
        wrong["//a:arm_test"] = {"kind": "go_test", "tags": ["release-comparison"]}
        refused = Graph(wrong)
        self.assertEqual(refused.select("release", event="workflow_dispatch").returncode, 1)
        self.assertIn("//a:arm_test is tagged release-comparison and runs in the arm64 class", refused.stderr)

    def test_refusals_and_missing_impacted(self):
        graph = Graph()
        self.assertEqual(graph.select("pull_request").returncode, 1)
        self.assertIn("pass --impacted", graph.stderr)
        self.assertEqual(graph.select("train").returncode, 1)
        self.assertIn("route 'train' is none of", graph.stderr)


# Targets job 153098762465's query stderr, word for word (its log lines 745-747): the data walk's
# set(...) query, run without --keep_going, named the first of delivery_test's five deleted data
# labels and no rule, and exited 7.
REAL_DATA_WALK_STDERR = (
    "INFO: Invocation ID: 248d70dc-8958-4326-8c4a-8e4ab16e846e\n"
    "Loading: 0 packages loaded\n"
    "ERROR: no such target '//packages/envoy/internal/dispatch/githubapp:testdata/compare-ahead.json': target "
    "'testdata/compare-ahead.json' not declared in package 'packages/envoy/internal/dispatch/githubapp' defined by "
    "/home/runner/work/legion/legion/packages/envoy/internal/dispatch/githubapp/BUILD.bazel\n")
# delivery_test's data at b1308d64, the head of that job (delivery/BUILD.bazel lines 265-269): the
# five labels the change had deleted.
REAL_DELETED = [f"//packages/envoy/internal/dispatch/githubapp:testdata/compare-{name}.json"
                for name in ("ahead", "behind", "diverged", "identical", "not-available")]


class QueryFailures(unittest.TestCase):
    """A failed bazel query refuses with what broke it, not only its exit status. Every query runs
    with --keep_going, so Bazel names every missing label at once, and its partial result (exit 3)
    is refused."""

    def error_line(self, graph):
        return next(line for line in graph.stderr.splitlines() if line.startswith("::error::"))

    def module(self):
        spec = importlib.util.spec_from_file_location("targets", TARGETS)
        targets = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(targets)
        return targets

    def refusal(self, graph, call, **env):
        """The refusal text of call(targets), run against graph's stand-in bazel with env added."""
        targets = self.module()
        saved = dict(os.environ)
        os.environ.update({key: graph.env()[key] for key in ("BAZEL", "FAKE_GRAPH", "FAKE_LOG")}, **env)
        try:
            with self.assertRaises(targets.Refusal) as refused:
                call(targets)
        finally:
            os.environ.clear()
            os.environ.update(saved)
        return str(refused.exception)

    def test_every_deleted_data_label_is_named_with_the_rule_that_lists_it(self):
        # A planted case of job 153098762465: delivery_test's data lists two labels a change
        # deleted. The selection query passes; the data walk's set(...) query fails. --keep_going
        # makes Bazel name both labels, not only the first, and the refusal adds the rule whose data
        # lists each, which Bazel does not name, and refuses the partial result.
        fixture = dict(GRAPH)
        gone = ["//gone:fixture_a", "//gone:fixture_b"]
        fixture["//p:delivery_test"] = {"kind": "go_test", "data": gone, "missing_data": gone}
        graph = Graph(fixture)
        result = graph.select("pull_request", impacted=["//p:delivery_test", "//a:arm_test"])
        self.assertEqual(result.returncode, 1, graph.stderr)
        line = self.error_line(graph)
        self.assertIn("bazel query exited 3 on set(", line)
        for label in gone:
            self.assertIn(f"no such target '{label}'", line)
            self.assertIn(f"; //p:delivery_test lists {label} in its data", line)
        self.assertIn("Bazel's result is partial, so it is refused", line)
        # The control: the same test whose data the graph holds selects.
        fixture["//p:delivery_test"] = {"kind": "go_test", "data": gone}
        control = Graph(fixture)
        self.assertEqual(control.select("pull_request", impacted=["//p:delivery_test", "//a:arm_test"]).returncode, 0,
                         control.stderr)

    def test_a_deleted_label_a_filegroup_lists_in_its_srcs_is_named_as_its_srcs(self):
        # The walk follows a filegroup's srcs as its data, so a deleted label one lists there
        # fails the walk's set(...) query too; the refusal says where the filegroup lists it.
        fixture = dict(GRAPH)
        gone = "//gone:fixture_c"
        fixture["//p:inputs"] = {"kind": "filegroup", "srcs": [gone], "missing_data": [gone]}
        fixture["//p:delivery_test"] = {"kind": "go_test", "data": ["//p:inputs"]}
        graph = Graph(fixture)
        result = graph.select("pull_request", impacted=["//p:delivery_test", "//a:arm_test"])
        self.assertEqual(result.returncode, 1, graph.stderr)
        line = self.error_line(graph)
        self.assertIn(f"no such target '{gone}'", line)
        self.assertIn(f"; //p:inputs lists {gone} in its data or srcs", line)
        self.assertNotIn("//p:delivery_test lists", line)

    def test_the_real_jobs_stderr_names_the_rule_that_lists_the_label(self):
        # Job 153098762465's stderr, replayed through the data walk over delivery_test's data at
        # b1308d64: the refusal names the label Bazel named and delivery_test, which Bazel did not.
        graph = Graph()
        stderr = Path(f"{graph.log}.stderr")
        stderr.write_text(REAL_DATA_WALK_STDERR)
        test = "//packages/envoy/internal/dispatch/delivery:delivery_test"
        rules = {test: {"kind": "go_test", "tags": [], "data": REAL_DELETED + ["//packages/envoy/scripts:fixtures/github/push.json"]}}
        message = self.refusal(graph, lambda targets: targets.data_reach([test], rules),
                               FAKE_STDERR=str(stderr), FAKE_EXIT="7")
        self.assertIn(f"no such target '{REAL_DELETED[0]}'", message)
        self.assertTrue(message.endswith(f"; {test} lists {REAL_DELETED[0]} in its data"), message)
        self.assertNotIn("names no missing label", message)

    def test_a_package_that_fails_to_load_is_named(self):
        # Bazel names the package and the BUILD line, not a label; its closing summary is dropped.
        fixture = dict(GRAPH)
        fixture["//broken:lib"] = {"kind": "go_library", "breaks_graph": True}
        graph = Graph(fixture)
        self.assertEqual(graph.select("pull_request", impacted=["//a:arm_test", "//x:x86_test"]).returncode, 1,
                         graph.stderr)
        line = self.error_line(graph)
        self.assertIn("ERROR: /work/broken/BUILD.bazel:3:1: name 'oops' is not defined; "
                      "ERROR: error loading package 'broken': Package 'broken' contains errors", line)
        self.assertNotIn("transitive closure", line)
        self.assertIn("Bazel's result is partial, so it is refused", line)
        self.assertEqual(len(graph.queries()), 1)

    def test_a_failure_that_names_nothing_says_so(self):
        # Bazel prints only its closing summary: the refusal carries it and says no label is named.
        fixture = dict(GRAPH)
        fixture["//p:broken_test"] = {"kind": "go_test", "silent_failure": True}
        graph = Graph(fixture)
        self.assertEqual(graph.select("group", event="merge_group").returncode, 1, graph.stderr)
        line = self.error_line(graph)
        self.assertIn('ERROR: Evaluation of query "deps(//...)" failed: errors were encountered while computing '
                      "transitive closure", line)
        self.assertIn("Bazel's stderr names no missing label", line)
        self.assertIn("bazel query exited 3 on", line)

    def test_a_fault_bazel_handled_names_its_label(self):
        # Under --keep_going, Bazel 8.9.0 reports a fault it handled as `ERROR: Evaluation of query
        # "<subexpression>" failed: <fault>`: here a test_suite and a rig_binaries rule listing
        # deleted targets, the two lines a real Bazel 8.9.0 printed for the selection query (the
        # deep review of 2b6510ed). Both name their label and are kept; the closer that names
        # nothing is dropped.
        graph = Graph()
        stderr = Path(f"{graph.log}.stderr")
        stderr.write_text(
            "WARNING: --keep_going specified, ignoring errors. Results may be inaccurate\n"
            "ERROR: Evaluation of query \"tests(//...)\" failed: couldn't expand 'tests' attribute of test_suite "
            "//suite:suite: no such target '//gone:suite_gone_test': target 'suite_gone_test' not declared in package "
            "'gone' defined by /work/gone/BUILD.bazel\n"
            "ERROR: Evaluation of query \"labels('binaries', kind('^rig_binaries rule$', //...))\" failed: in 'binaries' "
            "of rule //rig:rig: no such target '//gone:rig_gone': target 'rig_gone' not declared in package 'gone' "
            "defined by /work/gone/BUILD.bazel\n"
            "ERROR: Evaluation of query \"deps(//...)\" failed: errors were encountered while computing transitive closure\n")
        message = self.refusal(graph, lambda targets: targets.population(None), FAKE_STDERR=str(stderr), FAKE_EXIT="3")
        self.assertIn("couldn't expand 'tests' attribute of test_suite //suite:suite: no such target "
                      "'//gone:suite_gone_test'", message)
        self.assertIn("in 'binaries' of rule //rig:rig: no such target '//gone:rig_gone'", message)
        self.assertNotIn("transitive closure", message)
        self.assertNotIn("names no missing label", message)
        self.assertIn("Bazel's result is partial, so it is refused", message)

    def test_the_tool_dependency_query_names_its_missing_label(self):
        # The CI tools' dependencies run through the same --keep_going query and refusal: a tool
        # label the graph does not hold is named, and Bazel's stderr goes to the log.
        graph = Graph()
        execution = Path(f"{graph.log}.execution.json")
        execution.write_text(json.dumps({"Files": EXECUTED, "Data": [], "Tools": ["//gone:tool", "//a:lib"]}))
        message = self.refusal(graph, lambda targets: targets.execution_inputs(execution))
        self.assertTrue(message.startswith("cannot read CI tool dependencies: bazel query exited 3 on "
                                           'kind("source file", deps(set("//a:lib" "//gone:tool")))'), message)
        self.assertIn("ERROR: Skipping '//gone:tool': no such target '//gone:tool'", message)
        self.assertIn("Bazel's result is partial, so it is refused", message)
        # The control: the tool the graph holds is read, and its path joins the inputs.
        execution.write_text(json.dumps({"Files": EXECUTED, "Data": [], "Tools": ["//a:lib"]}))
        saved = dict(os.environ)
        os.environ.update({key: graph.env()[key] for key in ("BAZEL", "FAKE_GRAPH", "FAKE_LOG")})
        try:
            self.assertIn("a/lib", self.module().execution_inputs(execution))
        finally:
            os.environ.clear()
            os.environ.update(saved)

    def test_bazels_continuation_lines_join_the_line_before(self):
        # Targets job 152127360538: a deleted package's message breaks before the rule that names it.
        stderr = ("Loading: 1 packages loaded\n"
                  "ERROR: /__w/legion/legion/BUILD.bazel:466:10: no such package '.github/actions/bazel-test': BUILD file "
                  "not found in any of the following directories. Add a BUILD file to a directory to mark it as a package.\n"
                  " - .github/actions/bazel-test and referenced by '//:dispatch_browser_runtime_inputs'\n"
                  "ERROR: /__w/legion/legion/BUILD.bazel:466:10: no such package '.github/actions/bazel-test': BUILD file "
                  "not found in any of the following directories. Add a BUILD file to a directory to mark it as a package.\n"
                  " - .github/actions/bazel-test and referenced by '//:dispatch_browser_runtime_inputs'\n"
                  "ERROR: Evaluation of query \"deps(//...)\" failed: errors were encountered while computing transitive closure\n")
        lines = self.module().error_lines(stderr)
        self.assertEqual(len(lines), 1, lines)
        self.assertTrue(lines[0].startswith("ERROR: /__w/legion/legion/BUILD.bazel:466:10: no such package"), lines)
        self.assertTrue(lines[0].endswith(
            "mark it as a package. - .github/actions/bazel-test and referenced by '//:dispatch_browser_runtime_inputs'"), lines)

    def test_a_starlark_traceback_keeps_its_message(self):
        # A macro's fail(): Starlark indents the frames and closes the traceback at column 0 with
        # `Error in fail: <message>` (EvalException.formatCallStack), which joins its ERROR line.
        stderr = ("ERROR: /work/foo/BUILD.bazel:3:9: Traceback (most recent call last):\n"
                  "\tFile \"/work/foo/BUILD.bazel\", line 3, column 9, in <toplevel>\n\t\tmy_macro(name = \"x\")\n"
                  "\tFile \"/work/tools/m.bzl\", line 2, column 9, in my_macro\n\t\tfail(msg)\n"
                  "Error in fail: //tools:m.bzl: 'deps' must name a go_library, not //foo:data\n"
                  "ERROR: error loading package 'foo': Package 'foo' contains errors\n"
                  "Error: a line closing no traceback stays out\n")
        lines = self.module().error_lines(stderr)
        self.assertEqual(len(lines), 2, lines)
        self.assertTrue(lines[0].startswith("ERROR: /work/foo/BUILD.bazel:3:9: Traceback (most recent call last):"), lines)
        self.assertTrue(lines[0].endswith("fail(msg) Error in fail: //tools:m.bzl: 'deps' must name a go_library, "
                                          "not //foo:data"), lines)
        self.assertEqual(lines[1], "ERROR: error loading package 'foo': Package 'foo' contains errors")


class Browser(unittest.TestCase):
    def test_expected_rows_from_the_identity_tags(self):
        graph = Graph()
        self.assertEqual(graph.select("full", event="schedule", ref="refs/heads/main").returncode, 0, graph.stderr)
        expected = json.loads((graph.out / "browser-expected.json").read_text())
        self.assertEqual(expected, {"targets": [
            {"label": "//packages/dispatch:e2e_chromium_bus", "project": "chromium-bus"},
            {"label": "//packages/dispatch:e2e_full_shard_1", "lane": "full", "shard": 1}]})
        # A named dispatch of another job expects no browser row.
        other = Graph()
        self.assertEqual(other.select("named", job="test-arm64", event="workflow_dispatch").returncode, 0)
        self.assertEqual(json.loads((other.out / "browser-expected.json").read_text()), {"targets": []})

    def test_a_browser_test_without_one_identity_refuses(self):
        for tags in (["browser"], ["browser", "e2e-lane:full"], ["browser", "e2e-project:a", "e2e-lane:full", "e2e-shard:2"],
                     ["browser", "e2e-project:a", "e2e-project:b"], ["browser", "e2e-lane:full", "e2e-shard:x"]):
            graph_data = dict(GRAPH)
            graph_data["//packages/dispatch:e2e_full_shard_1"] = {"kind": "sh_test", "tags": tags}
            graph = Graph(graph_data)
            self.assertEqual(graph.select("full", event="schedule").returncode, 1, tags)
            self.assertIn("browser test //packages/dispatch:e2e_full_shard_1 carries no single identity", graph.stderr)


class Partition(unittest.TestCase):
    def test_bootstrap_deals_the_sorted_labels_in_turn(self):
        # 45 tests at the default 60 s, each holding a quarter of the runner, hold 675 s of it on one
        # leg, past LEG_SECONDS, so two legs, dealt in turn: 345 s and 330 s.
        labels = [f"//extra:test_{n:02d}" for n in range(45)]
        graph = Graph(graph={label: {"kind": "sh_test"} for label in labels})
        self.assertEqual(graph.select("full", event="schedule", ref="refs/heads/main").returncode, 0, graph.stderr)
        legs = graph.selection()["legs"]["test-arm64"]
        self.assertEqual([legs[str(n)]["labels"] for n in range(1, 3)], [labels[0::2], labels[1::2]])
        self.assertEqual(graph.leg_numbers(), {"test-arm64": [1, 2], "test-x86_64": [1], "test-browser": [1]})
        for job, numbers in graph.leg_numbers().items():
            self.assertEqual(set(graph.selection()["legs"][job]), {str(n) for n in numbers})
            for n in numbers:
                part = (graph.out / f"parts/{job}-{n}.txt").read_text().splitlines()
                self.assertEqual(part, graph.selection()["legs"][job][str(n)]["labels"])
        self.assertIn("dealt in turn", graph.stderr)
        self.assertIn("//extra:test_00", graph.stderr)
        self.assertIn("no table", graph.stderr)
        for leg in legs.values():
            self.assertEqual(leg["predicted_test_seconds"], 60 * len(leg["labels"]) / 4)

    def table(self, **overrides):
        rows = {label: {"uncached_seconds": 10} for label in EVERYTHING}
        rows.update(overrides)
        return {"targets": rows, "limits": {"test-arm64": {"ordinary_minutes": 40, "pair_minutes": 70, "setup_minutes": 10}}}

    def test_a_selection_that_fits_one_leg_takes_one(self):
        # The fixture's arm64 tests each hold one CPU; the longest, 500 s, outlasts the others run
        # four at a time beside it, so one leg ends with it, within LEG_SECONDS.
        table = self.table(**{"//a:api_test": {"uncached_seconds": 500}, "//a:arm2_test": {"uncached_seconds": 300},
                              "//a:arm_test": {"uncached_seconds": 250}, "//b:wrapped_test": {"uncached_seconds": 100},
                              "//.github/scripts:disk_watch_test": {"uncached_seconds": 90}, "//a:slow_test": {"uncached_seconds": 60}})
        graph = Graph(table=table)
        self.assertEqual(graph.select("full", event="schedule", ref="refs/heads/main").returncode, 0, graph.stderr)
        legs = graph.selection()["legs"]["test-arm64"]
        self.assertEqual(list(legs), ["1"])
        self.assertEqual(legs["1"]["predicted_test_seconds"], 500)
        self.assertIn("packed by", graph.stderr)

    def test_exclusive_tests_that_overrun_a_leg_together_spread_and_short_tests_fill_in(self):
        # Three exclusive tests run one after another on their leg, and any two take 700 s or more,
        # past LEG_SECONDS: three legs, the longest first. The four 100 s tests run at once before
        # the exclusive test of the leg they lengthen least: //p:c_test's, 400 s.
        exclusive = {"//p:a_test": 500, "//p:b_test": 400, "//p:c_test": 300}
        light = [f"//p:light_{n}_test" for n in range(4)]
        fixture = {label: {"kind": "sh_test", "tags": ["exclusive"]} for label in exclusive}
        fixture.update({label: {"kind": "sh_test"} for label in light})
        rows = {label: {"uncached_seconds": seconds} for label, seconds in exclusive.items()}
        rows.update({label: {"uncached_seconds": 100} for label in light})
        graph = Graph(graph=fixture, table={"targets": rows})
        self.assertEqual(graph.select("group", event="merge_group").returncode, 0, graph.stderr)
        legs = graph.selection()["legs"]["test-arm64"]
        self.assertEqual([legs[str(n)]["labels"] for n in range(1, 4)],
                         [["//p:a_test"], ["//p:b_test"], ["//p:c_test"] + light])
        self.assertEqual([legs[str(n)]["predicted_test_seconds"] for n in range(1, 4)], [500, 400, 400])

    def test_short_tests_run_beside_a_test_longer_than_a_leg(self):
        # A 900 s test and twelve 100 s tests: the twelve run three at a time beside it, so one leg
        # ends with the long test, and a second leg would end no sooner.
        labels = [f"//extra:test_{n:02d}" for n in range(13)]
        fixture = {label: {"kind": "sh_test"} for label in labels}
        rows = {label: {"uncached_seconds": 900 if n == 0 else 100} for n, label in enumerate(labels)}
        graph = Graph(graph=fixture, table={"targets": rows})
        self.assertEqual(graph.select("group", event="merge_group").returncode, 0, graph.stderr)
        legs = graph.selection()["legs"]["test-arm64"]
        self.assertEqual(list(legs), ["1"])
        self.assertEqual(legs["1"]["labels"], labels)
        self.assertEqual(legs["1"]["predicted_test_seconds"], 900)

    def test_a_count_that_overruns_hides_no_smaller_count_that_fits(self):
        # A count that fits does not make the next one fit: a leg may run as long as its own
        # longest test, so repacking moves short tests off the long test's leg onto a leg that then
        # overruns. These three fit on 1 and 3 legs and not on 2, and one leg is the answer: the
        # 900 s test runs the leg, and the two that hold the whole runner (350 + 300 s) fit inside its
        # time beside its quarter (225 s). On two legs those two share a leg and hold it 650 s, past
        # LEG_SECONDS. A search that bisects, or stops at the first count that fits from the top,
        # gives 3 legs and two more setups.
        fixture = {"//probe:long_test": {"kind": "sh_test"},
                   "//probe:wide_test": {"kind": "sh_test", "tags": ["cpu:4"]},
                   "//probe:narrow_test": {"kind": "sh_test", "tags": ["cpu:4"]}}
        rows = {"//probe:long_test": {"uncached_seconds": 900}, "//probe:wide_test": {"uncached_seconds": 350},
                "//probe:narrow_test": {"uncached_seconds": 300}}
        graph = Graph(graph=fixture, table={"targets": rows})
        self.assertEqual(graph.select("group", event="merge_group").returncode, 0, graph.stderr)
        legs = graph.selection()["legs"]["test-arm64"]
        self.assertEqual({n: entry["predicted_test_seconds"] for n, entry in legs.items()}, {"1": 900})
        self.assertEqual(legs["1"]["labels"], sorted(rows))

    def test_a_ceiling_that_overruns_hides_no_smaller_count_that_fits(self):
        # The same three tests where the class may take two legs: two overruns, and one fits. A
        # search that takes the ceiling once the ceiling overruns gives two legs, each with its own
        # setup, and the same 900 s slowest leg.
        import packing
        times = {"//probe:long_test": 900.0, "//probe:wide_test": 350.0, "//probe:narrow_test": 300.0}
        held = {"//probe:long_test": (1.0, 100.0), "//probe:wide_test": (4.0, 100.0),
                "//probe:narrow_test": (4.0, 100.0)}
        self.assertEqual([round(seconds) for seconds in packing.pack(times, held, set(), 2)[1]], [900, 650])
        parts, predicted = packing.partition(times, held, set(), 2)
        self.assertEqual((len(parts), [round(seconds) for seconds in predicted]), (1, [900]))

    def test_tests_that_hold_the_whole_runner_spread_across_the_legs(self):
        # Two exclusive tests, one cpu:4 test and one test whose memory reservation fills Bazel's
        # budget each hold the whole runner for their 300 s; twelve one-CPU tests of 200 s hold a
        # quarter of it each, 600 s in all. 1,800 s of runner time over LEG_SECONDS: three legs. The
        # cpu:4 and memory tests share one (600 s), and each exclusive test takes one with six short
        # tests, which run before it (300 + 300 s).
        whole = {"//w:exclusive_a_test": ["exclusive"], "//w:exclusive_b_test": ["exclusive"],
                 "//w:cpu_test": ["cpu:4"], "//w:memory_test": ["resources:memory:8000"]}
        light = [f"//l:light_{n:02d}_test" for n in range(12)]
        fixture = {label: {"kind": "sh_test", "tags": tags} for label, tags in whole.items()}
        fixture.update({label: {"kind": "sh_test"} for label in light})
        rows = {label: {"uncached_seconds": 300} for label in whole}
        rows.update({label: {"uncached_seconds": 200} for label in light})
        graph = Graph(graph=fixture, table={"targets": rows})
        self.assertEqual(graph.select("group", event="merge_group").returncode, 0, graph.stderr)
        legs = graph.selection()["legs"]["test-arm64"]
        self.assertEqual({n: (entry["labels"], entry["predicted_test_seconds"]) for n, entry in legs.items()},
                         {"1": (["//w:cpu_test", "//w:memory_test"], 600),
                          "2": (light[0::2] + ["//w:exclusive_a_test"], 600),
                          "3": (light[1::2] + ["//w:exclusive_b_test"], 600)})

    def test_a_legs_expected_seconds_are_its_tests_runner_time_at_least_its_longest(self):
        # A leg's expected seconds are its tests' seconds times their share of the runner, at least
        # its longest test: a 300 s one-CPU test and a 200 s cpu:4 test hold 75 + 200 s, so the leg
        # ends with the 300 s test; two cpu:4 tests of 300 and 200 s each hold the whole runner, so
        # they run one after the other, 500 s.
        for tags, expected in ((([], ["cpu:4"]), 300), ((["cpu:4"], ["cpu:4"]), 500)):
            with self.subTest(tags=tags):
                fixture = {"//c:long_test": {"kind": "sh_test", "tags": tags[0]},
                           "//c:short_test": {"kind": "sh_test", "tags": tags[1]}}
                rows = {"//c:long_test": {"uncached_seconds": 300}, "//c:short_test": {"uncached_seconds": 200}}
                graph = Graph(graph=fixture, table={"targets": rows})
                self.assertEqual(graph.select("group", event="merge_group").returncode, 0, graph.stderr)
                legs = graph.selection()["legs"]["test-arm64"]
                self.assertEqual({n: entry["predicted_test_seconds"] for n, entry in legs.items()}, {"1": expected})

    def test_a_full_selection_packs_in_a_few_seconds(self):
        # 760 one-CPU tests and a dozen that reserve more, as a full arm64 selection holds: packing
        # them took about 10 s when each leg was simulated again for each test at each count
        # (targets job 154358720476), and takes about 12 ms now that a leg's expected seconds are a
        # sum, though no count of this selection keeps every leg within ten minutes, so the search
        # tries each count up to the job's maximum. The targets job logs each class's packing time.
        heavy = {f"//h:t{n}_test": tags for n, tags in enumerate(
            [["cpu:4"]] * 3 + [["cpu:8"]] * 3 + [["resources:memory:5000"]] * 2 + [["cpu:3", "resources:memory:7500"]] * 2)}
        fixture = {label: {"kind": "sh_test", "tags": tags} for label, tags in heavy.items()}
        fixture.update({f"//p:t{n:03d}_test": {"kind": "sh_test"} for n in range(760)})
        rows = {label: {"uncached_seconds": 50 + (n * 37) % 700} for n, label in enumerate(sorted(fixture))}
        graph = Graph(graph=fixture, table={"targets": rows})
        self.assertEqual(graph.select("group", event="merge_group").returncode, 0, graph.stderr)
        packed = re.search(r"test-arm64: 770 tests over 12 leg\(s\) of at most 12 \(.*\), packed in (\d+) ms", graph.stderr)
        self.assertIsNotNone(packed, graph.stderr)
        self.assertLess(int(packed.group(1)), 8000)

    def test_tests_whose_memory_fills_the_budget_hold_the_runner(self):
        # Two tests that each reserve 7,500 MB of the 8,000 MB Bazel hands out cannot run at once:
        # the second waits for the first (api_dispatch_cli_test waited 750 s for api_test in test-arm64
        # leg 1 of run 49969380027). Each holds 15/16 of the runner, so the pair holds it 469 s of the
        # 500 s Bazel takes. Two one-CPU tests of the same lengths run side by side: the leg ends with
        # the 300 s one.
        for tags, expected in ((["resources:memory:7500"], 468.75), ([], 300)):
            with self.subTest(tags=tags):
                fixture = {"//m:long_test": {"kind": "sh_test", "tags": tags},
                           "//m:short_test": {"kind": "sh_test", "tags": tags}}
                rows = {"//m:long_test": {"uncached_seconds": 300}, "//m:short_test": {"uncached_seconds": 200}}
                graph = Graph(graph=fixture, table={"targets": rows})
                self.assertEqual(graph.select("group", event="merge_group").returncode, 0, graph.stderr)
                legs = graph.selection()["legs"]["test-arm64"]
                self.assertEqual(list(legs), ["1"])
                self.assertEqual(legs["1"]["predicted_test_seconds"], expected)

    def test_what_a_test_reserves_is_read_from_its_tags_alone(self):
        # A test that names no memory reserves its size's (TestTargetProperties: at most 800 MB),
        # less of the runner than the 2,000 MB of its one CPU's quarter, so needs counts none.
        import targets
        self.assertEqual(targets.needs("//z:plain_test", ["block-network"]), (1.0, 0.0))
        self.assertEqual(targets.needs("//z:big_test", ["cpu:3", "resources:memory:7500"]), (3.0, 7500.0))
        self.assertEqual(targets.needs("//z:cpu_test", ["resources:cpu:2"]), (2.0, 0.0))

    def test_a_new_test_with_no_row_is_packed_at_its_jobs_p90(self):
        # //a:arm2_test is a test a change adds: the table holds no row for it. It runs, packed at
        # the nearest-rank 90th percentile of the measured times of its job's tests that have rows.
        table = self.table(**{"//a:api_test": {"uncached_seconds": 500}, "//a:arm_test": {"uncached_seconds": 250},
                              "//b:wrapped_test": {"uncached_seconds": 100}, "//.github/scripts:disk_watch_test": {"uncached_seconds": 90},
                              "//a:slow_test": {"uncached_seconds": 60}})
        del table["targets"]["//a:arm2_test"]
        graph = Graph(table=table)
        self.assertEqual(graph.select("full", event="schedule", ref="refs/heads/main").returncode, 0, graph.stderr)
        legs = graph.selection()["legs"]["test-arm64"]
        # p90 of 500, 250, 100, 90, 60 is 500: the two 500 s tests run side by side on one leg.
        self.assertEqual(list(legs), ["1"])
        self.assertIn("//a:arm2_test", legs["1"]["labels"])
        self.assertEqual(legs["1"]["predicted_test_seconds"], 500)
        self.assertIn("::notice::test-arm64: 1 test has no row in .github/ci/test-times.json and is packed at "
                      "500 s, the 90th percentile of the job's rows this run: //a:arm2_test", graph.stderr)

    def test_a_new_tests_estimate_sets_its_legs_expected_seconds(self):
        # Ten one-CPU tests measured at 10 to 100 s and a new exclusive test with no row: the new one
        # is packed at their nearest-rank 90th percentile, 90 s, and runs alone after the ten, which
        # hold a quarter of the runner each (550 / 4 s), so its estimate is part of the leg's
        # expected seconds.
        measured = {f"//n:t{n:02d}_test": 10 * n for n in range(1, 11)}
        fixture = {label: {"kind": "sh_test"} for label in measured}
        fixture["//n:new_test"] = {"kind": "sh_test", "tags": ["exclusive"]}
        graph = Graph(graph=fixture, table={"targets": {label: {"uncached_seconds": seconds}
                                                        for label, seconds in measured.items()}})
        self.assertEqual(graph.select("group", event="merge_group").returncode, 0, graph.stderr)
        legs = graph.selection()["legs"]["test-arm64"]
        self.assertEqual(list(legs), ["1"])
        self.assertEqual(legs["1"]["predicted_test_seconds"], sum(measured.values()) / 4 + 90)
        self.assertIn("is packed at 90 s, the 90th percentile of the job's rows this run: //n:new_test", graph.stderr)

    def test_a_group_run_places_by_the_tests_it_is_expected_to_execute_on_every_tests_legs(self):
        # Nine one-CPU tests of 400 s hold 900 s of a runner, past LEG_SECONDS: two legs, however many
        # the cache answers, since the count comes from every test at its estimate. On the group
        # route Bazel's test cache answers the tests the change did not reach, so with bazel-diff's
        # impacted targets the two impacted tests and the one tagged external count at their 400 s
        # and the six others at CACHED_SECONDS each: the three that execute spread over both legs,
        # 400 s and three cached tests each (403 s). A fresh run, a run that owes the daily pair, and
        # a run with no impacted file count every test at its estimate: two legs too.
        labels = [f"//e:t{n}_test" for n in range(8)]
        fixture = {label: {"kind": "sh_test"} for label in labels}
        fixture["//e:ext_test"] = {"kind": "sh_test", "tags": ["external"]}
        executing = {"//e:ext_test", *labels[:2]}
        rows = {label: {"uncached_seconds": 400} for label in fixture}
        cases = {"impacted": {"impacted": labels[:2]}, "fresh": {"impacted": labels[:2], "fresh": "true"},
                 "daily pair": {"impacted": labels[:2], "daily_pair": "true"}, "no impacted file": {}}
        for name, kwargs in cases.items():
            with self.subTest(name):
                graph = Graph(graph=fixture, table={"targets": rows})
                self.assertEqual(graph.select("group", event="merge_group", **kwargs).returncode, 0, graph.stderr)
                legs = graph.selection()["legs"]["test-arm64"]
                self.assertEqual(sorted(legs), ["1", "2"], legs)
                self.assertEqual(sorted(label for leg in legs.values() for label in leg["labels"]), sorted(fixture))
                if name == "impacted":
                    self.assertIn("test-arm64: 3 of 9 selected tests are expected to execute", graph.stderr)
                    for leg in legs.values():
                        self.assertTrue(executing & set(leg["labels"]), leg["labels"])
                        self.assertEqual(leg["predicted_test_seconds"], 403)
                else:
                    self.assertNotIn("selected tests are expected to execute", graph.stderr)

    def test_a_change_to_what_sets_a_runtime_identity_counts_every_test(self):
        # LEGION_SERVICE_IMAGES, LEGION_SERVICE_SETTINGS and LEGION_PLATFORM are in every test's key
        # and outside the Bazel graph, so a change to what sets them (RUNTIME_IDENTITY_PATHS) re-keys
        # every test where bazel-diff sees none: the run counts every test at its estimate. A change
        # elsewhere keeps the impacted file's prediction.
        labels = [f"//e:t{n}_test" for n in range(4)]
        rows = {label: {"uncached_seconds": 100} for label in labels}
        for path, counted in (("packages/contracts/schemas/x.json", True), (".github/workflows/ci.yaml", True),
                              ("tools/bazelci/cmd/runtime-inputs/main.go", True), ("docs/x.md", False)):
            with self.subTest(path=path):
                graph = Graph(graph={label: {"kind": "sh_test"} for label in labels}, table={"targets": rows})
                (graph.root / path).parent.mkdir(parents=True, exist_ok=True)
                (graph.root / path).write_text("change\n")
                git("add", ".", cwd=graph.root)
                git("commit", "-q", "-m", "change", cwd=graph.root)
                self.assertEqual(graph.select("group", event="merge_group", impacted=labels[:1]).returncode, 0,
                                 graph.stderr)
                if counted:
                    self.assertIn(f"the change edits {path}", graph.stderr)
                    self.assertNotIn("selected tests are expected to execute", graph.stderr)
                else:
                    self.assertIn("test-arm64: 1 of 4 selected tests are expected to execute", graph.stderr)

    def test_a_failed_bazel_diff_fails_only_a_pull_requests_selection(self):
        # ci.yaml's select step: on pull_request bazel-diff's answer is the selection, so its failure
        # fails the step; on the other routes it only tells the packing which tests will execute, so
        # a failure prints a notice and selects with no impacted file, which counts every test.
        lines = (HERE.parents[2] / ".github/workflows/ci.yaml").read_text().splitlines()
        start = lines.index("      - name: Select each leg's tests from the graph")
        at = next(n for n in range(start, len(lines)) if lines[n].strip() == "run: |")
        indent = len(lines[at + 1]) - len(lines[at + 1].lstrip())
        body = []
        for line in lines[at + 1:]:
            if line.strip() and len(line) - len(line.lstrip()) < indent:
                break
            body.append(line[indent:])
        step = {"run": "\n".join(body) + "\n"}
        for route, fails in (("pull_request", True), ("group", False), ("named", False)):
            with self.subTest(route=route), tempfile.TemporaryDirectory() as tmp:
                root = Path(tmp)
                temp = root / "runner"
                (temp / "ci-targets").mkdir(parents=True)
                (temp / "route").write_text(route)
                (temp / "ci-targets/base.txt").write_text("0" * 40 + "\n")
                scripts = root / ".github/scripts/ci-targets"
                scripts.mkdir(parents=True)
                (scripts / "impacted.sh").write_text("#!/bin/sh\necho 'bazel-diff: no base worktree' >&2\nexit 1\n")
                (scripts / "targets.py").write_text(f"#!/bin/sh\necho \"$@\" > {root}/targets-args\n")
                bin_dir = root / "bin"
                bin_dir.mkdir()
                (bin_dir / "bazel").write_text("#!/bin/sh\necho '{}'\n")
                for path in (scripts / "impacted.sh", scripts / "targets.py", bin_dir / "bazel"):
                    path.chmod(0o755)
                env = {**os.environ, "RUNNER_TEMP": str(temp), "GITHUB_WORKSPACE": tmp, "CI_JOB": "",
                       "CI_FRESH": "false", "CI_DAILY_PAIR": "false", "PATH": f"{bin_dir}:{os.environ['PATH']}"}
                result = subprocess.run(["bash", "-e", "-o", "pipefail", "-c", step["run"]], cwd=root, env=env,
                                        capture_output=True, text=True)
                if fails:
                    self.assertNotEqual(result.returncode, 0, result.stdout)
                    self.assertFalse((root / "targets-args").exists())
                else:
                    self.assertEqual(result.returncode, 0, result.stderr)
                    self.assertIn("::notice::bazel-diff could not list the tests this change reaches", result.stdout)
                    self.assertNotIn("--impacted", (root / "targets-args").read_text())

    def test_cached_tests_spread_evenly_across_the_legs(self):
        # A test of 0 s changes no leg's seconds, so it goes to the leg with the fewest tests: twelve
        # of them split six and six beside two long tests, one on each leg, not twelve onto the first.
        import packing
        times = {"//s:long_a_test": 900.0, "//s:long_b_test": 900.0, **{f"//s:c{n:02d}_test": 0.0 for n in range(12)}}
        held = {label: (1.0, 0.0) for label in times}
        parts, predicted = packing.pack(times, held, set(), 2)
        self.assertEqual([len(part) for part in parts], [7, 7])
        self.assertEqual(predicted, [900.0, 900.0])

    def test_all_legs_cover_each_selected_target_once_when_targets_outnumber_legs(self):
        # Dropping a leg, duplicating a label, or omitting a part file must fail this check.
        fixture = {}
        expected = {}
        for job, count, tags in (("test-arm64", 22, []), ("test-x86_64", 24, ["x86_64"]),
                                 ("test-browser", 10, ["browser"])):
            labels = [f"//extra:{job}_{n:02d}" for n in range(count)]
            expected[job] = labels
            for n, label in enumerate(labels):
                identity = [f"e2e-project:extra-{n}"] if job == "test-browser" else []
                fixture[label] = {"kind": "sh_test", "tags": tags + identity}
        graph = Graph(graph=fixture, table={"targets": {}, "limits": {}})
        self.assertEqual(graph.select("group", event="merge_group").returncode, 0, graph.stderr)
        for job, additions in expected.items():
            entries = graph.selection()["legs"][job]
            labels = [label for entry in entries.values() for label in entry["labels"]]
            self.assertCountEqual(labels, additions, job)
            with self.assertRaises(AssertionError):
                self.assertCountEqual(labels[1:], additions)
            with self.assertRaises(AssertionError):
                self.assertCountEqual(labels + labels[:1], additions)
            for number, entry in entries.items():
                self.assertEqual((graph.out / f"parts/{job}-{number}.txt").read_text().splitlines(),
                                 entry["labels"], (job, number))

    def test_a_job_with_no_rows_packs_its_new_tests_at_the_tables_p90(self):
        # Every x86_64 test lacks a row: they pack at the p90 of the whole table's measurements, and run.
        table = self.table(**{"//a:api_test": {"uncached_seconds": 500}})
        # The image readers are x86_64 tests too, in the image leg: their rows go as well.
        for label in X86 + IMAGE + ["//x:x86_slow_test"]:
            table["targets"].pop(label, None)
        self.assertFalse([label for label in X86 + IMAGE if label in table["targets"]])
        graph = Graph(table=table)
        self.assertEqual(graph.select("full", event="schedule", ref="refs/heads/main").returncode, 0, graph.stderr)
        placed = sorted(label for leg in graph.selection()["legs"]["test-x86_64"].values() for label in leg["labels"])
        self.assertEqual(placed, sorted(X86 + ["//x:x86_slow_test"] + IMAGE))
        self.assertIn("the 90th percentile of the table's rows", graph.stderr)

    def test_an_empty_table_still_places_new_tests(self):
        graph = Graph(table={"targets": {}, "limits": {}})
        self.assertEqual(graph.select("full", event="schedule", ref="refs/heads/main").returncode, 0, graph.stderr)
        placed = [label for leg in graph.selection()["legs"]["test-arm64"].values() for label in leg["labels"]]
        self.assertIn("//a:arm_test", placed)
        self.assertIn("default estimate", graph.stderr)

    def test_each_leg_records_its_expected_test_seconds(self):
        # The fixture's arm64 tests each hold one CPU, so Bazel runs four at a time: the longest
        # first, each on the slot that frees first.
        table = self.table(**{"//a:api_test": {"uncached_seconds": 500}})
        graph = Graph(table=table)
        self.assertEqual(graph.select("full", event="schedule", ref="refs/heads/main").returncode, 0, graph.stderr)
        for leg in graph.selection()["legs"]["test-arm64"].values():
            slots = [0] * 4
            for seconds in sorted((table["targets"][label]["uncached_seconds"] for label in leg["labels"]), reverse=True):
                slots[slots.index(min(slots))] += seconds
            self.assertEqual(leg["predicted_test_seconds"], max(slots))

    def test_a_row_whose_test_is_gone_is_ignored(self):
        table = self.table(**{"//gone:deleted_test": {"uncached_seconds": 900}})
        graph = Graph(table=table)
        self.assertEqual(graph.select("full", event="schedule", ref="refs/heads/main").returncode, 0, graph.stderr)
        self.assertNotIn("//gone:deleted_test", json.dumps(graph.selection()))


class Legs(unittest.TestCase):
    def leg_of(self, graph, job, label):
        return next(leg for leg in graph.selection()["legs"][job].values() if label in leg["labels"])

    def test_flags_and_daily_follow_the_part(self):
        graph = Graph()
        self.assertEqual(graph.select("full", event="schedule", ref="refs/heads/main").returncode, 0, graph.stderr)
        legs = graph.selection()["legs"]
        for job, entries in legs.items():
            for entry in entries.values():
                labels = set(entry["labels"])
                self.assertEqual(entry["bun_checkout"], bool(labels & {"//a:api_test", "//b:wrapped_test"}), entry)
                self.assertEqual(entry["playwright"], bool(labels & set(BROWSER + [
                    "//packages/dispatch:e2e_ask_card", "//packages/dispatch:e2e_cross_build_previous"])), entry)
                self.assertEqual(entry["dispatch_host"], bool(labels & {
                    "//packages/dispatch:e2e_ask_card", "//packages/dispatch:e2e_cross_build_previous"}), entry)
                self.assertFalse(entry["docs_chromium"], entry)
                self.assertEqual(entry["machine_watch"], "//.github/scripts:disk_watch_test" in labels, entry)
                self.assertEqual(entry["daily"], [label for label in entry["labels"]
                                                  if label not in ["//a:slow_test", *IMAGE]], entry)
                self.assertEqual(sorted(entry["daily_withheld"]), sorted(labels & set(IMAGE)), entry)
        daily = [label for entries in legs.values() for entry in entries.values() for label in entry["daily"]]
        placed = [label for entries in legs.values() for entry in entries.values() for label in entry["labels"]]
        withheld = {label: why for entries in legs.values() for entry in entries.values()
                    for label, why in entry["daily_withheld"].items()}
        self.assertIn("//a:slow_test", placed)
        self.assertNotIn("//a:slow_test", daily)
        self.assertIn("reads ENVOY_SMOKE_IMAGE, which the leg's prepare step builds with the cache",
                      withheld["//packages/envoy/internal/smoke:smoke_test"])
        self.assertIn("reads ENVOY_SMOKE_HELD_PORT_IMAGE", withheld["//packages/envoy/infra/host:host_pulumilive_test"])
        self.assertIn("//x:smoke_name_test", daily)
        self.assertEqual(len(daily), len(placed) - 1 - len(IMAGE))
        stack = {**GRAPH, "//a:stack_test": {"kind": "sh_test", "env_inherit": ["LEGION_ENVOY_STACK_BIN"]},
                 "//a:stack_external_test": {"kind": "sh_test", "tags": ["external"], "env_inherit": ["LEGION_ENVOY_STACK_BIN"]}}
        graph = Graph(stack)
        self.assertEqual(graph.select("full", event="schedule", ref="refs/heads/main").returncode, 0, graph.stderr)
        withheld = {label: why for entries in graph.selection()["legs"].values() for entry in entries.values()
                    for label, why in entry["daily_withheld"].items()}
        self.assertIn("reads LEGION_ENVOY_STACK_BIN", withheld.get("//a:stack_test", ""))
        self.assertNotIn("//a:stack_external_test", withheld)
        # The walk loads this repository's labels alone, a wrapper at a time.
        walks = [query for query in graph.queries() if query.startswith("set(")]
        self.assertTrue(walks)
        self.assertTrue(all("@" not in query for query in walks), walks)

    def test_dispatch_build_cache_follows_only_selected_rules_declared_inheritance(self):
        cache = "DISPATCH_BUILD_CACHE"
        consumers = ["//packages/dispatch:e2e_multiprocess",
                     "//packages/dispatch:e2e_cross_build_previous",
                     "//packages/dispatch:e2e_cross_build_first_rollout",
                     "//packages/envoy/cmd/dispatch:dispatch_twobuild_newest_release_test"]
        nonconsumers = ["//packages/envoy/cmd/dispatch:dispatch_twobuild_same_test",
                        "//packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test",
                        "//packages/envoy/cmd/dispatch:dispatch_twobuild_first_rollout_gate_test"]
        # Each test is exclusive and measured at LEG_SECONDS, so any two overrun a leg: each takes a
        # leg of its own, and no flag is a neighbour's.
        fixture = {label: {"kind": "sh_test", "tags": ["exclusive", "x86_64"], "env_inherit": [cache]}
                   for label in consumers}
        fixture.update({label: {"kind": "sh_test", "tags": ["exclusive", "x86_64"],
                                "env_inherit": ["DISPATCH_BUILD_CACHE_OTHER"]} for label in nonconsumers})
        # A data dependency's inheritance is not the public rule's inheritance.
        fixture["//x:inner"] = {"kind": "sh_test", "tags": ["ci-inner"], "env_inherit": [cache]}
        fixture[nonconsumers[0]]["data"] = ["//x:inner"]
        alone = {"targets": {label: {"uncached_seconds": 600} for label in consumers + nonconsumers}}
        graph = Graph(graph=fixture, table=alone)
        self.assertEqual(graph.select("group", event="merge_group").returncode, 0, graph.stderr)
        self.assertEqual(len(graph.selection()["legs"]["test-x86_64"]), len(consumers + nonconsumers))
        for label in consumers:
            self.assertTrue(self.leg_of(graph, "test-x86_64", label)["dispatch_build_cache"], label)
        for label in nonconsumers:
            self.assertFalse(self.leg_of(graph, "test-x86_64", label)["dispatch_build_cache"], label)
        # The arm64 class selects nothing here: its one empty leg requests nothing.
        empty = graph.selection()["legs"]["test-arm64"]
        self.assertEqual(list(empty), ["1"])
        self.assertTrue(not empty["1"]["labels"] and not empty["1"]["dispatch_build_cache"])

        # A part with a consumer and a nonconsumer must request the cache.
        fixture.update({f"//x:extra_{n:02d}": {"kind": "sh_test", "tags": ["x86_64"]}
                        for n in range(15)})
        mixed = Graph(graph=fixture)
        self.assertEqual(mixed.select("group", event="merge_group").returncode, 0, mixed.stderr)
        self.assertTrue(any(set(entry["labels"]) & set(consumers) and
                            set(entry["labels"]) - set(consumers)
                            for entry in mixed.selection()["legs"]["test-x86_64"].values()))
        for entry in mixed.selection()["legs"]["test-x86_64"].values():
            self.assertEqual(entry["dispatch_build_cache"], bool(set(entry["labels"]) & set(consumers)), entry)

    def test_env_inherit_holds_every_variable_the_parts_tests_and_their_data_rules_declare(self):
        # ci-leg.sh restores installs a tool a test reads from a variable only where this list holds
        # the variable. A wrapper takes its inner's environment: a timed_service_test declares no
        # env_inherit and passes on its service's (bazel/sh/defs.bzl), as
        # //packages/daemon/internal/daemon:daemon_step_models_chain_test does with Oh My Pi's
        # variable, so the list holds what the rules a test's data reaches declare too. With the
        # table, each public test is exclusive and measured at LEG_SECONDS, so any two overrun a leg
        # and each takes a leg of its own; without it, the four take 240 s on one leg.
        fixture = {
            "//x:claude_test": {"kind": "sh_test", "tags": ["exclusive", "x86_64"],
                                "env_inherit": ["LEGION_TEST_CLAUDE", "HOME"]},
            "//x:uv_test": {"kind": "sh_test", "tags": ["exclusive", "x86_64"], "env_inherit": ["LEGION_TEST_UV", "HOME"],
                            "data": ["//x:inner"]},
            "//x:plain_test": {"kind": "sh_test", "tags": ["exclusive", "x86_64"]},
            "//x:timed_test": {"kind": "timed_service_test", "tags": ["exclusive", "x86_64"],
                               "data": ["//x:timed_test_service"]},
            "//x:timed_test_service": {"kind": "service_test", "tags": ["manual", "ci-service-inner"],
                                       "env_inherit": ["LEGION_TEST_OMP"], "data": ["//x:timed_test_run"]},
            "//x:timed_test_run": {"kind": "sh_test", "tags": ["manual", "ci-inner"], "env_inherit": ["LEGION_TEST_CLAUDE"]},
            "//x:inner": {"kind": "sh_test", "tags": ["ci-inner"], "env_inherit": ["ENVOY_INFRA_DOCKER_PLUGIN"]},
        }
        public = ["//x:claude_test", "//x:uv_test", "//x:plain_test", "//x:timed_test"]
        alone = {"targets": {label: {"uncached_seconds": 600} for label in public}}
        graph = Graph(graph=fixture, table=alone)
        self.assertEqual(graph.select("group", event="merge_group").returncode, 0, graph.stderr)
        self.assertEqual(self.leg_of(graph, "test-x86_64", "//x:claude_test")["env_inherit"], ["HOME", "LEGION_TEST_CLAUDE"])
        self.assertEqual(self.leg_of(graph, "test-x86_64", "//x:uv_test")["env_inherit"],
                         ["ENVOY_INFRA_DOCKER_PLUGIN", "HOME", "LEGION_TEST_UV"])
        self.assertEqual(self.leg_of(graph, "test-x86_64", "//x:plain_test")["env_inherit"], [])
        self.assertEqual(self.leg_of(graph, "test-x86_64", "//x:timed_test")["env_inherit"],
                         ["LEGION_TEST_CLAUDE", "LEGION_TEST_OMP"])
        self.assertEqual(graph.selection()["legs"]["test-arm64"]["1"]["env_inherit"], [])

        together = Graph(graph=fixture)
        self.assertEqual(together.select("group", event="merge_group").returncode, 0, together.stderr)
        entries = list(together.selection()["legs"]["test-x86_64"].values())
        self.assertEqual(len(entries), 1, entries)
        self.assertEqual(entries[0]["env_inherit"],
                         ["ENVOY_INFRA_DOCKER_PLUGIN", "HOME", "LEGION_TEST_CLAUDE", "LEGION_TEST_OMP", "LEGION_TEST_UV"])

    def test_namespace_preparation_follows_new_target_tag(self):
        label = "//new:namespace_test"
        for tags, expected in ((["requires-userns"], True), ([], False)):
            with self.subTest(tags=tags):
                graph = Graph(graph={label: {"kind": "sh_test", "tags": tags}})
                self.assertEqual(graph.select("full").returncode, 0, graph.stderr)
                self.assertEqual(self.leg_of(graph, "test-arm64", label)["machine_watch"], expected)

    def docker_legs(self, graph, job):
        return [number for number, entry in graph.selection()["legs"][job].items() if entry["docker"]]

    def test_docker_fact_and_the_step_canary_follow_their_tags(self):
        # A requires-docker test makes its leg start the test Docker and run its canary; the
        # canary itself, tagged ci-step, is a step of such a leg and in no leg's selection, and
        # where a leg has the fact already it gives no other leg the fact. Both tests are exclusive
        # and measured at LEG_SECONDS, so each takes a leg of its own.
        docker, plain = "//d:docker_test", "//d:plain_test"
        fixture = {docker: {"kind": "go_test", "tags": ["exclusive", "requires-docker"]},
                   plain: {"kind": "sh_test", "tags": ["exclusive"]},
                   CANARY: {"kind": "go_test", "tags": CANARY_TAGS}}
        alone = {"targets": {label: {"uncached_seconds": 600} for label in (docker, plain)}}
        graph = Graph(graph=fixture, table=alone)
        self.assertEqual(graph.select("full", event="schedule").returncode, 0, graph.stderr)
        self.assertTrue(self.leg_of(graph, "test-arm64", docker)["docker"])
        self.assertFalse(self.leg_of(graph, "test-arm64", plain)["docker"])
        selected = [label for entry in graph.selection()["legs"]["test-arm64"].values() for label in entry["labels"]]
        self.assertNotIn(CANARY, selected)

    def test_the_canary_goes_to_the_leg_that_ends_soonest_not_the_least_serial_work(self):
        # A 500 s exclusive test and four 150 s one-CPU tests overrun one leg (650 s), so two legs:
        # the exclusive test's, 500 s of work and time, and the four's, 600 s of work that ends in
        # 150 s. The canary's docker goes to the leg that ends soonest, the four's.
        fixture = {"//q:excl_test": {"kind": "sh_test", "tags": ["exclusive"]},
                   CANARY: {"kind": "go_test", "tags": CANARY_TAGS}}
        short = [f"//q:short_{n}_test" for n in range(4)]
        fixture.update({label: {"kind": "sh_test"} for label in short})
        rows = {"//q:excl_test": {"uncached_seconds": 500}, **{label: {"uncached_seconds": 150} for label in short}}
        graph = Graph(graph=fixture, table={"targets": rows})
        self.assertEqual(graph.select("pull_request", impacted=[*rows, CANARY]).returncode, 0, graph.stderr)
        legs = graph.selection()["legs"]["test-arm64"]
        self.assertEqual({n: (entry["labels"], entry["predicted_test_seconds"]) for n, entry in legs.items()},
                         {"1": (["//q:excl_test"], 500), "2": (short, 150)})
        self.assertEqual(self.docker_legs(graph, "test-arm64"), ["2"])

    def test_an_impacted_canary_gives_exactly_one_leg_of_its_class_docker(self):
        # A change that reaches the canary and no requires-docker test: the canary is in no part,
        # yet exactly one leg of its class gets docker, so that leg starts the test Docker and runs
        # the canary. The least loaded leg takes it: plain_2's 300 s leg. The three are exclusive, so
        # any two overrun a leg and each takes its own.
        plain = {f"//p:plain_{n}_test": seconds for n, seconds in enumerate((600, 600, 300))}
        fixture = {label: {"kind": "sh_test", "tags": ["exclusive"]} for label in plain}
        fixture[CANARY] = {"kind": "go_test", "tags": CANARY_TAGS}
        fixture["//x:x86_test"] = {"kind": "go_test", "tags": ["x86_64"]}
        rows = {"targets": {label: {"uncached_seconds": seconds} for label, seconds in plain.items()}}
        graph = Graph(graph=fixture, table=rows)
        self.assertEqual(graph.select("pull_request", impacted=[*plain, CANARY]).returncode, 0, graph.stderr)
        legs = graph.selection()["legs"]["test-arm64"]
        self.assertEqual(sorted(legs), ["1", "2", "3"])
        self.assertEqual(self.docker_legs(graph, "test-arm64"), ["3"])
        self.assertEqual(legs["3"]["labels"], ["//p:plain_2_test"])
        self.assertNotIn(CANARY, graph.labels("test-arm64"))
        self.assertIn(f"test-arm64 leg 3 takes docker for {CANARY}", graph.stderr)
        # A class that selects no other test: its one empty leg takes the fact, and still holds no
        # label, so it sets up for the canary alone (ci-leg.sh restores' empty=false).
        empty = Graph(graph=fixture)
        self.assertEqual(empty.select("pull_request", impacted=[CANARY, "//x:x86_test"]).returncode, 0, empty.stderr)
        self.assertEqual(empty.leg_numbers()["test-arm64"], [1])
        self.assertEqual(empty.selection()["legs"]["test-arm64"]["1"]["labels"], [])
        self.assertEqual((empty.out / "parts/test-arm64-1.txt").read_text(), "")
        self.assertEqual(self.docker_legs(empty, "test-arm64"), ["1"])
        self.assertEqual(self.docker_legs(empty, "test-x86_64"), [])
        self.assertEqual(self.docker_legs(empty, "test-browser"), [])
        # The class is the canary's own: a ci-step test tagged x86_64 gives a test-x86_64 leg the fact.
        fixture[CANARY] = {"kind": "go_test", "tags": CANARY_TAGS + ["x86_64"]}
        x86 = Graph(graph=fixture)
        self.assertEqual(x86.select("pull_request", impacted=[CANARY, "//p:plain_0_test"]).returncode, 0, x86.stderr)
        self.assertEqual(self.docker_legs(x86, "test-x86_64"), ["1"])
        self.assertEqual(self.docker_legs(x86, "test-arm64"), [])

    def test_a_canary_the_route_does_not_keep_gives_no_leg_docker(self):
        # An impacted set without the canary, a named dispatch of another class, and the release
        # route, which keeps release-comparison alone, give no leg the fact.
        fixture = {"//p:plain_test": {"kind": "sh_test"}, "//x:x86_test": {"kind": "go_test", "tags": ["x86_64"]},
                   CANARY: {"kind": "go_test", "tags": CANARY_TAGS}}
        for route, kwargs in (("pull_request", {"impacted": ["//p:plain_test", "//x:x86_test"]}),
                              ("named", {"job": "test-x86_64", "event": "workflow_dispatch"}),
                              ("release", {"event": "workflow_dispatch", "ref": "refs/tags/v1"})):
            with self.subTest(route=route):
                graph = Graph(graph=fixture)
                self.assertEqual(graph.select(route, **kwargs).returncode, 0, graph.stderr)
                for job in JOBS:
                    self.assertEqual(self.docker_legs(graph, job), [], job)
        # The control: the full route requests every test, the canary among them.
        full = Graph(graph=fixture)
        self.assertEqual(full.select("full", event="schedule").returncode, 0, full.stderr)
        self.assertEqual(self.docker_legs(full, "test-arm64"), ["1"])

    def test_existing_namespace_targets_follow_their_tags(self):
        for label, job, extra_tags in (
            ("//.github/scripts:disk_watch_test", "test-arm64", []),
            ("//scripts/e2e/lib:bun_test", "test-arm64", []),
            ("//packages/daemon/internal/launcher:launcher_test", "test-x86_64", ["x86_64"]),
        ):
            for tagged in (True, False):
                with self.subTest(label=label, tagged=tagged):
                    tags = extra_tags + (["requires-userns"] if tagged else [])
                    graph = Graph(graph={label: {"kind": "sh_test", "tags": tags}})
                    self.assertEqual(graph.select("full").returncode, 0, graph.stderr)
                    self.assertEqual(self.leg_of(graph, job, label)["machine_watch"], tagged)

    def test_browser_preparation_follows_the_tags_not_the_names(self):
        # dispatch-e2e-prepare.sh reads these facts alone: a target gets a preparation by declaring
        # its tag, whatever its name, a renamed Dispatch target's or a new one's, and in either
        # class, and the same target without the tag gets none.
        for tag, fact, job, tags in (
            ("leg-prepare:dispatch-host", "dispatch_host", "test-x86_64", ["x86_64"]),
            ("leg-prepare:docs-chromium", "docs_chromium", "test-x86_64", ["x86_64"]),
            ("leg-prepare:dispatch-host", "dispatch_host", "test-browser", ["browser", "e2e-project:renamed"]),
        ):
            other = "docs_chromium" if fact == "dispatch_host" else "dispatch_host"
            for label in ("//packages/dispatch:e2e_renamed", "//new:screenshots_test"):
                for tagged in (True, False):
                    with self.subTest(tag=tag, job=job, label=label, tagged=tagged):
                        graph = Graph(graph={label: {"kind": "sh_test", "tags": tags + ([tag] if tagged else [])}})
                        self.assertEqual(graph.select("full").returncode, 0, graph.stderr)
                        entry = self.leg_of(graph, job, label)
                        self.assertEqual(entry[fact], tagged)
                        self.assertFalse(entry[other])
                        # No e2e data in its graph: the contracts bundle's fact stays false.
                        self.assertFalse(entry["playwright"])

    def test_contracts_fact_follows_a_filegroups_srcs(self):
        # The alone job's four targets reach e2e_data only through :e2e_harness_data, a filegroup
        # that holds it in its srcs, not its data. A change that selects them alone (#9923's: a
        # harness script no spec imports) put them in a test-browser leg of their own, and a leg
        # that read no e2e_data built no contracts bundle, so each failed at once: "Cannot find
        # module .../@legion/contracts/dist/index.js" (run 49843628146). The control is a browser
        # target whose filegroups hold no e2e_data, which needs no bundle.
        harness = "//packages/dispatch:e2e_harness_data"
        shared = "//packages/dispatch:e2e_shared_inputs"
        alone = [f"//packages/dispatch:e2e_{project.replace('-', '_')}"
                 for project in ("chromium-alone", "chromium-bus", "firefox-alone", "webkit-alone")]
        control = "//packages/dispatch:e2e_no_contracts"
        fixture = {
            E2E_DATA: {"kind": "filegroup", "srcs": ["//packages/dispatch:e2e_group_inputs"]},
            "//packages/dispatch:e2e_group_inputs": {"kind": "filegroup", "srcs": ["//packages/dispatch:package.json"]},
            harness: {"kind": "filegroup", "srcs": [E2E_DATA, shared, "//packages/dispatch:web_dist"]},
            shared: {"kind": "filegroup", "srcs": ["//packages/dispatch:e2e/own-network.sh"]},
            "//packages/dispatch:web_dist": {"kind": "dispatch_web_dist"},
            "//packages/dispatch:control_inputs": {"kind": "filegroup", "srcs": [shared]},
            control: {"kind": "sh_test", "tags": ["browser", "e2e-project:no-contracts", "exclusive"],
                      # A test rule's own srcs, its script, is no input the bundle walk follows.
                      "srcs": [harness], "data": ["//packages/dispatch:control_inputs"]},
        }
        for label in alone:
            project = label.split(":e2e_")[1].replace("_", "-")
            fixture[label] = {"kind": "sh_test", "tags": ["browser", f"e2e-project:{project}", "exclusive"],
                              "data": [harness, "//.github/scripts:dispatch-browser-alone-suite.sh"]}
        # Each test measured at LEG_SECONDS takes a leg of its own, so no flag is a neighbour's.
        table = {"targets": {label: {"uncached_seconds": 600} for label in alone + [control]}}
        graph = Graph(graph=fixture, table=table)
        result = graph.select("pull_request", impacted=alone + [control])
        self.assertEqual(result.returncode, 0, graph.stderr)
        self.assertEqual(len(graph.selection()["legs"]["test-browser"]), len(alone) + 1)
        for label in alone:
            self.assertTrue(self.leg_of(graph, "test-browser", label)["playwright"], label)
        self.assertFalse(self.leg_of(graph, "test-browser", control)["playwright"], control)

    def expected_minutes(self, leg, setup=15, deadline_seconds=0):
        """The limit targets.py gives a leg the table names none for: its setup, twice its expected
        test seconds and 15 minutes for its builds, or where it is longer its longest deadline plus
        setup, 15 minutes of builds and the 5 after its test step, so a leg that stalls is cut within
        about an hour."""
        work = setup + math.ceil(2 * leg["predicted_test_seconds"] / 60) + 15
        return max(work, math.ceil(deadline_seconds / 60) + setup + 15 + 5 if deadline_seconds else 0)

    def test_time_limits(self):
        graph = Graph()
        self.assertEqual(graph.select("full", event="schedule", ref="refs/heads/main").returncode, 0, graph.stderr)
        # The table names no limit: each leg's comes from its own expected seconds, far under 360.
        timeouts = graph.timeouts()
        self.assertEqual(set(timeouts), {f"{job}-{n}" for job, numbers in graph.leg_numbers().items() for n in numbers})
        for job, legs in graph.selection()["legs"].items():
            for n, leg in legs.items():
                deadline = 3600 if "//a:arm2_test" in leg["labels"] else 0
                self.assertEqual(timeouts[f"{job}-{n}"], self.expected_minutes(leg, deadline_seconds=deadline),
                                 f"{job}-{n}")
                self.assertLess(timeouts[f"{job}-{n}"], 360, f"{job}-{n}")
        # Five one-CPU arm64 tests of 700 s: four run at once, so the fifth needs a second leg.
        table = Partition().table(**{label: {"uncached_seconds": 700} for label in (
            "//a:api_test", "//a:arm_test", "//a:slow_test", "//b:wrapped_test", "//.github/scripts:disk_watch_test")})
        graph = Graph(table=table)
        self.assertEqual(graph.select("full", event="pull_request").returncode, 0, graph.stderr)
        timeouts = graph.timeouts()
        long_leg = next(n for n, leg in graph.selection()["legs"]["test-arm64"].items() if "//a:arm2_test" in leg["labels"])
        # The table names test-arm64's: its deadline of 3,600 s, the family's setup of 10, the 15
        # minutes of builds and the 5 after the test step give 90 minutes over the ordinary 40.
        self.assertEqual(timeouts[f"test-arm64-{long_leg}"], 90)
        arm64 = {n: timeouts[f"test-arm64-{n}"] for n in graph.leg_numbers()["test-arm64"]}
        self.assertEqual(sorted(arm64.values()), [40, 90])
        # It names none for test-x86_64: each leg's, the image leg's too, comes from its expected seconds.
        for n, leg in graph.selection()["legs"]["test-x86_64"].items():
            self.assertEqual(timeouts[f"test-x86_64-{n}"], self.expected_minutes(leg), n)
        # Leg 2 holds the deadline test, whose term is the deadline, the setup, the builds and the
        # 5 minutes after the test step: 60 + 10 + 15 + 5 = 90. A run that owes the daily pair adds
        # the daily step's own limit to the ordinary run's (test_a_pair_run_gives_the_daily_step_its_
        # own_limit), so its limits less those are the ordinary 40 and 90.
        for event, ref in (("schedule", "refs/heads/main"), ("workflow_dispatch", "refs/heads/feature")):
            with self.subTest(event=event):
                pair = Graph(table=table)
                self.assertEqual(pair.select("full", event=event, ref=ref, daily_pair="true").returncode, 0, pair.stderr)
                limits, dailies = pair.timeouts(), pair.daily_timeouts()
                self.assertEqual(sorted({limits[f"test-arm64-{n}"] - dailies[f"test-arm64-{n}"]
                                         for n in pair.leg_numbers()["test-arm64"]}), [40, 90])
        ordinary = Graph(table=table)
        self.assertEqual(ordinary.select("full", event="schedule", ref="refs/heads/main",
                                         daily_pair="false").returncode, 0, ordinary.stderr)
        self.assertEqual(sorted({ordinary.timeouts()[f"test-arm64-{n}"] for n in ordinary.leg_numbers()["test-arm64"]}),
                         [40, 90])
        refused = Graph(table=table)
        self.assertEqual(refused.select("full", event="schedule", daily_pair="yes").returncode, 1)
        self.assertIn("CI_DAILY_PAIR is 'yes'; want true, false or empty", refused.stderr)
        self.assertEqual(refused.queries(), [])

    def assertStepLimits(self, graph, setup_of):
        """Each leg's test step limit is its limit less its setup and the 5 minutes after the step:
        at least 2, below the leg's limit, the leg's step_minutes in selection.json (ci-leg.sh's
        own deadline reads it), and for a leg that holds a deadline test, at least the deadline and
        the 15 minutes of builds."""
        limits, steps = graph.timeouts(), graph.ordinary_timeouts()
        self.assertEqual(set(steps), set(limits))
        for job, legs in graph.selection()["legs"].items():
            for n, leg in legs.items():
                key = f"{job}-{n}"
                with self.subTest(leg=key):
                    self.assertEqual(steps[key], limits[key] - setup_of(job) - 5)
                    self.assertGreaterEqual(steps[key], 2)
                    self.assertLess(steps[key], limits[key])
                    self.assertEqual(leg["step_minutes"], steps[key])
                    if "//a:arm2_test" in leg["labels"]:
                        self.assertGreaterEqual(steps[key], 60 + 15)

    def test_the_test_step_ends_before_its_leg(self):
        # A stalled test step ends `failure` at its own limit, so the evidence, upload and verdict
        # steps still run: a leg cut at its own limit is `cancelled` and runs none of them.
        table = Partition().table(**{"//a:api_test": {"uncached_seconds": 700}})
        for name, tabled, args in (
                ("estimated", False, ("full", "schedule", "refs/heads/main")),
                ("table, pull request", True, ("full", "pull_request", "refs/pull/1/merge")),
                ("table, scheduled", True, ("full", "schedule", "refs/heads/main"))):
            with self.subTest(selection=name):
                graph = Graph(table=table) if tabled else Graph()
                route, event, ref = args
                self.assertEqual(graph.select(route, event=event, ref=ref).returncode, 0, graph.stderr)
                self.assertStepLimits(graph, lambda job: 10 if tabled and job == "test-arm64" else 15)
        # A limit that leaves the test step under 2 minutes is refused by name, and 2 is taken (no
        # deadline test here, whose own term would raise its leg's limit).
        undated = {label: {**rule, "tags": [tag for tag in rule.get("tags", []) if not tag.startswith("deadline:")]}
                   for label, rule in GRAPH.items()}
        for minutes, code in ((16, 1), (17, 0)):
            with self.subTest(limit=minutes):
                short = Partition().table()
                short["limits"]["test-arm64"] = {"ordinary_minutes": minutes, "setup_minutes": 10}
                graph = Graph(undated, table=short)
                self.assertEqual(graph.select("full", event="pull_request").returncode, code, graph.stderr)
                if code:
                    self.assertIn("limit of 16 minutes leaves its test step 1 after its setup of 10 and the 5 minutes "
                                  "after the step (LEG_TAIL_MINUTES), where it needs 2", graph.stderr)
                else:
                    self.assertEqual({leg["step_minutes"] for leg in graph.selection()["legs"]["test-arm64"].values()}, {2})

    def test_a_pair_run_gives_the_daily_step_its_own_limit(self):
        # On a run that owes the daily pair, the test step keeps the limit of a run that owes none,
        # and the pair's minutes past it are the daily step's, so a cut test step and a full daily
        # run still leave the upload and verdict their LEG_TAIL_MINUTES inside the job's limit.
        # The daily step gets at least its own run's estimate (its work twice and the builds).
        table = Partition().table(**{"//a:api_test": {"uncached_seconds": 700}})
        graph = Graph(table=table)
        self.assertEqual(graph.select("full", event="schedule", ref="refs/heads/main", daily_pair="true").returncode,
                         0, graph.stderr)
        limits, steps, dailies = graph.timeouts(), graph.ordinary_timeouts(), graph.daily_timeouts()
        self.assertEqual(set(dailies), set(limits))
        for job, legs in graph.selection()["legs"].items():
            setup, ordinary_limit, pair_limit = (10, 40, 70) if job == "test-arm64" else (15, None, None)
            for n, leg in legs.items():
                key = f"{job}-{n}"
                with self.subTest(leg=key):
                    deadline = 3600 if "//a:arm2_test" in leg["labels"] else 0
                    ordinary = max(ordinary_limit or self.expected_minutes(leg, setup=setup),
                                   60 + setup + 15 + 5 if deadline else 0)
                    daily = max((pair_limit or 0) - ordinary, self.expected_minutes(leg, setup=0))
                    self.assertEqual((steps[key], dailies[key], limits[key]),
                                     (ordinary - setup - 5, daily, ordinary + daily))
                    self.assertEqual(leg["step_minutes"], steps[key])
                    self.assertEqual(setup + steps[key] + dailies[key] + 5, limits[key])
        # A run that owes no pair has no daily step, and no daily limit.
        ordinary = Graph(table=table)
        self.assertEqual(ordinary.select("full", event="schedule", ref="refs/heads/main",
                                         daily_pair="false").returncode, 0, ordinary.stderr)
        self.assertEqual(ordinary.daily_timeouts(), {})
        # A pair whose daily step GitHub's cap would leave under 2 minutes is refused by name.
        capped = Partition().table(**{"//a:api_test": {"uncached_seconds": 700}})
        capped["limits"]["test-arm64"] = {"ordinary_minutes": 359, "pair_minutes": 360, "setup_minutes": 10}
        refused = Graph(table=capped)
        self.assertEqual(refused.select("full", event="schedule", ref="refs/heads/main", daily_pair="true").returncode,
                         1, refused.stderr)
        self.assertIn("leaves its daily step 1 minutes after its ordinary run's 359", refused.stderr)

    def test_a_stalled_leg_is_cut_at_its_limit(self):
        # A leg whose tests are expected to take 600 s, its class's setup of 15 minutes: 15 + 20 +
        # 15 = 50 minutes, the timeout-minutes its job reads (ci_route_test), after which GitHub
        # cancels it and ci-ok fails the run. A leg that hangs is cut at 50 minutes, not after 360.
        table = Partition().table(**{label: {"uncached_seconds": 600 if label == "//x:x86_test" else 1}
                                     for label in X86 + IMAGE + ["//x:x86_slow_test"]})
        graph = Graph(table=table)
        self.assertEqual(graph.select("full", event="pull_request").returncode, 0, graph.stderr)
        legs = graph.selection()["legs"]["test-x86_64"]
        n, leg = next((n, leg) for n, leg in legs.items() if "//x:x86_test" in leg["labels"])
        self.assertGreaterEqual(leg["predicted_test_seconds"], 600)
        limit = graph.timeouts()[f"test-x86_64-{n}"]
        self.assertEqual(limit, self.expected_minutes(leg))
        # A leg still running at that limit is over it: its run of 60 minutes would be cut.
        self.assertLess(limit, 60)

    def test_a_leg_of_many_short_tests_is_cut_by_its_expected_seconds(self):
        # Forty one-CPU x86_64 tests of 60 s run four at a time: one leg of 600 s, cut at 15 + 20 +
        # 15 = 50 minutes. Its tests' summed 2,400 s would give it 110, past the hour a stalled leg
        # is cut within.
        labels = [f"//s:short_{n:02d}_test" for n in range(40)]
        graph = Graph(graph={label: {"kind": "sh_test", "tags": ["x86_64"]} for label in labels},
                      table={"targets": {label: {"uncached_seconds": 60} for label in labels}})
        self.assertEqual(graph.select("group", event="merge_group").returncode, 0, graph.stderr)
        legs = graph.selection()["legs"]["test-x86_64"]
        self.assertEqual({n: entry["predicted_test_seconds"] for n, entry in legs.items()}, {"1": 600})
        self.assertEqual(graph.timeouts()["test-x86_64-1"], 50)

    def test_manifest(self):
        graph = Graph()
        self.assertEqual(graph.select("pull_request", impacted=EVERYTHING).returncode, 0, graph.stderr)
        selection = graph.selection()
        self.assertEqual({key: selection[key] for key in ("run_id", "run_attempt", "head_sha", "route", "complete")},
                         {"run_id": "46000000001", "run_attempt": "2", "head_sha": SHA, "route": "pull_request",
                          "complete": True})
        self.assertEqual(sorted(selection["legs"]), ["test-arm64", "test-browser", "test-x86_64"])
        bad = dict(GRAPH)
        bad["//a:arm_test"] = {"kind": "go_test", "tags": ["deadline:90", "deadline:120"]}
        refused = Graph(bad)
        self.assertEqual(refused.select("full", event="schedule").returncode, 1)
        self.assertIn("//a:arm_test carries the deadline tags", refused.stderr)


class Image(unittest.TestCase):
    """test-x86_64's image leg, its last: every selected reader of the listener image and nothing
    else, so it alone builds the image (ci-leg.sh prepare) and no other leg waits for it."""

    def placements(self, graph):
        """Each selected label, with every (job, leg) whose part holds it."""
        where = {}
        for job, entries in graph.selection()["legs"].items():
            for leg, entry in entries.items():
                for label in entry["labels"]:
                    where.setdefault(label, []).append((job, leg))
        return where

    def test_a_reader_of_either_image_runs_in_the_image_leg_alone(self):
        graph = Graph()
        self.assertEqual(graph.select("full", event="schedule", ref="refs/heads/main").returncode, 0, graph.stderr)
        where = self.placements(graph)
        image_leg = graph.image_leg()
        self.assertEqual(graph.leg_numbers()["test-x86_64"][-1], int(image_leg))
        for label in IMAGE:
            self.assertEqual(where[label], [("test-x86_64", image_leg)], label)
        self.assertEqual(graph.selection()["legs"]["test-x86_64"][image_leg]["labels"], IMAGE)
        self.assertEqual((graph.out / f"parts/test-x86_64-{image_leg}.txt").read_text().splitlines(), IMAGE)
        # The near miss reads no image, so it is an ordinary x86_64 test in another leg.
        self.assertEqual(len(where["//x:smoke_name_test"]), 1)
        self.assertEqual(where["//x:smoke_name_test"][0][0], "test-x86_64")
        self.assertNotEqual(where["//x:smoke_name_test"][0][1], image_leg)

    def test_with_a_reader_the_other_x86_64_tests_pack_into_the_legs_before_it(self):
        others = [f"//x:other_{n:02d}_test" for n in range(50)]
        fixture = {label: {"kind": "sh_test", "tags": ["x86_64"]} for label in others}
        fixture.update({label: GRAPH[label] for label in IMAGE})
        # Without the table the fifty take thirteen waves of 60 s four at a time, past LEG_SECONDS on
        # one leg: two legs; with it, thirteen waves of 10 s: one.
        for table, before in ((None, 2), ({"targets": {label: {"uncached_seconds": 10} for label in others + IMAGE}}, 1)):
            with self.subTest(table=table is not None):
                graph = Graph(graph=fixture, table=table)
                self.assertEqual(graph.select("group", event="merge_group").returncode, 0, graph.stderr)
                legs = graph.selection()["legs"]["test-x86_64"]
                self.assertEqual(graph.leg_numbers()["test-x86_64"], list(range(1, before + 2)))
                image_leg = graph.image_leg()
                self.assertEqual(image_leg, str(before + 1))
                self.assertEqual(legs[image_leg]["labels"], IMAGE)
                rest = [label for number, entry in legs.items() if number != image_leg for label in entry["labels"]]
                self.assertEqual(sorted(rest), others)
                self.assertTrue(all(legs[str(n)]["labels"] for n in range(1, before + 1)), legs)
                # The two readers run at once: the leg ends with the longer one.
                self.assertEqual(legs[image_leg]["predicted_test_seconds"], 60 if table is None else 10)

    def test_without_a_reader_there_is_no_image_leg(self):
        others = [f"//x:other_{n:02d}_test" for n in range(45)]
        fixture = {label: {"kind": "sh_test", "tags": ["x86_64"]} for label in others}
        fixture["//x:smoke_name_test"] = GRAPH["//x:smoke_name_test"]
        graph = Graph(graph=fixture)
        self.assertEqual(graph.select("group", event="merge_group").returncode, 0, graph.stderr)
        legs = graph.selection()["legs"]["test-x86_64"]
        # Forty-six tests at 60 s, four at a time, overrun one leg: two legs, dealt in turn, and no
        # leg is the image's.
        self.assertEqual(graph.leg_numbers()["test-x86_64"], [1, 2])
        self.assertEqual(legs["1"]["labels"], others[0::2])
        self.assertEqual(legs["2"]["labels"], others[1::2] + ["//x:smoke_name_test"])

    def test_every_route_that_selects_a_reader_places_it_in_the_image_leg(self):
        fixture = dict(GRAPH)
        # A release-comparison reader: the release route runs it in the image leg too.
        fixture["//packages/envoy/internal/smoke:smoke_test"] = {
            "kind": "go_test", "tags": ["x86_64", "release-comparison"], "env_inherit": ["ENVOY_SMOKE_IMAGE"]}
        smoke = ["//packages/envoy/internal/smoke:smoke_test"]
        for route, kwargs, want in (
            ("pull_request", {"impacted": smoke + ["//x:x86_test"]}, smoke),
            ("pull_request", {"impacted": smoke}, smoke),
            ("group", {"event": "merge_group"}, IMAGE),
            ("full", {"event": "workflow_dispatch", "ref": "refs/heads/main"}, IMAGE),
            ("named", {"job": "test-x86_64", "event": "workflow_dispatch"}, IMAGE),
            ("release", {"event": "workflow_dispatch", "ref": "refs/tags/v1"}, smoke),
        ):
            with self.subTest(route=route, kwargs=kwargs):
                graph = Graph(fixture)
                self.assertEqual(graph.select(route, **kwargs).returncode, 0, graph.stderr)
                where = self.placements(graph)
                image_leg = graph.image_leg()
                self.assertIn(int(image_leg), graph.leg_numbers()["test-x86_64"])
                self.assertEqual(graph.selection()["legs"]["test-x86_64"][image_leg]["labels"], want)
                self.assertEqual({label: where[label] for label in want},
                                 {label: [("test-x86_64", image_leg)] for label in want})

    def test_the_held_port_image_target_is_built_by_its_readers_leg_and_never_selected(self):
        # The held-port image's target inherits both image variables, so it reads the listener
        # image; tagged ci-shared-image, as the listener image's own target is, no route selects
        # it, and only ci-leg.sh prepare builds it, once, in the image leg of its readers. Its
        # readers hold it in their data, so a change to it reaches them.
        held_port = "//packages/envoy/infra/host/heldportwrapper:heldport_image"
        reader = "//packages/envoy/infra/host:host_pulumilive_test"
        fixture = dict(GRAPH)
        fixture[reader] = {**GRAPH[reader], "data": [held_port]}
        image_target = {"kind": "sh_test", "tags": ["ci-shared-image", "no-sandbox", "requires-network", "x86_64"],
                        "env_inherit": ["ENVOY_SMOKE_HELD_PORT_IMAGE", "ENVOY_SMOKE_IMAGE"]}
        for route, kwargs, readers in (
            ("pull_request", {"impacted": [held_port, reader]}, [reader]),
            ("group", {"event": "merge_group"}, IMAGE),
            ("full", {"event": "schedule", "ref": "refs/heads/main"}, IMAGE),
            ("named", {"job": "test-x86_64", "event": "workflow_dispatch"}, IMAGE),
        ):
            with self.subTest(route=route):
                graph = Graph({**fixture, held_port: image_target})
                self.assertEqual(graph.select(route, **kwargs).returncode, 0, graph.stderr)
                where = self.placements(graph)
                self.assertNotIn(held_port, where)
                image_leg = graph.image_leg()
                self.assertEqual(graph.selection()["legs"]["test-x86_64"][image_leg]["labels"], readers)
                # The control: without the tag the target is selected, a reader of the listener
                # image in the image leg, which its ordinary run would build a second time.
                untagged = Graph({**fixture, held_port: {**image_target, "tags": image_target["tags"][1:]}})
                self.assertEqual(untagged.select(route, **kwargs).returncode, 0, untagged.stderr)
                self.assertEqual(self.placements(untagged)[held_port], [("test-x86_64", untagged.image_leg())])

    def test_every_selected_label_is_in_exactly_one_leg(self):
        for route, kwargs in (("pull_request", {"impacted": EVERYTHING}), ("group", {"event": "merge_group"}),
                              ("full", {"event": "schedule", "ref": "refs/heads/main"}),
                              ("named", {"job": "test-x86_64", "event": "workflow_dispatch"})):
            with self.subTest(route=route):
                graph = Graph()
                self.assertEqual(graph.select(route, **kwargs).returncode, 0, graph.stderr)
                where = self.placements(graph)
                self.assertEqual({label: legs for label, legs in where.items() if len(legs) != 1}, {})
                self.assertLessEqual(set(IMAGE), set(where))
                for job, entries in graph.selection()["legs"].items():
                    for leg, entry in entries.items():
                        self.assertEqual((graph.out / f"parts/{job}-{leg}.txt").read_text().splitlines(),
                                         entry["labels"], (job, leg))

    def test_a_reader_outside_the_x86_64_class_refuses(self):
        for label, tags in (("//a:arm_test", []),
                            ("//packages/dispatch:e2e_full_shard_1", ["browser", "x86_64", "e2e-lane:full", "e2e-shard:1"])):
            with self.subTest(label=label):
                fixture = dict(GRAPH)
                fixture[label] = {"kind": "sh_test", "tags": tags, "env_inherit": ["ENVOY_SMOKE_HELD_PORT_IMAGE"]}
                graph = Graph(fixture)
                self.assertEqual(graph.select("full", event="schedule").returncode, 1)
                self.assertIn(f"{label} inherits ENVOY_SMOKE_HELD_PORT_IMAGE and runs in the "
                              f"{'arm64' if not tags else 'browser'} class", graph.stderr)


class LegCounts(unittest.TestCase):
    """Each test job's matrix is the `legs` output: the legs its class's selection needs, at least
    one, never more than the job's maximum, so a run starts no leg its selection leaves empty but a
    class's one empty leg."""

    def many(self, count, tags, seconds=600):
        labels = [f"//many:{'_'.join(tags) or 'arm'}_{n:02d}" for n in range(count)]
        identity = (lambda n: [f"e2e-project:many-{n}"]) if "browser" in tags else (lambda n: [])
        graph = {label: {"kind": "sh_test", "tags": tags + identity(n)} for n, label in enumerate(labels)}
        return graph, {label: {"uncached_seconds": seconds} for label in labels}

    def test_a_tiny_selection_starts_one_leg_a_class(self):
        graph = Graph()
        self.assertEqual(graph.select("pull_request", impacted=["//a:arm_test"]).returncode, 0, graph.stderr)
        self.assertEqual(graph.leg_numbers(), {"test-arm64": [1], "test-x86_64": [1], "test-browser": [1]})
        self.assertEqual(graph.selection()["legs"]["test-arm64"]["1"]["labels"], ["//a:arm_test"])
        for job in ("test-x86_64", "test-browser"):
            self.assertEqual(graph.selection()["legs"][job], {"1": graph.selection()["legs"][job]["1"]})
            self.assertEqual(graph.selection()["legs"][job]["1"]["labels"], [])
            self.assertEqual((graph.out / f"parts/{job}-1.txt").read_text(), "")
        self.assertEqual(set(graph.timeouts()), {"test-arm64-1", "test-x86_64-1", "test-browser-1"})

    def test_an_empty_class_takes_one_empty_leg(self):
        # A named test-x86_64 dispatch selects nothing of the other two classes: each still takes one
        # leg, since GitHub fails a job whose matrix has no row, and that leg's part is empty.
        graph = Graph()
        self.assertEqual(graph.select("named", job="test-x86_64", event="workflow_dispatch").returncode, 0,
                         graph.stderr)
        for job in ("test-arm64", "test-browser"):
            self.assertEqual(graph.leg_numbers()[job], [1], job)
            self.assertEqual(list(graph.selection()["legs"][job]), ["1"], job)
            self.assertEqual(graph.selection()["legs"][job]["1"]["labels"], [], job)
            self.assertEqual((graph.out / f"parts/{job}-1.txt").read_text(), "", job)
            self.assertFalse((graph.out / f"parts/{job}-2.txt").exists(), job)

    def test_the_selection_names_the_jobs_its_route_starts(self):
        # Every job keeps its partition entry, an empty leg where the route selected no test of it,
        # so `started` is the one record of which test jobs the route starts, and so owe a reader of
        # the run's evidence an artifact (.github/scripts/leg_selection.py): a named dispatch the job
        # it names, the release route test-x86_64 alone, every other route all three.
        for route, kwargs, want in (
            ("named", {"job": "test-arm64", "event": "workflow_dispatch"}, ["test-arm64"]),
            ("named", {"job": "test-x86_64", "event": "workflow_dispatch"}, ["test-x86_64"]),
            ("release", {"event": "workflow_dispatch", "ref": "refs/tags/v1"}, ["test-x86_64"]),
            ("full", {"event": "schedule", "ref": "refs/heads/main"}, sorted(JOBS)),
            ("group", {"event": "merge_group"}, sorted(JOBS)),
            ("pull_request", {"impacted": ["//a:arm_test"]}, sorted(JOBS)),
        ):
            with self.subTest(route=route, kwargs=kwargs):
                graph = Graph()
                self.assertEqual(graph.select(route, **kwargs).returncode, 0, graph.stderr)
                self.assertEqual(graph.selection()["started"], want)
                self.assertEqual(sorted(graph.selection()["legs"]), sorted(JOBS))

    def test_leg_counts_never_exceed_the_maximum(self):
        # Forty exclusive tests of ten minutes each in every class need forty legs, since any two
        # overrun a leg: each job takes its maximum.
        fixture, rows = {}, {}
        for tags in (["exclusive"], ["exclusive", "x86_64"], ["browser", "exclusive"]):
            graph, times = self.many(40, tags)
            fixture.update(graph)
            rows.update(times)
        graph = Graph(graph=fixture, table={"targets": rows})
        self.assertEqual(graph.select("group", event="merge_group").returncode, 0, graph.stderr)
        self.assertEqual(graph.leg_numbers(), {job: list(range(1, MOST[job] + 1)) for job in JOBS})
        self.assertEqual({job: len(graph.selection()["legs"][job]) for job in JOBS}, MOST)
        self.assertIn("40 tests over 12 leg(s) of at most 12", graph.stderr)
        # With readers of the image, the other x86_64 tests take one leg fewer and the image leg is
        # the maximum's last.
        fixture.update({label: GRAPH[label] for label in IMAGE})
        rows.update({label: {"uncached_seconds": 600} for label in IMAGE})
        readers = Graph(graph=fixture, table={"targets": rows})
        self.assertEqual(readers.select("group", event="merge_group").returncode, 0, readers.stderr)
        self.assertEqual(readers.leg_numbers()["test-x86_64"], list(range(1, MOST["test-x86_64"] + 1)))
        self.assertEqual(readers.image_leg(), str(MOST["test-x86_64"]))
        self.assertEqual(readers.selection()["legs"]["test-x86_64"][readers.image_leg()]["labels"], IMAGE)
        placed = [label for entry in readers.selection()["legs"]["test-x86_64"].values() for label in entry["labels"]]
        self.assertCountEqual(placed, [label for label in fixture if "x86_64" in fixture[label].get("tags", [])])

    def test_short_tests_take_no_leg_of_their_own_beside_a_longer_test(self):
        # A class of one 1,500 s test and three short ones: the short ones run beside the long one,
        # so one leg ends with it, and a second would end no sooner.
        fixture = {"//long:a_test": {"kind": "sh_test"}, **{f"//short:{n}_test": {"kind": "sh_test"} for n in range(3)}}
        rows = {"//long:a_test": {"uncached_seconds": 1500}, **{f"//short:{n}_test": {"uncached_seconds": 20}
                                                                  for n in range(3)}}
        graph = Graph(graph=fixture, table={"targets": rows})
        self.assertEqual(graph.select("group", event="merge_group").returncode, 0, graph.stderr)
        legs = graph.selection()["legs"]["test-arm64"]
        self.assertEqual(graph.leg_numbers()["test-arm64"], [1])
        self.assertEqual(legs["1"]["labels"], ["//long:a_test"] + [f"//short:{n}_test" for n in range(3)])
        self.assertEqual(legs["1"]["predicted_test_seconds"], 1500)

    def test_a_leg_prepare_tag_outside_x86_64_and_browser_refuses(self):
        for tag in ("leg-prepare:dispatch-host", "leg-prepare:docs-chromium"):
            with self.subTest(tag=tag):
                fixture = dict(GRAPH)
                fixture["//a:arm_test"] = {"kind": "go_test", "tags": [tag]}
                graph = Graph(fixture)
                self.assertEqual(graph.select("full", event="schedule").returncode, 1, graph.stderr)
                self.assertIn(f"//a:arm_test carries {tag} and runs in the arm64 class, but only a test-x86_64 or "
                              f"test-browser leg makes a leg-prepare preparation", graph.stderr)
        # The controls: the same tag on an x86_64 or a browser test is that leg's preparation.
        for tags, job in ((["x86_64"], "test-x86_64"), (["browser", "e2e-project:p"], "test-browser")):
            fixture = {"//a:prepared_test": {"kind": "sh_test", "tags": tags + ["leg-prepare:dispatch-host"]}}
            graph = Graph(fixture)
            self.assertEqual(graph.select("full", event="schedule").returncode, 0, graph.stderr)
            self.assertTrue(graph.selection()["legs"][job]["1"]["dispatch_host"], job)

    def test_a_requires_docker_tag_in_the_browser_class_refuses(self):
        # A test-browser leg runs in a container image with no dockerd, and its job has no canary
        # step: a browser test tagged requires-docker, a selected one or a ci-step one, refuses.
        for label, tags in (("//packages/dispatch:e2e_docker", ["browser", "e2e-project:docker", "requires-docker"]),
                            (CANARY, ["browser", *CANARY_TAGS])):
            with self.subTest(label=label):
                fixture = dict(GRAPH)
                fixture[label] = {"kind": "sh_test", "tags": tags}
                graph = Graph(fixture)
                self.assertEqual(graph.select("full", event="schedule").returncode, 1, graph.stderr)
                self.assertIn(f"{label} carries requires-docker and runs in the browser class, but only a test-arm64 or "
                              f"test-x86_64 leg starts the test Docker and checks its contract", graph.stderr)
                self.assertFalse((graph.out / "selection.json").exists())
        # The controls: the same tag on an arm64 or an x86_64 test is that leg's docker fact.
        for tags, job in (([], "test-arm64"), (["x86_64"], "test-x86_64")):
            graph = Graph({"//d:docker_test": {"kind": "sh_test", "tags": tags + ["requires-docker"]}})
            self.assertEqual(graph.select("full", event="schedule").returncode, 0, graph.stderr)
            self.assertTrue(graph.selection()["legs"][job]["1"]["docker"], job)


class SlowTag(unittest.TestCase):
    def test_the_table_does_not_place_a_test(self):
        # select reads the tags alone: a fast row tagged slow is still left off a pull request, and
        # a slow untagged row still runs on one.
        table = {"targets": {"//a:arm_test": {"uncached_seconds": 900}, "//a:slow_test": {"uncached_seconds": 1}}}
        graph = Graph(table=table)
        self.assertEqual(graph.select("pull_request", impacted=["//a:arm_test", "//a:slow_test"]).returncode, 0,
                         graph.stderr)
        selected = {label for leg in graph.selection()["legs"]["test-arm64"].values() for label in leg["labels"]}
        self.assertIn("//a:arm_test", selected)
        self.assertNotIn("//a:slow_test", selected)
        # The group keeps it.
        group = Graph(table=table)
        self.assertEqual(group.select("group", event="merge_group").returncode, 0, group.stderr)
        self.assertIn("//a:slow_test", group.labels("test-arm64"))


class Impacted(unittest.TestCase):
    def git(self, *args, cwd):
        env = {**{k: v for k, v in os.environ.items() if not k.startswith("GIT_")},
               "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": "/dev/null", "GIT_AUTHOR_NAME": "T",
               "GIT_AUTHOR_EMAIL": "t@example.invalid", "GIT_COMMITTER_NAME": "T",
               "GIT_COMMITTER_EMAIL": "t@example.invalid"}
        return subprocess.run(["git", *args], cwd=cwd, env=env, check=True, capture_output=True, text=True).stdout.strip()

    def repository(self, root, head_version="8.9.0", base_rc=None, head_rc=None, head_files=None):
        repo = root / "repo"
        repo.mkdir()
        self.git("init", "-q", "-b", "main", cwd=repo)
        (repo / "MODULE.bazel").write_text("module(name = 'x')\n")
        (repo / ".bazelversion").write_text("8.9.0\n")
        if base_rc is not None:
            (repo / ".bazelrc").write_text(base_rc)
        self.git("add", ".", cwd=repo)
        self.git("commit", "-q", "-m", "base", cwd=repo)
        base = self.git("rev-parse", "HEAD", cwd=repo)
        (repo / ".bazelversion").write_text(head_version + "\n")
        if head_rc is not None:
            (repo / ".bazelrc").write_text(head_rc)
        for path, text in (head_files or {}).items():
            (repo / path).parent.mkdir(parents=True, exist_ok=True)
            (repo / path).write_text(text)
        (repo / "a.txt").write_text("change\n")
        self.git("add", ".", cwd=repo)
        self.git("commit", "-q", "-m", "head", cwd=repo)
        return repo, base

    def fakes(self, root):
        log = root / "calls.log"
        diff = root / "bazel-diff"
        diff.write_text(textwrap.dedent(f'''\
            #!/usr/bin/env bash
            echo "bazel-diff $* (in $PWD)" >> {log}
            case $1 in
              generate-hashes) echo '{{}}' > "${{@: -1}}" ;;
              get-impacted-targets) printf '//a:one //a:two\\n//b:three\\n' > "${{@: -1}}" ;;
            esac
        '''))
        bazel = root / "bazel"
        bazel.write_text(f'#!/usr/bin/env bash\necho "bazel $* (in $PWD)" >> {log}\n')
        for tool in (diff, bazel):
            tool.chmod(0o755)
        return {**os.environ, "BAZEL": str(bazel), "BAZEL_DIFF": str(diff), "RUNNER_TEMP": str(root)}, log

    def test_bazel_diff_over_a_worktree_of_the_base(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            repo, base = self.repository(root)
            env, log = self.fakes(root)
            out = root / "impacted.txt"
            result = subprocess.run(["bash", str(IMPACTED), base, str(out)], cwd=repo, env=env, capture_output=True, text=True)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertEqual(out.read_text().splitlines(), ["//a:one", "//a:two", "//b:three"])
            calls = log.read_text().splitlines()
            self.assertEqual(len(calls), 4, calls)
            self.assertRegex(calls[0], r"^bazel-diff generate-hashes --workspacePath \S+/impacted\.\w+/base --bazelPath \S+ "
                                       r"--partialGraph \S+/base\.json ")
            self.assertRegex(calls[1], r"^bazel-diff generate-hashes --workspacePath " + str(repo) + r" --bazelPath \S+ "
                                       r"--partialGraph --baseHashes \S+/base\.json --partialGraphRebuildPattern go\.mod "
                                       r"--partialGraphRebuildPattern go\.sum --partialGraphRebuildPattern go\.work\.sum \S+/head\.json")
            self.assertRegex(calls[2], r"^bazel-diff get-impacted-targets --startingHashes \S+/base\.json --finalHashes "
                                       r"\S+/head\.json --output \S+/impacted\.txt")
            self.assertRegex(calls[3], r"^bazel clean --expunge \(in \S+/base\)")
            # The base's worktree is gone, and so is the scratch directory.
            self.assertEqual(self.git("worktree", "list", "--porcelain", cwd=repo).count("worktree "), 1)
            self.assertEqual(sorted(p.name for p in root.iterdir() if p.is_dir() and p.name.startswith("impacted.")), [])

    def test_base_hashes_with_head_home_rc_and_refuses_an_undefined_config(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            home = root / "home"
            home.mkdir()
            setup = HERE.parents[1] / "actions" / "setup-bazel"
            env = {**os.environ, "HOME": str(home), "RUNNER_TEMP": str(root)}
            subprocess.run(["bash", str(setup / "home-rc.sh")], env=env, check=True, capture_output=True, text=True)
            sandbox = subprocess.run(["bash", str(setup / "sandbox-rc.sh")], env=env, check=True,
                                     capture_output=True, text=True).stdout
            home_rc = home / ".bazelrc"
            home_rc.write_text(home_rc.read_text() + sandbox)
            checkout = HERE.parents[2]
            head_rc = (checkout / ".bazelrc").read_text()
            head_files = {path.relative_to(checkout).as_posix(): path.read_text()
                          for path in (checkout / "bazel/rc").glob("*.bazelrc")}
            repo, base = self.repository(root, base_rc="build:ci --verbose_failures\n", head_rc=head_rc,
                                         head_files=head_files)
            bazel = root / "bazel"
            log = root / "bazel.log"
            bazel.write_text(textwrap.dedent(r'''
                #!/usr/bin/env python3
                import json, os, pathlib, sys
                args = sys.argv[1:]
                command = next((arg for arg in args if not arg.startswith("-")), "")
                build_commands = {"aquery", "build", "clean", "coverage", "cquery", "fetch", "info", "run", "test"}
                applies = {"always", "common", command}
                if command in build_commands:
                    applies.add("build")
                defined, configs = set(), []
                home_options = 0
                # Bazel reads an imported file's lines in the import's place, and stops where one
                # is missing.
                def lines(rc):
                    for line in rc.read_text().splitlines():
                        fields = line.split()
                        if len(fields) == 2 and fields[0] == "import" and fields[1].startswith("%workspace%/"):
                            imported = pathlib.Path(fields[1][len("%workspace%/"):])
                            if not imported.exists():
                                print(f"ERROR: {rc} imports {imported}, which does not exist", file=sys.stderr)
                                sys.exit(2)
                            yield from lines(imported)
                        else:
                            yield line
                for rc in (pathlib.Path(".bazelrc"), pathlib.Path(os.environ["HOME"]) / ".bazelrc"):
                    if not rc.exists():
                        continue
                    for line in lines(rc):
                        fields = line.split()
                        if not fields or fields[0].startswith("#"):
                            continue
                        if ":" in fields[0]:
                            defined.add(fields[0].split(":", 1)[1])
                            continue
                        if fields[0] not in applies:
                            continue
                        if rc.is_absolute():
                            home_options += 1
                        configs.extend(field[len("--config="):] for field in fields[1:] if field.startswith("--config="))
                configs.extend(arg[len("--config="):] for arg in args if arg.startswith("--config="))
                with open(os.environ["RC_TEST_LOG"], "a") as log:
                    log.write(json.dumps([os.getcwd(), command, home_options]) + "\n")
                for config in configs:
                    if config not in defined:
                        print(f"ERROR: Config value '{config}' is not defined in any .rc file", file=sys.stderr)
                        sys.exit(2)
            ''').lstrip())
            diff = root / "bazel-diff"
            diff.write_text(textwrap.dedent(r'''
                #!/usr/bin/env python3
                import pathlib, subprocess, sys
                args = sys.argv[1:]
                def flag(name):
                    return args[args.index(name) + 1]
                if args[0] == "generate-hashes":
                    for command in (["info", "output_base"], ["version"], ["mod", "graph"],
                                    ["query", "//...:all-targets"], ["info", "workspace"]):
                        result = subprocess.run([flag("--bazelPath"), *command], cwd=flag("--workspacePath"))
                        if result.returncode:
                            sys.exit(result.returncode)
                    pathlib.Path(args[-1]).write_text("{}")
                elif args[0] == "get-impacted-targets":
                    pathlib.Path(flag("--output")).write_text("//p:a_test\n")
                else:
                    sys.exit(2)
            ''').lstrip())
            for tool in (bazel, diff):
                tool.chmod(0o755)
            env.update(BAZEL=str(bazel), BAZEL_DIFF=str(diff), RC_TEST_LOG=str(log))
            out = root / "impacted.txt"
            result = subprocess.run(["bash", str(IMPACTED), base, str(out)], cwd=repo, env=env,
                                    capture_output=True, text=True)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertEqual(out.read_text(), "//p:a_test\n")
            calls = [json.loads(line) for line in log.read_text().splitlines()]
            base_info = [call for call in calls if Path(call[0]).name == "base" and call[1] == "info"]
            expected_options = sum(line.startswith(("common ", "build ")) for line in home_rc.read_text().splitlines())
            self.assertGreater(expected_options, 0)
            self.assertEqual(len(base_info), 2, calls)
            self.assertTrue(all(call[2] == expected_options for call in base_info), calls)
            self.assertTrue(any(call[0] == str(repo) and call[1] == "info" for call in calls), calls)

            home_rc.write_text(home_rc.read_text() + "\ncommon --config=missing_rc_control\n")
            log.unlink()
            out.unlink()
            refused = subprocess.run(["bash", str(IMPACTED), base, str(out)], cwd=repo, env=env,
                                     capture_output=True, text=True)
            self.assertNotEqual(refused.returncode, 0)
            self.assertIn("Config value 'missing_rc_control' is not defined", refused.stderr)
            self.assertFalse(out.exists())
            calls = [json.loads(line) for line in log.read_text().splitlines()]
            self.assertTrue(any(Path(call[0]).name == "base" and call[1] == "info" for call in calls), calls)
            self.assertFalse(any(call[0] == str(repo) for call in calls), calls)

    def test_another_bazel_version_selects_the_whole_graph(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            repo, base = self.repository(root, head_version="9.0.0")
            env, log = self.fakes(root)
            out = root / "impacted.txt"
            result = subprocess.run(["bash", str(IMPACTED), base, str(out)], cwd=repo, env=env, capture_output=True, text=True)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertEqual(out.read_text(), "//...\n")
            self.assertFalse(log.exists())
            missing = subprocess.run(["bash", str(IMPACTED), "f" * 40, str(out)], cwd=repo, env=env,
                                     capture_output=True, text=True)
            self.assertEqual(missing.returncode, 1)
            self.assertIn("is not a commit the checkout holds", missing.stderr)


def tearDownModule():
    for made in Graph.made:
        shutil.rmtree(made, ignore_errors=True)


unittest.main(argv=[sys.argv[0]], verbosity=2)
PY
