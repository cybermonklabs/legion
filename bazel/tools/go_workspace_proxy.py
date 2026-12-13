#!/usr/bin/env python3
"""Materialize a native Go workspace's checksum-verified file proxy.

Only repository materialization uses the upstream proxy. The published tree
contains protocol files, not an extracted module cache or mutable proxy indexes.
"""

import argparse
import json
import os
from pathlib import Path, PurePosixPath
import shutil
import subprocess
import sys
import tempfile
import time


def go_environment(go):
    """Use the declared SDK, with no host Go configuration or module cache."""
    env = {key: value for key, value in os.environ.items() if not key.startswith("GO")}
    env.update(
        GO111MODULE="on",
        GOENV="off",
        GOROOT=str(go.resolve().parent.parent),
        GOTOOLCHAIN="local",
        GOWORK="off",
        GOPROXY="off",
        GOSUMDB="off",
        GOPRIVATE="",
        GONOPROXY="",
        GONOSUMDB="",
    )
    return env


def workspace_inputs(go, workspace):
    """List optional sums too, so the repository rule watches their absence."""
    result = subprocess.run(
        [str(go), "work", "edit", "-json", str(workspace / "go.work")],
        env=go_environment(go),
        check=True,
        capture_output=True,
        text=True,
    )
    inputs = {"go.work", "go.work.sum"}
    for member in json.loads(result.stdout).get("Use") or []:
        path = PurePosixPath(member["DiskPath"])
        if path.is_absolute() or ".." in path.parts:
            raise ValueError(f"workspace member must stay inside the workspace: {path}")
        inputs.update(str(path / name) for name in ("go.mod", "go.sum"))
    return sorted(inputs)


def remove_scratch(scratch):
    # Go extracts read-only module directories. Make only our own scratch tree
    # removable; never chmod the checkout, SDK, proxy input or a host cache.
    for directory, _, _ in os.walk(scratch):
        os.chmod(directory, 0o700)
    shutil.rmtree(scratch)


def materialize(go, workspace, output, goproxy):
    started = time.monotonic_ns()
    download_ns = None
    counts = {".info": 0, ".mod": 0, ".zip": 0}
    protocol_bytes = 0
    if output.exists():
        raise ValueError(f"refusing to overwrite an existing proxy: {output}")
    inputs = workspace_inputs(go, workspace)
    output.parent.mkdir(parents=True, exist_ok=True)
    scratch = Path(tempfile.mkdtemp(prefix=".go-workspace-", dir=output.parent))
    try:
        staged = scratch / "workspace"
        before = {}
        for name in inputs:
            source = workspace / name
            before[name] = source.read_bytes() if source.exists() else None
            if before[name] is not None:
                target = staged / name
                target.parent.mkdir(parents=True, exist_ok=True)
                target.write_bytes(before[name])

        env = go_environment(go)
        cache = scratch / "modcache"
        env.update(
            GOWORK=str(staged / "go.work"),
            GOPROXY=goproxy,
            GOMODCACHE=str(cache),
            GOPATH=str(scratch / "gopath"),
            GOCACHE=str(scratch / "gocache"),
        )
        # A fresh cache makes Go authenticate every ZIP and go.mod against the
        # staged committed sums. `all` also loads unselected versions' go.mod
        # files, which a later graph load needs even when no ZIP is selected.
        download_started = time.monotonic_ns()
        subprocess.run([str(go), "mod", "download", "all"], cwd=staged, env=env, check=True)
        download_ns = time.monotonic_ns() - download_started
        changed = []
        for name, original in before.items():
            path = staged / name
            actual = path.read_bytes() if path.exists() else None
            if actual != original:
                changed.append(name)
        if changed:
            raise ValueError(
                "go mod download changed committed input copies (missing checksums or graph edits): "
                + ", ".join(changed)
                + "; update and commit the workspace inputs before materializing"
            )

        proxy = scratch / "proxy"
        proxy.mkdir()
        files = []
        # Whitelist protocol files, including .mod files for unselected versions.
        # Never publish cache locks/ziphashes, @v/list, @latest or sumdb state.
        for source in sorted((cache / "cache" / "download").rglob("*")):
            if source.parent.name != "@v" or source.suffix not in (".info", ".mod", ".zip"):
                continue
            relative = source.relative_to(cache / "cache" / "download")
            if relative.parts[0] == "sumdb" or not source.is_file():
                continue
            target = proxy / relative
            target.parent.mkdir(parents=True, exist_ok=True)
            try:
                size = source.stat().st_size
            except OSError:
                protocol_bytes = None
            else:
                if protocol_bytes is not None:
                    protocol_bytes += size
            counts[source.suffix] += 1
            source.rename(target)
            files.append(relative.as_posix())
        (proxy / "ROOT").write_text("".join(name + "\n" for name in files), encoding="utf-8")
        # Nothing is published until Go verification and every comparison pass.
        proxy.rename(output)
    finally:
        remove_scratch(scratch)
    print("STALL_DIAGNOSTIC " + json.dumps({
        "schema": 1,
        "diagnostic": True,
        "kind": "offline-proxy-materialization",
        "elapsed_ns": time.monotonic_ns() - started,
        "download_verify_extract_ns": download_ns,
        "info_files": counts[".info"],
        "mod_files": counts[".mod"],
        "zip_files": counts[".zip"],
        "protocol_bytes": protocol_bytes,
    }, separators=(",", ":")), file=sys.stderr)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("action", choices=("inputs", "materialize"))
    parser.add_argument("--go", required=True, type=Path)
    parser.add_argument("--workspace", required=True, type=Path)
    parser.add_argument("--output", type=Path)
    parser.add_argument("--goproxy", default="https://proxy.golang.org")
    args = parser.parse_args()
    go = args.go.resolve()
    workspace = args.workspace.resolve()
    try:
        if args.action == "inputs":
            print(json.dumps(workspace_inputs(go, workspace)))
        else:
            if args.output is None:
                parser.error("materialize requires --output")
            materialize(go, workspace, args.output.absolute(), args.goproxy)
    except subprocess.CalledProcessError as error:
        if error.stderr:
            print(error.stderr, file=sys.stderr, end="")
        print(f"go_workspace_proxy: Go exited {error.returncode}", file=sys.stderr)
        return 1
    except (OSError, ValueError) as error:
        print(f"go_workspace_proxy: {error}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
