// A test's recorder channel: a process whose fd 1 is a pipe that a cat drains, as a step's
// top-level process's fd 1 is a pipe to the runner. A test names its pid in
// API_RECORD_TEST_CHANNEL_PID, so its records are acknowledged as a step's are and no test walks up
// to a real Runner.Worker. It returns once that fd 1 is the pipe, so the job's open, written next,
// already goes through it.
'use strict';
const fs = require('node:fs');
const { spawn } = require('node:child_process');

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
module.exports = { drainedChannel };
