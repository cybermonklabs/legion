#!/usr/bin/env python3
import argparse
from contextlib import ExitStack
from datetime import datetime, timezone
from decimal import Decimal, InvalidOperation
import hashlib
from io import BytesIO
import json
import math
import os
import re
import shlex
import runpy
import shutil
import subprocess
import stat
import sys
from tempfile import TemporaryDirectory
import xml.etree.ElementTree as ET
from pathlib import Path
from urllib.parse import unquote, urlsplit
from uuid import uuid4


SHA = re.compile(r"[0-9a-f]{40}")
LABEL = re.compile(r"//[A-Za-z0-9_./-]*:[A-Za-z0-9_./+-]+")
INT32_MIN = -(2**31)
INT32_MAX = 2**31 - 1
INT64_MAX = 2**63 - 1
MAX_DURATION_SECONDS = 315_576_000_000
GENERATED_LOG_MARKER = "Generated test.log (if the file is not UTF-8, then this may be unreadable):"
BAZEL_LOG_END = b"INFO: Build Event Protocol files produced successfully."
BAZEL_INVOCATION = re.compile(r"[0-9a-f]{8}-(?:[0-9a-f]{4}-){3}[0-9a-f]{12}")
TEST_STATUSES = {
    "NO_STATUS", "PASSED", "FLAKY", "TIMEOUT", "FAILED", "INCOMPLETE", "REMOTE_FAILURE", "FAILED_TO_BUILD",
    "TOOL_HALTED_BEFORE_TESTING",
}
STRATEGIES = {"linux-sandbox", "processwrapper-sandbox", "worker", "local", "remote"}
BAZEL_STEP_OUTCOMES = {"success", "failure", "cancelled", "skipped"}


def write_json(path, value):
    path.write_text(json.dumps(value, indent=2) + "\n")


def git(checkout, *args):
    return subprocess.check_output(["git", "-C", str(checkout), *args], text=True).strip()


def exact_labels(value):
    labels = value.split()
    if not labels or len(set(labels)) != len(labels):
        raise ValueError("labels must be a nonempty list without duplicates")
    for label in labels:
        if not LABEL.fullmatch(label):
            raise ValueError(f"not an exact main-repository Bazel label: {label}")
        package, target = label[2:].split(":")
        if (
            target in {"all", "all-targets"}
            or "..." in label
            or any(part in {".", "..", ""} for part in (package.split("/") if package else []) + target.split("/"))
        ):
            raise ValueError(f"target patterns and noncanonical labels are not allowed: {label}")
    return labels


def prepare(args):
    args.output.mkdir(parents=True, exist_ok=True)
    base_input = {"base_sha": args.base_sha} if args.base_sha else {}
    write_json(args.output / "inputs.json", {
        "workflow_sha": args.workflow_sha, "tested_sha": args.tested_sha,
        "labels": args.labels, "request_id": args.request_id, "evidence": args.evidence,
        **base_input,
    })
    if args.evidence not in {"target-exit", "go-cases"}:
        raise ValueError("evidence must be target-exit or go-cases")
    for name, sha in (("workflow_sha", args.workflow_sha), ("tested_sha", args.tested_sha), *base_input.items()):
        if not SHA.fullmatch(sha):
            raise ValueError(f"{name} must be a full 40-character lowercase commit SHA")
    actual = git(args.workflow_checkout, "rev-parse", "HEAD")
    write_json(args.output / "commits.json", {
        "workflow_sha": actual, "requested_tested_sha": args.tested_sha,
    })
    if actual != args.workflow_sha:
        raise ValueError(f"workflow HEAD {actual} does not match workflow_sha {args.workflow_sha}")
    labels = exact_labels(args.labels)
    write_json(args.output / "request.json", {
        "workflow_sha": actual, "tested_sha": args.tested_sha,
        "labels": labels, "request_id": args.request_id, "evidence": args.evidence,
        "requires_bazel_log_size": True,
        "requires_bazel_invocation": True,
        "requires_bazel_step_outcome": True,
        **base_input,
    })
    (args.output / "labels.txt").write_text("".join(label + "\n" for label in labels))


def recorded_steps(variable):
    """The outcome of each step of the job that GitHub named in `variable`, or None when it holds no map.

    GitHub writes the steps context as a map of step id to a record with `outcome` and `conclusion`.
    A step that did not run is absent from it. Nothing here may raise: a stop record that fails to
    write leaves a cancelled job with no account of itself.
    """
    try:
        context = json.loads(os.environ.get(variable) or "{}")
    except ValueError:
        return None
    if not isinstance(context, dict):
        return None
    return {
        name: {"outcome": step.get("outcome"), "conclusion": step.get("conclusion")}
        for name, step in context.items() if isinstance(step, dict)
    }


def stopped(args):
    """Record why the job stopped, what had run and what evidence it had reached.

    A cancelled job reaches no verdict, and `collect` refuses a request whose `request.json` the job
    never wrote. This record is what the run leaves instead, and the upload step needs it to find a
    file at all. The draft is staged outside the uploaded directory and renamed into place, so the
    upload takes a whole record or none; when the write fails, `stop-reason.txt`, which the workflow
    writes first, is the record.
    """
    args.output.mkdir(parents=True, exist_ok=True)
    files = []
    for item in sorted(args.output.iterdir()):
        try:
            size = item.stat().st_size if item.is_file() else None
        except OSError:
            size = None
        files.append({"name": item.name, "bytes": size})
    steps = recorded_steps(args.steps_env)
    record = {
        "reason": args.reason,
        "recorded_at": datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
        "run_id": os.environ.get("GITHUB_RUN_ID", ""),
        "run_attempt": os.environ.get("GITHUB_RUN_ATTEMPT", ""),
        "job": os.environ.get("GITHUB_JOB", ""),
        "workflow_sha": args.workflow_sha, "tested_sha": args.tested_sha,
        **({"base_sha": args.base_sha} if args.base_sha else {}),
        "request_id": args.request_id, "labels": args.labels.split(), "evidence": args.evidence,
        "steps": steps, "evidence_files": files,
    }
    record_path = args.output / "stop-reason.json"
    draft = args.output.parent / "stop-reason.json.part"
    try:
        write_json(draft, record)
        os.replace(draft, record_path)
    except OSError:
        draft.unlink(missing_ok=True)
        raise
    ran = sorted(name for name, step in (steps or {}).items() if step["conclusion"] != "skipped")
    skipped = sorted(name for name, step in (steps or {}).items() if step["conclusion"] == "skipped")
    print(f"Stopped: {args.reason}. Steps that ran: {', '.join(ran) if ran else 'none'}.")
    if skipped:
        print(f"Steps the job skipped: {', '.join(skipped)}.")
    print(f"Evidence reached: {', '.join(item['name'] for item in files) if files else 'none'}.")


def request_at(output):
    return json.loads((output / "request.json").read_text())


def check_checkout(checkout, output, request):
    actual = git(checkout, "rev-parse", "HEAD")
    write_json(output / "commits.json", {
        "workflow_sha": request["workflow_sha"], "tested_sha": actual,
        "requested_tested_sha": request["tested_sha"],
    })
    if actual != request["tested_sha"]:
        raise ValueError(f"tested HEAD {actual} does not match tested_sha {request['tested_sha']}")
    if git(checkout, "status", "--porcelain", "--untracked-files=no"):
        raise ValueError("tested checkout has changes to tracked inputs")


def check(args):
    check_checkout(args.tested_checkout, args.output, request_at(args.output))


def cache(args):
    sha = request_at(args.output)["tested_sha"]
    repository = os.environ["GITHUB_REPOSITORY"]

    def ask(path):
        return json.loads(subprocess.check_output(["gh", "api", f"repos/{repository}/{path}"], text=True))

    def heads_at_the_commit(branch):
        return (
            isinstance(branch, dict) and isinstance(branch.get("name"), str) and branch["name"] != ""
            and isinstance(branch.get("commit"), dict) and branch["commit"].get("sha") == sha
        )

    branches = ask(f"commits/{sha}/branches-where-head")
    if not isinstance(branches, list) or not all(map(heads_at_the_commit, branches)):
        raise ValueError(f"GitHub answered with no list of branches whose head is {sha}")
    repository_commit = bool(branches)
    if not repository_commit:
        comparison = ask(f"compare/main...{sha}?per_page=1")
        standing = comparison.get("status") if isinstance(comparison, dict) else None
        if standing not in ("ahead", "behind", "diverged", "identical"):
            raise ValueError(f"GitHub did not say where {sha} stands against main")
        repository_commit = standing in ("behind", "identical")
    write_json(args.output / "cache.json", {
        "tested_sha": sha, "shared_cache": False, "repository_commit": repository_commit,
    })
    with open(os.environ["GITHUB_OUTPUT"], "a") as output:
        output.write("use=false\n")
    print(f"repository provenance for {sha}: {'repository' if repository_commit else 'fork'}")


def base_snapshots(output):
    return output.with_name("test-target-change-base")


def stage_base(args):
    request = request_at(args.output)
    check_checkout(args.tested_checkout, args.output, request)
    base = request.get("base_sha")
    if not base:
        return
    head = request["tested_sha"]
    if git(args.tested_checkout, "rev-parse", "--is-shallow-repository") == "true":
        git(args.tested_checkout, "-c", "protocol.version=2", "fetch",
            "--no-tags", "--unshallow", "--filter=blob:none", "origin", head)
    if base == head or git(args.tested_checkout, "--no-replace-objects", "merge-base", base, head) != base:
        raise ValueError(f"base_sha {base} must be a strict ancestor of tested_sha {head}")
    stager = Path(__file__).resolve().parents[2] / "bazel" / "stage-change-base.py"
    stage = runpy.run_path(str(stager))["stage"]
    stage(args.tested_checkout, base, base_snapshots(args.output), True, None)


