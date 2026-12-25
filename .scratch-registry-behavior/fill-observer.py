#!/usr/bin/env python3
import bisect
import json
import os
from pathlib import Path
import signal
import sys
import tempfile
import threading
import time


WRAPPERS = {"linux-sandbox", "process-wrapper"}
RAW_NAME = "fill-resources.raw.jsonl"
SUMMARY_NAME = "fill-resources.summary.json"
READY_NAME = "ready.json"
INTERVAL_SECONDS = 0.5


def identity(row):
    return row["pid"], row["startticks"]


def is_fill_action(argv, command_args):
    if not argv or os.path.basename(argv[0]) in WRAPPERS:
        return False
    if argv[1:] != command_args[1:]:
        return False
    executable = command_args[0]
    return argv[0] == executable or argv[0].endswith("/" + executable.lstrip("/"))


def validate_spec(spec):
    if not isinstance(spec, dict):
        raise ValueError("SPEC_JSON must contain an object")
    command = spec.get("command_args")
    if not isinstance(command, list) or len(command) != 7 or any(
            not isinstance(arg, str) or not arg or "\0" in arg for arg in command):
        raise ValueError("command_args must contain the fill executable and six nonempty positional arguments")
    if os.path.basename(command[0]) in WRAPPERS:
        raise ValueError("command_args must describe the fill executable, not its sandbox wrapper")
    if spec.get("mnemonic") != "RegistryGazelleCache":
        raise ValueError("mnemonic must be RegistryGazelleCache")
    for field in ("target_label", "source"):
        if not isinstance(spec.get(field), str) or not spec[field].strip():
            raise ValueError("%s must be a nonempty string" % field)
    reservation = spec.get("reservation")
    if not isinstance(reservation, dict) or reservation.get("cpu") != 4 or reservation.get("memory_MB") != 1478:
        raise ValueError("reservation must retain cpu=4 and memory_MB=1478 as source metadata")
    if "memory_bytes" in reservation and reservation["memory_bytes"] != 1478000000:
        raise ValueError("reservation memory_bytes must be 1478000000 when present")
    return spec


def read_stat(pid):
    text = Path("/proc/%d/stat" % pid).read_text()
    fields = text[text.rindex(")") + 2:].split()
    return dict(pid=pid, comm=text[text.index("(") + 1:text.rindex(")")],
                state=fields[0], ppid=int(fields[1]), startticks=int(fields[19]),
                utime_ticks=int(fields[11]), stime_ticks=int(fields[12]),
                cutime_ticks=int(fields[13]), cstime_ticks=int(fields[14]))


def read_memory(row, errors):
    pid = row["pid"]
    row.update(rss_bytes=None, pss_bytes=None, memory_read_start_monotonic_ns=time.monotonic_ns())
    for file, key, dest in (("status", "VmRSS:", "rss_bytes"), ("smaps_rollup", "Pss:", "pss_bytes")):
        try:
            text = Path("/proc/%d/%s" % (pid, file)).read_text()
            value = next((int(line.split()[1]) * 1024 for line in text.splitlines() if line.startswith(key)), None)
            row[dest] = value
            if value is None:
                errors.append(dict(pid=pid, startticks=row["startticks"], file=file, error="field missing"))
        except (OSError, ValueError, IndexError) as exc:
            errors.append(dict(pid=pid, startticks=row["startticks"], file=file, error=str(exc)))
    try:
        if identity(read_stat(pid)) != identity(row):
            raise ValueError("PID reused during memory read")
        row["memory_identity_recheck"] = "matched"
    except (OSError, ValueError, IndexError) as exc:
        row.update(rss_bytes=None, pss_bytes=None, memory_identity_recheck="unreadable-or-changed")
        errors.append(dict(pid=pid, startticks=row["startticks"], file="stat-recheck", error=str(exc)))
    row["memory_read_end_monotonic_ns"] = time.monotonic_ns()


def live(row):
    return row["state"] not in {"Z", "X", "x"}


def sandbox_wrapper(row):
    argv = row.get("argv", [])
    return bool(argv) and os.path.basename(argv[0]) in WRAPPERS


