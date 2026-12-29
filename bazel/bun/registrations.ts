import type * as BunTest from "bun:test";
import { AsyncLocalStorage } from "node:async_hooks";
import { randomUUID } from "node:crypto";
import { existsSync, readFileSync, readdirSync, renameSync, statSync, writeFileSync } from "node:fs";
import { extname, isAbsolute, join, relative, resolve } from "node:path";
import { fileURLToPath } from "node:url";

type Location = [string, number, number];
type Origin = { site: Location | null; caller: Location | null };
type Scope = { title: string; occurrence: number } & Origin;
type Row = {
  entry: string;
  kind: "row" | "hook";
  name: string;
  suite: Scope[];
  occurrence: number;
  operand: number | null;
  default: number;
  timeout: number;
  preload: boolean;
} & Origin;
type Registration = (...args: unknown[]) => unknown;
type Loader = "js" | "jsx" | "ts" | "tsx";
type RawScope = Origin & { parent: number | null; title: string | null; marker: string | null; entry: string };
type RawRow = Omit<Row, "suite" | "occurrence"> & { scope: number | null; table: { marker: string; count: number } | null };
type ProcessReceipt = {
  loads: string[];
  mains: string[];
  scopes: RawScope[];
  rows: RawRow[];
};
type Selection = { defaultTimeout: number; fileOperands: string[]; exactFiles: boolean };
type Marker = { name: string; file: string; suites: string[] };

const directory = process.env.LEGION_BUN_REGISTRATION_DIR!;
const workspace = process.env.LEGION_BUN_REGISTRATION_ROOT!;
const cwd = process.env.LEGION_BUN_REGISTRATION_CWD!;
const maxU32 = 0xffffffff;
const bunDefault = 5000;
const modes: Readonly<Record<string, true>> = {
  skip: true, todo: true, failing: true, only: true, concurrent: true, serial: true,
};
const conditions: Readonly<Record<string, true>> = {
  if: true, skipIf: true, todoIf: true, failingIf: true, concurrentIf: true, serialIf: true,
};
const loaders: Readonly<Record<string, Loader>> = {
  ".js": "js", ".mjs": "js", ".jsx": "jsx",
  ".ts": "ts", ".mts": "ts", ".tsx": "tsx",
};
const testName = /(?:[._](?:test|spec)|_(?:test|spec)_)\.(?:m?[jt]s|[jt]sx)$/;
const markerPrefix = "__bun_registration_";
const stringify = JSON.stringify;

function fail(reason: string): never {
  throw new Error(`Bun registrations: UNKNOWN: ${reason}`);
}

function repositoryPath(path: string): string | null {
  if (!isAbsolute(path)) return null;
  const normalized = relative(workspace, path);
  return normalized && normalized !== ".." && !normalized.startsWith("../") ? normalized : null;
}

function selection(): Selection {
  return JSON.parse(readFileSync(join(directory, "selection.json"), "utf8")) as Selection;
}

function prepare(args: string[]): void {
  const firstFlag = args.shift();
  const pathname = join(cwd, "bunfig.toml");
  const config = existsSync(pathname) ? Bun.TOML.parse(readFileSync(pathname, "utf8")) : {};
  const test = (config.test ??= {}) as { preload?: string[] | string; timeout?: number; pathIgnorePatterns?: string[] };
  const preloads = typeof test.preload === "string" ? [test.preload] : (test.preload ?? []);
  if (!Array.isArray(preloads) || preloads.some((path) => typeof path !== "string")) {
    fail("invalid [test].preload in the action's bunfig.toml");
  }
  test.preload = [import.meta.path, ...preloads];
  const inherited = process.env.LEGION_BUN_REGISTRATION_TIMEOUT;
  const defaultTimeout = inherited ? Number(inherited) : (test.timeout ?? bunDefault);
  if (!Number.isInteger(defaultTimeout) || defaultTimeout < 1 || defaultTimeout > maxU32) {
    fail("invalid command or configured Bun timeout");
  }
  const pathMode = args.some((arg) => /^(?:\/|\.\.?\/)/.test(arg));
  const fileOperands: string[] = [];
  for (const arg of args) {
    const path = resolve(cwd, arg);
    const name = repositoryPath(path);
    const stat = name ? statSync(path, { throwIfNoEntry: false }) : undefined;
    if (pathMode && !stat) fail(`selected file or directory is missing: ${name ?? "<outside workspace>"}`);
    if (name && stat?.isFile()) fileOperands.push(name);
  }
  const exactFiles = pathMode && firstFlag === "unfiltered" && !test.pathIgnorePatterns?.length
    && fileOperands.length === args.length;
  writeFileSync(join(directory, "selection.json"), stringify({ defaultTimeout, fileOperands, exactFiles }), { flag: "wx" });
  const staged = join(directory, "bunfig.toml");
  writeFileSync(staged, Bun.TOML.stringify(config), { flag: "wx" });
  renameSync(staged, pathname);
}

