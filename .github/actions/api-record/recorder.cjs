// Contract-v4 API observations. No API body or credential is persisted. Client hooks call
// start synchronously before sending, then response at body end with the header-arrival time,
// or error on a transport failure. All job processes share the sequence lock and journal.
//
// The command line reads descriptors on stdin, never argv: start; response --seq N; error
// --seq N; flush; upload. Optional gh/forward command modules belong to their client tasks.
// Table authentication belongs to writer-connection.cjs; the insertAll transport below is
// independent of it. Stage A has no writer settings and uses only the output-pipe channel.
'use strict';

const fs = require('node:fs');
const path = require('node:path');
const crypto = require('node:crypto');
const zlib = require('node:zlib');
const http = require('node:http');
const https = require('node:https');
const { spawn, spawnSync } = require('node:child_process');
const local = require('node:module').createRequire(__filename);

const PREFIX = 'api-record: ';
const COLUMNS = `schema_version observation_id kind repository repository_id workflow_path workflow_revision event_name run_id run_attempt run_attempt_started_at job_instance_id job_key job_name matrix runner_name job_started_at step_key client request_seq method api_host route request_started_at request_offset_ns response_at response_offset_ns status budget_owner_kind budget_owner_id rate_resource rate_limit rate_remaining rate_used rate_reset graphql_cost charge_class charged_units charge_upper_bound charge_basis content_creation summary written_at`.split(' ');
const INT64 = new Set('schema_version run_attempt request_seq request_offset_ns response_offset_ns status rate_limit rate_remaining rate_used rate_reset graphql_cost charged_units charge_upper_bound'.split(' '));
const TIMESTAMPS = new Set('run_attempt_started_at job_started_at request_started_at response_at written_at'.split(' '));
const REQUIRED = 'schema_version observation_id kind repository workflow_path event_name run_id run_attempt job_instance_id job_key matrix'.split(' ');
const RATE = { resource: 'rate_resource', limit: 'rate_limit', remaining: 'rate_remaining', used: 'rate_used', reset: 'rate_reset' };
const REST_BASIS = 'https://docs.github.com/en/rest/using-the-rest-api/rate-limits-for-the-rest-api#primary-rate-limit-for-authenticated-users (one primary unit per REST request; endpoint charge unproven)';
const GRAPHQL_BASIS = 'https://docs.github.com/en/graphql/overview/rate-limits-and-query-limits-for-the-graphql-api#primary-rate-limit (minimum one point; no connection arguments)';
const FREE_BASIS = 'https://docs.github.com/en/rest/using-the-rest-api/best-practices-for-using-the-rest-api#use-conditional-requests-when-appropriate';
const sleepWord = new Int32Array(new SharedArrayBuffer(4));
const sleep = ms => new Promise(resolve => setTimeout(resolve, ms));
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

function timestamp(value = new Date().toISOString()) {
  const text = value instanceof Date ? value.toISOString() : String(value);
  const match = /^(\d{4}-\d\d-\d\d[T ]\d\d:\d\d:\d\d)(?:\.(\d{1,9}))?(Z|[+-]\d\d:\d\d)$/.exec(text);
  if (!match) throw new Error('invalid timestamp');
  const ms = Date.parse(`${match[1]}${match[3]}`);
  if (!Number.isFinite(ms)) throw new Error('invalid timestamp');
  return `${new Date(ms).toISOString().slice(0, 19)}.${(match[2] || '').padEnd(6, '0').slice(0, 6)}Z`;
}

