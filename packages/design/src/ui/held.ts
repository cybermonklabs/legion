import type { AriaAttributes } from "react";

interface Hold {
  readonly "aria-disabled"?: AriaAttributes["aria-disabled"];
  readonly readOnly?: boolean | undefined;
}

export function isHeld({ "aria-disabled": refused, readOnly }: Hold): boolean {
  return readOnly === true || refused === true || refused === "true";
}
