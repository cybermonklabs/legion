#!/usr/bin/env python3
"""Bind, retain and qualify two unchanged shell wrappers on the approved hosted venue."""

import argparse
from collections import Counter
import hashlib
import json
import math
import os
from pathlib import Path
import platform
import re
import shutil
import subprocess
import sys
import tarfile
import types
from urllib.parse import unquote, urlsplit

sys.dont_write_bytecode = True
SOURCE = "6d288c5052f15dc81cd48636469f04c3a80a4173"
TREE = "a1577b13ba4d71a05f158bd8f8c4a2dd6294e04a"
BASE = "6a0183455203069d558b678318b6fc2754664e59"
BRANCH = "scratch/i7439-unzip-two-6d28-v2"
WORKFLOW = ".github/workflows/i7439-unzip-two-proof.yaml"
HELPER = ".github/scripts/i7439-unzip-two-proof.py"
PREFIX = "//scripts/e2e/lib:"
TARGETS = [PREFIX + "daemon_go_job_script_runner_steps_test", PREFIX + "daemon_go_job_script_runner_stops_test"]
PREBUILD = TARGETS
SYSTEM_PATH = "/usr/bin:/bin"
CI_SYSTEM_PATH = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
ORIGINAL = {"run": "20261226T201118Z-6a0183455203-77ae", "archive_sha256": "434f67e154e4cf76bbce54a114cdb098dbb095497d0ec330d10211c43fc99b0c", "labels": TARGETS, "raw_state": "test-failed", "unconditional_all_passed": False, "steps_missing_unzip": "observed", "stops_same_cause": "inference until the corrected unchanged wrapper executes"}
PINNED_BLOBS = {
    ".bazelrc": "44f4179474d3425ef52a6da4537d2c9373c95d59",
    ".bazelversion": "e5c15102d9b926f8a95030fdc7574ed3bdd0b467",
    ".bun-version": "1c99cf0e80935dc79a726b43fb1a9de36e07ad46",
    ".github/actions/setup-bazel/action.yml": "112b5386f9fe833e80d0c3568f0109effb58a65c",
    ".github/actions/setup-bazel/cache-access.py": "eb05aa80b64b624d893d3d8dfc01bb0b9059055e",
    ".github/actions/setup-bazel/downloader.cfg": "03243ed893fe540456772b4014627922871404b5",
    ".github/actions/setup-bazel/go-matcher.json": "2742faa9d204b480baa2b6902c6e06ae4477ef0b",
    ".github/actions/setup-bazel/go-version.sh": "38dcb3ad5a2982bb31d3c5e6dab675670c9c2158",
    ".github/actions/setup-bazel/home-rc.sh": "35df30c4a701a486b53101578c03aad73df62369",
    ".github/actions/setup-bazel/host-go.sh": "ec8291bd7d71b20de3a98798a498f7d2fdd9a219",
    ".github/actions/setup-bazel/remote-cache.sh": "607f886589913aef14f2a5a7e885dd4f24318abd",
    ".github/actions/setup-bazel/sandbox-rc.sh": "12fe979d41999c242c7caacb575375157aca9b68",
    ".github/actions/setup-bazel/sandbox.bazelrc": "79e2977616f83bca5db0a4c7265e3973c85224eb",
    ".github/ci-tools.yaml": "4d679d3bb59085c07633721e5d1e2f1d12ea3b4d",
    ".github/scripts/ci-build-and-test.sh": "6cd56984270703fe7435e7ff63ff85dc2734a706",
    ".github/scripts/ci-failed-targets.py": "e9503df0d8be874513377111821a36cea04b004d",
    ".github/scripts/ci-oom-kills.sh": "aab166e5b91e1f7536033d7c5b118965ace0813f",
    ".github/scripts/ci-tools.sh": "102d4e43e4f2a44407b85bd83d4d20d8565036d9",
    "MODULE.bazel": "ad0934a3b39cd6e24ec025ba63ca7737638871f1",
    "MODULE.bazel.lock": "c47723412f7cb8669d171fd9c2f2c12f832aded6",
    "bazel/bazel_patterns.py": "6e5e99aa353f482553b36e7108e2d09382ced318",
    "bazel/casecap/graph.py": "d6ad15e0cefbee8eaf787f84d93ac1e7464a12f7",
    "bazel/sh/defs.bzl": "466994e0cddb8362f602b5f29fa25d97659a0796",
    "bazel/sh/harness.sh": "193380ff3cd6107b8f1c0b4dd141b06c30205444",
    "bazel/sh/platform-identity.sh": "e2c81636b827668165a80370c5ff548d6d20b122",
    "bazel/sh/test-path.sh": "75120032284090819a64c9ca2c64be161777b3bf",
    "bazel/stage-change-base.py": "c7e308b2eb2f9e3759efa7565796f51e2375ba32",
    "bazel/tools/defs.bzl": "333485b51096a9cb7c80b56b5777da99e882762c",
    "bazel/tools/with-tools.sh": "2cc8f946eac08b1800e204c6d5216f8505b3d08b",
    "scripts/e2e/daemon-go-job.sh": "5ca8d6e38ddbd36b6c1a927e5cb93f655998753a",
    "scripts/e2e/daemon-go-job.yaml": "d891ce4149353349e9c558e0415af7e159243a04",
    "scripts/e2e/lib/BUILD.bazel": "5b09a220b774b72556b4576afd3fc872ef58aece",
    "scripts/e2e/lib/daemon-go-events.jq": "12c6aa9eb8fab114aff26a7e711912105cf78bad",
    "scripts/e2e/lib/daemon-go-job-bazel.py": "443466fbb4ab6f7c82fb831f54d4578dfcabc922",
    "scripts/e2e/lib/daemon-go-job-fakes.sh": "8c6ba9c15a89e1b57133e1417a5114d24bc2b31f",
    "scripts/e2e/lib/daemon-go-job-run.sh": "039d11f908b554f12e21868d611e1ce5eafbd97a",
    "scripts/e2e/lib/daemon-go-job-runner-fakes.sh": "6bdef99836052da6d0cd8d442feb8d3a91bcf850",
    "scripts/e2e/lib/daemon-go-job-script-runner-steps.test.sh": "fafc79ceb94d19dcf2ec174fdea23d3dd3fbec51",
    "scripts/e2e/lib/daemon-go-job-script-runner-stops.test.sh": "deee8234a245d6b7a0633fe733df8a19fa82923c",
    "scripts/e2e/lib/pinned-toolchain.sh": "292054d51a55f5738122c90a260475952199dccd",
    "scripts/e2e/lib/report-port.sh": "bcab6fb92b6ebcac31a36562dd6b5de53a0857e2",
}
STEPS_ASSERTIONS = [
    "the runner, a script step with a build, then a Go step: it finishes",
    "the runner: the script step runs as a script and passes",
    "the runner: the script reads the server built from the named commit",
    "the runner: the script runs on a database of its own",
    "the runner: run.json names the built commit and its SHA-256",
    "the runner: run.json's SHA-256 is the built binary's",
    "the runner: Bun installs the tree before the step",
    "the runner: run.json records the Go archive's SHA-256 it checked",
    "the runner: the Go step after the script step reports each of its tests",
    "the runner: run.json keys the Go step's CI-only test by that step",
    "the runner: run.json records each step, in order",
    "the runner: run.json records a database skip check for each step",
    "--env: the script step's environment holds the caller's value",
    "--env: the Go step's environment holds the caller's value",
    "--env: the fixture preparation for the steps reads the caller's value",
    "--env: the Job's bootstrap, here its bun install, does not",
    "the runner sets names in a script step",
    "the runner sets names in a Go step",
    "the runner, a script step whose script exits 0 having reported no case: the Job fails",
    "the runner, a script step that reported no case: its log in the bucket names the case it did not report",
    "the runner, a script step that reported no case: its error log in the bucket names it too",
    "the runner, a script step that reported no case: no step reports a result",
    "the runner, a script step that reported no case: no later step runs and no run.json is written",
]
STOPS_ASSERTIONS = [
    f"{label}: {suffix}"
    for label in ("a Go download that does not match ARG GO_SHA256", "a Bun download the bun-linux-x64 row does not verify")
    for suffix in ("the runner stops", "the script does not run", "no step reports")
] + ["the same script step on the tree that pins what it downloads: it runs"]
ASSERTIONS = dict(zip(TARGETS, (STEPS_ASSERTIONS, STOPS_ASSERTIONS), strict=True))
GUARDS = ("before-setup", "after-unzip", "after-setup", "before-prebuild", "after-prebuild", "before-test", "after-test", "before-teardown", "after-teardown")


