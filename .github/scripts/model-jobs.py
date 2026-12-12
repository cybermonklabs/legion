#!/usr/bin/env python3
"""Submit and continue native rows. Commands remain in .github/ci/model-checks.yaml.

The manager API and durable bucket records are the only remote execution interfaces.
No model manifest, checker decoder, GitHub token or private deployment default lives here.
"""
import argparse
import ast
import base64
import datetime as dt
import hashlib
import importlib.util
import json
import os
from pathlib import Path
import re
import shlex
import ssl
import subprocess
import sys
import tempfile
import urllib.error
import urllib.parse
import urllib.request

import yaml
import model_job_records

HERE = Path(__file__).resolve().parent
ROOT = HERE.parent.parent
WORKFLOW = ".github/ci/model-checks.yaml"
IMAGE = "docker.io/library/debian:bookworm-slim@sha256:e67eeead736ff7bbe258ef088bff683635c561b1fcfefad0806c1df4ab49ce0e"
spec = importlib.util.spec_from_file_location("model_process", HERE / "model-process.py")
process = importlib.util.module_from_spec(spec)
spec.loader.exec_module(process)


def now():
    return dt.datetime.now(dt.timezone.utc).isoformat().replace("+00:00", "Z")


def timestamp(value):
    match = re.fullmatch(r"(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)(?:\.(\d{1,9}))?Z", value)
    if not match:
        raise ValueError("record has an invalid UTC Written timestamp")
    dt.datetime.strptime(match[1], "%Y-%m-%dT%H:%M:%S")
    return match[1], (match[2] or "").ljust(9, "0")


def job_commit(job):
    metadata = job["metadata"]
    return metadata.get("annotations", {}).get("formal-model/commit", metadata.get("labels", {}).get("formal-model/commit", ""))


def slug(row):
    return (re.sub(r"[^A-Za-z0-9._-]", "-", row)[:50].strip("-._") + "-" + hashlib.sha256(row.encode()).hexdigest()[:8]).lstrip("-")


def catalog(text):
    job = yaml.safe_load(text)["jobs"]["formal-models-deep"]
    rows = [entry for entry in job["matrix"] if entry.get("route") == "build"]
    if not rows:
        raise ValueError("native workflow declares no build rows")
    return rows, job["steps"]


def load_catalog(commit):
    if not re.fullmatch(r"[0-9a-f]{40}|[0-9a-f]{64}", commit):
        raise ValueError("target commit must be a full lowercase SHA")
    if subprocess.call(["git", "cat-file", "-e", commit + "^{commit}"], cwd=ROOT, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL):
        subprocess.run(["git", "fetch", "--no-tags", "--depth=1", "origin", commit], cwd=ROOT, check=True)
    text = subprocess.check_output(["git", "show", commit + ":" + WORKFLOW], cwd=ROOT, text=True)
    return catalog(text)


def step_context(taken):
    return {key: {"outcome": "success" if value.get("verdict") == "pass" else "failure",
                  "outputs": {"verdict": value.get("verdict", "none")}} for key, value in taken.items()}


class NativePatches:
    """Keep one fault tree patched throughout its adjacent native observation steps."""

    def __init__(self):
        self.current = ("", "")

    def close(self):
        if self.current[1]:
            subprocess.run(["git", "apply", "-R", self.current[1]], cwd=ROOT, check=True)
            self.current = ("", "")

    def prepare(self, env):
        requested = (env.get("MODEL_FAULT", ""), env.get("MODEL_PATCH", ""))
        env.pop("MODEL_PATCH_APPLIED", None)
        if requested != self.current:
            self.close()
            if requested[1]:
                baseline = subprocess.call([sys.executable, str(HERE / "model-results.py"), "require-env"], cwd=ROOT, env=env)
                if baseline:
                    return  # The check's own wrapper records its missing baseline without applying a patch.
                subprocess.run(["git", "apply", "--check", requested[1]], cwd=ROOT, check=True)
                subprocess.run(["git", "apply", requested[1]], cwd=ROOT, check=True)
                self.current = requested
        if self.current[1]:
            env["MODEL_PATCH_APPLIED"] = self.current[1]


# A stop that left unused row credit resumes in a later Job. An exhausted bound reports timeout.
RESUMABLE = ("continues", "ledger", "interrupted")


def row_status(values, census_code):
    if census_code:
        return "noresult"
    if any(value.get("verdict") == "fail" for value in values):
        return "fail"
    if all(value.get("verdict") == "pass" for value in values):
        return "pass"
    if any(value.get("result_kind") in RESUMABLE for value in values) and all(
            value.get("verdict") == "pass" or value.get("result_kind") in RESUMABLE + ("baseline",) for value in values):
        return "continues"
    return "noresult"


def model_checks():
    """Each check of .dispatch/spec with the runner models, as (its test.job, its census entry)."""
    found = []
    for spec_file in sorted((ROOT / ".dispatch/spec").glob("*.yaml")):
        for document in yaml.safe_load_all(spec_file.read_text()):
            if not isinstance(document, dict) or document.get("type") != "check":
                continue
            test = document.get("test") or {}
            if test.get("runner") == "models":
                found.append((test.get("job"), dict(id=document["id"], runner="models", selector=test["selector"])))
    return found


def declarations(job):
    """The checks of .dispatch/spec with the runner models whose test.job is job, as the outcomes
    census reads them from spec-check."""
    return [check for check_job, check in model_checks() if check_job == job]


