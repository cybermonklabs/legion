#!/usr/bin/env bash
# The inventory tests over this repository's own tree: every test target is in a configuration of
# .github/ci/configurations.json, whose targets the run's shard, browser and lint jobs request, and
# each input a target reads is an input of it in the Bazel graph, so the remote cache serves its
# result only for the inputs it ran on.
#
# Cases (each prints one PASS or FAIL line, and the problems it found):
#   configurations-match-targets Each config a configuration names among its flags (--config=<x>)
#                              is a config of .bazelrc, and each config of .bazelrc but ci and
#                              audit (which every job adds, and an audit-mode run) is named so;
#                              each pattern of a configuration matches at least one test target (a
#                              target, for a configuration whose command is build).
#   step-transitive-reads      files a target's script or install reads beyond what its own lines
#                              name are inputs of it, including non-test Go files whose build
#                              constraints Gazelle reads as false, leaving them out of the Go
#                              rules' srcs. Each row of STEP_TRANSITIVE_READS below names a target,
#                              a file or a directory ending in / (every file git tracks under it),
#                              and why the target reads it.
#                              Every tracked tagged non-test Go file absent from all Go rules'
#                              srcs needs such a row or a TAGGED_GO_EXEMPT entry with its reason;
#                              each entry is such a file, and the search finds at least one.
#                              row_names, which says whether a row names a file, gives each of
#                              ROW_NAMES_ROWS below its answer.
#                              Each path the models command itself reads for a model of
#                              tests/models/manifest.json, as its verb reads prints them with
#                              their roles, is held by the data of
#                              //tests/models:validate_test, the model targets' shared data, by the rule
#                              MODEL_READ_ROLES below gives its role (role_files, which gives
#                              each of ROLE_FILES_ROWS its answer); the verb must pass and name a
#                              model, each model a path, each path a role with a rule, and git
#                              must track a file the rule asks for.
#   ignored-directories-untracked no directory REPO.bazel's ignore_directories names holds a
#                              file git tracks: Bazel reads no file there, so no target holds
#                              it and a change to it reaches no target's key, whatever test
#                              reads it.
#   every-test-target-in-a-configuration each test target of the graph is requested for execution
#                              or compilation; a manual target must be named by its configuration.
#   every-test-file-in-a-target bazel/test-inventory.sh passes.
#   tree-aggregates-complete   each tree aggregate (bazel/tree-aggregates.sh) lists the all_files
#                              of every package under its directory, each context_tree aggregate
#                              their context_files, each go_tree aggregate the go_files of every
#                              package under its directory outside a Go module of its own below
#                              it, and each go_tree_srcs the go_library targets there: the
#                              script's --check mode passes, and the script with no argument
#                              writes what they lack. The nested() of its program,
#                              bazel/tree_aggregates.py, which says whether a package is in a
#                              Go module of its own below a directory, gives each of the ROWS of
#                              the NESTED program below its answer over a scratch tree.
#   lock-inputs                every consumer of the existing Bun installation holds its lock,
#                              version, patches, SDK tarballs and root/workspace fields. Consumers
#                              come from the Bun runner and bun_checkout's tool environment,
#                              including checkout shell targets, Go tests and binaries. Check
#                              actual runfiles, not a producer's source closure. Whole manifests
#                              are limited to their own workspaces, whole-source censuses and
#                              WHOLE_MANIFEST_READS. bun-no-install only disables the runner's
#                              placement; a separate bun_checkout can still supply an install.
#                              Real installers retain whole manifests, and the shared frozen and
#                              projected-workspace aggregates remain complete.
#   pin-inputs                 .bazelversion and .bazelrc are inputs of every test target, and
#                              .bun-version of every Bun test target.
#   go-name-lists              the Go test name lists of the targets are current
#                              (.github/scripts/go_name_lists.py): each name a part's -test.run or
#                              a target's -test.skip holds is a test its package declares; each
#                              test a -test.skip takes is run by another target of its package by
#                              its -test.run; each test of the plugin-pack file is in the
#                              plugin-pack part; and each test only a plain build runs (a
#                              `//go:build !race` file's, or one whose body reads raceEnabled) of a
#                              package a race configuration runs is run by a plain one.
#
# A Bun runner target is a test whose srcs is the runner of bazel/bun/defs.bzl.
#
# The cases read the tree they run in and ask Bazel about it, so they need a Bazel server and the
# graph's external repositories. //.github/scripts:ci_bazel_jobs_test, a target of the lint
# configuration, runs them through bazel/sh/nested-bazel.sh, a server of their own beside the one
# that runs the target.
#
# Usage: .github/scripts/ci-bazel-jobs.test.sh [case...]   (no case: every case)
# BAZEL names the Bazel command to run (default: bazel).
#
# Timing records go live to stderr, outside the captured case diagnostics and Bazel answers.
# Elapsed times use a monotonic clock. Python cases share one batch, and PASS/FAIL records
# follow the requested order, including shell cases interleaved with the Python cases.
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
cd "$script_dir/../.."

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

export BAZEL=${BAZEL:-bazel}

monotonic() {
  python3 -c 'import time; print(time.monotonic())'
}

report_duration() {
  python3 -u -c '
import sys
import time
print(f"timing: {sys.argv[1]} elapsed={time.monotonic() - float(sys.argv[2]):.3f}s", file=sys.stderr, flush=True)
' "$1" "$2"
}

harness_started=$(monotonic)
echo "timing: harness start" >&2

read -r -d '' PROGRAM <<'PY' || true
from functools import cache
import json
import os
import re
import subprocess
import sys
from pathlib import Path
from time import monotonic

sys.path[:0] = [".github/scripts", "bazel"]
import bazel_patterns  # noqa: E402
from bazel_patterns import Graph, expression, named_labels, path_of  # noqa: E402

BAZEL = os.environ["BAZEL"]
out_dir = Path(sys.argv[1])
modes = sys.argv[2:]
timing = open(os.environ["CI_BAZEL_JOBS_TIMING_PIPE"], "w", buffering=1)
problems: list[str] = []
BUN_RUNNER = "//bazel/bun:runner.sh"
BUN_TARGETS = f'attr(srcs, "{re.escape(BUN_RUNNER)}", tests(//...))'
# bun_checkout's canonical tool environment survives Go-part inheritance and applies to binaries
# too. It identifies consumers even when a required data edge is missing.
BUN_CHECKOUT_TARGETS = 'attr(env, "LEGION_BUN_CHECKOUT_INSTALL", //...)'
BUN_INSTALL_TARGETS = (f'(({BUN_TARGETS} except attr(tags, "bun-no-install", tests(//...)))'
                       f' + {BUN_CHECKOUT_TARGETS})')


@cache
def tracked():
    return set(subprocess.run(["git", "ls-files"], capture_output=True, text=True, check=True).stdout.splitlines())


# The configurations of the run's shard, browser and lint jobs, which bazel-shards plan splits.
CONFIGURATIONS = Path(".github/ci/configurations.json")


@cache
def configurations():
    """Each configuration of CONFIGURATIONS (tools/bazelci/cmd/bazel-shards's package doc says what
    each field is)."""
    return json.loads(CONFIGURATIONS.read_text())["configurations"]


def query(text):
    """The labels bazel query prints for an expression, or None and the error's last line."""
    try:
        return bazel_patterns.query(text), None
    except bazel_patterns.QueryFailed as error:
        return None, error.reason


@cache
def graph(text):
    """A Graph of the labels bazel query prints for an expression, or None when it fails."""
    found, _ = query(text)
    return None if found is None else Graph(found)


# The Starlark expression bazel cquery prints a target's runfiles with: a `label<TAB>path` line for
# each file.
RUNFILES_EXPR = (r'"\n".join([str(target.label) + "\t" + f.short_path'
                 r' for f in providers(target)["DefaultInfo"].default_runfiles.files.to_list()])')
_runfiles = {}


