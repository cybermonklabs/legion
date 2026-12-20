/**
 * `bun run measure:page-weight -- <mode> …` (dispatch://INFRA-5939, `t-page-weight`): what each
 * route of a `--manifest` build makes a browser download, by chunk and by module, and the JSON
 * each view receives on its first load. It prints readings and holds no bound of its own; its
 * `compare` mode holds the bounds a pull request states.
 *
 *   static <outDir>
 *   chains <outDir> <module substring>...
 *   browse <outDir> --login <login> [--targets <file>] [--out <dir under $TMPDIR>] [--screenshots]
 *          [--only <id,...>] [--cap-ms <ms>] [--width <px>] [--height <px>]
 *          [--issue <key>] [--project <key>] [--session <id>] [--broadcast <id>]
 *          [--machine <name>] [--priority <id>] [--document <slug>]
 *   compare <base out dir> <head out dir> [--expect <file>]
 *
 * `<outDir>` is read as Vite reads `--outDir` (a relative path is below `web/`).
 *
 * `static` splits every JavaScript file of `assets/` into the entry (the HTML entry chunk's static
 * closure), each route's own static closure beyond it, and the rest (`other` of
 * `bundle-budget.ts`), and names, for each file of the rest, the files whose code names it.
 *
 * `chains` reads the `module-graph.json` that a build with `page-weight.vite.config.ts` writes, and
 * prints for each module whose path holds a substring the shortest chain of static imports from
 * the HTML entry, with the line of each importer that names the next module.
 *
 * `browse` serves the build on 127.0.0.1 and loads each target of `--targets`
 * (`page-weight-targets.json` by default) in a new Chromium context, so each load starts with an
 * empty cache. A target's path names its data by placeholder (`{issue}`, `{login}` …), filled from
 * the option of that name, so no account's data is written in the file: a target whose
 * placeholder has no value is not loaded and reads UNKNOWN. The server answers `/auth/whoami` as
 * the person `--login` names, sends each `GET /api/...` through `DISPATCH_PROXY_SOCKET` (run it
 * under `DISPATCH_TOKEN_BROKER=1 dispatch proxy --socket <new dir>/s --`, which carries reads
 * alone), and answers every other method 405 without sending it, so a run writes nothing. It opens
 * no `/ws/live`, so socket frames are not in the JSON bytes. A load ends when 1,500 ms pass with no
 * request in flight, or at `--cap-ms`. The server counts what it sends, which sees what a worker
 * fetches too. Each JavaScript file is split by module with its source map. A target that fetched
 * no JavaScript reads UNKNOWN for it, and one that received no 2xx `/api/` answer UNKNOWN for its
 * JSON. It writes `readings.json`, `js.tsv` and `json.tsv` to `--out`, a directory under `$TMPDIR`
 * (a new one by default), since the readings hold the measured data, and a screenshot of each load
 * there only under `--screenshots`.
 *
 * `compare` reads two `browse` outputs and prints, for each target, its change in JavaScript and
 * JSON bytes, the files and the reads only one run has, each file one run fetched more times than
 * the other, and a verdict. `--expect` names a JSON array of `PageWeightExpectation`s
 * (`page-weight-readings.ts`). The command exits 1 when one fails, and 2 when a target reloaded in
 * one run (it fetched a file more times there), when an expectation names a target missing or
 * UNKNOWN in either run, when the file holds an unknown key, a check of the wrong shape, an
 * expectation with no check or no expectation, and on an option it does not take.
 */
