
## The reading and the step limits

T0 is 2026-12-04T17:00:00Z. Each step's limit comes from its own workflow's runs of the 7 days before T0 (73,563 runs; a pull request's run is read at the merge commit its `referenced_workflows` name), by `.github/scripts/step-limits.py`, which this pull request adds. The data is under `$TMPDIR` and is not committed; the output, each step's row with its samples, its longest successful run and its rule, is dispatch://INFRA-7846/artifact/step-limits-reading-md. `.github/ci-notes/step-limits.md` holds the rule and names each step below.

```sh
python3 .github/scripts/step-limits.py read --end 2026-12-04T17:00:00Z --days 7 --cache "$TMPDIR/step-limits-2026-12-04T17:00:00Z"
python3 .github/scripts/step-limits.py read --end 2026-12-04T17:00:00Z --days 30 --cache "$TMPDIR/step-limits-2026-12-04T17:00:00Z-30d" --files ci-caches.yaml
python3 .github/scripts/step-limits.py limits --end 2026-12-04T17:00:00Z --days 7 --cache "$TMPDIR/step-limits-2026-12-04T17:00:00Z" --cache-30 "$TMPDIR/step-limits-2026-12-04T17:00:00Z-30d" > "$TMPDIR/step-limits-2026-12-04T17:00:00Z.tsv"
python3 .github/scripts/step-limits.py check --limits "$TMPDIR/step-limits-2026-12-04T17:00:00Z.tsv"   # PASS: all 730 in-step(s) satisfy step-limit rules
```

Of the 730 install or download steps: 460 take 1.5 times their longest successful run (at least 2 minutes); 45 run a bounded command alone and take its bound; 192 bound their own attempts beside other work and take that bound plus 1.5 times their longest run; 28 `ci-job-tool-fallback.yaml` installs, whose logs show a failure by design, take their ladders alone, and 1 new step (`e2e.yaml#proof` "Install tmux") its bound (D14, dispatch://INFRA-7846/comment/62b73c10-7bac-4397-b01e-dcc2563b2026); 2 second checkouts take the step-kind rule; 2 `ci-caches.yaml` steps take the 30-day reading. 7 are clamped to their job's limit less 1. No job's `timeout-minutes` rises (D11). Each frozen install's bound B is 90 s, but 95 (`ci-caches-changes#fill`), 100 (`release-envoy-listener#docker`) and 105 (`dispatch-browser-nightly#re-record`, and #6900's dashboard).

Steps whose bounds keep no second attempt below their job's limit less 1 minute take 1.5 times their longest successful run plus the bounds of one fetch, at least 2 minutes and at most their job's limit less 1 (spec R2, D15, dispatch://INFRA-7846/comment/963d6675-4fec-45a2-b52e-862aa83d874f):

| Step | Its bounds | Job's limit | Its limit |
| --- | --- | ---: | ---: |
| `browser-image.yaml#build` step 2, install-crane | two ladders, 380 s | 3 min | 2 min (190 s + 1.5 × 2 s, the cap) |
| `ci-job-tool-fallback.yaml#tool-fallback` step 5, stage every row's bytes | 19 ladders, 3,610 s | 22 min | 5 min (190 s + 1.5 × 73 s) |
| `ci-job-ci-images.yaml#ci-images` step 6, `mirror-ci-tools.sh` | 21 ladders, 3,990 s | 25 min | 5 min (190 s + 1.5 × 71 s) |

Steps 4 and 8 of `browser-image.yaml#build` take smaller bounds that fit their 2 minutes: each registry read cuts an attempt at 20 s and starts none past 60 s (step 4) or 40 s (step 8, two reads). The `install-jj` steps of `ci-job-contracts.yaml` and `ci-job-pi-shared.yaml` take a shorter ladder window (`CI_TOOLS_RETRY_WINDOW`, 105 s and 115 s). A step that bounds its own run by design keeps that bound: the filter generation (9 min), the ci-ok hold (174 min), the forced-order tests (`go test -timeout 10m`, 14 to 16 min), the second reads and the leak-engine fetch (`step-limits.md`, "The named steps").

The inventory's other commands at the head:

```
python3 .github/scripts/step-limits.py fetches        # 0 unmapped fetch lines (641 mapped)
python3 .github/scripts/step-limits.py bun-installs   # 0 unwrapped frozen bun installs (67 total)
python3 .github/scripts/step-limits.py retries        # 0 retries around tests (115 retry construct(s) checked)
python3 .github/scripts/step-limits.py pairs          # 9 pair(s) of a first step and a second path to its source, 51 tool-fallback install(s), 0 failure(s)
```
