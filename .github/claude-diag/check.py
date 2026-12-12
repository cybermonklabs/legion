#!/usr/bin/env python3
"""Offline package checks only; never install dependencies, contact a service, or run Bazel."""
import argparse
import ast
import hashlib
import importlib.util
from pathlib import Path
import re
import subprocess
import sys
import tempfile

ROOT = Path(__file__).resolve().parent
FILES = (
    "workflow/ci.yaml",
    "scripts/probe.py",
    "scripts/patch_source.py",
    "scripts/observe.sh",
    "scripts/bun-observer.cjs",
    "check.py",
    "INSPECT.md",
)
BRANCH_FILES = {
    "workflow/ci.yaml": ".github/workflows/ci.yaml",
    **{"scripts/" + name: ".github/claude-diag/" + name for name in
       ("probe.py", "patch_source.py", "observe.sh", "bun-observer.cjs")},
    "check.py": ".github/claude-diag/check.py",
    "INSPECT.md": ".github/claude-diag/INSPECT.md",
}
BRANCH = "diag/claude-envoy-arm64-infra6679"
EXPECTED = "1cbd1d4e5157dadc3427456e88a1996927c314d4"
TREE = "37a0f93d4477c96b32a527c8af257eff988a1c34"
CHECKOUT = "actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1"
UPLOAD = "actions/upload-artifact@043fb46d1a93c77aae656e7c1c64a875d1fc6a0a"
IMAGE = "ghcr.io/cybermonklabs/legion/ci@sha256:5498ba57b9471840be3d15b033a4eec554d1c02fa6c2cc0ca2d888637f6c6e2f"
PREREQUISITES = ["./.github/actions/" + name for name in
                 ("setup-bun", "install-claude-code", "install-codex", "pull-test-images", "install-zsh", "setup-bazel")]


def require(condition, message):
    if not condition:
        raise ValueError(message)


