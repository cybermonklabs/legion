import { readFileSync } from "node:fs";
import { join } from "node:path";
import * as ts from "typescript";

import { minimumReasonWords, reasonAboveCall, shortReason } from "./fixed-waits";

export type DecidingProbe = {
  file: string;
  line: number;
  column: number;
  name: string;
  position: string;
  reason: string;
};

type RefusedProbe = {
  probe: DecidingProbe;
  why: string;
};

const probeMethods: ReadonlySet<string> = new Set([
  "all",
  "allInnerTexts",
  "allTextContents",
  "ariaSnapshot",
  "ariaSnapshotJSON",
  "boundingBox",
  "count",
  "elementHandle",
  "elementHandles",
  "evaluate",
  "evaluateAll",
  "evaluateHandle",
  "getAttribute",
  "innerHTML",
  "innerText",
  "inputValue",
  "isChecked",
  "isDisabled",
  "isEditable",
  "isEnabled",
  "isHidden",
  "isVisible",
  "textContent",
]);

const pageSideCalls: ReadonlySet<string> = new Set([
  "evaluate",
  "evaluateAll",
  "evaluateHandle",
  "waitForFunction",
  "addInitScript",
  "$eval",
  "$$eval",
  "exposeFunction",
  "exposeBinding",
  "route",
  "routeWebSocket",
]);

const testModifiers: ReadonlySet<string> = new Set(["skip", "fixme", "slow", "fail"]);

const logicalOperators: ReadonlySet<ts.SyntaxKind> = new Set([
  ts.SyntaxKind.AmpersandAmpersandToken,
  ts.SyntaxKind.BarBarToken,
  ts.SyntaxKind.QuestionQuestionToken,
]);

const logicalAssignments: ReadonlySet<ts.SyntaxKind> = new Set([
  ts.SyntaxKind.AmpersandAmpersandEqualsToken,
  ts.SyntaxKind.BarBarEqualsToken,
  ts.SyntaxKind.QuestionQuestionEqualsToken,
]);

type ParsedFile = { readonly file: string; readonly sourceFile: ts.SourceFile };

function probeMethodOf(call: ts.CallExpression): string | undefined {
  const callee = call.expression;
  if (!ts.isPropertyAccessExpression(callee) || !probeMethods.has(callee.name.text)) {
    return undefined;
  }
  const receiver = callee.expression;
  return ts.isIdentifier(receiver) && receiver.text === "Promise" ? undefined : callee.name.text;
}

function isProbeCall(node: ts.Node): node is ts.CallExpression {
  return ts.isCallExpression(node) && probeMethodOf(node) !== undefined;
}

function isFunctionLiteral(node: ts.Node): node is ts.ArrowFunction | ts.FunctionExpression {
  return ts.isArrowFunction(node) || ts.isFunctionExpression(node);
}

function skipsArguments(call: ts.CallExpression): boolean {
  const callee = call.expression;
  if (!ts.isPropertyAccessExpression(callee)) return false;
  const name = callee.name.text;
  return (
    pageSideCalls.has(name) ||
    (name === "poll" && ts.isIdentifier(callee.expression) && callee.expression.text === "expect")
  );
}

function toPassSubject(call: ts.CallExpression): ts.Expression | undefined {
  const callee = call.expression;
  if (!ts.isPropertyAccessExpression(callee) || callee.name.text !== "toPass") return undefined;
  const inner = callee.expression;
  if (
    ts.isCallExpression(inner) &&
    ts.isIdentifier(inner.expression) &&
    inner.expression.text === "expect"
  ) {
    return inner.arguments[0];
  }
  return undefined;
}

function walkSkipped(root: ts.Node, visit: (node: ts.Node, skipped: boolean) => void): void {
  const skippedLiterals = new Set<ts.Node>();
  const walk = (node: ts.Node, inSkipped: boolean): void => {
    const skipped = inSkipped || skippedLiterals.has(node);
    visit(node, skipped);
    if (ts.isCallExpression(node)) {
      if (skipsArguments(node)) {
        for (const argument of node.arguments) {
          if (isFunctionLiteral(argument)) skippedLiterals.add(argument);
        }
      }
      const subject = toPassSubject(node);
      if (subject !== undefined && isFunctionLiteral(subject)) skippedLiterals.add(subject);
    }
    ts.forEachChild(node, (child) => walk(child, skipped));
  };
  walk(root, false);
}

