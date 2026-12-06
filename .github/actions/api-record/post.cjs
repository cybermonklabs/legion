// Runs after the job's other post steps. The close excludes itself from its digest.
'use strict';
const local = require('node:module').createRequire(__filename);
local('./recorder.cjs').postJob().catch(() => {
  // Upstream error messages can contain headers, bodies or private writer settings.
  process.stderr.write('::warning::API recorder: finalization_failed\n');
});
