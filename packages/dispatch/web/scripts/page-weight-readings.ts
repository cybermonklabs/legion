/**
 * The logic of `page-weight.ts` (`bun run measure:page-weight`), which measures what each route
 * of a `--manifest` build makes a browser download and the JSON each view receives on its first
 * load. This module holds what needs no browser: the bytes of a chunk by module, the build's
 * layout, the targets with their placeholders filled, the server's answer to each request, a
 * load's reading, and the comparison of two runs. It imports no Playwright.
 */
import { existsSync, readFileSync, statSync } from "node:fs";
import { basename, extname, join, sep } from "node:path";
import { brotliCompressSync } from "node:zlib";
import { z } from "zod";
import type { RouteEntry } from "../src/route-data";
import { mapSources, readManifest, repoPath, routeClosures, routePageChunks } from "./route-chunks";

/** The module the bytes no source map names are counted under: the bundler's helpers and glue. */
export const UNMAPPED = "[no source: bundler helpers and glue]";
/** The module a chunk with no source map is counted under, whole. */
export const NO_MAP = "[no source map]";

// ---------------------------------------------------------------------------------------------
// Source maps: the bytes of a chunk by the module each byte comes from.

const B64_INDEX = new Int8Array(128).fill(-1);
for (const [i, ch] of [
  ..."ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/",
].entries()) {
  B64_INDEX[ch.charCodeAt(0)] = i;
}

/** Each generated line's segments of a source map's `mappings`, as [column, source index], the
 *  index -1 for a segment that names no source. */
export function decodeLines(mappings: string): Array<Array<[number, number]>> {
  const lines: Array<Array<[number, number]>> = [];
  let segments: Array<[number, number]> = [];
  let column = 0;
  let source = 0;
  const fields: number[] = [];
  const flush = () => {
    if (fields.length === 0) return;
    column += fields[0];
    if (fields.length >= 4) source += fields[1];
    segments.push([column, fields.length >= 4 ? source : -1]);
    fields.length = 0;
  };
  let i = 0;
  while (i < mappings.length) {
    const ch = mappings.charCodeAt(i);
    if (ch === 59 /* ; */) {
      flush();
      lines.push(segments);
      segments = [];
      column = 0;
      i++;
    } else if (ch === 44 /* , */) {
      flush();
      i++;
    } else {
      let value = 0;
      let scale = 1;
      let digit: number;
      do {
        digit = B64_INDEX[mappings.charCodeAt(i++)] ?? -1;
        if (digit < 0) throw new Error(`mappings: no base-64 digit at ${i - 1}`);
        value += (digit & 31) * scale;
        scale *= 32;
      } while (digit & 32);
      const half = Math.floor(value / 2);
      fields.push(value % 2 === 1 ? -half : half);
    }
  }
  flush();
  lines.push(segments);
  return lines;
}

/** A source path as a reading names it: `npm:<path in its package>` for a dependency, the path
 *  below `packages/dispatch/` for the app, and the path below the repository otherwise. */
export function moduleName(source: string): string {
  const path = repoPath(source);
  const at = path.lastIndexOf("/node_modules/");
  if (at >= 0) return `npm:${path.slice(at + "/node_modules/".length)}`;
  if (path.startsWith("packages/dispatch/")) return path.slice("packages/dispatch/".length);
  return path;
}

/** The package or app folder a module belongs to: `npm:<package>`, `web/src/features/<feature>`,
 *  `web/src/<folder>` or `packages/<package>`. */
export function packageOf(name: string): string {
  if (name.startsWith("npm:")) {
    const parts = name.slice(4).split("/");
    return `npm:${parts[0].startsWith("@") ? `${parts[0]}/${parts[1]}` : parts[0]}`;
  }
  const parts = name.split("/");
  if (parts[0] === "web" && parts[1] === "src") {
    return parts.slice(0, parts[2] === "features" ? 4 : 3).join("/");
  }
  if (parts[0] === "packages") return parts.slice(0, 2).join("/");
  return parts[0];
}

