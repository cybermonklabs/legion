#!/usr/bin/env python3
"""The stop checker of the INFRA-8844 server controls.

It reads the build events of one completed control invocation (CONTROL_EVIDENCE_ROOT/bep.json,
written by --build_event_json_file) and, through the file URIs those events name, that
invocation's own test.log, test.xml and undeclared outputs. It holds no captured fixture. For each
control target it requires: one executed, passed result under linux-sandbox, not served from a
cache; block-network on a blocked target and none on an unblocked copy; test cases that ran with no
skip, failure or empty selection; and, for each server the target started, the lifecycle its own
records show:

- a svcinit service (an itest_service of //bazel/postgres or //bazel/seaweedfs): its health check
  passed before svcinit executed the test, the test passed, svcinit sent SIGTERM after the test and
  wrote the service's terminal CPU-time row, which rules_itest 0.0.61 writes only once StopAll has
  waited for every service's process (cmd/svcinit/main.go mustStopAllForExit, runner/runner.go
  StopAll). The default policy rejects every SIGKILL. A Postgres service's own log, matched by its
  assigned port and its pid, shows it ready, then the smart shutdown, then "database system is shut
  down" as its last line. A SeaweedFS service's pid has exactly one seaweedready process-start and
  process-ready pair, and the test kept the running server's log.
- a process the test started (control-lifecycle.jsonl): start, ready, used and wait, in that order,
  for each process; the support's own process-ready timing line for its pid; and the process's own
  output where the helper keeps one.

--own-servers selects only the five c-own-servers targets. Only that mode's S3 SeaweedFS service
may reach its shutdown bound and need SIGKILL, between its SIGTERM wait and terminal process-state
row. It reports the observed stop mode and bound source; native processes report their actual wait
detail, without inferring a signal.

CONTROL_TARGETS, comma-separated, narrows the check to labels in the selected mode.

A result that a cache served is refused. CONTROL_EXECUTED_ROOTS, colon-separated evidence roots
that each hold the bep.json of one earlier invocation, lets the refusal name the invocation that
executed the inputs the served result repeats.
"""
import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import sys
from urllib.parse import unquote, urlparse
import xml.etree.ElementTree as ElementTree
import zipfile

POSTGRES = "@@//bazel/postgres:server"
POSTGRES_PG_STAT = "@@//bazel/postgres:server_pg_stat"
SEAWEEDFS = "@@//bazel/seaweedfs:server"

# label: (svcinit services, native processes by service, blocked)
TARGETS = {
    "//bazel/postgres:server_test": ([POSTGRES, POSTGRES_PG_STAT], {}, True),
    "//bazel/postgres:part_test": ([POSTGRES], {}, True),
    "//bazel/postgres:isolation_blocked_test": ([POSTGRES], {}, True),
    "//bazel/postgres:isolation_unblocked_test": ([POSTGRES], {}, False),
    "//packages/envoy/internal/dispatch/files:seaweedfs_server_test": ([SEAWEEDFS], {}, True),
    "//packages/envoy/internal/dispatch/files:seaweedfs_isolation_blocked_test": ([SEAWEEDFS], {}, True),
    "//packages/envoy/internal/dispatch/files:seaweedfs_isolation_unblocked_test": ([SEAWEEDFS], {}, False),
    "//packages/daemon/internal/ompsessions:postgres16_test": ([], {"postgres": 1}, True),
    "//packages/daemon/internal/ompsessions:pgbouncer_test": ([], {"postgres": 1, "pgbouncer": 1}, True),
    "//packages/envoy/internal/cipher/store/storetest:storetest_ownserver_test": ([], {"postgres": 1}, True),
    "//packages/envoy/internal/tests3:tests3_weed_test": ([], {"seaweedfs": 2}, True),
}

OWN_TARGETS = [
    "//packages/envoy/internal/dispatch/files:seaweedfs_server_test",
    "//packages/daemon/internal/ompsessions:postgres16_test",
    "//packages/daemon/internal/ompsessions:pgbouncer_test",
    "//packages/envoy/internal/cipher/store/storetest:storetest_ownserver_test",
    "//packages/envoy/internal/tests3:tests3_weed_test",
]

