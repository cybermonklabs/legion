// Exercise the socket forwarder with gh's captured HTTP/1.1 bytes and a fake gh child.
// The runner's plain gh is exercised separately by .github/scripts/api-record-gh.test.sh.
// Run: node --test .github/actions/api-record/test/*.test.cjs
'use strict';
const assert = require('node:assert/strict');
const { test } = require('node:test');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const net = require('node:net');
const tls = require('node:tls');
const http = require('node:http');
const https = require('node:https');
const zlib = require('node:zlib');
const { once } = require('node:events');
const { spawn, spawnSync } = require('node:child_process');
const local = require('node:module').createRequire(__filename);
const api = local('../recorder.cjs');
const { drainedChannel } = local('./channel.cjs');
const root = path.resolve(__dirname, '..');
const TOKEN = 'gh-wire-placeholder-token';
const SENTINEL = 'forwarder-body-must-not-escape';
function rig(t, extra = {}, runner = undefined) {
  const temp = fs.mkdtempSync(path.join(process.env.TMPDIR || os.tmpdir(), 'gh-test-'));
  t.after(() => fs.rmSync(temp, { recursive: true, force: true }));
  const env = { ...process.env, RUNNER_TEMP: temp, API_RECORD_TEST: '1', API_RECORD_TEST_CHANNEL_PID: drainedChannel(t), API_RECORD_TRACE: '',
    GH_HOST: '', GH_CONFIG_DIR: path.join(temp, 'config'), GH_TOKEN: TOKEN, GITHUB_TOKEN: '', GH_DEBUG: '',
    HTTP_PROXY: '', HTTPS_PROXY: '', http_proxy: '', https_proxy: '', NO_PROXY: '', no_proxy: '',
    GITHUB_REPOSITORY: 'example/project', GITHUB_REPOSITORY_ID: '42', GITHUB_WORKFLOW_REF: 'example/project/.github/workflows/test.yaml@main',
    GITHUB_EVENT_NAME: 'pull_request', GITHUB_RUN_ID: '123', GITHUB_RUN_ATTEMPT: '1', GITHUB_JOB: 'test',
    INPUT_MATRIX: '{}', 'INPUT_JOB-WORKFLOW': '.github/workflows/test.yaml', 'INPUT_GITHUB-TOKEN': TOKEN, ...extra };
  const r = api.openJob({ env, sourceDir: root, runner });
  return { temp, env, r, socket: path.join(temp, 's') };
}
// Each committed capture holds this placeholder line where gh sent the token scheme and TOKEN, as
// testdata/gh-wire/README.md says; wire puts TOKEN back, so the bytes replayed are the bytes gh sent.
const WIRE_CREDENTIAL = '\r\nAuthorization: token <GH_TOKEN>\r\n';
function wire(name) {
  const captured = fs.readFileSync(path.join(root, 'testdata', 'gh-wire', `${name}.http`));
  const at = captured.indexOf(WIRE_CREDENTIAL);
  assert.ok(at > 0 && at < captured.indexOf('\r\n\r\n') && captured.indexOf(WIRE_CREDENTIAL, at + 1) === -1, `${name}.http holds the credential placeholder once, in its head`);
  return Buffer.concat([captured.subarray(0, at), Buffer.from(WIRE_CREDENTIAL.replace('<GH_TOKEN>', TOKEN)), captured.subarray(at + WIRE_CREDENTIAL.length)]);
}
async function upstream(t, handler, raw = false, secure = undefined) {
  const server = secure ? https.createServer(secure, handler) : raw ? net.createServer(handler) : http.createServer(handler);
  const sockets = new Set();
  server.on('connection', socket => { sockets.add(socket); socket.on('error', () => {}); socket.on('close', () => sockets.delete(socket)); });
  server.listen(0, '127.0.0.1'); await once(server, 'listening');
  t.after(() => { for (const socket of sockets) socket.destroy(); server.close(); });
  return `127.0.0.1:${server.address().port}`;
}
async function forward(t, x, handler, raw = false, options = {}) {
  x.env.API_RECORD_TEST_UPSTREAM = await upstream(t, handler, raw);
  const listener = await api.forwardSocket(x.r, { listen: x.socket, client: 'gh', ...options });
  t.after(() => listener.close(0));
  return listener;
}
async function exchange(socketPath, request) {
  const socket = net.connect(socketPath); const chunks = [];
  socket.on('data', chunk => chunks.push(chunk)); socket.on('error', () => {});
  socket.write(request);
  await new Promise(resolve => socket.once('close', resolve));
  return Buffer.concat(chunks);
}
function requests(x, kind) { return x.r.rows().filter(row => row.kind === kind); }
function clean(x) {
  let printed = ''; x.r.closeLog(line => { printed += line; });
  for (const name of fs.readdirSync(x.r.file('requests'))) assert.equal(fs.readFileSync(x.r.file(`requests/${name}`), 'utf8').includes(TOKEN), false);
  for (const value of [TOKEN, SENTINEL, 'X-Unsafe', '/api-trace-sentinel']) {
    assert.equal(JSON.stringify(x.r.rows()).includes(value), false, value);
    assert.equal(printed.includes(value), false, value);
  }
}

