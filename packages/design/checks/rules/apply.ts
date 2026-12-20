import type { DesignRule } from "../rule";

const rule: DesignRule = {
  says: "`@apply` hides classes from the compile check; put the classes in the markup",
  statement: ({ name }) => name === "apply",
};

export default rule;