CALLER = ".github/workflows/ci-job-models.yaml"
# The explicit bounds each kind of .github/scripts/quint-check.sh needs, as its header defines them.
QUINT_BOUNDS = {
    "typecheck": ("--timeout",),
    "test": ("--samples", "--timeout"),
    "hold": ("--samples", "--steps", "--timeout"),
    "violate": ("--samples", "--steps", "--timeout"),
    "tlc": ("--heap", "--workers", "--timeout", "--transpile-timeout"),
    "verify": ("--steps", "--heap", "--timeout"),
}


def invocations(run):
    """Each argument list a native step's run executes, the body of each `bash -c` included."""
    words = shlex.split(run)
    found = [words]
    for index, word in enumerate(words[:-1]):
        if word == "-c":
            found += invocations(words[index + 1])
    return found


def checks_property(words):
    """Whether one call runs a property's checker: a Quint search or a named Go comparison."""
    for index, word in enumerate(words[:-1]):
        if word.endswith("quint-check.sh"):
            return words[index + 1] in ("hold", "violate", "tlc", "verify")
        if word.endswith("model-results.py"):
            return words[index + 1] == "go"
    return False


def bound_problems(where, words):
    """The missing or invalid explicit bounds of one quint-check.sh call."""
    at = next((index for index, word in enumerate(words) if word.endswith("quint-check.sh")), None)
    if at is None:
        return []
    kind = words[at + 1] if at + 1 < len(words) else ""
    if kind not in QUINT_BOUNDS:
        return [where + " calls quint-check.sh with no kind it defines: " + kind]
    problems = []
    for flag in QUINT_BOUNDS[kind]:
        value = words[words.index(flag) + 1] if flag in words[:-1] else ""
        if flag == "--heap":
            valid = re.fullmatch(r"[1-9][0-9]*[GgMm]", value)
        elif flag == "--steps" and kind == "verify":
            valid = re.fullmatch(r"0|[1-9][0-9]*", value)  # Zero steps is a real bound.
        else:
            valid = re.fullmatch(r"[1-9][0-9]*", value)
        if not valid:
            problems.append(where + " gives quint-check.sh " + kind + " no bound " + flag)
    return problems


def affected_code_problems(job, steps):
    """Check the steps target's literal data against its Go comparisons and code fault paths.

    The repository's tree aggregates hold whole directories. A comparison needs its package's tree,
    and a fault's source outside those trees needs its own file label in the same carrier.
    """
    carrier = ".github/ci/jobs/BUILD.bazel"
    target = job + "_steps"
    try:
        rules = ast.parse((ROOT / carrier).read_text()).body
    except SyntaxError as error:
        raise ValueError(carrier + " is not readable as BUILD metadata: " + str(error)) from error
    declarations = []
    for node in rules:
        if not isinstance(node, ast.Expr) or not isinstance(node.value, ast.Call):
            continue
        call = node.value
        if not isinstance(call.func, ast.Name) or call.func.id != "job_steps_test":
            continue
        fields = {field.arg: field.value for field in call.keywords}
        name = fields.get("name")
        if isinstance(name, ast.Constant) and name.value == target:
            declarations.append(fields)
    where = carrier + " target " + target
    if len(declarations) != 1:
        return [where + " has no unique job_steps_test declaration of its affected code"]
    data = ast.literal_eval(declarations[0].get("data"))
    if not isinstance(data, list) or not all(isinstance(label, str) for label in data):
        raise ValueError(where + " has no literal data list")
    labels = set(data)
    trees, sources = set(), set()
    for step in steps:
        for words in invocations(step["run"]):
            for index, word in enumerate(words[:-3]):
                if word.endswith("model-results.py") and words[index + 1] == "go":
                    trees.add(words[index + 3].split(":", 1)[0] + ":tree")
    patches = {step["env"]["MODEL_PATCH"] for step in steps if step["env"].get("MODEL_PATCH")}
    for patch in sorted(patches):
        if (ROOT / patch).is_file():
            sources.update(re.findall(r"(?m)^\+\+\+ b/(\S+)", (ROOT / patch).read_text()))
    problems = [where + " lacks affected code input " + tree for tree in sorted(trees - labels)]
    held_trees = [label[2:-len(":tree")] + "/" for label in labels if label.startswith("//") and label.endswith(":tree")]
    for source in sorted(sources):
        if source.startswith((".github/", "tests/models/")):
            continue
        path = Path(source)
        label = "//" + path.parent.as_posix() + ":" + path.name
        if label not in labels and not any(source.startswith(tree) for tree in held_trees):
            problems.append(where + " lacks affected code input " + label)
    return problems


