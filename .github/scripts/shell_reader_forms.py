#!/usr/bin/env python3
"""Generated shell forms, run under bash and read by this repository's three readers of shell.

The readers are check-release-credentials.sh's (shell_commands.commands_of with `every_body`, each
command judged by that check's own dependency_command: read more than bash runs, never less),
check-log-guard.sh's reader of a step's network clients (a client outside
.github/scripts/ci-log-guard.sh), and check-log-guard.sh's reader of loose ci_log_guard_stderr
calls (a call whose stdout reaches the log outside a block). The forms come in three families:
  - context × payload. A context wraps a body of shell: a trap that fires and one that never does,
    `bash -c`, `sh -c`, eval (single- and double-quoted, and an eval inside an eval), a subshell, a
    brace group, a called, an uncalled and a `local` function, `if true` and `if false`, a case
    pattern and a case item, `((…))`, `$(…)`, `<(…)`, a here-document or a pipe that a shell reads;
    or it puts a derailer before the body, at the top level or in a `bash -c` script: text that a
    reader can miscount (a `#` after the `)` of a nested substitution or the `))` of an arithmetic
    expansion, after an operator, inside a word). A payload is the client in one of the ways a
    script reaches a command: written directly, behind a prefix assignment, a keyword, a runner or
    a path to env or a shell, inside a non-arithmetic `$((`, in an array assigned and expanded in
    the body or after it, an array a decoy assignment might shadow, an array appended to or
    element-assigned after a decoy, an array written with indexes, an associative array, an array
    `read -ra` fills, and an alias defined and used in the body or after it, chained, quoted or
    shadowed by a decoy;
  - the path family (`path/<prefix>/<name>/<payload>`): a runner or an interpreter of
    shell_commands' RUNNERS and INTERPRETERS reached by a path, under each prefix of PATH_PREFIXES,
    crossed with the few PATH_PAYLOADS that place the command word differently. A system prefix
    (/usr/bin, /bin, /usr/local/bin, and two spellings of /usr/bin with a repeated slash) is one the
    readers unwrap; a repository prefix (scripts, out, ./scripts, packages/x/scripts) names a
    script of this repository that the release check must name, so only the release reader's text
    is built for it: the other two readers' clients have no repository form;
  - the non-arithmetic family (`<context>/nonarithmetic-<opener>-<tail>`): a `$((` that is not
    arithmetic, which takes quotes but never a comment, before the client, in every context.
The client is `bunx evil-package` for the release reader, `curl -sS https://example.com/x` for the
log guard, and `ci_log_guard_stderr curl …` for the stderr reader, whose forms source the guard.
For every form, three facts: whether bash runs the client (a recording stand-in on PATH; for the
stderr reader, whether the client's stdout reaches the log outside a block), whether this tree's
reader finds it, and, given --base, whether that tree's reader does. It also counts, for each
family, the forms in which the stderr reader names a loose call where bash keeps the stdout in:
that reader reads by the line and knows no control flow, so it over-reads some, and
check-log-guard.test.sh bounds each family's count.

It fails on:
  - a regression: a form bash runs, the base's reader finds, and this tree's reader does not;
  - a form bash runs that this tree's reader misses and no row of .github/shell-reader-misses.tsv
    (a pattern of form ids, a reader, and the reason it is a known limit) matches; and
  - with no --only, a row of that list that matches no such form.
A later reviewer extends CONTEXTS, DERAILERS, PAYLOADS, PATH_PREFIXES, PATH_PAYLOADS,
NONARITH_OPENERS or NONARITH_TAILS rather than planting forms by hand.

  python3 .github/scripts/shell_reader_forms.py [--base DIR] [--only GLOB] [--list]
    --base DIR   a directory holding another tree's shell_commands.py (and check-log-guard.sh and
                 check-release-credentials.sh), such as main's, to count regressions against
    --only GLOB  generate only the forms whose id matches the fnmatch pattern GLOB (a control's few)
    --list       print every form bash runs and the readers' verdicts
check-log-guard.test.sh runs it with no base, and its controls with --only.
"""
import concurrent.futures
import fnmatch
import itertools
import json
import os
import re
import shlex
import subprocess
import sys
import tempfile
from pathlib import Path
# INTERPRETERS and RUNNERS name the main process's own reader, for the path family. They are
# imported only when this is not the --read child: that child must import the BASE tree's
# shell_commands (read_here inserts its directory first and clears any cached module), so importing
# shell_commands here would cache this tree's and make --base compare the head with itself.
if "--read" not in sys.argv:
    from shell_commands import INTERPRETERS, RUNNERS

