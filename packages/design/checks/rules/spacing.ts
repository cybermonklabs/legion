import type { DesignRule } from "../rule";
import { isSpacingProperty, spacingOnScale } from "../scale";

const rule: DesignRule = {
  says: "spacing is a step of the scale: 0, px, 1, 2, 3, 4, 6, 8 (4 to 32 px) or indent; auto for a margin or an inset, a share of the container for an inset, a safe-area env() with no other fallback",
  declaration: ({ property, value }) =>
    isSpacingProperty(property) && !spacingOnScale(property, value),
};

export default rule;
