#!/usr/bin/env bash
# The cases of .github/scripts/ci-targets/targets.py and impacted.sh, run through the real
# programs over a fixture graph a fake `bazel query` answers (and, for impacted.sh, a fake
# bazel-diff over a real git repository), so no Bazel runs here.
#
# select: each route's population (a merge group or the train selects every required test, whatever
# the change reaches; a change to a file a run of ci.yaml executes, to an option line of .bazelrc,
# or to the program every test runs under (.bazelrc's --run_under), selects every test on
# pull_request, and no other file widens what the graph reaches; every route leaves out
# graph-audit; the scheduled full run places every other test but the inners in
# exactly one class population; pull_request leaves out each reached test whose effective timeout
# (its timeout attribute, else its size's) is long or eternal, each tagged external and each reader
# of the listener image, so it has no image leg, which every other route keeps, names each in one
# `select:` line and in pr-left-out.json, and keeps a small test with a moderate timeout and a large
# one with a short timeout; merge-group, train and manual
# main full fixtures leave out merge-group-excluded; pull-request, schedule and named test-x86_64
# fixtures keep e2e_ask_card; the release fixture selects exactly the release-comparison set;
# build-parts hold a pull request's impacted rules, or every rule of //... where it selects every
# test, as explicit labels, but the manual ones and every test its parts hold or it leaves out,
# over legs of at most 1000 labels each, never more than 6 nor than its packages, each package
# whole, dealt largest first; an empty change and every other route give one empty leg, and
# `build-legs` names them),
# the refusals (a failed query of those rules among them; a
# release-comparison test outside x86_64, a browser test with no identity or two, an arm64 test with a
# leg-prepare tag, a browser test tagged requires-docker, ci-step or not, and on pull_request an
# empty answer: an impacted file naming no target of this repository, and a change whose impacted
# targets hold no test, where an empty change passes; a failed bazel query, the CI tools'
# dependency query among them, run with --keep_going so Bazel names every missing label and its
# partial result is refused, which carries every ERROR line of Bazel's but the closers that name
# nothing, each once (a fault Bazel handled, `Evaluation of query "<expr>" failed: <fault>`, kept),
# continuation lines and a Starlark traceback's closing `Error in` line joined, and on the data
# walk `<rule> lists <label> in its data`, replayed on targets job 153098762465's own stderr), the
# legs each class needs (one per LEG_SECONDS of estimated work or per its longest test, at least one,
# never more than the job's maximum, so a tiny selection starts one leg a class and an empty class
# one empty leg), the bootstrap's dealt partition and the table's packed one, each leg's flags and
# daily list, the docker fact of a ci-step test (the test Docker's canary: in no part; where the
# route keeps it and no leg of its class has docker already, exactly one leg of its class gets it,
# the least loaded leg, which is the class's one empty leg where it selected no test; an unimpacted
# canary, one of a class the route leaves out, or one a pull request leaves out for its external
# tag or timeout, gives none), the time limits, the `legs` output
# every test job builds its matrix from, and the manifest and part files every leg validates. Every
# selected test that inherits ENVOY_SMOKE_IMAGE or
# ENVOY_SMOKE_HELD_PORT_IMAGE runs in test-x86_64's image leg, its last, which holds nothing else and
# exists on every selection that holds a reader, while the other x86_64 tests pack into the legs
# before it; with no such test there is no image leg; every selected label is in exactly one leg; and
# a reader outside the x86_64 class refuses.
# The named route's labels: a dispatch that names labels selects exactly them, partitioned as
# usual; one refusal names each label it cannot run and why, whichever stage finds it: a word that
# holds query syntax (a quote, a parenthesis, a comma, an operator), before any query, a target
# pattern, a label of no target or no package (read from Bazel's own report), a label of another
# class, one that is no test, a held inner, a graph audit or a rig executable (a binary of a rig
# collector, whatever its kind); a query that fails, the label query or any after it, keeps the
# reasons found before it; a newline in labels starts no line of its own in the refusal; it refuses
# labels on any other route; an empty or blank labels writes, on every route, the same files as no
# labels at all. The stand-in Bazel answers a set(...) only as quoted_set writes it.
# A selected test whose (architecture, set) pair bazel/remote/property-sets.json does not list
# refuses on every route, each architecture's pair its own, and so does a test a pull request leaves
# to the group; so does a test whose exec_properties hold a key without the test. prefix, test.arch
# or test.OSFamily; the group route, which reads all of //..., also refuses a listed pair no test of
# //... asks for; a list that is missing, malformed, unsorted or holds a pair twice refuses, each
# with its own message. Every test a route reads that is tagged local, no-remote, no-remote-exec or
# exclusive, or sets local = True, refuses on every route, one the route leaves out too, each named,
# while exclusive-if-local, no-sandbox and requires-network are selected.
# A test's timeout, size, tags and env_inherit alone keep it off pull requests: the table places no test.
# impacted: bazel-diff's invocation over a worktree of the base, the worktree removed after, the
# whole graph where the commits name different Bazel versions, and the head job's actual home rc
# when the base predates its options, with an undefined-config refusal as a negative control.
# ci config: a `bazel test --config=ci` over the checkout's .bazelrc (and the files it imports) and
# setup-bazel's home rc keeps going after a failure (build:ci --keep_going), read in Bazel's order
# of rc lines, with the line removed and lines that turn it off as negative controls.
set -euo pipefail
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
PYTHONDONTWRITEBYTECODE=1 python3 - "$script_dir" <<'PY'
import importlib.util
import json
import math
import os
from pathlib import Path
import shlex
import shutil
import subprocess
import sys
import tempfile
import textwrap
import unittest
from unittest import mock

HERE = Path(sys.argv[1])
TARGETS = HERE / "targets.py"
QUERY = HERE / "bazel_query.py"
IMPACTED = HERE / "impacted.sh"

FAKE_BAZEL = textwrap.dedent(r'''
    #!/usr/bin/env python3
    """A `bazel query --output=xml --query_file=<file>` over the fixture graph in FAKE_GRAPH,
    answering the shapes targets.py sends (and --output=label for the CI tools' dependencies, the
    labels --labels names and the rig executables among them, and the rules a pull request builds),
    each set(...) only as targets.py's quoted_set writes it, and logging each query to FAKE_LOG.
    Where FAKE_STDERR names a file, it prints that file and exits FAKE_EXIT, as a real job's query
    did, on each query whose text holds FAKE_STDERR_MATCH (every query where that is unset)."""
    import json, os, re, sys
    from xml.sax.saxutils import quoteattr
    args = sys.argv[1:]
    graph = json.load(open(os.environ["FAKE_GRAPH"]))
    if args[:1] != ["query"] or not {"--output=xml", "--output=label"} & set(args):
        sys.exit(f"fake bazel: unexpected command {args}")
    text = open(next(a.split("=", 1)[1] for a in args if a.startswith("--query_file="))).read().strip()
    with open(os.environ["FAKE_LOG"], "a") as log:
        log.write(text + "\n")
    if os.environ.get("FAKE_STDERR") and os.environ.get("FAKE_STDERR_MATCH", "") in text:
        sys.stderr.write(open(os.environ["FAKE_STDERR"]).read())
        sys.exit(int(os.environ["FAKE_EXIT"]))
    # Bazel 8.9.0's query with errors (QueryEnvironmentBasedCommand, AbstractBlazeQueryEnvironment):
    # with --keep_going it warns, reports every error, a missing label as `Skipping '<label>': ...`,
    # and exits 3 on its partial result; without, it stops at the first error and exits 7.
    keep_going = "--keep_going" in args
    failed = 3 if keep_going else 7
    def is_test(label):
        return graph[label]["kind"].endswith("_test")
    rig = {item for rule in graph.values() if rule["kind"] == "rig_binaries" for item in rule.get("binaries", [])}
    def listed(expression):
        # Each label in double quotes, sorted, one space apart: any other set(...) is a query
        # targets.py must not send, so it fails here rather than being answered.
        labels = re.findall(r'"([^"]+)"', expression)
        if expression != "set(" + " ".join(f'"{label}"' for label in sorted(labels)) + ")":
            sys.exit(f"fake bazel: {expression!r} is no set(...) as quoted_set writes it")
        return labels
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
        rig_of = re.fullmatch(r'(set\(.*\)) intersect labels\(binaries, kind\("\^rig_binaries rule\$", //\.\.\.\)\)', text)
        if rig_of:
            print("\n".join(sorted(set(listed(rig_of.group(1))) & rig)))
            sys.exit(0)
        build = re.fullmatch(r'let r = kind\(rule, (//\.\.\.|set\(.*\))\) in \$r'
                             r'( except attr\(tags, "\\bmanual\\b", \$r\))?', text, re.S)
        if build:
            # kind(rule, ...) drops a source file: one of kind "source file" in the graph, or a label
            # the graph does not hold.
            universe = list(graph) if build.group(1) == "//..." else listed(build.group(1))
            rules = [label for label in universe if label in graph and graph[label]["kind"] != "source file"]
            if any(graph[label].get("silent_failure") for label in rules):
                sys.stderr.write("Loading: 0 packages loaded\n")
                sys.exit(failed)
            if build.group(2):
                rules = [label for label in rules if "manual" not in graph[label].get("tags", [])]
            print("\n".join(sorted(rules)))
            sys.exit(0)
        match = re.fullmatch(r'kind\("source file", deps\((set\(.*\))\)\) \+ buildfiles\(deps\(\1\)\)', text)
        if not match and not text.startswith("set("):
            sys.exit(f"fake bazel: unexpected label query {text!r}")
        tools = listed(match.group(1) if match else text)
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
            report_missing(unknown)
        return [label for label in labels if is_test(label)]
    match = re.fullmatch(r'let t = tests\((.*)\) in \$t except attr\(tags, "\\bci-inner\\b", \$t\) except attr\(tags, "\\bci-service-inner\\b", \$t\) except attr\(tags, "\\bci-step\\b", \$t\) except labels\(binaries, kind\("\^rig_binaries rule\$", //\.\.\.\)\)', text, re.S)
    steps = re.fullmatch(r'attr\(tags, "\\bci-step\\b", tests\((.*)\)\)', text, re.S)
    if match:
        labels = universe_tests(match.group(1))
        labels = [label for label in labels if not ({"ci-inner", "ci-service-inner", "ci-step"} & set(graph[label].get("tags", [])))]
        labels = [label for label in labels if label not in rig]
    elif steps:
        labels = [label for label in universe_tests(steps.group(1)) if "ci-step" in graph[label].get("tags", [])]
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
        if rule is None or rule["kind"] == "source file":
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
        for name in ("size", "timeout"):
            if rule.get(name):
                print(f'        <string name="{name}" value={quoteattr(rule[name])}/>')
        if rule.get("exec_properties"):
            print('        <dict name="exec_properties">' + "".join(
                f'<pair><string value={quoteattr(k)}/><string value={quoteattr(v)}/></pair>'
                for k, v in rule["exec_properties"].items()) + '</dict>')
        if "local" in rule:
            print(f'        <boolean name="local" value="{"true" if rule["local"] else "false"}"/>')
        print('    </rule>')
    print('</query>')
''').lstrip()

