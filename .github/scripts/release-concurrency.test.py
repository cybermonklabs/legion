#!/usr/bin/env python3
"""Offline release overlap replay; requires PyYAML, Git, Bash and jq.

Use RELEASE_REPLAY_TMP to keep fixtures and traces outside the Bazel test directory.
Only the triggers, job dependencies, conditions and concurrency boundaries
under test are interpreted. Builds get synthetic durations; the Listener's
version and latest decisions run the actual workflow shell steps.
"""

import json
import os
import re
import subprocess
import tempfile
import unittest
from collections import defaultdict, deque
from dataclasses import dataclass, replace
from fnmatch import fnmatchcase
from pathlib import Path

import yaml

import workflow_expressions as expressions


GITHUB = Path(__file__).resolve().parents[1]
REPOSITORY = "cybermonklabs/legion"
PACKAGES, LISTENER, INFRA = "release.yaml", "release-envoy-listener.yaml", "release-envoy-infra.yaml"
TREE_GATE = "release-tree-tested.yaml"
CANDIDATE = "image-candidate.yaml"
FINAL = "901d96f93991b9c6999a43aac54a545979cc5ac3"
PREFIX = "9f00e1a60a43dae12583577fecc17d0097f1a106"
SHARED_TREE = "5eee376cb0fa84d84687399324bc0577fe115120"
PREFIX_TREE = "f56c7135290000429f7729d1154994766821ec6f"
BYPASS_HEAD = "3d2dda5d5e46435948b86f1d7bd45387dc77d8b1"
OVERLAP_HEAD = "62547fb3c5fee32fccfc7d3eb6a1ab15b167b798"


@dataclass(frozen=True)
class Run:
    # Fields transcribed from /repos/cybermonklabs/legion/actions/runs/<id>.
    id: int
    name: str
    file: str
    event: str
    head_branch: str
    head_sha: str
    conclusion: str = "success"

    def payload(self):
        return {"id": self.id, "name": self.name, "path": f".github/workflows/{self.file}",
                "event": self.event, "head_branch": self.head_branch, "head_sha": self.head_sha,
                "conclusion": self.conclusion, "head_repository": {"full_name": REPOSITORY}}


STAGE = Run(50696953315, "CI", "ci.yaml", "push",
            "automation/merge-bot/01a295dc-8c4d-7359-b509-c2aeb15ede91/1",
            "dacabb8296f857c183aafec4dcb95e7b98f9a263")
NATIVE_CI = Run(50760582330, "CI", "ci.yaml", "merge_group",
                "gh-readonly-queue/main/pr-11249-b1ddce75e431fa459907f78c64122907951dd86b",
                "7ef78f498e5a8d54cc1781f989a7070c3aafc387")
NATIVE_CI_SUITE = 137151360790
ABORTED_STAGE = Run(50733703160, "CI", "ci.yaml", "push",
                   "automation/merge-bot/01a29705-c8a5-714c-9b74-512a2256cc60/1",
                   "fe13b72b765bcacb83722449f60ef6e6ae6a9c68")
ABORTED_TIP = Run(-5, "Release Packages", PACKAGES, "push", "main", "d6168247bbf28acfb397a4d880d337e87add1879")
PREFIX_PUSH = Run(50700736581, "Release Envoy Listener", LISTENER, "push", "main", PREFIX)
BYPASS_PUSH = Run(50568622432, "CI (main bypass check)", "main-bypass-check.yaml", "push", "main", BYPASS_HEAD)
BYPASS_CI = Run(50568649894, "CI", "ci.yaml", "workflow_dispatch", "main", BYPASS_HEAD)
BYPASS_CANCELLED = replace(BYPASS_CI, id=50568654781, conclusion="cancelled")
CANDIDATE_BUILD = Run(50752719042, "Release Envoy Listener · 6b2d01490e963327", LISTENER,
                      "workflow_dispatch", "legion/INFRA-7159.reach", "6428ea7f0a32da1d56f36b5bf06ce59cab7d1da0")
CANDIDATE_RECEIVER = Run(50753867730, "Image Candidate", CANDIDATE, "workflow_run", "main",
                         "b1ddce75e431fa459907f78c64122907951dd86b")
OVERLAP_PUSH = replace(PREFIX_PUSH, id=50458772296, head_sha=OVERLAP_HEAD)
OVERLAP_DISPATCH = replace(OVERLAP_PUSH, id=50459561159, event="workflow_dispatch")
FINAL_PUSH = replace(PREFIX_PUSH, id=-1, head_sha=FINAL)  # main commit record, not a run ID
FINAL_DISPATCH = replace(FINAL_PUSH, id=-4, event="workflow_dispatch")

# Extend the repository's expression reader only for replay inputs we supply.
expressions.MODELLED = re.compile(
    expressions.MODELLED.pattern + r"|github\.actor|github\.token|github\.ref_name|github\.event\.repository\.default_branch"
    r"|github\.event\.workflow_run\.(?:id|path|event|head_branch|head_sha|conclusion|head_repository\.full_name)"
    r"|jobs\.check\.outputs\.release_sha",
    re.I,
)


def context(run, workflow, source=None, source_name=None):
    event = {"repository": {"default_branch": "main"}, "action": "completed" if source else "",
             # The shared interpreter reads both operands of &&/||; unavailable GitHub
             # event properties read as empty in Actions, not as a refusal.
             "workflow_run": source.payload() if source else {
                 "id": "", "path": "", "event": "", "head_branch": "", "head_sha": "",
                 "conclusion": "", "head_repository": {"full_name": ""},
             }}
    return {"github": {"workflow": workflow["name"], "event_name": run.event,
                       "ref": f"refs/heads/{run.head_branch}", "ref_name": run.head_branch,
                       "sha": run.head_sha, "run_id": str(run.id), "repository": REPOSITORY,
                       "event": event, "token": ""},
            "inputs": {}, "needs": {}, "source_name": source_name}


def triggers(document):
    value = document.get("on", document.get(True))
    return value if isinstance(value, dict) else dict.fromkeys(value if isinstance(value, list) else [value])


def receives(document, ctx):
    github = ctx["github"]
    key = github["event_name"]
    on = triggers(document)
    if key not in on:
        return False
    filters = on[key] or {}
    unexpected = filters.keys() - {"branches", "branches-ignore", "types", "workflows", "inputs"}
    if unexpected:
        raise ValueError(f"{document['name']}: no replay input for {key} filters {unexpected}")
    branch = github["event"]["workflow_run"]["head_branch"] if key == "workflow_run" else github["ref_name"]
    include = filters.get("branches")
    matched = include is None
    for pattern in include or []:
        if fnmatchcase(branch, pattern.lstrip("!")):
            matched = not pattern.startswith("!")
    return (matched
            and not any(fnmatchcase(branch, pat) for pat in filters.get("branches-ignore", []))
            and ("types" not in filters or github["event"]["action"] in filters["types"])
            and ("workflows" not in filters or ctx["source_name"] in filters["workflows"]))


