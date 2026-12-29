"""The inventory against a run's observations: pass, fail or incomplete.

The comparison starts from nothing being complete. Each run number of each target must end each
name the inventory expects, and `inventory.outcomes` alone says if it did. A name it did not end is
a finding with its reason, and a verdict with a finding is never a pass.

Each observation file is judged on its own against the inventory, so two runs that agree with each
other but both lack an expected test are incomplete, never a pass. A report of the selector or of
the runner does not show that a test ran: only a result for the test itself does.

The reference runs hold the inventory to a run that executed the tests, and each is held to the
same rule as the run under test. A reference is itself judged before it is believed: one that
enumerated nothing, that came from a cache, that names an unread item, that is of another commit,
that left tests out by name, or that is the very run under test, holds the inventory to nothing.
Names are matched in both directions and never counted: a name a reference ended and the run did
not, or the run ended and a reference did not, is a finding.

One rule holds for every document it reads: what the document does not say, what it says it could
not read and what narrowed it is a finding.
"""

from inventory import outcomes
from inventory.evidence import ROLES, filters

SCHEMA = "legion.inventory.verdict.v1"
# The findings that show a defect in the run. Any other finding is missing evidence.
FAIL_KINDS = {"double-result", "undeclared-skip"}
EXIT = {"pass": 0, "fail": 1, "incomplete": 2}
# What a finding calls a name that a run number reports and did not end, by its state.
NOT_ENDED = {
    outcomes.DOUBLE: "double-result",
    outcomes.UNREPORTED: "test-unreported",
    outcomes.UNFINISHED: "test-not-ended",
    outcomes.LEFT_OUT: "test-not-observed",
}


def code(verdict):
    """The process exit code of a verdict: 0 pass, 1 fail, 2 incomplete."""
    return EXIT[verdict]


def _finding(findings, kind, detail, *, run=None, label=None):
    findings.append({"kind": kind, "run": run, "label": label, "detail": detail})


def _identities(document):
    """What names a run: the id its caller gave it and the invocation its own events carry. A
    copy of one run under another name keeps the invocation, so the two are one run."""
    return {value for value in (document.get("run"), document.get("invocation")) if value}


def _run_name(run):
    """A run as a finding names it. A document a reader wrote by hand can carry no id."""
    return run or "an unnamed run"


def _read(document, reporting):
    """What each target of a run says of each name, as {label: {run number: {name: outcome}}}.

    `reporting` holds the targets of the inventory that report cases of their own. A report Bazel
    wrote ends a name of any other target alone: its one case is the one the rule graph names."""
    return {target["label"]: outcomes.outcomes(target,
                                               graph_named=target["label"] not in reporting)
            for target in document.get("targets", ())}


def _ended_by_any(found):
    return set().union(*outcomes.ended_names(found).values())


def _judge(test, label, view, answers):
    """One expected test in one run: a (kind, detail) for each run number that did not end it, the
    results of those that did, and the other target that ended it where this one skipped it.

    A skip ends nothing. It is no problem only where the declaration of the skip names another
    target, and that target ended the test in this run. `answers` holds the targets of the run
    that can answer so: those whose result no cache served."""
    name = test["name"]
    problems, results, elsewhere = [], [], None
    for number, names in sorted(view[label].items()):
        outcome = names.get(name)
        if outcome is None:
            problems.append(("test-not-observed",
                             f"{name}: expected but run {number} reports no result"))
        elif outcome.ended:
            results.append(outcome.state)
        elif outcome.state != outcomes.SKIPPED:
            problems.append((NOT_ENDED[outcome.state],
                             f"{name}: in run {number}: {outcome.detail}"))
        else:
            if "conditional" not in test:
                problems.append(("undeclared-skip", f"{name}: reported skipped and the inventory "
                                                    "gives it no conditional entry"))
            named = (test.get("conditional") or {}).get("runs_in") or ()
            elsewhere = outcomes.ended_in(name, label, named, answers)
            if elsewhere is None:
                reason = (f"{', '.join(named)}, which its declaration names, did not end it in "
                          "this run" if named else "its declaration names no target that runs it")
                problems.append(("test-skipped",
                                 f"{name}: run {number} skipped it, and {reason}"))
    return problems, results, elsewhere


