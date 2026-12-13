#!/usr/bin/env bash
# The cases of .github/scripts/ci-targets/targets.py and impacted.sh, run through the real
# programs over a fixture graph a fake `bazel query` answers (and, for impacted.sh, a fake
# bazel-diff over a real git repository), so no Bazel runs here.
#
# select: each route's population (a merge group or the train selects every required test, whatever
# the change reaches; a change to a file a run of ci.yaml executes selects every test on
# pull_request, and no other file widens what the graph reaches; every route leaves out
# native-envoy-go and graph-audit; the scheduled full run places every other test but the inners in
# exactly one class population; pull_request leaves out
# slow and merge-group-placement, which every other route keeps; merge-group, train and manual
# main full fixtures leave out merge-group-excluded; pull-request, schedule and named test-x86_64
# fixtures keep e2e_ask_card; the release fixture selects exactly the release-comparison set), the refusals (a
# release-comparison test outside x86_64, a browser test with no identity or two, a test the times
# table lacks), the bootstrap's dealt partition and the table's packed one, each leg's flags and
# daily list, the time limits, and the manifest and part files every leg validates.
# slow: the tag checked against the table's slow rows both ways, with and without the table; a slow
# row without the evidence it was read from on pull requests refuses (a pull-request p90 above 600 s
# with its runs and its samples, on a pre-cut row as on a pull-request one); a pull_request row read
# above 600 s that is not slow refuses, while one read at 600 s or less, and a pre-cut row whose
# owners' reading is above 600 s, need not be slow; and merge-group-placement needs no row and
# refuses beside slow.
# impacted: bazel-diff's invocation over a worktree of the base, the worktree removed after, and
# the whole graph where the two commits name different Bazel versions.
set -euo pipefail
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
PYTHONDONTWRITEBYTECODE=1 python3 - "$script_dir" "$@" <<'PY'
import json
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
    match = re.fullmatch(r'let t = tests\((.*)\) in \$t except attr\(tags, "\\bci-inner\\b", \$t\)', text, re.S)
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
        labels = [label for label in labels if "ci-inner" not in graph[label].get("tags", [])]
    elif text == 'attr(tags, "\\bslow\\b", tests(//...))':
        labels = [label for label in graph if is_test(label)
                  and any(re.search(r"\bslow\b", tag) for tag in graph[label].get("tags", []))]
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
    "//.github/scripts:disk_watch_test": {"kind": "sh_test"},
    "//x:x86_test": {"kind": "go_test", "tags": ["x86_64"]},
    "//x:x86_slow_test": {"kind": "go_test", "tags": ["x86_64", "slow"]},
    "//packages/dispatch:e2e_ask_card": {"kind": "sh_test", "tags": ["x86_64", "exclusive", "merge-group-excluded"],
                                         "data": [E2E_DATA]},
    E2E_DATA: {"kind": "filegroup", "data": ["//packages/dispatch:e2e_inputs"]},
    "//packages/dispatch:e2e_inputs": {"kind": "filegroup"},
    # The two-build tests: the work main's dispatch-two-builds jobs ran in the merge group, a placement.
    "//packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test": {
        "kind": "sh_test", "tags": ["x86_64", "merge-group-placement", "release-comparison"]},
    "//packages/dispatch:e2e_cross_build_previous": {
        "kind": "sh_test", "tags": ["x86_64", "exclusive", "merge-group-placement", "release-comparison"],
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
}
ARM = ["//.github/scripts:disk_watch_test", "//a:api_test", "//a:arm2_test", "//a:arm_test", "//b:wrapped_test"]
X86 = ["//packages/dispatch:e2e_ask_card", "//packages/dispatch:e2e_cross_build_previous",
       "//packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test",
       "//packages/envoy/cmd/dispatch:dispatch_twobuild_same_test", "//x:x86_test"]
BROWSER = ["//packages/dispatch:e2e_chromium_bus", "//packages/dispatch:e2e_full_shard_1"]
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

    def change(self, path):
        """Commits a change to path as HEAD, the change's base staying the first commit."""
        with open(self.root / path, "a") as handle:
            handle.write("# changed\n")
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

    def timeouts(self):
        lines = [line for line in self.output.read_text().splitlines() if line.startswith("timeouts=")]
        return json.loads(lines[-1].split("=", 1)[1])

    def queries(self):
        return self.log.read_text().splitlines() if self.log.exists() else []


