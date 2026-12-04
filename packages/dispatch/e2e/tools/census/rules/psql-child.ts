/** Job: Playwright and bun test run a row that starts a psql of its own against the database
 *  and cannot say which rows do, so this rule names each psql child in e2e.
 *
 *  In a code file of `e2e`, an item is a call of `spawn`, `spawnSync`, `execFile` or
 *  `execFileSync` (bare, of a module, or `Bun.spawn` and `Bun.spawnSync`), or of a `const` that
 *  binds `promisify` of one of them, whose command is `psql` or ends in `/psql`: its first
 *  argument as a string, the first word of its argv as an array, or of the `cmd` of its options;
 *  through the `const`s that name them, and past an `env` with its options and assignments. A
 *  call of any export of `node:child_process` or `child_process` (`exec`, `execSync`, `spawn` and
 *  the rest) under any local name or through a namespace (`importOf`), or of a `const` that binds
 *  `promisify` of one, is an item too when its first argument is a command line one of whose
 *  commands (`commandsOf`) is `psql` or a path ending `/psql`: a string or a template literal,
 *  directly or through the `const`s that name it, each substitution standing as one word the
 *  file does not spell. So an `execSync` of `node:child_process` whose command line starts
 *  `psql` is one, and an `execSync` imported from another module is none. A `$` template of Bun's
 *  shell is an item when a command it runs is `psql`. Its content is the call's text. In a shell
 *  file under `e2e`, an item is a command line (`shellParts`) one of whose commands
 *  (`commandsOf`) is `psql`; its content is the line. A comment and `psql` as an argument
 *  (`require_commands psql`) are none. The rule skips `e2e/__recordings__`.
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
  isShellFile,
  literalText,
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

/** A word of a command as the file writes it: a literal, or a template's text after its last
 *  substitution (`${dir}/psql` ends in `/psql`); nothing for a word the file does not spell. */
function wordOf(expression: ts.Expression): string | undefined {
  const at = resolveConst(expression, constSteps);
  const text = literalText(at);
  if (text !== undefined) return text;
  if (!ts.isTemplateExpression(at)) return undefined;
  const tail = at.templateSpans.at(-1)?.literal.text;
  return tail === undefined || tail === "" ? undefined : `…${tail}`;
}

/** The words of an array the file writes out; none for anything else. */
function wordsOf(list: ts.Expression | undefined): (string | undefined)[] {
  const at = list === undefined ? undefined : resolveConst(list, constSteps);
  return at !== undefined && ts.isArrayLiteralExpression(at) ? at.elements.map(wordOf) : [];
}

/** The argv a spawning call starts: an array first, the `cmd` of an options object first, or a
 *  command first and the array of its arguments after it; none where the file does not spell it. */
function argvOf(call: ts.CallExpression): (string | undefined)[] {
  const [first, second] = call.arguments;
  if (first === undefined) return [];
  const command = resolveConst(first, constSteps);
  if (ts.isArrayLiteralExpression(command)) return wordsOf(command);
  if (ts.isObjectLiteralExpression(command)) {
    const cmd = command.properties.find(
      (property): property is ts.PropertyAssignment =>
        ts.isPropertyAssignment(property) &&
        (ts.isIdentifier(property.name) || ts.isStringLiteral(property.name)) &&
        property.name.text === "cmd"
    );
    return wordsOf(cmd?.initializer);
  }
  return [wordOf(command), ...wordsOf(second)];
}

/** A template's text, each substitution standing as one word the file does not spell. */
function templateText(template: ts.TemplateLiteral): string {
  if (ts.isNoSubstitutionTemplateLiteral(template)) return template.text;
  return (
    template.head.text + template.templateSpans.map((span) => `…${span.literal.text}`).join("")
  );
}

/** Whether a command line runs `psql`: one of its commands (`commandsOf`) is named so. */
function runsPsql(line: string): boolean {
  return commandsOf(line).some(({ name }) => name === "psql");
}

/** Whether a call starts a psql child. Its callee, or the function a name bound to `promisify`
 *  of it calls, is a spawner by name whose argv starts `psql`, or an export of `child_process`
 *  the file imports whose first argument is a command line, as the file spells it, that runs it. */
function startsPsql(call: ts.CallExpression): boolean {
  const wrapped = promisified(call.expression);
  const callees = wrapped === undefined ? [call.expression] : [call.expression, wrapped];
  const spawns = callees.some((callee) => spawners.has(spawnerName(callee) ?? ""));
  if (spawns && commandOf(argvOf(call))?.name === "psql") return true;
  const [first] = call.arguments;
  const exported = callees.some((callee) => childModules.has(importOf(callee)?.module ?? ""));
  if (first === undefined || !exported) return false;
  const line = resolveConst(first, constSteps);
  const text = ts.isTemplateExpression(line) ? templateText(line) : literalText(line);
  return text !== undefined && runsPsql(text);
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