/** The raw bytes of `file` (below `outDir`) by module, by its map at `source-maps/<file>.map`:
 *  each span of a generated line belongs to the module its segment names, a span before a line's
 *  first segment and each line break to `UNMAPPED`, and a file with no map wholly to `NO_MAP`.
 *  The bytes sum to the file's size; anything else is an error. */
export function moduleBytes(outDir: string, file: string): Map<string, number> {
  const code = readFileSync(join(outDir, file), "utf8");
  const bytes = new Map<string, number>();
  const add = (name: string, n: number) => {
    if (n > 0) bytes.set(name, (bytes.get(name) ?? 0) + n);
  };
  const mapPath = join(outDir, "source-maps", `${basename(file)}.map`);
  if (!existsSync(mapPath)) {
    add(NO_MAP, Buffer.byteLength(code));
  } else {
    const { mappings } = JSON.parse(readFileSync(mapPath, "utf8")) as { mappings: string };
    const sources = mapSources(outDir, file).map(moduleName);
    const decoded = decodeLines(mappings);
    const lines = code.split("\n");
    lines.forEach((line, n) => {
      let start = 0;
      let owner = UNMAPPED;
      for (const [column, source] of decoded[n] ?? []) {
        if (column > start) {
          add(owner, Buffer.byteLength(line.slice(start, column)));
          start = column;
        }
        owner = source >= 0 ? (sources[source] ?? UNMAPPED) : UNMAPPED;
      }
      add(owner, Buffer.byteLength(line.slice(start)));
      if (n < lines.length - 1) add(UNMAPPED, 1);
    });
  }
  const total = [...bytes.values()].reduce((sum, n) => sum + n, 0);
  const size = statSync(join(outDir, file)).size;
  if (total !== size)
    throw new Error(`${file}: its modules sum to ${total} bytes, the file to ${size}`);
  return bytes;
}

/** `bytes`' `n` largest entries, largest first. */
export function largest(bytes: ReadonlyMap<string, number>, n: number): Array<[string, number]> {
  return [...bytes].sort((a, b) => b[1] - a[1]).slice(0, n);
}

/** `from` added into `into`, each key through `key`. */
export function addInto(
  into: Map<string, number>,
  from: ReadonlyMap<string, number>,
  key: (name: string) => string = (name) => name
): void {
  for (const [name, n] of from) into.set(key(name), (into.get(key(name)) ?? 0) + n);
}

// ---------------------------------------------------------------------------------------------
// The build's layout: the entry, and each route's own files, as `bundle-budget.ts` counts them.

export interface Layout {
  /** The files of the HTML entry chunk's static closure. */
  readonly entry: ReadonlySet<string>;
  /** Each route's page chunk and its static closure beyond the entry, by route id. */
  readonly routes: ReadonlyMap<string, ReadonlySet<string>>;
}

export function readLayout(outDir: string, routes: readonly RouteEntry[]): Layout {
  const manifest = readManifest(outDir);
  const fileOf = (key: string) => {
    const chunk = manifest.get(key);
    if (chunk === undefined) throw new Error(`the manifest holds no ${key}`);
    return chunk.file;
  };
  const { staticKeys, pages } = routePageChunks(manifest, routes, (key) =>
    mapSources(outDir, fileOf(key)).map(repoPath)
  );
  if (staticKeys.length === 0) throw new Error("UNKNOWN: the manifest names no HTML entry chunk");
  const closures = routeClosures(manifest, staticKeys, pages);
  return {
    entry: new Set(staticKeys.map(fileOf)),
    routes: new Map([...closures].map(([id, keys]) => [id, new Set(keys.map(fileOf))])),
  };
}

/** A chunk's name without its content hash (`Margin-BYujw68y.js` is `Margin`), which two builds
 *  share where the chunk's content differs. */
export function chunkStem(file: string): string {
  return basename(file).replace(/-[A-Za-z0-9_-]{8}\.js$/, "");
}

// ---------------------------------------------------------------------------------------------
// Targets: the URL of each load, with its placeholders filled.

