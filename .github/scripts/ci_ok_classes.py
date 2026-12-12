"""ci-ok's classes and the checked measured pull-request placement policy.

The policy reader keeps concrete producer/leg holds, the measured reading of each job and leg
they cover, fast siblings, permanent guards and receipt dependencies. Configured populations
supply source identities. Merge groups and trains request the complete eligible population.
"""

import json
import re
import subprocess
from pathlib import Path

PROGRAM = Path(__file__).resolve().parent / "ci-ok-classes.jq"
SELECT_READ = re.compile(r"steps\.select\.outputs\.([A-Za-z0-9_-]+)", re.I)


class Unreadable(Exception):
    """The workflow classes or measured placement policy could not be read safely."""


def classes(document: dict, program: Path = PROGRAM) -> dict:
    """A workflow's selected_by, pull_request_only, pull_request_on_schedule, merge_group_only,
    always_run and unclassified, loaded with yaml.safe_load. A key YAML 1.1 reads as a boolean
    (`on:`) is written as JSON's "true", which the program never reads."""
    try:
        done = subprocess.run(["jq", "-c", "-f", str(program)], input=json.dumps(document, default=str),
                              capture_output=True, text=True, check=False)
    except OSError as error:
        raise Unreadable(f"jq could not be started: {error}") from error
    if done.returncode != 0:
        raise Unreadable(done.stderr.strip() or f"jq exited {done.returncode}")
    return json.loads(done.stdout)


def select_reads(expression: str) -> set[str]:
    return {name.lower() for name in SELECT_READ.findall(str(expression))}


def native_fallbacks(document: dict, classified: dict) -> dict:
    selected = classified["selected_by"]
    outputs = (document.get("jobs", {}).get("changes") or {}).get("outputs") or {}
    return {job: output for job, output in selected.items()
            if output in outputs and output.lower() not in select_reads(outputs[output])}


HELD_BACK_POLICY = ".github/ci/pull-request-held-back.json"
ROUTER = ".github/workflows/ci.yaml"
LOCAL_WORKFLOW = "./.github/workflows/"
PR_GUARD = "github.event_name != 'pull_request'"
STATUS_CALL = re.compile(r"\b(?:always|success|failure|cancelled)\s*\(", re.I)


def _producer_units(job, caller=None):
    """The catalog's source-unit/leg identities attached to this concrete executor."""
    units = {}
    for source, legs in job.get("_configured_units", {}).items():
        owner, unit = source.split("/", 1)
        if caller is None or owner == caller:
            units[(owner, unit)] = legs
    return units


def _needs(job):
    given = job.get("needs") or []
    return [given] if isinstance(given, str) else list(given)