function unparenthesized(node: ts.Expression): ts.Expression {
  let current = node;
  while (ts.isParenthesizedExpression(current)) current = current.expression;
  return current;
}

function isFunctionLike(node: ts.Node): boolean {
  return (
    ts.isFunctionDeclaration(node) ||
    ts.isFunctionExpression(node) ||
    ts.isArrowFunction(node) ||
    ts.isMethodDeclaration(node) ||
    ts.isConstructorDeclaration(node) ||
    ts.isGetAccessorDeclaration(node) ||
    ts.isSetAccessorDeclaration(node)
  );
}

function returnsProbe(fn: ts.FunctionLikeDeclaration, skipped: ReadonlySet<ts.Node>): boolean {
  const isProbe = (expression: ts.Expression): boolean => {
    let current = unparenthesized(expression);
    if (ts.isAwaitExpression(current)) current = unparenthesized(current.expression);
    return isProbeCall(current) && !skipped.has(current);
  };
  const body = fn.body;
  if (body === undefined) return false;
  if (!ts.isBlock(body)) return isProbe(body);
  let found = false;
  const visit = (node: ts.Node): void => {
    if (found || isFunctionLike(node)) return;
    if (ts.isReturnStatement(node) && node.expression !== undefined && isProbe(node.expression)) {
      found = true;
      return;
    }
    ts.forEachChild(node, visit);
  };
  ts.forEachChild(body, visit);
  return found;
}

function wrapperNames(parsed: readonly ParsedFile[]): Set<string> {
  const names = new Set<string>();
  for (const { sourceFile } of parsed) {
    const skipped = new Set<ts.Node>();
    walkSkipped(sourceFile, (node, isSkipped) => {
      if (isSkipped && isProbeCall(node)) skipped.add(node);
    });
    const visit = (node: ts.Node): void => {
      if (ts.isFunctionDeclaration(node) && node.name !== undefined) {
        if (returnsProbe(node, skipped)) names.add(node.name.text);
      } else if (
        ts.isVariableDeclaration(node) &&
        ts.isIdentifier(node.name) &&
        node.initializer !== undefined &&
        (node.parent.flags & ts.NodeFlags.Const) !== 0
      ) {
        const initializer = unparenthesized(node.initializer);
        if (isFunctionLiteral(initializer) && returnsProbe(initializer, skipped)) {
          names.add(node.name.text);
        }
      }
      ts.forEachChild(node, visit);
    };
    visit(sourceFile);
  }
  return names;
}

function probeName(call: ts.CallExpression, wrappers: ReadonlySet<string>): string | undefined {
  const callee = call.expression;
  if (ts.isPropertyAccessExpression(callee)) return probeMethodOf(call);
  return ts.isIdentifier(callee) && wrappers.has(callee.text) ? callee.text : undefined;
}

function isAssignment(operator: ts.SyntaxKind): boolean {
  return operator >= ts.SyntaxKind.FirstAssignment && operator <= ts.SyntaxKind.LastAssignment;
}

function runsCode(root: ts.Node): boolean {
  let found = false;
  const visit = (node: ts.Node): void => {
    if (found || isFunctionLike(node) || ts.isClassLike(node)) return;
    switch (node.kind) {
      case ts.SyntaxKind.CallExpression:
      case ts.SyntaxKind.NewExpression:
      case ts.SyntaxKind.AwaitExpression:
      case ts.SyntaxKind.TaggedTemplateExpression:
      case ts.SyntaxKind.DeleteExpression:
      case ts.SyntaxKind.YieldExpression:
        found = true;
        return;
      case ts.SyntaxKind.PrefixUnaryExpression:
      case ts.SyntaxKind.PostfixUnaryExpression: {
        const { operator } = node as ts.PrefixUnaryExpression | ts.PostfixUnaryExpression;
        if (
          operator === ts.SyntaxKind.PlusPlusToken ||
          operator === ts.SyntaxKind.MinusMinusToken
        ) {
          found = true;
          return;
        }
        break;
      }
      case ts.SyntaxKind.BinaryExpression:
        if (isAssignment((node as ts.BinaryExpression).operatorToken.kind)) {
          found = true;
          return;
        }
        break;
    }
    ts.forEachChild(node, visit);
  };
  visit(root);
  return found;
}

