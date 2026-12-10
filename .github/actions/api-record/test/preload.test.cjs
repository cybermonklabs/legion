// The Node preload's checks. Each test opens a job as the action's main part does, then starts a
// child node process with NODE_OPTIONS=--require=<preload.cjs>, which sends its requests to a local
// TLS stand-in that API_RECORD_TEST=1 and API_RECORD_TEST_HOSTS=127.0.0.1:<port> name as an API
// host, and reads the rows those requests made. The diagnostics messages the preload reads are
// Node's own, from the node running the test (node24 in CI): undici's create, headers, body
// chunks, trailers and error, and node:http's created, start, finish and error. The stand-in's certificate
// is made by openssl for each run and trusted by the children through NODE_EXTRA_CA_CERTS. No
// child walks up to a real Runner.Worker: API_RECORD_TEST=1 holds the recorder's channel to the
// pid API_RECORD_TEST_CHANNEL_PID names, or to none.
// Run: node --test '.github/actions/api-record/test/*.test.cjs'
'use strict';

const assert = require('node:assert/strict');
const { test, before, after } = require('node:test');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const https = require('node:https');
const net = require('node:net');
const zlib = require('node:zlib');
const { spawn, spawnSync } = require('node:child_process');
const { once } = require('node:events');
const { setTimeout: sleep } = require('node:timers/promises');
const local = require('node:module').createRequire(__filename);
const api = local('../recorder.cjs');
const { drainedChannel, testChannel, outputRows } = local('./channel.cjs');
const root = path.resolve(__dirname, '..');
const preload = path.join(root, 'preload.cjs');
const witness = path.join(__dirname, 'socket-write-witness.cjs');

const TOKEN = 'synthetic-credential-must-not-escape';
const REQUEST = 'request-body-must-not-escape';
const ANSWER = 'answer-body-must-not-escape';
const RATE = { 'x-ratelimit-resource': 'core', 'x-ratelimit-limit': '5000', 'x-ratelimit-remaining': '4321', 'x-ratelimit-used': '679', 'x-ratelimit-reset': '1800000000' };
const RATE_ROW = ['core', '5000', '4321', '679', '1800000000'];
const TIME = /^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{6}Z$/;

const tls = {};
before(() => {
  tls.dir = fs.mkdtempSync(path.join(process.env.TMPDIR || os.tmpdir(), 'api-record-preload-tls-'));
  tls.certFile = path.join(tls.dir, 'cert.pem');
  const keyFile = path.join(tls.dir, 'key.pem');
  const made = spawnSync('openssl', ['req', '-x509', '-newkey', 'ec', '-pkeyopt', 'ec_paramgen_curve:prime256v1', '-nodes', '-days', '1',
    '-subj', '/CN=127.0.0.1', '-addext', 'subjectAltName=IP:127.0.0.1', '-keyout', keyFile, '-out', tls.certFile], { encoding: 'utf8' });
  assert.equal(made.status, 0, `openssl made no certificate for the stand-in: ${made.error ?? made.stderr}`);
  tls.key = fs.readFileSync(keyFile);
  tls.cert = fs.readFileSync(tls.certFile);
});
after(() => { if (tls.dir) fs.rmSync(tls.dir, { recursive: true, force: true }); });

// A job opened as the action's main part opens it, with TOKEN as its credential and a drained
// channel unless extra names another. runner, where given, is the runner context openJob takes in
// place of /proc: an origin O gives the job an anchor.
function rig(t, extra = {}, runner = undefined) {
  const temp = fs.mkdtempSync(path.join(process.env.TMPDIR || os.tmpdir(), 'api-record-preload-'));
  t.after(() => fs.rmSync(temp, { recursive: true, force: true }));
  const channel = 'API_RECORD_TEST_CHANNEL_PID' in extra ? {} : { API_RECORD_TEST_CHANNEL_PID: drainedChannel(t) };
  const env = { ...process.env, API_RECORD_TEST: '1', RUNNER_TEMP: temp, ...channel,
    GITHUB_REPOSITORY: 'example/project', GITHUB_REPOSITORY_ID: '42', GITHUB_WORKFLOW_REF: 'example/project/.github/workflows/caller.yaml@refs/heads/main',
    GITHUB_WORKFLOW_SHA: '0123456789abcdef', GITHUB_EVENT_NAME: 'pull_request', GITHUB_RUN_ID: '123', GITHUB_RUN_ATTEMPT: '1', GITHUB_JOB: 'build',
    RUNNER_NAME: 'test-runner', GITHUB_ACTION: 'sending-step', INPUT_MATRIX: 'null', 'INPUT_JOB-WORKFLOW': '.github/workflows/caller.yaml',
    'INPUT_GITHUB-TOKEN': TOKEN, ...extra };
  const recorder = api.openJob({ env, sourceDir: root, runner });
  return { temp, env, recorder, dir: path.join(temp, 'api-record') };
}

