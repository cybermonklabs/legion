#!/usr/bin/env python3
"""Measurement scaffold of INFRA-6469 item 4 (one Bazel per group), run only by this scratch branch's
ci.yaml on workflow_dispatch. Not for main.

  group                  Reads JOB_INPUT ("A:<run>" or "B:<run>:<job>-<leg>"): the merge-group run's head
                         and its first parent, into GITHUB_OUTPUT (run, sha, parent, leg).
  key                    BUILDBUDDY_API_KEY into a 0600 file; BUILDBUDDY_API_KEY_FILE into GITHUB_ENV.
  rc                     BuildBuddy's remote execution options into ~/.bazelrc as --config=buildbuddy.
  usage <name>           BuildBuddy's GetUsage (this month, daily) into <out>/usage-<name>.json.
  select <selection>     The group's labels (every leg of its ci-targets selection.json), split by what
                         may run remotely at this tree; labels.txt and left-out.json in <out>.
  run <name> [opts]      bazel test --config=ci --config=buildbuddy over labels.txt, BEP and exec log in <out>/<name>.
  report <name>          The run's wall, tests, actions, remote minutes and bytes, into <out>/<name>/summary.json.
"""
import collections
import json
import os
import subprocess
import sys
import tempfile
import time
import urllib.request
from pathlib import Path

STARTUP = ["--host_jvm_args=-Xmx6g"]
NOT_RUN_ALONE = {"manual", "ci-inner", "ci-service-inner", "ci-step", "graph-audit", "ci-shared-image",
                 "merge-group-excluded"}
OPTIONAL_INHERITED = {"LEGION_RUN_FUZZ_ITERS", "LEGION_KEPT_PROPERTY_RUNS"}
TAG_REASONS = [
    ("external", {"external", "no-sandbox", "requires-network", "local"}, ()),
    ("docker", {"requires-docker"}, ("image=",)),
    ("job-service", set(), ("job-service=",)),
    ("browser", {"browser"}, ("leg-prepare:",)),
    ("userns", {"requires-userns"}, ()),
    ("exclusive", {"exclusive"}, ()),
    ("no-remote", {"no-remote", "no-remote-exec"}, ()),
]
EXECUTOR_IMAGE = "docker://ghcr.io/cybermonklabs/legion/ci@sha256:00afad01cb4d021602e558d1bc83bdfd3565a2289014e4adbb01333df01a67e4"


def fail(message):
    raise SystemExit(f"onebazel: {message}")


def out():
    path = Path(os.environ["RUNNER_TEMP"]) / "onebazel"
    path.mkdir(parents=True, exist_ok=True)
    return path


def gh(path):
    return json.loads(subprocess.run(["gh", "api", path], check=True, capture_output=True, text=True).stdout)


def group():
    value = os.environ.get("JOB_INPUT", "")
    parts = value.split(":")
    if len(parts) < 2 or parts[0] not in ("A", "AW", "B") or not parts[1].isdigit():
        fail(f"job input {value!r} is none of A:<run>, AW:<run>, B:<run>:<job>-<leg>")
    run = gh(f"repos/{os.environ['GITHUB_REPOSITORY']}/actions/runs/{parts[1]}")
    if run.get("event") != "merge_group":
        fail(f"run {parts[1]} is a {run.get('event')} run, not a merge group")
    commit = gh(f"repos/{os.environ['GITHUB_REPOSITORY']}/commits/{run['head_sha']}")
    lines = [f"design={parts[0]}", f"run={parts[1]}", f"sha={run['head_sha']}", f"parent={commit['parents'][0]['sha']}",
             f"leg={parts[2] if len(parts) > 2 else ''}"]
    with open(os.environ["GITHUB_OUTPUT"], "a") as handle:
        handle.write("".join(line + "\n" for line in lines))
    print("onebazel:", " ".join(lines))


def key():
    value = os.environ.get("BUILDBUDDY_API_KEY", "").strip()
    if not value:
        fail("BUILDBUDDY_API_KEY is empty")
    path = Path(os.environ["RUNNER_TEMP"]) / "buildbuddy-api-key"
    descriptor = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
    with os.fdopen(descriptor, "w") as handle:
        handle.write(value + "\n")
    helper = Path(os.environ["RUNNER_TEMP"]) / "buildbuddy-credentials.sh"
    helper.write_text("#!/usr/bin/env bash\nset -euo pipefail\ncat > /dev/null\n"
                      f"key=$(tr -d '[:space:]' < '{path}')\n"
                      "printf '{\"headers\":{\"x-buildbuddy-api-key\":[\"%s\"]}}\\n' \"$key\"\n")
    helper.chmod(0o700)
    with open(os.environ["GITHUB_ENV"], "a") as handle:
        handle.write(f"BUILDBUDDY_API_KEY_FILE={path}\n")


