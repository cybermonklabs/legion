#!/usr/bin/env python3
"""Stage one archive for each change_base declaration in MODULE.bazel."""

import argparse
import ast
import json
import os
import re
import subprocess
import tarfile
import tempfile
from pathlib import Path


HERE = Path(__file__).resolve().parent


def declarations(module):
    # The declarations are literal calls, so neither Bazel nor Starlark evaluation is needed.
    repos = {}
    for stmt in ast.parse(module.read_text(), filename=str(module)).body:
        if not isinstance(stmt, ast.Expr) or not isinstance(stmt.value, ast.Call):
            continue
        call = stmt.value
        if not isinstance(call.func, ast.Name) or call.func.id != "change_base":
            continue
        if call.args or any(kw.arg is None for kw in call.keywords):
            raise ValueError(f"{module}:{stmt.lineno}: expected literal change_base keyword arguments")
        config = {kw.arg: ast.literal_eval(kw.value) for kw in call.keywords}
        name = config.get("name", "")
        if not re.fullmatch(r"[A-Za-z][A-Za-z0-9_.-]*", name) or name in repos:
            raise ValueError(f"{module}:{stmt.lineno}: invalid or duplicate change_base name {name!r}")
        if config.keys() - {"name", "archive", "names", "paths", "move_origins", "scan_root"} or not config.get("paths"):
            raise ValueError(f"{module}:{stmt.lineno}: invalid change_base attributes for {name}")
        scan_root = config.get("scan_root", "")
        if not isinstance(scan_root, str) or (scan_root and (
                scan_root.startswith("/") or "\\" in scan_root or "\r" in scan_root or "\n" in scan_root or
                scan_root != "." and any(part in ("", ".", "..") for part in scan_root.split("/")))):
            raise ValueError(f"{module}:{stmt.lineno}: invalid scan_root {scan_root!r}")
        if not scan_root:
            config.pop("scan_root", None)
        repos[name] = {"archive": False, "names": [], **config}
    if not repos:
        raise ValueError(f"{module}: no change_base declarations")
    return repos


def move_origins(root, commit, payload, config, env, mode, head):
    lists = {path: (payload / "files" / path).is_file() for path in config["paths"]}
    if not any(lists.values()):
        return lists
    if not all(lists.values()):
        raise ValueError("move_origins requires all selected base lists or none")
    named = (payload / "named").read_bytes().split(b"\0")
    base_maps = {os.fsdecode(path) for path in named}
    added = [path for path in (root / "tools/moves/registry").glob("*/manifest.json")
             if path.relative_to(root).as_posix() not in base_maps]
    if not added and mode == "head":
        return lists
    program = os.environ.get("DISPATCH_CROSSING_PROVENANCE")
    command = [program] if program else ["go", "-C", root / "tools", "run", "./moves/cmd/crossing-provenance"]
    if env.get("GIT_NO_LAZY_FETCH") == "1":
        command.append("--no-lazy-fetch")
    command.extend(["--mode", mode, "--head", head])
    if config.get("scan_root"):
        command.extend(["--scan-root", config["scan_root"]])
    data = subprocess.check_output([*command, root, commit, *config["paths"]], env=env)
    json.loads(data)
    (payload / "origins.json").write_bytes(data)
    return lists


def materialize(root, files, listing, env):
    if not listing:
        return
    command = ["git", "-C", root, "cat-file", "--batch"]
    with subprocess.Popen(command, stdin=subprocess.PIPE, stdout=subprocess.PIPE, env=env) as git:
        for entry in listing.removesuffix(b"\0").split(b"\0"):
            oid, path = entry.split(b"\t", 1)
            git.stdin.write(oid + b"\n")
            git.stdin.flush()
            header = git.stdout.readline().split()
            if len(header) != 3 or header[:2] != [oid, b"blob"]:
                raise ValueError(f"cannot read base blob {oid.decode()} at {os.fsdecode(path)!r}")
            size = int(header[2])
            data = git.stdout.read(size)
            if len(data) != size or git.stdout.read(1) != b"\n":
                raise ValueError(f"truncated base blob {oid.decode()} at {os.fsdecode(path)!r}")
            file = files / os.fsdecode(path)
            file.parent.mkdir(parents=True, exist_ok=True)
            file.write_bytes(data)
        git.stdin.close()
        if git.wait():
            raise subprocess.CalledProcessError(git.returncode, command)


