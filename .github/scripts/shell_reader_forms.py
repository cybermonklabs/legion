#!/usr/bin/env python3
"""Generated shell forms, run under Bash and read by the repository's three shell readers.

The release verdict is check-release-credentials.sh's dependency_command applied to
shell_commands.commands_of(..., every_body=True), where that reader supports every_body.
The other verdicts use check-log-guard.sh's native commands/run_commands/client_of path and
its loose_stderr_guards scanner. No separate shell parser or stripped here-document copy
stands in for those readers.

The forms have three families:
  - base: CONTEXTS crossed with PAYLOADS, including literal shell strings, arrays, aliases,
    here-documents inside substitutions and case patterns inside here-document substitutions;
  - path: each interpreter/runner behind system and repository prefixes, crossed with the
    payloads that place the command word differently;
  - nonarithmetic: non-arithmetic $(( openers and tails crossed with every context.

The recording client is bunx for release, curl for guard, and curl under ci_log_guard_stderr
for stderr. Each client prints a line, then a mark on a line of its own. The last oracle asks
whether its stdout reaches either log stream outside the library's stop-commands block: a line
there that starts with the mark, where the runner reads a workflow command, even after a
consumer's own text on the line before (an arithmetic error echoes the value it evaluates).
Bash execution and reader results are separate observations.
A timed-out Bash run or an unreadable reader is UNKNOWN and fails, never a negative control.
A completed form that records no client is not evidence that its missing programs or invalid
syntax are safe; it establishes only that this execution did not reach the recording client.
The generator does not prove later uses of retained values, downstream diagnostics, inherited
tracing, cross-file shadowing or unresolved dynamic bindings safe.

A run fails (exit 1) on a client Bash ran that the head misses and the base finds, an unlisted
head miss, or (without --only) an unused known-miss row or a broken bound, even when another form
is UNKNOWN; a run whose only problems are UNKNOWN forms exits 2. The stderr over-read bounds stay
base <= 261, nonarithmetic <= 48 and path <= 602; adding forms does not raise them. Counts are
observations of this generated corpus, not a claim about all shell programs.

Before the forms run, each runner a path known-miss row names (`path/*bin/unshare/*`) is probed
at the absolute prefixes of the selected forms it selects, with `<prefix>/<name> true` (an
interpreter's `-c true`), as Bash runs a form. Every form still runs, and an observed run always
counts. A runner none of whose probes exits 0 and none of whose forms Bash ran is unavailable
on this host: its rows are not applicable, neither used nor failed as unused. Every run prints
one `shell_reader_forms: unavailable runners:` line.

  python3 .github/scripts/shell_reader_forms.py [--base DIR] [--only GLOB] [--list]
    --base DIR   materialized merge-base .github/scripts directory; compare every reader it has
    --only GLOB  run only the matching generated form ids
    --list       print each form Bash runs and both trees' available reader verdicts

Each tree is loaded in its own child, without the head scripts directory on the base's module
search path. An absent base reader is reported as absent, never compared with the head itself.
The full differential belongs in CI or a native Job; --only selects a focused proof surface.
"""
import argparse
import concurrent.futures
import fnmatch
import inspect
import itertools
import json
import os
import re
import shlex
import signal
import subprocess
import sys
import tempfile
from pathlib import Path

sys.dont_write_bytecode = True

# A --read child must import the selected tree's modules, not cache the head's here.
if "--read" not in sys.argv:
    from shell_commands import INTERPRETERS, RUNNERS

HERE = Path(__file__).resolve().parent
MISSES = HERE.parent / "shell-reader-misses.tsv"
CLIENTS = {"release": "bunx evil-package", "guard": "curl -sS https://example.com/x",
           "stderr": "ci_log_guard_stderr curl -sS https://example.com/x"}
ALIASES = "shopt -s expand_aliases\n"
GUARD_SOURCE = '. "$CI_LOG_GUARD"\n'
GUARD_LIBRARY = HERE / "ci-log-guard.sh"
STDOUT_MARK = "CLIENT-STDOUT-LINE"
# The reply's first line, which no form names: a first line that is a variable the context sets
# (`x=$(echo a#b)`) has arithmetic evaluate that variable instead of echoing the reply.
FIRST_LINE = "CLIENT-FIRST-LINE"
OVER_READ_LIMITS = {"base": 261, "nonarithmetic": 48, "path": 602}


def sq(text: str) -> str:
    """Text as one single-quoted shell word."""
    return "'" + text.replace("'", "'\\''") + "'"