def _document_problems(findings, document, kind, commit, *, role=None):
    """What a run's observations do not say about themselves: its commit, the configuration it
    ran in, its role, what it left out by name, and each item it could not read. An observation
    that names no commit or another commit than the inventory judges a different tree.

    A filter is read on every run and not on the reference alone. A subtest whose name the code
    computes is expected only because a run reported it, so a filter on the run under test can
    take a name out of the run and nothing else would say so."""
    run = document.get("run")
    for line in document.get("unknown") or ():
        _finding(findings, f"{kind}-unknown", line, run=run)
    for key, what in (("unknown", "what of it could not be read"),
                      ("unreadable", "what its gatherer could not read")):
        if not isinstance(document.get(key), list):
            _finding(findings, f"{kind}-unknown", f"the run does not say {what}", run=run)
    if not run:
        _finding(findings, f"{kind}-unknown",
                 "the run carries no id, so no reader can tell its findings from another run's")
    if not document.get("invocation"):
        _finding(findings, f"{kind}-unknown",
                 "the run names no invocation, so a copy of it under another name cannot be told "
                 "from a second run", run=run)
    options = document.get("options")
    words = document.get("option_words")
    if options is None:
        _finding(findings, f"{kind}-unknown",
                 "the run records no parsed options, so nothing says whether it left tests out "
                 "by name", run=run)
    elif type(words) is not int or words < max(1, len(options)):
        _finding(findings, f"{kind}-unknown",
                 f"the run keeps {len(options)} options out of {words} words read, so its list "
                 "of options does not say what it left out by name", run=run)
    # The configuration is what the run was told to be; the options are what its own events
    # recorded. A filter in either leaves tests out by name.
    filtered = filters([document.get("configuration") or "", *(options or ())])
    if filtered:
        _finding(findings, f"{kind}-filtered",
                 f"the run ran with {', '.join(filtered)}, so tests were left out of it by name",
                 run=run)
    for target in document.get("targets", ()):
        if not isinstance(target.get("cached"), bool):
            _finding(findings, f"{kind}-unknown",
                     "the run does not say whether the result came from a cache",
                     run=run, label=target["label"])
        for line in outcomes.shape_problems(target):
            _finding(findings, f"{kind}-unknown", line, run=run, label=target["label"])
        for row in target.get("tests", ()):
            if row.get("result") not in outcomes.RESULTS:
                _finding(findings, f"{kind}-unknown",
                         f"{row['name']}: its result is {row.get('result')!r}, which is none of "
                         f"{', '.join(outcomes.RESULTS)}", run=run, label=target["label"])
    found = document.get("commit")
    if not found:
        _finding(findings, f"{kind}-commit", "the run names no commit", run=run)
    elif commit and found != commit:
        _finding(findings, f"{kind}-commit",
                 f"the run is of {found} and the inventory of {commit}", run=run)
    configuration = document.get("configuration")
    if not configuration:
        _finding(findings, f"{kind}-configuration",
                 "the run names no configuration, so no reader can tell which one it judges",
                 run=run)
    found_role = document.get("role")
    if found_role not in ROLES:
        _finding(findings, f"{kind}-role",
                 f"the run names the role {found_role!r}, which is none of {', '.join(ROLES)}",
                 run=run)
    elif role is not None and found_role != role:
        _finding(findings, f"{kind}-role",
                 f"the run names the role {found_role!r} and is used as the {role}", run=run)


