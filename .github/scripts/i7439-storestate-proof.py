#!/usr/bin/env python3
"""Retain one unchanged Docker-fenced host wrapper at its exact comparison base."""

import argparse
import hashlib
import importlib.util
import json
import math
import os
from pathlib import Path, PurePosixPath
import platform
import runpy
import shutil
import subprocess
import sys
import tarfile
from urllib.parse import unquote, urlsplit
import zipfile

SOURCE = "6a0183455203069d558b678318b6fc2754664e59"
TREE = "50a036da5aa70e31b213a57bc68c013db5a42f24"
BASE = SOURCE
CANDIDATE = "6d288c5052f15dc81cd48636469f04c3a80a4173"
CANDIDATE_TREE = "a1577b13ba4d71a05f158bd8f8c4a2dd6294e04a"
ORIGINAL_RUN = "52000929366"
DECISION = "dispatch://INFRA-7439/comment/d31595a4-d576-442d-9b1e-cf1aa872c568"
BRANCH = "scratch/i7439-host-base-6a01"
WORKFLOW = ".github/workflows/i7439-storestate-proof.yaml"
HELPER = ".github/scripts/i7439-storestate-proof.py"
HOST = "//packages/envoy/infra/host:host_pulumilive_test"
SDK_CASE = "TestLiveGoConsumersCanUseTheSDK"
IMAGE_LOADER = "//packages/envoy/infra/host/heldportwrapper:heldport_loader_built_load"
IMAGE_TAGS = {IMAGE_LOADER: "legion-built/packages/envoy/infra/host/heldportwrapper:heldport_loader"}
WRAPPED = "//bazel/go/testdata/wrapped:"
AUDIT = "//packages/daemon/internal/agentsession/auditcontrols:"
E2E = "//packages/daemon/internal/agentsession/e2e:"
EXECUTOR = "//packages/daemon/internal/agentsession/executor:executor_test"
CONTROLS = {}
CASES = {HOST: [
    "TestConstructAcceptsASeedAsSeed", "TestConstructRefusesAPlainFieldFromAnotherResource",
    "TestConstructRefusesASeedInEveryInputButSeed", "TestConstructTakesNatsUrlsAndSeedFromAnotherResource",
    "TestConstructTakesUnknownNatsUrlsAndSeedUnderPreview", "TestListenerAdoptAliasesEachChildToItsRootLevelName",
    "TestListenerBlankSeedFailsTheRun", "TestListenerDefaultsReproduceTheDockerHostContainer",
    "TestListenerNameIsFreeWithoutAWatchdog", "TestListenerNatsUrlCoreRefusesFailsTheRun",
    "TestListenerNatsUrlThatWouldEscapeTheWatchdogHeredocFailsTheRun", "TestListenerNatsUrlsFromAnOutputResolveIntoTheSameEnvs",
    "TestListenerRefusesBeforeRegistering", "TestListenerRefusesInvalidInputs",
    "TestListenerRefusesMissingProvidersBeforeRegistering", "TestListenerRendersTheHostRoleOnlyForAHostUser",
    "TestListenerSeedIsAppendedAndMakesTheEnvsSecret", "TestListenerSenderMessageLimit", "TestListenerWaitForHealthy",
    "TestListenerWatchdogOnAnotherPortMovesOnlyItsTwoPortLines", "TestListenerWatchdogUsesTheConfiguredHostAndProvider",
    "TestLiveAdoptionPreviewsClean", "TestLiveGoConsumersCanUseTheSDK",
    "TestLiveListenerRunsAHealthyListenerWithTheExplicitProvider", "TestLiveSeedReachesNATS", "TestRefusalVerdict",
]}
TARGETS = [HOST]
CASE_CAPS = {HOST: {case: 60 if case == "TestListenerWatchdogUsesTheConfiguredHostAndProvider" else 900 for case in CASES[HOST]}}
DECLARATIONS = {HOST: {
    "rule_class": "sh_test",
    "tags": sorted(["image=@@" + IMAGE_LOADER, "no-remote-exec", "requires-docker", "requires-network",
                    "go-case-cap", "deadline:900", "x86_64", "cpu:2", "resources:memory:3900"]),
    "args": ["900", "$(rootpath //bazel/tools:with-tools.sh)", "$(rootpath :host_pulumilive_test_inner)", "-test.paniconexit0", "-test.v"],
    "size": "large", "timeout": "long", "deadline_seconds": [900], "shards": 1,
    "services": [], "target_compatible_with": [], "exec_compatible_with": [], "loaders": [IMAGE_LOADER],
    "report_kind": "go",
    "runner_requirements": ["external-input-review", "isolated-docker-cgroup-network-fence", "linux-sandbox"],
}}
FIXTURES = set()
SERVICES = set()
REPORT_TOOLS = ["//bazel/casecap:check", "//bazel/casecap/census:census"]
PREBUILD = [*TARGETS, *sorted(IMAGE_TAGS), *REPORT_TOOLS]
MINIMUM_CPUS = 2
MINIMUM_MEMORY_MB = 3900
MECHANISMS = (
    ".bazelrc", ".bazelversion", "MODULE.bazel", "MODULE.bazel.lock", "go.work", "go.work.sum", ".github/ci-tools.yaml",
    ".github/actions/setup-bazel", ".github/scripts/ci-tools.sh", ".github/scripts/ci-build-and-test.sh",
    ".github/scripts/ci-failed-targets.py", ".github/scripts/ci-oom-kills.sh", ".github/workflows/ci.yaml",
    "bazel/go", "bazel/sh", "bazel/tools", "bazel/images", "bazel/casecap", "bazel/bazel_patterns.py",
    "bazel/test-case-exceptions.tsv",
    "patches/rules_go-case-cap.patch", "bazel/patches", "bazel/change_base.bzl", "bazel/stage-change-base.py",
    "bazel/change-base.sh", "bazel/change-base-archive.sh", "packages/envoy/infra/host",
    "packages/envoy/infra/core", "packages/envoy/infra/internal", "packages/envoy/infra/go.mod",
    "packages/envoy/infra/go.sum", "packages/envoy/infra/cmd/pulumi-resource-envoy-infra",
    "packages/envoy/go.mod", "packages/envoy/go.sum",
)
TOOL_BINDINGS = {
    "go": "//bazel/tools:go",
    "pulumi": "//bazel/tools:pulumi",
    "docker-provider": "@pulumi_docker_linux_amd64//:plugin",
    "envoy-provider": "//packages/envoy/infra/cmd/pulumi-resource-envoy-infra:pulumi-resource-envoy-infra-live",
}

def require(condition, reason):
    if not condition:
        raise ValueError(reason)


def save(path, value):
    path.write_text(json.dumps(value, indent=2, sort_keys=True) + "\n", encoding="utf-8")


def load(path):
    return json.loads(path.read_text(encoding="utf-8"))


def digest(path):
    with path.open("rb") as stream:
        return hashlib.file_digest(stream, "sha256").hexdigest()


def label(value):
    return value[2:] if value.startswith("@@//") else value


def git(workspace, *arguments):
    return subprocess.check_output(["git", *arguments], cwd=workspace)


def guard(root, workspace, name):
    observed = {}
    for key, arguments in (
        ("head", ("rev-parse", "HEAD")), ("tree", ("rev-parse", "HEAD^{tree}")),
        ("status", ("status", "--porcelain=v1", "--untracked-files=all")), ("patch", ("diff", "--binary", "HEAD")),
    ):
        result = subprocess.run(["git", *arguments], cwd=workspace, capture_output=True, check=False)
        (root / f"source-{name}.{key}").write_bytes(result.stdout)
        (root / f"source-{name}.{key}.stderr").write_bytes(result.stderr)
        observed[key] = {"exit": result.returncode, "sha256": digest(root / f"source-{name}.{key}")}
    valid = all(row["exit"] == 0 for row in observed.values())
    valid = valid and (root / f"source-{name}.head").read_text().strip() == SOURCE
    valid = valid and (root / f"source-{name}.tree").read_text().strip() == TREE
    valid = valid and not (root / f"source-{name}.status").read_bytes() and not (root / f"source-{name}.patch").read_bytes()
    save(root / f"source-{name}.json", {"observed": observed, "clean_expected_source": valid})
    require(valid, f"Source identity or working files changed at {name}")


