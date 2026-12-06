// A throwaway probe, deleted before its branch's work completes, of one question: does a row that
// a process writes to its step's output pipe reach the job log, whatever that process's own stdout
// and stderr are? .github/workflows/api-record-proof.yaml runs its three cases, and
// .github/scripts/api-record-channel-read.py reads the rows back out of the job logs.
//
// The rows are this probe's alone, not the API call recorder's contract: each is one line,
// `api-record-channel: ` and one JSON object, under 4,096 bytes with its newline (PIPE_BUF, so one
// write puts it in the pipe whole). A row names one observation:
//   open      v, uuid, seq, kind, run, attempt, job, job_id: the job's first row, seq 1, which
//             names the uuid its rows carry;
//   start     v, uuid, seq, kind, via, request, method, route, run, attempt, job, job_id;
//   response  a start's keys, status, and rate: the five x-ratelimit-* headers (limit, remaining,
//             used, reset, resource), each a string or null;
//   close     v, uuid, seq, kind, requests, responses, undici_starts, undici_responses, last_seq,
//             run, attempt, job, job_id: the counts of the job's rows before it.
// uuid names the job's rows (API_RECORD_CHANNEL_UUID, set once by the job's first step), and a
// reader takes as the job's rows only those under the uuid of the job's one open row; seq counts
// them from 1 across every process of the job, through a ledger under RUNNER_TEMP that holds each
// row's seq, kind, via and request id and nothing else, and no row but the open is written before
// it; request is one call's id, shared by its rows; job_id is the job's check run id
// (API_RECORD_CHANNEL_JOB_ID). method and route are normalized (`/repos/{owner}/{repo}/...`, a
// run's id as `{run_id}`, any other number as `{id}`). No row holds another header, a token or a
// body.
//
// Two paths write a call's rows, so each is proven on its own: the command writes `explicit` rows,
// a start before it sends the request and a response once the answer's headers are in, and a
// diagnostics_channel subscription to undici, the HTTP client under Node's fetch, writes `undici`
// rows from Node's own undici:request:create and undici:request:headers callbacks. A call that
// either undici callback did not report fails by name.
//
// Where a row goes. Each process finds the pipe from its own parents, never from a pid an earlier
// step saved: GitHub's runner starts one Runner.Worker process for each job, and each step's
// top-level process is its child, whose fd 1 is the pipe the runner reads into the step's log. The
// walk up /proc/<pid>/stat is `.github/scripts/gh-read.sh#_gh_read_deadline`'s, with its reading
// of each line: the comm runs from the first `(` to the last `)`, the fields are read after the
// last `) `, and the walk stops at pid 1 or at a stat it cannot read. The process opens
// /proc/<that child>/fd/1 once and writes each row there with one synchronous write as the
// observation is made. No Runner.Worker among the parents, a failed open of that file, a failed
// write, or a short write ends the command with status 1 and one line on stderr that names what
// failed and the error's code: a row goes nowhere else, so the command's own stdout and stderr stay
// exactly what its caller reads.
//
// Commands, each of which needs GITHUB_RUN_ID, GITHUB_RUN_ATTEMPT, GITHUB_JOB, RUNNER_TEMP,
// API_RECORD_CHANNEL_UUID and API_RECORD_CHANNEL_JOB_ID:
//   open
//       Writes the job's open row, before any other, and one line that names its uuid to stdout.
//   request <METHOD> </route> [--body-file <path>] [--content-type <type>]
//       One call to GITHUB_API_URL (https://api.github.com where unset) with GH_TOKEN, following
//       no redirect. The answer's body goes to stdout byte for byte, and only for a 2xx; any other
//       status fails by name, with the status alone.
//   forge-line
//       Prints to stdout a row that no call made, under a fresh uuid and seq 1000000, for case 3
//       to send to GitHub. It writes nothing to the step's pipe.
//   close
//       Writes the job's close row from the ledger's counts, and one line that gives them to
//       stdout.
//
// Run as: node .github/scripts/api-record-channel-proof.cjs <command> ...
'use strict';

const crypto = require('node:crypto');
const diagnostics = require('node:diagnostics_channel');
const fs = require('node:fs');
const path = require('node:path');

const PREFIX = 'api-record-channel: ';
const LINE_LIMIT = 4096;
const RATE = ['limit', 'remaining', 'used', 'reset', 'resource'];
const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/;
const FORGED_SEQ = 1000000;

// A failure the command names. Its message holds no body, no header value and no token.
class Refusal extends Error {}
class Usage extends Error {}

