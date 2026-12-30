#!/usr/bin/env bash
set -euo pipefail
if [[ $# -ne 3 ]]; then
  printf 'Usage: bash %s NEXT_D_SHA MAIN_SHA NEW_OUTPUT_DIRECTORY\n' "$0" >&2
  exit 2
fi
exec python3 - "$@" <<'PY'
import hashlib
import json
import os
from pathlib import Path, PurePosixPath
import re
import shlex
import shutil
import subprocess
import sys
import tomllib

PINNED_MAIN = "a8c6bf7fad6212c0382308ab2999b213a7b88ae2"
OLD_D = "dec5ec719e74cee2dbc16d58b82b62f3326f426a"
SUITES = [
    "channel-relay",
    "channel-startup-flush",
    "envelope-role-field",
    "envoy-channel-consumer-stop",
    "envoy-channel-deregistration",
    "envoy-channel-handoff",
    "envoy-channel-refused-topics",
    "envoy-channel-relay-loss",
    "envoy-role-claim",
    "envoy-role-reassertion",
    "envoy-channel-registry",
]
TESTS = [f"packages/claude-envoy/tests/{name}.test.ts" for name in SUITES]
HELPERS = [
    "packages/claude-envoy/tests/channel-session-harness.ts",
    "packages/claude-envoy/tests/no-transpiler-cache-preload.ts",
    "packages/claude-envoy/tests/pane-environment.ts",
    "packages/claude-envoy/tests/transpiler-cache.ts",
    "packages/envoy-client/test/registration-outage.ts",
    "packages/envoy-client/test/relay-socket-stand-in.ts",
    "packages/envoy-client/test/subscribe-answer.ts",
    "packages/cipher-client/test/no-outside-services-preload.ts",
    "packages/cipher-client/test/sign-ins.ts",
    "packages/contracts/fixtures/envelope-without-role.json",
    "packages/test-fixtures/src/deadline.ts",
    "packages/test-fixtures/src/fake-clock.ts",
    "packages/test-fixtures/src/fixture-secret.ts",
    "packages/test-fixtures/src/remove-trees.ts",
    "packages/test-fixtures/src/row-clock.ts",
    "packages/test-fixtures/src/row-deadline.ts",
    "packages/test-fixtures/src/temporary-directories.ts",
    "packages/test-fixtures/src/timer-record.ts",
    "packages/test-fixtures/src/wait.ts",
]
BUNFIG = "packages/claude-envoy/bunfig.toml"
TEST_ROOTS = (
    "packages/claude-envoy/tests/",
    "packages/envoy-client/test/",
    "packages/cipher-client/test/",
    "packages/contracts/fixtures/envelope-without-role.json",
    "packages/test-fixtures/",
)
PRODUCT_BOUNDARY = {
    "packages/cipher-client/src/environment.ts",
    "packages/cipher-client/src/signins.ts",
    "packages/claude-envoy/hooks/mod-protocol.ts",
    "packages/claude-envoy/src/agent-stream-runner.ts",
    "packages/claude-envoy/src/channel-connection.ts",
    "packages/claude-envoy/src/channel-topics.ts",
    "packages/claude-envoy/src/codex/codex-agent-stream.ts",
    "packages/claude-envoy/src/envoy-channel-server.ts",
    "packages/claude-envoy/src/mod-link.ts",
    "packages/claude-envoy/src/session-identity.ts",
    "packages/claude-envoy/src/session-state.ts",
    "packages/claude-envoy/src/session-title.ts",
    "packages/claude-envoy/src/stop-gates.ts",
    "packages/contracts/src/index.ts",
    "packages/envoy-client/src/consumer-delivery.ts",
    "packages/envoy-client/src/delivery.ts",
    "packages/envoy-client/src/envoy-config.ts",
    "packages/envoy-client/src/envoy-settings.ts",
    "packages/envoy-client/src/relay-frame.ts",
    "packages/envoy-client/src/session-settings.ts",
    "packages/envoy-client/src/transport.ts",
}
EXTERNAL = {"@nats-io/nats-core", "@nats-io/nats-core/internal", "jose"}
IMPORT = re.compile(
    r'''(?m)^\s*(?:import|export)\s+(?:(?:(?!\n(?:import|export|const|function|test|describe|class)\b)[\s\S])*?\s+from\s+)?["']([^"'\n]+)["']'''
)


def fail(message):
    raise SystemExit(f"main-claude-compatibility: {message}")


repo = Path(os.environ.get("COMPAT_SOURCE_REPO", os.getcwd())).resolve()
next_d, main, output_arg = sys.argv[1:]
output = Path(output_arg).absolute()


def git(*args, env=None):
    return subprocess.check_output(["git", "-C", str(repo), *args], env=env)


def show(revision, path):
    return git("show", f"{revision}:{path}")


for label, revision in [("NEXT_D_SHA", next_d), ("MAIN_SHA", main)]:
    if re.fullmatch(r"[0-9a-f]{40}", revision) is None:
        fail(f"{label} must be a full lower-case immutable commit SHA")
    if git("rev-parse", "--verify", f"{revision}^{{commit}}").decode().strip() != revision:
        fail(f"{label} does not resolve to that commit")
if main != PINNED_MAIN:
    fail(f"MAIN_SHA must be the reviewed MAIN pin {PINNED_MAIN}")
if next_d in {main, OLD_D}:
    fail("NEXT_D_SHA must be the next D candidate, not MAIN or the old dec5ec71 candidate")
if git("merge-base", main, next_d).decode().strip() != main:
    fail("the pinned MAIN commit is not an ancestor of NEXT_D_SHA")
if output.exists() or output.is_symlink():
    fail("output must be a new directory; an existing fixture is never reused")
try:
    output.resolve().relative_to(repo)
except ValueError:
    pass
else:
    fail("output must be outside the shared source repository")


def entries(revision):
    result = {}
    for row in git("ls-tree", "-rz", revision).split(b"\0"):
        if not row:
            continue
        metadata, raw_path = row.split(b"\t", 1)
        mode, kind, blob = metadata.decode().split()
        path = raw_path.decode()
        if kind != "blob" or mode not in {"100644", "100755", "120000"}:
            fail(f"unsupported source input {path}: {mode} {kind}")
        if PurePosixPath(path).is_absolute() or ".." in PurePosixPath(path).parts:
            fail(f"unsafe source path {path}")
        result[path] = {"path": path, "mode": mode, "git_blob": blob}
    return result


main_entries = entries(main)
next_entries = entries(next_d)
overlay = set(TESTS + HELPERS)
for path in overlay:
    if path not in main_entries or main_entries[path]["mode"] != "100644":
        fail(f"missing or non-regular MAIN test/helper: {path}")
    if not path.startswith(TEST_ROOTS):
        fail(f"production file requested in MAIN overlay: {path}")
for path in PRODUCT_BOUNDARY | {"package.json", "bun.lock", ".bun-version", BUNFIG}:
    if path not in next_entries or next_entries[path]["mode"] == "120000":
        fail(f"missing explicit NEXT D product/configuration input: {path}")

package_cache = {}


def package(revision, name):
    key = revision, name
    if key not in package_cache:
        path = f"packages/{name.split('/')[1]}/package.json"
        package_cache[key] = json.loads(show(revision, path))
        if package_cache[key]["name"] != name:
            fail(f"unexpected package identity at {path}")
    return package_cache[key]


def exported(revision, specifier):
    pieces = specifier.split("/")
    name = "/".join(pieces[:2])
    key = "." if len(pieces) == 2 else "./" + "/".join(pieces[2:])
    target = package(revision, name)["exports"].get(key)
    if isinstance(target, dict):
        target = target.get("bun")
    if not isinstance(target, str) or not target.startswith("./"):
        fail(f"no explicit Bun export for {specifier} at {revision}")
    return str(PurePosixPath(f"packages/{pieces[1]}") / target)


import posixpath

preloads = [
    posixpath.normpath(posixpath.join(posixpath.dirname(BUNFIG), entry))
    for entry in tomllib.loads(show(next_d, BUNFIG).decode())["test"]["preload"]
]
for path in preloads:
    if path not in (overlay if path.startswith(TEST_ROOTS) else next_entries):
        fail(f"Bun preload is in neither the MAIN overlay nor the retained NEXT D source: {path}")
edges = []
seen_helpers = set(TESTS) | {"packages/test-fixtures/src/row-deadline.ts"}
seen_helpers |= {path for path in preloads if path.startswith(TEST_ROOTS)}
pending = list(seen_helpers)
seen_products = set()
source_bytes = {path: show(main, path) for path in overlay}
while pending:
    path = pending.pop()
    text = source_bytes[path].decode()
    imports = IMPORT.findall(text)
    for match in re.finditer(r'''\b(?:import|require)\s*\(([^)]*)\)''', text):
        argument = match.group(1).strip()
        if re.fullmatch(r'''["']node:[^"']+["']''', argument) is None:
            fail(f"unlisted dynamic module input in MAIN helper {path}: {argument}")
    for specifier in imports:
        if specifier.startswith(("node:", "bun:")) or specifier == "bun":
            continue
        if specifier.startswith("."):
            base = posixpath.normpath(posixpath.join(posixpath.dirname(path), specifier))
            candidates = [base, base + ".ts", base + ".tsx", base + ".js", base + "/index.ts"]
            matches = [candidate for candidate in candidates if candidate in main_entries]
            if len(matches) != 1:
                fail(f"missing or ambiguous MAIN import {specifier} from {path}")
            target = matches[0]
        elif specifier.startswith("@legion/"):
            target = exported(main, specifier)
            if exported(next_d, specifier) != target:
                fail(f"NEXT D redirects MAIN import {specifier}; no implicit replacement is allowed")
        elif specifier in EXTERNAL:
            edges.append({"from": path, "import": specifier, "external": True})
            continue
        else:
            fail(f"unlisted external import {specifier} from {path}")
        edges.append({"from": path, "import": specifier, "to": target})
        if target.startswith(TEST_ROOTS):
            if target not in overlay:
                fail(f"MAIN helper missing from overlay: {target}")
            if target not in seen_helpers:
                seen_helpers.add(target)
                if target.endswith((".ts", ".tsx", ".js")):
                    pending.append(target)
        else:
            if target not in PRODUCT_BOUNDARY or target not in next_entries:
                fail(f"undeclared or missing NEXT D production input: {target}")
            seen_products.add(target)

runtime_helper = "packages/test-fixtures/src/remove-trees.ts"
seen_helpers.add(runtime_helper)
if seen_helpers != overlay or seen_products != PRODUCT_BOUNDARY:
    fail(f"import inventory drift: helpers={sorted(overlay ^ seen_helpers)}, products={sorted(PRODUCT_BOUNDARY ^ seen_products)}")
harness = source_bytes["packages/claude-envoy/tests/channel-session-harness.ts"].decode()
if re.search(r"hostRecords|writesRows|claude-host-records", harness):
    fail("MAIN harness unexpectedly installs Claude host records")
expected_bun = show(next_d, ".bun-version").decode().strip()
if re.fullmatch(r"\d+\.\d+\.\d+", expected_bun) is None:
    fail("NEXT D .bun-version is not an exact Bun version")

output.mkdir(parents=True)
fixture = output / "fixture"
fixture.mkdir()
index = output / "next-d.index"
index_env = {**os.environ, "GIT_INDEX_FILE": str(index)}
index_env.pop("GIT_WORK_TREE", None)
index_env.pop("GIT_DIR", None)
git("read-tree", next_d, env=index_env)
git("-c", "core.autocrlf=false", "checkout-index", "--all", f"--prefix={fixture}/", env=index_env)

for path, entry in next_entries.items():
    at = fixture / path
    if entry["mode"] == "120000":
        if not at.is_symlink():
            fail(f"NEXT D symbolic link was not materialized: {path}")
        try:
            at.resolve().relative_to(fixture)
        except (ValueError, RuntimeError):
            fail(f"NEXT D symbolic link leaves the isolated fixture: {path}")
    elif not at.is_file() or at.is_symlink():
        fail(f"NEXT D source input was not materialized as a regular file: {path}")

removed = sorted(path for path in next_entries if path.startswith(TEST_ROOTS))
for root in TEST_ROOTS:
    at = fixture / root
    if at.is_dir():
        shutil.rmtree(at)
    elif at.exists() or at.is_symlink():
        at.unlink()
fixture_overlays = []
for path in sorted(overlay):
    at = fixture / path
    at.parent.mkdir(parents=True, exist_ok=True)
    at.write_bytes(source_bytes[path])
    fixture_overlays.append({**main_entries[path], "sha256": hashlib.sha256(source_bytes[path]).hexdigest()})

fixture_support = "packages/test-fixtures/package.json"
(fixture / fixture_support).write_bytes(show(main, fixture_support))
fixture_overlays.append({**main_entries[fixture_support], "sha256": hashlib.sha256(show(main, fixture_support)).hexdigest()})
production_inputs = []
for path, entry in sorted(next_entries.items()):
    if path.startswith(TEST_ROOTS):
        continue
    at = fixture / path
    data = os.readlink(at).encode() if at.is_symlink() else at.read_bytes()
    blob = hashlib.sha1(f"blob {len(data)}\0".encode() + data).hexdigest()
    if blob != entry["git_blob"]:
        fail(f"checkout altered NEXT D source bytes: {path}")
    production_inputs.append({**entry, "sha256": hashlib.sha256(data).hexdigest()})

command = ["bun", "test", "--parallel=4", "--timeout=60000", "--preload", "@legion/test-fixtures/row-deadline"]
command += [f"./tests/{name}.test.ts" for name in SUITES]
manifest = {
    "status": "source-prepared-not-run",
    "main_sha": main,
    "next_d_sha": next_d,
    "next_d_tree": git("rev-parse", f"{next_d}^{{tree}}").decode().strip(),
    "next_d_bun_preloads": preloads,
    "bun_version": expected_bun,
    "test_paths": TESTS,
    "main_overlay": fixture_overlays,
    "runtime_helper_edges": [{"from": "packages/test-fixtures/src/temporary-directories.ts", "to": runtime_helper}],
    "import_edges": edges,
    "next_d_direct_product_boundary": sorted(PRODUCT_BOUNDARY),
    "next_d_complete_inputs": "product-inputs.json",
    "removed_next_d_test_inputs": removed,
    "cwd_relative_to_output": "fixture/packages/claude-envoy",
    "argv": command,
    "dependency_argv": ["bun", "install", "--frozen-lockfile", "--ignore-scripts"],
}
(output / "manifest.json").write_text(json.dumps(manifest, indent=2) + "\n")
(output / "product-inputs.json").write_text(json.dumps(production_inputs, indent=2) + "\n")
(output / "main.sha").write_text(main + "\n")
(output / "next-d.sha").write_text(next_d + "\n")
for name in ["home", "tmp", "config", "state", "cache"]:
    (output / name).mkdir()
quoted_output = shlex.quote(str(output))
clean = (
    f'env -i PATH="$PATH" HOME={shlex.quote(str(output / "home"))} '
    f'TMPDIR={shlex.quote(str(output / "tmp"))} '
    f'XDG_CONFIG_HOME={shlex.quote(str(output / "config"))} '
    f'XDG_STATE_HOME={shlex.quote(str(output / "state"))} '
    f'XDG_CACHE_HOME={shlex.quote(str(output / "cache"))} '
    'BUN_RUNTIME_TRANSPILER_CACHE_PATH=0 '
)
verify = '''import hashlib, json, os, pathlib, subprocess, sys
out = pathlib.Path(sys.argv[1])
manifest = json.loads((out / "manifest.json").read_text())
fixture = out / "fixture"
for entry in manifest["main_overlay"] + json.loads((out / "product-inputs.json").read_text()):
    at = fixture / entry["path"]
    if entry["mode"] == "120000":
        if not at.is_symlink(): raise SystemExit(f"missing symbolic-link input: {at}")
        at.resolve().relative_to(fixture)
        data = os.readlink(at).encode()
    else:
        if not at.is_file() or at.is_symlink(): raise SystemExit(f"missing regular input: {at}")
        data = at.read_bytes()
    if hashlib.sha256(data).hexdigest() != entry["sha256"]:
        raise SystemExit(f"source input changed: {at}")
version = subprocess.check_output(["bun", "--version"], text=True).strip()
if version != manifest["bun_version"]:
    raise SystemExit(f"Bun is {version}, expected {manifest['bun_version']}")
modules = fixture / "node_modules"
if not modules.is_dir() or modules.is_symlink():
    raise SystemExit("run prepare-dependencies.sh in this isolated fixture first")
for directory in [modules, *fixture.glob("packages/*/node_modules")]:
    for at in directory.rglob("*"):
        if at.is_symlink():
            try: at.resolve().relative_to(fixture)
            except ValueError: raise SystemExit(f"dependency points outside the fixture: {at}")
'''
(output / "verify-inputs.py").write_text(verify)
(output / "prepare-dependencies.sh").write_text(
    "#!/usr/bin/env bash\nset -euo pipefail\n"
    + f"cd {shlex.quote(str(fixture))}\n"
    + clean + "bun install --frozen-lockfile --ignore-scripts\n"
)
(output / "run-named-tests.sh").write_text(
    "#!/usr/bin/env bash\nset -euo pipefail\n"
    + f"{clean}python3 {shlex.quote(str(output / 'verify-inputs.py'))} {quoted_output}\n"
    + f"cd {shlex.quote(str(fixture / 'packages/claude-envoy'))}\n"
    + "exec " + clean + shlex.join(command) + "\n"
)
(output / "command.txt").write_text(
    f"bash {shlex.quote(str(output / 'prepare-dependencies.sh'))}\n"
    + f"bash {shlex.quote(str(output / 'run-named-tests.sh'))}\n"
    + f"cwd: {fixture / 'packages/claude-envoy'}\n"
    + shlex.join(command) + "\n"
)
print(f"Prepared sources only: {output / 'manifest.json'}")
print(f"Remote dependency preparation: bash {output / 'prepare-dependencies.sh'}")
print(f"Remote named-suite command: bash {output / 'run-named-tests.sh'}")
PY
