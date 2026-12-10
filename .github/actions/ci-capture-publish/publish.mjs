// The Node main process of .github/actions/ci-capture-publish, the capture phase's one step.
//
// Its first statement reads the monotonic clock as T0. It starts the watchdog (watchdog.mjs) in
// its own session and waits up to 5 s for its confirmation, then decides the run's purpose from
// trusted context alone: the event, the branch, the attempt, the capture inputs and the
// proof-control file of the checkout, which only ci-reading.py --proof-control reads. For a
// capture it writes the capture-request input to a mode-0600 file. It starts the Python capture
// process in its own process group with a closed environment, gives it the job token once on a
// dedicated pipe, and exchanges the retention frames with it over two more. On handoff_ready it
// checks the handoff file and the ZIP before any send, the ZIP read whole for the exact value of
// every credential this process holds, sends P1 to P4 through send.mjs, sends the retention check,
// writes its publication records and the close record, waits for the Python process to end within
// the 15 s exit stage and exits with its closed exit reason in a
// ci-capture-lifecycle exit line. A Python process that outlives its exit stage gets TERM to its
// group 2 s before the stage ends and KILL at its end, and the run fails with
// capture_process_failed; only a validated job_timeout proof waits on after its no_handoff.
//
// Run as the action's main it calls main() with PRODUCTION; a test imports it and calls
// main(options), whose members are the test's parameters.

import { spawn } from 'node:child_process';
import { randomBytes } from 'node:crypto';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';

const T0 = process.hrtime.bigint();
const T0_AT = new Date();

const ACTION_DIR = path.dirname(fileURLToPath(import.meta.url));
const PROFILE_FILES = { publish_mjs_sha256: 'publish.mjs', send_mjs_sha256: 'send.mjs', watchdog_mjs_sha256: 'watchdog.mjs' };
const SECOND_NS = 1_000_000_000n;
const MS_NS = 1_000_000n;
// The part of the exit stage between the TERM to a Python group that outlived it and its end.
const EXIT_GRACE_MS = 2_000;

export const PRODUCTION = Object.freeze({
  // The watchdog's deadlines from T0.
  termAfterNs: 4_785n * SECOND_NS,
  killAfterNs: 4_800n * SECOND_NS,
  watchdogReadyMs: 5_000,
  watchdogArgv: Object.freeze([path.join(ACTION_DIR, 'watchdog.mjs')]),
  watchdogDelayMs: 0,
  python: 'python3',
  script: path.resolve(ACTION_DIR, '..', '..', '..', 'tools', 'ci-reading', 'ci-reading.py'),
  // The one-send transport and the P1, P3 and P4 response parsers are not on this branch yet:
  // with none given, publication refuses at its first send with publication_transport. send.mjs
  // calls the transport as transport(request, limits), its "transport interface".
  transport: undefined,
  parsers: undefined,
  wedgeAfterPythonStart: false,
  // The exit stage: after its last frame, the Python process ends within 15 s.
  exitStageMs: 15_000,
});

const sleep = (ms) => new Promise((resolve) => {
  setTimeout(resolve, ms);
});

function readAll(fd, max) {
  const buffer = Buffer.alloc(max);
  let length = 0;
  for (;;) {
    const read = fs.readSync(fd, buffer, length, max - length, null);
    if (read === 0 || length + read === max) return buffer.subarray(0, length + read);
    length += read;
  }
}

class Capture {
  constructor(send, config) {
    this.s = send;
    this.config = config;
    // The closed exit reason of a failure that no refusal names, by how far the run got.
    this.phase = 'publication_context';
    this.finished = false;
    this.stage = 'starting';
    this.purpose = null;
    this.control = null;
    this.python = null;
    this.pythonStarted = false;
    this.pythonGone = false;
    this.pythonStatus = null;
    this.handoff = null;
    this.artifactId = null;
    this.retentionStage = false;
    this.result = null;
    this.framesEnded = false;
    this.wake = null;
    this.dispositions = {};
    this.publication = { inFlight: null };
  }

  async run() {
    try {
      await this.steps();
    } catch (error) {
      await this.failed(error);
    }
  }

