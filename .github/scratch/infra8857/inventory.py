#!/usr/bin/env python3
"""Inspect INFRA-8857 declarations in CI without executing a build or a test."""

from __future__ import annotations

import argparse
import ast
import collections
import hashlib
import importlib.util
import json
import os
from pathlib import Path
import platform
import posixpath
import re
import shlex
import signal
import subprocess
import sys
import time

sys.dont_write_bytecode = True

PLAN_SHA256 = "276265a9d3c0f2309bb358189923fe79e62aa1be6f2d0470dd9e9e28598b410e"
BASELINE = "abcad969e841731bb9cabbd6bc1f6fab7140fa75"
LIST_URI = "dispatch://INFRA-7803/artifact/child-sandbox-targets-json@v3"
PLAN_SOURCE = "approved plan.md v40, target inventory:321-345, acquisitions:376-442, network:446-495, shapes:537-554"
MIB = 1024 * 1024

# These are requirements, not an execution list. Only --targets selects inventory rows.
REQUIREMENTS = {
    (".github/scripts", "gh_read_test"): ("GH PYTHON COREUTILS KERNEL", "", "runtime", "arm64"),
    (".github/scripts", "dispatch_browser_run_reads_test"): ("COREUTILS KERNEL", "", "runtime", "arm64"),
    (".github/scripts", "disk_watch_test"): ("NAMESPACES PYTHON COREUTILS KERNEL", "", "runtime", "arm64"),
    ("scripts/e2e/lib", "bun_test"): ("COREUTILS PERL OPENSSL PYTHON LIBPQ NAMESPACES BUSYBOX KERNEL", "go shfmt_proxy", "runtime", "arm64"),
    (".github/scripts", "actionlint"): ("DOCKER_SERVER", "", "runtime", "arm64"),
    ("packages/daemon", "worker_image"): ("DOCKER_SERVER BUILDX BUILDKIT", "", "build", "amd64"),
    ("packages/dispatch", "e2e_visual"): ("DOCKER_SERVER OPENSSL PYTHON COREUTILS DISPATCH_WEB_DIST USER", "bun bun_checkout go postgresql", "runtime", "amd64"),
    ("packages/envoy/internal/topology/realhub", "realhub_test"): ("KERNEL USER PYTHON", "", "runtime", "arm64"),
    ("tools/quality/internal/tools", "tools_test"): ("DOCKER_SERVER COREUTILS KERNEL", "", "runtime+fixture", "arm64"),
    ("packages/envoy", "merge_window_image"): ("DOCKER_SERVER BUILDX", "", "build", "amd64"),
    ("packages/envoy", "smoke_image"): ("DOCKER_SERVER SKOPEO", "", "runtime", "amd64"),
    ("packages/envoy/infra/host/heldportwrapper", "heldport_image"): ("DOCKER_SERVER SKOPEO", "", "runtime", "amd64"),
    ("packages/envoy/deploy/scripts", "autodeploy_test"): ("DOCKER_SERVER COMPOSE LOCALE PYTHON COREUTILS USER", "", "runtime", "amd64"),
    ("packages/envoy/deploy/scripts", "up_dispatch_test"): ("DOCKER_SERVER COMPOSE PYTHON COREUTILS", "", "runtime", "amd64"),
    ("packages/claude-envoy", "bun_test"): ("DOCKER_SERVER CLAUDE_CODE CODEX ZSH TMUX COREUTILS USER", "", "runtime", "arm64"),
    ("packages/claude-envoy", "bun_test_alone"): ("DOCKER_SERVER CLAUDE_CODE CODEX ZSH TMUX COREUTILS USER", "", "runtime", "arm64"),
    ("packages/claude-envoy", "bun_test_build_inputs"): ("", "", "runtime", "arm64"),
    ("packages/envoy/internal/smoke", "smoke_test"): ("DOCKER_SERVER SKOPEO", "go", "runtime", "amd64"),
    ("packages/envoy/infra/host", "host_test"): ("DOCKER_SERVER SKOPEO PULUMI PULUMI_DOCKER_PLUGIN", "go", "runtime", "amd64"),
}

RECIPES = {
    "packages/envoy/docker/Dockerfile": "//packages/envoy:smoke_image_archive",
    "packages/envoy/docker/merge-window.Dockerfile": "//packages/envoy:merge_window_image",
    "packages/envoy/infra/host/heldportwrapper/Dockerfile": "//packages/envoy/infra/host/heldportwrapper:heldport_image_archive",
    "packages/daemon/docker/worker.Dockerfile": "//packages/daemon:worker_image",
}
PRODUCERS = {
    "//packages/envoy:smoke_image_archive": ("smoke-image.oci.tar", "smoke-image.metadata.json"),
    "//packages/envoy/infra/host/heldportwrapper:heldport_image_archive": ("heldport-image.oci.tar", "heldport-image.metadata.json"),
}
LOADER = "//tools/oci/cmd/load-oci-archive:load-oci-archive"
HOST_LABEL = "//packages/envoy/infra/host:host_test"
HOST_CONFIGURATIONS = (
    ("default-amd64", "amd64", ()),
    ("race-arm64", "arm64", ("--config=race",)),
    ("pulumilive-amd64", "amd64", ("--config=pulumilive",)),
)
HOST_QUERIES = {
    "aquery": ("--include_artifacts=true", "--include_commandline=true", "--include_param_files=false",
               "--output=jsonproto", "--noshow_progress", f'mnemonic("TestRunner", {HOST_LABEL})'),
    "cquery": ("--output=label", "--noshow_progress", f"deps(labels(data, {HOST_LABEL}))"),
}
HOST_OUTPUT_FILES = {"aquery": (".json", ".stderr"), "cquery": (".cquery.txt", ".cquery.stderr")}
HOST_ARCHIVE, HOST_METADATA = ("//packages/envoy/infra/host/heldportwrapper:" + output for output in PRODUCERS["//packages/envoy/infra/host/heldportwrapper:heldport_image_archive"])
HOST_OLD_IMAGE_TEST = "//packages/envoy/infra/host/heldportwrapper:heldport_image"
MACHINE_ARCHITECTURES = {"x86_64": "amd64", "aarch64": "arm64"}
HOST_IMPORT_KEYS = {"schema", "head", "architecture", "analyses"}
HOST_RECORD_KEYS = {"configuration", "kind", "argv", "stdout", "stderr", "exit_code", "stdout_sha256"}
TOOL_EDGES = {
    "go": ("//bazel/tools:go", "//:go_work"),
    "bun": ("@bun//:bun",),
    "bun_checkout": ("@bun_checkout//:install", "//:bun_install_inputs"),
    "postgresql": ("@postgresql//:psql",),
    "shfmt_proxy": ("@shfmt_proxy//:tree", "@shfmt_sumdb//:tree", "//tools/proxyreplay/cmd/proxy-replay:proxy-replay"),
}
LOCAL_IMAGE_NAMES = {"BASE", "ENVOY_SMOKE_IMAGE", "ENVOY_SMOKE_HELD_PORT_IMAGE", "MERGE_WINDOW_IMAGE", "ENVOY_IMAGE_TAG"}

NETWORK_STATES = [
    {"state": "idle", "entered_by": "start or restored", "must_hold": "No armed marker, own chain, slice or rule.", "failure": "none"},
    {"state": "prepared", "entered_by": "session setup, then begin for each subwindow", "must_hold": "check passes; exclusive flock; IPv4/IPv6 baselines saved; delegated slice and ambient/docker/containerd cgroup inodes recorded.", "failure": "restore, exit 3"},
    {"state": "probed-before", "entered_by": "probe --phase before", "must_hold": "Every in-scope probe reaches its destination.", "failure": "restore"},
    {"state": "restricted", "entered_by": "restrict", "must_hold": "Read back IPv4/IPv6 rules; resolver rejection precedes local-interface acceptance; every during probe is refused.", "failure": "restore"},
    {"state": "acquiring", "entered_by": "acquire-open from running for one exact runtime+fixture label/reference", "must_hold": "Consume the controller's single-use latch; open only daemon/containerd registry destinations; retain target OUTPUT rejection; acquire-close reads rules back before pull status returns; no case event inside interval.", "failure": "restore and fail session"},
    {"state": "running", "entered_by": "begin --kind action or begin --kind test", "must_hold": "Registered label, exclusive subwindow, exact PID and descendants in attached leaf; producer subwindows precede test.", "failure": "record failure and restore"},
    {"state": "quiesced", "entered_by": "action end or test pidfd readiness", "must_hold": "Move a live ending action to its saved cgroup; kill only leftover leaf processes; preserve supervisor/holder; verify rules, counters, inodes; restore before next begin.", "failure": "fail session and restore"},
    {"state": "restored", "entered_by": "disarm, EXIT/INT/TERM/HUP traps, if: always()", "must_hold": "Remove own rules including resolver rules; stop slice; OUTPUT/DOCKER-USER match baseline; after probes and resolver answers succeed.", "failure": "nonzero outcome"},
]
NETWORK_EVENTS = ["check", "arm", "probe", "restrict", "session", "test", "begin", "acquire-open", "acquire-close", "end", "disarm"]
NETWORK_CANARIES = [
    "systemd delegation", "IPv4 and IPv6 cgroup --path rule acceptance and readback",
    "runner/Bazel/docker/containerd cgroups and actual pull socket owner",
    "host-network container cgroup", "IPv6 DOCKER-USER presence", "TEST_TARGET in every spawn",
    "busybox nc exit codes", "docker events sees --rm containers", "unaffected Bazel cache traffic",
    "resolver addresses from resolv.conf and resolvectl; UDP/TCP answers before, refusal during, answers after",
]
NETWORK_REFUSALS = [
    "sudo -n unavailable", "no cgroup v2 or systemd", "IPv4/IPv6 cgroup --path unsupported",
    "iptables variant differs from Docker's", "rootless/remote Docker or nftables firewall-backend",
    "dockerd outside system.slice/*.service", "job inside container", "macvlan/ipvlan exists or appears",
    "container cgroup-parent outside system.slice", "window already armed",
]

