"""Fixture Git commits and indexes written as Git stores them, with no git process.

A commit made with `git add` and `git commit` takes three or four processes (the two commands, the automatic
maintenance that `git commit` starts, and `git rev-parse` for its id), and each can take a second to start on a
loaded machine. These functions write loose objects instead: the zlib-compressed header and body, named by
their SHA-1. bun_action_routing_test's test_the_fixture_history_is_what_git_writes compares what they write with
`git fast-import` and `git fsck --strict`, and capture_bun_registrations_test's
test_the_fixture_commit_is_what_git_writes compares a commit and an index with what `git add` writes.
"""

import hashlib
import os
import stat
import struct
import zlib
from pathlib import Path

SIGNATURE = b"Fixture <fixture@example.invalid> 0 +0000"
REGULAR, EXECUTABLE, LINK = b"100644", b"100755", b"120000"


class Repository:
    """The object store, refs and HEAD of the repository at `root`, created where they are missing. A repository
    with these three and no config is one that git reads (gitrepository-layout)."""

    def __init__(self, root):
        self.git = Path(root) / ".git"
        for name in ("objects", "refs"):
            (self.git / name).mkdir(parents=True, exist_ok=True)
        self.trees = {}

    def store(self, kind, body):
        data = b"%s %d\0%s" % (kind, len(body), body)
        oid = hashlib.sha1(data).hexdigest()
        path = self.git / "objects" / oid[:2] / oid[2:]
        if not path.exists():
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_bytes(zlib.compress(data))
        return oid

    def tree(self, directory):
        # Git sorts the entries by name, and a directory's name as if it ended with "/".
        entries = sorted((name + b"/" * isinstance(value, dict), name, value) for name, value in directory.items())
        return self.store(b"tree", b"".join(
            b"%s %s\0" % (b"40000", name) + bytes.fromhex(self.tree(value)) if isinstance(value, dict)
            else b"%s %s\0" % (value[0], name) + bytes.fromhex(self.store(b"blob", value[1]))
            for _, name, value in entries))

    def commit(self, files, parent=None, message=b"fixture"):
        """Write a commit of `files`, which maps each path to its bytes or to a (mode, bytes) pair, and return
        its id. self.trees maps the id to the commit's tree."""
        root = {}
        for path, value in files.items():
            *directories, name = os.fsencode(path).split(b"/")
            node = root
            for directory in directories:
                node = node.setdefault(directory, {})
            node[name] = value if isinstance(value, tuple) else (REGULAR, value)
        tree = self.tree(root)
        parents = b"parent %s\n" % parent.encode() if parent else b""
        commit = self.store(b"commit", b"tree %s\n%sauthor %s\ncommitter %s\n\n%s\n"
                            % (tree.encode(), parents, SIGNATURE, SIGNATURE, message))
        self.trees[commit] = tree
        return commit

    def detach_head(self, commit):
        # A detached HEAD is the commit id in .git/HEAD (gitrepository-layout).
        (self.git / "HEAD").write_text(f"{commit}\n")

    def stage(self, root, directories):
        """Write the index that `git add --all -- <directories>` writes in a new repository, and return the
        files it holds: each file below the directories of `root` (working_files) with the stat data that git
        keeps, so that git finds the working tree clean without reading the files again (index-format)."""
        files = {path: value for path, value in working_files(root).items()
                 if any(path.startswith(f"{directory}/") for directory in directories)}
        entries = []
        for path, (mode, data) in sorted(files.items(), key=lambda item: os.fsencode(item[0])):
            name = os.fsencode(path)
            status = os.lstat(os.path.join(root, path))
            fields = (*divmod(status.st_ctime_ns, 10**9), *divmod(status.st_mtime_ns, 10**9), status.st_dev,
                      status.st_ino, int(mode, 8), status.st_uid, status.st_gid, status.st_size)
            entry = struct.pack(">10I", *(field & 0xFFFFFFFF for field in fields))
            entry += bytes.fromhex(self.store(b"blob", data)) + struct.pack(">H", min(len(name), 0xFFF)) + name
            # Each entry ends with 1 to 8 NUL bytes, so that its length is a multiple of 8.
            entries.append(entry + b"\0" * (8 - len(entry) % 8))
        index = b"DIRC" + struct.pack(">II", 2, len(entries)) + b"".join(entries)
        (self.git / "index").write_bytes(index + hashlib.sha1(index).digest())
        return files


def working_files(root):
    """The files under `root` outside .git, as `git add --all` stages them in a repository with no ignore
    file: each regular file with its executable bit, each symbolic link with its target, no directory."""
    files = {}
    for directory, names, filenames in os.walk(root):
        names[:] = sorted(name for name in names if not (directory == os.fspath(root) and name == ".git"))
        for name in filenames:
            path = os.path.join(directory, name)
            relative = os.path.relpath(path, root).replace(os.sep, "/")
            mode = os.lstat(path).st_mode
            if stat.S_ISLNK(mode):
                files[relative] = (LINK, os.fsencode(os.readlink(path)))
            elif stat.S_ISREG(mode):
                files[relative] = (EXECUTABLE if mode & stat.S_IXUSR else REGULAR, Path(path).read_bytes())
        # A symbolic link to a directory is a file to Git, not a directory to walk into.
        for name in list(names):
            path = os.path.join(directory, name)
            if os.path.islink(path):
                names.remove(name)
                files[os.path.relpath(path, root).replace(os.sep, "/")] = (LINK, os.fsencode(os.readlink(path)))
    return files
