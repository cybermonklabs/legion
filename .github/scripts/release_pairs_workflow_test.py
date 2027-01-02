"""Run the steps of dispatch-release-pairs.yaml, and the Listener publisher's step that starts it, with
a fake gh that keeps release assets in a directory and records each run it starts."""

import itertools
import json
import os
import shutil
import subprocess
import tempfile
import unittest
from pathlib import Path

import yaml

from release_workflows_test import eval_expr, workflow_on

ROOT = Path(__file__).resolve().parents[2]
PAIRS = ROOT / ".github/workflows/dispatch-release-pairs.yaml"
LISTENER = ROOT / ".github/workflows/release-envoy-listener.yaml"
SCRIPT = ROOT / ".github/scripts/release-pairs.sh"
REPOSITORY = "cybermonklabs/legion"
RELEASE = "legion-envoy-v3.0.0"
COMMIT = "1" * 40
EARLIER = "e" * 40
FLOOR = "f" * 40
PREVIOUS = "a" * 40

FAKE_GH = r"""#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >> "$GH_STATE/calls"
refuse() {
  local left
  left=$(cat "$GH_STATE/refuse" 2> /dev/null || echo 0)
  if ((left > 0)); then
    echo $((left - 1)) > "$GH_STATE/refuse"
    echo 'HTTP 502: Bad Gateway' >&2
    exit 1
  fi
}
case "$1 $2" in
  'release upload')
    tag=$3 clobber=false files=()
    shift 3
    while (($# > 0)); do
      case $1 in
        -R) shift 2 ;;
        --clobber) clobber=true && shift ;;
        *) files+=("$1") && shift ;;
      esac
    done
    mkdir -p "$GH_STATE/assets/$tag"
    for file in "${files[@]}"; do
      name=$(basename "$file")
      if [[ -e $GH_STATE/assets/$tag/$name && $clobber == false ]]; then
        echo "asset under the same name already exists: [$name]" >&2
        exit 1
      fi
      cp "$file" "$GH_STATE/assets/$tag/$name"
    done
    ;;
  'release download')
    tag=$3 pattern='' dir=. out=''
    shift 3
    while (($# > 0)); do
      case $1 in
        -R) shift 2 ;;
        -p) pattern=$2 && shift 2 ;;
        -D) dir=$2 && shift 2 ;;
        -O) out=$2 && shift 2 ;;
        --clobber) shift ;;
        *) exit 2 ;;
      esac
    done
    found=0
    for file in "$GH_STATE/assets/$tag"/*; do
      name=$(basename "$file")
      [[ -f $file && $name == $pattern ]] || continue
      found=1
      if [[ -n $out ]]; then cp "$file" "$out"; else mkdir -p "$dir" && cp "$file" "$dir/$name"; fi
    done
    ((found)) || { echo 'no assets match the file pattern' >&2; exit 1; }
    ;;
  'workflow run')
    refuse
    printf '%s\n' "$*" >> "$GH_STATE/runs"
    ;;
  'api -X')
    [[ $3 == POST && $4 == "repos/$GITHUB_REPOSITORY/dispatches" && $5 == --input && $6 == - && $# == 6 ]] || exit 2
    payload=$(cat)
    refuse
    printf '%s\n' "$payload" >> "$GH_STATE/dispatches"
    ;;
  api\ *)
    path=$2
    [[ $path != --paginate ]] || path=$3
    filter=
    for ((i = 1; i < $#; i++)); do if [[ ${!i} == --jq ]]; then j=$((i + 1)) && filter=${!j}; fi; done
    case $path in
      */releases\?per_page=100) cat "$GH_STATE/releases.json" ;;
      */runs\?*) jq -r "$filter" <<< '{"workflow_runs": []}' ;;
      */contents/.github/scripts/release-pairs.sh\?ref=*) ;;
      *) echo "gh: no answer for $*" >&2 && exit 2 ;;
    esac
    ;;
  *) echo "gh: no answer for $*" >&2 && exit 2 ;;
esac
"""


def load(path):
    return yaml.safe_load(path.read_text())


def step(job, name):
    [found] = [item for item in job["steps"] if item.get("name") == name]
    return found


