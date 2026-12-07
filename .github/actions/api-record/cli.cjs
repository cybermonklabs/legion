// Explicit CLI entry: NODE_OPTIONS may have loaded recorder.cjs through the preload already.
'use strict';
const local = require('node:module').createRequire(__filename);
local('./recorder.cjs').cli().catch(() => {
  process.stderr.write('::warning::API recorder: command_failed\n');
});
