#!/usr/bin/env python3
"""Pack the real Git objects read by the two history checks, without reading a worktree."""

import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile


NAMES = ("HEAD", "BASE", "GIT_DIR", "SHALLOW")
REGISTRY = b"tools/moves/registry"
OID = re.compile(r"[0-9a-f]{40}")


def git_environment():
    env = {key: value for key, value in os.environ.items() if not key.startswith("GIT_")}
    env.update(
        GIT_CONFIG_NOSYSTEM="1",
        GIT_CONFIG_GLOBAL=os.devnull,
        GIT_ATTR_NOSYSTEM="1",
        GIT_NO_REPLACE_OBJECTS="1",
        GIT_NO_LAZY_FETCH="1",
        LC_ALL="C",
    )
    return env


class Store:
    def __init__(self, directory, cwd, env):
        self.command = ["git", "--git-dir=" + directory, "-c", "core.attributesFile=" + os.devnull]
        self.cwd = cwd
        self.env = env
        self.batch = None
        self.trees = {}
        self.roots = {}
        self.objects = set()
        self.expanded = set()

    def run(self, *args, input=None, allowed=(0,)):
        result = subprocess.run(
            self.command + list(args), cwd=self.cwd, env=self.env,
            input=input, stdout=subprocess.PIPE, stderr=subprocess.PIPE, check=False,
        )
        if result.returncode not in allowed:
            raise RuntimeError("git " + " ".join(args) + ": " + result.stderr.decode(errors="replace").strip())
        return result

    def object(self, oid, kind):
        if self.batch is None:
            self.batch = subprocess.Popen(
                self.command + ["cat-file", "--batch"], cwd=self.cwd, env=self.env,
                stdin=subprocess.PIPE, stdout=subprocess.PIPE,
            )
        self.batch.stdin.write(oid.encode("ascii") + b"\n")
        self.batch.stdin.flush()
        header = self.batch.stdout.readline().split()
        if len(header) != 3 or header[1] != kind:
            raise RuntimeError("cannot read " + kind.decode() + " object " + oid)
        size = int(header[2])
        content = self.batch.stdout.read(size)
        if len(content) != size or self.batch.stdout.read(1) != b"\n":
            raise RuntimeError("incomplete Git object " + oid)
        return content

    def close(self):
        if self.batch is not None:
            self.batch.stdin.close()
            self.batch.stdout.close()
            if self.batch.wait() != 0:
                raise RuntimeError("git cat-file failed")

    def tree(self, oid):
        if oid not in self.trees:
            content = self.object(oid, b"tree")
            entries = {}
            offset = 0
            while offset < len(content):
                space = content.index(b" ", offset)
                end = content.index(b"\0", space)
                mode = content[offset:space]
                name = content[space + 1:end]
                child = content[end + 1:end + 21]
                if len(child) != 20:
                    raise RuntimeError("incomplete tree object " + oid)
                entries[name] = (mode, child.hex())
                offset = end + 21
            self.trees[oid] = entries
        return self.trees[oid]

    def root(self, commit):
        if commit not in self.roots:
            header = self.object(commit, b"commit").split(b"\n", 1)[0]
            if not header.startswith(b"tree ") or not OID.fullmatch(header[5:].decode("ascii")):
                raise RuntimeError("commit has no tree: " + commit)
            self.roots[commit] = header[5:].decode("ascii")
        return self.roots[commit]

    def subtree(self, oid):
        self.objects.add(oid)
        if oid in self.expanded:
            return
        self.expanded.add(oid)
        for mode, child in self.tree(oid).values():
            if mode == b"40000":
                self.subtree(child)
            elif mode != b"160000":  # A gitlink names another repository, not one of this store's objects.
                self.objects.add(child)

    def diff_trees(self, before, after):
        """Keep only the changed trees read by recursive diff-tree --name-only, not their blobs."""
        for oid in (before, after):
            if oid is not None:
                self.objects.add(oid)
        if before == after:
            return
        old = self.tree(before) if before is not None else {}
        new = self.tree(after) if after is not None else {}
        for name in old.keys() | new.keys():
            left, right = old.get(name), new.get(name)
            if left == right:
                continue
            left_tree = left[1] if left is not None and left[0] == b"40000" else None
            right_tree = right[1] if right is not None and right[0] == b"40000" else None
            if left_tree is not None or right_tree is not None:
                self.diff_trees(left_tree, right_tree)

    def path(self, commit, path):
        """Keep ancestor trees even when path is absent, so absence is a real tree read."""
        oid = self.root(commit)
        self.objects.add(oid)
        parts = path.split(b"/")
        for index, part in enumerate(parts):
            entry = self.tree(oid).get(part)
            if entry is None:
                return None
            mode, oid = entry
            if mode == b"160000":
                return (mode, oid)
            self.objects.add(oid)
            if index + 1 == len(parts):
                if mode == b"40000":
                    self.subtree(oid)
                return (mode, oid)
            if mode != b"40000":
                return None
        raise AssertionError("an object path must not be empty")


def shallow_bytes(store):
    name = store.run("rev-parse", "--path-format=absolute", "--git-path", "shallow").stdout.decode().strip()
    path = Path(name)
    return path.read_bytes() if path.exists() else None


def shallow_key(content):
    return "none" if content is None else hashlib.sha256(content).hexdigest()