def placement(model):
    """Each registration the native model lacks, as a line naming it: its directory, its README,
    its affected-code declaration, its caller parts, each bound, each property step and each planted
    fault, and the census of its steps against .dispatch/spec. An empty list places the model."""
    from ci_router_outputs import Evaluator, Refused, known, resolved_matrix

    problems = []
    directory = ROOT / "tests" / "models" / model
    prefix = "tests/models/" + model + "/"
    if not directory.is_dir():
        problems.append("the model directory " + prefix + " is missing")
    if not (directory / "README.md").is_file():
        problems.append("the model README " + prefix + "README.md is missing")
    native = yaml.safe_load((ROOT / WORKFLOW).read_text())["jobs"]
    caller = yaml.safe_load((ROOT / CALLER).read_text())["jobs"]
    registered, fast_rows, properties, expected = set(), 0, 0, {}
    for job, entry in native.items():
        rows = {row.get("row", row["part"]): row for row in entry["matrix"] if row.get("model") == model}
        if not rows:
            continue
        steps = [step for step in entry["steps"] if step.get("env", {}).get("MODEL_ROW") in rows]
        fast = entry.get("depth") == "ci"
        where = CALLER + " job " + job
        try:
            matrix = ((caller.get(job) or {}).get("strategy") or {}).get("matrix", {})
            caller_rows, _ = resolved_matrix(matrix, Evaluator({"inputs": {"models": model}}))
            known(caller_rows)
            caller_parts = set()
            for row in caller_rows:
                if row.get("model") == model:
                    part = row.get("part")
                    if not isinstance(part, str) or not part:
                        raise Refused("a caller row for model " + model + " has no part")
                    caller_parts.add(part)
        except Refused as failure:
            problems.append(where + " cannot resolve caller parts: " + str(failure))
        else:
            hosted_parts = {row["part"] for row in rows.values() if fast or row.get("route") == "github"}
            for part in sorted(hosted_parts - caller_parts):
                problems.append(where + " has no caller leg for native part " + part)
            for part in sorted(caller_parts - hosted_parts):
                problems.append(where + " caller part " + part + " has no hosted native declaration for model "
                                + model + " in " + WORKFLOW)
        if fast:
            # A fast row is a leg of the caller's job of the same id, which holds its bound and the
            # Bazel unit by which a change to the code the model covers selects the job.
            fast_rows += len(rows)
            limit = str((caller.get(job) or {}).get("timeout-minutes", ""))
            if not re.fullmatch(r"[1-5]", limit):
                problems.append(CALLER + " job " + job + " has no five-minute bound: timeout-minutes " + (limit or "absent"))
            env = (caller.get(job) or {}).get("env") or {}
            targets = {label for key, unit in env.items() if re.fullmatch(r"BAZEL_UNIT(_[2-9])?", key)
                       and str(unit).startswith(job + "/")
                       for label in str(env.get(key.replace("UNIT", "TARGETS"), "")).split()}
            if "//.github/ci/jobs:" + job + "_steps" not in targets:
                problems.append(CALLER + " job " + job + " declares no Bazel unit of //.github/ci/jobs:" + job + "_steps")
            problems += affected_code_problems(job, steps)
        for name, row in rows.items():
            if fast:
                valid = True
            elif row.get("route") == "build":
                valid = (isinstance(row.get("bound"), int) and row["bound"] > 0 and isinstance(row.get("workers"), int)
                         and row["workers"] > 0 and re.fullmatch(r"[1-9][0-9]*[GgMm]", str(row.get("heap", ""))))
            else:
                valid = isinstance(row.get("minutes"), int) and 0 < row["minutes"] <= 360
            if not valid:
                problems.append(job + " row " + row["part"] + " has no bound")
            if not any(step["env"]["MODEL_ROW"] == name and "MODEL_PATCH" not in step["env"] for step in steps):
                problems.append(job + " row " + row["part"] + " has no unpatched property, typecheck or test step")
        # Each step is the step of one check of .dispatch/spec (the census below).
        for step in steps:
            route = rows[step["env"]["MODEL_ROW"]].get("route")
            expected[step["id"].removeprefix("check-")] = "reconcile" if route == "build" else job + " / " + job
        seen = {}
        for step in steps:
            step_id, env = step["id"], step["env"]
            where = job + " step " + step_id
            for words in invocations(step["run"]):
                problems += bound_problems(where, words)
                for word in words:
                    if word.startswith(prefix) and not (ROOT / word).exists():
                        problems.append(where + " names " + word + ", which the model directory does not hold")
                if "MODEL_PATCH" not in env and checks_property(words):
                    properties += 1
            patch = env.get("MODEL_PATCH", "")
            words = shlex.split(step["run"])
            applies = words[words.index("patched") + 1] if "patched" in words[:-1] else ""
            if patch and fast:
                registered.add(patch)
            if patch and not (ROOT / patch).is_file():
                problems.append(where + " plants " + patch + ", which does not exist")
            if applies and applies != patch:
                problems.append(where + " applies " + applies + " but declares the fault " + (patch or "none"))
            baselines = json.loads(env.get("MODEL_BASELINES", "[]"))
            if patch and not baselines:
                problems.append(where + " plants a fault with no unpatched baseline of its row")
            for path in baselines:
                earlier = seen.get(Path(path).name.removesuffix(".json"))
                if earlier is None or earlier["env"]["MODEL_ROW"] != env["MODEL_ROW"]:
                    problems.append(where + " needs " + path + ", which no earlier step of its row writes")
                elif applies and "MODEL_PATCH" in earlier["env"]:
                    problems.append(where + " needs the patched result " + path + " as its unpatched baseline")
            seen[step_id] = step
    if not fast_rows:
        problems.append("the model has no fast row in " + WORKFLOW)
    if not properties:
        problems.append("the model registers no property step")
    for fault in sorted((directory / "faults").glob("*.patch")) if directory.is_dir() else []:
        name = fault.relative_to(ROOT).as_posix()
        if name not in registered:
            problems.append("the planted fault " + name + " has no step of the fast check")
    # The census of model-outcomes.sh over the whole model: one check for each step, with its job.
    listed = {check["selector"].removeprefix(model + " "): (check["id"], check_job)
              for check_job, check in model_checks() if check["selector"].startswith(model + " ")}
    for check, check_job in expected.items():
        if listed.get(check) != (check, check_job):
            problems.append("step check-" + check + " has no check of .dispatch/spec with the selector '"
                            + model + " " + check + "' and the job " + check_job)
    for check in sorted(set(listed) - set(expected)):
        problems.append("check " + listed[check][0] + " of .dispatch/spec has no step check-" + check)
    return problems