import {
  existsSync,
  mkdirSync,
  mkdtempSync,
  readdirSync,
  readFileSync,
  realpathSync,
  statSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { basename, join, resolve, sep } from "node:path";
import { type ParseArgsOptionsConfig, parseArgs } from "node:util";
import { chromium } from "@playwright/test";
import { ROUTES } from "../src/route-data";
import {
  addInto,
  answer,
  brotliBytes,
  compareReadings,
  type Forward,
  fillTargets,
  formatComparison,
  KEY_COOKIE,
  largest,
  moduleBytes,
  moduleName,
  type PageWeightReading,
  PLACEHOLDERS,
  packageOf,
  parseExpectations,
  readingOf,
  readLayout,
  type Sent,
  shown,
  type Target,
  unknownReading,
} from "./page-weight-readings";
import { repoPath, WEB_DIR, writtenScripts } from "./route-chunks";

const QUIET_MS = 1_500;
const DEFAULT_TARGETS = join(WEB_DIR, "scripts", "page-weight-targets.json");

const USAGE = `usage: bun web/scripts/page-weight.ts static <outDir>
       bun web/scripts/page-weight.ts chains <outDir> <module substring>...
       bun web/scripts/page-weight.ts browse <outDir> --login <login> [--targets <file>] [--out <dir under $TMPDIR>]
         [--screenshots] [--only <id,...>] [--cap-ms <ms>] [--width <px>] [--height <px>] [--${PLACEHOLDERS.join(" <value>] [--")} <value>]
       bun web/scripts/page-weight.ts compare <base out dir> <head out dir> [--expect <file>]
  a relative outDir is below web/, as Vite reads --outDir`;

function staticReport(outDir: string): number {
  const layout = readLayout(outDir, ROUTES);
  const written = writtenScripts(outDir);
  const size = (files: Iterable<string>) =>
    [...files].reduce((total, file) => total + (written.get(file) ?? 0), 0);
  const entryModules = new Map<string, number>();
  for (const file of layout.entry) addInto(entryModules, moduleBytes(outDir, file));
  const entryPackages = new Map<string, number>();
  addInto(entryPackages, entryModules, packageOf);
  console.log(`entry files=${layout.entry.size} bytes=${size(layout.entry)}`);
  console.log("entry by package (top 25):");
  for (const [name, n] of largest(entryPackages, 25)) console.log(`  ${n} ${name}`);
  console.log("entry by module (top 40):");
  for (const [name, n] of largest(entryModules, 40)) console.log(`  ${n} ${name}`);
  for (const [id, files] of layout.routes) {
    console.log(`route=${id} files=${files.size} bytes=${size(files)}`);
    for (const file of files) console.log(`  ${written.get(file)} ${file}`);
  }
  // `other`, as `bundle-budget.ts` counts it: every file neither the entry nor a route loads.
  const lined = new Set([
    ...layout.entry,
    ...[...layout.routes.values()].flatMap((files) => [...files]),
  ]);
  const other = [...written.keys()].filter((file) => !lined.has(file));
  console.log(`other files=${other.length} bytes=${size(other)}`);
  const code = new Map(
    [...written.keys()].map((file) => [file, readFileSync(join(outDir, file), "utf8")])
  );
  for (const file of other.sort((a, b) => (written.get(b) ?? 0) - (written.get(a) ?? 0))) {
    const packages = new Map<string, number>();
    addInto(packages, moduleBytes(outDir, file), packageOf);
    const head = largest(packages, 3)
      .map(([name, n]) => `${name} ${n}`)
      .join(", ");
    // The files whose code names this one: the chunk that imports it dynamically or starts it
    // as a worker.
    const by = [...code]
      .filter(([name, text]) => name !== file && text.includes(basename(file)))
      .map(([name]) => basename(name))
      .join(" ");
    console.log(`  ${written.get(file)} ${file} | ${head} | named by: ${by || "-"}`);
  }
  return 0;
}

/** The line of `importer` that imports `imported`, or `?` where none is found. */
function importLine(importer: string, imported: string): string {
  if (!existsSync(importer) || !statSync(importer).isFile()) return "?";
  const stem = basename(imported).replace(/\.(m?[jt]sx?|css)$/, "");
  const at = imported.lastIndexOf("/node_modules/");
  const parts = at < 0 ? [] : imported.slice(at + "/node_modules/".length).split("/");
  const pkg =
    parts.length === 0
      ? undefined
      : parts[0].startsWith("@")
        ? `${parts[0]}/${parts[1]}`
        : parts[0];
  const lines = readFileSync(importer, "utf8").split("\n");
  const line = lines.findIndex((text) => {
    const specifier = text.match(/(?:from\s+|import\s*\(?\s*)["']([^"']+)["']/)?.[1];
    if (specifier === undefined) return false;
    if (pkg !== undefined) return specifier === pkg || specifier.startsWith(`${pkg}/`);
    return basename(specifier).replace(/\.(m?[jt]sx?|css)$/, "") === stem;
  });
  return line < 0 ? "?" : String(line + 1);
}

function chains(outDir: string, needles: readonly string[]): number {
  const graphPath = join(outDir, "module-graph.json");
  if (!existsSync(graphPath)) {
    console.error(
      `${graphPath} does not exist: build with --config web/scripts/page-weight.vite.config.ts`
    );
    return 2;
  }
  const graph = JSON.parse(readFileSync(graphPath, "utf8")) as Record<
    string,
    { imported: string[] }
  >;
  const roots = Object.keys(graph).filter((id) => id.endsWith("/web/index.html"));
  if (roots.length === 0) {
    console.error("UNKNOWN: the module graph holds no web/index.html");
    return 2;
  }
  const previous = new Map<string, string | undefined>(roots.map((root) => [root, undefined]));
  const queue = [...roots];
  for (let i = 0; i < queue.length; i++) {
    for (const next of graph[queue[i]]?.imported ?? []) {
      if (previous.has(next)) continue;
      previous.set(next, queue[i]);
      queue.push(next);
    }
  }
  let code = 0;
  for (const needle of needles) {
    // A name that no module of the build holds would read as "no static chain" for any build, so
    // it is UNKNOWN rather than an answer.
    if (!Object.keys(graph).some((id) => repoPath(id).includes(needle))) {
      console.log(`UNKNOWN ${needle}: no module of the graph matches`);
      code = 2;
      continue;
    }
    const hits = queue.filter((id) => repoPath(id).includes(needle));
    if (hits.length === 0) console.log(`${needle}: no static chain from the entry`);
    for (const hit of hits) {
      const chain: string[] = [];
      for (let at: string | undefined = hit; at !== undefined; at = previous.get(at)) {
        chain.unshift(at);
      }
      console.log(`${needle}: ${moduleName(hit)}`);
      chain.forEach((id, i) => {
        const line = i + 1 < chain.length ? `:${importLine(id, chain[i + 1])}` : "";
        console.log(`  ${moduleName(id)}${line}`);
      });
    }
  }
  return code;
}

/** The options of each mode, for `parseArgs`. */
const BROWSE_OPTIONS = {
  "cap-ms": { type: "string" },
  height: { type: "string" },
  login: { type: "string" },
  only: { type: "string" },
  out: { type: "string" },
  screenshots: { type: "boolean" },
  targets: { type: "string" },
  width: { type: "string" },
  ...Object.fromEntries(PLACEHOLDERS.map((name) => [name, { type: "string" } as const])),
} as const;
const COMPARE_OPTIONS = { expect: { type: "string" } } as const;

/** The values and positionals of `args`, read as `options` declares; or undefined, after the
 *  usage, where `args` holds an option the mode does not take or one without its value, which
 *  would otherwise run the mode with nothing to check. */
function readArgs(
  args: string[],
  options: ParseArgsOptionsConfig
): { values: Record<string, string | boolean | undefined>; positionals: string[] } | undefined {
  try {
    const { values, positionals } = parseArgs({
      allowPositionals: true,
      args,
      options,
      strict: true,
    });
    return { positionals, values: values as Record<string, string | boolean | undefined> };
  } catch (error) {
    console.error(`page-weight: ${error instanceof Error ? error.message : String(error)}`);
    console.error(USAGE);
    return undefined;
  }
}

/** `--out`, or a new directory under `$TMPDIR`; or why `--out` is refused: it is outside
 *  `$TMPDIR`, or it already holds files, which a run that failed would leave for `compare` to
 *  judge as this run's. A refused `--out` is not made. */
function outDirectory(given: string | undefined): { out: string } | { refused: string } {
  const tmp = resolve(tmpdir());
  if (given === undefined) return { out: mkdtempSync(join(tmp, "page-weight-")) };
  const out = resolve(given);
  if (!out.startsWith(tmp + sep) && !out.startsWith(realpathSync(tmp) + sep)) {
    return {
      refused: `--out must be a directory under ${tmpdir()}: the readings hold the data measured`,
    };
  }
  if (existsSync(out) && readdirSync(out).length > 0) {
    return { refused: `--out already holds files (${out}): name a new directory for each run` };
  }
  mkdirSync(out, { recursive: true });
  return { out };
}

/** The readings as two tab-separated tables: each load's JavaScript, and its JSON. */
function tables(readings: readonly PageWeightReading[]): { js: string; json: string } {
  const js = [
    ["target", "total", "entry", "route", "other", "brotli", "top modules", "files"].join("\t"),
    ...readings.map((r) =>
      [
        r.target.id,
        shown(r.js.total),
        r.js.entry,
        r.js.route,
        r.js.other,
        r.js.brotli,
        r.js.topModules
          .slice(0, 5)
          .map(([name, n]) => `${name} ${n}`)
          .join("; "),
        r.unknown ?? r.js.files.map(({ bytes, file }) => `${basename(file)} ${bytes}`).join("; "),
      ].join("\t")
    ),
  ];
  const json = [
    ["target", "bytes", "reads", "not 2xx", "largest reads", "load"].join("\t"),
    ...readings.map((r) => {
      const failed = r.json.reads.filter((read) => read.status < 200 || read.status >= 300);
      const top = [...r.json.reads]
        .sort((a, b) => b.bytes - a.bytes)
        .slice(0, 4)
        .map((read) => `${read.path} ${read.bytes}`)
        .join("; ");
      const load =
        r.unknown ??
        `${r.load.settled ? "settled" : "CAP"} ${r.load.ms} ms${r.load.error ? ` ${r.load.error}` : ""}`;
      return [r.target.id, shown(r.json.bytes), r.json.reads.length, failed.length, top, load].join(
        "\t"
      );
    }),
  ];
  return { js: `${js.join("\n")}\n`, json: `${json.join("\n")}\n` };
}

async function browse(outDir: string, args: string[]): Promise<number> {
  const parsed = readArgs(args, BROWSE_OPTIONS);
  if (parsed === undefined) return 2;
  if (parsed.positionals.length > 0) {
    console.error(`page-weight: browse takes no argument ${parsed.positionals.join(" ")}`);
    console.error(USAGE);
    return 2;
  }
  const text = (name: string) => {
    const value = parsed.values[name];
    return typeof value === "string" ? value : undefined;
  };
  const login = text("login");
  if (login === undefined || login === "") {
    console.error("browse needs --login: the person /auth/whoami answers as");
    console.error(USAGE);
    return 2;
  }
  const chosen = outDirectory(text("out"));
  if ("refused" in chosen) {
    console.error(chosen.refused);
    console.error(USAGE);
    return 2;
  }
  const { out } = chosen;
  const values = Object.fromEntries(
    PLACEHOLDERS.flatMap((name) => {
      const value = text(name);
      return value === undefined ? [] : [[name, value]];
    })
  );
  const only = text("only")?.split(",");
  const capMs = Number(text("cap-ms") ?? "60000");
  const viewport = {
    height: Number(text("height") ?? "900"),
    width: Number(text("width") ?? "1440"),
  };
  const targets = fillTargets(
    JSON.parse(readFileSync(text("targets") ?? DEFAULT_TARGETS, "utf8")) as Target[],
    values
  ).filter((target) => only === undefined || only.includes(target.id));
  const socket = process.env.DISPATCH_PROXY_SOCKET;
  const forward: Forward | undefined =
    socket === undefined
      ? undefined
      : (path, headers) =>
          fetch(`http://dispatch${path}`, { headers, unix: socket } as RequestInit);
  const layout = readLayout(outDir, ROUTES);
  const modules = new Map<string, ReadonlyMap<string, number>>();
  const modulesOf = (file: string) => {
    const known = modules.get(file) ?? moduleBytes(outDir, file);
    modules.set(file, known);
    return known;
  };
  let sent: Sent[] = [];
  let inflight = 0;
  let lastActivity = Date.now();
  // The server reads Dispatch as this session, so it answers only this run's browser: its host,
  // and on `/api/` the key each context holds as a cookie (`answer`).
  const key = crypto.randomUUID();
  let host = "";
  const server = Bun.serve({
    async fetch(request) {
      inflight++;
      lastActivity = Date.now();
      try {
        return await answer(request, { forward, host, key, login, outDir }, (entry) =>
          sent.push(entry)
        );
      } finally {
        inflight--;
        lastActivity = Date.now();
      }
    },
    hostname: "127.0.0.1",
    idleTimeout: 255,
    port: 0,
  });
  host = `127.0.0.1:${server.port}`;
  const readings: PageWeightReading[] = [];
  const browser = await chromium.launch();
  try {
    for (const target of targets) {
      if (target.missing.length > 0) {
        const why = `no --${target.missing.join(", no --")}`;
        readings.push(unknownReading(target, why));
        console.log(`UNKNOWN ${target.id}: ${why}`);
        continue;
      }
      const context = await browser.newContext({ viewport });
      await context.addCookies([{ name: KEY_COOKIE, url: `http://${host}`, value: key }]);
      const page = await context.newPage();
      const thrown: string[] = [];
      page.on("pageerror", (pageError) => thrown.push(pageError.message.split("\n")[0] ?? ""));
      sent = [];
      const started = Date.now();
      lastActivity = started;
      let error = "";
      try {
        await page.goto(`http://${host}${target.path}`, {
          timeout: capMs,
          waitUntil: "load",
        });
      } catch (failed) {
        error = failed instanceof Error ? (failed.message.split("\n")[0] ?? "") : String(failed);
      }
      while (Date.now() - started < capMs) {
        if (inflight === 0 && Date.now() - lastActivity >= QUIET_MS) break;
        await Bun.sleep(100);
      }
      // A page that broke downloads and reads less than the page does: the headings of the error
      // boundary it shows and the errors it threw hold the reading UNKNOWN (`compareReadings`).
      const boundaries = await page
        .locator('[data-testid="error-boundary"] h2')
        .allTextContents()
        .catch((failed: unknown) => [`the error boundary could not be read: ${String(failed)}`]);
      const load = {
        broken: [...boundaries.map((heading) => heading.trim()), ...thrown],
        error,
        ms: Date.now() - started,
        settled: inflight === 0 && Date.now() - lastActivity >= QUIET_MS,
      };
      if (parsed.values.screenshots === true) {
        await page.screenshot({
          path: join(out, `${target.id.replace(/[^a-z0-9-]+/gi, "_")}.png`),
        });
      }
      await context.close();
      const reading = readingOf(
        target,
        sent,
        layout,
        modulesOf,
        (file) => brotliBytes(outDir, file),
        load
      );
      readings.push(reading);
      console.log(
        `${target.id}: js=${shown(reading.js.total)} entry=${reading.js.entry} route=${reading.js.route} other=${reading.js.other} json=${shown(reading.json.bytes)} reads=${reading.json.reads.length}`
      );
    }
  } finally {
    await browser.close();
    server.stop(true);
  }
  const { js, json } = tables(readings);
  writeFileSync(join(out, "readings.json"), JSON.stringify(readings, null, 2));
  writeFileSync(join(out, "js.tsv"), js);
  writeFileSync(join(out, "json.tsv"), json);
  const refused = readings.flatMap((reading) => reading.refused);
  console.log(`writes refused, never sent: ${refused.length}`);
  console.log(`readings: ${out}`);
  return 0;
}

function compare(args: string[]): number {
  const parsedArgs = readArgs(args, COMPARE_OPTIONS);
  if (parsedArgs === undefined) return 2;
  const [base, head, ...extra] = parsedArgs.positionals;
  if (base === undefined || head === undefined || extra.length > 0) {
    console.error(USAGE);
    return 2;
  }
  const runOf = (dir: string) =>
    JSON.parse(readFileSync(join(dir, "readings.json"), "utf8")) as PageWeightReading[];
  const expectPath = parsedArgs.values.expect;
  const parsed =
    typeof expectPath !== "string"
      ? { expectations: [] }
      : parseExpectations(JSON.parse(readFileSync(expectPath, "utf8")));
  if ("error" in parsed) {
    console.error(`page-weight: ${parsed.error}`);
    return 2;
  }
  const comparison = compareReadings(runOf(base), runOf(head), parsed.expectations);
  for (const line of formatComparison(comparison)) console.log(line);
  return comparison.code;
}

/** The mode `args` name, run; an error it does not expect (a run directory or a file that is not
 *  there, a build with no manifest) is UNKNOWN, exit 2, since exit 1 says an expectation failed. */
async function run(args: string[]): Promise<number> {
  const [mode, first, ...rest] = args;
  const outDir = first === undefined ? undefined : resolve(WEB_DIR, first);
  try {
    if (mode === "static" && outDir !== undefined) return staticReport(outDir);
    if (mode === "chains" && outDir !== undefined) return chains(outDir, rest);
    if (mode === "browse" && outDir !== undefined) return await browse(outDir, rest);
    if (mode === "compare") return compare(args.slice(1));
  } catch (error) {
    console.error(`UNKNOWN: ${error instanceof Error ? error.message : String(error)}`);
    return 2;
  }
  console.error(USAGE);
  return 2;
}

if (import.meta.main) {
  process.exit(await run(process.argv.slice(2)));
}
