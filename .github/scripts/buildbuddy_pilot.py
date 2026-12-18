#!/usr/bin/env python3
"""The BuildBuddy Cloud pilot: one CI job that runs the hermetic Go tests with --config=buildbuddy
(.bazelrc) and prints what each run took and used. Its files are under $RUNNER_TEMP/pilot.

  buildbuddy_pilot.py key
      Writes the key in BUILDBUDDY_API_KEY to $RUNNER_TEMP/buildbuddy-api-key, which only its owner
      reads, and BUILDBUDDY_API_KEY_FILE, that path, to GITHUB_ENV, for the credential helper
      (bazel/buildbuddy-credentials.sh). No later step has the key in its environment, which Bazel
      writes into its build events. An empty key fails the step, so no run starts unauthenticated.
  buildbuddy_pilot.py select
      Writes the pilot's tests to labels.txt, one label a line: each Go test of //... (a go_test, or
      a wrapper whose data holds a ci-inner go_test, as ci-leg.sh's go_tests finds them) that needs
      no Docker, no network, no job service, nothing a leg prepares and no execution on the client.
      Prints each reason a Go test is left out, with its count and its labels.
  buildbuddy_pilot.py run <name> [bazel test option...]
      Runs `bazel test --config=ci --config=buildbuddy` over labels.txt and keeps its build events
      (bep.json) and compact execution log (exec.log.zst) in <name>/, with its wall seconds and
      Bazel's exit code. It exits 0 whatever Bazel's exit: report judges the runs.
  buildbuddy_pilot.py report <name>...
      Prints, for each run, its wall time, Bazel's exit, the tests by status and how many results
      came from the cache, the actions BuildBuddy executed, their execution minutes and how many
      ran at once, the actions run on the client, and the bytes the client's network moved; and,
      for the labels, the uncached seconds .github/ci/test-times.json holds, the runner time
      today's legs take to execute them. Writes the same to GITHUB_STEP_SUMMARY. Exits 1 where a
      run's Bazel exit was not 0 or a run left no build events.
"""
import collections
import json
import os
import subprocess
import sys
import tempfile
import time
from pathlib import Path

# The server's heap: the client runs no action, but it holds the graph of every test of the
# selection at once, several legs' worth, which the 1 GiB of .bazelrc's startup line was not sized
# for. Every Bazel command of the job passes it, so they share one server.
STARTUP = ["--host_jvm_args=-Xmx6g"]

# Tests CI never runs on their own, which the group route's population leaves out.
NOT_RUN_ALONE = {"manual", "ci-inner", "ci-service-inner", "ci-step", "graph-audit", "ci-shared-image",
                 "merge-group-excluded"}
# The variables a test may inherit that the job need not set (the pull-request route's sizes of
# the fuzz and property runs; unset, each test takes its own default).
OPTIONAL_INHERITED = {"LEGION_RUN_FUZZ_ITERS", "LEGION_KEPT_PROPERTY_RUNS"}
# Why a Go test is left out, in the order they are judged: (reason, tags or prefixes).
TAG_REASONS = [
    (("reads the host or the network, so Bazel never reuses its result (external, no-sandbox, "
      "requires-network, local)"), {"external", "no-sandbox", "requires-network", "local"}, ()),
    ("needs Docker (requires-docker, image=)", {"requires-docker"}, ("image=",)),
    ("reads the job's database or NATS service (job-service=)", set(), ("job-service=",)),
    ("needs a browser leg's preparation (browser, leg-prepare:)", {"browser"}, ("leg-prepare:",)),
    ("needs the runner's user-namespace setting (requires-userns)", {"requires-userns"}, ()),
    ("runs on the client: Bazel never sends an exclusive test to remote execution", {"exclusive"}, ()),
    ("may not run remotely (no-remote, no-remote-exec)", {"no-remote", "no-remote-exec"}, ()),
]
STAMP_REASON = "links the stamped contract order, which needs --stamp and main's history (ci-leg.sh prepare)"
BYTES_FREE = 100 * 10**9


def fail(message):
    raise SystemExit(f"buildbuddy-pilot: {message}")


def temp():
    value = os.environ.get("RUNNER_TEMP", "")
    if not value:
        fail("RUNNER_TEMP names no directory for the pilot's files")
    return Path(value)


