#!/usr/bin/env python3
"""Deal internal/daemon's top-level tests into test_groups.bzl's groups, as its header says.

  packages/daemon/internal/daemon/deal_test_groups.py \
    --run <run id>=<test.log> [--run <run id>=<test.log> ...] [--groups 3] \
    [--override <Test>=<slot seconds>[:<chain seconds>] ...]

Each --run names one CI run and the test.log of one of the package's dealt race targets in it:
daemon_test or a daemon_group<N>_test from 3 on (the bazel-bep-test-x86_64-<leg> artifact's
ordinary/testlogs/packages/daemon/internal/daemon/<target>/test.log). Give every dealt target's
log of a run, so each of their tests has a time. A test's time is its mean over the logs
that hold it. An --override gives the time of a test a change cut after those runs, and must name a
test the logs hold: its slot seconds, and the seconds it holds its target open where that is less
(a test whose parallel subtests run beside each other).

It rewrites GROUPS[2:] of test_groups.bzl beside this file: --groups dealt groups, each a
shared go_test_part of BUILD.bazel (daemon_group3_test, daemon_group4_test, ...), and the last list, the
tests daemon_test keeps: every test the package declares that no other list names, those no log
holds included. GROUPS[0] and GROUPS[1], the fixed groups, stay as the file holds them:
daemon_group1_test carries daemon_test's slow tag and daemon_group2_test does not, so a test moved
between them changes which runs, pull request or merge group, run it. Every other list stays as it
is. Every target runs four tests at a time (TestMain's daemonTestParallelism), so a parallel test
weighs a quarter of its slot seconds. It prints each group's modelled time, its longest test, and
the size of daemon_test's -test.skip, which Linux refuses past 131,072 bytes.
"""

import argparse
import re
import subprocess
from pathlib import Path

HERE = Path(__file__).resolve().parent
ARG_MAX = 131072
TS = re.compile(r"^\d{4}-\d\d-\d\dT[\d:.]+Z ?")
PAUSE = re.compile(r"^=== PAUSE (\S+)$")
RESULT = re.compile(r"^\s*--- (?:PASS|FAIL|SKIP): (\S+) \(([\d.]+)s\)")
LIST = re.compile(r"^(\w+) = \[\n(.*?)^\]\n", re.DOTALL | re.MULTILINE)
NAME = re.compile(r'"(Test\w+)"')
DECLARED = re.compile(r"^func (Test\w+)\(\w+ \*testing\.T\)", re.MULTILINE)


def run_times(path):
    """Each top-level test's slot time in one test.log, the time it holds the target open, and the
    tests that run in parallel. A test with parallel subtests holds slots for the sum of its
    outermost parallel subtests' own times, since Go stops a test's clock when its function returns
    and its parallel subtests then wait for a slot, and holds the target open for the longest of
    them; any other test holds one slot, or the target, for its own time."""
    paused, elapsed = set(), {}
    for line in Path(path).read_text(encoding="utf-8", errors="replace").splitlines():
        line = TS.sub("", line).replace("\x16", "")
        if match := PAUSE.match(line):
            paused.add(match.group(1))
        elif match := RESULT.match(line):
            name, secs = match.group(1), float(match.group(2))
            elapsed[name] = max(elapsed.get(name, 0.0), secs)
    slot, held, longest = {}, {}, {}
    for name, secs in elapsed.items():
        parts = name.split("/")
        slot[parts[0]] = max(slot.get(parts[0], 0.0), secs)
        if len(parts) < 2 or name not in paused:
            continue
        if any("/".join(parts[:depth]) in paused for depth in range(2, len(parts))):
            continue
        held[parts[0]] = held.get(parts[0], 0.0) + secs
        longest[parts[0]] = max(longest.get(parts[0], 0.0), secs)
    chain = {name: longest.get(name, secs) for name, secs in slot.items()}
    slot.update(held)
    return slot, {name for name in slot if name in paused or name in held}, chain


def read_times(arguments):
    """The mean slot seconds, the longest chain and the parallel tests over `<run>=<test.log>`
    arguments."""
    totals, counts, chains, parallel = {}, {}, {}, set()
    for argument in arguments:
        run, log = argument.split("=", 1)
        slot, marked, chain = run_times(log)
        if not slot:
            raise SystemExit(f"run {run}: {log} holds no top-level test result")
        parallel |= marked
        for name, secs in slot.items():
            totals[name] = totals.get(name, 0.0) + secs
            counts[name] = counts.get(name, 0) + 1
            chains[name] = max(chains.get(name, 0.0), chain[name])
    return {name: totals[name] / counts[name] for name in totals}, chains, parallel


