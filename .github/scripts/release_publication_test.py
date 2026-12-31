from collections import Counter
from dataclasses import dataclass
from pathlib import Path
import copy
import hashlib
import json
import os
import re
import shlex
import shutil
import subprocess
import unittest
from tempfile import TemporaryDirectory
from unittest.mock import patch

import changelog_publication as guard
from changelog_publication import (
    check_artifacts, check_boundary_census, check_census, check_checkout, check_context, check_expressions,
    check_forwarding, check_own, guard_inputs, load_workflows, own_fields, publication_inventory, require, run_helpers,
)
from release_workflows_test import (
    FAMILIES, IMAGE_DIGEST, PROVIDER_VERSION, SCRIPTS, WORKER_IMAGE, WORKFLOWS,
    ReleaseWorkflowTestCase, WorkflowRun, load_version_args, load_workflow,
)


PLANNING = "dispatch-grant-backfill.yaml"
WORKFLOWS_BY_SITE = ("worker-image.yaml", "release-envoy-listener.yaml", "release-envoy-infra.yaml")
WORKFLOW_NAMES = (PLANNING, "release.yaml", *WORKFLOWS_BY_SITE)
WORKER, LISTENER, INFRA = WORKFLOWS_BY_SITE
NOTICE_ACTION = ".github/actions/worker-notice-sources/action.yml"
RUNFILES = SCRIPTS.parent.parent
SITES = {
    "legion": (0, "publish_worker", "legion_release", "legion_release_files"),
    "legion_envoy": (1, "publish", "listener_release", "listener_checksums"),
    "pi_envoy": (0, "publish", "pi_envoy_release", None),
    "pi_legion": (0, "publish", "pi_legion_release", None),
    "pi_dispatch": (0, "publish", "pi_dispatch_release", None),
    "claude_envoy": (0, "publish", "claude_release", None),
    "envoy_infra": (2, "publish", "infra_release", "infra_release_files"),
}
CALLER_JOBS = ("publish", "envoy_publish", "infra_publish")
FALSE_CONDITIONS = (("literal-false", False), ("constant-false", "${{ 1 == 2 }}"))
SOURCE_STEPS = {
    ("release.yaml", "image_source"): ("source",),
    ("worker-image.yaml", "publish"): ("source",),
    ("worker-image.yaml", "publish_worker"): ("source", "legion_source"),
    ("release-envoy-listener.yaml", "publish_indexes"): ("source",),
    ("release-envoy-listener.yaml", "publish"): ("source",),
    ("release-envoy-infra.yaml", "publish"): ("source",),
}
JOB_LABELS = {
    (PLANNING, "plan_releases"): "release planning job",
    (PLANNING, "reserve_releases"): "release reservation job",
    ("release.yaml", "plan_and_reserve"): "release caller must plan and reserve",
    ("worker-image.yaml", "publish"): "worker publishing job",
    ("worker-image.yaml", "publish_worker"): "Legion publishing job",
    ("release-envoy-listener.yaml", "publish_indexes"): "Listener commit-index job",
    ("release-envoy-listener.yaml", "publish"): "Listener release job",
    ("release-envoy-infra.yaml", "publish"): "infrastructure release job",
}


def step_named(job, name):
    [step] = [item for item in job["steps"] if item.get("id") == name]
    return step


def stop_before_current_output(source):
    call, newline, rest = source.partition("\n")
    assert newline and "release-current-source.sh" in call
    return call + "\nexit 0\n" + rest


def jobs_reached_by_needs(workflow, job_id):
    pending = [job_id]
    visited = set()
    while pending:
        name = pending.pop()
        if name in visited:
            continue
        visited.add(name)
        job = workflow["jobs"][name]
        yield name, job
        needs = job.get("needs", [])
        pending.extend([needs] if isinstance(needs, str) else needs)


def publication_jobs(fixtures, family):
    plan, _, release, publishers = fixtures
    index, publisher_job, _, _ = SITES[family]
    filename = WORKFLOWS_BY_SITE[index]
    for name, document, root in (
        (PLANNING, plan, "reserve_releases"),
        ("release.yaml", release, CALLER_JOBS[index]),
        (filename, publishers[index], publisher_job),
    ):
        for job_id, job in jobs_reached_by_needs(document, root):
            yield name, job_id, job


def job_diagnostic(filename, job_id):
    label = JOB_LABELS.get((filename, job_id))
    return rf"\b{job_id}\b" + (f"|{re.escape(label)}" if label else "")


def decoded_contract(root=RUNFILES):
    documents = load_workflows(*(root / ".github/workflows" / name for name in WORKFLOW_NAMES),
                               root / NOTICE_ACTION)
    return dict(zip(WORKFLOW_NAMES, documents[:-1], strict=True)), documents[-1]


def strings(node):
    if isinstance(node, str):
        yield node
    elif isinstance(node, dict):
        for value in node.values():
            yield from strings(value)
    elif isinstance(node, list):
        for value in node:
            yield from strings(value)


def producer_reads(documents, action):
    scopes = [(name, job_id, job) for name, doc in documents.items() for job_id, job in doc["jobs"].items()]
    scopes.append((NOTICE_ACTION, "runs", action))
    return [(f"{name}:{job_id}:{step_id}", output)
            for name, job_id, scope in scopes
            for text in strings(scope)
            for step_id, output in re.findall(r"\bsteps\.([\w-]+)\.outputs\.([\w-]+)", text)]


@dataclass
class WorkflowStepLocation:
    document: dict
    job_id: str | None
    steps: list
    index: int

    @property
    def step(self):
        return self.steps[self.index]

    @property
    def job(self):
        return self.document["jobs"][self.job_id] if self.job_id is not None else {}

    @property
    def earlier(self):
        return self.steps[:self.index]

    @property
    def checkouts(self):
        return [(i, step) for i, step in enumerate(self.earlier)
                if step.get("uses", "").startswith("actions/checkout@")]

    def location(self):
        return self.document, self.job_id, self.steps, self.index


def contract_sites(documents, action):
    sites = {}
    for name, document in documents.items():
        for job_id, job in document["jobs"].items():
            steps = job.get("steps", [])
            for index, step in enumerate(steps):
                identity = step.get("id", f"#{index}")
                path = str(step.get("with", {}).get("path", ""))
                upload = re.fullmatch(r"\$\{\{ runner\.temp \}\}/release-notes/([\w-]+)/release-notes\.md", path)
                if "id" not in step and upload and step.get("uses", "").startswith("actions/upload-artifact@"):
                    identity = f"upload[{upload[1]}]"
                sites[f"{name}:{job_id}:{identity}"] = WorkflowStepLocation(document, job_id, steps, index)
    for index, step in enumerate(action["runs"]["steps"]):
        if "id" in step:
            sites[f"{NOTICE_ACTION}:runs:{step['id']}"] = WorkflowStepLocation(
                action, None, action["runs"]["steps"], index
            )
    return sites


def locate_step(document, job_id, step_id):
    steps = document["jobs"][job_id]["steps"]
    [index] = [i for i, step in enumerate(steps) if step.get("id") == step_id]
    return WorkflowStepLocation(document, job_id, steps, index)


def artifact_walk(documents, visited=None):
    return check_artifacts(documents[PLANNING], publication_inventory(load_version_args()), documents["release.yaml"],
                           [documents[name] for name in WORKFLOWS_BY_SITE], visited=visited)


def contract_population(documents, action):
    sites = contract_sites(documents, action)
    reads = {}
    for key, output in producer_reads(documents, action):
        reads.setdefault(key, set()).add(output)
    with patch.object(guard, "when", wraps=guard.when) as checked:
        artifact_walk(documents)
    checked_objects = {id(call.args[0]) for call in checked.call_args_list}
    boundaries = {key for key, site in sites.items() if id(site.step) in checked_objects} - reads.keys()
    return sites, reads, boundaries


WORKFLOW_DEFAULT_FAULTS = {
    "workflow_defaults_shell_added": ("shell", "bash -c true {0}", "effective_shell"),
    "workflow_defaults_working_directory_added": ("working-directory", ".github", "effective_working_directory"),
}


def env_scopes(site):
    if site.job_id is None:
        return {"composite_step": site.step}
    return {"workflow": site.document, "job": site.job, "step": site.step}


def literal_outputs(program):
    outputs = set()
    for line in program.splitlines():
        if "GITHUB_OUTPUT" in line:
            quoted = " ".join(single or double for single, double in re.findall(r"'([^']*)'|\"([^\"]*)\"", line))
            outputs.update(re.findall(r"(?:^|\\n|')([A-Za-z_][A-Za-z0-9_-]*)=", quoted))
    return outputs


def applicable_faults(site, outputs, boundary):
    faults = {"if_false", "continue_on_error", "context_step_inserted"}
    step, job = site.step, site.job
    if "run" in step:
        program = step["run"]
        faults.update(("exit0_head", "leading_nbsp", "trailing_bytes_changed", "shell_sh", "working_directory_changed"))
        if len(program.splitlines()) > 1:
            faults.add("exit0_after_line1")
        if boundary:
            faults.add("shell_bash_c_true")
        else:
            faults.update(("clear_output_after_write", "extra_key_outside_allowed", "shell_python", "shell_bash_toggle"))
            if outputs & literal_outputs(program):
                faults.add("rename_literal_key")
    else:
        faults.update(("uses_ref_changed", "with_binding_changed"))
    if boundary:
        faults.add("step_key_added")
    else:
        faults.add("if_one_eq_two")
        if step.get("if"):
            faults.add("step_if_weakened")
    if site.job_id is not None:
        faults.update(("job_container_added", "job_continue_on_error", *WORKFLOW_DEFAULT_FAULTS))
    if job.get("if"):
        faults.add("job_if_weakened")
    for scope, mapping in env_scopes(site).items():
        faults.add(f"env_{scope}_key_added")
        if mapping.get("env"):
            faults.update((f"env_{scope}_value_rebound", f"env_{scope}_key_deleted"))
    if site.checkouts:
        faults.add("context_checkout_ref_changed")
    if not boundary and len(site.checkouts) >= 2:
        faults.add("context_checkouts_swapped")
    for field in ("if", "with"):
        if any(field in step for step in site.earlier):
            faults.add(f"context_predecessor_{field}_changed")
    return faults


def plant_run_fault(step, fault, outputs):
    program = step["run"]
    first, _, rest = program.partition("\n")
    if fault == "rename_literal_key":
        key = min(outputs & literal_outputs(program))
        step["run"], replacements = re.subn(rf"(?:(?<![\w-])|(?<=\\n)){re.escape(key)}=", "fixture_other_output=", program)
        assert replacements
    else:
        step["run"] = {
            "exit0_head": "exit 0\n" + program,
            "exit0_after_line1": first + "\nexit 0\n" + rest,
            "clear_output_after_write": program + '\n: > "$GITHUB_OUTPUT"\n',
            "leading_nbsp": "\u00a0" + program,
            "trailing_bytes_changed": program + "\n",
            "extra_key_outside_allowed": program + '\nprintf "fixture_extra_output=true\\n" >> "$GITHUB_OUTPUT"\n',
        }[fault]
    return "run"


def plant_context_fault(site, fault):
    if fault == "context_step_inserted":
        position = len(site.earlier)
        site.steps.insert(position, {"name": "Fixture predecessor", "run": ":"})
        site.index += 1
    elif fault == "context_checkout_ref_changed":
        position, checkout = site.checkouts[0]
        checkout.setdefault("with", {})["ref"] = "refs/heads/fixture"
    elif fault == "context_checkouts_swapped":
        (position, left), (_, right) = site.checkouts[:2]
        left["with"], right["with"] = right["with"], left["with"]
    else:
        field = fault.split("_")[2]
        position, step = next((i, step) for i, step in enumerate(site.earlier) if field in step)
        if field == "if":
            step["if"] = False
        else:
            step["with"]["fixture-input"] = "fixture"
    return position


def weaken(condition):
    if condition.startswith("${{") and condition.endswith("}}"):
        condition = condition[3:-2].strip()
    return f"${{{{ ({condition}) || true }}}}"


