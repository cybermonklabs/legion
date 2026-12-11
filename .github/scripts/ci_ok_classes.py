"""ci-ok's classes and the router's checked pull-request placement policy.

The jq program is the one reader of each caller's selecting output. The policy reader
holds measured slow producers on pull requests, derives their receipts from needs, and
checks the workflow guards and fast-only matrix fallbacks before emitting projections.
The merge group runs the reached complete work; raw Bazel reach is never filtered.

The class reader needs jq on PATH, as the shell readers do.
"""

import json
import re
import subprocess
from pathlib import Path

PROGRAM = Path(__file__).resolve().parent / "ci-ok-classes.jq"
SELECT_READ = re.compile(r"steps\.select\.outputs\.([A-Za-z0-9_-]+)", re.I)


class Unreadable(Exception):
    """The workflow classes or pull-request placement policy could not be read safely."""


def classes(document: dict, program: Path = PROGRAM) -> dict:
    """{selected_by, pull_request_only, merge_group_only, always_run, unclassified} of a workflow
    loaded with yaml.safe_load. A key YAML 1.1 reads as a boolean (`on:`) is written as JSON's
    "true", which the program never reads."""
    try:
        done = subprocess.run(["jq", "-c", "-f", str(program)], input=json.dumps(document, default=str),
                              capture_output=True, text=True, check=False)
    except OSError as error:
        raise Unreadable(f"jq could not be started: {error}") from error
    if done.returncode != 0:
        raise Unreadable(done.stderr.strip() or f"jq exited {done.returncode}")
    return json.loads(done.stdout)


def select_reads(expression: str) -> set[str]:
    """The selector outputs an expression reads, in canonical lowercase spelling."""
    return {name.lower() for name in SELECT_READ.findall(str(expression))}


def native_fallbacks(document: dict, classified: dict) -> dict:
    """Jobs selected by policy rather than their own graph output, mapped to that output.

    A reference to another output can suppress a native call when a modelled lane replaces it.
    Only the selector's answer for this job's own output makes the admission graph-backed.
    This classifies callers, not every execution unit of a reusable workflow they call.
    """
    selected = classified["selected_by"]
    outputs = (document.get("jobs", {}).get("changes") or {}).get("outputs") or {}
    return {
        job: output
        for job, output in selected.items()
        if output in outputs and output.lower() not in select_reads(outputs[output])
    }


HELD_BACK_POLICY = ".github/ci/pull-request-held-back.json"
ROUTER = ".github/workflows/ci.yaml"
LOCAL_WORKFLOW = "./.github/workflows/"
PRODUCER_UNIT = re.compile(r"([A-Za-z0-9_-]+)/([A-Za-z0-9_.-]+)(?:\[([1-9][0-9]*)\])?")
PRODUCER_UNIT_KEY = re.compile(r"BAZEL_UNIT(_[2-9])?")
PR_GUARD = "github.event_name != 'pull_request'"
STATUS_CALL = re.compile(r"\b(?:always|success|failure|cancelled)\s*\(", re.I)


def _producer_units(job, caller=None):
    """The units this concrete producer declares, optionally restricted to one caller."""
    units = {}
    for key, value in (job.get("env") or {}).items():
        if not PRODUCER_UNIT_KEY.fullmatch(str(key)):
            continue
        match = PRODUCER_UNIT.fullmatch(str(value).strip())
        if not match:
            raise Unreadable(f"{key} is {value!r}, which is no <ci.yaml job>/<unit>[<legs>]")
        if caller is None or match[1] == caller:
            units[(match[1], match[2])] = list(range(1, int(match[3] or 1) + 1))
    return units


def _needs(job):
    given = job.get("needs") or []
    return [given] if isinstance(given, str) else list(given)


