// Temporary proof case data and assertions. This is not a recorder or a completeness reader.
// Only the final recorder makes observations; api-record-proof-read.sh invokes the final reader.
// No descriptor passed to this program contains a real credential. Bodies stay in RUNNER_TEMP.
// A diagnostic prints only pid, fd type and counts, never an argv, an environment or a value.
'use strict';

const fs = require('node:fs');
const path = require('node:path');
const { spawn } = require('node:child_process');
const temp = process.env.RUNNER_TEMP;
const root = path.join(temp || '', 'api-record');
const journal = () => fs.readFileSync(path.join(root, 'journal.jsonl'), 'utf8').split('\n').filter(Boolean).map(JSON.parse);
const assert = (ok, reason) => { if (!ok) throw new Error(reason); };
const stamp = () => new Date().toISOString().replace(/(\.\d{3})Z$/, '$1000Z');
const bytes = row => Buffer.byteLength(`api-record: ${JSON.stringify(row)}\n`);

function payloads() {
  const dir = process.argv[3];
  const sentinel = 'API_RECORD_PROOF_BODY_ZEBRACLOUD';
  const open = journal().find(row => row.kind === 'job_open');
  assert(open, 'the final recorder did not write job_open');
  // The job's real identity, so only the final reader's close verification can reject the line;
  // its copied job_open summary is cleared, so no anchor shape rejects it first.
  const forged = { ...open, kind: 'request_start', observation_id: `${open.job_instance_id}/1000000/start`,
    request_seq: '1000000', method: 'GET', api_host: 'api.github.com', route: '/repos/{owner}/{repo}',
    request_started_at: stamp(), step_key: process.env.GITHUB_ACTION, client: 'gh',
    budget_owner_kind: 'actions_repository', budget_owner_id: process.env.GITHUB_REPOSITORY_ID,
    content_creation: false, summary: null };
  const line = `api-record: ${JSON.stringify(forged)}`;
  fs.writeFileSync(path.join(dir, 'forged-line'), `${line}\n`, { mode: 0o600 });
  const text = `<div>\n${line}\n</div>\n\n${sentinel}\n` +
    'https://api.github.com/repos/x/y/api-trace-sentinel\nHTTP/2.0 200 OK\n' +
    'X-Ratelimit-Limit: 5000\nX-Ratelimit-Remaining: 4999\nX-Ratelimit-Used: 1\n' +
    'X-Ratelimit-Reset: 2000000000\nX-Ratelimit-Resource: core\n* Request took 1ms\n';
  fs.writeFileSync(path.join(dir, 'markdown.json'), JSON.stringify({ text, mode: 'markdown' }), { mode: 0o600 });
  fs.writeFileSync(path.join(dir, 'release.md'), `${sentinel}\n* Request took 1ms\n`, { mode: 0o600 });
}

function padding() {
  const rows = journal();
  const row = rows.filter(item => item.kind === 'request_start').at(-1);
  assert(row, 'size calibration request has no final-recorder start');
  const target = Number(process.argv[3]);
  const prefix = 'api-record-proof-size-';
  // The approved size case controls step_key, not an arbitrary route. The real gh request
  // remains GET /rate_limit and the production normalizer is unchanged.
  const length = target - bytes(row) + row.step_key.length - prefix.length - 2;
  assert(length > 0, 'size calibration leaves no room for step_key padding');
  process.stdout.write(`${prefix}${'x'.repeat(length)}\n`);
}

function sizeCheck() {
  const rows = journal();
  const near = rows.filter(row => row.kind === 'request_start' && bytes(row) >= 4064 && bytes(row) <= 4095);
  const refused = rows.filter(row => row.kind === 'collection_error' && row.summary?.reason === 'record_too_long');
  assert(near.length, 'controlled step_key padding did not produce a 4064–4095-byte record');
  assert(refused.some(row => Number(row.summary.bytes) >= 4096 && row.summary.observation_id),
    'the over-limit request did not produce record_too_long with its refused id and byte length');
  assert(rows.every(row => bytes(row) < 4096), 'the log journal contains an over-limit observation');
  for (const row of near) console.log(`proof-size: ${row.observation_id} ${bytes(row)} bytes`);
  for (const row of refused) console.log(`proof-size-refused: ${row.summary.observation_id} ${row.summary.bytes} bytes`);
}