test('captured gh REST, POST, GraphQL, upload, redirect and chunked input bytes reach upstream unchanged except Connection: close', async t => {
  const x = rig(t); const seen = [];
  await forward(t, x, (req, res) => {
    let body = ''; req.on('data', b => { body += b; }); req.on('end', () => {
      seen.push({ method: req.method, host: req.headers.host, url: req.url, body, connection: req.headers.connection });
      res.writeHead(200, { 'x-ratelimit-resource': 'core', 'x-ratelimit-limit': '15000', 'x-ratelimit-remaining': '14999', 'x-ratelimit-used': '1', 'x-ratelimit-reset': '1800000000', 'x-unsafe': TOKEN });
      res.end(JSON.stringify({ data: { rateLimit: { cost: 3 } }, secret: SENTINEL }));
    });
  });
  for (const name of ['rest-get', 'post-body', 'graphql', 'upload', 'redirect', 'redirect-hop', 'chunked-input']) await exchange(x.socket, wire(name));
  assert.equal(seen.length, 7); assert.ok(seen.every(item => item.connection === 'close'));
  assert.equal(seen[1].body, '{"title":"t"}'); assert.equal(seen[3].host, 'uploads.github.com'); assert.equal(seen[3].body, 'abc'); assert.equal(seen[6].body, 'x');
  assert.equal(requests(x, 'request_start').length, 7); assert.equal(requests(x, 'response').length, 7);
  const graphql = requests(x, 'response').find(row => row.route === '/graphql');
  assert.equal(graphql.graphql_cost, '3'); assert.equal(graphql.charged_units, '3');
  for (const row of requests(x, 'response')) {
    assert.equal(row.status, '200'); assert.equal(row.rate_resource, 'core'); assert.equal(row.rate_limit, '15000');
    assert.equal(row.rate_remaining, '14999'); assert.equal(row.rate_used, '1'); assert.equal(row.rate_reset, '1800000000');
    assert.equal(row.budget_owner_kind, 'actions_repository'); assert.equal(row.budget_owner_id, '42'); assert.equal(row.client, 'gh');
  }
  clean(x);
});
test('a request start is in the journal before the upstream connection is accepted', async t => {
  const x = rig(t); let starts;
  await forward(t, x, socket => { starts = requests(x, 'request_start').length; socket.end('HTTP/1.1 204 No Content\r\nConnection: close\r\n\r\n'); }, true);
  await exchange(x.socket, wire('rest-get')); assert.equal(starts, 1); assert.equal(requests(x, 'response')[0].status, '204');
});
test('Connection: keep-alive and Proxy-Connection are replaced by one Connection: close', async t => {
  const x = rig(t); let seen;
  await forward(t, x, (req, res) => { seen = req.headers; res.end('{}'); });
  await exchange(x.socket, Buffer.from('GET /rate_limit HTTP/1.1\r\nHost: api.github.com\r\nConnection: keep-alive\r\nProxy-Connection: keep-alive\r\nKeep-Alive: timeout=30\r\n\r\n'));
  assert.equal(seen.connection, 'close'); assert.equal(seen['proxy-connection'], undefined); assert.equal(seen['keep-alive'], undefined);
});
test('1xx heads are relayed but only the final status and rate headers are recorded', async t => {
  const x = rig(t);
  await forward(t, x, socket => socket.on('data', () => socket.end('HTTP/1.1 100 Continue\r\nX-Ratelimit-Remaining: 0\r\n\r\nHTTP/1.1 103 Early Hints\r\n\r\nHTTP/1.1 200 OK\r\nX-Ratelimit-Remaining: 17\r\nContent-Length: 2\r\nConnection: close\r\n\r\n{}')), true);
  const answer = await exchange(x.socket, wire('rest-get'));
  assert.ok(answer.includes('100 Continue')); assert.ok(answer.includes('103 Early Hints'));
  assert.equal(requests(x, 'response')[0].status, '200'); assert.equal(requests(x, 'response')[0].rate_remaining, '17');
});
test("the forwarder's response carries its own reading of the headers' arrival, not of the answer's end", async t => {
  // An origin O, as a Runner.Worker's start gives one, so the job has an anchor and offsets.
  const x = rig(t, {}, { worker_start_ns: String(process.hrtime.bigint() - 5000000000n), stepPid: null });
  const marks = {};
  await forward(t, x, (req, res) => {
    req.resume();
    req.on('end', () => {
      res.writeHead(200, { 'x-ratelimit-remaining': '17' }); res.flushHeaders(); marks.headers = process.hrtime.bigint();
      setTimeout(() => { marks.end = process.hrtime.bigint(); res.end('{}'); }, 1000);
    });
  });
  await exchange(x.socket, wire('rest-get'));
  const anchor = x.r.rows()[0].summary.clock_anchor, [start] = requests(x, 'request_start'), [row] = requests(x, 'response');
  const arrived = BigInt(anchor.offset_origin_mono_ns) + BigInt(row.response_offset_ns);
  assert.ok(arrived >= marks.headers && arrived < marks.end, 'the response time is not the headers\' arrival');
  assert.ok(BigInt(start.request_offset_ns) < BigInt(row.response_offset_ns));
  assert.equal(row.response_at, api.anchoredEvent(anchor, arrived).utc); assert.equal(row.rate_remaining, '17');
});
test('a chunked gzip GraphQL answer records its cost and discards both bodies', async t => {
  const x = rig(t); const payload = zlib.gzipSync(JSON.stringify({ data: { rateLimit: { cost: 9 } }, secret: SENTINEL }));
  await forward(t, x, (req, res) => { req.resume(); req.on('end', () => { res.writeHead(200, { 'content-encoding': 'gzip' }); res.write(payload.subarray(0, 5)); res.end(payload.subarray(5)); }); });
  await exchange(x.socket, wire('graphql')); assert.equal(requests(x, 'response')[0].graphql_cost, '9'); clean(x);
});
test('a GraphQL request read after its start supplies the connection-free bound, or stays unknown', async t => {
  const x = rig(t);
  await forward(t, x, (req, res) => { req.resume(); req.on('end', () => res.end('{"data":{"viewer":{"login":"x"}}}')); });
  for (const query of ['query{viewer{login}}', 'query{repository{issues(first:1){nodes{id}}}}']) {
    const bytes = Buffer.from(JSON.stringify({ query }));
    await exchange(x.socket, Buffer.from(`POST /graphql HTTP/1.1\r\nHost: api.github.com\r\nTransfer-Encoding: chunked\r\n\r\n${bytes.length.toString(16)}\r\n${bytes}\r\n0\r\n\r\n`));
  }
  const rows = requests(x, 'response'); assert.equal(rows[0].graphql_cost, null); assert.equal(rows[0].charge_upper_bound, '1'); assert.match(rows[0].charge_basis, /minimum one point/); assert.equal(rows[1].charge_class, 'unknown');
});
test('an early GraphQL answer to an unfinished upload preserves the answer and ignores late socket bytes', { timeout: 10000 }, async t => {
  const x = rig(t); const LATE = 'late-bytes-after-the-answer'; let received = Buffer.alloc(0);
  x.env.API_RECORD_TEST_UPSTREAM = await upstream(t, socket => socket.once('data', chunk => {
    received = Buffer.concat([received, chunk]); socket.on('data', more => { received = Buffer.concat([received, more]); });
    socket.end('HTTP/1.1 413 Payload Too Large\r\nX-Ratelimit-Remaining: 12\r\nContent-Length: 8\r\nConnection: close\r\n\r\ntoo-big!');
  }), true);
  // Hold only the final socket.end so the upload can deliver real bytes after finish has cleared
  // its stores. This makes the late-read interleaving deterministic, without synthetic data events.
  const createServer = net.createServer; let accepted, finishReached, releaseEnd;
  const finished = new Promise(resolve => { finishReached = resolve; });
  t.mock.method(net, 'createServer', (options, handler) => createServer.call(net, options, socket => {
    accepted = socket;
    const end = socket.end;
    socket.end = function (...args) {
      socket.end = end;
      releaseEnd = () => end.apply(this, args);
      finishReached();
      return this;
    };
    handler(socket);
  }));
  const listener = await api.forwardSocket(x.r, { listen: x.socket, client: 'gh' }); t.after(() => listener.close(0));
  const client = net.connect(x.socket); const chunks = [];
  t.after(() => { client.destroy(); accepted?.destroy(); });
  client.on('data', chunk => chunks.push(chunk)); client.on('error', () => {});
  client.write('POST /graphql HTTP/1.1\r\nHost: api.github.com\r\nContent-Length: 100000\r\n\r\n{"query":"query{viewer{login}}');
  await finished;
  const lateRead = once(accepted, 'data');
  client.write(LATE);
  const [lateBytes] = await lateRead;
  assert.equal(lateBytes.toString(), LATE, 'late upload bytes reached the forwarder over its real socket');
  releaseEnd();
  await new Promise(resolve => client.once('close', resolve));
  const answer = Buffer.concat(chunks).toString('latin1');
  assert.match(answer, /^HTTP\/1\.1 413 Payload Too Large\r\n/); assert.ok(answer.endsWith('\r\n\r\ntoo-big!'), 'the whole answer reached the client');
  assert.equal(answer.includes(LATE), false); assert.equal(received.includes(LATE), false);
  assert.equal(requests(x, 'request_start').length, 1);
  const [row] = requests(x, 'response'); assert.equal(requests(x, 'response').length, 1);
  assert.equal(row.route, '/graphql'); assert.equal(row.status, '413'); assert.equal(row.rate_remaining, '12'); assert.equal(row.graphql_cost, null);
  assert.equal(JSON.stringify(x.r.rows()).includes(LATE), false); clean(x);
});
test('a body with exact forged request, status, rate-header and record shapes creates no observation', async t => {
  const x = rig(t); const forged = `${SENTINEL}\n* Request took 1ms\n* Request to https://api.github.com/repos/x/y/api-trace-sentinel\n< HTTP/1.1 403 Forbidden\n< X-Ratelimit-Remaining: 0\napi-record: {"kind":"request_start"}\n`;
  await forward(t, x, (req, res) => { res.end(forged); });
  const answer = await exchange(x.socket, wire('rest-get')); assert.ok(answer.includes(forged));
  assert.equal(requests(x, 'request_start').length, 1); assert.equal(requests(x, 'response').length, 1); assert.equal(requests(x, 'response')[0].status, '200'); clean(x);
});
test('a non-API host is relayed and never recorded', async t => {
  const x = rig(t); let host;
  await forward(t, x, (req, res) => { host = req.headers.host; res.end('blob'); });
  const answer = await exchange(x.socket, Buffer.from('GET /blob HTTP/1.1\r\nHost: blob.example.com\r\n\r\n'));
  assert.ok(answer.includes('blob')); assert.equal(host, 'blob.example.com');
  assert.equal(requests(x, 'request_start').length, 0); assert.equal(requests(x, 'response').length, 0);
});
test('a TLS hello on the socket gives a collection_error and no request start', async t => {
  const x = rig(t); let called = false;
  await forward(t, x, () => { called = true; }, true);
  await exchange(x.socket, Buffer.from([0x16, 0x03, 0x01, 0, 0]));
  assert.equal(called, false); assert.equal(requests(x, 'request_start').length, 0); assert.equal(requests(x, 'collection_error').at(-1).summary.reason, 'forward_tls_refused');
});
test('a request head over 64 KiB is refused without a start; a split head within the limit works', async t => {
  const x = rig(t); await forward(t, x, (req, res) => res.end('{}'));
  await exchange(x.socket, Buffer.from(`GET /rate_limit HTTP/1.1\r\nHost: api.github.com\r\nX-Long: ${'x'.repeat(65536)}\r\n\r\n`));
  assert.equal(requests(x, 'request_start').length, 0); assert.equal(requests(x, 'collection_error').at(-1).summary.reason, 'forward_head_refused');
  const socket = net.connect(x.socket); socket.resume(); socket.write('GET /rate_limit HTTP/1.1\r\nHo');
  socket.write('st: api.github.com\r\n\r\n'); await once(socket, 'close'); assert.equal(requests(x, 'response').length, 1);
});
test('a refused upstream connect and a reset each give a start and an error response', async t => {
  const x = rig(t);
  const address = await upstream(t, socket => socket.destroy(), true); x.env.API_RECORD_TEST_UPSTREAM = address;
  const listener = await api.forwardSocket(x.r, { listen: x.socket, client: 'gh' }); t.after(() => listener.close(0));
  await exchange(x.socket, wire('rest-get'));
  // Keep the kernel-selected port bound and never listening for the refusal's whole life.
  const held = spawn('python3', ['-u', '-c', "import socket,sys; s=socket.socket(); s.bind(('127.0.0.1',0)); print(s.getsockname()[1],flush=True); sys.stdin.read()"], { stdio: ['pipe', 'pipe', 'pipe'] });
  t.after(() => held.kill('SIGKILL'));
  const port = await once(held.stdout, 'data');
  x.env.API_RECORD_TEST_UPSTREAM = `127.0.0.1:${String(port[0]).trim()}`;
  const second = await api.forwardSocket(x.r, { listen: `${x.socket}2`, client: 'gh' }); t.after(() => second.close(0));
  await exchange(`${x.socket}2`, wire('rest-get'));
  assert.equal(requests(x, 'request_start').length, 2); assert.deepEqual(requests(x, 'response').map(row => [row.status, row.response_at]), [[null, null], [null, null]]);
});
test('the upstream connect timeout covers a TLS handshake and the test upstream is ignored outside test mode', async t => {
  const x = rig(t); x.r.channel = () => false; x.env.API_RECORD_TEST = '0'; x.env.API_RECORD_TEST_UPSTREAM = 'not-a-test-address';
  const address = await upstream(t, socket => socket.on('data', () => {}), true); let options;
  t.mock.method(tls, 'connect', supplied => { options = supplied; return net.connect({ host: '127.0.0.1', port: Number(address.split(':')[1]) }); });
  const listener = await api.forwardSocket(x.r, { listen: x.socket, client: 'gh', connectTimeoutMs: 30 }); t.after(() => listener.close(0));
  await exchange(x.socket, wire('rest-get'));
  assert.equal(options.host, 'api.github.com'); assert.equal(options.port, 443); assert.equal(options.servername, 'api.github.com'); assert.deepEqual(options.ALPNProtocols, ['http/1.1']);
  assert.equal(requests(x, 'response')[0].status, null);
});

