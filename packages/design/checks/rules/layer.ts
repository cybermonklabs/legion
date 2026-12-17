import type { DesignRule } from "../rule";
import { namesOne } from "../theme-tokens";

const rule: DesignRule = {
  says: "a layer names its theme token, `z-(--layer-<name>)` (`var(--layer-<name>)` in a stylesheet), never a number",
  declaration: ({ property, value }, { layers }) =>
    property === "z-index" && !namesOne(value, layers),
};

export default rule;