def key():
    value = os.environ.get("BUILDBUDDY_API_KEY", "").strip()
    if not value:
        fail("the BUILDBUDDY_API_KEY secret is empty or missing, so no run starts")
    path = temp() / "buildbuddy-api-key"
    descriptor = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
    with os.fdopen(descriptor, "w") as handle:
        handle.write(value + "\n")
    with open(os.environ["GITHUB_ENV"], "a") as handle:
        handle.write(f"BUILDBUDDY_API_KEY_FILE={path}\n")
    print(f"buildbuddy-pilot: the API key is in {path}")


def bazel_env():
    """The job's environment, less what must not reach Bazel's build events: the OIDC request
    token (setup-bazel unsets it too) and the API key, which only the key file holds."""
    env = dict(os.environ)
    for name in ("ACTIONS_ID_TOKEN_REQUEST_TOKEN", "ACTIONS_ID_TOKEN_REQUEST_URL", "BUILDBUDDY_API_KEY"):
        env.pop(name, None)
    return env


def query(expression, *output):
    with tempfile.NamedTemporaryFile("w", suffix=".query", delete=False) as handle:
        handle.write(expression + "\n")
        path = handle.name
    try:
        result = subprocess.run(["bazel", *STARTUP, "query", f"--query_file={path}", *output], check=False,
                                capture_output=True, text=True, env=bazel_env())
    finally:
        os.unlink(path)
    if result.returncode != 0:
        sys.stderr.write(result.stderr)
        fail(f"bazel query exited {result.returncode}: {expression}")
    return result.stdout


def listed(rule, name):
    return [value for attribute in rule.get("attribute", []) if attribute.get("name") == name
            for value in attribute.get("stringListValue", [])]


def select():
    targets = [json.loads(line) for line in query(
        "tests(//...)", "--output=streamed_jsonproto", "--noproto:rule_inputs_and_outputs",
        "--noproto:locations", "--proto:output_rule_attrs=data,tags,env_inherit").splitlines() if line.strip()]
    rules = [target["rule"] for target in targets if target.get("type") == "RULE"]
    if not rules:
        fail("tests(//...) answered no test: the query read nothing, so no selection is made")
    inners = set(query('attr(tags, "\\bci-inner\\b", kind("^go_test rule$", //...))', "--output=label").split())
    stamped = set(query('attr(x_defs, "\\bSTABLE_DAEMON_CONTRACT_ORDER\\b", kind("^go_test rule$", //...))',
                        "--output=label").split())
    if not inners:
        fail("no ci-inner go_test answered: the Go wrappers cannot be told from other tests")
    population, kept = [], []
    left_out = collections.defaultdict(list)
    for rule in rules:
        tags = set(listed(rule, "tags"))
        if tags & NOT_RUN_ALONE:
            continue
        population.append(rule)
        data = set(listed(rule, "data"))
        if not (rule["ruleClass"] == "go_test" or data & inners):
            continue
        name = rule["name"]
        reason = next((why for why, names, prefixes in TAG_REASONS
                       if tags & names or any(tag.startswith(prefixes) for tag in tags)), None)
        inherited = sorted(set(listed(rule, "env_inherit")) - OPTIONAL_INHERITED)
        if reason is None and inherited:
            reason = "inherits from the job what a leg sets or prepares: " + ", ".join(inherited)
        if reason is None and ({name} | data) & stamped:
            reason = STAMP_REASON
        if reason:
            left_out[reason].append(name)
        else:
            kept.append(name)
    go_tests = len(kept) + sum(len(names) for names in left_out.values())
    print(f"buildbuddy-pilot: {len(population)} tests in the group route's population, {go_tests} of them Go tests; "
          f"{len(kept)} selected, {go_tests - len(kept)} left out")
    for reason, names in sorted(left_out.items(), key=lambda item: -len(item[1])):
        print(f"  left out, {len(names)}: {reason}")
        for name in sorted(names):
            print(f"    {name}")
    if not kept:
        fail("no Go test is left to run")
    labels = temp() / "pilot" / "labels.txt"
    labels.parent.mkdir(parents=True, exist_ok=True)
    labels.write_text("".join(f"{name}\n" for name in sorted(kept)))


