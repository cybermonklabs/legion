"""GitRevisions and the capture driver's reads through it, against git's own commands on the same histories. They
run in a target of their own, beside git_revisions_test: each comparison starts git processes, and each process can
take a second to start on a loaded machine."""

import contextlib
import hashlib
import os
import re
import subprocess
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path
from tempfile import TemporaryDirectory
from unittest import TestCase, main, mock

from casecap import capture_bun_registrations
from casecap.bun_timeouts import git_files, recorder_digest
from casecap.capture_bun_registrations import GitProcessError, GitRevisions
from casecap.git_fixture_test_helper import Repository
from casecap.git_revisions_test import init_repository, store, write_commit, write_files, write_tree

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


def git_run(*args, data=None):
    return subprocess.run(["git", *args], input=data, capture_output=True)


def git_answer(result, read):
    if result.returncode:
        return subprocess.CalledProcessError(result.returncode, result.args, result.stdout, result.stderr)
    return outcome(lambda: read(result.stdout))


def git_output(*args, data=None):
    """The output of a git command that must succeed: these commands answer many questions, and their own failure is
    an error of this test, not an answer to compare."""
    result = git_run(*args, data=data)
    if result.returncode:
        raise subprocess.CalledProcessError(result.returncode, result.args, result.stdout, result.stderr)
    return result.stdout


def ls_tree(revision):
    def listing(output):
        result = {}
        for record in filter(None, output.split(b"\0")):
            meta, path = record.split(b"\t", 1)
            mode, _, oid = meta.split(b" ")
            result[path.decode()] = mode, oid.decode()
        return result

    return git_answer(git_run("ls-tree", "-r", "-z", "--full-tree", revision), listing)


_OBJECT = re.compile(rb"([0-9a-f]{40}) (blob|tree|commit|tag) ([0-9]+)\n")
_GITLINK = re.compile(rb"[0-9a-f]{40} submodule\n")


def cat_file(names):
    """git's answer for each name of `names`, in order, from one `git cat-file --batch -z` process: the (kind, id,
    bytes) of the object it names, or a LookupError that holds git's answer for a name that names no object."""
    output, position, answers = git_output("cat-file", "--batch", "-z", data=b"".join(
        name.encode() + b"\0" for name in names)), 0, []
    for name in names:
        if found := _OBJECT.match(output, position):
            end = found.end() + int(found[3])
            if output[end:end + 1] != b"\n":
                raise AssertionError(f"git cat-file wrote no newline after the object of {name!r}")
            answers.append((found[2].decode(), found[1].decode(), output[found.end():end]))
            position = end + 1
            continue
        # git echoes the name, newlines and all, or from Git 2.51 names a gitlink by its id.
        answer = next((echo for echo in (name.encode() + b" missing\n", name.encode() + b" ambiguous\n")
                       if output.startswith(echo, position)), None)
        if answer is None and (gitlink := _GITLINK.match(output, position)):
            answer = gitlink[0]
        if answer is None:
            raise AssertionError(f"git cat-file answered {name!r} with {output[position:position + 80]!r}")
        answers.append(LookupError(answer.decode(errors="replace")))
        position += len(answer)
    if position != len(output):
        raise AssertionError(f"git cat-file wrote {len(output) - position} bytes after the last answer")
    return answers


def rev_parse(names):
    """The id that `git rev-parse` gives for each name of `names`, in order, from one process. Each name must name
    an object: git ends at the first one that does not."""
    ids = git_output("rev-parse", *names).decode().split("\n")
    if ids[-1:] != [""] or len(ids) != len(names) + 1:
        raise AssertionError(f"git rev-parse gave {ids!r} for {names!r}")
    return ids[:-1]


def diff_trees(pairs):
    """The paths that `git diff --name-only --no-renames` lists between each pair of tree ids of `pairs`, in order,
    from one `git diff-tree --stdin` process, which prints each pair before its paths."""
    headers = [f"{base} {head}\n".encode() for base, head in pairs]
    output, position, answers = git_output("diff-tree", "--stdin", "-r", "-z", "--name-only", "--no-renames",
                                           data=b"".join(headers)), 0, []
    for index, header in enumerate(headers):
        if not output.startswith(header, position):
            raise AssertionError(f"git diff-tree answered {header!r} with {output[position:position + 80]!r}")
        position += len(header)
        following = headers[index + 1] if index + 1 < len(headers) else None
        paths = set()
        while position < len(output) and not (following and output.startswith(following, position)):
            end = output.index(b"\0", position)
            paths.add(os.fsdecode(output[position:end]))
            position = end + 1
        answers.append(paths)
    if position != len(output):
        raise AssertionError(f"git diff-tree wrote {len(output) - position} bytes after the last pair")
    return answers