# The proof's MODULE.bazel pins rules_itest 0.0.61, whose BUILD.bazel defaults shutdown_timeout
# to 1s. bazel/seaweedfs/BUILD.bazel's server sets no override. Do not claim that provenance for
# another observed bound.
OWN_SEAWEEDFS_BOUND = "1s"
OWN_SEAWEEDFS_BOUND_SOURCE = "rules_itest 0.0.61 default (bazel/seaweedfs:server sets no shutdown_timeout override)"

# ownServer keeps postgres's output in memory and prints it only when its test fails; the control
# does not change that helper, so this target has no process log to keep.
NO_PROCESS_LOG = {"//packages/envoy/internal/cipher/store/storetest:storetest_ownserver_test"}

CASES = {
    "//bazel/postgres:server_test": [
        "TestTheServerAcceptsBeforeTheTestStarts",
        "TestTheTimingLinesNameBothServerEndpoints",
        "TestTheURLNamesTheAssignedPort",
        "TestTheServerHasItsExtensions",
        "TestTheServerHasTheJobServicesSettings",
        "TestThePgStatServerPreloadsPgStatStatements",
    ],
    "//bazel/postgres:part_test": ["TestTheURLNamesTheAssignedPort"],
    "//bazel/postgres:isolation_blocked_test": ["TestPostgresNetworkIsolation"],
    "//bazel/postgres:isolation_unblocked_test": ["TestPostgresNetworkIsolation"],
    "//packages/envoy/internal/dispatch/files:seaweedfs_server_test": ["TestControlS3RoundTrip"],
    "//packages/envoy/internal/dispatch/files:seaweedfs_isolation_blocked_test": ["TestSeaweedNetworkIsolation"],
    "//packages/envoy/internal/dispatch/files:seaweedfs_isolation_unblocked_test": ["TestSeaweedNetworkIsolation"],
    "//packages/daemon/internal/ompsessions:postgres16_test": ["TestControlPostgres16"],
    "//packages/daemon/internal/ompsessions:pgbouncer_test": ["TestControlPgBouncer"],
    "//packages/envoy/internal/cipher/store/storetest:storetest_ownserver_test": ["TestOwnServerRunsThePinnedPostgres"],
    "//packages/envoy/internal/tests3:tests3_weed_test": ["TestTwoServersStartedAtOnceTakeDifferentPorts"],
}


class Refusal(Exception):
    pass


def require(condition, subject, reason):
    if not condition:
        raise Refusal(f"{subject}: {reason}")


def label_of(raw):
    return "//" + raw.split("//", 1)[1] if "//" in raw else raw


def local(uri, subject):
    parsed = urlparse(uri)
    require(parsed.scheme == "file", subject, f"{uri} is no local file of this invocation")
    return Path(unquote(parsed.path))


def action_outputs(result, subject):
    return {item["name"]: local(item["uri"], subject) for item in result.get("testActionOutput", [])}