def stage(root, commit, destination, fetch_missing_blobs, repository):
    if destination.exists():
        raise ValueError(f"snapshot destination already exists: {destination}")
    mode = os.environ.get("REGISTRY_MODE", "head")
    if mode not in ("head", "merged-range"):
        raise ValueError(f"REGISTRY_MODE is {mode!r}; expected head or merged-range")
    configs = declarations(root / "MODULE.bazel")
    if repository:
        if repository not in configs:
            raise ValueError(f"no change_base declaration named {repository}")
        configs = {repository: configs[repository]}
    env = {k: v for k, v in os.environ.items() if k not in {
        "GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR",
        "GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES",
    }}
    env.update(
        GIT_NO_LAZY_FETCH="0" if fetch_missing_blobs else "1",
        GIT_NO_REPLACE_OBJECTS="1",
        GIT_TERMINAL_PROMPT="0",
    )
    destination.parent.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(prefix="change-base-", dir=destination.parent) as temp:
        scratch = Path(temp)
        staged = scratch / "snapshots"
        staged.mkdir()
        for name, config in configs.items():
            payload = scratch / name
            payload.mkdir()
            args = ["bash", HERE / "change-base.sh", "--local-commit", "--list-blobs"]
            for pattern in config["names"]:
                args.extend(["--name", pattern])
            listing = subprocess.check_output([*args, root, commit, payload, *config["paths"]], env=env)
            materialize(root, payload / "files", listing, env)
            if config.get("move_origins"):
                head = subprocess.check_output(["git", "-C", root, "rev-parse", "HEAD"], env=env).decode().strip()
                lists = move_origins(root, commit, payload, config, env, mode, head)
            if config["archive"]:
                subprocess.run(["bash", HERE / "change-base-archive.sh", payload], check=True)
            snapshot = {"commit": commit, **config}
            if config.get("move_origins"):
                current_head = subprocess.check_output(["git", "-C", root, "rev-parse", "HEAD"], env=env).decode().strip()
                if current_head != head:
                    raise ValueError(f"HEAD changed from {head} to {current_head} during staging. Stage again with HEAD unchanged.")
                snapshot["head"] = head
                snapshot["mode"] = mode
                snapshot["lists"] = lists
            (payload / "snapshot.json").write_text(json.dumps(snapshot) + "\n")
            with tarfile.open(staged / f"{name}.tar", "w", format=tarfile.GNU_FORMAT) as output:
                for path in sorted(payload.rglob("*"), key=lambda p: os.fsencode(p.relative_to(payload))):
                    if not path.is_file():
                        continue
                    entry = tarfile.TarInfo(path.relative_to(payload).as_posix())
                    with path.open("rb") as data:
                        entry.size = os.fstat(data.fileno()).st_size
                        output.addfile(entry, data)
        staged.rename(destination)
    print(f"Staged {len(configs)} change-base snapshots for {commit} in {destination}")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("commit", help="full commit ID already in the checkout")
    parser.add_argument("destination", type=Path, help="directory to create for the snapshot archives")
    parser.add_argument("--repository", help="stage only the named change_base declaration")
    parser.add_argument(
        "--fetch-missing-blobs",
        action="store_true",
        help="permit Git's configured promisor remote to supply missing objects during staging",
    )
    args = parser.parse_args()
    try:
        stage(HERE.parent, args.commit, args.destination.absolute(), args.fetch_missing_blobs, args.repository)
    except (OSError, ValueError, subprocess.CalledProcessError) as error:
        parser.exit(1, f"stage-change-base: {error}\n")


if __name__ == "__main__":
    main()
