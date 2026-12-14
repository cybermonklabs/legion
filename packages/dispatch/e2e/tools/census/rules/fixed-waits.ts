/** Job: Biome's GritQL plugin can read neither a file's path nor an allow-list, and bun test cannot
 *  find a fixed wait in a whole tree, so this rule runs the plugin over copies of the census's
 *  files and makes each wait it reports an item keyed by its file and its text.
 *
 *  `bun run lint` runs the rule with `--rule fixed-waits`; `bun run census:tests` does not, since
 *  it is among `lintRules` of `census.ts`. The plugin is `biome/no-fixed-wait.grit`, and
 *  `biome/fixed-waits.json` is a Biome config that holds it alone: no rule of Biome's own, no
 *  formatter, no assist, and the root config's file size limit. It is not named `biome.json`, so
 *  neither the whole-tree `biome check .` nor an editor loads it.
 *
 *  `find` hands Biome the JavaScript and TypeScript files of the e2e, web-test and web-support
 *  populations by path, as the census decided them, so no product file, stylesheet or JSON file
 *  reaches Biome. It hands copies, written under the same paths into a scratch directory, in which
 *  every comment that holds `biome-ignore` (each form: `biome-ignore`, `-all`, `-start`, `-end`,
 *  of any category) is blanked to spaces, its line breaks kept, so no comment can suppress a wait
 *  and each line and column stays where it was: the allow-list is the one way a wait is allowed.
 *  It runs the Biome that bun.lock pins (`node_modules/.bin/biome` at the repository root) with
 *  `lint --config-path=<biome/fixed-waits.json> --reporter=json --max-diagnostics=none`, in
 *  batches so that no command line grows too long.
 *
 *  The pinned Biome 2.5.15 can skip a plugin, or fail one with only an info diagnostic, and still
 *  exit 0; the census would then read no wait, and every allow-list line would read stale, which
 *  only warns. So each run is also handed a planted canary, `fixed-wait-canary.ts` at the scratch
 *  directory's root, a path no census file has, which holds one fixed wait. A report that holds
 *  no `no-fixed-wait` diagnostic on it fails the rule by name, naming the canary and the plugin. A
 *  diagnostic on the canary is never an item, so the canary is in no allow-list.
 *
 *  `waitsOfReport` reads each report. It keeps each diagnostic of the category `plugin` and skips
 *  each of a category that starts `suppressions/`. It fails by name, as `fixed-waits: ...`, on
 *  any other category (a parse error, a file too large), on output that is not Biome's JSON
 *  report, on a report that hides diagnostics, and on a report whose summary checked no file or
 *  not every file it was handed. An item is the source text of the diagnostic's whole span, from
 *  its start to its end, read from the original file and made one line; its `line` is the line
 *  the span starts on.
 */

import { existsSync, mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join, resolve } from "node:path";
import * as ts from "typescript";

import {
  type CensusFile,
  compareCodeUnit,
  type Item,
  isCodeFile,
  oneLine,
  parseCode,
  type Rule,
} from "../rule";

/** `packages/dispatch`, which holds `biome/`. */
const packageDirectory = resolve(import.meta.dir, "..", "..", "..", "..");

/** The Biome that bun.lock pins. */
const biomeBinary = join(packageDirectory, "..", "..", "node_modules", ".bin", "biome");

/** The config that holds the plugin alone. */
export const pluginConfig = join(packageDirectory, "biome", "fixed-waits.json");

/** What every message of the plugin starts with, before its `:`. */
const pluginName = "no-fixed-wait";

/** The file each Biome run is handed beside the census's files: one fixed wait, which the plugin
 *  reports wherever it runs, at a path no census file has, since every census path starts
 *  `packages/`. */
const canary: CensusFile = { path: "fixed-wait-canary.ts", text: "Bun.sleep(1);\n" };