def require(condition, reason):
    if not condition:
        raise ValueError(reason)


def save(path, value):
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(value, indent=2, sort_keys=True) + "\n")


def load(path):
    return json.loads(path.read_text())


def digest(path):
    with path.open("rb") as stream:
        return hashlib.file_digest(stream, "sha256").hexdigest()


def blob_digest(data):
    return hashlib.sha1(f"blob {len(data)}\0".encode() + data).hexdigest()


def git(workspace, *args):
    return subprocess.check_output(["git", *args], cwd=workspace)


def normalize(value):
    if value.startswith("@@//"):
        return value[2:]
    if value.startswith("@@"):
        repository, rest = value[2:].split("//", 1)
        return "@" + repository.rsplit("+", 1)[-1] + "//" + rest
    return value


def check_selection(values):
    require(values == TARGETS, "The exact two original public labels are required, once each and in order")


def check_binding(identity, event, run, changes):
    require(identity["source_sha"] == SOURCE and identity["source_tree"] == TREE and identity["comparison_base"] == BASE and identity["workflow_parents"] == [SOURCE], "Wrong pinned first-parent source/tree/base")
    head = identity["workflow_head"]
    require(re.fullmatch("[a-f0-9]{40}", head) and head != SOURCE, "Missing distinct hosted workflow child identity")
    require(head == event.get("after") == event.get("head_commit", {}).get("id") == run.get("push_head") == run.get("workflow_sha"), "Push, workflow and checkout heads differ")
    require(identity["workflow_tree"] == event.get("head_commit", {}).get("tree_id"), "Workflow child tree differs")
    require(event.get("ref") == run.get("ref") == "refs/heads/" + BRANCH and run.get("event") == "push" and run.get("attempt") == "1", "Only the exact scratch push's first hosted attempt qualifies")
    require(event.get("repository", {}).get("full_name") == run.get("repository") and run.get("workflow") == run["repository"] + "/" + WORKFLOW + "@refs/heads/" + BRANCH, "Wrong workflow or repository identity")
    require(sorted(changes) == sorted(["A\t" + WORKFLOW, "A\t" + HELPER]), "The workflow child must add only the two recipe paths")


def check_source_observation(head, tree, status, patch):
    require(head == SOURCE and tree == TREE and not status and not patch, "Source identity or working files changed")


def guard(root, workspace, name):
    require(name in GUARDS, "Unknown source guard")
    observed = {}
    for key, args in (("head", ("rev-parse", "HEAD")), ("tree", ("rev-parse", "HEAD^{tree}")), ("status", ("status", "--porcelain=v1", "--untracked-files=all")), ("patch", ("diff", "--binary", "HEAD"))):
        result = subprocess.run(["git", *args], cwd=workspace, capture_output=True, check=False)
        (root / f"source-{name}.{key}").write_bytes(result.stdout)
        (root / f"source-{name}.{key}.stderr").write_bytes(result.stderr)
        observed[key] = {"exit": result.returncode, "sha256": digest(root / f"source-{name}.{key}")}
    valid = all(row["exit"] == 0 for row in observed.values())
    try:
        require(valid, "Source guard command failed")
        check_source_observation((root / f"source-{name}.head").read_text().strip(), (root / f"source-{name}.tree").read_text().strip(), (root / f"source-{name}.status").read_bytes(), (root / f"source-{name}.patch").read_bytes())
    except ValueError:
        save(root / f"source-{name}.json", {"observed": observed, "clean_expected_source": False})
        raise
    save(root / f"source-{name}.json", {"observed": observed, "clean_expected_source": True})