/** One load of `browse`: its id, the route of `ROUTES` whose files are its own, and its path,
 *  which may hold placeholders. */
export interface Target {
  readonly id: string;
  readonly route: string;
  readonly path: string;
}

/** The placeholders a target's path may hold, each filled from the option of its name. */
export const PLACEHOLDERS = [
  "issue",
  "project",
  "login",
  "session",
  "broadcast",
  "machine",
  "priority",
  "document",
] as const;

export type Placeholder = (typeof PLACEHOLDERS)[number];

/** `targets` with each placeholder of their paths filled from `values`, URL-encoded; a target
 *  whose path names a placeholder `values` holds none for keeps its path and says which. */
export function fillTargets(
  targets: readonly Target[],
  values: Partial<Record<Placeholder, string>>
): Array<Target & { readonly missing: readonly string[] }> {
  return targets.map((target) => {
    const missing: string[] = [];
    const path = target.path.replace(/\{([a-z]+)\}/g, (whole, name: string) => {
      const value = (values as Record<string, string | undefined>)[name];
      if (value === undefined || value === "") {
        missing.push(name);
        return whole;
      }
      return encodeURIComponent(value);
    });
    return { ...target, path, missing };
  });
}

// ---------------------------------------------------------------------------------------------
// The server: what it answers each request of a load, and what it counts.

/** One answer the server sent, or one request it refused. */
export interface Sent {
  readonly kind:
    | "js"
    | "css"
    | "api"
    | "auth"
    | "html"
    | "font"
    | "image"
    | "other"
    | "refused"
    | "ws";
  readonly path: string;
  readonly status: number;
  readonly bytes: number;
}

const CONTENT_TYPES: Readonly<Record<string, string>> = {
  ".css": "text/css",
  ".html": "text/html",
  ".ico": "image/x-icon",
  ".js": "text/javascript",
  ".json": "application/json",
  ".png": "image/png",
  ".svg": "image/svg+xml",
  ".txt": "text/plain",
  ".webmanifest": "application/manifest+json",
  ".woff2": "font/woff2",
};

function kindOfFile(path: string): Sent["kind"] {
  const ext = extname(path);
  if (ext === ".js") return "js";
  if (ext === ".css") return "css";
  if (ext === ".woff2" || ext === ".woff") return "font";
  if ([".png", ".svg", ".ico", ".jpg", ".webp"].includes(ext)) return "image";
  if (ext === ".html") return "html";
  return "other";
}

/** Sends a read to Dispatch: the path with its query, and the request's headers to send on. */
export type Forward = (pathAndQuery: string, headers: Record<string, string>) => Promise<Response>;

/** The name of the cookie that carries a run's key to its server. */
export const KEY_COOKIE = "page-weight-key";

/**
 * The server's answer to `request`, recorded with `record`: the build's files from `outDir`, and
 * `index.html` for any other path that is no file; `/auth/whoami` as a person signed in as `login`;
 * each `GET /api/...` through `forward`, with its `accept` and `dispatch-*` headers; nothing on
 * `/ws/` or any other `/auth/` path; and a 405 for any method but GET and HEAD, which it sends
 * nowhere, so a run writes nothing.
 *
 * It answers only its own browser, since `forward` reads Dispatch as this session: a request for
 * any host but `host` (a page whose name a DNS rebinding points at 127.0.0.1) and an `/api/` read
 * whose `page-weight-key` cookie is not the run's `key` (any other process on the host) get 403,
 * and are neither recorded nor sent.
 */