/** The most bytes of paths one Biome command line holds, well below Linux's limit for a whole
 *  command line and its environment: a quarter of the stack's limit, 2 MiB under the default
 *  8 MiB. */
const batchBytes = 256 * 1024;

const ignoreMark = "biome-ignore";

/** A file's text with each comment that holds `biome-ignore` blanked: each character of the
 *  comment a space, each line break kept, so lines and columns (Biome counts a column as one
 *  Unicode scalar) stay where they were. A comment is read from TypeScript's syntax tree, so a
 *  string, a template or JSX text that holds the words is left as it is. */
function withoutIgnoreComments(file: CensusFile): string {
  const { text } = file;
  if (!text.includes(ignoreMark)) return text;
  const source = parseCode(file);
  const comments = new Map<number, number>();
  const visit = (node: ts.Node): void => {
    // A JSDoc's own nodes stand inside its comment, which the token after it holds.
    if (ts.isJSDoc(node)) return;
    const children = node.getChildren(source);
    if (children.length > 0) {
      for (const child of children) visit(child);
      return;
    }
    // JSX text starts at its own first character, with no trivia before it to read.
    if (node.kind === ts.SyntaxKind.JsxText || node.kind === ts.SyntaxKind.JsxTextAllWhiteSpaces) {
      return;
    }
    // The trivia before a token: the comments on the line of the token before it (trailing) and
    // those on the lines after (leading).
    for (const range of [
      ...(ts.getTrailingCommentRanges(text, node.pos) ?? []),
      ...(ts.getLeadingCommentRanges(text, node.pos) ?? []),
    ]) {
      comments.set(range.pos, range.end);
    }
  };
  visit(source);

  let blanked = "";
  let from = 0;
  for (const [pos, end] of [...comments].sort(([a], [b]) => a - b)) {
    const comment = text.slice(pos, end);
    if (pos < from || !comment.includes(ignoreMark)) continue;
    blanked += text.slice(from, pos) + comment.replace(/[^\n\r\u2028\u2029]/gu, " ");
    from = end;
  }
  return blanked + text.slice(from);
}

/** What one Biome run printed and how it ended. */
type BiomeRun = {
  readonly stdout: string;
  readonly stderr: string;
  readonly exitCode: number;
};

/** Runs the pinned Biome with the Biome config `config` over `paths`, relative to `root`. */
export function lintWithPlugin(
  root: string,
  paths: readonly string[],
  config = pluginConfig
): BiomeRun {
  if (!existsSync(biomeBinary)) {
    throw new Error(
      `fixed-waits: ${biomeBinary} is missing, so the census cannot run the Biome bun.lock pins; run bun install at the repository root`
    );
  }
  const result = Bun.spawnSync(
    [
      biomeBinary,
      "lint",
      `--config-path=${config}`,
      "--reporter=json",
      "--max-diagnostics=none",
      ...paths,
    ],
    { cwd: root, stdin: "ignore", stdout: "pipe", stderr: "pipe" }
  );
  return {
    stdout: result.stdout.toString("utf8"),
    stderr: result.stderr.toString("utf8"),
    exitCode: result.exitCode,
  };
}

type Position = { readonly line: number; readonly column: number };

type Diagnostic = {
  readonly category: string;
  readonly message: string;
  readonly path: string;
  readonly start: Position;
  readonly end: Position;
};

/** The fields of Biome's JSON report that the census reads, each still to be checked: a field of
 *  a JSON value reads as `undefined` where the value holds none, so only `null` needs `?.`. */
type ReportFields = {
  readonly summary?: {
    readonly changed?: unknown;
    readonly unchanged?: unknown;
    readonly diagnosticsNotPrinted?: unknown;
  } | null;
  readonly diagnostics?: unknown;
} | null;

type PositionFields = { readonly line?: unknown; readonly column?: unknown } | null;

type DiagnosticFields = {
  readonly category?: unknown;
  readonly message?: unknown;
  readonly location?: {
    readonly path?: unknown;
    readonly start?: PositionFields;
    readonly end?: PositionFields;
  } | null;
} | null;