HERE = Path(__file__).resolve().parent
MISSES = HERE.parent / "shell-reader-misses.tsv"
CLIENTS = {"release": "bunx evil-package", "guard": "curl -sS https://example.com/x",
           "stderr": "ci_log_guard_stderr curl -sS https://example.com/x"}
# A form that defines an alias turns alias expansion on, as a step must; the others leave the
# word `alias` out of their text, so a reader that reads arrays only where the text says `alias`,
# `=(` or `]=` misses some of them.
ALIASES = "shopt -s expand_aliases\n"
# The stderr reader's forms source the guard, so ci_log_guard_stderr is the library's.
GUARD_SOURCE = '. "$CI_LOG_GUARD"\n'
GUARD_LIBRARY = HERE / "ci-log-guard.sh"
# The stand-in client's line on stdout, which reaches the log outside a block when the stderr
# reader's call leaks it.
STDOUT_MARK = "CLIENT-STDOUT-LINE"


def sq(text: str) -> str:
    """`text` as one single-quoted shell word."""
    return "'" + text.replace("'", "'\\''") + "'"


def dq(text: str) -> str:
    """`text` as one double-quoted shell word that expands to itself."""
    return '"' + "".join("\\" + c if c in '"$`\\' else c for c in text) + '"'


# Each context wraps a body, `x`, which may span lines.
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
# Text a reader can miscount, before a body that runs the client.
DERAILERS = {
    "hash-after-nested-substitution": 'case x in "$(echo $(echo y)#)") : ;; esac',
    "hash-after-process-substitution": 'case x in "$(cat <(echo a)#)") : ;; esac',
    "hash-after-operator": 'case x in "$(echo y ;# )\n)") : ;; esac',
    "hash-inside-word": 'x=$(echo a#b)',
    "hash-after-subshell": 'x=$( (echo a)#c\n)',
    "hash-at-word-start": 'case x in "$(: # )\n)") : ;; esac',
    # `$((1))#` is one word to bash: the `#` after an arithmetic expansion's `))` continues it.
    "hash-after-arithmetic": 'case x in "$(echo $((1))#)") : ;; esac',
    "hash-after-spaced-arithmetic": 'case x in "$(echo $(( 1 ))#)") : ;; esac',
}
for name, text in list(DERAILERS.items()):
    CONTEXTS["after-" + name] = (lambda t: lambda x: t + "\n" + x)(text)
    # The same derailer and body inside a shell's `-c` script.
    CONTEXTS["bash-c-after-" + name] = (lambda t: lambda x: "bash -c " + sq(t + "\n" + x))(text)