export async function answer(
  request: Request,
  {
    outDir,
    login,
    forward,
    host,
    key,
  }: { outDir: string; login: string; forward: Forward | undefined; host: string; key: string },
  record: (sent: Sent) => void
): Promise<Response> {
  const url = new URL(request.url);
  const path = url.pathname;
  const cookies = (request.headers.get("cookie") ?? "").split(";").map((part) => part.trim());
  if (
    url.host !== host ||
    (path.startsWith("/api/") && !cookies.includes(`${KEY_COOKIE}=${key}`))
  ) {
    return new Response("page-weight: not this run's browser", { status: 403 });
  }
  if (request.method !== "GET" && request.method !== "HEAD") {
    record({ kind: "refused", path: `${request.method} ${path}`, status: 405, bytes: 0 });
    return new Response("page-weight: a read-only run sends no write", { status: 405 });
  }
  if (path === "/auth/whoami") {
    const body = Buffer.from(JSON.stringify({ event_head: "0", kind: "user", login, origins: [] }));
    record({ kind: "auth", path, status: 200, bytes: body.length });
    return new Response(body, { headers: { "content-type": "application/json" } });
  }
  if (path.startsWith("/api/")) {
    if (forward === undefined) {
      record({ kind: "api", path: path + url.search, status: 502, bytes: 0 });
      return new Response("page-weight: no DISPATCH_PROXY_SOCKET to read through", { status: 502 });
    }
    const headers: Record<string, string> = {};
    request.headers.forEach((value, name) => {
      if (name === "accept" || name.startsWith("dispatch-")) headers[name] = value;
    });
    const answered = await forward(path + url.search, headers);
    const body = new Uint8Array(await answered.arrayBuffer());
    record({ kind: "api", path: path + url.search, status: answered.status, bytes: body.length });
    const kept: Record<string, string> = {};
    for (const name of ["content-type", "etag"]) {
      const value = answered.headers.get(name);
      if (value !== null) kept[name] = value;
    }
    return new Response(body, { headers: kept, status: answered.status });
  }
  if (path.startsWith("/ws/") || path.startsWith("/auth/")) {
    record({ kind: path.startsWith("/ws/") ? "ws" : "auth", path, status: 404, bytes: 0 });
    return new Response("page-weight: not served in a read-only run", { status: 404 });
  }
  const file = join(outDir, decodeURIComponent(path));
  if (
    extname(path) !== "" &&
    file.startsWith(outDir + sep) &&
    existsSync(file) &&
    statSync(file).isFile()
  ) {
    const body = readFileSync(file);
    record({ kind: kindOfFile(path), path: path.slice(1), status: 200, bytes: body.length });
    return new Response(body, {
      headers: { "content-type": CONTENT_TYPES[extname(path)] ?? "application/octet-stream" },
    });
  }
  const index = readFileSync(join(outDir, "index.html"));
  record({ kind: "html", path, status: 200, bytes: index.length });
  return new Response(index, { headers: { "content-type": "text/html" } });
}

// ---------------------------------------------------------------------------------------------
// A load's reading.

/** What one load of a target received. */
export interface PageWeightReading {
  readonly target: Target;
  /** Why the load did not run, where it did not: a placeholder with no value. */
  readonly unknown?: string;
  /** How the load ended: settled, how long it took, the navigation's error, and the headings of
   *  the error boundary and the errors the page threw (`broken`). */
  readonly load: {
    readonly settled: boolean;
    readonly ms: number;
    readonly error: string;
    readonly broken: readonly string[];
  };
  readonly js: {
    /** Null where the load fetched no JavaScript: UNKNOWN. */
    readonly total: number | null;
    readonly entry: number;
    readonly route: number;
    readonly other: number;
    readonly brotli: number;
    readonly files: ReadonlyArray<{ readonly file: string; readonly bytes: number }>;
    /** Every module of every file the load fetched, with its bytes. */
    readonly modules: Readonly<Record<string, number>>;
    readonly topModules: ReadonlyArray<[string, number]>;
    readonly topPackages: ReadonlyArray<[string, number]>;
  };
  readonly json: {
    /** Null where the load received no 2xx `/api/` answer: UNKNOWN. */
    readonly bytes: number | null;
    readonly reads: readonly Sent[];
  };
  readonly css: number;
  readonly refused: readonly string[];
}

