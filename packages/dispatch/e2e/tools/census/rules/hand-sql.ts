/** Job: Playwright and bun test run a row that writes its own SQL against the database and
 *  cannot say which rows do, so this rule names each statement of hand-written SQL in e2e.
 *
 *  An item is either a statement matching a SQL shape (`SELECT … FROM`, `INSERT INTO`,
 *  `UPDATE <name> SET`, `DELETE FROM <name>`, `TRUNCATE`, or `CREATE`, `DROP` or `ALTER` and then
 *  any of `OR REPLACE`, `TEMP`, `TEMPORARY`, `UNLOGGED`, `UNIQUE`, `GLOBAL` and `LOCAL`, then
 *  `TABLE`, `INDEX`, `SCHEMA`, `DATABASE`, `EXTENSION`, `FUNCTION`, `ROLE`, `TYPE`, `VIEW`,
 *  `SEQUENCE` or `TRIGGER`, in any case, its words on one line or over several; a `from` that is
 *  a field `.from` or a key `from:`, as a jq program writes one, is no `FROM`), or any SQL text
 *  sent to a database, whatever its first word. Its content is the statement's whole text, made
 *  one line. A statement that matches both is one item, not two. The rule reads the files of `e2e`
 *  and skips `e2e/__recordings__`:
 *
 *  - in a code file, each string and template literal is one statement: a template's whole text,
 *    its substitutions as their source. Beside statements matching a SQL shape, a literal (directly
 *    or through `const`s or `?:`) is an item when passed to `sql` or `sqlAt` of `e2e/psql.ts`
 *    (under any import name), as the first argument of a `.query(`, `.unsafe(`, `.exec(` or
 *    `.execute(` call whose receiver is not a DOM, Playwright, `child_process` or `RegExp` object,
 *    as the template of a `sql`, `Bun.sql` or `postgres`/`SQL` tagged template, as the `-c` or
 *    `--command` text of a `psql` argv or command line, or written to a `psql` child's stdin
 *    (`.stdin.write`, `.stdin.end` or the `input` option). A test's or a describe's title is not
 *    read, and a literal inside a literal that is an item is not read again;
 *  - in a shell file, each command line of `shellParts` is one statement, counted when it matches
 *    a SQL shape or runs `psql` with a visible `-c`/`--command` SQL argument; a here-document's
 *    body is read as an SQL file is, and every statement of a here-document on a command line that
 *    runs `psql` is an item whatever its first word;
 *  - in an SQL file, each `--` comment is dropped and the text is cut into statements at each `;`
 *    outside quotes, so a statement over several lines is read whole.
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
import { commandWordOf, psqlCallForms, runsPsql, startsPsql, templateText } from "./psql-child";

/** The shapes of a statement, each matched on its text made one line. */
const statementShapes: readonly RegExp[] = [
  /\bselect\b.*(?<![.\w])from\b(?!\s*:)/i,
  /\binsert\s+into\b/i,
  /\bupdate\s+\S+\s+set\b/i,
  /\bdelete\s+from\s+\S/i,
  /\btruncate\b/i,
  /\b(?:create|drop|alter)\s+(?:(?:or\s+replace|temp|temporary|unlogged|unique|global|local)\s+)*(?:table|index|schema|database|extension|function|role|type|view|sequence|trigger)\b/i,
];

const dbMethods = new Set(["query", "unsafe", "exec", "execute"]);
const childModules = new Set(["node:child_process", "child_process"]);
const domReceivers = new Set([
  "page",
  "document",
  "window",
  "locator",
  "frame",
  "frameLocator",
  "element",
  "root",
]);
const psqlModulePattern = /(?:^|\/)psql(?:\.[cm]?[jt]sx?)?$/;
/** Short psql flags that take no argument and may stand before `c` in a flag group (`-Atqc`). */
const psqlCommandFlag = /^-[aAbBeEHlnqQrsStTVwxXz01]*c$/;
const psqlInlineCommandFlag = /^-[aAbBeEHlnqQrsStTVwxXz01]*c(.+)$/;
const shellVariableOnly = /^(?:\$(?:\{[^}]+\}|[A-Za-z_]\w*|[1-9@*])|…|\$\(…\)|`…`)$/;
const constSteps = 3;

function isStatement(text: string): boolean {
  return statementShapes.some((shape) => shape.test(text));
}

