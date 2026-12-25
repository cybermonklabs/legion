#!/usr/bin/env python3
import argparse
import bisect
import gzip
import hashlib
import json
import math
from pathlib import Path
import sys


def ident(process):
    return (process["pid"], process["start_ticks"])


def interpolate(times, values, at):
    index = bisect.bisect_left(times, at)
    if index == 0:
        return values[0]
    if index == len(times):
        return values[-1]
    left, right = times[index - 1], times[index]
    weight = (at - left) / (right - left)
    return values[index - 1] * (1 - weight) + values[index] * weight


def windows(times, values, aligned):
    if not times or times[-1] - times[0] < 8:
        return dict(max=None, windows=[])
    if aligned:
        ends = [float(value) for value in range(8, math.floor(times[-1]) + 1, 2)
                if value - 8 >= times[0]]
    else:
        ends = sorted({value for value in times if value >= times[0] + 8}
                      | {value + 8 for value in times if value + 8 <= times[-1]})
    rows = []
    for end in ends:
        start = end - 8
        first = interpolate(times, values, start)
        last = interpolate(times, values, end)
        brackets = []
        for at in (start, end):
            index = bisect.bisect_left(times, at)
            low = max(0, index - 1)
            high = min(len(times) - 1, index)
            brackets.append(dict(time_s=at, lower_time_s=times[low], upper_time_s=times[high],
                                 lower_cpu_s=values[low], upper_cpu_s=values[high]))
        rows.append(dict(start_s=start, end_s=end, cpu_s=last-first, cores=(last-first)/8,
                         sampling_boundary_brackets=brackets))
    return dict(max=max(rows, key=lambda row: row["cores"]) if rows else None, windows=rows)