def source(root, workspace):
    root.mkdir(parents=True, exist_ok=True)
    for path, name in ((WORKFLOW, "recipe.yaml"), (HELPER, "proof.py")):
        shutil.copyfile(workspace / path, root / name)
    head = git(workspace, "rev-parse", "HEAD").decode().strip()
    parents = git(workspace, "show", "-s", "--format=%P", head).decode().split()
    head_tree = git(workspace, "rev-parse", head + "^{tree}").decode().strip()
    event = load(root / "push-event.json")
    identity = {
        "workflow_head": head, "workflow_tree": head_tree, "workflow_parents": parents,
        "source_sha": parents[0] if parents else None,
        "source_tree": git(workspace, "rev-parse", head + "^1^{tree}").decode().strip() if parents else None,
        "comparison_base": BASE,
    }
    save(root / "source-identity.json", identity)
    (root / "workflow-head.commit").write_bytes(git(workspace, "cat-file", "commit", head))
    (root / "head-status.txt").write_bytes(git(workspace, "status", "--porcelain=v1", "--untracked-files=all"))
    require(os.environ["GITHUB_EVENT_NAME"] == "push", "Only push events qualify")
    require(os.environ["GITHUB_RUN_ATTEMPT"] == "1", "A rerun of the hosted workflow does not qualify")
    require(os.environ["GITHUB_REF"] == event.get("ref") == "refs/heads/" + BRANCH, "The event does not name the isolated scratch branch")
    require(head == os.environ["GITHUB_SHA"] == os.environ["GITHUB_WORKFLOW_SHA"] == event.get("after") == event.get("head_commit", {}).get("id"), "Event, workflow and checkout heads differ")
    require(event.get("head_commit", {}).get("tree_id") == head_tree, "The push event tree differs from the checked workflow tree")
    require(event.get("repository", {}).get("full_name") == os.environ["GITHUB_REPOSITORY"], "The push event names another repository")
    require(os.environ["GITHUB_WORKFLOW_REF"] == os.environ["GITHUB_REPOSITORY"] + "/" + WORKFLOW + "@refs/heads/" + BRANCH, "The workflow reference is not the installed recipe on the scratch branch")
    require(parents == [SOURCE] and identity["source_tree"] == TREE, "The workflow must have exactly the pinned baseline as its sole parent")
    require(not (root / "head-status.txt").read_bytes(), "The workflow checkout is not clean")
    changes = git(workspace, "diff", "--name-status", "--no-renames", SOURCE, head).decode().splitlines()
    require(sorted(changes) == sorted(["A\t" + WORKFLOW, "A\t" + HELPER]), "The child must add only the two recipe paths")
    recipes = []
    for path, name in ((WORKFLOW, "recipe.yaml"), (HELPER, "proof.py")):
        entry = git(workspace, "ls-tree", head, "--", path).decode().strip()
        require(entry.startswith("100644 blob "), f"The recipe is not a regular 100644 blob: {path}")
        require(git(workspace, "show", head + ":" + path) == (root / name).read_bytes(), f"The retained recipe differs from the workflow commit: {path}")
        recipes.append({"path": path, "tree_entry": entry, "sha256": digest(root / name), "retained": name})
    save(root / "recipe-identities.json", recipes)
    (root / "source.commit").write_bytes(git(workspace, "cat-file", "commit", SOURCE))
    (root / "source-tree.txt").write_bytes(git(workspace, "ls-tree", "-r", "--full-tree", SOURCE))
    (root / "workflow-only.patch").write_bytes(git(workspace, "diff", "--binary", SOURCE, head))
    subprocess.run(["git", "checkout", "--detach", SOURCE], cwd=workspace, check=True)
    guard(root, workspace, "before-setup")
    with (root / "source-mechanisms.tar").open("wb") as archive:
        subprocess.run(["git", "archive", "--format=tar", SOURCE, *MECHANISMS], cwd=workspace, stdout=archive, check=True)
    (root / "targets.txt").write_text("\n".join(TARGETS) + "\n", encoding="utf-8")
    (root / "prebuild-targets.txt").write_text("\n".join(PREBUILD) + "\n", encoding="utf-8")
    save(root / "required-cases.json", CASES)
    save(root / "case-caps.json", CASE_CAPS)
    save(root / "consumer-declarations.json", DECLARATIONS)
    save(root / "control-contracts.json", CONTROLS)
    save(root / "support-labels.json", {"fixture_labels": [], "service_labels": sorted(SERVICES), "image_loaders": IMAGE_TAGS, "report_tools": REPORT_TOOLS})
    with Path(os.environ["GITHUB_ENV"]).open("a") as environment:
        environment.write(f"TESTED_SHA={SOURCE}\nLEGION_BASE_SHA={BASE}\n")
    (root / "setup-log.sh").write_text(
        'if [[ "${I7439_SETUP_LOG_ACTIVE:-}" != 1 ]]; then\n'
        '  export I7439_SETUP_LOG_ACTIVE=1\n'
        '  exec > >(tee -a "${PROOF_DIR:?}/setup-bazel.log") 2>&1\n'
        'fi\n', encoding="utf-8")
    print(f"Checked source {SOURCE}, tree {TREE}, sole parent of observed workflow {head}; exactly {len(TARGETS)} public wrappers.")


def native_modules(workspace):
    sys.dont_write_bytecode = True
    sys.path.insert(0, str(workspace / "bazel"))
    from bazel_patterns import RuleGraph
    from casecap.graph import env_of, route, runners_of
    from casecap.go_census import reference
    from casecap.stale import go_census_request
    return RuleGraph, env_of, route, runners_of, reference, go_census_request