async function child(x, args, input = '', executable = x.r.file('bin/gh')) {
  const processChild = spawn(executable, args, { env: x.env, stdio: [input ? 'pipe' : 'ignore', 'pipe', 'pipe'] });
  let stdout = '', stderr = ''; processChild.stdout.on('data', bytes => { stdout += bytes; }); processChild.stderr.on('data', bytes => { stderr += bytes; }); processChild.stdin?.end(input);
  const [code, signal] = await once(processChild, 'close'); return { code, signal, stdout, stderr };
}
function fakeGh(x, text) {
  const file = path.join(x.temp, 'fake-gh'); fs.writeFileSync(file, `#!${process.execPath}\n${text}\n`, { mode: 0o700 }); x.env.API_RECORD_REAL_GH = file; return file;
}
async function connectProxy(t, respond) {
  const heads = [], bytes = [];
  const address = await upstream(t, socket => {
    let head = Buffer.alloc(0);
    socket.on('data', chunk => bytes.push(chunk));
    const read = chunk => {
      head = Buffer.concat([head, chunk]);
      const end = head.indexOf('\r\n\r\n');
      if (end < 0) return;
      socket.off('data', read);
      heads.push(head.subarray(0, end).toString('latin1'));
      respond(socket);
    };
    socket.on('data', read);
  }, true);
  return { url: `http://${address}`, heads, bytes };
}
function socketGh(x, targets) {
  fakeGh(x, `const fs=require('node:fs'),http=require('node:http');
const config=fs.readFileSync(process.env.GH_CONFIG_DIR+'/config.yml','utf8');
const socketPath=JSON.parse(config.trim().slice('http_unix_socket: '.length));
async function request(target){
  const url=new URL(target);
  return new Promise((resolve,reject)=>{
    const req=http.get({socketPath,path:url.pathname+url.search,
      headers:{Host:url.host,...(url.hostname==='api.github.com'?{Authorization:'token '+process.env.GH_TOKEN}:{})}},
      res=>{res.resume();res.on('end',()=>resolve({status:res.statusCode,location:res.headers.location}));});
    req.on('error',reject);
  });
}
(async()=>{
  const statuses=[];
  try{
    for(const target of ${JSON.stringify(targets)}){
      const answer=await request(target);statuses.push(answer.status);
      if(answer.location)statuses.push((await request(answer.location)).status);
    }
    console.log(JSON.stringify({statuses,error:null}));
  }catch(error){console.log(JSON.stringify({statuses,error:error.code||'failed'}));process.exitCode=19;}
})().catch(()=>{process.exitCode=90;});`);
}
function proxyKeptNoCredential(proxy) {
  const wire = Buffer.concat(proxy.bytes).toString('latin1');
  assert.equal(wire.includes(TOKEN), false);
  assert.doesNotMatch(wire, /(?:^|\r\n)(?:proxy-)?authorization:/i);
}
function certificate(x) {
  const cert = path.join(x.temp, 'cert.pem'), key = path.join(x.temp, 'key.pem');
  const made = spawnSync('openssl', ['req', '-x509', '-newkey', 'ec', '-pkeyopt', 'ec_paramgen_curve:prime256v1', '-nodes', '-days', '1',
    '-subj', '/CN=127.0.0.1', '-addext', 'subjectAltName=IP:127.0.0.1', '-keyout', key, '-out', cert], { encoding: 'utf8' });
  assert.equal(made.status, 0, `openssl made no certificate for the stand-in: ${made.error ?? made.stderr}`);
  x.env.NODE_EXTRA_CA_CERTS = cert;
  return { key: fs.readFileSync(key), cert: fs.readFileSync(cert) };
}
test('gh keeps API calls recorded and honours HTTPS proxy blob refusal and NO_PROXY under every allocation mode', { timeout: 30000 }, async t => {
  for (const spelling of ['HTTPS_PROXY', 'https_proxy', 'HTTP_PROXY', 'http_proxy', 'all']) {
    for (const allocation of [undefined, '', '100']) {
      const x = rig(t, { NO_PROXY: 'api.github.com,uploads.github.com', no_proxy: 'api.github.com,uploads.github.com' });
      if (allocation === undefined) delete x.env.API_ALLOCATION; else x.env.API_ALLOCATION = allocation;
      const trace = [];
      x.env.API_RECORD_TEST_UPSTREAM = await upstream(t, (req, res) => {
        trace.push([req.headers.host, req.url, req.headers.authorization ?? null]);
        if (req.url === '/rate_limit') res.end('API answer');
        else if (req.headers.host === 'api.github.com') {
          res.writeHead(302, { Location: 'https://blob.example.invalid/blob' }); res.end();
        } else res.end('blob answer');
      });
      const proxy = await connectProxy(t, socket => socket.end('HTTP/1.1 403 Forbidden\r\nContent-Length: 0\r\n\r\n'));
      for (const name of spelling === 'all' ? ['HTTPS_PROXY', 'https_proxy', 'HTTP_PROXY', 'http_proxy'] : [spelling]) x.env[name] = proxy.url;
      socketGh(x, ['https://api.github.com/rate_limit', 'https://api.github.com/repos/o/r/actions/artifacts/1/zip']);
      const result = await child(x, ['api', 'repos/o/r/actions/artifacts/1/zip']);
      const proxied = spelling === 'all' || spelling.toLowerCase() === 'https_proxy';
      assert.equal(result.code, proxied ? 19 : 0, `${spelling}: ${result.stderr}`);
      const answer = JSON.parse(result.stdout);
      assert.deepEqual(answer.statuses, proxied ? [200, 302] : [200, 302, 200], spelling);
      assert.equal(answer.error !== null, proxied, spelling);
      assert.deepEqual(trace.map(row => row[0]), proxied ? ['api.github.com', 'api.github.com'] : ['api.github.com', 'api.github.com', 'blob.example.invalid'], spelling);
      assert.equal(trace[0][2], `token ${TOKEN}`);
      assert.equal(trace[1][2], `token ${TOKEN}`);
      if (!proxied) assert.equal(trace[2][2], null);
      assert.deepEqual(proxy.heads, proxied ? ['CONNECT blob.example.invalid:443 HTTP/1.1\r\nHost: blob.example.invalid:443'] : [], spelling);
      assert.equal(requests(x, 'request_start').length, 2, spelling);
      assert.deepEqual(requests(x, 'response').map(row => row.status), ['200', '302'], spelling);
      proxyKeptNoCredential(proxy); clean(x);
    }
  }
});
test('an API CONNECT refusal records its start and null-status error, never the proxy HTTP status', { timeout: 15000 }, async t => {
  for (const spelling of ['HTTPS_PROXY', 'https_proxy']) {
    for (const allocation of [undefined, '', '100']) {
      const x = rig(t);
      if (allocation === undefined) delete x.env.API_ALLOCATION; else x.env.API_ALLOCATION = allocation;
      let direct = 0;
      x.env.API_RECORD_TEST_UPSTREAM = await upstream(t, (_req, res) => { direct++; res.end('must use proxy'); });
      const proxy = await connectProxy(t, socket => socket.end('HTTP/1.1 403 Forbidden\r\nX-Ratelimit-Remaining: 999\r\nContent-Length: 0\r\n\r\n'));
      x.env[spelling] = proxy.url;
      socketGh(x, ['https://api.github.com/rate_limit']);
      const result = await child(x, ['api', 'rate_limit']);
      assert.equal(result.code, 19, result.stderr);
      assert.equal(direct, 0);
      assert.deepEqual(proxy.heads, ['CONNECT api.github.com:443 HTTP/1.1\r\nHost: api.github.com:443']);
      assert.equal(requests(x, 'request_start').length, 1);
      assert.deepEqual(requests(x, 'response').map(row => [row.status, row.response_at, row.rate_remaining]), [[null, null, null]]);
      proxyKeptNoCredential(proxy); clean(x);
    }
  }
});
test('a successful CONNECT carries API TLS, not the proxy status or plaintext credential', { timeout: 10000 }, async t => {
  const x = rig(t);
  const trace = [];
  const target = await upstream(t, (req, res) => { trace.push(req.headers.authorization); res.writeHead(201); res.end('TLS answer'); }, false, certificate(x));
  x.env.API_RECORD_TEST_UPSTREAM = target; x.env.API_RECORD_TEST_UPSTREAM_TLS = '1';
  const proxy = await connectProxy(t, socket => {
    const tunnel = net.connect({ host: '127.0.0.1', port: Number(target.split(':')[1]) });
    t.after(() => tunnel.destroy());
    tunnel.on('error', () => socket.destroy());
    socket.on('close', () => tunnel.destroy());
    tunnel.once('connect', () => {
      socket.write('HTTP/1.1 200 Connection established\r\n\r\n');
      socket.pipe(tunnel); tunnel.pipe(socket);
    });
  });
  x.env.HTTPS_PROXY = proxy.url;
  socketGh(x, ['https://api.github.com/rate_limit']);
  const result = await child(x, ['api', 'rate_limit']);
  assert.equal(result.code, 0, result.stderr);
  assert.deepEqual(JSON.parse(result.stdout), { statuses: [201], error: null });
  assert.deepEqual(trace, [`token ${TOKEN}`]);
  assert.deepEqual(proxy.heads, ['CONNECT api.github.com:443 HTTP/1.1\r\nHost: api.github.com:443']);
  assert.equal(requests(x, 'request_start').length, 1);
  assert.deepEqual(requests(x, 'response').map(row => row.status), ['201']);
  proxyKeptNoCredential(proxy); clean(x);
});
test('NO_PROXY uses exact hosts, subdomains, wildcard and ports with uppercase precedence', async t => {
  for (const [upper, lower, direct] of [
    ['api.github.com', '', true], ['GITHUB.COM', '', true], ['.github.com', '', true],
    ['elsewhere.invalid, api.github.com:443', '', true], ['*', '', true],
    ['api.github.com:444', '', false], ['notgithub.com', '', false], ['github.com.example.invalid', '', false],
    ['', '.github.com', true], ['elsewhere.invalid', '*', false],
  ]) {
    const x = rig(t, { NO_PROXY: upper, no_proxy: lower });
    let received = 0;
    x.env.API_RECORD_TEST_UPSTREAM = await upstream(t, (_req, res) => { received++; res.end('direct'); });
    const proxy = await connectProxy(t, socket => socket.end('HTTP/1.1 403 Forbidden\r\n\r\n'));
    x.env.HTTPS_PROXY = proxy.url;
    const listener = await api.forwardSocket(x.r, { listen: x.socket, client: 'gh' }); t.after(() => listener.close(0));
    await exchange(x.socket, wire('rest-get'));
    assert.equal(received, Number(direct), `${upper} / ${lower}`);
    assert.equal(proxy.heads.length, direct ? 0 : 1);
    assert.deepEqual(requests(x, 'response').map(row => row.status), [direct ? '200' : null]);
    proxyKeptNoCredential(proxy);
  }
});
// Each row: NO_PROXY, no_proxy, the request's Host, and the CONNECT authority the proxy must see,
// or null where the request must reach the origin directly. These follow Go's httpproxy, which
// gh applied itself before its requests took the recorder's socket.
async function noProxyRows(t, rows) {
  for (const [upper, lower, host, through] of rows) {
    const label = `${upper} / ${lower} / ${host}`;
    const x = rig(t, { NO_PROXY: upper, no_proxy: lower });
    const origin = [];
    x.env.API_RECORD_TEST_UPSTREAM = await upstream(t, (req, res) => { origin.push(req.headers.host); res.end('direct'); });
    const proxy = await connectProxy(t, socket => socket.end('HTTP/1.1 403 Forbidden\r\n\r\n'));
    x.env.HTTPS_PROXY = proxy.url;
    const listener = await api.forwardSocket(x.r, { listen: x.socket, client: 'gh' }); t.after(() => listener.close(0));
    const answer = await exchange(x.socket, Buffer.from(`GET /rate_limit HTTP/1.1\r\nHost: ${host}\r\n\r\n`));
    assert.deepEqual(origin, through ? [] : [host], label);
    assert.deepEqual(proxy.heads, through ? [`CONNECT ${through} HTTP/1.1\r\nHost: ${through}`] : [], label);
    assert.equal(answer.toString('latin1').includes('403'), false, label);
    const recordedHost = /^(?:api|uploads)\.github\.com(?::\d+)?$/.test(host);
    assert.deepEqual(requests(x, 'response').map(row => row.status), recordedHost ? [through ? null : '200'] : [], label);
    proxyKeptNoCredential(proxy);
  }
}
test('localhost and loopback IPv4, IPv6 and IPv4-mapped targets bypass the HTTPS proxy with no NO_PROXY entry', async t => {
  await noProxyRows(t, [
    ['', '', 'localhost:8443', null],
    ['', '', '127.0.0.1', null],
    ['', '', '127.4.5.6:8443', null],
    ['', '', '[::1]', null],
    ['', '', '[::ffff:127.0.0.1]', null],
    ['', '', 'localhost.example.invalid', 'localhost.example.invalid:443'],
    ['', '', '10.1.2.3', '10.1.2.3:443'],
  ]);
});
test('NO_PROXY CIDR and IP entries match IP-literal targets, IPv4-mapped included, with their ports, and never hostnames', async t => {
  await noProxyRows(t, [
    ['10.0.0.0/8', '', '10.1.2.3', null],
    ['10.0.0.0/8', '', '11.0.0.1', '11.0.0.1:443'],
    ['10.0.0.0/8', '', '[::ffff:10.1.2.3]', null],
    ['10.0.0.0/8', '', 'ten.example.invalid', 'ten.example.invalid:443'],
    ['2001:db8::/32', '', '[2001:db8::5]', null],
    ['2001:db8::/32', '', '[2001:db9::1]', '[2001:db9::1]:443'],
    ['10.1.2.3:8443', '', '10.1.2.3:8443', null],
    ['::/0', '', '10.1.2.3', '10.1.2.3:443'],
    ['::/0', '', '[::ffff:10.1.2.3]', '[::ffff:10.1.2.3]:443'],
    ['::/0', '', '[2001:db8::5]', null],
    ['::ffff:0:0/96', '', '10.1.2.3', null],
    ['::ffff:10.0.0.0/95', '', '10.1.2.3', '10.1.2.3:443'],
    ['10.1.2.3:8443', '', '10.1.2.3', '10.1.2.3:443'],
    ['10.1.2.3', '', '[::ffff:10.1.2.3]', null],
    ['[2001:db8::5]:443', '', '[2001:db8::5]', null],
    ['github.com', '', '10.1.2.3', '10.1.2.3:443'],
  ]);
});
test('NO_PROXY .domain and *.domain entries match subdomains only, while a plain domain matches itself and its subdomains', async t => {
  await noProxyRows(t, [
    ['.github.com', '', 'api.github.com', null],
    ['.github.com', '', 'github.com', 'github.com:443'],
    ['*.github.com', '', 'github.com', 'github.com:443'],
    ['*.github.com', '', 'api.github.com', null],
    ['.api.github.com', '', 'api.github.com', 'api.github.com:443'],
    ['*.api.github.com', '', 'api.github.com', 'api.github.com:443'],
    ['github.com', '', 'github.com', null],
    ['API.GitHub.Com', '', 'api.github.com', null],
    ['bücher.example', '', 'xn--bcher-kva.example', null],
    ['.bücher.example', '', 'xn--bcher-kva.example', 'xn--bcher-kva.example:443'],
    ['*.bücher.example', '', 'sub.xn--bcher-kva.example', null],
  ]);
});
test('NO_PROXY ignores malformed entries as Go does and keeps an empty port, a later *, and the first nonempty spelling', async t => {
  await noProxyRows(t, [
    ['api.github.com:', '', 'api.github.com:8443', null],
    ['api.github.com:0443', '', 'api.github.com', 'api.github.com:443'],
    ['api.github.com:0443', '', 'api.github.com:0443', null],
    ['api.github.com:https', '', 'api.github.com', 'api.github.com:443'],
    [':443, [::1], a:b:c, 10.0.0.0/33', '', 'api.github.com', 'api.github.com:443'],
    ['elsewhere.invalid, *', '', 'api.github.com', null],
    ['elsewhere.invalid', 'api.github.com', 'api.github.com', 'api.github.com:443'],
    ['', 'api.github.com', 'api.github.com', null],
  ]);
});
test('the connect timeout covers both the CONNECT head and the following TLS handshake', { timeout: 5000 }, async t => {
  for (const tlsStall of [false, true]) {
    const x = rig(t);
    x.env.API_RECORD_TEST_UPSTREAM = '127.0.0.1:1'; x.env.API_RECORD_TEST_UPSTREAM_TLS = '1';
    const proxy = await connectProxy(t, socket => { if (tlsStall) socket.write('HTTP/1.1 200 Connection established\r\n\r\n'); });
    x.env.HTTPS_PROXY = proxy.url;
    const listener = await api.forwardSocket(x.r, { listen: x.socket, client: 'gh', connectTimeoutMs: 50 }); t.after(() => listener.close(0));
    await exchange(x.socket, wire('rest-get'));
    assert.equal(proxy.heads.length, 1);
    assert.equal(requests(x, 'request_start').length, 1);
    assert.deepEqual(requests(x, 'response').map(row => row.status), [null]);
    proxyKeptNoCredential(proxy);
  }
});
test('an oversized CONNECT head is refused without waiting for the proxy to close', { timeout: 3000 }, async t => {
  const x = rig(t);
  x.env.API_RECORD_TEST_UPSTREAM = '127.0.0.1:1';
  const proxy = await connectProxy(t, socket => socket.write(`HTTP/1.1 200 Connection established\r\nX-Large: ${'x'.repeat(65536)}`));
  x.env.HTTPS_PROXY = proxy.url;
  const listener = await api.forwardSocket(x.r, { listen: x.socket, client: 'gh', connectTimeoutMs: 60000 }); t.after(() => listener.close(0));
  await exchange(x.socket, wire('rest-get'));
  assert.equal(proxy.heads.length, 1);
  assert.deepEqual(requests(x, 'response').map(row => row.status), [null]);
  proxyKeptNoCredential(proxy);
});
test('bytes a proxy sends after its CONNECT 200 end the exchange as a connect failure, not an answer', { timeout: 3000 }, async t => {
  const x = rig(t);
  x.env.API_RECORD_TEST_UPSTREAM = '127.0.0.1:1';
  const proxy = await connectProxy(t, socket => socket.write('HTTP/1.1 200 Connection established\r\n\r\nHTTP/1.1 200 OK\r\nX-Ratelimit-Remaining: 999\r\nContent-Length: 0\r\n\r\n'));
  x.env.HTTPS_PROXY = proxy.url;
  const listener = await api.forwardSocket(x.r, { listen: x.socket, client: 'gh', connectTimeoutMs: 60000 }); t.after(() => listener.close(0));
  const answer = await exchange(x.socket, wire('rest-get'));
  assert.equal(answer.length, 0);
  assert.equal(proxy.heads.length, 1);
  assert.deepEqual(requests(x, 'response').map(row => [row.status, row.rate_remaining]), [[null, null]]);
  proxyKeptNoCredential(proxy);
});
test('unsupported HTTPS proxies use visible collection-only fallback or allocated refusal before the gh child', async t => {
  const userinfoProxy = 'http://' + ['fixture-a', 'fixture-b'].join(':') + '@127.0.0.1:9';
  for (const proxy of ['https://127.0.0.1:9', 'socks5://127.0.0.1:9', userinfoProxy]) {
    for (const allocation of [undefined, '', '100']) {
      const x = rig(t, { HTTPS_PROXY: proxy });
      if (allocation === undefined) delete x.env.API_ALLOCATION; else x.env.API_ALLOCATION = allocation;
      const marker = path.join(x.temp, 'child-ran');
      fakeGh(x, `require('node:fs').writeFileSync(${JSON.stringify(marker)},'ran');console.log(process.env.GH_CONFIG_DIR);process.exitCode=23;`);
      const result = await child(x, ['api', 'rate_limit']);
      if (allocation === undefined) {
        assert.equal(result.code, 23);
        assert.equal(result.stdout.trim(), x.env.GH_CONFIG_DIR);
        assert.equal(fs.existsSync(marker), true);
      } else {
        assert.notEqual(result.code, 0);
        assert.equal(fs.existsSync(marker), false);
      }
      assert.match(result.stderr, /forward_listen_failed/);
      assert.equal(requests(x, 'request_start').length, 0);
      assert.equal(requests(x, 'collection_error').at(-1).summary.reason, 'forward_listen_failed');
      assert.equal(result.stderr.includes('proxy-fixture-pass'), false);
      clean(x);
    }
  }
});
test('the gh wrapper preserves executable selection, args and stdio, bypasses absent ready and other hosts, and records every proxy spelling', async t => {
  const x = rig(t); const executable = fakeGh(x, `let text='';process.stdin.on('data',b=>text+=b);process.stdin.on('end',()=>{console.log(JSON.stringify({args:process.argv.slice(2),text,config:process.env.GH_CONFIG_DIR}));console.error('gh-stderr');process.exitCode=23;});`);
  fs.writeFileSync(x.r.file('real-gh'), executable);
  const args = ['api', 'two words', '', '--header=x:y'];
  for (const more of [{ GH_HOST: 'github.localhost' }, { HTTPS_PROXY: 'p' }, { HTTP_PROXY: 'p' }, { https_proxy: 'p' }, { http_proxy: 'p' }, { ready: false }, { API_RECORD_REAL_GH: '' }]) {
    const before = { ...x.env }; Object.assign(x.env, more);
    if (more.ready === false) fs.renameSync(x.r.file('ready'), x.r.file('not-ready'));
    const result = await child(x, args, 'stdin-data'); assert.equal(result.code, 23); assert.equal(result.stderr, 'gh-stderr\n');
    assert.deepEqual(JSON.parse(result.stdout).args, args); assert.equal(JSON.parse(result.stdout).text, 'stdin-data');
    if (Object.keys(more).some(name => /proxy/i.test(name))) assert.equal(path.dirname(JSON.parse(result.stdout).config), x.r.dir);
    else if (!Object.hasOwn(more, 'API_RECORD_REAL_GH')) assert.equal(JSON.parse(result.stdout).config, x.env.GH_CONFIG_DIR);
    if (more.ready === false) fs.renameSync(x.r.file('not-ready'), x.r.file('ready'));
    x.env = before;
  }
});
test('the gh shim refuses missing recording pieces under an allocation, including empty, but keeps collection-only and other-host fallbacks', async t => {
  for (const missing of ['ready', 'node', 'cli.cjs']) {
    const x = rig(t);
    delete x.env.API_ALLOCATION;
    const marker = path.join(x.temp, 'child-starts');
    fakeGh(x, `require('node:fs').appendFileSync(${JSON.stringify(marker)},'started\\n');console.log('own-output');process.exitCode=23;`);
    fs.renameSync(x.r.file(missing), x.r.file(`${missing}.unavailable`));
    const ordinary = await child(x, ['api', 'rate_limit']);
    assert.equal(ordinary.code, 23, missing);
    assert.equal(ordinary.stdout, 'own-output\n', missing);
    assert.equal(fs.readFileSync(marker, 'utf8'), 'started\n', missing);
    fs.unlinkSync(marker);
    for (const allocation of ['', '100']) {
      x.env.API_ALLOCATION = allocation;
      for (const host of ['', 'github.com', 'GitHub.Com']) {
        x.env.GH_HOST = host;
        const refused = await child(x, ['api', 'rate_limit']);
        assert.notEqual(refused.code, 0, `${missing}, allocation ${JSON.stringify(allocation)}`);
        assert.equal(fs.existsSync(marker), false, `${missing}: no allocated child starts`);
        assert.match(refused.stderr, /API_ALLOCATION/, missing);
      }
      x.env.GH_HOST = 'github.localhost';
      const other = await child(x, ['api', 'rate_limit']);
      assert.equal(other.code, 23, missing);
      assert.equal(other.stdout, 'own-output\n', missing);
      assert.equal(fs.readFileSync(marker, 'utf8'), 'started\n', missing);
      fs.unlinkSync(marker);
      x.env.GH_HOST = '';
    }
  }
});
test('gh-read refuses a missing recorder shim on traced, unread and rate-limit paths under an allocation, including empty', async t => {
  const bridge = path.resolve(root, '../../scripts/gh-read.sh');
  for (const missing of ['absent', 'not-executable', 'runtime-unset', 'ready']) {
    const x = rig(t);
    const marker = path.join(x.temp, 'child-starts');
    const real = fakeGh(x, `require('node:fs').appendFileSync(${JSON.stringify(marker)},'started\\n');console.log('0');`);
    const bin = path.join(x.temp, 'real-bin');
    fs.mkdirSync(bin); fs.symlinkSync(real, path.join(bin, 'gh'));
    x.env.PATH = `${bin}:${x.env.PATH}`;
    x.env.GH_READ_GH = real;
    if (missing === 'absent') fs.unlinkSync(x.r.file('bin/gh'));
    else if (missing === 'not-executable') fs.chmodSync(x.r.file('bin/gh'), 0o600);
    else if (missing === 'runtime-unset') delete x.env.RUNNER_TEMP;
    else fs.unlinkSync(x.r.file('ready'));
    for (const call of ['_gh_read_gh "$2" api rate_limit', '_gh_read_gh "$2" api --paginate rate_limit', '_gh_read_reset core']) {
      for (const allocation of [undefined, '', '100']) {
        if (allocation === undefined) delete x.env.API_ALLOCATION;
        else x.env.API_ALLOCATION = allocation;
        const result = await child(x, ['--noprofile', '--norc', '-c', `source "$1"; ${call}`, 'gh-read-test', bridge, path.join(x.temp, 'answer')], '', 'bash');
        if (allocation === undefined) {
          assert.equal(result.code, 0, `${missing}: ${call}: ${result.stderr}`);
          assert.equal(result.stdout, '0\n', call);
          assert.equal(fs.readFileSync(marker, 'utf8'), 'started\n', call);
          fs.unlinkSync(marker);
        } else {
          assert.notEqual(result.code, 0, `${missing}: ${call}`);
          assert.equal(fs.existsSync(marker), false, `${missing}: ${call}: no allocated child starts`);
          assert.match(result.stderr, /API_ALLOCATION/, call);
        }
      }
      x.env.API_ALLOCATION = '';
      x.env.GH_HOST = 'github.localhost';
      const other = await child(x, ['--noprofile', '--norc', '-c', `source "$1"; ${call}`, 'gh-read-test', bridge, path.join(x.temp, 'answer')], '', 'bash');
      assert.equal(other.code, 0, `${missing}: ${call}: ${other.stderr}`);
      assert.equal(fs.readFileSync(marker, 'utf8'), 'started\n', call);
      fs.unlinkSync(marker);
      x.env.GH_HOST = '';
    }
  }
});
test('the gh CLI runs with an already cached recorder and preserves the real client NODE_OPTIONS', async t => {
  const x = rig(t);
  x.env.NODE_OPTIONS = `--require=${x.r.file('preload.cjs')} --stack-trace-limit=31`;
  fakeGh(x, `let input='';process.stdin.on('data',b=>input+=b);process.stdin.on('end',()=>{console.log(JSON.stringify({options:process.env.NODE_OPTIONS,args:process.argv.slice(2),input}));console.error('real-stderr');process.exitCode=23;});`);
  const args = ['api', 'two words', ''];
  const result = await child(x, args, 'input-data');
  assert.equal(result.code, 23); assert.equal(result.stderr, 'real-stderr\n');
  assert.deepEqual(JSON.parse(result.stdout), { options: x.env.NODE_OPTIONS, args, input: 'input-data' });
});
test('a fake gh speaking HTTP/1.1 uses a private socket config, copied hosts.yml and GH_TELEMETRY=false; status and bytes pass through and its directory is removed', async t => {
  const x = rig(t); fs.mkdirSync(x.env.GH_CONFIG_DIR); fs.writeFileSync(path.join(x.env.GH_CONFIG_DIR, 'hosts.yml'), 'github.com:\n  user: test\n');
  await forward(t, x, (req, res) => { req.resume(); req.on('end', () => res.end('{"title":"t"}')); });
  // The request bytes reach the fake gh in its environment, which runGh passes on, not in its code.
  x.env.FAKE_GH_REQUEST = wire('rest-get').toString();
  fakeGh(x, `const fs=require('node:fs'),net=require('node:net');const dir=process.env.GH_CONFIG_DIR;const config=fs.readFileSync(dir+'/config.yml','utf8');if((fs.statSync(dir).mode&511)!==448||process.env.GH_TELEMETRY!=='false'||!fs.readFileSync(dir+'/hosts.yml','utf8').includes('user: test'))process.exit(90);const s=net.connect(JSON.parse(config.trim().slice('http_unix_socket: '.length)));let answer='';s.on('data',b=>answer+=b);s.on('close',()=>{process.stdout.write(dir+'\\n'+answer);process.stderr.write('own-error\\n');process.exitCode=19;});s.write(process.env.FAKE_GH_REQUEST);`);
  const result = await child(x, ['api', 'repos/o/r/pulls/1']); assert.equal(result.code, 19); assert.equal(result.stderr, 'own-error\n');
  const [directory] = result.stdout.split('\n'); assert.equal(fs.existsSync(directory), false); assert.match(result.stdout, /\{"title":"t"\}/); assert.equal(requests(x, 'response').length, 1);
});
test('an overlong listen path records collection_error and runs the real gh alone with its original config and exit status', async t => {
  const x = rig(t);
  // Move this test's recorder beneath a long directory; no bind depends on libuv truncation.
  const long = path.join(x.temp, 'l'.repeat(80)); fs.mkdirSync(long); fs.renameSync(x.r.dir, path.join(long, 'api-record')); x.env.RUNNER_TEMP = long; x.r = new api.Recorder({ env: x.env });
  fakeGh(x, 'console.log(process.env.GH_CONFIG_DIR);process.exitCode=17;');
  const result = await child(x, ['api']); assert.equal(result.code, 17); assert.equal(result.stdout.trim(), x.env.GH_CONFIG_DIR); assert.match(result.stderr, /forward_listen_failed/);
  assert.equal(requests(x, 'collection_error').at(-1).summary.reason, 'forward_listen_failed'); assert.equal(fs.readdirSync(x.r.dir).some(name => name.startsWith('gh-')), false);
});
test('runGh with API_ALLOCATION refuses the child on a failed listen', async t => {
  const x = rig(t, { API_ALLOCATION: '100' });
  const long = path.join(x.temp, 'l'.repeat(80));
  fs.mkdirSync(long); fs.renameSync(x.r.dir, path.join(long, 'api-record'));
  x.env.RUNNER_TEMP = long; x.r = new api.Recorder({ env: x.env });
  const marker = path.join(x.temp, 'child-ran');
  x.env.CHILD_MARKER = marker;
  fakeGh(x, "require('node:fs').writeFileSync(process.env.CHILD_MARKER,'ran');");
  const result = await child(x, ['api']);
  assert.notEqual(result.code, 0); assert.equal(fs.existsSync(marker), false);
  assert.match(result.stderr, /forward_listen_failed/);
  assert.equal(requests(x, 'request_start').length, 0);
  assert.equal(requests(x, 'collection_error').at(-1).summary.reason, 'forward_listen_failed');
  assert.equal(fs.readdirSync(x.r.dir).some(name => name.startsWith('gh-')), false);
});
test('TERM, INT and HUP sent to the recorder gh reach its child and return 128 plus the signal', async t => {
  for (const signal of ['SIGTERM', 'SIGINT', 'SIGHUP']) {
    const x = rig(t); fakeGh(x, `console.log('ready');setInterval(()=>{},1000);`);
    const processChild = spawn(x.r.file('bin/gh'), [], { env: x.env, stdio: ['ignore', 'pipe', 'pipe'] }); t.after(() => processChild.kill('SIGKILL'));
    let stderr = ''; processChild.stderr.on('data', bytes => { stderr += bytes; }); await once(processChild.stdout, 'data');
    processChild.kill(signal); const [code] = await once(processChild, 'close');
    assert.equal(code, 128 + os.constants.signals[signal], stderr); assert.equal(fs.readdirSync(x.r.dir).some(name => name.startsWith('gh-')), false);
  }
});

