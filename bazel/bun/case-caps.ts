import { readFileSync } from "node:fs";
import { relative } from "node:path";
import * as native from "bun:test";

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
const capText = path === "default" ? "" : readFileSync(path, "utf8");

function readFileCaps(file: string): ScopeCaps | undefined {
  // A worker only needs the rows of the file it has reached. The checker validates
  // the whole fragment; the preload decodes only this prefix of the sorted file.
  const prefix = `\n[${JSON.stringify(file).replaceAll("\u2028", "\\u2028").replaceAll("\u2029", "\\u2029")},`;
  const first = capText.startsWith(prefix.slice(1)) ? 0 : capText.indexOf(prefix) + 1 || -1;
  if (first === -1) return undefined;

  const caps: ScopeCaps = { children: new Map(), cases: new Map() };
  for (let at = first; capText.startsWith(prefix.slice(1), at);) {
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

function scoped(title: string, callback: Registration): Registration {
  return function (this: unknown, ...args) {
    const parent = activeScope;
    activeScope = parent?.children.get(title);
    try {
      return Reflect.apply(callback, this, args);
    } finally {
      activeScope = parent;
    }
  };
}

function timeoutFor(title: unknown, options: unknown) {
  const object = options && typeof options === "object" ? options : undefined;
  if (object && ("retry" in object || "repeats" in object || "repeat" in object)) {
    throw new Error(`Bun case caps: retry and repeat are not allowed (${activeFile}: ${title})`);
  }
  const cap = typeof title === "string" ? activeScope?.cases.get(title) : undefined;
  if (cap === undefined) return options;
  const given = typeof options === "number" ? options : (object as {timeout?: number} | undefined)?.timeout;
  const timeout = typeof given === "number" && given > 0 ? Math.min(given, cap) : cap;
  return object ? { ...object, timeout } : timeout;
}

// The pinned runner renders table titles before it registers rows. Keep native table
// registration (including the callback's done argument); use its title formatting for lookup.
function tableTitle(template: string, row: unknown, index: number) {
  const args = Array.isArray(row) ? row : [row];
  let at = 0;
  return template.replace(/\$[$A-Z_a-z][$\w]*(?:\.[$\w]+)*|%[sidfjop#%]/g, (part) => {
    const value = args[at];
    if (part.startsWith("$")) {
      let property: unknown = args[0];
      for (const name of part.slice(1).split(".")) {
        property = property != null ? (Object(property) as Record<string, unknown>)[name] : undefined;
      }
      return property == null ? part : typeof property === "string" ? property : Bun.inspect(property);
    }
    if (at >= args.length) return part;
    if (part === "%#") return String(index);
    if (part === "%%") return "%";
    at++;
    if (part === "%s" && typeof value !== "string") return part;
    if (part === "%i" && !Number.isInteger(value)) return part;
    if ((part === "%d" || part === "%f") && typeof value !== "number") return part;
    if (part === "%j" || part === "%o") return JSON.stringify(value) ?? "undefined";
    if (part === "%p") return Bun.inspect(value);
    return String(value);
  });
}

function wrap(fn: Registration, describe: boolean): Registration {
  const wrapped: Registration = function (...args) {
    const [title, second, third] = args;
    const callbackAt = typeof title === "function" ? 0
      : typeof second === "function" ? 1 : typeof third === "function" ? 2 : 1;
    const optionsAt = callbackAt === 2 ? 1 : callbackAt + 1;
    if (!capText && (args[optionsAt] == null || typeof args[optionsAt] !== "object")) return fn(...args);
    enterFile();
    const bounded = timeoutFor(describe ? undefined : title, args[optionsAt]);
    if (bounded !== undefined) args[optionsAt] = bounded;
    const callback = args[callbackAt];
    if (describe && typeof title === "string" && typeof callback === "function" && activeScope) {
      args[callbackAt] = scoped(title, callback as Registration);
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
    value: (rows: unknown[]) => (title: string, second: unknown, third?: unknown) => {
      const each = Reflect.get(fn, "each");
      const body = (typeof second === "function" ? second : third) as Registration;
      const options = typeof second === "function" ? third : second;
      if (!capText) return each.call(fn, rows)(title, body, timeoutFor(undefined, options));
      enterFile();
      if (!activeScope || typeof title !== "string" || !Array.isArray(rows) || (!describe && !activeScope.cases.size)) {
        return each.call(fn, rows)(title, body, timeoutFor(describe ? undefined : title, options));
      }
      const names = rows.map((row, index) => tableTitle(title, row, index));
      const timeouts = describe ? [] : names.map((name) => timeoutFor(name, options));
      if (!describe && timeouts.every((timeout) => Object.is(timeout, timeouts[0]))) {
        return each.call(fn, rows)(title, body, timeouts[0]);
      }
      for (const [index, row] of rows.entries()) {
        const name = names[index];
        const label = "%s";
        // Prepend the formatted name as an extra parameter, preserving native call binding.
        // Preserve the residual arity, which is how Bun recognizes the optional done callback.
        const call = function (this: unknown, _name: string, ...values: unknown[]) {
          return Reflect.apply(body, row, values);
        };
        Object.defineProperty(call, "length", { value: body.length + 1 });
        const callback = describe ? scoped(name, call as Registration) : call;
        if (describe) Object.defineProperty(callback, "length", { value: call.length });
        each.call(fn, [[name, ...(Array.isArray(row) ? row : [row])]])(
          label, callback, describe ? timeoutFor(undefined, options) : timeouts[index],
        );
      }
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
