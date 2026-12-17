import { utilityOf } from "../class-words";
import type { DesignRule } from "../rule";
import { fixedSize, isSizeProperty } from "../scale";

const rule: DesignRule = {
  says: "a box takes its width and height from the page's room (a share, `full`, `screen`, a container size) or from the spacing scale, never a fixed length such as `w-[137px]`",
  // Tailwind's `container` caps its width at each breakpoint, the page's own room.
  declaration: ({ property, value, className }) =>
    isSizeProperty(property) &&
    fixedSize(value) &&
    !(className !== undefined && utilityOf(className) === "container"),
};

export default rule;
