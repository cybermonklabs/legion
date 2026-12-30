// cover-hook.ts, a browser-cover plant: copied into packages/dispatch/e2e by the
// browser-cover Job's pod and called from a line the pod appends to every spec, never committed.
// For each row it records the JavaScript and the style sheets every Chromium page executed, as
// covered character ranges of each script (V8 precise block coverage), and asks each Dispatch
// server of this worker's stack to write and clear its Go coverage counters, once before the row
// (bucket "pre", which holds the row's beforeAll, its reset and the gap since the last row) and
// once after it (bucket "row").
import { appendFileSync, existsSync, mkdirSync, readdirSync } from "node:fs";
import { request } from "node:http";
import { join, relative } from "node:path";
import { createRequire } from "node:module";
import type * as Core from "playwright-core";
import type { TestInfo } from "@playwright/test";

// The same CommonJS instance @playwright/test's `playwright` fixture requires (resolved from the
// `playwright` package, as its lib/index.js resolves it), so the patched prototypes are the ones
// its browser fixture launches through.
const fromTest = createRequire(createRequire(import.meta.url).resolve("@playwright/test/package.json"));
const core = createRequire(fromTest.resolve("playwright/package.json"))("playwright-core") as typeof Core;

type Page = Core.Page;
type Context = Core.BrowserContext;
type Range = { startOffset: number; endOffset: number; count: number };
type Entry = { url: string; source?: string; functions: { ranges: Range[] }[] };
type CssEntry = { url: string; ranges: unknown[] };

const out = process.env.BROWSERSELECT_OUT ?? "";
const goDir = process.env.BROWSERSELECT_COVER_DIR ?? "";
const worker = process.env.TEST_PARALLEL_INDEX ?? "x";
// Playwright runs from packages/dispatch (the shard suite's working directory); the package is ESM,
// which has no __dirname.
const packageRoot = process.cwd();

interface Tracked {
  collecting: Promise<void> | undefined;
}
interface State {
  pages: Map<Page, Tracked>;
  js: Map<string, number[]>;
  jsLength: Map<string, number>;
  css: Set<string>;
  errors: string[];
  current: string | undefined;
  patched: Set<object>;
}
const g = globalThis as unknown as { __browserSelect?: State };
const state: State = (g.__browserSelect ??= {
  pages: new Map(),
  js: new Map(),
  jsLength: new Map(),
  css: new Set(),
  errors: [],
  current: undefined,
  patched: new Set(),
});

/** Covered [start, end) pairs of one script, from V8's nested block ranges. */
function coveredRanges(functions: { ranges: Range[] }[]): number[] {
  const ranges: Range[] = [];
  for (const f of functions) for (const r of f.ranges) ranges.push(r);
  ranges.sort((a, b) => a.startOffset - b.startOffset || b.endOffset - a.endOffset);
  const result: number[] = [];
  const emit = (from: number, to: number, count: number) => {
    if (to <= from || count <= 0) return;
    const n = result.length;
    if (n && result[n - 1] === from) result[n - 1] = to;
    else result.push(from, to);
  };
  const stack: Range[] = [];
  let pos = 0;
  for (const r of ranges) {
    while (stack.length && stack[stack.length - 1].endOffset <= r.startOffset) {
      const top = stack.pop()!;
      emit(pos, top.endOffset, top.count);
      pos = top.endOffset;
    }
    if (stack.length) emit(pos, r.startOffset, stack[stack.length - 1].count);
    pos = r.startOffset;
    stack.push(r);
  }
  while (stack.length) {
    const top = stack.pop()!;
    emit(pos, top.endOffset, top.count);
    pos = top.endOffset;
  }
  return result;
}

