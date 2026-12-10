// Contract-v8 API observations, written to the job log as they are made. No API body or
// credential is persisted. Client hooks call start synchronously before sending, then response
// at body end with their own header-arrival observation, or error on a transport failure. All job
// processes share the sequence lock, the journal and the job's one clock anchor.
//
// The command line reads descriptors on stdin, never argv: start [--mono-ns E]; response --seq N
// [--mono-ns E]; error --seq N; gh -- <args>, the real gh with every request through the
// unix-socket forwarder below (forwardSocket, which each client that can send to a socket
// reuses); forward --listen-env NAME -- <cmd>; forward --listen 127.0.0.1:<port> --env NAME --
// <cmd>; or forward --curl --header-file FILE -- <curl args> <URL>. E is the client's own
// CLOCK_MONOTONIC reading of the event, in integer nanoseconds.
'use strict';

const fs = require('node:fs');
const path = require('node:path');
const crypto = require('node:crypto');
const zlib = require('node:zlib');
const net = require('node:net');
const tls = require('node:tls');
const { domainToASCII } = require('node:url');
const os = require('node:os');
const { spawn, spawnSync } = require('node:child_process');
const readline = require('node:readline');
const local = require('node:module').createRequire(__filename);

const PREFIX = 'api-record: ';
// Contract v8's record fields. A record line carries no written_at: the job log is the only
// transport, and GitHub's own log-line timestamp is transport metadata, never logical content.
const COLUMNS = `schema_version observation_id kind repository repository_id workflow_path workflow_revision event_name run_id run_attempt run_attempt_started_at job_instance_id job_key job_name matrix runner_name job_started_at step_key client request_seq method api_host route request_started_at request_offset_ns response_at response_offset_ns status budget_owner_kind budget_owner_id rate_resource rate_limit rate_remaining rate_used rate_reset graphql_cost charge_class charged_units charge_upper_bound charge_basis content_creation summary`.split(' ');
const INT64 = new Set('schema_version run_attempt request_seq request_offset_ns response_offset_ns status rate_limit rate_remaining rate_used rate_reset graphql_cost charged_units charge_upper_bound'.split(' '));
const TIMESTAMPS = new Set('run_attempt_started_at job_started_at request_started_at response_at'.split(' '));
const REQUIRED = 'schema_version observation_id kind repository workflow_path event_name run_id run_attempt job_instance_id job_key matrix'.split(' ');
const RATE = { resource: 'rate_resource', limit: 'rate_limit', remaining: 'rate_remaining', used: 'rate_used', reset: 'rate_reset' };
const REQUEST_BODY_LIMIT = 1024 * 1024;
const ANSWER_BODY_LIMIT = 4 * 1024 * 1024;
const ANSWER_HEADERS = new Set(['content-encoding', ...Object.keys(RATE).map(name => `x-ratelimit-${name}`)]);
const REST_BASIS = 'https://docs.github.com/en/rest/using-the-rest-api/rate-limits-for-the-rest-api#primary-rate-limit-for-authenticated-users (one primary unit per REST request; endpoint charge unproven)';
const GRAPHQL_BASIS = 'https://docs.github.com/en/graphql/overview/rate-limits-and-query-limits-for-the-graphql-api#primary-rate-limit (minimum one point; no connection arguments)';
const FREE_BASIS = 'https://docs.github.com/en/rest/using-the-rest-api/best-practices-for-using-the-rest-api#use-conditional-requests-when-appropriate';
const sleepWord = new Int32Array(new SharedArrayBuffer(4));
const byteOrder = (a, b) => Buffer.compare(Buffer.from(a), Buffer.from(b));
const hash = value => crypto.createHash('sha256').update(value).digest('hex');

function canonical(value) {
  if (value === null) return 'null';
  if (typeof value === 'string') {
    if (!value.isWellFormed()) throw new Error('invalid Unicode');
    return JSON.stringify(value);
  }
  if (typeof value === 'boolean') return String(value);
  if (typeof value === 'number' && Number.isFinite(value)) return JSON.stringify(value);
  if (Array.isArray(value)) return `[${value.map(canonical).join(',')}]`;
  if (value && typeof value === 'object' && Object.getPrototypeOf(value) === Object.prototype) {
    return `{${Object.keys(value).sort().map(key => `${canonical(key)}:${canonical(value[key])}`).join(',')}}`;
  }
  throw new Error('not canonical JSON');
}

function decimal(value) {
  if (typeof value === 'number' && !Number.isSafeInteger(value)) throw new Error('unsafe INT64');
  if (!/^[+-]?\d+$/.test(String(value))) throw new Error('invalid INT64');
  const number = BigInt(value);
  if (number < -(1n << 63n) || number >= (1n << 63n)) throw new Error('INT64 out of range');
  return number.toString();
}

function timestamp(value) {
  const text = value instanceof Date ? value.toISOString() : String(value);
  const match = /^(\d{4}-\d\d-\d\d[T ]\d\d:\d\d:\d\d)(?:\.(\d{1,9}))?(Z|[+-]\d\d:\d\d)$/.exec(text);
  if (!match) throw new Error('invalid timestamp');
  const ms = Date.parse(`${match[1]}${match[3]}`);
  if (!Number.isFinite(ms)) throw new Error('invalid timestamp');
  return `${new Date(ms).toISOString().slice(0, 19)}.${(match[2] || '').padEnd(6, '0').slice(0, 6)}Z`;
}

// The job's one shared source-clock mapping (contract v8, "One shared source-clock mapping").
const UTC_SOURCE = 'Date.now() integer milliseconds, times 1000000 to integer nanoseconds';
// BigInt division rounds toward zero; an epoch instant before 1970 must floor to the earlier
// microsecond and second.
function floorDiv(a, b) { const q = a / b; return a % b !== 0n && (a < 0n) !== (b < 0n) ? q - 1n : q; }
// Epoch nanoseconds floored to a UTC timestamp with six fractional digits.
function utcFromNs(ns) {
  const micros = floorDiv(BigInt(ns), 1000n), seconds = floorDiv(micros, 1000000n);
  return `${new Date(Number(seconds) * 1000).toISOString().slice(0, 19)}.${(micros - seconds * 1000000n).toString().padStart(6, '0')}Z`;
}
// Once, at the job's open: the monotonic sample M, then the UTC sample W, then a closing
// monotonic sample. origin is O, the common monotonic zero of every offset. sample_gap_ns is the
// sampling separation, not an accuracy or a tolerance.
function sampleAnchor(origin, { monotonic = () => process.hrtime.bigint(), wallMs = () => Date.now() } = {}) {
  const mono = monotonic();
  const wall = BigInt(wallMs());
  const after = monotonic();
  return { mono_clock: 'CLOCK_MONOTONIC', offset_origin_mono_ns: decimal(origin), mono_ns: mono.toString(),
    utc_ns: (wall * 1000000n).toString(), utc_source: UTC_SOURCE, utc_resolution_ns: '1000000', sample_gap_ns: (after - mono).toString() };
}
// A directly observed event with monotonic reading E: its raw offset m = E - O, and its UTC field
// floor_us(W + (O - M) + m), in integer arithmetic. No offset is ever made from a UTC time.
function anchoredEvent(anchor, monoNs) {
  const origin = BigInt(anchor.offset_origin_mono_ns);
  const m = BigInt(decimal(monoNs)) - origin;
  return { offset: m.toString(), utc: utcFromNs(BigInt(anchor.utc_ns) + (origin - BigInt(anchor.mono_ns)) + m) };
}

function logical(input) {
  const row = {};
  for (const key of REQUIRED) if (input[key] === undefined || input[key] === null) throw new Error(`required column: ${key}`);
  if (['request_start', 'response'].includes(input.kind)) {
    for (const key of ['request_seq', 'method', 'api_host', 'route', 'request_started_at']) {
      if (input[key] === undefined || input[key] === null) throw new Error(`required request column: ${key}`);
    }
  }
  // Only the contract's fields are logical content: a legacy written_at, GitHub's log-line
  // timestamp and prefix, or any other transport metadata never reaches the object.
  for (const key of COLUMNS) {
    let value = input[key] ?? null;
    if (value !== null && INT64.has(key)) value = decimal(value);
    if (value !== null && TIMESTAMPS.has(key)) value = timestamp(value);
    if (key === 'summary' && value !== null) {
      value = { ...value };
      for (const name of ['expected_request_count', 'response_count', 'last_request_seq']) if (value[name] != null) value[name] = decimal(value[name]);
      if (value.unacknowledged_ids) value.unacknowledged_ids = [...value.unacknowledged_ids].sort(byteOrder);
    }
    row[key] = value;
  }
  canonical(row); // Reject values JSON.stringify would silently discard or change.
  return row;
}

