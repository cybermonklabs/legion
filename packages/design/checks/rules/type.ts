import type { DesignRule } from "../rule";
import { isTypeProperty, typeOnScale } from "../scale";

const rule: DesignRule = {
  says: "type is on the scale: `text-xs` (12/16), `text-sm` (14/20), `text-sm leading-prose` (14/22) or `text-xl` (20/28), at `font-normal`, `font-medium` or `font-semibold`; no letter spacing and no uppercase",
  declaration: ({ property, value }) => isTypeProperty(property) && !typeOnScale(property, value),
};

export default rule;
