"""Rule 7 of .github/scripts/check-workflow-files.sh: every Postgres service starts on
.github/scripts/postgres-service-settings.sh's command line, and its job reads the settings back
from the running server: with the job's workflow revision in that step's own `env:` where the
workflow file writes the line, and with no revision where the service takes the checkout's line at
run time.

For every Postgres service (a `services:` entry whose key, or whose `image:`, holds `postgres` or
`pgvector`), it refuses:

  - a `command:` that is not the line `.github/scripts/postgres-service-settings.sh --command`
    prints, the words compared as written. The command line is the server's settings (crash safety
    off, max_connections, max_prepared_transactions); that script's header says what each setting
    costs or buys;
  - a `command:` that is `${{ needs.<job>.outputs.<output> }}` whole, which takes the line at run
    time and is not compared with the printed line, when a link from it to that script is missing
    (needed_command): the service's job needs <job>, as a string or in a list; the same file has
    job <job>; its `outputs.<output>` is exactly `${{ steps.<step>.outputs.<name> }}`; and step
    <step> of it has a line, outside a comment, that runs the script with --command and a line that
    writes <name>= to $GITHUB_OUTPUT. Each missing link is refused by name. go-checks of
    .github/workflows/ci-results.yaml is the one such service: a push of a branch runs main's copy
    of that file on the branch's checkout, so a line written in it would be main's settings, while
    the checkout's script and tests can ask for others;
  - a job with no step whose `run:` runs .github/scripts/postgres-service-settings.sh, in a place
    check-workflow-files.sh's COMMAND_PLACE counts as a run, with that service's container id
    (`${{ job.services.<service id>.id }}`, quoted or not, whitespace inside the braces free) as
    its first argument on the same line: the id in a comment, an echo or another command reads
    nothing, and neither does the `--command` form. The step reads the settings back from the
    running server, so a `command:` line the runner did not pass fails by name before the tests
    run;
  - for a service whose `command:` is written in the file, each such read-back step whose own
    `env:` does not set WORKFLOW_REPOSITORY to `${{ job.workflow_repository }}` and WORKFLOW_SHA
    to `${{ job.workflow_sha }}` (whitespace inside the braces free), reported by that step's line.
    A job's or the workflow's `env:` does not count, since GitHub gives the `job` context to a
    step's `env:` and not to theirs (docs.github.com, "Contexts reference", "Context
    availability"). The revision is the repository and commit of the workflow file that defines
    the job, whose written line the server starts on, and a job can come from another workflow
    revision than its checkout: a push run of a branch runs main's ci-results.yaml. Without the
    revision the read-back would hold that revision's server to the checkout's list. It is in
    `env:`, not in the arguments, because such a step runs the checkout's copy of the script, and
    a copy older than the variables refuses more arguments and ignores a variable;
  - for a service whose `command:` is a needed job's output with every link there, each such
    read-back step whose own `env:` sets WORKFLOW_REPOSITORY or WORKFLOW_SHA, reported by that
    step's line. That server starts on the checkout's line, so the read-back holds it to the
    checkout's list, which the script reads where neither variable is set; the revision would hold
    the checkout's server to the workflow revision's list, and a push run of a branch that changes
    a setting would fail against main's. A service whose chain misses a link is held to neither
    form of the step's `env:`, since which one is right depends on how that refusal is fixed.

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


def runs_settings(run: str, argument: str, runs_any) -> bool:
    """Whether a line of `run` outside a comment runs SETTINGS, in a place runs_any counts, with
    `argument`, a pattern, right after the script's name and the space that follows it."""
    found = re.compile(re.escape(SETTINGS) + r"[\"']?\s+" + argument)
    return any(found.search(line) and runs_any(line, {SETTINGS}) for line in run.splitlines())


def reads_back(run: str, container: str, runs_any) -> bool:
    """Whether a line of `run` outside a comment runs SETTINGS, in a place runs_any counts, with
    `${{ <container> }}` as the script's first argument, quoted or not and followed by a space or
    the line's end. The container's id elsewhere in the step (a comment, an echo, another command)
    is no read-back, and neither is the `--command` form."""
    return runs_settings(run, r"[\"']?" + braced(container) + r"[\"']?(?=\s|$)", runs_any)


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


# A command: line taken at run time from SETTINGS --command through a job the service's job needs:
# `${{ needs.<job>.outputs.<output> }}`, whose output is `${{ steps.<step>.outputs.<name> }}`.
NEEDS_OUTPUT = re.compile(r"\$\{\{\s*needs\.([A-Za-z_][\w-]*)\.outputs\.([A-Za-z_][\w-]*)\s*\}\}")
STEP_OUTPUT = re.compile(r"\$\{\{\s*steps\.([A-Za-z_][\w-]*)\.outputs\.([A-Za-z_][\w-]*)\s*\}\}")