function priorObservations(rows) {
  const unique = new Map();
  for (const input of rows) {
    if (input.kind === 'job_close') continue;
    const row = logical(input);
    const previous = unique.get(row.observation_id);
    if (previous && canonical(previous) !== canonical(row)) throw new Error('conflicting observation id');
    unique.set(row.observation_id, row);
  }
  return [...unique.values()].sort((a, b) => byteOrder(a.observation_id, b.observation_id));
}
function digest(rows) { return hash(canonical(priorObservations(rows))); }
function line(row) { return `${PREFIX}${canonical(row)}\n`; }
function warning(reason) {
  // Never print an exception message, a URL, a path supplied by a caller, or an upstream body.
  try { fs.writeSync(2, `::warning::API recorder: ${reason}\n`); } catch { /* No usable output. */ }
}

function readStat(text) {
  const first = text.split('\n', 1)[0];
  const open = first.indexOf('('), after = first.lastIndexOf(') ');
  if (open < 0 || after < open) throw new Error('invalid process stat');
  return { comm: first.slice(open + 1, after), fields: first.slice(after + 2).trim().split(/\s+/) };
}
// The step's top-level process, whose output reaches the job log, and the nearest Runner.Worker
// and its pid where one is a parent. On a runner host the step's process is the child of
// the nearest Runner.Worker, walked as `.github/scripts/gh-read.sh#_gh_read_deadline` walks. A
// container job's steps cannot see Runner.Worker: the runner starts each step's process from
// outside the container's PID namespace, so its parent pid reads 0 there. PID 1, the container's
// own init, is never a step. Only /proc/<pid>/stat is read, never an argv or an environment.
function processParents(pid, read) {
  let child = null;
  const visited = new Set();
  while (pid > 1 && !visited.has(pid)) {
    visited.add(pid);
    let stat;
    try { stat = readStat(read(`/proc/${pid}/stat`)); } catch { break; }
    if (stat.comm === 'Runner.Worker') return { worker: stat, workerPid: pid, stepPid: child };
    const parent = Number(stat.fields[1]);
    if (parent === 0) return { worker: null, workerPid: null, stepPid: pid };
    child = pid;
    pid = parent;
  }
  return null;
}
// The step's fd that carries its output to the job log: the first of fds 1, 2 and the rest
// ascending whose link is a pipe the Runner.Worker holds. bash applies the redirect of a function
// call, of a while loop or of a group to its own process, so while such a command runs the step's
// fd 1 can be /dev/null or a file, and bash keeps the runner's pipe on a saved fd (10 or above).
// With the worker's fds readable and no such fd, there is none: a redirect target is never written.
// Where the worker's fds cannot be read, or there is no worker (a container job), fd 1 is the
// channel when it is a pipe. Only /proc/<pid>/fd links are read, never what a file holds.
function channelFd(stepPid, workerPid) {
  const links = pid => {
    const out = new Map();
    for (const name of fs.readdirSync(`/proc/${pid}/fd`)) {
      try { out.set(Number(name), fs.readlinkSync(`/proc/${pid}/fd/${name}`)); } catch { /* Closed since the listing. */ }
    }
    return out;
  };
  let pipes;
  try { pipes = new Set([...links(workerPid).values()].filter(link => /^pipe:\[\d+\]$/.test(link))); } catch { return 1; }
  let fds;
  try { fds = links(stepPid); } catch { return null; }
  const order = [1, 2, ...[...fds.keys()].filter(fd => fd !== 1 && fd !== 2).sort((a, b) => a - b)];
  return order.find(fd => pipes.has(fds.get(fd))) ?? null;
}
// worker_start_ns is the Runner.Worker's estimated start O on CLOCK_MONOTONIC. The /proc
// start tick and uptime's printed resolution both limit it; the adjacent monotonic readings
// bracket the uptime read. This is not a one-tick accuracy claim.
function runnerContext({ pid = process.pid, read = p => fs.readFileSync(p, 'latin1'), ticks, monotonic = () => process.hrtime.bigint(), env = process.env } = {}) {
  const empty = { worker_start_ns: null, stepPid: null };
  // A test never walks up to the real runner, even when it runs in Actions.
  if (env.API_RECORD_TEST === '1' && ticks === undefined) return empty;
  const parents = processParents(pid, read);
  if (!parents?.stepPid) return empty;
  const noWorker = { worker_start_ns: null, stepPid: parents.stepPid };
  if (!parents.worker) return noWorker;
  try {
    if (ticks === undefined) {
      const result = spawnSync('getconf', ['CLK_TCK'], { encoding: 'utf8', timeout: 1000 });
      if (result.status !== 0) return noWorker;
      ticks = Number(result.stdout.trim());
    }
    if (!Number.isSafeInteger(ticks) || ticks <= 0) return noWorker;
    const start = BigInt(parents.worker.fields[19]) * 1000000000n / BigInt(ticks);
    const before = monotonic();
    const uptime = read('/proc/uptime').split(/\s+/, 1)[0];
    const after = monotonic();
    const [seconds, fraction = ''] = uptime.split('.');
    const uptimeNs = BigInt(seconds) * 1000000000n + BigInt(fraction.padEnd(9, '0').slice(0, 9));
    return { worker_start_ns: ((before + after) / 2n - uptimeNs + start).toString(), stepPid: parents.stepPid,
      origin_estimate: { start_tick_ns: ((1000000000n + BigInt(ticks) - 1n) / BigInt(ticks)).toString(),
        uptime_resolution_ns: (10n ** BigInt(Math.max(0, 9 - fraction.length))).toString(),
        sample_gap_ns: (after - before).toString() } };
  } catch { return noWorker; }
}

function isApiHost(host) { return host === 'api.github.com' || host === 'uploads.github.com'; }

