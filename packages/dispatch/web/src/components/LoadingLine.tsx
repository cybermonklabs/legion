import type { ComponentProps, ReactNode } from "react";

import { textMutedOnCanvas } from "../theme/classes";
import { pageQuietText } from "../theme/shell-classes";

const TONES = { muted: textMutedOnCanvas, quiet: pageQuietText } as const;

export function LoadingLine({
  children,
  className,
  tone = "muted",
  ...marks
}: Omit<ComponentProps<"p">, "children" | "role"> & {
  readonly children: string;
  readonly tone?: keyof typeof TONES;
}): ReactNode {
  return (
    <p
      {...marks}
      className={className === undefined ? TONES[tone] : `${className} ${TONES[tone]}`}
      role="status"
    >
      {children}
    </p>
  );
}