/** A target that did not load, and why. */
export function unknownReading(target: Target, why: string): PageWeightReading {
  return {
    css: 0,
    js: {
      brotli: 0,
      entry: 0,
      files: [],
      modules: {},
      other: 0,
      route: 0,
      topModules: [],
      topPackages: [],
      total: null,
    },
    json: { bytes: null, reads: [] },
    load: { broken: [], error: why, ms: 0, settled: false },
    refused: [],
    target,
    unknown: why,
  };
}

/** What a load of `target` received, from what the server sent it (`sent`): its JavaScript split
 *  into the entry, the route's own files and the rest, with its modules by `modulesOf`; its JSON,
 *  every `/api/` and `/auth/` answer counted each time it came. */
export function readingOf(
  target: Target,
  sent: readonly Sent[],
  layout: Layout,
  modulesOf: (file: string) => ReadonlyMap<string, number>,
  brotliOf: (file: string) => number,
  load: PageWeightReading["load"]
): PageWeightReading {
  const own = layout.routes.get(target.route) ?? new Set<string>();
  const js = sent.filter((s) => s.kind === "js");
  const sum = (test: (file: string) => boolean) =>
    js.filter((s) => test(s.path)).reduce((total, s) => total + s.bytes, 0);
  const modules = new Map<string, number>();
  for (const s of js) addInto(modules, modulesOf(s.path));
  const packages = new Map<string, number>();
  addInto(packages, modules, packageOf);
  const reads = sent.filter((s) => s.kind === "api" || s.kind === "auth");
  const answered = reads.some((s) => s.kind === "api" && s.status >= 200 && s.status < 300);
  return {
    css: sent.filter((s) => s.kind === "css").reduce((total, s) => total + s.bytes, 0),
    js: {
      brotli: js.reduce((total, s) => total + brotliOf(s.path), 0),
      entry: sum((file) => layout.entry.has(file)),
      files: js.map((s) => ({ bytes: s.bytes, file: s.path })),
      modules: Object.fromEntries(modules),
      other: sum((file) => !layout.entry.has(file) && !own.has(file)),
      route: sum((file) => own.has(file)),
      topModules: largest(modules, 15),
      topPackages: largest(packages, 15),
      total: js.length === 0 ? null : sum(() => true),
    },
    json: { bytes: answered ? reads.reduce((total, s) => total + s.bytes, 0) : null, reads },
    load,
    refused: sent.filter((s) => s.kind === "refused").map((s) => s.path),
    target,
  };
}

/** The brotli bytes of `file`: the build's own `.br` copy where it wrote one. */
export function brotliBytes(outDir: string, file: string): number {
  const copy = join(outDir, `${file}.br`);
  return existsSync(copy)
    ? statSync(copy).size
    : brotliCompressSync(readFileSync(join(outDir, file))).length;
}

/** A count as the tables print it, or UNKNOWN. */
export function shown(n: number | null): string {
  return n === null ? "UNKNOWN" : n.toLocaleString("en-US");
}

// ---------------------------------------------------------------------------------------------
// Compare: two runs, target by target.

/** A regular expression's source, refused where `RegExp` refuses it. */
const pattern = z
  .string()
  .min(1)
  .refine((source) => {
    try {
      new RegExp(source);
      return true;
    } catch {
      return false;
    }
  }, "is no regular expression");

/** A range a change must fall in: at least one finite bound, either end open. */
const range = z
  .strictObject({ max: z.number().optional(), min: z.number().optional() })
  .refine(({ min, max }) => min !== undefined || max !== undefined, "names no bound");

/** One expectation of `compareReadings`, over each target it names. Each check it holds must
 *  hold: the change of the target's JavaScript or JSON bytes from the base run to the head run
 *  falls in its range; no file of the head run, by its name with its hash
 *  (`Margin-BYujw68y.js`), no module and no read path matches the regular expression; the head
 *  run's reads whose path matches hold at most `max` bytes together. A key that names no check,
 *  a check of the wrong shape, and an expectation with no check are refused: each would pass on
 *  any run. */
