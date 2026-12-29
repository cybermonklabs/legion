"""The plan, the static census and a run's evidence merged into legion.inventory.v1.

The expected tests of a target are made without the test selector, the changed runner or the
job's target selection. A Go target's names are those its binary's `-test.list` gives and the
census of its sources says the target runs, and the subtests the uncached run reported; a Bun
target's come from the uncached run and the literal rows of the files it runs.

The run the inventory is made from is held to the rule a run under test is held to, by the same
reader (`inventory.outcomes`): an expected test it did not end leaves its target UNKNOWN, since the
subtests that test would have named are in no list. It is held to one rule more. It is evidence for
the names a target computes only where it finished computing them, so each of its test actions must
have passed.
"""

import json
import re

from inventory import evidence, outcomes

SCHEMA = "legion.inventory.v1"
EVIDENCE_ORDER = ("graph", "list", "run", "source", "declared", "hand")
GO_RUNNERS = ("go", "go+bun")
REPORTING_RUNNERS = (*GO_RUNNERS, "bun")


class HandList(Exception):
    """The hand-written list is malformed; the message names the row."""


def read_hand(path):
    """The rows of `unreported-cases.tsv`: three tab-separated columns, `target`, `case` and
    `reason`, a `#` header comment, sorted. A malformed or duplicate row is an error."""
    rows = []
    seen = set()
    with open(path) as handle:
        for number, raw in enumerate(handle, 1):
            line = raw.rstrip("\n")
            if not line.strip() or line.startswith("#"):
                continue
            parts = line.split("\t")
            if len(parts) != 3 or not all(parts):
                raise HandList(f"{path}:{number}: a row is not three non-empty tab-separated columns")
            target, case, reason = parts
            if (target, case) in seen:
                raise HandList(f"{path}:{number}: duplicate row for {target} {case}")
            seen.add((target, case))
            rows.append({"target": target, "case": case, "reason": reason})
    if rows != sorted(rows, key=lambda row: (row["target"], row["case"])):
        raise HandList(f"{path}: the rows are not sorted")
    return rows


def target_status(tests, unknown):
    """A target is complete only where nothing of it is unknown and it names an expected test:
    an enumeration that named nothing has not passed."""
    return "complete" if tests and not unknown else "unknown"


def _order(evidence_kinds):
    return [kind for kind in EVIDENCE_ORDER if kind in evidence_kinds]


def _top_level(name):
    return name.split("/", 1)[0]


def declared_matches(package, import_path):
    """Whether a declared row's import path names the Bazel package of a target.

    The row names a Go import path, `<host>/<owner>/<module>/<rest>`; the target names a Bazel
    package. A package of that module ends with `<rest>`, and, where the module has a directory
    of its own, with `<module>/<rest>` too. The module's own word is required where the tree
    carries it, so a row of one module never excuses the like-named package of another: two
    modules of this repository both hold `internal/store`.
    """
    parts = [part for part in import_path.strip("/").split("/") if part]
    if len(parts) < 3 or "." not in parts[0]:
        tail = "/".join(parts)
        return bool(tail) and (package == tail or package.endswith("/" + tail))
    module, rest = parts[2], "/".join(parts[3:])
    if not rest:
        return package == module or package.endswith("/" + module)
    if package == rest:
        return True
    qualified = f"{module}/{rest}"
    return package == qualified or package.endswith("/" + qualified)