def _reference_problems(findings, reference, view, commit, observed):
    """Whether a reference run can hold the inventory to anything at all."""
    run = reference.get("run")
    _document_problems(findings, reference, "reference", commit, role="reference")
    if not any(_ended_by_any(found) for found in view.values()):
        _finding(findings, "reference-empty",
                 "the reference run ended no test, so it holds the inventory to nothing", run=run)
    for target in reference.get("targets", ()):
        if target.get("cached"):
            _finding(findings, "reference-cached",
                     "the reference result came from a cache, so no run of it is evidence",
                     run=run, label=target["label"])
    # A run read under another name is still that run, and the invocation its events carry says
    # so where its id does not.
    shared = sorted(_identities(reference) & observed)
    if shared:
        _finding(findings, "reference-is-observed",
                 f"the reference is the run under test ({', '.join(shared)}), so it holds that "
                 "run to its own names", run=run)


def _against_reference(findings, expected, known, run, view):
    """Every name the reference run ended must be in the inventory: an inventory is only as good
    as the run it was derived from, and a name taken out of it by hand would otherwise agree with
    a run that never executed the test. A target the inventory names and could not read whole is
    already UNKNOWN, and its short list is no trimmed one; one it says it leaves out is accounted
    for where it says so."""
    for label, found in sorted(view.items()):
        ended = _ended_by_any(found)
        if label not in expected:
            if ended and label not in known:
                _finding(findings, "inventory-trimmed",
                         f"the reference run ended {len(ended)} tests of it and the inventory "
                         "names it not", run=run, label=label)
            continue
        for name in sorted(ended - expected[label]):
            _finding(findings, "inventory-trimmed",
                     f"{name}: the reference run ended it and the inventory does not expect it",
                     run=run, label=label)


def _reference_holds(findings, compared, reference, view):
    """The targets this reference holds to their names, each judged by the rule the run under test
    is judged by: a reference that did not end an expected test is no unchanged run with nothing
    left out. One that ended nothing of a target holds it to nothing, which is said once and not
    for each of its names.

    A reference is evidence for the names a target computes, as the run of the inventory is, so it
    must have passed: two runs that failed at one place name the same short list."""
    held, run = set(), reference.get("run")
    rows = {row["label"]: row for row in reference.get("targets", ())}
    answers = outcomes.fresh(rows.values(), view)
    for target, _ in compared:
        label = target["label"]
        if label not in view:
            continue
        for line in outcomes.unpassed(rows[label]):
            _finding(findings, "reference-incomplete", line, run=run, label=label)
        judged = [_judge(test, label, view, answers) for test in target["tests"]]
        if not any(results or elsewhere for _, results, elsewhere in judged):
            continue
        held.add(label)
        for problems, _, _ in judged:
            for _, detail in problems:
                _finding(findings, "reference-incomplete", detail, run=run, label=label)
    return held


def _reference_agreement(findings, references, views):
    """Where two runs of one target ended different names, the comparison says so: a run that
    executed another subtest would read as complete against a count. Each run number of a
    reference is such a run. A reference that did not run a target at all holds that target's
    names to nothing; one that ran it and ended none of its tests disagrees with the one that
    ended them, which is the widest disagreement there is."""
    # A run's id is what its caller named it, so two copies of one run under two names would
    # otherwise read as two references. The invocation its events carry is the run itself.
    invocations = [reference.get("invocation") or reference.get("run") for reference in references]
    for first, invocation in enumerate(invocations):
        # Two references that name no invocation at all are not thereby one run; each is already
        # refused for naming none.
        if invocation is not None and invocation in invocations[:first]:
            _finding(findings, "reference-repeated",
                     f"two references carry the invocation {invocation}, so one of them is a "
                     "second reading of the other", run=references[first].get("run"))
    for label in sorted({label for view in views for label in view}):
        ended = []
        for reference, view in zip(references, views):
            if label not in view:
                continue
            name, found = _run_name(reference.get("run")), outcomes.ended_names(view[label])
            if len(found) < 2:
                ended.append((name, _ended_by_any(view[label])))
            else:
                ended.extend((f"{name} (run {number})", names)
                             for number, names in sorted(found.items()))
        for name in sorted(set().union(*(names for _, names in ended))):
            held = sorted(run for run, names in ended if name in names)
            if len(held) < len(ended):
                without = sorted(run for run, names in ended if name not in names)
                _finding(findings, "reference-disagrees",
                         f"{name}: the reference runs {', '.join(held)} ended it and "
                         f"{', '.join(without)} did not", label=label)


