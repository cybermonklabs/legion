import type { ComponentProps, ReactNode } from "react";

import { textMutedOnCanvas } from "../theme/classes";

export function LoadingLine({
  children,
  className,
  ...marks
}: Omit<ComponentProps<"p">, "children" | "role"> & { readonly children: string }): ReactNode {
  return (
    <p
      {...marks}
      className={className === undefined ? textMutedOnCanvas : `${className} ${textMutedOnCanvas}`}
      role="status"
    >
      {children}
    </p>
  );
}