// Literal endpoint segments are retained only where an endpoint template establishes them.
// In particular a branch, tag, package name or arbitrary path never becomes a log value.
const ROUTES = [
  '/rate_limit', '/graphql', '/meta', '/user', '/markdown',
  '/repos/{owner}/{repo}',
  '/repos/{owner}/{repo}/actions/runs',
  '/repos/{owner}/{repo}/actions/runs/{run_id}',
  '/repos/{owner}/{repo}/actions/runs/{run_id}/jobs',
  '/repos/{owner}/{repo}/actions/runs/{run_id}/attempts/{attempt}',
  '/repos/{owner}/{repo}/actions/runs/{run_id}/attempts/{attempt}/jobs',
  '/repos/{owner}/{repo}/actions/runs/{run_id}/artifacts',
  '/repos/{owner}/{repo}/actions/runs/{run_id}/force-cancel',
  '/repos/{owner}/{repo}/actions/runs/{run_id}/cancel',
  '/repos/{owner}/{repo}/actions/jobs/{job_id}/logs',
  '/repos/{owner}/{repo}/actions/workflows',
  '/repos/{owner}/{repo}/actions/workflows/{workflow_id}',
  '/repos/{owner}/{repo}/actions/workflows/{workflow_id}/runs',
  '/repos/{owner}/{repo}/actions/workflows/{workflow_id}/dispatches',
  '/repos/{owner}/{repo}/actions/caches', '/repos/{owner}/{repo}/actions/caches/{cache_id}',
  '/repos/{owner}/{repo}/actions/artifacts', '/repos/{owner}/{repo}/actions/artifacts/{artifact_id}',
  '/repos/{owner}/{repo}/actions/artifacts/{artifact_id}/zip',
  '/repos/{owner}/{repo}/pulls', '/repos/{owner}/{repo}/pulls/{pull_number}',
  '/repos/{owner}/{repo}/pulls/{pull_number}/files',
  '/repos/{owner}/{repo}/issues/{issue_number}/labels', '/repos/{owner}/{repo}/issues/{issue_number}/labels/{label}',
  '/repos/{owner}/{repo}/commits/{sha}', '/repos/{owner}/{repo}/commits/{sha}/check-runs',
  '/repos/{owner}/{repo}/check-runs', '/repos/{owner}/{repo}/check-runs/{check_run_id}',
  '/repos/{owner}/{repo}/check-runs/{check_run_id}/annotations',
  '/repos/{owner}/{repo}/releases', '/repos/{owner}/{repo}/releases/latest',
  '/repos/{owner}/{repo}/releases/tags/{tag}', '/repos/{owner}/{repo}/releases/{release_id}',
  '/repos/{owner}/{repo}/releases/{release_id}/assets', '/repos/{owner}/{repo}/releases/assets/{asset_id}',
  '/repos/{owner}/{repo}/attestations', '/repos/{owner}/{repo}/attestations/{subject_digest}',
  '/repos/{owner}/{repo}/pages', '/repos/{owner}/{repo}/pages/deployments',
  '/repos/{owner}/{repo}/pages/deployments/{deployment_id}',
  '/repos/{owner}/{repo}/pages/deployments/{deployment_id}/cancel',
  '/repos/{owner}/{repo}/code-scanning/analysis/status', '/repos/{owner}/{repo}/code-scanning/analysis',
  '/repos/{owner}/{repo}/code-scanning/codeql/databases/{language}',
  '/repos/{owner}/{repo}/code-scanning/codeql-action/features', '/repos/{owner}/{repo}/code-scanning/sarifs',
  '/repos/{owner}/{repo}/code-scanning/sarifs/{sarif_id}', '/repos/{owner}/{repo}/properties/values',
  '/users/{owner}/packages/container/{package_name}/versions',
  '/orgs/{owner}/packages/container/{package_name}/versions',
];
const routePatterns = ROUTES.map(route => ({ route, pattern: new RegExp(`^${route.split('/').map(part => part.startsWith('{') ? '[^/]+' : part.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')).join('/')}/?$`) }));
function normalizeRoute(raw) {
  // GitHub's pagination Link URLs can switch from owner/name to the numeric repository alias.
  // Normalize only that observed identity prefix, then apply the same endpoint allowlist.
  const pathname = new URL(raw, 'https://api.github.com').pathname.replace(/^\/repositories\/[0-9]+(?=\/|$)/, '/repos/_/_');
  // Refs and comparison expressions can span path components. Do not retain any of them.
  if (/^\/repos\/[^/]+\/[^/]+\/compare\/.+/.test(pathname)) return '/repos/{owner}/{repo}/compare/{basehead}';
  if (/^\/repos\/[^/]+\/[^/]+\/git\/(ref|refs)\/.+/.test(pathname)) return `/repos/{owner}/{repo}/git/${pathname.split('/')[5]}/{ref}`;
  if (/^\/repos\/[^/]+\/[^/]+\/releases\/tags\/.+/.test(pathname)) return '/repos/{owner}/{repo}/releases/tags/{tag}';
  for (const item of routePatterns) if (item.pattern.test(pathname)) return item.route;
  // An unrecognized endpoint stays explicit, without leaking identifiers in an arbitrary path.
  return '/{unrecognized}';
}
function credentialHash(value) {
  if (value == null || String(value).trim() === '') return null;
  return hash(String(value).trim().replace(/^(?:Bearer|token)\s+/i, ''));
}
function noConnections(body) {
  if (!(typeof body === 'string' || Buffer.isBuffer(body)) || Buffer.byteLength(body) > REQUEST_BODY_LIMIT) return false;
  let query = Buffer.isBuffer(body) ? body.toString('utf8') : body;
  try {
    if (query.trimStart().startsWith('{')) {
      // A JSON envelope and a raw GraphQL selection both start with '{'.
      try { const parsed = JSON.parse(query); query = parsed.query; } catch { /* Raw query. */ }
    }
    if (typeof query !== 'string' || !query.includes('{')) return false;
    query = query.replace(/"""[\s\S]*?"""|"(?:\\.|[^"\\])*"|#[^\r\n]*/g, ' ');
    return !/\b(?:first|last)\s*:/.test(query);
  } catch { return false; }
}
function readGraphqlCost(body, encoding = '') {
  if (!(typeof body === 'string' || Buffer.isBuffer(body))) return null;
  try {
    let bytes = Buffer.isBuffer(body) ? body : Buffer.from(body);
    if (bytes.length > ANSWER_BODY_LIMIT) return null;
    if (String(encoding).toLowerCase() === 'gzip') bytes = zlib.gunzipSync(bytes, { maxOutputLength: ANSWER_BODY_LIMIT });
    const cost = JSON.parse(bytes.toString('utf8'))?.data?.rateLimit?.cost;
    return cost == null || BigInt(decimal(cost)) < 0n ? null : decimal(cost);
  } catch { return null; }
}
function headersObject(input) {
  const out = {};
  if (typeof input === 'string') {
    for (const header of input.split(/\r?\n/)) {
      const index = header.indexOf(':');
      if (index > 0) out[header.slice(0, index).trim().toLowerCase()] = header.slice(index + 1).trim();
    }
  } else if (Array.isArray(input)) {
    for (let i = 0; i + 1 < input.length; i += 2) out[String(input[i]).toLowerCase()] = String(input[i + 1]);
  } else {
    for (const [key, value] of Object.entries(input || {})) out[key.toLowerCase()] = Array.isArray(value) ? value[0] : String(value);
  }
  return out;
}
function alive(pid) {
  if (!Number.isInteger(pid) || pid <= 0) return false;
  try { process.kill(pid, 0); return true; } catch (err) { return err.code !== 'ESRCH'; }
}
function readText(file, fallback = '') {
  try { return fs.readFileSync(file, 'utf8'); } catch (err) { if (err.code === 'ENOENT') return fallback; throw err; }
}
function writeFile(file, text) { fs.writeFileSync(file, text, { mode: 0o600 }); }
// The lock serializes replacements. A kill before rename leaves the old whole counter; a kill
// after it can leave a sequence gap, never reuse an already published observation id.
function replaceFile(file, text) {
  const next = `${file}.next`;
  try { writeFile(next, text); fs.renameSync(next, file); }
  finally { try { fs.unlinkSync(next); } catch (err) { if (err.code !== 'ENOENT') throw err; } }
}
function writeStdout(text) {
  const bytes = Buffer.from(text);
  if (bytes.length >= 4096 || fs.writeSync(1, bytes, 0, bytes.length) !== bytes.length) throw new Error('log write failed');
}

