"""The one reader of a run's leg inventory: the selection.json of its ci-targets artifact.

Every reader of a run's test-leg evidence (`bazel/coverage-list.py --from-bep` and
`tools/bazelci/cmd/test-times`, which holds the same contract in Go) asks this module which legs
the run started and what each of them owes, rather
than reading the artifacts it happens to hold or a job's display name. A run can lack one leg's
evidence and hold every other leg's: a leg that was cancelled, whose upload failed, or whose
ordinary run wrote no build-event file (a non-empty part that fails by name, .github/scripts/
ci-leg.sh, still uploads its other files), and nothing in the others' artifacts says so.

What a started leg owes is its artifact, and in it its ordinary run's build-event file at
ordinary/bep.json, read by that exact path and never through a copy elsewhere in the artifact,
with a test result for each label of its part; a leg of no test owes its empty-part record
instead. A label with no result is named, the sample partial, as the browser rows already are
(.github/scripts/ci-ok-browser-rows.sh).

The manifest is .github/scripts/ci-targets/targets.py's: run_id, complete, started (the test jobs
the run's route starts) and legs.<job>.<leg>, each leg with its `labels`. Every job keeps a
partition entry, an empty leg where the route selected no test of it, so `started` is what says
which legs run: a named dispatch starts one test job, the release route test-x86_64 alone, and
every other route all three, a pull request's among them, whose gate says whether they ran (below).

A manifest written before `started` existed cannot say which jobs its route started. Rather than
read such a run as complete, or refuse every run recorded before this contract, a reader of one
takes the jobs that kept at least one artifact as the jobs that started, and says so: `legs`
returns that reason with the legs, and each reader prints it, so no one reads that weaker reading
as this check.

On a pull request, the gate job (.github/scripts/ci-targets/gate.py) decides beside `targets`
whether the run tests at all, so a selection's `started` names the jobs its route would start, and
the gate's record, gate.json in the run's ci-gate-<attempt> artifact (GitHub keeps the newest
attempt's alone, deleting a re-run job's earlier artifacts), says whether they did: the newest
attempt's governs the legs that ran last. A run whose gate decided `check` started them, as did
one whose earlier gate decided `test`; a run whose gate decided anything else started no test job,
so its inventory is empty, with the line that says why. A draft's run starts no `targets`, so it
keeps no selection to read. A download without the ci-gate artifacts reads a pull request's run by
its selection alone, and each leg it owes is then missing; `gh run download <run> -p 'ci-gate-*'`
adds the records.
"""

import json
from pathlib import Path

# The manifest, in the artifact the targets job uploads.
SELECTION_ARTIFACT = "ci-targets"
SELECTION_FILE = "selection.json"
# The pull request's gate record, in the artifact the gate job uploads, one each attempt
# (<name>-<attempt>), and the decisions it may hold: .github/scripts/ci-targets/gate.py's
# DECISIONS, the closed set the gate writes, then the decisions an earlier gate wrote, which a run
# recorded before it still holds. A record of any other decision is unread.
GATE_ARTIFACT = "ci-gate"
GATE_FILE = "gate.json"
GATE_DECISIONS = ("check", "draft", "stale", "held", "test", "tested-before", "testing-now", "unapproved")
# The decisions of a run that started its selection's legs: the gate's `check`, and `test`, the
# earlier gate's. A run of any other decision started no test job.
GATE_TESTED = ("check", "test")
# What a started leg owes: the invocation of its ordinary run, or, for a leg of no test, the
# record ci-leg.sh writes in its place (.github/scripts/ci-leg.sh).
ORDINARY_BEP = ("ordinary", "bep.json")
EMPTY_PART = "empty-part"


class Unreadable(Exception):
    """The manifest does not say which legs the run started. The message says why, and a reader
    of it reports UNKNOWN: without the inventory, no sample of the run's evidence is complete."""