SHAPES = [
    ("LEGION_ID_*", "tools/runtimeids", "target env_inherit; c-keys KeyParts", "runtimeids fixture tests", r"LEGION_ID_|tools/runtimeids|runtimeids"),
    ("audit input: mode and values", "named-job dispatch; tools/proofvalues", "merged leg preparation; client environment; producer repo_env", "malformed/unknown mode/key/default cases; merged-leg refusal", r"proof-values|proofvalues|proof_values|acquire-open|audit.{0,30}(daily|network)"),
    ("public daily-compare registration", "public BUILD targets and each enrolled part", "explicit fresh target set; bazel-cache daily; c-daily-list", "LIST v3 inventory; daily-drop; missing enrollment", r"daily-compare|bazel-cache.{0,30}daily"),
    ("apt locks", "scripts/apt-lock.sh", "scripts/apt-install-locked.sh; four recipes; architecture selection", "apt-lock.test.sh; apt-install-locked.test.sh; arm64-images", r"apt-install-locked|apt-lock\.sh|dpkg --print-architecture|\.(amd64|arm64)\.lock"),
    ("<stem>.request", "one request per apt transaction", "scripts/apt-lock.sh; scratch-capture", "missing field/after lock/PGDG key refusal", r"\.request\b|pgdg_key:|architectures:"),
    ("notices.lock", "tools/notices-lock", "worker notices acquisition", "notices-lock native git-ls-remote fixtures; worker build", r"notices\.lock|notices-lock"),
    ("OCI archive and metadata", "build-oci-archive", "held-port producer; load-oci-archive; testimage; release native smoke; notices listing; IMAGE_FROM; image_targets", "builder/loader tests; trigger tests; c-image-outputs", r"oci_archive|oci-archive|\.oci\.tar|image\.metadata\.json|LEGION_OCI_LOADER|testimage\.Load"),
    ("builder inputs array: {name,path}", "oci_archive action's declared files", "build-oci-archive inputs_sha256", "invalid names/files; byte/path/undeclared-file controls", r"inputs_sha256|\.inputs\.json|named_inputs|json:\"(?:name|path)\""),
    ("go-third-party-notices and tool module", "this change", "four recipes; Bazel data; go-release-notices; release-build-legion; ci-job-envoy-go-build; release listener/infra/main paths and patch-path", "notices/release/credential/trigger tests", r"go-third-party-notices|go-licenses/go\.(mod|sum)"),
    ("image target shape", "oci_archive replacing step_test --file", "check-image-trigger-paths image_targets", "check-image-trigger-paths.test.sh", r"def image_targets|OciArchive|oci_archive|attr\(dockerfile"),
    ("Dockerfile ARG/RUN text", "four recipes", "trigger/images/tools/bun/gh gates; e2e/tar-pin; ci-job-daemon-go PGDG_KEY_SHA256 reader", "each reader's existing CI test; tar-build wrong pin", r"PGDG_KEY_SHA256|worker\.Dockerfile|merge-window\.Dockerfile|heldportwrapper/Dockerfile|envoy/docker/Dockerfile"),
    ("netaudit-targets.tsv", "19 rows plus two producers", "Go supervisor; merged leg network mode", "window-state cases; missing label refusal", r"netaudit-targets\.tsv|tools/netaudit"),
    ("@image_runtime_inputs", "measured identities; explicit repo_env; repository_ctx.getenv", "only the two oci_archive actions", "lockfile/absence/changed override; unrelated aquery invariant", r"image_runtime_inputs|identity\.json|repository_ctx\.getenv"),
    ("@shfmt_proxy, @shfmt_sumdb, go-proxy-info.lock", "proxy-record from original requests/status/body/SHA256", "repository downloader; unchanged shfmt install; worker module cache", "offline install; zip/mod/info mutation; ambient cache corruption", r"shfmt_proxy|shfmt_sumdb|go-proxy-info\.lock|LEGION_SHFMT_|proxy\.lock\.json|sumdb\.lock\.json|go_module_proxy"),
]

FETCH_PATTERNS = {
    "locked-apt": r"apt-install-locked\.sh",
    "unlocked-apt": r"\bapt(?:-get)?\s+(?:[^;&|]*\s)?(?:install|update)\b",
    "unlocked-apk": r"\bapk\s+add\b",
    "bun-lock": r"\bbun\s+install\b",
    "npm-lock": r"\bnpm\s+ci\b",
    "go-modules": r"\bgo\s+mod\s+download\b",
    "go-licenses": r"go-third-party-notices\.sh\s+--download\b",
    "heldport-go-graph": r"\bgo\s+list\s+-deps\b",
    "go-install": r"\bgo\s+install\b",
    "curl": r"\bcurl\s+(?!--version\b)",
    "wget": r"\bwget\s+(?!--version\b)",
    "git-fetch": r"\bgit\s+fetch\b",
    "python-locked": r"\buv\s+(?:venv|pip\s+install)\b",
}
ASSERT_PATTERNS = {
    "version-command": r"(?:^|[;&|\s])(?:[\w./-]+|\"[^\"]+\")\s+--version\b",
    "go-build": r"\bgo\s+build\b",
    "go-licenses-build": r"go-third-party-notices\.sh\s+--build\b",
    "bun-build": r"\bbun\s+(?:run|pm\s+pack)\b",
    "make": r"(?:^|[;&|\s])make\s",
    "gcloud-install": r"/google-cloud-sdk/install\.sh\b",
    "gcloud-config": r"\bgcloud\s+config\s+(?:set|list|unset)\b",
    "azure-version": r"\baz\s+version\b",
    "user-configuration": r"\b(?:useradd|groupadd|adduser)\b",
    "compileall": r"\bcompileall\b",
    "aws-install": r"\$t/aws/install",
    "browser-launch": r"(?:cli\.js\s+install\s+webkit|webkit\.launch|chromium\s+--version)",
    "agent-browser-placement": r"\btest\s+-s\s+/opt/agent-browser/skill-data/core/SKILL\.md",
}


class Incomplete(Exception):
    pass


def digest(data):
    return hashlib.sha256(data).hexdigest()


def host_command(kind, bazel, startup, flags, analysis):
    return [bazel, *startup, kind, "--config=ci", "--jobs=2", *flags, *analysis, *HOST_QUERIES[kind]]


def unique_object(pairs):
    result = {}
    for key, value in pairs:
        if key in result:
            raise ValueError(f"duplicate object key {key!r}")
        result[key] = value
    return result


def aquery_payload(data, purpose):
    try:
        payload = json.loads(data)
    except ValueError as error:
        raise Incomplete(f"{purpose}: malformed aquery JSON: {error}") from error
    if not isinstance(payload, dict):
        raise Incomplete(f"{purpose}: aquery output is not a JSON object.")
    return payload


def cquery_labels(data, purpose):
    try:
        lines = data.decode("utf-8").splitlines()
    except UnicodeDecodeError as error:
        raise Incomplete(f"{purpose}: cquery output is not UTF-8: {error}") from error
    labels = set()
    for line in lines:
        match = re.fullmatch(r"(.+) \([^()]*\)", line)
        if not match:
            raise Incomplete(f"{purpose}: unreadable cquery label line: {line[:200]}")
        labels.add(canonical_label(match.group(1)))
    return {"lines": lines, "labels": labels}


def host_output(kind, data, purpose):
    return aquery_payload(data, purpose) if kind == "aquery" else cquery_labels(data, purpose)


def load_module(name, path):
    spec = importlib.util.spec_from_file_location(name, path)
    if spec is None or spec.loader is None:
        raise Incomplete(f"Cannot import repository reader: {path}")
    module = importlib.util.module_from_spec(spec)
    sys.modules[name] = module
    spec.loader.exec_module(module)
    return module


def selected_python(text, names, namespace, filename):
    tree = ast.parse(text, filename=filename)
    chosen = []
    found = set()
    for node in tree.body:
        declared = set()
        if isinstance(node, (ast.FunctionDef, ast.ClassDef)):
            declared.add(node.name)
        elif isinstance(node, ast.Assign):
            declared.update(target.id for target in node.targets if isinstance(target, ast.Name))
        if declared & names:
            chosen.append(node)
            found |= declared & names
    if names - found:
        raise Incomplete(f"Repository reader interface changed in {filename}: missing {sorted(names - found)}")
    exec(compile(ast.Module(body=chosen, type_ignores=[]), filename, "exec"), namespace)
    return namespace


def embedded_python(text, path):
    match = re.search(r"^.*python3\s+<<'PY'\n(.*)^PY\s*$", text, re.M | re.S)
    if not match:
        raise Incomplete(f"Cannot find the existing Python reader in {path}")
    return match.group(1)


def canonical_label(label):
    if label.startswith("@@//") or label.startswith("@//"):
        return label[label.index("//"):]
    if label.startswith("//") and ":" not in label:
        return label + ":" + label.rsplit("/", 1)[-1]
    return label


def same_edge(wanted, actual):
    wanted = canonical_label(wanted)
    actual = canonical_label(actual)
    if actual == wanted:
        return True
    if wanted.startswith("@") and not wanted.startswith("@@"):
        repo, suffix = wanted[1:].split("//", 1)
        return bool(re.fullmatch(r"@@?" + re.escape(repo) + r"(?:\+[^/]*)?//" + re.escape(suffix), actual))
    return False


def attributes(rule):
    result = {}
    for attr in rule.get("attribute", []):
        for key in ("stringListValue", "stringValue", "intValue", "booleanValue", "stringDictValue", "stringListDictValue"):
            if key in attr:
                result[attr["name"]] = attr[key]
                break
        else:
            result[attr["name"]] = attr
    return result


def dict_attribute(value):
    if isinstance(value, dict):
        return value
    if isinstance(value, list):
        return {entry.get("key"): entry.get("value") for entry in value if isinstance(entry, dict)}
    return {}