// One job's recorder. A record is acknowledged only when the channel took its whole line as the
// record was made (printed.txt); the journal is local state, not a transport, and an append to it
// acknowledges nothing. The reading counts a record as stored only when it reads the line back.
class Recorder {
  constructor({ env = process.env, dir = path.join(env.RUNNER_TEMP || '', 'api-record') } = {}) {
    this.env = env;
    this.dir = dir;
    const saved = JSON.parse(fs.readFileSync(path.join(dir, 'context.json'), 'utf8'));
    this.context = saved.context;
    // The job's one clock_anchor, loaded unchanged in every process; null in a job whose offset
    // zero is no Runner.Worker start, as in a container job.
    this.anchor = saved.anchor;
    this.credential = readText(path.join(dir, 'credential.sha256')).trim();
    this.locking = false;
  }
  file(name) { return path.join(this.dir, name); }
  rows() { return readText(this.file('journal.jsonl')).split('\n').filter(Boolean).map(text => JSON.parse(text)); }
  acknowledged() { return new Set(readText(this.file('printed.txt')).split('\n').filter(Boolean)); }
  // A client hook's observation of an event, such as the arrival of an answer's headers: its
  // monotonic reading E and, only in a job with no anchor, its own wall time, since an anchored
  // event's UTC field never comes from a separate Date read.
  instant() { return { monoNs: process.hrtime.bigint(), wallAt: this.anchor ? null : new Date() }; }
  // The UTC field and raw offset of an event: from the anchor and E where the job has an anchor and
  // the client observed E, else the event's own wall time with a null offset.
  eventTime(monoNs, wallAt) {
    if (this.anchor && monoNs != null) return anchoredEvent(this.anchor, monoNs);
    if (wallAt == null) throw new Error('event has no observed time');
    return { utc: timestamp(wallAt), offset: null };
  }
  safe(work, fallback = null) {
    try { return work(); } catch { this.collectionError('local_write_failed'); return fallback; }
  }
  withLock(work) {
    const file = this.file('sequence.lock'), reclaim = this.file('sequence.reclaim');
    const token = crypto.randomUUID();
    // The lock is published whole: its holder is written to a private file first, then linked to
    // the lock path, so the path never names an empty or partial lock of a live acquirer.
    const whole = `${file}.${token}`;
    const deadline = process.hrtime.bigint() + 11000000000n;
    let takeover = false;
    writeFile(whole, JSON.stringify({ pid: process.pid, token }));
    try {
      for (;;) {
        try {
          // A reclaimer killed after unlink must not allow a new, apparently complete journal.
          // This marker is never reclaimed recursively: a stranded reclamation fails closed.
          if (fs.existsSync(reclaim)) {
            if (process.hrtime.bigint() >= deadline) { warning('lock_reclamation_incomplete'); throw new Error('lock unavailable'); }
            Atomics.wait(sleepWord, 0, 0, 2);
            continue;
          }
          // The lock's age counts from its publication, not from the write of its holder.
          const now = new Date();
          fs.utimesSync(whole, now, now);
          fs.linkSync(whole, file);
        } catch (err) {
          if (err.code !== 'EEXIST') throw err;
          let claim;
          try {
            claim = fs.openSync(reclaim, 'wx', 0o600);
          } catch (err) { if (err.code !== 'EEXIST') throw err; }
          if (claim !== undefined) {
            let held;
            try {
              // The holder is read from the open file whose age was checked. Keeping it open until
              // the decision also keeps a successor from reusing its inode number.
              held = fs.openSync(file, 'r');
              const stat = fs.fstatSync(held);
              if (Date.now() - stat.mtimeMs > 10000) {
                let holder = {};
                try { holder = JSON.parse(fs.readFileSync(held, 'utf8')); } catch { /* A corrupted lock: every lock appears whole. */ }
                if (!alive(holder.pid)) {
                  // A holder live when read can still release this file, and an acquirer publish a
                  // successor at the path, before the holder exits. The inode check after the
                  // liveness check is the guard against that released-and-recreated successor:
                  // while the dead holder's file is still at the path, only this marker's holder
                  // can remove it.
                  const current = fs.statSync(file);
                  if (current.ino === stat.ino && current.dev === stat.dev && Date.now() - current.mtimeMs > 10000) {
                    fs.unlinkSync(file);
                    takeover = true;
                  }
                }
              }
            } catch (err) { if (err.code !== 'ENOENT') throw err; }
            finally { if (held !== undefined) fs.closeSync(held); fs.closeSync(claim); fs.unlinkSync(reclaim); }
          }
          if (process.hrtime.bigint() >= deadline) throw new Error('lock unavailable');
          Atomics.wait(sleepWord, 0, 0, 2);
          continue;
        }
        break;
      }
    } finally { fs.rmSync(whole, { force: true }); }
    this.locking = true;
    try {
      if (takeover) this.errorLocked('stale_lock_taken_over');
      return work();
    } finally {
      this.locking = false;
      try { if (JSON.parse(readText(file, '{}')).token === token) fs.unlinkSync(file); } catch { warning('lock_release_failed'); }
    }
  }
  row(kind, suffix, fields = {}) {
    return logical({ ...this.context, ...fields, kind, observation_id: `${this.context.job_instance_id}/${suffix}` });
  }
  channel(bytes) {
    if (bytes.length >= 4096) return false;
    let pid, worker = null;
    if (this.env.API_RECORD_TEST === '1') {
      pid = Number(this.env.API_RECORD_TEST_CHANNEL_PID);
      if (!Number.isSafeInteger(pid) || pid <= 1) return false;
      // Test mode names the worker too; without it, fd 1 is the channel when it is a pipe.
      if (this.env.API_RECORD_TEST_WORKER_PID) {
        worker = Number(this.env.API_RECORD_TEST_WORKER_PID);
        if (!Number.isSafeInteger(worker) || worker <= 1) return false;
      }
    } else {
      const parents = processParents(process.pid, p => fs.readFileSync(p, 'latin1'));
      pid = parents?.stepPid;
      if (!pid) return false;
      worker = parents.workerPid;
    }
    const target = worker ? channelFd(pid, worker) : 1;
    if (target === null) return false;
    let fd;
    try {
      fd = fs.openSync(`/proc/${pid}/fd/${target}`, fs.constants.O_WRONLY | fs.constants.O_APPEND | fs.constants.O_NONBLOCK | fs.constants.O_NOCTTY);
      // Open again for every record: a step may move its output after the preceding observation.
      if (!fs.fstatSync(fd).isFIFO()) return false;
      return fs.writeSync(fd, bytes, 0, bytes.length) === bytes.length;
    } catch { return false; } finally { if (fd !== undefined) fs.closeSync(fd); }
  }
  appendLocked(row, emitChannel = true) {
    const bytes = Buffer.from(line(row));
    if (bytes.length < 4096) {
      fs.appendFileSync(this.file('journal.jsonl'), bytes.subarray(PREFIX.length), { mode: 0o600 });
      if (emitChannel) {
        if (this.channel(bytes)) fs.appendFileSync(this.file('printed.txt'), `${row.observation_id}\n`, { mode: 0o600 });
        else this.channelFailedLocked(row);
      }
      return row;
    }
    fs.appendFileSync(this.file('refused.jsonl'), `${canonical({ observation_id: row.observation_id })}\n`, { mode: 0o600 });
    if (row.kind === 'collection_error') {
      // Even a replacement cannot keep an arbitrarily large context under PIPE_BUF.
      // Never truncate attribution: with no usable error row, leave no close either.
      writeFile(this.file('unclosable'), '1\n');
      warning('collection_error_too_long');
    } else {
      this.errorLocked(row.kind === 'job_close' ? 'close_too_long' : 'record_too_long', row.kind === 'job_close'
        ? { bytes: String(bytes.length) }
        : { observation_id: row.observation_id, bytes: String(bytes.length) });
    }
    return null;
  }
  // A channel write that fails or finds no pipe leaves its record unacknowledged, and the close
  // lists its id. The job's first such failure also writes one collection_error naming it, so the
  // failure is visible even before a close; later failures add no row, which bounds them.
  channelFailedLocked(row) {
    try { fs.writeFileSync(this.file('channel-failed'), `${row.observation_id}\n`, { flag: 'wx', mode: 0o600 }); } catch (err) {
      if (err.code === 'EEXIST') return;
      throw err;
    }
    warning('channel_write_failed');
    this.errorLocked('channel_write_failed', { observation_id: row.observation_id });
  }
  errorLocked(reason, metadata = {}) {
    const n = BigInt(readText(this.file('error-counter'), '0').trim() || '0') + 1n;
    replaceFile(this.file('error-counter'), n.toString());
    return this.appendLocked(this.row('collection_error', `error/${n}`, { summary: { reason, ...metadata } }));
  }
  collectionError(reason) {
    // Only recorder-owned reason codes cross this boundary; callers cannot print an exception.
    const allowed = new Set(['local_write_failed', 'stale_lock_taken_over', 'client_observation_failed',
      'forward_listen_failed', 'forward_tls_refused', 'forward_head_refused',
      'independent_trace_start_failed', 'independent_trace_stop_failed']);
    const code = allowed.has(reason) ? reason : 'client_observation_failed';
    warning(code);
    try { return this.locking ? this.errorLocked(code) : this.withLock(() => this.errorLocked(code)); } catch { return null; }
  }
  // descriptor.monoNs is the client's own reading E of the request's start, where it takes one;
  // else E is read here, as the start is written, before the request's first byte leaves.
  // descriptor.wallAt is the client's wall time of that start, used only in a job with no anchor.
  start(descriptor) {
    return this.safe(() => {
      const url = new URL(descriptor.url);
      if (!isApiHost(url.hostname)) return null;
      const auth = credentialHash(descriptor.authorization);
      const authorized = auth !== null;
      const budget = !authorized ? ['unknown', 'anonymous'] : auth === this.credential ? ['actions_repository', this.context.repository_id] : ['unknown', 'unmatched-credential'];
      const method = String(descriptor.method || 'GET').toUpperCase();
      if (!/^[A-Z]+$/.test(method)) throw new Error('invalid method');
      // Nothing from either body survives: just the connection-free query decision.
      const boundedQuery = url.pathname === '/graphql' && noConnections(descriptor.body);
      return this.withLock(() => {
        const at = this.eventTime(descriptor.monoNs ?? process.hrtime.bigint(), descriptor.wallAt ?? (this.anchor ? null : new Date()));
        const seq = (BigInt(decimal(readText(this.file('counter'), '0').trim())) + 1n).toString();
        const row = this.row('request_start', `${seq}/start`, { request_seq: seq, method, api_host: url.hostname,
          route: normalizeRoute(url.href), step_key: descriptor.step ?? this.env.GITHUB_ACTION ?? null,
          client: descriptor.client ?? null, request_started_at: at.utc, request_offset_ns: at.offset,
          budget_owner_kind: budget[0], budget_owner_id: budget[1], content_creation: ['GET', 'HEAD'].includes(method) ? false : null });
        replaceFile(this.file('counter'), seq);
        writeFile(this.file(`requests/${seq}.json`), canonical({ row, authorized, boundedQuery }));
        this.appendLocked(row);
        return seq;
      });
    });
  }
  // Node and forwarding clients publish at body end; the Go client publishes at headers.
  // In either case the time is the client's own header-arrival observation (descriptor.monoNs,
  // and descriptor.wallAt for a job with no anchor), never a later publication-time reading.
  response(seq, descriptor = {}) {
    if (seq === null || seq === undefined || seq === '') return null;
    return this.safe(() => this.withLock(() => {
      seq = decimal(seq);
      const saved = JSON.parse(fs.readFileSync(this.file(`requests/${seq}.json`), 'utf8'));
      const headers = headersObject(descriptor.headers);
      const status = descriptor.status == null ? null : decimal(descriptor.status);
      const at = status === null ? { utc: null, offset: null } : this.eventTime(descriptor.monoNs, descriptor.wallAt);
      const fields = { ...saved.row, status, response_at: at.utc, response_offset_ns: at.offset,
        graphql_cost: null, charge_class: 'unknown', charged_units: null, charge_upper_bound: null, charge_basis: null };
      for (const [suffix, column] of Object.entries(RATE)) fields[column] = headers[`x-ratelimit-${suffix}`] ?? null;
      if (status !== null) {
        if ((fields.method === 'GET' && fields.route === '/rate_limit') || (status === '304' && saved.authorized)) {
          fields.charge_class = 'free'; fields.charged_units = '0'; fields.charge_basis = FREE_BASIS;
        } else if (fields.route === '/graphql') {
          fields.graphql_cost = readGraphqlCost(descriptor.body, headers['content-encoding']);
          if (fields.graphql_cost !== null) { fields.charge_class = 'charged_graphql'; fields.charged_units = fields.graphql_cost; }
          // A forwarder reads the request body after the start, so it hands it in here.
          else if (descriptor.requestBody !== undefined ? noConnections(descriptor.requestBody) : saved.boundedQuery) { fields.charge_class = 'charged_graphql'; fields.charge_upper_bound = '1'; fields.charge_basis = GRAPHQL_BASIS; }
        } else { fields.charge_upper_bound = '1'; fields.charge_basis = REST_BASIS; }
      }
      return this.appendLocked(this.row('response', `${seq}/response`, fields));
    }));
  }
  error(seq) { return this.response(seq, { status: null }); }
  summary(prior, acknowledged) {
    const accepted = prior.filter(row => acknowledged.has(row.observation_id));
    const last = decimal(readText(this.file('counter'), '0').trim());
    return { expected_request_count: last, response_count: String(new Set(prior.filter(row => row.kind === 'response').map(row => row.request_seq)).size),
      last_request_seq: last, observation_digest: digest(accepted), unacknowledged_ids: [...new Set([
        ...prior.filter(row => !acknowledged.has(row.observation_id)).map(row => row.observation_id),
        ...readText(this.file('refused.jsonl')).split('\n').filter(Boolean).map(text => JSON.parse(text).observation_id),
      ])].sort(byteOrder) };
  }
  // The post part's close, printed by the post step as it is made. Each prior record the channel
  // did not take is printed before it as raw evidence, never as an acknowledgement: the close lists
  // those ids in unacknowledged_ids and its digest covers the acknowledged records alone, so a late
  // print never excuses an earlier failed write and the reading reads the job incomplete.
  closeLog(print = writeStdout) {
    return this.safe(() => this.withLock(() => {
      const prior = this.rows();
      const existing = prior.find(row => row.kind === 'job_close');
      if (existing) return existing;
      const acknowledged = this.acknowledged();
      const shown = new Set(acknowledged);
      const show = rows => {
        for (const row of rows) if (!shown.has(row.observation_id)) {
          shown.add(row.observation_id);
          try { print(line(row)); } catch { warning('log_write_failed'); }
        }
      };
      show(prior);
      if (fs.existsSync(this.file('unclosable'))) return null;
      const close = this.appendLocked(this.row('job_close', 'close', { summary: this.summary(prior, acknowledged) }), false);
      if (!close) { show(this.rows()); return null; }
      try { print(line(close)); fs.appendFileSync(this.file('printed.txt'), `${close.observation_id}\n`, { mode: 0o600 }); } catch { warning('log_write_failed'); }
      return close;
    }));
  }
}