def dq(text: str) -> str:
    """Text as one double-quoted shell word that expands to itself."""
    return '"' + "".join("\\" + c if c in '"$`\\' else c for c in text) + '"'


CONTEXTS = {
    "plain": lambda x: x,
    "subshell": lambda x: "(\n" + x + "\n)",
    "brace": lambda x: "{\n" + x + "\n}",
    "function-called": lambda x: "f() {\n" + x + "\n}\nf",
    "function-uncalled": lambda x: "f() {\n" + x + "\n}",
    "function-local": lambda x: "f() {\nlocal a\n" + x + "\n}\nf",
    "if-true": lambda x: "if true; then\n" + x + "\nfi",
    "if-false": lambda x: "if false; then\n" + x + "\nfi",
    "eval-single": lambda x: "eval " + sq(x),
    "eval-double": lambda x: "eval " + dq(x),
    "eval-in-eval": lambda x: "eval " + sq("eval " + sq(x)),
    "eval-if-false": lambda x: "if false; then eval " + sq(x) + "; fi",
    "eval-function-uncalled": lambda x: "f() { eval " + sq(x) + "; }",
    "bash-c": lambda x: "bash -c " + sq(x),
    "sh-c": lambda x: "sh -c " + sq(x),
    "bash-c-in-subshell": lambda x: "( bash -c " + sq(x) + " )",
    "trap-fires": lambda x: "trap " + sq(x) + " EXIT",
    "trap-never-fires": lambda x: "trap " + sq(x) + " USR1",
    "command-substitution": lambda x: ': "$(\n' + x + '\n)"',
    "process-substitution": lambda x: "cat <(\n" + x + "\n) >/dev/null",
    "case-pattern": lambda x: 'case x in "$(\n' + x + '\n)") : ;; esac',
    "case-item": lambda x: "case x in x)\n" + x + "\n;; esac",
    "arithmetic": lambda x: "(( $(\n" + x + "\necho 1) ))",
    "heredoc-to-bash": lambda x: "bash <<'EOT'\n" + x + "\nEOT",
    "heredoc-piped-to-bash": lambda x: "cat <<'EOT' | bash\n" + x + "\nEOT",
}
DERAILERS = {
    "hash-after-nested-substitution": 'case x in "$(echo $(echo y)#)") : ;; esac',
    "hash-after-process-substitution": 'case x in "$(cat <(echo a)#)") : ;; esac',
    "hash-after-operator": 'case x in "$(echo y ;# )\n)") : ;; esac',
    "hash-inside-word": 'x=$(echo a#b)',
    "hash-after-subshell": 'x=$( (echo a)#c\n)',
    "hash-at-word-start": 'case x in "$(: # )\n)") : ;; esac',
    "hash-after-arithmetic": 'case x in "$(echo $((1))#)") : ;; esac',
    "hash-after-spaced-arithmetic": 'case x in "$(echo $(( 1 ))#)") : ;; esac',
}
for name, text in list(DERAILERS.items()):
    CONTEXTS["after-" + name] = (lambda t: lambda x: t + "\n" + x)(text)
    CONTEXTS["bash-c-after-" + name] = (lambda t: lambda x: "bash -c " + sq(t + "\n" + x))(text)
CONTEXTS["same-line-hash-after-nested-substitution"] = lambda x: 'case x in "$(echo $(echo y)#b)") : ;; esac; ' + x
CONTEXTS["same-line-hash-after-arithmetic"] = lambda x: 'case x in "$(echo $((1))#b)") : ;; esac; ' + x
CONTEXTS["same-line-brace-after-substitution"] = lambda x: "{ x=$(echo a)}; " + x + "; } >/dev/null"
CONTEXTS["same-line-brace-after-process-substitution"] = lambda x: "{ x=<(echo a)}; " + x + "; } >/dev/null"
CONTEXTS["same-line-group-redirected"] = lambda x: "{ " + x + "; } >/dev/null"
CONTEXTS["same-line-hash-after-substitution-before-redirect"] = lambda x: x + " $(echo a)#b >/dev/null"
NONARITH_OPENERS = (": $(( $((echo 1)", "(( $((echo 1)", "x=$(( $((echo 1)")
NONARITH_TAILS = ("# '\n) ' ) ))", '# "\n) " ) ))')