def _writer_problems(findings, compared, document, kind):
    """Each target of this run whose reports came from another writer than the inventory's did.
    Bazel writes a report only where the test wrote none, so the two runs did not report the same
    thing, whatever names their reports hold. The last attempt of each shard is read, as it is for
    the names."""
    rows = {row["label"]: row for row in document.get("targets", ())}
    for target, _ in compared:
        row = rows.get(target["label"])
        if row is None or not target.get("writer"):
            continue
        found = sorted({action.get("writer") or "no writer it names"
                        for shards in outcomes.standing(row).values()
                        for action in shards.values()})
        if found != [target["writer"]]:
            _finding(findings, f"{kind}-writer",
                     f"the inventory expects the report {target['writer']} writes and this run's "
                     f"came from {', '.join(found) or 'no test action it names'}",
                     run=document.get("run"), label=target["label"])


def _inventory_problems(findings, inventory, observed, *, subset):
    """What the inventory does not say about itself: each item it could not read, the commit it
    is of, what a target selection left out of it, and the run its evidence came from."""
    lines = inventory.get("unknown") or []
    for line in lines:
        _finding(findings, "inventory-unknown", line)
    if inventory.get("status") != "complete" and not lines:
        _finding(findings, "inventory-unknown", "the inventory is not complete")
    if not inventory.get("targets"):
        _finding(findings, "inventory-empty", "the inventory names no target")
    if not inventory.get("commit"):
        _finding(findings, "inventory-unknown", "the inventory names no commit")
    restricted = inventory.get("restricted")
    if restricted is None:
        _finding(findings, "inventory-unknown",
                 "the inventory does not say whether it holds every public test target or a "
                 "selection of them")
    elif restricted and not subset:
        _finding(findings, "inventory-restricted",
                 f"a target selection left {len(restricted)} public test targets out of the "
                 f"inventory, the first of them {sorted(restricted)[0]}, so it is no list of what "
                 "a full run must run")
    for key, what in (("unknown", "what of it could not be read"),
                      ("excluded", "which tests no full run selects"),
                      ("unreadable", "what the gatherer of its evidence could not read")):
        if not isinstance(inventory.get(key), list):
            _finding(findings, "inventory-unknown", f"the inventory does not say {what}")
    # The subtests a run names at run time are in the inventory because its evidence run reported
    # them. By design that run is a reference: an inventory made from the run under test expects
    # of it what it did, and one made from a run that left tests out by name holds a list that
    # run could not have filled.
    run = inventory.get("evidence_run") or {}
    source = run.get("invocation")
    if not source:
        _finding(findings, "inventory-unknown",
                 "the inventory does not say which run its evidence came from")
    else:
        if source in observed:
            _finding(findings, "inventory-is-observed",
                     f"the inventory was made from the run under test ({source}), so it holds "
                     "that run to its own names")
        options, words = run.get("options"), run.get("option_words")
        if options is None or type(words) is not int or words < max(1, len(options)):
            _finding(findings, "inventory-unknown",
                     f"the inventory keeps {len(options or ())} options of its evidence run out "
                     f"of {words} words read, so nothing says whether that run left tests out by "
                     "name")
        elif filters(options):
            _finding(findings, "inventory-filtered",
                     "the run the inventory's evidence came from ran with "
                     f"{', '.join(filters(options))}, so tests were left out of the list it made")


