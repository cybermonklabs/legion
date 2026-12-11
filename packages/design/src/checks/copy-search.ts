import { createHash } from "node:crypto";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { createRequire } from "node:module";
import { tmpdir } from "node:os";
import { dirname, join, resolve } from "node:path";
import * as ts from "typescript";
import { subsetScriptValue } from "../fonts/subset-script";
import { oklchToSrgb8 } from "../theme/contrast";
import * as palette from "../theme/palette";
import { JSCPD_OPTIONS } from "./clone-options";
import { findColors } from "./css-colors";
import { ruleDeclarations, topLevelBlocks, withoutComments } from "./css-source";
import {
  DESIGN_ROOT,
  DESIGN_SOURCE,
  type DesignApp,
  designAppFromArgs,
  filesUnder,
  sourceFiles,
} from "./design-app";

export interface CopyFinding {
  readonly kind: "swatch" | "token-table" | "font" | "definition" | "re-export" | "structural";
  readonly file: string;
  readonly message: string;
  readonly symbol?: string;
  readonly original?: string;
}

interface SharedIndex {
  readonly swatches: ReadonlySet<string>;
  readonly tokens: ReadonlySet<string>;
  readonly roles: ReadonlySet<string>;
  readonly exports: ReadonlyMap<string, string>;
  readonly hashes: ReadonlySet<string>;
}

function exported(node: ts.Node): boolean {
  return (
    ts.canHaveModifiers(node) &&
    (ts.getModifiers(node) ?? []).some((modifier) => modifier.kind === ts.SyntaxKind.ExportKeyword)
  );
}

function declarationNames(statement: ts.Statement): string[] {
  if (ts.isVariableStatement(statement))
    return statement.declarationList.declarations.flatMap(({ name }) =>
      ts.isIdentifier(name) ? [name.text] : []
    );
  if (
    (ts.isFunctionDeclaration(statement) ||
      ts.isClassDeclaration(statement) ||
      ts.isInterfaceDeclaration(statement) ||
      ts.isTypeAliasDeclaration(statement) ||
      ts.isEnumDeclaration(statement)) &&
    statement.name !== undefined
  )
    return [statement.name.text];
  if (
    ts.isExportDeclaration(statement) &&
    statement.exportClause !== undefined &&
    ts.isNamedExports(statement.exportClause)
  )
    return statement.exportClause.elements.map((element) => element.name.text);
  return [];
}

/** Build the index from the package's current definitions, not a second maintained list. */
function sharedIndex(): SharedIndex {
  const swatches = new Set(
    Object.values(palette)
      .filter(
        (value): value is palette.Swatch =>
          typeof value === "object" && value !== null && "oklch" in value
      )
      .map((value) => oklchToSrgb8(value.oklch).join(","))
  );
  const tokens = new Set(
    filesUnder(join(DESIGN_ROOT, "css")).flatMap((file) =>
      [...readFileSync(file, "utf8").matchAll(/(--color-[\w-]+)\s*:/g)].map((match) => match[1])
    )
  );
  const roles = new Set([...tokens].map((token) => token.slice("--color-".length)));
  const exports = new Map<string, string>();
  const roots = ["components", "shell", "hooks", "theme", "layout"].flatMap((dir) =>
    sourceFiles([join(DESIGN_SOURCE, dir)])
  );
  for (const file of [...roots, join(DESIGN_SOURCE, "config.ts")]) {
    const tree = ts.createSourceFile(file, readFileSync(file, "utf8"), ts.ScriptTarget.Latest);
    for (const statement of tree.statements)
      if (exported(statement) || ts.isExportDeclaration(statement))
        for (const name of declarationNames(statement)) exports.set(name, file);
  }
  return {
    swatches,
    tokens,
    roles,
    exports,
    hashes: new Set([subsetScriptValue("SUBSET_SHA256"), subsetScriptValue("SOURCE_SHA256")]),
  };
}

/** A non-opaque paint is no copy of an opaque shared swatch. */
function rgbOf(literal: string): string | undefined {
  const oklch =
    /^oklch\(\s*([\d.]+)(%)?\s+([\d.]+)\s+([\d.]+)(?:\s*\/\s*([\d.]+)(%)?)?\s*\)$/i.exec(literal);
  if (oklch !== null) {
    if (oklch[5] !== undefined && Number(oklch[5]) / (oklch[6] === undefined ? 1 : 100) < 1)
      return undefined;
    return oklchToSrgb8({
      l: Number(oklch[1]) / (oklch[2] === undefined ? 1 : 100),
      c: Number(oklch[3]),
      h: Number(oklch[4]),
    }).join(",");
  }
  const color = Bun.color(literal.replace(/^%23/i, "#"), "rgba");
  if (color === null) return undefined;
  const channels = color.match(/[\d.]+/g);
  if (channels === null || (channels.length === 4 && Number(channels[3]) !== 1)) return undefined;
  return channels.slice(0, 3).join(",");
}