def rc():
    helper = Path(os.environ["RUNNER_TEMP"]) / "buildbuddy-credentials.sh"
    lines = [
        "build:buildbuddy --remote_executor=grpcs://remote.buildbuddy.io",
        "build:buildbuddy --remote_cache=grpcs://remote.buildbuddy.io",
        "build:buildbuddy --bes_backend=grpcs://remote.buildbuddy.io",
        "build:buildbuddy --bes_results_url=https://app.buildbuddy.io/invocation/",
        f"build:buildbuddy --credential_helper=remote.buildbuddy.io={helper}",
        "build:buildbuddy --remote_default_exec_properties=OSFamily=Linux",
        "build:buildbuddy --remote_default_exec_properties=Arch=amd64",
        f"build:buildbuddy --remote_default_exec_properties=container-image={EXECUTOR_IMAGE}",
        "build:buildbuddy --remote_default_exec_properties=dockerUser=pwuser",
        "build:buildbuddy --spawn_strategy=remote,linux-sandbox,local",
        "build:buildbuddy --jobs=100",
        "build:buildbuddy --remote_timeout=600",
        "build:buildbuddy --remote_download_minimal",
        "build:buildbuddy --remote_cache_compression",
    ]
    with open(Path.home() / ".bazelrc", "a") as handle:
        handle.write("".join(line + "\n" for line in lines))
    print("onebazel: ~/.bazelrc holds --config=buildbuddy")


def usage(name):
    value = Path(os.environ["BUILDBUDDY_API_KEY_FILE"]).read_text().strip()
    today = time.strftime("%Y-%m-%d", time.gmtime())
    result = {}
    for kind, body in (("month", {}), ("today", {"startDate": today, "endDate": today})):
        request = urllib.request.Request("https://app.buildbuddy.io/rpc/BuildBuddyService/GetUsage",
                                         data=json.dumps(body).encode(), method="POST",
                                         headers={"Content-Type": "application/json", "x-buildbuddy-api-key": value})
        try:
            with urllib.request.urlopen(request, timeout=30) as response:
                result[kind] = json.loads(response.read().decode())
        except Exception as error:  # the read is evidence, never a gate
            body = getattr(error, "read", lambda: b"")()
            result[kind] = {"UNKNOWN": f"{type(error).__name__}: {error}: {body[:300]!r}"}
    (out() / f"usage-{name}.json").write_text(json.dumps(result, indent=1))
    for kind, answer in result.items():
        current = answer.get("usage") if isinstance(answer, dict) else None
        if current:
            keys = ("period", "invocations", "totalExternalDownloadSizeBytes", "totalExternalUploadSizeBytes",
                    "totalInternalDownloadSizeBytes", "totalDownloadSizeBytes", "totalUploadSizeBytes",
                    "cloudRbeCpuNanos", "linuxExecutionDurationUsec")
            print(f"onebazel: usage {name} {kind}:", {k: current.get(k) for k in keys})
        else:
            print(f"onebazel: usage {name} {kind}: {json.dumps(answer)[:400]}")


def bazel_env():
    env = dict(os.environ)
    for name in ("ACTIONS_ID_TOKEN_REQUEST_TOKEN", "ACTIONS_ID_TOKEN_REQUEST_URL", "BUILDBUDDY_API_KEY", "GH_TOKEN"):
        env.pop(name, None)
    return env


def query(expression, *output):
    with tempfile.NamedTemporaryFile("w", suffix=".query", delete=False) as handle:
        handle.write(expression + "\n")
        path = handle.name
    try:
        result = subprocess.run(["bazel", *STARTUP, "query", "--keep_going", f"--query_file={path}", *output],
                                check=False, capture_output=True, text=True, env=bazel_env())
    finally:
        os.unlink(path)
    if result.returncode not in (0, 3):
        sys.stderr.write(result.stderr[-4000:])
        fail(f"bazel query exited {result.returncode}")
    return result.stdout


def listed(rule, name):
    return [value for attribute in rule.get("attribute", []) if attribute.get("name") == name
            for value in attribute.get("stringListValue", [])]