class World:
    """A release's assets, the runs that steps start, and a working directory for each step."""

    def __init__(self, root):
        self.root = root
        self.state = root / "gh"
        self.bin = root / "bin"
        (self.state / "assets" / RELEASE).mkdir(parents=True)
        self.bin.mkdir()
        (self.bin / "gh").write_text(FAKE_GH)
        (self.bin / "sleep").write_text('#!/usr/bin/env bash\nprintf "%s\\n" "$*" >> "$GH_STATE/slept"\n')
        for name in ("gh", "sleep"):
            (self.bin / name).chmod(0o755)
        self.checkout = root / "checkout"
        (self.checkout / ".github/scripts").mkdir(parents=True)
        shutil.copy(SCRIPT, self.checkout / ".github/scripts/release-pairs.sh")

    def run(self, run, env, temp=None):
        temp = temp or Path(tempfile.mkdtemp(dir=self.root))
        output = temp / "github-output"
        output.write_text("")
        environment = {
            "PATH": f"{self.bin}:{os.environ['PATH']}", "HOME": str(self.root), "GH_STATE": str(self.state),
            "GITHUB_REPOSITORY": REPOSITORY, "GITHUB_SERVER_URL": "https://github.com", "GITHUB_REF_NAME": "main",
            "GITHUB_OUTPUT": str(output), "RUNNER_TEMP": str(temp), "RELEASE_PAIRS_RETRY_DELAY": "0",
        } | env
        proc = subprocess.run(["bash", "--noprofile", "--norc", "-e", "-o", "pipefail", "-c", run], cwd=self.checkout,
                              env=environment, capture_output=True, text=True)
        outputs = dict(line.split("=", 1) for line in output.read_text().splitlines() if "=" in line)
        return proc, outputs

    def lines(self, name):
        path = self.state / name
        return path.read_text().splitlines() if path.exists() else []

    def assets(self):
        return sorted(path.name for path in (self.state / "assets" / RELEASE).iterdir())

    def asset(self, name):
        return json.loads((self.state / "assets" / RELEASE / name).read_text())

    def refuse(self, count):
        (self.state / "refuse").write_text(str(count))


def result(key, conclusion="success"):
    """A pair script's result for set:commit that record takes as a success."""
    pair_set, commit = key.split(":")
    variable = "DISPATCH_ROLLBACK_FLOOR_BUILD" if pair_set == "rollback-floor" else "DISPATCH_PREVIOUS_BUILD"
    name = "TestStep/rollback-floor" if pair_set == "rollback-floor" else "//packages/dispatch:e2e_cross_build_previous_count_zero"
    return {"set": pair_set, "commit": commit, "tested": COMMIT, "conclusion": conclusion, "loaded": {variable: [commit]},
            "cases": [{"case": name, "status": "passed", "loaded": {variable: [commit]}}], "failures": []}


