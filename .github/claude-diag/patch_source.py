#!/usr/bin/env python3
"""Instrument three exact source paths, then restore their original Git blobs."""
import hashlib
import json
from pathlib import Path
import subprocess

EXPECTED = "1cbd1d4e5157dadc3427456e88a1996927c314d4"
EXPECTED_TREE = "37a0f93d4477c96b32a527c8af257eff988a1c34"
EXPECTED_PARENTS = (
    "33d76c4f6635b54ce296023b2296a7267b70de1a",
    "bbc4b6f5aba45204b754f5abe950bae8e42deb00",
)
PATHS = (
    "bazel/bun/runner.sh",
    "packages/claude-envoy/BUILD.bazel",
    "packages/claude-envoy/scripts/verify-build.sh",
)


def sha(data):
    return hashlib.sha256(data).hexdigest()


def replace_once(text, old, new):
    if text.count(old) != 1:
        raise ValueError("source shape differs; refusing anchor: " + repr(old))
    return text.replace(old, new, 1)


def instrument(originals):
    """Only whole, exact anchors are changed; no fuzzy patch or alternate source."""
    runner, build, verify = (originals[p].decode() for p in PATHS)
    source = '. "$LEGION_DIAG_PACKAGE/observe.sh"\n'
    runner = replace_once(runner, 'set -euo pipefail\n',
                          'set -euo pipefail\n' + source +
                          'trap \'diag_exit "$?"\' EXIT\n'
                          'diag_capture\n')
    runner = replace_once(runner, '  cp -RL "$TEST_SRCDIR/_main/." "$ws/"\n',
                          '  diag_enter runfiles-copy\n'
                          '  cp -RL "$TEST_SRCDIR/_main/." "$ws/"\n'
                          '  diag_leave runfiles-copy 0\n')
    runner = replace_once(runner, 'if [ "$deps_manifest" != - ]; then\n',
                          'diag_enter store-placement\n'
                          'if [ "$deps_manifest" != - ]; then\n')
    runner = replace_once(runner, '  done < "$deps/workspaces.txt"\nfi\n',
                          '  done < "$deps/workspaces.txt"\nfi\n'
                          'diag_leave store-placement 0\n')
    runner = replace_once(runner, 'trap \'rm -rf -- "$TMPDIR"\' EXIT',
                          'trap \'diag_rc=$?; diag_exit "$diag_rc"; '
                          'rm -rf -- "$TMPDIR"; exit "$diag_rc"\' EXIT')
    runner = replace_once(runner,
                          '  (cd "$ws" && bash -euo pipefail -c "$BUN_RUNNER_BEFORE")\n',
                          '  diag_enter target-before\n'
                          '  (cd "$ws" && bash -euo pipefail -c "$BUN_RUNNER_BEFORE")\n'
                          '  diag_leave target-before 0\n')
    runner = replace_once(runner, '"${command[@]}" || status=$?\n',
                          'diag_enter bun-command\n'
                          '"${command[@]}" || status=$?\n'
                          'diag_leave bun-command "$status"\n')
    before = '''_BUILT = """
(cd packages/claude-envoy && bash scripts/pack-skills.sh --restore)
(cd packages/claude-envoy && bun run verify-build "$TEST_TMPDIR/claude-envoy-built.tar")
rm -rf packages/claude-envoy/dist packages/claude-envoy/legion
tar -xf "$TEST_TMPDIR/claude-envoy-built.tar" -C packages/claude-envoy --no-same-owner
"""'''
    observed_before = '''_BUILT = """
. "$LEGION_DIAG_PACKAGE/observe.sh"
trap 'diag_exit "$?"' EXIT
diag_enter skills-restore
(cd packages/claude-envoy && bash scripts/pack-skills.sh --restore)
diag_leave skills-restore 0
diag_enter verify-build
(cd packages/claude-envoy && bun run verify-build "$TEST_TMPDIR/claude-envoy-built.tar")
diag_leave verify-build 0
diag_enter remove-copy-outputs
rm -rf packages/claude-envoy/dist packages/claude-envoy/legion
diag_leave remove-copy-outputs 0
diag_enter extract-built
tar -xf "$TEST_TMPDIR/claude-envoy-built.tar" -C packages/claude-envoy --no-same-owner
diag_leave extract-built 0
"""'''
    build = replace_once(build, before, observed_before)
    verify = replace_once(verify, 'set -euo pipefail\n',
                          'set -euo pipefail\n' + source +
                          'trap \'diag_exit "$?"\' EXIT\n')
    verify = replace_once(verify, 'scratch=$(mktemp -d)\n',
                          'diag_enter verify-scratch\nscratch=$(mktemp -d)\n')
    verify = replace_once(verify, 'trap \'rm -rf "$scratch"\' EXIT',
                          'trap \'diag_rc=$?; diag_exit "$diag_rc"; '
                          'rm -rf "$scratch"; exit "$diag_rc"\' EXIT')
    verify = replace_once(verify, 'second=$scratch/second\n',
                          'second=$scratch/second\ndiag_leave verify-scratch 0\n')
    for stage, command in (
        ("verify-build-first", 'bun scripts/build.ts --out "$first"'),
        ("verify-build-second", 'bun scripts/build.ts --out "$second"'),
        ("verify-archive", 'tar -cf "$tar_file" -C "$first" dist legion'),
        ("verify-check-built", '"$repo_root/.github/scripts/release-push.sh" check-built "$tar_file"'),
    ):
        verify = replace_once(verify, command + '\n',
                              'diag_enter ' + stage + '\n' + command + '\n' +
                              'diag_leave ' + stage + ' 0\n')
    # Keep the original conditional, both comparisons, and their failure status.
    verify = replace_once(verify, 'if ! differ=$(diff -r -q ',
                          'diag_enter verify-compare\nif ! differ=$(diff -r -q ')
    verify = replace_once(verify, '  exit 1\nfi\n',
                          '  diag_leave verify-compare 1\n  exit 1\nfi\n'
                          'diag_leave verify-compare 0\n')
    return dict(zip(PATHS, (x.encode() for x in (runner, build, verify))))


