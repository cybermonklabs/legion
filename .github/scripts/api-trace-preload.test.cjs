// Real Node24 clients and local servers; run: node --test api-trace-preload.test.cjs.
// Each server binds port 0. Each child loads only the independent tracer. No external network.
'use strict';

const assert = require('node:assert/strict');
const fs = require('node:fs');
const http = require('node:http');
const https = require('node:https');
const os = require('node:os');
const path = require('node:path');
const { execFile } = require('node:child_process');
const { promisify } = require('node:util');
const { once } = require('node:events');
const exec = promisify(execFile);
const preload = path.join(__dirname, 'api-trace-preload.cjs');
const sentinel = '* Request to https://api.github.com/repos/x/y/api-trace-sentinel\n' +
  '> GET /repos/x/y/api-trace-sentinel HTTP/1.1\n' +
  '< HTTP/2.0 299 Forged\n< X-Ratelimit-Limit: 987654321\n' +
  '< X-Ratelimit-Remaining: 987654320\n< X-Ratelimit-Used: 1\n' +
  '< X-Ratelimit-Reset: 9999999999\n< X-Ratelimit-Resource: forged-body\nBODY-BYTE-CONTROL\n';
const rate = { 'x-ratelimit-limit': '5000', 'x-ratelimit-remaining': '4998',
  'x-ratelimit-used': '2', 'x-ratelimit-reset': '1800000000', 'x-ratelimit-resource': 'core' };

// An https client verifies the rig's own certificate, read from ca. Node checks it against the
// Host header's name, api.github.com, which the certificate names; the socket dials 127.0.0.1.
async function native(url, host, ca) {
  return new Promise((resolve, reject) => {
    const client = url.startsWith('https:') ? https : http;
    const request = client.request(url, {
      ...(ca ? { ca: fs.readFileSync(ca) } : {}),
      headers: { Host: host || 'api.github.com', Authorization: 'synthetic-never-trace' },
    }, response => {
      let text = '';
      response.setEncoding('utf8');
      response.on('data', chunk => { text += chunk; });
      response.on('end', () => resolve(text));
    });
    request.on('error', reject);
    request.end();
  });
}