class Membership:
    def __init__(self, host_namespace, observer, command_args, start_boot_ticks):
        self.host_namespace, self.observer = host_namespace, observer
        self.command_args, self.start_boot_ticks = command_args, start_boot_ticks
        self.known, self.seed_ids, self.root_ids, self.wrapper_ids = set(), set(), set(), set()
        self.namespaces, self.seed_observations, self.observations = set(), {}, {}
        self.rejections = []

    def fresh(self, row):
        return row["startticks"] > self.start_boot_ticks and identity(row) != self.observer

    def child_of(self, row, parent):
        return self.fresh(row) and live(parent) and row["startticks"] >= parent["startticks"]

    def select(self, rows):
        self.namespaces, self.rejections = set(), []
        candidates = []
        for pid, row in rows.items():
            if not is_fill_action(row.get("argv", []), self.command_args):
                continue
            if not self.fresh(row) or not live(row):
                self.rejections.append(dict(identity=identity(row), reason="not-fresh-or-not-live"))
                continue
            wrappers, current, seen = [], row, {pid}
            while current["ppid"] in rows and current["ppid"] not in seen:
                parent = rows[current["ppid"]]
                if not sandbox_wrapper(parent) or not self.fresh(parent) or not self.child_of(current, parent):
                    break
                wrappers.append(parent["pid"])
                seen.add(parent["pid"])
                current = parent
            namespace = row.get("pid_namespace")
            if not wrappers and (not namespace or namespace == self.host_namespace):
                self.rejections.append(dict(identity=identity(row), reason="no-action-sandbox-or-distinct-pid-namespace"))
                continue
            key = identity(row)
            self.seed_ids.add(key)
            candidates.append((pid, wrappers))
            if key not in self.seed_observations:
                self.seed_observations[key] = dict(
                    identity=key, argv=list(row["argv"]), cwd=row.get("cwd"), exe=row.get("exe"),
                    pid_namespace=namespace, root_identity=identity(current),
                    wrapper_identities=[identity(rows[item]) for item in wrappers],
                    first_observed_monotonic_ns=row.get("stat_read_monotonic_ns"),
                )
                self.root_ids.add(identity(current))
            self.wrapper_ids.update(identity(rows[item]) for item in wrappers)
        if len(self.seed_ids) > 1:
            return {}
        selected = {}

        def include(pid, reason):
            row = rows[pid]
            if identity(row) == self.observer:
                return
            if (row.get("outer_bazel") and row.get("pid_namespace") == self.host_namespace
                    and identity(row) not in self.known and reason != "descendant"):
                return
            selected.setdefault(pid, set()).add(reason)

        for pid, row in rows.items():
            if identity(row) in self.known:
                include(pid, "retained-identity")
        for pid, wrappers in candidates:
            include(pid, "matched-fill-action")
            for wrapper in wrappers:
                include(wrapper, "matched-action-sandbox-wrapper")
        anchored = {pid for pid, row in rows.items() if identity(row) in self.wrapper_ids and live(row)}
        changed = True
        while changed:
            before = len(anchored)
            for pid, row in rows.items():
                if row["ppid"] in anchored and self.child_of(row, rows[row["ppid"]]) and live(row):
                    anchored.add(pid)
            changed = len(anchored) != before
        self.namespaces = {
            rows[pid]["pid_namespace"] for pid in anchored
            if rows[pid].get("pid_namespace") and rows[pid]["pid_namespace"] != self.host_namespace
        }
        changed = True
        while changed:
            before = len(selected)
            for pid, row in rows.items():
                if row["ppid"] in selected and self.child_of(row, rows[row["ppid"]]):
                    include(pid, "descendant")
                if self.fresh(row) and row.get("pid_namespace") in self.namespaces:
                    include(pid, "action-pid-namespace")
            changed = len(selected) != before
        self.known.update(identity(rows[pid]) for pid in selected)
        for pid in selected:
            row, key = rows[pid], identity(rows[pid])
            if key not in self.observations:
                self.observations[key] = dict(identity=key, argv=list(row.get("argv", [])),
                    cwd=row.get("cwd"), exe=row.get("exe"),
                    first_observed_monotonic_ns=row.get("stat_read_monotonic_ns"))
            self.observations[key]["last_observed_monotonic_ns"] = row.get("stat_read_monotonic_ns")
        return {pid: sorted(reasons) for pid, reasons in selected.items()}

    def stop_snapshot(self, rows, errors):
        unreadable_pids = {item["pid"] for item in errors if "pid" in item and item.get("file") in {"stat", "stat-recheck"}}
        records, live_ids, unreadable = [], set(), set()
        for key in sorted(self.known | self.seed_ids | self.root_ids | self.wrapper_ids):
            row = rows.get(key[0])
            if row is not None and identity(row) != key:
                observation = "pid-reused"
            elif row is not None and row.get("memory_identity_recheck") == "unreadable-or-changed":
                observation = "unreadable"
                unreadable.add(key)
            elif row is not None:
                observation = "live" if live(row) else "nonrunning-state-observed"
                if live(row):
                    live_ids.add(key)
            elif key[0] in unreadable_pids:
                observation = "unreadable"
                unreadable.add(key)
            else:
                observation = "not-observed"
            records.append(dict(identity=key, observation=observation,
                state=row.get("state") if row is not None and identity(row) == key else None,
                terminal_exit_status=None, **{
                    name: key in identities for name, identities in (
                        ("is_seed", self.seed_ids), ("is_root", self.root_ids), ("is_wrapper", self.wrapper_ids))
                }))
        return dict(status="incomplete" if live_ids or unreadable else "no-live-tracked-identity-observed",
                    identities=records, live_member_identities=sorted(live_ids),
                    live_seed_identities=sorted(live_ids & self.seed_ids),
                    live_root_identities=sorted(live_ids & self.root_ids),
                    live_wrapper_identities=sorted(live_ids & self.wrapper_ids),
                    unreadable_identities=sorted(unreadable), terminal_exits_observed=False)