class Run:
    """The run the inventory is made from, as every reader of a run reads it."""

    def __init__(self, bep, testlogs, plan_targets):
        directories = {target["label"]: target["bun"]["directory"]
                       for target in plan_targets if (target.get("bun") or {}).get("directory")
                       is not None}
        reporting = {target["label"] for target in plan_targets
                     if target.get("runner") in REPORTING_RUNNERS}
        self.testlogs = testlogs
        self.targets = evidence.read_targets(bep, testlogs, directories) if bep else {}
        self.view = {label: outcomes.outcomes(row, graph_named=label not in reporting)
                     for label, (row, _) in self.targets.items()}
        self.answers = outcomes.fresh([row for row, _ in self.targets.values()], self.view)

    def of(self, label, unknown):
        """What the run says of the names of one target, by run number, with what is unread of it,
        and why it is no evidence for the names the target computes, added to `unknown`."""
        if label not in self.targets:
            unknown.append(f"{label}: no uncached run report under {self.testlogs}")
            return {}
        row, unread = self.targets[label]
        unknown.extend(unread)
        unknown.extend(f"{label}: {line}" for line in outcomes.unpassed(row))
        return self.view[label]

    def writers(self, label):
        """Who wrote the reports that stand: the last attempt of each shard of each run number. A
        report that is unread has no writer, and `of` names it."""
        if label not in self.targets:
            return set()
        return {action["writer"] for shards in outcomes.standing(self.targets[label][0]).values()
                for action in shards.values()} - {None}


def _reported(found):
    return set().union(*found.values())


def _in_state(found, state):
    return {name for names in found.values() for name, outcome in names.items()
            if outcome.state == state}


class Skips:
    """What the declared list and the sources say of the tests of one target that skip themselves:
    in which configuration each really runs, and which target runs it there."""

    def __init__(self, label, declared, path, source=()):
        self.package = label[2:].split(":")[0]
        self.declared, self.path, self.source = declared or (), path, source

    def condition(self, name, skipped):
        """The conditional entry of a test, or None where nothing names its configuration.

        A configuration names the variables or the inputs of the run that makes the test run. A
        declared row whose reason names no variable gives its reason, which a person wrote for
        this purpose; a source skip gives only the variables the scan could name, since the
        condition of the code says nothing about what would satisfy it. Only a declared row names
        in `runs_in` the target that runs the test."""
        declared = [row for row in self.declared if row["test"] == name
                    and declared_matches(self.package, row["import_path"])]
        native = [row for row in self.source if row.get("Name") == name]
        configuration = [item for row in declared
                         for item in row["configuration"] or [row["runs_when"]]]
        configuration += [variable for row in native for variable in
                          (*row.get("Environment", ()), *row.get("EnvironmentExpressions", ()))]
        if not configuration:
            return None
        lines = ["run:skipped"] if skipped else []
        lines += [f"declared:{self.path}:{row['line']}" for row in declared]
        lines += [f"source:{row['File']}:{row['Line']}" for row in native]
        return {
            "runs_when": declared[0]["runs_when"] if declared else native[0]["Expression"],
            "configuration": list(dict.fromkeys(configuration)),
            "runs_in": list(dict.fromkeys(label for row in declared for label in row["runs_in"])),
            "evidence": lines,
        }


def _hold_run(label, tests, found, skips, run, unknown):
    """Give each expected test its conditional entry, and name each one the run did not end.

    A test the run did not end leaves its target UNKNOWN: it can name subtests of its own when it
    runs, and no list holds them. A skipped test is no exception, whatever declares it, unless the
    target its declaration names ended it in the same run."""
    skipped = _in_state(found, outcomes.SKIPPED)
    for test in tests:
        name = test["name"]
        condition = skips.condition(name, name in skipped)
        if condition is not None:
            test["conditional"] = condition
        for number, names in sorted(found.items()):
            outcome = names.get(name)
            if outcome is not None and outcome.ended:
                continue
            if outcome is None:
                reason = "reports no result of it"
            elif outcome.state != outcomes.SKIPPED:
                reason = outcome.detail
            elif condition is None:
                reason = "reported it skipped with no configuration that makes it run"
            elif outcomes.ended_in(name, label, condition["runs_in"], run.answers):
                continue
            elif condition["runs_in"]:
                reason = (f"skipped it, and {', '.join(condition['runs_in'])}, which its "
                          "declaration names, did not end it in the same run")
            else:
                reason = (f"skipped it (it needs {', '.join(condition['configuration'])}), and its "
                          "declaration names no target that runs it")
            unknown.append(f"{label}: {name}: run {number} of the evidence {reason}, so the "
                           "subtests it would name are unread")