def plant_fault(site, fault, outputs):
    step, job = site.step, site.job
    if fault in WORKFLOW_DEFAULT_FAULTS:
        name, value, effective = WORKFLOW_DEFAULT_FAULTS[fault]
        job_defaults = job.get("defaults", {}).get("run", {})
        site.document["defaults"] = {"run": {name: value}}
        return "workflow_defaults" if name in step or name in job_defaults else effective
    if fault.startswith("context_"):
        position = plant_context_fault(site, fault)
        previous = site.steps[position]
        name = previous.get("id") or previous.get("name") or previous.get("uses") or "run"
        return f"context differs at position {position} ({name})"
    if fault.startswith("env_"):
        scope, change = fault.removeprefix("env_").rsplit("_", 2)[0], fault.rsplit("_", 2)[-2:]
        mapping = env_scopes(site)[scope].setdefault("env", {})
        if change == ["key", "added"]:
            mapping["FIXTURE_EXTRA"] = "fixture"
        elif change == ["key", "deleted"]:
            del mapping[next(iter(mapping))]
        else:
            key = next(iter(mapping))
            mapping[key] = str(mapping[key]) + " fixture"
        return f"env.{scope.removeprefix('composite_')}"
    if fault.startswith("shell_"):
        if fault == "shell_bash_toggle" and "shell" in step:
            del step["shell"]
        else:
            step["shell"] = {"shell_sh": "sh", "shell_python": "python", "shell_bash_toggle": "bash",
                             "shell_bash_c_true": "bash -c true {0}"}[fault]
        return "shell"
    if fault == "uses_ref_changed":
        address, separator, _ = step["uses"].partition("@")
        step["uses"] = address + separator + ("fixture" if separator else "-fixture")
        return "uses"
    if fault == "with_binding_changed":
        values = step.setdefault("with", {})
        key = next(iter(values), "fixture-input")
        values[key] = "fixture"
        return "with"
    changes = {
        "if_false": (step, "if", False),
        "if_one_eq_two": (step, "if", "${{ 1 == 2 }}"),
        "continue_on_error": (step, "continue-on-error", True),
        "working_directory_changed": (step, "working-directory", ".fixture"),
        "step_key_added": (step, "timeout-minutes", 1),
        "job_continue_on_error": (job, "continue-on-error", True),
        "job_container_added": (job, "container", "example/fixture:1"),
    }
    if fault in changes:
        mapping, key, value = changes[fault]
        mapping[key] = value
        return {"step_key_added": "step_sha256", "working_directory_changed": "working_directory",
                "job_continue_on_error": "job_continue_on_error", "job_container_added": "job_container"}.get(
                    fault, key.replace("-", "_"))
    if fault in ("step_if_weakened", "job_if_weakened"):
        mapping = step if fault.startswith("step") else job
        mapping["if"] = weaken(mapping["if"])
        return "if" if mapping is step else "job_if"
    return plant_run_fault(step, fault, outputs)


def assert_pairs(expected, exercised):
    missing, unexpected = expected - exercised, exercised - expected
    if missing or unexpected:
        raise AssertionError(f"missing pairs {sorted(missing)}; unexpected pairs {sorted(unexpected)}")


def own_message(key, field, boundary=False):
    label = "publication boundary record" if boundary else "producer record"
    return f"{key}: {field} differs from the {label}"


def replace_once(source, before, after):
    if source.count(before) != 1:
        raise AssertionError(f"Expected one occurrence of {before!r}")
    return source.replace(before, after, 1)


def replace_in_scope(source, start, stop, before, after):
    prefix, found_start, tail = source.partition(start)
    scope, found_stop, suffix = tail.partition(stop)
    if not (found_start and found_stop):
        raise AssertionError((start, stop))
    return prefix + found_start + replace_once(scope, before, after) + found_stop + suffix


def listener_program_line(source):
    start = source.index("        id: listener\n")
    line = re.search(r"^        run: '.*'$", source[start:], re.MULTILINE)
    if not line:
        raise AssertionError("Listener index command must be a single-quoted scalar")
    return source[:start + line.start()], line[0], source[start + line.end():]


MATRIX_CASES = ("M1", "M2", "M3", "M4", "M5")


def plant_matrix_fault(documents, case):
    filename, job_id, step_id = {
        "M4": ("release.yaml", "legion_build", None),
        "M5": ("release.yaml", "loadtest_image_build", "loadtest_recipe"),
    }.get(case, (PLANNING, "plan_releases", "contract_order"))
    job = documents[filename]["jobs"][job_id]
    step = step_named(job, step_id) if step_id is not None else None
    key = f"{filename}:{job_id}:{step_id or '#3'}"
    direct = f"{key}: matrix reference in a producer step"
    changed = [filename]
    if case == "M4":
        job["outputs"] = {"stamp": "v1:fixture"}
        documents[WORKER]["jobs"]["publish_worker"]["steps"].append({
            "env": {"STAMP": "${{ fromJSON(inputs.builds).legion_build.outputs.stamp }}"}, "run": ":",
        })
        changed.append(WORKER)
        direct = f"release.yaml:{job_id}: matrix job declares job output stamp"
        field = "job_outputs"
    elif case == "M1":
        step["if"] = "matrix.target == 'linux/amd64'"
        field = "if"
    elif case == "M2":
        step.setdefault("env", {})["TARGET"] = "${{ matrix.target }}"
        field = "env.step"
    else:
        expression = "${{ matrix.target }}" if case == "M3" else "${{ matrix.arch }}"
        step["run"] += f'echo "{expression}"\n'
        field = "run"
    return changed, direct, own_message(key, field, case == "M4")