function chainRunsCode(link: ts.Node): boolean {
  let current = link;
  for (;;) {
    if (ts.isCallExpression(current)) return true;
    if (ts.isElementAccessExpression(current) && runsCode(current.argumentExpression)) return true;
    const next = current.parent;
    if (!ts.isOptionalChain(next) || next.expression !== current) return false;
    current = next;
  }
}

function testModifierKind(node: ts.Node): string | undefined {
  const call = node.parent;
  if (!ts.isCallExpression(call)) return undefined;
  const callee = call.expression;
  if (
    call.arguments[0] !== node ||
    !ts.isPropertyAccessExpression(callee) ||
    !ts.isIdentifier(callee.expression) ||
    callee.expression.text !== "test" ||
    !testModifiers.has(callee.name.text) ||
    ts.isStringLiteralLike(node) ||
    ts.isTemplateExpression(node) ||
    isFunctionLiteral(node)
  ) {
    return undefined;
  }
  return `test.${callee.name.text}`;
}

function bindingDefaultRunsCode(name: ts.BindingName): boolean {
  if (ts.isIdentifier(name)) return false;
  const elements: readonly ts.ArrayBindingElement[] = name.elements;
  return elements.some(
    (element) =>
      !ts.isOmittedExpression(element) &&
      ((element.initializer !== undefined && runsCode(element.initializer)) ||
        bindingDefaultRunsCode(element.name))
  );
}

function assignedDefaultRunsCode(target: ts.Expression): boolean {
  const node = unparenthesized(target);
  if (ts.isArrayLiteralExpression(node)) {
    return node.elements.some((element) => assignedDefaultRunsCode(element));
  }
  if (ts.isObjectLiteralExpression(node)) {
    return node.properties.some((property) => {
      if (ts.isShorthandPropertyAssignment(property)) {
        const initializer = property.objectAssignmentInitializer;
        return initializer !== undefined && runsCode(initializer);
      }
      if (ts.isPropertyAssignment(property)) return assignedDefaultRunsCode(property.initializer);
      return ts.isSpreadAssignment(property) && assignedDefaultRunsCode(property.expression);
    });
  }
  if (ts.isSpreadElement(node)) return assignedDefaultRunsCode(node.expression);
  if (ts.isBinaryExpression(node) && node.operatorToken.kind === ts.SyntaxKind.EqualsToken) {
    return runsCode(node.right) || assignedDefaultRunsCode(node.left);
  }
  return false;
}