def _hand_cases(label, hand):
    return {row["case"] for row in hand if row["target"] == label}


def _bun_file_prefix(path):
    """The start of every case identity of a Bun file: the compact JSON array of its path, left
    open for the describes and the case name that follow it."""
    return evidence.bun_case_id([path])[:-1] + ","


def _left_out(names, pattern):
    """The cases among these that a Bun name filter leaves out. Bun matches the pattern against the
    names of the enclosing describes and of the case, a space between them: over the 10,902 cases
    that 30 filtered targets reported in real runs, that reading is right for all but one name,
    which skips itself."""
    taken = re.compile(pattern)
    return {name for name in names if not taken.search(" ".join(json.loads(name)[1:]))}


def _read_optional(directory, name, unknown):
    """The names of a list, or None where the file is absent. A file that is there and holds no
    name is not absent: it is UNKNOWN, and named."""
    if directory is None:
        return None
    path = directory / name
    if not path.is_file():
        return None
    try:
        return evidence.read_list(path)
    except evidence.Incomplete as error:
        unknown.append(str(error))
        return None


def _routes(label, what, binary, runner, unknown):
    """The names a target declares, read by both routes, and the record of which route they came
    from.

    `binary` is what the unchanged test binary itself listed, which the collector ran; `runner` is
    what the run left behind, written by the runner under test. A route is absent where it gave no
    readable list. The record names the route the names were taken from, whether the other route
    held the same names, and the routes that were absent, so a reader of an entry can tell which
    route it rests on. The inventory judges a run without trusting the runner, so the two
    disagreeing is a finding.
    """
    record = {
        "route": "binary" if binary is not None else "runner" if runner is not None else None,
        "confirmed": False,
        "absent": [name for name, names in (("binary", binary), ("runner", runner))
                   if names is None],
    }
    if binary is not None and runner is not None:
        if set(binary) == set(runner):
            record["confirmed"] = True
        else:
            unknown.append(
                f"{label}: the two routes to its {what} disagree "
                f"(only in the binary's own listing: {sorted(set(binary) - set(runner))}; "
                f"only in the lists the run left: {sorted(set(runner) - set(binary))})")
    elif record["route"] == "runner":
        # The inventory judges a run without trusting the runner, and this route is the runner's
        # own account of what it declared. Nothing else confirms it, so the target is UNKNOWN.
        unknown.append(
            f"{label}: the only route to its {what} is the lists the run left, which the runner "
            "under test writes: the unchanged binary's own listing is absent, so nothing the "
            "runner did not write names them")
    return (binary if binary is not None else runner), record


def _census(label, census, declared, unknown):
    """The top-level tests a target runs and, for each other test of its binary, the census's row
    that gives the reason it does not, both from the census of its sources.

    The census applies the target's `-test.run`, its `-test.skip`, its shard and the build
    constraint its `--tagged` wrapper takes, and nothing here reads them a second time. The
    binary's own listing holds the census to the files that were compiled: a test in one of the
    two alone is UNKNOWN. With no census, every declared test is expected."""
    if census is None:
        unknown.append(f"{label}: no static census of its sources")
        return list(declared or ()), {}
    names = census.get("Names") or []
    absent = {row["Name"]: row for row in census.get("Absent") or ()}
    if declared is None:
        return [], absent
    unread = sorted(set(declared) - set(names) - set(absent))
    if unread:
        unknown.append(f"{label}: the binary declares {unread} and the census of its sources "
                       "holds none of them, so nothing says whether the target runs them")
    gone = sorted(set(names) - set(declared))
    if gone:
        unknown.append(f"{label}: the census of its sources says that the target runs {gone}, "
                       "which the binary does not declare")
    # A name the census never saw is expected rather than dropped: the target is UNKNOWN for it,
    # and a run is still held to it.
    return [name for name in declared if name not in absent], absent


