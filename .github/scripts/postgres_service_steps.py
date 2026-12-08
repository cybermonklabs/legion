"""Rule 7 of .github/scripts/check-workflow-files.sh: every Postgres service starts on
.github/scripts/postgres-service-settings.sh's command line, and its job reads the settings back
from the running server with the job's workflow revision in that step's own `env:`.

For every Postgres service (a `services:` entry whose key, or whose `image:`, holds `postgres` or
`pgvector`), it refuses:

  - a `command:` that is not the line `.github/scripts/postgres-service-settings.sh --command`
    prints, the words compared as written. The command line is the server's settings (crash safety
    off, max_connections, max_prepared_transactions); that script's header says what each setting
    costs or buys;
  - a job with no step whose `run:` runs .github/scripts/postgres-service-settings.sh, in a place
    check-workflow-files.sh's COMMAND_PLACE counts as a run, with that service's container id
    (`${{ job.services.<service id>.id }}`, quoted or not, whitespace inside the braces free) as
    its first argument on the same line: the id in a comment, an echo or another command reads
    nothing, and neither does the `--command` form. The step reads the settings back from the
    running server, so a `command:` line the runner did not pass fails by name before the tests
    run;
  - each such read-back step whose own `env:` does not set WORKFLOW_REPOSITORY to
    `${{ job.workflow_repository }}` and WORKFLOW_SHA to `${{ job.workflow_sha }}` (whitespace
    inside the braces free), reported by that step's line. A job's or the workflow's `env:` does
    not count, since GitHub gives the `job` context to a step's `env:` and not to theirs
    (docs.github.com, "Contexts reference", "Context availability"). The revision is the repository
    and commit of the workflow file that defines the job, and a job can come from another workflow
    revision than its checkout: a push run of a branch runs main's ci-results.yaml, so without the
    revision the read-back holds main's server to the branch's list. It is in `env:`, not in the
    arguments, because main's step runs a branch's copy of the script, and a copy older than the
    variables refuses more arguments and ignores a variable.

A service the check cannot tell is Postgres by its key or its image is not its business. If
`.github/scripts/postgres-service-settings.sh --command` cannot be read, that failure is reported
by name and each job is still held to its read-back step. Its tests are in
check-workflow-files.test.sh.

program_client_failure answers rule 6 of bazel/services-inventory.sh for a `# service for:` label
that is a go_binary: whether a step of the service's job runs that program with the service's URL
in the step's own environment. Its docstring says what proves a run; its tests are in
bazel/services-inventory.test.sh.
"""
import re
import subprocess
from pathlib import Path

import yaml
from workflow_paths import mapping_get, one_line, scalar

SETTINGS = "postgres-service-settings.sh"
POSTGRES_WORDS = ("postgres", "pgvector")
# The workflow revision a read-back step sets in its own `env:`, each variable to `${{ <its
# expression> }}`: the repository and commit of the workflow file that defines the current job
# (docs.github.com, "Contexts reference", "job context"). The module docstring says why a read-back
# names it, and why there and not in the script's arguments.
REVISION = (("WORKFLOW_REPOSITORY", "job.workflow_repository"), ("WORKFLOW_SHA", "job.workflow_sha"))
# The shell program_client_failure does not follow. A step whose `run:` holds any of it proves no
# run of the program and no build of it, since the reader cannot tell whether its commands run:
#   - FUNCTION_DEFINITION, in either of bash's forms: a word, then `(` and `)` with only blanks
#     between (`=`, `$` and `<`/`>` before the `(` keep an array assignment `a=()`, a substitution
#     `$()` and a process substitution `<()` out), or the word `function`. A function's body runs
#     only where the function is called;
#   - UNFOLLOWED_OPERATORS: `&&` and `||`, whose right side runs only on the left side's status,
#     and `<<` but not `<<<`, a here-document, whose body shell_commands would read as commands;
#   - UNFOLLOWED_WORDS, as the first word of a command after its assignments: a compound command's
#     keywords (a condition, a loop, a case, a group, a negation), a word that ends the shell or
#     what follows it, and eval, whose string could hold any of this; program_client_failure adds
#     shell_commands' INTERPRETERS, whose script strings could too.
# The first two are searched in the run's text, not by command position, so the same text inside a
# comment or a string counts too: the reader refuses a step it cannot read rather than follow the
# shell's control flow.
FUNCTION_DEFINITION = re.compile(r"[^\s;&|()<>'\"`$=]\s*\(\s*\)|(?:^|[\s;&|(){}])function\s")
UNFOLLOWED_OPERATORS = re.compile(r"&&|\|\||(?<!<)<<(?!<)")
UNFOLLOWED_WORDS = {
    "if", "then", "elif", "else", "fi", "case", "esac", "for", "select", "while", "until", "do",
    "done", "{", "}", "!", "function", "exit", "return", "exec", "logout", "break", "continue",
    "eval", "env", "time", "command", "builtin",
}