# Each payload is (before the context, the body it wraps, after the context). Formatting places
# the client as written, as one quoted word, or as array words; contexts never contain a fixed client.
PAYLOADS = {
    "direct": ("", "{c}", ""),
    "stdout-redirected": ("", "{c} >/dev/null", ""),
    "stdout-captured": ("", "v=$({c})", ""),
    "assignment-prefix": ("", "FOO=1 {c}", ""),
    "bang": ("", "! {c}", ""),
    "brace-group": ("", "{{ {c}; }}", ""),
    "if-condition": ("", "if {c}; then :; fi", ""),
    "nonarithmetic-subshell-then-client": ("", "out=$((cd .) && {c})", ""),
    "nonarithmetic-subshell-then-command-word": ("", "out=$((cd .) && {w0})", ""),
    "nonarithmetic-hash-after-close": ("", ": $((echo a) )#b; {c}", ""),
    "nonarithmetic-in-arithmetic": ("", ": $(( $(({c}) ) ))", ""),
    "nonarithmetic-in-case-pattern": ("", "case x in \"$(({c}) )\") : ;; esac", ""),
    "nonarithmetic-in-unquoted-heredoc": ("", "cat <<EOF >/dev/null\n$(({c}) )\nEOF", ""),
    "heredoc-in-substitution": ("", "v=$(bash <<'FORM_SCRIPT'\n{c}\nFORM_SCRIPT\n)", ""),
    "case-in-heredoc-substitution": ("", "cat <<FORM_TEXT\n$(case x in x)\n{c}\n;; esac)\nFORM_TEXT", ""),
    "array-in-body": ("", "a=({c})\n\"${{a[@]}}\"", ""),
    "array-used-after": ("", "a=({c})", "\"${{a[@]}}\""),
    "array-shadowed-by-decoy": ("a=({c})", "a=(true)", "\"${{a[@]}}\""),
    "array-appended-after-decoy": ("", "a=(true)", "a+=({c})\n\"${{a[@]}}\""),
    "declared-array": ("", "declare -a a=({c})\n\"${{a[@]}}\"", ""),
    "alias-in-body": ("", "alias b={q}\nb", ""),
    "alias-used-after": ("", "alias b={q}", "b"),
    "alias-shadowed-by-decoy": ("alias b={q}", "alias b=true", "b"),
    "alias-quoted-word": ("", "alias b=\"'{w0}' {rest}\"\nb", ""),
    "alias-escaped-word": ("", "alias b='\\{w0} {rest}'\nb", ""),
    "array-copied": ("base=({c})", "args=(\"${{base[@]}}\")\n\"${{args[@]}}\"", ""),
    "array-sliced": ("", "a=({c})\n\"${{a[@]:0}}\"", ""),
    "array-nameref": ("", "a=({c})\ndeclare -n r=a\n\"${{r[@]}}\"", ""),
    "array-element": ("", "a=({c})\n${{a[0]}} ${{a[1]}} ${{a[2]}}", ""),
    "variable-word": ("", "set -- {c}\n\"$@\"", ""),
    "string-split": ("", "s={q}\n$s", ""),
    "eval-of-variable": ("", "s={q}\neval \"$s\"", ""),
    "script-written-and-sourced": ("", "printf '%s\\n' {q} >x.sh\n. ./x.sh", ""),
    "alias-chain": ("", "alias b={q}\nalias c=b\nc", ""),
    "array-indexed-values": ("", "a=({ix})\n\"${{a[@]}}\"", ""),
    "array-element-assigned-after-decoy": ("", "a=(true {rest})\na[0]={w0}\n\"${{a[@]}}\"", ""),
    "associative-array-values": ("", "declare -A a=([k]={q})\n${{a[@]}}", ""),
    "array-read": ("", "read -ra a <<< {q}\n\"${{a[@]}}\"", ""),
    "array-env-path": ("", "a=(/usr/bin/env {c})\n\"${{a[@]}}\"", ""),
    "runner-prefix": ("", "timeout 5 {c}", ""),
    "runner-path": ("", "/usr/bin/env {c}", ""),
    "interpreter-path": ("", "/bin/bash -c {q}", ""),
    "element-assignment-prefix": ("", "a[0]=x {c}", ""),
    "array-elements-alone": ("", "{elements}\n\"${{a[@]}}\"", ""),
    "array-element-negative": ("", "a=(true {rest})\na[{neg}]={w0}\n\"${{a[@]}}\"", ""),
    "array-element-arithmetic": ("", "a=(true {rest})\na[1-1]={w0}\n\"${{a[@]}}\"", ""),
    "array-element-appended": ("", "a=('' {rest})\na[0]+={w0}\n\"${{a[@]}}\"", ""),
    "alias-compound-text": ("", "alias b='cd . && {c}'\nb", ""),
    "alias-after-reserved": ("", "alias b={q}\nif b; then :; fi", ""),
    "alias-outer-word": ("", "alias b='{c} \"$(printf inner)\"'\nb", ""),
    "alias-inner-word": ("", "alias b='printf %s \"$({c})\"'\nb", ""),
    "alias-inner-word-unused": ("", "alias b='printf %s \"$({c})\"'", ""),
    "alias-inner-word-literal": ("", "alias b=\"printf %s '\\$({c})'\"\nb", ""),
}
PATH_PREFIXES = (("usr/bin", "/usr/bin"), ("bin", "/bin"), ("usr/local/bin", "/usr/local/bin"),
                 ("usr//bin", "/usr//bin"), ("double-slash/usr/bin", "//usr/bin"),
                 ("scripts", "scripts"), ("out", "out"), ("./scripts", "./scripts"),
                 ("packages/x/scripts", "packages/x/scripts"))
