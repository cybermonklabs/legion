import { varNames } from "../css";
import type { DesignRule } from "../rule";

const FOCUS = "--color-focus";

const FOCUS_PROPERTY = new Set([
  "outline-color",
  "--tw-outline-color",
  "--tw-ring-color",
  "--tw-inset-ring-color",
]);

const rule: DesignRule = {
  says: "focus is drawn in the focus token alone (`outline-focus`, `ring-focus`), at full strength",
  declaration: ({ property, value }) =>
    FOCUS_PROPERTY.has(property)
      ? value !== `var(${FOCUS})`
      : property === "outline" &&
        (value.includes("color-mix(") ||
          varNames(value).some((name) => name !== FOCUS && !name.startsWith("--tw-"))),
};

export default rule;
