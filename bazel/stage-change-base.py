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
        if config.keys() - {"name", "archive", "blobs", "exclude_paths", "include_revision", "names", "paths", "preserve_symlinks", "suffixes"} or not config.get("paths"):
            raise ValueError(f"{module}:{stmt.lineno}: invalid change_base attributes for {name}")
        if config.get("archive") and config.get("blobs"):
            raise ValueError(f"{module}:{stmt.lineno}: blobs and archive cannot both be True")
        if "include_revision" in config and not isinstance(config["include_revision"], bool):
            raise ValueError(f"{module}:{stmt.lineno}: include_revision must be a boolean")
        if not config.get("include_revision", False):
            config.pop("include_revision", None)
        if "preserve_symlinks" in config and not isinstance(config["preserve_symlinks"], bool):
            raise ValueError(f"{module}:{stmt.lineno}: preserve_symlinks must be a boolean")
        if config.get("preserve_symlinks", False):
            if not config.get("archive"):
                raise ValueError(f"{module}:{stmt.lineno}: preserve_symlinks requires archive = True")
        else:
            config.pop("preserve_symlinks", None)
        excluded = config.get("exclude_paths", [])
        if not isinstance(excluded, list) or any(
            not isinstance(path, str) or not path or path.startswith("/")
            or "\n" in path or any(part in ("", ".", "..") for part in path.removesuffix("/").split("/"))
            for path in excluded
        ):
            raise ValueError(f"{module}:{stmt.lineno}: exclude_paths must hold relative file or directory paths")
        if not excluded:
            config.pop("exclude_paths", None)
        for suffix in config.get("suffixes", []):
            if not suffix or "/" in suffix or "\n" in suffix:
                raise ValueError(f"{module}:{stmt.lineno}: invalid file-name suffix {suffix!r}")
        for optional in ("blobs", "suffixes"):
            if not config.get(optional):
                config.pop(optional, None)
        repos[name] = {"archive": False, "names": [], **config}
    if not repos:
        raise ValueError(f"{module}: no change_base declarations")
    return repos


def validate_links(entries, links):
    directories = {b""}
    for name in entries:
        parent = name
        while b"/" in parent:
            parent = parent.rsplit(b"/", 1)[0]
            if parent in entries:
                raise ValueError(f"base path writes through a non-directory: {os.fsdecode(name)!r}")
            directories.add(parent)
    for name in links:
        resolved = []
        pending = name.split(b"/")
        followed = 0
        while pending:
            part, *pending = pending
            if part in (b"", b"."):
                continue
            if part == b"..":
                if not resolved:
                    raise ValueError(f"base link {os.fsdecode(name)!r} escapes the selected source tree")
                resolved.pop()
                continue
            candidate = b"/".join([*resolved, part])
            if candidate in links:
                followed += 1
                if followed > 40:
                    raise ValueError(f"base link {os.fsdecode(name)!r} has a cycle or exceeds 40 links")
                pending = links[candidate].split(b"/") + pending
                continue
            if candidate not in entries and candidate not in directories:
                raise ValueError(f"base link {os.fsdecode(name)!r} has an omitted or missing target {os.fsdecode(candidate)!r}")
            if candidate in entries and pending:
                raise ValueError(f"base link {os.fsdecode(name)!r} traverses a non-directory {os.fsdecode(candidate)!r}")
            resolved.append(part)