def worker(options):
    store = Path(options.store)
    store.mkdir(parents=True, exist_ok=True)
    commit = subprocess.check_output(["git", "rev-parse", "HEAD"], cwd=ROOT, text=True).strip()
    native = yaml.safe_load((ROOT / WORKFLOW).read_text())["jobs"][options.job]
    rows, steps = native["matrix"], native["steps"]
    row = next((row for row in rows if (row["part"] == options.part if options.part else row.get("row") == options.row)
                and (not options.model or row["model"] == options.model)), None)
    if row is None:
        raise ValueError("target row is absent from this commit's native steps")
    if options.command == "run" and row.get("route") == "build":
        raise ValueError("this row requires a build Job and a durable checkpoint store")
    options.model = row["model"]
    options.row = row.get("row", row["part"])
    identity = {"Model": options.model, "Depth": native["depth"], "Row": options.row, "Commit": commit}
    old = process.load(store / "row.json")
    if old is not None and old != identity:
        raise ValueError("row.json identity mismatch (model, depth, row or commit)")
    process.atomic(store / "row.json", identity)
    selected = [step for step in steps if step.get("env", {}).get("MODEL_ROW") == options.row and step.get("id", "").startswith("check-")]
    if not selected:
        raise ValueError("native row declares no check steps")
    scratch = Path(os.environ.get("RUNNER_TEMP", "/scratch"))
    results = scratch / "model-results"
    results.mkdir(parents=True, exist_ok=True)
    (store / "results").mkdir(exist_ok=True)
    # A row's continuations are one run. Never read a sibling row's result.
    common = dict(os.environ, MODEL_CHECKPOINT_DIR=str(store), MODEL_RUN=commit + "/" + options.row,
                  MODEL_COMMIT=commit, MODEL_ROW=options.row, MODEL_DEADLINE=str(options.deadline),
                  MODEL_ARTIFACTS=str(store / "artifacts"), RUNNER_TEMP=str(scratch))
    if options.command != "worker":
        common.pop("MODEL_CHECKPOINT_DIR", None)
    job = "reconcile" if options.command == "worker" else options.job + " / " + options.job
    # The declarations of this checkout, before any step: the census below reads them, and so does
    # the hosted job's outcomes step, which then builds no second spec-check.
    declaration_file = scratch / "model-declarations.json"
    process.atomic(declaration_file, declarations(job))
    # One trace directory for this invocation of this row alone, so the row's Go baseline and its
    # faults decode one trace set. The cache publishes only complete decoded traces, and no other
    # row, run or Job reads it. It caches no test result: every comparison still runs.
    traces = tempfile.TemporaryDirectory(prefix="model-traces-", dir=scratch.resolve())
    common["LEGION_TEST_MODEL_TRACE_CACHE"] = traces.name
    taken = {}
    patches = NativePatches()
    try:
        for step in selected:
            step_id = step["id"]
            target = results / (step_id + ".json")
            cached = process.load(store / "results" / target.name)
            if (cached and cached.get("verdict") in ("pass", "fail")
                    and all(cached.get(key) == common[key] for key in ("MODEL_RUN", "MODEL_COMMIT", "MODEL_ROW"))):
                process.atomic(target, cached)
                taken[step_id] = cached
                if options.steps_output:
                    process.atomic(options.steps_output, step_context(taken))
                continue
            env = dict(common)
            for key, value in step.get("env", {}).items():
                env[key] = str(value).replace("${{ runner.temp }}", str(scratch))
            env.update(MODEL_RESULT=str(target), MODEL_STEP_ID=step_id)
            target.unlink(missing_ok=True)
            command = step["run"]
            if "${{" in command:
                raise ValueError("native command contains a GitHub expression: " + step_id)
            with tempfile.NamedTemporaryFile(prefix="model-output-", dir=scratch) as output:
                env["GITHUB_OUTPUT"] = output.name
                patches.prepare(env)
                code = subprocess.call(["bash", "-e", "-o", "pipefail", "-c", command], cwd=ROOT / step.get("working-directory", "."), env=env)
            value = process.load(target)
            if value is None:
                value = {"verdict": "none", "result_kind": "infrastructure", "exit": code}
            taken[step_id] = value
            if options.steps_output:
                process.atomic(options.steps_output, step_context(taken))
            if value.get("verdict") in ("pass", "fail"):
                process.atomic(store / "results" / target.name, value)
    finally:
        patches.close()
        traces.cleanup()
    steps_context = step_context(taken)
    census_env = dict(common, MODEL_CHECKS_JSON=str(declaration_file), STEPS=json.dumps(steps_context),
                      GITHUB_OUTPUT=str(scratch / "model-census-output"))
    census_code = subprocess.call(["bash", str(HERE / "model-outcomes.sh"), options.model, job, "--leg", row["part"]], env=census_env)
    status = row_status(list(taken.values()), census_code)
    outcome = dict(identity, CheckedHead=commit, Status=status, ExitCode=0 if status == "pass" else 1, Written=now(),
                   Rows=[{"Check": key.removeprefix("check-"),
                          "Status": {"pass": "PASS", "fail": "FAIL"}.get(value.get("verdict"), "NORESULT"),
                          "Kind": value.get("result_kind", "infrastructure"), "Observation": value.get("observation", ""),
                          "Line": key + " " + json.dumps(value)} for key, value in taken.items()])
    process.atomic(store / "outcome.json", outcome)
    print(json.dumps(outcome))
    return outcome["ExitCode"]


