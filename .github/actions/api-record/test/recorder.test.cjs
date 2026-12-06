// Contract-v4 producer checks. All children opt out of the real Runner.Worker channel.
// Run: node --test '.github/actions/api-record/test/*.test.cjs'
'use strict';

const assert = require('node:assert/strict');
const { test } = require('node:test');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const crypto = require('node:crypto');
const http = require('node:http');
const zlib = require('node:zlib');
const { spawn, spawnSync } = require('node:child_process');
const { once } = require('node:events');
const local = require('node:module').createRequire(__filename);
const api = local('../recorder.cjs');
const root = path.resolve(__dirname, '..');
const fixtures = path.join(root, 'testdata');

// Written from the contract's table, independently of the implementation's column list.
const columns = `schema_version observation_id kind repository repository_id workflow_path workflow_revision event_name run_id run_attempt run_attempt_started_at job_instance_id job_key job_name matrix runner_name job_started_at step_key client request_seq method api_host route request_started_at request_offset_ns response_at response_offset_ns status budget_owner_kind budget_owner_id rate_resource rate_limit rate_remaining rate_used rate_reset graphql_cost charge_class charged_units charge_upper_bound charge_basis content_creation summary written_at`.split(' ');
const ints = new Set('schema_version run_attempt request_seq request_offset_ns response_offset_ns status rate_limit rate_remaining rate_used rate_reset graphql_cost charged_units charge_upper_bound'.split(' '));
const times = new Set('run_attempt_started_at job_started_at request_started_at response_at written_at'.split(' '));
const TOKEN = 'synthetic-credential-must-not-escape';
const REQUEST = 'request-body-must-not-escape';
const ANSWER = 'answer-body-must-not-escape';

function rig(t, extra = {}) {
  const temp = fs.mkdtempSync(path.join(process.env.TMPDIR || os.tmpdir(), 'api-record-test-'));
  t.after(() => fs.rmSync(temp, { recursive: true, force: true }));
  const env = { ...process.env, API_RECORD_TEST: '1', API_RECORD_TEST_CHANNEL_PID: '', RUNNER_TEMP: temp,
    GITHUB_REPOSITORY: 'example/project', GITHUB_REPOSITORY_ID: '42', GITHUB_WORKFLOW_REF: 'example/project/.github/workflows/caller.yaml@refs/heads/main',
    GITHUB_WORKFLOW_SHA: '0123456789abcdef', GITHUB_EVENT_NAME: 'pull_request', GITHUB_RUN_ID: '123', GITHUB_RUN_ATTEMPT: '2', GITHUB_JOB: 'build',
    RUNNER_NAME: 'test-runner', GITHUB_ACTION: 'sending-step', INPUT_MATRIX: '{"z":2,"a":1}', 'INPUT_JOB-WORKFLOW': '.github/workflows/reusable.yaml',
    'INPUT_GITHUB-TOKEN': TOKEN, INPUT_PROVIDER: '', 'INPUT_SERVICE-ACCOUNT': '', INPUT_TABLE: '', ACTIONS_ID_TOKEN_REQUEST_URL: '', ...extra };
  const recorder = api.openJob({ env, sourceDir: root, startUploader: false });
  return { temp, env, recorder, dir: path.join(temp, 'api-record') };
}
function tableRig(t, extra = {}) { return rig(t, { INPUT_PROVIDER: 'example', 'INPUT_SERVICE-ACCOUNT': 'example', INPUT_TABLE: 'example', ACTIONS_ID_TOKEN_REQUEST_URL: 'https://oidc.invalid', ...extra }); }
function start(r, more = {}) {
  return r.start({ method: 'GET', url: 'https://api.github.com/repos/example/project/actions/runs/17/jobs?q=private', client: 'node', authorization: `Bearer ${TOKEN}`, ...more });
}
function response(r, seq, more = {}) {
  return r.response(seq, { status: 200, headers: { 'X-RateLimit-Resource': 'core', 'X-RateLimit-Limit': '15000', 'X-RateLimit-Remaining': '14999', 'X-RateLimit-Used': '1', 'X-RateLimit-Reset': '1800000000' }, ...more });
}
function rows(r) { return r.rows(); }
function outputRows(text) { return text.split('\n').slice(0, -1).filter(x => x.startsWith('api-record: ')).map(x => JSON.parse(x.slice(12))); }
function close(r) { let text = ''; const row = r.closeLog(line => { text += line; }); return { row, text, rows: outputRows(text) }; }
function noSentinels(text) { for (const value of [TOKEN, REQUEST, ANSWER]) assert.equal(text.includes(value), false, 'a credential or body escaped'); }
function readVector(name, suffix = 'input.json') { return fs.readFileSync(path.join(fixtures, 'canonical', `${name}.${suffix}`), 'utf8'); }
async function server(t, handler) {
  const s = http.createServer(handler); s.listen(0, '127.0.0.1'); await once(s, 'listening');
  t.after(() => { s.closeAllConnections(); s.close(); });
  return `http://127.0.0.1:${s.address().port}/insertAll`;
}
function writer(r, transport, more = {}) { return new api.InsertAllWriter(r, transport, { retryMs: 0, maxAttempts: 2, ...more }); }
async function testChannel(t) {
  // Node's stdio:'pipe' is a socketpair on Linux. A shell pipeline supplies a real FIFO.
  const sink = spawn('bash', ['-c', '"$1" -e \'process.stdout.write(String(process.pid)+"\\n");process.stdin.resume()\' | cat; exit "${PIPESTATUS[0]}"', 'api-record-channel', process.execPath], { detached: true, stdio: ['pipe', 'pipe', 'pipe'] });
  t.after(() => { try { process.kill(-sink.pid, 'SIGTERM'); } catch { /* Already gone. */ } });
  let seen = ''; sink.stdout.on('data', b => { seen += b; });
  while (!seen.includes('\n')) await once(sink.stdout, 'data');
  return { pid: Number(seen.split('\n', 1)[0]), stdout: sink.stdout, text: () => seen };
}