def _shard(label, variant, declared, absent, membership, unknown):
    """Hold the census's shard to the membership measured by running the binary as that shard."""
    if membership is None:
        unknown.append(f"{label}: no measured shard membership was given, so its shard is only the "
                       "positional reading of the census")
        return
    positional = {name for name in declared or ()
                  if not absent.get(name, {}).get("OtherShard")}
    if set(membership) != positional:
        unknown.append(f"{label}: the shard list disagrees with the positional reading of the "
                       f"census for shard {variant['Shard']} of {variant['Shards']} (only in the "
                       f"list: {sorted(set(membership) - positional)}; only in the census: "
                       f"{sorted(positional - set(membership))})")


def _absent_reason(subtest, declared, absent, skipped, case_files):
    """Why a constant subtest of the sources is no expected test of the target, or None."""
    top = subtest["Test"]
    if declared is not None and top not in declared:
        return "its test is not in the binary"
    if top in absent:
        return f"its test does not run in this target: {absent[top]['Reason']}"
    if top in skipped:
        return "its test skipped itself in the run"
    if subtest["File"] not in case_files:
        return "its file is not matched by the target's build tags"
    return None


def _go_target(target, *, census, answer, lists_dir, shard_lists_dir, run_lists_dir, run, skips,
               skips_path, hand):
    label = target["label"]
    unknown = list(target.get("unknown", []))
    mangled = evidence.mangle(label)
    variant = target.get("variant")
    binary = target.get("binary")
    out = {
        "label": label,
        "runner": target["runner"],
        "binary": binary,
        "variant": variant,
        "tests": [],
        "absent": [],
        "computed": [],
        "routes": {},
        "unknown": unknown,
    }
    if variant is None or binary is None:
        unknown.append(f"{label}: the plan gives no Go variant")
        out["status"] = target_status(out["tests"], unknown)
        return out

    declared, out["routes"]["declared"] = _routes(
        label, "declared tests",
        _read_optional(lists_dir, f"{mangled}.txt", unknown),
        _read_optional(run_lists_dir, f"{mangled}.txt", unknown), unknown)
    if declared is None:
        unknown.append(f"{label}: no -test.list of {binary} was given")
    own, absent = _census(label, census, declared, unknown)
    if variant.get("Shards", 1) > 1:
        membership, out["routes"]["shard"] = _routes(
            label, "shard membership",
            _read_optional(shard_lists_dir, f"{mangled}.txt", unknown),
            _read_optional(run_lists_dir, f"{mangled}.shard.txt", unknown), unknown)
        _shard(label, variant, declared, absent, membership, unknown)
    own_set = set(own)

    found = run.of(label, unknown)
    if run.writers(label) == {"bazel"}:
        # One line and not one for each test: Bazel's report names none of them.
        unknown.append(f"{label}: the test wrote no report, so the report is Bazel's one case and "
                       "nothing says which of its tests ran")
        found = {}
    reported = _reported(found)
    skipped = _in_state(found, outcomes.SKIPPED)

    if answer is None:
        unknown.append(f"{label}: no static subtest census (cases answer) for it")
        answer = {}
    unknown.extend(answer.get("Unknown") or ())
    subtests = answer.get("Subtests", [])
    source = {row["Name"] for row in subtests} | set((census or {}).get("Names") or ())
    hand_cases = _hand_cases(label, hand)
    for case in sorted(hand_cases):
        if "/" not in case and case not in own_set:
            unknown.append(f"{label}: the hand-written list names {case}, which is no test this "
                           "target runs by its binary's own listing")

    expected = {name: "top" for name in own}
    expected.update({name: "sub" for name in reported | hand_cases
                     if "/" in name and (name in hand_cases or _top_level(name) in own_set)})
    for name in sorted(expected):
        kinds = {kind for kind, names in (("list", own_set), ("run", reported), ("source", source),
                                          ("hand", hand_cases)) if name in names}
        out["tests"].append({"name": name, "kind": expected[name], "evidence": _order(kinds)})
    _hold_run(label, out["tests"], found,
              Skips(label, skips, skips_path, answer.get("Skips", ())), run, unknown)

    for subtest in subtests:
        name = subtest["Name"]
        if name in expected:
            continue
        reason = _absent_reason(subtest, declared, absent, skipped, answer.get("Files", ()))
        if reason is None:
            unknown.append(f"{name}: a constant subtest with no derived reason it is absent")
        else:
            out["absent"].append({"name": name, "reason": reason})

    for row in answer.get("Computed", ()):
        prefix = "/".join([row["Test"], *row.get("Path", [])])
        out["computed"].append({
            "site": f"{row['File']}:{row['Line']}",
            "test": row["Test"],
            "expression": row["Expression"],
            "listed": any(case.rsplit("/", 1)[0] == prefix for case in hand_cases),
        })
    out["absent"].sort(key=lambda item: item["name"])
    out["computed"].sort(key=lambda item: item["site"])
    out["status"] = target_status(out["tests"], unknown)
    return out