# The same-line forms take a one-line body. The brace forms put the body in a group whose stdout
# goes to /dev/null, after a word that ends in a substitution's `)` and a `}` or `{` that
# continues the word (`$(echo a)}` is the word `a}`), so the group still holds the body.
CONTEXTS["same-line-hash-after-nested-substitution"] = lambda x: 'case x in "$(echo $(echo y)#b)") : ;; esac; ' + x
CONTEXTS["same-line-hash-after-arithmetic"] = lambda x: 'case x in "$(echo $((1))#b)") : ;; esac; ' + x
CONTEXTS["same-line-brace-after-substitution"] = lambda x: "{ x=$(echo a)}; " + x + "; } >/dev/null"
CONTEXTS["same-line-brace-after-process-substitution"] = lambda x: "{ x=<(echo a)}; " + x + "; } >/dev/null"
CONTEXTS["same-line-group-redirected"] = lambda x: "{ " + x + "; } >/dev/null"
# A `#` just after a substitution's `)` continues the word, so the redirect after it is the body's.
CONTEXTS["same-line-hash-after-substitution-before-redirect"] = lambda x: x + " $(echo a)#b >/dev/null"
# A `$((` that is not arithmetic still takes quotes, but never comments. Each opener is crossed
# with each tail and with every context above, so a later scanner change cannot cover only the
# planted case. Each tail opens the quote whose next line a reader must keep reading after.
NONARITH_OPENERS = (": $(( $((echo 1)", "(( $((echo 1)", "x=$(( $((echo 1)")
NONARITH_TAILS = ("# '\n) ' ) ))", '# "\n) " ) ))')


# Each payload: (text before the context, the body the context wraps, text after it). {c} is the
# client, {q} the client as one quoted word, {w0} its first word, {rest} the words after it, {ix}
# its words as an indexed array's `[n]=word` values, {elements} its words as one `a[n]=word`
# assignment a line, and {neg} the negative index of the first element of an array of `true` and
# {rest}, counted in the words the shell splits the client into.
PAYLOADS = {
    "direct": ("", "{c}", ""),
    "stdout-redirected": ("", "{c} >/dev/null", ""),
    "stdout-captured": ("", "v=$({c})", ""),
    "assignment-prefix": ("", "FOO=1 {c}", ""),
    "bang": ("", "! {c}", ""),
    "brace-group": ("", "{{ {c}; }}", ""),
    "if-condition": ("", "if {c}; then :; fi", ""),
    # A `$((` that opens a subshell, not arithmetic: the client after the subshell inside it, after
    # its close with a `#` that continues the word, and inside it where bash reads only
    # substitutions: arithmetic, a case pattern, an unquoted here-document's body. A reader that
    # drops the character before the close reads `$((cd web) && make)` as `mak`. {c} ends in an
    # argument, so only the client's command word alone ({w0}) at the close shows that cut.
    "nonarithmetic-subshell-then-client": ("", "out=$((cd .) && {c})", ""),
    "nonarithmetic-subshell-then-command-word": ("", "out=$((cd .) && {w0})", ""),
    "nonarithmetic-hash-after-close": ("", ": $((echo a) )#b; {c}", ""),
    "nonarithmetic-in-arithmetic": ("", ": $(( $(({c}) ) ))", ""),
    "nonarithmetic-in-case-pattern": ("", "case x in \"$(({c}) )\") : ;; esac", ""),
    "nonarithmetic-in-unquoted-heredoc": ("", "cat <<EOF >/dev/null\n$(({c}) )\nEOF", ""),
    "array-in-body": ("", "a=({c})\n\"${{a[@]}}\"", ""),
    "array-used-after": ("", "a=({c})", "\"${{a[@]}}\""),
    "array-shadowed-by-decoy": ("a=({c})", "a=(true)", "\"${{a[@]}}\""),
    "array-appended-after-decoy": ("", "a=(true)", "a+=({c})\n\"${{a[@]}}\""),
    "declared-array": ("", "declare -a a=({c})\n\"${{a[@]}}\"", ""),
    "alias-in-body": ("", "alias b={q}\nb", ""),
    "alias-used-after": ("", "alias b={q}", "b"),
    "alias-shadowed-by-decoy": ("alias b={q}", "alias b=true", "b"),
    # An alias's text is read again as shell, so its quotes and escapes come off.
    "alias-quoted-word": ("", "alias b=\"'{w0}' {rest}\"\nb", ""),
    "alias-escaped-word": ("", "alias b='\\{w0} {rest}'\nb", ""),
    # Command words a shell builds from values the text holds elsewhere.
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
    # A runner or an interpreter, by name or by path, before the client.
    "runner-prefix": ("", "timeout 5 {c}", ""),
    "runner-path": ("", "/usr/bin/env {c}", ""),
    "interpreter-path": ("", "/bin/bash -c {q}", ""),
    "element-assignment-prefix": ("", "a[0]=x {c}", ""),
    # Element assignments that set the client as the array's first element. The plain index is
    # read into the array's values; the negative, arithmetic and appended ones are read under
    # every_body as a command of their own value, and are known limits of the readers that miss
    # them in shell-reader-misses.tsv. Each sets the element bash runs first.
    "array-elements-alone": ("", "{elements}\n\"${{a[@]}}\"", ""),
    "array-element-negative": ("", "a=(true {rest})\na[{neg}]={w0}\n\"${{a[@]}}\"", ""),
    "array-element-arithmetic": ("", "a=(true {rest})\na[1-1]={w0}\n\"${{a[@]}}\"", ""),
    "array-element-appended": ("", "a=('' {rest})\na[0]+={w0}\n\"${{a[@]}}\"", ""),
    # The alias reader names simple, command-position aliases only. The other bash forms are
    # known limits in shell-reader-misses.tsv.
    "alias-compound-text": ("", "alias b='cd . && {c}'\nb", ""),
    "alias-after-reserved": ("", "alias b={q}\nif b; then :; fi", ""),
}
# The path family: (the id's part, the prefix). The system prefixes are the only paths the readers
# may unwrap, a repeated slash among them (the kernel reads `//usr/bin/env` as /usr/bin/env); the
# repository prefixes must stay scripts the release check names.
PATH_PREFIXES = (("usr/bin", "/usr/bin"), ("bin", "/bin"), ("usr/local/bin", "/usr/local/bin"),
                 ("usr//bin", "/usr//bin"), ("double-slash/usr/bin", "//usr/bin"),
                 ("scripts", "scripts"), ("out", "out"), ("./scripts", "./scripts"),
                 ("packages/x/scripts", "packages/x/scripts"))