def runfiles(targets):
    """({target: the paths of its default runfiles}, None) for each of targets, from one bazel
    cquery of those not asked before, or (None, the error's last line). What a test's key holds of
    the tree is its runfiles; its graph reaches more, through a rule whose outputs leave a
    dependency's files out (a go_srcs holds the Go sources of the go_test it names, not the test's
    data)."""
    wanted = sorted(set(targets) - _runfiles.keys())
    if wanted:
        done = subprocess.run(
            [BAZEL, "cquery", f"set({' '.join(wanted)})", "--output=starlark", f"--starlark:expr={RUNFILES_EXPR}"],
            capture_output=True, text=True,
        )
        errors = [line for line in done.stderr.splitlines() if line.startswith("ERROR:")]
        if done.returncode != 0 or errors:
            lines = [line for line in done.stderr.splitlines() if line.strip()]
            return None, (errors or lines or [f"exit {done.returncode}"])[-1]
        found = {target: set() for target in wanted}
        for line in done.stdout.splitlines():
            if not line.strip():
                continue
            label, _, path = line.partition("\t")
            # Bazel prints a label of the main repository as @@//package:name.
            label = label.removeprefix("@@")
            if label not in found:
                return None, f"bazel cquery printed the runfiles of {label}, which it was not asked of"
            found[label].add(path)
        missing = [target for target, paths in found.items() if not paths]
        if missing:
            return None, f"bazel cquery printed no runfiles for {', '.join(missing)}"
        _runfiles.update(found)
    return {target: _runfiles[target] for target in targets}, None


def label_of(path):
    """The label of a tracked file: its name under the nearest directory with a BUILD file."""
    parts = path.split("/")
    for cut in range(len(parts) - 1, -1, -1):
        package = "/".join(parts[:cut])
        if cut == 0 or any(Path(package, name).is_file() for name in ("BUILD.bazel", "BUILD")):
            return f"//{package}:{'/'.join(parts[cut:])}"
    raise AssertionError(path)


def bazelrc_configs():
    names = set()
    if Path(".bazelrc").is_file():
        for line in Path(".bazelrc").read_text().splitlines():
            match = re.match(r"\s*[a-z]+:([A-Za-z0-9_.-]+)\s", line)
            if match:
                names.add(match.group(1))
    return names


# --- the cases ----------------------------------------------------------------------------------


def configurations_match_targets():
    configs = bazelrc_configs()
    named = set()
    # Two queries read every pattern of every configuration: the tests and the rules of the whole
    # graph. A pattern they hold nothing for is asked of Bazel on its own, so what this case says
    # of it is what `bazel query` says (a test_suite's tests, a file, an error).
    every_test, every_rule = graph("tests(//...)"), graph("//...")
    missing_tag = "ci-bazel-jobs-nonexistent-target-tag"
    found, error = query(expression(["//..."], missing_tag))
    if found is None:
        problems.append(f"the negative-control target_tag query fails: {error}")
    elif found:
        problems.append(f"the nonexistent target_tag {missing_tag} matches targets: {', '.join(sorted(found))}")
    for configuration in configurations():
        name = configuration["name"]
        for flag in configuration.get("flags") or []:
            if flag.startswith("--config="):
                config = flag.split("=", 1)[1]
                named.add(config)
                if config not in configs:
                    problems.append(f"{name}: its flags name --config={config}, which is no config of .bazelrc")
        # A test configuration's patterns hold tests; a build configuration's hold targets.
        tested = configuration["command"] == "test"
        what = "test target" if tested else "target"
        for pattern_set in configuration["pattern_sets"]:
            for pattern in pattern_set["patterns"]:
                if pattern.startswith("-"):
                    continue
                universe = every_test if tested else every_rule
                tag = pattern_set.get("target_tag")
                if not tag and universe is not None and universe.names(pattern):
                    continue
                selected = expression([pattern], tag)
                found, error = query(f"tests({selected})" if tested else selected)
                if found is None:
                    problems.append(f"{name} ({pattern_set['from']}): its pattern {pattern} fails: {error}")
                elif not found:
                    problems.append(f"{name} ({pattern_set['from']}): its pattern {pattern} matches no {what}")
    # Every job runs with --config=ci, and an audit-mode run adds --config=audit (bazel-shards run).
    for config in sorted(configs - {"ci", "audit"} - named):
        problems.append(f".bazelrc: no configuration of {CONFIGURATIONS} names the config {config} in its flags, so no job runs the targets it builds")


def closures(roots):
    """{root: the labels kind("source file", deps(root)) prints} for each target of roots, read
    off two queries, the graph of deps(roots) and the source files in it, rather than one query a
    root. None when a query fails."""
    if not roots:
        return {}
    run = subprocess.run([BAZEL, "query", "--output=graph", "--nograph:factored", f"deps({' + '.join(roots)})"], capture_output=True, text=True)
    files, _ = query(f'kind("source file", deps({" + ".join(roots)}))')
    if run.returncode != 0 or files is None:
        return None
    edges = {}
    for line in run.stdout.splitlines():
        match = re.match(r'\s*"([^"]+)"\s*->\s*"([^"]+)"', line)
        if match:
            edges.setdefault(match.group(1), []).append(match.group(2))
    files = set(files)
    held = {}
    for root in roots:
        seen, stack = {root}, [root]
        while stack:
            for child in edges.get(stack.pop(), ()):
                if child not in seen:
                    seen.add(child)
                    stack.append(child)
        held[root] = seen & files
    return held


@cache
def step_closures():
    return closures(sorted({target for target, _, _ in STEP_TRANSITIVE_READS}))


@cache
def _bun_targets_raw():
    found, error = query(BUN_TARGETS)
    if found is None:
        return None, f"the Bun test targets cannot be listed: {error}"
    if not found:
        return None, f"no test target runs {BUN_RUNNER}, so no Bun test target exists"
    return found, None


def bun_targets():
    found, error = _bun_targets_raw()
    if error:
        problems.append(error)
    return found


def held_by(inputs, universe, what):
    """Each path of inputs is an input of every target of universe: held_labels of their labels,
    where the problem of a failed query names the path."""
    tracked_files = tracked()
    labels = []
    path_of_label = {}
    for path in inputs:
        if path not in tracked_files:
            problems.append(f"{path}: git tracks no such file")
            continue
        label = label_of(path)
        labels.append(label)
        path_of_label[label] = path
    held_labels(labels, universe, what, failed=lambda label: f"{path_of_label[label]}: rdeps of {label} fails")


def held_labels(labels, universe, what, failed=lambda label: f"{label}: rdeps of it fails"):
    """Each label is a dependency of every target of universe. One query asks it of every label at
    once; only where some target misses one does a query a label say which. failed(label) begins
    the problem a failed query of one label reports."""
    if not labels:
        return
    # Quoted: a file's name may hold a character the query language does not read bare (%).
    every = " intersect ".join(f'rdeps($u, "{label}")' for label in labels)
    missing, _ = query(f"let u = {universe} in $u except ({every})")
    if missing == []:
        return
    for label in labels:
        missing, error = query(f'({universe}) except rdeps({universe}, "{label}")')
        if missing is None:
            problems.append(f"{failed(label)}: {error}")
        for target in missing or []:
            problems.append(f"{target}: {label} is no input of it, and {what} must hold it")


@cache
def workspaces():
    """The directory of each workspace the root manifest lists."""
    root = json.loads(Path("package.json").read_text())
    return tuple(workspace.rstrip("/") for workspace in root.get("workspaces") or [])


def package_of(target):
    """The package of a label //<package>:<name>."""
    return target[2:].partition(":")[0]


def workspace_of(package):
    """The workspace whose directory holds a package, the deepest such, or None outside them all."""
    found = None
    for workspace in workspaces():
        if package == workspace or package.startswith(workspace + "/"):
            if found is None or len(workspace) > len(found):
                found = workspace
    return found