def materialize(root, files, listing, env, preserve_symlinks=False):
    if not listing:
        return
    entries = {}
    for entry in listing.removesuffix(b"\0").split(b"\0"):
        header, path = entry.split(b"\t", 1)
        mode, oid = header.split(b" ", 1) if preserve_symlinks else (b"100644", header)
        if preserve_symlinks and (
            mode not in (b"100644", b"100755", b"120000")
            or b"\\" in path
            or any(part in (b"", b".", b"..") for part in path.split(b"/"))
        ):
            raise ValueError(f"invalid base source path or mode: {path!r}, {mode!r}")
        if path in entries and entries[path] != (mode, oid):
            raise ValueError(f"conflicting base source records: {path!r}")
        entries[path] = (mode, oid)
    if preserve_symlinks:
        validate_links(entries, {})
        if files.is_symlink() or files.exists() and (not files.is_dir() or any(files.iterdir())):
            raise ValueError(f"base materialization requires an empty destination: {files}")
        files.mkdir(parents=True, exist_ok=True)
    links = {}
    command = ["git", "-C", root, "cat-file", "--batch"]
    with tempfile.TemporaryFile() as requests:
        requests.writelines(oid + b"\n" for mode, oid in entries.values())
        requests.seek(0)
        with subprocess.Popen(command, stdin=requests, stdout=subprocess.PIPE, env=env) as git:
            for path, (mode, oid) in entries.items():
                header = git.stdout.readline().split()
                if len(header) != 3 or header[:2] != [oid, b"blob"]:
                    raise ValueError(f"cannot read base blob {oid.decode()} at {os.fsdecode(path)!r}")
                size = int(header[2])
                data = git.stdout.read(size)
                if len(data) != size or git.stdout.read(1) != b"\n":
                    raise ValueError(f"truncated base blob {oid.decode()} at {os.fsdecode(path)!r}")
                file = files / os.fsdecode(path)
                if mode == b"120000":
                    if not data or data.startswith(b"/") or b"\\" in data or b"\0" in data:
                        raise ValueError(f"invalid base link {os.fsdecode(path)!r}: {data!r}")
                    links[path] = data
                    continue
                file.parent.mkdir(parents=True, exist_ok=True)
                with file.open("xb" if preserve_symlinks else "wb") as output:
                    output.write(data)
                if preserve_symlinks:
                    file.chmod(0o755 if mode == b"100755" else 0o644)
            if git.wait():
                raise subprocess.CalledProcessError(git.returncode, command)
    if preserve_symlinks:
        validate_links(entries, links)
        for path, target in links.items():
            file = files / os.fsdecode(path)
            file.parent.mkdir(parents=True, exist_ok=True)
            file.symlink_to(os.fsdecode(target))


def stage(root, commit, destination, fetch_missing_blobs, repository):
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
        for name, config in configs.items():
            payload = scratch / name
            payload.mkdir()
            args = ["bash", HERE / "change-base.sh", "--local-commit", "--list-blobs"]
            preserve_symlinks = config.get("preserve_symlinks", False)
            if preserve_symlinks:
                args.append("--preserve-symlinks")
            for pattern in config["names"]:
                args.extend(["--name", pattern])
            for suffix in config.get("suffixes", []):
                args.extend(["--suffix", suffix])
            for excluded in config.get("exclude_paths", []):
                args.extend(["--exclude-path", excluded])
            if config.get("blobs"):
                args.append("--oids-only")
            listing = subprocess.check_output([*args, root, commit, payload, *config["paths"]], env=env)
            if config.get("blobs"):
                rows = {}
                for entry in listing.removesuffix(b"\0").split(b"\0") if listing else []:
                    oid, file_name = entry.split(b"\t", 1)
                    if b"\n" in file_name or b"\t" in file_name:
                        raise ValueError(f"a blob-list path contains a tab or newline: {file_name!r}")
                    rows[file_name] = oid
                (payload / "blobs").write_bytes(b"".join(rows[file_name] + b"\t" + file_name + b"\n" for file_name in sorted(rows)))
            else:
                materialize(root, payload / "files", listing, env, preserve_symlinks)
            if config["archive"]:
                archive_args = ["--preserve-symlinks"] if preserve_symlinks else []
                subprocess.run(["bash", HERE / "change-base-archive.sh", *archive_args, payload], check=True)
            if config.get("include_revision", False):
                (payload / "revision").write_text(commit + "\n")
            (payload / "snapshot.json").write_text(json.dumps({"commit": commit, **config}) + "\n")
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
    parser.add_argument("commit", nargs="?", help="full commit ID already in the checkout")
    parser.add_argument("destination", nargs="?", type=Path, help="directory to create for the snapshot archives")
    parser.add_argument("--materialize", nargs=3, metavar=("GIT_DIRECTORY", "FILES", "LISTING"), help=argparse.SUPPRESS)
    parser.add_argument("--repository", help="stage only the named change_base declaration")
    parser.add_argument(
        "--fetch-missing-blobs",
        action="store_true",
        help="permit Git's configured promisor remote to supply missing objects during staging",
    )
    args = parser.parse_args()
    try:
        if args.materialize:
            if args.commit or args.destination:
                parser.error("--materialize cannot be combined with snapshot arguments")
            root, files, listing = map(Path, args.materialize)
            materialize(root, files, listing.read_bytes(), os.environ, preserve_symlinks=True)
        else:
            if args.commit is None or args.destination is None:
                parser.error("commit and destination are required")
            stage(HERE.parent, args.commit, args.destination.absolute(), args.fetch_missing_blobs, args.repository)
    except (OSError, ValueError, subprocess.CalledProcessError) as error:
        parser.exit(1, f"stage-change-base: {error}\n")


if __name__ == "__main__":
    main()