def source(root, workspace):
    root.mkdir(parents=True, exist_ok=True)
    require(not root.is_relative_to(workspace), "Evidence must remain outside the candidate checkout")
    for path, retained in ((WORKFLOW, "recipe.yaml"), (HELPER, "proof.py")):
        shutil.copyfile(workspace / path, root / retained)
    head = git(workspace, "rev-parse", "HEAD").decode().strip()
    parents = git(workspace, "show", "-s", "--format=%P", head).decode().split()
    identity = {"workflow_head": head, "workflow_tree": git(workspace, "rev-parse", head + "^{tree}").decode().strip(), "workflow_parents": parents, "source_sha": parents[0] if parents else None, "source_tree": git(workspace, "rev-parse", head + "^1^{tree}").decode().strip() if parents else None, "comparison_base": BASE}
    save(root / "source-identity.json", identity)
    changes = git(workspace, "diff", "--name-status", "--no-renames", SOURCE, head).decode().splitlines()
    save(root / "workflow-changes.json", changes)
    check_binding(identity, load(root / "push-event.json"), load(root / "run-identity.json"), changes)
    require(head == os.environ["GITHUB_SHA"] == os.environ["GITHUB_WORKFLOW_SHA"], "Checked head differs from hosted environment")
    require(not git(workspace, "status", "--porcelain=v1", "--untracked-files=all"), "Workflow checkout is dirty")
    recipes = []
    for path, retained in ((WORKFLOW, "recipe.yaml"), (HELPER, "proof.py")):
        entry = git(workspace, "ls-tree", head, "--", path).decode().strip()
        require(entry.startswith("100644 blob "), "Recipe must be a regular 100644 blob")
        require(git(workspace, "show", head + ":" + path) == (root / retained).read_bytes(), "Retained recipe differs from child commit")
        recipes.append({"path": path, "retained": retained, "sha256": digest(root / retained), "tree_entry": entry})
    save(root / "recipe-identities.json", recipes)
    (root / "workflow-head.commit").write_bytes(git(workspace, "cat-file", "commit", head))
    (root / "workflow-only.patch").write_bytes(git(workspace, "diff", "--binary", SOURCE, head))
    (root / "source.commit").write_bytes(git(workspace, "cat-file", "commit", SOURCE))
    subprocess.run(["git", "checkout", "--detach", SOURCE], cwd=workspace, check=True)
    guard(root, workspace, "before-setup")
    check_pins(workspace, base=False)
    save(root / "original-77ae-failures.json", ORIGINAL)
    save(root / "assertion-contracts.json", ASSERTIONS)
    (root / "targets.txt").write_text("\n".join(TARGETS) + "\n")
    with Path(os.environ["GITHUB_ENV"]).open("a") as output:
        output.write(f"TESTED_SHA={SOURCE}\nLEGION_BASE_SHA={BASE}\n")
    (root / "setup-log.sh").write_text('if [[ "${I7439_SETUP_LOG_ACTIVE:-}" != 1 ]]; then\n  export I7439_SETUP_LOG_ACTIVE=1\n  exec > >(tee -a "${PROOF_DIR:?}/setup-bazel.log") 2>&1\nfi\n')
    print(f"Bound two original labels to {SOURCE}, tree {TREE}, sole parent of distinct child {head}.")


def check_pins(workspace, base=True):
    require(git(workspace, "rev-parse", SOURCE + "^{tree}").decode().strip() == TREE, "Pinned source tree differs")
    if base:
        require(git(workspace, "rev-parse", BASE + "^{commit}").decode().strip() == BASE, "Pinned comparison base is unavailable")
    for path, expected in PINNED_BLOBS.items():
        require(blob_digest(git(workspace, "show", SOURCE + ":" + path)) == expected, f"Pinned source blob differs: {path}")


def captured(root, name, command, *, environment=None):
    result = subprocess.run(command, capture_output=True, cwd=root, env=environment, check=False)
    (root / (name + ".stdout")).write_bytes(result.stdout)
    (root / (name + ".stderr")).write_bytes(result.stderr)
    save(root / (name + ".json"), {"argv": command, "exit": result.returncode})
    require(result.returncode == 0, f"System prerequisite command failed: {name} (exit {result.returncode})")
    return result.stdout.decode()


def check_unzip(row):
    require(row.get("path") == row.get("resolved_fixed_path") == row.get("resolved_ci_path") == row.get("realpath") == "/usr/bin/unzip" and row.get("fixed_path") == SYSTEM_PATH and row.get("ci_system_path") == CI_SYSTEM_PATH, "Missing real system unzip on the approved fixed PATH")
    require(row.get("executable") is True and row.get("elf") is True and row.get("symlink") is False, "Missing executable system unzip; shims and symlinks do not qualify")
    require(row.get("package") == "unzip" and row.get("status") == "install ok installed" and row.get("architecture") == "amd64" and bool(row.get("version")), "Missing dpkg unzip package/version provenance")
    require(row.get("owner") == "unzip: /usr/bin/unzip" and row.get("package_md5") == row.get("binary_md5") and re.fullmatch("[a-f0-9]{32}", row.get("binary_md5", "")) and re.fullmatch("[a-f0-9]{64}", row.get("sha256", "")), "System unzip package ownership or binary digest differs")
    require(bool(row.get("version_output")) and bool(row.get("apt_policy")), "Missing system unzip version or apt provenance")
    if row.get("installed_by_recipe"):
        require(row.get("apt_candidate") == row["version"], "Installed unzip differs from recorded apt candidate version")