  async steps() {
    const { s } = this;
    const env = process.env;
    s.writeLifecycle(s.lifecycle('t0', 'node', T0, [process.pid], null, T0, T0_AT));
    // The secrets stay in this process's memory: no child, line or file receives them.
    this.jobToken = env['INPUT_GITHUB-TOKEN'];
    this.runtimeToken = env.ACTIONS_RUNTIME_TOKEN;
    this.resultsUrl = env.ACTIONS_RESULTS_URL;
    // The exact value of every credential this process holds, for the check of the ZIP before any send.
    this.credentials = [this.jobToken, this.runtimeToken, env.ACTIONS_ID_TOKEN_REQUEST_TOKEN];
    delete env['INPUT_GITHUB-TOKEN'];
    delete env.ACTIONS_RUNTIME_TOKEN;
    delete env.ACTIONS_RESULTS_URL;
    delete env.ACTIONS_ID_TOKEN_REQUEST_TOKEN;
    this.marker = randomBytes(16).toString('hex');
    await this.startWatchdog();
    if ((await this.decide()) === 'no_proof_control') return this.finish('no_proof_control');
    await this.startPython();
    return this.exchange();
  }

  async failed(error) {
    const { s } = this;
    const refusal = error instanceof s.Refusal;
    const reason = refusal && s.EXIT_REASONS.includes(error.code) ? error.code : this.phase;
    this.say(reason, refusal ? error.reason : `internal error (${error && error.name})`);
    await this.stop(reason);
  }

  say(reason, text) {
    this.s.writeOut(Buffer.from(`ci-capture-publish: ${reason}: ${text}\n`), 2);
  }

  base() {
    return this.s.recordBase({ runId: process.env.GITHUB_RUN_ID, purpose: this.purpose, handoff: this.handoff, t0Ns: T0 });
  }

  retention() {
    if (!this.retentionStage) return { state: 'not_checked', failure_code: null };
    if (this.result === null) return { state: 'no_reply', failure_code: null };
    return { state: this.result.state, failure_code: this.result.failure_code };
  }

  // Write the close record and the exit line, and exit. Nothing is sent after this.
  finish(reason) {
    if (this.finished) return;
    this.finished = true;
    const { s } = this;
    try {
      const request = this.publication.inFlight;
      if (request) {
        s.writeRecord(s.uncertainRecord(this.base(), request, 'terminated', { request_bytes: 0, response_header_bytes: 0, response_body_bytes: 0 }));
        this.dispositions[request.publication_sequence] = 'uncertain';
      }
      if (this.pythonStarted) {
        s.writeRecord(s.closeRecord(this.base(), { dispositions: this.dispositions, retention: this.retention(), exitReason: reason }));
      }
    } finally {
      s.writeLifecycle(s.lifecycle('exit', 'node', T0, [process.pid], reason));
      process.exit(s.SUCCESS_REASONS.includes(reason) ? 0 : 1);
    }
  }

  // Stop at once: TERM to the Python group, and exit.
  abort(reason, text) {
    if (this.finished) return;
    this.say(reason, text);
    this.signalPython('SIGTERM');
    this.finish(reason);
  }

  // Stop after a refusal: the Python process reads the end of its frame pipe, writes its own
  // records and ends; one that does not end within 5 s gets TERM.
  async stop(reason) {
    if (this.finished || this.stage === 'stopping') return;
    this.stage = 'stopping';
    if (this.python !== null && !this.pythonGone) {
      this.framesIn?.end();
      if (!(await this.waitExit(5_000))) {
        this.signalPython('SIGTERM');
        await this.waitExit(2_000);
      }
    }
    this.finish(reason);
  }

  // Signal the Python process group while its leader is still the process this run started.
  // Returns whether the signal reached that leader alive: false when it had ended, an exited
  // leader not yet reaped included, or when no signal was sent.
  signalPython(name) {
    if (this.python === null || this.pythonGone) return false;
    const stat = this.s.procStat(this.python.pid);
    if (stat === null || stat.starttime !== this.pythonStarttime) return false;
    try {
      process.kill(-this.python.pid, name);
    } catch {
      // The group ended between the read of its leader's /proc entry and the signal.
      return false;
    }
    return stat.state !== 'Z' && stat.state !== 'X';
  }

  waitExit(ms) {
    return Promise.race([this.exited.then(() => true), sleep(ms).then(() => false)]);
  }

  // Whether promise settles before the monotonic clock reaches atNs.
  before(promise, atNs) {
    const ms = Number((atNs - process.hrtime.bigint()) / MS_NS);
    return Promise.race([promise.then(() => true), sleep(Math.max(ms, 0)).then(() => false)]);
  }