EVERYTHING = sorted(label for label, rule in GRAPH.items() if rule["kind"].endswith("_test"))


class Routes(unittest.TestCase):
    def test_local_route_keeps_reached_quality_with_pull_request_placement(self):
        rules = json.loads(json.dumps(GRAPH))
        for label in ("//a:arm_test", "//x:x86_test", "//a:slow_test", "//a:graph_audit_test",
                      "//packages/envoy/cmd/dispatch:dispatch_twobuild_same_test"):
            rules[label].setdefault("tags", []).append("quality")
        graph = Graph(graph=rules)
        environment = graph.env()
        for name in tuple(environment):
            if name.startswith("GITHUB_"):
                del environment[name]
        environment.update(CI_LOCAL_RUN_ID="local-fixture", CI_LOCAL_HEAD_SHA=SHA)
        impacted = graph.tmp / "local-impacted"
        impacted.write_text("//...\n")
        done = subprocess.run([sys.executable, str(TARGETS), "select", "--route", "local",
                               "--execution", str(graph.execution), "--impacted", str(impacted),
                               "--base", graph.base, "--out", str(graph.out)],
                              cwd=graph.root, env=environment, capture_output=True, text=True)
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertSelected(graph, ["//a:arm_test"], ["//x:x86_test"], [])
        selection = graph.selection()
        self.assertEqual((selection["route"], selection["run_id"], selection["head_sha"]),
                         ("local", "local-fixture", SHA))
        self.assertEqual(selection["base_sha"], graph.base)

    def test_local_route_requires_impacted_evidence_even_without_base(self):
        graph = Graph()
        self.assertEqual(graph.select("full").returncode, 0, graph.stderr)
        done = graph.run(["select", "--route", "local", "--out", str(graph.out)])
        self.assertNotEqual(done.returncode, 0)
        self.assertFalse((graph.out / "selection.json").exists())

    def test_local_empty_partial_incomparable_and_execution_widening(self):
        rules = json.loads(json.dumps(GRAPH))
        for label in ("//a:arm_test", "//x:x86_test"):
            rules[label].setdefault("tags", []).append("quality")
        graph = Graph(graph=rules)
        environment = {name: value for name, value in graph.env().items() if not name.startswith("GITHUB_")}
        environment.update(CI_LOCAL_RUN_ID="local-fixture", CI_LOCAL_HEAD_SHA=SHA)
        impacted = graph.tmp / "local-impacted"
        def choose(labels, base=True):
            impacted.write_text("".join(label + "\n" for label in labels))
            argv = [sys.executable, str(TARGETS), "select", "--route", "local",
                    "--execution", str(graph.execution), "--impacted", str(impacted), "--out", str(graph.out)]
            if base:
                argv += ["--base", graph.base]
            return subprocess.run(argv, cwd=graph.root, env=environment, capture_output=True, text=True)
        for labels, base, wanted in (([], True, []), (["//a:arm_test"], True, ["//a:arm_test"]),
                                     (["//..."], False, ["//a:arm_test", "//x:x86_test"])):
            done = choose(labels, base)
            self.assertEqual(done.returncode, 0, done.stderr)
            self.assertEqual(sorted(label for job in ("test-arm64", "test-x86_64", "test-browser")
                                    for label in graph.labels(job)), wanted)
        graph.change(".github/workflows/ci.yaml")
        done = choose([])
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertSelected(graph, ["//a:arm_test"], ["//x:x86_test"], [])

    def assertSelected(self, graph, arm, x86, browser):
        self.assertEqual(graph.labels("test-arm64"), sorted(arm))
        self.assertEqual(graph.labels("test-x86_64"), sorted(x86))
        self.assertEqual(graph.labels("test-browser"), sorted(browser))

    def test_pull_request_leaves_out_slow_and_placed_and_keeps_e2e_ask_card(self):
        graph = Graph()
        impacted = [*EVERYTHING, "//a:lib", "@@rules_go+//go:def", "@//a:arm_test"]
        self.assertEqual(graph.select("pull_request", impacted=impacted).returncode, 0, graph.stderr)
        self.assertSelected(graph, ARM, X86_PR, BROWSER)
        population = graph.queries()[0]
        self.assertTrue(population.startswith('let t = tests(set("//'), population)
        self.assertIn('except attr(tags, "\\bci-inner\\b", $t)', population)
        self.assertNotIn("@@rules_go", population)
        # Only what the impacted file names: an impacted set without the browser tests selects none.
        narrow = Graph()
        self.assertEqual(narrow.select("pull_request", impacted=["//a:arm_test", "//x:x86_slow_test"]).returncode, 0)
        self.assertSelected(narrow, ["//a:arm_test"], [], [])
        # Nothing impacted: no query of the population, every leg empty and valid.
        empty = Graph()
        self.assertEqual(empty.select("pull_request", impacted=[]).returncode, 0, empty.stderr)
        self.assertSelected(empty, [], [], [])
        self.assertEqual(empty.queries(), [])
        self.assertEqual((empty.out / "parts/test-arm64-1.txt").read_text(), "")

    def test_group_routes_leave_out_merge_group_excluded_and_keep_slow(self):
        for event, ref in (("merge_group", "refs/heads/gh-readonly-queue/main/pr-1-abc"),
                           ("workflow_dispatch", "refs/heads/force-march/train")):
            graph = Graph()
            self.assertEqual(graph.select("group", impacted=EVERYTHING, event=event, ref=ref).returncode, 0, graph.stderr)
            self.assertSelected(graph, ARM + ["//a:slow_test"],
                                [l for l in X86 if not l.endswith("e2e_ask_card")] + ["//x:x86_slow_test"], BROWSER)
            self.assertEqual(graph.selection()["route"], "group")

    def test_full_and_impacted_whole_graph_select_every_test(self):
        graph = Graph()
        self.assertEqual(graph.select("full", event="schedule", ref="refs/heads/main").returncode, 0, graph.stderr)
        self.assertSelected(graph, ARM + ["//a:slow_test"], X86 + ["//x:x86_slow_test"], BROWSER)
        self.assertIn("tests(//...)", graph.queries()[0])
        # impacted.sh's //... (the two commits could not be compared) is the whole graph too.
        whole = Graph()
        self.assertEqual(whole.select("pull_request", impacted=["//..."]).returncode, 0, whole.stderr)
        self.assertIn("tests(//...)", whole.queries()[0])
        self.assertSelected(whole, ARM, X86_PR, BROWSER)

    def test_manual_main_full_leaves_out_merge_group_excluded(self):
        graph = Graph()
        self.assertEqual(graph.select("full", event="workflow_dispatch", ref="refs/heads/main").returncode, 0,
                         graph.stderr)
        self.assertSelected(graph, ARM + ["//a:slow_test"],
                            [l for l in X86 if not l.endswith("e2e_ask_card")] + ["//x:x86_slow_test"], BROWSER)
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
            self.assertNotIn(native, [label for job in ("test-arm64", "test-x86_64", "test-browser")
                                      for label in graph.labels(job)], route)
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
            self.assertNotIn(audit, [label for job in ("test-arm64", "test-x86_64", "test-browser")
                                     for label in graph.labels(job)], route)

    def test_every_test_is_in_exactly_one_class_population(self):
        # Every test that is neither ci-inner nor graph-audit is in exactly one class population,
        # never two or none: the scheduled full run keeps every placement. A native-envoy-go test is
        # the retained native legs' until those jobs move to Bazel, so it is in none either.
        graph = Graph()
        self.assertEqual(graph.select("full", event="schedule", ref="refs/heads/main").returncode, 0, graph.stderr)
        placed = [label for job in ("test-arm64", "test-x86_64", "test-browser") for label in graph.labels(job)]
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
                                    [l for l in X86 if not l.endswith("e2e_ask_card")] + ["//x:x86_slow_test"], BROWSER)

    def test_a_change_to_what_the_run_executes_selects_every_test(self):
        # A change reaching only //a:arm_test through the graph selects every test the route can
        # select when it touches a file a run of ci.yaml executes, on a pull request.
        for path in [*EXECUTED, *EXECUTION_DATA]:
            graph = Graph()
            graph.change(path)
            self.assertEqual(graph.select("pull_request", impacted=["//a:arm_test"]).returncode, 0, graph.stderr)
            self.assertIn("tests(//...)", graph.queries()[0], path)
            self.assertIn(path, graph.stderr, path)
            self.assertSelected(graph, ARM, X86_PR, BROWSER)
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

    def test_named_takes_the_whole_class_of_its_job(self):
        graph = Graph()
        result = graph.select("named", job="test-x86_64", event="workflow_dispatch", ref="refs/heads/feature")
        self.assertEqual(result.returncode, 0, graph.stderr)
        self.assertSelected(graph, [], X86 + ["//x:x86_slow_test"], [])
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
        graph = Graph()
        self.assertEqual(graph.select("full", event="schedule", ref="refs/heads/main").returncode, 0, graph.stderr)
        arm = sorted(ARM + ["//a:slow_test"])
        legs = graph.selection()["legs"]["test-arm64"]
        self.assertEqual([legs[str(n)]["labels"] for n in (1, 2, 3)], [arm[0::3], arm[1::3], arm[2::3]])
        for job, count in (("test-arm64", 3), ("test-x86_64", 2), ("test-browser", 2)):
            self.assertEqual(sorted(graph.selection()["legs"][job]), [str(n) for n in range(1, count + 1)])
            for n in range(1, count + 1):
                part = (graph.out / f"parts/{job}-{n}.txt").read_text().splitlines()
                self.assertEqual(part, graph.selection()["legs"][job][str(n)]["labels"])
        self.assertIn("dealt in turn", graph.stderr)

    # The reading a slow pre-cut row carries: its work's owners' pull-request p90 from before the
    # cut, with the runs and the number of samples it was read from.
    PRE_CUT_READING = {"pr_p90_s": 823, "pr_runs": ["46000000001", "46000000002"], "pr_samples": 3}

    def table(self, **overrides):
        rows = {label: {"pack_s": 10, "placement": "pre-cut", "owners": [{"held": False}], "slow": False}
                for label in EVERYTHING}
        rows["//a:slow_test"].update(owners=[{"held": True}], slow=True, **self.PRE_CUT_READING)
        rows["//x:x86_slow_test"].update(owners=[{"held": True}], slow=True, **self.PRE_CUT_READING)
        rows.update(overrides)
        return {"targets": rows, "limits": {"test-arm64": {"ordinary_minutes": 40, "pair_minutes": 70, "setup_minutes": 10}}}

    def test_packed_partition_is_longest_processing_time_first(self):
        table = self.table(**{"//a:api_test": {"pack_s": 500}, "//a:arm2_test": {"pack_s": 300},
                              "//a:arm_test": {"pack_s": 250}, "//b:wrapped_test": {"pack_s": 100},
                              "//.github/scripts:disk_watch_test": {"pack_s": 90}, "//a:slow_test": {"pack_s": 60}})
        graph = Graph(table=table)
        self.assertEqual(graph.select("full", event="schedule", ref="refs/heads/main").returncode, 0, graph.stderr)
        legs = graph.selection()["legs"]["test-arm64"]
        # 500 → leg 1; 300 → leg 2; 250 → leg 3; 100 → leg 3 (250); 90 → leg 2 (300); 60 → leg 3 (350).
        self.assertEqual([legs[str(n)]["labels"] for n in (1, 2, 3)],
                         [["//a:api_test"], ["//.github/scripts:disk_watch_test", "//a:arm2_test"],
                          ["//a:arm_test", "//a:slow_test", "//b:wrapped_test"]])
        self.assertIn("packed by", graph.stderr)

    def test_a_test_the_table_lacks_refuses_by_name(self):
        table = self.table()
        del table["targets"]["//x:x86_test"]
        graph = Graph(table=table)
        self.assertEqual(graph.select("full", event="schedule").returncode, 1)
        self.assertIn("holds no pack_s for //x:x86_test", graph.stderr)
        # A test the route does not select needs no row.
        self.assertEqual(graph.select("named", job="test-arm64", event="workflow_dispatch").returncode, 0, graph.stderr)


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
                self.assertEqual(entry["machine_watch"], "//.github/scripts:disk_watch_test" in labels, entry)
                self.assertEqual(entry["daily"], ["//a:api_test"] if "//a:api_test" in labels else [], entry)
        # The walk loads this repository's labels alone, a wrapper at a time.
        walks = [query for query in graph.queries() if query.startswith("set(")]
        self.assertTrue(walks)
        self.assertTrue(all("@" not in query for query in walks), walks)

    def test_time_limits(self):
        graph = Graph()
        self.assertEqual(graph.select("full", event="schedule", ref="refs/heads/main").returncode, 0, graph.stderr)
        self.assertEqual(graph.timeouts(), {"test-arm64-1": 360, "test-arm64-2": 360, "test-arm64-3": 360,
                                            "test-x86_64-1": 360, "test-x86_64-2": 360,
                                            "test-browser-1": 360, "test-browser-2": 360})
        table = Partition().table()
        graph = Graph(table=table)
        self.assertEqual(graph.select("full", event="pull_request").returncode, 0, graph.stderr)
        timeouts = graph.timeouts()
        long_leg = next(n for n, leg in graph.selection()["legs"]["test-arm64"].items() if "//a:arm2_test" in leg["labels"])
        # Its deadline of 3,600 s and the family's setup of 10: 70 minutes over the ordinary 40.
        self.assertEqual(timeouts[f"test-arm64-{long_leg}"], 70)
        self.assertTrue(all(timeouts[f"test-arm64-{n}"] in (40, 70) for n in "123"))
        self.assertEqual(timeouts["test-x86_64-1"], 360)
        # The scheduled run of main takes the pair limit.
        pair = Graph(table=table)
        self.assertEqual(pair.select("full", event="schedule", ref="refs/heads/main").returncode, 0, pair.stderr)
        self.assertEqual(sorted({pair.timeouts()[f"test-arm64-{n}"] for n in "123"}), [70])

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


