#!/usr/bin/env bash
# Preparation, single-check execution and native replay over isolated Git fixtures.
# Workflow checkers and native producers are stand-ins; inventory, timeout and process ownership
# are real. These controls do not prove native graph payloads or the runner's integration.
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
import signal
import sys
import tempfile
import time
import unittest

BAZEL, WORK = map(Path, sys.argv[1:])
REAL_GIT = shutil.which("git", path=os.defpath)
COMMANDS = next(ast.literal_eval(node.value) for node in ast.parse((BAZEL / "graph_records.bzl").read_text()).body
                if isinstance(node, ast.Assign) and any(isinstance(t, ast.Name) and t.id == "GRAPH_AUDIT_COMMANDS" for t in node.targets))
CHECKER = '''#!/usr/bin/env bash
set -euo pipefail
[ -z "${GRAPH_AUDIT_RECORDS+x}" ] || { echo 'transport leaked into checker' >&2; exit 90; }
[ "${BAZEL_PATTERNS_BACKEND:-}" != record ] || [ -z "${GRAPH_AUDIT_HEAD+x}" ] || { echo 'HEAD leaked into recording' >&2; exit 90; }
[ "${FIXTURE_HANG_PHASE:-}" != prepare ] || "$FIXTURE_HANG"
python3 bazel/bazel_patterns.py query -- "fixture:$0"
if [ -n "${FIXTURE_INVALID_RECORD:-}" ]; then
  python3 - <<'BAD'
import os
from pathlib import Path
root = Path(os.environ["BAZEL_PATTERNS_STAGING"])
if os.environ["FIXTURE_INVALID_RECORD"] == "symlink":
    stdout = next(root.glob("*/stdout"))
    stdout.unlink()
    stdout.symlink_to(Path("bazel/bazel_patterns.py").absolute())
else:
    (root / ("0" * 64)).mkdir()
BAD
fi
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
if "GRAPH_AUDIT_RECORDS" in os.environ or "GRAPH_AUDIT_HEAD" in os.environ:
    sys.exit("transport leaked into Git gate or recording")
if (sys.argv[1:] == ["rev-parse", "--verify", "HEAD"]
        and os.environ.get("FIXTURE_HANG_PHASE") == "verify"
        and Path(os.environ["FIXTURE_PRODUCER_LOG"]).exists()):
    os.execv(os.environ["FIXTURE_HANG"], [os.environ["FIXTURE_HANG"]])
if sys.argv[1:] == ["rev-parse", "--verify", "HEAD"] and os.environ.get("FIXTURE_CHANGED_HEAD"):
    counter = Path(os.environ["FIXTURE_HEAD_COUNTER"])
    if counter.exists():
        print("different-recorded-head")
        sys.exit(0)
    counter.touch()
os.execv(os.environ["FIXTURE_REAL_GIT"], [os.environ["FIXTURE_REAL_GIT"], *sys.argv[1:]])
'''.replace("#!PYTHON", "#!" + sys.executable)
PRODUCER = '''#!PYTHON
import json
import os
from pathlib import Path
import subprocess
import sys
parent = Path(os.environ["GRAPH_AUDIT_RECORDS"])
assert (parent / os.environ["FIXTURE_CHECKER"]).is_dir(), "records were not published"
with Path(os.environ["FIXTURE_PRODUCER_LOG"]).open("a") as log:
    log.write(json.dumps({"argv": sys.argv[1:], "cwd": os.getcwd(), "group": os.getpgrp(),
                          "env": dict(os.environ)}) + "\\n")
Path(sys.argv[1]).write_bytes(b"native evidence remains unchanged\\n")
edit = os.environ.get("FIXTURE_PRODUCER_EDIT")
if edit:
    Path("pkg/peer.test.ts").write_text("native tracked edit")
    if edit == "staged":
        subprocess.run([os.environ["FIXTURE_REAL_GIT"], "add", "pkg/peer.test.ts"], check=True)
if os.environ.get("FIXTURE_HANG_PHASE") == "native":
    os.execv(os.environ["FIXTURE_HANG"], [os.environ["FIXTURE_HANG"]])
sys.exit(int(os.environ.get("FIXTURE_PRODUCER_EXIT", "0")))
'''.replace("#!PYTHON", "#!" + sys.executable)
HANG = '''#!PYTHON
import json
import os
from pathlib import Path
import signal
import subprocess
import sys
child = subprocess.Popen([sys.executable, "-c", "import signal; signal.pause()"])
stopping = []
def stop(number, frame):
    # GNU timeout can forward a second TERM while the first is being reaped.
    if stopping:
        return
    stopping.append(number)
    child.wait()
    sys.exit(128 + number)
signal.signal(signal.SIGTERM, stop)
ready = Path(os.environ["FIXTURE_READY"])
temporary = ready.with_suffix(".partial")
temporary.write_text(json.dumps({"pids": [os.getpid(), child.pid], "group": os.getpgrp()}))
temporary.rename(ready)
signal.pause()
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
        for name, content in (("bazel", NATIVE), ("git", GIT), ("producer", PRODUCER), ("hang", HANG)):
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
            "FIXTURE_PRODUCER_LOG": str(self.work / "producer.jsonl"),
            "FIXTURE_HANG": str(self.bin / "hang"), "FIXTURE_READY": str(self.work / "ready.json"),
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

    def native(self, directory):
        return [str(self.bin / "producer"), str(directory / "bep.json"), "argument with spaces",
                "--output_base=caller-owned"]

    def invocation(self, directory, name="check_image_trigger_paths", native=None, expected=None, bound=None):
        return ["bash", str(self.repo / "bazel/graph-records.sh"), "run",
                *(["--timeout", str(bound)] if bound else []), name, str(directory),
                expected or self.head, "--", *(native or self.native(directory))]

    def start_check(self, directory, name="check_image_trigger_paths", native=None, expected=None, bound=None,
                    cwd=None, **updates):
        process = subprocess.Popen(self.invocation(directory, name, native, expected, bound), cwd=cwd or self.repo,
                                   env=dict(self.env, FIXTURE_CHECKER=name, **updates),
                                   stdout=subprocess.PIPE, stderr=subprocess.PIPE, process_group=0)
        self.addCleanup(self.end_group, process)
        return process

    def end_group(self, process):
        try:
            os.killpg(process.pid, signal.SIGKILL)
        except ProcessLookupError:
            pass
        process.wait()

    def run_check(self, directory, name="check_image_trigger_paths", **options):
        process = self.start_check(directory, name, **options)
        output, error = process.communicate(timeout=20)
        return subprocess.CompletedProcess(process.args, process.returncode, output, error)

    def exits(self, directory):
        return {path.stem: int(path.read_text()) for path in directory.glob("*.exit")}

    def evidence(self, directory):
        return {path.relative_to(directory): path.read_bytes() for path in directory.rglob("*") if path.is_file()}

    def wait_ready(self, process):
        ready = Path(self.env["FIXTURE_READY"])
        end = time.monotonic() + 10
        while not ready.exists() and process.poll() is None and time.monotonic() < end:
            time.sleep(0.01)
        self.assertTrue(ready.is_file(), "owned descendant did not start")
        return json.loads(ready.read_text())

    def assert_descendants_ended(self, pids):
        def alive(pid):
            try:
                return Path(f"/proc/{pid}/stat").read_text().rsplit(")", 1)[1].split()[0] not in ("Z", "X")
            except (FileNotFoundError, ProcessLookupError):
                return False
        end = time.monotonic() + 5
        while any(alive(pid) for pid in pids) and time.monotonic() < end:
            time.sleep(0.01)
        remaining = [pid for pid in pids if alive(pid)]
        for pid in remaining:
            try:
                os.kill(pid, signal.SIGKILL)
            except ProcessLookupError:
                pass
        self.assertEqual(remaining, [], "owned descendants survived the bound or cancellation")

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

    def test_prepare_refuses_unused_malformed_and_symlink_records(self):
        for fault in ("malformed", "symlink"):
            with self.subTest(fault=fault):
                destination = self.records / fault
                done = self.prepare(destination=destination, FIXTURE_INVALID_RECORD=fault)
                self.assertEqual(done.returncode, 4, done.stderr)
                self.assertFalse(destination.exists())
                self.assertEqual(list(self.records.iterdir()), [])

    def test_transport_validates_source_before_flattening_and_keeps_raw_bytes(self):
        self.published()
        next((self.records / "test_inventory").glob("*/stdout")).write_bytes(b"\x00\xff\r\nraw bytes\n")
        source = ast.parse((BAZEL / "graph_records.bzl").read_text())
        function = next(node for node in source.body if isinstance(node, ast.FunctionDef)
                        and node.name == "_graph_records_impl")

        class RepositoryPath:
            def __init__(self, path):
                self.path = Path(path)
                self.basename = self.path.name
                self.exists = self.path.exists()

            def readdir(self):
                return [RepositoryPath(path) for path in self.path.iterdir()]

        class RepositoryContext:
            def __init__(self, output, records, environment):
                self.output, self.records, self.environment = output, records, environment
                self.attr = type("Attributes", (), {"validator": str(BAZEL / "bazel_patterns.py")})()
                self.watched, self.executions = [], []

            def getenv(self, name):
                return str(self.records) if self.records is not None else None

            def path(self, path):
                return path if isinstance(path, RepositoryPath) else RepositoryPath(path)

            def watch_tree(self, path):
                self.watched.append(path.path)

            def which(self, name):
                return shutil.which(name, path=self.environment["PATH"])

            def execute(self, argv, environment, timeout):
                self.executions.append(argv)
                done = subprocess.run([str(arg.path) if isinstance(arg, RepositoryPath) else arg for arg in argv],
                                      env=dict(self.environment, **environment), capture_output=True, timeout=min(timeout, 20))
                return type("Result", (), {"return_code": done.returncode, "stderr": done.stderr.decode()})()

            def read(self, path):
                return path.path.read_bytes()

            def file(self, path, content, **kwargs):
                destination = self.output / path
                destination.parent.mkdir(parents=True, exist_ok=True)
                destination.write_bytes(content.encode() if isinstance(content, str) else content)

        def fail(reason):
            raise ValueError(reason)

        namespace = {"fail": fail}
        exec(compile(ast.Module(body=[function], type_ignores=[]), "graph_records.bzl", "exec"), namespace)
        transport = namespace["_graph_records_impl"]
        for fault in (None, "symlink", "malformed", "unset"):
            with self.subTest(fault=fault):
                records = self.work / ("transport-source-" + str(fault))
                shutil.copytree(self.records, records)
                row = next((records / "test_inventory").iterdir())
                if fault == "symlink":
                    payload = row / "stdout"
                    outside = self.work / "linked-stdout"
                    payload.rename(outside)
                    payload.symlink_to(outside)
                elif fault == "malformed":
                    (records / "test_inventory" / ("0" * 64)).mkdir()
                output = self.work / ("transport-output-" + str(fault))
                context = RepositoryContext(output, None if fault == "unset" else records, self.env)
                if fault in ("symlink", "malformed"):
                    with self.assertRaises(ValueError):
                        transport(context)
                    self.assertFalse((output / "records").exists(), "invalid source was flattened before validation")
                else:
                    transport(context)
                    self.assertEqual((output / "root").read_bytes(), b"")
                    if fault is None:
                        expected = {p.relative_to(records): p.read_bytes() for p in records.rglob("*") if p.is_file()}
                        actual = {p.relative_to(output / "records"): p.read_bytes()
                                  for p in (output / "records").rglob("*") if p.is_file()}
                        self.assertEqual(actual, expected)
                        self.assertEqual(context.watched, [records])
                        self.assertNotIn(str(records).encode(), b"".join(actual.values()))
                    else:
                        self.assertEqual(context.executions, [])
                        self.assertFalse((output / "records").exists())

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
        self.assertEqual(sentinel.read_bytes(), b"existing")
        self.assertFalse((self.work / "native.log").exists())

    def test_prepare_all_retains_earlier_publications_on_failure(self):
        first, second, third = COMMANDS
        (self.records / second).mkdir()
        done = self.prepare_all()
        self.assertEqual(done.returncode, 4, done.stderr)
        self.assertTrue((self.records / first).is_dir())
        self.assertFalse((self.records / third).exists())
        self.assertEqual(done.stdout.count(b"graph-records: recording "), 1)

    def test_prepare_all_gates_each_checker(self):
        first, second, third = COMMANDS
        done = self.prepare_all(FIXTURE_TRACKED_EDIT="1")
        self.assertEqual(done.returncode, 4, done.stderr)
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
            self.assertEqual(list(self.records.iterdir()), [])
            self.assertFalse((self.work / "native.log").exists())

    def test_untracked_output_does_not_fail_gate(self):
        (self.repo / "untracked-output").touch()
        self.assertEqual(self.verify().returncode, 0)

    def test_recording_failure_never_publishes(self):
        done = self.prepare(FIXTURE_NATIVE_EXIT="33")
        self.assertEqual(done.returncode, 4, done.stderr)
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
        done = self.published(FIXTURE_VERDICT="1", GRAPH_AUDIT_RECORDS="must-not-reach-recording",
                              GRAPH_AUDIT_HEAD="must-not-reach-recording")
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
            self.assertEqual(done.returncode, 70, done.stderr)
            self.assertIn(self.head.encode(), done.stderr)
            self.assertIn(named, done.stderr)
            self.assertNotIn(b"every test file git tracks", done.stdout)

    def test_runner_missing_checker_records_cannot_use_siblings(self):
        self.published()
        shutil.rmtree(self.records / "test_inventory")
        done = self.replay()
        self.assertEqual(done.returncode, 70, done.stderr)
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
        self.assertIn(b'"args":["ls-files"]', done.stderr)

    def test_all_three_commands_replay_without_bazel_or_git(self):
        self.published()
        native_calls = (self.work / "native.log").read_bytes()
        for name in COMMANDS:
            done = self.replay(name)
            self.assertEqual(done.returncode, 0, done.stderr + done.stdout)
        self.assertEqual((self.work / "native.log").read_bytes(), native_calls)
        self.assertEqual(self.verify().returncode, 0)

    def test_run_usage_never_starts_preparation(self):
        directory = self.work / "invocation"
        valid = self.invocation(directory)
        helper = valid[:3]
        for command in (valid[:7], [*valid[:6], "missing-separator", *valid[7:]],
                        self.invocation(directory, name="unknown-checker"),
                        [*helper, "--timeout", "0", *valid[3:]], [*helper, "--timeout", "1.5", *valid[3:]],
                        [*helper, "--timeout", "-5", *valid[3:]], [*helper, "--timeout"]):
            with self.subTest(command=command[2:]):
                done = self.run_command(command)
                self.assertEqual(done.returncode, 2, done.stderr)
        self.assertFalse(directory.exists())
        self.assertFalse(Path(self.env["FIXTURE_NATIVE_LOG"]).exists())

    def test_run_failed_preparation_never_starts_native(self):
        for reason, options in (("head", {"expected": "wrong-head"}), ("record", {"FIXTURE_DOT_ENTRY": "1"})):
            with self.subTest(reason=reason):
                directory = self.work / reason
                done = self.run_check(directory, **options)
                self.assertEqual(done.returncode, 4, done.stderr)
                self.assertEqual(self.exits(directory), {"prepare": 4})
                self.assertFalse((directory / "records/check_image_trigger_paths").exists())
        self.assertFalse(Path(self.env["FIXTURE_PRODUCER_LOG"]).exists())

    def test_run_binds_graph_variables_only_to_the_unchanged_native_invocation(self):
        directory = self.work / "invocation"
        directory.mkdir()
        (directory / "requested.txt").write_text("//fixture:already-eligible\n")
        caller = self.work / "caller"
        caller.mkdir()
        updates = {"GRAPH_AUDIT_RECORDS": "caller-records", "GRAPH_AUDIT_HEAD": "caller-head",
                   "FIXTURE_OTHER": "preserved"}
        for bound in (None, 60):
            with self.subTest(bound=bound):
                Path(self.env["FIXTURE_PRODUCER_LOG"]).unlink(missing_ok=True)
                run_directory = directory / str(bound)
                process = self.start_check(run_directory, "ci_bazel_jobs_graph", bound=bound, cwd=caller, **updates)
                output, error = process.communicate(timeout=20)
                self.assertEqual(process.returncode, 0, error + output)
                self.assertIn(b"ci_bazel_jobs_graph exited 0 (not a preparation verdict)", output)
                self.assertEqual(self.exits(run_directory), {"prepare": 0, "native": 0, "verify": 0})
                observation, = [json.loads(line) for line in
                                Path(self.env["FIXTURE_PRODUCER_LOG"]).read_text().splitlines()]
                self.assertEqual(observation["argv"], self.native(run_directory)[1:])
                self.assertEqual(Path(observation["cwd"]), caller.resolve())
                self.assertEqual(observation["group"], process.pid)
                expected = dict(self.env, FIXTURE_CHECKER="ci_bazel_jobs_graph", FIXTURE_OTHER="preserved",
                                GRAPH_AUDIT_RECORDS=str(run_directory / "records"), GRAPH_AUDIT_HEAD=self.head)
                self.assertEqual({key: observation["env"].get(key) for key in expected}, expected)
                self.assertLessEqual(set(observation["env"]) - set(expected), {"PWD", "SHLVL", "_"})
                self.assertEqual([path.name for path in (run_directory / "records").iterdir()],
                                 ["ci_bazel_jobs_graph"])
                self.assertEqual((run_directory / "bep.json").read_bytes(), b"native evidence remains unchanged\n")
        self.assertEqual((directory / "requested.txt").read_text(), "//fixture:already-eligible\n")

    def test_run_incomplete_final_gate_keeps_native_failure(self):
        for native_status, edit in ((3, "unstaged"), (0, "staged")):
            with self.subTest(native_status=native_status, edit=edit):
                directory = self.work / f"native-{native_status}"
                done = self.run_check(directory, FIXTURE_PRODUCER_EXIT=str(native_status), FIXTURE_PRODUCER_EDIT=edit)
                self.assertEqual(done.returncode, native_status or 4, done.stderr + done.stdout)
                self.assertEqual(self.exits(directory), {"prepare": 0, "native": native_status, "verify": 4})
                self.assertEqual((directory / "bep.json").read_bytes(), b"native evidence remains unchanged\n")
                self.git("restore", "--staged", "--worktree", "pkg/peer.test.ts")

    def test_run_independent_invocations_never_overwrite_evidence(self):
        first, second = self.work / "first", self.work / "second"
        done = self.run_check(first, FIXTURE_PRODUCER_EXIT="3")
        self.assertEqual(done.returncode, 3, done.stderr + done.stdout)
        evidence = self.evidence(first)
        done = self.run_check(second)
        self.assertEqual(done.returncode, 0, done.stderr + done.stdout)
        self.assertEqual(self.exits(first), {"prepare": 0, "native": 3, "verify": 0})
        self.assertEqual(self.exits(second), {"prepare": 0, "native": 0, "verify": 0})
        done = self.run_check(first)
        self.assertEqual(done.returncode, 4, done.stderr)
        self.assertEqual(self.evidence(first), evidence)
        self.assertEqual(len(Path(self.env["FIXTURE_PRODUCER_LOG"]).read_text().splitlines()), 2)

    def test_run_native_spawn_failure_is_incomplete_and_still_gates(self):
        directory = self.work / "invocation"
        done = self.run_check(directory, native=[str(self.bin / "absent")])
        self.assertEqual(done.returncode, 4, done.stderr)
        self.assertEqual(self.exits(directory), {"prepare": 0, "verify": 0})

    def test_run_bound_covers_preparation(self):
        directory = self.work / "invocation"
        done = self.run_check(directory, "ci_bazel_jobs_graph", bound=5, FIXTURE_HANG_PHASE="prepare")
        self.assertEqual(done.returncode, 124, done.stderr + done.stdout)
        self.assert_descendants_ended(json.loads(Path(self.env["FIXTURE_READY"]).read_text())["pids"])
        self.assertEqual(self.exits(directory), {})
        self.assertFalse(Path(self.env["FIXTURE_PRODUCER_LOG"]).exists())
        self.assertFalse((directory / "records/ci_bazel_jobs_graph").exists())

    def test_run_bound_ends_native_and_owned_descendants(self):
        directory = self.work / "invocation"
        process = self.start_check(directory, "ci_bazel_jobs_graph", bound=5, FIXTURE_HANG_PHASE="native")
        ready = self.wait_ready(process)
        output, error = process.communicate(timeout=20)
        self.assertEqual(process.returncode, 124, error + output)
        self.assertEqual(ready["group"], process.pid)
        self.assert_descendants_ended(ready["pids"])
        self.assertEqual(self.exits(directory), {"prepare": 0})
        done = self.run_check(self.work / "after-timeout")
        self.assertEqual(done.returncode, 0, done.stderr + done.stdout)

    def test_run_bound_in_final_gate_keeps_native_failure(self):
        directory = self.work / "invocation"
        done = self.run_check(directory, "ci_bazel_jobs_graph", bound=5,
                              FIXTURE_HANG_PHASE="verify", FIXTURE_PRODUCER_EXIT="3")
        self.assertEqual(done.returncode, 124, done.stderr + done.stdout)
        self.assert_descendants_ended(json.loads(Path(self.env["FIXTURE_READY"]).read_text())["pids"])
        self.assertEqual(self.exits(directory), {"prepare": 0, "native": 3})
        self.assertEqual((directory / "bep.json").read_bytes(), b"native evidence remains unchanged\n")

    def test_run_group_cancellation_ends_owned_descendants(self):
        for phase, bound, exits in (("prepare", None, {}), ("native", 60, {"prepare": 0})):
            with self.subTest(phase=phase, bound=bound):
                Path(self.env["FIXTURE_READY"]).unlink(missing_ok=True)
                directory = self.work / phase
                process = self.start_check(directory, bound=bound, FIXTURE_HANG_PHASE=phase)
                ready = self.wait_ready(process)
                self.assertEqual(ready["group"], process.pid)
                os.killpg(process.pid, signal.SIGTERM)
                output, error = process.communicate(timeout=20)
                self.assertEqual(process.returncode, -signal.SIGTERM, error + output)
                self.assert_descendants_ended(ready["pids"])
                self.assertEqual(self.exits(directory), exits)
                published = (directory / "records/check_image_trigger_paths").exists()
                self.assertEqual(published, phase == "native")
                self.assertEqual(Path(self.env["FIXTURE_PRODUCER_LOG"]).exists(), phase == "native")


unittest.main(argv=[sys.argv[0]], verbosity=2)
PY