  // The exit stage that starts now: the time of the TERM to a Python group that outlives it, and
  // its end.
  exitStage() {
    const endNs = process.hrtime.bigint() + BigInt(this.config.exitStageMs) * MS_NS;
    return { termNs: endNs - BigInt(EXIT_GRACE_MS) * MS_NS, endNs };
  }

  // Stop a Python process that outlived its exit stage: TERM to its group now, and KILL at endNs
  // to a group whose leader still lives.
  async stopBy(endNs) {
    this.stage = 'stopping';
    this.signalPython('SIGTERM');
    if (await this.before(this.exited, endNs)) return;
    this.signalPython('SIGKILL');
    await this.waitExit(1_000);
  }

  // Why a Python process that Node did not stop failed on its own, or null: it exited with an
  // integer status other than 0, or it still lives. A process ended by a signal has no status of
  // its own.
  ownFailure() {
    const status = this.pythonStatus;
    if (status === null) return 'the Python process did not end';
    if (status.code !== null && status.code !== 0) return `the Python process exited with status ${status.code}`;
    return null;
  }

  line(message) {
    return Buffer.concat([this.s.jcs(message), Buffer.from('\n')]);
  }

  toWatchdog(message) {
    return new Promise((resolve) => {
      this.watchdogPipe.write(this.line(message), () => resolve());
    });
  }

  async startWatchdog() {
    const { s, config } = this;
    if (config.watchdogDelayMs > 0) await sleep(config.watchdogDelayMs);
    const mainStat = s.procStat(process.pid);
    if (mainStat === null) return this.abort('lifecycle_watchdog', 'this process has no /proc entry for the watchdog to check');
    const child = spawn(process.execPath, config.watchdogArgv, { detached: true, stdio: ['ignore', 'inherit', 'inherit', 'pipe'], env: {} });
    child.on('error', () => this.watchdogLost());
    const pipe = child.stdio[3];
    if (child.pid === undefined || !pipe) return this.abort('lifecycle_watchdog', 'the watchdog did not start');
    pipe.on('error', () => {});
    const reader = new s.LineReader(pipe, 1_024);
    pipe.write(this.line({
      schema_version: 1, type: 'start', t0_ns: T0.toString(), term_ns: (T0 + BigInt(config.termAfterNs)).toString(),
      kill_ns: (T0 + BigInt(config.killAfterNs)).toString(), marker: this.marker, main_pid: process.pid,
      main_starttime: mainStat.starttime, mode: 'enabled',
    }));
    const answer = await Promise.race([reader.next(), sleep(config.watchdogReadyMs).then(() => ({}))]);
    let ready = false;
    if (answer.line !== undefined) {
      try {
        const message = s.strictParse(answer.line.subarray(0, answer.line.length - 1), 'lifecycle_watchdog');
        s.requireMembers(message, ['schema_version', 'type', 'pid'], 'lifecycle_watchdog', 'the watchdog answer');
        ready = message.schema_version === 1 && message.type === 'watchdog_ready' && message.pid === child.pid;
      } catch {
        ready = false;
      }
    }
    if (!ready) return this.abort('lifecycle_watchdog', `the watchdog did not confirm its start within ${config.watchdogReadyMs} ms`);
    this.watchdogPipe = pipe;
    // The pipe stays open while this process lives; its end is the watchdog's end.
    (async () => {
      while ((await reader.next()).line !== undefined);
      this.watchdogLost();
    })();
    return undefined;
  }

  watchdogLost() {
    this.abort('lifecycle_watchdog', "the watchdog's pipe ended");
  }

  context() {
    const env = process.env;
    return {
      repository: env.GITHUB_REPOSITORY, repository_id: env.GITHUB_REPOSITORY_ID, run_id: env.GITHUB_RUN_ID,
      purpose: this.purpose, reader_branch: env.GITHUB_REF_NAME, reader_revision: env.GITHUB_SHA, t0_ns: T0.toString(),
    };
  }

  pythonEnv() {
    const env = {};
    for (const name of [...this.s.PYTHON_ENV, ...this.s.RECORDER_ENV]) {
      if (process.env[name] !== undefined) env[name] = process.env[name];
    }
    env[this.s.LIFECYCLE_ENV] = this.marker;
    return env;
  }