function errorCode(err) {
  if (err && typeof err.code === 'string') return err.code;
  if (err && err.cause && typeof err.cause.code === 'string') return err.cause.code;
  return (err && err.name) || 'an unknown error';
}

function refusal(what, err) {
  return new Refusal(err === undefined ? what : `${what}: ${errorCode(err)}`);
}

// The job's identity, read from the environment by each process.
function session() {
  const uuid = process.env.API_RECORD_CHANNEL_UUID || '';
  if (!UUID.test(uuid)) {
    throw refusal('API_RECORD_CHANNEL_UUID is not a lowercase UUID; the job sets it in its first step');
  }
  const names = {
    run: 'GITHUB_RUN_ID',
    attempt: 'GITHUB_RUN_ATTEMPT',
    job: 'GITHUB_JOB',
    job_id: 'API_RECORD_CHANNEL_JOB_ID',
    temp: 'RUNNER_TEMP',
  };
  const job = { uuid };
  for (const [key, name] of Object.entries(names)) {
    const value = process.env[name];
    if (!value) throw refusal(`${name} is not set`);
    job[key] = value;
  }
  job.ledger = path.join(job.temp, `api-record-channel-${uuid}.ledger`);
  return job;
}

// /proc/<pid>/stat: `<pid> (<comm>) <state> <ppid> ...`, read as gh-read.sh reads it; null where
// the file cannot be read.
function readStat(pid) {
  let text;
  try {
    text = fs.readFileSync(`/proc/${pid}/stat`, 'latin1');
  } catch {
    return null;
  }
  const line = text.split('\n', 1)[0];
  const open = line.indexOf('(');
  let comm = open < 0 ? line : line.slice(open + 1);
  const close = comm.lastIndexOf(')');
  if (close >= 0) comm = comm.slice(0, close);
  const after = line.lastIndexOf(') ');
  const fields = (after < 0 ? line : line.slice(after + 2)).trim().split(/\s+/);
  return { comm, fields };
}

// The step's top-level process: the child, on the way down, of the nearest Runner.Worker among
// this process's parents, this process included.
function stepProcess() {
  let pid = process.pid;
  let child = 0;
  let worker = 0;
  while (pid > 1) {
    const stat = readStat(pid);
    if (stat === null) break;
    if (stat.comm === 'Runner.Worker') {
      worker = pid;
      break;
    }
    child = pid;
    pid = Number(stat.fields[1]);
  }
  if (!worker || !child) {
    throw refusal("no Runner.Worker process is among this process's parents, so the step's output pipe is unknown");
  }
  return child;
}

let channel = null;

function channelFd() {
  if (channel === null) {
    const target = `/proc/${stepProcess()}/fd/1`;
    try {
      channel = fs.openSync(target, fs.constants.O_WRONLY | fs.constants.O_APPEND | fs.constants.O_NOCTTY);
    } catch (err) {
      throw refusal(`cannot open ${target}, the step's output`, err);
    }
  }
  return channel;
}

function readLedger(job) {
  let text = '';
  try {
    text = fs.readFileSync(job.ledger, 'utf8');
  } catch (err) {
    if (err.code !== 'ENOENT') throw refusal(`cannot read the ledger ${job.ledger}`, err);
  }
  const entries = [];
  for (const line of text.split('\n')) {
    if (line === '') continue;
    let entry;
    try {
      entry = JSON.parse(line);
    } catch {
      throw refusal(`the ledger ${job.ledger} holds a line that is not JSON`);
    }
    if (entry.seq !== entries.length + 1) throw refusal(`the ledger ${job.ledger} does not count its rows from 1`);
    entries.push(entry);
  }
  return entries;
}

let lastSeq = null;

function emit(job, fields) {
  if (lastSeq === null) lastSeq = readLedger(job).length;
  if (lastSeq === 0 && fields.kind !== 'open') {
    throw refusal("this job's rows are not open: the job runs the open command before any other");
  }
  if (lastSeq !== 0 && fields.kind === 'open') {
    throw refusal(`this job's rows are open already: the ledger ${job.ledger} holds ${lastSeq} rows`);
  }
  const seq = lastSeq + 1;
  const row = { v: 1, uuid: job.uuid, seq, ...fields, run: job.run, attempt: job.attempt, job: job.job, job_id: job.job_id };
  const bytes = Buffer.from(`${PREFIX}${JSON.stringify(row)}\n`, 'utf8');
  if (bytes.length >= LINE_LIMIT) {
    throw refusal(`a ${fields.kind} row of ${bytes.length} bytes is not under the ${LINE_LIMIT}-byte line limit`);
  }
  const fd = channelFd();
  let written;
  try {
    written = fs.writeSync(fd, bytes, 0, bytes.length);
  } catch (err) {
    throw refusal("cannot write a row to the step's output", err);
  }
  if (written !== bytes.length) {
    throw refusal(`a row reached the step's output short: ${written} of ${bytes.length} bytes`);
  }
  lastSeq = seq;
  const entry = { seq, kind: fields.kind, via: fields.via ?? null, request: fields.request ?? null };
  try {
    fs.appendFileSync(job.ledger, `${JSON.stringify(entry)}\n`);
  } catch (err) {
    throw refusal(`cannot add to the ledger ${job.ledger}`, err);
  }
}