def _bun_target(target, *, bun_rows, run, skips, skips_path, hand):
    label = target["label"]
    unknown = list(target.get("unknown", []))
    section = target.get("bun")
    out = {
        "label": label,
        "runner": target["runner"],
        "bun": section,
        "tests": [],
        "absent": [],
        "computed": [],
        "unknown": unknown,
    }
    if section is None:
        unknown.append(f"{label}: the plan gives no Bun command")
        out["status"] = target_status(out["tests"], unknown)
        return out
    found = run.of(label, unknown)
    if run.writers(label) == {"bazel"}:
        unknown.append(f"{label}: the test wrote no report, so the report is Bazel's one case and "
                       "nothing says which of its cases ran")
        found = {}
    # Bun reports nothing of a file that did not load, and nothing of one that computed no case.
    # The scan of a file whose names are all literal says which cases it holds, whether it ran or
    # not. One that names no case at all takes them from a module it imports.
    computing = [path for path in section["files"] if path in bun_rows
                 and (bun_rows[path].get("computedNames") or not bun_rows[path].get("staticRows"))]
    for number, names in sorted(found.items()):
        loaded = {json.loads(name)[0] for name in names if name.startswith("[")}
        unknown.extend(f"{label}: {path}: run {number} of the evidence reports no case of it, so "
                       "nothing says which cases it computes"
                       for path in computing if path not in loaded)
        unknown.extend(f"{label}: {path}: run {number} of the evidence reports cases of it, and "
                       "the plan does not hold it among the files of the target"
                       for path in sorted(loaded - set(section["files"])))
    # A Bun case's identity is a JSON array, which no Go test's name is.
    run_cases = {name for name in _reported(found) if name.startswith("[")}
    hand_cases = {case for case in _hand_cases(label, hand) if case.startswith("[")}
    static = set()
    for path in section["files"]:
        row = bun_rows.get(path)
        if row is None:
            unknown.append(f"{label}: {path}: no scan of the source, so it names no case")
            continue
        if row.get("computedNames"):
            prefix = _bun_file_prefix(path)
            out["computed"].append({
                "site": path,
                "test": None,
                "expression": "a computed Bun test name",
                "listed": any(case.startswith(prefix) for case in hand_cases),
            })
        # The rows the scan read are the names the file registers literally. A file that also
        # computes a name still names these, and only the computed one is left out.
        for parts in row.get("staticRows") or ():
            static.add(evidence.bun_case_id(parts))

    # The target's own filter is a part of what it runs. Bun reports each case it leaves out as
    # skipped, which is no skip of the test: such a case is not expected here, and `compare` holds
    # each run to it. An end of one says that the pattern is read wrong.
    pattern, left_out = section.get("filter"), set()
    if pattern is not None:
        try:
            left_out = _left_out(run_cases | static | hand_cases, pattern)
        except re.error as error:
            unknown.append(f"{label}: its name filter {pattern!r} cannot be read: {error}")
    ended = set().union(*outcomes.ended_names(found).values())
    for name in sorted(left_out):
        out["absent"].append({"name": name, "filter": pattern,
                              "reason": f"the target's own -t {pattern} does not match it"})
        if name in ended:
            unknown.append(f"{label}: {name}: the evidence run ended it, and the target's own "
                           f"-t {pattern} is read as leaving it out")
    for name in sorted((run_cases | static | hand_cases) - left_out):
        kinds = {kind for kind, names in (("run", run_cases), ("source", static),
                                          ("hand", hand_cases)) if name in names}
        out["tests"].append({"name": name, "kind": "case", "evidence": _order(kinds)})
    _hold_run(label, out["tests"], found, Skips(label, skips, skips_path), run, unknown)
    out["status"] = target_status(out["tests"], unknown)
    return out


