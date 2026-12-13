/** The syntax helper census groups share. */
import ts from "typescript";

/** `node` without the parentheses, `as`, non-null `!`, `satisfies` and `await` around it, which
 *  leave the value it writes as it is. */
export function unwrapped(node: ts.Node): ts.Node {
  while (
    ts.isParenthesizedExpression(node) ||
    ts.isAsExpression(node) ||
    ts.isNonNullExpression(node) ||
    ts.isSatisfiesExpression(node) ||
    ts.isAwaitExpression(node)
  )
    node = node.expression;
  return node;
}
