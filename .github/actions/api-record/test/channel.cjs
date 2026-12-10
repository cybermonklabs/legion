// A test's recorder channel: a process whose fd 1 is a pipe that a cat drains, as a step's
// top-level process's fd 1 is a pipe to the runner. A test names its pid in
// API_RECORD_TEST_CHANNEL_PID, so its records are acknowledged as a step's are and no test walks up
// to a real Runner.Worker. It returns once that fd 1 is the pipe, so the job's open, written next,
// already goes through it.
'use strict';
const fs = require('node:fs');
const { spawn } = require('node:child_process');
const { once } = require('node:events');

const pause = new Int32Array(new SharedArrayBuffer(4));
function drainedChannel(t) {
  const sink = spawn('bash', ['-c', 'exec 1> >(exec cat > /dev/null); exec sleep 3600'], { stdio: 'ignore', detached: true });
  t.after(() => { try { process.kill(-sink.pid, 'SIGKILL'); } catch { /* Already gone. */ } });
  const deadline = Date.now() + 10000;
  for (;;) {
    try { if (fs.statSync(`/proc/${sink.pid}/fd/1`).isFIFO()) return String(sink.pid); } catch { /* Not started yet. */ }
    if (Date.now() > deadline) throw new Error('the test channel never took its pipe');
    Atomics.wait(pause, 0, 0, 5);
  }
}
// Capturing variant: a real FIFO, with every byte retained for the channel assertions.
async function testChannel(t) {
  const sink = spawn('bash', ['-c', '"$1" -e \'process.stdout.write(String(process.pid)+"\\n");process.stdin.resume()\' | cat; exit "${PIPESTATUS[0]}"', 'api-record-channel', process.execPath], { detached: true, stdio: ['pipe', 'pipe', 'pipe'] });
  t.after(() => { try { process.kill(-sink.pid, 'SIGTERM'); } catch { /* Already gone. */ } });
  let seen = ''; sink.stdout.on('data', b => { seen += b; });
  while (!seen.includes('\n')) await once(sink.stdout, 'data');
  return { pid: Number(seen.split('\n', 1)[0]), stdout: sink.stdout, text: () => seen };
}
function outputRows(text) { return text.split('\n').slice(0, -1).filter(x => x.startsWith('api-record: ')).map(x => JSON.parse(x.slice(12))); }
module.exports = { drainedChannel, testChannel, outputRows };