class Leg:
    """A leg the run started: the artifact it owes, and the labels of its part."""

    def __init__(self, job, number, labels):
        self.job, self.number, self.labels = job, number, labels
        self.artifact = f"bazel-bep-{job}-{number}"

    @property
    def empty(self):
        return not self.labels

    def owes(self):
        """What the leg's artifact must hold, as a (path, why) pair: the invocation of its
        ordinary run, or, for a leg of no test, its empty-part record."""
        if self.empty:
            return EMPTY_PART, f"{self.artifact} ran no test and holds no {EMPTY_PART} record"
        return "/".join(ORDINARY_BEP), (f"{self.artifact} ran {len(self.labels)} target(s) and holds no "
                                        f"{'/'.join(ORDINARY_BEP)}, so what it ran is unknown")

    def unreported(self, results):
        """The labels of the leg's part that `results`, the labels its ordinary build-event file
        holds a test result of, does not hold, sorted; a label is read without the main
        repository's `@@` (canonical_label), as the manifest names it."""
        held = {canonical_label(label) for label in results}
        return sorted(label for label in self.labels if canonical_label(label) not in held)

    def unreported_why(self, results):
        """The UNKNOWN reason for the labels `unreported` names, or None where it names none."""
        missing = self.unreported(results)
        if not missing:
            return None
        shown = ", ".join(missing[:5]) + (f" and {len(missing) - 5} more" if len(missing) > 5 else "")
        return (f"{self.artifact}'s ordinary/bep.json holds no test result for {len(missing)} label(s) of its "
                f"part: {shown}, so the sample is partial")

    def short_of(self, directory, results=None):
        """Why the leg's evidence under `directory` (the run's download) is short of what it
        owes, or None where it holds all of it: its artifact; in it, its empty-part record where
        its part is empty, else its ordinary/bep.json by that exact path; and in that file a test
        result for each label of its part. `results`, where the caller has read that file already,
        is its test-result labels, so it is read once; else it is read here (bep_results). Every
        reader of the run's evidence makes this one decision, and goes on to its own reading only
        where it returns None."""
        path = Path(directory) / self.artifact
        if not path.is_dir():
            return (f"the run's selection says its route started this leg, and the run holds no artifact "
                    f"{self.artifact}: the sample is partial")
        owed, why = self.owes()
        if not (path / owed).is_file():
            return why
        if self.empty:
            return None
        if results is None:
            try:
                results = bep_results(path.joinpath(*ORDINARY_BEP))
            except (OSError, UnicodeError, ValueError) as error:
                return unreadable_why(self.artifact, error)
        return self.unreported_why(results)


def unreadable_why(artifact, error, run="ordinary"):
    """The UNKNOWN reason for a leg whose <run>/bep.json cannot be read: a cut last event, as a
    cancelled leg's evidence step can keep, is not the record of a run."""
    return f"{artifact}'s {run}/bep.json cannot be read ({error}), so what it ran is unknown"


def unowed(legs, held):
    """The artifacts of `held` that no leg of `legs` owes, sorted: an artifact of a leg the run's
    manifest does not say its route started. ci.yaml's one leg upload names each artifact after a
    started leg, so such an artifact means the manifest and the evidence disagree, and every
    reader refuses it rather than reading it or passing it over."""
    return sorted(set(held) - {leg.artifact for leg in legs})


def unowed_why(artifact):
    """The UNKNOWN reason for an artifact `unowed` names."""
    return (f"{artifact} is no leg the run's selection says its route started: the manifest and the "
            f"evidence disagree")


def bep_results(path):
    """The labels of the testResult events of the build-event file at `path` (one JSON event a
    line, as Bazel's --build_event_json_file writes it)."""
    labels = set()
    with open(path, encoding="utf-8") as handle:
        for line in handle:
            if '"testResult"' in line:
                label = json.loads(line).get("id", {}).get("testResult", {}).get("label")
                if label:
                    labels.add(label)
    return labels


def canonical_label(label):
    """`label` without the main repository's `@@` (`@@//pkg:t` is `//pkg:t`)."""
    return label[2:] if label.startswith("@@//") else label


