import * as native from "bun:test";
import { existsSync, readFileSync } from "node:fs";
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
const root = process.env.LEGION_BUN_CAP_ROOT;
if (!path || !root) throw new Error("Bun case caps: no declared cap fragment or workspace");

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
    activeFile = relative(root!, main);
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

// The rows whose bodies run now, for bazel/bun/row-alarm.ts, which names them when the process still
// runs after the end of the target's budget: Bun can fail a sequential row by its name there, and
// not a concurrent one. Each body adds an entry of its own, so two rows with one raw title cannot
// unname each other, and removes it when it returns or throws, when its promise settles either
// way, when it calls its done callback, or when its own limit passes, at which Bun fails it and its
// body never settles. The limit is the row's own timeout where it gives one, after the case cap,
// and else the command's --timeout; a real-time alarm (Atomics.waitAsync), which Bun's fake clock
// does not hold, removes the entry then.
const RUNNING_ROWS = Symbol.for("legion.runningRowTitles");
const BUN_DEFAULT_TIMEOUT_MS = 5_000;

type RunningRow = { readonly title: string };

function runningRows(): Set<RunningRow> {
  const store = globalThis as unknown as Record<symbol, Set<RunningRow> | undefined>;
  store[RUNNING_ROWS] ??= new Set();
  return store[RUNNING_ROWS];
}

function commandTimeout(): number {
  const words = existsSync("/proc/self/cmdline")
    ? readFileSync("/proc/self/cmdline", "utf8").split("\0")
    : Bun.spawnSync(["ps", "-ww", "-o", "args=", "-p", String(process.pid)])
        .stdout.toString()
        .trim()
        .split(/\s+/);
  let timeout = BUN_DEFAULT_TIMEOUT_MS;
  for (const [index, word] of words.entries()) {
    const value =
      word === "--timeout"
        ? words[index + 1]
        : word.startsWith("--timeout=")
          ? word.slice("--timeout=".length)
          : undefined;
    if (value !== undefined && /^[0-9]+$/.test(value)) timeout = Number(value);
  }
  return timeout;
}

const COMMAND_TIMEOUT_MS = commandTimeout();

function rowLimit(options: unknown): number {
  if (typeof options === "number") return options;
  const given = (options as { timeout?: unknown } | null | undefined)?.timeout;
  return typeof given === "number" ? given : COMMAND_TIMEOUT_MS;
}

function recorded(title: unknown, callback: Registration, options: unknown): Registration {
  const name = typeof title === "function" ? title.name : String(title);
  const limit = rowLimit(options);
  const body = function (this: unknown, ...args: unknown[]) {
    const rows = runningRows();
    const entry: RunningRow = { title: name };
    const cell = new Int32Array(new SharedArrayBuffer(4));
    const leave = () => {
      rows.delete(entry);
      Atomics.notify(cell, 0);
    };
    rows.add(entry);
    // A limit of 0 is none, as Bun reads it.
    if (limit > 0) {
      void Promise.resolve(Atomics.waitAsync(cell, 0, 0, limit).value).then(() => rows.delete(entry));
    }
    // A body that declares a done callback, the last argument Bun passes it, ends when it calls it.
    const done = args.length === callback.length ? args.at(-1) : undefined;
    if (typeof done === "function") {
      args[args.length - 1] = function (this: unknown, ...result: unknown[]) {
        leave();
        return Reflect.apply(done, this, result);
      };
    }
    let result: unknown;
    try {
      result = Reflect.apply(callback, this, args);
    } catch (error) {
      leave();
      throw error;
    }
    if (typeof (result as PromiseLike<unknown> | undefined)?.then === "function") {
      (result as PromiseLike<unknown>).then(leave, leave);
    } else if (typeof done !== "function") {
      leave();
    }
    return result;
  };
  Object.defineProperty(body, "length", { value: callback.length });
  Object.defineProperty(body, "name", { value: callback.name });
  return body;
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
    const uncapped = !capText && (args[optionsAt] == null || typeof args[optionsAt] !== "object");
    if (!uncapped) {
      enterFile();
      const bounded = timeoutFor(describe ? undefined : title, args[optionsAt]);
      if (bounded !== undefined) args[optionsAt] = bounded;
    }
    if (!describe && typeof args[callbackAt] === "function") {
      args[callbackAt] = recorded(title, args[callbackAt] as Registration, args[optionsAt]);
    }
    if (uncapped) return fn(...args);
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
          const options = args[callbackAt === 1 ? 2 : 1];
          args[callbackAt] = recorded(args[0], callback as Registration, options);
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
  describe: wrap(exports.describe as Registration, true),
  test: wrap(exports.test as Registration, false),
  it: wrap(exports.it as Registration, false),
}));
