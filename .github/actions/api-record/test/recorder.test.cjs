// Contract-v8 producer checks. All children opt out of the real Runner.Worker channel.
// Run: node --test '.github/actions/api-record/test/*.test.cjs'
'use strict';

const assert = require('node:assert/strict');
const { test } = require('node:test');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const crypto = require('node:crypto');
const net = require('node:net');
const zlib = require('node:zlib');
const { spawn, spawnSync } = require('node:child_process');
const { once } = require('node:events');
const readline = require('node:readline');
const local = require('node:module').createRequire(__filename);
const api = local('../recorder.cjs');
const { drainedChannel, testChannel, outputRows } = local('./channel.cjs');
const root = path.resolve(__dirname, '..');
const fixtures = path.join(root, 'testdata');

// Written from contract v8's table, independently of the implementation's field list. A record
// line carries every field but written_at, which the job-log route does not use.
const columns = `schema_version observation_id kind repository repository_id workflow_path workflow_revision event_name run_id run_attempt run_attempt_started_at job_instance_id job_key job_name matrix runner_name job_started_at step_key client request_seq method api_host route request_started_at request_offset_ns response_at response_offset_ns status budget_owner_kind budget_owner_id rate_resource rate_limit rate_remaining rate_used rate_reset graphql_cost charge_class charged_units charge_upper_bound charge_basis content_creation summary`.split(' ');
const ints = new Set('schema_version run_attempt request_seq request_offset_ns response_offset_ns status rate_limit rate_remaining rate_used rate_reset graphql_cost charged_units charge_upper_bound'.split(' '));
const times = new Set('run_attempt_started_at job_started_at request_started_at response_at'.split(' '));
const anchorFields = ['mono_clock', 'mono_ns', 'offset_origin_mono_ns', 'sample_gap_ns', 'utc_ns', 'utc_resolution_ns', 'utc_source'];
const TOKEN = 'synthetic-credential-must-not-escape';
const REQUEST = 'request-body-must-not-escape';
const ANSWER = 'answer-body-must-not-escape';

// A job's open, as the action's main part opens it, with a drained channel unless extra names
// another. runner, where given, is the runner context openJob takes in place of /proc: with an
// origin O, the job has its one clock anchor.
function rig(t, extra = {}, runner = undefined) {
  const temp = fs.mkdtempSync(path.join(process.env.TMPDIR || os.tmpdir(), 'api-record-test-'));
  t.after(() => fs.rmSync(temp, { recursive: true, force: true }));
  const channel = 'API_RECORD_TEST_CHANNEL_PID' in extra ? {} : { API_RECORD_TEST_CHANNEL_PID: drainedChannel(t) };
  const env = { ...process.env, API_RECORD_TEST: '1', RUNNER_TEMP: temp, ...channel,
    GITHUB_REPOSITORY: 'example/project', GITHUB_REPOSITORY_ID: '42', GITHUB_WORKFLOW_REF: 'example/project/.github/workflows/caller.yaml@refs/heads/main',
    GITHUB_WORKFLOW_SHA: '0123456789abcdef', GITHUB_EVENT_NAME: 'pull_request', GITHUB_RUN_ID: '123', GITHUB_RUN_ATTEMPT: '2', GITHUB_JOB: 'build',
    RUNNER_NAME: 'test-runner', GITHUB_ACTION: 'sending-step', INPUT_MATRIX: '{"z":2,"a":1}', 'INPUT_JOB-WORKFLOW': '.github/workflows/reusable.yaml',
    'INPUT_GITHUB-TOKEN': TOKEN, ...extra };
  const recorder = api.openJob({ env, sourceDir: root, runner });
  return { temp, env, recorder, dir: path.join(temp, 'api-record') };
}
// O 5 s before the open, on the clock process.hrtime.bigint() reads, as a Runner.Worker's start.
function origin() { return { worker_start_ns: String(process.hrtime.bigint() - 5000000000n), stepPid: null }; }
function anchoredRig(t, extra = {}) { return rig(t, extra, origin()); }
function start(r, more = {}) {
  return r.start({ method: 'GET', url: 'https://api.github.com/repos/example/project/actions/runs/17/jobs?q=private', client: 'node', authorization: `Bearer ${TOKEN}`, ...more });
}
// A response with its client's header-arrival observation: E always, and a wall time for a job
// with no anchor.
function response(r, seq, more = {}) {
  return r.response(seq, { status: 200, headers: { 'X-RateLimit-Resource': 'core', 'X-RateLimit-Limit': '15000', 'X-RateLimit-Remaining': '14999', 'X-RateLimit-Used': '1', 'X-RateLimit-Reset': '1800000000' },
    ...r.instant(), ...more });
}
function rows(r) { return r.rows(); }
function close(r) { let text = ''; const row = r.closeLog(line => { text += line; }); return { row, text, rows: outputRows(text) }; }
function noSentinels(text) { for (const value of [TOKEN, REQUEST, ANSWER]) assert.equal(text.includes(value), false, 'a credential or body escaped'); }
function readVector(name, suffix = 'input.json') { return fs.readFileSync(path.join(fixtures, 'canonical', `${name}.${suffix}`), 'utf8'); }
// A process whose fd 1 is a file, not a pipe: a channel write to it is refused.
function fileSink(t, x) {
  const file = path.join(x.temp, `redirected-${crypto.randomUUID()}`); const fd = fs.openSync(file, 'w');
  const sink = spawn(process.execPath, ['-e', 'process.stdin.resume()'], { stdio: ['pipe', fd, 'ignore'] }); fs.closeSync(fd); t.after(() => sink.kill());
  return { pid: sink.pid, file };
}
// Resolves once /proc/<pid>/fd/<fd> links to what accept takes.
async function untilLink(pid, fd, accept, what) {
  for (const end = Date.now() + 10000; ;) {
    let link = null;
    try { link = fs.readlinkSync(`/proc/${pid}/fd/${fd}`); } catch { /* Not started yet. */ }
    if (link !== null && accept(link)) return link;
    assert.ok(Date.now() < end, `fd ${fd} of process ${pid} never became ${what}`);
    await new Promise(resolve => setTimeout(resolve, 10));
  }
}
// A pipe one of a step's own fds writes, made by the step's shell as a process substitution whose
// reader never reads. Node's stdio 'pipe' is a socketpair on Linux, while the runner's is a pipe.
// This test opens the pipe's read end from /proc, so it holds that end, as Runner.Worker does.
function readEnd(pid, fd) {
  const reader = fs.createReadStream(null, { fd: fs.openSync(`/proc/${pid}/fd/${fd}`, fs.constants.O_RDONLY) });
  let text = ''; reader.on('data', b => { text += b; });
  return { reader, text: () => text };
}
// A step's top-level bash whose stdout is a pipe this test reads, standing in for the runner's.
// After this test holds the read end, the shell runs body, and this returns once the shell has
// moved its own fd 1 to target for it, as bash does for the redirect of a function call or a loop,
// keeping the pipe on a saved fd. The step's process group is killed after the test.
async function redirectedStep(t, body, target) {
  const script = `exec > >(exec sleep 3600); echo ready >&2; read -r _; ${body}`;
  const step = spawn('bash', ['-c', script, 'step', target], { stdio: ['pipe', 'ignore', 'pipe'], detached: true });
  t.after(() => { try { process.kill(-step.pid, 'SIGKILL'); } catch { /* Already gone. */ } });
  await once(step.stderr, 'data');
  const output = readEnd(step.pid, 1);
  step.stdin.write('\n');
  await untilLink(step.pid, 1, link => link === target, target);
  return { pid: step.pid, ...output };
}
// floor_us of epoch nanoseconds, computed here apart from the recorder.
function floorUtc(ns) {
  const micros = ns / 1000n - (ns % 1000n < 0n ? 1n : 0n);
  const seconds = micros / 1000000n - (micros % 1000000n < 0n ? 1n : 0n);
  return `${new Date(Number(seconds) * 1000).toISOString().slice(0, 19)}.${String(micros - seconds * 1000000n).padStart(6, '0')}Z`;
}
function mapped(anchor, m) { return floorUtc(BigInt(anchor.utc_ns) + (BigInt(anchor.offset_origin_mono_ns) - BigInt(anchor.mono_ns)) + BigInt(m)); }

