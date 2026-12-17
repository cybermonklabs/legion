import ts from "typescript";
import { utilityOf } from "../class-words";
import type { DesignRule } from "../rule";

const rule: DesignRule = {
  says: "only an avatar, a dot, a radio mark or a label is round: `rounded-full` goes with a numeric `size-N`, or with a label's `text-xs`",
  script: (node) => {
    if (!ts.isStringLiteralLike(node) && !ts.isTemplateLiteralToken(node)) return [];
    const utilities = node.text.split(/\s+/).map(utilityOf);
    const round =
      utilities.includes("rounded-full") &&
      !utilities.some((utility) => /^size-\d+(\.\d+)?$/.test(utility) || utility === "text-xs");
    return round ? [{ at: node, text: node.text }] : [];
  },
};

export default rule;