def compare(inventory, observations, *, require_uncached=False, references=(), subset=False):
    """The verdict: fail where a finding shows a defect, incomplete where any other finding is
    left, and pass where there is none. Pass needs at least one observation file and one target
    compared.

    Two things a caller can waive, and the verdict carries both in `waived`: `subset` says that
    the inventory is judged as a selection of the public test targets, and a false
    `require_uncached` takes a result a cache served as a run of the test. `skips` holds each skip
    that is no finding, with the target of the same run that ended the test."""
    findings, skips = [], []
    waived = {"restricted": [], "cached": []}
    counts = {"targets": 0, "unknown": 0, "tests": 0, "ran": 0, "skipped": 0, "failed": 0}
    inventory_targets = inventory.get("targets", [])
    commit = inventory.get("commit")
    references = list(references)
    observed_runs = set()
    for observation in observations:
        observed_runs |= _identities(observation)

    _inventory_problems(findings, inventory, observed_runs, subset=subset)
    restricted = inventory.get("restricted") or []
    if subset:
        waived["restricted"] = sorted(restricted)

    compared = []
    for target in inventory_targets:
        label = target["label"]
        lines = target.get("unknown") or []
        for line in lines:
            _finding(findings, "inventory-unknown", line, label=label)
        if not target.get("tests"):
            _finding(findings, "inventory-empty", "the target names no expected test", label=label)
            continue
        whole = target.get("status") == "complete" and not lines
        if not whole:
            _finding(findings, "inventory-unknown",
                     f"the target is UNKNOWN: its {len(target['tests'])} enumerated tests are "
                     "compared and what it could not read stays named", label=label)
        compared.append((target, whole))

    # Each target the inventory accounts for: the ones it holds, the ones a selection left out,
    # which it names, and the ones no full run selects, each with its reason.
    known = {target["label"] for target in inventory_targets} | set(restricted)
    known |= {row["label"] for row in inventory.get("excluded") or ()}
    reporting = {target["label"] for target in inventory_targets
                 if target.get("writer") != "bazel"}
    expected = {target["label"]: {test["name"] for test in target["tests"]}
                for target, whole in compared if whole}

    # The cases a Bun target's own name filter leaves out, which Bun reports as skipped.
    left_out_by_filter = {target["label"]: {row["name"] for row in target.get("absent") or ()
                                            if row.get("filter") is not None}
                          for target, _ in compared}

    if not references:
        _finding(findings, "reference-missing",
                 "no reference run was given, so a name taken out of the inventory by hand "
                 "would agree with a run that never executed the test")
    views = [_read(reference, reporting) for reference in references]
    held = set()
    for reference, view in zip(references, views):
        run = reference.get("run")
        _reference_problems(findings, reference, view, commit, observed_runs)
        _against_reference(findings, expected, known, run, view)
        _writer_problems(findings, compared, reference, "reference")
        held |= _reference_holds(findings, compared, reference, view)
    _reference_agreement(findings, references, views)
    if references:
        for target, _ in compared:
            if target["label"] not in held:
                _finding(findings, "reference-uncovered",
                         "no reference run ended a test of it, so nothing holds its expected names",
                         label=target["label"])
    # The names each reference ended, for each target it ran.
    baselines = [(_run_name(reference.get("run")),
                  {label: _ended_by_any(found) for label, found in view.items()})
                 for reference, view in zip(references, views)]

    if not observations:
        _finding(findings, "observation-unknown", "no observation file was given")

    for observation in observations:
        run = observation.get("run")
        _document_problems(findings, observation, "observation", commit)
        _writer_problems(findings, compared, observation, "observation")
        view = _read(observation, reporting)
        observed_targets = {entry["label"]: entry for entry in observation.get("targets", [])}
        answers = outcomes.fresh(observed_targets.values(), view)
        for label in sorted(set(observed_targets) - known):
            _finding(findings, "unexpected-target",
                     "the run reports it and the inventory does not account for it",
                     run=run, label=label)
        for target, whole in compared:
            label = target["label"]
            tests = target["tests"]
            if label not in view:
                _finding(findings, "target-not-observed",
                         f"the inventory expects {len(tests)} tests of it and the run reports none",
                         run=run, label=label)
                continue
            counts["targets" if whole else "unknown"] += 1
            if observed_targets[label].get("cached"):
                if require_uncached:
                    _finding(findings, "cached-result", "the result came from a cache",
                             run=run, label=label)
                else:
                    waived["cached"].append({"run": run, "label": label})
            for test in tests:
                name = test["name"]
                counts["tests"] += 1
                problems, results, elsewhere = _judge(test, label, view, answers)
                for kind, detail in problems:
                    _finding(findings, kind, detail, run=run, label=label)
                ran_here = [found for found, ended in baselines if name in ended.get(label, ())]
                left_out = [found for found, ended in baselines
                            if label in ended and name not in ended[label]]
                if elsewhere and ran_here:
                    _finding(findings, "test-skipped",
                             f"{name}: the run skipped it, and the reference "
                             f"{', '.join(ran_here)} ended it in this target",
                             run=run, label=label)
                elif elsewhere:
                    skips.append({"run": run, "label": label, "name": name,
                                  "ended_in": elsewhere})
                if results and left_out:
                    _finding(findings, "test-not-in-reference",
                             f"{name}: the run ended it and the reference {', '.join(left_out)} "
                             "did not", run=run, label=label)
                if results and not problems and not elsewhere:
                    counts["ran"] += 1
                    counts["failed"] += "fail" in results
                elif elsewhere and not problems and not ran_here:
                    counts["skipped"] += 1
            if not whole:
                continue
            for name in sorted(set().union(*view[label].values()) - expected[label]):
                if name in left_out_by_filter[label] and all(
                        names[name].state == outcomes.SKIPPED
                        for names in view[label].values() if name in names):
                    continue
                _finding(findings, "unexpected-test",
                         f"{name}: reported but the inventory does not expect it",
                         run=run, label=label)

    if FAIL_KINDS & {finding["kind"] for finding in findings}:
        verdict = "fail"
    elif findings or counts["targets"] == 0 or not observations:
        verdict = "incomplete"
    else:
        verdict = "pass"
    findings.sort(key=lambda finding: (finding["kind"], finding["run"] or "",
                                       finding["label"] or "", finding["detail"]))
    return {
        "schema": SCHEMA,
        "commit": commit,
        "references": [reference.get("run") for reference in references],
        "verdict": verdict,
        "waived": waived,
        "skips": skips,
        "findings": findings,
        "summary": counts,
    }


