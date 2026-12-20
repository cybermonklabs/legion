import ts from "typescript";
import { classWords, utilityOf } from "../class-words";
import { CHECK_SIZES, CONTROL_HEIGHTS, TOUCH_MIN_HEIGHT } from "../control-scale";
import type { DesignRule } from "../rule";
import { attributeOf } from "../typescript";

/** The single-line native controls; a textarea grows with its lines. */
const NATIVE_CONTROL = new Set(["button", "input", "select"]);
const HEIGHT = /^(min-h|h|size)-(.+)$/;

const rule: DesignRule = {
  says: "a control's height is on the scale: `h-7` (28 px), `h-9` (36 px) or `min-h-11` (44 px), a checkbox's mark `size-4`",
  script: (node) => {
    if (!ts.isJsxOpeningElement(node) && !ts.isJsxSelfClosingElement(node)) return [];
    if (!NATIVE_CONTROL.has(node.tagName.getText())) return [];
    const className = attributeOf(node, "className")?.initializer;
    if (className === undefined) return [];
    const type = attributeOf(node, "type")?.initializer;
    const check =
      type !== undefined && ts.isStringLiteral(type) && /^(checkbox|radio)$/.test(type.text);
    return classWords(className)
      .filter(({ word }) => {
        const [, kind, value] = HEIGHT.exec(utilityOf(word)) ?? [];
        if (kind === undefined) return false;
        if (check) return !(kind === "size" && CHECK_SIZES.includes(Number(value)));
        return kind === "min-h"
          ? Number(value) !== TOUCH_MIN_HEIGHT
          : !CONTROL_HEIGHTS.includes(Number(value));
      })
      .map(({ word, at }) => ({ at, text: word }));
  },
};

export default rule;