class Accounting:
    def __init__(self, tick):
        self.tick, self.own, self.inclusive, self.roots = tick, {}, {}, {}
        self.samples = []
        self.memory = {kind: dict(sampled_peak_bytes=None, complete_member_sampled_peak_bytes=None,
            complete_samples=0, partial_samples=0, observed_member_reads=0, missing_member_reads=0)
            for kind in ("rss", "pss")}

    def add(self, rows, selected, seeds, timestamp):
        for pid in selected:
            row, key = rows[pid], identity(rows[pid])
            own = row["utime_ticks"] + row["stime_ticks"]
            inclusive = own + row["cutime_ticks"] + row["cstime_ticks"]
            self.own[key] = max(self.own.get(key, 0), own)
            self.inclusive[key] = max(self.inclusive.get(key, 0), inclusive)
            if key in seeds:
                self.roots[key] = max(self.roots.get(key, 0), inclusive)
        sample = dict(monotonic_ns=timestamp, members=len(selected),
                      own_highwater_ticks=sum(self.own.values()),
                      inclusive_overlapping_highwater_ticks=sum(self.inclusive.values()),
                      action_seed_inclusive_highwater_ticks=sum(self.roots.values()))
        for kind, summary in self.memory.items():
            values = [rows[pid].get(kind + "_bytes") for pid in selected]
            present = [value for value in values if value is not None]
            total = sum(present) if present else None
            sample[kind + "_observed_bytes"] = total
            sample[kind + "_missing_members"] = len(values) - len(present)
            summary["observed_member_reads"] += len(present)
            summary["missing_member_reads"] += len(values) - len(present)
            if values:
                complete = len(values) == len(present)
                summary["complete_samples" if complete else "partial_samples"] += 1
                if complete:
                    peak = summary["complete_member_sampled_peak_bytes"]
                    summary["complete_member_sampled_peak_bytes"] = max(peak if peak is not None else total, total)
            if total is not None:
                peak = summary["sampled_peak_bytes"]
                summary["sampled_peak_bytes"] = max(peak if peak is not None else total, total)
        self.samples.append(sample)
        return sample

    def summary(self, seeds, scope_at_stop=None):
        windows = []
        active = [row for row in self.samples if row["members"]]
        times = [row["monotonic_ns"] for row in active]
        for end, row in enumerate(active):
            start_ns = row["monotonic_ns"] - 8000000000
            left = bisect.bisect_right(times, start_ns) - 1
            if left < 0 or left >= end:
                continue
            right = left if times[left] == start_ns else left + 1
            fraction = 0 if left == right else (start_ns - times[left]) / (times[right] - times[left])
            estimates = {}
            for key in ("own_highwater_ticks", "inclusive_overlapping_highwater_ticks", "action_seed_inclusive_highwater_ticks"):
                baseline = active[left][key] + fraction * (active[right][key] - active[left][key])
                estimates[key.removesuffix("_ticks") + "_cpus_estimate"] = (row[key] - baseline) / self.tick / 8
            windows.append(dict(start_monotonic_ns=start_ns, end_monotonic_ns=times[end],
                                start_bracket_ns=[times[left], times[right]], **estimates))
        failures, incomplete = [], []
        if len(seeds) != 1:
            failures.append("expected one fresh exact-argv RegistryGazelleCache seed with sandbox or distinct PID namespace; observed %d" % len(seeds))
        if not self.memory["rss"]["sampled_peak_bytes"]:
            failures.append("no positive action RSS observation")
        if scope_at_stop is None:
            incomplete.append("no stop-time process scan")
        elif scope_at_stop["status"] == "incomplete":
            incomplete.append("tracked action seed, wrapper or descendant remains live or unreadable at stop")
        memory = {}
        for kind, values in self.memory.items():
            peak = values["sampled_peak_bytes"]
            memory[kind] = dict(values,
                read_status="unavailable" if peak is None else "partial" if values["partial_samples"] else "complete-for-sampled-members",
                sampled_peak_MiB=None if peak is None else peak / 1048576,
                sampled_peak_MB=None if peak is None else peak / 1000000)
        return dict(status="failed" if failures else "incomplete" if incomplete else "scope-qualified-sampled-observation",
                    failures=failures, incomplete_reasons=incomplete, scope_at_stop=scope_at_stop,
                    seed_identities=sorted(seeds), sampled_identities=len(self.own), active_samples=len(active),
                    memory=memory, cpu=dict(own_highwater_seconds_lower_bound=sum(self.own.values()) / self.tick,
                        inclusive_overlapping_highwater_seconds_estimate=sum(self.inclusive.values()) / self.tick,
                        action_seed_inclusive_highwater_seconds_estimate=sum(self.roots.values()) / self.tick,
                        final_accounted_seconds=None, terminal_accounting_complete=False,
                        eight_second_windows=dict(duration_seconds=8, count=len(windows),
                            peak_by_metric={key: max(windows, key=lambda row: row[key])
                                for key in windows[0] if key.endswith("_cpus_estimate")} if windows else {})),
                    qualifications=[
                        "Own CPU sums per-(pid,startticks) sampled own-time highwaters; it is a lifetime lower bound, not terminal accounting.",
                        "Waited-child inclusive highwaters overlap across identities; inclusive and action-seed inclusive estimates are separate and never added to own CPU.",
                        "Short-lived children, final-exit increments and work not waited before root disappearance can be absent. Final CPU stays null.",
                        "Eight-second CPU windows use scan midpoints and linear interpolation, not terminal timestamps or a hard CPU peak bound.",
                        "RSS/PSS sum readable members during non-atomic scans. Missing reads stay explicit; sampled peaks are not complete-run upper bounds.",
                        "Namespace-only admission requires a currently live, identity-proven action sandbox wrapper and its current ancestry closure. Historical namespaces never admit new identities.",
                        "Known identities survive reparenting; PID reuse does not inherit membership. No observed disappearance supplies an exit status.",
                        "Host outer Bazel, the observer and unproven competing actions are excluded. Source reservation remains metadata only: 4 CPUs and 1478 decimal MB.",
                        "Local scope qualification still requires the parent's exact aquery, BEP and profile correlation before use as first-fill evidence.",
                    ])


