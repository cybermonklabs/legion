// The API recorder's hook for Node clients. A step that runs a JavaScript action loads it with
// `NODE_OPTIONS: --require=<this file's path>` in its own env:, so it runs in each node process of
// that step, the action's children included, before the action's own code. For each request the
// process sends to api.github.com or uploads.github.com it writes the rows of recorder.cjs, read
// from Node's diagnostics channels, which are process-wide: every copy of undici (Node's own under
// fetch, and any an action bundles) publishes undici:request:*, and node:http publishes
// http.client.*. It starts from draft cybermonklabs/legion#4950's api-request-ledger.cjs, with rows
// in place of that draft's stderr lines.
//
//   undici:request:create: the start, written synchronously through the recorder's lock, journal
//       and channel (the lock and append are synchronous) before undici queues the request.
//   http.client.request.created: node:http's ClientRequest publishes it at the end of its
//       constructor, before the request can send a byte. If an Expect header already queued the
//       head, its start is written there before Node attaches the socket on the next tick.
//       Otherwise a one-call hook on this request's _send writes the start before Node sends or
//       queues its first bytes. The head is final then, including Authorization set after
//       construction. write, end and flushHeaders all use _send. http.client.request.start comes
//       later, from ClientRequest's _finish, after bytes are handed to a reused keep-alive socket;
//       it writes a start only for a request no earlier hook started
//       (.github/ci-notes/api-record.md#the-node-preload).
//   undici:request:headers, http.client.response.finish: the status, the time the headers came and
//       the five x-ratelimit-* headers, read from the raw header list; no other header is kept but
//       content-encoding, for a GraphQL answer's gzip.
//   undici:request:trailers, the IncomingMessage's 'end': the answer's end, where the response row
//       is written, with the cost of a /graphql answer read from its body in memory (at most
//       4 MiB, then dropped): undici's bodyChunkReceived chunks, or the chunks node:http pushes into
//       the IncomingMessage, never through a 'data' listener, which would change how the client
//       reads its answer.
//   undici:request:error, http.client.request.error, an answer closed before its end, and the
//       process's exit: the response row of each request still open, status null where no headers
//       came, else the status and headers with no cost, so an answer the client never read to its
//       end is not left as a start alone.
//
// It reads a request's Authorization only for the recorder to hash, and a request body only where
// undici holds it as a string or a buffer, for the recorder's GraphQL charge rule; fetch hands
// undici a stream, so a GraphQL query sent through fetch is an unknown charge. It prints nothing of
// its own, and an error of its own becomes a collection_error through the recorder. It does
// nothing where $RUNNER_TEMP/api-record/ready is absent, so an action whose job has no recorder runs
// as without it, and a request to any other host passes unrecorded. Under API_RECORD_TEST=1 a
// host:port that API_RECORD_TEST_HOSTS names (comma-separated) stands in for api.github.com, for
// test/preload.test.cjs's local TLS stand-in.
//
// It loads the recorder that the job's main part copied to $RUNNER_TEMP/api-record, the one that
// wrote the job's context. Node's standard library alone, required as node: modules.
'use strict';

const fs = require('node:fs');
const path = require('node:path');
const diagnostics = require('node:diagnostics_channel');
const local = require('node:module').createRequire(__filename);

const KEPT = new Set(['x-ratelimit-resource', 'x-ratelimit-limit', 'x-ratelimit-remaining', 'x-ratelimit-used', 'x-ratelimit-reset', 'content-encoding']);
const COST_BYTES = 4 * 1024 * 1024;
// A second path to this file in one NODE_OPTIONS would otherwise record each request twice.
const LOADED = Symbol.for('api-record.preload');