def observe_unzip(root, name, installed=False, candidate=None):
    binary = Path("/usr/bin/unzip")
    require(binary.is_file() and os.access(binary, os.X_OK) and not binary.is_symlink(), "Missing executable real /usr/bin/unzip")
    resolved = {}
    for suffix, path in (("fixed", SYSTEM_PATH), ("ci", CI_SYSTEM_PATH)):
        resolved[suffix] = captured(root, name + "-" + suffix + "-resolution", ["/bin/bash", "--noprofile", "--norc", "-c", "command -v unzip"], environment={"PATH": path, "LC_ALL": "C"}).strip()
    package = captured(root, name + "-dpkg-version", ["dpkg-query", "-W", "-f=${Package}\t${Version}\t${Status}\t${Architecture}\n", "unzip"]).strip().split("\t")
    require(len(package) == 4, "Ambiguous installed unzip package")
    checksums = captured(root, name + "-dpkg-md5sums", ["dpkg-query", "--control-show", "unzip", "md5sums"])
    entries = [line.split()[0] for line in checksums.splitlines() if len(line.split()) == 2 and line.split()[1] == "usr/bin/unzip"]
    require(len(entries) == 1, "The installed unzip package does not uniquely own its binary checksum")
    data = binary.read_bytes()
    row = {"path": str(binary), "realpath": str(binary.resolve()), "fixed_path": SYSTEM_PATH, "ci_system_path": CI_SYSTEM_PATH, "resolved_fixed_path": resolved["fixed"], "resolved_ci_path": resolved["ci"], "executable": os.access(binary, os.X_OK), "elf": data[:4] == b"\x7fELF", "symlink": binary.is_symlink(), "package": package[0], "version": package[1], "status": package[2], "architecture": package[3], "owner": captured(root, name + "-dpkg-owner", ["dpkg-query", "-S", "/usr/bin/unzip"]).strip(), "package_md5": entries[0], "binary_md5": hashlib.md5(data).hexdigest(), "sha256": hashlib.sha256(data).hexdigest(), "version_output": captured(root, name + "-version", ["/usr/bin/unzip", "-v"]), "apt_policy": captured(root, name + "-apt-policy", ["apt-cache", "policy", "unzip"]), "installed_by_recipe": installed, "apt_candidate": candidate}
    save(root / (name + ".json"), row)
    check_unzip(row)
    return row


def unzip_setup(root, workspace):
    installed = not Path("/usr/bin/unzip").exists()
    candidate = None
    if installed:
        captured(root, "apt-update", ["sudo", "-n", "apt-get", "update"])
        policy = captured(root, "apt-policy-before-install", ["apt-cache", "policy", "unzip"])
        matches = re.findall(r"^\s*Candidate:\s*(\S+)\s*$", policy, re.MULTILINE)
        require(len(matches) == 1 and matches[0] != "(none)", "No unique normal apt unzip candidate")
        candidate = matches[0]
        captured(root, "apt-install", ["sudo", "-n", "env", "DEBIAN_FRONTEND=noninteractive", "apt-get", "install", "--no-install-recommends", "-y", "unzip=" + candidate])
    observe_unzip(root, "system-unzip", installed, candidate)
    guard(root, workspace, "after-unzip")


def resources(root, workspace):
    guard(root, workspace, "after-setup")
    require(os.environ.get("CI") == os.environ.get("GITHUB_ACTIONS") == "true", "Original CI=true and GITHUB_ACTIONS=true are required")
    require(platform.system() == "Linux" and platform.machine() == "x86_64", "A native Linux x86_64 runner is required")
    os_release = Path("/etc/os-release").read_text()
    require('ID=ubuntu\n' in os_release and 'VERSION_ID="24.04"' in os_release, "The approved venue is standard Ubuntu 24.04")
    (root / "runner-os-release").write_text(os_release)
    affinity = sorted(os.sched_getaffinity(0))
    memory = int(next(line.split()[1] for line in Path("/proc/meminfo").read_text().splitlines() if line.startswith("MemTotal:"))) * 1024
    cpus = len(affinity)
    memberships = [line[3:] for line in Path("/proc/self/cgroup").read_text().splitlines() if line.startswith("0::")]
    limits = []
    if len(memberships) == 1:
        directory = Path("/sys/fs/cgroup") / memberships[0].lstrip("/")
        require(".." not in directory.parts, "Invalid cgroup membership")
        while True:
            row = {"path": str(directory)}
            for name in ("cpu.max", "memory.max"):
                path = directory / name
                if path.is_file():
                    row[name] = path.read_text().strip()
            if row.get("cpu.max", "max").split()[0] != "max":
                quota, period = map(int, row["cpu.max"].split())
                cpus = min(cpus, math.floor(quota / period))
            if row.get("memory.max", "max") != "max":
                memory = min(memory, int(row["memory.max"]))
            limits.append(row)
            if directory == Path("/sys/fs/cgroup"):
                break
            directory = directory.parent
    memory_mb = memory // (2 * 1024**2)
    require(cpus >= 1 and memory_mb >= 1, "No measured runner CPU or memory budget")
    save(root / "runner-resources.json", {"cpus": cpus, "memory_mb": memory_mb, "affinity": affinity, "cgroups": limits, "system": platform.system(), "machine": platform.machine(), "runner_os": os.environ.get("RUNNER_OS"), "runner_arch": os.environ.get("RUNNER_ARCH"), "runner_name": os.environ.get("RUNNER_NAME"), "local_test_jobs": 1, "runtime_sufficiency": None})
    shutil.copyfile(Path.home() / ".bazelrc", root / "setup.bazelrc")
    with Path(os.environ["GITHUB_ENV"]).open("a") as output:
        output.write(f"BAZEL_CPUS={cpus}\nBAZEL_MEMORY_MB={memory_mb}\n")


def original_module(workspace, path, name):
    module = types.ModuleType(name)
    module.__file__ = str(workspace / path)
    sys.modules[name] = module
    exec(compile(git(workspace, "show", SOURCE + ":" + path), module.__file__, "exec"), module.__dict__)
    return module


def expected_data(target):
    common = ["//bazel/sh:harness.sh", "//:bazel_pins", "//bazel/tools:jq", "@tar//:tar"]
    names = ["daemon-go-events.jq", "daemon-go-job-run.sh", "daemon-go-job-runner-fakes.sh", "pinned-toolchain.sh", "report-port.sh"]
    names += ["daemon_go_job_client_fakes"] if target == TARGETS[0] else ["daemon-go-job-fakes.sh"]
    names += ["daemon-go-job-script-runner-" + ("steps" if target == TARGETS[0] else "stops") + ".test.sh"]
    return sorted(common + [PREFIX + name for name in names])