// List 3: every state/event row is a named test, including the channel before other log tests.
test("each line reaches the step's output pipe as its record is made, whatever the caller captures", { timeout: 30000 }, async t => {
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
for (const [name, script, file] of [
  ["a record reaches the runner's pipe while the step's shell redirects a function call to /dev/null", 'f() { sleep 3600; }; f > /dev/null', false],
  ["a record reaches the runner's pipe while the step's shell redirects a function call to a file", 'f() { sleep 3600; }; f > "$1"', true],
  ["a record reaches the runner's pipe while a while-loop group is redirected to a file", 'while :; do sleep 3600; done > "$1"', true],
]) {
  test(name, { timeout: 30000 }, async t => {
    const dir = fs.mkdtempSync(path.join(process.env.TMPDIR || os.tmpdir(), 'api-record-step-'));
    t.after(() => fs.rmSync(dir, { recursive: true, force: true }));
    const target = file ? path.join(dir, 'redirected') : '/dev/null';
    const step = await redirectedStep(t, script, target);
    const x = rig(t, { API_RECORD_TEST_CHANNEL_PID: String(step.pid), API_RECORD_TEST_WORKER_PID: String(process.pid) });
    start(x.recorder);
    assert.equal(rows(x.recorder).some(row => row.summary?.reason === 'channel_write_failed'), false, 'a record failed its channel write');
    const sent = fs.readFileSync(path.join(x.dir, 'journal.jsonl'), 'utf8').split('\n').filter(Boolean).map(line => `api-record: ${line}\n`).join('');
    while (step.text().length < sent.length) await once(step.reader, 'data');
    assert.equal(step.text(), sent);
    assert.deepEqual(close(x.recorder).row.summary.unacknowledged_ids, []);
    if (file) assert.equal(fs.readFileSync(target, 'utf8').includes('api-record: '), false);
  });
}
test('a pipe the worker does not hold is not used', { timeout: 30000 }, async t => {
  // The named worker, a sleep with no pipe, holds none of the step's. The step's fd 1 is /dev/null
  // and its fd 2 a pipe whose read end this test holds and reads.
  const worker = spawn('sleep', ['3600'], { stdio: 'ignore' }); t.after(() => worker.kill('SIGKILL'));
  const step = spawn('bash', ['-c', 'exec 2> >(exec sleep 3600); exec sleep 3600'], { stdio: 'ignore', detached: true });
  t.after(() => { try { process.kill(-step.pid, 'SIGKILL'); } catch { /* Already gone. */ } });
  await once(worker, 'spawn');
  await untilLink(step.pid, 2, link => link.startsWith('pipe:['), 'a pipe');
  const errors = readEnd(step.pid, 2);
  const x = rig(t, { API_RECORD_TEST_CHANNEL_PID: String(step.pid), API_RECORD_TEST_WORKER_PID: String(worker.pid) });
  start(x.recorder);
  assert.ok(rows(x.recorder).some(row => row.summary?.reason === 'channel_write_failed'));
  assert.equal(fs.existsSync(path.join(x.dir, 'printed.txt')), false);
  const ended = once(errors.reader, 'end'); process.kill(-step.pid, 'SIGKILL'); await ended;
  assert.equal(errors.text(), '');
});
test('no job + main part runs: open written locally, ready written', t => {
  const x = rig(t); assert.deepEqual(rows(x.recorder).map(r => r.kind).slice(0, 1), ['job_open']);
  assert.equal(fs.existsSync(path.join(x.dir, 'ready')), true);
  assert.equal(fs.statSync(x.dir).mode & 0o777, 0o700);
  assert.equal(fs.statSync(path.join(x.dir, 'credential.sha256')).mode & 0o777, 0o600);
  assert.equal(fs.readFileSync(path.join(x.dir, 'credential.sha256'), 'utf8').trim(), crypto.createHash('sha256').update(TOKEN).digest('hex'));
  assert.equal(fs.realpathSync(path.join(x.dir, 'node')), fs.realpathSync(process.execPath));
  assert.equal(fs.readFileSync(path.join(x.dir, 'recorder.cjs'), 'utf8'), fs.readFileSync(path.join(root, 'recorder.cjs'), 'utf8'));
  assert.equal(fs.existsSync(path.join(x.dir, 'real-gh')), true);
  // The job log is the only transport: no uploader, no table state, no settings.
  for (const name of ['uploader.pid', 'acked.txt', 'writer-connection.cjs']) assert.equal(fs.existsSync(path.join(x.dir, name)), false, name);
  assert.deepEqual(Object.keys(JSON.parse(fs.readFileSync(path.join(x.dir, 'context.json'), 'utf8'))).sort(), ['anchor', 'context']);
});
test('open + request start: start written locally under the lock, number n', t => {
  const { recorder: r } = rig(t); assert.equal(start(r), '1'); assert.equal(rows(r).find(row => row.kind === 'request_start').observation_id, `${r.context.job_instance_id}/1/start`);
});
test("start n + answer headers, then answer end: response n written at the end, at its headers' time", t => {
  const { recorder: r } = rig(t); const n = start(r); const headersAt = '2026-12-06T01:02:03.123456789Z';
  assert.equal(rows(r).filter(row => row.kind === 'response').length, 0); response(r, n, { wallAt: headersAt });
  assert.equal(rows(r).at(-1).response_at, '2026-12-06T01:02:03.123456Z');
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
test('any + post part skipped (force-cancel): no close; the reading reads the job incomplete', t => {
  const { recorder: r } = rig(t); start(r); assert.equal(rows(r).some(r => r.kind === 'job_close'), false);
});
test('any + a channel write that fails or finds no pipe: one bounded collection_error, and the record stays unacknowledged in the close', async t => {
  const x = rig(t, { API_RECORD_TEST_CHANNEL_PID: '' }); const sink = fileSink(t, x);
  x.recorder.env.API_RECORD_TEST_CHANNEL_PID = String(sink.pid); start(x.recorder); start(x.recorder);
  assert.equal(fs.readFileSync(sink.file, 'utf8'), '');
  const failed = rows(x.recorder).filter(r => r.summary?.reason === 'channel_write_failed');
  assert.equal(failed.length, 1, 'one collection_error for the job, however many writes fail');
  assert.equal(failed[0].summary.observation_id, `${x.recorder.context.job_instance_id}/open`);
  const c = close(x.recorder);
  // The post part prints every unacknowledged record as raw evidence before the close.
  assert.deepEqual(c.rows.map(r => r.kind), ['job_open', 'collection_error', 'request_start', 'request_start', 'job_close']);
  // Not one of them is acknowledged by that late print: all are listed and none is in the digest.
  assert.deepEqual(c.row.summary.unacknowledged_ids, c.rows.slice(0, -1).map(r => r.observation_id).sort((a, b) => Buffer.compare(Buffer.from(a), Buffer.from(b))));
  assert.equal(c.row.summary.observation_digest, api.digest([]));
});
test('a later close never excuses an earlier failed write, and acknowledges only what the channel took', { timeout: 30000 }, async t => {
  const pipe = await testChannel(t);
  const x = rig(t, { API_RECORD_TEST_CHANNEL_PID: String(pipe.pid) });
  const first = start(x.recorder);
  const file = fileSink(t, x); x.recorder.env.API_RECORD_TEST_CHANNEL_PID = String(file.pid);
  const lost = start(x.recorder);
  x.recorder.env.API_RECORD_TEST_CHANNEL_PID = String(pipe.pid);
  response(x.recorder, first); response(x.recorder, lost);
  const id = suffix => `${x.recorder.context.job_instance_id}/${suffix}`;
  const error = rows(x.recorder).find(r => r.summary?.reason === 'channel_write_failed');
  assert.equal(error.summary.observation_id, id(`${lost}/start`));
  const c = close(x.recorder);
  assert.deepEqual(c.row.summary.unacknowledged_ids, [id(`${lost}/start`), error.observation_id].sort());
  const taken = rows(x.recorder).filter(r => r.kind !== 'job_close' && !c.row.summary.unacknowledged_ids.includes(r.observation_id));
  assert.equal(c.row.summary.observation_digest, api.digest(taken));
  assert.deepEqual(taken.map(r => r.observation_id).sort(), fs.readFileSync(path.join(x.dir, 'printed.txt'), 'utf8').trim().split('\n').filter(i => i !== id('close')).sort());
});
test('lock held + holder gone for more than 10 s: taken over, collection_error written', t => {
  const x = rig(t); const lock = path.join(x.dir, 'sequence.lock');
  fs.writeFileSync(lock, JSON.stringify({ pid: 2147483647, token: 'gone' })); const old = new Date(Date.now() - 11000); fs.utimesSync(lock, old, old);
  assert.equal(start(x.recorder), '1'); assert.ok(rows(x.recorder).some(r => r.summary?.reason === 'stale_lock_taken_over'));
});

// Each child reports a boundary and blocks on stdin. The parent chooses the interleaving;
// there is no scheduler-dependent sleep in these race controls.
function lockChild(t, x, body) {
  const script = `const fs=require('node:fs'),path=require('node:path');
const api=require(${JSON.stringify(path.join(root, 'recorder.cjs'))}),r=new api.Recorder();
const say=s=>fs.writeSync(1,s+'\\n'),wait=()=>fs.readSync(0,Buffer.alloc(1),0,1,null);
${body}`;
  const child = spawn(process.execPath, ['-e', script], { env: x.env, stdio: ['pipe', 'pipe', 'pipe'] });
  const ended = once(child, 'close');
  const lines = readline.createInterface({ input: child.stdout })[Symbol.asyncIterator]();
  t.after(() => { child.kill('SIGKILL'); });
  return { child, ended, next: async () => (await lines.next()).value, release: () => child.stdin.write('x') };
}
test('two stale-lock reclaimers never unlink a live successor or enter together', { timeout: 30000 }, async t => {
  const x = rig(t), lock = x.recorder.file('sequence.lock');
  fs.writeFileSync(lock, '{"pid":2147483647,"token":"dead"}');
  const old = new Date(Date.now() - 11000); fs.utimesSync(lock, old, old);
  const work = `r.withLock(()=>{const file=r.file('inside');
try { fs.writeFileSync(file,String(process.pid),{flag:'wx'}); } catch { say('overlap'); return; }
say('entered');wait();fs.unlinkSync(file);});`;
  const b = lockChild(t, x, `const unlink=fs.unlinkSync;let held=false;
fs.unlinkSync=function(file,...args){if(file===r.file('sequence.lock')&&!held){held=true;say('unlink');wait();}return unlink.call(this,file,...args);};
${work}`);
  assert.equal(await b.next(), 'unlink');
  const a = lockChild(t, x, `const exists=fs.existsSync,link=fs.linkSync;let told=false,live=false;
fs.existsSync=function(file){const yes=exists.call(this,file);if(file===r.file('sequence.reclaim')&&yes&&!told){told=true;say('blocked');wait();}return yes;};
fs.linkSync=function(from,to){try{return link.call(this,from,to);}catch(error){if(to===r.file('sequence.lock')&&error.code==='EEXIST'&&!live){live=true;say('waiting-live');}throw error;}};
${work}`);
  // The broken stat/unlink implementation reports entered here. The corrected reclaimer
  // reports its actual wait on B's reclamation before B is allowed to unlink.
  const first = await a.next();
  b.release();
  const second = await b.next();
  assert.equal(first, 'blocked', 'another reclaimer entered while the unlink was suspended');
  assert.equal(second, 'entered', 'a successor lock was removed and both critical sections ran');
  a.release(); assert.equal(await a.next(), 'waiting-live');
  b.release(); assert.equal((await b.ended)[0], 0);
  assert.equal(await a.next(), 'entered'); a.release(); assert.equal((await a.ended)[0], 0);
});
// A stale-looking lock whose holder releases it, and whose path an acquirer publishes again,
// after the reclaimer looked at it and before the reclaimer reads its holder (dead or live).
test('a reclaimer leaves a successor that replaced the stale lock before the holder read', { timeout: 30000 }, async t => {
  for (const [kind, pid] of [['dead', 2147483647], ['live', process.pid]]) await t.test(`${kind} stale holder`, async t => {
    const x = rig(t), lock = x.recorder.file('sequence.lock');
    fs.writeFileSync(lock, JSON.stringify({ pid, token: 'stale' }));
    const old = new Date(Date.now() - 11000); fs.utimesSync(lock, old, old);
    const c = lockChild(t, x, `const open=fs.openSync,read=fs.readFileSync,unlink=fs.unlinkSync,fds=new Set();let paused=false,done=false;
fs.openSync=function(file,...args){const fd=open.call(this,file,...args);if(file===r.file('sequence.lock'))fds.add(fd);return fd;};
fs.readFileSync=function(file,...args){if(!paused&&(file===r.file('sequence.lock')||fds.has(file))){paused=true;say('read');wait();}return read.call(this,file,...args);};
fs.unlinkSync=function(file,...args){const out=unlink.call(this,file,...args);if(file===r.file('sequence.reclaim')&&!done){done=true;say('reclaimed');wait();}return out;};
r.withLock(()=>say('entered'));`);
    assert.equal(await c.next(), 'read');
    // The holder releases its lock, and an acquirer publishes its whole successor the same way.
    const whole = `${lock}.successor`;
    fs.writeFileSync(whole, JSON.stringify({ pid: process.pid, token: 'successor' }), { mode: 0o600 });
    fs.unlinkSync(lock); fs.linkSync(whole, lock); fs.unlinkSync(whole);
    const successor = fs.statSync(lock);
    c.release();
    assert.equal(await c.next(), 'reclaimed');
    assert.equal(fs.statSync(lock, { throwIfNoEntry: false })?.ino, successor.ino, 'the reclaimer removed the successor lock');
    // The successor's release lets the waiting reclaimer acquire the lock normally.
    fs.unlinkSync(lock); c.release();
    assert.equal(await c.next(), 'entered'); assert.equal((await c.ended)[0], 0);
  });
});
// An acquirer stopped for more than 10 s after its lock appears at the path, before it enters:
// while it lives, a reclaimer leaves its lock, so the two never run their critical sections together.
test('an acquirer stalled after its lock appears is never reclaimed while it lives', { timeout: 30000 }, async t => {
  const x = rig(t), lock = x.recorder.file('sequence.lock');
  const work = `r.withLock(()=>{const file=r.file('inside');
try { fs.writeFileSync(file,String(process.pid),{flag:'wx'}); } catch { say('overlap'); return; }
say('entered');wait();fs.unlinkSync(file);});`;
  const a = lockChild(t, x, `const open=fs.openSync,link=fs.linkSync;let told=false;
const appeared=()=>{if(!told){told=true;say('appeared');wait();}};
fs.openSync=function(file,flags,...args){const fd=open.call(this,file,flags,...args);if(file===r.file('sequence.lock')&&flags==='wx')appeared();return fd;};
fs.linkSync=function(from,to){const out=link.call(this,from,to);if(to===r.file('sequence.lock'))appeared();return out;};
${work}`);
  assert.equal(await a.next(), 'appeared');
  // The stall outlasts the reclaimer's age bound.
  const old = new Date(Date.now() - 11000); fs.utimesSync(lock, old, old);
  const stalled = fs.statSync(lock);
  const b = lockChild(t, x, `const unlink=fs.unlinkSync;let done=false;
fs.unlinkSync=function(file,...args){const out=unlink.call(this,file,...args);if(file===r.file('sequence.reclaim')&&!done){done=true;say('reclaimed');wait();}return out;};
${work}`);
  assert.equal(await b.next(), 'reclaimed');
  assert.equal(fs.statSync(lock, { throwIfNoEntry: false })?.ino, stalled.ino, 'the live acquirer\'s lock was reclaimed');
  a.release(); assert.equal(await a.next(), 'entered');
  b.release(); a.release(); assert.equal((await a.ended)[0], 0);
  assert.equal(await b.next(), 'entered'); b.release(); assert.equal((await b.ended)[0], 0);
});
// Every lock appears whole, so an unparsable lock is a corrupted one: it is reclaimed as a dead
// holder's lock, and only once it is older than 10 s.
test('an unparsable lock is reclaimed only when it is older than 10 s', t => {
  const x = rig(t), lock = x.recorder.file('sequence.lock');
  fs.writeFileSync(lock, '{"pid":');
  // Advance the injected clock across the refusal bound, not the scheduler's clock.
  let ns = process.hrtime.bigint();
  const clock = t.mock.method(process.hrtime, 'bigint', () => (ns += 12000000000n));
  assert.throws(() => x.recorder.withLock(() => assert.fail('entered')), /lock unavailable/);
  assert.equal(fs.readFileSync(lock, 'utf8'), '{"pid":');
  clock.mock.restore();
  const old = new Date(Date.now() - 11000); fs.utimesSync(lock, old, old);
  assert.equal(start(x.recorder), '1'); assert.ok(rows(x.recorder).some(r => r.summary?.reason === 'stale_lock_taken_over'));
});
test('a process killed in reclamation leaves bounded refusal and no apparently complete close', t => {
  const x = rig(t), lock = x.recorder.file('sequence.lock');
  fs.writeFileSync(lock, '{"pid":2147483647,"token":"dead"}');
  const old = new Date(Date.now() - 11000); fs.utimesSync(lock, old, old);
  const script = `const fs=require('node:fs');const api=require(${JSON.stringify(path.join(root, 'recorder.cjs'))});const r=new api.Recorder();
const unlink=fs.unlinkSync;fs.unlinkSync=function(file,...args){if(file===r.file('sequence.lock'))process.kill(process.pid,'SIGKILL');return unlink.call(this,file,...args);};r.withLock(()=>{});`;
  assert.equal(spawnSync(process.execPath, ['-e', script], { env: x.env }).signal, 'SIGKILL');
  assert.equal(fs.existsSync(x.recorder.file('sequence.reclaim')), true);
  // Advance the injected clock across the refusal bound, not the scheduler's clock.
  let ns = process.hrtime.bigint();
  t.mock.method(process.hrtime, 'bigint', () => (ns += 12000000000n));
  assert.throws(() => x.recorder.withLock(() => assert.fail('entered')), /lock unavailable/);
  assert.equal(close(x.recorder).row, null);
  assert.equal(rows(x.recorder).some(row => row.kind === 'job_close'), false);
});
test('SIGKILL during counter replacement never truncates the published sequence or reuses an id', t => {
  const x = rig(t); assert.equal(start(x.recorder), '1');
  const script = `const fs=require('node:fs');const api=require(${JSON.stringify(path.join(root, 'recorder.cjs'))});const r=new api.Recorder();
const write=fs.writeFileSync;fs.writeFileSync=function(file,...args){if(file===r.file('counter')||file===r.file('counter.next')){write.call(this,file,'');process.kill(process.pid,'SIGKILL');}return write.call(this,file,...args);};
r.start({method:'GET',url:'https://api.github.com/rate_limit'});`;
  assert.equal(spawnSync(process.execPath, ['-e', script], { env: x.env }).signal, 'SIGKILL');
  assert.equal(fs.readFileSync(x.recorder.file('counter'), 'utf8'), '1');
  const lock = x.recorder.file('sequence.lock'), old = new Date(Date.now() - 11000); fs.utimesSync(lock, old, old);
  assert.equal(start(x.recorder), '2');
  assert.deepEqual(rows(x.recorder).filter(row => row.kind === 'request_start').map(row => row.request_seq), ['1', '2']);
});

// Requirement trace and List 4.
test('only api.github.com and uploads.github.com are GitHub hosts', t => {
  const { recorder: r } = rig(t);
  for (const host of ['github.localhost', '127.0.0.1', 'api.github.com.example', 'github.com']) assert.equal(start(r, { url: `https://${host}/repos/a/b` }), null);
  assert.equal(start(r, { url: 'https://API.GITHUB.COM/rate_limit' }), '1'); assert.equal(start(r, { url: 'https://uploads.github.com/repos/a/b/releases/7/assets' }), '2');
});
test("every row carries each of the contract's fields but written_at, with its type and nullability", t => {
  for (const x of [rig(t), anchoredRig(t)]) {
    const r = x.recorder; const n = start(r); response(r, n); r.collectionError('client_observation_failed'); const c = close(r);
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
    assert.equal(c.text.includes('written_at'), false); assert.equal(fs.readFileSync(path.join(x.dir, 'journal.jsonl'), 'utf8').includes('written_at'), false);
  }
  assert.throws(() => api.logical({ kind: 'job_open' }), /required/);
});
test('each route of routes.tsv normalizes to its form', () => {
  const lines = fs.readFileSync(path.join(fixtures, 'routes.tsv'), 'utf8').trim().split('\n').filter(x => !x.startsWith('#'));
  assert.ok(lines.length > 35);
  for (const line of lines) { const [url, wanted, source] = line.split('\t'); assert.ok(source); assert.equal(api.normalizeRoute(url), wanted, source); }
});
test("step_key is the sending step's GITHUB_ACTION", t => {
  const { recorder: r } = rig(t); start(r); start(r, { step: 'explicit-step' });
  assert.deepEqual(rows(r).filter(row => row.kind === 'request_start').map(row => row.step_key), ['sending-step', 'explicit-step']);
});

// The one shared clock anchor.
test("the Runner.Worker's start is O on CLOCK_MONOTONIC; with no Runner.Worker there is no origin", () => {
  const stat = (pid, name, parent, ticks) => `${pid} (${name}) S ${parent} ${Array(17).fill('0').join(' ')} ${ticks} 0`;
  const reader = files => p => { if (!(p in files)) throw new Error(); return files[p]; };
  const host = { '/proc/44/stat': stat(44, 'a (child)', 33, 1200), '/proc/33/stat': stat(33, 'Runner.Worker', 1, 1000), '/proc/stat': 'cpu 1 2\nbtime 1700000000\n', '/proc/uptime': '20.00 0.00\n' };
  const order = [];
  const read = p => { order.push(p); return reader(host)(p); };
  const samples = [20000000000n, 20000000200n];
  assert.deepEqual(api.runnerContext({ pid: 44, read, ticks: 100, monotonic: () => { order.push('mono'); return samples.shift(); } }),
    { worker_start_ns: '10000000100', stepPid: 44, origin_estimate: { start_tick_ns: '10000000', uptime_resolution_ns: '10000000', sample_gap_ns: '200' } });
  assert.deepEqual(order, ['/proc/44/stat', '/proc/33/stat', 'mono', '/proc/uptime', 'mono']);
  assert.equal(api.processParents(44, reader(host)).workerPid, 33);
  // A container's step process: its parent pid reads 0 inside the container's PID namespace.
  const container = { '/proc/9/stat': stat(9, 'node', 7, 50), '/proc/7/stat': stat(7, 'sh', 0, 40), '/proc/uptime': '20.00 0.00\n' };
  assert.deepEqual(api.runnerContext({ pid: 9, read: reader(container), ticks: 100, monotonic: () => 20000000000n }), { worker_start_ns: null, stepPid: 7 });
  assert.deepEqual(api.processParents(9, reader(container)), { worker: null, workerPid: null, stepPid: 7 });
  // PID 1, the container's init, is never a step, though its parent pid reads 0 too.
  const orphan = { '/proc/9/stat': stat(9, 'node', 1, 50), '/proc/1/stat': stat(1, 'tail', 0, 1) };
  assert.equal(api.processParents(9, reader(orphan)), null);
  assert.deepEqual(api.runnerContext({ pid: 9, read: reader(orphan), ticks: 100 }), { worker_start_ns: null, stepPid: null });
});
test('the anchor is M, then W, then a closing monotonic sample, once, with contract v8 fields', () => {
  const order = []; let mono = 100n;
  const anchor = api.sampleAnchor('42', { monotonic: () => { order.push('mono'); return (mono += 150n) - 150n; }, wallMs: () => { order.push('wall'); return 1700000000123; } });
  assert.deepEqual(order, ['mono', 'wall', 'mono']);
  assert.deepEqual(anchor, { mono_clock: 'CLOCK_MONOTONIC', offset_origin_mono_ns: '42', mono_ns: '100', utc_ns: '1700000000123000000',
    utc_source: 'Date.now() integer milliseconds, times 1000000 to integer nanoseconds', utc_resolution_ns: '1000000', sample_gap_ns: '150' });
});
test('an event maps to floor_us(W + (O - M) + m) in integer arithmetic, keeping 123 ns and 987 ns apart', () => {
  // W + (O - M) is a whole microsecond here, so both offsets fall in that one stored microsecond.
  const anchor = { offset_origin_mono_ns: '1000000', mono_ns: '7000000', utc_ns: '1765000000000000000' };
  const a = api.anchoredEvent(anchor, 1000123n), b = api.anchoredEvent(anchor, 1000987n);
  assert.deepEqual([a.offset, b.offset], ['123', '987']); assert.equal(BigInt(b.offset) - BigInt(a.offset), 864n);
  assert.equal(a.utc, b.utc); assert.equal(a.utc, floorUtc(1765000000000000000n - 6000000n)); assert.equal(a.utc, '2025-12-06T05:46:39.994000Z');
  // A negative epoch floors to the earlier microsecond, never toward zero.
  const early = { offset_origin_mono_ns: '0', mono_ns: '1000', utc_ns: '0' };
  assert.equal(api.anchoredEvent(early, 1n).utc, '1969-12-31T23:59:59.999999Z');
  assert.equal(api.anchoredEvent(early, 0n).utc, '1969-12-31T23:59:59.999999Z');
  assert.equal(api.anchoredEvent(early, -1n).utc, '1969-12-31T23:59:59.999998Z');
  assert.equal(api.utcFromNs(-1000001n), '1969-12-31T23:59:59.998999Z'); assert.equal(api.utcFromNs(999n), '1970-01-01T00:00:00.000000Z');
  // A negative offset, an event before O, stays signed.
  assert.equal(api.anchoredEvent(anchor, 999877n).offset, '-123');
});
test("with a Runner.Worker origin the job_open holds one anchor, job_started_at is the anchor's UTC of O, and every event maps through it", t => {
  const x = anchoredRig(t); const r = x.recorder;
  const open = rows(r)[0]; const anchor = open.summary.clock_anchor;
  assert.deepEqual(Object.keys(open.summary), ['clock_anchor']); assert.deepEqual(Object.keys(anchor).sort(), anchorFields);
  assert.deepEqual(JSON.parse(fs.readFileSync(path.join(x.dir, 'context.json'), 'utf8')).anchor, anchor);
  assert.equal(open.job_started_at, mapped(anchor, 0)); assert.equal(r.context.job_started_at, open.job_started_at);
  assert.equal(BigInt(anchor.utc_ns) % 1000000n, 0n); assert.ok(BigInt(anchor.sample_gap_ns) >= 0n);
  const before = process.hrtime.bigint(); const n = start(r); response(r, n); const after = process.hrtime.bigint();
  const [s, a] = rows(r).filter(row => row.request_seq === n);
  for (const [row, time, offset] of [[s, 'request_started_at', 'request_offset_ns'], [a, 'response_at', 'response_offset_ns']]) {
    const e = BigInt(anchor.offset_origin_mono_ns) + BigInt(row[offset]);
    assert.ok(e >= before && e <= after, `${offset} is the event's own monotonic reading`);
    assert.equal(row[time], mapped(anchor, row[offset]));
  }
});
test('an anchored event with no direct monotonic observation keeps a null offset and its own UTC time; no offset is made from a UTC time', t => {
  const { recorder: r } = anchoredRig(t); const n = start(r);
  r.response(n, { status: 200, headers: {}, wallAt: '2026-12-06T01:02:03.987654321Z' });
  const row = rows(r).at(-1); assert.equal(row.response_offset_ns, null); assert.equal(row.response_at, '2026-12-06T01:02:03.987654Z');
  // A response with no observed time at all is never given the time its row is written.
  const m = start(r); r.response(m, { status: 200, headers: {} });
  assert.equal(rows(r).some(row => row.observation_id.endsWith(`/${m}/response`)), false);
  assert.equal(rows(r).at(-1).summary.reason, 'local_write_failed');
});
test('with no Runner.Worker origin, as in a container job, there is no anchor, offsets are null and the job start is null', t => {
  const { recorder: r } = rig(t); response(r, start(r));
  assert.equal(r.anchor, null); assert.equal(rows(r)[0].summary, null); assert.equal(r.context.job_started_at, null);
  for (const row of rows(r)) { assert.equal(row.request_offset_ns, null); assert.equal(row.response_offset_ns, null); assert.equal(row.job_started_at, null); }
  // An event's UTC is its own wall read: E alone, with no anchor, gives no time.
  const n = start(r); r.response(n, { status: 200, headers: {}, monoNs: process.hrtime.bigint() });
  assert.equal(rows(r).some(row => row.observation_id.endsWith(`/${n}/response`)), false);
});
test('eight processes of one anchored job use the open\'s one anchor and write no anchor of their own', async t => {
  const x = anchoredRig(t); const anchor = rows(x.recorder)[0].summary.clock_anchor;
  const script = `const a=require(${JSON.stringify(path.join(root, 'recorder.cjs'))});const r=new a.Recorder();for(let i=0;i<5;i++)r.start({method:'GET',url:'https://api.github.com/rate_limit',client:'node'});`;
  await Promise.all(Array.from({ length: 8 }, async () => { const child = spawn(process.execPath, ['-e', script], { env: x.env, stdio: ['ignore', 'pipe', 'pipe'] }); const [code] = await once(child, 'exit'); assert.equal(code, 0); }));
  assert.equal(rows(x.recorder).filter(row => row.kind === 'job_open').length, 1);
  const starts = rows(x.recorder).filter(row => row.kind === 'request_start'); assert.equal(starts.length, 40);
  for (const row of starts) assert.equal(row.request_started_at, mapped(anchor, row.request_offset_ns));
  assert.deepEqual(JSON.parse(fs.readFileSync(path.join(x.dir, 'context.json'), 'utf8')).anchor, anchor);
});

test('the recorder sends no network request from before open through close; a deliberate network variant fails outside safe', t => {
  const attempts = [];
  t.mock.method(net.Socket.prototype, 'connect', function (...args) {
    attempts.push(args);
    throw new Error('network disabled by the independent witness');
  });
  const x = rig(t); // The witness is already installed when openJob runs.
  start(x.recorder); response(x.recorder, '1'); close(x.recorder);
  const noNetwork = () => assert.equal(attempts.length, 0, 'outbound connection attempted');
  noNetwork();
  // safe catches the transport's throw, but cannot catch this witness's later assertion.
  x.recorder.safe(() => net.connect({ host: 'api.github.com', port: 443 }));
  assert.throws(noNetwork, /outbound connection attempted/);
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
  response(r, n); const row = rows(r).at(-1); assert.equal(row.charged_units, null); assert.equal(row.charge_upper_bound, '1'); assert.match(row.charge_basis, /docs\.github\.com.*graphql/);
});
test("GitHub's captured answer headers give the response row its status, rate fields and charge", t => {
  const { recorder: r } = rig(t);
  const repo = 'https://api.github.com/repos/cybermonklabs/legion';
  for (const [name, status, method, url, rate, charge] of [
    ['rest-200.txt', '200', 'GET', repo, ['core', '15000', '14099', '901', '1796631789'], ['unknown', null, null, '1']],
    ['rest-304.txt', '304', 'GET', repo, ['core', '15000', '14095', '905', '1796631789'], ['free', null, '0', null]],
    ['graphql-200.txt', '200', 'POST', 'https://api.github.com/graphql', ['graphql', '10000', '9343', '657', '1796629139'], ['charged_graphql', '1', '1', null]],
    ['artifact-302.txt', '302', 'GET', `${repo}/actions/artifacts/16039820224/zip`, ['core', '15000', '14080', '920', '1796631789'], ['unknown', null, null, '1']],
  ]) {
    const lines = fs.readFileSync(path.join(fixtures, 'headers', name), 'utf8').split('\n');
    const block = lines.filter(line => line !== '' && !line.startsWith('#'));
    assert.equal(/^HTTP\/1\.1 (\d{3}) /.exec(block[0])?.[1], status, name);
    // The captured GraphQL body's cost is retained in its header comment, not invented here.
    const cost = /data\.rateLimit\.cost was (\d+)/.exec(lines.filter(line => line.startsWith('#')).join('\n'))?.[1];
    const n = start(r, { method, url, body: method === 'POST' ? JSON.stringify({ query: '{rateLimit{cost limit remaining used resetAt}}' }) : undefined });
    r.response(n, { status, headers: block.slice(1).join('\r\n'), body: cost === undefined ? undefined : JSON.stringify({ data: { rateLimit: { cost: Number(cost) } } }), ...r.instant() });
    const row = rows(r).at(-1);
    assert.deepEqual([row.kind, row.request_seq, row.status], ['response', n, status], name);
    assert.deepEqual([row.rate_resource, row.rate_limit, row.rate_remaining, row.rate_used, row.rate_reset], rate, name);
    assert.deepEqual([row.charge_class, row.graphql_cost, row.charged_units, row.charge_upper_bound], charge, name);
  }
});
test("the job's credential is the repository's budget, none is anonymous, another is unmatched", t => {
  const { recorder: r } = rig(t); start(r); start(r, { authorization: '' }); start(r, { authorization: 'token different-synthetic-token' });
  assert.deepEqual(rows(r).filter(row => row.kind === 'request_start').map(r => [r.budget_owner_kind, r.budget_owner_id]), [['actions_repository', '42'], ['unknown', 'anonymous'], ['unknown', 'unmatched-credential']]);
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
  const { recorder: r } = rig(t); const n = start(r); response(r, n); const row = rows(r).at(-1);
  assert.equal(row.request_seq, n); assert.equal(row.observation_id, `${r.context.job_instance_id}/${n}/response`);
});
test("the close's digest equals the vector's", () => {
  const prior = JSON.parse(readVector('prior-array')); const c = JSON.parse(readVector('valid-close'));
  assert.equal(api.digest(prior), c.summary.observation_digest); assert.equal(api.canonical(api.logical(c)), readVector('valid-close', 'canonical.json'));
});
test('each line, from the channel and from the post part, parses to its row', { timeout: 30000 }, async t => {
  const sink = await testChannel(t);
  const { recorder: r } = rig(t, { API_RECORD_TEST_CHANNEL_PID: String(sink.pid) }); response(r, start(r)); const c = close(r);
  while (outputRows(sink.text()).length < 3) await once(sink.stdout, 'data');
  assert.deepEqual([...outputRows(sink.text()), ...c.rows], rows(r)); assert.deepEqual(c.rows.map(row => row.kind), ['job_close']);
});

test('equal logical rows with different written_at match the independent canonical bytes and SHA-256', () => {
  for (const name of ['equal-written-at-a', 'equal-written-at-b', 'changed-prior', 'valid-close']) {
    const row = JSON.parse(readVector(name)); const bytes = api.canonical(api.logical(row)); assert.equal(bytes, readVector(name, 'canonical.json')); assert.equal(crypto.createHash('sha256').update(bytes).digest('hex'), readVector(name, 'sha256').trim());
  }
  assert.equal(readVector('equal-written-at-a', 'canonical.json'), readVector('equal-written-at-b', 'canonical.json'));
});
test("equal records behind different GitHub log timestamps and prefixes match the independent canonical bytes and SHA-256", () => {
  const lines = ['equal-log-prefix-a', 'equal-log-prefix-b'].map(name => readVector(name, 'line'));
  assert.notEqual(lines[0], lines[1]);
  for (const text of lines) {
    // GitHub's timestamp and any unfinished step output come before the first record prefix.
    assert.match(text, /^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{7}Z /); assert.ok(text.endsWith('\n'));
    const payload = text.slice(text.indexOf('api-record: ') + 'api-record: '.length, -1);
    const bytes = api.canonical(api.logical(JSON.parse(payload)));
    assert.equal(bytes, payload); assert.equal(bytes, readVector('equal-written-at-a', 'canonical.json'));
    assert.equal(crypto.createHash('sha256').update(bytes).digest('hex'), readVector('equal-written-at-a', 'sha256').trim());
    assert.equal(api.digest([JSON.parse(payload), JSON.parse(readVector('equal-written-at-b'))]), api.digest([JSON.parse(payload)]));
  }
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
  assert.equal(api.canonical(prior.map(api.logical)), readVector('mutated-prior-array', 'canonical.json'));
  assert.equal(api.digest(prior), readVector('mutated-prior-array', 'sha256').trim()); assert.notEqual(api.digest(prior), c.summary.observation_digest);
});
test('canonicalization rejects invalid Unicode and nonfinite JSON and sorts UTF-16 keys', () => {
  assert.equal(api.canonical({ '\uE000': 1, '\u{1F600}': 2, '2': 3, '10': 4 }), '{"10":4,"2":3,"😀":2,"\uE000":1}');
  for (const value of [NaN, Infinity, '\uD800', undefined]) assert.throws(() => api.canonical(value));
});
test('valid GraphQL JSON at each size limit yields its bound or cost; valid oversized JSON stays unknown', t => {
  const { recorder: r } = rig(t);
  const sized = (object, bytes) => {
    const empty = JSON.stringify({ ...object, padding: '' });
    return JSON.stringify({ ...object, padding: 'x'.repeat(bytes - Buffer.byteLength(empty)) });
  };
  for (const [bytes, bound] of [[1024 * 1024, '1'], [1024 * 1024 + 1, null]]) {
    const body = sized({ query: '{viewer{login}}' }, bytes);
    assert.equal(Buffer.byteLength(body), bytes); assert.equal(JSON.parse(body).query, '{viewer{login}}');
    const n = start(r, { method: 'POST', url: 'https://api.github.com/graphql', body });
    response(r, n);
    assert.equal(rows(r).at(-1).charge_upper_bound, bound);
  }
  for (const [bytes, cost] of [[4 * 1024 * 1024, '7'], [4 * 1024 * 1024 + 1, null]]) {
    const body = sized({ data: { rateLimit: { cost: 7 } } }, bytes);
    assert.equal(JSON.parse(body).data.rateLimit.cost, 7);
    assert.equal(api.readGraphqlCost(body), cost);
    assert.equal(api.readGraphqlCost(zlib.gzipSync(body), 'gzip'), cost);
  }
  const n = start(r, { method: 'POST', url: 'https://api.github.com/graphql' });
  response(r, n, { headers: { 'content-encoding': 'gzip' }, body: Buffer.from('not gzip') });
  assert.equal(rows(r).at(-1).charge_class, 'unknown');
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
  const result = spawnSync(process.execPath, [path.join(root, 'cli.cjs'), 'start'], { env: x.env, input: JSON.stringify({ method: 'GET', url: 'https://api.github.com/rate_limit', authorization: TOKEN, body: REQUEST }), encoding: 'utf8' });
  assert.equal(result.status, 0); assert.match(result.stderr, /::warning::/); noSentinels(result.stderr + result.stdout);
});
test('all action require calls name node: standard-library modules, with no package or build output', () => {
  for (const name of fs.readdirSync(root).filter(x => x.endsWith('.cjs'))) {
    const text = fs.readFileSync(path.join(root, name), 'utf8');
    for (const match of text.matchAll(/\brequire\s*\(([^)]*)\)/g)) assert.match(match[1].trim(), /^['"]node:[a-z0-9_/-]+['"]$/, `${name}: ${match[1]}`);
  }
  for (const name of ['package.json', 'node_modules', 'dist']) assert.equal(fs.existsSync(path.join(root, name)), false);
});
test('the action has only the matrix, job-workflow, github-token, mode, upload-path and artifact-name inputs', () => {
  const text = fs.readFileSync(path.join(root, 'action.yml'), 'utf8');
  assert.deepEqual([...text.matchAll(/^ {2}([a-z-]+):$/gm)].map(m => m[1]), ['matrix', 'job-workflow', 'github-token', 'mode', 'upload-path', 'artifact-name']);
});

// The check-upload mode. Declared sentinels stand for each credential the check hands the reader.
const JOB = 'check-job-token-sentinel';
const GITHUB = 'check-github-token-sentinel';
const RUNTIME = 'check-runtime-token-sentinel';
const OIDC = 'check-oidc-token-sentinel';
const UPLOAD_CHECK_FAILED = '::error::API recorder: upload_check_failed\n';
const UNKNOWN_MODE = '::error::API recorder: unknown_mode\n';
// The reader of this action's own checkout, named from the repository's layout apart from check.cjs.
const READER = path.resolve(root, '..', '..', '..', 'tools', 'ci-reading', 'ci-reading.py');
// A stand-in python3 first on the PATH of a check-upload step. Its environment is the closed one
// under test, so it keeps each call's argv and environment in its own directory, prints a sentinel
// and the job token on both streams, and exits with the status its directory names.
function standIn(t, status = 0) {
  const temp = fs.mkdtempSync(path.join(process.env.TMPDIR || os.tmpdir(), 'api-record-check-'));
  t.after(() => fs.rmSync(temp, { recursive: true, force: true }));
  const bin = path.join(temp, 'bin');
  fs.mkdirSync(bin);
  fs.writeFileSync(path.join(bin, 'status'), String(status));
  fs.writeFileSync(path.join(bin, 'python3'), [
    `#!${process.execPath}`,
    "'use strict';",
    "const fs = require('node:fs'), path = require('node:path');",
    "fs.appendFileSync(path.join(__dirname, 'calls.jsonl'), JSON.stringify({ argv: process.argv.slice(2), env: process.env }) + '\\n');",
    "process.stdout.write('stand-in-stdout ' + process.env.GH_TOKEN + '\\n');",
    "process.stderr.write('stand-in-stderr ' + process.env.GH_TOKEN + '\\n');",
    "process.exitCode = Number(fs.readFileSync(path.join(__dirname, 'status'), 'utf8'));",
    ''].join('\n'), { mode: 0o755 });
  const upload = path.join(temp, 'upload');
  fs.mkdirSync(upload);
  fs.writeFileSync(path.join(upload, 'index.json'), '{}');
  const calls = () => {
    const file = path.join(bin, 'calls.jsonl');
    return fs.existsSync(file) ? fs.readFileSync(file, 'utf8').trim().split('\n').map(line => JSON.parse(line)) : [];
  };
  const env = { PATH: `${bin}${path.delimiter}${process.env.PATH}`, HOME: temp, RUNNER_TEMP: path.join(temp, 'runner'),
    INPUT_MODE: 'check-upload', 'INPUT_UPLOAD-PATH': `${upload}/`, 'INPUT_ARTIFACT-NAME': 'ci-reading-report',
    'INPUT_GITHUB-TOKEN': JOB, INPUT_MATRIX: 'null', 'INPUT_JOB-WORKFLOW': '.github/workflows/caller.yaml',
    GITHUB_TOKEN: GITHUB, ACTIONS_RUNTIME_TOKEN: RUNTIME, ACTIONS_ID_TOKEN_REQUEST_TOKEN: OIDC,
    NODE_OPTIONS: '--no-warnings', API_RECORD_TEST: '1', UNRELATED: 'unrelated-environment-sentinel' };
  return { temp, bin, upload, calls, env };
}
function entrypoint(file, env) { return spawnSync(process.execPath, [path.join(root, file)], { env, encoding: 'utf8' }); }

test('an unset, empty or record mode keeps the record open and its close', t => {
  for (const mode of [undefined, '', 'record']) {
    const x = rig(t); fs.rmSync(x.dir, { recursive: true });
    const env = { ...x.env };
    if (mode === undefined) delete env.INPUT_MODE; else env.INPUT_MODE = mode;
    const opened = entrypoint('main.cjs', env);
    assert.equal(opened.status, 0, opened.stderr); assert.equal(opened.stdout + opened.stderr, '');
    const r = new api.Recorder({ env: x.env });
    assert.equal(rows(r).filter(row => row.kind === 'job_open').length, 1, `mode ${mode}`);
    const closed = entrypoint('post.cjs', env);
    assert.equal(closed.status, 0, closed.stderr); assert.equal(closed.stderr, '');
    assert.equal(outputRows(closed.stdout).filter(row => row.kind === 'job_close').length, 1, `mode ${mode}`);
  }
});
test('an unknown mode fails main and post with one fixed line, and neither opens, checks nor closes', t => {
  for (const mode of ['check', 'Record', 'check-upload ', 'upload']) {
    const s = standIn(t);
    for (const file of ['main.cjs', 'post.cjs']) {
      const result = entrypoint(file, { ...s.env, INPUT_MODE: mode });
      assert.equal(result.status, 1, `${file} ${mode}`); assert.equal(result.stdout, ''); assert.equal(result.stderr, UNKNOWN_MODE);
    }
    assert.equal(fs.existsSync(path.join(s.env.RUNNER_TEMP, 'api-record')), false);
    assert.deepEqual(s.calls(), []);
    const x = rig(t);
    const post = entrypoint('post.cjs', { ...x.env, INPUT_MODE: mode });
    assert.equal(post.status, 1); assert.equal(post.stdout, ''); assert.equal(post.stderr, UNKNOWN_MODE);
    assert.equal(rows(x.recorder).some(row => row.kind === 'job_close'), false);
  }
});
test("a check opens no recorder and its post writes no close, so the record step's post alone closes", t => {
  const s = standIn(t);
  const x = rig(t);
  const env = { ...x.env, ...s.env, RUNNER_TEMP: x.temp };
  const before = rows(x.recorder);
  const checked = entrypoint('main.cjs', env);
  assert.equal(checked.status, 0, checked.stderr); assert.equal(checked.stdout + checked.stderr, '');
  assert.equal(s.calls().length, 1);
  assert.deepEqual(rows(x.recorder), before);
  const checkPost = entrypoint('post.cjs', env);
  assert.equal(checkPost.status, 0, checkPost.stderr); assert.equal(checkPost.stdout + checkPost.stderr, '');
  assert.equal(rows(x.recorder).some(row => row.kind === 'job_close'), false);
  const recordPost = entrypoint('post.cjs', { ...env, INPUT_MODE: 'record' });
  assert.equal(recordPost.status, 0, recordPost.stderr);
  assert.equal(outputRows(recordPost.stdout).filter(row => row.kind === 'job_close').length, 1);
  // In a job whose record step never opened, a check opens no late recorder.
  const lone = standIn(t);
  const result = entrypoint('main.cjs', lone.env);
  assert.equal(result.status, 0, result.stderr);
  assert.equal(fs.existsSync(path.join(lone.env.RUNNER_TEMP, 'api-record')), false);
});
test('an empty or absent path or name, or a missing root, fails with the fixed line before any child starts', t => {
  for (const [label, change] of [['empty path', { 'INPUT_UPLOAD-PATH': '' }], ['empty name', { 'INPUT_ARTIFACT-NAME': '' }],
    ['no path input', { 'INPUT_UPLOAD-PATH': null }], ['no name input', { 'INPUT_ARTIFACT-NAME': null }], ['missing root', 'missing']]) {
    const s = standIn(t);
    const env = { ...s.env, ...(change === 'missing' ? { 'INPUT_UPLOAD-PATH': `${path.join(s.temp, 'never-written')}/` } : change) };
    for (const key of Object.keys(env)) if (env[key] === null) delete env[key];
    const result = entrypoint('main.cjs', env);
    assert.equal(result.status, 1, label); assert.equal(result.stdout, '', label); assert.equal(result.stderr, UPLOAD_CHECK_FAILED, label);
    assert.deepEqual(s.calls(), [], label);
  }
});
test("the check starts the checkout's reader once, with only the path and name in argv and a closed environment", t => {
  const s = standIn(t);
  const result = entrypoint('main.cjs', s.env);
  assert.equal(result.status, 0, result.stderr); assert.equal(result.stdout + result.stderr, '');
  const [call, ...more] = s.calls();
  assert.deepEqual(more, []);
  assert.deepEqual(call.argv, [READER, '--check-upload', `${s.upload}/`, '--artifact-name', 'ci-reading-report']);
  assert.deepEqual(call.env, { PATH: s.env.PATH, HOME: s.env.HOME, GH_TOKEN: JOB, GITHUB_TOKEN: GITHUB,
    ACTIONS_RUNTIME_TOKEN: RUNTIME, ACTIONS_ID_TOKEN_REQUEST_TOKEN: OIDC });
  // A step with no OIDC request token and no GITHUB_TOKEN hands the child neither.
  const bare = standIn(t);
  const env = { ...bare.env };
  delete env.ACTIONS_ID_TOKEN_REQUEST_TOKEN; delete env.GITHUB_TOKEN;
  assert.equal(entrypoint('main.cjs', env).status, 0);
  assert.deepEqual(Object.keys(bare.calls()[0].env).sort(), ['ACTIONS_RUNTIME_TOKEN', 'GH_TOKEN', 'HOME', 'PATH']);
});
test('a failing or unstartable checker leaves only the fixed line: its output, its status and the token stay out of the log', t => {
  const s = standIn(t, 3);
  const result = entrypoint('main.cjs', s.env);
  assert.equal(result.status, 1); assert.equal(result.stdout, ''); assert.equal(result.stderr, UPLOAD_CHECK_FAILED);
  assert.equal(s.calls().length, 1);
  const lost = standIn(t);
  fs.rmSync(path.join(lost.bin, 'python3'));
  const unstarted = entrypoint('main.cjs', { ...lost.env, PATH: lost.bin });
  assert.equal(unstarted.status, 1); assert.equal(unstarted.stdout, ''); assert.equal(unstarted.stderr, UPLOAD_CHECK_FAILED);
});
test('checkUpload deletes the github-token input from the action environment first, and makes no connection', t => {
  const attempts = [];
  t.mock.method(net.Socket.prototype, 'connect', function (...args) {
    attempts.push(args);
    throw new Error('network disabled by the independent witness');
  });
  const { checkUpload } = local('../check.cjs');
  const s = standIn(t);
  const env = { ...s.env };
  assert.equal(checkUpload({ env }), true);
  assert.equal('INPUT_GITHUB-TOKEN' in env, false);
  assert.equal(s.calls()[0].env.GH_TOKEN, JOB);
  const early = { ...s.env, 'INPUT_UPLOAD-PATH': '' };
  assert.equal(checkUpload({ env: early }), false);
  assert.equal('INPUT_GITHUB-TOKEN' in early, false);
  assert.equal(s.calls().length, 1);
  assert.equal(attempts.length, 0, 'outbound connection attempted');
});
// This case starts the real reader beside this action, as a checkout holds it; the Bazel target
// api_record_gh_test (.github/scripts/BUILD.bazel) carries the reader's package in its runfiles.
test("through the real reader, the check refuses a held value, the job token's Basic form, a gzip member, a linked root and an unlisted name, and passes clean bytes", t => {
  const temp = fs.mkdtempSync(path.join(process.env.TMPDIR || os.tmpdir(), 'api-record-reader-'));
  t.after(() => fs.rmSync(temp, { recursive: true, force: true }));
  const upload = path.join(temp, 'upload');
  fs.mkdirSync(upload);
  const index = path.join(upload, 'index.json');
  const env = { PATH: process.env.PATH, HOME: temp, RUNNER_TEMP: path.join(temp, 'runner'), INPUT_MODE: 'check-upload',
    'INPUT_UPLOAD-PATH': `${upload}/`, 'INPUT_ARTIFACT-NAME': 'ci-reading-report', 'INPUT_GITHUB-TOKEN': JOB, ACTIONS_RUNTIME_TOKEN: RUNTIME };
  const check = (more = {}) => entrypoint('main.cjs', { ...env, ...more });
  const passes = label => { const result = check(); assert.equal(result.status, 0, label); assert.equal(result.stdout + result.stderr, '', label); };
  const refused = (result, label) => {
    assert.equal(result.status, 1, label); assert.equal(result.stdout, '', label); assert.equal(result.stderr, UPLOAD_CHECK_FAILED, label);
  };
  fs.writeFileSync(index, '{"name":"build (JDK-17)","head_branch":"legion/LEGION-17"}');
  passes('public GitHub text');
  fs.writeFileSync(index, `{"leak":"${JOB}"}`);
  refused(check(), 'the job token');
  fs.writeFileSync(index, Buffer.from(`x-access-token:${JOB}`).toString('base64'));
  refused(check(), "the job token's Basic form");
  fs.writeFileSync(index, zlib.gzipSync(`runtime ${RUNTIME}`));
  refused(check(), 'the runtime token in a gzip member');
  fs.writeFileSync(index, '{}');
  fs.symlinkSync(upload, path.join(temp, 'link'));
  refused(check({ 'INPUT_UPLOAD-PATH': `${path.join(temp, 'link')}/` }), 'a linked root, with its trailing slash');
  refused(check({ 'INPUT_ARTIFACT-NAME': 'not-a-reader-artifact' }), 'an unlisted artifact name');
  passes('the clean artifact again');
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
  const c = close(r); assert.deepEqual(c.row.summary.unacknowledged_ids, [refusedId]); assert.equal(c.rows.some(x => x.observation_id === refusedId), false);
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

test("the start and response CLI take the client's own monotonic reading and, with no anchor, its own wall times", t => {
  const cli = (x, args, descriptor) => spawnSync(process.execPath, [path.join(root, 'cli.cjs'), ...args], { env: { ...x.env, NODE_OPTIONS: `--require=${x.recorder.file('preload.cjs')}` }, input: JSON.stringify(descriptor), encoding: 'utf8' });
  const x = anchoredRig(t); const anchor = rows(x.recorder)[0].summary.clock_anchor;
  const origin = BigInt(anchor.offset_origin_mono_ns);
  let child = cli(x, ['start', '--mono-ns', String(origin + 123n)], { method: 'GET', url: 'https://api.github.com/rate_limit', client: 'go', authorization: TOKEN, started_at: '2001-01-01T00:00:00Z' });
  assert.equal(child.status, 0, child.stderr); const n = child.stdout.trim();
  child = cli(x, ['response', '--seq', n, '--mono-ns', String(origin + 987n)], { status: 200, headers: { 'x-ratelimit-remaining': '123', 'x-unsafe': TOKEN }, response_at: '2001-01-01T00:00:00Z' });
  assert.equal(child.status, 0, child.stderr);
  const [s, a] = rows(x.recorder).filter(row => row.request_seq === n);
  assert.deepEqual([s.request_offset_ns, a.response_offset_ns, a.rate_remaining], ['123', '987', '123']);
  assert.equal(s.request_started_at, mapped(anchor, 123)); assert.equal(a.response_at, mapped(anchor, 987));
  const y = rig(t);
  child = cli(y, ['start', '--mono-ns', '5'], { method: 'GET', url: 'https://api.github.com/rate_limit', client: 'go', started_at: '2026-12-06T01:02:03.000001999Z' });
  const m = child.stdout.trim();
  child = cli(y, ['response', '--seq', m, '--mono-ns', '6'], { status: 204, headers: {}, response_at: '2026-12-06T01:02:03.123456789Z' });
  assert.equal(child.status, 0, child.stderr);
  const [ys, ya] = rows(y.recorder).filter(row => row.request_seq === m);
  assert.deepEqual([ys.request_started_at, ys.request_offset_ns, ya.response_at, ya.response_offset_ns], ['2026-12-06T01:02:03.000001Z', null, '2026-12-06T01:02:03.123456Z', null]);
  noSentinels(JSON.stringify(rows(x.recorder)) + JSON.stringify(rows(y.recorder)));
  // No command reads a curl header block or retries the channel: the record line is written once.
  for (const command of ['flush', 'upload']) assert.equal(spawnSync(process.execPath, [path.join(root, 'cli.cjs'), command], { env: x.env, encoding: 'utf8' }).stderr, '::warning::API recorder: command_failed\n');
});

test('the ASCII-only prior array matches independent canonical bytes and SHA-256', () => {
  const prior = JSON.parse(readVector('ascii-prior-array'));
  assert.equal(api.canonical(prior.map(api.logical)), readVector('ascii-prior-array', 'canonical.json'));
  assert.equal(api.digest(prior), readVector('ascii-prior-array', 'sha256').trim());
  assert.match(readVector('ascii-prior-array', 'canonical.json'), /^[\x20-\x7E]+$/);
});
