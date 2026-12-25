"""Generate case registrations and the seed from a pinned Bazel query and qualified reports."""

import argparse
import collections
import concurrent.futures
import json
import math
import os
import re
import shlex
import subprocess
import sys
import xml.etree.ElementTree as ET
from pathlib import Path

from bazel_patterns import RuleGraph, flag_value, path_of, values
from casecap.graph import (
    HEADER,
    case_owners,
    compact,
    env_of,
    fragment_text,
    key,
    repo_path,
    rig_binaries,
    route,
)
from size_ratchet import graph_budgets, limits


def reference(owner, word):
    m = re.fullmatch(r"\$\((?:rootpath|rlocationpath) (:[^\s]+|//[^\s]+)\)", word)
    if not m:
        return None
    return owner.partition(":")[0] + m[1] if m[1].startswith(":") else m[1]


def go_inputs(graph, label):
    if label not in graph.rules:
        return [label] if label.endswith(".go") else []
    if graph.rules[label].kind not in {"go_test", "go_test_binary", "go_library", "filegroup"}:
        return []
    if graph.rules[label].kind == "filegroup":
        inputs = graph.values(label, "srcs")
    else:
        attrs = graph.rules[label].attrs
        # rules_go's _merge_embed prepends each embedded library to the preceding sources.
        inputs = (*reversed(values(attrs.get("embed"))), *graph.values(label, "srcs"))
    return [source for child in inputs for source in go_inputs(graph, child)]


def go_request(graph, label, chain, architecture, rig=None):
    args = tuple(arg for rule in chain for arg in graph.values(rule, "args"))
    data = {
        child
        for rule in chain
        for attr in ("srcs", "data")
        for child in graph.values(rule, attr)
    }
    if rig is not None:
        executable = rig["binary"]
        args = tuple(rig.get("args", ()))
        if graph.rules[executable].kind not in {"go_test", "go_test_binary"}:
            raise ValueError(f"{label}: {executable} is not a Go test binary")
    elif "//bazel/go:shard-partition-check.sh" in data:
        return None
    elif graph.rules[label].kind == "go_test":
        executable = label
    else:
        kinds = {
            candidate
            for candidate in data
            if candidate in graph.rules and graph.rules[candidate].kind in {"go_test", "go_test_binary"}
        }
        launch = set()
        for rule in chain:
            launch.update(graph.values(rule, "srcs"))
            env = env_of(graph, rule)
            for var in ("SERVICE_TEST_INNER", "LEGION_WRAPPED_TEST"):
                if var in env:
                    launch.add(reference(rule, env[var]))
            launch.update(reference(rule, arg) for arg in graph.values(rule, "args"))
        direct = kinds & launch
        if direct:
            kinds = direct
        if not kinds:
            return None
        if len(kinds) != 1:
            raise ValueError(
                f"{label}: cannot identify the canonical test binary from {sorted(kinds)}"
            )
        executable = next(iter(kinds))
    arch = architecture
    tags = graph.values(label, "tags")
    if architecture == "ci":
        arch = "amd64" if "x86_64" in tags or "browser" in tags else "arm64"
    shard, shards, tag = 0, 1, ""
    if "--shard" in args:
        offset = args.index("--shard")
        shard, shards = map(int, args[offset + 1 : offset + 3])
    if "--tagged" in args:
        tag = args[args.index("--tagged") + 2]
    if rig is not None:
        tag = rig.get("exact_tag", tag)
    # The timed wrapper repeats the same runner args; the last explicit test selection wins.
    if flag_value(args, "-test.fuzz"):
        return None
    return {
        "Label": label,
        "Files": list(dict.fromkeys(map(path_of, go_inputs(graph, executable)))),
        "Tags": [
            *graph.values(executable, "gotags"),
            *(rig.get("tags", ()) if rig else ()),
        ],
        "Arch": arch,
        "Run": (flag_value(args, "-test.run") or "").replace("$$", "$"),
        "Skip": (flag_value(args, "-test.skip") or "").replace("$$", "$"),
        "ExactTag": tag,
        "Shard": shard,
        "Shards": shards,
        "Race": graph.values(executable, "race") == ("on",),
    }


def bun_route(graph, chain):
    """Find the actual command. The Bun runner tag can sit below the rule holding its args."""
    if not any("bun-runner" in graph.values(rule, "tags") for rule in chain):
        return None
    for rule in reversed(chain):
        args = list(graph.values(rule, "args"))
        if "--junit" in args:
            return rule, args
    return None