def _bazel_cases(executable, shards):
    """The case of each report Bazel writes for a test that wrote none: the file it ran, and for
    a rule Bazel shards, that file with the shard it ran, as its test-logs tree holds one report
    for each shard."""
    if shards < 1:
        return [executable]
    return [f"{executable}_shard_{number}/{shards}" for number in range(1, shards + 1)]


def _harness_target(target, *, run, skips, skips_path):
    """A public test whose runner enumerates no case of its own, read by the writer of its report.

    Where the test wrote no report, Bazel writes one, whose single case is named after the file
    Bazel ran. That name comes from the plan, which has it from the configured graph, so it is
    derived from the rule and from no run's account of itself; a report that holds another name,
    and a target nothing names the file of, are UNKNOWN and named.

    Bazel's one case stands for the target only where it passed. A test that ended before it wrote
    its report leaves the same one case, failed, however many it holds, so such a target expects
    nothing and is UNKNOWN.

    Where the test wrote its own report, nothing but a run that executed it names its cases, so
    they are those of this evidence run, which `compare` refuses where it is the run under test.

    `writer` says which of the two it is, and `compare` holds every run to it: a run whose report
    came from the other writer did not report the same thing, whatever names it holds."""
    label = target["label"]
    unknown = list(target.get("unknown", []))
    executable = target.get("executable")
    out = {"label": label, "runner": "target", "executable": executable, "writer": None,
           "tests": [], "unknown": unknown}
    found = run.of(label, unknown)
    writers = run.writers(label)
    reported = _reported(found)
    if len(writers) > 1:
        unknown.append(f"{label}: Bazel wrote some of its reports and the test wrote others, so "
                       "nothing says which names it is to report")
    elif writers == {"bazel"} and _in_state(found, outcomes.UNREPORTED):
        # Bazel writes one failed case whether a test of many cases was killed before it reported
        # them or a test of one case failed, and the two reports have one shape.
        unended = ", ".join(sorted(_in_state(found, outcomes.UNREPORTED)))
        unknown.append(f"{label}: its test failed and wrote no report, so {unended} is Bazel's own "
                       "failed case and nothing says which tests the target holds until an "
                       "evidence run passes")
    elif writers == {"bazel"} and executable is None:
        out["writer"] = "bazel"
        unknown.append(f"{label}: Bazel wrote its report, and nothing names the file Bazel runs "
                       "for it, so its one case is named by that run alone")
    elif writers == {"bazel"}:
        out["writer"] = "bazel"
        expected = _bazel_cases(executable, target.get("shards") or 0)
        for number, names in sorted(found.items()):
            if set(expected) != set(names):
                unknown.append(
                    f"{label}: the report Bazel wrote in run {number} and the graph name its cases "
                    f"differently (only in the report: {sorted(set(names) - set(expected))}; "
                    f"only in the graph: {sorted(set(expected) - set(names))})")
        out["tests"] = [
            {"name": name, "kind": "target",
             "evidence": _order({"graph"} | ({"run"} if name in reported else set()))}
            for name in expected]
    elif writers == {"test"}:
        out["writer"] = "test"
        out["tests"] = [{"name": name, "kind": "case", "evidence": ["run"]}
                        for name in sorted(reported)]
        _hold_run(label, out["tests"], found, Skips(label, skips, skips_path), run, unknown)
    out["status"] = target_status(out["tests"], unknown)
    return out