def service_command(scripts: Path, problem) -> str | None:
    """The command line every Postgres service starts with, as SETTINGS --command prints it from
    `scripts`, its words joined by one space. None, with a problem saying why, when it cannot be
    read: rule 7 then holds each job to its read-back step alone."""
    script = scripts / SETTINGS
    try:
        done = subprocess.run(["bash", str(script), "--command"], capture_output=True, text=True, timeout=60)
    except (OSError, subprocess.TimeoutExpired) as error:
        why = one_line(error)
    else:
        line = " ".join(done.stdout.split())
        if done.returncode == 0 and line:
            return line
        why = f"it exited {done.returncode} and printed '{one_line(done.stdout + done.stderr)}'"
    problem(
        Path(".github/scripts") / SETTINGS,
        f"`.github/scripts/{SETTINGS} --command` gives no command line ({why}), so no Postgres "
        f"service's command: line can be held to it.",
    )
    return None


def braced(expression: str) -> str:
    """A pattern for `${{ <expression> }}`, whitespace inside the braces free."""
    return r"\$\{\{\s*" + re.escape(expression) + r"\s*\}\}"


def reads_back(run: str, container: str, runs_any) -> bool:
    """Whether a line of `run` outside a comment runs SETTINGS, in a place runs_any counts, with
    `${{ <container> }}` as the script's first argument, quoted or not and followed by a space or
    the line's end. The container's id elsewhere in the step (a comment, an echo, another command)
    is no read-back, and neither is the `--command` form."""
    found = re.compile(re.escape(SETTINGS) + r"[\"']?\s+[\"']?" + braced(container) + r"[\"']?(?=\s|$)")
    return any(found.search(line) and runs_any(line, {SETTINGS}) for line in run.splitlines())


def revision_faults(step: object) -> list[str]:
    """What the step's own `env:` holds of REVISION that is not so: each variable it does not set,
    or sets to anything but `${{ <its expression> }}`. Empty for a step that sets both so. A job's
    or the workflow's `env:` is not read: GitHub gives neither the `job` context."""
    env = mapping_get(step, "env")
    faults = []
    for name, expression in REVISION:
        value = mapping_get(env, name)
        text = value.value if isinstance(value, yaml.ScalarNode) else None
        if text is None:
            faults.append(f"it does not set {name}")
        elif not re.fullmatch(braced(expression), text):
            faults.append(f"it sets {name} to `{text}`")
    return faults


