#!/usr/bin/env bash
# Whether the pi-legion job kept the go test events of the label-texts.sh batches it ran, for the
# job's check and upload of them (.github/workflows/ci-job-pi-legion.yaml, "See whether a
# label-texts run kept go test events").
#
#   .github/scripts/label-texts-kept.sh
#
# label-texts.sh, before each test binary it runs for a batch with LABEL_TEXTS_EVENTS set, writes
# the batch's name to $RUNNER_TEMP/label-texts-batches, one line per batch, and the binary's events
# to $RUNNER_TEMP/go-test-events. So:
#
#   no batch marked                     prints `kept=false` and exits 0: no batch ran, and the job
#                                        keeps nothing (rig.test.ts's kept-notice row runs none
#                                        where it finds no Oh My Pi or Docker);
#   a batch marked, no events directory  prints one ::error:: line naming each batch on stderr and
#                                        exits 1: a batch meant to keep events and the job lost them;
#   a batch marked and the directory     prints `kept=true` and exits 0, and the job's check
#                                        (.github/actions/go-test-events-check) and upload run.
#
# Its stdout is the line a step writes to $GITHUB_OUTPUT. Exit 2, with nothing on stdout, for an
# argument or an unset RUNNER_TEMP. It reads nothing else and writes nothing.
set -euo pipefail

if [ "$#" -ne 0 ]; then
  echo "::error::label-texts-kept.sh takes no argument, got: $*" >&2
  exit 2
fi
if [ -z "${RUNNER_TEMP:-}" ]; then
  echo "::error::label-texts-kept.sh: RUNNER_TEMP is unset, where label-texts.sh marks its batches" >&2
  exit 2
fi

marks="$RUNNER_TEMP/label-texts-batches"
events="$RUNNER_TEMP/go-test-events"
batches=()
if [ -f "$marks" ]; then
  while IFS= read -r batch || [ -n "$batch" ]; do
    [ -z "$batch" ] || batches+=("$batch")
  done <"$marks"
fi

if [ "${#batches[@]}" -eq 0 ]; then
  echo "kept=false"
  exit 0
fi
if [ ! -d "$events" ]; then
  for batch in "${batches[@]}"; do
    echo "::error::label-texts.sh ran the batch $batch to keep go test events, and $events is not there" >&2
  done
  exit 1
fi
echo "kept=true"
