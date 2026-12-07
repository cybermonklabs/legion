# Capacity-run fixtures

These files are the inputs of a `legion-sim capacity run` that `TestCapacityRunWritesEachStreamReportAndTheSummary` (`../../capacity_test.go`) plays in each mode at the recorded load.
They are made from the committed event-source fixtures in `../../../../internal/sim/capacity/testdata/sources`, whose `CAPTURED.md` names the source of each of their files.
Those fixtures cannot run `capacity run` as they are: their window holds no head of the manifest's pull requests, no issue stretch to fit the copy conflict model on, no release part, no cap and no recorded base commit.
This directory adds controlled window facts, jobs, sources and competing occupancy by hand; it does not present those additions as collected observations.

## Files

| File | What it is made from |
|---|---|
| `window.json` | The sources fixture's `window.json`, with five things added by hand: a cap of 2 from 2026-12-06T09:58:00Z; one release part, `legion-v20.42.5` at commit `0000000000000000000000000000000000000000`, from 09:58:00Z to 10:37:00Z; one issue, `ACME-1` of `cybermonklabs/legion`, whose one stretch is `testing` from 10:00:00Z to 10:20:00Z, ended by a `merged` move to `done`; a `main` base commit at 09:50:00Z (`4803fa099a4d9cf439f8814daa4d8f76bdf4ff65`); and a head for each of the window's three pull requests, #6862, #7166 and #7477, the pull request's number repeated to 40 characters, at 09:00:00Z. |
| `capacity-input.json.gz` | The sources fixture's `capacity-input.json.gz`, with `window_digest` set to this `window.json`, hand-written competing occupancy for `cybermonklabs/oh-my-pi` (two jobs inside `[09:58:00Z, 10:37:00Z)` on `ubuntu-24.04`, fixture data so the shared 360-slot runner pool is complete), and two hand-written job records attached to captured `cybermonklabs/legion` runs (`47638322994` without a wait step and `47635906910` `ci-ok` with `.github/scripts/ci-ok-hold.sh`, plus the fixture `ci.yaml` and `ci-ok-hold.sh` sources at both revisions). |
| `census.json` | Written by hand: the three pull requests, each `ready` against `main` with the head `window.json` gives it, at 10:01:00Z, 10:03:00Z and 10:09:00Z, discovery complete, no evidence, and a stand-in required-check course digest; its `capacity_input_digest` and `window_digest` are the SHA-256 of the two files above. |
| `manifest.json` | `capacity manifest --purpose capacity --target 9440 --seed 7` over `census.json`: 3,146 copies of each pull request, and one more each for #6862 and #7166, 9,440 in all; its `producer_revision` is then set to `fixture`, since the command takes no `--commit`. |
| `event-sources.json` | `capacity sources` over the window, the capacity input and the manifest. |
| `selection-input.json` | `capacity selection-input` over an empty directory of generator runs: no entries. |
| `traces.json`, `trace-bindings.json`, `trace-reference.jsonl` | Hand-written API-contract v18 trace manifest, bindings file (diagnostic reader identity) and anchored raw reference file bound to the two hand-written `cybermonklabs/legion` jobs above: `trace-image-candidate-no-wait` (no wait step) and `trace-ci-ok-with-wait` (with the `hold` wait step). |
| `background.json` | Hand-written API-contract v18 background manifest with one bounded caller (`fixture-bounded-caller`) over `[09:58:20Z, 10:36:00Z)`, `content_creating_units: 0`, and one observed event. |
| `limits.json` | Hand-written API-contract v18 resource-limit manifest for `cybermonklabs/legion` `core` (15,000/h primary limit). |
| `runner-policy-historical.json`, `cancellation-policy-historical.json` | `capacity policies --workload historical` over the capacity input, `background.json`, `traces.json` and `trace-bindings.json` (shared 360-slot pool `complete`). |
| `runner-policy-candidate.json`, `cancellation-policy-candidate.json` | `capacity policies --workload 4803fa099a4d9cf439f8814daa4d8f76bdf4ff65` over the capacity input, `background.json`, `traces.json` and `trace-bindings.json` (shared 360-slot pool `complete`). |
## Writing them again

Run the block below from `packages/daemon`.
It builds into a private `mktemp` directory and reconstructs the data in its `fixtures` subdirectory, never in this shared fixture directory.
It reads the committed source fixture, including the captured runs whose provenance its `CAPTURED.md` describes.
The regeneration commands may use a dirty build: they prepare fixture files and do not emit a capacity stream.
The Python block labels each hand-written addition: the five window additions, the two competing occupancy jobs, the two Legion jobs, and the workflow/script sources.