def git(root, *args):
    return subprocess.check_output(["git", "-C", str(root), *args])


def require_clean(root):
    status = git(root, "status", "--porcelain=v1", "--untracked-files=all", "--ignored=matching")
    if status:
        raise ValueError("source guard: source tree is not completely clean: " + status.decode(errors="replace"))


def apply(root, evidence):
    root, evidence = Path(root), Path(evidence)
    if git(root, "rev-parse", "HEAD").decode().strip() != EXPECTED:
        raise ValueError("setup incomplete: HEAD is not the original synthetic 40-SHA")
    if git(root, "rev-parse", "HEAD^{tree}").decode().strip() != EXPECTED_TREE:
        raise ValueError("setup incomplete: original synthetic commit tree differs")
    require_clean(root)
    header = git(root, "cat-file", "-p", "HEAD").split(b"\n\n", 1)[0]
    parents = tuple(line[7:].decode() for line in header.splitlines() if line.startswith(b"parent "))
    if parents != EXPECTED_PARENTS:
        raise ValueError("setup incomplete: original synthetic commit parents differ")
    originals = {}
    for path in PATHS:
        canonical = git(root, "show", EXPECTED + ":" + path)
        if (root / path).read_bytes() != canonical:
            raise ValueError("setup incomplete: source differs before patch: " + path)
        originals[path] = canonical
    package = json.loads(git(root, "show", EXPECTED + ":packages/claude-envoy/package.json"))
    if package["scripts"]["test"] != "bun test --timeout=150000 --preload @legion/test-fixtures/row-deadline":
        raise ValueError("setup incomplete: original test script differs")
    if package["scripts"]["verify-build"] != "bash scripts/verify-build.sh":
        raise ValueError("setup incomplete: original verify-build command differs")
    guards = {
        ".bun-version": "1.4.4",
        ".bazelversion": "8.9.0",
        ".claude-code-pin": "2.1.311",
        ".codex-pin": "0.171.0 sha512-9z17t4bbUJ9UCIb49O4PoA+ki+45q3rd8nZ8PeH6sYnlKkBld/Xpo/OS3h3Ti954+foshX4o7k5TCU8N7zzqQA==",
        "packages/claude-envoy/package.json": None,
        "packages/claude-envoy/bunfig.toml": None,
        "packages/claude-envoy/tests/mod.test.ts": None,
        "bazel/bun/defs.bzl": None,
        "bazel/bun/repositories.bzl": None,
        "scripts/e2e/lib/process-tree.sh": None,
        ".github/workflows/ci-job-claude-envoy.yaml": None,
        ".github/scripts/ci-tools.sh": None,
        ".github/ci-tools.yaml": None,
        ".github/actions/setup-bazel/action.yml": None,
    }
    inputs = {}
    for path, expected in guards.items():
        data = git(root, "show", EXPECTED + ":" + path)
        if (root / path).read_bytes() != data:
            raise ValueError("setup incomplete: unchanged input differs: " + path)
        if expected is not None and data.decode().strip() != expected:
            raise ValueError("setup incomplete: original tool pin differs: " + path)
        inputs[path] = sha(data)
    if git(root, "ls-tree", EXPECTED, "--", "tools/bazel").strip():
        raise ValueError("setup incomplete: original source has a tools/bazel wrapper")
    bunfig = (root / "packages/claude-envoy/bunfig.toml").read_text()
    if 'preload = ["../contracts/src/held-secrets-test-preload.ts", "./tests/no-transpiler-cache-preload.ts"]' not in bunfig:
        raise ValueError("setup incomplete: original bunfig preloads differ")
    for required in ('before = _BUILT,', 'env = {"LEGION_E2E": "1"}', 'store_in_copy = True,'):
        if required not in originals[PATHS[1]].decode():
            raise ValueError("setup incomplete: original target shape differs: " + required)
    patched = instrument(originals)
    backup = evidence / "source-backup"
    backup.mkdir()
    manifest = {"source": EXPECTED, "tree": EXPECTED_TREE, "parents": parents,
                "unchanged_inputs": inputs, "files": {}}
    for index, path in enumerate(PATHS):
        (backup / str(index)).write_bytes(originals[path])
        manifest["files"][path] = {
            "backup": str(index), "original_sha256": sha(originals[path]),
            "instrumented_sha256": sha(patched[path]),
        }
    # Write the manifest before any source write, allowing partial-apply reversal.
    (evidence / "source-guard.json").write_text(json.dumps(manifest, indent=2) + "\n")
    for path in PATHS:
        (root / path).write_bytes(patched[path])
    return manifest