PATH_NAMES = tuple(name for name in sorted(set(INTERPRETERS) | set(RUNNERS)) if name != ".") if "--read" not in sys.argv else ()
# The payloads that put the path's command word in a place of its own: written, behind an
# assignment, in an array, in an alias, and as an element an assignment sets.
PATH_PAYLOADS = ("direct", "assignment-prefix", "array-in-body", "alias-in-body",
                 "array-element-assigned-after-decoy", "array-element-negative", "array-element-arithmetic",
                 "array-element-appended")


def filled(before: str, wrap, body: str, after: str, client: str) -> str:
    """One generated source text, with the client placed in its payload."""
    words = client.split()
    split = shlex.split(client)
    fill = lambda s: s.format(c=client, q=sq(client), w0=words[0], rest=" ".join(words[1:]),
                              ix=" ".join(f"[{n}]={w}" for n, w in enumerate(words)),
                              elements="\n".join(f"a[{n}]={shlex.quote(w)}" for n, w in enumerate(split)),
                              neg=-len(split))
    parts = [fill(before), wrap(fill(body)), fill(after)]
    return "\n".join(p for p in parts if p) + "\n"


def headed(reader: str, text: str) -> str:
    """The form's text with what it needs first: alias expansion where it defines an alias, and
    the guard where the stderr reader's client calls it."""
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
                # A benign command behind a repository script: the check must refuse the script
                # path itself, not shed `scripts/env` and pass the command behind it.
                raw_client = "form-client"
            client = (f"{prefix}/{name} -c {sq(raw_client)}" if name in INTERPRETERS
                      else f"{prefix}/{name} {raw_client}")
            texts[reader] = headed(reader, filled(before, lambda x: x, body, after, client))
        out[f"path/{label}/{name}/{payload}"] = texts
    for context, wrap in CONTEXTS.items():
        for (o, opener), (t, tail) in itertools.product(enumerate(NONARITH_OPENERS), enumerate(NONARITH_TAILS)):
            out[f"{context}/nonarithmetic-{o}-{t}"] = {
                reader: headed(reader, opener + " " + tail + "\n" + wrap(client) + "\n")
                for reader, client in CLIENTS.items()
            }
    return out