The hand-written seeds copied unchanged are `background.json`, `limits.json`, `traces.json`, `trace-bindings.json` and `trace-reference.jsonl`.
`census.json` is also a hand-written seed: its population, readiness times, empty evidence and stand-in course digest stay unchanged; only its two input digests are regenerated.
The other regenerated files are `window.json`, `capacity-input.json.gz`, `manifest.json`, `event-sources.json`, `selection-input.json`, both runner policies and both cancellation policies, in dependency order.
No raw capture or trace-reference file is rewritten.

The comparison at the end requires byte equality for all fifteen data files, including the unchanged seeds.
The serialization rules are explicit: UTF-8 JSON with the shown indentation/key order, a trailing newline, gzip level 9 with `mtime=0` and the fixed member name `capacity-input.json`, and `manifest.json`'s generated `producer_revision` normalized to `fixture`.
There is no semantic-only comparison that could conceal a changed input digest.

```sh
daemon="$PWD"
fixture="$daemon/cmd/legion-sim/testdata/capacity-run"
sources="$daemon/internal/sim/capacity/testdata/sources"
d=$(mktemp -d "$TMPDIR/capacity-run.XXXXXX") || exit
GOCACHE="$d/go-cache" GOMAXPROCS=2 go build -p=1 -o "$d/legion-sim" ./cmd/legion-sim || exit
mkdir "$d/fixtures" || exit
cp "$fixture/census.json" "$fixture/background.json" "$fixture/limits.json" \
  "$fixture/traces.json" "$fixture/trace-bindings.json" "$fixture/trace-reference.jsonl" "$d/fixtures/" || exit
(
  cd "$d/fixtures" || exit
  python3 - "$sources/window.json" "$sources/capacity-input.json.gz" <<'PY' || exit
import gzip, hashlib, json, sys

# Hand-written window additions, on top of the committed controlled source window.
window = json.load(open(sys.argv[1]))
window["parts"] = [{"from": "2026-12-06T09:58:00Z", "to": "2026-12-06T10:37:00Z", "release": "legion-v20.42.5", "commit": "0" * 40, "rule": "legion-v20.42.5"}]
window["caps"] = [{"at": "2026-12-06T09:58:00Z", "cap": 2}]
window["issues"] = {"ACME-1": {
    "key": "ACME-1", "project": "ACME", "repo": "cybermonklabs/legion",
    "priority": [{"at": "2026-12-06T09:59:00Z", "priority": "P1"}],
    "rank": [{"at": "2026-12-06T09:59:00Z", "rank": "a"}],
    "status": [{"at": "2026-12-06T09:59:00Z", "status": "in_progress"}],
    "labels": [{"at": "2026-12-06T09:59:00Z", "labels": ["legion"]}],
    "timeline": {
        "segments": [{"phase": "testing", "start": "2026-12-06T10:00:00Z", "end": "2026-12-06T10:20:00Z", "endedBy": "move"}],
        "moves": [{"at": "2026-12-06T10:20:00Z", "from": "testing", "to": "done", "trigger": "merged"}],
    },
}}
legion = window["repositories"]["cybermonklabs/legion"]
legion["baseCommits"] = [{"sha": "4803fa099a4d9cf439f8814daa4d8f76bdf4ff65", "at": "2026-12-06T09:50:00Z", "branch": "main"}]
for pull in legion["pullRequests"]:
    pull["heads"] = [{"sha": str(pull["number"]) * 10, "at": "2026-12-06T09:00:00Z", "pathSet": -1}]
window_bytes = (json.dumps(window, indent=2) + "\n").encode()
open("window.json", "wb").write(window_bytes)
window_digest = hashlib.sha256(window_bytes).hexdigest()

cap = json.load(gzip.open(sys.argv[2]))
cap["window_digest"] = window_digest

# Hand-written competing occupancy: two invented jobs, not collected oh-my-pi data.
cap["occupancy_repositories"] = [{
    "repository": "cybermonklabs/oh-my-pi",
    "from": "2026-12-06T09:58:00Z", "end": "2026-12-06T10:37:00Z",
}]
cap["repositories"]["cybermonklabs/oh-my-pi"] = {
    "coverage": {
        "repository": "cybermonklabs/oh-my-pi",
        "from": "2026-12-06T09:58:00Z", "end": "2026-12-06T10:37:00Z",
        "read_at": "2026-12-06T19:03:14Z", "occupancy_only": True, "candidate_revision": "",
    },
    "default_branch": "main",
    "census": [], "pulls": {}, "timelines": {},
    "runs": [
        {
            "ID": 98000001, "Name": "CI", "Event": "push", "HeadBranch": "main",
            "HeadSHA": "1" * 40, "Status": "completed", "Conclusion": "success",
            "Attempt": 1, "Created": "2026-12-06T10:02:00Z", "Started": "2026-12-06T10:02:00Z", "Updated": "2026-12-06T10:04:00Z",
            "PullRequests": [], "Group": None, "Path": ".github/workflows/ci.yaml", "DisplayTitle": "fixture occupancy 1",
            "WorkflowID": 1, "CheckSuiteID": 1, "PullRequestRefs": [], "ReferencedWorkflows": [],
        },
        {
            "ID": 98000002, "Name": "CI", "Event": "push", "HeadBranch": "main",
            "HeadSHA": "2" * 40, "Status": "completed", "Conclusion": "success",
            "Attempt": 1, "Created": "2026-12-06T10:06:00Z", "Started": "2026-12-06T10:06:00Z", "Updated": "2026-12-06T10:08:00Z",
            "PullRequests": [], "Group": None, "Path": ".github/workflows/ci.yaml", "DisplayTitle": "fixture occupancy 2",
            "WorkflowID": 1, "CheckSuiteID": 2, "PullRequestRefs": [], "ReferencedWorkflows": [],
        },
    ],
    "jobs": {
        "98000001": [{
            "id": 98000101, "name": "test", "run_id": 98000001, "run_attempt": 1,
            "created_at": "2026-12-06T10:02:00Z", "started_at": "2026-12-06T10:02:00Z", "completed_at": "2026-12-06T10:04:00Z",
            "status": "completed", "conclusion": "success", "runner_id": 1, "runner_name": "GitHub Actions 1",
            "labels": ["ubuntu-24.04"], "check_run_url": "",
            "steps": [{"number": 1, "name": "Run tests", "status": "completed", "conclusion": "success",
                       "started_at": "2026-12-06T10:02:05Z", "completed_at": "2026-12-06T10:03:55Z"}],
        }],
        "98000002": [{
            "id": 98000102, "name": "test", "run_id": 98000002, "run_attempt": 1,
            "created_at": "2026-12-06T10:06:00Z", "started_at": "2026-12-06T10:06:00Z", "completed_at": "2026-12-06T10:08:00Z",
            "status": "completed", "conclusion": "success", "runner_id": 2, "runner_name": "GitHub Actions 2",
            "labels": ["ubuntu-24.04"], "check_run_url": "",
            "steps": [{"number": 1, "name": "Run tests", "status": "completed", "conclusion": "success",
                       "started_at": "2026-12-06T10:06:05Z", "completed_at": "2026-12-06T10:07:55Z"}],
        }],
    },
    "check_runs": {}, "commits": {}, "permissions": {}, "activity": [], "workflows": [], "sources": [],
    "checkout_logs": {}, "cancel_logs": {}, "cancel_diagnostics": {},
}

# Hand-written Legion jobs attached to two runs of the real captured inventory.
legion_cap = cap["repositories"]["cybermonklabs/legion"]
legion_cap["jobs"]["47638322994"] = [{
    "id": 99000101, "name": "listener candidate (envoy)", "run_id": 47638322994, "run_attempt": 1,
    "created_at": "2026-12-06T10:25:00Z", "started_at": "2026-12-06T10:25:05Z", "completed_at": "2026-12-06T10:26:05Z",
    "status": "completed", "conclusion": "success", "runner_id": 10, "runner_name": "GitHub Actions 10",
    "labels": ["ubuntu-24.04"], "check_run_url": "",
    "steps": [{"number": 1, "name": "Look for the run's archives", "status": "completed", "conclusion": "success",
               "started_at": "2026-12-06T10:25:10Z", "completed_at": "2026-12-06T10:26:00Z"}],
}]
legion_cap["jobs"]["47635906910"] = [{
    "id": 99000102, "name": "ci-ok", "run_id": 47635906910, "run_attempt": 1,
    "created_at": "2026-12-06T09:58:25Z", "started_at": "2026-12-06T09:58:30Z", "completed_at": "2026-12-06T10:01:30Z",
    "status": "completed", "conclusion": "success", "runner_id": 11, "runner_name": "GitHub Actions 11",
    "labels": ["ubuntu-24.04"], "check_run_url": "",
    "steps": [
        {"number": 1, "name": "Check verdict", "status": "completed", "conclusion": "success",
         "started_at": "2026-12-06T09:58:35Z", "completed_at": "2026-12-06T09:59:00Z"},
        {"number": 2, "name": "Hold failing verdict", "status": "completed", "conclusion": "success",
         "started_at": "2026-12-06T09:59:00Z", "completed_at": "2026-12-06T10:00:30Z"},
        {"number": 3, "name": "Finish", "status": "completed", "conclusion": "success",
         "started_at": "2026-12-06T10:00:30Z", "completed_at": "2026-12-06T10:01:25Z"},
    ],
}]

# Hand-written workflow/script bodies, deliberately labelled fixture at both source revisions.
ci_yaml = """name: CI
on:
  merge_group:
jobs:
  ci-ok:
    runs-on: ubuntu-24.04
    steps:
      - name: Check verdict
        run: echo ok
      - name: Hold failing verdict
        run: .github/scripts/ci-ok-hold.sh
      - name: Finish
        run: echo done
"""
hold_sh = "#!/bin/sh\necho hold\n"
for revision in ("199566d624de637aacf1734f96d78edb2be2a774", "4803fa099a4d9cf439f8814daa4d8f76bdf4ff65"):
    for path, content in ((".github/workflows/ci.yaml", ci_yaml), (".github/scripts/ci-ok-hold.sh", hold_sh)):
        body = content.encode()
        blob = hashlib.sha1(f"blob {len(body)}\0".encode() + body).hexdigest()
        legion_cap["sources"].append({
            "repository": "cybermonklabs/legion", "revision": revision, "path": path,
            "blob_sha": blob, "content": content, "source": "fixture", "read_at": "2026-12-06T19:03:14Z",
        })

with gzip.GzipFile("capacity-input.json.gz", "wb", compresslevel=9, mtime=0) as out:
    out.write((json.dumps(cap) + "\n").encode())

# Retain the hand-written census seed's population and evidence; refresh only its linkage.
census = json.load(open("census.json"))
census["capacity_input_digest"] = hashlib.sha256(open("capacity-input.json.gz", "rb").read()).hexdigest()
census["window_digest"] = window_digest
open("census.json", "w").write(json.dumps(census, indent=2, sort_keys=True) + "\n")
PY
  "$d/legion-sim" capacity manifest --census census.json --purpose capacity --target 9440 --seed 7 --out manifest.json || exit
  python3 - <<'PY' || exit
import json
manifest = json.load(open("manifest.json"))
manifest["producer_revision"] = "fixture"
open("manifest.json", "w").write(json.dumps(manifest, indent=2, sort_keys=True) + "\n")
PY
  "$d/legion-sim" capacity sources --window window.json --capacity-input capacity-input.json.gz --manifest manifest.json --commit fixture --out event-sources.json || exit
  mkdir filters || exit
  "$d/legion-sim" capacity selection-input --filters-dir filters --out selection-input.json || exit
  rmdir filters || exit
  "$d/legion-sim" capacity policies --capacity-input capacity-input.json.gz --workload historical \
    --background background.json --traces traces.json --trace-bindings trace-bindings.json --commit fixture \
    --runner-out runner-policy-historical.json --cancellation-out cancellation-policy-historical.json || exit
  "$d/legion-sim" capacity policies --capacity-input capacity-input.json.gz --workload 4803fa099a4d9cf439f8814daa4d8f76bdf4ff65 \
    --background background.json --traces traces.json --trace-bindings trace-bindings.json --commit fixture \
    --runner-out runner-policy-candidate.json --cancellation-out cancellation-policy-candidate.json || exit
  python3 - "$fixture" <<'PY' || exit
import hashlib, pathlib, sys
expected = pathlib.Path(sys.argv[1])
names = (
    "window.json", "capacity-input.json.gz", "census.json", "manifest.json",
    "event-sources.json", "selection-input.json", "runner-policy-historical.json",
    "cancellation-policy-historical.json", "runner-policy-candidate.json",
    "cancellation-policy-candidate.json", "background.json", "limits.json",
    "traces.json", "trace-bindings.json", "trace-reference.jsonl",
)
for name in names:
    actual = pathlib.Path(name).read_bytes()
    if actual != (expected / name).read_bytes():
        raise SystemExit(f"byte mismatch: {name}")
    print(f"byte-identical: {name} sha256={hashlib.sha256(actual).hexdigest()}")
print("15 data files byte-identical; checked-in captures and reference seeds unchanged")
PY
) || exit
printf 'Verified scratch reconstruction: %s\n' "$d/fixtures"
```