def bun_command(graph, root, chain):
    rule, args = bun_route(graph, chain)
    where = next(
        i for i, word in enumerate(args) if word == "$(rlocationpath @bun//:bun)"
    )
    directory = args[where + 2]
    command = [
        word
        for arg in args[args.index("--", where + 3) + 1 :]
        for word in shlex.split(arg)
    ]
    if command[:2] == ["bun", "run"]:
        script = json.loads((root / directory / "package.json").read_text())["scripts"][
            command[2]
        ]
        command = shlex.split(script) + command[3:]
    if command[:3] == ["bash", "e2e/__tests__/with-blackhole-network.sh", "bun"]:
        command = command[
            2:
        ]  # Discovery must not run the network harness or test bodies.
    if command[:2] != ["bun", "test"] or set(command) & {";", "&&", "||", "|", ">"}:
        raise ValueError(f"{chain[0]}: expected one bun test command, got {command!r}")
    return rule, directory, command


def read_registration(path, directory):
    xml = ET.parse(path).getroot()
    if (
        xml.tag != "testsuites"
        or xml.get("name") != "bun test"
        or xml.get("failures") != "0"
    ):
        raise ValueError("not a complete successful Bun registration report")
    count, rows = 0, []

    def walk(suite, parents):
        nonlocal count
        before = count
        for child in suite:
            if child.tag == "testsuite":
                walk(child, [*parents, child.attrib["name"]])
            elif child.tag == "testcase":
                count += 1
                if child.find("skipped") is None or float(child.attrib["time"]) != 0:
                    raise ValueError("registration probe executed a case")
                if child.get("line") is None and child.get("name") == "(unnamed)":
                    continue
                file = os.path.normpath(os.path.join(directory, child.attrib["file"]))
                if not repo_path(file):
                    raise ValueError(f"non-repository probe source {file}")
                rows.append(
                    ([file, *parents, child.attrib["name"]], int(child.attrib["line"]))
                )
            else:
                raise ValueError(f"unexpected Bun report element {child.tag}")
        if int(suite.attrib["tests"]) != count - before:
            raise ValueError("Bun suite does not contain its declared count")

    for suite in xml:
        if suite.tag != "testsuite":
            raise ValueError(f"unexpected Bun report element {suite.tag}")
        walk(suite, [])
    if int(xml.attrib["tests"]) != count or not rows:
        raise ValueError("empty or truncated Bun registration report")
    return rows