def moves(store, head, base):
    tips = [head] + ([base] if base else [])
    # Keep the entire reachable commit graph, not a graph cut at a merge base.
    # A side branch can join below that base. Cutting it changes merge-base's answer.
    lines = store.run("rev-list", "--parents", *tips).stdout.decode().splitlines()
    parents = {}
    for line in lines:
        commit, *ancestors = line.split()
        parents[commit] = ancestors
    store.objects.update(parents)
    bases = []
    if base:
        result = store.run("merge-base", "--all", head, base, allowed=(0, 1))
        if result.returncode == 1 and result.stdout.strip():
            raise RuntimeError("git merge-base failed with output")
        bases = result.stdout.decode().split()
    if not bases:
        # No artificial boundary or empty registry can replace the checker's real refusal.
        for tip in tips:
            store.objects.add(store.root(tip))
        return

    # Every merge base is an ancestor of base, so base..head is a subset of this range.
    ranges = set(store.run("rev-list", head, "--not", *bases).stdout.decode().split())
    selected = ranges | set(bases) | set(tips)
    # Path-limited log compares each range commit with its parents, including a parent below
    # a merge base on a side branch. Those parents need their registry trees too.
    selected.update(parent for commit in ranges for parent in parents[commit])
    registry = {commit: store.path(commit, REGISTRY) for commit in sorted(selected)}

    def maps(commit):
        """The registry directory names, as manifest.RegistryIDs lists them with ls-tree -d."""
        entry = registry[commit] if commit else None
        if entry is None or entry[0] != b"40000":
            return set()
        return {name for name, (mode, _) in store.tree(entry[1]).items() if mode == b"40000"}

    # check.holdTo diffs each pair it checks (CheckUnedited, always) and reads both full trees only
    # for a pair whose later side adds a map (CheckRegenerates). Head mode checks each merge base
    # with head; committed-range mode checks each registry-changing commit with its first parent.
    pairs = [(merge_base, head) for merge_base in bases]
    for commit in sorted(ranges):
        first = parents[commit][0] if parents[commit] else None
        if registry[commit] != (registry[first] if first else None):
            pairs.append((first, commit))
    snapshots = set()
    for before, after in pairs:
        store.diff_trees(store.root(before) if before else None, store.root(after))
        if maps(after) - maps(before):
            snapshots.update(commit for commit in (before, after) if commit)
    for commit in sorted(snapshots):
        store.subtree(store.root(commit))


def generate(args):
    output = Path(args.output).absolute()
    output.mkdir(parents=True, exist_ok=True)
    values = {name: os.environ.get("LEGION_HISTORY_" + name, "") for name in NAMES}
    # The fold check reads HEAD's tree alone, never origin/main, so its facts name no base.
    head, base = values["HEAD"], values["BASE"] if args.mode == "moves" else ""
    facts = {"schema": 1, "git_version": "", "head": head, "base": base, "shallow": None, "pack": ""}
    if not all(values[name] for name in ("HEAD", "GIT_DIR", "SHALLOW")):
        facts.update(absent=True, head="", base="")
    else:
        if not OID.fullmatch(head) or (base and not OID.fullmatch(base)):
            raise RuntimeError("history names must be 40-hex commit ids from bazel/history/names.sh")
        env = git_environment()
        store = Store(values["GIT_DIR"], output, env)
        original = shallow_bytes(store)
        if shallow_key(original) != values["SHALLOW"]:
            raise RuntimeError("the shallow file changed; export bazel/history/names.sh output again")
        shallow = [] if original is None else original.decode("ascii").splitlines()
        if any(not OID.fullmatch(commit) for commit in shallow):
            raise RuntimeError("the store's shallow file holds an invalid commit id")
        facts["git_version"] = store.run("--version").stdout.decode().strip()
        facts["shallow"] = None if original is None else sorted(shallow)
        # Freeze precisely the named shallow bytes while walking. Never deepen or cut history.
        with tempfile.TemporaryDirectory(prefix=".history-", dir=output) as temporary:
            frozen = Path(temporary) / "shallow"
            frozen.write_bytes(original or b"")
            env["GIT_SHALLOW_FILE"] = str(frozen)
            try:
                if args.mode == "moves":
                    moves(store, head, base)
                else:
                    store.objects.add(head)
                    packages = Path(args.packages).read_text().split()
                    if not packages:
                        raise RuntimeError("the changelog package list is empty")
                    pattern = re.compile(r"[A-Za-z0-9_-][A-Za-z0-9._-]*(/[A-Za-z0-9_-][A-Za-z0-9._-]*)*")
                    for package in packages:
                        if not pattern.fullmatch(package):
                            raise RuntimeError("invalid changelog package directory: " + package)
                        for suffix in ("/.changie.yaml", "/.changes/unreleased"):
                            store.path(head, (package + suffix).encode("ascii"))
                objects = "".join(oid + "\n" for oid in sorted(store.objects)).encode("ascii")
                packed = store.run(
                    "-c", "pack.writeReverseIndex=false", "pack-objects",
                    "--no-reuse-object", "--no-reuse-delta", "--window=0", "--threads=1",
                    "--compression=9", "--index-version=2", "--max-pack-size=0", str(output / "pack"), input=objects,
                ).stdout.decode().strip()
                if not OID.fullmatch(packed):
                    raise RuntimeError("git pack-objects did not name exactly one pack")
                facts["pack"] = "pack-" + packed + ".pack"
            finally:
                store.close()
        del env["GIT_SHALLOW_FILE"]
        if shallow_bytes(store) != original:
            raise RuntimeError("the shallow file changed during packing; export bazel/history/names.sh output again")
    (output / "facts.json").write_text(json.dumps(facts, sort_keys=True, separators=(",", ":")) + "\n")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--mode", required=True, choices=("changelog", "moves"))
    parser.add_argument("--packages", default="")
    parser.add_argument("--output", required=True)
    args = parser.parse_args()
    try:
        generate(args)
    except (OSError, ValueError, RuntimeError) as error:
        print("history pack: " + str(error), file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
