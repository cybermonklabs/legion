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
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path
from tempfile import TemporaryDirectory
from unittest import TestCase, main, mock

from bazel_patterns import RuleGraph
from casecap import capture_bun_registrations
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


def write_tag(name, target, kind):
    oid = store(b"tag", b"object %s\ntype %s\ntag %s\ntagger A <a@example.invalid> 0 +0000\n\nfixture\n"
                % (target.encode(), kind, name.encode()))
    Path(".git/refs/tags").mkdir(parents=True, exist_ok=True)
    Path(".git/refs/tags", name).write_text(f"{oid}\n")
    return oid


def outcome(read):
    """What `read` returns, or the exception it raises."""
    try:
        return read()
    except Exception as error:  # noqa: BLE001 - each refusal is one answer to compare
        return error


def git_run(*args):
    return subprocess.run(["git", *args], capture_output=True)


def git_answer(result, read):
    if result.returncode:
        return subprocess.CalledProcessError(result.returncode, result.args, result.stdout, result.stderr)
    return outcome(lambda: read(result.stdout))


def ls_tree(revision):
    def listing(output):
        result = {}
        for record in filter(None, output.split(b"\0")):
            meta, path = record.split(b"\t", 1)
            mode, _, oid = meta.split(b" ")
            result[path.decode()] = mode, oid.decode()
        return result

    return git_answer(git_run("ls-tree", "-r", "-z", "--full-tree", revision), listing)


def rev_parse_tree(revision):
    return git_answer(git_run("rev-parse", "--verify", "--quiet", f"{revision}^{{tree}}"),
                      lambda output: output.decode().strip())


def diff_names(base, head):
    return git_answer(git_run("diff", "--name-only", "--no-renames", "-z", base, head, "--"),
                      lambda output: {os.fsdecode(path) for path in output.split(b"\0") if path})


def show(revision, path):
    return git_answer(git_run("show", f"{revision}:{path}"), lambda output: output)


def blob_id(data):
    return hashlib.sha1(b"blob %d\0%s" % (len(data), data)).hexdigest()


class GitRevisionsTest(TestCase):
    """How GitRevisions talks to its git process. A name that gives no object raises ValueError, which the checks
    report as an UNKNOWN, as they reported the git command that failed on it. When git ends, or writes an answer
    the reader cannot follow, it raises GitProcessError, a CalledProcessError, which fails the check's run as the
    failed command did. GitRevisionsParityTest compares its answers with git's own commands."""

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