def sha256(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def executed_by(label, served):
    """The invocation of CONTROL_EXECUTED_ROOTS whose executed result for label has a test.log with
    the served result's test.log bytes. Bazel serves a cached test result by giving back the outputs
    of the execution it cached, so that execution's test.log and the served one are the same bytes."""
    log = action_outputs(served, label).get("test.log")
    if log is None or not log.is_file():
        return "the served result names no test.log to match"
    digest = sha256(log)
    for value in filter(None, os.environ.get("CONTROL_EXECUTED_ROOTS", "").split(":")):
        events = jsonl((Path(value) / "bep.json").read_text())
        invocation = next((event["started"].get("uuid", "") for event in events if "started" in event), "")
        for event in events:
            if label_of(event.get("id", {}).get("testResult", {}).get("label", "")) != label:
                continue
            result = event["testResult"]
            if result.get("cachedLocally") or result.get("executionInfo", {}).get("cachedRemotely"):
                continue
            executed = action_outputs(result, label).get("test.log")
            if executed is not None and executed.is_file() and sha256(executed) == digest:
                return f"invocation {invocation} executed these inputs (its test.log has the served sha256 {digest}; evidence {value})"
    return "no invocation of CONTROL_EXECUTED_ROOTS executed these inputs"


def undeclared(outputs, log, subject):
    """The test's undeclared outputs, from outputs.zip or the unzipped test.outputs directory."""
    for name, path in outputs.items():
        if name.endswith("outputs.zip"):
            with zipfile.ZipFile(path) as archive:
                return {entry: archive.read(entry).decode(errors="replace") for entry in archive.namelist() if not entry.endswith("/")}
    root = log.parent / "test.outputs"
    zipped = root / "outputs.zip"
    if zipped.is_file():
        with zipfile.ZipFile(zipped) as archive:
            return {entry: archive.read(entry).decode(errors="replace") for entry in archive.namelist() if not entry.endswith("/")}
    require(root.is_dir(), subject, "no undeclared outputs of this invocation")
    return {str(path.relative_to(root)): path.read_text(errors="replace") for path in root.rglob("*") if path.is_file()}


def jsonl(text):
    return [json.loads(line) for line in text.splitlines() if line.strip()]


def cases(xml_path, subject):
    tree = ElementTree.parse(xml_path)
    ran = 0
    for case in tree.iter("testcase"):
        ran += 1
        for verdict in ("skipped", "failure", "error"):
            require(case.find(verdict) is None, subject, f"case {case.get('name')} has {verdict}")
    require(ran > 0, subject, "test.xml holds no test case: an empty selection is no pass")
    return ran


def service_lifecycle(label, server, lines, files, own_servers=False):
    subject = f"{label}: {server}"
    name = re.escape(server)
    executing = [i for i, text in enumerate(lines) if re.search(r"\sExecuting test: ", text)]
    require(len(executing) == 1, subject, f"svcinit executed the test {len(executing)} times, want once")
    execution = executing[0]
    healthy = [i for i, text in enumerate(lines) if re.search(r"\s" + name + r" healthy!$", text)]
    require(healthy and healthy[0] < execution, subject, "no passing health check before svcinit executed the test")
    pids = {int(m[1]) for text in lines if (m := re.search(r"CMD Healthchecking " + name + r" \(pid (\d+)\)", text))}
    require(len(pids) == 1, subject, f"svcinit named {len(pids)} pids for the service, want one")
    pid = pids.pop()
    passed = [i for i, text in enumerate(lines) if text == "PASS"]
    require(passed and passed[-1] > execution, subject, "no passing test after svcinit executed it")
    waiting = [i for i, text in enumerate(lines) if "Sent SIGTERM to " + server + ", waiting for " in text]
    require(waiting and waiting[-1] > passed[-1], subject, "svcinit sent no SIGTERM after the test")
    table = [i for i, text in enumerate(lines) if re.match(r"^Target\s+User Time\s+System Time\s*$", text)]
    completed = [i for i, text in enumerate(lines) if re.match(r"^" + name + r"\s+\S+\s+\S+\s*$", text)]
    require(table and table[-1] > waiting[-1] and completed and completed[-1] > table[-1], subject,
            "no terminal svcinit CPU-time row after its graceful-stop wait: its process was not seen to exit")
    killed = [i for i, text in enumerate(lines)
              if re.search(name + r"(?:[\s,]|$)", text) and re.search(r"sending SIGKILL|Sent SIGKILL", text)]
    stop_detail = ""
    if own_servers and label == OWN_TARGETS[0] and server == SEAWEEDFS:
        wait = re.search(r"\sSent SIGTERM to " + name + r", waiting for (\S+) to stop gracefully$", lines[waiting[-1]])
        require(wait is not None, subject, "no shutdown bound in its SIGTERM wait")
        bound = wait[1]
        require(bound == OWN_SEAWEEDFS_BOUND, subject,
                f"observed shutdown bound {bound}, not {OWN_SEAWEEDFS_BOUND} from {OWN_SEAWEEDFS_BOUND_SOURCE}")
        target_end = [i for i, text in enumerate(lines) if re.match(r"^" + re.escape(label) + r"\s+\S+\s+\S+\s*$", text)]
        require(len(target_end) == 1 and completed[-1] < target_end[0], subject,
                "its terminal svcinit CPU-time row does not precede the target's terminal row")
        stop_mode = "SIGTERM"
        if killed:
            require(len(killed) == 1 and waiting[-1] < killed[0] < table[-1], subject,
                    "its SIGKILL must follow its SIGTERM wait and precede its terminal process-state table")
            kill = re.search(r"\sWARNING: " + name + r" did not exit within (\S+), sending SIGKILL\.", lines[killed[0]])
            require(kill is not None and kill[1] == bound, subject,
                    "no kill-after-bound line for this service matching its SIGTERM wait")
            stop_mode = "SIGKILL"
        stop_detail = f"; stop mode {stop_mode}, observed shutdown bound {bound}, source: {OWN_SEAWEEDFS_BOUND_SOURCE}"
    else:
        require(not killed, subject, "svcinit killed the service rather than seeing it stop")
    timings = jsonl(files.get("services-start.jsonl", ""))
    own = [row for row in timings if row.get("pid") == pid]
    if server in (POSTGRES, POSTGRES_PG_STAT):
        ports = {m[1] for text in lines if (m := re.search(r"Assigning port (\d+) to " + name + r"(?:\s|$)", text))}
        require(len(ports) == 1, subject, f"svcinit assigned {sorted(ports)}, want one port")
        port = ports.pop()
        accepted = [i for i, text in enumerate(lines) if re.search(name + r"\? 127\.0\.0\.1:" + port + r" - accepting connections", text)]
        require(accepted and accepted[0] < execution, subject, "pg_isready saw no accepting server before the test")
        require(any(row.get("part") == "healthy" and row.get("server") == "127.0.0.1:" + port for row in own), subject,
                "no pg_ready timing line for its pid and assigned port")
        log = files.get(f"postgres-{port}.log", "").splitlines()
        require(any(f'listening on IPv4 address "127.0.0.1", port {port}' in text for text in log), subject, "its log does not listen on the assigned port")
        process = [text for text in log if re.search(r"\s\[" + str(pid) + r"\]\s", text)]
        ready = [i for i, text in enumerate(process) if text.endswith("database system is ready to accept connections")]
        shutdown = [i for i, text in enumerate(process) if text.endswith("received smart shutdown request")]
        stopped = [i for i, text in enumerate(process) if text.endswith("database system is shut down")]
        require(ready and shutdown and stopped and ready[-1] < shutdown[-1] < stopped[-1] == len(process) - 1, subject,
                "its own port/pid log does not show ready, smart shutdown, then shut down as its last line")
    else:
        require([row.get("part") for row in own if row.get("service") == "seaweedfs"] == ["process-start", "process-ready"], subject,
                "its pid has no single seaweedready process-start/process-ready pair")
        require(files.get("control-seaweedfs.log"), subject, "the test kept no log of the running server")
    print(f"server_stop: {subject} pid {pid}: ready before the test, stopped after it, svcinit saw it exit{stop_detail}")


def native_lifecycle(label, expected, files, own_servers=False):
    records = jsonl(files.get("control-lifecycle.jsonl", ""))
    starts = [row for row in records if row["event"] == "start"]
    for service, count in expected.items():
        got = sum(row["service"] == service for row in starts)
        require(got == count, label, f"{got} {service} processes started, want {count}")
    require(len(starts) == sum(expected.values()), label, f"{len(starts)} processes started, want {sum(expected.values())}")
    timings = jsonl(files.get("services-start.jsonl", ""))
    for start in starts:
        identity = (start["service"], start["pid"], start["endpoint"])
        subject = f"{label}: {start['service']} pid {start['pid']} at {start['endpoint']}"
        own = [row for row in records if (row["service"], row["pid"], row["endpoint"]) == identity]
        require([row["event"] for row in own] == ["start", "ready", "used", "wait"], subject,
                f"lifecycle {[row['event'] for row in own]}, want start, ready, used, wait")
        require(all(a["at"] <= b["at"] for a, b in zip(own, own[1:])), subject, "lifecycle records out of order")
        require(any(row.get("service") == start["service"] and row.get("pid") == start["pid"] and row.get("part") == "process-ready" for row in timings),
                subject, "no process-ready timing line of its own")
        if label not in NO_PROCESS_LOG:
            require(files.get(f"{start['service']}-{start['pid']}.log"), subject, "no output the process wrote")
        wait_detail = f"; wait detail: {own[-1].get('detail', '')!r}" if own_servers else ""
        print(f"server_stop: {subject}: started, ready, used, and its Wait returned{wait_detail}")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--own-servers", action="store_true", help="check only c-own-servers, allowing its S3 SeaweedFS stop at the shutdown bound")
    own_servers = parser.parse_args().own_servers
    root = Path(os.environ["CONTROL_EVIDENCE_ROOT"])
    events = jsonl((root / "bep.json").read_text())
    require(sum("started" in event for event in events) == 1, str(root), "expected the BEP of one invocation")
    wanted = [label for label in os.environ.get("CONTROL_TARGETS", "").split(",") if label] or (OWN_TARGETS if own_servers else list(TARGETS))
    if own_servers:
        for label in wanted:
            require(label in OWN_TARGETS, label, "is no c-own-servers target: --own-servers cannot check it")
    for label in wanted:
        require(label in TARGETS, label, "is no control target this checker knows")
        services, native, blocked = TARGETS[label]
        results = [e["testResult"] for e in events if label_of(e.get("id", {}).get("testResult", {}).get("label", "")) == label]
        require(len(results) == 1, label, f"{len(results)} results in this invocation, want one: no retry, shard or run of another")
        result = results[0]
        require(result.get("status") == "PASSED", label, f"status {result.get('status')}")
        info = result.get("executionInfo", {})
        if result.get("cachedLocally") or info.get("cachedRemotely"):
            raise Refusal(f"{label}: served from a cache: no execution of these inputs; {executed_by(label, result)}")
        require(info.get("strategy") == "linux-sandbox", label, f"ran under {info.get('strategy')!r}, want linux-sandbox")
        summaries = [e["testSummary"] for e in events if label_of(e.get("id", {}).get("testSummary", {}).get("label", "")) == label]
        require(len(summaries) == 1 and not int(summaries[0].get("totalNumCached", 0)), label, "missing summary or a cached result")
        completed = [e["completed"] for e in events if label_of(e.get("id", {}).get("targetCompleted", {}).get("label", "")) == label]
        require(len(completed) == 1 and completed[0].get("success"), label, "no successful targetCompleted event")
        tags = set(completed[0].get("tag", []))
        require(("block-network" in tags) == blocked, label, f"tags {sorted(tags)}, want block-network {'present' if blocked else 'absent'}")
        outputs = action_outputs(result, label)
        require("test.log" in outputs and "test.xml" in outputs, label, "no test.log or test.xml of this invocation")
        lines = [re.sub(r"\x1b\[[0-9;]*m|\x16", "", line) for line in outputs["test.log"].read_text(errors="replace").splitlines()]
        require(not any(re.match(r"^\s*--- (SKIP|FAIL):", line) for line in lines), label, "a case skipped or failed")
        require(not any("Encountered error during test run:" in line or "Service exited uncleanly" in line for line in lines), label, "svcinit reported an error")
        ran = cases(outputs["test.xml"], label)
        for case in CASES[label]:
            require(any(re.match(r"^--- PASS: " + re.escape(case) + r" \(", line) for line in lines),
                    label, f"no passing {case} execution in test.log (run the controls with -test.v)")
        files = undeclared(outputs, outputs["test.log"], label)
        for server in services:
            service_lifecycle(label, server, lines, files, own_servers=own_servers)
        if native:
            native_lifecycle(label, native, files, own_servers=own_servers)
        print(f"server_stop: {label}: executed under linux-sandbox, {ran} cases passed, tags {sorted(tags)}")


try:
    main()
except (Refusal, OSError, KeyError, ValueError, zipfile.BadZipFile, ElementTree.ParseError) as error:
    print(f"server_stop: {error}", file=sys.stderr)
    sys.exit(1)
