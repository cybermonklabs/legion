import type { DesignRule } from "../rule";
import { namesOne } from "../theme-tokens";

const rule: DesignRule = {
  says: "a layer names its theme token, never a number: `z-(--layer-popup)`, `z-(--layer-modal)`, `z-(--layer-popup-in-modal)` or `z-(--layer-notice)` (`var(--layer-<name>)` in a stylesheet)",
  declaration: ({ property, value }, { layers }) =>
    property === "z-index" && !namesOne(value, layers),
};

export default rule;