function argumentsFor(args: unknown[]): { label: unknown; callbackAt: number; options: unknown } {
  const [first, second, third] = args;
  if (third != null) {
    return typeof second === "function"
      ? { label: first, callbackAt: 1, options: third }
      : { label: first, callbackAt: 2, options: second };
  }
  if (typeof first === "function" && typeof second !== "function") {
    return { label: undefined, callbackAt: 0, options: second };
  }
  return { label: first, callbackAt: 1, options: undefined };
}

function normalizedTitle(label: unknown, fallback: string): string {
  if (label == null) return fallback;
  if (typeof label === "number" || typeof label === "string") return String(label);
  if (typeof label === "function" && label.name) return label.name;
  return fail("unsupported native registration title");
}

function operandFor(options: unknown): number | null {
  if (options == null) return null;
  if (typeof options === "object") {
    const value = Reflect.get(options, "timeout");
    if (!("timeout" in options) && value === undefined) return null;
    options = value;
  }
  if (typeof options !== "number" || Number.isNaN(options)) fail("invalid native timeout operand");
  return Math.min(maxU32, Math.max(0, Math.trunc(options)));
}

function origin(): Origin {
  const frames = new Error().stack?.split("\n").slice(1) ?? [];
  const locations: Location[] = [];
  for (const frame of frames) {
    const match = frame.trim().match(/(?:\(|^at )((?:file:\/\/)?\/.*):(\d+):(\d+)\)?$/);
    if (!match) continue;
    const absolute = match[1].startsWith("file:") ? fileURLToPath(match[1]) : match[1];
    if (absolute === import.meta.path) continue;
    const path = repositoryPath(absolute);
    if (path) locations.push([path, Number(match[2]), Number(match[3])]);
    if (locations.length === 2) break;
  }
  return { site: locations[0] ?? null, caller: locations[1] ?? null };
}