// The local TLS stand-in for api.github.com. Its port is what the children's
// API_RECORD_TEST_HOSTS names. `events` are further listeners of its server.
async function standIn(t, handler, events = {}) {
  const server = https.createServer({ key: tls.key, cert: tls.cert }, handler);
  for (const [name, listener] of Object.entries(events)) server.on(name, listener);
  server.listen(0, '127.0.0.1'); await once(server, 'listening');
  t.after(() => { server.closeAllConnections(); server.close(); });
  return server.address().port;
}
function answer(req, res, status, body, headers = {}) {
  req.resume();
  req.on('end', () => { res.writeHead(status, { 'content-type': 'application/json', ...RATE, ...headers }); res.end(body); });
}

// A child node process with the preload, running `fn(base, token, requestSentinel, ...args)`, where
// base is the stand-in's origin.
function spawnChild(x, port, fn, { env = {}, args = [], stdin = 'ignore' } = {}) {
  const childEnv = { ...x.env, NODE_OPTIONS: `--require=${preload}`, NODE_EXTRA_CA_CERTS: tls.certFile, API_RECORD_TEST_HOSTS: `127.0.0.1:${port}`, ...env };
  for (const name of ['HTTP_PROXY', 'HTTPS_PROXY', 'http_proxy', 'https_proxy', 'NODE_USE_ENV_PROXY', ...Object.keys(env).filter(key => env[key] === undefined)]) delete childEnv[name];
  const call = [`https://127.0.0.1:${port}`, TOKEN, REQUEST, ...args].map(value => JSON.stringify(value)).join(', ');
  const script = `(${fn})(${call}).then(() => {}, err => { process.stderr.write(String(err && err.stack || err)); process.exit(1); });`;
  return spawn(process.execPath, ['-e', script], { env: childEnv, stdio: [stdin, 'pipe', 'pipe'] });
}
// Such a child run to its end: its exit code and every byte of its stdout and stderr.
async function child(x, port, fn, options) {
  const proc = spawnChild(x, port, fn, options);
  let stdout = '', stderr = '';
  proc.stdout.on('data', b => { stdout += b; }); proc.stderr.on('data', b => { stderr += b; });
  const [code] = await once(proc, 'close');
  return { code, stdout, stderr };
}


function printed(x) { try { return fs.readFileSync(path.join(x.dir, 'printed.txt'), 'utf8').split('\n').filter(Boolean); } catch { return []; } }
// Every file the recorder keeps for the job, its own copied sources aside.
function stored(x) {
  let text = '';
  for (const entry of fs.readdirSync(x.dir, { withFileTypes: true, recursive: true })) {
    if (entry.isFile() && !entry.name.endsWith('.cjs')) text += fs.readFileSync(path.join(entry.parentPath, entry.name), 'utf8');
  }
  return text;
}
function noSentinels(text) { for (const value of [TOKEN, REQUEST, ANSWER]) assert.equal(text.includes(value), false, 'a credential or body escaped'); }
function requests(x) { return x.recorder.rows().filter(row => row.kind === 'request_start' || row.kind === 'response'); }
function assertAnswered(row, status) {
  assert.equal(row.kind, 'response'); assert.equal(row.status, status); assert.match(row.response_at, TIME);
  assert.deepEqual([row.rate_resource, row.rate_limit, row.rate_remaining, row.rate_used, row.rate_reset], RATE_ROW);
}

