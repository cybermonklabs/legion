import type * as BunTest from "bun:test";
import { AsyncLocalStorage } from "node:async_hooks";
import { existsSync, lstatSync, mkdirSync, readFileSync, readdirSync, realpathSync, renameSync, statSync, symlinkSync, writeFileSync } from "node:fs";
import { dirname, isAbsolute, join, relative, resolve } from "node:path";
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
type RawScope = Origin & { parent: number | null; title: string | null; marker: string | null; order: number };
type RawRow = Omit<Row, "suite" | "occurrence"> & { scope: number | null; table: { marker: string; count: number } | null };
type Setter = { site: Location; preload: boolean; timeout: number; position: number };
type EntryDefaults = { entry: string; worker: boolean; setters: Setter[] };
type ProcessReceipt = EntryDefaults & { scopes: RawScope[]; rows: RawRow[] };
type Selection = { defaultTimeout: number };
type Marker = { name: string; file: string; suites: string[] };

const directory = process.env.LEGION_BUN_REGISTRATION_DIR!;
const workspace = process.env.LEGION_BUN_REGISTRATION_ROOT!;
const cwd = process.env.LEGION_BUN_REGISTRATION_CWD!;
const actionDirectory = relative(workspace, cwd);
const maxU32 = 0xffffffff;
const bunDefault = 5000;
const completionTimeoutMs = 30_000;
const modes: Readonly<Record<string, true>> = {
  skip: true, todo: true, failing: true, only: true, concurrent: true, serial: true,
};
const conditions: Readonly<Record<string, true>> = {
  if: true, skipIf: true, todoIf: true, failingIf: true, concurrentIf: true, serialIf: true,
};
const testName = /[._](?:test|spec)\.[^.]+$/i;
const entryReadyKey = "legion.bun.registration.entry-ready";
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

function actionConfig() {
  const pathname = join(cwd, "bunfig.toml");
  const config = existsSync(pathname) ? Bun.TOML.parse(readFileSync(pathname, "utf8")) : {};
  const test = (config.test ??= {}) as {
    preload?: string[] | string;
    root?: string;
    pathIgnorePatterns?: string[] | string;
  };
  return { pathname, config, test };
}

function actionMetadata(entries: string[]) {
  const target = process.env.LEGION_CASE_CAP_TARGET;
  if (!target) fail("missing Bazel Bun action label");
  const args = readFileSync(join(directory, "arguments"), "utf8").split("\0").slice(0, -1);
  return { target, bun: Bun.version, directory: actionDirectory, arguments: args, entries };
}

