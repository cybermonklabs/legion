import type { ReactNode } from "react";

import { textMutedOnCanvas } from "../../../theme/classes";

/** What a capped list says of the items its publisher left out, `item` naming one and many, in a
 *  paragraph, or in a list item (`as`) where it ends a list; nothing where it left none out.
 *  `className` places the line where it stands. */
export function LeftOut({
  as = "p",
  className = "",
  count,
  item,
}: {
  as?: "li" | "p";
  className?: string;
  count: number | undefined;
  item: readonly [one: string, many: string];
}): ReactNode {
  if (count === undefined || count === 0) return null;
  const Line = as;
  return (
    <Line className={`${className} text-xs ${textMutedOnCanvas}`.trim()}>
      {leftOutWords(count, item)}
    </Line>
  );
}

/** What a capped list says of the `count` items its publisher left out. */
export function leftOutWords(count: number, item: readonly [one: string, many: string]): string {
  return `${count} more ${count === 1 ? item[0] : item[1]} left out`;
}