def check_graph(workspace, path):
    RuleGraph = original_module(workspace, "bazel/bazel_patterns.py", "i7439_original_rule_graph").RuleGraph
    with path.open() as incoming:
        graph = RuleGraph(line for line in incoming if line.strip())
    declarations = {}
    for target in TARGETS:
        require(target in graph.rules and graph.rules[target].kind == "sh_test", "Missing unchanged public sh_test: " + target)
        values = lambda field: [normalize(value) for value in graph.values(target, field)]
        expected_script = "scripts/e2e/lib/daemon-go-job-script-runner-" + ("steps" if target == TARGETS[0] else "stops") + ".test.sh"
        expected_env = {"LEGION_TOOL_PATH": "$(rlocationpath //bazel/tools:jq) $(rlocationpath @tar//:tar)", "LEGION_WRAPPED_TEST": "$(rlocationpath //bazel/sh:harness.sh)"}
        attrs = graph.rules[target].attrs
        environment = {row["key"]: row["value"] for row in attrs.get("env", {}).get("stringDictValue", [])}
        environment = {key: re.sub(r"@@[^ /)]+\+tar//", "@tar//", value).replace("@@//", "//") for key, value in environment.items()}
        require(values("srcs") == ["//bazel/tools:with-tools.sh"] and values("args") == [expected_script] and environment == expected_env, "Original tools, runner or arguments changed: " + target)
        require(sorted(values("data")) == expected_data(target), "Original public data/input declaration changed: " + target)
        require(values("size") == ["small"] and values("timeout") == ["short"], "Original short/60-second outer deadline changed: " + target)
        require(all(not values(field) for field in ("tags", "env_inherit", "target_compatible_with", "services")), "Original tags, inheritance, compatibility or services changed: " + target)
        require(not attrs.get("exec_compatible_with", {}).get("stringListValue", []), "Original execution constraints changed")
        require(attrs.get("shard_count", {}).get("intValue", 0) in (-1, 0, 1), "Original unsharded execution changed")
        declarations[target] = {"rule_class": "sh_test", "size": "small", "timeout": "short", "outer_seconds": 60, "args": [expected_script], "env": expected_env, "data": expected_data(target), "tags": [], "services": [], "shards": 1, "declared_native_runners": [], "case_caps": None, "report_kind": "original-shell-expect-lines-and-Bazel-XML", "actual_strategy_required": "processwrapper-sandbox"}
    return graph, declarations


def declarations(root, workspace):
    graph, declared = check_graph(workspace, root / "selected-declarations.jsonl")
    paths = set(PINNED_BLOBS)
    for key, dependencies in graph.dependencies.items():
        for item in (key, *dependencies):
            item = normalize(item)
            if item.startswith("//") and ":" in item:
                package, name = item[2:].split(":", 1)
                path = package + "/" + name if package else name
                if (workspace / path).is_file():
                    paths.add(path)
    for label in graph.rules:
        if label.startswith("//"):
            package = label[2:].split(":", 1)[0]
            for name in ("BUILD.bazel", "BUILD"):
                if (workspace / package / name).is_file():
                    paths.add((Path(package) / name).as_posix())
    manifest = []
    for path in sorted(paths):
        data = (workspace / path).read_bytes()
        expected = git(workspace, "rev-parse", SOURCE + ":" + path).decode().strip()
        require(blob_digest(data) == expected, "Declared source/input changed: " + path)
        manifest.append({"path": path, "blob": expected, "sha256": hashlib.sha256(data).hexdigest()})
    with (root / "declared-source-inputs.tar").open("wb") as output:
        subprocess.run(["git", "archive", "--format=tar", SOURCE, *sorted(paths)], cwd=workspace, stdout=output, check=True)
    save(root / "source-input-manifest.json", manifest)
    save(root / "consumer-declarations.json", declared)
    module = original_module(workspace, "bazel/stage-change-base.py", "i7439_original_stage_change_base")
    snapshots = []
    for name, declaration in sorted(module.declarations(workspace / "MODULE.bazel").items()):
        path = root / "change-base" / (name + ".tar")
        with tarfile.open(path) as archive:
            manifest = json.load(archive.extractfile("snapshot.json"))
        require(manifest == {"commit": BASE, **declaration}, "Wrong comparison-base snapshot: " + name)
        snapshots.append({"repository": name, "path": path.relative_to(root).as_posix(), "sha256": digest(path), "manifest": manifest})
    require(bool(snapshots), "Missing comparison-base snapshots")
    save(root / "comparison-base-snapshots.json", snapshots)
    sys.path.insert(0, str(workspace / "bazel"))
    from casecap.graph import route, runners_of
    runners = {target: runners_of(graph, target, route(graph, target)) for target in TARGETS}
    require(all(value == [] for value in runners.values()), "The original shell wrappers gained a native Go/Bun case-cap route")
    save(root / "original-native-runners.json", runners)
    save(root / "declaration-binding.json", {"source": SOURCE, "tree": TREE, "base": BASE, "graph_sha256": digest(root / "selected-declarations.jsonl"), "deps_sha256": digest(root / "selected-deps.labels"), "source_inputs_sha256": digest(root / "source-input-manifest.json"), "source_archive_sha256": digest(root / "declared-source-inputs.tar"), "declarations_sha256": digest(root / "consumer-declarations.json"), "native_runners_sha256": digest(root / "original-native-runners.json"), "base_snapshots_sha256": digest(root / "comparison-base-snapshots.json")})
    print("Bound both unchanged shell declarations; neither declares a native Go/Bun runner or a case-cap fragment.")


def record(root, workspace, phase):
    out = root / phase
    result = subprocess.run(["bash", str(workspace / ".github/scripts/ci-build-and-test.sh"), "record", "github-actions", run_id(root) + "/" + phase], cwd=workspace, env=dict(os.environ, BEP_DIR=str(out)), check=False)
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


