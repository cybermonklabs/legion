# Capacity-run fixtures

These files are the inputs of a `legion-sim capacity run` that `TestCapacityRunWritesEachStreamReportAndTheSummary` (`../../capacity_test.go`) plays in each mode at the recorded load.
They are made from the committed event-source fixtures in `../../../../internal/sim/capacity/testdata/sources`, whose `CAPTURED.md` names the source of each of their files.
Those fixtures cannot run `capacity run` as they are: their window holds no head of the manifest's pull requests, no issue stretch to fit the copy conflict model on, no release part and no cap.
So this directory adds those by hand and writes every other file again from the result.

## Files

| File | What it is made from |
|---|---|
| `window.json` | The sources fixture's `window.json`, with four things added by hand: a cap of 2 from 2026-12-06T09:58:00Z; one release part, `legion-v20.42.5` at commit `0000000000000000000000000000000000000000`, from 09:58:00Z to 10:37:00Z; one issue, `ACME-1` of `cybermonklabs/legion`, whose one stretch is `testing` from 10:00:00Z to 10:20:00Z, ended by a `merged` move to `done`; and a head for each of the window's three pull requests, #6862, #7166 and #7477, the pull request's number repeated to 40 characters, at 09:00:00Z. |
| `capacity-input.json.gz` | The sources fixture's `capacity-input.json.gz`, with its `window_digest` set to the SHA-256 of this `window.json` and nothing else changed. |
| `census.json` | Written by hand: the three pull requests, each `ready` against `main` with the head `window.json` gives it, at 10:01:00Z, 10:03:00Z and 10:09:00Z, discovery complete, no evidence, and a stand-in required-check course digest; its `capacity_input_digest` and `window_digest` are the SHA-256 of the two files above. |
| `manifest.json` | `capacity manifest --purpose capacity --target 9440 --seed 7` over `census.json`: 3,146 copies of each pull request, and one more each for #6862 and #7166, 9,440 in all; its `producer_revision` is then set to `fixture`, since the command takes no `--commit`. |
| `event-sources.json` | `capacity sources` over the window, the capacity input and the manifest. |
| `selection-input.json` | `capacity selection-input` over an empty directory of generator runs: no entries. |
| `runner-policy-historical.json`, `cancellation-policy-historical.json` | `capacity policies --workload historical` over the capacity input. |
| `runner-policy-candidate.json`, `cancellation-policy-candidate.json` | `capacity policies --workload 4803fa099a4d9cf439f8814daa4d8f76bdf4ff65` over the capacity input: the revision the capture's `schedule` run 47638316782 and `workflow_run` run 47638322994 ran at, whose workflow files the capacity input holds. |

## Writing them again

Make a scratch directory of your own, `d=$(mktemp -d "$TMPDIR/capacity-run.XXXXXX")`, and build the simulator into it from `packages/daemon` with `go build -o "$d/legion-sim" ./cmd/legion-sim`.
Then run these commands in this directory, in this order, since each file names the digests of the files before it.

