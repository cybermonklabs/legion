#!/usr/bin/env python3
"""Describe the native PostgreSQL installation without starting a server."""

import hashlib
import json
import os
import shutil
import subprocess
import sys
from pathlib import Path


def command(args):
    result = subprocess.run(args, capture_output=True, text=True, check=False)
    if result.returncode:
        raise RuntimeError(f"{args!r} exited {result.returncode}: {result.stdout}{result.stderr}")
    return result.stdout.strip()


def files_under(root):
    seen = set()
    for directory, children, files in os.walk(root, followlinks=True):
        real = Path(directory).resolve()
        if real in seen:
            children[:] = []
            continue
        seen.add(real)
        for name in files:
            path = Path(directory, name)
            if path.is_file():
                yield path


def sha256(path):
    digest = hashlib.sha256()
    with path.open("rb") as source:
        for block in iter(lambda: source.read(1024 * 1024), b""):
            digest.update(block)
    return digest.hexdigest()


def capture(pg_config):
    directories = {
        name: command([str(pg_config), "--" + name])
        for name in ("bindir", "sharedir", "pkglibdir")
    }
    for directory in directories.values():
        if not Path(directory).is_absolute() or not Path(directory).is_dir():
            raise RuntimeError(f"pg_config names no absolute installation directory: {directory!r}")
    bindir = Path(directories["bindir"])
    for name in ("initdb", "postgres"):
        if not os.access(bindir / name, os.X_OK):
            raise RuntimeError(f"pg_config --bindir has no executable {name}: {bindir}")

    selection_roots = []
    support = {pg_config}
    with pg_config.open("rb") as source:
        launcher = source.read()
    if launcher.startswith(b"#!"):
        interpreter = Path(launcher.splitlines()[0][2:].decode().split()[0])
        if not interpreter.is_absolute():
            raise RuntimeError(f"pg_config has no absolute script interpreter: {pg_config}")
        support.add(interpreter)
        # These selector programs are outside the server's declared installation trees.
        if b"LATEST_SERVER_DEV" in launcher and b"pg_config.libpq-dev" in launcher:
            root = next(
                (line[len("PGBINROOT="):].strip("\"'") for line in launcher.decode().splitlines() if line.startswith("PGBINROOT=")),
                "",
            )
            if not Path(root).is_absolute():
                raise RuntimeError(f"the native pg_config selector has no absolute PGBINROOT: {pg_config}")
            selection_roots.append(root)
            for name in ("ls", "sort", "tail"):
                program = shutil.which(name)
                if program is None:
                    raise RuntimeError(f"the native pg_config selector requires {name}")
                support.add(Path(program))
            fallback = Path("/usr/bin/pg_config.libpq-dev")
            if fallback.is_file():
                support.add(fallback)
        else:
            raise RuntimeError(f"cannot capture the dependencies of this pg_config script: {pg_config}")

    programs = set(support)
    for name in ("bindir", "pkglibdir"):
        programs.update(files_under(directories[name]))
    libraries = set()
    for program in sorted(programs):
        with program.open("rb") as source:
            header = source.read(18)
        if header[:4] != b"\x7fELF" or int.from_bytes(header[16:18], "little" if header[5] == 1 else "big") not in (2, 3):
            continue
        for line in command(["ldd", str(program)]).splitlines():
            if "=> not found" in line:
                raise RuntimeError(f"{program}: {line.strip()}")
            fields = line.split()
            if "=>" in fields:
                library = fields[fields.index("=>") + 1]
            elif fields and fields[0].startswith("/"):
                library = fields[0]
            else:
                continue
            libraries.add(Path(library))
    if not libraries:
        raise RuntimeError("the native PostgreSQL server resolved no system libraries")
    return {
        "schema": 1,
        "pg_config": {
            "path": str(pg_config),
            "realpath": str(pg_config.resolve()),
            "version": command([str(pg_config), "--version"]),
        },
        "directories": directories,
        "selection_roots": selection_roots,
        "support_files": {str(path): sha256(path) for path in sorted(support)},
        "libraries": {str(path): sha256(path) for path in sorted(libraries)},
    }


if __name__ == "__main__":
    try:
        print(json.dumps(capture(Path(sys.argv[1])), sort_keys=True))
    except (OSError, RuntimeError) as error:
        sys.exit(f"postgresql-server.py: {error}")
