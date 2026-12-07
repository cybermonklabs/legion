// Temporary proof-helper checks. Local records only: no HTTP client or external request.
// Run: node --test .github/scripts/api-record-proof.test.cjs
'use strict';

const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const { spawnSync } = require('node:child_process');
const { test } = require('node:test');
const api = require('../actions/api-record/recorder.cjs');
const { drainedChannel } = require('../actions/api-record/test/channel.cjs');
const helper = path.join(__dirname, 'api-record-proof.cjs');
const clock = path.join(__dirname, 'api-record-proof-clock.py');

function rig(t, anchored = true) {
  const temp = fs.mkdtempSync(path.join(process.env.TMPDIR || os.tmpdir(), 'api-proof-test-'));
  t.after(() => fs.rmSync(temp, { recursive: true, force: true }));
  const env = { ...process.env, NODE_OPTIONS: '', RUNNER_TEMP: temp, API_RECORD_TEST: '1',
    API_RECORD_TEST_CHANNEL_PID: drainedChannel(t),
    GITHUB_REPOSITORY: 'example/project', GITHUB_REPOSITORY_ID: '42',
    GITHUB_WORKFLOW_REF: 'example/project/.github/workflows/api-record-proof.yaml@main',
    GITHUB_WORKFLOW_SHA: '0123456789abcdef0123456789abcdef01234567',
    GITHUB_EVENT_NAME: 'push', GITHUB_RUN_ID: '123', GITHUB_RUN_ATTEMPT: '1', GITHUB_JOB: 'unit-fixture',
    GITHUB_ACTION: 'unit-step', INPUT_MATRIX: '{}',
    'INPUT_JOB-WORKFLOW': '.github/workflows/api-record-proof.yaml', 'INPUT_GITHUB-TOKEN': 'unit-fixture-token' };
  const recorder = api.openJob({ env, runner: { worker_start_ns: anchored ? (process.hrtime.bigint() - 5000000000n).toString() : null } });
  const rowsFile = path.join(temp, 'rows.jsonl');
  return { temp, env, recorder,
    check(rows = recorder.rows(), args = []) {
      fs.writeFileSync(rowsFile, rows.map(row => JSON.stringify(row)).join('\n') + '\n');
      return spawnSync('python3', [clock, ...args, rowsFile], { env, encoding: 'utf8', timeout: 20000 });
    } };
}

test('a body-forged start clears the copied anchor summary and retains this job identity', t => {
  const x = rig(t);
  const run = spawnSync(process.execPath, [helper, 'payloads', x.temp], { env: x.env, encoding: 'utf8' });
  assert.equal(run.status, 0, run.stderr);
  assert.equal(run.stdout, '');
  const line = fs.readFileSync(path.join(x.temp, 'forged-line'), 'utf8').trimEnd();
  const forged = JSON.parse(line.slice('api-record: '.length));
  assert.equal(forged.summary, null);
  assert.equal(forged.kind, 'request_start');
  assert.equal(forged.job_instance_id, x.recorder.context.job_instance_id);
  assert.equal(forged.observation_id, `${forged.job_instance_id}/1000000/start`);
  assert.ok(JSON.parse(fs.readFileSync(path.join(x.temp, 'markdown.json'))).text.includes(`\n${line}\n`));
});

test('the clock checker accepts exact raw mappings and rejects all three faulty copies', t => {
  const x = rig(t);
  const base = BigInt(x.recorder.anchor.mono_ns);
  for (let n = 1n; n <= 12n; n++) {
    const seq = x.recorder.start({ method: 'GET', url: 'https://api.github.com/rate_limit', client: 'node',
      monoNs: base + n * 1000003n + 123n });
    x.recorder.response(seq, { status: 200, monoNs: base + n * 1000003n + 987654n });
  }
  const run = x.check(x.recorder.rows(), ['--controls']);
  assert.equal(run.status, 0, run.stdout + run.stderr);
  assert.equal((run.stdout.match(/failed, as required/g) || []).length, 3, run.stdout);
  assert.match(run.stdout, /each event UTC field replaced by a fresh Date.now\(\) reading/);
  assert.match(run.stdout, /a second job_open anchor that differs/);
  assert.match(run.stdout, /each response offset recomputed from its response_at/);
  const rows = x.recorder.rows();
  const response = rows.find(row => row.kind === 'response');
  response.request_started_at = '2020-01-01T00:00:00.000000Z';
  const wrong = x.check(rows);
  assert.equal(wrong.status, 1, wrong.stdout + wrong.stderr);
  assert.match(wrong.stdout, /request_started_at .*the mapping gives/);
});