test('fetch and node:https are each recorded', { timeout: 30000 }, async t => {
  const sink = await testChannel(t);
  const x = rig(t, { API_RECORD_TEST_CHANNEL_PID: String(sink.pid) });
  const arrivals = [];
  const body = JSON.stringify({ sentinel: ANSWER });
  const port = await standIn(t, (req, res) => {
    // What the journal and the channel held when the request reached the stand-in.
    arrivals.push({ starts: x.recorder.rows().filter(row => row.kind === 'request_start').map(row => row.observation_id), printed: printed(x) });
    answer(req, res, 200, body, { 'x-unrelated': TOKEN });
  });
  // The step form of actions/attest: the preload beside the option its composite sets.
  const run = await child(x, port, async (base, token) => {
    process.stdout.write(`max-http-header-size ${require('node:http').maxHeaderSize}\n`);
    const fetched = await fetch(`${base}/repos/example/project/actions/runs/17/jobs?per_page=100&filter=${token}`, { headers: { authorization: `Bearer ${token}` } });
    process.stdout.write(`fetch ${fetched.status} ${(await fetched.text()).length}\n`);
    const got = await new Promise((resolve, reject) => require('node:https').get(`${base}/repos/example/project/pulls/5`, { headers: { authorization: `token ${token}` } }, res => {
      let length = 0; res.on('data', chunk => { length += chunk.length; }); res.on('end', () => resolve(`${res.statusCode} ${length}`));
    }).on('error', reject));
    process.stdout.write(`https ${got}\n`);
  }, { env: { NODE_OPTIONS: `--max-http-header-size=32768 --require=${preload}` } });
  assert.equal(run.code, 0, run.stderr); assert.equal(run.stderr, ''); assert.equal(run.stdout, `max-http-header-size 32768\nfetch 200 ${body.length}\nhttps 200 ${body.length}\n`);
  const id = n => `${x.recorder.context.job_instance_id}/${n}/start`;
  const runs = '/repos/{owner}/{repo}/actions/runs/{run_id}/jobs', pull = '/repos/{owner}/{repo}/pulls/{pull_number}';
  const rows = x.recorder.rows();
  assert.deepEqual(rows.map(row => [row.kind, row.request_seq, row.route]), [['job_open', null, null], ['request_start', '1', runs], ['response', '1', runs], ['request_start', '2', pull], ['response', '2', pull]]);
  for (const row of rows.slice(1)) {
    assert.deepEqual([row.method, row.api_host, row.client, row.step_key, row.budget_owner_kind, row.budget_owner_id, row.content_creation], ['GET', 'api.github.com', 'node', 'sending-step', 'actions_repository', '42', false]);
    assert.match(row.request_started_at, TIME);
  }
  for (const row of [rows[2], rows[4]]) { assertAnswered(row, '200'); assert.deepEqual([row.charge_class, row.charge_upper_bound], ['unknown', '1']); }
  // Each start was in the journal and through the channel before its request reached the stand-in.
  assert.equal(arrivals.length, 2);
  arrivals.forEach((arrival, i) => { assert.ok(arrival.starts.includes(id(i + 1)), `start ${i + 1} not in the journal`); assert.ok(arrival.printed.includes(id(i + 1)), `start ${i + 1} not through the channel`); });
  while (outputRows(sink.text()).length < rows.length) await once(sink.stdout, 'data');
  assert.deepEqual(outputRows(sink.text()), rows);
  noSentinels(run.stdout + run.stderr + stored(x) + sink.text());
});

