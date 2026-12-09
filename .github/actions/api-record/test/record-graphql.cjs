// A shell harness's stand-in passes its actual GraphQL answer through this observer.
// Only the named case enables it; normal harness cases do not start a recorder.
'use strict';
const fs = require('node:fs');
const { spawn } = require('node:child_process');
const local = require('node:module').createRequire(__filename);
const api = local('../recorder.cjs');
const [dir, query] = process.argv.slice(2);
const body = fs.readFileSync(0);
// Own the pipe used by the test recorder, never CI's real output channel.
const sink = spawn(process.execPath, ['-e', 'process.stdin.resume()'], { stdio: ['pipe', 'pipe', 'ignore'] });
sink.stdout.resume();
try {
  const env = { API_RECORD_TEST: '1', API_RECORD_TEST_CHANNEL_PID: String(sink.pid), RUNNER_TEMP: dir,
    GITHUB_REPOSITORY: 'example/project', GITHUB_REPOSITORY_ID: '42', GITHUB_RUN_ID: '123',
    GITHUB_RUN_ATTEMPT: '1', GITHUB_JOB: 'test', GITHUB_EVENT_NAME: 'pull_request',
    GITHUB_WORKFLOW_REF: 'example/project/.github/workflows/test.yaml@main',
    API_RECORD_JOB_WORKFLOW: '.github/workflows/test.yaml', INPUT_MATRIX: '{}' };
  const recorder = api.openJob({ env, sourceDir: require('node:path').resolve(__dirname, '..') });
  const seq = recorder.start({ method: 'POST', url: 'https://api.github.com/graphql', client: 'gh', body: JSON.stringify({ query }) });
  recorder.response(seq, { status: 200, headers: { 'x-ratelimit-resource': 'graphql' }, body, ...recorder.instant() });
  process.stdout.write(body);
} finally { sink.kill(); }
