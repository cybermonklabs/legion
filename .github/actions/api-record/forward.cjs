// Run clients through recorder.cjs's shared relay, never a second HTTP implementation.
// --listen-env NAME chooses a command-local port; --listen 127.0.0.1:<port> --env NAME
// holds one fixed address for the whole command. The child receives NAME only while it listens.
// --curl --header-file FILE preserves curl's retry loop and stdio on a private Unix socket.
'use strict';
const fs = require('node:fs');
const path = require('node:path');
const os = require('node:os');
const net = require('node:net');
const { spawn } = require('node:child_process');
const local = require('node:module').createRequire(__filename);
const api = local('./recorder.cjs');
const MISE_TEMPLATE = '{"https://api.github.com":"${API_RECORD_FORWARD_URL}"}';
const NAME = /^[A-Za-z_]\w*$/;
const LISTEN = /^127\.0\.0\.1:(\d{1,5})$/;
const TOKEN_ENV = 'API_RECORD_TEST_FORWARD_TOKEN';
const ROUTES_FILE = path.join(__dirname, 'forward-routes.json');
function warn(reason) { process.stderr.write(`::warning::API recorder: ${reason}\n`); }

async function command(argv, env) {
  const child = spawn(argv[0], argv.slice(1), { env, stdio: 'inherit' });
  const handlers = api.RELAYED_SIGNALS.map(signal => [signal, () => child.kill(signal)]);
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

function forwardRoutes() {
  const entries = JSON.parse(fs.readFileSync(ROUTES_FILE, 'utf8'));
  if (!Array.isArray(entries)) throw new Error('forward routes are no list');
  return new Set(entries.map(entry => {
    if (entry === null || typeof entry !== 'object' || Object.keys(entry).sort().join() !== 'method,route'
        || !['GET', 'HEAD'].includes(entry.method) || !api.ROUTES.includes(entry.route)) throw new Error('forward route refused');
    return `${entry.method} ${entry.route}`;
  }));
}
function forwardToken(value) {
  if (!value) return null;
  if (!/^[\x21-\x7e]+$/.test(value)) { warn('forward_token_refused'); return null; }
  try { return { value, routes: forwardRoutes() }; } catch { warn('forward_routes_refused'); return null; }
}
// gVisor can allow a second SO_REUSEADDR bind beside a listener. Probe before binding too.
function answers(port) {
  return new Promise(resolve => {
    const socket = net.connect({ host: '127.0.0.1', port });
    const done = answered => { clearTimeout(timer); socket.destroy(); resolve(answered); };
    const timer = setTimeout(() => done(false), 2000);
    socket.once('connect', () => done(true));
    socket.once('error', () => done(false));
  });
}

async function fixedForward(port, name, argv, env) {
  const childEnv = { ...env };
  delete childEnv[TOKEN_ENV];
  delete childEnv[name];
  const miseTemplate = env.MISE_URL_REPLACEMENTS === MISE_TEMPLATE;
  if (miseTemplate) delete childEnv.MISE_URL_REPLACEMENTS;
  let recorder = null, listener = null;
  if (env.RUNNER_TEMP && fs.existsSync(path.join(env.RUNNER_TEMP, 'api-record', 'ready'))) {
    try {
      recorder = new api.Recorder({ env });
      if (port !== 0 && await answers(port)) throw new Error('the address answers');
      listener = await api.forwardSocket(recorder, { listen: { host: '127.0.0.1', port }, apiHost: 'api.github.com',
        client: 'mise', token: forwardToken(env[TOKEN_ENV]) });
      childEnv[name] = `http://127.0.0.1:${listener.address.port}`;
      if (miseTemplate) childEnv.MISE_URL_REPLACEMENTS = JSON.stringify({ 'https://api.github.com': childEnv[name] });
    } catch {
      if (recorder) recorder.collectionError('forward_listen_failed'); else warn('recorder_unavailable');
    }
  } else warn('recorder_unavailable');
  if (!listener && Object.hasOwn(env, 'API_ALLOCATION')) { process.exitCode = 1; return; }
  try { process.exitCode = await command(argv, childEnv); }
  finally { if (listener) await listener.close(5000); }
}

async function run(args, env = process.env) {
  const split = args.indexOf('--');
  const flags = split < 0 ? [] : args.slice(0, split);
  let argv = split < 0 ? [] : args.slice(split + 1);
  let headers = '', listenEnv = '', listen = null, fixedEnv = null, curl = false;
  for (let i = 0; i < flags.length; i++) {
    if (flags[i] === '--curl') curl = true;
    else if (flags[i] === '--header-file') headers = flags[++i] ?? '';
    else if (flags[i] === '--listen-env') listenEnv = flags[++i] ?? '';
    else if (flags[i] === '--listen') listen = flags[++i] ?? '';
    else if (flags[i] === '--env') fixedEnv = flags[++i] ?? '';
    else { process.stderr.write('API recorder: unknown forward option\n'); process.exitCode = 2; return; }
  }
  const fixed = listen !== null || fixedEnv !== null;
  const port = Number(LISTEN.exec(listen ?? '')?.[1] ?? NaN);
  if (!argv.length || [curl, Boolean(listenEnv), fixed].filter(Boolean).length !== 1 || (listenEnv && !NAME.test(listenEnv))
      || (fixed && !(port <= 65535 && NAME.test(fixedEnv ?? '')))) {
    process.stderr.write('API recorder: forward needs --listen-env NAME -- <cmd>, --listen 127.0.0.1:<port> --env NAME -- <cmd>, or --curl --header-file FILE -- <curl args> <URL>\n');
    process.exitCode = 2; return;
  }
  if (fixed) return fixedForward(port, fixedEnv, argv, env);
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
  const childEnv = { ...env };
  let work = null, listener = null, recorder = null;
  const miseTemplate = env.MISE_URL_REPLACEMENTS === MISE_TEMPLATE;
  if (miseTemplate) delete childEnv.MISE_URL_REPLACEMENTS;
  if (listenEnv) delete childEnv[listenEnv];
  const apiRequest = !curl || (url && api.isApiHost(url.hostname) && ['https:', 'http:'].includes(url.protocol));
  const ready = env.RUNNER_TEMP && fs.existsSync(path.join(env.RUNNER_TEMP, 'api-record', 'ready'));
  if (ready && apiRequest) {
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
      if (recorder) recorder.collectionError('forward_listen_failed'); else warn('recorder_unavailable');
    }
  }
  try {
    if (apiRequest && !listener && Object.hasOwn(env, 'API_ALLOCATION')) {
      if (!ready) warn('recorder_unavailable');
      process.exitCode = 1; return;
    }
    process.exitCode = await command(argv, childEnv);
  } finally {
    if (listener) await listener.close(5000);
    if (work) fs.rmSync(work, { recursive: true, force: true });
  }
}
module.exports = { run };
