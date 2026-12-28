#!/usr/bin/env bash
set -euo pipefail
# INFRA-9347 cpu:3 pair 3 main: scratch line so this run executes the layout parts, with the sampler

[[ ${1:-} =~ ^--shard=([1-9][0-9]*)/[1-9][0-9]*$ ]] || {
  printf 'Usage: %s --shard=N/M --project=chromium-layout <spec>...\n' "$0" >&2
  exit 2
}
leg=layout-shard-${BASH_REMATCH[1]}
out=${TEST_UNDECLARED_OUTPUTS_DIR:?Bazel did not set the test outputs directory}
export DISPATCH_E2E_PG_BIN=${PGBIN:?Bazel did not supply PostgreSQL}
export DISPATCH_E2E_KEEP_LOGS=1
real_scratch=$(mktemp -d "${TEST_TMPDIR:?Bazel did not set the test temporary directory}/dispatch-layout.XXXXXXXX")
scratch=${TMPDIR:?the Bun runner did not supply a short private temporary directory}/s
LAYOUT_SAMPLE_OUT="$out/sampler.txt" node - <<'SAMPLER' &
// Scratch-only sampler for INFRA-9347 layout-tail measurements (not for merge), cpu:3 pair runs in ci.
// ci keeps only test.xml, so on SIGTERM it also appends this file, gzipped and base64-encoded, to
// $XML_OUTPUT_FILE as one XML comment: <!-- LAYOUT_SAMPLER_GZB64 ... -->.
// Every 0.5 s it writes one line to $LAYOUT_SAMPLE_OUT:
//   t|host_busy_jiffies|host_total_jiffies|mem_available_kb|psi_cpu_some_total_us|own_cpu_s|other_test_cpu_s|rest_cpu_s|own_rss_kb|own_nproc|other_tests
// own = processes whose environment holds this test's TEST_TMPDIR; other_test = processes with
// another TEST_TMPDIR (another Bazel test); rest = every other process it can read (Bazel's server,
// Docker, the runner). CPU figures are seconds used since the previous line. Every 4th line also
// sums Pss (smaps_rollup) of own processes into own_pss_kb, written as a PSS|t|kb line.
// On SIGTERM it writes one SUMMARY line and a PID line per own process over 0.05 cpu-s.
"use strict";
const fs = require("fs");
const out = process.env.LAYOUT_SAMPLE_OUT;
const mine = process.env.TEST_TMPDIR;
const HZ = 100;
const PAGE_KB = 4;
const seen = new Map();
let tick = 0;
let peakRss = 0;
let peakPss = 0;
let peakNproc = 0;
const t0 = Date.now() / 1000;
let buf = [];

function readEnvTmp(pid) {
  try {
    const env = fs.readFileSync(`/proc/${pid}/environ`, "latin1");
    const m = env.match(/(?:^|\0)TEST_TMPDIR=([^\0]*)/);
    return m ? m[1] : "";
  } catch {
    return null;
  }
}

function hostStat() {
  const line = fs.readFileSync("/proc/stat", "utf8").split("\n", 1)[0].trim().split(/\s+/).slice(1).map(Number);
  const idle = line[3] + (line[4] || 0);
  const total = line.slice(0, 8).reduce((a, b) => a + b, 0);
  return [total - idle, total];
}

function memAvail() {
  const m = fs.readFileSync("/proc/meminfo", "utf8").match(/MemAvailable:\s+(\d+)/);
  return m ? +m[1] : -1;
}

function psi() {
  try {
    const m = fs.readFileSync("/proc/pressure/cpu", "utf8").match(/some .*total=(\d+)/);
    return m ? +m[1] : -1;
  } catch {
    return -1;
  }
}