function installRecorder(): void {
  const state = selection();
  const id = randomUUID();
  const receiptPath = join(directory, `${id}.complete`);
  const startPath = join(directory, `${id}.start`);
  writeFileSync(startPath, "", { flag: "wx" });
  const cjs = require("bun:test") as typeof BunTest;
  const native = { ...cjs };
  const nativeSkip = native.test.skip;
  const nativeEach = nativeSkip.each.bind(nativeSkip);
  const nativeAfterAll = native.afterAll;
  const nativeDefault = native.setDefaultTimeout;
  const markerNoop = () => {};
  const scopes: RawScope[] = [];
  const rows: RawRow[] = [];
  const loads = new Set<string>();
  const mains = new Set<string>();
  const contexts = new AsyncLocalStorage<number>();
  let initialMain: string | undefined;
  let lastMain: string | undefined;
  let currentDefault = state.defaultTimeout;
  let completed = false;
  let invalid = false;
  let markerIndex = 0;

  function reject(reason: string): never {
    invalid = true;
    writeFileSync(join(directory, `${id}.invalid`), reason);
    return fail(reason);
  }

  function enter(): string {
    if (completed) reject("registration or entry load after native completion");
    const main = repositoryPath(Bun.main);
    if (!main) return reject("Bun.main is outside the copied workspace");
    initialMain ??= main;
    if (lastMain !== undefined && main !== lastMain) currentDefault = state.defaultTimeout;
    lastMain = main;
    return main;
  }

  function setDefaultTimeout(timeout: number): void {
    enter();
    nativeDefault(timeout);
    currentDefault = Math.max(0, timeout | 0);
  }

  function nextMarker(): string {
    return `${markerPrefix}${id}_${++markerIndex}__`;
  }

  function registrationOrigin(entry: string): Origin {
    const source = origin();
    if (/\.(?:cjs|cts)$/.test(entry) && (source.site?.[0] === entry || source.caller?.[0] === entry)) {
      loads.add(entry);
      mains.add(entry);
    }
    return source;
  }

  function record(kind: Row["kind"], name: string, options: unknown, table: RawRow["table"]): void {
    const entry = enter();
    const { site, caller } = registrationOrigin(entry);
    const operand = operandFor(options);
    rows.push({
      entry, kind, name, site, caller, operand,
      default: currentDefault,
      timeout: operand ?? currentDefault,
      preload: !mains.has(entry) && entry === initialMain,
      scope: contexts.getStore() ?? null,
      table,
    });
  }

  function wrapped(nativeCall: Registration, isDescribe: boolean, table?: unknown[]): Registration {
    return new Proxy(nativeCall, {
      apply(target, targetThis, args: unknown[]) {
        const { label, callbackAt, options } = argumentsFor(args);
        if (isDescribe) {
          const callback = args[callbackAt];
          if (typeof callback !== "function") return Reflect.apply(target, targetThis, args);
          const entry = enter();
          const source = registrationOrigin(entry);
          const parent = contexts.getStore() ?? null;
          const title = table || typeof label === "function" ? null : normalizedTitle(label, "");
          const collect = function (this: unknown, ...data: unknown[]) {
            if (enter() !== entry) reject("a suite callback ran in a different Bun entry");
            const marker = title === null ? nextMarker() : null;
            const scope = scopes.push({ ...source, entry, parent, title, marker }) - 1;
            if (marker) nativeSkip(marker, markerNoop);
            return contexts.run(scope, () => Reflect.apply(callback, this, data));
          };
          Object.defineProperty(collect, "length", { value: callback.length });
          args[callbackAt] = collect;
          return Reflect.apply(target, targetThis, args);
        }
        const name = normalizedTitle(label, "(unnamed)");
        if (table === undefined) {
          record("row", xmlTitle(name), options, null);
        } else if (table.length > 0) {
          const marker = nextMarker();
          record("row", name, options, { marker, count: table.length });
          nativeEach(table)(`${marker} %# ${name}`, markerNoop);
        }
      },
      get(target, property) {
        const value = Reflect.get(target, property);
        if (typeof property !== "string" || typeof value !== "function") return value;
        if (Object.hasOwn(modes, property)) return wrapped(value, isDescribe, table);
        if (Object.hasOwn(conditions, property)) {
          return (...args: unknown[]) => wrapped(Reflect.apply(value, target, args), isDescribe, table);
        }
        if (property === "each") {
          return (records: unknown[]) => wrapped(Reflect.apply(value, target, [records]), isDescribe, records);
        }
        return value;
      },
    });
  }

  const hooks = Object.fromEntries(["beforeAll", "beforeEach", "afterAll", "afterEach"].map((phase) => [
    phase,
    (callback: unknown, options?: unknown) => {
      if (typeof callback !== "function") fail(`${phase} expects a function`);
      record("hook", phase, options, null);
    },
  ]));
  const replacements = {
    describe: wrapped(native.describe as Registration, true),
    test: wrapped(native.test as Registration, false),
    it: wrapped(native.it as Registration, false),
    ...hooks,
    setDefaultTimeout,
    jest: Object.assign(native.jest, { setTimeout: setDefaultTimeout }),
  };
  Object.assign(cjs, replacements);
  native.mock.module("bun:test", () => ({ ...native, ...replacements }));
  for (const [name, binding] of Object.entries(replacements)) {
    if (typeof Reflect.get(globalThis, name) === "function" && !Reflect.set(globalThis, name, binding)) {
      reject(`could not intercept implicit Bun test binding ${name}`);
    }
  }

  const filter = new RegExp([
    `${workspace.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}/[\\s\\S]*${testName.source}`,
    ...state.fileOperands
      .filter((file) => Object.hasOwn(loaders, extname(file)))
      .map((file) => `${join(workspace, file).replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}$`),
  ].map((pattern) => `^${pattern}`).join("|"));
  Bun.plugin({
    name: "Bun test entry observation",
    setup(build) {
      build.onLoad({ filter }, ({ path }) => {
        const file = repositoryPath(path);
        if (!file) return reject("observed a Bun entry outside the copied workspace");
        const loader = loaders[extname(path)];
        if (!loader) return reject(`unsupported Bun entry loader for ${file}`);
        const entry = enter();
        loads.add(file);
        if (file === entry) mains.add(entry);
        return { contents: readFileSync(path), loader };
      });
    },
  });
  nativeAfterAll(() => {
    if (invalid || completed) reject("invalid or repeated native registration completion");
    completed = true;
    const receipt: ProcessReceipt = { loads: [...loads], mains: [...mains], scopes, rows };
    writeFileSync(receiptPath, stringify(receipt), { flag: "wx" });
  });
}

