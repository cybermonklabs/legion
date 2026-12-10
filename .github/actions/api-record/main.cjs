// Node24 action entrypoint. Initialization failures warn, never fail the caller's job.
'use strict';
const local = require('node:module').createRequire(__filename);
try {
  local('./recorder.cjs').openJob();
} catch {
  // Do not expose an input, file contents, credential, or exception text.
  process.stderr.write('::warning::API recorder: initialization_failed\n');
}