def needed_command(match: re.Match, job: object, jobs: yaml.MappingNode, runs_any) -> str | None:
    """For a command: line that is `${{ needs.<job>.outputs.<output> }}` whole (`match`, of
    NEEDS_OUTPUT), None when the line it gives is the one SETTINGS --command prints at run time:
    the service's job needs <job>, a job of the same file whose output <output> is
    `${{ steps.<step>.outputs.<name> }}`, and step <step> of it has a line outside a comment that
    runs SETTINGS with --command, in a place runs_any counts, and a line that writes <name>= to
    $GITHUB_OUTPUT. Otherwise why not, naming the first link that is missing."""
    source, output = match.groups()
    needs = mapping_get(job, "needs")
    needed = (
        [scalar(needs)] if isinstance(needs, yaml.ScalarNode)
        else [scalar(item) for item in needs.value] if isinstance(needs, yaml.SequenceNode)
        else []
    )
    if source not in needed:
        return f"its job does not need job {source}"
    producer = mapping_get(jobs, source)
    if not isinstance(producer, yaml.MappingNode):
        return f"the file has no job {source}"
    given = STEP_OUTPUT.fullmatch(scalar(mapping_get(mapping_get(producer, "outputs"), output)) or "")
    if given is None:
        return f"job {source} has no output {output} that is one step's output"
    step_id, name = given.groups()
    steps = mapping_get(producer, "steps")
    step = next(
        (step for step in steps.value if scalar(mapping_get(step, "id")) == step_id), None
    ) if isinstance(steps, yaml.SequenceNode) else None
    if step is None:
        return f"job {source} has no step with the id {step_id}"
    run = scalar(mapping_get(step, "run")) or ""
    if not runs_settings(run, r"--command(?=[\s\"')]|$)", runs_any):
        return f"step {step_id} of job {source} does not run .github/scripts/{SETTINGS} --command"
    lines = [line for line in run.splitlines() if not line.lstrip().startswith("#")]
    writes = re.compile(r"(?:^|[\s\"'])" + re.escape(name) + r"=.*>>\s*[\"']?\$\{?GITHUB_OUTPUT\b")
    if not any(writes.search(line) for line in lines):
        return f"step {step_id} of job {source} writes no {name}= to $GITHUB_OUTPUT"
    return None


def check_postgres_services(path: Path, root: object, command: str | None, problem, runs_any) -> None:
    """Rule 7: each Postgres service starts on `command`, or on a needed job's output that is that
    line at run time (needed_command), and its job reads the settings back with SETTINGS and the
    service's container id: in a step whose own `env:` sets the job's workflow revision for a
    written line, and sets neither variable of it for a line taken at run time."""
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
            match = None if words is None else NEEDS_OUTPUT.fullmatch(words)
            missing = None if match is None else needed_command(match, job, jobs, runs_any)
            # The service takes the checkout's line at run time, every link there.
            taken = match is not None and missing is None
            if missing:
                problem(
                    path,
                    f"{where} on the command: line '{words}', a job's output that nothing shows is the line "
                    f"`.github/scripts/{SETTINGS} --command` prints: {missing}. Take the line from a job "
                    f"the service's job needs, whose step runs `{SETTINGS} --command` and writes it to "
                    f"$GITHUB_OUTPUT, and read it back with no workflow revision, or write "
                    f"`command: {command or '<that line>'}` and read it back with the revision in that "
                    f"step's own `env:`.",
                    line=line,
                )
            elif match is None and command is not None and words != command:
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
            run = f"`run: .github/scripts/{SETTINGS} \"${{{{ {container} }}}}\" {service_id}`"
            if missing:
                wanted = f"{run}, its `env:` as the fix of the command: refusal above decides"
            elif taken:
                wanted = (
                    f"{run} with neither " + " nor ".join(variable for variable, _ in REVISION)
                    + " in that step's own `env:`"
                )
            else:
                wanted = (
                    f"{run} with, in that step's own `env:`, "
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
            # A chain that misses a link is refused above; which `env:` its read-back needs depends
            # on how that refusal is fixed, so it is held to neither.
            if missing:
                continue
            for step in readers:
                at = step.start_mark.line + 1
                if taken:
                    env = mapping_get(step, "env")
                    named = [variable for variable, _ in REVISION if mapping_get(env, variable) is not None]
                    if not named:
                        continue
                    problem(
                        path,
                        f"{path}:{at}: job {scalar(job_name)} reads back the Postgres service '{service_id}' "
                        f"(line {line}) in a step whose own `env:` sets {' and '.join(named)}, but the "
                        f"service's command: line '{words}' is the checkout's `.github/scripts/{SETTINGS} "
                        f"--command` line, taken at run time, so its server runs the checkout's settings "
                        f"list. The revision would hold the checkout's server to the workflow revision's "
                        f"list: a push run of a branch runs main's ci-results.yaml on the branch's checkout, "
                        f"so a branch that changes a setting would fail its read-back against main's list. "
                        f"Remove {' and '.join(named)} from that step's `env:`, so the script holds the "
                        f"server to the checked-out commit's list: {wanted}.",
                        line=at,
                    )
                    continue
                faults = revision_faults(step)
                if not faults:
                    continue
                problem(
                    path,
                    f"{path}:{at}: job {scalar(job_name)} reads back the Postgres service '{service_id}' "
                    f"(line {line}) in a step whose own `env:` does not set "
                    + " and ".join(f"{variable} to `${{{{ {expression} }}}}`" for variable, expression in REVISION)
                    + f": {', and '.join(faults)}. Its server starts on the command: line its workflow "
                    f"revision wrote, and a job can come from another workflow revision than its checkout: "
                    f"a push run of a branch runs main's ci-results.yaml, so without the revision the "
                    f"read-back would hold that revision's server to the checkout's list. The revision is "
                    f"in `env:`, not in the arguments, because the step runs the checkout's copy of the "
                    f"script, and a copy older than the variables refuses more arguments and ignores a "
                    f"variable; a job's or the workflow's `env:` does not count, since GitHub gives the "
                    f"`job` context to a step's `env:` and not to theirs. Write {wanted}.",
                    line=at,
                )
