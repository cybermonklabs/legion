import { existsSync, readFileSync, statSync } from "node:fs";
import { basename, extname, join, sep } from "node:path";
import { brotliCompressSync } from "node:zlib";
import { z } from "zod";
import type { RouteEntry } from "../src/route-data";
import { mapSources, readManifest, repoPath, routeClosures, routePageChunks } from "./route-chunks";

export const UNMAPPED = "[no source: bundler helpers and glue]";
export const NO_MAP = "[no source map]";

const B64_INDEX = new Int8Array(128).fill(-1);
for (const [i, ch] of [
  ..."ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/",
].entries()) {
  B64_INDEX[ch.charCodeAt(0)] = i;
}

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
    if (ch === 59) {
      flush();
      lines.push(segments);
      segments = [];
      column = 0;
      i++;
    } else if (ch === 44) {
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

export function moduleName(source: string): string {
  const path = repoPath(source);
  const at = path.lastIndexOf("/node_modules/");
  if (at >= 0) return `npm:${path.slice(at + "/node_modules/".length)}`;
  if (path.startsWith("packages/dispatch/")) return path.slice("packages/dispatch/".length);
  return path;
}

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

export function largest(bytes: ReadonlyMap<string, number>, n: number): Array<[string, number]> {
  return [...bytes].sort((a, b) => b[1] - a[1]).slice(0, n);
}

export function addInto(
  into: Map<string, number>,
  from: ReadonlyMap<string, number>,
  key: (name: string) => string = (name) => name
): void {
  for (const [name, n] of from) into.set(key(name), (into.get(key(name)) ?? 0) + n);
}

export interface Layout {
  readonly entry: ReadonlySet<string>;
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

export function chunkStem(file: string): string {
  return basename(file).replace(/-[A-Za-z0-9_-]{8}\.js$/, "");
}

export interface Target {
  readonly id: string;
  readonly route: string;
  readonly path: string;
}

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

export type Forward = (pathAndQuery: string, headers: Record<string, string>) => Promise<Response>;

export const KEY_COOKIE = "page-weight-key";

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

export interface PageWeightReading {
  readonly target: Target;
  readonly unknown?: string;
  readonly load: {
    readonly settled: boolean;
    readonly ms: number;
    readonly error: string;
    readonly broken: readonly string[];
  };
  readonly js: {
    readonly total: number | null;
    readonly entry: number;
    readonly route: number;
    readonly other: number;
    readonly brotli: number;
    readonly files: ReadonlyArray<{ readonly file: string; readonly bytes: number }>;
    readonly modules: Readonly<Record<string, number>>;
    readonly topModules: ReadonlyArray<[string, number]>;
    readonly topPackages: ReadonlyArray<[string, number]>;
  };
  readonly json: {
    readonly bytes: number | null;
    readonly reads: readonly Sent[];
  };
  readonly css: number;
  readonly refused: readonly string[];
}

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

export function brotliBytes(outDir: string, file: string): number {
  const copy = join(outDir, `${file}.br`);
  return existsSync(copy)
    ? statSync(copy).size
    : brotliCompressSync(readFileSync(join(outDir, file))).length;
}

export function shown(n: number | null): string {
  return n === null ? "UNKNOWN" : n.toLocaleString("en-US");
}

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

const range = z
  .strictObject({ max: z.number().optional(), min: z.number().optional() })
  .refine(({ min, max }) => min !== undefined || max !== undefined, "names no bound");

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

export function parseExpectations(
  value: unknown
): { readonly expectations: PageWeightExpectation[] } | { readonly error: string } {
  const parsed = z
    .array(expectationSchema)
    .min(1, "the expectation file holds no expectation")
    .safeParse(value);
  return parsed.success ? { expectations: parsed.data } : { error: z.prettifyError(parsed.error) };
}

export interface PageWeightTargetComparison {
  readonly id: string;
  readonly js: { readonly base: number | null; readonly head: number | null };
  readonly json: { readonly base: number | null; readonly head: number | null };
  readonly files: {
    readonly added: readonly Came[];
    readonly dropped: readonly Came[];
    readonly recounted: ReadonlyArray<{ readonly base: Came; readonly head: Came }>;
  };
  readonly reads: { readonly added: readonly Came[]; readonly dropped: readonly Came[] };
  readonly verdict: "PASS" | "FAIL" | "UNKNOWN";
  readonly findings: readonly string[];
}

export interface PageWeightComparison {
  readonly targets: readonly PageWeightTargetComparison[];
  readonly code: 0 | 1 | 2;
}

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

export interface Came {
  readonly name: string;
  readonly count: number;
  readonly bytes: number;
}

function onlyIn(from: ReadonlyMap<string, Came>, other: ReadonlyMap<string, Came>): Came[] {
  return [...from.values()]
    .filter(({ name }) => !other.has(name))
    .sort((a, b) => b.bytes - a.bytes);
}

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

function change(base: number | null, head: number | null): string {
  if (base === null || head === null) return "UNKNOWN";
  const n = head - base;
  return `${n > 0 ? "+" : ""}${n}`;
}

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
