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
# release-comparison test outside x86_64, a browser test with no identity or two, a test the times
# table lacks), the bootstrap's dealt partition and the table's packed one, each leg's flags and
# daily list, the time limits, and the manifest and part files every leg validates.
# slow: placement comes from the target's tags, not the timing table. A test cannot carry both
# slow and merge-group-placement.
# impacted: bazel-diff's invocation over a worktree of the base, the worktree removed after, the
# whole graph where the commits name different Bazel versions, and the head job's actual home rc
# when the base predates its options, with an undefined-config refusal as a negative control.
set -euo pipefail
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
PYTHONDONTWRITEBYTECODE=1 python3 - "$script_dir" <<'PY'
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
    match = re.fullmatch(r'let t = tests\((.*)\) in \$t except attr\(tags, "\\bci-inner\\b", \$t\) except attr\(tags, "\\bci-service-inner\\b", \$t\)', text, re.S)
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

    def timeouts(self):
        lines = [line for line in self.output.read_text().splitlines() if line.startswith("timeouts=")]
        return json.loads(lines[-1].split("=", 1)[1])

    def queries(self):
        return self.log.read_text().splitlines() if self.log.exists() else []


EVERYTHING = sorted(label for label, rule in GRAPH.items() if rule["kind"].endswith("_test"))


class Routes(unittest.TestCase):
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
        self.assertIn('except attr(tags, "\\bci-service-inner\\b", $t)', population)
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
                selected = [label for job in ("test-arm64", "test-x86_64", "test-browser")
                            for label in graph.labels(job)]
                self.assertNotIn(image, selected)
                self.assertEqual(control in selected, expect_control)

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
            self.assertSelected(graph, ARM, X86_PR, BROWSER)
        removed = Graph()
        (removed.root / ".bazelrc").write_text("# the options of every Bazel command\n")
        git("commit", "-q", "-am", "remove the option", cwd=removed.root)
        self.assertEqual(removed.select("pull_request", impacted=["//a:arm_test"]).returncode, 0, removed.stderr)
        self.assertSelected(removed, ARM, X86_PR, BROWSER)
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
        self.assertEqual([legs[str(n)]["labels"] for n in range(1, 13)],
                         [[label] for label in arm] + [[] for _ in range(12 - len(arm))])
        for job, count in (("test-arm64", 12), ("test-x86_64", 15), ("test-browser", 7)):
            self.assertEqual(set(graph.selection()["legs"][job]), {str(n) for n in range(1, count + 1)})
            for n in range(1, count + 1):
                part = (graph.out / f"parts/{job}-{n}.txt").read_text().splitlines()
                self.assertEqual(part, graph.selection()["legs"][job][str(n)]["labels"])
        self.assertIn("dealt in turn", graph.stderr)
        self.assertIn("//a:arm_test", graph.stderr)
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
        # There are more legs than fixture tests: each of the six has its own leg.
        self.assertEqual([legs[str(n)]["labels"] for n in range(1, 7)],
                         [["//a:api_test"], ["//a:arm2_test"], ["//a:arm_test"], ["//b:wrapped_test"],
                          ["//.github/scripts:disk_watch_test"], ["//a:slow_test"]])
        self.assertIn("packed by", graph.stderr)

    def test_packing_places_excess_work_on_the_least_loaded_leg(self):
        labels = [f"//extra:test_{n:02d}" for n in range(13)]
        fixture = {label: {"kind": "sh_test"} for label in labels}
        rows = {label: {"uncached_seconds": 100 if n == 0 else 10} for n, label in enumerate(labels)}
        graph = Graph(graph=fixture, table={"targets": rows})
        self.assertEqual(graph.select("group", event="merge_group").returncode, 0, graph.stderr)
        legs = graph.selection()["legs"]["test-arm64"]
        self.assertEqual(legs["1"]["labels"], ["//extra:test_00"])
        self.assertEqual(legs["2"]["labels"], ["//extra:test_01", "//extra:test_12"])
        self.assertEqual(legs["2"]["predicted_test_seconds"], 20)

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
        self.assertEqual([legs[str(n)]["labels"] for n in range(1, 7)],
                         [["//a:api_test"], ["//a:arm2_test"], ["//a:arm_test"], ["//b:wrapped_test"],
                          ["//.github/scripts:disk_watch_test"], ["//a:slow_test"]])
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
        for label in X86:
            del table["targets"][label]
        del table["targets"]["//x:x86_slow_test"]
        graph = Graph(table=table)
        self.assertEqual(graph.select("full", event="schedule", ref="refs/heads/main").returncode, 0, graph.stderr)
        placed = sorted(label for leg in graph.selection()["legs"]["test-x86_64"].values() for label in leg["labels"])
        self.assertEqual(placed, sorted(X86 + ["//x:x86_slow_test"]))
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
                self.assertEqual(entry["machine_watch"], "//.github/scripts:disk_watch_test" in labels, entry)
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
        graph = Graph(graph=fixture)
        self.assertEqual(graph.select("group", event="merge_group").returncode, 0, graph.stderr)
        entries = graph.selection()["legs"]["test-x86_64"]
        for label in consumers:
            self.assertTrue(self.leg_of(graph, "test-x86_64", label)["dispatch_build_cache"], label)
        for label in nonconsumers:
            self.assertFalse(self.leg_of(graph, "test-x86_64", label)["dispatch_build_cache"], label)
        self.assertTrue(any(not entry["labels"] and not entry["dispatch_build_cache"] for entry in entries.values()))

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

    def test_time_limits(self):
        graph = Graph()
        self.assertEqual(graph.select("full", event="schedule", ref="refs/heads/main").returncode, 0, graph.stderr)
        self.assertEqual(graph.timeouts(), {**{f"test-arm64-{n}": 360 for n in range(1, 13)},
                                            **{f"test-x86_64-{n}": 360 for n in range(1, 16)},
                                            **{f"test-browser-{n}": 360 for n in range(1, 8)}})
        table = Partition().table()
        graph = Graph(table=table)
        self.assertEqual(graph.select("full", event="pull_request").returncode, 0, graph.stderr)
        timeouts = graph.timeouts()
        long_leg = next(n for n, leg in graph.selection()["legs"]["test-arm64"].items() if "//a:arm2_test" in leg["labels"])
        # Its deadline of 3,600 s and the family's setup of 10: 70 minutes over the ordinary 40.
        self.assertEqual(timeouts[f"test-arm64-{long_leg}"], 70)
        self.assertTrue(all(timeouts[f"test-arm64-{n}"] in (40, 70) for n in range(1, 13)))
        self.assertEqual(timeouts["test-x86_64-1"], 360)
        # The scheduled run of main takes the pair limit.
        pair = Graph(table=table)
        self.assertEqual(pair.select("full", event="schedule", ref="refs/heads/main").returncode, 0, pair.stderr)
        self.assertEqual(sorted({pair.timeouts()[f"test-arm64-{n}"] for n in range(1, 13)}), [70])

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