def comparison(root, workspace):
    declarations = runpy.run_path(str(workspace / "bazel/stage-change-base.py"))["declarations"](workspace / "MODULE.bazel")
    dependencies = (root / "comparison-base-deps.labels").read_text().splitlines()
    snapshots, reachable, references = [], set(), []
    tokens = ("LEGION_BASE_SHA", "LEGION_BASE_SNAPSHOTS", "LEGION_BASE_REQUIRED", "stage-change-base")
    for name, declaration in declarations.items():
        path = root / "change-base" / (name + ".tar")
        with tarfile.open(path) as archive:
            manifest = json.load(archive.extractfile("snapshot.json"))
        require(manifest == {"commit": BASE, **declaration}, f"Wrong comparison-base snapshot: {name}")
        snapshots.append({"repository": name, "path": path.relative_to(root).as_posix(), "sha256": digest(path), "manifest": manifest})
    for dependency in dependencies:
        repository = dependency.partition("//")[0].rsplit("+", 1)[-1].lstrip("@")
        if repository in declarations or repository in ("testsleep_base", "moves_since_base", "pmdoc_base_proxy"):
            reachable.add(repository)
        normalized = label(dependency)
        if not normalized.startswith("//") or ":" not in normalized:
            continue
        package, name = normalized[2:].split(":", 1)
        path = workspace / package / name
        if path.suffix not in (".go", ".bzl", ".sh", ".py", ".ts", ".js", ".cjs", ".mjs"):
            continue
        if not path.is_file() or not path.resolve().is_relative_to(workspace):
            continue
        matches = [{"line": number, "text": line} for number, line in enumerate(path.read_text().splitlines(), 1) if any(token in line for token in tokens)]
        if matches:
            references.append({"label": dependency, "path": path.relative_to(workspace).as_posix(), "sha256": digest(path), "matches": matches})
    save(root / "comparison-base-trace.json", {
        "source_sha": SOURCE, "comparison_base": BASE, "dependency_labels_sha256": digest(root / "comparison-base-deps.labels"),
        "source_reference_trace_sha256": digest(root / "comparison-base-source-trace.txt"), "dependency_count": len(dependencies),
        "reachable_comparison_repositories": sorted(reachable), "input_source_references": references, "snapshots": snapshots,
        "boundary": "Unconfigured exact selected-target dependency labels and source references, not evidence that a case executes a reader. All MODULE change_base snapshots are staged before repository resolution.",
    })
    RuleGraph, env_of, route, runners_of, reference, go_census_request = native_modules(workspace)
    attrs = (*RuleGraph.ATTRIBUTES, "exec_compatible_with", "run_line", "message", "test_args")
    query = 'filter("^(@@)?//", deps(set(' + " ".join(TARGETS) + ")))"
    (root / "selected-declarations.query").write_text(query + "\n")
    with (root / "selected-declarations.jsonl").open("wb") as output, (root / "selected-declarations.stderr").open("wb") as error:
        subprocess.run(["bazel", "query", "--output=streamed_jsonproto", "--noproto:locations", "--proto:rule_inputs_and_outputs", "--proto:flatten_selects", "--proto:output_rule_attrs=" + ",".join(attrs), "--repo_env=LEGION_BASE_SHA=" + BASE, "--repo_env=LEGION_BASE_SNAPSHOTS=" + str(root / "change-base"), query], cwd=workspace, stdout=output, stderr=error, check=True)
    with (root / "selected-declarations.jsonl").open() as stream:
        graph = RuleGraph(line for line in stream if line.strip())
    requests, evidence = {}, {}
    for target, declaration in DECLARATIONS.items():
        require(target in graph.rules, f"Missing original declaration: {target}")
        require(graph.rules[target].kind == declaration["rule_class"], f"Original rule class changed: {target}")
        for field in ("tags", "args", "target_compatible_with", "exec_compatible_with"):
            actual = list(graph.rules[target].attrs.get(field, {}).get("stringListValue", ())) if field == "exec_compatible_with" else list(graph.values(target, field))
            require((sorted(actual) if field != "args" else actual) == (sorted(declaration[field]) if field != "args" else declaration[field]), f"Original {field} declaration changed: {target}")
        for field in ("size", "timeout"):
            require(graph.values(target, field) == (declaration[field],), f"Original {field} changed: {target}")
        shard_count = graph.rules[target].attrs.get("shard_count", {}).get("intValue", -1)
        require(shard_count in (-1, 0, 1), f"Unexpected original shard count: {target}")
        launch = target
        if target in CONTROLS:
            contract = CONTROLS[target]
            for field in ("run_line", "message"):
                require(graph.rules[target].attrs.get(field, {}).get("stringValue") == contract[field], f"Original control {field} changed: {target}")
            require(graph.values(target, "test") == (contract["test"],), f"Original mutant target changed: {target}")
            case = contract["run_line"].removeprefix("=== RUN   ")
            require(graph.rules[target].attrs.get("test_args", {}).get("stringListValue") == ["-test.run=^" + case + "$", "-test.v", "-test.count=1"], f"Original mutant case filter changed: {target}")
            launch = contract["test"]
        chain = route(graph, launch)
        services = sorted({label(value) for node in chain for value in graph.values(node, "services")})
        expected_services = ["//bazel/postgres:server"] if target in CONTROLS else declaration["services"]
        require(services == expected_services, f"Original test-owned services changed: {target}")
        environments = {key: value for node in chain for key, value in env_of(graph, node).items()}
        loader = reference(launch, environments.get("LEGION_TEST_IMAGES", "").replace("@@//", "//"))
        require(loader is not None and label(loader) in declaration["loaders"], f"Missing exact declared image loader: {target}")
        require(set(declaration["loaders"]) <= {label(value) for value in graph.deps([target])}, f"Image loader is not a bound input: {target}")
        require(environments.get("TESTCONTAINERS_RYUK_DISABLED") == "true", f"The original wrapper no longer disables the undeclared reaper image: {target}")
        image_tag = IMAGE_TAGS[declaration["loaders"][0]]
        require(image_tag in environments.values(), f"The declared loader's configured tag is absent: {target}")
        native = runners_of(graph, launch, chain)
        require(native == [("go", "LEGION_CASE_CAP")], f"Unknown original native report kind: {target}: {native}")
        cap = environments.get("LEGION_CASE_CAPS")
        require(cap is not None, f"Missing original case caps: {target}")
        cap_label = None if cap == "default" else reference(launch, cap.replace("@@//", "//"))
        cap_path = "default" if cap == "default" else label(cap_label or "").removeprefix("//").replace(":", "/", 1)
        require(cap_path == "default" or (workspace / cap_path).is_file(), f"Unavailable original cap fragment: {target}")
        if target not in CONTROLS and cap_path != "default":
            fragment = (workspace / cap_path).read_text().splitlines()
            expected = {json.dumps([case], separators=(",", ":")) + "\t" + str(seconds) for case, seconds in CASE_CAPS[target].items() if seconds != 60}
            require(len(fragment) == len(expected) and set(fragment) == expected, f"The original case-cap fragment differs from its declared cases: {target}")
        evidence[target] = {"launch": launch, "route": chain, "services": services, "loaders": declaration["loaders"], "image_tag": image_tag, "caps": cap_path, "report_kind": declaration["report_kind"], "shards": 1}
        if target not in CONTROLS:
            request = go_census_request(graph, workspace, target)
            require(request and request["Shards"] == 1, f"Missing original Go source census or unexpected shard partition: {target}")
            requests[target] = request
    save(root / "loader-declaration-evidence.json", evidence)
    save(root / "native-census-requests.json", requests)
    save(root / "declaration-binding.json", {"source": SOURCE, "graph_sha256": digest(root / "selected-declarations.jsonl"), "loaders_sha256": digest(root / "loader-declaration-evidence.json"), "census_requests_sha256": digest(root / "native-census-requests.json")})
    print(f"Retained exact declarations and native census requests for {len(TARGETS)} wrappers; {len(snapshots)} comparison snapshots.")


def resources(root, workspace):
    guard(root, workspace, "after-setup")
    require(os.environ.get("CI") == os.environ.get("GITHUB_ACTIONS") == "true", "CI=true and GITHUB_ACTIONS=true are required")
    require(platform.system() == "Linux" and platform.machine() == "x86_64", "The declared x86_64 targets require a native Linux x86_64 runner")
    settings = (root / "test-docker.settings").read_text().splitlines()
    expected_host = "unix://" + str(Path(os.environ["RUNNER_TEMP"]) / "legion-test-docker/docker.sock")
    cgroup = Path("/proc/self/cgroup").read_text()
    relatives = [line[3:] for line in cgroup.splitlines() if line.startswith("0::")]
    require(len(relatives) == 1 and ".." not in PurePosixPath(relatives[0]).parts, "The runner must expose one cgroup-v2 membership")
    expected_net = relatives[0] + "/legion-test-net/tests"
    host, net = os.environ.get("LEGION_TEST_DOCKER_HOST"), os.environ.get("LEGION_TEST_NET_CGROUP")
    require(host == expected_host and net == expected_net, "Missing or changed isolated Docker endpoint or fenced test cgroup; host Docker is forbidden")
    require(sorted(settings) == sorted(["LEGION_TEST_DOCKER_HOST=" + host, "LEGION_TEST_NET_CGROUP=" + net]), "The original Docker start output is missing or ambiguous")
    require(Path(expected_host.removeprefix("unix://")).is_socket(), "The isolated Docker endpoint is not a socket")
    procs = Path("/sys/fs/cgroup" + net) / "cgroup.procs"
    require(Path("/sys/fs/cgroup/cgroup.controllers").is_file() and procs.is_file() and os.access(procs, os.W_OK), "The declared fenced cgroup path is not writable cgroup v2")
    before = (root / "setup-unfenced.bazelrc").read_bytes()
    approved = f"build --sandbox_writable_path=/sys/fs/cgroup{net}\n".encode()
    installed = (Path.home() / ".bazelrc").read_bytes()
    require(installed == before + approved, "The fence must add only its declared writable cgroup path to setup-bazel's configuration")
    require(b"build --sandbox_block_path=/run/docker.sock\n" in before and b"build --spawn_strategy=worker,linux-sandbox,local\n" in before, "The original host socket block or strict sandbox strategy is absent")
    shutil.copyfile(Path.home() / ".bazelrc", root / "setup.bazelrc")
    save(root / "docker-fence.json", {"host": host, "cgroup": net, "writable_path": str(procs.parent), "ci": os.environ["CI"], "github_actions": os.environ["GITHUB_ACTIONS"], "settings_sha256": digest(root / "test-docker.settings"), "setup_sha256": digest(root / "setup.bazelrc"), "unfenced_sha256": digest(root / "setup-unfenced.bazelrc"), "boundary": "Original CI start output and static runner prerequisites only. The unchanged original host wrapper must still execute; this packet selects no separate canary wrapper and grants no pass for the SDK failure."})
    meminfo = Path("/proc/meminfo").read_text()
    (root / "runner-meminfo.txt").write_text(meminfo)
    (root / "runner-cgroup.txt").write_text(cgroup)
    affinity = sorted(os.sched_getaffinity(0))
    memory = int(next(line.split()[1] for line in meminfo.splitlines() if line.startswith("MemTotal:"))) * 1024
    cpus, limits = len(affinity), []
    directory = Path("/sys/fs/cgroup") / relatives[0].lstrip("/")
    while True:
        row = {"path": str(directory)}
        for name in ("cpu.max", "memory.max"):
            path = directory / name
            if path.is_file():
                row[name] = path.read_text().strip()
        if "cpu.max" in row:
            quota, period = row["cpu.max"].split()
            if quota != "max":
                cpus = min(cpus, math.floor(int(quota) / int(period)))
        if row.get("memory.max", "max") != "max":
            memory = min(memory, int(row["memory.max"]))
        limits.append(row)
        if directory == Path("/sys/fs/cgroup"):
            break
        directory = directory.parent
    memory_mb = memory // (2 * 1024 * 1024)
    budget_ok = cpus >= MINIMUM_CPUS and memory_mb >= MINIMUM_MEMORY_MB
    save(root / "runner-resources.json", {"runner_os": os.environ.get("RUNNER_OS"), "runner_arch": os.environ.get("RUNNER_ARCH"), "runner_name": os.environ.get("RUNNER_NAME"), "native_system": platform.system(), "native_machine": platform.machine(), "cpu_affinity": affinity, "cgroup_limits": limits, "available_memory_bytes": memory, "bazel_jobs": cpus, "bazel_cpu": cpus, "bazel_memory_mb": memory_mb, "memory_fraction": "1/2", "local_test_jobs": 1, "minimum_consumer_cpu": MINIMUM_CPUS, "minimum_consumer_memory_mb": MINIMUM_MEMORY_MB, "budget_satisfies_reservations": budget_ok})
    require(budget_ok, f"Actual runner budget {cpus} CPU / {memory_mb} MiB cannot satisfy the unchanged CPU {MINIMUM_CPUS} / memory {MINIMUM_MEMORY_MB} reservations")
    with Path(os.environ["GITHUB_ENV"]).open("a") as environment:
        environment.write(f"BAZEL_CPUS={cpus}\nBAZEL_MEMORY_MB={memory_mb}\n")
    print(f"Actual Bazel budget: {cpus} CPU(s), {memory_mb} MiB; declared maxima CPU {MINIMUM_CPUS} / memory {MINIMUM_MEMORY_MB}; one test at a time. Runtime and disk sufficiency are not forecast.")