def installed_by(package):
    """The workspaces a consumer resolves from (BUN_WORKSPACES of bazel/bun/inputs.bzl): the
    deepest containing workspace, and each whose manifest the package's BUILD file owns."""
    found = workspace_of(package)
    owned = [workspace for workspace in workspaces()
             if workspace != found and package_of(label_of(f"{workspace}/package.json")) == package]
    return ([found] if found is not None else []) + owned


def fields_of(workspace):
    """The label of a workspace's package_fields, beside its manifest in the package that owns it."""
    return label_of(f"{workspace}/package_fields")


def manifests():
    """The root manifest and each workspace manifest it lists."""
    return ["package.json"] + [f"{workspace}/package.json" for workspace in workspaces()]


@cache
def lock_sources():
    """What decides the install beside the manifests: the lock, the Bun version, each file: tarball
    a manifest installs and each patch under patches/."""
    inputs = ["bun.lock", ".bun-version"]
    for workspace in workspaces():
        manifest = f"{workspace}/package.json"
        data = json.loads(Path(manifest).read_text()) if Path(manifest).is_file() else {}
        for field in ("dependencies", "devDependencies", "optionalDependencies"):
            for spec in (data.get(field) or {}).values():
                if isinstance(spec, str) and spec.startswith("file:"):
                    inputs.append(os.path.normpath(f"{workspace}/{spec[len('file:'):]}"))
    inputs += sorted(path for path in tracked() if path.startswith("patches/"))
    return tuple(inputs)


# Consumers that read a foreign manifest beyond its projection: (target or canonical consumer
# query, manifest, real read). Whole-source censuses are derived separately from their tree edge.
WHOLE_MANIFEST_READS = [
    (
        "//packages/contracts:bun_test",
        "package.json",
        "scripts/openapi-files.test.ts reads the root manifest's scripts.postinstall and executes it",
    ),
    (
        "//packages/dispatch:check_programs",
        "packages/proof-editor/package.json",
        "scripts/check-programs.ts reads the proof editor's scripts: the project its typecheck script hands "
        "tsc, and each script //packages/proof-editor's targets run with bun run",
    ),
    (
        "//packages/dispatch:bun_test_harness",
        "packages/contracts/package.json",
        "its before runs bun run build:contracts, which runs contracts' build:dispatch script, and "
        "e2e/__tests__/contracts-build-entries.test.ts runs that script too: bun run reads contracts' scripts",
    ),
    (
        "//packages/pi-legion:bun_test",
        "packages/pi-envoy/package.json",
        "rig.sh packs pi-envoy (scripts/e2e/lib/pack-plugin.sh), and the pack reads its scripts, files and omp fields",
    ),
    (
        "//packages/pi-legion:bun_test_score",
        "packages/pi-envoy/package.json",
        "rig.sh packs pi-envoy (scripts/e2e/lib/pack-plugin.sh), and the pack reads its scripts, files and omp fields",
    ),
    (
        "//scripts/e2e/lib:bun_test",
        "package.json",
        "it runs the root manifest's test:e2e-lib script, which bun run reads from its scripts",
    ),
    (
        "//docs/site:build",
        "package.json",
        "the build runs the root docs:media and docs:build scripts",
    ),
    (
        "//docs/site:build",
        "packages/dispatch/package.json",
        "the build runs Dispatch's build:web script before taking screenshots",
    ),
    (
        f'({BUN_CHECKOUT_TARGETS}) intersect rdeps(//..., "//.github/scripts:dispatch-browser-target.sh")',
        "packages/contracts/package.json",
        "browser setup hashes the whole contracts manifest and runs its build:dispatch script",
    ),
    *[
        (
            target,
            f"packages/{plugin}/package.json",
            "the Go tests pack this plugin, reading its scripts, files and omp metadata",
        )
        for target in (
            "//packages/daemon/internal/daemon:daemon_plugin_pack_test",
            "//packages/daemon/internal/daemon:daemon_step_models_chain_test",
        )
        for plugin in ("pi-envoy", "pi-legion")
    ],
    (
        "//packages/daemon/internal/daemon:daemon_step_models_chain_test",
        "packages/claude-envoy/package.json",
        "build.ts --out writes and bundles the plugin's whole manifest",
    ),
]


@cache
def whole_manifest_reads():
    rows = []
    for selector, manifest, why in WHOLE_MANIFEST_READS:
        targets, error = ([selector], None) if selector.startswith("//") else query(selector)
        if targets is None or not targets:
            problems.append(f"{selector}: whole-manifest readers cannot be listed: {error or 'no targets'}")
        rows.extend((target, manifest, why) for target in targets or [])
    return rows


def bun_fields(universe):
    """Check consumers' workspace fields and their classified whole-manifest runfiles."""
    found, error = query(universe)
    if found is None:
        problems.append(f"the Bun installation consumers cannot be listed: {error}")
        return
    held_labels(["//:package_fields"], universe, "every Bun installation consumer")
    files, error = runfiles(found)
    if files is None:
        problems.append(f"the Bun installation consumers' runfiles cannot be read: {error}")
        return

    by_workspace = {}
    for target in found:
        for workspace in installed_by(package_of(target)):
            path = f"{workspace}/package_fields.json"
            if path not in files[target]:
                problems.append(f"{target}: {path} is no runfile of this installation consumer")
            by_workspace.setdefault(workspace, []).append(target)
    terms = {}
    for workspace, members in sorted(by_workspace.items()):
        members_set = f"set({' '.join(members)})"
        terms[workspace] = f'({members_set} except rdeps({members_set}, "{fields_of(workspace)}"))'
    if terms:
        missing, error = query(" + ".join(terms.values()))
        if missing is None:
            problems.append(f"the query of each Bun target's own workspace fields fails: {error}")
        elif missing:
            # Only where some target misses one does a query a workspace say which.
            for workspace, term in terms.items():
                lacking, error = query(term)
                if lacking is None:
                    problems.append(f"{fields_of(workspace)}: the query of its holders fails: {error}")
                for target in lacking or []:
                    problems.append(f"{target}: {fields_of(workspace)} is no input of it, and a Bun target "
                                    f"that installs from the workspace {workspace} must hold it "
                                    f"(bazel/bun/inputs.bzl adds it)")

    # A target's graph holds a manifest whole when a node of its closure other than a
    # bun_manifest_fields rule names the manifest directly (its own data, a filegroup's srcs): the
    # field rule names it too, as the input its action reads, and holding that rule holds only the
    # fields. A field rule's own dependencies are other field rules and its tools, so a node that
    # names the manifest directly and is no field rule is reached from the target only through
    # nodes that are none. The graph is a superset of what the target's key holds (runfiles).
    def whole(manifest):
        label = label_of(manifest)
        return (f'($u intersect rdeps($u, rdeps($d, "{label}", 1) except "{label}" except '
                f'kind("^_bun_manifest_fields rule$", $d)))')

    rows = {}
    classified = whole_manifest_reads()
    for target, manifest, _ in classified:
        rows.setdefault(manifest, set()).add(target)
    censuses, error = query(f"({universe}) intersect rdeps(//..., //:tree, 1)")
    if censuses is None:
        problems.append(f"the whole-source census declarations cannot be listed: {error}")
        return
    censuses = set(censuses)
    allowed = {}
    for manifest in manifests():
        if manifest not in tracked():
            problems.append(f"{manifest}: git tracks no such file, and the root manifest lists its workspace")
            continue
        owner = None if manifest == "package.json" else manifest.rpartition("/")[0]
        allowed[manifest] = set(by_workspace.get(owner, ())) | rows.get(manifest, set()) | censuses

    def beyond(manifest):
        kept = allowed[manifest]
        return f"({whole(manifest)} except set({' '.join(sorted(kept))}))" if kept else whole(manifest)

    if allowed:
        prefix = f"let u = {universe} in let d = deps($u) in "
        extra, error = query(prefix + " + ".join(beyond(manifest) for manifest in allowed))
        if extra is None:
            problems.append(f"the query of the manifests the Bun targets hold whole fails: {error}")
        elif extra:
            # The graph names the candidates, and a candidate holds a manifest whole only where its
            # runfiles hold it. Only where one does does a query a manifest say which.
            files, error = runfiles(extra)
            if files is None:
                problems.append(f"the query of the manifests the Bun targets hold whole fails: {error}")
            elif any(manifest in files[target] for target in extra for manifest in allowed):
                for manifest in allowed:
                    holders, error = query(prefix + beyond(manifest))
                    if holders is None:
                        problems.append(f"{manifest}: the query of its holders fails: {error}")
                        continue
                    held, error = runfiles(holders)
                    if held is None:
                        problems.append(f"{manifest}: the query of its holders fails: {error}")
                        continue
                    for target in holders:
                        if manifest in held[target]:
                            problems.append(f"{target}: holds {manifest} whole, which is no manifest of a "
                                            f"workspace it installs from: hold that workspace's package_fields "
                                            f"(bazel/bun/defs.bzl), or add a row to WHOLE_MANIFEST_READS naming "
                                            f"what it reads beyond those fields")

    if classified:
        # A row is stale if the actual runfiles do not hold its manifest whole.
        files, error = runfiles(sorted({target for target, _, _ in classified}))
        for target, manifest, _ in classified:
            if files is None:
                problems.append(f"{target}: the query of whether it holds {manifest} whole fails: {error}")
            elif manifest not in files[target]:
                problems.append(f"{target}: WHOLE_MANIFEST_READS names it for {manifest}, which it does not "
                                f"hold whole: take the row out")