const expectationSchema = z
  .strictObject({
    absent_files: pattern.optional(),
    absent_modules: pattern.optional(),
    absent_reads: pattern.optional(),
    js_delta: range.optional(),
    json_delta: range.optional(),
    read_bytes_max: z.strictObject({ max: z.number(), path: pattern }).optional(),
    targets: z.array(z.string().min(1)).min(1),
  })
  .refine((entry) => Object.keys(entry).some((key) => key !== "targets"), "holds no check");

export type DeltaRange = z.infer<typeof range>;
export type PageWeightExpectation = z.infer<typeof expectationSchema>;

/** `value`, a parsed expectation file, as expectations; or what is wrong with it. A file with no
 *  expectation is refused too, since it checks nothing. */
export function parseExpectations(
  value: unknown
): { readonly expectations: PageWeightExpectation[] } | { readonly error: string } {
  const parsed = z
    .array(expectationSchema)
    .min(1, "the expectation file holds no expectation")
    .safeParse(value);
  return parsed.success ? { expectations: parsed.data } : { error: z.prettifyError(parsed.error) };
}

/** One target of both runs: its bytes before and after, what came and went, and its verdict. */
export interface PageWeightTargetComparison {
  readonly id: string;
  readonly js: { readonly base: number | null; readonly head: number | null };
  readonly json: { readonly base: number | null; readonly head: number | null };
  /** The files (by name without hash) one run fetched and the other did not, with bytes; and
   *  those both fetched a different number of times, as a reload does, with the head's bytes. */
  readonly files: {
    readonly added: readonly Came[];
    readonly dropped: readonly Came[];
    readonly recounted: ReadonlyArray<{ readonly base: Came; readonly head: Came }>;
  };
  /** The read paths, query kept, one run made and the other did not, with count and bytes. */
  readonly reads: { readonly added: readonly Came[]; readonly dropped: readonly Came[] };
  readonly verdict: "PASS" | "FAIL" | "UNKNOWN";
  /** Each expectation on this target that failed, or could not be read. */
  readonly findings: readonly string[];
}

export interface PageWeightComparison {
  readonly targets: readonly PageWeightTargetComparison[];
  /** 0 every expectation holds; 1 one fails; 2 a target reloaded in one run (it fetched a file
   *  more times there), or an expectation names a target missing or UNKNOWN in a run. */
  readonly code: 0 | 1 | 2;
}

/** Why a reading cannot be judged: missing, not loaded, one that read nothing, or a load that
 *  broke (its navigation failed, its page showed the error boundary or threw), which downloads and
 *  reads less than the page does. */
function unreadable(reading: PageWeightReading | undefined, run: "base" | "head"): string | null {
  if (reading === undefined) return `missing from the ${run} run`;
  if (reading.unknown !== undefined) return `UNKNOWN in the ${run} run: ${reading.unknown}`;
  if (reading.load.error !== "") return `the ${run} run's load failed: ${reading.load.error}`;
  if (reading.load.broken.length > 0) {
    return `the ${run} run's page broke: ${reading.load.broken.join("; ")}`;
  }
  if (reading.js.total === null) return `fetched no JavaScript in the ${run} run`;
  if (reading.json.bytes === null) return `received no 2xx /api/ answer in the ${run} run`;
  return null;
}

/** A read the head run was refused (not 2xx) on a route the base run read with a 2xx answer, by
 *  path with its query dropped, since a change may add a query to a read: the head's page lost
 *  data the base's had, so its smaller JSON says nothing of the change. A refusal the base run had
 *  too, the same read with the same status, does not count: production refused it on both sides. */
function refusedInHead(base: PageWeightReading, head: PageWeightReading): string | null {
  const route = (path: string) => path.split("?")[0];
  const answered = new Set(
    base.json.reads
      .filter((read) => read.status >= 200 && read.status < 300)
      .map((read) => route(read.path))
  );
  const refusedInBase = new Set(base.json.reads.map((read) => `${read.status} ${read.path}`));
  const refused = head.json.reads.find(
    (read) =>
      (read.status < 200 || read.status >= 300) &&
      answered.has(route(read.path)) &&
      !refusedInBase.has(`${read.status} ${read.path}`)
  );
  return refused === undefined
    ? null
    : `the head run was refused a read the base run answered: ${refused.status} ${refused.path}`;
}

