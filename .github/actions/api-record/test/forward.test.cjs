// Actual curl and Node HTTP clients against independent local upstream traces. No live GitHub,
// credentials or stand-in forwarding implementation. Run with the recorder's other Node tests.
'use strict';
const assert = require('node:assert/strict');
const { test } = require('node:test');
const fs = require('node:fs');
const crypto = require('node:crypto');
const os = require('node:os');
const path = require('node:path');
const http = require('node:http');
const net = require('node:net');
const { once } = require('node:events');
const { spawn } = require('node:child_process');
const local = require('node:module').createRequire(__filename);
const api = local('../recorder.cjs');
const { drainedChannel } = local('./channel.cjs');
const root = path.resolve(__dirname, '..');
const helper = path.resolve(root, '../../scripts/gh-read.sh');
const TOKEN = 'other-clients-fixture-token';
const SENTINEL = 'other-clients-body-must-not-be-kept';
const RATE = { 'x-ratelimit-resource': 'core', 'x-ratelimit-limit': '15000', 'x-ratelimit-remaining': '14998', 'x-ratelimit-used': '2', 'x-ratelimit-reset': '1800000000' };
function rig(t) {
  const temp = fs.mkdtempSync(path.join(process.env.TMPDIR || os.tmpdir(), 'ac-test-'));
  t.after(() => fs.rmSync(temp, { recursive: true, force: true }));
  const env = { ...process.env, RUNNER_TEMP: temp, API_RECORD_TEST: '1', API_RECORD_TEST_CHANNEL_PID: drainedChannel(t), API_RECORD_TEST_UPSTREAM: '', API_RECORD_TEST_UPSTREAM_TLS: '',
    NODE_OPTIONS: '', GH_TOKEN: '', GITHUB_TOKEN: '', GH_HOST: '', HTTP_PROXY: '', HTTPS_PROXY: '', ALL_PROXY: '', http_proxy: '', https_proxy: '', all_proxy: '', NO_PROXY: '*',
    GITHUB_REPOSITORY: 'example/project', GITHUB_REPOSITORY_ID: '42', GITHUB_WORKFLOW_REF: 'example/project/.github/workflows/test.yaml@main',
    GITHUB_EVENT_NAME: 'pull_request', GITHUB_RUN_ID: '123', GITHUB_RUN_ATTEMPT: '1', GITHUB_JOB: 'test', INPUT_MATRIX: '{}',
    'INPUT_JOB-WORKFLOW': '.github/workflows/test.yaml', 'INPUT_GITHUB-TOKEN': TOKEN };
  const r = api.openJob({ env, sourceDir: root });
  const header = path.join(temp, 'auth'); fs.writeFileSync(header, `Authorization: Bearer ${TOKEN}\n`, { mode: 0o600 });
  return { temp, env, r, header };
}
function rows(x, kind) { return x.r.rows().filter(row => row.kind === kind); }
function clean(x) {
  let printed = ''; x.r.closeLog(line => { printed += line; });
  for (const value of [TOKEN, SENTINEL, 'private=query']) {
    assert.equal(printed.includes(value), false);
    assert.equal(JSON.stringify(x.r.rows()).includes(value), false);
    for (const name of fs.readdirSync(x.r.file('requests'))) assert.equal(fs.readFileSync(x.r.file(`requests/${name}`), 'utf8').includes(value), false);
  }
}
async function upstream(t, handler, raw = false) {
  const server = raw ? net.createServer(handler) : http.createServer(handler);
  const sockets = new Set();
  server.on('connection', socket => { sockets.add(socket); socket.on('error', () => {}); socket.once('close', () => sockets.delete(socket)); });
  server.listen(0, '127.0.0.1'); await once(server, 'listening');
  t.after(() => { for (const socket of sockets) socket.destroy(); server.close(); });
  return `127.0.0.1:${server.address().port}`;
}
function child(t, x, file, args, input = '') {
  const p = spawn(file, args, { env: x.env, stdio: ['pipe', 'pipe', 'pipe'] });
  t.after(() => p.kill('SIGKILL'));
  let stdout = '', stderr = '';
  p.stdout.on('data', b => { stdout += b; }); p.stderr.on('data', b => { stderr += b; }); p.stdin.end(input);
  return once(p, 'close').then(([code, signal]) => ({ code, signal, stdout, stderr }));
}
function curl(t, x, args, input = '', header = x.header) {
  return child(t, x, 'bash', ['-c', 'source "$1"; shift; gh_read_curl "$@"', 'test', helper, header, '--', ...args], input);
}
function whenJournal(t, x, predicate) {
  return new Promise(resolve => {
    let watcher;
    const check = () => { try { if (predicate(x.r.rows())) { watcher?.close(); resolve(); } } catch { /* An append is still in progress. */ } };
    watcher = fs.watch(x.r.dir, check); t.after(() => watcher.close()); check();
  });
}

