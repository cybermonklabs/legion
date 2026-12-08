"use strict";
/** Playwright 1.64.1 observation only. Never rewrite source, transforms or cache entries.
 * Export proxies are installed before consumers bind the bundled, getter-only exports.
 * registerHooks is installed OUTSIDE Playwright's short-circuiting transform before its graph.
 * Starts are persisted before work: neither a killed worker nor an unfinished import is a zero. */
const { AsyncLocalStorage } = require("node:async_hooks");
const { createHash, randomUUID } = require("node:crypto");
const { tracingChannel } = require("node:diagnostics_channel");
const fs = require("node:fs");
const Module = require("node:module");
const { tmpdir } = require("node:os");
const path = require("node:path");
const { performance } = require("node:perf_hooks");
const { fileURLToPath } = require("node:url");

const ciKeys = ["GITHUB_RUN_ID", "GITHUB_RUN_ATTEMPT", "GITHUB_JOB", "RUNNER_NAME", "GITHUB_SHA"];
const prefix = "DISPATCH_E2E_MODULE_TIMING_";
const handoffKey = "DISPATCH_E2E_MODULE_TIMING_HANDOFF";
const enabled =
  process.env.GITHUB_ACTIONS === "true" || process.env.DISPATCH_E2E_MODULE_TIMING === "1";
const storage = new AsyncLocalStorage();
const originalLoad = Module._load;
const originalRead = fs.readFileSync;
const registerHooks = Module.registerHooks;
const contexts = new Map();
const records = [];
const observations = [];
const counts = {};
const firstLoads = new Map();
const transferredCachePaths = new Set();
const proxies = new WeakMap();
let state;
let commonPath;
let sequence = 0;
let nextSpan = 0;
let loading;
let hook;
const hooks = { resolve: 0, load: 0 };
let setupFiles = new Set();
let teardownFiles = new Set();
let reporterFiles = new Set();

function now() {
  return process.hrtime.bigint().toString();
}
/** Cumulative counters: user/system CPU microseconds of the whole process (every thread), and the
 * main thread's event-loop idle/active milliseconds. Until that loop starts Node reports zeros,
 * so the loop is recorded as unknown (null) rather than as zero. */
