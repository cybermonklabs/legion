import type { HTMLAttributes, ReactNode } from "react";

import { newDividerLine, textMutedOnCanvas } from "../../../theme/classes";

export function DividerLine({
  as: Tag = "div",
  children,
  className = textMutedOnCanvas,
  ...attributes
}: HTMLAttributes<HTMLElement> & {
  as?: "div" | "li";
  children: ReactNode;
  className?: string;
}): ReactNode {
  return (
    <Tag
      className={`my-2 flex items-center gap-3 text-xs font-semibold ${className}`}
      {...attributes}
    >
      <span className={`h-px flex-1 ${newDividerLine}`} />
      {children}
      <span className={`h-px flex-1 ${newDividerLine}`} />
    </Tag>
  );
}
