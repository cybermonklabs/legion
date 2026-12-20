import ts from "typescript";
import { classWords, utilityOf } from "../class-words";
import type { DesignRule } from "../rule";
import { bare } from "../typescript";

const CLASS_CALLS = new Set(["cn", "clsx", "cx", "classNames", "twMerge", "twJoin"]);

/** The class expression a string stands in: the nearest `className` or `class` attribute, or call
 *  of a class helper, around it; the string itself where there is none. */
function classExpression(node: ts.Node): ts.Node {
  for (let at = node.parent; at !== undefined; at = at.parent) {
    if (ts.isJsxAttribute(at) && /^(className|class)$/.test(at.name.getText())) return at;
    if (ts.isCallExpression(at)) {
      const callee = bare(at.expression);
      if (ts.isIdentifier(callee) && CLASS_CALLS.has(callee.text)) return at;
    }
    if (ts.isBlock(at) || ts.isSourceFile(at)) break;
  }
  return node;
}

const rule: DesignRule = {
  says: "only an avatar, a dot, a radio mark or a label is round: `rounded-full` goes with a numeric `size-N`, or with a label's `text-xs`",
  script: (node) => {
    if (!ts.isStringLiteralLike(node) && !ts.isTemplateLiteralToken(node)) return [];
    if (!node.text.split(/\s+/).map(utilityOf).includes("rounded-full")) return [];
    const utilities = classWords(classExpression(node)).map(({ word }) => utilityOf(word));
    const sized = utilities.some(
      (utility) => /^size-\d+(\.\d+)?$/.test(utility) || utility === "text-xs"
    );
    return sized ? [] : [{ at: node, text: node.text }];
  },
};

export default rule;