def native_tools(root, workspace):
    guard(root, workspace, "after-prebuild")
    execution_root = Path((root / "prebuild/execution-root.path").read_text().strip())
    require(execution_root.is_absolute() and execution_root.is_dir(), "Missing original Bazel execution root")
    tools = {}
    for name in ("casecap-check", "casecap-census"):
        lines = (root / "prebuild" / (name + ".path")).read_text().splitlines()
        require(len(lines) == 1, f"Missing unique original native report tool: {name}")
        path = execution_root / lines[0]
        require(path.is_file() and os.access(path, os.X_OK), f"Original native report tool is unavailable: {name}")
        retained = root / "native-tools" / name
        retained.parent.mkdir(exist_ok=True)
        shutil.copy2(path, retained)
        require(os.access(retained, os.X_OK) and digest(retained) == digest(path), f"Native tool copy differs: {name}")
        tools[name] = {"path": lines[0], "sha256": digest(path), "retained": retained.relative_to(root).as_posix()}
    save(root / "native-tool-identities.json", tools)
    path = execution_root / (root / "prebuild/casecap-census.path").read_text().strip()
    requests = load(root / "native-census-requests.json")
    result = subprocess.run([str(path)], input="".join(json.dumps(requests[target]) + "\n" for target in CASES), capture_output=True, text=True, cwd=workspace, check=False)
    (root / "prebuild/native-census.stdout").write_text(result.stdout)
    (root / "prebuild/native-census.stderr").write_text(result.stderr)
    (root / "prebuild/native-census.exit").write_text(str(result.returncode) + "\n")
    require(result.returncode == 0, "The repository's original Go source census failed")
    lines = result.stdout.splitlines()
    require(len(lines) == len(CASES), "The original Go census omitted a selected wrapper")
    observed = {}
    for target, line in zip(CASES, lines, strict=True):
        cases = json.loads(line)
        require(isinstance(cases, list) and len(cases) == len(set(cases)) and set(cases) == set(CASES[target]), f"The original source census differs from the complete required cases: {target}")
        observed[target] = cases
    save(root / "native-source-census.json", observed)
    print(f"Original source census binds {sum(map(len, observed.values()))} Go cases in {len(observed)} wrappers; all 26 host cases keep their original target-local caps.")


def record(root, workspace, phase):
    out = root / phase
    out.mkdir(parents=True, exist_ok=True)
    environment = dict(os.environ, BEP_DIR=str(out))
    run_id = "/".join(os.environ[key] for key in ("GITHUB_REPOSITORY", "GITHUB_RUN_ID", "GITHUB_RUN_ATTEMPT", "GITHUB_JOB"))
    result = subprocess.run(["bash", str(workspace / ".github/scripts/ci-build-and-test.sh"), "record", "github-actions", run_id + "/" + phase], cwd=workspace, env=environment, check=False)
    (out / "result-reader.exit").write_text(str(result.returncode) + "\n")
    state = Path(os.environ["RUNNER_TEMP"]) / "ci-build-and-test"
    if state.is_dir():
        destination = out / "bazel-state"
        destination.mkdir(exist_ok=True)
        for path in state.iterdir():
            if path.is_file():
                shutil.copyfile(path, destination / path.name)
    before = Path(os.environ["RUNNER_TEMP"]) / "oom-kills-before"
    if before.is_file():
        shutil.copyfile(before, out / "oom-kills-before")
        with (out / "oom-kills.json").open("wb") as report:
            subprocess.run(["bash", str(workspace / ".github/scripts/ci-oom-kills.sh"), str(before)], cwd=workspace, stdout=report, check=False)
    return result.returncode


def collect(root, workspace, phase=None):
    errors, outputs, copied, xml_index, actions, configured, completed, results, summaries = [], [], {}, {}, [], [], [], [], []
    target_roots = {}
    if phase != "prebuild":
        retained = root / "prebuild-collection.json"
        if retained.is_file():
            prebuild = load(retained)
            errors.extend(prebuild["errors"])
            outputs.extend(prebuild["outputs"])
            copied.update((row["path"], row) for row in prebuild["manifest"])
            actions.extend(prebuild["actions"])
            configured.extend(prebuild["configured"])
            completed.extend(prebuild["completed"])
            results.extend(prebuild["results"])
            summaries.extend(prebuild["summaries"])
        else:
            errors.append("Missing immediate prebuild artifact collection")

    def copy_once(source_path, destination):
        source_path = source_path.resolve()
        key = str(destination.relative_to(root))
        if key in copied:
            require(copied[key]["source"] == str(source_path), f"Two sources claim artifact {key}")
            return copied[key]
        destination.parent.mkdir(parents=True, exist_ok=True)
        with source_path.open("rb") as incoming, destination.open("xb") as outgoing:
            shutil.copyfileobj(incoming, outgoing)
        row = {"source": str(source_path), "path": key, "sha256": digest(destination), "bytes": destination.stat().st_size}
        copied[key] = row
        return row

    logs_file = root / "testlogs-path"
    if phase != "prebuild" and logs_file.is_file():
        base = Path(logs_file.read_text().strip())
        for target in TARGETS:
            directory = (base / target[2:].replace(":", "/")).resolve()
            target_roots[target] = directory
            if not directory.is_dir():
                continue
            for parent, directories, files in os.walk(directory, followlinks=False):
                for name in directories:
                    if (Path(parent) / name).is_symlink():
                        errors.append(f"Uncollected directory symlink in exact testlogs: {Path(parent) / name}")
                for name in files:
                    path = Path(parent) / name
                    try:
                        require(path.resolve().is_relative_to(directory), f"Artifact leaves exact testlogs: {path}")
                        copy_once(path, root / "test/testlogs" / target[2:].replace(":", "/") / path.relative_to(directory))
                    except (OSError, ValueError) as error:
                        errors.append(str(error))
    for phase in (("prebuild",) if phase == "prebuild" else ("test",)):
        bep = root / phase / "bep.json"
        if not bep.is_file():
            bep = root / phase / "build.json"
        if not bep.is_file():
            errors.append(f"Missing {phase} BEP")
            continue
        with bep.open(encoding="utf-8") as stream:
            for number, line in enumerate(stream, 1):
                try:
                    event = json.loads(line)
                    configured_id = event.get("id", {}).get("targetConfigured")
                    if configured_id:
                        configured.append({"phase": phase, "label": label(configured_id.get("label", "")), "identity": configured_id, "configured": event.get("configured", {})})
                    completed_id = event.get("id", {}).get("targetCompleted")
                    if completed_id:
                        completed.append({"phase": phase, "label": label(completed_id.get("label", "")), "identity": completed_id, "completed": event.get("completed", {})})
                    summary_id = event.get("id", {}).get("testSummary")
                    if summary_id:
                        summaries.append({"phase": phase, "label": label(summary_id.get("label", "")), "identity": summary_id, "summary": event.get("testSummary", {})})
                    action = event.get("action", {})
                    if action.get("type") == "ClickHouseState":
                        owner = event.get("id", {}).get("actionCompleted", {}).get("label") or action.get("label", "")
                        actions.append({"phase": phase, "label": label(owner), "id": event.get("id"), "action": action})
                        for name in ("stdout", "stderr"):
                            output = action.get(name, {})
                            uri = output.get("uri")
                            if not uri:
                                continue
                            try:
                                location = urlsplit(uri)
                                require(location.scheme == "file" and not location.netloc, f"Expected a local fixture action log, received {uri!r}")
                                path = Path(unquote(location.path))
                                row = copy_once(path, root / phase / "fixture-logs" / hashlib.sha256(uri.encode()).hexdigest() / name)
                                outputs.append({**row, "phase": phase, "label": label(owner), "uri": uri, "name": name})
                            except (OSError, ValueError) as error:
                                errors.append(f"{phase} {label(owner)} {name}: {error}")
                    result_id = event.get("id", {}).get("testResult")
                    if not result_id:
                        continue
                    target = label(result_id.get("label", ""))
                    results.append({"phase": phase, "label": target, "identity": result_id, "result": event.get("testResult", {})})
                    for output in event.get("testResult", {}).get("testActionOutput", []):
                        uri = output.get("uri", "")
                        location = urlsplit(uri)
                        require(location.scheme == "file" and not location.netloc, f"Expected a local executed artifact, received {uri!r}")
                        path = Path(unquote(location.path)).resolve()
                        directory = target_roots.get(target)
                        require(directory is not None and path.is_relative_to(directory) and path.is_file(), f"Artifact unavailable beneath {target}'s exact testlogs: {uri}")
                        row = copy_once(path, root / "test/testlogs" / target[2:].replace(":", "/") / path.relative_to(directory))
                        outputs.append({**row, "phase": phase, "label": target, "identity": result_id, "uri": uri, "name": output.get("name")})
                        if output.get("name") == "test.xml":
                            require(uri not in xml_index or xml_index[uri] == row["path"], "Ambiguous XML URI")
                            xml_index[uri] = row["path"]
                except (OSError, ValueError, TypeError, AttributeError) as error:
                    errors.append(f"{phase} BEP line {number}: {error}")
    if phase == "prebuild":
        save(root / "prebuild-collection.json", {"errors": errors, "outputs": outputs, "manifest": list(copied.values()), "actions": actions, "configured": configured, "completed": completed, "results": results, "summaries": summaries})
        (root / "prebuild/collection.exit").write_text(str(int(bool(errors))) + "\n")
        for error in errors:
            print(error, file=sys.stderr)
        print(f"Immediately retained {len(copied)} available prebuild fixture logs and {len(actions)} action events.")
        return int(bool(errors))
    (root / "test").mkdir(exist_ok=True)
    save(root / "test/test-xml-index.json", {uri: str(Path(path).relative_to("test")) for uri, path in xml_index.items()})
    save(root / "collected-outputs.json", outputs)
    save(root / "artifact-manifest.json", sorted(copied.values(), key=lambda row: row["path"]))
    save(root / "fixture-actions.json", actions)
    save(root / "configured-test-targets.json", configured)
    save(root / "completed-targets.json", completed)
    save(root / "raw-test-results.json", results)
    save(root / "raw-test-summaries.json", summaries)
    save(root / "collection-errors.json", errors)
    try:
        guard(root, workspace, "after-test")
    except (OSError, ValueError, subprocess.CalledProcessError) as error:
        errors.append(str(error))
        save(root / "collection-errors.json", errors)
    for error in errors:
        print(error, file=sys.stderr)
    print(f"Retained {len(copied)} raw files and {len(outputs)} advertised outputs from {len(TARGETS)} exact testlog directories.")
    return int(bool(errors))