def read_selection(directory, run_id):
    """The manifest of <directory>/ci-targets/selection.json, checked against `run_id`.

    Raises Unreadable where it is missing, is not one JSON object, names another run, does not say
    its selection is complete, or holds no legs.<job>.<leg>."""
    path = Path(directory) / SELECTION_ARTIFACT / SELECTION_FILE
    try:
        selection = json.loads(path.read_text(encoding="utf-8"))
    except OSError as error:
        raise Unreadable(f"{path} cannot be read ({error}), so which legs run {run_id} started is unknown: "
                         f"download it beside them, gh run download {run_id} -p 'bazel-bep-*' "
                         f"-p {SELECTION_ARTIFACT} -D {directory}") from error
    except ValueError as error:
        raise Unreadable(f"{path} is not JSON ({error})") from error
    if not isinstance(selection, dict):
        raise Unreadable(f"{path} is not one JSON object")
    if str(selection.get("run_id")) != str(run_id):
        raise Unreadable(f"{path} names run {selection.get('run_id')}, not run {run_id}")
    if selection.get("complete") is not True:
        raise Unreadable(f"{path} does not say its selection is complete")
    legs = selection.get("legs")
    if not isinstance(legs, dict) or not legs or not all(isinstance(by_leg, dict) and by_leg
                                                         for by_leg in legs.values()):
        raise Unreadable(f"{path} holds no legs.<job>.<leg>")
    return selection


def gate_decision(directory, run_id):
    """The decision of the run's pull-request gate, from the newest attempt's
    <directory>/ci-gate-<attempt>/gate.json, or None where the download holds no gate record
    (every route but a pull request's has none). A record that is not JSON, is of another run,
    names another attempt than its artifact, or holds a decision outside GATE_DECISIONS is
    unread: no record and an unreadable one are different answers."""
    attempts = sorted((int(path.name.rsplit("-", 1)[1]), path) for path in Path(directory).glob(f"{GATE_ARTIFACT}-*")
                      if path.name.rsplit("-", 1)[1].isdigit())
    if not attempts:
        return None
    attempt, folder = attempts[-1]
    path = folder / GATE_FILE
    if not path.exists():
        raise Unreadable(f"{folder} holds no {GATE_FILE}, so whether run {run_id} tested is unknown")
    try:
        gate = json.loads(path.read_text(encoding="utf-8"))
    except (OSError, ValueError) as error:
        raise Unreadable(f"{path} cannot be read as JSON ({error}), so whether run {run_id} tested is unknown") from error
    if not isinstance(gate, dict) or str(gate.get("run_id")) != str(run_id):
        raise Unreadable(f"{path} is no gate record of run {run_id}")
    if str(gate.get("run_attempt")) != str(attempt):
        raise Unreadable(f"{path} names attempt {gate.get('run_attempt')}, not the {attempt} its artifact does")
    if gate.get("decision") not in GATE_DECISIONS:
        raise Unreadable(f"{path} holds the decision {gate.get('decision')!r}, which no gate writes")
    return gate["decision"]


def legs(directory, run_id, held):
    """([Leg], reason) of every leg the run started: the legs of its `started` jobs, or none where
    its pull-request gate decided that it tests nothing (any decision but GATE_TESTED's).

    `held` is the artifact names the run's download holds, read only for a manifest written before
    `started` existed; `reason` is then the one line a reader prints to say how it read the run
    (that older manifest, or the gate's decision), and None for a manifest that names its started
    jobs itself."""
    selection = read_selection(directory, run_id)
    decision = gate_decision(directory, run_id)
    if decision not in (None, *GATE_TESTED):
        return [], f"run {run_id}'s pull-request gate decided {decision}, so it started no test job"
    by_job = selection["legs"]
    started, reason = selection.get("started"), None
    if started is None:
        started = sorted(job for job in by_job
                         if any(f"bazel-bep-{job}-{leg}" in held for leg in by_job[job]))
        reason = (f"run {run_id}'s selection predates the `started` key, so the jobs that kept no artifact "
                  f"are read as jobs its route did not start: {', '.join(started) or 'no job'} started")
    elif not isinstance(started, list) or not all(isinstance(job, str) for job in started):
        raise Unreadable(f"{Path(directory) / SELECTION_ARTIFACT / SELECTION_FILE}'s started is no list of jobs")
    elif unknown := [job for job in started if job not in by_job]:
        raise Unreadable(f"{Path(directory) / SELECTION_ARTIFACT / SELECTION_FILE} says its route started "
                         f"{', '.join(unknown)}, for which it holds no leg")
    out = []
    for job in sorted(started):
        for number, entry in sorted(by_job[job].items()):
            labels = entry.get("labels") if isinstance(entry, dict) else None
            if not isinstance(labels, list):
                raise Unreadable(f"{Path(directory) / SELECTION_ARTIFACT / SELECTION_FILE}: leg {number} of {job} "
                                 f"holds no labels, so whether it ran a test is unknown")
            out.append(Leg(job, number, labels))
    return out, reason