function logical(input) {
  const row = {};
  for (const key of REQUIRED) if (input[key] === undefined || input[key] === null) throw new Error(`required column: ${key}`);
  if (['request_start', 'response'].includes(input.kind)) {
    for (const key of ['request_seq', 'method', 'api_host', 'route', 'request_started_at']) {
      if (input[key] === undefined || input[key] === null) throw new Error(`required request column: ${key}`);
    }
  }
  for (const key of COLUMNS) {
    if (key === 'written_at') continue;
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
function processParents(pid, read) {
  let child = null;
  const visited = new Set();
  while (pid > 1 && !visited.has(pid)) {
    visited.add(pid);
    let stat;
    try { stat = readStat(read(`/proc/${pid}/stat`)); } catch { break; }
    if (stat.comm === 'Runner.Worker') return { worker: stat, workerPid: pid, stepPid: child };
    child = pid;
    pid = Number(stat.fields[1]);
  }
  return null;
}
function runnerContext({ pid = process.pid, read = p => fs.readFileSync(p, 'latin1'), ticks, monotonic = process.hrtime.bigint(), env = process.env } = {}) {
  const empty = { job_started_at: null, worker_start_ns: null, stepPid: null };
  // A test never walks up to the real runner, even when it runs in Actions.
  if (env.API_RECORD_TEST === '1' && ticks === undefined) return empty;
  const parents = processParents(pid, read);
  if (!parents?.stepPid) return empty;
  try {
    if (ticks === undefined) {
      const result = spawnSync('getconf', ['CLK_TCK'], { encoding: 'utf8', timeout: 1000 });
      if (result.status !== 0) return empty;
      ticks = Number(result.stdout.trim());
    }
    if (!Number.isSafeInteger(ticks) || ticks <= 0) return empty;
    const boot = /^btime (\d+)$/m.exec(read('/proc/stat'));
    if (!boot) return empty;
    const start = BigInt(parents.worker.fields[19]) * 1000000000n / BigInt(ticks);
    const uptime = read('/proc/uptime').split(/\s+/, 1)[0];
    const [seconds, fraction = ''] = uptime.split('.');
    const uptimeNs = BigInt(seconds) * 1000000000n + BigInt(fraction.padEnd(9, '0').slice(0, 9));
    const wallUs = BigInt(boot[1]) * 1000000n + start / 1000n;
    const iso = new Date(Number(wallUs / 1000n)).toISOString().slice(0, 19);
    return { job_started_at: `${iso}.${(wallUs % 1000000n).toString().padStart(6, '0')}Z`, worker_start_ns: (monotonic - uptimeNs + start).toString(), stepPid: parents.stepPid };
  } catch { return empty; }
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
  const pathname = new URL(raw, 'https://api.github.com').pathname;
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
  if (!(typeof body === 'string' || Buffer.isBuffer(body)) || Buffer.byteLength(body) > 1024 * 1024) return false;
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
    if (bytes.length > 4 * 1024 * 1024) return null;
    if (String(encoding).toLowerCase() === 'gzip') bytes = zlib.gunzipSync(bytes, { maxOutputLength: 4 * 1024 * 1024 });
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
function writeStdout(text) {
  const bytes = Buffer.from(text);
  if (bytes.length >= 4096 || fs.writeSync(1, bytes, 0, bytes.length) !== bytes.length) throw new Error('log write failed');
}

class Recorder {
  constructor({ env = process.env, dir = path.join(env.RUNNER_TEMP || '', 'api-record') } = {}) {
    this.env = env;
    this.dir = dir;
    const saved = JSON.parse(fs.readFileSync(path.join(dir, 'context.json'), 'utf8'));
    this.context = saved.context;
    this.mode = saved.mode;
    this.workerStart = saved.worker_start_ns === null ? null : BigInt(saved.worker_start_ns);
    this.credential = readText(path.join(dir, 'credential.sha256')).trim();
    this.locking = false;
  }
  file(name) { return path.join(this.dir, name); }
  rows() { return readText(this.file('journal.jsonl')).split('\n').filter(Boolean).map(text => JSON.parse(text)); }
  acknowledged() { return new Set(readText(this.file(this.mode === 'table' ? 'acked.txt' : 'printed.txt')).split('\n').filter(Boolean)); }
  pending() { const acked = this.acknowledged(); return this.rows().filter(row => !acked.has(row.observation_id)); }
  offset(now = process.hrtime.bigint()) { return this.workerStart === null ? null : (now - this.workerStart).toString(); }
  safe(work, fallback = null) {
    try { return work(); } catch { this.collectionError('local_write_failed'); return fallback; }
  }
  withLock(work) {
    const file = this.file('sequence.lock');
    const token = crypto.randomUUID();
    const deadline = process.hrtime.bigint() + 11000000000n;
    let takeover = false;
    for (;;) {
      let fd;
      try { fd = fs.openSync(file, 'wx', 0o600); } catch (err) {
        if (err.code !== 'EEXIST') throw err;
        try {
          const stat = fs.statSync(file);
          if (Date.now() - stat.mtimeMs > 10000) {
            let holder = {};
            try { holder = JSON.parse(readText(file)); } catch { /* A dead partial lock. */ }
            if (!alive(holder.pid)) {
              // All contenders recheck the inode: do not unlink a successor's live lock.
              if (fs.statSync(file).ino === stat.ino) { fs.unlinkSync(file); takeover = true; }
              continue;
            }
          }
        } catch (err) { if (err.code !== 'ENOENT') throw err; }
        if (process.hrtime.bigint() >= deadline) throw new Error('lock unavailable');
        Atomics.wait(sleepWord, 0, 0, 2);
        continue;
      }
      try { fs.writeFileSync(fd, JSON.stringify({ pid: process.pid, token })); } finally { fs.closeSync(fd); }
      break;
    }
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
    return { ...logical({ ...this.context, ...fields, kind, observation_id: `${this.context.job_instance_id}/${suffix}` }), written_at: timestamp() };
  }
  channel(bytes) {
    if (bytes.length >= 4096) return false;
    let pid;
    if (this.env.API_RECORD_TEST === '1') {
      pid = Number(this.env.API_RECORD_TEST_CHANNEL_PID);
      if (!Number.isSafeInteger(pid) || pid <= 1) return false;
    } else {
      pid = processParents(process.pid, p => fs.readFileSync(p, 'latin1'))?.stepPid;
      if (!pid) return false;
    }
    let fd;
    try {
      fd = fs.openSync(`/proc/${pid}/fd/1`, fs.constants.O_WRONLY | fs.constants.O_APPEND | fs.constants.O_NONBLOCK | fs.constants.O_NOCTTY);
      // Open again for every record: a step may replace fd 1 after the preceding observation.
      if (!fs.fstatSync(fd).isFIFO()) return false;
      return fs.writeSync(fd, bytes, 0, bytes.length) === bytes.length;
    } catch { return false; } finally { if (fd !== undefined) fs.closeSync(fd); }
  }
  appendLocked(row, emitChannel = true) {
    const bytes = Buffer.from(line(row));
    const fits = bytes.length < 4096;
    // A table row of any length goes to the table; only its log line is refused.
    if (fits || this.mode === 'table') fs.appendFileSync(this.file('journal.jsonl'), bytes.subarray(PREFIX.length), { mode: 0o600 });
    if (fits) {
      if (emitChannel && this.mode === 'log' && this.channel(bytes)) fs.appendFileSync(this.file('printed.txt'), `${row.observation_id}\n`, { mode: 0o600 });
      return row;
    }
    if (this.mode === 'log') {
      fs.appendFileSync(this.file('refused.jsonl'), `${canonical({ observation_id: row.observation_id })}\n`, { mode: 0o600 });
    }
    if (row.kind === 'collection_error') {
      // Even a replacement cannot keep an arbitrarily large context under PIPE_BUF.
      // Never truncate attribution: in log mode, with no usable error row, leave no close either.
      if (this.mode === 'log') writeFile(this.file('unclosable'), '1\n');
      warning('collection_error_too_long');
    } else {
      this.errorLocked(row.kind === 'job_close' ? 'close_too_long' : 'record_too_long', row.kind === 'job_close'
        ? { bytes: String(bytes.length) }
        : { observation_id: row.observation_id, bytes: String(bytes.length) });
    }
    return this.mode === 'table' ? row : null;
  }
  errorLocked(reason, metadata = {}) {
    const n = BigInt(readText(this.file('error-counter'), '0').trim() || '0') + 1n;
    writeFile(this.file('error-counter'), n.toString());
    return this.appendLocked(this.row('collection_error', `error/${n}`, { summary: { reason, ...metadata } }));
  }
  collectionError(reason) {
    // Only recorder-owned reason codes cross this boundary; callers cannot print an exception.
    const allowed = new Set(['local_write_failed', 'stale_lock_taken_over', 'upload_failed', 'writer_unavailable', 'test_failure', 'client_observation_failed']);
    const code = allowed.has(reason) ? reason : 'client_observation_failed';
    warning(code);
    try { return this.locking ? this.errorLocked(code) : this.withLock(() => this.errorLocked(code)); } catch { return null; }
  }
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
        const seq = (BigInt(readText(this.file('counter'), '0').trim() || '0') + 1n).toString();
        const row = this.row('request_start', `${seq}/start`, { request_seq: seq, method, api_host: url.hostname,
          route: normalizeRoute(url.href), step_key: descriptor.step ?? this.env.GITHUB_ACTION ?? null,
          client: descriptor.client ?? null, request_started_at: timestamp(), request_offset_ns: this.offset(),
          budget_owner_kind: budget[0], budget_owner_id: budget[1], content_creation: ['GET', 'HEAD'].includes(method) ? false : null });
        writeFile(this.file('counter'), seq);
        writeFile(this.file(`requests/${seq}.json`), canonical({ row, authorized, boundedQuery }));
        this.appendLocked(row);
        return seq;
      });
    });
  }
  response(seq, descriptor = {}) {
    if (seq === null || seq === undefined || seq === '') return null;
    return this.safe(() => this.withLock(() => {
      seq = decimal(seq);
      const saved = JSON.parse(fs.readFileSync(this.file(`requests/${seq}.json`), 'utf8'));
      const headers = headersObject(descriptor.headers);
      const status = descriptor.status == null ? null : decimal(descriptor.status);
      const fields = { ...saved.row, status, response_at: status === null ? null : timestamp(descriptor.responseAt ?? descriptor.response_at),
        response_offset_ns: status === null ? null : descriptor.responseOffsetNs != null ? decimal(descriptor.responseOffsetNs) : this.offsetAt(descriptor.responseAt ?? descriptor.response_at),
        graphql_cost: null, charge_class: 'unknown', charged_units: null, charge_upper_bound: null, charge_basis: null };
      for (const [suffix, column] of Object.entries(RATE)) fields[column] = headers[`x-ratelimit-${suffix}`] ?? null;
      if (status !== null) {
        if ((fields.method === 'GET' && fields.route === '/rate_limit') || (status === '304' && saved.authorized)) {
          fields.charge_class = 'free'; fields.charged_units = '0'; fields.charge_basis = FREE_BASIS;
        } else if (fields.route === '/graphql') {
          fields.graphql_cost = readGraphqlCost(descriptor.body, headers['content-encoding']);
          if (fields.graphql_cost !== null) { fields.charge_class = 'charged_graphql'; fields.charged_units = fields.graphql_cost; }
          else if (saved.boundedQuery) { fields.charge_class = 'charged_graphql'; fields.charge_upper_bound = '1'; fields.charge_basis = GRAPHQL_BASIS; }
        } else { fields.charge_upper_bound = '1'; fields.charge_basis = REST_BASIS; }
      }
      return this.appendLocked(this.row('response', `${seq}/response`, fields));
    }));
  }
  offsetAt(at) {
    if (this.workerStart === null) return null;
    if (!at) return this.offset();
    const normalized = timestamp(at);
    const seconds = BigInt(Date.parse(`${normalized.slice(0, 19)}Z`)) * 1000000n;
    const wallNs = seconds + BigInt(normalized.slice(20, 26)) * 1000n;
    return this.offset(process.hrtime.bigint() + wallNs - BigInt(Date.now()) * 1000000n);
  }
  error(seq) { return this.response(seq, { status: null }); }
  flushLog() {
    return this.safe(() => this.withLock(() => {
      for (const row of this.pending()) {
        if (this.channel(Buffer.from(line(row)))) fs.appendFileSync(this.file('printed.txt'), `${row.observation_id}\n`, { mode: 0o600 });
      }
    }));
  }
  acknowledge(ids) {
    if (ids.length) this.withLock(() => fs.appendFileSync(this.file('acked.txt'), `${ids.join('\n')}\n`, { mode: 0o600 }));
  }
  summary(prior, acknowledged) {
    const accepted = prior.filter(row => acknowledged.has(row.observation_id));
    const last = decimal(readText(this.file('counter'), '0').trim() || '0');
    return { expected_request_count: last, response_count: String(new Set(prior.filter(row => row.kind === 'response').map(row => row.request_seq)).size),
      last_request_seq: last, observation_digest: digest(accepted), unacknowledged_ids: [...new Set([
        ...prior.filter(row => !acknowledged.has(row.observation_id)).map(row => row.observation_id),
        ...readText(this.file('refused.jsonl')).split('\n').filter(Boolean).map(text => JSON.parse(text).observation_id),
      ])].sort(byteOrder) };
  }
  closeLog(print = writeStdout) {
    return this.safe(() => this.withLock(() => {
      const prior = this.rows();
      const existing = prior.find(row => row.kind === 'job_close');
      if (existing) return existing;
      const printed = this.acknowledged();
      for (const row of prior) if (!printed.has(row.observation_id)) {
        try { print(line(row)); fs.appendFileSync(this.file('printed.txt'), `${row.observation_id}\n`, { mode: 0o600 }); printed.add(row.observation_id); }
        catch { warning('log_write_failed'); }
      }
      if (fs.existsSync(this.file('unclosable'))) return null;
      const close = this.appendLocked(this.row('job_close', 'close', { summary: this.summary(prior, printed) }), false);
      if (!close) {
        for (const row of this.rows()) if (!printed.has(row.observation_id)) {
          try { print(line(row)); fs.appendFileSync(this.file('printed.txt'), `${row.observation_id}\n`, { mode: 0o600 }); }
          catch { warning('log_write_failed'); }
        }
        return null;
      }
      try { print(line(close)); fs.appendFileSync(this.file('printed.txt'), `${close.observation_id}\n`, { mode: 0o600 }); } catch { warning('log_write_failed'); }
      return close;
    }));
  }
  async closeTable(transport, { print = writeStdout, ...options } = {}) {
    // The uploader has been stopped before this call. Only this final writer may acknowledge.
    const writer = new InsertAllWriter(this, transport, options);
    await writer.flush();
    const close = this.safe(() => this.withLock(() => {
      const prior = this.rows();
      if (fs.existsSync(this.file('unclosable'))) return null;
      return prior.find(row => row.kind === 'job_close') || this.appendLocked(this.row('job_close', 'close', { summary: this.summary(prior, this.acknowledged()) }), false);
    }));
    await writer.flush();
    const copy = this.rows();
    for (const row of [...copy.filter(row => row.kind !== 'job_close'), ...copy.filter(row => row.kind === 'job_close')]) {
      const text = line(row);
      // A row too long for one pipe write is in the table; its collection_error stands in the copy.
      if (Buffer.byteLength(text) >= 4096) continue;
      try { print(text); } catch { warning('log_copy_failed'); }
    }
    return close;
  }
}