function positionOf(fields: PositionFields | undefined): Position | undefined {
  const line = fields?.line;
  const column = fields?.column;
  if (typeof line !== "number" || typeof column !== "number") return undefined;
  return { line, column };
}

function diagnosticOf(value: unknown): Diagnostic | undefined {
  const fields = value as DiagnosticFields;
  const category = fields?.category;
  const path = fields?.location?.path;
  const start = positionOf(fields?.location?.start);
  const end = positionOf(fields?.location?.end);
  if (typeof category !== "string" || typeof path !== "string") return undefined;
  if (start === undefined || end === undefined) return undefined;
  const message = typeof fields?.message === "string" ? fields.message : "";
  return { category, message, path, start, end };
}

/** The offset in `text` of a Biome position: its line (1-based) and its column (1-based, in
 *  Unicode scalars, so a character outside the Basic Multilingual Plane is one column). */
function offsetOf(text: string, lineStarts: readonly number[], at: Position): number {
  const lineStart = lineStarts[at.line - 1];
  if (lineStart === undefined) {
    throw new Error(`fixed-waits: Biome named line ${at.line}, which the file does not hold`);
  }
  let offset = lineStart;
  for (let column = 1; column < at.column && offset < text.length; column += 1) {
    offset += (text.codePointAt(offset) ?? 0) > 0xffff ? 2 : 1;
  }
  return offset;
}

function lineStartsOf(text: string): number[] {
  const starts = [0];
  for (let at = text.indexOf("\n"); at !== -1; at = text.indexOf("\n", at + 1)) starts.push(at + 1);
  return starts;
}

/** The waits one Biome report names. `named` maps each path as the report names it to the file
 *  Biome was handed under that path; each wait's content is read from that file's text.
 *  `stderr` is what Biome wrote beside the report, named when the report cannot be read.
 *  `canary`, where given, is the path of the planted canary among `named`: a diagnostic on it is
 *  no wait, and a report that holds no `no-fixed-wait` diagnostic on it fails, since then the
 *  plugin did not run. */
export function waitsOfReport(
  report: string,
  named: ReadonlyMap<string, CensusFile>,
  stderr = "",
  canary?: string
): Item[] {
  let parsed: unknown;
  try {
    parsed = JSON.parse(report);
  } catch {
    parsed = undefined;
  }
  const fields = parsed as ReportFields | undefined;
  const changed = fields?.summary?.changed;
  const unchanged = fields?.summary?.unchanged;
  const hidden = fields?.summary?.diagnosticsNotPrinted;
  const diagnostics = fields?.diagnostics;
  if (typeof changed !== "number" || typeof unchanged !== "number" || !Array.isArray(diagnostics)) {
    const said = `${report.trim().slice(0, 400)}\n${stderr.trim()}`.trim();
    throw new Error(`fixed-waits: Biome's output is not its JSON report: ${said || "(no output)"}`);
  }
  if (typeof hidden === "number" && hidden > 0) {
    throw new Error(`fixed-waits: Biome's report holds ${hidden} diagnostics it did not print`);
  }
  const checked = changed + unchanged;
  if (checked === 0) {
    throw new Error(
      `fixed-waits: Biome's report checked no file, of the ${named.size} it was handed`
    );
  }
  if (checked !== named.size) {
    throw new Error(
      `fixed-waits: Biome's report checked ${checked} files, and it was handed ${named.size}`
    );
  }

  const lineStarts = new Map<string, number[]>();
  const seen = new Set<string>();
  const waits: { item: Item; at: number }[] = [];
  let canaryReported = false;
  for (const value of diagnostics) {
    const diagnostic = diagnosticOf(value);
    if (diagnostic === undefined) {
      throw new Error(
        `fixed-waits: Biome's report holds a diagnostic with no category or location: ${JSON.stringify(value)}`
      );
    }
    const { category, message, path, start, end } = diagnostic;
    const file = named.get(path);
    const where = `${file?.path ?? path}:${start.line}:${start.column}`;
    if (category.startsWith("suppressions/")) continue;
    if (category !== "plugin") {
      throw new Error(`fixed-waits: Biome reported ${category} at ${where}: ${message}`);
    }
    if (path === canary) {
      canaryReported ||= message.startsWith(`${pluginName}:`);
      continue;
    }
    if (file === undefined) {
      throw new Error(`fixed-waits: Biome reported a wait in ${path}, which it was not handed`);
    }
    const key = `${path}\0${start.line}:${start.column}\0${end.line}:${end.column}`;
    if (seen.has(key)) continue;
    seen.add(key);
    let starts = lineStarts.get(path);
    if (starts === undefined) {
      starts = lineStartsOf(file.text);
      lineStarts.set(path, starts);
    }
    const from = offsetOf(file.text, starts, start);
    const to = offsetOf(file.text, starts, end);
    const content = oneLine(file.text.slice(from, to));
    waits.push({ item: { file: file.path, content, line: start.line }, at: from });
  }
  if (canary !== undefined && !canaryReported) {
    throw new Error(
      `fixed-waits: Biome's report holds no ${pluginName} diagnostic on the canary ${canary}, a planted fixed wait, so the plugin biome/no-fixed-wait.grit did not run and no wait of the files it was handed was read`
    );
  }
  return waits
    .sort((a, b) => compareCodeUnit(a.item.file, b.item.file) || a.at - b.at)
    .map(({ item }) => item);
}

