import { readFileSync } from "node:fs";
import { relative } from "node:path";
import * as native from "bun:test";

type Registration = (...args: unknown[]) => unknown;
const MODES = ["skip", "todo", "failing", "only", "concurrent", "serial"];
const CONDITIONS = ["if", "skipIf", "todoIf", "failingIf", "concurrentIf", "serialIf"];
const caps = new Map<string, number>();
const filesWithCaps = new Set<string>();
const scopes: string[] = [];
const path = process.env.LEGION_BUN_CAP_FILE;
const root = process.env.LEGION_BUN_CAP_ROOT;
if (!path || !root) throw new Error("Bun case caps: no declared cap fragment or workspace");
if (path !== "default") {
  for (const line of readFileSync(path, "utf8").trimEnd().split("\n")) {
    const [key, seconds, ...extra] = line.split("\t");
    const id = JSON.parse(key);
    if (extra.length || !Array.isArray(id) || id.length < 1 || !id.every((part) => typeof part === "string") ||
        !/^[1-9][0-9]*$/.test(seconds ?? "") || !Number.isSafeInteger(Number(seconds) * 1000)) {
      throw new Error(`Bun case caps: malformed case cap fragment: ${line}`);
    }
    const canonical = JSON.stringify(id);
    if (id.length === 1) continue; // A mixed public action can also list Go cases.
    if (caps.has(canonical)) throw new Error(`Bun case caps: repeated case ${canonical}`);
    caps.set(canonical, Number(seconds) * 1000);
    filesWithCaps.add(id[0]);
  }
}

function scoped(title: string, callback: Registration): Registration {
  return function (this: unknown, ...args) {
    scopes.push(title);
    try {
      return Reflect.apply(callback, this, args);
    } finally {
      scopes.pop();
    }
  };
}

function timeoutFor(title: unknown, options: unknown, file: string) {
  const object = options && typeof options === "object" ? options : undefined;
  if (object && ("retry" in object || "repeats" in object || "repeat" in object)) {
    throw new Error(`Bun case caps: retry and repeat are not allowed (${file}: ${title})`);
  }
  if (!filesWithCaps.has(file) || typeof title !== "string") return options;
  const cap = caps.get(JSON.stringify([file, ...scopes, title]));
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
    const [title, body, options] = args;
    if (describe) {
      if (typeof title === "string" && typeof body === "function" && caps.size) {
        args[1] = scoped(title, body as Registration);
      }
    } else if (args.length > 1) {
      const bounded = timeoutFor(title, options, relative(root!, Bun.main));
      if (bounded !== undefined) args[2] = bounded;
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
    value: (rows: unknown[]) => (title: string, body: Registration, options?: unknown) => {
      const each = Reflect.get(fn, "each");
      const file = relative(root!, Bun.main);
      if (!filesWithCaps.has(file) || typeof title !== "string" || !Array.isArray(rows)) {
        return each.call(fn, rows)(title, body, describe ? options : timeoutFor(title, options, file));
      }
      for (const [index, row] of rows.entries()) {
        const name = tableTitle(title, row, index);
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
          label, callback, describe ? options : timeoutFor(name, options, file),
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