def observer_context():
    tick = os.sysconf("SC_CLK_TCK")
    return dict(observer_start_monotonic_ns=time.monotonic_ns(),
                observer_start_boot_ticks=time.clock_gettime(time.CLOCK_BOOTTIME) * tick,
                observer_identity=identity(read_stat(os.getpid())),
                host_pid_namespace=os.readlink("/proc/self/ns/pid"), clock_ticks_per_second=tick,
                runner_cpu_count=os.cpu_count(), runner_cpu_affinity=sorted(os.sched_getaffinity(0)))


def scan_processes(command_args, host_namespace):
    rows, errors = {}, []
    for entry in Path("/proc").iterdir():
        if not entry.name.isdigit():
            continue
        pid = int(entry.name)
        try:
            row = read_stat(pid)
            row["stat_read_monotonic_ns"] = time.monotonic_ns()
        except (OSError, ValueError, IndexError) as exc:
            errors.append(dict(pid=pid, file="stat", error=str(exc)))
            continue
        for file in ("cmdline", "ns/pid"):
            try:
                if file == "cmdline":
                    row["argv"] = [arg.decode(errors="surrogateescape") for arg in (entry / file).read_bytes().rstrip(b"\0").split(b"\0")]
                    if row["argv"] == [""]:
                        row["argv"] = []
                    row["argv0"] = row["argv"][0] if row["argv"] else None
                else:
                    row["pid_namespace"] = os.readlink(entry / file)
            except OSError as exc:
                errors.append(dict(pid=pid, startticks=row["startticks"], file=file, error=str(exc)))
        row["outer_bazel"] = row.get("pid_namespace") == host_namespace and (
            row["comm"].startswith("bazel") or (row.get("argv0") or "").startswith("bazel(")
            or os.path.basename(row.get("argv0") or "") in {"bazel", "bazelisk"})
        if is_fill_action(row.get("argv", []), command_args) or sandbox_wrapper(row):
            for link in ("cwd", "exe"):
                try:
                    row[link] = os.readlink(entry / link)
                except OSError as exc:
                    errors.append(dict(pid=pid, startticks=row["startticks"], file=link, error=str(exc)))
        try:
            if identity(read_stat(pid)) != identity(row):
                raise ValueError("PID reused during process scan")
        except (OSError, ValueError, IndexError) as exc:
            errors.append(dict(pid=pid, startticks=row["startticks"], file="stat-recheck", error=str(exc)))
            continue
        rows[pid] = row
    return rows, errors