class ReleasePublicationWiringTest(unittest.TestCase):
    def fixtures(self):
        return copy.deepcopy((load_workflow(PLANNING), publication_inventory(load_version_args()),
                              load_workflow("release.yaml"), [load_workflow(name) for name in WORKFLOWS_BY_SITE]))

    def test_producer_census_matches_decoded_consumer_reads(self):
        documents, action = decoded_contract()
        reads = producer_reads(documents, action)
        counts = Counter(key.split(":", 1)[0] for key, _ in reads)
        pairs = Counter(key.split(":", 1)[0] for key, _ in set(reads))
        self.assertEqual(counts, dict(zip((*WORKFLOW_NAMES, NOTICE_ACTION), (44, 47, 50, 50, 13, 7), strict=True)))
        self.assertEqual(pairs, dict(zip((*WORKFLOW_NAMES, NOTICE_ACTION), (20, 32, 11, 15, 5, 4), strict=True)))
        expected = {}
        for key, output in reads:
            expected.setdefault(key, set()).add(output)
        self.assertEqual(len(expected), 49)
        self.assertEqual(check_census(documents, action), expected)

    def test_census_requires_a_record_for_each_writer_and_a_read_for_each_record(self):
        key = "fixture.yaml:fixture:producer"
        job = {"steps": [{"id": "producer", "run": ":"}]}
        documents = {"fixture.yaml": {"jobs": {"fixture": job}}}
        self.assertRaisesRegex(ValueError, "^census enumerated nothing$", check_census, documents, {}, {})
        job["steps"].append({"env": {"VALUE": "${{ steps.producer.outputs.value }}"}})
        self.assertRaisesRegex(ValueError, "^" + re.escape(f"unpinned publication output writer {key}") + "$",
                               check_census, documents, {}, {})
        self.assertRaisesRegex(ValueError, "^stale producer record fixture$", check_census,
                               documents, {}, {key: {}, "fixture": {}})
        self.assertEqual(check_census(documents, {}, {key: {}}), {key: {"value"}})

    def test_forwarded_output_census_resolves_to_step_writers(self):
        documents, action = decoded_contract()
        reads = set(producer_reads(documents, action))
        release = documents["release.yaml"]["jobs"]
        patterns = {
            "needs": r"\bneeds\.([\w-]+)\.outputs\.([\w-]+)",
            "builds": r"\bfromJSON\(inputs\.builds\)\.([\w-]+)\.outputs\.([\w-]+)",
        }
        counts, writers = Counter(), set()
        for name, doc in documents.items():
            for job in doc["jobs"].values():
                for text in strings(job):
                    for kind, pattern in patterns.items():
                        for job_id, output in re.findall(pattern, text):
                            origin, consumer = name, job
                            if kind == "builds":
                                [consumer] = [caller for caller in release.values()
                                              if caller.get("uses") == f"./.github/workflows/{name}"
                                              and caller.get("with", {}).get("builds") == "${{ toJSON(needs) }}"]
                                origin = "release.yaml"
                            needs = consumer["needs"]
                            self.assertIn(job_id, [needs] if isinstance(needs, str) else needs)
                            producer = documents[origin]["jobs"][job_id]
                            if "uses" in producer:
                                origin = producer["uses"].rsplit("/", 1)[1]
                                forwarded = documents[origin]["on"]["workflow_call"]["outputs"][output]["value"]
                                target = re.fullmatch(r"\$\{\{\s*jobs\.([\w-]+)\.outputs\.([\w-]+)\s*\}\}", forwarded)
                                self.assertIsNotNone(target, forwarded)
                                job_id, output = target.groups()
                                producer = documents[origin]["jobs"][job_id]
                            binding = producer["outputs"][output]
                            target = re.fullmatch(r"\$\{\{\s*steps\.([\w-]+)\.outputs\.([\w-]+)\s*\}\}", binding)
                            self.assertIsNotNone(target, binding)
                            step, field = target.groups()
                            writer = (f"{origin}:{job_id}:{step}", field)
                            self.assertIn(writer, reads)
                            writers.add(writer)
                            counts[kind] += 1
        self.assertEqual(counts, {"needs": 90, "builds": 72})
        self.assertEqual(len(writers), 26)
        self.assertEqual(len({key for key, _ in writers}), 15)

    def test_boundary_census_matches_the_publication_condition_walk(self):
        documents, action = decoded_contract()
        sites, producers, boundaries = contract_population(documents, action)
        visited = []
        self.assertEqual(set(artifact_walk(documents, visited)), set(SITES))
        visit_ids = {id(item) for item in visited}
        checked = {key for key, site in sites.items() if id(site.step) in visit_ids}
        self.assertEqual(len(checked), 99)
        self.assertEqual(sum(id(job) in visit_ids for doc in documents.values() for job in doc["jobs"].values()), 30)
        self.assertEqual(len(checked & producers.keys()), 22)
        self.assertEqual(checked - producers.keys(), boundaries)
        self.assertEqual(Counter(key.rsplit(":", 1)[0] for key in boundaries), {
            f"{PLANNING}:plan_releases": 7, f"{WORKER}:publish": 27, f"{WORKER}:publish_worker": 13,
            f"{LISTENER}:publish": 6, f"{LISTENER}:publish_indexes": 3, f"{INFRA}:publish": 7,
            "release.yaml:merge_proofs_docker": 2, "release.yaml:legion_build": 4,
            "release.yaml:infra_build": 5, "release.yaml:infra_check": 3,
        })
        check_boundary_census(documents, visited)

    def test_boundary_census_rejects_empty_unpinned_stale_and_overlapping_steps(self):
        key = "fixture.yaml:fixture:publisher"
        step = {"id": "publisher", "run": ":"}
        documents = {"fixture.yaml": {"jobs": {"fixture": {"steps": [step]}}}}
        for visited, producers, boundaries, message in (
            ([], {}, {key: {}}, "publication boundary census enumerated nothing"),
            ([step], {}, {}, f"unpinned publication boundary step {key}"),
            ([step], {}, {key: {}, "fixture": {}}, "stale publication boundary record fixture"),
            ([step], {key: {}}, {key: {}}, f"publication boundary record {key} is also a producer record"),
        ):
            with self.subTest(message=message):
                self.assertRaisesRegex(ValueError, "^" + re.escape(message) + "$", check_boundary_census,
                                       documents, visited, producers, boundaries)
        check_boundary_census(documents, [step], {}, {key: {}})

    def assert_contract_mutations(self, *, boundary, pair_count, missing, unexpected, default_counts):
        documents, action = decoded_contract()
        sites, producers, boundaries = contract_population(documents, action)
        population = boundaries if boundary else producers.keys()
        records, label = ((guard.PUBLICATION_BOUNDARIES, "publication boundary record") if boundary
                          else (guard.PRODUCER_RECORDS, "producer record"))
        expected = {(key, fault) for key in population
                    for fault in applicable_faults(sites[key], producers.get(key, set()), boundary)}
        self.assertEqual(len(expected), pair_count)
        self.assertEqual(set(records), population)
        exercised = set()
        defaults = Counter()
        for key in sorted(population):
            site = sites[key]
            outputs = producers.get(key, set())
            record = records[key]
            check_own(key, site.location(), record, label)
            check_context(key, site.location(), record, label)
            for fault in sorted(applicable_faults(site, outputs, boundary)):
                with self.subTest(step=key, fault=fault):
                    plant = copy.deepcopy(site)
                    field = plant_fault(plant, fault, outputs)
                    if fault.startswith("context_"):
                        message = f"{key}: {field} from the {label}"
                        check_own(key, plant.location(), record, label)
                        check = check_context
                    else:
                        message = own_message(key, field, boundary)
                        check = check_own
                    self.assertRaisesRegex(ValueError, "^" + re.escape(message) + "$",
                                           check, key, plant.location(), record, label)
                    exercised.add((key, fault))
                    if fault in WORKFLOW_DEFAULT_FAULTS:
                        defaults[fault, field] += 1
        assert_pairs(expected, exercised)
        self.assertEqual(defaults, default_counts)
        self.assertIn(missing, exercised)
        self.assertNotIn(unexpected, exercised)
        self.assertRaisesRegex(AssertionError, re.escape(f"missing pairs {[missing]}; unexpected pairs []"),
                               assert_pairs, expected, exercised - {missing})
        self.assertRaisesRegex(AssertionError, re.escape(f"missing pairs []; unexpected pairs {[unexpected]}"),
                               assert_pairs, expected, exercised | {unexpected})

    def test_each_applicable_producer_mutation_is_refused(self):
        self.assert_contract_mutations(
            boundary=False, pair_count=1378,
            missing=(f"{LISTENER}:publish_indexes:listener", "leading_nbsp"),
            unexpected=("release.yaml:image_source:source", "uses_ref_changed"),
            default_counts={
                ("workflow_defaults_shell_added", "effective_shell"): 40,
                ("workflow_defaults_shell_added", "workflow_defaults"): 6,
                ("workflow_defaults_working_directory_added", "effective_working_directory"): 31,
                ("workflow_defaults_working_directory_added", "workflow_defaults"): 15,
            },
        )

    def test_each_applicable_publication_boundary_mutation_is_refused(self):
        self.assert_contract_mutations(
            boundary=True, pair_count=1623,
            missing=(f"{LISTENER}:publish:listener_release", "shell_bash_c_true"),
            unexpected=(f"{LISTENER}:publish:listener_release", "uses_ref_changed"),
            default_counts={
                ("workflow_defaults_shell_added", "effective_shell"): 77,
                ("workflow_defaults_working_directory_added", "effective_working_directory"): 77,
            },
        )

    def test_listener_program_pin_compares_exact_decoded_bytes(self):
        source = (WORKFLOWS / LISTENER).read_text()
        _, line, _ = listener_program_line(source)
        command = line.removeprefix("        run: '").removesuffix("'").replace("''", "'")
        key = f"{LISTENER}:publish_indexes:listener"
        with TemporaryDirectory() as directory:
            workflow = Path(directory) / LISTENER
            helper = Path(directory) / ".github/scripts/release-publish-index.sh"
            helper.parent.mkdir(parents=True)
            helper.write_text('#!/usr/bin/env bash\nprintf "digest=sha256:%064d\\nsigned=false\\n" 1\n')
            helper.chmod(0o700)
            output = Path(directory) / "step-output"
            for name, replacement, decoded in (
                ("leading_nbsp", line.replace("run: '", "run: '\u00a0", 1), "\u00a0" + command),
                ("strip", "        run: |-\n          " + command, command),
                ("clip", "        run: |\n          " + command, command + "\n"),
            ):
                with self.subTest(case=name):
                    workflow.write_text(replace_once(source, line, replacement))
                    document, = load_workflows(workflow)
                    self.assertEqual(step_named(document["jobs"]["publish_indexes"], "listener")["run"], decoded)
                    location = locate_step(document, "publish_indexes", "listener").location()
                    record = guard.PRODUCER_RECORDS[key]
                    if name == "strip":
                        check_own(key, location, record, "producer record")
                    else:
                        self.assertRaisesRegex(ValueError, "^" + re.escape(own_message(key, "run")) + "$",
                                               check_own, key, location, record, "producer record")
                    output.write_bytes(b"")
                    result = subprocess.run(
                        ["bash", "-e", "-c", decoded], cwd=directory, capture_output=True, text=True,
                        env={"PATH": os.environ["PATH"], "GITHUB_WORKSPACE": directory, "RUNNER_TEMP": directory,
                             "GITHUB_OUTPUT": str(output), "IMAGE": "ghcr.io/example/project/envoy"},
                    )
                    if name == "leading_nbsp":
                        self.assertEqual((result.returncode, output.read_bytes()), (127, b""))
                        self.assertIn("release-publish-index.sh", result.stderr)
                    else:
                        self.assertEqual((result.returncode, result.stderr), (0, ""))
                        self.assertEqual(output.read_text(), f"digest=sha256:{1:064d}\nsigned=false\n")

    def test_reindented_digest_program_keeps_exact_decoded_bytes(self):
        source = (WORKFLOWS / LISTENER).read_text()
        before, anchor, tail = source.partition("        id: recipes\n")
        self.assertTrue(anchor)
        header = re.search(r"^        run: \|[+-]?\n", tail, re.MULTILINE)
        self.assertIsNotNone(header)
        body_start = header.end()
        lines = tail[body_start:].splitlines(keepends=True)
        end = next(i for i, line in enumerate(lines) if line.strip() and not line.startswith("          "))
        self.assertGreater(end, 0)
        body = "".join("  " + line if line.strip() else line for line in lines[:end])
        changed = before + anchor + tail[:body_start] + body + "".join(lines[end:])
        with TemporaryDirectory() as directory:
            workflow = Path(directory) / LISTENER
            workflow.write_text(changed)
            original, reindented = load_workflows(WORKFLOWS / LISTENER, workflow)
        clean = step_named(original["jobs"]["publish_test_images"], "recipes")
        site = locate_step(reindented, "publish_test_images", "recipes")
        self.assertEqual(site.step["run"], clean["run"])
        key = f"{LISTENER}:publish_test_images:recipes"
        check_own(key, site.location(), guard.PRODUCER_RECORDS[key], "producer record")

    def test_forwarded_release_reads_require_the_expected_bindings(self):
        documents, _ = decoded_contract()
        check_forwarding(documents)
        call = documents[PLANNING]["on"]["workflow_call"]
        outer = step_named(documents[WORKER]["jobs"]["publish"], "pi_dispatch_notes")
        self.assertIn("fromJSON(fromJSON(inputs.builds).plan_and_reserve.outputs.plan).pi_dispatch.notes", outer["if"])
        self.assertEqual(documents["release.yaml"]["jobs"]["publish"]["with"]["builds"], "${{ toJSON(needs) }}")
        self.assertIn("plan_and_reserve", documents["release.yaml"]["jobs"]["publish"]["needs"])
        self.assertEqual(call["outputs"]["plan"]["value"], "${{ jobs.reserve_releases.outputs.plan }}")
        self.assertEqual(documents[PLANNING]["jobs"]["reserve_releases"]["outputs"]["plan"], "${{ steps.reserve.outputs.plan }}")
        reserve = documents[PLANNING]["jobs"]["reserve_releases"]["outputs"]
        caller = documents["release.yaml"]["jobs"]
        listener = step_named(documents[LISTENER]["jobs"]["publish"], "listener_release")
        for mapping, field, replacement, message in (
            (call["outputs"]["plan"], "value", "${{ jobs.plan_releases.outputs.plan }}",
             f"{PLANNING}:workflow_call: disconnected reusable output plan"),
            (reserve, "plan", "${{ steps.reserve.outputs.worker_any_reserved }}",
             f"{PLANNING}:reserve_releases: disconnected job output plan"),
            (caller["publish"], "needs", [need for need in caller["publish"]["needs"] if need != "plan_and_reserve"],
             "release.yaml:publish: disconnected needs dependency plan_and_reserve"),
            (caller["publish"], "uses", f"./.github/workflows/{LISTENER}",
             "release.yaml:publish: wrong reusable workflow"),
            (listener["env"], "EXTRA", "${{ fromJSON(inputs.builds).legion_build.result }}",
             f"{LISTENER}:publish: disconnected inputs.builds caller"),
            (caller["infra_publish"]["with"], "provider_identity", "fixture",
             "release.yaml:infra_publish: disconnected reusable workflow inputs"),
            (documents[INFRA]["on"]["workflow_call"]["inputs"]["nats_digest"], "default", "fixture",
             f"{INFRA}:workflow_call: changed input definitions"),
        ):
            with self.subTest(field=field, message=message), patch.dict(mapping, {field: replacement}):
                self.assertRaisesRegex(ValueError, "^" + re.escape(message) + "$", check_forwarding, documents)

    def test_publication_expression_grammar_checks_structural_sites(self):
        documents, action = decoded_contract()
        check_expressions(documents, action)
        release = documents["release.yaml"]["jobs"]
        envoy, infra = (release[name]["with"] for name in ("envoy_publish", "infra_publish"))
        provider = step_named(release["infra_check"], "provider").setdefault("env", {})
        held = step_named(documents[WORKER]["jobs"]["publish_worker"], "held")["env"]
        listener = step_named(documents[LISTENER]["jobs"]["publish"], "listener_release")
        wrong_infra = infra["release_plan"].replace("|| '{}'", "|| toJSON(fromJSON(needs.plan_and_reserve.outputs.plan).envoy_infra)")
        self.assertNotEqual(wrong_infra, infra["release_plan"])
        unexpected = "whole-object read is not an approved site"
        changed = "differs from its approved expression"
        listener_site = f"{LISTENER}:jobs.publish.steps[id=listener_release]"
        provider_site = "release.yaml:jobs.infra_check.steps[id=provider]"
        condition = listener["if"]
        current = "steps.source.outputs.current"
        for case, mapping, field, value, message in (
            ("W-N1", envoy, "version", envoy["release_plan"], f"release.yaml:jobs.envoy_publish.with.version: {unexpected}"),
            ("W-N2", provider, "PLAN_ROW", infra["release_plan"], f"{provider_site}.env.PLAN_ROW: {unexpected}"),
            ("W-N3", envoy, "release_plan", infra["release_plan"], f"release.yaml:jobs.envoy_publish.with.release_plan: {changed}"),
            ("W-N4", infra, "release_plan", wrong_infra, f"release.yaml:jobs.infra_publish.with.release_plan: {changed}"),
            ("W-N5", infra, "provider_version", "${{ toJSON(needs) }}", f"release.yaml:jobs.infra_publish.with.provider_version: {unexpected}"),
            ("W-N6", held, "BUILDS", "${{ inputs.builds }}", f"{WORKER}:jobs.publish_worker.steps[id=held].env.BUILDS: {unexpected}"),
            ("W-N7", listener["env"], "EXTRA", "${{ steps.source.outputs. }}",
             f"{listener_site}.env.EXTRA: malformed reference steps.source.outputs."),
            ("G1", listener, "if", replace_once(condition, current, "steps['source'].outputs.current"),
             f"{listener_site}.if: index syntax"),
            ("G2", listener, "if", replace_once(condition, current, "steps.source['outputs'].current"),
             f"{listener_site}.if: malformed reference steps.source"),
            ("G3", listener["env"], "EXTRA", "${{ toJSON(steps.source.outputs) }}",
             f"{listener_site}.env.EXTRA: malformed reference steps.source.outputs"),
            ("G4", provider, "PLAN", "${{ needs[format('{0}', 'plan_and_reserve')].outputs.plan }}",
             f"{provider_site}.env.PLAN: index syntax"),
            ("G5", listener["env"], "EXTRA", "${{ toJSON(steps) }}", f"{listener_site}.env.EXTRA: {unexpected}"),
        ):
            with self.subTest(case=case), patch.dict(mapping, {field: value}):
                self.assertRaisesRegex(ValueError, "^" + re.escape(message) + "$", check_expressions, documents, action)

    def test_worker_notice_action_binds_forwarding_and_refuses_unreviewed_outputs(self):
        documents, action = decoded_contract()
        visited = []
        artifact_walk(documents, visited)
        self.assertEqual(action["outputs"]["build-contexts"]["value"], "${{ steps.stage.outputs.build-contexts }}")
        guard.check_contract(documents, action, visited)
        action["runs"]["steps"].append({"run": 'echo "${{ steps.notice-cache.outputs.unreviewed }}"', "shell": "bash"})
        message = f"{NOTICE_ACTION}:runs:notice-cache: consumed output unreviewed is not in allowed_outputs"
        self.assertRaisesRegex(ValueError, "^" + re.escape(message) + "$",
                               guard.check_contract, documents, action, visited)

    def test_matrix_references_are_local_to_nonproducer_steps(self):
        documents, action = decoded_contract()
        for case in MATRIX_CASES:
            with self.subTest(case=case):
                planted = copy.deepcopy(documents)
                _, message, _ = plant_matrix_fault(planted, case)
                self.assertRaisesRegex(ValueError, "^" + re.escape(message) + "$", check_expressions, planted, action)
        steps = documents["release.yaml"]["jobs"]["legion_build"]["steps"]
        [build] = [step for step in steps if step.get("name") == "Build legion"]
        [smoke] = [step for step in steps if step.get("name") == "Smoke test"]
        build["env"]["TARGET"] = "${{ matrix.target }}-fixture"
        smoke["if"] = "matrix.target != 'linux/amd64'"
        check_expressions(documents, action)

    def test_effective_defaults_follow_step_job_workflow_precedence(self):
        # GitHub uses the step's own shell or working-directory, else jobs.<id>.defaults.run, else the workflow's
        # top-level defaults.run. Each level below holds a different value, so every wrong order fails a named case.
        sh = {"S": "sh", "J": "bash -c true {0}", "W": "bash"}
        wd = {"S": ".github", "J": ".release-source", "W": ".release-workflow"}
        fields = ("shell", "effective_shell", "working_directory", "effective_working_directory", "defaults_run_shell",
                  "workflow_defaults")
        action_path = ".github/actions/worker-notice-sources/action.yml"
        names = (PLANNING, "release.yaml", *WORKFLOWS_BY_SITE)
        loaded = load_workflows(*(WORKFLOWS / name for name in names), SCRIPTS.parent.parent / action_path)
        clean_docs, clean_action = dict(zip(names, loaded[:5])), loaded[5]

        def locate(docs, action, key):
            name, job_id, step_id = key.split(":")
            if name == action_path:
                return action, None, next(s for s in action["runs"]["steps"] if s.get("id") == step_id)
            return docs[name], job_id, next(s for s in docs[name]["jobs"][job_id]["steps"] if s.get("id") == step_id)

        def first(present, values):
            return next((values[level] for level in "SJW" if level in present), None)

        def shell_chain(present, key, boundary):
            def apply(docs, action):
                doc, job_id, step = locate(docs, action, key)
                if "S" in present:
                    step["shell"] = sh["S"]
                if "J" in present:
                    doc["jobs"][job_id]["defaults"] = {"run": {"shell": sh["J"]}}
                if "W" in present:
                    doc["defaults"] = {"run": {"shell": sh["W"]}}
            return {"key": key, "boundary": boundary, "apply": apply, "expected": {
                "shell": sh["S"] if "S" in present else None, "effective_shell": first(present, sh),
                "working_directory": None, "effective_working_directory": None,
                "defaults_run_shell": sh["J"] if "J" in present else None,
                "workflow_defaults": {"run": {"shell": sh["W"]}} if "W" in present else None}}

        def wd_chain(present):
            key = "release.yaml:worker_image:image"

            def apply(docs, action):
                doc, job_id, step = locate(docs, action, key)
                if "S" in present:
                    step["working-directory"] = wd["S"]
                if "J" not in present:  # the job's real default is .release-source
                    del doc["jobs"][job_id]["defaults"]
                if "W" in present:
                    doc["defaults"] = {"run": {"working-directory": wd["W"]}}
            return {"key": key, "boundary": False, "apply": apply, "expected": {
                "shell": None, "effective_shell": None, "working_directory": wd["S"] if "S" in present else None,
                "effective_working_directory": first(present, wd), "defaults_run_shell": None,
                "workflow_defaults": {"run": {"working-directory": wd["W"]}} if "W" in present else None}}

        def top(name, run):
            def apply(docs, action):
                docs[name]["defaults"] = {"run": dict(run)}
            return apply

        def action_defaults(docs, action):
            action["defaults"] = {"run": {"shell": sh["J"], "working-directory": wd["S"]}}

        def unchanged(docs, action):
            pass

        def expect(shell=None, effective_shell=None, working_directory=None, effective_working_directory=None,
                   workflow_defaults=None):
            return {"shell": shell, "effective_shell": effective_shell, "working_directory": working_directory,
                    "effective_working_directory": effective_working_directory, "defaults_run_shell": None,
                    "workflow_defaults": workflow_defaults}

        subsets = ("SJW", "SJ", "SW", "JW", "S", "J", "W", "none")
        cases = {f"shell/{s}": shell_chain(s, "release-envoy-listener.yaml:publish:source", False) for s in subsets}
        cases.update({f"wd/{s}": wd_chain(s) for s in subsets})
        cases.update({f"boundary-shell/{s}": shell_chain(s, "release-envoy-listener.yaml:publish:listener_release", True)
                      for s in ("SJW", "JW")})
        listener_shell = {"shell": sh["J"]}
        release_wd = {"working-directory": ".github"}
        cases.update({
            "unmasked-shell": {"key": "release-envoy-listener.yaml:publish_indexes:image", "boundary": False,
                               "apply": top("release-envoy-listener.yaml", listener_shell), "first": "effective_shell",
                               "expected": expect(effective_shell=sh["J"], workflow_defaults={"run": listener_shell})},
            "unmasked-wd": {"key": "release.yaml:image_source:source", "boundary": False,
                            "apply": top("release.yaml", release_wd), "first": "effective_working_directory",
                            "expected": expect("bash", "bash", effective_working_directory=".github",
                                               workflow_defaults={"run": release_wd})},
            "masked-shell": {"key": "release-envoy-listener.yaml:publish_test_images:source", "boundary": False,
                             "apply": top("release-envoy-listener.yaml", listener_shell), "first": "workflow_defaults",
                             "expected": expect("bash", "bash", workflow_defaults={"run": listener_shell})},
            "masked-wd": {"key": "release.yaml:worker_image:image", "boundary": False,
                          "apply": top("release.yaml", release_wd), "first": "workflow_defaults",
                          "expected": expect(effective_working_directory=".release-source",
                                             workflow_defaults={"run": release_wd})},
            "null": {"key": "release-envoy-listener.yaml:publish_indexes:image", "boundary": False,
                     "apply": unchanged, "first": None, "expected": expect()},
            "composite-uses": {"key": f"{action_path}:runs:notice-cache", "boundary": False,
                               "apply": action_defaults, "first": None, "expected": expect()},
            "composite-run": {"key": f"{action_path}:runs:recipe", "boundary": False, "apply": action_defaults,
                              "first": None, "expected": expect("bash", "bash", "${{ inputs.source-directory }}",
                                                                "${{ inputs.source-directory }}")},
        })
        self.assertEqual(len(cases), 25)
        for case_id, case in cases.items():
            with self.subTest(case=case_id):
                docs, action = copy.deepcopy(clean_docs), copy.deepcopy(clean_action)
                case["apply"](docs, action)
                own = own_fields(*locate(docs, action, case["key"]), case["boundary"])
                self.assertEqual({field: own[field] for field in fields}, case["expected"])
                if "first" in case:
                    clean = own_fields(*locate(clean_docs, clean_action, case["key"]), case["boundary"])
                    self.assertEqual(next((f for f in clean if clean[f] != own[f]), None), case["first"])

    def test_each_family_rejects_missing_upload_download_wrong_file_and_literal_tags(self):
        self.assertEqual(set(check_artifacts(*self.fixtures())), set(SITES))
        for family, (index, job_id, publisher, _) in SITES.items():
            for fault in ("upload", "download", "file", "tag shorter", "tag longer"):
                with self.subTest(family=family, fault=fault):
                    workflow, inventory, release, publishers = self.fixtures()
                    job = publishers[index]["jobs"][job_id]
                    command = step_named(job, publisher)
                    if fault == "upload":
                        steps = workflow["jobs"]["plan_releases"]["steps"]
                        [asset] = [step for step in steps if step.get("with", {}).get("path", "").endswith(f"/{family}/release-notes.md")]
                        steps.remove(asset)
                        message = "needs one notes upload from the plan"
                    elif fault == "download":
                        job["steps"].remove(step_named(job, f"download_{family}_notes"))
                        message = "needs one notes download from the plan"
                    elif fault == "file":
                        command["run"] = command["run"].replace('"$RELEASE_NOTES_FILE"', '"/dev/null"')
                        message = "publisher must pass the downloaded notes file"
                    else:
                        prefix = FAMILIES[family][0]
                        literal = prefix[:-1] if fault.endswith("shorter") else prefix + "1"
                        command["run"] = command["run"].replace('"$RELEASE_TAG"', f'"{literal}1.2.3"')
                        message = "publisher must pass the planned tag"
                    with self.assertRaisesRegex(ValueError, f"release family {family} {message}"):
                        check_artifacts(workflow, inventory, release, publishers)

    def test_wiring_rejects_disabled_steps_and_disconnected_values(self):
        for fault, message in (
            ("plan disabled", "plan helper step"), ("reserve disabled", "reserve helper step"),
            ("reserve condition", "reservation job"), ("listener condition", "caller envoy_publish"),
            ("upload disabled", "wrong notes upload condition"), ("download disabled", "wrong notes download condition"),
            ("quoted literal", "publisher must pass the downloaded notes file"),
            ("assignment", "publisher must pass the planned tag"), ("extra operand", "unexpected command or release asset"),
            ("bad input", "disconnected release_plan"), ("unknown publisher", "unknown or duplicate automatic publisher"),
            ("missing digest", "consume the planned notes_sha256"), ("unchecked listener latest", "listener_latest must require"),
            ("wrong listener scan", "must scan its planned artifact"),
        ):
            with self.subTest(fault=fault):
                workflow, inventory, release, publishers = self.fixtures()
                job = publishers[0]["jobs"]["publish"]
                publish = step_named(job, "pi_envoy_release")
                listener = publishers[1]["jobs"]["publish"]
                if fault.endswith("disabled"):
                    stage = fault.split()[0]
                    if stage in ("plan", "reserve"):
                        job_id = "plan_releases" if stage == "plan" else "reserve_releases"
                        step = step_named(workflow["jobs"][job_id], stage)
                    elif stage == "upload":
                        [step] = [item for item in workflow["jobs"]["plan_releases"]["steps"]
                                  if item.get("with", {}).get("path", "").endswith("/pi_envoy/release-notes.md")]
                    else:
                        step = step_named(job, "download_pi_envoy_notes")
                    step["if"] = False
                elif fault == "reserve condition":
                    workflow["jobs"]["reserve_releases"]["if"] += " && false"
                elif fault == "listener condition":
                    release["jobs"]["envoy_publish"]["if"] += " && false"
                elif fault == "quoted literal":
                    publish["run"] = publish["run"].replace('"$RELEASE_NOTES_FILE"', "'$RELEASE_NOTES_FILE'")
                elif fault == "assignment":
                    publish["run"] = 'RELEASE_TAG="pi-envoy-v0.0.1"\n' + publish["run"]
                elif fault == "extra operand":
                    publish["run"] = publish["run"].rstrip() + " --draft"
                elif fault == "bad input":
                    release["jobs"]["envoy_publish"]["with"]["release_plan"] = "{}"
                elif fault == "unknown publisher":
                    job["steps"].append({"id": "other_release", "run": publish["run"]})
                elif fault == "missing digest":
                    del publish["env"]["RELEASE_NOTES_SHA256"]
                elif fault == "unchecked listener latest":
                    step_named(listener, "listener_latest")["if"] = "inputs.version != ''"
                else:
                    step_named(listener, "listener_notes")["with"]["artifact"] = "unrelated-notes"
                with self.assertRaisesRegex(ValueError, message):
                    check_artifacts(workflow, inventory, release, publishers)

    def test_bindings_require_wrapped_github_actions_expressions(self):
        for field, message in (
            ("PLAN", "must consume the actual planner output"),
            ("RELEASE_TAG", "publisher must pass the planned tag"),
            ("private-name-terms", "must scan its planned artifact"),
            ("release_plan", "has a disconnected release_plan input"),
        ):
            with self.subTest(field=field):
                workflow, inventory, release, publishers = self.fixtures()
                listener = publishers[1]["jobs"]["publish"]
                if field == "PLAN":
                    mapping = step_named(workflow["jobs"]["reserve_releases"], "reserve")["env"]
                elif field == "RELEASE_TAG":
                    mapping = step_named(listener, "listener_release")["env"]
                elif field == "private-name-terms":
                    mapping = step_named(listener, "listener_notes")["with"]
                else:
                    mapping = release["jobs"]["envoy_publish"]["with"]
                original = mapping[field]
                self.assertTrue(original.startswith("${{") and original.endswith("}}"), original)
                mapping[field] = original[3:-2].strip()
                with self.assertRaisesRegex(ValueError, message):
                    check_artifacts(workflow, inventory, release, publishers)

    def test_direct_publication_prerequisites_cannot_silently_skip(self):
        for gate, message in (
            ("pi_dispatch_exists", "Pi Dispatch package lookup must follow"),
            ("worker_ready", "Worker readiness must follow"),
            ("publish_indexes", "Listener commit-index job must run"),
        ):
            with self.subTest(gate=gate):
                workflow, inventory, release, publishers = self.fixtures()
                if gate == "publish_indexes":
                    target = publishers[1]["jobs"][gate]
                else:
                    target = step_named(publishers[0]["jobs"]["publish"], gate)
                target["if"] = False
                with self.assertRaisesRegex(ValueError, message):
                    check_artifacts(workflow, inventory, release, publishers)

    def test_direct_publication_prerequisites_export_positive_outputs(self):
        for step_id, output in (("pi_dispatch_exists", "eligible"), ("worker_ready", "ready")):
            with self.subTest(step=step_id):
                workflow, inventory, release, publishers = self.fixtures()
                step = step_named(publishers[0]["jobs"]["publish"], step_id)
                original = step["run"]
                self.assertEqual(original.count(f"{output}=true"), 1)
                step["run"] = original.replace(f"{output}=true", f"{output}=false")
                with self.assertRaisesRegex(ValueError, f"must export {output}=true"):
                    check_artifacts(workflow, inventory, release, publishers)

    def assert_refuses_publication(self, fixtures, target, change, diagnostic):
        with patch.dict(target, change), self.assertRaisesRegex(ValueError, diagnostic):
            check_artifacts(*fixtures)

    def test_each_family_rejects_disabled_publication_sources(self):
        fixtures = self.fixtures()
        self.assertEqual(set(check_artifacts(*fixtures)), set(SITES))
        for family in SITES:
            for filename, job_id, job in publication_jobs(fixtures, family):
                for step_id in SOURCE_STEPS.get((filename, job_id), ()):
                    step = step_named(job, step_id)
                    for fault, condition in FALSE_CONDITIONS:
                        with self.subTest(family=family, workflow=filename, job=job_id, step=step_id, fault=fault):
                            self.assert_refuses_publication(fixtures, step, {"if": condition}, rf"\b{step_id}\b")

    def test_each_family_rejects_disabled_publication_jobs_and_their_needs(self):
        fixtures = self.fixtures()
        self.assertEqual(set(check_artifacts(*fixtures)), set(SITES))
        for family in SITES:
            for filename, job_id, job in publication_jobs(fixtures, family):
                for fault, condition in FALSE_CONDITIONS:
                    with self.subTest(family=family, workflow=filename, job=job_id, fault=fault):
                        self.assert_refuses_publication(fixtures, job, {"if": condition}, job_diagnostic(filename, job_id))

    def test_rejects_unknown_and_malformed_publication_conditions(self):
        fixtures = self.fixtures()
        _, _, release, publishers = fixtures
        listener = step_named(publishers[1]["jobs"]["publish"], "source")
        for fault, condition in (
            ("unknown context value", "${{ github.unrecognized_release_gate }}"),
            ("malformed expression", "${{ success( }}"),
        ):
            for label, target in (("source", listener), ("image_source", release["jobs"]["image_source"])):
                with self.subTest(fault=fault, target=label):
                    self.assert_refuses_publication(fixtures, target, {"if": condition}, rf"\b{label}\b")

    def test_rejects_disconnected_publication_outcomes_and_outputs(self):
        fixtures = self.fixtures()
        _, _, release, publishers = fixtures
        listener = step_named(publishers[1]["jobs"]["publish"], "source")
        write_current = "'%s\\n' \"$result\""
        self.assertEqual(listener["run"].count(write_current), 1)
        write_other_key = "'checked=%s\\n' \"${result#current=}\""
        package = step_named(publishers[0]["jobs"]["publish"], "pi_envoy_package")
        self.assertEqual(package["if"].count("steps.source.outcome"), 1)
        for label, target, field, value in (
            ("source", listener, "run", listener["run"].replace(write_current, write_other_key)),
            ("pi_envoy_package", package, "if", package["if"].replace("steps.source.outcome", "steps.unrelated.outcome")),
            ("image_source", release["jobs"]["image_source"]["outputs"], "commit", "${{ steps.source.outputs.revision }}"),
        ):
            with self.subTest(target=label, field=field):
                self.assert_refuses_publication(fixtures, target, {field: value}, rf"\b{label}\b")

    def test_rejects_listener_source_that_succeeds_without_a_current_output(self):
        fixtures = self.fixtures()
        _, _, _, publishers = fixtures
        source = step_named(publishers[1]["jobs"]["publish"], "source")
        self.assert_refuses_publication(fixtures, source, {"run": stop_before_current_output(source["run"])},
                                        r"release-envoy-listener\.yaml:publish:source")

    def test_rejects_disconnected_transitive_publication_needs(self):
        fixtures = self.fixtures()
        _, _, release, _ = fixtures
        for job_id, prerequisite in (
            ("worker_image", "image_source"),
            ("dist_build", "worker_image_test"),
            ("envoy_image_build", "image_source"),
            ("postgres_fixture_build", "image_source"),
        ):
            with self.subTest(job=job_id, missing_need=prerequisite):
                job = release["jobs"][job_id]
                needs = job["needs"].copy()
                needs.remove(prerequisite)
                self.assert_refuses_publication(fixtures, job, {"needs": needs}, rf"\b{job_id}\b")

    def test_rejects_listener_source_after_its_notes_download(self):
        fixtures = self.fixtures()
        _, _, _, publishers = fixtures
        job = publishers[1]["jobs"]["publish"]
        source = step_named(job, "source")
        download = step_named(job, "download_legion_envoy_notes")
        steps = job["steps"].copy()
        self.assertLess(steps.index(source), steps.index(download))
        steps.remove(source)
        steps.insert(steps.index(download) + 1, source)
        self.assert_refuses_publication(fixtures, job, {"steps": steps}, r"\bsource\b")