function resources() {
  const atNs = now();
  const cpu = process.cpuUsage();
  const loop = performance.nodeTiming.loopStart <= 0 ? null : performance.eventLoopUtilization();
  return {
    atNs,
    cpuUserUs: cpu.user,
    cpuSystemUs: cpu.system,
    eventLoop: loop && { idleMs: loop.idle, activeMs: loop.active },
  };
}
function sha(text, algorithm = "sha256") {
  return createHash(algorithm).update(text).digest("hex");
}
function writeStderr(text) {
  const buffer = Buffer.from(text);
  let pause;
  for (let offset = 0; offset < buffer.length; ) {
    try {
      offset += fs.writeSync(2, buffer, offset, buffer.length - offset);
    } catch (error) {
      if (error.code !== "EAGAIN") throw error;
      pause ??= new Int32Array(new SharedArrayBuffer(4));
      Atomics.wait(pause, 0, 0, 1);
    }
  }
}
function identity() {
  return {
    invocationId: state.invocation.invocationId,
    role: state.role,
    pid: process.pid,
    nodeVersion: process.version,
    workerIndex:
      state.role === "worker" && process.env.TEST_WORKER_INDEX !== undefined
        ? Number(process.env.TEST_WORKER_INDEX)
        : null,
    parallelIndex:
      state.role === "worker" && process.env.TEST_PARALLEL_INDEX !== undefined
        ? Number(process.env.TEST_PARALLEL_INDEX)
        : null,
    argv: state.invocation.argv,
    ci: state.ci,
    provenance: state.provenance,
  };
}
function persist(kind, value) {
  const item = { ...identity(), seq: sequence++, ...value };
  if (state.role === "worker") {
    state.ledgerFd ??= fs.openSync(path.join(state.directory, `${process.pid}.jsonl`), "a");
    fs.appendFileSync(state.ledgerFd, `${JSON.stringify({ kind, item })}\n`);
  } else (kind === "record" ? records : observations).push(item);
  return item;
}
function observe(event, details = {}) {
  return persist("observation", { event, atNs: now(), ...details });
}
function validCode(content) {
  const text = String(content);
  const newline = text.indexOf("\n");
  return (
    newline === 43 &&
    text.startsWith("// ") &&
    sha(text.slice(newline + 1), "sha1") === text.slice(3, newline)
  );
}
function cacheSnapshot(directory) {
  const entries = [];
  function visit(folder) {
    let children;
    try {
      children = fs.readdirSync(folder, { withFileTypes: true });
    } catch (error) {
      if (error.code === "ENOENT") return;
      throw error;
    }
    for (const child of children) {
      const file = path.join(folder, child.name);
      if (child.isDirectory()) visit(file);
      else if (child.isFile() && file.endsWith(".js")) {
        const content = originalRead(file);
        entries.push({ path: file, sha256: sha(content), valid: validCode(content) });
      }
    }
  }
  visit(directory);
  return entries.sort((a, b) => a.path.localeCompare(b.path));
}
function start(role, mode) {
  if (state || !enabled) return;
  const inherited = role === "worker" ? JSON.parse(process.env[handoffKey] || "null") : null;
  const directory =
    inherited?.directory || fs.mkdtempSync(path.join(tmpdir(), "dispatch-module-timing-"));
  const ci = Object.fromEntries(ciKeys.map((key) => [key, process.env[key] ?? null]));
  const provenance =
    process.env.GITHUB_ACTIONS === "true" ||
    process.env.DISPATCH_E2E_MODULE_TIMING_CI === "1" ||
    ciKeys.some((key) => ci[key] !== null)
      ? "ci"
      : "local";
  const invocation = inherited?.invocation || {
    version: 2,
    boundary: "playwright-1.64.1:awaited-loader-calls",
    invocationId: randomUUID(),
    runnerPid: process.pid,
    nodeVersion: process.version,
    argv: [...process.argv],
    ci,
    provenance,
  };
  const cacheDir =
    process.env.PWTEST_CACHE_DIR ||
    path.join(
      tmpdir(),
      `playwright-transform-cache${process.platform === "win32" ? "" : `-${process.geteuid?.()}`}`
    );
  state = {
    role,
    directory,
    invocation,
    ci,
    provenance,
    cacheDir,
    gaps:
      mode === "early"
        ? []
        : [
            "late registration: config static graph and complete loadTestFile call counts unobserved",
          ],
  };
  if (role === "runner") {
    process.env[handoffKey] = JSON.stringify({ directory, invocation });
    writeStderr(`${prefix}BEGIN ${JSON.stringify(invocation)}\n`);
  } else if (!inherited) state.gaps.push("worker has no invocation handoff");
  if (
    typeof Module.registerHooks !== "function" ||
    process.env.PLAYWRIGHT_FORCE_ASYNC_LOADER ||
    process.env.PW_DISABLE_TS_ESM ||
    "Bun" in globalThis
  )
    state.gaps.push(
      "unsupported runtime: Node synchronous registerHooks with Playwright's sync ESM loader required"
    );
  observe("process-start", {
    mode,
    bootstrap:
      role === "worker"
        ? "playwright/lib/worker/workerProcessEntry.js"
        : "playwright/lib/cli/testActions.js:runTests",
    cacheDir,
    cacheEntries: cacheSnapshot(cacheDir),
    gaps: state.gaps,
  });
  fs.readFileSync = observeCacheRead;
  if (typeof registerHooks === "function") {
    Module.registerHooks = function (...args) {
      const result = Reflect.apply(registerHooks, this, args);
      // installTransformIfNeeded registers Playwright's hook within the config call.
      // Register ours after it returns, also covering a CommonJS config's require().
      if (storage.getStore()?.phase === "config") installHooks();
      return result;
    };
  }
  process.once("exit", finish);
  const channel = tracingChannel("module.import");
  channel.start.subscribe((context) => {
    if (!context.parentURL?.endsWith("/playwright/lib/common/index.js")) return;
    installHooks();
    if (mode === "late" && context.url?.startsWith("file:")) {
      const file = fileURLToPath(context.url);
      const span = beginSpan("import-only", file, "setup");
      contexts.set(context, span);
    }
  });
  channel.asyncEnd.subscribe((context) => {
    const span = contexts.get(context);
    if (!span) return;
    contexts.delete(context);
    endSpan(span, context.error === undefined ? "settled" : "failed");
  });
  if (mode === "late") installHooks();
}
function finish() {
  observe("process-end", { counts, hooks, loads: firstLoads.size, gaps: state.gaps });
  if (state.role !== "runner") {
    fs.closeSync(state.ledgerFd);
    return;
  }
  for (const name of fs.readdirSync(state.directory).sort()) {
    if (!/^\d+\.jsonl$/.test(name)) continue;
    const lines = originalRead(path.join(state.directory, name), "utf8").trimEnd().split("\n");
    for (const line of lines) {
      try {
        const { kind, item } = JSON.parse(line);
        (kind === "record" ? records : observations).push(item);
      } catch {
        observations.push({
          ...identity(),
          event: "gap",
          atNs: now(),
          reason: "truncated worker ledger",
          raw: line,
          seq: sequence++,
        });
      }
    }
  }
  const digest = createHash("sha256").update(JSON.stringify(state.invocation)).update("\n");
  for (const item of records) {
    const payload = JSON.stringify(item);
    digest.update(payload).update("\n");
    writeStderr(`${prefix}RECORD ${payload}\n`);
  }
  for (const item of observations) {
    const payload = JSON.stringify(item);
    digest.update(payload).update("\n");
    writeStderr(`${prefix}OBSERVATION ${payload}\n`);
  }
  writeStderr(
    `${prefix}END ${JSON.stringify({ sha256: digest.digest("hex"), records: records.length, observations: observations.length })}\n`
  );
  fs.rmSync(state.directory, { recursive: true });
}
function beginSpan(phase, testFile, bucket) {
  const parent = storage.getStore();
  let call = null;
  if (phase === "loadTestFile") {
    counts[testFile] = (counts[testFile] || 0) + 1;
    call = counts[testFile];
  }
  const span = {
    spanId: `${process.pid}:${nextSpan++}`,
    parentSpanId: parent?.spanId ?? null,
    phase,
    bucket,
    billable: bucket !== "row" && (!parent || parent.bucket === "row"),
    testFile: path.resolve(testFile),
    // Only resource snapshots are outside the timestamps. Start persistence, load-hook
    // observations and cache hashing still run within the measured interval.
    entryResources: resources(),
    entryNs: now(),
    call,
  };
  observe("span-start", span);
  return span;
}
function endSpan(span, outcome) {
  persist("record", { ...span, exitNs: now(), exitResources: resources(), outcome });
}
function measured(phase, file, bucket, fn, receiver, args, after) {
  if (!state) return Reflect.apply(fn, receiver, args);
  const span = beginSpan(phase, file, bucket);
  return storage.run(span, () => {
    let result;
    try {
      result = Reflect.apply(fn, receiver, args);
    } catch (error) {
      endSpan(span, "failed");
      throw error;
    }
    const complete = (value) => {
      endSpan(span, "settled");
      return after ? after(value) : value;
    };
    if (result && typeof result.then === "function")
      return result.then(complete, (error) => {
        endSpan(span, "failed");
        throw error;
      });
    return complete(result);
  });
}
function projectURL(url) {
  return (
    typeof url === "string" &&
    url.startsWith("file:") &&
    !fileURLToPath(url).includes(`${path.sep}node_modules${path.sep}`)
  );
}
function location() {
  const span = storage.getStore();
  return {
    spanId: span?.spanId ?? null,
    classification: span ? (span.bucket === "row" ? "row" : "measured") : "outside",
  };
}
function installHooks() {
  if (hook || typeof Module.registerHooks !== "function") return;
  hook = registerHooks({
    resolve(specifier, context, next) {
      const result = next(specifier, context);
      if (projectURL(result.url)) {
        hooks.resolve++;
        observe("resolve", {
          url: result.url,
          parentURL: context.parentURL ?? null,
          specifier,
          ...location(),
        });
      }
      return result;
    },
    load(url, context, next) {
      if (!projectURL(url)) return next(url, context);
      const previous = loading;
      const item = { url, attempts: [] };
      loading = item;
      hooks.load++;
      const first = !firstLoads.has(url);
      if (first) firstLoads.set(url, hooks.load);
      const start = observe("load-start", {
        url,
        first,
        firstLoad: firstLoads.get(url),
        ...location(),
      });
      try {
        const result = next(url, context);
        observe("load-end", {
          url,
          loadSeq: start.seq,
          cache: item.attempts,
          transform: item.attempts.length ? "observed" : "unobserved",
          ...location(),
        });
        return result;
      } catch (error) {
        observe("load-end", {
          url,
          loadSeq: start.seq,
          cache: item.attempts,
          transform: item.attempts.length ? "observed" : "unobserved",
          failed: true,
          ...location(),
        });
        throw error;
      } finally {
        loading = previous;
      }
    },
  });
  observe("hook-installed", { mechanism: "node:module.registerHooks" });
}
function observeCacheRead(file, ...args) {
  const cacheRead =
    state &&
    loading &&
    typeof file === "string" &&
    (file.startsWith(`${state.cacheDir}${path.sep}`) || transferredCachePaths.has(file)) &&
    file.endsWith(".js");
  try {
    const result = Reflect.apply(originalRead, this, [file, ...args]);
    if (cacheRead)
      loading.attempts.push({
        path: file,
        state: validCode(result) ? "valid-hit" : "invalid",
        sha256: sha(result),
      });
    return result;
  } catch (error) {
    if (cacheRead)
      loading.attempts.push({
        path: file,
        state: error.code === "ENOENT" ? "miss" : "unreadable",
        code: error.code ?? null,
      });
    throw error;
  }
}
function facade(target, overrides) {
  // A fresh target avoids violating Proxy invariants of non-configurable getter exports.
  return new Proxy(
    {},
    {
      get(_target, key) {
        return Object.hasOwn(overrides, key) ? overrides[key] : Reflect.get(target, key, target);
      },
      has(_target, key) {
        return key in target;
      },
      ownKeys() {
        return Reflect.ownKeys(target);
      },
      getOwnPropertyDescriptor(_target, key) {
        const descriptor = Reflect.getOwnPropertyDescriptor(target, key);
        return descriptor ? { ...descriptor, configurable: true } : undefined;
      },
    }
  );
}
function configure(config) {
  setupFiles = new Set(config.globalSetups);
  teardownFiles = new Set(config.globalTeardowns);
  reporterFiles = new Set(config.config.reporter.map(([file]) => file).filter(path.isAbsolute));
  observe("configuration", {
    workers: config.config.workers,
    setupFiles: [...setupFiles],
    teardownFiles: [...teardownFiles],
    reporterFiles: [...reporterFiles],
  });
  return config;
}
function wrapHook(value, file, bucket) {
  const fn = value?.default ?? value;
  if (typeof fn !== "function") return value;
  const wrapped = function (...args) {
    return measured(
      bucket === "setup" ? "global-setup" : "global-teardown",
      file,
      bucket,
      fn,
      this,
      args,
      (result) => {
        if (bucket !== "setup" || typeof result !== "function") return result;
        return function (...cleanupArgs) {
          return measured("global-setup-cleanup", file, "teardown", result, this, cleanupArgs);
        };
      }
    );
  };
  return typeof value === "function" ? wrapped : facade(value, { default: wrapped });
}
function wrapReporter(value, file) {
  const reporterClass = value?.default ?? value;
  if (typeof reporterClass !== "function") return value;
  const wrapped = new Proxy(reporterClass, {
    construct(target, args, newTarget) {
      const reporter = Reflect.construct(target, args, newTarget);
      for (const key of ["onEnd", "onExit"]) {
        const fn = reporter[key];
        if (typeof fn === "function")
          reporter[key] = function (...callbackArgs) {
            return measured(`reporter-${key}`, file, "teardown", fn, this, callbackArgs);
          };
      }
      return reporter;
    },
  });
  return typeof value === "function" ? wrapped : facade(value, { default: wrapped });
}
function wrapCommon(target) {
  if (proxies.has(target)) return proxies.get(target);
  const loader = target.testLoader;
  const config = target.configLoader;
  const transform = target.transform;
  const configOverrides = {};
  for (const key of ["loadConfig", "loadConfigFromFile", "deserializeConfig"]) {
    const loadConfig = function (...args) {
      if (key === "deserializeConfig" && state) {
        for (const [file, entry] of args[0].compilationCache?.memoryCache ?? []) {
          if (typeof entry.codePath !== "string") continue;
          transferredCachePaths.add(entry.codePath);
          // Record membership without reading/warming an entry before Playwright uses it.
          observe("cache-transfer", { testFile: file, codePath: entry.codePath, ...location() });
        }
      }
      return Reflect.apply(config[key], this, args);
    };
    configOverrides[key] = function (...args) {
      const file =
        key === "deserializeConfig"
          ? args[0].location.resolvedConfigFile
          : key === "loadConfig"
            ? args[0].resolvedConfigFile
            : args[0];
      return measured("config", file || process.cwd(), "setup", loadConfig, this, args, configure);
    };
  }
  const wrapped = facade(target, {
    configLoader: facade(config, configOverrides),
    testLoader: facade(loader, {
      loadTestFile: function (...args) {
        return measured("loadTestFile", args[0], "setup", loader.loadTestFile, this, args);
      },
    }),
    transform: facade(transform, {
      requireOrImport: function (file, ...args) {
        if (setupFiles.has(file) && teardownFiles.has(file)) {
          const reason = `ambiguous lifecycle roles: ${file} is configured for both global setup and global teardown`;
          if (state && !state.gaps.includes(reason)) state.gaps.push(reason);
          // Membership cannot identify this call's role. Keep application execution unwrapped.
          return Reflect.apply(transform.requireOrImport, this, [file, ...args]);
        }
        const bucket = teardownFiles.has(file) ? "teardown" : "setup";
        const phase = setupFiles.has(file)
          ? "global-setup-import"
          : teardownFiles.has(file)
            ? "global-teardown-import"
            : reporterFiles.has(file)
              ? "reporter-import"
              : "external-import";
        return measured(
          phase,
          file,
          bucket,
          transform.requireOrImport,
          this,
          [file, ...args],
          (value) =>
            setupFiles.has(file) || teardownFiles.has(file)
              ? wrapHook(value, file, bucket)
              : reporterFiles.has(file)
                ? wrapReporter(value, file)
                : value
        );
      },
    }),
    startProcessRunner: function (create) {
      return target.startProcessRunner.call(this, function (...args) {
        const runner = Reflect.apply(create, this, args);
        if (state?.role === "worker") {
          const runTest = runner._runTest;
          runner._runTest = function (...testArgs) {
            return measured("row", testArgs[0].location.file, "row", runTest, this, testArgs);
          };
          // These hooks use independent timeout slots, excluded from result.duration.
          // Their loads are outside the row, not a fabricated row-time zero.
          for (const key of ["_runBeforeAllHooksForSuite", "_runAfterAllHooksForSuite"]) {
            const fn = runner[key];
            runner[key] = function (...hookArgs) {
              return storage.exit(() => Reflect.apply(fn, this, hookArgs));
            };
          }
          const teardown = runner._fixtureRunner.teardownScope;
          runner._fixtureRunner.teardownScope = function (...teardownArgs) {
            if (teardownArgs[0] !== "worker") return Reflect.apply(teardown, this, teardownArgs);
            return measured(
              "worker-fixture-teardown",
              commonPath,
              "teardown",
              teardown,
              this,
              teardownArgs
            );
          };
        }
        return runner;
      });
    },
  });
  proxies.set(target, wrapped);
  proxies.set(wrapped, wrapped);
  return wrapped;
}
function install() {
  Module._load = function (request, parent, ...args) {
    // Resolve only Playwright's bootstrap/common candidates, not every project dependency.
    const candidate =
      typeof request === "string" &&
      (request.includes("workerProcessEntry") ||
        request.includes("testActions") ||
        request.endsWith("common") ||
        request.endsWith("common/index.js"));
    let filename;
    if (candidate) filename = Module._resolveFilename(request, parent);
    if (filename?.endsWith("/playwright/lib/worker/workerProcessEntry.js"))
      start("worker", "early");
    const result = Reflect.apply(originalLoad, this, [request, parent, ...args]);
    if (filename?.endsWith("/playwright/lib/common/index.js")) {
      commonPath = filename;
      const wrapped = wrapCommon(result);
      require.cache[filename].exports = wrapped;
      return wrapped;
    }
    if (filename?.endsWith("/playwright/lib/cli/testActions.js"))
      return facade(result, {
        runTests: function (filters, options) {
          if (!options.list) start("runner", "early");
          return result.runTests.call(this, filters, options);
        },
      });
    return result;
  };
  const fork = require("node:child_process").fork;
  require("node:child_process").fork = function (file, ...args) {
    const child = Reflect.apply(fork, this, [file, ...args]);
    if (state && file.endsWith("/playwright/lib/worker/workerProcessEntry.js"))
      observe("worker-fork", { childPid: child.pid });
    return child;
  };
}
module.exports.activateLate = (listing) => {
  if (state || !enabled || listing) return;
  const files = Object.keys(require.cache);
  const role = files.some((file) => file.endsWith("/playwright/lib/worker/workerProcessEntry.js"))
    ? "worker"
    : files.some((file) => file.endsWith("/playwright/lib/cli/testActions.js"))
      ? "runner"
      : null;
  if (!role) return;
  start(role, "late");
};
if (enabled) install();