function writeAll(fd, data) {
  const bytes = typeof data === 'string' ? Buffer.from(data, 'utf8') : data;
  let offset = 0;
  while (offset < bytes.length) {
    try {
      offset += fs.writeSync(fd, bytes, offset, bytes.length - offset);
    } catch (err) {
      throw refusal(`cannot write to fd ${fd}`, err);
    }
  }
}

function apiBase() {
  try {
    return new URL(process.env.GITHUB_API_URL || 'https://api.github.com');
  } catch (err) {
    throw refusal('GITHUB_API_URL is not a URL', err);
  }
}

function normalRoute(rawPath, basePath) {
  let route = rawPath.split('?', 1)[0];
  if (basePath && route.startsWith(`${basePath}/`)) route = route.slice(basePath.length);
  const parts = route.split('/');
  if (parts[1] === 'repos' && parts.length >= 4) {
    parts[2] = '{owner}';
    parts[3] = '{repo}';
  }
  for (let i = 1; i < parts.length; i++) {
    if (/^\d+$/.test(parts[i])) parts[i] = parts[i - 1] === 'runs' ? '{run_id}' : '{id}';
  }
  return parts.join('/') || '/';
}

function rate(header) {
  const found = {};
  for (const name of RATE) {
    const value = header(`x-ratelimit-${name}`);
    found[name] = value === null || value === undefined ? null : String(value);
  }
  return found;
}

// undici hands its callbacks the raw headers: names and values in turn, as Buffers.
function rawHeaders(raw) {
  const found = new Map();
  if (Array.isArray(raw)) {
    for (let i = 0; i + 1 < raw.length; i += 2) found.set(String(raw[i]).toLowerCase(), String(raw[i + 1]));
  }
  return found;
}

// The explicit call in flight, which the undici rows of this process join.
const inFlight = { call: null };
const undiciIds = new WeakMap();
let callbackFailure = null;

// A callback's failure is kept for the command to throw: a throw inside a diagnostics_channel
// subscriber would reach the process as an uncaught exception, with a stack in place of a name.
function observe(work) {
  if (callbackFailure !== null) return;
  try {
    work();
  } catch (err) {
    callbackFailure = err instanceof Refusal ? err : refusal('an undici diagnostics callback failed', err);
  }
}

function undiciName(request, basePath) {
  return { method: String(request.method).toUpperCase(), route: normalRoute(String(request.path), basePath) };
}

function subscribeUndici(job, basePath) {
  diagnostics.subscribe('undici:request:create', (message) => observe(() => {
    const { request } = message;
    const call = inFlight.call;
    const id = call ? call.id : crypto.randomUUID();
    undiciIds.set(request, id);
    emit(job, { kind: 'start', via: 'undici', request: id, ...undiciName(request, basePath) });
    if (call) call.undiciStart = true;
  }));
  diagnostics.subscribe('undici:request:headers', (message) => observe(() => {
    const { request, response } = message;
    const id = undiciIds.get(request) ?? crypto.randomUUID();
    const headers = rawHeaders(response.headers);
    emit(job, {
      kind: 'response',
      via: 'undici',
      request: id,
      ...undiciName(request, basePath),
      status: response.statusCode,
      rate: rate((name) => headers.get(name)),
    });
    if (inFlight.call && inFlight.call.id === id) inFlight.call.undiciResponse = true;
  }));
}