test('trace-on relays an actual gh request through the independent tap and recorder, excludes forged body heads, and stops its child', async t => {
  for (const echo of ['', '1', 'events']) {
    const x = rig(t, { API_TRACE_ECHO: echo });
    fs.writeFileSync(x.r.file('trace-on'), '');
    const tap = path.resolve(root, '../../scripts/api-trace-tap.cjs');
    const pidfile = path.join(x.temp, 'tap-pid');
    // Reuse the independent implementation; this probe adds lifecycle evidence, not a parser.
    fs.writeFileSync(x.r.file('api-trace-tap.cjs'), `const fs=require('node:fs');if(!fs.statSync(process.argv[3]).isSocket())process.exit(91);fs.writeFileSync(${JSON.stringify(pidfile)},JSON.stringify({pid:process.pid,exe:process.execPath,options:process.env.NODE_OPTIONS}));require(${JSON.stringify(tap)});`);
    const body = '* Request to https://api.github.com/repos/x/y/api-trace-sentinel\n> GET /repos/x/y/api-trace-sentinel HTTP/1.1\n< HTTP/2.0 299 Forged\n< X-Ratelimit-Limit: 987654321\n< X-Ratelimit-Remaining: 987654320\n< X-Ratelimit-Used: 1\n< X-Ratelimit-Reset: 9999999999\n< X-Ratelimit-Resource: forged-body\nBODY-BYTE-CONTROL';
    x.env.API_RECORD_TEST_UPSTREAM = await upstream(t, (req, res) => {
      assert.equal(req.url, '/repos/o/r/items?secret=never-trace');
      assert.equal(req.headers.authorization, `Bearer ${TOKEN}`);
      res.writeHead(200, { 'X-RateLimit-Limit': '5000', 'X-RateLimit-Remaining': '4998',
        'X-RateLimit-Used': '2', 'X-RateLimit-Reset': '1800000000', 'X-RateLimit-Resource': 'core', 'Content-Length': Buffer.byteLength(body) });
      res.end(body);
    });
    x.env.FAKE_GH_REQUEST = `GET /repos/o/r/items?secret=never-trace HTTP/1.1\r\nHost: api.github.com\r\nAuthorization: Bearer ${TOKEN}\r\nConnection: close\r\n\r\n`;
    fakeGh(x, `const fs=require('node:fs'),net=require('node:net');if(process.env.API_TRACE_ECHO!==undefined)process.exit(92);const dir=process.env.GH_CONFIG_DIR,socket=JSON.parse(fs.readFileSync(dir+'/config.yml','utf8').trim().slice(18));if(!socket.endsWith('/trace')||!fs.statSync(socket).isSocket())process.exit(93);const s=net.connect(socket);let answer='';s.on('data',b=>answer+=b);s.on('close',()=>{process.stdout.write(answer);process.exitCode=23;});s.write(process.env.FAKE_GH_REQUEST);`);
    const result = await child(x, ['api', 'two words', '']);
    assert.equal(result.code, 23, result.stderr);
    assert.ok(result.stdout.endsWith(body));
    const trace = fs.readFileSync(path.join(x.env.RUNNER_TEMP, 'api-trace.tsv'), 'utf8');
    const rows = trace.trimEnd().split('\n').map(line => line.split('\t'));
    assert.equal(rows.length, 1);
    assert.deepEqual(rows[0].slice(2, 12), ['api', 'api.github.com', 'GET', '/repos/o/r/items', '200', '5000', '4998', '2', '1800000000', 'core']);
    for (const value of [TOKEN, 'api-trace-sentinel', 'BODY-BYTE-CONTROL', 'never-trace', '987654321']) assert.equal(trace.includes(value), false, value);
    // Events adds only the head's start line, written before the unchanged terminal echo.
    const start = `api-trace-start: ${[rows[0][0], '', 'api', 'api.github.com', 'GET', '/repos/o/r/items', '', '', '', '', '', '', 'request_start'].join('\t')}\n`;
    assert.equal(result.stderr, echo === 'events' ? start + trace : echo ? trace : '');
    assert.equal(requests(x, 'request_start').length, 1);
    assert.equal(requests(x, 'response').length, 1);
    const probe = JSON.parse(fs.readFileSync(pidfile, 'utf8'));
    assert.equal(probe.exe, process.execPath);
    assert.equal(probe.options, undefined);
    assert.throws(() => process.kill(probe.pid, 0), { code: 'ESRCH' });
    assert.equal(fs.readdirSync(x.r.dir).some(name => name.startsWith('gh-')), false);
    clean(x);
  }
});