def lock_inputs():
    targets, error = query(BUN_INSTALL_TARGETS)
    if targets is None or not targets:
        problems.append(f"the Bun installation consumers cannot be listed: {error or 'no targets'}")
    else:
        held_labels(["@bun_deps//:install_fields.json", "@bun//:bun"], BUN_INSTALL_TARGETS,
                    "every Bun installation consumer")
        files, error = runfiles(targets)
        if files is None:
            problems.append(f"the Bun installation consumers' runfiles cannot be read: {error}")
        else:
            for target in targets:
                for path in (*lock_sources(), "package_fields.json"):
                    if path not in files[target]:
                        problems.append(f"{target}: {path} is no runfile of this installation consumer")
                if not any(path.endswith("/install_fields.json") and path.startswith("../")
                           for path in files[target]):
                    problems.append(f"{target}: the existing installation's install_fields.json is no runfile")
        bun_fields(BUN_INSTALL_TARGETS)
    # A source build is a real installer, unlike a consumer of its output directory. The rule
    # requires its 40-hex stamp only with srcs; archive+pin builds forbid it. Match that positive
    # input contract: query need not expose an unset srcs attribute as an empty list.
    source_builds = 'attr(stamp, "^[0-9a-f]{40}$", kind("^_dispatch_build rule$", //...))'
    installers, error = query(source_builds)
    if installers is None or not installers:
        problems.append(f"the this-tree Dispatch installers cannot be listed: {error or 'no targets'}")
    else:
        held_by([*manifests(), *lock_sources()], source_builds, "every this-tree Dispatch installer")
    held_by([*manifests(), *lock_sources()], "//:bun_frozen_install_inputs", "//:bun_frozen_install_inputs")
    held_labels(
        ["//:package_fields"] + [fields_of(workspace) for workspace in workspaces()],
        "//:bun_workspace_fields",
        "//:bun_workspace_fields",
    )


# The test targets of the graph but its analysis tests (bazel_skylib's analysistest, each with a
# target_under_test): an analysis test's verdict is Bazel's own analysis of that target, which a
# change of .bazelversion or .bazelrc makes again, and its test action only prints that verdict.
RUN_TESTS = 'tests(//...) except attr(target_under_test, ".", tests(//...))'


def pin_inputs():
    held_by([".bazelversion", ".bazelrc"], RUN_TESTS, "every test target but an analysis test")
    if bun_targets() is not None:
        held_by([".bun-version"], BUN_TARGETS, "every Bun test target")
    held_by([".bun-version"], BUN_CHECKOUT_TARGETS, "every Bun checkout installation consumer")


def every_test_target_in_a_configuration():
    if not any(configuration["pattern_sets"] for configuration in configurations()):
        problems.append(f"{CONFIGURATIONS} names no pattern")
        return
    try:
        rules = bazel_patterns.query_rules("tests(//...)", ("tags",))
    except bazel_patterns.QueryFailed as error:
        problems.append(f"the query of the test targets and their manual tags fails: {error}")
        return
    every_test = Graph(rules)
    manual = {label for label, rule in rules.items() if "manual" in rule["tags"]}
    held = set()
    for configuration in configurations():
        named = named_labels(configuration)
        for pattern_set in configuration["pattern_sets"]:
            if pattern_set.get("target_tag"):
                continue
            try:
                held |= every_test.tests(pattern_set["patterns"], named, manual)
            except bazel_patterns.QueryFailed as error:
                problems.append(f"{configuration['name']} ({pattern_set['from']}): {error}")
                return
    for label in sorted(every_test.labels - held):
        problems.append(f"{label}: no pattern of a configuration of {CONFIGURATIONS} holds it, so no job requests it")