def deal(names, weight, heads, remainder):
    """Heaviest first: each test to the least-loaded of the first heads groups, and, with a
    remainder, to the last group instead once that head would pass an equal share of the whole."""
    groups = heads + (1 if remainder else 0)
    share = sum(weight(name) for name in names) / groups
    dealt = [[] for _ in range(groups)]
    load = [0.0] * groups
    for name in sorted(names, key=lambda n: (-weight(n), n)):
        group = min(range(heads), key=lambda g: (load[g], g))
        if remainder and load[group] + weight(name) > share:
            group = heads
        dealt[group].append(name)
        load[group] += weight(name)
    return dealt, load


def declared_tests():
    """Every top-level test this directory's test files declare in a default build of the host
    (go list's TestGoFiles and XTestGoFiles: a file of a build tag such as e2e is left out), which
    is the set the race targets run between them."""
    listed = subprocess.run(
        [
            "go",
            "list",
            "-f",
            '{{join .TestGoFiles "\\n"}}\n{{join .XTestGoFiles "\\n"}}',
            ".",
        ],
        cwd=HERE,
        capture_output=True,
        text=True,
        check=True,
    ).stdout.split()
    declared = set()
    for file in listed:
        declared |= set(DECLARED.findall((HERE / file).read_text()))
    if not declared:
        raise SystemExit(f"go list names no test file of {HERE} that declares a test")
    return declared


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--run", action="append", required=True)
    parser.add_argument("--groups", type=int, default=3)
    parser.add_argument("--override", action="append", default=[])
    args = parser.parse_args()

    path = HERE / "test_groups.bzl"
    text = path.read_text()
    groups_at = text.index("GROUPS = [\n")
    groups_end = text.index("\n]\n", groups_at) + 3
    blocks = re.findall(
        r"    \[\n(.*?)    \],\n", text[groups_at:groups_end], re.DOTALL
    )
    fixed = [NAME.findall(block) for block in blocks[:2]]
    lists = {name: NAME.findall(body) for name, body in LIST.findall(text[groups_end:])}
    apart = {name for group in fixed for name in group}
    for listed in lists.values():
        apart |= set(listed)
    declared = declared_tests()
    # STEP_MODELS_CHAIN names e2e tests, which a default build does not declare.
    default_build = {name for group in fixed for name in group}
    default_build |= set(lists["PLUGIN_PACK"] + lists["KEPT_PROPERTY"] + lists["NATS_GRANT_SERVERS"])
    unknown = sorted(default_build - declared)
    if unknown:
        raise SystemExit(
            f"test_groups.bzl names {', '.join(unknown[:5])} ({len(unknown)} in all), which no test file declares"
        )
    reports = []
    seconds, chains, parallel = read_times(args.run)
    for override in args.override:
        name, value = override.split("=", 1)
        if name not in seconds:
            raise SystemExit(f"--override {name}: no run holds that test")
        slot, _, chain = value.partition(":")
        seconds[name] = float(slot)
        chains[name] = min(chains[name], float(chain) if chain else float(slot))
    names = sorted(name for name in seconds if name not in apart and name in declared)
    dealt, load = deal(
        names,
        lambda n: seconds[n] / 4 if n in parallel else seconds[n],
        args.groups,
        True,
    )
    reports += [
        (
            "daemon_test" if at == args.groups else f"daemon_group{at + 3}_test",
            group,
            load[at],
            chains,
        )
        for at, group in enumerate(dealt)
    ]
    # A declared test no log holds (added since those runs) runs in daemon_test, so its list names it.
    dealt[-1] += sorted(declared - apart - set(names))

    def block(group):
        return (
            "    [\n"
            + "".join(f'        "{name}",\n' for name in sorted(group))
            + "    ],\n"
        )

    text = (
        text[:groups_at]
        + "GROUPS = [\n"
        + "".join(block(g) for g in fixed + dealt)
        + "]\n"
        + text[groups_end:]
    )
    # daemon_test's -test.skip (BUILD.bazel): every group but its own, and the parts apart. Linux
    # refuses one argument past ARG_MAX bytes, so a deal whose skip would pass it writes nothing.
    skip = (
        [name for group in fixed + dealt[:-1] for name in group]
        + lists["PLUGIN_PACK"]
        + lists["KEPT_PROPERTY"]
        + lists["NATS_GRANT_SERVERS"]
    )
    skip_bytes = len("^(" + "|".join(skip) + ")$")
    if skip_bytes >= ARG_MAX:
        raise SystemExit(
            f"daemon_test's -test.skip would be {skip_bytes} bytes, past Linux's {ARG_MAX} for one argument: deal fewer groups"
        )
    path.write_text(text)
    for target, group, modelled, chain in reports:
        longest = max(group, key=lambda n: chain.get(n, 0.0))
        print(
            f"{target}: {len(group)} tests, {modelled:.0f} s modelled, longest {longest} {chain.get(longest, 0.0):.0f} s"
        )
    print(
        f"daemon_test's -test.skip: {len(skip)} names, {skip_bytes} bytes of {ARG_MAX}"
    )


if __name__ == "__main__":
    main()