function sample() {
  const now = Date.now() / 1000;
  const [busy, total] = hostStat();
  let own = 0;
  let other = 0;
  let rest = 0;
  let rss = 0;
  let nproc = 0;
  const others = new Set();
  const ownPids = [];
  for (const d of fs.readdirSync("/proc")) {
    if (d.charCodeAt(0) < 48 || d.charCodeAt(0) > 57) continue;
    let s;
    try {
      s = fs.readFileSync(`/proc/${d}/stat`, "utf8");
    } catch {
      continue;
    }
    const r = s.lastIndexOf(")");
    const f = s.slice(r + 2).split(" ");
    const key = `${d}:${f[19]}`;
    const cpu = (+f[11] + +f[12]) / HZ;
    let e = seen.get(key);
    if (!e) {
      const tmp = readEnvTmp(d);
      let cmd = "";
      try {
        cmd = fs.readFileSync(`/proc/${d}/cmdline`, "latin1").split("\0").join(" ").slice(0, 160);
      } catch {}
      e = {
        pid: +d,
        comm: s.slice(s.indexOf("(") + 1, r),
        cmd,
        cls: tmp === mine ? "own" : tmp ? "other" : "rest",
        tmp,
        cpu: tick === 0 ? cpu : 0,
        first: now,
      };
      seen.set(key, e);
    }
    const delta = Math.max(0, cpu - e.cpu);
    e.cpu = cpu;
    e.last = now;
    if (e.cls === "own") {
      own += delta;
      rss += +f[21] * PAGE_KB;
      nproc++;
      ownPids.push(d);
      e.total = (e.total || 0) + delta;
    } else if (e.cls === "other") {
      other += delta;
      others.add(e.tmp);
    } else {
      rest += delta;
    }
  }
  peakRss = Math.max(peakRss, rss);
  peakNproc = Math.max(peakNproc, nproc);
  buf.push(
    [now.toFixed(3), busy, total, memAvail(), psi(), own.toFixed(2), other.toFixed(2), rest.toFixed(2), rss, nproc, others.size].join("|"),
  );
  if (tick % 4 === 0) {
    let pss = 0;
    for (const p of ownPids) {
      try {
        const m = fs.readFileSync(`/proc/${p}/smaps_rollup`, "utf8").match(/\nPss:\s+(\d+)/);
        if (m) pss += +m[1];
      } catch {}
    }
    peakPss = Math.max(peakPss, pss);
    buf.push(`PSS|${now.toFixed(3)}|${pss}`);
  }
  tick++;
  if (buf.length >= 20) flush();
}

function flush() {
  if (buf.length) fs.appendFileSync(out, buf.join("\n") + "\n");
  buf = [];
}

function summary() {
  sample();
  const rows = [...seen.values()].filter((e) => e.cls === "own" && (e.total || 0) > 0.05).sort((a, b) => b.total - a.total);
  const ownCpu = rows.reduce((a, e) => a + e.total, 0);
  let tree = "";
  try {
    const s = fs.readFileSync(`/proc/${process.ppid}/stat`, "utf8");
    const f = s.slice(s.lastIndexOf(")") + 2).split(" ");
    tree = ((+f[11] + +f[12] + +f[13] + +f[14]) / HZ).toFixed(2);
  } catch {}
  const self = process.cpuUsage();
  buf.push(`SUMMARY|start=${t0.toFixed(3)}|end=${(Date.now() / 1000).toFixed(3)}|own_cpu_s=${ownCpu.toFixed(2)}|parent_tree_cpu_s=${tree}|sampler_cpu_s=${((self.user + self.system) / 1e6).toFixed(2)}|peak_rss_kb=${peakRss}|peak_pss_kb=${peakPss}|peak_nproc=${peakNproc}|ticks=${tick}`);
  for (const e of rows) buf.push(`PID|${e.pid}|${e.comm}|${e.total.toFixed(2)}|${e.first.toFixed(1)}|${(e.last || e.first).toFixed(1)}|${e.cmd}`);
  flush();
  try {
    const x = process.env.XML_OUTPUT_FILE;
    if (x && fs.existsSync(x)) {
      const b64 = require("zlib").gzipSync(fs.readFileSync(out)).toString("base64");
      fs.appendFileSync(x, `\n<!-- LAYOUT_SAMPLER_GZB64 ${b64} -->\n`);
    }
  } catch {}
  process.exit(0);
}

process.on("SIGTERM", summary);
sample();
setInterval(sample, 500);
SAMPLER
sampler=$!
trap 'kill -TERM "$sampler" 2>/dev/null || :; wait "$sampler" 2>/dev/null || :; rm -f -- "$scratch" || :; rm -rf -- "${real_scratch:?}"' EXIT
ln -s -- "$real_scratch" "$scratch"
export TMPDIR=$scratch
export NODE_COMPILE_CACHE="$real_scratch/node-compile-cache"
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
start=$SECONDS
status=0
env "${junit_env[@]}" node node_modules/@playwright/test/cli.js test --config=e2e/playwright.config.ts --workers=5 \
  --reporter="$reporters" --output="$out/test-results" "$@" || status=$?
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