STEP_TRANSITIVE_READS = [
    (
        "//.github/actions/architecture-check:action_run",
        ".dispatch/architecture/",
        "it runs the action with no path:, so the action judges its default, .dispatch/architecture (action.yml, inputs.path.default)",
    ),
    (
        "//.github/ci/jobs:envoy-go-build_steps",
        ".github/workflows/",
        "envoy-go-build's spec-check guard reads every file of the four CI directories (spec-check/guard.go, ciDirs)",
    ),
    (
        "//.github/ci/jobs:envoy-go-build_steps",
        ".github/actions/",
        "envoy-go-build's spec-check guard reads every file of the four CI directories (spec-check/guard.go, ciDirs)",
    ),
    (
        "//.github/ci/jobs:envoy-go-build_steps",
        ".github/scripts/",
        "envoy-go-build's spec-check guard reads every file of the four CI directories (spec-check/guard.go, ciDirs)",
    ),
    (
        "//.github/ci/jobs:envoy-go-build_steps",
        "scripts/",
        "envoy-go-build's spec-check guard reads every file of the four CI directories (spec-check/guard.go, ciDirs)",
    ),
    (
        "//.github/ci/jobs:tool_fallback_test",
        ".github/actions/",
        "the grep of tool-fallback-row-call-sites.sh reads every file under .github/actions for each row's readers",
    ),
    (
        "//docs/site:build",
        "packages/envoy/internal/cipher/secretstore/",
        "cipher-refgen's storeExitCalls, which docs:build runs, walks every non-test Go file under the secretstore directory",
    ),
    (
        "//.github/ci/jobs:pg_connection_ceiling",
        "packages/envoy/internal/dispatch/store/cmd/connections/main.go",
        "pg-connection-ceiling.sh runs `go run ./internal/dispatch/store/cmd/connections`",
    ),
    (
        "//.github/ci/jobs:pg_connection_ceiling",
        "go.work",
        "pg-connection-ceiling.sh runs `go run` under the root Go workspace",
    ),
    (
        "//.github/ci/jobs:daemon-go_steps",
        "scripts/daemon-contract-order.sh",
        "bazel/go/contract-order-status.sh runs scripts/daemon-contract-order.sh for daemon-go's merge-order unit",
    ),
    (
        "//.github/ci/jobs:proof_sdk_offline_test",
        "packages/contracts/scripts/gen-api.ts",
        "bun install runs the root package.json postinstall (packages/contracts/scripts/gen-api.ts)",
    ),
    (
        "//.github/ci/jobs:proof_sdk_offline_test",
        "packages/contracts/scripts/openapi-files.ts",
        "packages/contracts/scripts/gen-api.ts imports it to assemble both OpenAPI documents during postinstall",
    ),
    (
        "//.github/ci/jobs:proof_sdk_offline_test",
        "packages/contracts/schemas/dispatch-openapi/",
        "packages/contracts/scripts/gen-api.ts assembles the /api/v1 document from these entries during postinstall",
    ),
    (
        "//.github/ci/jobs:proof_sdk_offline_test",
        "packages/contracts/schemas/dispatch-openapi-v2/",
        "packages/contracts/scripts/gen-api.ts assembles the /api/v2 document from these entries during postinstall",
    ),
    (
        "//bazel/go:release_notices",
        "go.work",
        "the declared notices actions run host `go` under the root Go workspace",
    ),
    (
        "//bazel/go:release_notices",
        "packages/envoy/infra/internal/natschart/LICENSE",
        "go-third-party-notices.sh copies the NATS Helm chart's LICENSE into the notices of "
        "pulumi-resource-envoy-infra, which links internal/natschart, and fails when it is missing or empty",
    ),
    (
        "//.github/scripts:check_legion_release_paths",
        "go.work",
        "check-legion-release-paths.sh runs `go env GOWORK` and `go list` under the root Go workspace",
    ),
    (
        "//.github/scripts:dispatch_envoy_boundary",
        "go.work",
        "lint's boundary step runs golangci-lint from packages/envoy, which loads the packages under the root Go workspace",
    ),
    (
        "//.github/scripts:dispatch_envoy_boundary",
        "packages/envoy/.golangci-boundaries.yml",
        "lint's boundary step runs `golangci-lint run -c .golangci-boundaries.yml` in packages/envoy",
    ),
    (
        "//.github/scripts:dispatch_envoy_boundary",
        "tools/quality/internal/tools/golangci.go",
        "lint's boundary step reads golangci-lint's version from the GolangciVersion line of this file",
    ),
    (
        "//.github/scripts:dispatch_envoy_boundary",
        "packages/envoy/internal/dispatch/",
        "lint's boundary target checks every package of ./internal/dispatch/... against the module notes and runs golangci-lint over the patterns dispatch-modules prints, so its files, tests among them, are where a denied import or a raw NATS handle would be written",
    ),
    (
        "//.github/scripts:dispatch_envoy_boundary",
        "packages/envoy/cmd/dispatch/",
        "lint's boundary target checks every package of ./cmd/dispatch/... against the module notes and runs golangci-lint over the patterns dispatch-modules prints, so its files, tests among them, are where a denied import or a raw NATS handle would be written",
    ),
    (
        "//.github/scripts:dispatch_envoy_boundary",
        "packages/envoy/internal/pgmigrate/identity.go",
        "golangci-lint type-checks the Dispatch server's packages, so it reads the packages they import outside both directories (packages/envoy's go_tree)",
    ),
    (
        "//.github/scripts:dispatch_envoy_boundary",
        "packages/envoy/internal/testpg/testdb/testdb.go",
        "golangci-lint type-checks the test helpers under internal/dispatch too, so it reads the packages they import, which no release command imports (packages/envoy's go_tree)",
    ),
    (
        "//.github/scripts:dispatch_envoy_boundary",
        ".dispatch/architecture/",
        "lint's boundary step runs dispatch-modules' check and prove, which read the module notes, and prove copies the directory whole into its scratch trees",
    ),
    (
        "//.github/scripts:dispatch_envoy_boundary",
        "packages/envoy/internal/dispatch/tables/lint-packages.txt",
        "dispatch-modules' check holds the list to the module notes, and its patterns print the packages golangci-lint loads from it",
    ),
    (
        "//.github/scripts:dispatch_envoy_boundary",
        "packages/envoy/cmd/dispatch-modules/baseline.txt",
        "dispatch-modules' check and prove read the baseline, from whose lines write makes the lint's exclusions",
    ),
    (
        "//.github/scripts:dispatch_envoy_boundary",
        "packages/envoy/cmd/dispatch-modules/check.go",
        "lint's boundary step runs `go run ./cmd/dispatch-modules`, which builds the command from its sources (packages/envoy's go_tree)",
    ),
    (
        "//.github/scripts:dispatch_envoy_boundary",
        "packages/envoy/clitest/clitest.go",
        "dispatch-modules' check walks every package of packages/envoy, and the test-support rule write makes denies each package of test support, whether a module holds it or not (packages/envoy's go_tree)",
    ),
    (
        "//.github/scripts:dispatch_envoy_boundary",
        "packages/envoy/go.mod",
        "dispatch-modules' check reads the ignore lines of packages/envoy/go.mod, below which go's ... wildcard loads no package",
    ),
    (
        "//.github/scripts:dispatch_envoy_boundary",
        ".github/scripts/dispatch-modules-mode.sh",
        "lint's boundary step runs it first, from packages/envoy, to choose check or check --exact",
    ),
    (
        "//.github/scripts:dispatch_envoy_boundary",
        ".github/scripts/fetch-depth-if-shallow.sh",
        "dispatch-modules-mode.sh fetches the first parent of the run's commit through it",
    ),
    (
        "//.github/scripts:dispatch_envoy_boundary",
        "tools/moves/registry/registry_test.go",
        "dispatch-modules-mode.sh reads whether the head holds it, and a move's manifest beside it, to tell a move from another change",
    ),
    (
        "//.github/scripts:dispatch_envoy_boundary",
        "packages/envoy/cmd/cipherd/test_time_unit.go",
        "dispatch-modules' check reads every non-test Go file of packages/envoy whatever its build constraint, and Gazelle reads this one's tag, cipher_test_time_unit, as false, so it is in no go_library (packages/envoy's go_tree holds it by its globs)",
    ),
    (
        "//.github/scripts:dispatch_envoy_boundary",
        "packages/envoy/cmd/cipher/renew_test_unit.go",
        "dispatch-modules' check reads every non-test Go file of packages/envoy whatever its build constraint, and Gazelle reads this one's tag, cipher_test_time_unit, as false, so it is in no go_library (packages/envoy's go_tree holds it by its globs)",
    ),
    (
        "//docs/site:build",
        "packages/envoy/cmd/cipherd/test_time_unit.go",
        "cipher-refgen's parseDir, which docs:build runs, parses every non-test Go file of cmd/cipherd (config.go, brokerMain) whatever its build constraint, and Gazelle reads this one's tag as false, so it is in no go_library (the commands' go_srcs hold it as a file of cmd/cipherd's directory, bazel/go/srcs.bzl, and packages/envoy's go_tree holds it)",
    ),
    (
        "//docs/site:build",
        "packages/envoy/cmd/cipher/renew_test_unit.go",
        "cipher-refgen's parseDir, which docs:build runs, parses every non-test Go file of cmd/cipher (codes.go, cliDir) whatever its build constraint, and Gazelle reads this one's tag as false, so it is in no go_library (the commands' go_srcs hold it as a file of cmd/cipher's directory, bazel/go/srcs.bzl, and packages/envoy's go_tree holds it)",
    ),
    (
        "//packages/envoy/internal/dispatch/api:api_source_guards_test",
        "packages/envoy/cmd/cipherd/test_time_unit.go",
        "readBrokerReference, which TestTheBrokerCallsDeclareEveryRefusalTheBrokerAnswers runs there, runs cipher-refgen over the checkout, whose parseDir parses every non-test Go file of cmd/cipherd whatever its build constraint (packages/envoy's tree holds it)",
    ),
    (
        "//packages/envoy/internal/dispatch/api:api_source_guards_test",
        "packages/envoy/cmd/cipher/renew_test_unit.go",
        "readBrokerReference, which TestTheBrokerCallsDeclareEveryRefusalTheBrokerAnswers runs there, runs cipher-refgen over the checkout, whose parseDir parses every non-test Go file of cmd/cipher whatever its build constraint (packages/envoy's tree holds it)",
    ),
    (
        "//packages/envoy/cmd/cipher-refgen:cipher-refgen_test",
        "packages/envoy/cmd/cipherd/test_time_unit.go",
        "readConfig parses every non-test Go file of cmd/cipherd whatever its build constraint (packages/envoy's tree holds it)",
    ),
    (
        "//packages/envoy/cmd/cipherd:cipherd_test",
        "packages/envoy/cmd/cipherd/test_time_unit.go",
        "buildBrokerWithTestTimeUnit builds cmd/cipherd with -tags cipher_test_time_unit, which takes this file (the package's all_files hold it)",
    ),
    (
        "//packages/envoy/cmd/cipherd:cipherd_test",
        "packages/envoy/cmd/cipher/renew_test_unit.go",
        "buildAgentSecretsWithTestTimeUnit (outage_test.go) builds cmd/cipher with -tags cipher_test_time_unit, which takes this file, a file of no go_library (cipherd's go_srcs of cmd/cipher hold it as a file of its directory, bazel/go/srcs.bzl, and cmd/cipher's go_files hold it)",
    ),
    (
        "//packages/envoy/scripts:dispatch_head_build",
        "bun.lock",
        "build-dispatch-build.sh runs `bun install --frozen-lockfile` in its copy of this tree",
    ),
    (
        "//packages/envoy/scripts:dispatch_head_build",
        "packages/contracts/scripts/gen-go.ts",
        "build-dispatch-build.sh runs the contracts' `bun run gen:go` and `bun run build` in its copy of this tree",
    ),
    (
        "//packages/envoy/scripts:dispatch_head_build",
        "packages/dispatch/web/src/main.tsx",
        "build-dispatch-build.sh runs `bun run build:web` in packages/dispatch of its copy of this tree",
    ),
    (
        "//packages/envoy/scripts:dispatch_head_build",
        "packages/envoy-client/bin/dispatch.ts",
        "build-dispatch-build.sh bundles the dispatch command with build-dispatch-cli.sh of its copy of this tree",
    ),
    (
        "//packages/envoy/scripts:dispatch_head_build",
        "go.work",
        "build-dispatch-build.sh runs `go build ./cmd/dispatch` under its copy's root Go workspace",
    ),
    (
        "//packages/envoy/scripts:dispatch_head_build",
        "packages/envoy/internal/dispatch/text/testdata/head-refs.json",
        "build-dispatch-build.sh copies text's testdata whole into the build",
    ),
    (
        "//docs/site:build",
        "go.work",
        "docs/site/scripts/build-binaries.sh runs host `go build` under the root Go workspace",
    ),
    (
        "//packages/dispatch:e2e_data",
        "go.work",
        "dispatch-browser builds Go servers with host `go build` under the root Go workspace",
    ),
    (
        "//.github/ci/jobs:postgres_service_settings",
        ".github/scripts/fetch-depth-if-shallow.sh",
        "postgres-service-settings.sh fetches a workflow revision it lacks through ./fetch-depth-if-shallow.sh",
    ),
    (
        "//.github/scripts:check_workflow_files",
        ".github/scripts/",
        "check-workflow-files.sh's rule 6 (helper_reachers) reads every non-test .github/scripts/*.sh to find scripts that reach gh-read.sh",
    ),
]

