# Independent time-split oracle

From the repository root, use CPython 3.13 to run the literal source-row cases.

```sh
oracle=packages/activity/server/model/testdata/time-split-oracle.py
python3.13 -I -B "$oracle" check --mutate-expected
python3.13 -I -B "$oracle" check
```

The mutation changes one expected value per case and must fail every case with exit 1.
The unchanged expectations must pass with exit 0 and report zero subprocess events and reader opens.

For a population replay, use a sealed manifest with the exact request and response digests, a membership file with one `{host, session}` JSON object per line, and their independently recorded SHA-256 digests.
Supply the outcome inventory, the call dispositions, and an independent review JSON object with `manifest_sha256`, `outcomes_sha256`, and `dispositions_sha256`.
The oracle reads archived call arguments as data and builds its expected ledger from the sealed responses.
Use the same manifest and membership arguments for each invocation below.

```sh
python3.13 -I -B "$oracle" population \
  --manifest "$manifest" --manifest-sha256 "$manifest_sha256" \
  --membership "$membership" --membership-sha256 "$membership_sha256" \
  --outcomes "$outcomes" --dispositions "$dispositions" --disposition-review "$review" \
  --window-from "$from" --window-to "$to" --out "$expected"

python3.13 -I -B "$oracle" compare \
  --manifest "$manifest" --manifest-sha256 "$manifest_sha256" \
  --membership "$membership" --membership-sha256 "$membership_sha256" \
  --expected "$expected" --actual "$actual" --out "$comparison"

python3.13 -I -B "$oracle" clip \
  --manifest "$manifest" --manifest-sha256 "$manifest_sha256" \
  --membership "$membership" --membership-sha256 "$membership_sha256" \
  --full "$wide" --full-evidence "$wide_evidence" \
  --narrow "$narrow" --narrow-evidence "$narrow_evidence" \
  --window-from "$narrow_from" --window-to "$narrow_to" --out "$clip_comparison"
```

`population` writes sorted-key JSON lines with decimal strings for nanoseconds and a `<ledger>.evidence.json` receipt.
`compare` checks both ledgers against the exact membership and reports field and accounting differences.
Run `clip` on the two windows of each ledger source.
Each evidence file binds its ledger with `output_sha256`, the sealed manifest with `manifest_sha256`, and every named response with `response_sha256`.
The full window comes from the manifest's hourly tool request.
The comparison checks attribution on the overlapping slice partitions, rebuilds totals and reasons inside the narrowed window, and checks drill call IDs against the original host and session.
The hourly source supplies measured open tool time and starts for its exact window.
Other windows report that source as unread.
Keep the sealed inputs, ledgers and comparison receipts private.
