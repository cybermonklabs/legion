// A test-only first-write witness for preload.test.cjs. No workflow loads this file.
// Load after the preload with a second --require. The journal must already hold k starts
// when the client hands its k-th request to net.Socket.write, before kernel or TLS buffering
// can hide a late start. Only method, query-free path and start count are retained.
'use strict';
const fs = require('node:fs');
const net = require('node:net');
const path = require('node:path');
const witnessFile = process.env.API_RECORD_TEST === '1' ? process.env.API_RECORD_TEST_WITNESS : undefined;
if (witnessFile) {
  const journal = path.join(process.env.RUNNER_TEMP || '', 'api-record', 'journal.jsonl');
  const REQUEST_LINE = /^([A-Z]+) ([^ ?\r\n]*)\S* HTTP\/1\.1\r\n/;
  const write = net.Socket.prototype.write;
  let requests = 0;
  const starts = () => {
    let text = '';
    try { text = fs.readFileSync(journal, 'utf8'); } catch { /* No journal: no start. */ }
    return text.split('\n').filter(Boolean).filter(line => JSON.parse(line).kind === 'request_start').length;
  };
  const opening = chunk => {
    if (typeof chunk === 'string') return chunk.slice(0, 4096);
    if (ArrayBuffer.isView(chunk)) return Buffer.from(chunk.buffer, chunk.byteOffset, Math.min(chunk.byteLength, 4096)).toString('latin1');
    return '';
  };
  net.Socket.prototype.write = function witnessedWrite(...args) {
    const line = REQUEST_LINE.exec(opening(args[0]));
    if (line) {
      requests += 1;
      fs.appendFileSync(witnessFile, `${JSON.stringify({ request: requests, method: line[1], path: line[2], starts: starts() })}\n`);
    }
    return Reflect.apply(write, this, args);
  };
}
