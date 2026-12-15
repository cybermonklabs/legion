#!/usr/bin/env bash
# The cases of .github/scripts/ci-targets/targets.py and impacted.sh, run through the real
# programs over a fixture graph a fake `bazel query` answers (and, for impacted.sh, a fake
# bazel-diff over a real git repository), so no Bazel runs here.
#
# select: each route's population (a merge group or the train selects every required test, whatever
# the change reaches; a change to a file a run of ci.yaml executes, or to an option line of
# .bazelrc, selects every test on pull_request, and no other file widens what the graph reaches; every route leaves out
# native-envoy-go and graph-audit; the scheduled full run places every other test but the inners in
# exactly one class population; pull_request leaves out
# slow and merge-group-placement, which every other route keeps; merge-group, train and manual
# main full fixtures leave out merge-group-excluded; pull-request, schedule and named test-x86_64
# fixtures keep e2e_ask_card; the release fixture selects exactly the release-comparison set), the refusals (a
# release-comparison test outside x86_64, a browser test with no identity or two, an arm64 test with a
# leg-prepare tag, and on pull_request an empty answer: an impacted file naming no target of this
# repository, and a change whose impacted targets hold no test, where an empty change passes), the
# legs each class needs (one per LEG_SECONDS of estimated work or per its longest test, at least one,
# never more than the job's maximum, so a tiny selection starts one leg a class and an empty class
# one empty leg), the bootstrap's dealt partition and the table's packed one, each leg's flags and
# daily list, the time limits, the `legs` output every test job builds its matrix from, and the
# manifest and part files every leg validates. Every selected test that inherits ENVOY_SMOKE_IMAGE or
# ENVOY_SMOKE_HELD_PORT_IMAGE runs in test-x86_64's image leg, its last, which holds nothing else and
# exists on every selection that holds a reader, while the other x86_64 tests pack into the legs
# before it; with no such test there is no image leg; every selected label is in exactly one leg; and
# a reader outside the x86_64 class refuses. The arm64 and x86_64 tests tagged host-go pack into legs
# of their own before the class's other tests, the two groups sharing the legs the class's tests would
# take together, unless the split's longest leg would finish later than the class packed together, each
# leg counted with the Go setup it pays, where the class packs together; a leg's host_go fact is
# whether its part holds one; a browser test's tag places nothing. A leg's go_envoy_infra fact is
# whether its part holds a test tagged both go-envoy-infra and host-go, and the first tag without
# the second refuses; its codex and docker_plugin facts whether a public test of its part inherits
# LEGION_TEST_CODEX or ENVOY_INFRA_DOCKER_PLUGIN; each with a planted control, the reader stripped
# of its tag or its declaration.
# slow: every test tagged slow measures above 600 s uncached in the table, a test tagged slow with no
# row or a row at or below it refuses by name, and no test carries both slow and
# merge-group-placement; select places by the tags alone.
# impacted: bazel-diff's invocation over a worktree of the base, the worktree removed after, the
# whole graph where the commits name different Bazel versions, and the head job's actual home rc
# when the base predates its options, with an undefined-config refusal as a negative control.
set -euo pipefail
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
PYTHONDONTWRITEBYTECODE=1 python3 - "$script_dir" <<'PY'
import json
import math
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import textwrap
import unittest

HERE = Path(sys.argv[1])
TARGETS = HERE / "targets.py"
IMPACTED = HERE / "impacted.sh"

