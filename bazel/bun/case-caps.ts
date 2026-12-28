import { dlopen, ptr } from "bun:ffi";
import * as native from "bun:test";
import { appendFileSync, readFileSync, realpathSync } from "node:fs";
import { relative } from "node:path";

type Registration = (...args: unknown[]) => unknown;
const MODES = ["skip", "todo", "failing", "only", "concurrent", "serial"];
const CONDITIONS = ["if", "skipIf", "todoIf", "failingIf", "concurrentIf", "serialIf"];
interface ScopeCaps {
  readonly children: Map<string, ScopeCaps>;
  readonly cases: Map<string, number>;
}

const files = new Map<string, ScopeCaps | undefined>();
let activeMain: string | undefined;
let activeFile = "";
let activeScope: ScopeCaps | undefined;
const path = process.env.LEGION_BUN_CAP_FILE;
const workspace = process.env.LEGION_BUN_CAP_ROOT;
if (!path || !workspace) throw new Error("Bun case caps: no declared cap fragment or workspace");
const root = realpathSync(workspace);
const charges = process.env.LEGION_BUN_CAP_CHARGES;
if (!charges) throw new Error("Bun case caps: no charge report path");
const darwin = process.platform === "darwin";
const monotonicClockId = darwin ? 6 : 1;
const { symbols: libc } = dlopen(darwin ? "/usr/lib/libSystem.B.dylib" : "libc.so.6", {
  clock_gettime: { args: ["i32", "ptr"], returns: "i32" },
});
const timespec = new DataView(new ArrayBuffer(16));
const timespecPtr = ptr(timespec);
const appendCharge = appendFileSync.bind(undefined, charges);
const clocks = new Map<string, { rows: number; hooks: number; since: bigint; charged: bigint }>();

function clock(): bigint {
  if (libc.clock_gettime(monotonicClockId, timespecPtr) !== 0) {
    throw new Error("Bun case caps: clock_gettime(CLOCK_MONOTONIC) failed");
  }
  return timespec.getBigInt64(0, true) * 1_000_000_000n + timespec.getBigInt64(8, true);
}

native.afterAll(() => {
  if (clocks.size === 0) return;
  const start = clock();
  const lines = [];
  for (const [file, state] of clocks) {
    lines.push(`[${JSON.stringify(file)},${state.charged}]\n`);
  }
  appendCharge(lines.join(""));
  const written = clock() - start;
  appendCharge(`["",${JSON.stringify(relative(root, Bun.main))},${written}]\n`);
  clocks.clear();
});

function charge(file: string, hook: boolean, delta: number): void {
  let state = clocks.get(file);
  if (!state) {
    state = { rows: 0, hooks: 0, since: 0n, charged: 0n };
    clocks.set(file, state);
  }
  const wasCharging = state.rows > 0 && state.hooks === 0;
  if (hook) state.hooks += delta;
  else state.rows += delta;
  const charging = state.rows > 0 && state.hooks === 0;
  if (charging !== wasCharging) {
    const now = clock();
    if (charging) state.since = now;
    else state.charged += now - state.since;
  }
}

function timed(callback: Registration, hook: boolean, table = false): Registration {
  const observe = function (this: unknown, ...args: unknown[]) {
    const file = relative(root, Bun.main);
    charge(file, hook, 1);
    let open = true;
    const end = () => {
      if (!open) return;
      open = false;
      charge(file, hook, -1);
    };
    const done = table ? undefined : args[0];
    if (typeof done === "function") {
      args[0] = function (this: unknown, ...values: unknown[]) {
        end();
        return Reflect.apply(done, this, values);
      };
    }
    try {
      const result = Reflect.apply(callback, this, args);
      if (result instanceof Promise) return result.finally(end);
      if (typeof done !== "function") end();
      return result;
    } catch (error) {
      end();
      throw error;
    }
  };
  Object.defineProperties(observe, {
    length: { value: callback.length },
    name: { value: callback.name },
  });
  return observe;
}

function wrapHook(fn: Registration): Registration {
  return (callback, ...rest) =>
    fn(typeof callback === "function" ? timed(callback as Registration, true) : callback, ...rest);
}

// Match JUnit's spelling for ordinary registrations. Bun owns table titles.
// biome-ignore lint/suspicious/noControlCharactersInRegex: C0 characters that Bun drops from XML.
const NON_XML_CONTROLS = /[\x00-\x08\x0b\x0c\x0e-\x1f]/g;
const capText = path === "default" ? "" : readFileSync(path, "utf8");