// List 3: every state/event row is a named test, including the channel before other log tests.
test("in log mode each line reaches the step's output pipe as its record is made, whatever the caller captures", { timeout: 30000 }, async t => {
  const sink = await testChannel(t);
  const x = rig(t, { API_RECORD_TEST_CHANNEL_PID: String(sink.pid) });
  const script = `const r=require(${JSON.stringify(path.join(root, 'recorder.cjs'))});const x=new r.Recorder();console.log(x.start({method:'GET',url:'https://api.github.com/rate_limit',client:'go'}));console.error('caller-error');`;
  const child = spawn(process.execPath, ['-e', script], { env: x.env, stdio: ['ignore', 'pipe', 'pipe'] });
  let stdout = '', stderr = ''; child.stdout.on('data', b => { stdout += b; }); child.stderr.on('data', b => { stderr += b; });
  const [code] = await once(child, 'exit'); assert.equal(code, 0); assert.equal(stdout, '1\n'); assert.equal(stderr, 'caller-error\n');
  // The pipe's data event can be delivered after the writer's exit event.
  while (outputRows(sink.text()).length < 2) await once(sink.stdout, 'data');
  assert.deepEqual(outputRows(sink.text()).map(r => r.kind), ['job_open', 'request_start']);
  assert.equal(fs.readFileSync(path.join(x.dir, 'printed.txt'), 'utf8').trim().split('\n').length, 2);
});
test('no job + main part runs: open written locally, ready written', t => {
  const x = rig(t); assert.deepEqual(rows(x.recorder).map(r => r.kind), ['job_open']);
  assert.equal(fs.existsSync(path.join(x.dir, 'ready')), true);
  assert.equal(fs.statSync(x.dir).mode & 0o777, 0o700);
  assert.equal(fs.statSync(path.join(x.dir, 'credential.sha256')).mode & 0o777, 0o600);
  assert.equal(fs.readFileSync(path.join(x.dir, 'credential.sha256'), 'utf8').trim(), crypto.createHash('sha256').update(TOKEN).digest('hex'));
  assert.equal(fs.realpathSync(path.join(x.dir, 'node')), fs.realpathSync(process.execPath));
  assert.equal(fs.readFileSync(path.join(x.dir, 'recorder.cjs'), 'utf8'), fs.readFileSync(path.join(root, 'recorder.cjs'), 'utf8'));
  assert.equal(fs.existsSync(path.join(x.dir, 'real-gh')), true);
});
test('open + request start: start written locally under the lock, number n', t => {
  const { recorder: r } = rig(t); assert.equal(start(r), '1'); assert.equal(rows(r)[1].observation_id, `${r.context.job_instance_id}/1/start`);
});
test('start n + answer headers, then answer end: response n written at the end', t => {
  const { recorder: r } = rig(t); const n = start(r); const headersAt = '2026-12-06T01:02:03.123456789Z';
  assert.equal(rows(r).length, 2); response(r, n, { responseAt: headersAt });
  assert.equal(rows(r)[2].response_at, '2026-12-06T01:02:03.123456Z');
});
test('start n + transport error: response n with status null', t => {
  const { recorder: r } = rig(t); const n = start(r); r.error(n); const row = rows(r).at(-1);
  assert.equal(row.status, null); assert.equal(row.response_at, null); assert.equal(row.response_offset_ns, null);
});
test('start n + process killed: start n stays alone; the close counts it', async t => {
  const x = rig(t); const child = spawn(process.execPath, ['-e', `const api=require(${JSON.stringify(path.join(root, 'recorder.cjs'))});new api.Recorder().start({method:'GET',url:'https://api.github.com/rate_limit',client:'node'});process.stdout.write('started\\n');process.stdin.resume();`], { env: x.env, stdio: ['pipe', 'pipe', 'pipe'] });
  await once(child.stdout, 'data'); child.kill('SIGKILL'); await once(child, 'exit');
  const c = close(x.recorder).row; assert.equal(c.summary.expected_request_count, '1'); assert.equal(c.summary.response_count, '0');
});
test('local row (table mode) + insertAll 200, not in insertErrors: acknowledged', async t => {
  const { recorder: r } = tableRig(t); await writer(r, async () => ({ status: 200, body: {} })).flush();
  assert.equal(r.pending().length, 0); assert.equal(r.acknowledged().size, 1);
});
test('local row + insertAll 200 naming its index: still pending, resent with the same id', async t => {
  const { recorder: r } = tableRig(t); start(r); const batches = [];
  await writer(r, async b => { batches.push(b); return { status: 200, body: batches.length === 1 ? { insertErrors: [{ index: 1, errors: [{ reason: 'invalid' }] }] } : {} }; }).flush();
  assert.equal(batches.length, 2); assert.equal(batches[1].rows.length, 1);
  assert.equal(batches[1].rows[0].insertId, batches[0].rows[1].insertId); assert.equal(r.pending().length, 0);
});
test('local row + insertAll 5xx or no answer: still pending, resent; after the bound, a collection_error', async t => {
  const { recorder: r } = tableRig(t); let attempts = 0;
  await writer(r, async () => { if (++attempts === 1) return { status: 503, body: {} }; throw new Error(TOKEN); }).flush();
  assert.equal(attempts, 2); assert.equal(rows(r).at(-1).kind, 'collection_error'); assert.equal(r.pending().length, 2);
  noSentinels(JSON.stringify(rows(r)));
});
test("local row + uploader killed: pending; listed in the close's unacknowledged_ids", async t => {
  const x = tableRig(t); const endpoint = await server(t, () => {});
  const child = spawn(process.execPath, [path.join(root, 'recorder.cjs'), 'upload'], { env: { ...x.env, API_RECORD_TEST_INSERT_URL: endpoint }, stdio: ['ignore', 'pipe', 'pipe'] });
  await once(child.stdout, 'data'); child.kill('SIGKILL'); await once(child, 'exit');
  const c = await x.recorder.closeTable(async () => ({ status: 503, body: {} }), { maxAttempts: 1, retryMs: 0, print: () => {} });
  assert.ok(c.summary.unacknowledged_ids.includes(`${x.recorder.context.job_instance_id}/open`));
});
test('pending rows + post part: flush, then close over the acknowledged rows', async t => {
  const { recorder: r } = tableRig(t); const n = start(r); response(r, n); const sent = [];
  const c = await r.closeTable(async b => { sent.push(b); return { status: 200, body: {} }; }, { print: () => {}, retryMs: 0 });
  assert.deepEqual(c.summary.unacknowledged_ids, []); assert.equal(c.summary.observation_digest, api.digest(rows(r).slice(0, -1)));
  assert.equal(sent.at(-1).rows.at(-1).json.kind, 'job_close');
});
test('any + post part skipped (force-cancel): no close; the reading reads the job incomplete', t => {
  const { recorder: r } = rig(t); start(r); assert.equal(rows(r).some(r => r.kind === 'job_close'), false);
});
test('any + a channel write that fails or finds no pipe: the record stays unprinted in the journal; the post part prints it before the close', async t => {
  const x = rig(t); const file = path.join(x.temp, 'redirected'); const fd = fs.openSync(file, 'w');
  const sink = spawn(process.execPath, ['-e', 'process.stdin.resume()'], { stdio: ['pipe', fd, 'ignore'] }); fs.closeSync(fd); t.after(() => sink.kill());
  x.recorder.env.API_RECORD_TEST_CHANNEL_PID = String(sink.pid); start(x.recorder);
  assert.equal(fs.readFileSync(file, 'utf8'), ''); const c = close(x.recorder);
  assert.deepEqual(c.rows.map(r => r.kind), ['job_open', 'request_start', 'job_close']);
  assert.equal(c.row.summary.observation_digest, api.digest(c.rows.slice(0, -1)));
});
test('lock held + holder gone for more than 10 s: taken over, collection_error written', t => {
  const x = rig(t); const lock = path.join(x.dir, 'sequence.lock');
  fs.writeFileSync(lock, JSON.stringify({ pid: 2147483647, token: 'gone' })); const old = new Date(Date.now() - 11000); fs.utimesSync(lock, old, old);
  assert.equal(start(x.recorder), '1'); assert.equal(rows(x.recorder)[1].summary.reason, 'stale_lock_taken_over');
});