class Inspector:
    def __init__(self, args):
        self.args = args
        self.root = args.root.resolve()
        self.out = args.out.resolve()
        self.started = time.monotonic()
        self.command_bytes = 0
        self.source_bytes = 0
        self.commands = []
        self.problems = []
        self.incomplete = []
        self.texts = {}
        self.file_records = {}
        self.rules = {}
        self.closures = {}
        self.references = {}
        self.rows = []
        self.recipe_rows = []
        self.tracked = []
        self.sources = set()
        self.report = {
            "schema": 1, "mode": args.mode, "plan_sha256": PLAN_SHA256,
            "plan_policy_source": PLAN_SOURCE, "target_list_source": LIST_URI,
            "reference_baseline": BASELINE, "runtime_proof": False,
            "acceptance": "not-established-by-this-static-inspector",
            "native_population_status": "requires-real-c-tests-kept-evidence",
            "spec_sha256": "48500877db25ed2cd9faefa0e33823676d7c7179ab6a68a7f3bafba2de6189d9",
            "verification_sha256": "760a3bc97fbd3900327ca8f6d307198302420fd00ad0396cac9d27ff4ced2c56",
            "host_base_expectation": {"commit": BASELINE, "status": "expectation recorded as data; not evaluated as a pass",
                                      "configurations": {name: {"has_old_image_test_edge": True, "has_archive": False, "has_metadata": False} for name, _, _ in HOST_CONFIGURATIONS}},
            "limits": {"wall_seconds": 1500, "command_seconds": 120,
                       "command_count": 100, "command_stdout_bytes": 24 * MIB,
                       "command_stderr_bytes": MIB, "all_command_bytes": 192 * MIB,
                       "source_bytes": 512 * MIB, "one_source_bytes": 4 * MIB,
                       "tracked_paths": 60000, "report_bytes": 48 * MIB, "host_analysis_manifest_bytes": MIB},
        }

    def missing(self, category, subject, detail):
        entry = {"class": category, "subject": subject, "detail": detail}
        if entry not in self.problems:
            self.problems.append(entry)

    def text(self, path, required=True):
        path = str(path)
        if path in self.texts:
            return self.texts[path]
        source = self.root / path
        try:
            resolved = source.resolve(strict=True)
            if not resolved.is_relative_to(self.root) or not resolved.is_file():
                raise Incomplete(f"Source escapes the checkout or is not regular: {path}")
            size = resolved.stat().st_size
            if size > 4 * MIB or self.source_bytes + size > 512 * MIB:
                raise Incomplete(f"Source read exceeds the declared byte bound: {path}")
            data = resolved.read_bytes()
        except FileNotFoundError:
            if required:
                self.missing("source-input", path, "Required source file is absent.")
            return ""
        self.source_bytes += len(data)
        self.file_records[path] = {"sha256": digest(data), "bytes": len(data)}
        if b"\0" in data:
            self.texts[path] = ""
        else:
            try:
                self.texts[path] = data.decode("utf-8")
            except UnicodeDecodeError:
                self.texts[path] = ""
        return self.texts[path]

    def command(self, argv, purpose):
        if len(self.commands) >= 100 or time.monotonic() - self.started >= 1500:
            raise Incomplete("The command count or wall-time bound was reached.")
        number = len(self.commands) + 1
        stdout = self.out / "queries" / f"{number:03}.stdout"
        stderr = self.out / "queries" / f"{number:03}.stderr"
        record = {"argv": argv, "purpose": purpose,
                  "stdout": str(stdout.relative_to(self.out)), "stderr": str(stderr.relative_to(self.out))}
        self.commands.append(record)
        env = dict(os.environ, PYTHONDONTWRITEBYTECODE="1", GIT_OPTIONAL_LOCKS="0", TMPDIR=str(self.out / "scratch"))
        limit = min(120, 1500 - (time.monotonic() - self.started))
        with stdout.open("wb") as out, stderr.open("wb") as err:
            try:
                process = subprocess.Popen(argv, cwd=self.root, env=env, stdout=out, stderr=err, start_new_session=True)
            except OSError as error:
                record["start_error"] = str(error)
                raise Incomplete(f"Cannot start {argv[0]}: {error}") from error
            deadline = time.monotonic() + limit
            stopped = None
            while True:
                try:
                    process.wait(timeout=0.1)
                    break
                except subprocess.TimeoutExpired:
                    if time.monotonic() >= deadline:
                        stopped = "command deadline"
                    elif stdout.stat().st_size > 24 * MIB or stderr.stat().st_size > MIB:
                        stopped = "command output bound"
                    if stopped:
                        os.killpg(process.pid, signal.SIGKILL)
                        process.wait()
                        break
        record["exit"] = process.returncode
        for key, path in (("stdout", stdout), ("stderr", stderr)):
            size = path.stat().st_size
            self.command_bytes += size
            record[key + "_bytes"] = size
            if size <= 24 * MIB:
                record[key + "_sha256"] = digest(path.read_bytes())
        if stopped or stdout.stat().st_size > 24 * MIB or stderr.stat().st_size > MIB or self.command_bytes > 192 * MIB:
            raise Incomplete(f"{purpose}: {stopped or 'aggregate output bound'}")
        if process.returncode:
            detail = stderr.read_text(errors="replace")[-2000:]
            raise Incomplete(f"{purpose}: exit {process.returncode}: {detail}")
        return stdout.read_bytes()

    def query(self, text, output="label_kind"):
        argv = [self.args.bazel, *self.args.bazel_startup_arg, "query", "--noshow_progress", "--noshow_loading_progress", "--lockfile_mode=error", "--order_output=no", f"--output={output}", text]
        return self.command(argv, f"query {text}").decode("utf-8")

    def readers(self):
        import yaml
        sys.path[:0] = [str(self.root / ".github/scripts"), str(self.root / "bazel")]
        self.images = load_module("ci_images", self.root / ".github/scripts/ci_images.py")
        self.paths = load_module("workflow_paths", self.root / ".github/scripts/workflow_paths.py")
        self.patterns = load_module("bazel_patterns", self.root / "bazel/bazel_patterns.py")
        self.coverage = load_module("inventory_repository_coverage", self.root / "bazel/coverage-list.py")
        self.checkout = self.coverage.Checkout(self.root)
        self.image_scan = selected_python(
            embedded_python(self.text(".github/scripts/check-ci-images.sh"), "check-ci-images.sh"),
            {"VARIABLE", "ASSIGNMENT", "STRING", "FETCH_VERBS", "IMAGE_FROM", "STEP_EXPRESSION", "SERVICE_IMAGE_IF", "LineLoader", "Mapping", "_mapping_with_line", "line_of", "key_line", "one_line", "reads_as_reference", "unquote", "locate", "strip_comment", "shell_lines", "fetches", "scan_source", "scan_shell", "scan_workflow", "expand"},
            {"re": re, "Path": Path, "yaml": yaml, "split_reference": self.images.split_reference,
             "REGISTRY": "the declared registry", "CI_IMAGES": ".github/ci-images.yaml",
             "problems": [], "used_image_from": set(), "note": self.image_note},
            ".github/scripts/check-ci-images.sh:embedded-python",
        )
        self.image_scan["LineLoader"].add_constructor(
            yaml.resolver.BaseResolver.DEFAULT_MAPPING_TAG, self.image_scan["_mapping_with_line"]
        )
        self.context_scan = selected_python(
            embedded_python(self.text(".github/scripts/check-image-trigger-paths.sh"), "check-image-trigger-paths.sh"),
            {"Unreadable", "parents", "context_files"},
            {"re": re, "posixpath": posixpath, "FILES": self.tracked, "glob_regex": self.paths.glob_regex},
            ".github/scripts/check-image-trigger-paths.sh:embedded-python",
        )
        self.names = selected_python(
            self.text(".github/scripts/go_name_lists.py"), {"GO_TEST_FUNC", "go_code_only", "tests_of"},
            {"re": re}, ".github/scripts/go_name_lists.py:selected-source-readers",
        )
        for path in (".github/scripts/ci_images.py", ".github/scripts/workflow_paths.py", "bazel/bazel_patterns.py", "bazel/coverage-list.py", "bazel/tools/defs.bzl", "bazel/tools/with-tools.sh", "bazel/go/defs.bzl", "bazel/bun/defs.bzl", "bazel/sh/defs.bzl", "bazel/oci/defs.bzl", "MODULE.bazel", ".bazelrc", ".github/ci/configurations.json"):
            self.text(path)

    def input(self):
        data = self.args.targets.read_bytes()
        if len(data) > MIB:
            raise Incomplete("The target-list input exceeds one MiB.")
        document = json.loads(data)
        if not isinstance(document, dict) or not isinstance(document.get("targets"), list):
            raise Incomplete("--targets must be the approved JSON object with its targets array.")
        self.targets = document["targets"]
        labels = [entry.get("label") for entry in self.targets if isinstance(entry, dict)]
        if len(labels) != 19 or len(set(labels)) != 19 or any(not isinstance(label, str) or not re.fullmatch(r"//[\w./-]+:[\w.+-]+", label) for label in labels):
            raise Incomplete("The input must contain 19 distinct, explicit main-repository labels.")
        for label in labels:
            key = tuple(label[2:].split(":", 1))
            if key not in REQUIREMENTS:
                raise Incomplete(f"The input row has no approved v40 requirement policy: {label}")
        self.labels = labels
        self.report["target_list"] = {"sha256": digest(data), "bytes": len(data), "rows": self.targets}
        self.report["checked_out_head"] = self.command(["git", "rev-parse", "HEAD"], "record checkout commit").decode().strip()
        if self.args.expected_head and self.report["checked_out_head"] != self.args.expected_head:
            raise Incomplete(f"Checkout head is {self.report['checked_out_head']}, not --expected-head {self.args.expected_head}.")
        raw = self.command(["git", "ls-files", "--cached", "-z"], "enumerate checkout source paths")
        self.tracked = sorted(set(raw.decode().rstrip("\0").split("\0")))
        if len(self.tracked) > 60000 or any(Path(path).is_absolute() or ".." in Path(path).parts for path in self.tracked):
            raise Incomplete("The tracked-file inventory exceeds its bound or contains an unclean path.")

    def declarations(self):
        packages = sorted({label.split(":", 1)[0] for label in self.labels + list(PRODUCERS)})
        text = self.query("set(" + " ".join(package + ":*" for package in packages) + ")", "streamed_jsonproto")
        for line in text.splitlines():
            item = json.loads(line)
            if item.get("type") == "RULE" and item.get("rule"):
                rule = item["rule"]
                name = canonical_label(rule["name"])
                self.rules[name] = {"kind": rule["ruleClass"], "attributes": attributes(rule), "raw": rule}
        for label in self.labels + list(PRODUCERS):
            if label not in self.rules:
                self.missing("archive-producer" if label in PRODUCERS else "target-declaration", label, "Expected declaration is absent. No query of an absent label was attempted.")
                self.closures[label] = {"labels": [], "sources": [], "generated": [], "external": []}
                continue
            records = self.query(f"deps({label})")
            closure = {"labels": [], "sources": [], "generated": [], "external": []}
            for line in records.splitlines():
                kind, separator, target = line.rpartition(" ")
                if not separator or not target.startswith(("//", "@")):
                    raise Incomplete(f"Unreadable label_kind record for {label}: {line[:200]}")
                target = canonical_label(target)
                closure["labels"].append(target)
                if target.startswith("@"):
                    closure["external"].append(target)
                elif kind == "source file":
                    path = self.patterns.path_of(target)
                    if path:
                        closure["sources"].append(path)
                        self.sources.add(path)
                elif kind == "generated file":
                    closure["generated"].append(target)
            self.closures[label] = {key: sorted(set(value)) for key, value in closure.items()}
            self.text(label[2:].split(":", 1)[0] + "/BUILD.bazel")
        existing_public = [label for label in self.labels if label in self.rules]
        if existing_public:
            self.query("set(" + " ".join(existing_public) + ")", "build")
            self.report["public_build_declarations"] = self.commands[-1]

    def executable_rule(self, label):
        chain, seen = [], set()
        current = label
        while current in self.rules:
            if current in seen:
                raise Incomplete(f"Wrapper cycle at {label}")
            seen.add(current)
            rule = self.rules[current]
            chain.append({"label": current, "kind": rule["kind"], "attributes": rule["attributes"]})
            env = dict_attribute(rule["attributes"].get("env", {}))
            wrapped = env.get("LEGION_WRAPPED_TEST", "")
            match = re.fullmatch(r"\$\((?:rlocationpath|rootpath)\s+([^ )]+)\)", wrapped)
            if not match:
                break
            current = canonical_label(match.group(1))
            if current.startswith(":"):
                current = label.split(":", 1)[0] + current
            if current not in self.rules:
                if current in ("//bazel/bun:runner.sh", "//bazel/sh:checkout.sh"):
                    break
                raise Incomplete(f"Cannot inspect the wrapped executable {current} of {label}")
        return chain, current

    def population(self, label, chain, executable):
        package, name = label[2:].split(":", 1)
        last = chain[-1]
        attrs = last["attributes"]
        srcs = attrs.get("srcs", [])
        args = attrs.get("args", [])
        files = self.closures[label]["sources"]
        chosen = []
        framework = "step/harness"
        effective_srcs = srcs
        if executable in ("//bazel/bun:runner.sh", "//bazel/sh:checkout.sh"):
            effective_srcs = [executable]
            attrs = chain[0]["attributes"]
            args = attrs.get("args", [])
        if last["kind"] == "go_test":
            framework = "go"
            chosen = [self.patterns.path_of(source) for source in srcs if source.endswith("_test.go") and self.patterns.path_of(source)]
        elif effective_srcs == ["//bazel/bun:runner.sh"]:
            framework = "bun"
            split = args.index("--") if "--" in args else len(args)
            if len(args) < 3 or "--junit" not in args[:split]:
                raise Incomplete(f"The Bun row's native invocation cannot be read: {label}")
            directory = posixpath.normpath(args[2])
            words = self.coverage.bun_words(self.checkout, directory, args[split + 1:])
            if words is None:
                raise Incomplete(f"The Bun command has no readable bun test population: {label}")
            chosen = sorted(self.coverage.bun_tests(directory, words, files))
        else:
            raw_rule = {"kind": last["kind"], "srcs": effective_srcs, "data": [], "args": args}
            if effective_srcs == ["//bazel/sh:checkout.sh"]:
                decoded = self.coverage.checkout_command(raw_rule)
                if decoded:
                    directory, command = decoded
                    for word in command:
                        path = posixpath.normpath(posixpath.join(directory, word))
                        if path in files and path.endswith((".sh", ".py", ".ts")):
                            chosen.append(path)
            else:
                for value in args:
                    if value in files and value.endswith((".sh", ".py", ".ts")):
                        chosen.append(value)
        records = []
        for path in sorted(set(chosen)):
            text = self.text(path)
            markers = []
            if framework == "go":
                code = self.names["go_code_only"](text)
                markers += [{"line": text.count("\n", 0, offset) + 1, "kind": "top-level", "name": test} for offset, test in self.names["tests_of"](code)]
                for number, line in enumerate(text.splitlines(), 1):
                    if re.search(r"\b(?:[A-Za-z_]\w*\.Run|[A-Za-z_]\w*\.Skip\w*)\s*\(|\"(?:step_|control_)[^\"]+\"|//go:build", line):
                        markers.append({"line": number, "kind": "subtest-expression/table/skip/constraint", "source": line.strip()})
            elif framework == "bun":
                for number, line in enumerate(text.splitlines(), 1):
                    if re.search(r"\b(?:test|it|describe)(?:\.(?:skip|todo|each|only|if|skipIf))?\s*\(|process\.getuid|process\.getgid", line):
                        markers.append({"line": number, "kind": "source-expression-not-native-case", "source": line.strip()})
            else:
                for number, line in enumerate(text.splitlines(), 1):
                    if re.search(r"PASS:|FAIL:|\bok\b|\bnot ok\b|case:|^\s*(?:test_|case_|group_)\w+|assert|--groups|--parts|skip", line, re.I):
                        markers.append({"line": number, "kind": "harness-source-candidate", "source": line.strip()})
            records.append({"file": path, "sha256": self.file_records.get(path, {}).get("sha256"), "markers": markers})
        return {"framework": framework, "selected_source_files": records,
                "possible_browser_spec_files": [path for path in files if path.startswith(package + "/") and path.endswith((".spec.ts", ".spec.tsx"))],
                "source_candidate_count": sum(len(record["markers"]) for record in records),
                "native_case_count": None, "native_cases": None,
                "native_status": "not-observed; source markers are not native cases",
                "required_evidence": "Original native command/configuration/platform, complete terminal case identities/outcomes and uncached public-label BEP/test.log/XML binding in c-tests-kept. Preserve every run/shard/attempt and skip condition."}

    def target_rows(self):
        configurations = list(self.patterns.pattern_sets(str(self.root)))
        graph = self.patterns.Graph(self.labels)
        for original in self.targets:
            label = original["label"]
            package, name = label[2:].split(":", 1)
            identities, tools, window, architecture = REQUIREMENTS[(package, name)]
            expected_ids = identities.split()
            row = {"label": label, "input_row": original, "required_identities": expected_ids,
                   "required_tools": tools.split(), "window": window, "reference_architecture": architecture,
                   "declaration": self.rules.get(label), "configured_populations": []}
            for caller, unit, patterns, pattern_set, config in configurations:
                selected = graph.evaluate(patterns)
                if selected is None:
                    raise Incomplete(f"The configured patterns have an unsupported shape in {config['name']}")
                if label in selected:
                    row["configured_populations"].append({"name": config["name"], "caller": caller, "unit": unit,
                        "architecture": config["architecture"], "execution": config["execution"],
                        "command": config["command"], "flags": config["flags"], "executor": config["executor"],
                        "pattern_set": pattern_set, "configuration": config})
            if not row["configured_populations"]:
                self.missing("configured-population", label, "No configured source population reaches this row.")
            if label not in self.rules:
                row["source_population"] = {"native_status": "unknown: target missing", "native_case_count": None}
                self.rows.append(row)
                continue
            attrs = self.rules[label]["attributes"]
            tags = attrs.get("tags", [])
            inherited = attrs.get("env_inherit", [])
            row["original_tags"] = tags
            row["env_inherit"] = inherited
            row["compatibility"] = {key: value for key, value in attrs.items() if "compatible" in key or key in ("size", "timeout", "shard_count", "flaky", "exec_properties")}
            row["closure"] = self.closures[label]
            for identity in expected_ids:
                if "LEGION_ID_" + identity not in inherited:
                    self.missing("runtime-identity-declaration", label, "Missing env_inherit LEGION_ID_" + identity)
            if "LEGION_RUNNER_TOOLS" not in inherited:
                self.missing("runner-tools-declaration", label, "Missing per-target env_inherit LEGION_RUNNER_TOOLS (global ci test_env forwarding is recorded separately).")
            for key in ("LEGION_SERVICE_IMAGES", "LEGION_SERVICE_SETTINGS"):
                if key in inherited:
                    self.missing("service-input-precedence", label, f"env_inherit {key} overrides the service rc file.")
            if "daily-compare" not in tags:
                self.missing("daily-registration", label, "Missing public daily-compare tag; adding it waits for the actual cut gate.")
            if "external" not in tags:
                self.missing("preserved-tags", label, "Original external protection is absent.")
            chain, executable = self.executable_rule(label)
            row["wrapper_chain"] = chain
            row["source_population"] = self.population(label, chain, executable)
            closure = self.closures[label]["labels"]
            for tool in tools.split():
                for edge in TOOL_EDGES[tool]:
                    if not any(same_edge(edge, actual) for actual in closure):
                        self.missing("declared-tool", label, f"Missing {tool} dependency {edge}")
            if package == "packages/claude-envoy" and name in ("bun_test", "bun_test_alone") and "cpu:4" not in tags:
                self.missing("preserved-isolation", label, "Missing cpu:4.")
            if name == "realhub_test":
                if "exclusive" not in tags:
                    self.missing("preserved-isolation", label, "Missing exclusive.")
                if not any("os:linux" in str(value) for value in row["compatibility"].values()):
                    self.missing("public-compatibility", label, "The public rule has no Linux compatibility constraint.")
            if tools and len(chain) == 1 and chain[0]["kind"] == "go_test":
                self.missing("tool-wrapper", label, "The public Go target has no declared-tools wrapper.")
            if name == "smoke_test" and dict_attribute(attrs.get("env", {})).get("TESTCONTAINERS_RYUK_DISABLED") != "true":
                self.missing("archive-consumer", label, "Missing TESTCONTAINERS_RYUK_DISABLED=true.")
            if name in ("smoke_image", "smoke_test", "heldport_image", "host_test"):
                archive = "//packages/envoy:smoke_image_archive" if name.startswith("smoke") else "//packages/envoy/infra/host/heldportwrapper:heldport_image_archive"
                for edge in (archive, LOADER):
                    if not any(same_edge(edge, actual) for actual in closure):
                        self.missing("archive-consumer", label, f"Missing declared archive/loader edge {edge}")
                for output in PRODUCERS[archive]:
                    if not any(actual.rsplit(":", 1)[-1] == output for actual in self.closures[label]["generated"]):
                        self.missing("archive-consumer", label, f"Missing generated output {output}")
            self.rows.append(row)
        self.report["rows"] = self.rows
        self.report["archive_producers"] = []
        for label, outputs in PRODUCERS.items():
            rule = self.rules.get(label)
            record = {"label": label, "required_outputs": outputs, "declaration": rule, "closure": self.closures.get(label)}
            self.report["archive_producers"].append(record)
            if not rule:
                continue
            attrs = rule["attributes"]
            for tag in ("no-cache", "no-sandbox", "requires-network"):
                if tag not in attrs.get("tags", []):
                    self.missing("archive-producer-semantics", label, f"Missing producer tag {tag}.")
            if "external" in attrs.get("tags", []):
                self.missing("archive-producer-semantics", label, "Non-test producer gained external.")
            if rule["kind"] != "oci_archive":
                self.missing("archive-producer", label, f"Expected oci_archive, found {rule['kind']}.")
            for output in outputs:
                if output not in str(attrs):
                    self.missing("archive-producer", label, f"Missing output declaration {output}.")
            if "image_runtime_inputs" not in str(attrs.get("identity", "")):
                self.missing("image-identity-repository", label, "Producer identity is not declared from @image_runtime_inputs.")
            if label.endswith(":heldport_image_archive") and not same_edge("//packages/envoy:smoke_image_archive", str(attrs.get("base", ""))):
                self.missing("archive-producer-base", label, "Held-port producer does not declare the smoke archive as its base.")

    def image_note(self, path, line, value, how):
        kind = "local-output" if any(value.startswith(prefix) for prefix in ("legion-envoy-smoke:", "legion-envoy-smoke-heldport:", "legion-merge-window:")) else "registry"
        key = (str(path), line, value, how)
        self.references[key] = {"file": str(path), "line": line, "reference": value, "kind": kind,
                                "how": how, "scope": "declared-source-candidate",
                                "digest_pinned": bool(self.images.split_reference(value) and self.images.split_reference(value)[3])}

    def reference(self, path, line, raw, stages, how, defaults):
        expanded = self.image_scan["expand"](raw, defaults)
        if expanded.lower() in stages or expanded.isdigit():
            kind = "stage-alias"
        elif expanded == "scratch":
            kind = "scratch"
        elif any(name in LOCAL_IMAGE_NAMES for name in self.image_scan["VARIABLE"].findall(expanded)) or expanded.startswith("oci-layout://"):
            kind = "local-output"
        elif "$" in expanded:
            kind = "unresolved"
        else:
            kind = "registry"
        parts = self.images.split_reference(expanded) if kind == "registry" else None
        record = {"file": path, "line": line, "reference": raw, "expanded": expanded,
                  "kind": kind, "how": how, "scope": "dockerfile-instruction",
                  "digest_pinned": bool(parts and parts[3])}
        self.references[(path, line, raw, how)] = record
        if kind == "registry" and not record["digest_pinned"]:
            self.missing("registry-image-digest", f"{path}:{line}", f"Unpinned or unreadable {how} reference: {expanded}")
        elif kind == "unresolved":
            self.missing("image-reference-resolution", f"{path}:{line}", f"Unresolved {how} reference: {expanded}")
        return record

    def recipes(self):
        for path, owner in RECIPES.items():
            text = self.text(path)
            if not text:
                continue
            instructions = list(self.paths.dockerfile_instructions(text))
            stages, defaults = set(), {}
            stage = "<global>"
            rows, context_inputs = [], set()
            stage_inputs = {}
            ignore = path + ".dockerignore" if path + ".dockerignore" in self.tracked else ".dockerignore"
            ignored = self.paths.dockerignore_filter(str(self.root / ignore) if ignore in self.tracked else None)
            context_inputs.update([path, ignore] if ignore in self.tracked else [path])
            acquisition_seen, probe_seen = set(), False
            for number, command, body in instructions:
                if command == "ARG":
                    name, equal, value = body.partition("=")
                    if equal:
                        defaults[name] = value.strip("\"'")
                if command == "FROM":
                    words = shlex.split(body)
                    rest = [word for word in words if not word.startswith("--")]
                    if not rest:
                        raise Incomplete(f"Empty FROM at {path}:{number}")
                    self.reference(path, number, rest[0], stages, "FROM", defaults)
                    stage = rest[2].lower() if len(rest) >= 3 and rest[1].lower() == "as" else f"stage@{number}"
                    inherited_inputs = stage_inputs.get(rest[0].lower(), [])
                    stage_inputs[stage] = list(inherited_inputs)
                    stages.add(stage)
                for source in re.findall(r"--from=([^\s]+)|--mount=[^\s]*\bfrom=([^,\s]+)", body):
                    self.reference(path, number, next(value for value in source if value), stages, f"{command} from", defaults)
                source_specs = []
                if command in ("COPY", "ADD"):
                    operands = self.paths.copy_operands(body)
                    if operands:
                        source_specs += operands[0]
                        stage_inputs.setdefault(stage, []).extend(operands[0])
                    if command == "ADD" and re.search(r"https?://", body):
                        rows.append({"file": path, "line": number, "stage": stage, "instruction": "ADD", "text": body,
                                     "classification": "remote-ADD-needs-reviewed-content-binding"})
                        if "--checksum=sha256:" not in body:
                            self.missing("acquisition-binding", f"{path}:{number}", "Remote ADD lacks an explicit SHA-256 binding.")
                elif command == "RUN":
                    source_specs += [source for source, _ in self.paths.bind_mounts(body)]
                for source in source_specs:
                    try:
                        context_inputs.update(self.context_scan["context_files"](".", source, ignored))
                    except self.context_scan["Unreadable"] as error:
                        self.missing("recipe-context", f"{path}:{number}", str(error))
                if command != "RUN":
                    continue
                flags = re.match(r"^(?:--\S+\s+)*", body).group()
                shell = body[len(flags):]
                network = re.search(r"(?:^|\s)--network=([^\s]+)", flags)
                mode = network.group(1) if network else "default"
                fetch = [name for name, pattern in FETCH_PATTERNS.items() if re.search(pattern, shell)]
                assertions = [name for name, pattern in ASSERT_PATTERNS.items() if re.search(pattern, shell)]
                corepack = bool(re.search(r"\bpnpm\s+--version\b", shell) and re.search(r"\bpnpx\s+--help\b", shell))
                if corepack:
                    classification = "declared-fetch-assertion-needs-reachable/refused-controls"
                    extra = re.findall(r"\b([\w./-]+)\s+--version\b", shell)
                    if any(Path(value).name not in ("pnpm", "yarn", "yarnpkg") for value in extra):
                        self.missing("mixed-assertion-run", f"{path}:{number}", "An unrelated version command shares Corepack's acquisition RUN.")
                    for pin in ("COREPACK_PNPM", "COREPACK_YARN", "COREPACK_HOME"):
                        if pin not in shell:
                            self.missing("acquisition-binding", f"{path}:{number}", f"Corepack RUN lacks {pin}.")
                elif fetch and assertions:
                    classification = "mixed-acquisition-and-assertion"
                    self.missing("mixed-assertion-run", f"{path}:{number}", f"Acquisition {fetch} shares RUN with assertions {assertions}.")
                elif fetch:
                    classification = "acquisition-candidate"
                else:
                    classification = "restricted-assertion/configuration"
                    if mode != "none":
                        self.missing("restricted-run-network", f"{path}:{number}", "Non-acquisition RUN lacks --network=none.")
                if fetch or corepack:
                    acquisition_seen.add(stage)
                if "netprobe.sh" in shell:
                    if mode == "none" and stage in acquisition_seen:
                        probe_seen = True
                    else:
                        self.missing("committed-recipe-probe", f"{path}:{number}", "Probe is not restricted after an acquisition in its stage.")
                if "agent-browser-placement" in assertions and "netprobe.sh" not in shell:
                    self.missing("committed-recipe-probe", f"{path}:{number}", "Approved agent-browser placement probe is absent.")
                if "unlocked-apt" in fetch and "locked-apt" not in fetch or "unlocked-apk" in fetch:
                    self.missing("acquisition-binding", f"{path}:{number}", "Raw apt/apk acquisition is not bound by the approved lock/image form.")
                if "bun-lock" in fetch and "--frozen-lockfile" not in shell:
                    self.missing("acquisition-binding", f"{path}:{number}", "Bun acquisition lacks --frozen-lockfile.")
                if "python-locked" in fetch and "pip install" in shell and "--require-hashes" not in shell:
                    self.missing("acquisition-binding", f"{path}:{number}", "Python acquisition lacks --require-hashes.")
                if ("curl" in fetch or "wget" in fetch) and not re.search(r"sha(?:256|512)sum|notices\.lock", shell + " " + flags):
                    self.missing("acquisition-binding", f"{path}:{number}", "Fetch has no visible checksum check or notices.lock binding.")
                binding_forms = []
                if "locked-apt" in fetch:
                    binding_forms.append("b: fixed snapshot/package closure and SHA-256s; PGDG uses exact archive versions")
                if any(value in fetch for value in ("bun-lock", "npm-lock", "go-modules", "go-licenses", "heldport-go-graph", "python-locked", "git-fetch")):
                    binding_forms.append("a: copied lock/module sums/hashed requirements/commit")
                if any(value in fetch for value in ("curl", "wget")):
                    binding_forms.append("a/c: declared checksum and fixed address or notices.lock commit")
                if corepack:
                    binding_forms.append("a: Corepack default pins with content hashes, fresh COREPACK_HOME, real reachable/refused controls required")
                rows.append({"file": path, "line": number, "stage": stage, "instruction": command,
                             "network": mode, "classification": classification, "fetch_signals": fetch,
                             "assertion_signals": assertions, "text": body, "binding_forms": binding_forms,
                             "binding_source_specs_before_run": sorted(set(stage_inputs.get(stage, []) + source_specs)),
                             "content_identity_tokens": sorted(set(re.findall(r"\b[A-Z][A-Z0-9_]*(?:SHA256|SHA512|COMMIT)\b|\bCOREPACK_(?:PNPM|YARN)\b", body))),
                             "classification_basis": "bounded static command recognizers; not execution or a shell semantic proof"})
            if not probe_seen:
                self.missing("committed-recipe-probe", path, "No restricted probe after an acquisition was found.")
            closure_sources = set(self.closures.get(owner, {}).get("sources", []))
            # At the base the old image test holds the context, but it does not declare an archive.
            fallback_owner = {"//packages/envoy:smoke_image_archive": "//packages/envoy:smoke_image",
                              "//packages/envoy/infra/host/heldportwrapper:heldport_image_archive": "//packages/envoy/infra/host/heldportwrapper:heldport_image"}.get(owner)
            compared_owner = owner
            if owner not in self.rules and fallback_owner:
                compared_owner = fallback_owner
                closure_sources = set(self.closures.get(fallback_owner, {}).get("sources", []))
            for missing in sorted(context_inputs - closure_sources):
                self.missing("recipe-declared-context", compared_owner, "Missing source input " + missing)
            self.recipe_rows.append({"file": path, "sha256": self.file_records[path]["sha256"], "intended_owner": owner,
                                     "context_comparison_owner": compared_owner, "dockerignore": ignore,
                                     "context_inputs": sorted(context_inputs), "runs": rows,
                                     "committed_probe_found": probe_seen})
        self.report["recipes"] = self.recipe_rows

    def image_sources(self):
        consumed = {path: [] for path in self.sources}
        for label, closure in self.closures.items():
            for path in closure["sources"]:
                consumed.setdefault(path, []).append(label)
        scan_paths = [path for path in consumed if path.endswith((".go", ".ts", ".tsx", ".sh", ".yaml", ".yml", ".bzl", ".bazel"))]
        for path in sorted(scan_paths):
            text = self.text(path)
            if not text:
                continue
            self.image_scan["scan_source"](Path(path), text.splitlines())
            if path.endswith(".sh"):
                self.image_scan["scan_shell"](Path(path), text, 1, text.splitlines())
            elif path.endswith((".yaml", ".yml")):
                self.image_scan["scan_workflow"](Path(path), text.splitlines())
        for row in self.rows:
            attrs = (row.get("declaration") or {}).get("attributes", {})
            for argument in attrs.get("args", []):
                self.image_scan["scan_source"](Path(row["label"]), [argument])
            for config in row["configured_populations"]:
                for flag in config["flags"]:
                    _, _, value = flag.partition("=")
                    _, _, value = value.partition("=")
                    if self.image_scan["reads_as_reference"](value):
                        self.image_note(config["executor"]["workflow"], 0, value, "configured invocation flag")
        for reference in self.references.values():
            reference["declared_consumers"] = sorted(consumed.get(reference["file"], []))
        self.report["image_references"] = sorted(self.references.values(), key=lambda row: (row["file"], row["line"], row["reference"], row["how"]))
        self.report["image_variable_provenance"] = [{"file": key[0], "variable": key[1], "existing_gate_explanation": value} for key, value in self.image_scan["IMAGE_FROM"].items() if key in self.image_scan["used_image_from"]]
        self.report["image_reader_unresolved_commands"] = self.image_scan["problems"]
        self.report["registry_copy_purpose_inventory"] = {
            "approved_class_inventory": "No registry-copy observer among the 19 rows. tools_test's unchanged ShellCheck pull is fixture acquisition; its Sqruff integration gate remains unchanged.",
            "source_purpose_review": "Required for every remaining dynamic command and source candidate. No runtime registry observation was executed.",
        }
        self.report["image_reference_limitations"] = [
            "Source-closure strings include fixtures, fake commands and unused branches. They are candidates, not proof of a registry read.",
            "Definite Dockerfile FROM/COPY/RUN-from references are classified separately as registry/local-output/stage-alias/scratch/unresolved.",
            "Local producer tags and Compose ENVOY_IMAGE_TAG are not registry pins or archive edges.",
            "Every remaining dynamic image command needs c-digests source review and native evidence. No absence of egress is inferred.",
        ]

    def bindings(self):
        expected = set(identity for row in self.rows for identity in row["required_identities"])
        source_files = [path for path in self.tracked if path.startswith("tools/runtimeids/") and path.endswith(".go") and not path.endswith("_test.go")]
        implemented = set()
        evidence = []
        for path in source_files:
            text = self.text(path)
            for number, line in enumerate(text.splitlines(), 1):
                if re.search(r"\bcase\s+\"[A-Z_]+\"", line):
                    names = re.findall(r'"([A-Z_]+)"', line)
                    implemented.update(names)
                    evidence.append({"file": path, "line": number, "names": names})
        for name in sorted(expected - implemented):
            self.missing("runtime-identity-producer", "tools/runtimeids", "Missing measurement switch case " + name)
        module = self.text("MODULE.bazel")
        bindings = []
        for repo in ("shfmt_proxy", "shfmt_sumdb", "image_runtime_inputs"):
            declared = bool(re.search(r'\bname\s*=\s*"' + re.escape(repo) + r'"|\buse_repo\([^)]*"' + re.escape(repo) + r'"', module, re.S))
            bindings.append({"repository": "@" + repo, "module_declaration_found": declared})
            if not declared:
                self.missing("shfmt-repository-binding" if repo.startswith("shfmt") else "image-identity-repository", "@" + repo, "No repository declaration is bound in MODULE.bazel.")
        self.report["identity_implementation"] = {"required": sorted(expected), "source_switch_cases": sorted(implemented), "evidence": evidence, "runtime_measurement": "not-executed"}
        self.report["repository_bindings"] = bindings
        self.report["acquisition_source_inputs"] = []
        for path in self.tracked:
            if (path.startswith(("scripts/e2e/lib/shfmt/", "scripts/go-licenses/", "packages/daemon/docker/gopls/", "packages/daemon/docker/apt/", "packages/envoy/docker/apt/")) and path.endswith((".json", ".lock", ".request", ".mod", ".sum"))) or path in ("packages/daemon/docker/notices.lock", "packages/daemon/docker/go-proxy-info.lock"):
                self.text(path)
                self.report["acquisition_source_inputs"].append({"file": path, **self.file_records.get(path, {})})

    def shared_shapes(self):
        compiled = [(entry, re.compile(entry[4])) for entry in SHAPES]
        records = [{"shape": entry[0], "planned_writers": entry[1], "planned_readers": entry[2], "planned_tests": entry[3], "observed_source_mentions": []} for entry, _ in compiled]
        paths = [path for path in self.tracked if path.endswith((".go", ".sh", ".py", ".bzl", ".bazel", ".ts", ".tsx", ".mjs", ".yaml", ".yml", ".request")) or Path(path).name in ("BUILD", "MODULE.bazel")]
        for path in paths:
            if any(part in ("testdata", "fixtures", "node_modules", ".codegraph") for part in Path(path).parts):
                continue
            text = self.text(path, required=False)
            for number, line in enumerate(text.splitlines(), 1):
                for index, (_, pattern) in enumerate(compiled):
                    if pattern.search(line):
                        role = "test" if re.search(r"(?:_test\.go|\.test\.[^/]+|_test\.sh)$", path) else "source-mention-needs-role-review"
                        records[index]["observed_source_mentions"].append({"file": path, "line": number, "role": role, "source": line.strip()})
        self.report["shared_shapes"] = records
        self.report["shared_shape_limitations"] = "Plan roles are recorded separately from lexical source mentions. Mentions are not a call graph or proof that every reader/writer executes. Fixture contents are represented by their declared source paths and hashes, not searched for fictitious production readers."

    def network(self):
        paths = [path for path in self.tracked if path.startswith("tools/netaudit/") and path.endswith(".go")]
        registration = [path for path in self.tracked if Path(path).name == "netaudit-targets.tsv"]
        events = {event: [] for event in NETWORK_EVENTS}
        for path in paths:
            for number, line in enumerate(self.text(path).splitlines(), 1):
                for event in events:
                    if re.search(r'"' + re.escape(event) + r'"', line):
                        events[event].append({"file": path, "line": number, "source": line.strip()})
        if not paths:
            self.missing("network-audit-controller", "tools/netaudit", "Go supervisor/launcher/shim sources are absent.")
        if len(registration) != 1:
            self.missing("network-audit-registration", "netaudit-targets.tsv", f"Expected one registration file, found {len(registration)}.")
        registered = []
        if len(registration) == 1:
            for line in self.text(registration[0]).splitlines():
                if line.strip() and not line.lstrip().startswith("#"):
                    registered += re.findall(r"//[^\s:]+:[^\s]+", line)
            expected = set(self.labels) | set(PRODUCERS)
            counts = collections.Counter(registered)
            for label in sorted(expected):
                if counts[label] != 1:
                    self.missing("network-audit-registration", label, f"Expected one registration row, found {counts[label]}.")
            for label in sorted(set(registered) - expected):
                self.missing("network-audit-registration", label, "Registration is outside the approved 19 rows plus two producers.")
        if paths:
            for event, hits in events.items():
                if not hits:
                    self.missing("network-audit-event", event, "No literal event/command declaration found in Go sources; source review is required.")
        self.report["network_inventory"] = {
            "states": NETWORK_STATES, "commands_and_events": events, "required_events": NETWORK_EVENTS,
            "registration_files": registration, "registered_labels": registered,
            "probe_phases": ["before", "during", "after"],
            "probe_destination": "ghcr.io:443; IPv4/IPv6 resolved before arm",
            "probe_scopes": ["attached runner", "Docker daemon pull", "bridge container", "host-network container", "UDP and TCP resolver queries from attached target"],
            "build_window": "cgroup OUTPUT rejection only; no daemon/DOCKER-USER rule; committed non-acquisition --network=none; DOCKER-USER and FORWARD unchanged",
            "runtime_window": "reject target/daemon/containerd/container outside OUTPUT and bridge uplink forwarding on IPv4/IPv6; reject target resolver:53 before local accepts; exempt only recorded unrelated source cgroups",
            "fixture_window": "only tools_test exact ShellCheckImage pull; one single-use interval; close/readback before first container and pull status return; no case event inside",
            "required_canaries": NETWORK_CANARIES, "required_refusals": NETWORK_REFUSALS,
            "tested_kernel_or_container_facts": [], "runtime_status": "not-executed",
        }

    def host_imports(self):
        self.machine = platform.machine()
        self.architecture = MACHINE_ARCHITECTURES.get(self.machine)
        if not self.architecture:
            raise Incomplete(f"No host analysis architecture is known for machine {self.machine!r}.")
        self.imported = {}
        if not self.args.host_analysis_dir:
            return
        wanted = {name: (architecture, flags) for name, architecture, flags in HOST_CONFIGURATIONS if architecture != self.architecture}
        (other,) = {architecture for architecture, _ in wanted.values()}
        head = self.report["checked_out_head"]
        try:
            directory = self.args.host_analysis_dir.resolve(strict=True)
        except (OSError, RuntimeError) as error:
            raise Incomplete(f"--host-analysis-dir is unreadable: {error}") from error
        if not directory.is_dir():
            raise Incomplete(f"--host-analysis-dir is not a directory: {directory}")
        evidence = self.out / "queries" / "imported"
        evidence.mkdir()
        manifest = self.imported_file(directory, evidence, "host-analyses.json", MIB)
        try:
            document = json.loads(manifest.pop("data"), object_pairs_hook=unique_object)
        except ValueError as error:
            raise Incomplete(f"host-analyses.json is malformed JSON: {error}") from error
        if (not isinstance(document, dict) or set(document) != HOST_IMPORT_KEYS or type(document["schema"]) is not int
                or document["schema"] != 1 or not isinstance(document["analyses"], list)):
            raise Incomplete(f"host-analyses.json is not schema 1 with exactly the keys {sorted(HOST_IMPORT_KEYS)} and an analyses list.")
        if document["head"] != head:
            raise Incomplete(f"host-analyses.json head {document['head']!r} is not the checkout head {head}.")
        if document["architecture"] != other:
            raise Incomplete(f"host-analyses.json architecture {document['architecture']!r} is not {other}, which this {self.architecture} runner cannot analyse natively.")
        records = {}
        for record in document["analyses"]:
            if not isinstance(record, dict) or set(record) != HOST_RECORD_KEYS:
                raise Incomplete(f"A host-analyses.json analysis does not have exactly the keys {sorted(HOST_RECORD_KEYS)}.")
            key = (record["configuration"], record["kind"])
            if not all(isinstance(value, str) for value in key) or key[0] not in wanted or key[1] not in HOST_QUERIES:
                raise Incomplete(f"host-analyses.json names configuration and kind {key!r}, which is not a native {other} host analysis.")
            if key in records:
                raise Incomplete(f"host-analyses.json repeats configuration {key[0]} kind {key[1]}.")
            records[key] = record
        for name, (architecture, flags) in wanted.items():
            self.imported[name] = {}
            for kind, (stdout_suffix, stderr_suffix) in HOST_OUTPUT_FILES.items():
                record = records.get((name, kind))
                if not record:
                    raise Incomplete(f"host-analyses.json lacks native configuration {name} kind {kind}.")
                # The capture job recorded its original argv, which names plain bazel and no startup or analysis option.
                expected = host_command(kind, "bazel", [], flags, [])
                if record["argv"] != expected:
                    raise Incomplete(f"{name} {kind}: imported argv {record['argv']!r} is not the original argv {expected!r}.")
                if type(record["exit_code"]) is not int or record["exit_code"] != 0:
                    raise Incomplete(f"{name} {kind}: imported command exit status is {record['exit_code']!r}, not 0.")
                if record["stdout"] != name + stdout_suffix or record["stderr"] != name + stderr_suffix:
                    raise Incomplete(f"{name} {kind}: imported output files must be {name}{stdout_suffix} and {name}{stderr_suffix}.")
                stdout = self.imported_file(directory, evidence, record["stdout"], 24 * MIB)
                stderr = self.imported_file(directory, evidence, record["stderr"], MIB)
                if record["stdout_sha256"] != stdout["sha256"]:
                    raise Incomplete(f"{name} {kind}: imported stdout SHA-256 is {stdout['sha256']}, not the recorded {record['stdout_sha256']!r}.")
                parsed = host_output(kind, stdout.pop("data"), f"imported host {kind} {name}")
                stderr.pop("data")
                self.imported[name][kind] = ({"origin": "imported", "kind": kind, "architecture": architecture, "head": head,
                                              "argv": record["argv"], "exit_code": record["exit_code"], "stdout": stdout,
                                              "stderr": stderr, "manifest": manifest, "directory": str(directory)}, parsed)

    def imported_file(self, directory, evidence, name, limit):
        try:
            resolved = (directory / name).resolve(strict=True)
        except (OSError, RuntimeError) as error:
            raise Incomplete(f"Imported host analysis file {name} is unreadable: {error}") from error
        if not resolved.is_relative_to(directory) or not resolved.is_file():
            raise Incomplete(f"Imported host analysis file escapes --host-analysis-dir or is not regular: {name}")
        with resolved.open("rb") as handle:
            data = handle.read(limit + 1)
        if len(data) > limit:
            raise Incomplete(f"Imported host analysis file exceeds its {limit}-byte bound: {name}")
        (evidence / name).write_bytes(data)
        return {"data": data, "evidence": str((evidence / name).relative_to(self.out)), "sha256": digest(data), "bytes": len(data)}

    def native_host(self, name, kind, architecture, flags):
        purpose = f"host configured {kind} {name}"
        argv = host_command(kind, self.args.bazel, self.args.bazel_startup_arg, flags, self.args.analysis_arg)
        parsed = host_output(kind, self.command(argv, purpose), purpose)
        record = self.commands[-1]
        return {"origin": "native", "kind": kind, "architecture": architecture, "machine": self.machine,
                "head": self.report["checked_out_head"], "argv": argv, "exit_code": record["exit"],
                "stdout": {"evidence": record["stdout"], "sha256": record["stdout_sha256"], "bytes": record["stdout_bytes"]},
                "stderr": {"evidence": record["stderr"], "sha256": record["stderr_sha256"], "bytes": record["stderr_bytes"]}}, parsed

    def configured_host(self):
        if HOST_LABEL not in self.rules:
            return
        results = []
        for name, architecture, flags in HOST_CONFIGURATIONS:
            origin = "native" if architecture == self.architecture else "imported"
            try:
                if origin == "native":
                    read = {kind: self.native_host(name, kind, architecture, flags) for kind in HOST_QUERIES}
                elif name in self.imported:
                    read = self.imported[name]
                else:
                    raise Incomplete(f"{name}: no --host-analysis-dir supplies its native {architecture} records, and this {self.architecture} runner does not analyse it.")
            except Incomplete as error:
                self.incomplete.append(str(error))
                results.append({"configuration": name, "architecture": architecture, "origin": origin, "status": "unreadable", "reason": str(error)})
                continue
            (aquery_source, payload), (cquery_source, closure) = read["aquery"], read["cquery"]
            fragments = {str(entry["id"]): entry for entry in payload.get("pathFragments", [])}
            memo = {}
            def fragment(identifier):
                identifier = str(identifier)
                if identifier in memo:
                    return memo[identifier]
                item = fragments.get(identifier)
                if not item:
                    raise Incomplete(f"Missing aquery path fragment {identifier}")
                parent = item.get("parentId")
                value = (fragment(parent) + "/" if parent else "") + item["label"]
                memo[identifier] = value
                return value
            artifacts = {str(entry["id"]): fragment(entry["pathFragmentId"]) if entry.get("pathFragmentId") else entry.get("execPath", "") for entry in payload.get("artifacts", [])}
            dep_sets = {str(entry["id"]): entry for entry in payload.get("depSetOfFiles", [])}
            def inputs(ids):
                pending, seen, files = list(map(str, ids)), set(), set()
                while pending:
                    identifier = pending.pop()
                    if identifier in seen:
                        continue
                    seen.add(identifier)
                    if identifier not in dep_sets:
                        raise Incomplete(f"Missing aquery input set {identifier}")
                    entry = dep_sets[identifier]
                    for file in entry.get("directArtifactIds", []):
                        if str(file) not in artifacts:
                            raise Incomplete(f"Missing aquery artifact {file}")
                        files.add(artifacts[str(file)])
                    pending.extend(map(str, entry.get("transitiveDepSetIds", [])))
                return sorted(files)
            actions = []
            for action in payload.get("actions", []):
                if action.get("mnemonic") == "TestRunner":
                    files = inputs(action.get("inputDepSetIds", []))
                    actions.append({"target_id": action.get("targetId"), "configuration_id": action.get("configurationId"),
                                    "inputs": files, "environment": action.get("environmentVariables", []),
                                    "arguments": action.get("arguments", []), "execution_info": action.get("executionInfo", [])})
            if not actions:
                self.incomplete.append(f"{name}: no host TestRunner action was returned")
            archive = HOST_ARCHIVE in closure["labels"]
            metadata = HOST_METADATA in closure["labels"]
            old_edge = HOST_OLD_IMAGE_TEST in closure["labels"]
            if name == "pulumilive-amd64" and not (archive and metadata):
                self.missing("configured-archive-edge", f"{HOST_LABEL} {name}", "Live action lacks held-port archive and/or metadata.")
            if name != "pulumilive-amd64" and (archive or metadata or old_edge):
                self.missing("configured-archive-edge", f"{HOST_LABEL} {name}", "Default/race action retains a live archive or old heldport_image edge.")
            results.append({"configuration": name, "architecture": architecture, "origin": origin,
                            "sources": {"aquery": aquery_source, "cquery": cquery_source}, "flags": list(flags),
                            "actions": actions, "aquery_output": payload, "cquery_output": closure["lines"],
                            "has_archive": archive, "has_metadata": metadata, "has_old_image_test_edge": old_edge,
                            "configurations": payload.get("configuration", payload.get("configurations", [])),
                            "analysis_only": True})
        self.report["host_configuration_analysis"] = results

    def compare(self):
        if not self.args.baseline:
            if self.args.mode == "final":
                raise Incomplete("Final mode requires --baseline pointing to the base inventory.json.")
            return
        data = self.args.baseline.read_bytes()
        if len(data) > 48 * MIB:
            raise Incomplete("The baseline inventory exceeds 48 MiB.")
        base = json.loads(data)
        if base.get("schema") != 1 or base.get("incomplete") or base.get("plan_sha256") != PLAN_SHA256:
            raise Incomplete("The base inventory is incomplete, has another schema, or names another approved plan.")
        if base.get("target_list", {}).get("sha256") != self.report["target_list"]["sha256"]:
            raise Incomplete("The final invocation does not use the exact same target-list bytes as the base.")
        prior = {row["label"]: row for row in base.get("rows", [])}
        if set(prior) != set(self.labels):
            raise Incomplete("The baseline does not contain all 19 exact input rows.")
        host_before = {entry.get("configuration"): entry for entry in base.get("host_configuration_analysis", [])}
        for name, _, _ in HOST_CONFIGURATIONS:
            entry = host_before.get(name)
            if not entry or entry.get("status") == "unreadable" or "sources" not in entry:
                raise Incomplete(f"The baseline has no readable host configuration analysis {name} with its native source.")
        diffs = []
        for row in self.rows:
            label = row["label"]
            before = prior[label]
            for tag in before.get("original_tags", []):
                if tag not in row.get("original_tags", []):
                    self.missing("preserved-tags", label, "Removed original tag " + tag)
            before_configs = {(value["name"], value["architecture"], tuple(value["flags"])) for value in before.get("configured_populations", [])}
            after_configs = {(value["name"], value["architecture"], tuple(value["flags"])) for value in row["configured_populations"]}
            before_files = {value["file"] for value in before.get("source_population", {}).get("selected_source_files", [])}
            after_files = {value["file"] for value in row.get("source_population", {}).get("selected_source_files", [])}
            for configuration in sorted(before_configs - after_configs):
                self.missing("configured-population-mapping-required", label, f"Original configured population is absent: {configuration}. The approved native before/after mapping must account for it.")
            for path in sorted(before_files - after_files):
                self.missing("source-population-mapping-required", label, f"Original selected test source is absent from this row: {path}. Native evidence must account for any approved move.")
            diffs.append({"label": label, "removed_configured_declarations": sorted(before_configs - after_configs),
                          "added_configured_declarations": sorted(after_configs - before_configs),
                          "removed_selected_source_files": sorted(before_files - after_files),
                          "added_selected_source_files": sorted(after_files - before_files),
                          "native_preservation": "requires-c-tests-kept; a changed route needs the approved before/after identity mapping"})
        host_after = {entry["configuration"]: entry for entry in self.report.get("host_configuration_analysis", [])}
        fields = ("status", "origin", "sources", "has_archive", "has_metadata", "has_old_image_test_edge")
        host_differences = [{"configuration": name, "before": {key: host_before[name].get(key) for key in fields},
                             "after": {key: host_after.get(name, {}).get(key) for key in fields}} for name, _, _ in HOST_CONFIGURATIONS]
        self.report["baseline_comparison"] = {"inventory_sha256": digest(data), "checked_out_head": base.get("checked_out_head"), "differences": diffs,
                                              "host_configurations": host_differences}

    def finish(self):
        self.report["rows"] = self.rows
        self.report["recipes"] = self.recipe_rows
        self.report["commands"] = self.commands
        self.report["files_read"] = dict(sorted(self.file_records.items()))
        self.report["missing_declarations"] = self.problems
        self.report["incomplete"] = self.incomplete
        self.report["source_only"] = True
        self.report["inspector_sha256"] = digest(Path(__file__).read_bytes())
        self.report["static_status"] = "incomplete" if self.incomplete else "missing-declarations" if self.problems else "inventoried-no-static-findings"
        encoded = json.dumps(self.report, sort_keys=True, indent=2).encode() + b"\n"
        if len(encoded) > 48 * MIB:
            self.incomplete.append("Machine-readable inventory exceeds 48 MiB. No report was silently truncated.")
            encoded = json.dumps({"schema": 1, "incomplete": self.incomplete, "runtime_proof": False, "commands": self.commands}, indent=2).encode() + b"\n"
        (self.out / "inventory.json").write_bytes(encoded)
        counts = collections.Counter(problem["class"] for problem in self.problems)
        summary = [f"Static inventory: {self.report['static_status']}",
                   f"Checkout: {self.report.get('checked_out_head', 'unread')}",
                   f"Rows: {len(self.rows)}/19; producer rows: {len(self.report.get('archive_producers', []))}/2; recipes: {len(self.recipe_rows)}/4",
                   f"Missing declarations: {len(self.problems)}", "Classes:"]
        summary += [f"  {name}: {count}" for name, count in sorted(counts.items())]
        summary += ["Incomplete:"] + (["  " + reason.replace("\n", " ")[:2000] for reason in self.incomplete] or ["  none"])
        summary += ["Host configured analyses:"]
        for entry in self.report.get("host_configuration_analysis", []):
            if entry.get("status") == "unreadable":
                summary.append(f"  {entry['configuration']}: unreadable {entry['origin']} {entry['architecture']} records")
            else:
                aquery, cquery = entry["sources"]["aquery"], entry["sources"]["cquery"]
                summary.append(f"  {entry['configuration']}: {entry['origin']} {entry['architecture']} at {aquery['head']}; aquery stdout sha256 {aquery['stdout']['sha256']}; "
                               f"cquery stdout sha256 {cquery['stdout']['sha256']}; old heldport_image edge {entry['has_old_image_test_edge']}, "
                               f"archive {entry['has_archive']}, metadata {entry['has_metadata']}")
        if "host_configuration_analysis" not in self.report:
            summary.append("  not reached")
        summary += ["Runtime proof: NOT RUN. Native case counts: UNKNOWN.",
                    "Source markers are not native cases, assertions proved, container egress evidence or kernel capability results.",
                    "Use c-tests-kept for exact native identities/order/outcomes/skips/configurations/platforms and public-label report binding.",
                    "Use c-digests/c-acquisitions/c-image-outputs/c-keys for remaining reference review, real windows, reproducibility and KEY/KeyParts.",
                    "Full findings and bounded command outputs: inventory.json and queries/."]
        (self.out / "report.txt").write_text("\n".join(summary) + "\n")
        print("\n".join(summary))
        return 2 if self.incomplete else 1 if self.problems else 0

    def run(self):
        try:
            self.input()
            self.host_imports()
            self.readers()
            self.declarations()
            self.target_rows()
            self.recipes()
            self.image_sources()
            self.bindings()
            self.shared_shapes()
            self.network()
            self.configured_host()
            self.compare()
        except Exception as error:
            self.incomplete.append(f"{type(error).__name__}: {error}")
        return self.finish()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--targets", type=Path, required=True, help="Actual approved target-list JSON, not rendered Dispatch text.")
    parser.add_argument("--out", type=Path, required=True, help="Output directory under TMPDIR. The directory is created if absent.")
    parser.add_argument("--root", type=Path, default=Path.cwd(), help="CI-native source checkout. Default: current directory.")
    parser.add_argument("--mode", choices=("baseline", "final"), default="baseline")
    parser.add_argument("--baseline", type=Path, help="Base inventory.json. Required in final mode.")
    parser.add_argument("--expected-head", help="Refuse a checkout whose git HEAD differs from this full commit.")
    parser.add_argument("--bazel", default=os.environ.get("BAZEL", "bazel"))
    parser.add_argument("--bazel-startup-arg", action="append", default=[], help="Pinned CI startup option, for example --bazel-startup-arg=--bazelrc=/path/runtime.bazelrc.")
    parser.add_argument("--analysis-arg", action="append", default=[], help="Existing CI build option for the native host aquery and cquery, for example a premeasured --repo_env binding. Use --analysis-arg=--flag=value.")
    parser.add_argument("--host-analysis-dir", type=Path, help="Directory holding host-analyses.json and the raw aquery and cquery outputs it binds, captured natively on the other architecture at this checkout's head.")
    args = parser.parse_args()
    if os.environ.get("GITHUB_ACTIONS") != "true":
        parser.error("Run this inspector only in the authorized CI-native job. Do not run it in the issue pod.")
    scratch = Path(os.environ.get("TMPDIR", "")).resolve()
    if not os.environ.get("TMPDIR") or not args.out.resolve().is_relative_to(scratch) or args.out.resolve() == scratch:
        parser.error("--out must name a child directory of the explicitly set TMPDIR.")
    root = args.root.resolve()
    out = args.out.resolve()
    if out.is_relative_to(root) or root.is_relative_to(out):
        parser.error("Keep --out separate from the source checkout.")
    if args.mode == "final" and not args.baseline:
        parser.error("Final mode requires --baseline.")
    args.out.mkdir(parents=True, exist_ok=True)
    if (args.out / "inventory.json").exists() or (args.out / "queries").exists():
        parser.error("--out already holds an inventory. Use a new directory.")
    (args.out / "queries").mkdir()
    (args.out / "scratch").mkdir(exist_ok=True)
    inspector = Inspector(args)
    return inspector.run()


if __name__ == "__main__":
    sys.exit(main())
