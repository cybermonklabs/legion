import { readdirSync } from "node:fs";
import { basename, dirname, extname, join, resolve } from "node:path";
import { compile } from "@tailwindcss/node";
import { Scanner } from "@tailwindcss/oxide";
import ts from "typescript";

import { utilityOf } from "./class-words";
import {
  type CssDeclaration,
  declarationText,
  ESCAPE,
  parseCss,
  unescapeCss,
  withoutFallbacks,
} from "./css";
import { isDesignValue } from "./design-value";
import { inertRanges, within } from "./inert-text";
import type { DesignRule, RuleDeclaration } from "./rule";
import { ScriptIndex } from "./script-index";
import type { SourceFile } from "./source";
import { styleAliases, styleWrites } from "./style-writes";
import type { ThemeTokens } from "./theme-tokens";

const SENTINEL = "p-4";

export interface DesignViolation {
  readonly file: string;
  readonly line: number;
  readonly text: string;
  readonly rule: string;
  readonly says: string;
}

const RULES_DIRECTORY = join(import.meta.dir, "rules");

let loading: Promise<ReadonlyMap<string, DesignRule>> | undefined;

function rules(): Promise<ReadonlyMap<string, DesignRule>> {
  loading ??= (async () => {
    const names = readdirSync(RULES_DIRECTORY)
      .filter((file) => file.endsWith(".ts") && !file.endsWith(".d.ts"))
      .sort()
      .map((file) => basename(file, ".ts"));
    const loaded = await Promise.all(
      names.map(async (name) => {
        const module: { default?: DesignRule } = await import(join(RULES_DIRECTORY, `${name}.ts`));
        if (typeof module.default?.says !== "string") {
          throw new Error(`rules/${name}.ts exports no design rule`);
        }
        return [name, module.default] as const;
      })
    );
    return new Map(loaded);
  })();
  return loading;
}

export async function designRuleNames(): Promise<string[]> {
  return [...(await rules()).keys()];
}

const MARK = "design-allow";
const MARK_SAYS = "a design-allow mark gives its reason: `design-allow <rule>: <reason>`";
const MARK_TEXT = /^\s*\{?\s*(?:\/\/|\/\*)\s*design-allow\b(.*)$/;

function marksOf(text: string): Map<number, { rule: string | undefined; reasoned: boolean }> {
  const marks = new Map<number, { rule: string | undefined; reasoned: boolean }>();
  for (const [index, line] of text.replaceAll("\r", "").split("\n").entries()) {
    const rest = MARK_TEXT.exec(line)?.[1];
    if (rest === undefined) continue;
    const named = /^\s+([\w-]+)\s*:(.*)$/.exec(rest.replace(/\*\/\s*\}?\s*$/, ""));
    marks.set(index + 1, {
      rule: named?.[1],
      reasoned: named !== null && /[\p{L}\p{N}]/u.test(named[2] ?? ""),
    });
  }
  return marks;
}