class ReleasePairsWorkflowTest(unittest.TestCase):
    maxDiff = None

    def setUp(self):
        self.workdir = Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, self.workdir, ignore_errors=True)
        self.world = World(self.workdir)
        self.jobs = load(PAIRS)["jobs"]

    def keep(self, key, attempt, outcome, written=None):
        """Run the pair job's "Keep the pair's result" step and return the artifact it leaves."""
        pair_set, commit = key.split(":")
        temp = Path(tempfile.mkdtemp(dir=self.workdir))
        if written is not None:
            (temp / "result.json").write_text(json.dumps(written))
        proc, _ = self.world.run(step(self.jobs["pair"], "Keep the pair's result")["run"], {
            "OUTCOME": outcome, "PAIR_TAG": "", "PAIR_SET": pair_set, "PAIR_COMMIT": commit,
            "GITHUB_RUN_ATTEMPT": str(attempt), "GITHUB_RUN_ID": "1"}, temp)
        self.assertEqual(0, proc.returncode, proc.stderr)
        [artifact] = (temp / "pair").iterdir()
        return artifact

    def record(self, run, round_, window, artifacts, attempt=1):
        """Run the record job's step for one run attempt; return the step's outputs."""
        temp = Path(tempfile.mkdtemp(dir=self.workdir))
        (temp / "pairs").mkdir()
        for artifact in artifacts:
            shutil.copy(artifact, temp / "pairs" / artifact.name)
        proc, outputs = self.world.run(step(self.jobs["record"], "Attach this run's record to the release")["run"], {
            "RELEASE": RELEASE, "COMMIT": COMMIT, "WINDOW": json.dumps(window), "ROUND": str(round_),
            "GITHUB_RUN_ID": str(run), "GITHUB_RUN_ATTEMPT": str(attempt), "GH_TOKEN": "t"}, temp)
        return proc, outputs

    def evidence(self, round_, outputs):
        """Run the evidence job's two steps after a record; return the second step's process."""
        env = {"RELEASE": RELEASE, "EXTRA": "", "ROUND": str(round_), "MISSING": outputs.get("missing", ""),
               "TERMINAL": outputs.get("terminal", ""), "FAILED": outputs.get("failed", ""), "GH_TOKEN": "t"}
        merge, _ = self.world.run(step(self.jobs["evidence"], "Attach dispatch-two-builds.json, merged from every record, to the release")["run"], env)
        self.assertEqual(0, merge.returncode, merge.stderr)
        again, _ = self.world.run(step(self.jobs["evidence"], "Run the missing pairs again")["run"], env)
        return again

    def test_the_automatic_start_becomes_a_workflow_dispatch_run(self):
        start = self.jobs["start"]
        self.assertEqual("github.event_name == 'repository_dispatch'", start["if"])
        self.assertEqual({"actions": "write", "contents": "read"}, start["permissions"])
        self.assertNotIn("environment", start)
        run = step(start, "Start the pairs on workflow_dispatch")["run"]
        proc, _ = self.world.run(run, {"RELEASE": RELEASE, "EXTRA": "", "GH_TOKEN": "t"})
        self.assertEqual(0, proc.returncode, proc.stderr)
        self.assertEqual([f"workflow run dispatch-release-pairs.yaml -R {REPOSITORY} --ref main -f release={RELEASE} -f extra= -f retry= -f round=0"],
                         self.world.lines("runs"))
        self.world.refuse(2)
        proc, _ = self.world.run(run, {"RELEASE": RELEASE, "EXTRA": "", "GH_TOKEN": "t"})
        self.assertEqual(0, proc.returncode, proc.stderr)
        self.assertEqual(2, len(self.world.lines("runs")))
        self.world.refuse(3)
        tries = len(self.world.lines("calls"))
        proc, _ = self.world.run(run, {"RELEASE": RELEASE, "EXTRA": "", "GH_TOKEN": "t"})
        self.assertNotEqual(0, proc.returncode)
        self.assertIn(f"did not start for {RELEASE} after three tries", proc.stderr)
        self.assertEqual(3, len(self.world.lines("calls")) - tries)
        self.assertEqual(2, len(self.world.lines("runs")))

    def test_only_workflow_dispatch_runs_reach_the_build_service(self):
        events = set(workflow_on(load(PAIRS)))
        self.assertEqual({"repository_dispatch", "schedule", "workflow_dispatch"}, events)
        self.assertEqual({"name": "build-service", "deployment": False}, self.jobs["pair"]["environment"])
        ran = {}
        for event in sorted(events):
            context = {"github": {"event_name": event}, "needs": {"window": {"result": "success"}, "record": {"result": "success"}}}
            ran[event] = sorted(name for name, job in self.jobs.items() if eval_expr(job["if"], context)[1])
        self.assertEqual({"repository_dispatch": ["start"], "schedule": ["reconcile"],
                          "workflow_dispatch": ["evidence", "pair", "record", "window"]}, ran)
        self.assertEqual({"group": "dispatch-release-pairs-reconcile", "cancel-in-progress": False}, self.jobs["reconcile"]["concurrency"])
        self.assertIn('release-pairs.sh reconcile "$GITHUB_REF_NAME"', step(self.jobs["reconcile"], "Start the pairs of each release that has none")["run"])

    def test_a_pair_with_no_result_runs_again_twice_and_then_ends_the_chain_in_failure(self):
        window = [{"tag": "", "commit": EARLIER, "set": "earlier-page"}, {"tag": "", "commit": FLOOR, "set": "rollback-floor"}]
        passed = self.keep(f"earlier-page:{EARLIER}", 1, "success", result(f"earlier-page:{EARLIER}"))
        cancelled = self.keep(f"rollback-floor:{FLOOR}", 1, "cancelled")
        self.assertEqual("missing", json.loads(cancelled.read_text())["conclusion"])
        self.assertIn("its step ended cancelled", json.loads(cancelled.read_text())["failures"][0])
        proc, outputs = self.record(10, 0, window, [passed, cancelled])
        self.assertEqual(0, proc.returncode, proc.stderr)
        self.assertEqual({"missing": f"rollback-floor:{FLOOR}", "terminal": "", "failed": "true"}, outputs)
        again = self.evidence(0, outputs)
        self.assertEqual(1, again.returncode, again.stdout)
        self.assertEqual([f"workflow run dispatch-release-pairs.yaml -R {REPOSITORY} --ref main -f release={RELEASE} -f extra= -f retry=rollback-floor:{FLOOR} -f round=1"],
                         self.world.lines("runs"))
        (self.workdir / "window.json").write_text(json.dumps(window))
        selected = subprocess.run(["bash", str(SCRIPT), "select", str(self.workdir / "window.json"), f"rollback-floor:{FLOOR}", f"transition:{PREVIOUS}"],
                                  capture_output=True, text=True, check=True)
        self.assertEqual([{"tag": "", "commit": FLOOR, "set": "rollback-floor"},
                          {"tag": "", "commit": PREVIOUS, "set": "transition", "class": "extra"}], json.loads(selected.stdout))
        retry = [{"tag": "", "commit": FLOOR, "set": "rollback-floor"}]
        for run, round_, missing, terminal in ((20, 1, f"rollback-floor:{FLOOR}", ""), (30, 2, "", f"rollback-floor:{FLOOR}")):
            proc, outputs = self.record(run, round_, retry, [])
            self.assertEqual(0, proc.returncode, proc.stderr)
            self.assertEqual({"missing": missing, "terminal": terminal, "failed": "true"}, outputs)
            again = self.evidence(round_, outputs)
            self.assertEqual(1, again.returncode)
        self.assertEqual(2, len(self.world.lines("runs")))
        self.assertIn("-f round=2", self.world.lines("runs")[1])
        self.assertIn(f"now terminal-missing: rollback-floor:{FLOOR}. The chain of runs ends here.", again.stdout)
        merged = self.world.asset("dispatch-two-builds.json")
        self.assertEqual([("earlier-page", "success", 10), ("rollback-floor", "terminal-missing", 30)],
                         [(row["set"], row["conclusion"], row["run"]) for row in merged["pairs"]])
        self.assertEqual([[10, 0], [20, 1], [30, 2]], [[entry["run"], entry["round"]] for entry in merged["runs"]])

    def test_records_of_runs_that_end_in_any_order_all_reach_the_merged_file(self):
        keys = {20: f"rollback-floor:{FLOOR}", 30: f"earlier-page:{EARLIER}"}
        artifacts = {run: self.keep(key, 1, "success", result(key)) for run, key in keys.items()}
        steps = [("record", 20), ("evidence", 20), ("record", 30), ("evidence", 30)]
        orders = [order for order in itertools.permutations(steps)
                  if all(order.index(("record", run)) < order.index(("evidence", run)) for run in keys)]
        self.assertEqual(6, len(orders))
        self.assertIn((("record", 30), ("evidence", 30), ("record", 20), ("evidence", 20)), orders)
        for order in orders:
            with self.subTest(order=order):
                shutil.rmtree(self.world.state / "assets" / RELEASE)
                (self.world.state / "assets" / RELEASE).mkdir()
                outputs = {}
                for kind, run in order:
                    if kind == "record":
                        pair_set, commit = keys[run].split(":")
                        proc, outputs[run] = self.record(run, 0, [{"tag": "", "commit": commit, "set": pair_set}], [artifacts[run]])
                        self.assertEqual(0, proc.returncode, proc.stderr)
                    else:
                        self.assertEqual(0, self.evidence(0, outputs[run]).returncode)
                merged = self.world.asset("dispatch-two-builds.json")
                self.assertEqual({("rollback-floor", FLOOR, "success", 20), ("earlier-page", EARLIER, "success", 30)},
                                 {(row["set"], row["commit"], row["conclusion"], row["run"]) for row in merged["pairs"]})
                self.assertEqual(["dispatch-two-builds-20-1.json", "dispatch-two-builds-30-1.json", "dispatch-two-builds.json"], self.world.assets())

    def test_a_record_replaces_no_asset_and_the_merge_waits_in_one_queue_for_each_release(self):
        self.assertNotIn("concurrency", load(PAIRS))
        self.assertNotIn("concurrency", self.jobs["record"])
        self.assertNotIn("--clobber", step(self.jobs["record"], "Attach this run's record to the release")["run"])
        self.assertEqual({"group": "dispatch-two-builds-${{ needs.window.outputs.release }}", "cancel-in-progress": False, "queue": "max"},
                         self.jobs["evidence"]["concurrency"])
        key = f"rollback-floor:{FLOOR}"
        window = [{"tag": "", "commit": FLOOR, "set": "rollback-floor"}]
        artifact = self.keep(key, 1, "success", result(key))
        proc, _ = self.record(40, 0, window, [artifact])
        self.assertEqual(0, proc.returncode, proc.stderr)
        before = (self.world.state / "assets" / RELEASE / "dispatch-two-builds-40-1.json").read_bytes()
        proc, _ = self.record(40, 0, window, [])
        self.assertNotEqual(0, proc.returncode)
        self.assertIn("already exists", proc.stderr)
        self.assertEqual(before, (self.world.state / "assets" / RELEASE / "dispatch-two-builds-40-1.json").read_bytes())

    def test_the_listener_starts_the_pairs_after_latest_with_a_bound_and_a_fallback(self):
        steps = load(LISTENER)["jobs"]["publish"]["steps"]
        names = [item.get("name") for item in steps]
        start = step({"steps": steps}, "Start Dispatch's release pairs")
        self.assertGreater(names.index("Start Dispatch's release pairs"), names.index("Advance the latest Listener image"))
        self.assertEqual(3, start["timeout-minutes"])
        context = {"inputs": {"version": "3.0.0"}, "steps": {"source": {"outcome": "success", "outputs": {"current": "true"}},
                                                          "archives": {"outcome": "success"}}}
        self.assertTrue(eval_expr(start["if"], context, successful=False)[1])
        self.assertFalse(eval_expr(start["if"], context, successful=False, cancelled=True)[1])
        context["steps"]["archives"]["outcome"] = "failure"
        self.assertFalse(eval_expr(start["if"], context, successful=False)[1])
        env = {"VERSION": "3.0.0", "GH_TOKEN": "t"}
        self.world.refuse(1)
        proc, _ = self.world.run(start["run"], env)
        self.assertEqual(0, proc.returncode, proc.stderr)
        self.assertEqual([{"event_type": "dispatch-release-pairs", "client_payload": {"release": RELEASE}}],
                         [json.loads(line) for line in self.world.lines("dispatches")])
        self.world.refuse(3)
        tries = len(self.world.lines("calls"))
        proc, _ = self.world.run(start["run"], env)
        self.assertEqual(0, proc.returncode, proc.stderr)
        self.assertEqual(3, len(self.world.lines("calls")) - tries)
        self.assertEqual(1, len(self.world.lines("dispatches")))
        self.assertIn(f"::warning::Dispatch's release pairs of {RELEASE} did not start after three tries. The scheduled reconcile", proc.stdout)

    def test_the_reconcile_starts_a_release_with_no_record(self):
        published = subprocess.run(["date", "-u", "-d", "-1 hour", "+%Y-%m-%dT%H:%M:%SZ"], capture_output=True, text=True, check=True).stdout.strip()
        (self.world.state / "releases.json").write_text(json.dumps([
            {"tag_name": RELEASE, "draft": False, "published_at": published, "assets": [{"name": "SHA256SUMS"}]}]))
        run = step(self.jobs["reconcile"], "Start the pairs of each release that has none")["run"]
        proc, _ = self.world.run(run, {"GH_TOKEN": "t"})
        self.assertEqual(0, proc.returncode, proc.stderr)
        self.assertEqual([f"workflow run dispatch-release-pairs.yaml -R {REPOSITORY} --ref main -f release={RELEASE} -f extra= -f retry= -f round=0"],
                         self.world.lines("runs"))


if __name__ == "__main__":
    unittest.main()
