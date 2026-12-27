#!/usr/bin/env bash
set -euo pipefail

[[ ${1:-} =~ ^--shard=([1-9][0-9]*)/[1-9][0-9]*$ ]] || {
  printf 'Usage: %s --shard=N/M --project=chromium-layout <spec>...\n' "$0" >&2
  exit 2
}
leg=layout-shard-${BASH_REMATCH[1]}
out=${TEST_UNDECLARED_OUTPUTS_DIR:?Bazel did not set the test outputs directory}
export DISPATCH_E2E_PG_BIN=${PGBIN:?Bazel did not supply PostgreSQL}
export DISPATCH_E2E_KEEP_LOGS=1
scratch=$(mktemp -d "${LAYOUT_ROOT:-/tmp}/dispatch-layout.XXXXXXXX")
load=$(mktemp -d /tmp/dispatch-load.XXXXXXXX)
trap 'kill "${loader:-0}" 2>/dev/null; rm -rf -- "${scratch:?}" "${load:?}"' EXIT
df -h /tmp /dev/shm >&2 || true
if ((${LAYOUT_LOAD:-0} > 0)); then
  UV_THREADPOOL_SIZE=$LAYOUT_LOAD node -e '
    const { open } = require("node:fs/promises");
    const [, dir, count] = process.argv;
    const page = Buffer.alloc(4096, 1);
    let done = 0;
    const write = async (n) => {
      for (let i = 0; ; i++) {
        const file = await open(`${dir}/${n}-${i % 200}`, "w");
        await file.write(page);
        await file.sync();
        await file.close();
        done += 1;
      }
    };
    for (let n = 0; n < Number(count); n++) write(n);
    setInterval(() => { process.stderr.write(`LOAD ${(Date.now() / 1000).toFixed(1)} ${done / 5} synced files a second\n`); done = 0; }, 5000);
  ' "$load" "$LAYOUT_LOAD" &
  loader=$!
  sleep 5
fi
export TMPDIR=$scratch
export DISPATCH_E2E_LEG_NAME=$leg
export DISPATCH_E2E_LAYOUT_SHARD=1
export DISPATCH_E2E_PG_TEMPLATE="${TEST_SRCDIR:?}/${BUN_RUNNER_RUNFILE_ONLY_PG_TEMPLATE:?}"
export DISPATCH_E2E_LEG_ROWS_DIR="$out/rows"
export PLAYWRIGHT_BLOB_OUTPUT_DIR="$out/blob-report"
export PLAYWRIGHT_BLOB_OUTPUT_NAME="report-$leg.zip"
worker_logs="$out/dispatch-e2e-record/workers"
mkdir -p "$worker_logs" "$DISPATCH_E2E_LEG_ROWS_DIR"
reporters=list,blob,./e2e/failure-reporter.ts,./e2e/shard-reporter.ts
junit_env=()
if [[ -n ${XML_OUTPUT_FILE:-} ]]; then
  reporters+=,junit
  junit_env=(PLAYWRIGHT_JUNIT_OUTPUT_FILE="$XML_OUTPUT_FILE" PLAYWRIGHT_JUNIT_INCLUDE_PROJECT_IN_TEST_NAME=1 PLAYWRIGHT_JUNIT_INCLUDE_RETRIES=1)
fi
disk() { printf 'startup phase %s disk %s: ' "$EPOCHREALTIME" "$1" >&2; awk '$3 ~ /^(sd[a-z]|nvme[0-9]+n[0-9]+|vd[a-z])$/ {printf "%s reads %s MiB-read %d writes %s MiB-written %d; ", $3, $4, $6/2048, $8, $10/2048} END {print ""}' /proc/diskstats >&2 || true; }
tar -tvf "$DISPATCH_E2E_PG_TEMPLATE" | awk '{p = $6; sub(/^\.\//, "", p); n = split(p, d, "/"); k = (n > 1 && d[2] != "") ? d[1] : "(top)"; if (d[1] == "base" && n > 2) k = "base/" d[2]; files[k]++; bytes[k] += $3; tf++; tb += $3} END {for (k in files) printf "ARCHIVE %-24s %6d entries %12d bytes\n", k, files[k], bytes[k]; printf "ARCHIVE %-24s %6d entries %12d bytes\n", "all", tf, tb}' | sort >&2
disk before
start=$SECONDS
status=0
env "${junit_env[@]}" node node_modules/@playwright/test/cli.js test --config=e2e/playwright.config.ts --workers=5 \
  --reporter="$reporters" --output="$out/test-results" "$@" || status=$?
disk after
du -sm "$scratch" "$load" >&2 || true
df -m /dev/shm >&2 || true
printf '%s\n' "$((SECONDS - start))" > "$DISPATCH_E2E_LEG_ROWS_DIR/$leg.seconds"
for log in "$scratch"/dispatch-e2e-run-*/worker-*/log; do
  [[ -d "$log" ]] || continue
  worker=${log%/log}
  mkdir -p "$worker_logs/${worker##*/}"
  cp -a -- "$log/." "$worker/postgres.log" "$worker_logs/${worker##*/}/"
done
if ((status != 0)); then exit "$status"; fi
ran="$DISPATCH_E2E_LEG_ROWS_DIR/$leg.ran.jsonl"
test -s "$ran"
wc -l < "$ran" > "$DISPATCH_E2E_LEG_ROWS_DIR/$leg.txt"
