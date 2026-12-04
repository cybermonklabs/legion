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

A composite action of .github/actions (every action.yml or action.yaml under it) that starts a
Postgres container is held the same way, as a job starts its Postgres with one in place of a
service (.github/actions/ci-postgres): a `docker run` in a step's `run:` whose words hold
`postgres` or `pgvector` must end on that command line, as the server's command after the image,
and name the container (`--name`), and a step of the same action must run
.github/scripts/postgres-service-settings.sh, in a place COMMAND_PLACE counts, with that name as
its first argument. That step names no revision: a local action is read from the job's checkout,
so its server and the script's list are one revision.

A service the check cannot tell is Postgres by its key or its image is not its business. If
`.github/scripts/postgres-service-settings.sh --command` cannot be read, that failure is reported
by name and each job is still held to its read-back step. Its tests are in
check-workflow-files.test.sh.
"""
import re
import shlex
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
    return runs_settings_on(run, braced(container), runs_any)


def runs_settings_on(run: str, first: str, runs_any) -> bool:
    """Whether a line of `run` outside a comment runs SETTINGS, in a place runs_any counts, with an
    argument the pattern `first` matches as the script's first argument, quoted or not and followed
    by a space or the line's end."""
    found = re.compile(re.escape(SETTINGS) + r"[\"']?\s+[\"']?" + first + r"[\"']?(?=\s|$)")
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


def logical_lines(text: str) -> list[str]:
    """A step's shell text as the shell reads its commands: backslash continuations joined, and a
    comment, from a `#` that starts a word outside quotes, dropped."""
    lines, pending = [], ""
    for raw in text.splitlines():
        if raw.endswith("\\") and not raw.endswith("\\\\"):
            pending += raw[:-1] + " "
            continue
        lines.append(pending + raw)
        pending = ""
    if pending:
        lines.append(pending)
    uncommented = []
    for line in lines:
        quote = ""
        for index, character in enumerate(line):
            if quote:
                quote = "" if character == quote else quote
            elif character in "\"'":
                quote = character
            elif character == "#" and (index == 0 or line[index - 1].isspace()):
                line = line[:index]
                break
        uncommented.append(line)
    return uncommented


def docker_runs(text: str) -> list[list[str]]:
    """The words after `run` of each `docker run` in a step's shell text, as far as the shell's
    next operator (`;`, `&&`, `|`, a `)` that closes a `$(`), split as the shell splits them (on
    blanks where a line does not split so, an unclosed quote among them). `docker` may be a path;
    its subcommand is the first word after it that is not an option, as
    .github/scripts/check-ci-images.sh reads one."""
    found = []
    for line in logical_lines(text):
        lexer = shlex.shlex(line, posix=True, punctuation_chars=True)
        lexer.whitespace_split = True
        lexer.commenters = ""
        try:
            words = list(lexer)
        except ValueError:
            words = line.split()
        for index, word in enumerate(words):
            if word != "docker" and not word.endswith("/docker"):
                continue
            rest = []
            for after in words[index + 1:]:
                if not after.strip(lexer.punctuation_chars):
                    break
                rest.append(after)
            verb = next((at for at, after in enumerate(rest) if not after.startswith("-")), None)
            if verb is not None and rest[verb] == "run":
                found.append(rest[verb + 1:])
    return found


def container_name(words: list[str]) -> str | None:
    """The `--name` of a `docker run`'s words, or None."""
    for index, word in enumerate(words):
        if word == "--name" and index + 1 < len(words):
            return words[index + 1]
        if word.startswith("--name="):
            return word.split("=", 1)[1]
    return None


def check_postgres_actions(actions: Path, command: str | None, problem, runs_any) -> None:
    """Rule 7 of the header for the composite actions: each Postgres container a step's `docker run`
    starts ends on `command` and has a name, and a step of the same action reads its settings back
    with SETTINGS and that name. An action that does not parse is actionlint's to refuse."""
    for action in sorted(actions.glob("**/action.y*ml")):
        try:
            root = yaml.compose(action.read_text())
        except (OSError, UnicodeDecodeError, yaml.YAMLError):
            continue
        steps = mapping_get(mapping_get(root, "runs"), "steps")
        if not isinstance(steps, yaml.SequenceNode):
            continue
        runs = [scalar(mapping_get(step, "run")) or "" for step in steps.value]
        for step, run in zip(steps.value, runs):
            for words in docker_runs(run):
                if not any(word in part.lower() for part in words for word in POSTGRES_WORDS):
                    continue
                line = step.start_mark.line + 1
                name = container_name(words)
                where = f"{action}:{line}: a step of this action starts " + (
                    f"the Postgres container '{name}'" if name else "a Postgres container with no --name"
                )
                if command is not None and words[-len(command.split()):] != command.split():
                    problem(
                        action,
                        f"{where} with a docker run whose words do not end on the line "
                        f"`.github/scripts/{SETTINGS} --command` prints, so its server starts without the "
                        f"settings the tests here are written for (crash safety off, the connections and "
                        f"the prepared transactions they open; that script's header says what each buys). "
                        f"End the docker run with `{command}`, after the image.",
                        line=line,
                    )
                if name is None or not any(runs_settings_on(other, re.escape(name), runs_any) for other in runs):
                    problem(
                        action,
                        f"{where} and no step of this action runs .github/scripts/{SETTINGS} with "
                        + ("the container's name" if name is None else "that name")
                        + f" as its first argument, so nothing reads its settings back from the running "
                        f"server, and a command line docker did not pass would leave the tests on the "
                        f"image's defaults with nothing that names the cause. Name the container and add "
                        f"the step after it, as .github/actions/ci-postgres does: "
                        f"`run: .github/scripts/{SETTINGS} postgres postgres` for `--name postgres`.",
                        line=line,
                    )