const SKIPPED = /^@(property|font-face)\b/;
const COLOR_MIX = /^@supports \(color: color-mix\(/;

function skipped({ property, context }: CssDeclaration, fromClass: boolean): boolean {
  return (
    context.some((prelude) => SKIPPED.test(prelude)) ||
    (fromClass &&
      context[0] === "@layer properties" &&
      context.at(-1) === "*, ::before, ::after, ::backdrop" &&
      property.startsWith("--tw-"))
  );
}

const definesToken = ({ property, context }: CssDeclaration) =>
  property.startsWith("--") &&
  (context.some((prelude) => prelude.startsWith("@theme")) || context.at(-1) === ":root");

const CLASS_NAME = new RegExp(String.raw`\.((?:${ESCAPE}|[\w-])+)`, "g");

function sourceClass(
  context: readonly string[],
  classes: ReadonlyMap<string, unknown>
): string | undefined {
  for (const prelude of [...context].reverse()) {
    const [longest] = [...prelude.matchAll(CLASS_NAME)]
      .map((match) => unescapeCss(match[1] as string))
      .filter((name) => classes.has(name))
      .sort((a, b) => b.length - a.length);
    if (longest !== undefined) return longest;
  }
  return undefined;
}

function lineIndex(text: string): (position: number) => number {
  const starts = [0];
  for (let at = text.indexOf("\n"); at !== -1; at = text.indexOf("\n", at + 1)) starts.push(at + 1);
  return (position) => {
    let low = 0;
    let high = starts.length - 1;
    while (low < high) {
      const middle = (low + high + 1) >> 1;
      if ((starts[middle] as number) <= position) low = middle;
      else high = middle - 1;
    }
    return low + 1;
  };
}

type Push = (violation: Omit<DesignViolation, "says">) => void;

async function checkClasses(
  scripts: readonly SourceFile[],
  index: ScriptIndex,
  stylesheet: string,
  tokens: ThemeTokens,
  rules: ReadonlyMap<string, DesignRule>,
  push: Push
): Promise<void> {
  const scanner = new Scanner({ sources: [] });
  const classes = new Map<string, { file: string; line: number }[]>();
  for (const file of scripts) {
    const lineOf = lineIndex(file.text);
    const source = index.source(file.path);
    const inert = source === undefined ? [] : inertRanges(source);
    const scanned = scanner.getCandidatesWithPositions({
      content: file.text,
      extension: extname(file.path).slice(1),
    });
    for (const { candidate, position } of scanned) {
      if (within(inert, position)) continue;
      const where = classes.get(candidate) ?? [];
      if (where.length === 0) classes.set(candidate, where);
      where.push({ file: file.path, line: lineOf(position) });
    }
  }
  const input = `@import ${JSON.stringify(stylesheet)} reference;\n@tailwind utilities;`;
  const compiler = await compile(input, { base: dirname(stylesheet), onDependency: () => {} });
  const built = compiler.build([...classes.keys(), SENTINEL]);
  if (!built.includes(`.${SENTINEL} {`)) {
    throw new Error(
      `UNKNOWN: ${stylesheet} compiled no utility for the class ${SENTINEL}, so no class could be judged; it must import tailwindcss`
    );
  }
  const compiled = parseCss(built).declarations.flatMap((declaration) => {
    const name = sourceClass(declaration.context, classes);
    return name === undefined || skipped(declaration, true) ? [] : [{ declaration, name }];
  });
  const mixed = new Set(
    compiled
      .filter(({ declaration }) => declaration.context.some((prelude) => COLOR_MIX.test(prelude)))
      .map(({ declaration, name }) => `${name}\0${declaration.property}`)
  );
  for (const { declaration, name } of compiled) {
    if (
      mixed.has(`${name}\0${declaration.property}`) &&
      !declaration.context.some((prelude) => COLOR_MIX.test(prelude))
    ) {
      continue;
    }
    const ruled: RuleDeclaration = {
      property: declaration.property,
      value: /[[(]/.test(utilityOf(name)) ? declaration.value : withoutFallbacks(declaration.value),
      context: declaration.context,
      className: name,
      source: "class",
    };
    for (const [rule, { declaration: breaks }] of rules) {
      if (breaks?.(ruled, tokens) !== true) continue;
      for (const { file, line } of classes.get(name) ?? []) push({ file, line, text: name, rule });
    }
  }
}

function checkStylesheet(
  file: SourceFile,
  isTheme: boolean,
  tokens: ThemeTokens,
  rules: ReadonlyMap<string, DesignRule>,
  push: Push
): void {
  const parsed = parseCss(file.text);
  for (const declaration of parsed.declarations) {
    if (skipped(declaration, false) || (isTheme && definesToken(declaration))) continue;
    const ruled: RuleDeclaration = {
      ...declaration,
      className: undefined,
      source: isTheme ? "theme" : "stylesheet",
    };
    for (const [rule, { declaration: breaks }] of rules) {
      if (breaks?.(ruled, tokens) === true) {
        push({ file: file.path, line: declaration.line, text: declarationText(declaration), rule });
      }
    }
  }
  for (const statement of parsed.statements) {
    for (const [rule, { statement: breaks }] of rules) {
      if (breaks?.(statement) === true) {
        push({
          file: file.path,
          line: statement.line,
          text: `@${statement.name} ${statement.prelude}`,
          rule,
        });
      }
    }
  }
}

function checkScript(
  file: SourceFile,
  scripts: ScriptIndex,
  rules: ReadonlyMap<string, DesignRule>,
  push: Push
): void {
  const source = scripts.source(file.path);
  if (source === undefined) throw new Error(`${file.path} is no script of this run`);
  const lineOf = (node: ts.Node) =>
    source.getLineAndCharacterOfPosition(node.getStart(source)).line + 1;
  const scriptRules = [...rules].filter(([, rule]) => rule.script !== undefined);
  const styleRules = [...rules].filter(([, rule]) => rule.styleWrite !== undefined);
  const aliases = styleAliases(source);
  const visit = (node: ts.Node) => {
    for (const [rule, { script }] of scriptRules) {
      for (const { at, text } of script?.(node) ?? []) {
        push({ file: file.path, line: lineOf(at), text, rule });
      }
    }
    if (styleRules.length > 0) {
      styleWrites(
        node,
        (at, text, sets, value) => {
          const design = value === undefined || isDesignValue(value, scripts);
          for (const [rule, { styleWrite }] of styleRules) {
            if (styleWrite?.(text, sets, design) === true) {
              push({ file: file.path, line: lineOf(at), text, rule });
            }
          }
        },
        aliases
      );
    }
    ts.forEachChild(node, visit);
  };
  visit(source);
}

/**
 * Builtin modules have no file to resolve, and an asset or a query import (`?raw`) is no script;
 * the checker reads each without types here.
 */
const UNTYPED_IMPORT =
  /^(?:node|bun):|\?|\.(?:css|json|svg|png|jpe?g|gif|webp|avif|ico|woff2?|ttf|html|md|txt|wasm)$/;

/**
 * The imports of the program's own scripts that do not resolve. The checker reads each of them as
 * `any`, so a typed rule finds nothing that depends on it.
 */
function unresolvedImports(program: ts.Program, checker: ts.TypeChecker): string[] {
  const unresolved: string[] = [];
  for (const source of program.getSourceFiles()) {
    if (source.isDeclarationFile || source.fileName.includes("/node_modules/")) continue;
    for (const statement of source.statements) {
      const specifier =
        ts.isImportDeclaration(statement) || ts.isExportDeclaration(statement)
          ? statement.moduleSpecifier
          : undefined;
      if (specifier === undefined || !ts.isStringLiteral(specifier)) continue;
      if (UNTYPED_IMPORT.test(specifier.text)) continue;
      if (checker.getSymbolAtLocation(specifier) === undefined) {
        unresolved.push(`${specifier.text} (from ${source.fileName})`);
      }
    }
  }
  return unresolved;
}

function checkTypedScripts(
  scripts: readonly SourceFile[],
  index: ScriptIndex,
  sourceRoot: string,
  rules: ReadonlyMap<string, DesignRule>,
  push: Push,
  requireResolved: boolean
): void {
  const typed = [...rules].filter(([, rule]) => rule.typedScript !== undefined);
  if (typed.length === 0 || scripts.length === 0) return;
  const program = index.program(sourceRoot);
  const checker = program.getTypeChecker();
  if (requireResolved) {
    const unresolved = unresolvedImports(program, checker);
    if (unresolved.length > 0) {
      throw new Error(
        `UNKNOWN: the typed design rules cannot resolve ${unresolved.join(", ")}, so the checker reads those imports as any and the rules find nothing that depends on them`
      );
    }
  }
  for (const { path: file } of scripts) {
    const source = program.getSourceFile(resolve(sourceRoot, file));
    if (source === undefined || source.isDeclarationFile) continue;
    for (const [rule, { typedScript }] of typed) {
      for (const { at, text } of typedScript?.(source, checker) ?? []) {
        if (at.getSourceFile() !== source) continue;
        const position = at.getStart(source);
        const line = source.getLineAndCharacterOfPosition(position).line + 1;
        push({ file, line, text, rule });
      }
    }
  }
}

/** Which rules a run checks: those that read the text alone, those that need the checker, or both. */
interface Checked {
  readonly untyped?: {
    readonly theme: ThemeTokens;
    readonly stylesheet: string;
    readonly themeFiles: readonly string[];
  };
  readonly typed?: { readonly sourceRoot: string; readonly requireResolved: boolean };
}

async function violations(
  files: readonly SourceFile[],
  checked: Checked
): Promise<DesignViolation[]> {
  const loaded = await rules();
  const found = new Map<string, DesignViolation>();
  const push: Push = (violation) => {
    const text = violation.text.replace(/\s+/g, " ").trim();
    const key = JSON.stringify([violation.file, violation.line, text, violation.rule]);
    const says = loaded.get(violation.rule)?.says ?? MARK_SAYS;
    if (!found.has(key)) found.set(key, { ...violation, text, says });
  };
  const scripts = files.filter((file) => /\.[cm]?[jt]sx?$/.test(file.path));
  const index = new ScriptIndex(scripts);
  const marks = new Map(files.map((file) => [file.path, marksOf(file.text)]));
  if (checked.untyped !== undefined) {
    const { theme, stylesheet, themeFiles } = checked.untyped;
    await checkClasses(scripts, index, stylesheet, theme, loaded, push);
    for (const file of files.filter((each) => each.path.endsWith(".css"))) {
      checkStylesheet(file, themeFiles.includes(file.path), theme, loaded, push);
    }
    for (const file of scripts) checkScript(file, index, loaded, push);
    // A mark without its reason is the text's fault, so only the run of the text rules reports it.
    for (const [file, byLine] of marks) {
      for (const [line, mark] of byLine) {
        if (!mark.reasoned)
          push({ file, line, text: `${MARK} ${mark.rule ?? ""}`.trim(), rule: MARK });
      }
    }
  }
  if (checked.typed !== undefined) {
    const { sourceRoot, requireResolved } = checked.typed;
    checkTypedScripts(scripts, index, resolve(sourceRoot), loaded, push, requireResolved);
  }

  const spent = new Set<string>();
  return [...found.values()].sort(byPlace).filter(({ file, line, rule }) => {
    const mark = marks.get(file)?.get(line - 1);
    const key = `${file}\0${line}`;
    if (mark?.reasoned !== true || mark.rule !== rule || spent.has(key)) return true;
    spent.add(key);
    return false;
  });
}

/** Every design rule over `files`: the rules that read the text and those that need the checker. */
export function designViolations(
  files: readonly SourceFile[],
  theme: ThemeTokens,
  stylesheet: string,
  themeFiles: readonly string[] = [],
  sourceRoot = dirname(resolve(stylesheet))
): Promise<DesignViolation[]> {
  return violations(files, {
    untyped: { theme, stylesheet, themeFiles },
    typed: { sourceRoot, requireResolved: false },
  });
}

/**
 * The design rules that read the text alone. A consumer in `consumers.ts` checks its components
 * with these; the rules that need the checker run over every consumer's components in this
 * package's own test (`typedDesignViolations`).
 */
export function untypedDesignViolations(
  files: readonly SourceFile[],
  theme: ThemeTokens,
  stylesheet: string,
  themeFiles: readonly string[] = []
): Promise<DesignViolation[]> {
  return violations(files, { untyped: { theme, stylesheet, themeFiles } });
}

/**
 * The design rules that need TypeScript's checker, over `files` in one program, so the libraries
 * they share are read once. It throws when an import of a script in the program, outside
 * node_modules, does not resolve: the checker would read it as `any`, and the rules would find
 * nothing that depends on it.
 */
export function typedDesignViolations(
  files: readonly SourceFile[],
  sourceRoot: string
): Promise<DesignViolation[]> {
  return violations(files, { typed: { sourceRoot, requireResolved: true } });
}

function byPlace(a: DesignViolation, b: DesignViolation): number {
  return (
    Number(a.file > b.file) - Number(a.file < b.file) ||
    a.line - b.line ||
    Number(a.rule > b.rule) - Number(a.rule < b.rule)
  );
}
