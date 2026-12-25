#!/usr/bin/env python3
import argparse
from contextlib import contextmanager
import errno
import json
import os
from pathlib import Path
import resource
import signal
import subprocess
import sys
import tempfile
import time

HERE = Path(__file__).resolve().parent


def put(path, value):
    temporary = path.with_name(path.name + ".new")
    temporary.write_text(json.dumps(value) + "\n")
    temporary.replace(path)


def get(path):
    return json.loads(path.read_text())


def until(predicate, description, seconds=6):
    end = time.monotonic() + seconds
    while time.monotonic() < end:
        value = predicate()
        if value:
            return value
        time.sleep(0.005)
    raise AssertionError("fixture did not observe " + description)


def events(path):
    if not path.exists():
        return []
    lines = path.read_text().splitlines(keepends=True)
    return [json.loads(line) for line in lines if line.endswith("\n")]


def cpu(usage):
    return usage.ru_utime + usage.ru_stime


def own():
    return cpu(resource.getrusage(resource.RUSAGE_SELF))


def work(seconds):
    end = time.process_time() + seconds
    value = 1
    while time.process_time() < end:
        for _ in range(100):
            value = (value * 1664525 + 1013904223) & 0xffffffff


def sampler_identity(pid):
    stat = Path(f"/proc/{pid}/stat").read_text()
    fields = stat[stat.rfind(")") + 2:].split()
    return dict(pid=pid, start_ticks=int(fields[19]), state=fields[0])


@contextmanager
def paused_sampler(directory, raw, phase):
    supervisor = next(e["supervisor"] for e in events(raw) if e["kind"] == "sample")
    pid = supervisor["pid"]
    initial = sampler_identity(pid)
    assert initial["start_ticks"] == supervisor["start_ticks"]
    gate = dict(phase=phase, sampler=initial)
    os.kill(pid, signal.SIGSTOP)
    try:
        def stopped():
            current = sampler_identity(pid)
            assert current["start_ticks"] == initial["start_ticks"]
            return current if current["state"] == "T" else None

        gate["stopped_sampler"] = until(stopped, "fixture-only sampler stop")
        gate["stopped_observed_ns"] = time.monotonic_ns()
        yield gate
    finally:
        gate["resume_requested_ns"] = time.monotonic_ns()
        current = sampler_identity(pid)
        assert current["start_ticks"] == initial["start_ticks"]
        os.kill(pid, signal.SIGCONT)
        put(directory / (phase + "-pause.json"), gate)


def waited_child(directory, raw, phase, cpu_seconds):
    with paused_sampler(directory, raw, phase) as gate:
        gate["fork_begin_ns"] = time.monotonic_ns()
        child = os.fork()
        if child == 0:
            work(cpu_seconds)
            os._exit(0)
        _, status, usage = os.wait4(child, 0)
        gate["reaped_ns"] = time.monotonic_ns()
        assert status == 0
        result = dict(pid=child, cpu_s=cpu(usage))
        gate["child_wait4"] = result
    return result


def next_sample(raw, pid):
    before = max((e["index"] for e in events(raw) if e["kind"] == "sample"), default=-1)
    until(lambda: any(e["kind"] == "sample" and e["index"] > before
                      and any(p["pid"] == pid for p in e["members"])
                      for e in events(raw)), "a new sample of PID " + str(pid))


def target(directory, raw):
    next_sample(raw, os.getpid())
    short = waited_child(directory, raw, "short", 0.075)
    put(directory / "short.json", short)
    next_sample(raw, os.getpid())
    parent = os.fork()
    if parent == 0:
        long_pid = os.fork()
        if long_pid == 0:
            allocation = bytearray(2 * 1024 * 1024)
            for index in range(0, len(allocation), 4096):
                allocation[index] = 1
            put(directory / "long-pid.json", os.getpid())
            until(lambda: (directory / "release-long").exists(), "release of adopted child")
            next_sample(raw, os.getpid())
            hidden = waited_child(directory, raw, "hidden", 0.060)
            next_sample(raw, os.getpid())
            work(0.010)
            put(directory / "long-oracle.json", {"pid": os.getpid(), "own_s": own(),
                                                 "hidden_pid": hidden["pid"], "hidden_s": hidden["cpu_s"]})
            os._exit(0)
        until(lambda: (directory / "release-parent").exists(), "parent release")
        os._exit(0)
    put(directory / "root-pid.json", os.getpid())
    _, status, parent_usage = os.wait4(parent, 0)
    assert status == 0
    put(directory / "parent.json", {"pid": parent, "cpu_s": cpu(parent_usage)})
    until(lambda: (directory / "long-oracle.json").exists(), "long-child oracle")
    put(directory / "root-own.json", {"pid": os.getpid(), "own_s": own()})
    (directory / "root-ready").touch()
    until(lambda: (directory / "root-exit").exists(), "root exit release")
    put(directory / "root-own.json", {"pid": os.getpid(), "own_s": own()})
    return 0