  // The purpose of the run, and every check that needs no Python process, before any starts.
  async decide() {
    const { s } = this;
    const env = process.env;
    const code = 'publication_context';
    const require = (condition, reason) => {
      if (!condition) throw new s.Refusal(code, reason);
    };
    const event = env.GITHUB_EVENT_NAME;
    const refName = env.GITHUB_REF_NAME;
    const defaultBranch = env['INPUT_DEFAULT-BRANCH'];
    const mode = env['INPUT_CAPTURE-MODE'] ?? '';
    const request = env['INPUT_CAPTURE-REQUEST'] ?? '';
    s.checkRunAttempt(env.GITHUB_RUN_ATTEMPT);
    require(s.isText(refName) && env.GITHUB_REF === `refs/heads/${refName}`, 'GITHUB_REF is not the branch GITHUB_REF_NAME');
    for (const name of ['GITHUB_WORKSPACE', 'RUNNER_TEMP']) {
      const directory = env[name];
      require(s.isText(directory) && path.isAbsolute(directory) && fs.statSync(directory, { throwIfNoEntry: false })?.isDirectory(), `${name} is not a directory`);
    }
    const proofFile = path.join(env.GITHUB_WORKSPACE, '.github', 'ci-capture-proof.json');
    let present;
    try {
      fs.lstatSync(proofFile);
      present = true;
    } catch (error) {
      require(error.code === 'ENOENT', 'the proof-control file cannot be read');
      present = false;
    }
    // On the default branch only the file's absence is checked; nothing reads a file there.
    require(!present || refName !== defaultBranch, 'a proof-control file on the default branch');
    if (!present) {
      this.purpose = s.purposeForContext(event, refName, defaultBranch, env.GITHUB_RUN_ATTEMPT, mode, request, null);
      if (this.purpose === 'no_proof_control') return this.purpose;
    }
    const days = env.GITHUB_RETENTION_DAYS;
    if (days !== undefined && /^[0-9]+$/.test(days) && Number(days) < s.RETENTION_DAYS) {
      throw new s.Refusal('publication_retention', `GITHUB_RETENTION_DAYS names a maximum below ${s.RETENTION_DAYS} days`);
    }
    require(s.isRepository(env.GITHUB_REPOSITORY), 'GITHUB_REPOSITORY is not owner/name');
    require(s.isPD(env.GITHUB_REPOSITORY_ID) && s.isPD(env.GITHUB_RUN_ID), 'GITHUB_REPOSITORY_ID or GITHUB_RUN_ID is not a positive decimal string');
    require(s.isOid(env.GITHUB_SHA), 'GITHUB_SHA is not a full commit id');
    this.ids = s.backendIds(this.runtimeToken);
    this.origin = s.resultsOrigin(this.resultsUrl);
    require(s.isText(this.jobToken) && !/[\0\r\n]/.test(this.jobToken), 'the github-token input is missing or not one line');
    if (present) {
      this.control = await this.readProofControl(proofFile);
      this.purpose = s.purposeForContext(event, refName, defaultBranch, env.GITHUB_RUN_ATTEMPT, mode, request, this.control);
    }
    // Only a validated capture_proof with control job_timeout turns the deadline signals off; the
    // watchdog still acts when its pipe ends, and every send still refuses a passed deadline.
    if (this.purpose === 'capture_proof' && this.control.control === 'job_timeout') await this.toWatchdog({ schema_version: 1, type: 'disable' });
    return this.purpose;
  }

  // The one-line answer of ci-reading.py --proof-control, run once on the checkout's file.
  readProofControl(file) {
    const { s } = this;
    const code = 'publication_context';
    return new Promise((resolve, reject) => {
      const child = spawn(this.config.python, [this.config.script, '--proof-control', file], {
        cwd: process.env.GITHUB_WORKSPACE, stdio: ['ignore', 'pipe', 'inherit'], env: this.pythonEnv(),
      });
      const chunks = [];
      let size = 0;
      let settled = false;
      const settle = (fn, value) => {
        if (settled) return;
        settled = true;
        clearTimeout(timer);
        fn(value);
      };
      const timer = setTimeout(() => {
        child.kill('SIGKILL');
        settle(reject, new s.Refusal(code, 'the proof-control reader did not answer within 30 s'));
      }, 30_000);
      child.on('error', () => settle(reject, new s.Refusal(code, 'the proof-control reader did not start')));
      child.stdout.on('data', (chunk) => {
        size += chunk.length;
        if (size <= 4_096) chunks.push(chunk);
      });
      child.on('close', (status) => {
        const out = Buffer.concat(chunks);
        try {
          if (status !== 0 || size > 4_096 || out[out.length - 1] !== 0x0a || out.indexOf(0x0a) !== out.length - 1) {
            throw new s.Refusal(code, 'the proof-control reader refused the file or gave no one-line answer');
          }
          settle(resolve, s.checkProofControlAnswer(s.strictParse(out.subarray(0, out.length - 1), code)));
        } catch (error) {
          settle(reject, error);
        }
      });
    });
  }

