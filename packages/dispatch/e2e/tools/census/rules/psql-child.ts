/** Job: Playwright and bun test run a row that starts a psql of its own against the database
 *  and cannot say which rows do, so this rule names each psql child in e2e.
 *
 *  In a code file of `e2e`, an item is any call (other than a test, a describe or an `expect`
 *  assertion) that starts the program `psql`, whatever the helper:
 *
 *  - a call of `spawn`, `spawnSync`, `execFile` or `execFileSync` (bare, of a module, or
 *    `Bun.spawn` and `Bun.spawnSync`), or of a `const` that binds `promisify` of one of them,
 *    whose command is `psql` or ends in `/psql` (as its first argument, as the first word of its
 *    argv array, or as the `cmd` of its options, past `env` and other prefix commands);
 *  - a call of any export of `node:child_process` or `child_process` (under any local name or
 *    namespace, or through `promisify`) whose first argument is a command line one of whose
 *    commands (`commandsOf`) is `psql`;
 *  - any call that passes an argv list (an array literal, directly or through `const`s, whose
 *    command by `commandOf` is `psql`) or a command line whose program is `psql` (a string or
 *    template literal, directly or through `const`s, other than the bare word `"psql"` alone, one
 *    of whose commands is `psql`) in any argument or any property of an options object;
 *  - a `$` template of Bun's shell one of whose commands is `psql`.
 *
 *  Its content is the call's or template's text. In a shell file under `e2e`, an item is a
 *  command line (`shellParts`) one of whose commands (`commandsOf`) is `psql`; its content is the
 *  line. A comment and `psql` as an argument (`require_commands psql`) are none. The rule skips
 *  `e2e/__recordings__`.
 */

import * as ts from "typescript";

import { isE2eOutsideRecordings } from "../files";
import {
  calleeName,
  commandOf,
  commandsOf,
  forEachNode,
  importOf,
  isCodeFile,
  isDescribeCall,
  isShellFile,
  literalText,
  namesTest,
  oneLine,
  parseCode,
  perFile,
  type Rule,
  resolveConst,
  shellParts,
  withoutWrappers,
} from "../rule";

const spawners = new Set(["spawn", "spawnSync", "execFile", "execFileSync"]);
const childModules = new Set(["node:child_process", "child_process"]);
/** How many `const` names deep a callee or a command is followed. */
const constSteps = 3;

/** The name a spawner is called by: `spawn` for `spawn` and for `Bun.spawn`. */
function spawnerName(callee: ts.Expression): string | undefined {
  const at = withoutWrappers(callee);
  if (ts.isIdentifier(at)) return at.text;
  return ts.isPropertyAccessExpression(at) ? at.name.text : undefined;
}

/** The function a name bound to `promisify` of it calls (`execFile` for `execFileAsync` of
 *  `const execFileAsync = promisify(execFile)`); nothing for any other callee. */
function promisified(callee: ts.Expression): ts.Expression | undefined {
  if (!ts.isIdentifier(callee)) return undefined;
  const value = resolveConst(callee, constSteps);
  if (!ts.isCallExpression(value) || calleeName(value) !== "promisify") return undefined;
  return value.arguments[0];
}

/** Whether a call is `expect(…)` or a matcher on it (`expect(x).toEqual(…)`), which asserts on
 *  values and starts no child. */
function isExpectCall(call: ts.CallExpression): boolean {
  let at: ts.Expression = withoutWrappers(call.expression);
  while (ts.isPropertyAccessExpression(at)) {
    at = withoutWrappers(at.expression);
    if (ts.isCallExpression(at)) at = withoutWrappers(at.expression);
  }
  return ts.isIdentifier(at) && at.text === "expect";
}

/** A word of a command as the file writes it: a literal, or a template's text after its last
 *  substitution (`${dir}/psql` ends in `/psql`); nothing for a word the file does not spell. */
export function commandWordOf(expression: ts.Expression): string | undefined {
  const at = resolveConst(expression, constSteps);
  const text = literalText(at);
  if (text !== undefined) return text;
  if (!ts.isTemplateExpression(at)) return undefined;
  const tail = at.templateSpans.at(-1)?.literal.text;
  return tail === undefined || tail === "" ? undefined : `…${tail}`;
}

/** A template's text, each substitution standing as one word the file does not spell. */
export function templateText(template: ts.TemplateLiteral): string {
  if (ts.isNoSubstitutionTemplateLiteral(template)) return template.text;
  return (
    template.head.text + template.templateSpans.map((span) => `…${span.literal.text}`).join("")
  );
}

/** Whether a command line runs `psql`: one of its commands (`commandsOf`) is named so. */
export function runsPsql(line: string): boolean {
  return commandsOf(line).some(({ name }) => name === "psql");
}