def bun_probe(bun, root, reports, target, launch, excluded=()):
    rule, directory, command, env, declared = launch
    fingerprint = target.removeprefix("//").replace("/", "!").replace(":", "--")
    if excluded:
        fingerprint += ".declared"
    xml = reports / f"{fingerprint}.xml"
    log = reports / f"{fingerprint}.log"
    original = []
    # A zero-selection parallel coordinator can omit workers' registration rows.
    # Discovery uses the same sources and preloads in one process.
    runtime = []
    iterator = iter(command[2:])
    for arg in iterator:
        if arg in ("-t", "--test-name-pattern"):
            original.append(next(iterator))
        elif arg.startswith("--test-name-pattern="):
            original.append(arg.partition("=")[2])
        elif (
            arg == "--parallel"
            or arg.startswith("--parallel=")
            or arg == "--update-timings"
        ):
            continue
        else:
            runtime.append(arg)
    runtime.extend(
        f"--path-ignore-patterns={os.path.relpath(file, directory)}"
        for file in excluded
    )
    if not xml.is_file():
        with log.open("wb") as output:
            result = subprocess.run(
                [
                    bun,
                    "test",
                    *runtime,
                    "--test-name-pattern=^$",
                    "--reporter=junit",
                    f"--reporter-outfile={xml}",
                ],
                cwd=root / directory,
                env=env,
                stdout=output,
                stderr=subprocess.STDOUT,
                timeout=900,
                check=False,
            )
        if result.returncode not in (0, 1):
            raise ValueError(
                f"unexpected registration status {result.returncode}; {log}"
            )
    output = log.read_text(errors="replace")
    summary = re.findall(
        r'^error: regex "\^\$" matched 0 tests\. Searched (\d+) files? \(skipping (\d+) tests?\).*$',
        output,
        re.MULTILINE,
    )
    other_output = re.sub(
        r'^error: regex "\^\$" matched 0 tests\..*$', "", output, flags=re.MULTILINE
    )
    # Existing unconditional skips can make a zero-selection probe return 0 and
    # print native totals instead. The XML must independently mark every row skipped.
    totals = re.search(
        r"^\s*0 pass\s*$.*^\s*[1-9]\d* skip\s*$.*^\s*0 fail\s*$",
        output,
        re.MULTILINE | re.DOTALL,
    )
    filtered = re.search(
        r"^ *([1-9]\d*) filtered out *$",
        output,
        re.MULTILINE,
    )
    zero_runs = re.search(
        r"^ *0 pass *$.*^ *0 fail *$.*^Ran 0 tests across [1-9]\d* files?\.",
        output,
        re.MULTILINE | re.DOTALL,
    )
    if not (len(summary) == 1 or totals or (filtered and zero_runs)) or re.search(
        r"(?:error:|Unhandled error|between tests)", other_output, re.IGNORECASE
    ):
        raise ValueError(f"not a controlled zero-selection result: {log}")
    rows = read_registration(xml, directory)
    if filtered and zero_runs and int(filtered[1]) != len(rows):
        raise ValueError(f"registration count differs from Bun's filtered count: {log}")
    if summary and int(summary[0][1]) < len(rows):
        raise ValueError(f"registration count exceeds Bun's skipped count: {log}")
    if original:
        probe = subprocess.run(
            [
                bun,
                "-e",
                "const re=new RegExp(process.argv[1]); const rows=await Bun.stdin.json();console.log(JSON.stringify(rows.filter(row=>re.test(row[0].slice(1).join(' ')))));",
                original[-1],
            ],
            input=json.dumps(rows),
            capture_output=True,
            text=True,
            check=True,
        )
        rows = json.loads(probe.stdout)
    if not rows:
        raise ValueError(f"native command matched no cases: {rule}; {log}")
    outside = {parts[0] for parts, _ in rows} - declared
    if outside and not excluded:
        # A direct checkout contains files Bazel never copies to this action. Re-run
        # the registration probe with those files excluded; do not just discard rows.
        return bun_probe(bun, root, reports, target, launch, sorted(outside))
    if outside:
        raise ValueError(f"registered files not declared by {rule}: {sorted(outside)}")
    return rows