def run(name, extra):
    key_file = os.environ.get("BUILDBUDDY_API_KEY_FILE", "")
    # Without a key, BuildBuddy would take the build events as an anonymous, public invocation.
    if not key_file or not Path(key_file).is_file() or Path(key_file).stat().st_size == 0:
        fail("BUILDBUDDY_API_KEY_FILE names no key file, so no run starts")
    directory = temp() / "pilot" / name
    directory.mkdir(parents=True, exist_ok=True)
    command = ["bazel", *STARTUP, "test", "--config=ci", "--config=buildbuddy", "--keep_going",
               f"--target_pattern_file={temp() / 'pilot' / 'labels.txt'}",
               f"--build_event_json_file={directory}/bep.json", "--nobuild_event_json_file_path_conversion",
               f"--execution_log_compact_file={directory}/exec.log.zst", "--nozip_undeclared_test_outputs",
               "--build_metadata=ROLE=CI", f"--build_metadata=PILOT_RUN={name}", *extra]
    print("buildbuddy-pilot:", " ".join(command), flush=True)
    started = time.monotonic()
    code = subprocess.run(command, env=bazel_env(), check=False).returncode
    wall = time.monotonic() - started
    (directory / "wall-seconds").write_text(f"{wall:.1f}\n")
    (directory / "exit-code").write_text(f"{code}\n")
    print(f"buildbuddy-pilot: run {name}: bazel exited {code} after {wall:.0f} s", flush=True)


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
    """(field number, value) of each field of one protobuf message: an int for a varint, bytes
    for a length-delimited field; fixed-width fields are skipped."""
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
            fail(f"execution log: wire type {wire} at byte {index}")


def seconds(message):
    whole = nanos = 0
    for number, value in fields(message):
        if number == 1:
            whole = value
        elif number == 2:
            nanos = value
    return whole + nanos / 1e9


# ExecLogEntry: id 1, file 3, directory 4, spawn 7; File: digest 2, whose size_bytes is 2; Directory:
# files 2; Spawn: target_label 7, mnemonic 8, outputs 6 (Output.output_id 5), runner 11,
# cache_hit 12, metrics 18; SpawnMetrics: total_time 1, fetch_time 4, execution_wall_time 8,
# process_outputs_time 9, input_bytes 11, start_time 20 (src/main/protobuf/spawn.proto at
# Bazel 8.9.0; Bazel's RemoteSpawnRunner sets input_bytes to the action's whole input tree).
METRICS = {1: "total", 4: "fetch", 8: "execution", 9: "outputs", 20: "start"}


def file_size(message):
    for number, value in fields(message):
        if number == 2:
            return next((size for field, size in fields(value) if field == 2), 0)
    return 0


def spawns(path):
    """Each spawn of the compact execution log, with its output bytes resolved from the log's
    file and directory entries."""
    data = subprocess.run(["zstd", "-dc", str(path)], capture_output=True, check=True).stdout
    sizes, found = {}, []
    index = 0
    while index < len(data):
        length, index = varint(data, index)
        entry = dict(fields(data[index:index + length]))
        index += length
        ident = entry.get(1, 0)
        if 3 in entry:
            sizes[ident] = file_size(entry[3])
        elif 4 in entry:
            sizes[ident] = sum(file_size(item) for field, item in fields(entry[4]) if field == 2)
        if 7 not in entry:
            continue
        spawn = {"runner": "", "cache_hit": False, "mnemonic": "", "label": "", "input_bytes": 0, "output_ids": []}
        for field, item in fields(entry[7]):
            if field == 11:
                spawn["runner"] = item.decode()
            elif field == 12:
                spawn["cache_hit"] = bool(item)
            elif field == 8:
                spawn["mnemonic"] = item.decode()
            elif field == 7:
                spawn["label"] = item.decode()
            elif field == 6:
                spawn["output_ids"] += [value for number, value in fields(item) if number == 5]
            elif field == 18:
                for metric, message in fields(item):
                    if metric in METRICS:
                        spawn[METRICS[metric]] = seconds(message)
                    elif metric == 11:
                        spawn["input_bytes"] = message
        found.append(spawn)
    for spawn in found:
        spawn["output_bytes"] = sum(sizes.get(ident, 0) for ident in spawn.pop("output_ids"))
    return found