def write_json_once(path, value):
    path = Path(path)
    temporary = None
    try:
        with tempfile.NamedTemporaryFile(mode="w", dir=path.parent, prefix="." + path.name + ".", delete=False) as stream:
            temporary = Path(stream.name)
            json.dump(value, stream, indent=2)
            stream.write("\n")
            stream.flush()
            os.fsync(stream.fileno())
        os.link(temporary, path)
    finally:
        if temporary is not None:
            temporary.unlink()


def observe(spec, destination):
    spec = validate_spec(spec)
    destination = Path(destination)
    for name in (RAW_NAME, READY_NAME, SUMMARY_NAME):
        path = destination / name
        if path.exists() or path.is_symlink():
            raise FileExistsError("refusing to replace observer artifact: %s" % path)
    destination.mkdir(parents=True, exist_ok=True)
    context = observer_context()
    stop = threading.Event()
    stop_request = {}

    def request_stop(sig, _frame):
        if not stop_request:
            stop_request.update(signal=signal.Signals(sig).name, monotonic_ns=time.monotonic_ns())
        stop.set()

    for sig in (signal.SIGTERM, signal.SIGINT):
        signal.signal(sig, request_stop)
    scope = Membership(context["host_pid_namespace"], tuple(context["observer_identity"]),
                       spec["command_args"], context["observer_start_boot_ticks"])
    account = Accounting(context["clock_ticks_per_second"])
    method = dict(type="method", schema_version=1, nominal_interval_seconds=INTERVAL_SECONDS,
                  spec=spec, reservation=spec["reservation"], **context,
                  accounting="passive-action-scoped-sampling; terminal CPU unavailable",
                  freshness="seed and new wrappers/members must start strictly after observer_start_boot_ticks",
                  execution_commit=os.environ.get("GITHUB_SHA"), github_run_id=os.environ.get("GITHUB_RUN_ID"),
                  github_run_attempt=os.environ.get("GITHUB_RUN_ATTEMPT"))
    raw_path = destination / RAW_NAME
    final_scope, runtime_error = None, None
    read_errors = {}
    with raw_path.open("x", buffering=1) as raw:
        raw.write(json.dumps(method) + "\n")
        raw.flush()
        write_json_once(destination / READY_NAME, dict(status="ready", observer_pid=context["observer_identity"][0],
            observer_identity=context["observer_identity"], raw_jsonl=RAW_NAME,
            ready_monotonic_ns=time.monotonic_ns()))
        try:
            while True:
                stop_sample = stop.is_set()
                begin, wall = time.monotonic_ns(), time.time_ns()
                rows, errors = scan_processes(spec["command_args"], context["host_pid_namespace"])
                selected = scope.select(rows)
                for pid, row in rows.items():
                    row["role"] = ("action" if pid in selected else "observer" if identity(row) == scope.observer
                                   else "host-bazel-candidate" if row.get("outer_bazel") else "runner-other")
                    if pid in selected:
                        row["membership_reasons"] = selected[pid]
                        for link in ("cwd", "exe"):
                            if link not in row:
                                try:
                                    row[link] = os.readlink("/proc/%d/%s" % (pid, link))
                                except OSError as exc:
                                    errors.append(dict(pid=pid, startticks=row["startticks"], file=link, error=str(exc)))
                        record = scope.observations[identity(row)]
                        for link in ("cwd", "exe"):
                            if record.get(link) is None:
                                record[link] = row.get(link)
                        read_memory(row, errors)
                    parent = rows.get(row["ppid"])
                    row["parent_identity"] = identity(parent) if parent else None
                end = time.monotonic_ns()
                aggregate = account.add(rows, selected, scope.seed_ids, (begin + end) // 2)
                if stop_sample:
                    final_scope = scope.stop_snapshot(rows, errors)
                for error in errors:
                    file = error["file"]
                    read_errors[file] = read_errors.get(file, 0) + 1
                processes = [row if pid in selected or identity(row) in scope.seed_ids else
                             {key: value for key, value in row.items() if key != "argv"}
                             for pid, row in rows.items()]
                raw.write(json.dumps(dict(type="sample", wall_time_ns=wall, stop_sample=stop_sample,
                    scan_start_monotonic_ns=begin, scan_end_monotonic_ns=end, scan_duration_ns=end - begin,
                    aggregate=aggregate, current_action_pid_namespaces=sorted(scope.namespaces),
                    rejected_seed_candidates=scope.rejections,
                    missing_tracked_identities=sorted(scope.known - {identity(row) for row in rows.values()}),
                    scope_at_stop=final_scope if stop_sample else None, errors=errors, processes=processes)) + "\n")
                if stop_sample:
                    break
                if stop.is_set():
                    continue
                stop.wait(max(0, INTERVAL_SECONDS - (time.monotonic_ns() - begin) / 1e9))
        except Exception as exc:
            runtime_error = dict(exception_type=type(exc).__name__, error=str(exc))
            raw.write(json.dumps(dict(type="observer-error", **runtime_error)) + "\n")
    summary = account.summary(scope.seed_ids, final_scope)
    if runtime_error is not None:
        summary["status"] = "failed"
        summary["failures"].append("observer sampling failed: %s: %s" % (runtime_error["exception_type"], runtime_error["error"]))
    summary.update(method=method, raw_jsonl=RAW_NAME, scan_count=len(account.samples),
        source=spec["source"], target_label=spec["target_label"], mnemonic=spec["mnemonic"],
        root_identities=sorted(scope.root_ids), wrapper_identities=sorted(scope.wrapper_ids),
        seed_observations=[scope.seed_observations[key] for key in sorted(scope.seed_observations)],
        identity_observations=[scope.observations[key] for key in sorted(scope.observations)],
        stop_signal=stop_request.get("signal"), stop_requested_monotonic_ns=stop_request.get("monotonic_ns"),
        runtime_error=runtime_error, read_error_counts_by_file=read_errors,
        maximum_sample_gap_seconds=max(
            ((b["monotonic_ns"] - a["monotonic_ns"]) / 1e9 for a, b in zip(account.samples, account.samples[1:])), default=None),
        external_correlation=dict(status="required-not-performed",
            required="parent must bind the exact seed argv and source to one executed first-fill aquery/BEP/profile action; cached, missing or multiple actions do not qualify"))
    write_json_once(destination / SUMMARY_NAME, summary)
    print(json.dumps(summary, indent=2), flush=True)
    return 0 if summary["status"] == "scope-qualified-sampled-observation" else 1


def main(argv=None):
    argv = sys.argv[1:] if argv is None else argv
    if len(argv) != 3 or argv[0] != "observe":
        print("usage: python3 fill-observer.py observe SPEC_JSON OUTPUT_DIR", file=sys.stderr)
        return 2
    try:
        spec = validate_spec(json.loads(Path(argv[1]).read_text()))
        return observe(spec, argv[2])
    except (OSError, ValueError, TypeError, KeyError) as exc:
        print("fill-observer: %s" % exc, file=sys.stderr)
        return 2


if __name__ == "__main__":
    sys.exit(main())