class ReleaseReservationWiringTest(ReleaseWorkflowTestCase):
    def guard_source(self):
        root = self.work / "guard"
        for path in guard_inputs():
            (root / path).parent.mkdir(parents=True, exist_ok=True)
            shutil.copy(RUNFILES / path, root / path)
        return root, root / ".github/scripts"

    def assert_checkout_refuses(self, root, message):
        self.assertRaisesRegex(ValueError, "^" + re.escape(message) + "$", check_checkout, root)

    def assert_pin_refusal(self, root, path, *bindings, missing=False):
        reason = "is missing" if missing else "differs from its sha256"
        prefix = f"pinned file {path} {reason}; it binds "
        with self.assertRaisesRegex(ValueError, "^" + re.escape(prefix)) as refusal:
            check_checkout(root)
        named = str(refusal.exception).removeprefix(prefix).split(", ")
        self.assertTrue(bindings)
        self.assertLessEqual(set(bindings), set(named))

    def assert_fixture_edit_refused(self, root, relative, transform, message, bindings=()):
        path = root / relative
        original = path.read_bytes()
        changed = transform(original.decode("utf-8")).encode("utf-8")
        self.assertNotEqual(original, changed)
        path.write_bytes(changed)
        try:
            if bindings:
                self.assert_pin_refusal(root, relative, *bindings)
            else:
                self.assert_checkout_refuses(root, message)
        finally:
            path.write_bytes(original)

    def test_guard_inputs_are_declared_runfiles(self):
        paths = guard_inputs()
        self.assertTrue(paths, "the release guard listed no runfiles")
        for path in paths:
            with self.subTest(path=path):
                self.assertTrue((RUNFILES / path).is_file())

    def test_clean_guard_source_passes(self):
        root, _ = self.guard_source()
        check_checkout(root)

    def test_empty_publication_tree_is_refused(self):
        root, _ = self.guard_source()
        for name in WORKFLOW_NAMES:
            (root / ".github/workflows" / name).write_text("jobs: {}\n")
        with self.assertRaises(ValueError):
            check_checkout(root)

    def test_missing_guard_input_is_refused_by_name(self):
        root, _ = self.guard_source()
        path = "scripts/daemon-contract-order.sh"
        (root / path).unlink()
        self.assert_pin_refusal(root, path, f"{PLANNING}:plan_releases:contract_order", missing=True)

    def test_changed_helper_is_refused_before_execution(self):
        root, _ = self.guard_source()
        plan = f"{PLANNING}:plan_releases:plan"
        reserve = f"{PLANNING}:reserve_releases:reserve"
        helpers = {
            ".github/scripts/changelog-families.jq": plan,
            ".github/scripts/ci-tools.sh": plan,
            ".github/scripts/release-build-envoy-infra.sh": "release.yaml:infra_build:#3",
            ".github/scripts/release-build-legion.sh": "release.yaml:legion_build:#3",
            ".github/scripts/release-bump.sh": plan,
            ".github/scripts/release-create.sh": reserve,
            ".github/scripts/release-current-source.sh": f"{LISTENER}:publish:source",
            ".github/scripts/release-npm-package-exists.sh": f"{WORKER}:publish:pi_dispatch_exists",
            ".github/scripts/release-plan-envoy-infra.sh": plan,
            ".github/scripts/release-plan-publications.sh": plan,
            ".github/scripts/release-plan.sh": plan,
            ".github/scripts/release-publish-index.sh": f"{LISTENER}:publish_indexes:listener",
            ".github/scripts/release-publish-npm.sh": f"{WORKER}:publish:pi_envoy_npm",
            ".github/scripts/release-push.sh": plan,
            ".github/scripts/release-registry-image.sh": f"{INFRA}:publish_postgres:postgres",
            ".github/scripts/release-reserve-plan.sh": reserve,
            ".github/scripts/release-rollback-target.sh": "release.yaml:daemon_rollback:previous",
            ".github/scripts/release-version-args.jq": plan,
            ".github/scripts/release-smoke-envoy-infra.sh": "release.yaml:infra_build:#4",
            ".github/scripts/release-smoke-legion.sh": "release.yaml:legion_build:#4",
            ".github/scripts/repo-paths.sh": "release.yaml:worker_image:image",
            "bazel/images/legion-dist/archive.sh": "release.yaml:dist_build:archive",
            "bazel/images/legion-dist/inventory.py": "release.yaml:dist_build:archive",
            "scripts/daemon-contract-order.sh": f"{PLANNING}:plan_releases:contract_order",
            "scripts/go-third-party-notices.sh": "release.yaml:infra_build:#3",
        }
        self.assertEqual(len(helpers), 25)
        with patch.object(guard, "run_helpers", side_effect=AssertionError("ran a helper on changed bytes")) as probe:
            for name, binding in helpers.items():
                with self.subTest(helper=name):
                    path = root / name
                    original = path.read_bytes()
                    changed = bytes([original[0] ^ 1]) + original[1:]
                    path.write_bytes(changed)
                    try:
                        self.assert_pin_refusal(root, name, binding)
                    finally:
                        path.write_bytes(original)
            probe.assert_not_called()

    def test_publisher_pin_precedes_real_classifier(self):
        root, scripts = self.guard_source()
        publisher = scripts / "release-create.sh"
        relative = publisher.relative_to(root).as_posix()
        marker = self.work / "classified-tag"
        original = publisher.read_text()
        header = "#!/usr/bin/env bash\nset -euo pipefail\n"
        record = f'\nif [ "${{1:-}}" = --classify-automatic-tag ]; then\n  printf "%s\\n" "$2" >> {shlex.quote(str(marker))}\nfi\n'
        publisher.write_text(replace_once(original, header, header + record))
        pinned_files = guard.check_pinned_files
        subprocess_run = subprocess.run
        classified = []

        def record_classifier(args, *positional, **options):
            result = subprocess_run(args, *positional, **options)
            if args[:3] == ["bash", publisher, "--classify-automatic-tag"]:
                tag = args[3]
                family, prefix = next((family, info[0]) for family, info in FAMILIES.items() if tag == info[0] + "0.0.0")
                self.assertEqual((result.returncode, result.stdout, result.stderr), (0, f"{family}\t{prefix}\n", ""))
                classified.append(tag)
                pinned_files(root)
            return result

        binding = f"{PLANNING}:reserve_releases:reserve"
        with patch.object(guard, "run_helpers", side_effect=AssertionError("ran a helper on changed bytes")) as probe:
            with patch.object(guard, "check_pinned_files", return_value=None), patch.object(
                guard.subprocess, "run", side_effect=record_classifier
            ):
                self.assert_pin_refusal(root, relative, binding)
            self.assertEqual(len(classified), 1)
            self.assertEqual(marker.read_text(), classified[0] + "\n")
            marker.unlink()
            self.assert_pin_refusal(root, relative, binding)
            self.assertFalse(marker.exists())
            probe.assert_not_called()

        publisher.write_text(original)
        check_checkout(root)
        self.assertFalse(marker.exists())

    def test_repo_paths_prints_one_path_per_key(self):
        helper = SCRIPTS / "repo-paths.sh"
        env = os.environ | {"GITHUB_REPOSITORY": "example/project"}
        for key, path in (
            ("worker_image", "ghcr.io/example/project-worker"),
            ("dist_image", "ghcr.io/example/project-dist"),
            ("envoy_image", "ghcr.io/example/project/envoy"),
        ):
            with self.subTest(key=key):
                result = subprocess.run(["bash", helper, key], cwd=self.work, env=env, capture_output=True, text=True)
                self.assertEqual((result.returncode, result.stdout, result.stderr), (0, path + "\n", ""))
        for repository, keys, message in (
            ("example/project", ["missing"], "unknown key 'missing'"),
            ("example/project", ["worker_image", "dist_image"], "takes one key or none"),
            ("a/b/c", ["worker_image"], "is not <owner>/<name>"),
        ):
            with self.subTest(repository=repository, keys=keys):
                result = subprocess.run(["bash", helper, *keys], cwd=self.work,
                                        env=env | {"GITHUB_REPOSITORY": repository}, capture_output=True, text=True)
                self.assertEqual((result.returncode, result.stdout), (1, ""))
                self.assertIn(message, result.stderr)

    def test_push_schedule_allows_dispatch_description_edits(self):
        root, _ = self.guard_source()
        path = root / ".github/workflows/release.yaml"
        release, = load_workflows(path)
        dispatch = release["on"]["workflow_dispatch"]["inputs"]
        field = next(iter(dispatch))
        self.assertIn("description", dispatch[field])
        dispatch[field]["description"] = "Fixture description for manual releases"
        path.write_text(json.dumps(release))
        check_checkout(root)

    def test_publication_guard_refuses_exact_tracked_plants(self):
        root, _ = self.guard_source()
        workflows = ".github/workflows/"
        source_key = f"{LISTENER}:publish:source"
        listener_release = f"{LISTENER}:publish:listener_release"
        plan = f"{PLANNING}:reserve_releases:reserve"
        predecessor = ("          sparse-checkout: .github\n      - name: Check the release source before publishing\n"
                       "        id: source\n        if: inputs.version != ''\n")
        rewrite = "      - run: |\n          printf '#!/usr/bin/env bash\\nexit 0\\n' > .github/scripts/release-publish-index.sh\n"
        push = "on:\n  push:\n    branches: [main]\n  workflow_dispatch:\n"
        listener_jobs = "permissions: {}\n\njobs:\n"
        listener_publish = "  publish:\n    needs: publish_indexes\n"
        release_jobs = "  GOPROXY: https://proxy.golang.org|direct\n\njobs:\n"
        legion_env = ("          PI_LEGION: ${{ github.event_name == 'push' && fromJSON(env.RELEASE_PLAN)."
                      "pi_legion.resolved_version || steps.plugins.outputs.pi_legion }}\n")
        reserve = 'elif [ "${1:-}" = --reserve ]; then\n  reserve=true\n  shift\n'
        listener_release_if = "        id: listener_release\n        if: >-\n"

        for case, path, before, after, message, bindings in (
            ("environment", workflows + "release.yaml", legion_env, "          PI_LEGION: ${{ steps.plugins.outputs.pi_legion }}\n",
             own_message("release.yaml:worker_image:image", "env.step"), ()),
            ("predecessor", workflows + LISTENER, predecessor,
             predecessor.replace("      - name:", rewrite + "      - name:", 1),
             f"{LISTENER}:publish_indexes:image: context differs at position 2 (run) from the producer record", ()),
            ("reserve", ".github/scripts/release-create.sh", reserve,
             'elif [ "${1:-}" = --reserve ]; then\n  printf \'state=deferred\\n\'\n  exit 0\n', "", (plan,)),
            ("listener-shell", workflows + LISTENER, listener_release_if,
             "        id: listener_release\n        shell: bash -c true {0}\n        if: >-\n",
             own_message(listener_release, "shell", True), ()),
            ("push-trigger", workflows + "release.yaml", push, push.replace("[main]", "[never-match-fixture]"),
             "release.yaml:on.push: the release schedule differs from the main push filter", ()),
            ("workflow-shell", workflows + LISTENER, listener_jobs,
             "permissions: {}\n\ndefaults:\n  run:\n    shell: bash -c true {0}\n\njobs:\n",
             own_message(f"{LISTENER}:publish_indexes:image", "effective_shell"), ()),
            ("workflow-shell-job", workflows + LISTENER, listener_publish,
             listener_publish + "    defaults:\n      run:\n        shell: bash -c true {0}\n",
             own_message(source_key, "effective_shell"), ()),
            ("workflow-working-directory", workflows + "release.yaml", release_jobs,
             "  GOPROXY: https://proxy.golang.org|direct\n\ndefaults:\n  run:\n    working-directory: .github\n\njobs:\n",
             own_message("release.yaml:image_source:source", "effective_working_directory"), ()),
            ("nats-shell", workflows + INFRA, "        id: nats\n", "        id: nats\n        shell: sh\n",
             own_message(f"{INFRA}:publish:nats", "shell"), ()),
            ("composite-output-forwarding", NOTICE_ACTION,
             "    value: ${{ steps.stage.outputs.build-contexts }}", "    value: ${{ steps.recipe.outputs.mode }}",
             "", ("release.yaml:worker_image:worker_notices", f"{NOTICE_ACTION}:runs:recipe")),
            ("listener-script-exit", ".github/scripts/release-publish-index.sh", "set -euo pipefail\n",
             "set -euo pipefail\nexit 0\n", "", (f"{LISTENER}:publish_indexes:listener",)),
            ("reusable-output-forwarding", workflows + PLANNING,
             "        value: ${{ jobs.reserve_releases.outputs.worker_any_reserved }}",
             "        value: ${{ jobs.reserve_releases.outputs.plan }}",
             f"{PLANNING}:workflow_call: reusable workflow state must export worker reservation readiness", ()),
        ):
            with self.subTest(plant=case):
                self.assert_fixture_edit_refused(root, path, lambda text: replace_once(text, before, after), message, bindings)

        def stop_source(text):
            publish = text.index("  publish:\n")
            start = text.index("        id: source\n", publish)
            line = re.search(r'^[ ]+result=\$\("\$GITHUB_WORKSPACE/\.github/scripts/release-current-source\.sh" .*\n',
                             text[start:], re.MULTILINE)
            self.assertIsNotNone(line)
            end = start + line.end()
            return text[:end] + "          exit 0\n" + text[end:]

        def stop_index(text):
            prefix, line, suffix = listener_program_line(text)
            return prefix + "        run: |\n          exit 0\n          " + line[len("        run: '"):-1] + suffix

        def move_cache_ref(text):
            [original] = re.findall(r"actions/cache/restore@[0-9a-f]{40}", text)
            return replace_once(text, original, "actions/cache/restore@v6")

        for case, path, plant, message, bindings in (
            ("source-false", workflows + LISTENER,
             lambda text: replace_in_scope(text, "  publish:\n", "  publish_test_images:\n", "        id: source\n",
                                           "        id: source\n        if: false\n"),
             f"{source_key}: wrong publication dependency condition", ()),
            ("source-exit", workflows + LISTENER, stop_source, f"{source_key}: disconnected step output current", ()),
            ("index-exit", workflows + LISTENER, stop_index, own_message(f"{LISTENER}:publish_indexes:listener", "run"), ()),
            ("distribution-clears-output", workflows + WORKER,
             lambda text: replace_in_scope(text, "        id: dist_held\n", "      - id: dist_archive\n",
                                           "            echo 'present=true' >> \"$GITHUB_OUTPUT\"\n          fi\n",
                                           "            echo 'present=true' >> \"$GITHUB_OUTPUT\"\n          fi\n"
                                           '          : > "$GITHUB_OUTPUT"\n'),
             own_message(f"{WORKER}:publish_worker:dist_held", "run"), ()),
            ("postgres-output-name", workflows + INFRA,
             lambda text: replace_in_scope(text, "        id: postgres\n", "      - uses: actions/download-artifact@",
                                           "echo 'signed=true'", "echo 'signature=true'"),
             own_message(f"{INFRA}:publish_postgres:postgres", "run"), ()),
            ("composite-stage-exit", NOTICE_ACTION,
             lambda text: replace_in_scope(text, "      id: stage\n", "    - name: Save the worker notice repository cache",
                                           "      run: |\n", "      run: |\n        exit 0\n"),
             "", (f"{NOTICE_ACTION}:runs:stage",)),
            ("delegate-cache-unresolved", NOTICE_ACTION, move_cache_ref, "", (f"{NOTICE_ACTION}:runs:notice-cache",)),
        ):
            with self.subTest(plant=case):
                self.assert_fixture_edit_refused(root, path, plant, message, bindings)

    def test_infra_matrix_archives_bind_targets_upload_merge_and_cardinality(self):
        root, _ = self.guard_source()
        release = ".github/workflows/release.yaml"
        publisher = f".github/workflows/{INFRA}"
        for case, relative, change, message in (
            ("matrix", release,
             lambda text: replace_once(text, ".outputs.plan).infra_targets }}", ".outputs.plan).legion_targets }}"),
             own_message("release.yaml:infra_build:#2", "job_strategy", True)),
            ("target", release,
             lambda text: replace_in_scope(text, "  infra_build:\n", "  nats_hub_build:\n",
                                           "          TARGET: ${{ matrix.target }}", "          TARGET: linux/amd64"),
             own_message("release.yaml:infra_build:#3", "env.step", True)),
            ("upload", release,
             lambda text: replace_once(text, "envoy-infra-assets-${{ strategy.job-index }}", "envoy-infra-assets-0"),
             own_message("release.yaml:infra_build:#5", "with", True)),
            ("merge", publisher,
             lambda text: replace_once(text, "          path: infra-artifacts\n",
                                       "          merge-multiple: true\n          path: infra-artifacts\n"),
             own_message(f"{INFRA}:publish:#9", "with", True)),
            ("cardinality", publisher,
             lambda text: replace_once(text, '          if ! "$GITHUB_WORKSPACE/.github/scripts/release-push.sh" gather-assets ',
                                       '          exit 0\n'
                                       '          if ! "$GITHUB_WORKSPACE/.github/scripts/release-push.sh" gather-assets '),
             own_message(f"{INFRA}:publish:#10", "run", True)),
        ):
            with self.subTest(case=case):
                self.assert_fixture_edit_refused(root, relative, change, message)

    def test_worker_notice_callers_keep_their_input_and_output_bindings(self):
        root, _ = self.guard_source()
        workflows, _ = decoded_contract(root)
        release_path = root / ".github/workflows/release.yaml"
        action_path = root / NOTICE_ACTION
        worker = "release.yaml:worker_image:worker_notices"
        dist = "release.yaml:dist_build:notices"
        check_checkout(root)
        recipe = "      id: recipe\n      shell: bash\n"
        self.assert_fixture_edit_refused(
            root, NOTICE_ACTION, lambda text: replace_once(text, recipe, recipe + "      if: false\n"),
            "", (f"{NOTICE_ACTION}:runs:recipe", worker),
        )
        for case in ("C1", "C2", "C3", "C4"):
            with self.subTest(case=case):
                release = copy.deepcopy(workflows["release.yaml"])
                jobs = release["jobs"]
                if case == "C1":
                    for job_id in ("worker_image", "worker_image_test"):
                        step_named(jobs[job_id], "worker_notices")["with"]["source-directory"] = "."
                elif case == "C2":
                    step_named(jobs["dist_build"], "notices")["with"]["save-repository-cache"] = "true"
                else:
                    for job_id in ("worker_image", "worker_image_test"):
                        jobs[job_id]["steps"].append({"run": 'echo "${{ steps.worker_notices.outputs.mode }}"'})
                release_path.write_text(json.dumps(release))
                if case == "C4":
                    anchor = "outputs:\n  build-contexts:"
                    action_path.write_text(replace_once(action_path.read_text(), anchor,
                                                       "outputs:\n  mode:\n    value: ${{ steps.recipe.outputs.mode }}\n  build-contexts:"))
                    self.assert_pin_refusal(root, NOTICE_ACTION, worker, "release.yaml:worker_image_test:worker_notices",
                                            dist, *(f"{NOTICE_ACTION}:runs:{step}" for step in ("recipe", "notice-cache", "stage")))
                else:
                    messages = {"C1": own_message(worker, "with"), "C2": own_message(dist, "with"),
                                "C3": f"{worker}: consumed output mode is not in allowed_outputs"}
                    self.assert_checkout_refuses(root, messages[case])

    def test_matrix_faults_are_refused_by_checkout_guard(self):
        root, _ = self.guard_source()
        documents, _ = decoded_contract(root)
        for case in MATRIX_CASES:
            with self.subTest(case=case):
                planted = copy.deepcopy(documents)
                changed, _, message = plant_matrix_fault(planted, case)
                for name in changed:
                    (root / ".github/workflows" / name).write_text(json.dumps(planted[name]))
                try:
                    self.assert_checkout_refuses(root, message)
                finally:
                    for name in changed:
                        shutil.copyfile(WORKFLOWS / name, root / ".github/workflows" / name)

    def test_each_mutation_kind_reaches_the_checkout_guard(self):
        root, _ = self.guard_source()
        documents, action = decoded_contract(root)
        sites, producers, boundaries = contract_population(documents, action)
        workflow_dir = root / ".github/workflows"
        for name, document in documents.items():
            (workflow_dir / name).write_text(json.dumps(document))
        check_checkout(root)
        for boundary, population in ((False, producers.keys()), (True, boundaries)):
            examples = {}
            for key in sorted(population, key=lambda k: (k.startswith(NOTICE_ACTION), k)):
                for fault in applicable_faults(sites[key], producers.get(key, set()), boundary):
                    examples.setdefault(fault, key)
            if not boundary:
                examples["env_composite_step_key_added"] = f"{NOTICE_ACTION}:runs:recipe"
                examples["job_continue_on_error"] = f"{INFRA}:publish_postgres:postgres"
                examples["workflow_defaults_shell_added"] = f"{LISTENER}:publish_indexes:image"
                examples["workflow_defaults_working_directory_added"] = "release.yaml:image_source:source"
            for fault, key in sorted(examples.items()):
                with self.subTest(boundary=boundary, fault=fault, step=key):
                    name = key.split(":", 1)[0]
                    planted = copy.deepcopy(sites[key])
                    field = plant_fault(planted, fault, producers.get(key, set()))
                    if name == NOTICE_ACTION:
                        self.assertEqual(fault, "env_composite_step_key_added")
                        self.assert_fixture_edit_refused(
                            root, NOTICE_ACTION,
                            lambda text: replace_once(text, "      id: recipe\n",
                                                      "      id: recipe\n      env:\n        FIXTURE_EXTRA: fixture\n"),
                            "", (f"{NOTICE_ACTION}:runs:recipe",),
                        )
                        continue
                    path = workflow_dir / name
                    self.assertNotEqual(planted.document, documents[name])
                    path.write_text(json.dumps(planted.document))
                    try:
                        if not boundary and fault in ("job_continue_on_error", *WORKFLOW_DEFAULT_FAULTS):
                            self.assert_checkout_refuses(root, own_message(key, field))
                        else:
                            with self.assertRaises(ValueError):
                                check_checkout(root)
                    finally:
                        path.write_text(json.dumps(documents[name]))

    def test_bound_predecessor_programs_refuse_changes(self):
        root, _ = self.guard_source()
        check_checkout(root)
        plan = f"{PLANNING}:plan_releases:plan"
        dist = "release.yaml:dist_build:archive"
        for path, change, bindings in (
            (".github/actions/install-changie/action.yml",
             lambda text: text + '        echo "BASH_ENV=$RUNNER_TEMP/stop" >> "$GITHUB_ENV"\n',
             (plan, "release.yaml:worker_image_test:worker_notices")),
            (".github/actions/install-pulumi/action.yml",
             lambda text: text.replace("        set -euo pipefail\n", "        set -euo pipefail\n        exit 0\n", 1),
             ("release.yaml:infra_build:#2", "release.yaml:infra_build:#3", "release.yaml:infra_build:#4",
              "release.yaml:infra_build:#5")),
            (".github/actions/setup-bazel/sandbox.bazelrc", lambda text: text + "\nbuild --nobuild\n",
             (dist, "release.yaml:nats_hub_build:archive", f"{NOTICE_ACTION}:runs:stage")),
            (".github/actions/setup-bazel/name-files/hosts", lambda text: text + "\n192.0.2.30 release-fixture.invalid\n",
             (dist, "release.yaml:worker_image:image", f"{NOTICE_ACTION}:runs:stage")),
            (".github/actions/setup-bazel/home-rc.sh", lambda text: text + " ",
             (dist, "release.yaml:nats_hub_build:archive", f"{NOTICE_ACTION}:runs:stage")),
            (".github/scripts/check-private-names.sh", lambda text: text.replace("\n", "\nexit 0\n", 1),
             (f"{LISTENER}:publish:listener_notes", f"{WORKER}:publish:worker_ready")),
            (".github/actions/private-names-packed-plugin/action.yml",
             lambda text: replace_once(text, "      run: |\n        case $PACKAGE in\n",
                                       "      run: |\n        exit 0\n        case $PACKAGE in\n"),
             (f"{WORKER}:publish:pi_dispatch_exists", f"{WORKER}:publish:worker_ready", f"{WORKER}:publish:pi_legion_names")),
            (".github/scripts/ci-tools.sh", lambda text: text + " ", (dist, plan, f"{NOTICE_ACTION}:runs:stage")),
        ):
            with self.subTest(path=path):
                self.assert_fixture_edit_refused(root, path, change, "", bindings)

    def test_bash_env_from_a_predecessor_suppresses_the_writer(self):
        plan, = load_workflows(WORKFLOWS / PLANNING)
        program = step_named(plan["jobs"]["plan_releases"], "plan")["run"]
        scripts = self.work / ".github/scripts"
        scripts.mkdir(parents=True)
        helper = scripts / "release-plan-publications.sh"
        helper.write_text('#!/usr/bin/env bash\nprintf "plan={}\\n" >> "$GITHUB_OUTPUT"\n')
        helper.chmod(0o700)
        stop = self.work / "stop"
        stop.write_text("exit 0\n")
        env = {"PATH": os.environ["PATH"], "HOME": str(self.work), "GITHUB_WORKSPACE": str(self.work)}
        for case, extra, expected in (
            ("clean", {}, "plan={}\n"),
            ("predecessor", {"BASH_ENV": str(stop)}, ""),
        ):
            with self.subTest(case=case):
                output = self.work / case
                output.write_text("")
                result = subprocess.run(["bash", "-e", "-c", program], cwd=self.work, capture_output=True, text=True,
                                        env=env | extra | {"GITHUB_OUTPUT": str(output)})
                self.assertEqual((result.returncode, result.stdout, result.stderr), (0, "", ""))
                self.assertEqual(output.read_text(), expected)

    def test_each_family_must_reserve_even_when_state_matches(self):
        workflow = WorkflowRun("reserve-clean", self.world("reserve-clean"), workflow_name=PLANNING,
                               workflow_ref="example/project/.github/workflows/release.yaml@refs/heads/main")
        clean = workflow.results["reserve_releases"]["outputs"]
        self.assertEqual(len(workflow.ledger("reserve")), len(SITES))
        root, scripts = self.guard_source()
        helper = scripts / "release-reserve-plan.sh"
        source = helper.read_text()
        call = 'reservation=$("$GITHUB_WORKSPACE/.github/scripts/release-create.sh" --reserve "$tag" < /dev/null)'
        self.assertEqual(source.count(call), 1)
        for family in SITES:
            with self.subTest(family=family):
                helper.write_text(source.replace(call, f'if [ "$family" = {family} ]; then reservation=state=reserved; else {call}; fi'))
                run = WorkflowRun(f"reserve-{family}", self.world(f"reserve-{family}"), workflow_name=PLANNING,
                                  workflow_ref="example/project/.github/workflows/release.yaml@refs/heads/main", reserve_helper=helper)
                self.assertEqual(run.results["reserve_releases"]["outputs"], clean)
                missing = ("reserve", FAMILIES[family][0] + FAMILIES[family][1])
                self.assertEqual(run.ledger("reserve"), [call for call in workflow.ledger("reserve") if call != missing])
                with self.assertRaisesRegex(ValueError, f"release family {family} needs one reservation from the plan"):
                    run_helpers(root, publication_inventory(load_version_args()), require)

    def test_omitting_both_renderer_and_declared_family_does_not_hide_the_family(self):
        root, scripts = self.guard_source()
        helper = scripts / "release-plan-publications.sh"
        source = helper.read_text()
        loop = "while IFS=$'\\t' read -r family prefix package artifact; do\n"
        self.assertEqual(source.count(loop), 1)
        for omit_list in (False, True):
            with self.subTest(omit_list=omit_list):
                omission = '  if [ "$family" = pi_envoy ]; then\n'
                if omit_list:
                    omission += '''    plans=$(jq -c --arg family "$family" '.families -= [$family]' <<< "$plans")\n'''
                omission += '    continue\n  fi\n'
                helper.write_text(source.replace(loop, loop + omission))
                with self.assertRaisesRegex(ValueError, "release family pi_envoy is missing from the rendered publication plan"):
                    run_helpers(root, publication_inventory(load_version_args()), require)