# The first directory of each relative prefix, which each form's own directory links to its shims.
SHIM_TOPS = frozenset(prefix.lstrip("./").split("/", 1)[0] for _, prefix in PATH_PREFIXES if not prefix.startswith("/"))
PATH_NAMES = tuple(name for name in sorted(set(INTERPRETERS) | set(RUNNERS)) if name != ".") if "--read" not in sys.argv else ()
PATH_PAYLOADS = ("direct", "assignment-prefix", "array-in-body", "alias-in-body",
                 "array-element-assigned-after-decoy", "array-element-negative", "array-element-arithmetic",
                 "array-element-appended")
NONARITH_ID = re.compile(r"/nonarithmetic-[0-9]+-[0-9]+$")


def filled(before: str, wrap, body: str, after: str, client: str) -> str:
    """One generated source text, with the client placed in its payload."""
    words = client.split()
    split = shlex.split(client)
    def fill(text):
        return text.format(c=client, q=sq(client), w0=words[0], rest=" ".join(words[1:]),
                           ix=" ".join(f"[{n}]={w}" for n, w in enumerate(words)),
                           elements="\n".join(f"a[{n}]={shlex.quote(w)}" for n, w in enumerate(split)),
                           neg=-len(split))
    parts = [fill(before), wrap(fill(body)), fill(after)]
    return "\n".join(part for part in parts if part) + "\n"


def headed(reader: str, text: str) -> str:
    """Alias expansion and the library binding that the form needs."""
    return (ALIASES if "alias" in text else "") + (GUARD_SOURCE if reader == "stderr" else "") + text


def forms() -> dict:
    """{form id: {reader: the form's text, with that reader's client}}."""
    out = {}
    for context, wrap in CONTEXTS.items():
        for payload, (before, body, after) in PAYLOADS.items():
            if context.startswith("same-line") and "\n" in body:
                continue
            out[f"{context}/{payload}"] = {
                reader: headed(reader, filled(before, wrap, body, after, client))
                for reader, client in CLIENTS.items()
            }
    for (label, prefix), name, payload in itertools.product(PATH_PREFIXES, PATH_NAMES, PATH_PAYLOADS):
        before, body, after = PAYLOADS[payload]
        texts = {}
        for reader, raw_client in CLIENTS.items():
            if not prefix.startswith("/"):
                if reader != "release":
                    continue
                raw_client = "form-client"
            client = (f"{prefix}/{name} -c {sq(raw_client)}" if name in INTERPRETERS
                      else f"{prefix}/{name} {raw_client}")
            texts[reader] = headed(reader, filled(before, lambda x: x, body, after, client))
        out[f"path/{label}/{name}/{payload}"] = texts
    for context, wrap in CONTEXTS.items():
        for (opener_index, opener), (tail_index, tail) in itertools.product(enumerate(NONARITH_OPENERS), enumerate(NONARITH_TAILS)):
            out[f"{context}/nonarithmetic-{opener_index}-{tail_index}"] = {
                reader: headed(reader, opener + " " + tail + "\n" + wrap(client) + "\n")
                for reader, client in CLIENTS.items()
            }
    return out


def family(form: str) -> str:
    """The family whose fixed precision bound applies."""
    if form.startswith("path/"):
        return "path"
    return "nonarithmetic" if NONARITH_ID.search(form) else "base"