function modeFor(env) {
  return env.INPUT_PROVIDER && env['INPUT_SERVICE-ACCOUNT'] && env.INPUT_TABLE && env.ACTIONS_ID_TOKEN_REQUEST_URL ? 'table' : 'log';
}
function executable(name, env) {
  for (const directory of (env.PATH || '').split(path.delimiter)) {
    if (!directory) continue;
    const candidate = path.resolve(directory, name);
    try { fs.accessSync(candidate, fs.constants.X_OK); if (fs.statSync(candidate).isFile()) return candidate; } catch { /* Next PATH entry. */ }
  }
  return '';
}
function openJob({ env = process.env, sourceDir = __dirname, startUploader = true } = {}) {
  const dir = path.join(env.RUNNER_TEMP, 'api-record');
  if (fs.existsSync(path.join(dir, 'ready'))) return new Recorder({ env, dir });
  fs.mkdirSync(dir, { recursive: true, mode: 0o700 }); fs.chmodSync(dir, 0o700);
  fs.mkdirSync(path.join(dir, 'requests'), { mode: 0o700 });
  const token = env['INPUT_GITHUB-TOKEN'] ?? env.GH_TOKEN ?? '';
  writeFile(path.join(dir, 'credential.sha256'), token ? hash(token) : '');
  delete env['INPUT_GITHUB-TOKEN'];
  // GH_TOKEN is owned by the calling release script; do not mutate its parent environment.
  if (!fs.existsSync(path.join(dir, 'node'))) fs.symlinkSync(process.execPath, path.join(dir, 'node'));
  for (const filename of ['recorder.cjs', 'preload.cjs', 'gh.cjs', 'forward.cjs', 'writer-connection.cjs']) {
    if (fs.existsSync(path.join(sourceDir, filename))) fs.copyFileSync(path.join(sourceDir, filename), path.join(dir, filename));
  }
  if (fs.existsSync(path.join(sourceDir, 'bin', 'gh'))) {
    fs.mkdirSync(path.join(dir, 'bin'), { mode: 0o700 }); fs.copyFileSync(path.join(sourceDir, 'bin', 'gh'), path.join(dir, 'bin', 'gh')); fs.chmodSync(path.join(dir, 'bin', 'gh'), 0o700);
  }
  writeFile(path.join(dir, 'real-gh'), executable('gh', env));
  const runner = runnerContext({ env });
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
    job_name: null, matrix, runner_name: env.RUNNER_NAME || null, job_started_at: runner.job_started_at };
  const mode = modeFor(env);
  writeFile(path.join(dir, 'context.json'), canonical({ context, mode, worker_start_ns: runner.worker_start_ns }));
  writeFile(path.join(dir, 'counter'), '0');
  const recorder = new Recorder({ env, dir });
  recorder.withLock(() => recorder.appendLocked(recorder.row('job_open', 'open')));
  if (mode === 'table' && startUploader) {
    const childEnv = { ...env }; delete childEnv.GH_TOKEN; delete childEnv.GITHUB_TOKEN; delete childEnv['INPUT_GITHUB-TOKEN'];
    const child = spawn(process.execPath, [path.join(dir, 'recorder.cjs'), 'upload'], { env: childEnv, detached: true, stdio: 'ignore' });
    child.on('error', () => recorder.collectionError('writer_unavailable'));
    if (child.pid) writeFile(path.join(dir, 'uploader.pid'), String(child.pid));
    child.unref();
  }
  writeFile(path.join(dir, 'ready'), '1\n');
  return recorder;
}