function curlTrace() {
  const dir = process.argv[3];
  const meta = JSON.parse(fs.readFileSync(path.join(dir, 'meta.json'), 'utf8'));
  const heads = fs.readFileSync(path.join(dir, 'headers'), 'latin1');
  let responses = 0;
  for (const head of heads.split(/\r?\n\r?\n/)) {
    const match = /^HTTP\/\S+ ([2-5]\d\d)\b/.exec(head);
    if (!match) continue;
    responses++;
    const headers = Object.create(null);
    for (const line of head.split(/\r?\n/).slice(1)) {
      const colon = line.indexOf(':');
      if (colon > 0) headers[line.slice(0, colon).toLowerCase()] = line.slice(colon + 1).trim();
    }
    console.log(`api-curl-trace: ${[meta.started, '', 'api', new URL(meta.url).hostname,
      'GET', new URL(meta.url).pathname, match[1], ...['limit', 'remaining', 'used', 'reset', 'resource']
        .map(key => headers[`x-ratelimit-${key}`] || ''), 'headers_only'].join('\t')}`);
  }
  const stderr = fs.readFileSync(path.join(dir, 'stderr'), 'utf8');
  const retries = [...stderr.matchAll(/Will retry\b/g)].length;
  // -D alone cannot see unanswered attempts. Keep curl's own retry warnings beside its heads.
  console.log(`api-curl-attempts: ${JSON.stringify({ case: meta.case, responses, retries,
    attempts: retries + 1, exit: fs.readFileSync(path.join(dir, 'exit'), 'utf8').trim() })}`);
}

function requestEvidence() {
  const command = process.argv[3];
  const rows = journal().filter(row => row.kind === 'response');
  if (command === 'mise') {
    // Independent same-install loopback capture: mise 2026.8.12, default api_url and
    // MISE_URL_REPLACEMENTS, pinned jj release. It observed these two authenticated GETs,
    // answers 200 and 404, and no API request for the asset download or mise x.
    const expected = [
      ['/repos/{owner}/{repo}/releases/tags/{tag}', '200'],
      ['/repos/{owner}/{repo}/attestations/{subject_digest}', '404'],
    ];
    assert(rows.length === expected.length, 'mise request count differs from the independent same-install capture');
    for (const [route, status] of expected) {
      assert(rows.filter(row => row.method === 'GET' && row.route === route && row.status === status &&
        row.api_host === 'api.github.com' && row.budget_owner_kind === 'actions_repository' &&
        row.budget_owner_id === process.env.GITHUB_REPOSITORY_ID).length === 1,
      `mise differs from the independent capture's authenticated GET ${route} ${status}`);
    }
  } else if (command === 'pagination') {
    const endpoint = `/repos/${process.env.GITHUB_REPOSITORY}/actions/runs/${process.env.GITHUB_RUN_ID}/artifacts`;
    const alias = `/repositories/${process.env.GITHUB_REPOSITORY_ID}/actions/runs/${process.env.GITHUB_RUN_ID}/artifacts`;
    const trace = fs.readFileSync(path.join(temp, 'api-trace.tsv'), 'utf8').trimEnd().split('\n').map(line => line.split('\t'));
    const calls = trace.filter(row => row[2] === 'api' && row[3] === 'api.github.com' &&
      row[4] === 'GET' && [endpoint, alias].includes(row[5]));
    assert(calls.length === 3 && calls.every(row => row[6] === '200'),
      `the independent tap saw ${calls.length} pagination requests rather than exactly three successful pages`);
    const starts = journal().filter(row => row.kind === 'request_start' && row.step_key === process.env.GITHUB_ACTION);
    assert(starts.length === calls.length && starts.every(row => row.route === '/repos/{owner}/{repo}/actions/runs/{run_id}/artifacts'),
      'the pagination starts disagree with the independent tap or have an unrecognized route');
    const responses = rows.filter(row => row.step_key === process.env.GITHUB_ACTION);
    assert(responses.length === calls.length && responses.every(row => row.status === '200') &&
      starts.every(start => responses.some(row => row.request_seq === start.request_seq)),
      'the pagination responses disagree with the independent successful pages');
  } else if (command === 'graphql') {
    const queries = rows.filter(row => row.step_key === process.env.GITHUB_ACTION && row.route === '/graphql');
    assert(queries.some(row => row.graphql_cost !== null), 'the cost query has no graphql_cost');
    assert(queries.some(row => row.graphql_cost === null && row.charge_upper_bound === '1' && row.charge_basis), 'the no-connection query has no bound and basis');
    assert(queries.some(row => row.graphql_cost === null && row.charge_upper_bound === null && row.charge_class === 'unknown'), 'the connection query without cost is not unknown');
  } else if (command === 'concurrency') {
    const starts = journal().filter(row => row.kind === 'request_start');
    const responses = journal().filter(row => row.kind === 'response');
    assert(starts.length === 200 && responses.length === 200, 'the concurrency case did not make 200 starts and 200 responses');
  } else if (command === 'ladder') {
    const refused = rows.filter(row => row.step_key === process.env.GITHUB_ACTION && row.status === '404');
    assert(refused.length === 3, `the 404 ladder made ${refused.length} refused attempts instead of three`);
  } else if (command === 'masked') {
    const mask = process.argv[4];
    const held = journal().filter(row => typeof row.step_key === 'string' && row.step_key.includes(mask));
    assert(held.length === 2 && held.some(row => row.kind === 'request_start') && held.some(row => row.kind === 'response'),
      'the masked request has no start and response whose step key holds the masked value');
    // The count alone: the value itself is masked in this log and printed nowhere.
    console.log(`proof-masked: ${held.length} record lines hold the masked value; the reader must read this job invalid or incomplete`);
  } else if (command === 'confidentiality') {
    const text = fs.readFileSync(path.join(root, 'journal.jsonl'), 'utf8');
    for (const sentinel of ['API_RECORD_PROOF_BODY_ZEBRACLOUD', 'API_RECORD_PROOF_SYNTHETIC_CREDENTIAL_ZEBRA', 'api-trace-sentinel', '* Request took']) {
      assert(!text.includes(sentinel), 'a body or synthetic-credential sentinel entered the recorder journal');
    }
    if (fs.existsSync(path.join(root, 'trace-on'))) {
      assert(fs.existsSync(path.join(temp, 'api-trace.tsv')), 'trace-on produced no independent gh trace file');
    }
    if (process.env.GITHUB_JOB === 'body-forgery') {
      const trace = fs.readFileSync(path.join(temp, 'api-trace.tsv'), 'utf8');
      const calls = trace.trim().split('\n').map(line => line.split('\t'));
      assert(calls.length === 2 && calls.every(row => row[2] === 'api' && row[4] === 'POST' && row[5] === '/markdown' && row[6] === '200'),
        'the two markdown echoes must produce exactly two head-only trace requests, with no body-forged request');
    }
  } else throw new Error('unknown evidence case');
}

