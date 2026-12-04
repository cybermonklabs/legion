/** Job: Playwright and bun test run a row that writes its own SQL against the database and
 *  cannot say which rows do, so this rule names each statement of hand-written SQL in e2e.
 *
 *  An item is a statement that holds `SELECT … FROM`, `INSERT INTO`, `UPDATE <name> SET`,
 *  `DELETE FROM <name>`, `TRUNCATE`, or `CREATE`, `DROP` or `ALTER` and then any of `OR REPLACE`,
 *  `TEMP`, `TEMPORARY`, `UNLOGGED`, `UNIQUE`, `GLOBAL` and `LOCAL`, then `TABLE`, `INDEX`,
 *  `SCHEMA`, `DATABASE`, `EXTENSION`, `FUNCTION`, `ROLE`, `TYPE`, `VIEW`, `SEQUENCE` or `TRIGGER`,
 *  in any case, its words on one line or over several. A `from` that is a field (`.from`) or a
 *  key (`from:`), as a jq program writes one, is no `FROM`. Its content is the statement's whole
 *  text, made one line. The rule reads the files of `e2e` and skips `e2e/__recordings__`:
 *
 *  - in a code file, each string and template literal is one statement: a template's whole text,
 *    its substitutions as their source, so the SQL text is matched as the data it is. A test's or a
 *    describe's title (the first argument of `test`, `it`, `describe` and their forms, the test's
 *    body a function or a name) is not read, and a literal inside a literal that is an item is not
 *    read again;
 *  - in a shell file, each command line of `shellParts` is one statement, so a quoted statement
 *    that runs over lines is read whole and a comment is never read; a here-document's body is
 *    read as an SQL file is;
 *  - in an SQL file, each `--` comment is dropped and the text is cut into statements at each `;`
 *    outside quotes, so a statement over several lines is read whole.
 */

import * as ts from "typescript";

import {
  isCodeFile,
  isDescribeCall,
  isShellFile,
  namesTest,
  oneLine,
  parseCode,
  perFile,
  type Rule,
  shellParts,
} from "../rule";

const e2e = "packages/dispatch/e2e/";
const recordings = "packages/dispatch/e2e/__recordings__/";

/** The shapes of a statement, each matched on its text made one line. */
const statementShapes: readonly RegExp[] = [
  /\bselect\b.*(?<![.\w])from\b(?!\s*:)/i,
  /\binsert\s+into\b/i,
  /\bupdate\s+\S+\s+set\b/i,
  /\bdelete\s+from\s+\S/i,
  /\btruncate\b/i,
  /\b(?:create|drop|alter)\s+(?:(?:or\s+replace|temp|temporary|unlogged|unique|global|local)\s+)*(?:table|index|schema|database|extension|function|role|type|view|sequence|trigger)\b/i,
];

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
  if (ts.isStringLiteral(node) || ts.isNoSubstitutionTemplateLiteral(node)) return node.text;
  if (!ts.isTemplateExpression(node)) return undefined;
  return (
    node.head.text +
    node.templateSpans
      .map((span) => `\${${span.expression.getText(source)}}${span.literal.text}`)
      .join("")
  );
}

function codeStatements(source: ts.SourceFile): string[] {
  const titles = new Set<ts.Node>();
  const statements: string[] = [];
  const walk = (node: ts.Node): void => {
    if (titles.has(node)) return;
    if (ts.isCallExpression(node) && (namesTest(node) || isDescribeCall(node))) {
      const [title] = node.arguments;
      if (title !== undefined) titles.add(title);
    }
    const text = textOf(node, source);
    if (text !== undefined && isStatement(oneLine(text))) {
      statements.push(oneLine(text));
      return;
    }
    ts.forEachChild(node, walk);
  };
  walk(source);
  return statements;
}

export const rule: Rule = {
  id: "hand-sql",
  summary: "a statement of hand-written SQL in e2e, by the statement's text",
  reads: ["e2e", "shell", "e2e-sql"],
  counts: false,
  find: perFile((file) => {
    if (!file.path.startsWith(e2e) || file.path.startsWith(recordings)) return [];
    if (isCodeFile(file.path)) return codeStatements(parseCode(file));
    if (isShellFile(file.path)) {
      return shellParts(file.text)
        .flatMap((part) => (part.heredoc ? sqlStatements(part.text) : [oneLine(part.text)]))
        .filter(isStatement);
    }
    if (/\.sql$/i.test(file.path)) return sqlStatements(file.text).filter(isStatement);
    return [];
  }),
};