def analyze(path):
    opener = gzip.open if path.suffix == ".gz" else open
    with opener(path, "rt") as stream:
        events = [json.loads(line) for line in stream]
    metadata = next(e for e in events if e["kind"] == "metadata")
    summary = next((e for e in reversed(events) if e["kind"] == "summary"), None)
    root_event = next((e for e in events if e["kind"] == "root"), None)
    root = root_event["process"] if root_event else None
    done = next((e for e in events if e["kind"] == "launcher_done"), None)
    samples = [e for e in events if e["kind"] == "sample"]
    waits = [e for e in events if e["kind"] == "branch_wait"]
    hz = metadata["machine"]["hz"]
    page = metadata["machine"]["page_size"]
    reasons = [e["reason"] for e in events if e["kind"] == "accounting_gap"]
    if summary is None or events[-1]["kind"] != "summary":
        reasons.append("final external summary is missing")
    if not root:
        reasons.append("root registration is missing")
    if done is None:
        reasons.append("launcher terminal reconciliation is missing")
    elif not done["children_none"]:
        reasons.append("launcher reported outstanding descendants")
    if not samples:
        reasons.append("no process samples")
    branches = set()
    total = 0.0
    terminal_root = None
    for event in waits:
        process = event.get("process")
        if process is None:
            reasons.append("wait4 record lacks a PID/start_ticks identity")
        else:
            host_identity = event.get("host_identity")
            if host_identity is not None:
                key = ("host", *host_identity)
            elif event.get("source") == "external_wait4":
                key = ("host", *ident(process))
            else:
                key = ("namespace", event.get("pid_namespace"), *ident(process))
            if key in branches:
                reasons.append("duplicate terminal branch " + str(key))
                continue
            branches.add(key)
            if root and (host_identity == list(ident(root))
                         or (event.get("source") == "external_wait4" and ident(process) == ident(root))):
                terminal_root = event
        total += event["user_s"] + event["system_s"]
    if terminal_root is None:
        reasons.append("root terminal wait4 is missing")
    if done:
        sent = [e for e in waits if e.get("source") != "external_wait4"]
        sent_total = sum(e["user_s"] + e["system_s"] for e in sent)
        if len(sent) != done["branch_count"] or abs(sent_total - done["branch_cpu_s"]) > 1e-8:
            reasons.append("raw wait4 ledger does not reconcile with launcher terminal counters")
    if summary:
        if summary["outer_exit"] is None:
            reasons.append("outer command exit is missing")
        if summary["remaining_live"]:
            reasons.append("known test descendants remain live")
    if done and terminal_root is not None and done["root_exit"] != terminal_root["exitcode"]:
        reasons.append("launcher root exit disagrees with terminal wait4")
    own = {}
    identities = {}
    competitors = {}
    times = [0.0]
    own_series = [0.0]
    hierarchy = [0.0]
    rss_values = []
    branch_so_far = 0.0
    start_ns = metadata.get("start_monotonic_ns", metadata["monotonic_ns"])
    series = []
    for event in events:
        if event["kind"] == "branch_wait":
            branch_so_far += event["user_s"] + event["system_s"]
        if event["kind"] != "sample":
            continue
        elapsed = event["elapsed_ns"] / 1e9
        inclusive = 0
        for process in event["members"]:
            key = ident(process)
            own[key] = max(own.get(key, 0), process["utime_ticks"] + process["stime_ticks"])
            inclusive += (process["utime_ticks"] + process["stime_ticks"]
                          + process["cutime_ticks"] + process["cstime_ticks"])
            name = str(key[0]) + ":" + str(key[1])
            entry = identities.setdefault(name, dict(first_s=elapsed, ppids=[], commands=[]))
            entry["last_s"] = elapsed
            if process["ppid"] not in entry["ppids"]:
                entry["ppids"].append(process["ppid"])
            if process["cmdline"] not in entry["commands"]:
                entry["commands"].append(process["cmdline"])
        for process in event["competitors"]:
            key = ident(process)
            ticks = process["utime_ticks"] + process["stime_ticks"]
            entry = competitors.setdefault(key, dict(first_ticks=ticks, last_ticks=ticks,
                                                     cmdline=process["cmdline"], pid=key[0], start_ticks=key[1]))
            entry["last_ticks"] = max(entry["last_ticks"], ticks)
        rss = sum(max(0, p["rss_pages"]) for p in event["members"] if p["state"] != "Z") * page
        assert rss == event["rss_bytes"], "raw RSS sum disagrees with sampler"
        own_cpu = sum(own.values()) / hz
        hierarchical_cpu = inclusive / hz + branch_so_far
        times.append(elapsed)
        own_series.append(own_cpu)
        hierarchy.append(hierarchical_cpu)
        rss_values.append(rss)
        series.append(dict(elapsed_s=elapsed, own_cpu_s=own_cpu,
                           hierarchy_observation_cpu_s=hierarchical_cpu, rss_bytes=rss))
    complete = not reasons
    if complete and summary:
        final_time = (summary["monotonic_ns"] - start_ns) / 1e9
        if final_time > times[-1]:
            times.append(final_time)
            own_series.append(own_series[-1])
            hierarchy.append(total)
    competitors_list = [dict(pid=value["pid"], start_ticks=value["start_ticks"],
                             observed_cpu_s=(value["last_ticks"] - value["first_ticks"])/hz,
                             cmdline=value["cmdline"]) for value in competitors.values()
                        if value["last_ticks"] > value["first_ticks"]]
    return dict(file=str(path), sha256=hashlib.sha256(path.read_bytes()).hexdigest(),
                accounting_complete=complete, incomplete_reasons=list(dict.fromkeys(reasons)),
                root_exit=terminal_root["exitcode"] if terminal_root else None,
                terminal_branch_cpu_s=total, observed_own_cpu_s=sum(own.values())/hz,
                waited_cpu_missing_from_own_series_s=total-sum(own.values())/hz,
                peak_summed_rss_bytes=max(rss_values, default=0), machine=metadata["machine"],
                sample_count=len(samples),
                max_sample_gap_s=max((b["elapsed_ns"]-a["elapsed_ns"])/1e9
                                     for a, b in zip(samples, samples[1:])) if len(samples) > 1 else None,
                max_scan_duration_s=max(((e["scan_end_ns"]-e["scan_start_ns"])/1e9
                                         for e in samples), default=None),
                windows=dict(own_sliding=windows(times, own_series, False),
                             hierarchy_sliding=windows(times, hierarchy, False),
                             hierarchy_aligned2s=windows(times, hierarchy, True)),
                hierarchy_decreases=[dict(time_s=times[i], delta_cpu_s=after-before)
                                     for i, (before, after) in enumerate(zip(hierarchy, hierarchy[1:]), 1)
                                     if after < before],
                identities=identities, competing_observed_cpu=competitors_list, series=series,
                window_qualification="estimates only: waited work is attributed at observation; nonatomic snapshots can duplicate or miss CPU during hierarchy transfers; boundary brackets describe samples, not rigorous CPU bounds",
                terminal_qualification="sum of disjoint wait4 branches, including already-waited descendants; complete only with reconciled records and ordinary target wait semantics, not explicit SIGCHLD ignore or SA_NOCLDWAIT",
                memory_qualification="sampled peak of sum live test-member RSS; shared pages counted per process, not PSS; launcher, supervisor and outer Bazel excluded; intersample peaks can be missed",
                resource_verdict="UNVERIFIED; a complete successful qualified GitHub test and review are still required")


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("raw", type=Path)
    parser.add_argument("--out", type=Path)
    parser.add_argument("--require-complete", action="store_true")
    args = parser.parse_args()
    result = analyze(args.raw)
    if args.out:
        args.out.write_text(json.dumps(result, indent=2) + "\n")
    compact = {key: value for key, value in result.items()
               if key not in ("windows", "identities", "series", "competing_observed_cpu")}
    compact["busiest_8s_estimates"] = {key: value["max"] for key, value in result["windows"].items()}
    print("EXTERNAL_ANALYSIS " + json.dumps(compact), flush=True)
    return 2 if args.require_complete and not result["accounting_complete"] else 0


if __name__ == "__main__":
    sys.exit(main())
