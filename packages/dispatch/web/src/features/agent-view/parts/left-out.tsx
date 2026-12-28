import type { ReactNode } from "react";

import { textMutedOnCanvas } from "../../../theme/classes";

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

export function leftOutWords(count: number, item: readonly [one: string, many: string]): string {
  return `${count} more ${count === 1 ? item[0] : item[1]} left out`;
}