function decodeXML(escaped: string): string {
  const entities: Record<string, string> = { amp: "&", apos: "'", quot: '"', lt: "<", gt: ">" };
  return escaped.replace(/&(?:#x[0-9a-f]+|#\d+|\w+);/gi, (entity) => {
    const name = entity.slice(1, -1);
    if (name.startsWith("#x")) return String.fromCodePoint(parseInt(name.slice(2), 16));
    if (name.startsWith("#")) return String.fromCodePoint(Number(name.slice(1)));
    if (!Object.hasOwn(entities, name)) fail("invalid entity in native JUnit report");
    return entities[name];
  });
}

function nativeMarkers(): Marker[] {
  const path = join(directory, "junit.xml");
  if (!existsSync(path)) return [];
  const xml = readFileSync(path, "utf8");
  const tag = /\s*<(?:(\?xml version="1\.0" encoding="UTF-8"\?)|(\/?)([a-z]+)((?:\s+[a-z][a-z0-9_-]*="[^"<]*")*)\s*(\/?))>/gy;
  const stack: { element: string; attributes: Map<string, string> }[] = [];
  const markers: Marker[] = [];
  let declaredTests: number | undefined;
  let closed = false;
  let header = false;
  let offset = 0;
  while (offset < xml.length) {
    const token = tag.exec(xml);
    if (!token) {
      if (xml.slice(offset).trim() === "") break;
      fail("missing or malformed native JUnit report");
    }
    if (closed) fail("unexpected data after native JUnit report");
    offset = tag.lastIndex;
    const [, declaration, close, element, rawAttributes, empty] = token;
    if (declaration) {
      if (header) fail("duplicate native JUnit declaration");
      header = true;
      continue;
    }
    if (!header) fail("missing native JUnit declaration");
    const attributes = new Map<string, string>();
    for (const [, key, value] of rawAttributes.matchAll(/([a-z][a-z0-9_-]*)="([^"]*)"/g)) {
      if (attributes.has(key)) fail("duplicate native JUnit attribute");
      attributes.set(key, decodeXML(value));
    }
    if (close) {
      if (empty || attributes.size || stack.pop()?.element !== element) fail("unbalanced native JUnit report");
      if (element === "testsuites") closed = true;
      continue;
    }
    const parent = stack.at(-1)?.element;
    if (element === "testsuites" && parent === undefined) {
      if (attributes.get("failures") !== "0" || !/^\d+$/.test(attributes.get("tests") ?? "")) {
        fail("native JUnit report does not attest successful marker collection");
      }
      declaredTests = Number(attributes.get("tests"));
    } else if (element === "testcase" && parent === "testsuite") {
      const enclosing = stack.filter((part) => part.element === "testsuite");
      const file = repositoryPath(resolve(cwd, enclosing[0]?.attributes.get("file") ?? ""));
      const name = attributes.get("name");
      if (!file || !name?.startsWith(markerPrefix)) fail("unexpected testcase in native registration JUnit report");
      markers.push({ name, file, suites: enclosing.slice(1).map((part) => part.attributes.get("name") ?? "") });
    } else if (
      !(element === "testsuite" && (parent === "testsuites" || parent === "testsuite")) &&
      !(element === "skipped" && parent === "testcase") &&
      !(element === "properties" && parent === "testsuite") &&
      !(element === "property" && parent === "properties")
    ) {
      fail(`unexpected ${element} element in native registration JUnit report`);
    }
    if (!empty) stack.push({ element, attributes });
  }
  if (!closed || stack.length || markers.length !== declaredTests) fail("incomplete native JUnit marker report");
  return markers;
}

function finish(): void {
  const files = readdirSync(directory);
  const started = files.filter((file) => file.endsWith(".start"));
  const receipts = files.filter((file) => file.endsWith(".complete"));
  if (!started.length || started.length !== receipts.length || files.some((file) => file.endsWith(".invalid"))) {
    fail("missing, invalid or incomplete native process completion evidence for selected entries");
  }
  const records = started.map((name) => {
    const path = join(directory, name.replace(/\.start$/, ".complete"));
    if (!existsSync(path)) fail("missing native worker completion");
    return JSON.parse(readFileSync(path, "utf8")) as ProcessReceipt;
  });
  const stderr = readFileSync(join(directory, "stderr"), "utf8");
  const countMatches = [...stderr.matchAll(/^(?:Ran \d+ tests? across (\d+) files?\.|error: regex .+ matched 0 tests\. Searched (\d+) files? \(skipping \d+ tests?\)) /gm)];
  const count = Number(countMatches[0]?.[1] ?? countMatches[0]?.[2]);
  if (countMatches.length !== 1 || !Number.isSafeInteger(count) || count < 1) {
    fail("Bun did not report an unambiguous selected-file count");
  }
  const observed = new Set(records.flatMap((receipt) => receipt.loads));
  const selected = new Set(records.flatMap((receipt) => receipt.mains));
  const state = selection();
  if (state.exactFiles) {
    if (new Set(state.fileOperands).size !== count) fail("Bun selected a different number of files than the resolved operands");
    for (const path of state.fileOperands) selected.add(path);
  }
  if (selected.size < count) {
    for (const line of stderr.split("\n")) {
      if (!line.endsWith(":")) continue;
      const path = repositoryPath(resolve(cwd, line.slice(0, -1)));
      if (path && observed.has(path)) selected.add(path);
    }
  }
  if (selected.size !== count || [...selected].some((file) => !observed.has(file))) {
    fail(`Bun reported ${count} selected files but the loader and selection evidence identify ${selected.size}`);
  }

  const markers = new Map<string, Marker[]>();
  for (const item of nativeMarkers()) {
    const id = item.name.split(" ", 1)[0];
    const group = markers.get(id) ?? [];
    group.push(item);
    markers.set(id, group);
  }
  function takeMarkers(id: string, count: number, entry: string): Marker[] {
    const found = markers.get(id);
    if (found?.length !== count || found.some((marker) => marker.file !== entry)) {
      return fail(`missing or ambiguous native table markers in ${entry}`);
    }
    markers.delete(id);
    return found;
  }

  const rowsByEntry = new Map<string, Row[]>();
  const rowOccurrences = new Map<string, number>();
  const ownedEntries = new Set<string>();
  for (const { rows, scopes, mains } of records) {
    for (const entry of mains) {
      if (ownedEntries.has(entry)) fail(`multiple native processes owned the same entry ${entry}`);
      ownedEntries.add(entry);
    }
    const paths: Scope[][] = [];
    const reportedPaths: string[][] = [];
    const occurrences = new Map<string, number>();
    for (const { entry, title: rawTitle, marker, parent, site, caller } of scopes) {
      const ancestry = parent === null ? [] : paths[parent];
      const reportedParent = parent === null ? [] : reportedPaths[parent];
      if (!ancestry) fail(`missing recorded parent suite in ${entry}`);
      let title = rawTitle === null ? null : xmlTitle(rawTitle);
      let reported = rawTitle !== null && rawTitle !== "";
      if (marker) {
        const [probe] = takeMarkers(marker, 1, entry);
        if (probe.name !== marker
          || probe.suites.length < reportedParent.length
          || probe.suites.length > reportedParent.length + 1
          || reportedParent.some((name, index) => probe.suites[index] !== name)) {
          fail(`native suite marker has a different parent in ${entry}`);
        }
        title = probe.suites[reportedParent.length] ?? "";
        reported = probe.suites.length > reportedParent.length;
      }
      if (title === null) fail(`missing native suite title in ${entry}`);
      const key = stringify([entry, parent, title]);
      const occurrence = (occurrences.get(key) ?? 0) + 1;
      occurrences.set(key, occurrence);
      paths.push([...ancestry, { title, occurrence, site, caller }]);
      reportedPaths.push(reported ? [...reportedParent, title] : reportedParent);
    }
    for (const { entry, kind, name, scope, site, caller, operand, default: fallback, timeout, preload, table } of rows) {
      const suite = scope === null ? [] : paths[scope];
      if (!selected.has(entry) || !suite) fail(`registration has an unobserved entry or suite in ${entry}`);
      const output = rowsByEntry.get(entry) ?? [];
      let names = [name];
      if (table) {
        const parents = scope === null ? [] : reportedPaths[scope];
        const expanded = new Map<number, string>();
        const emptyArguments: string[] = [];
        for (const marker of takeMarkers(table.marker, table.count, entry)) {
          const suffix = marker.name.slice(table.marker.length + 1);
          const match = /^(%#|\d+) ([\s\S]*)$/.exec(suffix);
          if (!marker.name.startsWith(`${table.marker} `) || !match || stringify(marker.suites) !== stringify(parents)) {
            fail(`native row marker has a different parent or invalid index in ${entry}`);
          }
          const [, index, title] = match;
          if (index === "%#") {
            emptyArguments.push(title);
          } else {
            const position = Number(index);
            if (position >= table.count || expanded.has(position)) fail(`ambiguous native table row index in ${entry}`);
            expanded.set(position, title);
          }
        }
        if (new Set(emptyArguments).size > 1) fail(`ambiguous empty native table rows in ${entry}`);
        names = Array.from({ length: table.count }, (_, position) => expanded.get(position) ?? emptyArguments[0]);
      }
      for (const title of names) {
        const identity = stringify([entry, suite.map(({ title: name, occurrence }) => [name, occurrence]), kind, title]);
        const occurrence = (rowOccurrences.get(identity) ?? 0) + 1;
        rowOccurrences.set(identity, occurrence);
        output.push({ entry, kind, name: title, suite, occurrence, site, caller, operand, default: fallback, timeout, preload });
      }
      rowsByEntry.set(entry, output);
    }
  }
  if (markers.size) fail("native JUnit report contains unclaimed registration markers");
  const entries = [...selected].sort((left, right) => Buffer.compare(Buffer.from(left), Buffer.from(right)));
  const target = process.env.LEGION_CASE_CAP_TARGET;
  if (!target) fail("missing Bazel Bun action label");
  const rows = entries.flatMap((entry) => rowsByEntry.get(entry) ?? []);
  writeFileSync(join(directory, "registrations.json"), `${stringify({ format: 1, target, bun: Bun.version, entries, rows })}\n`, { flag: "wx" });
}

function xmlTitle(title: string): string {
  // biome-ignore lint/suspicious/noControlCharactersInRegex: XML 1.0 discards these bytes.
  return title.replace(/[\x00-\x08\x0b\x0c\x0e-\x1f]/g, "");
}

if (import.meta.main) {
  try {
    if (process.argv[2] === "prepare") prepare(process.argv.slice(3));
    else if (process.argv[2] === "finish") finish();
    else fail("invalid recorder operation");
  } catch (error) {
    const message = String(error);
    console.error(message.includes("Bun registrations: UNKNOWN:") ? message : `Bun registrations: UNKNOWN: ${message}`);
    process.exitCode = 2;
  }
} else {
  installRecorder();
}