def driver(directory, raw, mode):
    competitor = subprocess.Popen([sys.executable, "-c", "import time; time.sleep(20)"])
    launcher = subprocess.Popen([sys.executable, str(HERE / "test_launcher.py"),
                                 "--socket", os.environ["RESOURCE_SUPERVISOR_SOCKET"], "--",
                                 sys.executable, str(Path(__file__).resolve()), "target",
                                 "--directory", str(directory), "--raw", str(raw)],
                                start_new_session=True)
    try:
        long_pid = until(lambda: get(directory / "long-pid.json")
                         if (directory / "long-pid.json").exists() else None, "long-child PID")
        until(lambda: any(e["kind"] == "sample" and any(p["pid"] == long_pid for p in e["members"])
                          for e in events(raw)), "long descendant in tree")
        (directory / "release-parent").touch()
        until(lambda: any(e["kind"] == "reparented" and e["identity"][0] == long_pid
                          and e["new_ppid"] == launcher.pid for e in events(raw)), "subreaper adoption")
        (directory / "release-long").touch()
        until(lambda: (directory / "root-ready").exists(), "root terminal oracle")
        until(lambda: any(e["kind"] == "branch_wait" and e["process"]["pid"] == long_pid
                          for e in events(raw)), "wait4 for adopted child")
        root_pid = get(directory / "root-pid.json")
        put(directory / "driver.json", {"competitor_pid": competitor.pid, "launcher_pid": launcher.pid,
                                        "root_pid": root_pid, "long_pid": long_pid, "mode": mode})
        if mode == "normal":
            (directory / "root-exit").touch()
        elif mode == "kill-root":
            os.kill(root_pid, signal.SIGKILL)
        else:
            os.killpg(launcher.pid, signal.SIGKILL)
        code = launcher.wait(timeout=6)
        expected = {"normal": 0, "kill-root": 137, "kill-action": -signal.SIGKILL}[mode]
        assert code == expected, (mode, code, expected)
        return 0
    finally:
        if launcher.poll() is None:
            os.killpg(launcher.pid, signal.SIGKILL)
            launcher.wait()
        competitor.terminate()
        competitor.wait()


def assert_cpu(actual, expected, tolerance):
    assert abs(actual - expected) <= tolerance, (actual, expected, tolerance)


def adopted_child(directory):
    allocation = bytearray(2 * 1024 * 1024)
    put(directory / "adopted-ready.json", sampler_identity(os.getpid()))
    until(lambda: (directory / "release-adopted").exists(), "post-root adopted-child release")
    child = os.fork()
    if child == 0:
        work(0.025)
        os._exit(0)
    _, status, usage = os.wait4(child, 0)
    assert status == 0
    work(0.010)
    put(directory / "adopted-oracle.json", {"own_s": own(), "waited_s": cpu(usage),
                                           "allocation_bytes": len(allocation)})
    return 0


def adopted_target(directory):
    parent = os.fork()
    if parent == 0:
        child = os.fork()
        if child == 0:
            os.setsid()
            os.execv(sys.executable, [sys.executable, str(Path(__file__).resolve()),
                                     "adopted-child", "--directory", str(directory)])
        until(lambda: (directory / "release-parent").exists(), "adopted-parent release")
        os._exit(0)
    _, status, usage = os.wait4(parent, 0)
    assert status == 0
    put(directory / "adopted-parent.json", {"cpu_s": cpu(usage)})
    (directory / "root-ready").touch()
    until(lambda: (directory / "root-exit").exists(), "failing-root exit release")
    put(directory / "adopted-root.json", {"own_s": own()})
    return 2