function prepare(args: string[]): void {
  if (actionDirectory === ".." || actionDirectory.startsWith("../")) fail("Bun action directory leaves the copied workspace");
  const { config, test } = actionConfig();
  const discovery = join(directory, "discovery");
  mkdirSync(join(discovery, actionDirectory), { recursive: true });
  const stub = `require("node:fs").appendFileSync(process.env.LEGION_BUN_REGISTRATION_DISCOVERY_LOG, JSON.stringify(Bun.main) + "\\n");\n`;
  const ancestors = new Set<string>();
  const scanned = new Set<string>();
  function mirror(absolute: string, explicit: boolean): void {
    const path = absolute === workspace ? "" : repositoryPath(absolute);
    const stat = path === null ? undefined : statSync(absolute, { throwIfNoEntry: false });
    if (!stat || path === null) {
      if (explicit) fail(`selected file or directory is missing: ${path ?? "<outside workspace>"}`);
      return;
    }
    const real = realpathSync(absolute);
    if (real !== workspace && !repositoryPath(real)) fail(`discovery path leaves the copied workspace: ${path}`);
    const dest = join(discovery, path);
    if (real !== absolute) {
      let source = workspace;
      let alias = discovery;
      for (const segment of path.split("/")) {
        source = join(source, segment);
        alias = join(alias, segment);
        if (!lstatSync(source).isSymbolicLink()) continue;
        const target = realpathSync(source);
        const targetPath = repositoryPath(target);
        if (!targetPath || ancestors.has(target)) fail(`unresolvable or cyclic test alias: ${path}`);
        const projected = join(discovery, targetPath);
        if (statSync(target).isDirectory()) mkdirSync(projected, { recursive: true });
        mkdirSync(dirname(alias), { recursive: true });
        if (!lstatSync(alias, { throwIfNoEntry: false })) symlinkSync(relative(dirname(alias), projected), alias);
      }
      mirror(real, explicit);
      return;
    }
    if (stat.isDirectory()) {
      if (explicit) mkdirSync(dest, { recursive: true });
      if (scanned.has(real)) return;
      ancestors.add(real);
      for (const child of readdirSync(absolute, { withFileTypes: true })) {
        const childPath = join(absolute, child.name);
        const kind = child.isSymbolicLink() ? statSync(childPath, { throwIfNoEntry: false }) : child;
        if (kind?.isDirectory()) {
          if (child.name.startsWith(".") || child.name.toLowerCase() === "node_modules") continue;
          mirror(childPath, false);
        } else if (kind?.isFile() && testName.test(child.name)) {
          mirror(childPath, false);
        }
      }
      ancestors.delete(real);
      scanned.add(real);
    } else if (stat.isFile()) {
      mkdirSync(dirname(dest), { recursive: true });
      writeFileSync(dest, stub);
    }
  }
  const pathMode = args.some((arg) => /^(?:\/|\.\.?\/)/.test(arg));
  if (pathMode) {
    for (const arg of args) mirror(resolve(cwd, arg), true);
  } else {
    mirror(resolve(cwd, test.root ?? "."), true);
  }
  const discoveryArgs = args.map((arg) => isAbsolute(arg) ? join(discovery, relative(workspace, arg)) : arg);
  writeFileSync(join(directory, "discovery-args"), discoveryArgs.map((arg) => `${arg}\0`).join(""), { flag: "wx" });
  const discoveryTest: Record<string, unknown> = {};
  if (test.root !== undefined) {
    discoveryTest.root = isAbsolute(test.root) ? join(discovery, relative(workspace, test.root)) : test.root;
  }
  if (test.pathIgnorePatterns !== undefined) discoveryTest.pathIgnorePatterns = test.pathIgnorePatterns;
  const discoveryConfig = config.loader ? { loader: config.loader, test: discoveryTest } : { test: discoveryTest };
  writeFileSync(join(directory, "discovery.toml"), Bun.TOML.stringify(discoveryConfig), { flag: "wx" });
}

function prepareCapture(): void {
  const { pathname, config, test } = actionConfig();
  const configuredPreloads = test.preload ?? config.preload;
  const preloads = typeof configuredPreloads === "string" ? [configuredPreloads] : (configuredPreloads ?? []);
  if (!Array.isArray(preloads) || preloads.some((path) => typeof path !== "string")) {
    fail("invalid [test].preload in the action's bunfig.toml");
  }
  const inherited = process.env.LEGION_BUN_REGISTRATION_TIMEOUT;
  const defaultTimeout = inherited ? Number(inherited) : bunDefault;
  if (!Number.isInteger(defaultTimeout) || defaultTimeout < 1 || defaultTimeout > maxU32) {
    fail("invalid command Bun timeout");
  }
  delete test.pathIgnorePatterns;
  writeFileSync(join(directory, "selection.json"), stringify({ defaultTimeout }), { flag: "wx" });
  writeFileSync(
    join(directory, "entry-ready.ts"),
    `Reflect.get(globalThis, Symbol.for(${stringify(entryReadyKey)}))();\n`,
    { flag: "wx" },
  );
  test.preload = [import.meta.path, ...preloads];
  const staged = join(directory, "bunfig.toml");
  writeFileSync(staged, Bun.TOML.stringify(config), { flag: "wx" });
  renameSync(staged, pathname);
}

function selectedCount(stderr: string): number {
  const summaries = [...stderr.matchAll(/^(?:Ran \d+ tests? across (\d+) files?\.|error: regex .+ matched 0 tests\. Searched (\d+) files? \(skipping \d+ tests?\)) /gm)];
  const count = Number(summaries[0]?.[1] ?? summaries[0]?.[2]);
  if (summaries.length !== 1 || !Number.isSafeInteger(count) || count < 1) {
    fail("Bun did not report an unambiguous selected-file count");
  }
  return count;
}

