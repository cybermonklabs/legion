"""Hosted correction-spike helpers. Each case prints one P1CPROOF JSON record and fails the
step if its assertion fails. Templates and writer are read from caller-supplied paths. This file
is a source for a future hosted run; preparing it executes no proof.
"""
import argparse
import base64
import codecs
import gzip
import hashlib
import json
import os
import pathlib
import re
import subprocess
import tempfile


def report(name, ok, **evidence):
    print("P1CPROOF " + json.dumps({"name": name, "ok": bool(ok), **evidence}, sort_keys=True), flush=True)
    if not ok:
        raise SystemExit(1)


def templates_at(path):
    found = {}
    for line in path.read_text().splitlines():
        if line and not line.startswith("#"):
            name, text = line.split(" ", 1)
            found[name] = text
    return found


def dotnet_argv(text):
    """Splits ProcessStartInfo.Arguments without treating single quotes as grouping."""
    result, index = [], 0
    while index < len(text):
        while index < len(text) and text[index] in " \t":
            index += 1
        if index == len(text):
            break
        word, quoted = [], False
        while index < len(text):
            count = 0
            while index < len(text) and text[index] == "\\":
                count += 1
                index += 1
            if count:
                if index == len(text) or text[index] != '"':
                    word.append("\\" * count)
                else:
                    word.append("\\" * (count // 2))
                    if count % 2:
                        word.append('"')
                        index += 1
                continue
            char = text[index]
            if char == '"':
                if quoted and index + 1 < len(text) and text[index + 1] == '"':
                    word.append('"')
                    index += 1
                else:
                    quoted = not quoted
                index += 1
                continue
            if char in " \t" and not quoted:
                break
            word.append(char)
            index += 1
        result.append("".join(word))
    return result


def template_argv(template, script):
    command, arguments = template.split(" ", 1)
    if re.sub(r"\{0\}", "", arguments).count("{") or re.sub(r"\{0\}", "", arguments).count("}"):
        raise ValueError("template contains a brace other than {0}")
    return [command, *dotnet_argv(arguments.replace("{0}", str(script)))]


def escape(value, prop=False):
    value = value.replace(b"%", b"%25").replace(b"\r", b"%0D").replace(b"\n", b"%0A")
    return value.replace(b":", b"%3A").replace(b",", b"%2C") if prop else value


def frame(token, command):
    return b"\n::" + token + b"::\n" + command + b"\n::stop-commands::" + token + b"\n"


def invoke(writer, shell, token, message, properties=()):
    with tempfile.TemporaryDirectory(prefix="p1c-token-", dir=os.environ["RUNNER_TEMP"]) as directory:
        directory = pathlib.Path(directory)
        token_path, sink = directory / "token", directory / "sink"
        token_path.write_bytes(token)
        sink.write_bytes(b"")
        env = dict(os.environ, CI_LOG_STEP_TOKEN_FILE=str(token_path), CI_LOG_STEP_SINK=str(sink))
        process = subprocess.run([shell, str(writer), "warning", *properties], input=message,
                                 env=env, capture_output=True, timeout=30)
        return process.returncode, sink.read_bytes(), process.stderr


def identity(args):
    writer = args.writer.read_bytes()
    for name, text in templates_at(args.templates).items():
        payloads = re.findall(r"[A-Za-z0-9+/=]{100,}", text)
        decoded = []
        for payload in payloads:
            try:
                value = base64.b64decode(payload, validate=True)
                decoded.append(gzip.decompress(value) if value.startswith(b"\x1f\x8b") else value)
            except (ValueError, OSError, EOFError):
                continue
        report("identity-" + name, writer in decoded,
               writer_sha256=hashlib.sha256(writer).hexdigest(), template_bytes=len(text.encode()))
    installed = pathlib.Path(os.environ["CI_LOG_STEP_WRITER"]).read_bytes()
    report("installed-writer", installed == writer, sha256=hashlib.sha256(installed).hexdigest())
    report("inherited-exports-cleared", "t" not in os.environ and "v" not in os.environ,
           exported_t="t" in os.environ, exported_v="v" in os.environ)


def exact_bytes(args):
    token = b"0123456789abcdef0123456789abcdef"
    message = b"\n\nP1C-byte-message 100%\r\nlast\n\n"
    title = b"P1C:title,100%\r\n"
    command = b"::warning file=spike/escape.sh,line=3,title=" + escape(title, True) + b"::" + escape(message)
    for shell in ("sh", "bash"):
        plain_env = {key: value for key, value in os.environ.items() if not key.startswith("CI_LOG_STEP_")}
        plain = subprocess.run([shell, str(args.writer), "warning"], input=message,
                               env=plain_env, capture_output=True, timeout=30)
        report("plain-without-token-" + shell,
               plain.returncode == 0 and not plain.stdout
               and plain.stderr == b"::warning::" + escape(message) + b"\n",
               exit=plain.returncode, bytes=len(plain.stderr))
        rc, output, error = invoke(args.writer, shell, token, message,
                                   ("file=spike/escape.sh", "line=3", "title=" + title.decode()))
        report("exact-leading-trailing-lf-" + shell, rc == 0 and output == frame(token, command),
               exit=rc, actual_bytes=len(output), expected_bytes=len(frame(token, command)))
        valid_rc, valid_output, _ = invoke(args.writer, shell, token, b"P1C-valid-token")
        report("token-valid-" + shell, valid_rc == 0 and valid_output == frame(token, b"::warning::P1C-valid-token"),
               exit=valid_rc)
        invalid = {
            "trailing-lf": token + b"\n", "leading-lf": b"\n" + token,
            "trailing-nul": token + b"\0", "leading-nul": b"\0" + token,
            "embedded-nul": token[:16] + b"\0" + token[16:], "crlf": token + b"\r\n",
            "short": token[:-1], "long": token + b"0", "uppercase": token.upper(), "empty": b"",
        }
        for label, value in invalid.items():
            rc, output, error = invoke(args.writer, shell, value, b"P1C-refused-token")
            report("token-" + label + "-" + shell,
                   rc != 0 and not output and b"CI_LOG_STEP_TOKEN_FILE" in error,
                   exit=rc, sink_bytes=len(output), fault_named=b"CI_LOG_STEP_TOKEN_FILE" in error)
        with tempfile.TemporaryDirectory(prefix="p1c-writer-env-", dir=os.environ["RUNNER_TEMP"]) as directory:
            directory = pathlib.Path(directory)
            token_path, sink = directory / "token", directory / "sink"
            token_path.write_bytes(token)
            sink.write_bytes(b"")
            observation = directory / "cat-environment.json"
            shim = directory / "cat"
            shim.write_text(
                "#!" + os.path.realpath(os.sys.executable) + "\n"
                "import json, os\n"
                "with open(os.environ['P1C_CAT_ENV'], 'w') as output:\n"
                "    json.dump({'exported_t': 't' in os.environ}, output)\n"
                "os.execv('/bin/cat', ['/bin/cat'])\n"
            )
            shim.chmod(0o700)
            env = dict(os.environ, CI_LOG_STEP_TOKEN_FILE=str(token_path), CI_LOG_STEP_SINK=str(sink),
                       PATH=str(directory) + ":" + os.environ["PATH"], P1C_CAT_ENV=str(observation),
                       t="P1C-inherited-writer-t")
            process = subprocess.run([shell, str(args.writer), "warning"], input=b"P1C-writer-child-env",
                                     env=env, capture_output=True, timeout=30)
            child = json.loads(observation.read_text()) if observation.exists() else {}
            report("writer-child-env-" + shell,
                   process.returncode == 0 and child.get("exported_t") is False
                   and sink.read_bytes() == frame(token, b"::warning::P1C-writer-child-env"),
                   exit=process.returncode, exported_t=child.get("exported_t"))


def fail_closed(args):
    templates = templates_at(args.templates)
    for name in args.names:
        template = templates[name]
        stages = [("od", "od", None), ("printf-token", "printf", 1),
                  ("printf-writer", "printf", 2), ("base64", "base64", None),
                  ("gzip", "gzip", None)]
        if name != "t-bash-shared":
            stages.append(("printf-matchers", "printf", 3))
        stages.append(("printf-stop", "printf", 3 if name == "t-bash-shared" else 4))
        for label, tool, occurrence in [(None, None, None), *stages]:
            with tempfile.TemporaryDirectory(prefix="p1c-stage-", dir=os.environ["RUNNER_TEMP"]) as directory:
                directory = pathlib.Path(directory)
                script, ran = directory / "runner-step.sh", directory / "script-ran"
                script.write_text(': >"$P1C_SCRIPT_RAN"\n')
                argv = template_argv(template, script)
                command_index = next(index for index, value in enumerate(argv[1:], 1)
                                     if value.startswith("-") and not value.startswith("--") and "c" in value) + 1
                if tool:
                    counter = ""
                    if occurrence is not None:
                        counter = ('P1C_PRINTF_CALL=$((P1C_PRINTF_CALL + 1)); '
                                   '[ "$P1C_PRINTF_CALL" = ' + str(occurrence) + ' ] || return 0; ')
                    prefix = ('P1C_PRINTF_CALL=0; ' + tool + '() { command ' + tool + ' "$@" || return $?; '
                              + counter + ': >"$P1C_FAULT_HIT"; : >"$P1C_OUTPUT_OK"; return 73; }; ')
                    argv[command_index] = prefix + argv[command_index]
                env = {key: value for key, value in os.environ.items() if not key.startswith("CI_LOG_STEP_")}
                hit, output_ok = directory / "fault-hit", directory / "real-command-returned-zero"
                env.update(RUNNER_TEMP=str(directory), P1C_SCRIPT_RAN=str(ran),
                           P1C_FAULT_HIT=str(hit), P1C_OUTPUT_OK=str(output_ok),
                           t="P1C-inherited-t", v="P1C-inherited-v")
                process = subprocess.run(argv, env=env, stdin=subprocess.DEVNULL,
                                         capture_output=True, timeout=30)
                if tool is None:
                    report("prelude-baseline-" + name, process.returncode == 0 and ran.exists(),
                           exit=process.returncode, script_ran=ran.exists())
                else:
                    report("prelude-output-nonzero-" + name + "-" + label,
                           process.returncode != 0 and not ran.exists() and hit.exists() and output_ok.exists(),
                           exit=process.returncode, script_ran=ran.exists(),
                           fault_reached=hit.exists(), real_command_succeeded=output_ok.exists())


def strace(args):
    token = pathlib.Path(os.environ["CI_LOG_STEP_TOKEN_FILE"]).read_bytes()
    for shell in ("sh", "bash"):
        for size in (10, 6000):
            message = ("P1C-trace-" + shell + "-" + str(size) + " ").encode() + b"m" * size
            with tempfile.TemporaryDirectory(prefix="p1c-trace-", dir=os.environ["RUNNER_TEMP"]) as directory:
                trace = pathlib.Path(directory) / "writes"
                process = subprocess.run(["strace", "-f", "-qq", "-s", "8192", "-e", "trace=write,writev",
                                          "-e", "signal=none", "-o", str(trace), shell, str(args.writer), "notice"],
                                         input=message, capture_output=True, timeout=30)
                writes = []
                for line in trace.read_text().splitlines():
                    match = re.match(r'\d+ +write\((\d+), "(.*)"(\.\.\.)?, (\d+)\) += (-?\d+)', line)
                    if match:
                        writes.append((int(match[1]), codecs.escape_decode(match[2].encode())[0],
                                       int(match[4]), int(match[5]), bool(match[3])))
                stops = [write for write in writes if write[0] == 1 and b"::stop-commands::" in write[1]]
                whole = [write for write in stops if write[1].startswith(b"\n::" + token + b"::\n::notice::P1C-trace-")
                         and write[1].endswith(b"\n::stop-commands::" + token + b"\n")
                         and write[2] == write[3] == len(write[1]) <= 4095 and not write[4]]
                other = [write for write in writes if write[0] == 1 and b"::notice::" in write[1] and write not in stops]
                vectors = [line for line in trace.read_text().splitlines()
                           if re.search(r"\bwritev\(1,", line)]
                report("one-write-" + shell + "-" + str(size),
                       process.returncode == 0 and len(stops) == len(whole) == 1 and not other and not vectors,
                       exit=process.returncode, stop_writes=len(stops), whole_writes=len(whole),
                       other_command_writes=len(other), vector_writes=len(vectors),
                       bytes=whole[0][3] if whole else 0)


parser = argparse.ArgumentParser()
parser.add_argument("mode", choices=("identity", "exact-bytes", "fail-closed", "strace"))
parser.add_argument("--writer", required=True, type=pathlib.Path)
parser.add_argument("--templates", required=True, type=pathlib.Path)
parser.add_argument("--names", nargs="+", default=("t-default", "t-bash", "t-bash-shared"))
args = parser.parse_args()
{"identity": identity, "exact-bytes": exact_bytes, "fail-closed": fail_closed, "strace": strace}[args.mode](args)
