#!/usr/bin/env python3
"""Exercise the contracts BUILD globs in an isolated Bazel workspace.

Run with `python3 packages/contracts/glob_graph_test.py` on a machine with Bazel.
The fixture loads the real BUILD file; only unrelated rule implementations and
cross-package labels are replaced so this checks package loading, not Bun.
"""

import argparse
import hashlib
from pathlib import Path
import subprocess
import tempfile


BUILD = Path(__file__).with_name("BUILD.bazel")
GENERATED = (
    "schemas/dispatch-openapi.json",
    "schemas/dispatch-openapi-v2.json",
    "schemas/dispatch-openapi-test-hooks.json",
    "src/dispatch-api.generated.ts",
    "src/dispatch-api-v2.generated.ts",
    "src/dispatch-api-test-hooks.generated.ts",
    "dist/index.js",
)
SCHEMAS = (
    "schemas/dispatch-openapi/metadata.json",
    "schemas/dispatch-openapi-v2/metadata.json",
    "schemas/dispatch-openapi-test-hooks/metadata.json",
)
SOURCE = "src/dispatch-api.ts"
TARGETS = (
    "bun_test", "typecheck", "build", "check_go", "srcs", "all_files",
    "context_files", "files_all", "files_src_dispatch_apiany_ts", "api_documents",
)


def put(root, path, content):
    file = root / "packages/contracts" / path
    file.parent.mkdir(parents=True, exist_ok=True)
    file.write_text(content)


def query(root, output_root, target):
    result = subprocess.run(
        [
            "bazel", f"--output_user_root={output_root}", "query",
            "--enable_bzlmod=false", "--enable_workspace", "--output=label",
            f"labels(srcs, //packages/contracts:{target})",
        ],
        cwd=root, text=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE, check=True,
    )
    prefix = "//packages/contracts:"
    return {line[len(prefix):] for line in result.stdout.splitlines() if line.startswith(prefix)}


def fingerprint(root, paths):
    digest = hashlib.sha256()
    for path in sorted(paths):
        file = root / "packages/contracts" / path
        if file.is_file():
            digest.update(path.encode())
            digest.update(file.read_bytes())
    return digest.hexdigest()


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--build", type=Path, default=BUILD, help="BUILD file to exercise")
    args = parser.parse_args()
    with tempfile.TemporaryDirectory(prefix="contracts-glob-") as tmp:
        root = Path(tmp) / "ws"
        package = root / "packages/contracts"
        package.mkdir(parents=True)
        (package / "BUILD.bazel").write_bytes(args.build.read_bytes())
        (root / "WORKSPACE").write_text('workspace(name = "glob_control")\n')
        for directory in ("bazel/bun", "bazel/go"):
            (root / directory).mkdir(parents=True)
            (root / directory / "BUILD.bazel").write_text("")
        (root / "bazel/go/defs.bzl").write_text('CONTEXT_EXCLUDED = ["**/*_test.go", "**/testdata/**"]\n')
        (root / "bazel/bun/defs.bzl").write_text('''API_GENERATED = ""
def _local(items):
    return [item for item in items if not item.startswith("//")]
def bun_test(name, srcs, data = [], **kwargs):
    native.filegroup(name = name, srcs = _local(srcs + data))
def bun_script_test(name, data = [], **kwargs):
    native.filegroup(name = name, srcs = _local(data))
def bun_output(name, srcs, **kwargs):
    native.filegroup(name = name, srcs = _local(srcs))
''')
        for path in (*SCHEMAS, SOURCE, "scripts/gen-api.ts", "scripts/openapi-files.ts"):
            put(root, path, "original\n")
        output_root = Path(tmp) / "bazel-output"
        try:
            before = {target: query(root, output_root, target) for target in TARGETS}
            for path in GENERATED:
                put(root, path, "generated\n")
            after = {target: query(root, output_root, target) for target in TARGETS}
            for target in TARGETS:
                assert before[target] == after[target], f"{target} changed: {before[target] ^ after[target]}"
                assert not set(GENERATED) & after[target], f"{target} includes generated output"
            schema_targets = ("bun_test", "typecheck", "build", "check_go", "all_files", "context_files", "files_all", "api_documents")
            source_targets = ("bun_test", "typecheck", "build", "check_go", "srcs", "all_files", "context_files", "files_all", "files_src_dispatch_apiany_ts")
            for path, targets in [(schema, schema_targets) for schema in SCHEMAS] + [(SOURCE, source_targets)]:
                for target in targets:
                    assert path in after[target], f"{target} lost {path}"
                old = {target: fingerprint(root, after[target]) for target in targets}
                put(root, path, "changed\n")
                for target in targets:
                    assert fingerprint(root, after[target]) != old[target], f"{target} missed a change to {path}"
            print("contracts glob graph: generated outputs excluded; real inputs retained")
        finally:
            subprocess.run(
                ["bazel", f"--output_user_root={output_root}", "shutdown"],
                cwd=root, check=True,
            )


if __name__ == "__main__":
    main()
