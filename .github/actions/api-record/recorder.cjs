// Contract-v4 API observations. No API body or credential is persisted. Client hooks call
// start synchronously before sending, then response at body end with the header-arrival time,
// or error on a transport failure. All job processes share the sequence lock and journal.
//
// The command line reads descriptors on stdin, never argv: start; response --seq N; error
// --seq N; flush; upload; gh -- <args>, the real gh with every request through the unix-socket
// forwarder below (forwardSocket, which each client that can send to a socket reuses); forward
// --listen-env NAME -- <cmd>, or forward --curl --header-file FILE -- <curl args> <URL>.
// Table authentication belongs to writer-connection.cjs; the insertAll transport below is
// independent of it. Stage A has no writer settings and uses only the output-pipe channel.
'use strict';

const fs = require('node:fs');
const path = require('node:path');
const crypto = require('node:crypto');
const zlib = require('node:zlib');
const http = require('node:http');
const https = require('node:https');
const net = require('node:net');
const tls = require('node:tls');
const os = require('node:os');
const { spawn, spawnSync } = require('node:child_process');
const readline = require('node:readline');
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
    const allowed = new Set(['local_write_failed', 'stale_lock_taken_over', 'upload_failed', 'writer_unavailable', 'test_failure', 'client_observation_failed',
      'forward_listen_failed', 'forward_tls_refused', 'forward_head_refused',
      'independent_trace_start_failed', 'independent_trace_stop_failed']);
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
          // A forwarder reads the request body after the start, so it hands it in here.
          else if (descriptor.requestBody !== undefined ? noConnections(descriptor.requestBody) : saved.boundedQuery) { fields.charge_class = 'charged_graphql'; fields.charge_upper_bound = '1'; fields.charge_basis = GRAPHQL_BASIS; }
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
  for (const filename of ['recorder.cjs', 'preload.cjs', 'forward.cjs', 'writer-connection.cjs']) {
    if (fs.existsSync(path.join(sourceDir, filename))) fs.copyFileSync(path.join(sourceDir, filename), path.join(dir, filename));
  }
  // The independent tap shares no parser or module with this recorder.
  const tap = path.resolve(sourceDir, '../../scripts/api-trace-tap.cjs');
  if (fs.existsSync(tap)) fs.copyFileSync(tap, path.join(dir, 'api-trace-tap.cjs'));
  // The gh every client runs by this path; it runs the real gh as it is until `ready` exists.
  fs.mkdirSync(path.join(dir, 'bin'), { mode: 0o700 }); fs.copyFileSync(path.join(sourceDir, 'bin', 'gh'), path.join(dir, 'bin', 'gh')); fs.chmodSync(path.join(dir, 'bin', 'gh'), 0o700);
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
  if (env.API_RECORD_TRACE === '1') {
    writeFile(path.join(dir, 'trace-on'), '1\n');
    writeFile(path.join(dir, 'trace-post'), '1\n');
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
  let closed;
  if (recorder.mode === 'log') {
    closed = recorder.closeLog(print);
  } else {
    writeFile(recorder.file('uploader.stop'), '1\n');
    const pid = Number(readText(recorder.file('uploader.pid')));
    const until = process.hrtime.bigint() + 20000000000n;
    while (alive(pid) && !fs.existsSync(recorder.file('uploader.done')) && process.hrtime.bigint() < until) await sleep(50);
    if (alive(pid) && !fs.existsSync(recorder.file('uploader.done'))) {
      try { process.kill(pid, 'SIGTERM'); } catch { /* Already gone. */ }
    }
    closed = await recorder.closeTable(configuredTransport(recorder), { print });
  }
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
// and five rate headers are read off the first bytes upstream, past any 1xx head, before its body.
// A /graphql answer's body (4 MiB at most) and its request's (1 MiB at most) are kept in memory
// for the cost and the bound, then dropped; no other header and no other body is kept. The
// response is written when the answer ends, and an error row where no answer head came (a refused
// or timed-out connect, a failed handshake, a reset, a client gone first). Any other host is
// relayed and never recorded. A first byte 0x16 (a TLS hello sent to the socket) and a head that
// is no request close the connection with a collection_error and no start.
const HEAD_LIMIT = 64 * 1024;
const REQUEST_BODY_LIMIT = 1024 * 1024;
const ANSWER_BODY_LIMIT = 4 * 1024 * 1024;
const ANSWER_HEADERS = new Set(['content-encoding', ...Object.keys(RATE).map(name => `x-ratelimit-${name}`)]);
const HOP_HEADERS = new Set(['connection', 'keep-alive', 'proxy-connection']);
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
    upstreamHead: Buffer.from([first, ...headers.filter(header => !HOP_HEADERS.has(header.name)).map(header => header.line), 'Connection: close', '', ''].join('\r\n'), 'latin1') };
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
function forwardSocket(recorder, { listen, client, connectTimeoutMs = 300000, apiHost = null }) {
  const env = recorder.env;
  let test = null;
  if (env.API_RECORD_TEST === '1' && env.API_RECORD_TEST_UPSTREAM) {
    // A test's stand-in, never GitHub: a malformed address fails the listen, not over to TLS.
    test = /^\[?([^\]]+)\]?:(\d{1,5})$/.exec(env.API_RECORD_TEST_UPSTREAM);
    if (!test) return Promise.reject(new Error('invalid test upstream'));
  }
  const open = new Set();
  let idle = null;
  const relay = (socket, done) => {
    let head = Buffer.alloc(0), answer = Buffer.alloc(0), upstream = null, seq = null, graphql = false, finished = false;
    let status = null, headers = null, responseAt = null, responseOffsetNs = null, requestChunked = false, answerChunked = false;
    let sent = { chunks: [], bytes: 0 }, kept = { chunks: [], bytes: 0 }, fromClient = null, fromUpstream = null;
    const keep = (store, chunk, limit) => { store.bytes += chunk.length; if (store.bytes <= limit + HEAD_LIMIT) store.chunks.push(chunk); };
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
        else recorder.response(seq, { status, headers, responseAt, responseOffsetNs, ...(graphql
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
        ({ status, headers } = parsed); answerChunked = parsed.chunked;
        responseAt = new Date().toISOString(); responseOffsetNs = recorder.offset();
        answer = null;
        if (graphql && rest.length) keep(kept, rest, ANSWER_BODY_LIMIT);
        return;
      }
      if (answer.length > HEAD_LIMIT) answer = null;
    };
    const connect = (request, rest) => {
      const host = test ? test[1] : request.hostname, port = test ? Number(test[2]) : request.port ?? 443;
      const plain = test && env.API_RECORD_TEST_UPSTREAM_TLS !== '1';
      upstream = plain ? net.connect({ host, port }) : tls.connect({ host, port, ALPNProtocols: ['http/1.1'], ...(net.isIP(host) ? {} : { servername: host }) });
      const timer = setTimeout(() => upstream.destroy(), connectTimeoutMs);
      upstream.once(plain ? 'connect' : 'secureConnect', () => clearTimeout(timer));
      upstream.on('error', () => { /* 'close' follows; no upstream message reaches a log. */ });
      upstream.once('close', () => { clearTimeout(timer); finish(); });
      fromUpstream = chunk => {
        if (finished) return;
        if (seq !== null) read(chunk);
        if (!socket.destroyed && !socket.write(chunk)) upstream.pause();
      };
      upstream.on('data', fromUpstream);
      socket.on('drain', () => upstream.resume());
      upstream.on('drain', () => socket.resume());
      fromClient = chunk => {
        if (finished) return;
        if (graphql) keep(sent, chunk, REQUEST_BODY_LIMIT);
        if (!upstream.write(chunk)) socket.pause();
      };
      upstream.write(request.upstreamHead);
      if (rest.length) fromClient(rest);
      socket.on('data', fromClient);
      socket.on('end', () => upstream.end());
      socket.resume();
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
      if (apiHost) {
        // A URL-replacement client addresses loopback; only this listener fixes the API host.
        // Socket clients keep their original Host, including a non-API redirect's host.
        request.hostname = apiHost; request.port = null;
        request.upstreamHead = Buffer.from(request.upstreamHead.toString('latin1').replace(/^Host:[^\r\n]*/im, `Host: ${apiHost}`), 'latin1');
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
    server.listen(listen, () => { server.off('error', reject); server.on('error', () => {}); resolve({ close, address: server.address() }); });
  });
}

// `gh -- <args>`, which bin/gh runs: the real gh (API_RECORD_REAL_GH, else real-gh) as this
// process's child, with its arguments, standard input, output and error untouched, GH_TELEMETRY=false
// and GH_CONFIG_DIR a directory of its own (mode 0700) holding the forwarder's socket, a config.yml
// of the one line naming it as gh's http_unix_socket, and a copy of the caller's hosts.yml where
// one exists. gh sends every request there, REST, GraphQL, uploads and each redirect hop, with
// `Connection: close`. TERM, INT and HUP are passed on. It exits with gh's status, or 128 plus
// gh's signal, once the open connections have ended (5 s at most), and removes the directory.
// Where the recorder cannot open or the socket cannot listen, gh runs alone with the caller's own
// configuration after a collection_error: the caller is never failed.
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
  const child = spawn(process.execPath, [recorder.file('api-trace-tap.cjs'), listen, forward,
    path.join(env.RUNNER_TEMP, 'api-trace.tsv')], { env: childEnv, stdio: ['ignore', 'ignore', env.API_TRACE_ECHO === '1' ? 'inherit' : 'ignore'] });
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

async function cli(argv = process.argv.slice(2), env = process.env) {
  const [command, ...args] = argv;
  // gh runs its caller's command whatever state the recorder is in, so it opens the recorder itself.
  if (command === 'gh') return runGh(args, env);
  if (command === 'forward') return local(path.join(__dirname, 'forward.cjs')).run(args, env);
  const recorder = new Recorder({ env });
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
  throw new Error('unsupported recorder command');
}

module.exports = { Recorder, InsertAllWriter, openJob, postJob, cli, canonical, logical, digest, timestamp,
  normalizeRoute, isApiHost, runnerContext, readGraphqlCost, headersObject, insertAllTransport, modeFor, forwardSocket };
if (require.main === module) cli().catch(() => { warning('command_failed'); });
