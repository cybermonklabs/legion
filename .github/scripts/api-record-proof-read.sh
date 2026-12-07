#!/usr/bin/env bash
# Run the final ci-reading candidate, not a proof-specific coverage reader.
# Usage (after the run, by the parent/tester; never a CI polling loop):
#   bash .github/scripts/api-record-proof-read.sh /absolute/ci-reading-candidate.py \
#     --start <start-UTC> --end <end-UTC> --cache-dir <dir> --log-dir <log-cache> \
#     --api-detail-out <detail.tsv> > <reading.md>
# The candidate owns independent inventory, run-attempt archive reads (per-job fallback only
# where no archive holds the job), timestamp stripping, canonicalization, digests, forged-line
# rejection, budget pacing and complete/UNKNOWN verdicts. Use its normal CLI flags unchanged.
# Inspect report/detail against trusted per-step trace files from the run's log archive:
# artifact list AND archive reads from each download action; concurrency complete with 200
# starts/responses; size incomplete with refused id; self-cancel incomplete without close;
# forged body row not counted; masked-value job invalid/incomplete. Runner setup stays UNKNOWN.
# The clock helper checks clock fields alone, separately, never a coverage verdict. A named
# diagnostic kept under 20% of its identity's primary limit can satisfy this child's c-reading.
# Only the parent's final budget check needs the reader App. The parent records live outcomes,
# identity and pacing. No wrapper synthesizes records, a close or a completeness verdict.
set -euo pipefail
candidate=${1:?Pass the absolute path of the final ci-reading candidate}
shift
[[ $candidate = /* ]] || { echo 'candidate path must be absolute' >&2; exit 2; }
test -f "$candidate"
printf 'Final reader SHA-256: ' >&2
sha256sum "$candidate" >&2
exec python3 "$candidate" --api-logs --api-inventory all "$@"