def render(row, commit, options):
    deadline = min(86400, 1800 + row["bound"])
    identity = {"Model": row["model"], "Depth": "deep", "Row": row["row"], "Commit": commit}
    # Write invocation evidence before apt, git, Go or checker installation can fail.
    identity_prefix = json.dumps(identity)[:-1]
    quoted = "'" + identity_prefix.replace("'", "'\"'\"'") + "'"
    bootstrap = """started=$(date +%s)
tmp=$(mktemp /checkpoints/.started.XXXXXX)
printf '%s,\"Written\":\"%s\"}\\n' """ + quoted + """ "$(date -u +%Y-%m-%dT%H:%M:%S.%NZ)" > "$tmp"
mv -fT "$tmp" /checkpoints/started.json
apt-get update
apt-get install -y --no-install-recommends python3 python3-yaml git curl ca-certificates patch jq
mkdir repo
cd repo
git init -q
git fetch -q --depth 1 https://github.com/cybermonklabs/legion "$1"
git checkout -q --detach FETCH_HEAD
settings=$(bash .github/actions/install-model-tools/install.sh --java /scratch/model-tools)
while IFS= read -r setting; do export "$setting"; done <<< "$settings"
export PATH="${QUINT%/*}:$JAVA_HOME/bin:$PATH" RUNNER_TEMP=/scratch TMPDIR=/scratch
exec python3 .github/scripts/model-jobs.py worker --model "$2" --row "$3" --store /checkpoints --deadline "$((started + """ + str(deadline - 600) + "))\"\n"
    heap = row["heap"]
    amount = int(heap[:-1]) * (1024 if heap[-1].lower() == "g" else 1)
    resources = {"cpu": str(row["workers"]), "memory": str(amount + 2049) + "Mi", "ephemeral-storage": options.ephemeral_storage}
    labels = {"app.kubernetes.io/name": "formal-model", "formal-model/model": row["model"], "formal-model/commit": commit[:40], "formal-model/row": slug(row["row"])}
    prefix = "/".join(filter(None, [options.prefix, row["model"], commit, slug(row["row"])]))
    return {"apiVersion": "batch/v1", "kind": "Job", "metadata": {"generateName": "model-" + row["model"] + "-", "labels": labels,
            "annotations": {"formal-model/row": row["row"], "formal-model/commit": commit}},
            "spec": {"backoffLimit": 0, "activeDeadlineSeconds": deadline, "ttlSecondsAfterFinished": 86400,
                     "template": {"metadata": {"labels": labels, "annotations": {"formal-model/row": row["row"], "gke-gcsfuse/volumes": "true"}},
                                  "spec": {"activeDeadlineSeconds": deadline, "restartPolicy": "Never", "automountServiceAccountToken": False,
                                           "terminationGracePeriodSeconds": 30, "serviceAccountName": options.job_service_account,
                                           "nodeSelector": {"cloud.google.com/compute-class": options.compute_class},
                                           "containers": [{"name": "models", "image": IMAGE, "workingDir": "/scratch", "command": ["bash", "-ec", bootstrap, "models"],
                                                           "args": [commit, row["model"], row["row"]], "env": [{"name": "TMPDIR", "value": "/scratch"}],
                                                           "resources": {"requests": resources, "limits": resources},
                                                           "volumeMounts": [{"name": "scratch", "mountPath": "/scratch"}, {"name": "checkpoints", "mountPath": "/checkpoints"}]}],
                                           "volumes": [{"name": "scratch", "emptyDir": {}}, {"name": "checkpoints", "csi": {"driver": "gcsfuse.csi.storage.gke.io",
                                                       "volumeAttributes": {"bucketName": options.checkpoint_bucket, "mountOptions": "only-dir=" + prefix + ",implicit-dirs"}}}]}}}}


class API:
    def request(self, operation, url, token="", body=None, method=None, optional=False, context=None):
        headers = {"Content-Type": "application/json"}
        if token:
            headers["Authorization"] = "Bearer " + token
        data = None if body is None else json.dumps(body).encode()
        request = urllib.request.Request(url, data=data, headers=headers, method=method)
        try:
            with urllib.request.urlopen(request, timeout=60, context=context) as response:
                raw = response.read(32 << 20)
                return json.loads(raw) if raw else {}
        except urllib.error.HTTPError as error:
            if optional and error.code == 404:
                return None
            # Error bodies can name private principals, namespaces, buckets or accounts. Logs are public.
            raise ValueError(operation + ": HTTP " + str(error.code)) from None
        except (OSError, json.JSONDecodeError):
            raise ValueError(operation + ": HTTP request or JSON response failed") from None

    def authenticate(self, options):
        url = os.environ.get("ACTIONS_ID_TOKEN_REQUEST_URL", "")
        request_token = os.environ.get("ACTIONS_ID_TOKEN_REQUEST_TOKEN", "")
        if not url or not request_token:
            raise ValueError("GitHub OIDC needs ACTIONS_ID_TOKEN_REQUEST_URL and ACTIONS_ID_TOKEN_REQUEST_TOKEN; grant permissions: id-token: write")
        parsed = urllib.parse.urlsplit(url)
        if parsed.scheme not in ("http", "https") or not parsed.hostname or parsed.username:
            raise ValueError("invalid GitHub OIDC request URL")
        query = urllib.parse.parse_qsl(parsed.query)
        query = [(k, v) for k, v in query if k != "audience"] + [("audience", "https://iam.googleapis.com/" + options.provider)]
        oidc_url = urllib.parse.urlunsplit(parsed._replace(query=urllib.parse.urlencode(query)))
        jwt = self.request("GitHub OIDC", oidc_url, request_token)["value"]
        scope = "https://www.googleapis.com/auth/cloud-platform"
        sts = self.request("Google STS", "https://sts.googleapis.com/v1/token", body={"audience": "//iam.googleapis.com/" + options.provider,
            "grantType": "urn:ietf:params:oauth:grant-type:token-exchange", "requestedTokenType": "urn:ietf:params:oauth:token-type:access_token",
            "scope": scope, "subjectTokenType": "urn:ietf:params:oauth:token-type:jwt", "subjectToken": jwt})["access_token"]
        account = urllib.parse.quote(options.gcp_service_account, safe="")
        return self.request("IAM generateAccessToken", "https://iamcredentials.googleapis.com/v1/projects/-/serviceAccounts/" + account + ":generateAccessToken", sts,
                            {"scope": [scope, "https://www.googleapis.com/auth/userinfo.email"], "lifetime": "3600s"})["accessToken"]