class DockerPartition(unittest.TestCase):
    def graph(self, table=None):
        return Graph(graph={
            "//.github/scripts:disk_watch_test": {
                "kind": "sh_test", "tags": ["quality", "requires-docker", "daily-compare"],
                "data": ["@bun_checkout//:install", E2E_DATA]},
            "//a:runnable_test": {"kind": "sh_test", "tags": ["quality", "daily-compare"],
                                  "data": ["@bun_checkout//:install"]},
            "//b:runnable_test": {"kind": "sh_test", "tags": ["quality"], "data": [E2E_DATA]},
            "//c:runnable_test": {"kind": "sh_test", "tags": ["quality"]},
            E2E_DATA: {"kind": "filegroup"},
        }, table=table)

    def select_local(self, graph, labels):
        environment = {name: value for name, value in graph.env().items() if not name.startswith("GITHUB_")}
        environment.update(CI_LOCAL_RUN_ID="local-fixture", CI_LOCAL_HEAD_SHA=SHA)
        impacted = graph.tmp / "local-impacted"
        impacted.write_text("".join(label + "\n" for label in labels))
        return subprocess.run([sys.executable, str(TARGETS), "select", "--route", "local",
                               "--execution", str(graph.execution), "--impacted", str(impacted),
                               "--base", graph.base, "--out", str(graph.out)],
                              cwd=graph.root, env=environment, capture_output=True, text=True)

    def test_local_docker_split_preserves_original_part_and_runnable_setup(self):
        docker = "//.github/scripts:disk_watch_test"
        unavailable = [{"label": docker, "reason": "needs Docker"}]
        plain = {"labels": ["//c:runnable_test"], "bun_checkout": False, "playwright": False,
                 "machine_watch": False, "daily": [], "unavailable": unavailable}
        bun = {"labels": ["//a:runnable_test"], "bun_checkout": True, "playwright": False,
               "machine_watch": False, "daily": ["//a:runnable_test"], "unavailable": []}
        browser = {"labels": ["//b:runnable_test"], "bun_checkout": False, "playwright": True,
                   "machine_watch": False, "daily": [], "unavailable": []}
        table = {"targets": {docker: {"pack_s": 10}, "//a:runnable_test": {"pack_s": 90},
                             "//b:runnable_test": {"pack_s": 80}, "//c:runnable_test": {"pack_s": 70}}}
        for times, wanted in ((None, {"1": plain, "2": bun, "3": browser}),
                              (table, {"1": bun, "2": browser, "3": plain})):
            with self.subTest(packing="dealt" if times is None else "measured"):
                graph = self.graph(table=times)
                done = self.select_local(graph, ["//..."])
                self.assertEqual(done.returncode, 0, done.stderr)
                selection = graph.selection()
                self.assertEqual(selection["legs"]["test-arm64"], wanted)
                for job, entries in selection["legs"].items():
                    for number, entry in entries.items():
                        self.assertEqual((graph.out / f"parts/{job}-{number}.txt").read_text().splitlines(),
                                         entry["labels"])
                self.assertEqual([item for entries in selection["legs"].values() for entry in entries.values()
                                  for item in entry["unavailable"]], unavailable)

    def test_local_unavailable_only_selection_keeps_one_docker_entry_and_no_setup(self):
        docker = "//.github/scripts:disk_watch_test"
        graph = self.graph()
        done = self.select_local(graph, [docker, docker])
        self.assertEqual(done.returncode, 0, done.stderr)
        selection = graph.selection()
        self.assertEqual(selection["legs"]["test-arm64"]["1"],
                         {"labels": [], "bun_checkout": False, "playwright": False,
                          "machine_watch": False, "daily": [],
                          "unavailable": [{"label": docker, "reason": "needs Docker"}]})
        for job, entries in selection["legs"].items():
            for number, entry in entries.items():
                self.assertEqual(entry["labels"], [])
                self.assertEqual((graph.out / f"parts/{job}-{number}.txt").read_text(), "")
                if (job, number) != ("test-arm64", "1"):
                    self.assertEqual(entry["unavailable"], [])

    def test_ci_routes_keep_docker_runnable_and_its_setup_metadata(self):
        docker = "//.github/scripts:disk_watch_test"
        for route, options in (
                ("pull_request", {"impacted": [docker]}),
                ("group", {"event": "merge_group"}),
                ("full", {"event": "schedule", "ref": "refs/heads/main"}),
                ("named", {"job": "test-arm64", "event": "workflow_dispatch"}),
                ("release", {"event": "workflow_dispatch"})):
            with self.subTest(route=route):
                tags = ["quality", "requires-docker", "daily-compare"]
                job = "test-arm64"
                if route == "release":
                    tags += ["x86_64", "release-comparison"]
                    job = "test-x86_64"
                graph = Graph(graph={
                    docker: {"kind": "sh_test", "tags": tags, "data": ["@bun_checkout//:install", E2E_DATA]},
                    E2E_DATA: {"kind": "filegroup"},
                })
                done = graph.select(route, **options)
                self.assertEqual(done.returncode, 0, done.stderr)
                self.assertEqual(graph.selection()["legs"][job]["1"],
                                 {"labels": [docker], "bun_checkout": True, "playwright": True,
                                  "machine_watch": True, "daily": [docker]})
                for current, entries in graph.selection()["legs"].items():
                    for number, entry in entries.items():
                        self.assertNotIn("unavailable", entry)
                        wanted = [docker] if (current, number) == (job, "1") else []
                        self.assertEqual(entry["labels"], wanted)
                        self.assertEqual((graph.out / f"parts/{current}-{number}.txt").read_text().splitlines(), wanted)


