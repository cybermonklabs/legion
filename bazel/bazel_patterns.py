"""Configured Bazel populations, ordered target patterns, and native graph queries.

The catalog is the only target-membership source. Each pattern set is read left to right,
and subtraction in one set never removes a target supplied by another set.
Independent readers retain query_lines, query, expression, path_of, flag_value and Graph.
"""

from contextlib import ExitStack, closing, contextmanager
import filecmp
import hashlib
import io
import json
import os
import re
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile


class QueryFailed(Exception):
    """A `bazel query` that gave no answer. `reason` is the last ERROR: line of its stderr, else its
    last line, else its exit status, or why Bazel did not start; the message names the query too."""

    def __init__(self, text, reason, returncode=None, stderr=b""):
        super().__init__(f"bazel query {text[:200]} failed: {reason}")
        self.reason = reason
        self.returncode = returncode
        self.stderr = stderr


CONFIGURATIONS = ".github/ci/configurations.json"
SOURCE = re.compile(r"([A-Za-z0-9_-]+)/([A-Za-z0-9_.-]+)")


class ConfigurationsFailed(Exception):
    """The configured population catalog is missing or malformed."""


def pattern_sets(root):
    """(caller, unit, patterns, pattern_set, configuration), in catalog order."""
    path = os.path.join(root, CONFIGURATIONS)
    try:
        with open(path, encoding="utf-8") as handle:
            document = json.load(handle)
        configurations = document["configurations"]
        if not isinstance(configurations, list) or not configurations:
            raise ValueError("no configurations")
        found, names = [], set()
        for configuration in configurations:
            name = configuration["name"]
            if name in names:
                raise ValueError(f"duplicate configuration {name}")
            names.add(name)
            scopes = configuration.get("dispatch_scopes", [])
            if (type(configuration.get("required", False)) is not bool
                    or not isinstance(scopes, list)
                    or any(scope not in ("dispatch-two-builds", "formal-models-deep") for scope in scopes)
                    or len(scopes) != len(set(scopes))):
                raise ValueError(f"{name}: invalid required population or dispatch scopes")
            if configuration.get("graph_audit") is not None:
                validate_graph_audit(configuration["graph_audit"])
            if not configuration["pattern_sets"]:
                raise ValueError(f"{name}: no pattern sets")
            executor = configuration["executor"]
            if (not executor["workflow"] or not executor["job"]
                    or not executor["matrix"] or executor["deadline_minutes"] < 1):
                raise ValueError(f"{name}: incomplete executor reference")
            for pattern_set in configuration["pattern_sets"]:
                source, patterns = pattern_set["from"], pattern_set["patterns"]
                match = SOURCE.fullmatch(source)
                if (not match or not isinstance(patterns, list) or not patterns
                        or any(not isinstance(p, str) or not p or p == "-" for p in patterns)
                        or patterns[0].startswith("-")):
                    raise ValueError(f"{name}: invalid pattern set from {source!r}")
                found.append((match[1], match[2], patterns, pattern_set, configuration))
        return found
    except (OSError, ValueError, KeyError, TypeError, AttributeError) as error:
        raise ConfigurationsFailed(f"{CONFIGURATIONS}: {error}") from error


def configured_units(root):
    """Inventory projection for evidence, cache-fill and partition readers, not selection.

    Workflow setup steps supply cache shapes; commands, patterns, flags and source legs come
    only from the catalog. No query or workflow target-membership declaration is read here.
    """
    import yaml
    import sys
    sys.path.insert(0, os.path.join(os.path.dirname(os.path.realpath(__file__)), "..", ".github", "scripts"))
    from workflow_expressions import Evaluator, Refused, input_enabled, interpolate, workflow_inputs

    try:
        with open(os.path.join(root, ".github/workflows/ci.yaml"), encoding="utf-8") as handle:
            router = yaml.safe_load(handle)
    except (OSError, yaml.YAMLError) as error:
        raise ConfigurationsFailed(str(error)) from error

    units, documents = {}, {}
    for caller, unit, patterns, _, configuration in pattern_sets(root):
        executor = configuration["executor"]
        path = executor["workflow"]
        try:
            if path not in documents:
                with open(os.path.join(root, path), encoding="utf-8") as handle:
                    documents[path] = yaml.safe_load(handle)
            job = documents[path]["jobs"][executor["job"]]
            setup = [step for step in job.get("steps", [])
                     if step.get("uses") == "./.github/actions/setup-bazel"]
            entry = units.setdefault(caller, {}).setdefault(
                unit, {"legs": len(executor["matrix"]), "patterns": patterns, "runs": []})
            if entry["patterns"] != patterns or entry["legs"] != len(executor["matrix"]):
                raise ValueError(f"{caller}/{unit}: conflicting configured populations")
            for matrix in executor["matrix"]:
                given = (router.get("jobs", {}).get(caller) or {}).get("with") or {}
                inputs = workflow_inputs(documents[path], given, {})
                evaluator = Evaluator({"inputs": inputs, "matrix": matrix})
                calls = []
                for step in setup:
                    supplied = step.get("with") or {}
                    calls.append({
                        "restore_cache": input_enabled(interpolate(supplied.get("restore-cache", "true"), evaluator)),
                    })
                entry["runs"].append({
                    "workflow": path, "job": executor["job"], "matrix": matrix,
                    "runs_on": executor["runner"], "setup_bazel": bool(setup),
                    "restore_cache": any(call["restore_cache"] for call in calls),
                    "setup_bazel_calls": calls,
                    "steps": ([{"command": configuration["command"],
                               "flags": configuration["flags"]}]
                              if configuration["execution"] == "bazel" else []),
                })
        except (OSError, KeyError, TypeError, ValueError, yaml.YAMLError, Refused) as error:
            raise ConfigurationsFailed(f"{configuration['name']}: {error}") from error
    return units