def _unexpected_anywhere(targets):
    """Name each case that a target's own name filter leaves out and no target expects. Targets
    that split a file by patterns run all of it only where the patterns leave no gap."""
    expected = {test["name"] for target in targets for test in target["tests"]}
    for target in targets:
        for row in target.get("absent", ()):
            if row.get("filter") is not None and row["name"] not in expected:
                target["unknown"].append(
                    f"{target['label']}: {row['name']}: {row['reason']}, and no target of the "
                    "inventory expects it, so nothing says that it runs at all")
                target["status"] = target_status(target["tests"], target["unknown"])


def read_labels(path):
    """The mangled-name-to-label map collect.sh writes beside the per-target evidence
    directories, one `<mangled>\\t<label>` a line."""
    rows = {}
    with open(path) as handle:
        for raw in handle:
            line = raw.rstrip("\n")
            if not line:
                continue
            mangled, _, label = line.partition("\t")
            if not mangled or not label:
                raise evidence.Incomplete(f"{path}: a row is not <mangled>\\t<label>")
            rows[mangled] = label
    return rows


def label_collisions(labels, mapping):
    """Each pair of distinct labels that share a mangled name, since the per-target evidence
    directories are keyed by that name and a collision would read one target's evidence for
    another. The labels.tsv map, where given, must round-trip each label through its mangle."""
    lines = []
    by_mangled = {}
    for label in labels:
        by_mangled.setdefault(evidence.mangle(label), []).append(label)
    for mangled, shared in sorted(by_mangled.items()):
        if len(shared) > 1:
            lines.append(f"the labels {', '.join(sorted(shared))} share the on-disk name {mangled}")
        elif mapping is not None and mapping.get(mangled) not in (None, shared[0]):
            lines.append(f"the labels map binds {mangled} to {mapping[mangled]}, not {shared[0]}")
    return lines