  writeRequest(text) {
    const { s } = this;
    const code = 'publication_context';
    const directory = path.join(process.env.RUNNER_TEMP, 'ci-capture');
    const file = path.join(directory, 'capture-request.json');
    let fd;
    try {
      try {
        fs.mkdirSync(directory, { mode: 0o700 });
      } catch (error) {
        if (error.code !== 'EEXIST') throw error;
      }
      const stat = fs.lstatSync(directory);
      if (!stat.isDirectory()) throw new s.Refusal(code, 'the capture directory is not a directory');
      fs.chmodSync(directory, 0o700);
      const { O_WRONLY, O_CREAT, O_EXCL, O_NOFOLLOW } = fs.constants;
      fd = fs.openSync(file, O_WRONLY | O_CREAT | O_EXCL | O_NOFOLLOW, 0o600);
      // The umask may have cleared bits of 0600; the file must have exactly that mode.
      fs.fchmodSync(fd, 0o600);
      s.writeOut(Buffer.from(text, 'utf8'), fd);
    } catch (error) {
      if (error instanceof s.Refusal) throw error;
      throw new s.Refusal(code, 'the capture-request file cannot be written');
    } finally {
      if (fd !== undefined) fs.closeSync(fd);
    }
    return file;
  }

  async startPython() {
    const { s } = this;
    const env = process.env;
    const argv = [this.config.script];
    if (s.CHUNK_PURPOSES.includes(this.purpose)) {
      argv.push('--capture-chunk', '--capture-request', this.writeRequest(env['INPUT_CAPTURE-REQUEST']));
    } else {
      argv.push('--capture-publication-proof', '--proof-zip-bytes', this.purpose === 'transport_proof' ? '83000000' : '4096');
    }
    argv.push('--purpose', this.purpose, '--t0-ns', T0.toString(), '--frames-in', '3', '--frames-out', '4', '--token-fd', '5');
    if (this.purpose === 'capture_proof') {
      if (this.control.control !== null) argv.push('--control', this.control.control);
      if (this.control.consumer_control !== null) argv.push('--consumer-control', this.control.consumer_control);
    }
    this.phase = 'capture_process_failed';
    this.pythonStarted = true;
    // detached: the Python process leads its own process group (and session).
    const child = spawn(this.config.python, argv, {
      cwd: env.GITHUB_WORKSPACE, detached: true, stdio: ['ignore', 'inherit', 'inherit', 'pipe', 'pipe', 'pipe'], env: this.pythonEnv(),
    });
    this.python = child;
    this.exited = new Promise((resolve) => {
      child.on('exit', (code, signal) => {
        this.pythonGone = true;
        this.pythonStatus = { code, signal };
        resolve();
      });
      child.on('error', () => {
        if (child.pid !== undefined) return;
        this.pythonGone = true;
        this.pythonStatus = { code: null, signal: null };
        resolve();
      });
    });
    if (child.pid === undefined) {
      await this.exited;
      throw new s.Refusal('capture_process_failed', 'the Python process did not start');
    }
    // A child cannot be reaped before this process's loop runs, so its pid is still its own here.
    const stat = s.procStat(child.pid);
    this.pythonStarttime = stat === null ? null : stat.starttime;
    for (const stream of child.stdio.slice(3)) stream.on('error', () => {});
    if (this.pythonStarttime !== null) {
      await this.toWatchdog({ schema_version: 1, type: 'register', pid: child.pid, starttime: this.pythonStarttime });
    }
    const token = this.jobToken;
    this.jobToken = null;
    await Promise.race([new Promise((resolve) => child.stdio[5].end(`${token}\n`, () => resolve())), this.exited]);
    this.framesIn = child.stdio[3];
    this.frames = new s.LineReader(child.stdio[4], s.FRAME_MAX_BYTES);
    if (this.config.wedgeAfterPythonStart) {
      // The wedged main loop that a test asks for: nothing on this event loop runs again.
      for (;;);
    }
  }