// The test holds the recorder's lock, as a writer of another process holds it, while the child
// sends a request on the connection its previous request left open. The child's start waits for
// the lock, and no byte of that request may leave before it is written. The in-process socket
// write witness reads the journal before forwarding the first bytes of each request. A TCP relay
// also sees each write independently of the HTTP parser, and the stand-in reads the journal
// as each request arrives. write() and flushHeaders() send the node:https heads before end(),
// whose later request.start event could otherwise hide a start made after the first write.
test('a request on a reused keep-alive connection is started before its bytes leave: node:https, with a header set after construction, and fetch', { timeout: 60000 }, async t => {
  const x = rig(t);
  const witnessed = path.join(x.temp, 'socket-writes.jsonl');
  const now = () => performance.now();
  const arrivals = [];
  const serverPort = await standIn(t, (req, res) => {
    arrivals.push({ path: req.url, socket: req.socket, at: now(), starts: x.recorder.rows().filter(row => row.kind === 'request_start').map(row => row.request_seq) });
    answer(req, res, 200, '{}');
  });
  const writes = []; const relayed = new Set(); let connections = 0;
  const relay = net.createServer(downstream => {
    const connection = ++connections;
    const upstream = net.connect(serverPort, '127.0.0.1');
    for (const socket of [downstream, upstream]) { relayed.add(socket); socket.on('error', () => {}); socket.on('close', () => { downstream.destroy(); upstream.destroy(); }); }
    downstream.on('data', chunk => { writes.push({ connection, at: now() }); upstream.write(chunk); });
    upstream.pipe(downstream);
  });
  relay.listen(0, '127.0.0.1'); await once(relay, 'listening');
  t.after(() => { for (const socket of relayed) socket.destroy(); relay.close(); });
  const proc = spawnChild(x, relay.address().port, async (base, token) => {
    const https = require('node:https');
    const lines = require('node:readline').createInterface({ input: process.stdin });
    const go = () => new Promise(resolve => lines.once('line', resolve));
    const say = text => process.stdout.write(`${text}\n`);
    // Each answer's end is read, and its response row written, before the child says so.
    const settle = () => new Promise(resolve => setImmediate(resolve));
    const agent = new https.Agent({ keepAlive: true, maxSockets: 1 });
    const viaHttps = (path, reused) => new Promise((resolve, reject) => {
      const request = https.request(`${base}${path}`, { agent, headers: reused ? {} : { authorization: `token ${token}` } }, res => { res.resume(); res.on('end', resolve); });
      request.on('error', reject);
      if (reused) {
        // A header a caller sets after construction and before the request is sent.
        request.setHeader('authorization', `token ${token}`);
        if (request.flushHeaders() !== undefined) throw new Error('flushHeaders changed its return value');
      } else if (typeof request.write('') !== 'boolean') throw new Error('write changed its return value');
      if (request.end() !== request) throw new Error('end changed its return value');
    });
    const viaFetch = async path => { const answered = await fetch(`${base}${path}`, { headers: { authorization: `Bearer ${token}` } }); await answered.arrayBuffer(); };
    for (const [name, send] of [['https', viaHttps], ['fetch', viaFetch]]) {
      await send('/repos/example/project/actions/runs/1'); await settle();
      say(`warm ${name}`);
      await go();
      say(`sending ${name}`);
      await send('/repos/example/project/actions/runs/2', true); await settle();
      say(`done ${name}`);
    }
    agent.destroy(); lines.close();
  }, { stdin: 'pipe', env: { NODE_OPTIONS: `--require=${preload} --require=${witness}`, API_RECORD_TEST_WITNESS: witnessed } });
  let stdout = '', stderr = '';
  proc.stdout.on('data', b => { stdout += b; }); proc.stderr.on('data', b => { stderr += b; });
  const closed = once(proc, 'close');
  t.after(() => proc.kill());
  async function seen(text) {
    while (!stdout.split('\n').includes(text)) {
      const ended = await Promise.race([once(proc.stdout, 'data').then(() => false), closed.then(() => true)]);
      if (ended && !stdout.split('\n').includes(text)) assert.fail(`the child ended before it said "${text}": ${stderr}`);
    }
  }
  const lock = path.join(x.dir, 'sequence.lock');
  const holds = {};
  for (const name of ['https', 'fetch']) {
    await seen(`warm ${name}`);
    fs.writeFileSync(lock, JSON.stringify({ pid: process.pid, token: 'held-by-the-test' }), { flag: 'wx', mode: 0o600 });
    const held = now();
    proc.stdin.write('go\n');
    await seen(`sending ${name}`);
    await sleep(1000);
    const released = now();
    fs.unlinkSync(lock);
    holds[name] = { held, released };
    await seen(`done ${name}`);
  }
  proc.stdin.end();
  const [code] = await closed;
  assert.equal(code, 0, stderr); assert.equal(stderr, '');
  assert.equal(stdout, 'warm https\nsending https\ndone https\nwarm fetch\nsending fetch\ndone fetch\n');
  const runs = n => `/repos/example/project/actions/runs/${n}`;
  assert.deepEqual(fs.readFileSync(witnessed, 'utf8').split('\n').filter(Boolean).map(text => JSON.parse(text)), [
    { request: 1, method: 'GET', path: runs(1), starts: 1 }, { request: 2, method: 'GET', path: runs(2), starts: 2 },
    { request: 3, method: 'GET', path: runs(1), starts: 3 }, { request: 4, method: 'GET', path: runs(2), starts: 4 }]);
  // Each client's second request went on the connection of its first.
  assert.deepEqual(arrivals.map(a => a.path), ['/repos/example/project/actions/runs/1', '/repos/example/project/actions/runs/2', '/repos/example/project/actions/runs/1', '/repos/example/project/actions/runs/2']);
  assert.equal(arrivals[0].socket, arrivals[1].socket); assert.equal(arrivals[2].socket, arrivals[3].socket); assert.notEqual(arrivals[1].socket, arrivals[2].socket);
  assert.equal(connections, 2);
  for (const [name, arrival, seq] of [['https', arrivals[1], '2'], ['fetch', arrivals[3], '4']]) {
    const { held, released } = holds[name];
    assert.deepEqual(writes.filter(w => w.at > held && w.at < released), [], `${name}: the client wrote to its socket while its start waited for the lock`);
    assert.ok(writes.some(w => w.at > released), `${name}: no write after the lock was released`);
    assert.ok(arrival.at > released, `${name}: the request arrived while its start waited for the lock`);
    assert.ok(arrival.starts.includes(seq), `${name}: the request arrived before its start was written`);
  }
  const rows = requests(x);
  assert.deepEqual(rows.map(row => [row.kind, row.request_seq, row.status]), [
    ['request_start', '1', null], ['response', '1', '200'], ['request_start', '2', null], ['response', '2', '200'],
    ['request_start', '3', null], ['response', '3', '200'], ['request_start', '4', null], ['response', '4', '200']]);
  // The header set after construction is the credential hashed.
  for (const row of rows) assert.deepEqual([row.route, row.budget_owner_kind, row.budget_owner_id], ['/repos/{owner}/{repo}/actions/runs/{run_id}', 'actions_repository', '42']);
  noSentinels(stdout + stderr + stored(x));
});