def blob_id(data):
    return hashlib.sha1(b"blob %d\0%s" % (len(data), data)).hexdigest()


class GitRevisionsParityTest(TestCase):
    """GitRevisions against git's own commands on one history: `git ls-tree -r`; `git cat-file --batch`, which
    resolves each name and reads each `<revision>:<path>`, and `git rev-parse` for each name that resolves; `git
    diff-tree -r --name-only --no-renames`, which lists the paths `git diff --name-only --no-renames` lists; and the
    ids that `git ls-tree` gives for the blobs it reads. The history has names with a newline, a carriage return, a
    tab, quotes and a colon, tags of a commit, a tag, a tree and a blob, a tree 150 levels deep, a blob larger than a
    pipe, an ambiguous short id, and trees that git's reader refuses or reads with modes it makes canonical.

    Each comparison is SAME (equal answers), ERRSAME (both refuse) or a difference, and only the differences in
    ALLOWED may remain. The planted fault, a tree reader that keeps the raw modes and checks nothing, must give
    differences in the trees that git refuses or makes canonical, so these comparisons can fail."""

    ALLOWED = {
        # git reads a directory as a tree. The checks read only blobs, so the reader refuses it by name.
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
            # git's answers. Each git process can take a second to start on a loaded machine, so one `git cat-file
            # --batch -z` resolves every name and reads every path, one `git rev-parse` gives its own id for each name
            # that resolves, and one `git diff-tree --stdin` compares every pair. `git ls-tree -r` reads one tree per
            # process, so those run in parallel. A named revision's listing is `git ls-tree -r` of the tree it
            # resolves to, or git's refusal of the name.
            recorder_reads = [f"{a}:{path}" for path in ("bazel/bun/registration-mode.sh",
                                                         "bazel/bun/registrations.ts")]
            lookups = list(dict.fromkeys(f"{revision}^{{tree}}" for revision in (
                *named.values(), *(side for pair in pairs.values() for side in pair))))
            reads = [f"{revision}:{path}" for revision, path in shown.values()]
            answers = dict(zip(lookups + reads + recorder_reads, cat_file(lookups + reads + recorder_reads)))
            resolved = [name for name in lookups if not isinstance(answers[name], Exception)]
            ids = dict(zip(resolved, rev_parse(resolved)))
            # git's two ways of resolving a name agree.
            self.assertEqual(ids, {name: answers[name][1] for name in resolved})
            trees = {label: ids.get(f"{revision}^{{tree}}", answers[f"{revision}^{{tree}}"])
                     for label, revision in named.items()}
            pair_trees = {label: tuple(ids.get(f"{side}^{{tree}}", answers[f"{side}^{{tree}}"]) for side in pair)
                          for label, pair in pairs.items()}
            diffable = {label: sides for label, sides in pair_trees.items()
                        if not any(isinstance(side, Exception) for side in sides)}
            diffs = {**{label: next(side for side in sides if isinstance(side, Exception))
                        for label, sides in pair_trees.items() if label not in diffable},
                     **dict(zip(diffable, diff_trees(list(diffable.values()))))}
            # A blob's bytes, as `git show` prints them; git's answer for a name that names no blob.
            shows = {label: answers[read][2] if isinstance(answers[read], tuple) and answers[read][0] == "blob"
                     else answers[read] for label, read in zip(shown, reads)}
            recorder = [answers[read][2] for read in recorder_reads]
            listed = {tree for tree in trees.values() if not isinstance(tree, Exception)} | set(broken.values())
            with ThreadPoolExecutor(16) as pool:
                listings = dict(zip(listed, pool.map(ls_tree, listed)))
            listings = {label: trees[label] if isinstance(trees.get(label), Exception)
                        else listings[trees.get(label, revision)] for label, revision in revisions.items()}
            self.assertEqual(len(listed), 3 + len(broken))
            self.assertIsInstance(listings["A"], dict)
            self.assertEqual(len(diffable), len(pairs) - 1)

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
                    if label.startswith("files") and isinstance(theirs, bytes):
                        theirs = {path: theirs.decode()}
                    record(label, outcome(lambda: read(revision, [path] if read == git.blobs else {path})),
                           [theirs] if read == git.blobs and isinstance(theirs, bytes) else theirs)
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


if __name__ == "__main__":
    main()