interface LocalExemptions {
  readonly symbols: Set<string>;
  readonly selectors: Set<string>;
}

function localExemptions(app: DesignApp): ReadonlyMap<string, LocalExemptions> {
  const files = new Map<string, LocalExemptions>();
  for (const local of app.local) {
    if (local.reason.trim() === "") continue;
    const file = resolve(local.file);
    let exemptions = files.get(file);
    if (exemptions === undefined) {
      exemptions = { symbols: new Set(), selectors: new Set() };
      files.set(file, exemptions);
    }
    if (local.symbol !== undefined) exemptions.symbols.add(local.symbol);
    if (local.selector !== undefined) exemptions.selectors.add(local.selector);
  }
  return files;
}

function allowed(
  local: ReadonlyMap<string, LocalExemptions>,
  file: string,
  symbol: string | undefined,
  selector?: string
): boolean {
  const exemptions = local.get(file);
  return (
    exemptions !== undefined &&
    ((symbol !== undefined && exemptions.symbols.has(symbol)) ||
      (selector !== undefined && exemptions.selectors.has(selector)))
  );
}

function sourceCopies(
  local: ReadonlyMap<string, LocalExemptions>,
  file: string,
  text: string,
  index: SharedIndex,
  scanSwatches: boolean
): CopyFinding[] {
  const tree = ts.createSourceFile(
    file,
    text,
    ts.ScriptTarget.Latest,
    true,
    file.endsWith("x") ? ts.ScriptKind.TSX : ts.ScriptKind.TS
  );
  const found: CopyFinding[] = [];
  const imported = new Set<string>();
  const add = (kind: CopyFinding["kind"], symbol: string | undefined, detail: string): void => {
    found.push({
      kind,
      file,
      ...(symbol === undefined ? {} : { symbol }),
      message: `${file}${symbol === undefined ? "" : `: ${symbol}`}: ${detail}`,
    });
  };
  for (const statement of tree.statements) {
    if (
      ts.isImportDeclaration(statement) &&
      ts.isStringLiteral(statement.moduleSpecifier) &&
      statement.moduleSpecifier.text.startsWith("@legion/design")
    ) {
      const clause = statement.importClause;
      if (clause?.name !== undefined) imported.add(clause.name.text);
      const bindings = clause?.namedBindings;
      if (bindings !== undefined)
        if (ts.isNamespaceImport(bindings)) imported.add(bindings.name.text);
        else for (const element of bindings.elements) imported.add(element.name.text);
    }
  }
  for (const statement of tree.statements) {
    if (ts.isExportDeclaration(statement)) {
      if (
        statement.moduleSpecifier !== undefined &&
        ts.isStringLiteral(statement.moduleSpecifier) &&
        statement.moduleSpecifier.text.startsWith("@legion/design")
      )
        add(
          "re-export",
          statement.exportClause?.getText(tree),
          "re-exports a design package entry"
        );
      else if (statement.exportClause !== undefined && ts.isNamedExports(statement.exportClause))
        for (const element of statement.exportClause.elements)
          if (imported.has(element.propertyName?.text ?? element.name.text))
            add("re-export", element.name.text, "re-exports an imported design name");
      continue;
    }
    if (
      ts.isExportAssignment(statement) &&
      ts.isIdentifier(statement.expression) &&
      imported.has(statement.expression.text)
    )
      add("re-export", statement.expression.text, "re-exports an imported design name");
    if (exported(statement))
      for (const name of declarationNames(statement))
        if (index.exports.has(name)) {
          if (allowed(local, file, name))
            console.log(`Local definition exemption: ${file}: ${name}: 1 match.`);
          else
            add(
              "definition",
              name,
              `defines a shared design export from ${index.exports.get(name)}`
            );
        }
    const visit = (node: ts.Node, symbol?: string): void => {
      if (
        (ts.isVariableDeclaration(node) ||
          ts.isFunctionDeclaration(node) ||
          ts.isClassDeclaration(node)) &&
        node.name !== undefined
      )
        symbol = node.name.getText(tree);
      if (allowed(local, file, symbol)) return;
      if (scanSwatches && ts.isStringLiteralLike(node)) {
        const value = rgbOf(node.text);
        if (value !== undefined && index.swatches.has(value))
          add("swatch", symbol, `copies a shared swatch (${node.text})`);
      }
      if (
        scanSwatches &&
        ts.isCallExpression(node) &&
        ((ts.isIdentifier(node.expression) && node.expression.text === "swatch") ||
          (ts.isPropertyAccessExpression(node.expression) &&
            node.expression.name.text === "swatch")) &&
        node.arguments.length >= 4
      ) {
        const numbers = node.arguments.slice(1, 4).map((arg) => Number(arg.getText(tree)));
        if (
          numbers.every(Number.isFinite) &&
          index.swatches.has(
            oklchToSrgb8({ l: numbers[0], c: numbers[1], h: numbers[2] }).join(",")
          )
        )
          add("swatch", symbol, "copies a shared swatch triple");
      }
      if (ts.isObjectLiteralExpression(node)) {
        const keys = node.properties.flatMap((property) =>
          property.name !== undefined &&
          (ts.isIdentifier(property.name) || ts.isStringLiteral(property.name))
            ? [property.name.text]
            : []
        );
        if (new Set(keys.filter((key) => index.roles.has(key))).size >= 3)
          add("token-table", symbol, "copies a table with three or more shared colour roles");
      }
      ts.forEachChild(node, (child) => visit(child, symbol));
    };
    visit(statement);
  }
  return found;
}

