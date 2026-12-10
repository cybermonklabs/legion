// Runs after the job's other post steps. The close excludes itself from its digest. Only the record
// mode closes: a check-upload invocation's post does nothing, so it never writes an early close.
'use strict';
const local = require('node:module').createRequire(__filename);
const mode = process.env.INPUT_MODE || 'record';
if (mode === 'record') {
  local('./recorder.cjs').postJob().catch(() => {
    // Upstream error messages can contain headers, bodies or credentials.
    process.stderr.write('::warning::API recorder: finalization_failed\n');
  });
} else if (mode !== 'check-upload') {
  process.stderr.write('::error::API recorder: unknown_mode\n');
  process.exitCode = 1;
}