# Tagged non-test Go files in no Go rule's srcs need a reader row, or an exemption that says why
# no selected target runs their reader. Query srcs rather than search BUILD text: a comment can
# name a file without holding it, and a glob or select can hold one without spelling its name.
TAGGED_GO_EXEMPT = {
    "scripts/e2e/lib/live-rig-grants.go":
        "//scripts/e2e/lib:bun_test holds it and live-rig.sh (its data's glob of **) and runs functions of "
        "live-rig.sh by name (`scripts/e2e/lib/live-rig.test.ts#harness`), none of which reads this file: only "
        "`scripts/e2e/lib/live-rig.sh#live_rig_proof` does, which no Bazel target runs. e2e.yaml runs it, "
        "through scripts/e2e/live-rig-smoke.sh, on the e2e label, nightly and on dispatch, whatever a change touches",
}


def row_names(row, path):
    """Whether the path of a STEP_TRANSITIVE_READS row names the file path: a row that ends in / is
    a directory, which names every file under it, and any other row names the one file it is."""
    return path.startswith(row) if row.endswith("/") else path == row


# row_names' answers, which step-transitive-reads holds it to: a row's path, a file, whether the
# row names the file, and why.
ROW_NAMES_ROWS = [
    ("packages/envoy/cmd/dispatch/", "packages/envoy/cmd/dispatch/main.go", True, "a file under a directory row"),
    ("packages/envoy/cmd/dispatch/", "packages/envoy/cmd/dispatch/x/y.go", True, "a file in a directory under a directory row"),
    ("packages/envoy/cmd/dispatch/", "packages/envoy/cmd/dispatch.go", False, "a file beside a directory row, whose name starts with the directory's"),
    ("packages/envoy/cmd/dispatch/", "packages/envoy/cmd/dispatch-modules/x.go", False, "a file in a sibling directory whose name starts the same"),
    ("packages/envoy/cmd/cipherd/test_time_unit.go", "packages/envoy/cmd/cipherd/test_time_unit.go", True, "a file row and its own file"),
    ("packages/envoy/cmd/cipherd/test_time_unit.go", "packages/envoy/cmd/cipherd/config.go", False, "a file row and a file beside it"),
    ("packages/envoy/cmd/dispatch", "packages/envoy/cmd/dispatch/main.go", False, "a row with no / at its end, which is a file, and a file under a directory of that name"),
]


def tagged_go_readers():
    """Every tracked tagged non-test Go file in no Go rule's srcs has a reader row or exemption, each
    exemption is such a file, and the search finds at least one."""
    sources, error = query('labels(srcs, kind("go_library|go_binary|go_test|go_source", //...))')
    if sources is None:
        problems.append(f"tagged Go files: bazel query of Go rules' srcs fails: {error}")
        return
    held = {path_of(label) for label in sources}
    rows = {path for _, path, _ in STEP_TRANSITIVE_READS}
    found = set()
    for path in sorted(tracked()):
        if not path.endswith(".go") or path.endswith("_test.go") or path in held:
            continue
        if not re.search(r"^//(?:go:build[ \t]|[ \t]+\+build[ \t])", Path(path).read_text(), re.M):
            continue
        found.add(path)
        if not any(row_names(row, path) for row in rows) and path not in TAGGED_GO_EXEMPT:
            problems.append(f"{path}: has a build constraint and is in no Go rule's srcs, but no "
                            "STEP_TRANSITIVE_READS row or TAGGED_GO_EXEMPT entry names it")
    if not found:
        problems.append("tagged Go files: the search finds no tracked, tagged, non-test Go file in no Go rule's srcs, "
                        "so this check reads nothing")
    for path in sorted(set(TAGGED_GO_EXEMPT) - found):
        problems.append(f"{path}: TAGGED_GO_EXEMPT exempts it, and it is no tracked, tagged, non-test Go file in no "
                        "Go rule's srcs, so the entry exempts nothing")


# The target whose data holds what the models command reads: validate_test, which runs the command's
# validate over the whole manifest, and whose data, tests/models/BUILD.bazel's _MODELS_DATA, every
# model target of the formal-models configurations shares. The command's verb that prints, for each
# model of the manifest, the paths the command reads for it with their roles, runs from the
# repository's root as those targets build the command.
MODELS_STEPS = "//tests/models:validate_test"
MODELS_READS = ["go", "-C", "tools", "run", "./models/cmd/models", "reads"]