def select(selection):
    manifest = json.loads(Path(selection).read_text())
    wanted = sorted({label for legs in manifest["legs"].values() for leg in legs.values() for label in leg.get("labels", [])})
    if not wanted:
        fail(f"{selection} names no label")
    labels_set = " ".join(f'"{label}"' for label in wanted)
    rules = [json.loads(line)["rule"] for line in query(
        f"set({labels_set})", "--output=streamed_jsonproto", "--noproto:rule_inputs_and_outputs",
        "--noproto:locations", "--proto:output_rule_attrs=data,tags,env_inherit").splitlines()
        if line.strip() and json.loads(line).get("type") == "RULE"]
    stamped = set(query('attr(x_defs, "\\bSTABLE_DAEMON_CONTRACT_ORDER\\b", kind("^go_test rule$", //...))',
                        "--output=label").split())
    kept, left_out = [], collections.defaultdict(list)
    for rule in rules:
        tags = set(listed(rule, "tags"))
        name = rule["name"]
        data = set(listed(rule, "data"))
        reason = next((why for why, names, prefixes in TAG_REASONS
                       if tags & names or any(tag.startswith(prefixes) for tag in tags)), None)
        inherited = sorted(set(listed(rule, "env_inherit")) - OPTIONAL_INHERITED)
        if reason is None and inherited:
            reason = "inherits:" + ",".join(inherited)
        if reason is None and ({name} | data) & stamped:
            reason = "stamp"
        if reason is None and tags & NOT_RUN_ALONE:
            reason = "not-run-alone"
        (left_out[reason] if reason else kept).append(name)
    missing = sorted(set(wanted) - {rule["name"] for rule in rules})
    (out() / "labels.txt").write_text("".join(f"{name}\n" for name in sorted(kept)))
    (out() / "left-out.json").write_text(json.dumps({"left_out": left_out, "missing_here": missing,
                                                     "wanted": len(wanted), "kept": len(kept)}, indent=1))
    print(f"onebazel: {len(wanted)} labels in the group's selection, {len(rules)} rules here, {len(kept)} may run remotely, "
          f"{sum(len(v) for v in left_out.values())} stay local, {len(missing)} not in this tree")
    for reason, names in sorted(left_out.items(), key=lambda item: -len(item[1])):
        print(f"  local, {len(names)}: {reason}")
    if not kept:
        fail("nothing may run remotely")


def run(name, extra):
    directory = out() / name
    directory.mkdir(parents=True, exist_ok=True)
    command = ["bazel", *STARTUP, "test", "--config=ci", "--config=buildbuddy", "--keep_going",
               f"--target_pattern_file={out() / 'labels.txt'}",
               f"--build_event_json_file={directory}/bep.json", "--nobuild_event_json_file_path_conversion",
               f"--execution_log_compact_file={directory}/exec.log.zst", "--nozip_undeclared_test_outputs",
               "--build_metadata=ROLE=CI", f"--build_metadata=ONEBAZEL_RUN={name}", *extra]
    print("onebazel:", " ".join(command), flush=True)
    started = time.time()
    code = subprocess.run(command, env=bazel_env(), check=False).returncode
    ended = time.time()
    (directory / "times.json").write_text(json.dumps({"started": started, "ended": ended, "exit": code}))
    print(f"onebazel: run {name}: bazel exited {code} after {ended - started:.0f} s", flush=True)


def varint(data, index):
    value = shift = 0
    while True:
        byte = data[index]
        index += 1
        value |= (byte & 0x7F) << shift
        if byte < 0x80:
            return value, index
        shift += 7


def fields(data):
    index = 0
    while index < len(data):
        key, index = varint(data, index)
        number, wire = key >> 3, key & 7
        if wire == 0:
            value, index = varint(data, index)
            yield number, value
        elif wire == 2:
            length, index = varint(data, index)
            yield number, data[index:index + length]
            index += length
        elif wire == 1:
            index += 8
        elif wire == 5:
            index += 4
        else:
            fail(f"execution log: wire type {wire}")


def seconds(message):
    whole = nanos = 0
    for number, value in fields(message):
        if number == 1:
            whole = value
        elif number == 2:
            nanos = value
    return whole + nanos / 1e9


METRICS = {1: "total", 4: "fetch", 8: "execution", 9: "outputs", 20: "start"}


def spawns(path):
    data = subprocess.run(["zstd", "-dc", str(path)], capture_output=True, check=True).stdout
    found, index = [], 0
    while index < len(data):
        length, index = varint(data, index)
        entry = dict(fields(data[index:index + length]))
        index += length
        if 7 not in entry:
            continue
        spawn = {"runner": "", "cache_hit": False, "mnemonic": "", "label": "", "input_bytes": 0}
        for field, item in fields(entry[7]):
            if field == 11:
                spawn["runner"] = item.decode()
            elif field == 12:
                spawn["cache_hit"] = bool(item)
            elif field == 8:
                spawn["mnemonic"] = item.decode()
            elif field == 7:
                spawn["label"] = item.decode()
            elif field == 18:
                for metric, message in fields(item):
                    if metric in METRICS:
                        spawn[METRICS[metric]] = seconds(message)
                    elif metric == 11:
                        spawn["input_bytes"] = message
        found.append(spawn)
    return found


