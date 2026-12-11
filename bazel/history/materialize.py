#!/usr/bin/env python3
"""Materialize declared history facts in a writable scratch Git repository."""

import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys


def materialize(facts_path, destination):
    facts_path = Path(facts_path).absolute()
    facts = json.loads(facts_path.read_text())
    if facts.get("schema") != 1:
        raise ValueError("unsupported history facts schema")
    if facts.get("absent") or not facts.get("head"):
        raise ValueError("history facts are absent; export bazel/history/names.sh output before running Bazel")
    oid = re.compile(r"[0-9a-f]{40}")
    for commit in [facts["head"]] + ([facts["base"]] if facts["base"] else []) + (facts["shallow"] or []):
        if not oid.fullmatch(commit):
            raise ValueError("history facts hold an invalid commit id")
    pack = facts["pack"]
    if not re.fullmatch(r"pack-[0-9a-f]{40}\.pack", pack):
        raise ValueError("history facts hold an invalid pack name")
    destination = Path(destination).absolute()
    destination.mkdir(parents=True, exist_ok=True)
    env = {key: value for key, value in os.environ.items() if not key.startswith("GIT_")}
    env.update(
        GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL=os.devnull, GIT_ATTR_NOSYSTEM="1",
        GIT_NO_REPLACE_OBJECTS="1", GIT_NO_LAZY_FETCH="1", LC_ALL="C",
    )

    def git(*args):
        subprocess.run(
            ["git", "-c", "core.attributesFile=" + os.devnull, *args],
            cwd=destination, env=env, check=True,
        )

    git("init", "-q", "--template=", "-b", "history")
    objects = destination / ".git" / "objects" / "pack"
    objects.mkdir(parents=True, exist_ok=True)
    for name in (pack, pack[:-5] + ".idx"):
        shutil.copyfile(facts_path.parent / name, objects / name)
    if facts["shallow"] is not None:
        (destination / ".git" / "shallow").write_text("".join(commit + "\n" for commit in facts["shallow"]))
    git("update-ref", "--no-deref", "HEAD", facts["head"])
    if facts["base"]:
        git("update-ref", "refs/remotes/origin/main", facts["base"])


def main():
    if len(sys.argv) != 3:
        print("usage: materialize.py <facts.json> <empty scratch directory>", file=sys.stderr)
        return 2
    try:
        materialize(sys.argv[1], sys.argv[2])
    except (OSError, ValueError, KeyError, TypeError, subprocess.CalledProcessError) as error:
        print("history materialize: " + str(error), file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