def adopted_driver(directory, raw, linux_sandbox):
    child_command = [sys.executable, str(Path(__file__).resolve()), "adopted-child",
                     "--directory", str(directory)]
    command = [sys.executable, str(HERE / "test_launcher.py"), "--socket",
               os.environ["RESOURCE_SUPERVISOR_SOCKET"], "--",
               sys.executable, str(Path(__file__).resolve()), "adopted-target",
               "--directory", str(directory)]
    environment = os.environ.copy()
    if linux_sandbox:
        environment["RESOURCE_NAMESPACE_PREFLIGHT"] = "1"
        command = [str(linux_sandbox), "-W", str(directory), "-w", str(directory),
                   "-T", "10", "-N", "-e", "/tmp", "--", *command]
    competitor = subprocess.Popen([sys.executable, "-c", "import time; time.sleep(20)"])
    runner = subprocess.Popen(command, env=environment, start_new_session=True)
    try:
        until(lambda: (directory / "adopted-ready.json").exists(), "detached-child readiness")
        child = until(lambda: next((process for event in events(raw) if event["kind"] == "sample"
                                   for process in event["members"]
                                   if process["cmdline"] == " ".join(child_command)), None),
                      "detached child in sampled test tree")
        launcher = next(event["process"] for event in events(raw) if event["kind"] == "launcher")
        root = next(event["process"] for event in events(raw) if event["kind"] == "root")
        child_identity = [child["pid"], child["start_ticks"]]
        root_identity = [root["pid"], root["start_ticks"]]
        (directory / "release-parent").touch()
        until(lambda: any(event["kind"] == "reparented" and event["identity"] == child_identity
                          and event["new_ppid"] == launcher["pid"] for event in events(raw)),
              "detached-child adoption before root exit")
        until(lambda: (directory / "root-ready").exists(), "failing-root readiness")
        (directory / "root-exit").touch()
        root_wait = until(lambda: next((event for event in events(raw)
                                       if event["kind"] == "branch_wait"
                                       and event.get("host_identity") == root_identity), None),
                          "root terminal wait4 while adopted child lives")
        assert root_wait["exitcode"] == 2, root_wait
        until(lambda: any(event["kind"] == "sample"
                          and any([process["pid"], process["start_ticks"]] == child_identity
                                  and process["state"] != "Z"
                                  and process["ppid"] == launcher["pid"]
                                  and process["read_monotonic_ns"] > root_wait["received_monotonic_ns"]
                                  for process in event["members"]) for event in events(raw)),
              "live adopted child sampled after root terminal wait4")
        assert runner.poll() is None, "wait owner exited before its adopted child"
        assert not any(event["kind"] == "launcher_done" for event in events(raw))
        release_ns = time.monotonic_ns()
        (directory / "release-adopted").touch()
        code = runner.wait(timeout=6)
        assert code == 2, (command, code)
        put(directory / "adopted-driver.json",
            {"command": command, "root_identity": root_identity, "child_identity": child_identity,
             "launcher_identity": [launcher["pid"], launcher["start_ticks"]],
             "competitor_pid": competitor.pid, "release_adopted_ns": release_ns,
             "runner_exit_observed_ns": time.monotonic_ns(), "runner_exit": code})
        return 0
    finally:
        for name in ("release-parent", "root-exit", "release-adopted"):
            (directory / name).touch()
        if runner.poll() is None:
            try:
                runner.wait(timeout=3)
            except subprocess.TimeoutExpired:
                os.killpg(runner.pid, signal.SIGKILL)
                runner.wait()
        competitor.terminate()
        competitor.wait()