def workflow_runtime_id(root, workflow):
    """LEGION_TEST_RUNTIME_ID of a bazel-test step whose workflow input is <workflow>: the SHA-256 of
    the lines `sha256sum -- <workflow> .github/ci-images.yaml .github/ci-tools.yaml` prints, each
    `<sha256>  <name>` with the name as given, read from the checkout's root."""
    import hashlib
    from pathlib import Path

    names = (workflow, ".github/ci-images.yaml", ".github/ci-tools.yaml")
    return hashlib.sha256("".join(
        f"{hashlib.sha256((Path(root) / name).read_bytes()).hexdigest()}  {name}\n"
        for name in names).encode()).hexdigest()


class InvocationProjection:
    """What CI's executor job gives the Bazel client of one admitted configured entry.

    The configured plan alone owns admission, labels and placement. This extends configured_units'
    reading of a catalog executor (its workflow, job and matrix) with the facts the job's steps give
    its bazel-test step: the workflow's, the job's and the step's env:, in that precedence; the
    action's own run-step env:; setup-bazel's export-go-env exports and runner input identities;
    the action's LEGION_TEST_RUNTIME_ID; and the plan's base or no-base fact. Each expression is
    read with the shared workflow_expressions evaluator on the pull-request event the local plan's
    placement used. A fact that a needed expression cannot read refuses that invocation alone,
    never a guessed default. Earlier steps and needed jobs are read as succeeded, as the shared
    readers read them, but none of their outputs is guessed.
    """

    SETUP_BAZEL = "./.github/actions/setup-bazel"
    BAZEL_TEST = "./.github/actions/bazel-test"
    RESTORES = ("actions/cache", "actions/cache/restore")

    def __init__(self, root, plan, environment, runner_temp, runtime_inputs=""):
        import sys
        from pathlib import Path
        sys.path.insert(0, os.path.join(os.path.dirname(os.path.realpath(__file__)), "..", ".github", "scripts"))
        import workflow_expressions

        self.expressions = workflow_expressions
        self.root, self.plan, self.environment = Path(root), plan, environment
        self.runtime_inputs = runtime_inputs
        self.documents, self.go, self.runtime = {}, {}, {}
        self.router = self.document(".github/workflows/ci.yaml")
        base = plan.get("ci_base_sha", "")
        self.context = {
            "github": {"event_name": "pull_request", "sha": plan["head"], "run_attempt": "1",
                       "event": {"pull_request": {"draft": False, "base": {"sha": base}}}},
            "runner": {"temp": runner_temp},
        }
        # The changes job's outputs as its steps give them on this plan: the plan's own outputs,
        # the comparison base and the local pull-request event with no labels.
        steps = {"select": {"outcome": "success", "outputs": plan["outputs"]},
                 "base": {"outcome": "success", "outputs": {"sha": base}},
                 "scope": {"outcome": "success", "outputs": {"two_builds_alone": "", "formal_models_deep": ""}},
                 "ref": {"outcome": "success", "outputs": {"is_main": "false"}},
                 "event": {"outcome": "success", "outputs": {"pull_request": "true", "labels": "[]"}}}
        outputs = {}
        for name, value in ((self.router["jobs"].get("changes") or {}).get("outputs") or {}).items():
            try:
                outputs[name] = self.expressions.interpolate(
                    value, self.expressions.Evaluator({**self.context, "steps": steps}))
            except self.expressions.Refused as error:
                outputs[name] = self.expressions.Unknown(str(error))
        self.context["needs"] = {"changes": {"result": "success", "outputs": outputs}}

    def document(self, path):
        import yaml
        if path not in self.documents:
            with (self.root / path).open() as handle:
                self.documents[path] = yaml.safe_load(handle)
        return self.documents[path]

    def evaluator(self, context):
        return self.expressions.Evaluator(context)

    def job(self, caller, workflow, job, matrix):
        """The called job's context and environment, or None where CI does not run it."""
        call = self.router["jobs"][caller]
        if not self.expressions.runs(call, self.evaluator(self.context), f"ci.yaml job {caller}"):
            return None
        document = self.document(workflow)
        needs = job.get("needs") or []
        unknown = self.expressions.Unknown(f"the outputs of a job {workflow} job needs are not known here")
        context = {"github": self.context["github"], "runner": self.context["runner"], "matrix": matrix,
                   "job": {"workflow_file_path": workflow},
                   "inputs": self.expressions.workflow_inputs(document, call.get("with") or {}, self.context),
                   "needs": {name: {"result": "success", "outputs": unknown}
                             for name in ([needs] if isinstance(needs, str) else needs)}}
        if not self.expressions.runs(job, self.evaluator(context), f"{workflow} job"):
            return None
        context["steps"] = {}
        environment = {**self.environment,
                       **self.expressions.evaluated_env(document, self.evaluator(context)),
                       **self.expressions.evaluated_env(job, self.evaluator(context))}
        return context, environment

    def go_environment(self, environment):
        key = json.dumps(environment, sort_keys=True)
        if key not in self.go:
            try:
                done = subprocess.run(["go", "env", "-json", "GOCACHE", "GOMODCACHE", "GOROOT"], cwd=self.root,
                                      env=environment, stdin=subprocess.DEVNULL, capture_output=True, check=True)
                values = json.loads(done.stdout)
            except (OSError, ValueError, subprocess.SubprocessError):
                values = {}
            if any(not isinstance(values.get(name), str) or not values[name]
                   for name in ("GOCACHE", "GOMODCACHE", "GOROOT")):
                raise self.expressions.Refused("setup-bazel exports the host go's environment, and no host go answers here")
            self.go[key] = values
        return self.go[key]

    def runner_identities(self, environment):
        """setup-bazel's runtime-inputs runner, never its services probe, on the PATH Bazel sees:
        the consumer's Bazel launcher removes its own per-run directory from that PATH."""
        runtime = dict(environment)
        if runtime.get("BAZEL"):
            launcher = os.path.realpath(os.path.dirname(runtime["BAZEL"]))
            runtime["PATH"] = os.pathsep.join(part for part in runtime.get("PATH", "").split(os.pathsep)
                                              if os.path.realpath(part) != launcher)
        key = json.dumps(runtime, sort_keys=True)
        if key not in self.runtime:
            names = ("LEGION_RUNNER_TOOLS", "LEGION_SERVICE_IMAGES", "LEGION_SERVICE_SETTINGS")
            try:
                if not self.runtime_inputs:
                    raise OSError("no runtime-inputs executable was given")
                done = subprocess.run([self.runtime_inputs, "runner"], cwd=self.root, env=runtime,
                                      stdin=subprocess.DEVNULL, capture_output=True, text=True, check=True)
                values = dict(line.split("=", 1) for line in done.stdout.splitlines())
            except (OSError, ValueError, subprocess.SubprocessError) as error:
                raise self.expressions.Refused(f"setup-bazel's runner input identities are not known here: {error}") from error
            if set(values) != set(names) or not all(values.values()):
                raise self.expressions.Refused("setup-bazel's runner input identities are incomplete")
            self.runtime[key] = values
        return self.runtime[key]

    def setup_bazel(self, step, evaluator, environment, *, cache_step):
        """Exports of an admitted setup-bazel step with its observed cache-step state."""
        definition = self.document(".github/actions/setup-bazel/action.yml")
        declared = definition["inputs"]
        given = step.get("with") or {}

        def enabled(name):
            return self.expressions.input_enabled(
                self.expressions.interpolate(given.get(name, declared[name].get("default", "")), evaluator))
        started = {**environment, **self.expressions.evaluated_env(step, evaluator)}
        exported = {}
        if enabled("export-go-env"):
            exported.update(self.go_environment(started))
        runtime = next(part for part in definition["runs"]["steps"] if part.get("id") == "runtime-inputs")
        if self.expressions.runs(runtime, self.evaluator({"steps": {"cache": cache_step}}), "setup-bazel runtime input identities"):
            exported.update(self.runner_identities({**started, **exported}))
        return exported

    def invocations(self, entry):
        """Each environment CI's admitted bazel-test steps of entry give Bazel's client, or the
        reason one is not known here."""
        expressions = self.expressions
        job = self.document(entry["workflow"])["jobs"][entry["job"]]
        try:
            shaped = self.job(entry["caller"], entry["workflow"], job, entry["matrix"])
        except (expressions.Refused, OSError, ValueError) as error:
            return [{"error": f"whether CI runs it cannot be read here: {error}"}]
        if shaped is None:
            return [{"error": "CI does not run this admitted entry's workflow job on the plan's event"}]
        context, environment = shaped
        calls, restores, unknown_setup = [], [], []
        for index, step in enumerate(job.get("steps") or []):
            action = str(step.get("uses", "")).split("@")[0]
            where = f"{entry['workflow']} job {entry['job']} step {step.get('name') or step.get('id') or index}"
            try:
                evaluator = self.evaluator(context)
                if action == self.BAZEL_TEST:
                    given = step.get("with") or {}
                    # Another unit's step, and a step that only lists, decide nothing for this entry.
                    if (given.get("unit") != entry["unit"]
                            or expressions.text_of(expressions.interpolate(given.get("job"), evaluator)) != entry["caller"]
                            or int(expressions.text_of(expressions.interpolate(given.get("leg", 1), evaluator))) != entry["leg"]
                            or expressions.input_enabled(expressions.interpolate(given.get("list-only", "false"), evaluator))):
                        continue
                if not expressions.runs(step, evaluator, where):
                    if step.get("id"):
                        context["steps"][step["id"]] = expressions.Skipped()
                    continue
                if action == self.BAZEL_TEST:
                    if unknown_setup:
                        raise expressions.Refused("; ".join(unknown_setup))
                    call = {"env": self.invocation(entry, step, evaluator, environment),
                            "cache_restore_paths": list(restores)}
                    groups = entry.get("groups", [])
                    preparations = [group["graph_audit"] for group in groups if group.get("graph_audit") is not None]
                    if preparations:
                        if len(groups) != 1:
                            raise expressions.Refused("graph preparation requires one dedicated group")
                        validate_graph_audit(preparations[0])
                        call["graph_audit"] = preparations[0]
                    calls.append(call)
                elif action == self.SETUP_BAZEL:
                    # Local execution has no authenticated Actions cache client.
                    environment.update(self.setup_bazel(step, evaluator, environment, cache_step=expressions.Skipped()))
                elif action in self.RESTORES:
                    paths = expressions.interpolate((step.get("with") or {}).get("path", ""), evaluator)
                    restores.extend(line.strip() for line in expressions.text_of(paths).splitlines() if line.strip())
                if step.get("id"):
                    context["steps"][step["id"]] = expressions.Unknown(f"the outcome and outputs of {where} are not known here")
            except (expressions.Refused, OSError, ValueError, KeyError, StopIteration) as error:
                if action == self.BAZEL_TEST:
                    calls.append({"error": f"{where}: {error}"})
                elif action == self.SETUP_BAZEL:
                    unknown_setup.append(f"{where}: {error}")
                if step.get("id"):
                    context["steps"][step["id"]] = expressions.Unknown(str(error))
        return calls or [{"error": "no bazel-test step CI runs on the plan's event runs this admitted entry"}]

    def invocation(self, entry, step, evaluator, environment):
        expressions = self.expressions
        given = {name: expressions.interpolate(value, evaluator)
                 for name, value in (step.get("with") or {}).items()}
        if normalize_workflow(given["workflow"]) != normalize_workflow(entry["workflow"]):
            raise expressions.Refused("the bazel-test workflow input differs from the configured executor")
        definition = self.document(".github/actions/bazel-test/action.yml")
        inputs = {name: given.get(name, (spec or {}).get("default", "")) for name, spec in definition["inputs"].items()}
        run = next(part for part in definition["runs"]["steps"] if part.get("id") == "run")
        started = {**environment, **expressions.evaluated_env(step, evaluator),
                   **expressions.evaluated_env(run, expressions.Evaluator({"inputs": inputs}))}
        started["LEGION_TEST_RUNTIME_ID"] = workflow_runtime_id(self.root, given["workflow"])
        # The configured runner's own client facts come last, as its commandEnvironment applies them.
        for name in ("CI_BASE_SHA", "CI_COMPARISON_KIND", "ACTIONS_ID_TOKEN_REQUEST_TOKEN", "ACTIONS_ID_TOKEN_REQUEST_URL",
                     "GRAPH_AUDIT_RECORDS", "GRAPH_AUDIT_HEAD"):
            started.pop(name, None)
        if self.plan.get("comparison"):
            started["CI_COMPARISON_KIND"] = "none"
        else:
            started["CI_BASE_SHA"] = self.plan["ci_base_sha"]
        started["REGISTRY_MODE"], started["REGISTRY_HEAD_SHA"] = self.plan["registry_mode"], self.plan["head"]
        return {name: expressions.text_of(value) for name, value in started.items()}

    def plain_checks(self):
        """Each step CI runs outside Bazel on this plan whose env: marks it CHECK_CLASS: quality:
        no Bazel target runs it here, so each keeps the verdict incomplete."""
        expressions = self.expressions
        checks = []
        for caller, call in self.router["jobs"].items():
            workflow = str(call.get("uses", "")).removeprefix("./")
            if not workflow.startswith(".github/workflows/"):
                continue
            for name, job in self.document(workflow)["jobs"].items():
                marked = [step for step in job.get("steps") or [] if (step.get("env") or {}).get("CHECK_CLASS") == "quality"]
                if not marked:
                    continue
                matrices = [entry["matrix"] for entry in self.plan["entries"]
                            if entry["caller"] == caller and entry["workflow"] == workflow and entry["job"] == name]
                for matrix in matrices or [{}]:
                    try:
                        shaped = self.job(caller, workflow, job, matrix)
                    except expressions.Refused as error:
                        checks.append(f"{caller}/{name}: whether CI runs it cannot be read here: {error}")
                        continue
                    if shaped is None:
                        continue
                    for step in marked:
                        try:
                            if not expressions.runs(step, self.evaluator(shaped[0]), "marked quality check"):
                                continue
                        except expressions.Refused:
                            pass
                        check = f"{caller}/{step.get('name') or step.get('id') or name}"
                        if check not in checks:
                            checks.append(check)
        return checks