def prepare_bazel_test(args, request):
    check_checkout(args.tested_checkout, args.output, request)
    bazel_config = ["--config=ci"]
    if base := request.get("base_sha"):
        snapshots = base_snapshots(args.output)
        if not snapshots.is_dir():
            raise ValueError(f"no staged snapshots for base_sha {base}")
        bazel_config.extend([
            f"--repo_env=LEGION_BASE_SHA={base}",
            f"--repo_env=LEGION_BASE_SNAPSHOTS={snapshots}",
        ])
    for label in request["labels"]:
        query = subprocess.run(
            ["bazel", "query", *bazel_config, "--lockfile_mode=error", "--output=label_kind", label],
            cwd=args.tested_checkout, text=True, capture_output=True,
        )
        with (args.output / "bazel.log").open("a") as log:
            log.write(query.stdout + query.stderr)
        sys.stdout.write(query.stdout)
        sys.stderr.write(query.stderr)
        if query.returncode:
            raise ValueError(f"bazel query failed for {label} (exit {query.returncode})")
        kind = query.stdout.split()
        if len(kind) != 3 or not kind[0].endswith("_test") or kind[1:] != ["rule", label]:
            raise ValueError(f"{label} is not a single Bazel test rule; suites and aliases are not accepted")
    if request["evidence"] == "go-cases":
        selected = "set(" + " ".join(request["labels"]) + ")"
        producer_query = (
            f"let requested = {selected} in "
            'let services = kind("^service_test rule$", $requested) + '
            'labels(service, kind("^timed_service_test rule$", $requested)) in '
            "$requested + $services + labels(test, $services) + labels(data, $requested)"
        )
        query = subprocess.run(
            ["bazel", "query", *bazel_config, "--lockfile_mode=error", "--output=streamed_jsonproto",
             "--noproto:rule_inputs_and_outputs", "--noproto:locations",
             "--proto:output_rule_attrs=data,tags,importpath,args,service,test,srcs,env", producer_query],
            cwd=args.tested_checkout, text=True, capture_output=True,
        )
        (args.output / "go-producers-query.jsonl").write_text(query.stdout)
        with (args.output / "bazel.log").open("a") as log:
            log.write(query.stderr)
        if query.returncode:
            raise ValueError(f"Go producer query failed (exit {query.returncode}): {query.stderr}")
        natives = sorted({producer["native"] for producer in go_graph(args.output, request["labels"]).values()})
        expression = (
            'json.encode({"label":str(target.label),"archives":['
            '{"label":str(a.data.label),"name":a.data.name,"importpath":a.data.importpath}'
            ' for k,v in providers(target).items() if k.endswith("//go/private:providers.bzl%GoArchive")'
            ' for a in v.direct'
            ' if a.data.label == target.label and a.data.name == target.label.name]})'
        )
        provider_command = [
            "bazel", "cquery", *bazel_config, "--lockfile_mode=error", "--output=starlark",
            f"--starlark:expr={expression}", "set(" + " ".join(natives) + ")",
        ]
        write_json(args.output / "go-producers-cquery-command.json", provider_command)
        provider = subprocess.run(provider_command, cwd=args.tested_checkout, text=True, capture_output=True)
        (args.output / "go-producers-cquery.jsonl").write_text(provider.stdout)
        with (args.output / "bazel.log").open("a") as log:
            log.write(provider.stderr)
        if provider.returncode:
            raise ValueError(f"Go producer provider query failed: {provider.stderr}")
        write_json(args.output / "go-producers.json", go_producers(args.output, request["labels"]))
    info = subprocess.check_output(
        ["bazel", "info", *bazel_config, "bazel-testlogs", "execution_root"],
        cwd=args.tested_checkout, text=True,
    )
    paths = dict(line.split(": ", 1) for line in info.splitlines())
    if not paths.get("bazel-testlogs") or not paths.get("execution_root"):
        raise ValueError("Bazel info omitted the testlogs path or execution root")
    (args.output / "testlogs-path").write_text(paths["bazel-testlogs"] + "\n")
    return Path(paths["execution_root"]).resolve(), bazel_config


def run(args):
    request = request_at(args.output)
    for name in (
        "bazel-prerequisite-error", "bazel-exit-code", "bazel-log-size", "bazel.log",
        "command.json", "bep.json", "testlogs-path", "bazel-run-id", "bazel-result.json", "proof.json",
        "replay-proof.json",
        "go-producers-query.jsonl", "go-producers-cquery-command.json",
        "go-producers-cquery.jsonl", "go-producers.json",
    ):
        (args.output / name).unlink(missing_ok=True)
    try:
        execution_root, bazel_config = prepare_bazel_test(args, request)
    except (OSError, ValueError, subprocess.CalledProcessError) as error:
        (args.output / "bazel-prerequisite-error").write_text(f"{error}\n")
        raise
    with TemporaryDirectory(prefix="exact-target-spawns-") as temporary:
        spawn_log = Path(temporary) / "spawns.zst"
        command = [
            "bazel", "test", *bazel_config, "--nocache_test_results",
            f"--build_metadata=COMMIT_SHA={request['tested_sha']}",
            f"--build_metadata=WORKFLOW_COMMIT_SHA={request['workflow_sha']}",
            "--build_metadata=REPO_URL=https://github.com/cybermonklabs/legion",
            f"--build_event_json_file={args.output / 'bep.json'}",
            "--build_event_json_file_path_conversion=false",
            f"--execution_log_compact_file={spawn_log}",
            "--remote_download_minimal", "--remote_download_regex=.*testlogs/.*/test[.](log|xml|outputs(/.*|_manifest/.*))$", "--jobs=64",
            *request["labels"],
        ]
        status = launch_bazel_test(args, command)
        try:
            receipt = capture_bazel_result(args.output, request, status, spawn_log, execution_root)
            write_json(args.output / "bazel-result.json", receipt)
        except (OSError, ValueError):
            if status == 0:
                raise
    if status:
        raise ValueError(f"bazel test exited {status}; evidence remains in {args.output}")


