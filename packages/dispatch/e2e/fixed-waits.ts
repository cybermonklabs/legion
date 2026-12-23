import { readFileSync } from "node:fs";
import { join } from "node:path";
import * as ts from "typescript";

import { sourceFiles } from "./source-files";

export type FixedWait = {
  file: string;
  line: number;
  call: string;
  reason: string;
};

export type RefusedWait = {
  wait: FixedWait;
  why: string;
};

export const minimumReasonWords = 8;

const skippedDirectories = new Set(["__tests__", "node_modules", "test-results"]);
const skippedFile = /^harness-.*\.ts$/;

export function suiteFiles(directory: string): string[] {
  return sourceFiles(directory, {
    directory: (name) => !skippedDirectories.has(name),
    file: (name) => name.endsWith(".ts") && !skippedFile.test(name),
  });
}

const timersModule = "node:timers/promises";

type WaitNames = {
  readonly bare: ReadonlySet<string>;
  readonly namespaces: ReadonlySet<string>;
};

function waitNames(sourceFile: ts.SourceFile): WaitNames {
  const bare = new Set(["waitForTimeout"]);
  const namespaces = new Set<string>();
  for (const statement of sourceFile.statements) {
    if (!ts.isImportDeclaration(statement)) continue;
    const specifier = statement.moduleSpecifier;
    if (!ts.isStringLiteralLike(specifier) || specifier.text !== timersModule) continue;
    const clause = statement.importClause;
    if (clause === undefined) continue;
    if (clause.name !== undefined) namespaces.add(clause.name.text);
    const bindings = clause.namedBindings;
    if (bindings === undefined) continue;
    if (ts.isNamespaceImport(bindings)) {
      namespaces.add(bindings.name.text);
      continue;
    }
    for (const element of bindings.elements) {
      const exported = element.propertyName?.text ?? element.name.text;
      if (exported === "setTimeout") bare.add(element.name.text);
    }
  }
  return { bare, namespaces };
}

function isFixedWait(call: ts.CallExpression, names: WaitNames): boolean {
  const callee = call.expression;
  if (ts.isPropertyAccessExpression(callee)) {
    if (callee.name.text === "waitForTimeout") return true;
    return (
      callee.name.text === "setTimeout" &&
      ts.isIdentifier(callee.expression) &&
      names.namespaces.has(callee.expression.text)
    );
  }
  if (ts.isElementAccessExpression(callee)) {
    const argument = callee.argumentExpression;
    return ts.isStringLiteralLike(argument) && argument.text === "waitForTimeout";
  }
  return ts.isIdentifier(callee) && names.bare.has(callee.text);
}

function statementOf(call: ts.CallExpression): ts.Node {
  let node: ts.Node = call;
  while (
    node.parent !== undefined &&
    !ts.isBlock(node.parent) &&
    !ts.isSourceFile(node.parent) &&
    !ts.isModuleBlock(node.parent) &&
    !ts.isCaseClause(node.parent) &&
    !ts.isDefaultClause(node.parent)
  ) {
    node = node.parent;
  }
  return node;
}

function commentText(source: string): string {
  return source
    .split("\n")
    .map((line) =>
      line
        .replace(/^\s*(\/\/+|\/\*+|\*+)/, "")
        .replace(/\*+\/\s*$/, "")
        .trim()
    )
    .join(" ")
    .trim();
}

export function reasonWords(reason: string): string[] {
  return reason.split(/\s+/).filter((word) => /[A-Za-z]/.test(word));
}

export function shortReason(reason: string, subject: string, purpose: string): string | undefined {
  const words = reasonWords(reason);
  if (words.length >= minimumReasonWords) return undefined;
  return (
    `under "${reason}", which is ${words.length} ` +
    `${words.length === 1 ? "word" : "words"} where the rule asks for ` +
    `${minimumReasonWords}: a line that short names ${subject} rather than saying why it is ` +
    purpose
  );
}

function reasonEndingAbove(
  sourceFile: ts.SourceFile,
  ranges: readonly ts.CommentRange[],
  line: number
): string {
  const text = sourceFile.getFullText();
  const lineOf = (position: number): number =>
    sourceFile.getLineAndCharacterOfPosition(position).line;
  const reason: string[] = [];
  let endsOn = line - 1;
  for (let index = ranges.length - 1; index >= 0; index -= 1) {
    const range = ranges[index];
    if (lineOf(range.end - 1) !== endsOn) break;
    reason.unshift(commentText(text.slice(range.pos, range.end)));
    endsOn = lineOf(range.pos) - 1;
  }
  return reason.join(" ").trim();
}

export function reasonAboveCall(call: ts.CallExpression): string {
  const sourceFile = call.getSourceFile();
  const line = sourceFile.getLineAndCharacterOfPosition(call.getStart(sourceFile)).line;
  const text = sourceFile.getFullText();
  const ranges = ts.getLeadingCommentRanges(text, statementOf(call).getFullStart()) ?? [];
  return reasonEndingAbove(sourceFile, ranges, line);
}

export function waitsOfFiles(directory: string, files: readonly string[]): FixedWait[] {
  const waits: FixedWait[] = [];
  for (const file of files) {
    const path = join(directory, file);
    const text = readFileSync(path, "utf8");
    if (!text.includes("waitForTimeout") && !text.includes(timersModule)) continue;
    const sourceFile = ts.createSourceFile(path, text, ts.ScriptTarget.Latest, true);
    const names = waitNames(sourceFile);
    const visit = (node: ts.Node): void => {
      if (ts.isCallExpression(node) && isFixedWait(node, names)) {
        const callLine = sourceFile.getLineAndCharacterOfPosition(node.getStart(sourceFile)).line;
        waits.push({
          file,
          line: callLine + 1,
          call: node.getText(sourceFile),
          reason: reasonAboveCall(node),
        });
      }
      ts.forEachChild(node, visit);
    };
    ts.forEachChild(sourceFile, visit);
  }
  return waits;
}

export function refusedWaits(waits: readonly FixedWait[]): RefusedWait[] {
  const refused: RefusedWait[] = [];
  for (const wait of waits) {
    const at = `${wait.file}:${wait.line} ${wait.call}`;
    const remedy =
      "write the sentence that says what this wait measures, or what must not happen during it " +
      "and why that long is enough to see it, as a comment on the line directly above the call, " +
      "giving the call a line of its own where it has none; or, where the row is really waiting " +
      "for a state, replace the wait with a web-first assertion or an `expect.poll` for that " +
      "state, which retries until it holds instead of guessing how long it takes.";
    if (wait.reason === "") {
      refused.push({ wait, why: `${at} has no reason on the line above it: ${remedy}` });
      continue;
    }
    const short = shortReason(wait.reason, "the wait", "here");
    if (short !== undefined) {
      refused.push({ wait, why: `${at} stands ${short}, so ${remedy}` });
    }
  }
  return refused;
}