class Slow(unittest.TestCase):
    def slow(self, table=None, graph=None):
        result = Graph(graph, table=table)
        status = result.run(["slow"]).returncode
        return status, result.stderr

    def test_existing_slow_tags_do_not_require_timing_rows(self):
        status, stderr = self.slow(table={"targets": {}})
        self.assertEqual(status, 0, stderr)
        self.assertIn("2 tests carry the tag", stderr)
        self.assertEqual(self.slow()[0], 0)

    def test_the_table_does_not_create_or_remove_placement(self):
        table = {"targets": {"//a:arm_test": {"uncached_seconds": 900}, "//a:slow_test": {"uncached_seconds": 1}}}
        graph = Graph(table=table)
        self.assertEqual(graph.select("pull_request", impacted=["//a:arm_test", "//a:slow_test"]).returncode, 0,
                         graph.stderr)
        selected = {label for leg in graph.selection()["legs"]["test-arm64"].values() for label in leg["labels"]}
        self.assertIn("//a:arm_test", selected)
        self.assertNotIn("//a:slow_test", selected)
        self.assertEqual(self.slow(table)[0], 0)

    def test_slow_and_merge_group_placement_cannot_both_be_set(self):
        both = dict(GRAPH)
        both["//x:x86_slow_test"] = {"kind": "go_test", "tags": ["x86_64", "merge-group-placement", "slow"]}
        status, stderr = self.slow(graph=both)
        self.assertEqual(status, 1, stderr)
        self.assertIn("//x:x86_slow_test is tagged slow and merge-group-placement", stderr)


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