def parse_attempt(value):
    """Parse a canonical positive GitHub run attempt string ('1', '2', ...)."""
    if not isinstance(value, str) or not value or not value.isascii() or not value.isdigit() or value.startswith("0"):
        raise ValueError(f"invalid run_attempt {value!r}")
    return int(value)


def normalize_workflow(value):
    """Validate and normalize a repository-relative workflow path."""
    from pathlib import PurePosixPath

    if not isinstance(value, str) or not value or "\\" in value:
        raise ValueError(f"invalid workflow path {value!r}")
    path = PurePosixPath(value)
    if path.is_absolute() or ".." in path.parts or not path.parts or path == PurePosixPath("."):
        raise ValueError(f"invalid workflow path {value!r}")
    return path.as_posix()


def validate_graph_audit(value):
    if (not isinstance(value, dict) or set(value) - {"checker", "timeout_seconds"}
            or not isinstance(value.get("checker"), str)
            or not re.fullmatch(r"[a-z][a-z0-9_]*", value.get("checker", ""))
            or type(value.get("timeout_seconds", 0)) is not int
            or not 0 <= value.get("timeout_seconds", 0) <= (2**63 - 1) // 1_000_000_000):
        raise ValueError("invalid graph preparation identity or combined bound")


def read_configured_plan(path, head, run_id, attempt):
    """Read digest-bound requested groups, separating plan-producer attempt from current attempt."""
    import hashlib
    from pathlib import Path

    path = Path(path)
    try:
        raw = path.read_bytes()
        plan = json.loads(raw.decode("utf-8"))
        if not isinstance(plan, dict) or "plan_sha256" in plan:
            raise ValueError("malformed configured plan")
        plan_attempt = parse_attempt(plan["run_attempt"])
        current_attempt = parse_attempt(attempt)
        if (plan["schema"] != 1 or not head or plan["head"] != head
                or not run_id or plan["run_id"] != run_id
                or plan_attempt > current_attempt
                or plan["selection_complete"] is not True
                or not isinstance(plan["entries"], list)
                or not plan["entries"]
                or not isinstance(plan["requested"], dict)):
            raise ValueError("missing, wrong-head, wrong-run or incomplete configured plan")
        failed = plan["outputs"]["planner_failed"]
        if (failed not in ("true", "false") or bool(plan.get("placement_error")) != (failed == "true")
                or plan["profile"] not in ("full", "pull-request")):
            raise ValueError("inconsistent planning verdict/profile")
        comparison = plan.get("comparison")
        if comparison is not None:
            if (not isinstance(comparison, dict) or comparison.get("commit") is not None
                    or plan.get("ci_base_sha") or comparison.get("kind") not in ("none", "not-required")
                    or comparison["kind"] == "none" and plan["event"] != ""
                    or comparison["kind"] == "not-required" and
                       (plan["event"] != "workflow_dispatch" or plan.get("scope") != "formal-models-deep")):
                raise ValueError("invalid no-history comparison")
        elif not re.fullmatch(r"[0-9a-f]{40}", plan.get("ci_base_sha", "")):
            raise ValueError("missing comparison base")
        seen, selected = set(), {}
        for entry in plan["entries"]:
            identity = entry["entry"]
            workflow = normalize_workflow(entry["workflow"])
            entry["workflow"] = workflow
            if identity in seen or type(entry["selected"]) is not bool or not entry["groups"]:
                raise ValueError(f"duplicate or incomplete group {identity}")
            seen.add(identity)
            for group in entry["groups"]:
                if group.get("graph_audit") is not None:
                    validate_graph_audit(group["graph_audit"])
                    if (len(entry["groups"]) != 1 or entry["leg"] != 1 or group["count"] > 1
                            or group["command"] != "test" or group["execution"] != "bazel"
                            or group.get("startup_flags") or group.get("run_under")):
                        raise ValueError("invalid dedicated graph invocation")
                relative = Path(group["labels_file"])
                if relative.is_absolute() or ".." in relative.parts:
                    raise ValueError("labels file escapes plan")
                body = (path.parent / relative).read_bytes()
                labels = body.decode().split()
                if (hashlib.sha256(body).hexdigest() != group["labels_sha256"]
                        or group["count"] != len(labels) or labels != sorted(set(labels))
                        or any(not label.startswith("//") or ":" not in label for label in labels)
                        or entry["selected"] and not labels):
                    raise ValueError(f"invalid requested labels of {identity}")
                if group.get("graph_audit") is not None and any(
                        label.split(":", 1)[1] != group["graph_audit"]["checker"] for label in labels):
                    raise ValueError("graph preparation and requested target differ")
                group["labels"] = labels
            if entry["selected"]:
                selected.setdefault(entry["caller"], {}).setdefault(entry["unit"], []).append(entry["leg"])
        if selected != plan["requested"]:
            raise ValueError("requested inventory and selected groups differ (missing group)")
        plan["plan_sha256"] = hashlib.sha256(raw).hexdigest()
        return plan
    except (OSError, KeyError, TypeError, ValueError, UnicodeError) as error:
        raise ConfigurationsFailed(f"{path}: {error}") from error


class BackendUnusable(Exception):
    """The query boundary cannot supply a native answer, not a native query refusal."""


class RecordMissing(BackendUnusable):
    """The record does not contain the requested native invocation."""


class RecordInvalid(BackendUnusable):
    """A published record is incomplete or does not describe the requested invocation."""


class RecordingFailed(BackendUnusable):
    """A live invocation could not be recorded completely and consistently."""

    def __init__(self, reason):
        # A checker may catch the exception; publication must still refuse its partial facts.
        if os.environ.get("BAZEL_PATTERNS_BACKEND") == "record":
            staging = os.environ.get("BAZEL_PATTERNS_STAGING")
            if staging and Path(staging).is_absolute():
                try:
                    root = Path(staging)
                    root.mkdir(parents=True, exist_ok=True)
                    with (root / ".recording-failed").open("a") as marker:
                        marker.write(reason + "\n")
                except OSError as error:
                    reason += f" (cannot write recording failure marker: {error})"
        super().__init__(reason)


# https://bazel.build/versions/8.9.0/run/scripts#exit-codes
# Only completed success, partial success with BUILD errors, and query failure describe
# the queried tree. Interruption, resource, CLI, environment and unknown exits do not.
QUERY_RECORD_STATUSES = frozenset((0, 3, 7))


def _backend():
    mode = os.environ.get("BAZEL_PATTERNS_BACKEND", "live")
    staging = os.environ.get("BAZEL_PATTERNS_STAGING")
    record = os.environ.get("BAZEL_PATTERNS_RECORD")
    if mode not in ("live", "record", "replay"):
        raise BackendUnusable(f"invalid BAZEL_PATTERNS_BACKEND: {mode!r}")
    if staging is not None and mode != "record":
        raise BackendUnusable("BAZEL_PATTERNS_STAGING is record-only")
    if record is not None and mode != "replay":
        raise BackendUnusable("BAZEL_PATTERNS_RECORD is replay-only")
    if mode == "record":
        if not staging or not Path(staging).is_absolute():
            raise BackendUnusable("record mode requires an absolute BAZEL_PATTERNS_STAGING")
        return mode, Path(staging)
    if mode == "replay":
        if not record or Path(record).is_absolute() or ".." in Path(record).parts:
            raise BackendUnusable("replay mode requires a relative BAZEL_PATTERNS_RECORD without '..'")
        return mode, Path(record)
    return mode, None


def _request(tool, args, text, directory=None, environment=None):
    fields = {"tool": tool, "args": list(args), "input": text}
    if directory is not None:
        fields["directory"] = directory
    if environment is not None:
        fields["environment"] = environment
    request = json.dumps(fields, sort_keys=True, separators=(",", ":"), ensure_ascii=True).encode("ascii")
    return request, hashlib.sha256(request).hexdigest()


def _record_status(tool, status):
    return status in QUERY_RECORD_STATUSES if tool == "bazel" else status == 0


def _record_entry(root, request, key, tool, publishing=False):
    entry = root / key
    description = f"{request.decode('ascii')} (key {key})" if request is not None else f"key {key}"
    try:
        if not entry.exists():
            raise RecordMissing(f"{root}: missing native request {description}")
        if not root.is_dir() or root.is_symlink():
            raise RecordInvalid(f"{root}: not a native record directory for {description}")
        if not publishing and root.is_dir() and any(path.name.startswith(".") for path in root.iterdir()):
            raise RecordInvalid(f"{root}: unpublished native records for {description}")
        if not entry.is_dir() or entry.is_symlink():
            raise RecordInvalid(f"{entry}: not a record directory for {description}")
        expected = {"request", "status", "stdout"}
        names = {path.name for path in entry.iterdir()}
        if not expected <= names or names - expected - {"stderr"}:
            raise RecordInvalid(f"{entry}: incomplete or unexpected files for {description}")
        if any(not (entry / name).is_file() or (entry / name).is_symlink() for name in names):
            raise RecordInvalid(f"{entry}: non-file native payload for {description}")
        if request is None:
            fields = json.loads((entry / "request").read_bytes())
            if (not isinstance(fields, dict) or set(fields) - {"tool", "args", "input", "directory", "environment"}
                    or fields.get("tool") not in ("bazel", "git", "go")
                    or not isinstance(fields.get("args"), list) or not all(isinstance(arg, str) for arg in fields["args"])
                    or not isinstance(fields.get("input"), str)
                    or "directory" in fields and not isinstance(fields["directory"], str)
                    or "environment" in fields and (not isinstance(fields["environment"], dict)
                        or not all(isinstance(name, str) and isinstance(value, str) for name, value in fields["environment"].items()))):
                raise RecordInvalid(f"{entry}: invalid native request identity")
            tool = fields["tool"]
            if not _supported_fact(tool, fields["args"], fields["input"], fields.get("directory"), fields.get("environment")):
                raise RecordInvalid(f"{entry}: unsupported native fact invocation")
            request, actual_key = _request(tool, fields["args"], fields["input"], fields.get("directory"), fields.get("environment"))
            if key != actual_key:
                raise RecordInvalid(f"{entry}: native request key differs")
        if (entry / "request").read_bytes() != request:
            raise RecordInvalid(f"{entry}: request differs from {description}")
        status_bytes = (entry / "status").read_bytes()
        status = int(status_bytes)
        if status_bytes != f"{status}\n".encode("ascii") or not _record_status(tool, status):
            raise RecordInvalid(f"{entry}: invalid native status for {description}")
        if status:
            expected.add("stderr")
        if names != expected:
            raise RecordInvalid(f"{entry}: incomplete or unexpected files for {description}")
        stderr = (entry / "stderr").read_bytes() if status else b""
        return entry, status, stderr
    except (OSError, ValueError, TypeError, UnicodeError) as error:
        raise RecordInvalid(f"{entry}: unreadable native record for {description}: {error}") from error


def validate_records(root):
    """Validate every record, including requests this replay will not consume."""
    if not root.is_dir() or root.is_symlink():
        raise RecordInvalid(f"{root}: not a native record directory")
    entries = list(root.iterdir())
    if not entries:
        raise RecordInvalid(f"{root}: empty native record directory")
    for entry in entries:
        if not re.fullmatch(r"[0-9a-f]{64}", entry.name):
            raise RecordInvalid(f"{entry}: unpublished or invalid native record key")
        _record_entry(root, None, entry.name, None)


def validate_record_tree(root):
    if not root.is_dir() or root.is_symlink():
        raise RecordInvalid(f"{root}: not a graph records directory")
    checkers = list(root.iterdir())
    if not checkers:
        raise RecordInvalid(f"{root}: empty graph records directory")
    for checker in checkers:
        if not re.fullmatch(r"[a-z][a-z0-9_]*", checker.name):
            raise RecordInvalid(f"{checker}: unpublished or invalid graph checker")
        validate_records(checker)


def _publish(partial, root, request, key, tool):
    entry = root / key
    if not entry.exists():
        try:
            os.rename(partial, entry)
            return
        except OSError:
            if not entry.exists():
                raise
    # A repeated request still runs live; an earlier publication never supplies its answer.
    try:
        _record_entry(root, request, key, tool, publishing=True)
    except BackendUnusable as error:
        raise RecordingFailed(f"cannot repeat native request {key}: {error}") from error
    names = {path.name for path in partial.iterdir()}
    if {path.name for path in entry.iterdir()} != names:
        raise RecordingFailed(f"native status/stderr changed for {request.decode('ascii')} (key {key})")
    for name in names:
        if not filecmp.cmp(partial / name, entry / name, shallow=False):
            raise RecordingFailed(
                f"native bytes changed in {name} for {request.decode('ascii')} (key {key})"
            )


class _RecordingReader(io.RawIOBase):
    """Tee exact bytes as readers consume stdout; EOF distinguishes completion from close."""

    def __init__(self, source, sink=None):
        super().__init__()
        self.source, self.sink, self.eof = source, sink, False

    def readable(self):
        return True

    def readinto(self, buffer):
        count = self.source.readinto1(buffer)
        if not count:
            self.eof = True
            return 0
        if self.sink is not None and self.sink.write(memoryview(buffer)[:count]) != count:
            raise RecordingFailed("short write while recording native stdout")
        return count


class _Answer:
    def __init__(self, stdout):
        self.stdout, self.returncode, self.stderr = stdout, None, b""


def _relative_directory(value):
    if not isinstance(value, str) or not value or "\0" in value:
        return False
    path = Path(value)
    return not path.is_absolute() and ".." not in path.parts and path.as_posix() == value


def _supported_fact(tool, args, text, directory=None, environment=None):
    if (not isinstance(text, str) or not isinstance(args, (list, tuple))
            or any(not isinstance(arg, str) or "\0" in arg for arg in args)):
        return False
    if tool == "bazel":
        return (directory is None and environment is None and len(args) >= 2
                and args[0] == "query" and args[1].startswith("--output="))
    if tool == "git":
        return (directory is None and environment is None and text == ""
                and tuple(args) in (("ls-files",), ("rev-parse", "--verify", "HEAD")))
    if (tool != "go" or text != "" or not _relative_directory(directory)
            or not isinstance(environment, dict) or environment.get("GOENV") != "off"
            or any(not isinstance(value, str) or "\0" in value for value in environment.values())):
        return False
    if tuple(args) == ("tool", "dist", "list"):
        return environment == {"GOENV": "off"}
    required = {"GOENV", "GOOS", "GOARCH", "GOPROXY"}
    if (not required <= environment.keys() or environment.keys() - required - {"CGO_ENABLED"}
            or not environment["GOOS"] or not environment["GOARCH"] or environment["GOPROXY"] != "off"):
        return False
    if tuple(args[:3]) != ("list", "-e", "-find"):
        return False
    offset = 4 if len(args) > 3 and args[3] == "-race" else 3
    if (len(args) < offset + 4
            or tuple(args[offset:offset + 2]) != (
                "-json=ImportPath,GoFiles,CgoFiles,TestGoFiles,XTestGoFiles", "-tags")):
        return False
    return all(pattern == "." or (
        pattern.startswith("./") and pattern[2:] != "." and "..." not in pattern
        and _relative_directory(pattern[2:])) for pattern in args[offset + 3:])


@contextmanager
def _answer(tool, args, text, directory=None, environment=None, native_environment=None):
    mode, root = _backend()
    if not _supported_fact(tool, args, text, directory, environment):
        reason = f"unsupported {tool} fact invocation: {args!r}"
        if tool == "go":
            reason += f" in {directory!r}"
        if mode == "record":
            raise RecordingFailed(reason)
        raise BackendUnusable(reason)
    request, key = (_request(tool, args, text, directory, environment)
                    if mode != "live" else (None, None))
    try:
        with ExitStack() as stack:
            if mode == "replay":
                entry, status, stderr = _record_entry(root, request, key, tool)
                source = stack.enter_context((entry / "stdout").open("rb"))
                answer = _Answer(source)
                yield answer
                answer.returncode, answer.stderr = status, stderr
                return
            partial, sink = None, None
            if mode == "record":
                root.mkdir(parents=True, exist_ok=True)
                partial = Path(stack.enter_context(tempfile.TemporaryDirectory(
                    prefix=f".{key}.partial-", dir=root,
                )))
                (partial / "request").write_bytes(request)
                sink = stack.enter_context((partial / "stdout").open("wb"))
                errors = stack.enter_context((partial / "stderr").open("w+b"))
            else:
                errors = stack.enter_context(tempfile.TemporaryFile("w+b"))
            command = [os.environ.get("BAZEL", "bazel") if tool == "bazel" else tool, *args]
            if tool == "bazel":
                handle = stack.enter_context(tempfile.NamedTemporaryFile("wb", suffix=".query"))
                handle.write((text + "\n").encode("utf-8"))
                handle.flush()
                command.append(f"--query_file={handle.name}")
            try:
                process = subprocess.Popen(command, cwd=directory, env=native_environment,
                                           stdout=subprocess.PIPE, stderr=errors)
            except OSError as error:
                if mode == "record":
                    raise RecordingFailed(f"{command[0]} does not run for request {key}: {error}") from error
                if tool == "bazel":
                    raise QueryFailed(text, f"{command[0]} does not run: {error}") from error
                raise
            reader = _RecordingReader(process.stdout, sink)
            output = io.BufferedReader(reader)
            answer = _Answer(output)
            try:
                yield answer
                if not reader.eof:
                    return
                answer.returncode = process.wait()
                errors.seek(0)
                if answer.returncode:
                    answer.stderr = errors.read()
                else:
                    # Successful diagnostics vary across runs without changing the native answer.
                    shutil.copyfileobj(errors, sys.stderr.buffer)
                    sys.stderr.buffer.flush()
                if mode == "record":
                    if not _record_status(tool, answer.returncode):
                        raise RecordingFailed(
                            f"unusable native exit {answer.returncode} for "
                            f"{request.decode('ascii')} (key {key})"
                        )
                    sink.close()
                    errors.close()
                    if not answer.returncode:
                        (partial / "stderr").unlink()
                    (partial / "status").write_bytes(f"{answer.returncode}\n".encode("ascii"))
                    _publish(partial, root, request, key, tool)
            finally:
                # Never drain an abandoned producer: it may never reach EOF.
                if mode == "record" and not reader.eof:
                    RecordingFailed(f"stdout closed before EOF for {request.decode('ascii')} (key {key})")
                output.close()
                process.stdout.close()
                if process.poll() is None:
                    process.kill()
                process.wait()
    except OSError as error:
        if mode == "record":
            raise RecordingFailed(f"cannot record {request.decode('ascii')} (key {key}): {error}") from error
        if mode == "replay":
            raise RecordInvalid(f"cannot replay {request.decode('ascii')} (key {key}): {error}") from error
        raise


def rule_attr_options(attrs):
    """Query options for only the named rule attributes, without source locations."""
    return ("--noproto:locations", "--proto:output_rule_attrs=" + ",".join(attrs))


def require_rule_attrs(rule, names):
    """Require attribute objects even when their native values are empty."""
    attributes = {attribute.get("name"): attribute for attribute in rule.get("attribute", [])}
    required = {}
    for name in names:
        if name not in attributes:
            raise ValueError(f"{rule.get('name', '')}: query rule is missing required attribute object {name!r}")
        required[name] = attributes[name]
    return required


def _query_args(output, options):
    if isinstance(options, str):
        raise BackendUnusable("query options must be a sequence of arguments, not a string")
    options = tuple(options)
    if any(not isinstance(option, str) for option in options):
        raise BackendUnusable(f"invalid query options: {options!r}")
    return ("query", f"--output={output}", *options)


def _check_query(text, answer):
    if answer.returncode:
        with io.TextIOWrapper(io.BytesIO(answer.stderr)) as errors:
            lines = [line for line in errors.read().splitlines() if line.strip()]
        error_lines = [line for line in lines if line.startswith("ERROR:")]
        raise QueryFailed(
            text, (error_lines or lines or [f"exit {answer.returncode}"])[-1],
            answer.returncode, answer.stderr,
        )


def query_output(text, output="label", options=()):
    """Yield unstripped text lines, including empty root-package lines, with native refusals."""
    with _answer("bazel", _query_args(output, options), text) as answer:
        with io.TextIOWrapper(answer.stdout) as stdout:
            yield from stdout
    _check_query(text, answer)


def query_lines(text, output="label", options=()):
    """Yield non-empty stripped lines in native order, streaming large outputs.

    The expression travels in a query file without command-line length limits.
    Closing an unfinished iterator reaps its process and makes recording incomplete.
    """
    with closing(query_output(text, output=output, options=options)) as lines:
        for line in lines:
            stripped = line.strip()
            if stripped:
                yield stripped


def query(text, output="label", options=()):
    """The stripped, non-empty query lines in Bazel's order, retaining duplicates."""
    return list(query_lines(text, output=output, options=options))


def _git_output(args):
    with _answer("git", args, "") as answer:
        with io.TextIOWrapper(answer.stdout) as stdout:
            text = stdout.read()
    if answer.returncode:
        raise subprocess.CalledProcessError(answer.returncode, ["git", *args], text, answer.stderr)
    return text


def git_ls_files():
    """Git's native quoted inventory through the live/record/replay boundary."""
    return _git_output(("ls-files",))


def git_head():
    """Git's verified HEAD through the live/record/replay boundary."""
    return _git_output(("rev-parse", "--verify", "HEAD"))


def go_output(module, args, environment, native_environment):
    """Raw Go facts scoped to a declared repository-relative module and explicit build context."""
    directory = Path(module).resolve().relative_to(Path.cwd().resolve()).as_posix()
    with _answer("go", args, "", directory, environment, native_environment) as answer:
        with io.TextIOWrapper(answer.stdout) as stdout:
            text = stdout.read()
    if answer.stderr:
        sys.stderr.buffer.write(answer.stderr)
        sys.stderr.buffer.flush()
    if answer.returncode:
        raise subprocess.CalledProcessError(answer.returncode, ["go", *args], text, answer.stderr)
    return text




def _native_main(argv):
    """Raw-byte shell interface; unusable facts cannot enter a native-refusal fallback."""
    try:
        if argv == ["ls-files"]:
            tool, args, text = "git", ("ls-files",), ""
        elif argv == ["head"]:
            tool, args, text = "git", ("rev-parse", "--verify", "HEAD"), ""
        elif argv and argv[0] == "query" and "--" in argv:
            separator = argv.index("--")
            flags, expressions = argv[1:separator], argv[separator + 1:]
            if len(expressions) != 1:
                raise BackendUnusable("query requires one expression after '--'")
            output, options = "label", []
            for flag in flags:
                if flag.startswith("--output="):
                    output = flag.split("=", 1)[1]
                else:
                    options.append(flag)
            tool, args, text = "bazel", _query_args(output, options), expressions[0]
        else:
            raise BackendUnusable("usage: bazel_patterns.py query [--output=FORMAT] [OPTION...] -- TEXT | ls-files | head")
        with _answer(tool, args, text) as answer:
            shutil.copyfileobj(answer.stdout, sys.stdout.buffer)
            sys.stdout.buffer.flush()
        if answer.stderr:
            sys.stderr.buffer.write(answer.stderr)
            sys.stderr.buffer.flush()
        if answer.returncode < 0:
            raise BackendUnusable(f"native process died from signal {-answer.returncode}")
        return answer.returncode
    except KeyboardInterrupt:
        print("bazel_patterns.py: native invocation interrupted", file=sys.stderr)
        return 70
    except Exception as error:
        print(f"bazel_patterns.py: {error}", file=sys.stderr)
        return 70


def expression(patterns):
    """The patterns as one query, read left to right as a command line reads them."""
    text = ""
    for pattern in patterns:
        word = json.dumps(pattern[1:] if pattern.startswith("-") else pattern)
        text = f"({text} {'-' if pattern.startswith('-') else '+'} {word})" if text else word
    return text


def path_of(label):
    """package/name for //package:name, the file's path in the repository; None for a label of
    another repository."""
    if not label.startswith("//"):
        return None
    package, _, name = label[2:].partition(":")
    return f"{package}/{name}" if package else name


def flag_value(args, flag):
    """The last scalar flag value, as two words or `flag=value`, or None when absent.
    Go test and database-skips.sh both replace earlier assignments; keep empty values too.
    Bazel's `$$` is read as `$`."""
    value = None
    for i, arg in enumerate(args):
        if arg == flag and i + 1 < len(args):
            value = args[i + 1].replace("$$", "$")
        elif arg.startswith(flag + "="):
            value = arg.split("=", 1)[1].replace("$$", "$")
    return value


class Graph:
    """Labels of the main repository, indexed by package, so a target pattern is read against them
    rather than asked of Bazel once a pattern: each `bazel query` costs a second or two of its own
    on a runner, and a reader of every unit would ask hundreds."""

    def __init__(self, labels):
        self.labels = set(labels)
        self.packages = {}
        for label in self.labels:
            if label.startswith("//"):
                self.packages.setdefault(label[2:].partition(":")[0], set()).add(label)

    def names(self, pattern):
        """The labels a target pattern names, read as a command line reads it: //p/... and //...
        (with :all, :* or :all-targets or without), //p:all, //p:*, //p:all-targets, //p:name and
        //p, which is //p:<its last part>. None for a pattern of another shape."""
        if not pattern.startswith("//"):
            return None
        path, colon, target = pattern[2:].partition(":")
        if path == "..." or path.endswith("/..."):
            if target not in ("", "all", "*", "all-targets"):
                return None
            root = path[: -len("...")].rstrip("/")
            return {
                label
                for package, labels in self.packages.items()
                if not root or package == root or package.startswith(root + "/")
                for label in labels
            }
        if "..." in path:
            return None
        if not colon:
            target = path.rsplit("/", 1)[-1]
        if target in ("all", "*", "all-targets"):
            return set(self.packages.get(path, ()))
        label = f"//{path}:{target}"
        return {label} & self.labels

    def evaluate(self, patterns, every_positive_names=False):
        """The labels the patterns name, read left to right (a leading - subtracts). None where a
        pattern is of a shape names() does not read, and, with every_positive_names, where a
        positive pattern names nothing here (a test_suite, a file, an external target or a bad
        pattern): the caller asks bazel query those."""
        held = set()
        for pattern in patterns:
            negative = pattern.startswith("-")
            named = self.names(pattern[1:] if negative else pattern)
            if named is None or (every_positive_names and not negative and not named):
                return None
            held = held - named if negative else held | named
        return held


if __name__ == "__main__":
    import sys
    try:
        if sys.argv[1:] == ["inventory"]:
            print(json.dumps(configured_units(".")))
        elif len(sys.argv) == 3 and sys.argv[1] == "runtime-id":
            print(workflow_runtime_id(".", sys.argv[2]))
        elif sys.argv[1:] == ["invocation"]:
            request = json.load(sys.stdin)
            projection = InvocationProjection(".", request["plan"], request["environment"],
                                              request["runner_temp"], request.get("runtime_inputs", ""))
            print(json.dumps(projection.invocations(request["entry"])))
        elif len(sys.argv) == 3 and sys.argv[1] == "checks":
            with open(sys.argv[2]) as handle:
                plan = json.load(handle)
            print(json.dumps(InvocationProjection(".", plan, {}, "").plain_checks()))
        elif len(sys.argv) == 3 and sys.argv[1] == "validate-records":
            validate_record_tree(Path(sys.argv[2]))
        elif sys.argv[1:2] in (["query"], ["ls-files"], ["head"]):
            raise SystemExit(_native_main(sys.argv[1:]))
        else:
            raise SystemExit("usage: bazel_patterns.py inventory | runtime-id WORKFLOW | invocation | checks PLAN | validate-records DIRECTORY | query [OPTION...] -- TEXT | ls-files | head")
    except BackendUnusable as error:
        print(f"bazel_patterns: {error}", file=sys.stderr)
        raise SystemExit(70)
    except (ConfigurationsFailed, OSError, ValueError, KeyError, TypeError) as error:
        raise SystemExit(str(error))