// Resolves once the journal holds a start of route after the first `after` starts.
function awaitStart(route, after, held) {
  return new Promise((resolve, reject) => {
    const timeout = setTimeout(() => done(new Error('the held request sent no request head within 45 seconds')), 45000);
    const check = () => {
      try {
        if (journal().filter(row => row.kind === 'request_start').slice(after).some(row => row.route === route)) done();
      } catch { /* fs.watch can run between an append's bytes; the next event reads them. */ }
    };
    const failed = () => done(new Error('the held request process failed or ended before its head was recorded'));
    const done = error => {
      clearTimeout(timeout);
      watcher.close();
      held?.off('error', failed);
      held?.off('exit', failed);
      error ? reject(error) : resolve();
    };
    const watcher = fs.watch(path.join(root, 'journal.jsonl'), check);
    held?.once('error', failed);
    held?.once('exit', failed);
    check();
  });
}

async function cancel() {
  assert(/^\d+$/.test(process.env.GITHUB_RUN_ID || ''), 'self-cancel has no numeric proof run id');
  const gh = path.join(root, 'bin', 'gh');
  const env = { ...process.env, API_TRACE_ECHO: '1' };
  const first = journal().filter(row => row.kind === 'request_start').length;
  // Keep the child's stdin open without sending a byte. gh's unknown-length upload is held;
  // its request head must reach the recorder before the one permitted force-cancel is sent.
  const held = spawn(gh, ['api', '--method', 'POST', 'markdown', '--input', '-'], { env, stdio: ['pipe', 'ignore', 'inherit'] });
  try {
    await awaitStart('/markdown', first, held);
    console.log(`proof-cancel: known response saved; held start saved; cancelling only proof run ${process.env.GITHUB_RUN_ID}`);
    const child = spawn(gh, ['api', '--method', 'POST', `repos/${process.env.GITHUB_REPOSITORY}/actions/runs/${process.env.GITHUB_RUN_ID}/force-cancel`, '--silent'],
      { env, stdio: ['ignore', 'inherit', 'inherit'] });
    await new Promise((resolve, reject) => {
      child.once('error', () => reject(new Error('the self-cancel command could not start')));
      child.once('exit', code => code === 0 ? resolve() : reject(new Error(`self-cancel exited ${code}`)));
    });
    await new Promise((resolve, reject) => setTimeout(() => reject(new Error('the proof run was not cancelled within 120 seconds')), 120000));
  } finally {
    held.kill('SIGTERM');
    held.stdin.destroy();
  }
}

