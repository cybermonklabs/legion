import { utilityOf } from "../class-words";
import type { DesignRule } from "../rule";
import { hiddenLength, isSizeProperty, sizeOffSheet } from "../scale";

const rule: DesignRule = {
  says: "a box's width and height come from the page's room (a share, `full`, `screen`, a container size) or are one of the sheet's lengths (0, 1, 4, 8, 12, 16, 20, 24, 28, 32, 36, 40 or 44 px; `w-80` is 320 px); a custom property outside the theme holds no fixed length",
  // Tailwind's `container` caps its width at each breakpoint, the page's own room.
  declaration: ({ property, value, className, source }) => {
    const utility = className === undefined ? undefined : utilityOf(className);
    return (
      (isSizeProperty(property) && sizeOffSheet(property, value) && utility !== "container") ||
      (source !== "theme" &&
        hiddenLength(property, value, utility !== undefined && !utility.startsWith("[")))
    );
  },
};

export default rule;