def outside_blocks(lines: list) -> list:
    """Lines outside every ci-log-guard.sh stop-commands block in one stream."""
    out, token = [], None
    for line in lines:
        if token is None and line.startswith("::stop-commands::"):
            token = line[len("::stop-commands::"):]
        elif token is not None and line == f"::{token}::":
            token = None
        elif token is None:
            out.append(line)
    return out


def stand_ins(root: Path) -> Path:
    """Recording clients and repository-path shims, shared by this run's isolated form directories.
    A client prints FIRST_LINE, then STDOUT_MARK on a line of its own, as a server reply of more
    than one line reaches its consumer (a consumer that echoes the value after text of its own,
    as an arithmetic error does, still puts the reply's second line at a line's start)."""
    bin_dir = root / "bin"
    bin_dir.mkdir()
    for word in {client.split()[1] if reader == "stderr" else client.split()[0]
                 for reader, client in CLIENTS.items()} | {"form-client"}:
        stand_in = bin_dir / word
        stand_in.write_text(f'#!/bin/sh\necho {word} >>"$FORM_RAN"\necho {FIRST_LINE}\necho {STDOUT_MARK}\n')
        stand_in.chmod(0o755)
    for _, prefix in PATH_PREFIXES:
        if prefix.startswith("/"):
            continue
        for name in PATH_NAMES:
            shim = root / "shims" / prefix / name
            shim.parent.mkdir(parents=True, exist_ok=True)
            shim.write_text('#!/bin/sh\nif [ "$1" = -c ]; then shift; exec sh -c "$1"; fi\nexec "$@"\n')
            shim.chmod(0o755)
    return bin_dir


def bash_runs(root: Path, bin_dir: Path, text: str, reader: str) -> bool | None:
    """Whether Bash reached the client, or (stderr) let its stdout out: a line of stdout, or of
    stderr outside a block, that starts with STDOUT_MARK, since the runner reads a workflow command
    only at a line's start. None means timed out."""
    with tempfile.TemporaryDirectory(dir=root) as work:
        for top in SHIM_TOPS:
            Path(work, top).symlink_to(root / "shims" / top)
        record = Path(work, "ran")
        Path(work, "form.sh").write_text(text)
        env = dict(os.environ, PATH=f"{bin_dir}:{os.environ['PATH']}", CI_LOG_GUARD=str(GUARD_LIBRARY),
                   FORM_RAN=str(record))
        # A timed-out substitution can leave children holding the output pipes. End its group,
        # reap it, and report UNKNOWN rather than counting that unfinished execution as retained.
        with subprocess.Popen(["bash", "form.sh"], cwd=work, env=env, stdin=subprocess.DEVNULL,
                              stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True,
                              start_new_session=True) as process:
            try:
                out, err = process.communicate(timeout=10)
            except subprocess.TimeoutExpired:
                try:
                    os.killpg(process.pid, signal.SIGKILL)
                except ProcessLookupError:
                    pass
                process.communicate()
                return None
        ran = record.is_file() and bool(record.read_text().split())
    if reader != "stderr":
        return ran
    return ran and any(line.startswith(STDOUT_MARK) for line in out.split("\n") + outside_blocks(err.split("\n")))


def allowed_cpus() -> int:
    """The number of CPUs in this process's affinity mask (sched_getaffinity, as go-cpu-runner.py's
    allowed_cpus reads it), or os.cpu_count() where the platform has no affinity call or the call
    fails. The affinity mask is the only bound read: a CFS quota below it is not."""
    try:
        return len(os.sched_getaffinity(0))
    except (AttributeError, OSError):
        return os.cpu_count() or 2


def runner_name(form: str) -> str | None:
    """The name of the runner a path form reaches its client through by an absolute prefix."""
    if not form.startswith("path/"):
        return None
    label, name, _ = form[len("path/"):].rsplit("/", 2)
    return name if dict(PATH_PREFIXES).get(label, "").startswith("/") else None


def row_runner(pattern: str) -> str | None:
    """The runner a path known-miss row names by its literal name segment (`path/*bin/unshare/*`)."""
    parts = pattern.split("/")
    return parts[-2] if parts[0] == "path" and len(parts) >= 4 and parts[-2] in PATH_NAMES else None