  frameFault(text) {
    this.abort('publication_frame', text);
  }

  async exchange() {
    const { s } = this;
    const first = await this.frames.next();
    if (first.end) {
      this.say('capture_process_failed', 'the Python process ended before any frame');
      return this.stop('capture_process_failed');
    }
    if (first.error) return this.frameFault(first.error);
    let frame;
    try {
      frame = s.decodeFrame(first.line);
    } catch (error) {
      return this.frameFault(error instanceof s.Refusal ? error.reason : 'a malformed frame');
    }
    if (frame.type === 'no_handoff') return this.noHandoff();
    if (frame.type !== 'handoff_ready') return this.frameFault(`a ${frame.type} frame before handoff_ready or no_handoff`);
    return this.publishChunk(frame);
  }

  async noHandoff() {
    // The Python process ends after no_handoff, within the exit stage, which bounds both the wait
    // for the end of its frame pipe and the wait for its exit. Only a validated job_timeout proof
    // waits on, until the platform's job guard ends it.
    const exempt = this.purpose === 'capture_proof' && this.control !== null && this.control.control === 'job_timeout';
    const { termNs, endNs } = this.exitStage();
    const within = (promise) => (exempt ? promise.then(() => true) : this.before(promise, termNs));
    const next = this.frames.next();
    if (await within(next)) {
      if (!(await next).end) return this.frameFault('a frame after no_handoff');
      if (await within(this.exited)) {
        if (this.pythonStatus.code === 0) return this.finish('no_handoff');
        this.say('capture_process_failed', 'the Python process ended with a status other than 0');
        return this.finish('capture_process_failed');
      }
    }
    this.say('capture_process_failed', `the Python process did not end within its ${this.config.exitStageMs} ms exit stage`);
    await this.stopBy(endNs);
    return this.finish('capture_process_failed');
  }

  // Each frame after handoff_ready: only one retention_result, in answer to the check.
  monitor() {
    const { s } = this;
    (async () => {
      for (;;) {
        const item = await this.frames.next();
        if (this.finished || this.stage === 'stopping') return;
        if (item.end) {
          this.framesEnded = true;
          this.wake?.();
          return;
        }
        if (item.error) return this.frameFault(item.error);
        if (this.stage !== 'awaiting_result') return this.frameFault('a frame before the retention check, or after its result');
        let frame;
        try {
          frame = s.checkRetentionResult(s.decodeFrame(item.line), this.handoff, this.artifactId);
        } catch (error) {
          return this.frameFault(error instanceof s.Refusal ? error.reason : 'a malformed frame');
        }
        this.result = frame;
        this.stage = 'after_result';
        this.wake?.();
      }
    })().catch((error) => this.failed(error));
  }

  profileSha256() {
    const { s } = this;
    const profile = { protocol_sha256: s.PROTOCOL_SHA256 };
    try {
      for (const [member, name] of Object.entries(PROFILE_FILES)) profile[member] = s.h(fs.readFileSync(path.join(ACTION_DIR, name)));
    } catch {
      throw new s.Refusal('publication_handoff', 'an action file cannot be read for the profile');
    }
    return s.profileSha256(profile);
  }

  readFile(file, max, code, what) {
    const { s } = this;
    let fd;
    try {
      fd = fs.openSync(file, fs.constants.O_RDONLY | fs.constants.O_NOFOLLOW);
      const stat = fs.fstatSync(fd);
      if (!stat.isFile() || stat.size > max) throw new s.Refusal('publication_handoff', `the ${what} is not a regular file within its bound`);
      return { data: readAll(fd, stat.size + 1), mode: stat.mode & 0o777 };
    } catch (error) {
      if (error instanceof s.Refusal) throw error;
      throw new s.Refusal(code, `the ${what} cannot be read`);
    } finally {
      if (fd !== undefined) fs.closeSync(fd);
    }
  }