The scratch directory remains available for inspection.
Remove only the directory this block created when finished: `rm -rf "$d"`.

## Running each mode

The mode commands require a simulator binary built from a clean committed tree.
If the regeneration binary was built from a dirty working copy, rebuild it from the clean committed tree.
The command refuses a dirty or unknown simulator commit before any run or report.
There is no flag or revision override to bypass that refusal.

Run the block below from that clean tree's `packages/daemon` directory, retaining `$d` from the private fixture reconstruction above.
It rebuilds the binary and enters `"$d/fixtures"` before resolving the relative fixture names.
Each command requests seed 1 and the `fitted` scenario, with its request-input sidecar, stream report and summary under `$d`.
All three commands supply the hand-written request-input fixtures and neutral artifact references (`--manifest-ref`, `--contract-ref`), with a diagnostic reader identity.
These fixtures still lack the collected required-check course, so they cannot produce a complete capacity stream.
The refusal names `required_check_manifest` as not collected, prints `result: incomplete`, and exits non-zero.

```sh
# Run from packages/daemon of the clean committed source tree.
GOCACHE="$d/go-cache" GOMAXPROCS=2 go build -p=1 -o "$d/legion-sim" ./cmd/legion-sim || exit
cd "$d/fixtures" || exit
inputs="--window window.json --capacity-input capacity-input.json.gz --manifest manifest.json --sources event-sources.json --selection-input selection-input.json --seeds 1 --scenarios fitted"
reqs="--traces traces.json --trace-bindings trace-bindings.json --trace-reference trace-reference.jsonl --recorded-observations traces.json --recorded-observation-bindings trace-bindings.json --recorded-reference trace-reference.jsonl --background background.json --limits limits.json"
refs="--manifest-ref dispatch://ACME-1/artifact/capacity-arrival-manifest-json@v1 --contract-ref dispatch://ACME-1/artifact/event-contract-md@v19"
"$d/legion-sim" capacity run $inputs $reqs $refs --mode recorded_schedule --multiplicity one --workload historical \
  --runner-policy runner-policy-historical.json --cancellation-policy cancellation-policy-historical.json \
  --request-input-out "$d/recorded.req.json" --report "$d/recorded/summary.json" --events-dir "$d/recorded/events"
"$d/legion-sim" capacity run $inputs $reqs $refs --mode simulated_historical --multiplicity one --workload historical \
  --runner-policy runner-policy-historical.json --cancellation-policy cancellation-policy-historical.json \
  --request-input-out "$d/historical.req.json" --report "$d/historical/summary.json" --events-dir "$d/historical/events"
"$d/legion-sim" capacity run $inputs $reqs $refs --mode candidate --multiplicity one --workload 4803fa099a4d9cf439f8814daa4d8f76bdf4ff65 \
  --runner-policy runner-policy-candidate.json --cancellation-policy cancellation-policy-candidate.json \
  --request-input-out "$d/candidate.req.json" --report "$d/candidate/summary.json" --events-dir "$d/candidate/events"
```

Read the printed verdicts and generated reports from the clean-tree runs.
No summary verdict is asserted here.
The candidate command also plays the simulated historical baseline of the same seed and scenario under the historical workload's policies.

The target-load command below uses the same full inputs from the same `"$d/fixtures"` working directory.
Do not run its 9,440-copy replay on a shared issue pod.
No test here runs it.

```sh
"$d/legion-sim" capacity run $inputs $reqs $refs --mode candidate --multiplicity manifest --workload 4803fa099a4d9cf439f8814daa4d8f76bdf4ff65 \
  --runner-policy runner-policy-candidate.json --cancellation-policy cancellation-policy-candidate.json \
  --request-input-out "$d/target.req.json" --report "$d/target/summary.json" --events-dir "$d/target/events"
```

Historical measurement, before the event-stream writer required request inputs: an earlier command without request inputs attempted the 9,440-copy replay on a pod of 8 GiB shared with other work.
It reached a maximum resident set of 2,491,180 KiB (2.38 GiB) after 1 minute 4 seconds and was killed by a signal before its first run finished, so it wrote no report.
This is not a measurement of the fully specified, gated command above.
These fixtures still lack the collected required-check course, so they cannot produce a complete capacity stream.
