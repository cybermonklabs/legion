import type { DesignRule } from "../rule";

/** A custom property one of Tailwind's scales or the sheet's layers reads. */
const SCALE_TOKEN = /^--(spacing|radius|text|leading|font-weight|font|tracking|layer|color)(-|$)/;

const rule: DesignRule = {
  says: "a scale token is defined only in the theme: set the class of another step, not the token",
  declaration: ({ property, source }) => source !== "theme" && SCALE_TOKEN.test(property),
};

export default rule;
