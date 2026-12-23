import { mkdirSync, mkdtempSync, symlinkSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";
import ts from "typescript";

export type ExportKind = "schema:strict" | "schema:tolerant" | "function" | "constant" | "type";

export type EntrySurface = Readonly<Record<string, ExportKind>>;

export type ExportSurface = Readonly<Record<string, EntrySurface>>;

export const SURFACE_ENTRIES = ["index.ts", "legion-api.ts", "envoy-native.ts"] as const;

const PROBE_KEY = "__export_surface_probe__";

interface ParseIssue {
  readonly code?: unknown;
  readonly path?: readonly (string | number)[];
  readonly expected?: unknown;
  readonly values?: readonly unknown[];
  readonly errors?: readonly (readonly ParseIssue[])[];
}

interface ParseFailure {
  readonly success: false;
  readonly error: { readonly issues: readonly ParseIssue[] };
}

type ParseAnswer = { readonly success: true } | ParseFailure;

interface Parser {
  readonly safeParse: (value: unknown) => ParseAnswer;
}

function parserOf(value: unknown): Parser | null {
  if (typeof value !== "object" || value === null) return null;
  if (!("safeParse" in value) || typeof value.safeParse !== "function") return null;
  return value as Parser;
}

function filler(issue: ParseIssue): unknown {
  if (issue.code === "invalid_value" && issue.values !== undefined && issue.values.length > 0) {
    return issue.values[0];
  }
  switch (issue.expected) {
    case "string":
      return "x";
    case "number":
    case "int":
      return 0;
    case "bigint":
      return 0n;
    case "boolean":
      return false;
    case "array":
      return [];
    case "object":
    case "record":
      return {};
    case "null":
      return null;
    case "date":
      return new Date(0);
    case "set":
      return new Set();
    case "map":
      return new Map();
    default:
      return undefined;
  }
}

function flatten(issues: readonly ParseIssue[]): ParseIssue[] {
  const flat: ParseIssue[] = [];
  for (const issue of issues) {
    const branch = issue.errors?.[0];
    if (issue.code === "invalid_union" && branch !== undefined) {
      for (const nested of branch) {
        flat.push({ ...nested, path: [...(issue.path ?? []), ...(nested.path ?? [])] });
      }
      continue;
    }
    flat.push(issue);
  }
  return flat;
}

function place(probe: Record<string, unknown>, keys: readonly (string | number)[], value: unknown) {
  if (keys.length === 0) return false;
  let cursor: Record<string | number, unknown> = probe;
  for (const key of keys.slice(0, -1)) {
    const held = cursor[key];
    const next =
      typeof held === "object" && held !== null ? held : typeof key === "number" ? [] : {};
    cursor[key] = next;
    cursor = next as Record<string | number, unknown>;
  }
  const last = keys[keys.length - 1];
  if (cursor[last] !== undefined) return false;
  cursor[last] = value;
  return true;
}

function strictness(parser: Parser): "schema:strict" | "schema:tolerant" {
  const probe: Record<string, unknown> = { [PROBE_KEY]: true };
  for (let round = 0; round < 24; round += 1) {
    const answer = parser.safeParse(probe);
    if (answer.success) return "schema:tolerant";
    const issues = answer.error.issues;
    if (issues.some((issue) => issue.code === "unrecognized_keys")) return "schema:strict";
    let filled = false;
    for (const issue of flatten(issues)) {
      const value = filler(issue);
      if (value === undefined) continue;
      if (place(probe, issue.path ?? [], value)) filled = true;
    }
    if (!filled) return "schema:tolerant";
  }
  return "schema:tolerant";
}

function exportedNames(entry: string): { readonly names: string[]; readonly values: Set<string> } {
  const program = ts.createProgram([entry], {
    target: ts.ScriptTarget.ES2022,
    module: ts.ModuleKind.ESNext,
    moduleResolution: ts.ModuleResolutionKind.Bundler,
    strict: true,
    noEmit: true,
    skipLibCheck: true,
  });
  const checker = program.getTypeChecker();
  const source = program.getSourceFile(entry);
  if (source === undefined) throw new Error(`${entry} is not a source file of its own program`);
  const module = checker.getSymbolAtLocation(source);
  if (module === undefined) throw new Error(`${entry} exports nothing a type checker can see`);
  const names: string[] = [];
  const values = new Set<string>();
  for (const symbol of checker.getExportsOfModule(module)) {
    const resolved =
      (symbol.flags & ts.SymbolFlags.Alias) === 0 ? symbol : checker.getAliasedSymbol(symbol);
    names.push(symbol.name);
    if ((resolved.flags & ts.SymbolFlags.Value) !== 0) values.add(symbol.name);
  }
  return { names: names.sort(), values };
}

async function readEntry(entry: string): Promise<EntrySurface> {
  const { names, values } = exportedNames(entry);
  const loaded = (await import(entry)) as Record<string, unknown>;
  const surface: Record<string, ExportKind> = {};
  for (const name of names) {
    if (!values.has(name)) {
      surface[name] = "type";
      continue;
    }
    const value = loaded[name];
    const parser = parserOf(value);
    if (parser !== null) surface[name] = strictness(parser);
    else if (typeof value === "function") surface[name] = "function";
    else surface[name] = "constant";
  }
  return surface;
}

export async function readExportSurface(srcDir: string): Promise<ExportSurface> {
  const surface: Record<string, EntrySurface> = {};
  for (const entry of SURFACE_ENTRIES) {
    surface[entry] = await readEntry(path.join(srcDir, entry));
  }
  return surface;
}

function run(command: string[], cwd: string): string {
  const answer = Bun.spawnSync(command, { cwd, stdout: "pipe", stderr: "pipe" });
  if (answer.exitCode !== 0) {
    throw new Error(`${command.join(" ")} failed: ${answer.stderr.toString().trim()}`);
  }
  return answer.stdout.toString();
}

async function surfaceAt(revision: string, repoRoot: string): Promise<ExportSurface> {
  const copy = mkdtempSync(path.join(tmpdir(), "contracts-export-surface-"));
  const srcDir = path.join(copy, "src");
  mkdirSync(srcDir);
  symlinkSync(
    path.join(repoRoot, "packages", "contracts", "node_modules"),
    path.join(copy, "node_modules")
  );
  const listed = run(
    ["jj", "--repository", repoRoot, "file", "list", "-r", revision, "packages/contracts/src"],
    repoRoot
  );
  for (const file of listed.split("\n")) {
    if ((!file.endsWith(".ts") && !file.endsWith(".json")) || file.endsWith(".test.ts")) continue;
    const shown = run(
      ["jj", "--repository", repoRoot, "file", "show", "-r", revision, file],
      repoRoot
    );
    writeFileSync(path.join(srcDir, path.basename(file)), shown);
  }
  return await readExportSurface(srcDir);
}

if (import.meta.main) {
  const argv = Bun.argv.slice(2);
  const read = (flag: string, fallback: string): string => {
    const at = argv.indexOf(flag);
    return at < 0 ? fallback : (argv[at + 1] ?? fallback);
  };
  const revision = read("--revision", 'remote_bookmarks(exact:"main", exact:"origin")');
  const repoRoot = path.resolve(import.meta.dir, "..", "..", "..");
  const out = path.resolve(read("--out", path.join(import.meta.dir, "export-surface.main.json")));
  const surface = await surfaceAt(revision, repoRoot);
  await Bun.write(out, `${JSON.stringify(surface, null, 2)}\n`);
  const counted = Object.entries(surface)
    .map(([entry, names]) => `${entry}: ${Object.keys(names).length} names`)
    .join(", ");
  process.stdout.write(`${path.relative(repoRoot, out)} holds ${revision} (${counted})\n`);
}
