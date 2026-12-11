#!/usr/bin/env bash
# Preparation and the native replay runner over isolated Git fixtures and a stand-in Bazel.
# The two workflow checkers stand in only for semantic findings; the inventory checker and
# native boundary are real. No test starts Bazel, reads the checkout's Git state or uses a network.
set -euo pipefail
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
PYTHONDONTWRITEBYTECODE=1 python3 - "$script_dir" "$work" <<'PY'
import ast
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest

BAZEL, WORK = map(Path, sys.argv[1:])
REAL_GIT = shutil.which("git", path=os.defpath)
COMMANDS = next(ast.literal_eval(node.value) for node in ast.parse((BAZEL / "graph_records.bzl").read_text()).body
                if isinstance(node, ast.Assign) and any(isinstance(t, ast.Name) and t.id == "GRAPH_AUDIT_COMMANDS" for t in node.targets))
CHECKER = '''#!/usr/bin/env bash
set -euo pipefail
[ -z "${GRAPH_AUDIT_RECORDS+x}" ] || { echo 'transport leaked into checker' >&2; exit 90; }
python3 bazel/bazel_patterns.py query -- "fixture:$0"
[ "${FIXTURE_DOT_ENTRY:-0}" = 0 ] || touch "$BAZEL_PATTERNS_STAGING/.unpublished"
[ "${FIXTURE_TRACKED_EDIT:-0}" = 0 ] || echo changed > pkg/peer.test.ts
echo "fixture semantic verdict ${FIXTURE_VERDICT:-0}"
exit "${FIXTURE_VERDICT:-0}"
'''
NATIVE = '''#!PYTHON
import os
from pathlib import Path
import sys
with Path(os.environ["FIXTURE_NATIVE_LOG"]).open("a") as log:
    log.write("bazel\\n")
status = int(os.environ.get("FIXTURE_NATIVE_EXIT", "0"))
sys.stdout.buffer.write(b"//pkg:peer.test.ts\\n")
if status:
    sys.stderr.buffer.write(b"ERROR: fixture native refusal\\n")
sys.exit(status)
'''.replace("#!PYTHON", "#!" + sys.executable)
GIT = '''#!PYTHON
import os
from pathlib import Path
import sys
if "GRAPH_AUDIT_RECORDS" in os.environ and os.environ.get("BAZEL_PATTERNS_BACKEND") == "record":
    sys.exit("transport leaked into recorded Git")
if sys.argv[1:] == ["rev-parse", "--verify", "HEAD"] and os.environ.get("FIXTURE_CHANGED_HEAD"):
    counter = Path(os.environ["FIXTURE_HEAD_COUNTER"])
    if counter.exists():
        print("different-recorded-head")
        sys.exit(0)
    counter.touch()
os.execv(os.environ["FIXTURE_REAL_GIT"], [os.environ["FIXTURE_REAL_GIT"], *sys.argv[1:]])
'''.replace("#!PYTHON", "#!" + sys.executable)