# The rule for each role the models command gives a path it reads
# (`tools/models/internal/manifest/reads.go#validationPaths`), keyed on the role alone. A Go
# workspace module and a Go replacement path, the directory a local replacement declares, are each
# held by their go.mod and their go.sum, each where git tracks it, and fail where git tracks
# neither: the command loads such a module through those two, and the rest of it is what
# `tools/models/internal/manifest/workspace.go#GoWorkspace` calls a copy and a selection too many.
# Every other role is held whole: a file itself, a directory every file git tracks under it. A Go
# replacement target, a path the walk found missing, is held whole too, so one always fails.
MODULE_FILES, WHOLE = "its go.mod and go.sum", "whole"
MODEL_READ_ROLES = {
    "model directory": WHOLE,
    "modelled code path": WHOLE,
    "fault patch": WHOLE,
    "fault patch target": WHOLE,
    "input path": WHOLE,
    "generator tool pin": WHOLE,
    "generator program": WHOLE,
    "Lean proofs file": WHOLE,
    "Lean axioms script path": WHOLE,
    "Go module file": WHOLE,
    "Go package directory": WHOLE,
    "Go workspace module": MODULE_FILES,
    "Go replacement path": MODULE_FILES,
    "Go replacement target": WHOLE,
}


def role_files(path, role, files):
    """The files of files, those git tracks, that the data must hold for a path the models command
    reads in role, by the rule MODEL_READ_ROLES gives the role; None for a role it gives none."""
    rule = MODEL_READ_ROLES.get(role)
    if rule is None:
        return None
    if rule == MODULE_FILES:
        return [name for name in (f"{path}/go.mod", f"{path}/go.sum") if name in files]
    prefix = path + "/"
    return [path] if path in files else sorted(name for name in files if row_names(prefix, name))


# role_files' answers, which step-transitive-reads holds it to: a path, its role, the files git
# tracks, the files the data must hold, and why.
ROLE_FILES_ROWS = [
    ("m", "Go workspace module", {"m/go.mod", "m/go.sum", "m/m.go"}, ["m/go.mod", "m/go.sum"],
     "a workspace module: its go.mod and go.sum, not the rest of it"),
    ("m", "Go workspace module", {"m/go.mod", "m/m.go"}, ["m/go.mod"],
     "a workspace module whose go.sum git does not track: its go.mod alone"),
    ("r", "Go replacement path", {"r/go.mod", "r/go.sum", "r/r.go"}, ["r/go.mod", "r/go.sum"],
     "a replacement path: its go.mod and go.sum, not the rest of it"),
    ("r", "Go replacement path", {"r/r.go"}, [],
     "a replacement path with neither file tracked: nothing to hold, which models_reads_held fails"),
    ("d", "model directory", {"d/a", "d/b/c", "d-x/e", "d.go"}, ["d/a", "d/b/c"],
     "a directory: every file under it, and no file of a sibling whose name starts the same"),
    ("d/a", "modelled code path", {"d/a", "d/b"}, ["d/a"], "a file: itself"),
    ("d", "no role the command gives", {"d/a"}, None, "a role with no rule: none"),
]


def models_reads_held():
    """Each path the models command reads for a model, as its verb reads prints them, is held by
    the data of MODELS_STEPS as role_files says for its role. A path with a role no rule names
    fails, and so does one where git tracks nothing the rule asks for, a verb that fails or prints
    no model, and a model with no path, so a broken read never holds the data to nothing."""
    command = " ".join(MODELS_READS)
    run = subprocess.run(MODELS_READS, capture_output=True, text=True)
    if run.returncode != 0:
        problems.append(f"{command} exits {run.returncode}: {(run.stderr.strip().splitlines() or ['no output'])[-1]}")
        return
    try:
        reads = json.loads(run.stdout)
    except ValueError as error:
        problems.append(f"{command} prints no JSON: {error}")
        return
    if not isinstance(reads, dict) or not reads:
        problems.append(f"{command} names no model, so nothing holds the data of {MODELS_STEPS} to what a model reads")
        return
    sources, error = query(f'kind("source file", deps(labels(data, {MODELS_STEPS})))')
    if sources is None:
        problems.append(f"{MODELS_STEPS}: bazel query of the source files of its data fails: {error}")
        return
    held = {path_of(label) for label in sources}
    files = tracked()
    for model, paths in sorted(reads.items()):
        if not isinstance(paths, list) or not paths:
            problems.append(f"model {model}: {command} names no path the command reads for it")
            continue
        for entry in paths:
            path, role = (entry.get("path"), entry.get("role")) if isinstance(entry, dict) else (None, None)
            if not isinstance(path, str) or not isinstance(role, str):
                problems.append(f"model {model}: {command} prints {entry!r}, which is no path with its role")
                continue
            want = role_files(path, role, files)
            if want is None:
                problems.append(f"model {model}: {path} has the role {role!r}, for which MODEL_READ_ROLES names "
                                "no rule: give the role its rule there")
                continue
            if not want:
                problems.append(f"model {model}: git tracks nothing at {path} ({role}) that the data could hold")
                continue
            missing = [name for name in want if name not in held]
            for name in missing[:5]:
                where = "" if name == path else f", for {path}"
                problems.append(f"model {model}: {name}{where} ({role}) is no source file of the data of "
                                f"{MODELS_STEPS}, and the models command reads it")
            if len(missing) > 5:
                problems.append(f"model {model}: and {len(missing) - 5} more files under {path} ({role}) are none")


def step_transitive_reads():
    """Each file a target's script or install reads beyond what its own lines name is a source file
    of the target. A path that ends in / is a directory the target reads whole: every file git
    tracks under it must be a source file of the target. row_names gives each of ROW_NAMES_ROWS its
    answer, role_files each of ROLE_FILES_ROWS its own, and the data of MODELS_STEPS holds what the
    models command reads (models_reads_held)."""
    for row, path, want, why in ROW_NAMES_ROWS:
        if row_names(row, path) != want:
            problems.append(f"row_names({row!r}, {path!r}) is {not want}, not {want}: {why}")
    for path, role, files, want, why in ROLE_FILES_ROWS:
        got = role_files(path, role, files)
        if got != want:
            problems.append(f"role_files({path!r}, {role!r}, {sorted(files)}) is {got}, not {want}: {why}")
    tagged_go_readers()
    models_reads_held()
    reached = step_closures()
    for target, path, why in STEP_TRANSITIVE_READS:
        if reached is not None:
            sources = reached[target]
        else:
            sources, error = query(f'kind("source file", deps({target}))')
            if sources is None:
                problems.append(f"{target}: bazel query of its sources fails: {error}")
                continue
        held = {path_of(label) for label in sources}
        if not path.endswith("/"):
            if path not in held:
                problems.append(f"{target}: {path} is no source file of it ({why})")
            continue
        under = sorted(name for name in tracked() if row_names(path, name))
        if not under:
            problems.append(f"{path}: git tracks no file there, so this row checks nothing ({why})")
        missing = [name for name in under if name not in held]
        for name in missing[:5]:
            problems.append(f"{target}: {name} is no source file of it ({why})")
        if len(missing) > 5:
            problems.append(f"{target}: and {len(missing) - 5} more files under {path} are none ({why})")


def ignored_directories_untracked():
    """No file git tracks is under a directory REPO.bazel's ignore_directories names: Bazel reads
    no file there, so no target can hold one and no target's key changes with it, and a test that
    reads it (spec-check guard's walk of scripts, api_repository_walk_test's of every tracked Go
    and TypeScript file) would be served a result its change should have run again. An entry is a
    glob pattern over directories, where ** matches any number of them."""
    entries = re.findall(r'^\s*"([^"]+)",', Path("REPO.bazel").read_text(), re.M)
    if not entries:
        problems.append("REPO.bazel: no ignore_directories entry read, so this case checks nothing")
    files = sorted(tracked())
    for entry in entries:
        pattern = re.compile(re.escape(entry).replace(r"\*\*/", "(?:[^/]+/)*").replace(r"\*", "[^/]*") + "/")
        under = [path for path in files if pattern.match(path)]
        for path in under[:5]:
            problems.append(f"REPO.bazel: ignore_directories names {entry}, and git tracks {path} there, so no "
                            "target holds it and a change to it reaches no target's key: take the entry out, and keep "
                            "Gazelle off a Go module there with a gazelle:exclude directive in //:BUILD.bazel")
        if len(under) > 5:
            problems.append(f"REPO.bazel: and {len(under) - 5} more files git tracks under {entry}")