def family(form: str) -> str:
    """The family a form id belongs to: path, nonarithmetic, or base (context × payload)."""
    if form.startswith("path/"):
        return "path"
    return "nonarithmetic" if NONARITH_ID.search(form) else "base"


# The last part of a non-arithmetic family's id; a payload's name (`nonarithmetic-in-arithmetic`)
# is no opener and tail.
NONARITH_ID = re.compile(r"/nonarithmetic-[0-9]+-[0-9]+$")


def outside_blocks(lines: list) -> list:
    """The lines of one stream that stand outside every ci-log-guard.sh stop-commands block."""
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
    """Writes, once a run, the stand-ins every form runs under `root`: bin/, each client and
    form-client, which note their name in the file FORM_RAN names and print STDOUT_MARK; and, for
    each repository prefix, a shim of each of PATH_NAMES that runs its argument (`-c STRING` as
    sh -c), so bash runs the repository script a reader must not unwrap as a script. Returns bin/."""
    bin_dir = root / "bin"
    bin_dir.mkdir()
    for word in {client.split()[1] if reader == "stderr" else client.split()[0]
                 for reader, client in CLIENTS.items()} | {"form-client"}:
        stand_in = bin_dir / word
        stand_in.write_text(f'#!/bin/sh\necho {word} >>"$FORM_RAN"\necho {STDOUT_MARK}\n')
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


def bash_runs(root: Path, bin_dir: Path, text: str, reader: str) -> bool:
    """Whether bash runs the reader's client when it runs `text` as a script, in a directory of its
    own whose repository prefixes link to the run's shims: for the stderr reader, whether the
    client's stdout reaches the log outside a block (on the step's stdout, or on its stderr outside
    every block), which is what a loose ci_log_guard_stderr call lets out."""
    with tempfile.TemporaryDirectory(dir=root) as work:
        for top in {prefix.lstrip("./").split("/", 1)[0] for _, prefix in PATH_PREFIXES if not prefix.startswith("/")}:
            Path(work, top).symlink_to(root / "shims" / top)
        record = Path(work, "ran")
        Path(work, "form.sh").write_text(text)
        env = dict(os.environ, PATH=f"{bin_dir}:{os.environ['PATH']}", CI_LOG_GUARD=str(GUARD_LIBRARY),
                   FORM_RAN=str(record))
        try:
            done = subprocess.run(["bash", "form.sh"], cwd=work, env=env, stdin=subprocess.DEVNULL,
                                  capture_output=True, text=True, timeout=10)
            out, err = done.stdout, done.stderr
        except subprocess.TimeoutExpired:
            out = err = ""
        ran = record.is_file() and bool(record.read_text().split())
    if reader != "stderr":
        return ran
    return ran and (STDOUT_MARK in out.split("\n") or STDOUT_MARK in outside_blocks(err.split("\n")))


def run_all(generated: dict) -> dict:
    """{form id: {reader: bash_runs}}, the forms run in parallel, one bash a CPU."""
    with tempfile.TemporaryDirectory() as scratch:
        root = Path(scratch)
        bin_dir = stand_ins(root)
        jobs = [(form, reader, text) for form, texts in generated.items() for reader, text in texts.items()]
        with concurrent.futures.ThreadPoolExecutor(max_workers=os.cpu_count() or 2) as pool:
            verdicts = pool.map(lambda job: bash_runs(root, bin_dir, job[2], job[1]), jobs)
            ran = {}
            for (form, reader, _), runs in zip(jobs, verdicts):
                ran.setdefault(form, {})[reader] = runs
    return ran