def active(job):
    return not any(c.get("status") == "True" and c.get("type") in ("Complete", "Failed") for c in job.get("status", {}).get("conditions", []))


def reconcile(options):
    for name in ("provider", "gcp_service_account", "gcp_project", "cluster_location", "cluster", "namespace", "compute_class", "job_service_account", "checkpoint_bucket", "ephemeral_storage"):
        if not getattr(options, name).strip():
            raise ValueError("--" + name.replace("_", "-") + " is required")
    if options.prefix and (options.prefix.startswith("/") or any(part in ("", ".", "..") for part in options.prefix.split("/"))):
        raise ValueError("checkpoint prefix must be a clean relative path")
    if not options.records_dir or not options.retained_records:
        raise ValueError("--records-dir and --retained-records are required")
    if options.archive_id and not re.fullmatch(r"[1-9][0-9]*", options.archive_id):
        raise ValueError("--archive-id must be the successful upload action's artifact ID")
    retained, deliveries, settled = model_job_records.read_snapshot(options.retained_records, options.require_snapshot)
    directory = Path(options.records_dir)
    if options.archive_id:
        # The retire pass trusts only what the successful upload archived.
        archived, deliveries, settled = model_job_records.read_snapshot(directory, required=True)
    else:
        archived = retained
    directory.mkdir(parents=True, exist_ok=True)
    newest_archived = model_job_records.newest(archived)
    known = {}

    def record_path(record):
        return directory / model_job_records.record_name(record)

    for record in retained:
        target = record_path(record)
        existing = process.load(target)
        if existing is not None and existing != record:
            raise ValueError("a retained immutable Job record changed")
        process.atomic(target, record)
        known[target.name] = record
    if not options.archive_id:
        # Delivery and settlement are mutable knowledge beside, never inside, the Job records.
        for uid, checks in deliveries.items():
            process.atomic(directory / model_job_records.delivery_name(uid), {"Uid": uid, "Checks": sorted(checks)})
        for settled_model, settled_commit in settled:
            process.atomic(directory / model_job_records.settled_name(settled_model, settled_commit),
                           {"Model": settled_model, "Commit": settled_commit})
    head = subprocess.check_output(["git", "rev-parse", "HEAD"], cwd=ROOT, text=True).strip()
    commit = options.commit or (head if options.mode == "enroll" else "")
    if commit:
        load_catalog(commit)  # Refuse an invalid target before authentication.
    api = API()
    token = api.authenticate(options)
    quote = lambda s: urllib.parse.quote(s, safe="")
    cluster = api.request("GKE discovery", "https://container.googleapis.com/v1/projects/" + quote(options.gcp_project) + "/locations/" + quote(options.cluster_location) + "/clusters/" + quote(options.cluster), token)
    endpoint = cluster["endpoint"]
    if not endpoint or any(c in endpoint for c in "/?#@"):
        raise ValueError("GKE discovery returned an invalid endpoint")
    ca = base64.b64decode(cluster["masterAuth"]["clusterCaCertificate"], validate=True).decode()
    context = ssl.create_default_context(cadata=ca)
    jobs_url = "https://" + endpoint + "/apis/batch/v1/namespaces/" + quote(options.namespace) + "/jobs"
    bucket_url = "https://storage.googleapis.com/storage/v1/b/" + quote(options.checkpoint_bucket) + "/o"
    models = [options.model] if options.model else sorted({row["model"] for row in catalog((ROOT / WORKFLOW).read_text())[0]})
    failed = False
    reports = []
    for model in models:
        jobs, objects = [], []
        for target, base, query, list_key, token_key, parameter in (
                (jobs, jobs_url, {"labelSelector": "app.kubernetes.io/name=formal-model,formal-model/model=" + model}, "items", "continue", "continue"),
                (objects, bucket_url, {"prefix": "/".join(filter(None, [options.prefix, model])) + "/", "fields": "items(name,updated),nextPageToken"}, "items", "nextPageToken", "pageToken")):
            seen = set()
            while True:
                page = api.request("list Jobs" if target is jobs else "list row records", base + "?" + urllib.parse.urlencode(query), token, context=context if target is jobs else None)
                target.extend(page.get(list_key, []))
                next_page = page.get("metadata", {}).get(token_key, "") if target is jobs else page.get(token_key, "")
                if not next_page:
                    break
                if next_page in seen:
                    raise ValueError("repeated API continuation token")
                seen.add(next_page)
                query[parameter] = next_page
        commits = {commit} if commit else set()
        if not commit:
            for job in jobs:
                candidate = job_commit(job)
                if not re.fullmatch(r"[0-9a-f]{40}|[0-9a-f]{64}", candidate):
                    raise ValueError("a discovered Job has no full commit SHA")
                commits.add(candidate)
            prefix = "/".join(filter(None, [options.prefix, model])) + "/"
            for item in objects:
                parts = item["name"].removeprefix(prefix).split("/")
                if len(parts) == 3 and parts[-1] in ("row.json", "started.json", "outcome.json") and re.fullmatch(r"[0-9a-f]{40}|[0-9a-f]{64}", parts[0]):
                    commits.add(parts[0])
            # A settled commit has terminal, acknowledged records for every catalog row and no Job.
            commits = {candidate for candidate in commits if (model, candidate) not in settled
                       or any(job_commit(job) == candidate for job in jobs)}
        def newest(candidate):
            job_times = [timestamp(job["metadata"]["creationTimestamp"]) for job in jobs if job_commit(job) == candidate]
            if job_times:
                return max(job_times)
            record_times = [timestamp(item["updated"]) for item in objects if ("/" + model + "/" + candidate + "/") in ("/" + item["name"])]
            return max(record_times, default=("", ""))

        for target_commit in sorted(sorted(commits), key=newest, reverse=True):
            try:
                rows, _ = load_catalog(target_commit)
                rows = [row for row in rows if row["model"] == model and (not options.row or row["row"] == options.row)]
                if not rows:
                    raise ValueError("target model or row is absent at commit " + target_commit)
            except (ValueError, KeyError, OSError, subprocess.CalledProcessError) as error:
                print("model-jobs: native route unavailable at " + target_commit + ": " + str(error), file=sys.stderr)
                failed = True
                continue
            settled_rows = 0
            for row in rows:
                try:
                    matching = [job for job in jobs if job_commit(job) == target_commit and job["metadata"].get("labels", {}).get("formal-model/row") == slug(row["row"])]
                    latest = newest_archived.get((model, target_commit, row["row"]))
                    delivered = latest is not None and latest["Outcome"]["Status"] in model_job_records.TERMINAL and {
                        entry["Check"] for entry in latest["Outcome"]["Rows"]} <= deliveries.get(latest["Job"]["metadata"]["uid"], set())
                    state = "active"
                    if delivered and not matching:
                        # Dispatch stored every result of this terminal row. No bucket read or Job is needed.
                        state = latest["Outcome"]["Status"]
                        settled_rows += 1
                    elif not any(active(job) for job in matching):
                        prefix = "/".join(filter(None, [options.prefix, model, target_commit, slug(row["row"])]))
                        def read(name):
                            value = api.request("read " + name, bucket_url + "/" + quote(prefix + "/" + name) + "?alt=media", token, optional=True)
                            if value is not None and (any(value.get(k) != v for k, v in {"Model": model, "Depth": "deep", "Row": row["row"], "Commit": target_commit}.items()) or not value.get("Written")):
                                raise ValueError(name + " identity mismatch or missing Written time")
                            if value is not None:
                                timestamp(value["Written"])
                            return value
                        start, outcome = read("started.json"), read("outcome.json")
                        started_record = any(item["name"] in (prefix + "/row.json", prefix + "/started.json", prefix + "/outcome.json") for item in objects)
                        if start and (not outcome or timestamp(start["Written"]) > timestamp(outcome["Written"])):
                            raise ValueError("started.json has no outcome.json at or after its Written time; operator action is required")
                        if not outcome and (matching or started_record):
                            raise ValueError("started row has no outcome.json; operator action is required")
                        if outcome:
                            state = outcome["Status"]
                            if state not in ("pass", "fail", "notrun", "noresult", "continues"):
                                raise ValueError("outcome.json has an unknown Status")
                            if state == "pass" and (not outcome.get("Rows") or any(entry.get("Status") not in ("pass", "PASS") for entry in outcome["Rows"])):
                                raise ValueError("outcome.json claims pass without complete passing rows")
                            if any(timestamp(job["metadata"]["creationTimestamp"]) > timestamp(outcome["Written"]) for job in matching):
                                raise ValueError("newer Job ended without updating outcome.json")
                            proof_record = None
                            if matching:
                                proof_job = max(matching, key=lambda job: timestamp(job["metadata"]["creationTimestamp"]))
                                proof_record = model_job_records.retained_record(proof_job, outcome)
                                target = record_path(proof_record)
                                existing = process.load(target)
                                if existing is not None and existing != proof_record:
                                    raise ValueError("the retained Job UID is already bound to another outcome")
                                process.atomic(target, proof_record)
                                known[target.name] = proof_record
                                if proof_record not in archived and not options.dry_run:
                                    state = "awaiting-archive"
                            else:
                                for record in archived:
                                    metadata = record["Job"]["metadata"]
                                    if (metadata["annotations"]["formal-model/commit"] == target_commit
                                            and metadata["annotations"]["formal-model/row"] == row["row"]
                                            and metadata["labels"]["formal-model/model"] == model
                                            and model_job_records.retained_record(record["Job"], outcome) == record):
                                        proof_record = record
                                        break
                                if proof_record is None:
                                    raise ValueError("no retained manager-API Job record proves this row outcome's checked HEAD")
                            if state != "awaiting-archive":
                                if not options.dry_run:
                                    for job in matching:
                                        api.request("delete Job", jobs_url + "/" + quote(job["metadata"]["name"]), token,
                                                    {"kind": "DeleteOptions", "apiVersion": "v1", "propagationPolicy": "Background"}, method="DELETE", optional=True, context=context)
                        if not outcome or state == "continues":
                            document = render(row, target_commit, options)
                            if options.dry_run:
                                state = "would-submit"
                            else:
                                admitted = api.request("dry-run Job", jobs_url + "?dryRun=All", token, document, context=context)
                                if admitted.get("spec", {}).get("managedBy") != "kueue.x-k8s.io/multikueue":
                                    raise ValueError("dry-run Job did not name kueue.x-k8s.io/multikueue; no Job submitted")
                                api.request("create Job", jobs_url, token, document, context=context)
                                state = "submitted"
                    print("\t".join([model, target_commit, row["row"], state]))
                    if options.summary:
                        with open(options.summary, "a") as summary:
                            summary.write(" | ".join([model, target_commit, row["row"], state]) + "\n")
                    failed |= state not in ("active", "pass", "submitted", "would-submit", "awaiting-archive")
                except (ValueError, OSError, KeyError) as error:
                    # A refused route stops here. Inspect independent rows, never invent a fallback.
                    print("model-jobs: " + row["row"] + ": " + str(error), file=sys.stderr)
                    failed = True
            if (not options.archive_id and not options.row and not options.dry_run and settled_rows == len(rows)
                    and not any(job_commit(job) == target_commit for job in jobs)):
                process.atomic(directory / model_job_records.settled_name(model, target_commit), {"Model": model, "Commit": target_commit})
    if not options.archive_id:
        # Report before archiving, so the archive carries Dispatch's acknowledgements. Never report twice.
        reports = model_job_records.undelivered(list(known.values()), deliveries)
        if options.reports:
            process.atomic(options.reports, reports)
    if os.environ.get("GITHUB_OUTPUT"):
        with open(os.environ["GITHUB_OUTPUT"], "a") as output:
            output.write("has-records=" + ("true" if any(directory.glob("*.json")) else "false") + "\n")
            output.write("has-reports=" + ("true" if reports else "false") + "\n")
    return int(failed)