def needs(job):
    value = job.get("needs", [])
    return [value] if isinstance(value, str) else value


def enabled(job, ctx):
    failed = any(record["result"] in {"failure", "skipped"} for record in ctx["needs"].values())
    cancelled = any(record["result"] == "cancelled" for record in ctx["needs"].values())
    explicit_status = re.search(r"(?<![\w.])(?:always|success|failure|cancelled)\s*\(", str(job.get("if", "")), re.I)
    return (bool(explicit_status) or not (failed or cancelled)) and expressions.runs(
        job, expressions.Evaluator(ctx, failure=failed, cancelled=cancelled), "replayed job"
    )


@dataclass(frozen=True)
class Slot:
    group: str
    cancel: bool
    capacity: int

    @classmethod
    def read(cls, holder, ctx):
        spec = holder.get("concurrency")
        if spec is None:
            return None
        spec = {"group": spec} if isinstance(spec, str) else spec
        evaluate = expressions.Evaluator(ctx)
        group = expressions.text_of(expressions.interpolate(spec["group"], evaluate)).casefold()
        cancel = expressions.interpolate(spec.get("cancel-in-progress", False), evaluate)
        capacity = {"single": 1, "max": 100}[spec.get("queue", "single")]
        if not group or not isinstance(cancel, bool) or (capacity == 100 and cancel):
            raise ValueError(f"invalid concurrency policy: {spec}")
        return cls(group, cancel, capacity)


class Queue:
    """Repository-wide groups. Replay arrivals are at group-request time, not dispatch time."""

    def __init__(self):
        self.active = {}
        self.pending = defaultdict(deque)
        self.cancelled = []

    def enter(self, slot, item):
        if slot is None:
            return "running"
        group = slot.group
        if group not in self.active:
            self.active[group] = item
            return "running"
        waiting = self.pending[group]
        if slot.capacity == 1 and waiting:
            self.cancelled.append(waiting.popleft())
        if slot.cancel:
            self.cancelled.append(self.active[group])
            self.active[group] = item
            return "running"
        if len(waiting) == slot.capacity:
            self.cancelled.append(item)
            return "cancelled"
        waiting.append(item)
        return "pending"

    def finish(self, slot):
        del self.active[slot.group]
        waiting = self.pending[slot.group]
        if not waiting:
            return None
        item = waiting.popleft()
        self.active[slot.group] = item
        return item


def called(job):
    call = job.get("uses", "")
    prefix = "./.github/workflows/"
    return call.removeprefix(prefix) if call.startswith(prefix) else None


def result(status="success", **outputs):
    return {"result": status, "outputs": outputs}


class Workflows:
    def __init__(self):
        paths = sorted((GITHUB / "workflows").glob("*.y*ml"))
        self.docs = {path.name: yaml.safe_load(path.read_text()) for path in paths}

    def production_slot(self, run, source=None, **inputs):
        doc = self.docs[PACKAGES]
        source_name = self.docs[source.file]["name"] if source else None
        ctx = context(run, doc, source, source_name)
        dispatch = triggers(doc).get("workflow_dispatch") or {}
        ctx["inputs"] = {key: value.get("default", "") for key, value in dispatch.get("inputs", {}).items()}
        ctx["inputs"].update(inputs)
        ctx["github"]["actor"] = "github-actions[bot]"
        return (Slot.read(doc, ctx) if receives(doc, ctx) else None), ctx

    def check(self, job):
        child = called(job)
        return child == TREE_GATE or any(
            "release-tree-check.sh" in step.get("run", "") for step in job.get("steps", [])
        ) or bool(child and any(self.check(nested) for nested in self.docs[child]["jobs"].values()))

    def gates_and_builds(self):
        jobs = self.docs[PACKAGES]["jobs"]
        gates = {name for name, job in jobs.items() if self.check(job)}
        native = {name for name, job in jobs.items() if any(
            step.get("id") == "version" for step in job.get("steps", [])
        )}
        calls = {name: called(job) for name, job in jobs.items() if called(job) in {LISTENER, INFRA}}
        return gates, native, calls

    def upstream(self, name):
        dependencies = needs(self.docs[PACKAGES]["jobs"][name])
        return set(dependencies).union(*(self.upstream(dep) for dep in dependencies))

    def assert_read_only(self, file, name):
        doc = self.docs[file]
        job = doc["jobs"][name]
        permissions = job.get("permissions", doc.get("permissions"))
        if not isinstance(permissions, dict) or "write" in permissions.values():
            raise AssertionError(f"{file}:{name} does not declare read-only permissions")
        if child := called(job):
            for dep in self.docs[child]["jobs"]:
                self.assert_read_only(child, dep)

    def reached_builds(self, ctx, gates, builds, decision):
        # None represents an unfinished dependency. An empty release_sha from
        # the real gate is instead a completed result that authorizes no build.
        jobs = self.docs[PACKAGES]["jobs"]
        statuses = {name: decision for name in gates}

        def visit(name):
            if name not in statuses:
                job = jobs[name]
                dep = {dependency: visit(dependency) for dependency in needs(job)}
                statuses[name] = (None if None in dep.values() else
                                  result() if enabled(job, {**ctx, "needs": dep}) else result("skipped"))
            return statuses[name]

        reached = set()
        for name in builds:
            if (status := visit(name)) and status["result"] == "success":
                reached.add(name)
        return reached

    def assert_no_inner_slot(self, file, ctx, slot, include_workflow=True):
        doc = self.docs[file]
        holders = [doc] if include_workflow else []
        holders.extend(doc["jobs"].values())
        for holder in holders:
            inner = Slot.read(holder, ctx)
            if inner is not None and inner.group == slot.group:
                raise AssertionError(f"{file}: a nested job or workflow requests its enclosing slot {slot.group!r}")
        for job in doc["jobs"].values():
            if child := called(job):
                inputs = expressions.workflow_inputs(self.docs[child], job.get("with", {}), ctx)
                self.assert_no_inner_slot(child, {**ctx, "inputs": inputs}, slot)