test('a request through the forwarder is recorded and reaches the upstream', { timeout: 30000 }, async t => {
  const x = rig(t), trace = [];
  x.env.API_RECORD_TEST_UPSTREAM = await upstream(t, (req, res) => {
    assert.equal(rows(x, 'request_start').length, trace.length + 1, 'start precedes upstream send');
    trace.push({ path: req.url, host: req.headers.host, authorization: req.headers.authorization, connection: req.headers.connection });
    res.writeHead(trace.length === 1 ? 200 : 404, RATE); res.end(SENTINEL);
  });
  const assets = [];
  const asset = await upstream(t, (req, res) => { assets.push({ path: req.url, authorization: req.headers.authorization }); res.end('asset'); });
  x.env.MISE_GITHUB_TOKEN = TOKEN;
  x.env.MISE_URL_REPLACEMENTS = '{"https://api.github.com":"${API_RECORD_FORWARD_URL}"}';
  const script = `const http=require('node:http'),fs=require('node:fs');
    const mapping=JSON.parse(process.env.MISE_URL_REPLACEMENTS);
    if(Object.keys(mapping).join()!=='https://api.github.com'||mapping['https://api.github.com']!==process.env.API_RECORD_FORWARD_URL)process.exit(90);
    function get(url,auth){return new Promise((resolve,reject)=>http.get(url,{headers:auth?{Authorization:'Bearer '+process.env.MISE_GITHUB_TOKEN}:{}},res=>{let body='';res.on('data',b=>body+=b);res.on('end',()=>resolve(body));}).on('error',reject));}
    (async()=>{for(const route of ['/repos/acme/jj/releases/tags/v1','/repos/acme/jj/attestations/sha256:abc'])await get(('https://api.github.com'+route).replace('https://api.github.com',mapping['https://api.github.com']),true);
    process.stdout.write(await get(process.argv[1],false)+':'+fs.readFileSync(0,'utf8'));process.stderr.write('own-stderr\\n');process.exitCode=23;})().catch(()=>process.exitCode=91);`;
  x.env.NODE_OPTIONS = `--require=${x.r.file('preload.cjs')}`;
  const result = await child(t, x, process.execPath, [x.r.file('cli.cjs'), 'forward', '--listen-env', 'API_RECORD_FORWARD_URL', '--', process.execPath, '-e', script, `http://${asset}/asset`], 'own-stdin');
  assert.equal(result.code, 23, result.stderr); assert.equal(result.stdout, 'asset:own-stdin'); assert.equal(result.stderr, 'own-stderr\n');
  assert.equal(trace.length, 2); assert.ok(trace.every(r => r.host === 'api.github.com' && r.authorization === `Bearer ${TOKEN}` && r.connection === 'close'));
  assert.deepEqual(assets, [{ path: '/asset', authorization: undefined }]);
  assert.deepEqual(rows(x, 'response').map(r => [r.status, r.route, r.rate_remaining]), [['200', '/repos/{owner}/{repo}/releases/tags/{tag}', '14998'], ['404', '/repos/{owner}/{repo}/attestations/{subject_digest}', '14998']]);
  assert.ok(rows(x, 'response').every(r => r.budget_owner_id === '42' && r.client === 'mise'));
  assert.equal(x.env.MISE_URL_REPLACEMENTS, '{"https://api.github.com":"${API_RECORD_FORWARD_URL}"}'); clean(x);
});

