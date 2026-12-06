// Run one client with the recorder's shared socket forwarder, never a second HTTP relay.
// `forward --listen-env NAME -- <cmd>` gives that command a loopback URL whose requests go
// to api.github.com. The jj step's MISE_URL_REPLACEMENTS template is expanded in this child
// alone. `forward --curl --header-file FILE -- <args> <URL>` keeps curl's retry loop and
// stdio, replacing only an API URL's scheme and adding its Unix socket and header-file option.
'use strict';
const fs = require('node:fs');
const path = require('node:path');
const os = require('node:os');
const { spawn } = require('node:child_process');
const local = require('node:module').createRequire(__filename);
const api = local('./recorder.cjs');
const SIGNALS = ['SIGTERM', 'SIGINT', 'SIGHUP'];
const MISE_TEMPLATE = '{"https://api.github.com":"${API_RECORD_FORWARD_URL}"}';

async function command(argv, env) {
  const child = spawn(argv[0], argv.slice(1), { env, stdio: 'inherit' });
  const handlers = SIGNALS.map(signal => [signal, () => child.kill(signal)]);
  for (const [signal, handler] of handlers) process.on(signal, handler);
  try {
    return await new Promise(resolve => {
      child.once('error', () => resolve(127));
      child.once('exit', (code, signal) => resolve(signal ? 128 + os.constants.signals[signal] : code ?? 1));
    });
  } finally {
    for (const [signal, handler] of handlers) process.off(signal, handler);
  }
}

async function run(args, env = process.env) {
  const split = args.indexOf('--');
  const flags = split < 0 ? [] : args.slice(0, split);
  let argv = split < 0 ? [] : args.slice(split + 1);
  let headers = '', listenEnv = '', curl = false;
  for (let i = 0; i < flags.length; i++) {
    if (flags[i] === '--curl') curl = true;
    else if (flags[i] === '--header-file') headers = flags[++i] ?? '';
    else if (flags[i] === '--listen-env') listenEnv = flags[++i] ?? '';
    else { process.stderr.write('API recorder: unknown forward option\n'); process.exitCode = 2; return; }
  }
  if (!argv.length || (curl === Boolean(listenEnv)) || (!curl && !/^[A-Za-z_]\w*$/.test(listenEnv))) {
    process.stderr.write('API recorder: forward needs --listen-env NAME -- <cmd>, or --curl --header-file FILE -- <curl args> <URL>\n');
    process.exitCode = 2; return;
  }
  let url = null, connectTimeoutMs = 300000;
  if (curl) {
    // Refuse before launching curl, even with no recorder. TLS redirects cannot use the socket.
    for (let i = 0; i < argv.length - 1; i++) {
      const arg = argv[i];
      if (/^--location(?:-trusted)?(?:=|$)/.test(arg) || /^-[^-]*L/.test(arg)) {
        process.stderr.write('gh_read_curl: --location is not supported; read the redirect Location separately\n');
        process.exitCode = 2; return;
      }
      if (arg === '--connect-timeout' || arg.startsWith('--connect-timeout=')) {
        const value = arg === '--connect-timeout' ? argv[++i] : arg.slice('--connect-timeout='.length);
        const seconds = Number(value);
        if (Number.isFinite(seconds) && seconds > 0) connectTimeoutMs = seconds * 1000;
      }
    }
    try { url = new URL(argv.at(-1)); } catch { /* Let curl diagnose its own URL. */ }
    argv = ['curl', ...(headers ? ['-H', `@${headers}`] : []), ...argv];
  }
  let childEnv = { ...env }, work = null, listener = null, recorder = null;
  const miseTemplate = env.MISE_URL_REPLACEMENTS === MISE_TEMPLATE;
  // Without a recorder the same command uses its original URL and normal mise API routing.
  if (miseTemplate) delete childEnv.MISE_URL_REPLACEMENTS;
  const ready = env.RUNNER_TEMP && fs.existsSync(path.join(env.RUNNER_TEMP, 'api-record', 'ready'));
  if (ready && (!curl || (url && api.isApiHost(url.hostname) && ['https:', 'http:'].includes(url.protocol)))) {
    try {
      recorder = new api.Recorder({ env });
      if (curl) {
        work = fs.mkdtempSync(path.join(env.RUNNER_TEMP, 'curl-'));
        const socket = path.join(work, 's');
        listener = await api.forwardSocket(recorder, { listen: socket, client: 'curl', connectTimeoutMs });
        argv = [argv[0], '--unix-socket', socket, ...argv.slice(1, -1), argv.at(-1).replace(/^https:/i, 'http:')];
      } else {
        listener = await api.forwardSocket(recorder, { listen: { host: '127.0.0.1', port: 0 }, apiHost: 'api.github.com', client: 'mise' });
        const address = `http://127.0.0.1:${listener.address.port}`;
        childEnv[listenEnv] = address;
        if (miseTemplate) childEnv.MISE_URL_REPLACEMENTS = JSON.stringify({ 'https://api.github.com': address });
      }
    } catch {
      if (recorder) recorder.collectionError('forward_listen_failed');
      else process.stderr.write('::warning::API recorder: recorder_unavailable\n');
    }
  }
  try { process.exitCode = await command(argv, childEnv); }
  finally {
    if (listener) await listener.close(5000);
    if (work) fs.rmSync(work, { recursive: true, force: true });
  }
}
module.exports = { run };