// One header of a raw list: names and values in turn (undici 6 and later, node:http's rawHeaders),
// or undici 5's `name: value\r\n` text.
function rawHeader(raw, wanted) {
  if (Array.isArray(raw)) {
    for (let i = 0; i + 1 < raw.length; i += 2) if (String(raw[i]).toLowerCase() === wanted) return String(raw[i + 1]);
  } else if (typeof raw === 'string') {
    for (const line of raw.split('\r\n')) {
      const colon = line.indexOf(':');
      if (colon > 0 && line.slice(0, colon).trim().toLowerCase() === wanted) return line.slice(colon + 1).trim();
    }
  }
  return undefined;
}
function keptHeaders(raw) {
  const kept = {};
  for (const name of KEPT) {
    const value = rawHeader(raw, name);
    if (value !== undefined) kept[name] = value;
  }
  return kept;
}

function install(env) {
  const dir = path.join(env.RUNNER_TEMP, 'api-record');
  const api = local(path.join(dir, 'recorder.cjs'));
  let recorder = null;
  const recorderOf = () => (recorder ??= new api.Recorder({ env, dir }));
  const testHosts = new Set(env.API_RECORD_TEST === '1' ? String(env.API_RECORD_TEST_HOSTS || '').split(',').map(host => host.trim()).filter(Boolean) : []);
  const testHostnames = new Set([...testHosts].map(host => new URL(`https://${host}`).hostname.replace(/^\[|\]$/g, '')));
  const tried = new WeakSet();
  const calls = new WeakMap();
  const open = new Set();

  // Every subscriber runs inside this: a subscriber's throw would reach the action as an uncaught
  // exception.
  function guard(work) {
    try { work(); } catch {
      try { recorderOf().collectionError('client_observation_failed'); } catch { /* No recorder to write to. */ }
    }
  }
  // The URL the recorder takes for a request to `host` (with its port) at `requestPath`, or null
  // for a host that is no API host.
  function apiUrl(host, hostname, requestPath) {
    const target = testHosts.has(host) ? 'api.github.com' : api.isApiHost(hostname) ? hostname : null;
    return target === null ? null : `https://${target}${requestPath}`;
  }
  function begin(url, method, authorization, body) {
    const seq = recorderOf().start({ method: String(method || 'GET'), url, client: 'node', authorization, body });
    if (seq === null) return null;
    const call = { seq, chunks: new URL(url).pathname === '/graphql' ? [] : null, bytes: 0, status: null, headers: null, responseAt: null, responseOffsetNs: null, done: false };
    open.add(call);
    return call;
  }
  function answered(call, status, raw) {
    call.status = status;
    call.headers = keptHeaders(raw);
    call.responseAt = api.timestamp();
    call.responseOffsetNs = recorderOf().offset();
  }
  function collect(call, chunk) {
    if (call.done || call.chunks === null) return;
    call.bytes += chunk.length;
    if (call.bytes > COST_BYTES) call.chunks = null;
    else call.chunks.push(Buffer.from(chunk));
  }
  // The response row, once: with the body for a GraphQL cost at the answer's end (`whole`), with
  // no cost where the answer stopped short, and status null where no headers came.
  function end(call, whole) {
    if (call.done) return;
    call.done = true;
    open.delete(call);
    const body = whole && call.chunks !== null ? Buffer.concat(call.chunks) : undefined;
    call.chunks = null;
    if (call.status === null) recorderOf().error(call.seq);
    else recorderOf().response(call.seq, { status: call.status, headers: call.headers, responseAt: call.responseAt, responseOffsetNs: call.responseOffsetNs, body });
  }

  diagnostics.subscribe('undici:request:create', ({ request }) => guard(() => {
    const origin = new URL(String(request.origin));
    const url = apiUrl(origin.host, origin.hostname, String(request.path));
    if (url === null) return;
    const body = typeof request.body === 'string' || Buffer.isBuffer(request.body) ? request.body : undefined;
    const call = begin(url, request.method, rawHeader(request.headers, 'authorization'), body);
    if (call !== null) calls.set(request, call);
  }));
  diagnostics.subscribe('undici:request:headers', ({ request, response }) => guard(() => {
    const call = calls.get(request);
    if (call !== undefined && !call.done) answered(call, response.statusCode, response.headers);
  }));
  diagnostics.subscribe('undici:request:bodyChunkReceived', ({ request, chunk }) => guard(() => {
    const call = calls.get(request);
    if (call !== undefined) collect(call, chunk);
  }));
  diagnostics.subscribe('undici:request:trailers', ({ request }) => guard(() => {
    const call = calls.get(request);
    if (call !== undefined) end(call, true);
  }));
  diagnostics.subscribe('undici:request:error', ({ request }) => guard(() => {
    const call = calls.get(request);
    if (call !== undefined) end(call, false);
  }));

  // A header the request sends: set by its options or by setHeader, or written into the head the
  // constructor stored from array-form headers, which getHeader does not read.
  function sentHeader(request, name) {
    const value = request.getHeader(name);
    if (value !== undefined) return Array.isArray(value) ? value.join(', ') : String(value);
    return typeof request._header === 'string' ? rawHeader(request._header, name) : undefined;
  }
  function startHttp(request) {
    if (tried.has(request)) return;
    tried.add(request);
    const url = apiUrl(sentHeader(request, 'host') ?? String(request.host), String(request.host), String(request.path));
    if (url === null) return;
    const call = begin(url, request.method, sentHeader(request, 'authorization'), undefined);
    if (call === null) return;
    calls.set(request, call);
    // A request that closes before any answer came was cut; an answer's own end is read below.
    request.once('close', () => guard(() => { if (call.status === null) end(call, false); }));
  }
  // Node 24's _send is the common path of write, end and flushHeaders. It runs after the head is
  // final and before _writeRaw sends or queues bytes. Change this one instance, not the prototype;
  // remove the hook on its first call, preserving Node's receiver, arguments and return value.
  function hookSend(request) {
    const native = request._send;
    Object.defineProperty(request, '_send', { configurable: true, writable: true, value: function (...args) {
      delete request._send;
      guard(() => startHttp(request));
      return Reflect.apply(native, this, args);
    } });
  }
  diagnostics.subscribe('http.client.request.created', ({ request }) => guard(() => {
    const hostname = String(request.host).replace(/^\[|\]$/g, '');
    if (!api.isApiHost(hostname) && !testHostnames.has(hostname)) return;
    // _storeHeader already called _send for Expect: 100-continue, before created was published.
    // Those bytes are buffered until onSocket's next tick, so write the start now.
    if (request._headerSent) startHttp(request);
    else hookSend(request);
  }));
  diagnostics.subscribe('http.client.request.start', ({ request }) => guard(() => startHttp(request)));
  diagnostics.subscribe('http.client.response.finish', ({ request, response }) => guard(() => {
    const call = calls.get(request);
    if (call === undefined || call.done) return;
    answered(call, response.statusCode, response.rawHeaders);
    if (call.chunks !== null) {
      const push = response.push;
      response.push = function pushed(chunk, encoding) {
        if (chunk != null) guard(() => collect(call, chunk));
        return push.call(this, chunk, encoding);
      };
    }
    response.once('end', () => guard(() => end(call, true)));
    response.once('close', () => guard(() => end(call, false)));
  }));
  diagnostics.subscribe('http.client.request.error', ({ request }) => guard(() => {
    const call = calls.get(request);
    if (call !== undefined && call.status === null) end(call, false);
  }));

  process.on('exit', () => { for (const call of [...open]) guard(() => end(call, false)); });
}

if (!process[LOADED]) {
  process[LOADED] = true;
  try {
    const env = process.env;
    if (env.RUNNER_TEMP && fs.existsSync(path.join(env.RUNNER_TEMP, 'api-record', 'ready'))) install(env);
  } catch { /* No recorder to load: the action runs as without the preload. */ }
}