def report(name):
    directory = out() / name
    summary = {"name": name}
    times = json.loads((directory / "times.json").read_text()) if (directory / "times.json").is_file() else {}
    summary.update(times)
    statuses, tests = collections.Counter(), {}
    first_start = last_end = None
    for line in open(directory / "bep.json"):
        event = json.loads(line)
        ident = event.get("id", {})
        if "started" in ident:
            summary["uuid"] = event["started"].get("uuid")
        elif "testSummary" in ident:
            statuses[event["testSummary"].get("overallStatus", "UNKNOWN")] += 1
        elif "testResult" in ident:
            result = event.get("testResult", {})
            info = result.get("executionInfo", {})
            cached = bool(result.get("cachedLocally") or info.get("cachedRemotely"))
            start = int(result.get("testAttemptStartMillisEpoch", 0)) / 1000
            duration = int(result.get("testAttemptDurationMillis", 0)) / 1000
            label = ident["testResult"]["label"]
            tests.setdefault(label, []).append({"cached": cached, "status": result.get("status"), "start": start,
                                                "duration": duration, "strategy": info.get("strategy")})
            if not cached and start:
                first_start = start if first_start is None else min(first_start, start)
                last_end = start + duration if last_end is None else max(last_end, start + duration)
        elif "buildMetrics" in ident:
            metrics = event["buildMetrics"]
            summary["action_summary"] = metrics.get("actionSummary", {})
            summary["network"] = (metrics.get("networkMetrics") or {}).get("systemNetworkStats")
            summary["timing"] = metrics.get("timingMetrics")
        elif "buildFinished" in ident:
            summary["exit_name"] = event.get("finished", {}).get("exitCode", {}).get("name", "SUCCESS")
            summary["finish_ms"] = int(event.get("finished", {}).get("finishTimeMillis", 0))
    summary["statuses"] = statuses
    summary["tests"] = len(tests)
    summary["tests_cached"] = sum(1 for attempts in tests.values() if all(a["cached"] for a in attempts))
    summary["tests_executed"] = len(tests) - summary["tests_cached"]
    summary["first_test_start"] = first_start
    summary["last_test_end"] = last_end
    summary["longest_executed"] = sorted(((max(a["duration"] for a in v), k, v[-1]["status"]) for k, v in tests.items()
                                          if not all(a["cached"] for a in v)), reverse=True)[:15]
    summary["failed"] = sorted(k for k, v in tests.items() if v[-1]["status"] not in ("PASSED", "FLAKY"))
    if (directory / "exec.log.zst").is_file():
        all_spawns = spawns(directory / "exec.log.zst")
        runners = collections.Counter((s["runner"] or "(none)") + (" hit" if s["cache_hit"] else "") for s in all_spawns)
        executed = [s for s in all_spawns if s["runner"] == "remote" and not s["cache_hit"]]
        intervals = []
        for s in executed:
            if "start" in s:
                end = s["start"] + s.get("total", 0) - s.get("fetch", 0) - s.get("outputs", 0)
                intervals.append((end - s.get("execution", 0), end))
        peak = now = 0
        for _, step in sorted([(b, 1) for b, _ in intervals] + [(e, -1) for _, e in intervals]):
            now += step
            peak = max(peak, now)
        summary["spawns_by_runner"] = runners
        summary["remote_executed"] = len(executed)
        summary["remote_minutes"] = sum(s.get("execution", 0) for s in executed) / 60
        summary["remote_peak"] = peak
        summary["remote_input_gb"] = sum(s["input_bytes"] for s in executed) / 1e9
        summary["local_spawns"] = sorted(collections.Counter(s["mnemonic"] for s in all_spawns
                                                             if s["runner"] not in ("remote", "") and not s["cache_hit"]).items())
    (directory / "summary.json").write_text(json.dumps(summary, indent=1, default=list))
    print(json.dumps({k: v for k, v in summary.items() if k not in ("timing",)}, indent=1, default=list))
    step_summary = os.environ.get("GITHUB_STEP_SUMMARY")
    if step_summary:
        with open(step_summary, "a") as handle:
            handle.write(f"### {name}\n\n```json\n{json.dumps(summary, indent=1, default=list)[:60000]}\n```\n")


def main(argv):
    if argv == ["group"]:
        group()
    elif argv == ["key"]:
        key()
    elif argv == ["rc"]:
        rc()
    elif len(argv) == 2 and argv[0] == "usage":
        usage(argv[1])
    elif len(argv) == 2 and argv[0] == "select":
        select(argv[1])
    elif len(argv) >= 2 and argv[0] == "run":
        run(argv[1], argv[2:])
    elif len(argv) == 2 and argv[0] == "report":
        report(argv[1])
    else:
        fail(__doc__)


if __name__ == "__main__":
    main(sys.argv[1:])
