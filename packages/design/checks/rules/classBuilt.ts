import ts from "typescript";
import type { DesignRule } from "../rule";
import { bare } from "../typescript";

/** The calls whose arguments are class names. */
const CLASS_CALLS = new Set(["cn", "clsx", "cx", "classNames", "twMerge", "twJoin"]);
/** Text that a class name's own value would follow: a utility's dash, an arbitrary value's
 *  bracket or parenthesis, or a variant's colon. */
const OPEN = /[-[(:]$/;

/** Whether `node` is where class names go: a `className` or `class` attribute, an argument of a
 *  class call or of `classList.add`, `toggle` or `replace`, a value set to `.className`, or the
 *  value of `setAttribute("class", …)`. */
function classPosition(node: ts.Node): ts.Node[] {
  if (ts.isJsxAttribute(node) && /^(className|class)$/.test(node.name.getText())) {
    return node.initializer === undefined ? [] : [node.initializer];
  }
  if (ts.isCallExpression(node)) {
    const callee = bare(node.expression);
    if (ts.isIdentifier(callee) && CLASS_CALLS.has(callee.text)) return [...node.arguments];
    if (ts.isPropertyAccessExpression(callee)) {
      const on = bare(callee.expression);
      if (
        /^(add|toggle|replace)$/.test(callee.name.text) &&
        ts.isPropertyAccessExpression(on) &&
        on.name.text === "classList"
      ) {
        return [...node.arguments];
      }
      const [name, value] = node.arguments;
      if (
        callee.name.text === "setAttribute" &&
        name !== undefined &&
        ts.isStringLiteralLike(name) &&
        name.text === "class" &&
        value !== undefined
      ) {
        return [value];
      }
    }
  }
  if (
    ts.isBinaryExpression(node) &&
    (node.operatorToken.kind === ts.SyntaxKind.EqualsToken ||
      node.operatorToken.kind === ts.SyntaxKind.PlusEqualsToken)
  ) {
    const target = bare(node.left);
    if (ts.isPropertyAccessExpression(target) && target.name.text === "className") {
      return [node.right];
    }
  }
  return [];
}

/** The parts of `node` that build a class name from pieces: a template whose fixed text before a
 *  substitution ends where a class's value goes, a concatenation whose left text does, or a
 *  `join` with a dash. */
function builtParts(node: ts.Node): ts.Node[] {
  const found: ts.Node[] = [];
  const visit = (child: ts.Node) => {
    if (ts.isTemplateExpression(child)) {
      const before = [
        child.head.text,
        ...child.templateSpans.slice(0, -1).map((span) => span.literal.text),
      ];
      if (before.some((text) => OPEN.test(text))) found.push(child);
    } else if (
      ts.isBinaryExpression(child) &&
      child.operatorToken.kind === ts.SyntaxKind.PlusToken &&
      ts.isStringLiteralLike(bare(child.left)) &&
      OPEN.test((bare(child.left) as ts.StringLiteralLike).text) &&
      !ts.isStringLiteralLike(bare(child.right))
    ) {
      found.push(child);
    } else if (ts.isCallExpression(child)) {
      const callee = bare(child.expression);
      const [separator] = child.arguments;
      if (
        ts.isPropertyAccessExpression(callee) &&
        callee.name.text === "join" &&
        separator !== undefined &&
        ts.isStringLiteralLike(separator) &&
        OPEN.test(separator.text)
      ) {
        found.push(child);
      }
    }
    ts.forEachChild(child, visit);
  };
  visit(node);
  return found;
}

const rule: DesignRule = {
  says: "a class name built from pieces at runtime hides its value from the compile check: write each class whole, and choose between whole classes",
  script: (node) =>
    classPosition(node).flatMap((position) =>
      builtParts(position).map((at) => ({ at, text: at.getText() }))
    ),
};

export default rule;
