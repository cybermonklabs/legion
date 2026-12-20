"use strict";
/** Playwright 1.64.1 observation only. Never rewrite source, transforms or cache entries.
 * Export proxies are installed before consumers bind the bundled, getter-only exports.
 * registerHooks is installed OUTSIDE Playwright's short-circuiting transform before its graph.
 * Starts are persisted before work: neither a killed worker nor an unfinished import is a zero.
 * The application's own call runs exactly once and keeps its result, error and exit; an observer
 * failure is caught, kept as a gap, and the reader refuses that invocation as unknown. */
const { AsyncLocalStorage } = require("node:async_hooks");
const childProcess = require("node:child_process");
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
const workerEntry = "/playwright/lib/worker/workerProcessEntry.js";
const commonEntry = "/playwright/lib/common/index.js";
const runnerEntry = "/playwright/lib/cli/testActions.js";
const enabled =
  process.env.GITHUB_ACTIONS === "true" || process.env.DISPATCH_E2E_MODULE_TIMING === "1";
const storage = new AsyncLocalStorage();
const originalLoad = Module._load;
const originalRead = fs.readFileSync;
const registerHooks = Module.registerHooks;
const importSpans = new Map();
const collected = { context: [], manifest: new Map(), record: [], observation: [] };
const counts = {};
const firstLoads = new Map();
const transferredCachePaths = new Set();
const proxies = new WeakMap();
const gaps = [];
let state;
let commonPath;
let context;
let nextContext = 0;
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
function failure(what, error) {
  let detail;
  try {
    detail = error instanceof Error ? error.message : String(error);
  } catch {
    detail = "unprintable error";
  }
  const reason = `observer failure: ${what}: ${detail}`;
  if (!gaps.includes(reason)) gaps.push(reason);
}
/** Runs observer-only work. Its failure becomes a gap and `fallback`, never the caller's error. */
function observing(what, work, fallback) {
  try {
    return work();
  } catch (error) {
    failure(what, error);
    return fallback;
  }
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
function ledgerFile(name) {
  return path.join(state.directory, name);
}
function collect(kind, item) {
  if (kind !== "manifest") {
    collected[kind].push(item);
    return;
  }
  const known = collected.manifest.get(item.id);
  if (!known) collected.manifest.set(item.id, item);
  else if (JSON.stringify(known.entries) !== JSON.stringify(item.entries))
    throw new Error(`conflicting cache manifest ${item.id}`);
}
function write(kind, item) {
  if (state.role !== "worker") {
    collect(kind, item);
    return;
  }
  state.ledgerFd ??= fs.openSync(ledgerFile(`${process.pid}.jsonl`), "a");
  fs.appendFileSync(state.ledgerFd, `${JSON.stringify({ kind, item })}\n`);
}
/** The id of this process's identity at this moment. A worker's indexes are null until Playwright
 *  assigns them, so a change of index defines a new context rather than rewriting an old one. */
function processContext() {
  const index = (name) =>
    state.role === "worker" && process.env[name] !== undefined ? Number(process.env[name]) : null;
  const workerIndex = index("TEST_WORKER_INDEX");
  const parallelIndex = index("TEST_PARALLEL_INDEX");
  if (context?.workerIndex === workerIndex && context.parallelIndex === parallelIndex)
    return context.id;
  const next = {
    id: `${process.pid}.${nextContext++}`,
    invocationId: state.invocation.invocationId,
    role: state.role,
    pid: process.pid,
    nodeVersion: process.version,
    workerIndex,
    parallelIndex,
    ci: state.ci,
    provenance: state.provenance,
  };
  write("context", next);
  context = next;
  return next.id;
}
function persist(kind, value) {
  const item = { ctx: processContext(), seq: sequence++, ...value };
  write(kind, item);
  return item;
}
function observe(event, details = {}) {
  return observing(event, () => persist("observation", { event, atNs: now(), ...details }));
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
  entries.sort((a, b) => a.path.localeCompare(b.path));
  const id = sha(JSON.stringify(entries));
  write("manifest", { id, entries });
  return id;
}
function start(role, mode) {
  if (state || !enabled) return;
  observing("process start", () => begin(role, mode));
}
function begin(role, mode) {
  const handoff =
    role === "worker"
      ? observing("invocation handoff", () => JSON.parse(process.env[handoffKey] || "null"), null)
      : null;
  // A cacheable Bazel test action's evidence carries no run identity: a result the cache serves
  // would carry the identity of the run that executed it into every run that reads it. The reader
  // stamps the identity of the run that read the log instead (module-timing-records.ts, --served-by).
  const action = process.env.DISPATCH_E2E_MODULE_TIMING_PROVENANCE === "action";
  const ci = Object.fromEntries(
    ciKeys.map((key) => [key, action ? null : (process.env[key] ?? null)])
  );
  const provenance = action
    ? "action"
    : process.env.GITHUB_ACTIONS === "true" ||
        process.env.DISPATCH_E2E_MODULE_TIMING_CI === "1" ||
        ciKeys.some((key) => ci[key] !== null)
      ? "ci"
      : "local";
  const cacheDir =
    process.env.PWTEST_CACHE_DIR ||
    path.join(
      tmpdir(),
      `playwright-transform-cache${process.platform === "win32" ? "" : `-${process.geteuid?.()}`}`
    );
  state = {
    role,
    ci,
    provenance,
    cacheDir,
    directory: handoff?.directory ?? null,
    invocation: handoff?.invocation ?? {
      version: 3,
      boundary: "playwright-1.64.1:awaited-loader-calls",
      invocationId: randomUUID(),
      runnerPid: process.pid,
      nodeVersion: process.version,
      argv: [...process.argv],
      ci,
      provenance,
    },
    ledgerFd: undefined,
  };
  process.once("exit", finish);
  if (mode === "late")
    gaps.push(
      "late registration: config static graph and complete loadTestFile call counts unobserved"
    );
  if (role === "worker" && !handoff) gaps.push("worker has no invocation handoff");
  if (
    typeof Module.registerHooks !== "function" ||
    process.env.PLAYWRIGHT_FORCE_ASYNC_LOADER ||
    process.env.PW_DISABLE_TS_ESM ||
    "Bun" in globalThis
  )
    gaps.push(
      "unsupported runtime: Node synchronous registerHooks with Playwright's sync ESM loader required"
    );
  if (role === "runner") {
    state.directory = observing(
      "timing directory",
      () => fs.mkdtempSync(path.join(tmpdir(), "dispatch-module-timing-")),
      null
    );
    state.header = JSON.stringify(state.invocation);
    process.env[handoffKey] = JSON.stringify({
      directory: state.directory,
      invocation: state.invocation,
    });
    observing("invocation header", () => writeStderr(`${prefix}BEGIN ${state.header}\n`));
  }
  const cacheManifest = observing("cache snapshot", () => cacheSnapshot(cacheDir), null);
  observe("process-start", {
    mode,
    bootstrap:
      role === "worker"
        ? "playwright/lib/worker/workerProcessEntry.js"
        : "playwright/lib/cli/testActions.js:runTests",
    cacheDir,
    cacheManifest,
    gaps: [...gaps],
  });
  fs.readFileSync = observeCacheRead;
  if (typeof registerHooks === "function") {
    Module.registerHooks = function (...args) {
      const result = Reflect.apply(registerHooks, this, args);
      // installTransformIfNeeded registers Playwright's hook within the config call.
      // Register ours after it returns, also covering a CommonJS config's require().
      if (storage.getStore()?.phase === "config") observing("hook installation", installHooks);
      return result;
    };
  }
  const channel = tracingChannel("module.import");
  channel.start.subscribe((importContext) =>
    observing("import start", () => {
      if (!importContext.parentURL?.endsWith(commonEntry)) return;
      installHooks();
      if (mode === "late" && importContext.url?.startsWith("file:"))
        importSpans.set(
          importContext,
          beginSpan("import-only", fileURLToPath(importContext.url), "setup")
        );
    })
  );
  channel.asyncEnd.subscribe((importContext) =>
    observing("import completion", () => {
      const span = importSpans.get(importContext);
      if (!span) return;
      importSpans.delete(importContext);
      endSpan(span, importContext.error === undefined ? "settled" : "failed");
    })
  );
  if (mode === "late") observing("hook installation", installHooks);
}
function collectLedger(name) {
  const lines = originalRead(ledgerFile(name), "utf8").trimEnd().split("\n");
  for (const line of lines)
    observing(`worker ledger ${name}`, () => {
      const { kind, item } = JSON.parse(line);
      if (!["context", "manifest", "record", "observation"].includes(kind))
        throw new Error(`unknown ledger kind ${kind}`);
      collect(kind, item);
    });
}
function collectLedgers() {
  for (const name of fs.readdirSync(state.directory).sort()) {
    const marker = /^(\d+)\.incomplete$/.exec(name);
    if (marker) {
      const reasons = observing(`worker ${marker[1]} marker`, () =>
        originalRead(ledgerFile(name), "utf8").trim().split("\n").join("; ")
      );
      gaps.push(`worker ${marker[1]} ledger completion failed: ${reasons ?? "unreadable marker"}`);
    } else if (/^\d+\.jsonl$/.test(name))
      observing(`worker ledger ${name}`, () => collectLedger(name));
  }
}
function writeBlock() {
  const digest = createHash("sha256").update(state.header).update("\n");
  const emit = (kind, items) => {
    for (const item of items) {
      const payload = JSON.stringify(item);
      digest.update(payload).update("\n");
      writeStderr(`${prefix}${kind} ${payload}\n`);
    }
  };
  emit("CONTEXT", collected.context);
  emit("MANIFEST", collected.manifest.values());
  emit("RECORD", collected.record);
  emit("OBSERVATION", collected.observation);
  writeStderr(
    `${prefix}END ${JSON.stringify({
      sha256: digest.digest("hex"),
      contexts: collected.context.length,
      manifests: collected.manifest.size,
      records: collected.record.length,
      observations: collected.observation.length,
    })}\n`
  );
}
/** Fallible cleanup first, then the terminal completion and output, so no failure after them can
 *  leave evidence that reads as complete. */
function finishRunner() {
  observing("worker ledgers", collectLedgers);
  observing("timing directory cleanup", () => fs.rmSync(state.directory, { recursive: true }));
  observe("process-end", { counts, hooks, loads: firstLoads.size, gaps: [...gaps] });
  observing("output", writeBlock);
}
/** The ledger is closed before its completion is appended in a write of its own. When that final
 *  write fails, a marker the runner reads keeps the ledger from passing as complete. */
function finishWorker() {
  const end = observing("process completion", () => ({
    ctx: processContext(),
    seq: sequence++,
    event: "process-end",
    atNs: now(),
    counts,
    hooks,
    loads: firstLoads.size,
  }));
  if (state.ledgerFd !== undefined) observing("ledger close", () => fs.closeSync(state.ledgerFd));
  try {
    if (!end) throw new Error("no process completion");
    fs.appendFileSync(
      ledgerFile(`${process.pid}.jsonl`),
      `${JSON.stringify({ kind: "observation", item: { ...end, gaps: [...gaps] } })}\n`
    );
  } catch (error) {
    failure("ledger completion", error);
    observing("incomplete marker", () =>
      fs.writeFileSync(ledgerFile(`${process.pid}.incomplete`), `${gaps.join("\n")}\n`)
    );
  }
}
function finish() {
  observing("exit", () => (state.role === "worker" ? finishWorker() : finishRunner()));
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
  persist("observation", { event: "span-start", atNs: now(), ...span });
  return span;
}
function endSpan(span, outcome) {
  persist("record", { ...span, exitNs: now(), exitResources: resources(), outcome });
}
function measured(phase, file, bucket, fn, receiver, args, after) {
  if (!state) return Reflect.apply(fn, receiver, args);
  const span = observing(`${phase} start`, () => beginSpan(phase, file, bucket));
  const settle = (outcome) => {
    if (span) observing(`${phase} completion`, () => endSpan(span, outcome));
  };
  const adopt = (value) =>
    after ? observing(`${phase} wrapping`, () => after(value), value) : value;
  let result;
  try {
    result = span
      ? storage.run(span, () => Reflect.apply(fn, receiver, args))
      : Reflect.apply(fn, receiver, args);
  } catch (error) {
    settle("failed");
    throw error;
  }
  if (result && typeof result.then === "function")
    return result.then(
      (value) => {
        settle("settled");
        return adopt(value);
      },
      (error) => {
        settle("failed");
        throw error;
      }
    );
  settle("settled");
  return adopt(result);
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
function endLoad(item, failed) {
  persist("observation", {
    event: "load-end",
    atNs: now(),
    url: item.url,
    loadSeq: item.loadSeq,
    cache: item.attempts,
    transform: item.attempts.length ? "observed" : "unobserved",
    ...(failed ? { failed: true } : {}),
    ...location(),
  });
}
function installHooks() {
  if (hook || typeof Module.registerHooks !== "function") return;
  hook = registerHooks({
    resolve(specifier, resolveContext, next) {
      const result = next(specifier, resolveContext);
      observing("resolve", () => {
        if (!projectURL(result.url)) return;
        hooks.resolve++;
        persist("observation", {
          event: "resolve",
          atNs: now(),
          url: result.url,
          parentURL: resolveContext.parentURL ?? null,
          specifier,
          ...location(),
        });
      });
      return result;
    },
    load(url, loadContext, next) {
      const item = observing("load-start", () => {
        if (!projectURL(url)) return undefined;
        hooks.load++;
        const first = !firstLoads.has(url);
        if (first) firstLoads.set(url, hooks.load);
        const start = persist("observation", {
          event: "load-start",
          atNs: now(),
          url,
          first,
          firstLoad: firstLoads.get(url),
          ...location(),
        });
        return { url, loadSeq: start.seq, attempts: [] };
      });
      if (!item) return next(url, loadContext);
      const previous = loading;
      loading = item;
      let result;
      try {
        result = next(url, loadContext);
      } catch (error) {
        observing("load-end", () => endLoad(item, true));
        loading = previous;
        throw error;
      }
      observing("load-end", () => endLoad(item, false));
      loading = previous;
      return result;
    },
  });
  observe("hook-installed", { mechanism: "node:module.registerHooks" });
}
function observeCacheRead(file, ...args) {
  const load =
    state &&
    loading &&
    typeof file === "string" &&
    (file.startsWith(`${state.cacheDir}${path.sep}`) || transferredCachePaths.has(file)) &&
    file.endsWith(".js")
      ? loading
      : undefined;
  let result;
  try {
    result = Reflect.apply(originalRead, this, [file, ...args]);
  } catch (error) {
    if (load)
      observing("cache read", () =>
        load.attempts.push({
          path: file,
          state: error.code === "ENOENT" ? "miss" : "unreadable",
          code: error.code ?? null,
        })
      );
    throw error;
  }
  if (load)
    observing("cache hash", () =>
      load.attempts.push({
        path: file,
        state: validCode(result) ? "valid-hit" : "invalid",
        sha256: sha(result),
      })
    );
  return result;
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
  persist("observation", {
    event: "configuration",
    atNs: now(),
    workers: config.config.workers,
    setupFiles: [...setupFiles],
    teardownFiles: [...teardownFiles],
    reporterFiles: [...reporterFiles],
  });
  return config;
}
function wrapHook(value, file, phase, bucket, cleanupPhase) {
  const fn = value?.default ?? value;
  if (typeof fn !== "function") return value;
  const wrapped = function (...args) {
    return measured(phase, file, bucket, fn, this, args, (result) =>
      cleanupPhase && typeof result === "function"
        ? function (...cleanupArgs) {
            return measured(cleanupPhase, file, "teardown", result, this, cleanupArgs);
          }
        : result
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
      observing("reporter wrapping", () => {
        for (const key of ["onEnd", "onExit"]) {
          const fn = reporter[key];
          if (typeof fn === "function")
            reporter[key] = function (...callbackArgs) {
              return measured(`reporter-${key}`, file, "teardown", fn, this, callbackArgs);
            };
        }
      });
      return reporter;
    },
  });
  return typeof value === "function" ? wrapped : facade(value, { default: wrapped });
}
const lifecycleRoles = {
  setup: {
    phase: "global-setup-import",
    bucket: "setup",
    wrap: (value, file) => wrapHook(value, file, "global-setup", "setup", "global-setup-cleanup"),
  },
  teardown: {
    phase: "global-teardown-import",
    bucket: "teardown",
    wrap: (value, file) => wrapHook(value, file, "global-teardown", "teardown"),
  },
  reporter: { phase: "reporter-import", bucket: "setup", wrap: wrapReporter },
  external: { phase: "external-import", bucket: "setup", wrap: (value) => value },
};
/** One file's role, or undefined where membership cannot tell setup from teardown. */
function lifecycleRole(file) {
  const setup = setupFiles.has(file);
  const teardown = teardownFiles.has(file);
  if (setup && teardown) return undefined;
  if (setup) return lifecycleRoles.setup;
  if (teardown) return lifecycleRoles.teardown;
  return reporterFiles.has(file) ? lifecycleRoles.reporter : lifecycleRoles.external;
}
function instrumentWorker(runner) {
  const runTest = runner._runTest;
  runner._runTest = function (...testArgs) {
    const file = observing("row location", () => testArgs[0].location.file);
    return measured("row", file, "row", runTest, this, testArgs);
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
function wrapCommon(target) {
  if (proxies.has(target)) return proxies.get(target);
  const loader = target.testLoader;
  const config = target.configLoader;
  const transform = target.transform;
  const configOverrides = {};
  for (const key of ["loadConfig", "loadConfigFromFile", "deserializeConfig"]) {
    const loadConfig = function (...args) {
      if (key === "deserializeConfig" && state)
        observing("cache transfer", () => {
          for (const [file, entry] of args[0].compilationCache?.memoryCache ?? []) {
            if (typeof entry.codePath !== "string") continue;
            transferredCachePaths.add(entry.codePath);
            // Record membership without reading/warming an entry before Playwright uses it.
            persist("observation", {
              event: "cache-transfer",
              atNs: now(),
              testFile: file,
              codePath: entry.codePath,
              ...location(),
            });
          }
        });
      return Reflect.apply(config[key], this, args);
    };
    configOverrides[key] = function (...args) {
      const file = observing("config location", () =>
        key === "deserializeConfig"
          ? args[0].location.resolvedConfigFile
          : key === "loadConfig"
            ? args[0].resolvedConfigFile
            : args[0]
      );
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
        const role = lifecycleRole(file);
        if (!role) {
          const reason = `ambiguous lifecycle roles: ${file} is configured for both global setup and global teardown`;
          if (!gaps.includes(reason)) gaps.push(reason);
          // Membership cannot identify this call's role. Keep application execution unwrapped.
          return Reflect.apply(transform.requireOrImport, this, [file, ...args]);
        }
        return measured(
          role.phase,
          file,
          role.bucket,
          transform.requireOrImport,
          this,
          [file, ...args],
          (value) => role.wrap(value, file)
        );
      },
    }),
    startProcessRunner: function (create) {
      return target.startProcessRunner.call(this, function (...args) {
        const runner = Reflect.apply(create, this, args);
        if (state?.role === "worker") observing("worker proxies", () => instrumentWorker(runner));
        return runner;
      });
    },
  });
  proxies.set(target, wrapped);
  proxies.set(wrapped, wrapped);
  return wrapped;
}
/** The resolved file of a Playwright bootstrap/common candidate, never of other dependencies. */
function bootstrapFile(request, parent) {
  if (
    typeof request !== "string" ||
    !(
      request.includes("workerProcessEntry") ||
      request.includes("testActions") ||
      request.endsWith("common") ||
      request.endsWith("common/index.js")
    )
  )
    return undefined;
  try {
    return Module._resolveFilename(request, parent);
  } catch {
    // The application's own load below reports its own resolution failure.
    return undefined;
  }
}
function install() {
  Module._load = function (request, parent, ...args) {
    const filename = bootstrapFile(request, parent);
    if (filename?.endsWith(workerEntry)) start("worker", "early");
    const result = Reflect.apply(originalLoad, this, [request, parent, ...args]);
    if (filename?.endsWith(commonEntry))
      return observing(
        "loader proxies",
        () => {
          commonPath = filename;
          const wrapped = wrapCommon(result);
          require.cache[filename].exports = wrapped;
          return wrapped;
        },
        result
      );
    if (filename?.endsWith(runnerEntry))
      return observing(
        "runner proxy",
        () =>
          facade(result, {
            runTests: function (filters, options) {
              if (!options?.list) start("runner", "early");
              return result.runTests.call(this, filters, options);
            },
          }),
        result
      );
    return result;
  };
  const fork = childProcess.fork;
  childProcess.fork = function (file, ...args) {
    const child = Reflect.apply(fork, this, [file, ...args]);
    if (state)
      observing("worker-fork", () => {
        if (String(file).endsWith(workerEntry))
          persist("observation", { event: "worker-fork", atNs: now(), childPid: child.pid });
      });
    return child;
  };
}
module.exports.activateLate = (listing) => {
  if (state || !enabled || listing) return;
  const files = Object.keys(require.cache);
  const role = files.some((file) => file.endsWith(workerEntry))
    ? "worker"
    : files.some((file) => file.endsWith(runnerEntry))
      ? "runner"
      : null;
  if (!role) return;
  start(role, "late");
};
if (enabled) install();