function cssCopies(
  local: ReadonlyMap<string, LocalExemptions>,
  file: string,
  text: string,
  index: SharedIndex
): CopyFinding[] {
  const found: CopyFinding[] = [];
  const walk = (css: string, around: readonly string[]): void => {
    for (const { prelude, body } of topLevelBlocks(withoutComments(css))) {
      const selector =
        [...around, prelude.replace(/\s+/g, " ").trim()].join(" { ") + " }".repeat(around.length);
      if (topLevelBlocks(body).length > 0) {
        walk(body, [...around, prelude.replace(/\s+/g, " ").trim()]);
        continue;
      }
      for (const { property, value } of ruleDeclarations(body)) {
        if (index.tokens.has(property))
          found.push({
            kind: "token-table",
            file,
            symbol: property,
            message: `${file}: ${property}: overrides a shared token in ${selector}`,
          });
        if (allowed(local, file, undefined, selector)) continue;
        for (const { literal } of findColors(`a { ${property}: ${value}; }`)) {
          const rgb = rgbOf(literal);
          if (rgb !== undefined && index.swatches.has(rgb))
            found.push({
              kind: "swatch",
              file,
              symbol: property,
              message: `${file}: ${property}: copies a shared swatch in ${selector}`,
            });
        }
      }
    }
  };
  walk(text, []);
  return found;
}

