"""Controls for GitRevisions, the reader that the Bun checks read both revisions through: it gives what git's own
commands give on the same history, or refuses by name, and it ends its git process."""

import contextlib
import fcntl
import hashlib
import json
import os
import subprocess
import sys
import threading
import zlib
from pathlib import Path
from tempfile import TemporaryDirectory
from unittest import TestCase, main, mock

from bazel_patterns import RuleGraph
from casecap.bun_timeouts import check, git_files, recorder_digest, source_candidates, tracked_files, worktree_files
from casecap.capture_bun_registrations import GitProcessError, GitRevisions
from casecap.git_fixture_test_helper import Repository


@contextlib.contextmanager
def started_readers():
    """Yield the list of the `git cat-file` processes that GitRevisions starts inside the block."""
    started, popen = [], subprocess.Popen

    def record(command, *args, **kwargs):
        process = popen(command, *args, **kwargs)
        if tuple(command) == GitRevisions.COMMAND:
            started.append(process)
        return process

    with mock.patch.object(subprocess, "Popen", record):
        yield started


def init_repository():
    """Make the working directory a repository that git reads, with an unborn branch at HEAD as `git init` leaves
    it, and no git process (git_fixture_test_helper). `git init` writes its config through a lock file and a
    rename four times, and HEAD once, and one such rename took ten seconds on a loaded disk."""
    Repository(".")
    Path(".git/HEAD").write_text("ref: refs/heads/main\n")


def store(kind, body):
    """Write a loose object in the repository in the working directory, as git stores it, and return its id."""
    data = b"%s %d\0%s" % (kind, len(body), body)
    oid = hashlib.sha1(data).hexdigest()
    path = Path(".git/objects", oid[:2], oid[2:])
    if not path.exists():
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_bytes(zlib.compress(data))
    return oid


def write_tree(entries):
    """Write a tree of (mode, name, id) entries in git's order: a directory sorts as if its name ended with "/"."""
    return store(b"tree", b"".join(b"%s %s\0%s" % (mode, name, bytes.fromhex(oid)) for mode, name, oid in sorted(
        entries, key=lambda entry: entry[1] + b"/" * (entry[0] == b"40000"))))


def write_files(files):
    """Write the tree of `files`, which maps each path to its mode and its bytes, or to the commit id of a gitlink,
    and return the tree's id."""
    root = {}
    for path, value in files.items():
        *directories, name = path.split(b"/")
        node = root
        for directory in directories:
            node = node.setdefault(directory, {})
        node[name] = value

    def write(node):
        return write_tree([(b"40000", name, write(value)) if isinstance(value, dict) else
                           (value[0], name, value[1] if value[0] == b"160000" else store(b"blob", value[1]))
                           for name, value in node.items()])

    return write(root)


def write_commit(tree, *parents):
    return store(b"commit", b"tree %s\n%sauthor A <a@example.invalid> 0 +0000\ncommitter A <a@example.invalid> 0 "
                 b"+0000\n\nfixture\n" % (tree.encode(), b"".join(b"parent %s\n" % parent.encode()
                                                                 for parent in parents)))