def tools(root, workspace):
    execution_root = Path((root / "prebuild/execution-root.path").read_text().strip())
    require(execution_root.is_absolute() and execution_root.is_dir(), "Missing original Bazel execution root")
    files = (root / "prebuild/tool-files.txt").read_text().splitlines()
    require(len(files) >= 2 and len(files) == len(set(files)), "Missing exact built jq/tar tool outputs")
    identities = []
    for line in files:
        path = execution_root / line
        require(path.is_file() and not Path(line).is_absolute() and ".." not in Path(line).parts, "Unavailable built tool output: " + line)
        identities.append({"path": line, "sha256": digest(path), "bytes": path.stat().st_size, "executable": os.access(path, os.X_OK)})
    save(root / "tool-identities.json", identities)
    print(f"Bound {len(identities)} built jq/tar outputs; runner sources are bound by the pinned source/input manifest.")


def collect(root, workspace, phase):
    out = root / phase
    out.mkdir(parents=True, exist_ok=True)
    errors, manifest, outputs = [], {}, []
    events = {name: [] for name in ("targetConfigured", "targetCompleted", "testResult", "testSummary")}
    logs = root / "testlogs-path"
    target_roots = {target: Path(logs.read_text().strip()) / target[2:].replace(":", "/") for target in TARGETS} if logs.is_file() else {}

    def retain(path, target):
        source_path = path.resolve()
        directory = target_roots[target].resolve()
        require(source_path.is_file() and source_path.is_relative_to(directory), "Artifact leaves exact testlogs: " + str(path))
        destination = out / "testlogs" / target[2:].replace(":", "/") / source_path.relative_to(directory)
        key = destination.relative_to(root).as_posix()
        if key not in manifest:
            destination.parent.mkdir(parents=True, exist_ok=True)
            with source_path.open("rb") as incoming, destination.open("xb") as outgoing:
                shutil.copyfileobj(incoming, outgoing)
            manifest[key] = {"path": key, "sha256": digest(destination), "bytes": destination.stat().st_size, "source": str(source_path)}
        return manifest[key]

    if phase == "test":
        for target, directory in target_roots.items():
            if not directory.is_dir():
                continue
            for parent, directories, files in os.walk(directory, followlinks=False):
                for name in directories:
                    if (Path(parent) / name).is_symlink():
                        errors.append("Uncollected directory symlink: " + str(Path(parent) / name))
                for name in files:
                    try:
                        retain(Path(parent) / name, target)
                    except (OSError, ValueError) as error:
                        errors.append(str(error))
    bep = out / "bep.json"
    if not bep.is_file():
        bep = out / "build.json"
    try:
        with bep.open() as incoming:
            for number, line in enumerate(incoming, 1):
                try:
                    event = json.loads(line)
                    for kind in events:
                        if kind in event.get("id", {}):
                            events[kind].append(event)
                    identity = event.get("id", {}).get("testResult")
                    if not identity:
                        continue
                    target = normalize(identity["label"])
                    require(target in TARGETS, "Unexpected test execution outside the exact two labels")
                    for output in event.get("testResult", {}).get("testActionOutput", []):
                        location = urlsplit(output.get("uri", ""))
                        require(location.scheme == "file" and not location.netloc, "Original report is not a local executed artifact")
                        path = Path(unquote(location.path))
                        row = retain(path, target)
                        outputs.append({**row, "label": target, "identity": identity, "name": output.get("name"), "uri": output["uri"]})
                except (OSError, ValueError, KeyError, TypeError) as error:
                    errors.append(f"BEP line {number}: {error}")
    except OSError as error:
        errors.append(str(error))
    save(out / "test-xml-index.json", {row["uri"]: str(Path(row["path"]).relative_to(phase)) for row in outputs if row["name"] == "test.xml"})
    save(out / "collection.json", {"errors": errors, "manifest": list(manifest.values()), "outputs": outputs, "events": events})
    (out / "collection.exit").write_text(str(int(bool(errors))) + "\n")
    for error in errors:
        print(error, file=sys.stderr)
    print(f"Retained {phase}: {len(manifest)} original artifact files, {len(outputs)} advertised outputs; {len(errors)} collection errors.")
    return int(bool(errors))


def run_id(root):
    run = load(root / "run-identity.json")
    return "/".join(run[key] for key in ("repository", "run", "attempt", "job"))


def check_shell_signals(target, text):
    lines = text.splitlines()
    require(not any(line.startswith("FAIL ") for line in lines), "Original shell harness reports a failed assertion")
    passed = Counter(line[5:] for line in lines if line.startswith("PASS "))
    for name in ASSERTIONS[target]:
        require(passed.pop(name, 0) == 1, "Missing or repeated original shell assertion: " + name)
    dynamic = []
    if target == TARGETS[0]:
        groups = {}
        for name, count in passed.items():
            match = re.fullmatch(r"--env (.+), which the runner sets in a step: (the client refuses|the refusal names (.+)|no Job configuration is written)", name)
            require(match is not None and count == 1 and (match[3] is None or match[3] == match[1]), "Unknown, repeated or incomplete original refusal assertion")
            groups.setdefault(match[1], set()).add(match[2])
        require(bool(groups), "Missing original dynamic runner-variable refusal checks")
        for name, suffixes in groups.items():
            require(suffixes == {"the client refuses", "the refusal names " + name, "no Job configuration is written"}, "Incomplete original runner-variable refusal triplet")
        dynamic = sorted(groups)
    else:
        require(not passed, "Unexpected original stops assertion")
    return {"static_assertions": len(ASSERTIONS[target]), "dynamic_refused_names": dynamic, "dynamic_assertions": len(dynamic) * 3, "native_go_or_bun_cases_claimed": 0}


def check_report(reader, target, xml, log):
    state, signals = reader.case_evidence(xml)
    require(state == "reported_cases" and not signals, "Missing, skipped, failing, empty or unreadable original report")
    tree = reader.ET.fromstring(xml.read_bytes(), parser=reader.ET.XMLParser(target=reader.ReportTree()))
    cases = list(tree.iter("testcase"))
    require(len(cases) == 1 and cases[0].get("name") == target[2:].replace(":", "/") and not any(child.tag in reader.CASE_TAGS for case in cases for child in case), "Original wrapper XML identity or skip/failure signals differ")
    return check_shell_signals(target, log.read_text())