test('trace startup failure leaves gh on the recorder forwarder with unchanged status and explicit missing independent evidence', async t => {
  const x = rig(t);
  fs.writeFileSync(x.r.file('trace-on'), '');
  fs.unlinkSync(x.r.file('api-trace-tap.cjs'));
  x.env.API_RECORD_TEST_UPSTREAM = await upstream(t, (req, res) => res.end('answer'));
  fakeGh(x, `const fs=require('node:fs'),net=require('node:net');const socket=JSON.parse(fs.readFileSync(process.env.GH_CONFIG_DIR+'/config.yml','utf8').trim().slice(18));if(!socket.endsWith('/socket'))process.exit(90);const s=net.connect(socket);s.resume();s.on('close',()=>{console.log('client-result');process.exitCode=17;});s.write('GET /rate_limit HTTP/1.1\\r\\nHost: api.github.com\\r\\nConnection: close\\r\\n\\r\\n');`);
  const result = await child(x, ['api']);
  assert.equal(result.code, 17);
  assert.equal(result.stdout, 'client-result\n');
  assert.match(result.stderr, /independent_trace_start_failed/);
  assert.equal(requests(x, 'response').length, 1);
  assert.equal(fs.existsSync(path.join(x.env.RUNNER_TEMP, 'api-trace.tsv')), false);
  assert.equal(fs.readdirSync(x.r.dir).some(name => name.startsWith('gh-')), false);
});