def execution_stats(path):
    runners = collections.Counter()
    executed = []
    for spawn in spawns(path):
        runners[spawn["runner"] or "(none)"] += 1
        if spawn["runner"] == "remote" and not spawn["cache_hit"]:
            executed.append(spawn)
    # A remote action's time on its executor lasts its execution wall time and ends before the
    # executor uploads its outputs and the client fetches them. A spawn with no start time is
    # counted in the minutes and left out of the timeline.
    intervals = []
    for spawn in executed:
        if "start" not in spawn:
            continue
        end = spawn["start"] + spawn.get("total", 0) - spawn.get("fetch", 0) - spawn.get("outputs", 0)
        intervals.append((end - spawn.get("execution", 0), end))
    peak = now = 0
    for _, step in sorted([(begin, 1) for begin, _ in intervals] + [(end, -1) for _, end in intervals]):
        now += step
        peak = max(peak, now)
    busy = sum(spawn.get("execution", 0) for spawn in executed)
    span = max(end for _, end in intervals) - min(begin for begin, _ in intervals) if intervals else 0
    by_mnemonic = collections.Counter()
    input_by_mnemonic = collections.Counter()
    input_by_label = collections.Counter()
    for spawn in executed:
        by_mnemonic[spawn["mnemonic"]] += spawn.get("execution", 0)
        input_by_mnemonic[spawn["mnemonic"]] += spawn["input_bytes"]
        input_by_label[spawn["label"]] += spawn["input_bytes"]
    return {"runners": runners, "executed": len(executed), "untimed": len(executed) - len(intervals),
            "busy_minutes": busy / 60, "peak": peak, "mean": busy / span if span else 0,
            "by_mnemonic": by_mnemonic, "input_bytes": sum(spawn["input_bytes"] for spawn in executed),
            "output_bytes": sum(spawn["output_bytes"] for spawn in executed),
            "input_by_mnemonic": input_by_mnemonic, "input_by_label": input_by_label}


def events(path):
    statuses = collections.Counter()
    results = collections.defaultdict(list)
    found = {"uuid": "", "exit": "", "sent": None, "received": None}
    with open(path) as handle:
        lines = handle.readlines()
    for line in lines:
        event = json.loads(line)
        ident = event.get("id", {})
        if "started" in ident:
            found["uuid"] = event.get("started", {}).get("uuid", "")
        elif "testSummary" in ident:
            statuses[event.get("testSummary", {}).get("overallStatus", "UNKNOWN")] += 1
        elif "testResult" in ident:
            result = event.get("testResult", {})
            results[ident["testResult"]["label"]].append(
                bool(result.get("cachedLocally") or result.get("executionInfo", {}).get("cachedRemotely")))
        elif "buildFinished" in ident:
            found["exit"] = event.get("finished", {}).get("exitCode", {}).get("name", "SUCCESS")
        elif "buildMetrics" in ident:
            network = event.get("buildMetrics", {}).get("networkMetrics", {}).get("systemNetworkStats")
            if network is not None:
                found["sent"] = int(network.get("bytesSent", 0))
                found["received"] = int(network.get("bytesRecv", 0))
    found["statuses"] = statuses
    found["cached"] = sum(1 for cached in results.values() if cached and all(cached))
    return found


def gb(count):
    return "UNKNOWN" if count is None else f"{count / 1e9:.2f} GB"


def read(path):
    return path.read_text().strip() if path.is_file() else "UNKNOWN"