function executable(name, env) {
  for (const directory of (env.PATH || '').split(path.delimiter)) {
    if (!directory) continue;
    const candidate = path.resolve(directory, name);
    try { fs.accessSync(candidate, fs.constants.X_OK); if (fs.statSync(candidate).isFile()) return candidate; } catch { /* Next PATH entry. */ }
  }
  return '';
}
// The job's open: its files, its context and its job_open. runner is the runner context of
// runnerContext, read from /proc unless a test names its own origin.
function openJob({ env = process.env, sourceDir = __dirname, runner } = {}) {
  const dir = path.join(env.RUNNER_TEMP, 'api-record');
  if (fs.existsSync(path.join(dir, 'ready'))) return new Recorder({ env, dir });
  fs.mkdirSync(dir, { recursive: true, mode: 0o700 }); fs.chmodSync(dir, 0o700);
  fs.mkdirSync(path.join(dir, 'requests'), { mode: 0o700 });
  const token = env['INPUT_GITHUB-TOKEN'] ?? env.GH_TOKEN ?? '';
  writeFile(path.join(dir, 'credential.sha256'), token ? hash(token) : '');
  delete env['INPUT_GITHUB-TOKEN'];
  // GH_TOKEN is owned by the calling release script; do not mutate its parent environment.
  if (!fs.existsSync(path.join(dir, 'node'))) fs.symlinkSync(process.execPath, path.join(dir, 'node'));
  for (const filename of ['recorder.cjs', 'cli.cjs', 'preload.cjs', 'forward.cjs', 'forward-routes.json']) {
    if (fs.existsSync(path.join(sourceDir, filename))) fs.copyFileSync(path.join(sourceDir, filename), path.join(dir, filename));
  }
  // The independent tap shares no parser or module with this recorder.
  const tap = path.resolve(sourceDir, '../../scripts/api-trace-tap.cjs');
  if (fs.existsSync(tap)) fs.copyFileSync(tap, path.join(dir, 'api-trace-tap.cjs'));
  // The gh every client runs by this path; only collection-only jobs may fall back before ready.
  fs.mkdirSync(path.join(dir, 'bin'), { mode: 0o700 }); fs.copyFileSync(path.join(sourceDir, 'bin', 'gh'), path.join(dir, 'bin', 'gh')); fs.chmodSync(path.join(dir, 'bin', 'gh'), 0o700);
  writeFile(path.join(dir, 'real-gh'), executable('gh', env));
  runner ??= runnerContext({ env });
  // One anchor for the job, sampled here only, and only where O is the nearest Runner.Worker's
  // start: a job with no such origin, a container job among them, has no anchor, null offsets
  // and a null job start.
  const anchor = runner.worker_start_ns === null ? null : sampleAnchor(runner.worker_start_ns);
  let matrix = JSON.parse(env.INPUT_MATRIX ?? env.API_RECORD_MATRIX ?? 'null') ?? {};
  if (typeof matrix !== 'object' || Array.isArray(matrix)) throw new Error('matrix must be an object');
  matrix = JSON.parse(canonical(matrix));
  const workflowRef = env.GITHUB_WORKFLOW_REF || '';
  const marker = workflowRef.indexOf('/.github/workflows/');
  const workflowPath = marker < 0 ? workflowRef.split('@')[0] : workflowRef.slice(marker + 1).split('@')[0];
  const context = { schema_version: '1', repository: env.GITHUB_REPOSITORY, repository_id: env.GITHUB_REPOSITORY_ID || null,
    workflow_path: workflowPath, workflow_revision: env.GITHUB_WORKFLOW_SHA || null, event_name: env.GITHUB_EVENT_NAME,
    run_id: env.GITHUB_RUN_ID, run_attempt: decimal(env.GITHUB_RUN_ATTEMPT || '1'), run_attempt_started_at: null,
    job_instance_id: crypto.randomUUID(), job_key: `${env['INPUT_JOB-WORKFLOW'] ?? env.API_RECORD_JOB_WORKFLOW}:${env.GITHUB_JOB}`,
    job_name: null, matrix, runner_name: env.RUNNER_NAME || null,
    job_started_at: anchor ? anchoredEvent(anchor, anchor.offset_origin_mono_ns).utc : null };
  writeFile(path.join(dir, 'context.json'), canonical({ context, anchor }));
  writeFile(path.join(dir, 'counter'), '0');
  const recorder = new Recorder({ env, dir });
  const summary = anchor ? { clock_anchor: anchor, ...(runner.origin_estimate ? { origin_estimate: runner.origin_estimate } : {}) } : null;
  recorder.withLock(() => recorder.appendLocked(recorder.row('job_open', 'open', { summary })));
  if (env.API_RECORD_TRACE === '1') {
    writeFile(path.join(dir, 'trace-on'), '1\n');
    writeFile(path.join(dir, 'trace-post'), '1\n');
  }
  writeFile(path.join(dir, 'ready'), '1\n');
  return recorder;
}