def census(args):
    if not Path(args.graph).is_file():
        raise ValueError(f"pinned graph file does not exist: {args.graph}")
    graph = RuleGraph.load(args.graph)
    problems = []
    requested = set(args.target)
    budgets = graph_budgets(graph, problems)
    if problems:
        raise ValueError("\n".join(problems))
    if missing := requested - budgets.keys():
        raise ValueError(f"targets not in pinned graph: {sorted(missing)}")
    caps = limits(args.root / ".bazelrc")
    rigs = json.loads(args.go_rigs.read_text()) if args.go_rigs else {}
    probe_env = json.loads(args.bun_env.read_text()) if args.bun_env else {}
    fixtures = rig_binaries(graph)
    owners = case_owners(graph)
    shards = collections.defaultdict(list)
    for shard, owner in owners.items():
        shards[owner].append(shard)
    go, bun, errors = {}, {}, []
    args.reports.mkdir(parents=True, exist_ok=True)
    with args.output.open("w") as out:
        for label, budget in budgets.items():
            if requested and label not in requested:
                continue
            ceiling = min(caps[budget.timeout], budget.deadline or caps[budget.timeout])
            if ceiling <= 60 or label in fixtures or label in owners:
                continue
            chain = route(graph, label)
            is_bun = bun_route(graph, chain) is not None
            if args.runner != "bun":
                try:
                    if label in rigs:
                        requests = [
                            go_request(graph, label, chain, args.arch, rig)
                            for rig in rigs[label]
                        ]
                    else:
                        requests = (
                            []
                            if is_bun
                            else [
                                request
                                for member in (label, *sorted(shards[label]))
                                if (
                                    request := go_request(
                                        graph, member, route(graph, member), args.arch
                                    )
                                )
                            ]
                        )
                    if requests:
                        go[label] = (ceiling, requests)
                except (KeyError, ValueError) as error:
                    errors.append(f"{label}: {error}")
            if not is_bun or args.runner == "go":
                continue
            try:
                launch = bun_command(graph, args.root, chain)
            except (ValueError, OSError) as error:
                errors.append(str(error))
                continue
            if launch:
                rule, directory, command = launch
                env = dict(
                    os.environ,
                    CI="true",
                    GITHUB_ACTIONS="true",
                    PWD=str(args.root / directory),
                )
                declared = {
                    file
                    for owner in chain
                    for attr in ("data", "srcs")
                    for child in graph.values(owner, attr)
                    if (file := path_of(child)) and re.search(r"\.[cm]?[jt]sx?$", file)
                }
                for owner in reversed(chain):
                    for name, value in env_of(graph, owner).items():
                        if name != "BUN_RUNNER_BEFORE" and "$" not in value:
                            env[name] = value
                env.update(probe_env.get(label, {}))
                bun[label] = (ceiling, (rule, directory, command, env, declared))
        if args.runner in ("all", "go"):
            result = subprocess.run(
                [args.go_census],
                cwd=args.root,
                text=True,
                capture_output=True,
                input="".join(
                    compact(req) + "\n"
                    for _, requests in go.values()
                    for req in requests
                ),
                check=False,
            )
            if result.returncode:
                raise ValueError(f"Go census failed: {result.stderr.strip()}")
            results = iter(
                result.stdout.rstrip("\n").split("\n") if result.stdout else ()
            )
            for label, (cap, requests) in go.items():
                names = (name for _ in requests for name in json.loads(next(results)))
                cases = [[name] for name in dict.fromkeys(names)]
                out.write(compact([label, "go", cap, cases]) + "\n")
            if next(results, None) is not None:
                raise ValueError("Go census returned unexpected extra output")
        if args.runner in ("all", "bun"):
            with concurrent.futures.ThreadPoolExecutor(max_workers=2) as pool:
                results = {
                    label: pool.submit(
                        bun_probe, args.bun, args.root, args.reports, label, launch
                    )
                    for label, (_, launch) in bun.items()
                }
                for label, job in results.items():
                    try:
                        rows = job.result()
                        out.write(
                            compact(
                                [
                                    label,
                                    "bun",
                                    bun[label][0],
                                    [parts for parts, _ in rows],
                                ]
                            )
                            + "\n"
                        )
                        (
                            args.reports
                            / f"{label.removeprefix('//').replace('/', '!').replace(':', '--')}.registrations.json"
                        ).write_text(compact(rows) + "\n")
                    except (
                        ValueError,
                        OSError,
                        ET.ParseError,
                        subprocess.SubprocessError,
                    ) as error:
                        errors.append(f"{label}: {error}")
    print(f"candidate labels: {len(go)} Go, {len(bun)} Bun")
    if omitted := requested - (go.keys() | bun.keys()):
        errors.append(f"no requested case route for {sorted(omitted)}")
    if errors:
        raise ValueError("census incomplete:\n" + "\n".join(errors))


def native_bun_limits(filename):
    if filename is None:
        return {}
    limits = {}
    with filename.open() as source:
        for line in source:
            label, parts, milliseconds = json.loads(line)
            current = key(label, "bun", parts)
            if type(milliseconds) is not int or not 0 < milliseconds < 2**32:
                raise ValueError(
                    f"{current}: invalid prior native timeout {milliseconds!r}"
                )
            if current in limits:
                raise ValueError(f"{current}: duplicate prior native timeout")
            limits[current] = milliseconds
    return limits