function conditionKind(node: ts.Node): string | undefined {
  const parent = node.parent;
  switch (parent.kind) {
    case ts.SyntaxKind.IfStatement:
      return (parent as ts.IfStatement).expression === node ? "if" : undefined;
    case ts.SyntaxKind.ConditionalExpression:
      return (parent as ts.ConditionalExpression).condition === node ? "ternary" : undefined;
    case ts.SyntaxKind.WhileStatement:
      return (parent as ts.WhileStatement).expression === node ? "while" : undefined;
    case ts.SyntaxKind.DoStatement:
      return (parent as ts.DoStatement).expression === node ? "do-while" : undefined;
    case ts.SyntaxKind.ForStatement:
      return (parent as ts.ForStatement).condition === node ? "for" : undefined;
    case ts.SyntaxKind.ForOfStatement:
      return (parent as ts.ForOfStatement).expression === node ? "for-of" : undefined;
    case ts.SyntaxKind.ForInStatement:
      return (parent as ts.ForInStatement).expression === node ? "for-in" : undefined;
    case ts.SyntaxKind.SwitchStatement:
      return (parent as ts.SwitchStatement).expression === node ? "switch" : undefined;
    case ts.SyntaxKind.CaseClause:
      return (parent as ts.CaseClause).expression === node ? "case" : undefined;
    case ts.SyntaxKind.BinaryExpression: {
      const binary = parent as ts.BinaryExpression;
      const operator = binary.operatorToken.kind;
      if (binary.left === node) {
        const decides =
          logicalAssignments.has(operator) ||
          (logicalOperators.has(operator) && runsCode(binary.right));
        return decides ? ts.tokenToString(operator) : undefined;
      }
      const destructures =
        binary.right === node &&
        operator === ts.SyntaxKind.EqualsToken &&
        assignedDefaultRunsCode(binary.left);
      return destructures ? "default" : undefined;
    }
    case ts.SyntaxKind.PropertyAccessExpression:
    case ts.SyntaxKind.ElementAccessExpression:
    case ts.SyntaxKind.CallExpression: {
      const link = parent as
        | ts.PropertyAccessExpression
        | ts.ElementAccessExpression
        | ts.CallExpression;
      if (link.expression === node && link.questionDotToken !== undefined && chainRunsCode(link)) {
        return "?.";
      }
      return testModifierKind(node);
    }
    case ts.SyntaxKind.VariableDeclaration:
    case ts.SyntaxKind.Parameter:
    case ts.SyntaxKind.BindingElement: {
      const declaration = parent as
        | ts.VariableDeclaration
        | ts.ParameterDeclaration
        | ts.BindingElement;
      const destructures =
        declaration.initializer === node && bindingDefaultRunsCode(declaration.name);
      return destructures ? "default" : undefined;
    }
    default:
      return undefined;
  }
}

function carrier(node: ts.Node): ts.Node | undefined {
  const parent = node.parent;
  switch (parent.kind) {
    case ts.SyntaxKind.YieldExpression:
      return undefined;
    case ts.SyntaxKind.ArrayLiteralExpression:
    case ts.SyntaxKind.PropertyAssignment:
    case ts.SyntaxKind.ShorthandPropertyAssignment:
    case ts.SyntaxKind.SpreadAssignment:
      return undefined;
    case ts.SyntaxKind.VoidExpression:
      return undefined;
    case ts.SyntaxKind.BinaryExpression: {
      const binary = parent as ts.BinaryExpression;
      const operator = binary.operatorToken.kind;
      const leftDropped =
        operator === ts.SyntaxKind.CommaToken || operator === ts.SyntaxKind.EqualsToken;
      return leftDropped && binary.left === node ? undefined : parent;
    }
    case ts.SyntaxKind.VariableDeclaration:
    case ts.SyntaxKind.Parameter:
    case ts.SyntaxKind.BindingElement:
      return undefined;
    case ts.SyntaxKind.PropertyDeclaration:
    case ts.SyntaxKind.EnumMember:
      return undefined;
    default:
      return isFunctionLike(parent) || ts.isClassLike(parent) || ts.isStatement(parent)
        ? undefined
        : parent;
  }
}

function climb(start: ts.Expression): ts.Node[] {
  const path: ts.Node[] = [start];
  let node: ts.Node = start;
  while (conditionKind(node) === undefined) {
    const parent = carrier(node);
    if (parent === undefined) break;
    path.push(parent);
    node = parent;
  }
  return path;
}

function enclosingFunction(node: ts.Node): ts.Node {
  let current = node.parent;
  while (current !== undefined && !isFunctionLike(current) && !ts.isSourceFile(current)) {
    current = current.parent;
  }
  return current ?? node.getSourceFile();
}

function isReference(identifier: ts.Identifier): boolean {
  const parent = identifier.parent;
  if (ts.isShorthandPropertyAssignment(parent)) return true;
  const { name, propertyName, label } = parent as {
    name?: ts.Node;
    propertyName?: ts.Node;
    label?: ts.Node;
  };
  return identifier !== name && identifier !== propertyName && identifier !== label;
}

