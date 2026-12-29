import type { DesignRule } from "../rule";

const rule: DesignRule = {
  says: "a style property named by an expression hides it from the rules; name it with a string",
  styleWrite: (_key, sets) => sets === "name",
};

export default rule;
