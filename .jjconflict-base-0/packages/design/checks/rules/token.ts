import type { DesignRule } from "../rule";
import { isScaleToken } from "../scale";

const rule: DesignRule = {
  says: "a scale token is defined only in the theme: set the class of another step, not the token",
  declaration: ({ property, source }) => source !== "theme" && isScaleToken(property),
};

export default rule;