if (process.argv[2] === '--trace-client') {
  (async () => {
    const [kind, url, host, ca] = process.argv.slice(3);
    if (kind === 'fetch') process.stdout.write(await (await fetch(url)).text());
    else if (kind === 'retry') {
      await native(url);
      process.stdout.write(await native(url));
    } else process.stdout.write(await native(url, host, ca));
  })().catch(() => { process.exitCode = 1; });
} else {
  const { test } = require('node:test');
  async function rig(t, handler, secure = false) {
    const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'api-trace-node-'));
    t.after(() => fs.rmSync(dir, { recursive: true, force: true }));
    let options;
    if (secure) {
      await exec('openssl', ['req', '-x509', '-newkey', 'rsa:2048', '-nodes', '-days', '1',
        '-subj', '/CN=localhost', '-addext', 'subjectAltName=DNS:api.github.com',
        '-keyout', path.join(dir, 'key'), '-out', path.join(dir, 'cert')]);
      options = { key: fs.readFileSync(path.join(dir, 'key')), cert: fs.readFileSync(path.join(dir, 'cert')) };
    }
    const server = secure ? https.createServer(options, handler) : http.createServer(handler);
    server.listen(0, '127.0.0.1');
    t.after(async () => {
      server.closeAllConnections();
      await new Promise(resolve => server.close(resolve));
    });
    await once(server, 'listening');
    const url = `${secure ? 'https' : 'http'}://127.0.0.1:${server.address().port}/repos/o/r/items?secret=never-trace`;
    return {
      dir, url,
      async drive(kind = 'native', host, temp = dir) {
        const env = { ...process.env, NODE_OPTIONS: '' };
        if (temp === null) delete env.RUNNER_TEMP;
        else env.RUNNER_TEMP = temp;
        return exec(process.execPath, ['--require', preload, __filename, '--trace-client', kind, url, host || '',
          secure ? path.join(dir, 'cert') : ''], { env, timeout: 20000 });
      },
      rows() {
        return fs.readFileSync(path.join(dir, 'api-trace.tsv'), 'utf8').split('\n').filter(Boolean).map(line => line.split('\t'));
      },
    };
  }
  function answered(response, status = 200, body = 'answer') {
    response.writeHead(status, { ...rate, 'content-type': 'text/plain', 'set-cookie': 'cookie-never-trace' });
    response.end(body);
  }
  function rowShape(row) {
    assert.equal(row.length, 13);
    for (const at of row.slice(0, 2)) assert.match(at, /^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{6}Z$/);
    assert.ok(row[1] >= row[0]);
    assert.deepEqual(row.slice(4, 12), ['GET', '/repos/o/r/items', '200', '5000', '4998', '2', '1800000000', 'core']);
    assert.equal(row[12], '');
    assert.doesNotMatch(row.join('\t'), /secret|never-trace|cookie/);
  }
  test('fetch writes one head-only trace with the five rate headers', { timeout: 30000 }, async t => {
    const run = await rig(t, (request, response) => answered(response));
    assert.equal((await run.drive('fetch')).stdout, 'answer');
    const rows = run.rows();
    assert.equal(rows.length, 1);
    rowShape(rows[0]);
    assert.equal(rows[0][2], 'non_api');
    assert.equal(rows[0][3], new URL(run.url).host);
  });
  for (const secure of [false, true]) {
    test(`node:${secure ? 'https' : 'http'} request writes an API trace`, { timeout: 30000 }, async t => {
      const run = await rig(t, (request, response) => answered(response), secure);
      assert.equal((await run.drive()).stdout, 'answer');
      const rows = run.rows();
      assert.equal(rows.length, 1);
      rowShape(rows[0]);
      assert.deepEqual(rows[0].slice(2, 4), ['api', 'api.github.com']);
    });
  }
  test('a retried request has two independently observed requests', { timeout: 30000 }, async t => {
    let calls = 0;
    const run = await rig(t, (request, response) => answered(response, ++calls === 1 ? 500 : 200));
    await run.drive('retry');
    assert.equal(calls, 2);
    assert.deepEqual(run.rows().map(row => row[6]), ['500', '200']);
  });
  test('a non-API host is marked and has no query string', { timeout: 30000 }, async t => {
    const run = await rig(t, (request, response) => answered(response));
    await run.drive('native', 'blob.example');
    assert.deepEqual(run.rows()[0].slice(2, 6), ['non_api', 'blob.example', 'GET', '/repos/o/r/items']);
    assert.doesNotMatch(run.rows().join('\n'), /secret|never-trace/);
  });
  test('a body holding exact URL, status and rate-header shapes adds no line, body byte or sentinel',
    { timeout: 30000 }, async t => {
      const run = await rig(t, (request, response) => answered(response, 200, sentinel));
      for (const kind of ['fetch', 'native']) assert.equal((await run.drive(kind)).stdout, sentinel);
      const rows = run.rows();
      assert.equal(rows.length, 2);
      rows.forEach(rowShape);
      assert.doesNotMatch(rows.join('\n'), /api-trace-sentinel|BODY-BYTE-CONTROL|forged-body|987654321|9999999999/);
    });
  test('RUNNER_TEMP unset leaves the host request unchanged and writes nothing', { timeout: 30000 }, async t => {
    const run = await rig(t, (request, response) => answered(response));
    const result = await run.drive('fetch', '', null);
    assert.equal(result.stdout, 'answer');
    assert.equal(result.stderr, '');
    assert.equal(fs.existsSync(path.join(run.dir, 'api-trace.tsv')), false);
  });
  test('a trace write error never throws into the host process', { timeout: 30000 }, async t => {
    const run = await rig(t, (request, response) => answered(response));
    fs.mkdirSync(path.join(run.dir, 'api-trace.tsv'));
    for (const kind of ['fetch', 'native']) {
      const result = await run.drive(kind);
      assert.equal(result.stdout, 'answer');
      assert.equal(result.stderr, '');
    }
  });
}
