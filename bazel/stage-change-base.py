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
        if config.keys() - {"name", "archive", "names", "paths", "commit_variable", "fallback_commit_variable"} or not config.get("paths"):
            raise ValueError(f"{module}:{stmt.lineno}: invalid change_base attributes for {name}")
        repos[name] = {
            "archive": False,
            "names": [],
            "commit_variable": "LEGION_BASE_SHA",
            "fallback_commit_variable": "",
            **config,
        }
    if not repos:
        raise ValueError(f"{module}: no change_base declarations")
    return repos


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


def stage(root, commit, destination, fetch_missing_blobs, repository, commits=None):
    commits = {"LEGION_BASE_SHA": commit, **(commits or {})}
    if destination.exists():
        raise ValueError(f"snapshot destination already exists: {destination}")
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
        staged_count = 0
        for name, config in configs.items():
            variable = config.pop("commit_variable", "LEGION_BASE_SHA")
            fallback = config.pop("fallback_commit_variable", "")
            at = commits.get(variable)
            if not at and fallback:
                variable = fallback
                at = commits.get(variable)
            if not at:
                print(f"Not staging {name}: no --commit {variable}=<commit>")
                continue
            payload = scratch / name
            payload.mkdir()
            args = ["bash", HERE / "change-base.sh", "--local-commit", "--list-blobs"]
            for pattern in config["names"]:
                args.extend(["--name", pattern])
            listing = subprocess.check_output([*args, root, at, payload, *config["paths"]], env=env)
            materialize(root, payload / "files", listing, env)
            if config["archive"]:
                subprocess.run(["bash", HERE / "change-base-archive.sh", payload], check=True)
            (payload / "snapshot.json").write_text(json.dumps({"commit": at, **config}) + "\n")
            staged_count += 1
            with tarfile.open(staged / f"{name}.tar", "w", format=tarfile.GNU_FORMAT) as output:
                for path in sorted(payload.rglob("*"), key=lambda p: os.fsencode(p.relative_to(payload))):
                    if not path.is_file():
                        continue
                    entry = tarfile.TarInfo(path.relative_to(payload).as_posix())
                    with path.open("rb") as data:
                        entry.size = os.fstat(data.fileno()).st_size
                        output.addfile(entry, data)
        staged.rename(destination)
    print(f"Staged {staged_count} change-base snapshots for {commit} in {destination}")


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
    parser.add_argument(
        "--commit",
        action="append",
        default=[],
        dest="variable_commits",
        metavar="VARIABLE=COMMIT",
        help="the commit of each declaration whose commit_variable is VARIABLE, such as LEGION_MIGRATION_BASE_SHA or LEGION_PREVIOUS_RELEASE_SHA; without it, use fallback_commit_variable when declared, otherwise do not stage the declaration",
    )
    args = parser.parse_args()
    commits = {}
    for entry in args.variable_commits:
        variable, sep, value = entry.partition("=")
        if not sep or not variable:
            parser.exit(2, f"stage-change-base: --commit {entry!r} is not VARIABLE=COMMIT\n")
        commits[variable] = value
    try:
        stage(HERE.parent, args.commit, args.destination.absolute(), args.fetch_missing_blobs, args.repository, commits)
    except (OSError, ValueError, subprocess.CalledProcessError) as error:
        parser.exit(1, f"stage-change-base: {error}\n")


if __name__ == "__main__":
    main()