def check_attempts(rows):
    require(len(rows) == len(TARGETS) and {normalize(row["id"]["testResult"]["label"]) for row in rows} == set(TARGETS), "Missing, omitted, repeated or extra original wrapper execution")
    for event in rows:
        identity, result = event["id"]["testResult"], event.get("testResult", {})
        require(tuple(identity.get(key) for key in ("run", "shard", "attempt")) == (1, 1, 1) and bool(identity.get("configuration", {}).get("id")), "Wrong original attempt, shard, run or configuration")
        execution = result.get("executionInfo", {})
        require(result.get("status") == "PASSED" and not result.get("cachedLocally") and not execution.get("cachedRemotely") and execution.get("strategy") == "processwrapper-sandbox" and execution.get("exitCode", 0) == 0, "Original wrapper failed, cached, retried or used another actual strategy")


def check_guards(root):
    for name in GUARDS:
        row = load(root / f"source-{name}.json")
        require(row.get("clean_expected_source") is True, "Missing clean source guard: " + name)
        for field, observed in row["observed"].items():
            require(observed["exit"] == 0 and observed["sha256"] == digest(root / f"source-{name}.{field}"), "Changed source guard bytes: " + name)
        check_source_observation((root / f"source-{name}.head").read_text().strip(), (root / f"source-{name}.tree").read_text().strip(), (root / f"source-{name}.status").read_bytes(), (root / f"source-{name}.patch").read_bytes())