function selectEntries(discoveryOnly: boolean, noIsolate: boolean): void {
  const count = selectedCount(readFileSync(join(directory, "discovery.stderr"), "utf8"));
  const mirror = join(directory, "discovery");
  const log = join(directory, "discovery-loads.jsonl");
  const discovery = existsSync(log) ? readFileSync(log, "utf8").trimEnd().split("\n") : [];
  const entries = discovery.map((line) => {
    const selected = JSON.parse(line);
    const entry = typeof selected === "string" && selected.startsWith(`${mirror}/`)
      ? repositoryPath(join(workspace, relative(mirror, selected))) : null;
    if (!entry || !statSync(join(workspace, entry), { throwIfNoEntry: false })?.isFile()) {
      return fail("native discovery observed a file outside the staged test inputs");
    }
    return entry;
  });
  if (count !== entries.length || count !== new Set(entries).size) {
    fail(`Bun reported ${count} selected files but loaded ${entries.length} discovery stubs`);
  }
  if (noIsolate && entries.length > 1) fail("multiple selected entries with --no-isolate are unsupported");
  entries.sort((left, right) => Buffer.compare(Buffer.from(left), Buffer.from(right)));
  if (discoveryOnly) {
    writeFileSync(join(directory, "discovery.json"), `${stringify({ format: 1, ...actionMetadata(entries) })}\n`, { flag: "wx" });
  } else {
    writeFileSync(join(directory, "entries"), entries.map((entry) => `${entry}\0`).join(""), { flag: "wx" });
  }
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
  const expected = process.env.LEGION_BUN_REGISTRATION_ENTRY!;
  const processDirectory = process.env.LEGION_BUN_REGISTRATION_PROCESS_DIR!;
  const carrier = process.env.LEGION_BUN_REGISTRATION_CARRIER;
  const carrierProcess = Boolean(carrier && Bun.main === carrier);
  const name = carrierProcess ? "carrier" : "candidate";
  const receiptPath = join(processDirectory, `${name}.complete`);
  writeFileSync(join(processDirectory, `${name}.start`), "", { flag: "wx" });
  const worker = readFileSync("/proc/self/cmdline", "utf8").split("\0").includes("--test-worker");
  const state = selection();
  const cjs = require("bun:test") as typeof BunTest;
  const native = { ...cjs };
  const nativeSkip = native.test.skip;
  const nativeEach = nativeSkip.each.bind(nativeSkip);
  const nativeAfterAll = native.afterAll;
  const nativeDefault = native.setDefaultTimeout;
  const markerNoop = () => {};
  const scopes: RawScope[] = [];
  const rows: RawRow[] = [];
  const setters: Setter[] = [];
  const contexts = new AsyncLocalStorage<number>();
  const nativeContext = AsyncLocalStorage.snapshot();
  let nativeScope: number | null = null;
  let ready = false;
  let suiteOrder = 0;
  let currentDefault = state.defaultTimeout;
  let position = 0;
  let completed = false;
  let invalid = false;
  let markerIndex = 0;

  function reject(reason: string): never {
    invalid = true;
    writeFileSync(join(processDirectory, `${name}.invalid`), reason);
    return fail(reason);
  }

  function enter(): string {
    if (completed) reject("registration after native completion");
    if (carrierProcess ? Bun.main !== carrier : repositoryPath(Bun.main) !== expected) {
      reject(`native Bun ran a different entry than ${expected}`);
    }
    return expected;
  }

  Object.defineProperty(globalThis, Symbol.for(entryReadyKey), {
    value: () => {
      enter();
      if (ready) reject("repeated end of native preloads");
      ready = true;
    },
  });

  function setDefaultTimeout(timeout: number): void {
    enter();
    if (!Number.isInteger(timeout) || timeout < 1 || timeout > 0x7fffffff) {
      reject("unsupported native default timeout setter value");
    }
    const { site } = origin();
    if (!site || site[1] < 1 || site[2] < 1) return reject("native default timeout setter has no repository site");
    nativeDefault(timeout);
    setters.push({ site, preload: !ready, timeout, position });
    currentDefault = timeout;
  }

  function nextMarker(): string {
    return `${markerPrefix}${process.pid}_${++markerIndex}__`;
  }

  function currentScope(): number | null {
    return contexts.getStore() ?? nativeScope;
  }

  function runInNativeScope<T>(invoke: () => T): T {
    const previous = nativeScope;
    // Bun can run table getters that register rows in the enclosing suite.
    nativeScope = currentScope();
    try {
      return nativeContext(invoke);
    } finally {
      nativeScope = previous;
    }
  }

  function record(kind: Row["kind"], name: string, options: unknown, table: RawRow["table"]): void {
    const entry = enter();
    const { site, caller } = origin();
    const operand = operandFor(options);
    rows.push({
      entry, kind, name, site, caller, operand,
      default: currentDefault,
      timeout: operand ?? currentDefault,
      preload: !ready,
      scope: currentScope(),
      table,
    });
    position += table?.count ?? 1;
  }

  function wrapped(nativeCall: Registration, isDescribe: boolean, table?: unknown[], optional = false): Registration {
    return new Proxy(nativeCall, {
      apply(target, targetThis, args: unknown[]) {
        const { label, callbackAt, options } = argumentsFor(args);
        if (isDescribe) {
          const callback = args[callbackAt];
          enter();
          const source = origin();
          const parent = currentScope();
          const title = table || typeof label === "function" ? null : normalizedTitle(label, "");
          const order = ++suiteOrder;
          if (typeof callback !== "function" && !(table && optional && callback == null)) {
            if (title === null) reject("cannot observe a table suite without a callback");
            const result = Reflect.apply(target, targetThis, args);
            scopes.push({ ...source, parent, title, marker: null, order });
            return result;
          }
          const nestedTable = table !== undefined && contexts.getStore() !== undefined;
          const callerContext = nestedTable ? AsyncLocalStorage.snapshot() : undefined;
          const collect = function (this: unknown, ...data: unknown[]) {
            enter();
            const marker = title === null ? nextMarker() : null;
            const scope = scopes.push({ ...source, parent, title, marker, order }) - 1;
            if (marker) nativeSkip(marker, markerNoop);
            if (typeof callback === "function") {
              const invoke = () => contexts.run(scope, () => Reflect.apply(callback, this, data));
              return callerContext ? callerContext(invoke) : invoke();
            }
          };
          if (typeof callback === "function") Object.defineProperty(collect, "length", { value: callback.length });
          args[callbackAt] = collect;
          // Bun 1.4.4 cannot bind a table callback while the recorder's async scope is active.
          if (nestedTable) return runInNativeScope(() => Reflect.apply(target, targetThis, args));
          return Reflect.apply(target, targetThis, args);
        }
        const name = normalizedTitle(label, "(unnamed)");
        if (table === undefined) {
          record("row", xmlTitle(name), options, null);
        } else if (table.length > 0) {
          const marker = nextMarker();
          record("row", name, options, { marker, count: table.length });
          runInNativeScope(() => nativeEach(table)(`${marker} %# ${name}`, markerNoop));
        }
      },
      get(target, property) {
        const value = Reflect.get(target, property);
        if (typeof property !== "string" || typeof value !== "function") return value;
        if (Object.hasOwn(modes, property)) {
          return wrapped(value, isDescribe, table, optional || property === "skip" || property === "todo");
        }
        if (Object.hasOwn(conditions, property)) {
          return (...args: unknown[]) => {
            const conditional = Reflect.apply(value, target, args);
            const skipped = property === "if" ? !args[0] : (property === "skipIf" || property === "todoIf") && args[0] === true;
            return wrapped(conditional, isDescribe, table, optional || skipped);
          };
        }
        if (property === "each") {
          return (records: unknown[]) => wrapped(Reflect.apply(value, target, [records]), isDescribe, records, optional);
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

  enter();
  nativeAfterAll(() => {
    if (invalid || completed || !ready) reject("missing or invalid completion after native preloads");
    enter();
    completed = true;
    const receipt: ProcessReceipt = { entry: expected, worker, scopes, rows, setters };
    writeFileSync(receiptPath, stringify(receipt), { flag: "wx" });
  }, completionTimeoutMs);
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

function nativeMarkers(processDirectory: string): Marker[] {
  const path = join(processDirectory, "junit.xml");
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

function finish(plainSerial: boolean): void {
  const entries = readFileSync(join(directory, "entries"), "utf8").split("\0").slice(0, -1);
  const carrier = Boolean(process.env.LEGION_BUN_REGISTRATION_CARRIER);
  const rows: Row[] = [];
  const census: { entry: string; suite: Scope[] }[] = [];
  const defaults: EntryDefaults[] = [];
  if (!entries.length) fail("native discovery returned no entries");
  for (const [index, entry] of entries.entries()) {
    const processDirectory = join(directory, `entry-${index}`);
    const files = readdirSync(processDirectory);
    const roles = carrier ? ["candidate", "carrier"] : ["candidate"];
    if (files.some((file) => file.endsWith(".invalid"))
      || roles.some((role) => !files.includes(`${role}.start`) || !files.includes(`${role}.complete`))) {
      fail(`missing or invalid native process completion for ${entry}`);
    }
    const processes = roles.map((role) => JSON.parse(
      readFileSync(join(processDirectory, `${role}.complete`), "utf8"),
    ) as ProcessReceipt);
    if (processes.some((process) => process.entry !== entry || process.worker !== carrier)) {
      fail(`native process used a different entry or worker mode for ${entry}`);
    }
    if (carrier && (processes[1].scopes.length || processes[1].rows.some((row) => !row.preload)
      || processes[1].setters.some((setter) => !setter.preload))) {
      fail(`trusted worker carrier registered a candidate scope or row for ${entry}`);
    }
    if (selectedCount(readFileSync(join(processDirectory, "stderr"), "utf8")) !== roles.length) {
      fail(`native capture selected a different number of files for ${entry}`);
    }
    const candidate = processes[0];
    if (plainSerial && entries.length > 1 && candidate.setters.some((setter) => setter.preload)) {
      fail(`plain serial Bun resets the preload default between files; recording ${entry} in a fresh process changes it`);
    }
    defaults.push({ entry, worker: candidate.worker, setters: candidate.setters });
    const output = normalizeProcess(candidate, nativeMarkers(processDirectory));
    rows.push(...output.rows);
    census.push(...output.scopes.map((suite) => ({ entry, suite })));
  }
  writeFileSync(
    join(directory, "registrations.json"),
    `${stringify({ format: 2, ...actionMetadata(entries), scopes: census, rows, defaults })}\n`,
    { flag: "wx" },
  );
}

function normalizeProcess({ entry, rows, scopes }: ProcessReceipt, report: Marker[]) {
  const markers = new Map<string, Marker[]>();
  for (const item of report) {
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

  const output: Row[] = [];
  const rowOccurrences = new Map<string, number>();
  const paths: Scope[][] = [];
  const reportedPaths: string[][] = [];
  const labels = scopes.map(({ title: rawTitle, marker, parent }) => {
    const reportedParent = parent === null ? [] : reportedPaths[parent];
    if (!reportedParent) fail(`missing recorded parent suite in ${entry}`);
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
    reportedPaths.push(reported ? [...reportedParent, title] : reportedParent);
    return title;
  });
  const ordered = scopes.map((scope, index) => ({ index, order: scope.order }))
    .sort((left, right) => left.order - right.order);
  const occurrences = new Map<string, number>();
  const scopeOrdinals: number[] = [];
  for (const { index } of ordered) {
    const key = stringify([scopes[index].parent, labels[index]]);
    const ordinal = (occurrences.get(key) ?? 0) + 1;
    occurrences.set(key, ordinal);
    scopeOrdinals[index] = ordinal;
  }
  for (const [index, { parent, site, caller }] of scopes.entries()) {
    const ancestry = parent === null ? [] : paths[parent];
    if (!ancestry) fail(`missing recorded parent suite in ${entry}`);
    paths.push([...ancestry, { title: labels[index], occurrence: scopeOrdinals[index], site, caller }]);
  }
  for (const { entry: owner, kind, name, scope, site, caller, operand, default: fallback, timeout, preload, table } of rows) {
    const suite = scope === null ? [] : paths[scope];
    if (owner !== entry || !suite) fail(`registration has an unobserved entry or suite in ${entry}`);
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
  }
  if (markers.size) fail("native JUnit report contains unclaimed registration markers");
  return { rows: output, scopes: ordered.map(({ index }) => paths[index]) };
}

function xmlTitle(title: string): string {
  // biome-ignore lint/suspicious/noControlCharactersInRegex: XML 1.0 discards these bytes.
  return title.replace(/[\x00-\x08\x0b\x0c\x0e-\x1f]/g, "");
}

if (import.meta.main) {
  try {
    if (process.argv[2] === "prepare") prepare(process.argv.slice(3));
    else if (process.argv[2] === "select") selectEntries(process.argv[3] === "discovery", process.argv[4] === "true");
    else if (process.argv[2] === "prepare-capture") prepareCapture();
    else if (process.argv[2] === "finish") finish(process.argv[3] === "serial");
    else fail("invalid recorder operation");
  } catch (error) {
    const message = String(error);
    console.error(message.includes("Bun registrations: UNKNOWN:") ? message : `Bun registrations: UNKNOWN: ${message}`);
    process.exitCode = 2;
  }
} else {
  installRecorder();
}