def validate_adopted_exit(directory, linux_sandbox):
    case = directory / ("root-ns" if linux_sandbox else "root-first")
    state = case / "state"
    state.mkdir(parents=True)
    raw = case / "test.jsonl"
    command = [sys.executable, str(HERE / "external_sampler.py"), "--out", str(case / "test"),
               "--interval", "0.25", "--drain-seconds", "1", "--",
               sys.executable, str(Path(__file__).resolve()), "adopted-driver",
               "--directory", str(state), "--raw", str(raw)]
    if linux_sandbox:
        command += ["--linux-sandbox", str(linux_sandbox)]
    print("ADOPTED_EXIT_COMMAND " + json.dumps(command), flush=True)
    result = subprocess.run(command, text=True, capture_output=True, timeout=20)
    print(result.stdout, end="", flush=True)
    print(result.stderr, end="", file=sys.stderr, flush=True)
    assert result.returncode == 0, (result.returncode, str(case))
    data = events(raw)
    ids = get(state / "adopted-driver.json")
    waits = [event for event in data if event["kind"] == "branch_wait"]
    assert len(waits) == 2, waits
    assert {tuple(event["host_identity"]) for event in waits} == {
        tuple(ids["root_identity"]), tuple(ids["child_identity"])}
    root_wait = next(event for event in waits if event["host_identity"] == ids["root_identity"])
    child_wait = next(event for event in waits if event["host_identity"] == ids["child_identity"])
    done = next(event for event in data if event["kind"] == "launcher_done")
    assert root_wait["exitcode"] == 2 and child_wait["exitcode"] == 0
    assert (root_wait["monotonic_ns"] < ids["release_adopted_ns"]
            < child_wait["monotonic_ns"] <= done["monotonic_ns"]
            <= ids["runner_exit_observed_ns"])
    assert done["root_exit"] == 2 and done["children_none"] and done["branch_count"] == 2
    assert all(event.get("source") != "external_wait4" for event in waits)
    launcher_event = next(event for event in data if event["kind"] == "launcher")
    assert launcher_event["sender_credentials"]["pid"] == ids["launcher_identity"][0]
    assert launcher_event["sender_credentials"]["uid"] == os.getuid()
    if linux_sandbox:
        assert launcher_event["pid_namespace"] != os.readlink("/proc/self/ns/pid")
        probe = launcher_event["socket_preflight"]
        assert probe["directory_create_errno"] == errno.EROFS and probe["directory_mount_readonly"], probe
    root_cpu = get(state / "adopted-root.json")["own_s"] + get(state / "adopted-parent.json")["cpu_s"]
    child_oracle = get(state / "adopted-oracle.json")
    child_cpu = child_oracle["own_s"] + child_oracle["waited_s"]
    assert_cpu(root_wait["user_s"] + root_wait["system_s"], root_cpu, 0.025)
    assert_cpu(child_wait["user_s"] + child_wait["system_s"], child_cpu, 0.025)
    samples = [event for event in data if event["kind"] == "sample"]
    members = {process["pid"] for event in samples for process in event["members"]}
    metadata = next(event for event in data if event["kind"] == "metadata")
    outer = next(event["process"]["pid"] for event in data if event["kind"] == "outer")
    assert not members.intersection({ids["launcher_identity"][0], ids["competitor_pid"],
                                     metadata["machine"]["supervisor_pid"], outer})
    expected_peak = max(sum(max(0, process["rss_pages"]) for process in event["members"]
                            if process["state"] != "Z") * metadata["machine"]["page_size"]
                        for event in samples)
    analyzed = subprocess.run([sys.executable, str(HERE / "analyze_external.py"), str(raw),
                               "--out", str(case / "analysis.json"), "--require-complete"],
                              text=True, capture_output=True, timeout=5)
    print(analyzed.stdout, end="", flush=True)
    print(analyzed.stderr, end="", file=sys.stderr, flush=True)
    assert analyzed.returncode == 0, (analyzed.returncode, str(case))
    analysis = get(case / "analysis.json")
    assert analysis["root_exit"] == 2 and analysis["accounting_complete"], analysis
    assert_cpu(analysis["terminal_branch_cpu_s"], root_cpu + child_cpu, 0.025)
    assert analysis["peak_summed_rss_bytes"] == expected_peak > 0
    assert data[-1]["kind"] == "summary" and data[-1]["accounting_complete"]
    print("ADOPTED_EXIT_CASE " + json.dumps({"linux_sandbox": bool(linux_sandbox),
          "root_exit": analysis["root_exit"], "branches": done["branch_count"],
          "children_none": done["children_none"], "oracle_cpu_s": root_cpu + child_cpu,
          "terminal_branch_cpu_s": analysis["terminal_branch_cpu_s"],
          "released_after_root_wait4": True, "accounting_complete": analysis["accounting_complete"]}),
          flush=True)