async function postJob({ env = process.env, print = writeStdout } = {}) {
  const dir = path.join(env.RUNNER_TEMP || '', 'api-record');
  if (!fs.existsSync(path.join(dir, 'ready'))) return;
  const recorder = new Recorder({ env, dir });
  const closed = recorder.closeLog(print);
  const trace = path.join(env.RUNNER_TEMP, 'api-trace.tsv');
  if (fs.existsSync(recorder.file('trace-post')) && fs.existsSync(trace)) {
    const input = fs.createReadStream(trace, { encoding: 'utf8' });
    for await (const entry of readline.createInterface({ input, crlfDelay: Infinity })) print(`api-trace: ${entry}\n`);
  }
  return closed;
}
// The unix-socket forwarder, shared by each client that can send its requests to a socket (gh's
// http_unix_socket; curl's --unix-socket): plain HTTP/1.1, one request a connection. The request
// head (64 KiB at most) names the host. For an API host the start is written as the head arrives,
// before the upstream connect. The head goes upstream with `Connection: close`, over TLS to the
// Host on port 443 (or the Host's own port) with that server name, or in plain TCP to
// API_RECORD_TEST_UPSTREAM, honored only where API_RECORD_TEST=1, with the Host kept; the connect
// has connectTimeoutMs. Bytes are relayed both ways until either side closes. The answer's status
// and five rate headers are read off the first bytes upstream, past any 1xx head, before its body,
// and the forwarder takes its own process.hrtime.bigint() reading of their arrival then.
// TLS upstreams use HTTPS_PROXY/https_proxy and the original Host's NO_PROXY match,
// including non-API redirect hops; an HTTP proxy receives CONNECT, then TLS only.
// A /graphql answer's body (4 MiB at most) and its request's (1 MiB at most) are kept in memory
// for the cost and the bound, then dropped; no other header and no other body is kept. The
// response is written when the answer ends, with that header-arrival reading, and an error row
// where no answer head came (a refused or timed-out connect, a failed handshake, a reset, a client
// gone first). Any other host is relayed and never recorded. A first byte 0x16 (a TLS hello sent
// to the socket) and a head that is no request close the connection with a collection_error and no
// start.
// A loopback listener rewrites only its own Host. An optional token is added only to exact
// GET/HEAD API route pairs in token.routes, and never replaces a client's Authorization.
const HEAD_LIMIT = 64 * 1024;
const HOP_HEADERS = new Set(['connection', 'keep-alive', 'proxy-connection']);
const UPSTREAM_END = 'Connection: close\r\n\r\n';
function parseHead(text, request) {
  const [first, ...lines] = text.split('\r\n');
  const match = request ? /^([A-Z]+) (\S+) HTTP\/1\.[01]$/.exec(first) : /^HTTP\/\d(?:\.\d)? (\d{3})(?: |$)/.exec(first);
  if (!match) return null;
  const headers = [];
  for (const line of lines) {
    const index = line.indexOf(':');
    if (index <= 0) { if (request) return null; continue; }
    headers.push({ name: line.slice(0, index).trim().toLowerCase(), value: line.slice(index + 1).trim(), line });
  }
  const value = name => headers.find(header => header.name === name)?.value;
  const chunked = /(?:^|,)\s*chunked\s*$/i.test(value('transfer-encoding') ?? '');
  if (!request) {
    const kept = {};
    for (const header of headers) if (ANSWER_HEADERS.has(header.name)) kept[header.name] = header.value;
    return { status: Number(match[1]), headers: kept, chunked };
  }
  let target = match[2], host = value('host');
  if (/^https?:\/\//i.test(target)) { const url = new URL(target); host ??= url.host; target = `${url.pathname}${url.search}`; }
  const authority = /^(\[[0-9A-Fa-f:.]+\]|[A-Za-z0-9.-]+)(?::(\d{1,5}))?$/.exec(host ?? '');
  if (!target.startsWith('/') || !authority) return null;
  return { method: match[1], path: target, hostname: authority[1].replace(/^\[|\]$/g, '').toLowerCase(),
    port: authority[2] ? Number(authority[2]) : null, authorization: value('authorization') ?? null, chunked,
    portText: authority[2] ?? null,
    upstreamHead: Buffer.from(`${[first, ...headers.filter(header => !HOP_HEADERS.has(header.name)).map(header => header.line)].join('\r\n')}\r\n${UPSTREAM_END}`, 'latin1') };
}
function dechunk(bytes) {
  const parts = [];
  for (let at = 0; ;) {
    const end = bytes.indexOf('\r\n', at);
    if (end < 0) return null;
    const size = Number.parseInt(bytes.subarray(at, end).toString('latin1').split(';')[0].trim(), 16);
    if (!Number.isSafeInteger(size) || size < 0) return null;
    if (size === 0) return Buffer.concat(parts);
    at = end + 2;
    if (at + size + 2 > bytes.length) return null;
    parts.push(bytes.subarray(at, at + size));
    at += size + 2;
  }
}
// NO_PROXY as gh's Go client reads it (golang.org/x/net/http/httpproxy, Config and useProxy):
// comma-separated, case-folded entries; `*` anywhere bypasses every host; an IP or CIDR entry
// matches only an IP-literal target, IPv4-mapped IPv6 included; `example.com` matches that host
// and its subdomains, `.example.com` and `*.example.com` its subdomains only; an entry's port must
// equal the target's, and an entry with no host before its port is ignored. localhost and loopback
// addresses always bypass. A rule list of null bypasses everything.
const LOOPBACK = new net.BlockList();
LOOPBACK.addSubnet('127.0.0.0', 8, 'ipv4');
LOOPBACK.addAddress('::1', 'ipv6');
const MAPPED_IPV4 = new net.BlockList();
MAPPED_IPV4.addSubnet('::ffff:0:0', 96, 'ipv6');
function ipFamily(address) {
  const version = address.includes('%') ? 0 : net.isIP(address);
  return version === 4 ? 'ipv4' : version === 6 ? 'ipv6' : null;
}
// Go's net.SplitHostPort: `host:port` with one colon, or `[host]:port`; the port may be empty.
function splitHostPort(value) {
  let host, port;
  if (value.startsWith('[')) {
    const end = value.indexOf(']');
    if (end < 0 || value[end + 1] !== ':') return null;
    host = value.slice(1, end); port = value.slice(end + 2);
  } else {
    const at = value.lastIndexOf(':');
    if (at < 0 || value.indexOf(':') !== at) return null;
    host = value.slice(0, at); port = value.slice(at + 1);
  }
  return /[[\]:]/.test(port) || /[[\]]/.test(host) ? null : { host, port };
}
function noProxyRules(value) {
  const rules = [];
  for (const part of value.split(',')) {
    const entry = part.trim().toLowerCase();
    if (!entry) continue;
    if (entry === '*') return null;
    const [address, prefix, ...more] = entry.split('/');
    const network = prefix === undefined || more.length ? null : ipFamily(address);
    if (network && /^\d+$/.test(prefix) && Number(prefix) <= (network === 'ipv4' ? 32 : 128)) {
      const ips = new net.BlockList();
      ips.addSubnet(address, Number(prefix), network);
      // Go unmasks mapped networks to IPv4 only when the network retains all 96
      // mapping bits; an ordinary IPv6 CIDR never includes a mapped/IPv4 target.
      const ipv4 = network === 'ipv4' || (Number(prefix) >= 96 && MAPPED_IPV4.check(address, network));
      rules.push({ ips, port: '', ipv4 });
      continue;
    }
    const split = splitHostPort(entry);
    if (split && !split.host) continue;
    const host = split ? split.host : entry, port = split ? split.port : '';
    const family = ipFamily(host);
    if (family) {
      const ips = new net.BlockList();
      ips.addAddress(host, family);
      rules.push({ ips, port });
      continue;
    }
    let suffix = host.startsWith('*.') ? host.slice(1) : host;
    if (/[^\x00-\x7f]/.test(suffix)) suffix = domainToASCII(suffix) || suffix;
    rules.push(suffix.startsWith('.') ? { suffix, port } : { suffix: `.${suffix}`, exact: suffix, port });
  }
  return rules;
}
function bypassesProxy(rules, hostname, port) {
  const family = ipFamily(hostname);
  if (hostname === 'localhost' || (family && LOOPBACK.check(hostname, family)) || rules === null) return true;
  const ipv4 = family === 'ipv4' || (family === 'ipv6' && MAPPED_IPV4.check(hostname, family));
  return rules.some(rule => (!rule.port || rule.port === String(port)) && (rule.ips
    ? family !== null && (rule.ipv4 === undefined || rule.ipv4 === ipv4) && rule.ips.check(hostname, family)
    : family === null && (hostname.endsWith(rule.suffix) || hostname === rule.exact)));
}
function forwardSocket(recorder, { listen, client, connectTimeoutMs = 300000, apiHost = null, token = null }) {
  const env = recorder.env;
  let proxy = null;
  if (env.HTTPS_PROXY || env.https_proxy) {
    try {
      const value = (env.HTTPS_PROXY || env.https_proxy).trim();
      const address = value.includes('://') ? value : `http://${value}`;
      proxy = new URL(address);
      if (proxy.protocol !== 'http:' || proxy.username || proxy.password || /^http:\/\/[^/?#]*@/i.test(address)) {
        throw new Error('unsupported proxy');
      }
    } catch {
      // Reject before listening so callers retain their collection-only fallback or
      // allocated refusal, with a collection_error instead of a measured exchange.
      return Promise.reject(new Error('unsupported upstream proxy'));
    }
  }
  const noProxy = proxy ? noProxyRules(env.NO_PROXY || env.no_proxy || '') : null;
  let test = null;
  if (env.API_RECORD_TEST === '1' && env.API_RECORD_TEST_UPSTREAM) {
    // A test's stand-in, never GitHub: a malformed address fails the listen, not over to TLS.
    test = /^\[?([^\]]+)\]?:(\d{1,5})$/.exec(env.API_RECORD_TEST_UPSTREAM);
    if (!test) return Promise.reject(new Error('invalid test upstream'));
  }
  const open = new Set();
  let own = null;
  let idle = null;
  const relay = (socket, done) => {
    let head = Buffer.alloc(0), answer = Buffer.alloc(0), upstream = null, seq = null, graphql = false, finished = false;
    let status = null, headers = null, observed = null, requestChunked = false, answerChunked = false;
    let sent = { chunks: [], bytes: 0 }, kept = { chunks: [], bytes: 0 }, fromClient = null, fromUpstream = null;
    const keep = (store, chunk, limit) => {
      store.bytes += chunk.length;
      if (store.bytes <= limit + HEAD_LIMIT) store.chunks.push(chunk);
      else store.chunks.length = 0;
    };
    const body = (store, limit, chunked) => {
      if (store.bytes > limit + HEAD_LIMIT) return null;
      const bytes = Buffer.concat(store.chunks);
      return chunked ? dechunk(bytes) : bytes;
    };
    const finish = () => {
      if (finished) return;
      finished = true;
      // Neither side's later bytes reach a store or the other side: the exchange is decided.
      if (fromClient) socket.off('data', fromClient);
      if (fromUpstream) upstream.off('data', fromUpstream);
      if (seq !== null) {
        if (status === null) recorder.error(seq);
        else recorder.response(seq, { status, headers, ...observed, ...(graphql
          ? { body: body(kept, ANSWER_BODY_LIMIT, answerChunked), requestBody: body(sent, REQUEST_BODY_LIMIT, requestChunked) } : {}) });
      }
      head = answer = null; sent = kept = null;
      if (!socket.destroyed) socket.end(() => socket.destroy());
      done();
    };
    const refuse = reason => { finished = true; recorder.collectionError(reason); socket.destroy(); done(); };
    const read = chunk => {
      if (status !== null) { if (graphql) keep(kept, chunk, ANSWER_BODY_LIMIT); return; }
      if (answer === null) return;
      answer = Buffer.concat([answer, chunk]);
      for (let end = answer.indexOf('\r\n\r\n'); end >= 0; end = answer.indexOf('\r\n\r\n')) {
        const parsed = end + 4 <= HEAD_LIMIT ? parseHead(answer.subarray(0, end).toString('latin1'), false) : null;
        if (!parsed) { answer = null; return; }
        const rest = answer.subarray(end + 4);
        if (parsed.status >= 100 && parsed.status < 200 && parsed.status !== 101) { answer = rest; continue; }
        // The final head's arrival: the forwarder's own reading, handed to the response row.
        observed = recorder.instant();
        ({ status, headers } = parsed); answerChunked = parsed.chunked;
        answer = null;
        if (graphql && rest.length) keep(kept, rest, ANSWER_BODY_LIMIT);
        return;
      }
      if (answer.length > HEAD_LIMIT) answer = null;
    };
    const connect = (request, rest) => {
      const host = test ? test[1] : request.hostname, port = test ? Number(test[2]) : request.port ?? 443;
      const plain = test && env.API_RECORD_TEST_UPSTREAM_TLS !== '1';
      const timer = setTimeout(() => upstream?.destroy(), connectTimeoutMs);
      const closed = () => { clearTimeout(timer); finish(); };
      const watch = stream => {
        if (stream === upstream) return stream;
        upstream?.off('close', closed);
        upstream = stream;
        stream.on('error', () => { /* 'close' follows; no upstream message reaches a log. */ });
        stream.once('close', closed);
        return stream;
      };
      const relayUpstream = tunnel => {
        if (finished) { tunnel?.destroy(); return; }
        const stream = plain ? (tunnel ?? net.connect({ host, port }))
          : tls.connect({ host, port, ALPNProtocols: ['http/1.1'], ...(net.isIP(host) ? {} : { servername: host }), ...(tunnel ? { socket: tunnel } : {}) });
        watch(stream);
        if (plain && tunnel) clearTimeout(timer);
        else stream.once(plain ? 'connect' : 'secureConnect', () => clearTimeout(timer));
        fromUpstream = chunk => {
          if (finished) return;
          if (seq !== null) read(chunk);
          if (!socket.destroyed && !socket.write(chunk)) upstream.pause();
        };
        stream.on('data', fromUpstream);
        socket.on('drain', () => upstream.resume());
        stream.on('drain', () => socket.resume());
        fromClient = chunk => {
          if (finished) return;
          if (graphql) keep(sent, chunk, REQUEST_BODY_LIMIT);
          if (!upstream.write(chunk)) socket.pause();
        };
        stream.write(request.upstreamHead);
        if (rest.length) fromClient(rest);
        socket.on('data', fromClient);
        socket.on('end', () => upstream.end());
        stream.resume();
        socket.resume();
      };
      const targetPort = request.port === null ? '443' : request.portText;
      if (!proxy || bypassesProxy(noProxy, request.hostname, targetPort)) { relayUpstream(); return; }
      // No request head, body or credential is sent before the tunnel's TLS stream.
      const transport = watch(net.connect({ host: proxy.hostname.replace(/^\[|\]$/g, ''), port: Number(proxy.port || 80) }));
      const authority = `${net.isIP(request.hostname) === 6 ? `[${request.hostname}]` : request.hostname}:${targetPort}`;
      let connectHead = Buffer.alloc(0);
      const readConnect = chunk => {
        if (finished) return;
        connectHead = Buffer.concat([connectHead, chunk]);
        const end = connectHead.indexOf('\r\n\r\n');
        if (end < 0) {
          if (connectHead.length > HEAD_LIMIT) transport.destroy();
          return;
        }
        const parsed = end + 4 <= HEAD_LIMIT ? parseHead(connectHead.subarray(0, end).toString('latin1'), false) : null;
        // An upstream speaks only after the client's first TLS or request bytes, so bytes after
        // the CONNECT answer are no tunnel this forwarder can use.
        if (parsed?.status !== 200 || connectHead.length > end + 4) { transport.destroy(); return; }
        transport.pause();
        transport.off('data', readConnect);
        connectHead = null;
        relayUpstream(transport);
      };
      transport.on('data', readConnect);
      transport.once('connect', () => transport.write(`CONNECT ${authority} HTTP/1.1\r\nHost: ${authority}\r\n\r\n`));
    };
    const onHead = chunk => {
      if (!head.length && chunk[0] === 0x16) return refuse('forward_tls_refused');
      head = Buffer.concat([head, chunk]);
      const end = head.indexOf('\r\n\r\n');
      if (end < 0 ? head.length > HEAD_LIMIT : end + 4 > HEAD_LIMIT) return refuse('forward_head_refused');
      if (end < 0) return;
      socket.off('data', onHead);
      socket.pause();
      let request = null;
      try { request = parseHead(head.subarray(0, end).toString('latin1'), true); } catch { /* No request. */ }
      if (!request) return refuse('forward_head_refused');
      if (apiHost && request.hostname === own?.address && request.port === own?.port) {
        // A URL-replacement client addresses this listener; only its own Host is rewritten.
        // Socket clients keep their original Host, including a non-API redirect's host.
        request.hostname = apiHost; request.port = null;
        request.upstreamHead = Buffer.from(request.upstreamHead.toString('latin1').replace(/^Host:[^\r\n]*/im, `Host: ${apiHost}`), 'latin1');
      }
      if (token && request.hostname === 'api.github.com' && (request.port === null || request.port === 443)
          && request.authorization === null && token.routes.has(`${request.method} ${normalizeRoute(request.path)}`)) {
        request.authorization = `Bearer ${token.value}`;
        const text = request.upstreamHead.toString('latin1');
        request.upstreamHead = Buffer.from(`${text.slice(0, -UPSTREAM_END.length)}Authorization: ${request.authorization}\r\n${UPSTREAM_END}`, 'latin1');
      }
      const rest = head.subarray(end + 4);
      head = null;
      if (isApiHost(request.hostname)) {
        seq = recorder.start({ method: request.method, url: `https://${request.hostname}${request.path}`, client, authorization: request.authorization });
        graphql = seq !== null && normalizeRoute(request.path) === '/graphql';
        requestChunked = request.chunked;
      }
      connect(request, rest);
    };
    socket.on('data', onHead);
    socket.on('error', () => { /* 'close' follows. */ });
    socket.on('close', () => { if (upstream && !upstream.destroyed) upstream.destroy(); else finish(); });
    return { abort() { socket.destroy(); upstream?.destroy(); finish(); } };
  };
  const server = net.createServer({ allowHalfOpen: true }, socket => {
    const connection = relay(socket, () => { open.delete(connection); if (!open.size && idle) idle(); });
    open.add(connection);
  });
  // Stop listening, wait for the open connections to end (ms at most), then end the rest, each
  // with its response or error row.
  const close = (ms = 5000) => new Promise(resolve => {
    server.close();
    const timer = setTimeout(() => { idle = null; for (const connection of [...open]) connection.abort(); resolve(); }, ms);
    idle = () => { clearTimeout(timer); resolve(); };
    if (!open.size) idle();
  });
  return new Promise((resolve, reject) => {
    // sun_path holds 108 bytes with its terminating zero; never let a longer path be cut short.
    if (typeof listen === 'string' && Buffer.byteLength(listen) > 107) { reject(new Error('socket path over 107 bytes')); return; }
    server.once('error', reject);
    server.listen(listen, () => { server.off('error', reject); server.on('error', () => {}); own = server.address(); resolve({ close, address: own }); });
  });
}

// `gh -- <args>`, which bin/gh runs: the real gh (API_RECORD_REAL_GH, else real-gh) as this
// process's child, with its arguments, standard input, output and error untouched, GH_TELEMETRY=false
// and GH_CONFIG_DIR a directory of its own (mode 0700) holding the forwarder's socket, a config.yml
// of the one line naming it as gh's http_unix_socket, and a copy of the caller's hosts.yml where
// one exists. gh sends every request there, REST, GraphQL, uploads and each redirect hop, with
// `Connection: close`. TERM, INT and HUP are passed on. It exits with gh's status, or 128 plus
// gh's signal, once the open connections have ended (5 s at most), and removes the directory.
// Where recording cannot start, collection-only gh runs with its original configuration.
// With API_ALLOCATION set, a failed recorder or socket refuses the child instead.
// With trace-on, the independent tap is a child between gh and this same forwarder.
// Its socket bind gates client startup. It is stopped and reaped after gh and the forwarder
// drain; RUNNER_TEMP/api-trace.tsv is independent evidence, never input to recorder counts. Startup failure
// records independent_trace_start_failed and leaves gh using the recorder forwarder.
const RELAYED_SIGNALS = ['SIGTERM', 'SIGINT', 'SIGHUP'];
function ghConfigDir(env) {
  if (env.GH_CONFIG_DIR) return env.GH_CONFIG_DIR;
  if (env.XDG_CONFIG_HOME) return path.join(env.XDG_CONFIG_HOME, 'gh');
  return path.join(env.HOME || os.homedir(), '.config', 'gh');
}
// A bind, not a timer, makes the tap ready. Watch and then check the socket so even
// a fast bind cannot be missed. Failure leaves gh on the recorder forwarder.
async function startGhTrace(recorder, work, forward, env) {
  const listen = path.join(work, 'trace');
  const childEnv = { ...env };
  delete childEnv.NODE_OPTIONS;
  // API_TRACE_ECHO 1 or events reaches only this child, whose echo goes to the step's stderr;
  // runGh removes the flag from gh's own environment.
  const child = spawn(process.execPath, [recorder.file('api-trace-tap.cjs'), listen, forward,
    path.join(env.RUNNER_TEMP, 'api-trace.tsv')], { env: childEnv, stdio: ['ignore', 'ignore', ['1', 'events'].includes(env.API_TRACE_ECHO) ? 'inherit' : 'ignore'] });
  const ended = new Promise(resolve => { child.once('error', () => resolve(false)); child.once('exit', code => resolve(code === 0)); });
  let watcher, timer;
  try {
    await new Promise((resolve, reject) => {
      const ready = () => {
        try { if (fs.statSync(listen).isSocket()) resolve(); } catch (err) { if (err.code !== 'ENOENT') reject(err); }
      };
      watcher = fs.watch(work, ready);
      watcher.once('error', reject);
      child.once('error', reject);
      child.once('exit', () => reject(new Error('trace exited before ready')));
      timer = setTimeout(() => reject(new Error('trace did not bind')), 5000);
      ready();
    });
  } catch {
    await stopGhTrace({ child, ended });
    throw new Error('trace unavailable');
  } finally {
    watcher?.close();
    clearTimeout(timer);
  }
  return { child, ended, listen };
}
async function stopGhTrace(trace) {
  if (trace.child.exitCode === null && trace.child.signalCode === null) trace.child.kill('SIGTERM');
  const timer = setTimeout(() => trace.child.kill('SIGKILL'), 5000);
  try { return await trace.ended; } finally { clearTimeout(timer); }
}
async function runGh(args, env = process.env) {
  const argv = args[0] === '--' ? args.slice(1) : args;
  let real = env.API_RECORD_REAL_GH || '';
  if (!real) try { real = readText(path.join(env.RUNNER_TEMP || '', 'api-record', 'real-gh')).trim(); } catch { /* No gh named. */ }
  let recorder = null, work = null, forwarder = null, trace = null, childEnv = { ...env };
  delete childEnv.API_TRACE_ECHO;
  // Keep cancellation handled while the tap binds too; a pending signal reaches gh as
  // soon as it starts, and both children are reaped before this command returns.
  let child = null, pendingSignal = null;
  const pass = new Map(RELAYED_SIGNALS.map(name => [name, () => {
    pendingSignal = name;
    try { child?.kill(name); } catch { /* gh has ended. */ }
  }]));
  for (const [name, handler] of pass) process.on(name, handler);
  try {
    recorder = new Recorder({ env });
    work = fs.mkdtempSync(path.join(recorder.dir, 'gh-'));
    const socket = path.join(work, 'socket');
    let clientSocket = socket;
    const hosts = path.join(ghConfigDir(env), 'hosts.yml');
    if (fs.existsSync(hosts)) { fs.copyFileSync(hosts, path.join(work, 'hosts.yml')); fs.chmodSync(path.join(work, 'hosts.yml'), 0o600); }
    forwarder = await forwardSocket(recorder, { listen: socket, client: 'gh' });
    if (fs.existsSync(recorder.file('trace-on'))) {
      try {
        trace = await startGhTrace(recorder, work, socket, env);
        clientSocket = trace.listen;
      } catch {
        recorder.collectionError('independent_trace_start_failed');
      }
    }
    writeFile(path.join(work, 'config.yml'), `http_unix_socket: ${JSON.stringify(clientSocket)}\n`);
    childEnv = { ...childEnv, GH_CONFIG_DIR: work, GH_TELEMETRY: 'false' };
  } catch {
    if (recorder) recorder.collectionError('forward_listen_failed'); else warning('recorder_unavailable');
    if (work) fs.rmSync(work, { recursive: true, force: true });
    work = null;
    if (Object.hasOwn(env, 'API_ALLOCATION')) {
      if (forwarder) await forwarder.close(0);
      if (trace) await stopGhTrace(trace);
      for (const [name, handler] of pass) process.off(name, handler);
      process.exitCode = 1;
      return;
    }
  }
  let code = 127, signal = null;
  if (real) {
    child = spawn(real, argv, { env: childEnv, stdio: 'inherit' });
    if (pendingSignal) child.kill(pendingSignal);
    [code, signal] = await new Promise(resolve => {
      child.once('error', () => { warning('gh_unavailable'); resolve([127, null]); });
      child.once('exit', (exitCode, exitSignal) => resolve([exitCode, exitSignal]));
    });
  } else warning('gh_unavailable');
  if (forwarder) await forwarder.close(5000);
  if (trace && !await stopGhTrace(trace)) recorder.collectionError('independent_trace_stop_failed');
  for (const [name, handler] of pass) process.off(name, handler);
  if (work) fs.rmSync(work, { recursive: true, force: true });
  process.exitCode = signal ? 128 + os.constants.signals[signal] : code ?? 1;
}

// start and response read one JSON descriptor on standard input. A start's descriptor names the
// method, url, client, optional step and the request's Authorization value, which is hashed and
// dropped. A response's names the status and the five rate headers. --mono-ns is the client's own
// CLOCK_MONOTONIC reading of the event; started_at and response_at are its own wall readings at
// that event, which only a job with no anchor uses.
async function cli(argv = process.argv.slice(2), env = process.env) {
  const [command, ...args] = argv;
  // gh runs its caller's command whatever state the recorder is in, so it opens the recorder itself.
  if (command === 'gh') return runGh(args, env);
  if (command === 'forward') return local(path.join(__dirname, 'forward.cjs')).run(args, env);
  const flag = name => { const index = args.indexOf(name); return index < 0 ? undefined : args[index + 1]; };
  const recorder = new Recorder({ env });
  const seq = flag('--seq'), monoNs = flag('--mono-ns');
  if (command === 'start') {
    const descriptor = JSON.parse(fs.readFileSync(0, 'utf8'));
    const result = recorder.start({ ...descriptor, monoNs, wallAt: descriptor.started_at });
    if (result !== null) writeStdout(`${result}\n`);
    return;
  }
  if (command === 'response') {
    const descriptor = JSON.parse(fs.readFileSync(0, 'utf8'));
    recorder.response(seq, { status: descriptor.status, headers: descriptor.headers, monoNs, wallAt: descriptor.response_at });
    return;
  }
  if (command === 'error') { recorder.error(seq); return; }
  throw new Error('unsupported recorder command');
}

module.exports = { Recorder, openJob, postJob, cli, canonical, logical, digest, timestamp, utcFromNs, sampleAnchor, anchoredEvent,
  normalizeRoute, isApiHost, processParents, runnerContext, readGraphqlCost, forwardSocket,
  ROUTES, ANSWER_BODY_LIMIT, ANSWER_HEADERS, RELAYED_SIGNALS };
