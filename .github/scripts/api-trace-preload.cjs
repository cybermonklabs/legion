// Independent Node24 diagnostics tracer, loaded with --require beside any recorder preload.
// No recorder code is loaded or shared. No request or response body is accessed.
// With RUNNER_TEMP unset this module does nothing. Every tracer error is caught so it cannot
// throw into the action. The output is $RUNNER_TEMP/api-trace.tsv, mode 0600 on creation.
// TSV matches api-trace-tap.cjs (no header): request_started_at, response_at, kind, host,
// method, path, status, limit, remaining, used, reset, resource, note. UTC times have six
// fractional digits. kind=api|non_api; queries are removed for every host, not just blob hosts.
// One line is appended when response headers arrive; requests still pending at normal process
// exit get an empty response and note=no_final_response. No body/error message reaches TSV.
'use strict';

try {
  if (process.env.RUNNER_TEMP) {
    const fs = require('node:fs');
    const path = require('node:path');
    const dc = require('node:diagnostics_channel');
    const output = path.join(process.env.RUNNER_TEMP, 'api-trace.tsv');
    const pending = new Map();
    const rateNames = ['limit', 'remaining', 'used', 'reset', 'resource'];
    const stamp = () => new Date().toISOString().replace(/(\.\d{3})Z$/, '$1000Z');
    const safe = fn => message => { try { fn(message); } catch {} };
    const cell = value => String(value ?? '').replace(/[^\x20-\x7e]/g,
      char => `%${char.charCodeAt(0).toString(16).padStart(2, '0')}`);
    function start(request, host, method, target) {
      if (pending.has(request)) return;
      const route = /^https?:\/\//i.test(target) ? new URL(target).pathname :
        String(target).split(/[?#]/, 1)[0];
      pending.set(request, [stamp(), '',
        ['api.github.com', 'uploads.github.com'].includes(host.toLowerCase().replace(/:\d+$/, '')) ? 'api' : 'non_api',
        host, method, route]);
    }
    function finish(request, status, rawHeaders, note = '') {
      const row = pending.get(request);
      if (!row) return;
      pending.delete(request);
      const headers = Object.create(null);
      for (let i = 0; i < rawHeaders.length; i += 2) {
        const key = String(rawHeaders[i]).toLowerCase();
        // Only the five rate headers enter the output; never authorization or cookies.
        if (!rateNames.some(name => key === `x-ratelimit-${name}`)) continue;
        const value = String(rawHeaders[i + 1]);
        headers[key] = headers[key] === undefined ? value : `${headers[key]}, ${value}`;
      }
      row[1] = status === '' ? '' : stamp();
      const line = [...row, status,
        ...rateNames.map(name => headers[`x-ratelimit-${name}`] || ''), note].map(cell).join('\t');
      fs.appendFileSync(output, `${line}\n`, { mode: 0o600 });
    }
    dc.subscribe('undici:request:create', safe(({ request }) => {
      start(request, new URL(request.origin).host, request.method, request.path);
    }));
    dc.subscribe('undici:request:headers', safe(({ request, response }) => {
      finish(request, response.statusCode, response.headers);
    }));
    dc.subscribe('http.client.request.start', safe(({ request }) => {
      start(request, String(request.getHeader('host') || request.host || ''), request.method, request.path);
    }));
    dc.subscribe('http.client.response.finish', safe(({ request, response }) => {
      finish(request, response.statusCode, response.rawHeaders);
    }));
    process.once('exit', safe(() => {
      for (const request of pending.keys()) finish(request, '', [], 'no_final_response');
    }));
  }
} catch {}