def case_records(root, target):
    directory = root / "test/testlogs" / target[2:].replace(":", "/")
    records = {}
    for path in directory.rglob("go-*.jsonl"):
        if path.parent.name == "casecap":
            name = "casecap/" + path.name
            require(name not in records, f"Repeated native case-cap record: {target}")
            records[name] = (path, path.read_bytes())
    for path in directory.rglob("outputs.zip"):
        with zipfile.ZipFile(path) as archive:
            names = archive.namelist()
            require(len(names) == len(set(names)), f"Repeated undeclared-output ZIP member: {target}")
            for name in names:
                member = PurePosixPath(name)
                if member.parent.as_posix() != "casecap" or not member.match("go-*.jsonl"):
                    continue
                data = archive.read(name)
                if name in records:
                    require(records[name][1] == data, "ZIP and raw native case-cap records differ")
                else:
                    destination = root / "native-reports" / target[2:].replace(":", "/") / member
                    destination.parent.mkdir(parents=True, exist_ok=True)
                    destination.write_bytes(data)
                    records[name] = (destination, data)
    require(len(records) == 1, f"{target} lacks a unique original public-wrapper native Go case-cap record")
    return next(iter(records.values()))


def qualify(root, workspace):
    save(root / "qualification-status.json", {"qualified": False, "valid_execution": False, "runtime_pass": False, "inherited_failure_match": False, "reason": "No complete source-bound baseline execution has been classified."})
    guard(root, workspace, "before-qualification")
    identity, event, run = load(root / "source-identity.json"), load(root / "push-event.json"), load(root / "run-identity.json")
    require(identity["source_sha"] == SOURCE and identity["source_tree"] == TREE and identity["workflow_parents"] == [SOURCE] and identity["comparison_base"] == BASE, "Wrong first-parent baseline")
    require(identity["workflow_head"] == event["after"] == event["head_commit"]["id"] == run["push_head"] == run["workflow_sha"] == os.environ["GITHUB_SHA"], "Workflow head identities differ")
    require(identity["workflow_tree"] == event["head_commit"]["tree_id"], "Workflow tree identities differ")
    require(event["ref"] == run["ref"] == "refs/heads/" + BRANCH and run["event"] == "push", "The event is not the scratch push")
    require(run["attempt"] == os.environ["GITHUB_RUN_ATTEMPT"] == "1", "Hosted reruns do not qualify")
    for name, expected in (("required-cases.json", CASES), ("case-caps.json", CASE_CAPS), ("consumer-declarations.json", DECLARATIONS), ("control-contracts.json", CONTROLS), ("support-labels.json", {"fixture_labels": [], "service_labels": sorted(SERVICES), "image_loaders": IMAGE_TAGS, "report_tools": REPORT_TOOLS})):
        require(load(root / name) == expected, f"Original declaration changed: {name}")
    require((root / "targets.txt").read_text().splitlines() == TARGETS and (root / "prebuild-targets.txt").read_text().splitlines() == PREBUILD, "Original selected labels or single prebuild inputs changed")
    require((Path.home() / ".bazelrc").read_bytes() == (root / "setup.bazelrc").read_bytes(), "The approved fenced Bazel configuration changed")
    fence = load(root / "docker-fence.json")
    expected_host = "unix://" + str(Path(os.environ["RUNNER_TEMP"]) / "legion-test-docker/docker.sock")
    require(fence.get("host") == expected_host == os.environ.get("LEGION_TEST_DOCKER_HOST") and fence.get("cgroup") == os.environ.get("LEGION_TEST_NET_CGROUP") and bool(fence.get("cgroup")), "Missing isolated endpoint or fenced cgroup; host Docker is forbidden")
    require(fence.get("writable_path") == "/sys/fs/cgroup" + fence["cgroup"] and fence.get("ci") == fence.get("github_actions") == os.environ.get("CI") == os.environ.get("GITHUB_ACTIONS") == "true", "Missing declared writable fence path or CI environment")
    cgroups = (root / "runner-cgroup.txt").read_text().splitlines()
    memberships = [line[3:] for line in cgroups if line.startswith("0::")]
    require(len(memberships) == 1 and fence["cgroup"] == memberships[0] + "/legion-test-net/tests", "The retained runner membership names another fenced cgroup")
    require(sorted((root / "test-docker.settings").read_text().splitlines()) == sorted(["LEGION_TEST_DOCKER_HOST=" + fence["host"], "LEGION_TEST_NET_CGROUP=" + fence["cgroup"]]), "The original Docker start settings no longer name the exact endpoint and fence")
    for field, name in (("settings_sha256", "test-docker.settings"), ("setup_sha256", "setup.bazelrc"), ("unfenced_sha256", "setup-unfenced.bazelrc")):
        require(fence.get(field) == digest(root / name), "Changed Docker fence configuration evidence")
    require((root / "setup.bazelrc").read_bytes() == (root / "setup-unfenced.bazelrc").read_bytes() + f"build --sandbox_writable_path={fence['writable_path']}\n".encode(), "The fence added an undeclared writable path")
    for name in ("daemon.json", "containerd.toml", "containerd.log", "dockerd.log"):
        require((root / "docker-setup" / name).is_file(), f"Missing retained original Docker setup output: {name}")
    for name in ("test-docker-start.exit", "test-docker-stop.exit", "native-tools.exit"):
        require((root / name).read_text().strip() == "0", f"Missing successful setup, native report tools or always-cleanup: {name}")
    resources_data = load(root / "runner-resources.json")
    require(resources_data.get("budget_satisfies_reservations") is True and resources_data.get("bazel_cpu", 0) >= MINIMUM_CPUS and resources_data.get("bazel_memory_mb", 0) >= MINIMUM_MEMORY_MB and resources_data.get("local_test_jobs") == 1 and resources_data.get("native_system") == "Linux" and resources_data.get("native_machine") == "x86_64", "Actual runner budget or native architecture cannot satisfy unchanged reservations")
    require(load(root / "collection-errors.json") == [], "Raw artifact collection recorded errors")
    require((root / "comparison-base.exit").read_text().strip() == "0", "Comparison-base staging or tracing failed")
    base_trace = load(root / "comparison-base-trace.json")
    require(base_trace.get("source_sha") == SOURCE and base_trace.get("comparison_base") == BASE and base_trace.get("dependency_labels_sha256") == digest(root / "comparison-base-deps.labels") and base_trace.get("source_reference_trace_sha256") == digest(root / "comparison-base-source-trace.txt"), "Comparison-base trace changed")
    for snapshot in base_trace["snapshots"]:
        require(digest(root / snapshot["path"]) == snapshot["sha256"] and snapshot["manifest"]["commit"] == BASE, "A staged comparison-base snapshot changed")
    for name in ("collection.exit", "result-reader-tee.exit", "collection-tee.exit", "native-census.exit"):
        require((root / "prebuild" / name).read_text().strip() == "0", f"Prebuild evidence failed: {name}")
    for name in ("before-setup", "after-setup", "before-prebuild", "after-prebuild", "before-test", "after-test"):
        require(load(root / f"source-{name}.json")["clean_expected_source"] is True and (root / f"source-{name}.head").read_text().strip() == SOURCE and (root / f"source-{name}.tree").read_text().strip() == TREE and not (root / f"source-{name}.status").read_bytes() and not (root / f"source-{name}.patch").read_bytes(), f"Missing clean source guard: {name}")
    recipes = load(root / "recipe-identities.json")
    require(len(recipes) == 2 and {(row["path"], row["retained"]) for row in recipes} == {(WORKFLOW, "recipe.yaml"), (HELPER, "proof.py")}, "Missing or repeated recipe identity")
    for recipe in recipes:
        path = root / recipe["retained"]
        require(digest(path) == recipe["sha256"] and path.read_bytes() == git(workspace, "show", identity["workflow_head"] + ":" + recipe["path"]), "Recipe identity changed")
    binding = load(root / "declaration-binding.json")
    require(binding.get("source") == SOURCE and binding.get("graph_sha256") == digest(root / "selected-declarations.jsonl") and binding.get("loaders_sha256") == digest(root / "loader-declaration-evidence.json") and binding.get("census_requests_sha256") == digest(root / "native-census-requests.json"), "Missing or changed original loader/census declarations")
    loader_evidence = load(root / "loader-declaration-evidence.json")
    census = load(root / "native-source-census.json")
    require(set(loader_evidence) == set(TARGETS) and set(census) == set(CASES) and all(set(census[target]) == set(CASES[target]) and len(census[target]) == len(CASES[target]) for target in CASES), "The original native census is incomplete")
    execution_root = Path((root / "prebuild/execution-root.path").read_text().strip())
    tool_identities = load(root / "native-tool-identities.json")
    require(set(tool_identities) == {"casecap-check", "casecap-census"} and execution_root.is_absolute(), "Missing original native report tool identities")
    for name, row in tool_identities.items():
        require((root / "prebuild" / (name + ".path")).read_text().strip() == row["path"] and digest(execution_root / row["path"]) == row["sha256"] == digest(root / row["retained"]), "The original native report tool changed")
    return classify_execution(root, workspace, identity, fence, base_trace, loader_evidence, tool_identities)

