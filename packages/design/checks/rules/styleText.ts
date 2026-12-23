import type { DesignRule } from "../rule";

const rule: DesignRule = {
  says: "a style written as text hides its properties from the rules; use classes",
  styleWrite: (_key, sets) => sets === "text",
};

export default rule;