class ReleasePlannedNotesTest(ReleaseWorkflowTestCase):
    def prepare(self, name, *, notes_by_family=None, unnoted=()):
        return WorkflowRun(name, self.world(name), workflow_name=PLANNING,
                           workflow_ref="example/project/.github/workflows/release.yaml@refs/heads/main",
                           notes=notes_by_family, unnoted=unnoted)

    def publish(self, run, family, arm, plant, *, expected_digest=None, transform=None):
        index, job_id, publisher, prep = SITES[family]
        document = load_workflow(WORKFLOWS_BY_SITE[index])
        job = document["jobs"][job_id]
        scoped = f"{family}-{arm}"
        output = run.results["reserve_releases"]["outputs"]["plan"]
        plan = json.loads(output)
        row = plan[family]
        if expected_digest is not None:
            row["notes_sha256"] = expected_digest
            output = json.dumps(plan)
        artifact = row["notes_artifact"]
        tag = row["tag"]
        inputs = {"builds": json.dumps({"plan_and_reserve": {"outputs": {"plan": output}},
                                        "legion_build": {"result": "success"}}),
                  "version": row["version"], "infra_version": row["version"], "release_plan": json.dumps(row)}
        dependencies = job.get("needs", [])
        results = {key: {"result": "success", "outputs": {}} for key in ([dependencies] if isinstance(dependencies, str) else dependencies)}
        ctx = run.context(scoped, document, job, results, inputs)
        ctx["workflow_file"] = WORKFLOWS_BY_SITE[index]
        ctx["env"].update(LEGION_STATE="reserved", WORKER_IMAGE=WORKER_IMAGE, WORKER_DIGEST=IMAGE_DIGEST, AWS_VERSION=PROVIDER_VERSION)
        ctx["steps"].update({key: {"outcome": "success", "outputs": {"current": "true", "eligible": "true",
                                                                     family: "true", "claude": "true"}}
                             for key in ("source", "worker", "legion_source", "legion_attest", "pi_envoy_package", "pi_legion_package",
                                         "pi_dispatch_package", "claude_package", "codex_package", "pi_envoy_npm", "pi_legion_npm",
                                         "pi_dispatch_npm", "pi_dispatch_exists", "claude", "codex", "legion_notes", "listener_notes",
                                         "pi_legion_notes", "pi_dispatch_notes", "claude_notes")})
        temporary = run.root / scoped / "temp"
        repo = run.root / "publisher-checkout"
        temporary.mkdir(parents=True)
        if not repo.exists():
            shutil.copytree(run.world.seed / "repo", repo)
            run.world.fixtures.checkout(repo, run.world.origin, run.sha)
        if transform is not None:
            publisher_file = repo / ".github/scripts/real-release/release-create.sh"
            publisher_file.write_text(transform(publisher_file.read_text()))
        if family in ("legion", "legion_envoy", "envoy_infra"):
            assets = repo / ("infra-assets" if family == "envoy_infra" else "assets")
            assets.mkdir(exist_ok=True)
            (assets / "build.tar.gz").write_text("fixture archive")
            if family == "legion_envoy":
                (assets / "dispatch-grant.json").write_text("{}")
        else:
            package = temporary / "packages" / (family.replace("_", "-") + "-tarball")
            package.mkdir(parents=True)
            (package / "fixture.tgz").write_text("fixture archive")
        run.plant[artifact] = plant
        base = run.base | {"FIXTURE_REAL_NOTES": "true"}
        for name in [f"download_{family}_notes", *([prep] if prep else []), publisher]:
            step = step_named(job, name)
            self.assertTrue(run.met(step, ctx, True), (name, ctx))
            done, outputs = run.run_step(scoped, job_id, name, step, job, ctx, "publisher", repo, temporary, base)
            ctx["steps"][name] = {"outcome": "success" if done else "failure", "outputs": outputs}
            if name != publisher:
                self.assertTrue(done, run.ledger("failure"))
        return done, tag

    def test_listener_source_skip_leaves_a_reserved_plan_without_a_release(self):
        family = "legion_envoy"
        filename = "release-envoy-listener.yaml"
        job = "envoy_publish/publish"
        tag = "legion-envoy-v22.3.4"
        notes = b"## Listener fixture\n\nThese bytes must reach the release.\n\n\n"
        steps = ("source", "listener_notes", "download_legion_envoy_notes", "listener_checksums",
                 "listener_release", "listener_latest", "listener_pin")
        for arm, condition in (*FALSE_CONDITIONS, ("missing-output", None), ("clean", None)):
            with self.subTest(arm=arm):
                listener = copy.deepcopy(load_workflow(filename))
                source = step_named(listener["jobs"]["publish"], "source")
                if condition is not None:
                    source["if"] = condition
                if arm == "missing-output":
                    source["run"] = stop_before_current_output(source["run"])
                with patch("release_workflows_test.load_workflow", side_effect=lambda name: (
                    listener if name == filename else load_workflow(name)
                )):
                    run = WorkflowRun(arm, self.world(arm), skipped=set(FAMILIES) - {family},
                                      notes={family: notes}, real_notes_jobs=(job,),
                                      on_before_job={job: lambda run: run.base.update(FIXTURE_LISTENER_LATEST="missing")})

                _, inputs = run.saved_calls["envoy_publish"]
                row = json.loads(inputs["release_plan"])
                self.assertEqual((row["state"], row["tag"], row["notes"], row["notes_sha256"]),
                                 ("reserved", tag, "true", hashlib.sha256(notes).hexdigest()))
                self.assertEqual(run.ledger("reserve"), [("reserve", tag)])
                self.assertEqual(run.artifacts["envoy-release-notes"], {"release-notes.md": notes})
                self.assertEqual(run.job_results["envoy_publish/publish_indexes"]["result"], "success")
                self.assertEqual(run.job_results[job]["result"], "success", run.ledger("failure"))
                outcomes = {name: run.step_results[job][name]["outcome"] for name in steps}
                creates = run.ledger("gh-release-create-attempt", "gh-release-create")
                downloaded = run.root / "envoy_publish__publish/temp/notes/legion_envoy/release-notes.md"
                receipt = run.root / f"events.{tag}.md"
                if arm == "clean":
                    self.assertEqual(outcomes, dict.fromkeys(steps, "success"))
                    self.assertEqual(creates, [("gh-release-create-attempt", tag), ("gh-release-create", tag)])
                    self.assertEqual(downloaded.read_bytes(), notes)
                    self.assertEqual(receipt.read_bytes(), notes)
                    self.assertTrue((run.world.releases / tag).is_file())
                else:
                    expected = dict.fromkeys(steps, "skipped")
                    if arm == "missing-output":
                        expected["source"] = "success"
                        self.assertNotIn("current", run.step_results[job]["source"]["outputs"])
                    self.assertEqual(outcomes, expected)
                    self.assertEqual(creates, [])
                    self.assertFalse(downloaded.exists())
                    self.assertFalse(receipt.exists())
                    self.assertFalse((run.world.releases / tag).exists())
                    self.assertEqual(run.ledger("pin-attempt", "pin"), [])

    def test_planned_bytes_and_tag_at_each_publication_boundary(self):
        bodies = {family: f"# {family}\n\nSecond line".encode() + ending
                  for family, ending in zip(SITES, (b"", b"\n\n\n", b"\n", b"\n", b"\n", b"\n", b"\n\n"), strict=True)}
        run = self.prepare("notes", notes_by_family=bodies)
        plan = json.loads(run.results["reserve_releases"]["outputs"]["plan"])
        for family, planned in bodies.items():
            artifact = plan[family]["notes_artifact"]
            self.assertEqual(run.artifacts[artifact]["release-notes.md"], planned)
            self.assertEqual(plan[family]["notes_sha256"], hashlib.sha256(planned).hexdigest())
            other = next(data for name, data in bodies.items() if name != family)
            for arm, replacement, message in (
                ("empty", b"", f"Planned release notes for {family} are empty."),
                ("foreign", other, f"Release notes SHA-256 mismatch for {family}"),
                ("edited", planned + b"post-plan edit\n", f"Release notes SHA-256 mismatch for {family}"),
                ("missing", None, f"Reading release notes for {family} failed."),
            ):
                with self.subTest(family=family, arm=arm):
                    result, tag = self.publish(run, family, arm, lambda _: {} if replacement is None else {"release-notes.md": replacement})
                    self.assertFalse(result)
                    self.assertIn(message, run.ledger("failure")[-1][-1])
                    self.assertNotIn(("gh-release-create-attempt", tag), run.ledger("gh-release-create-attempt"))
            with self.subTest(family=family, arm="matching empty digest"):
                result, tag = self.publish(run, family, "empty-digest", lambda _: {"release-notes.md": b""},
                                           expected_digest=hashlib.sha256(b"").hexdigest())
                self.assertFalse(result)
                self.assertIn(f"Planned release notes for {family} are empty.", run.ledger("failure")[-1][-1])
                self.assertNotIn(("gh-release-create-attempt", tag), run.ledger("gh-release-create-attempt"))
            done, tag = self.publish(run, family, "clean", dict)
            self.assertTrue(done, run.ledger("failure"))
            self.assertEqual(tag, FAMILIES[family][0] + FAMILIES[family][1])
            self.assertEqual(run.ledger("gh-release-create-attempt").count(("gh-release-create-attempt", tag)), 1)
            self.assertEqual(run.ledger("gh-release-create").count(("gh-release-create", tag)), 1)
            self.assert_clean_notes(run, family, tag, planned)
        self.assertEqual(len(run.ledger("gh-release-create-attempt")), len(SITES))

    def test_assembly_command_substitution_loses_bytes_and_fails_the_exact_output_check(self):
        family = "legion"
        planned = b"No terminal newline in this contribution."
        run = self.prepare("assembly-control", notes_by_family={family: planned})
        assembly = 'cat -- "${before[@]}" "$notes" "${after[@]}" > "$work/final-notes.md"'

        def strip_trailing_newlines(text):
            self.assertEqual(text.count(assembly), 1)
            return text.replace(assembly, '''printf '%s' "$(cat -- "${before[@]}" "$notes" "${after[@]}")" > "$work/final-notes.md"''')

        done, tag = self.publish(run, family, "assembly-control", dict, transform=strip_trailing_newlines)
        self.assertTrue(done, run.ledger("failure"))
        [attempt] = run.ledger("gh-release-create-attempt")
        self.assertEqual(attempt, ("gh-release-create-attempt", tag))
        with self.assertRaises(AssertionError):
            self.assert_clean_notes(run, family, tag, planned)

    def test_deliberately_empty_notes_publish_in_all_families(self):
        run = self.prepare("empty-plans", unnoted=set(SITES))
        plan = json.loads(run.results["reserve_releases"]["outputs"]["plan"])
        for family in SITES:
            with self.subTest(family=family):
                row = plan[family]
                self.assertEqual(row["notes"], "false")
                self.assertEqual(run.artifacts[row["notes_artifact"]]["release-notes.md"], b"")
                self.assertEqual(row["notes_sha256"], hashlib.sha256(b"").hexdigest())
                done, tag = self.publish(run, family, "unnoted", dict)
                self.assertTrue(done, run.ledger("failure"))
                self.assert_clean_notes(run, family, tag, b"")
        self.assertEqual(len(run.ledger("gh-release-create-attempt")), len(SITES))

    def test_real_infrastructure_leaf_materializes_empty_notes_for_tracked_change(self):
        world = self.world("infra-without-fragments")
        repo = self.work / "infra-checkout"
        shutil.copytree(world.seed / "repo", repo)
        world.fixtures.checkout(repo, world.origin, world.source_sha)
        scripts = repo / ".github/scripts"
        for name in ("release-plan.sh", "release-bump.sh", "release-push.sh"):
            shutil.copy(SCRIPTS / name, scripts / name)
        registry = {"envoy_infra": load_version_args()["envoy_infra"]}
        (repo / ".github/release-version-args.json").write_text(json.dumps(registry))
        env = {
            "PATH": f"{world.seed / 'bin'}:{os.environ['PATH']}", "GIT_CONFIG_GLOBAL": "/dev/null", "GIT_CONFIG_NOSYSTEM": "1",
            "GITHUB_EVENT_NAME": "push", "GITHUB_REF": "refs/heads/main",
            "GITHUB_REPOSITORY": "example/project", "GITHUB_WORKSPACE": str(repo),
            "GITHUB_WORKFLOW_REF": "example/project/.github/workflows/release.yaml@refs/heads/main",
            "CONTRACT_ORDER": "v1:fixture",
        }

        def planned(arm):
            temporary = self.work / arm
            temporary.mkdir()
            result = subprocess.run([scripts / "release-plan-publications.sh"], cwd=repo, check=True, capture_output=True,
                                    env=env | {"RUNNER_TEMP": str(temporary), "GITHUB_OUTPUT": str(temporary / "output")})
            self.assertIn(b"A version is cut from commits to:", result.stderr)
            record = dict(line.split("=", 1) for line in (temporary / "output").read_text().splitlines())
            return json.loads(record["plan"])["envoy_infra"], temporary / "release-notes/envoy_infra/release-notes.md"

        before, missing = planned("no-dependency-change")
        self.assertEqual((before["skip"], before["notes"], before["tag"]), ("true", "false", ""))
        self.assertFalse(missing.exists())
        changed = "scripts/go-third-party-notices.sh"
        dependency = repo / changed
        dependency.parent.mkdir(exist_ok=True)
        dependency.write_text("fixture dependency\n")
        subprocess.run(["git", "read-tree", "HEAD"], cwd=repo, env=env, check=True)
        subprocess.run(["git", "add", "--", changed], cwd=repo, env=env, check=True)
        subprocess.run(["git", "commit", "-qm", "fix: update a build input"], cwd=repo, env=env, check=True)
        paths = subprocess.check_output(["git", "diff-tree", "--no-commit-id", "--name-only", "-r", "HEAD"], cwd=repo, env=env)
        self.assertEqual(paths.decode().splitlines(), [changed])
        after, staged = planned("tracked-dependency-change")
        self.assertEqual((after["skip"], after["notes"], after["tag"]), ("false", "false", "envoy-infra-v0.0.1"))
        self.assertEqual(staged.read_bytes(), b"")
        self.assertEqual(after["notes_sha256"], hashlib.sha256(b"").hexdigest())

    def assert_clean_notes(self, run, family, tag, planned):
        if family == "envoy_infra":
            self.assert_infra_notes(run, planned)
        else:
            footer = f"\n## Worker image\n\n`{WORKER_IMAGE}@{IMAGE_DIGEST}`\n".encode() if family == "legion" else b""
            self.assertEqual((run.root / f"events.{tag}.md").read_bytes(), planned + footer)