test('a node:https head the constructor stores, from an Expect header or array-form headers, is started before it leaves, with its Authorization', { timeout: 30000 }, async t => {
  const x = rig(t);
  const arrivals = [];
  // A request that sends Expect: 100-continue reaches the server's checkContinue with its head
  // alone: its body waits for the 100 Continue.
  const port = await standIn(t, (req, res) => answer(req, res, 200, '{}'), {
    checkContinue: (req, res) => {
      arrivals.push(x.recorder.rows().filter(row => row.kind === 'request_start').map(row => row.request_seq));
      res.writeContinue(); answer(req, res, 200, '{}');
    },
  });
  const run = await child(x, port, async (base, token) => {
    const https = require('node:https');
    const send = headers => new Promise((resolve, reject) => {
      const request = https.request(`${base}/markdown`, { method: 'POST', headers }, res => { res.resume(); res.on('end', () => resolve(res.statusCode)); });
      request.on('error', reject);
      // The constructor queued the head to leave once the socket is attached, before any write or end.
      request.on('continue', () => request.end('{}'));
    });
    const statuses = [
      await send({ authorization: `token ${token}`, expect: '100-continue', 'content-type': 'application/json' }),
      await send(['Host', new URL(base).host, 'Authorization', `token ${token}`, 'Expect', '100-continue', 'Content-Type', 'application/json']),
    ];
    process.stdout.write(`${statuses.join(' ')}\n`);
  });
  assert.equal(run.code, 0, run.stderr); assert.equal(run.stderr, ''); assert.equal(run.stdout, '200 200\n');
  assert.deepEqual(arrivals, [['1'], ['1', '2']]);
  const rows = requests(x);
  assert.deepEqual(rows.map(row => [row.kind, row.request_seq, row.method, row.route, row.status]), [
    ['request_start', '1', 'POST', '/markdown', null], ['response', '1', 'POST', '/markdown', '200'],
    ['request_start', '2', 'POST', '/markdown', null], ['response', '2', 'POST', '/markdown', '200']]);
  for (const row of rows) assert.deepEqual([row.budget_owner_kind, row.budget_owner_id, row.content_creation], ['actions_repository', '42', null]);
  noSentinels(run.stdout + run.stderr + stored(x));
});

test('a retried request is two requests', { timeout: 30000 }, async t => {
  const x = rig(t);
  let served = 0;
  const port = await standIn(t, (req, res) => answer(req, res, ++served === 1 ? 502 : 200, '{}'));
  const run = await child(x, port, async (base, token) => {
    // A client's retry of a 5xx answer: the same request, sent again.
    const statuses = [];
    for (let attempt = 1; attempt <= 3; attempt++) {
      const response = await fetch(`${base}/repos/example/project/actions/runs/17`, { headers: { authorization: `Bearer ${token}` } });
      await response.arrayBuffer(); statuses.push(response.status);
      if (response.status < 500) break;
    }
    process.stdout.write(`${statuses.join(' ')}\n`);
  });
  assert.equal(run.code, 0, run.stderr); assert.equal(run.stderr, ''); assert.equal(run.stdout, '502 200\n');
  const rows = requests(x);
  assert.deepEqual(rows.map(row => [row.kind, row.request_seq, row.status]), [['request_start', '1', null], ['response', '1', '502'], ['request_start', '2', null], ['response', '2', '200']]);
  assert.equal(new Set(rows.map(row => row.observation_id)).size, 4);
  for (const row of rows) assert.equal(row.route, '/repos/{owner}/{repo}/actions/runs/{run_id}');
  assertAnswered(rows[1], '502'); assertAnswered(rows[3], '200');
});

