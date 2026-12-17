import { utilityOf } from "../class-words";
import { unprefixed } from "../css";
import type { DesignRule } from "../rule";

/** The sheet's corners: none, 2 px (`rounded-xs`, a checkbox's mark), 6 px (`rounded-md`, a
 *  control) and 8 px (`rounded-lg`, a card, a menu, a dialog). */
const CORNERS = new Set(["0", "0px", "var(--radius-xs)", "var(--radius-md)", "var(--radius-lg)"]);

/** What `rounded-full` compiles to; the round rule holds what it may draw. */
const CIRCLE = "calc(infinity * 1px)";

const rule: DesignRule = {
  says: "a corner outside the scale: `rounded-xs`, `rounded-md`, `rounded-lg`, or `rounded-full` for what is round",
  declaration: ({ property, value, className }) =>
    /radius$/.test(unprefixed(property)) &&
    !CORNERS.has(value) &&
    !(value === CIRCLE && className !== undefined && utilityOf(className) === "rounded-full"),
};

export default rule;