/** The statements of SQL text: its `--` comments dropped, cut at each `;` outside a quote, each
 *  made one line; an empty statement is none. */
function sqlStatements(text: string): string[] {
  const statements: string[] = [];
  let statement = "";
  let quoted = false;
  for (const line of text.split("\n")) {
    for (let at = 0; at < line.length; at += 1) {
      const char = line.charAt(at);
      if (!quoted && char === "-" && line.charAt(at + 1) === "-") break;
      if (!quoted && char === ";") {
        statements.push(statement);
        statement = "";
        continue;
      }
      if (char === "'") quoted = !quoted;
      statement += char;
    }
    statement += "\n";
  }
  statements.push(statement);
  return statements.map(oneLine).filter((each) => each !== "");
}

/** A literal's whole text: a string's, or a template's with each substitution as its source. */
function textOf(node: ts.Node, source: ts.SourceFile): string | undefined {
  const text = literalText(node);
  if (text !== undefined) return text;
  if (!ts.isTemplateExpression(node)) return undefined;
  return (
    node.head.text +
    node.templateSpans
      .map((span) => `\${${span.expression.getText(source)}}${span.literal.text}`)
      .join("")
  );
}

/** Whether a `-c`/`--command` value in a shell command line holds SQL text the rule can see,
 *  rather than only a variable (`$sql`, `${…}`, a positional `$1`…`$9`, `$@`, `$*`) or a command
 *  substitution. */
function hasVisibleSql(value: string | undefined): boolean {
  if (value === undefined) return false;
  const trimmed = value.trim();
  return trimmed !== "" && !shellVariableOnly.test(trimmed);
}

/** Whether a shell command line runs `psql` with a visible `-c` or `--command` SQL argument. */
function psqlLineHasSql(line: string): boolean {
  for (const command of commandsOf(line)) {
    if (command.name !== "psql") continue;
    for (let i = 0; i < command.args.length; i += 1) {
      const word = command.args[i];
      if (word === undefined) continue;
      if (word === "--") break;
      if (word === "-c" || word === "--command" || psqlCommandFlag.test(word)) {
        if (hasVisibleSql(command.args[i + 1])) return true;
        i += 1;
        continue;
      }
      if (word.startsWith("--command=")) {
        if (hasVisibleSql(word.slice("--command=".length))) return true;
        continue;
      }
      const inline = psqlInlineCommandFlag.exec(word);
      if (inline !== null && hasVisibleSql(inline[1])) return true;
    }
  }
  return false;
}

/** Records each string or template literal that `expression` evaluates to through `const`s and
 *  `?:` branches. */
function recordLiterals(
  expression: ts.Expression,
  target: Set<ts.Node>,
  seen = new Set<ts.Expression>()
): void {
  const at = resolveConst(expression, constSteps);
  if (seen.has(at)) return;
  seen.add(at);
  if (
    ts.isStringLiteral(at) ||
    ts.isNoSubstitutionTemplateLiteral(at) ||
    ts.isTemplateExpression(at)
  ) {
    target.add(at);
    return;
  }
  if (ts.isConditionalExpression(at)) {
    recordLiterals(at.whenTrue, target, seen);
    recordLiterals(at.whenFalse, target, seen);
  }
}

/** The `e2e/psql.ts` helper a callee names (`sql`, `sqlAt`, `spawnPsql`), under any import name. */
function psqlHelperName(callee: ts.Expression): "sql" | "sqlAt" | "spawnPsql" | undefined {
  const imported = importOf(callee);
  if (imported !== undefined) {
    if (!psqlModulePattern.test(imported.module)) return undefined;
    if (imported.name === "sql" || imported.name === "sqlAt" || imported.name === "spawnPsql") {
      return imported.name;
    }
    return undefined;
  }
  const at = withoutWrappers(callee);
  if (!ts.isIdentifier(at)) return undefined;
  if (at.text === "sql" || at.text === "sqlAt" || at.text === "spawnPsql") return at.text;
  return undefined;
}

/** Whether `receiver` is a DOM or Playwright object (`page`, `document`, `locator`, …) or a
 *  `RegExp`, directly or through `const`s. */
