import { utilityOf } from "../class-words";
import { unprefixed } from "../css";
import type { DesignRule } from "../rule";
import { radiusOnScale } from "../scale";

/** What `rounded-full` compiles to; the round rule holds what it may draw. */
const CIRCLE = "calc(infinity * 1px)";

const rule: DesignRule = {
  says: "a corner outside the scale: `rounded-xs`, `rounded-md`, `rounded-lg`, or `rounded-full` for what is round",
  declaration: ({ property, value, className }) =>
    /radius$/.test(unprefixed(property)) &&
    !radiusOnScale(value) &&
    !(value === CIRCLE && className !== undefined && utilityOf(className) === "rounded-full"),
};

export default rule;