test('a GraphQL query with no connection argument is charged at most 1 where undici creates it with a string or a buffer body, and is unknown through fetch', { timeout: 30000 }, async t => {
  const x = rig(t);
  const port = await standIn(t, (req, res) => answer(req, res, 200, JSON.stringify({ data: { repository: { id: 'R_1' } } }), { 'x-ratelimit-resource': 'graphql' }));
  const run = await child(x, port, async (base, token) => {
    const query = '{ repository(owner: "example", name: "project") { id } }';
    const connected = '{ repository(owner: "example", name: "project") { issues(first: 10) { nodes { id } } } }';
    const headers = { authorization: `bearer ${token}`, 'content-type': 'application/json' };
    // fetch hands undici the body as a stream.
    const fetched = await fetch(`${base}/graphql`, { method: 'POST', headers, body: JSON.stringify({ query }) });
    await fetched.text();
    // undici's own request takes a string or a buffer: the global dispatcher Node's fetch uses.
    const undici = globalThis[Symbol.for('undici.globalDispatcher.1')];
    for (const body of [JSON.stringify({ query }), Buffer.from(JSON.stringify({ query })), JSON.stringify({ query: connected })]) {
      const answered = await undici.request({ origin: base, path: '/graphql', method: 'POST', headers, body });
      await answered.body.text();
    }
    process.stdout.write('sent\n');
  });
  assert.equal(run.code, 0, run.stderr); assert.equal(run.stderr, ''); assert.equal(run.stdout, 'sent\n');
  const responses = requests(x).filter(row => row.kind === 'response');
  assert.deepEqual(responses.map(row => [row.route, row.status, row.graphql_cost, row.charged_units, row.charge_class, row.charge_upper_bound]), [
    ['/graphql', '200', null, null, 'unknown', null], ['/graphql', '200', null, null, 'charged_graphql', '1'],
    ['/graphql', '200', null, null, 'charged_graphql', '1'], ['/graphql', '200', null, null, 'unknown', null]]);
  for (const row of responses) assert.equal(row.rate_resource, 'graphql');
  assert.match(responses[1].charge_basis, /docs\.github\.com.*graphql/); assert.equal(responses[0].charge_basis, null);
});

test("a GraphQL answer's cost is read at the answer's end through fetch and node:https, and its body is not kept", { timeout: 30000 }, async t => {
  const x = rig(t);
  const body = zlib.gzipSync(JSON.stringify({ data: { rateLimit: { cost: 2 }, viewer: { login: 'example' } }, sentinel: ANSWER }));
  const port = await standIn(t, (req, res) => answer(req, res, 200, body, { 'content-encoding': 'gzip', 'x-ratelimit-resource': 'graphql' }));
  const run = await child(x, port, async (base, token, sentinel) => {
    const text = JSON.stringify({ query: '{ rateLimit { cost } viewer { login } }', variables: { note: sentinel } });
    const headers = { authorization: `bearer ${token}`, 'content-type': 'application/json' };
    const fetched = await (await fetch(`${base}/graphql`, { method: 'POST', headers, body: text })).json();
    const raw = await new Promise((resolve, reject) => {
      const request = require('node:https').request(`${base}/graphql`, { method: 'POST', headers }, res => {
        const chunks = []; res.on('data', chunk => chunks.push(chunk)); res.on('end', () => resolve(Buffer.concat(chunks)));
      });
      request.on('error', reject); request.end(text);
    });
    process.stdout.write(`${fetched.data.rateLimit.cost} ${JSON.parse(require('node:zlib').gunzipSync(raw)).data.rateLimit.cost}\n`);
  });
  assert.equal(run.code, 0, run.stderr); assert.equal(run.stderr, ''); assert.equal(run.stdout, '2 2\n');
  const responses = requests(x).filter(row => row.kind === 'response');
  assert.deepEqual(responses.map(row => [row.request_seq, row.graphql_cost, row.charged_units, row.charge_class]), [['1', '2', '2', 'charged_graphql'], ['2', '2', '2', 'charged_graphql']]);
  noSentinels(run.stdout + run.stderr + stored(x));
});