class Slow(unittest.TestCase):
    NO_ROW = "is tagged slow, and .github/ci/test-times.json records no slow row for it"
    MEASURED = {"pack_s": 1, "placement": "pull_request", "pr_runs": ["46000000007"], "pr_samples": 1}

    def slow(self, table=None, graph=None):
        result = Graph(graph, table=table)
        status = result.run(["slow"]).returncode
        return status, result.stderr

    def assertRefused(self, table, text, graph=None):
        status, stderr = self.slow(table, graph)
        self.assertEqual(status, 1, stderr)
        self.assertIn(text, stderr)

    def test_no_table_allows_no_slow_tag(self):
        # Without slow, the graph passes: merge-group-placement needs no table.
        plain = {label: rule for label, rule in GRAPH.items() if "slow" not in rule.get("tags", [])}
        self.assertEqual(self.slow(graph=plain)[0], 0)
        status, stderr = self.slow()
        self.assertEqual(status, 1)
        self.assertIn("//a:slow_test " + self.NO_ROW, stderr)
        self.assertIn("so no test may carry it", stderr)

    def test_a_slow_row_and_its_tag_pass(self):
        # Two pre-cut rows, every owner of their work kept off pull requests, each read at 823 s.
        status, stderr = self.slow(Partition().table())
        self.assertEqual(status, 0, stderr)
        self.assertIn("2 tests carry the tag, one for each slow row", stderr)
        # A pull_request row, read above 600 s from the runs it names.
        slow = Partition().table(**{"//a:slow_test": {**self.MEASURED, "pr_p90_s": 601, "slow": True}})
        self.assertEqual(self.slow(slow)[0], 0)

    def test_a_pre_cut_row_read_above_600_s_passes(self):
        slow = Partition().table(**{"//a:slow_test": {"pack_s": 1, "placement": "pre-cut", "owners": [{"held": True}],
                                                       "pr_p90_s": 601, "pr_runs": ["46000000007"], "pr_samples": 1,
                                                       "slow": True}})
        status, stderr = self.slow(slow)
        self.assertEqual(status, 0, stderr)

    def test_a_tag_without_a_slow_row_refuses(self):
        # The evidence alone does not make the row slow: absent is false.
        for row in ({"slow": False}, {}):
            table = Partition().table(**{"//a:slow_test": {"pack_s": 1, "placement": "pre-cut",
                                                            "owners": [{"held": True}], **row}})
            self.assertRefused(table, "//a:slow_test " + self.NO_ROW)

    def test_a_slow_row_without_its_tag_refuses(self):
        table = Partition().table(**{"//a:arm_test": {**self.MEASURED, "pr_p90_s": 900, "slow": True}})
        self.assertRefused(table, ".github/ci/test-times.json's row //a:arm_test is slow, and the test lacks the tag")

    def test_a_slow_row_without_its_evidence_refuses(self):
        row = ".github/ci/test-times.json's row //a:slow_test "
        unread = "and names no pr_p90_s, no pr_runs or no pr_samples it was read from on pull requests"
        pre_cut = {"placement": "pre-cut", "owners": [{"held": True}]}
        for fields, text in (
                ({"placement": "pull_request", "pr_p90_s": 600, "pr_runs": ["7"], "pr_samples": 1},
                 "is slow, but its pull-request p90, 600 s, is not above 600"),
                ({"placement": "pull_request", "pr_runs": ["7"], "pr_samples": 1},
                 "is slow with placement pull_request, " + unread),
                ({"placement": "pull_request", "pr_p90_s": 900, "pr_runs": [], "pr_samples": 1},
                 "is slow with placement pull_request, " + unread),
                ({"placement": "pull_request", "pr_p90_s": 900, "pr_runs": ["7"]},
                 "is slow with placement pull_request, " + unread),
                # A slow pre-cut row carries its owners' reading from before the cut too.
                (pre_cut, "is slow with placement pre-cut, " + unread),
                ({**pre_cut, "pr_runs": ["7"], "pr_samples": 1}, "is slow with placement pre-cut, " + unread),
                ({**pre_cut, "pr_p90_s": 600, "pr_runs": ["7"], "pr_samples": 1},
                 "is slow, but its pull-request p90, 600 s, is not above 600"),
                ({**pre_cut, "pr_p90_s": 601, "pr_samples": 1}, "is slow with placement pre-cut, " + unread),
                ({**pre_cut, "pr_p90_s": 601, "pr_runs": ["7"], "pr_samples": 0},
                 "is slow with placement pre-cut, " + unread),
                ({"placement": "pre-cut", "owners": [{"held": True}, {"held": False}], **Partition.PRE_CUT_READING},
                 "is slow with placement pre-cut, but not every owner of its work was kept off pull requests"),
                ({"placement": "pre-cut", "owners": [], **Partition.PRE_CUT_READING},
                 "is slow with placement pre-cut, and names no owner"),
                ({"placement": "later"}, "is slow with placement 'later', neither pull_request nor pre-cut")):
            table = Partition().table(**{"//a:slow_test": {"pack_s": 1, "slow": True, **fields}})
            self.assertRefused(table, row + text)
        table = Partition().table(**{"//a:slow_test": {"pack_s": 1, "placement": "pre-cut", "owners": [{"held": True}],
                                                        "slow": "yes"}})
        self.assertRefused(table, row + "says slow is 'yes', neither true nor false")

    def test_a_test_measured_above_600_s_on_pull_requests_must_be_slow(self):
        # R4: a test whose pull-request p90 is above 600 s runs in the merge group. Its row refuses
        # until it is slow, whenever the reading came, and the refusal names the reading.
        for row in ({"slow": False}, {}):
            table = Partition().table(**{"//a:arm_test": {**self.MEASURED, "pr_p90_s": 900, **row}})
            self.assertRefused(table, ".github/ci/test-times.json's row //a:arm_test reads a pull-request p90 of 900 s, "
                                      "above 600, and is not slow")
        # The same row slow, with its tag, passes: a row may become slow at any time from its readings.
        tagged = dict(GRAPH)
        tagged["//a:arm_test"] = {"kind": "go_test", "tags": ["slow"]}
        table = Partition().table(**{"//a:arm_test": {**self.MEASURED, "pr_p90_s": 900, "slow": True}})
        status, stderr = self.slow(table, tagged)
        self.assertEqual(status, 0, stderr)

    def test_a_row_read_at_600_s_or_less_and_a_pre_cut_reading_need_not_be_slow(self):
        # A pull_request row read at 600 s runs on pull requests.
        table = Partition().table(**{"//a:arm_test": {**self.MEASURED, "pr_p90_s": 600, "slow": False}})
        status, stderr = self.slow(table)
        self.assertEqual(status, 0, stderr)
        # A pre-cut row's reading is its owners' before the cut, not the test's own on pull requests.
        table = Partition().table(**{"//a:arm_test": {"pack_s": 1, "placement": "pre-cut", "owners": [{"held": True}],
                                                       **Partition.PRE_CUT_READING, "slow": False}})
        status, stderr = self.slow(table)
        self.assertEqual(status, 0, stderr)

    def test_merge_group_placement_needs_no_row(self):
        # The slow check needs no row of a placed test: it reads only the slow rows and the slow tags.
        table = Partition().table()
        for label in PLACED:
            del table["targets"][label]
        status, stderr = self.slow(table)
        self.assertEqual(status, 0, stderr)
        # A slow test is not placed too.
        both = dict(GRAPH)
        both["//x:x86_slow_test"] = {"kind": "go_test", "tags": ["x86_64", "merge-group-placement", "slow"]}
        self.assertRefused(Partition().table(), "//x:x86_slow_test is tagged slow and merge-group-placement", both)


class Impacted(unittest.TestCase):
    def git(self, *args, cwd):
        env = {**{k: v for k, v in os.environ.items() if not k.startswith("GIT_")},
               "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": "/dev/null", "GIT_AUTHOR_NAME": "T",
               "GIT_AUTHOR_EMAIL": "t@example.invalid", "GIT_COMMITTER_NAME": "T",
               "GIT_COMMITTER_EMAIL": "t@example.invalid"}
        return subprocess.run(["git", *args], cwd=cwd, env=env, check=True, capture_output=True, text=True).stdout.strip()

    def repository(self, root, head_version="8.9.0"):
        repo = root / "repo"
        repo.mkdir()
        self.git("init", "-q", "-b", "main", cwd=repo)
        (repo / "MODULE.bazel").write_text("module(name = 'x')\n")
        (repo / ".bazelversion").write_text("8.9.0\n")
        self.git("add", ".", cwd=repo)
        self.git("commit", "-q", "-m", "base", cwd=repo)
        base = self.git("rev-parse", "HEAD", cwd=repo)
        (repo / ".bazelversion").write_text(head_version + "\n")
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


unittest.main(argv=[sys.argv[0], *sys.argv[2:]], verbosity=2)
PY