def probed_runners(generated: dict, rows: dict) -> dict:
    """{name: [runner path]} of each runner a path known-miss row names, at the absolute prefix
    of each selected form the row selects."""
    out = {}
    for pattern, _ in rows:
        name = row_runner(pattern)
        for form in generated:
            if name and runner_name(form) == name and fnmatch.fnmatchcase(form, pattern):
                label = form[len("path/"):].rsplit("/", 2)[0]
                out.setdefault(name, set()).add(f"{dict(PATH_PREFIXES)[label]}/{name}")
    return {name: sorted(paths) for name, paths in out.items()}


PROBE_SECONDS = 5


def probe(root: Path, bin_dir: Path, runner: str) -> tuple:
    """(exit status, stderr) of `<runner> true`, or `<runner> -c true` for an interpreter, the
    shape the path forms give it, in the environment bash_runs gives a form; the status is
    "timeout" past PROBE_SECONDS."""
    command = f"{runner} -c true" if runner.rsplit("/", 1)[1] in INTERPRETERS else f"{runner} true"
    env = dict(os.environ, PATH=f"{bin_dir}:{os.environ['PATH']}", CI_LOG_GUARD=str(GUARD_LIBRARY),
               FORM_RAN=str(root / "probe-ran"))
    with subprocess.Popen(["bash", "-c", command], cwd=root, env=env, stdin=subprocess.DEVNULL,
                          stdout=subprocess.DEVNULL, stderr=subprocess.PIPE, text=True,
                          start_new_session=True) as process:
        try:
            _, err = process.communicate(timeout=PROBE_SECONDS)
        except subprocess.TimeoutExpired:
            try:
                os.killpg(process.pid, signal.SIGKILL)
            except ProcessLookupError:
                pass
            _, err = process.communicate()
            return "timeout", err
    return process.returncode, err


def unavailable_runners(probes: dict, ran: dict) -> tuple:
    """(unavailable, ran_anyway) from probes, {name: {runner path: (status, stderr)}}, and run_all's
    `ran`. A runner is unavailable, {name: its probes}, when none of its probes exited 0 and Bash
    ran none of its forms. One none of whose probes exited 0 but some of whose forms Bash ran is
    available, as observed, and counted in ran_anyway, {name: how many of its forms Bash ran}."""
    unavailable, ran_anyway = {}, {}
    for name, results in probes.items():
        if any(status == 0 for status, _ in results.values()):
            continue
        count = sum(any(verdicts.values()) for form, verdicts in ran.items() if runner_name(form) == name)
        if count:
            ran_anyway[name] = count
        else:
            unavailable[name] = results
    return unavailable, ran_anyway


def probe_report(results: dict, whole: bool = False) -> str:
    """Each runner path's probe status and stderr (its first line, unless `whole`)."""
    def described(status, err):
        err = err.strip()
        text = err.replace("\n", "\\n") if whole else err.split("\n", 1)[0]
        return f"probe {'timed out' if status == 'timeout' else f'exit {status}'}: {text or '(no stderr)'}"
    return "; ".join(f"{path}: {described(status, err)}" for path, (status, err) in results.items())


def run_all(generated: dict, runners: dict) -> tuple:
    """(ran, probes): each form run in parallel, one Bash per CPU the process may run on
    (allowed_cpus), after each runner path of `runners` ({name: [runner path]}) is probed."""
    with tempfile.TemporaryDirectory() as scratch:
        root = Path(scratch)
        bin_dir = stand_ins(root)
        probes = {name: {path: probe(root, bin_dir, path) for path in paths} for name, paths in runners.items()}
        jobs = [(form, reader, text) for form, texts in generated.items() for reader, text in texts.items()]
        with concurrent.futures.ThreadPoolExecutor(max_workers=allowed_cpus()) as pool:
            verdicts = pool.map(lambda job: bash_runs(root, bin_dir, job[2], job[1]), jobs)
            ran = {}
            for (form, reader, _), runs in zip(jobs, verdicts):
                ran.setdefault(form, {})[reader] = runs
    return ran, probes


def read_with(directory: Path, texts: dict) -> dict:
    """Load one tree in its own process so its checker imports only that tree's shell reader."""
    result = subprocess.run([sys.executable, __file__, "--read", str(directory.resolve())], input=json.dumps(texts),
                            capture_output=True, text=True, env=dict(os.environ, PYTHONDONTWRITEBYTECODE="1"))
    if result.returncode != 0:
        raise RuntimeError(f"reading with {directory} failed:\n{result.stderr}")
    return json.loads(result.stdout)


