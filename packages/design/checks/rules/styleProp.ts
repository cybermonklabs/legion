import type { DesignRule } from "../rule";

const rule: DesignRule = {
  says: "a style prop is an object literal, so the rules can read its keys",
  styleWrite: (_key, sets) => sets === "object",
};

export default rule;