test('the clock checker requires both offsets and every job start to stay null without an anchor', t => {
  const x = rig(t, false);
  const seq = x.recorder.start({ method: 'GET', url: 'https://api.github.com/rate_limit',
    wallAt: '2026-12-06T01:02:03.123456Z' });
  x.recorder.response(seq, { status: 200, monoNs: process.hrtime.bigint(), wallAt: '2026-12-06T01:02:04.654321Z' });
  const good = x.check();
  assert.equal(good.status, 0, good.stdout + good.stderr);
  const rows = x.recorder.rows();
  const response = rows.find(row => row.kind === 'response');
  response.request_offset_ns = '123';
  let wrong = x.check(rows);
  assert.equal(wrong.status, 1, wrong.stdout + wrong.stderr);
  assert.match(wrong.stdout, /request_offset_ns 123 in a job with no anchor/);
  response.request_offset_ns = null;
  response.job_started_at = response.response_at;
  wrong = x.check(rows);
  assert.equal(wrong.status, 1, wrong.stdout + wrong.stderr);
  assert.match(wrong.stdout, /non-null job_started_at in a job with no anchor/);
});

test('pagination needs exactly three independent tap witnesses and matching recognized producer rows', t => {
  const x = rig(t), trace = [];
  for (let page = 1; page <= 3; page++) {
    const endpoint = page === 1 ? '/repos/example/project/actions/runs/123/artifacts' : '/repositories/42/actions/runs/123/artifacts';
    const seq = x.recorder.start({ method: 'GET', url: `https://api.github.com${endpoint}?page=${page}`, client: 'gh' });
    x.recorder.response(seq, { status: 200, ...x.recorder.instant() });
    trace.push(['2026-12-06T10:00:00.000000Z', '2026-12-06T10:00:01.000000Z', 'api', 'api.github.com', 'GET', endpoint, '200', '', '', '', '', '', ''].join('\t'));
  }
  const traceFile = path.join(x.temp, 'api-trace.tsv');
  fs.writeFileSync(traceFile, trace.join('\n') + '\n');
  const check = () => spawnSync(process.execPath, [helper, 'evidence', 'pagination'], { env: x.env, encoding: 'utf8' });
  let run = check(); assert.equal(run.status, 0, run.stderr);
  fs.writeFileSync(traceFile, trace.slice(0, 2).join('\n') + '\n');
  run = check(); assert.equal(run.status, 1); assert.match(run.stderr, /independent tap/);
  fs.writeFileSync(traceFile, trace.join('\n') + '\n');
  const rows = x.recorder.rows(); rows.find(row => row.request_seq === '2' && row.kind === 'request_start').route = '/{unrecognized}';
  fs.writeFileSync(x.recorder.file('journal.jsonl'), rows.map(row => JSON.stringify(row)).join('\n') + '\n');
  run = check(); assert.equal(run.status, 1); assert.match(run.stderr, /unrecognized route/);
});

test('draft deletion evidence names its release id only with an independent HTTP 204', t => {
  const x = rig(t), work = path.join(x.temp, 'api-record-proof');
  fs.mkdirSync(work); fs.writeFileSync(path.join(work, 'draft-release-id'), '456\n');
  const traceFile = path.join(x.temp, 'api-trace.tsv');
  const row = ['2026-12-06T10:00:00.000000Z', '', 'api', 'api.github.com', 'DELETE', '/repos/example/project/releases/456', '204', '', '', '', '', '', ''];
  const check = () => spawnSync(process.execPath, [helper, 'draft-deletion'], { env: x.env, encoding: 'utf8' });
  fs.writeFileSync(traceFile, row.join('\t') + '\n');
  let run = check(); assert.equal(run.status, 0, run.stderr); assert.match(run.stdout, /release_id=456 HTTP=204/);
  row[6] = '403'; fs.writeFileSync(traceFile, row.join('\t') + '\n');
  run = check(); assert.equal(run.status, 1); assert.match(run.stderr, /deletion answer/);
});

for (const [name, early, terminal] of [
  ['early witness plus terminal row counts one request', true, true],
  ['early witness alone counts one request with unknown response and charge', true, false],
  ['terminal row alone still counts one request', false, true],
  ['neither independent head witness nor terminal row fails', false, false],
]) {
  test(`cancel comparison: ${name}`, t => {
    const x = rig(t);
    const seq = x.recorder.start({ method: 'POST', url: 'https://api.github.com/markdown', client: 'gh' });
    if (terminal) x.recorder.response(seq, { status: 200, headers: {
      'x-ratelimit-limit': '5000', 'x-ratelimit-remaining': '4998', 'x-ratelimit-used': '2',
      'x-ratelimit-reset': '1800000000', 'x-ratelimit-resource': 'core',
    }, ...x.recorder.instant() });
    const start = ['2026-12-06T10:00:00.000000Z', '', 'api', 'api.github.com', 'POST', '/markdown',
      '', '', '', '', '', '', 'request_start'];
    const answer = [start[0], '2026-12-06T10:00:01.000000Z', ...start.slice(2, 6),
      '200', '5000', '4998', '2', '1800000000', 'core', ''];
    const file = path.join(x.temp, 'cancel-step.log');
    const write = (heads = early ? [start] : [], answers = terminal ? [answer] : [], prefix = 'api-trace: ') => {
      const lines = [...x.recorder.rows().map(row => `api-record: ${JSON.stringify(row)}`),
        ...heads.map(row => `api-trace-start: ${row.join('\t')}`),
        ...answers.map(row => `${prefix}${row.join('\t')}`)];
      fs.writeFileSync(file, lines.map(line => `2026-12-06T10:00:02.1234567Z ${line}\n`).join(''));
    };
    const check = () => spawnSync(process.execPath, [helper, 'cancel-trace', file], { env: x.env, encoding: 'utf8' });
    write();
    let run = check();
    if (!early && !terminal) {
      assert.equal(run.status, 1, run.stdout + run.stderr);
      assert.match(run.stderr, /neither an independent head witness nor a terminal tap row/);
      t.diagnostic(`expected failure: ${run.stderr.trim()}`);
      return;
    }
    assert.equal(run.status, 0, run.stderr);
    assert.match(run.stdout, /1 record starts match 1 independent requests/);
    assert.match(run.stdout, terminal ? /answer=200/ : /answer=unknown/);
    assert.match(run.stdout, early && terminal ? /1 start\+terminal, 0 start only/ :
      early ? /0 start\+terminal, 1 start only \(answer and charge unknown\)/ : /1 terminal only/);
    t.diagnostic(run.stdout.trim());
    if (terminal) {
      // The live tap keeps its unprefixed mode-1 terminal echo in events mode too.
      write(undefined, undefined, '');
      run = check(); assert.equal(run.status, 0, run.stderr);
      answer[6] = '403'; write();
      run = check(); assert.equal(run.status, 1); assert.match(run.stderr, /differs from its independent answer/);
    }
    if (early) {
      write([start, start]);
      run = check(); assert.equal(run.status, 1); assert.match(run.stderr, /independent request.*have no record start/);
    }
  });
}

