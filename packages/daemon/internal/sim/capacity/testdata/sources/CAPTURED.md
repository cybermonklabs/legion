# Event-source manifest fixtures

These fixtures hold `legion-sim capacity sources` to the real runs of every event of `cybermonklabs/legion` over 2026-12-06T09:58:00Z to 10:36:00Z, outside the scored week of 2026-11-22 to 2026-11-29.
They are no reading of that week: the window and the arrival manifest are controlled, and every bound written from them scales by their own ⌈10/4⌉ = 3.

## Files

| File | What it is |
|---|---|
| `window.json` | A controlled format-3 window, written by hand: its span `[09:58:20, 10:36:00)` of 2026-12-06, a reach of 20 s before it and a run-out of 1 min after it, so the record's reach is `[09:58:00, 10:37:00)`, every run of the capture. The six runs created before 09:58:20 are carry-in. Its `cybermonklabs/legion` repository holds controlled queue facts, no capture: `main`'s settings taken with no time, in force at the start, and a settings history entry at 10:10:00, one change in the span; and three stays of pull requests the capture names, #7477 from 09:50 to 10:20, #7166 from 10:05 to 10:08 and #6862 from 10:12 to 10:30, so #7166's stay left ahead of #7477's, which stood before it: one jump in the span. #6862 left after #7477, and #7477 entered before the span. |
| `capacity-input.json.gz` | The capacity input `sourcesFixtureInput` (`../../sources_test.go`) assembles through `capacity.BuildInputs` from the window and the captured runs page `../../../raw/testdata/captured/github/runs-all-events.json` (that directory's `CAPTURED.md` names its command: all eight pages, 736 runs of 17 (workflow path, event) classes), every run as `cybermonklabs/legion`'s, and the two workflow extracts below as files a clone read at their revision. It was not collected: its source digest (64 `a`) and producer revision (40 `c`) are placeholders, it reads no job (each run's jobs are named missing) and it names no candidate head. |
| `manifest.json` | A controlled arrival manifest over the window (`sourcesFixtureManifest`), through `capacity.WriteManifest`: four of the capture's pull requests, #7482, #2918, #7411 and #7364, each with the head of its last `pull_request` run in the capture, ready at the second of one of its reviews there (10:02:35, 10:07:53, 10:18:51 and 10:26:23), drawn for a target of 10 with seed 7, so each has two copies and the seed's two draws (#7411, #2918) a third. Its census digest (64 `d`) is a placeholder: no census reading of this span was written. |
| `event-sources.json` | What `capacity sources` writes from the three, the expected output. Its `evidence_ref`s name the three inputs, which are no published artifact, each by its kind (`capacity-input`, `arrival-manifest`, `window`), its own format version as a string (1, 1 and 3) and its sha256. |
| `workflows-4803fa09/dispatch-browser-nightly.yaml`, `workflows-4803fa09/image-candidate.yaml` | The two workflows of the capture's `schedule` run 47638316782 and `workflow_run` run 47638322994 at the revision both ran, their `head_sha` `4803fa099a4d9cf439f8814daa4d8f76bdf4ff65`, with each comment line removed. |

The extracts were read from a local clone at 2026-12-07T06:17:36Z, with no network read:

```sh
git show 4803fa099a4d9cf439f8814daa4d8f76bdf4ff65:.github/workflows/dispatch-browser-nightly.yaml | grep -v '^[[:space:]]*#'
git show 4803fa099a4d9cf439f8814daa4d8f76bdf4ff65:.github/workflows/image-candidate.yaml | grep -v '^[[:space:]]*#'
```

| File | Blob at the revision | Original SHA-256 | Extract SHA-256 |
|---|---|---|---|
| `dispatch-browser-nightly.yaml` | `5c3214adda9f0530ff9073bb5515741f56d9d768` | `89d95bf4ed33913317e9bd5216f1b73677d02d5bc2ee8cb53d4d02cde8ab3c0a` | `3966184382e3229ca0c8fb7cfb1ea6597c70a56b9a22ab89684affd8a4c74ca3` |
| `image-candidate.yaml` | `92a3a1584ca9ab370146f2ffb838f896ac5f00c9` | `a13939728e3e4c86cb9f9ff94e39c2fc88aa7257badaa38e4934b5206e5cdec9` | `8a3a69408045508ac66078865d1dd9658508ffa64f99e2839a00d5160176aef5` |

The comments name private records of the deployment, so they are not copied; each line that is no comment is kept as it was, and the triggers, jobs and steps the sources read are among them.
The capacity input holds each extract as its own blob, `raw.BlobSHA` of the extract's bytes, not the revision's blob.

## The expected sources, by hand

The test's table of sources and recorded counts is worked from the captured page with jq, independently of the code under test:

```sh
jq -r '
def sel: [7482,2918,7411,7364];
.workflow_runs[] |
(.pull_requests|map(.number)) as $prs |
( if .created_at < "2026-12-06T09:58:20Z" then "carry_in:once_at_recorded_time"
  elif (.event|test("^pull_request")) then (if ($prs|map(. as $p | sel|index($p))|map(select(.!=null))|length)>0 then "selected_pr:arrival_copy" else "outside_pr:explicit_bound" end)
  elif .event=="push" then (if .head_branch=="main" then "branch_push:?main" elif (.head_branch|startswith("gh-readonly-queue/")) then "branch_push:simulated_queue" elif ($prs|map(. as $p | sel|index($p))|map(select(.!=null))|length)>0 then "branch_push:arrival_copy" elif ($prs|length)>0 then "branch_push:explicit_bound" else "branch_push:once_at_recorded_time" end)
  elif .event=="schedule" then "schedule:once_at_recorded_time"
  elif .event=="workflow_dispatch" then "manual:explicit_bound"
  elif .event=="workflow_run" then "workflow_chain:parent_completion"
  elif .event=="merge_group" then "queue:simulated_queue"
  elif .event=="delete" then (if (.display_title|startswith("gh-readonly-queue/")) then "queue:simulated_queue" else "branch_push:explicit_bound" end)
  else "?" end) as $rule |
"\(.path)#\(.event) \($rule)"' runs-all-events.json | sort | uniq -c
```

It gives 29 sources over the 17 classes, none a push to `main`; the capture's display titles are neutralized, so no deletion names a group's branch.
The window's queue facts give the two queue sources: `settings_changed`, `cybermonklabs/legion:main@2026-12-06T10:10:00Z`, and `jump`, `cybermonklabs/legion#7166@2026-12-06T10:05:00Z`.

## Writing them again

`go test -run '^TestTheEventSourceManifestAccountsForEveryRecordedClass$' ./internal/sim/capacity/ -args -update-sources` writes `capacity-input.json.gz`, `manifest.json` and `event-sources.json` again from the captured page, the window and the extracts; without the flag the tests hold the three files to what those make, byte for byte.
`event-sources.json` is also what the command writes, with `--commit fixture` the producer revision it names:

```sh
"$TMPDIR/legion-sim" capacity sources --window testdata/sources/window.json \
  --capacity-input testdata/sources/capacity-input.json.gz --manifest testdata/sources/manifest.json \
  --commit fixture --out event-sources.json
```