function isNonDatabaseReceiver(receiver: ts.Expression): boolean {
  const resolved = resolveConst(receiver, constSteps);
  if (ts.isRegularExpressionLiteral(resolved)) return true;
  if (
    (ts.isNewExpression(resolved) || ts.isCallExpression(resolved)) &&
    calleeName(resolved) === "RegExp"
  ) {
    return true;
  }
  let at: ts.Expression = withoutWrappers(receiver);
  for (let steps = 0; steps < 8; steps += 1) {
    if (ts.isIdentifier(at)) return domReceivers.has(at.text);
    if (ts.isPropertyAccessExpression(at)) {
      if (domReceivers.has(at.name.text)) return true;
      at = withoutWrappers(at.expression);
      continue;
    }
    if (ts.isCallExpression(at)) {
      if (domReceivers.has(calleeName(at) ?? "")) return true;
      if (ts.isPropertyAccessExpression(at.expression)) {
        at = withoutWrappers(at.expression.expression);
        continue;
      }
      return false;
    }
    return false;
  }
  return false;
}

/** Whether `expression` resolves to a call that starts a psql child or calls `spawnPsql`. */
function isPsqlChild(expression: ts.Expression): boolean {
  const at = resolveConst(expression, constSteps);
  if (!ts.isCallExpression(at)) return false;
  return startsPsql(at) || psqlHelperName(at.expression) === "spawnPsql";
}

/** Whether a tagged template's tag is a SQL tag (`sql`, `Bun.sql`, `db.sql`, or a `const` bound
 *  to `postgres(…)` or `new SQL(…)`). */
function isSqlTag(tag: ts.Expression): boolean {
  const at = withoutWrappers(tag);
  if (ts.isIdentifier(at) && at.text === "sql") return true;
  if (ts.isPropertyAccessExpression(at) && at.name.text === "sql") return true;
  const imported = importOf(at);
  if (
    imported !== undefined &&
    ((imported.module === "bun" && imported.name === "sql") || imported.module === "postgres")
  ) {
    return true;
  }
  if (!ts.isIdentifier(at)) return false;
  const init = resolveConst(at, constSteps);
  if (!ts.isCallExpression(init) && !ts.isNewExpression(init)) return false;
  const name = calleeName(init);
  if (name === "postgres" || name === "SQL") return true;
  const initImport = importOf(init.expression);
  return (
    initImport !== undefined &&
    (initImport.module === "postgres" || (initImport.module === "bun" && initImport.name === "SQL"))
  );
}

/** Records the `-c`/`--command` SQL literal elements of a psql argv list. */
function recordArgvSql(elements: readonly ts.Expression[], target: Set<ts.Node>): void {
  const command = commandOf(elements.map(commandWordOf));
  if (command?.name !== "psql") return;
  const start = elements.length - command.args.length;
  for (let i = 0; i < command.args.length; i += 1) {
    const word = command.args[i];
    if (word === undefined) continue;
    if (word === "--") break;
    if (word === "-c" || word === "--command" || psqlCommandFlag.test(word)) {
      const next = elements[start + i + 1];
      if (next !== undefined) recordLiterals(next, target);
      i += 1;
      continue;
    }
    if (word.startsWith("--command=") || psqlInlineCommandFlag.test(word)) {
      const current = elements[start + i];
      if (current !== undefined) recordLiterals(current, target);
    }
  }
}

/** Records the `input` property literal of any options object passed to a psql call. */
function recordPsqlInput(call: ts.CallExpression, target: Set<ts.Node>): void {
  for (const argument of call.arguments) {
    const at = resolveConst(argument, constSteps);
    if (!ts.isObjectLiteralExpression(at)) continue;
    for (const property of at.properties) {
      if (
        ts.isPropertyAssignment(property) &&
        (ts.isIdentifier(property.name) || ts.isStringLiteral(property.name)) &&
        property.name.text === "input"
      ) {
        recordLiterals(property.initializer, target);
      } else if (ts.isShorthandPropertyAssignment(property) && property.name.text === "input") {
        recordLiterals(property.name, target);
      }
    }
  }
}

/** Collects every string or template literal in `source` that a database client call or psql
 *  child takes as SQL text. */
