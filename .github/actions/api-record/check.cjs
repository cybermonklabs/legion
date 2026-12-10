// The action's check-upload mode: the reader's own pre-upload check, run once just before an upload step.
'use strict';
const fs = require('node:fs');
const path = require('node:path');
const { spawnSync } = require('node:child_process');

// The reader in this action's own checkout. It holds the artifact-name and member templates, the
// symbolic-link refusals and the gzip/ZIP member scan, so this action keeps no second copy of them.
const CHECKER = path.resolve(__dirname, '..', '..', '..', 'tools', 'ci-reading', 'ci-reading.py');
// The credentials the checker compares besides the job token, under the names it reads
// (UPLOAD_CREDENTIAL_ENV there), each passed only where this step's environment holds it.
const HELD = ['GITHUB_TOKEN', 'ACTIONS_RUNTIME_TOKEN', 'ACTIONS_ID_TOKEN_REQUEST_TOKEN'];

// True only when the checker ran once and exited 0. It prints nothing: the entrypoint prints the one
// fixed failure line, and the child's output is discarded, so no credential or path reaches the log.
function checkUpload({ env = process.env } = {}) {
  const token = env['INPUT_GITHUB-TOKEN'] ?? env.GH_TOKEN ?? '';
  delete env['INPUT_GITHUB-TOKEN'];
  const uploadPath = env['INPUT_UPLOAD-PATH'] || '';
  const name = env['INPUT_ARTIFACT-NAME'] || '';
  // The checker reads an absent path as an artifact with no bytes, so the inputs are required here.
  if (!uploadPath || !name || !fs.existsSync(uploadPath)) return false;
  const closed = {};
  for (const key of ['PATH', 'HOME']) if (env[key]) closed[key] = env[key];
  if (token) closed.GH_TOKEN = token;
  for (const key of HELD) if (env[key]) closed[key] = env[key];
  const child = spawnSync('python3', [CHECKER, '--check-upload', uploadPath, '--artifact-name', name],
    { env: closed, stdio: 'ignore' });
  return child.error === undefined && child.status === 0;
}

module.exports = { checkUpload, CHECKER };