GH_RECORDS = r"""#!/usr/bin/python3
import json
import os
import re
import subprocess
import sys
from pathlib import Path
from urllib.parse import parse_qs, urlsplit

args = sys.argv[1:]
if args[:2] == ['workflow', 'run'] and 'GH_CUE_LOG' in os.environ:
    with Path(os.environ['GH_CUE_LOG']).open('a') as log:
        print(json.dumps(args), file=log)
    sys.exit(int(os.environ['GH_CUE_STATUS']))
records = json.loads(Path(os.environ['GH_RECORDS']).read_text())
trace = Path(os.environ['GH_TRACE'])
try:
    if args[:2] == ['run', 'list'] and args[args.index('--event') + 1] == 'merge_group':
        key = 'merge-group'
    elif args[0] == 'api':
        if '--method' in args and args[args.index('--method') + 1] != 'GET':
            raise ValueError('only read-only requests are recorded')
        url, = (urlsplit(arg) for arg in args if arg.startswith('repos/cybermonklabs/legion/'))
        if url.path.endswith('/workflows/ci.yaml/runs'):
            key = 'ci:' + parse_qs(url.query)['event'][0]
        elif url.path.endswith('/workflows/release.yaml/runs'):
            fields = dict(args[index + 1].split('=', 1) for index, arg in enumerate(args) if arg in ('-f', '-F'))
            key = 'releases:' + fields['status']
        elif hit := re.search(r'/commits/([0-9a-f]+)/check-runs$', url.path):
            key = 'checks:' + hit[1]
        elif hit := re.search(r'/actions/runs/(\d+)/attempts/(\d+)/jobs$', url.path):
            key = 'jobs:' + hit[1] + ':' + hit[2]
        elif hit := re.search(r'/actions/runs/(\d+)$', url.path):
            key = 'run:' + hit[1]
        else:
            raise ValueError('no recorded endpoint')
    else:
        raise ValueError('no recorded command')
    response = records[key]
    body = json.dumps(response)
    if '--jq' in args:
        filtered = subprocess.run(['jq', '-r', args[args.index('--jq') + 1]], input=body, text=True, check=True,
                                  stdout=subprocess.PIPE)
        print(filtered.stdout, end='')
    else:
        print(body)
    with trace.open('a') as log:
        print(key, file=log)
except (ValueError, KeyError, subprocess.CalledProcessError) as error:
    with trace.open('a') as log:
        print(f'! {error}: {args}', file=log)
    sys.exit(97)
"""


