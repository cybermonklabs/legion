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

/** A class that compiles only against a theme, as every app's stylesheet gives one, which shows
 *  that the stylesheet gives the classes their utilities. */
const SENTINEL = "p-4";

/** One finding: the file and line it stands at, the class or text that breaks the rule, the
 *  rule's name and what the rule asks for. */
export interface DesignViolation {
  readonly file: string;
  readonly line: number;
  readonly text: string;
  readonly rule: string;
  readonly says: string;
}

const RULES_DIRECTORY = join(import.meta.dir, "rules");

let loading: Promise<ReadonlyMap<string, DesignRule>> | undefined;

/** The rules by name: each `.ts` file of rules/, whose default export is the rule. Reading the
 *  directory lets a change that adds a rule touch no other file. */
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

/** The names of the rules, in the order of their files' names. */
export async function designRuleNames(): Promise<string[]> {
  return [...(await rules()).keys()];
}

/** The mark that silences one finding of one rule on the line below it, with its reason. */
const MARK = "design-allow";
const MARK_SAYS = "a design-allow mark gives its reason: `design-allow <rule>: <reason>`";
/** A comment that starts its line, as `//`, `/*` or JSX's `{/*` writes it, and holds the mark. */
const MARK_TEXT = /^\s*\{?\s*(?:\/\/|\/\*)\s*design-allow\b(.*)$/;

/** Each mark of `text` by its line: the rule it names, and whether it gives a reason, which holds a
 *  letter or a digit. A mark with no `<rule>:` gives no reason. */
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

/** Whether the rules skip a declaration: in `@property`, or a `@font-face` descriptor, or, of
 *  compiled CSS, Tailwind's own `@layer properties` block. */
function skipped({ property, context }: CssDeclaration, fromClass: boolean): boolean {
  return (
    context.some((prelude) => SKIPPED.test(prelude)) ||
    (fromClass &&
      context[0] === "@layer properties" &&
      context.at(-1) === "*, ::before, ::after, ::backdrop" &&
      property.startsWith("--tw-"))
  );
}

/** A token's definition: a custom property the theme sets in `@theme` or on `:root`, the layer
 *  that defines the values every other place names. Only a stylesheet of the theme defines one. */
const definesToken = ({ property, context }: CssDeclaration) =>
  property.startsWith("--") &&
  (context.some((prelude) => prelude.startsWith("@theme")) || context.at(-1) === ":root");

const CLASS_NAME = new RegExp(String.raw`\.((?:${ESCAPE}|[\w-])+)`, "g");

/** The class a compiled declaration came from: of the scanned classes the innermost selector that
 *  names one names, the longest. A variant's class holds the class its variant names, so
 *  `.group .\[\.group_\&\]\:\!border-l-0` is `[.group_&]:!border-l-0`'s, not `group`'s. */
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

/** The line of an index into `text` (Oxide gives string indexes, not bytes). */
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

/** Compiles every class the scripts hold with Tailwind against `stylesheet`, as the build does,
 *  and checks each declaration a class compiles to. The stylesheet comes in as a reference, so a
 *  class compiles to its value in the build and emits no theme. A candidate in a comment or in a
 *  string of SVG path data draws nothing, so it is no class. */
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
  // A stylesheet that gives the classes no utility would leave every class rule silent, which reads
  // as clean: one class every Tailwind theme compiles must compile.
  if (!built.includes(`.${SENTINEL} {`)) {
    throw new Error(
      `UNKNOWN: ${stylesheet} compiled no utility for the class ${SENTINEL}, so no class could be judged; it must import tailwindcss`
    );
  }
  const compiled = parseCss(built).declarations.flatMap((declaration) => {
    // Only the scanned classes' own: the stylesheet's `@source inline` may add classes of its own.
    const name = sourceClass(declaration.context, classes);
    return name === undefined || skipped(declaration, true) ? [] : [{ declaration, name }];
  });
  // An opacity modifier (`bg-surface/50`) compiles to a `color-mix()` of the token inside
  // `@supports`, and before it to the same property with the theme's value written out, for a
  // browser with no `color-mix()`: that one is the theme's text, not the class's.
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
    // An arbitrary value or property (`p-[13px]`, `bg-(--x,#f00)`, `[padding:13px]`) is the
    // class's own text, fallbacks and all; a theme key's fallback is the theme's.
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

/** Checks each declaration and each `;` at-rule of a stylesheet; one of the theme's defines its
 *  tokens freely. */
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

/** Walks a script once, handing each node to every script rule and each style write it makes to
 *  every style rule. */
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

/** Runs typed rules on the input scripts. A finding can refer to a declaration in another input,
 *  but not to a file the compiler only loaded to resolve an import. */
function checkTypedScripts(
  scripts: readonly SourceFile[],
  index: ScriptIndex,
  sourceRoot: string,
  rules: ReadonlyMap<string, DesignRule>,
  push: Push
): void {
  const typed = [...rules].filter(([, rule]) => rule.typedScript !== undefined);
  if (typed.length === 0 || scripts.length === 0) return;
  const paths = new Map(scripts.map(({ path }) => [resolve(sourceRoot, path), path]));
  const program = index.program(sourceRoot);
  const checker = program.getTypeChecker();
  for (const absolute of paths.keys()) {
    const source = program.getSourceFile(absolute);
    if (source === undefined || source.isDeclarationFile) continue;
    for (const [rule, { typedScript }] of typed) {
      for (const { at, text } of typedScript?.(source, checker) ?? []) {
        const declarationFile = at.getSourceFile();
        const file = paths.get(declarationFile.fileName);
        if (file === undefined) continue;
        const position = at.getStart(declarationFile);
        const line = declarationFile.getLineAndCharacterOfPosition(position).line + 1;
        push({ file, line, text, rule });
      }
    }
  }
}

/**
 * Every finding of the design rules in `files`: each class the scripts hold, compiled against
 * `stylesheet` (the path of the app's stylesheet, whose imports resolve from its directory); each
 * declaration and `@apply` of the stylesheets; and each script's elements and style writes.
 * `theme` names the tokens a value may read; the stylesheets of `themeFiles`, paths as `files`
 * gives them, define the theme's tokens, which no other file may.
 * `sourceRoot` anchors relative script paths for resolving TypeScript imports. A comment
 * `design-allow <rule>: <reason>` that starts the line above a finding silences one finding of
 * that rule on that line; a mark with no reason silences nothing and is a finding of its own.
 */
export async function designViolations(
  files: readonly SourceFile[],
  theme: ThemeTokens,
  stylesheet: string,
  themeFiles: readonly string[] = [],
  sourceRoot = dirname(resolve(stylesheet))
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
  await checkClasses(scripts, index, stylesheet, theme, loaded, push);
  for (const file of files.filter((each) => each.path.endsWith(".css"))) {
    checkStylesheet(file, themeFiles.includes(file.path), theme, loaded, push);
  }
  for (const file of scripts) checkScript(file, index, loaded, push);
  checkTypedScripts(scripts, index, resolve(sourceRoot), loaded, push);

  const marks = new Map(files.map((file) => [file.path, marksOf(file.text)]));
  for (const [file, byLine] of marks) {
    for (const [line, mark] of byLine) {
      if (!mark.reasoned)
        push({ file, line, text: `${MARK} ${mark.rule ?? ""}`.trim(), rule: MARK });
    }
  }
  // Each reasoned mark silences the first finding of its rule on the line below it, once.
  const spent = new Set<string>();
  return [...found.values()].sort(byPlace).filter(({ file, line, rule }) => {
    const mark = marks.get(file)?.get(line - 1);
    const key = `${file}\0${line}`;
    if (mark?.reasoned !== true || mark.rule !== rule || spent.has(key)) return true;
    spent.add(key);
    return false;
  });
}

/** Findings in the order of their files, lines and rules. */
function byPlace(a: DesignViolation, b: DesignViolation): number {
  return (
    Number(a.file > b.file) - Number(a.file < b.file) ||
    a.line - b.line ||
    Number(a.rule > b.rule) - Number(a.rule < b.rule)
  );
}