/** A file or a read path that one run has and the other lacks: how often it came, and its bytes. */
export interface Came {
  readonly name: string;
  readonly count: number;
  readonly bytes: number;
}

/** Each of `from` that `other` lacks, largest first. */
function onlyIn(from: ReadonlyMap<string, Came>, other: ReadonlyMap<string, Came>): Came[] {
  return [...from.values()]
    .filter(({ name }) => !other.has(name))
    .sort((a, b) => b.bytes - a.bytes);
}

/** `items` by `name`, each with its count and summed bytes. */
function tally(items: Iterable<{ name: string; bytes: number }>): Map<string, Came> {
  const out = new Map<string, Came>();
  for (const { bytes, name } of items) {
    const seen = out.get(name);
    out.set(name, { bytes: (seen?.bytes ?? 0) + bytes, count: (seen?.count ?? 0) + 1, name });
  }
  return out;
}

function filesOf(reading: PageWeightReading | undefined): Map<string, Came> {
  return tally(
    (reading?.js.files ?? []).map(({ bytes, file }) => ({ bytes, name: chunkStem(file) }))
  );
}

function readsOf(reading: PageWeightReading | undefined): Map<string, Came> {
  return tally((reading?.json.reads ?? []).map(({ bytes, path }) => ({ bytes, name: path })));
}

/** Each check of `expectation` that fails on the head run's `head` against `base`. */
function failuresOf(
  expectation: PageWeightExpectation,
  base: PageWeightReading,
  head: PageWeightReading
): string[] {
  const failures: string[] = [];
  const range = (what: string, value: number, { min, max }: DeltaRange) => {
    if ((min !== undefined && value < min) || (max !== undefined && value > max)) {
      failures.push(`${what} ${value} is outside ${min ?? "-∞"}..${max ?? "+∞"}`);
    }
  };
  const absent = (what: string, pattern: string, names: readonly string[]) => {
    const hit = names.filter((name) => new RegExp(pattern).test(name));
    if (hit.length > 0) failures.push(`${what}: the head run's ${hit.join(", ")} match ${pattern}`);
  };
  if (expectation.js_delta !== undefined) {
    range("js_delta", (head.js.total ?? 0) - (base.js.total ?? 0), expectation.js_delta);
  }
  if (expectation.json_delta !== undefined) {
    range("json_delta", (head.json.bytes ?? 0) - (base.json.bytes ?? 0), expectation.json_delta);
  }
  if (expectation.absent_files !== undefined) {
    const files = head.js.files.map(({ file }) => basename(file));
    absent("absent_files", expectation.absent_files, files);
  }
  if (expectation.absent_modules !== undefined) {
    absent("absent_modules", expectation.absent_modules, Object.keys(head.js.modules));
  }
  if (expectation.absent_reads !== undefined) {
    const reads = head.json.reads.map((read) => read.path);
    absent("absent_reads", expectation.absent_reads, reads);
  }
  if (expectation.read_bytes_max !== undefined) {
    const { max, path } = expectation.read_bytes_max;
    const bytes = head.json.reads
      .filter((read) => new RegExp(path).test(read.path))
      .reduce((total, read) => total + read.bytes, 0);
    if (bytes > max)
      failures.push(`read_bytes_max: the head run's reads of ${path} hold ${bytes}, over ${max}`);
  }
  return failures;
}