def check_body(script: Path, stop: str) -> dict:
    """Load the checker's Python definitions, stopping before it starts reading repository files."""
    source = script.read_text()
    body = source[source.index("<<'PY'\n") + len("<<'PY'\n"):source.rindex("\nPY")]
    if stop not in body:
        raise RuntimeError(f"{script} holds no line {stop.strip()!r} to stop its body before")
    names = {}
    exec(compile(body[:body.index(stop)], str(script), "exec"), names)
    return names


def read_here(directory: str) -> None:
    """Use the native APIs of each reader present in the selected scripts directory."""
    selected = Path(directory).resolve()
    if not selected.is_dir():
        raise RuntimeError(f"{selected} is not a materialized scripts directory")
    sys.path = [str(selected)] + [entry for entry in sys.path if Path(entry or ".").resolve() not in (HERE, selected)]
    for module in ("shell_commands", "shell_pairs", "workflow_paths"):
        sys.modules.pop(module, None)
    import shell_commands

    guard_script = selected / "check-log-guard.sh"
    release_script = selected / "check-release-credentials.sh"
    sys.argv = ["check-log-guard", "check"]
    guard = check_body(guard_script, "\nfiles = sorted(") if guard_script.is_file() else None
    release = check_body(release_script, "\nloaded: dict[Path") if release_script.is_file() else None
    if guard is None and release is None:
        raise RuntimeError(f"{selected} holds no supported checker")
    takes_every_body = "every_body" in inspect.signature(shell_commands.commands_of).parameters
    out = {}
    for form, texts in json.load(sys.stdin).items():
        verdicts = {}
        if release is not None and "release" in texts:
            text = texts["release"]
            found = shell_commands.commands_of(text, every_body=True) if takes_every_body else shell_commands.commands_of(text)
            verdicts["release"] = any(words and release["dependency_command"](words) for words in found)
        if guard is not None and "guard" in texts:
            verdicts["guard"] = any(not routed and guard["client_of"](guard["run_commands"](words)) == "curl"
                                    for routed, words in guard["commands"](texts["guard"]))
        if guard is not None and "stderr" in texts:
            # headed() sources the real library: it defines local helpers but exports none.
            # The scanner's default local=True/exported=False matches that binding contract;
            # do not invent inherited exports that would make fresh-shell forms false positives.
            verdicts["stderr"] = bool(guard["loose_stderr_guards"](texts["stderr"]))
        out[form] = verdicts
    print(json.dumps(out))