class GitRevisionsTest(TestCase):
    """How GitRevisions talks to its git process. A name that gives no object raises ValueError, which the checks
    report as an UNKNOWN, as they reported the git command that failed on it. When git ends, or writes an answer
    the reader cannot follow, it raises GitProcessError, a CalledProcessError, which fails the check's run as the
    failed command did. GitRevisionsParityTest, in git_revisions_parity_test.py, compares its answers with git's own
    commands."""

    def test_an_answer_with_no_object_keeps_the_reader_in_step(self):
        """A stand-in for `git cat-file --batch -z` answers from a table. From Git 2.51, git answers a path that names
        a gitlink with `<oid> submodule` and no content. That answer is a ValueError after the whole batch is read,
        so the next batch reads its own answers. When git ends, or writes an answer that the reader cannot follow,
        the reader kills the process and raises GitProcessError, which is no ValueError: the checks fail the run on
        it, as on the git command that failed before, and do not report an UNKNOWN about one target."""
        oid = "1" * 40
        # Each name maps to the answer the stand-in writes, and whether it exits after the answer. It exits with
        # status 3 at a name that is not in the table, and with status 4 at a newline: the reader ends each name with
        # a NUL byte, and no name here holds a newline, so a reader that ended names with newlines would fail here
        # instead of waiting for answers.
        table = {"r:sub": (f"{oid} submodule\n", False), "r:a.txt": (f"{oid} blob 4\none\n\n", False),
                 "r:z.txt": (f"{oid} blob 2\nz\n\n", False), "r:short": (f"{oid} blob 10\nabc", True),
                 "r:odd": ("what\n", False), "r:long": (f"{oid} blob 1\nxy\n", False)}
        stand_in = ("import json, sys\n"
                    "table = json.loads(sys.argv[1])\n"
                    "pending = b''\n"
                    "while chunk := sys.stdin.buffer.read1(65536):\n"
                    "    pending += chunk\n"
                    "    if b'\\n' in pending:\n"
                    "        sys.exit(4)\n"
                    "    while b'\\0' in pending:\n"
                    "        name, pending = pending.split(b'\\0', 1)\n"
                    "        answer, last = table.get(name.decode(), (None, True))\n"
                    "        if answer is not None:\n"
                    "            sys.stdout.buffer.write(answer.encode())\n"
                    "            sys.stdout.buffer.flush()\n"
                    "        if last:\n"
                    "            sys.exit(3)\n")
        with mock.patch.object(GitRevisions, "COMMAND", (sys.executable, "-c", stand_in, json.dumps(table))), \
                GitRevisions() as git:
            with self.assertRaisesRegex(ValueError, "^r:sub: submodule$"):
                git.objects(["r:sub", "r:a.txt"])
            process = git.process
            self.assertEqual(git.objects(["r:z.txt"]), [("blob", oid, b"z\n")])
            self.assertIs(git.process, process)
            for names, message in (
                    (["r:a.txt", "r:gone", "r:z.txt"], "git cat-file ended before it read r:gone"),
                    (["r:short", "r:z.txt"], "git cat-file ended inside r:short"),
                    (["r:odd", "r:a.txt"], "git cat-file answered r:odd with b'what\\n', which this reader "
                                           "cannot follow"),
                    (["r:long", "r:a.txt"], "git cat-file wrote more than the 1 bytes it gave for r:long")):
                with self.subTest(names=names):
                    self.assertEqual(git.objects(["r:a.txt"]), [("blob", oid, b"one\n")])
                    process = git.process
                    with self.assertRaises(GitProcessError) as raised:
                        git.objects(names)
                    self.assertNotIsInstance(raised.exception, ValueError)
                    self.assertIsInstance(raised.exception, subprocess.CalledProcessError)
                    self.assertEqual(str(raised.exception), message)
                    # The process ended by itself, or was killed because its answers could not be matched to names.
                    self.assertIn(raised.exception.returncode, (3, -9))
                    self.assertIsNotNone(process.returncode)
                    self.assertTrue(process.stdin.closed)
                    self.assertTrue(process.stdout.closed)
                    self.assertIsNone(git.process)

    def test_a_batch_larger_than_both_pipes_is_read(self):
        """git answers each name before it reads the next one, and stops while its output pipe is full. So a batch
        whose names and whose answers each fill more than a pipe can be read only while its names are still being
        sent. The names and the answers here are each more than four times the size of the larger pipe."""
        with TemporaryDirectory(dir=os.environ.get("TEST_TMPDIR")) as directory, contextlib.chdir(directory):
            init_repository()
            body = b"x" * 100
            data = b"blob %d\0%s" % (len(body), body)
            oid = hashlib.sha1(data).hexdigest()
            path = Path(".git/objects", oid[:2], oid[2:])
            path.parent.mkdir(parents=True)
            path.write_bytes(zlib.compress(data))
            git, results = GitRevisions(), []
            self.assertEqual(git.objects([oid]), [("blob", oid, body)])
            process = git.process
            # Linux tells a pipe's size. Elsewhere a pipe holds at most 64 KiB unless a program asks for more.
            pipe = max(fcntl.fcntl(stream.fileno(), fcntl.F_GETPIPE_SZ) if hasattr(fcntl, "F_GETPIPE_SZ") else 1 << 16
                       for stream in (process.stdin, process.stdout))
            names = [oid] * (4 * pipe // len(oid) + 1)
            reader = threading.Thread(target=lambda: results.append(git.objects(names)), daemon=True)
            reader.start()
            reader.join(60)
            try:
                self.assertFalse(reader.is_alive(), f"{len(names)} names were not read in 60 s")
            finally:
                if reader.is_alive():
                    process.kill()
                    reader.join(10)
                git.close()
            self.assertEqual(results, [[("blob", oid, body)] * len(names)])

    def test_names_read_as_themselves(self):
        """The names go to git ended by NUL bytes. So a name that holds a newline, a name that ends in a carriage
        return and the same name without it each read their own blob, and a name with a newline that gives no
        object is refused by name while the reader stays in step. A name that holds a NUL byte cannot be sent: it
        is refused before the batch is sent. blobs() refuses a path that names a directory."""
        with TemporaryDirectory(dir=os.environ.get("TEST_TMPDIR")) as directory, contextlib.chdir(directory):
            init_repository()
            commit = write_commit(write_files({
                b"new\nline.txt": (b"100644", b"newline\n"), b"cr\r": (b"100644", b"with cr\n"),
                b"cr": (b"100644", b"without cr\n"), b"dir/x.ts": (b"100644", b"x\n")}))
            with GitRevisions() as git:
                self.assertEqual(git.files(commit, {"new\nline.txt", "cr\r", "cr"}),
                                 {"new\nline.txt": "newline\n", "cr\r": "with cr\n", "cr": "without cr\n"})
                with self.assertRaises(ValueError) as missing:
                    git.files(commit, {"absent\nname", "cr"})
                self.assertEqual(str(missing.exception), f"{commit}:absent\nname: missing")
                with self.assertRaisesRegex(ValueError, "^git cannot read a name that holds a NUL byte$"):
                    git.files(commit, {"cr\0new"})
                self.assertEqual(git.files(commit, {"cr"}), {"cr": "without cr\n"})
                with self.assertRaises(ValueError) as directory_path:
                    git.blobs(commit, ["dir"])
                self.assertEqual(str(directory_path.exception), f"{commit}:dir: expected a blob")
                self.assertEqual(git.blobs(commit, ["dir/x.ts"]), [b"x\n"])

    def test_the_reader_ends_its_process_and_closes_its_pipes(self):
        """Each way of reading waits for the git process it starts and closes both of its pipes: the context
        manager, and git_files, recorder_digest and the Bun check without a reader of their own."""
        with TemporaryDirectory(dir=os.environ.get("TEST_TMPDIR")) as directory, contextlib.chdir(directory):
            init_repository()
            commit = write_commit(write_files({
                b"a.txt": (b"100644", b"one\n"), b"bazel/bun/registration-mode.sh": (b"100644", b"#!/bin/sh\n"),
                b"bazel/bun/registrations.ts": (b"100644", b"export {};\n")}))
            with started_readers() as started:
                with GitRevisions() as git:
                    self.assertEqual(git.files(commit, {"a.txt"}), {"a.txt": "one\n"})
                self.assertEqual(git_files(commit, {"a.txt"}), {"a.txt": "one\n"})
                recorder_digest(commit)
                problems = []
                check(RuleGraph([]), commit, None, problems)
                self.assertEqual(problems, [])
            self.assertEqual(len(started), 4)
            for process in started:
                self.assertEqual(process.returncode, 0)
                self.assertTrue(process.stdin.closed)
                self.assertTrue(process.stdout.closed)


class WorkingTreeParityTest(TestCase):
    """The source check's reads of the working tree against git's own commands, on one working tree that holds
    each kind of change: worktree_files against `git diff --name-only --no-renames <base> --` and against `git
    ls-files` less `git ls-files --deleted`, tracked_files against `git ls-files`, and source_candidates against
    `git grep -l -F -e bun:test` over the source suffixes."""

    SUFFIXES = ("*.ts", "*.tsx", "*.mts", "*.cts", "*.js", "*.jsx", "*.mjs", "*.cjs")

    def test_the_working_tree_reads_answer_as_git_does(self):
        test, plain = b'import { test } from "bun:test";\n', b"export const value = 1;\n"
        with TemporaryDirectory(dir=os.environ.get("TEST_TMPDIR")) as directory, contextlib.chdir(directory):
            base_files = {f"src/{name}": data for name, data in {
                "a.test.ts": test, "plain.ts": plain, "notes.md": test, "moved.ts": test, "gone.ts": test,
                "unstaged-gone.ts": test, "typed.ts": test, "dir.ts/inner.ts": test, "binary.ts": b"\0" + test,
                "w\u00fcrde.mjs": test, "new\nline.cts": test, "plain.jsx": plain,
            }.items()}
            for name, data in base_files.items():
                Path(name).parent.mkdir(parents=True, exist_ok=True)
                Path(name).write_bytes(data)
            Path("src/link.ts").symlink_to("a.test.ts")
            repository = Repository(".")
            base = repository.commit({**base_files, "src/link.ts": (b"120000", b"a.test.ts")})
            repository.detach_head(base)
            # The change: an edit, a new file, a rename, a file deleted from the index and the working tree, one
            # deleted from the working tree only, a file that became a link, and a new file git does not track.
            Path("src/plain.ts").write_bytes(plain + test)
            Path("src/added.tsx").write_bytes(test)
            Path("src/moved.ts").rename("src/renamed.ts")
            Path("src/gone.ts").unlink()
            Path("src/typed.ts").unlink()
            Path("src/typed.ts").symlink_to("plain.jsx")
            repository.stage(".", ("src",))
            Path("src/unstaged-gone.ts").unlink()
            Path("src/untracked.ts").write_bytes(test)

            def names(*args):
                return {os.fsdecode(path) for path in subprocess.check_output(["git", *args]).split(b"\0") if path}

            with GitRevisions() as git:
                changed, head_files = worktree_files(base, git.tracked(base))
            self.assertEqual(changed, names("diff", "--name-only", "--no-renames", "-z", base, "--"))
            indexed = names("ls-files", "-z")
            self.assertEqual(head_files, indexed - names("ls-files", "-z", "--deleted"))
            # tools/inventory/cli.py lists a tree's files with tracked_files, which keeps a file that the working
            # tree deleted and the index holds.
            listed = tracked_files()
            self.assertEqual(listed, indexed)
            self.assertIn("src/unstaged-gone.ts", listed - head_files)
            grep = subprocess.run(["git", "grep", "-l", "-z", "-F", "-e", "bun:test", "--", *self.SUFFIXES],
                                  capture_output=True, check=True)
            self.assertEqual(source_candidates(head_files),
                             {os.fsdecode(path) for path in grep.stdout.split(b"\0") if path})
            # Each kind of change is one that the two sides agree on.
            self.assertLessEqual({f"src/{name}" for name in ("plain.ts", "added.tsx", "moved.ts", "renamed.ts",
                                                            "gone.ts", "unstaged-gone.ts", "typed.ts")}, changed)
            self.assertEqual(source_candidates(head_files), {f"src/{name}" for name in (
                "a.test.ts", "plain.ts", "added.tsx", "renamed.ts", "dir.ts/inner.ts", "binary.ts", "w\u00fcrde.mjs",
                "new\nline.cts")})

if __name__ == "__main__":
    main()