test('forward without ready runs the original command with its args, stdin, status and no replacement', { timeout: 15000 }, async t => {
  const x = rig(t); fs.unlinkSync(x.r.file('ready'));
  x.env.MISE_URL_REPLACEMENTS = '{"https://api.github.com":"${API_RECORD_FORWARD_URL}"}';
  const script = `const fs=require('node:fs');process.stdout.write(JSON.stringify([process.argv.slice(1),fs.readFileSync(0,'utf8'),process.env.MISE_URL_REPLACEMENTS??null,process.env.API_RECORD_FORWARD_URL??null]));process.stderr.write('err');process.exitCode=17;`;
  const result = await child(t, x, process.execPath, [x.r.file('cli.cjs'), 'forward', '--listen-env', 'API_RECORD_FORWARD_URL', '--', process.execPath, '-e', script, 'two words', ''], 'stdin');
  assert.equal(result.code, 17); assert.equal(result.stderr, 'err'); assert.deepEqual(JSON.parse(result.stdout), [['two words', ''], 'stdin', null, null]); assert.equal(rows(x, 'request_start').length, 0);
});

test('forward validates unsupported HTTPS proxy configuration before either child route and preserves collection-only fallback', async t => {
  for (const fixed of [false, true]) {
    for (const allocation of [undefined, '', '100']) {
      const x = rig(t);
      x.env.HTTPS_PROXY = 'http://' + ['fixture-a', 'fixture-b'].join(':') + '@127.0.0.1:9';
      if (allocation === undefined) delete x.env.API_ALLOCATION; else x.env.API_ALLOCATION = allocation;
      const marker = path.join(x.temp, 'child-ran');
      const script = `const fs=require('node:fs');fs.writeFileSync(${JSON.stringify(marker)},'ran');console.log(JSON.stringify([process.argv.slice(1),fs.readFileSync(0,'utf8'),process.env.API_RECORD_FORWARD_URL??null]));process.exitCode=17;`;
      const route = fixed ? ['--listen', '127.0.0.1:0', '--env', 'API_RECORD_FORWARD_URL'] : ['--listen-env', 'API_RECORD_FORWARD_URL'];
      const result = await child(t, x, process.execPath, [x.r.file('cli.cjs'), 'forward', ...route, '--', process.execPath, '-e', script, 'two words', ''], 'stdin');
      if (allocation === undefined) {
        assert.equal(result.code, 17);
        assert.deepEqual(JSON.parse(result.stdout), [['two words', ''], 'stdin', null]);
        assert.equal(fs.existsSync(marker), true);
      } else {
        assert.notEqual(result.code, 0);
        assert.equal(fs.existsSync(marker), false);
      }
      assert.match(result.stderr, /forward_listen_failed/);
      assert.equal(result.stderr.includes('proxy-fixture-pass'), false);
      assert.equal(rows(x, 'request_start').length, 0);
      assert.equal(rows(x, 'collection_error').at(-1).summary.reason, 'forward_listen_failed');
      clean(x);
    }
  }
});

