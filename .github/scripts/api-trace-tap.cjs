// Independent, head-only HTTP/1 tap; Node standard library only.
// Usage: node api-trace-tap.cjs <listen unix socket> <upstream unix socket> <trace file>
// A bound socket is the readiness signal. SIGTERM/SIGINT stops and flushes pending requests.
// Exit 0: stopped normally; 2: bad argv; 1: listen/trace-write failure. No diagnostics are
// printed. API_TRACE_ECHO=1 also writes each completed TSV line to stderr, without a prefix.
// API_TRACE_ECHO=events echoes everything mode 1 echoes, plus an early head witness: once a
// request head is complete and before it is forwarded, one synchronous stderr line
// `api-trace-start: ` with that request's TSV columns, response_at, status and rate fields
// empty and note request_start plus any head diagnostic. It never enters the trace file, so a
// SIGKILL that loses a held request's terminal line leaves its start line already written.
// TSV (no header), shared with api-trace-preload.cjs:
// request_started_at, response_at, kind, host, method, path, status,
// limit, remaining, used, reset, resource, note. Times are UTC with six fractional digits.
// kind is api, non_api, or unparsed. Empty fields mean unavailable. Queries never appear.
// missing_connection_close marks a first request without Connection: close. One unparsed
// line marks further request bytes on a connection, not an exact count of those requests.
// Content-Length bytes are skipped by count, never inspected. For chunked uploads, bytes
// arriving after the first answer conservatively mark a gap. Response bodies are not read
// by the parser at all: even a body containing HTTP heads cannot create trace records.
'use strict';

const fs = require('node:fs');
const net = require('node:net');

const RATE = ['limit', 'remaining', 'used', 'reset', 'resource'];
const MAX_HEAD = 64 * 1024;
const stamp = () => new Date().toISOString().replace(/(\.\d{3})Z$/, '$1000Z');
const tsv = values => values.map(value => String(value ?? '').replace(/[^\x20-\x7e]/g,
  char => `%${char.charCodeAt(0).toString(16).padStart(2, '0')}`)).join('\t');