def validate(linux_sandbox, lifecycle_only):
    directory = Path(tempfile.mkdtemp(prefix="validation-", dir=HERE))
    print("FIXTURE_DIRECTORY=" + str(directory), flush=True)
    if lifecycle_only:
        validate_adopted_exit(directory, linux_sandbox)
        print("ADOPTED_EXIT_CHECKS_PASSED (not a registry resource result)", flush=True)
        return 0
    for mode in ("normal", "kill-root", "kill-action"):
        case = directory / mode
        case.mkdir()
        raw = case / "test.jsonl"
        command = [sys.executable, str(HERE / "external_sampler.py"), "--out", str(case / "test"),
                   "--interval", "0.25", "--drain-seconds", "1", "--",
                   sys.executable, str(Path(__file__).resolve()), "driver", "--directory", str(case),
                   "--raw", str(raw), "--mode", mode]
        result = subprocess.run(command, text=True, capture_output=True, timeout=15)
        print("COMMAND " + json.dumps(command), flush=True)
        print(result.stdout, end="")
        print(result.stderr, end="", file=sys.stderr)
        assert result.returncode == (2 if mode == "kill-action" else 0), (mode, result.returncode)
        analysis_command = [sys.executable, str(HERE / "analyze_external.py"), str(raw),
                            "--out", str(case / "analysis.json")]
        analyzed = subprocess.run(analysis_command, text=True, capture_output=True, timeout=5)
        print(analyzed.stdout, end="")
        print(analyzed.stderr, end="", file=sys.stderr)
        assert analyzed.returncode == 0
        analysis = get(case / "analysis.json")
        data = events(raw)
        ids = get(case / "driver.json")
        launcher_messages = [e for e in data
                             if e["kind"] in ("launcher", "root", "released", "launcher_done")
                             or (e["kind"] == "branch_wait" and e.get("source") != "external_wait4")]
        assert launcher_messages
        assert all(e["sender_credentials"]["pid"] == ids["launcher_pid"]
                   and e["sender_credentials"]["uid"] == os.getuid() for e in launcher_messages)
        assert next(e["process"]["pid"] for e in launcher_messages if e["kind"] == "launcher") == ids["launcher_pid"]
        samples = [e for e in data if e["kind"] == "sample"]
        member_pids = {p["pid"] for e in samples for p in e["members"]}
        assert ids["long_pid"] in member_pids
        assert ids["competitor_pid"] not in member_pids
        assert ids["launcher_pid"] not in member_pids
        metadata = next(e for e in data if e["kind"] == "metadata")
        outer_pid = next(e["process"]["pid"] for e in data if e["kind"] == "outer")
        assert metadata["machine"]["supervisor_pid"] not in member_pids
        assert outer_pid not in member_pids
        assert any(p["pid"] == ids["competitor_pid"] for e in samples for p in e["competitors"])
        assert any(e["kind"] == "reparented" and e["identity"][0] == ids["long_pid"] for e in data)
        page = next(e["machine"]["page_size"] for e in data if e["kind"] == "metadata")
        expected_peak = max(sum(max(0, p["rss_pages"]) for p in e["members"]) * page for e in samples)
        assert analysis["peak_summed_rss_bytes"] == expected_peak > 0
        assert data[-1]["kind"] == "summary"
        assert analysis["root_exit"] == (0 if mode == "normal" else -signal.SIGKILL)
        waits = [e for e in data if e["kind"] == "branch_wait"]
        branch_pids = {e["process"]["pid"] for e in waits}
        assert branch_pids == {ids["root_pid"], ids["long_pid"]}, branch_pids
        assert len(waits) == 2
        if mode == "kill-action":
            assert any(e.get("source") == "external_wait4" and e["pid"] == ids["root_pid"] for e in waits)
        else:
            root_wait = next(e for e in waits if e["pid"] == ids["root_pid"])
            root_cpu = root_wait["user_s"] + root_wait["system_s"]
            assert_cpu(root_cpu, get(case / "root-own.json")["own_s"]
                       + get(case / "short.json")["cpu_s"] + get(case / "parent.json")["cpu_s"], 0.025)
        short = get(case / "short.json")
        long = get(case / "long-oracle.json")
        expected = (get(case / "root-own.json")["own_s"] + short["cpu_s"]
                    + get(case / "parent.json")["cpu_s"] + long["own_s"] + long["hidden_s"])
        assert short["pid"] not in member_pids, "short child crossed the sample boundary; fixture is inconclusive"
        assert long["hidden_pid"] not in member_pids, "hidden child crossed the sample boundary; fixture is inconclusive"
        for phase, child in (("short", short["pid"]), ("hidden", long["hidden_pid"])):
            gate = get(case / (phase + "-pause.json"))
            assert gate["stopped_sampler"]["state"] == "T"
            assert gate["sampler"]["pid"] == metadata["machine"]["supervisor_pid"]
            assert (gate["stopped_observed_ns"] <= gate["fork_begin_ns"]
                    <= gate["reaped_ns"] <= gate["resume_requested_ns"])
            assert gate["child_wait4"]["pid"] == child
            records = [p for sample in samples for p in sample["members"] + sample["competitors"]]
            assert all(p["pid"] != child for p in records)
            assert all(not gate["stopped_observed_ns"] < p["read_monotonic_ns"] < gate["resume_requested_ns"]
                       for p in records)
            owner_pid = ids["root_pid"] if phase == "short" else ids["long_pid"]
            owner_reads = [p["read_monotonic_ns"] for sample in samples
                           for p in sample["members"] if p["pid"] == owner_pid]
            assert any(at < gate["stopped_observed_ns"] for at in owner_reads)
            assert any(at > gate["resume_requested_ns"] for at in owner_reads)
        assert metadata["interval_s"] == 0.25
        print("FIXTURE_ONLY sampler paused around fork-through-wait4; owner sampled before and after; interval remains 0.25s",
              flush=True)
        if mode != "kill-action":
            assert analysis["accounting_complete"], analysis["incomplete_reasons"]
            assert_cpu(analysis["terminal_branch_cpu_s"], expected, 0.025)
            try:
                assert_cpu(analysis["observed_own_cpu_s"], expected, 0.025)
            except AssertionError:
                print("NEGATIVE_CONTROL own-only accounting rejected", flush=True)
            else:
                raise AssertionError("own-only control failed to detect missing waited-child CPU")
        else:
            assert not analysis["accounting_complete"]
            assert analysis["incomplete_reasons"]
        print("FIXTURE_CASE " + json.dumps({"mode": mode, "oracle_cpu_s": expected,
              "terminal_branch_cpu_s": analysis["terminal_branch_cpu_s"],
              "observed_own_cpu_s": analysis["observed_own_cpu_s"],
              "accounting_complete": analysis["accounting_complete"],
              "root_exit": analysis["root_exit"], "peak_summed_rss_bytes": expected_peak}), flush=True)
        if mode == "normal":
            broken = case / "missing-root-wait.jsonl"
            broken.write_text("".join(json.dumps(e) + "\n" for e in data
                                      if not (e["kind"] == "branch_wait" and e["process"]["pid"] == ids["root_pid"])))
            control = subprocess.run([sys.executable, str(HERE / "analyze_external.py"), str(broken),
                                      "--require-complete"], text=True, capture_output=True, timeout=5)
            assert control.returncode == 2, (control.returncode, control.stdout, control.stderr)
            print("NEGATIVE_CONTROL missing root wait4 rejected with exit 2", flush=True)
    wrong = subprocess.run([sys.executable, str(HERE / "external_sampler.py"), "--out", str(directory / "wrong"),
                            "--interval", "0", "--", "/bin/true"], text=True, capture_output=True, timeout=5)
    assert wrong.returncode == 2
    assert not (directory / "wrong.jsonl").exists()
    print("WRONG_INPUT interval=0 rejected before command start", flush=True)
    validate_adopted_exit(directory, None)
    if linux_sandbox:
        validate_adopted_exit(directory, linux_sandbox)
    print("FIXTURE_CHECKS_PASSED (not a registry resource result)", flush=True)
    return 0


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("action", nargs="?", choices=("target", "driver", "adopted-target",
                                                    "adopted-child", "adopted-driver"))
    parser.add_argument("--directory", type=Path)
    parser.add_argument("--raw", type=Path)
    parser.add_argument("--mode", choices=("normal", "kill-root", "kill-action"))
    parser.add_argument("--linux-sandbox", type=Path)
    parser.add_argument("--lifecycle-only", action="store_true")
    args = parser.parse_args()
    if args.linux_sandbox:
        args.linux_sandbox = args.linux_sandbox.resolve()
    if args.action == "adopted-target":
        return adopted_target(args.directory)
    if args.action == "adopted-child":
        return adopted_child(args.directory)
    if args.action == "adopted-driver":
        return adopted_driver(args.directory, args.raw, args.linux_sandbox)
    if args.action == "target":
        return target(args.directory, args.raw)
    if args.action == "driver":
        return driver(args.directory, args.raw, args.mode)
    return validate(args.linux_sandbox, args.lifecycle_only)


if __name__ == "__main__":
    sys.exit(main())
