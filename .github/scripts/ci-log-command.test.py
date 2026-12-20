#!/usr/bin/env python3
import base64
import fcntl
import gzip
import os
from pathlib import Path
import re
import shutil
import signal
import struct
import subprocess
import sys
import tempfile
import termios
import time
import unittest


SCRIPTS = Path(__file__).resolve().parent
WRITER = SCRIPTS / "ci-log-command"
WRAPPER = SCRIPTS / "ci-log-command.sh"
PARSER = SCRIPTS / "ci-log-parse.py"
TOKEN = b"0123456789abcdef0123456789abcdef"
ORDERS = ("per-stream", "stderr-first", "stdout-first", "stdout-in-block")
SHELLS = {
    "t-default": "bash -e {0}",
    "t-bash": "bash --noprofile --norc -e -o pipefail {0}",
    "t-sh": "sh -e {0}",
    "t-bash-shared": "bash --noprofile --norc -e -o pipefail {0}",
}


def dotnet_argv(arguments):
    """System.Diagnostics.Process's ParseArgumentsIntoList (Process.Unix.cs)."""
    out, i, n = [], 0, len(arguments)
    while i < n:
        while i < n and arguments[i] in " \t":
            i += 1
        if i == n:
            break
        cur, quoted = [], False
        while i < n:
            bs = 0
            while i < n and arguments[i] == "\\":
                i += 1
                bs += 1
            if bs:
                if i >= n or arguments[i] != '"':
                    cur.append("\\" * bs)
                else:
                    cur.append("\\" * (bs // 2))
                    if bs % 2:
                        cur.append('"')
                        i += 1
                continue
            c = arguments[i]
            if c == '"':
                if quoted and i + 1 < n and arguments[i + 1] == '"':
                    cur.append('"')
                    i += 1
                else:
                    quoted = not quoted
                i += 1
                continue
            if c in " \t" and not quoted:
                break
            cur.append(c)
            i += 1
        out.append("".join(cur))
    return out


TEMPLATES = dict(line.split(" ", 1) for line in
                 (SCRIPTS / "ci-log-templates.txt").read_text().splitlines()
                 if line and not line.startswith("#"))


def frame(command):
    return b"\n::" + TOKEN + b"::\n" + command + b"\n::stop-commands::" + TOKEN + b"\n"


def unread(fd):
    return struct.unpack("i", fcntl.ioctl(fd, termios.FIONREAD, b"\0" * 4))[0]


def blocked_on(session, pipe):
    """Whether a process of the session holds the pipe open and sleeps, as a write to a full pipe does."""
    for entry in Path("/proc").iterdir():
        if not entry.name.isdigit():
            continue
        try:
            state, _, _, sid = (entry / "stat").read_text().rsplit(")", 1)[1].split()[:4]
            if int(sid) == session and state == "S" and any(
                    os.readlink(fd) == pipe for fd in (entry / "fd").iterdir()):
                return True
        except (OSError, ValueError):
            continue
    return False


class CommandFixture(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory(prefix="ci-log-command-")
        self.addCleanup(self.temp.cleanup)
        self.work = Path(self.temp.name)
        self.token = self.work / "token"
        self.token.write_bytes(TOKEN)
        self.sink = self.work / "sink"
        self.sink.write_bytes(b"")
        self.env = {k: v for k, v in os.environ.items()
                    if not k.startswith("CI_LOG_STEP_") and k not in
                    ("BASH_ENV", "ENV", "ci_log_command_dir", "BASH_SOURCE")}
        self.env.update(CI_LOG_STEP_TOKEN_FILE=str(self.token), CI_LOG_STEP_SINK=str(self.sink),
                        CI_LOG_STEP_WRITER=str(WRITER))

    def invoke(self, args=("warning",), message=b"message", *, env=None, shell=None, script=None):
        command = [str(WRITER), *args]
        if shell:
            body = script or '. "$1"; shift; ci_log_command "$@"'
            command = [shutil.which(shell), "-c", body, "writer-test", str(WRAPPER), *args]
        return subprocess.run(command, input=message, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                              env=self.env if env is None else env, cwd=self.work, timeout=15)

    def assert_success(self, result):
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout, b"")
        self.assertEqual(result.stderr, b"")

    def rows(self, out, err):
        stdout, stderr = self.work / "stdout", self.work / "stderr"
        stdout.write_bytes(out)
        stderr.write_bytes(err)
        result = subprocess.run([sys.executable, str(PARSER), str(stdout), str(stderr)],
                                capture_output=True, check=True, timeout=15)
        return [line.split("\t", 3) for line in result.stdout.decode().splitlines() if line]


class WriterTests(CommandFixture):
    def test_embedded_writer_contract_and_execution(self):
        for name, text in TEMPLATES.items():
            with self.subTest(template=name):
                self.sink.write_bytes(b"earlier line\n")
                encoded = re.search(r"printf %s ([A-Za-z0-9+/=]+) >\$w;base64 -d", text)
                self.assertIsNotNone(encoded)
                decoded = gzip.decompress(base64.b64decode(encoded[1], validate=True))
                self.assertEqual(decoded, WRITER.read_bytes())
                embedded = self.work / "embedded"
                embedded.write_bytes(decoded)
                embedded.chmod(0o700)
                result = subprocess.run([str(embedded), "notice", "title=a:b,c%\r\n"],
                                        input=b"\nvalue%\r\n", env=self.env,
                                        capture_output=True, timeout=15)
                self.assert_success(result)
                self.assertEqual(self.sink.read_bytes(), b"earlier line\n" + frame(
                    b"::notice title=a%3Ab%2Cc%25%0D%0A::%0Avalue%25%0D%0A"))

    def test_exact_frame_and_toolkit_escaping(self):
        result = self.invoke(("error", "file=path:a,b%\r\n", "line=7", "title=t:c,d"),
                             b"%\r\n::warning::planted,message:end\n")
        self.assert_success(result)
        self.assertEqual(self.sink.read_bytes(), frame(
            b"::error file=path%3Aa%2Cb%25%0D%0A,line=7,title=t%3Ac%2Cd::"
            b"%25%0D%0A::warning::planted,message:end%0A"))

    def test_group_endgroup_and_matcher_bytes(self):
        for args, message, command in (
            (("group",), b"heading\n", b"::group::heading%0A"),
            (("endgroup",), b"ignored\n", b"::endgroup::"),
            (("remove-matcher", "owner=go"), b"ignored\n", b"::remove-matcher owner=go::"),
        ):
            with self.subTest(command=args[0]):
                self.sink.write_bytes(b"")
                self.assert_success(self.invoke(args, message))
                self.assertEqual(self.sink.read_bytes(), frame(command))

    def test_stdin_preserves_leading_and_trailing_linefeeds(self):
        for message, escaped in ((b"", b""), (b"\n", b"%0A"),
                                 (b"\n\nbody\n\n", b"%0A%0Abody%0A%0A")):
            with self.subTest(message=message):
                self.sink.write_bytes(b"")
                self.assert_success(self.invoke(message=message))
                self.assertEqual(self.sink.read_bytes(), frame(b"::warning::" + escaped))

    def test_plain_command_without_token_uses_same_escaping(self):
        env = {k: v for k, v in self.env.items() if k != "CI_LOG_STEP_TOKEN_FILE"}
        env["ci_log_command_dir"] = str(SCRIPTS)
        for shell, empty_token in ((shell, empty) for shell in (None, "bash", "sh")
                                   for empty in (False, True)):
            if empty_token:
                env["CI_LOG_STEP_TOKEN_FILE"] = ""
            else:
                env.pop("CI_LOG_STEP_TOKEN_FILE", None)
            with self.subTest(shell=shell, empty_token=empty_token):
                result = self.invoke(("notice", "title=%:\r\n,"), b"\nbody%\r\n\n",
                                     env=env, shell=shell)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(result.stdout, b"")
                self.assertEqual(result.stderr,
                                 b"::notice title=%25%3A%0D%0A%2C::%0Abody%25%0D%0A%0A\n")
                self.assertEqual(self.sink.read_bytes(), b"")

    def test_posix_source_directory_is_required_and_captured(self):
        env = {k: v for k, v in self.env.items()
               if k not in ("CI_LOG_STEP_TOKEN_FILE", "ci_log_command_dir")}
        result = self.invoke(shell="sh", env=env)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn(b"ci_log_command_dir", result.stderr)
        self.assertNotIn(b"::warning::", result.stderr)
        for shell in ("bash", "sh"):
            with self.subTest(shell=shell):
                sourced = dict(env)
                if shell == "sh":
                    sourced["ci_log_command_dir"] = str(SCRIPTS)
                result = self.invoke(shell=shell, env=sourced, script='''
. "$1" || exit
shift
ci_log_command_dir=/no/such/directory
cd /
ci_log_command "$@"
''')
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(result.stderr, b"::warning::message\n")
                self.assertEqual(result.stdout, b"")

    def test_invalid_token_refuses_without_emitting_a_command(self):
        for value in (b"", b"a" * 31, b"a" * 33, b"A" * 32, b"g" * 32,
                      b"warning", TOKEN + b"\n", TOKEN + b"\r\n", TOKEN + b"\x00",
                      TOKEN[:16] + b"\x00" + TOKEN[16:]):
            with self.subTest(value=value):
                self.token.write_bytes(value)
                result = self.invoke()
                self.assertNotEqual(result.returncode, 0)
                self.assertIn(b"CI_LOG_STEP_TOKEN_FILE", result.stderr)
                self.assertNotIn(b"::warning::", result.stderr)
                self.assertEqual(result.stdout, b"")
                self.assertEqual(self.sink.read_bytes(), b"")
        self.token.unlink()
        result = self.invoke()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn(b"CI_LOG_STEP_TOKEN_FILE", result.stderr)
        self.assertEqual(self.sink.read_bytes(), b"")

    def test_inherited_export_does_not_expose_writer_token_to_cat(self):
        tools = self.work / "writer-tools"
        tools.mkdir()
        report = self.work / "cat-environment"
        cat = tools / "cat"
        cat.write_text(f"#!{sys.executable}\n" + '''
import os
from pathlib import Path
import sys

token = Path(os.environ["CI_LOG_STEP_TOKEN_FILE"]).read_bytes()
leaked = any(token in os.fsencode(value) for value in os.environ.values())
with open(os.environ["CAT_ENV_REPORT"], "ab") as report:
    report.write(b"leaked\\n" if leaked else b"private\\n")
os.execv(os.environ["REAL_CAT"], [os.environ["REAL_CAT"], *sys.argv[1:]])
''')
        cat.chmod(0o700)
        for shell in ("sh", "bash"):
            with self.subTest(shell=shell):
                report.write_bytes(b"")
                self.sink.write_bytes(b"")
                env = dict(self.env, t="inherited-public-token", REAL_CAT=shutil.which("cat"),
                           CAT_ENV_REPORT=str(report), PATH=f"{tools}:{self.env['PATH']}")
                result = subprocess.run([shutil.which(shell), str(WRITER), "warning"],
                                        input=b"message", env=env, cwd=self.work,
                                        capture_output=True, timeout=15)
                self.assert_success(result)
                self.assertEqual(self.sink.read_bytes(), frame(b"::warning::message"))
                observed = report.read_bytes().splitlines()
                self.assertTrue(observed)
                self.assertTrue(all(value == b"private" for value in observed), observed)

    def test_sink_failure_names_sink_and_never_falls_back(self):
        for sink in (str(self.work), str(self.work / "missing" / "sink"), "/dev/full", ""):
            with self.subTest(sink=sink):
                env = dict(self.env, CI_LOG_STEP_SINK=sink)
                result = self.invoke(env=env)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn(b"CI_LOG_STEP_SINK", result.stderr)
                self.assertNotIn(frame(b"::warning::message"), result.stderr)
                self.assertEqual(result.stdout, b"")

    def test_wrapper_uses_absolute_writer_after_path_replacement(self):
        tools = self.work / "tools"
        tools.mkdir()
        for name in ("head", "cat", "od", "tail", "tr"):
            (tools / name).symlink_to(shutil.which(name))
        impostor = tools / "ci-log-command"
        impostor.write_text("#!/bin/sh\nexit 93\n")
        impostor.chmod(0o700)
        for shell in ("bash", "sh"):
            with self.subTest(shell=shell):
                self.sink.write_bytes(b"")
                env = dict(self.env, TEST_PATH=str(tools), ci_log_command_dir=str(SCRIPTS))
                result = self.invoke(shell=shell, env=env, script='''
. "$1" || exit
shift
PATH=$TEST_PATH
export PATH
ci_log_command "$@"
''')
                self.assert_success(result)
                self.assertEqual(self.sink.read_bytes(), frame(b"::warning::message"))

    def test_wrapper_rejects_missing_nonexecutable_and_relative_writer(self):
        nonexec = self.work / "nonexec"
        nonexec.write_text("#!/bin/sh\nexit 0\n")
        for writer in (None, "", str(self.work / "absent"), str(nonexec), "ci-log-command"):
            for shell in ("bash", "sh"):
                with self.subTest(writer=writer, shell=shell):
                    env = dict(self.env, ci_log_command_dir=str(SCRIPTS))
                    env.pop("CI_LOG_STEP_WRITER")
                    if writer is not None:
                        env["CI_LOG_STEP_WRITER"] = writer
                    result = self.invoke(env=env, shell=shell)
                    self.assertNotEqual(result.returncode, 0)
                    self.assertIn(b"CI_LOG_STEP_WRITER", result.stderr)
                    self.assertNotIn(b"::warning::", result.stderr)
                    self.assertEqual(result.stdout, b"")
                    self.assertEqual(self.sink.read_bytes(), b"")

    def test_wrapper_propagates_failure_without_changing_shell_options(self):
        failing = self.work / "failure"
        failing.write_text("#!/bin/sh\nexit 23\n")
        failing.chmod(0o700)
        for shell in ("bash", "sh"):
            with self.subTest(shell=shell):
                env = dict(self.env, CI_LOG_STEP_WRITER=str(failing),
                           ci_log_command_dir=str(SCRIPTS))
                result = self.invoke(shell=shell, env=env, script='''
before=$-
. "$1" || exit
shift
[ "$before" = "$-" ] || exit 91
ci_log_command "$@"
status=$?
[ "$before" = "$-" ] || exit 92
exit "$status"
''')
                self.assertEqual(result.returncode, 23, result.stderr)
        result = self.invoke(("not-a-command",))
        self.assertEqual(result.returncode, 2)
        self.assertEqual(self.sink.read_bytes(), b"")
        result = self.invoke(("warning", "bad-key=value"))
        self.assertEqual(result.returncode, 2)
        self.assertEqual(self.sink.read_bytes(), b"")

    def command_data(self, packet):
        self.assertLess(len(packet), 4096)
        self.assertTrue(packet.startswith(b"\n::" + TOKEN + b"::\n::warning::"))
        self.assertTrue(packet.endswith(b"\n::stop-commands::" + TOKEN + b"\n"))
        return packet.split(b"\n")[2][len(b"::warning::"):]

    def test_byte_limit_and_exact_ascii_cut(self):
        for count in (3995, 3996, 20000):
            with self.subTest(count=count):
                self.sink.write_bytes(b"")
                self.assert_success(self.invoke(message=b"x" * count))
                packet = self.sink.read_bytes()
                data = self.command_data(packet)
                expected = b"x" * count if count == 3995 else b"x" * 3989 + b" [cut]"
                self.assertEqual(data, expected)
                self.assertEqual(len(packet), 4095)
        result = self.invoke(("warning", "title=" + "x" * 4000))
        self.assertEqual(result.returncode, 2)
        self.assertIn(b"properties", result.stderr)

    def test_cut_preserves_utf8_and_escape_boundaries(self):
        for unit in (b"%", b"\r", b"\n", "é".encode(), "€".encode(), "🙂".encode()):
            for offset in range(5):
                with self.subTest(unit=unit, offset=offset):
                    self.sink.write_bytes(b"")
                    original = b"x" * offset + unit * 5000
                    self.assert_success(self.invoke(message=original))
                    data = self.command_data(self.sink.read_bytes())
                    self.assertTrue(data.endswith(b" [cut]"))
                    kept = data[:-6]
                    self.assertIsNone(re.search(rb"%(?![0-9A-F]{2})", kept))
                    restored = re.sub(rb"%([0-9A-F]{2})",
                                      lambda m: bytes([int(m[1], 16)]), kept)
                    restored.decode("utf-8", errors="strict")
                    self.assertTrue(original.startswith(restored))

    def test_add_mask_preserves_full_256_byte_placeholder(self):
        placeholder = (b"test-placeholder-" * 16)[:256]
        self.assertEqual(len(placeholder), 256)
        self.assert_success(self.invoke(("add-mask",), placeholder))
        self.assertEqual(self.sink.read_bytes(), frame(b"::add-mask::" + placeholder))
        rows = self.rows(b"", b"::stop-commands::" + TOKEN + b"\n" + self.sink.read_bytes())
        for order in ORDERS:
            acted = [r[3] for r in rows if r[0] == order and r[2] == "add-mask"]
            self.assertEqual(acted, [placeholder.decode()])

    def test_concurrent_planted_text_stays_stopped_in_every_read_order(self):
        # A one-page pipe left one byte short of room for the frame: the writer's one write of the
        # whole frame waits until the test drains the pipe, but the first part of a split write fits
        # and lands at once, so a split write fails whatever the timing.
        command = b"::warning::intended"
        planted = b"::warning::planted-concurrent\n"
        read_fd, write_fd = os.pipe()
        self.addCleanup(os.close, read_fd)
        fcntl.fcntl(write_fd, fcntl.F_SETPIPE_SZ, 4096)
        size = fcntl.fcntl(write_fd, fcntl.F_GETPIPE_SZ)
        stop = b"::stop-commands::" + TOKEN + b"\n"
        filler = stop + b"x" * (size - len(frame(command)) - len(stop)) + b"\n"
        os.write(write_fd, filler)
        pipe = f"pipe:[{os.fstat(read_fd).st_ino}]"
        env = dict(self.env, CI_LOG_STEP_SINK=f"/proc/{os.getpid()}/fd/{write_fd}")
        message = self.work / "message"
        message.write_bytes(b"intended")
        with message.open("rb") as stdin:
            writer = subprocess.Popen([str(WRITER), "warning"], stdin=stdin, stdout=subprocess.PIPE,
                                      stderr=subprocess.PIPE, env=env, cwd=self.work,
                                      start_new_session=True)
        try:
            deadline = time.monotonic() + 15
            while not blocked_on(writer.pid, pipe):
                self.assertEqual(unread(read_fd), len(filler), "a part of the frame was written alone")
                self.assertLess(time.monotonic(), deadline, "the writer never waited on the sink")
                time.sleep(0.01)
            self.assertEqual(unread(read_fd), len(filler), "a part of the frame was written alone")
            os.write(write_fd, planted)
            self.assertEqual(os.read(read_fd, size), filler + planted)
            out, err = writer.communicate(timeout=15)
            self.assertEqual((writer.returncode, out, err), (0, b"", b""))
        finally:
            if writer.poll() is None:
                os.killpg(writer.pid, signal.SIGKILL)
                writer.communicate()
            os.close(write_fd)
        rest = b""
        while chunk := os.read(read_fd, size):
            rest += chunk
        self.assertEqual(rest, frame(command))
        rows = self.rows(b"", filler + planted + rest)
        for order in ORDERS:
            acted = [r[3] for r in rows if r[0] == order and r[2] == "warning"]
            self.assertEqual(acted, ["intended"])
            self.assertTrue(any(r[0] == order and r[2] == "STOPPED-AT-END" for r in rows))
        bare = self.rows(planted, planted)
        for order in ORDERS:
            self.assertEqual(sum(r[0] == order and r[3] == "planted-concurrent" for r in bare), 2)


class TemplateTests(CommandFixture):
    def run_step(self, shell, body, *, env_extra=None, stderr_mode=None):
        run = Path(tempfile.mkdtemp(prefix="step-", dir=self.work))
        script = run / "step.sh"
        script.write_text(body)
        command, arguments = shell.split(" ", 1)
        self.assertEqual(arguments.count("{"), arguments.count("{0}"))
        self.assertEqual(arguments.count("}"), arguments.count("{0}"))
        argv = [shutil.which(command), *dotnet_argv(arguments.replace("{0}", str(script)))]
        env = {k: v for k, v in self.env.items() if not k.startswith("CI_LOG_STEP_")}
        env.update(RUNNER_TEMP=str(run), WRAPPER=str(WRAPPER), ci_log_command_dir=str(SCRIPTS))
        env.update(env_extra or {})
        kwargs = {}
        stderr = subprocess.PIPE
        write_fd = None
        if stderr_mode == "closed":
            kwargs["preexec_fn"] = lambda: os.close(2)
        elif stderr_mode == "broken":
            read_fd, write_fd = os.pipe()
            os.close(read_fd)
            stderr = write_fd
        try:
            result = subprocess.run(argv, env=env, cwd=run, stdin=subprocess.DEVNULL,
                                    stdout=subprocess.PIPE, stderr=stderr, timeout=15, **kwargs)
        finally:
            if write_fd is not None:
                os.close(write_fd)
        return result, run

    def test_inherited_exports_do_not_expose_token_or_entropy(self):
        body = '''
"$TEST_PYTHON" - <<'PY'
import os
from pathlib import Path

token = Path(os.environ["CI_LOG_STEP_TOKEN_FILE"]).read_bytes()
values = [os.fsencode(value) for value in os.environ.values()]
token_leaked = any(token in value for value in values)
entropy_leaked = any(value != token and b"".join(value.split()) == token for value in values)
print("CI_LOG_ENV_TOKEN_LEAKED" if token_leaked else "CI_LOG_ENV_TOKEN_PRIVATE")
print("CI_LOG_ENV_ENTROPY_LEAKED" if entropy_leaked else "CI_LOG_ENV_ENTROPY_PRIVATE")
PY
'''
        for name, shell in TEMPLATES.items():
            with self.subTest(template=name):
                result, _ = self.run_step(
                    shell, body,
                    env_extra={"t": "inherited-public-token", "v": "inherited-public-entropy",
                               "TEST_PYTHON": sys.executable})
                self.assertEqual(result.returncode, 0)
                observed = [line for line in result.stderr.splitlines()
                            if line.startswith(b"CI_LOG_ENV_")]
                self.assertEqual(result.stdout, b"")
                self.assertEqual(observed, [b"CI_LOG_ENV_TOKEN_PRIVATE",
                                            b"CI_LOG_ENV_ENTROPY_PRIVATE"])

    def test_plants_are_inert_and_intended_commands_act_once(self):
        body = r'''
for stream in stdout stderr; do
  if [ "$stream" = stdout ]; then fd=1; else fd=2; fi
  printf 'prefix\r::warning::planted-%s-cr\n' "$stream" >&$fd
  printf '\t::error::planted-%s-tab\n' "$stream" >&$fd
  printf '  ::notice::planted-%s-space\n' "$stream" >&$fd
  printf 'prefix ##[warning]planted-%s-legacy\n' "$stream" >&$fd
done
. "$WRAPPER" || exit
printf %s intended | ci_log_command notice
'''
        for name, shell in TEMPLATES.items():
            for guarded, actual_shell in ((True, shell), (False, SHELLS[name])):
                with self.subTest(template=name, guarded=guarded):
                    result, _ = self.run_step(actual_shell, body)
                    self.assertEqual(result.returncode, 0, result.stderr)
                    if guarded:
                        self.assertEqual(result.stdout, b"")
                    rows = self.rows(result.stdout, result.stderr)
                    for order in ORDERS:
                        acted = [r[3] for r in rows if r[0] == order and r[2] != "STOPPED-AT-END"]
                        self.assertEqual(acted.count("intended"), 1, (order, acted))
                        plants = [data for data in acted if data.startswith("planted-")]
                        self.assertEqual(len(plants), 0 if guarded else 8, (order, plants))
                        if not guarded:
                            self.assertCountEqual(plants, [
                                f"planted-{stream}-{form}" for stream in ("stdout", "stderr")
                                for form in ("cr", "tab", "space", "legacy")])

    def fake_tool(self, directory, name, body):
        path = directory / name
        path.write_text("#!/bin/sh\n" + body + "\n")
        path.chmod(0o700)

    def test_each_setup_failure_prevents_script_body(self):
        body = 'printf body-ran >"$BODY_MARK"\n'
        cases = {
            "od-failure": ("od", "exit 1"),
            "od-output-then-failure": ("od", '"$REAL_OD" "$@"; exit 1'),
            "od-short": ("od", "echo 00 01 02 03 04 05 06 07 08 09 0a 0b 0c 0d 0e"),
            "token-file-create": ("mktemp", '[ "$1" != -d ] && exit 1; exec "$REAL_MKTEMP" "$@"'),
            "token-file-write": ("mktemp", '[ "$1" = -d ] || { printf %s /dev/full; exit; }; exec "$REAL_MKTEMP" "$@"'),
            "writer-dir-create": ("mktemp", '[ "$1" = -d ] && exit 1; exec "$REAL_MKTEMP" "$@"'),
            "writer-file-write": ("mktemp", 'if [ "$1" = -d ]; then d=$("$REAL_MKTEMP" "$@") || exit; mkdir "$d/ci-log-command"; printf %s "$d"; else exec "$REAL_MKTEMP" "$@"; fi'),
            "compressed-file-write": ("mktemp", 'if [ "$1" = -d ]; then d=$("$REAL_MKTEMP" "$@") || exit; mkdir "$d/ci-log-command.gz"; printf %s "$d"; else exec "$REAL_MKTEMP" "$@"; fi'),
            "base64-failure": ("base64", "exit 1"),
            "base64-output-then-failure": ("base64", '"$REAL_BASE64" "$@"; exit 1'),
            "base64-truncated": ("base64", '"$REAL_BASE64" "$@" | head -c 100'),
            "gzip-failure": ("gzip", "cat >/dev/null; exit 1"),
            "gzip-output-then-failure": ("gzip", '"$REAL_GZIP" "$@"; exit 1'),
            "compressed-file-remove": ("rm", "exit 1"),
            "chmod-failure": ("chmod", "exit 1"),
        }
        for name, shell in TEMPLATES.items():
            for case in (*cases, "temp-missing", "stderr-closed", "stderr-broken",
                         "printf-partial-failure", "printf-output-then-failure",
                         "matcher-write", "stop-write", "script-exec"):
                with self.subTest(template=name, failure=case):
                    fake_dir = Path(tempfile.mkdtemp(prefix="tools-", dir=self.work))
                    marker = fake_dir / "body"
                    env = dict(BODY_MARK=str(marker), PATH=f"{fake_dir}:{self.env['PATH']}",
                               REAL_MKTEMP=shutil.which("mktemp"), REAL_BASE64=shutil.which("base64"),
                               REAL_OD=shutil.which("od"), REAL_GZIP=shutil.which("gzip"))
                    actual_shell, stderr_mode = shell, None
                    if case in cases:
                        self.fake_tool(fake_dir, *cases[case])
                    elif case == "temp-missing":
                        env["RUNNER_TEMP"] = str(fake_dir / "absent" / "temp")
                    elif case.startswith("stderr-"):
                        stderr_mode = case.removeprefix("stderr-")
                    elif case.startswith("printf-"):
                        encoded = re.search(r"printf %s ([A-Za-z0-9+/=]+) >\$w;", shell)
                        self.assertIsNotNone(encoded)
                        payload = encoded[1]
                        if case == "printf-partial-failure":
                            payload = payload[:20]
                        actual_shell = shell.replace(encoded[0],
                                                     f"printf %s {payload} >$w && false;", 1)
                    elif case == "matcher-write":
                        if name == "t-bash-shared":
                            continue
                        actual_shell = actual_shell.replace("go tsc eslint-stylish eslint-compact;",
                                                          "go tsc eslint-stylish eslint-compact >/dev/full;", 1)
                    elif case == "stop-write":
                        actual_shell = shell.replace("$t;exec ", "$t >/dev/full;exec ", 1)
                    elif case == "script-exec":
                        prefix, tail = shell.rsplit(";exec ", 1)
                        actual_shell = prefix + ";exec /ci-log-command-no-such-shell " + tail
                    result, _ = self.run_step(actual_shell, body, env_extra=env, stderr_mode=stderr_mode)
                    self.assertNotEqual(result.returncode, 0, result.stderr)
                    self.assertFalse(marker.exists(), (case, result.stdout, result.stderr))
                    control, _ = self.run_step(SHELLS[name], body, env_extra=env, stderr_mode=stderr_mode)
                    self.assertEqual(control.returncode, 0, control.stderr)
                    self.assertEqual(marker.read_bytes(), b"body-ran")


if __name__ == "__main__":
    unittest.main(verbosity=2)