/** Each target of `base` and `head`, by id, with its change and the verdict of `expectations`. */
export function compareReadings(
  base: readonly PageWeightReading[],
  head: readonly PageWeightReading[],
  expectations: readonly PageWeightExpectation[]
): PageWeightComparison {
  const byId = (readings: readonly PageWeightReading[]) =>
    new Map(readings.map((reading) => [reading.target.id, reading]));
  const baseOf = byId(base);
  const headOf = byId(head);
  const named = expectations.flatMap((expectation) => expectation.targets);
  const ids = [...new Set([...baseOf.keys(), ...headOf.keys(), ...named])];
  let code: 0 | 1 | 2 = 0;
  const targets = ids.map((id): PageWeightTargetComparison => {
    const before = baseOf.get(id);
    const after = headOf.get(id);
    const filesBefore = filesOf(before);
    const filesAfter = filesOf(after);
    const files = {
      added: onlyIn(filesAfter, filesBefore),
      dropped: onlyIn(filesBefore, filesAfter),
      recounted: [...filesAfter.values()].flatMap((head) => {
        const base = filesBefore.get(head.name);
        return base !== undefined && base.count !== head.count ? [{ base, head }] : [];
      }),
    };
    // A run that fetched a file more times than the other reloaded: its bytes say nothing of the
    // change until both sides are browsed again to a pair that fetched each file alike.
    const why =
      unreadable(before, "base") ??
      unreadable(after, "head") ??
      (before !== undefined && after !== undefined ? refusedInHead(before, after) : null) ??
      (files.recounted.length > 0
        ? `one run fetched ${files.recounted.length} files a different number of times (a reload): browse it again on both sides`
        : null);
    const findings: string[] = [];
    if (
      why !== null &&
      (files.recounted.length > 0 || expectations.some((each) => each.targets.includes(id)))
    ) {
      findings.push(`UNKNOWN ${id}: ${why}`);
      code = 2;
    }
    for (const expectation of expectations.filter((each) => each.targets.includes(id))) {
      if (why !== null || before === undefined || after === undefined) break;
      for (const failure of failuresOf(expectation, before, after)) {
        findings.push(`FAIL ${id}: ${failure}`);
        if (code === 0) code = 1;
      }
    }
    const reads = {
      added: onlyIn(readsOf(after), readsOf(before)),
      dropped: onlyIn(readsOf(before), readsOf(after)),
    };
    return {
      files,
      findings,
      id,
      js: { base: before?.js.total ?? null, head: after?.js.total ?? null },
      json: { base: before?.json.bytes ?? null, head: after?.json.bytes ?? null },
      reads,
      verdict: why !== null ? "UNKNOWN" : findings.length > 0 ? "FAIL" : "PASS",
    };
  });
  return { code, targets };
}

/** A change as `formatComparison` prints it. */
function change(base: number | null, head: number | null): string {
  if (base === null || head === null) return "UNKNOWN";
  const n = head - base;
  return `${n > 0 ? "+" : ""}${n}`;
}

/** `comparison` as lines: one `page-weight target=…` line for each target, the files and reads
 *  that only one run has under it, and each finding. */
export function formatComparison(comparison: PageWeightComparison): string[] {
  const lines: string[] = [];
  for (const target of comparison.targets) {
    const count = (n: number | null) => (n === null ? "UNKNOWN" : String(n));
    lines.push(
      `page-weight target=${target.id} js=${count(target.js.base)}->${count(target.js.head)} (${change(target.js.base, target.js.head)}) json=${count(target.json.base)}->${count(target.json.head)} (${change(target.json.base, target.json.head)}) verdict=${target.verdict}`
    );
    for (const file of target.files.added)
      lines.push(`  file only in head: ${file.name} ${file.bytes}`);
    for (const file of target.files.dropped)
      lines.push(`  file only in base: ${file.name} ${file.bytes}`);
    for (const { base, head } of target.files.recounted)
      lines.push(
        `  file fetched ${base.count}x in base, ${head.count}x in head: ${head.name} ${head.bytes}`
      );
    for (const read of target.reads.added)
      lines.push(`  read only in head: ${read.name} x${read.count} ${read.bytes}`);
    for (const read of target.reads.dropped)
      lines.push(`  read only in base: ${read.name} x${read.count} ${read.bytes}`);
    for (const finding of target.findings) lines.push(`  ${finding}`);
  }
  return lines;
}