def report(names):
    out = temp() / "pilot"
    selection = out / "labels.txt"
    labels = [line.strip() for line in selection.read_text().splitlines() if line.strip()] if selection.is_file() else []
    if not labels:
        print(f"buildbuddy-pilot: UNKNOWN: no selection at {selection}, so no run is judged")
        raise SystemExit(1)
    times = json.loads(Path(".github/ci/test-times.json").read_text())["targets"]
    measured = [times[label]["uncached_seconds"] for label in labels
                if times.get(label, {}).get("uncached_seconds") is not None]
    transfer = ["Transfer per run.",
                "",
                ("| run | client network received / sent | inputs of remotely executed actions "
                 "| outputs of remotely executed actions | largest inputs, by target |"),
                "|---|---|---|---|---|"]
    speed = [(f"Speed over {len(labels)} Go tests. Today's legs: .github/ci/test-times.json holds the uncached "
              f"time of {len(measured)} of them, {sum(measured) / 60:.1f} runner-minutes in all, the longest "
              f"{max(measured, default=0) / 60:.1f} min."),
             "",
             ("| run | wall | Bazel exit | tests | results from cache | executed remotely | remote execution min "
              "| peak at once | mean at once | client spawns |"),
             "|---|---|---|---|---|---|---|---|---|---|"]
    notes = []
    ok = True
    total_bytes = 0
    unknown_bytes = False
    for name in names:
        directory = out / name
        bep, log = directory / "bep.json", directory / "exec.log.zst"
        code, wall = read(directory / "exit-code"), read(directory / "wall-seconds")
        if code != "0":
            ok = False
        if not bep.is_file():
            transfer.append(f"| {name} | UNKNOWN: no build events at {bep} | | | |")
            speed.append(f"| {name} | | {code} | UNKNOWN: no build events | | | | | | |")
            unknown_bytes = True
            ok = False
            continue
        found = events(bep)
        wall_text = "UNKNOWN" if wall == "UNKNOWN" else f"{float(wall) / 60:.1f} min"
        tests = ", ".join(f"{status} {count}" for status, count in found["statuses"].most_common())
        if log.is_file():
            stats = execution_stats(log)
            client = sum(count for runner, count in stats["runners"].items()
                         if runner not in ("remote", "remote cache hit"))
            remote = (f"{stats['executed']} | {stats['busy_minutes']:.1f} | {stats['peak']} | {stats['mean']:.1f} "
                      f"| {client}")
            largest = ", ".join(f"{label} {size / 1e9:.1f} GB" for label, size in stats["input_by_label"].most_common(3))
            moved = f"{gb(stats['input_bytes'])} | {gb(stats['output_bytes'])} | {largest}"
            notes.append(f"- {name}: spawns by runner: "
                         + ", ".join(f"{runner} {count}" for runner, count in stats["runners"].most_common())
                         + "; remote execution minutes by mnemonic: "
                         + ", ".join(f"{mnemonic} {total / 60:.1f}" for mnemonic, total in stats["by_mnemonic"].most_common(5))
                         + "; input GB by mnemonic: "
                         + ", ".join(f"{mnemonic} {size / 1e9:.1f}" for mnemonic, size in stats["input_by_mnemonic"].most_common(5))
                         + (f"; {stats['untimed']} executed actions had no start time" if stats["untimed"] else ""))
        else:
            remote = "UNKNOWN: no execution log | | | |"
            moved = "UNKNOWN: no execution log | |"
        if found["sent"] is None:
            unknown_bytes = True
        else:
            total_bytes += found["sent"] + found["received"]
        transfer.append(f"| {name} | {gb(found['received'])} / {gb(found['sent'])} | {moved} |")
        speed.append(f"| {name} | {wall_text} | {code} {found['exit']} | {tests} | {found['cached']} | {remote} |")
        notes.append(f"- {name}: " + (f"https://app.buildbuddy.io/invocation/{found['uuid']}" if found["uuid"]
                                      else "UNKNOWN: the build events name no invocation"))
    lines = [*transfer, "",
             (f"The client's network moved {'at least ' if unknown_bytes else ''}{total_bytes / 1e9:.2f} GB over "
              f"these runs, {100 * total_bytes / BYTES_FREE:.1f}% of the free plan's 100 GB of cache transfer a month: "
              "an upper bound of the client's own cache traffic (--remote_download_minimal is on), since it counts "
              "every byte of the runner's network. The inputs of remotely executed actions are the bytes executors "
              "read from BuildBuddy's cache, each action's whole input tree counted once per action, less what an "
              "executor already holds; BuildBuddy's usage page splits external and internal transfer and holds the "
              "billed figure."),
             "", *speed, "", *notes, "",
             ("Remote execution minutes add each executed action's wall time on its executor. Peak and mean at once "
              "count actions, not cores: BuildBuddy sizes a test at one core and another action at 0.6 until it has "
              "measured one like it.")]
    text = "\n".join(lines) + "\n"
    print(text)
    summary = os.environ.get("GITHUB_STEP_SUMMARY")
    if summary:
        with open(summary, "a") as handle:
            handle.write(text)
    if not ok:
        raise SystemExit(1)


def main(argv):
    if argv == ["key"]:
        key()
    elif argv == ["select"]:
        select()
    elif len(argv) >= 2 and argv[0] == "run":
        run(argv[1], argv[2:])
    elif len(argv) >= 2 and argv[0] == "report":
        report(argv[1:])
    else:
        fail(__doc__)


if __name__ == "__main__":
    main(sys.argv[1:])