def launch_bazel_test(args, command):
    write_json(args.output / "command.json", command)
    (args.output / "bazel-run-id").write_text(f"{uuid4()}\n")
    with (args.output / "bazel.log").open("ab") as log:
        process = subprocess.Popen(command, cwd=args.tested_checkout, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
        with process.stdout:
            while chunk := process.stdout.read1(65536):
                log.write(chunk)
                log.flush()
                sys.stdout.buffer.write(chunk)
                sys.stdout.buffer.flush()
        status = process.wait()
        log_size = log.tell()
    (args.output / "bazel-log-size").write_text(f"{log_size}\n")
    (args.output / "bazel-exit-code").write_text(f"{status}\n")
    return status


def wrapper_suite(suite):
    cases = [child for child in suite if child.tag == "testcase"]
    outputs = [child for child in suite if child.tag == "system-out"]
    return (
        suite.tag == "testsuite" and len(list(suite)) == 2 and len(cases) == 1 and len(outputs) == 1
        and cases[0].get("name") == suite.get("name")
        and (outputs[0].text or "").lstrip().startswith(GENERATED_LOG_MARKER)
    )


def generated_wrapper(root):
    suites = list(root)
    return root.tag == "testsuites" and len(suites) == 1 and wrapper_suite(suites[0])


def report_root(path):
    try:
        return ET.parse(path).getroot()
    except (LookupError, UnicodeError) as error:
        raise ValueError(f"cannot decode test.xml: {error}") from error


def xml_skip_cases(root):
    return [
        {"name": case.get("name"), "classname": case.get("classname")}
        for case in root.iter("testcase") if case.find("skipped") is not None
    ]


def suite_cases(root):
    cases = []
    suites = [root]
    while suites:
        suite = suites.pop()
        for child in suite:
            if child.tag in {"testsuite", "testsuites"}:
                suites.append(child)
            elif child.tag == "testcase" and suite.tag == "testsuite":
                cases.append(child)
    if len(cases) != len(list(root.iter("testcase"))):
        raise ValueError("test.xml has a test case outside a suite")
    marked = any(
        [(child.get("name"), "classname" in child.attrib) for child in suite if child.tag == "testcase"]
        == [(suite.get("name"), False)]
        and any(child.tag == "system-out" and GENERATED_LOG_MARKER in (child.text or "") for child in suite)
        for suite in root.iter("testsuite")
    )
    if marked and not (generated_wrapper(root) or wrapper_suite(root)):
        raise ValueError("test.xml mixes a Bazel-generated wrapper with other suites")
    return cases


def skipped_cases(root):
    cases = [case for case in root.iter("testcase") if case.find("skipped") is not None]
    if sum(len(case.findall("skipped")) for case in cases) != len(list(root.iter("skipped"))):
        raise ValueError("test.xml declares a skip outside a test case")
    return cases


def validate_report(root):
    if root.tag not in {"testsuites", "testsuite"}:
        raise ValueError("test.xml has no JUnit test suite")
    cases = suite_cases(root)
    if not cases:
        raise ValueError("test.xml has no test cases")
    skipped = skipped_cases(root)
    for node in root.iter():
        if node.tag in {"failure", "error"}:
            raise ValueError(f"test.xml contains a {node.tag} case")
        if node.tag in {"testsuite", "testsuites"}:
            for attribute in ("disabled", "failures", "errors"):
                if int(node.get(attribute, "0")) != 0:
                    raise ValueError(f"test.xml reports {attribute} cases")
            if "skipped" in node.attrib and int(node.attrib["skipped"]) != sum(
                case.find("skipped") is not None for case in node.iter("testcase")
            ):
                raise ValueError("test.xml skip count does not match the skips its cases declare")
            if "tests" in node.attrib and int(node.attrib["tests"]) != len(list(node.iter("testcase"))):
                raise ValueError("test.xml case count does not match its declared tests")
        if node.tag == "testcase":
            if not node.get("name"):
                raise ValueError("test.xml contains an unnamed case")
            declares_skip = node.find("skipped") is not None
            statuses = {"run", "notrun", "skipped"} if declares_skip else {"run", "passed"}
            results = {"completed", "skipped"} if declares_skip else {"completed", "passed"}
            if node.get("status", "run") not in statuses or node.get("result", "completed") not in results:
                raise ValueError("test.xml contains a case that did not run")
    ran = len(cases) - len(skipped)
    if not ran:
        raise ValueError("test.xml reports only skipped cases")
    return ran, len(skipped), ("bazel_generated_wrapper" if generated_wrapper(root) else "test_xml")


def canonical(label):
    for prefix in ("@@//", "@//"):
        if label.startswith(prefix):
            return label[len(prefix) - 2:]
    return label


def absolute(label, package):
    """A label written in a BUILD file of `package` (`:name`, `name`, `//p`, `//p:name`), as
    //p:name; another repository's label as written."""
    label = canonical(label)
    if label.startswith("@"):
        return label
    if label.startswith("//"):
        path, colon, name = label[2:].partition(":")
        return f"//{path}:{name if colon else path.rsplit('/', 1)[-1]}"
    return f"//{package}:{label.removeprefix(':')}"


LABEL_VARIABLE = re.compile(r"\$\((?:rootpaths?|locations?|execpaths?|rlocationpaths?) ([^)\s]+)\)")


def bazel_args(args) -> list:
    """Tokenize a rule's `args` with Bazel's Bourne-shell quoting, preserving label expansions.
    Raises ValueError on unreadable quoting."""
    words = []
    for argument in args:
        if argument and not any(character in argument for character in "'\"\\ \t"):
            words.append(argument)
            continue
        variables = [match[0] for match in LABEL_VARIABLE.finditer(argument)]
        protected = argument
        for index, variable in enumerate(variables):
            protected = protected.replace(variable, f"\x00{index}\x00", 1)
        lexer = shlex.shlex(protected, posix=True)
        lexer.whitespace = " \t"
        lexer.whitespace_split = True
        lexer.commenters = ""
        tokens = list(lexer)
        for token in tokens:
            for index, variable in enumerate(variables):
                token = token.replace(f"\x00{index}\x00", variable)
            words.append(token)
    return words


def executable_label(word, package):
    """Read a runfile expansion used as a shell executable."""
    variable = LABEL_VARIABLE.fullmatch(word.removeprefix("./"))
    return absolute(variable.group(1), package) if variable else None


def service_executable_index(args, dispatch, package):
    """Skip the options consumed by the declared runner."""
    if dispatch:
        widths = {
            "--declare": 2, "--base-build": 2, "--tool": 2, "--wrapper": 2,
            "--tagged": 4, "--check": 2, "--test": 2,
        }
    else:
        widths = {"--tagged": 4, "--shard": 3, "--check": 2, "--native": 2}
    wrapper = not dispatch
    at = 0
    while at < len(args) and (option := args[at]) in widths:
        if option == "--wrapper":
            wrapper = (at + 1 < len(args)
                       and executable_label(args[at + 1], package) == "//bazel/go:wrapper.sh")
        at += widths[option]
    if not wrapper:
        return len(args)
    if dispatch and at < len(args) and args[at] == "--":
        at += 1
    return at


def attributes_of(rule):
    return {item["name"]: item for item in rule.get("attribute", [])}


def service_producer(label, kind, attributes, rules, inners):
    package = label[2:].partition(":")[0]
    args = bazel_args(attributes.get("args", {}).get("stringListValue", []))
    service_label = label
    refresh = "rerun the target to refresh Go case evidence"
    if kind == "timed_service_test":
        declared = attributes.get("service", {}).get("stringValue", "")
        if not declared:
            raise ValueError(f"{label}: missing declared timed service launcher in the target graph, {refresh}")
        service_label = absolute(declared, package)
        if (len(args) < 2 or not re.fullmatch(r"[1-9][0-9]*", args[0])
                or executable_label(args[1], package) != service_label):
            raise ValueError(f"{label}: invalid timed service launcher")
        args = args[2:]
    service = rules.get(service_label, {})
    service_package = service_label[2:].partition(":")[0]
    service_attrs = attributes_of(service)
    runner_ref = service_attrs.get("test", {}).get("stringValue", "")
    runner_label = absolute(runner_ref, service_package) if runner_ref else ""
    runner = rules.get(runner_label, {})
    if (service.get("ruleClass") not in {"service_test", "service_test_binary"}
            or runner.get("ruleClass") not in {"sh_test", "sh_binary"}):
        raise ValueError(f"{label}: missing declared service runner in the target graph, {refresh}")
    runner_package = runner_label[2:].partition(":")[0]
    runner_attrs = attributes_of(runner)
    sources = {absolute(src, runner_package) for src in runner_attrs.get("srcs", {}).get("stringListValue", [])}
    if not sources:
        raise ValueError(f"{label}: missing declared service runner sources in the target graph, {refresh}")
    with_tools = "//bazel/tools:with-tools.sh" in sources
    wrapped = None
    if with_tools:
        env = {entry.get("key"): entry.get("value", "")
               for entry in service_attrs.get("env", {}).get("stringDictValue", [])}
        if not env.get("LEGION_WRAPPED_TEST"):
            raise ValueError(f"{label}: missing LEGION_WRAPPED_TEST for the service runner, {refresh}")
        wrapped = executable_label(env["LEGION_WRAPPED_TEST"], service_package)
        sources = {wrapped}
    dispatch = "//packages/envoy/scripts:dispatch-build-test.sh" in sources
    wraps_go = dispatch or bool(sources & {"//bazel/go:wrapper.sh", "//bazel/go:service-test-run.sh"})
    legacy_wrapper = (not with_tools and len(inners) == 1 and args
                      and args[0] in {"--tagged", "--shard", "--check", "--native"})
    if wraps_go or legacy_wrapper:
        at = service_executable_index(args, dispatch, package)
        target = executable_label(args[at], package) if at < len(args) else None
    elif with_tools:
        target = wrapped
        runner_data = runner_attrs.get("data", {}).get("stringListValue", [])
        if (len(inners) == 1 and wrapped and wrapped.endswith(".sh")
                and wrapped in {absolute(item, runner_package) for item in runner_data}):
            target = inners[0]
    else:
        target = inners[0] if len(inners) == 1 else None
    if target not in inners:
        raise ValueError(f"{label}: no unambiguous existing Go producer in the target graph")
    runner_data = runner_attrs.get("data", {}).get("stringListValue", [])
    if target not in {absolute(item, runner_package) for item in runner_data}:
        raise ValueError(f"{label}: service runner does not directly hold the Go producer {target}")
    return target


def go_graph(output, labels):
    rules = {}
    for line in (output / "go-producers-query.jsonl").read_text().splitlines():
        row = json.loads(line)
        if row.get("type") == "RULE":
            rule = row["rule"]
            rules[canonical(rule["name"])] = rule
    producers = {}
    for label in labels:
        rule = rules.get(label, {})
        kind = rule.get("ruleClass")
        attributes = attributes_of(rule)
        if kind == "go_test":
            native = label
        else:
            inners = []
            for dependency in attributes.get("data", {}).get("stringListValue", []):
                dependency = canonical(dependency)
                inner = rules.get(dependency, {})
                tags = attributes_of(inner).get("tags", {}).get("stringListValue", [])
                if inner.get("ruleClass") in {"go_test", "go_test_binary"} and "ci-inner" in tags:
                    inners.append(dependency)
            if kind in {"service_test", "timed_service_test"}:
                native = service_producer(label, kind, attributes, rules, inners)
            elif kind == "sh_test" and len(inners) == 1:
                native = inners[0]
            else:
                raise ValueError(f"{label}: no unambiguous existing Go producer in the target graph")
        producers[label] = {"kind": kind, "native": native}
    return producers


def go_producers(output, labels):
    producers = go_graph(output, labels)
    effective = {}
    for line in (output / "go-producers-cquery.jsonl").read_text().splitlines():
        row = json.loads(line)
        label = canonical(row["label"])
        if label in effective:
            raise ValueError(f"{label}: repeated configured Go producer")
        archives = row.get("archives", [])
        if (
            len(archives) != 1 or canonical(archives[0].get("label", "")) != label
            or archives[0].get("name") != label.split(":")[1] or not archives[0].get("importpath")
        ):
            raise ValueError(f"{label}: missing or ambiguous effective Go producer importpath")
        effective[label] = archives[0]["importpath"]
    for producer in producers.values():
        native = producer["native"]
        if native not in effective:
            raise ValueError(f"{native}: missing configured Go producer")
        producer["importpath"] = effective[native]
    return producers


def bind_go_cases(checkout, label, destination, identity, result, producer, configured, completed, started):
    configuration = identity.get("configuration", {}).get("id")
    if (
        not started or not configuration or configured.get(label) != producer["kind"] + " rule"
        or (label, configuration) not in completed
        or identity not in completed[(label, configuration)]
    ):
        raise ValueError("missing configured/completed Go result binding")
    root = report_root(destination / "test.xml")
    if generated_wrapper(root):
        raise ValueError("Bazel-generated wrapper is not native Go case evidence")
    names = [case.get("name") for case in root.iter("testcase")]
    if len(set(names)) != len(names):
        raise ValueError("native XML repeats Go case identities")
    package = producer["importpath"]
    suites = root.findall("testsuite") if root.tag == "testsuites" else []
    tops = []
    bound_cases = 0
    for suite in suites:
        name = suite.get("name", "")
        top = name[len(package) + 1:] if name.startswith(package + ".") else ""
        if not top or "/" in top:
            raise ValueError("native Go XML package does not match the bound producer")
        cases = [case.get("name", "") for case in suite.iter("testcase")]
        if top not in cases or any(case != top and not case.startswith(top + "/") for case in cases):
            raise ValueError(f"native Go XML suite {name} holds a case of another top-level test")
        if any(case.get("classname") != package.rsplit("/", 1)[-1] for case in suite.iter("testcase")):
            raise ValueError("native Go XML classname does not match the bound producer")
        tops.append(top)
        bound_cases += len(cases)
    if not suites or len(set(tops)) != len(tops):
        raise ValueError("native Go XML has no per-test suite of the bound producer")
    if bound_cases != len(names):
        raise ValueError("native Go XML has cases outside the bound producer suites")
    duration = result.get("testAttemptDurationMillis")
    duration = float(duration) / 1000 if duration is not None else float(result.get("testAttemptDuration", "").removesuffix("s"))
    if not math.isfinite(duration) or duration <= 0:
        raise ValueError("Go conversion needs a positive BEP attempt duration")
    events_path = destination / "go-events.jsonl"
    with (destination / "test.log").open("rb") as source, events_path.open("wb") as target:
        conversion = subprocess.run(
            ["go", "tool", "test2json", "-t", "-p", package], stdin=source, stdout=target,
            stderr=subprocess.PIPE, cwd=checkout,
            env=dict(os.environ, GOTOOLCHAIN="local", GOPROXY="off", GOSUMDB="off"),
        )
    if conversion.returncode:
        raise ValueError(f"Go test2json conversion failed: {conversion.stderr.decode(errors='replace')}")
    events = [json.loads(line) for line in events_path.read_text().splitlines()]
    for event in events:
        event.pop("Time", None)
        if not event.get("Test") and event.get("Action") in {"pass", "fail", "skip"}:
            event["Elapsed"] = duration
    events_path.write_text("".join(json.dumps(event) + "\n" for event in events))
    running = set()
    passed = set()
    skipped = set()
    terminal = None
    for event in events:
        action = event.get("Action")
        test = event.get("Test")
        if event.get("Package") != package or not action:
            raise ValueError("Go events contain another package or no action")
        if terminal is not None:
            raise ValueError("Go events follow the package result")
        if action == "run" and test:
            if test in running or test in passed or test in skipped:
                raise ValueError(f"Go case ran more than once: {test}")
            running.add(test)
        if action in {"pass", "fail", "skip"}:
            if not test:
                if action != "pass":
                    raise ValueError(f"non-passing Go package: {action}")
                terminal = action
            else:
                if action == "fail":
                    raise ValueError(f"non-passing Go case {test}: {action}")
                elapsed = event.get("Elapsed")
                if type(elapsed) not in {int, float} or not math.isfinite(elapsed) or elapsed < 0:
                    raise ValueError(f"Go case lacks its own nonnegative Elapsed: {test}")
                if test not in running:
                    raise ValueError(f"Go case result has no run: {test}")
                running.remove(test)
                (passed if action == "pass" else skipped).add(test)
    if running:
        raise ValueError("unfinished Go cases: " + ", ".join(sorted(running)))
    if not passed or terminal != "pass":
        raise ValueError("no completed Go cases or package result")
    if set(names) != passed | skipped:
        raise ValueError("native XML cases do not match the Go events")
    if {case.get("name") for case in skipped_cases(root)} != skipped:
        raise ValueError("native XML skips do not match the Go events")
    return len(passed), len(skipped), events_path


def diagnostic_path(relative):
    parts = list(relative.parts)
    while parts and (
        parts[0] == "test_attempts"
        or re.fullmatch(r"(?:shard_[1-9][0-9]*_of_[1-9][0-9]*(?:_run_[1-9][0-9]*_of_[1-9][0-9]*)?|run_[1-9][0-9]*_of_[1-9][0-9]*)", parts[0])
    ):
        parts.pop(0)
    return len(parts) > 1 and (
        parts[0] == "test.outputs" or re.fullmatch(r"attempt_[1-9][0-9]*\.outputs", parts[0])
        or (
            parts[0] == "test.outputs_manifest"
            or re.fullmatch(r"attempt_[1-9][0-9]*\.outputs_manifest", parts[0])
        ) and len(parts) == 2 and parts[1] in {"MANIFEST", "ANNOTATIONS", "ANNOTATIONS.pb"}
    )


def diagnostic_identity(label, relative):
    identity = {"label": label}
    for part in relative.parts:
        match = re.fullmatch(r"shard_([1-9][0-9]*)_of_[1-9][0-9]*(?:_run_([1-9][0-9]*)_of_[1-9][0-9]*)?", part)
        if match:
            identity["shard"] = int(match[1])
            if match[2]:
                identity["run"] = int(match[2])
        match = re.fullmatch(r"run_([1-9][0-9]*)_of_[1-9][0-9]*", part)
        if match:
            identity["run"] = int(match[1])
        match = re.fullmatch(r"attempt_([1-9][0-9]*)\.(?:log|xml|outputs|outputs_manifest)", part)
        if match:
            identity["attempt"] = int(match[1])
        if part in {"test.outputs", "test.outputs_manifest"} or re.fullmatch(r"attempt_[1-9][0-9]*\.outputs(?:_manifest)?", part):
            break
    return identity


def retain_diagnostic(output, logs, label, source, destination, identity, item=None, *, reuse=False):
    package, target = label[2:].split(":")
    root = logs / package / target
    relative = source.relative_to(logs)
    source.relative_to(root)
    if any(part in {".", ".."} for part in relative.parts) or any(
        (logs / parent).is_symlink() for parent in (relative, *relative.parents)
    ) or not source.resolve().is_relative_to(root):
        raise ValueError(f"unsafe diagnostic source: {source}")
    if not stat.S_ISREG(source.stat().st_mode):
        raise ValueError(f"diagnostic source is not a regular file: {source}")
    destination_relative = destination.relative_to(output)
    if (
        (destination.exists() and not reuse) or destination.is_symlink()
        or any((output / parent).is_symlink() for parent in destination_relative.parents)
        or not destination.resolve().is_relative_to(output)
    ):
        raise ValueError(f"diagnostic destination collision or escape: {destination_relative}")
    digest = hashlib.sha256()
    size = 0
    directory_flags = os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW
    with ExitStack() as handles:
        source_directory = os.open(logs, directory_flags)
        handles.callback(os.close, source_directory)
        for part in relative.parent.parts:
            source_directory = os.open(part, directory_flags, dir_fd=source_directory)
            handles.callback(os.close, source_directory)
        destination_directory = os.open(output, directory_flags)
        handles.callback(os.close, destination_directory)
        for part in destination_relative.parent.parts:
            try:
                os.mkdir(part, dir_fd=destination_directory)
            except FileExistsError:
                pass
            destination_directory = os.open(part, directory_flags, dir_fd=destination_directory)
            handles.callback(os.close, destination_directory)
        created = False
        try:
            try:
                descriptor = os.open(
                    destination.name, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW,
                    0o666, dir_fd=destination_directory,
                )
            except FileExistsError:
                if not reuse:
                    raise
                descriptor = os.open(
                    destination.name, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK, dir_fd=destination_directory,
                )
            else:
                created = True
            with os.fdopen(descriptor, "wb" if created else "rb") as retained:
                if not stat.S_ISREG(os.fstat(retained.fileno()).st_mode):
                    raise ValueError(f"diagnostic destination is not a regular file: {destination_relative}")
                descriptor = os.open(
                    source.name, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK, dir_fd=source_directory,
                )
                with os.fdopen(descriptor, "rb") as original:
                    if not stat.S_ISREG(os.fstat(original.fileno()).st_mode):
                        raise ValueError(f"diagnostic source is not a regular file: {source}")
                    while chunk := original.read(65536):
                        if created:
                            retained.write(chunk)
                        elif retained.read(len(chunk)) != chunk:
                            raise ValueError(f"retained diagnostic differs from source: {destination_relative}")
                        digest.update(chunk)
                        size += len(chunk)
                    if not created and retained.read(1):
                        raise ValueError(f"retained diagnostic differs from source: {destination_relative}")
            if item is not None:
                if item.get("digest") and digest.hexdigest() != item["digest"]:
                    raise ValueError(f"diagnostic differs from BEP output digest: {source}")
                if "length" in item and size != item["length"]:
                    raise ValueError(f"diagnostic differs from BEP output length: {source}")
        except (OSError, ValueError):
            if created:
                os.unlink(destination.name, dir_fd=destination_directory)
            raise
    return {
        "label": label, "source": relative.as_posix(), "report": destination_relative.as_posix(),
        "identity": identity, "evidence": "UNVERIFIED", "size_bytes": size, "sha256": digest.hexdigest(),
    }


def retain_bound_diagnostics(output, logs, labels, results, errors, *, reuse=False):
    retained = []
    pending = {}
    for label in labels:
        package, target = label[2:].split(":")
        for identity, result in results.get(label, []):
            for item in result.get("testActionOutput", []):
                name = item.get("name", "")
                if not (
                    name in {
                        "test.outputs", "test.outputs_manifest",
                        "test.outputs_manifest__ANNOTATIONS", "test.outputs_manifest__ANNOTATIONS.pb",
                        "test.outputs_manifest__MANIFEST", "test.outputs__outputs.zip",
                    }
                    or name.startswith(("test.outputs/", "test.outputs_manifest/"))
                ):
                    continue
                try:
                    if any(part in {"", ".", ".."} for part in name.split("/")):
                        raise ValueError(f"unsafe diagnostic name: {name}")
                    uri = urlsplit(item.get("uri", ""))
                    decoded = unquote(uri.path)
                    if (
                        uri.scheme != "file" or uri.netloc or uri.query or uri.fragment
                        or not decoded.startswith("/") or ".." in decoded.split("/") or "." in decoded.split("/")
                        or logs is None
                    ):
                        raise ValueError(f"missing or nonlocal diagnostic: {name}")
                    source = Path(decoded)
                    relative = source.relative_to(logs / package / target)
                    if not diagnostic_path(relative):
                        raise ValueError(f"diagnostic outside test.outputs representation: {name}")
                    destination = output / "diagnostics" / source.relative_to(logs)
                    pending.setdefault(destination, []).append((label, source, identity, item))
                except (OSError, ValueError) as error:
                    errors.append(f"{label}: cannot retain {name}: {error}")
    for destination, sources in pending.items():
        if len(sources) != 1:
            errors.append(f"diagnostic destination collision: {destination.relative_to(output)}")
            continue
        label, source, result_identity, item = sources[0]
        identity = {"label": label}
        if result_identity.get("configuration", {}).get("id"):
            identity["configuration"] = result_identity["configuration"]
        for key in ("run", "shard", "attempt"):
            if key in result_identity:
                identity[key] = result_identity[key]
        try:
            retained.append(retain_diagnostic(output, logs, label, source, destination, identity, item, reuse=reuse))
        except (OSError, ValueError) as error:
            errors.append(f"{label}: cannot retain diagnostic {source}: {error}")
    return retained


def retain_unverified_reports(output, logs, labels, errors, diagnostic_errors, xml_skips, *, invocation, skip_sources):
    retained = []
    if logs is None:
        return retained
    retained_root = output / "unverified-reports"
    if invocation is not None:
        retained_root /= invocation
    for label in labels:
        package, target = label[2:].split(":")
        relative_root = Path(package) / target
        root = logs / relative_root
        if any((logs / parent).is_symlink() for parent in (relative_root, *relative_root.parents)):
            diagnostic_errors.append(f"{label}: cannot retain diagnostics through a target symlink")
            continue
        try:
            if not root.resolve().is_relative_to(logs) or not root.is_dir():
                continue
            for directory, directories, files in os.walk(root, followlinks=False, onerror=lambda error: errors.append(f"{label}: cannot retain diagnostics: {error}")):
                directory = Path(directory)
                within_outputs = any(
                    part == "test.outputs" or re.fullmatch(r"attempt_[1-9][0-9]*\.outputs", part)
                    for part in directory.relative_to(root).parts
                )
                for name in directories:
                    if (directory / name).is_symlink() and (
                        within_outputs or name in {"test.outputs", "test.outputs_manifest"}
                        or re.fullmatch(r"attempt_[1-9][0-9]*\.outputs(?:_manifest)?", name)
                    ):
                        diagnostic_errors.append(f"{label}: cannot retain diagnostic directory symlink: {directory / name}")
                directories[:] = sorted(
                    name for name in directories
                    if not (directory / name).is_symlink()
                    and (
                        within_outputs or name in {"test_attempts", "test.outputs", "test.outputs_manifest"}
                        or re.fullmatch(r"attempt_[1-9][0-9]*\.outputs(?:_manifest)?", name)
                        or re.fullmatch(r"(?:shard_[1-9][0-9]*_of_[1-9][0-9]*(?:_run_[1-9][0-9]*_of_[1-9][0-9]*)?|run_[1-9][0-9]*_of_[1-9][0-9]*)", name)
                    )
                )
                for name in sorted(files):
                    source = directory / name
                    diagnostic = diagnostic_path(source.relative_to(root))
                    if not (
                        diagnostic or name in {"test.log", "test.xml"}
                        or directory.name == "test_attempts" and re.fullmatch(r"attempt_[1-9][0-9]*\.(?:log|xml)", name)
                    ):
                        continue
                    try:
                        relative = source.relative_to(logs)
                        destination = retained_root / relative
                        identity = diagnostic_identity(label, source.relative_to(root))
                        record = retain_diagnostic(output, logs, label, source, destination, identity, reuse=True)
                        retained.append(record)
                    except (OSError, ValueError) as error:
                        (diagnostic_errors if diagnostic else errors).append(f"{label}: cannot retain {source}: {error}")
                        continue
                    if not diagnostic and source.suffix == ".xml" and (skip_sources is None or source in skip_sources):
                        try:
                            skipped = xml_skip_cases(report_root(destination))
                        except (OSError, ValueError, ET.ParseError) as error:
                            diagnostic_errors.append(f"{label}: cannot read unverified XML skips: {error}")
                            continue
                        if skipped:
                            xml_skips.append({
                                "run": None, "shard": None, "attempt": None, **identity,
                                "report": record["report"], "evidence": "UNVERIFIED", "cases": skipped,
                            })
        except (OSError, ValueError) as error:
            errors.append(f"{label}: cannot retain diagnostics: {error}")
    return retained


def bep_integer(value, name, minimum, maximum, quoted=False):
    if quoted and isinstance(value, str):
        if not re.fullmatch(r"-?[0-9]+(?:\.[0-9]+)?(?:[eE][+-]?[0-9]+)?", value):
            raise ValueError(f"BEP {name} must encode an integer")
        try:
            value = Decimal(value)
        except InvalidOperation as error:
            raise ValueError(f"BEP {name} must encode an integer") from error
        if not minimum <= value <= maximum or value != value.to_integral_value():
            raise ValueError(f"BEP {name} is outside its integer domain")
        return int(value)
    if type(value) is not int or not minimum <= value <= maximum:
        raise ValueError(f"BEP {name} must be an integer from {minimum} to {maximum}")
    return value


def read_bep_event(line):
    try:
        event = json.loads(line)
    except RecursionError as error:
        raise ValueError("BEP event exceeds the JSON decoder nesting limit") from error
    if not isinstance(event, dict):
        raise ValueError("BEP event must be an object")
    identity = event.get("id", {})
    if not isinstance(identity, dict):
        raise ValueError("BEP event id must be an object")
    for name in ("started", "configured", "completed", "buildMetadata", "finished", "testSummary", "testResult"):
        if name in event and not isinstance(event[name], dict):
            raise ValueError(f"BEP {name} must be an object")
    if "started" in identity or "started" in event:
        if identity != {"started": {}} or set(event) - {"id", "children", "lastMessage"} != {"started"}:
            raise ValueError("BEP started identity must match its sole payload")
    if "buildFinished" in identity or "finished" in event:
        if identity != {"buildFinished": {}} or "finished" not in event:
            raise ValueError("BEP buildFinished identity and finished payload must match")
    children = event.get("children", [])
    if not isinstance(children, list) or any(not isinstance(child, dict) for child in children):
        raise ValueError("BEP children must be an array of objects")
    result_ids = [(child["testResult"], True) for child in children if "testResult" in child]
    for name in ("testResult", "testSummary", "targetConfigured", "targetCompleted"):
        if name in identity:
            result_ids.append((identity[name], name == "testResult"))
    for result_id, coordinates in result_ids:
        if not isinstance(result_id, dict) or not isinstance(result_id.get("label"), str):
            raise ValueError("BEP target identity must be an object with a label")
        configuration = result_id.get("configuration", {})
        if not isinstance(configuration, dict) or (
            "id" in configuration and not isinstance(configuration["id"], str)
        ):
            raise ValueError("BEP configuration must be an object with a string id")
        if coordinates:
            for name in ("run", "shard", "attempt"):
                if name in result_id:
                    bep_integer(result_id[name], f"invalid or duplicate run/shard/attempt: {name}", 1, INT32_MAX)
    metadata = event.get("buildMetadata", {}).get("metadata", {})
    if not isinstance(metadata, dict):
        raise ValueError("BEP build metadata must be an object")
    for name in ("COMMIT_SHA", "WORKFLOW_COMMIT_SHA"):
        if name in metadata and not isinstance(metadata[name], str):
            raise ValueError(f"BEP metadata {name} must be a string")
    for payload, name in (("started", "command"), ("configured", "targetKind")):
        if name in event.get(payload, {}) and not isinstance(event[payload][name], str):
            raise ValueError(f"BEP {payload} {name} must be a string")
    completed = event.get("completed", {})
    if "success" in completed and type(completed["success"]) is not bool:
        raise ValueError("BEP completed success must be a boolean")
    finished = event.get("finished", {})
    if "exitCode" in finished and not isinstance(finished["exitCode"], dict):
        raise ValueError("BEP finished exitCode must be an object")
    if "code" in finished.get("exitCode", {}):
        bep_integer(finished["exitCode"]["code"], "exitCode code", INT32_MIN, INT32_MAX)
    summary = event.get("testSummary", {})
    for name in ("totalRunCount", "runCount", "shardCount", "totalNumCached"):
        if name in summary:
            bep_integer(summary[name], f"testSummary {name}", 0, INT32_MAX)
    result = event.get("testResult", {})
    execution = result.get("executionInfo", {})
    if not isinstance(execution, dict):
        raise ValueError("BEP executionInfo must be an object")
    if "strategy" in execution and not isinstance(execution["strategy"], str):
        raise ValueError("BEP executionInfo strategy must be a string")
    for container, name in ((result, "cachedLocally"), (execution, "cachedRemotely")):
        if name in container and type(container[name]) is not bool:
            raise ValueError(f"BEP {name} must be a boolean")
    for payload, name in ((summary, "overallStatus"), (result, "status")):
        if name in payload and not isinstance(payload[name], str):
            raise ValueError(f"BEP {name} must be a test status string")
    outputs = result.get("testActionOutput", [])
    if not isinstance(outputs, list) or any(not isinstance(item, dict) for item in outputs):
        raise ValueError("BEP testActionOutput must be an array of objects")
    for item in outputs:
        for name in ("name", "uri", "digest"):
            if name in item and not isinstance(item[name], str):
                raise ValueError(f"BEP output {name} must be a string")
        if "length" in item:
            item["length"] = bep_integer(item["length"], "output length", 0, INT64_MAX, quoted=True)
    if "testAttemptDurationMillis" in result:
        result["testAttemptDurationMillis"] = bep_integer(
            result["testAttemptDurationMillis"], "testAttemptDurationMillis", 0, INT64_MAX, quoted=True,
        )
    if "testAttemptDuration" in result:
        duration = result["testAttemptDuration"]
        if not isinstance(duration, str) or not re.fullmatch(r"[0-9]+(?:\.[0-9]{1,9})?s", duration):
            raise ValueError("BEP testAttemptDuration must be a nonnegative protobuf duration")
        if Decimal(duration[:-1]) >= MAX_DURATION_SECONDS + 1:
            raise ValueError("BEP testAttemptDuration exceeds the protobuf duration range")
    if "lastMessage" in event and type(event["lastMessage"]) is not bool:
        raise ValueError("BEP lastMessage must be a boolean")
    return event


def attempt_lines(label, summary, attempts, records):
    """A line for each result the BEP holds of a label, and one for the results it lacks.

    Each value is a number, a word of a fixed set or UNKNOWN; no text of a BEP or a report is printed.
    A BEP message leaves out a flag that is false, so a flag is unknown only where its message is absent or empty.
    The runner name of a cache hit is no known strategy: it does not say how the test was confined.
    """
    def number(value):
        return value if type(value) is int and 1 <= value <= INT32_MAX else "UNKNOWN"

    def count(value):
        return value if type(value) is int and 0 <= value <= INT32_MAX else "UNKNOWN"

    def known(value, words):
        return value if value in words else "UNKNOWN"

    def flag(message, name):
        return "UNKNOWN" if not message else "yes" if message.get(name) else "no"

    runs = number(summary.get("runCount", 1)) if summary else "UNKNOWN"
    shards = max(1, summary.get("shardCount", 0)) if summary else "UNKNOWN"
    cases = {(record["run"], record["shard"], record["attempt"]): record["cases"] for record in records}
    skips = {(record["run"], record["shard"], record["attempt"]): record.get("skipped") for record in records}
    lines = []
    found = set()
    for identity, result in attempts:
        run, shard, attempt = (number(identity.get(key)) for key in ("run", "shard", "attempt"))
        found.add((run, shard))
        execution = result.get("executionInfo")
        lines.append(
            f"attempt {label} run={run}/{runs} shard={shard}/{shards} attempt={attempt} "
            f"status={known(result.get('status'), TEST_STATUSES)} "
            f"strategy={known((execution or {}).get('strategy'), STRATEGIES)} "
            f"cached_locally={flag(result, 'cachedLocally')} cached_remotely={flag(execution, 'cachedRemotely')} "
            f"cases={number(cases.get((run, shard, attempt)))} "
            f"skipped={count(skips.get((run, shard, attempt)))}"
        )
    if "UNKNOWN" in (runs, shards):
        lines.append(f"missing {label} results=UNKNOWN")
    else:
        present = sum("UNKNOWN" not in place and place[0] <= runs and place[1] <= shards for place in found)
        if present < runs * shards:
            lines.append(f"missing {label} results={runs * shards - present}/{runs * shards}")
    return lines


def open_regular_file(path):
    descriptor = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    stream = os.fdopen(descriptor, "rb")
    if not stat.S_ISREG(os.fstat(stream.fileno()).st_mode):
        stream.close()
        raise ValueError(f"{path.name} is not a regular file")
    return stream


def console_invocation(log):
    invocation = None
    prefix = b"Invocation ID: "
    for line in log:
        line = line.removeprefix(b"INFO: ")
        if line.startswith(prefix):
            invocation = line.removeprefix(prefix).strip().decode("ascii", errors="replace")
    return invocation


def check_bazel_console(log, output, requires_size):
    size = log.seek(0, os.SEEK_END)
    try:
        recorded_size = int((output / "bazel-log-size").read_text().strip())
    except FileNotFoundError:
        if requires_size:
            raise
        log.seek(max(0, size - len(BAZEL_LOG_END) - 4))
        if log.read().splitlines()[-1:] != [BAZEL_LOG_END]:
            raise ValueError("Bazel console log is missing its completion line")
    else:
        if size == 0 or size != recorded_size:
            raise ValueError("Bazel console log size differs from the command receipt")


def read_bazel_result(output):
    with open_regular_file(output / "bazel-result.json") as stream:
        receipt = json.load(stream)
    if not isinstance(receipt, dict):
        raise ValueError("expected a Bazel result object")
    invocation = receipt.get("invocation")
    if not isinstance(invocation, str) or not BAZEL_INVOCATION.fullmatch(invocation):
        raise ValueError("Bazel result has no valid invocation ID")
    reports = receipt.get("reports")
    if not isinstance(reports, dict):
        raise ValueError("Bazel result has no report digests")
    if receipt.get("console_sha256") != file_sha256(output / "bazel.log"):
        raise ValueError("Bazel console differs from the recorded invocation")
    return invocation, reports


def report_source(logs, label, item, name):
    package, target = label[2:].split(":")
    uri = urlsplit(item.get("uri", ""))
    source = Path(unquote(uri.path)).resolve()
    expected_root = (logs / package / target).resolve() if logs else None
    if (
        uri.scheme != "file" or uri.netloc or uri.query or uri.fragment
        or expected_root is None or not expected_root.is_relative_to(logs)
        or not source.is_relative_to(expected_root) or not source.is_file()
    ):
        raise ValueError(f"missing or nonlocal {name}")
    return source


def attempt_report_path(target_logs, name, run, shard, attempt, runs, shards, latest):
    directories = []
    if shards > 1:
        directories.append(f"shard_{shard}_of_{shards}")
    if runs > 1:
        directories.append(f"run_{run}_of_{runs}")
    directory = target_logs / "_".join(directories)
    if attempt != latest:
        return directory / "test_attempts" / f"attempt_{attempt}{Path(name).suffix}"
    return directory / name


def file_sha256(path):
    with open_regular_file(path) as report:
        return hashlib.file_digest(report, "sha256").hexdigest()


def read_varint(stream):
    value = 0
    for shift in range(0, 64, 7):
        byte = stream.read(1)
        if not byte and shift == 0:
            return None
        if not byte or shift == 63 and byte[0] > 1:
            break
        value |= (byte[0] & 127) << shift
        if byte[0] < 128:
            return value
    raise ValueError("invalid varint in Bazel execution log")


def read_proto_bytes(stream, length):
    if length is None or length > INT32_MAX:
        raise ValueError("invalid field length in Bazel execution log")
    data = stream.read(length)
    if len(data) != length:
        raise ValueError("truncated Bazel execution log")
    return data


def proto_fields(data):
    if not isinstance(data, bytes):
        raise ValueError("invalid message in Bazel execution log")
    with BytesIO(data) as stream:
        while (tag := read_varint(stream)) is not None:
            number, wire = divmod(tag, 8)
            if number == 0 or wire not in {0, 1, 2, 5}:
                raise ValueError("invalid field in Bazel execution log")
            if wire == 0:
                value = read_varint(stream)
            else:
                length = read_varint(stream) if wire == 2 else {1: 8, 5: 4}[wire]
                value = read_proto_bytes(stream, length)
            if value is None:
                raise ValueError("truncated Bazel execution log")
            yield number, value


def spawn_xml_digests(stream):
    # Bazel's compact spawn.proto records the invocation and the XML bytes written by TestRunner.
    size = read_varint(stream)
    if size is None:
        raise ValueError("missing Bazel execution log invocation")
    header = dict(proto_fields(read_proto_bytes(stream, size)))
    invocation = dict(proto_fields(header.get(2, b"")))
    if invocation.get(1) != b"SHA-256":
        raise ValueError("Bazel execution log has no SHA-256 invocation")
    files = {}
    digests = {}
    while (size := read_varint(stream)) is not None:
        entry = dict(proto_fields(read_proto_bytes(stream, size)))
        if 3 in entry:
            file = dict(proto_fields(entry[3]))
            path = file.get(1, b"")
            if isinstance(path, bytes) and path.endswith(b"/test.xml"):
                digest = dict(proto_fields(file.get(2, b""))).get(1, b"")
                valid = isinstance(digest, bytes) and re.fullmatch(rb"[0-9a-f]{64}", digest)
                files[entry.get(1)] = (path, digest.decode("ascii") if valid else None)
        if 7 in entry:
            fields = list(proto_fields(entry[7]))
            spawn = dict(fields)
            if spawn.get(8) != b"TestRunner":
                continue
            for number, value in fields:
                if number == 6:
                    output = dict(proto_fields(value)).get(5)
                    if output is not None and output in files:
                        path, digest = files[output]
                        key = (spawn.get(7), path)
                        # Bazel can reuse the original file ID after a test rewrites this path.
                        digests[key] = None if key in digests or spawn.get(9, 0) or spawn.get(10) else digest
    invocation_id = invocation.get(4)
    if not isinstance(invocation_id, bytes) or not BAZEL_INVOCATION.fullmatch(invocation_id.decode("ascii")):
        raise ValueError("invalid Bazel execution log invocation ID")
    return invocation_id.decode("ascii"), {key: digest for key, digest in digests.items() if digest is not None}


def read_execution_log(path):
    with open_regular_file(path) as compressed:
        with subprocess.Popen(["zstd", "-dc"], stdin=compressed, stdout=subprocess.PIPE) as process:
            with process.stdout as stream:
                result = spawn_xml_digests(stream)
            if process.wait():
                raise ValueError("could not decompress the Bazel execution log")
    return result


def capture_bazel_result(output, request, status, spawn_log, execution_root):
    invocation, xml_digests = read_execution_log(spawn_log)
    logs = Path((output / "testlogs-path").read_text().strip()).resolve()
    labels = set(request["labels"])
    names = {"test.xml", "test.log"} if request["evidence"] == "go-cases" else {"test.xml"}
    if status:
        names.clear()
    digests = {}
    starts = []
    with open_regular_file(output / "bep.json") as stream:
        for line in stream:
            event = read_bep_event(line)
            if "started" in event:
                starts.append(event["started"].get("uuid"))
            label = event.get("id", {}).get("testResult", {}).get("label")
            if label not in labels:
                continue
            for item in event.get("testResult", {}).get("testActionOutput", []):
                if item.get("name") not in names:
                    continue
                try:
                    source = report_source(logs, label, item, item["name"])
                    if item["name"] == "test.xml":
                        key = (label.encode(), source.relative_to(execution_root).as_posix().encode())
                        if key in xml_digests:
                            digests[item["uri"]] = xml_digests[key]
                    else:
                        # Bazel can append stderr to test.log after the spawn closes.
                        digests[item["uri"]] = file_sha256(source)
                except (OSError, ValueError):
                    continue
    if len(starts) != 1 or not isinstance(starts[0], str) or not BAZEL_INVOCATION.fullmatch(starts[0]):
        raise ValueError("BEP has no unique Bazel invocation ID")
    if starts[0] != invocation:
        raise ValueError("BEP invocation differs from the current Bazel execution log")
    return {"invocation": invocation, "console_sha256": file_sha256(output / "bazel.log"), "reports": digests}


def canonical_comparison_bases(command_line):
    bases = set()
    for section in command_line["sections"]:
        for option in section.get("optionList", {}).get("option", []):
            if option.get("optionName") == "repo_env":
                name, _, value = option["optionValue"].partition("=")
                if name == "LEGION_BASE_SHA":
                    bases.add(value)
    return bases


def archived_step_outcome(output, request):
    try:
        with open_regular_file(output / "proof.json") as stream:
            proof = json.load(stream)
    except FileNotFoundError:
        proof = {}
    if not isinstance(proof, dict):
        raise ValueError("archived proof must be an object")
    if "bazel_step_outcome" not in proof:
        return None, not request.get("requires_bazel_step_outcome")
    request_fields = ("workflow_sha", "tested_sha", "request_id", "labels", "evidence")
    if "base_sha" in proof:
        request_fields += ("base_sha",)
    if any(proof.get(key) != request.get(key) for key in request_fields):
        raise ValueError("archived proof belongs to a different request")
    outcome = proof["bazel_step_outcome"]
    raw_outcome = proof.get("bazel_step_outcome_raw", outcome)
    if raw_outcome is not None and not isinstance(raw_outcome, str):
        raise ValueError("archived Bazel step outcome must be text or null")
    if outcome != (raw_outcome if raw_outcome in BAZEL_STEP_OUTCOMES else None):
        raise ValueError("archived Bazel step outcome is inconsistent")
    return raw_outcome, False


def collect(args):
    request = request_at(args.output)
    errors = []
    execution_errors = []
    counts = {}
    skips = {}
    diagnostic_errors = []
    evidence = {}
    xml_skips = []
    unverified_xml = set()
    candidates = {}
    summaries = {}
    results = {}
    metadata = {}
    canonical_commands = []
    finished_code = None
    finished_count = 0
    last_message = False
    bep_malformed = False
    exit_code = None
    termination = "interrupted"
    started = False
    requires_invocation = "requires_bazel_invocation" in request
    expected_invocation = None
    reported_invocation = None
    report_digests = None
    configured = {}
    completed = {}
    announced = set()
    producers = {}
    prerequisite = args.output / "bazel-prerequisite-error"
    try:
        if prerequisite.exists():
            termination = "prerequisite_failed"
            execution_errors.append(f"Bazel test prerequisite failed: {prerequisite.read_text().strip()}")
        else:
            exit_code = int((args.output / "bazel-exit-code").read_text().strip())
            if exit_code >= 0:
                termination = "exited"
                if exit_code != 0:
                    execution_errors.append("Bazel did not exit successfully")
            else:
                execution_errors.append(f"Bazel client was interrupted (signal {-exit_code})")
    except (OSError, ValueError) as error:
        execution_errors.append(f"missing Bazel command result: {error}")
    raw_outcome = args.bazel_step_outcome
    legacy_replay = False
    if args.replay:
        try:
            raw_outcome, legacy_replay = archived_step_outcome(args.output, request)
        except (OSError, ValueError) as error:
            execution_errors.append(f"invalid archived Bazel step outcome: {error}")
    step_outcome = raw_outcome if raw_outcome in BAZEL_STEP_OUTCOMES else None
    successful_step = legacy_replay or step_outcome == "success"
    if not successful_step:
        execution_errors.append(f"GitHub Bazel step outcome: {step_outcome or 'unknown'}")
    observed_failure = step_outcome in {"failure", "cancelled"} and exit_code is not None and exit_code > 0
    if termination != "prerequisite_failed" and request["evidence"] == "go-cases":
        try:
            producers = go_producers(args.output, request["labels"])
            if producers != json.loads((args.output / "go-producers.json").read_text()):
                raise ValueError("Go producer mapping differs from the retained query")
        except (OSError, ValueError) as error:
            errors.append(f"missing Go producer binding: {error}")
    try:
        check_checkout(args.tested_checkout, args.output, request)
    except (OSError, ValueError, subprocess.CalledProcessError) as error:
        execution_errors.append(str(error))
    try:
        logs = Path((args.output / "testlogs-path").read_text().strip()).resolve()
    except OSError as error:
        errors.append(f"missing Bazel testlogs path: {error}")
        logs = None
    try:
        with open_regular_file(args.output / "bazel.log") as log:
            if not requires_invocation and termination == "exited":
                expected_invocation = console_invocation(log)
            if exit_code == 0:
                check_bazel_console(log, args.output, "requires_bazel_log_size" in request)
    except (OSError, ValueError) as error:
        execution_errors.append(f"invalid or missing full Bazel console log: {error}")
    if requires_invocation and termination != "prerequisite_failed":
        try:
            expected_invocation, report_digests = read_bazel_result(args.output)
        except (OSError, ValueError) as error:
            if termination == "exited":
                execution_errors.append(f"invalid or missing Bazel invocation receipt: {error}")
    diagnostic_run = expected_invocation if requires_invocation else None
    if requires_invocation:
        try:
            with open_regular_file(args.output / "bazel-run-id") as stream:
                run_id = stream.read(38).strip().decode("ascii")
            if BAZEL_INVOCATION.fullmatch(run_id):
                diagnostic_run = run_id
        except (OSError, ValueError):
            pass
    try:
        with open_regular_file(args.output / "bep.json") as stream:
            for line in stream:
                try:
                    event = read_bep_event(line)
                except (UnicodeDecodeError, ValueError) as error:
                    bep_malformed = True
                    execution_errors.append(f"incomplete or malformed BEP: {error}")
                    break
                if last_message:
                    bep_malformed = True
                    execution_errors.append("incomplete or malformed BEP: events follow lastMessage")
                    break
                identity = event.get("id", {})
                last_message = event.get("lastMessage", False)
                if "started" in event:
                    if started or event["started"].get("command") != "test":
                        execution_errors.append("BEP has an unexpected or duplicate test start")
                    started = True
                    reported_invocation = event["started"].get("uuid")
                if "targetConfigured" in identity:
                    configured[identity["targetConfigured"]["label"]] = event.get("configured", {}).get("targetKind")
                if "targetCompleted" in identity and event.get("completed", {}).get("success"):
                    target_id = identity["targetCompleted"]
                    completed[(target_id["label"], target_id.get("configuration", {}).get("id"))] = [
                        child["testResult"] for child in event.get("children", []) if "testResult" in child
                    ]
                for child in event.get("children", []):
                    if "testResult" in child:
                        announced.add(json.dumps(child["testResult"], sort_keys=True))
                if "aborted" in event:
                    execution_errors.append(f"Bazel aborted an event: {json.dumps(identity)}")
                if "patternSkipped" in identity:
                    execution_errors.append("Bazel skipped a requested pattern")
                if "buildMetadata" in event:
                    metadata.update(event["buildMetadata"].get("metadata", {}))
                if "base_sha" in request and identity.get("structuredCommandLine") == {"commandLineLabel": "canonical"}:
                    canonical_commands.append(event.get("structuredCommandLine"))
                if "finished" in event:
                    finished_count += 1
                    if finished_count > 1:
                        execution_errors.append("duplicate BEP buildFinished event")
                    else:
                        finished_code = event["finished"]["exitCode"].get("code", 0) if "exitCode" in event["finished"] else None
                if "testSummary" in identity:
                    summary_id = identity["testSummary"]
                    label = summary_id["label"]
                    if label in summaries:
                        execution_errors.append(f"duplicate summary for {label}")
                    summaries[label] = (summary_id.get("configuration", {}).get("id"), event.get("testSummary", {}))
                if "testResult" in identity:
                    result_id = identity["testResult"]
                    label = result_id["label"]
                    results.setdefault(label, []).append((result_id, event.get("testResult", {})))
    except (OSError, ValueError) as error:
        execution_errors.append(f"missing BEP: {error}")
    unbound_invocation = (
        expected_invocation is not None and reported_invocation != expected_invocation
        or requires_invocation and termination == "exited" and expected_invocation is None
    )
    if started and unbound_invocation:
        execution_errors.append("BEP invocation does not match the current Bazel command")
    complete_stream = last_message and finished_count == 1 and not bep_malformed
    base_matches = True
    if "base_sha" in request:
        try:
            command_line, = canonical_commands
            base_matches = (
                command_line.get("commandLineLabel") == "canonical"
                and canonical_comparison_bases(command_line) == {request["base_sha"]}
            )
        except (AttributeError, KeyError, TypeError, ValueError):
            base_matches = False
        if not base_matches:
            execution_errors.append("BEP LEGION_BASE_SHA does not match the request")
    trust_attempts = (
        termination == "exited" and not unbound_invocation and complete_stream and base_matches
        and (successful_step or observed_failure)
    )
    diagnostic_results = results.copy() if trust_attempts else {}
    if not complete_stream or finished_code != 0:
        execution_errors.append("BEP has no successful, complete buildFinished stream")
    if termination == "exited" and not started:
        execution_errors.append("BEP has no Bazel test start")
    if not trust_attempts:
        if termination == "interrupted":
            execution_errors.append("Bazel client was interrupted; BEP events are not trusted")
        summaries.clear()
        results.clear()
        announced.clear()
    if termination == "exited":
        actual = {json.dumps(identity, sort_keys=True) for attempts in results.values() for identity, _ in attempts}
        if announced - actual:
            execution_errors.append("BEP is missing announced test results")
    for key, expected in (("COMMIT_SHA", request["tested_sha"]), ("WORKFLOW_COMMIT_SHA", request["workflow_sha"])):
        if metadata.get(key) != expected:
            execution_errors.append(f"BEP {key} does not match the request")
    requested = set(request["labels"])
    for label in (summaries.keys() | results.keys()) - requested:
        execution_errors.append(f"unrequested test result: {label}")
    for label in request["labels"]:
        summary_configuration, summary = summaries.get(label, (None, {}))
        attempts = results.get(label, [])
        if summary.get("overallStatus") != "PASSED":
            execution_errors.append(f"{label}: missing or non-passing test summary")
        if not attempts or summary.get("totalRunCount") != len(attempts):
            execution_errors.append(f"{label}: missing test attempts")
        if summary.get("totalNumCached", 0) > 0:
            execution_errors.append(f"{label}: summary counts a result that was reused, not executed")
        package, target = label[2:].split(":")
        runs = summary.get("runCount", 1)
        shards = max(1, summary.get("shardCount", 0))
        latest = {}
        for identity, _ in attempts:
            coordinate = (identity.get("run"), identity.get("shard"))
            latest[coordinate] = max(latest.get(coordinate, 0), identity.get("attempt", 0))
        seen = set()
        for identity, result in attempts:
            if summary_configuration and identity.get("configuration", {}).get("id") != summary_configuration:
                execution_errors.append(f"{label}: test result conflicts with summary configuration")
            numbers = tuple(identity.get(key) for key in ("run", "shard", "attempt"))
            if not all(type(number) is int and 1 <= number <= INT32_MAX for number in numbers) or numbers in seen:
                execution_errors.append(f"{label}: invalid or duplicate run/shard/attempt")
                continue
            seen.add(numbers)
            if result.get("status") != "PASSED":
                execution_errors.append(f"{label}: attempt status is {result.get('status', 'missing')}")
            execution = result.get("executionInfo", {})
            strategy = execution.get("strategy")
            if result.get("cachedLocally") or execution.get("cachedRemotely"):
                execution_errors.append(f"{label}: test result was reused, not executed")
            elif strategy == "remote":
                execution_errors.append(f"{label}: test executed remotely")
            elif strategy not in STRATEGIES:
                execution_errors.append(f"{label}: missing or unrecognized Bazel test execution strategy")
            run_number, shard, attempt = numbers
            destination = args.output / "test-reports" / package / target / f"run-{run_number}-shard-{shard}-attempt-{attempt}"
            outputs = {}
            reports = {}
            for item in result.get("testActionOutput", []):
                if item.get("name") in {"test.log", "test.xml"}:
                    if item["name"] in outputs:
                        errors.append(f"{label}: duplicate {item['name']}")
                    outputs[item["name"]] = item
            for name in ("test.log", "test.xml"):
                try:
                    item = outputs.get(name, {})
                    expected = (
                        attempt_report_path(logs / package / target, name, *numbers, runs, shards, latest[run_number, shard])
                        if logs is not None else None
                    )
                    if name == "test.xml" and expected is not None:
                        unverified_xml.add(expected)
                    source = report_source(logs, label, item, name)
                    if source != expected:
                        raise ValueError(f"{name} does not match its Bazel attempt path")
                    destination.mkdir(parents=True, exist_ok=True)
                    report = destination / name
                    shutil.copyfile(source, report)
                    requires_digest = exit_code == 0 and report_digests is not None and (
                        name == "test.xml" or request["evidence"] == "go-cases"
                    )
                    if item.get("digest") or requires_digest:
                        digest = file_sha256(report)
                        if requires_digest and digest != report_digests.get(item["uri"]):
                            raise ValueError(f"{name} report differs from the Bazel invocation")
                        if item.get("digest") and digest != item["digest"]:
                            raise ValueError(f"{name} differs from BEP output digest")
                    if "length" in item and item["length"] != report.stat().st_size:
                        raise ValueError(f"{name} differs from BEP output length")
                    if name == "test.xml":
                        # A failed command has no native report digest in its receipt.
                        if exit_code and not item.get("digest"):
                            continue
                        unverified_xml.discard(source)
                        root = report_root(report)
                        skipped = xml_skip_cases(root)
                        if skipped:
                            xml_skips.append({
                                "label": label, "run": run_number, "shard": shard, "attempt": attempt,
                                "report": report.relative_to(args.output).as_posix(), "cases": skipped,
                            })
                        cases, declared_skips, provenance = validate_report(root)
                        record = {
                            "run": run_number, "shard": shard, "attempt": attempt, "provenance": provenance,
                            "cases": None, "skipped": declared_skips, "nested_case_completeness": "unknown",
                        }
                        evidence.setdefault(label, []).append(record)
                        skips[label] = skips.get(label, 0) + declared_skips
                        if provenance == "test_xml" and request["evidence"] == "target-exit":
                            candidates.setdefault(label, []).append((record, {
                                "cases": cases, "nested_case_completeness": "reported",
                            }))
                    reports[name] = report
                except (OSError, ValueError, ET.ParseError) as error:
                    errors.append(f"{label} run/shard/attempt {numbers}: {error}")
            if request["evidence"] == "go-cases" and summary.get("overallStatus") == "PASSED" and result.get("status") == "PASSED":
                if label not in producers:
                    errors.append(f"{label} run/shard/attempt {numbers}: missing Go producer binding")
                    continue
                if reports.keys() != {"test.log", "test.xml"}:
                    continue
                try:
                    cases, go_skips, events_path = bind_go_cases(
                        args.tested_checkout, label, destination, identity, result, producers[label],
                        configured, completed, started,
                    )
                    if go_skips != record["skipped"]:
                        raise ValueError("native Go skips do not match the report")
                    candidates.setdefault(label, []).append((record, {
                        "cases": cases, "provenance": "go_test2json_and_xml",
                        "nested_case_completeness": "verified", "native": producers[label]["native"],
                        "events": events_path.relative_to(args.output).as_posix(),
                        "configuration": identity["configuration"]["id"],
                    }))
                except (OSError, ValueError, ET.ParseError) as error:
                    errors.append(f"{label} run/shard/attempt {numbers}: {error}")
        coordinates = {}
        for run, shard, attempt in seen:
            count, highest = coordinates.get((run, shard), (0, 0))
            coordinates[(run, shard)] = (count + 1, max(highest, attempt))
        if any(count != highest for count, highest in coordinates.values()):
            execution_errors.append(f"{label}: noncontiguous test attempts for a run/shard")
        if (
            runs < 1 or len(coordinates) != runs * shards
            or any(run > runs or shard > shards for run, shard in coordinates)
        ):
            execution_errors.append(f"{label}: missing run or shard results")
    if exit_code is not None and exit_code > 0:
        execution_status = "failed"
    elif started and not execution_errors:
        execution_status = "passed"
    else:
        execution_status = "unverified"
    errors = execution_errors + errors
    diagnostics = retain_bound_diagnostics(
        args.output, logs, request["labels"], diagnostic_results, diagnostic_errors,
        reuse=args.replay,
    )
    unverified = retain_unverified_reports(
        args.output, logs, request["labels"], errors, diagnostic_errors,
        xml_skips, skip_sources=unverified_xml if trust_attempts else None,
        invocation=diagnostic_run,
    ) if errors else []
    if not errors:
        for label, attempts in candidates.items():
            for record, certification in attempts:
                record.update(certification)
                counts[label] = counts.get(label, 0) + certification["cases"]
    certification_status = "refused" if errors else "accepted"
    proof_path = args.output / ("replay-proof.json" if args.replay else "proof.json")
    write_json(proof_path, {
        "workflow_sha": request["workflow_sha"], "tested_sha": request["tested_sha"],
        **({"base_sha": request["base_sha"]} if "base_sha" in request else {}),
        "request_id": request["request_id"], "labels": request["labels"],
        "evidence": request["evidence"], "termination": termination, "exit_code": exit_code,
        "bazel_step_outcome": step_outcome,
        "bazel_step_outcome_raw": raw_outcome, "replay": args.replay,
        "execution_status": execution_status, "certification_status": certification_status,
        "xml_skips": xml_skips, "skipped_cases": skips,
        "cases": counts, "report_evidence": evidence, "unverified_reports": unverified, "errors": errors,
        "diagnostics": diagnostics, "diagnostic_errors": diagnostic_errors,
    })
    lines = [
        line for label in request["labels"]
        for line in attempt_lines(label, summaries.get(label, (None, None))[1], results.get(label, []), evidence.get(label, []))
    ]
    for line in lines or ["missing NONE results=UNKNOWN"]:
        print(f"{line} request={certification_status}")
    print(f"Exact target execution={execution_status} certification={certification_status}")
    if errors:
        raise ValueError("\n".join(errors))
    wrappers = [label for label in request["labels"] if any(item["provenance"] == "bazel_generated_wrapper" for item in evidence.get(label, []))]
    level = "native Go case" if request["evidence"] == "go-cases" else "target exit"
    print(f"Verified passing {level} evidence for {len(request['labels'])} exact test labels.")
    declared = [f"{label}={skips[label]}" for label in request["labels"] if skips.get(label)]
    if declared:
        print("Cases the tests themselves declared as skipped: " + ", ".join(declared))
    if wrappers:
        print("No nested case evidence (Bazel-generated wrapper reports only): " + ", ".join(wrappers))


def main():
    parser = argparse.ArgumentParser()
    commands = parser.add_subparsers(dest="command", required=True)
    prepare_parser = commands.add_parser("prepare")
    prepare_parser.add_argument("--workflow-checkout", type=Path, required=True)
    prepare_parser.add_argument("--workflow-sha", required=True)
    prepare_parser.add_argument("--tested-sha", required=True)
    prepare_parser.add_argument("--base-sha", default="")
    prepare_parser.add_argument("--labels", required=True)
    prepare_parser.add_argument("--request-id", default="")
    prepare_parser.add_argument("--evidence", default="target-exit")
    for name in ("check", "stage-base", "run", "collect"):
        command = commands.add_parser(name)
        command.add_argument("--tested-checkout", type=Path, required=True)
    outcome = commands.choices["collect"].add_mutually_exclusive_group()
    outcome.add_argument("--bazel-step-outcome", help="outcome of the GitHub Actions step that ran Bazel")
    outcome.add_argument("--replay", action="store_true", help="replay saved evidence into replay-proof.json")
    commands.add_parser("cache")
    stopped_parser = commands.add_parser("stopped")
    stopped_parser.add_argument("--reason", required=True, help="why the job stopped, such as cancelled")
    stopped_parser.add_argument("--steps-env", required=True, help="name of the variable holding GitHub's steps context")
    stopped_parser.add_argument("--workflow-sha", default="")
    stopped_parser.add_argument("--tested-sha", default="")
    stopped_parser.add_argument("--base-sha", default="")
    stopped_parser.add_argument("--labels", default="")
    stopped_parser.add_argument("--request-id", default="")
    stopped_parser.add_argument("--evidence", default="")
    for command in commands.choices.values():
        command.add_argument("--output", type=lambda value: Path(value).resolve(), required=True)
    args = parser.parse_args()
    try:
        {
            "prepare": prepare, "check": check, "cache": cache, "stage-base": stage_base,
            "run": run, "collect": collect, "stopped": stopped,
        }[args.command](args)
    except (OSError, ValueError, subprocess.CalledProcessError) as error:
        print(f"test-target: {error}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