test('a request to a host that is no API host records nothing', { timeout: 30000 }, async t => {
  const x = rig(t);
  const served = [];
  const handler = (req, res) => { served.push(req.socket.localPort); answer(req, res, 200, '{}'); };
  const named = await standIn(t, handler), other = await standIn(t, handler);
  const run = await child(x, named, async (base, token, sentinel, elsewhere) => {
    const headers = { authorization: `Bearer ${token}` };
    const fetched = await fetch(`${elsewhere}/repos/example/project`, { headers }); await fetched.text();
    const got = await new Promise((resolve, reject) => require('node:https').get(`${elsewhere}/repos/example/project`, { headers }, res => { res.resume(); res.on('end', () => resolve(res.statusCode)); }).on('error', reject));
    // The same process records the host API_RECORD_TEST_HOSTS names.
    const recorded = await fetch(`${base}/rate_limit`, { headers }); await recorded.text();
    process.stdout.write(`${fetched.status} ${got} ${recorded.status}\n`);
  }, { args: [`https://127.0.0.1:${other}`] });
  assert.equal(run.code, 0, run.stderr); assert.equal(run.stderr, ''); assert.equal(run.stdout, '200 200 200\n');
  assert.deepEqual(served, [other, other, named]);
  assert.deepEqual(requests(x).map(row => [row.kind, row.request_seq, row.route]), [['request_start', '1', '/rate_limit'], ['response', '1', '/rate_limit']]);
  assert.deepEqual(fs.readdirSync(path.join(x.dir, 'requests')), ['1.json']);
});

test('a transport failure under fetch and node:https writes a response row with status null', { timeout: 30000 }, async t => {
  const x = rig(t);
  const port = await standIn(t, req => req.socket.destroy());
  const run = await child(x, port, async (base, token) => {
    const url = `${base}/repos/example/project/actions/runs/17/jobs`;
    const fetched = await fetch(url, { headers: { authorization: `Bearer ${token}` } }).then(() => 'answered', () => 'failed');
    const got = await new Promise(resolve => require('node:https').get(url, { headers: { authorization: `token ${token}` } }, () => resolve('answered')).on('error', () => resolve('failed')));
    process.stdout.write(`${fetched} ${got}\n`);
  });
  assert.equal(run.code, 0, run.stderr); assert.equal(run.stderr, ''); assert.equal(run.stdout, 'failed failed\n');
  const rows = requests(x);
  assert.deepEqual(rows.map(row => [row.kind, row.request_seq, row.status, row.response_at, row.response_offset_ns]), [
    ['request_start', '1', null, null, null], ['response', '1', null, null, null], ['request_start', '2', null, null, null], ['response', '2', null, null, null]]);
});

test('an answer the client never reads to its end gets its response row when the process exits', { timeout: 30000 }, async t => {
  const x = rig(t);
  const port = await standIn(t, (req, res) => answer(req, res, 200, Buffer.alloc(4 * 1024 * 1024, 120)));
  const run = await child(x, port, async (base, token) => {
    const url = `${base}/repos/example/project/actions/artifacts/9/zip`;
    const fetched = await fetch(url, { headers: { authorization: `Bearer ${token}` } });
    require('node:https').get(url, { headers: { authorization: `token ${token}` } }, res => {
      process.stdout.write(`${fetched.status} ${res.statusCode}\n`);
      process.exit(0);
    });
  });
  assert.equal(run.code, 0, run.stderr); assert.equal(run.stderr, ''); assert.equal(run.stdout, '200 200\n');
  const rows = requests(x);
  assert.deepEqual(rows.map(row => [row.kind, row.request_seq]), [['request_start', '1'], ['request_start', '2'], ['response', '1'], ['response', '2']]);
  for (const row of rows.filter(row => row.kind === 'response')) assertAnswered(row, '200');
});