E2E_DATA = "//packages/dispatch:e2e_data"
GRAPH = {
    "//a:lib": {"kind": "go_library"},
    "//a:arm_test": {"kind": "go_test"},
    "//a:arm2_test": {"kind": "sh_test", "tags": ["deadline:3600"], "data": ["//a:arm2_test_inner"]},
    "//a:arm2_test_inner": {"kind": "go_test", "tags": ["ci-inner", "manual"]},
    "//a:external_test": {"kind": "go_test", "tags": ["external"]},
    # #8816's with_tools_test: @bun_checkout's install in its own data, in its canonical form.
    "//a:api_test": {"kind": "sh_test",
                     "data": ["//a:api_inner", "@@+_repo_rules+bun_checkout//:install", "//a:fixture.json"]},
    "//a:api_inner": {"kind": "go_test", "tags": ["ci-inner", "manual"]},
    # A deadline wrapper over such a test: the install is a wrapper deeper.
    "//b:wrapped_test": {"kind": "sh_test", "tags": ["deadline:600"], "data": ["//b:wrapped_tools"]},
    "//b:wrapped_tools": {"kind": "sh_test", "tags": ["ci-inner", "manual"], "data": ["@bun_checkout//:install"]},
    "//.github/scripts:disk_watch_test": {"kind": "sh_test", "tags": ["requires-userns"]},
    "//x:x86_test": {"kind": "go_test", "tags": ["x86_64"]},
    "//packages/dispatch:e2e_ask_card": {"kind": "sh_test",
                                         "tags": ["x86_64", "exclusive-if-local", "leg-prepare:dispatch-host", "merge-group-excluded"],
                                         "data": [E2E_DATA]},
    E2E_DATA: {"kind": "filegroup", "data": ["//packages/dispatch:e2e_inputs"]},
    "//packages/dispatch:e2e_inputs": {"kind": "filegroup"},
    # The two-build tests: the release route runs the two tagged release-comparison. The cacheable
    # previous scenario holds its pinned release; the newest-release scenario, which builds the
    # release a release dispatch names, is the release comparison and leaves merge groups.
    "//packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test": {
        "kind": "sh_test", "tags": ["x86_64"]},
    "//packages/envoy/cmd/dispatch:dispatch_twobuild_newest_release_test": {
        "kind": "sh_test",
        "tags": ["x86_64", "merge-group-excluded", "release-comparison"]},
    "//packages/dispatch:e2e_cross_build_previous": {
        "kind": "sh_test",
        "tags": ["x86_64", "exclusive-if-local", "leg-prepare:dispatch-host", "release-comparison"],
        "data": [E2E_DATA]},
    "//packages/envoy/cmd/dispatch:dispatch_twobuild_same_test": {"kind": "sh_test", "tags": ["x86_64"]},
    "//packages/dispatch:e2e_full_shard_1": {"kind": "sh_test",
                                            "tags": ["browser", "e2e-lane:full", "e2e-shard:1", "exclusive-if-local"],
                                            "data": [E2E_DATA]},
    "//packages/dispatch:e2e_chromium_bus": {"kind": "sh_test",
                                            "tags": ["browser", "e2e-project:chromium-bus", "exclusive-if-local"],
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
# The arm64 tests but //a:external_test, which a pull request leaves out and every other route adds.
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
# A widened pull request's build list: every rule of the graph, explicit labels, less the manual
# ones and every test the selection puts in a part, which its leg builds, or leaves out (external,
# or a reader of the listener image), which the merge group builds and runs.
WIDE_BUILD = sorted(label for label, rule in GRAPH.items() if "manual" not in rule.get("tags", [])
                    and label not in ARM + X86 + BROWSER + ["//a:external_test"] + IMAGE)
# The test Docker's canary: tagged ci-step, so it is in no part and runs as a step of a leg whose
# entry says docker, and requires-docker, the fact it names.
CANARY = "//packages/envoy/internal/dockercanary:dockercanary_test"
CANARY_TAGS = ["ci-step", "external", "manual", "requires-docker"]
JOBS = ("test-arm64", "test-x86_64", "test-browser")
# The most legs each test job may take: the counts every run took before the count followed the
# selection (targets.py's JOBS), written here so that a change to them is a change to this test.
MOST = {"test-arm64": 12, "test-x86_64": 15, "test-browser": 7}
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
PROPERTY_SETS = "bazel/remote/property-sets.json"


def asked_property_sets(graph):
    """The (architecture, set) pairs the fixture graph's tests ask for, each its test.-prefixed
    exec_properties without the prefix and the architecture of its class, sorted as the list is: the
    list a fixture repository holds unless a case writes its own."""
    rig = {item for rule in graph.values() if rule["kind"] == "rig_binaries" for item in rule.get("binaries", [])}
    pairs = set()
    for label, rule in graph.items():
        tags = rule.get("tags", [])
        if not rule["kind"].endswith("_test") or {"ci-inner", "ci-service-inner"} & set(tags) or label in rig:
            continue
        arch = "x86_64" if "browser" in tags or "x86_64" in tags else "arm64"
        properties = {k[len("test."):]: v for k, v in rule.get("exec_properties", {}).items() if k.startswith("test.")}
        pairs.add(tuple(sorted({**properties, "arch": arch}.items())))
    return [dict(pair) for pair in sorted(pairs)]


class Graph:
    made = []

    def __init__(self, graph=None, table=None, property_sets=None):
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
        sets = asked_property_sets(GRAPH if graph is None else graph) if property_sets is None else property_sets
        (self.root / PROPERTY_SETS).parent.mkdir(parents=True)
        (self.root / PROPERTY_SETS).write_text(json.dumps(sets) + "\n")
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
                "CI_LEG_FRESH": fresh}

    def select(self, route, *, job="", impacted=None, event="pull_request", ref="refs/pull/1/merge", daily_pair="",
               fresh="", labels=None, times=None):
        args = ["select", "--route", route, "--out", str(self.out)]
        if job:
            args += ["--job", job]
        if labels is not None:
            # One argument, as ci.yaml's targets job passes it, so a value that starts with - is a value.
            args += [f"--labels={labels}"]
        if impacted is not None:
            path = self.tmp / "impacted.txt"
            path.write_text("".join(f"{line}\n" for line in impacted))
            args += ["--impacted", str(path), "--base", self.base]
        if times is not None:
            path = self.tmp / "live-times.json"
            path.write_text(times if isinstance(times, str) else json.dumps(times))
            args += ["--times", str(path)]
        return self.run(args, event=event, ref=ref, daily_pair=daily_pair, fresh=fresh)

    def written(self):
        """Every file select wrote under --out, by path, and what it appended to GITHUB_OUTPUT."""
        files = {str(path.relative_to(self.out)): path.read_bytes()
                 for path in sorted(self.out.rglob("*")) if path.is_file()}
        files["$GITHUB_OUTPUT"] = self.output.read_bytes()
        return files

    def clear(self):
        shutil.rmtree(self.out, ignore_errors=True)
        self.output.unlink(missing_ok=True)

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

    def pr_left_out(self):
        """pr-left-out.json: each reached test the pull_request route leaves out, with its reason."""
        return json.loads((self.out / "pr-left-out.json").read_text())

    def build_parts(self):
        """Each build-parts/<n>.txt, what leg n of a pull request's `build` job builds, one label a
        line, for n in the `build-legs` output, which must be 1 to their count."""
        numbers = self.outputs("build-legs")
        files = sorted(path.name for path in (self.out / "build-parts").iterdir())
        if numbers != list(range(1, len(numbers) + 1)) or files != sorted(f"{n}.txt" for n in numbers):
            raise AssertionError(f"build-legs={numbers} and build-parts holds {files}")
        return [(self.out / "build-parts" / f"{number}.txt").read_text().splitlines() for number in numbers]

    def build(self):
        """Every label the `build` job's legs build, sorted."""
        return sorted(label for part in self.build_parts() for label in part)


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

    def test_pull_request_selects_the_impacted_fast_tests_and_keeps_e2e_ask_card(self):
        graph = Graph()
        impacted = [*EVERYTHING, "//a:lib", "@@rules_go+//go:def", "@//a:arm_test"]
        self.assertEqual(graph.select("pull_request", impacted=impacted).returncode, 0, graph.stderr)
        # No external test and no reader of the listener image, so no image leg.
        self.assertSelected(graph, ARM, X86, BROWSER)
        self.assertEqual(graph.pr_left_out(), {"//a:external_test": "external",
                                               **{label: "listener image" for label in IMAGE}})
        population = graph.queries()[0]
        self.assertTrue(population.startswith('let t = tests(set("//'), population)
        self.assertIn('except attr(tags, "\\bci-inner\\b", $t)', population)
        self.assertIn('except attr(tags, "\\bci-service-inner\\b", $t)', population)
        self.assertIn('except attr(tags, "\\bci-step\\b", $t)', population)
        self.assertIn('except labels(binaries, kind("^rig_binaries rule$", //...))', population)
        self.assertNotIn("@@rules_go", population)
        # Only what the impacted file names: an impacted set without the browser tests selects none.
        narrow = Graph()
        self.assertEqual(narrow.select("pull_request", impacted=["//a:arm_test", "//a:lib"]).returncode, 0)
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
        self.assertEqual(empty.build_parts(), [[]])
        self.assertEqual(empty.pr_left_out(), {})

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

    def test_group_routes_leave_out_merge_group_excluded(self):
        for event, ref in (("merge_group", "refs/heads/gh-readonly-queue/main/pr-1-abc"),
                           ("workflow_dispatch", "refs/heads/force-march/train")):
            graph = Graph()
            self.assertEqual(graph.select("group", impacted=EVERYTHING, event=event, ref=ref).returncode, 0, graph.stderr)
            self.assertSelected(graph, ARM + ["//a:external_test"], [l for l in X86 if l not in EXCLUDED],
                                BROWSER, IMAGE)
            self.assertEqual(graph.selection()["route"], "group")

    def test_full_and_impacted_whole_graph_select_every_test(self):
        graph = Graph()
        self.assertEqual(graph.select("full", event="schedule", ref="refs/heads/main").returncode, 0, graph.stderr)
        self.assertSelected(graph, ARM + ["//a:external_test"], X86, BROWSER, IMAGE)
        self.assertIn("tests(//...)", graph.queries()[0])
        self.assertEqual(graph.build_parts(), [[]])
        self.assertEqual(graph.pr_left_out(), {})
        # impacted.sh's //... (the two commits could not be compared) is the whole graph too.
        whole = Graph()
        self.assertEqual(whole.select("pull_request", impacted=["//..."]).returncode, 0, whole.stderr)
        self.assertIn("tests(//...)", whole.queries()[0])
        self.assertSelected(whole, ARM, X86, BROWSER)
        # Explicit labels, which the build legs can split, not the pattern //...: every rule of it.
        self.assertEqual(whole.build(), WIDE_BUILD)
        self.assertIn('let r = kind(rule, //...) in $r except attr(tags, "\\bmanual\\b", $r)', whole.queries())

    def test_manual_main_full_leaves_out_merge_group_excluded(self):
        graph = Graph()
        self.assertEqual(graph.select("full", event="workflow_dispatch", ref="refs/heads/main").returncode, 0,
                         graph.stderr)
        self.assertSelected(graph, ARM + ["//a:external_test"], [l for l in X86 if l not in EXCLUDED],
                            BROWSER, IMAGE)
        self.assertEqual(graph.selection()["route"], "full")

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

    def test_a_ci_excluded_test_is_left_out_of_every_route_and_a_manual_one_is_not(self):
        # A test tagged ci-excluded needs a server no CI configuration starts: no route places it,
        # manual or not. The control: a test tagged manual alone is still placed.
        excluded = "//a:opt_in_server_test"
        control = "//a:independent_manual_test"
        fixture = dict(GRAPH)
        fixture[excluded] = {"kind": "go_test", "tags": ["manual", "ci-excluded"]}
        fixture[control] = {"kind": "sh_test", "tags": ["manual"]}
        for route, kwargs in (("pull_request", {"impacted": [excluded, control]}),
                              ("group", {"impacted": EVERYTHING + [excluded, control], "event": "merge_group",
                                         "ref": "refs/heads/gh-readonly-queue/main/pr-1-abc"}),
                              ("full", {"event": "schedule", "ref": "refs/heads/main"}),
                              ("named", {"job": "test-arm64", "event": "workflow_dispatch", "ref": "refs/heads/feature"})):
            graph = Graph(fixture)
            self.assertEqual(graph.select(route, **kwargs).returncode, 0, graph.stderr)
            placed = {label for job in JOBS for label in graph.labels(job)}
            self.assertNotIn(excluded, placed, route)
            self.assertIn(control, placed, route)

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
                self.assertSelected(graph, ARM + ["//a:external_test"],
                                    [l for l in X86 if l not in EXCLUDED], BROWSER, IMAGE)

    def test_a_change_to_what_the_run_executes_selects_every_test(self):
        # A change reaching only //a:arm_test through the graph selects every test the route can
        # select when it touches a file a run of ci.yaml executes, on a pull request.
        for path in [*EXECUTED, *EXECUTION_DATA]:
            graph = Graph()
            graph.change(path)
            self.assertEqual(graph.select("pull_request", impacted=["//a:arm_test"]).returncode, 0, graph.stderr)
            self.assertIn("tests(//...)", graph.queries()[0], path)
            self.assertIn(path, graph.stderr, path)
            self.assertSelected(graph, ARM, X86, BROWSER)
            self.assertEqual(graph.build(), WIDE_BUILD, path)
        # Any other file reaches only the targets the graph says it reaches: a script named in a
        # comment alone, a script's test, and another workflow with its own script.
        for path in NOT_EXECUTED:
            graph = Graph()
            graph.change(path)
            self.assertEqual(graph.select("pull_request", impacted=["//a:arm_test"]).returncode, 0, graph.stderr)
            self.assertSelected(graph, ["//a:arm_test"], [], [])
            # Its one impacted rule is a test its leg builds, so the build job has nothing to build.
            self.assertEqual(graph.build_parts(), [[]], path)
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
            self.assertSelected(graph, ARM, X86, BROWSER)
            self.assertEqual(graph.build(), WIDE_BUILD, text)
        removed = Graph()
        (removed.root / ".bazelrc").write_text("# the options of every Bazel command\n")
        git("commit", "-q", "-am", "remove the option", cwd=removed.root)
        self.assertEqual(removed.select("pull_request", impacted=["//a:arm_test"]).returncode, 0, removed.stderr)
        self.assertSelected(removed, ARM, X86, BROWSER)
        for text in ("# another comment\n", "\n", "   \n"):
            graph = Graph()
            graph.change(".bazelrc", text)
            self.assertEqual(graph.select("pull_request", impacted=["//a:arm_test"]).returncode, 0, graph.stderr)
            self.assertSelected(graph, ["//a:arm_test"], [], [])
            self.assertNotIn("every test is selected", graph.stderr, repr(text))

    def test_a_change_to_the_program_every_test_runs_under_selects_every_test(self):
        # .bazelrc runs every test under bazel/sh/test-path.sh (--run_under), and the query graph
        # bazel-diff hashes holds no test's edge to it: a change to the program, or to the BUILD file
        # that builds it, selects every test on a pull request.
        for path in ("bazel/sh/test-path.sh", "bazel/sh/BUILD.bazel"):
            graph = Graph()
            (graph.root / "bazel" / "sh").mkdir(parents=True, exist_ok=True)
            # A new file: change() commits with -a, which takes a tracked file alone.
            (graph.root / path).touch()
            git("add", path, cwd=graph.root)
            graph.change(path)
            self.assertEqual(graph.select("pull_request", impacted=["//a:arm_test"]).returncode, 0, graph.stderr)
            self.assertIn("tests(//...)", graph.queries()[0], path)
            self.assertIn("the program every test runs under", graph.stderr, path)
            self.assertSelected(graph, ARM, X86, BROWSER)

    def test_named_takes_the_whole_class_of_its_job(self):
        graph = Graph()
        result = graph.select("named", job="test-x86_64", event="workflow_dispatch", ref="refs/heads/feature")
        self.assertEqual(result.returncode, 0, graph.stderr)
        self.assertSelected(graph, [], X86, [], IMAGE)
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


# Bazel 8.9.0's stderr for `bazel query --keep_going --output=label` over a set holding a label its
# package does not declare and a label of no package, as the real Bazel printed it in a Legion pod,
# its checkout path written /work.
REAL_MISSING_LABELS_STDERR = (
    "ERROR: Skipping '//.github/scripts:no_such_target_8855': no such target '//.github/scripts:no_such_target_8855': "
    "target 'no_such_target_8855' not declared in package '.github/scripts' defined by /work/.github/scripts/BUILD.bazel\n"
    "ERROR: Skipping '//no/such/pkg8855:x': no such package 'no/such/pkg8855': BUILD file not found in any of the "
    "following directories. Add a BUILD file to a directory to mark it as a package.\n"
    " - no/such/pkg8855\n"
    "WARNING: --keep_going specified, ignoring errors. Results may be inaccurate\n")


class Labels(unittest.TestCase):
    """The named route's labels: a dispatch that names them runs exactly them, as it would run
    them among its class, and an empty or blank one changes no route's selection."""

    def named(self, graph, job, labels):
        return graph.select("named", job=job, event="workflow_dispatch", ref="refs/heads/feature", labels=labels)

    def test_labels_select_exactly_them_partitioned_as_usual(self):
        # The labels decide which tests run and in which job; the packing places them as it places
        # a whole class. The table's times spread them over legs, so each running in exactly one leg
        # is a claim across several. external_test, which a named dispatch keeps, runs.
        table = Partition().table(**{"//a:api_test": {"uncached_seconds": 500}, "//a:arm2_test": {"uncached_seconds": 300},
                                     "//a:arm_test": {"uncached_seconds": 250}, "//a:external_test": {"uncached_seconds": 100}})
        graph = Graph(table=table)
        result = self.named(graph, "test-arm64", "//a:arm_test //a:api_test\n//a:arm2_test  //a:external_test")
        self.assertEqual(result.returncode, 0, graph.stderr)
        legs = graph.selection()["legs"]
        # Every label named once, and no test of the class the labels do not name (//b:wrapped_test).
        self.assertCountEqual([label for entry in legs["test-arm64"].values() for label in entry["labels"]],
                              ["//a:api_test", "//a:arm2_test", "//a:arm_test", "//a:external_test"])
        for job in ("test-x86_64", "test-browser"):
            self.assertEqual([label for entry in legs[job].values() for label in entry["labels"]], [], job)
        self.assertEqual(graph.selection()["started"], ["test-arm64"])
        # A reader of the listener image goes to test-x86_64's image leg, its last, as on every route.
        image = Graph()
        result = self.named(image, "test-x86_64", "//packages/envoy/internal/smoke:smoke_test //x:x86_test")
        self.assertEqual(result.returncode, 0, image.stderr)
        x86 = image.selection()["legs"]["test-x86_64"]
        self.assertEqual(x86[image.image_leg()]["labels"], ["//packages/envoy/internal/smoke:smoke_test"])
        self.assertCountEqual([label for entry in x86.values() for label in entry["labels"]],
                              ["//packages/envoy/internal/smoke:smoke_test", "//x:x86_test"])
        # The main repository's label in its other spellings, and twice, is the one label.
        spelled = Graph()
        self.assertEqual(self.named(spelled, "test-arm64", "@//a:arm_test @@//a:arm_test").returncode, 0, spelled.stderr)
        self.assertEqual(spelled.labels("test-arm64"), ["//a:arm_test"])

    def test_a_label_the_named_route_cannot_run_is_refused_by_name(self):
        fixture = dict(GRAPH)
        fixture["//a:service_test_run"] = {"kind": "sh_test", "tags": ["manual", "ci-service-inner"]}
        fixture["//a:rig_binary"] = {"kind": "go_test", "tags": ["manual"]}
        fixture["//a:rig_tool"] = {"kind": "go_binary"}
        fixture["//a:rig_test_binaries"] = {"kind": "rig_binaries", "binaries": ["//a:rig_binary", "//a:rig_tool"]}
        fixture["//a:suite"] = {"kind": "test_suite"}
        fixture["//a:fixture.json"] = {"kind": "source file"}
        fixture["//packages/envoy:smoke_image"] = {"kind": "sh_test",
                                                   "tags": ["x86_64", "release-comparison", "ci-shared-image"]}
        for job, label, why in (
            ("test-arm64", "//x:x86_test", "//x:x86_test is left out of the route (the x86_64 class, not test-arm64's)"),
            ("test-x86_64", "//a:arm_test", "//a:arm_test is left out of the route (the arm64 class, not test-x86_64's)"),
            ("test-arm64", "//a:lib", "//a:lib is no test but a go_library rule"),
            ("test-arm64", "//a:suite", "//a:suite is no test but a test_suite rule"),
            ("test-arm64", "//a:fixture.json", "//a:fixture.json is no test, nor any rule"),
            ("test-arm64", "//a:gone_test", "//a:gone_test is no target: Bazel's query found no such target"),
            ("test-arm64", "//bazel/...", "//bazel/... is a target pattern, not one test's label"),
            ("test-arm64", "//...", "//... is a target pattern, not one test's label"),
            ("test-arm64", "//a:all", "//a:all is a target pattern, not one test's label"),
            ("test-arm64", "//a:*", "//a:* is a target pattern, not one test's label"),
            ("test-arm64", "//a", "//a is not written //<package>:<name>"),
            ("test-arm64", "@rules_go//go:def", "@rules_go//go:def is no label of this repository"),
            ("test-arm64", "//a:arm2_test_inner", "//a:arm2_test_inner is tagged ci-inner, so only the test that holds it runs it"),
            ("test-arm64", "//a:service_test_run", "//a:service_test_run is tagged ci-service-inner, so only the test that holds it runs it"),
            ("test-arm64", "//a:graph_audit_test", "//a:graph_audit_test is left out of the route (graph-audit)"),
            ("test-x86_64", "//packages/envoy:smoke_image", "//packages/envoy:smoke_image is left out of the route (ci-shared-image)"),
            ("test-arm64", "//a:rig_binary", "//a:rig_binary is an executable a rig_binaries collector holds"),
            ("test-arm64", "//a:rig_tool", "//a:rig_tool is an executable a rig_binaries collector holds"),
            ("test-arm64", "set(//a:arm_test)", "set(//a:arm_test) is no label: it holds '(', ')'"),
            ("test-arm64", "//a:x,y", "//a:x,y is no label: it holds ','"),
        ):
            with self.subTest(label=label):
                graph = Graph(fixture)
                # Beside a label the dispatch can run, one it cannot refuses the whole selection.
                runnable = "//a:arm_test" if job == "test-arm64" else "//x:x86_test"
                result = self.named(graph, job, f"{runnable} {label}")
                self.assertEqual(result.returncode, 1, graph.stderr)
                self.assertIn("::error::", graph.stderr)
                self.assertIn(why, graph.stderr)
                self.assertFalse((graph.out / "selection.json").exists())
        # The one refusal names every label the dispatch cannot run, whichever stage finds it: a
        # pattern before any query, a missing target from the label query, another class's test and
        # a library after the population; and no label it can run.
        mixed = Graph()
        self.assertEqual(self.named(mixed, "test-arm64", "//x:x86_test //a:all //a:gone_test //a:lib //a:arm_test").returncode, 1)
        for why in ("//a:all is a target pattern", "//a:gone_test is no target: Bazel's query found no such target",
                    "//x:x86_test is left out of the route", "//a:lib is no test"):
            self.assertIn(why, mixed.stderr)
        self.assertNotIn("//a:arm_test is", mixed.stderr)
        self.assertEqual(mixed.stderr.count("::error::"), 1, mixed.stderr)

    def test_a_word_outside_the_label_alphabet_is_no_label_and_runs_no_query(self):
        # A label of --labels holds letters, digits and the punctuation of a word Bazel's query reads
        # unquoted, a narrower alphabet than the double quotes quoted_set writes need, so a word
        # holding anything else is refused by name before any query runs.
        graph = Graph()
        result = self.named(graph, "test-arm64", '//a:arm_test"+"//x:x86_test //a:x)')
        self.assertEqual(result.returncode, 1, graph.stderr)
        self.assertIn("//a:arm_test\"+\"//x:x86_test is no label: it holds '\"', '+'", graph.stderr)
        self.assertIn("//a:x) is no label: it holds ')'", graph.stderr)
        self.assertEqual(graph.stderr.count("::error::"), 1, graph.stderr)
        self.assertEqual(graph.queries(), [])

    def test_a_query_that_fails_keeps_the_reasons_found_before_it(self):
        # A query fails on a BUILD file error that names no label: the one refusal holds Bazel's
        # error beside every reason found before it. The label query's failure keeps read_labels'
        # reasons; the population's keeps known_labels' too; the steps' and that of the labels that
        # are no test keep the population's class reasons too; the rig's keeps a held inner's and a
        # no-test's reasons too.
        fixture = {**GRAPH, "//a:fixture.json": {"kind": "source file"}}
        settled = ("//a:all is a target pattern", "//a:gone_test is no target: Bazel's query found no such target")
        tested = (*settled, "//x:x86_test is left out of the route (the x86_64 class, not test-arm64's)")
        every = "//a:all //a:gone_test //x:x86_test //a:arm2_test_inner //a:fixture.json //a:lib //a:arm_test"
        for stage, match, words, before, query in (
                ("labels", "", "//a:all //a:arm_test", settled[:1], 'set("//a:arm_test")'),
                ("population", "tests(", "//a:all //a:gone_test //a:arm_test", settled, 'let t = tests(set("//a:arm_test"))'),
                ("steps", 'ci-step\\b", tests(', every, tested, 'attr(tags, "\\bci-step\\b", tests(set('),
                ("no test", '"//a:arm2_test_inner" "//a:fixture.json"', every, tested,
                 'set("//a:arm2_test_inner" "//a:fixture.json" "//a:lib")'),
                ("rig", " intersect ", every,
                 (*tested, "//a:arm2_test_inner is tagged ci-inner, so only the test that holds it runs it",
                  "//a:fixture.json is no test, nor any rule"),
                 'set("//a:lib") intersect labels(binaries'),
        ):
            with self.subTest(failing=stage):
                graph = Graph(fixture)
                stderr = graph.tmp / "query.stderr"
                stderr.write_text("ERROR: /work/a/BUILD.bazel:3:1: name 'oops' is not defined\n"
                                  "ERROR: Evaluation of query \"set(\\\"//a:arm_test\\\")\" failed due to BUILD file errors\n")
                with mock.patch.dict(os.environ, FAKE_STDERR=str(stderr), FAKE_EXIT="7", FAKE_STDERR_MATCH=match):
                    result = self.named(graph, "test-arm64", words)
                self.assertEqual(result.returncode, 1, graph.stderr)
                line = next(line for line in graph.stderr.splitlines() if line.startswith("::error::"))
                self.assertIn("--labels names what a dispatch of test-arm64 cannot run: //a:all is a target pattern", line)
                for why in before:
                    self.assertIn(why, line)
                self.assertIn(f"bazel query exited 7 on {query}", line)
                self.assertIn("ERROR: /work/a/BUILD.bazel:3:1: name 'oops' is not defined", line)
                self.assertEqual(graph.stderr.count("::error::"), 1, graph.stderr)

    def test_bazels_own_report_of_a_missing_target_and_package_names_each(self):
        graph = Graph()
        stderr = graph.tmp / "label-query.stderr"
        stderr.write_text(REAL_MISSING_LABELS_STDERR)
        with mock.patch.dict(os.environ, FAKE_STDERR=str(stderr), FAKE_EXIT="3"):
            result = self.named(graph, "test-arm64", "//.github/scripts:no_such_target_8855 //no/such/pkg8855:x //a:all")
        self.assertEqual(result.returncode, 1, graph.stderr)
        for why in ("//.github/scripts:no_such_target_8855 is no target: Bazel's query found no such target",
                    "//no/such/pkg8855:x is no target: Bazel's query found no such package 'no/such/pkg8855'",
                    "//a:all is a target pattern"):
            self.assertIn(why, graph.stderr)
        # The label query is the only query: neither label reaches the population.
        self.assertEqual(len(graph.log.read_text().splitlines()), 1, graph.log.read_text())

    def test_labels_on_another_route_are_refused_by_name(self):
        for route, kwargs in (("pull_request", {"impacted": EVERYTHING}),
                              ("group", {"event": "merge_group", "ref": "refs/heads/gh-readonly-queue/main/pr-1-abc"}),
                              ("full", {"event": "schedule", "ref": "refs/heads/main"}),
                              ("release", {"event": "workflow_dispatch", "ref": "refs/tags/v1"})):
            with self.subTest(route=route, event=kwargs.get("event")):
                graph = Graph()
                result = graph.select(route, labels="//a:arm_test //x:x86_test", **kwargs)
                self.assertEqual(result.returncode, 1, graph.stderr)
                self.assertIn("::error::--labels names //a:arm_test //x:x86_test", graph.stderr)
                self.assertIn(f"this run's route is {route}", graph.stderr)
                self.assertFalse((graph.out / "selection.json").exists())

    def test_a_newline_in_labels_starts_no_workflow_command_line(self):
        # labels is a dispatch input, and the runner reads each stderr line that starts with :: as a
        # workflow command: a refusal that names a word of it is still its one ::error:: line.
        for route, kwargs in (("named", {"job": "test-arm64", "event": "workflow_dispatch", "ref": "refs/heads/feature"}),
                              ("full", {"event": "schedule", "ref": "refs/heads/main"})):
            with self.subTest(route=route):
                graph = Graph()
                result = graph.select(route, labels="//a:arm_test\n::warning::x\r::warning::y", **kwargs)
                self.assertEqual(result.returncode, 1, graph.stderr)
                commands = [line for line in graph.stderr.splitlines() if line.startswith("::")]
                self.assertEqual(len(commands), 1, graph.stderr)
                self.assertTrue(commands[0].startswith("::error::--labels names"), graph.stderr)
                self.assertIn("::warning::x", commands[0])

    def test_an_empty_or_blank_labels_writes_the_same_files_as_none_on_every_route(self):
        # ci.yaml passes the input on every route, empty where no dispatch names labels.
        for route, kwargs in (("pull_request", {"impacted": EVERYTHING}),
                              ("group", {"event": "merge_group", "ref": "refs/heads/gh-readonly-queue/main/pr-1-abc"}),
                              ("full", {"event": "schedule", "ref": "refs/heads/main"}),
                              ("full", {"event": "workflow_dispatch", "ref": "refs/heads/main"}),
                              ("release", {"event": "workflow_dispatch", "ref": "refs/tags/v1"}),
                              *[("named", {"job": job, "event": "workflow_dispatch", "ref": "refs/heads/feature"})
                                for job in JOBS]):
            with self.subTest(route=route, event=kwargs.get("event"), job=kwargs.get("job")):
                graph = Graph(table=Partition().table())
                self.assertEqual(graph.select(route, **kwargs).returncode, 0, graph.stderr)
                today = graph.written()
                self.assertIn("selection.json", today)
                for labels in ("", " \t\n "):
                    graph.clear()
                    self.assertEqual(graph.select(route, labels=labels, **kwargs).returncode, 0, graph.stderr)
                    self.assertEqual(graph.written(), today, repr(labels))

    def test_a_labelled_dispatch_runs_the_docker_canary_only_where_labels_name_it(self):
        # Without labels a named test-arm64 dispatch requests its whole class, the canary among it,
        # so a leg starts the test Docker for the canary; with labels it requests exactly those.
        fixture = {"//p:plain_test": {"kind": "sh_test"}, "//x:x86_test": {"kind": "go_test", "tags": ["x86_64"]},
                   CANARY: {"kind": "go_test", "tags": CANARY_TAGS}}
        for labels, want in ((None, ["1"]), ("//p:plain_test", []), (f"//p:plain_test {CANARY}", ["1"])):
            with self.subTest(labels=labels):
                graph = Graph(graph=fixture)
                self.assertEqual(self.named(graph, "test-arm64", labels).returncode, 0, graph.stderr)
                self.assertEqual(Legs().docker_legs(graph, "test-arm64"), want)
                self.assertEqual(graph.labels("test-arm64"), ["//p:plain_test"])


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

    def module(self, path=TARGETS):
        spec = importlib.util.spec_from_file_location(path.stem, path)
        module = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(module)
        return module

    def stand_in(self, graph, **env):
        """os.environ while the context lasts, with graph's stand-in bazel and env added."""
        return mock.patch.dict(os.environ, {key: graph.env()[key] for key in ("BAZEL", "FAKE_GRAPH", "FAKE_LOG")}, **env)

    def refusal(self, graph, call, **env):
        """The refusal text of call(targets), run against graph's stand-in bazel with env added."""
        targets = self.module()
        with self.stand_in(graph, **env), self.assertRaises(targets.Refusal) as refused:
            call(targets)
        return str(refused.exception)

    def test_the_stand_in_answers_a_set_only_as_quoted_set_writes_it(self):
        # The control on the stand-in: a set(...) targets.py's quoted_set does not write fails it,
        # so a test it answers saw targets.py send the query a real Bazel reads.
        graph = Graph()
        query = graph.tmp / "set.query"
        written = self.module(QUERY).quoted_set(["//x:x86_test", "//a:arm_test"])
        for text, answered in ((written, True), ("set(//a:arm_test //x:x86_test)", False),
                               ('set("//x:x86_test" "//a:arm_test")', False), ('set("//a:arm_test","//x:x86_test")', False)):
            for output in ("--output=label", "--output=xml"):
                with self.subTest(query=text, output=output):
                    query.write_text(text + "\n")
                    result = subprocess.run([str(graph.bazel), "query", "--keep_going", output, f"--query_file={query}"],
                                            env=graph.env(), capture_output=True, text=True)
                    self.assertEqual(result.returncode == 0, answered, result.stderr)
                    if answered:
                        self.assertIn("//a:arm_test", result.stdout)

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
        with self.stand_in(graph):
            self.assertIn("a/lib", self.module().execution_inputs(execution))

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
        lines = self.module(QUERY).error_lines(stderr)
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
        lines = self.module(QUERY).error_lines(stderr)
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
        # 100 uncached ordinary tests at 60 s on four CPUs are 1,500 s of work: three legs.
        labels = [f"//extra:test_{n:03d}" for n in range(100)]
        graph = Graph(graph={label: {"kind": "sh_test"} for label in labels})
        self.assertEqual(graph.select("full", event="schedule", ref="refs/heads/main", fresh="true").returncode, 0, graph.stderr)
        legs = graph.selection()["legs"]["test-arm64"]
        self.assertEqual([legs[str(n)]["labels"] for n in range(1, 4)], [labels[0::3], labels[1::3], labels[2::3]])
        self.assertEqual(graph.leg_numbers(), {"test-arm64": [1, 2, 3], "test-x86_64": [1], "test-browser": [1]})
        for job, numbers in graph.leg_numbers().items():
            self.assertEqual(set(graph.selection()["legs"][job]), {str(n) for n in numbers})
            for n in numbers:
                part = (graph.out / f"parts/{job}-{n}.txt").read_text().splitlines()
                self.assertEqual(part, graph.selection()["legs"][job][str(n)]["labels"])
        self.assertIn("packed by expected work", graph.stderr)
        self.assertIn("//extra:test_000", graph.stderr)
        self.assertIn("no table", graph.stderr)
        for leg in legs.values():
            self.assertEqual(leg["predicted_test_seconds"], 60 * len(leg["labels"]))

    def table(self, **overrides):
        rows = {label: {"uncached_seconds": 10} for label in EVERYTHING}
        rows.update(overrides)
        return {"targets": rows, "limits": {"test-arm64": {"ordinary_minutes": 40, "pair_minutes": 70, "setup_minutes": 10}}}

    def test_packed_partition_is_longest_processing_time_first(self):
        table = self.table(**{"//a:api_test": {"uncached_seconds": 2000}, "//a:arm2_test": {"uncached_seconds": 1200},
                              "//a:arm_test": {"uncached_seconds": 1000}, "//b:wrapped_test": {"uncached_seconds": 400},
                              "//.github/scripts:disk_watch_test": {"uncached_seconds": 360}, "//a:external_test": {"uncached_seconds": 240}})
        table["limits"] = {}
        fixture = {**GRAPH, "//a:external_test": {"kind": "go_test", "tags": []}}
        graph = Graph(graph=fixture, table=table)
        self.assertEqual(graph.select("full", event="schedule", ref="refs/heads/main", fresh="true").returncode, 0, graph.stderr)
        legs = graph.selection()["legs"]["test-arm64"]
        # 1,300 s of work over LEG_SECONDS: three legs, the longest test first onto the least-loaded.
        self.assertEqual(sorted(legs, key=int), ["1", "2", "3"])
        self.assertEqual([legs[str(n)]["labels"] for n in range(1, 4)],
                         [["//a:api_test"], ["//.github/scripts:disk_watch_test", "//a:arm2_test"],
                          ["//a:arm_test", "//a:external_test", "//b:wrapped_test"]])
        self.assertEqual([legs[str(n)]["predicted_test_seconds"] for n in range(1, 4)], [2000, 1560, 1640])
        self.assertIn("packed by", graph.stderr)

    def test_packing_places_excess_work_on_the_least_loaded_leg(self):
        labels = [f"//extra:test_{n:02d}" for n in range(13)]
        fixture = {label: {"kind": "sh_test"} for label in labels}
        rows = {label: {"uncached_seconds": 3600 if n == 0 else 400} for n, label in enumerate(labels)}
        graph = Graph(graph=fixture, table={"targets": rows})
        self.assertEqual(graph.select("group", event="merge_group", fresh="true").returncode, 0, graph.stderr)
        legs = graph.selection()["legs"]["test-arm64"]
        # 2,100 s over shares of 900 s, the longest test's: three legs, the long test alone in one.
        self.assertEqual(sorted(legs, key=int), ["1", "2", "3"])
        self.assertEqual(legs["1"]["labels"], ["//extra:test_00"])
        self.assertEqual(legs["2"]["labels"], labels[1::2])
        self.assertEqual(legs["3"]["labels"], labels[2::2])
        self.assertEqual(legs["2"]["predicted_test_seconds"], 2400)

    def test_a_new_test_with_no_row_is_packed_at_its_jobs_p90(self):
        # //a:arm2_test is a test a change adds: the table holds no row for it. It runs, packed at
        # the nearest-rank 90th percentile of the measured times of its job's tests that have rows.
        table = self.table(**{"//a:api_test": {"uncached_seconds": 2000}, "//a:arm_test": {"uncached_seconds": 1000},
                              "//b:wrapped_test": {"uncached_seconds": 400}, "//.github/scripts:disk_watch_test": {"uncached_seconds": 360},
                              "//a:external_test": {"uncached_seconds": 240}})
        table["limits"] = {}
        del table["targets"]["//a:arm2_test"]
        fixture = {**GRAPH, "//a:external_test": {"kind": "go_test", "tags": []}}
        graph = Graph(graph=fixture, table=table)
        self.assertEqual(graph.select("full", event="schedule", ref="refs/heads/main", fresh="true").returncode, 0, graph.stderr)
        legs = graph.selection()["legs"]["test-arm64"]
        # p90 is 2,000 s uncached; both 500 s expected costs get separate legs.
        self.assertEqual([legs[str(n)]["labels"] for n in range(1, 4)],
                         [["//a:api_test"], ["//a:arm2_test"],
                          ["//.github/scripts:disk_watch_test", "//a:arm_test", "//a:external_test", "//b:wrapped_test"]])
        self.assertIn("::notice::test-arm64: 1 test has no row in .github/ci/test-times.json and is estimated uncached at "
                      "2000 s, the 90th percentile of the job's rows this run: //a:arm2_test", graph.stderr)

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
        for label in X86 + IMAGE:
            table["targets"].pop(label, None)
        self.assertFalse([label for label in X86 + IMAGE if label in table["targets"]])
        graph = Graph(table=table)
        self.assertEqual(graph.select("full", event="schedule", ref="refs/heads/main").returncode, 0, graph.stderr)
        placed = sorted(label for leg in graph.selection()["legs"]["test-x86_64"].values() for label in leg["labels"])
        self.assertEqual(placed, sorted(X86 + IMAGE))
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

class WorkThatRuns(unittest.TestCase):
    """A leg is packed by the work expected to run in it, not by every selected test's uncached
    seconds: a test the change does not reach is a remote-cache hit; one tagged external always
    runs; one tagged exclusive-if-local runs alone, after the leg's other tests, so two in one leg run one
    after the other. The time limits still cover every test of the leg running uncached."""

    def test_cheap_external_tests_do_not_add_legs(self):
        # A merge group runs every external test (a pull request leaves them out), so it shows
        # their cost: thirteen one-second ones add no leg.
        external = [f"//c:e{n:02d}_test" for n in range(13)]
        plain = [f"//c:p{n:02d}_test" for n in range(21)]
        fixture = {label: {"kind": "sh_test", "tags": ["external"]} for label in external}
        fixture.update({label: {"kind": "sh_test"} for label in plain})
        graph = Graph(graph=fixture, table={"targets": {label: {"uncached_seconds": 1} for label in fixture}})
        self.assertEqual(graph.select("group", event="merge_group").returncode, 0, graph.stderr)
        self.assertEqual(graph.leg_numbers()["test-arm64"], [1])
        self.assertCountEqual(graph.labels("test-arm64"), external + plain)

    def test_runtime_rc_writer_change_prices_all_tests_at_uncached_cost(self):
        labels = ["//u:reached_test", "//u:unreached_test"]
        fixture = {label: {"kind": "sh_test"} for label in labels}
        rows = {labels[0]: {"uncached_seconds": 100}, labels[1]: {"uncached_seconds": 900}}
        for text, expected in (
            ('lines+=("test:ci --test_env=GOCACHE=/new/path")\n', 250),
            ('# test:ci --test_env=GOCACHE=/new/path\n', 25.7),
            ('echo unrelated\n', 25.7),
        ):
            with self.subTest(change=text):
                graph = Graph(graph=fixture, table={"targets": rows})
                graph.change(".github/scripts/ci-leg.sh", text)
                self.assertEqual(graph.select("pull_request", impacted=[labels[0]]).returncode, 0, graph.stderr)
                legs = graph.selection()["legs"]["test-arm64"]
                self.assertCountEqual([label for entry in legs.values() for label in entry["labels"]], labels)
                self.assertAlmostEqual(sum(entry["expected_test_seconds"] for entry in legs.values()), expected)
        # Removing an existing writer is a key change too, not only adding one.
        writer = 'lines+=("test:ci --test_env=GOCACHE=/old/path")\n'
        graph = Graph(graph=fixture, table={"targets": rows})
        graph.change(".github/scripts/ci-leg.sh", writer)
        graph.base = git("rev-parse", "HEAD", cwd=graph.root)
        path = graph.root / ".github/scripts/ci-leg.sh"
        path.write_text(path.read_text().replace(writer, ""))
        git("commit", "-q", "-am", "remove runtime rc writer", cwd=graph.root)
        self.assertEqual(graph.select("pull_request", impacted=[labels[0]]).returncode, 0, graph.stderr)
        self.assertEqual(sum(entry["expected_test_seconds"] for entry in graph.selection()["legs"]["test-arm64"].values()), 250)

    def test_runtime_identity_producer_change_prices_all_tests_uncached(self):
        labels = ["//u:reached_test", "//u:unreached_test"]
        fixture = {label: {"kind": "sh_test"} for label in labels}
        rows = {labels[0]: {"uncached_seconds": 100}, labels[1]: {"uncached_seconds": 900}}
        for source, edit in (
            ("tools/bazelci/runtimeinputs/identity.go", "var changed = true\n"),
            (".github/scripts/dispatch-browser-runtime-inputs.sh",
             "lines=${lines/LEGION_SERVICE_SETTINGS=/LEGION_SERVICE_SETTINGS=v2-}\n"),
        ):
            with self.subTest(source=source):
                graph = Graph(graph=fixture, table={"targets": rows})
                path = graph.root / source
                path.parent.mkdir(parents=True, exist_ok=True)
                # A new file: change() commits with -a, which takes a tracked file alone.
                path.touch()
                git("add", source, cwd=graph.root)
                execution = json.loads(graph.execution.read_text())
                execution["Files"].append(source)
                graph.execution.write_text(json.dumps(execution))
                graph.change(source, edit)
                self.assertEqual(graph.select("pull_request", impacted=[labels[0]]).returncode, 0, graph.stderr)
                self.assertEqual(
                    sum(entry["expected_test_seconds"] for entry in graph.selection()["legs"]["test-arm64"].values()), 250)

    def test_reached_exclusive_tests_are_not_stacked_on_one_leg(self):
        # 250 s each and five 10 s tests are 550 s of work, one leg by work alone, but that leg
        # would run 500 s of exclusive tests one after the other, twice its longest test.
        exclusive = ["//e:first_test", "//e:second_test"]
        short = [f"//e:short_{n}_test" for n in range(5)]
        fixture = {label: {"kind": "sh_test", "tags": ["exclusive-if-local"]} for label in exclusive}
        fixture.update({label: {"kind": "sh_test"} for label in short})
        rows = {label: {"uncached_seconds": 250} for label in exclusive}
        rows.update({label: {"uncached_seconds": 10} for label in short})
        graph = Graph(graph=fixture, table={"targets": rows})
        self.assertEqual(graph.select("pull_request", impacted=exclusive + short).returncode, 0, graph.stderr)
        self.assertEqual(graph.leg_numbers()["test-arm64"], [1, 2])
        legs = graph.selection()["legs"]["test-arm64"]
        self.assertEqual([[label for label in legs[n]["labels"] if label in exclusive] for n in ("1", "2")],
                         [["//e:first_test"], ["//e:second_test"]])
        self.assertCountEqual([label for leg in legs.values() for label in leg["labels"]], exclusive + short)

    def fresh_legs(self, fixture, rows, rc="build:ci --local_resources=memory=9600\n"):
        """test-arm64's legs where a fresh full run, which runs every test, selects fixture under a
        .bazelrc whose lines are rc (the leg's memory budget)."""
        graph = Graph(graph=fixture, table={"targets": rows})
        graph.change(".bazelrc", rc)
        self.assertEqual(graph.select("full", event="schedule", ref="refs/heads/main", fresh="true").returncode, 0,
                         graph.stderr)
        legs = graph.selection()["legs"]["test-arm64"]
        self.assertCountEqual([label for leg in legs.values() for label in leg["labels"]], fixture)
        return legs

    def test_a_run_costs_the_share_of_the_machine_its_test_reserves(self):
        # A leg's runner has four CPUs and, here, a 9,600 MB budget. A run costs its estimate times
        # the share of that machine the test reserves: the larger of its CPUs (one unless a cpu: or
        # resources:cpu: tag says) out of four and its memory (its size's unless a
        # resources:memory: tag says) out of the budget, at most the whole machine, which an
        # exclusive test holds. An external test counts whole. One 400 s test fills one leg, whose
        # expected work is that cost.
        budget = "build:ci --local_resources=memory=9600\n"
        for rule, rc, cost in (
                ({"tags": ["cpu:4"]}, budget, 400),
                ({"tags": ["resources:cpu:4"]}, budget, 400),
                ({"tags": ["cpu:1"]}, budget, 100),
                ({}, budget, 100),
                ({"tags": ["resources:cpu:2"]}, budget, 200),
                ({"tags": ["cpu:3"]}, budget, 300),
                ({"tags": ["cpu:8"]}, budget, 400),
                ({"tags": ["resources:memory:4800"]}, budget, 200),
                ({"tags": ["cpu:2", "resources:memory:7200"]}, budget, 300),
                ({"tags": ["cpu:4", "resources:memory:2400"]}, budget, 400),
                ({"tags": ["resources:memory:9600"]}, budget, 400),
                ({"tags": ["resources:memory:12000"]}, budget, 400),
                ({"tags": ["exclusive-if-local"]}, budget, 400),
                ({"tags": ["external"]}, budget, 400),
                ({"tags": ["resources:gpu:1"]}, budget, 100),
                # A test whose tags reserve no memory holds its size's: Bazel's 800 MB for enormous.
                ({"size": "enormous"}, "build:ci --local_resources=memory=1600\n", 200),
                ({"size": "small"}, "build:ci --local_resources=memory=1600\n", 100),
                # With no budget in .bazelrc, Bazel's own depends on the machine: memory counts nothing.
                ({"tags": ["resources:memory:4800"]}, "build:ci --jobs=4\n", 100)):
            with self.subTest(rule=rule, rc=rc):
                legs = self.fresh_legs({"//p:one_test": {"kind": "sh_test", **rule}},
                                       {"//p:one_test": {"uncached_seconds": 400}}, rc)
                self.assertEqual(list(legs), ["1"])
                self.assertAlmostEqual(legs["1"]["expected_test_seconds"], cost, places=6)
        for tag, unit in (("cpu:two", "CPUs"), ("resources:memory:lots", "MB")):
            with self.subTest(tag=tag):
                graph = Graph(graph={"//p:one_test": {"kind": "sh_test", "tags": [tag]}},
                              table={"targets": {"//p:one_test": {"uncached_seconds": 400}}})
                graph.change(".bazelrc", budget)
                self.assertEqual(graph.select("full", event="schedule", ref="refs/heads/main").returncode, 1)
                self.assertIn(f"//p:one_test carries {tag}, whose value is no number of {unit}", graph.stderr)

    def test_a_legs_packed_work_never_exceeds_its_machine(self):
        # Each leg's expected work, in seconds of the whole machine, is at least the CPU-seconds
        # its tests reserve over four CPUs, the MB-seconds over the 9,600 MB budget, and its
        # exclusive tests one after another; over all legs it is the sum of the tests' costs. A
        # mix of cpu:4, cpu:2, cpu:1, untagged, memory-reserving and exclusive tests.
        mix = {**{f"//x:whole_{n}_test": (["cpu:4"], 300, 300) for n in range(3)},
               **{f"//x:half_{n}_test": (["cpu:2"], 240, 120) for n in range(4)},
               **{f"//x:one_{n}_test": (["cpu:1"], 120, 30) for n in range(8)},
               **{f"//x:plain_{n}_test": ([], 90, 22.5) for n in range(8)},
               **{f"//x:memory_{n}_test": (["resources:memory:4800"], 200, 100) for n in range(3)},
               "//x:heavy_test": (["cpu:2", "resources:memory:7200"], 260, 195),
               "//x:alone_test": (["exclusive-if-local"], 150, 150)}
        legs = self.fresh_legs({label: {"kind": "sh_test", "tags": tags} for label, (tags, _, _) in mix.items()},
                               {label: {"uncached_seconds": seconds} for label, (_, seconds, _) in mix.items()})
        self.assertGreater(len(legs), 1)

        def amount(tags, prefixes, default):
            values = [float(tag.rsplit(":", 1)[1]) for tag in tags if tag.startswith(prefixes)]
            return values[0] if values else default

        for number, leg in legs.items():
            held = [mix[label] for label in leg["labels"]]
            cpu_seconds = sum(seconds * amount(tags, ("cpu:", "resources:cpu:"), 1) for tags, seconds, _ in held)
            memory_seconds = sum(seconds * amount(tags, ("resources:memory:",), 100) for tags, seconds, _ in held)
            alone = sum(seconds for tags, seconds, _ in held if "exclusive-if-local" in tags)
            with self.subTest(leg=number):
                self.assertGreaterEqual(leg["expected_test_seconds"] + 1e-6, cpu_seconds / 4)
                self.assertGreaterEqual(leg["expected_test_seconds"] + 1e-6, memory_seconds / 9600)
                self.assertGreaterEqual(leg["expected_test_seconds"] + 1e-6, alone)
                self.assertAlmostEqual(leg["expected_test_seconds"], sum(cost for _, _, cost in held), places=6)

    def test_reached_tests_that_hold_the_whole_machine_spread(self):
        # A test that holds the whole machine (cpu:4, or all of the memory budget) runs with nothing
        # beside it, as an exclusive test does, so two 250 s ones go to legs of their own and the
        # five 10 s tests beside them. A test that reserves part of the machine costs that part: two
        # cpu:2 tests run at once in four CPUs, 125 s each, and share one leg with the short tests,
        # as two untagged ones (62.5 s each) do; a resources:gpu tag reserves no CPU or memory. Two
        # resources:memory:5500 tests (143.2 s each) cannot run at once in 9,600 MB, so the memory
        # rule gives them a leg each.
        heavy = ["//h:first_test", "//h:second_test"]
        short = [f"//h:short_{n}_test" for n in range(5)]
        rows = {label: {"uncached_seconds": 250} for label in heavy}
        rows.update({label: {"uncached_seconds": 10} for label in short})
        for tags, count, heavy_cost in (([], 1, 62.5), (["cpu:2"], 1, 125), (["resources:cpu:2"], 1, 125),
                                        (["resources:gpu:1"], 1, 62.5), (["cpu:4"], 2, 250),
                                        (["resources:cpu:4"], 2, 250), (["resources:memory:9600"], 2, 250),
                                        (["resources:memory:5500"], 2, 250 * 5500 / 9600)):
            with self.subTest(tags=tags):
                fixture = {label: {"kind": "sh_test", "tags": tags} for label in heavy}
                fixture.update({label: {"kind": "sh_test"} for label in short})
                legs = self.fresh_legs(fixture, rows)
                self.assertEqual(len(legs), count)
                self.assertAlmostEqual(sum(leg["expected_test_seconds"] for leg in legs.values()),
                                       2 * heavy_cost + 5 * 10 / 4, places=6)
                if count == 2:
                    self.assertEqual([[label for label in legs[n]["labels"] if label in heavy] for n in ("1", "2")],
                                     [["//h:first_test"], ["//h:second_test"]])

    def test_a_merge_group_prices_a_run_at_its_machine_share(self):
        # A merge group cannot see what its change reaches, so each test costs its measured chance
        # of running times its run cost plus a cache check otherwise. A run costs its estimate times
        # the share of the machine the test holds. Two 1,100 s cpu:4 tests then cost about
        # 0.19 x 1,100 s each, more than a third of a leg's share, so each takes a leg of its own;
        # cpu:2 ones cost half that and share one leg with five 10 s tests, as untagged ones do.
        heavy = ["//h:first_test", "//h:second_test"]
        short = [f"//h:short_{n}_test" for n in range(5)]
        rows = {label: {"uncached_seconds": 1100} for label in heavy}
        rows.update({label: {"uncached_seconds": 10} for label in short})
        chance, cache = 0.19, 0.7
        short_cost = 5 * (chance * 10 / 4 + (1 - chance) * cache)
        for tags, legs_wanted, heavy_run in (([], [1], 1100 / 4), (["cpu:2"], [1], 1100 / 2),
                                             (["cpu:4"], [1, 2], 1100)):
            with self.subTest(tags=tags):
                fixture = {label: {"kind": "sh_test", "tags": tags} for label in heavy}
                fixture.update({label: {"kind": "sh_test"} for label in short})
                graph = Graph(graph=fixture, table={"targets": rows})
                self.assertEqual(graph.select("group", event="merge_group").returncode, 0, graph.stderr)
                self.assertEqual(graph.leg_numbers()["test-arm64"], legs_wanted)
                legs = graph.selection()["legs"]["test-arm64"]
                self.assertCountEqual([label for leg in legs.values() for label in leg["labels"]], heavy + short)
                self.assertAlmostEqual(sum(leg["expected_test_seconds"] for leg in legs.values()),
                                       2 * (chance * heavy_run + (1 - chance) * cache) + short_cost, places=5)
                if legs_wanted == [1, 2]:
                    self.assertEqual([[label for label in legs[n]["labels"] if label in heavy] for n in ("1", "2")],
                                     [["//h:first_test"], ["//h:second_test"]])

    def test_tests_whose_memory_clashes_go_to_different_legs(self):
        # Bazel admits a test while the memory reserved beside it fits the leg's budget, .bazelrc's
        # build:ci --local_resources=memory, so two tests whose resources:memory tags exceed it
        # together run one after the other on one leg. Two such 500 s tests in a merge group cost
        # one leg by work, so the packing takes a second leg for them; a pair that fits, or a tree
        # whose .bazelrc names no budget, keeps one leg. A budget that is no number is refused.
        heavy = ["//m:first_test", "//m:second_test"]
        short = [f"//m:short_{n}_test" for n in range(3)]
        rows = {label: {"uncached_seconds": 500} for label in heavy}
        rows.update({label: {"uncached_seconds": 10} for label in short})
        for memory, rc, legs_wanted in (((7100, 5800), "build:ci --local_resources=memory=9600\n", [1, 2]),
                                        ((4000, 5000), "build:ci --local_resources=memory=9600\n", [1]),
                                        ((7100, 5800), "build:ci --jobs=4\n", [1])):
            with self.subTest(memory=memory, rc=rc):
                fixture = {label: {"kind": "sh_test", "tags": [f"resources:memory:{mb}"]}
                           for label, mb in zip(heavy, memory)}
                fixture.update({label: {"kind": "sh_test"} for label in short})
                graph = Graph(graph=fixture, table={"targets": rows})
                graph.change(".bazelrc", rc)
                self.assertEqual(graph.select("group", event="merge_group").returncode, 0, graph.stderr)
                self.assertEqual(graph.leg_numbers()["test-arm64"], legs_wanted)
                legs = graph.selection()["legs"]["test-arm64"]
                self.assertCountEqual([label for leg in legs.values() for label in leg["labels"]], heavy + short)
                if legs_wanted == [1, 2]:
                    self.assertEqual(sorted(sorted(label for label in legs[n]["labels"] if label in heavy)
                                            for n in ("1", "2")), [["//m:first_test"], ["//m:second_test"]])
        graph = Graph(graph={heavy[0]: {"kind": "sh_test", "tags": ["resources:memory:7100"]}},
                      table={"targets": rows})
        graph.change(".bazelrc", "build:ci --local_resources=memory=HOST_RAM*.5\n")
        self.assertEqual(graph.select("group", event="merge_group").returncode, 1)
        self.assertIn("no whole number of MB", graph.stderr)

    def test_the_leg_memory_budget_is_read_as_bazel_reads_it(self):
        # The repository's .bazelrc gives a number, so the clash rule is on in CI.
        targets = QueryFailures().module()
        root = HERE.parents[2]
        budget = targets.leg_memory_budget(root / ".bazelrc", root)
        self.assertIsInstance(budget, int)
        self.assertGreater(budget, 0)
        # Each form Bazel accepts, its precedence for `bazel test --config=ci`, and imports.
        cases = (
            ("build:ci --local_resources memory=9600\n", {}, 9600),
            ("build:ci --jobs=4 --local_resources=memory=9600 --keep_going\n", {}, 9600),
            ("build:ci --local_resources=cpu=4 --local_resources memory=9600\n", {}, 9600),
            ("common:ci --local_resources=memory=9600\n", {}, 9600),
            ("build:ci --local_resources=memory=8000\ntest:ci --local_resources=memory=9600\n", {}, 9600),
            ("test:ci --local_resources=memory=9600\nbuild:ci --local_resources=memory=8000\n", {}, 9600),
            ("build:ci --local_resources=memory=9600\nbuild --local_resources=memory=4000\n", {}, 9600),
            ("build:ci --local_resources=memory=8000\nbuild:ci --local_resources=memory=9600\n", {}, 9600),
            ("build:ci --local_ram_resources=9600\n", {}, 9600),
            ("build:other --local_resources=memory=4000\nbuild:ci --local_resources=memory=9600\n", {}, 9600),
            ("import %workspace%/ci.bazelrc\n", {"ci.bazelrc": "build:ci --local_resources=memory=9600\n"}, 9600),
            ("try-import %workspace%/missing.bazelrc\nbuild:ci --local_resources=memory=9600\n", {}, 9600),
            ("build:ci --local_resources=memory=9600\nimport %workspace%/ci.bazelrc\n",
             {"ci.bazelrc": "build:ci --local_resources=memory=8000\n"}, 8000),
            ("build:ci --local_resources=cpu=4  # the memory is Bazel's default\n", {}, None),
            ("build:ci --keep_going\n", {}, None),
        )
        for rc, imported, wanted in cases:
            with self.subTest(rc=rc, imported=imported), tempfile.TemporaryDirectory() as tmp:
                workspace = Path(tmp)
                for name, text in imported.items():
                    (workspace / name).write_text(text)
                (workspace / ".bazelrc").write_text(rc)
                self.assertEqual(targets.leg_memory_budget(workspace / ".bazelrc", workspace), wanted)
        # A line Bazel may read a budget from that this cannot read is refused, naming the line.
        for rc, imported, said in (
                ("build:ci --local_resources=memory=HOST_RAM*.5\n", {}, "HOST_RAM*.5"),
                ("build:ci --local_resources memory:9600\n", {}, "memory:9600"),
                ("test:ci --local_ram_resources HOST_RAM\n", {}, "HOST_RAM"),
                ("import %workspace%/missing.bazelrc\n", {}, "missing.bazelrc")):
            with self.subTest(refused=rc), tempfile.TemporaryDirectory() as tmp:
                workspace = Path(tmp)
                (workspace / ".bazelrc").write_text(rc)
                with self.assertRaises(targets.Refusal) as refusal:
                    targets.leg_memory_budget(workspace / ".bazelrc", workspace)
                self.assertIn(said, str(refusal.exception))

    def test_a_memory_clash_moves_a_test_to_a_leg_without_one(self):
        # Longest first onto the least-loaded leg puts the 450 s test beside the 500 s one, whose
        # reservation it cannot share 9,600 MB with: it goes to the other leg instead.
        targets = QueryFailures().module()
        costs = {"//p:long": 1000, "//p:first": 500, "//p:second": 450}
        memory = {"//p:first": 7100, "//p:second": 5800}
        parts, _ = targets.pack(costs, 2, costs, set(), None, None, memory, 9600)
        self.assertCountEqual(parts, [["//p:long", "//p:second"], ["//p:first"]])
        parts, _ = targets.pack(costs, 2, costs, set(), None, None, memory, 13000)
        self.assertCountEqual(parts, [["//p:long"], ["//p:first", "//p:second"]])

    def test_an_unreached_test_adds_only_its_cache_check(self):
        # A change to a file ci.yaml executes selects every test, but bazel-diff still names what
        # the change reaches: the unreached 900 s test is a remote-cache hit, so both tests share
        # one leg. That leg's limit still covers both running uncached.
        fixture = {"//u:reached_test": {"kind": "sh_test"}, "//u:unreached_test": {"kind": "sh_test"}}
        rows = {"//u:reached_test": {"uncached_seconds": 100}, "//u:unreached_test": {"uncached_seconds": 900}}
        graph = Graph(graph=fixture, table={"targets": rows})
        graph.change(".github/workflows/ci.yaml")
        self.assertEqual(graph.select("pull_request", impacted=["//u:reached_test"]).returncode, 0, graph.stderr)
        self.assertIn("every test is selected", graph.stderr)
        self.assertEqual(graph.leg_numbers()["test-arm64"], [1])
        leg = graph.selection()["legs"]["test-arm64"]["1"]
        self.assertEqual(leg["labels"], ["//u:reached_test", "//u:unreached_test"])
        self.assertAlmostEqual(leg.get("expected_test_seconds", -1), 25.7, places=5)
        self.assertEqual(leg["predicted_test_seconds"], 1000)
        self.assertEqual(graph.timeouts()["test-arm64-1"], 15 + math.ceil(2 * 1000 / 60) + 15)

    def test_an_external_test_adds_its_full_time(self):
        # A merge group cannot see what its change reaches: an untagged test runs at the measured
        # chance, while a test tagged external, which Bazel never caches, always runs. Two
        # external tests of 400 s fill two legs with the two untagged ones beside them; at full
        # time the four would take three.
        external = ["//c:e1_test", "//c:e2_test"]
        untagged = ["//c:u1_test", "//c:u2_test"]
        fixture = {label: {"kind": "sh_test", "tags": ["external"]} for label in external}
        fixture.update({label: {"kind": "sh_test"} for label in untagged})
        graph = Graph(graph=fixture, table={"targets": {label: {"uncached_seconds": 400} for label in external + untagged}})
        self.assertEqual(graph.select("group", event="merge_group").returncode, 0, graph.stderr)
        untagged_seconds = 0.19 * 100 + 0.81 * 0.7
        self.assertEqual(graph.leg_numbers()["test-arm64"], [1, 2])
        legs = graph.selection()["legs"]["test-arm64"]
        self.assertEqual([legs[n]["labels"] for n in ("1", "2")], [["//c:e1_test", "//c:u1_test"], ["//c:e2_test", "//c:u2_test"]])
        for n in ("1", "2"):
            self.assertAlmostEqual(legs[n].get("expected_test_seconds", -1), 400 + untagged_seconds)

    def test_the_live_test_times_replace_rows_a_later_run_measured(self):
        # --times is the live table (live-times.sh fetch). Its row replaces the checked-in one where
        # a later run measured it, or where the checked-in table has none; an older row does not.
        # On a fresh run each 400 s, 100 s or 200 s run costs a quarter of it.
        labels = ["//l:newer_test", "//l:older_test", "//l:live_only_test"]
        rows = {labels[0]: {"uncached_seconds": 100, "uncached_runs": ["10"]},
                labels[1]: {"uncached_seconds": 100, "uncached_runs": ["30"]}}
        live = {"targets": {labels[0]: {"uncached_seconds": 400, "uncached_runs": ["20"]},
                            labels[1]: {"uncached_seconds": 400, "uncached_runs": ["20"]},
                            labels[2]: {"uncached_seconds": 200, "uncached_runs": ["20"]}}}
        for times, expected, said in ((live, 100 + 25 + 50, "with 2 later row(s) of the live test times"),
                                      (None, 25 + 25 + 25, None)):
            with self.subTest(live=times is not None):
                graph = Graph(graph={label: {"kind": "sh_test"} for label in labels}, table={"targets": rows})
                self.assertEqual(graph.select("full", event="schedule", ref="refs/heads/main", fresh="true",
                                              times=times).returncode, 0, graph.stderr)
                legs = graph.selection()["legs"]["test-arm64"]
                self.assertAlmostEqual(sum(leg["expected_test_seconds"] for leg in legs.values()), expected)
                self.assertEqual(said is not None and said in graph.stderr, said is not None, graph.stderr)

    def test_a_live_table_that_cannot_be_read_leaves_the_checked_in_one(self):
        # The times only place tests, so a live table that is no JSON, or has no `targets` object,
        # is named in a warning and the legs are packed by the checked-in table alone.
        labels = ["//l:one_test", "//l:two_test"]
        rows = {label: {"uncached_seconds": 100, "uncached_runs": ["10"]} for label in labels}
        for times in ("{not json", json.dumps({"rows": {}}), json.dumps({"targets": []})):
            with self.subTest(times=times):
                graph = Graph(graph={label: {"kind": "sh_test"} for label in labels}, table={"targets": rows})
                self.assertEqual(graph.select("full", event="schedule", ref="refs/heads/main", fresh="true",
                                              times=times).returncode, 0, graph.stderr)
                self.assertIn("::warning::the live test times at", graph.stderr)
                legs = graph.selection()["legs"]["test-arm64"]
                self.assertAlmostEqual(sum(leg["expected_test_seconds"] for leg in legs.values()), 50)

    def test_a_live_row_with_no_finite_time_or_no_list_of_runs_is_left_out(self):
        # A row of a readable live table is taken only with a finite time of 0 or more and a list of
        # runs: NaN, a negative time or runs given as one number keep the checked-in row (a number,
        # where a reader that iterates the runs fails, rather than a string it reads as run digits).
        labels = ["//l:one_test", "//l:two_test", "//l:three_test"]
        rows = {label: {"uncached_seconds": 100, "uncached_runs": ["10"]} for label in labels}
        times = ('{"targets": {"//l:one_test": {"uncached_seconds": NaN, "uncached_runs": ["20"]}, '
                 '"//l:two_test": {"uncached_seconds": 400, "uncached_runs": 20}, '
                 '"//l:three_test": {"uncached_seconds": -4, "uncached_runs": ["20"]}}}')
        graph = Graph(graph={label: {"kind": "sh_test"} for label in labels}, table={"targets": rows})
        self.assertEqual(graph.select("full", event="schedule", ref="refs/heads/main", fresh="true",
                                      times=times).returncode, 0, graph.stderr)
        self.assertNotIn("later row(s) of the live test times", graph.stderr)
        legs = graph.selection()["legs"]["test-arm64"]
        self.assertAlmostEqual(sum(leg["expected_test_seconds"] for leg in legs.values()), 75)

    def test_a_run_from_nothing_counts_each_uncached_test(self):
        # On a run that owes the daily pair, each leg runs its whole part again from nothing, and a
        # fresh dispatch runs every test uncached: neither leaves a test to the cache.
        untagged = [f"//c:u{n}_test" for n in range(4)]
        table = {"targets": {label: {"uncached_seconds": 400} for label in untagged}}
        for env in ({"daily_pair": "true"}, {"fresh": "true"}):
            with self.subTest(**env):
                graph = Graph(graph={label: {"kind": "sh_test"} for label in untagged}, table=table)
                self.assertEqual(graph.select("full", event="schedule", ref="refs/heads/main", **env).returncode, 0,
                                 graph.stderr)
                legs = graph.selection()["legs"]["test-arm64"]
                self.assertEqual(sum(leg.get("expected_test_seconds", -1) for leg in legs.values()), 400)

    def test_known_group_reach_overrides_the_probability_even_for_exclusive_tests(self):
        fixture = {"//u:reached_test": {"kind": "sh_test"},
                   "//u:unreached_test": {"kind": "sh_test", "tags": ["exclusive-if-local"]}}
        rows = {"//u:reached_test": {"uncached_seconds": 100}, "//u:unreached_test": {"uncached_seconds": 900}}
        graph = Graph(graph=fixture, table={"targets": rows})
        self.assertEqual(graph.select("group", event="merge_group", impacted=["//u:reached_test"]).returncode, 0,
                         graph.stderr)
        legs = graph.selection()["legs"]["test-arm64"]
        self.assertEqual(list(legs), ["1"])
        self.assertCountEqual(legs["1"]["labels"], fixture)
        self.assertAlmostEqual(legs["1"]["expected_test_seconds"], 25.7)

    def test_a_changed_bazel_option_counts_every_selected_test_as_reached(self):
        labels = ["//u:reached_test", "//u:unreached_test"]
        fixture = {label: {"kind": "sh_test"} for label in labels}
        rows = {labels[0]: {"uncached_seconds": 100}, labels[1]: {"uncached_seconds": 900}}
        graph = Graph(graph=fixture, table={"targets": rows})
        graph.change(".bazelrc", "\nbuild --jobs=3\n")
        self.assertEqual(graph.select("pull_request", impacted=[labels[0]]).returncode, 0, graph.stderr)
        legs = graph.selection()["legs"]["test-arm64"]
        self.assertCountEqual([label for entry in legs.values() for label in entry["labels"]], labels)
        self.assertEqual(sum(entry["expected_test_seconds"] for entry in legs.values()), 250)

    def test_unknown_browser_reach_uses_the_event_probability(self):
        label = "//u:browser_test"
        fixture = {label: {"kind": "sh_test", "tags": ["browser", "exclusive-if-local", "e2e-project:test"]}}
        table = {"targets": {label: {"uncached_seconds": 1000}}}
        for event, probability in (("merge_group", 1 / 3), ("workflow_dispatch", .87)):
            with self.subTest(event=event):
                graph = Graph(graph=fixture, table=table)
                self.assertEqual(graph.select("group", event=event).returncode, 0, graph.stderr)
                leg = graph.selection()["legs"]["test-browser"]["1"]
                self.assertAlmostEqual(leg["expected_test_seconds"], probability * 1000 + (1 - probability) * .7)

    def test_an_empty_impact_answer_after_widening_is_unknown_not_unaffected(self):
        labels = ["//u:first_test", "//u:second_test"]
        fixture = {label: {"kind": "sh_test"} for label in labels}
        table = {"targets": {labels[0]: {"uncached_seconds": 100}, labels[1]: {"uncached_seconds": 900}}}
        graph = Graph(graph=fixture, table=table)
        graph.change(".github/workflows/ci.yaml")
        self.assertEqual(graph.select("pull_request", impacted=[]).returncode, 0, graph.stderr)
        legs = graph.selection()["legs"]["test-arm64"]
        self.assertCountEqual([label for entry in legs.values() for label in entry["labels"]], labels)
        self.assertEqual(sum(entry["expected_test_seconds"] for entry in legs.values()), 250)

    def test_cold_cache_work_does_not_exceed_a_family_limit_when_legs_allow(self):
        reached = "//u:reached_test"
        cached = [f"//u:cached_{n:02d}_test" for n in range(10)]
        fixture = {label: {"kind": "sh_test", "tags": ["exclusive-if-local"]} for label in cached}
        fixture[reached] = {"kind": "sh_test"}
        rows = {label: {"uncached_seconds": 400} for label in cached}
        rows[reached] = {"uncached_seconds": 100}
        table = {"targets": rows, "limits": {"test-arm64": {"ordinary_minutes": 40, "setup_minutes": 10}}}
        graph = Graph(graph=fixture, table=table)
        graph.change(".github/workflows/ci.yaml")
        self.assertEqual(graph.select("pull_request", impacted=[reached]).returncode, 0, graph.stderr)
        legs = graph.selection()["legs"]["test-arm64"]
        self.assertCountEqual([label for entry in legs.values() for label in entry["labels"]], [*cached, reached])
        self.assertTrue(all(entry["predicted_test_seconds"] <= 450 for entry in legs.values()), legs)
        self.assertTrue(all(graph.timeouts()[f"test-arm64-{number}"] == 40 for number in legs))

    def test_cold_work_that_exactly_fits_uses_the_available_budget(self):
        labels = [f"//u:exact_{n:02d}_test" for n in range(12)]
        fixture = {label: {"kind": "sh_test"} for label in labels}
        table = {"targets": {label: {"uncached_seconds": 225} for label in labels},
                 "limits": {"test-arm64": {"ordinary_minutes": 40, "setup_minutes": 10}}}
        graph = Graph(graph=fixture, table=table)
        self.assertEqual(graph.select("pull_request", impacted=labels).returncode, 0, graph.stderr)
        legs = graph.selection()["legs"]["test-arm64"]
        self.assertEqual(len(legs), 6)
        self.assertTrue(all(entry["predicted_test_seconds"] == 450 for entry in legs.values()), legs)
        self.assertCountEqual([label for entry in legs.values() for label in entry["labels"]], labels)

    def test_cold_cache_work_stays_below_hosted_runner_cap(self):
        labels = [f"//u:long_{n:02d}_test" for n in range(40)]
        fixture = {label: {"kind": "sh_test"} for label in labels}
        table = {"targets": {label: {"uncached_seconds": 300} for label in labels}}
        graph = Graph(graph=fixture, table=table)
        self.assertEqual(graph.select("group", event="merge_group").returncode, 0, graph.stderr)
        legs = graph.selection()["legs"]["test-arm64"]
        self.assertCountEqual([label for entry in legs.values() for label in entry["labels"]], labels)
        self.assertGreater(len(legs), 1)
        self.assertTrue(all(entry["predicted_test_seconds"] <= 9900 for entry in legs.values()), legs)
        self.assertTrue(all(graph.timeouts()[f"test-arm64-{number}"] <= 360 for number in legs))

    def test_family_limit_above_hosted_cap_cannot_increase_cold_budget(self):
        targets = QueryFailures().module()
        self.assertEqual(targets.cold_budget_seconds(500, 15, False), 9900)
        self.assertEqual(targets.cold_budget_seconds(360, 15, False), 9900)

    def test_daily_pair_budget_rounds_down_before_converting_to_seconds(self):
        targets = QueryFailures().module()
        self.assertEqual(targets.cold_budget_seconds(None, 15, True), 4710)

    def test_an_oversized_test_does_not_raise_other_legs_cold_budget(self):
        targets = QueryFailures().module()
        cold = {"//u:oversized": 12000, **{f"//u:{n}": 4800 for n in range(4)}}
        costs = {label: 1 if label == "//u:oversized" else 20 for label in cold}
        parts, _ = targets.pack(costs, 3, {}, set(), cold, 9900)
        self.assertIn(["//u:oversized"], parts)
        self.assertTrue(all(sum(cold[label] for label in part) <= 9900 or part == ["//u:oversized"] for part in parts))

    def test_zero_cost_tests_fill_empty_legs_before_sharing(self):
        targets = QueryFailures().module()
        cold = {"//u:large1": 12000, "//u:large2": 12000, "//u:zero1": 0, "//u:zero2": 0}
        costs = {label: 1 if cold[label] else 0 for label in cold}
        parts, _ = targets.pack(costs, 4, {}, set(), cold, 9900)
        self.assertTrue(all(parts), parts)
        self.assertCountEqual([label for part in parts for label in part], cold)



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
                                                  if label not in ["//a:external_test", *IMAGE]], entry)
                self.assertEqual(sorted(entry["daily_withheld"]), sorted(labels & set(IMAGE)), entry)
        daily = [label for entries in legs.values() for entry in entries.values() for label in entry["daily"]]
        placed = [label for entries in legs.values() for entry in entries.values() for label in entry["labels"]]
        withheld = {label: why for entries in legs.values() for entry in entries.values()
                    for label, why in entry["daily_withheld"].items()}
        self.assertIn("//a:external_test", placed)
        self.assertNotIn("//a:external_test", daily)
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
                     "//packages/envoy/cmd/dispatch:dispatch_twobuild_newest_release_test"]
        nonconsumers = ["//packages/envoy/cmd/dispatch:dispatch_twobuild_same_test",
                        "//packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test"]
        fixture = {label: {"kind": "sh_test", "tags": ["x86_64"], "env_inherit": [cache]}
                   for label in consumers}
        fixture.update({label: {"kind": "sh_test", "tags": ["x86_64"],
                                "env_inherit": ["DISPATCH_BUILD_CACHE_OTHER"]} for label in nonconsumers})
        # A data dependency's inheritance is not the public rule's inheritance.
        fixture["//x:inner"] = {"kind": "sh_test", "tags": ["ci-inner"], "env_inherit": [cache]}
        fixture[nonconsumers[0]]["data"] = ["//x:inner"]
        # Each 2,400 s ordinary test costs 600 s on a fresh four-CPU runner, a leg of its own.
        alone = {"targets": {label: {"uncached_seconds": 2400} for label in consumers + nonconsumers}}
        graph = Graph(graph=fixture, table=alone)
        self.assertEqual(graph.select("group", event="merge_group", fresh="true").returncode, 0, graph.stderr)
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
        # env_inherit and passes on its service's (bazel/sh/defs.bzl), so the list holds what the
        # rules a test's data reaches declare too.
        fixture = {
            "//x:claude_test": {"kind": "sh_test", "tags": ["x86_64"], "env_inherit": ["LEGION_TEST_CLAUDE", "HOME"]},
            "//x:uv_test": {"kind": "sh_test", "tags": ["x86_64"], "env_inherit": ["LEGION_TEST_UV", "HOME"],
                            "data": ["//x:inner"]},
            "//x:plain_test": {"kind": "sh_test", "tags": ["x86_64"]},
            "//x:timed_test": {"kind": "timed_service_test", "tags": ["x86_64"], "data": ["//x:timed_test_service"]},
            "//x:timed_test_service": {"kind": "service_test", "tags": ["manual", "ci-service-inner"],
                                       "env_inherit": ["LEGION_TEST_OMP"], "data": ["//x:timed_test_run"]},
            "//x:timed_test_run": {"kind": "sh_test", "tags": ["manual", "ci-inner"], "env_inherit": ["LEGION_TEST_CLAUDE"]},
            "//x:inner": {"kind": "sh_test", "tags": ["ci-inner"], "env_inherit": ["ENVOY_INFRA_DOCKER_PLUGIN"]},
        }
        public = ["//x:claude_test", "//x:uv_test", "//x:plain_test", "//x:timed_test"]
        alone = {"targets": {label: {"uncached_seconds": 2400} for label in public}}
        graph = Graph(graph=fixture, table=alone)
        self.assertEqual(graph.select("group", event="merge_group", fresh="true").returncode, 0, graph.stderr)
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
        # where a leg has the fact already it gives no other leg the fact.
        docker, plain = "//d:docker_test", "//d:plain_test"
        fixture = {docker: {"kind": "go_test", "tags": ["requires-docker"]},
                   plain: {"kind": "sh_test", "tags": []},
                   CANARY: {"kind": "go_test", "tags": CANARY_TAGS}}
        alone = {"targets": {label: {"uncached_seconds": 2400} for label in (docker, plain)}}
        graph = Graph(graph=fixture, table=alone)
        self.assertEqual(graph.select("full", event="schedule", fresh="true").returncode, 0, graph.stderr)
        self.assertTrue(self.leg_of(graph, "test-arm64", docker)["docker"])
        self.assertFalse(self.leg_of(graph, "test-arm64", plain)["docker"])
        selected = [label for entry in graph.selection()["legs"]["test-arm64"].values() for label in entry["labels"]]
        self.assertNotIn(CANARY, selected)

    def test_an_impacted_canary_gives_exactly_one_leg_of_its_class_docker(self):
        # A change that reaches the canary and no requires-docker test: the canary is in no part,
        # yet exactly one leg of its class gets docker, so that leg starts the test Docker and runs
        # the canary. The least loaded leg takes it: plain_2's 300 s expected-work leg. The canary here
        # is not tagged external, which a pull request leaves out (the next case), so it shows where
        # the fact goes on that route.
        tags = [tag for tag in CANARY_TAGS if tag != "external"]
        plain = {f"//p:plain_{n}_test": seconds for n, seconds in enumerate((2400, 2400, 1200))}
        fixture = {label: {"kind": "sh_test", "tags": []} for label in plain}
        fixture[CANARY] = {"kind": "go_test", "tags": tags}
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
        fixture[CANARY] = {"kind": "go_test", "tags": tags + ["x86_64"]}
        x86 = Graph(graph=fixture)
        self.assertEqual(x86.select("pull_request", impacted=[CANARY, "//p:plain_0_test"]).returncode, 0, x86.stderr)
        self.assertEqual(self.docker_legs(x86, "test-x86_64"), ["1"])
        self.assertEqual(self.docker_legs(x86, "test-arm64"), [])

    def test_a_canary_the_route_does_not_keep_gives_no_leg_docker(self):
        # An impacted set without the canary, a pull request whose change reaches the canary, which
        # is tagged external, or a ci-step test whose timeout is long, a named dispatch of another
        # class, and the release route, which keeps release-comparison alone, give no leg the fact.
        fixture = {"//p:plain_test": {"kind": "sh_test"}, "//x:x86_test": {"kind": "go_test", "tags": ["x86_64"]},
                   CANARY: {"kind": "go_test", "tags": CANARY_TAGS}}
        long_step = {**fixture, CANARY: {"kind": "go_test", "tags": [tag for tag in CANARY_TAGS if tag != "external"],
                                         "timeout": "long"}}
        for name, graph_data, route, kwargs, left in (
                ("unimpacted", fixture, "pull_request", {"impacted": ["//p:plain_test", "//x:x86_test"]}, {}),
                ("external", fixture, "pull_request", {"impacted": ["//p:plain_test", CANARY]}, {CANARY: "external"}),
                ("long", long_step, "pull_request", {"impacted": ["//p:plain_test", CANARY]}, {CANARY: "timeout long"}),
                ("named", fixture, "named", {"job": "test-x86_64", "event": "workflow_dispatch"}, {}),
                ("release", fixture, "release", {"event": "workflow_dispatch", "ref": "refs/tags/v1"}, {})):
            with self.subTest(case=name):
                graph = Graph(graph=graph_data)
                self.assertEqual(graph.select(route, **kwargs).returncode, 0, graph.stderr)
                for job in JOBS:
                    self.assertEqual(self.docker_legs(graph, job), [], job)
                self.assertEqual(graph.pr_left_out(), left)
        # The controls: the full route requests every test, the canary among them, and the group
        # keeps the ci-step test whose timeout is long.
        full = Graph(graph=fixture)
        self.assertEqual(full.select("full", event="schedule").returncode, 0, full.stderr)
        self.assertEqual(self.docker_legs(full, "test-arm64"), ["1"])
        group = Graph(graph=long_step)
        self.assertEqual(group.select("group", event="merge_group").returncode, 0, group.stderr)
        self.assertEqual(self.docker_legs(group, "test-arm64"), ["1"])
        self.assertEqual(group.pr_left_out(), {})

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
            shared: {"kind": "filegroup", "srcs": ["//packages/dispatch:e2e/chromium-netlink.c"]},
            "//packages/dispatch:web_dist": {"kind": "dispatch_web_dist"},
            "//packages/dispatch:control_inputs": {"kind": "filegroup", "srcs": [shared]},
            control: {"kind": "sh_test", "tags": ["browser", "e2e-project:no-contracts", "exclusive-if-local"],
                      # A test rule's own srcs, its script, is no input the bundle walk follows.
                      "srcs": [harness], "data": ["//packages/dispatch:control_inputs"]},
        }
        for label in alone:
            project = label.split(":e2e_")[1].replace("_", "-")
            fixture[label] = {"kind": "sh_test", "tags": ["browser", f"e2e-project:{project}", "exclusive-if-local"],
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
        """The limit targets.py gives a leg the table names none for: its setup, twice its estimated
        work and 15 minutes for its builds, or where it is longer its longest deadline plus setup,
        15 minutes of builds and the 5 after its test step."""
        work = setup + math.ceil(2 * leg["predicted_test_seconds"] / 60) + 15
        return max(work, math.ceil(deadline_seconds / 60) + setup + 15 + 5 if deadline_seconds else 0)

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
        fixture = {**GRAPH, "//a:api_test": {**GRAPH["//a:api_test"], "tags": ["external"]}}
        graph = Graph(graph=fixture, table=table)
        self.assertEqual(graph.select("full", event="pull_request").returncode, 0, graph.stderr)
        timeouts = graph.timeouts()
        long_leg = next(n for n, leg in graph.selection()["legs"]["test-arm64"].items() if "//a:arm2_test" in leg["labels"])
        # The table names test-arm64's: its deadline of 3,600 s, the family's setup of 10, the 15
        # minutes of builds and the 5 after the test step give 90 minutes over the ordinary 40.
        self.assertEqual(timeouts[f"test-arm64-{long_leg}"], 90)
        self.assertEqual({n: timeouts[f"test-arm64-{n}"] for n in graph.leg_numbers()["test-arm64"]}, {1: 40, 2: 90})
        # It names none for test-x86_64: each leg's, the image leg's too, comes from its estimated work.
        for n, leg in graph.selection()["legs"]["test-x86_64"].items():
            self.assertEqual(timeouts[f"test-x86_64-{n}"], self.expected_minutes(leg), n)
        # Leg 2 holds the deadline test, whose term is the deadline, the setup, the builds and the
        # 5 minutes after the test step: 60 + 10 + 15 + 5 = 90. A run that owes the daily pair adds
        # the daily step's own limit to the ordinary run's (test_a_pair_run_gives_the_daily_step_its_
        # own_limit), so its limits less those are the ordinary 40 and 90.
        for event, ref in (("schedule", "refs/heads/main"), ("workflow_dispatch", "refs/heads/feature")):
            with self.subTest(event=event):
                pair = Graph(graph=fixture, table=table)
                self.assertEqual(pair.select("full", event=event, ref=ref, daily_pair="true").returncode, 0, pair.stderr)
                limits, dailies = pair.timeouts(), pair.daily_timeouts()
                self.assertEqual(sorted({limits[f"test-arm64-{n}"] - dailies[f"test-arm64-{n}"]
                                         for n in pair.leg_numbers()["test-arm64"]}), [40, 90])
        ordinary = Graph(graph=fixture, table=table)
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
        # A leg of 600 s of estimated work, its class's setup of 15 minutes: 15 + 20 + 15 = 50
        # minutes, the timeout-minutes its job reads (ci_route_test), after which GitHub cancels it
        # and ci-ok fails the run. A leg that hangs is cut at 50 minutes, not after 360.
        table = Partition().table(**{label: {"uncached_seconds": 600 if label == "//x:x86_test" else 1}
                                     for label in X86 + IMAGE})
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
        others = [f"//x:other_{n:02d}_test" for n in range(41)]
        fixture = {label: {"kind": "sh_test", "tags": ["x86_64"]} for label in others}
        fixture.update({label: GRAPH[label] for label in IMAGE})
        # On a fresh four-CPU runner, 41 defaults take 615 s, two legs; the table's rows take one.
        for table, before in ((None, 2), ({"targets": {label: {"uncached_seconds": 10} for label in others + IMAGE}}, 1)):
            with self.subTest(table=table is not None):
                graph = Graph(graph=fixture, table=table)
                self.assertEqual(graph.select("group", event="merge_group", fresh="true").returncode, 0, graph.stderr)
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
        others = [f"//x:other_{n:02d}_test" for n in range(41)]
        fixture = {label: {"kind": "sh_test", "tags": ["x86_64"]} for label in others}
        fixture["//x:smoke_name_test"] = GRAPH["//x:smoke_name_test"]
        graph = Graph(graph=fixture)
        self.assertEqual(graph.select("group", event="merge_group", fresh="true").returncode, 0, graph.stderr)
        legs = graph.selection()["legs"]["test-x86_64"]
        # Forty-two tests at 60 s uncached take two legs on a four-CPU runner; no leg is the image's.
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

    def test_a_pull_request_leaves_out_every_reader_and_has_no_image_leg(self):
        # The image job keeps its merge-group and daily placement: a pull request whose change
        # reaches a reader of either image leaves it out, names it, and starts no image leg.
        reached = [*IMAGE, "//x:x86_test", "//x:smoke_name_test"]
        graph = Graph()
        self.assertEqual(graph.select("pull_request", impacted=reached).returncode, 0, graph.stderr)
        self.assertEqual(graph.labels("test-x86_64"), ["//x:smoke_name_test", "//x:x86_test"])
        self.assertEqual(graph.leg_numbers()["test-x86_64"], [1])
        self.assertEqual(graph.pr_left_out(), {label: "listener image" for label in IMAGE})
        line = next(line for line in graph.stderr.splitlines() if line.startswith("select: the pull_request route"))
        for label in IMAGE:
            self.assertIn(f"{label} (listener image)", line)
        # The control: the group places the same readers in the image leg, test-x86_64's last.
        group = Graph()
        self.assertEqual(group.select("group", event="merge_group").returncode, 0, group.stderr)
        self.assertEqual(group.selection()["legs"]["test-x86_64"][group.image_leg()]["labels"], IMAGE)
        self.assertEqual(group.pr_left_out(), {})

    def test_a_pull_request_keeps_a_test_of_a_readers_package_that_reads_no_image(self):
        # The left-out set holds the readers alone: a test in a reader's own package whose
        # env_inherit names neither image variable reads no image, so a pull request runs it.
        smoke_unit, host_unit = "//packages/envoy/internal/smoke:smoke_unit_test", "//packages/envoy/infra/host:host_unit_test"
        fixture = {**GRAPH, smoke_unit: {"kind": "go_test", "tags": ["x86_64"]},
                   host_unit: {"kind": "sh_test", "tags": ["x86_64"], "env_inherit": ["PULUMI_HOME"]}}
        graph = Graph(fixture)
        self.assertEqual(graph.select("pull_request", impacted=[*IMAGE, smoke_unit, host_unit]).returncode, 0,
                         graph.stderr)
        self.assertEqual(sorted(graph.labels("test-x86_64")), sorted([smoke_unit, host_unit]))
        self.assertEqual(graph.pr_left_out(), {label: "listener image" for label in IMAGE})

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
                # A pull request leaves out every reader of the listener image; every other route keeps them.
                self.assertEqual(set(IMAGE) & set(where), set() if route == "pull_request" else set(IMAGE))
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
        # Forty exclusive tests of ten minutes each need forty legs: each job takes its maximum.
        fixture, rows = {}, {}
        for tags in ([], ["x86_64"], ["browser"]):
            graph, times = self.many(40, tags + ["exclusive-if-local"])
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
        # One 3,000 s test and three short ones: 750 s expected work from the long test, so two
        # legs suffice and the long test runs alone.
        fixture = {"//long:a_test": {"kind": "sh_test"}, **{f"//short:{n}_test": {"kind": "sh_test"} for n in range(3)}}
        rows = {"//long:a_test": {"uncached_seconds": 3000}, **{f"//short:{n}_test": {"uncached_seconds": 20}
                                                                  for n in range(3)}}
        graph = Graph(graph=fixture, table={"targets": rows})
        self.assertEqual(graph.select("group", event="merge_group", fresh="true").returncode, 0, graph.stderr)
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


class PropertySets(unittest.TestCase):
    """bazel/remote/property-sets.json lists each (architecture, set) pair a test asks for: the
    test.-prefixed keys of its exec_properties without the prefix, and the architecture of its
    class. The selection refuses a selected test whose pair the list does not hold, and the group
    route, which reads all of //..., a listed pair no test asks for."""
    PLAIN = [{"arch": "arm64"}, {"arch": "x86_64"}]

    def assertRefused(self, graph, route, text, **kwargs):
        self.assertEqual(graph.select(route, **kwargs).returncode, 1, graph.stderr)
        self.assertIn(text, graph.stderr)
        self.assertFalse((graph.out / "selection.json").exists())

    def test_a_test_whose_set_the_list_does_not_hold_refuses(self):
        fixture = dict(GRAPH)
        fixture["//a:arm_test"] = {"kind": "go_test", "exec_properties": {"test.docker": "1"}}
        for route, kwargs in (("pull_request", {"impacted": EVERYTHING}), ("group", {"event": "merge_group"}),
                              ("full", {"event": "schedule"})):
            with self.subTest(route=route):
                self.assertRefused(Graph(fixture, property_sets=self.PLAIN), route,
                                   '//a:arm_test asks for {"arch": "arm64", "docker": "1"}, which '
                                   'bazel/remote/property-sets.json does not list', **kwargs)
        # The controls: the list holds the pair, and a pull request that does not select the test.
        listed = Graph(fixture, property_sets=[{"arch": "arm64"}, {"arch": "arm64", "docker": "1"}, {"arch": "x86_64"}])
        self.assertEqual(listed.select("group", event="merge_group").returncode, 0, listed.stderr)
        unselected = Graph(fixture, property_sets=self.PLAIN)
        self.assertEqual(unselected.select("pull_request", impacted=["//x:x86_test"]).returncode, 0, unselected.stderr)

    def test_a_test_a_pull_request_leaves_to_the_group_is_held_to_the_list(self):
        # A long test asks for an unlisted pair: the pull request does not run it, but the group
        # would, so the pull request refuses it first.
        fixture = {"//t:long_test": {"kind": "go_test", "timeout": "long", "exec_properties": {"test.docker": "1"}},
                   "//a:arm_test": {"kind": "go_test"}}
        self.assertRefused(Graph(fixture, property_sets=self.PLAIN), "pull_request",
                           '//t:long_test asks for {"arch": "arm64", "docker": "1"}, which '
                           'bazel/remote/property-sets.json does not list', impacted=sorted(fixture))
        # The control: with the pair listed, the pull request leaves the test out and passes.
        listed = Graph(fixture, property_sets=[{"arch": "arm64"}, {"arch": "arm64", "docker": "1"}, {"arch": "x86_64"}])
        self.assertEqual(listed.select("pull_request", impacted=sorted(fixture)).returncode, 0, listed.stderr)
        self.assertEqual(listed.pr_left_out(), {"//t:long_test": "timeout long"})

    def test_a_key_without_the_test_prefix_or_of_the_platform_refuses(self):
        # A key without the test. prefix reaches every action of the target, its builds included,
        # and arch and OSFamily are the platform's: each refuses the selection, on every route.
        cases = {
            "capture-variant": "//a:arm_test sets the execution property 'capture-variant' without the test. prefix",
            "docker": "//a:arm_test sets the execution property 'docker' without the test. prefix",
            "test.arch": "//a:arm_test sets 'test.arch', a property its platform sets",
            "test.OSFamily": "//a:arm_test sets 'test.OSFamily', a property its platform sets",
        }
        for key, text in cases.items():
            for route, kwargs in (("pull_request", {"impacted": ["//a:arm_test"]}), ("group", {"event": "merge_group"})):
                with self.subTest(key=key, route=route):
                    fixture = dict(GRAPH)
                    fixture["//a:arm_test"] = {"kind": "go_test", "exec_properties": {key: "1"}}
                    self.assertRefused(Graph(fixture, property_sets=self.PLAIN), route, text, **kwargs)
        # The control: the same test with the capability under the prefix, listed, is selected.
        fixture = dict(GRAPH)
        fixture["//a:arm_test"] = {"kind": "go_test", "exec_properties": {"test.docker": "1"}}
        listed = Graph(fixture, property_sets=[{"arch": "arm64"}, {"arch": "arm64", "docker": "1"}, {"arch": "x86_64"}])
        self.assertEqual(listed.select("group", event="merge_group").returncode, 0, listed.stderr)

    def test_the_group_route_refuses_a_listed_set_no_test_asks_for(self):
        unused = [*self.PLAIN, {"arch": "x86_64", "postgres": "1"}]
        self.assertRefused(Graph(property_sets=unused), "group",
                           'bazel/remote/property-sets.json lists {"arch": "x86_64", "postgres": "1"}, which no test '
                           'of //... asks for', event="merge_group")
        # A plain set of an architecture none of whose tests is in //... is unused too.
        self.assertRefused(Graph({"//a:arm_test": {"kind": "go_test"}}, property_sets=self.PLAIN), "group",
                           'bazel/remote/property-sets.json lists {"arch": "x86_64"}, which no test of //... asks for',
                           event="merge_group")
        # The controls: the other routes select part of //... and read no unused pair, and the
        # group passes with the list the graph asks for.
        for route, kwargs in (("pull_request", {"impacted": EVERYTHING}), ("full", {"event": "schedule"})):
            graph = Graph(property_sets=unused)
            self.assertEqual(graph.select(route, **kwargs).returncode, 0, graph.stderr)
        exact = Graph(property_sets=self.PLAIN)
        self.assertEqual(exact.select("group", event="merge_group").returncode, 0, exact.stderr)

    def test_each_architecture_of_a_set_is_a_pair_of_its_own(self):
        # An arm64-class test with test.browser asks for the arm64 pair, which the x86_64 pair of a
        # browser test does not give.
        fixture = dict(GRAPH)
        fixture["//packages/dispatch:e2e_chromium_bus"] = {
            "kind": "sh_test", "tags": ["browser", "e2e-project:chromium-bus"], "exec_properties": {"test.browser": "1"}}
        fixture["//a:arm_test"] = {"kind": "go_test", "exec_properties": {"test.browser": "1"}}
        x86_only = [*self.PLAIN, {"arch": "x86_64", "browser": "1"}]
        self.assertRefused(Graph(fixture, property_sets=x86_only), "group",
                           '//a:arm_test asks for {"arch": "arm64", "browser": "1"}', event="merge_group")
        both = [{"arch": "arm64"}, {"arch": "arm64", "browser": "1"}, {"arch": "x86_64"}, {"arch": "x86_64", "browser": "1"}]
        graph = Graph(fixture, property_sets=both)
        self.assertEqual(graph.select("group", event="merge_group").returncode, 0, graph.stderr)

    def test_a_list_that_is_not_sorted_pairs_refuses(self):
        # Each case names its own refusal: an unlisted test's refusal names the file too, so a check
        # of the file's name alone would pass with any of these branches gone.
        cases = {
            "missing": (None, "cannot read the property sets from bazel/remote/property-sets.json"),
            "not an array": ({"arch": "arm64"}, "want a JSON array of objects whose values are strings"),
            "a value that is no string": ([{"arch": "arm64", "cpus": 16}],
                                          "want a JSON array of objects whose values are strings"),
            "no arch": ([{}], "{} is no set of an architecture"),
            "another architecture": ([{"arch": "amd64"}], '{"arch": "amd64"} is no set of an architecture'),
            "a prefixed key": ([{"arch": "arm64", "test.docker": "1"}],
                               '{"arch": "arm64", "test.docker": "1"} is no set of an architecture'),
            "unsorted": ([{"arch": "x86_64"}, {"arch": "arm64"}], "want each pair once, sorted"),
            "a pair twice": ([{"arch": "arm64"}, {"arch": "arm64"}, {"arch": "x86_64"}], "want each pair once, sorted"),
        }
        for name, (sets, text) in cases.items():
            with self.subTest(name):
                graph = Graph(property_sets=sets if sets is not None else [])
                if sets is None:
                    (graph.root / PROPERTY_SETS).unlink()
                self.assertRefused(graph, "pull_request", text, impacted=EVERYTHING)


class OnTheClient(unittest.TestCase):
    """A test Bazel runs on the machine that runs Bazel, never on an executor, refuses the selection
    on every route, named with what keeps it there: the local, no-remote, no-remote-exec or
    exclusive tag, or local = True. A test that runs alone carries exclusive-if-local."""

    def assertRefused(self, graph, route, texts, **kwargs):
        self.assertEqual(graph.select(route, **kwargs).returncode, 1, graph.stderr)
        for text in texts:
            self.assertIn(text, graph.stderr)
        self.assertFalse((graph.out / "selection.json").exists())

    def test_each_tag_and_the_local_attribute_that_keep_a_test_on_the_client_refuse(self):
        cases = {
            "local": ({"tags": ["local"]}, "//c:client_test sets the local tag"),
            "no-remote": ({"tags": ["no-remote"]}, "//c:client_test sets the no-remote tag"),
            "no-remote-exec": ({"tags": ["no-remote-exec"]}, "//c:client_test sets the no-remote-exec tag"),
            "exclusive": ({"tags": ["exclusive"]}, "//c:client_test sets the exclusive tag"),
            "local = True": ({"local": True}, "//c:client_test sets local = True"),
        }
        routes = (("pull_request", {"impacted": ["//c:client_test"]}), ("group", {"event": "merge_group"}),
                  ("full", {"event": "schedule", "ref": "refs/heads/main"}))
        for name, (attributes, text) in cases.items():
            for route, kwargs in routes:
                with self.subTest(name=name, route=route):
                    fixture = {**GRAPH, "//c:client_test": {"kind": "sh_test", **attributes}}
                    self.assertRefused(Graph(fixture), route, [text], **kwargs)

    def test_a_test_the_route_leaves_out_refuses_too_and_each_is_named(self):
        # A pull request leaves a long test to the group, and the group leaves out
        # merge-group-excluded: neither runs the test, and each still refuses it, so a pull request
        # fails before a staging would run it.
        fixture = {**GRAPH, "//c:long_test": {"kind": "sh_test", "timeout": "long", "tags": ["no-remote-exec"]},
                   "//c:excluded_test": {"kind": "sh_test", "tags": ["local", "merge-group-excluded"]}}
        self.assertRefused(Graph(fixture), "pull_request", ["//c:long_test sets the no-remote-exec tag"],
                           impacted=["//c:long_test"])
        self.assertRefused(Graph(fixture), "group", ["//c:excluded_test sets the local tag",
                                                    "//c:long_test sets the no-remote-exec tag"], event="merge_group")

    def test_a_test_that_runs_alone_or_outside_the_sandbox_is_selected(self):
        # The controls: exclusive-if-local runs a test alone and still sends it to an executor;
        # no-sandbox and requires-network leave the sandbox, not the executor; local = False is the
        # default.
        controls = {"//c:alone_test": {"kind": "sh_test", "tags": ["cpu:16", "exclusive-if-local"]},
                    "//c:host_test": {"kind": "sh_test", "tags": ["external", "no-sandbox", "requires-network"]},
                    "//c:remote_test": {"kind": "sh_test", "local": False}}
        graph = Graph({**GRAPH, **controls})
        self.assertEqual(graph.select("group", event="merge_group").returncode, 0, graph.stderr)
        for label in controls:
            self.assertIn(label, graph.labels("test-arm64"))


# A pull request's legs run the reached tests whose timeout is short or moderate (the timeout
# attribute, else the size's: small short, medium moderate, large long, enormous eternal; no size is
# medium) and no external one. FAST are kept, each NOT_FAST left out for the reason it names.
FAST = {
    "//t:plain_test": {"kind": "go_test"},
    "//t:small_test": {"kind": "go_test", "size": "small"},
    "//t:small_moderate_test": {"kind": "go_test", "size": "small", "timeout": "moderate"},
    # The timeout attribute, where set, is the test's timeout whatever its size.
    "//t:large_short_test": {"kind": "sh_test", "size": "large", "timeout": "short"},
}
NOT_FAST = {
    "//t:long_test": ({"kind": "go_test", "timeout": "long"}, "timeout long"),
    "//t:eternal_test": ({"kind": "sh_test", "timeout": "eternal"}, "timeout eternal"),
    "//t:large_test": ({"kind": "go_test", "size": "large"}, "timeout long"),
    "//t:enormous_test": ({"kind": "go_test", "size": "enormous"}, "timeout eternal"),
    "//t:external_tagged_test": ({"kind": "go_test", "tags": ["external"]}, "external"),
}


class PullRequestSelection(unittest.TestCase):
    def fixture(self):
        return {**FAST, **{label: rule for label, (rule, _) in NOT_FAST.items()}}

    def test_a_long_eternal_or_external_test_is_left_out_of_pull_requests_alone(self):
        graph = Graph(self.fixture())
        self.assertEqual(graph.select("pull_request", impacted=sorted(self.fixture())).returncode, 0, graph.stderr)
        self.assertEqual(graph.labels("test-arm64"), sorted(FAST))
        want = {label: reason for label, (_, reason) in NOT_FAST.items()}
        self.assertEqual(graph.pr_left_out(), want)
        lines = [line for line in graph.stderr.splitlines() if line.startswith("select: the pull_request route")]
        self.assertEqual(len(lines), 1, graph.stderr)
        self.assertIn(f"leaves out {len(want)} reached test(s)", lines[0])
        for label, reason in want.items():
            self.assertIn(f"{label} ({reason})", lines[0])
        # The group (the train's route too) and the full route keep each of them and leave out none.
        for route, kwargs in (("group", {"event": "merge_group"}), ("full", {"event": "schedule", "ref": "refs/heads/main"})):
            with self.subTest(route=route):
                kept = Graph(self.fixture())
                self.assertEqual(kept.select(route, **kwargs).returncode, 0, kept.stderr)
                self.assertEqual(kept.labels("test-arm64"), sorted(self.fixture()))
                self.assertEqual(kept.pr_left_out(), {})
                self.assertNotIn("select: the pull_request route", kept.stderr)

    def test_the_table_does_not_place_a_test(self):
        # select reads the attributes and tags alone: a fast row whose timeout is long is still left
        # off a pull request, and a slow row with no timeout still runs on one.
        fixture = {"//a:arm_test": {"kind": "go_test"}, "//t:long_test": {"kind": "go_test", "timeout": "long"}}
        table = {"targets": {"//a:arm_test": {"uncached_seconds": 900}, "//t:long_test": {"uncached_seconds": 1}}}
        graph = Graph(fixture, table=table)
        self.assertEqual(graph.select("pull_request", impacted=sorted(fixture)).returncode, 0, graph.stderr)
        self.assertEqual(graph.labels("test-arm64"), ["//a:arm_test"])
        # The group keeps it.
        group = Graph(fixture, table=table)
        self.assertEqual(group.select("group", event="merge_group").returncode, 0, group.stderr)
        self.assertEqual(group.labels("test-arm64"), sorted(fixture))

    def test_build_parts_hold_the_impacted_rules_no_leg_builds(self):
        # A source file is no rule, another repository's target is no target of ours, a manual rule
        # is one no wildcard builds either (//a:arm2_test_inner, a wrapper's inner), a test the
        # selection puts in a part is built by its leg (//a:arm_test, //x:x86_test), and a reached
        # test the route leaves out (external, long, or a reader of the listener image) is built
        # and run by the merge group: a pull request builds no expensive test's inputs. The other
        # rules of their packages stay (//t:long_lib).
        fixture = {**GRAPH, "//a:fixture.json": {"kind": "source file"},
                   "//t:long_test": {"kind": "go_test", "timeout": "long"}, "//t:long_lib": {"kind": "go_library"}}
        left_out = ["//a:external_test", "//t:long_test", "//packages/envoy/internal/smoke:smoke_test"]
        impacted = ["//a:arm_test", "//a:lib", "//a:arm2_test_inner", "//a:fixture.json", "@@rules_go+//go:def",
                    "@//x:x86_test", "//t:long_lib", *left_out]
        graph = Graph(fixture)
        self.assertEqual(graph.select("pull_request", impacted=impacted).returncode, 0, graph.stderr)
        self.assertEqual(graph.labels("test-arm64"), ["//a:arm_test"])
        self.assertEqual(graph.labels("test-x86_64"), ["//x:x86_test"])
        self.assertEqual(sorted(graph.pr_left_out()), sorted(left_out))
        self.assertEqual(graph.build(), ["//a:lib", "//t:long_lib"])
        built = [query for query in graph.queries() if query.startswith("let r = kind(rule, ")]
        self.assertEqual(len(built), 1, graph.queries())
        self.assertNotIn("@@rules_go", built[0])
        # Every other route writes the one empty build-parts/1.txt, names the one leg [1], and asks
        # Bazel for no rule to build, an impacted file given or not.
        for route, kwargs in (("group", {"impacted": impacted, "event": "merge_group"}),
                              ("full", {"event": "schedule", "ref": "refs/heads/main"}),
                              ("release", {"event": "workflow_dispatch", "ref": "refs/tags/v1"}),
                              ("named", {"job": "test-arm64", "event": "workflow_dispatch"})):
            with self.subTest(route=route):
                other = Graph(fixture)
                self.assertEqual(other.select(route, **kwargs).returncode, 0, other.stderr)
                self.assertEqual(other.build_parts(), [[]])
                self.assertFalse([query for query in other.queries() if query.startswith("let r = kind(rule, ")])
        # A failed query of the rules refuses the selection, as every other failed query does.
        broken = Graph({**GRAPH, "//a:lib": {"kind": "go_library", "silent_failure": True}})
        self.assertEqual(broken.select("pull_request", impacted=["//a:arm_test", "//a:lib"]).returncode, 1,
                         broken.stderr)
        self.assertIn("::error::cannot read the rules the change reaches: bazel query exited 3 on let r = kind(rule, ",
                      broken.stderr)
        self.assertFalse((broken.out / "build-parts").exists())


class BuildLegs(unittest.TestCase):
    """A pull request's build job's legs: one for each 1000 labels, at least one, at most six and at
    most one for each package; each package's labels on one leg, where their dependencies overlap,
    the packages dealt largest first onto the leg with the fewest labels, the lower leg on a tie."""

    def widened(self, packages):
        """A widened pull request over a graph of go_library rules, packages[name] of them in each."""
        fixture = {f"//{name}:r{n:04d}": {"kind": "go_library"} for name, count in packages.items()
                   for n in range(count)}
        graph = Graph(fixture)
        self.assertEqual(graph.select("pull_request", impacted=["//..."]).returncode, 0, graph.stderr)
        return graph, fixture

    def whole_packages(self, graph, fixture):
        """The build parts, after checking they hold every rule once, each sorted, each package on one."""
        parts = graph.build_parts()
        self.assertEqual(sorted(label for part in parts for label in part), sorted(fixture))
        for part in parts:
            self.assertEqual(part, sorted(part))
        legs = {}
        for number, part in enumerate(parts, start=1):
            for label in part:
                legs.setdefault(label.split(":", 1)[0], set()).add(number)
        self.assertEqual({package: numbers for package, numbers in legs.items() if len(numbers) != 1}, {})
        return parts

    def test_one_leg_for_each_thousand_labels_at_most_six_and_one_a_package(self):
        for name, packages, count in (
                ("1,000 labels: one leg", {f"p{n:02d}": 100 for n in range(10)}, 1),
                ("1,001 labels: two legs", {**{f"p{n:02d}": 100 for n in range(10)}, "q": 1}, 2),
                ("2,500 labels: three legs", {f"p{n:02d}": 50 for n in range(50)}, 3),
                ("7,000 labels: at most six legs", {f"p{n:02d}": 100 for n in range(70)}, 6),
                ("2,500 labels of one package: one leg", {"one": 2500}, 1)):
            with self.subTest(case=name):
                graph, fixture = self.widened(packages)
                self.assertEqual(graph.outputs("build-legs"), list(range(1, count + 1)))
                parts = self.whole_packages(graph, fixture)
                self.assertTrue(all(parts), [len(part) for part in parts])
                if count == 3:
                    self.assertIn("build: 2500 label(s) over 3 leg(s) of at most 6 (leg 1: 850, leg 2: 850, leg 3: 800)",
                                  graph.stderr)

    def test_packages_stay_whole_dealt_largest_first_onto_the_leg_with_the_fewest(self):
        # 2,700 labels: three legs. Each package, the largest first, onto the leg with the fewest
        # labels, the lower on a tie: e (900) to leg 1, d (600) to 2, c (500) to 3, b (400) to 3,
        # which holds 500 against 600 and 900, and a (300) to 2, which holds 600 against 900 twice.
        # Each leg's labels are sorted, though a reaches leg 2 after d.
        graph, fixture = self.widened({"q/e": 900, "q/d": 600, "q/c": 500, "q/b": 400, "q/a": 300})
        parts = self.whole_packages(graph, fixture)
        self.assertEqual([sorted({label.split(":", 1)[0] for label in part}) for part in parts],
                         [["//q/e"], ["//q/a", "//q/d"], ["//q/b", "//q/c"]])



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
            home_rc = setup_bazel_home_rc(root)
            env = {**os.environ, "HOME": str(home_rc.parent), "RUNNER_TEMP": str(root)}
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


def setup_bazel_home_rc(root):
    """The ~/.bazelrc setup-bazel writes in a job that tests, under root/home: home-rc.sh's lines,
    then sandbox.bazelrc's. Returns its path."""
    home = root / "home"
    home.mkdir()
    setup = HERE.parents[1] / "actions" / "setup-bazel"
    env = {**os.environ, "HOME": str(home), "RUNNER_TEMP": str(root)}
    subprocess.run(["bash", str(setup / "home-rc.sh")], env=env, check=True, capture_output=True, text=True)
    sandbox = subprocess.run(["bash", str(setup / "sandbox-rc.sh")], env=env, check=True,
                             capture_output=True, text=True).stdout
    home_rc = home / ".bazelrc"
    home_rc.write_text(home_rc.read_text() + sandbox)
    return home_rc


class CiConfig(unittest.TestCase):
    """A test leg's `bazel test --config=ci` keeps going after a failure: a failed build stops no
    target it does not reach, so one run reports every failing test. The rc files are the ones the
    leg's Bazel reads: the checkout's .bazelrc with the files it imports, then home-rc.sh's and
    sandbox.bazelrc's lines of the ~/.bazelrc setup-bazel writes (not the remote cache's lines, nor
    a leg's runtime.bazelrc)."""

    # Bazel's boolean spellings, in any case (BooleanConverter, Bazel 8.9.0).
    TRUE = {"1", "true", "t", "yes", "y"}
    FALSE = {"0", "false", "f", "no", "n"}

    def setting(self, word):
        """The keep_going value this option word sets, or None where it sets none."""
        if word in ("--keep_going", "-k"):
            return True
        if word == "--nokeep_going":
            return False
        if word.startswith("--keep_going="):
            given = word.partition("=")[2].lower()
            return True if given in self.TRUE else False if given in self.FALSE else None
        return None

    def rc_lines(self, path, workspace):
        """The lines of an rc file, each import's (or try-import's) lines standing where its line
        does, as Bazel reads them."""
        lines = []
        for line in path.read_text().splitlines():
            words = shlex.split(line, comments=True)
            if words and words[0] in ("import", "try-import"):
                imported = Path(words[1].replace("%workspace%", str(workspace)))
                if words[0] == "import" or imported.exists():
                    lines.extend(self.rc_lines(imported, workspace))
                continue
            lines.append(line)
        return lines

    def keeps_going(self, lines):
        """Whether `bazel test --config=ci` over these rc lines keeps going. Bazel takes the lines
        of no config first and expands --config=ci after them; within each, the lines of common,
        then build, then test, each in the order the files hold them; the last value set wins."""
        value = False
        for config in ("", "ci"):
            for command in (("always", "common"), ("build",), ("test",)):
                for line in lines:
                    words = shlex.split(line, comments=True)
                    if not words or words[0].partition(":")[::2] not in [(c, config) for c in command]:
                        continue
                    for word in words[1:]:
                        if self.setting(word) is not None:
                            value = self.setting(word)
        return value

    def test_a_ci_run_keeps_going_after_a_failure(self):
        with tempfile.TemporaryDirectory() as tmp:
            home = setup_bazel_home_rc(Path(tmp)).read_text().splitlines()
        root = HERE.parents[2]
        workspace = self.rc_lines(root / ".bazelrc", root)
        line = "build:ci --keep_going"
        self.assertTrue(line in workspace, f"no line of .bazelrc or the files it imports is {line!r}")
        self.assertTrue(self.keeps_going(workspace + home))
        # Negative controls: the check fails without the line, with a test line that turns it off
        # (test lines come after build lines), and with a later build:ci line that does.
        self.assertFalse(self.keeps_going([kept for kept in workspace if kept != line] + home))
        self.assertFalse(self.keeps_going(["test:ci --nokeep_going"] + workspace + home))
        self.assertFalse(self.keeps_going(workspace + home + ["build:ci --nokeep_going"]))
        self.assertFalse(self.keeps_going(workspace + home + ["test:ci --keep_going=F"]))
        # A plain line that turns it off is overridden by the expansion of --config=ci.
        self.assertTrue(self.keeps_going(workspace + home + ["build --nokeep_going"]))

    def test_an_imported_file_is_read_where_its_import_line_stands(self):
        # Controls for rc_lines, which .bazelrc's own lines do not exercise while it imports no
        # file: an imported line is read, a build:ci line after the import turns it off and one
        # before it does not, and a try-import of a missing file is skipped.
        with tempfile.TemporaryDirectory() as tmp:
            workspace = Path(tmp)
            (workspace / "ci.bazelrc").write_text("build:ci --keep_going\n")
            rc = workspace / ".bazelrc"

            def lines(text):
                rc.write_text(text)
                return self.rc_lines(rc, workspace)

            imported = lines("try-import %workspace%/missing.bazelrc\nimport %workspace%/ci.bazelrc\n")
            self.assertIn("build:ci --keep_going", imported)
            self.assertTrue(self.keeps_going(imported))
            self.assertFalse(self.keeps_going(lines("import %workspace%/ci.bazelrc\nbuild:ci --nokeep_going\n")))
            self.assertTrue(self.keeps_going(lines("build:ci --nokeep_going\nimport %workspace%/ci.bazelrc\n")))


def tearDownModule():
    for made in Graph.made:
        shutil.rmtree(made, ignore_errors=True)


unittest.main(argv=[sys.argv[0]], verbosity=2)
PY