/** Run the clone gate's jscpd settings, without a baseline; only cross-boundary clones count. */
async function structuralCopies(app: DesignApp, files: readonly string[]): Promise<CopyFinding[]> {
  const appFiles = new Set(
    files.filter(
      (file) => /\.[cm]?tsx?$/.test(file) && !file.includes("/__tests__/") && !/\.test\./.test(file)
    )
  );
  if (appFiles.size === 0) return [];
  const shared = new Set(sourceFiles([DESIGN_SOURCE]));
  const directory = mkdtempSync(join(tmpdir(), "design-copy-search-"));
  try {
    const config = join(directory, "jscpd.json");
    writeFileSync(config, "{}");
    const require = createRequire(import.meta.url);
    const manifest = require.resolve("jscpd/package.json");
    const bin = join(dirname(manifest), "run-jscpd.js");
    const run = Bun.spawn(
      [
        process.execPath,
        bin,
        ...appFiles,
        ...shared,
        ...JSCPD_OPTIONS,
        "--config",
        config,
        "--reporters",
        "json",
        "--output",
        directory,
        "--silent",
      ],
      { cwd: DESIGN_ROOT, stdout: "pipe", stderr: "pipe" }
    );
    const [stdout, stderr, code] = await Promise.all([
      new Response(run.stdout).text(),
      new Response(run.stderr).text(),
      run.exited,
    ]);
    if (code !== 0)
      throw new Error(`Structural copy search: jscpd exited ${code}: ${stderr || stdout}`);
    interface Span {
      readonly name: string;
      readonly startLoc: { readonly position: number };
      readonly endLoc: { readonly position: number };
    }
    interface Clone {
      readonly firstFile: Span;
      readonly secondFile: Span;
      readonly tokens: number;
      readonly lines: number;
    }
    const report: { duplicates: Clone[] } = JSON.parse(
      readFileSync(join(directory, "jscpd-report.json"), "utf8")
    );
    // jscpd reports a representative against each occurrence, not every pair. Link exact
    // source spans, not whole files: two unrelated copied regions in one file are not a group.
    const spans = new Map<
      string,
      { file: string; adjacent: Set<string>; tokens: number; lines: number }
    >();
    for (const clone of report.duplicates) {
      const ids = [clone.firstFile, clone.secondFile].map((span) => {
        const file = resolve(span.name);
        const id = `${file}\0${span.startLoc.position}\0${span.endLoc.position}`;
        if (!spans.has(id))
          spans.set(id, { file, adjacent: new Set(), tokens: clone.tokens, lines: clone.lines });
        return id;
      });
      const first = spans.get(ids[0]);
      const second = spans.get(ids[1]);
      if (first === undefined || second === undefined) {
        throw new Error("Structural copy invariant: an indexed clone span is missing.");
      }
      first.adjacent.add(ids[1]);
      second.adjacent.add(ids[0]);
    }
    const findings: CopyFinding[] = [];
    const visited = new Set<string>();
    for (const [id, representative] of spans) {
      if (visited.has(id)) continue;
      const pending = [id];
      const occurrences = new Set<string>();
      while (pending.length > 0) {
        const next = pending.pop();
        if (next === undefined) {
          throw new Error("Structural copy invariant: the pending span stack is empty.");
        }
        if (visited.has(next)) continue;
        visited.add(next);
        const span = spans.get(next);
        if (span === undefined) {
          throw new Error("Structural copy invariant: an adjacent span is not indexed.");
        }
        occurrences.add(span.file);
        pending.push(...span.adjacent);
      }
      for (const file of occurrences) {
        if (!appFiles.has(file)) continue;
        for (const original of occurrences) {
          if (!shared.has(original)) continue;
          const exemption = app.exemptions.structural?.find(
            (exemption) =>
              resolve(exemption.file) === file &&
              resolve(exemption.original) === original &&
              exemption.reason.trim() !== ""
          );
          if (exemption !== undefined)
            console.log(
              `Structural exemption: ${file} ~ ${original}: 1 match. ${exemption.reason}`
            );
          else
            findings.push({
              kind: "structural",
              file,
              original,
              message: `${file}: structural copy of ${original} (${representative.tokens} tokens, ${representative.lines} lines)`,
            });
        }
      }
    }
    return findings;
  } finally {
    rmSync(directory, { recursive: true, force: true });
  }
}

/**
 * Reads every app source and asset, excluding dependency and build directories.
 * `testRoots` and `*.test.*` files may repeat swatch values to assert rendered colours; only
 * the swatch kind is exempt there. Definitions, token tables, font bytes and re-exports still
 * run. Structural comparison keeps the clone gate's exclusion of unit-test files.
 */
export async function findCopies(
  app: DesignApp
): Promise<{ scannedFiles: number; copies: readonly CopyFinding[] }> {
  const files = new Set(app.sourceRoots.flatMap((root) => filesUnder(root)));
  for (const root of app.assetRoots) for (const file of filesUnder(root, true)) files.add(file);
  if (files.size === 0) throw new Error("Unknown copy scan: no file was read");
  files.add(resolve(app.stylesheet));
  const index = sharedIndex();
  const local = localExemptions(app);
  const copies: CopyFinding[] = [];
  for (const file of files) {
    let bytes: Buffer;
    try {
      bytes = readFileSync(file);
    } catch (error) {
      if (file === resolve(app.stylesheet))
        throw new Error(`Unknown stylesheet: ${app.stylesheet}`, { cause: error });
      throw error;
    }
    if (index.hashes.has(createHash("sha256").update(bytes).digest("hex")))
      copies.push({ kind: "font", file, message: `${file}: copies the shared font bytes` });
    const testCode =
      /\.test\./.test(file) || (app.testRoots ?? []).some((root) => file.startsWith(`${root}/`));
    if (/\.[cm]?[jt]sx?$/.test(file))
      copies.push(...sourceCopies(local, file, bytes.toString("utf8"), index, !testCode));
    else if (file.endsWith(".css"))
      copies.push(...cssCopies(local, file, bytes.toString("utf8"), index));
  }
  copies.push(...(await structuralCopies(app, [...files])));
  return { scannedFiles: files.size, copies };
}

if (import.meta.main) {
  try {
    const result = await findCopies(await designAppFromArgs("copy-search"));
    console.log(
      `Copy search: read ${result.scannedFiles} files; found ${result.copies.length} copies.`
    );
    for (const finding of result.copies) console.error(finding.message);
    if (result.copies.length > 0) process.exitCode = 1;
  } catch (error) {
    console.error(String(error));
    process.exitCode = 1;
  }
}