def read_with(directory: Path, texts: dict) -> dict:
    """{form id: {reader: whether the readers of `directory` find the client}}, read in a process
    of its own, so each tree's shell_commands is the one its check imports."""
    result = subprocess.run([sys.executable, __file__, "--read", str(directory)], input=json.dumps(texts),
                            capture_output=True, text=True, env=dict(os.environ, PYTHONDONTWRITEBYTECODE="1"))
    if result.returncode != 0:
        sys.exit(f"shell_reader_forms: reading with {directory} failed:\n{result.stderr}")
    return json.loads(result.stdout)


def check_body(script: Path, stop: str) -> dict:
    """The names a check's Python body defines before `stop`, its first line of work, run as
    the check runs them: the body of the script's `<<'PY'` here-document."""
    source = script.read_text()
    body = source[source.index("<<'PY'\n") + len("<<'PY'\n"):source.rindex("\nPY")]
    if stop not in body:
        sys.exit(f"shell_reader_forms: {script} holds no line {stop.strip()!r} to stop its body before")
    names = {}
    exec(compile(body[:body.index(stop)], str(script), "exec"), names)
    return names


def read_here(directory: str) -> None:
    """The --read mode: reads {id: {reader: text}} on stdin, prints {id: {reader: found}}. The
    release verdict is the release check's own: whether its dependency_command names any command
    shell_commands reads in the text."""
    sys.path.insert(0, directory)
    # Import the reader of `directory`, never a copy this process cached: --base relies on it.
    for module in ("shell_commands", "shell_pairs"):
        sys.modules.pop(module, None)
    import shell_commands
    guard = None
    script = Path(directory, "check-log-guard.sh")
    if script.is_file():
        sys.argv = ["check-log-guard", "check"]
        guard = check_body(script, "\nfiles = sorted(")
    release = check_body(Path(directory, "check-release-credentials.sh"), "\nloaded: dict[Path")
    takes_every_body = "every_body" in shell_commands.commands_of.__code__.co_varnames
    out = {}
    for form, texts in json.load(sys.stdin).items():
        verdicts = {}
        if "release" in texts:
            text = texts["release"]
            found = shell_commands.commands_of(text, every_body=True) if takes_every_body else shell_commands.commands_of(text)
            verdicts["release"] = any(words and release["dependency_command"](words) for words in found)
        if guard is not None and "guard" in texts:
            commands = guard["commands"](texts["guard"])
            verdicts["guard"] = any(not routed and guard["network_client"](words) == "curl" for routed, words in commands)
        if guard is not None and "stderr" in texts:
            # The third reader: a ci_log_guard_stderr call whose stdout reaches the log, read as
            # check-log-guard.sh's read() reads a text.
            stderr_text = guard["EXPRESSION"].sub("EXPR", texts["stderr"])
            verdicts["stderr"] = bool(guard["loose_stderr_guards"](guard["without_heredocs"](stderr_text)))
        out[form] = verdicts
    print(json.dumps(out))


def listed_misses() -> tuple:
    """({(form id pattern, reader): its row's number} of .github/shell-reader-misses.tsv, its
    problems). A pattern is an fnmatch pattern of form ids (`*/variable-word`). A row whose pattern
    and reader an earlier row holds is a problem, and only the first is kept."""
    rows, problems = {}, []
    try:
        text = MISSES.read_text()
    except FileNotFoundError:
        return rows, problems
    for number, line in enumerate(text.split("\n"), 1):
        if not line.strip() or line.startswith("#"):
            continue
        fields = line.split("\t")
        if len(fields) != 3 or not fields[2].strip() or fields[1] not in CLIENTS:
            problems.append(f"{MISSES.name}:{number}: not a form id, release, guard or stderr, and a reason, tab-separated")
            continue
        key = (fields[0], fields[1])
        if key in rows:
            problems.append(f"{MISSES.name}:{number}: {key[0]} ({key[1]}) is row {rows[key]}'s pattern and reader "
                            f"again: each has one row and one reason, so remove one of the two")
            continue
        rows[key] = number
    return rows, problems