def classify_execution(root, workspace, identity, fence, base_trace, loader_evidence, tool_identities):
    import collections
    import re
    import xml.etree.ElementTree as ET

    run_id = "/".join(os.environ[key] for key in ("GITHUB_REPOSITORY", "GITHUB_RUN_ID", "GITHUB_RUN_ATTEMPT", "GITHUB_JOB"))
    records = {}
    for phase, command in (("prebuild", "build"), ("test", "test")):
        out = root / phase
        data = load(out / "ci-failed-targets.json")
        require(data.get("version") == 1 and data.get("producer") == "github-actions" and data.get("run_id") == run_id + "/" + phase, f"Wrong {phase} producer or run")
        require(data.get("head_sha") == SOURCE == os.environ["TESTED_SHA"] and data.get("base_sha") == BASE, f"Wrong {phase} source")
        expected_exits = (0,) if phase == "prebuild" else (0, 3)
        require(data.get("command") == command and data.get("termination") == "exited" and data.get("exit_code") in expected_exits and data.get("event_file") == "complete", f"{phase} did not exit with complete original BEP evidence")
        require(not data.get("unjudged_targets"), f"{phase} has unjudged targets")
        if phase == "prebuild":
            require(not data.get("failed_targets"), "The narrow prebuild failed")
        for name in ("phase.exit", "process.exit", f"bazel-state/{command}.exit"):
            require((out / name).read_text().strip() == str(data["exit_code"]), f"Independent exit disagrees: {phase}/{name}")
        for name in ("log-tee.exit", "result-reader.exit"):
            require((out / name).read_text().strip() == "0", f"Evidence collection failed: {phase}/{name}")
        for name in ("bazel.log", f"{command}-exec.binpb.zst"):
            require((out / name).is_file() and (out / name).stat().st_size > 0, f"Missing full log: {phase}/{name}")
        records[phase] = data
    require(load(root / "fixture-actions.json") == [], "An undeclared ClickHouseState fixture action ran")
    completed = load(root / "completed-targets.json")
    for target in PREBUILD:
        rows = [row for row in completed if row["phase"] == "prebuild" and row["label"] == target and not row["identity"].get("aspect")]
        require(len(rows) == 1 and rows[0]["completed"].get("success") is True and rows[0]["identity"].get("configuration", {}).get("id"), f"Missing successful exact prebuild: {target}")
    configured = load(root / "configured-test-targets.json")
    for phase in ("prebuild", "test"):
        rows = [row for row in configured if row["phase"] == phase and row["label"] == HOST]
        require(len(rows) == 1 and set(rows[0]["configured"].get("tag", [])) == set(DECLARATIONS[HOST]["tags"]) and rows[0]["configured"].get("testSize") == "LARGE", f"Original configured host declaration changed: {phase}")
    test_completions = [row for row in completed if row["phase"] == "test" and row["label"] == HOST and not row["identity"].get("aspect")]
    require(len(test_completions) == 1 and test_completions[0]["completed"].get("success") is True and int(test_completions[0]["completed"].get("testTimeoutSeconds", 0)) == 900, "Original host build or 900-second outer cap changed")
    raw_results, raw_summaries = load(root / "raw-test-results.json"), load(root / "raw-test-summaries.json")
    require(len(raw_results) == len(raw_summaries) == 1 and raw_results[0]["label"] == raw_summaries[0]["label"] == HOST and raw_results[0]["phase"] == raw_summaries[0]["phase"] == "test", "Expected exactly one original host wrapper execution and no other wrapper")
    raw, raw_summary = raw_results[0], raw_summaries[0]
    result, coordinate = raw["result"], raw["identity"]
    verdict = result.get("status")
    require(verdict in ("PASSED", "FAILED") and tuple(coordinate.get(key) for key in ("run", "shard", "attempt")) == (1, 1, 1) and coordinate.get("configuration", {}).get("id"), "The original host execution was absent, retried or not a terminal pass/failure")
    info = result.get("executionInfo", {})
    require(not result.get("cachedLocally") and not info.get("cachedRemotely") and info.get("strategy") == "linux-sandbox" and info.get("exitCode", 0) == (0 if verdict == "PASSED" else 1), "The wrapper did not execute uncached under the original linux-sandbox strategy")
    require(raw_summary["summary"].get("overallStatus") == verdict and not raw_summary["summary"].get("totalNumCached"), "Raw summary differs, is flaky or is cached")
    summaries, attempts = records["test"].get("test_summaries", []), records["test"].get("test_attempts", [])
    require(records["test"].get("tests_judged") == len(summaries) == len(attempts) == 1, "The original reader did not judge exactly the one wrapper")
    attempt, summary = attempts[0], summaries[0]
    configuration = coordinate["configuration"]["id"]
    require(attempt.get("label") == summary.get("label") == HOST and attempt.get("configuration") == summary.get("configuration") == configuration == raw_summary["identity"].get("configuration", {}).get("id"), "Original configuration identities differ")
    require(tuple(attempt.get(key) for key in ("run", "shard", "attempt")) == (1, 1, 1) and attempt.get("cached") is False and attempt.get("status") == summary.get("status") == verdict, "Reader status, attempt or cache evidence differs")
    require(records["test"]["exit_code"] == (0 if verdict == "PASSED" else 3), "Bazel exit does not match actual target verdict")
    outputs, manifest = load(root / "collected-outputs.json"), load(root / "artifact-manifest.json")
    manifest_paths = {row["path"] for row in manifest}
    require(len(manifest_paths) == len(manifest) and all(row["path"] in manifest_paths for row in outputs), "Advertised raw output is not retained exactly once")
    for row in manifest:
        require(digest(root / row["path"]) == row["sha256"], f"Retained raw artifact changed: {row['path']}")
    reports = {}
    for name in ("test.xml", "test.log"):
        matches = [row for row in outputs if row["phase"] == "test" and row["label"] == HOST and row["name"] == name and row["uri"] == attempt.get("outputs", {}).get(name) and row.get("identity") == coordinate]
        require(len(matches) == 1, f"Missing exact original {name}")
        reports[name] = root / matches[0]["path"]
    require((root / "test" / attempt["xml_path"]).resolve() == reports["test.xml"].resolve(), "Original reader indexed another XML report")
    xml_root = ET.parse(reports["test.xml"]).getroot()
    xml_cases = list(xml_root.iter("testcase"))
    xml_names = [node.get("name", "") for node in xml_cases]
    require(xml_names and len(xml_names) == len(set(xml_names)) and {name.split("/", 1)[0] for name in xml_names} == set(CASES[HOST]), "The complete unchanged host XML census is absent or duplicated")
    signals = [(node.get("name"), child.tag, child.text or "") for node in xml_cases for child in node if child.tag in ("failure", "error", "skipped", "flakyFailure", "flakyError", "rerunFailure", "rerunError")]
    require(not any(tag == "skipped" for _, tag, _ in signals), "Any skipped host case disqualifies this matched-base control")
    log = reports["test.log"].read_text()
    image = loader_evidence[HOST]
    require(image["loaders"] == [IMAGE_LOADER] and image["image_tag"] == IMAGE_TAGS[IMAGE_LOADER] and image["shards"] == 1 and image["report_kind"] == "go", "Original declared image, report kind or partition changed")
    require(log.splitlines().count("Loaded image: " + IMAGE_TAGS[IMAGE_LOADER]) == 1, "The original image loader did not actually load the declared image")
    case_path, case_data = case_records(root, HOST)
    rows = [json.loads(line) for line in case_data.decode("utf-8").splitlines()]
    footer = bool(rows and rows[-1] == {"complete": True})
    case_rows = rows[:-1] if footer else rows
    names = [row.get("case") for row in case_rows]
    require(len(names) == len(set(names)) == len(CASES[HOST]) and set(names) == set(CASES[HOST]), "Original native host census is missing, repeated or truncated")
    for row in case_rows:
        require(set(row) in ({"case", "status", "seconds"}, {"case", "status", "seconds", "wait"}) and row["status"] in ("pass", "fail"), "Malformed or skipped original native case")
        seconds, wait = row["seconds"], row.get("wait", 0)
        require(isinstance(seconds, (int, float)) and not isinstance(seconds, bool) and isinstance(wait, (int, float)) and not isinstance(wait, bool) and math.isfinite(seconds) and math.isfinite(wait) and 0 <= wait <= seconds and seconds - wait <= CASE_CAPS[HOST][row["case"]], "Original target-local case cap was exceeded or malformed")
    caps = image["caps"]
    checker = root / tool_identities["casecap-check"]["retained"]
    native = subprocess.run([str(checker), "--runner", "go", "--target", HOST, "--caps", str(workspace / caps), "--records", str(case_path)], cwd=workspace, capture_output=True, text=True, check=False)
    destination = root / "native-checks" / HOST[2:].replace(":", "/")
    destination.mkdir(parents=True, exist_ok=True)
    (destination / "stdout").write_text(native.stdout)
    (destination / "stderr").write_text(native.stderr)
    (destination / "exit").write_text(str(native.returncode) + "\n")
    tool_before, tool_after = load(root / "tool-evidence-before-test.json"), load(root / "tool-evidence-after-test.json")
    require(tool_before["files"] == tool_after["files"] and tool_before["proxy"] == tool_after["proxy"], "Declared tool or file-proxy bytes changed during the original test")
    require(tool_after.get("actual_image", {}).get("Id"), "The actual isolated-Docker image identity was not retained")
    terminals = re.findall(r"^\x16?--- (PASS|FAIL|SKIP): ([^ /]+) \([0-9.]+s\)$", log, re.MULTILINE)
    require(collections.Counter(name for _, name in terminals) == collections.Counter(CASES[HOST]), "Original Go log lacks a unique terminal for every host case")
    require({name: status.lower() for status, name in terminals} == {row["case"]: row["status"] for row in case_rows}, "Log terminals differ from native case records")
    all_passed = verdict == "PASSED"
    sdk_failure = [(name, tag) for name, tag, _ in signals] == [(SDK_CASE, "failure")]
    failure_text = "\n".join(text for name, tag, text in signals if name == SDK_CASE and tag == "failure")
    signature = re.compile(r"github\.com/kr/text@v0\.2\.0 requires\s+github\.com/creack/pty@v1\.1\.9: reading file://[^\s]*go_module_proxy/proxy/github\.com/creack/pty/@v/v1\.1\.9\.mod: no such file or directory")
    expected_failure = bool(not all_passed and sdk_failure and signature.search(failure_text) is not None
        and "pulumi package add " in failure_text and "`go mod tidy` failed to install dependencies: exit status 1" in failure_text
        and all(row["status"] == ("fail" if row["case"] == SDK_CASE else "pass") for row in case_rows)
        and tool_after["proxy"]["missing_mod_exists"] is False)
    if all_passed:
        require(not signals and footer and native.returncode == 0 and all(row["status"] == "pass" for row in case_rows) and attempt.get("case_evidence") == "reported_cases" and not attempt.get("case_signals") and not records["test"].get("failed_targets"), "Passing status lacks original complete native all-pass evidence")
        environment = dict(os.environ, GO_TEST_WRAP_TESTV="1", TEST_TARGET=HOST, XML_OUTPUT_FILE=str(reports["test.xml"]))
        subprocess.run(["bash", str(workspace / "bazel/go/required-cases-check.sh"), "--name", "i7439-host-base", "--cases", str(root / "required-cases.json"), "--", str(reports["test.log"])], cwd=workspace, env=environment, check=True)
    else:
        require(not footer and native.returncode == 2 and native.stdout == "" and native.stderr.strip().endswith(": missing completion footer") and native.stderr.count("\n") == 1, "Failed-wrapper native checker must retain only its original missing-completion-footer refusal")
        require(attempt.get("case_evidence") == "case_failure" and attempt.get("case_signals"), "Original reader did not identify an actual case failure")
        require({signal.get("name", "").split("/", 1)[0] for signal in attempt["case_signals"] if signal.get("kind") in ("failure", "error")} == {row["case"] for row in case_rows if row["status"] == "fail"}, "Reader failures differ from actual native case failures")
        if expected_failure:
            require(attempt["case_signals"] == [{"classname": "host", "kind": "failure", "name": SDK_CASE}], "The inherited signature is not the sole actual reader failure")
        failures = records["test"].get("failed_targets", [])
        require(len(failures) == 1 and failures[0].get("label") == HOST and failures[0].get("kind") == "test_failure" and failures[0].get("status") == "FAILED", "The failed target was a setup, build or unknown failure")
    guard(root, workspace, "after-proof")
    require((Path.home() / ".bazelrc").read_bytes() == (root / "setup.bazelrc").read_bytes(), "Approved fenced Bazel configuration changed after proof")
    disposition = "baseline-runtime-pass-no-inherited-match" if all_passed else "same-sdk-proxy-failure" if expected_failure else "different-failure-no-inherited-match"
    proof = {
        **identity, "run_id": run_id, "run": os.environ["GITHUB_RUN_ID"], "decision": DECISION,
        "valid_execution": True, "runtime_pass": all_passed, "inherited_failure_match": expected_failure,
        "candidate": {"source": CANDIDATE, "tree": CANDIDATE_TREE, "run": ORIGINAL_RUN, "raw_verdicts": {"PASSED": 16, "FAILED": 1}},
        "disposition": disposition, "label": HOST, "original_outer_cap_seconds": 900, "native_cases": case_rows,
        "native_completion_footer": footer, "native_checker_exit": native.returncode,
        "native_checker_stderr": native.stderr, "native_checker_accepted_as_pass": all_passed,
        "xml": reports["test.xml"].relative_to(root).as_posix(), "log": reports["test.log"].relative_to(root).as_posix(),
        "case_record": case_path.relative_to(root).as_posix(), "same_way_assertion": failure_text if expected_failure else None,
        "fence": fence, "comparison_base_trace": base_trace,
        "boundary": "A source-bound terminal failed execution is not a native cap-check pass. The unchanged converter intentionally emits no completion footer on binary failure; its exact refusal is retained. Every original case must have a unique terminal native record within its unchanged local cap and matching XML/log evidence. Only the actual sole SDK failure with the exact file-proxy chain matches the candidate. No candidate wrapper, skip, missing tool, setup or different failure is waived.",
    }
    save(root / "baseline-classification.json", proof)
    save(root / "qualification-status.json", {"qualified": all_passed, "valid_execution": True, "runtime_pass": all_passed, "inherited_failure_match": expected_failure, "disposition": disposition, "original_candidate_pass": False})
    print(json.dumps({key: proof[key] for key in ("run_id", "valid_execution", "runtime_pass", "inherited_failure_match", "disposition")}, sort_keys=True))
    return 0 if all_passed else 1