// Requirement trace and List 4.
test('only api.github.com and uploads.github.com are GitHub hosts', t => {
  const { recorder: r } = rig(t);
  for (const host of ['github.localhost', '127.0.0.1', 'api.github.com.example', 'github.com']) assert.equal(start(r, { url: `https://${host}/repos/a/b` }), null);
  assert.equal(start(r, { url: 'https://API.GITHUB.COM/rate_limit' }), '1'); assert.equal(start(r, { url: 'https://uploads.github.com/repos/a/b/releases/7/assets' }), '2');
});
test("every row carries each of the contract's columns, with its type and nullability", t => {
  const { recorder: r } = rig(t); const n = start(r); response(r, n); r.collectionError('test_failure'); close(r);
  for (const row of rows(r)) {
    assert.deepEqual(Object.keys(row).sort(), [...columns].sort());
    for (const [key, value] of Object.entries(row)) {
      if (value === null) continue;
      if (ints.has(key)) assert.match(value, /^(0|-?[1-9][0-9]*)$/);
      else if (times.has(key)) assert.match(value, /^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{6}Z$/);
      else if (key === 'content_creation') assert.equal(typeof value, 'boolean');
      else if (key === 'matrix' || key === 'summary') assert.equal(typeof value, 'object');
      else assert.equal(typeof value, 'string', key);
    }
    assert.equal(row.schema_version, '1'); assert.equal(row.run_attempt_started_at, null); assert.equal(row.job_name, null);
  }
  assert.throws(() => api.logical({ kind: 'job_open' }), /required/);
});
test('each route of routes.tsv normalizes to its form', () => {
  const lines = fs.readFileSync(path.join(fixtures, 'routes.tsv'), 'utf8').trim().split('\n').filter(x => !x.startsWith('#'));
  assert.ok(lines.length > 35);
  for (const line of lines) { const [url, wanted, source] = line.split('\t'); assert.ok(source); assert.equal(api.normalizeRoute(url), wanted, source); }
});
test("step_key is the sending step's GITHUB_ACTION", t => {
  const { recorder: r } = rig(t); start(r); assert.equal(rows(r)[1].step_key, 'sending-step'); start(r, { step: 'explicit-step' }); assert.equal(rows(r)[2].step_key, 'explicit-step');
});
test("job_started_at is the Runner.Worker's start, null with none", t => {
  const { recorder: r } = rig(t); assert.equal(r.context.job_started_at, null); assert.equal(rows(r)[0].request_offset_ns, null);
  const stat = (pid, name, parent, ticks) => `${pid} (${name}) S ${parent} ${Array(17).fill('0').join(' ')} ${ticks} 0`;
  const files = { '/proc/44/stat': stat(44, 'a (child)', 33, 1200), '/proc/33/stat': stat(33, 'Runner.Worker', 1, 1000), '/proc/stat': 'cpu 1 2\nbtime 1700000000\n', '/proc/uptime': '20.00 0.00\n' };
  const info = api.runnerContext({ pid: 44, read: p => { if (!(p in files)) throw new Error(); return files[p]; }, ticks: 100, monotonic: 20000000000n });
  assert.equal(info.job_started_at, '2023-11-14T22:13:30.000000Z'); assert.equal(info.worker_start_ns, '10000000000'); assert.equal(info.stepPid, 44);
});
test('the recorder sends no GitHub request of its own', async t => {
  const x = rig(t); const trap = await server(t, () => assert.fail('unexpected request'));
  x.recorder.env.GITHUB_API_URL = trap; start(x.recorder); response(x.recorder, '1'); close(x.recorder);
});
test("a gzip GraphQL answer's cost is read and its body is not kept", t => {
  const x = rig(t); const n = start(x.recorder, { method: 'POST', url: 'https://api.github.com/graphql', body: JSON.stringify({ query: '{rateLimit{cost}}', secret: REQUEST }) });
  response(x.recorder, n, { headers: { 'content-encoding': 'gzip' }, body: zlib.gzipSync(JSON.stringify({ data: { rateLimit: { cost: 7 } }, sentinel: ANSWER })) });
  const row = rows(x.recorder).at(-1); assert.equal(row.graphql_cost, '7'); assert.equal(row.charged_units, '7'); assert.equal(row.charge_class, 'charged_graphql');
  for (const file of fs.readdirSync(path.join(x.dir, 'requests'))) noSentinels(fs.readFileSync(path.join(x.dir, 'requests', file), 'utf8'));
  noSentinels(JSON.stringify(rows(x.recorder)));
});
test('a query with a first argument and no cost is an unknown charge', t => {
  const { recorder: r } = rig(t); const n = start(r, { method: 'POST', url: 'https://api.github.com/graphql', body: '{ viewer { repositories(first: 10) { nodes { name } } } }' });
  response(r, n); const row = rows(r).at(-1); assert.equal(row.graphql_cost, null); assert.equal(row.charge_class, 'unknown'); assert.equal(row.charge_upper_bound, null);
});
test('a query with no connection argument has a bound of 1 and its documentation basis', t => {
  const { recorder: r } = rig(t); const n = start(r, { method: 'POST', url: 'https://api.github.com/graphql', body: '{ repository(name:"first: 100", owner:"x") { id } # last: 30\n }' });
  response(r, n); const row = rows(r).at(-1); assert.equal(row.charged_units, null); assert.equal(row.charge_upper_bound, '1'); assert.match(row.charge_basis, /docs.github.com.*graphql/);
});
test("the job's credential is the repository's budget, none is anonymous, another is unmatched", t => {
  const { recorder: r } = rig(t); start(r); start(r, { authorization: '' }); start(r, { authorization: 'token different-synthetic-token' });
  assert.deepEqual(rows(r).slice(1).map(r => [r.budget_owner_kind, r.budget_owner_id]), [['actions_repository', '42'], ['unknown', 'anonymous'], ['unknown', 'unmatched-credential']]);
});
test('a request with no credential is unknown/anonymous with no allowance', t => {
  const { recorder: r } = rig(t); const n = start(r, { authorization: '' }); response(r, n, { headers: {} }); const row = rows(r).at(-1);
  assert.equal(row.budget_owner_kind, 'unknown'); assert.equal(row.budget_owner_id, 'anonymous'); assert.equal(row.rate_limit, null);
});
test('no row and no printed line holds the token, a request-body sentinel or an answer-body sentinel', t => {
  const { recorder: r } = rig(t); const n = start(r, { body: REQUEST }); response(r, n, { headers: { 'x-unsafe': TOKEN }, body: ANSWER });
  noSentinels(JSON.stringify(rows(r)) + close(r).text);
});
test('a leaking variant that prints a token or a body sentinel fails the sentinel test', () => {
  for (const leaked of [TOKEN, REQUEST, ANSWER]) assert.throws(() => noSentinels(`api-record: ${leaked}`), /escaped/);
});
test('a transport failure writes a response row with status null', t => {
  const { recorder: r } = rig(t); r.error(start(r), new Error(`${TOKEN} ${ANSWER}`)); const row = rows(r).at(-1); assert.equal(row.status, null); assert.equal(row.response_at, null); noSentinels(JSON.stringify(row));
});
test('eight processes taking fifty numbers each take 1 to 400 once each, in order of their starts', async t => {
  const x = rig(t); const script = `const a=require(${JSON.stringify(path.join(root, 'recorder.cjs'))});const r=new a.Recorder();for(let i=0;i<50;i++)r.start({method:'GET',url:'https://api.github.com/rate_limit',client:'node'});`;
  await Promise.all(Array.from({ length: 8 }, async () => { const child = spawn(process.execPath, ['-e', script], { env: x.env, stdio: ['ignore', 'pipe', 'pipe'] }); let stderr = ''; child.stderr.on('data', b => { stderr += b; }); const [code] = await once(child, 'exit'); assert.equal(code, 0, stderr); }));
  assert.deepEqual(rows(x.recorder).filter(r => r.kind === 'request_start').map(r => Number(r.request_seq)), Array.from({ length: 400 }, (_, i) => i + 1));
});
test("a response row carries its start's request_seq", t => {
  const { recorder: r } = rig(t); const n = start(r); response(r, n); assert.equal(rows(r)[2].request_seq, n); assert.equal(rows(r)[2].observation_id, `${r.context.job_instance_id}/${n}/response`);
});
test('an insertAll retry resends identical rows and insertIds', async t => {
  const { recorder: r } = tableRig(t); const sent = [];
  await writer(r, async b => { sent.push(b); return { status: sent.length === 1 ? 500 : 200, body: {} }; }).flush();
  assert.equal(sent[0].rows[0].insertId, sent[1].rows[0].insertId); assert.deepEqual(api.logical(sent[0].rows[0].json), api.logical(sent[1].rows[0].json));
});
test('the insertAll body holds each row with insertId = observation_id and INT64 as decimal strings', async t => {
  const { recorder: r } = tableRig(t); response(r, start(r)); let body;
  const endpoint = await server(t, (req, res) => { let text = ''; req.on('data', b => { text += b; }); req.on('end', () => { body = JSON.parse(text); res.writeHead(200, { 'content-type': 'application/json' }); res.end('{}'); }); });
  await writer(r, api.insertAllTransport({ endpoint, timeoutMs: 1000 })).flush();
  assert.equal(body.skipInvalidRows, false); assert.equal(body.ignoreUnknownValues, false); assert.equal(body.rows.length, 3);
  for (const item of body.rows) { assert.equal(item.insertId, item.json.observation_id); for (const key of ints) if (item.json[key] !== null) assert.equal(typeof item.json[key], 'string'); }
});
test("an upload refused past its bound writes a collection_error and lists the rows in the close's unacknowledged_ids", async t => {
  const { recorder: r } = tableRig(t); const c = await r.closeTable(async () => ({ status: 403, body: { error: { message: TOKEN } } }), { maxAttempts: 1, retryMs: 0, print: () => {} });
  assert.ok(rows(r).some(r => r.kind === 'collection_error')); assert.ok(c.summary.unacknowledged_ids.includes(`${r.context.job_instance_id}/open`)); noSentinels(JSON.stringify(rows(r)));
});
test("with no settings or no OIDC request URL the job is in log mode, each row's line goes through the channel, and the post part prints those it did not", t => {
  for (const extra of [{}, { INPUT_PROVIDER: 'public-example', 'INPUT_SERVICE-ACCOUNT': 'public-example', INPUT_TABLE: 'public-example', ACTIONS_ID_TOKEN_REQUEST_URL: '' }]) {
    const { recorder: r } = rig(t, extra); assert.equal(r.mode, 'log'); response(r, start(r)); const c = close(r); assert.equal(c.rows.length, 4); assert.deepEqual(c.row.summary.unacknowledged_ids, []);
  }
});
test("the close's digest equals the vector's", () => {
  const prior = JSON.parse(readVector('prior-array')); const c = JSON.parse(readVector('valid-close'));
  assert.equal(api.digest(prior), c.summary.observation_digest); assert.equal(api.canonical(api.logical(c)), readVector('valid-close', 'canonical.json'));
});
test('each printed line parses to the row', t => {
  const { recorder: r } = rig(t); response(r, start(r)); assert.deepEqual(close(r).rows, rows(r));
});