def workflow_options():
    scratch = Path(os.environ["RUNNER_TEMP"])
    storage = process.load(HERE / "model-deep-storage.json")
    if not isinstance(storage, dict) or not isinstance(storage.get("ephemeralStorage"), str) or not storage["ephemeralStorage"]:
        raise ValueError("model-deep-storage.json has no measured ephemeralStorage quantity; no Job was submitted")
    values = {
        "provider": "PROVIDER", "gcp_service_account": "SERVICE_ACCOUNT", "gcp_project": "MANAGER_PROJECT",
        "cluster_location": "MANAGER_LOCATION", "cluster": "MANAGER_CLUSTER", "namespace": "NAMESPACE",
        "compute_class": "COMPUTE_CLASS", "job_service_account": "JOB_SERVICE_ACCOUNT", "checkpoint_bucket": "CHECKPOINT_BUCKET",
    }
    options = argparse.Namespace(**{name: os.environ.get(variable, "") for name, variable in values.items()})
    options.mode = os.environ["MODE"]
    if options.mode not in ("enroll", "reconcile"):
        raise ValueError("MODE must be enroll or reconcile")
    options.model, options.commit, options.row = (os.environ.get(name, "") for name in ("MODEL", "COMMIT", "ROW"))
    if options.row and not options.model:
        raise ValueError("ROW requires MODEL")
    options.prefix = ""
    options.summary = os.environ.get("GITHUB_STEP_SUMMARY", "")
    options.ephemeral_storage = storage["ephemeralStorage"]
    options.retained_records = str(scratch / "model-retained-records")
    options.records_dir = str(scratch / "model-job-records")
    options.reports = str(scratch / "model-deep-reports.json")
    options.archive_id = os.environ.get("ARCHIVE_ID", "")
    options.require_snapshot = os.environ.get("SNAPSHOT_REQUIRED") == "true"
    options.dry_run = False
    return options


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    sub = parser.add_subparsers(dest="command", required=True)
    sub.add_parser("workflow")
    for command in ("worker", "run"):
        execute = sub.add_parser(command)
        execute.add_argument("--model", default="")
        execute.add_argument("--row", default="")
        execute.add_argument("--part", default="")
        execute.add_argument("--job", choices=("model-merge-window", "formal-models-deep"), default="formal-models-deep")
        execute.add_argument("--store", default="")
        execute.add_argument("--deadline", type=float, default=0)
        execute.add_argument("--steps-output", default="")
    sub.add_parser("placement").add_argument("--model", required=True)
    submit = sub.add_parser("reconcile")
    submit.add_argument("--mode", choices=("enroll", "reconcile"), required=True)
    for name in ("model", "row", "commit", "provider", "gcp-service-account", "gcp-project", "cluster-location", "cluster", "namespace", "compute-class", "job-service-account", "checkpoint-bucket", "ephemeral-storage", "prefix", "summary", "records-dir", "retained-records", "reports", "archive-id"):
        submit.add_argument("--" + name, default="")
    submit.add_argument("--dry-run", action="store_true")
    submit.add_argument("--require-snapshot", action="store_true")
    options = parser.parse_args()
    if options.command == "workflow":
        return reconcile(workflow_options())
    if options.command == "placement":
        problems = placement(options.model)
        for problem in problems:
            print("model-jobs: placement: " + problem, file=sys.stderr)
        loaded = importlib.util.spec_from_file_location("model_results", HERE / "model-results.py")
        results = importlib.util.module_from_spec(loaded)
        loaded.loader.exec_module(results)
        return results.emit(results.result("fail" if problems else "pass", "placement"))
    if options.command == "worker":
        if not options.row or not options.store:
            raise ValueError("worker requires --row and --store")
        return worker(options)
    if options.command == "run":
        if not options.part:
            raise ValueError("run requires --part")
        with tempfile.TemporaryDirectory(prefix="model-row-", dir=os.environ.get("RUNNER_TEMP")) as directory:
            options.store = directory
            return worker(options)
    if options.row and not options.model:
        raise ValueError("--row requires --model")
    return reconcile(options)


if __name__ == "__main__":
    try:
        sys.exit(main())
    except (ValueError, KeyError, OSError, subprocess.CalledProcessError) as error:
        print("model-jobs: " + str(error), file=sys.stderr)
        sys.exit(1)
