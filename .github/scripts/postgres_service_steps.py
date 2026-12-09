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
    check-workflow-files.sh's COMMAND_PLACE counts as a run, with that service's container id as
    its first argument on the same line: a double-quoted `"$NAME"` or `"${NAME}"` whose NAME the
    step's own `env:` sets to exactly `${{ job.services.<service id>.id }}` (whitespace inside the
    braces free) and no other word of the `run:` outside a full-line comment names, in a step whose
    shell expands it (expands_variables); or that expression itself, quoted or not. The variable
    keeps the expression out of the script's text, which zizmor's template-injection audit asks of
    an expression in a `run:`, so the no-read-back refusal asks for it. The id in a comment, an
    echo or another command reads nothing, and neither does the `--command` form, nor a variable
    that is unquoted, single-quoted, expanded with more than its name, set by a job's `env:`, set
    to another expression, named again in the `run:`, where a line could set it to another value
    first, or run under a shell an expression names or a shell other than bash or sh, such as pwsh,
    which reads an environment variable as `$env:NAME`. The step reads the settings back from the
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
# The variable the no-read-back refusal asks a read-back step to pass the container id in, as
# .github/workflows/ci.yaml's shard job does. Any name id_variables accepts is read the same way.
ID_VARIABLE = "POSTGRES_CONTAINER"
# The shells that expand `"$NAME"` to the environment variable NAME, by GitHub's keyword or as the
# program of a custom shell's command line.
POSIX_SHELLS = ("bash", "sh")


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


# A name the shell expands whole in `"$NAME"` and `"${NAME}"`: an environment variable's name.
SHELL_NAME = re.compile(r"[A-Za-z_][A-Za-z0-9_]*")


def id_variables(step: object, container: str) -> list[str]:
    """The names the step's own `env:` sets to exactly `${{ <container> }}` (whitespace inside the
    braces free) that the shell expands whole. A job's or the workflow's `env:` does not count:
    GitHub gives the `job` context to a step's `env:` alone."""
    env = mapping_get(step, "env")
    if not isinstance(env, yaml.MappingNode):
        return []
    return [name.value for name, value in env.value
            if isinstance(name, yaml.ScalarNode) and SHELL_NAME.fullmatch(name.value)
            and isinstance(value, yaml.ScalarNode) and re.fullmatch(braced(container), value.value)]


def effective_shell(step: object, job: object, root: object) -> object:
    """The `shell:` the step's `run:` runs under, as its node: the step's own, else its job's
    `defaults.run.shell`, else the workflow's, as GitHub resolves it; None where none sets one."""
    shell = mapping_get(step, "shell")
    for owner in (job, root):
        if shell is None:
            shell = mapping_get(mapping_get(mapping_get(owner, "defaults"), "run"), "shell")
    return shell


def expands_variables(shell: object) -> bool:
    """Whether a `run:` under `shell` (effective_shell's answer) expands `"$NAME"` to the
    environment variable NAME, read from the text alone: bash or sh, as GitHub's keyword or as the
    program of a custom command line (`bash -e {0}`, `/bin/sh {0}`), or no shell set at all. A job
    with service containers runs on a Linux runner (docs.github.com, "About service containers"),
    where GitHub's default is bash, or sh where the runner has no bash (docs.github.com, "Workflow
    syntax", `jobs.<job_id>.steps[*].shell`). An expression, pwsh, powershell, cmd, python and every
    other program are not: pwsh, for one, reads an environment variable as `$env:NAME`."""
    if shell is None:
        return True
    text = scalar(shell)
    if not text or "${{" in text:
        return False
    return text.split()[0].rsplit("/", 1)[-1] in POSIX_SHELLS


def reads_back(step: object, container: str, runs_any, variables: bool) -> bool:
    """Whether a line of the step's `run:` outside a comment runs SETTINGS, in a place runs_any
    counts, with the container's id as the script's first argument, followed by a space or the
    line's end: `${{ <container> }}`, quoted or not, or, where `variables` says the step's shell
    expands it (expands_variables), `"$NAME"` or `"${NAME}"` for a NAME of id_variables that no
    other word of the `run:` outside a full-line comment names. The container's id elsewhere in the
    step (a comment, an echo, another command) is no read-back, and neither is the `--command`
    form, nor a variable that is unquoted, single-quoted, expanded with more than its name, or
    named again in the `run:`, which could set it to another value first."""
    run = scalar(mapping_get(step, "run")) or ""
    code = "\n".join(line for line in run.splitlines() if not line.lstrip().startswith("#"))
    arguments = [r"[\"']?" + braced(container) + r"[\"']?"] + [
        r"\"\$(?:" + name + r"|\{" + name + r"\})\"" for name in (id_variables(step, container) if variables else [])
        if len(re.findall(r"(?<!\w)" + name + r"(?!\w)", code)) == 1
    ]
    found = re.compile(re.escape(SETTINGS) + r"[\"']?\s+(?:" + "|".join(arguments) + r")(?=\s|$)")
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
                f"`run: .github/scripts/{SETTINGS} \"${ID_VARIABLE}\" {service_id}`, under bash or sh (the "
                f"default), with, in that step's own `env:`, `{ID_VARIABLE}: ${{{{ {container} }}}}`, "
                + " and ".join(f"`{variable}: ${{{{ {expression} }}}}`" for variable, expression in REVISION)
            )
            readers = [step for step in steps
                       if reads_back(step, container, runs_any, expands_variables(effective_shell(step, job, root)))]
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