class GitRevisionsParityTest(TestCase):
    """GitRevisions against git's own commands on one history: `git ls-tree -r`, `git rev-parse --verify`, `git diff
    --name-only --no-renames` and `git show`, and the ids that `git ls-tree` gives for the blobs it reads. The history
    has names with a newline, a carriage return, a tab, quotes and a colon, tags of a commit, a tag, a tree and a
    blob, a tree 150 levels deep, a blob larger than a pipe, an ambiguous short id, and trees that git's reader
    refuses or reads with modes it makes canonical.

    Each comparison is SAME (equal answers), ERRSAME (both refuse) or a difference, and only the differences in
    ALLOWED may remain. The planted fault, a tree reader that keeps the raw modes and checks nothing, must give
    differences in the trees that git refuses or makes canonical, so these comparisons can fail."""

    ALLOWED = {
        # git show prints a directory's listing. The checks read only blobs, so the reader refuses it by name.
        "files(A, 'dir')", "blobs(A, 'dir')",
    }

    def test_the_reader_answers_as_git_does(self):
        with TemporaryDirectory(dir=os.environ.get("TEST_TMPDIR")) as directory, contextlib.chdir(directory):
            init_repository()
            deep = b"/".join(b"d%d" % level for level in range(150)) + b"/leaf.txt"
            # Larger than four pipes of 64 KiB.
            big = hashlib.shake_256(b"big").digest(1 << 18)
            first = {
                b"a.txt": (b"100644", b"one\n"), b"-dash.txt": (b"100644", b"dash\n"),
                b"tab\there.txt": (b"100644", b"tab\n"), b"new\nline.txt": (b"100644", b"newline\n"),
                b'quote"d.txt': (b"100644", b"q\n"), b"back\\slash.txt": (b"100644", b"bs\n"),
                b" lead space.txt": (b"100644", b"ls\n"), b"trail space.txt ": (b"100644", b"ts\n"),
                b"cr\r": (b"100644", b"with cr\n"), b"cr": (b"100644", b"without cr\n"),
                b"only-cr\r": (b"100644", b"oc\n"), "\u00fcn\u00ef.txt".encode(): (b"100644", b"utf8\n"),
                b"bytes.bin": (b"100644", b"\xff\xfe\n"), b"run.sh": (b"100755", b"#!/bin/sh\n"),
                b"link": (b"120000", b"a.txt"), b"sub": (b"160000", "1" * 40), deep: (b"100644", b"deep\n"),
                b"big.bin": (b"100644", big), b"nl-dir\nx/package.json": (b"100644", b"{}\n"),
                b"dir/x.ts": (b"100644", b"x\n"), b"dir-x": (b"100644", b"dx\n"), b"dir.txt": (b"100644", b""),
                b"colon:name.txt": (b"100644", b"colon\n"), b"HEAD": (b"100644", b"head file\n"),
                b"x missing": (b"100644", b"looks missing\n"), b"y ambiguous": (b"100644", b"looks ambiguous\n"),
                b"bazel/bun/registration-mode.sh": (b"100644", b"#!/usr/bin/env bash\n"),
                b"bazel/bun/registrations.ts": (b"100644", b"export {};\n"),
            }
            second = {**first, b"a.txt": (b"100644", b"two\n"), b"run.sh": (b"100644", b"#!/bin/sh\n"),
                      b"link": (b"100644", b"a.txt"), deep: (b"100644", b"deeper\n"), b"sub": (b"160000", "2" * 40),
                      b"big.bin": (b"100644", big[:-1] + b"!"), b"dir-x/z.ts": (b"100644", b"z\n"),
                      b"new2\nline": (b"100644", b"n2\n"), b"dir.txt/inner": (b"100644", b"now a dir\n")}
            for gone in (b"-dash.txt", b"dir-x", b"cr\r", b"dir.txt"):
                del second[gone]
            tree_a, tree_b, empty_tree = write_files(first), write_files(second), store(b"tree", b"")
            a = write_commit(tree_a)
            b = write_commit(tree_b, a)
            e = write_commit(empty_tree, b)
            Path(".git/refs/heads").mkdir(parents=True, exist_ok=True)
            Path(".git/refs/heads/main").write_text(f"{b}\n")
            Path(".git/HEAD").write_text("ref: refs/heads/main\n")
            tag_a = write_tag("tA", a, b"commit")
            write_tag("tAA", tag_a, b"tag")
            write_tag("tT", tree_a, b"tree")
            blob_a = store(b"blob", b"one\n")
            write_tag("tBlob", blob_a, b"blob")
            # Two trees whose ids share their first four hex digits give an ambiguous short id.
            prefixes, ambiguous = {}, None
            while ambiguous is None:
                tree = store(b"tree", b"100644 f\0" + bytes.fromhex(store(b"blob", b"%d\n" % len(prefixes))))
                ambiguous = tree[:4] if tree[:4] in prefixes else None
                prefixes[tree[:4]] = tree
            # git checks the history before this test writes the trees that git refuses.
            fsck = git_run("fsck", "--strict", "--no-dangling", "--no-progress")
            self.assertEqual(fsck.returncode, 0, fsck.stderr)
            sub_tree = write_tree([(b"100644", b"f", blob_a)])
            entry = bytes.fromhex(blob_a)
            broken = {
                "cut inside the id": b"100644 a.txt\0" + entry[:5],
                "cut inside a name": b"100644 a.txt\0" + entry + b"100644 b.t",
                "a mode that is not octal": b"10064x a.txt\0" + entry,
                "the mode 9": b"9 a.txt\0" + entry,
                # Python's int(mode, 8) reads these three, and git refuses each one.
                "a mode with an underscore": b"100_644 a.txt\0" + entry,
                "a mode with a sign": b"+100644 a.txt\0" + entry,
                "a mode with a 0o prefix": b"0o100644 a.txt\0" + entry,
                "an empty mode": b" a.txt\0" + entry,
                "a mode with no space": b"100644a.txt\0" + entry,
                "an empty name": b"100644 \0" + entry,
                "the directory mode 040000": b"040000 d\0" + bytes.fromhex(sub_tree),
                "the file mode 100664": b"100664 a.txt\0" + entry,
                "the mode 644": b"644 a.txt\0" + entry,
                "unsorted entries": b"100644 b\0" + entry + b"100644 a\0" + entry,
                "a name with a slash": b"100644 x/y\0" + entry,
                "a directory that names a blob": b"40000 d\0" + entry,
                "a directory that names no object": b"40000 d\0" + b"\x01" * 20,
                "a directory that names a commit": b"40000 d\0" + bytes.fromhex(a),
                "a file mode that names a tree": b"100644 t\0" + bytes.fromhex(sub_tree),
                "a name that is no UTF-8 text": b"100644 caf\xe9\0" + entry,
            }
            broken = {label: store(b"tree", body) for label, body in broken.items()}
            broken["a broken tree one level down"] = write_tree([(b"40000", b"bad", broken["cut inside the id"]),
                                                                 (b"100644", b"ok", blob_a)])
            canonical_pairs = {
                "100644 and 100664": (write_tree([(b"100644", b"a.txt", blob_a)]), broken["the file mode 100664"]),
                "40000 and 040000": (write_tree([(b"40000", b"d", sub_tree)]), broken["the directory mode 040000"]),
            }

            named = {"HEAD": "HEAD", "A": a, "B": b, "E, an empty tree": e, "tA": "tA", "refs/tags/tA": "refs/tags/tA",
                     "the tag id of tA": tag_a, "tAA, a tag of a tag": "tAA", "tT, a tag of a tree": "tT",
                     "the tree id of A": tree_a, "the empty tree id": empty_tree, "a blob id": blob_a,
                     "tBlob, a tag of a blob": "tBlob", "A, abbreviated": a[:9], "an ambiguous short id": ambiguous,
                     "HEAD~1": "HEAD~1", "a missing name": "no-such-revision", "the zero id": "0" * 40,
                     "HEAD with a newline": "HEAD\nHEAD", "HEAD with a carriage return": "HEAD\r"}
            revisions = {**named, **{f"a tree with {label}": oid for label, oid in broken.items()}}
            pairs = {"A, B": (a, b), "A, E": (a, e), "A, A": (a, a), "tA, HEAD": ("tA", "HEAD"),
                     "trees of A and B": (tree_a, tree_b), "the empty tree, B": (empty_tree, b),
                     "a missing name, B": ("no-such-revision", b), **canonical_pairs}
            shown = {"files(A, 'sub')": (a, "sub"), "files(A, 'absent')": (a, "absent"),
                     "files(a missing name, 'a.txt')": ("no-such-revision", "a.txt"),
                     "files(tT, 'a.txt')": ("tT", "a.txt"), "files(an ambiguous short id, 'f')": (ambiguous, "f"),
                     "files(A, 'dir')": (a, "dir"), "blobs(A, 'dir')": (a, "dir")}
            # git's answers, read in parallel: each git process can take a second to start on a loaded machine. A
            # named revision's listing is `git ls-tree -r` of the tree that `git rev-parse` resolves it to, or the
            # refusal of `git rev-parse`.
            with ThreadPoolExecutor(16) as pool:
                trees = dict(zip(named, pool.map(rev_parse_tree, named.values())))
                listed = {tree for tree in trees.values() if not isinstance(tree, Exception)} | set(broken.values())
                listings = dict(zip(listed, pool.map(ls_tree, listed)))
                diffs = dict(zip(pairs, pool.map(lambda pair: diff_names(*pair), pairs.values())))
                shows = dict(zip(shown, pool.map(lambda read: show(*read), shown.values())))
                recorder = list(pool.map(lambda path: show(a, path), ("bazel/bun/registration-mode.sh",
                                                                       "bazel/bun/registrations.ts")))
            listings = {label: trees[label] if isinstance(trees.get(label), Exception)
                        else listings[trees.get(label, revision)] for label, revision in revisions.items()}
            self.assertEqual(len(listed), 3 + len(broken))
            self.assertIsInstance(listings["A"], dict)

            def compare(git, trees_only=False):
                """Each comparison's name and verdict, with the two answers of each difference. With `trees_only`,
                only the listings of the broken trees and the changed paths between canonical modes."""
                results = {}

                def record(name, ours, theirs):
                    failed = isinstance(ours, Exception), isinstance(theirs, Exception)
                    verdict = ("ERRSAME" if all(failed) else "DIFF" if any(failed) or ours != theirs else "SAME")
                    results[name] = verdict if verdict in ("SAME", "ERRSAME") else (verdict, ours, theirs)

                for label, revision in revisions.items():
                    if trees_only and label in named:
                        continue
                    theirs = listings[label]
                    record(f"listing({label})", outcome(lambda: git.listing(revision)), theirs)
                    record(f"tracked({label})", outcome(lambda: git.tracked(revision)),
                           theirs if isinstance(theirs, Exception) else set(theirs))
                    if label in named:
                        record(f"tree_id({label})", outcome(lambda: git.tree_id(revision)), trees[label])
                    # The next read gets its own answer.
                    record(f"after {label}", outcome(lambda: git.files(a, {"a.txt"})), {"a.txt": "one\n"})
                for label, (base, head) in pairs.items():
                    if not trees_only or label in canonical_pairs:
                        record(f"changed({label})", outcome(lambda: git.changed(base, head)), diffs[label])
                if trees_only:
                    return results
                for label, revision, files in (("A", a, first), ("B", b, second)):
                    ids = listings[label]
                    paths = sorted(path.decode() for path, (mode, _) in files.items() if mode != b"160000")
                    for path in paths:
                        # The id that `git ls-tree` gives for the path is the hash of the bytes git stores.
                        record(f"blobs({label}, {path!r})",
                               outcome(lambda: blob_id(git.blobs(revision, [path])[0])), ids[path][1])
                        record(f"files({label}, {path!r})", outcome(lambda: git.files(revision, {path})),
                               outcome(lambda: {path: files[path.encode()][1].decode()}))
                    record(f"blobs({label}, all {len(paths)} paths)",
                           outcome(lambda: [blob_id(raw) for raw in git.blobs(revision, paths)]),
                           [ids[path][1] for path in paths])
                for label, (revision, path) in shown.items():
                    read = git.blobs if label.startswith("blobs") else git.files
                    theirs = shows[label]
                    if label.startswith("files") and not isinstance(theirs, Exception):
                        theirs = {path: theirs.decode()}
                    record(label, outcome(lambda: read(revision, [path] if read == git.blobs else {path})),
                           [theirs] if read == git.blobs and not isinstance(theirs, Exception) else theirs)
                    record(f"after {label}", outcome(lambda: git.files(b, {"a.txt"})), {"a.txt": "two\n"})
                record("recorder_digest(A)", outcome(lambda: recorder_digest(a, git)),
                       hashlib.sha256(b"\0".join(recorder)).hexdigest())
                # With a problems list, a file whose bytes are no UTF-8 text is a reason, and the others are read.
                problems = []
                record("files(A, 'a.txt' and 'bytes.bin') with problems",
                       outcome(lambda: (git.files(a, {"a.txt", "bytes.bin"}, problems), len(problems))),
                       ({"a.txt": "one\n"}, 1))
                record("git_files(A, 'a.txt' and 'cr')", outcome(lambda: git_files(a, {"a.txt", "cr"})),
                       {"a.txt": "one\n", "cr": "without cr\n"})
                return results

            with GitRevisions() as git:
                results = compare(git)
            differences = {name: result for name, result in results.items() if result not in ("SAME", "ERRSAME")}
            self.assertEqual(differences.keys(), self.ALLOWED, differences)
            self.assertGreater(len(results), 200)
            self.assertEqual(results["listing(a tree with the file mode 100664)"], "SAME")
            for label in ("a mode that is not octal", "a mode with an underscore", "a mode with a sign",
                          "a mode with a 0o prefix"):
                self.assertEqual(results[f"listing(a tree with {label})"], "ERRSAME")

            # The planted fault: the tree reader the check had before, which kept each raw mode and checked neither
            # the mode nor the name.
            def raw_entries(tree, size, where):
                position = 0
                while position < len(tree):
                    space = tree.find(b" ", position)
                    end = tree.find(b"\0", space + 1) if space > position else -1
                    if end < 0 or end + 1 + size > len(tree):
                        raise ValueError(f"{where} does not parse")
                    mode = tree[position:space]
                    # It read only 40000 as a directory and kept every other mode as it found it.
                    yield (b"040000" if mode == b"40000" else mode.lstrip(b"0") or mode), tree[space + 1:end], tree[
                        end + 1:end + 1 + size].hex()
                    position = end + 1 + size

            with mock.patch.object(capture_bun_registrations, "tree_entries", raw_entries), GitRevisions() as git:
                planted = compare(git, trees_only=True)
            missed = {name for name in ("listing(a tree with a mode that is not octal)",
                                        "listing(a tree with a mode with an underscore)",
                                        "listing(a tree with the mode 9)", "listing(a tree with an empty name)",
                                        "listing(a tree with the directory mode 040000)",
                                        "listing(a tree with the file mode 100664)", "changed(100644 and 100664)",
                                        "changed(40000 and 040000)") if planted[name] in ("SAME", "ERRSAME")}
            self.assertEqual(missed, set())

    def test_a_corrupt_object_fails_the_read_and_the_next_read_starts_again(self):
        """git ends when it reads a corrupt loose object. The reader raises GitProcessError, which fails the check's
        run, and the next read starts a new git process and gets its own answer."""
        with TemporaryDirectory(dir=os.environ.get("TEST_TMPDIR")) as directory, contextlib.chdir(directory):
            init_repository()
            good = store(b"blob", b"one\n")
            tree = write_tree([(b"100644", b"corrupt", store(b"blob", b"a blob this test corrupts\n"))])
            blob = store(b"blob", b"another blob this test corrupts\n")
            with GitRevisions() as git:
                for label, oid, read in (("a tree", tree, git.listing), ("a blob", blob, lambda oid: git.objects([oid]))):
                    with self.subTest(corrupt=label):
                        path = Path(".git/objects", oid[:2], oid[2:])
                        path.write_bytes(path.read_bytes()[:len(path.read_bytes()) // 2])
                        self.assertNotEqual(git_run("cat-file", "-p", oid).returncode, 0)
                        with self.assertRaises(GitProcessError):
                            read(oid)
                        self.assertIsNone(git.process)
                        self.assertEqual(git.objects([good]), [("blob", good, b"one\n")])


class DriverReadParityTest(TestCase):
    """The capture driver's reads through GitRevisions against git's own commands, on two commits: listed_mode
    against the entry that `git ls-tree <commit> -- <name>` lists for a name, which is the entry of that path in
    `git ls-tree -r -t`; read_blob against the bytes of each name that git lists as a regular file, and a refusal
    for every other name; packages_at against the paths of `git ls-tree -r`; and git_id against `git rev-parse`.
    GitRevisionsParityTest compares the changed paths."""

    def test_the_driver_reads_answer_as_git_does(self):
        base_files = {
            "pkg/BUILD.bazel": b"", "pkg/sub/BUILD": b"", "pkg/file.ts": b"one\n",
            "tool.sh": (b"100755", b"#!/bin/sh\n"),
            "link": (b"120000", b"tool.sh"), "dir/inner.txt": b"inner\n", "list.txt": b"listed\n",
            "list.txt.bak": b"older\n", "BUILD.bazel.txt": b"", "top/BUILD.bazel/x": b"not a package\n",
        }
        head_files = {
            **{name: data for name, data in base_files.items() if not name.startswith(("dir/", "list.txt"))},
            "pkg/file.ts": b"two\n", "tool.sh": b"#!/bin/sh\n", "new/BUILD": b"",
            "list.txt/entry": b"now a directory\n", "dir": b"now a file\n",
        }
        names = ["pkg/file.ts", "tool.sh", "link", "dir", "dir/inner.txt", "missing", "list.txt", "list", "pkg/sub",
                 "pkg/sub/BUILD", "list.txt.bak", "pkg"]
        with TemporaryDirectory(dir=os.environ.get("TEST_TMPDIR")) as directory, contextlib.chdir(directory):
            repository = Repository(".")
            base = repository.commit(base_files)
            head = repository.commit(head_files, base)
            repository.detach_head(head)
            ids = subprocess.check_output(["git", "rev-parse", *(f"{commit}^{{{kind}}}" for commit in (base, head)
                                                                 for kind in ("commit", "tree"))], text=True).split()
            with GitRevisions() as git:
                self.assertEqual([capture_bun_registrations.git_id(git, commit, kind) for commit in (base, head)
                                  for kind in ("commit", "tree")], ids)
                for commit, files in ((base, base_files), (head, head_files)):
                    listed = {}
                    for record in filter(None, subprocess.check_output(["git", "ls-tree", "-r", "-t", "-z",
                                                                        commit]).split(b"\0")):
                        meta, path = record.split(b"\t", 1)
                        listed[path.decode()] = meta.split(b" ")
                    for name in names:
                        with self.subTest(commit=commit, name=name):
                            mode = capture_bun_registrations.listed_mode(git, commit, name)
                            self.assertEqual(mode, listed[name][0] if name in listed else None)
                            if mode in (b"100644", b"100755"):
                                data = files[name]
                                self.assertEqual(capture_bun_registrations.read_blob(git, commit, name),
                                                 data[1] if isinstance(data, tuple) else data)
                            else:
                                with self.assertRaisesRegex(capture_bun_registrations.CaptureError,
                                                            "is missing at" if mode is None else "not a regular file"):
                                    capture_bun_registrations.read_blob(git, commit, name)
                    self.assertEqual(capture_bun_registrations.packages_at(git, commit), {
                        path.rpartition("/")[0] for path, (_, kind, _) in listed.items()
                        if kind != b"tree" and path.rpartition("/")[2] in ("BUILD", "BUILD.bazel")})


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
            self.assertEqual(head_files, names("ls-files", "-z") - names("ls-files", "-z", "--deleted"))
            # tools/inventory/cli.py lists a tree's files with tracked_files, which keeps a file that the working
            # tree deleted and the index holds.
            listed = tracked_files()
            self.assertEqual(listed, names("ls-files", "-z"))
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