def main() -> int:
    args = sys.argv[1:]
    if args[:1] == ["--read"]:
        read_here(args[1])
        return 0
    base = Path(args[args.index("--base") + 1]) if "--base" in args else None
    only = args[args.index("--only") + 1] if "--only" in args else None
    generated = {form: texts for form, texts in forms().items() if only is None or fnmatch.fnmatchcase(form, only)}
    if not generated:
        print(f"shell_reader_forms: no form id matches {only}")
        return 1
    ran = run_all(generated)
    head = read_with(HERE, generated)
    based = read_with(base, generated) if base else None
    rows, problems = listed_misses()
    regressions, missed, both = [], [], []
    over = {"base": [], "nonarithmetic": [], "path": []}
    used = set()
    for form, texts in generated.items():
        for reader in texts:
            runs, finds = ran[form][reader], head[form].get(reader)
            if reader == "stderr" and finds and not runs:
                over[family(form)].append(form)
            if not runs or finds:
                continue
            row = next((key for key in rows if key[1] == reader and fnmatch.fnmatchcase(form, key[0])), None)
            if row:
                used.add(row)
            base_finds = based[form].get(reader) if based else None
            if base_finds:
                regressions.append((form, reader))
            else:
                both.append((form, reader))
            if not row:
                missed.append((form, reader))
    if only is None:
        problems += [f"{MISSES.name}:{number}: {pattern} ({reader}) names no form bash runs and this tree's reader "
                     f"misses: remove the row" for (pattern, reader), number in sorted(rows.items(), key=lambda r: r[1])
                     if (pattern, reader) not in used]
    if "--list" in args:
        for form, texts in generated.items():
            for reader in texts:
                if ran[form][reader]:
                    print(f"{form}\t{reader}\tthis tree {'finds' if head[form].get(reader) else 'MISSES'}"
                          + (f"\tbase {'finds' if based[form].get(reader) else 'misses'}" if based and reader in based[form] else ""))
    runs = {reader: sum(texts.get(reader) is not None and ran[form][reader] for form, texts in generated.items())
            for reader in CLIENTS}
    for form, reader in regressions:
        print(f"REGRESSION {form} ({reader}): bash runs the client and the base's reader finds it; this tree's does not")
    for form, reader in missed:
        print(f"UNLISTED {form} ({reader}): bash runs the client and this tree's reader misses it, and "
              f"{MISSES.name} does not list it")
    for problem in problems:
        print(problem)
    if "--list" in args:
        for name, forms_over in over.items():
            for form in forms_over:
                print(f"OVER {form} (stderr, {name}): this tree's reader names a loose call where bash keeps the stdout in")
    print(f"shell_reader_forms: {len(generated)} forms, {sum(len(t) for t in generated.values())} texts for "
          f"{len(CLIENTS)} readers; bash runs the client in {runs['release']} (release), {runs['guard']} (guard) and "
          f"{runs['stderr']} (stderr, the client's stdout outside a block); {len(regressions)} regression(s)"
          + (f" against {base}" if base else "") + f"; {len(both)} missed by this tree"
          + (" and by the base" if base else "") + f", {len(missed)} of them unlisted; the stderr reader names a "
          f"loose call where bash keeps the client's stdout in, by family: base {len(over['base'])}, "
          f"nonarithmetic {len(over['nonarithmetic'])}, path {len(over['path'])} (--list names them)")
    return 1 if regressions or missed or problems else 0


if __name__ == "__main__":
    sys.exit(main())
