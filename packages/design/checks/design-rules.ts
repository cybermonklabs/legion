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

function checkTypedScripts(
  scripts: readonly SourceFile[],
  index: ScriptIndex,
  sourceRoot: string,
  rules: ReadonlyMap<string, DesignRule>,
  push: Push
): void {
  const typed = [...rules].filter(([, rule]) => rule.typedScript !== undefined);
  if (typed.length === 0 || scripts.length === 0) return;
  const program = index.program(sourceRoot);
  const checker = program.getTypeChecker();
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

function collector(loaded: ReadonlyMap<string, DesignRule>): {
  found: Map<string, DesignViolation>;
  push: Push;
} {
  const found = new Map<string, DesignViolation>();
  const push: Push = (violation) => {
    const text = violation.text.replace(/\s+/g, " ").trim();
    const key = JSON.stringify([violation.file, violation.line, text, violation.rule]);
    const says = loaded.get(violation.rule)?.says ?? MARK_SAYS;
    if (!found.has(key)) found.set(key, { ...violation, text, says });
  };
  return { found, push };
}

const scriptsOf = (files: readonly SourceFile[]) =>
  files.filter((file) => /\.[cm]?[jt]sx?$/.test(file.path));

type Marks = ReadonlyMap<string, Map<number, { rule: string | undefined; reasoned: boolean }>>;

function unreasonedMarks(files: readonly SourceFile[], push: Push): Marks {
  const marks = new Map(files.map((file) => [file.path, marksOf(file.text)]));
  for (const [file, byLine] of marks) {
    for (const [line, mark] of byLine) {
      if (!mark.reasoned)
        push({ file, line, text: `${MARK} ${mark.rule ?? ""}`.trim(), rule: MARK });
    }
  }
  return marks;
}

function judged(found: ReadonlyMap<string, DesignViolation>, marks: Marks): DesignViolation[] {
  const spent = new Set<string>();
  return [...found.values()].sort(byPlace).filter(({ file, line, rule }) => {
    const mark = marks.get(file)?.get(line - 1);
    const key = `${file}\0${line}`;
    if (mark?.reasoned !== true || mark.rule !== rule || spent.has(key)) return true;
    spent.add(key);
    return false;
  });
}

async function checkUntyped(
  files: readonly SourceFile[],
  scripts: readonly SourceFile[],
  index: ScriptIndex,
  theme: ThemeTokens,
  stylesheet: string,
  themeFiles: readonly string[],
  loaded: ReadonlyMap<string, DesignRule>,
  push: Push
): Promise<void> {
  await checkClasses(scripts, index, stylesheet, theme, loaded, push);
  for (const file of files.filter((each) => each.path.endsWith(".css"))) {
    checkStylesheet(file, themeFiles.includes(file.path), theme, loaded, push);
  }
  for (const file of scripts) checkScript(file, index, loaded, push);
}

/** Every rule: the classes, the stylesheets, the scripts and the rules that read types. */
export async function designViolations(
  files: readonly SourceFile[],
  theme: ThemeTokens,
  stylesheet: string,
  themeFiles: readonly string[] = [],
  sourceRoot = dirname(resolve(stylesheet))
): Promise<DesignViolation[]> {
  const loaded = await rules();
  const { found, push } = collector(loaded);
  const scripts = scriptsOf(files);
  const index = new ScriptIndex(scripts);
  await checkUntyped(files, scripts, index, theme, stylesheet, themeFiles, loaded, push);
  checkTypedScripts(scripts, index, resolve(sourceRoot), loaded, push);
  return judged(found, unreasonedMarks(files, push));
}

/**
 * The rules that read no type: the classes, the stylesheets and the script rules, and the marks.
 * A surface checks its own files with this; `typedViolations` checks a whole package.
 */
export async function untypedViolations(
  files: readonly SourceFile[],
  theme: ThemeTokens,
  stylesheet: string,
  themeFiles: readonly string[] = []
): Promise<DesignViolation[]> {
  const loaded = await rules();
  const { found, push } = collector(loaded);
  const scripts = scriptsOf(files);
  await checkUntyped(
    files,
    scripts,
    new ScriptIndex(scripts),
    theme,
    stylesheet,
    themeFiles,
    loaded,
    push
  );
  return judged(found, unreasonedMarks(files, push));
}

/**
 * The rules that read types, over the scripts of a whole package, which needs one TypeScript
 * program for every file it reads. A reasoned `design-allow` mark silences a finding here too.
 */
export async function typedViolations(
  files: readonly SourceFile[],
  sourceRoot: string
): Promise<DesignViolation[]> {
  const loaded = await rules();
  const { found, push } = collector(loaded);
  const scripts = scriptsOf(files);
  checkTypedScripts(scripts, new ScriptIndex(scripts), resolve(sourceRoot), loaded, push);
  return judged(found, new Map(files.map((file) => [file.path, marksOf(file.text)])));
}

function byPlace(a: DesignViolation, b: DesignViolation): number {
  return (
    Number(a.file > b.file) - Number(a.file < b.file) ||
    a.line - b.line ||
    Number(a.rule > b.rule) - Number(a.rule < b.rule)
  );
}
