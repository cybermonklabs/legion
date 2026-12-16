"""The one reader of a run's leg inventory: the selection.json of its ci-targets artifact.

Every reader of a run's test-leg evidence (`.github/scripts/go_cpu_record.py coverage`,
`bazel/coverage-list.py --from-bep` and `tools/bazelci/cmd/test-times`, which holds the same
contract in Go) asks this module which legs the run started and what each of them owes, rather
than reading the artifacts it happens to hold or a job's display name. A failed evidence upload
fails no test-arm64 or test-x86_64 leg (.github/ci-notes/ci-job-test-arm64.md#the-evidence-upload),
so a run can hold every leg's artifact but one and say nothing of the one it lacks.

The manifest is .github/scripts/ci-targets/targets.py's: run_id, complete, started (the test jobs
the run's route starts) and legs.<job>.<leg>, each leg with its `labels`. Every job keeps a
partition entry, an empty leg where the route selected no test of it, so `started` is what says
which legs run: a named dispatch starts one test job, and the release route test-x86_64 alone.

A manifest written before `started` existed cannot say which jobs its route started. Rather than
read such a run as complete, or refuse every run recorded before this contract, a reader of one
takes the jobs that kept at least one artifact as the jobs that started, and says so: `legs`
returns that reason with the legs, and each reader prints it, so no one reads that weaker reading
as this check.
"""

import json
from pathlib import Path

# The manifest, in the artifact the targets job uploads.
SELECTION_ARTIFACT = "ci-targets"
SELECTION_FILE = "selection.json"
# What a started leg owes: the invocation of its ordinary run, or, for a leg of no test, the
# record ci-leg.sh writes in its place (.github/scripts/ci-leg.sh).
ORDINARY_BEP = ("ordinary", "bep.json")
EMPTY_PART = "empty-part"


class Unreadable(Exception):
    """The manifest does not say which legs the run started. The message says why, and a reader
    of it reports UNKNOWN: without the inventory, no sample of the run's evidence is complete."""


class Leg:
    """A leg the run started: the artifact it owes, and whether it ran any test."""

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


def legs(directory, run_id, held):
    """([Leg], reason) of every leg the run started: the legs of its `started` jobs.

    `held` is the artifact names the run's download holds, read only for a manifest written before
    `started` existed; `reason` is then the one line a reader prints to say it read that older
    manifest, and None for a manifest that names its started jobs itself."""
    selection = read_selection(directory, run_id)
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