CASES = {
    "configurations-match-targets": configurations_match_targets,
    "every-test-target-in-a-configuration": every_test_target_in_a_configuration,
    "lock-inputs": lock_inputs,
    "pin-inputs": pin_inputs,
    "step-transitive-reads": step_transitive_reads,
    "ignored-directories-untracked": ignored_directories_untracked,
}
for mode in modes:
    os.environ["CI_BAZEL_JOBS_CASE"] = mode
    started = monotonic()
    print(f"timing: case {mode} start", file=timing, flush=True)
    try:
        problems.clear()
        CASES[mode]()
        (out_dir / f"{mode}.out").write_text("\n".join(problems) + ("\n" if problems else ""))
        (out_dir / f"{mode}.status").write_text("1" if problems else "0")
    finally:
        print(f"timing: case {mode} elapsed={monotonic() - started:.3f}s", file=timing, flush=True)
PY

# bazel/tree_aggregates.py's nested(), imported and run over a scratch tree in which d holds a
# go.mod (the module whose directory the aggregate is for), d/n holds one (a module of its own
# below d), and d/a/b holds none: each row is a package and its answer.
read -r -d '' NESTED <<'PY' || true
import sys
import tempfile
from pathlib import Path

sys.path[:0] = ["bazel"]
from tree_aggregates import nested  # noqa: E402

ROWS = [
    ("d", False, "the directory itself, whose go.mod is its own module's"),
    ("d/a/b", False, "a package with no go.mod between it and the directory"),
    ("d/n", True, "a package that holds a go.mod of its own"),
    ("d/n/p", True, "a package below a go.mod under the directory"),
]
failed = False
with tempfile.TemporaryDirectory() as root:
    for directory in ("d/a/b", "d/n/p"):
        Path(root, directory).mkdir(parents=True)
    for module in ("d", "d/n"):
        Path(root, module, "go.mod").write_text("module example.com/m\n")
    for package, want, what in ROWS:
        got = nested(f"{root}/d", f"{root}/{package}")
        if got != want:
            print(f"bazel/tree_aggregates.py: nested(d, {package}) is {got}, not {want}: {what}")
            failed = True
sys.exit(1 if failed else 0)
PY

# tree_aggregates_complete: NESTED's rows, then bazel/tree-aggregates.sh --check; fails when either
# fails.
tree_aggregates_complete() {
  local status=0
  env PYTHONDONTWRITEBYTECODE=1 python3 -c "$NESTED" || status=1
  bazel/tree-aggregates.sh --check || status=1
  return "$status"
}

# run_case <case> <command…>: runs one case, prints what it found, and counts it.
run_case() {
  local name=$1 out status started
  shift
  local -x CI_BAZEL_JOBS_CASE=$name
  echo "case: $name"
  started=$(monotonic)
  echo "timing: case $name start" >&2
  set +e
  out=$("$@" 2>&1)
  status=$?
  set -e
  report_duration "case $name" "$started"
  if [ -n "$out" ]; then
    sed 's/^/    /' <<< "$out"
  fi
  check "$name" "$(is "$status" 0)"
}

cases=("$@")
if [ "${#cases[@]}" -eq 0 ]; then
  cases=(configurations-match-targets step-transitive-reads ignored-directories-untracked every-test-target-in-a-configuration every-test-file-in-a-target tree-aggregates-complete lock-inputs pin-inputs go-name-lists)
fi

py_cases=()
for name in "${cases[@]}"; do
  case "$name" in
    every-test-file-in-a-target | tree-aggregates-complete | go-name-lists) ;;
    step-transitive-reads | ignored-directories-untracked) ;&
    configurations-match-targets | every-test-target-in-a-configuration | lock-inputs | pin-inputs)
      py_cases+=("$name")
      ;;
    *)
      echo "unknown case: $name" >&2
      exit 2
      ;;
  esac
done

py_dir=$(mktemp -d)
trap 'rm -rf "$py_dir"' EXIT
# A separate pipe keeps timing live even when a reader captures both of Bazel's output streams.
# Keep one writer open until exit, then drain the reader before removing the scratch directory.
export CI_BAZEL_JOBS_TIMING_PIPE="$py_dir/timing"
mkfifo "$CI_BAZEL_JOBS_TIMING_PIPE"
cat "$CI_BAZEL_JOBS_TIMING_PIPE" >&2 &
timing_pid=$!
exec {timing_fd}>"$CI_BAZEL_JOBS_TIMING_PIPE"
trap 'exec {timing_fd}>&-; wait "$timing_pid" || true; rm -rf "$py_dir"' EXIT

# All helpers already honor BAZEL. This temporary wrapper times their calls without buffering or
# changing the real command's stdin, stdout or stderr, and without changing its cache options.
export CI_BAZEL_JOBS_REAL_BAZEL=$BAZEL
cat > "$py_dir/bazel" <<'PY'
#!/usr/bin/env python3
import os
import shlex
import signal
import subprocess
import sys
from pathlib import Path
from time import monotonic

command = [os.environ["CI_BAZEL_JOBS_REAL_BAZEL"], *sys.argv[1:]]
identity = f"bazel[{os.getpid()}] case={os.environ['CI_BAZEL_JOBS_CASE']}"
details = f"command={shlex.join(command)}"
for argument in sys.argv[1:]:
    if argument.startswith("--query_file="):
        details += f" query={Path(argument.split('=', 1)[1]).read_text().strip()!r}"
status = None
with open(os.environ["CI_BAZEL_JOBS_TIMING_PIPE"], "w", buffering=1) as timing:
    started = monotonic()
    print(f"timing: {identity} start {details}", file=timing, flush=True)
    try:
        status = subprocess.call(command)
    finally:
        print(f"timing: {identity} elapsed={monotonic() - started:.3f}s exit={status}", file=timing, flush=True)
if status < 0:
    if -status not in (signal.SIGKILL, signal.SIGSTOP):
        signal.signal(-status, signal.SIG_DFL)
    os.kill(os.getpid(), -status)
sys.exit(status)
PY
chmod +x "$py_dir/bazel"
export BAZEL="$py_dir/bazel"
report_duration startup "$harness_started"
py_err=""
if [ "${#py_cases[@]}" -gt 0 ]; then
  batch_started=$(monotonic)
  echo "timing: shared-python-batch start" >&2
  # All requested Python cases run in one process, sharing tracked files, configurations and
  # graph queries; PYTHONDONTWRITEBYTECODE leaves no __pycache__ in .github/scripts or bazel.
  py_err=$(env PYTHONDONTWRITEBYTECODE=1 python3 -u -c "$PROGRAM" "$py_dir" "${py_cases[@]}" 2>&1) || true
  report_duration shared-python-batch "$batch_started"
fi

for name in "${cases[@]}"; do
  case "$name" in
    every-test-file-in-a-target) run_case "$name" bazel/test-inventory.sh ;;
    tree-aggregates-complete) run_case "$name" tree_aggregates_complete ;;
    go-name-lists) run_case "$name" env PYTHONDONTWRITEBYTECODE=1 python3 .github/scripts/go_name_lists.py ;;
    step-transitive-reads | ignored-directories-untracked) ;&
    configurations-match-targets | every-test-target-in-a-configuration | lock-inputs | pin-inputs)
      echo "case: $name"
      if [ -f "$py_dir/$name.status" ]; then
        out=$(cat "$py_dir/$name.out")
        status=$(cat "$py_dir/$name.status")
      else
        out=$py_err
        status=1
      fi
      if [ -n "$out" ]; then
        sed 's/^/    /' <<< "$out"
      fi
      check "$name" "$(is "$status" 0)"
      ;;
  esac
done

report_duration total "$harness_started"
summary "ci-bazel-jobs: the configurations of the run's jobs and the inputs of their Bazel targets"