function databaseLiterals(source: ts.SourceFile): Set<ts.Node> {
  const literals = new Set<ts.Node>();
  forEachNode(source, (node) => {
    if (ts.isTaggedTemplateExpression(node)) {
      if (isSqlTag(node.tag)) {
        literals.add(node.template);
      } else if (ts.isIdentifier(node.tag) && node.tag.text === "$") {
        const line = templateText(node.template);
        if (runsPsql(line)) {
          if (psqlLineHasSql(line)) literals.add(node.template);
          if (ts.isTemplateExpression(node.template)) {
            let before = node.template.head.text;
            for (const span of node.template.templateSpans) {
              const tailWord = before.trimEnd().split(/\s+/).at(-1) ?? "";
              if (tailWord === "-c" || tailWord === "--command" || psqlCommandFlag.test(tailWord)) {
                recordLiterals(span.expression, literals);
              }
              before = span.literal.text;
            }
          }
        }
      }
      return;
    }
    if (!ts.isCallExpression(node)) return;

    const helper = psqlHelperName(node.expression);
    if (helper === "sql") {
      for (const argument of node.arguments) recordLiterals(argument, literals);
    } else if (helper === "sqlAt") {
      const statements = node.arguments[1];
      if (statements !== undefined) {
        const at = resolveConst(statements, constSteps);
        if (ts.isArrayLiteralExpression(at)) {
          for (const element of at.elements) recordLiterals(element, literals);
        } else {
          recordLiterals(at, literals);
        }
      }
    }

    const callee = withoutWrappers(node.expression);
    if (ts.isPropertyAccessExpression(callee)) {
      const method = callee.name.text;
      if (
        dbMethods.has(method) &&
        !childModules.has(importOf(callee)?.module ?? "") &&
        !isNonDatabaseReceiver(callee.expression)
      ) {
        const [first] = node.arguments;
        if (first !== undefined) recordLiterals(first, literals);
      }
      if (
        (method === "write" || method === "end") &&
        ts.isPropertyAccessExpression(withoutWrappers(callee.expression))
      ) {
        const stream = withoutWrappers(callee.expression) as ts.PropertyAccessExpression;
        if (stream.name.text === "stdin" && isPsqlChild(stream.expression)) {
          const [first] = node.arguments;
          if (first !== undefined) recordLiterals(first, literals);
        }
      }
    }

    const psqlForms = psqlCallForms(node);
    for (const argv of psqlForms.argvs) recordArgvSql(argv, literals);
    for (const line of psqlForms.commandLines) {
      if (psqlLineHasSql(line.text)) literals.add(line.node);
    }
    if (psqlForms.argvs.length > 0 || psqlForms.commandLines.length > 0) {
      recordPsqlInput(node, literals);
    }
  });
  return literals;
}

function codeStatements(source: ts.SourceFile): string[] {
  const clientLiterals = databaseLiterals(source);
  const titles = new Set<ts.Node>();
  const statements: string[] = [];
  const walk = (node: ts.Node): void => {
    if (titles.has(node)) return;
    if (ts.isCallExpression(node) && (namesTest(node) || isDescribeCall(node))) {
      const [title] = node.arguments;
      if (title !== undefined) titles.add(title);
    }
    const text = textOf(node, source);
    if (text !== undefined && (clientLiterals.has(node) || isStatement(oneLine(text)))) {
      statements.push(oneLine(text));
      return;
    }
    ts.forEachChild(node, walk);
  };
  walk(source);
  return statements;
}

function shellSqlStatements(text: string): string[] {
  const items: string[] = [];
  let lastCommandRunsPsql = false;
  for (const part of shellParts(text)) {
    if (part.heredoc) {
      const statements = sqlStatements(part.text);
      items.push(...(lastCommandRunsPsql ? statements : statements.filter(isStatement)));
      continue;
    }
    lastCommandRunsPsql = runsPsql(part.text);
    const line = oneLine(part.text);
    if (isStatement(line) || psqlLineHasSql(part.text)) items.push(line);
  }
  return items;
}

export const rule: Rule = {
  id: "hand-sql",
  summary: "a statement of hand-written SQL in e2e, by the statement's text",
  reads: ["e2e", "shell", "e2e-sql"],
  counts: false,
  find: perFile((file) => {
    if (!isE2eOutsideRecordings(file.path)) return [];
    if (isCodeFile(file.path)) return codeStatements(parseCode(file));
    if (isShellFile(file.path)) return shellSqlStatements(file.text);
    if (/\.sql$/i.test(file.path)) return sqlStatements(file.text).filter(isStatement);
    return [];
  }),
};