test('equal logical rows with different written_at match the independent canonical bytes and SHA-256', () => {
  for (const name of ['equal-written-at-a', 'equal-written-at-b', 'changed-prior', 'valid-close']) {
    const row = JSON.parse(readVector(name)); const bytes = api.canonical(api.logical(row)); assert.equal(bytes, readVector(name, 'canonical.json')); assert.equal(crypto.createHash('sha256').update(bytes).digest('hex'), readVector(name, 'sha256').trim());
  }
  assert.equal(readVector('equal-written-at-a', 'canonical.json'), readVector('equal-written-at-b', 'canonical.json'));
});
test('a changed prior field under one id conflicts instead of deduplicating', () => {
  const a = JSON.parse(readVector('equal-written-at-a')); const b = JSON.parse(readVector('changed-prior'));
  assert.equal(a.observation_id, b.observation_id); assert.throws(() => api.digest([a, b]), /conflict/);
});
test('a valid close over a known prior array matches the independent reference', () => {
  const prior = JSON.parse(readVector('prior-array')); assert.equal(api.canonical(prior.map(api.logical)), readVector('prior-array', 'canonical.json')); assert.equal(api.digest(prior), readVector('prior-array', 'sha256').trim());
});
test('changing the prior array without its close fails the digest control', () => {
  const prior = JSON.parse(readVector('mutated-prior-array')); const c = JSON.parse(readVector('valid-close'));
  assert.equal(api.digest(prior), readVector('mutated-prior-array', 'sha256').trim()); assert.notEqual(api.digest(prior), c.summary.observation_digest);
});
test('canonicalization rejects invalid Unicode and nonfinite JSON and sorts UTF-16 keys', () => {
  assert.equal(api.canonical({ '\uE000': 1, '\u{1F600}': 2, '2': 3, '10': 4 }), '{"10":4,"2":3,"😀":2,"":1}');
  for (const value of [NaN, Infinity, '\uD800', undefined]) assert.throws(() => api.canonical(value));
});
test('GraphQL bodies are bounded, invalid gzip is dropped, and missing query text stays unknown', t => {
  const { recorder: r } = rig(t);
  for (const body of [undefined, Buffer.alloc(1024 * 1024 + 1, 120)]) { const n = start(r, { method: 'POST', url: 'https://api.github.com/graphql', body }); response(r, n, { headers: { 'content-encoding': 'gzip' }, body: Buffer.from('not gzip') }); assert.equal(rows(r).at(-1).charge_upper_bound, null); }
  assert.equal(api.readGraphqlCost(zlib.gzipSync(Buffer.alloc(4 * 1024 * 1024 + 1, 32)), 'gzip'), null);
});
test('rate_limit and authorized 304 are free; other REST charges stay bounded and missing headers null', t => {
  const { recorder: r } = rig(t);
  response(r, start(r, { url: 'https://api.github.com/rate_limit' })); assert.equal(rows(r).at(-1).charged_units, '0');
  response(r, start(r), { status: 304, headers: {} }); assert.equal(rows(r).at(-1).charge_class, 'free');
  response(r, start(r, { authorization: '' }), { status: 304, headers: {} }); assert.equal(rows(r).at(-1).charge_class, 'unknown'); assert.equal(rows(r).at(-1).charge_upper_bound, '1');
  response(r, start(r), { status: 201, headers: {} }); assert.equal(rows(r).at(-1).rate_resource, null); assert.equal(rows(r).at(-1).content_creation, false);
});
test('main and post entrypoints never write GITHUB_ENV or GITHUB_PATH and keep caller context', t => {
  const x = rig(t); fs.rmSync(x.dir, { recursive: true }); const envFile = path.join(x.temp, 'env'); const pathFile = path.join(x.temp, 'path');
  const env = { ...x.env, GITHUB_ENV: envFile, GITHUB_PATH: pathFile, INPUT_MATRIX: 'null' };
  for (const filename of ['main.cjs', 'post.cjs']) { const child = spawnSync(process.execPath, [path.join(root, filename)], { env, encoding: 'utf8' }); assert.equal(child.status, 0, child.stderr); noSentinels(child.stdout + child.stderr); }
  assert.equal(fs.existsSync(envFile), false); assert.equal(fs.existsSync(pathFile), false);
  const r = new api.Recorder({ env }); assert.deepEqual(r.context.matrix, {}); assert.equal(r.context.workflow_path, '.github/workflows/caller.yaml'); assert.equal(r.context.job_key, '.github/workflows/reusable.yaml:build');
});
test('a storage failure warns safely and never fails the calling command', t => {
  const x = rig(t); fs.rmSync(path.join(x.dir, 'journal.jsonl')); fs.mkdirSync(path.join(x.dir, 'journal.jsonl'));
  const result = spawnSync(process.execPath, [path.join(root, 'recorder.cjs'), 'start'], { env: x.env, input: JSON.stringify({ method: 'GET', url: 'https://api.github.com/rate_limit', authorization: TOKEN, body: REQUEST }), encoding: 'utf8' });
  assert.equal(result.status, 0); assert.match(result.stderr, /::warning::/); noSentinels(result.stderr + result.stdout);
});
test('all action require calls name node: standard-library modules, with no package or build output', () => {
  for (const name of fs.readdirSync(root).filter(x => x.endsWith('.cjs'))) {
    const text = fs.readFileSync(path.join(root, name), 'utf8');
    for (const match of text.matchAll(/\brequire\s*\(([^)]*)\)/g)) assert.match(match[1].trim(), /^['"]node:[a-z0-9_/-]+['"]$/, `${name}: ${match[1]}`);
  }
  for (const name of ['package.json', 'node_modules', 'dist']) assert.equal(fs.existsSync(path.join(root, name)), false);
});

test('eight concurrent processes writing through a test channel pipe yield every line whole: none lost, none interleaved, each line parses', { timeout: 30000 }, async t => {
  const sink = await testChannel(t);
  const x = rig(t, { API_RECORD_TEST_CHANNEL_PID: String(sink.pid) });
  const script = `const api=require(${JSON.stringify(path.join(root, 'recorder.cjs'))});const r=new api.Recorder();for(let i=0;i<50;i++)r.start({method:'GET',url:'https://api.github.com/rate_limit',client:'node'});`;
  await Promise.all(Array.from({ length: 8 }, async () => {
    const child = spawn(process.execPath, ['-e', script], { env: x.env, stdio: ['ignore', 'ignore', 'pipe'] });
    let errors = ''; child.stderr.on('data', b => { errors += b; }); const [code] = await once(child, 'exit'); assert.equal(code, 0, errors);
  }));
  while (outputRows(sink.text()).length < 401) await once(sink.stdout, 'data');
  const observed = outputRows(sink.text()); assert.equal(observed.length, 401);
  assert.deepEqual(observed.map(r => r.observation_id), rows(x.recorder).map(r => r.observation_id));
  for (const record of sink.text().split('\n').filter(x => x.startsWith('api-record: '))) assert.ok(Buffer.byteLength(`${record}\n`) < 4096);
});
test('a 4,095-byte record is written; a 4,096-byte record is refused with its error and unacknowledged id', { timeout: 30000 }, async t => {
  const sink = await testChannel(t);
  const { recorder: r } = rig(t, { API_RECORD_TEST_CHANNEL_PID: String(sink.pid) });
  start(r, { step: '' });
  const baseline = Buffer.byteLength(`api-record: ${api.canonical(rows(r).at(-1))}\n`);
  const accepted = start(r, { step: 'x'.repeat(4095 - baseline) });
  const refused = start(r, { step: 'x'.repeat(4096 - baseline) });
  const acceptedId = `${r.context.job_instance_id}/${accepted}/start`, refusedId = `${r.context.job_instance_id}/${refused}/start`;
  assert.equal(Buffer.byteLength(`api-record: ${api.canonical(rows(r).find(x => x.observation_id === acceptedId))}\n`), 4095);
  assert.equal(rows(r).some(x => x.observation_id === refusedId), false);
  const error = rows(r).at(-1); assert.deepEqual(error.summary, { reason: 'record_too_long', observation_id: refusedId, bytes: '4096' });
  while (outputRows(sink.text()).length < 4) await once(sink.stdout, 'data');
  assert.equal(outputRows(sink.text()).some(x => x.observation_id === acceptedId), true); assert.equal(outputRows(sink.text()).some(x => x.observation_id === refusedId), false);
  const c = close(r); assert.ok(c.row.summary.unacknowledged_ids.includes(refusedId)); assert.equal(c.rows.some(x => x.observation_id === refusedId), false);
});
test('a too-long close leaves no close and a close_too_long error', t => {
  const { recorder: r } = rig(t);
  for (let i = 0; i < 75; i++) start(r, { step: 'x'.repeat(4096) });
  const c = close(r); assert.equal(c.row, null); assert.equal(rows(r).some(r => r.kind === 'job_close'), false);
  assert.equal(c.rows.at(-1).summary.reason, 'close_too_long'); assert.equal(c.rows.at(-1).kind, 'collection_error');
  assert.deepEqual(Object.keys(c.rows.at(-1).summary).sort(), ['bytes', 'reason']);
  assert.match(c.rows.at(-1).summary.bytes, /^[1-9][0-9]*$/);
  for (const record of c.text.split('\n').filter(Boolean)) assert.ok(Buffer.byteLength(`${record}\n`) < 4096);
});
test('in table mode a too-long row still goes to insertAll and is acknowledged; only its log copy is left out', async t => {
  const { recorder: r } = tableRig(t);
  const n = start(r, { step: 'x'.repeat(4096) });
  const id = `${r.context.job_instance_id}/${n}/start`;
  assert.ok(rows(r).some(x => x.observation_id === id));
  const error = rows(r).at(-1);
  assert.deepEqual(error.summary, { reason: 'record_too_long', observation_id: id, bytes: error.summary.bytes });
  assert.ok(Number(error.summary.bytes) >= 4096);
  const sent = []; let text = '';
  const c = await r.closeTable(async b => { sent.push(...b.rows.map(x => x.insertId)); return { status: 200, body: {} }; }, { print: l => { text += l; }, retryMs: 0 });
  assert.ok(sent.includes(id)); assert.deepEqual(c.summary.unacknowledged_ids, []);
  assert.equal(c.summary.observation_digest, api.digest(rows(r).filter(x => x.kind !== 'job_close')));
  assert.equal(outputRows(text).some(x => x.observation_id === id), false);
  assert.ok(outputRows(text).some(x => x.observation_id === error.observation_id));
  assert.equal(outputRows(text).at(-1).kind, 'job_close');
  for (const record of text.split('\n').filter(Boolean)) assert.ok(Buffer.byteLength(`${record}\n`) < 4096);
});
test('in table mode a too-long close is still sent and acknowledged; only its log copy is left out', async t => {
  const { recorder: r } = tableRig(t, { INPUT_MATRIX: JSON.stringify({ wide: 'x'.repeat(4096) }) });
  const sent = []; let text = '';
  const c = await r.closeTable(async b => { sent.push(...b.rows.map(x => x.insertId)); return { status: 200, body: {} }; }, { print: l => { text += l; }, retryMs: 0 });
  assert.equal(c.kind, 'job_close'); assert.deepEqual(c.summary.unacknowledged_ids, []);
  assert.ok(sent.includes(c.observation_id)); assert.equal(r.pending().length, 0);
  const kinds = rows(r).map(x => x.summary?.reason ?? x.kind);
  assert.deepEqual(kinds, ['job_open', 'record_too_long', 'job_close', 'close_too_long']);
  assert.equal(text, '');
});

test('the response CLI accepts a curl header block and a JSON descriptor without retaining other headers', t => {
  const x = rig(t);
  const n = start(x.recorder);
  const headers = `HTTP/1.1 100 Continue\r\n\r\nHTTP/2 200\r\nX-RateLimit-Resource: core\r\nX-RateLimit-Remaining: 123\r\nX-Unsafe: ${TOKEN}\r\n\r\n`;
  let child = spawnSync(process.execPath, [path.join(root, 'recorder.cjs'), 'response', '--seq', n], { env: x.env, input: headers, encoding: 'utf8' });
  assert.equal(child.status, 0, child.stderr); assert.equal(rows(x.recorder).at(-1).status, '200'); assert.equal(rows(x.recorder).at(-1).rate_remaining, '123');
  const next = start(x.recorder);
  child = spawnSync(process.execPath, [path.join(root, 'recorder.cjs'), 'response', '--seq', next], { env: x.env, input: JSON.stringify({ status: 204, headers: {}, response_at: '2026-12-06T01:02:03.123456Z' }), encoding: 'utf8' });
  assert.equal(child.status, 0, child.stderr); assert.equal(rows(x.recorder).at(-1).response_at, '2026-12-06T01:02:03.123456Z'); noSentinels(JSON.stringify(rows(x.recorder)));
});
test('flush in log mode retries only the output channel and makes no upload', { timeout: 30000 }, async t => {
  const x = rig(t); start(x.recorder); const sink = await testChannel(t);
  const child = spawnSync(process.execPath, [path.join(root, 'recorder.cjs'), 'flush'], { env: { ...x.env, API_RECORD_TEST_CHANNEL_PID: String(sink.pid) }, encoding: 'utf8' });
  assert.equal(child.status, 0, child.stderr);
  while (outputRows(sink.text()).length < 2) await once(sink.stdout, 'data');
  assert.equal(rows(x.recorder).some(row => row.kind === 'collection_error'), false);
  assert.equal(close(x.recorder).rows.length, 1);
});

test('the ASCII-only prior array matches independent canonical bytes and SHA-256', () => {
  const prior = JSON.parse(readVector('ascii-prior-array'));
  assert.equal(api.canonical(prior.map(api.logical)), readVector('ascii-prior-array', 'canonical.json'));
  assert.equal(api.digest(prior), readVector('ascii-prior-array', 'sha256').trim());
  assert.match(readVector('ascii-prior-array', 'canonical.json'), /^[\x20-\x7E]+$/);
});
test('the detached uploader sends local rows before post and the table post prints every row with close last', { timeout: 30000 }, async t => {
  const x = tableRig(t);
  fs.rmSync(x.dir, { recursive: true });
  let uploaded;
  const received = new Promise(resolve => { uploaded = resolve; });
  const endpoint = await server(t, (req, res) => {
    let text = '';
    req.on('data', b => { text += b; });
    req.on('end', () => {
      const body = JSON.parse(text);
      res.writeHead(200, { 'content-type': 'application/json' }); res.end('{}');
      if (body.rows.some(item => item.json.kind === 'request_start')) uploaded();
    });
  });
  x.env.API_RECORD_TEST_INSERT_URL = endpoint;
  x.env['INPUT_GITHUB-TOKEN'] = TOKEN;
  const r = api.openJob({ env: x.env, sourceDir: root });
  const pid = Number(fs.readFileSync(path.join(x.dir, 'uploader.pid'), 'utf8'));
  t.after(() => { try { process.kill(pid, 'SIGTERM'); } catch { /* Post already stopped it. */ } });
  r.error(start(r));
  await received;
  let text = '';
  const c = await api.postJob({ env: x.env, print: line => { text += line; } });
  assert.deepEqual(c.summary.unacknowledged_ids, []);
  assert.deepEqual(outputRows(text), rows(r));
  assert.equal(outputRows(text).at(-1).kind, 'job_close');
  assert.equal(c.summary.observation_digest, api.digest(rows(r).slice(0, -1)));
});
