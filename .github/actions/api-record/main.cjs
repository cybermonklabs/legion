// Node24 action entrypoint. An unset or empty mode is record, whose initialization failures warn,
// never fail the caller's job. check-upload opens no recorder and fails its step when the check fails.
'use strict';
const local = require('node:module').createRequire(__filename);
const mode = process.env.INPUT_MODE || 'record';
if (mode === 'record') {
  try {
    local('./recorder.cjs').openJob();
  } catch {
    // Do not expose an input, file contents, credential, or exception text.
    process.stderr.write('::warning::API recorder: initialization_failed\n');
  }
} else if (mode === 'check-upload') {
  let passed = false;
  try {
    passed = local('./check.cjs').checkUpload();
  } catch {
    passed = false;
  }
  if (!passed) {
    // One fixed line: no path, name, checker output, credential or exception text.
    process.stderr.write('::error::API recorder: upload_check_failed\n');
    process.exitCode = 1;
  }
} else {
  process.stderr.write('::error::API recorder: unknown_mode\n');
  process.exitCode = 1;
}