def check_postgres_services(path: Path, root: object, command: str | None, problem, runs_any) -> None:
    """Rule 7: each Postgres service starts on `command`, and its job reads the settings back with
    SETTINGS and the service's container id, in a step whose own `env:` sets the job's workflow
    revision."""
    jobs = mapping_get(root, "jobs")
    if not isinstance(jobs, yaml.MappingNode):
        return
    for job_name, job in jobs.value:
        services = mapping_get(job, "services")
        if not isinstance(services, yaml.MappingNode):
            continue
        postgres = [
            (name, service) for name, service in services.value
            if any(word in (scalar(name) or "").lower() or word in (scalar(mapping_get(service, "image")) or "").lower()
                   for word in POSTGRES_WORDS)
        ]
        if not postgres:
            continue
        steps = mapping_get(job, "steps")
        steps = steps.value if isinstance(steps, yaml.SequenceNode) else []
        for name, service in postgres:
            service_id = scalar(name)
            line = name.start_mark.line + 1
            where = f"{path}:{line}: job {scalar(job_name)} runs the Postgres service '{service_id}'"
            given = mapping_get(service, "command")
            words = None if given is None else " ".join((scalar(given) or "").split())
            if command is not None and words != command:
                problem(
                    path,
                    f"{where} " + ("with no command: line" if given is None else f"on the command: line '{words}'")
                    + f", not the one `.github/scripts/{SETTINGS} --command` prints, so its server starts "
                    f"without the settings the tests here are written for (crash safety off, the "
                    f"connections and the prepared transactions they open; that script's header says "
                    f"what each buys). Write `command: {command}`.",
                    line=line,
                )
            container = f"job.services.{service_id}.id"
            wanted = (
                f"`run: .github/scripts/{SETTINGS} \"${{{{ {container} }}}}\" {service_id}` with, in that "
                f"step's own `env:`, "
                + " and ".join(f"`{variable}: ${{{{ {expression} }}}}`" for variable, expression in REVISION)
            )
            readers = [step for step in steps if reads_back(scalar(mapping_get(step, "run")) or "", container, runs_any)]
            if not readers:
                problem(
                    path,
                    f"{where} and no step of it runs .github/scripts/{SETTINGS} with that service's "
                    f"container id, so nothing reads its settings back from the running server, and a "
                    f"command: line the runner did not pass would leave the tests on the image's "
                    f"defaults with nothing that names the cause. Add the step every such job has, "
                    f"before its tests: {wanted}.",
                    line=line,
                )
            for step in readers:
                faults = revision_faults(step)
                if not faults:
                    continue
                at = step.start_mark.line + 1
                problem(
                    path,
                    f"{path}:{at}: job {scalar(job_name)} reads back the Postgres service '{service_id}' "
                    f"(line {line}) in a step whose own `env:` does not set "
                    + " and ".join(f"{variable} to `${{{{ {expression} }}}}`" for variable, expression in REVISION)
                    + f": {', and '.join(faults)}. A job can come from another workflow revision than its "
                    f"checkout: a push run of a branch runs main's ci-results.yaml, so without the "
                    f"revision the read-back holds main's server to the branch's list. The revision is "
                    f"in `env:`, not in the arguments, because main's step runs a branch's copy of the "
                    f"script, and a copy older than the variables refuses more arguments and ignores a "
                    f"variable; a job's or the workflow's `env:` does not count, since GitHub gives the "
                    f"`job` context to a step's `env:` and not to theirs. Write {wanted}.",
                    line=at,
                )