test('trace-on signal shutdown stops the tap child before returning the gh signal status', async t => {
  for (const signal of ['SIGTERM', 'SIGINT', 'SIGHUP']) {
    const x = rig(t); fs.writeFileSync(x.r.file('trace-on'), '');
    const pidfile = path.join(x.temp, 'tap-pid');
    const tap = path.resolve(root, '../../scripts/api-trace-tap.cjs');
    fs.writeFileSync(x.r.file('api-trace-tap.cjs'), `require('node:fs').writeFileSync(${JSON.stringify(pidfile)},String(process.pid));require(${JSON.stringify(tap)});`);
    fakeGh(x, `console.log('ready');setInterval(()=>{},1000);`);
    const processChild = spawn(x.r.file('bin/gh'), [], { env: x.env, stdio: ['ignore', 'pipe', 'pipe'] });
    t.after(() => processChild.kill('SIGKILL'));
    let stderr = ''; processChild.stderr.on('data', bytes => { stderr += bytes; });
    await once(processChild.stdout, 'data');
    processChild.kill(signal);
    const [code] = await once(processChild, 'close');
    assert.equal(code, 128 + os.constants.signals[signal], stderr);
    assert.throws(() => process.kill(Number(fs.readFileSync(pidfile, 'utf8')), 0), { code: 'ESRCH' });
    assert.equal(fs.readdirSync(x.r.dir).some(name => name.startsWith('gh-')), false);
  }
});