def seed(args):
    # Inputs carry only admissible distinct observation IDs, not archived names or cached XML.
    evidence = collections.defaultdict(dict)
    for filename in args.observations:
        for line in (
            filename.read_text().rstrip("\n").split("\n")
            if filename.stat().st_size
            else ()
        ):
            target, runner, parts, repetition, seconds = json.loads(line)
            if (
                type(seconds) not in (float, int)
                or not math.isfinite(seconds)
                or seconds < 0
            ):
                raise ValueError(f"invalid measured time in {filename}")
            observations = evidence[key(target, runner, parts)]
            if repetition in observations:
                raise ValueError(
                    f"repeated observation {repetition} of {target} {parts}"
                )
            observations[repetition] = seconds
    native_limits = native_bun_limits(args.bun_native)
    rows, buckets, grouped = {}, collections.Counter(), collections.defaultdict(dict)
    actions = set()
    for filename in args.census:
        for line in (
            filename.read_text().rstrip("\n").split("\n")
            if filename.stat().st_size
            else ()
        ):
            label, runner, ceiling, cases = json.loads(line)
            if ceiling <= 60 or (label, runner) in actions:
                raise ValueError(f"invalid or duplicate census target {label} {runner}")
            actions.add((label, runner))
            for parts in cases:
                current = key(label, runner, parts)
                if current in rows:
                    raise ValueError(
                        f"ambiguous seed case {current}; give each registration its own identity"
                    )
                case_ceiling = ceiling
                if runner == "bun":
                    milliseconds = native_limits.pop(current, None)
                    if milliseconds is None:
                        raise ValueError(f"{current}: missing prior native timeout")
                    # Fragments use whole seconds. Round down so the seed does not
                    # grant more time than the old native timeout.
                    case_ceiling = min(ceiling, milliseconds // 1_000)
                    if case_ceiling <= 60:
                        buckets[runner, "native-default"] += 1
                    elif case_ceiling < ceiling:
                        buckets[runner, "native-clamped"] += 1
                observations = evidence.get(current, {})
                if len(observations) < 20:
                    buckets[runner, "low-evidence"] += 1
                    cap = case_ceiling
                elif (maximum := max(observations.values())) > 30:
                    buckets[runner, "measured-slow"] += 1
                    cap = min(case_ceiling, math.ceil(2 * maximum))
                    if cap == case_ceiling and 2 * maximum > case_ceiling:
                        buckets[runner, "clamped"] += 1
                else:
                    buckets[runner, "measured-default"] += 1
                    cap = 60
                rows[current] = cap
                if cap > 60:
                    grouped[label][current[-1]] = cap
    if native_limits:
        raise ValueError(
            f"{len(native_limits)} prior native timeouts do not match the census (first: {next(iter(native_limits))})"
        )
    if not rows:
        raise ValueError("seed census enumerated no cases")
    args.output.mkdir(parents=True, exist_ok=True)
    (args.output / "test-case-exceptions.tsv").write_text(
        HEADER
        + "\n"
        + "".join(
            f"{label}\t{runner}\t{case}\t{cap}\t-\n"
            for (label, runner, case), cap in sorted(rows.items())
            if cap > 60
        )
    )
    for label, fragment in grouped.items():
        package, name = label.removeprefix("//").split(":", 1)
        path = args.output / "fragments" / package / f"{name}.tsv"
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(fragment_text(fragment))
    print(
        f"{len(rows)} cases, {len(actions)} census actions, {len(grouped)} populated fragments"
    )
    for runner in ("go", "bun"):
        print(
            runner,
            ", ".join(
                f"{bucket}={buckets[runner, bucket]}"
                for bucket in (
                    "low-evidence",
                    "measured-slow",
                    "measured-default",
                    "clamped",
                    *(("native-default", "native-clamped") if runner == "bun" else ()),
                )
            ),
        )


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    sub = parser.add_subparsers(dest="command", required=True)
    discover = sub.add_parser("census")
    discover.add_argument("--root", type=lambda s: Path(s).resolve(), required=True)
    discover.add_argument("--graph", required=True)
    discover.add_argument("--go-census", required=True)
    discover.add_argument(
        "--go-rigs",
        type=Path,
        help="public labels to explicit child binary, args and build tags",
    )
    discover.add_argument("--arch", choices=("ci", "arm64", "amd64"), default="ci")
    discover.add_argument("--bun", default="bun")
    discover.add_argument(
        "--bun-env",
        type=Path,
        help="explicit environment for generated registration inputs",
    )
    discover.add_argument("--runner", choices=("go", "bun", "all"), default="all")
    discover.add_argument(
        "--target",
        action="append",
        default=[],
        help="probe only this public label; repeatable",
    )
    discover.add_argument("--reports", type=lambda s: Path(s).resolve(), required=True)
    discover.add_argument("--output", type=Path, required=True)
    generate = sub.add_parser("seed")
    generate.add_argument("--census", type=Path, nargs="+", required=True)
    generate.add_argument("--observations", type=Path, nargs="*", default=[])
    generate.add_argument(
        "--bun-native",
        type=Path,
        help="JSONL [public target, Bun case ID, prior native timeout in milliseconds]; required for Bun census entries",
    )
    generate.add_argument("--output", type=Path, required=True)
    args = parser.parse_args()
    try:
        (census if args.command == "census" else seed)(args)
    except (ValueError, OSError) as error:
        sys.exit(str(error))


if __name__ == "__main__":
    main()