def program_client_failure(root: object, job_id: str, service_id: str, label: str) -> str:
    """Rule 6 of bazel/services-inventory.sh, after its query proved label is a go_binary.

    A job must run that label with `bazel run`, or run the output of a `go build -o` of its real
    package in an earlier command of this job. Read command positions with shell_commands, never
    words in comments or arguments. Unresolved working directories, packages and output paths
    prove nothing. The executing step's effective env must contain this service's URL, at its
    published host port; another step's or another job's env proves nothing. A step whose `run:`
    holds shell this reader does not follow (UNFOLLOWED_WORDS above, with shell_commands'
    INTERPRETERS) proves neither a run nor a build, and a build there leaves its output's package
    unknown: shell_commands reads every command of a function's body, a condition's branch, a loop,
    the right side of `&&` or `||`, a here-document's text or the lines after an exit as a command
    of the step, and this reader does not evaluate which of them run. Such a step is named, with
    the first such shell it holds, when it holds the program's command.
    """
    import posixpath

    from shell_commands import ASSIGNMENT, EXPRESSION, INTERPRETERS, Scanner

    class RawScanner(Scanner):
        """shell_commands' scan, keeping each simple command's own words too: the words before
        command_of drops the assignments and keywords ahead of the command and looks through an
        interpreter or eval."""

        def __init__(self) -> None:
            super().__init__()
            self.raw: list[list[str]] = []

        def end_command(self) -> None:
            self.end_word()
            self.raw.append(list(self.words))
            super().end_command()

    def unfollowed(text, raw):
        """The first shell of the step's text that this reader does not follow, as its reason names
        it, or None."""
        if FUNCTION_DEFINITION.search(text):
            return "a shell function definition"
        match = UNFOLLOWED_OPERATORS.search(text)
        if match:
            return "a here-document" if match[0] == "<<" else f"`{match[0]}`"
        for words in raw:
            first = next((word for word in words if not ASSIGNMENT.match(word)), None)
            if first in UNFOLLOWED_WORDS or first in INTERPRETERS:
                return f"`{first}`"
        return None

    job = mapping_get(mapping_get(root, "jobs"), job_id)
    service = mapping_get(mapping_get(job, "services"), service_id)
    ports = mapping_get(service, "ports")
    host_ports = set()
    for port in ports.value if isinstance(ports, yaml.SequenceNode) else []:
        text = scalar(port) or ""
        match = re.fullmatch(r"(?:(?:127\.0\.0\.1|\[::1\]):)?(\d+):\d+(?:/tcp)?", text)
        if match:
            host_ports.add(match[1])
    scheme = r"postgres(?:ql)?" if "postgres" in service_id.lower() else r"nats"
    url = re.compile(
        scheme + r"://(?:[^/\s'\"@]*@)?(?:localhost|127\.0\.0\.1|\[::1\]):(\d+)(?=[/?'\"\s]|$)"
    )

    def env_of(node):
        env = mapping_get(node, "env")
        return {scalar(k): scalar(v) or "" for k, v in env.value} if isinstance(env, yaml.MappingNode) else {}

    def path_of(word, directory):
        # Only stable runner paths and literal relative paths can identify a built binary.
        word = word.replace("${RUNNER_TEMP}", "$RUNNER_TEMP").replace("${GITHUB_WORKSPACE}", "$GITHUB_WORKSPACE")
        if word.startswith(("$RUNNER_TEMP/", "$GITHUB_WORKSPACE/")):
            prefix, _, rest = word.partition("/")
            return prefix + "/" + posixpath.normpath(rest) if not re.search(r"[$`*?]", rest) else None
        if directory is None or re.search(r"[$`*?]", word):
            return None
        return posixpath.normpath(posixpath.join(directory, word))

    package = label[2:].split(":", 1)[0]
    built = {}
    ran_without_url = []
    unfollowed_steps = []
    steps = mapping_get(job, "steps")
    for number, step in enumerate(steps.value if isinstance(steps, yaml.SequenceNode) else [], 1):
        directory = scalar(mapping_get(step, "working-directory"))
        if directory is None:
            directory = scalar(mapping_get(mapping_get(mapping_get(job, "defaults"), "run"), "working-directory"))
        if directory is None:
            directory = scalar(mapping_get(mapping_get(mapping_get(root, "defaults"), "run"), "working-directory")) or "."
        directory = path_of(directory, ".")
        env = env_of(root) | env_of(job) | env_of(step)
        has_url = any(match[1] in host_ports for value in env.values() for match in url.finditer(value))
        run = scalar(mapping_get(step, "run")) or ""
        # The `${{ … }}` expressions are elided first, as commands_of elides them: `always()` in
        # one is no shell.
        text = EXPRESSION.sub("EXPR", run)
        scanner = RawScanner()
        commands = scanner.scan(text)
        shape = unfollowed(text, scanner.raw)
        for words in commands:
            if words[0] in {"cd", "pushd", "popd"}:
                directory = None
                continue
            runs = False
            if words[0] in {"bazel", "bazelisk"} and len(words) > 2 and words[1] == "run":
                targets = [word for word in words[2:] if not word.startswith("-")]
                runs = bool(targets and targets[0] == label)
            elif "/" in words[0]:
                output = path_of(words[0], directory)
                runs = output is not None and built.get(output) == package
            if runs:
                name = scalar(mapping_get(step, "name"))
                where = f"step {number}" + (f" ({name})" if name else "")
                if shape is not None:
                    entry = f"{where} holds {shape}, which this check does not follow, so no command of that step proves that the program runs"
                    if entry not in unfollowed_steps:
                        unfollowed_steps.append(entry)
                elif has_url:
                    return ""
                else:
                    ran_without_url.append(where)

            # Resolve a host Go build by its package path, never by the output's basename. A build
            # in a step that holds shell this reader does not follow may or may not run, so its
            # output's package is unknown, whatever an earlier step built there.
            if words[0] != "go":
                continue
            args = words[1:]
            build_dir = directory
            if len(args) >= 2 and args[0] == "-C":
                build_dir = path_of(args[1], build_dir)
                args = args[2:]
            if not args or args[0] != "build":
                continue
            args = args[1:]
            output, packages, resolved = None, [], True
            while args:
                flag, args = args[0], args[1:]
                if flag in {"-o", "-C"} and args:
                    value, args = args[0], args[1:]
                    if flag == "-o":
                        output = value
                    else:
                        build_dir = path_of(value, build_dir)
                elif flag.startswith("-o="):
                    output = flag[3:]
                elif flag in {"-a", "-n", "-race", "-trimpath", "-v", "-x", "-work"}:
                    continue
                elif flag.startswith("-"):
                    resolved = False
                else:
                    packages.append(flag)
            if output is None:
                continue
            output = path_of(output, build_dir)
            if output is not None:
                source = path_of(packages[0], build_dir) if resolved and len(packages) == 1 and packages[0].startswith(".") else None
                built[output] = None if shape is not None else source
    reasons = []
    if ran_without_url:
        reasons.append(f"{', '.join(ran_without_url)} runs the program but its environment gets no URL of the {service_id} service at its published host port")
    reasons.extend(unfollowed_steps)
    if reasons:
        return "; ".join(reasons)
    return "no step of this job runs the program by its exact label or by a binary built from its package"