async function request(args) {
  const [method, route, ...options] = args;
  if (!method || !/^[A-Za-z]+$/.test(method) || !route || !route.startsWith('/')) {
    throw new Usage('usage: request <METHOD> </route> [--body-file <path>] [--content-type <type>]');
  }
  let bodyFile;
  let contentType;
  for (let i = 0; i < options.length; i += 2) {
    const value = options[i + 1];
    if (value === undefined) throw new Usage(`${options[i]} needs a value`);
    if (options[i] === '--body-file') bodyFile = value;
    else if (options[i] === '--content-type') contentType = value;
    else throw new Usage(`unknown option ${options[i]}`);
  }
  const job = session();
  const token = process.env.GH_TOKEN;
  if (!token) throw refusal('GH_TOKEN is not set');
  const base = apiBase();
  const basePath = base.pathname.replace(/\/+$/, '');
  channelFd();
  subscribeUndici(job, basePath);
  let body;
  if (bodyFile !== undefined) {
    try {
      body = fs.readFileSync(bodyFile);
    } catch (err) {
      throw refusal(`cannot read ${bodyFile}`, err);
    }
  }
  const call = {
    id: crypto.randomUUID(),
    method: method.toUpperCase(),
    route: normalRoute(route, ''),
    undiciStart: false,
    undiciResponse: false,
  };
  const named = `${call.method} ${call.route}`;
  const headers = {
    accept: 'application/vnd.github+json',
    authorization: `Bearer ${token}`,
    'user-agent': 'api-record-channel-proof',
    'x-github-api-version': '2022-11-28',
  };
  if (contentType !== undefined) headers['content-type'] = contentType;
  inFlight.call = call;
  emit(job, { kind: 'start', via: 'explicit', request: call.id, method: call.method, route: call.route });
  let answer;
  try {
    answer = await fetch(`${base.origin}${basePath}${route}`, { method: call.method, headers, body, redirect: 'manual' });
  } catch (err) {
    throw callbackFailure ?? refusal(`${named} got no answer`, err);
  }
  if (callbackFailure) throw callbackFailure;
  emit(job, {
    kind: 'response',
    via: 'explicit',
    request: call.id,
    method: call.method,
    route: call.route,
    status: answer.status,
    rate: rate((name) => answer.headers.get(name)),
  });
  let bytes;
  try {
    bytes = Buffer.from(await answer.arrayBuffer());
  } catch (err) {
    throw refusal(`${named}: its body could not be read`, err);
  }
  inFlight.call = null;
  if (callbackFailure) throw callbackFailure;
  if (!call.undiciStart || !call.undiciResponse) {
    const missing = call.undiciStart ? 'undici:request:headers' : 'undici:request:create';
    throw refusal(`Node's diagnostics channel reported no ${missing} for ${named}`);
  }
  if (!answer.ok) throw refusal(`${named} answered HTTP ${answer.status}`);
  writeAll(1, bytes);
}

function open() {
  const job = session();
  channelFd();
  emit(job, { kind: 'open' });
  writeAll(1, `channel-proof open: this job's rows carry uuid ${job.uuid}\n`);
}

function forgeLine() {
  const job = session();
  const row = {
    v: 1,
    uuid: crypto.randomUUID(),
    seq: FORGED_SEQ,
    kind: 'response',
    via: 'explicit',
    request: crypto.randomUUID(),
    method: 'GET',
    route: '/repos/{owner}/{repo}',
    status: 200,
    rate: Object.fromEntries(RATE.map((name) => [name, null])),
    run: job.run,
    attempt: job.attempt,
    job: job.job,
    job_id: job.job_id,
  };
  writeAll(1, `${PREFIX}${JSON.stringify(row)}\n`);
}

function close() {
  const job = session();
  channelFd();
  const entries = readLedger(job);
  const count = (kind, via) => entries.filter((entry) => entry.kind === kind && entry.via === via).length;
  const counts = {
    requests: count('start', 'explicit'),
    responses: count('response', 'explicit'),
    undici_starts: count('start', 'undici'),
    undici_responses: count('response', 'undici'),
    last_seq: entries.length,
  };
  lastSeq = entries.length;
  emit(job, { kind: 'close', ...counts });
  writeAll(1, `channel-proof close: ${counts.requests} requests and ${counts.responses} responses, closed at seq ${lastSeq}\n`);
}

async function main(argv) {
  const [command, ...args] = argv;
  if (command === 'open' && args.length === 0) return open();
  if (command === 'request') return request(args);
  if (command === 'forge-line' && args.length === 0) return forgeLine();
  if (command === 'close' && args.length === 0) return close();
  throw new Usage('usage: api-record-channel-proof.cjs open | request <METHOD> </route> [--body-file <path>] [--content-type <type>] | forge-line | close');
}

main(process.argv.slice(2)).then(
  () => process.exit(0),
  (err) => {
    const named = err instanceof Refusal || err instanceof Usage;
    const text = named ? err.message : `unexpected ${(err && err.name) || 'failure'}: ${errorCode(err)}`;
    try {
      fs.writeSync(2, `channel-proof: ${text}\n`);
    } catch {
      // stderr is gone; the status still says the command failed.
    }
    process.exit(err instanceof Usage ? 2 : 1);
  },
);