def command(argv, data=None):
    completed = subprocess.run(argv, input=data, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
    if completed.returncode:
        raise ValueError("command failed: " + repr(argv) + "\n" +
                         completed.stdout.decode(errors="replace") + completed.stderr.decode(errors="replace"))
    return completed.stdout


def load_module(name, path):
    spec = importlib.util.spec_from_file_location(name, path)
    module = importlib.util.module_from_spec(spec)
    sys.modules[name] = module
    spec.loader.exec_module(module)
    return module


def yaml_loader():
    try:
        import yaml
    except ImportError as error:
        raise ValueError("PyYAML must already be installed; this checker installs nothing") from error

    class WorkflowLoader(yaml.SafeLoader):
        pass

    # YAML 1.1's implicit `on` boolean must not hide GitHub's trigger mapping.
    WorkflowLoader.yaml_implicit_resolvers = {
        key: [(tag, regex) for tag, regex in entries if tag != "tag:yaml.org,2002:bool"]
        for key, entries in yaml.SafeLoader.yaml_implicit_resolvers.items()
    }
    WorkflowLoader.add_implicit_resolver("tag:yaml.org,2002:bool", re.compile(r"^(?:true|false)$", re.I), list("tTfF"))

    def mapping(loader, node, deep=False):
        result = {}
        for key_node, value_node in node.value:
            key = loader.construct_object(key_node, deep=deep)
            require(key not in result, "duplicate YAML key: " + repr(key))
            result[key] = loader.construct_object(value_node, deep=deep)
        return result

    WorkflowLoader.add_constructor(yaml.resolver.BaseResolver.DEFAULT_MAPPING_TAG, mapping)
    return lambda text: yaml.load(text, Loader=WorkflowLoader)


def workflow_checks(parse, source):
    text = (ROOT / "workflow/ci.yaml").read_text()
    workflow = parse(text)
    require(set(workflow) == {"name", "on", "permissions", "jobs"}, "unexpected workflow top-level keys")
    require(workflow["on"] == {"workflow_dispatch": None}, "workflow must have only a manual workflow_dispatch trigger")
    require(workflow["permissions"] == {"contents": "read"}, "only contents: read is permitted")
    require(set(workflow["jobs"]) == {"claude-diag"}, "expected exactly one diagnostic job")
    job = workflow["jobs"]["claude-diag"]
    require(job["runs-on"] == "ubuntu-24.04-arm", "runner must be ubuntu-24.04-arm")
    require(job["timeout-minutes"] == 12 and job["env"]["JOB_TIMEOUT_MINUTES"] == 12, "outer cap must remain 720s")
    require(job["if"] == "github.event_name == 'workflow_dispatch' && github.ref == 'refs/heads/" + BRANCH + "'",
            "job must refuse main and every non-diagnostic ref")
    require(not any(key in job for key in ("permissions", "strategy", "services", "container", "concurrency")),
            "unexpected job expansion or permission override")
    require("secrets." not in text and "id-token:" not in text and "actions/cache@" not in text,
            "no credentials, OIDC grant, or explicit cache save is allowed")
    steps = job["steps"]
    require(len(steps) == 11, "expected nine bounded setup steps, one probe, one independent upload")
    require(all(step.get("timeout-minutes") == 1 for step in steps[:9]), "every setup step must have a 60s bound")
    require(steps[1]["uses"] == CHECKOUT and steps[1]["with"] == {"persist-credentials": False, "fetch-depth": 1},
            "branch checkout pin or credential policy changed")
    require([step["uses"] for step in steps[3:9]] == PREREQUISITES, "prerequisite order differs from the original job")
    require(steps[6]["with"] == {"images": IMAGE}, "NATS image must retain its exact digest")
    require(steps[8]["with"] == {"job": "claude-envoy", "restore-cache": "false", "restore-disk-cache": "false"},
            "Bazel setup must receive no shared cache or writer inputs")
    require(steps[9]["if"] == "always()" and steps[9]["env"]["DIAG_SETUP_OK"] == "${{ job.status == 'success' }}",
            "probe must record setup failures without launching a workload")
    require(steps[9]["run"] == 'python3 "$GITHUB_WORKSPACE/.github/claude-diag/probe.py"', "probe entry path differs")
    upload = steps[-1]
    require(upload["uses"] == UPLOAD and upload["if"] == "always()" and upload["timeout-minutes"] == 1,
            "dedicated always-upload action pin or bound differs")
    require(upload["with"]["path"] == "${{ runner.temp }}/claude-diag-out" and
            upload["with"]["compression-level"] == 0 and upload["with"]["include-hidden-files"] is True,
            "upload must retain the entire uncompressed evidence directory")
    setup = steps[2]
    require(setup["env"] == {"EXPECTED": EXPECTED, "EXPECTED_TREE": TREE}, "exact source identity differs")
    for required in ('"$RUNNER_TEMP/diag-src"', 'fetch --no-tags --depth=1 origin "$EXPECTED"',
                     'rev-parse HEAD', "rev-parse 'HEAD^{tree}'", "--ignored=matching",
                     '"$GITHUB_WORKSPACE" "$GITHUB_SHA"', "diff --exit-code",
                     ":(exclude).github/workflows/ci.yaml", ":(exclude).github/claude-diag/**"):
        require(required in setup["run"], "source checkout/branch isolation guard missing: " + required)
    require("refs/pull/" not in setup["run"], "moving PR merge refs must not replace the exact synthetic fetch")
    for step in steps:
        if "run" in step:
            command(["bash", "-n"], step["run"].encode())
    original = parse(command(["git", "-C", str(source), "show", EXPECTED + ":.github/workflows/ci-job-claude-envoy.yaml"]))
    original_steps = original["jobs"]["claude-envoy"]["steps"]
    require([step["uses"] for step in original_steps if step.get("uses") in PREREQUISITES] == PREREQUISITES,
            "original prerequisite actions/order differ; review the exact synthetic job")
    pull = next(step for step in original_steps if step.get("uses") == PREREQUISITES[3])
    require(pull["with"] == {"images": IMAGE}, "image differs from original synthetic job")
    bazel_setup = parse(command(["git", "-C", str(source), "show", EXPECTED + ":.github/actions/setup-bazel/action.yml"]))
    require({"restore-cache", "restore-disk-cache"} <= set(bazel_setup["inputs"]), "original setup-bazel lacks cache opt-outs")
    bun_setup = command(["git", "-C", str(source), "show", EXPECTED + ":.github/actions/setup-bun/action.yml"]).decode()
    require("no-cache: ${{ github.ref != 'refs/heads/main'" in bun_setup, "original setup-bun cache policy must be reviewed")


def probe_checks(probe, patch):
    require(patch.EXPECTED == EXPECTED and patch.EXPECTED_TREE == TREE, "patcher identity constants differ")
    require(probe.TARGET == "//packages/claude-envoy:bun_test", "probe narrowed or replaced the whole target")
    require((probe.OUTER_SECONDS, probe.WORK_STOP_SECONDS, probe.FINALIZE_STOP_SECONDS) == (720, 600, 630),
            "absolute job/finalization budgets changed")
    argv = probe.bazel_argv("bazel")
    require(argv[-1] == probe.TARGET and argv.count(probe.TARGET) == 1, "exactly the whole target must run")
    require([arg for arg in argv if arg.startswith("//")] == [probe.TARGET], "unexpected extra target")
    require(not any("test_filter" in arg or "mod.test.ts" in arg for arg in argv), "test selection must not be narrowed")
    require([arg for arg in argv if arg.startswith("--test_arg=")] ==
            ["--test_arg=--preload", "--test_arg=" + str(probe.PACKAGE / "bun-observer.cjs")],
            "only the observer preload may be appended to the original test command")
    for flag in ("--batch", "--nosystem_rc", "--nohome_rc", "--config=ci", "--nocache_test_results",
                 "--runs_per_test=1", "--flaky_test_attempts=1", "--remote_cache=",
                 "--remote_upload_local_results=false", "--test_env=LEGION_E2E=1",
                 "--test_env=LEGION_TEST_CODEX", "--test_env=LEGION_DIAG_SOCKET=" + str(probe.SOCKET)):
        require(flag in argv, "required invocation flag missing: " + flag)
    source = (ROOT / "scripts/probe.py").read_text()
    for obsolete in ("RT_STORE", "profile.unbound.json", "profile.json", "prepare.py", "bootstrap-bazel.sh", "gs://", "/work/"):
        require(obsolete not in source, "builds-only dependency remains: " + obsolete)
    require('self.run([executable, "--version"]' in source, "Bazel version probe must use bare --version")
    require('"bazel_started": self.bazel_started' in source and '"raw_bazel_exit": self.raw_bazel_rc' in source and
            '"workload_termination": self.workload_termination' in source, "distinct exit/start fields missing")
    require(source.count("flush=True") >= 3, "stage/snapshot/result summaries must flush directly to job stdout")
    words = [b"Authorization:", b"Bearer", b"not-for-storage", b"https://user:pass@example.test/path?token=value"]
    redacted = b"\0".join(probe.redact_argv(words))
    require(all(secret not in redacted for secret in (b"not-for-storage", b"user:pass", b"token=value")),
            "argv redaction did not remove an authorization value or URL credentials/query")
    tree = ast.parse(source)
    spawn = next(node for node in ast.walk(tree) if isinstance(node, ast.FunctionDef) and node.name == "spawn")
    popen_line = next(node.lineno for node in ast.walk(spawn) if isinstance(node, ast.Call) and
                      isinstance(node.func, ast.Attribute) and node.func.attr == "Popen")
    started_line = next(node.lineno for node in ast.walk(spawn) if isinstance(node, ast.Assign) and
                        any(isinstance(target, ast.Attribute) and target.attr == "bazel_started" for target in node.targets))
    require(started_line > popen_line, "bazel_started must be set only after successful Popen")
    command(["bash", "-n", str(ROOT / "scripts/observe.sh")])
    command(["node", "--check", str(ROOT / "scripts/bun-observer.cjs")])


def patch_checks(source, patch):
    # Local clone with a read-only object alternate: no fetch, credentials, or source edits.
    # Only this checker's exact TemporaryDirectory is removed on exit.
    with tempfile.TemporaryDirectory(prefix=".offline-check-", dir=ROOT) as scratch:
        scratch = Path(scratch)
        clone = scratch / "source"
        evidence = scratch / "evidence"
        evidence.mkdir()
        command(["git", "clone", "--quiet", "--shared", "--no-checkout", "--", str(source), str(clone)])
        command(["git", "-C", str(clone), "-c", "advice.detachedHead=false", "checkout", "--quiet", "--detach", EXPECTED])
        manifest = patch.apply(clone, evidence)
        originals = {path: patch.git(clone, "show", EXPECTED + ":" + path) for path in patch.PATHS}
        instrumented = patch.instrument(originals)
        changed = set(patch.git(clone, "diff", "--name-only", "HEAD").decode().splitlines())
        require(changed == set(patch.PATHS), "instrumentation must change only the three approved paths")
        for path in patch.PATHS:
            data = (clone / path).read_bytes()
            require(data == instrumented[path], "instrumented bytes differ: " + path)
            require(hashlib.sha256(data).hexdigest() == manifest["files"][path]["instrumented_sha256"],
                    "instrumented manifest digest differs: " + path)
            if path.endswith(".sh"):
                command(["bash", "-n"], data)
        built = re.search(rb'_BUILT = """(.*?)"""', instrumented[patch.PATHS[1]], re.S)
        require(built is not None, "instrumented _BUILT shell body missing")
        command(["bash", "-n"], built.group(1))
        # Confirm an intervening edit is refused without overwriting any source path.
        changed_path = clone / patch.PATHS[0]
        changed_path.write_bytes(instrumented[patch.PATHS[0]] + b"\n# offline intervening edit\n")
        before = {path: (clone / path).read_bytes() for path in patch.PATHS}
        try:
            patch.reverse(clone, evidence)
        except ValueError as error:
            require("intervening edit" in str(error), "reversal failed for an unexpected reason")
        else:
            raise ValueError("reversal overwrote an intervening edit")
        require(all((clone / path).read_bytes() == data for path, data in before.items()), "refused reversal changed bytes")
        changed_path.write_bytes(originals[patch.PATHS[0]])  # Also exercise a partially applied patch.
        result = patch.reverse(clone, evidence)
        require(result["restoration"] == "exact-original-bytes-and-clean-tree", "clean reversal was not verified")
        require(all((clone / path).read_bytes() == data for path, data in originals.items()), "restored blobs differ")
        patch.require_clean(clone)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--source", type=Path, required=True,
                        help="existing local Git checkout containing the original synthetic commit; read only")
    parser.add_argument("--branch", type=Path, help="optional assembled diagnostic branch checkout to compare, read only")
    parser.add_argument("--manifest", type=Path, help="write SHA-256 manifest under this package after all checks pass")
    args = parser.parse_args()
    require(sys.version_info >= (3, 11), "Python >= 3.11 is required")
    sys.dont_write_bytecode = True
    source = args.source.resolve(strict=True)
    for relative in FILES:
        path = ROOT / relative
        require(path.is_file() and not path.is_symlink(), "missing or symlinked package file: " + relative)
        if path.suffix == ".py":
            compile(path.read_bytes(), str(path), "exec")
    sys.path.insert(0, str(ROOT / "scripts"))
    patch = load_module("patch_source", ROOT / "scripts/patch_source.py")
    probe = load_module("claude_hosted_probe", ROOT / "scripts/probe.py")
    require(command(["git", "-C", str(source), "rev-parse", EXPECTED + "^{tree}"]).decode().strip() == TREE,
            "local object store lacks the exact original commit/tree; no network fallback is allowed")
    parse = yaml_loader()
    workflow_checks(parse, source)
    probe_checks(probe, patch)
    patch_checks(source, patch)
    if args.branch:
        branch = args.branch.resolve(strict=True)
        for relative, installed in BRANCH_FILES.items():
            require((branch / installed).read_bytes() == (ROOT / relative).read_bytes(), "assembled branch differs: " + installed)
    manifest = "".join(hashlib.sha256((ROOT / path).read_bytes()).hexdigest() + "  " + path + "\n" for path in FILES)
    if args.manifest:
        destination = args.manifest.resolve()
        require(destination.parent == ROOT and destination.name not in {Path(path).name for path in FILES},
                "manifest must be a separate file directly under this package")
        destination.write_text(manifest)
    print("PASS: Python syntax; strict YAML; shell/Node syntax; workflow/target/budget invariants; source apply/refusal/reversal",
          file=sys.stderr)
    print(manifest, end="")
    return 0


if __name__ == "__main__":
    try:
        sys.exit(main())
    except (OSError, ValueError, subprocess.SubprocessError) as error:
        print("FAIL: " + str(error), file=sys.stderr)
        sys.exit(1)