def report(document):
    """The lines the command prints: the references it was held to, the counts, what the caller
    waived, each skip with the target that ended the test, and every finding, each item named."""
    counts = document["summary"]
    references = document["references"]
    lines = [
        f"verdict: {document['verdict']}",
        "references: " + (", ".join(str(run) for run in references) if references else "none"),
        f"compared {counts['targets']} complete targets and {counts['unknown']} UNKNOWN ones, "
        f"{counts['tests']} tests: {counts['ran']} ran, "
        f"{counts['skipped']} skipped here and ended in another target, {counts['failed']} failed",
    ]
    waived = document["waived"]
    if waived["restricted"]:
        lines.append(f"waived: the inventory is judged as a selection, and the verdict names the "
                     f"{len(waived['restricted'])} public test targets it leaves out")
    for row in waived["cached"]:
        lines.append(f"waived: {row['label']}: a cache served the result of {_run_name(row['run'])}")
    for skip in document["skips"]:
        lines.append(f"skipped: {skip['label']}: {skip['name']}: {_run_name(skip['run'])} skipped "
                     f"it here and ended it in {skip['ended_in']}")
    for finding in document["findings"]:
        where = finding["label"] or finding["run"] or ""
        lines.append(f"{finding['kind']}: {where}: {finding['detail']}".replace(": :", ":"))
    return lines