def reverse(root, evidence):
    root, evidence = Path(root), Path(evidence)
    manifest_path = evidence / "source-guard.json"
    if not manifest_path.exists():
        require_clean(root)
        return {"restoration": "not-applied-clean"}
    manifest = json.loads(manifest_path.read_text())
    if git(root, "rev-parse", "HEAD").decode().strip() != EXPECTED:
        raise ValueError("source guard: refusing reversal on a different HEAD")
    if git(root, "rev-parse", "HEAD^{tree}").decode().strip() != EXPECTED_TREE:
        raise ValueError("source guard: refusing reversal on a different tree")
    for path, item in manifest["files"].items():
        if sha((root / path).read_bytes()) not in (item["original_sha256"], item["instrumented_sha256"]):
            raise ValueError("source guard: refusing to overwrite an intervening edit: " + path)
    backups = {}
    for path, item in manifest["files"].items():
        data = (evidence / "source-backup" / item["backup"]).read_bytes()
        if sha(data) != item["original_sha256"]:
            raise ValueError("source guard: backup changed: " + path)
        backups[path] = data
    for path, data in backups.items():
        (root / path).write_bytes(data)
    for path in PATHS:
        if (root / path).read_bytes() != git(root, "show", EXPECTED + ":" + path):
            raise ValueError("source guard: reversal mismatch: " + path)
    require_clean(root)
    return {"restoration": "exact-original-bytes-and-clean-tree", "source": EXPECTED,
            "tree": EXPECTED_TREE, "paths": list(PATHS)}


if __name__ == "__main__":
    import sys
    if len(sys.argv) != 4 or sys.argv[1] not in ("apply", "reverse"):
        raise SystemExit("usage: patch_source.py apply|reverse SOURCE EVIDENCE")
    print(json.dumps((apply if sys.argv[1] == "apply" else reverse)(sys.argv[2], sys.argv[3]), indent=2))
