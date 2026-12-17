import ts from "typescript";
import { bare } from "./typescript";

/** The `const` bindings of a file whose initializer the rules may read, by name. A name bound
 *  twice, in two scopes, is read as neither. */
function constants(source: ts.SourceFile): Map<string, ts.Expression | undefined> {
  const found = new Map<string, ts.Expression | undefined>();
  const visit = (node: ts.Node) => {
    if (
      ts.isVariableDeclaration(node) &&
      ts.isIdentifier(node.name) &&
      ts.isVariableDeclarationList(node.parent) &&
      (node.parent.flags & ts.NodeFlags.Const) !== 0
    ) {
      found.set(node.name.text, found.has(node.name.text) ? undefined : node.initializer);
    }
    ts.forEachChild(node, visit);
  };
  visit(source);
  return found;
}

const bindings = new WeakMap<ts.SourceFile, Map<string, ts.Expression | undefined>>();

/**
 * Whether a style write's value is a design value, which the rules count, rather than a reading of
 * the page (a measured height, a position, a depth from data), which they do not: a literal; a
 * template whose substitutions are design values; a choice (`?:`, `||`, `??`) whose branches all
 * are; a sign or a parenthesis around one; or a name a `const` of the same file binds to one. Any
 * other expression computes its value from what the page holds.
 */
export function isDesignValue(value: ts.Expression, seen = new Set<string>()): boolean {
  const node = bare(value);
  if (
    ts.isStringLiteralLike(node) ||
    ts.isNumericLiteral(node) ||
    node.kind === ts.SyntaxKind.NullKeyword ||
    (ts.isIdentifier(node) && node.text === "undefined")
  ) {
    return true;
  }
  if (ts.isPrefixUnaryExpression(node)) return isDesignValue(node.operand, seen);
  if (ts.isTemplateExpression(node)) {
    return node.templateSpans.every((span) => isDesignValue(span.expression, seen));
  }
  if (ts.isConditionalExpression(node)) {
    return isDesignValue(node.whenTrue, seen) && isDesignValue(node.whenFalse, seen);
  }
  if (
    ts.isBinaryExpression(node) &&
    [
      ts.SyntaxKind.BarBarToken,
      ts.SyntaxKind.QuestionQuestionToken,
      ts.SyntaxKind.AmpersandAmpersandToken,
    ].includes(node.operatorToken.kind)
  ) {
    return isDesignValue(node.left, seen) && isDesignValue(node.right, seen);
  }
  if (ts.isIdentifier(node) && !seen.has(node.text)) {
    const source = node.getSourceFile();
    let byName = bindings.get(source);
    if (byName === undefined) {
      byName = constants(source);
      bindings.set(source, byName);
    }
    const initializer = byName.get(node.text);
    return initializer !== undefined && isDesignValue(initializer, new Set([...seen, node.text]));
  }
  return false;
}
