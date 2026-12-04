/** Job: Playwright and bun test run a row that starts a psql of its own against the database
 *  and cannot say which rows do, so this rule names each psql child in e2e.
 *
 *  In a code file of `e2e`, an item is a call of `spawn`, `spawnSync`, `execFile` or
 *  `execFileSync` (bare, of a module, or `Bun.spawn` and `Bun.spawnSync`), or of a `const` that
 *  binds `promisify` of one of them, whose command is `psql` or ends in `/psql`: its first
 *  argument as a string, the first word of its argv as an array, or of the `cmd` of its options;
 *  through the `const`s that name them, and past an `env` with its options and assignments. A
 *  `$` template of Bun's shell is an item when a command it runs is `psql`. Its content is the
 *  call's text. In a shell file under `e2e`, an item is a command line (`shellParts`) one of
 *  whose commands (`commandsOf`) is `psql`; its content is the line. A comment and `psql` as an
 *  argument (`require_commands psql`) are none. The rule skips `e2e/__recordings__`.
 */

import * as ts from "typescript";

import {
  calleeName,
  commandOf,
  commandsOf,
  constValue,
  forEachNode,
  isCodeFile,
  isShellFile,
  literalText,
  oneLine,
  parseCode,
  perFile,
  type Rule,
  shellParts,
  withoutWrappers,
} from "../rule";

const e2e = "packages/dispatch/e2e/";
const recordings = "packages/dispatch/e2e/__recordings__/";
const spawners = new Set(["spawn", "spawnSync", "execFile", "execFileSync"]);
/** How many `const` names deep a callee or a command is followed. */
const constSteps = 3;

/** An expression past the `const`s that name it, at most `constSteps` names deep. */
function resolved(expression: ts.Expression): ts.Expression {
  let at = withoutWrappers(expression);
  for (let left = constSteps; left > 0 && ts.isIdentifier(at); left -= 1) {
    const value = constValue(at);
    if (value === undefined) break;
    at = withoutWrappers(value);
  }
  return at;
}

/** The name a spawner is called by: `spawn` for `spawn` and for `Bun.spawn`. */
function spawnerName(callee: ts.Expression): string | undefined {
  const at = withoutWrappers(callee);
  if (ts.isIdentifier(at)) return at.text;
  return ts.isPropertyAccessExpression(at) ? at.name.text : undefined;
}

/** Whether a callee starts a child: a spawner by name, or a name bound to `promisify` of one. */
function isSpawner(callee: ts.Expression): boolean {
  if (spawners.has(spawnerName(callee) ?? "")) return true;
  if (!ts.isIdentifier(callee)) return false;
  const value = resolved(callee);
  if (!ts.isCallExpression(value) || calleeName(value) !== "promisify") return false;
  const [wrapped] = value.arguments;
  return wrapped !== undefined && spawners.has(spawnerName(wrapped) ?? "");
}

/** A word of a command as the file writes it: a literal, or a template's text after its last
 *  substitution (`${dir}/psql` ends in `/psql`); nothing for a word the file does not spell. */
function wordOf(expression: ts.Expression): string | undefined {
  const at = resolved(expression);
  const text = literalText(at);
  if (text !== undefined) return text;
  if (!ts.isTemplateExpression(at)) return undefined;
  const tail = at.templateSpans.at(-1)?.literal.text;
  return tail === undefined || tail === "" ? undefined : `…${tail}`;
}

/** The words of an array the file writes out; none for anything else. */
function wordsOf(list: ts.Expression | undefined): (string | undefined)[] {
  const at = list === undefined ? undefined : resolved(list);
  return at !== undefined && ts.isArrayLiteralExpression(at) ? at.elements.map(wordOf) : [];
}

/** The argv a spawning call starts: an array first, the `cmd` of an options object first, or a
 *  command first and the array of its arguments after it; none where the file does not spell it. */
function argvOf(call: ts.CallExpression): (string | undefined)[] {
  const [first, second] = call.arguments;
  if (first === undefined) return [];
  const command = resolved(first);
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

/** A Bun shell template's text, each substitution standing as one word the file does not spell. */
function templateText(template: ts.TemplateLiteral): string {
  if (ts.isNoSubstitutionTemplateLiteral(template)) return template.text;
  return (
    template.head.text + template.templateSpans.map((span) => `…${span.literal.text}`).join("")
  );
}

export const rule: Rule = {
  id: "psql-child",
  summary: "a psql child that e2e starts, by the call's text or the shell line",
  reads: ["e2e", "shell"],
  counts: false,
  find: perFile((file) => {
    if (!file.path.startsWith(e2e) || file.path.startsWith(recordings)) return [];
    if (isShellFile(file.path)) {
      return shellParts(file.text)
        .filter(
          (part) => !part.heredoc && commandsOf(part.text).some(({ name }) => name === "psql")
        )
        .map((part) => oneLine(part.text));
    }
    if (!isCodeFile(file.path)) return [];
    const source = parseCode(file);
    const children: string[] = [];
    forEachNode(source, (node) => {
      const starts = ts.isCallExpression(node)
        ? isSpawner(node.expression) && commandOf(argvOf(node))?.name === "psql"
        : ts.isTaggedTemplateExpression(node) &&
          ts.isIdentifier(node.tag) &&
          node.tag.text === "$" &&
          commandsOf(templateText(node.template)).some(({ name }) => name === "psql");
      if (starts) children.push(oneLine(node.getText(source)));
    });
    return children;
  }),
};