// The transport sees only rows, never a request body captured from a GitHub client. Its access
// token supplier is called for each attempt; writer-connection keeps that token in memory.
function insertAllTransport({ endpoint, accessToken = async () => null, timeoutMs = 1000 }) {
  return async body => {
    const token = await accessToken();
    return new Promise((resolve, reject) => {
      const url = new URL(endpoint);
      const transport = url.protocol === 'https:' ? https : http;
      const bytes = Buffer.from(canonical(body));
      const request = transport.request(url, { method: 'POST', headers: { 'content-type': 'application/json', 'content-length': bytes.length,
        ...(token ? { authorization: `Bearer ${token}` } : {}) } }, response => {
        const chunks = []; let length = 0;
        response.on('data', chunk => { length += chunk.length; if (length > 1024 * 1024) request.destroy(new Error('insert response too large')); else chunks.push(chunk); });
        response.on('error', reject);
        response.on('end', () => {
          try { resolve({ status: response.statusCode, body: JSON.parse(Buffer.concat(chunks).toString('utf8')) }); } catch { reject(new Error('invalid insert response')); }
        });
      });
      const timer = setTimeout(() => request.destroy(new Error('insert timeout')), timeoutMs);
      request.once('close', () => clearTimeout(timer)); request.once('error', reject); request.end(bytes);
    });
  };
}
class InsertAllWriter {
  constructor(recorder, transport, { retryMs = 1000, maxAttempts = 3 } = {}) { this.recorder = recorder; this.transport = transport; this.retryMs = retryMs; this.maxAttempts = maxAttempts; }
  async flush({ reportFailure = true } = {}) {
    for (let attempt = 0; attempt < this.maxAttempts; attempt++) {
      const pending = this.recorder.withLock(() => this.recorder.pending());
      if (!pending.length) return true;
      const body = { skipInvalidRows: false, ignoreUnknownValues: false,
        rows: pending.map(row => ({ insertId: row.observation_id, json: { ...logical(row), written_at: timestamp() } })) };
      try {
        const result = await this.transport(body);
        if (result.status === 200 && result.body && typeof result.body === 'object' && !Array.isArray(result.body)) {
          const errors = result.body.insertErrors ?? [];
          if (!Array.isArray(errors) || errors.some(error => !Number.isInteger(Number(error.index)) || Number(error.index) < 0 || Number(error.index) >= pending.length)) throw new Error('invalid insert acknowledgement');
          const refused = new Set(errors.map(error => Number(error.index)));
          this.recorder.acknowledge(pending.filter((_, index) => !refused.has(index)).map(row => row.observation_id));
          if (this.recorder.withLock(() => this.recorder.pending().length) === 0) return true;
        }
      } catch { /* Transport exceptions and upstream messages never reach a log. */ }
      if (attempt + 1 < this.maxAttempts) await sleep(this.retryMs);
    }
    if (reportFailure && !fs.existsSync(this.recorder.file('upload-failed'))) {
      writeFile(this.recorder.file('upload-failed'), '1\n'); this.recorder.collectionError('upload_failed');
    }
    return false;
  }
}
function configuredTransport(recorder) {
  if (recorder.env.API_RECORD_TEST === '1' && recorder.env.API_RECORD_TEST_INSERT_URL) return insertAllTransport({ endpoint: recorder.env.API_RECORD_TEST_INSERT_URL });
  const filename = recorder.file('writer-connection.cjs');
  if (fs.existsSync(filename)) return local(filename).transport(recorder.env);
  // The live connection is deliberately a separate task. Missing authentication never silently
  // switches a table job to log acknowledgement or claims that its rows were accepted.
  return async () => { throw new Error('writer connection unavailable'); };
}
async function upload(recorder) {
  const writer = new InsertAllWriter(recorder, configuredTransport(recorder), { maxAttempts: 1 });
  if (recorder.env.API_RECORD_TEST === '1') writeStdout('uploader-ready\n');
  let failureSince = null;
  while (!fs.existsSync(recorder.file('uploader.stop'))) {
    if (await writer.flush({ reportFailure: false })) failureSince = null;
    else {
      failureSince ??= process.hrtime.bigint();
      if (process.hrtime.bigint() - failureSince >= 10000000000n && !fs.existsSync(recorder.file('upload-failed'))) {
        writeFile(recorder.file('upload-failed'), '1\n'); recorder.collectionError('upload_failed');
      }
    }
    await sleep(250);
  }
  writeFile(recorder.file('uploader.done'), '1\n');
}
async function postJob({ env = process.env, print = writeStdout } = {}) {
  const dir = path.join(env.RUNNER_TEMP || '', 'api-record');
  if (!fs.existsSync(path.join(dir, 'ready'))) return;
  const recorder = new Recorder({ env, dir });
  if (recorder.mode === 'log') return recorder.closeLog(print);
  writeFile(recorder.file('uploader.stop'), '1\n');
  const pid = Number(readText(recorder.file('uploader.pid')));
  const until = process.hrtime.bigint() + 20000000000n;
  while (alive(pid) && !fs.existsSync(recorder.file('uploader.done')) && process.hrtime.bigint() < until) await sleep(50);
  if (alive(pid) && !fs.existsSync(recorder.file('uploader.done'))) {
    try { process.kill(pid, 'SIGTERM'); } catch { /* Already gone. */ }
  }
  return recorder.closeTable(configuredTransport(recorder), { print });
}
async function cli(argv = process.argv.slice(2), env = process.env) {
  const recorder = new Recorder({ env });
  const [command, ...args] = argv;
  const seq = args[args.indexOf('--seq') + 1];
  if (command === 'upload') return upload(recorder);
  if (command === 'flush') return recorder.mode === 'log' ? recorder.flushLog() : new InsertAllWriter(recorder, configuredTransport(recorder)).flush();
  if (command === 'start') {
    const result = recorder.start(JSON.parse(fs.readFileSync(0, 'utf8')));
    if (result !== null) writeStdout(`${result}\n`);
    return;
  }
  if (command === 'response') {
    const text = fs.readFileSync(0, 'utf8');
    let descriptor;
    if (text.trimStart().startsWith('{')) descriptor = JSON.parse(text);
    else {
      const heads = text.split(/\r?\n\r?\n/).filter(head => /^HTTP\/[\d.]+ [2-5]\d\d\b/.test(head));
      const headers = heads.at(-1);
      if (!headers) throw new Error('missing response head');
      descriptor = { status: /^HTTP\/[\d.]+ (\d+)/.exec(headers)[1], headers, responseAt: timestamp() };
    }
    recorder.response(seq, descriptor);
    return;
  }
  if (command === 'error') { recorder.error(seq); return; }
  if (command === 'gh' || command === 'forward') {
    // Client modules are copied by main only when their tasks have supplied them.
    const filename = recorder.file(`${command}.cjs`);
    if (fs.existsSync(filename)) return local(filename).run(args, recorder);
  }
  throw new Error('unsupported recorder command');
}

module.exports = { Recorder, InsertAllWriter, openJob, postJob, cli, canonical, logical, digest, timestamp,
  normalizeRoute, isApiHost, runnerContext, readGraphqlCost, headersObject, insertAllTransport, modeFor };
if (require.main === module) cli().catch(() => { warning('command_failed'); });