def build(plan_doc, *, census, cases, bun_rows, lists_dir, shard_lists_dir, run_lists_dir,
          testlogs_dir, skips, skips_path, hand, commit, labels=None, unreadable=None, unread=(),
          bep=None):
    """The inventory: one target for each plan entry, merging the static census and the run's
    evidence. The file is complete only when every target is complete and it names a target.

    `unreadable` names what the gatherer of this evidence could not read, so a list the inventory
    was to be built from and was not makes the file UNKNOWN rather than silently leaving its rows
    out. It is None where nothing gives the gatherer's account, whether nobody asked for it or
    the file that holds it could not be read, and the file records and names that: a gathering
    that reported UNKNOWN and a gatherer nobody read are otherwise one document.
    `unread` names what the caller itself could not read while assembling this build.

    `bep` is the build event file of the run that wrote the reports. The subtests and the skips
    of the inventory come from that run, so the file records it as `evidence_run`, and a run that
    left tests out by name, or whose command line holds a word nothing here knows, makes the file
    UNKNOWN as it does the observations of that run.

    `restricted` and `excluded` are the public test targets the plan's target selection left out
    and the tests no full run selects, so that the file accounts for every test target."""
    unknown = [*(unreadable or ()), *unread, *plan_doc.get("unknown", ())]
    if unreadable is None:
        unknown.append("nothing says what the gatherer of this evidence could not read, so a "
                       "gathering that reported UNKNOWN reads as one that found everything")
    restricted = plan_doc.get("restricted")
    if restricted is None:
        unknown.append("the plan does not say whether it holds every public test target or a "
                       "selection of them")
    excluded = plan_doc.get("excluded")
    if excluded is None:
        unknown.append("the plan does not say which tests no full run selects, so nothing "
                       "accounts for a target the inventory holds no list for")
    planned_at = plan_doc.get("commit")
    if not planned_at or planned_at != commit:
        unknown.append(f"the plan's rule graph is of {planned_at or 'no commit it names'} and this "
                       f"evidence of {commit}, so a target added between them would be in no list")
    evidence_run = read = None
    if bep is None:
        unknown.append("no build event file of the run that wrote the reports was given, so "
                       "nothing says which run the inventory is made from")
    else:
        read = evidence.read_bep(bep)
        evidence_run = {key: read[key] for key in ("invocation", "options", "option_words")}
        unknown.extend(evidence.run_problems(bep, read, testlogs_dir))
        filtered = evidence.filters(read["options"] or ())
        if filtered:
            unknown.append(f"{bep}: the run the inventory is made from ran with "
                           f"{', '.join(filtered)}, so tests were left out of it by name")
    mapping = None
    if labels:
        try:
            mapping = read_labels(labels)
        except evidence.Incomplete as error:
            unknown.append(str(error))
    planned = plan_doc["targets"]
    labelled = [target["label"] for target in planned]
    unknown.extend(label_collisions(labelled, mapping))
    cases_by_label = {answer["Label"]: answer for answer in cases}
    census_by_label = {}
    known = set(labelled)
    for answer in census:
        if answer.get("Label") in known:
            census_by_label[answer["Label"]] = answer
        else:
            unknown.append(f"the census answers for {answer.get('Label')}, which is no target of "
                           "the plan")

    run = Run(read, testlogs_dir, planned)
    targets = []
    for target in planned:
        runner, label = target.get("runner"), target["label"]
        declared = {"run": run, "skips": skips, "skips_path": skips_path}
        if runner in GO_RUNNERS:
            built = _go_target(
                target, census=census_by_label.get(label), answer=cases_by_label.get(label),
                lists_dir=lists_dir, shard_lists_dir=shard_lists_dir,
                run_lists_dir=run_lists_dir, hand=hand, **declared)
            if runner == "go+bun" and target.get("bun"):
                bun = _bun_target(target, bun_rows=bun_rows, hand=hand, **declared)
                built["bun"] = bun["bun"]
                built["tests"].extend(bun["tests"])
                built["absent"].extend(bun["absent"])
                built["computed"].extend(bun["computed"])
                built["unknown"].extend(line for line in bun["unknown"]
                                        if line not in built["unknown"])
                built["status"] = target_status(built["tests"], built["unknown"])
        elif runner == "bun":
            built = _bun_target(target, bun_rows=bun_rows, hand=hand, **declared)
        else:
            built = _harness_target(target, **declared)
        targets.append(built)

    _unexpected_anywhere(targets)
    if not targets:
        unknown.append("the inventory names no target")
    complete = not unknown and all(target["status"] == "complete" for target in targets)
    return {
        "schema": SCHEMA,
        "commit": commit,
        "status": "complete" if complete else "unknown",
        "restricted": restricted,
        "excluded": excluded,
        "unreadable": None if unreadable is None else list(unreadable),
        "evidence_run": evidence_run,
        "targets": targets,
        "unknown": sorted(unknown),
    }


def problems(document):
    """Each item a non-complete inventory is about, named."""
    lines = list(document["unknown"])
    for target in document["targets"]:
        if target["status"] != "complete":
            if target["unknown"]:
                lines.extend(target["unknown"])
            else:
                lines.append(f"{target['label']}: names no expected test")
    return lines