def listed_misses() -> tuple:
    """Known-miss rows keyed by (form-id pattern, reader), and malformed/duplicate row problems."""
    rows, problems = {}, []
    text = MISSES.read_text()
    for number, line in enumerate(text.split("\n"), 1):
        if not line.strip() or line.startswith("#"):
            continue
        fields = line.split("\t")
        if len(fields) != 3 or not fields[2].strip() or fields[1] not in CLIENTS:
            problems.append(f"{MISSES.name}:{number}: not a form id, release, guard or stderr, and a reason, tab-separated")
            continue
        key = (fields[0], fields[1])
        if key in rows:
            problems.append(f"{MISSES.name}:{number}: {key[0]} ({key[1]}) is row {rows[key]}'s pattern and reader again")
            continue
        rows[key] = number
    return rows, problems


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--base", type=Path)
    parser.add_argument("--only")
    parser.add_argument("--list", action="store_true")
    parser.add_argument("--read", type=Path, help=argparse.SUPPRESS)
    args = parser.parse_args()
    if args.read is not None:
        read_here(str(args.read))
        return 0
    if args.base is not None and args.base.resolve() == HERE:
        raise RuntimeError("--base names the head scripts directory, not a materialized merge base")
    generated = {form: texts for form, texts in forms().items() if args.only is None or fnmatch.fnmatchcase(form, args.only)}
    if not generated:
        raise RuntimeError(f"no form id matches {args.only}")
    rows, problems = listed_misses()
    ran, probes = run_all(generated, probed_runners(generated, rows))
    unavailable, ran_anyway = unavailable_runners(probes, ran)
    inapplicable = {key: number for key, number in rows.items() if row_runner(key[0]) in unavailable}
    head = read_with(HERE, generated)
    based = read_with(args.base, generated) if args.base else None
    regressions, missed, both, unknown = [], [], [], []
    over = {name: [] for name in OVER_READ_LIMITS}
    used = set()
    for form, texts in generated.items():
        for reader in texts:
            runs, finds = ran[form][reader], head[form].get(reader)
            if runs is None or finds is None:
                unknown.append((form, reader))
                continue
            if reader == "stderr" and finds and not runs:
                over[family(form)].append(form)
            if not runs or finds:
                continue
            row = next((key for key in rows if key[1] == reader and fnmatch.fnmatchcase(form, key[0])), None)
            if row and row not in inapplicable:
                used.add(row)
            base_finds = based[form].get(reader) if based else None
            if base_finds:
                regressions.append((form, reader))
            else:
                both.append((form, reader))
            if not row:
                missed.append((form, reader))
    if args.only is None:
        problems += [f"{MISSES.name}:{number}: {pattern} ({reader}) names no form Bash runs and this tree's reader misses: remove the row"
                     for (pattern, reader), number in sorted(rows.items(), key=lambda row: row[1])
                     if (pattern, reader) not in used and (pattern, reader) not in inapplicable]
        problems += [f"PRECISION {name}: {len(over[name])} over-reads exceed the unchanged bound {limit}"
                     for name, limit in OVER_READ_LIMITS.items() if len(over[name]) > limit]
    if args.list:
        for form, texts in generated.items():
            for reader in texts:
                if ran[form][reader]:
                    base_result = ("finds" if based[form][reader] else "misses") if based and reader in based[form] else "absent"
                    print(f"{form}\t{reader}\tthis tree {'finds' if head[form].get(reader) else 'MISSES'}"
                          + (f"\tbase {base_result}" if based else ""))
    for form, reader in unknown:
        print(f"UNKNOWN {form} ({reader}): Bash timed out or the head supplied no reader verdict")
    for form, reader in regressions:
        print(f"REGRESSION {form} ({reader}): Bash runs the client and the base's reader finds it; this tree's does not")
    for form, reader in missed:
        print(f"UNLISTED {form} ({reader}): Bash runs the client and this tree's reader misses it, and {MISSES.name} does not list it")
    for problem in problems:
        print(problem)
    for (pattern, reader), number in sorted(inapplicable.items(), key=lambda row: row[1]):
        name = row_runner(pattern)
        print(f"{MISSES.name}:{number}: {pattern} ({reader}) is not applicable on this host: Bash ran none of "
              f"{name}'s forms and every probe of it failed: {probe_report(unavailable[name], whole=True)}")
    if args.list:
        for name, forms_over in over.items():
            for form in forms_over:
                print(f"OVER {form} (stderr, {name}): this tree's reader names a loose call where Bash did not expose the client's stdout")
    ran_counts = {reader: sum(ran[form].get(reader) is True for form in generated) for reader in CLIENTS}
    print("shell_reader_forms: unavailable runners: "
          + (", ".join(f"{name} ({probe_report(results)})" for name, results in sorted(unavailable.items())) or "none")
          + "".join(f"; {name}: probe failed but Bash ran {count} forms" for name, count in sorted(ran_anyway.items())))
    if based is not None:
        available = sorted({reader for verdicts in based.values() for reader in verdicts})
        print(f"shell_reader_forms: base {args.base} provides {', '.join(available)}; absent readers are not compared")
    print(f"shell_reader_forms: {len(generated)} forms, {sum(len(texts) for texts in generated.values())} texts for "
          f"{len(CLIENTS)} readers; Bash runs the client in {ran_counts['release']} (release), {ran_counts['guard']} (guard) and "
          f"{ran_counts['stderr']} (stderr, the client's stdout outside a block); {len(regressions)} regression(s)"
          + (f" against {args.base}" if args.base else "") + f"; {len(both)} missed without a positive base verdict, "
          f"{len(missed)} of them unlisted; {len(unknown)} unknown; the stderr reader names a loose call where Bash "
          f"did not expose the client's stdout, by family: base {len(over['base'])}, nonarithmetic {len(over['nonarithmetic'])}, "
          f"path {len(over['path'])} (--list names them)")
    # An observed failure decides the run even beside a form no run or reader answered; only a run
    # whose sole problems are UNKNOWN forms exits 2.
    return 1 if regressions or missed or problems else 2 if unknown else 0


if __name__ == "__main__":
    # Exit 1 is reserved for an observed behavioral failure. An internal crash of the generator or a
    # reader answers nothing about the forms, so it is UNKNOWN (2), like a timeout or a missing file.
    try:
        sys.exit(main())
    except Exception as error:
        print(f"UNKNOWN shell_reader_forms: {type(error).__name__}: {error}", file=sys.stderr)
        sys.exit(2)