// floor_us(W + (O - M) + m) of a clock_anchor, computed here apart from the recorder.
function anchoredUtc(anchor, m) {
  const ns = BigInt(anchor.utc_ns) + BigInt(anchor.offset_origin_mono_ns) - BigInt(anchor.mono_ns) + BigInt(m);
  const micros = ns / 1000n - (ns % 1000n < 0n ? 1n : 0n);
  return `${new Date(Number(micros / 1000n)).toISOString().slice(0, 19)}.${String(micros % 1000000n).padStart(6, '0')}Z`;
}
// The stand-in sends each answer's headers at once and holds its body 1.5 s. A response row is
// written at the body's end, but its time is the preload's own reading of the headers' arrival: a
// recorder that read its clock when it wrote the row would fall after the stand-in's body end.
test("a response's time is its headers' arrival, not its body's end, with and without an anchor", { timeout: 30000 }, async t => {
  for (const anchored of [true, false]) {
    const x = rig(t, {}, anchored ? { worker_start_ns: String(process.hrtime.bigint() - 5000000000n), stepPid: null } : undefined);
    const marks = [];
    const port = await standIn(t, (req, res) => {
      req.resume();
      req.on('end', () => {
        res.writeHead(200, { 'content-type': 'application/json', ...RATE });
        res.flushHeaders();
        const mark = { headers: process.hrtime.bigint(), headersWall: Date.now() };
        marks.push(mark);
        setTimeout(() => { mark.end = process.hrtime.bigint(); mark.endWall = Date.now(); res.end('{}'); }, 1500);
      });
    });
    const run = await child(x, port, async (base, token) => {
      const fetched = await fetch(`${base}/rate_limit`, { headers: { authorization: `Bearer ${token}` } }); await fetched.text();
      const got = await new Promise((resolve, reject) => require('node:https').get(`${base}/rate_limit`, { headers: { authorization: `token ${token}` } }, res => {
        res.resume(); res.on('end', () => resolve(res.statusCode));
      }).on('error', reject));
      process.stdout.write(`${fetched.status} ${got}\n`);
    });
    assert.equal(run.code, 0, run.stderr); assert.equal(run.stdout, '200 200\n');
    const answers = requests(x).filter(row => row.kind === 'response');
    assert.deepEqual(answers.map(row => row.request_seq), ['1', '2']);
    const anchor = x.recorder.rows()[0].summary?.clock_anchor;
    answers.forEach((row, i) => {
      assertAnswered(row, '200');
      if (anchored) {
        const arrived = BigInt(anchor.offset_origin_mono_ns) + BigInt(row.response_offset_ns);
        assert.ok(arrived >= marks[i].headers && arrived < marks[i].end, `response ${i + 1}'s E is not its headers' arrival`);
        assert.equal(row.response_at, anchoredUtc(anchor, row.response_offset_ns));
      } else {
        assert.equal(anchor, undefined); assert.equal(row.response_offset_ns, null); assert.equal(row.request_offset_ns, null);
        const at = Date.parse(row.response_at);
        assert.ok(at >= marks[i].headersWall && at < marks[i].endWall, `response ${i + 1}'s response_at is not its headers' arrival`);
      }
    });
  }
});

test('where ready is absent the preload records nothing and the client runs as without it', { timeout: 30000 }, async t => {
  const x = rig(t);
  fs.rmSync(path.join(x.dir, 'ready'));
  const port = await standIn(t, (req, res) => answer(req, res, 200, '{}'));
  for (const env of [{}, { RUNNER_TEMP: undefined }]) {
    const run = await child(x, port, async (base, token) => {
      const fetched = await fetch(`${base}/rate_limit`, { headers: { authorization: `Bearer ${token}` } }); await fetched.text();
      process.stdout.write(`${fetched.status}\n`);
    }, { env });
    assert.equal(run.code, 0, run.stderr); assert.equal(run.stderr, ''); assert.equal(run.stdout, '200\n');
  }
  assert.deepEqual(x.recorder.rows().map(row => row.kind), ['job_open']);
  assert.deepEqual(fs.readdirSync(path.join(x.dir, 'requests')), []);
});

test('a recorder write that fails becomes a collection_error and never fails the client', { timeout: 30000 }, async t => {
  const x = rig(t);
  fs.rmSync(path.join(x.dir, 'requests'), { recursive: true }); fs.writeFileSync(path.join(x.dir, 'requests'), '');
  const port = await standIn(t, (req, res) => answer(req, res, 200, '{}'));
  const run = await child(x, port, async (base, token) => {
    const fetched = await fetch(`${base}/rate_limit`, { headers: { authorization: `Bearer ${token}` } }); await fetched.text();
    process.stdout.write(`${fetched.status}\n`);
  });
  assert.equal(run.code, 0, run.stderr); assert.equal(run.stdout, '200\n');
  // The recorder's own rule: a write that fails is a collection_error and one warning line.
  assert.match(run.stderr, /^(::warning::API recorder: [a-z_]+\n)+$/);
  assert.deepEqual(x.recorder.rows().map(row => row.summary?.reason ?? row.kind), ['job_open', 'local_write_failed']);
  noSentinels(run.stderr + stored(x));
});