def tool_evidence(root, workspace, phase):
    execution_root = Path((root / "prebuild/execution-root.path").read_text().strip())
    flags = ["--config=ci", "--repo_env=LEGION_BASE_SHA=" + BASE,
             "--repo_env=LEGION_BASE_SNAPSHOTS=" + str(root / "change-base")]
    directory = root / "tool-evidence" / phase
    directory.mkdir(parents=True, exist_ok=True)
    output_base = subprocess.run(["bazel", "info", *flags, "output_base"], cwd=workspace, capture_output=True, text=True, check=False)
    (directory / "output-base.stdout").write_text(output_base.stdout)
    (directory / "output-base.stderr").write_text(output_base.stderr)
    (directory / "output-base.exit").write_text(str(output_base.returncode) + "\n")
    require(output_base.returncode == 0 and Path(output_base.stdout.strip()).is_absolute(), "Missing actual Bazel output base")
    output_base_path = Path(output_base.stdout.strip())
    files = {}
    bindings = {**TOOL_BINDINGS, "go-proxy": "@go_module_proxy//:proxy"}
    resolved = {}
    for name, target in bindings.items():
        command = ["bazel", "cquery", *flags, "--output=files", target]
        result = subprocess.run(command, cwd=workspace, capture_output=True, text=True, check=False)
        (directory / (name + ".query.json")).write_text(json.dumps(command) + "\n")
        (directory / (name + ".stdout")).write_text(result.stdout)
        (directory / (name + ".stderr")).write_text(result.stderr)
        (directory / (name + ".exit")).write_text(str(result.returncode) + "\n")
        paths = result.stdout.splitlines()
        require(result.returncode == 0 and len(paths) == 1, f"Expected one actual declared tool artifact: {name}")
        relative = PurePosixPath(paths[0])
        require(not relative.is_absolute() and ".." not in relative.parts, f"Unexpected declared tool output path: {paths[0]}")
        path = (output_base_path if relative.parts[0] == "external" else execution_root) / paths[0]
        resolved[name] = path
        if name == "go-proxy":
            require(path.is_dir(), "The actual declared file proxy is absent")
            continue
        require(path.is_file() and os.access(path, os.X_OK), f"Declared real executable is absent: {name}")
        files[name] = {"label": target, "path": paths[0], "sha256": digest(path), "bytes": path.stat().st_size}
    pulumi_helpers = sorted(path for path in resolved["pulumi"].parent.glob("pulumi-*") if path.is_file())
    require(pulumi_helpers, "The declared Pulumi CLI has no actual language/provider helpers")
    for path in pulumi_helpers:
        require(os.access(path, os.X_OK), f"Declared Pulumi helper is not executable: {path.name}")
        files["pulumi-helper:" + path.name] = {"path": str(path), "sha256": digest(path), "bytes": path.stat().st_size}
    for name in ("docker", "dockerd", "containerd", "iptables", "ip6tables"):
        found = shutil.which(name)
        require(found is not None, f"Original isolated Docker lifecycle tool is absent: {name}")
        path = Path(found).resolve()
        files["system:" + name] = {"path": str(path), "sha256": digest(path), "bytes": path.stat().st_size}
    proxy = resolved["go-proxy"]
    wanted = proxy / "github.com/creack/pty/@v/v1.1.9.mod"
    metadata = {"label": "@go_module_proxy//:proxy", "path": str(proxy.relative_to(execution_root)),
                "missing_mod_path": "github.com/creack/pty/@v/v1.1.9.mod", "missing_mod_exists": wanted.exists()}
    if wanted.is_file():
        metadata["mod_sha256"] = digest(wanted)
    text_mod = proxy / "github.com/kr/text/@v/v0.2.0.mod"
    require(text_mod.is_file(), "The actual kr/text v0.2.0 module metadata is missing")
    metadata["kr_text_mod_sha256"] = digest(text_mod)
    shutil.copyfile(text_mod, directory / "kr-text-v0.2.0.mod")
    aggregate = hashlib.sha256()
    count, total = 0, 0
    with (directory / "go-proxy-files.jsonl").open("w") as manifest:
        for parent, directories, names in os.walk(proxy, followlinks=False):
            directories.sort()
            for name in sorted(names):
                path = Path(parent) / name
                require(path.is_file() and not path.is_symlink(), "Unexpected non-regular file in actual proxy")
                row = {"path": path.relative_to(proxy).as_posix(), "sha256": digest(path), "bytes": path.stat().st_size}
                line = json.dumps(row, sort_keys=True, separators=(",", ":")) + "\n"
                manifest.write(line)
                aggregate.update(line.encode())
                count += 1
                total += row["bytes"]
    metadata.update({"manifest_sha256": aggregate.hexdigest(), "file_count": count, "total_bytes": total})
    host = os.environ.get("LEGION_TEST_DOCKER_HOST", "")
    require(host == "unix://" + str(Path(os.environ["RUNNER_TEMP"]) / "legion-test-docker/docker.sock"), "Only the original isolated Docker endpoint may supply image evidence")
    commands = {
        "go-version": [str(resolved["go"]), "version"],
        "pulumi-version": [str(resolved["pulumi"]), "version"],
        "docker-version": ["docker", "--host", host, "version", "--format", "{{json .}}"],
    }
    for name, command in commands.items():
        result = subprocess.run(command, cwd=workspace, capture_output=True, text=True, check=False)
        (directory / (name + ".command.json")).write_text(json.dumps(command) + "\n")
        (directory / (name + ".stdout")).write_text(result.stdout)
        (directory / (name + ".stderr")).write_text(result.stderr)
        (directory / (name + ".exit")).write_text(str(result.returncode) + "\n")
        require(result.returncode == 0 and result.stdout.strip(), f"Actual tool version could not be read: {name}")
    image = None
    if phase == "after-test":
        command = ["docker", "--host", host, "image", "inspect", IMAGE_TAGS[IMAGE_LOADER]]
        result = subprocess.run(command, cwd=workspace, capture_output=True, text=True, check=False)
        (directory / "image-inspect.command.json").write_text(json.dumps(command) + "\n")
        (directory / "image-inspect.stdout").write_text(result.stdout)
        (directory / "image-inspect.stderr").write_text(result.stderr)
        (directory / "image-inspect.exit").write_text(str(result.returncode) + "\n")
        require(result.returncode == 0, "The original loader did not leave its actual declared image in isolated Docker")
        images = json.loads(result.stdout)
        require(len(images) == 1 and images[0].get("Id") and IMAGE_TAGS[IMAGE_LOADER] in images[0].get("RepoTags", []), "Ambiguous actual declared Docker image")
        image = images[0]
    save(root / ("tool-evidence-" + phase + ".json"), {"source": SOURCE, "phase": phase, "files": files, "proxy": metadata, "actual_image": image})
    print(f"Retained {phase} identities for the declared tools, actual file proxy and isolated Docker; no tool or proxy input was changed.")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("action", choices=("source", "comparison", "resources", "native-tools", "guard", "record", "collect", "qualify", "tool-evidence"))
    parser.add_argument("name", nargs="?")
    parser.add_argument("--root", type=Path, default=os.environ.get("PROOF_DIR"))
    parser.add_argument("--workspace", type=Path, default=os.environ.get("GITHUB_WORKSPACE"))
    args = parser.parse_args()
    require(args.root is not None and args.workspace is not None, "Set PROOF_DIR and GITHUB_WORKSPACE, or pass their path options")
    root, workspace = args.root.resolve(), args.workspace.resolve()
    if args.action == "guard":
        require(args.name in ("before-prebuild", "before-test", "after-proof"), "Unknown source guard")
        guard(root, workspace, args.name)
        return 0
    if args.action == "record":
        require(args.name in ("prebuild", "test"), "Choose prebuild or test result recording")
        return record(root, workspace, args.name)
    if args.action == "collect":
        require(args.name in (None, "prebuild"), "Choose immediate prebuild or post-test artifact collection")
        return collect(root, workspace, args.name)
    if args.action == "tool-evidence":
        require(args.name in ("before-test", "after-test"), "Choose before-test or after-test tool evidence")
        return tool_evidence(root, workspace, args.name)
    require(args.name is None, "This action takes no phase or guard name")
    return globals()[args.action.replace("-", "_")](root, workspace) or 0


if __name__ == "__main__":
    try:
        sys.exit(main())
    except (OSError, ValueError, KeyError, TypeError, AttributeError, zipfile.BadZipFile, subprocess.CalledProcessError) as error:
        print(f"i7439-docker-fence: {error}", file=sys.stderr)
        sys.exit(1)