class GraphRecords(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory(dir=WORK)
        self.addCleanup(directory.cleanup)
        self.work = Path(directory.name)
        self.repo = self.work / "repo"
        self.bin = self.work / "bin"
        for path in (self.repo / "bazel", self.repo / ".github/scripts", self.repo / "pkg", self.bin,
                     self.work / "home", self.work / "tmp"):
            path.mkdir(parents=True, exist_ok=True)
        for name in ("graph-records.sh", "graph_records.bzl", "bazel_patterns.py", "test-inventory.sh"):
            shutil.copy2(BAZEL / name, self.repo / "bazel" / name)
        for command in list(COMMANDS.values())[:2]:
            (self.repo / command[1]).write_text(CHECKER)
        (self.repo / "pkg/peer.test.ts").touch()
        (self.repo / "BUILD.bazel").touch()
        for name, content in (("bazel", NATIVE), ("git", GIT)):
            (self.bin / name).write_text(content)
            (self.bin / name).chmod(0o755)
        self.env = {
            "PATH": str(self.bin) + os.pathsep + os.defpath,
            "HOME": str(self.work / "home"), "TMPDIR": str(self.work / "tmp"),
            "LANG": "C.UTF-8", "PYTHONDONTWRITEBYTECODE": "1",
            "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": os.devnull, "GIT_ALLOW_PROTOCOL": "file",
            "GIT_AUTHOR_NAME": "Fixture", "GIT_AUTHOR_EMAIL": "fixture@example.invalid",
            "GIT_COMMITTER_NAME": "Fixture", "GIT_COMMITTER_EMAIL": "fixture@example.invalid",
            "FIXTURE_REAL_GIT": REAL_GIT, "FIXTURE_NATIVE_LOG": str(self.work / "native.log"),
            "FIXTURE_HEAD_COUNTER": str(self.work / "head-counter"),
            "BAZEL": str(self.bin / "bazel"),
        }
        self.git("init", "--quiet")
        self.git("add", ".")
        self.git("commit", "--quiet", "-m", "fixture")
        self.head = self.git("rev-parse", "--verify", "HEAD").stdout.decode().strip()
        self.records = self.work / "published"
        self.records.mkdir()

    def run_command(self, command, env=None):
        return subprocess.run(command, cwd=self.repo, env=env or self.env, capture_output=True, timeout=20)

    def git(self, *args):
        done = self.run_command([REAL_GIT, *args])
        self.assertEqual(done.returncode, 0, done.stderr)
        return done

    def prepare(self, name="check_image_trigger_paths", expected=None, destination=None, **updates):
        destination = destination or self.records / name
        return self.run_command(["bash", "bazel/graph-records.sh", "prepare", name,
                                 str(destination), expected or self.head], dict(self.env, **updates))

    def prepare_all(self, expected=None, parent=None, **updates):
        return self.run_command(["bash", "bazel/graph-records.sh", "prepare-all",
                                 str(parent or self.records), expected or self.head], dict(self.env, **updates))

    def verify(self, expected=None):
        return self.run_command(["bash", "bazel/graph-records.sh", "verify", expected or self.head])

    def published(self, **updates):
        done = self.prepare_all(**updates)
        self.assertEqual(done.returncode, 0, done.stderr + done.stdout)
        self.assertEqual({path.name for path in self.records.iterdir()}, set(COMMANDS))
        return done

    def replay(self, name="test_inventory", head=True, records=None, **updates):
        runfiles = Path(tempfile.mkdtemp(dir=self.work))
        main = runfiles / "_main"
        main.mkdir()
        for name_in_tree in ("bazel", ".github", "pkg", "BUILD.bazel"):
            (main / name_in_tree).symlink_to(self.repo / name_in_tree)
        external = runfiles / "record_repo"
        shutil.copytree(records or self.records, external / "records")
        (external / "root").touch()
        tools = self.work / "replay-bin"
        tools.mkdir(exist_ok=True)
        for tool in ("bash", "python3", "dirname", "mkdir", "cp", "grep", "sed", "sort", "comm", "mktemp",
                     "rm", "cat", "wc", "basename", "awk", "paste", "touch"):
            path = tools / tool
            if not path.exists():
                path.symlink_to(shutil.which(tool, path=os.defpath))
        self.assertFalse((tools / "git").exists())
        self.assertFalse((tools / "bazel").exists())
        temporary = Path(tempfile.mkdtemp(dir=self.work))
        env = dict(self.env, PATH=str(tools), BAZEL=str(tools / "bazel"),
                   TEST_SRCDIR=str(runfiles), TEST_TMPDIR=str(temporary), **updates)
        if head is True:
            env["GRAPH_AUDIT_HEAD"] = self.head
        elif head is not None:
            env["GRAPH_AUDIT_HEAD"] = head
        return self.run_command([str(tools / "bash"), str(BAZEL / "sh/graph-replay.sh"),
                                 "record_repo/root", name, *COMMANDS[name]], env)

    def test_usage_has_its_own_exit(self):
        done = self.run_command(["bash", "bazel/graph-records.sh"])
        self.assertEqual(done.returncode, 2, done.stderr)
        done = self.prepare("unknown-checker")
        self.assertEqual(done.returncode, 2, done.stderr)
        self.assertIn(b"unknown checker", done.stderr)
        self.assertEqual(list(self.records.iterdir()), [])
        self.assertFalse((self.work / "native.log").exists())

    def test_named_prepare_isolates_native_requests(self):
        for name, command in COMMANDS.items():
            with self.subTest(checker=name):
                done = self.prepare(name)
                self.assertEqual(done.returncode, 0, done.stderr + done.stdout)
                self.assertEqual(done.stdout.count(b"graph-records: recording "), 1)
                self.assertIn(f"graph-records: recording {name}\n".encode(), done.stdout)
                requests = [json.loads((entry / "request").read_bytes())
                            for entry in (self.records / name).iterdir()]
                heads = [request for request in requests if request["tool"] == "git"
                         and request["args"] == ["rev-parse", "--verify", "HEAD"]]
                self.assertEqual(len(heads), 1)
                queries = {request["input"] for request in requests if request["tool"] == "bazel"}
                if name == "test_inventory":
                    self.assertEqual(queries, {
                        'labels(srcs, kind("^go_test rule$", //...))',
                        'labels(srcs, tests(//...)) + labels(data, kind("^sh_test rule$", //...))',
                    })
                    self.assertTrue(any(request["tool"] == "git" and request["args"] == ["ls-files"]
                                        for request in requests))
                else:
                    self.assertEqual(queries, {f"fixture:{command[1]}"})
                    self.assertEqual(len(requests), 2)
                replay = self.replay(name)
                self.assertEqual(replay.returncode, 0, replay.stderr + replay.stdout)

    def test_prepare_all_matches_separate_preparations(self):
        for name in COMMANDS:
            done = self.prepare(name)
            self.assertEqual(done.returncode, 0, done.stderr + done.stdout)
        parent = self.work / "all" / "records"
        done = self.prepare_all(parent=parent)
        self.assertEqual(done.returncode, 0, done.stderr + done.stdout)
        self.assertEqual(done.stdout.count(b"graph-records: recording "), len(COMMANDS))
        self.assertEqual({path.name for path in parent.iterdir()}, set(COMMANDS))
        separate = {str(path.relative_to(self.records)): path.read_bytes()
                    for path in self.records.rglob("*") if path.is_file()}
        together = {str(path.relative_to(parent)): path.read_bytes()
                    for path in parent.rglob("*") if path.is_file()}
        self.assertEqual(together, separate)

    def test_prepare_refuses_existing_destination_without_replacing_it(self):
        name = next(iter(COMMANDS))
        destination = self.records / name
        destination.mkdir()
        sentinel = destination / "keep"
        sentinel.write_bytes(b"existing")
        done = self.prepare(name)
        self.assertEqual(done.returncode, 4, done.stderr)
        self.assertIn(b"already exists", done.stderr)
        self.assertEqual(sentinel.read_bytes(), b"existing")
        self.assertFalse((self.work / "native.log").exists())

    def test_prepare_all_retains_earlier_publications_on_failure(self):
        first, second, third = COMMANDS
        (self.records / second).mkdir()
        done = self.prepare_all()
        self.assertEqual(done.returncode, 4, done.stderr)
        self.assertIn(b"already exists", done.stderr)
        self.assertTrue((self.records / first).is_dir())
        self.assertFalse((self.records / third).exists())
        self.assertEqual(done.stdout.count(b"graph-records: recording "), 1)

    def test_prepare_all_gates_each_checker(self):
        first, second, third = COMMANDS
        done = self.prepare_all(FIXTURE_TRACKED_EDIT="1")
        self.assertEqual(done.returncode, 4, done.stderr)
        self.assertIn(b"tracked files", done.stderr)
        self.assertTrue((self.records / first).is_dir())
        self.assertFalse((self.records / second).exists())
        self.assertFalse((self.records / third).exists())

    def test_missing_destination_parent_is_incomplete(self):
        done = self.prepare(destination=self.work / "absent" / "records")
        self.assertEqual(done.returncode, 4, done.stderr)
        self.assertEqual(list(self.records.iterdir()), [])
        self.assertFalse((self.work / "native.log").exists())

    def test_head_mismatch_is_incomplete(self):
        for done in (self.prepare(expected="wrong-head"), self.prepare_all(expected="wrong-head"),
                     self.verify("wrong-head")):
            self.assertEqual(done.returncode, 4, done.stderr)
            self.assertIn(b"wrong-head", done.stderr)
            self.assertIn(self.head.encode(), done.stderr)
        self.assertEqual(list(self.records.iterdir()), [])
        self.assertFalse((self.work / "native.log").exists())

    def test_tracked_worktree_and_index_edits_are_incomplete(self):
        for staged in (False, True):
            (self.repo / "pkg/peer.test.ts").write_text(str(staged))
            if staged:
                self.git("add", "pkg/peer.test.ts")
            for done in (self.prepare(), self.prepare_all(), self.verify()):
                self.assertEqual(done.returncode, 4, done.stderr)
                self.assertIn(b"tracked files", done.stderr)
            self.assertEqual(list(self.records.iterdir()), [])
            self.assertFalse((self.work / "native.log").exists())

    def test_untracked_output_does_not_fail_gate(self):
        (self.repo / "untracked-output").touch()
        self.assertEqual(self.verify().returncode, 0)

    def test_recording_failure_never_publishes(self):
        done = self.prepare(FIXTURE_NATIVE_EXIT="33")
        self.assertEqual(done.returncode, 4, done.stderr)
        self.assertIn(b"unusable native exit 33", done.stderr)
        self.assertEqual(list(self.records.iterdir()), [])

    def test_spawn_failure_never_publishes(self):
        done = self.prepare(BAZEL=str(self.bin / "absent"))
        self.assertEqual(done.returncode, 4, done.stderr)
        self.assertEqual(list(self.records.iterdir()), [])

    def test_unpublished_entry_never_publishes(self):
        done = self.prepare(FIXTURE_DOT_ENTRY="1")
        self.assertEqual(done.returncode, 4, done.stderr)
        self.assertIn(b".unpublished", done.stderr)
        self.assertEqual(list(self.records.iterdir()), [])

    def test_changed_recorded_head_never_publishes(self):
        done = self.prepare(FIXTURE_CHANGED_HEAD="1")
        self.assertEqual(done.returncode, 4, done.stderr)
        self.assertIn(b"different-recorded-head", done.stderr)
        self.assertIn(self.head.encode(), done.stderr)
        self.assertEqual(list(self.records.iterdir()), [])

    def test_semantic_failure_publishes_complete_native_answers(self):
        done = self.published(FIXTURE_VERDICT="1", GRAPH_AUDIT_RECORDS="must-not-reach-recording")
        self.assertEqual(done.stdout.count(b"exited 1 (not a preparation verdict)"), 2)
        self.assertFalse(any(path.name.startswith(".") for path in self.records.rglob("*")))
        self.assertNotIn(str(self.records).encode(), b"".join(p.read_bytes() for p in self.records.rglob("*") if p.is_file()))
        replay = self.replay("check_image_trigger_paths", FIXTURE_VERDICT="1")
        self.assertEqual(replay.returncode, 1, replay.stderr)
        self.assertIn(b"fixture semantic verdict 1", replay.stdout)

    def test_native_refusal_is_published_and_replayed(self):
        self.published(FIXTURE_NATIVE_EXIT="7")
        done = self.replay("check_image_trigger_paths")
        self.assertEqual(done.returncode, 7, done.stderr)
        self.assertIn(b"ERROR: fixture native refusal", done.stderr)

    def test_runner_refuses_unset_and_different_head(self):
        self.published()
        for head, named in ((None, b"<unset>"), ("wrong-head", b"wrong-head")):
            done = self.replay(head=head)
            self.assertEqual(done.returncode, 1, done.stderr)
            self.assertIn(self.head.encode(), done.stderr)
            self.assertIn(named, done.stderr)
            self.assertNotIn(b"every test file git tracks", done.stdout)

    def test_runner_missing_checker_records_cannot_use_siblings(self):
        self.published()
        shutil.rmtree(self.records / "test_inventory")
        done = self.replay()
        self.assertEqual(done.returncode, 70, done.stderr)
        self.assertIn(b"missing native request", done.stderr)
        self.assertIn(b'"args":["rev-parse","--verify","HEAD"]', done.stderr)

    def test_runner_missing_record_is_not_empty(self):
        self.published()
        for entry in (self.records / "test_inventory").iterdir():
            request = json.loads((entry / "request").read_bytes())
            if request["tool"] == "git" and request["args"] == ["ls-files"]:
                shutil.rmtree(entry)
                break
        else:
            self.fail("inventory never recorded ls-files")
        done = self.replay()
        self.assertEqual(done.returncode, 70, done.stderr)
        self.assertIn(b"missing native request", done.stderr)
        self.assertIn(b'"args":["ls-files"]', done.stderr)

    def test_all_three_commands_replay_without_bazel_or_git(self):
        self.published()
        native_calls = (self.work / "native.log").read_bytes()
        for name in COMMANDS:
            done = self.replay(name)
            self.assertEqual(done.returncode, 0, done.stderr + done.stdout)
        self.assertEqual((self.work / "native.log").read_bytes(), native_calls)
        self.assertEqual(self.verify().returncode, 0)


unittest.main(argv=[sys.argv[0]], verbosity=2)
PY