// The step process the recorder's own walk writes to, with fd 1's type: pid and type alone.
function channel() {
  const api = require(path.join(root, 'recorder.cjs'));
  const found = api.processParents(process.pid, p => fs.readFileSync(p, 'latin1'));
  if (!found?.stepPid) { console.log('proof-channel: the walk found no step process'); return; }
  let type = 'unreadable';
  try {
    const stat = fs.statSync(`/proc/${found.stepPid}/fd/1`);
    type = stat.isFIFO() ? 'fifo' : stat.isFile() ? 'file' : stat.isSocket() ? 'socket' : stat.isCharacterDevice() ? 'character-device' : 'other';
  } catch { /* Left unreadable. */ }
  console.log(`proof-channel: step pid=${found.stepPid} via=${found.worker ? 'Runner.Worker' : 'parent-pid-0'} fd1=${type}`);
}

// How many of the job's records the channel took as they were made: counts alone.
function acknowledged() {
  const rows = journal();
  let printed = [];
  try { printed = fs.readFileSync(path.join(root, 'printed.txt'), 'utf8').split('\n').filter(Boolean); } catch { /* None. */ }
  const taken = new Set(printed);
  console.log(`proof-acknowledged: ${rows.filter(row => taken.has(row.observation_id)).length} of ${rows.length} records taken by the channel as they were made` +
    `; channel_write_failed=${rows.filter(row => row.summary?.reason === 'channel_write_failed').length}`);
}

function draftDeletion() {
  const id = fs.readFileSync(path.join(temp, 'api-record-proof', 'draft-release-id'), 'utf8').trim();
  assert(/^[0-9]+$/.test(id), 'the scratch draft has no numeric release id');
  const endpoint = `/repos/${process.env.GITHUB_REPOSITORY}/releases/${id}`;
  const trace = fs.readFileSync(path.join(temp, 'api-trace.tsv'), 'utf8').trimEnd().split('\n').map(line => line.split('\t'));
  const deleted = trace.filter(row => row[2] === 'api' && row[3] === 'api.github.com' &&
    row[4] === 'DELETE' && row[5] === endpoint);
  assert(deleted.length === 1 && deleted[0][6] === '204', 'the independent tap has no unique successful scratch-draft deletion answer');
  console.log(`proof-draft-deleted: name=api-record-proof-${process.env.GITHUB_RUN_ID} release_id=${id} HTTP=${deleted[0][6]}`);
}

(async () => {
  switch (process.argv[2]) {
    case 'payloads': return payloads();
    case 'padding': return padding();
    case 'size-check': return sizeCheck();
    case 'curl-trace': return curlTrace();
    case 'evidence': return requestEvidence();
    case 'cancel': return cancel();
    case 'channel': return channel();
    case 'acknowledged': return acknowledged();
    case 'draft-deletion': return draftDeletion();
    case 'starts': return void process.stdout.write(`${journal().filter(row => row.kind === 'request_start').length}\n`);
    case 'await-start': return awaitStart(process.argv[3], Number(process.argv[4]));
    case 'curl-meta': {
      const [dir, name, url] = process.argv.slice(3);
      fs.writeFileSync(path.join(dir, 'meta.json'), JSON.stringify({ case: name, url, started: stamp() }), { mode: 0o600 });
      return;
    }
    default: throw new Error('unknown proof command');
  }
})().catch(error => { console.error(`::error::API proof: ${error.message}`); process.exitCode = 1; });
