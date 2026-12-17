import { utilityOf } from "../class-words";
import type { DesignRule } from "../rule";

/** The sheet's type: meta 12/16 (`text-xs`), body 14/20 (`text-sm`), prose 14/22 (`text-sm
 *  leading-prose`), title 20/28 (`text-xl`), at weight 400, 500 or 600. */
const TYPE_CLASSES = new Set([
  "text-xs",
  "text-sm",
  "text-xl",
  "leading-prose",
  "font-normal",
  "font-medium",
  "font-semibold",
]);
const TYPE_PROPERTY = new Set(["font-size", "font-weight", "line-height", "letter-spacing"]);

const rule: DesignRule = {
  says: "type is on the scale: `text-xs`, `text-sm`, `text-xl`, `leading-prose`, `font-normal`, `font-medium` or `font-semibold`, and no uppercase",
  declaration: ({ property, value, className }) =>
    className !== undefined &&
    ((property === "text-transform" && value === "uppercase") ||
      (TYPE_PROPERTY.has(property) && !TYPE_CLASSES.has(utilityOf(className)))),
};

export default rule;
