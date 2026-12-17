import ts from "typescript";
import type { DesignRule } from "../rule";
import { bare, literalText } from "../typescript";

/** Whether `node` makes a `<style>` element: as JSX, or with `createElement("style")` or
 *  `createElementNS(…, "style")`. */
function makesStyleElement(node: ts.Node): boolean {
  if (ts.isJsxOpeningElement(node) || ts.isJsxSelfClosingElement(node)) {
    return node.tagName.getText() === "style";
  }
  if (!ts.isCallExpression(node)) return false;
  const callee = bare(node.expression);
  if (!ts.isPropertyAccessExpression(callee)) return false;
  const [first, second] = node.arguments;
  const tag =
    callee.name.text === "createElement"
      ? literalText(first)
      : callee.name.text === "createElementNS"
        ? literalText(second)
        : undefined;
  return tag?.toLowerCase() === "style";
}

const rule: DesignRule = {
  says: "an inline stylesheet is out of the compile check's sight; use a stylesheet under src/",
  script: (node) => (makesStyleElement(node) ? [{ at: node, text: "<style>" }] : []),
};

export default rule;