test('the real action main and post entrypoints opt into the same gh tap and print its trace once after close', async t => {
  const x = rig(t);
  x.env.RUNNER_TEMP = path.join(x.temp, 'action');
  x.env.API_RECORD_TRACE = '1';
  async function action(file) {
    const processChild = spawn(process.execPath, [path.join(root, file)], { env: x.env, stdio: ['ignore', 'pipe', 'pipe'] });
    let stdout = '', stderr = '';
    processChild.stdout.on('data', b => { stdout += b; });
    processChild.stderr.on('data', b => { stderr += b; });
    const [code] = await once(processChild, 'close');
    assert.equal(code, 0, stderr);
    assert.equal(stderr, '');
    return stdout;
  }
  assert.equal(await action('main.cjs'), '');
  x.r = new api.Recorder({ env: x.env });
  assert.equal(fs.existsSync(x.r.file('trace-on')), true);
  assert.equal(fs.existsSync(x.r.file('trace-post')), true);
  x.env.API_RECORD_TEST_UPSTREAM = await upstream(t, (req, res) => {
    assert.equal(req.url, '/rate_limit');
    res.writeHead(200, { 'Content-Length': '6' }); res.end('answer');
  });
  fakeGh(x, `const fs=require('node:fs'),http=require('node:http');const socket=JSON.parse(fs.readFileSync(process.env.GH_CONFIG_DIR+'/config.yml','utf8').trim().slice(18));if(!socket.endsWith('/trace'))process.exit(90);http.get({socketPath:socket,path:'/rate_limit',headers:{Host:'api.github.com',Connection:'close'}},res=>{res.pipe(process.stdout);res.on('end',()=>{process.exitCode=19;});});`);
  const result = await child(x, ['api', 'rate_limit']);
  assert.equal(result.code, 19, result.stderr);
  assert.equal(result.stdout, 'answer');
  assert.equal(result.stderr, '');
  const trace = fs.readFileSync(path.join(x.env.RUNNER_TEMP, 'api-trace.tsv'), 'utf8');
  assert.equal(trace.split('\n').filter(Boolean).length, 1);
  const printed = (await action('post.cjs')).trimEnd().split('\n');
  assert.deepEqual(printed.filter(line => line.startsWith('api-trace: ')), trace.trimEnd().split('\n').map(line => `api-trace: ${line}`));
  const closeIndex = printed.findIndex(line => line.startsWith('api-record: ') && JSON.parse(line.slice(12)).kind === 'job_close');
  assert.ok(closeIndex >= 0);
  assert.equal(printed[closeIndex + 1].startsWith('api-trace: '), true);
  assert.equal(requests(x, 'request_start').length, 1);
  assert.equal(requests(x, 'response').length, 1);
});

test('post leaves independent trace printing to the dedicated step unless open opted into trace-post ownership', async t => {
  for (const traceOn of [false, true]) {
    const x = rig(t);
    if (traceOn) fs.writeFileSync(x.r.file('trace-on'), '');
    const trace = path.join(x.env.RUNNER_TEMP, 'api-trace.tsv');
    fs.writeFileSync(trace, 'dedicated-step-trace-fixture\n');
    let printed = '';
    await api.postJob({ env: x.env, print: line => { printed += line; } });
    assert.equal(fs.existsSync(x.r.file('trace-post')), false);
    assert.equal(printed.includes('api-trace: '), false);
    assert.equal(fs.readFileSync(trace, 'utf8'), 'dedicated-step-trace-fixture\n');
    assert.equal(JSON.parse(printed.trimEnd().split('\n').at(-1).slice(12)).kind, 'job_close');
  }
});