export type PsqlCommandLine = {
  readonly node: ts.StringLiteral | ts.TemplateLiteral;
  readonly text: string;
};

/** The string or template literal `expression` names through `const`s, with its shell text. */
function commandLineOf(expression: ts.Expression): PsqlCommandLine | undefined {
  const at = resolveConst(expression, constSteps);
  if (ts.isStringLiteral(at) || ts.isNoSubstitutionTemplateLiteral(at)) {
    return { node: at, text: at.text };
  }
  if (ts.isTemplateExpression(at)) {
    return { node: at, text: templateText(at) };
  }
  return undefined;
}

/** Each argument of `call` and each property value of any object-literal argument, resolved through
 *  `const`s. */
function passedValues(call: ts.CallExpression): ts.Expression[] {
  const values: ts.Expression[] = [];
  for (const argument of call.arguments) {
    const at = resolveConst(argument, constSteps);
    values.push(at);
    if (!ts.isObjectLiteralExpression(at)) continue;
    for (const property of at.properties) {
      if (ts.isPropertyAssignment(property)) {
        values.push(resolveConst(property.initializer, constSteps));
      } else if (ts.isShorthandPropertyAssignment(property)) {
        values.push(resolveConst(property.name, constSteps));
      }
    }
  }
  return values;
}

export type PsqlCallForms = {
  /** Argv element lists whose command by `commandOf` is `psql`. */
  readonly argvs: readonly (readonly ts.Expression[])[];
  /** Command-line literals whose commands include `psql`. */
  readonly commandLines: readonly PsqlCommandLine[];
};

/** The psql argv lists and command lines a call passes, whatever the helper. */
export function psqlCallForms(call: ts.CallExpression): PsqlCallForms {
  if (namesTest(call) || isDescribeCall(call) || isExpectCall(call)) {
    return { argvs: [], commandLines: [] };
  }
  const argvs: (readonly ts.Expression[])[] = [];
  const commandLines: PsqlCommandLine[] = [];
  const wrapped = promisified(call.expression);
  const callees = wrapped === undefined ? [call.expression] : [call.expression, wrapped];
  const spawns = callees.some((callee) => spawners.has(spawnerName(callee) ?? ""));
  const [first, second] = call.arguments;
  if (spawns && first !== undefined) {
    const command = resolveConst(first, constSteps);
    if (!ts.isArrayLiteralExpression(command) && !ts.isObjectLiteralExpression(command)) {
      const rest = second === undefined ? undefined : resolveConst(second, constSteps);
      const args = rest !== undefined && ts.isArrayLiteralExpression(rest) ? rest.elements : [];
      const combined = [command, ...args];
      if (commandOf(combined.map(commandWordOf))?.name === "psql") argvs.push(combined);
    }
  }
  const exported = callees.some((callee) => childModules.has(importOf(callee)?.module ?? ""));
  if (exported && first !== undefined) {
    const line = commandLineOf(first);
    if (line !== undefined && runsPsql(line.text)) commandLines.push(line);
  }
  for (const value of passedValues(call)) {
    if (ts.isArrayLiteralExpression(value)) {
      if (commandOf(value.elements.map(commandWordOf))?.name === "psql") {
        argvs.push(value.elements);
      }
      continue;
    }
    const line = commandLineOf(value);
    if (line !== undefined && line.text.trim() !== "psql" && runsPsql(line.text)) {
      commandLines.push(line);
    }
  }
  return { argvs, commandLines };
}

/** Whether a call starts a psql child. */
export function startsPsql(call: ts.CallExpression): boolean {
  const forms = psqlCallForms(call);
  return forms.argvs.length > 0 || forms.commandLines.length > 0;
}

export const rule: Rule = {
  id: "psql-child",
  summary: "a psql child that e2e starts, by the call's text or the shell line",
  reads: ["e2e", "shell"],
  counts: false,
  find: perFile((file) => {
    if (!isE2eOutsideRecordings(file.path)) return [];
    if (isShellFile(file.path)) {
      return shellParts(file.text)
        .filter((part) => !part.heredoc && runsPsql(part.text))
        .map((part) => oneLine(part.text));
    }
    if (!isCodeFile(file.path)) return [];
    const source = parseCode(file);
    const children: string[] = [];
    forEachNode(source, (node) => {
      const starts = ts.isCallExpression(node)
        ? startsPsql(node)
        : ts.isTaggedTemplateExpression(node) &&
          ts.isIdentifier(node.tag) &&
          node.tag.text === "$" &&
          runsPsql(templateText(node.template));
      if (starts) children.push(oneLine(node.getText(source)));
    });
    return children;
  }),
};