/** The files in runs whose paths stay under `batchBytes`. */
function batchesOf(files: readonly CensusFile[]): CensusFile[][] {
  const batches: CensusFile[][] = [];
  let batch: CensusFile[] = [];
  let bytes = 0;
  for (const file of files) {
    const size = Buffer.byteLength(file.path) + 1;
    if (batch.length > 0 && bytes + size > batchBytes) {
      batches.push(batch);
      batch = [];
      bytes = 0;
    }
    batch.push(file);
    bytes += size;
  }
  if (batch.length > 0) batches.push(batch);
  return batches;
}

/** Every wait the plugin reports in `files`, run under the Biome config `config`, in path order
 *  and then in file order. */
export function waitsUnder(config: string, files: readonly CensusFile[]): Item[] {
  const code = files.filter((file) => isCodeFile(file.path));
  if (code.length === 0) return [];
  const scratch = mkdtempSync(join(tmpdir(), "census-fixed-waits-"));
  try {
    for (const file of code) {
      const copy = join(scratch, file.path);
      mkdirSync(dirname(copy), { recursive: true });
      writeFileSync(copy, withoutIgnoreComments(file), "utf8");
    }
    writeFileSync(join(scratch, canary.path), canary.text, "utf8");
    const waits: Item[] = [];
    for (const batch of batchesOf(code)) {
      const handed = [...batch, canary];
      const run = lintWithPlugin(
        scratch,
        handed.map((file) => file.path),
        config
      );
      if (run.exitCode !== 0 && run.exitCode !== 1) {
        throw new Error(`fixed-waits: Biome exited ${run.exitCode}: ${run.stderr.trim()}`);
      }
      const named = new Map(handed.map((file) => [file.path, file]));
      waits.push(...waitsOfReport(run.stdout, named, run.stderr, canary.path));
    }
    return waits;
  } finally {
    rmSync(scratch, { recursive: true, force: true });
  }
}

export const rule: Rule = {
  id: "fixed-waits",
  summary:
    "a fixed wait that Biome's no-fixed-wait plugin (biome/no-fixed-wait.grit) reports, by the text of its whole span",
  reads: ["e2e", "web-tests", "web-support"],
  counts: false,
  find: (files) => waitsUnder(pluginConfig, files),
};