FAKE_BAZEL = textwrap.dedent(r'''
    #!/usr/bin/env python3
    """A `bazel query --output=xml --query_file=<file>` over the fixture graph in FAKE_GRAPH,
    answering the shapes targets.py sends, and logging each query to FAKE_LOG."""
    import json, os, re, sys
    from xml.sax.saxutils import quoteattr
    args = sys.argv[1:]
    graph = json.load(open(os.environ["FAKE_GRAPH"]))
    if args[:1] != ["query"] or "--output=xml" not in args:
        sys.exit(f"fake bazel: unexpected command {args}")
    text = open(next(a.split("=", 1)[1] for a in args if a.startswith("--query_file="))).read().strip()
    with open(os.environ["FAKE_LOG"], "a") as log:
        log.write(text + "\n")
    def is_test(label):
        return graph[label]["kind"].endswith("_test")
    def listed(expression):
        return re.findall(r'"([^"]+)"', expression)
    match = re.fullmatch(r'let t = tests\((.*)\) in \$t except attr\(tags, "\\bci-inner\\b", \$t\) except attr\(tags, "\\bci-service-inner\\b", \$t\) except labels\(binaries, kind\("\^rig_binaries rule\$", //\.\.\.\)\)', text, re.S)
    if match:
        universe = match.group(1)
        if universe == "//...":
            labels = [label for label in graph if is_test(label)]
        else:
            labels = listed(universe)
            unknown = [label for label in labels if label not in graph]
            if unknown:
                sys.exit(f"ERROR: no such target {unknown[0]}")
            labels = [label for label in labels if is_test(label)]
        labels = [label for label in labels if not ({"ci-inner", "ci-service-inner"} & set(graph[label].get("tags", [])))]
        rig = {item for rule in graph.values() if rule["kind"] == "rig_binaries" for item in rule.get("binaries", [])}
        labels = [label for label in labels if label not in rig]
    elif text in ('attr(tags, "\\bslow\\b", tests(//...))', 'attr(tags, "\\bmerge-group-placement\\b", tests(//...))'):
        tag = re.search(r'\\b([a-z-]+)\\b', text).group(1)
        labels = [label for label in graph if is_test(label)
                  and any(re.search(r"\b" + re.escape(tag) + r"\b", t) for t in graph[label].get("tags", []))]
    elif text.startswith("set("):
        labels = listed(text)
        if any(not label.startswith("//") for label in labels):
            sys.exit(f"fake bazel: a query loaded an external label: {text}")
    else:
        sys.exit(f"fake bazel: unexpected query {text!r}")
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
    "//a:slow_test": {"kind": "go_test", "tags": ["slow"]},
    # #8816's with_tools_test: @bun_checkout's install in its own data, in its canonical form.
    "//a:api_test": {"kind": "sh_test", "tags": ["daily-compare"],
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
    "//packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test": {
        "kind": "sh_test", "tags": ["x86_64", "merge-group-placement", "release-comparison"]},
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
    # A test whose tests a retained native leg job runs: no route selects it.
    "//packages/envoy/internal/cistore:cistore_test": {"kind": "go_test", "tags": ["native-envoy-go"]},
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
       "//packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test",
       "//packages/envoy/cmd/dispatch:dispatch_twobuild_same_test", "//x:smoke_name_test", "//x:x86_test"]
BROWSER = ["//packages/dispatch:e2e_chromium_bus", "//packages/dispatch:e2e_full_shard_1"]
# The x86_64 tests that read the listener image, which test-x86_64's image leg, its last, alone runs.
IMAGE = ["//packages/envoy/infra/host:host_pulumilive_test", "//packages/envoy/internal/smoke:smoke_test"]
JOBS = ("test-arm64", "test-x86_64", "test-browser")
# The most legs each test job may take: the counts every run took before the count followed the
# selection (targets.py's JOBS), written here so that a change to them is a change to this test.
MOST = {"test-arm64": 12, "test-x86_64": 15, "test-browser": 7}
PLACED = ["//packages/dispatch:e2e_cross_build_previous",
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
# the script beside it, targets.py, ci-leg.sh and the script it runs beside it, and go_legs.py and
# the module it imports. It executes none of the rest: a script named only in a comment or a
# message, a test of a script, and another workflow with its own script.
EXECUTED = [".github/workflows/ci.yaml", ".github/workflows/ci-job-leg.yaml", ".github/actions/setup/action.yml",
            ".github/actions/setup/helper.sh", ".github/scripts/ci-targets/targets.py", ".github/scripts/ci-leg.sh",
            ".github/scripts/leg-evidence.sh", ".github/scripts/go_legs.py", ".github/scripts/go_legs_groups.py"]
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
    ".github/workflows/ci-job-leg.yaml": "jobs:\n  leg:\n    steps:\n      - run: python3 ../../.github/scripts/go_legs.py\n",
    ".github/actions/setup/action.yml": "runs:\n  using: composite\n  steps:\n    - run: '\"${{ github.action_path }}/helper.sh\"'\n      shell: bash\n",
    ".github/actions/setup/helper.sh": "#!/usr/bin/env bash\n",
    ".github/scripts/ci-targets/targets.py": "#!/usr/bin/env python3\n",
    ".github/scripts/ci-leg.sh": "#!/usr/bin/env bash\n# not .github/scripts/commented.sh\nhere=$(dirname \"$0\")\n\"$here/leg-evidence.sh\" \"$@\" ||\n"
                                 "  echo \"::error::read .github/scripts/messaged.sh first\"\n",
    ".github/scripts/leg-evidence.sh": "#!/usr/bin/env bash\n",
    ".github/scripts/go_legs.py": '"""Not .github/scripts/messaged.sh."""\nimport go_legs_groups\n'
                                  'raise SystemExit(f"{go_legs_groups} is .github/scripts/messaged.sh\'s")\n',
    ".github/scripts/go_legs_groups.py": "GROUPS = []\n",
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

    def env(self, event="pull_request", ref="refs/pull/1/merge"):
        return {**os.environ, "BAZEL": str(self.bazel), "FAKE_GRAPH": str(self.graph_path), "FAKE_LOG": str(self.log),
                "GITHUB_OUTPUT": str(self.output), "GITHUB_RUN_ID": "46000000001", "GITHUB_RUN_ATTEMPT": "2",
                "GITHUB_SHA": SHA, "GITHUB_EVENT_NAME": event, "GITHUB_REF": ref}

    def select(self, route, *, job="", impacted=None, event="pull_request", ref="refs/pull/1/merge"):
        args = ["select", "--route", route, "--out", str(self.out)]
        if job:
            args += ["--job", job]
        if impacted is not None:
            path = self.tmp / "impacted.txt"
            path.write_text("".join(f"{line}\n" for line in impacted))
            args += ["--impacted", str(path), "--base", self.base]
        return self.run(args, event=event, ref=ref)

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
                                [l for l in X86 if not l.endswith("e2e_ask_card")] + ["//x:x86_slow_test"], BROWSER,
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
                            [l for l in X86 if not l.endswith("e2e_ask_card")] + ["//x:x86_slow_test"], BROWSER, IMAGE)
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
            want = {"pull_request": set(), "release": set(PLACED) - {
                "//packages/envoy/cmd/dispatch:dispatch_twobuild_same_test"}}.get(route, set(PLACED))
            self.assertEqual(placed, want, route)

    def test_native_envoy_go_is_left_out_of_every_route(self):
        native = "//packages/envoy/internal/cistore:cistore_test"
        for route, kwargs in (("pull_request", {"impacted": EVERYTHING}),
                              ("group", {"impacted": EVERYTHING, "event": "merge_group",
                                         "ref": "refs/heads/gh-readonly-queue/main/pr-1-abc"}),
                              ("full", {"event": "schedule", "ref": "refs/heads/main"}),
                              ("named", {"job": "test-arm64", "event": "workflow_dispatch", "ref": "refs/heads/feature"})):
            graph = Graph()
            self.assertEqual(graph.select(route, **kwargs).returncode, 0, graph.stderr)
            self.assertNotIn(native, [label for job in JOBS for label in graph.labels(job)], route)
            if route != "named":
                self.assertIn("//a:arm_test", graph.labels("test-arm64"), route)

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
            ("named", {"job": "envoy-go-legs", "event": "workflow_dispatch"}, False),
            ("named", {"job": "envoy-go-race-docs", "event": "workflow_dispatch"}, False),
        ):
            with self.subTest(route=route, kwargs=kwargs):
                graph = Graph(graph=fixture)
                self.assertEqual(graph.select(route, **kwargs).returncode, 0, graph.stderr)
                selected = [label for job in JOBS for label in graph.labels(job)]
                self.assertNotIn(image, selected)
                self.assertEqual(control in selected, expect_control)

    def test_every_test_is_in_exactly_one_class_population(self):
        # Every test that is neither ci-inner nor graph-audit is in exactly one class population,
        # never two or none: the scheduled full run keeps every placement. A native-envoy-go test is
        # the retained native legs' until those jobs move to Bazel, so it is in none either.
        graph = Graph()
        self.assertEqual(graph.select("full", event="schedule", ref="refs/heads/main").returncode, 0, graph.stderr)
        placed = [label for job in JOBS for label in graph.labels(job)]
        left_out = {"ci-inner", "graph-audit", "native-envoy-go"}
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
                                    [l for l in X86 if not l.endswith("e2e_ask_card")] + ["//x:x86_slow_test"], BROWSER,
                                    IMAGE)

    def test_a_change_to_what_the_run_executes_selects_every_test(self):
        # A change reaching only //a:arm_test through the graph selects every test the route can
        # select when it touches a file a run of ci.yaml executes, on a pull request.
        for path in [*EXECUTED, *EXECUTION_DATA]:
            graph = Graph()
            graph.change(path)
            self.assertEqual(graph.select("pull_request", impacted=["//a:arm_test"]).returncode, 0, graph.stderr)
            self.assertIn("tests(//...)", graph.queries()[0], path)
            self.assertIn(path, graph.stderr, path)
            self.assertSelected(graph, ARM, X86_PR, BROWSER, IMAGE)
        # Any other file reaches only the targets the graph says it reaches: a script named in a
        # comment alone, a script's test, and another workflow with its own script.
        for path in NOT_EXECUTED:
            graph = Graph()
            graph.change(path)
            self.assertEqual(graph.select("pull_request", impacted=["//a:arm_test"]).returncode, 0, graph.stderr)
            self.assertSelected(graph, ["//a:arm_test"], [], [])
            self.assertNotIn("every test is selected", graph.stderr, path)
        # No change at all widens nothing either.
        unchanged = Graph()
        self.assertEqual(unchanged.select("pull_request", impacted=["//a:arm_test"]).returncode, 0, unchanged.stderr)
        self.assertSelected(unchanged, ["//a:arm_test"], [], [])
        missing = Graph()
        self.assertEqual(missing.run(["select", "--route", "pull_request", "--impacted", str(missing.tmp / "x"),
                                      "--out", str(missing.out)]).returncode, 1)
        self.assertIn("pass --impacted and --base", missing.stderr)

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

    def test_named_takes_the_whole_class_of_its_job(self):
        graph = Graph()
        result = graph.select("named", job="test-x86_64", event="workflow_dispatch", ref="refs/heads/feature")
        self.assertEqual(result.returncode, 0, graph.stderr)
        self.assertSelected(graph, [], X86 + ["//x:x86_slow_test"], [], IMAGE)
        native = Graph()
        self.assertEqual(native.select("named", job="envoy-go-race-docs", event="workflow_dispatch").returncode, 0)
        self.assertSelected(native, [], [], [])
        self.assertEqual(native.queries(), [])
        unknown = Graph()
        self.assertEqual(unknown.select("named", job="lint").returncode, 1)
        self.assertIn("no job a dispatch can name", unknown.stderr)

    def test_release_selects_exactly_the_release_comparison_set(self):
        graph = Graph()
        self.assertEqual(graph.select("release", event="workflow_dispatch", ref="refs/tags/v1").returncode, 0, graph.stderr)
        self.assertSelected(graph, [], ["//packages/dispatch:e2e_cross_build_previous",
                                        "//packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test"], [])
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
        # 25 tests at the default 60 s are 1,500 s of work: three legs of LEG_SECONDS, dealt in turn.
        labels = [f"//extra:test_{n:02d}" for n in range(25)]
        graph = Graph(graph={label: {"kind": "sh_test"} for label in labels})
        self.assertEqual(graph.select("full", event="schedule", ref="refs/heads/main").returncode, 0, graph.stderr)
        legs = graph.selection()["legs"]["test-arm64"]
        self.assertEqual([legs[str(n)]["labels"] for n in range(1, 4)], [labels[0::3], labels[1::3], labels[2::3]])
        self.assertEqual(graph.leg_numbers(), {"test-arm64": [1, 2, 3], "test-x86_64": [1], "test-browser": [1]})
        for job, numbers in graph.leg_numbers().items():
            self.assertEqual(set(graph.selection()["legs"][job]), {str(n) for n in numbers})
            for n in numbers:
                part = (graph.out / f"parts/{job}-{n}.txt").read_text().splitlines()
                self.assertEqual(part, graph.selection()["legs"][job][str(n)]["labels"])
        self.assertIn("dealt in turn", graph.stderr)
        self.assertIn("//extra:test_00", graph.stderr)
        self.assertIn("no table", graph.stderr)
        for leg in legs.values():
            self.assertEqual(leg["predicted_test_seconds"], 60 * len(leg["labels"]))

    def table(self, **overrides):
        rows = {label: {"uncached_seconds": 10} for label in EVERYTHING}
        rows.update(overrides)
        return {"targets": rows, "limits": {"test-arm64": {"ordinary_minutes": 40, "pair_minutes": 70, "setup_minutes": 10}}}

    def test_packed_partition_is_longest_processing_time_first(self):
        table = self.table(**{"//a:api_test": {"uncached_seconds": 500}, "//a:arm2_test": {"uncached_seconds": 300},
                              "//a:arm_test": {"uncached_seconds": 250}, "//b:wrapped_test": {"uncached_seconds": 100},
                              "//.github/scripts:disk_watch_test": {"uncached_seconds": 90}, "//a:slow_test": {"uncached_seconds": 60}})
        graph = Graph(table=table)
        self.assertEqual(graph.select("full", event="schedule", ref="refs/heads/main").returncode, 0, graph.stderr)
        legs = graph.selection()["legs"]["test-arm64"]
        # 1,300 s of work over LEG_SECONDS: three legs, the longest test first onto the least-loaded.
        self.assertEqual(sorted(legs, key=int), ["1", "2", "3"])
        self.assertEqual([legs[str(n)]["labels"] for n in range(1, 4)],
                         [["//a:api_test"], ["//.github/scripts:disk_watch_test", "//a:arm2_test"],
                          ["//a:arm_test", "//a:slow_test", "//b:wrapped_test"]])
        self.assertEqual([legs[str(n)]["predicted_test_seconds"] for n in range(1, 4)], [500, 390, 410])
        self.assertIn("packed by", graph.stderr)

    def test_packing_places_excess_work_on_the_least_loaded_leg(self):
        labels = [f"//extra:test_{n:02d}" for n in range(13)]
        fixture = {label: {"kind": "sh_test"} for label in labels}
        rows = {label: {"uncached_seconds": 900 if n == 0 else 100} for n, label in enumerate(labels)}
        graph = Graph(graph=fixture, table={"targets": rows})
        self.assertEqual(graph.select("group", event="merge_group").returncode, 0, graph.stderr)
        legs = graph.selection()["legs"]["test-arm64"]
        # 2,100 s over shares of 900 s, the longest test's: three legs, the long test alone in one.
        self.assertEqual(sorted(legs, key=int), ["1", "2", "3"])
        self.assertEqual(legs["1"]["labels"], ["//extra:test_00"])
        self.assertEqual(legs["2"]["labels"], labels[1::2])
        self.assertEqual(legs["3"]["labels"], labels[2::2])
        self.assertEqual(legs["2"]["predicted_test_seconds"], 600)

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
        # p90 of 500, 250, 100, 90, 60 is 500; both 500 s tests get separate legs.
        self.assertEqual([legs[str(n)]["labels"] for n in range(1, 4)],
                         [["//a:api_test"], ["//a:arm2_test"],
                          ["//.github/scripts:disk_watch_test", "//a:arm_test", "//a:slow_test", "//b:wrapped_test"]])
        self.assertIn("::notice::test-arm64: 1 test has no row in .github/ci/test-times.json and is packed at "
                      "500 s, the 90th percentile of the job's rows this run: //a:arm2_test", graph.stderr)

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

    def test_each_leg_records_its_estimated_test_work(self):
        table = self.table(**{"//a:api_test": {"uncached_seconds": 500}})
        graph = Graph(table=table)
        self.assertEqual(graph.select("full", event="schedule", ref="refs/heads/main").returncode, 0, graph.stderr)
        for leg in graph.selection()["legs"]["test-arm64"].values():
            self.assertEqual(leg["predicted_test_seconds"],
                             sum(table["targets"][label]["uncached_seconds"] for label in leg["labels"]))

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
                # No fixture test carries host-go, so no leg restores the host Go caches.
                self.assertFalse(entry["host_go"], entry)
                self.assertEqual(entry["daily"], ["//a:api_test"] if "//a:api_test" in labels else [], entry)
        # The walk loads this repository's labels alone, a wrapper at a time.
        walks = [query for query in graph.queries() if query.startswith("set(")]
        self.assertTrue(walks)
        self.assertTrue(all("@" not in query for query in walks), walks)

    def test_dispatch_build_cache_follows_only_selected_rules_declared_inheritance(self):
        cache = "DISPATCH_BUILD_CACHE"
        consumers = ["//packages/dispatch:e2e_multiprocess",
                     "//packages/dispatch:e2e_cross_build_previous",
                     "//packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test",
                     "//packages/envoy/cmd/dispatch:dispatch_twobuild_first_rollout_gate_test"]
        nonconsumers = ["//packages/envoy/cmd/dispatch:dispatch_twobuild_same_test",
                        "//packages/dispatch:e2e_ask_card"]
        fixture = {label: {"kind": "sh_test", "tags": ["x86_64"], "env_inherit": [cache]}
                   for label in consumers}
        fixture.update({label: {"kind": "sh_test", "tags": ["x86_64"],
                                "env_inherit": ["DISPATCH_BUILD_CACHE_OTHER"]} for label in nonconsumers})
        # A data dependency's inheritance is not the public rule's inheritance.
        fixture["//x:inner"] = {"kind": "sh_test", "tags": ["ci-inner"], "env_inherit": [cache]}
        fixture[nonconsumers[0]]["data"] = ["//x:inner"]
        # Each test measured at LEG_SECONDS takes a leg of its own, so no flag is a neighbour's.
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

    def test_go_envoy_infra_follows_the_tests_tagged_to_read_the_infra_cache(self):
        # Each test measured at LEG_SECONDS takes a leg of its own, so no fact is a neighbour's.
        reads = ["go-envoy-infra", "host-go"]
        readers = ["//packages/envoy/infra:go_vet_live", "//packages/envoy/infra/host:host_pulumilive_test"]
        others = {
            # A host-go test of the infra module whose host go builds only the envoy module's
            # commands, so it declares no read of the infra module's cache.
            "//packages/envoy/infra/topology:topology_test": ["host-go"],
            # A test of the module that runs no host go reads no Go cache.
            "//packages/envoy/infra/gcp:gcp_test": [],
            # A tag whose name only starts as this one's declares nothing.
            "//packages/envoy:other_test": ["go-envoy-infra-old", "host-go"],
        }
        fixture = {label: {"kind": "go_test", "tags": reads} for label in readers}
        fixture.update({label: {"kind": "go_test", "tags": tags} for label, tags in others.items()})
        alone = {"targets": {label: {"uncached_seconds": 600} for label in fixture}}
        graph = Graph(graph=fixture, table=alone)
        self.assertEqual(graph.select("group", event="merge_group").returncode, 0, graph.stderr)
        for label in readers:
            self.assertTrue(self.leg_of(graph, "test-arm64", label)["go_envoy_infra"], label)
        for label in others:
            self.assertFalse(self.leg_of(graph, "test-arm64", label)["go_envoy_infra"], label)

        # The planted control: the same reader without the tag takes a leg that restores nothing.
        untagged = {**fixture, readers[0]: {"kind": "go_test", "tags": ["host-go"]}}
        graph = Graph(graph=untagged, table=alone)
        self.assertEqual(graph.select("group", event="merge_group").returncode, 0, graph.stderr)
        self.assertFalse(self.leg_of(graph, "test-arm64", readers[0])["go_envoy_infra"])
        self.assertTrue(self.leg_of(graph, "test-arm64", readers[1])["go_envoy_infra"])

        # The tag without host-go refuses the selection, naming the test.
        refused = {**fixture, readers[0]: {"kind": "go_test", "tags": ["go-envoy-infra"]}}
        graph = Graph(graph=refused, table=alone)
        self.assertEqual(graph.select("group", event="merge_group").returncode, 1)
        self.assertIn(f"{readers[0]} carries go-envoy-infra and not host-go", graph.stderr)

        # The browser class restores no Go cache, whatever its tests carry.
        browser = {readers[0]: {"kind": "sh_test", "tags": ["browser", "e2e-project:p", *reads]}}
        graph = Graph(graph=browser)
        self.assertEqual(graph.select("group", event="merge_group").returncode, 0, graph.stderr)
        self.assertFalse(self.leg_of(graph, "test-browser", readers[0])["go_envoy_infra"])

        # A leg that holds a host-go test of the module that does not read the cache beside a
        # host-go test of another module restores the host Go caches and not the module's: 600 s
        # of work takes one leg, which both share.
        shared = {"//packages/envoy/infra/topology:topology_test": {"kind": "go_test", "tags": ["host-go"]},
                  "//packages/envoy:other_host_test": {"kind": "go_test", "tags": ["host-go"]}}
        graph = Graph(graph=shared, table={"targets": {label: {"uncached_seconds": 300} for label in shared}})
        self.assertEqual(graph.select("group", event="merge_group").returncode, 0, graph.stderr)
        leg = self.leg_of(graph, "test-arm64", "//packages/envoy/infra/topology:topology_test")
        self.assertEqual(sorted(leg["labels"]), sorted(shared))
        self.assertTrue(leg["host_go"])
        self.assertFalse(leg["go_envoy_infra"])

    def test_each_install_follows_only_selected_rules_declared_inheritance(self):
        # INSTALL_VARIABLES: each install step runs in a leg whose part holds a public test that
        # inherits the variable it provides, and in no other.
        cases = (("codex", "LEGION_TEST_CODEX", "test-arm64", []),
                 ("docker_plugin", "ENVOY_INFRA_DOCKER_PLUGIN", "test-x86_64", ["x86_64"]))
        for fact, variable, job, tags in cases:
            with self.subTest(fact=fact):
                reader, near, wrapper = "//r:reader_test", "//r:near_test", "//r:wrapper_test"
                fixture = {
                    reader: {"kind": "sh_test", "tags": tags, "env_inherit": [variable]},
                    # A variable whose name only starts as this one's provides nothing.
                    near: {"kind": "sh_test", "tags": tags, "env_inherit": [variable + "_SHARED_CASE"]},
                    # A data dependency's inheritance is not the public rule's inheritance.
                    wrapper: {"kind": "sh_test", "tags": tags, "data": ["//r:inner"]},
                    "//r:inner": {"kind": "sh_test", "tags": ["ci-inner"], "env_inherit": [variable]},
                }
                alone = {"targets": {label: {"uncached_seconds": 600} for label in (reader, near, wrapper)}}
                graph = Graph(graph=fixture, table=alone)
                self.assertEqual(graph.select("group", event="merge_group").returncode, 0, graph.stderr)
                self.assertTrue(self.leg_of(graph, job, reader)[fact])
                self.assertFalse(self.leg_of(graph, job, near)[fact])
                self.assertFalse(self.leg_of(graph, job, wrapper)[fact])
                # The planted control: the reader without its declaration takes a leg that installs
                # nothing.
                fixture[reader] = {"kind": "sh_test", "tags": tags}
                graph = Graph(graph=fixture, table=alone)
                self.assertEqual(graph.select("group", event="merge_group").returncode, 0, graph.stderr)
                self.assertFalse(self.leg_of(graph, job, reader)[fact])
                # An empty class installs nothing.
                empty = "test-x86_64" if job == "test-arm64" else "test-arm64"
                self.assertEqual(list(graph.selection()["legs"][empty]), ["1"])
                self.assertFalse(graph.selection()["legs"][empty]["1"][fact])

    def test_namespace_preparation_follows_new_target_tag(self):
        label = "//new:namespace_test"
        for tags, expected in ((["requires-userns"], True), ([], False)):
            with self.subTest(tags=tags):
                graph = Graph(graph={label: {"kind": "sh_test", "tags": tags}})
                self.assertEqual(graph.select("full").returncode, 0, graph.stderr)
                self.assertEqual(self.leg_of(graph, "test-arm64", label)["machine_watch"], expected)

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

    def expected_minutes(self, leg, setup=15, deadline_seconds=0):
        """The limit targets.py gives a leg the table names none for: its setup, twice its estimated
        work and 15 minutes for its builds, or its longest deadline plus setup where that is longer."""
        work = setup + math.ceil(2 * leg["predicted_test_seconds"] / 60) + 15
        return max(work, math.ceil(deadline_seconds / 60) + setup if deadline_seconds else 0)

    def test_time_limits(self):
        graph = Graph()
        self.assertEqual(graph.select("full", event="schedule", ref="refs/heads/main").returncode, 0, graph.stderr)
        # The table names no limit: each leg's comes from its own estimated work, far under 360.
        timeouts = graph.timeouts()
        self.assertEqual(set(timeouts), {f"{job}-{n}" for job, numbers in graph.leg_numbers().items() for n in numbers})
        for job, legs in graph.selection()["legs"].items():
            for n, leg in legs.items():
                deadline = 3600 if "//a:arm2_test" in leg["labels"] else 0
                self.assertEqual(timeouts[f"{job}-{n}"], self.expected_minutes(leg, deadline_seconds=deadline), f"{job}-{n}")
                self.assertLess(timeouts[f"{job}-{n}"], 360, f"{job}-{n}")
        table = Partition().table(**{"//a:api_test": {"uncached_seconds": 700}})
        graph = Graph(table=table)
        self.assertEqual(graph.select("full", event="pull_request").returncode, 0, graph.stderr)
        timeouts = graph.timeouts()
        long_leg = next(n for n, leg in graph.selection()["legs"]["test-arm64"].items() if "//a:arm2_test" in leg["labels"])
        # The table names test-arm64's: its deadline of 3,600 s and the family's setup of 10 give 70
        # minutes over the ordinary 40.
        self.assertEqual(timeouts[f"test-arm64-{long_leg}"], 70)
        self.assertEqual({n: timeouts[f"test-arm64-{n}"] for n in graph.leg_numbers()["test-arm64"]}, {1: 40, 2: 70})
        # It names none for test-x86_64: each leg's, the image leg's too, comes from its estimated work.
        for n, leg in graph.selection()["legs"]["test-x86_64"].items():
            self.assertEqual(timeouts[f"test-x86_64-{n}"], self.expected_minutes(leg), n)
        # The scheduled run of main takes the pair limit.
        pair = Graph(table=table)
        self.assertEqual(pair.select("full", event="schedule", ref="refs/heads/main").returncode, 0, pair.stderr)
        self.assertEqual(sorted({pair.timeouts()[f"test-arm64-{n}"] for n in pair.leg_numbers()["test-arm64"]}), [70])

    def test_a_stalled_leg_is_cut_at_its_limit(self):
        # A leg of 600 s of estimated work, its class's setup of 15 minutes: 15 + 20 + 15 = 50
        # minutes, the timeout-minutes its job reads (ci_route_test), after which GitHub cancels it
        # and ci-ok fails the run. A leg that hangs is cut at 50 minutes, not after 360.
        table = Partition().table(**{label: {"uncached_seconds": 600 if label == "//x:x86_test" else 1}
                                     for label in X86 + IMAGE + ["//x:x86_slow_test"]})
        graph = Graph(table=table)
        self.assertEqual(graph.select("full", event="pull_request").returncode, 0, graph.stderr)
        legs = graph.selection()["legs"]["test-x86_64"]
        n, leg = next((n, leg) for n, leg in legs.items() if "//x:x86_test" in leg["labels"])
        self.assertGreaterEqual(leg["predicted_test_seconds"], 600)
        limit = graph.timeouts()[f"test-x86_64-{n}"]
        self.assertEqual(limit, self.expected_minutes(leg))
        self.assertLessEqual(limit, 15 + math.ceil(2 * leg["predicted_test_seconds"] / 60) + 15)
        # A leg still running at that limit is over it: its run of 60 minutes would be cut.
        self.assertLess(limit, 60)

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
        others = [f"//x:other_{n:02d}_test" for n in range(20)]
        fixture = {label: {"kind": "sh_test", "tags": ["x86_64"]} for label in others}
        fixture.update({label: GRAPH[label] for label in IMAGE})
        # Without the table the twenty take 1,200 s, two legs; with it, 200 s, one.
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
                self.assertEqual(legs[image_leg]["predicted_test_seconds"], 120 if table is None else 20)

    def test_without_a_reader_there_is_no_image_leg(self):
        others = [f"//x:other_{n:02d}_test" for n in range(15)]
        fixture = {label: {"kind": "sh_test", "tags": ["x86_64"]} for label in others}
        fixture["//x:smoke_name_test"] = GRAPH["//x:smoke_name_test"]
        graph = Graph(graph=fixture)
        self.assertEqual(graph.select("group", event="merge_group").returncode, 0, graph.stderr)
        legs = graph.selection()["legs"]["test-x86_64"]
        # Sixteen tests at 60 s are two legs, dealt in turn, and no leg is the image's.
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

    def test_leg_counts_never_exceed_the_maximum(self):
        # Forty tests of ten minutes each in every class need forty legs: each job takes its maximum.
        fixture, rows = {}, {}
        for tags in ([], ["x86_64"], ["browser"]):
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

    def test_a_test_longer_than_a_share_takes_a_leg_alone_and_adds_none(self):
        # A class of one 1,500 s test and three short ones: shares of 1,500 s, the longest test's, so
        # 1,560 s of work takes two legs, not three; a third would end no sooner.
        fixture = {"//long:a_test": {"kind": "sh_test"}, **{f"//short:{n}_test": {"kind": "sh_test"} for n in range(3)}}
        rows = {"//long:a_test": {"uncached_seconds": 1500}, **{f"//short:{n}_test": {"uncached_seconds": 20}
                                                                  for n in range(3)}}
        graph = Graph(graph=fixture, table={"targets": rows})
        self.assertEqual(graph.select("group", event="merge_group").returncode, 0, graph.stderr)
        legs = graph.selection()["legs"]["test-arm64"]
        self.assertEqual(graph.leg_numbers()["test-arm64"], [1, 2])
        self.assertEqual(legs["1"]["labels"], ["//long:a_test"])
        self.assertEqual(legs["2"]["labels"], [f"//short:{n}_test" for n in range(3)])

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


class Slow(unittest.TestCase):
    """The slow tag keeps a test off pull requests: the table must measure it above 600 s."""

    def slow(self, table=None, graph=None):
        result = Graph(graph, table=table)
        status = result.run(["slow"]).returncode
        return status, result.stderr

    def table(self, **seconds):
        return {"targets": {label: {"uncached_seconds": value} for label, value in seconds.items()}}

    def test_a_slow_tag_on_a_test_measured_above_600_seconds_passes(self):
        status, stderr = self.slow(self.table(**{"//a:slow_test": 601, "//x:x86_slow_test": 900, "//a:arm_test": 1}))
        self.assertEqual(status, 0, stderr)
        self.assertIn("slow: 2 tests carry the tag, each measured above 600 s uncached", stderr)

    def test_a_slow_tag_on_a_fast_row_refuses_by_name(self):
        for seconds in (1, 600):
            with self.subTest(seconds=seconds):
                status, stderr = self.slow(self.table(**{"//a:slow_test": seconds, "//x:x86_slow_test": 900}))
                self.assertEqual(status, 1, stderr)
                self.assertIn(f"//a:slow_test is tagged slow and measures {seconds} s uncached in "
                              f".github/ci/test-times.json, not above 600 s", stderr)
                self.assertNotIn("//x:x86_slow_test is tagged slow", stderr)

    def test_a_slow_tag_with_no_row_refuses_by_name(self):
        for table in (self.table(**{"//x:x86_slow_test": 900}), {"targets": {"//a:slow_test": {}}}, None):
            with self.subTest(table=table):
                status, stderr = self.slow(table)
                self.assertEqual(status, 1, stderr)
                self.assertIn("//a:slow_test is tagged slow and .github/ci/test-times.json holds no uncached_seconds "
                              "for it", stderr)

    def test_an_untagged_fast_test_passes(self):
        # //a:arm_test measures 1 s and carries no slow tag: nothing to refuse.
        status, stderr = self.slow(self.table(**{"//a:slow_test": 900, "//x:x86_slow_test": 900, "//a:arm_test": 1}))
        self.assertEqual(status, 0, stderr)
        self.assertNotIn("//a:arm_test", stderr)

    def test_the_table_does_not_place_a_test(self):
        # select reads the tags alone: a fast row tagged slow is still left off a pull request (the
        # slow check refuses that tag), and a slow untagged row still runs on one.
        table = self.table(**{"//a:arm_test": 900, "//a:slow_test": 1})
        graph = Graph(table=table)
        self.assertEqual(graph.select("pull_request", impacted=["//a:arm_test", "//a:slow_test"]).returncode, 0,
                         graph.stderr)
        selected = {label for leg in graph.selection()["legs"]["test-arm64"].values() for label in leg["labels"]}
        self.assertIn("//a:arm_test", selected)
        self.assertNotIn("//a:slow_test", selected)
        self.assertEqual(self.slow(table)[0], 1)

    def test_slow_and_merge_group_placement_cannot_both_be_set(self):
        both = dict(GRAPH)
        both["//x:x86_slow_test"] = {"kind": "go_test", "tags": ["x86_64", "merge-group-placement", "slow"]}
        status, stderr = self.slow(self.table(**{"//a:slow_test": 900, "//x:x86_slow_test": 900}), graph=both)
        self.assertEqual(status, 1, stderr)
        self.assertIn("//x:x86_slow_test is tagged slow and merge-group-placement", stderr)

    def test_an_untagged_test_measured_above_600_seconds_refuses_by_name(self):
        # The other direction: a suite above ten minutes that pull requests would still run.
        status, stderr = self.slow(self.table(**{"//a:slow_test": 900, "//x:x86_slow_test": 900, "//a:arm_test": 601}))
        self.assertEqual(status, 1, stderr)
        self.assertIn("//a:arm_test measures 601 s uncached in .github/ci/test-times.json, above 600 s, and is tagged "
                      "neither slow nor merge-group-placement", stderr)
        self.assertNotIn("//x:x86_slow_test measures", stderr)

    def test_a_placed_test_measured_above_600_seconds_passes(self):
        # merge-group-placement keeps a test off pull requests too, so it needs no slow tag.
        placed = dict(GRAPH)
        placed["//a:arm_test"] = {"kind": "go_test", "tags": ["merge-group-placement"]}
        status, stderr = self.slow(self.table(**{"//a:slow_test": 900, "//x:x86_slow_test": 900, "//a:arm_test": 1500}),
                                   graph=placed)
        self.assertEqual(status, 0, stderr)


class HostGo(unittest.TestCase):
    """The tests tagged host-go, which start the host go command, pack into legs of their own in
    test-arm64 and test-x86_64, before the class's other tests. A leg's host_go fact says whether its
    part holds one, which decides whether the leg restores the host Go caches and whether its host
    go refuses to run (ci-leg.sh restores and hostgo). Every label still runs in exactly one leg. The
    two groups share the legs the class's tests would take together (leg_count over both), each
    starting from its own count; while the two exceed that number, the group whose legs would then
    carry the least work each gives one up, so the split adds no leg. The split stands only where
    its longest leg finishes no later than the class packed together, each leg counted as its test
    seconds plus the Go setup it pays (HOST_GO_SECONDS where its part holds a host-go test, none
    otherwise); otherwise the class packs together. A browser test's tag places nothing."""

    def fixture(self, plain, host, tags=(), seconds=600):
        graph, rows = {}, {}
        name = "_".join(tags) or "arm"
        for n in range(plain):
            graph[f"//plain:{name}_{n:02d}_test"] = {"kind": "sh_test", "tags": list(tags)}
        for n in range(host):
            graph[f"//hostgo:{name}_{n:02d}_test"] = {"kind": "go_test", "tags": [*tags, "host-go"]}
        return graph, {label: {"uncached_seconds": seconds} for label in graph}

    def legs(self, graph, job, fixture, tags=()):
        """job's legs, each checked: its host_go fact is whether its part holds a tagged test; no
        part holds both kinds; the class's host-go legs come before its other legs; and the legs
        hold each of the class's fixture tests once, within the job's maximum."""
        legs = graph.selection()["legs"][job]
        tagged = {label for label, rule in fixture.items() if "host-go" in rule["tags"]}
        order, placed = [], []
        for number in sorted(legs, key=int):
            labels = set(legs[number]["labels"])
            self.assertEqual(legs[number]["host_go"], bool(labels & tagged), (job, number))
            self.assertTrue(labels <= tagged or not labels & tagged, f"{job} leg {number} mixes the two: {sorted(labels)}")
            order.append(legs[number]["host_go"])
            placed += legs[number]["labels"]
        self.assertEqual(order, sorted(order, reverse=True), f"{job}: another leg comes before a host-go leg: {order}")
        self.assertEqual(sorted(placed), sorted(label for label, rule in fixture.items()
                                                if set(tags) <= set(rule["tags"])))
        self.assertLessEqual(len(legs), MOST[job])
        return [legs[number]["host_go"] for number in sorted(legs, key=int)]

    def test_each_class_packs_its_host_go_tests_into_legs_of_their_own(self):
        # Five other tests and three tagged ones of 600 s in each class: 3,000 s takes five legs,
        # 1,800 s three, and the eight fit the room of either class.
        fixture, rows = {}, {}
        for tags in ((), ("x86_64",)):
            graph, times = self.fixture(5, 3, tags)
            fixture.update(graph)
            rows.update(times)
        graph = Graph(graph=fixture, table={"targets": rows})
        self.assertEqual(graph.select("group", event="merge_group").returncode, 0, graph.stderr)
        arm = {label: rule for label, rule in fixture.items() if "x86_64" not in rule["tags"]}
        self.assertEqual(self.legs(graph, "test-arm64", arm), [True] * 3 + [False] * 5)
        self.assertEqual(self.legs(graph, "test-x86_64", fixture, ("x86_64",)), [True] * 3 + [False] * 5)

    def test_the_two_groups_share_the_class_maximum(self):
        # Forty other tests and ten tagged ones of 600 s in arm64 want twelve legs (the class's
        # room) and ten; the class takes twelve. Each step takes a leg from the group whose legs
        # would then carry the least work: the tagged group gives up seven (to three legs of
        # 2,000 s), then the other group three (to nine legs of 2,667 s).
        fixture, rows = self.fixture(40, 10)
        graph = Graph(graph=fixture, table={"targets": rows})
        self.assertEqual(graph.select("group", event="merge_group").returncode, 0, graph.stderr)
        self.assertEqual(self.legs(graph, "test-arm64", fixture), [True] * 3 + [False] * 9)
        self.assertEqual(graph.leg_numbers()["test-arm64"], list(range(1, MOST["test-arm64"] + 1)))

    def test_the_split_adds_no_leg_where_a_long_host_go_test_sets_the_class_length(self):
        # One tagged test of 3,000 s, three of 600 s and ten other tests of 600 s: together
        # (10,800 s, legs no shorter than the 3,000 s test) they take four legs. Apart, the other
        # tests alone would take ten legs of 600 s; sharing the four, each group takes two, so the
        # class pays for no more legs, each with its own setup, than it did before the split.
        fixture, rows = self.fixture(10, 3)
        fixture["//hostgo:long_test"] = {"kind": "go_test", "tags": ["host-go"]}
        rows["//hostgo:long_test"] = {"uncached_seconds": 3000}
        graph = Graph(graph=fixture, table={"targets": rows})
        self.assertEqual(graph.select("group", event="merge_group").returncode, 0, graph.stderr)
        self.assertEqual(self.legs(graph, "test-arm64", fixture), [True, True, False, False])
        loads = sorted(entry["predicted_test_seconds"] for entry in graph.selection()["legs"]["test-arm64"].values())
        self.assertEqual(loads, [1800, 3000, 3000, 3000])

    def selection_of(self, rows, tagged):
        """A merge-group selection of arm64 tests with the given uncached seconds, the tagged ones
        host-go: its legs, as a list of (host_go, sorted labels, predicted seconds)."""
        fixture = {label: {"kind": "go_test", "tags": ["host-go"]} if label in tagged else {"kind": "sh_test", "tags": []} for label in rows}
        graph = Graph(graph=fixture, table={"targets": {label: {"uncached_seconds": s} for label, s in rows.items()}})
        self.assertEqual(graph.select("group", event="merge_group").returncode, 0, graph.stderr)
        legs = graph.selection()["legs"]["test-arm64"]
        return [(legs[n]["host_go"], sorted(legs[n]["labels"]), legs[n]["predicted_test_seconds"])
                for n in sorted(legs, key=int)]

    def test_the_split_stands_where_it_lengthens_the_longest_leg_by_less_than_the_go_setup(self):
        # Seven other tests of 600 s, one of 80 s, and a tagged one of 500 s take eight legs
        # together, the longest 600 s. Split, the tagged test has a leg of its own and the other
        # eight share seven: the longest is 680 s, 80 s more, which is less than the 103 s of Go
        # setup each of those seven legs saves, so the split stands.
        rows = {f"//plain:p{n}_test": 600 for n in range(7)} | {"//plain:short_test": 80, "//hostgo:h_test": 500}
        legs = self.selection_of(rows, {"//hostgo:h_test"})
        self.assertEqual([host for host, _, _ in legs], [True] + [False] * 7)
        self.assertEqual(legs[0][1], ["//hostgo:h_test"])
        self.assertEqual(sorted(seconds for _, _, seconds in legs), [500] + [600] * 6 + [680])

    def test_the_class_packs_together_where_the_host_go_group_holds_the_longest_leg(self):
        # Three tagged tests of 300 s and three other tests of 200 s take three legs together, each
        # 500 s and each holding a tagged test. Split, the tagged tests would share two legs, the
        # longest 600 s, which with the setup finishes at 703 s against 603 s together, so the
        # class packs together.
        rows = {f"//hostgo:h{n}_test": 300 for n in range(3)} | {f"//plain:p{n}_test": 200 for n in range(3)}
        legs = self.selection_of(rows, {f"//hostgo:h{n}_test" for n in range(3)})
        self.assertEqual([host for host, _, _ in legs], [True] * 3)
        self.assertEqual([seconds for _, _, seconds in legs], [500] * 3)
        self.assertEqual(sorted(len(labels) for _, labels, _ in legs), [2, 2, 2])

    def test_the_split_stands_where_every_together_leg_holds_a_host_go_test(self):
        # The same shape, decided the other way: four tagged tests of 250 s and four others of
        # 350 s take four legs together, each 600 s and each holding a tagged test, so the together
        # packing's longest leg finishes at 703 s. Split, the tagged tests take two legs of 500 s
        # (603 s with the setup) and the others two of 700 s, which pay no setup, so the split's
        # longest leg finishes at 700 s and the split stands: what every leg of the together
        # packing holds decides nothing by itself.
        rows = {f"//hostgo:h{n}_test": 250 for n in range(4)} | {f"//plain:p{n}_test": 350 for n in range(4)}
        legs = self.selection_of(rows, {f"//hostgo:h{n}_test" for n in range(4)})
        self.assertEqual([host for host, _, _ in legs], [True, True, False, False])
        self.assertEqual([seconds for _, _, seconds in legs], [500, 500, 700, 700])

    def test_the_class_packs_together_where_the_split_would_lengthen_its_longest_leg_more(self):
        # Eight other tests of 550 s and a tagged one of 100 s take eight legs together, the
        # longest 650 s. Split, the other eight would share seven legs, the longest 1,100 s: 450 s
        # more than together, beyond the 103 s of Go setup a leg saves, so the class packs together.
        # The tagged test shares its leg, which alone restores the Go caches.
        rows = {f"//plain:p{n}_test": 550 for n in range(8)} | {"//hostgo:h_test": 100}
        legs = self.selection_of(rows, {"//hostgo:h_test"})
        self.assertEqual(len(legs), 8)
        self.assertEqual(sorted(seconds for _, _, seconds in legs), [550] * 7 + [650])
        restoring = [labels for host, labels, _ in legs if host]
        self.assertEqual(len(restoring), 1, legs)
        self.assertIn("//hostgo:h_test", restoring[0])
        self.assertEqual(len(restoring[0]), 2, restoring)
        self.assertTrue(legs[0][0], f"leg 1 holds no host-go test: {legs}")

    def test_a_class_packed_together_puts_its_host_go_legs_first(self):
        # Other tests of 1,000, 900 and 800 s and a tagged one of 100 s take three legs together,
        # the longest 1,000 s. Split, the other three would share two legs, the longest 1,700 s,
        # beyond 1,000 s plus the 103 s of Go setup a leg saves, so the class packs together.
        # Longest-first packing puts the tagged test beside the 800 s one on the third leg; the
        # legs that hold a host-go test go first, so leg 1, whose graph checks run `go list`,
        # restores the Go caches.
        rows = {"//plain:a_test": 1000, "//plain:b_test": 900, "//plain:c_test": 800, "//hostgo:h_test": 100}
        legs = self.selection_of(rows, {"//hostgo:h_test"})
        self.assertEqual([host for host, _, _ in legs], [True, False, False])
        self.assertEqual(legs[0][1], ["//hostgo:h_test", "//plain:c_test"])
        self.assertEqual([seconds for _, _, seconds in legs], [900, 1000, 900])

    def test_a_class_with_no_tagged_test_has_no_host_go_leg_and_the_tag_alone_places(self):
        # The control: the same tests untagged take legs that restore nothing; one tagged test takes
        # a leg of its own; tagged in the browser class it places nothing and its leg restores nothing.
        plain, rows = self.fixture(6, 0)
        graph = Graph(graph=plain, table={"targets": rows})
        self.assertEqual(graph.select("group", event="merge_group").returncode, 0, graph.stderr)
        self.assertEqual(self.legs(graph, "test-arm64", plain), [False] * 6)
        one = {**plain, "//hostgo:one_test": {"kind": "go_test", "tags": ["host-go"]}}
        graph = Graph(graph=one, table={"targets": {**rows, "//hostgo:one_test": {"uncached_seconds": 600}}})
        self.assertEqual(graph.select("group", event="merge_group").returncode, 0, graph.stderr)
        self.assertEqual(self.legs(graph, "test-arm64", one), [True] + [False] * 6)
        self.assertEqual(graph.selection()["legs"]["test-arm64"]["1"]["labels"], ["//hostgo:one_test"])
        browser = {"//b:shard_test": {"kind": "sh_test", "tags": ["browser", "e2e-project:p", "host-go"]},
                   "//b:other_test": {"kind": "sh_test", "tags": ["browser", "e2e-project:q"]}}
        graph = Graph(graph=browser)
        self.assertEqual(graph.select("group", event="merge_group").returncode, 0, graph.stderr)
        for entry in graph.selection()["legs"]["test-browser"].values():
            self.assertFalse(entry["host_go"], entry)


class Impacted(unittest.TestCase):
    def git(self, *args, cwd):
        env = {**{k: v for k, v in os.environ.items() if not k.startswith("GIT_")},
               "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": "/dev/null", "GIT_AUTHOR_NAME": "T",
               "GIT_AUTHOR_EMAIL": "t@example.invalid", "GIT_COMMITTER_NAME": "T",
               "GIT_COMMITTER_EMAIL": "t@example.invalid"}
        return subprocess.run(["git", *args], cwd=cwd, env=env, check=True, capture_output=True, text=True).stdout.strip()

    def repository(self, root, head_version="8.9.0", base_rc=None, head_rc=None):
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
            head_rc = (HERE.parents[2] / ".bazelrc").read_text()
            repo, base = self.repository(root, base_rc="build:ci --verbose_failures\n", head_rc=head_rc)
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
                for rc in (pathlib.Path(".bazelrc"), pathlib.Path(os.environ["HOME"]) / ".bazelrc"):
                    if not rc.exists():
                        continue
                    for line in rc.read_text().splitlines():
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