function union(a: number[], b: number[]): number[] {
  const pairs: [number, number][] = [];
  for (let i = 0; i < a.length; i += 2) pairs.push([a[i], a[i + 1]]);
  for (let i = 0; i < b.length; i += 2) pairs.push([b[i], b[i + 1]]);
  pairs.sort((x, y) => x[0] - y[0]);
  const result: number[] = [];
  for (const [s, e] of pairs) {
    const n = result.length;
    if (n && s <= result[n - 1]) result[n - 1] = Math.max(result[n - 1], e);
    else result.push(s, e);
  }
  return result;
}

function record(entries: Entry[], css: CssEntry[]): void {
  for (const entry of entries) {
    if (!entry.url) continue;
    const covered = coveredRanges(entry.functions);
    if (!covered.length) continue;
    const had = state.js.get(entry.url);
    state.js.set(entry.url, had ? union(had, covered) : covered);
    if (entry.source !== undefined) state.jsLength.set(entry.url, entry.source.length);
  }
  for (const sheet of css) if (sheet.url && sheet.ranges.length) state.css.add(sheet.url);
}

async function start(page: Page, tracked: Tracked): Promise<void> {
  if (tracked.collecting || page.isClosed()) return;
  tracked.collecting = (async () => {
    try {
      await Promise.all([
        page.coverage.startJSCoverage({ resetOnNavigation: false, reportAnonymousScripts: false }),
        page.coverage.startCSSCoverage({ resetOnNavigation: false }),
      ]);
    } catch (error) {
      state.errors.push(`start: ${String(error).slice(0, 200)}`);
      throw error;
    }
  })();
  await tracked.collecting.catch(() => undefined);
}

async function drain(page: Page): Promise<void> {
  const tracked = state.pages.get(page);
  if (!tracked?.collecting) return;
  const started = tracked.collecting;
  tracked.collecting = undefined;
  try {
    await started;
  } catch {
    return;
  }
  if (page.isClosed()) return;
  try {
    const [js, css] = await Promise.all([
      page.coverage.stopJSCoverage(),
      page.coverage.stopCSSCoverage(),
    ]);
    record(js as Entry[], css as CssEntry[]);
  } catch (error) {
    state.errors.push(`stop: ${String(error).slice(0, 200)}`);
  }
}

function trackPage(page: Page, chromium: boolean): void {
  if (!chromium || state.pages.has(page)) return;
  const tracked: Tracked = { collecting: undefined };
  state.pages.set(page, tracked);
  page.once("close", () => state.pages.delete(page));
  void start(page, tracked);
  patchProto(page, "close", async (self, original, args) => {
    await drain(self);
    return original.apply(self, args);
  });
}

function trackContext(context: Context, chromium: boolean): void {
  if (!chromium) return;
  context.on("page", (page) => trackPage(page, true));
  for (const page of context.pages()) trackPage(page, true);
  patchProto(context, "close", async (self, original, args) => {
    await Promise.all(self.pages().map((page) => drain(page)));
    return original.apply(self, args);
  });
}

type Method = (...args: unknown[]) => unknown;
type Wrapper<T> = (self: T, original: Method, args: unknown[]) => unknown;
/** Replaces a method on an instance's prototype, once. playwright-core's entry exports no client
 *  class, so the prototype is reached from an instance; every later instance shares it. */
function patchProto<T extends object>(instance: T, method: string, wrapper: Wrapper<T>): void {
  const proto = Object.getPrototypeOf(instance) as Record<string, unknown> & {
    __browserSelectPatched?: Set<string>;
  };
  const marks = (proto.__browserSelectPatched ??= new Set<string>());
  if (marks.has(method)) return;
  marks.add(method);
  const original = proto[method] as Method;
  proto[method] = function (this: T, ...args: unknown[]) {
    return wrapper(this, original, args);
  };
}

function trackBrowser(browser: Core.Browser): void {
  const chromium = browser.browserType().name() === "chromium";
  for (const context of browser.contexts()) trackContext(context, chromium);
  patchProto(browser, "newContext", async (self, original, args) => {
    const context = (await original.apply(self, args)) as Context;
    trackContext(context, self.browserType().name() === "chromium");
    return context;
  });
}

