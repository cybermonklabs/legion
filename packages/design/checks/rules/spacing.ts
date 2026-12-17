import { utilityOf } from "../class-words";
import type { DesignRule } from "../rule";

/** The sheet's spacing steps 4, 8, 12, 16, 24 and 32 px, with 0, 1 px and the 28 px indent. */
const STEPS = new Set(["0", "px", "1", "2", "3", "4", "6", "8", "indent"]);

/** A margin, a padding, a gap, a space or an inset class, and its step. */
const SPACING_CLASS =
  /^-?(?:(?<margin>m[xytrblse]?|mb[se])|p[xytrblse]?|pb[se]|gap(?:-[xy])?|space-[xy]|(?<inset>inset(?:-[xyse]|-b[se])?|start|end|top|right|bottom|left))-(?<step>.+)$/;

/** The properties those classes set; a class of the same name that sets another (`inset-shadow-*`)
 *  is none of them. */
const SPACING_PROPERTY =
  /^(margin|padding)(-.+)?$|^(row-|column-)?gap$|^inset(-.+)?$|^(top|right|bottom|left)$/;

const rule: DesignRule = {
  says: "spacing is a step of the scale: 0, px, 1, 2, 3, 4, 6, 8 or indent; auto for a margin or an inset, a fraction or full for an inset; no arbitrary value but a safe-area `env()`",
  declaration: ({ property, className }) => {
    if (className === undefined || !SPACING_PROPERTY.test(property)) return false;
    const groups = SPACING_CLASS.exec(utilityOf(className))?.groups;
    const step = groups?.["step"];
    if (step === undefined) return false;
    if (step.startsWith("[")) return !step.startsWith("[env(");
    if (STEPS.has(step)) return false;
    if (step === "auto" && (groups?.["margin"] ?? groups?.["inset"]) !== undefined) return false;
    return !(groups?.["inset"] !== undefined && (step === "full" || /^\d+\/\d+$/.test(step)));
  },
};

export default rule;