def qualify(root, workspace, output):
    result = {"qualified": False, "source": SOURCE, "tree": TREE, "base": BASE, "required_labels": TARGETS, "observed_labels": [], "original_failures_preserved": ORIGINAL, "full_ci_claim": False, "errors": []}
    try:
        check_pins(workspace)
        check_binding(load(root / "source-identity.json"), load(root / "push-event.json"), load(root / "run-identity.json"), load(root / "workflow-changes.json"))
        check_selection((root / "targets.txt").read_text().splitlines())
        check_guards(root)
        require(load(root / "original-77ae-failures.json") == ORIGINAL and load(root / "assertion-contracts.json") == ASSERTIONS, "Changed original failures or shell assertion contract")
        recipes = load(root / "recipe-identities.json")
        require({(row["path"], row["retained"]) for row in recipes} == {(WORKFLOW, "recipe.yaml"), (HELPER, "proof.py")} and len(recipes) == 2, "Missing original two-file recipe identity")
        for row in recipes:
            require(digest(root / row["retained"]) == row["sha256"] and (root / row["retained"]).read_bytes() == git(workspace, "show", load(root / "source-identity.json")["workflow_head"] + ":" + row["path"]), "Retained workflow/helper differs from hosted child")
        initial, final = load(root / "system-unzip.json"), load(root / "system-unzip-after.json")
        check_unzip(initial)
        check_unzip(final)
        require(all(initial[key] == final[key] for key in ("path", "realpath", "version", "package", "sha256", "binary_md5", "package_md5")), "System unzip changed during setup/build/test")
        require((root / "setup.bazelrc").read_bytes() == (root / "final.bazelrc").read_bytes(), "Installed setup-bazel configuration changed")
        execution_root = Path((root / "prebuild/execution-root.path").read_text().strip())
        tool_rows = load(root / "tool-identities.json")
        require(len(tool_rows) >= 2 and [row["path"] for row in tool_rows] == (root / "prebuild/tool-files.txt").read_text().splitlines(), "Missing exact built jq/tar identities")
        if execution_root.is_dir():
            for row in tool_rows:
                require(digest(execution_root / row["path"]) == row["sha256"], "Built jq/tar output changed: " + row["path"])
        binding = load(root / "declaration-binding.json")
        require(binding.get("source") == SOURCE and binding.get("tree") == TREE and binding.get("base") == BASE, "Missing exact declaration source identity")
        for field, path in (("graph_sha256", "selected-declarations.jsonl"), ("deps_sha256", "selected-deps.labels"), ("source_inputs_sha256", "source-input-manifest.json"), ("source_archive_sha256", "declared-source-inputs.tar"), ("declarations_sha256", "consumer-declarations.json"), ("native_runners_sha256", "original-native-runners.json"), ("base_snapshots_sha256", "comparison-base-snapshots.json")):
            require(binding.get(field) == digest(root / path), "Changed original declaration/input binding: " + path)
        snapshots = load(root / "comparison-base-snapshots.json")
        require(bool(snapshots) and all(row["manifest"]["commit"] == BASE and digest(root / row["path"]) == row["sha256"] for row in snapshots), "Changed comparison-base snapshot")
        _, declared = check_graph(workspace, root / "selected-declarations.jsonl")
        require(load(root / "consumer-declarations.json") == declared and load(root / "original-native-runners.json") == {target: [] for target in TARGETS}, "Changed shell declarations or invented native runner")
        manifest = load(root / "source-input-manifest.json")
        require(len({row["path"] for row in manifest}) == len(manifest), "Repeated source/input manifest path")
        with tarfile.open(root / "declared-source-inputs.tar") as archive:
            for row in manifest:
                data = archive.extractfile(row["path"]).read()
                require(blob_digest(data) == row["blob"] == git(workspace, "rev-parse", SOURCE + ":" + row["path"]).decode().strip() and hashlib.sha256(data).hexdigest() == row["sha256"], "Changed declared original source/input: " + row["path"])
        reader = original_module(workspace, ".github/scripts/ci-failed-targets.py", "i7439_original_ci_reader")
        for phase, command in (("prebuild", "build"), ("test", "test")):
            out = root / phase
            for name in ("phase.exit", "process.exit", "log-tee.exit", "result-reader.exit", "result-reader-tee.exit", "collection.exit", "collection-tee.exit", f"bazel-state/{command}.exit"):
                require((out / name).read_text().strip() == "0", f"Missing/nonzero {phase} result, collection or logging status: {name}")
            for name in ("bazel.log", "exec.binpb.zst", "phase.log", "bep.json"):
                require((out / name).is_file() and (out / name).stat().st_size > 0, f"Missing original {phase} artifact: {name}")
            evidence = reader.read_events(out / "bep.json", command, 0, SOURCE)
            require(evidence.state == "complete" and not evidence.failures and not evidence.unjudged, "Original CI reader found failed, missing or incomplete BEP")
            observed = load(out / "ci-failed-targets.json")
            expected = {"version": 1, "producer": "github-actions", "run_id": run_id(root) + "/" + phase, "head_sha": SOURCE, "base_sha": BASE, "command": command, "termination": "exited", "exit_code": 0, "event_file": evidence.state, "tests_judged": len(evidence.tests), "test_summaries": [dict(label=target, configuration=config or None, status=status) for (target, config), status in sorted(evidence.tests.items())], "failed_targets": [], "unjudged_targets": [], "test_attempts": list(reader.test_attempts(evidence.attempts, out / "test-xml-index.json"))}
            require(observed == expected, "Original CI conversion is missing, changed or inconsistent: " + phase)
            collection = load(out / "collection.json")
            require(not collection["errors"], "Original report collection failed")
            for row in collection["manifest"]:
                require(digest(root / row["path"]) == row["sha256"], "Changed retained original artifact")
            for target in TARGETS:
                configured = [event for event in collection["events"]["targetConfigured"] if normalize(event["id"]["targetConfigured"]["label"]) == target]
                completed = [event for event in collection["events"]["targetCompleted"] if normalize(event["id"]["targetCompleted"]["label"]) == target and not event["id"]["targetCompleted"].get("aspect")]
                require(len(configured) == len(completed) == 1 and configured[0]["configured"].get("testSize") == "SMALL" and not configured[0]["configured"].get("tag") and completed[0]["completed"].get("success") is True, "Missing unchanged successful configured target: " + target)
            if phase == "test":
                check_attempts(collection["events"]["testResult"])
                require(observed["tests_judged"] == 2 and len(observed["test_attempts"]) == len(observed["test_summaries"]) == 2 and {row["label"] for row in observed["test_attempts"]} == set(TARGETS), "Original CI reader did not judge both exact labels")
                for target in TARGETS:
                    attempt = next(row for row in observed["test_attempts"] if row["label"] == target)
                    require(attempt["status"] == "PASSED" and not attempt["cached"] and attempt["case_evidence"] == "reported_cases" and not attempt["case_signals"], "Status-only, cached, skipped or failing wrapper is not proof")
                    reports = {}
                    for name in ("test.log", "test.xml"):
                        rows = [row for row in collection["outputs"] if row["label"] == target and row["name"] == name and row["uri"] == attempt["outputs"].get(name)]
                        require(len(rows) == 1, "Missing unique original native wrapper report: " + target + " " + name)
                        reports[name] = root / rows[0]["path"]
                    signals = check_report(reader, target, reports["test.xml"], reports["test.log"])
                    result["observed_labels"].append({"label": target, "qualified": True, "run": 1, "shard": 1, "attempt": 1, "cached": False, "strategy": "processwrapper-sandbox", "configuration": attempt["configuration"], "xml": str(reports["test.xml"].relative_to(root)), "log": str(reports["test.log"].relative_to(root)), "shell_signals": signals, "case_caps": None, "outer_seconds": 60})
        for name in ("source-setup.exit", "system-unzip.exit", "comparison-base.exit", "tools.exit", "teardown.exit", "bazel-shutdown.exit"):
            require((root / name).read_text().strip() == "0", "Missing successful setup or final teardown: " + name)
        result.update(qualified=True, workflow_child=load(root / "source-identity.json")["workflow_head"], system_unzip={key: initial[key] for key in ("path", "package", "version", "sha256")}, boundary="Exactly two unchanged public shell wrappers. Their original expect assertions, original short/60-second timeout and dynamic refusal loop remain intact. No native Go/Bun census or separately capped child case is declared; fixture TestRun/TestCI are not real native test execution. The original77ae failures remain failures. No whole-CI or remaining selected-obligation claim.")
    except (OSError, ValueError, KeyError, TypeError, AttributeError, StopIteration, tarfile.TarError, subprocess.CalledProcessError) as error:
        result["errors"].append(str(error))
    save(output, result)
    print(json.dumps(result, indent=2, sort_keys=True))
    return 0 if result["qualified"] is True else 1


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("action", choices=("source", "unzip-setup", "resources", "declarations", "tools", "guard", "record", "collect", "final-unzip", "qualify"))
    parser.add_argument("name", nargs="?")
    parser.add_argument("--root", type=Path, default=os.environ.get("PROOF_DIR"))
    parser.add_argument("--workspace", type=Path, default=os.environ.get("GITHUB_WORKSPACE"))
    parser.add_argument("--output", type=Path)
    args = parser.parse_args()
    require(args.root is not None and args.workspace is not None, "Set PROOF_DIR/GITHUB_WORKSPACE or pass both paths")
    root, workspace = args.root.resolve(), args.workspace.resolve()
    if args.action == "guard":
        guard(root, workspace, args.name)
    elif args.action in ("record", "collect"):
        require(args.name in ("prebuild", "test"), "Choose the exact phase")
        return globals()[args.action](root, workspace, args.name)
    elif args.action == "final-unzip":
        original = load(root / "system-unzip.json")
        observe_unzip(root, "system-unzip-after", original["installed_by_recipe"], original["apt_candidate"])
    elif args.action == "qualify":
        return qualify(root, workspace, args.output or root / "qualification.json")
    else:
        require(args.name is None and args.output is None, "Unexpected name/output argument")
        return globals()[args.action.replace("-", "_")](root, workspace)
    return 0


if __name__ == "__main__":
    try:
        sys.exit(main())
    except (OSError, ValueError, KeyError, TypeError, subprocess.CalledProcessError) as error:
        print(f"i7439-unzip-two: {error}", file=sys.stderr)
        sys.exit(1)