// Synthetic lines of one POST /markdown: its record lines, an early head and a terminal row.
function cancelLines(t, answered = 1) {
  const x = rig(t);
  for (let n = 0; n < answered; n++) {
    const seq = x.recorder.start({ method: 'POST', url: 'https://api.github.com/markdown', client: 'gh' });
    x.recorder.response(seq, { status: 200, headers: {
      'x-ratelimit-limit': '5000', 'x-ratelimit-remaining': '4998', 'x-ratelimit-used': '2',
      'x-ratelimit-reset': '1800000000', 'x-ratelimit-resource': 'core',
    }, ...x.recorder.instant() });
  }
  const start = ['2026-12-06T10:00:00.000000Z', '', 'api', 'api.github.com', 'POST', '/markdown', '', '', '', '', '', '', 'request_start'];
  const answer = [start[0], '2026-12-06T10:00:01.000000Z', ...start.slice(2, 6), '200', '5000', '4998', '2', '1800000000', 'core', ''];
  return { x,
    records: x.recorder.rows().map(row => `api-record: ${JSON.stringify(row)}`),
    head: `api-trace-start: ${start.join('\t')}`, terminal: answer.join('\t'),
    write(name, lines) {
      const file = path.join(x.temp, name);
      fs.writeFileSync(file, lines.map(line => `2026-12-06T10:00:02.1234567Z ${line}\n`).join(''));
      return file;
    },
    check: (...files) => spawnSync(process.execPath, [helper, 'cancel-trace', ...files], { env: x.env, encoding: 'utf8' }) };
}

// One record start, and an early head and a terminal row of equal start, method and path in two
// command streams: two step files, or two steps of one file. Paired across the streams they would
// pass for the one recorded request; each stream instead holds one unpaired request of its own,
// and one of the two has no record start.
test('cancel comparison: cross-stream witness pairs cannot hide a missing request', t => {
  const c = cancelLines(t);
  const held = ['##[group]Run held', ...c.records, c.head], other = ['##[group]Run other', c.terminal];
  // Control: within one stream the same head and terminal row are the recorded request's pair.
  let run = c.check(c.write('one-stream.log', [...held, c.terminal]));
  assert.equal(run.status, 0, run.stderr);
  assert.match(run.stdout, /1 record starts match 1 independent requests; 1 start\+terminal/);
  for (const files of [[c.write('held-step.log', held), c.write('other-step.log', other)], [c.write('job.log', [...held, ...other])]]) {
    run = c.check(...files);
    assert.equal(run.status, 1, run.stdout + run.stderr);
    assert.match(run.stderr, /1 independent request\(s\) of POST api\.github\.com \/markdown have no record start/);
    assert.doesNotMatch(run.stdout, /record starts match/);
    t.diagnostic(`expected failure: ${run.stderr.trim()}`);
  }
});

// Two heads and two terminal rows of equal start, method and path in one stream: which head goes
// with which row, and whether they are two requests or four, the lines cannot tell.
test('cancel comparison: equal heads and terminal rows within one stream are UNKNOWN, never a match', t => {
  const c = cancelLines(t, 2);
  const run = c.check(c.write('cancel-step.log', ['##[group]Run held', ...c.records, c.head, c.head, c.terminal, c.terminal]));
  assert.equal(run.status, 1, run.stdout + run.stderr);
  assert.match(run.stdout, /UNKNOWN pairing at cancel-step\.log:\d+: 2 head\(s\) and 2 terminal row\(s\)/);
  assert.match(run.stderr, /no unique head and terminal row pair/);
  assert.doesNotMatch(run.stdout, /record starts match/);
});
