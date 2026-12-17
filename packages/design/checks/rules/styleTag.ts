import ts from "typescript";
import type { DesignRule } from "../rule";

const rule: DesignRule = {
  says: "an inline stylesheet is out of the compile check's sight; use a stylesheet under src/",
  script: (node) =>
    (ts.isJsxOpeningElement(node) || ts.isJsxSelfClosingElement(node)) &&
    node.tagName.getText() === "style"
      ? [{ at: node, text: "<style>" }]
      : [],
};

export default rule;