function boundNames(name: ts.BindingName): string[] {
  if (ts.isIdentifier(name)) return [name.text];
  const elements: readonly ts.ArrayBindingElement[] = name.elements;
  return elements.flatMap((element) =>
    ts.isOmittedExpression(element) ? [] : boundNames(element.name)
  );
}

function assignedNames(target: ts.Expression): string[] {
  const node = unparenthesized(target);
  if (ts.isIdentifier(node)) return [node.text];
  if (ts.isArrayLiteralExpression(node)) {
    return node.elements.flatMap((element) => assignedNames(element));
  }
  if (ts.isObjectLiteralExpression(node)) {
    return node.properties.flatMap((property) => {
      if (ts.isShorthandPropertyAssignment(property)) return [property.name.text];
      if (ts.isPropertyAssignment(property)) return assignedNames(property.initializer);
      return ts.isSpreadAssignment(property) ? assignedNames(property.expression) : [];
    });
  }
  if (ts.isSpreadElement(node)) return assignedNames(node.expression);
  if (ts.isBinaryExpression(node) && node.operatorToken.kind === ts.SyntaxKind.EqualsToken) {
    return assignedNames(node.left);
  }
  return [];
}

type Binding = {
  readonly how: string;
  readonly names: readonly string[];
  readonly node: ts.Node;
  readonly assigns: boolean;
};

function bindingOf(node: ts.Node): Binding | undefined {
  const parent = node.parent;
  switch (parent.kind) {
    case ts.SyntaxKind.VariableDeclaration: {
      const declaration = parent as ts.VariableDeclaration;
      if (declaration.initializer !== node) return undefined;
      const flags = declaration.parent.flags;
      let how = "var";
      if ((flags & ts.NodeFlags.Using) !== 0) how = "using";
      else if ((flags & ts.NodeFlags.Const) !== 0) how = "const";
      else if ((flags & ts.NodeFlags.Let) !== 0) how = "let";
      return { how, names: boundNames(declaration.name), node: declaration, assigns: false };
    }
    case ts.SyntaxKind.Parameter:
    case ts.SyntaxKind.BindingElement: {
      const declaration = parent as ts.ParameterDeclaration | ts.BindingElement;
      if (declaration.initializer !== node) return undefined;
      const how = ts.isParameter(declaration) ? "param" : "default";
      return { how, names: boundNames(declaration.name), node: declaration, assigns: false };
    }
    case ts.SyntaxKind.ShorthandPropertyAssignment: {
      const shorthand = parent as ts.ShorthandPropertyAssignment;
      if (shorthand.objectAssignmentInitializer !== node) return undefined;
      return { how: "default", names: [shorthand.name.text], node: shorthand, assigns: true };
    }
    case ts.SyntaxKind.BinaryExpression: {
      const assignment = parent as ts.BinaryExpression;
      const operator = assignment.operatorToken.kind;
      if (assignment.right !== node || !isAssignment(operator)) return undefined;
      const names = assignedNames(assignment.left);
      const how = ts.tokenToString(operator);
      if (names.length === 0 || how === undefined) return undefined;
      return { how, names, node: assignment, assigns: true };
    }
    default:
      return undefined;
  }
}

function declares(scope: ts.Node, names: readonly string[]): boolean {
  let found = false;
  const visit = (node: ts.Node): void => {
    if (found || (node !== scope && isFunctionLike(node))) return;
    if (
      (ts.isVariableDeclaration(node) || ts.isParameter(node)) &&
      boundNames(node.name).some((name) => names.includes(name))
    ) {
      found = true;
      return;
    }
    ts.forEachChild(node, visit);
  };
  visit(scope);
  return found;
}

function scopeOf(binding: Binding): ts.Node {
  if (!binding.assigns) return enclosingFunction(binding.node);
  let declaring: ts.Node | undefined;
  for (let scope = enclosingFunction(binding.node); ; scope = enclosingFunction(scope)) {
    if (ts.isSourceFile(scope)) {
      return declaring === undefined || declares(scope, binding.names) ? scope : declaring;
    }
    if (declares(scope, binding.names)) declaring = scope;
  }
}