test('curl retains its retry count, backoff and Retry-After and counts answered attempts with -D', { timeout: 30000 }, async t => {
  const x = rig(t), trace = [];
  x.env.API_RECORD_TEST_UPSTREAM = await upstream(t, (req, res) => {
    assert.equal(rows(x, 'request_start').length, trace.length + 1);
    trace.push({ at: process.hrtime.bigint(), auth: req.headers.authorization, connection: req.headers.connection });
    res.writeHead(trace.length === 1 ? 503 : 200, { ...RATE, ...(trace.length === 1 ? { 'retry-after': '1' } : {}) }); res.end(SENTINEL);
  });
  const dump = path.join(x.temp, 'answers');
  const result = await curl(t, x, ['-sS', '--fail', '--connect-timeout', '0.5', '--max-time', '10', '--retry', '1', '--retry-all-errors', '-D', dump, 'https://api.github.com/repos/acme/repo/releases?private=query']);
  assert.equal(result.code, 0, result.stderr); assert.equal(result.stdout, SENTINEL);
  assert.equal(trace.length, 2); assert.ok(trace[1].at - trace[0].at >= 1000000000n, 'curl waits for Retry-After');
  assert.ok(trace.every(r => r.auth === `Bearer ${TOKEN}` && r.connection === 'close'));
  assert.equal((fs.readFileSync(dump, 'utf8').match(/^HTTP\//gm) || []).length, 2);
  assert.deepEqual(rows(x, 'response').map(r => r.status), ['503', '200']);
  for (const row of rows(x, 'response')) { assert.equal(row.rate_resource, 'core'); assert.equal(row.rate_limit, '15000'); assert.equal(row.rate_remaining, '14998'); assert.equal(row.rate_used, '2'); assert.equal(row.rate_reset, '1800000000'); }
  clean(x);
});

test('curl records a refused connect then retries, with no answered-attempt head for the refusal', { timeout: 30000 }, async t => {
  const x = rig(t);
  // Hold the port bound but not listening until the first error row: no port is freed for a
  // neighbour to take, and the retry reaches a real independent server on the same socket.
  const script = `import socket,sys,json
s=socket.socket();s.bind(('127.0.0.1',0));print(s.getsockname()[1],flush=True)
sys.stdin.readline();s.listen();c,_=s.accept();data=b''
while b'\\r\\n\\r\\n' not in data:data+=c.recv(65536)
print(json.dumps({'connection_close':b'Connection: close' in data}),flush=True)
c.sendall(b'HTTP/1.1 200 OK\\r\\nContent-Length: 2\\r\\nConnection: close\\r\\n\\r\\nok');c.close();s.close()`;
  const server = spawn('python3', ['-u', '-c', script], { env: x.env, stdio: ['pipe', 'pipe', 'pipe'] }); t.after(() => server.kill('SIGKILL'));
  const ended = once(server, 'close');
  let output = '', error = ''; server.stdout.on('data', b => { output += b; }); server.stderr.on('data', b => { error += b; });
  await once(server.stdout, 'data'); x.env.API_RECORD_TEST_UPSTREAM = `127.0.0.1:${output.trim()}`;
  const failed = whenJournal(t, x, all => all.some(r => r.kind === 'response' && r.status === null));
  const dump = path.join(x.temp, 'answers');
  const answer = curl(t, x, ['-sS', '--connect-timeout', '0.5', '--max-time', '10', '--retry', '1', '--retry-all-errors', '-D', dump, 'https://api.github.com/rate_limit']);
  await Promise.race([failed, answer.then(result => { throw new Error(`curl exited before its error row: ${result.code}: ${result.stderr}`); })]);
  server.stdin.end('\n');
  const result = await answer; const [serverCode] = await ended;
  assert.equal(serverCode, 0, error); assert.equal(result.code, 0, result.stderr); assert.equal(result.stdout, 'ok');
  assert.equal(JSON.parse(output.trim().split('\n')[1]).connection_close, true);
  assert.equal(rows(x, 'request_start').length, 2); assert.deepEqual(rows(x, 'response').map(r => r.status), [null, '200']);
  assert.equal((fs.readFileSync(dump, 'utf8').match(/^HTTP\//gm) || []).length, 1);
});

test('curl records a reset then retries, with Connection: close on each relayed head', { timeout: 30000 }, async t => {
  const x = rig(t), trace = [];
  x.env.API_RECORD_TEST_UPSTREAM = await upstream(t, (req, res) => {
    trace.push(req.headers.connection);
    if (trace.length === 1) { req.socket.destroy(); return; }
    res.end('recovered');
  });
  const result = await curl(t, x, ['-sS', '--connect-timeout', '1', '--max-time', '10', '--retry', '1', '--retry-all-errors', 'https://api.github.com/rate_limit']);
  assert.equal(result.code, 0, result.stderr); assert.equal(result.stdout, 'recovered'); assert.deepEqual(trace, ['close', 'close']);
  assert.equal(rows(x, 'request_start').length, 2); assert.deepEqual(rows(x, 'response').map(r => r.status), [null, '200']);
});

test('curl connect-timeout bounds upstream TLS setup and each timeout is an error row retried by curl', { timeout: 30000 }, async t => {
  const x = rig(t); let hellos = 0;
  x.env.API_RECORD_TEST_UPSTREAM = await upstream(t, socket => { socket.once('data', data => { assert.equal(data[0], 0x16); hellos++; }); }, true);
  x.env.API_RECORD_TEST_UPSTREAM_TLS = '1';
  const result = await curl(t, x, ['-sS', '--connect-timeout', '0.1', '--max-time', '10', '--retry', '1', '--retry-all-errors', 'https://api.github.com/rate_limit']);
  assert.equal(result.code, 52, result.stderr); assert.equal(hellos, 2);
  assert.equal(rows(x, 'request_start').length, 2); assert.deepEqual(rows(x, 'response').map(r => r.status), [null, null]);
});

test('curl keeps POST stdin and response stdout, and curl errors keep their status and stderr', { timeout: 15000 }, async t => {
  const x = rig(t); let body = '';
  x.env.API_RECORD_TEST_UPSTREAM = await upstream(t, (req, res) => { req.on('data', b => { body += b; }); req.on('end', () => { res.writeHead(418); res.end('answer'); }); });
  const result = await curl(t, x, ['-sS', '--data-binary', '@-', '-o', '-', 'https://api.github.com/repos/acme/repo/releases'], 'caller-stdin');
  assert.equal(body, 'caller-stdin'); assert.equal(result.stdout, 'answer'); assert.equal(result.code, 0);
  const refused = await curl(t, x, ['-sS', '--fail', 'https://api.github.com/rate_limit']); assert.equal(refused.code, 22); assert.match(refused.stderr, /418/);
  assert.deepEqual(rows(x, 'response').map(r => r.status), ['418', '418']);
});

test('curl sends a non-API host unrecorded and runs alone without ready', { timeout: 15000 }, async t => {
  const x = rig(t), trace = [];
  const address = await upstream(t, (req, res) => { trace.push([req.url, req.headers.authorization]); res.end('asset'); });
  for (const ready of [true, false]) {
    if (!ready) fs.unlinkSync(x.r.file('ready'));
    const result = await curl(t, x, ['-sS', `http://${address}/asset`], '', '');
    assert.equal(result.code, 0, result.stderr); assert.equal(result.stdout, 'asset');
  }
  assert.deepEqual(trace, [['/asset', undefined], ['/asset', undefined]]); assert.equal(rows(x, 'request_start').length, 0);
});

test('curl refuses an unrecorded covered child under an allocation, including empty, but preserves other URLs and collection-only stdio', { timeout: 30000 }, async t => {
  for (const missing of ['ready', 'node', 'cli.cjs', 'runtime-unset']) {
    const x = rig(t);
    if (missing === 'ready') fs.unlinkSync(x.r.file('ready'));
    else if (missing === 'runtime-unset') delete x.env.RUNNER_TEMP;
    else fs.renameSync(x.r.file(missing), x.r.file(`${missing}.unavailable`));
    const marker = path.join(x.temp, 'curl-child');
    const bin = path.join(x.temp, 'real-bin');
    fs.mkdirSync(bin);
    fs.writeFileSync(path.join(bin, 'curl'), `#!${process.execPath}\nlet input='';process.stdin.on('data',b=>input+=b);process.stdin.on('end',()=>{require('node:fs').writeFileSync(${JSON.stringify(marker)},JSON.stringify({args:process.argv.slice(2),input}));console.log('curl-output');console.error('curl-stderr');process.exitCode=23;});\n`, { mode: 0o700 });
    x.env.PATH = `${bin}:${x.env.PATH}`;
    for (const allocation of [undefined, '', '100']) {
      if (allocation === undefined) delete x.env.API_ALLOCATION;
      else x.env.API_ALLOCATION = allocation;
      for (const [url, covered] of [
        ['https://api.github.com/rate_limit', true],
        ['http://uploads.github.com/repos/o/r/releases/1/assets', true],
        ['HTTPS://API.GITHUB.COM:443/rate_limit', true],
        ['https://user@uploads.github.com:443/repos/o/r/releases/1/assets', true],
        ['https://github.com/asset', false],
        ['http://127.0.0.1:9/asset', false],
        ['https://api.github.com.example.invalid/asset', false],
        ['ftp://api.github.com/asset', false],
      ]) {
        const args = ['-sS', '--data-binary', '@-', '--max-time', '2', url];
        const result = await curl(t, x, args, 'caller-input');
        if (covered && allocation !== undefined) {
          assert.notEqual(result.code, 0, `${missing}: ${url}`);
          assert.equal(fs.existsSync(marker), false, `${missing}: ${url}: no allocated child starts`);
          assert.match(result.stderr, /API_ALLOCATION/, url);
        } else {
          assert.equal(result.code, 23, `${missing}: ${url}: ${result.stderr}`);
          assert.equal(result.stdout, 'curl-output\n', url);
          assert.equal(result.stderr, 'curl-stderr\n', url);
          assert.deepEqual(JSON.parse(fs.readFileSync(marker, 'utf8')), { args: ['-H', `@${x.header}`, ...args], input: 'caller-input' }, url);
          fs.unlinkSync(marker);
        }
      }
    }
  }
});

test('curl refuses --location and -L before any request, including without ready', { timeout: 15000 }, async t => {
  const x = rig(t); let count = 0;
  const address = await upstream(t, (_req, res) => { count++; res.end('wrong'); });
  for (const flag of ['--location', '-L', '-sSL', '--location-trusted']) {
    const result = await curl(t, x, [flag, `http://${address}/asset`]); assert.equal(result.code, 2); assert.match(result.stderr, /--location is not supported/);
  }
  fs.unlinkSync(x.r.file('ready'));
  const result = await curl(t, x, ['--location', `http://${address}/asset`]); assert.equal(result.code, 2); assert.equal(count, 0); assert.equal(rows(x, 'request_start').length, 0);
});

const FORWARD_ENV = 'API_RECORD_TEST_FORWARD';
const TOKEN_ENV = 'API_RECORD_TEST_FORWARD_TOKEN';
const TAG = '/repos/acme/jj/releases/tags/v1';
const ATTESTATION = '/repos/acme/jj/attestations/sha256:abc';
const CLIENT = `const http=require('node:http'),fs=require('node:fs');
const requests=JSON.parse(process.argv[1]),out=process.argv[2],named=process.env.${FORWARD_ENV};
const send=r=>new Promise((resolve,reject)=>{
  const base=new URL(named),q=http.request({host:base.hostname,port:base.port,method:r.method,path:r.path,
    headers:{...(r.host?{Host:r.host}:{}),...(r.authorization?{Authorization:r.authorization}:{})}},
    res=>{res.resume();res.on('end',()=>resolve(res.statusCode));});
  q.on('error',reject);q.end();});
(async()=>{const statuses=[];if(named)for(const r of requests){
  if(r.wait)await new Promise(s=>setTimeout(s,r.wait));statuses.push(await send(r));}
  fs.writeFileSync(out,JSON.stringify({env:process.env,statuses}));})().catch(()=>{process.exitCode=91;});`;
async function forwarded(t, x, requests, { listen = '127.0.0.1:0' } = {}) {
  x.env[TOKEN_ENV] = TOKEN;
  const out = path.join(x.temp, `client-${crypto.randomUUID()}.json`);
  const result = await child(t, x, process.execPath, [x.r.file('cli.cjs'), 'forward',
    '--listen', listen, '--env', FORWARD_ENV, '--', process.execPath, '-e', CLIENT, JSON.stringify(requests), out]);
  return { ...result, client: fs.existsSync(out) ? JSON.parse(fs.readFileSync(out, 'utf8')) : null };
}
async function seen(t, x) {
  const trace = [];
  x.env.API_RECORD_TEST_UPSTREAM = await upstream(t, (req, res) => {
    trace.push({ method: req.method, path: req.url, host: req.headers.host, authorization: req.headers.authorization });
    res.writeHead(200, RATE); res.end(SENTINEL);
  });
  return trace;
}

test('a fixed listen address serves the whole command and sets the variable only while it listens', { timeout: 30000 }, async t => {
  const x = rig(t), trace = await seen(t, x);
  x.env[FORWARD_ENV] = 'http://127.0.0.1:1';
  const result = await forwarded(t, x, [{ method: 'GET', path: TAG }, { method: 'GET', path: ATTESTATION, wait: 300 }]);
  assert.equal(result.code, 0, result.stderr); assert.equal(result.stdout, '');
  const named = result.client.env[FORWARD_ENV];
  assert.match(named, /^http:\/\/127\.0\.0\.1:[1-9][0-9]*$/);
  assert.deepEqual(result.client.statuses, [200, 200]);
  assert.deepEqual(trace.map(r => [r.path, r.host]), [[TAG, 'api.github.com'], [ATTESTATION, 'api.github.com']]);
  assert.deepEqual(rows(x, 'response').map(r => [r.route, r.client]),
    [['/repos/{owner}/{repo}/releases/tags/{tag}', 'mise'], ['/repos/{owner}/{repo}/attestations/{subject_digest}', 'mise']]);
  const socket = net.connect(Number(new URL(named).port), '127.0.0.1');
  const [error] = await once(socket, 'error'); assert.equal(error.code, 'ECONNREFUSED');
  assert.equal(rows(x, 'collection_error').length, 0); clean(x);
});

test('a port that already answers writes a collection_error and runs the child without the variable', { timeout: 30000 }, async t => {
  const x = rig(t), trace = await seen(t, x);
  const held = net.createServer(socket => socket.destroy());
  held.listen(0, '127.0.0.1'); await once(held, 'listening'); t.after(() => held.close());
  x.env[FORWARD_ENV] = 'http://127.0.0.1:1';
  const result = await forwarded(t, x, [{ method: 'GET', path: TAG }], { listen: `127.0.0.1:${held.address().port}` });
  assert.equal(result.code, 0, result.stderr);
  assert.equal(FORWARD_ENV in result.client.env, false); assert.equal(TOKEN_ENV in result.client.env, false);
  assert.deepEqual(result.client.statuses, []); assert.deepEqual(trace, []);
  assert.deepEqual(rows(x, 'collection_error').map(r => r.summary.reason), ['forward_listen_failed']);
  assert.equal(rows(x, 'request_start').length, 0); clean(x);
});

test('with API_ALLOCATION set, a failed listen refuses the child', { timeout: 30000 }, async t => {
  for (const ready of [true, false]) {
    const x = rig(t), trace = await seen(t, x);
    const held = net.createServer(socket => socket.destroy());
    held.listen(0, '127.0.0.1'); await once(held, 'listening'); t.after(() => held.close());
    x.env.API_ALLOCATION = '100';
    if (!ready) fs.unlinkSync(x.r.file('ready'));
    const result = await forwarded(t, x, [{ method: 'GET', path: TAG }], { listen: `127.0.0.1:${held.address().port}` });
    assert.notEqual(result.code, 0); assert.equal(result.client, null); assert.deepEqual(trace, []);
    assert.match(result.stderr, ready ? /forward_listen_failed/ : /recorder_unavailable/);
    assert.equal(rows(x, 'request_start').length, 0);
  }
});

test('a request that carries its own Authorization header is forwarded unchanged', async t => {
  const x = rig(t), trace = await seen(t, x);
  const result = await forwarded(t, x, [{ method: 'GET', path: TAG, authorization: 'Bearer its-own-credential' }]);
  assert.equal(result.code, 0, result.stderr);
  assert.equal(trace[0].authorization, 'Bearer its-own-credential');
  assert.equal(rows(x, 'request_start')[0].budget_owner_id, 'unmatched-credential'); clean(x);
});

test('other hosts, POST, HEAD and unlisted same-host routes receive no added token', async t => {
  const x = rig(t), trace = await seen(t, x);
  const result = await forwarded(t, x, [
    { method: 'GET', path: TAG, host: 'uploads.github.com' },
    { method: 'GET', path: TAG, host: 'example.invalid' },
    { method: 'POST', path: TAG }, { method: 'HEAD', path: ATTESTATION },
    { method: 'GET', path: '/repos/acme/jj/collaborators' }, { method: 'GET', path: TAG }]);
  assert.equal(result.code, 0, result.stderr);
  assert.deepEqual(trace.map(r => r.authorization), [undefined, undefined, undefined, undefined, undefined, `Bearer ${TOKEN}`]);
  assert.equal(rows(x, 'request_start').length, 5); clean(x);
});

test('the token appears in no record, no log line and no environment of the child', async t => {
  const x = rig(t), trace = await seen(t, x);
  const result = await forwarded(t, x, [{ method: 'GET', path: TAG }, { method: 'GET', path: ATTESTATION }]);
  assert.equal(result.code, 0, result.stderr);
  assert.deepEqual(trace.map(r => r.authorization), [`Bearer ${TOKEN}`, `Bearer ${TOKEN}`]);
  assert.equal(TOKEN_ENV in result.client.env, false);
  for (const text of [JSON.stringify(result.client.env), result.stdout, result.stderr, fs.readFileSync(x.r.file('journal.jsonl'), 'utf8')]) assert.equal(text.includes(TOKEN), false);
  assert.deepEqual(rows(x, 'request_start').map(r => [r.budget_owner_kind, r.budget_owner_id]),
    [['actions_repository', '42'], ['actions_repository', '42']]); clean(x);
});
