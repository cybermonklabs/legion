# The step limits reading of INFRA-7846

T0 is 2026-12-04T17:00:00Z; the window is the 7 days before it. cybermonklabs/legion#7157 writes every limit below from it; `.github/ci-notes/step-limits.md` says the rule.

## Commands

```
python3 .github/scripts/step-limits.py read --end 2026-12-04T17:00:00Z --days 7 --cache "$TMPDIR/step-limits-2026-12-04T17:00:00Z"
python3 .github/scripts/step-limits.py read --end 2026-12-04T17:00:00Z --days 30 --cache "$TMPDIR/step-limits-2026-12-04T17:00:00Z-30d" --files ci-caches.yaml
python3 .github/scripts/step-limits.py limits --end 2026-12-04T17:00:00Z --days 7 --cache "$TMPDIR/step-limits-2026-12-04T17:00:00Z" --cache-30 "$TMPDIR/step-limits-2026-12-04T17:00:00Z-30d" > "$TMPDIR/step-limits-2026-12-04T17:00:00Z.tsv"
python3 .github/scripts/step-limits.py check --limits "$TMPDIR/step-limits-2026-12-04T17:00:00Z.tsv"
```

The 7-day read ran from the tree of 387918ad, then again at the head for the merge commits of the pull request runs.

The limits were written at `77b063bda3b1fa319820fb924fa6e1e2b394511a`. The read's last progress line: `2026-12-05T10:25:12Z runs read 73,500 of 73,563: calls made 34,190 (REST 1,451, GraphQL 32,739), answered from the cache 0, GraphQL points spent 30,377, budgets left: REST core 8,738/15,000, GraphQL 9,334/10,000`. Its files: `definitions: 14,763 heads (0 gone), 682,957 workflow files reached (399 named but not in their head's tree), 3,472 distinct blobs`.

## The runs read, by workflow

| File | Role | Listed | Skipped | Kept | Read | Gone | Check runs | Steps | Status |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | --- |
| browser-image.yaml | top-level | 0 | 0 | 0 | 0 | 0 | 0 | 0 | read |
| ci-caches-changes.yaml | top-level | 441 | 0 | 441 | 441 | 0 | 882 | 8820 | read |
| ci-caches.yaml | top-level | 590 | 0 | 590 | 590 | 0 | 13644 | 97995 | read |
| ci-job-airlock-lean.yaml | called | none | none | none | none | none | none | none | read, its runs are those of ci.yaml, large-pr-lanes.yaml |
| ci-job-broker-client.yaml | called | none | none | none | none | none | none | none | read, its runs are those of ci.yaml, large-pr-lanes.yaml |
| ci-job-broker-multiprocess.yaml | called | none | none | none | none | none | none | none | read, its runs are those of ci.yaml, large-pr-lanes.yaml |
| ci-job-ci-filters.yaml | called | none | none | none | none | none | none | none | read, its runs are those of ci.yaml, large-pr-lanes.yaml |
| ci-job-ci-images.yaml | called | none | none | none | none | none | none | none | read, its runs are those of ci.yaml, large-pr-lanes.yaml |
| ci-job-claude-envoy.yaml | called | none | none | none | none | none | none | none | read, its runs are those of ci.yaml, large-pr-lanes.yaml |
| ci-job-conflicts-script.yaml | called | none | none | none | none | none | none | none | read, its runs are those of ci.yaml, large-pr-lanes.yaml |
| ci-job-contracts.yaml | called | none | none | none | none | none | none | none | read, its runs are those of ci.yaml, large-pr-lanes.yaml |
| ci-job-daemon-go.yaml | called | none | none | none | none | none | none | none | read, its runs are those of ci.yaml, large-pr-lanes.yaml |
| ci-job-dispatch-memory.yaml | called | none | none | none | none | none | none | none | read, its runs are those of ci.yaml, large-pr-lanes.yaml |
| ci-job-dispatch-multiprocess.yaml | called | none | none | none | none | none | none | none | read, its runs are those of ci.yaml, large-pr-lanes.yaml |
| ci-job-dispatch-two-builds.yaml | called | none | none | none | none | none | none | none | read, its runs are those of ci.yaml, large-pr-lanes.yaml |
| ci-job-dispatch-ui.yaml | called | none | none | none | none | none | none | none | read, its runs are those of ci.yaml, large-pr-lanes.yaml |
| ci-job-envoy-client.yaml | called | none | none | none | none | none | none | none | read, its runs are those of ci.yaml, large-pr-lanes.yaml |
| ci-job-envoy-e2e-local.yaml | called | none | none | none | none | none | none | none | read, its runs are those of ci.yaml, large-pr-lanes.yaml |
| ci-job-envoy-go-build.yaml | called | none | none | none | none | none | none | none | read, its runs are those of ci.yaml, large-pr-lanes.yaml |
| ci-job-envoy-go-checks.yaml | called | none | none | none | none | none | none | none | read, its runs are those of ci.yaml, large-pr-lanes.yaml |
| ci-job-envoy-go-claim-model.yaml | called | none | none | none | none | none | none | none | read, its runs are those of ci.yaml, large-pr-lanes.yaml |
| ci-job-envoy-go-race-api.yaml | called | none | none | none | none | none | none | none | read, its runs are those of ci.yaml, large-pr-lanes.yaml |
| ci-job-envoy-go-race-docs.yaml | called | none | none | none | none | none | none | none | read, its runs are those of ci.yaml, large-pr-lanes.yaml |
| ci-job-envoy-go-race.yaml | called | none | none | none | none | none | none | none | read, its runs are those of ci.yaml, large-pr-lanes.yaml |
| ci-job-envoy-go.yaml | called | none | none | none | none | none | none | none | read, its runs are those of ci.yaml, large-pr-lanes.yaml |
| ci-job-envoy-infra-go.yaml | called | none | none | none | none | none | none | none | read, its runs are those of ci.yaml, large-pr-lanes.yaml |
| ci-job-envoy-session-stall.yaml | called | none | none | none | none | none | none | none | read, its runs are those of ci.yaml, large-pr-lanes.yaml |
| ci-job-envoy-smoke.yaml | called | none | none | none | none | none | none | none | read, its runs are those of ci.yaml, large-pr-lanes.yaml |
| ci-job-lint.yaml | called | none | none | none | none | none | none | none | read, its runs are those of ci.yaml, large-pr-lanes.yaml |
| ci-job-listener-server-change.yaml | called | none | none | none | none | none | none | none | read, its runs are those of ci.yaml, large-pr-lanes.yaml |
| ci-job-merge-window-image.yaml | called | none | none | none | none | none | none | none | read, its runs are those of ci.yaml, large-pr-lanes.yaml |
| ci-job-pi-envoy.yaml | called | none | none | none | none | none | none | none | read, its runs are those of ci.yaml, large-pr-lanes.yaml |
| ci-job-pi-legion.yaml | called | none | none | none | none | none | none | none | read, its runs are those of ci.yaml, large-pr-lanes.yaml |
| ci-job-pi-shared.yaml | called | none | none | none | none | none | none | none | read, its runs are those of ci.yaml, large-pr-lanes.yaml |
| ci-job-plugin-pack.yaml | called | none | none | none | none | none | none | none | read, its runs are those of ci.yaml, large-pr-lanes.yaml |
| ci-job-private-names-port.yaml | called | none | none | none | none | none | none | none | read, its runs are those of ci.yaml, large-pr-lanes.yaml |
| ci-job-proof-sdk-offline.yaml | called | none | none | none | none | none | none | none | read, its runs are those of ci.yaml, large-pr-lanes.yaml |
| ci-job-sessions-script.yaml | called | none | none | none | none | none | none | none | read, its runs are those of ci.yaml, large-pr-lanes.yaml |
| ci-job-test-fixtures.yaml | called | none | none | none | none | none | none | none | read, its runs are those of ci.yaml, large-pr-lanes.yaml |
| ci-job-test.yaml | called | none | none | none | none | none | none | none | read, its runs are those of ci.yaml, large-pr-lanes.yaml |
| ci-job-text-checks.yaml | called | none | none | none | none | none | none | none | read, its runs are those of ci.yaml, large-pr-lanes.yaml |
| ci-job-tool-fallback-arm.yaml | called | none | none | none | none | none | none | none | read, its runs are those of ci.yaml, large-pr-lanes.yaml |
| ci-job-tool-fallback.yaml | called | none | none | none | none | none | none | none | read, its runs are those of ci.yaml, large-pr-lanes.yaml |
| ci-job-typecheck.yaml | called | none | none | none | none | none | none | none | read, its runs are those of ci.yaml, large-pr-lanes.yaml |
| ci-results.yaml | top-level | 16 | 1 | 15 | 15 | 0 | 34 | 523 | read |
| ci.yaml | top-level | 15513 | 0 | 15513 | 15513 | 0 | 1354826 | 12641837 | read |
| codeql.yaml | top-level | 10464 | 2 | 10462 | 10462 | 0 | 10714 | 181395 | read |
| dispatch-browser-nightly.yaml | top-level | 66 | 0 | 66 | 66 | 0 | 1078 | 22110 | read |
| dispatch-browser.yaml | called | none | none | none | none | none | none | none | read, its runs are those of ci.yaml, dispatch-browser-nightly.yaml, large-pr-lanes.yaml |
| dispatch-unit-repeat.yaml | top-level | 210 | 0 | 210 | 210 | 0 | 1743 | 17882 | read |
| docs-pages.yaml | top-level | 355 | 0 | 355 | 355 | 0 | 1343 | 12922 | read |
| docs-site.yaml | called | none | none | none | none | none | none | none | read, its runs are those of ci.yaml, docs-pages.yaml, large-pr-lanes.yaml |
| e2e.yaml | top-level | 2570 | 2174 | 396 | 396 | 0 | 1724 | 23595 | read |
| image-candidate.yaml | top-level | 161 | 158 | 3 | 3 | 0 | 6 | 36 | read |
| large-pr-label.yaml | top-level | 27008 | 21467 | 5541 | 5541 | 0 | 5840 | 26235 | read |
| large-pr-lanes.yaml | top-level | 21631 | 21186 | 445 | 445 | 0 | 44190 | 615152 | read |
| main-bypass-check.yaml | top-level | 441 | 0 | 441 | 441 | 0 | 441 | 2205 | read |
| merge-group-removed.yaml | top-level | 2373 | 917 | 1456 | 1456 | 0 | 1456 | 7280 | read |
| pr-title.yaml | top-level | 18573 | 0 | 18573 | 18573 | 0 | 17779 | 88850 | read |
| private-names.yaml | top-level | 13598 | 0 | 13598 | 13598 | 0 | 14424 | 98302 | read |
| release-envoy-infra.yaml | top-level | 287 | 0 | 287 | 287 | 0 | 762 | 5456 | read |
| release-envoy-listener.yaml | top-level | 339 | 0 | 339 | 339 | 0 | 3797 | 38233 | read |
| release.yaml | top-level | 399 | 0 | 399 | 399 | 0 | 4164 | 41489 | read |
| worker-image.yaml | top-level | 33 | 0 | 33 | 33 | 0 | 66 | 580 | read |
| workflow-files.yaml | top-level | 4400 | 0 | 4400 | 4400 | 0 | 4558 | 27697 | read |

## Counts

- `rows: 730; by rule and fallback: 1.5x / after-a-cut step-kind actions/checkout 2, 1.5x / none 494, bounded alone / none 43, bounded other work / 30-day 2, bounded other work / dropped-by-logs bounds 28, bounded other work / new-step bounds 1, bounded other work / none 160`
- `joined 73563 runs of the reading (0 whose steps the cache lacks), 757930 jobs (35368 re-run copies counted once); calls made 3 (REST 3, GraphQL 0), answered from the cache 2,081, GraphQL points spent 0, budgets left: REST core ?/?, GraphQL ?/?`
- `unmatched records: 479`
- `unmatched records: 0`
- `unresolved jobs: 1297`
- `unresolved jobs: 0`
- `runs refused, their referenced workflows naming two commits: 0`
- `runs refused, their referenced workflows naming two commits: 0`
- `log dropped` notes: 48272 (a continue-on-error sample whose job log shows a failure is no successful run)

## Each frozen install's B

- frozen-bun B: .github/workflows/ci-caches-changes.yaml#fill step 9 (Run bun install --frozen-lockfile): B 95 s, the larger of 90 s and 1.5 × 61 s, the 99th percentile of its 441 successful installs, rounded up to 5 s: 95 s; 2 of its installs took longer than 95 s, each to be cut once and tried again
- frozen-bun B: .github/workflows/ci-job-broker-client.yaml#broker-client step 3 (Run bun install --frozen-lockfile): B 90 s, the larger of 90 s and 1.5 × 14 s, the 99th percentile of its 5996 successful installs, rounded up to 5 s: 90 s; 14 of its installs took longer than 90 s, each to be cut once and tried again
- frozen-bun B: .github/workflows/ci-job-claude-envoy.yaml#claude-envoy step 4 (Run bun install --frozen-lockfile): B 90 s, #6900's, which stays; the reading gives the larger of 90 s and 1.5 × 14 s, the 99th percentile of its 7089 successful installs, rounded up to 5 s: 90 s; 9 of its installs took longer than 90 s, each to be cut once and tried again
- frozen-bun B: .github/workflows/ci-job-conflicts-script.yaml#conflicts-script step 3 (Run bun install --frozen-lockfile): B 90 s, the larger of 90 s and 1.5 × 15 s, the 99th percentile of its 3021 successful installs, rounded up to 5 s: 90 s; 5 of its installs took longer than 90 s, each to be cut once and tried again
- frozen-bun B: .github/workflows/ci-job-contracts.yaml#contracts step 3 (Run bun install --frozen-lockfile): B 90 s, the larger of 90 s and 1.5 × 17 s, the 99th percentile of its 6314 successful installs, rounded up to 5 s: 90 s; 11 of its installs took longer than 90 s, each to be cut once and tried again
- frozen-bun B: .github/workflows/ci-job-dispatch-two-builds.yaml#dispatch-two-builds step 10 (Run bun install --frozen-lockfile): B 90 s, the larger of 90 s and 1.5 × 21 s, the 99th percentile of its 4616 successful installs, rounded up to 5 s: 90 s; 17 of its installs took longer than 90 s, each to be cut once and tried again
- frozen-bun B: .github/workflows/ci-job-dispatch-two-builds.yaml#dispatch-two-builds-same step 10 (Run bun install --frozen-lockfile): B 90 s, the larger of 90 s and 1.5 × 21 s, the 99th percentile of its 1691 successful installs, rounded up to 5 s: 90 s; 11 of its installs took longer than 90 s, each to be cut once and tried again
- frozen-bun B: .github/workflows/ci-job-dispatch-ui.yaml#dispatch-ui step 3 (Run bun install --frozen-lockfile): B 90 s, the larger of 90 s and 1.5 × 13 s, the 99th percentile of its 7224 successful installs, rounded up to 5 s: 90 s; 22 of its installs took longer than 90 s, each to be cut once and tried again
- frozen-bun B: .github/workflows/ci-job-dispatch-ui.yaml#dispatch-ui-harness step 3 (Run bun install --frozen-lockfile): B 90 s, the larger of 90 s and 1.5 × 17 s, the 99th percentile of its 6794 successful installs, rounded up to 5 s: 90 s; 16 of its installs took longer than 90 s, each to be cut once and tried again
- frozen-bun B: .github/workflows/ci-job-envoy-client.yaml#envoy-client step 3 (Run bun install --frozen-lockfile): B 90 s, the larger of 90 s and 1.5 × 15 s, the 99th percentile of its 6651 successful installs, rounded up to 5 s: 90 s; 17 of its installs took longer than 90 s, each to be cut once and tried again
- frozen-bun B: .github/workflows/ci-job-envoy-e2e-local.yaml#envoy-e2e-local step 3 (Run bun install --frozen-lockfile): B 90 s, the larger of 90 s and 1.5 × 14 s, the 99th percentile of its 7131 successful installs, rounded up to 5 s: 90 s; 6 of its installs took longer than 90 s, each to be cut once and tried again
- frozen-bun B: .github/workflows/ci-job-envoy-go-build.yaml#envoy-go-build step 7 (Run bun install --frozen-lockfile): B 90 s, the larger of 90 s and 1.5 × 17 s, the 99th percentile of its 11367 successful installs, rounded up to 5 s: 90 s; 18 of its installs took longer than 90 s, each to be cut once and tried again
- frozen-bun B: .github/workflows/ci-job-envoy-go-checks.yaml#envoy-go-checks step 3 (Run bun install --frozen-lockfile): B 90 s, the larger of 90 s and 1.5 × 15 s, the 99th percentile of its 3662 successful installs, rounded up to 5 s: 90 s; 6 of its installs took longer than 90 s, each to be cut once and tried again
- frozen-bun B: .github/workflows/ci-job-envoy-session-stall.yaml#envoy-session-stall step 3 (Run bun install --frozen-lockfile): B 90 s, the larger of 90 s and 1.5 × 13 s, the 99th percentile of its 9795 successful installs, rounded up to 5 s: 90 s; 17 of its installs took longer than 90 s, each to be cut once and tried again
- frozen-bun B: .github/workflows/ci-job-lint.yaml#lint step 24 (Install dependencies): B 90 s, the larger of 90 s and 1.5 × 16 s, the 99th percentile of its 12951 successful installs, rounded up to 5 s: 90 s; 25 of its installs took longer than 90 s, each to be cut once and tried again
- frozen-bun B: .github/workflows/ci-job-pi-envoy.yaml#pi-envoy step 5 (Run bun install --frozen-lockfile): B 90 s, the larger of 90 s and 1.5 × 18 s, the 99th percentile of its 6986 successful installs, rounded up to 5 s: 90 s; 23 of its installs took longer than 90 s, each to be cut once and tried again
- frozen-bun B: .github/workflows/ci-job-pi-legion.yaml#pi-legion step 7 (Run bun install --frozen-lockfile): B 90 s, the larger of 90 s and 1.5 × 29 s, the 99th percentile of its 4745 successful installs, rounded up to 5 s: 90 s; 26 of its installs took longer than 90 s, each to be cut once and tried again
- frozen-bun B: .github/workflows/ci-job-pi-legion.yaml#pi-legion-build step 3 (Run bun install --frozen-lockfile): B 90 s, the larger of 90 s and 1.5 × 15 s, the 99th percentile of its 8488 successful installs, rounded up to 5 s: 90 s; 16 of its installs took longer than 90 s, each to be cut once and tried again
- frozen-bun B: .github/workflows/ci-job-pi-shared.yaml#pi-shared step 3 (Run bun install --frozen-lockfile): B 90 s, the larger of 90 s and 1.5 × 15 s, the 99th percentile of its 7019 successful installs, rounded up to 5 s: 90 s; 13 of its installs took longer than 90 s, each to be cut once and tried again
- frozen-bun B: .github/workflows/ci-job-plugin-pack.yaml#plugin-pack step 3 (Install dependencies): B 90 s, the larger of 90 s and 1.5 × 18 s, the 99th percentile of its 11328 successful installs, rounded up to 5 s: 90 s; 29 of its installs took longer than 90 s, each to be cut once and tried again
- frozen-bun B: .github/workflows/ci-job-plugin-pack.yaml#step-models-chain step 3 (Install dependencies): B 90 s, the larger of 90 s and 1.5 × 19 s, the 99th percentile of its 3087 successful installs, rounded up to 5 s: 90 s; 12 of its installs took longer than 90 s, each to be cut once and tried again
- frozen-bun B: .github/workflows/ci-job-proof-sdk-offline.yaml#proof-sdk-offline step 5 (Frozen install behind the proxy, cold): B 90 s, the larger of 90 s and 1.5 × 56 s, the 99th percentile of its 2279 successful installs, rounded up to 5 s: 90 s; 3 of its installs took longer than 90 s, each to be cut once and tried again
- frozen-bun B: .github/workflows/ci-job-proof-sdk-offline.yaml#proof-sdk-offline step 6 (Frozen install behind the proxy, warm): B 90 s, the larger of 90 s and 1.5 × 2 s, the 99th percentile of its 2279 successful installs, rounded up to 5 s: 90 s; 0 of its installs took longer than 90 s, each to be cut once and tried again
- frozen-bun B: .github/workflows/ci-job-test-fixtures.yaml#test-fixtures step 3 (Run bun install --frozen-lockfile): B 90 s, the larger of 90 s and 1.5 × 14 s, the 99th percentile of its 2324 successful installs, rounded up to 5 s: 90 s; 3 of its installs took longer than 90 s, each to be cut once and tried again
- frozen-bun B: .github/workflows/ci-job-test.yaml#test step 3 (Install dependencies): B 90 s, the larger of 90 s and 1.5 × 16 s, the 99th percentile of its 3866 successful installs, rounded up to 5 s: 90 s; 5 of its installs took longer than 90 s, each to be cut once and tried again
- frozen-bun B: .github/workflows/ci-job-test.yaml#tooling-checks step 3 (Install dependencies): B 90 s, the larger of 90 s and 1.5 × 16 s, the 99th percentile of its 10580 successful installs, rounded up to 5 s: 90 s; 23 of its installs took longer than 90 s, each to be cut once and tried again
- frozen-bun B: .github/workflows/ci.yaml#changes step 7 (Install dependencies): B 90 s, the larger of 90 s and 1.5 × 14 s, the 99th percentile of its 14281 successful installs, rounded up to 5 s: 90 s; 14 of its installs took longer than 90 s, each to be cut once and tried again
- frozen-bun B: .github/workflows/dispatch-browser-nightly.yaml#re-record step 5 (Run bun install --frozen-lockfile): B 105 s, the larger of 90 s and 1.5 × 69 s, the 99th percentile of its 64 successful installs, rounded up to 5 s: 105 s; 0 of its installs took longer than 105 s, each to be cut once and tried again
- frozen-bun B: .github/workflows/dispatch-browser.yaml#dashboard step 3 (Run bun install --frozen-lockfile): B 105 s, #6900's, which stays; the reading gives the larger of 90 s and 1.5 × 20 s, the 99th percentile of its 5587 successful installs, rounded up to 5 s: 90 s; 6 of its installs took longer than 105 s, each to be cut once and tried again
- frozen-bun B: .github/workflows/dispatch-browser.yaml#shard step 8 (Run bun install --frozen-lockfile): B 90 s, the larger of 90 s and 1.5 × 22 s, the 99th percentile of its 68898 successful installs, rounded up to 5 s: 90 s; 208 of its installs took longer than 90 s, each to be cut once and tried again
- frozen-bun B: .github/workflows/dispatch-browser.yaml#alone step 8 (Run bun install --frozen-lockfile): B 90 s, the larger of 90 s and 1.5 × 32 s, the 99th percentile of its 13151 successful installs, rounded up to 5 s: 90 s; 43 of its installs took longer than 90 s, each to be cut once and tried again
- frozen-bun B: .github/workflows/dispatch-browser.yaml#multiprocess step 5 (Run bun install --frozen-lockfile): B 90 s, the larger of 90 s and 1.5 × 18 s, the 99th percentile of its 3902 successful installs, rounded up to 5 s: 90 s; 12 of its installs took longer than 90 s, each to be cut once and tried again
- frozen-bun B: .github/workflows/dispatch-browser.yaml#embedder step 5 (Run bun install --frozen-lockfile): B 90 s, the larger of 90 s and 1.5 × 18 s, the 99th percentile of its 10285 successful installs, rounded up to 5 s: 90 s; 36 of its installs took longer than 90 s, each to be cut once and tried again
- frozen-bun B: .github/workflows/dispatch-browser.yaml#visual step 5 (Run bun install --frozen-lockfile): B 90 s, the larger of 90 s and 1.5 × 19 s, the 99th percentile of its 3929 successful installs, rounded up to 5 s: 90 s; 9 of its installs took longer than 90 s, each to be cut once and tried again
- frozen-bun B: .github/workflows/dispatch-browser.yaml#merge step 3 (Run bun install --frozen-lockfile): B 90 s, the larger of 90 s and 1.5 × 15 s, the 99th percentile of its 10956 successful installs, rounded up to 5 s: 90 s; 12 of its installs took longer than 90 s, each to be cut once and tried again
- frozen-bun B: .github/workflows/dispatch-unit-repeat.yaml#repeat step 3 (Run bun install --frozen-lockfile): B 90 s, the larger of 90 s and 1.5 × 13 s, the 99th percentile of its 1348 successful installs, rounded up to 5 s: 90 s; 2 of its installs took longer than 90 s, each to be cut once and tried again
- frozen-bun B: .github/workflows/docs-site.yaml#build step 6 (Run bun install --frozen-lockfile): B 90 s, the larger of 90 s and 1.5 × 16 s, the 99th percentile of its 11785 successful installs, rounded up to 5 s: 90 s; 29 of its installs took longer than 90 s, each to be cut once and tried again
- frozen-bun B: .github/workflows/e2e.yaml#proof step 5 (Run bun install --frozen-lockfile): B 90 s, the larger of 90 s and 1.5 × 19 s, the 99th percentile of its 742 successful installs, rounded up to 5 s: 90 s; 3 of its installs took longer than 90 s, each to be cut once and tried again
- frozen-bun B: .github/workflows/release-envoy-listener.yaml#build step 3 (Run bun install --frozen-lockfile): B 90 s, the larger of 90 s and 1.5 × 18 s, the 99th percentile of its 498 successful installs, rounded up to 5 s: 90 s; 1 of its installs took longer than 90 s, each to be cut once and tried again
- frozen-bun B: .github/workflows/release-envoy-listener.yaml#docker step 5 (Run bun install --frozen-lockfile): B 100 s, the larger of 90 s and 1.5 × 65 s, the 99th percentile of its 498 successful installs, rounded up to 5 s: 100 s; 2 of its installs took longer than 100 s, each to be cut once and tried again
- frozen-bun B: .github/workflows/release.yaml#pi_envoy_build step 7 (Install dependencies): B 90 s, the larger of 90 s and 1.5 × 15 s, the 99th percentile of its 104 successful installs, rounded up to 5 s: 90 s; 1 of its installs took longer than 90 s, each to be cut once and tried again
- frozen-bun B: .github/workflows/release.yaml#pi_legion_build step 7 (Install dependencies): B 90 s, the larger of 90 s and 1.5 × 12 s, the 99th percentile of its 117 successful installs, rounded up to 5 s: 90 s; 0 of its installs took longer than 90 s, each to be cut once and tried again
- frozen-bun B: .github/workflows/release.yaml#claude_envoy_build step 7 (Install dependencies): B 90 s, the larger of 90 s and 1.5 × 12 s, the 99th percentile of its 124 successful installs, rounded up to 5 s: 90 s; 0 of its installs took longer than 90 s, each to be cut once and tried again

## Named steps

- named 30-day: .github/workflows/ci-caches.yaml#dispatch-builds step 10 (Build the first-rollout build): 200 s + 1.5 × 77 s = 5.26 min, limit 6 min
- named 30-day: .github/workflows/ci-caches.yaml#elan step 3 (Run ./.github/actions/install-elan): 380 s + 1.5 × 2 s = 6.38 min, limit 7 min
- named after-a-cut: .github/workflows/ci-job-dispatch-two-builds.yaml#dispatch-two-builds step 4 (Check out again, after a first attempt that did not complete): 1.5 × 58 s (actions/checkout, the spec's table) = 1.45 min, limit 2 min; a second path that runs only after its first step's limit cut it, so no successful run by design
- named after-a-cut: .github/workflows/ci-job-dispatch-two-builds.yaml#dispatch-two-builds-same step 4 (Check out again, after a first attempt that did not complete): 1.5 × 58 s (actions/checkout, the spec's table) = 1.45 min, limit 2 min; a second path that runs only after its first step's limit cut it, so no successful run by design
- named bounded: .github/workflows/browser-image.yaml#build step 2 (Run ./.github/actions/install-crane): 190 s (one fetch) + 1.5 × 2 s = 3.22 min, limit 2 min; bounds of 380 s does not fit below the job's limit less 1 (2 min), and a bound below 240 s keeps no second attempt: it takes the bound of one fetch's attempts, 190 s, and its fetches try again only within its limit (D15); the job's limit stays 3, since no job's limit rises
- named bounded: .github/workflows/browser-image.yaml#build step 4 (Decide whether to publish): 60 s + 1.5 × 27 s = 1.68 min, limit 2 min
- named bounded: .github/workflows/browser-image.yaml#build step 8 (Tag and record the image this run leaves): 80 s + 1.5 × 22 s = 1.88 min, limit 2 min
- named bounded: .github/workflows/ci-caches-changes.yaml#fill step 7 (Run .github/scripts/go-install-archive.sh packages/daemon/go.mod): 320 s + 1.5 × 6 s = 5.48 min, limit 6 min
- named bounded: .github/workflows/ci-caches-changes.yaml#fill step 8 (Run ./.github/actions/setup-bun): 190 s + 1.5 × 4 s = 3.27 min, limit 4 min
- named bounded: .github/workflows/ci-caches-changes.yaml#fill step 9 (Run bun install --frozen-lockfile): 2 × (95 + 5) + 10 s = 3.50 min, limit 4 min
- named bounded: .github/workflows/ci-caches.yaml#dispatch-builds step 3 (Run ./.github/actions/setup-bun): 190 s + 1.5 × 5 s = 3.29 min, limit 4 min
- named bounded: .github/workflows/ci-caches.yaml#dispatch-builds step 6 (Build the previous build): 200 s + 1.5 × 193 s = 8.16 min, limit 9 min
- named bounded: .github/workflows/ci-caches.yaml#dispatch-builds step 10 (Build the first-rollout build): 200 s + 1.5 × 77 s = 5.26 min, limit 6 min
- named bounded: .github/workflows/ci-caches.yaml#elan step 3 (Run ./.github/actions/install-elan): 380 s + 1.5 × 2 s = 6.38 min, limit 7 min
- named bounded: .github/workflows/ci-job-airlock-lean.yaml#airlock-lean step 3 (Install gotestsum): 380 s + 1.5 × 65 s = 7.96 min, limit 8 min
- named bounded: .github/workflows/ci-job-airlock-lean.yaml#airlock-lean step 5 (Run ./.github/actions/install-elan): 380 s + 1.5 × 1 s = 6.36 min, limit 7 min
- named bounded: .github/workflows/ci-job-broker-client.yaml#broker-client step 2 (Run ./.github/actions/setup-bun): 190 s + 1.5 × 57 s = 4.59 min, limit 5 min
- named bounded: .github/workflows/ci-job-broker-client.yaml#broker-client step 3 (Run bun install --frozen-lockfile): 2 × (90 + 5) + 10 s = 3.33 min, limit 4 min
- named bounded: .github/workflows/ci-job-broker-multiprocess.yaml#broker-multiprocess step 3 (Install gotestsum): 380 s + 1.5 × 10 s = 6.58 min, limit 7 min
- named bounded: .github/workflows/ci-job-ci-images.yaml#ci-images step 2 (Run ./.github/actions/install-crane): 380 s + 1.5 × 64 s = 7.93 min, limit 8 min
- named bounded: .github/workflows/ci-job-ci-images.yaml#ci-images step 4 (Copy every image the package does not hold): 120 s + 1.5 × 277 s = 8.93 min, limit 9 min
- named bounded: .github/workflows/ci-job-ci-images.yaml#ci-images step 5 (Check the package holds every row of .github/ci-images.yaml): 120 s + 1.5 × 58 s = 3.45 min, limit 4 min
- named bounded: .github/workflows/ci-job-claude-envoy.yaml#claude-envoy step 2 (Run ./.github/actions/setup-bun): 190 s + 1.5 × 14 s = 3.52 min, limit 4 min
- named bounded: .github/workflows/ci-job-claude-envoy.yaml#claude-envoy step 4 (Run bun install --frozen-lockfile): 2 × (90 + 5) + 10 s = 3.33 min, limit 4 min
- named bounded: .github/workflows/ci-job-claude-envoy.yaml#claude-envoy step 9 (Pre-pull the NATS image the reply-grant row runs): 120 s + 1.5 × 83 s = 4.08 min, limit 5 min
- named bounded: .github/workflows/ci-job-claude-envoy.yaml#claude-envoy step 10 (Install zsh): 44 s + 1.5 × 67 s = 2.41 min, limit 3 min
- named bounded: .github/workflows/ci-job-conflicts-script.yaml#conflicts-script step 2 (Run ./.github/actions/setup-bun): 190 s + 1.5 × 8 s = 3.37 min, limit 4 min
- named bounded: .github/workflows/ci-job-conflicts-script.yaml#conflicts-script step 3 (Run bun install --frozen-lockfile): 2 × (90 + 5) + 10 s = 3.33 min, limit 4 min
- named bounded: .github/workflows/ci-job-contracts.yaml#contracts step 2 (Run ./.github/actions/setup-bun): 190 s + 1.5 × 7 s = 3.34 min, limit 4 min
- named bounded: .github/workflows/ci-job-contracts.yaml#contracts step 3 (Run bun install --frozen-lockfile): 2 × (90 + 5) + 10 s = 3.33 min, limit 4 min
- named bounded: .github/workflows/ci-job-contracts.yaml#contracts step 5 (Run ./.github/actions/install-jj): 525 s + 1.5 × 10 s = 9.00 min, limit 9 min
- named bounded: .github/workflows/ci-job-daemon-go.yaml#daemon-go-legs step 3 (Install gotestsum): 380 s + 1.5 × 16 s = 6.73 min, limit 7 min
- named bounded: .github/workflows/ci-job-daemon-go.yaml#daemon-go-legs step 5 (Install tmux): 420 s + 1.5 × 54 s = 8.35 min, limit 9 min
- named bounded: .github/workflows/ci-job-daemon-go.yaml#daemon-go-legs step 6 (Run ./.github/actions/install-jj): 570 s + 1.5 × 67 s = 11.18 min, limit 12 min
- named bounded: .github/workflows/ci-job-daemon-go.yaml#daemon-go-legs step 7 (Run ./.github/actions/install-omp): 190 s + 1.5 × 31 s = 3.94 min, limit 4 min
- named bounded: .github/workflows/ci-job-daemon-go.yaml#daemon-go-legs step 8 (Run ./.github/actions/install-uv): 380 s + 1.5 × 13 s = 6.66 min, limit 7 min
- named bounded: .github/workflows/ci-job-daemon-go.yaml#daemon-go-legs step 9 (Pull the NATS and PgBouncer test container images): 120 s + 1.5 × 214 s = 7.35 min, limit 8 min
- named bounded: .github/workflows/ci-job-daemon-go.yaml#daemon-go-legs step 12 (Pull the PostgreSQL 16 test container image): 120 s + 1.5 × 125 s = 5.12 min, limit 6 min
- named bounded: .github/workflows/ci-job-daemon-go.yaml#daemon-go-race-legs step 3 (Install gotestsum): 380 s + 1.5 × 64 s = 7.93 min, limit 8 min
- named bounded: .github/workflows/ci-job-daemon-go.yaml#daemon-go-race-legs step 7 (Install tmux): 420 s + 1.5 × 53 s = 8.32 min, limit 9 min
- named bounded: .github/workflows/ci-job-daemon-go.yaml#daemon-go-race-legs step 8 (Install PostgreSQL 18 and pgvector (the launcher's TestPGDisk tests)): 160 s + 1.5 × 253 s = 8.99 min, limit 9 min
- named bounded: .github/workflows/ci-job-daemon-go.yaml#daemon-go-race-legs step 9 (Run ./.github/actions/install-jj): 570 s + 1.5 × 67 s = 11.18 min, limit 12 min
- named bounded: .github/workflows/ci-job-daemon-go.yaml#daemon-go-race-legs step 10 (Run ./.github/actions/install-omp): 190 s + 1.5 × 17 s = 3.59 min, limit 4 min
- named bounded: .github/workflows/ci-job-daemon-go.yaml#daemon-go-race-legs step 11 (Pull the NATS test container images): 120 s + 1.5 × 135 s = 5.38 min, limit 6 min
- named bounded: .github/workflows/ci-job-dispatch-memory.yaml#dispatch-memory step 3 (Install gotestsum): 380 s + 1.5 × 10 s = 6.58 min, limit 7 min
- named bounded: .github/workflows/ci-job-dispatch-multiprocess.yaml#dispatch-multiprocess step 3 (Install gotestsum): 380 s + 1.5 × 10 s = 6.58 min, limit 7 min
- named bounded: .github/workflows/ci-job-dispatch-two-builds.yaml#dispatch-two-builds step 7 (Install gotestsum): 380 s + 1.5 × 16 s = 6.73 min, limit 7 min
- named bounded: .github/workflows/ci-job-dispatch-two-builds.yaml#dispatch-two-builds step 9 (Run ./.github/actions/setup-bun): 190 s + 1.5 × 25 s = 3.79 min, limit 4 min
- named bounded: .github/workflows/ci-job-dispatch-two-builds.yaml#dispatch-two-builds step 10 (Run bun install --frozen-lockfile): 2 × (90 + 5) + 10 s = 3.33 min, limit 4 min
- named bounded: .github/workflows/ci-job-dispatch-two-builds.yaml#dispatch-two-builds step 13 (Build the previous build): 200 s + 1.5 × 118 s = 6.28 min, limit 7 min
- named bounded: .github/workflows/ci-job-dispatch-two-builds.yaml#dispatch-two-builds step 16 (Build the first-rollout build): 200 s + 1.5 × 85 s = 5.46 min, limit 6 min
- named bounded: .github/workflows/ci-job-dispatch-two-builds.yaml#dispatch-two-builds-same step 7 (Install gotestsum): 380 s + 1.5 × 2 s = 6.38 min, limit 7 min
- named bounded: .github/workflows/ci-job-dispatch-two-builds.yaml#dispatch-two-builds-same step 9 (Run ./.github/actions/setup-bun): 190 s + 1.5 × 7 s = 3.34 min, limit 4 min
- named bounded: .github/workflows/ci-job-dispatch-two-builds.yaml#dispatch-two-builds-same step 10 (Run bun install --frozen-lockfile): 2 × (90 + 5) + 10 s = 3.33 min, limit 4 min
- named bounded: .github/workflows/ci-job-dispatch-two-builds.yaml#dispatch-two-builds-same step 11 (Build this tree as the previous build): 200 s + 1.5 × 111 s = 6.11 min, limit 7 min
- named bounded: .github/workflows/ci-job-dispatch-ui.yaml#dispatch-ui step 2 (Run ./.github/actions/setup-bun): 190 s + 1.5 × 14 s = 3.52 min, limit 4 min
- named bounded: .github/workflows/ci-job-dispatch-ui.yaml#dispatch-ui step 3 (Run bun install --frozen-lockfile): 2 × (90 + 5) + 10 s = 3.33 min, limit 4 min
- named bounded: .github/workflows/ci-job-dispatch-ui.yaml#dispatch-ui-harness step 2 (Run ./.github/actions/setup-bun): 190 s + 1.5 × 51 s = 4.44 min, limit 5 min
- named bounded: .github/workflows/ci-job-dispatch-ui.yaml#dispatch-ui-harness step 3 (Run bun install --frozen-lockfile): 2 × (90 + 5) + 10 s = 3.33 min, limit 4 min
- named bounded: .github/workflows/ci-job-dispatch-ui.yaml#dispatch-ui-harness step 6 (Install zsh): 44 s + 1.5 × 68 s = 2.43 min, limit 3 min
- named bounded: .github/workflows/ci-job-envoy-client.yaml#envoy-client step 2 (Run ./.github/actions/setup-bun): 190 s + 1.5 × 24 s = 3.77 min, limit 4 min
- named bounded: .github/workflows/ci-job-envoy-client.yaml#envoy-client step 3 (Run bun install --frozen-lockfile): 2 × (90 + 5) + 10 s = 3.33 min, limit 4 min
- named bounded: .github/workflows/ci-job-envoy-client.yaml#envoy-client step 7 (Pre-pull the NATS image the credential tests run): 120 s + 1.5 × 121 s = 5.03 min, limit 6 min
- named bounded: .github/workflows/ci-job-envoy-e2e-local.yaml#envoy-e2e-local step 2 (Run ./.github/actions/setup-bun): 190 s + 1.5 × 56 s = 4.57 min, limit 5 min
- named bounded: .github/workflows/ci-job-envoy-e2e-local.yaml#envoy-e2e-local step 3 (Run bun install --frozen-lockfile): 2 × (90 + 5) + 10 s = 3.33 min, limit 4 min
- named bounded: .github/workflows/ci-job-envoy-go-build.yaml#envoy-go-build step 6 (Run ./.github/actions/setup-bun): 190 s + 1.5 × 9 s = 3.39 min, limit 4 min
- named bounded: .github/workflows/ci-job-envoy-go-build.yaml#envoy-go-build step 7 (Run bun install --frozen-lockfile): 2 × (90 + 5) + 10 s = 3.33 min, limit 4 min
- named bounded: .github/workflows/ci-job-envoy-go-build.yaml#envoy-go-build step 9 (Install gotestsum): 380 s + 1.5 × 63 s = 7.91 min, limit 8 min
- named bounded: .github/workflows/ci-job-envoy-go-checks.yaml#envoy-go-checks step 2 (Run ./.github/actions/setup-bun): 190 s + 1.5 × 5 s = 3.29 min, limit 4 min
- named bounded: .github/workflows/ci-job-envoy-go-checks.yaml#envoy-go-checks step 3 (Run bun install --frozen-lockfile): 2 × (90 + 5) + 10 s = 3.33 min, limit 4 min
- named bounded: .github/workflows/ci-job-envoy-go-checks.yaml#envoy-go-checks step 7 (Run ./.github/actions/install-helm): 380 s + 1.5 × 68 s = 8.03 min, limit 9 min
- named bounded: .github/workflows/ci-job-envoy-go-claim-model.yaml#envoy-go-claim-model step 3 (Install gotestsum): 380 s + 1.5 × 15 s = 6.71 min, limit 7 min
- named bounded: .github/workflows/ci-job-envoy-go-race.yaml#envoy-go-race-legs step 3 (Install gotestsum): 380 s + 1.5 × 11 s = 6.61 min, limit 7 min
- named bounded: .github/workflows/ci-job-envoy-go.yaml#envoy-go-legs step 8 (Pull test container images): 120 s + 1.5 × 127 s = 5.17 min, limit 6 min
- named bounded: .github/workflows/ci-job-envoy-go.yaml#envoy-go-legs step 10 (Install pinned Quint for model replay): 760 s + 1.5 × 15 s = 13.04 min, limit 14 min
- named bounded: .github/workflows/ci-job-envoy-go.yaml#envoy-go-alone step 3 (Install gotestsum): 380 s + 1.5 × 10 s = 6.58 min, limit 7 min
- named bounded: .github/workflows/ci-job-envoy-go.yaml#envoy-go-alone step 9 (Pull test container images): 120 s + 1.5 × 112 s = 4.80 min, limit 5 min
- named bounded: .github/workflows/ci-job-envoy-go.yaml#envoy-go-race-impossible step 3 (Install gotestsum): 380 s + 1.5 × 64 s = 7.93 min, limit 8 min
- named bounded: .github/workflows/ci-job-envoy-go.yaml#envoy-go-skips step 3 (Install gotestsum): 380 s + 1.5 × 64 s = 7.93 min, limit 8 min
- named bounded: .github/workflows/ci-job-envoy-go.yaml#envoy-go-skips step 16 (Run ./.github/actions/install-jj): 570 s + 1.5 × 145 s = 13.12 min, limit 14 min
- named bounded: .github/workflows/ci-job-envoy-go.yaml#envoy-go-natslive step 3 (Install gotestsum): 380 s + 1.5 × 11 s = 6.61 min, limit 7 min
- named bounded: .github/workflows/ci-job-envoy-go.yaml#envoy-go-natslive step 9 (Pull test container images): 120 s + 1.5 × 126 s = 5.15 min, limit 6 min
- named bounded: .github/workflows/ci-job-envoy-infra-go.yaml#envoy-infra-go step 3 (Install gotestsum): 380 s + 1.5 × 10 s = 6.58 min, limit 7 min
- named bounded: .github/workflows/ci-job-envoy-infra-go.yaml#envoy-infra-go step 5 (Pull the NATS and Postgres test container images): 120 s + 1.5 × 126 s = 5.15 min, limit 6 min
- named bounded: .github/workflows/ci-job-envoy-infra-go.yaml#envoy-infra-build step 3 (Install gotestsum): 380 s + 1.5 × 12 s = 6.63 min, limit 7 min
- named bounded: .github/workflows/ci-job-envoy-session-stall.yaml#envoy-session-stall step 2 (Run ./.github/actions/setup-bun): 190 s + 1.5 × 51 s = 4.44 min, limit 5 min
- named bounded: .github/workflows/ci-job-envoy-session-stall.yaml#envoy-session-stall step 3 (Run bun install --frozen-lockfile): 2 × (90 + 5) + 10 s = 3.33 min, limit 4 min
- named bounded: .github/workflows/ci-job-envoy-smoke.yaml#envoy-smoke step 3 (Install gotestsum): 380 s + 1.5 × 15 s = 6.71 min, limit 7 min
- named bounded: .github/workflows/ci-job-envoy-smoke.yaml#envoy-smoke step 6 (Pull test container images): 120 s + 1.5 × 214 s = 7.35 min, limit 8 min
- named bounded: .github/workflows/ci-job-envoy-smoke.yaml#envoy-smoke step 11 (Install the Pulumi CLI): 380 s + 1.5 × 65 s = 7.96 min, limit 8 min
- named bounded: .github/workflows/ci-job-envoy-smoke.yaml#envoy-smoke step 12 (Download the docker provider plugin the live tests install): 380 s + 1.5 × 3 s = 6.41 min, limit 7 min
- named bounded: .github/workflows/ci-job-lint.yaml#lint step 23 (Setup Bun): 190 s + 1.5 × 16 s = 3.57 min, limit 4 min
- named bounded: .github/workflows/ci-job-lint.yaml#lint step 24 (Install dependencies): 2 × (90 + 5) + 10 s = 3.33 min, limit 4 min
- named bounded: .github/workflows/ci-job-listener-server-change.yaml#listener-server-change step 3 (Install gotestsum): 380 s + 1.5 × 32 s = 7.13 min, limit 8 min
- named bounded: .github/workflows/ci-job-pi-envoy.yaml#pi-envoy step 2 (Run ./.github/actions/setup-bun): 190 s + 1.5 × 14 s = 3.52 min, limit 4 min
- named bounded: .github/workflows/ci-job-pi-envoy.yaml#pi-envoy step 3 (Run ./.github/actions/install-omp): 190 s + 1.5 × 11 s = 3.44 min, limit 4 min
- named bounded: .github/workflows/ci-job-pi-envoy.yaml#pi-envoy step 4 (Install tmux): 420 s + 1.5 × 118 s = 9.95 min, limit 10 min
- named bounded: .github/workflows/ci-job-pi-envoy.yaml#pi-envoy step 5 (Run bun install --frozen-lockfile): 2 × (90 + 5) + 10 s = 3.33 min, limit 4 min
- named bounded: .github/workflows/ci-job-pi-legion.yaml#pi-legion step 2 (Run ./.github/actions/setup-bun): 190 s + 1.5 × 16 s = 3.57 min, limit 4 min
- named bounded: .github/workflows/ci-job-pi-legion.yaml#pi-legion step 3 (Run ./.github/actions/install-jj): 570 s + 1.5 × 8 s = 9.70 min, limit 10 min
- named bounded: .github/workflows/ci-job-pi-legion.yaml#pi-legion step 4 (Run ./.github/actions/install-omp): 190 s + 1.5 × 10 s = 3.42 min, limit 4 min
- named bounded: .github/workflows/ci-job-pi-legion.yaml#pi-legion step 7 (Run bun install --frozen-lockfile): 2 × (90 + 5) + 10 s = 3.33 min, limit 4 min
- named bounded: .github/workflows/ci-job-pi-legion.yaml#pi-legion-build step 2 (Run ./.github/actions/setup-bun): 190 s + 1.5 × 32 s = 3.97 min, limit 4 min
- named bounded: .github/workflows/ci-job-pi-legion.yaml#pi-legion-build step 3 (Run bun install --frozen-lockfile): 2 × (90 + 5) + 10 s = 3.33 min, limit 4 min
- named bounded: .github/workflows/ci-job-pi-shared.yaml#pi-shared step 2 (Run ./.github/actions/setup-bun): 190 s + 1.5 × 8 s = 3.37 min, limit 4 min
- named bounded: .github/workflows/ci-job-pi-shared.yaml#pi-shared step 3 (Run bun install --frozen-lockfile): 2 × (90 + 5) + 10 s = 3.33 min, limit 4 min
- named bounded: .github/workflows/ci-job-pi-shared.yaml#pi-shared step 5 (Run ./.github/actions/install-jj): 555 s + 1.5 × 23 s = 9.82 min, limit 10 min
- named bounded: .github/workflows/ci-job-plugin-pack.yaml#plugin-pack step 2 (Setup Bun): 190 s + 1.5 × 37 s = 4.09 min, limit 5 min
- named bounded: .github/workflows/ci-job-plugin-pack.yaml#plugin-pack step 3 (Install dependencies): 2 × (90 + 5) + 10 s = 3.33 min, limit 4 min
- named bounded: .github/workflows/ci-job-plugin-pack.yaml#plugin-pack step 5 (Install gotestsum): 380 s + 1.5 × 15 s = 6.71 min, limit 7 min
- named bounded: .github/workflows/ci-job-plugin-pack.yaml#plugin-pack step 7 (Run ./.github/actions/install-omp): 190 s + 1.5 × 33 s = 3.99 min, limit 4 min
- named bounded: .github/workflows/ci-job-plugin-pack.yaml#step-models-chain step 2 (Setup Bun): 190 s + 1.5 × 5 s = 3.29 min, limit 4 min
- named bounded: .github/workflows/ci-job-plugin-pack.yaml#step-models-chain step 3 (Install dependencies): 2 × (90 + 5) + 10 s = 3.33 min, limit 4 min
- named bounded: .github/workflows/ci-job-plugin-pack.yaml#step-models-chain step 6 (Run ./.github/actions/install-jj): 570 s + 1.5 × 36 s = 10.40 min, limit 11 min
- named bounded: .github/workflows/ci-job-plugin-pack.yaml#step-models-chain step 7 (Run ./.github/actions/install-omp): 190 s + 1.5 × 21 s = 3.69 min, limit 4 min
- named bounded: .github/workflows/ci-job-plugin-pack.yaml#step-models-chain step 9 (Pull the NATS test container images): 120 s + 1.5 × 111 s = 4.78 min, limit 5 min
- named bounded: .github/workflows/ci-job-proof-sdk-offline.yaml#proof-sdk-offline step 2 (Run ./.github/actions/setup-bun): 190 s + 1.5 × 28 s = 3.87 min, limit 4 min
- named bounded: .github/workflows/ci-job-proof-sdk-offline.yaml#proof-sdk-offline step 5 (Frozen install behind the proxy, cold): 2 × (90 + 5) + 10 s = 3.33 min, limit 4 min
- named bounded: .github/workflows/ci-job-proof-sdk-offline.yaml#proof-sdk-offline step 6 (Frozen install behind the proxy, warm): 2 × (90 + 5) + 10 s = 3.33 min, limit 4 min
- named bounded: .github/workflows/ci-job-sessions-script.yaml#sessions-script step 2 (Setup Bun): 190 s + 1.5 × 18 s = 3.62 min, limit 4 min
- named bounded: .github/workflows/ci-job-test-fixtures.yaml#test-fixtures step 2 (Run ./.github/actions/setup-bun): 190 s + 1.5 × 4 s = 3.27 min, limit 4 min
- named bounded: .github/workflows/ci-job-test-fixtures.yaml#test-fixtures step 3 (Run bun install --frozen-lockfile): 2 × (90 + 5) + 10 s = 3.33 min, limit 4 min
- named bounded: .github/workflows/ci-job-test.yaml#test step 2 (Setup Bun): 190 s + 1.5 × 12 s = 3.47 min, limit 4 min
- named bounded: .github/workflows/ci-job-test.yaml#test step 3 (Install dependencies): 2 × (90 + 5) + 10 s = 3.33 min, limit 4 min
- named bounded: .github/workflows/ci-job-test.yaml#test step 4 (Run ./.github/actions/install-changie): 380 s + 1.5 × 24 s = 6.93 min, limit 7 min
- named bounded: .github/workflows/ci-job-test.yaml#tooling-checks step 2 (Setup Bun): 190 s + 1.5 × 250 s = 9.42 min, limit 10 min
- named bounded: .github/workflows/ci-job-test.yaml#tooling-checks step 3 (Install dependencies): 2 × (90 + 5) + 10 s = 3.33 min, limit 4 min
- named bounded: .github/workflows/ci-job-test.yaml#tooling-checks step 6 (Run ./.github/actions/install-changie): 380 s + 1.5 × 5 s = 6.46 min, limit 7 min
- named bounded: .github/workflows/ci-job-text-checks.yaml#text-checks step 3 (Install gotestsum): 380 s + 1.5 × 65 s = 7.96 min, limit 8 min
- named bounded: .github/workflows/ci-job-text-checks.yaml#text-checks step 7 (Run ./.github/actions/install-jj): 570 s + 1.5 × 7 s = 9.68 min, limit 10 min
- named bounded: .github/workflows/ci-job-tool-fallback-arm.yaml#tool-fallback-arm step 3 (Run ./.github/actions/setup-bun): 190 s + 1.5 × 6 s = 3.32 min, limit 4 min
- named bounded: .github/workflows/ci-job-tool-fallback-arm.yaml#tool-fallback-arm step 5 (Run ./.github/actions/install-crane): 380 s + 1.5 × 6 s = 6.48 min, limit 7 min
- named bounded: .github/workflows/ci-job-tool-fallback-arm.yaml#tool-fallback-arm step 6 (Run ./.github/actions/install-changie): 380 s + 1.5 × 3 s = 6.41 min, limit 7 min
- named bounded: .github/workflows/ci-job-tool-fallback-arm.yaml#tool-fallback-arm step 7 (Run ./.github/actions/install-gotestsum): 380 s + 1.5 × 64 s = 7.93 min, limit 8 min
- named bounded: .github/workflows/ci-job-tool-fallback-arm.yaml#tool-fallback-arm step 8 (Run ./.github/actions/install-jj): 570 s + 1.5 × 12 s = 9.80 min, limit 10 min
- named bounded: .github/workflows/ci-job-tool-fallback-arm.yaml#tool-fallback-arm step 9 (Run ./.github/actions/install-elan): 380 s + 1.5 × 3 s = 6.41 min, limit 7 min
- named bounded: .github/workflows/ci-job-tool-fallback-arm.yaml#tool-fallback-arm step 14 (Run ./.github/actions/setup-bun): 190 s + 1.5 × 94 s = 5.52 min, limit 6 min
- named bounded: .github/workflows/ci-job-tool-fallback-arm.yaml#tool-fallback-arm step 18 (Run ./.github/actions/install-crane): 380 s + 1.5 × 16 s = 6.73 min, limit 7 min
- named bounded: .github/workflows/ci-job-tool-fallback-arm.yaml#tool-fallback-arm step 21 (Run ./.github/actions/install-changie): 380 s + 1.5 × 9 s = 6.56 min, limit 7 min
- named bounded: .github/workflows/ci-job-tool-fallback-arm.yaml#tool-fallback-arm step 24 (Run ./.github/actions/install-gotestsum): 380 s + 1.5 × 12 s = 6.63 min, limit 7 min
- named bounded: .github/workflows/ci-job-tool-fallback-arm.yaml#tool-fallback-arm step 28 (Run ./.github/actions/install-jj): 570 s + 1.5 × 200 s = 14.50 min, limit 15 min
- named bounded: .github/workflows/ci-job-tool-fallback-arm.yaml#tool-fallback-arm step 32 (Run ./.github/actions/install-elan): 380 s + 1.5 × 64 s = 7.93 min, limit 8 min
- named bounded: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback step 5 (Stage the correct bytes of every row a case serves, before the fault): 190 s (one fetch) + 1.5 × 73 s = 4.99 min, limit 5 min; bounds of 3610 s does not fit below the job's limit less 1 (21 min), and a bound below 2280 s keeps no second attempt: it takes the bound of one fetch's attempts, 190 s, and its fetches try again only within its limit (D15); the job's limit stays 22, since no job's limit rises
- named bounded: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback step 10 (Run ./.github/actions/install-jj): 570 s + 1.5 × 1 s = 9.53 min, limit 10 min
- named bounded: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback step 17 (Run ./base/.github/actions/install-crane): 380 s = 6.33 min, limit 7 min
- named bounded: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback step 19 (Run ./base/.github/actions/install-changie): 380 s = 6.33 min, limit 7 min
- named bounded: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback step 21 (Run ./.github/actions/install-gotestsum): 380 s = 6.33 min, limit 7 min
- named bounded: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback step 23 (Run ./base/.github/actions/install-jj): 570 s = 9.50 min, limit 10 min
- named bounded: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback step 25 (Run ./base/.github/actions/setup-bun): 190 s = 3.17 min, limit 4 min
- named bounded: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback step 28 (Run ./base/.github/actions/install-elan): 380 s = 6.33 min, limit 7 min
- named bounded: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback step 30 (Run ./base/.github/actions/install-uv): 380 s = 6.33 min, limit 7 min
- named bounded: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback step 32 (Run ./.github/actions/install-docker-plugin): 380 s = 6.33 min, limit 7 min
- named bounded: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback step 34 (Run ./base/.github/actions/install-pulumi): 380 s = 6.33 min, limit 7 min
- named bounded: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback step 36 (Run ./.github/actions/install-crane): 380 s + 1.5 × 129 s = 9.56 min, limit 10 min
- named bounded: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback step 37 (Run ./.github/actions/install-changie): 380 s + 1.5 × 9 s = 6.56 min, limit 7 min
- named bounded: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback step 38 (Run ./.github/actions/install-gotestsum): 380 s + 1.5 × 40 s = 7.33 min, limit 8 min
- named bounded: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback step 39 (Run ./.github/actions/install-jj): 570 s + 1.5 × 199 s = 14.47 min, limit 15 min
- named bounded: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback step 40 (Run ./.github/actions/setup-bun): 190 s + 1.5 × 43 s = 4.24 min, limit 5 min
- named bounded: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback step 42 (Run ./.github/actions/install-elan): 380 s + 1.5 × 18 s = 6.78 min, limit 7 min
- named bounded: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback step 43 (Run ./.github/actions/install-uv): 380 s + 1.5 × 7 s = 6.51 min, limit 7 min
- named bounded: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback step 44 (Run ./.github/actions/install-docker-plugin): 380 s + 1.5 × 95 s = 8.71 min, limit 9 min
- named bounded: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback step 45 (Run ./.github/actions/install-pulumi): 380 s + 1.5 × 6 s = 6.48 min, limit 7 min
- named bounded: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback step 46 (Run ./.github/actions/install-helm): 380 s + 1.5 × 52 s = 7.63 min, limit 8 min
- named bounded: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback step 49 (Run ./.github/actions/install-crane): 380 s = 6.33 min, limit 7 min
- named bounded: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback step 52 (Run ./.github/actions/install-crane): 380 s = 6.33 min, limit 7 min
- named bounded: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback step 55 (Run ./.github/actions/install-changie): 380 s = 6.33 min, limit 7 min
- named bounded: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback step 58 (Run ./.github/actions/install-changie): 380 s = 6.33 min, limit 7 min
- named bounded: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback step 62 (Run ./.github/actions/install-jj): 570 s = 9.50 min, limit 10 min
- named bounded: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback step 66 (Run ./.github/actions/setup-bun): 190 s = 3.17 min, limit 4 min
- named bounded: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback step 70 (Run ./.github/actions/setup-bun): 190 s = 3.17 min, limit 4 min
- named bounded: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback step 74 (Run ./.github/actions/install-elan): 380 s = 6.33 min, limit 7 min
- named bounded: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback step 78 (Run ./.github/actions/install-elan): 380 s = 6.33 min, limit 7 min
- named bounded: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback step 81 (Run ./.github/actions/install-uv): 380 s = 6.33 min, limit 7 min
- named bounded: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback step 84 (Run ./.github/actions/install-uv): 380 s = 6.33 min, limit 7 min
- named bounded: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback step 87 (Run ./.github/actions/install-docker-plugin): 380 s = 6.33 min, limit 7 min
- named bounded: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback step 90 (Run ./.github/actions/install-docker-plugin): 380 s = 6.33 min, limit 7 min
- named bounded: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback step 93 (Run ./.github/actions/install-pulumi): 380 s = 6.33 min, limit 7 min
- named bounded: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback step 96 (Run ./.github/actions/install-pulumi): 380 s = 6.33 min, limit 7 min
- named bounded: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback step 99 (Run ./.github/actions/install-helm): 380 s = 6.33 min, limit 7 min
- named bounded: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback step 102 (Run ./.github/actions/install-helm): 380 s = 6.33 min, limit 7 min
- named bounded: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback step 105 (Run ./.github/actions/install-gotestsum): 380 s = 6.33 min, limit 7 min
- named bounded: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback step 108 (Run ./.github/actions/install-gotestsum): 380 s = 6.33 min, limit 7 min
- named bounded: .github/workflows/ci.yaml#changes step 5 (Install the Go packages/daemon/go.mod names): 320 s + 1.5 × 57 s = 6.76 min, limit 7 min
- named bounded: .github/workflows/ci.yaml#changes step 6 (Setup Bun): 190 s + 1.5 × 34 s = 4.02 min, limit 5 min
- named bounded: .github/workflows/ci.yaml#changes step 7 (Install dependencies): 2 × (90 + 5) + 10 s = 3.33 min, limit 4 min
- named bounded: .github/workflows/dispatch-browser-nightly.yaml#re-record step 4 (Run ./.github/actions/setup-bun): 190 s + 1.5 × 3 s = 3.24 min, limit 4 min
- named bounded: .github/workflows/dispatch-browser-nightly.yaml#re-record step 5 (Run bun install --frozen-lockfile): 2 × (105 + 5) + 10 s = 3.83 min, limit 4 min
- named bounded: .github/workflows/dispatch-browser.yaml#dashboard step 2 (Run ./.github/actions/setup-bun): 190 s + 1.5 × 19 s = 3.64 min, limit 4 min
- named bounded: .github/workflows/dispatch-browser.yaml#dashboard step 3 (Run bun install --frozen-lockfile): 2 × (105 + 5) + 10 s = 3.83 min, limit 4 min
- named bounded: .github/workflows/dispatch-browser.yaml#shard step 7 (Run ./.github/actions/setup-bun): 190 s + 1.5 × 58 s = 4.62 min, limit 5 min
- named bounded: .github/workflows/dispatch-browser.yaml#shard step 8 (Run bun install --frozen-lockfile): 2 × (90 + 5) + 10 s = 3.33 min, limit 4 min
- named bounded: .github/workflows/dispatch-browser.yaml#alone step 7 (Run ./.github/actions/setup-bun): 190 s + 1.5 × 112 s = 5.97 min, limit 6 min
- named bounded: .github/workflows/dispatch-browser.yaml#alone step 8 (Run bun install --frozen-lockfile): 2 × (90 + 5) + 10 s = 3.33 min, limit 4 min
- named bounded: .github/workflows/dispatch-browser.yaml#multiprocess step 4 (Run ./.github/actions/setup-bun): 190 s + 1.5 × 10 s = 3.42 min, limit 4 min
- named bounded: .github/workflows/dispatch-browser.yaml#multiprocess step 5 (Run bun install --frozen-lockfile): 2 × (90 + 5) + 10 s = 3.33 min, limit 4 min
- named bounded: .github/workflows/dispatch-browser.yaml#multiprocess step 14 (Pull the multiprocess stack's Postgres image): 120 s + 1.5 × 137 s = 5.42 min, limit 6 min
- named bounded: .github/workflows/dispatch-browser.yaml#embedder step 4 (Run ./.github/actions/setup-bun): 190 s + 1.5 × 29 s = 3.89 min, limit 4 min
- named bounded: .github/workflows/dispatch-browser.yaml#embedder step 5 (Run bun install --frozen-lockfile): 2 × (90 + 5) + 10 s = 3.33 min, limit 4 min
- named bounded: .github/workflows/dispatch-browser.yaml#embedder step 13 (Pull the embedder stack's Postgres image): 120 s + 1.5 × 133 s = 5.33 min, limit 6 min
- named bounded: .github/workflows/dispatch-browser.yaml#visual step 4 (Run ./.github/actions/setup-bun): 190 s + 1.5 × 10 s = 3.42 min, limit 4 min
- named bounded: .github/workflows/dispatch-browser.yaml#visual step 5 (Run bun install --frozen-lockfile): 2 × (90 + 5) + 10 s = 3.33 min, limit 4 min
- named bounded: .github/workflows/dispatch-browser.yaml#visual step 11 (Pull the pinned Playwright copy): 120 s + 1.5 × 166 s = 6.15 min, limit 7 min
- named bounded: .github/workflows/dispatch-browser.yaml#visual step 12 (Pull the stack's Postgres image): 120 s + 1.5 × 56 s = 3.40 min, limit 4 min
- named bounded: .github/workflows/dispatch-browser.yaml#merge step 2 (Run ./.github/actions/setup-bun): 190 s + 1.5 × 27 s = 3.84 min, limit 4 min
- named bounded: .github/workflows/dispatch-browser.yaml#merge step 3 (Run bun install --frozen-lockfile): 2 × (90 + 5) + 10 s = 3.33 min, limit 4 min
- named bounded: .github/workflows/dispatch-unit-repeat.yaml#repeat step 2 (Run ./.github/actions/setup-bun): 190 s + 1.5 × 6 s = 3.32 min, limit 4 min
- named bounded: .github/workflows/dispatch-unit-repeat.yaml#repeat step 3 (Run bun install --frozen-lockfile): 2 × (90 + 5) + 10 s = 3.33 min, limit 4 min
- named bounded: .github/workflows/dispatch-unit-repeat.yaml#repeat step 4 (Install zsh): 44 s + 1.5 × 64 s = 2.33 min, limit 3 min
- named bounded: .github/workflows/docs-site.yaml#build step 2 (Run ./.github/actions/setup-bun): 190 s + 1.5 × 31 s = 3.94 min, limit 4 min
- named bounded: .github/workflows/docs-site.yaml#build step 6 (Run bun install --frozen-lockfile): 2 × (90 + 5) + 10 s = 3.33 min, limit 4 min
- named bounded: .github/workflows/e2e.yaml#proof step 2 (Install tmux): 420 s = 7.00 min, limit 7 min
- named bounded: .github/workflows/e2e.yaml#proof step 4 (Run ./.github/actions/setup-bun): 190 s + 1.5 × 6 s = 3.32 min, limit 4 min
- named bounded: .github/workflows/e2e.yaml#proof step 5 (Run bun install --frozen-lockfile): 2 × (90 + 5) + 10 s = 3.33 min, limit 4 min
- named bounded: .github/workflows/e2e.yaml#proof step 6 (Run ./.github/actions/install-jj): 570 s + 1.5 × 6 s = 9.65 min, limit 10 min
- named bounded: .github/workflows/e2e.yaml#proof step 7 (Run ./.github/actions/install-omp): 190 s + 1.5 × 8 s = 3.37 min, limit 4 min
- named bounded: .github/workflows/image-candidate.yaml#listener step 4 (Push the candidate): 120 s + 1.5 × 80 s = 4.00 min, limit 4 min
- named bounded: .github/workflows/release-envoy-infra.yaml#build step 9 (Install the Pulumi CLI): 380 s + 1.5 × 8 s = 6.53 min, limit 7 min
- named bounded: .github/workflows/release-envoy-listener.yaml#build step 2 (Run ./.github/actions/setup-bun): 190 s + 1.5 × 5 s = 3.29 min, limit 4 min
- named bounded: .github/workflows/release-envoy-listener.yaml#build step 3 (Run bun install --frozen-lockfile): 2 × (90 + 5) + 10 s = 3.33 min, limit 4 min
- named bounded: .github/workflows/release-envoy-listener.yaml#docker step 4 (Run ./.github/actions/setup-bun): 190 s + 1.5 × 7 s = 3.34 min, limit 4 min
- named bounded: .github/workflows/release-envoy-listener.yaml#docker step 5 (Run bun install --frozen-lockfile): 2 × (100 + 5) + 10 s = 3.67 min, limit 4 min
- named bounded: .github/workflows/release-envoy-listener.yaml#docker_push step 4 (Push the archive by its digest): 120 s + 1.5 × 59 s = 3.48 min, limit 4 min
- named bounded: .github/workflows/release-envoy-listener.yaml#merge_window_push step 4 (Push the archive by its digest): 120 s + 1.5 × 33 s = 2.83 min, limit 3 min
- named bounded: .github/workflows/release-envoy-listener.yaml#image_index step 3 (Create the image index): 120 s + 1.5 × 20 s = 2.50 min, limit 3 min
- named bounded: .github/workflows/release-envoy-listener.yaml#merge_window_index step 3 (Create the image index): 120 s + 1.5 × 76 s = 3.90 min, limit 4 min
- named bounded: .github/workflows/release-envoy-listener.yaml#release_build step 3 (Run ./.github/actions/install-changie): 380 s + 1.5 × 1 s = 6.36 min, limit 7 min
- named bounded: .github/workflows/release-envoy-listener.yaml#release_publish step 2 (Determine latest): 120 s + 1.5 × 23 s = 2.58 min, limit 3 min
- named bounded: .github/workflows/release.yaml#legion_build step 10 (Run ./.github/actions/install-changie): 380 s + 1.5 × 2 s = 6.38 min, limit 7 min
- named bounded: .github/workflows/release.yaml#pi_envoy_build step 3 (Run ./.github/actions/install-changie): 380 s + 1.5 × 2 s = 6.38 min, limit 7 min
- named bounded: .github/workflows/release.yaml#pi_envoy_build step 6 (Run ./.github/actions/setup-bun): 190 s + 1.5 × 4 s = 3.27 min, limit 4 min
- named bounded: .github/workflows/release.yaml#pi_envoy_build step 7 (Install dependencies): 2 × (90 + 5) + 10 s = 3.33 min, limit 4 min
- named bounded: .github/workflows/release.yaml#pi_legion_build step 3 (Run ./.github/actions/install-changie): 380 s + 1.5 × 3 s = 6.41 min, limit 7 min
- named bounded: .github/workflows/release.yaml#pi_legion_build step 6 (Run ./.github/actions/setup-bun): 190 s + 1.5 × 5 s = 3.29 min, limit 4 min
- named bounded: .github/workflows/release.yaml#pi_legion_build step 7 (Install dependencies): 2 × (90 + 5) + 10 s = 3.33 min, limit 4 min
- named bounded: .github/workflows/release.yaml#claude_envoy_build step 3 (Run ./.github/actions/install-changie): 380 s + 1.5 × 1 s = 6.36 min, limit 7 min
- named bounded: .github/workflows/release.yaml#claude_envoy_build step 6 (Run ./.github/actions/setup-bun): 190 s + 1.5 × 7 s = 3.34 min, limit 4 min
- named bounded: .github/workflows/release.yaml#claude_envoy_build step 7 (Install dependencies): 2 × (90 + 5) + 10 s = 3.33 min, limit 4 min
- named bounded: .github/workflows/release.yaml#worker_image_release step 3 (Tag the worker image with the legion version): 120 s + 1.5 × 21 s = 2.52 min, limit 3 min
- named clamped to the job's limit less 1: .github/workflows/browser-image.yaml#build step 2 (Run ./.github/actions/install-crane): 190 s (one fetch) + 1.5 × 2 s = 3.22 min, limit 2 min (job 3 min)
- named clamped to the job's limit less 1: .github/workflows/ci-job-claude-envoy.yaml#claude-envoy step 3 (Run ./.github/actions/install-claude-code): 1.5 × 512 s = 12.80 min, limit 11 min (job 12 min)
- named clamped to the job's limit less 1: .github/workflows/ci-job-envoy-go-build.yaml#envoy-go-build step 1 (Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1): 1.5 × 639 s = 15.97 min, limit 14 min (job 15 min)
- named clamped to the job's limit less 1: .github/workflows/dispatch-browser.yaml#merge step 4 (Download every leg's blob report): 1.5 × 186 s = 4.65 min, limit 4 min (job 5 min)
- named clamped to the job's limit less 1: .github/workflows/release.yaml#pi_legion_build step 1 (Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1): 1.5 × 415 s = 10.38 min, limit 9 min (job 10 min)
- named clamped to the job's limit less 1: .github/workflows/release.yaml#claude_envoy_build step 1 (Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1): 1.5 × 759 s = 18.98 min, limit 14 min (job 15 min)
- named clamped to the job's limit less 1: .github/workflows/release.yaml#publish step 1 (Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1): 1.5 × 414 s = 10.35 min, limit 9 min (job 10 min)
- named dropped-by-logs: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback step 17 (Run ./base/.github/actions/install-crane): 380 s = 6.33 min, limit 7 min; its log shows a failure in each run of it the API called a success (1722 dropped, 2 whose log is gone)
- named dropped-by-logs: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback step 19 (Run ./base/.github/actions/install-changie): 380 s = 6.33 min, limit 7 min; its log shows a failure in each run of it the API called a success (1722 dropped, 2 whose log is gone)
- named dropped-by-logs: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback step 21 (Run ./.github/actions/install-gotestsum): 380 s = 6.33 min, limit 7 min; its log shows a failure in each run of it the API called a success (1466 dropped, 3 whose log is gone)
- named dropped-by-logs: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback step 23 (Run ./base/.github/actions/install-jj): 570 s = 9.50 min, limit 10 min; its log shows a failure in each run of it the API called a success (1722 dropped, 2 whose log is gone)
- named dropped-by-logs: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback step 25 (Run ./base/.github/actions/setup-bun): 190 s = 3.17 min, limit 4 min; its log shows a failure in each run of it the API called a success (1715 dropped, 2 whose log is gone)
- named dropped-by-logs: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback step 28 (Run ./base/.github/actions/install-elan): 380 s = 6.33 min, limit 7 min; its log shows a failure in each run of it the API called a success (1711 dropped, 2 whose log is gone)
- named dropped-by-logs: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback step 30 (Run ./base/.github/actions/install-uv): 380 s = 6.33 min, limit 7 min; its log shows a failure in each run of it the API called a success (1710 dropped, 1 whose log is gone)
- named dropped-by-logs: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback step 32 (Run ./.github/actions/install-docker-plugin): 380 s = 6.33 min, limit 7 min; its log shows a failure in each run of it the API called a success (1710 dropped, 1 whose log is gone)
- named dropped-by-logs: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback step 34 (Run ./base/.github/actions/install-pulumi): 380 s = 6.33 min, limit 7 min; its log shows a failure in each run of it the API called a success (1707 dropped, 1 whose log is gone)
- named dropped-by-logs: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback step 49 (Run ./.github/actions/install-crane): 380 s = 6.33 min, limit 7 min; its log shows a failure in each run of it the API called a success (1673 dropped, 3 whose log is gone)
- named dropped-by-logs: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback step 52 (Run ./.github/actions/install-crane): 380 s = 6.33 min, limit 7 min; its log shows a failure in each run of it the API called a success (1673 dropped, 1 whose log is gone)
- named dropped-by-logs: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback step 55 (Run ./.github/actions/install-changie): 380 s = 6.33 min, limit 7 min; its log shows a failure in each run of it the API called a success (1673 dropped, 2 whose log is gone)
- named dropped-by-logs: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback step 58 (Run ./.github/actions/install-changie): 380 s = 6.33 min, limit 7 min; its log shows a failure in each run of it the API called a success (1672 dropped, 1 whose log is gone)
- named dropped-by-logs: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback step 62 (Run ./.github/actions/install-jj): 570 s = 9.50 min, limit 10 min; its log shows a failure in each run of it the API called a success (1669 dropped, 1 whose log is gone)
- named dropped-by-logs: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback step 66 (Run ./.github/actions/setup-bun): 190 s = 3.17 min, limit 4 min; its log shows a failure in each run of it the API called a success (1669 dropped, 1 whose log is gone)
- named dropped-by-logs: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback step 70 (Run ./.github/actions/setup-bun): 190 s = 3.17 min, limit 4 min; its log shows a failure in each run of it the API called a success (1665 dropped, 1 whose log is gone)
- named dropped-by-logs: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback step 74 (Run ./.github/actions/install-elan): 380 s = 6.33 min, limit 7 min; its log shows a failure in each run of it the API called a success (1665 dropped, 1 whose log is gone)
- named dropped-by-logs: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback step 78 (Run ./.github/actions/install-elan): 380 s = 6.33 min, limit 7 min; its log shows a failure in each run of it the API called a success (1665 dropped, 1 whose log is gone)
- named dropped-by-logs: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback step 81 (Run ./.github/actions/install-uv): 380 s = 6.33 min, limit 7 min; its log shows a failure in each run of it the API called a success (1665 dropped, 2 whose log is gone)
- named dropped-by-logs: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback step 84 (Run ./.github/actions/install-uv): 380 s = 6.33 min, limit 7 min; its log shows a failure in each run of it the API called a success (1665 dropped, 1 whose log is gone)
- named dropped-by-logs: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback step 87 (Run ./.github/actions/install-docker-plugin): 380 s = 6.33 min, limit 7 min; its log shows a failure in each run of it the API called a success (1664 dropped, 1 whose log is gone)
- named dropped-by-logs: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback step 90 (Run ./.github/actions/install-docker-plugin): 380 s = 6.33 min, limit 7 min; its log shows a failure in each run of it the API called a success (1664 dropped, 1 whose log is gone)
- named dropped-by-logs: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback step 93 (Run ./.github/actions/install-pulumi): 380 s = 6.33 min, limit 7 min; its log shows a failure in each run of it the API called a success (1664 dropped, 2 whose log is gone)
- named dropped-by-logs: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback step 96 (Run ./.github/actions/install-pulumi): 380 s = 6.33 min, limit 7 min; its log shows a failure in each run of it the API called a success (1664 dropped, 1 whose log is gone)
- named dropped-by-logs: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback step 99 (Run ./.github/actions/install-helm): 380 s = 6.33 min, limit 7 min; its log shows a failure in each run of it the API called a success (1664 dropped, 2 whose log is gone)
- named dropped-by-logs: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback step 102 (Run ./.github/actions/install-helm): 380 s = 6.33 min, limit 7 min; its log shows a failure in each run of it the API called a success (1663 dropped, 1 whose log is gone)
- named dropped-by-logs: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback step 105 (Run ./.github/actions/install-gotestsum): 380 s = 6.33 min, limit 7 min; its log shows a failure in each run of it the API called a success (1417 dropped, 2 whose log is gone)
- named dropped-by-logs: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback step 108 (Run ./.github/actions/install-gotestsum): 380 s = 6.33 min, limit 7 min; its log shows a failure in each run of it the API called a success (1416 dropped, 1 whose log is gone)
- named new-step: .github/workflows/e2e.yaml#proof step 2 (Install tmux): 420 s = 7.00 min, limit 7 min; no revision of the reading's runs holds it, through ALIASES either: new in this change
- named shared: .github/workflows/release-envoy-listener.yaml#docker step 1 (Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1), .github/workflows/release-envoy-listener.yaml#merge_window_docker step 1 (Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1): one mapping through a YAML anchor, limit 2 min (1.5 × 32 s)
- named shared: .github/workflows/release-envoy-listener.yaml#docker step 2 (Run docker/setup-buildx-action@f87e5991a6d7451dcb8d9637bfbc97413f497069), .github/workflows/release-envoy-listener.yaml#merge_window_docker step 2 (Run docker/setup-buildx-action@f87e5991a6d7451dcb8d9637bfbc97413f497069): one mapping through a YAML anchor, limit 4 min (1.5 × 157 s)
- named shared: .github/workflows/release-envoy-listener.yaml#docker step 13 (Check this job holds no credential (tripwire)), .github/workflows/release-envoy-listener.yaml#merge_window_docker step 7 (Check this job holds no credential (tripwire)): one mapping through a YAML anchor, limit 2 min (1.5 × 2 s)
- named shared: .github/workflows/release-envoy-listener.yaml#docker_push step 1 (Run actions/download-artifact@3e5f45b2cfb9172054b4087a40e8e0b5a5461e7c), .github/workflows/release-envoy-listener.yaml#merge_window_push step 1 (Run actions/download-artifact@3e5f45b2cfb9172054b4087a40e8e0b5a5461e7c): one mapping through a YAML anchor, limit 2 min (1.5 × 5 s)
- named shared: .github/workflows/release-envoy-listener.yaml#docker_push step 2 (Run actions/download-artifact@3e5f45b2cfb9172054b4087a40e8e0b5a5461e7c), .github/workflows/release-envoy-listener.yaml#merge_window_push step 2 (Run actions/download-artifact@3e5f45b2cfb9172054b4087a40e8e0b5a5461e7c): one mapping through a YAML anchor, limit 2 min (1.5 × 15 s)
- named shared: .github/workflows/release-envoy-listener.yaml#docker_push step 4 (Push the archive by its digest), .github/workflows/release-envoy-listener.yaml#merge_window_push step 4 (Push the archive by its digest): one mapping through a YAML anchor, limit 4 min (120 s + 1.5 × 59 s)
- named shared: .github/workflows/release-envoy-listener.yaml#image_index step 1 (Run actions/download-artifact@3e5f45b2cfb9172054b4087a40e8e0b5a5461e7c), .github/workflows/release-envoy-listener.yaml#merge_window_index step 1 (Run actions/download-artifact@3e5f45b2cfb9172054b4087a40e8e0b5a5461e7c): one mapping through a YAML anchor, limit 5 min (1.5 × 181 s)
- named shared: .github/workflows/release-envoy-listener.yaml#image_index step 3 (Create the image index), .github/workflows/release-envoy-listener.yaml#merge_window_index step 3 (Create the image index): one mapping through a YAML anchor, limit 4 min (120 s + 1.5 × 76 s)

## Unmatched and unresolved records, and steps with no head step

### unmatched (212)

- unmatched: .github/workflows/ci-job-broker-client.yaml#broker-client: run 47234081850 job 144715049130 step 3 'Run ./.github/actions/setup-bun' against its file's step 'Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1' (1 records)
- unmatched: .github/workflows/ci-job-broker-client.yaml#broker-client: run 47234081850 job 144715049130 step 4 'Run bun install --frozen-lockfile' against its file's step 'Run ./.github/actions/setup-bun' (1 records)
- unmatched: .github/workflows/ci-job-broker-client.yaml#broker-client: run 47234081850 job 144715049130 step 6 'Test the broker client' against its file's step 'Typecheck the broker client' (1 records)
- unmatched: .github/workflows/ci-job-broker-client.yaml#broker-client: run 47234081850 job 144715049130 step 5 'Typecheck the broker client' against its file's step 'Run bun install --frozen-lockfile' (1 records)
- unmatched: .github/workflows/ci-job-broker-multiprocess.yaml#broker-multiprocess: run 47230603795 job 144711799278 step 7 'Two-process tests of the secrets broker' against its file's step 'Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1' (1 records)
- unmatched: .github/workflows/ci-job-broker-multiprocess.yaml#broker-multiprocess: run 47230603795 job 144711799278 step 8 'Upload the go test events' against its file's step 'Run actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e' (1 records)
- unmatched: .github/workflows/ci-job-daemon-go.yaml#daemon-go-legs: run 47232847895 job 144711638416 step 5 'Install gotestsum' against its file's step 'Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1' (1 records)
- unmatched: .github/workflows/ci-job-daemon-go.yaml#daemon-go-legs: run 47232847895 job 144711638416 step 7 'Install tmux' against its file's step 'Install gotestsum' (1 records)
- unmatched: .github/workflows/ci-job-daemon-go.yaml#daemon-go-legs: run 47232847895 job 144711638416 step 23 'Report ci-ok when this job decides a merge-group run' against its file's step 'Run ./.github/actions/install-omp' (1 records)
- unmatched: .github/workflows/ci-job-daemon-go.yaml#daemon-go-legs: run 47232847895 job 144711638416 step 8 'Run ./.github/actions/install-jj' against its file's step 'Run actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9' (1 records)
- unmatched: .github/workflows/ci-job-daemon-go.yaml#daemon-go-legs: run 47232847895 job 144711638416 step 9 'Run ./.github/actions/install-omp' against its file's step 'Install tmux' (1 records)
- unmatched: .github/workflows/ci-job-daemon-go.yaml#daemon-go-legs: run 47232847895 job 144711638416 step 10 'Run ./.github/actions/install-uv' against its file's step 'Run ./.github/actions/install-jj' (1 records)
- unmatched: .github/workflows/ci-job-daemon-go.yaml#daemon-go-legs: run 47232847895 job 144711638416 step 6 'Run actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9' against its file's step 'Run actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e' (1 records)
- unmatched: .github/workflows/ci-job-envoy-client.yaml#envoy-client: run 47234410561 job 144715152542 step 11 'Build Envoy client' against its file's step "Typecheck approve-check's session (bunx tsc --noEmit -p ../envoy/scripts/approve)" (1 records)
- unmatched: .github/workflows/ci-job-envoy-client.yaml#envoy-client: run 47234410561 job 144715152542 step 10 'Check the Envoy client suite left no temporary directory behind' against its file's step 'Typecheck Envoy client' (1 records)
- unmatched: .github/workflows/ci-job-envoy-client.yaml#envoy-client: run 47234410561 job 144715152542 step 12 'Keep the bun test reports' against its file's step 'Pre-pull the NATS image the credential tests run' (1 records)
- unmatched: .github/workflows/ci-job-envoy-client.yaml#envoy-client: run 47234410561 job 144715152542 step 13 'Report ci-ok when this job decides a merge-group run' against its file's step 'Test Envoy client' (1 records)
- unmatched: .github/workflows/ci-job-envoy-client.yaml#envoy-client: run 47234410561 job 144715152542 step 9 'Test Envoy client' against its file's step 'Build contracts for Envoy client' (1 records)
- unmatched: .github/workflows/ci-job-envoy-e2e-local.yaml#envoy-e2e-local: run 47233412600 job 144713149076 step 8 'Local end-to-end acceptance' against its file's step 'Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1' (1 records)
- unmatched: .github/workflows/ci-job-envoy-e2e-local.yaml#envoy-e2e-local: run 47233412600 job 144713149076 step 10 'Report ci-ok when this job decides a merge-group run' against its file's step 'Run bun install --frozen-lockfile' (1 records)
- unmatched: .github/workflows/ci-job-envoy-e2e-local.yaml#envoy-e2e-local: run 47233412600 job 144713149076 step 9 'Run actions/upload-artifact@043fb46d1a93c77aae656e7c1c64a875d1fc6a0a' against its file's step 'Run ./.github/actions/setup-bun' (1 records)
- unmatched: .github/workflows/ci-job-envoy-go-race-api.yaml#envoy-go-race-api-legs: run 47233567191 job 144714148834 step 7 "Check the service allows this lane's Dispatch processes" against its file's step "Read the service's settings back" (1 records)
- unmatched: .github/workflows/ci-job-envoy-go-race-api.yaml#envoy-go-race-api-legs: run 47233567191 job 144714148834 step 9 'Race-test the Dispatch API' against its file's step "Check the service allows this lane's Dispatch processes" (1 records)
- unmatched: .github/workflows/ci-job-envoy-go-race-api.yaml#envoy-go-race-api-legs: run 47233567191 job 144714148834 step 6 "Read the service's settings back" against its file's step 'Run actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9' (1 records)
- unmatched: .github/workflows/ci-job-envoy-go-race-api.yaml#envoy-go-race-api-legs: run 47233567191 job 144714148834 step 12 'Report ci-ok when this job decides a merge-group run' against its file's step "Report the service's peak connections" (1 records)
- unmatched: .github/workflows/ci-job-envoy-go-race-api.yaml#envoy-go-race-api-legs: run 47233567191 job 144714148834 step 10 "Report the service's peak connections" against its file's step "Sample the service's connections while the API's tests run" (1 records)
- unmatched: .github/workflows/ci-job-envoy-go-race-api.yaml#envoy-go-race-api-legs: run 47233567191 job 144714148834 step 5 'Run actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9' against its file's step 'Run actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e' (1 records)
- unmatched: .github/workflows/ci-job-envoy-go-race-api.yaml#envoy-go-race-api-legs: run 47233567191 job 144714148834 step 4 'Run actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e' against its file's step 'Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1' (1 records)
- unmatched: .github/workflows/ci-job-envoy-go-race-api.yaml#envoy-go-race-api-legs: run 47233567191 job 144714148834 step 11 'Upload the go test events' against its file's step 'Race-test the Dispatch API' (1 records)
- unmatched: .github/workflows/ci-job-pi-shared.yaml#pi-shared: run 47234081850 job 144715049835 step 3 'Run ./.github/actions/setup-bun' against its file's step 'Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1' (1 records)
- unmatched: .github/workflows/ci-job-pi-shared.yaml#pi-shared: run 47234081850 job 144715049835 step 4 'Run bun install --frozen-lockfile' against its file's step 'Run ./.github/actions/setup-bun' (1 records)
- unmatched: .github/workflows/ci-job-plugin-pack.yaml#step-models-chain: run 47233567191 job 144714146563 step 15 'Fail where the step-models chain did not pass' against its file's step 'Run actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e' (1 records)
- unmatched: .github/workflows/ci-job-plugin-pack.yaml#step-models-chain: run 47233567191 job 144714146563 step 5 'Install dependencies' against its file's step 'Setup Bun' (1 records)
- unmatched: .github/workflows/ci-job-plugin-pack.yaml#step-models-chain: run 47233567191 job 144714146563 step 16 'Run actions/upload-artifact@043fb46d1a93c77aae656e7c1c64a875d1fc6a0a' against its file's step 'Run actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9' (1 records)
- unmatched: .github/workflows/ci-job-plugin-pack.yaml#step-models-chain: run 47233567191 job 144714146563 step 14 'Run the step-models chain on the real harnesses' against its file's step 'Install dependencies' (1 records)
- unmatched: .github/workflows/ci-job-plugin-pack.yaml#step-models-chain: run 47233567191 job 144714146563 step 4 'Setup Bun' against its file's step 'Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1' (1 records)
- unmatched: .github/workflows/ci-job-text-checks.yaml#text-checks: run 47231596232 job 144713355931 step 7 'Check the text packages/daemon pins' against its file's step 'Run actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e' (1 records)
- unmatched: .github/workflows/ci-job-text-checks.yaml#text-checks: run 47231596232 job 144713355931 step 6 'Check the text packages/envoy/infra pins' against its file's step 'Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1' (1 records)
- unmatched: .github/workflows/ci-job-text-checks.yaml#text-checks: run 47231596232 job 144713355931 step 9 "Point origin/main at the commit this run's tree lands onto" against its file's step 'Check the text packages/envoy pins' (1 records)
- unmatched: .github/workflows/ci-job-text-checks.yaml#text-checks: run 47231596232 job 144713355931 step 14 'Report ci-ok when this job decides a merge-group run' against its file's step 'Test the tools module' (1 records)
- unmatched: .github/workflows/ci-job-text-checks.yaml#text-checks: run 47231596232 job 144713355931 step 8 'Run ./.github/actions/install-jj' against its file's step 'Install gotestsum' (1 records)
- unmatched: .github/workflows/ci-job-text-checks.yaml#text-checks: run 47231596232 job 144713355931 step 11 "Test the Dispatch API's source guards (no database)" against its file's step 'Check the text packages/daemon pins' (1 records)
- unmatched: .github/workflows/ci-job-text-checks.yaml#text-checks: run 47231596232 job 144713355931 step 12 "Test the supervise table's two pure pins (no database)" against its file's step 'Run ./.github/actions/install-jj' (1 records)
- unmatched: .github/workflows/ci-job-text-checks.yaml#text-checks: run 47231596232 job 144713355931 step 10 'Test the tools module' against its file's step 'Check the text packages/envoy/infra pins' (1 records)
- unmatched: .github/workflows/ci-job-text-checks.yaml#text-checks: run 47231596232 job 144713355931 step 13 'Upload the go test events' against its file's step "Point origin/main at the commit this run's tree lands onto" (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47231495635 job 144713182225 step 66 'Change the last byte of the installed Bun' against its file's step 'Corrupt the jj copy for its second-source case' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 66 'Change the last byte of the installed Bun' against its file's step 'Run ./.github/actions/install-jj' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 36 'Check all nine installs with nowhere to go failed, and failed in their own time' against its file's step 'Run ./.github/actions/install-docker-plugin' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 48 'Check every tool is the version its row pins' against its file's step 'Run ./.github/actions/install-docker-plugin' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 55 'Corrupt changie for its primary case' against its file's step 'Corrupt crane for its second-source case' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47231495635 job 144713182225 step 55 'Corrupt changie for its primary case' against its file's step 'Read the crane-second-source case' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 58 'Corrupt changie for its second-source case' against its file's step 'Corrupt changie for its primary case' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47231495635 job 144713182225 step 58 'Corrupt changie for its second-source case' against its file's step 'Read the changie-primary case' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 49 'Corrupt crane for its primary case' against its file's step 'Run ./.github/actions/install-pulumi' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 52 'Corrupt crane for its second-source case' against its file's step 'Corrupt crane for its primary case' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47231495635 job 144713182225 step 74 'Corrupt elan for its primary case' against its file's step 'Corrupt nothing at the origin for the bun-primary case' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 74 'Corrupt elan for its primary case' against its file's step 'Run ./.github/actions/setup-bun' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 78 'Corrupt elan for its second-source case' against its file's step 'Run ./.github/actions/install-elan' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47231495635 job 144713182225 step 78 'Corrupt elan for its second-source case' against its file's step 'Take any Bun away, so the second source must serve this case' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 105 'Corrupt gotestsum for its primary case' against its file's step 'Corrupt helm for its second-source case' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 108 'Corrupt gotestsum for its second-source case' against its file's step 'Corrupt gotestsum for its primary case' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47231495635 job 144713182225 step 108 'Corrupt gotestsum for its second-source case' against its file's step 'Run ./.github/actions/install-uv' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 99 'Corrupt helm for its primary case' against its file's step 'Corrupt the Pulumi CLI for its second-source case' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47231495635 job 144713182225 step 99 'Corrupt helm for its primary case' against its file's step 'Run ./.github/actions/install-elan' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 102 'Corrupt helm for its second-source case' against its file's step 'Corrupt helm for its primary case' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47231495635 job 144713182225 step 65 'Corrupt nothing at the origin for the bun-primary case' against its file's step 'Read the changie-second-source case' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 65 'Corrupt nothing at the origin for the bun-primary case' against its file's step "Remove mise's data directory, so its install must reach the faulted host" (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 70 'Corrupt the Bun package for its second-source case' against its file's step 'Run ./.github/actions/setup-bun' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 93 'Corrupt the Pulumi CLI for its primary case' against its file's step 'Corrupt the docker provider plugin for its second-source case' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 96 'Corrupt the Pulumi CLI for its second-source case' against its file's step 'Corrupt the Pulumi CLI for its primary case' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47231495635 job 144713182225 step 96 'Corrupt the Pulumi CLI for its second-source case' against its file's step 'Read the elan-primary case' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 87 'Corrupt the docker provider plugin for its primary case' against its file's step 'Corrupt uv for its second-source case' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47231495635 job 144713182225 step 87 'Corrupt the docker provider plugin for its primary case' against its file's step 'Take elan away for its primary case' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 90 'Corrupt the docker provider plugin for its second-source case' against its file's step 'Corrupt the docker provider plugin for its primary case' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 61 'Corrupt the jj copy for its second-source case' against its file's step 'Corrupt changie for its second-source case' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 81 'Corrupt uv for its primary case' against its file's step 'Corrupt elan for its second-source case' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 84 'Corrupt uv for its second-source case' against its file's step 'Corrupt uv for its primary case' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 111 'Print what every tool answers now' against its file's step 'Corrupt gotestsum for its second-source case' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47231495635 job 144713182225 step 111 'Print what every tool answers now' against its file's step 'Run ./.github/actions/install-uv' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 68 'Read the bun-primary case' against its file's step 'Corrupt nothing at the origin for the bun-primary case' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47231495635 job 144713182225 step 72 'Read the bun-second-source case' against its file's step 'Run ./.github/actions/install-jj' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 72 'Read the bun-second-source case' against its file's step 'Take any Bun away, so the second source must serve this case' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 57 'Read the changie-primary case' against its file's step 'Read the crane-second-source case' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47231495635 job 144713182225 step 57 'Read the changie-primary case' against its file's step 'Run ./.github/actions/install-changie' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 60 'Read the changie-second-source case' against its file's step 'Read the changie-primary case' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 51 'Read the crane-primary case' against its file's step 'Check every tool is the version its row pins' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 54 'Read the crane-second-source case' against its file's step 'Read the crane-primary case' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47231495635 job 144713182225 step 76 'Read the elan-primary case' against its file's step 'Run ./.github/actions/setup-bun' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 76 'Read the elan-primary case' against its file's step 'Take elan away for its primary case' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 80 'Read the elan-second-source case' against its file's step 'Take elan away for its second-source case' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47231495635 job 144713182225 step 107 'Read the gotestsum-primary case' against its file's step 'Corrupt uv for its primary case' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 107 'Read the gotestsum-primary case' against its file's step 'Read the helm-second-source case' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47231495635 job 144713182225 step 110 'Read the gotestsum-second-source case' against its file's step 'Corrupt uv for its second-source case' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 110 'Read the gotestsum-second-source case' against its file's step 'Read the gotestsum-primary case' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 101 'Read the helm-primary case' against its file's step 'Read the pulumi-cli-second-source case' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 104 'Read the helm-second-source case' against its file's step 'Read the helm-primary case' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 64 'Read the jj-second-source case' against its file's step 'Corrupt the jj copy for its second-source case' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47231495635 job 144713182225 step 64 'Read the jj-second-source case' against its file's step 'Run ./.github/actions/install-changie' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 95 'Read the pulumi-cli-primary case' against its file's step 'Read the pulumi-docker-second-source case' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47231495635 job 144713182225 step 95 'Read the pulumi-cli-primary case' against its file's step 'Run ./.github/actions/install-elan' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47231495635 job 144713182225 step 98 'Read the pulumi-cli-second-source case' against its file's step 'Corrupt elan for its second-source case' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 98 'Read the pulumi-cli-second-source case' against its file's step 'Read the pulumi-cli-primary case' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 89 'Read the pulumi-docker-primary case' against its file's step 'Read the uv-second-source case' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 92 'Read the pulumi-docker-second-source case' against its file's step 'Read the pulumi-docker-primary case' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 83 'Read the uv-primary case' against its file's step 'Read the elan-second-source case' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47231495635 job 144713182225 step 86 'Read the uv-second-source case' against its file's step 'Read the bun-second-source case' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 86 'Read the uv-second-source case' against its file's step 'Read the uv-primary case' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47231495635 job 144713182225 step 112 'Read what the stand-in curl measured of every fetch' against its file's step 'Read the uv-second-source case' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 112 'Read what the stand-in curl measured of every fetch' against its file's step 'Run ./.github/actions/install-gotestsum' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 62 "Remove mise's data directory, so its install must reach the faulted host" against its file's step 'Run ./.github/actions/install-changie' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47231495635 job 144713182225 step 115 'Report ci-ok when this job decides a merge-group run' against its file's step 'Read the pulumi-docker-primary case' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 115 'Report ci-ok when this job decides a merge-group run' against its file's step 'Read what the stand-in curl measured of every fetch' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47231495635 job 144713182225 step 113 'Report what this job ran on' against its file's step 'Corrupt the docker provider plugin for its primary case' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 113 'Report what this job ran on' against its file's step 'Read the gotestsum-second-source case' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47231495635 job 144713182225 step 56 'Run ./.github/actions/install-changie' against its file's step 'Corrupt changie for its primary case' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47231495635 job 144713182225 step 59 'Run ./.github/actions/install-changie' against its file's step 'Corrupt changie for its second-source case' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 56 'Run ./.github/actions/install-changie' against its file's step 'Run ./.github/actions/install-crane' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 38 'Run ./.github/actions/install-changie' against its file's step 'Run ./base/.github/actions/install-pulumi' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 37 'Run ./.github/actions/install-crane' against its file's step 'Mark when the install with nowhere to go for the Pulumi CLI began' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 50 'Run ./.github/actions/install-crane' against its file's step 'Run ./.github/actions/install-helm' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 88 'Run ./.github/actions/install-docker-plugin' against its file's step 'Run ./.github/actions/install-uv' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 45 'Run ./.github/actions/install-docker-plugin' against its file's step 'Take elan away, so the faulted install must read the copy' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47231495635 job 144713182225 step 75 'Run ./.github/actions/install-elan' against its file's step 'Change the last byte of the installed Bun' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47231495635 job 144713182225 step 79 'Run ./.github/actions/install-elan' against its file's step 'Corrupt the Bun package for its second-source case' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 75 'Run ./.github/actions/install-elan' against its file's step 'Read the bun-second-source case' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 79 'Run ./.github/actions/install-elan' against its file's step 'Read the elan-primary case' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 43 'Run ./.github/actions/install-elan' against its file's step 'Run ./.github/actions/install-jj' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 39 'Run ./.github/actions/install-gotestsum' against its file's step 'Check all nine installs with nowhere to go failed, and failed in their own time' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47231495635 job 144713182225 step 106 'Run ./.github/actions/install-gotestsum' against its file's step 'Read the elan-second-source case' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47231495635 job 144713182225 step 109 'Run ./.github/actions/install-gotestsum' against its file's step 'Read the uv-primary case' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 106 'Run ./.github/actions/install-gotestsum' against its file's step 'Run ./.github/actions/install-helm' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 100 'Run ./.github/actions/install-helm' against its file's step 'Run ./.github/actions/install-pulumi' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 47 'Run ./.github/actions/install-helm' against its file's step 'Run ./.github/actions/install-uv' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 63 'Run ./.github/actions/install-jj' against its file's step 'Read the changie-second-source case' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 40 'Run ./.github/actions/install-jj' against its file's step 'Run ./.github/actions/install-crane' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47231495635 job 144713182225 step 94 'Run ./.github/actions/install-pulumi' against its file's step 'Corrupt elan for its primary case' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 94 'Run ./.github/actions/install-pulumi' against its file's step 'Run ./.github/actions/install-docker-plugin' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 46 'Run ./.github/actions/install-pulumi' against its file's step 'Run ./.github/actions/install-elan' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47231495635 job 144713182225 step 97 'Run ./.github/actions/install-pulumi' against its file's step 'Take elan away for its second-source case' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 82 'Run ./.github/actions/install-uv' against its file's step 'Run ./.github/actions/install-elan' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 44 'Run ./.github/actions/install-uv' against its file's step 'Run ./.github/actions/setup-bun' (2 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 71 'Run ./.github/actions/setup-bun' against its file's step 'Read the bun-primary case' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 67 'Run ./.github/actions/setup-bun' against its file's step 'Read the jj-second-source case' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47231495635 job 144713182225 step 67 'Run ./.github/actions/setup-bun' against its file's step "Remove mise's data directory, so its install must reach the faulted host" (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 41 'Run ./.github/actions/setup-bun' against its file's step 'Run ./.github/actions/install-changie' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 35 'Run ./base/.github/actions/install-pulumi' against its file's step 'Mark when the install with nowhere to go for the docker provider plugin began' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 114 'Stop routing this job through the fault' against its file's step 'Print what every tool answers now' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47231495635 job 144713182225 step 114 'Stop routing this job through the fault' against its file's step 'Run ./.github/actions/install-docker-plugin' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 69 'Take any Bun away, so the second source must serve this case' against its file's step 'Change the last byte of the installed Bun' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 73 'Take elan away for its primary case' against its file's step 'Corrupt the Bun package for its second-source case' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47231495635 job 144713182225 step 73 'Take elan away for its primary case' against its file's step 'Read the jj-second-source case' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 77 'Take elan away for its second-source case' against its file's step 'Corrupt elan for its primary case' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47231495635 job 144713182225 step 77 'Take elan away for its second-source case' against its file's step 'Read the bun-primary case' (1 records)
- unmatched: .github/workflows/ci-job-tool-fallback.yaml#tool-fallback: run 47232847895 job 144716455257 step 42 'Take elan away, so the faulted install must read the copy' against its file's step 'Run ./.github/actions/install-gotestsum' (1 records)
- unmatched: .github/workflows/ci.yaml#changes: run 47235860958 job 144714666411 step 11 'Compute every filter from what each job reads' against its file's step 'Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1' (1 records)
- unmatched: .github/workflows/ci.yaml#changes: run 47235860958 job 144714666411 step 6 'Install the Go packages/daemon/go.mod names' against its file's step 'Read whether this run selects every job' (1 records)
- unmatched: .github/workflows/ci.yaml#changes: run 47235084727 job 144711941886 step 6 'Install the Go packages/daemon/go.mod names' against its file's step "Read whether this run's ref is exactly refs/heads/main" (1 records)
- unmatched: .github/workflows/ci.yaml#changes: run 47235860958 job 144714666411 step 12 'Keep the filters this run computed' against its file's step 'Install the Go packages/daemon/go.mod names' (1 records)
- unmatched: .github/workflows/ci.yaml#changes: run 47235860958 job 144714666411 step 5 'Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1' against its file's step "Read whether this run's ref is exactly refs/heads/main" (1 records)
- unmatched: .github/workflows/ci.yaml#changes: run 47235084727 job 144711941886 step 7 'Setup Bun' against its file's step 'Read whether this run selects every job' (1 records)
- unmatched: .github/workflows/ci.yaml#ci-ok: run 47224675864 job 144713030745 step 7 'Hold a failing verdict until this group is the front of the queue' against its file's step 'Refuse a re-run attempt of a merge-group run' (1 records)
- unmatched: .github/workflows/ci.yaml#ci-ok: run 47225502052 job 144715191174 step 6 'Judge every job of this run' against its file's step 'Refuse a draft pull request' (2 records)
- unmatched: .github/workflows/ci.yaml#ci-ok: run 47225502052 job 144715191174 step 5 "Read ci-ok's classes off each job's condition" against its file's step 'Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1' (2 records)
- unmatched: .github/workflows/ci.yaml#ci-ok: run 47224675864 job 144713030745 step 8 "Set every other ci-ok on this head to this job's conclusion" against its file's step "Read ci-ok's classes off each job's condition" (1 records)
- unmatched: .github/workflows/ci.yaml#ci-ok: run 47225502052 job 144715191174 step 8 "Set every other ci-ok on this head to this job's conclusion" against its file's step 'Refuse a re-run attempt of a merge-group run' (1 records)
- unmatched: .github/workflows/ci.yaml#priority-conflicts: run 47232448019 job 144715064722 step 3 'Check this change against every approved or queued priority pull request' against its file's step 'Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1' (1 records)
- unmatched: .github/workflows/ci.yaml#priority-conflicts: run 47232448019 job 144715064722 step 4 'Report ci-ok when this job decides a merge-group run' against its file's step 'Check this change against every approved or queued priority pull request' (1 records)
- unmatched: .github/workflows/codeql.yaml#analyze: run 46707558202 job 142857796954 step 5 'Extract the Go code for CodeQL' against its file's step 'Build the Go modules for CodeQL' (176 records)
- unmatched: .github/workflows/dispatch-browser.yaml#alone: run 47228382423 job 144711839555 step 15 'Browser-test dispatch dashboard (webkit-alone)' against its file's step 'Place the binaries of the attempt that completed' (1 records)
- unmatched: .github/workflows/dispatch-browser.yaml#alone: run 47228382423 job 144711839555 step 14 "Read the lanes' PostgreSQL and time its provider" against its file's step 'Download the binaries again, after a first attempt that did not complete' (1 records)
- unmatched: .github/workflows/dispatch-browser.yaml#alone: run 47228382423 job 144711839555 step 8 'Run ./.github/actions/setup-bun' against its file's step 'Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1' (1 records)
- unmatched: .github/workflows/dispatch-browser.yaml#alone: run 47228382423 job 144711839555 step 16 'Run actions/upload-artifact@043fb46d1a93c77aae656e7c1c64a875d1fc6a0a' against its file's step 'Make the downloaded binaries executable' (1 records)
- unmatched: .github/workflows/dispatch-browser.yaml#alone: run 47230824027 job 144713402547 step 19 'Run actions/upload-artifact@043fb46d1a93c77aae656e7c1c64a875d1fc6a0a' against its file's step 'Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1' (1 records)
- unmatched: .github/workflows/dispatch-browser.yaml#alone: run 47228382423 job 144711839555 step 9 'Run bun install --frozen-lockfile' against its file's step 'Run actions/download-artifact@3e5f45b2cfb9172054b4087a40e8e0b5a5461e7c' (1 records)
- unmatched: .github/workflows/dispatch-browser.yaml#shard: run 47227787334 job 144711389615 step 17 'Browser-test dispatch dashboard (shard 1 of 6)' against its file's step 'Run actions/download-artifact@3e5f45b2cfb9172054b4087a40e8e0b5a5461e7c' (1 records)
- unmatched: .github/workflows/dispatch-browser.yaml#shard: run 47227787334 job 144711389631 step 17 'Browser-test dispatch dashboard (shard 3 of 6)' against its file's step 'Run actions/download-artifact@3e5f45b2cfb9172054b4087a40e8e0b5a5461e7c' (1 records)
- unmatched: .github/workflows/dispatch-browser.yaml#shard: run 47229818986 job 144715194180 step 17 'Browser-test dispatch dashboard (shard 5 of 6)' against its file's step 'Download the dashboard again, after a first attempt that did not complete' (1 records)
- unmatched: .github/workflows/dispatch-browser.yaml#shard: run 47229818986 job 144715194180 step 18 'Check that no write grew the file store' against its file's step 'Place the dashboard of the attempt that completed' (1 records)
- unmatched: .github/workflows/dispatch-browser.yaml#shard: run 47229818986 job 144715194180 step 5 'Download the binaries again, after a first attempt that did not complete' against its file's step 'Run actions/download-artifact@3e5f45b2cfb9172054b4087a40e8e0b5a5461e7c' (1 records)
- unmatched: .github/workflows/dispatch-browser.yaml#shard: run 47227787334 job 144711389631 step 12 'Download the dashboard again, after a first attempt that did not complete' against its file's step 'Place the binaries of the attempt that completed' (1 records)
- unmatched: .github/workflows/dispatch-browser.yaml#shard: run 47229818986 job 144715194180 step 7 'Make the downloaded binaries executable' against its file's step 'Place the binaries of the attempt that completed' (1 records)
- unmatched: .github/workflows/dispatch-browser.yaml#shard: run 47229818986 job 144715194180 step 6 'Place the binaries of the attempt that completed' against its file's step 'Download the binaries again, after a first attempt that did not complete' (1 records)
- unmatched: .github/workflows/dispatch-browser.yaml#shard: run 47227787334 job 144711389631 step 13 'Place the dashboard of the attempt that completed' against its file's step 'Make the downloaded binaries executable' (1 records)
- unmatched: .github/workflows/dispatch-browser.yaml#shard: run 47227787334 job 144711389657 step 13 'Place the dashboard of the attempt that completed' against its file's step 'Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1' (1 records)
- unmatched: .github/workflows/dispatch-browser.yaml#shard: run 47227787334 job 144711389631 step 14 "Read the lanes' PostgreSQL and time its provider" against its file's step 'Run ./.github/actions/setup-bun' (1 records)
- unmatched: .github/workflows/dispatch-browser.yaml#shard: run 47227787334 job 144711389657 step 14 "Read the lanes' PostgreSQL and time its provider" against its file's step 'Run actions/download-artifact@3e5f45b2cfb9172054b4087a40e8e0b5a5461e7c' (1 records)
- unmatched: .github/workflows/dispatch-browser.yaml#shard: run 47229818986 job 144715194180 step 14 "Read the lanes' PostgreSQL and time its provider" against its file's step 'Run bun install --frozen-lockfile' (1 records)
- unmatched: .github/workflows/dispatch-browser.yaml#shard: run 47229818986 job 144715194180 step 8 'Run ./.github/actions/setup-bun' against its file's step 'Make the downloaded binaries executable' (1 records)
- unmatched: .github/workflows/dispatch-browser.yaml#shard: run 47227787334 job 144711389631 step 8 'Run ./.github/actions/setup-bun' against its file's step 'Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1' (1 records)
- unmatched: .github/workflows/dispatch-browser.yaml#shard: run 47227787334 job 144711389631 step 11 'Run actions/download-artifact@3e5f45b2cfb9172054b4087a40e8e0b5a5461e7c' against its file's step 'Download the binaries again, after a first attempt that did not complete' (1 records)
- unmatched: .github/workflows/dispatch-browser.yaml#shard: run 47229818986 job 144715194180 step 4 'Run actions/download-artifact@3e5f45b2cfb9172054b4087a40e8e0b5a5461e7c' against its file's step 'Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1' (1 records)
- unmatched: .github/workflows/dispatch-browser.yaml#shard: run 47229818986 job 144715194180 step 22 'Run actions/upload-artifact@043fb46d1a93c77aae656e7c1c64a875d1fc6a0a' against its file's step 'Browser-test dispatch dashboard (shard ${{ matrix.shard }} of ${{ strategy.job-total }})' (1 records)
- unmatched: .github/workflows/dispatch-browser.yaml#shard: run 47227787334 job 144711389615 step 19 'Run actions/upload-artifact@043fb46d1a93c77aae656e7c1c64a875d1fc6a0a' against its file's step 'Download the binaries again, after a first attempt that did not complete' (1 records)
- unmatched: .github/workflows/dispatch-browser.yaml#shard: run 47227787334 job 144711389615 step 21 'Run actions/upload-artifact@043fb46d1a93c77aae656e7c1c64a875d1fc6a0a' against its file's step 'Make the downloaded binaries executable' (2 records)
- unmatched: .github/workflows/dispatch-browser.yaml#shard: run 47229818986 job 144715194180 step 19 'Run actions/upload-artifact@043fb46d1a93c77aae656e7c1c64a875d1fc6a0a' against its file's step "Read the lanes' PostgreSQL and time its provider" (1 records)
- unmatched: .github/workflows/dispatch-browser.yaml#shard: run 47229818986 job 144715194180 step 21 'Run actions/upload-artifact@043fb46d1a93c77aae656e7c1c64a875d1fc6a0a' against its file's step 'Wait for the S3-compatible server' (1 records)
- unmatched: .github/workflows/dispatch-browser.yaml#shard: run 47229818986 job 144715194180 step 9 'Run bun install --frozen-lockfile' against its file's step 'Run ./.github/actions/setup-bun' (1 records)
- unmatched: .github/workflows/dispatch-browser.yaml#shard: run 47227787334 job 144711389631 step 9 'Run bun install --frozen-lockfile' against its file's step 'Run actions/download-artifact@3e5f45b2cfb9172054b4087a40e8e0b5a5461e7c' (1 records)
- unmatched: .github/workflows/dispatch-browser.yaml#shard: run 47229818986 job 144715194180 step 15 'Start an S3-compatible server for uploaded files' against its file's step 'Build contracts for dispatch e2e' (1 records)
- unmatched: .github/workflows/dispatch-browser.yaml#shard: run 47227787334 job 144711389657 step 15 'Start an S3-compatible server for uploaded files' against its file's step 'Download the binaries again, after a first attempt that did not complete' (1 records)
- unmatched: .github/workflows/dispatch-browser.yaml#shard: run 47227787334 job 144711389631 step 15 'Start an S3-compatible server for uploaded files' against its file's step 'Run bun install --frozen-lockfile' (1 records)
- unmatched: .github/workflows/dispatch-browser.yaml#shard: run 47227787334 job 144711389631 step 16 'Wait for the S3-compatible server' against its file's step 'Build contracts for dispatch e2e' (1 records)
- unmatched: .github/workflows/dispatch-browser.yaml#shard: run 47227787334 job 144711389657 step 16 'Wait for the S3-compatible server' against its file's step 'Place the binaries of the attempt that completed' (1 records)
- unmatched: .github/workflows/dispatch-browser.yaml#shard: run 47227787334 job 144711389615 step 16 'Wait for the S3-compatible server' against its file's step 'Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1' (1 records)
- unmatched: .github/workflows/dispatch-browser.yaml#shard: run 47229818986 job 144715194180 step 16 'Wait for the S3-compatible server' against its file's step 'Run actions/download-artifact@3e5f45b2cfb9172054b4087a40e8e0b5a5461e7c' (1 records)
- unmatched: .github/workflows/dispatch-browser.yaml#shard: run 47227787334 job 144711389615 step 20 'What the run left behind' against its file's step 'Place the binaries of the attempt that completed' (1 records)
- unmatched: .github/workflows/dispatch-browser.yaml#shard: run 47229818986 job 144715194180 step 20 'What the run left behind' against its file's step 'Start an S3-compatible server for uploaded files' (1 records)
- unmatched: .github/workflows/workflow-files.yaml#workflow-files: run 47235927651 job 144714900822 step 3 'Check every workflow file GitHub can read and its size' against its file's step 'Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1' (1 records)
- unmatched: .github/workflows/workflow-files.yaml#workflow-files: run 46617067222 job 142536831964 step 5 'Check every workflow file with actionlint' against no step of its file (45 records)
- unmatched: .github/workflows/workflow-files.yaml#workflow-files: run 47235927651 job 144714900822 step 5 'Check every workflow file with actionlint' against its file's step 'Check no job a pull request can change names a stored secret' (1 records)
- unmatched: .github/workflows/workflow-files.yaml#workflow-files: run 47235927651 job 144714900822 step 4 'Check no job a pull request can change names a stored secret' against its file's step 'Check every workflow file GitHub can read and its size' (1 records)
- unmatched: .github/workflows/workflow-files.yaml#workflow-files: run 46617067222 job 142536831964 step 4 'Check no job a pull request can change names a stored secret' against its file's step 'Check every workflow file with actionlint' (45 records)

### unresolved (42)

- unresolved: ci.yaml: run 47105859696 job 144257768174 'browser-image / build (linux/amd64)': no one job of the files of the run's revision renders this name (7 jobs)
- unresolved: ci.yaml: run 47066911705 job 144118319838 'daemon-go / daemon-go (leg 1)': no one job of the files of the run's revision renders this name (11 jobs)
- unresolved: ci.yaml: run 47066911705 job 144118319926 'daemon-go / daemon-go (leg 2)': no one job of the files of the run's revision renders this name (11 jobs)
- unresolved: ci.yaml: run 47066911705 job 144118320092 'daemon-go / daemon-go (leg 3)': no one job of the files of the run's revision renders this name (11 jobs)
- unresolved: ci.yaml: run 47066911705 job 144118320139 'daemon-go / daemon-go-race (daemon 1)': no one job of the files of the run's revision renders this name (7 jobs)
- unresolved: ci.yaml: run 47066911705 job 144118320100 'daemon-go / daemon-go-race (daemon 2)': no one job of the files of the run's revision renders this name (7 jobs)
- unresolved: ci.yaml: run 47066911705 job 144118320344 'daemon-go / daemon-go-race (daemon 3)': no one job of the files of the run's revision renders this name (6 jobs)
- unresolved: ci.yaml: run 46069549384 job 140743504739 'daemon-go / daemon-go-race (leg 1)': no one job of the files of the run's revision renders this name (4 jobs)
- unresolved: ci.yaml: run 46069549384 job 140743504746 'daemon-go / daemon-go-race (leg 2)': no one job of the files of the run's revision renders this name (4 jobs)
- unresolved: ci.yaml: run 46069549384 job 140743504681 'daemon-go / daemon-go-race (leg 3)': no one job of the files of the run's revision renders this name (4 jobs)
- unresolved: ci.yaml: run 46069549384 job 140743504741 'daemon-go / daemon-go-race (leg 4)': no one job of the files of the run's revision renders this name (4 jobs)
- unresolved: ci.yaml: run 47066911705 job 144118322503 'envoy-go / envoy-go (leg 1)': no one job of the files of the run's revision renders this name (7 jobs)
- unresolved: ci.yaml: run 47066911705 job 144118322380 'envoy-go / envoy-go (leg 2)': no one job of the files of the run's revision renders this name (7 jobs)
- unresolved: ci.yaml: run 47066911705 job 144118322975 'envoy-go / envoy-go (leg 3)': no one job of the files of the run's revision renders this name (7 jobs)
- unresolved: ci.yaml: run 47066911705 job 144118322571 'envoy-go / envoy-go (leg 4)': no one job of the files of the run's revision renders this name (9 jobs)
- unresolved: ci.yaml: run 47066911705 job 144118322671 'envoy-go / envoy-go (leg 5)': no one job of the files of the run's revision renders this name (7 jobs)
- unresolved: ci.yaml: run 46069549384 job 140743504822 'envoy-go-race / envoy-go-race (leg 1)': no one job of the files of the run's revision renders this name (4 jobs)
- unresolved: ci.yaml: run 46069549384 job 140743504820 'envoy-go-race / envoy-go-race (leg 2)': no one job of the files of the run's revision renders this name (4 jobs)
- unresolved: ci.yaml: run 46069549384 job 140743504815 'envoy-go-race / envoy-go-race (leg 3)': no one job of the files of the run's revision renders this name (4 jobs)
- unresolved: ci.yaml: run 46069549384 job 140743504833 'envoy-go-race / envoy-go-race (leg 4)': no one job of the files of the run's revision renders this name (4 jobs)
- unresolved: ci.yaml: run 46069549384 job 140743504836 'envoy-go-race / envoy-go-race (leg 5)': no one job of the files of the run's revision renders this name (4 jobs)
- unresolved: ci.yaml: run 46069549384 job 140743504842 'envoy-go-race / envoy-go-race (leg 6)': no one job of the files of the run's revision renders this name (2 jobs)
- unresolved: ci.yaml: run 47066911705 job 144118323062 'envoy-go-race / envoy-go-race (listener 1)': no one job of the files of the run's revision renders this name (3 jobs)
- unresolved: ci.yaml: run 47066911705 job 144118322810 'envoy-go-race / envoy-go-race (listener 2)': no one job of the files of the run's revision renders this name (3 jobs)
- unresolved: ci.yaml: run 47066911705 job 144118323020 'envoy-go-race / envoy-go-race (packages 1)': no one job of the files of the run's revision renders this name (3 jobs)
- unresolved: ci.yaml: run 47066911705 job 144118322932 'envoy-go-race / envoy-go-race (packages 2)': no one job of the files of the run's revision renders this name (3 jobs)
- unresolved: ci.yaml: run 47066911705 job 144118325174 'envoy-go-race / envoy-go-race (store 1)': no one job of the files of the run's revision renders this name (3 jobs)
- unresolved: ci.yaml: run 47066911705 job 144118323566 'envoy-go-race / envoy-go-race (store 2)': no one job of the files of the run's revision renders this name (3 jobs)
- unresolved: ci.yaml: run 47066911705 job 144118325056 'envoy-go-race-api / envoy-go-race-api (leg 1)': no one job of the files of the run's revision renders this name (8 jobs)
- unresolved: ci.yaml: run 47066911705 job 144118324057 'envoy-go-race-api / envoy-go-race-api (leg 2)': no one job of the files of the run's revision renders this name (7 jobs)
- unresolved: ci.yaml: run 47066911705 job 144118324185 'envoy-go-race-api / envoy-go-race-api (leg 3)': no one job of the files of the run's revision renders this name (7 jobs)
- unresolved: ci.yaml: run 47066911705 job 144118323638 'envoy-go-race-docs / envoy-go-race-docs (leg 1)': no one job of the files of the run's revision renders this name (7 jobs)
- unresolved: ci.yaml: run 47066911705 job 144118323670 'envoy-go-race-docs / envoy-go-race-docs (leg 2)': no one job of the files of the run's revision renders this name (7 jobs)
- unresolved: ci.yaml: run 47066911705 job 144118324056 'envoy-go-race-docs / envoy-go-race-docs (leg 3)': no one job of the files of the run's revision renders this name (7 jobs)
- unresolved: ci.yaml: run 47141234115 job 144395566375 'formal-models / formal-models (airlock)': no one job of the files of the run's revision renders this name (51 jobs)
- unresolved: ci.yaml: run 47072034544 job 144138287381 'formal-models / formal-models (dispatch-fence)': no one job of the files of the run's revision renders this name (11 jobs)
- unresolved: ci.yaml: run 47141234115 job 144395566366 'formal-models / formal-models (fixture)': no one job of the files of the run's revision renders this name (63 jobs)
- unresolved: ci.yaml: run 47105859696 job 144257735231 'pgvector-textsearch-image / build (linux/amd64)': no one job of the files of the run's revision renders this name (7 jobs)
- unresolved: ci.yaml: run 47105859696 job 144257735271 'pgvector-textsearch-image / build (linux/arm64)': no one job of the files of the run's revision renders this name (7 jobs)
- unresolved: codeql.yaml: run 46459339655 job 141990953706 'Analyze': no one job of the files of the run's revision renders this name (1 jobs)
- unresolved: large-pr-label.yaml: run 46172412808 job 141063553009 'label': no one job of the files of the run's revision renders this name (50 jobs)
- unresolved: private-names.yaml: run 46728936738 job 142934612936 'private-names': no one job of the files of the run's revision renders this name (911 jobs)

### no head step (57)

- no head step: .github/workflows/ci-job-dispatch-two-builds.yaml::dispatch-two-builds::id:contract-releases::1: 8 successful runs, the longest run 47316230031 job 144995302827 step 21 (27 s); its job's steps with none: Check out again, after a first attempt that did not complete
- no head step: .github/workflows/ci-job-dispatch-two-builds.yaml::dispatch-two-builds::id:contract-tests::1: 18 successful runs, the longest run 47016107321 job 143951029630 step 21 (382 s); its job's steps with none: Check out again, after a first attempt that did not complete
- no head step: .github/workflows/ci-job-dispatch-two-builds.yaml::dispatch-two-builds::id:dispatch-earlier-dependency::1: 17 successful runs, the longest run 46842125858 job 143328314219 step 19 (1 s); its job's steps with none: Check out again, after a first attempt that did not complete
- no head step: .github/workflows/ci-job-dispatch-two-builds.yaml::dispatch-two-builds::id:earlier-dependency::1: 17 successful runs, the longest run 47257571274 job 144803078239 step 18 (1 s); its job's steps with none: Check out again, after a first attempt that did not complete
- no head step: .github/workflows/ci-job-dispatch-two-builds.yaml::dispatch-two-builds::id:going-release::1: 85 successful runs, the longest run 46141957625 job 140970210544 step 17 (1 s); its job's steps with none: Check out again, after a first attempt that did not complete
- no head step: .github/workflows/ci-job-dispatch-two-builds.yaml::dispatch-two-builds::id:tagged-tests::1: 7 successful runs, the longest run 47066911705 job 144118323711 step 21 (1 s); its job's steps with none: Check out again, after a first attempt that did not complete
- no head step: .github/workflows/ci-job-dispatch-two-builds.yaml::dispatch-two-builds::id:two-build-tests::1: 2 successful runs, the longest run 46078742404 job 140772733997 step 19 (307 s); its job's steps with none: Check out again, after a first attempt that did not complete
- no head step: .github/workflows/ci-job-dispatch-two-builds.yaml::dispatch-two-builds::run:commit=$(git rev-parse HEAD) go build -ldflags "-X main.buildCommit=$commit" -o ./dispatch-e2e ./cmd/dispatch::1: 1 successful runs, the longest run 46431351526 job 141896527498 step 21 (3 s); its job's steps with none: Check out again, after a first attempt that did not complete
- no head step: .github/workflows/ci-job-dispatch-two-builds.yaml::dispatch-two-builds::run:export DISPATCH_E2E_PG_IMAGE=ghcr.io/cybermonklabs/legion/ci@sha256:201dd93a859d22cc583ea74c28586bddd9ed90e2dffcdbc131f89e3749fa1242 export DISPATCH_E2E_PG_CONNECTIONS=${{ steps.connections.outputs.connections }} DISPATCH_E2E_BINARY_B="$DISPATCH_FIRST_ROLLOUT_BUILD/envoy-dispatch" \ DISPATCH_E2E_WEB_DIST_B="$DISPATCH_FIRST_ROLLOUT_BUILD/web" \ DISPATCH_E2E_FIRST_ROLLOUT_COMMIT="$FIRST_ROLLOUT_COMMIT" \ bun run e2e:multiprocess:run -- cross-build.multiprocess::1: 4 successful runs, the longest run 47326186199 job 145029136941 step 27 (20 s); its job's steps with none: Check out again, after a first attempt that did not complete
- no head step: .github/workflows/ci-job-dispatch-two-builds.yaml::dispatch-two-builds::run:export DISPATCH_E2E_PG_IMAGE=ghcr.io/cybermonklabs/legion/ci@sha256:201dd93a859d22cc583ea74c28586bddd9ed90e2dffcdbc131f89e3749fa1242 export DISPATCH_E2E_PG_CONNECTIONS=${{ steps.connections.outputs.connections }} DISPATCH_E2E_BINARY_B="$DISPATCH_PREVIOUS_BUILD/envoy-dispatch" \ DISPATCH_E2E_WEB_DIST_B="$DISPATCH_PREVIOUS_BUILD/web" \ bun run e2e:multiprocess:run -- cross-build.multiprocess::1: 4 successful runs, the longest run 47326186199 job 145029136941 step 26 (26 s); its job's steps with none: Check out again, after a first attempt that did not complete
- no head step: .github/workflows/ci-job-dispatch-two-builds.yaml::dispatch-two-builds::run:export DISPATCH_E2E_PG_IMAGE=ghcr.io/cybermonklabs/legion/ci@sha256:2358fcba361ed2233a5ed81b5fe4ca779ccb304120ce531a3bf51c0ed7e2bc11 export DISPATCH_E2E_PG_CONNECTIONS=${{ steps.connections.outputs.connections }} DISPATCH_E2E_BINARY_B="$DISPATCH_FIRST_ROLLOUT_BUILD/envoy-dispatch" \ DISPATCH_E2E_WEB_DIST_B="$DISPATCH_FIRST_ROLLOUT_BUILD/web" \ DISPATCH_E2E_FIRST_ROLLOUT_COMMIT="$FIRST_ROLLOUT_COMMIT" \ bun run e2e:multiprocess -- cross-build.multiprocess::1: 149 successful runs, the longest run 46182656705 job 141096639483 step 25 (129 s); its job's steps with none: Check out again, after a first attempt that did not complete
- no head step: .github/workflows/ci-job-dispatch-two-builds.yaml::dispatch-two-builds::run:export DISPATCH_E2E_PG_IMAGE=ghcr.io/cybermonklabs/legion/ci@sha256:2358fcba361ed2233a5ed81b5fe4ca779ccb304120ce531a3bf51c0ed7e2bc11 export DISPATCH_E2E_PG_CONNECTIONS=${{ steps.connections.outputs.connections }} DISPATCH_E2E_BINARY_B="$DISPATCH_PREVIOUS_BUILD/envoy-dispatch" \ DISPATCH_E2E_WEB_DIST_B="$DISPATCH_PREVIOUS_BUILD/web" \ bun run e2e:multiprocess -- cross-build.multiprocess::1: 151 successful runs, the longest run 46119683274 job 140901665838 step 24 (127 s); its job's steps with none: Check out again, after a first attempt that did not complete
- no head step: .github/workflows/ci-job-dispatch-two-builds.yaml::dispatch-two-builds::run:export DISPATCH_E2E_PG_IMAGE=ghcr.io/cybermonklabs/legion/ci@sha256:ce25a6dc3f9be7504d13e3e4c5ae1ddd709174de906dcb2845712fb0822f8e9f export DISPATCH_E2E_PG_CONNECTIONS=${{ steps.connections.outputs.connections }} DISPATCH_E2E_BINARY_B="$DISPATCH_FIRST_ROLLOUT_BUILD/envoy-dispatch" \ DISPATCH_E2E_WEB_DIST_B="$DISPATCH_FIRST_ROLLOUT_BUILD/web" \ DISPATCH_E2E_FIRST_ROLLOUT_COMMIT="$FIRST_ROLLOUT_COMMIT" \ bun run e2e:multiprocess:run -- cross-build.multiprocess::1: 1 successful runs, the longest run 46983555550 job 143842137848 step 27 (15 s); its job's steps with none: Check out again, after a first attempt that did not complete
- no head step: .github/workflows/ci-job-dispatch-two-builds.yaml::dispatch-two-builds::run:export DISPATCH_E2E_PG_IMAGE=ghcr.io/cybermonklabs/legion/ci@sha256:ce25a6dc3f9be7504d13e3e4c5ae1ddd709174de906dcb2845712fb0822f8e9f export DISPATCH_E2E_PG_CONNECTIONS=${{ steps.connections.outputs.connections }} DISPATCH_E2E_BINARY_B="$DISPATCH_PREVIOUS_BUILD/envoy-dispatch" \ DISPATCH_E2E_WEB_DIST_B="$DISPATCH_PREVIOUS_BUILD/web" \ bun run e2e:multiprocess:run -- cross-build.multiprocess::1: 1 successful runs, the longest run 46983555550 job 143842137848 step 26 (26 s); its job's steps with none: Check out again, after a first attempt that did not complete
- no head step: .github/workflows/ci-job-dispatch-two-builds.yaml::dispatch-two-builds::run:go build -tags testhooks -o ./dispatchd-test ./cmd/dispatch::1: 16 successful runs, the longest run 47354864221 job 145137894412 step 23 (7 s); its job's steps with none: Check out again, after a first attempt that did not complete
- no head step: .github/workflows/ci-job-dispatch-two-builds.yaml::dispatch-two-builds::run:go test -count=1 -v -timeout 15m -run '^TestXidWindowRigNeverExcusesASleepForSoftirqs$' ./internal/dispatch/docs/::1: 1 successful runs, the longest run 47061627665 job 144100953420 step 20 (15 s); its job's steps with none: Check out again, after a first attempt that did not complete
- no head step: .github/workflows/ci-job-dispatch-two-builds.yaml::dispatch-two-builds::run:go test -tags twobuild -count=1 -v -timeout 8m -run '^TestTwoBuildsPassMessagesBothWays$' ./cmd/dispatch::1: 1 successful runs, the longest run 47061627665 job 144100953420 step 21 (496 s); its job's steps with none: Check out again, after a first attempt that did not complete
- no head step: .github/workflows/ci-job-dispatch-two-builds.yaml::dispatch-two-builds::run:packages/envoy/scripts/build-dispatch-build.sh --commit "$EARLIER_DEPENDENCY_COMMIT" --out "$DISPATCH_EARLIER_DEPENDENCY_BUILD"::1: 17 successful runs, the longest run 46948355381 job 143704620316 step 20 (94 s); its job's steps with none: Check out again, after a first attempt that did not complete
- no head step: .github/workflows/ci-job-dispatch-two-builds.yaml::dispatch-two-builds::run:packages/envoy/scripts/build-dispatch-build.sh --commit "$GOING_RELEASE_COMMIT" --out "$DISPATCH_GOING_RELEASE_BUILD"::1: 83 successful runs, the longest run 46758005147 job 143039452433 step 20 (110 s); its job's steps with none: Check out again, after a first attempt that did not complete
- no head step: .github/workflows/ci-job-dispatch-two-builds.yaml::dispatch-two-builds::run:pattern=$(../../.github/scripts/go-tagged-tests.sh twobuild ./cmd/dispatch) ../../.github/scripts/go-test.sh go test -tags twobuild -count=1 -timeout 30m -run "$pattern" ./cmd/dispatch::1: 221 successful runs, the longest run 47321303724 job 145008581690 step 21 (407 s); its job's steps with none: Check out again, after a first attempt that did not complete
- no head step: .github/workflows/ci-job-dispatch-two-builds.yaml::dispatch-two-builds::run:pattern=$(../../.github/scripts/go-tagged-tests.sh twobuild ./cmd/dispatch) go test -tags twobuild -count=1 -timeout 30m -run "$pattern" ./cmd/dispatch::1: 591 successful runs, the longest run 46119683274 job 140901665838 step 19 (518 s); its job's steps with none: Check out again, after a first attempt that did not complete
- no head step: .github/workflows/ci-job-dispatch-two-builds.yaml::dispatch-two-builds::run:pattern=$(../../.github/scripts/go-tagged-tests.sh twobuild ./cmd/dispatch) go test -v -tags twobuild -count=1 -timeout 30m -run "$pattern" ./cmd/dispatch::1: 1 successful runs, the longest run 46110508676 job 140872930413 step 19 (267 s); its job's steps with none: Check out again, after a first attempt that did not complete
- no head step: .github/workflows/ci-job-dispatch-two-builds.yaml::dispatch-two-builds::run:pattern=$(../../.github/scripts/go-tagged-tests.sh twobuild ./cmd/dispatch) gotestsum --jsonfile "$RUNNER_TEMP/go-test-events/dispatch-two-builds.jsonl" --format standard-quiet --raw-command -- go test -json -tags twobuild,testhooks -count=1 -timeout 30m -run "$pattern" ./cmd/dispatch::1: 16 successful runs, the longest run 47354864221 job 145137894412 step 20 (402 s); its job's steps with none: Check out again, after a first attempt that did not complete
- no head step: .github/workflows/ci-job-dispatch-two-builds.yaml::dispatch-two-builds::run:{ echo "GOCACHE=$(go env GOCACHE)" echo "GOMODCACHE=$(go env GOMODCACHE)" echo "GOROOT=$(go env GOROOT)" } >> "$GITHUB_ENV"::1: 4 successful runs, the longest run 47103841044 job 144248662833 step 14 (0 s); its job's steps with none: Check out again, after a first attempt that did not complete
- no head step: .github/workflows/ci-job-dispatch-two-builds.yaml::dispatch-two-builds::uses:./.github/actions/bazel-test|with={"flags":"--config=twobuild --test_filter=${{ steps.tagged-tests.outputs.filter }} --test_timeout=1800 --test_env=DISPATCH_PREVIOUS_BUILD --test_env=DISPATCH_FIRST_ROLLOUT_BUILD","job":"dispatch-two-builds","unit":"dispatch-two-builds-go"}::1: 5 successful runs, the longest run 47209467583 job 144636871527 step 21 (517 s); its job's steps with none: Check out again, after a first attempt that did not complete
- no head step: .github/workflows/ci-job-dispatch-two-builds.yaml::dispatch-two-builds::uses:./.github/actions/bazel-test|with={"flags":"--test_timeout=1800 --test_env=HOME --test_env=DISPATCH_E2E_PG_IMAGE --test_env=DISPATCH_E2E_PG_CONNECTIONS --test_env=DISPATCH_PREVIOUS_BUILD --test_env=DISPATCH_FIRST_ROLLOUT_BUILD --test_env=FIRST_ROLLOUT_COMMIT","job":"dispatch-two-builds","unit":"browser"}::1: 3 successful runs, the longest run 47223657954 job 144689283203 step 27 (49 s); its job's steps with none: Check out again, after a first attempt that did not complete
- no head step: .github/workflows/ci-job-dispatch-two-builds.yaml::dispatch-two-builds::uses:./.github/actions/bazel-test|with={"flags":"--test_timeout=1800 --test_env=PREVIOUS_COMMIT --test_env=DISPATCH_PREVIOUS_BUILD --test_env=FIRST_ROLLOUT_COMMIT --test_env=DISPATCH_FIRST_ROLLOUT_BUILD","job":"dispatch-two-builds","unit":"dispatch-two-builds"}::1: 7 successful runs, the longest run 47223657954 job 144689283203 step 16 (110 s); its job's steps with none: Check out again, after a first attempt that did not complete
- no head step: .github/workflows/ci-job-dispatch-two-builds.yaml::dispatch-two-builds::uses:./.github/actions/go-test-upload|with={"name":"dispatch-two-builds"}::1: 44 successful runs, the longest run 46171643509 job 141062145572 step 29 (4 s); its job's steps with none: Check out again, after a first attempt that did not complete
- no head step: .github/workflows/ci-job-dispatch-two-builds.yaml::dispatch-two-builds::uses:./.github/actions/install-bpftrace::1: 33 successful runs, the longest run 47253172859 job 144782301118 step 9 (18 s); its job's steps with none: Check out again, after a first attempt that did not complete
- no head step: .github/workflows/ci-job-dispatch-two-builds.yaml::dispatch-two-builds::uses:./.github/actions/setup-bazel|with={"export-go-env":"true","job":"dispatch-two-builds"}::1: 3 successful runs, the longest run 47209467583 job 144636871527 step 13 (3 s); its job's steps with none: Check out again, after a first attempt that did not complete
- no head step: .github/workflows/ci-job-dispatch-two-builds.yaml::dispatch-two-builds::uses:./.github/actions/setup-bazel|with={"job":"dispatch-two-builds"}::1: 4 successful runs, the longest run 47103841044 job 144248662833 step 13 (3 s); its job's steps with none: Check out again, after a first attempt that did not complete
- no head step: .github/workflows/ci-job-dispatch-two-builds.yaml::dispatch-two-builds::uses:actions/cache/restore|with={"key":"dispatch-going-release-build-${{ runner.os }}-${{ runner.arch }}-${{ hashFiles('packages/envoy/scripts/build-dispatch-build.sh') }}-${{ steps.going-release.outputs.commit }}","path":"${{ runner.temp }}/dispatch-going-release\n"}::1: 85 successful runs, the longest run 46991811017 job 143865657244 step 19 (1 s); its job's steps with none: Check out again, after a first attempt that did not complete
- no head step: .github/workflows/ci-job-dispatch-two-builds.yaml::dispatch-two-builds-same::run:pattern=$(../../.github/scripts/go-tagged-tests.sh twobuild ./cmd/dispatch) ../../.github/scripts/go-test.sh go test -tags twobuild -count=1 -timeout 30m -run "$pattern" ./cmd/dispatch::1: 39 successful runs, the longest run 47312220495 job 144977195897 step 16 (383 s); its job's steps with none: Check out again, after a first attempt that did not complete
- no head step: .github/workflows/ci-job-dispatch-two-builds.yaml::dispatch-two-builds-same::run:pattern=$(../../.github/scripts/go-tagged-tests.sh twobuild ./cmd/dispatch) go test -tags twobuild -count=1 -timeout 30m -run "$pattern" ./cmd/dispatch::1: 100 successful runs, the longest run 46065922352 job 140731347075 step 14 (301 s); its job's steps with none: Check out again, after a first attempt that did not complete
- no head step: .github/workflows/ci-job-dispatch-two-builds.yaml::dispatch-two-builds-same::run:pattern=$(../../.github/scripts/go-tagged-tests.sh twobuild ./cmd/dispatch) gotestsum --jsonfile "$RUNNER_TEMP/go-test-events/dispatch-two-builds.jsonl" --format standard-quiet --raw-command -- go test -json -tags twobuild,testhooks -count=1 -timeout 30m -run "$pattern" ./cmd/dispatch::1: 1 successful runs, the longest run 47248220823 job 144769118314 step 15 (338 s); its job's steps with none: Check out again, after a first attempt that did not complete
- no head step: .github/workflows/ci-job-dispatch-two-builds.yaml::dispatch-two-builds-same::uses:./.github/actions/go-test-upload|with={"name":"dispatch-two-builds-same"}::1: 8 successful runs, the longest run 46157343390 job 141018818384 step 16 (3 s); its job's steps with none: Check out again, after a first attempt that did not complete
- no head step: .github/workflows/ci-job-dispatch-two-builds.yaml::dispatch-two-builds-same::uses:./.github/actions/install-bpftrace::1: 6 successful runs, the longest run 47284275170 job 144883303690 step 9 (5 s); its job's steps with none: Check out again, after a first attempt that did not complete
- no head step: .github/workflows/ci-job-tool-fallback.yaml::tool-fallback::id:mark-nowhere-sqlc::1: 1 successful runs, the longest run 46990881900 job 143875545188 step 23 (0 s); its job's steps with none: Run ./base/.github/actions/install-crane, Run ./base/.github/actions/install-changie, Run ./.github/actions/install-gotestsum, Run ./base/.github/actions/install-jj, Run ./base/.github/actions/setup-bun, Run ./base/.github/actions/install-elan, Run ./base/.github/actions/install-uv, Run ./.github/actions/install-docker-plugin, Run ./base/.github/actions/install-pulumi, Run ./.github/actions/install-crane, Run ./.github/actions/install-crane, Run ./.github/actions/install-changie, Run ./.github/actions/install-changie, Run ./.github/actions/install-jj, Run ./.github/actions/setup-bun, Run ./.github/actions/setup-bun, Run ./.github/actions/install-elan, Run ./.github/actions/install-elan, Run ./.github/actions/install-uv, Run ./.github/actions/install-uv, Run ./.github/actions/install-docker-plugin, Run ./.github/actions/install-docker-plugin, Run ./.github/actions/install-pulumi, Run ./.github/actions/install-pulumi, Run ./.github/actions/install-helm, Run ./.github/actions/install-helm, Run ./.github/actions/install-gotestsum, Run ./.github/actions/install-gotestsum
- no head step: .github/workflows/ci-job-tool-fallback.yaml::tool-fallback::id:nowhere-sqlc::1: 1 successful runs, the longest run 46990881900 job 143875545188 step 24 (3 s); its job's steps with none: Run ./base/.github/actions/install-crane, Run ./base/.github/actions/install-changie, Run ./.github/actions/install-gotestsum, Run ./base/.github/actions/install-jj, Run ./base/.github/actions/setup-bun, Run ./base/.github/actions/install-elan, Run ./base/.github/actions/install-uv, Run ./.github/actions/install-docker-plugin, Run ./base/.github/actions/install-pulumi, Run ./.github/actions/install-crane, Run ./.github/actions/install-crane, Run ./.github/actions/install-changie, Run ./.github/actions/install-changie, Run ./.github/actions/install-jj, Run ./.github/actions/setup-bun, Run ./.github/actions/setup-bun, Run ./.github/actions/install-elan, Run ./.github/actions/install-elan, Run ./.github/actions/install-uv, Run ./.github/actions/install-uv, Run ./.github/actions/install-docker-plugin, Run ./.github/actions/install-docker-plugin, Run ./.github/actions/install-pulumi, Run ./.github/actions/install-pulumi, Run ./.github/actions/install-helm, Run ./.github/actions/install-helm, Run ./.github/actions/install-gotestsum, Run ./.github/actions/install-gotestsum
- no head step: .github/workflows/ci-job-tool-fallback.yaml::tool-fallback::id:sqlc-primary::1: 1 successful runs, the longest run 46990881900 job 143875545188 step 115 (0 s); its job's steps with none: Run ./base/.github/actions/install-crane, Run ./base/.github/actions/install-changie, Run ./.github/actions/install-gotestsum, Run ./base/.github/actions/install-jj, Run ./base/.github/actions/setup-bun, Run ./base/.github/actions/install-elan, Run ./base/.github/actions/install-uv, Run ./.github/actions/install-docker-plugin, Run ./base/.github/actions/install-pulumi, Run ./.github/actions/install-crane, Run ./.github/actions/install-crane, Run ./.github/actions/install-changie, Run ./.github/actions/install-changie, Run ./.github/actions/install-jj, Run ./.github/actions/setup-bun, Run ./.github/actions/setup-bun, Run ./.github/actions/install-elan, Run ./.github/actions/install-elan, Run ./.github/actions/install-uv, Run ./.github/actions/install-uv, Run ./.github/actions/install-docker-plugin, Run ./.github/actions/install-docker-plugin, Run ./.github/actions/install-pulumi, Run ./.github/actions/install-pulumi, Run ./.github/actions/install-helm, Run ./.github/actions/install-helm, Run ./.github/actions/install-gotestsum, Run ./.github/actions/install-gotestsum
- no head step: .github/workflows/ci-job-tool-fallback.yaml::tool-fallback::id:sqlc-second-source::1: 1 successful runs, the longest run 46990881900 job 143875545188 step 118 (2 s); its job's steps with none: Run ./base/.github/actions/install-crane, Run ./base/.github/actions/install-changie, Run ./.github/actions/install-gotestsum, Run ./base/.github/actions/install-jj, Run ./base/.github/actions/setup-bun, Run ./base/.github/actions/install-elan, Run ./base/.github/actions/install-uv, Run ./.github/actions/install-docker-plugin, Run ./base/.github/actions/install-pulumi, Run ./.github/actions/install-crane, Run ./.github/actions/install-crane, Run ./.github/actions/install-changie, Run ./.github/actions/install-changie, Run ./.github/actions/install-jj, Run ./.github/actions/setup-bun, Run ./.github/actions/setup-bun, Run ./.github/actions/install-elan, Run ./.github/actions/install-elan, Run ./.github/actions/install-uv, Run ./.github/actions/install-uv, Run ./.github/actions/install-docker-plugin, Run ./.github/actions/install-docker-plugin, Run ./.github/actions/install-pulumi, Run ./.github/actions/install-pulumi, Run ./.github/actions/install-helm, Run ./.github/actions/install-helm, Run ./.github/actions/install-gotestsum, Run ./.github/actions/install-gotestsum
- no head step: .github/workflows/ci-job-tool-fallback.yaml::tool-fallback::run:.github/scripts/ci-tools-proof.sh corrupt sqlc::1: 1 successful runs, the longest run 46990881900 job 143875545188 step 114 (0 s); its job's steps with none: Run ./base/.github/actions/install-crane, Run ./base/.github/actions/install-changie, Run ./.github/actions/install-gotestsum, Run ./base/.github/actions/install-jj, Run ./base/.github/actions/setup-bun, Run ./base/.github/actions/install-elan, Run ./base/.github/actions/install-uv, Run ./.github/actions/install-docker-plugin, Run ./base/.github/actions/install-pulumi, Run ./.github/actions/install-crane, Run ./.github/actions/install-crane, Run ./.github/actions/install-changie, Run ./.github/actions/install-changie, Run ./.github/actions/install-jj, Run ./.github/actions/setup-bun, Run ./.github/actions/setup-bun, Run ./.github/actions/install-elan, Run ./.github/actions/install-elan, Run ./.github/actions/install-uv, Run ./.github/actions/install-uv, Run ./.github/actions/install-docker-plugin, Run ./.github/actions/install-docker-plugin, Run ./.github/actions/install-pulumi, Run ./.github/actions/install-pulumi, Run ./.github/actions/install-helm, Run ./.github/actions/install-helm, Run ./.github/actions/install-gotestsum, Run ./.github/actions/install-gotestsum
- no head step: .github/workflows/ci-job-tool-fallback.yaml::tool-fallback::run:.github/scripts/ci-tools-proof.sh corrupt sqlc::2: 1 successful runs, the longest run 46990881900 job 143875545188 step 117 (0 s); its job's steps with none: Run ./base/.github/actions/install-crane, Run ./base/.github/actions/install-changie, Run ./.github/actions/install-gotestsum, Run ./base/.github/actions/install-jj, Run ./base/.github/actions/setup-bun, Run ./base/.github/actions/install-elan, Run ./base/.github/actions/install-uv, Run ./.github/actions/install-docker-plugin, Run ./base/.github/actions/install-pulumi, Run ./.github/actions/install-crane, Run ./.github/actions/install-crane, Run ./.github/actions/install-changie, Run ./.github/actions/install-changie, Run ./.github/actions/install-jj, Run ./.github/actions/setup-bun, Run ./.github/actions/setup-bun, Run ./.github/actions/install-elan, Run ./.github/actions/install-elan, Run ./.github/actions/install-uv, Run ./.github/actions/install-uv, Run ./.github/actions/install-docker-plugin, Run ./.github/actions/install-docker-plugin, Run ./.github/actions/install-pulumi, Run ./.github/actions/install-pulumi, Run ./.github/actions/install-helm, Run ./.github/actions/install-helm, Run ./.github/actions/install-gotestsum, Run ./.github/actions/install-gotestsum
- no head step: .github/workflows/ci-job-tool-fallback.yaml::tool-fallback::run:.github/scripts/ci-tools-proof.sh report sqlc-primary --outcome ${{ steps.sqlc-primary.outcome }} --row sqlc --expect-source github-release --expect-untried ghcr-mirror::1: 1 successful runs, the longest run 46990881900 job 143875545188 step 116 (0 s); its job's steps with none: Run ./base/.github/actions/install-crane, Run ./base/.github/actions/install-changie, Run ./.github/actions/install-gotestsum, Run ./base/.github/actions/install-jj, Run ./base/.github/actions/setup-bun, Run ./base/.github/actions/install-elan, Run ./base/.github/actions/install-uv, Run ./.github/actions/install-docker-plugin, Run ./base/.github/actions/install-pulumi, Run ./.github/actions/install-crane, Run ./.github/actions/install-crane, Run ./.github/actions/install-changie, Run ./.github/actions/install-changie, Run ./.github/actions/install-jj, Run ./.github/actions/setup-bun, Run ./.github/actions/setup-bun, Run ./.github/actions/install-elan, Run ./.github/actions/install-elan, Run ./.github/actions/install-uv, Run ./.github/actions/install-uv, Run ./.github/actions/install-docker-plugin, Run ./.github/actions/install-docker-plugin, Run ./.github/actions/install-pulumi, Run ./.github/actions/install-pulumi, Run ./.github/actions/install-helm, Run ./.github/actions/install-helm, Run ./.github/actions/install-gotestsum, Run ./.github/actions/install-gotestsum
- no head step: .github/workflows/ci-job-tool-fallback.yaml::tool-fallback::run:.github/scripts/ci-tools-proof.sh report sqlc-second-source --outcome ${{ steps.sqlc-second-source.outcome }} --row sqlc --expect-source ghcr-mirror::1: 1 successful runs, the longest run 46990881900 job 143875545188 step 119 (0 s); its job's steps with none: Run ./base/.github/actions/install-crane, Run ./base/.github/actions/install-changie, Run ./.github/actions/install-gotestsum, Run ./base/.github/actions/install-jj, Run ./base/.github/actions/setup-bun, Run ./base/.github/actions/install-elan, Run ./base/.github/actions/install-uv, Run ./.github/actions/install-docker-plugin, Run ./base/.github/actions/install-pulumi, Run ./.github/actions/install-crane, Run ./.github/actions/install-crane, Run ./.github/actions/install-changie, Run ./.github/actions/install-changie, Run ./.github/actions/install-jj, Run ./.github/actions/setup-bun, Run ./.github/actions/setup-bun, Run ./.github/actions/install-elan, Run ./.github/actions/install-elan, Run ./.github/actions/install-uv, Run ./.github/actions/install-uv, Run ./.github/actions/install-docker-plugin, Run ./.github/actions/install-docker-plugin, Run ./.github/actions/install-pulumi, Run ./.github/actions/install-pulumi, Run ./.github/actions/install-helm, Run ./.github/actions/install-helm, Run ./.github/actions/install-gotestsum, Run ./.github/actions/install-gotestsum
- no head step: .github/workflows/ci-job-tool-fallback.yaml::tool-fallback::run:.github/scripts/tool-fallback-package-blobs.sh aarch64::1: 36 successful runs, the longest run 47321750565 job 145023397764 step 5 (5 s); its job's steps with none: Run ./base/.github/actions/install-crane, Run ./base/.github/actions/install-changie, Run ./.github/actions/install-gotestsum, Run ./base/.github/actions/install-jj, Run ./base/.github/actions/setup-bun, Run ./base/.github/actions/install-elan, Run ./base/.github/actions/install-uv, Run ./.github/actions/install-docker-plugin, Run ./base/.github/actions/install-pulumi, Run ./.github/actions/install-crane, Run ./.github/actions/install-crane, Run ./.github/actions/install-changie, Run ./.github/actions/install-changie, Run ./.github/actions/install-jj, Run ./.github/actions/setup-bun, Run ./.github/actions/setup-bun, Run ./.github/actions/install-elan, Run ./.github/actions/install-elan, Run ./.github/actions/install-uv, Run ./.github/actions/install-uv, Run ./.github/actions/install-docker-plugin, Run ./.github/actions/install-docker-plugin, Run ./.github/actions/install-pulumi, Run ./.github/actions/install-pulumi, Run ./.github/actions/install-helm, Run ./.github/actions/install-helm, Run ./.github/actions/install-gotestsum, Run ./.github/actions/install-gotestsum
- no head step: .github/workflows/ci-job-tool-fallback.yaml::tool-fallback::run:.github/scripts/tool-fallback-package-blobs.sh x86_64::1: 36 successful runs, the longest run 47321750565 job 145023397764 step 4 (8 s); its job's steps with none: Run ./base/.github/actions/install-crane, Run ./base/.github/actions/install-changie, Run ./.github/actions/install-gotestsum, Run ./base/.github/actions/install-jj, Run ./base/.github/actions/setup-bun, Run ./base/.github/actions/install-elan, Run ./base/.github/actions/install-uv, Run ./.github/actions/install-docker-plugin, Run ./base/.github/actions/install-pulumi, Run ./.github/actions/install-crane, Run ./.github/actions/install-crane, Run ./.github/actions/install-changie, Run ./.github/actions/install-changie, Run ./.github/actions/install-jj, Run ./.github/actions/setup-bun, Run ./.github/actions/setup-bun, Run ./.github/actions/install-elan, Run ./.github/actions/install-elan, Run ./.github/actions/install-uv, Run ./.github/actions/install-uv, Run ./.github/actions/install-docker-plugin, Run ./.github/actions/install-docker-plugin, Run ./.github/actions/install-pulumi, Run ./.github/actions/install-pulumi, Run ./.github/actions/install-helm, Run ./.github/actions/install-helm, Run ./.github/actions/install-gotestsum, Run ./.github/actions/install-gotestsum
- no head step: .github/workflows/ci-job-tool-fallback.yaml::tool-fallback::run:rm -rf "$RUNNER_TEMP/elan" "$RUNNER_TEMP/elan-init"::1: 754 successful runs, the longest run 46382821599 job 141730619313 step 28 (1 s); its job's steps with none: Run ./base/.github/actions/install-crane, Run ./base/.github/actions/install-changie, Run ./.github/actions/install-gotestsum, Run ./base/.github/actions/install-jj, Run ./base/.github/actions/setup-bun, Run ./base/.github/actions/install-elan, Run ./base/.github/actions/install-uv, Run ./.github/actions/install-docker-plugin, Run ./base/.github/actions/install-pulumi, Run ./.github/actions/install-crane, Run ./.github/actions/install-crane, Run ./.github/actions/install-changie, Run ./.github/actions/install-changie, Run ./.github/actions/install-jj, Run ./.github/actions/setup-bun, Run ./.github/actions/setup-bun, Run ./.github/actions/install-elan, Run ./.github/actions/install-elan, Run ./.github/actions/install-uv, Run ./.github/actions/install-uv, Run ./.github/actions/install-docker-plugin, Run ./.github/actions/install-docker-plugin, Run ./.github/actions/install-pulumi, Run ./.github/actions/install-pulumi, Run ./.github/actions/install-helm, Run ./.github/actions/install-helm, Run ./.github/actions/install-gotestsum, Run ./.github/actions/install-gotestsum
- no head step: .github/workflows/ci-job-tool-fallback.yaml::tool-fallback::run:rm -rf "$RUNNER_TEMP/elan" "$RUNNER_TEMP/elan-init"::2: 736 successful runs, the longest run 46205832843 job 141172660423 step 39 (1 s); its job's steps with none: Run ./base/.github/actions/install-crane, Run ./base/.github/actions/install-changie, Run ./.github/actions/install-gotestsum, Run ./base/.github/actions/install-jj, Run ./base/.github/actions/setup-bun, Run ./base/.github/actions/install-elan, Run ./base/.github/actions/install-uv, Run ./.github/actions/install-docker-plugin, Run ./base/.github/actions/install-pulumi, Run ./.github/actions/install-crane, Run ./.github/actions/install-crane, Run ./.github/actions/install-changie, Run ./.github/actions/install-changie, Run ./.github/actions/install-jj, Run ./.github/actions/setup-bun, Run ./.github/actions/setup-bun, Run ./.github/actions/install-elan, Run ./.github/actions/install-elan, Run ./.github/actions/install-uv, Run ./.github/actions/install-uv, Run ./.github/actions/install-docker-plugin, Run ./.github/actions/install-docker-plugin, Run ./.github/actions/install-pulumi, Run ./.github/actions/install-pulumi, Run ./.github/actions/install-helm, Run ./.github/actions/install-helm, Run ./.github/actions/install-gotestsum, Run ./.github/actions/install-gotestsum
- no head step: .github/workflows/ci-job-tool-fallback.yaml::tool-fallback::run:rm -rf "$RUNNER_TEMP/elan" "$RUNNER_TEMP/elan-init"::3: 730 successful runs, the longest run 46497346707 job 142138525731 step 73 (1 s); its job's steps with none: Run ./base/.github/actions/install-crane, Run ./base/.github/actions/install-changie, Run ./.github/actions/install-gotestsum, Run ./base/.github/actions/install-jj, Run ./base/.github/actions/setup-bun, Run ./base/.github/actions/install-elan, Run ./base/.github/actions/install-uv, Run ./.github/actions/install-docker-plugin, Run ./base/.github/actions/install-pulumi, Run ./.github/actions/install-crane, Run ./.github/actions/install-crane, Run ./.github/actions/install-changie, Run ./.github/actions/install-changie, Run ./.github/actions/install-jj, Run ./.github/actions/setup-bun, Run ./.github/actions/setup-bun, Run ./.github/actions/install-elan, Run ./.github/actions/install-elan, Run ./.github/actions/install-uv, Run ./.github/actions/install-uv, Run ./.github/actions/install-docker-plugin, Run ./.github/actions/install-docker-plugin, Run ./.github/actions/install-pulumi, Run ./.github/actions/install-pulumi, Run ./.github/actions/install-helm, Run ./.github/actions/install-helm, Run ./.github/actions/install-gotestsum, Run ./.github/actions/install-gotestsum
- no head step: .github/workflows/ci-job-tool-fallback.yaml::tool-fallback::run:rm -rf "$RUNNER_TEMP/elan" "$RUNNER_TEMP/elan-init"::4: 730 successful runs, the longest run 46078742404 job 140772924789 step 74 (1 s); its job's steps with none: Run ./base/.github/actions/install-crane, Run ./base/.github/actions/install-changie, Run ./.github/actions/install-gotestsum, Run ./base/.github/actions/install-jj, Run ./base/.github/actions/setup-bun, Run ./base/.github/actions/install-elan, Run ./base/.github/actions/install-uv, Run ./.github/actions/install-docker-plugin, Run ./base/.github/actions/install-pulumi, Run ./.github/actions/install-crane, Run ./.github/actions/install-crane, Run ./.github/actions/install-changie, Run ./.github/actions/install-changie, Run ./.github/actions/install-jj, Run ./.github/actions/setup-bun, Run ./.github/actions/setup-bun, Run ./.github/actions/install-elan, Run ./.github/actions/install-elan, Run ./.github/actions/install-uv, Run ./.github/actions/install-uv, Run ./.github/actions/install-docker-plugin, Run ./.github/actions/install-docker-plugin, Run ./.github/actions/install-pulumi, Run ./.github/actions/install-pulumi, Run ./.github/actions/install-helm, Run ./.github/actions/install-helm, Run ./.github/actions/install-gotestsum, Run ./.github/actions/install-gotestsum
- no head step: .github/workflows/ci-job-tool-fallback.yaml::tool-fallback::run:set -euo pipefail corrupted="$RUNNER_TEMP/jj-one-byte-changed" cp -- "$(.github/scripts/ci-tools-proof.sh payload-path jj)" "$corrupted" .github/scripts/ci-tools-proof.sh flip-last-byte "$corrupted" .github/scripts/ci-tools-proof.sh seed-mise-jj "$corrupted" rm -f "$corrupted"::1: 36 successful runs, the longest run 46308929837 job 141491030618 step 11 (1 s); its job's steps with none: Run ./base/.github/actions/install-crane, Run ./base/.github/actions/install-changie, Run ./.github/actions/install-gotestsum, Run ./base/.github/actions/install-jj, Run ./base/.github/actions/setup-bun, Run ./base/.github/actions/install-elan, Run ./base/.github/actions/install-uv, Run ./.github/actions/install-docker-plugin, Run ./base/.github/actions/install-pulumi, Run ./.github/actions/install-crane, Run ./.github/actions/install-crane, Run ./.github/actions/install-changie, Run ./.github/actions/install-changie, Run ./.github/actions/install-jj, Run ./.github/actions/setup-bun, Run ./.github/actions/setup-bun, Run ./.github/actions/install-elan, Run ./.github/actions/install-elan, Run ./.github/actions/install-uv, Run ./.github/actions/install-uv, Run ./.github/actions/install-docker-plugin, Run ./.github/actions/install-docker-plugin, Run ./.github/actions/install-pulumi, Run ./.github/actions/install-pulumi, Run ./.github/actions/install-helm, Run ./.github/actions/install-helm, Run ./.github/actions/install-gotestsum, Run ./.github/actions/install-gotestsum
- no head step: .github/workflows/ci-job-tool-fallback.yaml::tool-fallback::uses:./.github/actions/install-sqlc::1: 1 successful runs, the longest run 46990881900 job 143875545188 step 42 (2 s); its job's steps with none: Run ./base/.github/actions/install-crane, Run ./base/.github/actions/install-changie, Run ./.github/actions/install-gotestsum, Run ./base/.github/actions/install-jj, Run ./base/.github/actions/setup-bun, Run ./base/.github/actions/install-elan, Run ./base/.github/actions/install-uv, Run ./.github/actions/install-docker-plugin, Run ./base/.github/actions/install-pulumi, Run ./.github/actions/install-crane, Run ./.github/actions/install-crane, Run ./.github/actions/install-changie, Run ./.github/actions/install-changie, Run ./.github/actions/install-jj, Run ./.github/actions/setup-bun, Run ./.github/actions/setup-bun, Run ./.github/actions/install-elan, Run ./.github/actions/install-elan, Run ./.github/actions/install-uv, Run ./.github/actions/install-uv, Run ./.github/actions/install-docker-plugin, Run ./.github/actions/install-docker-plugin, Run ./.github/actions/install-pulumi, Run ./.github/actions/install-pulumi, Run ./.github/actions/install-helm, Run ./.github/actions/install-helm, Run ./.github/actions/install-gotestsum, Run ./.github/actions/install-gotestsum
- no head step: .github/workflows/ci-job-tool-fallback.yaml::tool-fallback::uses:./.github/actions/setup-bazel|with={"bazel-diff":"true","job":"tool-fallback","restore-cache":"false"}::1: 7 successful runs, the longest run 47258062058 job 144808185150 step 48 (10 s); its job's steps with none: Run ./base/.github/actions/install-crane, Run ./base/.github/actions/install-changie, Run ./.github/actions/install-gotestsum, Run ./base/.github/actions/install-jj, Run ./base/.github/actions/setup-bun, Run ./base/.github/actions/install-elan, Run ./base/.github/actions/install-uv, Run ./.github/actions/install-docker-plugin, Run ./base/.github/actions/install-pulumi, Run ./.github/actions/install-crane, Run ./.github/actions/install-crane, Run ./.github/actions/install-changie, Run ./.github/actions/install-changie, Run ./.github/actions/install-jj, Run ./.github/actions/setup-bun, Run ./.github/actions/setup-bun, Run ./.github/actions/install-elan, Run ./.github/actions/install-elan, Run ./.github/actions/install-uv, Run ./.github/actions/install-uv, Run ./.github/actions/install-docker-plugin, Run ./.github/actions/install-docker-plugin, Run ./.github/actions/install-pulumi, Run ./.github/actions/install-pulumi, Run ./.github/actions/install-helm, Run ./.github/actions/install-helm, Run ./.github/actions/install-gotestsum, Run ./.github/actions/install-gotestsum
- no head step: .github/workflows/ci-job-tool-fallback.yaml::tool-fallback::uses:./.github/actions/setup-bazel|with={"bazel-diff":"true","job":"tool-fallback"}::1: 1 successful runs, the longest run 47158748266 job 144457003588 step 48 (8 s); its job's steps with none: Run ./base/.github/actions/install-crane, Run ./base/.github/actions/install-changie, Run ./.github/actions/install-gotestsum, Run ./base/.github/actions/install-jj, Run ./base/.github/actions/setup-bun, Run ./base/.github/actions/install-elan, Run ./base/.github/actions/install-uv, Run ./.github/actions/install-docker-plugin, Run ./base/.github/actions/install-pulumi, Run ./.github/actions/install-crane, Run ./.github/actions/install-crane, Run ./.github/actions/install-changie, Run ./.github/actions/install-changie, Run ./.github/actions/install-jj, Run ./.github/actions/setup-bun, Run ./.github/actions/setup-bun, Run ./.github/actions/install-elan, Run ./.github/actions/install-elan, Run ./.github/actions/install-uv, Run ./.github/actions/install-uv, Run ./.github/actions/install-docker-plugin, Run ./.github/actions/install-docker-plugin, Run ./.github/actions/install-pulumi, Run ./.github/actions/install-pulumi, Run ./.github/actions/install-helm, Run ./.github/actions/install-helm, Run ./.github/actions/install-gotestsum, Run ./.github/actions/install-gotestsum
- no head step: .github/workflows/ci-job-tool-fallback.yaml::tool-fallback::uses:./.github/actions/setup-bazel|with={"job":"tool-fallback","target-determinator":"true"}::1: 1 successful runs, the longest run 47103841044 job 144253881608 step 48 (8 s); its job's steps with none: Run ./base/.github/actions/install-crane, Run ./base/.github/actions/install-changie, Run ./.github/actions/install-gotestsum, Run ./base/.github/actions/install-jj, Run ./base/.github/actions/setup-bun, Run ./base/.github/actions/install-elan, Run ./base/.github/actions/install-uv, Run ./.github/actions/install-docker-plugin, Run ./base/.github/actions/install-pulumi, Run ./.github/actions/install-crane, Run ./.github/actions/install-crane, Run ./.github/actions/install-changie, Run ./.github/actions/install-changie, Run ./.github/actions/install-jj, Run ./.github/actions/setup-bun, Run ./.github/actions/setup-bun, Run ./.github/actions/install-elan, Run ./.github/actions/install-elan, Run ./.github/actions/install-uv, Run ./.github/actions/install-uv, Run ./.github/actions/install-docker-plugin, Run ./.github/actions/install-docker-plugin, Run ./.github/actions/install-pulumi, Run ./.github/actions/install-pulumi, Run ./.github/actions/install-helm, Run ./.github/actions/install-helm, Run ./.github/actions/install-gotestsum, Run ./.github/actions/install-gotestsum
- no head step: .github/workflows/e2e.yaml::proof::run:set -o pipefail mkdir -p "$EVIDENCE_DIR" if [ -n "$EVIDENCE_VARIABLE" ]; then export "$EVIDENCE_VARIABLE=$EVIDENCE_DIR" fi bash "scripts/e2e/$SCRIPT" 2>&1 | tee "$EVIDENCE_DIR/output.log"::1: 2 successful runs, the longest run 46051221845 job 140682814558 step 10 (198 s); its job's steps with none: Install tmux

### log unknown (44)

- log unknown: .github/workflows/ci-job-tool-fallback.yaml::tool-fallback::id:jj-primary::1: run 47233412600 job 144718077468 step 11 (3 s): HTTP 404 on repos/cybermonklabs/legion/actions/jobs/144718077468/logs: ﻿<?xml version="1.0" encoding="utf-8"?><Error><Code>BlobNotFound</Code><Message>The specified blob does not exist. RequestId:2964514d-c01e-0066-12b6-84d7a4000000 Time:2026-12-05T12:47:14.0148124Z</Mes
- log unknown: .github/workflows/ci-job-tool-fallback.yaml::tool-fallback::id:jj-primary::1: run 47232847895 job 144716455257 step 11 (3 s): HTTP 404 on repos/cybermonklabs/legion/actions/jobs/144716455257/logs: ﻿<?xml version="1.0" encoding="utf-8"?><Error><Code>BlobNotFound</Code><Message>The specified blob does not exist. RequestId:8bf4affa-e01e-0067-3ab6-84e09e000000 Time:2026-12-05T12:47:15.1817196Z</Mes
- log unknown: .github/workflows/ci-job-tool-fallback.yaml::tool-fallback::id:base-crane::1: run 47233412600 job 144718077468 step 18 (3 s): HTTP 404 on repos/cybermonklabs/legion/actions/jobs/144718077468/logs: ﻿<?xml version="1.0" encoding="utf-8"?><Error><Code>BlobNotFound</Code><Message>The specified blob does not exist. RequestId:2964514d-c01e-0066-12b6-84d7a4000000 Time:2026-12-05T12:47:14.0148124Z</Mes
- log unknown: .github/workflows/ci-job-tool-fallback.yaml::tool-fallback::id:base-crane::1: run 47232847895 job 144716455257 step 18 (2 s): HTTP 404 on repos/cybermonklabs/legion/actions/jobs/144716455257/logs: ﻿<?xml version="1.0" encoding="utf-8"?><Error><Code>BlobNotFound</Code><Message>The specified blob does not exist. RequestId:8bf4affa-e01e-0067-3ab6-84e09e000000 Time:2026-12-05T12:47:15.1817196Z</Mes
- log unknown: .github/workflows/ci-job-tool-fallback.yaml::tool-fallback::id:base-changie::1: run 47233412600 job 144718077468 step 20 (2 s): HTTP 404 on repos/cybermonklabs/legion/actions/jobs/144718077468/logs: ﻿<?xml version="1.0" encoding="utf-8"?><Error><Code>BlobNotFound</Code><Message>The specified blob does not exist. RequestId:2964514d-c01e-0066-12b6-84d7a4000000 Time:2026-12-05T12:47:14.0148124Z</Mes
- log unknown: .github/workflows/ci-job-tool-fallback.yaml::tool-fallback::id:base-changie::1: run 47232847895 job 144716455257 step 20 (2 s): HTTP 404 on repos/cybermonklabs/legion/actions/jobs/144716455257/logs: ﻿<?xml version="1.0" encoding="utf-8"?><Error><Code>BlobNotFound</Code><Message>The specified blob does not exist. RequestId:8bf4affa-e01e-0067-3ab6-84e09e000000 Time:2026-12-05T12:47:15.1817196Z</Mes
- log unknown: .github/workflows/ci-job-tool-fallback.yaml::tool-fallback::id:nowhere-gotestsum::1: run 47231495635 job 144713182225 step 22 (3 s): HTTP 404 on repos/cybermonklabs/legion/actions/jobs/144713182225/logs: ﻿<?xml version="1.0" encoding="utf-8"?><Error><Code>BlobNotFound</Code><Message>The specified blob does not exist. RequestId:1aec6144-c01e-0063-51b6-845546000000 Time:2026-12-05T12:47:20.5460514Z</Mes
- log unknown: .github/workflows/ci-job-tool-fallback.yaml::tool-fallback::id:nowhere-gotestsum::1: run 47232847895 job 144716455257 step 22 (3 s): HTTP 404 on repos/cybermonklabs/legion/actions/jobs/144716455257/logs: ﻿<?xml version="1.0" encoding="utf-8"?><Error><Code>BlobNotFound</Code><Message>The specified blob does not exist. RequestId:8bf4affa-e01e-0067-3ab6-84e09e000000 Time:2026-12-05T12:47:15.1817196Z</Mes
- log unknown: .github/workflows/ci-job-tool-fallback.yaml::tool-fallback::id:nowhere-gotestsum::1: run 47233412600 job 144718077468 step 22 (2 s): HTTP 404 on repos/cybermonklabs/legion/actions/jobs/144718077468/logs: ﻿<?xml version="1.0" encoding="utf-8"?><Error><Code>BlobNotFound</Code><Message>The specified blob does not exist. RequestId:2964514d-c01e-0066-12b6-84d7a4000000 Time:2026-12-05T12:47:14.0148124Z</Mes
- log unknown: .github/workflows/ci-job-tool-fallback.yaml::tool-fallback::id:base-jj::1: run 47233412600 job 144718077468 step 24 (2 s): HTTP 404 on repos/cybermonklabs/legion/actions/jobs/144718077468/logs: ﻿<?xml version="1.0" encoding="utf-8"?><Error><Code>BlobNotFound</Code><Message>The specified blob does not exist. RequestId:2964514d-c01e-0066-12b6-84d7a4000000 Time:2026-12-05T12:47:14.0148124Z</Mes
- log unknown: .github/workflows/ci-job-tool-fallback.yaml::tool-fallback::id:base-jj::1: run 47232847895 job 144716455257 step 24 (2 s): HTTP 404 on repos/cybermonklabs/legion/actions/jobs/144716455257/logs: ﻿<?xml version="1.0" encoding="utf-8"?><Error><Code>BlobNotFound</Code><Message>The specified blob does not exist. RequestId:8bf4affa-e01e-0067-3ab6-84e09e000000 Time:2026-12-05T12:47:15.1817196Z</Mes
- log unknown: .github/workflows/ci-job-tool-fallback.yaml::tool-fallback::id:base-bun::1: run 47233412600 job 144718077468 step 26 (37 s): HTTP 404 on repos/cybermonklabs/legion/actions/jobs/144718077468/logs: ﻿<?xml version="1.0" encoding="utf-8"?><Error><Code>BlobNotFound</Code><Message>The specified blob does not exist. RequestId:2964514d-c01e-0066-12b6-84d7a4000000 Time:2026-12-05T12:47:14.0148124Z</Mes
- log unknown: .github/workflows/ci-job-tool-fallback.yaml::tool-fallback::id:base-bun::1: run 47232847895 job 144716455257 step 26 (23 s): HTTP 404 on repos/cybermonklabs/legion/actions/jobs/144716455257/logs: ﻿<?xml version="1.0" encoding="utf-8"?><Error><Code>BlobNotFound</Code><Message>The specified blob does not exist. RequestId:8bf4affa-e01e-0067-3ab6-84e09e000000 Time:2026-12-05T12:47:15.1817196Z</Mes
- log unknown: .github/workflows/ci-job-tool-fallback.yaml::tool-fallback::id:base-elan::1: run 47233412600 job 144718077468 step 29 (3 s): HTTP 404 on repos/cybermonklabs/legion/actions/jobs/144718077468/logs: ﻿<?xml version="1.0" encoding="utf-8"?><Error><Code>BlobNotFound</Code><Message>The specified blob does not exist. RequestId:2964514d-c01e-0066-12b6-84d7a4000000 Time:2026-12-05T12:47:14.0148124Z</Mes
- log unknown: .github/workflows/ci-job-tool-fallback.yaml::tool-fallback::id:base-elan::1: run 47232847895 job 144716455257 step 29 (2 s): HTTP 404 on repos/cybermonklabs/legion/actions/jobs/144716455257/logs: ﻿<?xml version="1.0" encoding="utf-8"?><Error><Code>BlobNotFound</Code><Message>The specified blob does not exist. RequestId:8bf4affa-e01e-0067-3ab6-84e09e000000 Time:2026-12-05T12:47:15.1817196Z</Mes
- log unknown: .github/workflows/ci-job-tool-fallback.yaml::tool-fallback::id:base-uv::1: run 47233412600 job 144718077468 step 31 (2 s): HTTP 404 on repos/cybermonklabs/legion/actions/jobs/144718077468/logs: ﻿<?xml version="1.0" encoding="utf-8"?><Error><Code>BlobNotFound</Code><Message>The specified blob does not exist. RequestId:2964514d-c01e-0066-12b6-84d7a4000000 Time:2026-12-05T12:47:14.0148124Z</Mes
- log unknown: .github/workflows/ci-job-tool-fallback.yaml::tool-fallback::id:nowhere-pulumi-docker::1: run 47233412600 job 144718077468 step 33 (2 s): HTTP 404 on repos/cybermonklabs/legion/actions/jobs/144718077468/logs: ﻿<?xml version="1.0" encoding="utf-8"?><Error><Code>BlobNotFound</Code><Message>The specified blob does not exist. RequestId:2964514d-c01e-0066-12b6-84d7a4000000 Time:2026-12-05T12:47:14.0148124Z</Mes
- log unknown: .github/workflows/ci-job-tool-fallback.yaml::tool-fallback::id:base-pulumi::1: run 47233412600 job 144718077468 step 35 (2 s): HTTP 404 on repos/cybermonklabs/legion/actions/jobs/144718077468/logs: ﻿<?xml version="1.0" encoding="utf-8"?><Error><Code>BlobNotFound</Code><Message>The specified blob does not exist. RequestId:2964514d-c01e-0066-12b6-84d7a4000000 Time:2026-12-05T12:47:14.0148124Z</Mes
- log unknown: .github/workflows/ci-job-tool-fallback.yaml::tool-fallback::id:crane-primary::1: run 47231495635 job 144713182225 step 50 (1 s): HTTP 404 on repos/cybermonklabs/legion/actions/jobs/144713182225/logs: ﻿<?xml version="1.0" encoding="utf-8"?><Error><Code>BlobNotFound</Code><Message>The specified blob does not exist. RequestId:1aec6144-c01e-0063-51b6-845546000000 Time:2026-12-05T12:47:20.5460514Z</Mes
- log unknown: .github/workflows/ci-job-tool-fallback.yaml::tool-fallback::id:crane-primary::1: run 47232847895 job 144716455257 step 53 (1 s): HTTP 404 on repos/cybermonklabs/legion/actions/jobs/144716455257/logs: ﻿<?xml version="1.0" encoding="utf-8"?><Error><Code>BlobNotFound</Code><Message>The specified blob does not exist. RequestId:8bf4affa-e01e-0067-3ab6-84e09e000000 Time:2026-12-05T12:47:15.1817196Z</Mes
- log unknown: .github/workflows/ci-job-tool-fallback.yaml::tool-fallback::id:crane-primary::1: run 47233412600 job 144718077468 step 50 (0 s): HTTP 404 on repos/cybermonklabs/legion/actions/jobs/144718077468/logs: ﻿<?xml version="1.0" encoding="utf-8"?><Error><Code>BlobNotFound</Code><Message>The specified blob does not exist. RequestId:2964514d-c01e-0066-12b6-84d7a4000000 Time:2026-12-05T12:47:14.0148124Z</Mes
- log unknown: .github/workflows/ci-job-tool-fallback.yaml::tool-fallback::id:crane-second-source::1: run 47233412600 job 144718077468 step 53 (2 s): HTTP 404 on repos/cybermonklabs/legion/actions/jobs/144718077468/logs: ﻿<?xml version="1.0" encoding="utf-8"?><Error><Code>BlobNotFound</Code><Message>The specified blob does not exist. RequestId:2964514d-c01e-0066-12b6-84d7a4000000 Time:2026-12-05T12:47:14.0148124Z</Mes
- log unknown: .github/workflows/ci-job-tool-fallback.yaml::tool-fallback::id:changie-primary::1: run 47232847895 job 144716455257 step 59 (1 s): HTTP 404 on repos/cybermonklabs/legion/actions/jobs/144716455257/logs: ﻿<?xml version="1.0" encoding="utf-8"?><Error><Code>BlobNotFound</Code><Message>The specified blob does not exist. RequestId:8bf4affa-e01e-0067-3ab6-84e09e000000 Time:2026-12-05T12:47:15.1817196Z</Mes
- log unknown: .github/workflows/ci-job-tool-fallback.yaml::tool-fallback::id:changie-primary::1: run 47233412600 job 144718077468 step 56 (0 s): HTTP 404 on repos/cybermonklabs/legion/actions/jobs/144718077468/logs: ﻿<?xml version="1.0" encoding="utf-8"?><Error><Code>BlobNotFound</Code><Message>The specified blob does not exist. RequestId:2964514d-c01e-0066-12b6-84d7a4000000 Time:2026-12-05T12:47:14.0148124Z</Mes
- log unknown: .github/workflows/ci-job-tool-fallback.yaml::tool-fallback::id:changie-second-source::1: run 47233412600 job 144718077468 step 59 (2 s): HTTP 404 on repos/cybermonklabs/legion/actions/jobs/144718077468/logs: ﻿<?xml version="1.0" encoding="utf-8"?><Error><Code>BlobNotFound</Code><Message>The specified blob does not exist. RequestId:2964514d-c01e-0066-12b6-84d7a4000000 Time:2026-12-05T12:47:14.0148124Z</Mes
- log unknown: .github/workflows/ci-job-tool-fallback.yaml::tool-fallback::id:jj-second-source::1: run 47233412600 job 144718077468 step 63 (11 s): HTTP 404 on repos/cybermonklabs/legion/actions/jobs/144718077468/logs: ﻿<?xml version="1.0" encoding="utf-8"?><Error><Code>BlobNotFound</Code><Message>The specified blob does not exist. RequestId:2964514d-c01e-0066-12b6-84d7a4000000 Time:2026-12-05T12:47:14.0148124Z</Mes
- log unknown: .github/workflows/ci-job-tool-fallback.yaml::tool-fallback::id:bun-primary::1: run 47233412600 job 144718077468 step 67 (1 s): HTTP 404 on repos/cybermonklabs/legion/actions/jobs/144718077468/logs: ﻿<?xml version="1.0" encoding="utf-8"?><Error><Code>BlobNotFound</Code><Message>The specified blob does not exist. RequestId:2964514d-c01e-0066-12b6-84d7a4000000 Time:2026-12-05T12:47:14.0148124Z</Mes
- log unknown: .github/workflows/ci-job-tool-fallback.yaml::tool-fallback::id:bun-second-source::1: run 47233412600 job 144718077468 step 71 (30 s): HTTP 404 on repos/cybermonklabs/legion/actions/jobs/144718077468/logs: ﻿<?xml version="1.0" encoding="utf-8"?><Error><Code>BlobNotFound</Code><Message>The specified blob does not exist. RequestId:2964514d-c01e-0066-12b6-84d7a4000000 Time:2026-12-05T12:47:14.0148124Z</Mes
- log unknown: .github/workflows/ci-job-tool-fallback.yaml::tool-fallback::id:elan-primary::1: run 47233412600 job 144718077468 step 75 (1 s): HTTP 404 on repos/cybermonklabs/legion/actions/jobs/144718077468/logs: ﻿<?xml version="1.0" encoding="utf-8"?><Error><Code>BlobNotFound</Code><Message>The specified blob does not exist. RequestId:2964514d-c01e-0066-12b6-84d7a4000000 Time:2026-12-05T12:47:14.0148124Z</Mes
- log unknown: .github/workflows/ci-job-tool-fallback.yaml::tool-fallback::id:elan-second-source::1: run 47233412600 job 144718077468 step 79 (1 s): HTTP 404 on repos/cybermonklabs/legion/actions/jobs/144718077468/logs: ﻿<?xml version="1.0" encoding="utf-8"?><Error><Code>BlobNotFound</Code><Message>The specified blob does not exist. RequestId:2964514d-c01e-0066-12b6-84d7a4000000 Time:2026-12-05T12:47:14.0148124Z</Mes
- log unknown: .github/workflows/ci-job-tool-fallback.yaml::tool-fallback::id:uv-primary::1: run 47233412600 job 144718077468 step 82 (1 s): HTTP 404 on repos/cybermonklabs/legion/actions/jobs/144718077468/logs: ﻿<?xml version="1.0" encoding="utf-8"?><Error><Code>BlobNotFound</Code><Message>The specified blob does not exist. RequestId:2964514d-c01e-0066-12b6-84d7a4000000 Time:2026-12-05T12:47:14.0148124Z</Mes
- log unknown: .github/workflows/ci-job-tool-fallback.yaml::tool-fallback::id:uv-primary::1: run 47232847895 job 144716455257 step 85 (1 s): HTTP 404 on repos/cybermonklabs/legion/actions/jobs/144716455257/logs: ﻿<?xml version="1.0" encoding="utf-8"?><Error><Code>BlobNotFound</Code><Message>The specified blob does not exist. RequestId:8bf4affa-e01e-0067-3ab6-84e09e000000 Time:2026-12-05T12:47:15.1817196Z</Mes
- log unknown: .github/workflows/ci-job-tool-fallback.yaml::tool-fallback::id:uv-second-source::1: run 47233412600 job 144718077468 step 85 (1 s): HTTP 404 on repos/cybermonklabs/legion/actions/jobs/144718077468/logs: ﻿<?xml version="1.0" encoding="utf-8"?><Error><Code>BlobNotFound</Code><Message>The specified blob does not exist. RequestId:2964514d-c01e-0066-12b6-84d7a4000000 Time:2026-12-05T12:47:14.0148124Z</Mes
- log unknown: .github/workflows/ci-job-tool-fallback.yaml::tool-fallback::id:pulumi-docker-primary::1: run 47233412600 job 144718077468 step 88 (1 s): HTTP 404 on repos/cybermonklabs/legion/actions/jobs/144718077468/logs: ﻿<?xml version="1.0" encoding="utf-8"?><Error><Code>BlobNotFound</Code><Message>The specified blob does not exist. RequestId:2964514d-c01e-0066-12b6-84d7a4000000 Time:2026-12-05T12:47:14.0148124Z</Mes
- log unknown: .github/workflows/ci-job-tool-fallback.yaml::tool-fallback::id:pulumi-docker-second-source::1: run 47233412600 job 144718077468 step 91 (1 s): HTTP 404 on repos/cybermonklabs/legion/actions/jobs/144718077468/logs: ﻿<?xml version="1.0" encoding="utf-8"?><Error><Code>BlobNotFound</Code><Message>The specified blob does not exist. RequestId:2964514d-c01e-0066-12b6-84d7a4000000 Time:2026-12-05T12:47:14.0148124Z</Mes
- log unknown: .github/workflows/ci-job-tool-fallback.yaml::tool-fallback::id:pulumi-cli-primary::1: run 47232847895 job 144716455257 step 97 (2 s): HTTP 404 on repos/cybermonklabs/legion/actions/jobs/144716455257/logs: ﻿<?xml version="1.0" encoding="utf-8"?><Error><Code>BlobNotFound</Code><Message>The specified blob does not exist. RequestId:8bf4affa-e01e-0067-3ab6-84e09e000000 Time:2026-12-05T12:47:15.1817196Z</Mes
- log unknown: .github/workflows/ci-job-tool-fallback.yaml::tool-fallback::id:pulumi-cli-primary::1: run 47233412600 job 144718077468 step 94 (1 s): HTTP 404 on repos/cybermonklabs/legion/actions/jobs/144718077468/logs: ﻿<?xml version="1.0" encoding="utf-8"?><Error><Code>BlobNotFound</Code><Message>The specified blob does not exist. RequestId:2964514d-c01e-0066-12b6-84d7a4000000 Time:2026-12-05T12:47:14.0148124Z</Mes
- log unknown: .github/workflows/ci-job-tool-fallback.yaml::tool-fallback::id:pulumi-cli-second-source::1: run 47233412600 job 144718077468 step 97 (2 s): HTTP 404 on repos/cybermonklabs/legion/actions/jobs/144718077468/logs: ﻿<?xml version="1.0" encoding="utf-8"?><Error><Code>BlobNotFound</Code><Message>The specified blob does not exist. RequestId:2964514d-c01e-0066-12b6-84d7a4000000 Time:2026-12-05T12:47:14.0148124Z</Mes
- log unknown: .github/workflows/ci-job-tool-fallback.yaml::tool-fallback::id:helm-primary::1: run 47232847895 job 144716455257 step 103 (2 s): HTTP 404 on repos/cybermonklabs/legion/actions/jobs/144716455257/logs: ﻿<?xml version="1.0" encoding="utf-8"?><Error><Code>BlobNotFound</Code><Message>The specified blob does not exist. RequestId:8bf4affa-e01e-0067-3ab6-84e09e000000 Time:2026-12-05T12:47:15.1817196Z</Mes
- log unknown: .github/workflows/ci-job-tool-fallback.yaml::tool-fallback::id:helm-primary::1: run 47233412600 job 144718077468 step 100 (0 s): HTTP 404 on repos/cybermonklabs/legion/actions/jobs/144718077468/logs: ﻿<?xml version="1.0" encoding="utf-8"?><Error><Code>BlobNotFound</Code><Message>The specified blob does not exist. RequestId:2964514d-c01e-0066-12b6-84d7a4000000 Time:2026-12-05T12:47:14.0148124Z</Mes
- log unknown: .github/workflows/ci-job-tool-fallback.yaml::tool-fallback::id:helm-second-source::1: run 47233412600 job 144718077468 step 103 (1 s): HTTP 404 on repos/cybermonklabs/legion/actions/jobs/144718077468/logs: ﻿<?xml version="1.0" encoding="utf-8"?><Error><Code>BlobNotFound</Code><Message>The specified blob does not exist. RequestId:2964514d-c01e-0066-12b6-84d7a4000000 Time:2026-12-05T12:47:14.0148124Z</Mes
- log unknown: .github/workflows/ci-job-tool-fallback.yaml::tool-fallback::id:gotestsum-primary::1: run 47232847895 job 144716455257 step 109 (2 s): HTTP 404 on repos/cybermonklabs/legion/actions/jobs/144716455257/logs: ﻿<?xml version="1.0" encoding="utf-8"?><Error><Code>BlobNotFound</Code><Message>The specified blob does not exist. RequestId:8bf4affa-e01e-0067-3ab6-84e09e000000 Time:2026-12-05T12:47:15.1817196Z</Mes
- log unknown: .github/workflows/ci-job-tool-fallback.yaml::tool-fallback::id:gotestsum-primary::1: run 47233412600 job 144718077468 step 106 (0 s): HTTP 404 on repos/cybermonklabs/legion/actions/jobs/144718077468/logs: ﻿<?xml version="1.0" encoding="utf-8"?><Error><Code>BlobNotFound</Code><Message>The specified blob does not exist. RequestId:2964514d-c01e-0066-12b6-84d7a4000000 Time:2026-12-05T12:47:14.0148124Z</Mes
- log unknown: .github/workflows/ci-job-tool-fallback.yaml::tool-fallback::id:gotestsum-second-source::1: run 47233412600 job 144718077468 step 109 (1 s): HTTP 404 on repos/cybermonklabs/legion/actions/jobs/144718077468/logs: ﻿<?xml version="1.0" encoding="utf-8"?><Error><Code>BlobNotFound</Code><Message>The specified blob does not exist. RequestId:2964514d-c01e-0066-12b6-84d7a4000000 Time:2026-12-05T12:47:14.0148124Z</Mes

## Every step and its limit

One row per step, tab-separated, from the TSV `limits` wrote (its `# log dropped` notes left out).

```tsv
limit_minutes	workflow	job	step	display_name	rule	fallback	samples	longest_seconds	longest_run	longest_job	job_limit	frozen_bun_b	arithmetic
2	browser-image.yaml	build	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	1270	42	46919870280	143601788966	3	-	1.5 × 42 s
2	browser-image.yaml	build	2	Run ./.github/actions/install-crane	bounded other work	none	1251	2	46078742404	140772734827	3	-	190 s (one fetch) + 1.5 × 2 s
2	browser-image.yaml	build	4	Decide whether to publish	bounded other work	none	1251	27	47089740641	144197862305	3	-	60 s + 1.5 × 27 s
2	browser-image.yaml	build	5	Run docker/setup-buildx-action@f87e5991a6d7451dcb8d9637bfbc97413f497069	1.5x	none	66	16	46649998956	142655338969	3	-	1.5 × 16 s
2	browser-image.yaml	build	8	Tag and record the image this run leaves	bounded other work	none	1242	22	46936879492	143669424906	3	-	80 s + 1.5 × 22 s
2	browser-image.yaml	build	9	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	1274	41	46665293295	142713525163	3	-	1.5 × 41 s
2	ci-caches-changes.yaml	fill	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	441	38	46959910884	143744673086	15	-	1.5 × 38 s
2	ci-caches-changes.yaml	fill	6	Run actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9	1.5x	none	441	1	46957950662	143737487371	15	-	1.5 × 1 s
6	ci-caches-changes.yaml	fill	7	Run .github/scripts/go-install-archive.sh packages/daemon/go.mod	bounded other work	none	441	6	46320966233	141528739376	15	-	320 s + 1.5 × 6 s
4	ci-caches-changes.yaml	fill	8	Run ./.github/actions/setup-bun	bounded other work	none	441	4	46717824520	142894677615	15	-	190 s + 1.5 × 4 s
4	ci-caches-changes.yaml	fill	9	Run bun install --frozen-lockfile	bounded alone	none	441	361	47070470260	144128272469	15	95	2 × (95 + 5) + 10 s
2	ci-caches-changes.yaml	superseded	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	441	8	46501486779	142148190662	5	-	1.5 × 8 s
2	ci-caches.yaml	daemon	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	734	32	47063646367	144110759518	90	-	1.5 × 32 s
2	ci-caches.yaml	daemon	2	Run actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e	1.5x	none	734	29	46230803458	141246503592	90	-	1.5 × 29 s
3	ci-caches.yaml	daemon	3	Run actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9	1.5x	none	734	100	46230803458	141246503592	90	-	1.5 × 100 s
2	ci-caches.yaml	notices	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	367	32	47157263646	144453801972	90	-	1.5 × 32 s
2	ci-caches.yaml	notices	2	Run actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e	1.5x	none	367	12	46094959831	140824549384	90	-	1.5 × 12 s
5	ci-caches.yaml	notices	3	Run actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9	1.5x	none	367	183	47369487322	145168207261	90	-	1.5 × 183 s
12	ci-caches.yaml	notices	5	Write every Go release archive's third-party notices and cross-build the commands	1.5x	none	367	460	47304896110	144945286684	90	-	1.5 × 460 s
2	ci-caches.yaml	envoy	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	734	36	46672845588	142739429541	10	-	1.5 × 36 s
2	ci-caches.yaml	envoy	2	Run actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e	1.5x	none	734	57	47351470361	145106462667	10	-	1.5 × 57 s
2	ci-caches.yaml	envoy	3	Run actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9	1.5x	none	734	12	46119093721	140899732256	10	-	1.5 × 12 s
2	ci-caches.yaml	envoy-test	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	734	39	46965513797	143765220972	30	-	1.5 × 39 s
2	ci-caches.yaml	envoy-test	2	Run actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e	1.5x	none	734	22	46823463290	143262626834	30	-	1.5 × 22 s
2	ci-caches.yaml	envoy-test	3	Run actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9	1.5x	none	734	56	46823463290	143262626834	30	-	1.5 × 56 s
2	ci-caches.yaml	envoy-smoke	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	343	37	46650092700	142651638401	30	-	1.5 × 37 s
2	ci-caches.yaml	envoy-smoke	2	Run actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e	1.5x	none	343	11	46869645559	143422336154	30	-	1.5 × 11 s
2	ci-caches.yaml	envoy-smoke	3	Run actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9	1.5x	none	343	37	46708322582	142860551850	30	-	1.5 × 37 s
2	ci-caches.yaml	envoy-race	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	367	28	46576031666	142405470928	20	-	1.5 × 28 s
2	ci-caches.yaml	envoy-race	2	Run actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e	1.5x	none	367	13	46893689089	143513844011	20	-	1.5 × 13 s
2	ci-caches.yaml	envoy-race	3	Run actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9	1.5x	none	367	49	46758319594	143039875336	20	-	1.5 × 49 s
2	ci-caches.yaml	envoy-darwin-vet	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	367	32	47154194092	144430934816	30	-	1.5 × 32 s
2	ci-caches.yaml	envoy-darwin-vet	2	Run actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e	1.5x	none	367	15	46917562330	143589685655	30	-	1.5 × 15 s
2	ci-caches.yaml	envoy-darwin-vet	3	Run actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9	1.5x	none	367	12	46817219539	143241762636	30	-	1.5 × 12 s
2	ci-caches.yaml	envoy-darwin-vet	4	Run actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9	1.5x	none	367	42	46957950572	143738559819	30	-	1.5 × 42 s
2	ci-caches.yaml	browser-binaries	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	282	35	47369487322	145168207839	20	-	1.5 × 35 s
2	ci-caches.yaml	browser-binaries	2	Run actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e	1.5x	none	282	13	46232295019	141250559823	20	-	1.5 × 13 s
2	ci-caches.yaml	browser-binaries	3	Run actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9	1.5x	none	282	21	46363562222	141663942896	20	-	1.5 × 21 s
2	ci-caches.yaml	refill-superseded	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	3928	11	46808783536	143218517353	5	-	1.5 × 11 s
2	ci-caches.yaml	architecture-check	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	367	30	46729676364	142940449338	15	-	1.5 × 30 s
2	ci-caches.yaml	architecture-check	2	Fill the architecture-check action's cache and check main's notes	1.5x	none	367	24	46672845588	142739429448	15	-	1.5 × 24 s
3	ci-caches.yaml	spec-check	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	367	115	46957950572	143738559773	15	-	1.5 × 115 s
2	ci-caches.yaml	spec-check	2	Fill the spec-check action's cache and check main's spec files	1.5x	none	367	22	46893684755	143504247091	15	-	1.5 × 22 s
2	ci-caches.yaml	envoy-infra	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	734	32	47157263646	144453801907	45	-	1.5 × 32 s
2	ci-caches.yaml	envoy-infra	2	Run actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e	1.5x	none	734	40	47130253811	144345641499	45	-	1.5 × 40 s
2	ci-caches.yaml	envoy-infra	3	Run actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9	1.5x	none	734	1	46574402161	142393965062	45	-	1.5 × 1 s
2	ci-caches.yaml	envoy-infra-superseded	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	10	3	47304896110	144956114267	5	-	1.5 × 3 s
15	ci-caches.yaml	dispatch-builds	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	514	589	47052206093	144066664788	30	-	1.5 × 589 s
4	ci-caches.yaml	dispatch-builds	2	Run actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e	1.5x	none	514	150	47030291637	143993199212	30	-	1.5 × 150 s
4	ci-caches.yaml	dispatch-builds	3	Run ./.github/actions/setup-bun	bounded other work	none	514	5	46078477984	140772465845	30	-	190 s + 1.5 × 5 s
2	ci-caches.yaml	dispatch-builds	4	Resolve the previous build's commit	1.5x	none	514	1	47282156286	144870100882	30	-	1.5 × 1 s
2	ci-caches.yaml	dispatch-builds	5	Run actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9	1.5x	none	514	1	46056308929	140699528419	30	-	1.5 × 1 s
9	ci-caches.yaml	dispatch-builds	6	Build the previous build	bounded other work	none	170	193	46078477984	140772465845	30	-	200 s + 1.5 × 193 s
2	ci-caches.yaml	dispatch-builds	9	Run actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9	1.5x	none	514	1	46574402161	142393964801	30	-	1.5 × 1 s
6	ci-caches.yaml	dispatch-builds	10	Build the first-rollout build	bounded other work	30-day	8	77	45745378673	139660454392	30	-	200 s + 1.5 × 77 s
2	ci-caches.yaml	dispatch-builds-superseded	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	1028	5	46954479171	143730757658	5	-	1.5 × 5 s
2	ci-caches.yaml	elan	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	367	30	46741434015	142979369012	30	-	1.5 × 30 s
2	ci-caches.yaml	elan	2	Run actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9	1.5x	none	367	1	46056308929	140699528455	30	-	1.5 × 1 s
7	ci-caches.yaml	elan	3	Run ./.github/actions/install-elan	bounded other work	30-day	20	2	44348716140	134958116292	30	-	380 s + 1.5 × 2 s
2	ci-job-airlock-lean.yaml	airlock-lean	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	1776	55	47052953908	144071332519	20	-	1.5 × 55 s
2	ci-job-airlock-lean.yaml	airlock-lean	2	Run actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e	1.5x	none	1665	20	46411510924	141826756223	20	-	1.5 × 20 s
8	ci-job-airlock-lean.yaml	airlock-lean	3	Install gotestsum	bounded other work	none	1562	65	46478825713	142065335273	20	-	380 s + 1.5 × 65 s
2	ci-job-airlock-lean.yaml	airlock-lean	4	Run actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9	1.5x	none	1768	69	46797933444	143177135707	20	-	1.5 × 69 s
7	ci-job-airlock-lean.yaml	airlock-lean	5	Run ./.github/actions/install-elan	bounded other work	none	1768	1	47055377050	144081254563	20	-	380 s + 1.5 × 1 s
3	ci-job-broker-client.yaml	broker-client	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	6059	84	46936041217	143658877764	10	-	1.5 × 84 s
5	ci-job-broker-client.yaml	broker-client	2	Run ./.github/actions/setup-bun	bounded other work	none	6044	57	47292680346	144917900913	10	-	190 s + 1.5 × 57 s
4	ci-job-broker-client.yaml	broker-client	3	Run bun install --frozen-lockfile	bounded alone	none	5996	362	46941486077	143683269428	10	90	2 × (90 + 5) + 10 s
2	ci-job-broker-multiprocess.yaml	broker-multiprocess	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	6599	72	46187761333	141112575094	30	-	1.5 × 72 s
3	ci-job-broker-multiprocess.yaml	broker-multiprocess	2	Run actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e	1.5x	none	6594	95	46512553402	142206075452	30	-	1.5 × 95 s
7	ci-job-broker-multiprocess.yaml	broker-multiprocess	3	Install gotestsum	bounded other work	none	5744	10	46119345842	140900370190	30	-	380 s + 1.5 × 10 s
2	ci-job-broker-multiprocess.yaml	broker-multiprocess	4	Read the service's settings back	1.5x	none	6591	5	47297390913	144926312645	30	-	1.5 × 5 s
3	ci-job-ci-filters.yaml	ci-filters	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	12163	90	46939257071	143673848977	10	-	1.5 × 90 s
2	ci-job-ci-filters.yaml	ci-filters	2	Run actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e	1.5x	none	12155	35	46723168295	142919967828	10	-	1.5 × 35 s
2	ci-job-ci-images.yaml	ci-images	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	1856	56	47043950563	144066597463	25	-	1.5 × 56 s
8	ci-job-ci-images.yaml	ci-images	2	Run ./.github/actions/install-crane	bounded other work	none	1856	64	46271475540	141379108149	25	-	380 s + 1.5 × 64 s
9	ci-job-ci-images.yaml	ci-images	4	Copy every image the package does not hold	bounded other work	none	1824	277	46936041217	143658872892	25	-	120 s + 1.5 × 277 s
4	ci-job-ci-images.yaml	ci-images	5	Check the package holds every row of .github/ci-images.yaml	bounded other work	none	1770	58	46939950472	143681403375	25	-	120 s + 1.5 × 58 s
2	ci-job-ci-images.yaml	ci-images	6	Fill the copy of every tool asset the package does not hold	1.5x	none	1757	71	46819118834	143252444064	25	-	1.5 × 71 s
3	ci-job-claude-envoy.yaml	claude-envoy	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	7153	82	46936033300	143658822479	12	-	1.5 × 82 s
4	ci-job-claude-envoy.yaml	claude-envoy	2	Run ./.github/actions/setup-bun	bounded other work	none	7152	14	47248537203	144769802892	12	-	190 s + 1.5 × 14 s
11	ci-job-claude-envoy.yaml	claude-envoy	3	Run ./.github/actions/install-claude-code	1.5x	none	7152	512	47037307312	144019054195	12	-	1.5 × 512 s
4	ci-job-claude-envoy.yaml	claude-envoy	4	Run bun install --frozen-lockfile	bounded alone	none	7089	362	47073662432	144140597391	12	90	2 × (90 + 5) + 10 s
2	ci-job-claude-envoy.yaml	claude-envoy	8	Put the checked build into CI's checkout for the pack	1.5x	none	7098	5	46405465258	141806040312	12	-	1.5 × 5 s
5	ci-job-claude-envoy.yaml	claude-envoy	9	Pre-pull the NATS image the reply-grant row runs	bounded other work	none	7096	83	46660243505	142691561082	12	-	120 s + 1.5 × 83 s
3	ci-job-claude-envoy.yaml	claude-envoy	10	Install zsh	bounded other work	none	7019	67	47182395834	144534721615	12	-	44 s + 1.5 × 67 s
2	ci-job-claude-envoy.yaml	private-names	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	6428	14	47072034544	144140983225	10	-	1.5 × 14 s
5	ci-job-claude-envoy.yaml	private-names	2	Run ./.github/actions/private-names-packed-plugin	1.5x	none	3320	182	46722395606	142925884343	10	-	1.5 × 182 s
2	ci-job-conflicts-script.yaml	conflicts-script	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	3080	54	47043990984	144039540414	360	-	1.5 × 54 s
4	ci-job-conflicts-script.yaml	conflicts-script	2	Run ./.github/actions/setup-bun	bounded other work	none	3067	8	47037736368	144023784773	360	-	190 s + 1.5 × 8 s
4	ci-job-conflicts-script.yaml	conflicts-script	3	Run bun install --frozen-lockfile	bounded alone	none	3021	362	47202954469	144615204763	360	90	2 × (90 + 5) + 10 s
2	ci-job-contracts.yaml	contracts	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	6378	74	47051662926	144067063150	10	-	1.5 × 74 s
4	ci-job-contracts.yaml	contracts	2	Run ./.github/actions/setup-bun	bounded other work	none	6363	7	46509247562	142174368569	10	-	190 s + 1.5 × 7 s
4	ci-job-contracts.yaml	contracts	3	Run bun install --frozen-lockfile	bounded alone	none	6314	558	46856737875	143377530566	10	90	2 × (90 + 5) + 10 s
9	ci-job-contracts.yaml	contracts	5	Run ./.github/actions/install-jj	bounded other work	none	6350	10	46205485541	141169952848	10	-	525 s + 1.5 × 10 s
2	ci-job-daemon-go.yaml	daemon-go-legs	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	17465	79	47053026436	144072297494	88	-	1.5 × 79 s
3	ci-job-daemon-go.yaml	daemon-go-legs	2	Run actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e	1.5x	none	17450	102	46110809525	140873900162	88	-	1.5 × 102 s
7	ci-job-daemon-go.yaml	daemon-go-legs	3	Install gotestsum	bounded other work	none	14970	16	46142862726	140972705651	88	-	380 s + 1.5 × 16 s
9	ci-job-daemon-go.yaml	daemon-go-legs	4	Run actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9	1.5x	none	17374	321	46110809525	140873900162	88	-	1.5 × 321 s
9	ci-job-daemon-go.yaml	daemon-go-legs	5	Install tmux	bounded other work	none	17324	54	46691555195	142803911683	88	-	420 s + 1.5 × 54 s
12	ci-job-daemon-go.yaml	daemon-go-legs	6	Run ./.github/actions/install-jj	bounded other work	none	17331	67	46753680377	143024011818	88	-	570 s + 1.5 × 67 s
4	ci-job-daemon-go.yaml	daemon-go-legs	7	Run ./.github/actions/install-omp	bounded other work	none	17320	31	47083141954	144172555845	88	-	190 s + 1.5 × 31 s
7	ci-job-daemon-go.yaml	daemon-go-legs	8	Run ./.github/actions/install-uv	bounded other work	none	17317	13	47083141954	144172555845	88	-	380 s + 1.5 × 13 s
8	ci-job-daemon-go.yaml	daemon-go-legs	9	Pull the NATS and PgBouncer test container images	bounded other work	none	17258	214	46602421382	142489622855	88	-	120 s + 1.5 × 214 s
2	ci-job-daemon-go.yaml	daemon-go-legs	10	Read the service's settings back	1.5x	none	17264	1	46172999207	141066162741	88	-	1.5 × 1 s
6	ci-job-daemon-go.yaml	daemon-go-legs	12	Pull the PostgreSQL 16 test container image	bounded other work	none	5046	125	46815911420	143242611864	88	-	120 s + 1.5 × 125 s
2	ci-job-daemon-go.yaml	daemon-go-legs	14	Stamp HEAD's contract entries in main's merge order	1.5x	none	5164	25	46715052007	142895776419	88	-	1.5 × 25 s
2	ci-job-daemon-go.yaml	daemon-go-legs	17	Forced-order tests of the daemon on the hooked nats-server the module links	1.5x	none	5254	46	46915513806	143586102065	88	-	1.5 × 46 s
2	ci-job-daemon-go.yaml	daemon-go-legs	18	Forced-order tests of the daemon on the hooked nats-server v2.15.3	1.5x	none	1932	43	47297379298	144926742204	88	-	1.5 × 43 s
2	ci-job-daemon-go.yaml	daemon-go-legs	19	Stage 1 live proof	1.5x	none	5242	27	47346327946	145095554734	88	-	1.5 × 27 s
3	ci-job-daemon-go.yaml	daemon-go-race-legs	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	23256	102	46958218251	143741684902	75	-	1.5 × 102 s
3	ci-job-daemon-go.yaml	daemon-go-race-legs	2	Run actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e	1.5x	none	23224	90	46039311261	140643847506	75	-	1.5 × 90 s
8	ci-job-daemon-go.yaml	daemon-go-race-legs	3	Install gotestsum	bounded other work	none	19925	64	46747892973	143003172191	75	-	380 s + 1.5 × 64 s
7	ci-job-daemon-go.yaml	daemon-go-race-legs	4	Run actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9	1.5x	none	23135	280	47194863869	144592002038	75	-	1.5 × 280 s
2	ci-job-daemon-go.yaml	daemon-go-race-legs	5	Read the service's settings back	1.5x	none	23133	5	47170893180	144508351335	75	-	1.5 × 5 s
9	ci-job-daemon-go.yaml	daemon-go-race-legs	7	Install tmux	bounded other work	none	23056	53	47365608429	145165131022	75	-	420 s + 1.5 × 53 s
9	ci-job-daemon-go.yaml	daemon-go-race-legs	8	Install PostgreSQL 18 and pgvector (the launcher's TestPGDisk tests)	bounded other work	none	2694	253	46645126943	142635916193	75	-	160 s + 1.5 × 253 s
12	ci-job-daemon-go.yaml	daemon-go-race-legs	9	Run ./.github/actions/install-jj	bounded other work	none	23054	67	46753680377	143024011969	75	-	570 s + 1.5 × 67 s
4	ci-job-daemon-go.yaml	daemon-go-race-legs	10	Run ./.github/actions/install-omp	bounded other work	none	23047	17	46206063156	141171353300	75	-	190 s + 1.5 × 17 s
6	ci-job-daemon-go.yaml	daemon-go-race-legs	11	Pull the NATS test container images	bounded other work	none	3425	135	46856100267	143373854685	75	-	120 s + 1.5 × 135 s
2	ci-job-dispatch-memory.yaml	dispatch-memory	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	3110	53	46936086666	143658774203	75	-	1.5 × 53 s
2	ci-job-dispatch-memory.yaml	dispatch-memory	2	Run actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e	1.5x	none	3108	15	46934202692	143651411574	75	-	1.5 × 15 s
7	ci-job-dispatch-memory.yaml	dispatch-memory	3	Install gotestsum	bounded other work	none	2581	10	46119345842	140900370044	75	-	380 s + 1.5 × 10 s
3	ci-job-dispatch-memory.yaml	dispatch-memory	4	Run actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9	1.5x	none	3100	96	46685205630	142786176020	75	-	1.5 × 96 s
2	ci-job-dispatch-memory.yaml	dispatch-memory	5	Read the service's settings back	1.5x	none	3100	2	46505966404	142173003226	75	-	1.5 × 2 s
2	ci-job-dispatch-multiprocess.yaml	dispatch-multiprocess	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	3201	71	47052131730	144067990702	30	-	1.5 × 71 s
2	ci-job-dispatch-multiprocess.yaml	dispatch-multiprocess	2	Run actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e	1.5x	none	3198	21	46129216632	140930657635	30	-	1.5 × 21 s
7	ci-job-dispatch-multiprocess.yaml	dispatch-multiprocess	3	Install gotestsum	bounded other work	none	2666	10	46149675463	140993534297	30	-	380 s + 1.5 × 10 s
3	ci-job-dispatch-multiprocess.yaml	dispatch-multiprocess	4	Run actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9	1.5x	none	3191	86	46967013008	143776615319	30	-	1.5 × 86 s
2	ci-job-dispatch-multiprocess.yaml	dispatch-multiprocess	5	Read the service's settings back	1.5x	none	3191	6	46966728059	143778057276	30	-	1.5 × 6 s
2	ci-job-dispatch-two-builds.yaml	dispatch-two-builds	1	Check out the change, first try	1.5x	none	4651	62	46936196675	143659270201	45	-	1.5 × 62 s
2	ci-job-dispatch-two-builds.yaml	dispatch-two-builds	4	Check out again, after a first attempt that did not complete	1.5x	after-a-cut step-kind actions/checkout	0	-	-	-	45	-	1.5 × 58 s (actions/checkout, the spec's table)
2	ci-job-dispatch-two-builds.yaml	dispatch-two-builds	5	Fetch main's history and the release tags, without their files	1.5x	none	4649	20	46935816404	143659548531	45	-	1.5 × 20 s
3	ci-job-dispatch-two-builds.yaml	dispatch-two-builds	6	Run actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e	1.5x	none	4641	105	46616270279	142535352556	45	-	1.5 × 105 s
7	ci-job-dispatch-two-builds.yaml	dispatch-two-builds	7	Install gotestsum	bounded other work	none	3807	16	46142865490	140972750906	45	-	380 s + 1.5 × 16 s
8	ci-job-dispatch-two-builds.yaml	dispatch-two-builds	8	Run actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9	1.5x	none	4626	305	46199944165	141151766349	45	-	1.5 × 305 s
4	ci-job-dispatch-two-builds.yaml	dispatch-two-builds	9	Run ./.github/actions/setup-bun	bounded other work	none	4623	25	46770656021	143083702769	45	-	190 s + 1.5 × 25 s
4	ci-job-dispatch-two-builds.yaml	dispatch-two-builds	10	Run bun install --frozen-lockfile	bounded alone	none	4616	1023	46831360900	143289683517	45	90	2 × (90 + 5) + 10 s
2	ci-job-dispatch-two-builds.yaml	dispatch-two-builds	11	Resolve the previous build's commit	1.5x	none	4616	6	46616270279	142535352556	45	-	1.5 × 6 s
2	ci-job-dispatch-two-builds.yaml	dispatch-two-builds	12	Restore the previous build	1.5x	none	4616	27	46869545934	143420913764	45	-	1.5 × 27 s
7	ci-job-dispatch-two-builds.yaml	dispatch-two-builds	13	Build the previous build	bounded other work	none	4596	118	46825512192	143269853482	45	-	200 s + 1.5 × 118 s
2	ci-job-dispatch-two-builds.yaml	dispatch-two-builds	14	Resolve the first-rollout build's commit	1.5x	none	4596	6	47031519791	143999064667	45	-	1.5 × 6 s
2	ci-job-dispatch-two-builds.yaml	dispatch-two-builds	15	Restore the first-rollout build	1.5x	none	4595	15	46503999312	142153182002	45	-	1.5 × 15 s
6	ci-job-dispatch-two-builds.yaml	dispatch-two-builds	16	Build the first-rollout build	bounded other work	none	4588	85	47182621430	144535962467	45	-	200 s + 1.5 × 85 s
2	ci-job-dispatch-two-builds.yaml	dispatch-two-builds	17	Read the service's settings back	1.5x	none	4600	5	47379125847	145226421568	45	-	1.5 × 5 s
4	ci-job-dispatch-two-builds.yaml	dispatch-two-builds	23	Install Playwright Chromium	1.5x	none	4297	121	46205660935	141170117953	45	-	1.5 × 121 s
2	ci-job-dispatch-two-builds.yaml	dispatch-two-builds-same	1	Check out the change, first try	1.5x	none	1708	31	47028708226	143988548339	45	-	1.5 × 31 s
2	ci-job-dispatch-two-builds.yaml	dispatch-two-builds-same	4	Check out again, after a first attempt that did not complete	1.5x	after-a-cut step-kind actions/checkout	0	-	-	-	45	-	1.5 × 58 s (actions/checkout, the spec's table)
2	ci-job-dispatch-two-builds.yaml	dispatch-two-builds-same	5	Fetch main's history and the release tags, without their files	1.5x	none	1706	16	47005730355	143914399719	45	-	1.5 × 16 s
2	ci-job-dispatch-two-builds.yaml	dispatch-two-builds-same	6	Run actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e	1.5x	none	1703	35	47121614813	144312475315	45	-	1.5 × 35 s
7	ci-job-dispatch-two-builds.yaml	dispatch-two-builds-same	7	Install gotestsum	bounded other work	none	1592	2	46457261143	141993158706	45	-	380 s + 1.5 × 2 s
3	ci-job-dispatch-two-builds.yaml	dispatch-two-builds-same	8	Run actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9	1.5x	none	1696	91	46064703364	140727364239	45	-	1.5 × 91 s
4	ci-job-dispatch-two-builds.yaml	dispatch-two-builds-same	9	Run ./.github/actions/setup-bun	bounded other work	none	1696	7	46284413565	141421946673	45	-	190 s + 1.5 × 7 s
4	ci-job-dispatch-two-builds.yaml	dispatch-two-builds-same	10	Run bun install --frozen-lockfile	bounded alone	none	1691	1623	46831502470	143289855922	45	90	2 × (90 + 5) + 10 s
7	ci-job-dispatch-two-builds.yaml	dispatch-two-builds-same	11	Build this tree as the previous build	bounded other work	none	1666	111	46600284290	142481196970	45	-	200 s + 1.5 × 111 s
2	ci-job-dispatch-two-builds.yaml	dispatch-two-builds-same	12	Read the service's settings back	1.5x	none	1665	1	46376421779	141705197356	45	-	1.5 × 1 s
3	ci-job-dispatch-ui.yaml	dispatch-ui	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	7284	94	47051735402	144066111854	17	-	1.5 × 94 s
4	ci-job-dispatch-ui.yaml	dispatch-ui	2	Run ./.github/actions/setup-bun	bounded other work	none	7270	14	46748410207	143005427211	17	-	190 s + 1.5 × 14 s
4	ci-job-dispatch-ui.yaml	dispatch-ui	3	Run bun install --frozen-lockfile	bounded alone	none	7224	602	47131274600	144345097687	17	90	2 × (90 + 5) + 10 s
2	ci-job-dispatch-ui.yaml	dispatch-ui-harness	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	6852	70	47052626312	144070029928	15	-	1.5 × 70 s
5	ci-job-dispatch-ui.yaml	dispatch-ui-harness	2	Run ./.github/actions/setup-bun	bounded other work	none	6838	51	47191398732	144565814267	15	-	190 s + 1.5 × 51 s
4	ci-job-dispatch-ui.yaml	dispatch-ui-harness	3	Run bun install --frozen-lockfile	bounded alone	none	6794	842	47064436386	144114515587	15	90	2 × (90 + 5) + 10 s
3	ci-job-dispatch-ui.yaml	dispatch-ui-harness	6	Install zsh	bounded other work	none	6658	68	46710434378	142877234084	15	-	44 s + 1.5 × 68 s
2	ci-job-envoy-client.yaml	envoy-client	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	6711	78	46271151833	141375632909	10	-	1.5 × 78 s
4	ci-job-envoy-client.yaml	envoy-client	2	Run ./.github/actions/setup-bun	bounded other work	none	6697	24	46603550199	142492840101	10	-	190 s + 1.5 × 24 s
4	ci-job-envoy-client.yaml	envoy-client	3	Run bun install --frozen-lockfile	bounded alone	none	6651	542	47019170539	143961299591	10	90	2 × (90 + 5) + 10 s
6	ci-job-envoy-client.yaml	envoy-client	7	Pre-pull the NATS image the credential tests run	bounded other work	none	6674	121	46603035539	142489883654	10	-	120 s + 1.5 × 121 s
2	ci-job-envoy-e2e-local.yaml	envoy-e2e-local	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	7180	45	47044799026	144051892638	10	-	1.5 × 45 s
5	ci-job-envoy-e2e-local.yaml	envoy-e2e-local	2	Run ./.github/actions/setup-bun	bounded other work	none	7178	56	47191478709	144565890810	10	-	190 s + 1.5 × 56 s
4	ci-job-envoy-e2e-local.yaml	envoy-e2e-local	3	Run bun install --frozen-lockfile	bounded alone	none	7131	542	47147214981	144403309188	10	90	2 × (90 + 5) + 10 s
2	ci-job-envoy-e2e-local.yaml	envoy-e2e-local	4	Run actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e	1.5x	none	7160	32	47211235454	144635359498	10	-	1.5 × 32 s
2	ci-job-envoy-e2e-local.yaml	envoy-e2e-local	5	Run actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9	1.5x	none	7159	17	46450228460	141977916217	10	-	1.5 × 17 s
2	ci-job-envoy-e2e-local.yaml	envoy-refill	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	4538	74	46947215599	143700301534	46	-	1.5 × 74 s
2	ci-job-envoy-e2e-local.yaml	envoy-refill	2	Run actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e	1.5x	none	4535	34	46480170863	142075698358	46	-	1.5 × 34 s
2	ci-job-envoy-e2e-local.yaml	envoy-refill	3	Run actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9	1.5x	none	4534	13	47317346894	145004203515	46	-	1.5 × 13 s
14	ci-job-envoy-go-build.yaml	envoy-go-build	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	11423	639	46356944094	141643975230	15	-	1.5 × 639 s
8	ci-job-envoy-go-build.yaml	envoy-go-build	2	Check this repository's architecture notes with the composite action	1.5x	none	11404	302	46892833146	143504205453	15	-	1.5 × 302 s
2	ci-job-envoy-go-build.yaml	envoy-go-build	4	Check this repository's spec files with the composite action	1.5x	none	11393	29	46827706293	143279502344	15	-	1.5 × 29 s
4	ci-job-envoy-go-build.yaml	envoy-go-build	6	Run ./.github/actions/setup-bun	bounded other work	none	11390	9	46119641247	140901271627	15	-	190 s + 1.5 × 9 s
4	ci-job-envoy-go-build.yaml	envoy-go-build	7	Run bun install --frozen-lockfile	bounded alone	none	11367	842	46847971336	143346715106	15	90	2 × (90 + 5) + 10 s
2	ci-job-envoy-go-build.yaml	envoy-go-build	8	Run actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e	1.5x	none	11367	4	46386671029	141743162615	15	-	1.5 × 4 s
8	ci-job-envoy-go-build.yaml	envoy-go-build	9	Install gotestsum	bounded other work	none	9564	63	46732386340	142950602193	15	-	380 s + 1.5 × 63 s
2	ci-job-envoy-go-build.yaml	envoy-go-build	10	Run actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9	1.5x	none	11364	21	47318088838	145007103584	15	-	1.5 × 21 s
2	ci-job-envoy-go-build.yaml	envoy-go-build	22	Check that no migration a database may have run is edited without its replaces line	1.5x	none	1750	65	47364756710	145160683185	15	-	1.5 × 65 s
2	ci-job-envoy-go-build.yaml	envoy-go-build	24	Run actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9	1.5x	none	10902	80	47318088838	145007103584	15	-	1.5 × 80 s
2	ci-job-envoy-go-checks.yaml	envoy-go-checks	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	3666	59	46936617943	143668875409	33	-	1.5 × 59 s
4	ci-job-envoy-go-checks.yaml	envoy-go-checks	2	Run ./.github/actions/setup-bun	bounded other work	none	3666	5	47161648686	144456815216	33	-	190 s + 1.5 × 5 s
4	ci-job-envoy-go-checks.yaml	envoy-go-checks	3	Run bun install --frozen-lockfile	bounded alone	none	3662	542	46932617460	143647060425	33	90	2 × (90 + 5) + 10 s
4	ci-job-envoy-go-checks.yaml	envoy-go-checks	4	Run actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e	1.5x	none	3661	157	46065915686	140731463367	33	-	1.5 × 157 s
2	ci-job-envoy-go-checks.yaml	envoy-go-checks	5	Run actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9	1.5x	none	3661	22	46089668093	140807863213	33	-	1.5 × 22 s
9	ci-job-envoy-go-checks.yaml	envoy-go-checks	7	Run ./.github/actions/install-helm	bounded other work	none	3661	68	46924736866	143617121535	33	-	380 s + 1.5 × 68 s
2	ci-job-envoy-go-claim-model.yaml	envoy-go-claim-model	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	3401	58	46936077108	143658728903	50	-	1.5 × 58 s
2	ci-job-envoy-go-claim-model.yaml	envoy-go-claim-model	2	Run actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e	1.5x	none	3396	76	46817342891	143244702206	50	-	1.5 × 76 s
7	ci-job-envoy-go-claim-model.yaml	envoy-go-claim-model	3	Install gotestsum	bounded other work	none	2845	15	46149672193	140993526368	50	-	380 s + 1.5 × 15 s
6	ci-job-envoy-go-claim-model.yaml	envoy-go-claim-model	4	Run actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9	1.5x	none	3388	225	46249182514	141311089704	50	-	1.5 × 225 s
2	ci-job-envoy-go-claim-model.yaml	envoy-go-claim-model	5	Read the service's settings back	1.5x	none	3389	2	46835371357	143302823700	50	-	1.5 × 2 s
2	ci-job-envoy-go-race-api.yaml	envoy-go-race-api-legs	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	12234	67	46937977266	143670453560	90	-	1.5 × 67 s
8	ci-job-envoy-go-race-api.yaml	envoy-go-race-api-legs	2	Run actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e	1.5x	none	12224	290	47008163487	143923262443	90	-	1.5 × 290 s
2	ci-job-envoy-go-race-api.yaml	envoy-go-race-api-legs	3	Run actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9	1.5x	none	12207	40	47206324515	144618833750	90	-	1.5 × 40 s
2	ci-job-envoy-go-race-api.yaml	envoy-go-race-api-legs	4	Read the service's settings back	1.5x	none	12208	5	47093361724	144216466236	90	-	1.5 × 5 s
3	ci-job-envoy-go-race-docs.yaml	envoy-go-race-docs-legs	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	9148	85	46831360900	143289684318	70	-	1.5 × 85 s
2	ci-job-envoy-go-race-docs.yaml	envoy-go-race-docs-legs	2	Run actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e	1.5x	none	9144	40	47134631908	144358560273	70	-	1.5 × 40 s
2	ci-job-envoy-go-race-docs.yaml	envoy-go-race-docs-legs	3	Run actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9	1.5x	none	9137	54	46827489475	143278126774	70	-	1.5 × 54 s
2	ci-job-envoy-go-race-docs.yaml	envoy-go-race-docs-legs	4	Read the service's settings back	1.5x	none	9136	5	46216236261	141203339334	70	-	1.5 × 5 s
2	ci-job-envoy-go-race.yaml	envoy-go-race-legs	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	25400	73	46948345773	143704353483	105	-	1.5 × 73 s
2	ci-job-envoy-go-race.yaml	envoy-go-race-legs	2	Run actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e	1.5x	none	25370	34	46460568089	142020232366	105	-	1.5 × 34 s
7	ci-job-envoy-go-race.yaml	envoy-go-race-legs	3	Install gotestsum	bounded other work	none	21659	11	46142865490	140972751071	105	-	380 s + 1.5 × 11 s
16	ci-job-envoy-go-race.yaml	envoy-go-race-legs	4	Run actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9	1.5x	none	25334	601	46636400144	142606660615	105	-	1.5 × 601 s
2	ci-job-envoy-go-race.yaml	envoy-go-race-legs	5	Read the service's settings back	1.5x	none	25333	6	47000554930	143896769803	105	-	1.5 × 6 s
4	ci-job-envoy-go-race.yaml	envoy-go-race-legs	11	Forced-order tests on the hooked nats-server the module links	1.5x	none	3798	141	46923146739	143616222213	105	-	1.5 × 141 s
3	ci-job-envoy-go-race.yaml	envoy-go-race-legs	12	Forced-order tests on the hooked nats-server v2.15.3	1.5x	none	1315	107	46941601125	143683973557	105	-	1.5 × 107 s
2	ci-job-envoy-go-race.yaml	envoy-go-race-legs	13	Forced-order tests on the hooked nats-server v2.10.29	1.5x	none	3772	69	46941601125	143683973557	105	-	1.5 × 69 s
4	ci-job-envoy-go.yaml	envoy-go-legs	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	32881	135	46936049283	143703308959	38	-	1.5 × 135 s
2	ci-job-envoy-go.yaml	envoy-go-legs	2	Run actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e	1.5x	none	32790	39	47116824146	144290978321	38	-	1.5 × 39 s
5	ci-job-envoy-go.yaml	envoy-go-legs	3	Run actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9	1.5x	none	32688	200	47053028792	144073196290	38	-	1.5 × 200 s
2	ci-job-envoy-go.yaml	envoy-go-legs	5	Read the service's settings back	1.5x	none	32685	5	46787023382	143139919979	38	-	1.5 × 5 s
6	ci-job-envoy-go.yaml	envoy-go-legs	8	Pull test container images	bounded other work	none	14644	127	47185379278	144550261758	38	-	120 s + 1.5 × 127 s
14	ci-job-envoy-go.yaml	envoy-go-legs	10	Install pinned Quint for model replay	bounded other work	none	3273	15	47161349277	144455096233	38	-	760 s + 1.5 × 15 s
2	ci-job-envoy-go.yaml	envoy-go-alone	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	6534	74	47053138864	144072593733	178	-	1.5 × 74 s
2	ci-job-envoy-go.yaml	envoy-go-alone	2	Run actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e	1.5x	none	6518	38	47126445488	144328448884	178	-	1.5 × 38 s
7	ci-job-envoy-go.yaml	envoy-go-alone	3	Install gotestsum	bounded other work	none	5566	10	46119345842	140900370036	178	-	380 s + 1.5 × 10 s
5	ci-job-envoy-go.yaml	envoy-go-alone	4	Run actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9	1.5x	none	6488	167	46454804998	141993137845	178	-	1.5 × 167 s
2	ci-job-envoy-go.yaml	envoy-go-alone	6	Read the service's settings back	1.5x	none	6487	5	46126136010	140921201553	178	-	1.5 × 5 s
5	ci-job-envoy-go.yaml	envoy-go-alone	9	Pull test container images	bounded other work	none	2895	112	46707558766	142861276574	178	-	120 s + 1.5 × 112 s
2	ci-job-envoy-go.yaml	envoy-go-race-impossible	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	6549	57	46832263976	143293381878	48	-	1.5 × 57 s
2	ci-job-envoy-go.yaml	envoy-go-race-impossible	2	Run actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e	1.5x	none	6543	62	46512553402	142206074307	48	-	1.5 × 62 s
8	ci-job-envoy-go.yaml	envoy-go-race-impossible	3	Install gotestsum	bounded other work	none	5577	64	46727323562	142939480119	48	-	380 s + 1.5 × 64 s
3	ci-job-envoy-go.yaml	envoy-go-race-impossible	4	Run actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9	1.5x	none	6523	93	46832263976	143293381878	48	-	1.5 × 93 s
2	ci-job-envoy-go.yaml	envoy-go-race-impossible	6	Read the service's settings back	1.5x	none	6523	6	47089639986	144196893940	48	-	1.5 × 6 s
2	ci-job-envoy-go.yaml	envoy-go-skips	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	6537	59	47050752682	144063000118	38	-	1.5 × 59 s
2	ci-job-envoy-go.yaml	envoy-go-skips	2	Run actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e	1.5x	none	6531	35	47152561888	144427652560	38	-	1.5 × 35 s
8	ci-job-envoy-go.yaml	envoy-go-skips	3	Install gotestsum	bounded other work	none	5563	64	46726877182	142939186436	38	-	380 s + 1.5 × 64 s
3	ci-job-envoy-go.yaml	envoy-go-skips	4	Run actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9	1.5x	none	6516	106	46985790614	143847817884	38	-	1.5 × 106 s
2	ci-job-envoy-go.yaml	envoy-go-skips	6	Read the service's settings back	1.5x	none	6516	5	46254256977	141324851562	38	-	1.5 × 5 s
14	ci-job-envoy-go.yaml	envoy-go-skips	16	Run ./.github/actions/install-jj	bounded other work	none	6252	145	46716373114	142895418851	38	-	570 s + 1.5 × 145 s
2	ci-job-envoy-go.yaml	envoy-go-natslive	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	6547	37	47152062264	144432247770	53	-	1.5 × 37 s
2	ci-job-envoy-go.yaml	envoy-go-natslive	2	Run actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e	1.5x	none	6534	78	46793285305	143161477001	53	-	1.5 × 78 s
7	ci-job-envoy-go.yaml	envoy-go-natslive	3	Install gotestsum	bounded other work	none	5565	11	46119345842	140900370132	53	-	380 s + 1.5 × 11 s
4	ci-job-envoy-go.yaml	envoy-go-natslive	4	Run actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9	1.5x	none	6513	144	46793285305	143161477001	53	-	1.5 × 144 s
2	ci-job-envoy-go.yaml	envoy-go-natslive	6	Read the service's settings back	1.5x	none	6513	1	46731128404	142950011649	53	-	1.5 × 1 s
6	ci-job-envoy-go.yaml	envoy-go-natslive	9	Pull test container images	bounded other work	none	869	126	47316230031	144995304189	53	-	120 s + 1.5 × 126 s
2	ci-job-envoy-infra-go.yaml	envoy-infra-go	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	3168	52	47051804141	144066321048	32	-	1.5 × 52 s
2	ci-job-envoy-infra-go.yaml	envoy-infra-go	2	Run actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e	1.5x	none	3163	29	47192879034	144570078934	32	-	1.5 × 29 s
7	ci-job-envoy-infra-go.yaml	envoy-infra-go	3	Install gotestsum	bounded other work	none	2644	10	46119345842	140900370086	32	-	380 s + 1.5 × 10 s
3	ci-job-envoy-infra-go.yaml	envoy-infra-go	4	Run actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9	1.5x	none	3142	116	46965296253	143765449745	32	-	1.5 × 116 s
6	ci-job-envoy-infra-go.yaml	envoy-infra-go	5	Pull the NATS and Postgres test container images	bounded other work	none	3118	126	46659629237	142690261815	32	-	120 s + 1.5 × 126 s
2	ci-job-envoy-infra-go.yaml	envoy-infra-build	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	8063	73	46936097166	143658925860	32	-	1.5 × 73 s
2	ci-job-envoy-infra-go.yaml	envoy-infra-build	2	Run actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e	1.5x	none	8056	38	46457262651	141993348409	32	-	1.5 × 38 s
7	ci-job-envoy-infra-go.yaml	envoy-infra-build	3	Install gotestsum	bounded other work	none	6924	12	46154094536	141007013782	32	-	380 s + 1.5 × 12 s
5	ci-job-envoy-infra-go.yaml	envoy-infra-build	4	Run actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9	1.5x	none	7993	162	46475600651	142055513160	32	-	1.5 × 162 s
2	ci-job-envoy-session-stall.yaml	envoy-session-stall	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	9851	54	46498092090	142135416052	20	-	1.5 × 54 s
5	ci-job-envoy-session-stall.yaml	envoy-session-stall	2	Run ./.github/actions/setup-bun	bounded other work	none	9849	51	47294969441	144917478808	20	-	190 s + 1.5 × 51 s
4	ci-job-envoy-session-stall.yaml	envoy-session-stall	3	Run bun install --frozen-lockfile	bounded alone	none	9795	865	46820171252	143254191155	20	90	2 × (90 + 5) + 10 s
2	ci-job-envoy-session-stall.yaml	envoy-session-stall	4	Run actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e	1.5x	none	9822	40	46461010141	142014972371	20	-	1.5 × 40 s
2	ci-job-envoy-session-stall.yaml	envoy-session-stall	5	Run actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9	1.5x	none	9820	18	46484531933	142086891968	20	-	1.5 × 18 s
2	ci-job-envoy-session-stall.yaml	envoy-session-stall	6	Read the service's settings back	1.5x	none	9818	5	46319283822	141523910660	20	-	1.5 × 5 s
2	ci-job-envoy-smoke.yaml	envoy-smoke	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	3631	47	47168526526	144483855665	20	-	1.5 × 47 s
2	ci-job-envoy-smoke.yaml	envoy-smoke	2	Run actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e	1.5x	none	3323	51	47096328011	144230372151	20	-	1.5 × 51 s
7	ci-job-envoy-smoke.yaml	envoy-smoke	3	Install gotestsum	bounded other work	none	2955	15	46119342957	140900481864	20	-	380 s + 1.5 × 15 s
5	ci-job-envoy-smoke.yaml	envoy-smoke	4	Run actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9	1.5x	none	3313	163	47312131493	144975780624	20	-	1.5 × 163 s
8	ci-job-envoy-smoke.yaml	envoy-smoke	6	Pull test container images	bounded other work	none	3584	214	46965464007	143768911660	20	-	120 s + 1.5 × 214 s
8	ci-job-envoy-smoke.yaml	envoy-smoke	11	Install the Pulumi CLI	bounded other work	none	3411	65	46906180165	143550110422	20	-	380 s + 1.5 × 65 s
7	ci-job-envoy-smoke.yaml	envoy-smoke	12	Download the docker provider plugin the live tests install	bounded other work	none	3411	3	46869635779	143421083058	20	-	380 s + 1.5 × 3 s
3	ci-job-lint.yaml	lint	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	13565	92	46894745265	143510829513	30	-	1.5 × 92 s
5	ci-job-lint.yaml	lint	8	Fetch the filters the changes job selected this run's jobs by	1.5x	none	13541	182	46949687668	143714657171	30	-	1.5 × 182 s
2	ci-job-lint.yaml	lint	10	Check every image a CI job fetches is a row of .github/ci-images.yaml	1.5x	none	13214	3	47131170834	144345981933	30	-	1.5 × 3 s
2	ci-job-lint.yaml	lint	19	Check every changelog fragment belongs to a listed package	1.5x	none	13163	3	46254855600	141323735032	30	-	1.5 × 3 s
2	ci-job-lint.yaml	lint	20	Run actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e	1.5x	none	13152	41	47359396503	145151193475	30	-	1.5 × 41 s
9	ci-job-lint.yaml	lint	21	Run actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9	1.5x	none	10084	336	46894745265	143510829513	30	-	1.5 × 336 s
4	ci-job-lint.yaml	lint	23	Setup Bun	bounded other work	none	13004	16	46894745265	143510829513	30	-	190 s + 1.5 × 16 s
4	ci-job-lint.yaml	lint	24	Install dependencies	bounded alone	none	12951	1453	46813029446	143228113483	30	90	2 × (90 + 5) + 10 s
2	ci-job-lint.yaml	lint	27	Check bun.lock agrees with the workspace manifests	1.5x	none	12879	5	47215548494	144651343457	30	-	1.5 × 5 s
2	ci-job-lint.yaml	lint	28	Check the whole tree with Biome	1.5x	none	12617	20	46224676412	141227125335	30	-	1.5 × 20 s
2	ci-job-lint.yaml	lint	33	Check the legion release's version paths cover every package the binary links	1.5x	none	8569	9	46760765091	143048986061	30	-	1.5 × 9 s
24	ci-job-lint.yaml	lint	34	Check every Go release archive's third-party notices can be written and the cross-built commands compile	1.5x	none	9488	957	46751236586	143015444452	30	-	1.5 × 957 s
9	ci-job-lint.yaml	lint	36	Check every shell file the change adds or edits with ShellCheck at error severity	1.5x	none	6465	355	46936617943	143668871653	30	-	1.5 × 355 s
2	ci-job-lint.yaml	private-names	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	13575	73	47053027467	144072082447	10	-	1.5 × 73 s
2	ci-job-listener-server-change.yaml	listener-server-change	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	7955	46	46726004155	142928925200	30	-	1.5 × 46 s
7	ci-job-listener-server-change.yaml	listener-server-change	2	Run actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e	1.5x	none	7946	262	47004003182	143906088833	30	-	1.5 × 262 s
8	ci-job-listener-server-change.yaml	listener-server-change	3	Install gotestsum	bounded other work	none	6830	32	46478835358	142065817340	30	-	380 s + 1.5 × 32 s
2	ci-job-listener-server-change.yaml	listener-server-change	4	Run actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9	1.5x	none	7945	19	47151028157	144425249419	30	-	1.5 × 19 s
2	ci-job-merge-window-image.yaml	merge-window-image	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	1240	45	46874083375	143439098967	15	-	1.5 × 45 s
2	ci-job-pi-envoy.yaml	pi-envoy	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	7071	46	46956027808	143732606553	15	-	1.5 × 46 s
4	ci-job-pi-envoy.yaml	pi-envoy	2	Run ./.github/actions/setup-bun	bounded other work	none	7054	14	46736636355	142965071174	15	-	190 s + 1.5 × 14 s
4	ci-job-pi-envoy.yaml	pi-envoy	3	Run ./.github/actions/install-omp	bounded other work	none	7062	11	46348638056	141617051690	15	-	190 s + 1.5 × 11 s
10	ci-job-pi-envoy.yaml	pi-envoy	4	Install tmux	bounded other work	none	6999	118	46669365974	142726225585	15	-	420 s + 1.5 × 118 s
4	ci-job-pi-envoy.yaml	pi-envoy	5	Run bun install --frozen-lockfile	bounded alone	none	6986	782	46884403294	143473172080	15	90	2 × (90 + 5) + 10 s
2	ci-job-pi-legion.yaml	pi-legion	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	4797	44	47053025252	144072332847	40	-	1.5 × 44 s
4	ci-job-pi-legion.yaml	pi-legion	2	Run ./.github/actions/setup-bun	bounded other work	none	4789	16	46750448923	143012593729	40	-	190 s + 1.5 × 16 s
10	ci-job-pi-legion.yaml	pi-legion	3	Run ./.github/actions/install-jj	bounded other work	none	4792	8	46226890995	141234077407	40	-	570 s + 1.5 × 8 s
4	ci-job-pi-legion.yaml	pi-legion	4	Run ./.github/actions/install-omp	bounded other work	none	4787	10	46554257395	142325708038	40	-	190 s + 1.5 × 10 s
2	ci-job-pi-legion.yaml	pi-legion	5	Run actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e	1.5x	none	4776	58	47055720306	144081357368	40	-	1.5 × 58 s
7	ci-job-pi-legion.yaml	pi-legion	6	Run actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9	1.5x	none	4760	271	46113228415	140881360535	40	-	1.5 × 271 s
4	ci-job-pi-legion.yaml	pi-legion	7	Run bun install --frozen-lockfile	bounded alone	none	4745	902	47033131561	144004008666	40	90	2 × (90 + 5) + 10 s
2	ci-job-pi-legion.yaml	pi-legion-build	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	8551	70	46950391296	143715512931	10	-	1.5 × 70 s
4	ci-job-pi-legion.yaml	pi-legion-build	2	Run ./.github/actions/setup-bun	bounded other work	none	8536	32	46726323006	142935035952	10	-	190 s + 1.5 × 32 s
4	ci-job-pi-legion.yaml	pi-legion-build	3	Run bun install --frozen-lockfile	bounded alone	none	8488	542	46842629883	143333239700	10	90	2 × (90 + 5) + 10 s
2	ci-job-pi-shared.yaml	pi-shared	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	7084	62	47051662926	144067063161	11	-	1.5 × 62 s
4	ci-job-pi-shared.yaml	pi-shared	2	Run ./.github/actions/setup-bun	bounded other work	none	7070	8	47233136183	144716934806	11	-	190 s + 1.5 × 8 s
4	ci-job-pi-shared.yaml	pi-shared	3	Run bun install --frozen-lockfile	bounded alone	none	7019	536	47143619038	144394755717	11	90	2 × (90 + 5) + 10 s
10	ci-job-pi-shared.yaml	pi-shared	5	Run ./.github/actions/install-jj	bounded other work	none	7053	23	47159156462	144454933107	11	-	555 s + 1.5 × 23 s
2	ci-job-plugin-pack.yaml	plugin-pack	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	11391	53	47139030947	144427051178	30	-	1.5 × 53 s
5	ci-job-plugin-pack.yaml	plugin-pack	2	Setup Bun	bounded other work	none	11389	37	46751858763	143017695730	30	-	190 s + 1.5 × 37 s
4	ci-job-plugin-pack.yaml	plugin-pack	3	Install dependencies	bounded alone	none	11328	1082	46932311059	143646247827	30	90	2 × (90 + 5) + 10 s
4	ci-job-plugin-pack.yaml	plugin-pack	4	Run actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e	1.5x	none	11348	153	46115641668	140888958008	30	-	1.5 × 153 s
7	ci-job-plugin-pack.yaml	plugin-pack	5	Install gotestsum	bounded other work	none	9664	15	46154097399	141007009829	30	-	380 s + 1.5 × 15 s
9	ci-job-plugin-pack.yaml	plugin-pack	6	Run actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9	1.5x	none	11294	321	46990881900	143866348817	30	-	1.5 × 321 s
4	ci-job-plugin-pack.yaml	plugin-pack	7	Run ./.github/actions/install-omp	bounded other work	none	11286	33	46108606965	140867490983	30	-	190 s + 1.5 × 33 s
2	ci-job-plugin-pack.yaml	step-models-chain	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	3092	60	47053027456	144073222924	60	-	1.5 × 60 s
4	ci-job-plugin-pack.yaml	step-models-chain	2	Setup Bun	bounded other work	none	3090	5	46795625147	143169232654	60	-	190 s + 1.5 × 5 s
4	ci-job-plugin-pack.yaml	step-models-chain	3	Install dependencies	bounded alone	none	3087	782	46843882902	143333325692	60	90	2 × (90 + 5) + 10 s
3	ci-job-plugin-pack.yaml	step-models-chain	4	Run actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e	1.5x	none	3084	113	46390389827	141753616603	60	-	1.5 × 113 s
11	ci-job-plugin-pack.yaml	step-models-chain	5	Run actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9	1.5x	none	3074	405	46729186125	142940889690	60	-	1.5 × 405 s
11	ci-job-plugin-pack.yaml	step-models-chain	6	Run ./.github/actions/install-jj	bounded other work	none	3072	36	47074872222	144145037551	60	-	570 s + 1.5 × 36 s
4	ci-job-plugin-pack.yaml	step-models-chain	7	Run ./.github/actions/install-omp	bounded other work	none	3070	21	46935167464	143654911889	60	-	190 s + 1.5 × 21 s
12	ci-job-plugin-pack.yaml	step-models-chain	8	Run ./.github/actions/install-claude-code	1.5x	none	3070	454	46937977266	143670450651	60	-	1.5 × 454 s
5	ci-job-plugin-pack.yaml	step-models-chain	9	Pull the NATS test container images	bounded other work	none	3060	111	46857037029	143377514800	60	-	120 s + 1.5 × 111 s
2	ci-job-plugin-pack.yaml	step-models-chain	10	Read the service's settings back	1.5x	none	3060	1	46240817993	141279299311	60	-	1.5 × 1 s
9	ci-job-private-names-port.yaml	private-names-port	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	7936	341	46148392801	140989537421	20	-	1.5 × 341 s
2	ci-job-private-names-port.yaml	private-names-port	2	Run actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e	1.5x	none	7930	39	46529777496	142247805119	20	-	1.5 × 39 s
2	ci-job-proof-sdk-offline.yaml	proof-sdk-offline	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	2294	43	46874083375	143439098728	15	-	1.5 × 43 s
4	ci-job-proof-sdk-offline.yaml	proof-sdk-offline	2	Run ./.github/actions/setup-bun	bounded other work	none	2294	28	47225667649	144688249059	15	-	190 s + 1.5 × 28 s
4	ci-job-proof-sdk-offline.yaml	proof-sdk-offline	5	Frozen install behind the proxy, cold	bounded alone	none	2279	881	47160227084	144452248322	15	90	2 × (90 + 5) + 10 s
4	ci-job-proof-sdk-offline.yaml	proof-sdk-offline	6	Frozen install behind the proxy, warm	bounded alone	none	2279	3	47193775527	144577396730	15	90	2 × (90 + 5) + 10 s
2	ci-job-sessions-script.yaml	sessions-script	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	2090	60	47045333524	144051818913	10	-	1.5 × 60 s
4	ci-job-sessions-script.yaml	sessions-script	2	Setup Bun	bounded other work	none	2077	18	46725689635	142926253240	10	-	190 s + 1.5 × 18 s
2	ci-job-sessions-script.yaml	sessions-script	3	Read the service's settings back	1.5x	none	2089	1	46367122133	141675590726	10	-	1.5 × 1 s
2	ci-job-test-fixtures.yaml	test-fixtures	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	2382	49	46950011803	143711723135	10	-	1.5 × 49 s
4	ci-job-test-fixtures.yaml	test-fixtures	2	Run ./.github/actions/setup-bun	bounded other work	none	2368	4	46382821599	141727686198	10	-	190 s + 1.5 × 4 s
4	ci-job-test-fixtures.yaml	test-fixtures	3	Run bun install --frozen-lockfile	bounded alone	none	2324	422	47019980256	143962025157	10	90	2 × (90 + 5) + 10 s
2	ci-job-test.yaml	test	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	3901	74	47052209886	144068940550	30	-	1.5 × 74 s
4	ci-job-test.yaml	test	2	Setup Bun	bounded other work	none	3901	12	46060981786	140715216334	30	-	190 s + 1.5 × 12 s
4	ci-job-test.yaml	test	3	Install dependencies	bounded alone	none	3866	362	46825546513	143269996301	30	90	2 × (90 + 5) + 10 s
7	ci-job-test.yaml	test	4	Run ./.github/actions/install-changie	bounded other work	none	3900	24	46983555550	143842134938	30	-	380 s + 1.5 × 24 s
2	ci-job-test.yaml	test	78	Run actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e	1.5x	none	3861	31	47161626085	144457404435	30	-	1.5 × 31 s
2	ci-job-test.yaml	test	80	Fetch the filters the changes job selected this run's jobs by	1.5x	none	2235	6	46602903799	142493123663	30	-	1.5 × 6 s
2	ci-job-test.yaml	test	92	Check that every checksum a download in the root or the envoy workspace needs is committed	1.5x	none	982	62	47366652013	145171278770	30	-	1.5 × 62 s
2	ci-job-test.yaml	tooling-checks	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	10651	67	47050763132	144062991567	30	-	1.5 × 67 s
10	ci-job-test.yaml	tooling-checks	2	Setup Bun	bounded other work	none	10636	250	46813453792	143233223462	30	-	190 s + 1.5 × 250 s
4	ci-job-test.yaml	tooling-checks	3	Install dependencies	bounded alone	none	10580	1383	47031606620	143998727041	30	90	2 × (90 + 5) + 10 s
7	ci-job-test.yaml	tooling-checks	6	Run ./.github/actions/install-changie	bounded other work	none	10625	5	47055116714	144081286304	30	-	380 s + 1.5 × 5 s
4	ci-job-test.yaml	tooling-checks	7	Check every changelog fragment renders	1.5x	none	10603	127	46556379079	142334846537	30	-	1.5 × 127 s
2	ci-job-text-checks.yaml	text-checks	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	13320	74	46959171195	143745097002	15	-	1.5 × 74 s
2	ci-job-text-checks.yaml	text-checks	2	Run actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e	1.5x	none	13302	35	47036055011	144012977010	15	-	1.5 × 35 s
8	ci-job-text-checks.yaml	text-checks	3	Install gotestsum	bounded other work	none	11242	65	46271800042	141377349028	15	-	380 s + 1.5 × 65 s
10	ci-job-text-checks.yaml	text-checks	7	Run ./.github/actions/install-jj	bounded other work	none	1860	7	47242151038	144742551896	15	-	570 s + 1.5 × 7 s
2	ci-job-text-checks.yaml	text-checks	8	Point origin/main at the commit this run's tree lands onto	1.5x	none	1843	70	47367088871	145170346122	15	-	1.5 × 70 s
2	ci-job-tool-fallback-arm.yaml	tool-fallback-arm	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	1732	67	46950719646	143718176120	45	-	1.5 × 67 s
4	ci-job-tool-fallback-arm.yaml	tool-fallback-arm	3	Run ./.github/actions/setup-bun	bounded other work	none	1732	6	46799045369	143182292726	45	-	190 s + 1.5 × 6 s
2	ci-job-tool-fallback-arm.yaml	tool-fallback-arm	4	Read the Bun the release asset served	1.5x	none	1732	2	46693344105	142813828269	45	-	1.5 × 2 s
7	ci-job-tool-fallback-arm.yaml	tool-fallback-arm	5	Run ./.github/actions/install-crane	bounded other work	none	1732	6	46205485541	141169953489	45	-	380 s + 1.5 × 6 s
7	ci-job-tool-fallback-arm.yaml	tool-fallback-arm	6	Run ./.github/actions/install-changie	bounded other work	none	1732	3	46744563389	142991432512	45	-	380 s + 1.5 × 3 s
8	ci-job-tool-fallback-arm.yaml	tool-fallback-arm	7	Run ./.github/actions/install-gotestsum	bounded other work	none	1474	64	46737413563	142966778894	45	-	380 s + 1.5 × 64 s
10	ci-job-tool-fallback-arm.yaml	tool-fallback-arm	8	Run ./.github/actions/install-jj	bounded other work	none	1732	12	46657309286	142683687072	45	-	570 s + 1.5 × 12 s
7	ci-job-tool-fallback-arm.yaml	tool-fallback-arm	9	Run ./.github/actions/install-elan	bounded other work	none	1732	3	46623624870	142580384895	45	-	380 s + 1.5 × 3 s
2	ci-job-tool-fallback-arm.yaml	tool-fallback-arm	10	Read what the release assets served of the other arm64 rows	1.5x	none	1446	5	46693344105	142813828269	45	-	1.5 × 5 s
2	ci-job-tool-fallback-arm.yaml	tool-fallback-arm	11	Start the fault in front of GitHub's release assets	1.5x	none	1731	1	46190062610	141119005934	45	-	1.5 × 1 s
2	ci-job-tool-fallback-arm.yaml	tool-fallback-arm	12	Read the fault before any install meets it	1.5x	none	1731	1	46172999207	141066999795	45	-	1.5 × 1 s
6	ci-job-tool-fallback-arm.yaml	tool-fallback-arm	14	Run ./.github/actions/setup-bun	bounded other work	none	1726	94	46843718170	143339050083	45	-	190 s + 1.5 × 94 s
2	ci-job-tool-fallback-arm.yaml	tool-fallback-arm	15	Read the Bun npm served	1.5x	none	1724	4	46603299060	142490874215	45	-	1.5 × 4 s
2	ci-job-tool-fallback-arm.yaml	tool-fallback-arm	16	Shorten the ladder of every fetch this job arranges to fail	1.5x	none	1724	1	46581912792	142421600926	45	-	1.5 × 1 s
2	ci-job-tool-fallback-arm.yaml	tool-fallback-arm	17	Mark the fault's log before the faulted crane install	1.5x	none	1724	1	47291188315	144916785110	45	-	1.5 × 1 s
7	ci-job-tool-fallback-arm.yaml	tool-fallback-arm	18	Run ./.github/actions/install-crane	bounded other work	none	1724	16	46936068368	143661045033	45	-	380 s + 1.5 × 16 s
2	ci-job-tool-fallback-arm.yaml	tool-fallback-arm	19	Read the crane the copy served	1.5x	none	1687	2	46805681244	143204403489	45	-	1.5 × 2 s
2	ci-job-tool-fallback-arm.yaml	tool-fallback-arm	20	Mark the fault's log before the faulted changie install	1.5x	none	1724	2	46805681244	143204403489	45	-	1.5 × 2 s
7	ci-job-tool-fallback-arm.yaml	tool-fallback-arm	21	Run ./.github/actions/install-changie	bounded other work	none	1724	9	46603299060	142490874215	45	-	380 s + 1.5 × 9 s
2	ci-job-tool-fallback-arm.yaml	tool-fallback-arm	22	Read the changie the copy served	1.5x	none	1687	2	46603299060	142490874215	45	-	1.5 × 2 s
2	ci-job-tool-fallback-arm.yaml	tool-fallback-arm	23	Mark the fault's log before the faulted gotestsum install	1.5x	none	1724	1	46039053411	140643485897	45	-	1.5 × 1 s
7	ci-job-tool-fallback-arm.yaml	tool-fallback-arm	24	Run ./.github/actions/install-gotestsum	bounded other work	none	1468	12	46936867809	143677546877	45	-	380 s + 1.5 × 12 s
2	ci-job-tool-fallback-arm.yaml	tool-fallback-arm	25	Read the gotestsum the copy served	1.5x	none	1441	5	47366695649	145187051609	45	-	1.5 × 5 s
2	ci-job-tool-fallback-arm.yaml	tool-fallback-arm	26	Mark the fault's log before the faulted jj install	1.5x	none	1723	5	46308929837	141491030649	45	-	1.5 × 5 s
15	ci-job-tool-fallback-arm.yaml	tool-fallback-arm	28	Run ./.github/actions/install-jj	bounded other work	none	1721	200	46490261026	142122359634	45	-	570 s + 1.5 × 200 s
2	ci-job-tool-fallback-arm.yaml	tool-fallback-arm	29	Read the mise and the jj the copies served	1.5x	none	1685	2	47221685508	144685482042	45	-	1.5 × 2 s
2	ci-job-tool-fallback-arm.yaml	tool-fallback-arm	30	Mark the fault's log before the faulted elan install	1.5x	none	1466	1	46727323562	142943821364	45	-	1.5 × 1 s
8	ci-job-tool-fallback-arm.yaml	tool-fallback-arm	32	Run ./.github/actions/install-elan	bounded other work	none	1721	64	46706860577	142861731733	45	-	380 s + 1.5 × 64 s
2	ci-job-tool-fallback-arm.yaml	tool-fallback-arm	33	Read the elan the copy served	1.5x	none	1685	1	46991811017	143869281181	45	-	1.5 × 1 s
2	ci-job-tool-fallback-arm.yaml	tool-fallback-arm	35	Stop routing this job through the fault	1.5x	none	1727	1	46190613120	141121212516	45	-	1.5 × 1 s
2	ci-job-tool-fallback.yaml	tool-fallback	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	1736	57	47052953908	144072986111	22	-	1.5 × 57 s
2	ci-job-tool-fallback.yaml	tool-fallback	2	Check out the merge base the negative control installs from	1.5x	none	1734	64	47161823704	144478676130	22	-	1.5 × 64 s
2	ci-job-tool-fallback.yaml	tool-fallback	3	Check the package holds the blob of every mirrored row	1.5x	none	1692	78	46603299060	142490874297	22	-	1.5 × 78 s
2	ci-job-tool-fallback.yaml	tool-fallback	4	Print every row beside the two call sites that read its digest	1.5x	none	1727	6	47158748266	144457003588	22	-	1.5 × 6 s
5	ci-job-tool-fallback.yaml	tool-fallback	5	Stage the correct bytes of every row a case serves, before the fault	bounded other work	none	1728	73	46689075618	142798253878	22	-	190 s (one fetch) + 1.5 × 73 s
2	ci-job-tool-fallback.yaml	tool-fallback	6	Start the origin that stands in for all four sources	1.5x	none	1727	1	46190062610	141119005961	22	-	1.5 × 1 s
2	ci-job-tool-fallback.yaml	tool-fallback	8	Corrupt nothing at the origin for the jj-primary case	1.5x	none	1727	1	46579295562	142412965435	22	-	1.5 × 1 s
2	ci-job-tool-fallback.yaml	tool-fallback	9	Seed mise's install of jj with the staged binary, one byte changed	1.5x	none	1691	1	46172999207	141066999820	22	-	1.5 × 1 s
10	ci-job-tool-fallback.yaml	tool-fallback	10	Run ./.github/actions/install-jj	bounded other work	none	1727	1	46394322076	141768522993	22	-	570 s + 1.5 × 1 s
2	ci-job-tool-fallback.yaml	tool-fallback	11	Read the jj-primary case	1.5x	none	1725	1	46172999207	141066999820	22	-	1.5 × 1 s
2	ci-job-tool-fallback.yaml	tool-fallback	13	Shorten the ladder of every fetch this job arranges to fail	1.5x	none	1725	1	47211736951	144636699754	22	-	1.5 × 1 s
2	ci-job-tool-fallback.yaml	tool-fallback	14	Start the fault in front of GitHub's release assets	1.5x	none	1725	1	46141312632	140967996729	22	-	1.5 × 1 s
2	ci-job-tool-fallback.yaml	tool-fallback	15	Read the fault before any install meets it	1.5x	none	1725	1	46991811017	143869280996	22	-	1.5 × 1 s
7	ci-job-tool-fallback.yaml	tool-fallback	17	Run ./base/.github/actions/install-crane	bounded other work	dropped-by-logs bounds	1724	-	-	-	22	-	380 s
7	ci-job-tool-fallback.yaml	tool-fallback	19	Run ./base/.github/actions/install-changie	bounded other work	dropped-by-logs bounds	1724	-	-	-	22	-	380 s
7	ci-job-tool-fallback.yaml	tool-fallback	21	Run ./.github/actions/install-gotestsum	bounded other work	dropped-by-logs bounds	1469	-	-	-	22	-	380 s
10	ci-job-tool-fallback.yaml	tool-fallback	23	Run ./base/.github/actions/install-jj	bounded other work	dropped-by-logs bounds	1724	-	-	-	22	-	570 s
4	ci-job-tool-fallback.yaml	tool-fallback	25	Run ./base/.github/actions/setup-bun	bounded other work	dropped-by-logs bounds	1717	-	-	-	22	-	190 s
7	ci-job-tool-fallback.yaml	tool-fallback	28	Run ./base/.github/actions/install-elan	bounded other work	dropped-by-logs bounds	1713	-	-	-	22	-	380 s
7	ci-job-tool-fallback.yaml	tool-fallback	30	Run ./base/.github/actions/install-uv	bounded other work	dropped-by-logs bounds	1711	-	-	-	22	-	380 s
7	ci-job-tool-fallback.yaml	tool-fallback	32	Run ./.github/actions/install-docker-plugin	bounded other work	dropped-by-logs bounds	1711	-	-	-	22	-	380 s
7	ci-job-tool-fallback.yaml	tool-fallback	34	Run ./base/.github/actions/install-pulumi	bounded other work	dropped-by-logs bounds	1708	-	-	-	22	-	380 s
2	ci-job-tool-fallback.yaml	tool-fallback	35	Check all nine installs with nowhere to go failed, and failed in their own time	1.5x	none	1708	1	47282585807	144880492198	22	-	1.5 × 1 s
10	ci-job-tool-fallback.yaml	tool-fallback	36	Run ./.github/actions/install-crane	bounded other work	none	1695	129	46382821599	141730619313	22	-	380 s + 1.5 × 129 s
7	ci-job-tool-fallback.yaml	tool-fallback	37	Run ./.github/actions/install-changie	bounded other work	none	1695	9	46855205806	143372381540	22	-	380 s + 1.5 × 9 s
8	ci-job-tool-fallback.yaml	tool-fallback	38	Run ./.github/actions/install-gotestsum	bounded other work	none	1441	40	47150783173	144423829480	22	-	380 s + 1.5 × 40 s
15	ci-job-tool-fallback.yaml	tool-fallback	39	Run ./.github/actions/install-jj	bounded other work	none	1686	199	47242151038	144748737844	22	-	570 s + 1.5 × 199 s
5	ci-job-tool-fallback.yaml	tool-fallback	40	Run ./.github/actions/setup-bun	bounded other work	none	1678	43	46576088007	142400832073	22	-	190 s + 1.5 × 43 s
7	ci-job-tool-fallback.yaml	tool-fallback	42	Run ./.github/actions/install-elan	bounded other work	none	1678	18	46564217397	142360820378	22	-	380 s + 1.5 × 18 s
7	ci-job-tool-fallback.yaml	tool-fallback	43	Run ./.github/actions/install-uv	bounded other work	none	1678	7	46237489723	141267604701	22	-	380 s + 1.5 × 7 s
9	ci-job-tool-fallback.yaml	tool-fallback	44	Run ./.github/actions/install-docker-plugin	bounded other work	none	1675	95	46939950472	143688359243	22	-	380 s + 1.5 × 95 s
7	ci-job-tool-fallback.yaml	tool-fallback	45	Run ./.github/actions/install-pulumi	bounded other work	none	1675	6	46923146739	143617644670	22	-	380 s + 1.5 × 6 s
8	ci-job-tool-fallback.yaml	tool-fallback	46	Run ./.github/actions/install-helm	bounded other work	none	1675	52	46658605810	142689064022	22	-	380 s + 1.5 × 52 s
2	ci-job-tool-fallback.yaml	tool-fallback	47	Check every tool is the version its row pins	1.5x	none	1674	2	46367122133	141675790108	22	-	1.5 × 2 s
2	ci-job-tool-fallback.yaml	tool-fallback	48	Corrupt crane for its primary case	1.5x	none	1675	1	46190062610	141119005961	22	-	1.5 × 1 s
7	ci-job-tool-fallback.yaml	tool-fallback	49	Run ./.github/actions/install-crane	bounded other work	dropped-by-logs bounds	1676	-	-	-	22	-	380 s
2	ci-job-tool-fallback.yaml	tool-fallback	50	Read the crane-primary case	1.5x	none	1675	1	46141312632	140967996729	22	-	1.5 × 1 s
2	ci-job-tool-fallback.yaml	tool-fallback	51	Corrupt crane for its second-source case	1.5x	none	1675	5	46631423044	142590452123	22	-	1.5 × 5 s
7	ci-job-tool-fallback.yaml	tool-fallback	52	Run ./.github/actions/install-crane	bounded other work	dropped-by-logs bounds	1674	-	-	-	22	-	380 s
2	ci-job-tool-fallback.yaml	tool-fallback	53	Read the crane-second-source case	1.5x	none	1674	1	46581912792	142421601007	22	-	1.5 × 1 s
2	ci-job-tool-fallback.yaml	tool-fallback	54	Corrupt changie for its primary case	1.5x	none	1674	1	46190062610	141119005961	22	-	1.5 × 1 s
7	ci-job-tool-fallback.yaml	tool-fallback	55	Run ./.github/actions/install-changie	bounded other work	dropped-by-logs bounds	1675	-	-	-	22	-	380 s
2	ci-job-tool-fallback.yaml	tool-fallback	56	Read the changie-primary case	1.5x	none	1673	1	46991811017	143869280996	22	-	1.5 × 1 s
2	ci-job-tool-fallback.yaml	tool-fallback	57	Corrupt changie for its second-source case	1.5x	none	1673	1	46699782284	142839809316	22	-	1.5 × 1 s
7	ci-job-tool-fallback.yaml	tool-fallback	58	Run ./.github/actions/install-changie	bounded other work	dropped-by-logs bounds	1673	-	-	-	22	-	380 s
2	ci-job-tool-fallback.yaml	tool-fallback	59	Read the changie-second-source case	1.5x	none	1673	1	46581912792	142421601007	22	-	1.5 × 1 s
2	ci-job-tool-fallback.yaml	tool-fallback	60	Corrupt the jj copy for its second-source case	1.5x	none	1673	1	46190062610	141119005961	22	-	1.5 × 1 s
10	ci-job-tool-fallback.yaml	tool-fallback	62	Run ./.github/actions/install-jj	bounded other work	dropped-by-logs bounds	1670	-	-	-	22	-	570 s
2	ci-job-tool-fallback.yaml	tool-fallback	63	Read the jj-second-source case	1.5x	none	1670	1	46190062610	141119005961	22	-	1.5 × 1 s
2	ci-job-tool-fallback.yaml	tool-fallback	64	Corrupt nothing at the origin for the bun-primary case	1.5x	none	1670	1	47295902468	144927118665	22	-	1.5 × 1 s
2	ci-job-tool-fallback.yaml	tool-fallback	65	Change the last byte of the installed Bun	1.5x	none	1670	1	46039053411	140643486125	22	-	1.5 × 1 s
4	ci-job-tool-fallback.yaml	tool-fallback	66	Run ./.github/actions/setup-bun	bounded other work	dropped-by-logs bounds	1670	-	-	-	22	-	190 s
2	ci-job-tool-fallback.yaml	tool-fallback	67	Read the bun-primary case	1.5x	none	1670	1	47141234115	144394956295	22	-	1.5 × 1 s
2	ci-job-tool-fallback.yaml	tool-fallback	69	Corrupt the Bun package for its second-source case	1.5x	none	1670	1	47353929749	145144510916	22	-	1.5 × 1 s
4	ci-job-tool-fallback.yaml	tool-fallback	70	Run ./.github/actions/setup-bun	bounded other work	dropped-by-logs bounds	1666	-	-	-	22	-	190 s
2	ci-job-tool-fallback.yaml	tool-fallback	71	Read the bun-second-source case	1.5x	none	1666	1	46039053411	140643486125	22	-	1.5 × 1 s
2	ci-job-tool-fallback.yaml	tool-fallback	73	Corrupt elan for its primary case	1.5x	none	1666	1	46190062610	141119005961	22	-	1.5 × 1 s
7	ci-job-tool-fallback.yaml	tool-fallback	74	Run ./.github/actions/install-elan	bounded other work	dropped-by-logs bounds	1666	-	-	-	22	-	380 s
2	ci-job-tool-fallback.yaml	tool-fallback	75	Read the elan-primary case	1.5x	none	1666	1	46172999207	141066999820	22	-	1.5 × 1 s
2	ci-job-tool-fallback.yaml	tool-fallback	77	Corrupt elan for its second-source case	1.5x	none	1666	1	46141312632	140967996729	22	-	1.5 × 1 s
7	ci-job-tool-fallback.yaml	tool-fallback	78	Run ./.github/actions/install-elan	bounded other work	dropped-by-logs bounds	1666	-	-	-	22	-	380 s
2	ci-job-tool-fallback.yaml	tool-fallback	79	Read the elan-second-source case	1.5x	none	1666	1	46304578200	141480948066	22	-	1.5 × 1 s
2	ci-job-tool-fallback.yaml	tool-fallback	80	Corrupt uv for its primary case	1.5x	none	1666	1	46581912792	142421601007	22	-	1.5 × 1 s
7	ci-job-tool-fallback.yaml	tool-fallback	81	Run ./.github/actions/install-uv	bounded other work	dropped-by-logs bounds	1667	-	-	-	22	-	380 s
2	ci-job-tool-fallback.yaml	tool-fallback	82	Read the uv-primary case	1.5x	none	1666	1	46172999207	141066999820	22	-	1.5 × 1 s
2	ci-job-tool-fallback.yaml	tool-fallback	83	Corrupt uv for its second-source case	1.5x	none	1666	1	47291188315	144916785204	22	-	1.5 × 1 s
7	ci-job-tool-fallback.yaml	tool-fallback	84	Run ./.github/actions/install-uv	bounded other work	dropped-by-logs bounds	1666	-	-	-	22	-	380 s
2	ci-job-tool-fallback.yaml	tool-fallback	85	Read the uv-second-source case	1.5x	none	1666	1	46699782284	142839809316	22	-	1.5 × 1 s
2	ci-job-tool-fallback.yaml	tool-fallback	86	Corrupt the docker provider plugin for its primary case	1.5x	none	1666	1	46581912792	142421601007	22	-	1.5 × 1 s
7	ci-job-tool-fallback.yaml	tool-fallback	87	Run ./.github/actions/install-docker-plugin	bounded other work	dropped-by-logs bounds	1665	-	-	-	22	-	380 s
2	ci-job-tool-fallback.yaml	tool-fallback	88	Read the pulumi-docker-primary case	1.5x	none	1665	1	47141234115	144394956295	22	-	1.5 × 1 s
2	ci-job-tool-fallback.yaml	tool-fallback	89	Corrupt the docker provider plugin for its second-source case	1.5x	none	1665	1	47259569626	144824030529	22	-	1.5 × 1 s
7	ci-job-tool-fallback.yaml	tool-fallback	90	Run ./.github/actions/install-docker-plugin	bounded other work	dropped-by-logs bounds	1665	-	-	-	22	-	380 s
2	ci-job-tool-fallback.yaml	tool-fallback	91	Read the pulumi-docker-second-source case	1.5x	none	1665	1	46367122133	141675790108	22	-	1.5 × 1 s
2	ci-job-tool-fallback.yaml	tool-fallback	92	Corrupt the Pulumi CLI for its primary case	1.5x	none	1665	1	47174618257	144574004535	22	-	1.5 × 1 s
7	ci-job-tool-fallback.yaml	tool-fallback	93	Run ./.github/actions/install-pulumi	bounded other work	dropped-by-logs bounds	1666	-	-	-	22	-	380 s
2	ci-job-tool-fallback.yaml	tool-fallback	94	Read the pulumi-cli-primary case	1.5x	none	1665	1	47291188315	144916785204	22	-	1.5 × 1 s
2	ci-job-tool-fallback.yaml	tool-fallback	95	Corrupt the Pulumi CLI for its second-source case	1.5x	none	1665	1	46564023298	142359231913	22	-	1.5 × 1 s
7	ci-job-tool-fallback.yaml	tool-fallback	96	Run ./.github/actions/install-pulumi	bounded other work	dropped-by-logs bounds	1665	-	-	-	22	-	380 s
2	ci-job-tool-fallback.yaml	tool-fallback	97	Read the pulumi-cli-second-source case	1.5x	none	1665	1	46141312632	140967996729	22	-	1.5 × 1 s
2	ci-job-tool-fallback.yaml	tool-fallback	98	Corrupt helm for its primary case	1.5x	none	1665	1	46349604744	141620569612	22	-	1.5 × 1 s
7	ci-job-tool-fallback.yaml	tool-fallback	99	Run ./.github/actions/install-helm	bounded other work	dropped-by-logs bounds	1666	-	-	-	22	-	380 s
2	ci-job-tool-fallback.yaml	tool-fallback	100	Read the helm-primary case	1.5x	none	1665	1	46172999207	141066999820	22	-	1.5 × 1 s
2	ci-job-tool-fallback.yaml	tool-fallback	101	Corrupt helm for its second-source case	1.5x	none	1665	1	46367122133	141675790108	22	-	1.5 × 1 s
7	ci-job-tool-fallback.yaml	tool-fallback	102	Run ./.github/actions/install-helm	bounded other work	dropped-by-logs bounds	1664	-	-	-	22	-	380 s
2	ci-job-tool-fallback.yaml	tool-fallback	103	Read the helm-second-source case	1.5x	none	1664	1	46727323562	142943821176	22	-	1.5 × 1 s
2	ci-job-tool-fallback.yaml	tool-fallback	104	Corrupt gotestsum for its primary case	1.5x	none	1418	1	46581912792	142421601007	22	-	1.5 × 1 s
7	ci-job-tool-fallback.yaml	tool-fallback	105	Run ./.github/actions/install-gotestsum	bounded other work	dropped-by-logs bounds	1419	-	-	-	22	-	380 s
2	ci-job-tool-fallback.yaml	tool-fallback	106	Read the gotestsum-primary case	1.5x	none	1418	1	46172999207	141066999820	22	-	1.5 × 1 s
2	ci-job-tool-fallback.yaml	tool-fallback	107	Corrupt gotestsum for its second-source case	1.5x	none	1418	1	47291188315	144916785204	22	-	1.5 × 1 s
7	ci-job-tool-fallback.yaml	tool-fallback	108	Run ./.github/actions/install-gotestsum	bounded other work	dropped-by-logs bounds	1417	-	-	-	22	-	380 s
2	ci-job-tool-fallback.yaml	tool-fallback	109	Read the gotestsum-second-source case	1.5x	none	1417	1	46699782284	142839809316	22	-	1.5 × 1 s
2	ci-job-tool-fallback.yaml	tool-fallback	110	Print what every tool answers now	1.5x	none	1663	1	46172999207	141066999820	22	-	1.5 × 1 s
2	ci-job-tool-fallback.yaml	tool-fallback	111	Read what the stand-in curl measured of every fetch	1.5x	none	1663	1	46349604744	141620569612	22	-	1.5 × 1 s
2	ci-job-tool-fallback.yaml	tool-fallback	113	Stop routing this job through the fault	1.5x	none	1726	1	46427417164	141893033132	22	-	1.5 × 1 s
2	ci-job-typecheck.yaml	typecheck	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	9287	78	47053028792	144073194508	10	-	1.5 × 78 s
4	ci-job-typecheck.yaml	typecheck	2	Run actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e	1.5x	none	9277	123	46512170516	142206008744	10	-	1.5 × 123 s
4	ci-job-typecheck.yaml	typecheck	3	Run actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9	1.5x	none	9260	139	47137430533	144383786695	10	-	1.5 × 139 s
2	ci-results.yaml	go-checks	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	12	22	46705719362	142851180869	30	-	1.5 × 22 s
2	ci-results.yaml	go-checks	2	Run actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e	1.5x	none	12	8	46418430259	141847028487	30	-	1.5 × 8 s
2	ci-results.yaml	go-checks	3	Run actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9	1.5x	none	12	36	46418430259	141847028487	30	-	1.5 × 36 s
2	ci-results.yaml	go-checks	4	Read the service's settings back	1.5x	none	12	1	46722239414	142910487974	30	-	1.5 × 1 s
2	ci.yaml	changes	3	Run actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9	1.5x	none	14314	55	47282419198	144873937813	40	-	1.5 × 55 s
2	ci.yaml	changes	4	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	14381	38	47204580304	144612080301	40	-	1.5 × 38 s
7	ci.yaml	changes	5	Install the Go packages/daemon/go.mod names	bounded other work	none	14289	57	46520065252	142206102363	40	-	320 s + 1.5 × 57 s
5	ci.yaml	changes	6	Setup Bun	bounded other work	none	14360	34	47089829006	144195528607	40	-	190 s + 1.5 × 34 s
4	ci.yaml	changes	7	Install dependencies	bounded alone	none	14314	163	46935816404	143657109537	40	90	2 × (90 + 5) + 10 s
2	ci.yaml	changes	8	Find the commit this run's change is measured against	1.5x	none	11941	76	46356944094	141643135620	40	-	1.5 × 76 s
2	ci.yaml	changes	9	Run actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9	1.5x	none	13797	14	47244477265	144744044785	40	-	1.5 × 14 s
3	ci.yaml	changes	10	Compute every filter from what each job reads	1.5x	none	14282	112	46421015080	141855885573	40	-	1.5 × 112 s
2	ci.yaml	priority-conflicts	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	13540	25	47204508845	144613549175	10	-	1.5 × 25 s
2	ci.yaml	priority-conflicts	2	Check this change against every approved or queued priority pull request	1.5x	none	13219	32	46261800648	141345919525	10	-	1.5 × 32 s
2	ci.yaml	pr-title	2	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	13212	16	47204580304	144612079828	10	-	1.5 × 16 s
2	ci.yaml	pr-title	3	Check the pull request's title, body, branch name, commits, comments and reviews	1.5x	none	13180	22	46726238886	142924893027	10	-	1.5 × 22 s
2	ci.yaml	private-names	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	942	60	47050758146	144061797929	10	-	1.5 × 60 s
2	ci.yaml	changelog-fragments	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	8127	25	47206324515	144611379353	5	-	1.5 × 25 s
2	ci.yaml	changelog-fragments	2	Warn about added changelog fragments	1.5x	none	8126	52	47206324515	144611379353	5	-	1.5 × 52 s
2	ci.yaml	cancel-started	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	1881	8	47050763132	144061817587	10	-	1.5 × 8 s
2	ci.yaml	cancel-started	2	Run .github/scripts/cancel-started-act.sh	1.5x	none	1878	14	47116815542	144289902122	10	-	1.5 × 14 s
2	ci.yaml	ci-ok	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	15318	10	47193970586	144618068409	189	-	1.5 × 10 s
91	ci.yaml	ci-ok	6	Hold a failing verdict until this group is the front of the queue	1.5x	none	180	3624	46929475379	143648080254	189	-	1.5 × 3624 s
3	codeql.yaml	analyze	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	9801	83	46948477667	143703110595	60	-	1.5 × 83 s
2	codeql.yaml	analyze	2	Run actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e	1.5x	none	9789	37	46491670332	142105594974	60	-	1.5 × 37 s
2	codeql.yaml	analyze	3	Initialize CodeQL	1.5x	none	9776	73	46839880832	143317479544	60	-	1.5 × 73 s
2	dispatch-browser-nightly.yaml	re-record	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	64	29	47198176259	144618922807	30	-	1.5 × 29 s
2	dispatch-browser-nightly.yaml	re-record	2	Run actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e	1.5x	none	64	17	47000414121	143899526250	30	-	1.5 × 17 s
2	dispatch-browser-nightly.yaml	re-record	3	Run actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9	1.5x	none	64	4	46901808256	143533165629	30	-	1.5 × 4 s
4	dispatch-browser-nightly.yaml	re-record	4	Run ./.github/actions/setup-bun	bounded other work	none	64	3	46451619807	141963400121	30	-	190 s + 1.5 × 3 s
4	dispatch-browser-nightly.yaml	re-record	5	Run bun install --frozen-lockfile	bounded alone	none	64	69	47118230280	144294952554	30	105	2 × (105 + 5) + 10 s
2	dispatch-browser-nightly.yaml	re-record	9	Install Playwright Chromium	1.5x	none	64	23	47166856188	144469220218	30	-	1.5 × 23 s
2	dispatch-browser.yaml	binaries	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	13056	66	47052946230	144071586411	10	-	1.5 × 66 s
2	dispatch-browser.yaml	binaries	2	Run actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e	1.5x	none	13049	60	46911120773	143568881796	10	-	1.5 × 60 s
2	dispatch-browser.yaml	binaries	3	Run actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9	1.5x	none	13033	72	47223415177	144682665072	10	-	1.5 × 72 s
3	dispatch-browser.yaml	dashboard	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	5627	84	46935816404	143659547586	6	-	1.5 × 84 s
4	dispatch-browser.yaml	dashboard	2	Run ./.github/actions/setup-bun	bounded other work	none	5627	19	47255389186	144788319304	6	-	190 s + 1.5 × 19 s
4	dispatch-browser.yaml	dashboard	3	Run bun install --frozen-lockfile	bounded alone	none	5587	245	46913226581	143583687204	6	105	2 × (105 + 5) + 10 s
16	dispatch-browser.yaml	shard	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	69469	632	46687006690	142791945569	40	-	1.5 × 632 s
3	dispatch-browser.yaml	shard	2	Download the binaries, first read	1.5x	none	69446	117	46373452838	141696239831	40	-	1.5 × 117 s
2	dispatch-browser.yaml	shard	4	Download the binaries again, after a first attempt that did not complete	1.5x	none	60	24	47358779177	145157269189	40	-	1.5 × 24 s
5	dispatch-browser.yaml	shard	7	Run ./.github/actions/setup-bun	bounded other work	none	69422	58	46897001695	143522666959	40	-	190 s + 1.5 × 58 s
4	dispatch-browser.yaml	shard	8	Run bun install --frozen-lockfile	bounded alone	none	68898	1290	46917235702	143594936840	40	90	2 × (90 + 5) + 10 s
2	dispatch-browser.yaml	shard	10	Download the dashboard, first read	1.5x	none	30631	26	47326767300	145052649279	40	-	1.5 × 26 s
2	dispatch-browser.yaml	shard	12	Download the dashboard again, after a first attempt that did not complete	1.5x	none	46	3	46729186125	142947701989	40	-	1.5 × 3 s
2	dispatch-browser.yaml	alone	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	13197	68	47050701237	144063948221	18	-	1.5 × 68 s
3	dispatch-browser.yaml	alone	2	Download the binaries, first read	1.5x	none	13189	89	46195988968	141140257784	18	-	1.5 × 89 s
2	dispatch-browser.yaml	alone	4	Download the binaries again, after a first attempt that did not complete	1.5x	none	15	35	46707558766	142865078389	18	-	1.5 × 35 s
6	dispatch-browser.yaml	alone	7	Run ./.github/actions/setup-bun	bounded other work	none	13186	112	46929323281	143634761432	18	-	190 s + 1.5 × 112 s
4	dispatch-browser.yaml	alone	8	Run bun install --frozen-lockfile	bounded alone	none	13151	902	46936891216	143677061911	18	90	2 × (90 + 5) + 10 s
2	dispatch-browser.yaml	alone	10	Download the dashboard, first read	1.5x	none	6512	25	47241894906	144749730236	18	-	1.5 × 25 s
2	dispatch-browser.yaml	alone	12	Download the dashboard again, after a first attempt that did not complete	1.5x	none	6	2	46732386340	142955128698	18	-	1.5 × 2 s
2	dispatch-browser.yaml	multiprocess	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	3928	55	47161636583	144475383736	22	-	1.5 × 55 s
2	dispatch-browser.yaml	multiprocess	2	Run actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e	1.5x	none	3922	67	47075122718	144151744146	22	-	1.5 × 67 s
4	dispatch-browser.yaml	multiprocess	3	Run actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9	1.5x	none	3911	133	46440278638	141930216921	22	-	1.5 × 133 s
4	dispatch-browser.yaml	multiprocess	4	Run ./.github/actions/setup-bun	bounded other work	none	3911	10	47308351179	144965570548	22	-	190 s + 1.5 × 10 s
4	dispatch-browser.yaml	multiprocess	5	Run bun install --frozen-lockfile	bounded alone	none	3902	722	47035563031	144011743876	22	90	2 × (90 + 5) + 10 s
2	dispatch-browser.yaml	multiprocess	7	Download the dashboard, first read	1.5x	none	1651	21	47071315421	144135652960	22	-	1.5 × 21 s
2	dispatch-browser.yaml	multiprocess	9	Download the dashboard again, after a first attempt that did not complete	1.5x	none	2	2	46912131987	143582773917	22	-	1.5 × 2 s
3	dispatch-browser.yaml	multiprocess	13	Install Playwright Chromium	1.5x	none	3867	100	46961909119	143763481299	22	-	1.5 × 100 s
6	dispatch-browser.yaml	multiprocess	14	Pull the multiprocess stack's Postgres image	bounded other work	none	3854	137	46644478622	142634200893	22	-	120 s + 1.5 × 137 s
2	dispatch-browser.yaml	embedder	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	10350	78	47043975182	144044959607	19	-	1.5 × 78 s
2	dispatch-browser.yaml	embedder	2	Run actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e	1.5x	none	10346	67	47112225063	144277670435	19	-	1.5 × 67 s
2	dispatch-browser.yaml	embedder	3	Run actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9	1.5x	none	10341	20	46094847318	140823931453	19	-	1.5 × 20 s
4	dispatch-browser.yaml	embedder	4	Run ./.github/actions/setup-bun	bounded other work	none	10336	29	46258745965	141336981512	19	-	190 s + 1.5 × 29 s
4	dispatch-browser.yaml	embedder	5	Run bun install --frozen-lockfile	bounded alone	none	10285	998	46839509446	143317286529	19	90	2 × (90 + 5) + 10 s
2	dispatch-browser.yaml	embedder	7	Download the dashboard, first read	1.5x	none	4061	10	46774619966	143099163465	19	-	1.5 × 10 s
2	dispatch-browser.yaml	embedder	9	Download the dashboard again, after a first attempt that did not complete	1.5x	none	6	2	47342079861	145089658504	19	-	1.5 × 2 s
6	dispatch-browser.yaml	embedder	12	Install Playwright Chromium	1.5x	none	10184	231	46282040174	141408417763	19	-	1.5 × 231 s
6	dispatch-browser.yaml	embedder	13	Pull the embedder stack's Postgres image	bounded other work	none	10149	133	46875993724	143446579325	19	-	120 s + 1.5 × 133 s
2	dispatch-browser.yaml	visual	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	3956	49	46935986512	143659282080	15	-	1.5 × 49 s
2	dispatch-browser.yaml	visual	2	Run actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e	1.5x	none	3947	56	47148971545	144416527754	15	-	1.5 × 56 s
6	dispatch-browser.yaml	visual	3	Run actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9	1.5x	none	3936	230	47211788445	144646706050	15	-	1.5 × 230 s
4	dispatch-browser.yaml	visual	4	Run ./.github/actions/setup-bun	bounded other work	none	3936	10	46999410500	143896603753	15	-	190 s + 1.5 × 10 s
4	dispatch-browser.yaml	visual	5	Run bun install --frozen-lockfile	bounded alone	none	3929	723	47195945203	144601286784	15	90	2 × (90 + 5) + 10 s
2	dispatch-browser.yaml	visual	7	Download the dashboard, first read	1.5x	none	1672	23	46960968546	143759482519	15	-	1.5 × 23 s
2	dispatch-browser.yaml	visual	9	Download the dashboard again, after a first attempt that did not complete	1.5x	none	1	2	46732386340	142955128754	15	-	1.5 × 2 s
7	dispatch-browser.yaml	visual	11	Pull the pinned Playwright copy	bounded other work	none	3868	166	47205526839	144626400000	15	-	120 s + 1.5 × 166 s
4	dispatch-browser.yaml	visual	12	Pull the stack's Postgres image	bounded other work	none	3859	56	46659629237	142690261054	15	-	120 s + 1.5 × 56 s
2	dispatch-browser.yaml	merge	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	11054	73	47043997321	144053642662	5	-	1.5 × 73 s
4	dispatch-browser.yaml	merge	2	Run ./.github/actions/setup-bun	bounded other work	none	11052	27	46657309286	142690358172	5	-	190 s + 1.5 × 27 s
4	dispatch-browser.yaml	merge	3	Run bun install --frozen-lockfile	bounded alone	none	10956	245	47109983906	144280825190	5	90	2 × (90 + 5) + 10 s
4	dispatch-browser.yaml	merge	4	Download every leg's blob report	1.5x	none	11013	186	47172114753	144530221996	5	-	1.5 × 186 s
2	dispatch-unit-repeat.yaml	repeat	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	1638	39	47226143760	144680841039	10	-	1.5 × 39 s
4	dispatch-unit-repeat.yaml	repeat	2	Run ./.github/actions/setup-bun	bounded other work	none	1638	6	47349874137	145099178236	10	-	190 s + 1.5 × 6 s
4	dispatch-unit-repeat.yaml	repeat	3	Run bun install --frozen-lockfile	bounded alone	none	1348	531	46931229862	143640070063	10	90	2 × (90 + 5) + 10 s
3	dispatch-unit-repeat.yaml	repeat	4	Install zsh	bounded other work	none	488	64	47009152798	143922179734	140	-	44 s + 1.5 × 64 s
2	docs-pages.yaml	site_names	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	127	5	47056554354	144103359388	10	-	1.5 × 5 s
2	docs-pages.yaml	site_names	2	Run actions/download-artifact@3e5f45b2cfb9172054b4087a40e8e0b5a5461e7c	1.5x	none	127	8	46604375298	142499610701	10	-	1.5 × 8 s
2	docs-site.yaml	build	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	11879	60	47053027741	144072124599	25	-	1.5 × 60 s
4	docs-site.yaml	build	2	Run ./.github/actions/setup-bun	bounded other work	none	11876	31	46603329095	142491930839	25	-	190 s + 1.5 × 31 s
2	docs-site.yaml	build	3	Run actions/setup-node@820762786026740c76f36085b0efc47a31fe5020	1.5x	none	11874	21	46254990035	141323882177	25	-	1.5 × 21 s
4	docs-site.yaml	build	4	Run actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e	1.5x	none	11860	131	47229463465	144702754442	25	-	1.5 × 131 s
4	docs-site.yaml	build	5	Run actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9	1.5x	none	11839	153	46430543132	141894795946	25	-	1.5 × 153 s
4	docs-site.yaml	build	6	Run bun install --frozen-lockfile	bounded alone	none	11785	623	47039859041	144030697251	25	90	2 × (90 + 5) + 10 s
3	docs-site.yaml	build	9	Install Playwright Chromium	1.5x	none	11685	93	46451576330	141971277698	25	-	1.5 × 93 s
2	docs-site.yaml	build	10	Read the service's settings back	1.5x	none	11722	5	46268250712	141366834640	25	-	1.5 × 5 s
2	docs-site.yaml	private-names	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	10860	17	47211196285	144652010987	10	-	1.5 × 17 s
5	docs-site.yaml	private-names	2	Run actions/download-artifact@3e5f45b2cfb9172054b4087a40e8e0b5a5461e7c	1.5x	none	10860	182	46912131987	143585563304	10	-	1.5 × 182 s
2	e2e.yaml	select	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	388	35	47213365291	144636313776	10	-	1.5 × 35 s
2	e2e.yaml	proof	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	1276	62	46947017788	143698484213	10	-	1.5 × 62 s
7	e2e.yaml	proof	2	Install tmux	bounded other work	new-step bounds	0	-	-	-	20	-	420 s
2	e2e.yaml	proof	3	Install this proof's packages	1.5x	none	208	54	46993120966	143867181267	20	-	1.5 × 54 s
4	e2e.yaml	proof	4	Run ./.github/actions/setup-bun	bounded other work	none	742	6	47236301859	144721503855	20	-	190 s + 1.5 × 6 s
4	e2e.yaml	proof	5	Run bun install --frozen-lockfile	bounded alone	none	742	362	46947017788	143698484305	20	90	2 × (90 + 5) + 10 s
10	e2e.yaml	proof	6	Run ./.github/actions/install-jj	bounded other work	none	959	6	47236301859	144721503904	20	-	570 s + 1.5 × 6 s
4	e2e.yaml	proof	7	Run ./.github/actions/install-omp	bounded other work	none	184	8	46551362345	142315474113	20	-	190 s + 1.5 × 8 s
4	e2e.yaml	proof	8	Run actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e	1.5x	none	1276	138	46118973239	140899115294	10	-	1.5 × 138 s
2	e2e.yaml	proof	9	Read the service's settings back	1.5x	none	1276	1	46560305896	142345988422	10	-	1.5 × 1 s
2	image-candidate.yaml	listener	2	Run actions/download-artifact@3e5f45b2cfb9172054b4087a40e8e0b5a5461e7c	1.5x	none	6	6	46950688699	143710718811	15	-	1.5 × 6 s
4	image-candidate.yaml	listener	4	Push the candidate	bounded other work	none	6	80	46950688699	143710718811	15	-	120 s + 1.5 × 80 s
2	large-pr-label.yaml	label	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	5195	29	47206323709	144611374020	10	-	1.5 × 29 s
2	large-pr-lanes.yaml	ci-ok	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	444	16	47206733135	144612851100	180	-	1.5 × 16 s
2	large-pr-lanes.yaml	lead	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	403	4	46961909119	143752018075	10	-	1.5 × 4 s
2	main-bypass-check.yaml	bypass-check	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	441	3	46150358707	140995434123	10	-	1.5 × 3 s
2	merge-group-removed.yaml	cancel-removed-group	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	1456	7	46405838630	141803823762	5	-	1.5 × 7 s
2	merge-group-removed.yaml	cancel-removed-group	2	Cancel the removed group's ci.yaml run	1.5x	none	1456	24	46737397439	142964894252	5	-	1.5 × 24 s
3	pr-title.yaml	pr-title	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	17765	89	46959092737	143742767262	10	-	1.5 × 89 s
2	pr-title.yaml	pr-title	2	Check the title, body, branch name, commits, comments and reviews	1.5x	none	17738	65	46263292131	141347558462	10	-	1.5 × 65 s
3	private-names.yaml	private-names	1	Check out main's commit, whose scripts run	1.5x	none	11376	85	46936125532	143658607653	10	-	1.5 × 85 s
3	private-names.yaml	private-names	2	Check out the pull request's head, which is read and never run	1.5x	none	11376	88	46938030143	143664701468	10	-	1.5 × 88 s
2	private-names.yaml	private-names	4	Check the title, body, branch name, commits, comments and reviews	1.5x	none	11363	23	46690055297	142794638373	10	-	1.5 × 23 s
6	release-envoy-infra.yaml	build	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	254	238	46847017253	143356852217	40	-	1.5 × 238 s
2	release-envoy-infra.yaml	build	2	Run actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e	1.5x	none	254	12	47120028863	144301357387	40	-	1.5 × 12 s
4	release-envoy-infra.yaml	build	3	Run actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9	1.5x	none	254	144	46195813318	141139006615	40	-	1.5 × 144 s
2	release-envoy-infra.yaml	build	4	Determine next version	1.5x	none	254	6	47304895953	144948830992	40	-	1.5 × 6 s
7	release-envoy-infra.yaml	build	9	Install the Pulumi CLI	bounded other work	none	70	8	46307264923	141485575120	40	-	380 s + 1.5 × 8 s
2	release-envoy-infra.yaml	build	12	Check this job holds no credential (tripwire)	1.5x	none	254	1	46126112542	140920990060	40	-	1.5 × 1 s
5	release-envoy-infra.yaml	publish	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	70	190	47351470062	145139021696	10	-	1.5 × 190 s
2	release-envoy-infra.yaml	publish	2	Run actions/download-artifact@3e5f45b2cfb9172054b4087a40e8e0b5a5461e7c	1.5x	none	70	16	46844434882	143350693102	10	-	1.5 × 16 s
2	release-envoy-infra.yaml	publish	3	Check build's archives and write SHA256SUMS	1.5x	none	70	1	47351470062	145139021696	10	-	1.5 × 1 s
2	release-envoy-infra.yaml	publish	4	Tag release	1.5x	none	70	22	46957950632	143760284856	10	-	1.5 × 22 s
2	release-envoy-infra.yaml	publish	6	Create GitHub release	1.5x	none	70	19	47314124608	145027655554	10	-	1.5 × 19 s
2	release-envoy-listener.yaml	targets	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	249	31	46978934766	143814206202	10	-	1.5 × 31 s
2	release-envoy-listener.yaml	targets	3	Check this job holds no credential (tripwire)	1.5x	none	249	1	46131573247	140937669980	10	-	1.5 × 1 s
2	release-envoy-listener.yaml	build	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	498	35	47129800614	144337316168	10	-	1.5 × 35 s
4	release-envoy-listener.yaml	build	2	Run ./.github/actions/setup-bun	bounded other work	none	498	5	47130253614	144376834867	10	-	190 s + 1.5 × 5 s
4	release-envoy-listener.yaml	build	3	Run bun install --frozen-lockfile	bounded alone	none	498	362	46864666316	143405843466	10	90	2 × (90 + 5) + 10 s
2	release-envoy-listener.yaml	build	4	Run actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e	1.5x	none	498	21	46808783507	143216268800	10	-	1.5 × 21 s
2	release-envoy-listener.yaml	build	8	Check this job holds no credential (tripwire)	1.5x	none	498	1	46797062261	143173931672	10	-	1.5 × 1 s
2	release-envoy-listener.yaml	docker	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	498	32	46748312922	143005631492	80	-	1.5 × 32 s
4	release-envoy-listener.yaml	docker	2	Run docker/setup-buildx-action@f87e5991a6d7451dcb8d9637bfbc97413f497069	1.5x	none	498	68	46832257310	143298519012	80	-	1.5 × 157 s
2	release-envoy-listener.yaml	docker	3	Run actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e	1.5x	none	498	26	46959910914	143753657242	80	-	1.5 × 26 s
4	release-envoy-listener.yaml	docker	4	Run ./.github/actions/setup-bun	bounded other work	none	498	7	46231182753	141248134998	80	-	190 s + 1.5 × 7 s
4	release-envoy-listener.yaml	docker	5	Run bun install --frozen-lockfile	bounded alone	none	498	1863	46874372411	143437646829	80	100	2 × (100 + 5) + 10 s
2	release-envoy-listener.yaml	docker	13	Check this job holds no credential (tripwire)	1.5x	none	498	2	46834400745	143303837086	80	-	1.5 × 2 s
2	release-envoy-listener.yaml	docker_push	1	Run actions/download-artifact@3e5f45b2cfb9172054b4087a40e8e0b5a5461e7c	1.5x	none	231	5	47111746359	144281377356	10	-	1.5 × 5 s
2	release-envoy-listener.yaml	docker_push	2	Run actions/download-artifact@3e5f45b2cfb9172054b4087a40e8e0b5a5461e7c	1.5x	none	231	15	47369491718	145212952310	10	-	1.5 × 15 s
4	release-envoy-listener.yaml	docker_push	4	Push the archive by its digest	bounded other work	none	230	59	46765093287	143068429234	10	-	120 s + 1.5 × 59 s
2	release-envoy-listener.yaml	merge_window_docker	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	272	27	47130253614	144369704706	20	-	1.5 × 32 s
4	release-envoy-listener.yaml	merge_window_docker	2	Run docker/setup-buildx-action@f87e5991a6d7451dcb8d9637bfbc97413f497069	1.5x	none	272	157	46832257310	143297828475	20	-	1.5 × 157 s
2	release-envoy-listener.yaml	merge_window_docker	7	Check this job holds no credential (tripwire)	1.5x	none	272	1	46576031946	142399061265	20	-	1.5 × 2 s
2	release-envoy-listener.yaml	merge_window_push	1	Run actions/download-artifact@3e5f45b2cfb9172054b4087a40e8e0b5a5461e7c	1.5x	none	231	4	46682910248	142791742624	10	-	1.5 × 5 s
2	release-envoy-listener.yaml	merge_window_push	2	Run actions/download-artifact@3e5f45b2cfb9172054b4087a40e8e0b5a5461e7c	1.5x	none	231	14	46552989665	142321468994	10	-	1.5 × 15 s
4	release-envoy-listener.yaml	merge_window_push	4	Push the archive by its digest	bounded other work	none	228	33	46927236956	143626349030	10	-	120 s + 1.5 × 59 s
5	release-envoy-listener.yaml	image_index	1	Run actions/download-artifact@3e5f45b2cfb9172054b4087a40e8e0b5a5461e7c	1.5x	none	131	181	46737082483	142976012896	10	-	1.5 × 181 s
4	release-envoy-listener.yaml	image_index	3	Create the image index	bounded other work	none	243	20	46104839807	140857060758	10	-	120 s + 1.5 × 76 s
5	release-envoy-listener.yaml	merge_window_index	1	Run actions/download-artifact@3e5f45b2cfb9172054b4087a40e8e0b5a5461e7c	1.5x	none	130	5	47130253614	144388076628	10	-	1.5 × 181 s
4	release-envoy-listener.yaml	merge_window_index	3	Create the image index	bounded other work	none	129	76	46691457963	142820683430	10	-	120 s + 1.5 × 76 s
6	release-envoy-listener.yaml	release_build	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	242	231	46832257310	143297865922	10	-	1.5 × 231 s
2	release-envoy-listener.yaml	release_build	2	Determine next version	1.5x	none	242	1	46042166485	140656601818	10	-	1.5 × 1 s
7	release-envoy-listener.yaml	release_build	3	Run ./.github/actions/install-changie	bounded other work	none	159	1	46797062261	143173781902	10	-	380 s + 1.5 × 1 s
2	release-envoy-listener.yaml	release_build	4	Render this release's changelog entries	1.5x	none	159	66	47369491718	145183213197	10	-	1.5 × 66 s
2	release-envoy-listener.yaml	release_build	6	Run actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e	1.5x	none	159	34	46927236956	143625397331	10	-	1.5 × 34 s
2	release-envoy-listener.yaml	release_build	10	Check this job holds no credential (tripwire)	1.5x	none	242	1	46138943394	140961386691	10	-	1.5 × 1 s
2	release-envoy-listener.yaml	release_names	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	50	6	46954479006	143732871379	10	-	1.5 × 6 s
2	release-envoy-listener.yaml	release_names	2	Run ./.github/actions/private-names-release-notes	1.5x	none	50	2	46797062261	143176400536	10	-	1.5 × 2 s
8	release-envoy-listener.yaml	release_publish	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	241	285	46836615596	143317668775	10	-	1.5 × 285 s
3	release-envoy-listener.yaml	release_publish	2	Determine latest	bounded other work	none	241	23	46927236956	143639451000	10	-	120 s + 1.5 × 23 s
2	release-envoy-listener.yaml	release_publish	5	Confirm the version	1.5x	none	149	1	46042166485	140662400149	10	-	1.5 × 1 s
2	release-envoy-listener.yaml	release_publish	6	Run actions/download-artifact@3e5f45b2cfb9172054b4087a40e8e0b5a5461e7c	1.5x	none	149	4	46797062261	143179728240	10	-	1.5 × 4 s
2	release-envoy-listener.yaml	release_publish	7	Run actions/download-artifact@3e5f45b2cfb9172054b4087a40e8e0b5a5461e7c	1.5x	none	149	8	46797062261	143179728240	10	-	1.5 × 8 s
2	release-envoy-listener.yaml	release_publish	8	Check the hand-over and write SHA256SUMS	1.5x	none	149	1	46797062261	143179728240	10	-	1.5 × 1 s
2	release-envoy-listener.yaml	release_publish	9	Tag release	1.5x	none	149	20	46797062261	143179728240	10	-	1.5 × 20 s
2	release-envoy-listener.yaml	release_publish	12	Create or update GitHub release	1.5x	none	149	12	46797062261	143179728240	10	-	1.5 × 12 s
2	release-envoy-listener.yaml	release_publish	13	Run actions/download-artifact@3e5f45b2cfb9172054b4087a40e8e0b5a5461e7c	1.5x	none	127	3	46797062261	143179728240	10	-	1.5 × 3 s
2	release-envoy-listener.yaml	release_publish	14	Write the changelog into the release body	1.5x	none	127	3	46561272239	142353183226	10	-	1.5 × 3 s
6	release.yaml	legion_build	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	277	237	46722655068	142937584196	15	-	1.5 × 237 s
2	release.yaml	legion_build	2	Determine next version	1.5x	none	277	1	46691535187	142804668551	15	-	1.5 × 1 s
2	release.yaml	legion_build	3	Resolve plugin versions for the smoke test and worker image	1.5x	none	277	1	47056554610	144089346455	15	-	1.5 × 1 s
2	release.yaml	legion_build	5	Run actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e	1.5x	none	162	55	47024277430	143983243862	15	-	1.5 × 55 s
5	release.yaml	legion_build	6	Run actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9	1.5x	none	162	182	47024277430	143983243862	15	-	1.5 × 182 s
7	release.yaml	legion_build	10	Run ./.github/actions/install-changie	bounded other work	none	161	2	46569575806	142379604542	15	-	380 s + 1.5 × 2 s
2	release.yaml	legion_build	11	Render this release's changelog entries	1.5x	none	161	27	47250732427	144771328126	15	-	1.5 × 27 s
2	release.yaml	legion_build	13	Check this job holds no credential (tripwire)	1.5x	none	276	1	46863274428	143397935224	15	-	1.5 × 1 s
2	release.yaml	legion_names	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	49	5	46850665917	143375507691	10	-	1.5 × 5 s
2	release.yaml	legion_names	2	Run ./.github/actions/private-names-release-notes	1.5x	none	49	3	47226314224	144703855926	10	-	1.5 × 3 s
6	release.yaml	pi_envoy_build	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	276	222	46832257667	143294128662	10	-	1.5 × 222 s
2	release.yaml	pi_envoy_build	2	Determine next version	1.5x	none	276	1	46850665917	143369171049	10	-	1.5 × 1 s
7	release.yaml	pi_envoy_build	3	Run ./.github/actions/install-changie	bounded other work	none	104	2	46550892249	142313708006	10	-	380 s + 1.5 × 2 s
2	release.yaml	pi_envoy_build	4	Render this release's changelog entries	1.5x	none	104	9	47369491797	145216333732	10	-	1.5 × 9 s
4	release.yaml	pi_envoy_build	6	Run ./.github/actions/setup-bun	bounded other work	none	104	4	46805674841	143211965996	10	-	190 s + 1.5 × 4 s
4	release.yaml	pi_envoy_build	7	Install dependencies	bounded alone	none	104	409	46869646066	143431254352	10	90	2 × (90 + 5) + 10 s
2	release.yaml	pi_envoy_build	14	Check this job holds no credential (tripwire)	1.5x	none	276	1	47024277430	143983243795	10	-	1.5 × 1 s
2	release.yaml	pi_envoy_names	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	5	3	47351470370	145161867435	10	-	1.5 × 3 s
2	release.yaml	pi_envoy_names	2	Run ./.github/actions/private-names-release-notes	1.5x	none	5	2	47351470370	145161867435	10	-	1.5 × 2 s
9	release.yaml	pi_legion_build	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	276	415	47040070530	144034838187	10	-	1.5 × 415 s
2	release.yaml	pi_legion_build	2	Determine next version	1.5x	none	276	1	46413889855	141847111785	10	-	1.5 × 1 s
7	release.yaml	pi_legion_build	3	Run ./.github/actions/install-changie	bounded other work	none	117	3	46655596547	142671510768	10	-	380 s + 1.5 × 3 s
2	release.yaml	pi_legion_build	4	Render this release's changelog entries	1.5x	none	117	13	46959911264	143748263301	10	-	1.5 × 13 s
4	release.yaml	pi_legion_build	6	Run ./.github/actions/setup-bun	bounded other work	none	117	5	46615634238	142534964059	10	-	190 s + 1.5 × 5 s
4	release.yaml	pi_legion_build	7	Install dependencies	bounded alone	none	117	12	47130253770	144354145947	10	90	2 × (90 + 5) + 10 s
2	release.yaml	pi_legion_build	14	Check this job holds no credential (tripwire)	1.5x	none	276	1	46215369890	141203814639	10	-	1.5 × 1 s
2	release.yaml	pi_legion_names	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	17	3	46850665917	143370817099	10	-	1.5 × 3 s
2	release.yaml	pi_legion_names	2	Run ./.github/actions/private-names-release-notes	1.5x	none	17	2	46811559306	143224318310	10	-	1.5 × 2 s
14	release.yaml	claude_envoy_build	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	277	759	47052206273	144068242150	15	-	1.5 × 759 s
2	release.yaml	claude_envoy_build	2	Determine next version	1.5x	none	277	1	47078080507	144154531247	15	-	1.5 × 1 s
7	release.yaml	claude_envoy_build	3	Run ./.github/actions/install-changie	bounded other work	none	124	1	46691535187	142804668601	15	-	380 s + 1.5 × 1 s
2	release.yaml	claude_envoy_build	4	Render this release's changelog entries	1.5x	none	124	14	47304901659	144956020325	15	-	1.5 × 14 s
4	release.yaml	claude_envoy_build	6	Run ./.github/actions/setup-bun	bounded other work	none	124	7	47282156345	144874579765	15	-	190 s + 1.5 × 7 s
4	release.yaml	claude_envoy_build	7	Install dependencies	bounded alone	none	124	12	47351470370	145151547389	15	90	2 × (90 + 5) + 10 s
2	release.yaml	claude_envoy_build	11	Put the checked build into the checkout	1.5x	none	124	1	46056309546	140699571706	15	-	1.5 × 1 s
2	release.yaml	claude_envoy_build	18	Check this job holds no credential (tripwire)	1.5x	none	277	1	47056554610	144089346391	15	-	1.5 × 1 s
2	release.yaml	claude_envoy_names	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	124	6	46195813492	141145364498	10	-	1.5 × 6 s
2	release.yaml	claude_envoy_names	2	Run ./.github/actions/private-names-packed-plugin	1.5x	none	124	5	46811559306	143223969974	10	-	1.5 × 5 s
2	release.yaml	claude_envoy_names	3	Run ./.github/actions/private-names-release-notes	1.5x	none	20	2	46811559306	143223969974	10	-	1.5 × 2 s
9	release.yaml	publish	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	278	414	47040070530	144045537859	10	-	1.5 × 414 s
2	release.yaml	publish	2	Run actions/setup-node@820762786026740c76f36085b0efc47a31fe5020	1.5x	none	132	14	46954479839	143739641910	10	-	1.5 × 14 s
2	release.yaml	publish	3	pi-envoy: Download the tarball	1.5x	none	99	2	46808783823	143220191351	10	-	1.5 × 2 s
2	release.yaml	publish	4	pi-envoy: Check the hand-over	1.5x	none	99	1	46056309546	140703197857	10	-	1.5 × 1 s
2	release.yaml	publish	6	pi-envoy: Tag release	1.5x	none	98	10	47304901659	144969689573	10	-	1.5 × 10 s
2	release.yaml	publish	7	pi-envoy: Push tag	1.5x	none	98	5	47351470370	145176883941	10	-	1.5 × 5 s
2	release.yaml	publish	8	pi-envoy: Create GitHub release	1.5x	none	98	15	46954479839	143739641910	10	-	1.5 × 15 s
2	release.yaml	publish	9	pi-envoy: Download the changelog entries	1.5x	none	18	2	47351470370	145176883941	10	-	1.5 × 2 s
2	release.yaml	publish	10	pi-envoy: Write the changelog into the release body	1.5x	none	18	3	46173509690	141077261900	10	-	1.5 × 3 s
2	release.yaml	publish	11	pi-legion: Download the tarball	1.5x	none	110	2	46378462663	141717160228	10	-	1.5 × 2 s
2	release.yaml	publish	12	pi-legion: Check the hand-over	1.5x	none	110	1	46413889855	141858552118	10	-	1.5 × 1 s
2	release.yaml	publish	14	pi-legion: Tag release	1.5x	none	110	23	47185378261	144568823779	10	-	1.5 × 23 s
2	release.yaml	publish	15	pi-legion: Push tag	1.5x	none	110	5	47033913346	144010644807	10	-	1.5 × 5 s
2	release.yaml	publish	16	pi-legion: Create GitHub release	1.5x	none	110	8	46574699769	142405046639	10	-	1.5 × 8 s
2	release.yaml	publish	17	pi-legion: Download the changelog entries	1.5x	none	44	2	47351470370	145176883941	10	-	1.5 × 2 s
2	release.yaml	publish	18	pi-legion: Write the changelog into the release body	1.5x	none	43	3	46378462663	141717160228	10	-	1.5 × 3 s
2	release.yaml	publish	19	claude-envoy: Download the tarball	1.5x	none	125	2	46847839275	143363616423	10	-	1.5 × 2 s
2	release.yaml	publish	20	claude-envoy: Check the hand-over	1.5x	none	125	1	46615634238	142544844706	10	-	1.5 × 1 s
2	release.yaml	publish	22	claude-envoy: Tag release	1.5x	none	125	5	46638878302	142625800658	10	-	1.5 × 5 s
2	release.yaml	publish	23	claude-envoy: Push tag	1.5x	none	123	5	46378462663	141717160228	10	-	1.5 × 5 s
2	release.yaml	publish	24	claude-envoy: Create GitHub release	1.5x	none	123	7	46261770456	141359413538	10	-	1.5 × 7 s
2	release.yaml	publish	25	claude-envoy: Download the changelog entries	1.5x	none	20	2	46116444091	140894517280	10	-	1.5 × 2 s
2	release.yaml	publish	26	claude-envoy: Write the changelog into the release body	1.5x	none	20	3	46236379222	141267337945	10	-	1.5 × 3 s
2	release.yaml	publish	27	codex-envoy: Download the tarball	1.5x	none	125	2	46847839275	143363616423	10	-	1.5 × 2 s
2	release.yaml	publish	28	codex-envoy: Check the hand-over	1.5x	none	125	1	46754461063	143041933956	10	-	1.5 × 1 s
2	release.yaml	publish	30	Check the plugin pair npm carries	1.5x	none	278	1	46611835437	142529764203	10	-	1.5 × 1 s
3	release.yaml	publish	32	legion: Download the archives	1.5x	none	151	87	47369491797	145244823349	10	-	1.5 × 87 s
2	release.yaml	publish	33	legion: Check build's archives and write SHA256SUMS	1.5x	none	151	2	46232295411	141256363625	10	-	1.5 × 2 s
2	release.yaml	publish	34	legion: Tag release	1.5x	none	151	17	46500485984	142161429619	10	-	1.5 × 17 s
2	release.yaml	publish	36	legion: Create GitHub release	1.5x	none	151	22	46320034688	141529080256	10	-	1.5 × 22 s
2	release.yaml	publish	37	legion: Download the changelog entries	1.5x	none	106	2	46246930730	141321031516	10	-	1.5 × 2 s
2	release.yaml	publish	38	legion: Write the changelog into the release body	1.5x	none	105	4	46965514117	143791171030	10	-	1.5 × 4 s
2	release.yaml	worker_image_release	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	149	35	46456846994	142027251772	10	-	1.5 × 35 s
3	release.yaml	worker_image_release	3	Tag the worker image with the legion version	bounded other work	none	149	21	46793715913	143175521141	10	-	120 s + 1.5 × 21 s
2	release.yaml	worker_image_release	4	Name the worker image on the legion release	1.5x	none	149	8	46108876274	140871630514	10	-	1.5 × 8 s
6	worker-image.yaml	build	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	9659	228	46567199296	142372557631	30	-	1.5 × 228 s
2	worker-image.yaml	build	4	Read the contract entries' merge order	1.5x	none	9651	32	46958295107	143741178267	30	-	1.5 × 32 s
3	worker-image.yaml	build	5	Run docker/setup-buildx-action@f87e5991a6d7451dcb8d9637bfbc97413f497069	1.5x	none	9637	120	46603049311	142490066397	30	-	1.5 × 120 s
4	worker-image.yaml	build	9	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	9378	149	47135224848	144359547825	30	-	1.5 × 149 s
2	workflow-files.yaml	workflow-files	1	Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1	1.5x	none	4236	18	47207058874	144614040233	10	-	1.5 × 18 s
```
