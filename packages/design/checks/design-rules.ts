import { readdirSync } from "node:fs";
import { basename, dirname, extname, join } from "node:path";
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
import type { DesignRule, RuleDeclaration } from "./rule";
import type { SourceFile } from "./source";
import { styleWrites } from "./style-writes";
import type { ThemeTokens } from "./theme-tokens";
import { parseScript } from "./typescript";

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

/** The mark that silences the findings of one rule on the line below it, with its reason. */
const MARK = "design-allow";
const MARK_SAYS = "a design-allow mark gives its reason: `design-allow <rule>: <reason>`";
const MARK_TEXT = /(?:\/\/|\/\*)\s*design-allow\b(.*)$/;

/** Each mark of `text` by its line: the rule it names, and whether it gives a reason, which holds a
 *  letter or a digit. A mark with no `<rule>:` gives no reason. */
function marksOf(text: string): Map<number, { rule: string | undefined; reasoned: boolean }> {
  const marks = new Map<number, { rule: string | undefined; reasoned: boolean }>();
  for (const [index, line] of text.split("\n").entries()) {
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

const SKIPPED = /^@(keyframes|property)\b/;
const COLOR_MIX = /^@supports \(color: color-mix\(/;

/** Whether the rules skip a declaration: in `@keyframes` or `@property`, or, of compiled CSS,
 *  Tailwind's own `@layer properties` block. */
function skipped({ property, context }: CssDeclaration, fromClass: boolean): boolean {
  return (
    context.some((prelude) => SKIPPED.test(prelude)) ||
    (fromClass &&
      context[0] === "@layer properties" &&
      context.at(-1) === "*, ::before, ::after, ::backdrop" &&
      property.startsWith("--tw-"))
  );
}

/** A token's definition: a custom property a stylesheet sets in `@theme` or on `:root`, the
 *  layer that defines the values every other place names. */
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
 *  class compiles to its value in the build and emits no theme. */
async function checkClasses(
  scripts: readonly SourceFile[],
  stylesheet: string,
  tokens: ThemeTokens,
  rules: ReadonlyMap<string, DesignRule>,
  push: Push
): Promise<void> {
  const scanner = new Scanner({ sources: [] });
  const classes = new Map<string, { file: string; line: number }[]>();
  for (const file of scripts) {
    const lineOf = lineIndex(file.text);
    const scanned = scanner.getCandidatesWithPositions({
      content: file.text,
      extension: extname(file.path).slice(1),
    });
    for (const { candidate, position } of scanned) {
      const where = classes.get(candidate) ?? [];
      if (where.length === 0) classes.set(candidate, where);
      where.push({ file: file.path, line: lineOf(position) });
    }
  }
  const input = `@import ${JSON.stringify(stylesheet)} reference;\n@tailwind utilities;`;
  const compiler = await compile(input, { base: dirname(stylesheet), onDependency: () => {} });
  const compiled = parseCss(compiler.build([...classes.keys()])).declarations.flatMap(
    (declaration) => {
      // Only the scanned classes' own: the stylesheet's `@source inline` may add classes of its own.
      const name = sourceClass(declaration.context, classes);
      return name === undefined || skipped(declaration, true) ? [] : [{ declaration, name }];
    }
  );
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
    const ruled: RuleDeclaration = {
      property: declaration.property,
      value: utilityOf(name).includes("[")
        ? declaration.value
        : withoutFallbacks(declaration.value),
      context: declaration.context,
      className: name,
    };
    for (const [rule, { declaration: breaks }] of rules) {
      if (breaks?.(ruled, tokens) !== true) continue;
      for (const { file, line } of classes.get(name) ?? []) push({ file, line, text: name, rule });
    }
  }
}

/** Checks each declaration and each `;` at-rule of a stylesheet. */
function checkStylesheet(
  file: SourceFile,
  tokens: ThemeTokens,
  rules: ReadonlyMap<string, DesignRule>,
  push: Push
): void {
  const parsed = parseCss(file.text);
  for (const declaration of parsed.declarations) {
    if (skipped(declaration, false) || definesToken(declaration)) continue;
    const ruled: RuleDeclaration = { ...declaration, className: undefined };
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
function checkScript(file: SourceFile, rules: ReadonlyMap<string, DesignRule>, push: Push): void {
  const source = parseScript(file.path, file.text);
  const lineOf = (node: ts.Node) =>
    source.getLineAndCharacterOfPosition(node.getStart(source)).line + 1;
  const scriptRules = [...rules].filter(([, rule]) => rule.script !== undefined);
  const styleRules = [...rules].filter(([, rule]) => rule.styleWrite !== undefined);
  const visit = (node: ts.Node) => {
    for (const [rule, { script }] of scriptRules) {
      for (const { at, text } of script?.(node) ?? []) {
        push({ file: file.path, line: lineOf(at), text, rule });
      }
    }
    if (styleRules.length > 0) {
      styleWrites(node, (at, text, sets) => {
        for (const [rule, { styleWrite }] of styleRules) {
          if (styleWrite?.(text, sets) === true) {
            push({ file: file.path, line: lineOf(at), text, rule });
          }
        }
      });
    }
    ts.forEachChild(node, visit);
  };
  visit(source);
}

/**
 * Every finding of the design rules in `files`: each class the scripts hold, compiled against
 * `stylesheet` (the path of the app's stylesheet, whose imports resolve from its directory); each
 * declaration and `@apply` of the stylesheets; and each script's elements and style writes.
 * `theme` names the tokens a value may read. A `design-allow <rule>: <reason>` mark on the line
 * above a finding silences that rule's findings on that line; a mark with no reason silences
 * nothing and is a finding of its own.
 */
export async function designViolations(
  files: readonly SourceFile[],
  theme: ThemeTokens,
  stylesheet: string
): Promise<DesignViolation[]> {
  const loaded = await rules();
  const found = new Map<string, DesignViolation>();
  const push: Push = (violation) => {
    const key = JSON.stringify([violation.file, violation.line, violation.text, violation.rule]);
    const says = loaded.get(violation.rule)?.says ?? MARK_SAYS;
    if (!found.has(key)) found.set(key, { ...violation, says });
  };
  const scripts = files.filter((file) => /\.[cm]?[jt]sx?$/.test(file.path));
  await checkClasses(scripts, stylesheet, theme, loaded, push);
  for (const file of files.filter((each) => each.path.endsWith(".css"))) {
    checkStylesheet(file, theme, loaded, push);
  }
  for (const file of scripts) checkScript(file, loaded, push);

  const marks = new Map(files.map((file) => [file.path, marksOf(file.text)]));
  for (const [file, byLine] of marks) {
    for (const [line, mark] of byLine) {
      if (!mark.reasoned)
        push({ file, line, text: `${MARK} ${mark.rule ?? ""}`.trim(), rule: MARK });
    }
  }
  return [...found.values()]
    .filter(({ file, line, rule }) => {
      const mark = marks.get(file)?.get(line - 1);
      return !(mark?.reasoned === true && mark.rule === rule);
    })
    .sort(
      (a, b) =>
        Number(a.file > b.file) - Number(a.file < b.file) ||
        a.line - b.line ||
        Number(a.rule > b.rule) - Number(a.rule < b.rule)
    );
}