def pull_request_held_back(checkout, event_fields, raw_outputs):
    """Validate the actual measured policy and project concrete producers, legs and receipts.

    Each caller of the policy maps to its hold and its readings. The hold is null, which holds
    the whole caller, or an object of its jobs, each null (the whole job) or the matrix values of
    its held legs; every guard, matrix and projection reads only the holds, and the result's
    "policy" is the holds alone. The readings give each concrete job and matrix leg those holds
    cover its own measured pull-request p90, a whole number of seconds over 600. A receipt and a
    job that runs on no pull request have none, and nothing the holds do not cover has one.
    It reads catalog-owned executor identities. No target membership is copied into policy,
    and no projection escapes before validation succeeds. Each receipt must admit successful
    producers and their planned outputs on a pull request even while policy holds those
    producers, so it returns automatically when a producer is released.
    """
    import yaml
    from workflow_expressions import Evaluator, Refused, interpolate, runs, tokens, truthy, workflow_inputs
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
        catalog = json.loads((root / ".github/ci/configurations.json").read_text())
    except (OSError, ValueError) as error:
        refuse(HELD_BACK_POLICY, f"cannot read JSON policy/catalog: {error}")
    if not isinstance(policy, dict):
        refuse(HELD_BACK_POLICY, "expected an object of caller holds")

    # Each caller maps to {"held": <hold>, "readings": <readings>}. The hold is null, which holds
    # the whole caller, or an object of its jobs, each null (the whole job) or a nonempty array of
    # the matrix values of its held legs. The readings are an object keyed by job: a number of
    # seconds for a covered job without legs, and for a job with held legs an object of numbers
    # keyed by each leg's matrix value written as a string. Placement reads only the holds; the
    # readings are checked once the jobs and legs the holds cover are known.
    holds, readings = {}, {}
    for caller, entry in policy.items():
        if entry is None or (isinstance(entry, dict) and not {"held", "readings"} & set(entry)):
            refuse(caller, 'is a bare hold, a form that carries no reading: expected {"held": <hold>, "readings": <readings>}')
        if not isinstance(entry, dict) or set(entry) != {"held", "readings"}:
            refuse(caller, 'expected an object of exactly "held" and "readings"'
                   + (f", not of {sorted(entry)}" if isinstance(entry, dict) else ""))
        holds[caller] = entry["held"]
        readings[caller] = entry["readings"]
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
            for configuration in catalog["configurations"]:
                executor = configuration["executor"]
                if executor["workflow"] != path:
                    continue
                if executor["job"] not in loaded["jobs"]:
                    refuse(path, f"missing catalog executor {executor['job']}")
                units = loaded["jobs"][executor["job"]].setdefault("_configured_units", {})
                for pattern_set in configuration["pattern_sets"]:
                    units[pattern_set["from"]] = list(range(1, len(executor["matrix"]) + 1))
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

    guard_tokens = tokens(PR_GUARD)

    def guard(job, where, projected=False):
        try:
            terms = top_level_conjuncts(job.get("if", ""))
            found = []
            for term in terms or []:
                if tokens(term) == guard_tokens:
                    found.append(None)
                    continue
                match = re.fullmatch(r"inputs\.job\s*!=\s*'([^']+)'\s*\|\|\s*github\.event_name\s*!=\s*'pull_request'", term)
                if match:
                    found.append(match[1])
            items = tokens(text(job, where))
            mentions = any(items[at:at + len(guard_tokens)] == guard_tokens for at in range(len(items)))
            if mentions and not found and not projected:
                refuse(where, "pull-request guard is not a top-level conjunct")
            if len(found) > 1:
                refuse(where, "repeated pull-request guards")
            return found
        except (ConditionError, Refused) as error:
            refuse(where, f"cannot read guard: {error}")

    for caller, hold in holds.items():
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
        expected = caller in holds and holds[caller] is None
        if found != ([None] if expected else []):
            refuse(caller, "caller guard disagrees with policy" if found else "missing caller guard")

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
        return {"inputs": {**inputs, "ci-ok-changes": json.dumps({"result": result, "outputs": outputs})},
                "github": {"event_name": event, "run_attempt": "1", "event": {"pull_request": {"draft": False}}},
                "needs": needs or {}}

    def evaluate(job, ctx, where):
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

    def applicable(job, inputs, where):
        try:
            for term in top_level_conjuncts(job.get("if", "")) or []:
                names = [value for kind, value in tokens(term) if kind == "name"]
                if names and all(name.lower() in ("inputs.job", "inputs.lane") for name in names):
                    if not Evaluator({"inputs": inputs}).evaluate(term):
                        return False
        except (ConditionError, Refused, IndexError) as error:
            refuse(where, f"cannot read caller input mode: {error}")
        return True

    def is_receipt(job):
        needs = _needs(job)
        actions = [str(step.get("uses", "")).split("@")[0]
                   for step in job.get("steps") or [] if isinstance(step, dict)]
        downloads = "actions/download-artifact" in actions or "./.github/actions/ci-unit-result" in actions
        return bool(needs and not _producer_units(job) and not job.get("outputs") and downloads
                    and (len(needs) > 1 or "actions/upload-artifact" not in actions))

    def runs_on_no_pull_request(job, where):
        """Whether a top-level conjunct of the job's `if:` that reads only github.event_name, other
        than the pull-request hold guard, is false on a pull request. Such a job has no
        pull-request reading. The caller-qualified hold guard also reads inputs.job, so it is never
        such a conjunct."""
        try:
            for term in top_level_conjuncts(job.get("if", "")) or []:
                items = tokens(term)
                names = {value.lower() for kind, value in items if kind == "name"}
                if (items != guard_tokens and names == {"github.event_name"}
                        and not truthy(Evaluator({"github": {"event_name": "pull_request"}}).evaluate(term))):
                    return True
        except (ConditionError, Refused, IndexError) as error:
            refuse(where, f"cannot read event condition: {error}")
        return False

    def leg_key(value):
        return value if isinstance(value, str) else json.dumps(value)

    def covered(caller, jobs, active, inputs, hold):
        """The concrete jobs the caller's hold covers that run on a pull request, each to None or
        to its legs keyed by matrix value: a whole caller covers its active jobs other than
        receipts, and a whole matrix job covers each leg of its full matrix."""
        entries = {name: None for name, job in active.items() if not is_receipt(job)} if hold is None else hold
        found = {}
        for name, held in entries.items():
            where = f"{caller}/{name}"
            if runs_on_no_pull_request(jobs[name], where):
                continue
            matrix = (jobs[name].get("strategy") or {}).get("matrix")
            if held is None and matrix is not None:
                if not isinstance(matrix, dict) or len(matrix) != 1 or "include" in matrix or "exclude" in matrix:
                    refuse(where, "a held matrix job requires exactly one matrix key to name its legs' readings")
                try:
                    held = interpolate(next(iter(matrix.values())),
                                       Evaluator(context(inputs, event="merge_group", result="failure")))
                except (Refused, IndexError, TypeError, ValueError) as error:
                    refuse(where, f"cannot read full matrix: {error}")
                if not isinstance(held, list) or not held:
                    refuse(where, f"full matrix {held!r} is not a nonempty array")
            found[name] = None if held is None else [leg_key(value) for value in held]
        return found

    def reading(where, value):
        """A hold stands only while its job's pull-request p90 is over 10 minutes, so each reading
        is that measured p90: a whole number of seconds over 600."""
        if type(value) is not int:
            refuse(where, f"reading {json.dumps(value)} is not a whole number of seconds")
        if value <= 600:
            refuse(where, f"reading {value} s is not over 600 s (10 minutes)")

    def check_readings(caller, path, jobs, active, inputs, hold):
        """Each concrete job and leg the caller's hold covers has its own reading, and nothing else
        has one."""
        given = readings[caller]
        if not isinstance(given, dict):
            refuse(caller, "readings: expected an object keyed by job")
        cover = covered(caller, jobs, active, inputs, hold)
        for name, value in given.items():
            where = f"{caller}/{name}"
            if name not in cover:
                if name not in active:
                    why = f"a job not admitted by {path} under this caller's inputs"
                elif is_receipt(active[name]):
                    why = "a receipt, which carries none: its placement is derived from its producers"
                elif runs_on_no_pull_request(active[name], where):
                    why = "a job that runs on no pull request"
                else:
                    why = "a job the holds do not cover"
                refuse(where, f"reading for {why}")
            legs = cover[name]
            if legs is None:
                if isinstance(value, dict):
                    refuse(where, "a job without legs takes one reading, not an object of leg readings")
                reading(where, value)
                continue
            if not isinstance(value, dict):
                refuse(where, f"a job with legs takes an object of leg readings keyed by {legs}, not {json.dumps(value)}")
            for leg, seconds in value.items():
                if leg not in legs:
                    refuse(f"{where}/{leg}", f"reading for a leg the holds do not cover; its held legs are {legs}")
                reading(f"{where}/{leg}", seconds)
            for leg in legs:
                if leg not in value:
                    refuse(f"{where}/{leg}", "held leg has no reading")
        for name in cover:
            if name not in given:
                refuse(f"{caller}/{name}", "held job has no reading")

    partial, derived, active_jobs = {}, {}, {}
    for path, owners in workflow_owners.items():
        jobs = document(path)["jobs"]
        for caller in owners:
            inputs = workflow_inputs(document(path), callers[caller].get("with") or {}, {})
            active = {name: job for name, job in jobs.items() if applicable(job, inputs, f"{path} job {name}")}
            active_jobs[caller] = active
            hold = holds.get(caller, {})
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
            held_jobs = {name for name in active if (hold is None and not is_receipt(active[name]))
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
                    owner_hold = holds.get(owner)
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
                where = f"{path} job {name} (caller {caller})"
                needs = _needs(job)
                if any(producer not in jobs for producer in needs):
                    refuse(where, "receipt names a missing producer")
                outputs = {producer: {} for producer in needs}
                for producer, output, value in re.findall(r"needs\.([\w-]+)\.outputs\.([\w-]+)\s*==\s*'([^']*)'", text(job, where)):
                    if producer in outputs:
                        outputs[producer][output] = value

                def dependencies(skipped):
                    return {producer: {"result": "skipped" if producer in skipped else "success",
                                       "outputs": {} if producer in skipped else outputs[producer]} for producer in needs}
                baseline = context(inputs, needs=dependencies(set()))
                if not evaluate(job, baseline, where):
                    refuse(where, f"receipt or aggregate gate suppresses successful producers {', '.join(needs)} on a pull request")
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
            if caller in holds:
                check_readings(caller, path, jobs, active, inputs, hold)

    adjusted = dict(raw_outputs)
    held_back, pr_legs = {}, {}
    if event_fields.get("event_name") != "pull_request":
        return {"policy": holds, "readings": readings, "outputs": adjusted, "held_back": held_back,
                "pull_request_legs": pr_legs}
    try:
        reached = json.loads(raw_outputs["bazel_units"])
    except (KeyError, TypeError, ValueError) as error:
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

    for caller, hold in holds.items():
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
    return {"policy": holds, "readings": readings, "outputs": adjusted, "held_back": held_back,
            "pull_request_legs": pr_legs}


def main():
    import argparse
    import sys
    import yaml
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--configured-plan", action="store_true", required=True)
    parser.add_argument("--root", type=Path, required=True)
    parser.add_argument("--event", required=True)
    parser.add_argument("--event-path", required=True)
    args = parser.parse_args()
    outputs = None
    try:
        outputs = json.load(sys.stdin)
        if args.event in ("pull_request", "workflow_dispatch"):
            json.loads(Path(args.event_path).read_text())
        router = yaml.safe_load((args.root / ROUTER).read_text())
        inventory = json.loads(outputs["bazel_units"])
        for caller, output in classes(router)["selected_by"].items():
            if caller in inventory:
                outputs[output] = "true"
            else:
                outputs.setdefault(output, "false")
        projection = pull_request_held_back(args.root, {"event_name": "pull_request" if args.event == "local" else args.event}, outputs)
        projected = projection["outputs"]
        projected["held_back"] = json.dumps(projection["held_back"], separators=(",", ":"))
        projected["pull_request_legs"] = json.dumps(projection["pull_request_legs"], separators=(",", ":"))
        print(json.dumps({"outputs": projected}))
    except (Unreadable, OSError, ValueError, KeyError, TypeError) as error:
        # A valid query manifest may still run its full work while planning/ci-ok fail.
        # Permanent PR guards and checked fast-only fallbacks remain the safety boundary.
        print(json.dumps({"outputs": outputs, "error": str(error)}))
        print(f"configured placement: {error}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