function bindingReads(binding: Binding): string | undefined {
  const sourceFile = binding.node.getSourceFile();
  const read = new Set<string>();
  const uses = new Map<ts.Node, string>();
  const visit = (node: ts.Node): void => {
    if (ts.isTypeNode(node) && !ts.isExpressionWithTypeArguments(node)) return;
    if (ts.isIdentifier(node) && binding.names.includes(node.text) && isReference(node)) {
      const path = climb(node);
      const position = path[path.length - 1];
      const kind = conditionKind(position);
      if (kind !== undefined) {
        read.add(node.text);
        if (!uses.has(position)) {
          const line = sourceFile.getLineAndCharacterOfPosition(node.getStart(sourceFile)).line;
          uses.set(position, `${kind}@${line + 1}`);
        }
      }
    }
    ts.forEachChild(node, visit);
  };
  visit(scopeOf(binding));
  if (uses.size === 0) return undefined;
  const ordered = [...uses]
    .sort(
      ([first], [second]) =>
        first.getStart(sourceFile) - second.getStart(sourceFile) || second.getEnd() - first.getEnd()
    )
    .map(([, use]) => use);
  const names = binding.names.filter((name) => read.has(name));
  return `${binding.how} ${names.join(",")} -> ${ordered.join(",")}`;
}

function positionOf(probe: ts.CallExpression): string | undefined {
  const path = climb(probe);
  const kind = conditionKind(path[path.length - 1]);
  if (kind !== undefined) return kind;
  const reads: string[] = [];
  for (const node of path) {
    const binding = bindingOf(node);
    const read = binding === undefined ? undefined : bindingReads(binding);
    if (read !== undefined) reads.push(read);
  }
  return reads.length === 0 ? undefined : reads.join("; ");
}

export function probesOfFiles(directory: string, files: readonly string[]): DecidingProbe[] {
  const parsed: ParsedFile[] = files.map((file) => {
    const path = join(directory, file);
    const text = readFileSync(path, "utf8");
    return { file, sourceFile: ts.createSourceFile(path, text, ts.ScriptTarget.Latest, true) };
  });
  const wrappers = wrapperNames(parsed);
  const probes: DecidingProbe[] = [];
  for (const { file, sourceFile } of parsed) {
    walkSkipped(sourceFile, (node, skipped) => {
      if (skipped || !ts.isCallExpression(node)) return;
      const name = probeName(node, wrappers);
      if (name === undefined) return;
      const position = positionOf(node);
      if (position === undefined) return;
      const start = sourceFile.getLineAndCharacterOfPosition(node.getStart(sourceFile));
      probes.push({
        file,
        line: start.line + 1,
        column: start.character,
        name,
        position,
        reason: reasonAboveCall(node),
      });
    });
  }
  return probes.sort((first, second) => {
    if (first.file !== second.file) return first.file < second.file ? -1 : 1;
    return first.line - second.line || first.column - second.column;
  });
}

export function refusedProbes(probes: readonly DecidingProbe[]): RefusedProbe[] {
  const refused: RefusedProbe[] = [];
  for (const probe of probes) {
    const at =
      `${probe.file}:${probe.line} ${probe.name} (${probe.position}) decides a path on one ` +
      "instant's answer";
    const remedy =
      "read the state with `settledState` of `e2e/settled.ts`, which waits until the page has " +
      "settled on one of the states the branch chooses between; or, where one instant's answer " +
      "is what the row means to read, write the sentence that says why that answer is safe here, " +
      `at least ${minimumReasonWords} words, as a comment on the line directly above the probe, ` +
      "giving the probe a line of its own where it has none.";
    if (probe.reason === "") {
      refused.push({ probe, why: `${at} and has no reason on the line above it: ${remedy}` });
      continue;
    }
    const short = shortReason(probe.reason, "the probe", "safe to read once here");
    if (short !== undefined) {
      refused.push({ probe, why: `${at} and stands ${short}, so ${remedy}` });
    }
  }
  return refused;
}