function readFileCaps(file: string): ScopeCaps | undefined {
  // A worker only needs the rows of the file it has reached. The checker validates
  // the whole fragment; the preload decodes only this prefix of the sorted file.
  const prefix = `\n[${JSON.stringify(file).replaceAll("\u2028", "\\u2028").replaceAll("\u2029", "\\u2029")},`;
  const first = capText.startsWith(prefix.slice(1)) ? 0 : capText.indexOf(prefix) + 1 || -1;
  if (first === -1) return undefined;

  const caps: ScopeCaps = { children: new Map(), cases: new Map() };
  for (let at = first; capText.startsWith(prefix.slice(1), at); ) {
    const newline = capText.indexOf("\n", at);
    const end = newline === -1 ? capText.length : newline;
    const tab = capText.indexOf("\t", at);
    if (tab === -1 || tab > end) throw new Error(`Bun case caps: malformed row at ${at}`);
    const key = capText.slice(at, tab);
    const id = JSON.parse(key) as string[];
    const seconds = Number(capText.slice(tab + 1, end));
    if (!Number.isSafeInteger(seconds * 1000) || seconds <= 0) {
      throw new Error(`Bun case caps: malformed timeout for ${key}`);
    }
    let scope = caps;
    for (let i = 1; i < id.length - 1; i++) {
      const part = id[i];
      let child = scope.children.get(part);
      if (!child) {
        child = { children: new Map(), cases: new Map() };
        scope.children.set(part, child);
      }
      scope = child;
    }
    const title = id[id.length - 1];
    if (scope.cases.has(title)) throw new Error(`Bun case caps: repeated case ${key}`);
    scope.cases.set(title, seconds * 1000);
    at = end + 1;
  }
  return caps;
}

function enterFile(): void {
  const main = Bun.main;
  if (main !== activeMain) {
    activeMain = main;
    activeFile = relative(root, main);
    if (!files.has(activeFile)) files.set(activeFile, readFileCaps(activeFile));
    activeScope = files.get(activeFile);
  }
}

function scoped(scope: ScopeCaps | undefined, callback: Registration): Registration {
  const collect = function (this: unknown, ...args: unknown[]) {
    const parent = activeScope;
    activeScope = scope;
    try {
      return Reflect.apply(callback, this, args);
    } finally {
      activeScope = parent;
    }
  };
  Object.defineProperty(collect, "length", { value: callback.length });
  return collect;
}

function timeoutFor(title: unknown, options: unknown) {
  const object = options && typeof options === "object" ? options : undefined;
  if (object && ("retry" in object || "repeats" in object || "repeat" in object)) {
    throw new Error(`Bun case caps: retry and repeat are not allowed (${activeFile}: ${title})`);
  }
  const cap =
    typeof title === "string"
      ? activeScope?.cases.get(title.replace(NON_XML_CONTROLS, ""))
      : undefined;
  if (cap === undefined) return options;
  const given =
    typeof options === "number" ? options : (object as { timeout?: number } | undefined)?.timeout;
  const timeout = typeof given === "number" && given > 0 ? Math.min(given, cap) : cap;
  return object ? { ...object, timeout } : timeout;
}

function wrap(fn: Registration, describe: boolean): Registration {
  const wrapped: Registration = (...args) => {
    const [title, second, third] = args;
    const callbackAt =
      typeof title === "function"
        ? 0
        : typeof second === "function"
          ? 1
          : typeof third === "function"
            ? 2
            : 1;
    const optionsAt = callbackAt === 2 ? 1 : callbackAt + 1;
    if (!describe && typeof args[callbackAt] === "function") {
      args[callbackAt] = timed(args[callbackAt] as Registration, false);
    }
    if (!capText && (args[optionsAt] == null || typeof args[optionsAt] !== "object"))
      return fn(...args);
    enterFile();
    const bounded = timeoutFor(describe ? undefined : title, args[optionsAt]);
    if (bounded !== undefined) args[optionsAt] = bounded;
    const callback = args[callbackAt];
    if (describe && capText && typeof title === "string" && typeof callback === "function") {
      // Bun may call the collector later, after the enclosing suite restored its scope.
      const child = activeScope?.children.get(title.replace(NON_XML_CONTROLS, ""));
      args[callbackAt] = scoped(child, callback as Registration);
    }
    return fn(...args);
  };
  for (const mode of MODES) {
    Object.defineProperty(wrapped, mode, {
      get: () => wrap(Reflect.get(fn, mode), describe),
    });
  }
  for (const condition of CONDITIONS) {
    Object.defineProperty(wrapped, condition, {
      value: (...args: unknown[]) => wrap(Reflect.get(fn, condition).apply(fn, args), describe),
    });
  }
  Object.defineProperty(wrapped, "each", {
    value: (...rows: unknown[]) => {
      const register = Reflect.apply(Reflect.get(fn, "each"), fn, rows) as Registration;
      return (...args: unknown[]) => {
        // Bun owns the title of every table row. A table describe's children
        // must not look up case caps in the enclosing (non-table) suite.
        const callbackAt = typeof args[1] === "function" ? 1 : 2;
        timeoutFor(undefined, args[callbackAt === 1 ? 2 : 1]);
        const callback = args[callbackAt];
        if (!describe && typeof callback === "function") {
          args[callbackAt] = timed(callback as Registration, false, true);
        }
        if (describe && capText && typeof callback === "function") {
          enterFile();
          args[callbackAt] = scoped(undefined, callback as Registration);
        }
        return register(...args);
      };
    },
  });
  return wrapped;
}

const exports = { ...native };
native.mock.module("bun:test", () => ({
  ...exports,
  beforeAll: wrapHook(exports.beforeAll as Registration),
  beforeEach: wrapHook(exports.beforeEach as Registration),
  afterEach: wrapHook(exports.afterEach as Registration),
  afterAll: wrapHook(exports.afterAll as Registration),
  describe: wrap(exports.describe as Registration, true),
  test: wrap(exports.test as Registration, false),
  it: wrap(exports.it as Registration, false),
}));