function pathname(target) {
  if (/^https?:\/\//i.test(target)) return new URL(target).pathname;
  return target.split(/[?#]/, 1)[0];
}
function headers(lines) {
  const result = Object.create(null);
  for (const line of lines) {
    const colon = line.indexOf(':');
    if (colon < 1) continue;
    const name = line.slice(0, colon).toLowerCase();
    const value = line.slice(colon + 1).trim();
    result[name] = result[name] === undefined ? value : `${result[name]}, ${value}`;
  }
  return result;
}

// Inspect exactly through CRLF CRLF, including across packet boundaries. The callback
// returns true at the final head. In particular no search or decode ever scans body bytes.
class Head {
  constructor(complete, tooLong) {
    this.buffer = Buffer.allocUnsafe(MAX_HEAD);
    this.used = 0;
    this.total = 0;
    this.done = false;
    this.complete = complete;
    this.tooLong = tooLong;
  }
  push(chunk) {
    let offset = 0;
    while (!this.done && offset < chunk.length) {
      if (this.total === MAX_HEAD) {
        this.done = true;
        this.tooLong();
        break;
      }
      this.buffer[this.used++] = chunk[offset++];
      this.total++;
      const n = this.used;
      if (n >= 4 && this.buffer[n - 4] === 13 && this.buffer[n - 3] === 10 &&
          this.buffer[n - 2] === 13 && this.buffer[n - 1] === 10) {
        this.done = this.complete(this.buffer.toString('latin1', 0, n - 4));
        this.used = 0;
      }
    }
    return offset;
  }
}

function main() {
  if (process.argv.length !== 5) { process.exitCode = 2; return; }
  const [listen, upstream, output] = process.argv.slice(2);
  const active = new Set();
  const echo = process.env.API_TRACE_ECHO;
  const write = line => { try { fs.writeSync(2, line); } catch { process.exitCode = 1; } };
  function append(values) {
    const line = `${tsv(values)}\n`;
    try { fs.appendFileSync(output, line, { mode: 0o600 }); }
    catch { process.exitCode = 1; }
    if (echo === '1' || echo === 'events') write(line);
  }
  const server = net.createServer(client => {
    const remote = net.connect(upstream);
    let started = '', answered = '', host = '', method = '', path = '', status = '';
    let rate = Object.create(null), note = '', emitted = false, extra = false;
    let requestDone = false, remainingBody = null, chunked = false;
    const addNote = value => { note = note ? `${note},${value}` : value; };
    const kind = () => !requestDone ? 'unparsed' :
      ['api.github.com', 'uploads.github.com'].includes(host.toLowerCase().replace(/:\d+$/, '')) ? 'api' : 'non_api';
    function emit() {
      if (emitted || !started) return;
      emitted = true;
      append([started, answered, kind(), host, method, path, status,
        ...RATE.map(name => rate[`x-ratelimit-${name}`] || ''), note]);
    }
    function unparsed() {
      if (extra) return;
      extra = true;
      append([stamp(), '', 'unparsed', '', '', '', '', '', '', '', '', '', 'further_request_not_parsed']);
    }
    const request = new Head(text => {
      const [first, ...rest] = text.split('\r\n');
      const match = /^([^ ]+) ([^ ]+) HTTP\/1\.[01]$/.exec(first);
      if (!match) { addNote('invalid_request_head'); return true; }
      const head = headers(rest);
      host = head.host || '';
      method = match[1];
      try { path = pathname(match[2]); } catch { addNote('invalid_request_target'); }
      if (!(head.connection || '').toLowerCase().split(/\s*,\s*/).includes('close')) {
        addNote('missing_connection_close');
      }
      chunked = /\bchunked\b/i.test(head['transfer-encoding'] || '');
      if (!chunked) remainingBody = /^\d+$/.test(head['content-length'] || '0') ?
        Number(head['content-length'] || '0') : null;
      requestDone = true;
      // This 'data' listener precedes pipe()'s, so the line is out before the chunk that
      // completes the head is forwarded.
      if (echo === 'events') {
        write(`api-trace-start: ${tsv([started, '', kind(), host, method, path, '', ...RATE.map(() => ''),
          note ? `request_start,${note}` : 'request_start'])}\n`);
      }
      return true;
    }, () => addNote('request_head_too_long'));
    const response = new Head(text => {
      const [first, ...rest] = text.split('\r\n');
      const match = /^HTTP\/1\.[01] ([0-9]{3})(?: |$)/.exec(first);
      if (!match) { addNote('invalid_response_head'); emit(); return true; }
      if (Number(match[1]) >= 100 && Number(match[1]) < 200) return false;
      answered = stamp();
      status = match[1];
      rate = headers(rest);
      emit();
      return true;
    }, () => { addNote('response_head_too_long'); emit(); });
    client.on('data', chunk => {
      if (!started) started = stamp();
      const offset = request.push(chunk);
      if (!requestDone) return;
      const trailing = chunk.length - offset;
      if (remainingBody !== null) {
        const body = Math.min(remainingBody, trailing);
        remainingBody -= body;
        if (trailing > body) unparsed();
      } else if (chunked && answered && trailing) unparsed();
    });
    remote.on('data', chunk => response.push(chunk));
    const stop = () => {
      if (!emitted) {
        if (!request.done) addNote('incomplete_request_head');
        if (!answered) addNote('no_final_response');
        emit();
      }
      client.destroy();
      remote.destroy();
      active.delete(stop);
    };
    active.add(stop);
    client.on('error', stop);
    remote.on('error', stop);
    client.on('close', stop);
    remote.on('close', stop);
    client.pipe(remote).pipe(client);
  });
  server.on('error', () => { process.exitCode = 1; });
  server.listen(listen);
  const stop = () => {
    server.close();
    for (const close of active) close();
  };
  process.once('SIGTERM', stop);
  process.once('SIGINT', stop);
}
main();
