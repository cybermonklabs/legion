import { readFileSync } from "node:fs";
import { createRequire } from "node:module";
import * as ts from "typescript";
import { findColors } from "./css-colors";
import { DARK_SCHEME_PRELUDE, topLevelBlocks } from "./css-source";
import {
  appSourceFiles,
  classModulePaths,
  DESIGN_SOURCE,
  type DesignApp,
  type Finding,
  inputFileCount,
  minimumFinding,
  readSource,
  relativeSource,
} from "./design-app";
import { isColorUtilityMatch, RAW_COLOR_PATTERN } from "./raw-color-pattern";
import { stripComments } from "./strip-comments";
import { stylesheetSources } from "./stylesheet-sources";
export function createTokenCheck(options: {
  readonly themeFiles: readonly string[];
  readonly literalFiles: readonly string[];
}) {
  /** The modules of classes, whose offences are named by the declaration holding them. */
  const THEME_FILES: ReadonlySet<string> = new Set(options.themeFiles);

  /** The files that write colours by definition, such as the swatches. */
  const LITERAL_EXEMPT_FILES: ReadonlySet<string> = new Set(options.literalFiles);

  /** A `dark:` variant: not part of a longer word (`not-dark:` is a variant too) or of a CSS custom
   *  property (`--code-dark:`), and not a TypeScript key or parameter (`dark: Swatch`), which a
   *  space follows. */
  const DARK_VARIANT = /(?<!\w|--[\w-]*)dark:(?!\s)/g;

  /** A literal colour value: a 3-, 4-, 6- or 8-digit hex colour that no word, `#`, `&`, `.`, `$` or
   *  backslash goes before (an issue reference `legion#2519`, a private field `this.#x`, an entity)
   *  and no word or `-` goes on from (an anchor `#b-shared-ui`); a colour function's opening; or a
   *  `%23`-escaped hex colour of a data URI. */
  const LITERAL_COLOUR =
    /(?<![a-z\d#&.$\\])#(?:[\da-f]{8}|[\da-f]{6}|[\da-f]{3,4})(?![\da-z(-])|(?<![a-z\d.$])(?:rgba?|hsla?|hwb|lab|lch|oklab|oklch)\(|%23(?:[\da-f]{8}|[\da-f]{6}|[\da-f]{3,4})(?![\da-z(-])/gi;

  const PALETTE_UTILITY = new RegExp(RAW_COLOR_PATTERN.source, `${RAW_COLOR_PATTERN.flags}g`);

  /** CSS Color 4's system colours, and `currentColor`: a bracketed one names the colour the
   *  browser or the element already has, never a colour of the palette. */
  const SYSTEM_COLOURS: ReadonlySet<string> = new Set([
    "accentcolor",
    "accentcolortext",
    "activetext",
    "buttonborder",
    "buttonface",
    "buttontext",
    "canvas",
    "canvastext",
    "currentcolor",
    "field",
    "fieldtext",
    "graytext",
    "highlight",
    "highlighttext",
    "linktext",
    "mark",
    "marktext",
    "selecteditem",
    "selecteditemtext",
    "visitedtext",
  ]);

  type Kind = "dark" | "literal" | "palette";

  /** One offence: its source file, line, class or colour, and the top-level declaration holding
   *  it when the configured class-module list names that file. */
  interface Hit {
    readonly declaration?: string;
    readonly file: string;
    readonly line: number;
    readonly text: string;
  }

  type Scan = Readonly<Record<Kind, readonly Hit[]>>;

  const KIND_WORDS: Readonly<Record<Kind, readonly [singular: string, plural: string]>> = {
    dark: ["dark: variant", "dark: variants"],
    literal: ["literal colour value", "literal colour values"],
    palette: ["palette colour utility", "palette colour utilities"],
  };

  function counted(count: number, [singular, plural]: readonly [string, string]): string {
    return `${count} ${count === 1 ? singular : plural}`;
  }

  /** The offset of the first character of each line of `text`. */
  function lineStarts(text: string): number[] {
    const starts = [0];
    for (let at = text.indexOf("\n"); at !== -1; at = text.indexOf("\n", at + 1)) {
      starts.push(at + 1);
    }
    return starts;
  }

  /** The 1-based line that `offset` is on, given the line starts of its text. */
  function lineOf(starts: readonly number[], offset: number): number {
    let low = 0;
    let high = starts.length - 1;
    while (low < high) {
      const middle = Math.ceil((low + high) / 2);
      if ((starts[middle] ?? 0) <= offset) low = middle;
      else high = middle - 1;
    }
    return low + 1;
  }

  /**
   * `source` with its comments and the text of its regular expressions blanked to spaces, every
   * line break kept so a line read off it is the line of the file, and the syntax tree of that text.
   */
  function codeOf(source: string, fileName: string): { code: string; file: ts.SourceFile } {
    const stripped = stripComments(source, fileName);
    const file = ts.createSourceFile(fileName, stripped, ts.ScriptTarget.Latest, true);
    const blanks: { start: number; end: number }[] = [];
    const visit = (node: ts.Node): void => {
      if (node.kind === ts.SyntaxKind.RegularExpressionLiteral) {
        blanks.push({ end: node.end, start: node.getStart(file) });
        return;
      }
      ts.forEachChild(node, visit);
    };
    visit(file);
    let code = "";
    let kept = 0;
    for (const { start, end } of blanks) {
      code += stripped.slice(kept, start) + stripped.slice(start, end).replace(/[^\n]/g, " ");
      kept = end;
    }
    return { code: code + stripped.slice(kept), file };
  }

  function isExported(statement: ts.Statement): boolean {
    return (
      ts.canHaveModifiers(statement) &&
      (ts.getModifiers(statement) ?? []).some(({ kind }) => kind === ts.SyntaxKind.ExportKeyword)
    );
  }

  /** The name of the top-level declaration of `file` that holds `offset`, marked `(not exported)`
   *  where no export holds it: a private table that an export reads is still where the class is. */
  function declarationAt(file: ts.SourceFile, offset: number): string {
    for (const statement of file.statements) {
      if (offset < statement.getStart(file) || offset >= statement.end) continue;
      let name: string | undefined;
      if (ts.isVariableStatement(statement)) {
        const declaration =
          statement.declarationList.declarations.find(
            (one) => offset >= one.getStart(file) && offset < one.end
          ) ?? statement.declarationList.declarations[0];
        name = declaration?.name.getText(file);
      } else if (
        (ts.isFunctionDeclaration(statement) ||
          ts.isClassDeclaration(statement) ||
          ts.isInterfaceDeclaration(statement) ||
          ts.isTypeAliasDeclaration(statement) ||
          ts.isEnumDeclaration(statement)) &&
        statement.name !== undefined
      ) {
        name = statement.name.text;
      }
      if (name === undefined) {
        const { line } = file.getLineAndCharacterOfPosition(statement.getStart(file));
        return `the statement at line ${line + 1} (not exported)`;
      }
      return isExported(statement) ? name : `${name} (not exported)`;
    }
    return "no declaration (not exported)";
  }

  /** The class token around `index`: the run of characters no white space, quote or brace ends. */
  function tokenAround(code: string, index: number): string {
    const boundary = /[\s"'`{}]/;
    let start = index;
    while (start > 0 && !boundary.test(code[start - 1] ?? " ")) start--;
    let end = index;
    while (end < code.length && !boundary.test(code[end] ?? " ")) end++;
    return code.slice(start, end);
  }

  /** A literal colour as written: a colour function up to its closing parenthesis. */
  function literalAt(code: string, match: RegExpExecArray): string {
    const { index } = match;
    const text = match[0];
    if (!text.endsWith("(")) return text;
    let depth = 0;
    for (let at = index + text.length - 1; at < code.length; at++) {
      if (code[at] === "(") depth++;
      else if (code[at] === ")" && --depth === 0) return code.slice(index, at + 1);
      else if (code[at] === "\n") break;
    }
    return text;
  }

  /** Each palette or literal colour utility `RAW_COLOR_PATTERN` reads in `code`, less those that
   *  name `transparent` or a system colour. */
  function* paletteUtilities(code: string): Iterable<RegExpExecArray> {
    for (const match of code.matchAll(PALETTE_UTILITY)) {
      if (!isColorUtilityMatch(match)) continue;
      const keyword = match.groups?.keyword?.toLowerCase();
      if (keyword === "transparent" || (keyword !== undefined && SYSTEM_COLOURS.has(keyword))) {
        continue;
      }
      if (/-transparent$/i.test(match[0])) continue;
      yield match;
    }
  }

  /** The offences of one source file, using the configured class modules and literal exemptions. */
  function scanSource(file: string, source: string): Scan {
    const { code, file: tree } = codeOf(source, file);
    const starts = lineStarts(code);
    const theme = THEME_FILES.has(file);
    const hit = (offset: number, text: string): Hit => ({
      ...(theme ? { declaration: declarationAt(tree, offset) } : {}),
      file,
      line: lineOf(starts, offset),
      text,
    });
    return {
      dark: Array.from(code.matchAll(DARK_VARIANT), (match) =>
        hit(match.index, tokenAround(code, match.index))
      ),
      literal: LITERAL_EXEMPT_FILES.has(file)
        ? []
        : Array.from(code.matchAll(LITERAL_COLOUR), (match) =>
            hit(match.index, literalAt(code, match))
          ),
      palette: theme
        ? Array.from(paletteUtilities(code), (match) =>
            hit(match.index, tokenAround(code, match.index))
          )
        : [],
    };
  }

  function groupBy<T>(items: readonly T[], keyOf: (item: T) => string): Map<string, T[]> {
    const groups = new Map<string, T[]>();
    for (const item of items) {
      const key = keyOf(item);
      groups.set(key, [...(groups.get(key) ?? []), item]);
    }
    return groups;
  }

  /**
   * One line per file that holds an offence of `kind`, with its count, and in a module of classes
   * one line more per declaration that holds one, with its count and each class and its line.
   * Elsewhere the file's line lists each offence and its line.
   */
  function report(kind: Kind, hits: readonly Hit[]): string[] {
    const lines: string[] = [];
    for (const [file, inFile] of groupBy(hits, ({ file }) => file)) {
      const listed = (some: readonly Hit[]): string =>
        some.map(({ line, text }) => `${line}:${text}`).join(" ");
      if (!THEME_FILES.has(file)) {
        lines.push(`${file}: ${counted(inFile.length, KIND_WORDS[kind])}: ${listed(inFile)}`);
        continue;
      }
      lines.push(`${file}: ${counted(inFile.length, KIND_WORDS[kind])}`);
      for (const [declaration, inDeclaration] of groupBy(inFile, (hit) => hit.declaration ?? "")) {
        lines.push(`${file} › ${declaration}: ${inDeclaration.length}: ${listed(inDeclaration)}`);
      }
    }
    return lines;
  }

  /** Prints the count of `kind` and each file's, which a passing run prints as 0. */
  function printCount(kind: Kind, scope: string, hits: readonly Hit[]): void {
    const files = [...groupBy(hits, ({ file }) => file)].map(
      ([file, inFile]) => `\n  ${file}: ${inFile.length}`
    );
    console.log(`${KIND_WORDS[kind][1]} ${scope}: ${hits.length}${files.join("")}`);
  }

  // ------------------------------------------------------------------------------------------
  // `styles.css`: a colour belongs to a token declaration.
  // ------------------------------------------------------------------------------------------

  const THEME_PRELUDE = /^@theme(?:\s+static)?$/;

  /** A literal colour of `styles.css` outside a token: the rule that holds it (its selector, and
   *  the at-rules around it), its line, its property and the colour. */
  interface CssHit {
    readonly line: number;
    readonly literal: string;
    readonly property: string;
    readonly selector: string;
  }

  function collapsed(text: string): string {
    return text.replace(/\s+/g, " ").trim();
  }

  /** The top-level blocks of `css`, each with the offset of its body in the whole sheet, which
   *  starts `offset` characters before `css`. */
  function locatedBlocks(css: string, offset: number) {
    let cursor = 0;
    return topLevelBlocks(css).map((block) => {
      const at = css.indexOf(block.body, cursor);
      cursor = at + block.body.length;
      return { ...block, offset: offset + at, prelude: collapsed(block.prelude) };
    });
  }

  /**
   * Each literal colour of the style sheet `css` that is not on a `--color-*` declaration directly
   * inside a top-level `@theme` or `@theme static` block, or directly inside the `:root` of a
   * top-level `@media (prefers-color-scheme: dark)` block. `findColors` reads each colour, so a data
   * URI under `mask` or `mask-image`, which paints alpha, is no colour here either.
   */
  function cssColourHits(css: string): CssHit[] {
    const starts = lineStarts(css);
    const hits: CssHit[] = [];
    const read = (
      selector: string,
      prelude: string,
      body: string,
      offset: number,
      isToken: (property: string) => boolean
    ): void => {
      const first = lineOf(starts, offset);
      for (const { line, literal, property } of findColors(`${prelude}{${body}}`)) {
        if (!isToken(property)) hits.push({ line: first + line - 1, literal, property, selector });
      }
    };
    const isColourToken = (property: string): boolean => property.startsWith("--color-");
    const isNone = (): boolean => false;
    const walk = (sheet: string, offset: number, around: readonly string[]): void => {
      for (const block of locatedBlocks(sheet, offset)) {
        const name = [...around, block.prelude].join(" { ") + " }".repeat(around.length);
        if (around.length === 0 && THEME_PRELUDE.test(block.prelude)) {
          read(name, block.prelude, block.body, block.offset, isColourToken);
        } else if (around.length === 0 && DARK_SCHEME_PRELUDE.test(block.prelude)) {
          for (const rule of locatedBlocks(block.body, block.offset)) {
            const ruleName = `${block.prelude} { ${rule.prelude} }`;
            const isToken = rule.prelude === ":root" ? isColourToken : isNone;
            read(ruleName, rule.prelude, rule.body, rule.offset, isToken);
          }
        } else if (block.prelude.startsWith("@") && topLevelBlocks(block.body).length > 0) {
          walk(block.body, block.offset, [...around, block.prelude]);
        } else {
          read(name, block.prelude, block.body, block.offset, isNone);
        }
      }
    };
    walk(css, 0, []);
    return hits;
  }

  function cssReport(hits: readonly CssHit[]): string[] {
    return hits.map(
      ({ line, literal, property, selector }) =>
        `styles.css:${line} ${selector}: ${property} ${literal}`
    );
  }

  // ------------------------------------------------------------------------------------------
  // Each offence of a module of classes is named by the declaration that holds it.
  // ------------------------------------------------------------------------------------------

  function kindCounts(scan: Scan): Readonly<Record<Kind, number>> {
    return { dark: scan.dark.length, literal: scan.literal.length, palette: scan.palette.length };
  }
  return { scanSource, report, printCount, cssColourHits, cssReport, groupBy, kindCounts };
}
export function tokenSourceFiles(app: DesignApp): string[] {
  return appSourceFiles(app).filter(
    (file) => !(app.exemptions.tokenExcludeRoots ?? []).some((root) => file.startsWith(`${root}/`))
  );
}
export function tokenInventory(app: DesignApp) {
  const checker = createTokenCheck({
    themeFiles: classModulePaths(app),
    literalFiles: [
      `${DESIGN_SOURCE}/theme/palette.ts`,
      `${DESIGN_SOURCE}/theme/tokens.ts`,
      ...(app.exemptions.literalFiles ?? []),
    ],
  });
  const files = tokenSourceFiles(app);
  const scans = files.map((file) => checker.scanSource(file, readSource(file)));
  return {
    ...checker,
    files,
    hits: {
      dark: scans.flatMap((s) => s.dark),
      literal: scans.flatMap((s) => s.literal),
      palette: scans.flatMap((s) => s.palette),
    },
  };
}

const designRequire = createRequire(import.meta.url);

async function undeclaredRoleFindings(
  app: DesignApp,
  files: readonly string[]
): Promise<Finding[]> {
  // Inventory-only imports must not load Tailwind or initialize its compiler.
  const { __unstable__loadDesignSystem } = await import("tailwindcss");
  const themes = stylesheetSources(app.stylesheet).flatMap(({ text }) =>
    topLevelBlocks(text)
      .filter(({ prelude }) => /^@theme(?:\s|$)/.test(prelude))
      .map(({ prelude, body }) => `${prelude} {${body}}`)
  );
  // Read the current declarations on every check: an app can change its stylesheet
  // between calls without changing its path.
  const utilitySystem = await __unstable__loadDesignSystem(
    [
      readFileSync(designRequire.resolve("tailwindcss/theme.css"), "utf8"),
      ...themes,
      "@theme { --color-design-check-probe: red; }",
    ].join("\n")
  );
  // Tailwind classifies overloaded roots such as text-* and border-*; a probe token
  // identifies colour-capable roots without a separate utility-name list.
  const colourRoots = new Map<string, boolean>();
  const validUtilities = new Map<string, boolean>();
  const classFiles = new Set(classModulePaths(app));
  const findings: Finding[] = [];
  for (const file of files) {
    const tree = ts.createSourceFile(file, readSource(file), ts.ScriptTarget.Latest, true);
    const seen = new Set<number>();
    const inspect = (node: ts.Node): void => {
      if (
        ts.isStringLiteralLike(node) &&
        !seen.has(node.pos) &&
        !(ts.isPropertyAssignment(node.parent) && node.parent.name === node) &&
        !(ts.isElementAccessExpression(node.parent) && node.parent.argumentExpression === node)
      ) {
        seen.add(node.pos);
        for (const token of node.text.split(/\s+/)) {
          const base = token.slice(token.lastIndexOf(":") + 1);
          let valid = validUtilities.get(base);
          if (valid === undefined) {
            valid = utilitySystem.candidatesToCss([base])[0] !== null;
            validUtilities.set(base, valid);
          }
          if (valid) continue;
          for (const candidate of utilitySystem.parseCandidate(base)) {
            if (candidate.kind !== "functional" || candidate.value?.kind !== "named") continue;
            let colour = colourRoots.get(candidate.root);
            if (colour === undefined) {
              colour = (
                utilitySystem.candidatesToCss([`${candidate.root}-design-check-probe`])[0] ?? ""
              ).includes("var(--color-design-check-probe)");
              colourRoots.set(candidate.root, colour);
            }
            if (!colour) continue;
            const line = tree.getLineAndCharacterOfPosition(node.getStart(tree)).line + 1;
            findings.push({ file, message: `${line}: undeclared colour token ${token}` });
            break;
          }
        }
      }
      ts.forEachChild(node, inspect);
    };
    if (classFiles.has(file)) inspect(tree);
    else {
      const visit = (node: ts.Node): void => {
        if (ts.isJsxAttribute(node) && node.name.getText(tree) === "className") inspect(node);
        else ts.forEachChild(node, visit);
      };
      visit(tree);
    }
  }
  return findings;
}
export async function checkThemeTokens(app: DesignApp): Promise<Finding[]> {
  const { files, hits, cssColourHits } = tokenInventory(app);
  const inputFiles = inputFileCount(app, files);
  console.log(
    `theme tokens: read ${inputFiles} app and ${files.length - inputFiles} shared source files; dark: ${hits.dark.length}, literal: ${hits.literal.length}, palette: ${hits.palette.length}`
  );
  return [
    ...minimumFinding(
      app.sourceRoots[0] ?? DESIGN_SOURCE,
      inputFiles,
      app.minimums.themeTokens,
      "source files"
    ),
    ...Object.entries(hits).flatMap(([kind, rows]) =>
      rows.map((hit) => ({
        file: hit.file,
        message: `${hit.line}: ${hit.declaration ?? relativeSource(app, hit.file)}: ${kind} ${hit.text}`,
      }))
    ),
    ...stylesheetSources(app.stylesheet).flatMap(({ path, text }) =>
      cssColourHits(text).map((hit) => ({
        file: path,
        message: `${hit.line}: ${hit.selector}: ${hit.property} ${hit.literal}`,
      }))
    ),
    ...(await undeclaredRoleFindings(app, files)),
  ];
}