class GitReceipts:
    """Only local Git state and registry read receipts; no fake publisher."""

    def __init__(self, workflows):
        root = os.environ.get("RELEASE_REPLAY_TMP") or os.environ.get("TEST_TMPDIR")
        self.path = Path(tempfile.mkdtemp(prefix="release-receipts-", dir=root))
        self.workflows = workflows
        (self.path / "bin").mkdir()
        (self.path / "home").mkdir()
        self.env = {"PATH": f"{self.path / 'bin'}:{os.defpath}", "HOME": str(self.path / "home"),
                    "LANG": "C", "GIT_CONFIG_NOSYSTEM": "1", "GIT_ALLOW_PROTOCOL": "file",
                    "GITHUB_WORKSPACE": str(self.path), "GITHUB_REPOSITORY_OWNER": "cybermonklabs",
                    "GITHUB_OUTPUT": str(self.path / "output"), "TMPDIR": str(self.path)}
        for name, script in {
            "gh": "echo 'unexpected GitHub request in offline replay' >&2; exit 97\n",
            "docker": """case "$*" in
  'buildx imagetools inspect --format {{.Manifest.Digest}} ghcr.io/cybermonklabs/legion/envoy:latest')
    printf '%s\\n' "$READ_DIGEST" ;;
  'buildx imagetools inspect --raw ghcr.io/cybermonklabs/legion/envoy:latest')
    printf '%s\\n' "$READ_MANIFEST" ;;
  *) echo 'unexpected registry operation in offline replay' >&2; exit 97 ;;
esac
""",
        }.items():
            path = self.path / "bin" / name
            path.write_text("#!/bin/bash\n" + script)
            path.chmod(0o700)
        links = self.path / ".github" / "scripts"
        links.parent.mkdir()
        links.symlink_to(GITHUB / "scripts", target_is_directory=True)
        self.git("init", "-q", "-b", "main")
        self.git("config", "user.name", "Release replay")
        self.git("config", "user.email", "replay@example.invalid")
        self.seed = self.commit("seed")
        self.git("tag", "legion-envoy-v1.0.0", self.seed)
        self.older = self.commit("older")
        self.newest = self.commit("newest")
        origin = self.path / "origin.git"
        self.git("clone", "--bare", "-q", str(self.path), str(origin))
        self.git("remote", "add", "origin", str(origin))
        self.git("checkout", "-q", "--detach", self.seed)
        self.divergent = self.commit("divergent")

    def command(self, *args, ok=True, **env):
        completed = subprocess.run(args, cwd=self.path, env={**self.env, **env}, text=True, capture_output=True)
        if ok and completed.returncode:
            raise AssertionError(f"{args[0:2]} returned {completed.returncode}: {completed.stderr}")
        return completed

    def git(self, *args):
        return self.command("git", *args).stdout.strip()

    def commit(self, label):
        (self.path / "library.txt").write_text(label + "\n")
        self.git("add", "library.txt")
        self.git("commit", "-qm", f"fix: {label}")
        return self.git("rev-parse", "HEAD")

    def listener_step(self, job, key, value):
        steps = self.workflows.docs[LISTENER]["jobs"][job]["steps"]
        step, = (step for step in steps if step.get(key) == value)
        return step

    def shell_step(self, step, commit, ok=True, **env):
        self.git("checkout", "-q", "--detach", commit)
        output = Path(self.env["GITHUB_OUTPUT"])
        output.write_text("")
        completed = self.command("bash", "--noprofile", "--norc", "-e", "-o", "pipefail", "-c", step["run"],
                                 ok=ok, GITHUB_SHA=commit, **env)
        return completed.returncode, dict(line.split("=", 1) for line in output.read_text().splitlines())

    def run_step(self, step, commit, **env):
        return self.shell_step(step, commit, **env)[1]

    def ci_cue(self, run, *, actor, triggering_actor, ci_ok, dispatch_status=0, **inputs):
        doc = self.workflows.docs[run.file]
        job = doc["jobs"]["release_cue"]
        ctx = context(run, doc)
        ctx["github"].update(actor=actor, triggering_actor=triggering_actor)
        typed_empty = {"string": "", "boolean": False, "number": 0}
        ctx["inputs"] = {key: spec.get("default", typed_empty[spec["type"]])
                         for key, spec in triggers(doc)["workflow_dispatch"]["inputs"].items()}
        ctx["inputs"].update(inputs)
        receipts = {"ci-ok": result(ci_ok)}
        ctx["needs"] = {name: receipts[name] for name in needs(job)}
        if not enabled(job, ctx):
            return []
        (self.path / "bin" / "gh").write_text(GH_RECORDS)
        cue = self.path / "ci-cue.jsonl"
        cue.write_text("")
        bound = {"GITHUB_REF": ctx["github"]["ref"], "GITHUB_REPOSITORY": REPOSITORY, "GITHUB_ACTOR": actor,
                 "GITHUB_RUN_ID": str(run.id), "GH_CUE_LOG": str(cue), "GH_CUE_STATUS": str(dispatch_status)}
        for step in job["steps"]:
            evaluator = expressions.Evaluator(ctx)
            if expressions.runs(step, evaluator, run.file):
                self.run_step(step, self.older, **bound, **expressions.evaluated_env(step, evaluator))
        return [json.loads(line) for line in cue.read_text().splitlines()]

    def preflight(self, commit, *, root=None, tested_tip=True, tested_bypass=True, foreign_bypass=False,
                  finished=None, marker=None, native_suite=None):
        """Run the actual checked-pin steps with recorded-style API data and local Git commits."""
        if root is None:
            _, root = self.workflows.production_slot(replace(FINAL_DISPATCH, head_sha=commit))
        records = {"merge-group": [], "ci:merge_group": {"workflow_runs": []},
                   "ci:push": {"workflow_runs": []}, "ci:workflow_dispatch": {"workflow_runs": []},
                   "releases:success": {"workflow_runs": []}}
        staged = (STAGE, self.newest, 1002) if tested_tip else (ABORTED_STAGE, self.divergent, 1002)
        for source, sha, suite in ((BYPASS_CI, self.older, 1001), staged):
            # These snapshots preserve the recorded CI event type and source
            # branch, with fixture commit trees and suite numbers.
            head = sha if source is BYPASS_CI else source.head_sha
            tree = self.git("rev-parse", f"{sha}^{{tree}}")
            records["ci:" + source.event]["workflow_runs"].append({
                **source.payload(), "head_sha": head, "head_commit": {"tree_id": tree}, "check_suite_id": suite,
            })
            records[f"checks:{head}"] = {"check_runs": [
                {"name": "ci-ok", "conclusion": "success" if source is not BYPASS_CI or tested_bypass else "failure",
                 "check_suite": {"id": suite}},
            ]}
        if native_suite is not None:
            # Rebase the recorded native CI head onto the local landed fixture,
            # preserving the check-suite ID and the native queue branch.
            records["ci:merge_group"]["workflow_runs"].append({
                **NATIVE_CI.payload(), "head_sha": self.newest, "check_suite_id": NATIVE_CI_SUITE,
            })
            records[f"checks:{self.newest}"] = {"check_runs": [
                {"name": "ci-ok", "conclusion": native_suite, "check_suite": {"id": NATIVE_CI_SUITE}},
                {"name": "ci-ok", "conclusion": "success", "check_suite": {"id": NATIVE_CI_SUITE + 1}},
            ]}
        if foreign_bypass:
            # A second full CI run is sufficient for the tree selector, but not
            # for the relay, whose run ID names only suite 1001.
            other = {**records["ci:workflow_dispatch"]["workflow_runs"][0], "id": 9001, "check_suite_id": 1003}
            records["ci:workflow_dispatch"]["workflow_runs"].append(other)
            records[f"checks:{self.older}"]["check_runs"].append({
                "name": "ci-ok", "conclusion": "success", "check_suite": {"id": 1003},
            })
        records.setdefault(f"checks:{commit}", {"check_runs": []})
        records.setdefault(f"checks:{self.newest}", {"check_runs": []})
        for source in (BYPASS_CI, BYPASS_CANCELLED):
            records[f"run:{source.id}"] = {**source.payload(), "head_sha": self.older, "status": "completed",
                                           "repository": {"full_name": REPOSITORY}, "actor": {"login": "github-actions[bot]"},
                                           "check_suite_id": 1001 if source is BYPASS_CI else 1004}
        if finished:
            records["releases:success"]["workflow_runs"].append(finished)
            records[f"jobs:{finished['id']}:{finished['run_attempt']}"] = {"jobs": [marker] if marker else []}

        gh = self.path / "bin" / "gh"
        gh.write_text(GH_RECORDS)
        api = self.path / "github.json"
        api.write_text(json.dumps(records))
        trace = self.path / "gh.trace"
        trace.write_text("")
        github = root["github"]
        bound = {"GITHUB_REF": github["ref"], "GITHUB_REPOSITORY": REPOSITORY, "GITHUB_ACTOR": github["actor"],
                 "GITHUB_EVENT_NAME": github["event_name"], "GITHUB_RUN_ID": github["run_id"],
                 "RELEASE_TREE_CHECK_GH": str(gh), "GH_RECORDS": str(api), "GH_TRACE": str(trace)}
        doc = self.workflows.docs[TREE_GATE]
        job = doc["jobs"]["check"]
        caller, = (job for job in self.workflows.docs[PACKAGES]["jobs"].values() if called(job) == TREE_GATE)
        ctx = {**root, "inputs": expressions.workflow_inputs(doc, caller.get("with", {}), root), "steps": {}}
        status = 0
        try:
            if not enabled(caller, root) or not enabled(job, ctx):
                return result("skipped")
            for step in job["steps"]:
                if "run" not in step:
                    if not step.get("uses", "").startswith("actions/checkout@"):
                        raise AssertionError(f"unmodelled gate action: {step}")
                    continue
                name = step.get("id")
                evaluator = expressions.Evaluator(ctx)
                if expressions.runs(step, evaluator, TREE_GATE):
                    status, outputs = self.shell_step(step, commit, ok=False, **bound,
                                                      **expressions.evaluated_env(step, evaluator))
                else:
                    outputs = {}
                if name:
                    ctx["steps"][name] = {"outputs": outputs}
                if status:
                    break
        finally:
            requests = trace.read_text().splitlines()
            if any(line.startswith("!") for line in requests):
                raise AssertionError(f"unexpected GitHub fixture reads for {commit}: {requests}")
        observed = {name: step["outputs"] for name, step in ctx["steps"].items()}
        if status:
            return {**result("failure"), "steps": observed}
        evaluator = expressions.Evaluator(ctx)
        job_outputs = {key: expressions.interpolate(value, evaluator) for key, value in job["outputs"].items()}
        evaluator = expressions.Evaluator({"jobs": {"check": {"outputs": job_outputs}}})
        outputs = {key: expressions.interpolate(output["value"], evaluator)
                   for key, output in triggers(doc)["workflow_call"]["outputs"].items()}
        return {**result(**outputs), "steps": observed}


    def version(self, commit):
        step = self.listener_step("release_build", "id", "version")
        return self.run_step(step, commit, LEGION_ENVOY_VERSION_ARGS="-- library.txt")["version"]

    def tag(self, commit, version, **kwargs):
        self.git("checkout", "-q", "--detach", commit)
        return self.command("bash", str(GITHUB / "scripts" / "release-push.sh"), "tag", version,
                            f"legion-envoy-v{version}", GITHUB_SHA=commit, **kwargs)

    def latest(self, commit, current):
        determine = self.listener_step("release_publish", "id", "latest")
        promote = self.listener_step("release_publish", "name", "Advance latest image")
        own = "sha256:" + "1" * 64
        output = self.run_step(determine, commit, RELEASE_SHA=commit, IMAGE="ghcr.io/cybermonklabs/legion/envoy", OWN_DIGEST=own,
                               READ_DIGEST="sha256:" + "2" * 64,
                               READ_MANIFEST=json.dumps({"annotations": {"org.opencontainers.image.revision": current}}))
        evaluator = expressions.Evaluator({"steps": {"latest": {"outputs": output}}})
        if not expressions.runs(promote, evaluator, LISTENER):
            return None
        return (expressions.interpolate(promote["env"]["SHA"], evaluator),
                expressions.interpolate(promote["env"]["DIGEST"], evaluator))


class ReleaseConcurrencyTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.flows = Workflows()

    def listener_ctx(self, run):
        return context(run, self.flows.docs[LISTENER])

    def baseline_window(self):
        doc = self.flows.docs[LISTENER]
        queue = Queue()
        repository = GitReceipts(self.flows)
        versions = []
        publishing = []
        for run, sha in [(OVERLAP_DISPATCH, repository.older), (OVERLAP_PUSH, repository.newest)]:
            ctx = self.listener_ctx(run)
            self.assertTrue(receives(doc, ctx))
            self.assertEqual(queue.enter(Slot.read(doc, ctx), run.id), "running")
            ctx["needs"] = {"ref": result(main="true"), "tree_tested": result(tested="true")}
            build = doc["jobs"]["release_build"]
            self.assertTrue(enabled(build, {**ctx, "needs": {dep: ctx["needs"][dep] for dep in needs(build)}}))
            self.assertEqual(queue.enter(Slot.read(build, ctx), run.id), "running")
            versions.append(repository.version(sha))
            publish = doc["jobs"]["release_publish"]
            ctx["needs"] = {dep: ctx["needs"].get(dep, result()) for dep in needs(publish)}
            self.assertTrue(enabled(publish, ctx))
            publishing.append(Slot.read(publish, ctx))
        self.assertEqual(versions, ["1.0.1", "1.0.1"])
        self.assertIsNotNone(publishing[0])
        self.assertEqual(publishing[0], publishing[1])
        self.assertEqual(queue.enter(publishing[0], OVERLAP_DISPATCH.id), "running")
        self.assertEqual(queue.enter(publishing[1], OVERLAP_PUSH.id), "pending")
        return ("Listener arrivals 50459561159 and 50458772296 both reached version selection before "
                f"the publish-only group {publishing[0].group!r}; fixture version receipts: {versions}")

    def test_production_slot_covers_all_publishers_before_any_build(self):
        slot, final_ctx = self.flows.production_slot(FINAL_PUSH)
        gates, native, calls = self.flows.gates_and_builds()
        if set(calls.values()) != {LISTENER, INFRA} and slot != Slot("release-production", False, 1):
            self.fail(self.baseline_window() + "; release.yaml does not hold the production slot for all three publishers")

        self.assertEqual(slot, Slot("release-production", False, 1))
        self.assertEqual(set(calls.values()), {LISTENER, INFRA})
        self.assertEqual(len(calls), 2, "each reusable publisher must run once per admitted intent")
        self.assertTrue(native, "did not find any native package version builds")
        self.assertTrue(gates, "did not find a read-only tree check in release.yaml")
        for name in gates:
            self.flows.assert_read_only(PACKAGES, name)
        package_jobs = self.flows.docs[PACKAGES]["jobs"]
        self.assertIn("publish", package_jobs)
        builds = native.union(calls, {"publish"}, {name for name, job in package_jobs.items()
                                                  if called(job) == "worker-image.yaml"})
        for name in builds:
            with self.subTest(publisher=name):
                self.assertTrue(gates.intersection(self.flows.upstream(name)), "publisher can start before the tree gate")
        for file in {LISTENER, INFRA}:
            self.assertIn("workflow_call", triggers(self.flows.docs[file]))

        self.replay_push_and_dispatch(gates)

        self.assertNotIn("dispatch_release", package_jobs, "production requires a second, synthetic dispatch")
        stage = replace(FINAL_PUSH, event="workflow_run", id=-2)
        bypass = replace(BYPASS_PUSH, event="workflow_dispatch", id=-3)
        stage_slot, stage_ctx = self.flows.production_slot(stage, STAGE)
        bypass_slot, bypass_ctx = self.flows.production_slot(bypass, ci_run_id=str(BYPASS_CI.id))
        self.assertNotEqual(stage.head_sha, STAGE.head_sha)
        self.assertNotEqual(PREFIX_TREE, SHARED_TREE)
        self.assertEqual(stage_slot, slot)
        failure_slot, _ = self.flows.production_slot(stage, replace(STAGE, conclusion="failure"))
        self.assertTrue(failure_slot is None or failure_slot.group != slot.group)
        self.assertEqual(bypass_slot, slot)
        self.assertIsNone(self.flows.production_slot(CANDIDATE_RECEIVER, CANDIDATE_BUILD)[0])
        manual_slot, _ = self.flows.production_slot(FINAL_DISPATCH)
        self.assertEqual(manual_slot, slot)
        merge_slot, _ = self.flows.production_slot(stage, NATIVE_CI)
        self.assertEqual(merge_slot, slot)
        for wrong_prefix in (replace(NATIVE_CI, head_branch=STAGE.head_branch),
                             replace(STAGE, head_branch=NATIVE_CI.head_branch)):
            self.assertNotEqual(self.flows.production_slot(stage, wrong_prefix)[0], slot)
        for description, source in (("full CI dispatch completion", BYPASS_CI),
                                    ("synthetic partial CI dispatch completion", replace(BYPASS_CI, id=-7))):
            with self.subTest(completion=description):
                completion_slot, _ = self.flows.production_slot(stage, source)
                self.assertNotEqual(completion_slot, slot, "CI workflow_dispatch completion can replace a production waiter")
                if completion_slot is not None:
                    fixture = GitReceipts(self.flows)
                    _, completion_ctx = self.flows.production_slot(replace(stage, head_sha=fixture.newest), source)
                    decision = fixture.preflight(fixture.newest, root=completion_ctx)
                    self.assertEqual(self.flows.reached_builds(completion_ctx, gates, builds, decision), set())


        prefix_ctx = self.flows.production_slot(PREFIX_PUSH)[1]
        later_ctx = self.flows.production_slot(replace(FINAL_PUSH, head_sha=CANDIDATE_RECEIVER.head_sha))[1]
        divergent_ctx = self.flows.production_slot(replace(FINAL_PUSH, head_sha=CANDIDATE_BUILD.head_sha))[1]
        for ctx, decision in ((stage_ctx, None), (bypass_ctx, None), (prefix_ctx, result(tested="false")),
                              (later_ctx, result()), (divergent_ctx, result("failure"))):
            self.assertEqual(self.flows.reached_builds(ctx, gates, builds, decision), set(),
                             "unfinished or rejected intent can start a publisher")

        repo = GitReceipts(self.flows)
        self.replay_ci_relay(repo, gates, native.union(calls), builds)
        older, latest = repo.older, repo.newest
        _, running_ctx = self.flows.production_slot(replace(bypass, head_sha=older), ci_run_id=str(BYPASS_CI.id))
        running = repo.preflight(older, root=running_ctx)
        self.assertEqual(running["outputs"]["release_sha"], older)
        roots = native.union(calls)
        self.assertEqual(self.flows.reached_builds(running_ctx, gates, roots, running), roots)

        # The gate starts only when Actions promotes the sole pending intent.
        # These 242 prefix arrivals and the final tested arrival make 243
        # requests while a publisher holds the group.
        queue = Queue()
        self.assertEqual(queue.enter(bypass_slot, BYPASS_CI.id), "running")
        prefixes = range(PREFIX_PUSH.id, PREFIX_PUSH.id + 242)
        for identifier in prefixes:
            prefix_slot, _ = self.flows.production_slot(replace(PREFIX_PUSH, id=identifier))
            self.assertEqual(prefix_slot, slot)
            self.assertEqual(queue.enter(prefix_slot, identifier), "pending")
            self.assertEqual(list(queue.pending[slot.group]), [identifier])
        self.assertEqual(queue.enter(stage_slot, stage.id), "pending")
        self.assertEqual(queue.active[slot.group], BYPASS_CI.id)
        self.assertEqual(queue.cancelled, list(prefixes))
        self.assertEqual(queue.finish(slot), stage.id)

        _, landed = self.flows.production_slot(replace(stage, head_sha=latest), STAGE)
        admitted = repo.preflight(latest, root=landed)
        self.assertEqual(admitted["outputs"]["release_sha"], latest)
        self.assertEqual(self.flows.reached_builds(landed, gates, roots, admitted), roots)
        admitted_ctx = {**landed, "needs": {gate: admitted for gate in gates}}
        self.flows.assert_no_inner_slot(PACKAGES, admitted_ctx, slot, include_workflow=False)
        for name in calls:
            self.assertEqual(expressions.interpolate(package_jobs[name]["with"]["release_sha"],
                                                     expressions.Evaluator(admitted_ctx)), latest)
        self.assertIsNone(queue.finish(slot))

        _, native_ctx = self.flows.production_slot(replace(stage, head_sha=latest), NATIVE_CI)
        native_pin = repo.preflight(latest, root=native_ctx, tested_tip=False, native_suite="success")
        self.assertEqual(native_pin["outputs"]["release_sha"], latest)
        self.assertEqual(self.flows.reached_builds(native_ctx, gates, roots, native_pin), roots)
        foreign_suite = repo.preflight(latest, root=native_ctx, tested_tip=False, native_suite="failure")
        self.assertFalse(foreign_suite["outputs"].get("release_sha"))
        self.assertEqual(self.flows.reached_builds(native_ctx, gates, builds, foreign_suite), set())

        # Counterfactual cancellation, grounded in a real batch whose tested
        # staging tree did not reach the actual main tip. A new untested
        # intent can take the pending place but cannot reach a publisher.
        queue = Queue()
        self.assertEqual(queue.enter(slot, "publisher still running"), "running")
        verified = replace(FINAL_PUSH, head_sha=older)
        verified_slot, verified_ctx = self.flows.production_slot(verified)
        self.assertEqual(repo.preflight(older, root=verified_ctx, tested_tip=False)["outputs"]["release_sha"], older)
        self.assertEqual(queue.enter(verified_slot, verified.id), "pending")
        stopped_slot, stopped_ctx = self.flows.production_slot(replace(ABORTED_TIP, head_sha=latest))
        self.assertEqual(queue.enter(stopped_slot, ABORTED_TIP.id), "pending")
        self.assertEqual(queue.cancelled, [verified.id])
        self.assertEqual(queue.active[slot.group], "publisher still running")
        self.assertEqual(queue.finish(slot), ABORTED_TIP.id)
        stopped = repo.preflight(latest, root=stopped_ctx, tested_tip=False)
        self.assertFalse(stopped["outputs"].get("release_sha"))
        self.assertEqual(self.flows.reached_builds(stopped_ctx, gates, builds, stopped), set())
        self.assertIsNone(queue.finish(slot))
        # Reusing the original event context models a manual rerun, not an
        # automated re-dispatch at the now-untested main tip.
        self.assertEqual(queue.enter(verified_slot, verified.id), "running")
        retry = repo.preflight(older, root=verified_ctx, tested_tip=False)
        self.assertEqual(retry["outputs"]["release_sha"], older)
        self.assertEqual(self.flows.reached_builds(verified_ctx, gates, roots, retry), roots)

        finished = {"id": OVERLAP_DISPATCH.id, "head_branch": "main", "head_sha": older,
                    "run_attempt": 1, "status": "completed", "conclusion": "success"}
        marker = {"id": 2001, "name": "Release graph finished", "conclusion": "success"}
        for description, source, expected, receipts in [
            ("successful same-SHA no-op does not suppress retry", older, older, {"finished": finished}),
            ("same SHA finished every publisher", older, "", {"finished": finished, "marker": marker}),
            ("finished descendant is not a same-SHA receipt", older, older,
             {"finished": {**finished, "head_sha": latest}, "marker": marker}),
            ("divergent source is not a main pin", repo.divergent, "", {}),
        ]:
            with self.subTest(receipt=description):
                decision = repo.preflight(source, **receipts)
                self.assertEqual(decision["outputs"].get("release_sha", ""), expected)
                actual = self.flows.reached_builds(final_ctx, gates, roots if expected else builds, decision)
                self.assertEqual(actual, roots if expected else set())

    def replay_push_and_dispatch(self, gates):
        packages = self.flows.docs[PACKAGES]
        caller_name, caller = next((name, job) for name, job in packages["jobs"].items() if called(job) == LISTENER)
        listener = self.flows.docs[LISTENER]
        for first, second in ((OVERLAP_PUSH, OVERLAP_DISPATCH), (OVERLAP_DISPATCH, OVERLAP_PUSH)):
            with self.subTest(overlap=f"{first.event} then {second.event}"):
                repo = GitReceipts(self.flows)
                queue = Queue()
                receipts = []
                # Historical event types and run IDs, with two local tested
                # commits and synthetic group-request order for each arm.
                active, waiting = [(run, *self.flows.production_slot(run)) for run in
                                   (replace(first, head_sha=repo.older), replace(second, head_sha=repo.newest))]

                def start(request):
                    run, _, root = request
                    gate = repo.preflight(run.head_sha, root=root)
                    self.assertEqual(gate["outputs"]["release_sha"], run.head_sha)
                    self.assertEqual(self.flows.reached_builds(root, gates, {caller_name}, gate), {caller_name})
                    call_ctx = {**root, "needs": {name: gate for name in gates}}
                    inputs = expressions.workflow_inputs(listener, caller["with"], call_ctx)
                    pin = inputs["release_sha"]
                    self.assertEqual(pin, run.head_sha)

                    github = root["github"]
                    ref_step = repo.listener_step("ref", "id", "ref")
                    ref_outputs = repo.run_step(
                        ref_step, pin, GITHUB_REF=github["ref"], GITHUB_REPOSITORY=github["repository"],
                        GITHUB_WORKFLOW_REF=f"{github['repository']}/.github/workflows/{PACKAGES}@{github['ref']}",
                        **expressions.evaluated_env(ref_step, expressions.Evaluator({"inputs": inputs})),
                    )
                    build_ctx = {**root, "inputs": inputs, "needs": {"ref": result(**ref_outputs)}}
                    self.assertTrue(enabled(listener["jobs"]["release_build"], build_ctx))
                    # Recreate the pinned shallow checkout; use the workflow's
                    # actual history/tag fetch and then its real version step.
                    repo.git("fetch", "--no-tags", "--depth=1", "origin", pin)
                    history = repo.listener_step("release_build", "name",
                                                 "Fetch the run's history and the legion-envoy-v* tags")
                    repo.run_step(history, pin, RELEASE_SHA=pin)
                    receipts.append((run.id, repo.version(pin)))

                def arrive(request):
                    run, slot, ctx = request
                    self.assertTrue(receives(packages, ctx))
                    state = queue.enter(slot, run.id)
                    if state == "running":
                        start(request)
                    return state

                self.assertEqual(arrive(active), "running")
                waiting_state = arrive(waiting)
                self.assertEqual(receipts, [(first.id, "1.0.1")])
                self.assertEqual(waiting_state, "pending")

                # Only the external write is replaced: persist the tag made
                # by the actual tag command in the private bare repository.
                # Remove its local copy so the waiting build must fetch it.
                repo.tag(repo.older, "1.0.1")
                tag = "legion-envoy-v1.0.1"
                first_tag = repo.git("rev-parse", f"refs/tags/{tag}")
                self.assertEqual(first_tag, repo.older)
                repo.git("--git-dir", str(repo.path / "origin.git"), "update-ref", f"refs/tags/{tag}", first_tag)
                repo.git("tag", "-d", tag)
                self.assertEqual(repo.git("tag", "--list", tag), "")
                self.assertEqual(queue.active[active[1].group], first.id)
                self.assertEqual(receipts, [(first.id, "1.0.1")])
                self.assertEqual(queue.cancelled, [])
                self.assertEqual(queue.finish(active[1]), second.id)
                start(waiting)
                self.assertEqual(receipts, [(first.id, "1.0.1"), (second.id, "1.0.2")])
                repo.tag(repo.newest, "1.0.2")
                self.assertEqual(repo.git("rev-parse", f"refs/tags/{tag}"), repo.older)
                self.assertEqual(repo.git("rev-parse", "refs/tags/legion-envoy-v1.0.2"), repo.newest)
                self.assertIsNone(queue.finish(waiting[1]))

    def replay_ci_relay(self, repo, gates, roots, builds):
        bot = "github-actions[bot]"  # Both actor fields of 50568649894 and 50568654781.
        cue, = repo.ci_cue(BYPASS_CI, actor=bot, triggering_actor=bot, ci_ok="success")
        self.assertEqual(cue, ["workflow", "run", PACKAGES, "--repo", REPOSITORY, "--ref", "main",
                               "-f", f"ci_run_id={BYPASS_CI.id}"])
        with self.subTest(cue="dispatch refusal surfaces as step failure"):
            job = self.flows.docs[BYPASS_CI.file]["jobs"]["release_cue"]
            self.assertIs(job.get("continue-on-error"), True, "a release cue must not fail the CI workflow")
            with self.assertRaisesRegex(AssertionError, "returned [1-9]"):
                repo.ci_cue(BYPASS_CI, actor=bot, triggering_actor=bot, ci_ok="success", dispatch_status=1)
            self.assertEqual([json.loads(line) for line in (repo.path / "ci-cue.jsonl").read_text().splitlines()], [cue])
        for description, run, actor, triggering_actor, status, inputs in [
            ("recorded cancelled CI", BYPASS_CANCELLED, bot, bot, "cancelled", {}),
            ("single-leg dispatch", BYPASS_CI, bot, bot, "success", {"job": "test-arm64"}),
            ("two-build comparison", BYPASS_CI, bot, bot, "success", {"two-builds-previous": "legion-v1.0.0"}),
            ("daily comparison", BYPASS_CI, bot, bot, "success", {"daily-comparison": True}),
            ("human-started retry of a bot run", BYPASS_CI, bot, "fixture-human", "success", {}),
            ("bot-started retry of a human run", BYPASS_CI, "fixture-human", bot, "success", {}),
        ]:
            with self.subTest(cue=description):
                self.assertEqual(repo.ci_cue(run, actor=actor, triggering_actor=triggering_actor, ci_ok=status, **inputs), [])

        # GH_CUE_LOG intercepts the CI shell step; the receiving event below
        # is synthesized at the same fixture SHA, not a historical release.
        ci_run_id = cue[-1].split("=", 1)[1]
        _, receiver = self.flows.production_slot(replace(FINAL_DISPATCH, head_sha=repo.older), ci_run_id=ci_run_id)
        matched = repo.preflight(repo.older, root=receiver)
        self.assertEqual(matched["steps"]["relay"]["match"], "true")
        self.assertEqual(matched["outputs"]["release_sha"], repo.older)
        self.assertEqual(matched["steps"]["check"]["tested"], "true")
        self.assertEqual(self.flows.reached_builds(receiver, gates, roots, matched), roots)

        with self.subTest(relay="foreign same-tree suite cannot authorize this relay"):
            _, manual = self.flows.production_slot(replace(FINAL_DISPATCH, head_sha=repo.older))
            general = repo.preflight(repo.older, root=manual, tested_bypass=False, foreign_bypass=True)
            self.assertEqual(general["outputs"]["release_sha"], repo.older)
            self.assertEqual(self.flows.reached_builds(manual, gates, roots, general), roots)
            foreign = repo.preflight(repo.older, root=receiver, tested_bypass=False, foreign_bypass=True)
            reached = self.flows.reached_builds(receiver, gates, builds, foreign)
            self.assertEqual(reached, set(), "relay borrowed a different CI run's passing suite on the same tree")
            self.assertNotEqual(foreign["steps"]["relay"].get("match"), "true")

        _, cancelled_receiver = self.flows.production_slot(replace(FINAL_DISPATCH, head_sha=repo.older),
                                                           ci_run_id=str(BYPASS_CANCELLED.id))
        cancelled = repo.preflight(repo.older, root=cancelled_receiver)
        self.assertEqual(cancelled["result"], "failure")
        self.assertEqual(cancelled["steps"]["relay"], {})
        self.assertNotIn("check", cancelled["steps"])
        self.assertEqual(self.flows.reached_builds(cancelled_receiver, gates, builds, cancelled), set())

        # The CI run is a wake-up, not the release pin. The fixture's
        # native dispatch captured the newer commit instead of the CI head.
        moved = replace(FINAL_DISPATCH, id=-8, head_sha=repo.newest)
        moved_slot, moved_ctx = self.flows.production_slot(moved, ci_run_id=ci_run_id)
        holder = replace(FINAL_PUSH, id=-9, head_sha=repo.seed)
        holder_slot, _ = self.flows.production_slot(holder)
        trace = repo.path / "gh.trace"
        for tip_tested in (True, False):
            with self.subTest(moved_relay="tested receiver" if tip_tested else "untested receiver"):
                push = replace(FINAL_PUSH, head_sha=repo.newest if tip_tested else repo.older)
                push_slot, push_ctx = self.flows.production_slot(push)
                # Independently qualify the push: the queued copy must never
                # reach this check if the receiver replaces it.
                control = repo.preflight(push.head_sha, root=push_ctx, tested_tip=tip_tested)
                self.assertEqual(control["outputs"]["release_sha"], push.head_sha)
                self.assertEqual(self.flows.reached_builds(push_ctx, gates, roots, control), roots)

                queue = Queue()
                self.assertEqual(queue.enter(holder_slot, holder.id), "running")
                self.assertEqual(queue.enter(push_slot, push.id), "pending")
                self.assertEqual(queue.enter(moved_slot, moved.id), "pending")
                self.assertEqual(queue.cancelled, [push.id])
                self.assertEqual(queue.active[holder_slot.group], holder.id)
                self.assertEqual(queue.finish(holder_slot), moved.id)
                decision = repo.preflight(repo.newest, root=moved_ctx, tested_tip=tip_tested)
                self.assertEqual(decision["outputs"].get("release_sha", ""), repo.newest if tip_tested else "",
                                 "the promoted relay must publish the receiving commit only if it passed CI")
                reads = trace.read_text().splitlines()
                self.assertEqual(reads[:2], [f"run:{BYPASS_CI.id}", f"checks:{repo.older}"],
                                 "the supplied older run's own suite must be validated first")
                self.assertEqual(decision["result"], "success")
                self.assertEqual(decision["steps"]["relay"]["match"], "true")
                self.assertEqual(decision["steps"]["check"]["tested"], "true" if tip_tested else "false")
                reached = self.flows.reached_builds(moved_ctx, gates, roots if tip_tested else builds, decision)
                self.assertEqual(reached, roots if tip_tested else set())
                self.assertIsNone(queue.finish(moved_slot))

        for description, source, evidence in (
            ("failed own suite", BYPASS_CI, {"tested_bypass": False}),
            ("foreign passing suite", BYPASS_CI, {"tested_bypass": False, "foreign_bypass": True}),
            ("cancelled source run", BYPASS_CANCELLED, {}),
        ):
            with self.subTest(moved_relay=description):
                _, invalid = self.flows.production_slot(moved, ci_run_id=str(source.id))
                decision = repo.preflight(repo.newest, root=invalid, **evidence)
                self.assertEqual(decision["result"], "failure", "moving main must not hide an invalid relay receipt")
                self.assertNotIn("check", decision["steps"])
                self.assertFalse(any(line.startswith("ci:") for line in trace.read_text().splitlines()))
                self.assertEqual(self.flows.reached_builds(invalid, gates, builds, decision), set())

    def test_real_off_main_candidate_receiver_has_no_production_slot(self):
        doc = self.flows.docs[CANDIDATE]
        job = doc["jobs"]["listener"]
        self.assertTrue(receives(self.flows.docs[LISTENER], self.listener_ctx(CANDIDATE_BUILD)))
        ctx = context(CANDIDATE_RECEIVER, doc, CANDIDATE_BUILD, self.flows.docs[LISTENER]["name"])
        self.assertTrue(receives(doc, ctx))
        self.assertTrue(enabled(job, ctx))
        self.assertEqual(ctx["github"]["ref"], "refs/heads/main")
        self.assertNotEqual(CANDIDATE_RECEIVER.head_sha, CANDIDATE_BUILD.head_sha)
        evaluator = expressions.Evaluator(ctx)
        download, = (step for step in job["steps"] if step.get("uses", "").startswith("actions/download-artifact@"))
        self.assertEqual(expressions.interpolate(download["with"]["run-id"], evaluator), CANDIDATE_BUILD.id)
        self.assertEqual(expressions.interpolate(job["env"]["HEAD_SHA"], evaluator), CANDIDATE_BUILD.head_sha)
        self.assertFalse(enabled(job, context(CANDIDATE_RECEIVER, doc, OVERLAP_DISPATCH, self.flows.docs[LISTENER]["name"])))
        self.assertFalse(enabled(job, context(CANDIDATE_RECEIVER, doc, replace(CANDIDATE_BUILD, conclusion="failure"),
                                              self.flows.docs[LISTENER]["name"])))
        prod, _ = self.flows.production_slot(FINAL_PUSH)
        if prod and prod.group == "release-production":
            queue = Queue()
            self.assertEqual(queue.enter(prod, "production"), "running")
            for holder, holder_ctx in ((self.flows.docs[LISTENER], self.listener_ctx(CANDIDATE_BUILD)), (doc, ctx), (job, ctx)):
                candidate = Slot.read(holder, holder_ctx)
                self.assertEqual(queue.enter(candidate, "candidate"), "running")
                self.assertEqual(queue.active[prod.group], "production")

    def test_taken_tag_refusal_and_fresh_version_use_git_state(self):
        repo = GitReceipts(self.flows)
        self.assertEqual(repo.version(repo.older), "1.0.1")
        stale = repo.version(repo.newest)
        self.assertEqual(stale, "1.0.1")
        repo.tag(repo.older, "1.0.1")
        self.assertEqual(repo.tag(repo.newest, stale, ok=False).returncode, 1)
        self.assertEqual(repo.git("rev-parse", "legion-envoy-v1.0.1"), repo.older)
        self.assertEqual(repo.version(repo.newest), "1.0.2")
        repo.tag(repo.newest, "1.0.2")
        self.assertEqual(repo.git("rev-parse", "legion-envoy-v1.0.2"), repo.newest)

    def test_real_latest_guard_rejects_late_older_and_divergent_images(self):
        repo = GitReceipts(self.flows)
        self.assertEqual(repo.latest(repo.older, repo.seed), (repo.older, "sha256:" + "1" * 64))
        self.assertEqual(repo.latest(repo.newest, repo.older), (repo.newest, "sha256:" + "1" * 64))
        self.assertIsNone(repo.latest(repo.older, repo.newest))
        self.assertIsNone(repo.latest(repo.divergent, repo.newest))


if __name__ == "__main__":
    unittest.main(verbosity=2)