def pull_request_held_back(checkout, event_fields, raw_outputs):
    """Validate placement and return policy, outputs, held projections and rendered names.

    Receipt placement comes from actual producer edges, not receipt names or independent
    policy entries. Each receipt must admit successful producers and their planned outputs
    on a pull request even while policy holds those producers, so it returns automatically
    when a producer is released. Validation runs on every event, including a failed Bazel
    answer. No projection escapes this function until every workflow check has passed.
    """
    # These readers import classes themselves. Import lazily so the expression library can
    # keep using this module without a circular module-initialization dependency.
    import yaml
    from ci_router_outputs import Evaluator, Refused, interpolate, known, resolved_matrix, runs, tokens, workflow_inputs
    from workflow_conditions import ConditionError, condition_text, top_level_conjuncts

    root = Path(checkout)

    def refuse(where, why):
        raise Unreadable(f"{HELD_BACK_POLICY}: {where}: {why}")

    def unique_object(pairs):
        result = {}
        for name, value in pairs:
            if name in result:
                refuse(HELD_BACK_POLICY, f"repeated key {name!r}")
            result[name] = value
        return result

    try:
        policy = json.loads((root / HELD_BACK_POLICY).read_text(), object_pairs_hook=unique_object)
    except (OSError, ValueError) as error:
        refuse(HELD_BACK_POLICY, f"cannot read JSON policy: {error}")
    if not isinstance(policy, dict):
        refuse(HELD_BACK_POLICY, "expected an object of caller holds")

    documents = {}

    def document(path):
        if path not in documents:
            try:
                loaded = yaml.safe_load((root / path).read_text())
            except (OSError, yaml.YAMLError) as error:
                refuse(path, f"cannot read workflow: {error}")
            if (not isinstance(loaded, dict) or not isinstance(loaded.get("jobs"), dict)
                    or any(not isinstance(job, dict) for job in loaded["jobs"].values())):
                refuse(path, "expected a workflow with job objects")
            documents[path] = loaded
        return documents[path]

    router = document(ROUTER)
    callers = router["jobs"]
    classified = classes(router)
    selected = classified["selected_by"]
    output_expressions = callers.get("changes", {}).get("outputs") or {}
    native = native_fallbacks(router, classified)
    try:
        exempt = json.loads((router.get("env") or {}).get("CI_OK_EXEMPT", "[]"))
    except (TypeError, ValueError) as error:
        refuse(ROUTER, f"CI_OK_EXEMPT is not JSON: {error}")

    def text(job, where):
        try:
            return condition_text(job.get("if", ""))
        except ConditionError as error:
            refuse(where, f"cannot read if: {error}")

    def normalized(expression):
        return tokens(expression)

    guard_tokens = normalized(PR_GUARD)

    def guard(job, where, projected=False):
        """The checked top-level permanent guard, plain or caller-qualified."""
        try:
            terms = top_level_conjuncts(job.get("if", ""))
            found = []
            for term in terms or []:
                if normalized(term) == guard_tokens:
                    found.append(None)
                    continue
                match = re.fullmatch(
                    r"inputs\.job\s*!=\s*'([^']+)'\s*\|\|\s*github\.event_name\s*!=\s*'pull_request'", term)
                if match:
                    found.append(match[1])
            # A guard hidden behind ||, negation or a nested expression is not the safety
            # boundary. Refuse it, rather than letting a textual match bless a bypass.
            items = normalized(text(job, where))
            mentions = any(items[at:at + len(guard_tokens)] == guard_tokens
                           for at in range(len(items)))
            if mentions and not found and not projected:
                refuse(where, "pull-request guard is not a top-level conjunct")
            if len(found) > 1:
                refuse(where, "repeated pull-request guards")
            return found
        except (ConditionError, Refused) as error:
            refuse(where, f"cannot read guard: {error}")

    for caller, hold in policy.items():
        if caller not in callers or caller in exempt:
            refuse(caller, "not a CI caller, or named by CI_OK_EXEMPT")
        if hold is not None and (not isinstance(hold, dict) or not hold):
            refuse(caller, "expected null or a nonempty object of producer holds")
        output = selected.get(caller)
        if output is None:
            if hold is None or caller not in classified["always_run"]:
                refuse(caller, "held caller has no selecting output in selected_by")
        else:
            owners = [job for job, name in selected.items() if name == output]
            if owners != [caller]:
                refuse(caller, f"selecting output {output!r} does not select exactly this caller: {owners}")
            if hold is None and output not in select_reads(output_expressions.get(output, "")):
                refuse(caller, f"selecting output {output!r} reads no answer")
        if not str(callers[caller].get("uses", "")).startswith(LOCAL_WORKFLOW):
            refuse(caller, "held caller does not call a local workflow")

    for caller, job in callers.items():
        found = guard(job, f"{ROUTER} job {caller}")
        expected = caller in policy and policy[caller] is None
        if found != ([None] if expected else []):
            refuse(caller, "caller guard disagrees with policy" if found else "missing caller guard")

    # Read each local callee once. Inspect off-list workflows too: removing a producer
    # entry must not leave its job guard, a stale receipt guard or a stale leg projection.
    workflow_owners = {}
    for caller, job in callers.items():
        uses = str(job.get("uses", ""))
        if uses.startswith(LOCAL_WORKFLOW):
            workflow_owners.setdefault(uses[2:], []).append(caller)
    for path in workflow_owners:
        document(path)
    all_units = {}
    for loaded in documents.values():
        for job in loaded["jobs"].values():
            for (owner, unit), legs in _producer_units(job).items():
                all_units.setdefault(owner, {})[unit] = legs

    def context(inputs, event="pull_request", units=None, projections=None, result="success", needs=None):
        outputs = {"bazel_units": json.dumps(all_units if units is None else units)}
        if projections is not None:
            outputs["pull_request_legs"] = json.dumps(projections)
        return {
            "inputs": {**inputs, "ci-ok-changes": json.dumps({"result": result, "outputs": outputs})},
            "github": {"event_name": event, "run_attempt": "1",
                       "event": {"pull_request": {"draft": False}}},
            "needs": needs or {},
        }

    def evaluate(job, ctx, where):
        """A gate with its real status functions and GitHub's implicit success dependency."""
        statuses = [value["result"] for value in ctx["needs"].values()]

        class GateEvaluator(Evaluator):
            def call(self, function):
                status = {"always": True, "success": all(value == "success" for value in statuses),
                          "failure": "failure" in statuses, "cancelled": "cancelled" in statuses}
                if function.lower() in status:
                    self.take("(")
                    self.take(")")
                    return status[function.lower()]
                return super().call(function)

        try:
            condition = text(job, where)
            if not STATUS_CALL.search(condition) and any(value != "success" for value in statuses):
                return False
            return runs(job, GateEvaluator(ctx), where)
        except (Refused, IndexError, TypeError, ValueError) as error:
            refuse(where, f"cannot evaluate producer-sensitive gate: {error}")

    def inputs_for(caller, path):
        return workflow_inputs(document(path), callers[caller].get("with") or {}, {})

    def applicable(job, inputs, where):
        # Only the caller's static input-mode conjuncts determine which of a shared
        # file's jobs belong to it. Reach and producer status are evaluated separately.
        try:
            terms = top_level_conjuncts(job.get("if", "")) or []
            for term in terms:
                names = [value for kind, value in tokens(term) if kind == "name"]
                if names and all(name.lower() in ("inputs.job", "inputs.lane") for name in names):
                    if not Evaluator({"inputs": inputs}).evaluate(term):
                        return False
        except (ConditionError, Refused, IndexError) as error:
            refuse(where, f"cannot read caller input mode: {error}")
        return True

    def is_receipt(job):
        # Receipts consume producer artifacts without declaring their own producer unit
        # or job outputs. An image publisher, for example, consumes build artifacts but
        # exports the image it produces. Multi-producer report merges remain aggregates.
        needs = _needs(job)
        actions = [str(step.get("uses", "")).split("@")[0]
                   for step in job.get("steps") or [] if isinstance(step, dict)]
        downloads = "actions/download-artifact" in actions or "./.github/actions/ci-unit-result" in actions
        return bool(needs and not _producer_units(job) and not job.get("outputs") and downloads
                    and (len(needs) > 1 or "actions/upload-artifact" not in actions))

    partial = {}
    derived = {}
    active_jobs = {}
    for path, owners in workflow_owners.items():
        jobs = document(path)["jobs"]
        for caller in owners:
            inputs = inputs_for(caller, path)
            active = {name: job for name, job in jobs.items()
                      if applicable(job, inputs, f"{path} job {name}")}
            active_jobs[caller] = active
            hold = policy.get(caller, {})
            entries = {} if hold is None else hold
            for name, held in entries.items():
                where = f"{caller}/{name}"
                if name not in jobs or name not in active:
                    refuse(where, f"not a job admitted by {path} under this caller's inputs")
                if is_receipt(jobs[name]):
                    refuse(where, "independent receipt entry; placement must be derived from its producers")
                if held is not None and not isinstance(held, list):
                    refuse(where, "expected null or a nonempty array of matrix values")
                if isinstance(held, list):
                    if (not held or any(type(value) not in (str, int, float, bool) for value in held)
                            or len({json.dumps(value) for value in held}) != len(held)):
                        refuse(where, "matrix hold is empty, repeats a value, or holds a nonscalar")
                    matrix = (jobs[name].get("strategy") or {}).get("matrix")
                    if not isinstance(matrix, dict) or len(matrix) != 1 or "include" in matrix or "exclude" in matrix:
                        refuse(where, "a partial hold requires exactly one matrix key")
                    axis, expression = next(iter(matrix.items()))
                    try:
                        full = interpolate(expression, Evaluator(context(inputs, event="merge_group", result="failure")))
                    except (Refused, IndexError, TypeError, ValueError) as error:
                        refuse(where, f"cannot read full matrix: {error}")
                    if (not isinstance(full, list) or not full
                            or any(json.dumps(value) not in {json.dumps(member) for member in full} for value in held)
                            or len({json.dumps(value) for value in full}) != len(full)):
                        refuse(where, f"held values are not distinct members of the full matrix {full!r}")
                    fast = [value for value in full if value not in held]
                    if not fast:
                        refuse(where, "all matrix values are held; use a whole-job hold and guard")
                    projection = {caller: {name: fast}}
                    read = (r"fromJSON\(\s*fromJSON\(\s*inputs\.ci-ok-changes\s*\|\|\s*'\{\}'\s*\)"
                            r"\.outputs\.pull_request_legs\s*\|\|\s*('(?:[^']|'')*')\s*\)"
                            + r"\[\s*'" + re.escape(caller) + r"'\s*\]\[\s*'" + re.escape(name) + r"'\s*\]")
                    for field, source in (("matrix", str(expression)), ("if", text(jobs[name], where))):
                        matches = list(re.finditer(read, source))
                        if not matches or "github.event_name" not in source:
                            refuse(where, f"{field} lacks its event-dependent pull_request_legs read")
                        for match in matches:
                            try:
                                fallback = json.loads(match[1][1:-1].replace("''", "'"))
                            except ValueError as error:
                                refuse(where, f"{field} fallback is not JSON: {error}")
                            if fallback != projection:
                                refuse(where, f"{field} fallback {fallback!r} differs from full matrix less held legs {projection!r}")
                    # Non-PR placement must retain the complete matrix, even when changes
                    # failed. Check it separately so a PR filter cannot leak into the queue.
                    for event in ("merge_group", "schedule", "workflow_dispatch"):
                        for result in ("success", "failure"):
                            ctx = context(inputs, event=event, projections={}, result=result)
                            try:
                                actual = interpolate(expression, Evaluator(ctx))
                            except (Refused, IndexError, TypeError, ValueError) as error:
                                refuse(where, f"cannot resolve {event} matrix: {error}")
                            if not evaluate(jobs[name], ctx, where) or actual != full:
                                refuse(where, f"{event} matrix or gate does not retain full legs {full!r}")
                    for result in ("success", "failure"):
                        for given in (None, {}, projection):
                            ctx = context(inputs, projections=given, result=result)
                            admitted = evaluate(jobs[name], ctx, where)
                            if admitted != (given != {}):
                                refuse(where, "PR job gate must skip an absent job in a present projection, and admit its fallback")
                            if admitted:
                                try:
                                    actual = interpolate(expression, Evaluator(ctx))
                                except (Refused, IndexError, TypeError, ValueError) as error:
                                    refuse(where, f"cannot resolve PR matrix: {error}")
                                if actual != fast:
                                    refuse(where, f"PR matrix is {actual!r}, not checked fast legs {fast!r}")
                    partial.setdefault(caller, {})[name] = (full, fast)
            if hold is None:
                for name, job in active.items():
                    if not is_receipt(job) and not _producer_units(job, caller):
                        refuse(f"{caller}/{name}", "whole-caller hold would suppress an independent native producer")
            held_jobs = {name for name in active
                         if (hold is None and not is_receipt(active[name]))
                         or (name in entries and entries[name] is None)}
            receipts = {name: job for name, job in active.items() if is_receipt(job)}
            pending = set(receipts)
            while pending:
                ready = {name for name in pending if not (set(_needs(receipts[name])) & pending)}
                if not ready:
                    refuse(caller, "receipt dependency cycle")
                for name in sorted(ready):
                    if all(producer in held_jobs for producer in _needs(receipts[name])):
                        held_jobs.add(name)
                        derived.setdefault(caller, []).append(name)
                pending -= ready
            for name, job in jobs.items():
                where = f"{path} job {name} (caller {caller})"
                found = guard(job, where, projected=name in entries and isinstance(entries[name], list))
                if found and found != [None]:
                    owner = found[0]
                    owner_hold = policy.get(owner)
                    if (owner not in owners or not isinstance(owner_hold, dict)
                            or name not in owner_hold or owner_hold[name] is not None):
                        refuse(where, "caller-qualified job guard has no matching producer hold")
                expected = name in entries and entries[name] is None
                if expected:
                    wanted = [caller] if len(owners) > 1 else [None]
                    if found != wanted:
                        refuse(where, "missing or incorrect job guard")
                elif found and (found == [None] or caller in found):
                    refuse(where, "job guard holds work not named by policy")
                if "pull_request_legs" in json.dumps(job.get("strategy") or {}) or "pull_request_legs" in text(job, where):
                    if name not in entries or not isinstance(entries[name], list):
                        refuse(where, "leg projection has no matching partial producer hold")
            for name, job in receipts.items():
                where = f"{caller}/{name}"
                needs = _needs(job)
                if any(producer not in jobs for producer in needs):
                    refuse(where, "receipt names a missing producer")
                # A planned output can legitimately gate a receipt. Give each referenced
                # output the literal it compares with for the successful baseline only.
                outputs = {producer: {} for producer in needs}
                for producer, output, value in re.findall(
                        r"needs\.([\w-]+)\.outputs\.([\w-]+)\s*==\s*'([^']*)'", text(job, where)):
                    if producer in outputs:
                        outputs[producer][output] = value

                def dependencies(skipped):
                    return {producer: {"result": "skipped" if producer in skipped else "success",
                                       "outputs": {} if producer in skipped else outputs[producer]}
                            for producer in needs}

                baseline = context(inputs, needs=dependencies(set()))
                if not evaluate(job, baseline, where):
                    refuse(where, "receipt or aggregate gate suppresses successful producers on a pull request")
                all_skipped = context(inputs, needs=dependencies(set(needs)))
                if len(needs) == 1 and evaluate(job, all_skipped, where):
                    refuse(where, "receipt gate can run when all producers skipped")
                if (any(producer not in held_jobs for producer in needs)
                        and not evaluate(job, context(inputs, needs=dependencies(set(needs) & held_jobs)), where)):
                    refuse(where, "receipt or aggregate gate suppresses admitted work because another producer is held")
                condition = text(job, where)
                explicit_failure_gate = (re.search(r"\b(?:always|cancelled)\s*\(", condition, re.I)
                                         and not re.search(r"\b(?:success|failure)\s*\(", condition, re.I))
                if explicit_failure_gate:
                    for producer in needs:
                        failed = dependencies(set())
                        failed[producer]["result"] = "failure"
                        if not evaluate(job, context(inputs, needs=failed), where):
                            refuse(where, f"explicit receipt status gate suppresses evaluation after {producer} failed")

    adjusted = dict(raw_outputs)
    held_back, pr_legs, held_names = {}, {}, {}
    if event_fields.get("event_name") != "pull_request":
        return {"policy": policy, "outputs": adjusted, "held_back": held_back,
                "pull_request_legs": pr_legs, "held_names": held_names}
    try:
        reached = json.loads(raw_outputs.get("bazel_units", "{}"))
    except (TypeError, ValueError) as error:
        refuse("bazel_units", f"cannot read raw reach: {error}")
    if not isinstance(reached, dict):
        refuse("bazel_units", "raw reach is not an object")

    def reached_legs(caller, job, full=None):
        units = _producer_units(job, caller)
        if caller in classified["always_run"]:
            return set(full or [leg for legs in units.values() for leg in legs] or [1])
        if units:
            physical = {leg for (_, unit) in units for leg in reached.get(caller, {}).get(unit, [])}
            return {value for number, value in enumerate(full, 1) if number in physical} if full else physical
        if caller in native:
            return set(full or [1])
        return set(full or [1]) if reached.get(caller) else set()

    for caller, hold in policy.items():
        output = selected.get(caller)
        if hold is None:
            if raw_outputs.get(output) == "true" or reached.get(caller):
                held_back[caller] = None
            adjusted[output] = "false"
            continue
        jobs = active_jobs[caller]
        projection = {}
        for name, held in hold.items():
            full, fast = partial.get(caller, {}).get(name, (None, None))
            legs = reached_legs(caller, jobs[name], full)
            if held is None:
                if legs:
                    projection[name] = None
            else:
                selected_legs = [leg for leg in full if leg in legs]
                withheld = [leg for leg in selected_legs if leg in held]
                admitted = [leg for leg in selected_legs if leg in fast]
                if withheld:
                    projection[name] = withheld
                if admitted:
                    pr_legs.setdefault(caller, {})[name] = admitted
        for receipt in derived.get(caller, ()):
            if any(producer in projection for producer in _needs(jobs[receipt])):
                projection[receipt] = None
        if projection:
            held_back[caller] = projection
        if output is not None and caller not in native:
            fast_work = False
            for name, job in jobs.items():
                if name in derived.get(caller, ()) or (name in hold and hold[name] is None):
                    continue
                units = _producer_units(job, caller)
                if name in partial.get(caller, {}):
                    fast_work |= name in pr_legs.get(caller, {})
                elif units:
                    fast_work |= bool(reached_legs(caller, job))
                elif not _needs(job):
                    fast_work |= bool(reached.get(caller))
            adjusted[output] = "true" if raw_outputs.get(output) == "true" and fast_work else "false"
    # Render each held item's GitHub name from the workflows read above, so ci-ok reads none.
    # Jobs follow the sorted held_back output. A matrix resolves as a merge group would run it
    # over this answer's raw reach, with held legs in place of the one axis a partial hold names.
    for caller, jobs in sorted(held_back.items()):
        if jobs is None:
            held_names[caller] = [caller]
            continue
        path = callers[caller]["uses"].removeprefix("./")
        workflow = document(path)
        inputs = inputs_for(caller, path)
        name_context = context(inputs, units=reached)
        matrix_context = context(inputs, event="merge_group", units=reached)
        rendered = []
        try:
            for job_id, legs in sorted(jobs.items()):
                job = workflow["jobs"][job_id]
                matrix = (job.get("strategy") or {}).get("matrix")
                if matrix is None:
                    rows = [{}]
                else:
                    if legs is not None:
                        axes = [key for key in matrix if key not in ("include", "exclude")]
                        if len(axes) != 1:
                            raise Refused(f"{caller}/{job_id}: held legs need one matrix axis")
                        matrix = dict(matrix, **{axes[0]: legs})
                    rows, unresolved = resolved_matrix(matrix, Evaluator(matrix_context))
                    if unresolved:
                        raise Refused(f"{caller}/{job_id}: cannot resolve held matrix: {unresolved}")
                for row in rows:
                    name = known(interpolate(job.get("name", job_id), Evaluator(dict(name_context, matrix=row))))
                    rendered.append(f"{caller} / {name}")
        except (Refused, IndexError, TypeError, ValueError) as error:
            refuse(caller, f"cannot render held names: {error}")
        held_names[caller] = rendered
    return {"policy": policy, "outputs": adjusted, "held_back": held_back,
            "pull_request_legs": pr_legs, "held_names": held_names}