  // The handoff and ZIP are checked before any send: no held credential and no member name
  // outside the artifact's closed templates. Both ZIP checks refuse with publication_zip.
  readHandoff(frameHandoffId) {
    const { s } = this;
    const env = process.env;
    const code = 'publication_handoff';
    const file = path.join(env.RUNNER_TEMP, 'ci-capture', 'publication-handoff.json');
    const { data, mode } = this.readFile(file, s.RECORD_MAX_BYTES, code, 'handoff file');
    const handoff = s.acceptHandoff(data, {
      mode, frameHandoffId, profileSha256: this.profileSha256(), nowNs: process.hrtime.bigint(), context: this.context(),
    });
    const days = env.GITHUB_RETENTION_DAYS;
    if (days !== undefined && /^[0-9]+$/.test(days) && Number(days) < s.RETENTION_DAYS) {
      throw new s.Refusal('publication_retention', `GITHUB_RETENTION_DAYS names a maximum below ${s.RETENTION_DAYS} days`);
    }
    const reservation = handoff.reservations.find((item) => item.publication_sequence === 2);
    const zip = this.readFile(path.join(env.RUNNER_TEMP, handoff.zip_path), reservation.max_request_bytes, 'publication_zip', 'ZIP').data;
    if (zip.length !== handoff.zip_length) throw new s.Refusal(code, "the ZIP's length is not the handoff's");
    if (s.h(zip) !== handoff.zip_sha256) throw new s.Refusal(code, "the ZIP's SHA-256 is not the handoff's");
    const members = s.checkZipCredentials(zip, this.credentials);
    s.checkZipMembers(members, handoff.artifact_name);
    this.credentials = null;
    return { handoff, zip };
  }

  writeFrame(line) {
    return new Promise((resolve) => {
      if (!this.framesIn.writable) return resolve(false);
      return this.framesIn.write(line, (error) => resolve(!error));
    });
  }

  async publishChunk(ready) {
    const { s } = this;
    this.phase = 'publication_handoff';
    this.stage = 'publishing';
    this.monitor();
    const { handoff, zip } = this.readHandoff(ready.handoff_id);
    this.handoff = handoff;
    this.phase = 'publication_transport';
    Object.assign(this.publication, {
      handoff, zip, origin: this.origin, bearer: this.runtimeToken, ids: this.ids, transport: this.config.transport,
      parsers: this.config.parsers, base: this.base(), dispositions: this.dispositions,
    });
    this.artifactId = await s.publish(this.publication);
    // P1 to P4 succeeded: the chunk is published, and its retention is checked once.
    this.retentionStage = true;
    const deadline = BigInt(handoff.clock.deadline_ns);
    if (!this.framesEnded) {
      this.stage = 'awaiting_result';
      const check = s.encodeFrame({ schema_version: 1, type: 'retention_check', handoff_id: handoff.handoff_id, artifact_id: this.artifactId });
      if ((await this.writeFrame(check)) && this.result === null && !this.framesEnded) {
        const ms = Number((deadline - process.hrtime.bigint()) / 1_000_000n);
        await Promise.race([new Promise((resolve) => { this.wake = resolve; }), sleep(Math.max(ms, 0))]);
      }
    }
    // P4 does not make a failed Python process a success. Its end is a retention no_reply when it
    // died by a signal, or when Node's TERM reached it alive because no result came before the
    // deadline; an integer status other than 0 of its own, or no end within the exit stage after
    // the result, fails the run with capture_process_failed.
    let failure;
    if (this.result === null && !this.framesEnded) {
      // No result before the publication deadline: the retention is no_reply, and the Python
      // process that did not answer ends now.
      this.stage = 'stopping';
      const reached = this.signalPython('SIGTERM');
      await this.waitExit(EXIT_GRACE_MS);
      failure = reached ? null : this.ownFailure();
    } else {
      if (this.stage === 'awaiting_result') this.stage = 'after_result';
      this.framesIn.end();
      const { termNs, endNs } = this.exitStage();
      if (await this.before(this.exited, termNs)) {
        failure = this.ownFailure();
      } else {
        failure = `the Python process did not end within its ${this.config.exitStageMs} ms exit stage`;
        await this.stopBy(endNs);
      }
    }
    if (this.result !== null && this.result.state === 'rejected') {
      this.say('publication_retention_rejected', `the retention result is rejected with ${this.result.failure_code}`);
      return this.finish('publication_retention_rejected');
    }
    if (failure !== null) {
      this.say('capture_process_failed', `${failure} after P4`);
      return this.finish('capture_process_failed');
    }
    return this.finish('published');
  }
}

export async function main(options = {}) {
  const config = { ...PRODUCTION, ...options };
  const send = await import(pathToFileURL(path.join(ACTION_DIR, 'send.mjs')).href);
  await new Capture(send, config).run();
}

if (process.argv[1] !== undefined && import.meta.url === pathToFileURL(process.argv[1]).href) {
  main();
}