```sh
sources=../../../../internal/sim/capacity/testdata/sources
python3 - "$sources/window.json" <<'EOF'
import json, sys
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
for pull in window["repositories"]["cybermonklabs/legion"]["pullRequests"]:
    pull["heads"] = [{"sha": str(pull["number"]) * 10, "at": "2026-12-06T09:00:00Z", "pathSet": -1}]
open("window.json", "w").write(json.dumps(window, indent=2) + "\n")
EOF
zcat "$sources/capacity-input.json.gz" |
  python3 -c 'import json, sys; d = json.load(sys.stdin); d["window_digest"] = sys.argv[1]; sys.stdout.write(json.dumps(d))' "$(sha256sum window.json | cut -d' ' -f1)" |
  gzip -n -9 > capacity-input.json.gz
python3 - <<'EOF'
import hashlib, json
census = json.load(open("census.json"))
census["capacity_input_digest"] = hashlib.sha256(open("capacity-input.json.gz", "rb").read()).hexdigest()
census["window_digest"] = hashlib.sha256(open("window.json", "rb").read()).hexdigest()
open("census.json", "w").write(json.dumps(census, indent=2, sort_keys=True) + "\n")
EOF
"$d/legion-sim" capacity manifest --census census.json --purpose capacity --target 9440 --seed 7 --out manifest.json
python3 - <<'EOF'
import json
manifest = json.load(open("manifest.json"))
manifest["producer_revision"] = "fixture"
open("manifest.json", "w").write(json.dumps(manifest, indent=2, sort_keys=True) + "\n")
EOF
"$d/legion-sim" capacity sources --window window.json --capacity-input capacity-input.json.gz --manifest manifest.json --commit fixture --out event-sources.json
filters=$(mktemp -d "$d/filters.XXXXXX")
"$d/legion-sim" capacity selection-input --filters-dir "$filters" --out selection-input.json
rmdir "$filters"
"$d/legion-sim" capacity policies --capacity-input capacity-input.json.gz --workload historical --commit fixture \
  --runner-out runner-policy-historical.json --cancellation-out cancellation-policy-historical.json
"$d/legion-sim" capacity policies --capacity-input capacity-input.json.gz --workload 4803fa099a4d9cf439f8814daa4d8f76bdf4ff65 --commit fixture \
  --runner-out runner-policy-candidate.json --cancellation-out cancellation-policy-candidate.json
```

## Running each mode

Each run below plays seed 1 and the `fitted` scenario, and writes its stream report and summary under `$d`, never here.
None is given the request inputs, so each stream's API group is incomplete and names them, and with no bindings file read each summary's evidence is diagnostic.

```sh
inputs="--window window.json --capacity-input capacity-input.json.gz --manifest manifest.json --sources event-sources.json --selection-input selection-input.json --seeds 1 --scenarios fitted"
"$d/legion-sim" capacity run $inputs --mode recorded_schedule --multiplicity one --workload historical \
  --runner-policy runner-policy-historical.json --cancellation-policy cancellation-policy-historical.json \
  --report "$d/recorded/summary.json" --events-dir "$d/recorded/events"
"$d/legion-sim" capacity run $inputs --mode simulated_historical --multiplicity one --workload historical \
  --runner-policy runner-policy-historical.json --cancellation-policy cancellation-policy-historical.json \
  --report "$d/historical/summary.json" --events-dir "$d/historical/events"
"$d/legion-sim" capacity run $inputs --mode candidate --multiplicity one --workload 4803fa099a4d9cf439f8814daa4d8f76bdf4ff65 \
  --runner-policy runner-policy-candidate.json --cancellation-policy cancellation-policy-candidate.json \
  --report "$d/candidate/summary.json" --events-dir "$d/candidate/events"
```

The three summaries' verdicts are `incomplete`, `fail` and `incomplete`.
The simulated historical stream fails two rows: the busiest 60 minutes of run starts of `ci.yaml` on `merge_group` and of `image-candidate.yaml` on `workflow_run` are below the record.
The candidate run plays the simulated historical baseline of the same seed and scenario beside its stream, and prints that baseline's verdict, `fail`.

The candidate run at the target load is too large for an issue pod, so no test runs it:

```sh
"$d/legion-sim" capacity run $inputs --mode candidate --multiplicity manifest --workload 4803fa099a4d9cf439f8814daa4d8f76bdf4ff65 \
  --runner-policy runner-policy-candidate.json --cancellation-policy cancellation-policy-candidate.json \
  --report "$d/target/summary.json" --events-dir "$d/target/events"
```

It plays all 9,440 copies.
On a pod of 8 GiB shared with other work, it reached a maximum resident set of 2,491,180 KiB (2.38 GiB) after 1 minute 4 seconds and was killed by a signal before its first run finished, so it wrote no report.