for (const type of [core.chromium, core.firefox, core.webkit]) {
  for (const method of ["launch", "connect"]) {
    patchProto(type, method, async (self, original, args) => {
      const browser = (await original.apply(self, args)) as Core.Browser;
      trackBrowser(browser);
      return browser;
    });
  }
}

/** The sockets of the Dispatch servers this worker's rows reach: its stack's, named by port, and
 *  any a row of this worker started (`w<index>-<pid>`). */
function sockets(): string[] {
  if (!goDir) return [];
  const dir = join(goDir, "s");
  if (!existsSync(dir)) return [];
  let port = "";
  try {
    const stacks = JSON.parse(process.env.DISPATCH_E2E_STACKS ?? "[]") as Record<string, string>[];
    port = stacks[Number(process.env.TEST_PARALLEL_INDEX ?? "0")]?.DISPATCH_E2E_PORT ?? "";
  } catch {
    port = "";
  }
  if (!port) port = process.env.DISPATCH_E2E_PORT ?? "";
  const names = readdirSync(dir).filter(
    (name) => (port && name === `p${port}.sock`) || name.startsWith(`w${worker}-`)
  );
  return names.map((name) => join(dir, name));
}

function flushOne(socketPath: string, name: string): Promise<string> {
  const { promise, resolve } = Promise.withResolvers<string>();
  const req = request(
    { socketPath, path: `/flush?name=${encodeURIComponent(name)}`, method: "GET", timeout: 20_000 },
    (res) => {
      res.resume();
      res.on("end", () => resolve(res.statusCode === 200 ? "" : `status ${res.statusCode}`));
    }
  );
  req.on("timeout", () => req.destroy(new Error("timeout")));
  req.on("error", (error) => resolve(String(error).slice(0, 120)));
  req.end();
  return promise;
}

async function flushGo(name: string): Promise<{ flushed: number; failed: string[] }> {
  const failed: string[] = [];
  let flushed = 0;
  for (const socket of sockets()) {
    const error = await flushOne(socket, name);
    if (error) failed.push(`${socket}: ${error}`);
    else flushed += 1;
  }
  return { flushed, failed };
}

let sequence = 0;
let started = 0;
let pre: { flushed: number; failed: string[] } = { flushed: 0, failed: [] };

type Hook = (fixtures: Record<string, never>, info: TestInfo) => Promise<void>;

export function installCover(test: {
  beforeEach: (fn: Hook) => void;
  afterEach: (fn: Hook) => void;
}): void {
  if (!out) return;
  test.beforeEach(async ({}, info) => {
    sequence += 1;
    state.current = `${info.testId}~${info.retry}`;
    started = Date.now();
    pre = await flushGo(`pre~${state.current}`);
    await Promise.all(
      [...state.pages].filter(([page]) => !page.isClosed()).map(([page, tracked]) => start(page, tracked))
    );
  });
  test.afterEach(async ({}, info) => {
    const key = state.current ?? `${info.testId}~${info.retry}`;
    await Promise.all([...state.pages.keys()].map((page) => drain(page)));
    const ended = Date.now();
    const row = await flushGo(`row~${key}`);
    mkdirSync(out, { recursive: true });
    const line = {
      key,
      id: info.testId,
      retry: info.retry,
      file: relative(packageRoot, info.file),
      project: info.project.name,
      title: info.titlePath.slice(1).join(" > "),
      status: info.status,
      worker,
      pid: process.pid,
      sequence,
      started,
      ended,
      js: Object.fromEntries(state.js),
      jsLength: Object.fromEntries(state.jsLength),
      css: [...state.css],
      go: { pre, row },
      errors: state.errors.splice(0),
    };
    appendFileSync(join(out, `js-${worker}-${process.pid}.jsonl`), JSON.stringify(line) + "\n");
    state.js.clear();
    state.jsLength.clear();
    state.css.clear();
    state.current = undefined;
  });
}
